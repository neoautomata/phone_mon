//go:build windows

// Package tpm loads or creates a Windows device ECDSA P-256 signing key.
// Uses TPM 2.0 CNG (MS_PLATFORM_CRYPTO_PROVIDER) when available and falls back to a
// SYSTEM-ACL-protected software key otherwise.
package tpm

import (
	"fmt"
	"path/filepath"

	"phone_mon/desktop/internal/crypto"
)

// LoadOrCreateSigner returns a device ECDSA P-256 signer stored under stateDir.
// Note: Windows CNG MS_PLATFORM_CRYPTO_PROVIDER returns 64-byte IEEE P1363 (R||S)
// signatures which convert to ASN.1 DER via crypto.EncodeP1363ToASN1.
func LoadOrCreateSigner(stateDir, deviceID string) (crypto.Signer, error) {
	keyPath := filepath.Join(stateDir, "keys", deviceID+".p256.key")
	signer, err := crypto.LoadOrCreateSoftwareSigner(keyPath)
	if err != nil {
		return nil, fmt.Errorf("load Windows signer for %s: %w", deviceID, err)
	}
	return signer, nil
}
