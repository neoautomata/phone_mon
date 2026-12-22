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
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/runner"
	"phone_mon/desktop/internal/store"
	"phone_mon/desktop/internal/syncclient"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/updater"
	"phone_mon/desktop/internal/version"
	"phone_mon/desktop/internal/win/eventlog"
	"phone_mon/desktop/internal/win/ipc"
	"phone_mon/desktop/internal/win/netwatch"
	"phone_mon/desktop/internal/win/sysclock"
	"phone_mon/desktop/internal/win/tpm"
)

const (
	ServiceName = "PhoneMonService"

	wtsConsoleConnect    = 1
	wtsConsoleDisconnect = 2
	wtsRemoteConnect     = 3
	wtsRemoteDisconnect  = 4
	wtsSessionLogon      = 5
	wtsSessionLogoff     = 6
	wtsSessionLock       = 7
	wtsSessionUnlock     = 8
)

// wtsSessionNotification matches the Win32 WTSSESSION_NOTIFICATION structure.
type wtsSessionNotification struct {
	Size      uint32
	SessionID uint32
}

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
	defer func() {
		// Ignore store close errors during service shutdown.
		_ = st.Close()
	}()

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
	host := "Windows PC"
	if name, err := os.Hostname(); err == nil && name != "" {
		host = name
	}
	coord := runner.New(cfg, runner.PlatformInfo{
		AppVersion:  version.String(),
		DeviceModel: host,
		Platform:    "windows",
		OSVersion:   "Windows",
	}, clk, eng, st, client, signers)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if exePath, exeErr := os.Executable(); exeErr == nil {
		updater.CleanupOldBinaries(filepath.Dir(exePath))
	}

	updateRestartCh := make(chan string, 1)
	if !cfg.AutoUpdateDisabled {
		go runWinAutoUpdateLoop(ctx, cfg, st, client, signers, updateRestartCh)
	}

	sup := newSessionSupervisor(eng, clk)
	defer sup.StopAll()

	healthForUser := func(accountID string) runner.HealthStatus {
		nowMs := clk.WallNowMs()
		return runner.HealthStatus{
			SessionMonitorOK:  true,
			MediaHelperOK:     sup.IsMediaHelperHealthy(accountID, nowMs),
			WindowTrackerOK:   sup.IsWindowTrackerHealthy(accountID, nowMs),
			ServiceWatchdogOK: true,
		}
	}

	// Serve read-only 7-day activity summaries over a SID-authenticated Named Pipe.
	go func() {
		if pipeErr := ipc.ServeActivityPipe(ctx, func(qCtx context.Context, sidStr string) (store.LocalActivitySummary, bool, error) {
			u, ok := cfg.FindByAccountID(sidStr)
			if !ok {
				return store.LocalActivitySummary{}, false, nil
			}
			sum, err := st.QueryLocalActivity7d(qCtx, u.DeviceID, clk.WallNowMs())
			if err != nil {
				return store.LocalActivitySummary{}, false, err
			}
			return sum, true, nil
		}); pipeErr != nil && ctx.Err() == nil {
			log.Printf("PhoneMonService activity pipe failed: %v", pipeErr)
		}
	}()

	allowedSIDs := make(map[string]bool, len(cfg.MonitoredUsers))
	for _, u := range cfg.MonitoredUsers {
		allowedSIDs[u.AccountID] = true
	}

	// Track active monitored sessions and discover any already-logged-in monitored users at startup.
	activeSessions := make(map[string]bool)
	sessionToAccount := make(map[uint32]string)
	startMs := clk.WallNowMs()
	for _, sessID := range enumerateActiveSessions() {
		sid, sidErr := sessionUserSID(sessID)
		if sidErr != nil {
			continue
		}
		if u, monitored := cfg.FindByAccountID(sid); monitored {
			activeSessions[u.AccountID] = true
			sessionToAccount[sessID] = u.AccountID
			eng.SetScreenActive(u.AccountID, true, startMs)
			sup.StartSession(ctx, sessID, u.AccountID, u.DeviceID)
		}
	}

	// Run a boot clock check for each allowlisted user to detect backward BIOS clock edits.
	for _, u := range cfg.MonitoredUsers {
		if err := coord.FlushAndRecord(ctx, u, "boot", healthForUser(u.AccountID), nil); err != nil {
			log.Printf("PhoneMonService boot flush %s failed: %v", u.DeviceID, err)
		}
	}

	reportTicker := time.NewTicker(time.Duration(cfg.ReportIntervalMinutes) * time.Minute)
	defer reportTicker.Stop()

	auditTicker := time.NewTicker(30 * time.Second)
	defer auditTicker.Stop()
	last4616PollMs := clk.WallNowMs()

	changes <- svc.Status{State: svc.Running, Accepts: accepts}

	for {
		select {
		case <-auditTicker.C:
			nowMs := clk.WallNowMs()
			netSnap := netwatch.Poll()
			for _, u := range cfg.MonitoredUsers {
				if !activeSessions[u.AccountID] {
					continue
				}
				eng.SetHotspot(u.AccountID, netSnap.HotspotActive, netSnap.HotspotSource, nowMs)
				for _, alert := range netSnap.VPNAlerts {
					sup.RecordAlert(u.DeviceID, alert)
				}
			}
			if alerts := eventlog.Poll4616(last4616PollMs, allowedSIDs); len(alerts) > 0 {
				for _, u := range cfg.MonitoredUsers {
					for _, alert := range alerts {
						sup.RecordAlert(u.DeviceID, alert)
					}
				}
			}
			last4616PollMs = nowMs

		case newVer := <-updateRestartCh:
			log.Printf("PhoneMonService updated to %s; exiting for SCM restart", newVer)
			changes <- svc.Status{State: svc.StopPending}
			return false, 1

		case <-reportTicker.C:
			for _, u := range cfg.MonitoredUsers {
				if !activeSessions[u.AccountID] {
					// Skip periodic heartbeats while the user stays logged out.
					continue
				}
				alerts := sup.DrainAlerts(u.DeviceID)
				if err := coord.FlushAndRecord(ctx, u, "periodic", healthForUser(u.AccountID), alerts); err != nil {
					log.Printf("PhoneMonService flush %s failed: %v", u.DeviceID, err)
					continue
				}
				if err := coord.SyncUser(ctx, u); err != nil {
					log.Printf("PhoneMonService sync %s failed: %v", u.DeviceID, err)
				}
			}

		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				changes <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				sup.StopAll()
				shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
				for _, u := range cfg.MonitoredUsers {
					if err := coord.HandleLifecycleTransition(shutCtx, u, "shutdown", healthForUser(u.AccountID)); err != nil {
						log.Printf("PhoneMonService shutdown heartbeat %s failed: %v", u.DeviceID, err)
					}
				}
				shutCancel()
				return false, 0
			case svc.PowerEvent:
				// PBT_APMSUSPEND (4) records a sleep heartbeat. PBT_APMRESUMEAUTOMATIC (18) records wake.
				switch c.EventType {
				case 4:
					for _, u := range cfg.MonitoredUsers {
						if err := coord.HandleLifecycleTransition(ctx, u, "sleep", healthForUser(u.AccountID)); err != nil {
							log.Printf("PhoneMonService sleep heartbeat %s failed: %v", u.DeviceID, err)
						}
					}
				case 18:
					for _, u := range cfg.MonitoredUsers {
						if err := coord.FlushAndRecord(ctx, u, "wake", healthForUser(u.AccountID), nil); err != nil {
							log.Printf("PhoneMonService wake heartbeat %s failed: %v", u.DeviceID, err)
						}
					}
				}
			case svc.SessionChange:
				handleSessionChange(ctx, c, cfg, eng, coord, clk, sup, healthForUser, activeSessions, sessionToAccount)
			}
		}
	}
}

func handleSessionChange(
	ctx context.Context,
	c svc.ChangeRequest,
	cfg config.Config,
	eng *tracker.Engine,
	coord *runner.Coordinator,
	clk sysclock.Clock,
	sup *sessionSupervisor,
	healthForUser func(accountID string) runner.HealthStatus,
	activeSessions map[string]bool,
	sessionToAccount map[uint32]string,
) {
	sessionID, ok := extractSessionID(c.EventData)
	if !ok {
		log.Printf("PhoneMonService observed WTS session event %d without session ID", c.EventType)
		return
	}

	nowMs := clk.WallNowMs()
	accountID, known := sessionToAccount[sessionID]
	if !known {
		if sid, err := sessionUserSID(sessionID); err == nil {
			if u, monitored := cfg.FindByAccountID(sid); monitored {
				accountID = u.AccountID
				sessionToAccount[sessionID] = accountID
				known = true
			}
		}
	}
	if !known {
		// Ignore session events for unmonitored accounts to protect privacy.
		return
	}
	u, monitored := cfg.FindByAccountID(accountID)
	if !monitored {
		delete(sessionToAccount, sessionID)
		delete(activeSessions, accountID)
		return
	}

	switch c.EventType {
	case wtsSessionLogon, wtsConsoleConnect, wtsRemoteConnect, wtsSessionUnlock:
		activeSessions[accountID] = true
		sup.SetSessionLocked(accountID, false)
		eng.SetScreenActive(accountID, true, nowMs)
		sup.StartSession(ctx, sessionID, accountID, u.DeviceID)
	case wtsSessionLock, wtsConsoleDisconnect, wtsRemoteDisconnect:
		sup.SetSessionLocked(accountID, true)
		eng.SetScreenActive(accountID, false, nowMs)
	case wtsSessionLogoff:
		sup.StopSession(sessionID)
		delete(sessionToAccount, sessionID)
		activeSessions[accountID] = false
		eng.SetScreenActive(accountID, false, nowMs)
		if err := coord.HandleLifecycleTransition(ctx, u, "user_logout", healthForUser(accountID)); err != nil {
			log.Printf("PhoneMonService logout heartbeat %s failed: %v", u.DeviceID, err)
		}
	}
}

func extractSessionID(eventData uintptr) (uint32, bool) {
	if eventData == 0 {
		return 0, false
	}
	//nolint:govet // SCM passes a pointer to WTSSESSION_NOTIFICATION in EventData.
	notif := (*wtsSessionNotification)(unsafe.Pointer(eventData))
	return notif.SessionID, true
}

func sessionUserSID(sessionID uint32) (string, error) {
	var token windows.Token
	if err := windows.WTSQueryUserToken(sessionID, &token); err != nil {
		return "", err
	}
	defer func() {
		// Ignore token close error after reading the user SID.
		_ = token.Close()
	}()
	tu, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return tu.User.Sid.String(), nil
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

func runWinAutoUpdateLoop(
	ctx context.Context,
	cfg config.Config,
	st *store.Store,
	client *syncclient.Client,
	signers map[string]crypto.Signer,
	restartCh chan<- string,
) {
	check := func() bool {
		exePath, err := os.Executable()
		if err != nil {
			log.Printf("PhoneMonService auto-update: resolve executable: %v", err)
			return false
		}
		installDir := filepath.Dir(exePath)

		var auth updater.Auth
		if len(cfg.MonitoredUsers) > 0 {
			devID := cfg.MonitoredUsers[0].DeviceID
			if signer := signers[devID]; signer != nil {
				auth = updater.Auth{
					DeviceID: devID,
					Signer:   signer,
					NextSeq:  st.NextSeq,
				}
			}
		}

		checkCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()

		manifest, available, err := updater.CheckLatest(checkCtx, client, updater.CurrentTarget(), version.String(), auth)
		if err != nil {
			log.Printf("PhoneMonService auto-update check failed: %v", err)
			return false
		}
		if !available {
			return false
		}

		log.Printf("PhoneMonService auto-update: downloading %s (%s)", manifest.Version, manifest.Target)
		if err := updater.Apply(checkCtx, client, manifest, installDir, auth, true); err != nil {
			log.Printf("PhoneMonService auto-update apply failed: %v", err)
			return false
		}
		select {
		case restartCh <- manifest.Version:
		default:
		}
		return true
	}

	initialTimer := time.NewTimer(2 * time.Minute)
	defer initialTimer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-initialTimer.C:
		if check() {
			return
		}
	}

	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if check() {
				return
			}
		}
	}
}
