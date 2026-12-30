package httpapi_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"phone_mon/server/internal/deviceauth"
	"phone_mon/server/internal/httpapi"
	"phone_mon/server/internal/model"
	"phone_mon/server/internal/storage"
)

func TestCryptographicPairingAndAntiTamperEnforcement(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "pair.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	nowMs := int64(1700000000000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	startPairing := func(deviceID string) string {
		raw, err := json.Marshal(map[string]string{"device_id": deviceID})
		if err != nil {
			t.Fatalf("marshal start pairing: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("start pairing failed: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			PairingToken string `json:"pairing_token"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode pairing token: %v", err)
		}
		return out.PairingToken
	}

	genKey := func() (*ecdsa.PrivateKey, []byte) {
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate ECDSA P-256 key: %v", err)
		}
		spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
		if err != nil {
			t.Fatalf("marshal SPKI: %v", err)
		}
		return priv, spki
	}

	sign := func(priv *ecdsa.PrivateKey, payload []byte) string {
		digest := sha256.Sum256(payload)
		sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		return base64.StdEncoding.EncodeToString(sig)
	}

	pairWith := func(token, deviceID, certCN string, priv *ecdsa.PrivateKey, spki []byte) *httptest.ResponseRecorder {
		tokHash := deviceauth.HashToken(token)
		spkiHash := deviceauth.SHA256Hex(spki)
		canonical := deviceauth.CanonicalPairPayload(deviceID, tokHash, nowMs, spkiHash)
		body, err := json.Marshal(model.PairRequest{
			PairingToken:     token,
			DeviceID:         deviceID,
			DeviceLabel:      "Kid Pixel",
			PublicKeySPKIB64: base64.StdEncoding.EncodeToString(spki),
			HardwareBacked:   true,
			TimestampMs:      nowMs,
			SignatureB64:     sign(priv, canonical),
		})
		if err != nil {
			t.Fatalf("marshal pair request: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", certCN)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	sendSignedReport := func(batch model.ReportBatch, certCN string, priv *ecdsa.PrivateKey, tsMs int64, seq uint64, tamperBody bool) *httptest.ResponseRecorder {
		raw, err := json.Marshal(batch)
		if err != nil {
			t.Fatalf("marshal batch: %v", err)
		}
		canonical := deviceauth.CanonicalRequestPayload("POST", "/ingest/v1/report", batch.DeviceID, tsMs, seq, deviceauth.SHA256Hex(raw))
		sigB64 := sign(priv, canonical)
		wireBody := raw
		if tamperBody {
			wireBody = append(append([]byte{}, raw...), ' ')
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(wireBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", certCN)
		req.Header.Set("X-PhoneMon-Device-Id", batch.DeviceID)
		req.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(tsMs, 10))
		req.Header.Set("X-PhoneMon-Seq", strconv.FormatUint(seq, 10))
		req.Header.Set("X-PhoneMon-Signature", sigB64)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	realPriv, realSPKI := genKey()
	fakePriv, fakeSPKI := genKey()

	// 1. Unsigned report must fail with 401 when RequireDeviceSig is true.
	unsignedRaw, err := json.Marshal(model.ReportBatch{BatchID: "u1", DeviceID: "kid-pixel", SentAtMs: nowMs})
	if err != nil {
		t.Fatalf("marshal unsigned: %v", err)
	}
	uReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(unsignedRaw))
	uReq.Header.Set("X-Client-Cert-CN", "kid-pixel-cn")
	uRec := httptest.NewRecorder()
	h.ServeHTTP(uRec, uReq)
	if uRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unsigned report, got %d", uRec.Code)
	}

	// 2. Pair legitimate hardware key with one-time token.
	token1 := startPairing("kid-pixel")
	if rec := pairWith(token1, "kid-pixel", "kid-pixel-cn", realPriv, realSPKI); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on pairing, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Reusing the consumed token fails with 401.
	if rec := pairWith(token1, "other-dev", "other-cn", fakePriv, fakeSPKI); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 reusing token, got %d", rec.Code)
	}

	// 4. Attempting to re-pair an already paired device fails with 409 even with a new token.
	token2 := startPairing("kid-pixel")
	if rec := pairWith(token2, "kid-pixel", "kid-pixel-cn", fakePriv, fakeSPKI); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 re-pairing already paired device, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Valid signed report (seq=1) succeeds.
	b1 := model.ReportBatch{BatchID: "b1", DeviceID: "kid-pixel", SentAtMs: nowMs}
	if rec := sendSignedReport(b1, "kid-pixel-cn", realPriv, nowMs, 1, false); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid signed report, got %d: %s", rec.Code, rec.Body.String())
	}

	// 6. Replaying seq=1 fails with 409 Conflict.
	b2 := model.ReportBatch{BatchID: "b2", DeviceID: "kid-pixel", SentAtMs: nowMs}
	if rec := sendSignedReport(b2, "kid-pixel-cn", realPriv, nowMs, 1, false); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), "request sequence number repeats or decreases") {
		t.Fatalf("expected 409 sequence replay error, got %d: %s", rec.Code, rec.Body.String())
	}

	// 7. Fake alternate app with different ECDSA key fails with 401.
	if rec := sendSignedReport(b2, "kid-pixel-cn", fakePriv, nowMs, 2, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for alternate-app forged signature, got %d: %s", rec.Code, rec.Body.String())
	}

	// 8. 1-byte body tampering after signing fails with 401.
	if rec := sendSignedReport(b2, "kid-pixel-cn", realPriv, nowMs, 2, true); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for tampered body, got %d: %s", rec.Code, rec.Body.String())
	}

	// 9. Exact 5-minute clock skew boundary: 5m+1ms fails with 401, and 5m succeeds with 200.
	if rec := sendSignedReport(b2, "kid-pixel-cn", realPriv, nowMs-deviceauth.MaxClockSkewMs-1, 2, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for 5m+1ms timestamp skew, got %d: %s", rec.Code, rec.Body.String())
	}
	bBoundary := model.ReportBatch{BatchID: "b2-boundary", DeviceID: "kid-pixel", SentAtMs: nowMs - deviceauth.MaxClockSkewMs}
	if rec := sendSignedReport(bBoundary, "kid-pixel-cn", realPriv, nowMs-deviceauth.MaxClockSkewMs, 2, false); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for exact 5m timestamp skew, got %d: %s", rec.Code, rec.Body.String())
	}

	// 10. Signed ping returns paired_verified=true.
	pingCanonical := deviceauth.CanonicalRequestPayload("GET", "/ingest/v1/ping", "kid-pixel", nowMs, 3, deviceauth.SHA256Hex(nil))
	pingReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=kid-pixel", nil)
	pingReq.Header.Set("X-Client-Cert-CN", "kid-pixel-cn")
	pingReq.Header.Set("X-PhoneMon-Device-Id", "kid-pixel")
	pingReq.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
	pingReq.Header.Set("X-PhoneMon-Seq", "3")
	pingReq.Header.Set("X-PhoneMon-Signature", sign(realPriv, pingCanonical))
	pingRec := httptest.NewRecorder()
	h.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK || !bytes.Contains(pingRec.Body.Bytes(), []byte(`"paired_verified":true`)) {
		t.Fatalf("expected 200 paired_verified=true on signed ping, got %d: %s", pingRec.Code, pingRec.Body.String())
	}

	// 11. Tamper events API exposes the recorded forgery and replay alerts.
	tamperReq := httptest.NewRequest(http.MethodGet, "/api/v1/tamper", nil)
	tamperRec := httptest.NewRecorder()
	h.ServeHTTP(tamperRec, tamperReq)
	if tamperRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/v1/tamper, got %d", tamperRec.Code)
	}
	var tamperResp struct {
		Events []model.TamperEvent `json:"events"`
	}
	if err := json.Unmarshal(tamperRec.Body.Bytes(), &tamperResp); err != nil {
		t.Fatalf("decode tamper events: %v", err)
	}
	if len(tamperResp.Events) < 4 {
		t.Fatalf("expected at least 4 recorded tamper events, got %d", len(tamperResp.Events))
	}

	// 12. Parent unpairs device and re-pairing with token2 now succeeds.
	unpairReq := httptest.NewRequest(http.MethodDelete, "/api/v1/devices/pairing?device_id=kid-pixel", nil)
	unpairRec := httptest.NewRecorder()
	h.ServeHTTP(unpairRec, unpairReq)
	if unpairRec.Code != http.StatusOK {
		t.Fatalf("expected 200 unpairing device, got %d: %s", unpairRec.Code, unpairRec.Body.String())
	}
	if rec := pairWith(token2, "kid-pixel", "kid-pixel-cn", fakePriv, fakeSPKI); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 re-pairing after explicit unpair, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMixedModeSignatureEnforcement(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	postUnsigned := func(batchID, deviceID, certCN string) *httptest.ResponseRecorder {
		raw, err := json.Marshal(model.ReportBatch{
			BatchID:  batchID,
			DeviceID: deviceID,
			SentAtMs: nowMs,
		})
		if err != nil {
			t.Fatalf("marshal batch: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", certCN)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// The server accepts unsigned reports from an unpaired device when RequireDeviceSig is false.
	if rec := postUnsigned("u-1", "unpaired-dev", "unpaired-cn"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for unpaired device in mixed mode, got %d: %s", rec.Code, rec.Body.String())
	}

	// Pair a second device.
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", strings.NewReader(`{"device_id":"paired-dev"}`))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start pairing failed: %d %s", startRec.Code, startRec.Body.String())
	}
	var tokenOut struct {
		PairingToken string `json:"pairing_token"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &tokenOut); err != nil {
		t.Fatalf("decode pairing token: %v", err)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("marshal spki: %v", err)
	}
	canonical := deviceauth.CanonicalPairPayload("paired-dev", deviceauth.HashToken(tokenOut.PairingToken), nowMs, deviceauth.SHA256Hex(spki))
	digest := sha256.Sum256(canonical)
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign pair payload: %v", err)
	}
	pairBody, err := json.Marshal(model.PairRequest{
		PairingToken:     tokenOut.PairingToken,
		DeviceID:         "paired-dev",
		PublicKeySPKIB64: base64.StdEncoding.EncodeToString(spki),
		TimestampMs:      nowMs,
		SignatureB64:     base64.StdEncoding.EncodeToString(sig),
	})
	if err != nil {
		t.Fatalf("marshal pair request: %v", err)
	}
	pairReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
	pairReq.Header.Set("Content-Type", "application/json")
	pairReq.Header.Set("X-Client-Cert-CN", "paired-cn")
	pairRec := httptest.NewRecorder()
	h.ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusOK {
		t.Fatalf("pair device failed: %d %s", pairRec.Code, pairRec.Body.String())
	}

	// The server rejects unsigned reports from a paired device with 401 even when RequireDeviceSig is false.
	if rec := postUnsigned("p-1", "paired-dev", "paired-cn"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unsigned report from paired device, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMixedModeFailsClosedOnDeviceKeyLookupError(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	// Close the store so GetDeviceKey returns a non-ErrNotFound database error.
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	raw, err := json.Marshal(model.ReportBatch{
		BatchID:  "err-1",
		DeviceID: "any-dev",
		SentAtMs: nowMs,
	})
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-Cert-CN", "any-cn")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on device key lookup failure, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestClockSkewRejectsExtremeTimestamps(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	extremeTimestamps := []int64{
		math.MinInt64,
		nowMs + math.MinInt64,
		-1,
		0,
		math.MaxInt64,
	}

	for _, ts := range extremeTimestamps {
		// Pairing endpoint rejects extreme timestamp with 401.
		pairBody, err := json.Marshal(model.PairRequest{
			PairingToken:     "tok-test",
			DeviceID:         "skew-dev",
			PublicKeySPKIB64: "AAAA",
			TimestampMs:      ts,
			SignatureB64:     "AAAA",
		})
		if err != nil {
			t.Fatalf("marshal pair request: %v", err)
		}
		pReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
		pReq.Header.Set("Content-Type", "application/json")
		pReq.Header.Set("X-Client-Cert-CN", "skew-cn")
		pRec := httptest.NewRecorder()
		h.ServeHTTP(pRec, pReq)
		if pRec.Code != http.StatusUnauthorized {
			t.Fatalf("pair ts=%d: expected 401, got %d: %s", ts, pRec.Code, pRec.Body.String())
		}

		// Signed report endpoint rejects extreme timestamp with 401.
		repBody, err := json.Marshal(model.ReportBatch{
			BatchID:  "b-skew",
			DeviceID: "skew-dev",
			SentAtMs: nowMs,
		})
		if err != nil {
			t.Fatalf("marshal report batch: %v", err)
		}
		rReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(repBody))
		rReq.Header.Set("Content-Type", "application/json")
		rReq.Header.Set("X-Client-Cert-CN", "skew-cn")
		rReq.Header.Set("X-PhoneMon-Device-Id", "skew-dev")
		rReq.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(ts, 10))
		rReq.Header.Set("X-PhoneMon-Seq", "1")
		rReq.Header.Set("X-PhoneMon-Signature", "AAAA")
		rRec := httptest.NewRecorder()
		h.ServeHTTP(rRec, rReq)
		if rRec.Code != http.StatusUnauthorized {
			t.Fatalf("report ts=%d: expected 401, got %d: %s", ts, rRec.Code, rRec.Body.String())
		}
	}
}

func TestUnlockQrGenerationAndIntegrityAlerts(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	// 1. Start and complete pairing. Verify that the response includes unlock_public_key_spki_b64.
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", bytes.NewReader([]byte(`{"device_id":"kid-lock"}`)))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("pairing start failed: %d %s", startRec.Code, startRec.Body.String())
	}
	var startResp struct {
		PairingToken string `json:"pairing_token"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("unmarshal start resp: %v", err)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate device key: %v", err)
	}
	spkiDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("marshal device spki: %v", err)
	}
	tokenHash := deviceauth.HashToken(startResp.PairingToken)
	spkiHash := deviceauth.SHA256Hex(spkiDER)
	pairSig, err := deviceauth.SignPayload(priv, deviceauth.CanonicalPairPayload("kid-lock", tokenHash, nowMs, spkiHash))
	if err != nil {
		t.Fatalf("sign pair payload: %v", err)
	}
	pairBody, err := json.Marshal(model.PairRequest{
		PairingToken:     startResp.PairingToken,
		DeviceID:         "kid-lock",
		DeviceLabel:      "Kid Pixel",
		PublicKeySPKIB64: base64.StdEncoding.EncodeToString(spkiDER),
		HardwareBacked:   true,
		TimestampMs:      nowMs,
		SignatureB64:     base64.StdEncoding.EncodeToString(pairSig),
	})
	if err != nil {
		t.Fatalf("marshal pair: %v", err)
	}
	pairReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
	pairReq.Header.Set("Content-Type", "application/json")
	pairReq.Header.Set("X-Client-Cert-CN", "kid-cn")
	pairRec := httptest.NewRecorder()
	h.ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusOK {
		t.Fatalf("pair failed: %d %s", pairRec.Code, pairRec.Body.String())
	}
	var pairResp struct {
		UnlockPublicKeySPKIB64 string `json:"unlock_public_key_spki_b64"`
	}
	if err := json.Unmarshal(pairRec.Body.Bytes(), &pairResp); err != nil {
		t.Fatalf("unmarshal pair resp: %v", err)
	}
	if pairResp.UnlockPublicKeySPKIB64 == "" {
		t.Fatalf("expected unlock_public_key_spki_b64 in pair response")
	}

	// 2. Generate a 3-minute unlock QR code and verify its signature against the paired unlock public key.
	unlockReq := httptest.NewRequest(http.MethodPost, "/api/v1/unlock/start", bytes.NewReader([]byte(`{"device_id":"kid-lock"}`)))
	unlockReq.Header.Set("Content-Type", "application/json")
	unlockRec := httptest.NewRecorder()
	h.ServeHTTP(unlockRec, unlockReq)
	if unlockRec.Code != http.StatusOK {
		t.Fatalf("unlock start failed: %d %s", unlockRec.Code, unlockRec.Body.String())
	}
	var unlockResp struct {
		DeviceID      string `json:"device_id"`
		IssuedAtMs    int64  `json:"issued_at_ms"`
		ExpiresAtMs   int64  `json:"expires_at_ms"`
		WindowMs      int64  `json:"window_ms"`
		Nonce         string `json:"nonce"`
		SignatureB64u string `json:"signature_b64u"`
		QRURI         string `json:"qr_uri"`
	}
	if err := json.Unmarshal(unlockRec.Body.Bytes(), &unlockResp); err != nil {
		t.Fatalf("unmarshal unlock resp: %v", err)
	}
	if unlockResp.WindowMs != deviceauth.UnlockWindowMs || unlockResp.ExpiresAtMs-unlockResp.IssuedAtMs != 3*60*1000 {
		t.Fatalf("expected 3-minute unlock window, got window=%d delta=%d", unlockResp.WindowMs, unlockResp.ExpiresAtMs-unlockResp.IssuedAtMs)
	}
	unlockPubDER, err := base64.StdEncoding.DecodeString(pairResp.UnlockPublicKeySPKIB64)
	if err != nil {
		t.Fatalf("decode unlock pubkey: %v", err)
	}
	unlockPub, err := deviceauth.ParseECDSAP256PublicKey(unlockPubDER)
	if err != nil {
		t.Fatalf("parse unlock pubkey: %v", err)
	}
	sigDER, err := base64.RawURLEncoding.DecodeString(unlockResp.SignatureB64u)
	if err != nil {
		t.Fatalf("decode unlock sig: %v", err)
	}
	canonicalUnlock := deviceauth.CanonicalUnlockPayload(unlockResp.DeviceID, unlockResp.IssuedAtMs, unlockResp.Nonce)
	if !deviceauth.VerifySignature(unlockPub, canonicalUnlock, sigDER) {
		t.Fatalf("unlock QR signature failed verification")
	}

	// 3. Submit a signed report with integrity_alerts and verify it appears in /api/v1/tamper.
	reportBody, err := json.Marshal(model.ReportBatch{
		BatchID:         "b-integrity-1",
		DeviceID:        "kid-lock",
		DeviceLabel:     "Kid Pixel",
		SentAtMs:        nowMs,
		IntegrityAlerts: []string{"Local database rows do not match the hardware-signed digest."},
	})
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	bodyHash := deviceauth.SHA256Hex(reportBody)
	reqSig, err := deviceauth.SignPayload(priv, deviceauth.CanonicalRequestPayload(http.MethodPost, "/ingest/v1/report", "kid-lock", nowMs, 1, bodyHash))
	if err != nil {
		t.Fatalf("sign report payload: %v", err)
	}
	repReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(reportBody))
	repReq.Header.Set("Content-Type", "application/json")
	repReq.Header.Set("X-Client-Cert-CN", "kid-cn")
	repReq.Header.Set("X-PhoneMon-Device-Id", "kid-lock")
	repReq.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
	repReq.Header.Set("X-PhoneMon-Seq", "1")
	repReq.Header.Set("X-PhoneMon-Signature", base64.StdEncoding.EncodeToString(reqSig))
	repRec := httptest.NewRecorder()
	h.ServeHTTP(repRec, repReq)
	if repRec.Code != http.StatusOK {
		t.Fatalf("signed report failed: %d %s", repRec.Code, repRec.Body.String())
	}

	tamperRec := httptest.NewRecorder()
	h.ServeHTTP(tamperRec, httptest.NewRequest(http.MethodGet, "/api/v1/tamper", nil))
	if tamperRec.Code != http.StatusOK {
		t.Fatalf("list tamper failed: %d", tamperRec.Code)
	}
	if !bytes.Contains(tamperRec.Body.Bytes(), []byte("db_integrity_tampered")) {
		t.Fatalf("expected db_integrity_tampered event in tamper log, got: %s", tamperRec.Body.String())
	}

	// 4. Retrying the same batch_id with a newer sequence returns duplicate and does not duplicate db_integrity_tampered.
	reqSig2, err := deviceauth.SignPayload(priv, deviceauth.CanonicalRequestPayload(http.MethodPost, "/ingest/v1/report", "kid-lock", nowMs, 2, bodyHash))
	if err != nil {
		t.Fatalf("sign duplicate report payload: %v", err)
	}
	dupReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(reportBody))
	dupReq.Header.Set("Content-Type", "application/json")
	dupReq.Header.Set("X-Client-Cert-CN", "kid-cn")
	dupReq.Header.Set("X-PhoneMon-Device-Id", "kid-lock")
	dupReq.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
	dupReq.Header.Set("X-PhoneMon-Seq", "2")
	dupReq.Header.Set("X-PhoneMon-Signature", base64.StdEncoding.EncodeToString(reqSig2))
	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusOK || !bytes.Contains(dupRec.Body.Bytes(), []byte(`"status":"duplicate"`)) {
		t.Fatalf("expected 200 duplicate on retry, got %d: %s", dupRec.Code, dupRec.Body.String())
	}
	events, err := store.ListTamperEvents(context.Background(), 50)
	if err != nil {
		t.Fatalf("list tamper events: %v", err)
	}
	integrityCount := 0
	for _, ev := range events {
		if ev.EventType == "db_integrity_tampered" {
			integrityCount++
		}
	}
	if integrityCount != 1 {
		t.Fatalf("expected 1 db_integrity_tampered event after duplicate retry, got %d", integrityCount)
	}
}

func TestSignedPingReplayMismatchAndHeaderValidation(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	// Pair kid-ping with a hardware key.
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", strings.NewReader(`{"device_id":"kid-ping"}`))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start pairing failed: %d %s", startRec.Code, startRec.Body.String())
	}
	var tokResp struct {
		PairingToken string `json:"pairing_token"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &tokResp); err != nil {
		t.Fatalf("unmarshal pairing token: %v", err)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("marshal spki: %v", err)
	}
	pairCanonical := deviceauth.CanonicalPairPayload("kid-ping", deviceauth.HashToken(tokResp.PairingToken), nowMs, deviceauth.SHA256Hex(spki))
	pairSig, err := deviceauth.SignPayload(priv, pairCanonical)
	if err != nil {
		t.Fatalf("sign pair payload: %v", err)
	}
	pairBody, err := json.Marshal(model.PairRequest{
		PairingToken:     tokResp.PairingToken,
		DeviceID:         "kid-ping",
		PublicKeySPKIB64: base64.StdEncoding.EncodeToString(spki),
		HardwareBacked:   true,
		TimestampMs:      nowMs,
		SignatureB64:     base64.StdEncoding.EncodeToString(pairSig),
	})
	if err != nil {
		t.Fatalf("marshal pair request: %v", err)
	}
	pairReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
	pairReq.Header.Set("Content-Type", "application/json")
	pairReq.Header.Set("X-Client-Cert-CN", "kid-ping-cn")
	pairRec := httptest.NewRecorder()
	h.ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusOK {
		t.Fatalf("pair failed: %d %s", pairRec.Code, pairRec.Body.String())
	}

	makeSignedPing := func(queryDev, hdrDev, certCN string, seq uint64) *http.Request {
		canonical := deviceauth.CanonicalRequestPayload(http.MethodGet, "/ingest/v1/ping", hdrDev, nowMs, seq, deviceauth.SHA256Hex(nil))
		sig, err := deviceauth.SignPayload(priv, canonical)
		if err != nil {
			t.Fatalf("sign ping: %v", err)
		}
		target := "/ingest/v1/ping"
		if queryDev != "" {
			target += "?device_id=" + queryDev
		}
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("X-Client-Cert-CN", certCN)
		req.Header.Set("X-PhoneMon-Device-Id", hdrDev)
		req.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-PhoneMon-Seq", strconv.FormatUint(seq, 10))
		req.Header.Set("X-PhoneMon-Signature", base64.StdEncoding.EncodeToString(sig))
		return req
	}

	// 1. Signed ping with seq=1 succeeds.
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, makeSignedPing("kid-ping", "kid-ping", "kid-ping-cn", 1))
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 on initial signed ping, got %d: %s", rec1.Code, rec1.Body.String())
	}

	// 2. Replaying seq=1 fails with 409 Conflict and records ping_seq_replay.
	recReplay := httptest.NewRecorder()
	h.ServeHTTP(recReplay, makeSignedPing("kid-ping", "kid-ping", "kid-ping-cn", 1))
	if recReplay.Code != http.StatusConflict {
		t.Fatalf("expected 409 on replayed signed ping, got %d: %s", recReplay.Code, recReplay.Body.String())
	}

	// 3. Cross-device query/header mismatch fails with 401 Unauthorized and records ping_device_mismatch.
	recMismatch := httptest.NewRecorder()
	h.ServeHTTP(recMismatch, makeSignedPing("other-device", "kid-ping", "kid-ping-cn", 2))
	if recMismatch.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on signed ping device mismatch, got %d: %s", recMismatch.Code, recMismatch.Body.String())
	}

	// 4. Signed ping with wrong client cert CN fails with 403 Forbidden and records ping_cert_mismatch.
	recCertMismatch := httptest.NewRecorder()
	h.ServeHTTP(recCertMismatch, makeSignedPing("kid-ping", "kid-ping", "attacker-cn", 2))
	if recCertMismatch.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on signed ping cert mismatch, got %d: %s", recCertMismatch.Code, recCertMismatch.Body.String())
	}

	// 5. Empty X-PhoneMon-Signature header on ping fails with 401 instead of falling back to unsigned.
	emptySigReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=kid-ping", nil)
	emptySigReq.Header.Set("X-Client-Cert-CN", "kid-ping-cn")
	emptySigReq.Header.Set("X-PhoneMon-Signature", "   ")
	emptySigRec := httptest.NewRecorder()
	h.ServeHTTP(emptySigRec, emptySigReq)
	if emptySigRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for empty X-PhoneMon-Signature header, got %d: %s", emptySigRec.Code, emptySigRec.Body.String())
	}

	// 6. Duplicate X-PhoneMon-Signature header fails with 400 Bad Request on both ping and report.
	dupPingReq := makeSignedPing("kid-ping", "kid-ping", "kid-ping-cn", 3)
	dupPingReq.Header.Add("X-PhoneMon-Signature", "extra-sig")
	dupPingRec := httptest.NewRecorder()
	h.ServeHTTP(dupPingRec, dupPingReq)
	if dupPingRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate X-PhoneMon-Signature on ping, got %d: %s", dupPingRec.Code, dupPingRec.Body.String())
	}

	repBody, err := json.Marshal(model.ReportBatch{BatchID: "b-dup-hdr", DeviceID: "kid-ping", SentAtMs: nowMs})
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	dupRepReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(repBody))
	dupRepReq.Header.Set("Content-Type", "application/json")
	dupRepReq.Header.Set("X-Client-Cert-CN", "kid-ping-cn")
	dupRepReq.Header.Add("X-PhoneMon-Signature", "sig-a")
	dupRepReq.Header.Add("X-PhoneMon-Signature", "sig-b")
	dupRepRec := httptest.NewRecorder()
	h.ServeHTTP(dupRepRec, dupRepReq)
	if dupRepRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate X-PhoneMon-Signature on report, got %d: %s", dupRepRec.Code, dupRepRec.Body.String())
	}

	// Verify tamper events include ping_seq_replay, ping_device_mismatch, and ping_cert_mismatch.
	events, err := store.ListTamperEvents(context.Background(), 50)
	if err != nil {
		t.Fatalf("list tamper events: %v", err)
	}
	seen := map[string]bool{}
	for _, ev := range events {
		seen[ev.EventType] = true
	}
	for _, want := range []string{"ping_seq_replay", "ping_device_mismatch", "ping_cert_mismatch"} {
		if !seen[want] {
			t.Fatalf("expected tamper event %q, got %+v", want, events)
		}
	}
}

func TestRepairReturnsLastReportedPointMs(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)

	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	pairWithNewKey := func() (*ecdsa.PrivateKey, int64) {
		t.Helper()
		startReq := httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", bytes.NewReader([]byte(`{"device_id":"kid-repair"}`)))
		startReq.Header.Set("Content-Type", "application/json")
		startRec := httptest.NewRecorder()
		h.ServeHTTP(startRec, startReq)
		if startRec.Code != http.StatusOK {
			t.Fatalf("start pairing: %d %s", startRec.Code, startRec.Body.String())
		}
		var startResp struct {
			PairingToken string `json:"pairing_token"`
		}
		if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
			t.Fatalf("decode start resp: %v", err)
		}

		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate key: %v", err)
		}
		spkiDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
		if err != nil {
			t.Fatalf("marshal spki: %v", err)
		}
		tokenHash := deviceauth.HashToken(startResp.PairingToken)
		spkiHash := deviceauth.SHA256Hex(spkiDER)
		sig, err := deviceauth.SignPayload(priv, deviceauth.CanonicalPairPayload("kid-repair", tokenHash, nowMs, spkiHash))
		if err != nil {
			t.Fatalf("sign pair: %v", err)
		}
		pairBody, err := json.Marshal(model.PairRequest{
			PairingToken:     startResp.PairingToken,
			DeviceID:         "kid-repair",
			DeviceLabel:      "Kid Phone",
			PublicKeySPKIB64: base64.StdEncoding.EncodeToString(spkiDER),
			HardwareBacked:   true,
			TimestampMs:      nowMs,
			SignatureB64:     base64.StdEncoding.EncodeToString(sig),
		})
		if err != nil {
			t.Fatalf("marshal pair: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", "kid-cn")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("pair: %d %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			LastReportedPointMs int64 `json:"last_reported_point_ms"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode pair resp: %v", err)
		}
		return priv, resp.LastReportedPointMs
	}

	// 1. Initial pairing returns last_reported_point_ms = 0.
	priv1, firstPoint := pairWithNewKey()
	if firstPoint != 0 {
		t.Fatalf("initial last_reported_point_ms = %d, want 0", firstPoint)
	}

	// 2. Upload a signed report advancing last_reported_point_ms.
	reportEndMs := nowMs - 60*1000
	repBody, err := json.Marshal(model.ReportBatch{
		BatchID:  "b-repair-1",
		DeviceID: "kid-repair",
		SentAtMs: nowMs,
		AppSessions: []model.AppSession{
			{
				ID:          "a-repair-1",
				PackageName: "com.whatsapp",
				AppLabel:    "WhatsApp",
				StartMs:     nowMs - 5*60*1000,
				EndMs:       reportEndMs,
				Category:    "foreground",
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	repSig, err := deviceauth.SignPayload(priv1, deviceauth.CanonicalRequestPayload(
		http.MethodPost, "/ingest/v1/report", "kid-repair", nowMs, 1, deviceauth.SHA256Hex(repBody),
	))
	if err != nil {
		t.Fatalf("sign report: %v", err)
	}
	repReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(repBody))
	repReq.Header.Set("Content-Type", "application/json")
	repReq.Header.Set("X-Client-Cert-CN", "kid-cn")
	repReq.Header.Set("X-PhoneMon-Device-Id", "kid-repair")
	repReq.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
	repReq.Header.Set("X-PhoneMon-Seq", "1")
	repReq.Header.Set("X-PhoneMon-Signature", base64.StdEncoding.EncodeToString(repSig))
	repRec := httptest.NewRecorder()
	h.ServeHTTP(repRec, repReq)
	if repRec.Code != http.StatusOK {
		t.Fatalf("signed report failed: %d %s", repRec.Code, repRec.Body.String())
	}

	// 3. Unpair and re-pair, then check that last_reported_point_ms matches reportEndMs.
	unpairRec := httptest.NewRecorder()
	h.ServeHTTP(unpairRec, httptest.NewRequest(http.MethodDelete, "/api/v1/devices/pairing?device_id=kid-repair", nil))
	if unpairRec.Code != http.StatusOK {
		t.Fatalf("unpair failed: %d %s", unpairRec.Code, unpairRec.Body.String())
	}

	_, repairPoint := pairWithNewKey()
	if repairPoint != reportEndMs {
		t.Fatalf("re-pair last_reported_point_ms = %d, want %d", repairPoint, reportEndMs)
	}
}

func TestUnsignedPingRejectedForPairedDeviceAndCanonicalClockDrift(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "ping-sec.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		if cerr := store.Close(); cerr != nil {
			t.Errorf("close sqlite: %v", cerr)
		}
	})

	nowMs := int64(1700000000000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	// 1. Unpaired pre-pairing ping succeeds with paired_verified=false.
	preReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=kid-pair-ping", nil)
	preReq.Header.Set("X-Client-Cert-CN", "cn-ping")
	preRec := httptest.NewRecorder()
	h.ServeHTTP(preRec, preReq)
	if preRec.Code != http.StatusOK {
		t.Fatalf("unpaired ping: got %d %s", preRec.Code, preRec.Body.String())
	}

	// 2. Pair kid-pair-ping.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	spkiDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("marshal spki: %v", err)
	}
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", nil))
	var startResp struct {
		PairingToken string `json:"pairing_token"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	pairCanonical := deviceauth.CanonicalPairPayload("kid-pair-ping", deviceauth.HashToken(startResp.PairingToken), nowMs, deviceauth.SHA256Hex(spkiDER))
	pairDigest := sha256.Sum256(pairCanonical)
	pairSig, err := ecdsa.SignASN1(rand.Reader, priv, pairDigest[:])
	if err != nil {
		t.Fatalf("sign pair: %v", err)
	}
	pairBody, err := json.Marshal(model.PairRequest{
		PairingToken:     startResp.PairingToken,
		DeviceID:         "kid-pair-ping",
		DeviceLabel:      "Kid Ping Phone",
		PublicKeySPKIB64: base64.StdEncoding.EncodeToString(spkiDER),
		HardwareBacked:   true,
		TimestampMs:      nowMs,
		SignatureB64:     base64.StdEncoding.EncodeToString(pairSig),
	})
	if err != nil {
		t.Fatalf("marshal pair: %v", err)
	}
	pairReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
	pairReq.Header.Set("Content-Type", "application/json")
	pairReq.Header.Set("X-Client-Cert-CN", "cn-ping")
	pairRec := httptest.NewRecorder()
	h.ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusOK {
		t.Fatalf("pair failed: %d %s", pairRec.Code, pairRec.Body.String())
	}

	// 3. Unsigned ping against paired device (both by device_id and by CN alone) must return 401,
	// record ping_unsigned, and NOT record a server_checkins row.
	for _, target := range []string{"/ingest/v1/ping?device_id=kid-pair-ping", "/ingest/v1/ping"} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("X-Client-Cert-CN", "cn-ping")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unsigned ping %s: got %d, want 401", target, rec.Code)
		}
	}
	_, checkins, err := store.QueryHealth(context.Background(), "kid-pair-ping", nowMs-60000, nowMs+60000)
	if err != nil {
		t.Fatalf("QueryHealth: %v", err)
	}
	if len(checkins) != 0 {
		t.Fatalf("unsigned ping recorded check-in for paired device: %+v", checkins)
	}
	unsignedEvents, err := store.ListTamperEventsFiltered(context.Background(), "kid-pair-ping", "ping_unsigned", 10)
	if err != nil || len(unsignedEvents) != 2 {
		t.Fatalf("expected 2 ping_unsigned events, got %+v err=%v", unsignedEvents, err)
	}

	// 4. Partial signature headers on /ping return 401 and log sig_missing / sig_invalid_device.
	partialReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=kid-pair-ping", nil)
	partialReq.Header.Set("X-Client-Cert-CN", "cn-ping")
	partialReq.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
	partialRec := httptest.NewRecorder()
	h.ServeHTTP(partialRec, partialReq)
	if partialRec.Code != http.StatusUnauthorized {
		t.Fatalf("partial sig ping: got %d, want 401", partialRec.Code)
	}
	missingEvents, err := store.ListTamperEventsFiltered(context.Background(), "kid-pair-ping", "sig_missing", 10)
	if err != nil || len(missingEvents) != 1 {
		t.Fatalf("expected 1 sig_missing event, got %+v err=%v", missingEvents, err)
	}

	// 5. Signed ping with seq > math.MaxInt64 is rejected with 401 sig_invalid_seq.
	overSeq := uint64(math.MaxInt64) + 1
	overCanonical := deviceauth.CanonicalRequestPayload(http.MethodGet, "/ingest/v1/ping", "kid-pair-ping", nowMs, overSeq, deviceauth.SHA256Hex(nil))
	overDigest := sha256.Sum256(overCanonical)
	overSig, err := ecdsa.SignASN1(rand.Reader, priv, overDigest[:])
	if err != nil {
		t.Fatalf("sign overSeq: %v", err)
	}
	overReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/ping?device_id=kid-pair-ping", nil)
	overReq.Header.Set("X-Client-Cert-CN", "cn-ping")
	overReq.Header.Set("X-PhoneMon-Device-Id", "kid-pair-ping")
	overReq.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
	overReq.Header.Set("X-PhoneMon-Seq", strconv.FormatUint(overSeq, 10))
	overReq.Header.Set("X-PhoneMon-Signature", base64.StdEncoding.EncodeToString(overSig))
	overRec := httptest.NewRecorder()
	h.ServeHTTP(overRec, overReq)
	if overRec.Code != http.StatusUnauthorized {
		t.Fatalf("over-MaxInt64 seq: got %d, want 401", overRec.Code)
	}
	seqEvents, err := store.ListTamperEventsFiltered(context.Background(), "kid-pair-ping", "sig_invalid_seq", 10)
	if err != nil || len(seqEvents) != 1 {
		t.Fatalf("expected 1 sig_invalid_seq event, got %+v err=%v", seqEvents, err)
	}

	// 6. Authenticated report rejected by 409 (clock drift, future data, backdated) still persists integrity_alerts.
	signAndPostReport := func(batch model.ReportBatch, seq uint64) *httptest.ResponseRecorder {
		raw, mErr := json.Marshal(batch)
		if mErr != nil {
			t.Fatalf("marshal report: %v", mErr)
		}
		canon := deviceauth.CanonicalRequestPayload(http.MethodPost, "/ingest/v1/report", batch.DeviceID, nowMs, seq, deviceauth.SHA256Hex(raw))
		digest := sha256.Sum256(canon)
		sig, sErr := ecdsa.SignASN1(rand.Reader, priv, digest[:])
		if sErr != nil {
			t.Fatalf("sign report: %v", sErr)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", "cn-ping")
		req.Header.Set("X-PhoneMon-Device-Id", batch.DeviceID)
		req.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-PhoneMon-Seq", strconv.FormatUint(seq, 10))
		req.Header.Set("X-PhoneMon-Signature", base64.StdEncoding.EncodeToString(sig))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// First accept a baseline report to set last_reported_point_ms.
	if rec := signAndPostReport(model.ReportBatch{
		BatchID: "b-base", DeviceID: "kid-pair-ping", SentAtMs: nowMs,
		AppSessions: []model.AppSession{{ID: "a1", PackageName: "com.a", StartMs: nowMs - 60000, EndMs: nowMs, Category: "foreground"}},
	}, 1); rec.Code != http.StatusOK {
		t.Fatalf("baseline report failed: %d %s", rec.Code, rec.Body.String())
	}

	// Drift 409 preserves integrity alert.
	if rec := signAndPostReport(model.ReportBatch{
		BatchID: "b-drift", DeviceID: "kid-pair-ping", SentAtMs: nowMs - 10*60*1000,
		IntegrityAlerts: []string{"alert-on-drift"},
	}, 2); rec.Code != http.StatusConflict {
		t.Fatalf("drift report: got %d, want 409", rec.Code)
	}
	// Future 409 preserves integrity alert.
	if rec := signAndPostReport(model.ReportBatch{
		BatchID: "b-future", DeviceID: "kid-pair-ping", SentAtMs: nowMs,
		AppSessions:     []model.AppSession{{ID: "a-fut", PackageName: "com.a", StartMs: nowMs, EndMs: nowMs + 10*60*1000, Category: "foreground"}},
		IntegrityAlerts: []string{"alert-on-future"},
	}, 3); rec.Code != http.StatusConflict {
		t.Fatalf("future report: got %d, want 409", rec.Code)
	}
	// Backdated 409 preserves integrity alert.
	if rec := signAndPostReport(model.ReportBatch{
		BatchID: "b-back", DeviceID: "kid-pair-ping", SentAtMs: nowMs,
		AppSessions:     []model.AppSession{{ID: "a-back", PackageName: "com.a", StartMs: nowMs - 120000, EndMs: nowMs - 60000, Category: "foreground"}},
		IntegrityAlerts: []string{"alert-on-backdate"},
	}, 4); rec.Code != http.StatusConflict {
		t.Fatalf("backdated report: got %d, want 409", rec.Code)
	}

	dbAlerts, err := store.ListTamperEventsFiltered(context.Background(), "kid-pair-ping", "db_integrity_tampered", 10)
	if err != nil || len(dbAlerts) != 3 {
		t.Fatalf("expected 3 preserved integrity alerts on 409s, got %+v err=%v", dbAlerts, err)
	}
}

func TestConcurrentPairingTokenAndSequenceReplayRace(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "race.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		if cerr := store.Close(); cerr != nil {
			t.Errorf("close sqlite: %v", cerr)
		}
	})

	nowMs := int64(1700000000000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", nil))
	var startResp struct {
		PairingToken string `json:"pairing_token"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode start: %v", err)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	spkiDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("marshal spki: %v", err)
	}
	pairCanonical := deviceauth.CanonicalPairPayload("kid-race", deviceauth.HashToken(startResp.PairingToken), nowMs, deviceauth.SHA256Hex(spkiDER))
	pairDigest := sha256.Sum256(pairCanonical)
	pairSig, err := ecdsa.SignASN1(rand.Reader, priv, pairDigest[:])
	if err != nil {
		t.Fatalf("sign pair: %v", err)
	}
	pairBody, err := json.Marshal(model.PairRequest{
		PairingToken:     startResp.PairingToken,
		DeviceID:         "kid-race",
		DeviceLabel:      "Race Phone",
		PublicKeySPKIB64: base64.StdEncoding.EncodeToString(spkiDER),
		HardwareBacked:   true,
		TimestampMs:      nowMs,
		SignatureB64:     base64.StdEncoding.EncodeToString(pairSig),
	})
	if err != nil {
		t.Fatalf("marshal pair: %v", err)
	}

	// Race 8 goroutines consuming the same one-time pairing token.
	const workers = 8
	var pairOK atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Client-Cert-CN", "cn-race")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code == http.StatusOK {
				pairOK.Add(1)
			}
		}()
	}
	wg.Wait()
	if pairOK.Load() != 1 {
		t.Fatalf("expected exactly 1 concurrent pairing to succeed, got %d", pairOK.Load())
	}

	// Race 8 goroutines submitting identical seq=1 signed reports.
	reportBody, err := json.Marshal(model.ReportBatch{
		BatchID:  "b-race-1",
		DeviceID: "kid-race",
		SentAtMs: nowMs,
	})
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	canon := deviceauth.CanonicalRequestPayload(http.MethodPost, "/ingest/v1/report", "kid-race", nowMs, 1, deviceauth.SHA256Hex(reportBody))
	digest := sha256.Sum256(canon)
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign report: %v", err)
	}
	sigB64 := base64.StdEncoding.EncodeToString(sig)

	var reportOK, reportConflict atomic.Int32
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(reportBody))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Client-Cert-CN", "cn-race")
			req.Header.Set("X-PhoneMon-Device-Id", "kid-race")
			req.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
			req.Header.Set("X-PhoneMon-Seq", "1")
			req.Header.Set("X-PhoneMon-Signature", sigB64)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusOK:
				reportOK.Add(1)
			case http.StatusConflict:
				reportConflict.Add(1)
			}
		}()
	}
	wg.Wait()
	if reportOK.Load() != 1 || reportConflict.Load() != workers-1 {
		t.Fatalf("expected 1 OK and %d Conflict for racing seq=1, got OK=%d Conflict=%d",
			workers-1, reportOK.Load(), reportConflict.Load())
	}
}

func TestSignedRejectionAdvancesSequenceAndPreventsTamperFlood(t *testing.T) {
	store := openTestStore(t)
	nowMs := int64(1700000000000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	// Start pairing and pair device.
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", nil))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start pairing: %d %s", startRec.Code, startRec.Body.String())
	}
	var startResp struct {
		PairingToken string `json:"pairing_token"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode start pairing: %v", err)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate device key: %v", err)
	}
	spkiDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("marshal spki: %v", err)
	}
	tokenHash := deviceauth.HashToken(startResp.PairingToken)
	pairCanon := deviceauth.CanonicalPairPayload("kid-reject", tokenHash, nowMs, deviceauth.SHA256Hex(spkiDER))
	pairDigest := sha256.Sum256(pairCanon)
	pairSig, err := ecdsa.SignASN1(rand.Reader, priv, pairDigest[:])
	if err != nil {
		t.Fatalf("sign pair: %v", err)
	}
	pairBody, err := json.Marshal(model.PairRequest{
		PairingToken:     startResp.PairingToken,
		DeviceID:         "kid-reject",
		DeviceLabel:      "Reject Phone",
		PublicKeySPKIB64: base64.StdEncoding.EncodeToString(spkiDER),
		HardwareBacked:   true,
		TimestampMs:      nowMs,
		SignatureB64:     base64.StdEncoding.EncodeToString(pairSig),
	})
	if err != nil {
		t.Fatalf("marshal pair: %v", err)
	}
	pairReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
	pairReq.Header.Set("Content-Type", "application/json")
	pairReq.Header.Set("X-Client-Cert-CN", "cn-reject")
	pairRec := httptest.NewRecorder()
	h.ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusOK {
		t.Fatalf("complete pairing: %d %s", pairRec.Code, pairRec.Body.String())
	}

	sendSigned := func(body []byte, seq uint64) *httptest.ResponseRecorder {
		canon := deviceauth.CanonicalRequestPayload(
			http.MethodPost,
			"/ingest/v1/report",
			"kid-reject",
			nowMs,
			seq,
			deviceauth.SHA256Hex(body),
		)
		digest := sha256.Sum256(canon)
		sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
		if err != nil {
			t.Fatalf("sign report: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Client-Cert-CN", "cn-reject")
		req.Header.Set("X-PhoneMon-Device-Id", "kid-reject")
		req.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-PhoneMon-Seq", strconv.FormatUint(seq, 10))
		req.Header.Set("X-PhoneMon-Signature", base64.StdEncoding.EncodeToString(sig))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Send a 409-rejected signed report (clock drift + integrity alert) with seq=1.
	driftedBody, err := json.Marshal(model.ReportBatch{
		BatchID:         "b-drift-1",
		DeviceID:        "kid-reject",
		SentAtMs:        nowMs - 10*60*1000,
		IntegrityAlerts: []string{"tamper alert 1"},
	})
	if err != nil {
		t.Fatalf("marshal drifted report: %v", err)
	}
	firstRec := sendSigned(driftedBody, 1)
	if firstRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for drifted report, got %d: %s", firstRec.Code, firstRec.Body.String())
	}

	// Replay the exact same seq=1 signed report 3 times.
	for i := 0; i < 3; i++ {
		replayRec := sendSigned(driftedBody, 1)
		if replayRec.Code != http.StatusConflict {
			t.Fatalf("replay %d: expected 409, got %d: %s", i, replayRec.Code, replayRec.Body.String())
		}
		if !strings.Contains(replayRec.Body.String(), "sequence number repeats or decreases") {
			t.Fatalf("replay %d: expected replay error, got %s", i, replayRec.Body.String())
		}
	}

	// Verify last_seq advanced to 1 and rejection tamper events were recorded only once.
	keyRec, err := store.GetDeviceKey(context.Background(), "kid-reject")
	if err != nil {
		t.Fatalf("get device key: %v", err)
	}
	if keyRec.LastSeq != 1 {
		t.Fatalf("expected LastSeq = 1 after 409 rejection, got %d", keyRec.LastSeq)
	}
	driftEvents, err := store.ListTamperEventsFiltered(context.Background(), "kid-reject", "report_clock_drift", 20)
	if err != nil {
		t.Fatalf("list drift events: %v", err)
	}
	if len(driftEvents) != 1 {
		t.Fatalf("expected exactly 1 report_clock_drift event, got %d: %+v", len(driftEvents), driftEvents)
	}
	integrityEvents, err := store.ListTamperEventsFiltered(context.Background(), "kid-reject", "db_integrity_tampered", 20)
	if err != nil {
		t.Fatalf("list integrity events: %v", err)
	}
	if len(integrityEvents) != 1 {
		t.Fatalf("expected exactly 1 db_integrity_tampered event, got %d: %+v", len(integrityEvents), integrityEvents)
	}
}

func TestIngestAppUpdateSignedEnforcement(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "update_sig.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	apkDir := t.TempDir()
	apkPayload := append([]byte{'P', 'K', 0x03, 0x04}, []byte("signed-apk-bytes")...)
	if err := os.WriteFile(filepath.Join(apkDir, "phonemon-2026.12.21_0900-deadbee.apk"), apkPayload, 0o600); err != nil {
		t.Fatalf("write fake apk: %v", err)
	}

	nowMs := int64(1700000000000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		APKDir:            apkDir,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	// Pair a device.
	rawStart, err := json.Marshal(map[string]string{"device_id": "kid-upd"})
	if err != nil {
		t.Fatalf("marshal start pairing: %v", err)
	}
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", bytes.NewReader(rawStart))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start pairing: %d %s", startRec.Code, startRec.Body.String())
	}
	var startResp struct {
		PairingToken string `json:"pairing_token"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode start pairing: %v", err)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("marshal spki: %v", err)
	}
	pairCanonical := deviceauth.CanonicalPairPayload("kid-upd", deviceauth.HashToken(startResp.PairingToken), nowMs, deviceauth.SHA256Hex(spki))
	pairDigest := sha256.Sum256(pairCanonical)
	pairSig, err := ecdsa.SignASN1(rand.Reader, priv, pairDigest[:])
	if err != nil {
		t.Fatalf("sign pair: %v", err)
	}
	pairBody, err := json.Marshal(map[string]any{
		"device_id":           "kid-upd",
		"device_label":        "Kid Phone",
		"pairing_token":       startResp.PairingToken,
		"public_key_spki_b64": base64.StdEncoding.EncodeToString(spki),
		"timestamp_ms":        nowMs,
		"signature_b64":       base64.StdEncoding.EncodeToString(pairSig),
		"hardware_backed":     true,
	})
	if err != nil {
		t.Fatalf("marshal pair request: %v", err)
	}
	pairReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
	pairReq.Header.Set("Content-Type", "application/json")
	pairReq.Header.Set("X-Client-Cert-CN", "kid-upd-cert")
	pairRec := httptest.NewRecorder()
	h.ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusOK {
		t.Fatalf("pair failed: %d %s", pairRec.Code, pairRec.Body.String())
	}

	// Unsigned /app/latest from paired device must fail with 401.
	unsignedReq := httptest.NewRequest(http.MethodGet, "/ingest/v1/app/latest?device_id=kid-upd", nil)
	unsignedReq.Header.Set("X-Client-Cert-CN", "kid-upd-cert")
	unsignedRec := httptest.NewRecorder()
	h.ServeHTTP(unsignedRec, unsignedReq)
	if unsignedRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unsigned /app/latest from paired device, got %d", unsignedRec.Code)
	}

	signGet := func(path string, seq uint64, certCN string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Client-Cert-CN", certCN)
		canonical := deviceauth.CanonicalRequestPayload(http.MethodGet, req.URL.Path, "kid-upd", nowMs, seq, deviceauth.SHA256Hex(nil))
		d := sha256.Sum256(canonical)
		sig, err := ecdsa.SignASN1(rand.Reader, priv, d[:])
		if err != nil {
			t.Fatalf("sign get: %v", err)
		}
		req.Header.Set("X-PhoneMon-Device-Id", "kid-upd")
		req.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-PhoneMon-Seq", strconv.FormatUint(seq, 10))
		req.Header.Set("X-PhoneMon-Signature", base64.StdEncoding.EncodeToString(sig))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Signed /app/latest succeeds (seq 1).
	if rec := signGet("/ingest/v1/app/latest", 1, "kid-upd-cert"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for signed /app/latest, got %d: %s", rec.Code, rec.Body.String())
	}
	// Replay of seq 1 fails with 409.
	if rec := signGet("/ingest/v1/app/latest", 1, "kid-upd-cert"); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for replayed /app/latest, got %d", rec.Code)
	}
	// Wrong client cert CN fails with 403.
	if rec := signGet("/ingest/v1/app/download", 2, "other-cert"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cert owner mismatch, got %d", rec.Code)
	}
	// Signed /app/download with valid cert succeeds (seq 2).
	dlRec := signGet("/ingest/v1/app/download", 2, "kid-upd-cert")
	if dlRec.Code != http.StatusOK || !bytes.Equal(dlRec.Body.Bytes(), apkPayload) {
		t.Fatalf("expected 200 and exact APK payload for signed /app/download, got %d", dlRec.Code)
	}
}

func TestUpdateEndpointsFailClosedWhenRequireDeviceSigTrue(t *testing.T) {
	store, err := storage.OpenSQLite(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() {
		if cerr := store.Close(); cerr != nil {
			t.Errorf("close store: %v", cerr)
		}
	}()

	updatesDir := t.TempDir()
	androidDir := filepath.Join(updatesDir, "android")
	linuxDir := filepath.Join(updatesDir, "linux-amd64")
	if err := os.MkdirAll(androidDir, 0o700); err != nil {
		t.Fatalf("mkdir android: %v", err)
	}
	if err := os.MkdirAll(linuxDir, 0o700); err != nil {
		t.Fatalf("mkdir linux: %v", err)
	}

	apkPayload := append([]byte{'P', 'K', 0x03, 0x04}, []byte("shared-cn-apk-bytes")...)
	if err := os.WriteFile(filepath.Join(androidDir, "phonemon-2026.12.26_0900-abc1234.apk"), apkPayload, 0o600); err != nil {
		t.Fatalf("write apk: %v", err)
	}
	agentPayload := []byte("elf-agentd-binary")
	if err := os.WriteFile(filepath.Join(linuxDir, "phonemon-agentd"), agentPayload, 0o600); err != nil {
		t.Fatalf("write agentd: %v", err)
	}
	manifest := `{"version":"2026.12.26_0900-abc1234","target":"linux-amd64","artifacts":[{"name":"phonemon-agentd","filename":"phonemon-agentd"}]}`
	if err := os.WriteFile(filepath.Join(linuxDir, "latest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	nowMs := int64(1700000000000)
	signedHandler := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  true,
		UpdatesDir:        updatesDir,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	pairDevice := func(devID, certCN string) *ecdsa.PrivateKey {
		t.Helper()
		rawStart, err := json.Marshal(map[string]string{"device_id": devID})
		if err != nil {
			t.Fatalf("marshal start pairing: %v", err)
		}
		startReq := httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", bytes.NewReader(rawStart))
		startReq.Header.Set("Content-Type", "application/json")
		startRec := httptest.NewRecorder()
		signedHandler.ServeHTTP(startRec, startReq)
		if startRec.Code != http.StatusOK {
			t.Fatalf("start pairing %s: %d %s", devID, startRec.Code, startRec.Body.String())
		}
		var startResp struct {
			PairingToken string `json:"pairing_token"`
		}
		if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
			t.Fatalf("decode start pairing: %v", err)
		}
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate key: %v", err)
		}
		spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
		if err != nil {
			t.Fatalf("marshal spki: %v", err)
		}
		pairCanonical := deviceauth.CanonicalPairPayload(devID, deviceauth.HashToken(startResp.PairingToken), nowMs, deviceauth.SHA256Hex(spki))
		pairDigest := sha256.Sum256(pairCanonical)
		pairSig, err := ecdsa.SignASN1(rand.Reader, priv, pairDigest[:])
		if err != nil {
			t.Fatalf("sign pair: %v", err)
		}
		pairBody, err := json.Marshal(map[string]any{
			"device_id":           devID,
			"device_label":        devID,
			"pairing_token":       startResp.PairingToken,
			"public_key_spki_b64": base64.StdEncoding.EncodeToString(spki),
			"timestamp_ms":        nowMs,
			"signature_b64":       base64.StdEncoding.EncodeToString(pairSig),
			"hardware_backed":     true,
		})
		if err != nil {
			t.Fatalf("marshal pair request: %v", err)
		}
		pairReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
		pairReq.Header.Set("Content-Type", "application/json")
		pairReq.Header.Set("X-Client-Cert-CN", certCN)
		pairRec := httptest.NewRecorder()
		signedHandler.ServeHTTP(pairRec, pairReq)
		if pairRec.Code != http.StatusOK {
			t.Fatalf("pair %s failed: %d %s", devID, pairRec.Code, pairRec.Body.String())
		}
		return priv
	}

	// Pair two devices under the same client cert CN to mirror production shared-CN mTLS.
	priv1 := pairDevice("shared-dev-1", "shared-family-cert")
	_ = pairDevice("shared-dev-2", "shared-family-cert")

	updatePaths := []string{
		"/ingest/v1/app/latest",
		"/ingest/v1/app/download",
		"/ingest/v1/client/linux-amd64/latest",
		"/ingest/v1/client/linux-amd64/download/phonemon-agentd",
	}

	// 1. Unsigned requests fail closed with 401 on shared CN, unknown CN, and unpaired query device_id.
	for _, path := range updatePaths {
		for _, tc := range []struct {
			name   string
			url    string
			certCN string
		}{
			{name: "shared_cn", url: path, certCN: "shared-family-cert"},
			{name: "unknown_cn", url: path, certCN: "unknown-cert"},
			{name: "unpaired_query_id", url: path + "?device_id=unpaired-dev", certCN: "unknown-cert"},
		} {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			req.Header.Set("X-Client-Cert-CN", tc.certCN)
			rec := httptest.NewRecorder()
			signedHandler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("unsigned %s (%s): got %d (%s), want 401", path, tc.name, rec.Code, rec.Body.String())
			}
		}
	}

	// 2. Signed requests succeed on all 4 update endpoints when RequireDeviceSig is true.
	for i, path := range updatePaths {
		seq := uint64(i + 1)
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Client-Cert-CN", "shared-family-cert")
		canonical := deviceauth.CanonicalRequestPayload(http.MethodGet, req.URL.Path, "shared-dev-1", nowMs, seq, deviceauth.SHA256Hex(nil))
		d := sha256.Sum256(canonical)
		sig, err := ecdsa.SignASN1(rand.Reader, priv1, d[:])
		if err != nil {
			t.Fatalf("sign %s: %v", path, err)
		}
		req.Header.Set("X-PhoneMon-Device-Id", "shared-dev-1")
		req.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-PhoneMon-Seq", strconv.FormatUint(seq, 10))
		req.Header.Set("X-PhoneMon-Signature", base64.StdEncoding.EncodeToString(sig))
		rec := httptest.NewRecorder()
		signedHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("signed %s: got %d (%s), want 200", path, rec.Code, rec.Body.String())
		}
	}

	// 3. Unsigned requests still work when RequireDeviceSig is false.
	unsignedHandler := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		UpdatesDir:        updatesDir,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})
	for _, path := range updatePaths {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Client-Cert-CN", "unknown-cert")
		rec := httptest.NewRecorder()
		unsignedHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("unsigned with RequireDeviceSig=false %s: got %d (%s), want 200", path, rec.Code, rec.Body.String())
		}
	}
}

func TestUpdateEndpointsRequireSignatureForPairedDevicesWhenFlagDisabled(t *testing.T) {
	store := openTestStore(t)
	updatesDir := t.TempDir()
	androidDir := filepath.Join(updatesDir, "android")
	linuxDir := filepath.Join(updatesDir, "linux-amd64")
	if err := os.MkdirAll(androidDir, 0o700); err != nil {
		t.Fatalf("mkdir android: %v", err)
	}
	if err := os.MkdirAll(linuxDir, 0o700); err != nil {
		t.Fatalf("mkdir linux: %v", err)
	}

	apkPayload := append([]byte{'P', 'K', 0x03, 0x04}, []byte("paired-flag-disabled-apk")...)
	if err := os.WriteFile(filepath.Join(androidDir, "phonemon-2026.12.28_0900-abc1234.apk"), apkPayload, 0o600); err != nil {
		t.Fatalf("write apk: %v", err)
	}
	if err := os.WriteFile(filepath.Join(linuxDir, "phonemon-agentd"), []byte("elf-agentd-binary"), 0o600); err != nil {
		t.Fatalf("write agentd: %v", err)
	}
	manifest := `{"version":"2026.12.28_0900-abc1234","target":"linux-amd64","artifacts":[{"name":"phonemon-agentd","filename":"phonemon-agentd"}]}`
	if err := os.WriteFile(filepath.Join(linuxDir, "latest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	nowMs := int64(1700000000000)
	h := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		IngestPrefix:      "/ingest/v1",
		ClientCertHeader:  "X-Client-Cert-CN",
		RequireCertHeader: true,
		RequireDeviceSig:  false,
		UpdatesDir:        updatesDir,
		Now:               func() time.Time { return time.UnixMilli(nowMs) },
	})

	// Pair one device under a dedicated client cert CN.
	rawStart, err := json.Marshal(map[string]string{"device_id": "paired-update-dev"})
	if err != nil {
		t.Fatalf("marshal start pairing: %v", err)
	}
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/pairing/start", bytes.NewReader(rawStart))
	startReq.Header.Set("Content-Type", "application/json")
	startRec := httptest.NewRecorder()
	h.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start pairing: %d %s", startRec.Code, startRec.Body.String())
	}
	var startResp struct {
		PairingToken string `json:"pairing_token"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode start pairing: %v", err)
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("marshal spki: %v", err)
	}
	pairCanonical := deviceauth.CanonicalPairPayload("paired-update-dev", deviceauth.HashToken(startResp.PairingToken), nowMs, deviceauth.SHA256Hex(spki))
	pairDigest := sha256.Sum256(pairCanonical)
	pairSig, err := ecdsa.SignASN1(rand.Reader, priv, pairDigest[:])
	if err != nil {
		t.Fatalf("sign pair: %v", err)
	}
	pairBody, err := json.Marshal(map[string]any{
		"device_id":           "paired-update-dev",
		"device_label":        "Paired Update Device",
		"pairing_token":       startResp.PairingToken,
		"public_key_spki_b64": base64.StdEncoding.EncodeToString(spki),
		"timestamp_ms":        nowMs,
		"signature_b64":       base64.StdEncoding.EncodeToString(pairSig),
		"hardware_backed":     true,
	})
	if err != nil {
		t.Fatalf("marshal pair request: %v", err)
	}
	pairReq := httptest.NewRequest(http.MethodPost, "/ingest/v1/pair", bytes.NewReader(pairBody))
	pairReq.Header.Set("Content-Type", "application/json")
	pairReq.Header.Set("X-Client-Cert-CN", "paired-update-cn")
	pairRec := httptest.NewRecorder()
	h.ServeHTTP(pairRec, pairReq)
	if pairRec.Code != http.StatusOK {
		t.Fatalf("pair failed: %d %s", pairRec.Code, pairRec.Body.String())
	}

	endpoints := []struct {
		path      string
		eventType string
	}{
		{path: "/ingest/v1/app/latest", eventType: "app_latest_unsigned"},
		{path: "/ingest/v1/client/linux-amd64/latest", eventType: "client_latest_unsigned"},
	}

	// 1. Paired device without signature headers must be rejected with 401
	// both when identified by query device_id and by unique client cert CN.
	for _, ep := range endpoints {
		for _, tc := range []struct {
			name   string
			url    string
			certCN string
		}{
			{name: "query_device_id", url: ep.path + "?device_id=paired-update-dev", certCN: "other-cn"},
			{name: "resolved_by_cert_cn", url: ep.path, certCN: "paired-update-cn"},
		} {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			req.Header.Set("X-Client-Cert-CN", tc.certCN)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("unsigned paired %s (%s): got %d (%s), want 401", ep.path, tc.name, rec.Code, rec.Body.String())
			}
		}
		events, err := store.ListTamperEventsFiltered(context.Background(), "paired-update-dev", ep.eventType, 10)
		if err != nil || len(events) != 2 {
			t.Fatalf("expected 2 %s tamper events, got %+v err=%v", ep.eventType, events, err)
		}
	}

	// 2. Paired device with valid signature headers succeeds on both endpoints.
	for i, ep := range endpoints {
		seq := uint64(i + 1)
		req := httptest.NewRequest(http.MethodGet, ep.path, nil)
		req.Header.Set("X-Client-Cert-CN", "paired-update-cn")
		canonical := deviceauth.CanonicalRequestPayload(http.MethodGet, req.URL.Path, "paired-update-dev", nowMs, seq, deviceauth.SHA256Hex(nil))
		d := sha256.Sum256(canonical)
		sig, err := ecdsa.SignASN1(rand.Reader, priv, d[:])
		if err != nil {
			t.Fatalf("sign %s: %v", ep.path, err)
		}
		req.Header.Set("X-PhoneMon-Device-Id", "paired-update-dev")
		req.Header.Set("X-PhoneMon-Timestamp", strconv.FormatInt(nowMs, 10))
		req.Header.Set("X-PhoneMon-Seq", strconv.FormatUint(seq, 10))
		req.Header.Set("X-PhoneMon-Signature", base64.StdEncoding.EncodeToString(sig))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("signed paired %s: got %d (%s), want 200", ep.path, rec.Code, rec.Body.String())
		}
	}

	// 3. Unpaired device without signature headers still succeeds when RequireDeviceSig is false.
	for _, ep := range endpoints {
		req := httptest.NewRequest(http.MethodGet, ep.path+"?device_id=unpaired-update-dev", nil)
		req.Header.Set("X-Client-Cert-CN", "unpaired-update-cn")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("unsigned unpaired %s: got %d (%s), want 200", ep.path, rec.Code, rec.Body.String())
		}
	}
}
