//go:build unix

package apkrelease

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestResolveLatestRejectsSymlinkAndFIFOManifestAndAPK(t *testing.T) {
	t.Run("symlink latest.json", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeAPK(t, filepath.Join(dir, "app.apk"), []byte("apk"))
		realManifest := filepath.Join(t.TempDir(), "real.json")
		if err := os.WriteFile(realManifest, []byte(`{"version":"2026.12.28_1000","filename":"app.apk"}`), 0o600); err != nil {
			t.Fatalf("write real manifest: %v", err)
		}
		if err := os.Symlink(realManifest, filepath.Join(dir, "latest.json")); err != nil {
			t.Fatalf("symlink manifest: %v", err)
		}
		if _, err := ResolveLatest(dir); err == nil {
			t.Fatalf("expected error for symlink latest.json")
		}
	})

	t.Run("symlink apk target", func(t *testing.T) {
		dir := t.TempDir()
		realAPK := filepath.Join(t.TempDir(), "real.apk")
		writeFakeAPK(t, realAPK, []byte("apk"))
		if err := os.Symlink(realAPK, filepath.Join(dir, "app.apk")); err != nil {
			t.Fatalf("symlink apk: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "latest.json"), []byte(`{"version":"2026.12.28_1000","filename":"app.apk"}`), 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		if _, err := ResolveLatest(dir); err == nil {
			t.Fatalf("expected error for symlink apk")
		}
	})

	t.Run("fifo latest.json does not block", func(t *testing.T) {
		dir := t.TempDir()
		fifoPath := filepath.Join(dir, "latest.json")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo latest.json: %v", err)
		}
		if _, err := ResolveLatest(dir); err == nil {
			t.Fatalf("expected error for FIFO latest.json")
		}
		if f, err := openNoFollowReadOnly(fifoPath); err == nil {
			info, statErr := f.Stat()
			if closeErr := f.Close(); closeErr != nil {
				t.Fatalf("close fifo: %v", closeErr)
			}
			if statErr != nil {
				t.Fatalf("stat fifo: %v", statErr)
			}
			if info.Mode().IsRegular() {
				t.Fatalf("expected FIFO to be non-regular")
			}
		}
	})

	t.Run("fifo apk does not block", func(t *testing.T) {
		dir := t.TempDir()
		fifoPath := filepath.Join(dir, "app.apk")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo app.apk: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "latest.json"), []byte(`{"version":"2026.12.28_1000","filename":"app.apk"}`), 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		if _, err := ResolveLatest(dir); err == nil {
			t.Fatalf("expected error for FIFO apk")
		}
	})
}
