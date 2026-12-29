//go:build windows

// Command phonemon-winservice runs the Windows SYSTEM service (PhoneMonService)
// and provides administrator pairing commands.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/localui"
	"phone_mon/desktop/internal/store"
	"phone_mon/desktop/internal/syncclient"
	"phone_mon/desktop/internal/updater"
	"phone_mon/desktop/internal/version"
	"phone_mon/desktop/internal/win/ipc"
	"phone_mon/desktop/internal/win/mediahelper"
	"phone_mon/desktop/internal/win/service"
	"phone_mon/desktop/internal/win/tpm"
	"phone_mon/desktop/internal/win/uihelper"
)

const (
	defaultCfgPath  = `C:\ProgramData\PhoneMon\config.json`
	defaultStateDir = `C:\ProgramData\PhoneMon`
)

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
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "pair":
			if err := runPair(os.Args[2:]); err != nil {
				writeStderr("Error: %v\n", err)
				var ue usageError
				if errors.As(err, &ue) || errors.Is(err, flag.ErrHelp) {
					os.Exit(2)
				}
				os.Exit(1)
			}
			return
		case "version":
			if len(os.Args) > 2 {
				writeStderr("Error: version accepts no arguments.\n")
				os.Exit(2)
			}
			fmt.Println(version.String())
			return
		case "update":
			if err := runUpdate(os.Args[2:]); err != nil {
				writeStderr("Error: %v\n", err)
				var ue usageError
				if errors.As(err, &ue) || errors.Is(err, flag.ErrHelp) {
					os.Exit(2)
				}
				os.Exit(1)
			}
			return
		case "ui-helper":
			if len(os.Args) > 2 {
				writeStderr("Error: ui-helper accepts no arguments.\n")
				os.Exit(2)
			}
			if err := uihelper.Run(context.Background(), os.Stdout); err != nil {
				writeStderr("Error: %v\n", err)
				os.Exit(1)
			}
			return
		case "media-helper":
			if len(os.Args) > 2 {
				writeStderr("Error: media-helper accepts no arguments.\n")
				os.Exit(2)
			}
			if err := mediahelper.Run(context.Background(), os.Stdout); err != nil {
				writeStderr("Error: %v\n", err)
				os.Exit(1)
			}
			return
		case "status":
			if len(os.Args) > 2 {
				writeStderr("Error: status accepts no arguments.\n")
				os.Exit(2)
			}
			if err := runStatus(); err != nil {
				writeStderr("Error: %v\n", err)
				os.Exit(1)
			}
			return
		case "ui":
			if len(os.Args) > 2 {
				writeStderr("Error: ui accepts no arguments.\n")
				os.Exit(2)
			}
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			err := localui.RunUI(ctx, ipc.ControlClient{})
			stop()
			if err != nil {
				writeStderr("Error: %v\n", err)
				os.Exit(1)
			}
			return
		case "tray":
			if len(os.Args) > 2 {
				writeStderr("Error: tray accepts no arguments.\n")
				os.Exit(2)
			}
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			err := localui.RunTray(ctx, ipc.ControlClient{})
			stop()
			if err != nil {
				writeStderr("Error: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}

	cfgPath := flag.String("config", defaultCfgPath, "Path to PhoneMon Windows config JSON")
	showVersion := flag.Bool("version", false, "Print the service build version and exit")
	flag.Parse()
	if flag.NArg() > 0 {
		writeStderr("Error: phonemon-winservice accepts no positional arguments.\n")
		os.Exit(2)
	}
	if *showVersion {
		fmt.Println(version.String())
		return
	}
	if err := service.Run(*cfgPath); err != nil {
		writeStderr("PhoneMonService error: %v\n", err)
		os.Exit(1)
	}
}

func runPair(args []string) error {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultCfgPath, "Path to PhoneMon config JSON")
	stateDir := fs.String("state-dir", defaultStateDir, "SYSTEM-protected state directory")
	username := fs.String("user", "", "Windows username to monitor")
	deviceID := fs.String("device-id", "", "PhoneMon device_id for this user")
	deviceLabel := fs.String("label", "", "Display label for this device")
	ingestURL := fs.String("url", "", "HTTPS ingest URL")
	token := fs.String("token", "", "One-time pairing token")
	pairURI := fs.String("pair-uri", "", "Full phonemon://pair?... URI")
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
	if *interval < config.MinReportIntervalMinutes || *interval > config.MaxReportIntervalMinutes {
		return usageError{msg: fmt.Sprintf("interval must be between %d and %d", config.MinReportIntervalMinutes, config.MaxReportIntervalMinutes)}
	}
	usr, err := user.Lookup(*username)
	if err != nil {
		return fmt.Errorf("lookup Windows user %q: %w", *username, err)
	}
	switch strings.ToUpper(usr.Uid) {
	case "S-1-5-18", "S-1-5-19", "S-1-5-20":
		return fmt.Errorf("cannot pair built-in system account %s", usr.Uid)
	}
	if *deviceLabel == "" {
		host := "windows"
		if h, err := os.Hostname(); err == nil && h != "" {
			host = h
		}
		*deviceLabel = fmt.Sprintf("%s (%s)", host, *username)
	}

	// Load and validate the updated config before calling Pair so invalid inputs
	// never consume a one-time pairing token.
	hasExistingCfg := true
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("load existing config %s: %w", *cfgPath, err)
		}
		hasExistingCfg = false
		cfg = config.Config{
			IngestURL:             *ingestURL,
			ClientCertPEM:         *certPEM,
			ClientKeyPEM:          *keyPEM,
			CustomCAPEM:           *caPEM,
			ReportIntervalMinutes: *interval,
			StateDir:              *stateDir,
		}
	} else {
		if visited["state-dir"] && !strings.EqualFold(filepath.Clean(cfg.StateDir), filepath.Clean(*stateDir)) {
			return fmt.Errorf("state-dir %q does not match existing config state_dir %q", *stateDir, cfg.StateDir)
		}
		applyExplicitPairFlags(&cfg, visited, pairURIHasInterval, *ingestURL, *certPEM, *keyPEM, *caPEM, *interval, 0)
	}

	entry := config.MonitoredUser{
		Username:    usr.Username,
		AccountID:   usr.Uid, // On Windows, os/user.User.Uid holds the account SID string.
		DeviceID:    *deviceID,
		DeviceLabel: *deviceLabel,
	}
	filtered := make([]config.MonitoredUser, 0, len(cfg.MonitoredUsers)+1)
	for _, existing := range cfg.MonitoredUsers {
		if existing.AccountID == usr.Uid || existing.DeviceID == *deviceID {
			continue
		}
		filtered = append(filtered, existing)
	}
	cfg.MonitoredUsers = append(filtered, entry)
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate config: %w", err)
	}

	client, err := syncclient.New(syncclient.Options{
		IngestURL:     cfg.IngestURL,
		ClientCertPEM: cfg.ClientCertPEM,
		ClientKeyPEM:  cfg.ClientKeyPEM,
		CustomCAPEM:   cfg.CustomCAPEM,
		AppVersion:    version.String(),
		Platform:      "windows",
	})
	if err != nil {
		return err
	}

	signer, err := tpm.LoadOrCreateSigner(cfg.StateDir, *deviceID)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resp, err := client.Pair(ctx, *deviceID, *deviceLabel, *token, signer)
	if err != nil {
		return fmt.Errorf("pair device: %w", err)
	}

	if hasExistingCfg {
		applyExplicitPairFlags(&cfg, visited, pairURIHasInterval, *ingestURL, *certPEM, *keyPEM, *caPEM, *interval, resp.ReportIntervalMinutes)
	} else if !visited["interval"] && !pairURIHasInterval && resp.ReportIntervalMinutes >= config.MinReportIntervalMinutes && resp.ReportIntervalMinutes <= config.MaxReportIntervalMinutes {
		cfg.ReportIntervalMinutes = resp.ReportIntervalMinutes
	}
	if err := config.Save(*cfgPath, cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	fmt.Printf("Paired Windows user %s (SID %s) as device %s (key %s, hardware_backed=%v).\n",
		usr.Username, usr.Uid, *deviceID, resp.KeyFingerprint, resp.HardwareBacked)
	return nil
}

func applyExplicitPairFlags(
	cfg *config.Config,
	visited map[string]bool,
	pairURIHasInterval bool,
	ingestURL, certPEM, keyPEM, caPEM string,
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
	if visited["interval"] || pairURIHasInterval {
		cfg.ReportIntervalMinutes = interval
	} else if respInterval >= config.MinReportIntervalMinutes && respInterval <= config.MaxReportIntervalMinutes {
		cfg.ReportIntervalMinutes = respInterval
	}
}

func runUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultCfgPath, "Path to PhoneMon config JSON")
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
		AppVersion:    version.String(),
		Platform:      "windows",
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	var auth updater.Auth
	if len(cfg.MonitoredUsers) > 0 {
		devID := cfg.MonitoredUsers[0].DeviceID
		var signer crypto.Signer
		signer, err = tpm.LoadOrCreateSigner(cfg.StateDir, devID)
		if err != nil {
			return fmt.Errorf("load signer: %w", err)
		}
		st, err := store.Open(filepath.Join(cfg.StateDir, "phonemon-agent.db"))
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
		fmt.Printf("PhoneMon Windows service is up to date (%s).\n", version.String())
		return nil
	}

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	installDir := filepath.Dir(exePath)
	if err := updater.Apply(ctx, client, manifest, installDir, auth, true); err != nil {
		return err
	}
	fmt.Printf("Updated PhoneMon Windows binaries to %s. Restart PhoneMonService to load the new binary.\n", manifest.Version)
	return nil
}

func runStatus() error {
	sum, err := ipc.QueryActivity()
	if err != nil {
		return err
	}
	fmt.Printf("Device: %s\n", sum.DeviceID)
	fmt.Printf("Last 7 days screen time: %dm\n", sum.TotalScreenOnMs/60_000)
	for _, app := range sum.AppTotals {
		fmt.Printf("  %-24s %dm\n", app.AppLabel, app.DurationMs/60_000)
	}
	return nil
}
