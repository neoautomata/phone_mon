// Package localui implements the unprivileged local status UI, IPC control protocol,
// and system tray icons for Windows and Linux desktop clients.
package localui

import (
	"context"
	"sync"
	"time"

	"phone_mon/desktop/internal/store"
)

const (
	ActionStatus        = "status"
	ActionActivity      = "activity"
	ActionSyncNow       = "sync_now"
	ActionTriggerUpdate = "trigger_update"

	SyncNowCooldown       = 30 * time.Second
	TriggerUpdateCooldown = 5 * time.Minute
)

// ControlRequest is one newline-delimited JSON command sent over authenticated local IPC.
type ControlRequest struct {
	Action string `json:"action"`
}

// StatusSnapshot holds non-sensitive user-facing monitoring status for the calling user.
// It intentionally omits tamper-oracle details such as DB seal status, integrity alerts,
// sequence numbers, pending/held row counts, and raw server rejection messages.
type StatusSnapshot struct {
	DeviceLabel           string `json:"device_label"`
	AppVersion            string `json:"app_version"`
	ReportIntervalMinutes int    `json:"report_interval_minutes"`
	Healthy               bool   `json:"healthy"`
	LastSyncMs            int64  `json:"last_sync_ms"`
	LastSyncOK            bool   `json:"last_sync_ok"`
	AutoUpdateEnabled     bool   `json:"auto_update_enabled"`
}

// ActionResult reports the coarse user-facing outcome of sync_now or trigger_update.
type ActionResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// ControlResponse carries the authenticated response for one local IPC control request.
type ControlResponse struct {
	Monitored bool                        `json:"monitored"`
	Status    *StatusSnapshot             `json:"status,omitempty"`
	Activity  *store.LocalActivitySummary `json:"activity,omitempty"`
	Action    *ActionResult               `json:"action,omitempty"`
	Error     string                      `json:"error,omitempty"`
}

// Client sends authenticated local IPC commands to PhoneMonService or phonemon-agentd.
type Client interface {
	Do(ctx context.Context, req ControlRequest) (ControlResponse, error)
}

// ControlHandler handles one authenticated local IPC request for accountID (UID or SID).
type ControlHandler func(ctx context.Context, accountID string, req ControlRequest) ControlResponse

// ActionLimiter enforces per-device cooldowns on user-triggered sync and update actions.
type ActionLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time
	now  func() time.Time
}

// NewActionLimiter creates a rate limiter using now (or time.Now when nil).
func NewActionLimiter(now func() time.Time) *ActionLimiter {
	if now == nil {
		now = time.Now
	}
	return &ActionLimiter{
		last: make(map[string]time.Time),
		now:  now,
	}
}

// Allow reports whether key may execute now and records the execution time when allowed.
func (l *ActionLimiter) Allow(key string, cooldown time.Duration) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if prev, ok := l.last[key]; ok {
		elapsed := now.Sub(prev)
		if elapsed < cooldown {
			return false, cooldown - elapsed
		}
	}
	l.last[key] = now
	return true, 0
}
