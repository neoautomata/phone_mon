//go:build windows

// Command phonemon-winservice runs the Windows SYSTEM service (PhoneMonService)
// and provides administrator pairing commands.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/user"
	"time"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/syncclient"
	"phone_mon/desktop/internal/win/service"
	"phone_mon/desktop/internal/win/tpm"
)

const (
	defaultCfgPath  = `C:\ProgramData\PhoneMon\config.json`
	defaultStateDir = `C:\ProgramData\PhoneMon`
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "pair" {
		if err := runPair(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	cfgPath := flag.String("config", defaultCfgPath, "Path to PhoneMon Windows config JSON")
	flag.Parse()
	if err := service.Run(*cfgPath); err != nil {
		fmt.Fprintf(os.Stderr, "PhoneMonService error: %v\n", err)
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
	interval := fs.Int("interval", 15, "Report interval in minutes (15 to 1440)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *pairURI != "" {
		parsed, err := config.ParsePairingURI(*pairURI)
		if err != nil {
			return err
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
		if parsed.ReportIntervalMinutes >= 15 {
			*interval = parsed.ReportIntervalMinutes
		}
	}

	if *username == "" || *deviceID == "" || *ingestURL == "" || *token == "" {
		return fmt.Errorf("flags -user, -device-id, -url, and -token (or -pair-uri) are required")
	}
	usr, err := user.Lookup(*username)
	if err != nil {
		return fmt.Errorf("lookup Windows user %q: %w", *username, err)
	}
	if *deviceLabel == "" {
		host, _ := os.Hostname()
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
		cfg = config.Config{
			IngestURL:             *ingestURL,
			ClientCertPEM:         *certPEM,
			ClientKeyPEM:          *keyPEM,
			CustomCAPEM:           *caPEM,
			ReportIntervalMinutes: *interval,
			StateDir:              *stateDir,
		}
	}
	entry := config.MonitoredUser{
		Username:    usr.Username,
		AccountID:   usr.Uid, // On Windows, os/user.User.Uid is the account SID string.
		DeviceID:    *deviceID,
		DeviceLabel: *deviceLabel,
	}
	updated := false
	for i, existing := range cfg.MonitoredUsers {
		if existing.AccountID == usr.Uid || existing.DeviceID == *deviceID {
			cfg.MonitoredUsers[i] = entry
			updated = true
			break
		}
	}
	if !updated {
		cfg.MonitoredUsers = append(cfg.MonitoredUsers, entry)
	}
	if err := config.Save(*cfgPath, cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	fmt.Printf("Paired Windows user %s (SID %s) as device %s (key %s, hardware_backed=%v).\n",
		usr.Username, usr.Uid, *deviceID, resp.KeyFingerprint, resp.HardwareBacked)
	return nil
}
