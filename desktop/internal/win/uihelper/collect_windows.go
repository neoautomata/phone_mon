//go:build windows

package uihelper

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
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

type uwpChildEnumState struct {
	hostPID  uint32
	foundPID uint32
}

type pipWindowEnumState struct {
	fgHwnd   uintptr
	pipPkg   string
	pipLabel string
}

var (
	// Allocate Win32 enumeration callbacks once at init to avoid leaking callback slots.
	uwpChildEnumCB  = syscall.NewCallback(enumUWPChildProc)
	pipWindowEnumCB = syscall.NewCallback(enumPiPWindowProc)

	uwpChildEnumMu   sync.Mutex
	uwpChildEnumCur  *uwpChildEnumState
	pipWindowEnumMu  sync.Mutex
	pipWindowEnumCur *pipWindowEnumState
)

// Run polls the interactive Windows session for foreground application and PiP window changes.
// It writes newline-delimited JSON Event records to w until the caller cancels ctx.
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

	// Win32 GetForegroundWindow returns 0 when no foreground window exists.
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd != 0 {
		pid := windowProcessID(hwnd)
		if pid != 0 {
			exePath := processImagePath(pid)
			// ApplicationFrameHost.exe hosts UWP apps. Resolve the child process PID.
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
	// Win32 GetWindowThreadProcessId writes pid via out-parameter. The return value is the thread ID.
	_, _, _ = procGetWindowThreadProcID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

func processImagePath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer func() {
		// Ignore handle close errors after reading the process path.
		_ = windows.CloseHandle(h)
	}()

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

func enumUWPChildProc(childHwnd, _ uintptr) uintptr {
	state := uwpChildEnumCur
	if state == nil {
		return 0
	}
	cpid := windowProcessID(childHwnd)
	if cpid != 0 && cpid != state.hostPID {
		state.foundPID = cpid
		return 0 // Stop enumeration.
	}
	return 1 // Continue enumeration.
}

func findUWPChildPID(parentHwnd uintptr, hostPID uint32) uint32 {
	uwpChildEnumMu.Lock()
	defer uwpChildEnumMu.Unlock()
	state := &uwpChildEnumState{hostPID: hostPID}
	uwpChildEnumCur = state
	defer func() {
		uwpChildEnumCur = nil
	}()
	// Win32 EnumChildWindows returns 0 when the callback stops early. The result stays in state.foundPID.
	_, _, _ = procEnumChildWindows.Call(parentHwnd, uwpChildEnumCB, 0)
	return state.foundPID
}

func enumPiPWindowProc(hwnd, _ uintptr) uintptr {
	state := pipWindowEnumCur
	if state == nil {
		return 0
	}
	if hwnd == 0 || hwnd == state.fgHwnd {
		return 1
	}
	// Win32 IsWindowVisible returns 0 for hidden windows.
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	if vis == 0 {
		return 1
	}
	// Win32 IsIconic returns non-zero for minimized windows.
	iconic, _, _ := procIsIconic.Call(hwnd)
	if iconic != 0 {
		return 1
	}
	idx := int32(gwlExStyle)
	// Win32 GetWindowLongW returns 0 on failure. The topmost check skips it.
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
		// Win32 DwmGetWindowAttribute returns HRESULT in hr. Non-zero skips the cloak check.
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
	// Win32 GetWindowRect returns 0 on failure. The caller skips the window.
	okRect, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	if okRect == 0 {
		return 1
	}
	width := int(rc.Right - rc.Left)
	height := int(rc.Bottom - rc.Top)

	monitorArea := 0
	// Win32 MonitorFromWindow returns 0 when no monitor matches.
	hmon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultNearest)
	if hmon != 0 {
		var mi monitorInfo
		mi.Size = uint32(unsafe.Sizeof(mi))
		// Win32 GetMonitorInfoW returns 0 on failure. The monitorArea stays 0.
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
		resolvedPath := exePath
		if strings.EqualFold(winBase(exePath), "ApplicationFrameHost.exe") {
			if childPID := findUWPChildPID(hwnd, pid); childPID != 0 {
				if childPath := processImagePath(childPID); childPath != "" {
					resolvedPath = childPath
				}
			}
		}
		state.pipPkg, state.pipLabel = NormalizeApp(resolvedPath)
		return 0 // Stop enumeration.
	}
	return 1
}

func findPiPWindow(fgHwnd uintptr) (pipPkg, pipLabel string) {
	pipWindowEnumMu.Lock()
	defer pipWindowEnumMu.Unlock()
	state := &pipWindowEnumState{fgHwnd: fgHwnd}
	pipWindowEnumCur = state
	defer func() {
		pipWindowEnumCur = nil
	}()
	// Win32 EnumWindows returns 0 when the callback stops early. The result stays in state.
	_, _, _ = procEnumWindows.Call(pipWindowEnumCB, 0)
	return state.pipPkg, state.pipLabel
}

func windowTitle(hwnd uintptr) string {
	buf := make([]uint16, 256)
	// Win32 GetWindowTextW returns 0 when the window has no title or lookup fails.
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func sessionIdleMs() int64 {
	var lii lastInputInfo
	lii.Size = uint32(unsafe.Sizeof(lii))
	// Win32 GetLastInputInfo returns 0 on failure. The fallback treats the session as active.
	ok, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&lii)))
	if ok == 0 {
		return 0
	}
	// Win32 GetTickCount never fails.
	nowTick, _, _ := procGetTickCount.Call()
	// Unsigned 32-bit subtraction handles the 49.7-day GetTickCount wraparound safely.
	return int64(uint32(nowTick) - lii.Time)
}
