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
	ncryptMachineKeyFlag   = 0x00000020
	bcryptECDSAPublicP256  = 0x31534345 // "ECS1"
	platformCryptoProvider = "Microsoft Platform Crypto Provider"
)

// LoadOrCreateSigner returns a device ECDSA P-256 signer stored under stateDir.
// If a software key already exists on disk, it keeps using that key to preserve existing pairing.
// Otherwise it tries Windows TPM 2.0 CNG and falls back to a software key on any TPM error.
func LoadOrCreateSigner(stateDir, deviceID string) (crypto.Signer, error) {
	keyPath := filepath.Join(stateDir, "keys", deviceID+".p256.key")
	if _, err := os.Stat(keyPath); err == nil {
		signer, loadErr := crypto.LoadOrCreateSoftwareSigner(keyPath)
		if loadErr != nil {
			return nil, fmt.Errorf("load Windows signer for %s: %w", deviceID, loadErr)
		}
		return signer, nil
	}

	if hw, err := openOrCreateCNGSigner("PhoneMon-" + deviceID); err == nil {
		return hw, nil
	} else {
		log.Printf("PhoneMon Windows TPM unavailable for %s (%v): fallback to software key", deviceID, err)
	}

	signer, err := crypto.LoadOrCreateSoftwareSigner(keyPath)
	if err != nil {
		return nil, fmt.Errorf("load Windows signer for %s: %w", deviceID, err)
	}
	return signer, nil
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
	return crypto.EncodeP1363ToASN1(sigBuf[:cbResult])
}

func openOrCreateCNGSigner(keyName string) (*cngSigner, error) {
	if procNCryptOpenStorageProvider.Find() != nil {
		return nil, errors.New("ncrypt.dll unavailable")
	}
	hProv, hKey, err := openCNGKey(keyName, true)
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
	if status != 0 || cbResult < 72 {
		return nil, fmt.Errorf("NCryptExportKey size query failed: 0x%x (size=%d)", uint32(status), cbResult)
	}
	buf := make([]byte, cbResult)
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
	if status != 0 || cbResult < 72 {
		return nil, fmt.Errorf("NCryptExportKey failed: 0x%x", uint32(status))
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
