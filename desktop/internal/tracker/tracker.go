// Package tracker converts live desktop state transitions into chunked PhoneMon sessions.
// It enforces strict user allowlist gating so unmonitored accounts produce zero telemetry.
package tracker

import (
	"fmt"
	"sync"

	"phone_mon/desktop/internal/wire"
)

// MinSessionMs discards sub-second transient focus glitches.
const MinSessionMs int64 = 1000

// Snapshot holds completed sessions flushed for one monitored device.
type Snapshot struct {
	AppSessions     []wire.AppSession
	PipSessions     []wire.PipSession
	MediaSessions   []wire.MediaSession
	HotspotSessions []wire.HotspotSession
}

// MediaKey identifies one active media stream.
type MediaKey struct {
	PackageName string
	AppLabel    string
	ScreenState string
	AudioOutput string
	MediaTitle  string
	MediaArtist string
}

type activeApp struct {
	packageName string
	appLabel    string
	startMs     int64
}

type activePip struct {
	pipPackage    string
	pipAppLabel   string
	underPackage  string
	underAppLabel string
	source        string
	startMs       int64
}

type activeMedia struct {
	key     MediaKey
	startMs int64
}

type activeHotspot struct {
	source  string
	startMs int64
}

type userState struct {
	deviceID   string
	screenOn   *int64
	foreground *activeApp
	pip        *activePip
	media      map[string]*activeMedia // keyed by packageName
	hotspot    *activeHotspot
	completed  Snapshot
	seq        uint64
}

// Engine tracks open telemetry intervals across allowlisted desktop users.
type Engine struct {
	mu      sync.Mutex
	allowed map[string]string     // accountID -> deviceID
	users   map[string]*userState // deviceID -> state
}

// NewEngine creates a session tracker restricted to allowedAccounts (accountID -> deviceID).
func NewEngine(allowedAccounts map[string]string) *Engine {
	allowCopy := make(map[string]string, len(allowedAccounts))
	users := make(map[string]*userState, len(allowedAccounts))
	for acct, devID := range allowedAccounts {
		allowCopy[acct] = devID
		users[devID] = &userState{
			deviceID: devID,
			media:    make(map[string]*activeMedia),
		}
	}
	return &Engine{
		allowed: allowCopy,
		users:   users,
	}
}

func (e *Engine) stateForAccountLocked(accountID string) (*userState, bool) {
	devID, ok := e.allowed[accountID]
	if !ok {
		return nil, false
	}
	st, ok := e.users[devID]
	return st, ok
}

func (u *userState) nextID(prefix string, startMs int64) string {
	u.seq++
	return fmt.Sprintf("%s-%d-%d", prefix, startMs, u.seq)
}

// SetScreenActive updates screen-active state for accountID.
// The engine ignores unlisted accounts to preserve parent and admin privacy.
func (e *Engine) SetScreenActive(accountID string, active bool, nowMs int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	u, ok := e.stateForAccountLocked(accountID)
	if !ok {
		return
	}
	if active {
		if u.screenOn == nil {
			t := nowMs
			u.screenOn = &t
		}
		return
	}
	u.closeScreenAndForeground(nowMs)
}

// SetForeground updates the active foreground application for accountID.
func (e *Engine) SetForeground(accountID, packageName, appLabel string, nowMs int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	u, ok := e.stateForAccountLocked(accountID)
	if !ok {
		return
	}
	if packageName == "" {
		u.closeForeground(nowMs)
		return
	}
	if u.foreground != nil && u.foreground.packageName == packageName {
		if appLabel != "" {
			u.foreground.appLabel = appLabel
		}
		return
	}
	u.closeForeground(nowMs)
	u.foreground = &activeApp{
		packageName: packageName,
		appLabel:    appLabel,
		startMs:     nowMs,
	}
}

// SetPip updates the active floating PiP or media-overlap state for accountID.
func (e *Engine) SetPip(accountID, pipPkg, pipLabel, underPkg, underLabel, source string, nowMs int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	u, ok := e.stateForAccountLocked(accountID)
	if !ok {
		return
	}
	if pipPkg == "" {
		u.closePip(nowMs)
		return
	}
	if u.pip != nil &&
		u.pip.pipPackage == pipPkg &&
		u.pip.underPackage == underPkg &&
		u.pip.source == source {
		return
	}
	u.closePip(nowMs)
	u.pip = &activePip{
		pipPackage:    pipPkg,
		pipAppLabel:   pipLabel,
		underPackage:  underPkg,
		underAppLabel: underLabel,
		source:        source,
		startMs:       nowMs,
	}
}

// SetMedia updates or stops one media stream for accountID.
func (e *Engine) SetMedia(accountID string, key MediaKey, playing bool, nowMs int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	u, ok := e.stateForAccountLocked(accountID)
	if !ok || key.PackageName == "" {
		return
	}
	existing, has := u.media[key.PackageName]
	if !playing {
		if has {
			u.closeMediaKey(key.PackageName, nowMs)
		}
		return
	}
	if has && existing.key == key {
		return
	}
	if has {
		u.closeMediaKey(key.PackageName, nowMs)
	}
	u.media[key.PackageName] = &activeMedia{
		key:     key,
		startMs: nowMs,
	}
}

// SetHotspot updates Wi-Fi hotspot or tethering state attributed to accountID.
func (e *Engine) SetHotspot(accountID string, active bool, source string, nowMs int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	u, ok := e.stateForAccountLocked(accountID)
	if !ok {
		return
	}
	if !active {
		u.closeHotspot(nowMs)
		return
	}
	if u.hotspot != nil && u.hotspot.source == source {
		return
	}
	u.closeHotspot(nowMs)
	u.hotspot = &activeHotspot{
		source:  source,
		startMs: nowMs,
	}
}

// CloseUserSession closes all open intervals for accountID (on logout, sleep, or shutdown).
func (e *Engine) CloseUserSession(accountID string, nowMs int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	u, ok := e.stateForAccountLocked(accountID)
	if !ok {
		return
	}
	u.closeScreenAndForeground(nowMs)
	for pkg := range u.media {
		u.closeMediaKey(pkg, nowMs)
	}
	u.closeHotspot(nowMs)
}

// CloseAll closes all open intervals for every allowlisted user (on system sleep or shutdown).
func (e *Engine) CloseAll(nowMs int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, u := range e.users {
		u.closeScreenAndForeground(nowMs)
		for pkg := range u.media {
			u.closeMediaKey(pkg, nowMs)
		}
		u.closeHotspot(nowMs)
	}
}

// FlushAndChunk splits open sessions at nowMs so no session exceeds the report interval.
// It returns all completed sessions for deviceID and prevents backdated-start alerts.
func (e *Engine) FlushAndChunk(deviceID string, nowMs int64) Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	u, ok := e.users[deviceID]
	if !ok {
		return Snapshot{}
	}

	if u.screenOn != nil {
		if nowMs < *u.screenOn {
			t := nowMs
			u.screenOn = &t
		} else if nowMs-*u.screenOn >= MinSessionMs {
			start := *u.screenOn
			u.completed.AppSessions = append(u.completed.AppSessions, wire.AppSession{
				ID:          u.nextID("scr", start),
				PackageName: "system.screen_on",
				AppLabel:    "Screen On",
				StartMs:     start,
				EndMs:       nowMs,
				Category:    "screen_on",
			})
			t := nowMs
			u.screenOn = &t
		}
	}
	if u.foreground != nil {
		if nowMs < u.foreground.startMs {
			u.foreground.startMs = nowMs
		} else if nowMs-u.foreground.startMs >= MinSessionMs {
			u.completed.AppSessions = append(u.completed.AppSessions, wire.AppSession{
				ID:          u.nextID("fg", u.foreground.startMs),
				PackageName: u.foreground.packageName,
				AppLabel:    u.foreground.appLabel,
				StartMs:     u.foreground.startMs,
				EndMs:       nowMs,
				Category:    "foreground",
			})
			u.foreground.startMs = nowMs
		}
	}
	if u.pip != nil {
		if nowMs < u.pip.startMs {
			u.pip.startMs = nowMs
		} else if nowMs-u.pip.startMs >= MinSessionMs {
			u.completed.PipSessions = append(u.completed.PipSessions, wire.PipSession{
				ID:            u.nextID("pip", u.pip.startMs),
				PipPackage:    u.pip.pipPackage,
				PipAppLabel:   u.pip.pipAppLabel,
				UnderPackage:  u.pip.underPackage,
				UnderAppLabel: u.pip.underAppLabel,
				StartMs:       u.pip.startMs,
				EndMs:         nowMs,
				Source:        u.pip.source,
			})
			u.pip.startMs = nowMs
		}
	}
	for _, m := range u.media {
		if nowMs < m.startMs {
			m.startMs = nowMs
		} else if nowMs-m.startMs >= MinSessionMs {
			u.completed.MediaSessions = append(u.completed.MediaSessions, wire.MediaSession{
				ID:          u.nextID("med", m.startMs),
				PackageName: m.key.PackageName,
				AppLabel:    m.key.AppLabel,
				StartMs:     m.startMs,
				EndMs:       nowMs,
				ScreenState: m.key.ScreenState,
				AudioOutput: m.key.AudioOutput,
				MediaTitle:  m.key.MediaTitle,
				MediaArtist: m.key.MediaArtist,
			})
			m.startMs = nowMs
		}
	}
	if u.hotspot != nil {
		if nowMs < u.hotspot.startMs {
			u.hotspot.startMs = nowMs
		} else if nowMs-u.hotspot.startMs >= MinSessionMs {
			u.completed.HotspotSessions = append(u.completed.HotspotSessions, wire.HotspotSession{
				ID:      u.nextID("hs", u.hotspot.startMs),
				StartMs: u.hotspot.startMs,
				EndMs:   nowMs,
				Source:  u.hotspot.source,
			})
			u.hotspot.startMs = nowMs
		}
	}

	out := u.completed
	u.completed = Snapshot{}
	return out
}

func (u *userState) closeScreenAndForeground(nowMs int64) {
	if u.screenOn != nil {
		if nowMs-*u.screenOn >= MinSessionMs {
			u.completed.AppSessions = append(u.completed.AppSessions, wire.AppSession{
				ID:          u.nextID("scr", *u.screenOn),
				PackageName: "system.screen_on",
				AppLabel:    "Screen On",
				StartMs:     *u.screenOn,
				EndMs:       nowMs,
				Category:    "screen_on",
			})
		}
		u.screenOn = nil
	}
	u.closeForeground(nowMs)
	u.closePip(nowMs)
}

func (u *userState) closeForeground(nowMs int64) {
	if u.foreground == nil {
		return
	}
	if nowMs-u.foreground.startMs >= MinSessionMs {
		u.completed.AppSessions = append(u.completed.AppSessions, wire.AppSession{
			ID:          u.nextID("fg", u.foreground.startMs),
			PackageName: u.foreground.packageName,
			AppLabel:    u.foreground.appLabel,
			StartMs:     u.foreground.startMs,
			EndMs:       nowMs,
			Category:    "foreground",
		})
	}
	u.foreground = nil
}

func (u *userState) closePip(nowMs int64) {
	if u.pip == nil {
		return
	}
	if nowMs-u.pip.startMs >= MinSessionMs {
		u.completed.PipSessions = append(u.completed.PipSessions, wire.PipSession{
			ID:            u.nextID("pip", u.pip.startMs),
			PipPackage:    u.pip.pipPackage,
			PipAppLabel:   u.pip.pipAppLabel,
			UnderPackage:  u.pip.underPackage,
			UnderAppLabel: u.pip.underAppLabel,
			StartMs:       u.pip.startMs,
			EndMs:         nowMs,
			Source:        u.pip.source,
		})
	}
	u.pip = nil
}

func (u *userState) closeMediaKey(pkg string, nowMs int64) {
	m, ok := u.media[pkg]
	if !ok {
		return
	}
	if nowMs-m.startMs >= MinSessionMs {
		u.completed.MediaSessions = append(u.completed.MediaSessions, wire.MediaSession{
			ID:          u.nextID("med", m.startMs),
			PackageName: m.key.PackageName,
			AppLabel:    m.key.AppLabel,
			StartMs:     m.startMs,
			EndMs:       nowMs,
			ScreenState: m.key.ScreenState,
			AudioOutput: m.key.AudioOutput,
			MediaTitle:  m.key.MediaTitle,
			MediaArtist: m.key.MediaArtist,
		})
	}
	delete(u.media, pkg)
}

func (u *userState) closeHotspot(nowMs int64) {
	if u.hotspot == nil {
		return
	}
	if nowMs-u.hotspot.startMs >= MinSessionMs {
		u.completed.HotspotSessions = append(u.completed.HotspotSessions, wire.HotspotSession{
			ID:      u.nextID("hs", u.hotspot.startMs),
			StartMs: u.hotspot.startMs,
			EndMs:   nowMs,
			Source:  u.hotspot.source,
		})
	}
	u.hotspot = nil
}
