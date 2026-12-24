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
	"sync"
	"sync/atomic"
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
		AppVersion:    version.String(),
		Platform:      "windows",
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
	syncInFlight := make(map[string]*atomic.Bool, len(cfg.MonitoredUsers))
	syncPending := make(map[string]*atomic.Bool, len(cfg.MonitoredUsers))
	for _, u := range cfg.MonitoredUsers {
		allowedSIDs[u.AccountID] = true
		syncInFlight[u.DeviceID] = &atomic.Bool{}
		syncPending[u.DeviceID] = &atomic.Bool{}
	}

	var lastReportMu sync.Mutex
	lastReportAt := make(map[string]time.Time, len(cfg.MonitoredUsers))
	nowStart := time.Now()
	for _, u := range cfg.MonitoredUsers {
		lastReportAt[u.DeviceID] = nowStart
	}
	markReportedNow := func(deviceID string) {
		lastReportMu.Lock()
		lastReportAt[deviceID] = time.Now()
		lastReportMu.Unlock()
	}

	intervalWakeCh := make(chan struct{}, 1)
	coord.SetIntervalChangedHook(func(deviceID string, minutes int) {
		log.Printf("PhoneMonService updated report interval for %s to %d min from server", deviceID, minutes)
		select {
		case intervalWakeCh <- struct{}{}:
		default:
		}
	})

	triggerAsyncSync := func(u config.MonitoredUser, reason string) {
		inFlight := syncInFlight[u.DeviceID]
		pending := syncPending[u.DeviceID]
		if inFlight == nil || pending == nil {
			return
		}
		pending.Store(true)
		if !inFlight.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer inFlight.Store(false)
			for pending.Swap(false) {
				syncCtx, syncCancel := context.WithTimeout(ctx, 45*time.Second)
				syncErr := coord.SyncUser(syncCtx, u)
				syncCancel()
				if syncErr != nil && ctx.Err() == nil {
					log.Printf("PhoneMonService %s sync %s failed: %v", reason, u.DeviceID, syncErr)
				}
				if ctx.Err() != nil {
					return
				}
			}
		}()
	}

	triggerLifecycleReport := func(u config.MonitoredUser, source string) {
		go func() {
			evCtx, evCancel := context.WithTimeout(ctx, 15*time.Second)
			defer evCancel()
			alerts := sup.DrainAlerts(u.DeviceID)
			if err := coord.FlushAndRecord(evCtx, u, source, healthForUser(u.AccountID), alerts); err != nil && ctx.Err() == nil {
				log.Printf("PhoneMonService %s flush %s failed: %v", source, u.DeviceID, err)
				return
			}
			markReportedNow(u.DeviceID)
			triggerAsyncSync(u, source)
		}()
	}

	// Track active monitored sessions and discover any already-logged-in monitored users at startup.
	var sessionStateMu sync.Mutex
	activeSessions := make(map[string]bool)
	sessionToAccount := make(map[uint32]string)
	isSessionActive := func(accountID string) bool {
		sessionStateMu.Lock()
		active := activeSessions[accountID]
		sessionStateMu.Unlock()
		return active
	}
	reconcileActiveSessions := func(nowMs int64, notifyLogin bool) {
		sessIDs, ok := enumerateActiveSessions()
		if !ok {
			return
		}
		seenActive := make(map[string]bool)
		seenSess := make(map[uint32]string)
		type discoveredSession struct {
			sessionID uint32
			user      config.MonitoredUser
		}
		var discovered []discoveredSession
		for _, sessID := range sessIDs {
			sid, sidErr := sessionUserSID(sessID)
			if sidErr != nil {
				continue
			}
			if u, monitored := cfg.FindByAccountID(sid); monitored {
				seenActive[u.AccountID] = true
				seenSess[sessID] = u.AccountID
				discovered = append(discovered, discoveredSession{sessionID: sessID, user: u})
			}
		}

		sessionStateMu.Lock()
		for sessID, acct := range seenSess {
			sessionToAccount[sessID] = acct
		}
		newlyActive := make(map[string]bool)
		for _, u := range cfg.MonitoredUsers {
			wasActive := activeSessions[u.AccountID]
			nowActive := seenActive[u.AccountID]
			activeSessions[u.AccountID] = nowActive
			if nowActive && !wasActive {
				newlyActive[u.AccountID] = true
			}
		}
		sessionStateMu.Unlock()

		for _, d := range discovered {
			if newlyActive[d.user.AccountID] && !sup.IsSessionLocked(d.user.AccountID) {
				eng.SetScreenActive(d.user.AccountID, true, nowMs)
			}
			sup.StartSession(ctx, d.sessionID, d.user.AccountID, d.user.DeviceID)
			if notifyLogin && newlyActive[d.user.AccountID] {
				triggerLifecycleReport(d.user, "user_login")
			}
		}
	}

	startMs := clk.WallNowMs()
	reconcileActiveSessions(startMs, false)

	// Run a boot clock check for each allowlisted user to detect backward BIOS clock edits.
	for _, u := range cfg.MonitoredUsers {
		if err := coord.FlushAndRecord(ctx, u, "boot", healthForUser(u.AccountID), nil); err != nil {
			log.Printf("PhoneMonService boot flush %s failed: %v", u.DeviceID, err)
		}
		triggerAsyncSync(u, "boot")
	}

	scheduleTicker := time.NewTicker(10 * time.Second)
	defer scheduleTicker.Stop()

	auditTicker := time.NewTicker(30 * time.Second)
	defer auditTicker.Stop()
	last4616PollMs := clk.WallNowMs()
	var last4616RecordID uint64
	var auditRunning atomic.Bool
	var reportRunning atomic.Bool

	runDueReports := func() {
		if !reportRunning.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer reportRunning.Store(false)
			now := time.Now()
			reportCtx, reportCancel := context.WithTimeout(ctx, 2*time.Minute)
			defer reportCancel()
			for _, u := range cfg.MonitoredUsers {
				if !isSessionActive(u.AccountID) {
					// Skip periodic heartbeats while the user stays logged out.
					continue
				}
				interval := time.Duration(coord.EffectiveReportInterval(u.DeviceID)) * time.Minute
				lastReportMu.Lock()
				due := now.Sub(lastReportAt[u.DeviceID]) >= interval
				if due {
					lastReportAt[u.DeviceID] = now
				}
				lastReportMu.Unlock()
				if !due {
					continue
				}
				alerts := sup.DrainAlerts(u.DeviceID)
				if err := coord.FlushAndRecord(reportCtx, u, "periodic", healthForUser(u.AccountID), alerts); err != nil {
					log.Printf("PhoneMonService flush %s failed: %v", u.DeviceID, err)
					continue
				}
				triggerAsyncSync(u, "periodic")
			}
		}()
	}

	changes <- svc.Status{State: svc.Running, Accepts: accepts}

	for {
		select {
		case <-auditTicker.C:
			if auditRunning.CompareAndSwap(false, true) {
				go func() {
					defer auditRunning.Store(false)
					nowMs := clk.WallNowMs()
					reconcileActiveSessions(nowMs, true)
					netSnap := netwatch.Poll()
					for _, u := range cfg.MonitoredUsers {
						if !isSessionActive(u.AccountID) {
							continue
						}
						eng.SetHotspot(u.AccountID, netSnap.HotspotActive, netSnap.HotspotSource, nowMs)
						for _, alert := range netSnap.VPNAlerts {
							sup.RecordAlert(u.DeviceID, alert)
						}
					}
					alerts, nextRecordID := eventlog.Poll4616(last4616PollMs, last4616RecordID, allowedSIDs)
					if nextRecordID > last4616RecordID {
						last4616RecordID = nextRecordID
					}
					if len(alerts) > 0 {
						for _, u := range cfg.MonitoredUsers {
							for _, alert := range alerts {
								sup.RecordAlert(u.DeviceID, alert)
							}
						}
					}
					last4616PollMs = nowMs
				}()
			}

		case newVer := <-updateRestartCh:
			log.Printf("PhoneMonService updated to %s; exiting for SCM restart", newVer)
			changes <- svc.Status{State: svc.StopPending}
			return false, 1

		case <-scheduleTicker.C:
			runDueReports()

		case <-intervalWakeCh:
			runDueReports()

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
					sleepCtx, sleepCancel := context.WithTimeout(ctx, 5*time.Second)
					for _, u := range cfg.MonitoredUsers {
						if err := coord.HandleLifecycleTransition(sleepCtx, u, "sleep", healthForUser(u.AccountID)); err != nil {
							log.Printf("PhoneMonService sleep heartbeat %s failed: %v", u.DeviceID, err)
						}
					}
					sleepCancel()
				case 18:
					for _, u := range cfg.MonitoredUsers {
						triggerLifecycleReport(u, "wake")
					}
				}
			case svc.SessionChange:
				handleSessionChange(ctx, c, cfg, eng, coord, clk, sup, healthForUser, &sessionStateMu, activeSessions, sessionToAccount, triggerLifecycleReport)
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
	sessionStateMu *sync.Mutex,
	activeSessions map[string]bool,
	sessionToAccount map[uint32]string,
	triggerLifecycleReport func(u config.MonitoredUser, source string),
) {
	sessionID, ok := extractSessionID(c.EventData)
	if !ok {
		log.Printf("PhoneMonService observed WTS session event %d without session ID", c.EventType)
		return
	}

	nowMs := clk.WallNowMs()
	sessionStateMu.Lock()
	accountID, known := sessionToAccount[sessionID]
	sessionStateMu.Unlock()
	if !known {
		if sid, err := sessionUserSID(sessionID); err == nil {
			if u, monitored := cfg.FindByAccountID(sid); monitored {
				accountID = u.AccountID
				sessionStateMu.Lock()
				sessionToAccount[sessionID] = accountID
				sessionStateMu.Unlock()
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
		sessionStateMu.Lock()
		delete(sessionToAccount, sessionID)
		delete(activeSessions, accountID)
		sessionStateMu.Unlock()
		return
	}

	switch c.EventType {
	case wtsSessionLogon:
		sessionStateMu.Lock()
		activeSessions[accountID] = true
		sessionStateMu.Unlock()
		sup.SetSessionLocked(accountID, false)
		eng.SetScreenActive(accountID, true, nowMs)
		sup.StartSession(ctx, sessionID, accountID, u.DeviceID)
		triggerLifecycleReport(u, "user_login")
	case wtsConsoleConnect, wtsRemoteConnect, wtsSessionUnlock:
		sessionStateMu.Lock()
		activeSessions[accountID] = true
		sessionStateMu.Unlock()
		sup.SetSessionLocked(accountID, false)
		eng.SetScreenActive(accountID, true, nowMs)
		sup.StartSession(ctx, sessionID, accountID, u.DeviceID)
		triggerLifecycleReport(u, "unlock")
	case wtsSessionLock, wtsConsoleDisconnect, wtsRemoteDisconnect:
		sup.SetSessionLocked(accountID, true)
		eng.SetScreenActive(accountID, false, nowMs)
		triggerLifecycleReport(u, "lock")
	case wtsSessionLogoff:
		sup.StopSession(sessionID)
		sessionStateMu.Lock()
		delete(sessionToAccount, sessionID)
		activeSessions[accountID] = false
		sessionStateMu.Unlock()
		eng.SetScreenActive(accountID, false, nowMs)
		go func() {
			logoffCtx, logoffCancel := context.WithTimeout(ctx, 10*time.Second)
			defer logoffCancel()
			if err := coord.HandleLifecycleTransition(logoffCtx, u, "user_logout", healthForUser(accountID)); err != nil && ctx.Err() == nil {
				log.Printf("PhoneMonService logout heartbeat %s failed: %v", u.DeviceID, err)
			}
		}()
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
