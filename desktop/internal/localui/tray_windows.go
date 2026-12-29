//go:build windows

package localui

import (
	"context"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                     = windows.NewLazySystemDLL("user32.dll")
	shell32                    = windows.NewLazySystemDLL("shell32.dll")
	gdi32                      = windows.NewLazySystemDLL("gdi32.dll")
	kernel32                   = windows.NewLazySystemDLL("kernel32.dll")
	procGetModuleHandleW       = kernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW       = user32.NewProc("RegisterClassExW")
	procCreateWindowExW        = user32.NewProc("CreateWindowExW")
	procDestroyWindow          = user32.NewProc("DestroyWindow")
	procDefWindowProcW         = user32.NewProc("DefWindowProcW")
	procGetMessageW            = user32.NewProc("GetMessageW")
	procTranslateMessage       = user32.NewProc("TranslateMessage")
	procDispatchMessageW       = user32.NewProc("DispatchMessageW")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procPostQuitMessage        = user32.NewProc("PostQuitMessage")
	procRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32.NewProc("AppendMenuW")
	procTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	procDestroyMenu            = user32.NewProc("DestroyMenu")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procCreateIconIndirect     = user32.NewProc("CreateIconIndirect")
	procDestroyIcon            = user32.NewProc("DestroyIcon")
	procLoadIconW              = user32.NewProc("LoadIconW")
	procCreateBitmap           = gdi32.NewProc("CreateBitmap")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
)

const (
	wmNull         = 0x0000
	wmDestroy      = 0x0002
	wmClose        = 0x0010
	wmContextMenu  = 0x007B
	wmLButtonUp    = 0x0202
	wmLButtonDbl   = 0x0203
	wmRButtonUp    = 0x0205
	wmApp          = 0x8000
	wmTrayCallback = wmApp + 1
	wmTrayRefresh  = wmApp + 2

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfDisabled  = 0x00000002
	mfSeparator = 0x00000800

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	tpmNoNotify    = 0x0080

	idiApplication = 32512

	menuCmdOpenUI      = 1001
	menuCmdSyncNow     = 1002
	menuCmdCheckUpdate = 1003
)

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       windows.Handle
	Cursor     windows.Handle
	Background windows.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     windows.Handle
}

type point struct {
	X int32
	Y int32
}

type msg struct {
	Hwnd    windows.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  windows.Handle
	HbmColor windows.Handle
}

type notifyIconDataW struct {
	CbSize           uint32
	Hwnd             windows.Handle
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            windows.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     windows.Handle
}

type winTrayApp struct {
	client            Client
	launcher          uiLauncher
	hwnd              windows.Handle
	taskbarCreatedMsg uint32
	icons             map[trayVisualState]windows.Handle

	mu     sync.RWMutex
	status *StatusSnapshot
}

var (
	activeWinTrayMu sync.Mutex
	activeWinTray   *winTrayApp
)

// RunTray runs the unprivileged Windows system tray icon for a monitored user.
// It exits immediately without showing an icon when the calling user is not monitored.
func RunTray(ctx context.Context, client Client) error {
	initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	initResp, initErr := client.Do(initCtx, ControlRequest{Action: ActionStatus})
	cancel()
	if initErr == nil && !initResp.Monitored {
		return nil
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	app := &winTrayApp{
		client: client,
		icons:  make(map[trayVisualState]windows.Handle),
	}
	if initErr == nil {
		app.status = initResp.Status
	}
	app.icons[trayStateHealthy] = createCircleHIcon(63, 185, 80)
	app.icons[trayStateAttention] = createCircleHIcon(210, 153, 34)
	app.icons[trayStateUnavailable] = createCircleHIcon(139, 148, 158)
	defer func() {
		app.launcher.Close()
		for _, h := range app.icons {
			if h != 0 {
				// Ignore Win32 DestroyIcon return value during tray teardown.
				_, _, _ = procDestroyIcon.Call(uintptr(h))
			}
		}
	}()

	activeWinTrayMu.Lock()
	activeWinTray = app
	activeWinTrayMu.Unlock()
	defer func() {
		activeWinTrayMu.Lock()
		if activeWinTray == app {
			activeWinTray = nil
		}
		activeWinTrayMu.Unlock()
	}()

	// Win32 GetModuleHandleW(0) returns the current process module handle.
	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, err := windows.UTF16PtrFromString("PhoneMonTrayWindowClass")
	if err != nil {
		return err
	}
	title, err := windows.UTF16PtrFromString("PhoneMon")
	if err != nil {
		return err
	}
	tbMsgName, err := windows.UTF16PtrFromString("TaskbarCreated")
	if err != nil {
		return err
	}
	// Win32 RegisterWindowMessageW returns 0 on failure. Zero safely disables Explorer restart re-registration.
	tbMsg, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(tbMsgName)))
	app.taskbarCreatedMsg = uint32(tbMsg)

	wc := wndClassExW{
		Size:      uint32(unsafe.Sizeof(wndClassExW{})),
		WndProc:   syscall.NewCallback(winTrayWndProc),
		Instance:  windows.Handle(hInst),
		ClassName: className,
	}
	// Ignore RegisterClassExW error when the class already exists. CreateWindowExW checks actual failure.
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(title)),
		0,
		0, 0, 0, 0,
		0, 0,
		hInst,
		0,
	)
	if hwnd == 0 {
		return createErr
	}
	app.hwnd = windows.Handle(hwnd)
	app.addOrUpdateIcon(nimAdd)

	pollCtx, pollCancel := context.WithCancel(ctx)
	defer pollCancel()

	go func() {
		<-pollCtx.Done()
		// Ignore PostMessageW error if the tray window already closed.
		_, _, _ = procPostMessageW.Call(uintptr(app.hwnd), wmClose, 0, 0)
	}()

	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-ticker.C:
				reqCtx, reqCancel := context.WithTimeout(pollCtx, 5*time.Second)
				resp, err := client.Do(reqCtx, ControlRequest{Action: ActionStatus})
				reqCancel()
				if err == nil && !resp.Monitored {
					pollCancel()
					return
				}
				app.mu.Lock()
				if err == nil {
					app.status = resp.Status
				} else {
					app.status = nil
				}
				app.mu.Unlock()
				// Ignore PostMessageW error during best-effort tray icon refresh.
				_, _, _ = procPostMessageW.Call(uintptr(app.hwnd), wmTrayRefresh, 0, 0)
			}
		}
	}()

	var m msg
	for {
		// Win32 GetMessageW returns <= 0 on WM_QUIT or error, exiting the message loop.
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		// Win32 TranslateMessage return value only reports whether translation occurred.
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		// Win32 DispatchMessageW return value is the window procedure result and unused here.
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}

func winTrayWndProc(hwnd windows.Handle, message uint32, wParam, lParam uintptr) uintptr {
	activeWinTrayMu.Lock()
	app := activeWinTray
	activeWinTrayMu.Unlock()

	if app != nil && app.taskbarCreatedMsg != 0 && message == app.taskbarCreatedMsg {
		app.addOrUpdateIcon(nimAdd)
		return 0
	}

	switch message {
	case wmTrayRefresh:
		if app != nil {
			app.addOrUpdateIcon(nimModify)
		}
		return 0
	case wmTrayCallback:
		if app != nil {
			switch uint32(lParam) {
			case wmLButtonUp, wmLButtonDbl:
				go func() {
					// Ignore browser open error on asynchronous tray click because tray runs without interactive stderr.
					_ = app.launcher.Open(app.client)
				}()
			case wmRButtonUp, wmContextMenu:
				app.showContextMenu()
			}
		}
		return 0
	case wmClose:
		if app != nil {
			app.deleteIcon()
		}
		// Ignore DestroyWindow return value while handling WM_CLOSE.
		_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		// Win32 PostQuitMessage has no error return value.
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	// Win32 DefWindowProcW returns the default message result directly in ret.
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(message), wParam, lParam)
	return ret
}

func (a *winTrayApp) currentStatus() *StatusSnapshot {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.status == nil {
		return nil
	}
	cp := *a.status
	return &cp
}

func (a *winTrayApp) addOrUpdateIcon(op uintptr) {
	st := a.currentStatus()
	state := classifyTrayState(st)
	icon := a.icons[state]
	if icon == 0 {
		// Win32 LoadIconW returns a standard fallback icon handle or 0.
		h, _, _ := procLoadIconW.Call(0, idiApplication)
		icon = windows.Handle(h)
	}
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.Hwnd = a.hwnd
	nid.UID = 1
	nid.UFlags = nifMessage | nifIcon | nifTip
	nid.UCallbackMessage = wmTrayCallback
	nid.HIcon = icon
	copyUTF16Trunc(nid.SzTip[:], trayTooltipText(st))
	// Ignore Shell_NotifyIconW error while Explorer restarts. TaskbarCreated adds the icon again.
	_, _, _ = procShellNotifyIconW.Call(op, uintptr(unsafe.Pointer(&nid)))
}

func (a *winTrayApp) deleteIcon() {
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.Hwnd = a.hwnd
	nid.UID = 1
	// Ignore Shell_NotifyIconW delete error during tray shutdown.
	_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func (a *winTrayApp) showContextMenu() {
	// Win32 CreatePopupMenu returns 0 on failure, checked immediately below.
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer func() {
		// Ignore DestroyMenu return value during context menu teardown.
		_, _, _ = procDestroyMenu.Call(hMenu)
	}()

	st := a.currentStatus()
	appendMenuString(hMenu, mfString|mfDisabled|mfGrayed, 0, trayStatusHeader(st))
	// Ignore AppendMenuW error for the decorative menu separator.
	_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	appendMenuString(hMenu, mfString, menuCmdOpenUI, "Open Activity && Status")
	appendMenuString(hMenu, mfString, menuCmdSyncNow, "Sync Now")
	updateFlags := uintptr(mfString)
	if st != nil && !st.AutoUpdateEnabled {
		updateFlags |= mfDisabled | mfGrayed
	}
	appendMenuString(hMenu, updateFlags, menuCmdCheckUpdate, "Check for Updates")

	var pt point
	// Ignore GetCursorPos error. Zero coordinates still let TrackPopupMenu open safely.
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// Ignore SetForegroundWindow return value. Win32 needs this call for menu dismissal.
	_, _, _ = procSetForegroundWindow.Call(uintptr(a.hwnd))
	// Win32 TrackPopupMenu with TPM_RETURNCMD returns the selected menu command ID or 0.
	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		tpmRightButton|tpmReturnCmd|tpmNoNotify,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		uintptr(a.hwnd),
		0,
	)
	// Ignore PostMessageW(WM_NULL) error. This message forces Win32 menu task switch cleanup.
	_, _, _ = procPostMessageW.Call(uintptr(a.hwnd), wmNull, 0, 0)

	switch cmd {
	case menuCmdOpenUI:
		go func() {
			// Ignore browser open error on asynchronous menu click because tray runs without interactive stderr.
			_ = a.launcher.Open(a.client)
		}()
	case menuCmdSyncNow:
		go func() {
			reqCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			// Ignore control call error because refreshStatusAsync updates the tray indicator immediately after.
			_, _ = a.client.Do(reqCtx, ControlRequest{Action: ActionSyncNow})
			a.refreshStatusAsync()
		}()
	case menuCmdCheckUpdate:
		go func() {
			reqCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			// Ignore control call error because refreshStatusAsync updates the tray indicator immediately after.
			_, _ = a.client.Do(reqCtx, ControlRequest{Action: ActionTriggerUpdate})
			a.refreshStatusAsync()
		}()
	}
}

func (a *winTrayApp) refreshStatusAsync() {
	reqCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := a.client.Do(reqCtx, ControlRequest{Action: ActionStatus})
	a.mu.Lock()
	if err == nil && resp.Monitored {
		a.status = resp.Status
	}
	a.mu.Unlock()
	// Ignore PostMessageW error during best-effort tray icon refresh.
	_, _, _ = procPostMessageW.Call(uintptr(a.hwnd), wmTrayRefresh, 0, 0)
}

func appendMenuString(hMenu uintptr, flags uintptr, id uintptr, label string) {
	ptr, err := windows.UTF16PtrFromString(label)
	if err != nil {
		return
	}
	// Ignore AppendMenuW error for best-effort tray context menu items.
	_, _, _ = procAppendMenuW.Call(hMenu, flags, id, uintptr(unsafe.Pointer(ptr)))
}

func copyUTF16Trunc(dst []uint16, s string) {
	if len(dst) == 0 {
		return
	}
	u16, err := windows.UTF16FromString(s)
	if err != nil {
		return
	}
	if len(u16) > len(dst) {
		u16 = u16[:len(dst)]
		u16[len(u16)-1] = 0
	}
	copy(dst, u16)
}

func createCircleHIcon(r, g, b byte) windows.Handle {
	pixels := buildCircleIconRGBA(r, g, b, false)
	mask := make([]byte, 16*2) // 16 rows x 16 bits (all 0 = opaque where alpha applies)
	// Win32 CreateBitmap returns 0 on failure, checked immediately below.
	hColor, _, _ := procCreateBitmap.Call(16, 16, 1, 32, uintptr(unsafe.Pointer(&pixels[0])))
	if hColor == 0 {
		return 0
	}
	defer func() {
		// Ignore DeleteObject return value during bitmap cleanup.
		_, _, _ = procDeleteObject.Call(hColor)
	}()
	// Win32 CreateBitmap returns 0 on failure, checked immediately below.
	hMask, _, _ := procCreateBitmap.Call(16, 16, 1, 1, uintptr(unsafe.Pointer(&mask[0])))
	if hMask == 0 {
		return 0
	}
	defer func() {
		// Ignore DeleteObject return value during bitmap cleanup.
		_, _, _ = procDeleteObject.Call(hMask)
	}()
	ii := iconInfo{
		FIcon:    1,
		HbmMask:  windows.Handle(hMask),
		HbmColor: windows.Handle(hColor),
	}
	// Win32 CreateIconIndirect returns 0 on failure. Callers fall back to idiApplication when it returns 0.
	hIcon, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	return windows.Handle(hIcon)
}
