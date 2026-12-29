package runner

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/store"
	"phone_mon/desktop/internal/syncclient"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/updater"
	"phone_mon/desktop/internal/win/classify"
	"phone_mon/desktop/internal/win/mediahelper"
	"phone_mon/desktop/internal/win/netwatch"
	"phone_mon/desktop/internal/win/uihelper"
)

// TestDesktopToLiveServerEndToEnd spawns a real phonemon-server binary behind an mTLS
// reverse proxy and drives the real desktop syncclient, SQLite store, tracker.Engine,
// runner.Coordinator, Windows telemetry producers, and updater against it.
func TestDesktopToLiveServerEndToEnd(t *testing.T) {
	serverDir, err := filepath.Abs(filepath.Join("..", "..", "..", "server"))
	if err != nil {
		t.Fatalf("resolve server dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(serverDir, "go.mod")); err != nil {
		// Skip when running the desktop module standalone without the sibling server module.
		t.Skipf("server module not found at %s: %v", serverDir, err)
	}

	tmpDir := t.TempDir()
	serverBin := filepath.Join(tmpDir, "phonemon-server")
	buildCmd := exec.Command("go", "build", "-o", serverBin, "./cmd/phonemon-server")
	buildCmd.Dir = serverDir
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build phonemon-server: %v\n%s", err, string(out))
	}

	// Seed an updates directory with a test windows-amd64 release for live updater verification.
	updatesDir := filepath.Join(tmpDir, "updates")
	winUpdateDir := filepath.Join(updatesDir, "windows-amd64")
	if err := os.MkdirAll(winUpdateDir, 0o700); err != nil {
		t.Fatalf("mkdir updates dir: %v", err)
	}
	fakeServicePayload := []byte("fake-windows-service-binary-for-e2e")
	if err := os.WriteFile(filepath.Join(winUpdateDir, "phonemon-winservice.exe"), fakeServicePayload, 0o600); err != nil {
		t.Fatalf("write fake update binary: %v", err)
	}
	const releaseVersion = "2026.12.29_1200-abc1234"
	wantPayloadSHA := sha256.Sum256(fakeServicePayload)
	manifestJSON := fmt.Sprintf(
		`{"version":%q,"target":"windows-amd64","artifacts":[{"name":"phonemon-winservice.exe","filename":"phonemon-winservice.exe","sha256":%q}]}`,
		releaseVersion,
		hex.EncodeToString(wantPayloadSHA[:]),
	)
	if err := os.WriteFile(filepath.Join(winUpdateDir, "latest.json"), []byte(manifestJSON), 0o600); err != nil {
		t.Fatalf("write latest.json: %v", err)
	}

	// Pick a free loopback port and start the real phonemon-server process.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick free port: %v", err)
	}
	listenAddr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close probe listener: %v", err)
	}

	serverCtx, stopServer := context.WithCancel(context.Background())
	defer stopServer()

	var serverLogs bytes.Buffer
	srvCmd := exec.CommandContext(
		serverCtx,
		serverBin,
		"-listen", listenAddr,
		"-db", filepath.Join(tmpDir, "server.db"),
		"-updates-dir", updatesDir,
		"-require-cert-header=true",
		"-require-device-sig=true",
	)
	srvCmd.Stdout = &serverLogs
	srvCmd.Stderr = &serverLogs
	if err := srvCmd.Start(); err != nil {
		t.Fatalf("start phonemon-server: %v", err)
	}
	t.Cleanup(func() {
		stopServer()
		// Ignore wait error because stopServer terminates the child process with SIGKILL.
		_ = srvCmd.Wait()
	})

	backendBase := "http://" + listenAddr
	waitForHealthz(t, backendBase+"/healthz", &serverLogs)

	// Start a real mTLS reverse proxy in front of /ingest/v1/ forwarding X-Client-Cert-CN.
	caCert, caKey, caPEM := generateTestCA(t)
	serverTLSCert := generateTestLeaf(t, caCert, caKey, "localhost", []net.IP{net.ParseIP("127.0.0.1")}, true)
	clientCertPEM, clientKeyPEM := generateTestLeafPEM(t, caCert, caKey, "win-kid-e2e")

	caPool := x509.NewCertPool()
	caPool.AddCert(caCert)

	backendURL, err := url.Parse(backendBase)
	if err != nil {
		t.Fatalf("parse backend URL: %v", err)
	}
	revProxy := httputil.NewSingleHostReverseProxy(backendURL)
	mtlsProxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/ingest/v1/") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "client cert required", http.StatusUnauthorized)
			return
		}
		r.Header.Set("X-Client-Cert-CN", r.TLS.PeerCertificates[0].Subject.CommonName)
		revProxy.ServeHTTP(w, r)
	}))
	mtlsProxy.TLS = &tls.Config{
		Certificates: []tls.Certificate{serverTLSCert},
		ClientCAs:    caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	}
	mtlsProxy.StartTLS()
	defer mtlsProxy.Close()

	caPath := filepath.Join(tmpDir, "ca.pem")
	clientCertPath := filepath.Join(tmpDir, "client.crt")
	clientKeyPath := filepath.Join(tmpDir, "client.key")
	for path, data := range map[string][]byte{
		caPath:         caPEM,
		clientCertPath: clientCertPEM,
		clientKeyPath:  clientKeyPEM,
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	// 1. Start pairing on the live server's admin API.
	pairToken := startPairingOnServer(t, backendBase)

	// 2. Construct the real desktop syncclient, store, signer, tracker, and coordinator.
	const (
		sid      = "S-1-5-21-1000-1001"
		deviceID = "win-kid-e2e"
		label    = "Family PC (kid)"
	)
	client, err := syncclient.New(syncclient.Options{
		IngestURL:     mtlsProxy.URL + "/ingest/v1",
		ClientCertPEM: clientCertPath,
		ClientKeyPEM:  clientKeyPath,
		CustomCAPEM:   caPath,
		AppVersion:    "2026.12.28_0001",
		Platform:      "windows",
	})
	if err != nil {
		t.Fatalf("syncclient.New: %v", err)
	}
	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pairResp, err := client.Pair(ctx, deviceID, label, pairToken, signer)
	if err != nil {
		t.Fatalf("client.Pair against live server: %v\nserver logs:\n%s", err, serverLogs.String())
	}
	if pairResp.Status != "paired" || pairResp.KeyFingerprint == "" {
		t.Fatalf("unexpected pair response: %+v", pairResp)
	}

	st, err := store.Open(filepath.Join(tmpDir, "agent.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("st.Close: %v", closeErr)
		}
	})

	user := config.MonitoredUser{
		Username:    "kid",
		AccountID:   sid,
		DeviceID:    deviceID,
		DeviceLabel: label,
	}
	cfg := config.Config{
		IngestURL:             mtlsProxy.URL + "/ingest/v1",
		ClientCertPEM:         clientCertPath,
		ClientKeyPEM:          clientKeyPath,
		CustomCAPEM:           caPath,
		ReportIntervalMinutes: 1,
		StateDir:              tmpDir,
		MonitoredUsers:        []config.MonitoredUser{user},
	}

	// Use real wall-clock timestamps within the server's 5-minute clock-skew window.
	nowMs := time.Now().UnixMilli()
	startMs := nowMs - 60_000
	clk := &fakeClock{wallMs: startMs, bootMs: 500_000, bootID: "win-boot-e2e"}
	eng := tracker.NewEngine(map[string]string{sid: deviceID})
	coord := New(cfg, PlatformInfo{
		AppVersion:  "2026.12.28_0001",
		DeviceModel: "FAMILY-PC",
		Platform:    "windows",
		OSVersion:   "Windows",
	}, clk, eng, st, client, map[string]crypto.Signer{deviceID: signer})

	// 3. Feed real Windows producers into tracker.Engine.
	uihelper.ApplyEvent(sid, uihelper.Event{
		Type:     "focus",
		TSMs:     startMs,
		ExePath:  `C:\Program Files\Google\Chrome\Application\chrome.exe`,
		PipAppID: "win.vlc.exe",
		PipLabel: "VLC",
		IdleMs:   200,
	}, eng, startMs)

	audioOut := classify.AudioOutput(`SWD\MMDEVAPI\{0.0.0.00000000}.{1111}\BTHENUM`, classify.FormFactorHeadphones)
	prevMedia := mediahelper.ApplyEvent(sid, false, mediahelper.Event{
		Type:        "media",
		TSMs:        startMs,
		Playing:     true,
		SourceApp:   "SpotifyAB.SpotifyMusic_zpdnekdrzrea0!Spotify",
		Title:       "Song",
		Artist:      "Band",
		AudioOutput: audioOut,
	}, eng, startMs, "")

	hsSnap := netwatch.Evaluate(true, []netwatch.AdapterInfo{{
		Description: "Microsoft Wi-Fi Direct Virtual Adapter #2",
		IPv4Addrs:   []string{"192.168.137.1"},
		Up:          true,
	}})
	eng.SetHotspot(sid, hsSnap.HotspotActive, hsSnap.HotspotSource, startMs)

	clk.wallMs = startMs + 20_000
	clk.bootMs += 20_000
	mediahelper.ApplyEvent(sid, false, mediahelper.Event{Type: "media", TSMs: clk.wallMs, Playing: false}, eng, clk.wallMs, prevMedia)
	eng.SetHotspot(sid, false, "", clk.wallMs)

	// 4. Flush every desktop lifecycle heartbeat source and sync to live phonemon-server.
	health := HealthStatus{
		SessionMonitorOK:  true,
		MediaHelperOK:     true,
		WindowTrackerOK:   true,
		ServiceWatchdogOK: true,
	}
	sources := []string{"boot", "user_login", "periodic", "lock", "unlock", "sleep", "wake", "update", "user_logout", "shutdown"}
	for i, src := range sources {
		clk.wallMs = startMs + 25_000 + int64(i)*2_000
		clk.bootMs += 2_000
		if err := coord.FlushAndRecord(ctx, user, src, health, nil); err != nil {
			t.Fatalf("FlushAndRecord(%q): %v", src, err)
		}
	}

	clk.wallMs = time.Now().UnixMilli()
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser against live server: %v\nserver logs:\n%s", err, serverLogs.String())
	}

	// 5. Verify timeline on live server contains all Windows telemetry and zero tamper events.
	tl := queryTimelineFromServer(t, backendBase, deviceID, startMs-60_000, clk.wallMs+60_000)
	if tl.TotalHeartbeats != len(sources) {
		t.Fatalf("timeline total_heartbeats = %d, want %d", tl.TotalHeartbeats, len(sources))
	}
	if tl.TotalScreenOnMs <= 0 || tl.TotalHotspotMs <= 0 || tl.AliveBuckets == 0 {
		t.Fatalf("expected non-zero screen/hotspot/alive metrics, got %+v", tl)
	}
	if !hasPackage(tl.AppTotals, "win.chrome.exe") {
		t.Fatalf("expected win.chrome.exe in app_totals, got %+v", tl.AppTotals)
	}
	if !hasPipPackage(tl.PipTotals, "win.vlc.exe") {
		t.Fatalf("expected win.vlc.exe in pip_totals, got %+v", tl.PipTotals)
	}
	if !hasMediaPackage(tl.MediaSessions, "win.spotify.exe") {
		t.Fatalf("expected win.spotify.exe in media_sessions, got %+v", tl.MediaSessions)
	}

	tamperEvents := queryTamperFromServer(t, backendBase, deviceID)
	if len(tamperEvents) != 0 {
		t.Fatalf("expected 0 tamper/quarantine events on live server, got %+v", tamperEvents)
	}

	// 6. Verify signed client auto-update discovery against the live server.
	manifest, available, err := updater.CheckLatest(ctx, client, "windows-amd64", "2026.01.01_0000", updater.Auth{
		DeviceID: deviceID,
		Signer:   signer,
		NextSeq:  st.NextSeq,
	})
	if err != nil {
		t.Fatalf("updater.CheckLatest against live server: %v", err)
	}
	if !available || manifest.Version != releaseVersion || len(manifest.Artifacts) != 1 {
		t.Fatalf("unexpected update manifest: available=%v manifest=%+v", available, manifest)
	}
	if manifest.Artifacts[0].SHA256 != hex.EncodeToString(wantPayloadSHA[:]) {
		t.Fatalf("update artifact sha256 = %s, want %x", manifest.Artifacts[0].SHA256, wantPayloadSHA)
	}
}

func waitForHealthz(t *testing.T, url string, logs *bytes.Buffer) {
	t.Helper()
	cli := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := cli.Get(url)
		if err == nil {
			if closeErr := resp.Body.Close(); closeErr != nil {
				t.Errorf("close healthz body: %v", closeErr)
			}
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("phonemon-server did not become healthy at %s\nlogs:\n%s", url, logs.String())
}

func startPairingOnServer(t *testing.T, backendBase string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, backendBase+"/api/v1/pairing/start", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatalf("new pairing/start request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", backendBase)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/v1/pairing/start: %v", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close pairing/start body: %v", closeErr)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/pairing/start returned %d", resp.StatusCode)
	}
	var body struct {
		PairingToken string `json:"pairing_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode pairing_token: %v", err)
	}
	if body.PairingToken == "" {
		t.Fatalf("empty pairing_token from server")
	}
	return body.PairingToken
}

type timelinePackageTotal struct {
	PackageName string `json:"package_name"`
	DurationMs  int64  `json:"duration_ms"`
}

type timelinePipTotal struct {
	PipPackage string `json:"pip_package"`
	DurationMs int64  `json:"duration_ms"`
}

type timelineMediaSession struct {
	PackageName string `json:"package_name"`
	StartMs     int64  `json:"start_ms"`
	EndMs       int64  `json:"end_ms"`
}

type liveTimelineResp struct {
	TotalScreenOnMs int64                  `json:"total_screen_on_ms"`
	TotalHotspotMs  int64                  `json:"total_hotspot_ms"`
	TotalHeartbeats int                    `json:"total_heartbeats"`
	AliveBuckets    int                    `json:"alive_buckets"`
	AppTotals       []timelinePackageTotal `json:"app_totals"`
	PipTotals       []timelinePipTotal     `json:"pip_totals"`
	MediaSessions   []timelineMediaSession `json:"media_sessions"`
}

func queryTimelineFromServer(t *testing.T, backendBase, deviceID string, startMs, endMs int64) liveTimelineResp {
	t.Helper()
	resp, err := http.Get(fmt.Sprintf("%s/api/v1/timeline?device_id=%s&start_ms=%d&end_ms=%d&bucket_minutes=5", backendBase, url.QueryEscape(deviceID), startMs, endMs))
	if err != nil {
		t.Fatalf("GET /api/v1/timeline: %v", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close pairing/start body: %v", closeErr)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/timeline returned %d", resp.StatusCode)
	}
	var out liveTimelineResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode timeline: %v", err)
	}
	return out
}

func queryTamperFromServer(t *testing.T, backendBase, deviceID string) []map[string]any {
	t.Helper()
	resp, err := http.Get(fmt.Sprintf("%s/api/v1/tamper?device_id=%s&limit=50", backendBase, url.QueryEscape(deviceID)))
	if err != nil {
		t.Fatalf("GET /api/v1/tamper: %v", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close pairing/start body: %v", closeErr)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/tamper returned %d", resp.StatusCode)
	}
	var out struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode tamper events: %v", err)
	}
	return out.Events
}

func hasPackage(totals []timelinePackageTotal, pkg string) bool {
	for _, item := range totals {
		if item.PackageName == pkg && item.DurationMs > 0 {
			return true
		}
	}
	return false
}

func hasPipPackage(totals []timelinePipTotal, pkg string) bool {
	for _, item := range totals {
		if item.PipPackage == pkg && item.DurationMs > 0 {
			return true
		}
	}
	return false
}

func hasMediaPackage(sessions []timelineMediaSession, pkg string) bool {
	for _, item := range sessions {
		if item.PackageName == pkg && item.EndMs > item.StartMs {
			return true
		}
	}
	return false
}

func generateTestCA(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "PhoneMon E2E Test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	return cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func generateTestLeaf(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, cn string, ips []net.IP, isServer bool) tls.Certificate {
	t.Helper()
	certPEM, keyPEM := generateTestLeafPEMWithSAN(t, ca, caKey, cn, ips, isServer)
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}
	return tlsCert
}

func generateTestLeafPEM(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, cn string) ([]byte, []byte) {
	t.Helper()
	return generateTestLeafPEMWithSAN(t, ca, caKey, cn, nil, false)
}

func generateTestLeafPEMWithSAN(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, cn string, ips []net.IP, isServer bool) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	extUsage := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	if isServer {
		extUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     []string{cn},
		IPAddresses:  ips,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  extUsage,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create leaf cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal leaf key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}
