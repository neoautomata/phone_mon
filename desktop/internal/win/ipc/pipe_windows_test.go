//go:build windows

package ipc

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"phone_mon/desktop/internal/localui"
	"phone_mon/desktop/internal/store"
)

func TestActivityPipeSDDLDeniesCreatePipeInstance(t *testing.T) {
	denyIdx := strings.Index(activityPipeSDDL, "(D;;0x0004;;;AU)")
	allowIdx := strings.Index(activityPipeSDDL, "(A;;GRGW;;;AU)")
	if denyIdx < 0 {
		t.Fatalf("activityPipeSDDL %q does not deny FILE_CREATE_PIPE_INSTANCE (0x0004) to AU", activityPipeSDDL)
	}
	if allowIdx < 0 {
		t.Fatalf("activityPipeSDDL %q does not grant GRGW to AU", activityPipeSDDL)
	}
	if denyIdx >= allowIdx {
		t.Fatalf("activityPipeSDDL %q must deny 0x0004 to AU before granting GRGW", activityPipeSDDL)
	}

	sd, err := windows.SecurityDescriptorFromString(activityPipeSDDL)
	if err != nil {
		t.Fatalf("SecurityDescriptorFromString(%q): %v", activityPipeSDDL, err)
	}
	dacl, defaulted, err := sd.DACL()
	if err != nil {
		t.Fatalf("sd.DACL(): %v", err)
	}
	if dacl == nil || defaulted {
		t.Fatalf("expected explicit non-nil DACL, got dacl=%v defaulted=%v", dacl, defaulted)
	}
}

func runningUnderWine() bool {
	ntdll := windows.NewLazySystemDLL("ntdll.dll")
	return ntdll.NewProc("wine_get_version").Find() == nil
}

func TestNamedPipeOverlappedReadWrite(t *testing.T) {
	pipeName := `\\.\pipe\PhoneMonActivityTestPipe`
	namePtr, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		t.Fatalf("UTF16PtrFromString: %v", err)
	}
	hPipe, _, createErr := procCreateNamedPipeW.Call(
		uintptr(unsafe.Pointer(namePtr)),
		pipeAccessDuplex|fileFlagOverlapped,
		pipeTypeByte|pipeReadModeByte|pipeWait,
		1,
		4096,
		4096,
		0,
		0,
	)
	if windows.Handle(hPipe) == windows.InvalidHandle {
		t.Fatalf("CreateNamedPipeW: %v", createErr)
	}
	h := windows.Handle(hPipe)
	defer func() {
		// Ignore disconnect error because the client may close the pipe first.
		_, _, _ = procDisconnectNamedPipe.Call(uintptr(h))
		if closeErr := windows.CloseHandle(h); closeErr != nil {
			t.Errorf("CloseHandle: %v", closeErr)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	srvErrCh := make(chan error, 1)
	go func() {
		if err := connectPipe(ctx, h); err != nil {
			srvErrCh <- err
			return
		}
		var buf [16]byte
		n, err := readPipeWithTimeout(ctx, h, buf[:], pipeIOTimeout)
		if err != nil {
			srvErrCh <- err
			return
		}
		if string(buf[:n]) != "GET\n" {
			srvErrCh <- os.ErrInvalid
			return
		}
		srvErrCh <- writePipeWithTimeout(ctx, h, []byte("OK\n"), pipeIOTimeout)
	}()

	f, err := openNamedPipe(pipeName)
	if err != nil {
		t.Fatalf("open named pipe: %v", err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			t.Errorf("f.Close: %v", closeErr)
		}
	}()

	if _, err := f.Write([]byte("GET\n")); err != nil {
		t.Fatalf("write named pipe: %v", err)
	}
	var resp [16]byte
	n, err := f.Read(resp[:])
	if err != nil {
		t.Fatalf("read named pipe: %v", err)
	}
	if string(resp[:n]) != "OK\n" {
		t.Fatalf("named pipe response = %q, want %q", string(resp[:n]), "OK\n")
	}
	if err := <-srvErrCh; err != nil {
		t.Fatalf("pipe server error: %v", err)
	}
}

func TestActivityNamedPipeRoundtrip(t *testing.T) {
	if runningUnderWine() {
		// Skip under Wine because Wine does not implement ImpersonateNamedPipeClient for SID authentication.
		t.Skip("skipping SID-impersonated pipe roundtrip under Wine")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	want := store.LocalActivitySummary{
		DeviceID:        "win-kid-pipe",
		TotalScreenOnMs: 45 * 60_000,
		AppTotals: []store.LocalAppTotal{
			{PackageName: "win.chrome.exe", AppLabel: "Google Chrome", DurationMs: 30 * 60_000},
		},
	}

	srvErrCh := make(chan error, 1)
	go func() {
		srvErrCh <- ServeActivityPipe(ctx, func(_ context.Context, sid string) (store.LocalActivitySummary, bool, error) {
			if sid == "" {
				return store.LocalActivitySummary{}, false, nil
			}
			return want, true, nil
		})
	}()

	var got store.LocalActivitySummary
	var err error
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, err = QueryActivity()
		if err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if srvErr := <-srvErrCh; srvErr != nil {
		t.Fatalf("ServeActivityPipe returned error: %v", srvErr)
	}
	if err != nil {
		t.Fatalf("QueryActivity over Windows Named Pipe failed: %v", err)
	}
	if got.DeviceID != want.DeviceID || got.TotalScreenOnMs != want.TotalScreenOnMs || len(got.AppTotals) != 1 {
		t.Fatalf("QueryActivity = %+v, want %+v", got, want)
	}
}

func TestControlPipeRoundtrip(t *testing.T) {
	if runningUnderWine() {
		// Skip under Wine because Wine does not implement ImpersonateNamedPipeClient for SID authentication.
		t.Skip("skipping SID-impersonated control pipe roundtrip under Wine")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srvErrCh := make(chan error, 1)
	go func() {
		srvErrCh <- ServeControlPipe(ctx, nil, func(_ context.Context, sid string, req localui.ControlRequest) localui.ControlResponse {
			if sid == "" {
				return localui.ControlResponse{Monitored: false}
			}
			return localui.ControlResponse{
				Monitored: true,
				Status: &localui.StatusSnapshot{
					DeviceLabel: "Win Test",
					Healthy:     req.Action == localui.ActionStatus,
				},
			}
		})
	}()

	cli := ControlClient{PipeName: ActivityPipeName}
	var resp localui.ControlResponse
	var callErr error
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		reqCtx, reqCancel := context.WithTimeout(ctx, time.Second)
		resp, callErr = cli.Do(reqCtx, localui.ControlRequest{Action: localui.ActionStatus})
		reqCancel()
		if callErr == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if srvErr := <-srvErrCh; srvErr != nil {
		t.Fatalf("ServeControlPipe returned error: %v", srvErr)
	}
	if callErr != nil {
		t.Fatalf("ControlClient.Do over Windows Named Pipe failed: %v", callErr)
	}
	if !resp.Monitored || resp.Status == nil || resp.Status.DeviceLabel != "Win Test" || !resp.Status.Healthy {
		t.Fatalf("unexpected ControlClient response: %+v", resp)
	}
}
