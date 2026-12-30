//go:build windows

package tpm

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"phone_mon/desktop/internal/crypto"
)

type stubHWSigner struct {
	spki []byte
}

func (s *stubHWSigner) HardwareBacked() bool {
	return true
}

func (s *stubHWSigner) PublicKeySPKI() []byte {
	out := make([]byte, len(s.spki))
	copy(out, s.spki)
	return out
}

func (s *stubHWSigner) SignPayload(_ []byte) ([]byte, error) {
	return []byte("sig"), nil
}

func TestHasTPMMarker(t *testing.T) {
	dir := t.TempDir()

	missing := filepath.Join(dir, "missing.tpm")
	ok, err := hasTPMMarker(missing)
	if err != nil {
		t.Fatalf("hasTPMMarker(missing) returned error: %v", err)
	}
	if ok {
		t.Fatal("hasTPMMarker(missing) = true, want false")
	}

	regular := filepath.Join(dir, "dev1.tpm")
	if err := os.WriteFile(regular, []byte("tpm\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	ok, err = hasTPMMarker(regular)
	if err != nil {
		t.Fatalf("hasTPMMarker(regular) returned error: %v", err)
	}
	if !ok {
		t.Fatal("hasTPMMarker(regular) = false, want true")
	}

	subdir := filepath.Join(dir, "dir.tpm")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if _, err := hasTPMMarker(subdir); err == nil {
		t.Fatal("hasTPMMarker(dir) succeeded, want error")
	}

	link := filepath.Join(dir, "link.tpm")
	if err := os.Symlink(regular, link); err != nil {
		t.Logf("skipping symlink check because os.Symlink is unavailable: %v", err)
		return
	}
	if _, err := hasTPMMarker(link); err == nil {
		t.Fatal("hasTPMMarker(symlink) succeeded, want error")
	}
}

func TestWriteTPMMarker(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "keys", "dev1.tpm")
	if err := writeTPMMarker(marker); err != nil {
		t.Fatalf("writeTPMMarker: %v", err)
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(raw) != "tpm\n" {
		t.Fatalf("marker content = %q, want %q", string(raw), "tpm\n")
	}

	// Refuse writing over a directory.
	dirTarget := filepath.Join(dir, "keys", "dir.tpm")
	if err := os.Mkdir(dirTarget, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := writeTPMMarker(dirTarget); err == nil {
		t.Fatal("writeTPMMarker(dir) succeeded, want error")
	}

	// Refuse writing over a symlink marker.
	linkMarker := filepath.Join(dir, "keys", "link.tpm")
	if err := os.Symlink(marker, linkMarker); err != nil {
		t.Logf("skipping symlink marker checks because os.Symlink is unavailable: %v", err)
		return
	}
	if err := writeTPMMarker(linkMarker); err == nil {
		t.Fatal("writeTPMMarker(symlink) succeeded, want error")
	}

	// Refuse writing into a symlink keys directory.
	realDir := filepath.Join(dir, "real-keys")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	linkDir := filepath.Join(dir, "link-keys")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Logf("skipping symlink directory check because os.Symlink is unavailable: %v", err)
		return
	}
	if err := writeTPMMarker(filepath.Join(linkDir, "dev2.tpm")); err == nil {
		t.Fatal("writeTPMMarker(symlink dir) succeeded, want error")
	}
}

func TestLoadOrCreateSigner_SoftwareFallbackAndReload(t *testing.T) {
	orig := openCNGSignerFn
	t.Cleanup(func() { openCNGSignerFn = orig })

	openCNGSignerFn = func(_ string, _ bool) (crypto.Signer, error) {
		return nil, errors.New("tpm unavailable")
	}

	stateDir := t.TempDir()
	s1, err := LoadOrCreateSigner(stateDir, "win-dev-1")
	if err != nil {
		t.Fatalf("LoadOrCreateSigner first call: %v", err)
	}
	if s1.HardwareBacked() {
		t.Fatal("HardwareBacked() = true, want false on software fallback")
	}
	keyPath := filepath.Join(stateDir, "keys", "win-dev-1.p256.key")
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("expected software key at %s: %v", keyPath, err)
	}
	markerPath := filepath.Join(stateDir, "keys", "win-dev-1.tpm")
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("expected no TPM marker after fallback, got err=%v", err)
	}

	// Reload uses the existing software key without invoking TPM CNG.
	openCNGSignerFn = func(_ string, _ bool) (crypto.Signer, error) {
		t.Fatal("openCNGSignerFn called when software key already exists")
		return nil, errors.New("unexpected")
	}
	s2, err := LoadOrCreateSigner(stateDir, "win-dev-1")
	if err != nil {
		t.Fatalf("LoadOrCreateSigner second call: %v", err)
	}
	if !bytes.Equal(s1.PublicKeySPKI(), s2.PublicKeySPKI()) {
		t.Fatal("reloaded software signer returned a different public key")
	}
}

func TestLoadOrCreateSigner_FailClosedOnTPMMarker(t *testing.T) {
	orig := openCNGSignerFn
	t.Cleanup(func() { openCNGSignerFn = orig })

	stateDir := t.TempDir()
	markerPath := filepath.Join(stateDir, "keys", "win-tpm-dev.tpm")
	if err := writeTPMMarker(markerPath); err != nil {
		t.Fatalf("writeTPMMarker: %v", err)
	}

	var gotAllowCreate bool
	openCNGSignerFn = func(_ string, allowCreate bool) (crypto.Signer, error) {
		gotAllowCreate = allowCreate
		return nil, errors.New("tpm busy")
	}

	_, err := LoadOrCreateSigner(stateDir, "win-tpm-dev")
	if err == nil {
		t.Fatal("LoadOrCreateSigner succeeded despite existing TPM marker and CNG failure")
	}
	if gotAllowCreate {
		t.Fatal("allowCreate = true, want false when TPM marker exists")
	}
	if !strings.Contains(err.Error(), "tpm busy") {
		t.Fatalf("unexpected error: %v", err)
	}
	keyPath := filepath.Join(stateDir, "keys", "win-tpm-dev.p256.key")
	if _, statErr := os.Stat(keyPath); !os.IsNotExist(statErr) {
		t.Fatalf("software key must not be created when TPM marker exists, statErr=%v", statErr)
	}
}

func TestLoadOrCreateSigner_TPMCreatesMarker(t *testing.T) {
	orig := openCNGSignerFn
	t.Cleanup(func() { openCNGSignerFn = orig })

	stub := &stubHWSigner{spki: []byte("fake-spki")}
	var gotKeyName string
	var gotAllowCreate bool
	openCNGSignerFn = func(keyName string, allowCreate bool) (crypto.Signer, error) {
		gotKeyName = keyName
		gotAllowCreate = allowCreate
		return stub, nil
	}

	stateDir := t.TempDir()
	s, err := LoadOrCreateSigner(stateDir, "win-hw-1")
	if err != nil {
		t.Fatalf("LoadOrCreateSigner: %v", err)
	}
	if !s.HardwareBacked() {
		t.Fatal("HardwareBacked() = false, want true")
	}
	if gotKeyName != "PhoneMon-win-hw-1" || !gotAllowCreate {
		t.Fatalf("openCNGSignerFn got (%q, %v), want (%q, true)", gotKeyName, gotAllowCreate, "PhoneMon-win-hw-1")
	}
	markerPath := filepath.Join(stateDir, "keys", "win-hw-1.tpm")
	ok, err := hasTPMMarker(markerPath)
	if err != nil || !ok {
		t.Fatalf("expected TPM marker at %s, got ok=%v err=%v", markerPath, ok, err)
	}
}
