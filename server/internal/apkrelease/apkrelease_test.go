package apkrelease

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFakeAPK(t *testing.T, path string, payload []byte) string {
	t.Helper()
	data := append([]byte{'P', 'K', 0x03, 0x04}, payload...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write fake apk %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestResolveLatestEmptyOrMissingDir(t *testing.T) {
	if _, err := ResolveLatest(""); !errors.Is(err, ErrNotAvailable) {
		t.Fatalf("expected ErrNotAvailable for empty dir, got %v", err)
	}
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := ResolveLatest(missing); !errors.Is(err, ErrNotAvailable) {
		t.Fatalf("expected ErrNotAvailable for missing dir, got %v", err)
	}
	emptyDir := t.TempDir()
	if _, err := ResolveLatest(emptyDir); !errors.Is(err, ErrNotAvailable) {
		t.Fatalf("expected ErrNotAvailable for empty dir, got %v", err)
	}
}

func TestResolveLatestFromDirectoryPicksNewestVersion(t *testing.T) {
	dir := t.TempDir()
	writeFakeAPK(t, filepath.Join(dir, "phonemon-2026.12.20_1000-aaaa111.apk"), []byte("old"))
	wantHash := writeFakeAPK(t, filepath.Join(dir, "phonemon-2026.12.21_0815-BEEF222.apk"), []byte("new-apk"))
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignore"), 0o600); err != nil {
		t.Fatalf("write notes: %v", err)
	}

	rel, err := ResolveLatest(dir)
	if err != nil {
		t.Fatalf("ResolveLatest failed: %v", err)
	}
	if rel.Version != "2026.12.21_0815-beef222" {
		t.Fatalf("got version %q, want 2026.12.21_0815-beef222", rel.Version)
	}
	if rel.Filename != "phonemon-2026.12.21_0815-BEEF222.apk" {
		t.Fatalf("got filename %q", rel.Filename)
	}
	if rel.SHA256 != wantHash {
		t.Fatalf("got sha256 %q, want %q", rel.SHA256, wantHash)
	}
	if rel.SizeBytes != int64(4+len("new-apk")) {
		t.Fatalf("got size %d, want %d", rel.SizeBytes, 4+len("new-apk"))
	}
}

func TestResolveLatestFallsBackToModTimeWhenFilenameHasNoVersion(t *testing.T) {
	dir := t.TempDir()
	apkPath := filepath.Join(dir, "phonemon-release.apk")
	writeFakeAPK(t, apkPath, []byte("apk"))
	fixed := time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC)
	if err := os.Chtimes(apkPath, fixed, fixed); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	rel, err := ResolveLatest(dir)
	if err != nil {
		t.Fatalf("ResolveLatest failed: %v", err)
	}
	if rel.Version != "2026.12.21_0930" {
		t.Fatalf("got version %q, want 2026.12.21_0930", rel.Version)
	}
}

func TestResolveLatestFromManifestAndValidation(t *testing.T) {
	dir := t.TempDir()
	wantHash := writeFakeAPK(t, filepath.Join(dir, "app.apk"), []byte("manifest-apk"))
	manifestData := `{"version":"2026.12.21_1200-1234abc","filename":"app.apk","sha256":"` + wantHash + `"}`
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), []byte(manifestData), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	rel, err := ResolveLatest(dir)
	if err != nil {
		t.Fatalf("ResolveLatest with manifest failed: %v", err)
	}
	if rel.Version != "2026.12.21_1200-1234abc" || rel.Filename != "app.apk" || rel.SHA256 != wantHash {
		t.Fatalf("unexpected release: %+v", rel)
	}

	// Mismatched hash must fail closed.
	badManifest := `{"version":"2026.12.21_1200-1234abc","filename":"app.apk","sha256":"0000000000000000000000000000000000000000000000000000000000000000"}`
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), []byte(badManifest), 0o600); err != nil {
		t.Fatalf("write bad manifest: %v", err)
	}
	if _, err := ResolveLatest(dir); err == nil {
		t.Fatalf("expected error for mismatched sha256")
	}

	// Path traversal filename must fail closed.
	traversalManifest := `{"version":"2026.12.21_1200","filename":"../app.apk"}`
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), []byte(traversalManifest), 0o600); err != nil {
		t.Fatalf("write traversal manifest: %v", err)
	}
	if _, err := ResolveLatest(dir); err == nil {
		t.Fatalf("expected error for path traversal filename")
	}
}

func TestResolveLatestRejectsNonZipAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broken.apk"), []byte("not-a-zip"), 0o600); err != nil {
		t.Fatalf("write broken apk: %v", err)
	}
	if _, err := ResolveLatest(dir); err == nil {
		t.Fatalf("expected error for non-ZIP apk")
	}

	// Symlink directory must be rejected with or without a trailing slash.
	realDir := t.TempDir()
	writeFakeAPK(t, filepath.Join(realDir, "phonemon-2026.12.21_0815-beef222.apk"), []byte("apk"))
	linkDir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := ResolveLatest(linkDir); err == nil {
		t.Fatalf("expected error for symlink apk directory")
	}
	if _, err := ResolveLatest(linkDir + string(os.PathSeparator)); err == nil {
		t.Fatalf("expected error for symlink apk directory with trailing slash")
	}
}

func TestInspectAPKFileHashCacheReuseAndInvalidation(t *testing.T) {
	apkHashCache.reset()
	dir := t.TempDir()
	apkPath := filepath.Join(dir, "phonemon-2026.12.21_1200-abc1234.apk")
	hash1 := writeFakeAPK(t, apkPath, []byte("payload-v1"))

	size1, got1, err := inspectAPKFile(apkPath)
	if err != nil {
		t.Fatalf("first inspectAPKFile failed: %v", err)
	}
	if size1 != int64(4+len("payload-v1")) || got1 != hash1 {
		t.Fatalf("first inspect got (%d, %q), want (%d, %q)", size1, got1, 4+len("payload-v1"), hash1)
	}
	hits, misses, _ := apkHashCache.stats()
	if hits != 0 || misses != 1 {
		t.Fatalf("after first inspect: hits=%d misses=%d, want 0/1", hits, misses)
	}

	// Second call on the unchanged file must reuse the cached digest.
	size2, got2, err := inspectAPKFile(apkPath)
	if err != nil {
		t.Fatalf("second inspectAPKFile failed: %v", err)
	}
	if size2 != size1 || got2 != hash1 {
		t.Fatalf("second inspect got (%d, %q), want (%d, %q)", size2, got2, size1, hash1)
	}
	hits, misses, _ = apkHashCache.stats()
	if hits != 1 || misses != 1 {
		t.Fatalf("after second inspect: hits=%d misses=%d, want 1/1", hits, misses)
	}

	// Updating mtime must invalidate the cached entry even when size is unchanged.
	newMtime := time.Now().Add(2 * time.Second).UTC().Truncate(time.Second)
	if err := os.Chtimes(apkPath, newMtime, newMtime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if _, got3, err := inspectAPKFile(apkPath); err != nil || got3 != hash1 {
		t.Fatalf("inspect after mtime change got (%q, %v), want (%q, nil)", got3, err, hash1)
	}
	hits, misses, _ = apkHashCache.stats()
	if hits != 1 || misses != 2 {
		t.Fatalf("after mtime change: hits=%d misses=%d, want 1/2", hits, misses)
	}

	// Changing file content and size must recompute the SHA-256 digest.
	hash2 := writeFakeAPK(t, apkPath, []byte("payload-v2-longer"))
	size4, got4, err := inspectAPKFile(apkPath)
	if err != nil {
		t.Fatalf("inspect after content change failed: %v", err)
	}
	if size4 != int64(4+len("payload-v2-longer")) || got4 != hash2 {
		t.Fatalf("after content change got (%d, %q), want (%d, %q)", size4, got4, 4+len("payload-v2-longer"), hash2)
	}
	hits, misses, _ = apkHashCache.stats()
	if hits != 1 || misses != 3 {
		t.Fatalf("after content change: hits=%d misses=%d, want 1/3", hits, misses)
	}

	// Cache size stays bounded at maxHashCacheEntries.
	for i := 0; i < maxHashCacheEntries+5; i++ {
		apkHashCache.put(hashCacheKey{path: apkPath, size: int64(i + 1)}, hashCacheEntry{size: int64(i + 1), sha256: hash2})
	}
	_, _, cacheSize := apkHashCache.stats()
	if cacheSize > maxHashCacheEntries {
		t.Fatalf("cacheSize = %d, exceeds bound %d", cacheSize, maxHashCacheEntries)
	}
}
