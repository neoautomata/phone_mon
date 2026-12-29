//go:build linux

// Command phonemonctl manages Linux desktop pairing, bridge installation, and local
// 7-day read-only activity inspection.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/linux/bridges"
	"phone_mon/desktop/internal/linux/daemon"
	"phone_mon/desktop/internal/linux/ipc"
	"phone_mon/desktop/internal/linux/tpm"
	"phone_mon/desktop/internal/localui"
	"phone_mon/desktop/internal/store"
	"phone_mon/desktop/internal/syncclient"
	"phone_mon/desktop/internal/updater"
	"phone_mon/desktop/internal/version"
)

var validDeviceIDRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

type usageError struct {
	msg string
}

func (e usageError) Error() string {
	return e.msg
}

func writeStderr(format string, args ...any) {
	// Ignore stderr write errors because the process exits after reporting.
	_, _ = fmt.Fprintf(os.Stderr, format, args...)
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]

	var err error
	switch sub {
	case "pair":
		err = runPair(args)
	case "install-bridges":
		err = runInstallBridges(args)
	case "status":
		err = runStatus(args)
	case "ui":
		err = runUI(args)
	case "tray":
		err = runTray(args)
	case "update":
		err = runUpdate(args)
	case "version", "-version", "--version":
		if len(args) > 0 {
			err = usageError{msg: "version accepts no arguments"}
		} else {
			fmt.Println(version.String())
		}
	default:
		printUsage()
		os.Exit(2)
	}
	if err != nil {
		writeStderr("Error: %v\n", err)
		var ue usageError
		if errors.As(err, &ue) || errors.Is(err, flag.ErrHelp) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func printUsage() {
	writeStderr("Usage: phonemonctl <pair|install-bridges|status|ui|tray|update|version> [flags]\n")
}

func runPair(args []string) error {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	cfgPath := fs.String("config", "/etc/phonemon/config.json", "Path to PhoneMon config JSON")
	stateDir := fs.String("state-dir", "/var/lib/phonemon", "Root-owned state directory")
	username := fs.String("user", "", "Linux username to monitor")
	deviceID := fs.String("device-id", "", "PhoneMon device_id for this user")
	deviceLabel := fs.String("label", "", "Display label for this device")
	ingestURL := fs.String("url", "", "HTTPS ingest URL (for example https://pm.example.com/ingest/v1)")
	token := fs.String("token", "", "One-time pairing token from the dashboard")
	pairURI := fs.String("pair-uri", "", "Full phonemon://pair?... URI from the dashboard")
	certPEM := fs.String("cert-pem", "", "Path to client certificate PEM")
	keyPEM := fs.String("key-pem", "", "Path to client private key PEM")
	caPEM := fs.String("ca-pem", "", "Optional path to custom server CA PEM")
	interval := fs.Int("interval", 15, "Report interval in minutes (1 to 1440)")
	if err := fs.Parse(args); err != nil {
		return usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		return usageError{msg: "pair accepts no positional arguments"}
	}

	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})

	pairURIHasInterval := false
	if *pairURI != "" {
		parsed, err := config.ParsePairingURI(*pairURI)
		if err != nil {
			return err
		}
		if u, err := url.Parse(strings.TrimSpace(*pairURI)); err == nil {
			pairURIHasInterval = strings.TrimSpace(u.Query().Get("interval")) != ""
		}
		if *token == "" {
			*token = parsed.Token
		}
		if *ingestURL == "" {
			*ingestURL = parsed.IngestURL
		}
		if *deviceID == "" {
			*deviceID = parsed.DeviceID
		}
		if *deviceLabel == "" {
			*deviceLabel = parsed.DeviceLabel
		}
		if pairURIHasInterval && !visited["interval"] && parsed.ReportIntervalMinutes >= config.MinReportIntervalMinutes {
			*interval = parsed.ReportIntervalMinutes
		}
	}

	if *username == "" || *deviceID == "" || *ingestURL == "" || *token == "" {
		return usageError{msg: "flags -user, -device-id, -url, and -token (or -pair-uri) are required"}
	}
	if !validDeviceIDRe.MatchString(*deviceID) {
		return usageError{msg: "flag -device-id must match [a-zA-Z0-9._-]{1,64}"}
	}
	if *interval < config.MinReportIntervalMinutes || *interval > config.MaxReportIntervalMinutes {
		return usageError{msg: fmt.Sprintf("flag -interval must be between %d and %d", config.MinReportIntervalMinutes, config.MaxReportIntervalMinutes)}
	}
	usr, err := user.Lookup(*username)
	if err != nil {
		return fmt.Errorf("lookup Linux user %q: %w", *username, err)
	}
	if usr.Uid == "0" {
		return fmt.Errorf("cannot pair root user (UID 0)")
	}
	if *deviceLabel == "" {
		host := "linux"
		if h, err := os.Hostname(); err == nil && h != "" {
			host = h
		}
		*deviceLabel = fmt.Sprintf("%s (%s)", host, *username)
	}

	signer, err := tpm.LoadOrCreateSigner(*stateDir, *deviceID)
	if err != nil {
		return err
	}
	client, err := syncclient.New(syncclient.Options{
		IngestURL:     *ingestURL,
		ClientCertPEM: *certPEM,
		ClientKeyPEM:  *keyPEM,
		CustomCAPEM:   *caPEM,
		AppVersion:    version.String(),
		Platform:      "linux",
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resp, err := client.Pair(ctx, *deviceID, *deviceLabel, *token, signer)
	if err != nil {
		return fmt.Errorf("pair device: %w", err)
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("load existing config %s: %w", *cfgPath, err)
		}
		initialInterval := *interval
		if !visited["interval"] && !pairURIHasInterval && resp.ReportIntervalMinutes >= config.MinReportIntervalMinutes && resp.ReportIntervalMinutes <= config.MaxReportIntervalMinutes {
			initialInterval = resp.ReportIntervalMinutes
		}
		cfg = config.Config{
			IngestURL:             *ingestURL,
			ClientCertPEM:         *certPEM,
			ClientKeyPEM:          *keyPEM,
			CustomCAPEM:           *caPEM,
			ReportIntervalMinutes: initialInterval,
			StateDir:              *stateDir,
		}
	} else {
		applyExplicitPairFlags(&cfg, visited, pairURIHasInterval, *ingestURL, *certPEM, *keyPEM, *caPEM, *stateDir, *interval, resp.ReportIntervalMinutes)
	}
	entry := config.MonitoredUser{
		Username:    usr.Username,
		AccountID:   usr.Uid,
		DeviceID:    *deviceID,
		DeviceLabel: *deviceLabel,
	}
	cfg.MonitoredUsers = upsertMonitoredUser(cfg.MonitoredUsers, entry)
	if err := config.Save(*cfgPath, cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	fmt.Printf("Paired user %s (UID %s) as device %s (key %s, hardware_backed=%v).\n",
		usr.Username, usr.Uid, *deviceID, resp.KeyFingerprint, resp.HardwareBacked)
	return nil
}

func applyExplicitPairFlags(
	cfg *config.Config,
	visited map[string]bool,
	pairURIHasInterval bool,
	ingestURL, certPEM, keyPEM, caPEM, stateDir string,
	interval, respInterval int,
) {
	if visited["url"] {
		cfg.IngestURL = ingestURL
	}
	if visited["cert-pem"] {
		cfg.ClientCertPEM = certPEM
	}
	if visited["key-pem"] {
		cfg.ClientKeyPEM = keyPEM
	}
	if visited["ca-pem"] {
		cfg.CustomCAPEM = caPEM
	}
	if visited["state-dir"] {
		cfg.StateDir = stateDir
	}
	if visited["interval"] || pairURIHasInterval {
		cfg.ReportIntervalMinutes = interval
	} else if respInterval >= config.MinReportIntervalMinutes && respInterval <= config.MaxReportIntervalMinutes {
		cfg.ReportIntervalMinutes = respInterval
	}
}

func upsertMonitoredUser(users []config.MonitoredUser, entry config.MonitoredUser) []config.MonitoredUser {
	filtered := make([]config.MonitoredUser, 0, len(users)+1)
	for _, existing := range users {
		if existing.AccountID == entry.AccountID || existing.DeviceID == entry.DeviceID {
			continue
		}
		filtered = append(filtered, existing)
	}
	return append(filtered, entry)
}

func runInstallBridges(args []string) error {
	fs := flag.NewFlagSet("install-bridges", flag.ContinueOnError)
	rootDir := fs.String("root", "/", "Target root directory")
	if err := fs.Parse(args); err != nil {
		return usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		return usageError{msg: "install-bridges accepts no positional arguments"}
	}
	if err := bridges.InstallAll(*rootDir); err != nil {
		return err
	}
	if *rootDir == "/" {
		if _, err := exec.LookPath("dconf"); err == nil {
			if out, err := exec.Command("dconf", "update").CombinedOutput(); err != nil {
				detail := strings.TrimSpace(string(out))
				if detail != "" {
					return fmt.Errorf("run dconf update: %w: %s", err, detail)
				}
				return fmt.Errorf("run dconf update: %w", err)
			}
		}
	}
	fmt.Println("Installed GNOME Shell extension, dconf locks, KDE Plasma 6 KWin script, and systemd unit.")
	return nil
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	sockPath := fs.String("socket", daemon.ActivitySockPath, "Path to PhoneMon activity Unix socket")
	if err := fs.Parse(args); err != nil {
		return usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		return usageError{msg: "status accepts no positional arguments"}
	}
	conn, err := net.DialTimeout("unix", *sockPath, 3*time.Second)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", *sockPath, err)
	}
	defer func() {
		// Ignore close error after reading the status response.
		_ = conn.Close()
	}()

	var raw map[string]any
	if err := json.NewDecoder(conn).Decode(&raw); err != nil {
		return fmt.Errorf("decode status: %w", err)
	}
	if status, ok := raw["status"].(string); ok && status == "unmonitored" {
		fmt.Println("This user account is not monitored by PhoneMon.")
		return nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("marshal status payload: %w", err)
	}
	var sum store.LocalActivitySummary
	if err := json.Unmarshal(encoded, &sum); err != nil {
		return err
	}
	fmt.Printf("Device: %s (last 7 days)\n", sum.DeviceID)
	fmt.Printf("Screen On: %d min | Foreground: %d min\n", sum.TotalScreenOnMs/60000, sum.TotalForegroundMs/60000)
	for _, app := range sum.AppTotals {
		fmt.Printf("  %-28s %d min\n", app.AppLabel, app.DurationMs/60000)
	}
	return nil
}

func runUI(args []string) error {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	sockPath := fs.String("socket", daemon.ControlSockPath, "Path to PhoneMon control Unix socket")
	if err := fs.Parse(args); err != nil {
		return usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		return usageError{msg: "ui accepts no positional arguments"}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return localui.RunUI(ctx, ipc.ControlClient{SocketPath: *sockPath})
}

func runTray(args []string) error {
	fs := flag.NewFlagSet("tray", flag.ContinueOnError)
	sockPath := fs.String("socket", daemon.ControlSockPath, "Path to PhoneMon control Unix socket")
	if err := fs.Parse(args); err != nil {
		return usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		return usageError{msg: "tray accepts no positional arguments"}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return localui.RunTray(ctx, ipc.ControlClient{SocketPath: *sockPath})
}

func runUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	cfgPath := fs.String("config", "/etc/phonemon/config.json", "Path to PhoneMon config JSON")
	if err := fs.Parse(args); err != nil {
		return usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		return usageError{msg: "update accepts no positional arguments"}
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return fmt.Errorf("load config %s: %w", *cfgPath, err)
	}
	client, err := syncclient.New(syncclient.Options{
		IngestURL:     cfg.IngestURL,
		ClientCertPEM: cfg.ClientCertPEM,
		ClientKeyPEM:  cfg.ClientKeyPEM,
		CustomCAPEM:   cfg.CustomCAPEM,
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	var auth updater.Auth
	var st *store.Store
	if len(cfg.MonitoredUsers) > 0 {
		devID := cfg.MonitoredUsers[0].DeviceID
		var signer crypto.Signer
		signer, err = tpm.LoadOrCreateSigner(cfg.StateDir, devID)
		if err != nil {
			return fmt.Errorf("load signer: %w", err)
		}
		st, err = store.Open(filepath.Join(cfg.StateDir, "phonemon-agent.db"))
		if err != nil {
			return fmt.Errorf("open store: %w", err)
		}
		defer func() {
			// Ignore store close error after update completes.
			_ = st.Close()
		}()
		if err := st.EnsureInitialSeal(ctx, devID, signer); err != nil {
			return fmt.Errorf("ensure initial seal: %w", err)
		}
		auth = updater.Auth{
			DeviceID: devID,
			Signer:   signer,
			NextSeq:  st.NextSeq,
		}
	}

	manifest, available, err := updater.CheckLatest(ctx, client, updater.CurrentTarget(), version.String(), auth)
	if err != nil {
		return err
	}
	if !available {
		fmt.Printf("PhoneMon is up to date (%s).\n", version.String())
		return nil
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	installDir := filepath.Dir(exePath)
	if err := updater.Apply(ctx, client, manifest, installDir, auth, false); err != nil {
		return err
	}
	if err := bridges.InstallAll("/"); err != nil {
		return fmt.Errorf("install updated bridges: %w", err)
	}
	if _, err := exec.LookPath("dconf"); err == nil {
		if out, err := exec.Command("dconf", "update").CombinedOutput(); err != nil {
			detail := strings.TrimSpace(string(out))
			if detail != "" {
				return fmt.Errorf("run dconf update: %w: %s", err, detail)
			}
			return fmt.Errorf("run dconf update: %w", err)
		}
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
			detail := strings.TrimSpace(string(out))
			if detail != "" {
				return fmt.Errorf("reload systemd units: %w: %s", err, detail)
			}
			return fmt.Errorf("reload systemd units: %w", err)
		}
		if out, err := exec.Command("systemctl", "restart", "phonemon-agentd.service").CombinedOutput(); err != nil {
			detail := strings.TrimSpace(string(out))
			if detail != "" {
				return fmt.Errorf("restart phonemon-agentd.service: %w: %s", err, detail)
			}
			return fmt.Errorf("restart phonemon-agentd.service: %w", err)
		}
	}
	fmt.Printf("Updated PhoneMon Linux client to %s.\n", manifest.Version)
	return nil
}
