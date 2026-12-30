// Package clientrelease discovers, validates, and hashes desktop client releases.
package clientrelease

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
	"sort"
	"strings"
	"sync"
)

const (
	manifestFilename    = "latest.json"
	maxManifestBytes    = 32 * 1024
	maxArtifactBytes    = 100 * 1024 * 1024
	maxHashCacheEntries = 64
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

var artifactHashCache = newFileHashCache()

// ErrNotAvailable indicates that no valid release exists for the requested target.
var ErrNotAvailable = errors.New("no client update is available")

// ErrInvalidTarget indicates that the requested platform target is unsupported.
var ErrInvalidTarget = errors.New("unsupported client update target")

// ErrInvalidArtifact indicates that the requested artifact name is unsupported.
var ErrInvalidArtifact = errors.New("unsupported client update artifact")

var sha256Pattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// Artifact describes one validated client binary ready for download.
type Artifact struct {
	Name      string `json:"name"`
	Filename  string `json:"filename"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	Path      string `json:"-"`
}

// Release describes the latest validated client release for one target platform.
type Release struct {
	Version   string     `json:"version"`
	Target    string     `json:"target"`
	Artifacts []Artifact `json:"artifacts"`
	Bundle    *Artifact  `json:"-"`
}

type manifestFile struct {
	Version   string             `json:"version"`
	Target    string             `json:"target,omitempty"`
	Artifacts []manifestArtifact `json:"artifacts"`
	Bundle    *manifestBundle    `json:"bundle,omitempty"`
}

type manifestBundle struct {
	Filename string `json:"filename"`
	SHA256   string `json:"sha256,omitempty"`
}

type manifestArtifact struct {
	Name     string `json:"name"`
	Filename string `json:"filename"`
	SHA256   string `json:"sha256,omitempty"`
}

// ValidTarget reports whether target is an allowed desktop platform identifier.
func ValidTarget(target string) bool {
	switch target {
	case "linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64":
		return true
	default:
		return false
	}
}

// ValidArtifactForTarget reports whether artifactName is allowed for target.
func ValidArtifactForTarget(target, artifactName string) bool {
	switch target {
	case "linux-amd64", "linux-arm64":
		return artifactName == "phonemon-agentd" || artifactName == "phonemonctl"
	case "windows-amd64", "windows-arm64":
		return artifactName == "phonemon-winservice.exe"
	default:
		return false
	}
}

// ResolveLatest loads and validates the latest release manifest for target under updatesDir.
func ResolveLatest(updatesDir, target string) (Release, error) {
	if !ValidTarget(target) {
		return Release{}, ErrInvalidTarget
	}
	baseDir := strings.TrimSpace(updatesDir)
	if baseDir == "" {
		return Release{}, ErrNotAvailable
	}

	if err := validateDirNoSymlink(baseDir); err != nil {
		if errors.Is(err, ErrNotAvailable) {
			return Release{}, ErrNotAvailable
		}
		return Release{}, fmt.Errorf("updates directory: %w", err)
	}

	targetDir := filepath.Join(baseDir, target)
	if err := validateDirNoSymlink(targetDir); err != nil {
		if errors.Is(err, ErrNotAvailable) {
			return Release{}, ErrNotAvailable
		}
		return Release{}, fmt.Errorf("target directory: %w", err)
	}

	manifestPath := filepath.Join(targetDir, manifestFilename)
	info, err := os.Lstat(manifestPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Release{}, ErrNotAvailable
		}
		return Release{}, fmt.Errorf("stat latest.json: %w", err)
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
	var m manifestFile
	if err := json.Unmarshal(raw, &m); err != nil {
		return Release{}, fmt.Errorf("parse latest.json: %w", err)
	}

	ver := strings.TrimSpace(m.Version)
	if ver == "" {
		return Release{}, errors.New("latest.json version must not be empty")
	}
	if m.Target != "" && strings.TrimSpace(m.Target) != target {
		return Release{}, fmt.Errorf("latest.json target %q does not match %q", m.Target, target)
	}
	if len(m.Artifacts) == 0 {
		return Release{}, errors.New("latest.json must list at least one artifact")
	}

	seen := make(map[string]struct{}, len(m.Artifacts))
	artifacts := make([]Artifact, 0, len(m.Artifacts))
	for _, entry := range m.Artifacts {
		name := strings.TrimSpace(entry.Name)
		if !ValidArtifactForTarget(target, name) {
			return Release{}, fmt.Errorf("unsupported artifact %q for target %s", name, target)
		}
		if _, dup := seen[name]; dup {
			return Release{}, fmt.Errorf("duplicate artifact %q in latest.json", name)
		}
		seen[name] = struct{}{}

		filename, err := validatePlainFilename(entry.Filename)
		if err != nil {
			return Release{}, fmt.Errorf("artifact %q filename: %w", name, err)
		}
		expectedHash := strings.ToLower(strings.TrimSpace(entry.SHA256))
		if expectedHash != "" && !sha256Pattern.MatchString(expectedHash) {
			return Release{}, fmt.Errorf("artifact %q sha256 must be a 64-character hex digest", name)
		}

		artifactPath := filepath.Join(targetDir, filename)
		size, digest, err := inspectArtifactFile(artifactPath)
		if err != nil {
			return Release{}, fmt.Errorf("artifact %q: %w", name, err)
		}
		if expectedHash != "" && expectedHash != digest {
			return Release{}, fmt.Errorf("artifact %q sha256 does not match file", name)
		}

		artifacts = append(artifacts, Artifact{
			Name:      name,
			Filename:  filename,
			SizeBytes: size,
			SHA256:    digest,
			Path:      artifactPath,
		})
	}

	sort.Slice(artifacts, func(i, j int) bool {
		li := strings.ToLower(artifacts[i].Filename)
		lj := strings.ToLower(artifacts[j].Filename)
		if li != lj {
			return li < lj
		}
		if artifacts[i].Filename != artifacts[j].Filename {
			return artifacts[i].Filename < artifacts[j].Filename
		}
		return artifacts[i].Name < artifacts[j].Name
	})

	var bundle *Artifact
	if m.Bundle != nil {
		filename, err := validatePlainFilename(m.Bundle.Filename)
		if err != nil {
			return Release{}, fmt.Errorf("bundle filename: %w", err)
		}
		if !validBundleExtension(target, filename) {
			return Release{}, fmt.Errorf("bundle filename %q has unsupported extension for target %s", filename, target)
		}
		expectedHash := strings.ToLower(strings.TrimSpace(m.Bundle.SHA256))
		if expectedHash != "" && !sha256Pattern.MatchString(expectedHash) {
			return Release{}, errors.New("bundle sha256 must be a 64-character hex digest")
		}
		bundlePath := filepath.Join(targetDir, filename)
		size, digest, err := inspectArtifactFile(bundlePath)
		if err != nil {
			return Release{}, fmt.Errorf("bundle: %w", err)
		}
		if expectedHash != "" && expectedHash != digest {
			return Release{}, errors.New("bundle sha256 does not match file")
		}
		bundle = &Artifact{
			Name:      "bundle",
			Filename:  filename,
			SizeBytes: size,
			SHA256:    digest,
			Path:      bundlePath,
		}
	}

	return Release{
		Version:   ver,
		Target:    target,
		Artifacts: artifacts,
		Bundle:    bundle,
	}, nil
}

// ResolveBundle returns the validated install bundle archive for target, if present.
func ResolveBundle(updatesDir, target string) (Release, Artifact, error) {
	if !ValidTarget(target) {
		return Release{}, Artifact{}, ErrInvalidTarget
	}
	rel, err := ResolveLatest(updatesDir, target)
	if err != nil {
		return Release{}, Artifact{}, err
	}
	if rel.Bundle == nil {
		return Release{}, Artifact{}, ErrNotAvailable
	}
	return rel, *rel.Bundle, nil
}

func validBundleExtension(target, filename string) bool {
	lower := strings.ToLower(filename)
	switch target {
	case "linux-amd64", "linux-arm64":
		return strings.HasSuffix(lower, ".tar.gz")
	case "windows-amd64", "windows-arm64":
		return strings.HasSuffix(lower, ".zip")
	default:
		return false
	}
}

// ResolveArtifact finds one validated artifact within the latest release for target.
func ResolveArtifact(updatesDir, target, artifactName string) (Release, Artifact, error) {
	if !ValidTarget(target) {
		return Release{}, Artifact{}, ErrInvalidTarget
	}
	if !ValidArtifactForTarget(target, artifactName) {
		return Release{}, Artifact{}, ErrInvalidArtifact
	}
	rel, err := ResolveLatest(updatesDir, target)
	if err != nil {
		return Release{}, Artifact{}, err
	}
	for _, a := range rel.Artifacts {
		if a.Name == artifactName {
			return rel, a, nil
		}
	}
	return Release{}, Artifact{}, ErrNotAvailable
}

func validateDirNoSymlink(dir string) error {
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotAvailable
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("path must not be a symlink")
	}
	if !info.IsDir() {
		return errors.New("path is not a directory")
	}
	return nil
}

func validatePlainFilename(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("filename must not be empty")
	}
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return "", errors.New("filename must be a plain basename")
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

func inspectArtifactFile(path string) (int64, string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, "", fmt.Errorf("stat file: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return 0, "", errors.New("artifact must be a regular file")
	}
	if info.Size() <= 0 || info.Size() > maxArtifactBytes {
		return 0, "", fmt.Errorf("artifact size must be between 1 and %d bytes", maxArtifactBytes)
	}
	if cached, ok := artifactHashCache.get(makeHashCacheKey(path, info)); ok {
		return cached.size, cached.sha256, nil
	}
	f, err := openNoFollowReadOnly(path)
	if err != nil {
		return 0, "", fmt.Errorf("open file: %w", err)
	}
	defer func() {
		// Ignore close error on this read-only file handle because the hash read already completed.
		_ = f.Close()
	}()

	fInfo, err := f.Stat()
	if err != nil {
		return 0, "", fmt.Errorf("stat open file: %w", err)
	}
	if !fInfo.Mode().IsRegular() {
		return 0, "", errors.New("artifact must be a regular file")
	}
	if fInfo.Size() <= 0 || fInfo.Size() > maxArtifactBytes {
		return 0, "", fmt.Errorf("artifact size must be between 1 and %d bytes", maxArtifactBytes)
	}

	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxArtifactBytes+1))
	if err != nil {
		return 0, "", fmt.Errorf("hash file: %w", err)
	}
	if n > maxArtifactBytes {
		return 0, "", fmt.Errorf("artifact exceeds %d bytes", maxArtifactBytes)
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if n == fInfo.Size() {
		artifactHashCache.put(makeHashCacheKey(path, fInfo), hashCacheEntry{
			size:   n,
			sha256: digest,
		})
	}
	return n, digest, nil
}
