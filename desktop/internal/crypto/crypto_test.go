package crypto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
)

func TestEncodeP1363ToASN1Verifies(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	payload := CanonicalRequestPayload("POST", "/ingest/v1/report", "pc-linux-alex", 1700000000000, 1, SHA256Hex([]byte("{}")))
	digest := sha256.Sum256(payload)
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	p1363 := make([]byte, 64)
	r.FillBytes(p1363[:32])
	s.FillBytes(p1363[32:])

	der, err := EncodeP1363ToASN1(p1363)
	if err != nil {
		t.Fatalf("EncodeP1363ToASN1: %v", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	if !VerifySignature(spki, payload, der) {
		t.Fatalf("VerifySignature returned false for valid P1363-converted signature")
	}
}

func TestEncodeP1363ToASN1RejectsInvalidInputs(t *testing.T) {
	if _, err := EncodeP1363ToASN1(make([]byte, 63)); err == nil {
		t.Fatalf("expected error for 63-byte input")
	}
	if _, err := EncodeP1363ToASN1(make([]byte, 64)); err == nil {
		t.Fatalf("expected error for zero scalars")
	}
}

func TestLoadOrCreateSoftwareSignerPersistsAndRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "device.key")

	s1, err := LoadOrCreateSoftwareSigner(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreateSoftwareSigner create: %v", err)
	}
	if s1.HardwareBacked() {
		t.Fatalf("expected HardwareBacked=false")
	}
	s2, err := LoadOrCreateSoftwareSigner(keyPath)
	if err != nil {
		t.Fatalf("LoadOrCreateSoftwareSigner reload: %v", err)
	}
	if KeyFingerprint(s1.PublicKeySPKI()) != KeyFingerprint(s2.PublicKeySPKI()) {
		t.Fatalf("reloaded key fingerprint changed")
	}

	linkPath := filepath.Join(dir, "link.key")
	if err := os.Symlink(keyPath, linkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if _, err := LoadOrCreateSoftwareSigner(linkPath); err == nil {
		t.Fatalf("expected symlink key path to be rejected")
	}
	if err := s1.SavePKCS8(linkPath); err == nil {
		t.Fatalf("expected SavePKCS8 to reject symlink path")
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("Stat keyPath: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode = %o, want 0600", info.Mode().Perm())
	}

	// Verify overly permissive mode is rejected on Unix.
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatalf("Chmod 0644: %v", err)
	}
	if _, err := LoadOrCreateSoftwareSigner(keyPath); err == nil {
		t.Fatalf("expected group/world-readable key file to be rejected")
	}
}

func TestSignPayloadHashTokenAndCanonicalPairPayload(t *testing.T) {
	signer, err := NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}

	tokenHash := HashToken("  my-secret-token \n")
	wantHash := SHA256Hex([]byte("my-secret-token"))
	if tokenHash != wantHash {
		t.Fatalf("HashToken = %q, want %q", tokenHash, wantHash)
	}

	spkiHash := SHA256Hex(signer.PublicKeySPKI())
	payload := CanonicalPairPayload("pc-linux-alex", "ABCDEF", 1700000000000, "1234ABCD")
	wantPayload := "pair-v1\npc-linux-alex\nabcdef\n1700000000000\n1234abcd"
	if string(payload) != wantPayload {
		t.Fatalf("CanonicalPairPayload = %q, want %q", string(payload), wantPayload)
	}

	pairPayload := CanonicalPairPayload("pc-linux-alex", tokenHash, 1700000000000, spkiHash)
	sig, err := signer.SignPayload(pairPayload)
	if err != nil {
		t.Fatalf("SignPayload: %v", err)
	}
	if !VerifySignature(signer.PublicKeySPKI(), pairPayload, sig) {
		t.Fatalf("VerifySignature returned false for valid SignPayload signature")
	}
	if VerifySignature(signer.PublicKeySPKI(), append(pairPayload, '!'), sig) {
		t.Fatalf("VerifySignature returned true for modified payload")
	}
}
