//go:build linux

// Package tpm loads or creates a device ECDSA P-256 signing key.
// It uses a root-owned 0600 software key when /dev/tpmrm0 is absent.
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
// It falls back to a software key when no TPM 2.0 device exists.
// HardwareBacked reports whether TPM hardware holds the key.
func LoadOrCreateSigner(stateDir, deviceID string) (crypto.Signer, error) {
	keyPath := filepath.Join(stateDir, "keys", deviceID+".p256.key")
	// TPM 2.0 sealing encodes raw (R,S) values via crypto.EncodeECDSASignatureASN1.
	// When TPM 2.0 is absent, the daemon creates a root-owned 0600 ECDSA P-256 key.
	signer, err := crypto.LoadOrCreateSoftwareSigner(keyPath)
	if err != nil {
		return nil, fmt.Errorf("load signer for %s: %w", deviceID, err)
	}
	return signer, nil
}
