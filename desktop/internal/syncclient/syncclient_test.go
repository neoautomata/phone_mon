package syncclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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

func writeTestMTLSBundle(t *testing.T) (caPEMPath, clientCertPath, clientKeyPath string, serverCert tls.Certificate, caPool *x509.CertPool) {
	t.Helper()
	dir := t.TempDir()
	now := time.Now().UTC()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey CA: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "PhoneMon Test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("CreateCertificate CA: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("ParseCertificate CA: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caPEMPath = filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPEMPath, caPEM, 0o600); err != nil {
		t.Fatalf("WriteFile ca.pem: %v", err)
	}
	caPool = x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		t.Fatalf("AppendCertsFromPEM failed")
	}

	// Server certificate valid for 127.0.0.1 loopback.
	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey server: %v", err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("CreateCertificate server: %v", err)
	}
	srvKeyDER, err := x509.MarshalECPrivateKey(srvKey)
	if err != nil {
		t.Fatalf("MarshalECPrivateKey server: %v", err)
	}
	serverCert, err = tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: srvKeyDER}),
	)
	if err != nil {
		t.Fatalf("X509KeyPair server: %v", err)
	}

	// Client mTLS certificate signed by the test CA.
	cliKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey client: %v", err)
	}
	cliTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "phonemon-desktop-client"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	cliDER, err := x509.CreateCertificate(rand.Reader, cliTmpl, caCert, &cliKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("CreateCertificate client: %v", err)
	}
	cliKeyDER, err := x509.MarshalECPrivateKey(cliKey)
	if err != nil {
		t.Fatalf("MarshalECPrivateKey client: %v", err)
	}
	clientCertPath = filepath.Join(dir, "client.crt")
	clientKeyPath = filepath.Join(dir, "client.key")
	if err := os.WriteFile(clientCertPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cliDER}), 0o600); err != nil {
		t.Fatalf("WriteFile client.crt: %v", err)
	}
	if err := os.WriteFile(clientKeyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: cliKeyDER}), 0o600); err != nil {
		t.Fatalf("WriteFile client.key: %v", err)
	}

	return caPEMPath, clientCertPath, clientKeyPath, serverCert, caPool
}

func TestMTLSGetSignedAndDownloadSigned(t *testing.T) {
	caPEMPath, clientCertPath, clientKeyPath, serverCert, caPool := writeTestMTLSBundle(t)
	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}
	fixedNow := time.UnixMilli(1700000000000)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "missing client cert", http.StatusUnauthorized)
			return
		}
		if sigHdr := r.Header.Get(headerSignature); sigHdr != "" {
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
			sig, err := base64.StdEncoding.DecodeString(sigHdr)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			canon := crypto.CanonicalRequestPayload(r.Method, r.URL.Path, devID, tsMs, seq, crypto.SHA256Hex(nil))
			if !crypto.VerifySignature(signer.PublicKeySPKI(), canon, sig) {
				http.Error(w, "bad signature", http.StatusUnauthorized)
				return
			}
		}

		switch r.URL.Path {
		case "/ingest/v1/client/linux-amd64/latest":
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(`{"version":"2026.12.24_1400"}`)); err != nil {
				t.Errorf("write latest: %v", err)
			}
		case "/ingest/v1/client/linux-amd64/download/phonemonctl":
			w.Header().Set("X-PhoneMon-Artifact-SHA256", "deadbeef")
			if _, err := w.Write([]byte("binary-payload")); err != nil {
				t.Errorf("write download: %v", err)
			}
		case "/ingest/v1/client/linux-amd64/download/missing":
			http.Error(w, "artifact not found", http.StatusNotFound)
		default:
			http.NotFound(w, r)
		}
	}))
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{serverCert},
		ClientCAs:    caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	defer srv.Close()

	// Exercise buildTLSConfig with real mTLS + custom CA (no HTTPClient override).
	client, err := New(Options{
		IngestURL:     srv.URL + "/ingest/v1",
		ClientCertPEM: clientCertPath,
		ClientKeyPEM:  clientKeyPath,
		CustomCAPEM:   caPEMPath,
		Now:           func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("New with mTLS: %v", err)
	}

	ctx := context.Background()
	raw, err := client.GetSigned(ctx, "/client/linux-amd64/latest", "pc-linux-alex", 10, signer)
	if err != nil {
		t.Fatalf("GetSigned: %v", err)
	}
	if string(raw) != `{"version":"2026.12.24_1400"}` {
		t.Fatalf("GetSigned body = %q", string(raw))
	}

	body, hdrs, err := client.DownloadSigned(ctx, "/client/linux-amd64/download/phonemonctl", "pc-linux-alex", 11, signer)
	if err != nil {
		t.Fatalf("DownloadSigned ok: %v", err)
	}
	dlBytes, readErr := io.ReadAll(body)
	closeErr := body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("DownloadSigned read/close: read=%v close=%v", readErr, closeErr)
	}
	if string(dlBytes) != "binary-payload" || hdrs.Get("X-PhoneMon-Artifact-SHA256") != "deadbeef" {
		t.Fatalf("DownloadSigned got (%q, %q)", string(dlBytes), hdrs.Get("X-PhoneMon-Artifact-SHA256"))
	}

	_, _, err = client.DownloadSigned(ctx, "/client/linux-amd64/download/missing", "pc-linux-alex", 12, signer)
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusNotFound || httpErr.Body != "artifact not found" {
		t.Fatalf("DownloadSigned non-2xx = %v, want HTTPError 404", err)
	}

	// Verify buildTLSConfig error paths.
	badCA := filepath.Join(t.TempDir(), "bad-ca.pem")
	if err := os.WriteFile(badCA, []byte("not-a-cert"), 0o600); err != nil {
		t.Fatalf("WriteFile badCA: %v", err)
	}
	if _, err := buildTLSConfig(clientCertPath, clientKeyPath, badCA); err == nil {
		t.Fatalf("expected buildTLSConfig to reject invalid custom CA PEM")
	}
	if _, err := buildTLSConfig(filepath.Join(t.TempDir(), "missing.crt"), clientKeyPath, caPEMPath); err == nil {
		t.Fatalf("expected buildTLSConfig to reject missing client cert")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(clientKeyPath, 0o644); err != nil {
			t.Fatalf("Chmod client.key: %v", err)
		}
		if _, err := buildTLSConfig(clientCertPath, clientKeyPath, caPEMPath); err == nil {
			t.Fatalf("expected buildTLSConfig to reject group/world-readable client key")
		}
	}
}
