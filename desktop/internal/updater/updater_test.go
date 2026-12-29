package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"phone_mon/desktop/internal/syncclient"
)

func TestIsUpdateAvailable(t *testing.T) {
	tests := []struct {
		cur  string
		rem  string
		want bool
	}{
		{"2026.12.20_1930-abc1234", "2026.12.21_0800-def5678", true},
		{"2026.12.20_1930", "2026.12.20_1931", true},
		{"2026.12.21_0800-def5678", "2026.12.20_1930-abc1234", false},
		{"2026.12.21_0800-def5678", "2026.12.21_0800-def5678", false},
		{"2026.12.21_0800-abc1234", "2026.12.21_0800-def5678", true},
		{"0.2.0-linux", "2026.12.21_0800-abc1234", true},
		{"2026.12.21_0800", "", false},
	}
	for _, tc := range tests {
		if got := IsUpdateAvailable(tc.cur, tc.rem); got != tc.want {
			t.Errorf("IsUpdateAvailable(%q, %q) = %v, want %v", tc.cur, tc.rem, got, tc.want)
		}
	}
}

func TestCheckAndApplyUpdate(t *testing.T) {
	binPayload := []byte("#!/bin/sh\necho updated\n")
	sum := sha256.Sum256(binPayload)
	hashHex := hex.EncodeToString(sum[:])

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ingest/v1/client/linux-amd64/latest":
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(`{"version":"2026.12.21_1000-abc1234","target":"linux-amd64","artifacts":[{"name":"phonemonctl","filename":"phonemonctl","size_bytes":` + strconv.Itoa(len(binPayload)) + `,"sha256":"` + hashHex + `"}]}`)); err != nil {
				t.Errorf("write manifest: %v", err)
			}
		case "/ingest/v1/client/linux-amd64/download/phonemonctl":
			w.Header().Set(headerArtifactHash, hashHex)
			if _, err := w.Write(binPayload); err != nil {
				t.Errorf("write binary: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := syncclient.New(syncclient.Options{
		IngestURL:  srv.URL + "/ingest/v1",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("syncclient.New: %v", err)
	}

	manifest, available, err := CheckLatest(context.Background(), client, "linux-amd64", "2026.12.20_1000-0000000", Auth{})
	if err != nil {
		t.Fatalf("CheckLatest: %v", err)
	}
	if !available || manifest.Version != "2026.12.21_1000-abc1234" {
		t.Fatalf("expected available update, got available=%v manifest=%+v", available, manifest)
	}

	installDir := t.TempDir()
	dst := filepath.Join(installDir, "phonemonctl")
	if err := os.WriteFile(dst, []byte("old-binary"), 0o755); err != nil {
		t.Fatalf("write old binary: %v", err)
	}

	// Test rename-swap mode (Windows path) as well as direct rename (Linux path).
	if err := Apply(context.Background(), client, manifest, installDir, Auth{}, true); err != nil {
		t.Fatalf("Apply renameSwap=true: %v", err)
	}
	gotBytes, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read updated binary: %v", err)
	}
	if string(gotBytes) != string(binPayload) {
		t.Fatalf("updated binary mismatch: got %q", string(gotBytes))
	}
	if _, err := os.Stat(dst + ".old"); err != nil {
		t.Fatalf("expected .old backup in renameSwap mode: %v", err)
	}
	if err := Apply(context.Background(), client, manifest, installDir, Auth{}, false); err != nil {
		t.Fatalf("Apply renameSwap=false: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(dst)
		if err != nil {
			t.Fatalf("Stat updated binary: %v", err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Fatalf("updated binary mode = %o, want 0755", info.Mode().Perm())
		}
	}
}

func TestCleanupOldBinaries(t *testing.T) {
	dir := t.TempDir()
	oldExe := filepath.Join(dir, "phonemon-service.exe.old")
	keepExe := filepath.Join(dir, "phonemon-service.exe")
	keepOther := filepath.Join(dir, "notes.old")
	for _, p := range []string{oldExe, keepExe, keepOther} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile %s: %v", p, err)
		}
	}

	CleanupOldBinaries(dir)

	if _, err := os.Stat(oldExe); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed, stat err = %v", oldExe, err)
	}
	if _, err := os.Stat(keepExe); err != nil {
		t.Fatalf("expected %s to remain: %v", keepExe, err)
	}
	if _, err := os.Stat(keepOther); err != nil {
		t.Fatalf("expected %s to remain: %v", keepOther, err)
	}
	// Missing directory must not panic.
	CleanupOldBinaries(filepath.Join(dir, "does-not-exist"))
}

func TestParseManifestValidation(t *testing.T) {
	validHash := strings.Repeat("a", 64)
	tests := []struct {
		name           string
		raw            string
		expectedTarget string
		wantErrSubstr  string
	}{
		{
			name:          "rejects dot artifact name",
			raw:           `{"version":"2026.12.21_1000","target":"linux-amd64","artifacts":[{"name":".","size_bytes":10,"sha256":"` + validHash + `"}]}`,
			wantErrSubstr: "invalid",
		},
		{
			name:          "rejects duplicate artifact names",
			raw:           `{"version":"2026.12.21_1000","target":"linux-amd64","artifacts":[{"name":"phonemonctl","size_bytes":10,"sha256":"` + validHash + `"},{"name":"phonemonctl","size_bytes":10,"sha256":"` + validHash + `"}]}`,
			wantErrSubstr: "duplicate",
		},
		{
			name:          "rejects case-insensitive duplicate artifact names",
			raw:           `{"version":"2026.12.21_1000","target":"windows-amd64","artifacts":[{"name":"PhoneMon.exe","size_bytes":10,"sha256":"` + validHash + `"},{"name":"phonemon.exe","size_bytes":10,"sha256":"` + validHash + `"}]}`,
			wantErrSubstr: "duplicate",
		},
		{
			name:          "rejects path traversal artifact name",
			raw:           `{"version":"2026.12.21_1000","target":"linux-amd64","artifacts":[{"name":"../evil","size_bytes":10,"sha256":"` + validHash + `"}]}`,
			wantErrSubstr: "invalid",
		},
		{
			name:           "rejects empty target when expectedTarget is set",
			raw:            `{"version":"2026.12.21_1000","target":"","artifacts":[{"name":"phonemonctl","size_bytes":10,"sha256":"` + validHash + `"}]}`,
			expectedTarget: "linux-amd64",
			wantErrSubstr:  "does not match",
		},
		{
			name:           "rejects target mismatch",
			raw:            `{"version":"2026.12.21_1000","target":"windows-amd64","artifacts":[{"name":"phonemonctl","size_bytes":10,"sha256":"` + validHash + `"}]}`,
			expectedTarget: "linux-amd64",
			wantErrSubstr:  "does not match",
		},
		{
			name:          "rejects empty artifacts",
			raw:           `{"version":"2026.12.21_1000","target":"linux-amd64","artifacts":[]}`,
			wantErrSubstr: "no artifacts",
		},
		{
			name:          "rejects bad sha256",
			raw:           `{"version":"2026.12.21_1000","target":"linux-amd64","artifacts":[{"name":"phonemonctl","size_bytes":10,"sha256":"not-a-hash"}]}`,
			wantErrSubstr: "invalid sha256",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseManifest([]byte(tc.raw), tc.expectedTarget)
			if err == nil || !strings.Contains(err.Error(), tc.wantErrSubstr) {
				t.Fatalf("ParseManifest err = %v, want substring %q", err, tc.wantErrSubstr)
			}
		})
	}
}

func TestApplyRejectsDirectoryAndSymlinkTargets(t *testing.T) {
	binPayload := []byte("binary")
	sum := sha256.Sum256(binPayload)
	hashHex := hex.EncodeToString(sum[:])

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write(binPayload); err != nil {
			t.Errorf("write binary: %v", err)
		}
	}))
	defer srv.Close()

	client, err := syncclient.New(syncclient.Options{
		IngestURL:  srv.URL + "/ingest/v1",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("syncclient.New: %v", err)
	}

	installDir := t.TempDir()
	dirTarget := filepath.Join(installDir, "phonemonctl")
	if err := os.Mkdir(dirTarget, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	manifest := Manifest{
		Version: "2026.12.21_1000",
		Target:  "linux-amd64",
		Artifacts: []Artifact{
			{Name: "phonemonctl", Filename: "phonemonctl", SizeBytes: int64(len(binPayload)), SHA256: hashHex},
		},
	}

	err = Apply(context.Background(), client, manifest, installDir, Auth{}, false)
	if err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("Apply onto directory target err = %v, want directory rejection", err)
	}

	// Also reject a symlink target.
	realFile := filepath.Join(installDir, "real-bin")
	if err := os.WriteFile(realFile, []byte("old"), 0o755); err != nil {
		t.Fatalf("WriteFile real-bin: %v", err)
	}
	linkTarget := filepath.Join(installDir, "link-bin")
	if err := os.Symlink(realFile, linkTarget); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	manifest.Artifacts[0].Name = "link-bin"
	err = Apply(context.Background(), client, manifest, installDir, Auth{}, false)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("Apply onto symlink target err = %v, want symlink rejection", err)
	}
}
