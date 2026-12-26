//go:build linux

package tpm

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/x509"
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

func buildTestTPM2BPublic(keyType, symAlg, curveID uint16, xBytes, yBytes []byte) []byte {
	var pub []byte
	pub = binary.BigEndian.AppendUint16(pub, keyType)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgSHA256)
	pub = binary.BigEndian.AppendUint32(pub, 0x00040072)
	pub = appendTPM2B(pub, nil) // authPolicy
	pub = binary.BigEndian.AppendUint16(pub, symAlg)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgECDSA)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgSHA256)
	pub = binary.BigEndian.AppendUint16(pub, curveID)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgNull)
	pub = appendTPM2B(pub, xBytes)
	pub = appendTPM2B(pub, yBytes)
	return pub
}

func TestExtractSPKIFromTPM2BPublic(t *testing.T) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	rawPub := priv.PublicKey().Bytes() // 0x04 || X(32) || Y(32)
	wantSPKI, err := x509.MarshalPKIXPublicKey(priv.PublicKey())
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}

	// Standard 32-byte X and Y coordinates.
	pubBlob := buildTestTPM2BPublic(tpmAlgECC, tpmAlgNull, tpmECCP256, rawPub[1:33], rawPub[33:65])
	gotSPKI, err := extractSPKIFromTPM2BPublic(pubBlob)
	if err != nil {
		t.Fatalf("extractSPKIFromTPM2BPublic: %v", err)
	}
	if !bytes.Equal(gotSPKI, wantSPKI) {
		t.Fatalf("SPKI mismatch")
	}

	// Trimmed leading zeros on X/Y must be left-padded to 32 bytes.
	trimX := bytes.TrimLeft(rawPub[1:33], "\x00")
	trimY := bytes.TrimLeft(rawPub[33:65], "\x00")
	trimmedBlob := buildTestTPM2BPublic(tpmAlgECC, tpmAlgNull, tpmECCP256, trimX, trimY)
	gotTrimmed, err := extractSPKIFromTPM2BPublic(trimmedBlob)
	if err != nil {
		t.Fatalf("extractSPKIFromTPM2BPublic(trimmed): %v", err)
	}
	if !bytes.Equal(gotTrimmed, wantSPKI) {
		t.Fatalf("trimmed SPKI mismatch")
	}

	// Reject >32-byte coordinate.
	overBlob := buildTestTPM2BPublic(tpmAlgECC, tpmAlgNull, tpmECCP256, make([]byte, 33), rawPub[33:65])
	if _, err := extractSPKIFromTPM2BPublic(overBlob); err == nil {
		t.Fatalf("expected error for >32-byte coordinate")
	}

	// Reject wrong curve.
	badCurve := buildTestTPM2BPublic(tpmAlgECC, tpmAlgNull, 0x0004, rawPub[1:33], rawPub[33:65])
	if _, err := extractSPKIFromTPM2BPublic(badCurve); err == nil {
		t.Fatalf("expected error for unexpected curve")
	}

	// Reject point not on P-256 curve.
	offCurve := buildTestTPM2BPublic(tpmAlgECC, tpmAlgNull, tpmECCP256, bytes.Repeat([]byte{0x01}, 32), bytes.Repeat([]byte{0x02}, 32))
	if _, err := extractSPKIFromTPM2BPublic(offCurve); err == nil {
		t.Fatalf("expected error for off-curve point")
	}
}

func TestWriteFileAtomic0600AndSymlinkRejection(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "key.tpm2.json")
	if err := writeFileAtomic0600(target, []byte(`{"ok":true}`)); err != nil {
		t.Fatalf("writeFileAtomic0600: %v", err)
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 0600", info.Mode().Perm())
	}

	// Reject symlink target in writeFileAtomic0600.
	linkPath := filepath.Join(dir, "link.tpm2.json")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := writeFileAtomic0600(linkPath, []byte(`{}`)); err == nil {
		t.Fatalf("expected writeFileAtomic0600 to reject symlink target")
	}

	// Reject symlinked software key in LoadOrCreateSigner.
	stateDir := t.TempDir()
	keysDir := filepath.Join(stateDir, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	softLink := filepath.Join(keysDir, "dev-link.p256.key")
	if err := os.Symlink(target, softLink); err != nil {
		t.Fatalf("Symlink soft: %v", err)
	}
	if _, err := LoadOrCreateSigner(stateDir, "dev-link"); err == nil {
		t.Fatalf("expected LoadOrCreateSigner to reject symlinked software key")
	}
}
