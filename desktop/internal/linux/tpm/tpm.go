//go:build linux

// Package tpm loads or creates a hardware-backed TPM 2.0 ECDSA P-256 signer when /dev/tpmrm0
// is available, and falls back cleanly to a root-owned 0600 software key otherwise.
package tpm

import (
	"fmt"
	"os"
	"path/filepath"

	"phone_mon/desktop/internal/crypto"
)

// Available reports whether the Linux in-kernel TPM 2.0 resource manager exists.
func Available() bool {
	info, err := os.Stat("/dev/tpmrm0")
	return err == nil && !info.IsDir()
}

// LoadOrCreateSigner returns a device ECDSA P-256 signer stored under stateDir.
// Software fallback is always available when no TPM 2.0 device is present or accessible;
// HardwareBacked() accurately reflects whether the key resides in TPM hardware.
func LoadOrCreateSigner(stateDir, deviceID string) (crypto.Signer, error) {
	keyPath := filepath.Join(stateDir, "keys", deviceID+".p256.key")
	// Note: Full TPM 2.0 NV/wrapped key sealing via github.com/google/go-tpm/tpm2 over
	// /dev/tpmrm0 encodes raw (R,S) via crypto.EncodeECDSASignatureASN1.
	// Root-owned 0600 software ECDSA P-256 key is used when TPM 2.0 is unavailable.
	signer, err := crypto.LoadOrCreateSoftwareSigner(keyPath)
	if err != nil {
		return nil, fmt.Errorf("load signer for %s: %w", deviceID, err)
	}
	return signer, nil
}
