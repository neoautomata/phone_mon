package syncclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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
			spki, _ := base64.StdEncoding.DecodeString(req.PublicKeySPKIB64)
			sig, _ := base64.StdEncoding.DecodeString(req.SignatureB64)
			canon := crypto.CanonicalPairPayload(req.DeviceID, crypto.HashToken(req.PairingToken), req.TimestampMs, crypto.SHA256Hex(spki))
			if !crypto.VerifySignature(spki, canon, sig) {
				http.Error(w, "bad pair sig", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(wire.PairResponse{Status: "paired", KeyFingerprint: crypto.KeyFingerprint(spki)})
		case "/ingest/v1/ping", "/ingest/v1/report":
			raw, _ := io.ReadAll(r.Body)
			devID := r.Header.Get(headerDeviceID)
			tsMs, _ := strconv.ParseInt(r.Header.Get(headerTimestamp), 10, 64)
			seq, _ := strconv.ParseUint(r.Header.Get(headerSeq), 10, 64)
			sig, _ := base64.StdEncoding.DecodeString(r.Header.Get(headerSignature))
			canon := crypto.CanonicalRequestPayload(r.Method, r.URL.Path, devID, tsMs, seq, crypto.SHA256Hex(raw))
			if !crypto.VerifySignature(signer.PublicKeySPKI(), canon, sig) {
				http.Error(w, "bad req sig", http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/ingest/v1/ping" {
				_ = json.NewEncoder(w).Encode(wire.PingResponse{Status: "ok", ServerTimeMs: fixedNow.UnixMilli(), PairedVerified: true})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "accepted"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := New(Options{
		IngestURL:  srv.URL + "/ingest/v1",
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

	err = client.UploadReport(ctx, wire.ReportBatch{
		BatchID:     "b-1",
		DeviceID:    "pc-linux-alex",
		DeviceLabel: "Alex Laptop",
		SentAtMs:    fixedNow.UnixMilli(),
	}, 2, signer)
	if err != nil {
		t.Fatalf("UploadReport: %v", err)
	}
}
