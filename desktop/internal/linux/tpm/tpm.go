//go:build linux

// Package tpm loads or creates a Linux device ECDSA P-256 signing key.
// It uses /dev/tpmrm0 when available and falls back to a root-owned 0600 software key on any TPM error.
package tpm

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"sync"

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
// If a software key already exists on disk, it keeps using that key to preserve existing pairing.
// Otherwise it tries /dev/tpmrm0 and falls back to a root-owned 0600 software key on any TPM error.
func LoadOrCreateSigner(stateDir, deviceID string) (crypto.Signer, error) {
	softPath := filepath.Join(stateDir, "keys", deviceID+".p256.key")
	if _, err := os.Stat(softPath); err == nil {
		signer, loadErr := crypto.LoadOrCreateSoftwareSigner(softPath)
		if loadErr != nil {
			return nil, fmt.Errorf("load signer for %s: %w", deviceID, loadErr)
		}
		return signer, nil
	}

	if Available() {
		tpmPath := filepath.Join(stateDir, "keys", deviceID+".tpm2.json")
		if hw, err := loadOrCreateTPMSigner(tpmPath); err == nil {
			return hw, nil
		} else {
			log.Printf("PhoneMon Linux TPM unavailable for %s (%v); falling back to software key", deviceID, err)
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
		_ = f.Close()
	}()

	primaryHandle, err := tpmCreatePrimary(f)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tpmFlushContext(f, primaryHandle)
	}()

	keyHandle, err := tpmLoad(f, primaryHandle, s.prvBlob, s.pubBlob)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tpmFlushContext(f, keyHandle)
	}()

	digest := sha256.Sum256(payload)
	rBytes, sBytes, err := tpmSignECDSA(f, keyHandle, digest[:])
	if err != nil {
		return nil, err
	}
	return crypto.EncodeECDSASignatureASN1(rBytes, sBytes)
}

func loadOrCreateTPMSigner(path string) (*linuxTPMSigner, error) {
	if raw, err := os.ReadFile(path); err == nil {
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
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	f, err := os.OpenFile(tpmDevicePath, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", tpmDevicePath, err)
	}
	defer func() {
		_ = f.Close()
	}()

	primaryHandle, err := tpmCreatePrimary(f)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tpmFlushContext(f, primaryHandle)
	}()

	prvBlob, pubBlob, err := tpmCreateECDSAKey(f, primaryHandle)
	if err != nil {
		return nil, err
	}
	spkiDER, err := extractSPKIFromTPM2BPublic(pubBlob)
	if err != nil {
		return nil, err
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
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return nil, err
	}
	return &linuxTPMSigner{pubBlob: pubBlob, prvBlob: prvBlob, spkiDER: spkiDER}, nil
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
	if int(respSize) > n {
		return nil, fmt.Errorf("truncated TPM response: got %d want %d", n, respSize)
	}
	return resp[10:respSize], nil
}

func appendEmptyPWAuth(buf *bytes.Buffer) {
	// Authorization area: 9 bytes = handle(4) + nonce(2=0) + attrs(1=0) + hmac(2=0).
	_ = binary.Write(buf, binary.BigEndian, uint32(9))
	_ = binary.Write(buf, binary.BigEndian, tpmRSPW)
	_ = binary.Write(buf, binary.BigEndian, uint16(0))
	buf.WriteByte(0)
	_ = binary.Write(buf, binary.BigEndian, uint16(0))
}

func appendTPM2B(buf *bytes.Buffer, data []byte) {
	_ = binary.Write(buf, binary.BigEndian, uint16(len(data)))
	buf.Write(data)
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
	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, tpmRHOwner)
	appendEmptyPWAuth(&body)

	// inSensitive: userAuth(0) + data(0)
	appendTPM2B(&body, []byte{0, 0, 0, 0})

	// inPublic: ECC P-256 restricted storage primary key
	var pub bytes.Buffer
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgECC)
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgSHA256)
	// fixedTPM|fixedParent|sensitiveDataOrigin|userWithAuth|restricted|decrypt
	_ = binary.Write(&pub, binary.BigEndian, uint32(0x00030072))
	appendTPM2B(&pub, nil) // authPolicy
	// TPMS_ECC_PARMS: symmetric(AES-128-CFB) + scheme(NULL) + curve(P256) + kdf(NULL)
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgAES)
	_ = binary.Write(&pub, binary.BigEndian, uint16(128))
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgCFB)
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgNull)
	_ = binary.Write(&pub, binary.BigEndian, tpmECCP256)
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgNull)
	// unique: x(0) + y(0)
	appendTPM2B(&pub, nil)
	appendTPM2B(&pub, nil)
	appendTPM2B(&body, pub.Bytes())

	// outsideInfo(0) + creationPCR(count=0)
	appendTPM2B(&body, nil)
	_ = binary.Write(&body, binary.BigEndian, uint32(0))

	resp, err := tpmCommand(rw, tpmSTSessions, tpmCCCreatePrimary, body.Bytes())
	if err != nil {
		return 0, err
	}
	if len(resp) < 4 {
		return 0, errors.New("short CreatePrimary response")
	}
	return binary.BigEndian.Uint32(resp[0:4]), nil
}

func tpmCreateECDSAKey(rw io.ReadWriter, parentHandle uint32) (prvBlob, pubBlob []byte, err error) {
	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, parentHandle)
	appendEmptyPWAuth(&body)

	// inSensitive: userAuth(0) + data(0)
	appendTPM2B(&body, []byte{0, 0, 0, 0})

	// inPublic: unrestricted ECDSA P-256 SHA-256 signing key
	var pub bytes.Buffer
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgECC)
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgSHA256)
	// fixedTPM|fixedParent|sensitiveDataOrigin|userWithAuth|sign
	_ = binary.Write(&pub, binary.BigEndian, uint32(0x00040072))
	appendTPM2B(&pub, nil) // authPolicy
	// symmetric(NULL) + scheme(ECDSA, SHA256) + curve(P256) + kdf(NULL)
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgNull)
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgECDSA)
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgSHA256)
	_ = binary.Write(&pub, binary.BigEndian, tpmECCP256)
	_ = binary.Write(&pub, binary.BigEndian, tpmAlgNull)
	appendTPM2B(&pub, nil)
	appendTPM2B(&pub, nil)
	appendTPM2B(&body, pub.Bytes())

	appendTPM2B(&body, nil)
	_ = binary.Write(&body, binary.BigEndian, uint32(0))

	resp, err := tpmCommand(rw, tpmSTSessions, tpmCCCreate, body.Bytes())
	if err != nil {
		return nil, nil, err
	}
	r := bytes.NewReader(resp)
	// Skip parameterSize(4)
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
	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, parentHandle)
	appendEmptyPWAuth(&body)
	appendTPM2B(&body, prvBlob)
	appendTPM2B(&body, pubBlob)

	resp, err := tpmCommand(rw, tpmSTSessions, tpmCCLoad, body.Bytes())
	if err != nil {
		return 0, err
	}
	if len(resp) < 4 {
		return 0, errors.New("short Load response")
	}
	return binary.BigEndian.Uint32(resp[0:4]), nil
}

func tpmSignECDSA(rw io.ReadWriter, keyHandle uint32, digest []byte) (rBytes, sBytes []byte, err error) {
	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, keyHandle)
	appendEmptyPWAuth(&body)
	appendTPM2B(&body, digest)
	// inScheme: TPMT_SIG_SCHEME (ECDSA + SHA256)
	_ = binary.Write(&body, binary.BigEndian, tpmAlgECDSA)
	_ = binary.Write(&body, binary.BigEndian, tpmAlgSHA256)
	// validation: TPMT_TK_HASHCHECK (tag=0x8024, hierarchy=TPM_RH_NULL 0x40000007, digest=0)
	_ = binary.Write(&body, binary.BigEndian, uint16(0x8024))
	_ = binary.Write(&body, binary.BigEndian, uint32(0x40000007))
	appendTPM2B(&body, nil)

	resp, err := tpmCommand(rw, tpmSTSessions, tpmCCSign, body.Bytes())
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
	if _, err := readTPM2B(r); err != nil { // authPolicy
		return nil, err
	}
	// Skip TPMS_ECC_PARMS: symmetric(2=NULL) + scheme(2=ECDSA) + hash(2=SHA256) + curve(2) + kdf(2=NULL)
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
	pub := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(xBytes),
		Y:     new(big.Int).SetBytes(yBytes),
	}
	return x509.MarshalPKIXPublicKey(pub)
}
