//go:build windows

package ipc

import (
	"context"
	"os"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"phone_mon/desktop/internal/store"
)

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
		_, _, _ = procDisconnectNamedPipe.Call(uintptr(h))
		_ = windows.CloseHandle(h)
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

	f, err := os.OpenFile(pipeName, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open named pipe: %v", err)
	}
	defer func() { _ = f.Close() }()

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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	want := store.LocalActivitySummary{
		DeviceID:        "win-kid-pipe",
		TotalScreenOnMs: 45 * 60_000,
		AppTotals: []store.LocalAppTotal{
			{PackageName: "win.chrome.exe", AppLabel: "Google Chrome", DurationMs: 30 * 60_000},
		},
	}

	go func() {
		_ = ServeActivityPipe(ctx, func(_ context.Context, sid string) (store.LocalActivitySummary, bool, error) {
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
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	if err != nil {
		if runningUnderWine() {
			t.Skipf("skipping SID-impersonated pipe roundtrip under Wine (ImpersonateNamedPipeClient unsupported): %v", err)
		}
		t.Fatalf("QueryActivity over Windows Named Pipe failed: %v", err)
	}
	if got.DeviceID != want.DeviceID || got.TotalScreenOnMs != want.TotalScreenOnMs || len(got.AppTotals) != 1 {
		t.Fatalf("QueryActivity = %+v, want %+v", got, want)
	}
}
