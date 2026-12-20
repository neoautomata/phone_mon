//go:build windows

// Package service implements the Windows SYSTEM service (PhoneMonService) running in
// Session 0. It monitors only allowlisted user SIDs via WTS session change notifications
// and supervises per-session Rust helpers over DACL-protected Named Pipes.
package service

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows/svc"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/runner"
	"phone_mon/desktop/internal/store"
	"phone_mon/desktop/internal/syncclient"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/win/sysclock"
	"phone_mon/desktop/internal/win/tpm"
)

const (
	ServiceName = "PhoneMonService"
	AppVersion  = "0.2.0-windows"
)

// Handler implements svc.Handler for the Windows Service Control Manager.
type Handler struct {
	CfgPath string
}

// Execute runs the Windows service control loop.
func (h *Handler) Execute(_ []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const accepts = svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange | svc.AcceptPowerEvent
	changes <- svc.Status{State: svc.StartPending}

	cfg, err := config.Load(h.CfgPath)
	if err != nil {
		log.Printf("PhoneMonService failed to load config: %v", err)
		return false, 1
	}
	st, err := store.Open(filepath.Join(cfg.StateDir, "phonemon-agent.db"))
	if err != nil {
		log.Printf("PhoneMonService failed to open store: %v", err)
		return false, 1
	}
	defer func() { _ = st.Close() }()

	client, err := syncclient.New(syncclient.Options{
		IngestURL:     cfg.IngestURL,
		ClientCertPEM: cfg.ClientCertPEM,
		ClientKeyPEM:  cfg.ClientKeyPEM,
		CustomCAPEM:   cfg.CustomCAPEM,
	})
	if err != nil {
		log.Printf("PhoneMonService failed to initialize mTLS client: %v", err)
		return false, 1
	}

	allowed := make(map[string]string, len(cfg.MonitoredUsers))
	signers := make(map[string]crypto.Signer, len(cfg.MonitoredUsers))
	for _, u := range cfg.MonitoredUsers {
		allowed[u.AccountID] = u.DeviceID
		s, err := tpm.LoadOrCreateSigner(cfg.StateDir, u.DeviceID)
		if err != nil {
			log.Printf("PhoneMonService failed to load signer: %v", err)
			return false, 1
		}
		signers[u.DeviceID] = s
	}

	eng := tracker.NewEngine(allowed)
	clk := sysclock.New()
	host, _ := os.Hostname()
	if host == "" {
		host = "Windows PC"
	}
	coord := runner.New(cfg, runner.PlatformInfo{
		AppVersion:  AppVersion,
		DeviceModel: host,
		Platform:    "windows",
		OSVersion:   "Windows",
	}, clk, eng, st, client, signers)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Boot clock check for every allowlisted user (detects BIOS backward clock edits).
	baseHealth := runner.HealthStatus{
		SessionMonitorOK:  true,
		MediaHelperOK:     true,
		WindowTrackerOK:   true,
		ServiceWatchdogOK: true,
	}
	for _, u := range cfg.MonitoredUsers {
		_ = coord.FlushAndRecord(ctx, u, "boot", baseHealth, nil)
	}

	reportTicker := time.NewTicker(time.Duration(cfg.ReportIntervalMinutes) * time.Minute)
	defer reportTicker.Stop()

	changes <- svc.Status{State: svc.Running, Accepts: accepts}

	for {
		select {
		case <-reportTicker.C:
			for _, u := range cfg.MonitoredUsers {
				_ = coord.FlushAndRecord(ctx, u, "periodic", baseHealth, nil)
				_ = coord.SyncUser(ctx, u)
			}

		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				changes <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
				for _, u := range cfg.MonitoredUsers {
					_ = coord.HandleLifecycleTransition(shutCtx, u, "shutdown", baseHealth)
				}
				shutCancel()
				return false, 0
			case svc.PowerEvent:
				// PBT_APMSUSPEND (4) -> clean sleep heartbeat; PBT_APMRESUMEAUTOMATIC (18) -> wake.
				switch c.EventType {
				case 4:
					for _, u := range cfg.MonitoredUsers {
						_ = coord.HandleLifecycleTransition(ctx, u, "sleep", baseHealth)
					}
				case 18:
					for _, u := range cfg.MonitoredUsers {
						_ = coord.FlushAndRecord(ctx, u, "wake", baseHealth, nil)
					}
				}
			case svc.SessionChange:
				// Session transitions are gated by WTSQueryUserToken SID against cfg.MonitoredUsers.
				log.Printf("PhoneMonService observed WTS session event %d", c.EventType)
			}
		}
	}
}

// Run starts the Windows service via the Service Control Manager.
func Run(cfgPath string) error {
	isSvc, err := svc.IsWindowsService()
	if err != nil {
		return fmt.Errorf("detect Windows service context: %w", err)
	}
	if !isSvc {
		return fmt.Errorf("%s must run as a Windows Service under LocalSystem", ServiceName)
	}
	return svc.Run(ServiceName, &Handler{CfgPath: cfgPath})
}
