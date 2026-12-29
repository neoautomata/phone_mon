// Command phonemon-server runs the PhoneMon ingest API and local dashboard.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"phone_mon/server/internal/httpapi"
	"phone_mon/server/internal/storage"
	"phone_mon/server/internal/version"
	"phone_mon/server/internal/web"
)

type usageError struct {
	err error
}

func (e usageError) Error() string {
	return e.err.Error()
}

func (e usageError) Unwrap() error {
	return e.err
}

type serverConfig struct {
	showVersion       bool
	listenAddr        string
	dbPath            string
	ingestPrefix      string
	certHeader        string
	requireCertHeader bool
	requireDeviceSig  bool
	trustedProxies    []netip.Prefix
	apkDir            string
	updatesDir        string
}

func main() {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigCh)

	err := run(os.Args[1:], os.LookupEnv, sigCh)
	if err == nil {
		return
	}
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	var uErr usageError
	if errors.As(err, &uErr) {
		log.Printf("invalid arguments: %v", err)
		os.Exit(2)
	}
	log.Printf("server exited with error: %v", err)
	os.Exit(1)
}

func parseConfig(args []string, getenv func(string) (string, bool), errOut io.Writer) (serverConfig, error) {
	requireDefault, err := envBoolOrDefault(getenv, "PHONEMON_REQUIRE_CERT_HEADER", true)
	if err != nil {
		return serverConfig{}, usageError{err: err}
	}
	requireSigDefault, err := envBoolOrDefault(getenv, "PHONEMON_REQUIRE_DEVICE_SIG", true)
	if err != nil {
		return serverConfig{}, usageError{err: err}
	}

	fs := flag.NewFlagSet("phonemon-server", flag.ContinueOnError)
	fs.SetOutput(errOut)

	var cfg serverConfig
	var rawTrustedProxies string
	fs.BoolVar(&cfg.showVersion, "version", false, "Print the server build version and exit")
	fs.StringVar(&cfg.listenAddr, "listen", envOrDefault(getenv, "PHONEMON_LISTEN", "127.0.0.1:8080"), "Listen address for HTTP requests")
	fs.StringVar(&cfg.dbPath, "db", envOrDefault(getenv, "PHONEMON_DB", "./phonemon.db"), "Path to the SQLite database file")
	fs.StringVar(&cfg.ingestPrefix, "ingest-prefix", envOrDefault(getenv, "PHONEMON_INGEST_PREFIX", "/ingest/v1"), "URL prefix for report ingest routes")
	fs.StringVar(&cfg.certHeader, "cert-header", envOrDefault(getenv, "PHONEMON_CERT_HEADER", "X-Client-Cert-CN"), "Header name for the client certificate CN or DN")
	fs.BoolVar(&cfg.requireCertHeader, "require-cert-header", requireDefault, "Reject ingest requests that omit the client certificate header")
	fs.BoolVar(&cfg.requireDeviceSig, "require-device-sig", requireSigDefault, "Reject report uploads that lack a valid paired device signature")
	fs.StringVar(&rawTrustedProxies, "trusted-proxies", envOrDefault(getenv, "PHONEMON_TRUSTED_PROXIES", ""), "Comma-separated trusted proxy IP addresses or CIDRs")
	fs.StringVar(&cfg.apkDir, "apk-dir", envOrDefault(getenv, "PHONEMON_APK_DIR", ""), "Optional directory containing Android APK updates")
	fs.StringVar(&cfg.updatesDir, "updates-dir", envOrDefault(getenv, "PHONEMON_UPDATES_DIR", ""), "Optional root directory containing per-platform client updates")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return serverConfig{}, err
		}
		return serverConfig{}, usageError{err: err}
	}
	if fs.NArg() > 0 {
		return serverConfig{}, usageError{err: fmt.Errorf("unexpected positional arguments: %s", strings.Join(fs.Args(), " "))}
	}
	if cfg.showVersion {
		return cfg, nil
	}
	cfg.listenAddr = strings.TrimSpace(cfg.listenAddr)
	if cfg.listenAddr == "" {
		return serverConfig{}, usageError{err: errors.New("listen address must not be empty")}
	}
	listenHost, _, err := net.SplitHostPort(cfg.listenAddr)
	if err != nil {
		return serverConfig{}, usageError{err: fmt.Errorf("listen address must use host:port format: %w", err)}
	}
	cfg.dbPath = strings.TrimSpace(cfg.dbPath)
	if cfg.dbPath == "" {
		return serverConfig{}, usageError{err: errors.New("db path must not be empty")}
	}
	cfg.certHeader = strings.TrimSpace(cfg.certHeader)
	if cfg.requireCertHeader && cfg.certHeader == "" {
		return serverConfig{}, usageError{err: errors.New("cert-header must not be empty when require-cert-header is true")}
	}
	trustedProxies, err := parseTrustedProxies(rawTrustedProxies)
	if err != nil {
		return serverConfig{}, usageError{err: err}
	}
	if cfg.requireCertHeader && len(trustedProxies) == 0 && !isLoopbackListenHost(listenHost) {
		return serverConfig{}, usageError{err: errors.New("non-loopback listen address requires trusted-proxies when require-cert-header is true")}
	}
	cfg.trustedProxies = trustedProxies
	cfg.apkDir = strings.TrimSpace(cfg.apkDir)
	cfg.updatesDir = strings.TrimSpace(cfg.updatesDir)
	return cfg, nil
}

func isLoopbackListenHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	prefixes := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		item := strings.TrimSpace(part)
		if item == "" {
			return nil, errors.New("trusted-proxies contains an empty entry")
		}
		if strings.Contains(item, "/") {
			prefix, err := netip.ParsePrefix(item)
			if err != nil {
				return nil, fmt.Errorf("trusted-proxies entry %q is invalid: %w", item, err)
			}
			addr := prefix.Addr()
			if addr.Is4In6() {
				if prefix.Bits() < 96 {
					return nil, fmt.Errorf("trusted-proxies entry %q has an IPv4-mapped prefix shorter than /96", item)
				}
				unmapped := addr.Unmap()
				prefix = netip.PrefixFrom(unmapped, prefix.Bits()-96)
			}
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(item)
		if err != nil {
			return nil, fmt.Errorf("trusted-proxies entry %q is invalid: %w", item, err)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}

func run(args []string, getenv func(string) (string, bool), sigCh <-chan os.Signal) error {
	return runWithReady(args, getenv, sigCh, nil)
}

func runWithReady(args []string, getenv func(string) (string, bool), sigCh <-chan os.Signal, readyCh chan<- string) error {
	cfg, err := parseConfig(args, getenv, os.Stderr)
	if err != nil {
		return err
	}
	if cfg.showVersion {
		fmt.Println(version.String())
		return nil
	}

	store, err := storage.OpenSQLite(cfg.dbPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() {
		if cerr := store.Close(); cerr != nil {
			log.Printf("close database failed: %v", cerr)
		}
	}()

	ln, err := net.Listen("tcp", cfg.listenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.listenAddr, err)
	}

	handler := httpapi.NewHandler(httpapi.Config{
		Store:             store,
		StaticFS:          web.StaticFS(),
		IngestPrefix:      cfg.ingestPrefix,
		ClientCertHeader:  cfg.certHeader,
		RequireCertHeader: cfg.requireCertHeader,
		RequireDeviceSig:  cfg.requireDeviceSig,
		TrustedProxies:    cfg.trustedProxies,
		APKDir:            cfg.apkDir,
		UpdatesDir:        cfg.updatesDir,
		Version:           version.String(),
	})

	srv := &http.Server{
		Addr:              cfg.listenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("PhoneMon server %s listening on %s (ingest prefix: %s)", version.String(), ln.Addr().String(), cfg.ingestPrefix)
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	if readyCh != nil {
		readyCh <- ln.Addr().String()
	}

	var secondSigCh <-chan os.Signal
	select {
	case sig, ok := <-sigCh:
		if ok {
			log.Printf("received signal %s, stopping server", sig)
			secondSigCh = sigCh
		}
	case serveErr := <-errCh:
		if serveErr != nil {
			return fmt.Errorf("serve HTTP: %w", serveErr)
		}
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	shutdownErrCh := make(chan error, 1)
	go func() {
		shutdownErrCh <- srv.Shutdown(ctx)
	}()

	select {
	case shutdownErr := <-shutdownErrCh:
		if shutdownErr != nil {
			return finishShutdownError(srv, shutdownErr)
		}
	case sig, ok := <-secondSigCh:
		if ok {
			log.Printf("received second signal %s, closing server immediately", sig)
			if closeErr := srv.Close(); closeErr != nil {
				return fmt.Errorf("close server: %w", closeErr)
			}
			// Drain shutdownErrCh after forced close. Shutdown returns ErrServerClosed or context error.
			if shutdownErr := <-shutdownErrCh; shutdownErr != nil && !errors.Is(shutdownErr, http.ErrServerClosed) {
				log.Printf("server shutdown after forced close: %v", shutdownErr)
			}
		} else {
			if shutdownErr := <-shutdownErrCh; shutdownErr != nil {
				return finishShutdownError(srv, shutdownErr)
			}
		}
	}

	return nil
}

// Force-close active connections so handlers cannot hit the closed SQLite store.
func finishShutdownError(srv *http.Server, shutdownErr error) error {
	if closeErr := srv.Close(); closeErr != nil {
		return fmt.Errorf("stop server: %w", errors.Join(shutdownErr, closeErr))
	}
	return fmt.Errorf("stop server: %w", shutdownErr)
}

func envOrDefault(getenv func(string) (string, bool), key, fallback string) string {
	if v, ok := getenv(key); ok {
		return v
	}
	return fallback
}

func envBoolOrDefault(getenv func(string) (string, bool), key string, fallback bool) (bool, error) {
	v, ok := getenv(key)
	if !ok {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean value: %w", key, err)
	}
	return parsed, nil
}
