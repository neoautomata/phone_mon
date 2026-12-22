//go:build windows

package uihelper

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"phone_mon/desktop/internal/win/classify"
)

var (
	user32                    = windows.NewLazySystemDLL("user32.dll")
	procGetForegroundWindow   = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcID = user32.NewProc("GetWindowThreadProcessId")
	procEnumWindows           = user32.NewProc("EnumWindows")
	procEnumChildWindows      = user32.NewProc("EnumChildWindows")
	procIsWindowVisible       = user32.NewProc("IsWindowVisible")
	procIsIconic              = user32.NewProc("IsIconic")
	procGetWindowLongW        = user32.NewProc("GetWindowLongW")
	procGetWindowRect         = user32.NewProc("GetWindowRect")
	procGetWindowTextW        = user32.NewProc("GetWindowTextW")
	procMonitorFromWindow     = user32.NewProc("MonitorFromWindow")
	procGetMonitorInfoW       = user32.NewProc("GetMonitorInfoW")
	procGetLastInputInfo      = user32.NewProc("GetLastInputInfo")

	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	procGetTickCount = kernel32.NewProc("GetTickCount")

	dwmapi                    = windows.NewLazySystemDLL("dwmapi.dll")
	procDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
)

const (
	gwlExStyle            = -20
	wsExTopmost           = 0x00000008
	wsExNoActivate        = 0x08000000
	dwmwaCloaked          = 14
	monitorDefaultNearest = 2
)

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type monitorInfo struct {
	Size    uint32
	Monitor winRect
	Work    winRect
	Flags   uint32
}

type lastInputInfo struct {
	Size uint32
	Time uint32
}

// Run polls the interactive Windows session for foreground application and PiP window changes
// and writes newline-delimited JSON Event records to w until ctx is canceled.
func Run(ctx context.Context, w io.Writer) error {
	enc := json.NewEncoder(w)

	var lastAppID string
	var lastPipID string
	var lastIdle bool
	lastEmit := time.Time{}

	emit := func(ev Event) error {
		if err := enc.Encode(ev); err != nil {
			return fmt.Errorf("encode ui-helper event: %w", err)
		}
		lastEmit = time.Now()
		return nil
	}

	// Emit an initial keepalive immediately so PhoneMonService marks WindowTrackerOK true.
	if err := emit(Event{Type: "keepalive", TSMs: time.Now().UnixMilli()}); err != nil {
		return err
	}

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			ev := sampleSession(now.UnixMilli())
			isIdle := ev.IdleMs >= IdleThresholdMs
			changed := ev.AppID != lastAppID || ev.PipAppID != lastPipID || isIdle != lastIdle
			if changed {
				lastAppID = ev.AppID
				lastPipID = ev.PipAppID
				lastIdle = isIdle
				if err := emit(ev); err != nil {
					return err
				}
				continue
			}
			if time.Since(lastEmit) >= 5*time.Second {
				if err := emit(Event{Type: "keepalive", TSMs: now.UnixMilli()}); err != nil {
					return err
				}
			}
		}
	}
}

func sampleSession(nowMs int64) Event {
	ev := Event{
		Type:   "focus",
		TSMs:   nowMs,
		IdleMs: sessionIdleMs(),
	}
	if ev.IdleMs >= IdleThresholdMs {
		return ev
	}

	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd != 0 {
		pid := windowProcessID(hwnd)
		if pid != 0 {
			exePath := processImagePath(pid)
			// UWP apps are hosted by ApplicationFrameHost.exe; resolve the real child process PID.
			if strings.EqualFold(winBase(exePath), "ApplicationFrameHost.exe") {
				if childPID := findUWPChildPID(hwnd, pid); childPID != 0 {
					if childPath := processImagePath(childPID); childPath != "" {
						pid = childPID
						exePath = childPath
					}
				}
			}
			pkg, label := NormalizeApp(exePath)
			ev.PID = pid
			ev.ExePath = exePath
			ev.AppID = pkg
			ev.AppLabel = label
		}
	}

	if pipPkg, pipLabel := findPiPWindow(hwnd); pipPkg != "" && pipPkg != ev.AppID {
		ev.PipAppID = pipPkg
		ev.PipLabel = pipLabel
	}
	return ev
}

func windowProcessID(hwnd uintptr) uint32 {
	var pid uint32
	_, _, _ = procGetWindowThreadProcID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

func processImagePath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer func() {
		_ = windows.CloseHandle(h)
	}()

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

func findUWPChildPID(parentHwnd uintptr, hostPID uint32) uint32 {
	var foundPID uint32
	cb := syscall.NewCallback(func(childHwnd uintptr, _ uintptr) uintptr {
		cpid := windowProcessID(childHwnd)
		if cpid != 0 && cpid != hostPID {
			foundPID = cpid
			return 0 // stop enumeration
		}
		return 1 // continue
	})
	_, _, _ = procEnumChildWindows.Call(parentHwnd, cb, 0)
	return foundPID
}

func findPiPWindow(fgHwnd uintptr) (pipPkg, pipLabel string) {
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		if hwnd == 0 || hwnd == fgHwnd {
			return 1
		}
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		if vis == 0 {
			return 1
		}
		iconic, _, _ := procIsIconic.Call(hwnd)
		if iconic != 0 {
			return 1
		}
		idx := int32(gwlExStyle)
		exStyle, _, _ := procGetWindowLongW.Call(hwnd, uintptr(idx))
		topmost := (exStyle & wsExTopmost) != 0
		if !topmost {
			return 1
		}
		noActivate := (exStyle & wsExNoActivate) != 0
		if noActivate {
			return 1
		}

		var cloaked uint32
		if procDwmGetWindowAttribute.Find() == nil {
			hr, _, _ := procDwmGetWindowAttribute.Call(
				hwnd,
				dwmwaCloaked,
				uintptr(unsafe.Pointer(&cloaked)),
				unsafe.Sizeof(cloaked),
			)
			if hr == 0 && cloaked != 0 {
				return 1
			}
		}

		var rc winRect
		okRect, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
		if okRect == 0 {
			return 1
		}
		width := int(rc.Right - rc.Left)
		height := int(rc.Bottom - rc.Top)

		monitorArea := 0
		hmon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultNearest)
		if hmon != 0 {
			var mi monitorInfo
			mi.Size = uint32(unsafe.Sizeof(mi))
			okMon, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi)))
			if okMon != 0 {
				mw := int(mi.Monitor.Right - mi.Monitor.Left)
				mh := int(mi.Monitor.Bottom - mi.Monitor.Top)
				if mw > 0 && mh > 0 {
					monitorArea = mw * mh
				}
			}
		}

		pid := windowProcessID(hwnd)
		if pid == 0 {
			return 1
		}
		exePath := processImagePath(pid)
		if exePath == "" {
			return 1
		}

		title := windowTitle(hwnd)
		info := classify.WindowInfo{
			ProcessName: exePath,
			Title:       title,
			Visible:     true,
			Minimized:   false,
			Cloaked:     false,
			Topmost:     true,
			NoActivate:  false,
			Width:       width,
			Height:      height,
			MonitorArea: monitorArea,
		}
		if classify.IsPiPWindow(info) {
			pipPkg, pipLabel = NormalizeApp(exePath)
			return 0 // stop enumeration
		}
		return 1
	})
	_, _, _ = procEnumWindows.Call(cb, 0)
	return pipPkg, pipLabel
}

func windowTitle(hwnd uintptr) string {
	buf := make([]uint16, 256)
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func sessionIdleMs() int64 {
	var lii lastInputInfo
	lii.Size = uint32(unsafe.Sizeof(lii))
	ok, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&lii)))
	if ok == 0 {
		return 0
	}
	nowTick, _, _ := procGetTickCount.Call()
	// Unsigned 32-bit subtraction handles the 49.7-day GetTickCount wraparound safely.
	return int64(uint32(nowTick) - lii.Time)
}
