//go:build windows

// Package service implements the Windows SYSTEM service (PhoneMonService) in Session 0.
// It monitors allowlisted user SIDs with WTS session queries and supervises per-session
// Go ui-helper and media-helper subcommands over anonymous stdout pipes.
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
	"phone_mon/desktop/internal/localui"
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
	ServiceName     = "PhoneMonService"
	helperReadyWait = 7 * time.Second
	helperReadyPoll = 100 * time.Millisecond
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

	if err := enableNonCrashFailureActions(ServiceName); err != nil {
		log.Printf("PhoneMonService failed to enable non-crash failure actions: %v", err)
	}

	if exePath, exeErr := os.Executable(); exeErr == nil {
		updater.CleanupOldBinaries(filepath.Dir(exePath))
	}

	sup := newSessionSupervisor(eng, clk)

	var wg sync.WaitGroup
	goTracked := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}
	waitForGoroutines := func(timeout time.Duration) {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			log.Printf("PhoneMonService timed out waiting for background tasks to stop")
		}
	}
	defer func() {
		cancel()
		sup.StopAll()
		waitForGoroutines(5 * time.Second)
	}()

	var updateSt updateState
	updateRestartCh := make(chan string, 1)
	if !cfg.AutoUpdateDisabled {
		goTracked(func() {
			runWinAutoUpdateLoop(ctx, &updateSt, coord, cfg, st, client, signers, updateRestartCh)
		})
	}

	healthForUser := func(accountID string) runner.HealthStatus {
		bootNowMs := clk.BootNowMs()
		return runner.HealthStatus{
			SessionMonitorOK:  true,
			MediaHelperOK:     sup.IsMediaHelperHealthy(accountID, bootNowMs),
			WindowTrackerOK:   sup.IsWindowTrackerHealthy(accountID, bootNowMs),
			ServiceWatchdogOK: true,
		}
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

	// Serve read-only 7-day activity summaries and local UI control commands over a SID-authenticated Named Pipe.
	actionLimiter := localui.NewActionLimiter(nil)
	goTracked(func() {
		if pipeErr := ipc.ServeControlPipe(ctx, func(qCtx context.Context, sidStr string) (store.LocalActivitySummary, bool, error) {
			u, ok := cfg.FindByAccountID(sidStr)
			if !ok {
				return store.LocalActivitySummary{}, false, nil
			}
			sum, err := st.QueryLocalActivity7d(qCtx, u.DeviceID, clk.WallNowMs())
			if err != nil {
				return store.LocalActivitySummary{}, false, err
			}
			return sum, true, nil
		}, func(qCtx context.Context, sidStr string, req localui.ControlRequest) localui.ControlResponse {
			u, ok := cfg.FindByAccountID(sidStr)
			if !ok {
				return localui.ControlResponse{Monitored: false}
			}
			switch req.Action {
			case localui.ActionStatus:
				h := healthForUser(u.AccountID)
				lastMs, lastOK := coord.LastSyncStatus(u.DeviceID)
				return localui.ControlResponse{
					Monitored: true,
					Status: &localui.StatusSnapshot{
						DeviceLabel:           u.DeviceLabel,
						AppVersion:            version.String(),
						ReportIntervalMinutes: coord.EffectiveReportInterval(u.DeviceID),
						Healthy:               h.WindowTrackerOK && h.MediaHelperOK,
						LastSyncMs:            lastMs,
						LastSyncOK:            lastOK,
						AutoUpdateEnabled:     !cfg.AutoUpdateDisabled,
					},
				}
			case localui.ActionActivity:
				sum, err := st.QueryLocalActivity7d(qCtx, u.DeviceID, clk.WallNowMs())
				if err != nil {
					return localui.ControlResponse{Monitored: true, Error: "Could not read recent activity."}
				}
				return localui.ControlResponse{Monitored: true, Activity: &sum}
			case localui.ActionSyncNow:
				allowed, retryAfter := actionLimiter.Allow("sync:"+u.DeviceID, localui.SyncNowCooldown)
				if !allowed {
					return localui.ControlResponse{
						Monitored: true,
						Action: &localui.ActionResult{
							OK:      false,
							Message: fmt.Sprintf("Wait %ds before syncing again.", int(retryAfter.Seconds())+1),
						},
					}
				}
				alerts := sup.DrainAlerts(u.DeviceID)
				if err := coord.FlushAndRecord(qCtx, u, "manual", healthForUser(u.AccountID), alerts); err != nil {
					return localui.ControlResponse{
						Monitored: true,
						Action:    &localui.ActionResult{OK: false, Message: "Could not record current session."},
					}
				}
				markReportedNow(u.DeviceID)
				if err := coord.SyncUser(qCtx, u); err != nil {
					return localui.ControlResponse{
						Monitored: true,
						Action:    &localui.ActionResult{OK: false, Message: "Sync failed. The service will retry automatically."},
					}
				}
				return localui.ControlResponse{
					Monitored: true,
					Action:    &localui.ActionResult{OK: true, Message: "Sync complete."},
				}
			case localui.ActionTriggerUpdate:
				if cfg.AutoUpdateDisabled {
					return localui.ControlResponse{
						Monitored: true,
						Action:    &localui.ActionResult{OK: false, Message: "Device configuration disables automatic updates."},
					}
				}
				allowed, retryAfter := actionLimiter.Allow("update:"+u.DeviceID, localui.TriggerUpdateCooldown)
				if !allowed {
					return localui.ControlResponse{
						Monitored: true,
						Action: &localui.ActionResult{
							OK:      false,
							Message: fmt.Sprintf("Wait %ds before checking for updates again.", int(retryAfter.Seconds())+1),
						},
					}
				}
				updated, newVer, err := checkAndApplyWinUpdate(ctx, &updateSt, coord, cfg, st, client, signers)
				if err != nil {
					return localui.ControlResponse{
						Monitored: true,
						Action:    &localui.ActionResult{OK: false, Message: "Update check failed. Try again later."},
					}
				}
				if !updated {
					if newVer != "" {
						return localui.ControlResponse{
							Monitored: true,
							Action:    &localui.ActionResult{OK: true, Message: fmt.Sprintf("Installed update %s. Restarting service.", newVer)},
						}
					}
					return localui.ControlResponse{
						Monitored: true,
						Action:    &localui.ActionResult{OK: true, Message: fmt.Sprintf("PhoneMon is up to date (%s).", version.String())},
					}
				}
				time.AfterFunc(500*time.Millisecond, func() {
					select {
					case updateRestartCh <- newVer:
					default:
					}
				})
				return localui.ControlResponse{
					Monitored: true,
					Action:    &localui.ActionResult{OK: true, Message: fmt.Sprintf("Installed update %s. Restarting service.", newVer)},
				}
			default:
				return localui.ControlResponse{Monitored: true, Error: "Unknown action."}
			}
		}); pipeErr != nil && ctx.Err() == nil {
			log.Printf("PhoneMonService activity pipe failed: %v", pipeErr)
		}
	})

	allowedSIDs := make(map[string]bool, len(cfg.MonitoredUsers))
	monitoredBySID := make(map[string]config.MonitoredUser, len(cfg.MonitoredUsers))
	syncInFlight := make(map[string]*atomic.Bool, len(cfg.MonitoredUsers))
	syncPending := make(map[string]*atomic.Bool, len(cfg.MonitoredUsers))
	for _, u := range cfg.MonitoredUsers {
		allowedSIDs[u.AccountID] = true
		monitoredBySID[u.AccountID] = u
		syncInFlight[u.DeviceID] = &atomic.Bool{}
		syncPending[u.DeviceID] = &atomic.Bool{}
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
		goTracked(func() {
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
		})
	}

	triggerLifecycleReport := func(u config.MonitoredUser, source string, waitForHelpers bool) {
		goTracked(func() {
			evCtx, evCancel := context.WithTimeout(ctx, 20*time.Second)
			defer evCancel()
			var health runner.HealthStatus
			if waitForHelpers {
				health = runner.WaitForHealthy(evCtx, helperReadyWait, helperReadyPoll, func() runner.HealthStatus {
					return healthForUser(u.AccountID)
				})
			} else {
				health = healthForUser(u.AccountID)
			}
			alerts := sup.DrainAlerts(u.DeviceID)
			if err := coord.FlushAndRecord(evCtx, u, source, health, alerts); err != nil && ctx.Err() == nil {
				log.Printf("PhoneMonService %s flush %s failed: %v", source, u.DeviceID, err)
				return
			}
			markReportedNow(u.DeviceID)
			triggerAsyncSync(u, source)
		})
	}

	// Track active monitored sessions and discover any already-logged-in monitored users at startup.
	var sessionStateMu sync.Mutex
	activeSessions := make(map[string]bool)
	trackedSessions := make(map[uint32]trackedSession)
	isSessionActive := func(accountID string) bool {
		sessionStateMu.Lock()
		active := activeSessions[accountID]
		sessionStateMu.Unlock()
		return active
	}
	reconcileActiveSessions := func(nowMs int64, notifyLogin bool, eventType uint32) {
		live, ok := enumerateLiveSessions()
		if !ok {
			return
		}

		sessionStateMu.Lock()
		res := reconcileSessions(trackedSessions, live, monitoredBySID, eventType)
		trackedSessions = res.NextSessions
		activeSessions = res.ActiveAccounts
		sessionStateMu.Unlock()

		preStopHealth := make(map[string]runner.HealthStatus)
		for _, tr := range res.Transitions {
			if tr.Kind == transitionLogoff {
				preStopHealth[tr.User.AccountID] = healthForUser(tr.User.AccountID)
			}
		}

		for _, sessID := range res.StopSessionIDs {
			sup.StopSession(sessID)
		}

		for _, ts := range res.StartSessions {
			sup.StartSession(ctx, ts.SessionID, ts.AccountID, ts.DeviceID)
		}

		for _, tr := range res.Transitions {
			u := tr.User
			switch tr.Kind {
			case transitionLogoff:
				eng.SetScreenActive(u.AccountID, false, nowMs)
				logoutHealth := preStopHealth[u.AccountID]
				goTracked(func() {
					logoffCtx, logoffCancel := context.WithTimeout(ctx, 10*time.Second)
					defer logoffCancel()
					if err := coord.HandleLifecycleTransition(logoffCtx, u, "user_logout", logoutHealth); err != nil && ctx.Err() == nil {
						log.Printf("PhoneMonService logout heartbeat %s failed: %v", u.DeviceID, err)
					}
				})
			case transitionLogon:
				unlocked := false
				for _, ts := range res.NextSessions {
					if ts.AccountID == u.AccountID && ts.Active && !ts.Locked {
						unlocked = true
						break
					}
				}
				sup.SetSessionLocked(u.AccountID, !unlocked)
				if unlocked {
					eng.SetScreenActive(u.AccountID, true, nowMs)
				}
				if notifyLogin {
					triggerLifecycleReport(u, "user_login", true)
				}
			case transitionLock:
				sup.SetSessionLocked(u.AccountID, true)
				eng.SetScreenActive(u.AccountID, false, nowMs)
				triggerLifecycleReport(u, "lock", false)
			case transitionUnlock:
				sup.SetSessionLocked(u.AccountID, false)
				eng.SetScreenActive(u.AccountID, true, nowMs)
				triggerLifecycleReport(u, "unlock", false)
			}
		}
	}

	startMs := clk.WallNowMs()
	reconcileActiveSessions(startMs, false, 0)

	// Report startup for monitored users who already have a live session.
	// Logged-out users stay silent until they log in so boot events do not leak host power-on times.
	for _, u := range cfg.MonitoredUsers {
		if !isSessionActive(u.AccountID) {
			continue
		}
		triggerLifecycleReport(u, "boot", true)
	}

	scheduleTicker := time.NewTicker(10 * time.Second)
	defer scheduleTicker.Stop()

	last4616PollMs := clk.WallNowMs()
	init4616Alerts, last4616RecordID := eventlog.Poll4616(last4616PollMs, 0, allowedSIDs)
	for _, u := range cfg.MonitoredUsers {
		for _, alert := range init4616Alerts {
			sup.RecordAlert(u.DeviceID, alert)
		}
	}

	auditTicker := time.NewTicker(30 * time.Second)
	defer auditTicker.Stop()
	var auditRunning atomic.Bool
	var reportRunning atomic.Bool

	runDueReports := func() {
		if !reportRunning.CompareAndSwap(false, true) {
			return
		}
		goTracked(func() {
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
		})
	}

	changes <- svc.Status{State: svc.Running, Accepts: accepts}

	for {
		select {
		case <-auditTicker.C:
			if auditRunning.CompareAndSwap(false, true) {
				goTracked(func() {
					defer auditRunning.Store(false)
					nowMs := clk.WallNowMs()
					reconcileActiveSessions(nowMs, true, 0)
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
				})
			}

		case newVer := <-updateRestartCh:
			log.Printf("PhoneMonService updated to %s. Exiting for SCM restart.", newVer)
			changes <- svc.Status{State: svc.StopPending}
			cancel()
			type activeSnapshot struct {
				user   config.MonitoredUser
				health runner.HealthStatus
			}
			var activeSnaps []activeSnapshot
			for _, u := range cfg.MonitoredUsers {
				if !isSessionActive(u.AccountID) {
					continue
				}
				activeSnaps = append(activeSnaps, activeSnapshot{user: u, health: healthForUser(u.AccountID)})
			}
			sup.StopAll()
			flushCtx, flushCancel := context.WithTimeout(context.Background(), 5*time.Second)
			for _, snap := range activeSnaps {
				alerts := sup.DrainAlerts(snap.user.DeviceID)
				if err := coord.FlushAndRecord(flushCtx, snap.user, "update", snap.health, alerts); err != nil {
					log.Printf("PhoneMonService update flush %s failed: %v", snap.user.DeviceID, err)
				}
			}
			flushCancel()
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
				cancel()
				type activeSnapshot struct {
					user   config.MonitoredUser
					health runner.HealthStatus
				}
				var activeSnaps []activeSnapshot
				for _, u := range cfg.MonitoredUsers {
					if !isSessionActive(u.AccountID) {
						continue
					}
					activeSnaps = append(activeSnaps, activeSnapshot{user: u, health: healthForUser(u.AccountID)})
				}
				sup.StopAll()
				shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
				for _, snap := range activeSnaps {
					if err := coord.HandleLifecycleTransition(shutCtx, snap.user, "shutdown", snap.health); err != nil {
						log.Printf("PhoneMonService shutdown heartbeat %s failed: %v", snap.user.DeviceID, err)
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
						if !isSessionActive(u.AccountID) {
							continue
						}
						if err := coord.HandleLifecycleTransition(sleepCtx, u, "sleep", healthForUser(u.AccountID)); err != nil {
							log.Printf("PhoneMonService sleep heartbeat %s failed: %v", u.DeviceID, err)
						}
					}
					sleepCancel()
				case 18:
					for _, u := range cfg.MonitoredUsers {
						if !isSessionActive(u.AccountID) {
							continue
						}
						triggerLifecycleReport(u, "wake", true)
					}
				}
			case svc.SessionChange:
				reconcileActiveSessions(clk.WallNowMs(), true, c.EventType)
			}
		}
	}
}

func enableNonCrashFailureActions(serviceName string) error {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return fmt.Errorf("open SCM: %w", err)
	}
	defer func() {
		// Ignore SCM handle close error after configuration update.
		_ = windows.CloseServiceHandle(scm)
	}()

	namePtr, err := windows.UTF16PtrFromString(serviceName)
	if err != nil {
		return fmt.Errorf("encode service name: %w", err)
	}
	svcHandle, err := windows.OpenService(scm, namePtr, windows.SERVICE_CHANGE_CONFIG)
	if err != nil {
		return fmt.Errorf("open service %s: %w", serviceName, err)
	}
	defer func() {
		// Ignore service handle close error after configuration update.
		_ = windows.CloseServiceHandle(svcHandle)
	}()

	flag := windows.SERVICE_FAILURE_ACTIONS_FLAG{
		FailureActionsOnNonCrashFailures: 1,
	}
	if err := windows.ChangeServiceConfig2(
		svcHandle,
		windows.SERVICE_CONFIG_FAILURE_ACTIONS_FLAG,
		(*byte)(unsafe.Pointer(&flag)),
	); err != nil {
		return fmt.Errorf("set failure actions flag: %w", err)
	}
	return nil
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

type updateState struct {
	mu             sync.Mutex
	applied        bool
	appliedVersion string
}

func checkAndApplyWinUpdate(
	ctx context.Context,
	state *updateState,
	coord *runner.Coordinator,
	cfg config.Config,
	st *store.Store,
	client *syncclient.Client,
	signers map[string]crypto.Signer,
) (bool, string, error) {
	if state != nil {
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.applied {
			return false, state.appliedVersion, nil
		}
	}

	exePath, err := os.Executable()
	if err != nil {
		return false, "", fmt.Errorf("resolve executable: %w", err)
	}
	installDir := filepath.Dir(exePath)

	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	var (
		manifest  updater.Manifest
		available bool
	)
	runSignedUpdate := func(auth updater.Auth) error {
		var checkErr error
		manifest, available, checkErr = updater.CheckLatest(checkCtx, client, updater.CurrentTarget(), version.String(), auth)
		if checkErr != nil || !available {
			return checkErr
		}
		log.Printf("PhoneMonService auto-update: downloading %s (%s)", manifest.Version, manifest.Target)
		return updater.Apply(checkCtx, client, manifest, installDir, auth, true)
	}

	if len(cfg.MonitoredUsers) > 0 {
		devID := cfg.MonitoredUsers[0].DeviceID
		if signer := signers[devID]; signer != nil {
			work := func() error {
				if err := st.EnsureInitialSeal(checkCtx, devID, signer); err != nil {
					return fmt.Errorf("ensure initial seal: %w", err)
				}
				auth := updater.Auth{
					DeviceID: devID,
					Signer:   signer,
					NextSeq:  st.NextSeq,
				}
				return runSignedUpdate(auth)
			}
			if coord != nil {
				err = coord.WithDeviceLock(checkCtx, devID, work)
			} else {
				err = work()
			}
		} else {
			err = runSignedUpdate(updater.Auth{})
		}
	} else {
		err = runSignedUpdate(updater.Auth{})
	}
	if err != nil {
		return false, "", err
	}
	if !available {
		return false, "", nil
	}
	if state != nil {
		state.applied = true
		state.appliedVersion = manifest.Version
	}
	return true, manifest.Version, nil
}

func runWinAutoUpdateLoop(
	ctx context.Context,
	state *updateState,
	coord *runner.Coordinator,
	cfg config.Config,
	st *store.Store,
	client *syncclient.Client,
	signers map[string]crypto.Signer,
	restartCh chan<- string,
) {
	check := func() bool {
		updated, newVer, err := checkAndApplyWinUpdate(ctx, state, coord, cfg, st, client, signers)
		if err != nil {
			log.Printf("PhoneMonService auto-update failed: %v", err)
			return false
		}
		if !updated {
			return false
		}
		select {
		case restartCh <- newVer:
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
