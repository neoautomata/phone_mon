// Package crypto implements ECDSA P-256 device signing, ASN.1 DER encoding, and canonical payloads.
package crypto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// MaxClockSkewMs bounds how far a client clock may differ from server time (5 minutes).
const MaxClockSkewMs = 5 * 60 * 1000

// Signer abstracts a hardware-backed (TPM 2.0) or software ECDSA P-256 signing key.
type Signer interface {
	PublicKeySPKI() []byte
	HardwareBacked() bool
	// SignPayload signs payload with ECDSA-SHA256 and returns an ASN.1 DER signature.
	SignPayload(payload []byte) ([]byte, error)
}

type ecdsaASN1Sig struct {
	R, S *big.Int
}

// EncodeECDSASignatureASN1 encodes raw big-endian R and S scalars into ASN.1 DER.
// Linux TPM 2.0 and Windows CNG output raw R and S values that must be DER-encoded
// to match phonemon-server's ecdsa.VerifyASN1 check.
func EncodeECDSASignatureASN1(rBytes, sBytes []byte) ([]byte, error) {
	if len(rBytes) == 0 || len(sBytes) == 0 {
		return nil, errors.New("signature scalars must not be empty")
	}
	r := new(big.Int).SetBytes(rBytes)
	s := new(big.Int).SetBytes(sBytes)
	if r.Sign() <= 0 || s.Sign() <= 0 {
		return nil, errors.New("signature scalars must be positive")
	}
	return asn1.Marshal(ecdsaASN1Sig{R: r, S: s})
}

// EncodeP1363ToASN1 converts a fixed 64-byte IEEE P1363 (R || S) signature to ASN.1 DER.
func EncodeP1363ToASN1(p1363 []byte) ([]byte, error) {
	if len(p1363) != 64 {
		return nil, fmt.Errorf("expected 64-byte P-256 P1363 signature, got %d bytes", len(p1363))
	}
	return EncodeECDSASignatureASN1(p1363[:32], p1363[32:])
}

// SoftwareSigner holds an ECDSA P-256 key in memory and optionally persists it on disk.
type SoftwareSigner struct {
	priv    *ecdsa.PrivateKey
	spkiDER []byte
}

// NewSoftwareSigner creates a fresh software ECDSA P-256 signer.
func NewSoftwareSigner() (*SoftwareSigner, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate P-256 key: %w", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("marshal SPKI public key: %w", err)
	}
	return &SoftwareSigner{priv: priv, spkiDER: spki}, nil
}

const maxSoftwareKeyBytes = 64 * 1024

// LoadOrCreateSoftwareSigner loads a PKCS#8 DER key from path or generates one with mode 0600.
func LoadOrCreateSoftwareSigner(path string) (*SoftwareSigner, error) {
	f, err := openReadNoFollow(path)
	if err == nil {
		defer func() {
			// Read errors are checked explicitly before closing.
			_ = f.Close()
		}()
		info, statErr := f.Stat()
		if statErr != nil {
			return nil, fmt.Errorf("stat software key: %w", statErr)
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("software key path must be a regular file")
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			return nil, errors.New("software key file permissions must not allow group or world access")
		}
		raw, readErr := io.ReadAll(io.LimitReader(f, maxSoftwareKeyBytes+1))
		if readErr != nil {
			return nil, fmt.Errorf("read software key: %w", readErr)
		}
		if len(raw) > maxSoftwareKeyBytes {
			return nil, errors.New("software key file exceeds maximum size")
		}
		return ParseSoftwareSigner(raw)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("open software key: %w", err)
	}

	signer, err := NewSoftwareSigner()
	if err != nil {
		return nil, err
	}
	if err := signer.SavePKCS8(path); err != nil {
		return nil, err
	}
	return signer, nil
}

// ParseSoftwareSigner decodes a PKCS#8 DER ECDSA P-256 private key.
func ParseSoftwareSigner(pkcs8DER []byte) (*SoftwareSigner, error) {
	parsed, err := x509.ParsePKCS8PrivateKey(pkcs8DER)
	if err != nil {
		return nil, fmt.Errorf("parse PKCS#8 key: %w", err)
	}
	priv, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || priv.Curve != elliptic.P256() {
		return nil, errors.New("key must use ECDSA curve P-256")
	}
	spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("marshal SPKI public key: %w", err)
	}
	return &SoftwareSigner{priv: priv, spkiDER: spki}, nil
}

// SavePKCS8 writes the private key atomically with 0600 permissions.
func (s *SoftwareSigner) SavePKCS8(path string) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("key path must not be a symlink")
	}
	der, err := x509.MarshalPKCS8PrivateKey(s.priv)
	if err != nil {
		return fmt.Errorf("marshal PKCS#8 key: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create key directory: %w", err)
	}
	f, err := os.CreateTemp(dir, ".key-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary key file: %w", err)
	}
	tmp := f.Name()
	committed := false
	defer func() {
		if !committed {
			// Best-effort cleanup because the original write or rename error takes precedence.
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		// Ignore close failure because the chmod error takes precedence.
		_ = f.Close()
		return fmt.Errorf("set key file permissions: %w", err)
	}
	if _, err := f.Write(der); err != nil {
		// Ignore close failure because the write error takes precedence.
		_ = f.Close()
		return fmt.Errorf("write temporary key file: %w", err)
	}
	if err := f.Sync(); err != nil {
		// Ignore close failure because the sync error takes precedence.
		_ = f.Close()
		return fmt.Errorf("sync temporary key file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temporary key file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replace key file: %w", err)
	}
	committed = true
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("sync key directory: %w", err)
	}
	return nil
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		// Windows FlushFileBuffers rejects directory handles with ERROR_ACCESS_DENIED.
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// PublicKeySPKI returns a copy of the X.509 SPKI DER public key bytes.
func (s *SoftwareSigner) PublicKeySPKI() []byte {
	out := make([]byte, len(s.spkiDER))
	copy(out, s.spkiDER)
	return out
}

// HardwareBacked returns false for software keys.
func (s *SoftwareSigner) HardwareBacked() bool {
	return false
}

// SignPayload creates an ASN.1 DER ECDSA-SHA256 signature over payload.
func (s *SoftwareSigner) SignPayload(payload []byte) ([]byte, error) {
	digest := sha256.Sum256(payload)
	return ecdsa.SignASN1(rand.Reader, s.priv, digest[:])
}

// VerifySignature checks an ASN.1 DER ECDSA-SHA256 signature against an SPKI DER public key.
func VerifySignature(spkiDER, payload, sigASN1 []byte) bool {
	parsed, err := x509.ParsePKIXPublicKey(spkiDER)
	if err != nil {
		return false
	}
	pub, ok := parsed.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return false
	}
	digest := sha256.Sum256(payload)
	return ecdsa.VerifyASN1(pub, digest[:], sigASN1)
}

// SHA256Hex returns the lowercase SHA-256 hex digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// HashToken returns the lowercase SHA-256 hex digest of a trimmed pairing token.
func HashToken(token string) string {
	return SHA256Hex([]byte(strings.TrimSpace(token)))
}

// KeyFingerprint returns the first 16 hex characters of the SPKI SHA-256 digest.
func KeyFingerprint(spkiDER []byte) string {
	return SHA256Hex(spkiDER)[:16]
}

// CanonicalPairPayload builds the exact byte sequence signed during device pairing.
func CanonicalPairPayload(deviceID, tokenSHA256Hex string, timestampMs int64, spkiSHA256Hex string) []byte {
	var b strings.Builder
	b.WriteString("pair-v1\n")
	b.WriteString(deviceID)
	b.WriteByte('\n')
	b.WriteString(strings.ToLower(tokenSHA256Hex))
	b.WriteByte('\n')
	b.WriteString(strconv.FormatInt(timestampMs, 10))
	b.WriteByte('\n')
	b.WriteString(strings.ToLower(spkiSHA256Hex))
	return []byte(b.String())
}

// CanonicalRequestPayload builds the exact byte sequence signed on every ingest request.
func CanonicalRequestPayload(method, path, deviceID string, timestampMs int64, seq uint64, bodySHA256Hex string) []byte {
	var b strings.Builder
	b.WriteString("req-v1\n")
	b.WriteString(strings.ToUpper(method))
	b.WriteByte('\n')
	b.WriteString(path)
	b.WriteByte('\n')
	b.WriteString(deviceID)
	b.WriteByte('\n')
	b.WriteString(strconv.FormatInt(timestampMs, 10))
	b.WriteByte('\n')
	b.WriteString(strconv.FormatUint(seq, 10))
	b.WriteByte('\n')
	b.WriteString(strings.ToLower(bodySHA256Hex))
	return []byte(b.String())
}
