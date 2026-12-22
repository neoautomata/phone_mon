//go:build windows

// Package ipc implements SID-authenticated local read-only 7-day activity IPC on Windows
// over a DACL-protected Named Pipe (\\.\pipe\PhoneMonActivity).
package ipc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"

	"phone_mon/desktop/internal/store"
)

// ActivityPipeName is the Windows Named Pipe path for read-only local 7-day activity queries.
const ActivityPipeName = `\\.\pipe\PhoneMonActivity`

var (
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	procCreateNamedPipeW    = kernel32.NewProc("CreateNamedPipeW")
	procConnectNamedPipe    = kernel32.NewProc("ConnectNamedPipe")
	procDisconnectNamedPipe = kernel32.NewProc("DisconnectNamedPipe")
	procFlushFileBuffers    = kernel32.NewProc("FlushFileBuffers")

	advapi32                 = windows.NewLazySystemDLL("advapi32.dll")
	procImpersonateNamedPipe = advapi32.NewProc("ImpersonateNamedPipeClient")
	procRevertToSelf         = advapi32.NewProc("RevertToSelf")
)

const (
	pipeAccessDuplex       = 0x00000003
	pipeTypeByte           = 0x00000000
	pipeReadModeByte       = 0x00000000
	pipeWait               = 0x00000000
	pipeUnlimitedInstances = 255
	errPipeConnected       = 535
)

// ActivityProvider returns the 7-day privacy-scoped activity summary for sidStr.
type ActivityProvider func(ctx context.Context, sidStr string) (store.LocalActivitySummary, bool, error)

// ServeActivityPipe listens on ActivityPipeName and serves per-SID 7-day activity summaries.
// It authenticates each caller using ImpersonateNamedPipeClient + OpenThreadToken so standard
// users can read only their own activity.
func ServeActivityPipe(ctx context.Context, provider ActivityProvider) error {
	// Grant SYSTEM full control and Authenticated Users read/write so monitored users can connect.
	sd, err := windows.SecurityDescriptorFromString("D:(A;;GA;;;SY)(A;;GRGW;;;AU)")
	if err != nil {
		return fmt.Errorf("build pipe security descriptor: %w", err)
	}
	pipeNamePtr, err := windows.UTF16PtrFromString(ActivityPipeName)
	if err != nil {
		return err
	}

	for ctx.Err() == nil {
		sa := windows.SecurityAttributes{
			Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
			SecurityDescriptor: sd,
		}
		hPipe, _, createErr := procCreateNamedPipeW.Call(
			uintptr(unsafe.Pointer(pipeNamePtr)),
			pipeAccessDuplex,
			pipeTypeByte|pipeReadModeByte|pipeWait,
			pipeUnlimitedInstances,
			64*1024,
			4096,
			0,
			uintptr(unsafe.Pointer(&sa)),
		)
		if windows.Handle(hPipe) == windows.InvalidHandle {
			return fmt.Errorf("CreateNamedPipeW: %w", createErr)
		}

		// Close the blocking pipe handle when ctx is canceled.
		doneWait := make(chan struct{})
		go func(h windows.Handle) {
			select {
			case <-ctx.Done():
				_ = windows.CloseHandle(h)
			case <-doneWait:
			}
		}(windows.Handle(hPipe))

		r1, _, connErr := procConnectNamedPipe.Call(hPipe, 0)
		close(doneWait)
		if r1 == 0 && connErr != windows.Errno(errPipeConnected) {
			_ = windows.CloseHandle(windows.Handle(hPipe))
			if ctx.Err() != nil {
				return nil
			}
			continue
		}

		handlePipeClient(ctx, windows.Handle(hPipe), provider)
		_, _, _ = procFlushFileBuffers.Call(hPipe)
		_, _, _ = procDisconnectNamedPipe.Call(hPipe)
		_ = windows.CloseHandle(windows.Handle(hPipe))
	}
	return nil
}

func handlePipeClient(ctx context.Context, hPipe windows.Handle, provider ActivityProvider) {
	sidStr, err := impersonatedClientSID(hPipe)
	if err != nil || sidStr == "" {
		return
	}
	summary, ok, err := provider(ctx, sidStr)
	if err != nil || !ok {
		return
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	var written uint32
	_ = windows.WriteFile(hPipe, raw, &written, nil)
}

func impersonatedClientSID(hPipe windows.Handle) (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	r1, _, err := procImpersonateNamedPipe.Call(uintptr(hPipe))
	if r1 == 0 {
		return "", fmt.Errorf("ImpersonateNamedPipeClient: %w", err)
	}
	defer func() {
		_, _, _ = procRevertToSelf.Call()
	}()

	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &token); err != nil {
		return "", fmt.Errorf("OpenThreadToken: %w", err)
	}
	defer func() {
		_ = token.Close()
	}()
	tu, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return tu.User.Sid.String(), nil
}

// QueryActivity connects to PhoneMonService's Named Pipe and reads the calling user's 7-day summary.
func QueryActivity() (store.LocalActivitySummary, error) {
	f, err := os.OpenFile(ActivityPipeName, os.O_RDWR, 0)
	if err != nil {
		return store.LocalActivitySummary{}, fmt.Errorf("connect to %s: %w", ActivityPipeName, err)
	}
	defer func() {
		_ = f.Close()
	}()
	var summary store.LocalActivitySummary
	if err := json.NewDecoder(f).Decode(&summary); err != nil {
		return store.LocalActivitySummary{}, fmt.Errorf("decode activity response: %w", err)
	}
	return summary, nil
}
