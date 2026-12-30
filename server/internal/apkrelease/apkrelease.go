// Package apkrelease discovers, validates, and hashes Android APK releases from a directory.
package apkrelease

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

const (
	manifestFilename    = "latest.json"
	maxManifestBytes    = 16 * 1024
	maxAPKBytes         = 100 * 1024 * 1024
	maxHashCacheEntries = 64
	timeLayout          = "2006.01.02_1504"
)

type hashCacheKey struct {
	path            string
	size            int64
	modTimeUnixNano int64
	dev             uint64
	ino             uint64
	hasIdentity     bool
}

type hashCacheEntry struct {
	size   int64
	sha256 string
}

type fileHashCache struct {
	mu      sync.Mutex
	entries map[hashCacheKey]hashCacheEntry
	hits    uint64
	misses  uint64
}

func newFileHashCache() *fileHashCache {
	return &fileHashCache{
		entries: make(map[hashCacheKey]hashCacheEntry, maxHashCacheEntries),
	}
}

func makeHashCacheKey(path string, info os.FileInfo) hashCacheKey {
	dev, ino, hasID := fileIdentity(info)
	return hashCacheKey{
		path:            filepath.Clean(path),
		size:            info.Size(),
		modTimeUnixNano: info.ModTime().UTC().UnixNano(),
		dev:             dev,
		ino:             ino,
		hasIdentity:     hasID,
	}
}

func (c *fileHashCache) get(key hashCacheKey) (hashCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[key]; ok {
		c.hits++
		return entry, true
	}
	c.misses++
	return hashCacheEntry{}, false
}

func (c *fileHashCache) put(key hashCacheKey, entry hashCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= maxHashCacheEntries {
		clear(c.entries)
	}
	c.entries[key] = entry
}

func (c *fileHashCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
	c.hits = 0
	c.misses = 0
}

func (c *fileHashCache) stats() (hits, misses uint64, size int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses, len(c.entries)
}

var apkHashCache = newFileHashCache()

// ErrNotAvailable indicates that no valid APK release exists in the configured directory.
var ErrNotAvailable = errors.New("no android update is available")

var (
	versionPattern = regexp.MustCompile(`\d{4}\.\d{2}\.\d{2}_\d{4}(?:-[0-9a-fA-F]+)?`)
	sha256Pattern  = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// Release describes one validated APK file ready for download.
type Release struct {
	Version   string `json:"version"`
	Filename  string `json:"filename"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	Path      string `json:"-"`
}

type manifest struct {
	Version  string `json:"version"`
	Filename string `json:"filename"`
	SHA256   string `json:"sha256,omitempty"`
}

// ResolveLatest finds the newest valid APK in apkDir.
// When latest.json exists, ResolveLatest reads its metadata and validates the target APK.
// Otherwise, ResolveLatest scans regular .apk files and picks the newest version.
func ResolveLatest(apkDir string) (Release, error) {
	dir := strings.TrimSpace(apkDir)
	if dir == "" {
		return Release{}, ErrNotAvailable
	}
	dir = filepath.Clean(dir)

	dirInfo, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Release{}, ErrNotAvailable
		}
		return Release{}, fmt.Errorf("stat apk directory: %w", err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 {
		return Release{}, errors.New("apk directory must not be a symlink")
	}
	if !dirInfo.IsDir() {
		return Release{}, errors.New("apk directory path is not a directory")
	}

	manifestPath := filepath.Join(dir, manifestFilename)
	if _, err := os.Lstat(manifestPath); err == nil {
		return resolveFromManifest(dir, manifestPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return Release{}, fmt.Errorf("stat manifest: %w", err)
	}

	return resolveFromDirectory(dir)
}

func resolveFromManifest(dir, manifestPath string) (Release, error) {
	info, err := os.Lstat(manifestPath)
	if err != nil {
		return Release{}, fmt.Errorf("stat manifest: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return Release{}, errors.New("latest.json must be a regular file")
	}
	if info.Size() <= 0 || info.Size() > maxManifestBytes {
		return Release{}, fmt.Errorf("latest.json size must be between 1 and %d bytes", maxManifestBytes)
	}

	f, err := openNoFollowReadOnly(manifestPath)
	if err != nil {
		return Release{}, fmt.Errorf("open latest.json: %w", err)
	}
	defer func() {
		// Ignore close error on this read-only file handle because the manifest read already completed.
		_ = f.Close()
	}()

	fInfo, err := f.Stat()
	if err != nil {
		return Release{}, fmt.Errorf("stat open latest.json: %w", err)
	}
	if !fInfo.Mode().IsRegular() {
		return Release{}, errors.New("latest.json must be a regular file")
	}
	if fInfo.Size() <= 0 || fInfo.Size() > maxManifestBytes {
		return Release{}, fmt.Errorf("latest.json size must be between 1 and %d bytes", maxManifestBytes)
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil {
		return Release{}, fmt.Errorf("read latest.json: %w", err)
	}
	if len(raw) == 0 || len(raw) > maxManifestBytes {
		return Release{}, fmt.Errorf("latest.json size must be between 1 and %d bytes", maxManifestBytes)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Release{}, fmt.Errorf("parse latest.json: %w", err)
	}

	ver := strings.TrimSpace(m.Version)
	if ver == "" {
		return Release{}, errors.New("latest.json version must not be empty")
	}
	filename, err := validateAPKFilename(m.Filename)
	if err != nil {
		return Release{}, fmt.Errorf("latest.json filename: %w", err)
	}
	expectedHash := strings.ToLower(strings.TrimSpace(m.SHA256))
	if expectedHash != "" && !sha256Pattern.MatchString(expectedHash) {
		return Release{}, errors.New("latest.json sha256 must be a 64-character hex digest")
	}

	apkPath := filepath.Join(dir, filename)
	size, digest, err := inspectAPKFile(apkPath)
	if err != nil {
		return Release{}, err
	}
	if expectedHash != "" && expectedHash != digest {
		return Release{}, errors.New("latest.json sha256 does not match the APK file")
	}

	return Release{
		Version:   ver,
		Filename:  filename,
		SizeBytes: size,
		SHA256:    digest,
		Path:      apkPath,
	}, nil
}

func resolveFromDirectory(dir string) (Release, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Release{}, fmt.Errorf("read apk directory: %w", err)
	}

	type candidate struct {
		name      string
		path      string
		version   string
		timestamp string
		modUnix   int64
	}

	var best *candidate
	for _, entry := range entries {
		name := entry.Name()
		if _, err := validateAPKFilename(name); err != nil {
			continue
		}
		fullPath := filepath.Join(dir, name)
		info, err := os.Lstat(fullPath)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		ver := ExtractVersionFromFilename(name)
		if ver == "" {
			ver = info.ModTime().UTC().Format(timeLayout)
		}
		ts := ver
		if len(ts) >= 15 {
			ts = ts[:15]
		}
		cand := candidate{
			name:      name,
			path:      fullPath,
			version:   ver,
			timestamp: ts,
			modUnix:   info.ModTime().UTC().UnixNano(),
		}
		if best == nil ||
			cand.timestamp > best.timestamp ||
			(cand.timestamp == best.timestamp && cand.modUnix > best.modUnix) ||
			(cand.timestamp == best.timestamp && cand.modUnix == best.modUnix && cand.name > best.name) {
			c := cand
			best = &c
		}
	}

	if best == nil {
		return Release{}, ErrNotAvailable
	}

	size, digest, err := inspectAPKFile(best.path)
	if err != nil {
		return Release{}, err
	}
	return Release{
		Version:   best.version,
		Filename:  best.name,
		SizeBytes: size,
		SHA256:    digest,
		Path:      best.path,
	}, nil
}

// ExtractVersionFromFilename extracts a YYYY.MM.DD_HHMM(-<hash>) version from a filename.
func ExtractVersionFromFilename(name string) string {
	match := versionPattern.FindString(name)
	if match == "" {
		return ""
	}
	return strings.ToLower(match)
}

func validateAPKFilename(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("filename must not be empty")
	}
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return "", errors.New("filename must be a plain basename")
	}
	if !strings.HasSuffix(strings.ToLower(name), ".apk") {
		return "", errors.New("filename must end with .apk")
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		valid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-'
		if !valid {
			return "", errors.New("filename contains disallowed characters")
		}
	}
	return name, nil
}

func inspectAPKFile(apkPath string) (int64, string, error) {
	info, err := os.Lstat(apkPath)
	if err != nil {
		return 0, "", fmt.Errorf("stat apk file: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return 0, "", errors.New("apk file must be a regular file")
	}
	if info.Size() < 4 || info.Size() > maxAPKBytes {
		return 0, "", fmt.Errorf("apk file size must be between 4 and %d bytes", maxAPKBytes)
	}
	if cached, ok := apkHashCache.get(makeHashCacheKey(apkPath, info)); ok {
		return cached.size, cached.sha256, nil
	}

	f, err := openNoFollowReadOnly(apkPath)
	if err != nil {
		return 0, "", fmt.Errorf("open apk file: %w", err)
	}
	defer func() {
		// Ignore close error on this read-only file handle because the hash read already completed.
		_ = f.Close()
	}()

	fInfo, err := f.Stat()
	if err != nil {
		return 0, "", fmt.Errorf("stat open apk file: %w", err)
	}
	if !fInfo.Mode().IsRegular() {
		return 0, "", errors.New("apk file must be a regular file")
	}
	if fInfo.Size() < 4 || fInfo.Size() > maxAPKBytes {
		return 0, "", fmt.Errorf("apk file size must be between 4 and %d bytes", maxAPKBytes)
	}

	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return 0, "", fmt.Errorf("read apk header: %w", err)
	}
	// Android APKs are ZIP archives starting with PK\x03\x04.
	if magic != [4]byte{'P', 'K', 0x03, 0x04} {
		return 0, "", errors.New("apk file does not have a valid ZIP header")
	}

	h := sha256.New()
	// hash.Hash.Write never returns an error.
	_, _ = h.Write(magic[:])
	n, err := io.Copy(h, io.LimitReader(f, maxAPKBytes))
	if err != nil {
		return 0, "", fmt.Errorf("hash apk file: %w", err)
	}
	totalSize := int64(len(magic)) + n
	if totalSize > maxAPKBytes {
		return 0, "", fmt.Errorf("apk file exceeds %d bytes", maxAPKBytes)
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if totalSize == fInfo.Size() {
		apkHashCache.put(makeHashCacheKey(apkPath, fInfo), hashCacheEntry{
			size:   totalSize,
			sha256: digest,
		})
	}
	return totalSize, digest, nil
}
