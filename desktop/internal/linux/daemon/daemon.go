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
	"phone_mon/desktop/internal/runner"
	"phone_mon/desktop/internal/store"
	"phone_mon/desktop/internal/syncclient"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/updater"
	"phone_mon/desktop/internal/version"
)

const (
	ActivitySockPath = "/run/phonemon/activity.sock"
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
	killCount   int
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
	var pendingAlertsMu sync.Mutex
	pendingAlerts := make(map[string][]string) // deviceID -> alerts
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

	addAlert := func(deviceID, alert string) {
		pendingAlertsMu.Lock()
		defer pendingAlertsMu.Unlock()
		pendingAlerts[deviceID] = append(pendingAlerts[deviceID], alert)
	}
	drainAlerts := func(deviceID string) []string {
		pendingAlertsMu.Lock()
		defer pendingAlertsMu.Unlock()
		out := pendingAlerts[deviceID]
		delete(pendingAlerts, deviceID)
		return out
	}

	// 2. Watch CLOCK_REALTIME jumps to detect manual clock edits and NTP corrections.
	go func() {
		if err := sysclock.WatchClockSet(runCtx, func() {
			for _, u := range cfg.MonitoredUsers {
				health := evaluateHelperHealth(&helpersMu, helpers, u.AccountID, clk.WallNowMs())
				if err := coord.FlushAndRecord(runCtx, u, "periodic", health, nil); err != nil {
					log.Printf("clock-jump flush %s failed: %v", u.DeviceID, err)
				}
			}
		}); err != nil && runCtx.Err() == nil {
			log.Printf("clock watcher stopped: %v", err)
		}
	}()

	// 3. Record a boot check for each allowlisted user to detect backward BIOS clock edits.
	for _, u := range cfg.MonitoredUsers {
		bootHealth := runner.HealthStatus{
			SessionMonitorOK:  true,
			MediaHelperOK:     false,
			WindowTrackerOK:   false,
			ServiceWatchdogOK: true,
		}
		if err := coord.FlushAndRecord(runCtx, u, "boot", bootHealth, nil); err != nil {
			log.Printf("boot flush %s failed: %v", u.DeviceID, err)
		}
	}

	if err := sdNotify("READY=1\n"); err != nil {
		log.Printf("systemd ready notify failed: %v", err)
	}
	var mainLoopHeartbeat atomic.Int64
	mainLoopHeartbeat.Store(time.Now().UnixNano())
	startWatchdog(runCtx, &mainLoopHeartbeat)

	if !cfg.AutoUpdateDisabled {
		go runAutoUpdateLoop(runCtx, stop, cfg, st, client, signers)
	}

	pollTicker := time.NewTicker(5 * time.Second)
	defer pollTicker.Stop()

	reportInterval := time.Duration(cfg.ReportIntervalMinutes) * time.Minute
	reportTicker := time.NewTicker(reportInterval)
	defer reportTicker.Stop()

	activeByUID := make(map[string]bool)

	for {
		select {
		case <-runCtx.Done():
			// Record a clean shutdown heartbeat for each allowlisted user.
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			for _, u := range cfg.MonitoredUsers {
				health := evaluateHelperHealth(&helpersMu, helpers, u.AccountID, clk.WallNowMs())
				if err := coord.HandleLifecycleTransition(shutdownCtx, u, "shutdown", health); err != nil {
					log.Printf("shutdown heartbeat %s failed: %v", u.DeviceID, err)
				}
			}
			cancel()
			return nil

		case <-pollTicker.C:
			mainLoopHeartbeat.Store(time.Now().UnixNano())
			nowMs := clk.WallNowMs()
			sessions, sessErr := queryLogindSessions(runCtx)
			if sessErr != nil {
				if runCtx.Err() == nil {
					log.Printf("query logind sessions failed: %v", sessErr)
				}
				continue
			}
			dpmsOn := isAnyDisplayOn()
			netSnap := netwatch.ScanSysfs("/sys/class/net")

			seenActive := make(map[string]bool)
			for _, sess := range sessions {
				u, monitored := cfg.FindByAccountID(sess.UID)
				if !monitored {
					// Enforce strict privacy: skip unmonitored parent and admin sessions.
					continue
				}
				seenActive[sess.UID] = true
				screenActiveMu.Lock()
				userIdle := idleByUID[sess.UID]
				screenActive := sess.Active && !sess.Locked && dpmsOn && !userIdle
				screenActiveByUID[sess.UID] = screenActive
				screenActiveMu.Unlock()
				eng.SetScreenActive(sess.UID, screenActive, nowMs)

				// Gate network hotspot attribution on the active allowlisted user.
				if sess.Active && !sess.Locked && netSnap.HotspotActive {
					eng.SetHotspot(sess.UID, true, netSnap.HotspotSource, nowMs)
				} else {
					eng.SetHotspot(sess.UID, false, "", nowMs)
				}
				if sess.Active && len(netSnap.VPNBypassIfaces) > 0 {
					addAlert(u.DeviceID, "linux_vpn_bypass:"+strings.Join(netSnap.VPNBypassIfaces, ","))
				}

				// Audit compositor environment variables and user extension shadowing.
				if sess.Type == "wayland" || sess.Type == "x11" {
					if sess.LeaderPID > 0 {
						for _, alert := range auditSessionLeaderEnv(sess.LeaderPID) {
							addAlert(u.DeviceID, alert)
						}
					}
					if homeDir := lookupHomeDir(u.Username); homeDir != "" {
						for _, sh := range procmeta.CheckUserExtensionShadow(homeDir, bridges.GNOMEExtensionUUID, bridges.KWinScriptID) {
							addAlert(u.DeviceID, sh)
						}
					}
					ensureHelperRunning(runCtx, &helpersMu, helpers, u, eng, isScreenActive, setUserIdle, addAlert, clk)
				} else if sess.Active && (sess.Type == "tty" || sess.Type == "unspecified") {
					eng.SetForeground(sess.UID, "linux."+sess.Type, strings.ToUpper(sess.Type)+" Session", nowMs)
				}
			}

			// Detect logouts of previously active allowlisted users.
			for uid, wasActive := range activeByUID {
				if wasActive && !seenActive[uid] {
					screenActiveMu.Lock()
					delete(idleByUID, uid)
					delete(screenActiveByUID, uid)
					screenActiveMu.Unlock()
					if u, ok := cfg.FindByAccountID(uid); ok {
						health := evaluateHelperHealth(&helpersMu, helpers, uid, nowMs)
						stopHelper(&helpersMu, helpers, uid)
						if err := coord.HandleLifecycleTransition(runCtx, u, "user_logout", health); err != nil {
							log.Printf("logout heartbeat %s failed: %v", u.DeviceID, err)
						}
					}
				}
			}
			activeByUID = seenActive
			mainLoopHeartbeat.Store(time.Now().UnixNano())

		case <-reportTicker.C:
			mainLoopHeartbeat.Store(time.Now().UnixNano())
			for _, u := range cfg.MonitoredUsers {
				if !activeByUID[u.AccountID] {
					// Skip periodic heartbeats while the user stays logged out.
					// This prevents leaking parent PC power-on times into child timelines.
					continue
				}
				health := evaluateHelperHealth(&helpersMu, helpers, u.AccountID, clk.WallNowMs())
				alerts := drainAlerts(u.DeviceID)
				if err := coord.FlushAndRecord(runCtx, u, "periodic", health, alerts); err != nil {
					log.Printf("flush %s failed: %v", u.DeviceID, err)
					continue
				}
				syncCtx, syncCancel := context.WithTimeout(runCtx, 30*time.Second)
				syncErr := coord.SyncUser(syncCtx, u)
				syncCancel()
				if syncErr != nil {
					log.Printf("sync %s failed: %v", u.DeviceID, syncErr)
				}
				mainLoopHeartbeat.Store(time.Now().UnixNano())
			}
		}
	}
}

func auditSessionLeaderEnv(pid int) []string {
	pidStr := strconv.Itoa(pid)
	rawEnv, err := os.ReadFile(filepath.Join("/proc", pidStr, "environ"))
	if err != nil {
		return nil
	}
	comm := "session-leader"
	if rawComm, err := os.ReadFile(filepath.Join("/proc", pidStr, "comm")); err == nil {
		if trimmed := strings.TrimSpace(string(rawComm)); trimmed != "" {
			comm = trimmed
		}
	}
	return procmeta.AuditCompositorEnv(comm, procmeta.ReadProcEnviron(rawEnv))
}

func ensureHelperRunning(
	ctx context.Context,
	mu *sync.Mutex,
	helpers map[string]*helperHandle,
	u config.MonitoredUser,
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
		stalled := existing.lastAliveMs > 0 && clk.WallNowMs()-existing.lastAliveMs > 30_000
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
	cmd := exec.CommandContext(hCtx, exe, "--helper")
	cmd.ExtraFiles = []*os.File{childFile} // Inherited as fd 3 in child.
	cmd.Env = []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"XDG_RUNTIME_DIR=/run/user/" + u.AccountID,
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/" + u.AccountID + "/bus",
		"HOME=" + lookupHomeDir(u.Username),
	}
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
		lastAliveMs: clk.WallNowMs(),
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
		for sc.Scan() {
			var ev ipc.HelperEvent
			if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
				continue
			}
			nowMs := clk.WallNowMs()
			hh.mu.Lock()
			hh.lastAliveMs = nowMs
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
				setUserIdle(u.AccountID, ev.IdleMs >= linuxIdleThresholdMs, nowMs)
			case "focus":
				id := resolvePIDInRoot(ev.PID, ev.AppID, ev.WMClass)
				eng.SetForeground(u.AccountID, id.PackageName, id.AppLabel, nowMs)
				if id.NestedCompositor {
					addAlert(u.DeviceID, "linux_nested_compositor:"+id.PackageName)
				}
				if ev.KeepAbove {
					eng.SetPip(u.AccountID, id.PackageName, id.AppLabel, "", "", "accessibility", nowMs)
				} else {
					eng.SetPip(u.AccountID, "", "", "", "", "", nowMs)
				}
			case "media":
				id := resolvePIDInRoot(ev.PID, ev.AppID, "")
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
				}, ev.Playing, nowMs)
			}
		}
	}()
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

func resolvePIDInRoot(pid int, appID, wmClass string) procmeta.AppIdentity {
	var exePath, cgroup string
	var env map[string]string
	if pid > 0 {
		pidStr := strconv.Itoa(pid)
		if exe, err := os.Readlink(filepath.Join("/proc", pidStr, "exe")); err == nil {
			exePath = exe
		}
		if raw, err := os.ReadFile(filepath.Join("/proc", pidStr, "cgroup")); err == nil {
			cgroup = string(raw)
		}
		if raw, err := os.ReadFile(filepath.Join("/proc", pidStr, "environ")); err == nil {
			env = procmeta.ReadProcEnviron(raw)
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

func runAutoUpdateLoop(
	ctx context.Context,
	cancelDaemon context.CancelFunc,
	cfg config.Config,
	st *store.Store,
	client *syncclient.Client,
	signers map[string]crypto.Signer,
) {
	check := func() bool {
		exePath, err := os.Executable()
		if err != nil {
			log.Printf("auto-update: resolve executable: %v", err)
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
			log.Printf("auto-update check failed: %v", err)
			return false
		}
		if !available {
			return false
		}

		log.Printf("auto-update: downloading %s (%s)", manifest.Version, manifest.Target)
		if err := updater.Apply(checkCtx, client, manifest, installDir, auth, false); err != nil {
			log.Printf("auto-update apply failed: %v", err)
			return false
		}

		ctlPath := filepath.Join(installDir, "phonemonctl")
		if _, statErr := os.Stat(ctlPath); statErr == nil {
			bridgeCtx, bridgeCancel := context.WithTimeout(context.Background(), 30*time.Second)
			if out, bridgeErr := exec.CommandContext(bridgeCtx, ctlPath, "install-bridges", "-root", "/").CombinedOutput(); bridgeErr != nil {
				log.Printf("auto-update: install-bridges failed: %v (%s)", bridgeErr, strings.TrimSpace(string(out)))
			}
			bridgeCancel()
		}

		log.Printf("auto-update: installed %s; stopping daemon for systemd restart", manifest.Version)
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
