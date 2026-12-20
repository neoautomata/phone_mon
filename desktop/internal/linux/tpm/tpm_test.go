//go:build linux

package tpm

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadOrCreateSignerPersistsKey(t *testing.T) {
	stateDir := t.TempDir()
	deviceID := "pc-linux-child"

	s1, err := LoadOrCreateSigner(stateDir, deviceID)
	if err != nil {
		t.Fatalf("first LoadOrCreateSigner: %v", err)
	}
	if s1.HardwareBacked() {
		t.Fatalf("expected software fallback signer to report HardwareBacked=false")
	}

	keyPath := filepath.Join(stateDir, "keys", deviceID+".p256.key")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key permissions = %o, want 0600", perm)
	}

	s2, err := LoadOrCreateSigner(stateDir, deviceID)
	if err != nil {
		t.Fatalf("second LoadOrCreateSigner: %v", err)
	}
	if !bytes.Equal(s1.PublicKeySPKI(), s2.PublicKeySPKI()) {
		t.Fatalf("expected persisted public key to match across reloads")
	}

	sig, err := s2.SignPayload([]byte("phonemon-test-payload"))
	if err != nil || len(sig) == 0 {
		t.Fatalf("SignPayload failed: sig=%d err=%v", len(sig), err)
	}
}
