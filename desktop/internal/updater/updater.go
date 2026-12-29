// Package updater checks, downloads, and installs desktop client updates.
package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/syncclient"
)

const (
	maxArtifactBytes   = 100 * 1024 * 1024
	headerArtifactHash = "X-PhoneMon-Artifact-SHA256"
)

var (
	versionRe = regexp.MustCompile(`^(\d{4}\.\d{2}\.\d{2}_\d{4})(?:-([0-9a-fA-F]+))?$`)
	sha256Re  = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// Artifact describes one binary in a server client release manifest.
type Artifact struct {
	Name      string `json:"name"`
	Filename  string `json:"filename"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// Manifest describes the latest client release for one target platform.
type Manifest struct {
	Version   string     `json:"version"`
	Target    string     `json:"target"`
	Artifacts []Artifact `json:"artifacts"`
}

// Auth supplies device signing credentials and sequence allocation for update requests.
type Auth struct {
	DeviceID string
	Signer   crypto.Signer
	NextSeq  func(ctx context.Context, deviceID string) (uint64, error)
}

// CurrentTarget returns the server target identifier for the running binary.
func CurrentTarget() string {
	return runtime.GOOS + "-" + runtime.GOARCH
}

// IsUpdateAvailable reports whether remoteVersion is newer than currentVersion.
func IsUpdateAvailable(currentVersion, remoteVersion string) bool {
	curTrim := strings.TrimSpace(currentVersion)
	remTrim := strings.TrimSpace(remoteVersion)
	if remTrim == "" {
		return false
	}

	curMatch := versionRe.FindStringSubmatch(curTrim)
	remMatch := versionRe.FindStringSubmatch(remTrim)
	if curMatch != nil && remMatch != nil {
		if remMatch[1] > curMatch[1] {
			return true
		}
		if remMatch[1] < curMatch[1] {
			return false
		}
		curHash := strings.ToLower(curMatch[2])
		remHash := strings.ToLower(remMatch[2])
		return curHash != "" && remHash != "" && curHash != remHash
	}
	if remMatch != nil && curMatch == nil {
		return true
	}
	return remTrim != curTrim
}

// ParseManifest checks a JSON release manifest from /client/{target}/latest.
func ParseManifest(raw []byte, expectedTarget string) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse update manifest: %w", err)
	}
	m.Version = strings.TrimSpace(m.Version)
	m.Target = strings.TrimSpace(m.Target)
	if m.Version == "" {
		return Manifest{}, errors.New("update manifest version is empty")
	}
	if expectedTarget != "" && m.Target != expectedTarget {
		return Manifest{}, fmt.Errorf("update manifest target %q does not match %q", m.Target, expectedTarget)
	}
	if len(m.Artifacts) == 0 {
		return Manifest{}, errors.New("update manifest contains no artifacts")
	}
	seenNames := make(map[string]struct{}, len(m.Artifacts))
	for i := range m.Artifacts {
		a := &m.Artifacts[i]
		a.Name = strings.TrimSpace(a.Name)
		a.Filename = strings.TrimSpace(a.Filename)
		a.SHA256 = strings.ToLower(strings.TrimSpace(a.SHA256))
		if a.Name == "" || a.Name == "." || a.Name != filepath.Base(a.Name) || strings.ContainsAny(a.Name, `/\`) || strings.Contains(a.Name, "..") {
			return Manifest{}, fmt.Errorf("update manifest artifact name %q is invalid", a.Name)
		}
		nameKey := strings.ToLower(a.Name)
		if _, dup := seenNames[nameKey]; dup {
			return Manifest{}, fmt.Errorf("update manifest contains duplicate artifact name %q", a.Name)
		}
		seenNames[nameKey] = struct{}{}
		if a.SizeBytes <= 0 || a.SizeBytes > maxArtifactBytes {
			return Manifest{}, fmt.Errorf("update manifest artifact %q size %d is out of range", a.Name, a.SizeBytes)
		}
		if !sha256Re.MatchString(a.SHA256) {
			return Manifest{}, fmt.Errorf("update manifest artifact %q has invalid sha256", a.Name)
		}
	}
	return m, nil
}

// CheckLatest fetches the latest manifest for target and reports whether a newer version exists.
// It returns (Manifest{}, false, nil) when the server responds with HTTP 404 or the version is current.
func CheckLatest(
	ctx context.Context,
	client *syncclient.Client,
	target string,
	currentVersion string,
	auth Auth,
) (Manifest, bool, error) {
	var seq uint64
	if auth.Signer != nil && auth.DeviceID != "" && auth.NextSeq != nil {
		var err error
		seq, err = auth.NextSeq(ctx, auth.DeviceID)
		if err != nil {
			return Manifest{}, false, fmt.Errorf("allocate update sequence: %w", err)
		}
	}

	raw, err := client.GetSigned(ctx, "/client/"+target+"/latest", auth.DeviceID, seq, auth.Signer)
	if err != nil {
		var httpErr *syncclient.HTTPError
		if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
			return Manifest{}, false, nil
		}
		return Manifest{}, false, err
	}
	manifest, err := ParseManifest(raw, target)
	if err != nil {
		return Manifest{}, false, err
	}
	if !IsUpdateAvailable(currentVersion, manifest.Version) {
		return manifest, false, nil
	}
	return manifest, true, nil
}

// Apply downloads, checks SHA-256 digests, and atomically installs all artifacts in manifest into installDir.
// When renameSwap is true (Windows), Apply renames existing binaries to <name>.old before moving the new binary into place.
func Apply(
	ctx context.Context,
	client *syncclient.Client,
	manifest Manifest,
	installDir string,
	auth Auth,
	renameSwap bool,
) error {
	installDir = filepath.Clean(installDir)
	info, err := os.Lstat(installDir)
	if err != nil {
		return fmt.Errorf("stat install dir %s: %w", installDir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("install dir %s must be a real directory", installDir)
	}

	type stagedFile struct {
		artifact Artifact
		tmpPath  string
		dstPath  string
	}

	staged := make([]stagedFile, 0, len(manifest.Artifacts))
	cleanupStaged := func() {
		for _, s := range staged {
			// Ignore remove error because temp files may already be moved or absent.
			_ = os.Remove(s.tmpPath)
		}
	}

	// Download and check every artifact before replacing any binary on disk.
	for _, art := range manifest.Artifacts {
		dstPath := filepath.Join(installDir, art.Name)
		if dstInfo, statErr := os.Lstat(dstPath); statErr == nil {
			if dstInfo.Mode()&os.ModeSymlink != 0 {
				cleanupStaged()
				return fmt.Errorf("refusing to replace symlink %s", dstPath)
			}
			if dstInfo.IsDir() {
				cleanupStaged()
				return fmt.Errorf("refusing to replace directory %s", dstPath)
			}
		}

		tmpPath, err := downloadAndVerify(ctx, client, manifest.Target, art, installDir, auth)
		if err != nil {
			cleanupStaged()
			return err
		}
		staged = append(staged, stagedFile{
			artifact: art,
			tmpPath:  tmpPath,
			dstPath:  dstPath,
		})
	}

	var selfBase string
	if exePath, exeErr := os.Executable(); exeErr == nil {
		selfBase = filepath.Base(exePath)
	}
	sort.SliceStable(staged, func(i, j int) bool {
		iSelf := selfBase != "" && strings.EqualFold(staged[i].artifact.Name, selfBase)
		jSelf := selfBase != "" && strings.EqualFold(staged[j].artifact.Name, selfBase)
		return !iSelf && jSelf
	})

	// Replace secondary tools first and the running daemon/service binary last.
	for _, s := range staged {
		if err := installFile(s.tmpPath, s.dstPath, renameSwap); err != nil {
			cleanupStaged()
			return fmt.Errorf("install %s: %w", s.artifact.Name, err)
		}
	}
	return nil
}

// CleanupOldBinaries removes leftover *.old binaries created during previous Windows rename-swaps.
func CleanupOldBinaries(installDir string) {
	entries, err := os.ReadDir(installDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".exe.old") {
			// Ignore remove error because an active process may still hold the old binary.
			_ = os.Remove(filepath.Join(installDir, name))
		}
	}
}

func downloadAndVerify(
	ctx context.Context,
	client *syncclient.Client,
	target string,
	art Artifact,
	installDir string,
	auth Auth,
) (string, error) {
	var seq uint64
	if auth.Signer != nil && auth.DeviceID != "" && auth.NextSeq != nil {
		var err error
		seq, err = auth.NextSeq(ctx, auth.DeviceID)
		if err != nil {
			return "", fmt.Errorf("allocate download sequence for %s: %w", art.Name, err)
		}
	}

	body, headers, err := client.DownloadSigned(ctx, "/client/"+target+"/download/"+art.Name, auth.DeviceID, seq, auth.Signer)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", art.Name, err)
	}
	defer func() {
		// Ignore close error after reading or aborting the download stream.
		_ = body.Close()
	}()

	if hdrHash := strings.ToLower(strings.TrimSpace(headers.Get(headerArtifactHash))); hdrHash != "" && hdrHash != art.SHA256 {
		return "", fmt.Errorf("download %s: server digest header changed", art.Name)
	}

	tmp, err := os.CreateTemp(installDir, ".phonemon-update-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temp file for %s: %w", art.Name, err)
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			// Ignore remove error because the temp file may already be absent.
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(body, maxArtifactBytes+1))
	if copyErr != nil {
		// Ignore close error because the stream error takes precedence.
		_ = tmp.Close()
		return "", fmt.Errorf("stream %s: %w", art.Name, copyErr)
	}
	if err := tmp.Chmod(0o755); err != nil {
		// Ignore close error because the chmod error takes precedence.
		_ = tmp.Close()
		return "", fmt.Errorf("chmod %s: %w", art.Name, err)
	}
	if err := tmp.Sync(); err != nil {
		// Ignore close error because the sync error takes precedence.
		_ = tmp.Close()
		return "", fmt.Errorf("sync %s: %w", art.Name, err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close %s: %w", art.Name, err)
	}
	if n != art.SizeBytes {
		return "", fmt.Errorf("download %s: got %d bytes, want %d", art.Name, n, art.SizeBytes)
	}
	actualHash := hex.EncodeToString(h.Sum(nil))
	if actualHash != art.SHA256 {
		return "", fmt.Errorf("download %s: sha256 mismatch", art.Name)
	}
	keep = true
	return tmpPath, nil
}

func installFile(tmpPath, dstPath string, renameSwap bool) error {
	if !renameSwap {
		if err := os.Rename(tmpPath, dstPath); err != nil {
			return err
		}
		return syncDir(filepath.Dir(dstPath))
	}

	oldPath := dstPath + ".old"
	// Ignore remove error because no previous backup file may exist.
	_ = os.Remove(oldPath)
	movedOld := false
	if _, err := os.Lstat(dstPath); err == nil {
		if err := os.Rename(dstPath, oldPath); err != nil {
			return fmt.Errorf("rename existing binary: %w", err)
		}
		movedOld = true
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		if movedOld {
			// Ignore rollback error because the primary rename error takes precedence.
			_ = os.Rename(oldPath, dstPath)
		}
		return fmt.Errorf("move updated binary into place: %w", err)
	}
	return syncDir(filepath.Dir(dstPath))
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		// Windows FlushFileBuffers rejects directory handles with ERROR_ACCESS_DENIED.
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
