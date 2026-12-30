//go:build windows

// Package ipc implements SID-authenticated local read-only 7-day activity IPC on Windows
// over a DACL-protected Named Pipe (\\.\pipe\PhoneMonActivity).
package ipc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"phone_mon/desktop/internal/localui"
	"phone_mon/desktop/internal/store"
)

// ActivityPipeName is the Windows Named Pipe path for read-only local 7-day activity queries.
const ActivityPipeName = `\\.\pipe\PhoneMonActivity`

const (
	maxConcurrentPipeClients = 8
	pipeIOTimeout            = 5 * time.Second
	// Grant SYSTEM full control, deny FILE_CREATE_PIPE_INSTANCE (0x0004) to Authenticated Users,
	// and grant Authenticated Users read/write so monitored users can connect without creating instances.
	activityPipeSDDL = "D:(A;;GA;;;SY)(D;;0x0004;;;AU)(A;;GRGW;;;AU)"
)

var (
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	procCreateNamedPipeW    = kernel32.NewProc("CreateNamedPipeW")
	procConnectNamedPipe    = kernel32.NewProc("ConnectNamedPipe")
	procDisconnectNamedPipe = kernel32.NewProc("DisconnectNamedPipe")

	advapi32                 = windows.NewLazySystemDLL("advapi32.dll")
	procImpersonateNamedPipe = advapi32.NewProc("ImpersonateNamedPipeClient")
	procRevertToSelf         = advapi32.NewProc("RevertToSelf")
)

const (
	pipeAccessDuplex          = 0x00000003
	fileFlagFirstPipeInstance = 0x00080000
	fileFlagOverlapped        = 0x40000000
	pipeTypeByte              = 0x00000000
	pipeReadModeByte          = 0x00000000
	pipeWait                  = 0x00000000
	pipeRejectRemoteClients   = 0x00000008
	pipeUnlimitedInstances    = 255
)

type pipeHandle struct {
	h    windows.Handle
	once sync.Once
}

func (p *pipeHandle) close() {
	p.once.Do(func() {
		// Ignore close error during pipe shutdown or client disconnect.
		_ = windows.CloseHandle(p.h)
	})
}

// ActivityProvider returns the 7-day privacy-scoped activity summary for sidStr.
type ActivityProvider func(ctx context.Context, sidStr string) (store.LocalActivitySummary, bool, error)

// ServeActivityPipe listens on ActivityPipeName and serves per-SID 7-day activity summaries.
// It authenticates each caller using ImpersonateNamedPipeClient and OpenThreadToken so standard
// users can read only their own activity.
func ServeActivityPipe(ctx context.Context, provider ActivityProvider) error {
	return ServeControlPipe(ctx, provider, nil)
}

// ServeControlPipe listens on ActivityPipeName and serves both legacy 7-day activity queries
// ("GET\n") and JSON control requests ({"action":...}\n) authenticated by caller SID.
func ServeControlPipe(ctx context.Context, provider ActivityProvider, controlHandler localui.ControlHandler) error {
	sd, err := windows.SecurityDescriptorFromString(activityPipeSDDL)
	if err != nil {
		return fmt.Errorf("build pipe security descriptor: %w", err)
	}
	pipeNamePtr, err := windows.UTF16PtrFromString(ActivityPipeName)
	if err != nil {
		return err
	}

	sem := make(chan struct{}, maxConcurrentPipeClients)
	firstInstance := true
	for ctx.Err() == nil {
		sa := windows.SecurityAttributes{
			Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
			SecurityDescriptor: sd,
		}
		openMode := uintptr(pipeAccessDuplex | fileFlagOverlapped)
		if firstInstance {
			openMode |= fileFlagFirstPipeInstance
		}
		hPipe, _, createErr := procCreateNamedPipeW.Call(
			uintptr(unsafe.Pointer(pipeNamePtr)),
			openMode,
			pipeTypeByte|pipeReadModeByte|pipeWait|pipeRejectRemoteClients,
			pipeUnlimitedInstances,
			64*1024,
			4096,
			0,
			uintptr(unsafe.Pointer(&sa)),
		)
		if windows.Handle(hPipe) == windows.InvalidHandle {
			return fmt.Errorf("CreateNamedPipeW: %w", createErr)
		}
		firstInstance = false

		ph := &pipeHandle{h: windows.Handle(hPipe)}
		if err := connectPipe(ctx, ph.h); err != nil {
			ph.close()
			if ctx.Err() != nil {
				return nil
			}
			continue
		}

		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			ph.close()
			return nil
		}

		go func(p *pipeHandle) {
			defer func() {
				// Ignore disconnect error because the client may close the pipe first.
				_, _, _ = procDisconnectNamedPipe.Call(uintptr(p.h))
				p.close()
				<-sem
			}()
			handlePipeClient(ctx, p.h, provider, controlHandler)
		}(ph)
	}
	return nil
}

func connectPipe(ctx context.Context, h windows.Handle) error {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return fmt.Errorf("CreateEvent: %w", err)
	}
	defer func() {
		// Ignore close error on the temporary overlapped connect event handle.
		_ = windows.CloseHandle(ev)
	}()

	ov := &windows.Overlapped{HEvent: ev}
	r1, _, connErr := procConnectNamedPipe.Call(uintptr(h), uintptr(unsafe.Pointer(ov)))
	if r1 != 0 || connErr == windows.ERROR_PIPE_CONNECTED {
		return nil
	}
	if connErr != windows.ERROR_IO_PENDING {
		return connErr
	}
	_, err = waitOverlapped(ctx, h, ov)
	return err
}

func waitOverlapped(ctx context.Context, h windows.Handle, ov *windows.Overlapped) (uint32, error) {
	stopCancel := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			// Ignore CancelIoEx error when the overlapped operation already completed.
			_ = windows.CancelIoEx(h, ov)
		case <-stopCancel:
		}
	}()

	event, waitErr := windows.WaitForSingleObject(ov.HEvent, windows.INFINITE)
	close(stopCancel)
	<-cancelDone
	if waitErr != nil {
		return 0, waitErr
	}
	if event != windows.WAIT_OBJECT_0 {
		return 0, fmt.Errorf("WaitForSingleObject returned 0x%x", event)
	}
	var transferred uint32
	if err := windows.GetOverlappedResult(h, ov, &transferred, true); err != nil {
		return 0, err
	}
	return transferred, nil
}

func readPipeWithTimeout(ctx context.Context, h windows.Handle, buf []byte, timeout time.Duration) (uint32, error) {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer func() {
		// Ignore close error on the temporary overlapped read event handle.
		_ = windows.CloseHandle(ev)
	}()

	ov := &windows.Overlapped{HEvent: ev}
	var n uint32
	err = windows.ReadFile(h, buf, &n, ov)
	if err == nil {
		return n, nil
	}
	if err != windows.ERROR_IO_PENDING {
		return 0, err
	}
	ioCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return waitOverlapped(ioCtx, h, ov)
}

func writePipeWithTimeout(ctx context.Context, h windows.Handle, data []byte, timeout time.Duration) error {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer func() {
		// Ignore close error on the temporary overlapped write event handle.
		_ = windows.CloseHandle(ev)
	}()

	ov := &windows.Overlapped{HEvent: ev}
	var written uint32
	err = windows.WriteFile(h, data, &written, ov)
	if err == nil {
		return nil
	}
	if err != windows.ERROR_IO_PENDING {
		return err
	}
	ioCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err = waitOverlapped(ioCtx, h, ov)
	return err
}

func handlePipeClient(ctx context.Context, hPipe windows.Handle, provider ActivityProvider, controlHandler localui.ControlHandler) {
	// Win32 requires reading at least one byte from the pipe before calling ImpersonateNamedPipeClient.
	var reqBuf [4096]byte
	nRead, err := readPipeWithTimeout(ctx, hPipe, reqBuf[:], pipeIOTimeout)
	if err != nil || nRead == 0 {
		return
	}
	sidStr, err := impersonatedClientSID(hPipe)
	if err != nil || sidStr == "" {
		return
	}

	trimmed := bytes.TrimSpace(reqBuf[:nRead])
	if controlHandler != nil && bytes.HasPrefix(trimmed, []byte("{")) {
		var req localui.ControlRequest
		if err := json.Unmarshal(trimmed, &req); err != nil {
			resp := localui.ControlResponse{Error: "invalid request"}
			if raw, mErr := json.Marshal(resp); mErr == nil {
				// Ignore write error if the client disconnected before reading the error response.
				_ = writePipeWithTimeout(ctx, hPipe, append(raw, '\n'), pipeIOTimeout)
			}
			return
		}
		reqTimeout := 60 * time.Second
		if req.Action == localui.ActionTriggerUpdate {
			reqTimeout = 3*time.Minute + 5*time.Second
		}
		clientCtx, cancel := context.WithTimeout(ctx, reqTimeout)
		defer cancel()
		resp := controlHandler(clientCtx, sidStr, req)
		raw, err := json.Marshal(resp)
		if err != nil {
			return
		}
		raw = append(raw, '\n')
		// Ignore write error if the client disconnected before reading the response.
		_ = writePipeWithTimeout(ctx, hPipe, raw, pipeIOTimeout)
		return
	}

	if provider == nil {
		return
	}
	clientCtx, cancel := context.WithTimeout(ctx, pipeIOTimeout)
	defer cancel()
	summary, ok, err := provider(clientCtx, sidStr)
	if err != nil || !ok {
		return
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	// Ignore write error if the client disconnected before reading the response.
	_ = writePipeWithTimeout(ctx, hPipe, raw, pipeIOTimeout)
}

func impersonatedClientSID(hPipe windows.Handle) (string, error) {
	runtime.LockOSThread()
	unlock := true
	defer func() {
		if unlock {
			runtime.UnlockOSThread()
		}
	}()

	r1, _, err := procImpersonateNamedPipe.Call(uintptr(hPipe))
	if r1 == 0 {
		return "", fmt.Errorf("ImpersonateNamedPipeClient: %w", err)
	}
	defer func() {
		rRev, _, revErr := procRevertToSelf.Call()
		if rRev == 0 {
			unlock = false
			log.Fatalf("RevertToSelf failed: %v", revErr)
		}
	}()

	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &token); err != nil {
		return "", fmt.Errorf("OpenThreadToken: %w", err)
	}
	defer func() {
		// Ignore close error after reading the caller SID from the thread token.
		_ = token.Close()
	}()
	tu, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return tu.User.Sid.String(), nil
}

func openNamedPipe(name string) (*os.File, error) {
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		namePtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION,
		0,
	)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), name), nil
}

// QueryActivity connects to PhoneMonService's Named Pipe and reads the calling user's 7-day summary.
func QueryActivity() (store.LocalActivitySummary, error) {
	f, err := openNamedPipe(ActivityPipeName)
	if err != nil {
		return store.LocalActivitySummary{}, fmt.Errorf("connect to %s: %w", ActivityPipeName, err)
	}
	defer func() {
		// Ignore close error after reading or failing to read the pipe response.
		_ = f.Close()
	}()
	if _, err := f.Write([]byte("GET\n")); err != nil {
		return store.LocalActivitySummary{}, fmt.Errorf("write activity request: %w", err)
	}
	var summary store.LocalActivitySummary
	if err := json.NewDecoder(f).Decode(&summary); err != nil {
		return store.LocalActivitySummary{}, fmt.Errorf("decode activity response: %w", err)
	}
	return summary, nil
}

// ControlClient sends authenticated local UI control commands over the Windows Named Pipe.
type ControlClient struct {
	PipeName string
}

// Do sends req to PhoneMonService and decodes the authenticated ControlResponse.
func (c ControlClient) Do(ctx context.Context, req localui.ControlRequest) (localui.ControlResponse, error) {
	if err := ctx.Err(); err != nil {
		return localui.ControlResponse{}, err
	}
	name := c.PipeName
	if name == "" {
		name = ActivityPipeName
	}
	f, err := openNamedPipe(name)
	if err != nil {
		return localui.ControlResponse{}, fmt.Errorf("connect to %s: %w", name, err)
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			// Closing the pipe file unblocks any pending read or write when ctx cancels.
			_ = f.Close()
		case <-done:
		}
	}()
	defer func() {
		close(done)
		// Ignore close error after reading or failing to read the pipe response.
		_ = f.Close()
	}()

	payload, err := json.Marshal(req)
	if err != nil {
		return localui.ControlResponse{}, fmt.Errorf("encode control request: %w", err)
	}
	payload = append(payload, '\n')
	if _, err := f.Write(payload); err != nil {
		return localui.ControlResponse{}, fmt.Errorf("write control request: %w", err)
	}
	var resp localui.ControlResponse
	if err := json.NewDecoder(f).Decode(&resp); err != nil {
		return localui.ControlResponse{}, fmt.Errorf("decode control response: %w", err)
	}
	return resp, nil
}
