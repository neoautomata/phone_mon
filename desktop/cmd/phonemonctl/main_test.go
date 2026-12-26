//go:build linux

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"testing"
	"time"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/store"
)

func TestRunPairRejectsInvalidDeviceIDBeforeKeyCreation(t *testing.T) {
	stateDir := t.TempDir()
	err := runPair([]string{
		"-state-dir", stateDir,
		"-user", "agent",
		"-device-id", "../escape",
		"-url", "https://pm.example.com/ingest/v1",
		"-token", "tok123",
	})
	if err == nil {
		t.Fatalf("expected error for invalid device-id")
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, "keys")); !os.IsNotExist(statErr) {
		t.Fatalf("expected no keys directory created before device-id validation, stat err = %v", statErr)
	}
}

func TestRunPairRejectsRootAndMissingFlags(t *testing.T) {
	if err := runPair([]string{"extra"}); err == nil {
		t.Fatalf("expected error for positional argument")
	}
	if err := runPair([]string{"-user", "agent"}); err == nil {
		t.Fatalf("expected error for missing required flags")
	}
	if err := runPair([]string{
		"-user", "root",
		"-device-id", "pc-root",
		"-url", "https://pm.example.com/ingest/v1",
		"-token", "tok123",
	}); err == nil {
		t.Fatalf("expected error when pairing root user")
	}
}

func TestUpsertMonitoredUserRemovesAllCollisions(t *testing.T) {
	initial := []config.MonitoredUser{
		{Username: "alice", AccountID: "1001", DeviceID: "dev-a", DeviceLabel: "Alice"},
		{Username: "bob", AccountID: "1002", DeviceID: "dev-b", DeviceLabel: "Bob"},
		{Username: "carol", AccountID: "1003", DeviceID: "dev-c", DeviceLabel: "Carol"},
	}
	// Reassigning UID 1001 to dev-b must remove both alice/dev-a AND bob/dev-b.
	got := upsertMonitoredUser(initial, config.MonitoredUser{
		Username:    "alice",
		AccountID:   "1001",
		DeviceID:    "dev-b",
		DeviceLabel: "Alice New",
	})
	if len(got) != 2 {
		t.Fatalf("expected 2 entries after collision dedup, got %+v", got)
	}
	if got[0].AccountID != "1003" || got[1].AccountID != "1001" || got[1].DeviceID != "dev-b" {
		t.Fatalf("unexpected monitored users: %+v", got)
	}
}

func TestApplyExplicitPairFlags(t *testing.T) {
	cfg := config.Config{
		IngestURL:             "https://old.example.com/ingest/v1",
		ClientCertPEM:         "/old/cert.pem",
		ClientKeyPEM:          "/old/key.pem",
		CustomCAPEM:           "/old/ca.pem",
		StateDir:              "/old/state",
		ReportIntervalMinutes: 15,
	}
	visited := map[string]bool{
		"url":      true,
		"interval": true,
	}
	applyExplicitPairFlags(&cfg, visited, false,
		"https://new.example.com/ingest/v1",
		"/ignored/cert.pem",
		"/ignored/key.pem",
		"/ignored/ca.pem",
		"/ignored/state",
		7,
		20,
	)
	if cfg.IngestURL != "https://new.example.com/ingest/v1" {
		t.Fatalf("IngestURL = %q, want updated URL", cfg.IngestURL)
	}
	if cfg.ReportIntervalMinutes != 7 {
		t.Fatalf("ReportIntervalMinutes = %d, want 7", cfg.ReportIntervalMinutes)
	}
	if cfg.ClientCertPEM != "/old/cert.pem" || cfg.StateDir != "/old/state" {
		t.Fatalf("non-visited fields should stay unchanged, got %+v", cfg)
	}
}

func generateTestMTLSFiles(t *testing.T, dir string) (caPath, certPath, keyPath string, serverTLS *tls.Config) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "PhoneMon Test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create server cert: %v", err)
	}

	cliKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	cliTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "test-client"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	cliDER, err := x509.CreateCertificate(rand.Reader, cliTmpl, caCert, &cliKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create client cert: %v", err)
	}
	cliKeyDER, err := x509.MarshalECPrivateKey(cliKey)
	if err != nil {
		t.Fatalf("marshal client key: %v", err)
	}

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	cliCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cliDER})
	cliKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: cliKeyDER})

	caPath = filepath.Join(dir, "ca.pem")
	certPath = filepath.Join(dir, "client.crt")
	keyPath = filepath.Join(dir, "client.key")
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatalf("write CA pem: %v", err)
	}
	if err := os.WriteFile(certPath, cliCertPEM, 0o600); err != nil {
		t.Fatalf("write client cert: %v", err)
	}
	if err := os.WriteFile(keyPath, cliKeyPEM, 0o600); err != nil {
		t.Fatalf("write client key: %v", err)
	}

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	serverTLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{srvDER}, PrivateKey: srvKey}},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	}
	return caPath, certPath, keyPath, serverTLS
}

func TestRunPairEndToEndPreservesExplicitIntervalAndDeduplicates(t *testing.T) {
	curUser, err := user.Current()
	if err != nil || curUser.Uid == "0" {
		// runPair rejects UID 0, so this test requires a non-root user.
		t.Skip("requires a non-root current user")
	}

	tmp := t.TempDir()
	caPath, certPath, keyPath, srvTLS := generateTestMTLSFiles(t, tmp)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ingest/v1/pair" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// Ignore write error if the test HTTP client already disconnected.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":                  "paired",
			"key_fingerprint":         "sha256:testfp",
			"hardware_backed":         false,
			"report_interval_minutes": 15,
		})
	}))
	srv.TLS = srvTLS
	srv.StartTLS()
	defer srv.Close()

	cfgPath := filepath.Join(tmp, "config.json")
	stateDir := filepath.Join(tmp, "state")

	// First pair: -pair-uri without &interval= must NOT clobber explicit -interval 7.
	pairURI := "phonemon://pair?token=tok1&url=" + srv.URL + "/ingest/v1&device_id=dev-one&label=DeskOne"
	if err := runPair([]string{
		"-config", cfgPath,
		"-state-dir", stateDir,
		"-user", curUser.Username,
		"-pair-uri", pairURI,
		"-cert-pem", certPath,
		"-key-pem", keyPath,
		"-ca-pem", caPath,
		"-interval", "7",
	}); err != nil {
		t.Fatalf("first runPair: %v", err)
	}

	cfg1, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after first pair: %v", err)
	}
	if cfg1.ReportIntervalMinutes != 7 {
		t.Fatalf("ReportIntervalMinutes = %d, want 7", cfg1.ReportIntervalMinutes)
	}

	// Add a second user owning dev-two, then re-pair curUser as dev-two with explicit -interval 9.
	cfg1.MonitoredUsers = append(cfg1.MonitoredUsers, config.MonitoredUser{
		Username:    "other",
		AccountID:   "99999",
		DeviceID:    "dev-two",
		DeviceLabel: "Other",
	})
	if err := config.Save(cfgPath, cfg1); err != nil {
		t.Fatalf("config.Save: %v", err)
	}

	if err := runPair([]string{
		"-config", cfgPath,
		"-state-dir", stateDir,
		"-user", curUser.Username,
		"-device-id", "dev-two",
		"-url", srv.URL + "/ingest/v1",
		"-token", "tok2",
		"-cert-pem", certPath,
		"-key-pem", keyPath,
		"-ca-pem", caPath,
		"-interval", "9",
	}); err != nil {
		t.Fatalf("second runPair (collision dedup): %v", err)
	}

	cfg2, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after second pair: %v", err)
	}
	if cfg2.ReportIntervalMinutes != 9 {
		t.Fatalf("updated ReportIntervalMinutes = %d, want 9", cfg2.ReportIntervalMinutes)
	}
	if len(cfg2.MonitoredUsers) != 1 || cfg2.MonitoredUsers[0].DeviceID != "dev-two" || cfg2.MonitoredUsers[0].AccountID != curUser.Uid {
		t.Fatalf("unexpected MonitoredUsers after dedup: %+v", cfg2.MonitoredUsers)
	}
}

func TestRunInstallBridges(t *testing.T) {
	root := t.TempDir()
	if err := runInstallBridges([]string{"-root", root}); err != nil {
		t.Fatalf("runInstallBridges: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/systemd/system/phonemon-agentd.service")); err != nil {
		t.Fatalf("expected systemd unit installed under root: %v", err)
	}
	if err := runInstallBridges([]string{"unexpected-arg"}); err == nil {
		t.Fatalf("expected error for positional argument")
	}
}

func TestRunStatusRealUnixSocket(t *testing.T) {
	serveOne := func(t *testing.T, payload any) string {
		t.Helper()
		sock := filepath.Join(t.TempDir(), "activity.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatalf("listen unix: %v", err)
		}
		t.Cleanup(func() {
			// Ignore close error during test teardown.
			_ = ln.Close()
		})
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer func() {
				// Ignore close error after writing mock status payload.
				_ = conn.Close()
			}()
			// Ignore write error if the status client already disconnected.
			_ = json.NewEncoder(conn).Encode(payload)
		}()
		return sock
	}

	monitoredSock := serveOne(t, store.LocalActivitySummary{
		DeviceID:          "pc-child",
		TotalScreenOnMs:   180_000,
		TotalForegroundMs: 120_000,
		AppTotals: []store.LocalAppTotal{
			{PackageName: "firefox", AppLabel: "Firefox", DurationMs: 120_000},
		},
	})
	if err := runStatus([]string{"-socket", monitoredSock}); err != nil {
		t.Fatalf("runStatus(monitored): %v", err)
	}

	unmonitoredSock := serveOne(t, map[string]string{"status": "unmonitored"})
	if err := runStatus([]string{"-socket", unmonitoredSock}); err != nil {
		t.Fatalf("runStatus(unmonitored): %v", err)
	}

	if err := runStatus([]string{"extra"}); err == nil {
		t.Fatalf("expected error for positional argument")
	}
}
