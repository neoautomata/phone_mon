package clientrelease

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeBinary(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write binary %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestResolveLatestAndArtifact(t *testing.T) {
	root := t.TempDir()
	targetDir := filepath.Join(root, "linux-amd64")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	agentHash := writeBinary(t, filepath.Join(targetDir, "phonemon-agentd"), []byte("agentd-elf"))
	ctlHash := writeBinary(t, filepath.Join(targetDir, "phonemonctl"), []byte("ctl-elf"))
	manifest := `{
		"version": "2026.12.21_0900-abc1234",
		"target": "linux-amd64",
		"artifacts": [
			{"name": "phonemon-agentd", "filename": "phonemon-agentd", "sha256": "` + agentHash + `"},
			{"name": "phonemonctl", "filename": "phonemonctl"}
		]
	}`
	if err := os.WriteFile(filepath.Join(targetDir, "latest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	rel, err := ResolveLatest(root, "linux-amd64")
	if err != nil {
		t.Fatalf("ResolveLatest failed: %v", err)
	}
	if rel.Version != "2026.12.21_0900-abc1234" || rel.Target != "linux-amd64" || len(rel.Artifacts) != 2 {
		t.Fatalf("unexpected release: %+v", rel)
	}
	if rel.Artifacts[0].SHA256 != agentHash || rel.Artifacts[1].SHA256 != ctlHash {
		t.Fatalf("unexpected hashes: %+v", rel.Artifacts)
	}

	_, art, err := ResolveArtifact(root, "linux-amd64", "phonemonctl")
	if err != nil {
		t.Fatalf("ResolveArtifact failed: %v", err)
	}
	if art.Name != "phonemonctl" || art.SHA256 != ctlHash {
		t.Fatalf("unexpected artifact: %+v", art)
	}
}

func TestResolveLatestValidation(t *testing.T) {
	root := t.TempDir()

	if _, err := ResolveLatest(root, "darwin-arm64"); !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("expected ErrInvalidTarget, got %v", err)
	}
	if _, _, err := ResolveArtifact(root, "linux-amd64", "evil.bin"); !errors.Is(err, ErrInvalidArtifact) {
		t.Fatalf("expected ErrInvalidArtifact, got %v", err)
	}
	if _, err := ResolveLatest(root, "windows-amd64"); !errors.Is(err, ErrNotAvailable) {
		t.Fatalf("expected ErrNotAvailable, got %v", err)
	}

	targetDir := filepath.Join(root, "windows-amd64")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeBinary(t, filepath.Join(targetDir, "phonemon-winservice.exe"), []byte("win-pe"))
	badManifest := `{"version":"2026.12.21_0900","target":"windows-amd64","artifacts":[{"name":"phonemon-winservice.exe","filename":"phonemon-winservice.exe","sha256":"0000000000000000000000000000000000000000000000000000000000000000"}]}`
	if err := os.WriteFile(filepath.Join(targetDir, "latest.json"), []byte(badManifest), 0o600); err != nil {
		t.Fatalf("write bad manifest: %v", err)
	}
	if _, err := ResolveLatest(root, "windows-amd64"); err == nil {
		t.Fatalf("expected error for sha256 mismatch")
	}
}

func TestResolveBundle(t *testing.T) {
	root := t.TempDir()
	linuxDir := filepath.Join(root, "linux-amd64")
	if err := os.MkdirAll(linuxDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeBinary(t, filepath.Join(linuxDir, "phonemon-agentd"), []byte("agentd-elf"))
	bundleHash := writeBinary(t, filepath.Join(linuxDir, "phonemon-linux-amd64-2026.12.22.tar.gz"), []byte("gzip-tar"))
	manifest := `{
		"version": "2026.12.22_1200",
		"target": "linux-amd64",
		"artifacts": [{"name": "phonemon-agentd", "filename": "phonemon-agentd"}],
		"bundle": {"filename": "phonemon-linux-amd64-2026.12.22.tar.gz", "sha256": "` + bundleHash + `"}
	}`
	if err := os.WriteFile(filepath.Join(linuxDir, "latest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	rel, bundle, err := ResolveBundle(root, "linux-amd64")
	if err != nil {
		t.Fatalf("ResolveBundle failed: %v", err)
	}
	if rel.Version != "2026.12.22_1200" || bundle.Name != "bundle" || bundle.SHA256 != bundleHash {
		t.Fatalf("unexpected bundle: %+v", bundle)
	}

	// Wrong extension for Linux (.zip) must be rejected.
	writeBinary(t, filepath.Join(linuxDir, "phonemon-linux-amd64.zip"), []byte("zip-bytes"))
	badExtManifest := `{
		"version": "2026.12.22_1200",
		"target": "linux-amd64",
		"artifacts": [{"name": "phonemon-agentd", "filename": "phonemon-agentd"}],
		"bundle": {"filename": "phonemon-linux-amd64.zip"}
	}`
	if err := os.WriteFile(filepath.Join(linuxDir, "latest.json"), []byte(badExtManifest), 0o600); err != nil {
		t.Fatalf("write bad ext manifest: %v", err)
	}
	if _, _, err := ResolveBundle(root, "linux-amd64"); err == nil {
		t.Fatalf("expected error for .zip bundle on linux target")
	}
}

func TestResolveLatestSortsArtifactsByFilename(t *testing.T) {
	root := t.TempDir()
	linuxDir := filepath.Join(root, "linux-amd64")
	if err := os.MkdirAll(linuxDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeBinary(t, filepath.Join(linuxDir, "phonemon-agentd"), []byte("agentd"))
	writeBinary(t, filepath.Join(linuxDir, "phonemonctl"), []byte("ctl"))
	// List phonemonctl before phonemon-agentd in manifest JSON. ResolveLatest sorts output A-Z by filename.
	manifest := `{
		"version": "2026.12.23_1000",
		"target": "linux-amd64",
		"artifacts": [
			{"name": "phonemonctl", "filename": "phonemonctl"},
			{"name": "phonemon-agentd", "filename": "phonemon-agentd"}
		]
	}`
	if err := os.WriteFile(filepath.Join(linuxDir, "latest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	rel, err := ResolveLatest(root, "linux-amd64")
	if err != nil {
		t.Fatalf("ResolveLatest failed: %v", err)
	}
	if len(rel.Artifacts) != 2 {
		t.Fatalf("len(Artifacts) = %d, want 2", len(rel.Artifacts))
	}
	if rel.Artifacts[0].Filename != "phonemon-agentd" || rel.Artifacts[1].Filename != "phonemonctl" {
		t.Fatalf("unexpected artifact order: %+v", rel.Artifacts)
	}
}

func TestResolveLatestRejectsSymlinkDirectoriesWithTrailingSlash(t *testing.T) {
	realRoot := t.TempDir()
	linuxDir := filepath.Join(realRoot, "linux-amd64")
	if err := os.MkdirAll(linuxDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	writeBinary(t, filepath.Join(linuxDir, "phonemon-agentd"), []byte("agentd"))
	manifest := `{
		"version": "2026.12.23_1000",
		"target": "linux-amd64",
		"artifacts": [{"name": "phonemon-agentd", "filename": "phonemon-agentd"}]
	}`
	if err := os.WriteFile(filepath.Join(linuxDir, "latest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	linkRoot := filepath.Join(t.TempDir(), "updates-link")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Fatalf("symlink updates root: %v", err)
	}
	if _, err := ResolveLatest(linkRoot, "linux-amd64"); err == nil {
		t.Fatalf("expected error for symlink updates directory")
	}
	if _, err := ResolveLatest(linkRoot+string(os.PathSeparator), "linux-amd64"); err == nil {
		t.Fatalf("expected error for symlink updates directory with trailing slash")
	}
}
