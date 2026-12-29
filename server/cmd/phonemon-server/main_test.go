package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func mapGetenv(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}
}

func TestParseConfigDefaultsFailClosed(t *testing.T) {
	cfg, err := parseConfig(nil, mapGetenv(nil), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig returned error: %v", err)
	}
	if cfg.listenAddr != "127.0.0.1:8080" {
		t.Fatalf("expected default listen 127.0.0.1:8080, got %q", cfg.listenAddr)
	}
	if cfg.dbPath != "./phonemon.db" {
		t.Fatalf("expected default db ./phonemon.db, got %q", cfg.dbPath)
	}
	if cfg.ingestPrefix != "/ingest/v1" {
		t.Fatalf("expected default ingest-prefix /ingest/v1, got %q", cfg.ingestPrefix)
	}
	if cfg.certHeader != "X-Client-Cert-CN" {
		t.Fatalf("expected default cert-header X-Client-Cert-CN, got %q", cfg.certHeader)
	}
	if !cfg.requireCertHeader {
		t.Fatalf("expected require-cert-header to default to true")
	}
	if !cfg.requireDeviceSig {
		t.Fatalf("expected require-device-sig to default to true")
	}
}

func TestParseConfigEnvAndFlagPrecedence(t *testing.T) {
	env := map[string]string{
		"PHONEMON_LISTEN":              "127.0.0.1:9090",
		"PHONEMON_DB":                  "/tmp/env.db",
		"PHONEMON_INGEST_PREFIX":       "/env/v1",
		"PHONEMON_CERT_HEADER":         "X-Env-Cert",
		"PHONEMON_REQUIRE_CERT_HEADER": "false",
		"PHONEMON_REQUIRE_DEVICE_SIG":  "false",
	}

	cfg, err := parseConfig(nil, mapGetenv(env), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig with env returned error: %v", err)
	}
	if cfg.listenAddr != "127.0.0.1:9090" ||
		cfg.dbPath != "/tmp/env.db" ||
		cfg.ingestPrefix != "/env/v1" ||
		cfg.certHeader != "X-Env-Cert" ||
		cfg.requireCertHeader ||
		cfg.requireDeviceSig {
		t.Fatalf("unexpected env config: %+v", cfg)
	}

	cfg, err = parseConfig([]string{
		"-listen", "127.0.0.1:9191",
		"-require-cert-header=true",
		"-require-device-sig=true",
	}, mapGetenv(env), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig with flag override returned error: %v", err)
	}
	if cfg.listenAddr != "127.0.0.1:9191" || !cfg.requireCertHeader || !cfg.requireDeviceSig {
		t.Fatalf("expected flags to override env, got %+v", cfg)
	}
}

func TestParseConfigRejectsInvalidBoolEnv(t *testing.T) {
	for _, key := range []string{"PHONEMON_REQUIRE_CERT_HEADER", "PHONEMON_REQUIRE_DEVICE_SIG"} {
		for _, bad := range []string{"", "yes", "no", "notabool", "2"} {
			_, err := parseConfig(nil, mapGetenv(map[string]string{
				key: bad,
			}), io.Discard)
			if err == nil {
				t.Fatalf("expected error for %s=%q", key, bad)
			}
			var uErr usageError
			if !errors.As(err, &uErr) {
				t.Fatalf("expected usageError for %s=%q, got %T: %v", key, bad, err, err)
			}
		}
	}
}

func TestParseConfigRejectsInvalidFlagValue(t *testing.T) {
	_, err := parseConfig([]string{"-require-device-sig=notabool"}, mapGetenv(nil), io.Discard)
	if err == nil {
		t.Fatalf("expected error for invalid -require-device-sig flag")
	}
	var uErr usageError
	if !errors.As(err, &uErr) {
		t.Fatalf("expected usageError, got %T: %v", err, err)
	}
}

func TestParseConfigHelpFlag(t *testing.T) {
	var out bytes.Buffer
	_, err := parseConfig([]string{"-help"}, mapGetenv(nil), &out)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp, got %v", err)
	}
	var uErr usageError
	if errors.As(err, &uErr) {
		t.Fatalf("expected -help not to wrap flag.ErrHelp in usageError")
	}
	if out.Len() == 0 {
		t.Fatalf("expected usage text to be written for -help")
	}
}

func TestParseConfigRejectsStrayPositionalArgs(t *testing.T) {
	_, err := parseConfig([]string{"-listen", "127.0.0.1:8080", "extra-arg"}, mapGetenv(nil), io.Discard)
	if err == nil {
		t.Fatalf("expected error for stray positional argument")
	}
	var uErr usageError
	if !errors.As(err, &uErr) {
		t.Fatalf("expected usageError, got %T: %v", err, err)
	}
}

func TestRunGracefulStartupAndShutdown(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "run.db")
	sigCh := make(chan os.Signal, 2)
	readyCh := make(chan string, 1)
	doneCh := make(chan error, 1)

	go func() {
		doneCh <- runWithReady([]string{
			"-listen", "127.0.0.1:0",
			"-db", dbPath,
		}, mapGetenv(nil), sigCh, readyCh)
	}()

	select {
	case addr := <-readyCh:
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			t.Fatalf("dial listening server %s: %v", addr, err)
		}
		if cerr := conn.Close(); cerr != nil {
			t.Fatalf("close probe connection: %v", cerr)
		}
	case err := <-doneCh:
		t.Fatalf("runWithReady exited before ready: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatalf("server did not become ready")
	}

	sigCh <- syscall.SIGINT

	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("run returned error on graceful shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("server did not stop after SIGINT")
	}
}

func TestRunSecondSignalForcesShutdown(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "force.db")
	sigCh := make(chan os.Signal, 2)
	readyCh := make(chan string, 1)
	doneCh := make(chan error, 1)

	go func() {
		doneCh <- runWithReady([]string{
			"-listen", "127.0.0.1:0",
			"-db", dbPath,
		}, mapGetenv(nil), sigCh, readyCh)
	}()

	var addr string
	select {
	case addr = <-readyCh:
	case err := <-doneCh:
		t.Fatalf("runWithReady exited before ready: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatalf("server did not become ready")
	}

	// Hold an active connection with an incomplete HTTP request so Shutdown blocks
	// until the second signal triggers srv.Close.
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatalf("dial server %s: %v", addr, err)
	}
	defer func() {
		// Server forced close may have closed the peer already.
		_ = conn.Close()
	}()
	if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: localhost\r\n")); err != nil {
		t.Fatalf("write partial request: %v", err)
	}

	sigCh <- syscall.SIGINT

	// Wait until Shutdown closes the listener before sending the second signal.
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(2 * time.Second)
	for {
		probe, dialErr := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if dialErr != nil {
			break
		}
		if cerr := probe.Close(); cerr != nil {
			t.Fatalf("close probe connection: %v", cerr)
		}
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatalf("listener stayed open after first signal")
		}
	}

	sigCh <- syscall.SIGTERM

	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("runWithReady returned error on forced shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("server did not stop immediately after second signal")
	}
}

func TestRunReturnsErrorOnListenFailure(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen occupied port: %v", err)
	}
	defer func() {
		if cerr := occupied.Close(); cerr != nil {
			t.Errorf("close occupied listener: %v", cerr)
		}
	}()

	dbPath := filepath.Join(t.TempDir(), "fail.db")
	sigCh := make(chan os.Signal, 1)

	err = run([]string{
		"-listen", occupied.Addr().String(),
		"-db", dbPath,
	}, mapGetenv(nil), sigCh)
	if err == nil {
		t.Fatalf("expected listen error when address is already in use")
	}
}

func TestFinishShutdownErrorClosesServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{Handler: http.NotFoundHandler()}
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ln)
	}()

	err = finishShutdownError(srv, context.DeadlineExceeded)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected error wrapping DeadlineExceeded, got %v", err)
	}

	select {
	case serveErr := <-serveDone:
		if !errors.Is(serveErr, http.ErrServerClosed) {
			t.Fatalf("expected ErrServerClosed after finishShutdownError, got %v", serveErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("server did not close after finishShutdownError")
	}
}

func TestParseConfigValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "empty listen", args: []string{"-listen", "   "}},
		{name: "invalid listen no port", args: []string{"-listen", "127.0.0.1"}},
		{name: "empty db", args: []string{"-db", ""}},
		{name: "empty cert-header when required", args: []string{"-require-cert-header=true", "-cert-header", "  "}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var errOut bytes.Buffer
			_, err := parseConfig(tc.args, mapGetenv(nil), &errOut)
			if err == nil {
				t.Fatalf("expected usageError, got nil")
			}
			var uErr usageError
			if !errors.As(err, &uErr) {
				t.Fatalf("expected usageError, got %T (%v)", err, err)
			}
			if uErr.Error() == "" {
				t.Fatalf("expected non-empty usageError.Error()")
			}
			if uErr.Unwrap() == nil {
				t.Fatalf("expected non-nil usageError.Unwrap()")
			}
		})
	}

	// Empty cert-header is allowed when require-cert-header is false.
	var errOut bytes.Buffer
	cfg, err := parseConfig([]string{"-require-cert-header=false", "-cert-header", ""}, mapGetenv(nil), &errOut)
	if err != nil {
		t.Fatalf("expected valid config when cert-header is optional, got %v", err)
	}
	if cfg.certHeader != "" || cfg.requireCertHeader {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestParseConfigTrustedProxies(t *testing.T) {
	cfg, err := parseConfig(nil, mapGetenv(map[string]string{
		"PHONEMON_TRUSTED_PROXIES": "127.0.0.1, 100.64.0.1/32, ::1, 10.0.0.5/8",
	}), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig with PHONEMON_TRUSTED_PROXIES failed: %v", err)
	}
	if len(cfg.trustedProxies) != 4 {
		t.Fatalf("expected 4 trusted proxy prefixes, got %d: %v", len(cfg.trustedProxies), cfg.trustedProxies)
	}
	if cfg.trustedProxies[0].String() != "127.0.0.1/32" || cfg.trustedProxies[3].String() != "10.0.0.0/8" {
		t.Fatalf("unexpected parsed prefixes: %v", cfg.trustedProxies)
	}

	// Flag overrides env.
	cfg, err = parseConfig([]string{"-trusted-proxies", "127.0.0.1/32"}, mapGetenv(map[string]string{
		"PHONEMON_TRUSTED_PROXIES": "10.0.0.1/32,10.0.0.2/32",
	}), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig with -trusted-proxies failed: %v", err)
	}
	if len(cfg.trustedProxies) != 1 || cfg.trustedProxies[0].String() != "127.0.0.1/32" {
		t.Fatalf("expected flag to override env, got %v", cfg.trustedProxies)
	}

	// Malformed entries must fail with usageError.
	for _, bad := range []string{"not-an-ip", "127.0.0.1/33", "127.0.0.1,", ",127.0.0.1", "::ffff:10.0.0.0/64", "::ffff:10.0.0.1/0", "::ffff:127.0.0.1/95"} {
		_, err := parseConfig([]string{"-trusted-proxies", bad}, mapGetenv(nil), io.Discard)
		if err == nil {
			t.Fatalf("expected error for -trusted-proxies=%q", bad)
		}
		var uErr usageError
		if !errors.As(err, &uErr) {
			t.Fatalf("expected usageError for %q, got %T: %v", bad, err, err)
		}
	}

	// Valid IPv4-mapped IPv6 prefixes (/96 and longer) unmap to IPv4 prefixes.
	cfg, err = parseConfig([]string{"-trusted-proxies", "::ffff:10.0.0.5/104,::ffff:0.0.0.0/96"}, mapGetenv(nil), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig with valid IPv4-mapped prefixes failed: %v", err)
	}
	if len(cfg.trustedProxies) != 2 || cfg.trustedProxies[0].String() != "10.0.0.0/8" || cfg.trustedProxies[1].String() != "0.0.0.0/0" {
		t.Fatalf("unexpected unmapped prefixes: %v", cfg.trustedProxies)
	}
}

func TestEnvOrDefaultPreservesExplicitEmptyValue(t *testing.T) {
	if got := envOrDefault(mapGetenv(nil), "PHONEMON_LISTEN", "127.0.0.1:8080"); got != "127.0.0.1:8080" {
		t.Fatalf("unset env = %q, want fallback", got)
	}
	if got := envOrDefault(mapGetenv(map[string]string{"PHONEMON_LISTEN": ""}), "PHONEMON_LISTEN", "127.0.0.1:8080"); got != "" {
		t.Fatalf("empty env = %q, want empty string", got)
	}

	_, err := parseConfig(nil, mapGetenv(map[string]string{"PHONEMON_LISTEN": ""}), io.Discard)
	if err == nil {
		t.Fatalf("expected usageError when PHONEMON_LISTEN is explicitly empty")
	}
	var uErr usageError
	if !errors.As(err, &uErr) {
		t.Fatalf("expected usageError, got %T: %v", err, err)
	}

	cfg, err := parseConfig(nil, mapGetenv(map[string]string{
		"PHONEMON_REQUIRE_CERT_HEADER": "false",
		"PHONEMON_CERT_HEADER":         "",
	}), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig with optional empty PHONEMON_CERT_HEADER failed: %v", err)
	}
	if cfg.certHeader != "" {
		t.Fatalf("certHeader = %q, want empty string", cfg.certHeader)
	}
}

func TestParseConfigVersionFlag(t *testing.T) {
	cfg, err := parseConfig([]string{"-version"}, mapGetenv(map[string]string{
		"PHONEMON_LISTEN": "not-valid",
	}), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig -version returned error: %v", err)
	}
	if !cfg.showVersion {
		t.Fatalf("expected showVersion to be true")
	}
}

func TestParseConfigAPKDir(t *testing.T) {
	cfg, err := parseConfig(nil, mapGetenv(map[string]string{
		"PHONEMON_APK_DIR": " /var/lib/phonemon/apks ",
	}), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig with PHONEMON_APK_DIR failed: %v", err)
	}
	if cfg.apkDir != "/var/lib/phonemon/apks" {
		t.Fatalf("expected apkDir /var/lib/phonemon/apks, got %q", cfg.apkDir)
	}

	cfg, err = parseConfig([]string{"-apk-dir", "/srv/apks"}, mapGetenv(map[string]string{
		"PHONEMON_APK_DIR": "/var/lib/phonemon/apks",
	}), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig with -apk-dir failed: %v", err)
	}
	if cfg.apkDir != "/srv/apks" {
		t.Fatalf("expected flag to override env, got %q", cfg.apkDir)
	}
}

func TestParseConfigNonLoopbackRequiresTrustedProxies(t *testing.T) {
	loopbackAddrs := []string{
		"127.0.0.1:8080",
		"[::1]:8080",
		"localhost:8080",
		"LOCALHOST:8080",
		"[::ffff:127.0.0.1]:8080",
	}
	for _, addr := range loopbackAddrs {
		t.Run("loopback_allowed_"+addr, func(t *testing.T) {
			cfg, err := parseConfig([]string{"-listen", addr}, mapGetenv(nil), io.Discard)
			if err != nil {
				t.Fatalf("expected loopback %q to succeed without trusted-proxies, got %v", addr, err)
			}
			if cfg.listenAddr != addr {
				t.Fatalf("listenAddr = %q, want %q", cfg.listenAddr, addr)
			}
		})
	}

	nonLoopbackAddrs := []string{
		"0.0.0.0:8080",
		":8080",
		"[::]:8080",
		"192.168.1.10:8080",
		"example.com:8080",
	}
	for _, addr := range nonLoopbackAddrs {
		t.Run("non_loopback_rejected_"+addr, func(t *testing.T) {
			_, err := parseConfig([]string{"-listen", addr, "-require-cert-header=true"}, mapGetenv(nil), io.Discard)
			if err == nil {
				t.Fatalf("expected error for non-loopback %q without trusted-proxies", addr)
			}
			var uErr usageError
			if !errors.As(err, &uErr) {
				t.Fatalf("expected usageError for %q, got %T: %v", addr, err, err)
			}
		})

		t.Run("non_loopback_allowed_with_trusted_proxies_"+addr, func(t *testing.T) {
			cfg, err := parseConfig([]string{
				"-listen", addr,
				"-require-cert-header=true",
				"-trusted-proxies", "127.0.0.1/32",
			}, mapGetenv(nil), io.Discard)
			if err != nil {
				t.Fatalf("expected non-loopback %q with trusted-proxies to succeed, got %v", addr, err)
			}
			if len(cfg.trustedProxies) != 1 {
				t.Fatalf("expected 1 trusted proxy, got %d", len(cfg.trustedProxies))
			}
		})

		t.Run("non_loopback_allowed_without_require_cert_header_"+addr, func(t *testing.T) {
			cfg, err := parseConfig([]string{
				"-listen", addr,
				"-require-cert-header=false",
			}, mapGetenv(nil), io.Discard)
			if err != nil {
				t.Fatalf("expected non-loopback %q with require-cert-header=false to succeed, got %v", addr, err)
			}
			if cfg.requireCertHeader {
				t.Fatalf("expected requireCertHeader to be false")
			}
		})
	}
}
