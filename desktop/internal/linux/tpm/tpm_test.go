//go:build linux

package tpm

import (
	"bytes"
	"encoding/binary"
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

func TestLoadOrCreateSignerDoesNotFallbackWhenTPMKeyExists(t *testing.T) {
	stateDir := t.TempDir()
	deviceID := "pc-linux-tpm-paired"
	keysDir := filepath.Join(stateDir, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	tpmPath := filepath.Join(keysDir, deviceID+".tpm2.json")
	if err := os.WriteFile(tpmPath, []byte(`{"public_b64":"AA==","private_b64":"AA==","spki_b64":"AA=="}`), 0o600); err != nil {
		t.Fatalf("WriteFile tpm2.json: %v", err)
	}

	if _, err := LoadOrCreateSigner(stateDir, deviceID); err == nil {
		t.Fatalf("expected error when existing TPM key fails to load")
	}
	softPath := filepath.Join(keysDir, deviceID+".p256.key")
	if _, err := os.Stat(softPath); !os.IsNotExist(err) {
		t.Fatalf("expected no software fallback key at %s, stat err = %v", softPath, err)
	}
}

type mockTPMRW struct {
	resp []byte
}

func (m *mockTPMRW) Write(p []byte) (int, error) { return len(p), nil }
func (m *mockTPMRW) Read(p []byte) (int, error)  { return copy(p, m.resp), nil }

func TestTPMCommandRejectsInvalidResponseSize(t *testing.T) {
	// respSize = 4 (< 10) must be rejected without panicking.
	resp := make([]byte, 12)
	binary.BigEndian.PutUint16(resp[0:2], tpmSTNoSessions)
	binary.BigEndian.PutUint32(resp[2:6], 4)
	binary.BigEndian.PutUint32(resp[6:10], 0)
	if _, err := tpmCommand(&mockTPMRW{resp: resp}, tpmSTNoSessions, tpmCCFlushContext, nil); err == nil {
		t.Fatalf("expected error for respSize < 10")
	}

	// respSize = 100 (> n) must be rejected.
	binary.BigEndian.PutUint32(resp[2:6], 100)
	if _, err := tpmCommand(&mockTPMRW{resp: resp}, tpmSTNoSessions, tpmCCFlushContext, nil); err == nil {
		t.Fatalf("expected error for respSize > n")
	}
}
