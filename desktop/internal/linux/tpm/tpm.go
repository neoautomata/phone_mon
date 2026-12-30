//go:build linux

// Package tpm loads or creates a Linux device ECDSA P-256 signing key.
// It uses /dev/tpmrm0 when available and falls back to a root-owned 0600 software key on any TPM error.
package tpm

import (
	"bytes"
	"crypto/ecdh"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"phone_mon/desktop/internal/crypto"
)

const (
	tpmDevicePath = "/dev/tpmrm0"

	tpmSTNoSessions uint16 = 0x8001
	tpmSTSessions   uint16 = 0x8002

	tpmCCCreatePrimary uint32 = 0x00000131
	tpmCCCreate        uint32 = 0x00000153
	tpmCCLoad          uint32 = 0x00000157
	tpmCCSign          uint32 = 0x0000015D
	tpmCCFlushContext  uint32 = 0x00000165

	tpmRHOwner uint32 = 0x40000001
	tpmRSPW    uint32 = 0x40000009

	tpmAlgSHA256 uint16 = 0x000B
	tpmAlgAES    uint16 = 0x0006
	tpmAlgECC    uint16 = 0x0023
	tpmAlgECDSA  uint16 = 0x0018
	tpmAlgNull   uint16 = 0x0010
	tpmAlgCFB    uint16 = 0x0043
	tpmECCP256   uint16 = 0x0003
)

// Available reports whether the Linux in-kernel TPM 2.0 resource manager exists.
func Available() bool {
	info, err := os.Stat(tpmDevicePath)
	return err == nil && !info.IsDir()
}

// LoadOrCreateSigner returns a device ECDSA P-256 signer stored under stateDir.
// It reuses any existing software key on disk to preserve pairing.
// It returns an error if an existing TPM key fails to load.
// Otherwise it tries /dev/tpmrm0 and uses a 0600 software key on error.
func LoadOrCreateSigner(stateDir, deviceID string) (crypto.Signer, error) {
	softPath := filepath.Join(stateDir, "keys", deviceID+".p256.key")
	if info, err := os.Lstat(softPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("software key path %s must be a regular file", softPath)
		}
		signer, loadErr := crypto.LoadOrCreateSoftwareSigner(softPath)
		if loadErr != nil {
			return nil, fmt.Errorf("load signer for %s: %w", deviceID, loadErr)
		}
		return signer, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat software key for %s: %w", deviceID, err)
	}

	tpmPath := filepath.Join(stateDir, "keys", deviceID+".tpm2.json")
	if info, err := os.Lstat(tpmPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("TPM key path %s must be a regular file", tpmPath)
		}
		hw, loadErr := loadTPMSigner(tpmPath)
		if loadErr != nil {
			return nil, fmt.Errorf("load TPM signer for %s: %w", deviceID, loadErr)
		}
		return hw, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat TPM key for %s: %w", deviceID, err)
	}

	if Available() {
		if hw, err := createTPMSigner(tpmPath); err == nil {
			return hw, nil
		} else {
			log.Printf("PhoneMon Linux TPM unavailable for %s (%v): fallback to software key", deviceID, err)
		}
	}

	signer, err := crypto.LoadOrCreateSoftwareSigner(softPath)
	if err != nil {
		return nil, fmt.Errorf("load signer for %s: %w", deviceID, err)
	}
	return signer, nil
}

type persistedTPMKey struct {
	PublicB64  string `json:"public_b64"`
	PrivateB64 string `json:"private_b64"`
	SPKIB64    string `json:"spki_b64"`
}

type linuxTPMSigner struct {
	mu      sync.Mutex
	pubBlob []byte
	prvBlob []byte
	spkiDER []byte
}

func (s *linuxTPMSigner) HardwareBacked() bool {
	return true
}

func (s *linuxTPMSigner) PublicKeySPKI() []byte {
	out := make([]byte, len(s.spkiDER))
	copy(out, s.spkiDER)
	return out
}

func (s *linuxTPMSigner) SignPayload(payload []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	f, err := os.OpenFile(tpmDevicePath, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", tpmDevicePath, err)
	}
	defer func() {
		// Ignore close error on TPM character device after signing completes.
		_ = f.Close()
	}()

	primaryHandle, err := tpmCreatePrimary(f)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Ignore flush error because /dev/tpmrm0 reclaims transient handles on close.
		_ = tpmFlushContext(f, primaryHandle)
	}()

	keyHandle, err := tpmLoad(f, primaryHandle, s.prvBlob, s.pubBlob)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Ignore flush error because /dev/tpmrm0 reclaims transient handles on close.
		_ = tpmFlushContext(f, keyHandle)
	}()

	digest := sha256.Sum256(payload)
	rBytes, sBytes, err := tpmSignECDSA(f, keyHandle, digest[:])
	if err != nil {
		return nil, err
	}
	return crypto.EncodeECDSASignatureASN1(rBytes, sBytes)
}

const maxTPMKeyBytes = 64 * 1024

func openReadNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func loadTPMSigner(path string) (*linuxTPMSigner, error) {
	f, err := openReadNoFollow(path)
	if err != nil {
		return nil, fmt.Errorf("open saved TPM key: %w", err)
	}
	defer func() {
		// Ignore close error on read-only TPM key file.
		_ = f.Close()
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat saved TPM key: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("saved TPM key %s must be a regular file", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxTPMKeyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read saved TPM key: %w", err)
	}
	if int64(len(raw)) > maxTPMKeyBytes {
		return nil, fmt.Errorf("saved TPM key exceeds %d bytes", maxTPMKeyBytes)
	}
	var saved persistedTPMKey
	if err := json.Unmarshal(raw, &saved); err != nil {
		return nil, fmt.Errorf("parse saved TPM key: %w", err)
	}
	pubBlob, err := base64.StdEncoding.DecodeString(saved.PublicB64)
	if err != nil {
		return nil, err
	}
	prvBlob, err := base64.StdEncoding.DecodeString(saved.PrivateB64)
	if err != nil {
		return nil, err
	}
	spkiDER, err := base64.StdEncoding.DecodeString(saved.SPKIB64)
	if err != nil {
		return nil, err
	}
	s := &linuxTPMSigner{pubBlob: pubBlob, prvBlob: prvBlob, spkiDER: spkiDER}
	// Smoke-check that the TPM can still load and sign with this key.
	if _, err := s.SignPayload([]byte("phonemon-tpm-selftest")); err != nil {
		return nil, fmt.Errorf("verify saved TPM key: %w", err)
	}
	return s, nil
}

func createTPMSigner(path string) (*linuxTPMSigner, error) {
	prvBlob, pubBlob, spkiDER, err := generateTPMKeyMaterial()
	if err != nil {
		return nil, err
	}

	s := &linuxTPMSigner{pubBlob: pubBlob, prvBlob: prvBlob, spkiDER: spkiDER}
	// Smoke-test signing before persisting so broken TPM hardware falls back to a software key.
	if _, err := s.SignPayload([]byte("phonemon-tpm-selftest")); err != nil {
		return nil, fmt.Errorf("verify new TPM key: %w", err)
	}

	saved := persistedTPMKey{
		PublicB64:  base64.StdEncoding.EncodeToString(pubBlob),
		PrivateB64: base64.StdEncoding.EncodeToString(prvBlob),
		SPKIB64:    base64.StdEncoding.EncodeToString(spkiDER),
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic0600(path, raw); err != nil {
		return nil, err
	}
	return s, nil
}

func generateTPMKeyMaterial() (prvBlob, pubBlob, spkiDER []byte, err error) {
	f, err := os.OpenFile(tpmDevicePath, os.O_RDWR, 0)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open %s: %w", tpmDevicePath, err)
	}
	defer func() {
		// Ignore close error on TPM character device after key generation completes.
		_ = f.Close()
	}()

	primaryHandle, err := tpmCreatePrimary(f)
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() {
		// Ignore flush error because /dev/tpmrm0 reclaims transient handles on close.
		_ = tpmFlushContext(f, primaryHandle)
	}()

	prvBlob, pubBlob, err = tpmCreateECDSAKey(f, primaryHandle)
	if err != nil {
		return nil, nil, nil, err
	}
	spkiDER, err = extractSPKIFromTPM2BPublic(pubBlob)
	if err != nil {
		return nil, nil, nil, err
	}
	return prvBlob, pubBlob, spkiDER, nil
}

func writeFileAtomic0600(path string, data []byte) error {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("target path %s must be a regular file", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tpm2-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			// Ignore remove error because the temp file may already be gone.
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		// Ignore close error because the chmod error takes precedence.
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		// Ignore close error because the write error takes precedence.
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		// Ignore close error because the sync error takes precedence.
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	keep = true
	dirFile, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := dirFile.Sync()
	closeErr := dirFile.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func tpmCommand(rw io.ReadWriter, tag uint16, cmdCode uint32, body []byte) ([]byte, error) {
	total := uint32(10 + len(body))
	var hdr [10]byte
	binary.BigEndian.PutUint16(hdr[0:2], tag)
	binary.BigEndian.PutUint32(hdr[2:6], total)
	binary.BigEndian.PutUint32(hdr[6:10], cmdCode)

	req := make([]byte, 0, total)
	req = append(req, hdr[:]...)
	req = append(req, body...)
	if _, err := rw.Write(req); err != nil {
		return nil, fmt.Errorf("write TPM command 0x%x: %w", cmdCode, err)
	}

	resp := make([]byte, 4096)
	n, err := rw.Read(resp)
	if err != nil {
		return nil, fmt.Errorf("read TPM response 0x%x: %w", cmdCode, err)
	}
	if n < 10 {
		return nil, fmt.Errorf("short TPM response (%d bytes)", n)
	}
	respSize := binary.BigEndian.Uint32(resp[2:6])
	rc := binary.BigEndian.Uint32(resp[6:10])
	if rc != 0 {
		return nil, fmt.Errorf("TPM command 0x%x failed with RC=0x%08x", cmdCode, rc)
	}
	if respSize < 10 || int(respSize) > n {
		return nil, fmt.Errorf("invalid TPM response length: got %d want %d", n, respSize)
	}
	return resp[10:respSize], nil
}

func appendEmptyPWAuth(buf []byte) []byte {
	// Authorization area: 9 bytes = handle(4) + nonce(2=0) + attrs(1=0) + hmac(2=0).
	buf = binary.BigEndian.AppendUint32(buf, 9)
	buf = binary.BigEndian.AppendUint32(buf, tpmRSPW)
	buf = binary.BigEndian.AppendUint16(buf, 0)
	buf = append(buf, 0)
	buf = binary.BigEndian.AppendUint16(buf, 0)
	return buf
}

func appendTPM2B(buf []byte, data []byte) []byte {
	buf = binary.BigEndian.AppendUint16(buf, uint16(len(data)))
	return append(buf, data...)
}

func readTPM2B(r *bytes.Reader) ([]byte, error) {
	var sz uint16
	if err := binary.Read(r, binary.BigEndian, &sz); err != nil {
		return nil, err
	}
	out := make([]byte, sz)
	if _, err := io.ReadFull(r, out); err != nil {
		return nil, err
	}
	return out, nil
}

func tpmCreatePrimary(rw io.ReadWriter) (uint32, error) {
	var body []byte
	body = binary.BigEndian.AppendUint32(body, tpmRHOwner)
	body = appendEmptyPWAuth(body)

	// inSensitive: userAuth(0) + data(0).
	body = appendTPM2B(body, []byte{0, 0, 0, 0})

	// inPublic: ECC P-256 restricted storage primary key.
	var pub []byte
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgECC)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgSHA256)
	// Set fixedTPM, fixedParent, sensitiveDataOrigin, userWithAuth, restricted, decrypt.
	pub = binary.BigEndian.AppendUint32(pub, 0x00030072)
	pub = appendTPM2B(pub, nil) // Empty authPolicy.
	// TPMS_ECC_PARMS: AES-128-CFB symmetric, NULL scheme, P256 curve, NULL KDF.
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgAES)
	pub = binary.BigEndian.AppendUint16(pub, 128)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgCFB)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgNull)
	pub = binary.BigEndian.AppendUint16(pub, tpmECCP256)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgNull)
	// Unique point: empty x and y.
	pub = appendTPM2B(pub, nil)
	pub = appendTPM2B(pub, nil)
	body = appendTPM2B(body, pub)

	// Empty outsideInfo and creationPCR count 0.
	body = appendTPM2B(body, nil)
	body = binary.BigEndian.AppendUint32(body, 0)

	resp, err := tpmCommand(rw, tpmSTSessions, tpmCCCreatePrimary, body)
	if err != nil {
		return 0, err
	}
	if len(resp) < 4 {
		return 0, errors.New("short CreatePrimary response")
	}
	return binary.BigEndian.Uint32(resp[0:4]), nil
}

func tpmCreateECDSAKey(rw io.ReadWriter, parentHandle uint32) (prvBlob, pubBlob []byte, err error) {
	var body []byte
	body = binary.BigEndian.AppendUint32(body, parentHandle)
	body = appendEmptyPWAuth(body)

	// inSensitive: userAuth(0) + data(0).
	body = appendTPM2B(body, []byte{0, 0, 0, 0})

	// inPublic: unrestricted ECDSA P-256 SHA-256 signing key.
	var pub []byte
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgECC)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgSHA256)
	// Set fixedTPM, fixedParent, sensitiveDataOrigin, userWithAuth, sign.
	pub = binary.BigEndian.AppendUint32(pub, 0x00040072)
	pub = appendTPM2B(pub, nil) // Empty authPolicy.
	// Symmetric NULL, ECDSA SHA256 scheme, P256 curve, NULL KDF.
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgNull)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgECDSA)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgSHA256)
	pub = binary.BigEndian.AppendUint16(pub, tpmECCP256)
	pub = binary.BigEndian.AppendUint16(pub, tpmAlgNull)
	pub = appendTPM2B(pub, nil)
	pub = appendTPM2B(pub, nil)
	body = appendTPM2B(body, pub)

	body = appendTPM2B(body, nil)
	body = binary.BigEndian.AppendUint32(body, 0)

	resp, err := tpmCommand(rw, tpmSTSessions, tpmCCCreate, body)
	if err != nil {
		return nil, nil, err
	}
	r := bytes.NewReader(resp)
	// Skip parameterSize(4).
	var paramSize uint32
	if err := binary.Read(r, binary.BigEndian, &paramSize); err != nil {
		return nil, nil, err
	}
	prvBlob, err = readTPM2B(r)
	if err != nil {
		return nil, nil, fmt.Errorf("read outPrivate: %w", err)
	}
	pubBlob, err = readTPM2B(r)
	if err != nil {
		return nil, nil, fmt.Errorf("read outPublic: %w", err)
	}
	return prvBlob, pubBlob, nil
}

func tpmLoad(rw io.ReadWriter, parentHandle uint32, prvBlob, pubBlob []byte) (uint32, error) {
	var body []byte
	body = binary.BigEndian.AppendUint32(body, parentHandle)
	body = appendEmptyPWAuth(body)
	body = appendTPM2B(body, prvBlob)
	body = appendTPM2B(body, pubBlob)

	resp, err := tpmCommand(rw, tpmSTSessions, tpmCCLoad, body)
	if err != nil {
		return 0, err
	}
	if len(resp) < 4 {
		return 0, errors.New("short Load response")
	}
	return binary.BigEndian.Uint32(resp[0:4]), nil
}

func tpmSignECDSA(rw io.ReadWriter, keyHandle uint32, digest []byte) (rBytes, sBytes []byte, err error) {
	var body []byte
	body = binary.BigEndian.AppendUint32(body, keyHandle)
	body = appendEmptyPWAuth(body)
	body = appendTPM2B(body, digest)
	// inScheme: TPMT_SIG_SCHEME (ECDSA + SHA256).
	body = binary.BigEndian.AppendUint16(body, tpmAlgECDSA)
	body = binary.BigEndian.AppendUint16(body, tpmAlgSHA256)
	// validation: TPMT_TK_HASHCHECK (tag 0x8024, hierarchy TPM_RH_NULL, empty digest).
	body = binary.BigEndian.AppendUint16(body, 0x8024)
	body = binary.BigEndian.AppendUint32(body, 0x40000007)
	body = appendTPM2B(body, nil)

	resp, err := tpmCommand(rw, tpmSTSessions, tpmCCSign, body)
	if err != nil {
		return nil, nil, err
	}
	r := bytes.NewReader(resp)
	var paramSize uint32
	if err := binary.Read(r, binary.BigEndian, &paramSize); err != nil {
		return nil, nil, err
	}
	var sigAlg, hashAlg uint16
	if err := binary.Read(r, binary.BigEndian, &sigAlg); err != nil {
		return nil, nil, err
	}
	if err := binary.Read(r, binary.BigEndian, &hashAlg); err != nil {
		return nil, nil, err
	}
	if sigAlg != tpmAlgECDSA {
		return nil, nil, fmt.Errorf("unexpected TPM signature alg 0x%x", sigAlg)
	}
	rBytes, err = readTPM2B(r)
	if err != nil {
		return nil, nil, err
	}
	sBytes, err = readTPM2B(r)
	if err != nil {
		return nil, nil, err
	}
	return rBytes, sBytes, nil
}

func tpmFlushContext(rw io.ReadWriter, handle uint32) error {
	var body [4]byte
	binary.BigEndian.PutUint32(body[:], handle)
	_, err := tpmCommand(rw, tpmSTNoSessions, tpmCCFlushContext, body[:])
	return err
}

func extractSPKIFromTPM2BPublic(pubBlob []byte) ([]byte, error) {
	r := bytes.NewReader(pubBlob)
	var keyType, nameAlg uint16
	var attrs uint32
	if err := binary.Read(r, binary.BigEndian, &keyType); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.BigEndian, &nameAlg); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.BigEndian, &attrs); err != nil {
		return nil, err
	}
	if keyType != tpmAlgECC {
		return nil, fmt.Errorf("unexpected TPM public key type 0x%x", keyType)
	}
	if _, err := readTPM2B(r); err != nil { // Empty authPolicy.
		return nil, err
	}
	// Skip TPMS_ECC_PARMS: symmetric, scheme, hash, curve, and KDF.
	var symAlg uint16
	if err := binary.Read(r, binary.BigEndian, &symAlg); err != nil {
		return nil, err
	}
	if symAlg != tpmAlgNull {
		return nil, fmt.Errorf("unexpected symmetric alg 0x%x", symAlg)
	}
	var schemeAlg, schemeHash, curveID, kdfAlg uint16
	for _, dst := range []*uint16{&schemeAlg, &schemeHash, &curveID, &kdfAlg} {
		if err := binary.Read(r, binary.BigEndian, dst); err != nil {
			return nil, err
		}
	}
	if curveID != tpmECCP256 {
		return nil, fmt.Errorf("unexpected ECC curve 0x%x", curveID)
	}
	xBytes, err := readTPM2B(r)
	if err != nil {
		return nil, fmt.Errorf("read ECC X: %w", err)
	}
	yBytes, err := readTPM2B(r)
	if err != nil {
		return nil, fmt.Errorf("read ECC Y: %w", err)
	}
	if len(xBytes) > 32 || len(yBytes) > 32 {
		return nil, fmt.Errorf("invalid P-256 coordinate length: x=%d y=%d", len(xBytes), len(yBytes))
	}
	var uncompressed [65]byte
	uncompressed[0] = 0x04
	copy(uncompressed[1+(32-len(xBytes)):33], xBytes)
	copy(uncompressed[33+(32-len(yBytes)):65], yBytes)
	pub, err := ecdh.P256().NewPublicKey(uncompressed[:])
	if err != nil {
		return nil, fmt.Errorf("invalid P-256 public key: %w", err)
	}
	return x509.MarshalPKIXPublicKey(pub)
}
