// Package model defines wire payloads, domain intervals, and validation rules.
package model

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	MaxBatchBytes          = 4 * 1024 * 1024
	MaxSessionsPerReport   = 20000
	MaxHeartbeatsPerReport = 5000
	MaxIntegrityAlerts     = 16
	MaxSessionDurationMs   = 24 * 60 * 60 * 1000

	MinMobileReportIntervalMinutes  = 5
	MinDesktopReportIntervalMinutes = 1
	MaxReportIntervalMinutes        = 1440
	DefaultReportIntervalMinutes    = 15

	maxFieldBytes = 256
)

var validDeviceIDRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

// ReportBatch carries telemetry intervals and device health from one Android client.
type ReportBatch struct {
	BatchID         string           `json:"batch_id"`
	DeviceID        string           `json:"device_id"`
	DeviceLabel     string           `json:"device_label"`
	SentAtMs        int64            `json:"sent_at_ms"`
	AppSessions     []AppSession     `json:"app_sessions"`
	PipSessions     []PipSession     `json:"pip_sessions"`
	MediaSessions   []MediaSession   `json:"media_sessions"`
	HotspotSessions []HotspotSession `json:"hotspot_sessions,omitempty"`
	Heartbeat       *Heartbeat       `json:"heartbeat,omitempty"`
	Heartbeats      []Heartbeat      `json:"heartbeats,omitempty"`
	IntegrityAlerts []string         `json:"integrity_alerts,omitempty"`
}

// AppSession records one foreground app or screen-active interval.
type AppSession struct {
	ID          string `json:"id"`
	DeviceID    string `json:"device_id,omitempty"`
	PackageName string `json:"package_name"`
	AppLabel    string `json:"app_label"`
	StartMs     int64  `json:"start_ms"`
	EndMs       int64  `json:"end_ms"`
	Category    string `json:"category"` // "foreground" or "screen_on"
}

// PipSession records one picture-in-picture overlap interval.
type PipSession struct {
	ID            string `json:"id"`
	DeviceID      string `json:"device_id,omitempty"`
	PipPackage    string `json:"pip_package"`
	PipAppLabel   string `json:"pip_app_label"`
	UnderPackage  string `json:"under_package"`
	UnderAppLabel string `json:"under_app_label"`
	StartMs       int64  `json:"start_ms"`
	EndMs         int64  `json:"end_ms"`
	Source        string `json:"source"` // "accessibility" or "media_overlap"
}

// MediaSession records one media playback interval with screen, audio, and track metadata.
type MediaSession struct {
	ID          string `json:"id"`
	DeviceID    string `json:"device_id,omitempty"`
	PackageName string `json:"package_name"`
	AppLabel    string `json:"app_label"`
	StartMs     int64  `json:"start_ms"`
	EndMs       int64  `json:"end_ms"`
	ScreenState string `json:"screen_state"` // "locked" or "screen_on"
	AudioOutput string `json:"audio_output"` // "earphones_bt", "earphones_wired", "speaker", or "other"
	MediaTitle  string `json:"media_title,omitempty"`
	MediaArtist string `json:"media_artist,omitempty"`
}

// HotspotSession records one Wi-Fi hotspot active interval.
type HotspotSession struct {
	ID       string `json:"id"`
	DeviceID string `json:"device_id,omitempty"`
	StartMs  int64  `json:"start_ms"`
	EndMs    int64  `json:"end_ms"`
	Source   string `json:"source"` // "broadcast", "interface", or "notification"
}

// Heartbeat records local permission status and device metadata.
type Heartbeat struct {
	DeviceID                  string `json:"device_id,omitempty"`
	TimestampMs               int64  `json:"timestamp_ms"`
	UsageAccessGranted        bool   `json:"usage_access_granted"`
	NotificationAccessGranted bool   `json:"notification_access_granted"`
	AccessibilityEnabled      bool   `json:"accessibility_enabled"`
	BatteryOptIgnored         bool   `json:"battery_opt_ignored"`
	AppVersion                string `json:"app_version"`
	AndroidSDK                int    `json:"android_sdk"`
	DeviceModel               string `json:"device_model"`
	ReportIntervalMinutes     int    `json:"report_interval_minutes,omitempty"`
	Source                    string `json:"source,omitempty"`       // "periodic", "boot", "sync", "manual", "shutdown", "sleep", "wake", "user_login", "user_logout", "lock", "unlock", or "update"
	DeviceClass               string `json:"device_class,omitempty"` // "", "mobile", or "desktop"
	Platform                  string `json:"platform,omitempty"`     // "", "android", "linux", or "windows"
	OSVersion                 string `json:"os_version,omitempty"`
}

// IsDesktop reports whether hb originates from a desktop or laptop agent.
func (hb Heartbeat) IsDesktop() bool {
	return IsDesktopDevice(hb.Platform, hb.DeviceClass)
}

// IsDesktopDevice reports whether platform or deviceClass identifies a desktop agent.
func IsDesktopDevice(platform, deviceClass string) bool {
	return deviceClass == "desktop" || platform == "linux" || platform == "windows"
}

// MinReportIntervalMinutes returns the minimum allowed report interval for a device platform.
func MinReportIntervalMinutes(platform, deviceClass string) int {
	if IsDesktopDevice(platform, deviceClass) {
		return MinDesktopReportIntervalMinutes
	}
	return MinMobileReportIntervalMinutes
}

// ValidateReportInterval verifies that interval falls within the platform's allowed bounds.
func ValidateReportInterval(interval int, platform, deviceClass string) error {
	minInterval := MinReportIntervalMinutes(platform, deviceClass)
	if interval < minInterval || interval > MaxReportIntervalMinutes {
		return fmt.Errorf("report_interval_minutes must be between %d and %d", minInterval, MaxReportIntervalMinutes)
	}
	return nil
}

// IsDesktopInactiveSource reports whether source marks a clean desktop inactive transition.
func IsDesktopInactiveSource(source string) bool {
	switch source {
	case "shutdown", "sleep", "user_logout":
		return true
	default:
		return false
	}
}

// ServerCheckin records one live HTTP contact observed by the server.
type ServerCheckin struct {
	DeviceID     string `json:"device_id"`
	ReceivedAtMs int64  `json:"received_at_ms"`
	Endpoint     string `json:"endpoint"` // "ping"
	ClientCertCN string `json:"client_cert_cn,omitempty"`
}

// DeviceSummary describes one monitored device and its latest heartbeat.
type DeviceSummary struct {
	DeviceID              string     `json:"device_id"`
	DeviceLabel           string     `json:"device_label"`
	ProfileID             string     `json:"profile_id,omitempty"`
	ClientCertCN          string     `json:"client_cert_cn,omitempty"`
	DeviceClass           string     `json:"device_class,omitempty"`
	Platform              string     `json:"platform,omitempty"`
	AppVersion            string     `json:"app_version,omitempty"`
	ReportIntervalMinutes int        `json:"report_interval_minutes,omitempty"`
	IrregularCheckins     bool       `json:"irregular_checkins"`
	LastSeenMs            int64      `json:"last_seen_ms"`
	Paired                bool       `json:"paired"`
	PairedAtMs            int64      `json:"paired_at_ms,omitempty"`
	HardwareBacked        bool       `json:"hardware_backed"`
	KeyFingerprint        string     `json:"key_fingerprint,omitempty"`
	LastSeq               uint64     `json:"last_seq,omitempty"`
	LatestHeartbeat       *Heartbeat `json:"latest_heartbeat,omitempty"`
}

// DeviceKeyRecord holds a paired device's public key and replay-protection counter.
type DeviceKeyRecord struct {
	DeviceID        string
	PublicKeySPKI   []byte
	KeyFingerprint  string
	HardwareBacked  bool
	AttestationJSON string
	PairedAtMs      int64
	LastSeq         uint64
}

// PairRequest carries the client's hardware public key and proof-of-possession signature.
type PairRequest struct {
	PairingToken        string   `json:"pairing_token"`
	DeviceID            string   `json:"device_id"`
	DeviceLabel         string   `json:"device_label"`
	PublicKeySPKIB64    string   `json:"public_key_spki_b64"`
	AttestationChainB64 []string `json:"attestation_chain_b64,omitempty"`
	HardwareBacked      bool     `json:"hardware_backed"`
	TimestampMs         int64    `json:"timestamp_ms"`
	SignatureB64        string   `json:"signature_b64"`
	AppVersion          string   `json:"app_version,omitempty"`
	Platform            string   `json:"platform,omitempty"`
	DeviceClass         string   `json:"device_class,omitempty"`
}

// TamperEvent records one rejected signature, replay, or unauthorized pairing attempt.
type TamperEvent struct {
	ID          int64  `json:"id"`
	DeviceID    string `json:"device_id"`
	TimestampMs int64  `json:"timestamp_ms"`
	EventType   string `json:"event_type"`
	Details     string `json:"details"`
}

// Profile groups one or more monitored devices under a single person.
type Profile struct {
	ProfileID   string          `json:"profile_id"`
	DisplayName string          `json:"display_name"`
	CreatedAtMs int64           `json:"created_at_ms"`
	Devices     []DeviceSummary `json:"devices"`
}

// ValidDeviceID reports whether id matches the allowed device identifier format.
func ValidDeviceID(id string) bool {
	return validDeviceIDRe.MatchString(id)
}

// ValidProfileID reports whether id matches the allowed profile identifier format.
func ValidProfileID(id string) bool {
	return validDeviceIDRe.MatchString(id)
}

// ValidateProfileName verifies that a profile display name is non-empty and within length limits.
func ValidateProfileName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || len(trimmed) > 128 {
		return errors.New("display_name must contain 1 to 128 characters")
	}
	return nil
}

// NormalizeClientCertCN extracts the Common Name from a bare CN or subject DN.
func NormalizeClientCertCN(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "/") {
		for _, part := range strings.Split(s[1:], "/") {
			if cn, ok := extractCNToken(part); ok {
				return cn
			}
		}
		return ""
	}
	if strings.Contains(s, "=") {
		for _, rdn := range splitUnescaped(s, ',') {
			for _, attr := range splitUnescaped(rdn, '+') {
				if cn, ok := extractCNToken(attr); ok {
					return cn
				}
			}
		}
		return ""
	}
	return s
}

func extractCNToken(part string) (string, bool) {
	part = strings.TrimLeft(part, " \t")
	if len(part) >= 3 && strings.EqualFold(part[:3], "CN=") {
		return unescapeRFC2253(part[3:]), true
	}
	return "", false
}

// unescapeRFC2253 trims unescaped boundary whitespace and decodes RFC 2253 backslash escapes.
func unescapeRFC2253(raw string) string {
	s := strings.TrimLeft(raw, " \t")
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		backslashes := 0
		for i := len(s) - 2; i >= 0 && s[i] == '\\'; i-- {
			backslashes++
		}
		if backslashes%2 == 1 {
			break
		}
		s = s[:len(s)-1]
	}
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case ',', '+', '\\', '"', '<', '>', ';', '=', ' ', '#':
				b.WriteByte(s[i+1])
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func splitUnescaped(s string, sep byte) []string {
	var parts []string
	start := 0
	escaped := false
	for i := 0; i < len(s); i++ {
		if escaped {
			escaped = false
			continue
		}
		if s[i] == '\\' {
			escaped = true
			continue
		}
		if s[i] == sep {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}

// Validate verifies batch identifiers, counts, and time ranges.
func (b *ReportBatch) Validate() error {
	if strings.TrimSpace(b.BatchID) == "" || len(b.BatchID) > 128 {
		return errors.New("batch_id must contain 1 to 128 characters")
	}
	if !ValidDeviceID(b.DeviceID) {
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
		if strings.TrimSpace(alert) == "" || len(alert) > 256 {
			return fmt.Errorf("integrity_alerts[%d]: alert must contain 1 to 256 characters", i)
		}
	}
	for i, s := range b.AppSessions {
		if err := validateInterval(s.ID, s.StartMs, s.EndMs); err != nil {
			return fmt.Errorf("app_sessions[%d]: %w", i, err)
		}
		if strings.TrimSpace(s.PackageName) == "" {
			return fmt.Errorf("app_sessions[%d]: package_name must not be empty", i)
		}
		if len(s.PackageName) > maxFieldBytes {
			return fmt.Errorf("app_sessions[%d]: package_name must not exceed %d bytes", i, maxFieldBytes)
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
		if strings.TrimSpace(s.PipPackage) == "" {
			return fmt.Errorf("pip_sessions[%d]: pip_package must not be empty", i)
		}
		if len(s.PipPackage) > maxFieldBytes {
			return fmt.Errorf("pip_sessions[%d]: pip_package must not exceed %d bytes", i, maxFieldBytes)
		}
		if len(s.PipAppLabel) > maxFieldBytes {
			return fmt.Errorf("pip_sessions[%d]: pip_app_label must not exceed %d bytes", i, maxFieldBytes)
		}
		if len(s.UnderPackage) > maxFieldBytes {
			return fmt.Errorf("pip_sessions[%d]: under_package must not exceed %d bytes", i, maxFieldBytes)
		}
		if len(s.UnderAppLabel) > maxFieldBytes {
			return fmt.Errorf("pip_sessions[%d]: under_app_label must not exceed %d bytes", i, maxFieldBytes)
		}
		if s.Source != "accessibility" && s.Source != "media_overlap" {
			return fmt.Errorf("pip_sessions[%d]: source must be accessibility or media_overlap", i)
		}
	}
	for i, s := range b.MediaSessions {
		if err := validateInterval(s.ID, s.StartMs, s.EndMs); err != nil {
			return fmt.Errorf("media_sessions[%d]: %w", i, err)
		}
		if strings.TrimSpace(s.PackageName) == "" {
			return fmt.Errorf("media_sessions[%d]: package_name must not be empty", i)
		}
		if len(s.PackageName) > maxFieldBytes {
			return fmt.Errorf("media_sessions[%d]: package_name must not exceed %d bytes", i, maxFieldBytes)
		}
		if len(s.AppLabel) > maxFieldBytes {
			return fmt.Errorf("media_sessions[%d]: app_label must not exceed %d bytes", i, maxFieldBytes)
		}
		if s.ScreenState != "locked" && s.ScreenState != "screen_on" {
			return fmt.Errorf("media_sessions[%d]: screen_state must be locked or screen_on", i)
		}
		switch s.AudioOutput {
		case "earphones_bt", "earphones_wired", "speaker", "other":
		default:
			return fmt.Errorf("media_sessions[%d]: audio_output is not valid", i)
		}
		if len(s.MediaTitle) > maxFieldBytes {
			return fmt.Errorf("media_sessions[%d]: media_title must not exceed 256 characters", i)
		}
		if len(s.MediaArtist) > maxFieldBytes {
			return fmt.Errorf("media_sessions[%d]: media_artist must not exceed 256 characters", i)
		}
	}
	for i, s := range b.HotspotSessions {
		if err := validateInterval(s.ID, s.StartMs, s.EndMs); err != nil {
			return fmt.Errorf("hotspot_sessions[%d]: %w", i, err)
		}
		switch s.Source {
		case "broadcast", "interface", "notification":
		default:
			return fmt.Errorf("hotspot_sessions[%d]: source must be broadcast, interface, or notification", i)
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
		if err := ValidateReportInterval(hb.ReportIntervalMinutes, hb.Platform, hb.DeviceClass); err != nil {
			return err
		}
	}
	if len(hb.AppVersion) > maxFieldBytes {
		return fmt.Errorf("app_version must not exceed %d bytes", maxFieldBytes)
	}
	if len(hb.DeviceModel) > maxFieldBytes {
		return fmt.Errorf("device_model must not exceed %d bytes", maxFieldBytes)
	}
	if len(hb.Source) > maxFieldBytes {
		return fmt.Errorf("source must not exceed %d bytes", maxFieldBytes)
	}
	switch hb.Source {
	case "", "periodic", "boot", "sync", "manual", "shutdown", "sleep", "wake", "user_login", "user_logout", "lock", "unlock", "update":
	default:
		return errors.New("source must be periodic, boot, sync, manual, shutdown, sleep, wake, user_login, user_logout, lock, unlock, or update")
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
	if len(hb.OSVersion) > maxFieldBytes {
		return fmt.Errorf("os_version must not exceed %d bytes", maxFieldBytes)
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
