//go:build unix

package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestStreamFileDownloadRejectsSymlinkAndFIFO(t *testing.T) {
	t.Run("symlink rejected", func(t *testing.T) {
		dir := t.TempDir()
		realPath := filepath.Join(dir, "real.bin")
		data := []byte("real-binary-content")
		if err := os.WriteFile(realPath, data, 0o600); err != nil {
			t.Fatalf("write real file: %v", err)
		}
		linkPath := filepath.Join(dir, "link.bin")
		if err := os.Symlink(realPath, linkPath); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		rec := httptest.NewRecorder()
		streamFileDownload(rec, linkPath, "application/octet-stream", "link.bin", int64(len(data)), nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
		}
	})

	t.Run("fifo rejected without blocking", func(t *testing.T) {
		dir := t.TempDir()
		fifoPath := filepath.Join(dir, "pipe.bin")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		rec := httptest.NewRecorder()
		streamFileDownload(rec, fifoPath, "application/octet-stream", "pipe.bin", 0, nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
		}
	})
}
