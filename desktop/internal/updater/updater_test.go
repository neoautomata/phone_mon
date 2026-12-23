package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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
}
