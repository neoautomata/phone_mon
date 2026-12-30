//go:build windows

// Package tpm loads or creates a Windows device ECDSA P-256 signing key.
// Uses TPM 2.0 CNG (Microsoft Platform Crypto Provider) when available and falls back to a
// SYSTEM-ACL-protected software key on any TPM or CNG error.
package tpm

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"phone_mon/desktop/internal/crypto"
)

var (
	ncrypt                        = windows.NewLazySystemDLL("ncrypt.dll")
	procNCryptOpenStorageProvider = ncrypt.NewProc("NCryptOpenStorageProvider")
	procNCryptOpenKey             = ncrypt.NewProc("NCryptOpenKey")
	procNCryptCreatePersistedKey  = ncrypt.NewProc("NCryptCreatePersistedKey")
	procNCryptFinalizeKey         = ncrypt.NewProc("NCryptFinalizeKey")
	procNCryptExportKey           = ncrypt.NewProc("NCryptExportKey")
	procNCryptSignHash            = ncrypt.NewProc("NCryptSignHash")
	procNCryptFreeObject          = ncrypt.NewProc("NCryptFreeObject")
)

const (
	ncryptMachineKeyFlag     = 0x00000020
	bcryptECDSAPublicP256    = 0x31534345 // "ECS1"
	platformCryptoProvider   = "Microsoft Platform Crypto Provider"
	maxCNGPublicKeyBlobBytes = 4096
)

// openCNGSignerFn allows unit tests to inject deterministic TPM outcomes.
var openCNGSignerFn = func(keyName string, allowCreate bool) (crypto.Signer, error) {
	return openOrCreateCNGSigner(keyName, allowCreate)
}

// LoadOrCreateSigner returns a device ECDSA P-256 signer stored under stateDir.
// If a software key exists on disk, it uses that key to preserve existing pairing.
// If a TPM marker exists, it fails closed on TPM errors so SCM retries instead of creating a conflicting software key.
// Otherwise it tries Windows TPM 2.0 CNG and falls back to a software key when TPM is unavailable.
func LoadOrCreateSigner(stateDir, deviceID string) (crypto.Signer, error) {
	keysDir := filepath.Join(stateDir, "keys")
	keyPath := filepath.Join(keysDir, deviceID+".p256.key")
	markerPath := filepath.Join(keysDir, deviceID+".tpm")

	if _, err := os.Lstat(keyPath); err == nil {
		signer, loadErr := crypto.LoadOrCreateSoftwareSigner(keyPath)
		if loadErr != nil {
			return nil, fmt.Errorf("load Windows signer for %s: %w", deviceID, loadErr)
		}
		return signer, nil
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("stat Windows software key for %s: %w", deviceID, err)
	}

	hasMarker, err := hasTPMMarker(markerPath)
	if err != nil {
		return nil, fmt.Errorf("check TPM marker for %s: %w", deviceID, err)
	}

	hw, err := openCNGSignerFn("PhoneMon-"+deviceID, !hasMarker)
	if err == nil {
		if !hasMarker {
			if mkErr := writeTPMMarker(markerPath); mkErr != nil {
				return nil, fmt.Errorf("write TPM marker for %s: %w", deviceID, mkErr)
			}
		}
		return hw, nil
	}
	if hasMarker {
		return nil, fmt.Errorf("load Windows TPM signer for %s: %w", deviceID, err)
	}
	log.Printf("PhoneMon Windows TPM unavailable for %s (%v): fallback to software key", deviceID, err)

	signer, err := crypto.LoadOrCreateSoftwareSigner(keyPath)
	if err != nil {
		return nil, fmt.Errorf("load Windows signer for %s: %w", deviceID, err)
	}
	return signer, nil
}

func hasTPMMarker(path string) (bool, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return false, fmt.Errorf("refuse non-regular TPM marker %s", path)
	}
	return true, nil
}

func writeTPMMarker(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create keys directory: %w", err)
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat keys directory: %w", err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return fmt.Errorf("refuse symlink keys directory %s", dir)
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return fmt.Errorf("refuse non-regular TPM marker %s", path)
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	f, err := os.CreateTemp(dir, ".tpm-marker-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary TPM marker: %w", err)
	}
	tmp := f.Name()
	committed := false
	defer func() {
		if !committed {
			// Ignore remove error because the original write or rename error takes precedence.
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		// Ignore close error because the chmod error takes precedence.
		_ = f.Close()
		return fmt.Errorf("set TPM marker permissions: %w", err)
	}
	if _, err := f.Write([]byte("tpm\n")); err != nil {
		// Ignore close error because the write error takes precedence.
		_ = f.Close()
		return fmt.Errorf("write temporary TPM marker: %w", err)
	}
	if err := f.Sync(); err != nil {
		// Ignore close error because the sync error takes precedence.
		_ = f.Close()
		return fmt.Errorf("sync temporary TPM marker: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temporary TPM marker: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replace TPM marker: %w", err)
	}
	committed = true
	return nil
}

type cngSigner struct {
	mu      sync.Mutex
	keyName string
	spkiDER []byte
}

func (s *cngSigner) HardwareBacked() bool {
	return true
}

func (s *cngSigner) PublicKeySPKI() []byte {
	out := make([]byte, len(s.spkiDER))
	copy(out, s.spkiDER)
	return out
}

func (s *cngSigner) SignPayload(payload []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	hProv, hKey, err := openCNGKey(s.keyName, false)
	if err != nil {
		return nil, fmt.Errorf("open CNG TPM key: %w", err)
	}
	defer func() {
		// Ignore free errors on CNG key handle after signing completes.
		_, _, _ = procNCryptFreeObject.Call(hKey)
		// Ignore free errors on CNG provider handle after signing completes.
		_, _, _ = procNCryptFreeObject.Call(hProv)
	}()

	digest := sha256.Sum256(payload)
	sigBuf := make([]byte, 128)
	var cbResult uint32
	// NCryptSignHash returns a SECURITY_STATUS in status and does not set GetLastError.
	status, _, _ := procNCryptSignHash.Call(
		hKey,
		0,
		uintptr(unsafe.Pointer(&digest[0])),
		uintptr(len(digest)),
		uintptr(unsafe.Pointer(&sigBuf[0])),
		uintptr(len(sigBuf)),
		uintptr(unsafe.Pointer(&cbResult)),
		0,
	)
	if status != 0 {
		return nil, fmt.Errorf("NCryptSignHash failed: 0x%x", uint32(status))
	}
	if cbResult != 64 {
		return nil, fmt.Errorf("NCryptSignHash returned unexpected length %d", cbResult)
	}
	return crypto.EncodeP1363ToASN1(sigBuf[:cbResult])
}

func openOrCreateCNGSigner(keyName string, allowCreate bool) (*cngSigner, error) {
	if procNCryptOpenStorageProvider.Find() != nil {
		return nil, errors.New("ncrypt.dll unavailable")
	}
	hProv, hKey, err := openCNGKey(keyName, allowCreate)
	if err != nil {
		return nil, err
	}
	spkiDER, err := exportCNGPublicKeySPKI(hKey)
	// Ignore free errors on CNG key handle after exporting the public key.
	_, _, _ = procNCryptFreeObject.Call(hKey)
	// Ignore free errors on CNG provider handle after exporting the public key.
	_, _, _ = procNCryptFreeObject.Call(hProv)
	if err != nil {
		return nil, err
	}
	s := &cngSigner{
		keyName: keyName,
		spkiDER: spkiDER,
	}
	// Smoke-test signing before returning so broken CNG/TPM hardware falls back to a software key.
	if _, err := s.SignPayload([]byte("phonemon-tpm-selftest")); err != nil {
		return nil, fmt.Errorf("verify CNG TPM key: %w", err)
	}
	return s, nil
}

func openCNGKey(keyName string, allowCreate bool) (uintptr, uintptr, error) {
	provPtr, err := windows.UTF16PtrFromString(platformCryptoProvider)
	if err != nil {
		return 0, 0, err
	}
	var hProv uintptr
	// NCryptOpenStorageProvider returns a SECURITY_STATUS in status and does not set GetLastError.
	status, _, _ := procNCryptOpenStorageProvider.Call(
		uintptr(unsafe.Pointer(&hProv)),
		uintptr(unsafe.Pointer(provPtr)),
		0,
	)
	if status != 0 {
		return 0, 0, fmt.Errorf("NCryptOpenStorageProvider failed: 0x%x", uint32(status))
	}

	keyPtr, err := windows.UTF16PtrFromString(keyName)
	if err != nil {
		// Ignore free error because the UTF16 conversion error takes precedence.
		_, _, _ = procNCryptFreeObject.Call(hProv)
		return 0, 0, err
	}

	var hKey uintptr
	// NCryptOpenKey returns a SECURITY_STATUS in status and does not set GetLastError.
	status, _, _ = procNCryptOpenKey.Call(
		hProv,
		uintptr(unsafe.Pointer(&hKey)),
		uintptr(unsafe.Pointer(keyPtr)),
		0,
		ncryptMachineKeyFlag,
	)
	if status == 0 {
		return hProv, hKey, nil
	}
	if !allowCreate {
		// Ignore free error because the NCryptOpenKey error takes precedence.
		_, _, _ = procNCryptFreeObject.Call(hProv)
		return 0, 0, fmt.Errorf("NCryptOpenKey failed: 0x%x", uint32(status))
	}

	algPtr, err := windows.UTF16PtrFromString("ECDSA_P256")
	if err != nil {
		// Ignore free error because the UTF16 conversion error takes precedence.
		_, _, _ = procNCryptFreeObject.Call(hProv)
		return 0, 0, err
	}
	// NCryptCreatePersistedKey returns a SECURITY_STATUS in status and does not set GetLastError.
	status, _, _ = procNCryptCreatePersistedKey.Call(
		hProv,
		uintptr(unsafe.Pointer(&hKey)),
		uintptr(unsafe.Pointer(algPtr)),
		uintptr(unsafe.Pointer(keyPtr)),
		0,
		ncryptMachineKeyFlag,
	)
	if status != 0 {
		// Ignore free error because the NCryptCreatePersistedKey error takes precedence.
		_, _, _ = procNCryptFreeObject.Call(hProv)
		return 0, 0, fmt.Errorf("NCryptCreatePersistedKey failed: 0x%x", uint32(status))
	}

	// NCryptFinalizeKey returns a SECURITY_STATUS in status and does not set GetLastError.
	status, _, _ = procNCryptFinalizeKey.Call(hKey, 0)
	if status != 0 {
		// Ignore free errors because the NCryptFinalizeKey error takes precedence.
		_, _, _ = procNCryptFreeObject.Call(hKey)
		// Ignore free error on provider handle because the NCryptFinalizeKey error takes precedence.
		_, _, _ = procNCryptFreeObject.Call(hProv)
		return 0, 0, fmt.Errorf("NCryptFinalizeKey failed: 0x%x", uint32(status))
	}
	return hProv, hKey, nil
}

func exportCNGPublicKeySPKI(hKey uintptr) ([]byte, error) {
	blobType, err := windows.UTF16PtrFromString("ECCPUBLICBLOB")
	if err != nil {
		return nil, err
	}
	var cbResult uint32
	// NCryptExportKey returns a SECURITY_STATUS in status and does not set GetLastError.
	status, _, _ := procNCryptExportKey.Call(
		hKey,
		0,
		uintptr(unsafe.Pointer(blobType)),
		0,
		0,
		0,
		uintptr(unsafe.Pointer(&cbResult)),
		0,
	)
	if status != 0 || cbResult < 72 || cbResult > maxCNGPublicKeyBlobBytes {
		return nil, fmt.Errorf("NCryptExportKey size query failed: 0x%x (size=%d)", uint32(status), cbResult)
	}
	buf := make([]byte, cbResult)
	// NCryptExportKey returns a SECURITY_STATUS in status and does not set GetLastError.
	status, _, _ = procNCryptExportKey.Call(
		hKey,
		0,
		uintptr(unsafe.Pointer(blobType)),
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		uintptr(unsafe.Pointer(&cbResult)),
		0,
	)
	if status != 0 || cbResult < 72 || int(cbResult) > len(buf) {
		return nil, fmt.Errorf("NCryptExportKey failed: 0x%x (size=%d)", uint32(status), cbResult)
	}
	magic := binary.LittleEndian.Uint32(buf[0:4])
	cbKey := binary.LittleEndian.Uint32(buf[4:8])
	if magic != bcryptECDSAPublicP256 || cbKey != 32 || int(8+2*cbKey) > int(cbResult) {
		return nil, fmt.Errorf("unexpected ECCPUBLICBLOB header magic=0x%x cbKey=%d", magic, cbKey)
	}
	pub := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(buf[8 : 8+32]),
		Y:     new(big.Int).SetBytes(buf[40 : 40+32]),
	}
	return x509.MarshalPKIXPublicKey(pub)
}
