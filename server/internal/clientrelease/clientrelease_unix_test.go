//go:build unix

package clientrelease

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestResolveLatestRejectsSymlinkAndFIFOManifestAndArtifact(t *testing.T) {
	t.Run("symlink latest.json", func(t *testing.T) {
		root := t.TempDir()
		targetDir := filepath.Join(root, "linux-amd64")
		if err := os.MkdirAll(targetDir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		writeBinary(t, filepath.Join(targetDir, "phonemon-agentd"), []byte("agentd"))
		realManifest := filepath.Join(t.TempDir(), "real.json")
		manifest := `{"version":"2026.12.28_1000","target":"linux-amd64","artifacts":[{"name":"phonemon-agentd","filename":"phonemon-agentd"}]}`
		if err := os.WriteFile(realManifest, []byte(manifest), 0o600); err != nil {
			t.Fatalf("write real manifest: %v", err)
		}
		if err := os.Symlink(realManifest, filepath.Join(targetDir, "latest.json")); err != nil {
			t.Fatalf("symlink manifest: %v", err)
		}
		if _, err := ResolveLatest(root, "linux-amd64"); err == nil {
			t.Fatalf("expected error for symlink latest.json")
		}
	})

	t.Run("symlink artifact", func(t *testing.T) {
		root := t.TempDir()
		targetDir := filepath.Join(root, "linux-amd64")
		if err := os.MkdirAll(targetDir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		realBin := filepath.Join(t.TempDir(), "real-agentd")
		writeBinary(t, realBin, []byte("agentd"))
		if err := os.Symlink(realBin, filepath.Join(targetDir, "phonemon-agentd")); err != nil {
			t.Fatalf("symlink artifact: %v", err)
		}
		manifest := `{"version":"2026.12.28_1000","target":"linux-amd64","artifacts":[{"name":"phonemon-agentd","filename":"phonemon-agentd"}]}`
		if err := os.WriteFile(filepath.Join(targetDir, "latest.json"), []byte(manifest), 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		if _, err := ResolveLatest(root, "linux-amd64"); err == nil {
			t.Fatalf("expected error for symlink artifact")
		}
	})

	t.Run("fifo latest.json does not block", func(t *testing.T) {
		root := t.TempDir()
		targetDir := filepath.Join(root, "linux-amd64")
		if err := os.MkdirAll(targetDir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		fifoPath := filepath.Join(targetDir, "latest.json")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo latest.json: %v", err)
		}
		if _, err := ResolveLatest(root, "linux-amd64"); err == nil {
			t.Fatalf("expected error for FIFO latest.json")
		}
	})

	t.Run("fifo artifact does not block", func(t *testing.T) {
		root := t.TempDir()
		targetDir := filepath.Join(root, "linux-amd64")
		if err := os.MkdirAll(targetDir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		fifoPath := filepath.Join(targetDir, "phonemon-agentd")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo artifact: %v", err)
		}
		manifest := `{"version":"2026.12.28_1000","target":"linux-amd64","artifacts":[{"name":"phonemon-agentd","filename":"phonemon-agentd"}]}`
		if err := os.WriteFile(filepath.Join(targetDir, "latest.json"), []byte(manifest), 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		if _, err := ResolveLatest(root, "linux-amd64"); err == nil {
			t.Fatalf("expected error for FIFO artifact")
		}
	})
}
