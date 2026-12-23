//go:build windows

// Package ipc implements SID-authenticated local read-only 7-day activity IPC on Windows
// over a DACL-protected Named Pipe (\\.\pipe\PhoneMonActivity).
package ipc

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"phone_mon/desktop/internal/store"
)

// ActivityPipeName is the Windows Named Pipe path for read-only local 7-day activity queries.
const ActivityPipeName = `\\.\pipe\PhoneMonActivity`

const maxConcurrentPipeClients = 8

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
	pipeAccessDuplex       = 0x00000003
	pipeTypeByte           = 0x00000000
	pipeReadModeByte       = 0x00000000
	pipeWait               = 0x00000000
	pipeUnlimitedInstances = 255
	errPipeConnected       = 535
)

type pipeHandle struct {
	h    windows.Handle
	once sync.Once
}

func (p *pipeHandle) close() {
	p.once.Do(func() {
		// Ignore close error during pipe shutdown or client teardown.
		_ = windows.CloseHandle(p.h)
	})
}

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

	sem := make(chan struct{}, maxConcurrentPipeClients)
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

		ph := &pipeHandle{h: windows.Handle(hPipe)}

		// Close the blocking pipe handle once when ctx is canceled.
		doneWait := make(chan struct{})
		go func(p *pipeHandle) {
			select {
			case <-ctx.Done():
				p.close()
			case <-doneWait:
			}
		}(ph)

		r1, _, connErr := procConnectNamedPipe.Call(hPipe, 0)
		close(doneWait)
		if r1 == 0 && connErr != windows.Errno(errPipeConnected) {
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
			handlePipeClient(ctx, p.h, provider)
		}(ph)
	}
	return nil
}

func handlePipeClient(ctx context.Context, hPipe windows.Handle, provider ActivityProvider) {
	// Win32 requires reading at least one byte from the pipe before calling ImpersonateNamedPipeClient.
	var reqBuf [16]byte
	var nRead uint32
	if err := windows.ReadFile(hPipe, reqBuf[:], &nRead, nil); err != nil || nRead == 0 {
		return
	}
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
	// Ignore write error if the client disconnected before reading the response.
	_ = windows.WriteFile(hPipe, raw, &written, nil)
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

// QueryActivity connects to PhoneMonService's Named Pipe and reads the calling user's 7-day summary.
func QueryActivity() (store.LocalActivitySummary, error) {
	f, err := os.OpenFile(ActivityPipeName, os.O_RDWR, 0)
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
