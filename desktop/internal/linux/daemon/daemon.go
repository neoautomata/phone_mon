//go:build linux

// Package daemon implements the root Linux monitoring service (phonemon-agentd) and
// its unprivileged per-session user helper (--helper).
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/linux/bridges"
	"phone_mon/desktop/internal/linux/ipc"
	"phone_mon/desktop/internal/linux/netwatch"
	"phone_mon/desktop/internal/linux/procmeta"
	"phone_mon/desktop/internal/linux/sysclock"
	"phone_mon/desktop/internal/linux/tpm"
	"phone_mon/desktop/internal/localui"
	"phone_mon/desktop/internal/runner"
	"phone_mon/desktop/internal/store"
	"phone_mon/desktop/internal/syncclient"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/updater"
	"phone_mon/desktop/internal/version"
)

const (
	ActivitySockPath = "/run/phonemon/activity.sock"
	ControlSockPath  = "/run/phonemon/control.sock"
	helperReadyWait  = 7 * time.Second
	helperReadyPoll  = 100 * time.Millisecond
)

type activeSession struct {
	SessionID string
	UID       string
	Username  string
	Type      string // "wayland", "x11", "tty", "unspecified"
	Active    bool
	Locked    bool
	LeaderPID int
}

type helperHandle struct {
	mu          sync.Mutex
	cmd         *exec.Cmd
	lastAliveMs int64
	windowOK    bool
	mediaOK     bool
	cancel      context.CancelFunc
	done        chan struct{}
}

// Run starts the root Linux PhoneMon daemon and blocks until ctx ends or a termination signal arrives.
func Run(ctx context.Context, cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}

	st, err := store.Open(filepath.Join(cfg.StateDir, "phonemon-agent.db"))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		// Ignore store close errors during daemon shutdown.
		_ = st.Close()
	}()

	client, err := syncclient.New(syncclient.Options{
		IngestURL:     cfg.IngestURL,
		ClientCertPEM: cfg.ClientCertPEM,
		ClientKeyPEM:  cfg.ClientKeyPEM,
		CustomCAPEM:   cfg.CustomCAPEM,
		AppVersion:    version.String(),
		Platform:      "linux",
	})
	if err != nil {
		return fmt.Errorf("create sync client: %w", err)
	}

	allowed := make(map[string]string, len(cfg.MonitoredUsers))
	signers := make(map[string]crypto.Signer, len(cfg.MonitoredUsers))
	for _, u := range cfg.MonitoredUsers {
		allowed[u.AccountID] = u.DeviceID
		s, err := tpm.LoadOrCreateSigner(cfg.StateDir, u.DeviceID)
		if err != nil {
			return err
		}
		signers[u.DeviceID] = s
	}

	eng := tracker.NewEngine(allowed)
	clk := sysclock.Clock{}
	platform := runner.PlatformInfo{
		AppVersion:  version.String(),
		DeviceModel: hostModel(),
		Platform:    "linux",
		OSVersion:   readOSPrettyName(),
	}
	coord := runner.New(cfg, platform, clk, eng, st, client, signers)

	runCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	// 1. Start the SO_PEERCRED-authenticated read-only 7-day local activity socket.
	go func() {
		if err := ipc.ServeActivitySocket(runCtx, ActivitySockPath, func(c context.Context, uidStr string) (store.LocalActivitySummary, bool, error) {
			u, ok := cfg.FindByAccountID(uidStr)
			if !ok {
				return store.LocalActivitySummary{}, false, nil
			}
			sum, err := st.QueryLocalActivity7d(c, u.DeviceID, clk.WallNowMs())
			return sum, true, err
		}); err != nil {
			log.Printf("activity socket stopped: %v", err)
		}
	}()

	helpers := make(map[string]*helperHandle) // uid -> helperHandle
	var helpersMu sync.Mutex
	alertsQueue := newAlertQueue(maxPendingAlertsPerDevice)
	var screenActiveMu sync.RWMutex
	screenActiveByUID := make(map[string]bool)
	idleByUID := make(map[string]bool)

	isScreenActive := func(uid string) bool {
		screenActiveMu.RLock()
		defer screenActiveMu.RUnlock()
		return screenActiveByUID[uid]
	}
	setUserIdle := func(uid string, idle bool, nowMs int64) {
		screenActiveMu.Lock()
		prevIdle := idleByUID[uid]
		idleByUID[uid] = idle
		if idle {
			screenActiveByUID[uid] = false
		}
		screenActiveMu.Unlock()
		if idle && !prevIdle {
			eng.SetScreenActive(uid, false, nowMs)
		}
	}

	addAlert := alertsQueue.Add
	drainAlerts := alertsQueue.Drain

	syncInFlight := make(map[string]*atomic.Bool, len(cfg.MonitoredUsers))
	syncPending := make(map[string]*atomic.Bool, len(cfg.MonitoredUsers))
	for _, u := range cfg.MonitoredUsers {
		syncInFlight[u.DeviceID] = &atomic.Bool{}
		syncPending[u.DeviceID] = &atomic.Bool{}
	}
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
				syncCtx, syncCancel := context.WithTimeout(runCtx, 30*time.Second)
				syncErr := coord.SyncUser(syncCtx, u)
				syncCancel()
				if syncErr != nil && runCtx.Err() == nil {
					log.Printf("%s sync %s failed: %v", reason, u.DeviceID, syncErr)
				}
				if runCtx.Err() != nil {
					return
				}
			}
		}()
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

	// 1b. Start the SO_PEERCRED-authenticated local UI control socket.
	var updateSt updateState
	actionLimiter := localui.NewActionLimiter(nil)
	go func() {
		if err := ipc.ServeControlSocket(runCtx, ControlSockPath, func(c context.Context, uidStr string, req localui.ControlRequest) localui.ControlResponse {
			u, ok := cfg.FindByAccountID(uidStr)
			if !ok {
				return localui.ControlResponse{Monitored: false}
			}
			switch req.Action {
			case localui.ActionStatus:
				h := evaluateHelperHealth(&helpersMu, helpers, u.AccountID, clk.MonotonicNowMs())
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
				sum, err := st.QueryLocalActivity7d(c, u.DeviceID, clk.WallNowMs())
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
				h := evaluateHelperHealth(&helpersMu, helpers, u.AccountID, clk.MonotonicNowMs())
				alerts := drainAlerts(u.DeviceID)
				if err := coord.FlushAndRecord(c, u, "manual", h, alerts); err != nil {
					return localui.ControlResponse{
						Monitored: true,
						Action:    &localui.ActionResult{OK: false, Message: "Could not record current session."},
					}
				}
				markReportedNow(u.DeviceID)
				if err := coord.SyncUser(c, u); err != nil {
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
				updated, newVer, err := checkAndApplyLinuxUpdate(runCtx, &updateSt, coord, cfg, st, client, signers)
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
				time.AfterFunc(500*time.Millisecond, stop)
				return localui.ControlResponse{
					Monitored: true,
					Action:    &localui.ActionResult{OK: true, Message: fmt.Sprintf("Installed update %s. Restarting service.", newVer)},
				}
			default:
				return localui.ControlResponse{Monitored: true, Error: "Unknown action."}
			}
		}); err != nil && runCtx.Err() == nil {
			log.Printf("control socket stopped: %v", err)
		}
	}()

	intervalWakeCh := make(chan struct{}, 1)
	coord.SetIntervalChangedHook(func(deviceID string, minutes int) {
		log.Printf("updated report interval for %s to %d min from server", deviceID, minutes)
		select {
		case intervalWakeCh <- struct{}{}:
		default:
		}
	})

	var sessionStateMu sync.RWMutex
	activeByUID := make(map[string]bool)
	lockedByUID := make(map[string]bool)
	isUserActive := func(uid string) bool {
		sessionStateMu.RLock()
		active := activeByUID[uid]
		sessionStateMu.RUnlock()
		return active
	}

	triggerLifecycleReport := func(u config.MonitoredUser, source string, waitForHelpers bool) {
		go func() {
			evCtx, evCancel := context.WithTimeout(runCtx, 20*time.Second)
			defer evCancel()
			var health runner.HealthStatus
			if waitForHelpers {
				health = runner.WaitForHealthy(evCtx, helperReadyWait, helperReadyPoll, func() runner.HealthStatus {
					return evaluateHelperHealth(&helpersMu, helpers, u.AccountID, clk.MonotonicNowMs())
				})
			} else {
				health = evaluateHelperHealth(&helpersMu, helpers, u.AccountID, clk.MonotonicNowMs())
			}
			alerts := drainAlerts(u.DeviceID)
			if err := coord.FlushAndRecord(evCtx, u, source, health, alerts); err != nil && runCtx.Err() == nil {
				log.Printf("%s flush %s failed: %v", source, u.DeviceID, err)
				return
			}
			markReportedNow(u.DeviceID)
			triggerAsyncSync(u, source)
		}()
	}

	pollLogindSessions := func(notifyTransitions bool) {
		nowMs := clk.WallNowMs()
		sessions, sessErr := queryLogindSessions(runCtx)
		if sessErr != nil {
			if runCtx.Err() == nil {
				log.Printf("query logind sessions failed: %v", sessErr)
			}
			return
		}
		dpmsOn := isAnyDisplayOn()
		netSnap := netwatch.ScanSysfs("/sys/class/net")
		isMonitored := func(uid string) bool {
			_, ok := cfg.FindByAccountID(uid)
			return ok
		}

		// Aggregate all sessions per UID so inactive SSH or tty sessions never override active Wayland or X11 state.
		aggregated := aggregateUserSessions(sessions, isMonitored)
		for uid, agg := range aggregated {
			u, monitored := cfg.FindByAccountID(uid)
			if !monitored {
				continue
			}
			screenActiveMu.Lock()
			userIdle := idleByUID[uid]
			screenActive := agg.AnyUnlocked && dpmsOn && !userIdle
			screenActiveByUID[uid] = screenActive
			screenActiveMu.Unlock()
			eng.SetScreenActive(uid, screenActive, nowMs)

			// Gate network hotspot attribution on an active unlocked allowlisted user.
			if agg.AnyUnlocked && netSnap.HotspotActive {
				eng.SetHotspot(uid, true, netSnap.HotspotSource, nowMs)
			} else {
				eng.SetHotspot(uid, false, "", nowMs)
			}
			if agg.AnyActive && len(netSnap.VPNBypassIfaces) > 0 {
				addAlert(u.DeviceID, "linux_vpn_bypass:"+strings.Join(netSnap.VPNBypassIfaces, ","))
			}

			// Audit compositor environment variables and user extension shadowing.
			if agg.HasGraphical {
				for _, pid := range agg.GraphicalPIDs {
					for _, alert := range auditSessionLeaderEnv(pid) {
						addAlert(u.DeviceID, alert)
					}
				}
				if homeDir := lookupHomeDir(u.Username); homeDir != "" {
					for _, sh := range procmeta.CheckUserExtensionShadow(homeDir, bridges.GNOMEExtensionUUID, bridges.KWinScriptID) {
						addAlert(u.DeviceID, sh)
					}
				}
				displayEnv := readSessionDisplayEnv(agg.GraphicalPIDs)
				ensureHelperRunning(runCtx, &helpersMu, helpers, u, displayEnv, eng, isScreenActive, setUserIdle, addAlert, clk)
			} else if !agg.HasActiveGraphical && agg.ActiveTTYType != "" {
				eng.SetForeground(uid, "linux."+agg.ActiveTTYType, strings.ToUpper(agg.ActiveTTYType)+" Session", nowMs)
			}
		}

		seenActive, seenLocked := aggregateSessionState(sessions, isMonitored)
		sessionStateMu.Lock()
		prevActive := activeByUID
		prevLocked := lockedByUID
		activeByUID = seenActive
		lockedByUID = seenLocked
		sessionStateMu.Unlock()

		if !notifyTransitions {
			return
		}

		transitions := evaluateSessionTransitions(prevActive, prevLocked, seenActive, seenLocked)
		for uid, ev := range transitions {
			u, ok := cfg.FindByAccountID(uid)
			if !ok {
				continue
			}
			switch ev {
			case "user_logout":
				screenActiveMu.Lock()
				delete(idleByUID, uid)
				delete(screenActiveByUID, uid)
				screenActiveMu.Unlock()
				health := evaluateHelperHealth(&helpersMu, helpers, uid, clk.MonotonicNowMs())
				stopHelper(&helpersMu, helpers, uid)
				go func(user config.MonitoredUser, h runner.HealthStatus) {
					logoutCtx, cancel := context.WithTimeout(runCtx, 10*time.Second)
					defer cancel()
					if err := coord.HandleLifecycleTransition(logoutCtx, user, "user_logout", h); err != nil && runCtx.Err() == nil {
						log.Printf("logout heartbeat %s failed: %v", user.DeviceID, err)
					}
				}(u, health)
			case "user_login":
				triggerLifecycleReport(u, "user_login", true)
			case "lock", "unlock":
				triggerLifecycleReport(u, ev, false)
			}
		}
	}

	// 2. Watch CLOCK_REALTIME jumps to detect manual clock edits and NTP corrections.
	go func() {
		if err := sysclock.WatchClockSet(runCtx, func() {
			for _, u := range cfg.MonitoredUsers {
				if !isUserActive(u.AccountID) {
					continue
				}
				health := evaluateHelperHealth(&helpersMu, helpers, u.AccountID, clk.MonotonicNowMs())
				if err := coord.FlushAndRecord(runCtx, u, "periodic", health, nil); err != nil {
					log.Printf("clock-jump flush %s failed: %v", u.DeviceID, err)
					continue
				}
				triggerAsyncSync(u, "clock_jump")
			}
		}); err != nil && runCtx.Err() == nil {
			log.Printf("clock watcher stopped: %v", err)
		}
	}()

	flushAndSyncUsersForPowerEvent := func(baseCtx context.Context, source string) {
		var activeUsers []config.MonitoredUser
		for _, u := range cfg.MonitoredUsers {
			if isUserActive(u.AccountID) {
				activeUsers = append(activeUsers, u)
			}
		}
		// Flush every active user's local SQLite state first so a slow upload cannot starve other users.
		for _, u := range activeUsers {
			flushCtx, flushCancel := context.WithTimeout(baseCtx, 3*time.Second)
			health := evaluateHelperHealth(&helpersMu, helpers, u.AccountID, clk.MonotonicNowMs())
			if err := coord.CloseAndFlushUser(flushCtx, u, source, health); err != nil && baseCtx.Err() == nil {
				log.Printf("%s flush %s failed: %v", source, u.DeviceID, err)
			}
			flushCancel()
		}
		// Run best-effort uploads in parallel with per-user bounded contexts.
		var wg sync.WaitGroup
		for _, u := range activeUsers {
			wg.Add(1)
			go func(user config.MonitoredUser) {
				defer wg.Done()
				syncCtx, syncCancel := context.WithTimeout(baseCtx, 4*time.Second)
				defer syncCancel()
				if err := coord.SyncUser(syncCtx, user); err != nil && baseCtx.Err() == nil {
					log.Printf("%s sync %s failed: %v", source, user.DeviceID, err)
				}
			}(u)
		}
		wg.Wait()
	}

	var shutdownReported atomic.Bool
	reportShutdownOnce := func() {
		if !shutdownReported.CompareAndSwap(false, true) {
			return
		}
		flushAndSyncUsersForPowerEvent(context.Background(), "shutdown")
	}

	// 2b. Watch systemd-logind PrepareForSleep and PrepareForShutdown signals.
	go watchLogindPowerEvents(runCtx, func(ev string) {
		switch ev {
		case "sleep":
			flushAndSyncUsersForPowerEvent(runCtx, "sleep")
		case "wake":
			for _, u := range cfg.MonitoredUsers {
				if !isUserActive(u.AccountID) {
					continue
				}
				triggerLifecycleReport(u, "wake", true)
			}
		case "shutdown":
			reportShutdownOnce()
		}
	})

	// 3. Discover any already-logged-in monitored users and report startup for them.
	// Logged-out users stay silent until they log in so boot events do not leak host power-on times.
	pollLogindSessions(false)
	for _, u := range cfg.MonitoredUsers {
		if !isUserActive(u.AccountID) {
			continue
		}
		triggerLifecycleReport(u, "boot", true)
	}

	if err := sdNotify("READY=1\n"); err != nil {
		log.Printf("systemd ready notify failed: %v", err)
	}
	var mainLoopHeartbeat atomic.Int64
	mainLoopHeartbeat.Store(time.Now().UnixNano())
	startWatchdog(runCtx, &mainLoopHeartbeat)

	if !cfg.AutoUpdateDisabled {
		go runAutoUpdateLoop(runCtx, stop, &updateSt, coord, cfg, st, client, signers)
	}

	pollTicker := time.NewTicker(5 * time.Second)
	defer pollTicker.Stop()

	scheduleTicker := time.NewTicker(10 * time.Second)
	defer scheduleTicker.Stop()

	runDueReports := func() {
		mainLoopHeartbeat.Store(time.Now().UnixNano())
		now := time.Now()
		for _, u := range cfg.MonitoredUsers {
			if !isUserActive(u.AccountID) {
				// Skip periodic heartbeats while the user stays logged out.
				// This prevents leaking parent PC power-on times into child timelines.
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
			health := evaluateHelperHealth(&helpersMu, helpers, u.AccountID, clk.MonotonicNowMs())
			alerts := drainAlerts(u.DeviceID)
			if err := coord.FlushAndRecord(runCtx, u, "periodic", health, alerts); err != nil {
				log.Printf("flush %s failed: %v", u.DeviceID, err)
				continue
			}
			triggerAsyncSync(u, "periodic")
			mainLoopHeartbeat.Store(time.Now().UnixNano())
		}
	}

	for {
		select {
		case <-runCtx.Done():
			reportShutdownOnce()
			return nil

		case <-pollTicker.C:
			mainLoopHeartbeat.Store(time.Now().UnixNano())
			pollLogindSessions(true)
			mainLoopHeartbeat.Store(time.Now().UnixNano())

		case <-scheduleTicker.C:
			runDueReports()

		case <-intervalWakeCh:
			runDueReports()
		}
	}
}

func auditSessionLeaderEnv(pid int) []string {
	pidStr := strconv.Itoa(pid)
	env, err := procmeta.ReadProcEnvironFile(filepath.Join("/proc", pidStr, "environ"))
	if err != nil {
		return nil
	}
	comm := "session-leader"
	if rawComm, err := os.ReadFile(filepath.Join("/proc", pidStr, "comm")); err == nil {
		if trimmed := strings.TrimSpace(string(rawComm)); trimmed != "" {
			comm = trimmed
		}
	}
	return procmeta.AuditCompositorEnv(comm, env)
}

func readSessionDisplayEnv(leaderPIDs []int) []string {
	allow := []string{"DISPLAY", "WAYLAND_DISPLAY", "HYPRLAND_INSTANCE_SIGNATURE", "SWAYSOCK"}
	found := make(map[string]string, len(allow))
	for _, pid := range leaderPIDs {
		if pid <= 0 {
			continue
		}
		env, err := procmeta.ReadProcEnvironFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
		if err != nil {
			continue
		}
		for _, k := range allow {
			if _, exists := found[k]; !exists {
				if v := strings.TrimSpace(env[k]); v != "" {
					found[k] = v
				}
			}
		}
	}
	var out []string
	for _, k := range allow {
		if v, ok := found[k]; ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func ensureHelperRunning(
	ctx context.Context,
	mu *sync.Mutex,
	helpers map[string]*helperHandle,
	u config.MonitoredUser,
	displayEnv []string,
	eng *tracker.Engine,
	isScreenActive func(uid string) bool,
	setUserIdle func(uid string, idle bool, nowMs int64),
	addAlert func(deviceID, alert string),
	clk sysclock.Clock,
) {
	var prevDone chan struct{}
	mu.Lock()
	if existing, ok := helpers[u.AccountID]; ok {
		existing.mu.Lock()
		stalled := existing.lastAliveMs > 0 && clk.MonotonicNowMs()-existing.lastAliveMs > 30_000
		existing.mu.Unlock()
		if !stalled {
			mu.Unlock()
			return
		}
		// The helper stalled (possible SIGSTOP freeze). Record a tamper alert and respawn it.
		addAlert(u.DeviceID, "linux_helper_stalled:uid="+u.AccountID)
		existing.cancel()
		prevDone = existing.done
		delete(helpers, u.AccountID)
	}
	mu.Unlock()

	if prevDone != nil {
		select {
		case <-prevDone:
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
			log.Printf("timed out waiting for previous helper exit for uid %s", u.AccountID)
		}
	}

	uidNum, err := strconv.ParseUint(u.AccountID, 10, 32)
	if err != nil {
		return
	}
	gidNum := uidNum
	if usr, err := user.LookupId(u.AccountID); err == nil {
		if parsedGid, err := strconv.ParseUint(usr.Gid, 10, 32); err == nil {
			gidNum = parsedGid
		}
	}

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return
	}
	parentFile := os.NewFile(uintptr(fds[0]), "helper-parent")
	childFile := os.NewFile(uintptr(fds[1]), "helper-child")

	exe, err := os.Executable()
	if err != nil {
		// Close the parent socketpair end after executable lookup fails.
		_ = parentFile.Close()
		// Close the child socketpair end after executable lookup fails.
		_ = childFile.Close()
		return
	}

	hCtx, hCancel := context.WithCancel(ctx)
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- exe comes from os.Executable() and points to the root-owned phonemon-agentd binary.
	cmd := exec.CommandContext(hCtx, exe, "--helper")
	cmd.ExtraFiles = []*os.File{childFile} // Inherited as fd 3 in child.
	cmd.Env = append([]string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"XDG_RUNTIME_DIR=/run/user/" + u.AccountID,
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/" + u.AccountID + "/bus",
		"HOME=" + lookupHomeDir(u.Username),
	}, displayEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
		Credential: &syscall.Credential{
			Uid: uint32(uidNum),
			Gid: uint32(gidNum),
		},
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 3 * time.Second

	if err := cmd.Start(); err != nil {
		// Close the parent socketpair end when helper startup fails.
		_ = parentFile.Close()
		// Close the child socketpair end when helper startup fails.
		_ = childFile.Close()
		hCancel()
		return
	}
	// Close the parent copy of the child socketpair descriptor after fork.
	_ = childFile.Close()

	hh := &helperHandle{
		cmd:         cmd,
		lastAliveMs: clk.MonotonicNowMs(),
		windowOK:    false,
		mediaOK:     true,
		cancel:      hCancel,
		done:        make(chan struct{}),
	}
	mu.Lock()
	helpers[u.AccountID] = hh
	mu.Unlock()

	go func() {
		defer close(hh.done)
		defer func() {
			// Close the parent socketpair end on helper exit.
			_ = parentFile.Close()
			// Reap the helper process on exit. Exit status is tracked via hCtx.
			_ = cmd.Wait()
			mu.Lock()
			if helpers[u.AccountID] == hh {
				delete(helpers, u.AccountID)
			}
			mu.Unlock()
			if hCtx.Err() == nil {
				addAlert(u.DeviceID, "linux_helper_killed:uid="+u.AccountID)
			}
		}()

		sc := bufio.NewScanner(parentFile)
		sc.Buffer(make([]byte, 0, 16*1024), 128*1024)
		for sc.Scan() {
			var ev ipc.HelperEvent
			if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
				continue
			}
			handleHelperEvent(hh, u, uint32(uidNum), ev, eng, isScreenActive, setUserIdle, addAlert, clk.WallNowMs(), clk.MonotonicNowMs())
		}
	}()
}

func handleHelperEvent(
	hh *helperHandle,
	u config.MonitoredUser,
	uidNum uint32,
	ev ipc.HelperEvent,
	eng *tracker.Engine,
	isScreenActive func(uid string) bool,
	setUserIdle func(uid string, idle bool, nowMs int64),
	addAlert func(deviceID, alert string),
	wallNowMs int64,
	monoNowMs int64,
) {
	hh.mu.Lock()
	hh.lastAliveMs = monoNowMs
	switch ev.Type {
	case "focus":
		hh.windowOK = true
	case "bridge_status":
		if ev.Bridge == "pipewire" {
			hh.mediaOK = ev.MediaOK
		} else {
			hh.windowOK = ev.WindowOK
			hh.mediaOK = ev.MediaOK
		}
	}
	hh.mu.Unlock()

	switch ev.Type {
	case "idle":
		const linuxIdleThresholdMs = 5 * 60 * 1000
		setUserIdle(u.AccountID, ev.IdleMs >= linuxIdleThresholdMs, wallNowMs)
	case "focus":
		if !isScreenActive(u.AccountID) {
			return
		}
		id := resolvePIDInRoot(ev.PID, uidNum, ev.AppID, ev.WMClass)
		eng.SetForeground(u.AccountID, id.PackageName, id.AppLabel, wallNowMs)
		if id.NestedCompositor {
			addAlert(u.DeviceID, "linux_nested_compositor:"+id.PackageName)
		}
		if ev.KeepAbove {
			eng.SetPip(u.AccountID, id.PackageName, id.AppLabel, "", "", "accessibility", wallNowMs)
		} else {
			eng.SetPip(u.AccountID, "", "", "", "", "", wallNowMs)
		}
	case "media":
		id := resolvePIDInRoot(ev.PID, uidNum, ev.AppID, "")
		out := ev.AudioOutput
		if out == "" {
			out = "other"
		}
		screenState := "locked"
		if isScreenActive(u.AccountID) {
			screenState = "screen_on"
		}
		eng.SetMedia(u.AccountID, tracker.MediaKey{
			PackageName: id.PackageName,
			AppLabel:    id.AppLabel,
			ScreenState: screenState,
			AudioOutput: out,
			MediaTitle:  ev.MediaTitle,
			MediaArtist: ev.MediaArtist,
		}, ev.Playing, wallNowMs)
	}
}

func stopHelper(mu *sync.Mutex, helpers map[string]*helperHandle, uid string) {
	mu.Lock()
	hh, ok := helpers[uid]
	if ok {
		delete(helpers, uid)
	}
	mu.Unlock()
	if ok {
		hh.cancel()
	}
}

func evaluateHelperHealth(mu *sync.Mutex, helpers map[string]*helperHandle, uid string, nowMs int64) runner.HealthStatus {
	mu.Lock()
	hh, ok := helpers[uid]
	mu.Unlock()
	if !ok {
		return runner.HealthStatus{
			SessionMonitorOK:  true,
			MediaHelperOK:     false,
			WindowTrackerOK:   false,
			ServiceWatchdogOK: true,
		}
	}
	hh.mu.Lock()
	defer hh.mu.Unlock()
	alive := nowMs-hh.lastAliveMs <= 30_000
	return runner.HealthStatus{
		SessionMonitorOK:  true,
		MediaHelperOK:     alive && hh.mediaOK,
		WindowTrackerOK:   alive && hh.windowOK,
		ServiceWatchdogOK: true,
	}
}

func resolvePIDInRoot(pid int, expectedUID uint32, appID, wmClass string) procmeta.AppIdentity {
	var exePath, cgroup string
	var env map[string]string
	if pid > 0 {
		pidStr := strconv.Itoa(pid)
		procDir := filepath.Join("/proc", pidStr)
		if info, err := os.Stat(procDir); err == nil {
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Uid == expectedUID {
				if exe, err := os.Readlink(filepath.Join(procDir, "exe")); err == nil {
					exePath = exe
				}
				if raw, err := os.ReadFile(filepath.Join(procDir, "cgroup")); err == nil {
					cgroup = string(raw)
				}
				if parsedEnv, err := procmeta.ReadProcEnvironFile(filepath.Join(procDir, "environ")); err == nil {
					env = parsedEnv
				}
			}
		}
	}
	fallback := appID
	if fallback == "" {
		fallback = wmClass
	}
	return procmeta.ResolveAppIdentity(exePath, cgroup, env, fallback)
}

func queryLogindSessions(ctx context.Context) ([]activeSession, error) {
	listCtx, listCancel := context.WithTimeout(ctx, 10*time.Second)
	defer listCancel()
	out, err := exec.CommandContext(listCtx, "loginctl", "list-sessions", "--no-legend", "--no-pager").Output()
	if err != nil {
		return nil, fmt.Errorf("list logind sessions: %w", err)
	}
	var sessions []activeSession
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		sessID, uid, uname := fields[0], fields[1], fields[2]
		propCtx, propCancel := context.WithTimeout(ctx, 5*time.Second)
		propsOut, err := exec.CommandContext(propCtx, "loginctl", "show-session", sessID, "-p", "Active", "-p", "LockedHint", "-p", "Type", "-p", "Leader").Output()
		propCancel()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		s := activeSession{SessionID: sessID, UID: uid, Username: uname}
		for _, pl := range strings.Split(string(propsOut), "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(pl), "=")
			if !ok {
				continue
			}
			switch k {
			case "Active":
				s.Active = v == "yes"
			case "LockedHint":
				s.Locked = v == "yes"
			case "Type":
				s.Type = v
			case "Leader":
				if pid, err := strconv.Atoi(v); err == nil {
					s.LeaderPID = pid
				}
			}
		}
		sessions = append(sessions, s)
	}
	return sessions, nil
}

func isAnyDisplayOn() bool {
	matches, err := filepath.Glob("/sys/class/drm/card*-*/dpms")
	if err != nil || len(matches) == 0 {
		return true
	}
	for _, p := range matches {
		raw, err := os.ReadFile(p)
		if err == nil && strings.EqualFold(strings.TrimSpace(string(raw)), "On") {
			return true
		}
	}
	return false
}

func lookupHomeDir(username string) string {
	u, err := user.Lookup(username)
	if err != nil {
		return ""
	}
	return u.HomeDir
}

func hostModel() string {
	if raw, err := os.ReadFile("/sys/devices/virtual/dmi/id/product_name"); err == nil {
		if s := strings.TrimSpace(string(raw)); s != "" {
			return s
		}
	}
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "Linux Desktop"
}

func readOSPrettyName() string {
	raw, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "Linux"
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if after, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			return strings.Trim(after, "\"")
		}
	}
	return "Linux"
}

type updateState struct {
	mu             sync.Mutex
	applied        bool
	appliedVersion string
}

func checkAndApplyLinuxUpdate(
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
		log.Printf("auto-update: downloading %s (%s)", manifest.Version, manifest.Target)
		return updater.Apply(checkCtx, client, manifest, installDir, auth, false)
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

	ctlPath := filepath.Join(installDir, "phonemonctl")
	if _, statErr := os.Stat(ctlPath); statErr == nil {
		bridgeCtx, bridgeCancel := context.WithTimeout(context.Background(), 30*time.Second)
		// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- ctlPath names the sibling phonemonctl binary in the root-owned install directory that updater.Apply verifies.
		out, bridgeErr := exec.CommandContext(bridgeCtx, ctlPath, "install-bridges", "-root", "/").CombinedOutput()
		bridgeCancel()
		if bridgeErr != nil {
			log.Printf("auto-update: install-bridges failed: %v (%s)", bridgeErr, strings.TrimSpace(string(out)))
		} else if _, lookErr := exec.LookPath("systemctl"); lookErr == nil {
			reloadCtx, reloadCancel := context.WithTimeout(context.Background(), 15*time.Second)
			if rOut, rErr := exec.CommandContext(reloadCtx, "systemctl", "daemon-reload").CombinedOutput(); rErr != nil {
				log.Printf("auto-update: systemctl daemon-reload failed: %v (%s)", rErr, strings.TrimSpace(string(rOut)))
			}
			reloadCancel()
		}
	}

	log.Printf("auto-update: installed %s, stopping daemon for systemd restart", manifest.Version)
	return true, manifest.Version, nil
}

func runAutoUpdateLoop(
	ctx context.Context,
	cancelDaemon context.CancelFunc,
	state *updateState,
	coord *runner.Coordinator,
	cfg config.Config,
	st *store.Store,
	client *syncclient.Client,
	signers map[string]crypto.Signer,
) {
	check := func() bool {
		updated, _, err := checkAndApplyLinuxUpdate(ctx, state, coord, cfg, st, client, signers)
		if err != nil {
			log.Printf("auto-update failed: %v", err)
			return false
		}
		if !updated {
			return false
		}
		cancelDaemon()
		return true
	}

	// Wait briefly after startup before the first check, then poll every 6 hours.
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
