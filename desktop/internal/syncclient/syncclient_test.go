package syncclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/wire"
)

func TestPairPingAndUploadReportSignatures(t *testing.T) {
	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}
	fixedNow := time.UnixMilli(1700000000000)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ingest/v1/pair":
			var req wire.PairRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			spki, err := base64.StdEncoding.DecodeString(req.PublicKeySPKIB64)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sig, err := base64.StdEncoding.DecodeString(req.SignatureB64)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			canon := crypto.CanonicalPairPayload(req.DeviceID, crypto.HashToken(req.PairingToken), req.TimestampMs, crypto.SHA256Hex(spki))
			if !crypto.VerifySignature(spki, canon, sig) {
				http.Error(w, "bad pair sig", http.StatusUnauthorized)
				return
			}
			if err := json.NewEncoder(w).Encode(wire.PairResponse{Status: "paired", KeyFingerprint: crypto.KeyFingerprint(spki)}); err != nil {
				t.Errorf("encode pair response: %v", err)
			}
		case "/ingest/v1/ping", "/ingest/v1/report":
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			devID := r.Header.Get(headerDeviceID)
			tsMs, err := strconv.ParseInt(r.Header.Get(headerTimestamp), 10, 64)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			seq, err := strconv.ParseUint(r.Header.Get(headerSeq), 10, 64)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sig, err := base64.StdEncoding.DecodeString(r.Header.Get(headerSignature))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			canon := crypto.CanonicalRequestPayload(r.Method, r.URL.Path, devID, tsMs, seq, crypto.SHA256Hex(raw))
			if !crypto.VerifySignature(signer.PublicKeySPKI(), canon, sig) {
				http.Error(w, "bad req sig", http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/ingest/v1/ping" {
				if err := json.NewEncoder(w).Encode(wire.PingResponse{Status: "ok", ServerTimeMs: fixedNow.UnixMilli(), PairedVerified: true}); err != nil {
					t.Errorf("encode ping response: %v", err)
				}
				return
			}
			if err := json.NewEncoder(w).Encode(wire.ReportResponse{Status: "accepted", ReportIntervalMinutes: 3}); err != nil {
				t.Errorf("encode report response: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := New(Options{
		IngestURL:  srv.URL + "/ingest/v1",
		AppVersion: "2026.12.24_1400-abc1234",
		Platform:   "linux",
		HTTPClient: srv.Client(),
		Now:        func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := context.Background()
	pairResp, err := client.Pair(ctx, "pc-linux-alex", "Alex Laptop", "secret-token", signer)
	if err != nil || pairResp.Status != "paired" {
		t.Fatalf("Pair = (%+v, %v)", pairResp, err)
	}

	pingResp, err := client.Ping(ctx, "pc-linux-alex", 1, signer)
	if err != nil || !pingResp.PairedVerified {
		t.Fatalf("Ping = (%+v, %v)", pingResp, err)
	}

	repResp, err := client.UploadReport(ctx, wire.ReportBatch{
		BatchID:     "b-1",
		DeviceID:    "pc-linux-alex",
		DeviceLabel: "Alex Laptop",
		SentAtMs:    fixedNow.UnixMilli(),
	}, 2, signer)
	if err != nil || repResp.Status != "accepted" || repResp.ReportIntervalMinutes != 3 {
		t.Fatalf("UploadReport = (%+v, %v)", repResp, err)
	}
}

func TestDoJSONNon2xxAndOversizedResponse(t *testing.T) {
	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}
	fixedNow := time.UnixMilli(1700000000000)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status/ping":
			w.WriteHeader(http.StatusConflict)
			if _, err := w.Write([]byte("clock skew")); err != nil {
				t.Errorf("write error body: %v", err)
			}
		case "/overflow/ping":
			w.WriteHeader(http.StatusOK)
			if _, err := w.Write(bytes.Repeat([]byte("a"), maxResponseBytes+1)); err != nil {
				t.Errorf("write oversized body: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	statusClient, err := New(Options{
		IngestURL:  srv.URL + "/status",
		HTTPClient: srv.Client(),
		Now:        func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("New statusClient: %v", err)
	}
	_, err = statusClient.Ping(context.Background(), "dev-1", 1, signer)
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusConflict || httpErr.Body != "clock skew" {
		t.Fatalf("expected HTTPError 409 'clock skew', got %v", err)
	}

	overflowClient, err := New(Options{
		IngestURL:  srv.URL + "/overflow",
		HTTPClient: srv.Client(),
		Now:        func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("New overflowClient: %v", err)
	}
	_, err = overflowClient.Ping(context.Background(), "dev-1", 2, signer)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected oversized response error, got %v", err)
	}
}
