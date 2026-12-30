package clientrelease

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestInspectArtifactFileHashCacheReuseAndInvalidation(t *testing.T) {
	artifactHashCache.reset()
	dir := t.TempDir()
	binPath := filepath.Join(dir, "phonemon-agentd")
	hash1 := writeBinary(t, binPath, []byte("binary-v1"))

	size1, got1, err := inspectArtifactFile(binPath)
	if err != nil {
		t.Fatalf("first inspectArtifactFile failed: %v", err)
	}
	if size1 != int64(len("binary-v1")) || got1 != hash1 {
		t.Fatalf("first inspect got (%d, %q), want (%d, %q)", size1, got1, len("binary-v1"), hash1)
	}
	hits, misses, _ := artifactHashCache.stats()
	if hits != 0 || misses != 1 {
		t.Fatalf("after first inspect: hits=%d misses=%d, want 0/1", hits, misses)
	}

	// Second call on the unchanged file must reuse the cached digest.
	size2, got2, err := inspectArtifactFile(binPath)
	if err != nil {
		t.Fatalf("second inspectArtifactFile failed: %v", err)
	}
	if size2 != size1 || got2 != hash1 {
		t.Fatalf("second inspect got (%d, %q), want (%d, %q)", size2, got2, size1, hash1)
	}
	hits, misses, _ = artifactHashCache.stats()
	if hits != 1 || misses != 1 {
		t.Fatalf("after second inspect: hits=%d misses=%d, want 1/1", hits, misses)
	}

	// Updating mtime must invalidate the cached entry even when size is unchanged.
	newMtime := time.Now().Add(2 * time.Second).UTC().Truncate(time.Second)
	if err := os.Chtimes(binPath, newMtime, newMtime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if _, got3, err := inspectArtifactFile(binPath); err != nil || got3 != hash1 {
		t.Fatalf("inspect after mtime change got (%q, %v), want (%q, nil)", got3, err, hash1)
	}
	hits, misses, _ = artifactHashCache.stats()
	if hits != 1 || misses != 2 {
		t.Fatalf("after mtime change: hits=%d misses=%d, want 1/2", hits, misses)
	}

	// Changing file content and size must recompute the SHA-256 digest.
	hash2 := writeBinary(t, binPath, []byte("binary-v2-longer"))
	size4, got4, err := inspectArtifactFile(binPath)
	if err != nil {
		t.Fatalf("inspect after content change failed: %v", err)
	}
	if size4 != int64(len("binary-v2-longer")) || got4 != hash2 {
		t.Fatalf("after content change got (%d, %q), want (%d, %q)", size4, got4, len("binary-v2-longer"), hash2)
	}
	hits, misses, _ = artifactHashCache.stats()
	if hits != 1 || misses != 3 {
		t.Fatalf("after content change: hits=%d misses=%d, want 1/3", hits, misses)
	}

	// Cache size stays bounded at maxHashCacheEntries.
	for i := 0; i < maxHashCacheEntries+5; i++ {
		artifactHashCache.put(hashCacheKey{path: binPath, size: int64(i + 1)}, hashCacheEntry{size: int64(i + 1), sha256: hash2})
	}
	_, _, cacheSize := artifactHashCache.stats()
	if cacheSize > maxHashCacheEntries {
		t.Fatalf("cacheSize = %d, exceeds bound %d", cacheSize, maxHashCacheEntries)
	}
}
