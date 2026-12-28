package wire

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	MaxSessionsPerReport   = 20000
	MaxHeartbeatsPerReport = 5000
	MaxIntegrityAlerts     = 16
	MaxSessionDurationMs   = 24 * 60 * 60 * 1000

	MinMobileReportIntervalMinutes  = 5
	MinDesktopReportIntervalMinutes = 1
	MaxReportIntervalMinutes        = 1440

	maxFieldBytes = 256
)

var validDeviceIDRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

// ValidPipSource reports whether source is accepted by phonemon-server for pip_sessions.
func ValidPipSource(source string) bool {
	return source == "accessibility" || source == "media_overlap"
}

// ValidHotspotSource reports whether source is accepted by phonemon-server for hotspot_sessions.
func ValidHotspotSource(source string) bool {
	switch source {
	case "broadcast", "interface", "notification":
		return true
	default:
		return false
	}
}

// ValidHeartbeatSource reports whether source is accepted by phonemon-server for heartbeats.
func ValidHeartbeatSource(source string) bool {
	switch source {
	case "", "periodic", "boot", "sync", "manual", "shutdown", "sleep", "wake", "user_login", "user_logout", "lock", "unlock", "update":
		return true
	default:
		return false
	}
}

// Validate verifies that a desktop ReportBatch satisfies the phonemon-server ingest contract.
func (b *ReportBatch) Validate() error {
	if strings.TrimSpace(b.BatchID) == "" || len(b.BatchID) > 128 {
		return errors.New("batch_id must contain 1 to 128 characters")
	}
	if !validDeviceIDRe.MatchString(b.DeviceID) {
		return errors.New("device_id must match [a-zA-Z0-9._-]{1,64}")
	}
	if len(b.DeviceLabel) > 128 {
		return errors.New("device_label must not exceed 128 characters")
	}
	if b.SentAtMs <= 0 {
		return errors.New("sent_at_ms must be positive")
	}
	total := len(b.AppSessions) + len(b.PipSessions) + len(b.MediaSessions) + len(b.HotspotSessions)
	if total > MaxSessionsPerReport {
		return fmt.Errorf("report contains %d sessions, which exceeds limit %d", total, MaxSessionsPerReport)
	}
	if len(b.IntegrityAlerts) > MaxIntegrityAlerts {
		return fmt.Errorf("report contains %d integrity alerts, which exceeds limit %d", len(b.IntegrityAlerts), MaxIntegrityAlerts)
	}
	for i, alert := range b.IntegrityAlerts {
		if strings.TrimSpace(alert) == "" || len(alert) > maxFieldBytes {
			return fmt.Errorf("integrity_alerts[%d]: alert must contain 1 to 256 characters", i)
		}
	}
	for i, s := range b.AppSessions {
		if err := validateInterval(s.ID, s.StartMs, s.EndMs); err != nil {
			return fmt.Errorf("app_sessions[%d]: %w", i, err)
		}
		if strings.TrimSpace(s.PackageName) == "" || len(s.PackageName) > maxFieldBytes {
			return fmt.Errorf("app_sessions[%d]: package_name is not valid", i)
		}
		if len(s.AppLabel) > maxFieldBytes {
			return fmt.Errorf("app_sessions[%d]: app_label must not exceed %d bytes", i, maxFieldBytes)
		}
		if s.Category != "foreground" && s.Category != "screen_on" {
			return fmt.Errorf("app_sessions[%d]: category must be foreground or screen_on", i)
		}
	}
	for i, s := range b.PipSessions {
		if err := validateInterval(s.ID, s.StartMs, s.EndMs); err != nil {
			return fmt.Errorf("pip_sessions[%d]: %w", i, err)
		}
		if strings.TrimSpace(s.PipPackage) == "" || len(s.PipPackage) > maxFieldBytes {
			return fmt.Errorf("pip_sessions[%d]: pip_package is not valid", i)
		}
		if len(s.PipAppLabel) > maxFieldBytes || len(s.UnderPackage) > maxFieldBytes || len(s.UnderAppLabel) > maxFieldBytes {
			return fmt.Errorf("pip_sessions[%d]: field exceeds %d bytes", i, maxFieldBytes)
		}
		if !ValidPipSource(s.Source) {
			return fmt.Errorf("pip_sessions[%d]: source %q must be accessibility or media_overlap", i, s.Source)
		}
	}
	for i, s := range b.MediaSessions {
		if err := validateInterval(s.ID, s.StartMs, s.EndMs); err != nil {
			return fmt.Errorf("media_sessions[%d]: %w", i, err)
		}
		if strings.TrimSpace(s.PackageName) == "" || len(s.PackageName) > maxFieldBytes {
			return fmt.Errorf("media_sessions[%d]: package_name is not valid", i)
		}
		if len(s.AppLabel) > maxFieldBytes || len(s.MediaTitle) > maxFieldBytes || len(s.MediaArtist) > maxFieldBytes {
			return fmt.Errorf("media_sessions[%d]: field exceeds %d bytes", i, maxFieldBytes)
		}
		if s.ScreenState != "locked" && s.ScreenState != "screen_on" {
			return fmt.Errorf("media_sessions[%d]: screen_state must be locked or screen_on", i)
		}
		switch s.AudioOutput {
		case "earphones_bt", "earphones_wired", "speaker", "other":
		default:
			return fmt.Errorf("media_sessions[%d]: audio_output %q is not valid", i, s.AudioOutput)
		}
	}
	for i, s := range b.HotspotSessions {
		if err := validateInterval(s.ID, s.StartMs, s.EndMs); err != nil {
			return fmt.Errorf("hotspot_sessions[%d]: %w", i, err)
		}
		if !ValidHotspotSource(s.Source) {
			return fmt.Errorf("hotspot_sessions[%d]: source %q must be broadcast, interface, or notification", i, s.Source)
		}
	}
	if b.Heartbeat != nil {
		if err := validateHeartbeat(*b.Heartbeat); err != nil {
			return fmt.Errorf("heartbeat: %w", err)
		}
	}
	if len(b.Heartbeats) > MaxHeartbeatsPerReport {
		return fmt.Errorf("report contains %d heartbeats, which exceeds limit %d", len(b.Heartbeats), MaxHeartbeatsPerReport)
	}
	for i, hb := range b.Heartbeats {
		if err := validateHeartbeat(hb); err != nil {
			return fmt.Errorf("heartbeats[%d]: %w", i, err)
		}
	}
	return nil
}

func validateHeartbeat(hb Heartbeat) error {
	if hb.TimestampMs <= 0 {
		return errors.New("timestamp_ms must be positive")
	}
	if hb.AndroidSDK < 0 {
		return errors.New("android_sdk must not be negative")
	}
	if hb.ReportIntervalMinutes != 0 {
		minInterval := MinMobileReportIntervalMinutes
		if hb.DeviceClass == "desktop" || hb.Platform == "linux" || hb.Platform == "windows" {
			minInterval = MinDesktopReportIntervalMinutes
		}
		if hb.ReportIntervalMinutes < minInterval || hb.ReportIntervalMinutes > MaxReportIntervalMinutes {
			return fmt.Errorf("report_interval_minutes must be between %d and %d", minInterval, MaxReportIntervalMinutes)
		}
	}
	if len(hb.AppVersion) > maxFieldBytes || len(hb.DeviceModel) > maxFieldBytes || len(hb.Source) > maxFieldBytes || len(hb.OSVersion) > maxFieldBytes {
		return fmt.Errorf("heartbeat string field exceeds %d bytes", maxFieldBytes)
	}
	if !ValidHeartbeatSource(hb.Source) {
		return fmt.Errorf("heartbeat source %q is not valid", hb.Source)
	}
	switch hb.DeviceClass {
	case "", "mobile", "desktop":
	default:
		return errors.New("device_class must be mobile or desktop")
	}
	switch hb.Platform {
	case "", "android", "linux", "windows":
	default:
		return errors.New("platform must be android, linux, or windows")
	}
	return nil
}

func validateInterval(id string, startMs, endMs int64) error {
	if strings.TrimSpace(id) == "" || len(id) > 128 {
		return errors.New("id must contain 1 to 128 characters")
	}
	if startMs <= 0 || endMs <= startMs {
		return errors.New("end_ms must exceed start_ms and both must be positive")
	}
	if endMs-startMs > MaxSessionDurationMs {
		return errors.New("session duration must not exceed 24 hours")
	}
	return nil
}
