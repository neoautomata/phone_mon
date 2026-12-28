// Package wire defines JSON payloads shared between desktop agents and phonemon-server.
package wire

// ReportBatch carries telemetry intervals and device health from one monitored user.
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
	PackageName string `json:"package_name"`
	AppLabel    string `json:"app_label"`
	StartMs     int64  `json:"start_ms"`
	EndMs       int64  `json:"end_ms"`
	Category    string `json:"category"` // "foreground" or "screen_on"
}

// PipSession records one floating overlay or media-overlap interval.
type PipSession struct {
	ID            string `json:"id"`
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
	PackageName string `json:"package_name"`
	AppLabel    string `json:"app_label"`
	StartMs     int64  `json:"start_ms"`
	EndMs       int64  `json:"end_ms"`
	ScreenState string `json:"screen_state"` // "locked" or "screen_on"
	AudioOutput string `json:"audio_output"` // "earphones_bt", "earphones_wired", "speaker", or "other"
	MediaTitle  string `json:"media_title,omitempty"`
	MediaArtist string `json:"media_artist,omitempty"`
}

// HotspotSession records one Wi-Fi hotspot or tethering interval.
type HotspotSession struct {
	ID      string `json:"id"`
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Source  string `json:"source"` // "broadcast", "interface", or "notification"
}

// Heartbeat records desktop daemon capability status and lifecycle metadata.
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
	Source                    string `json:"source,omitempty"`
	DeviceClass               string `json:"device_class,omitempty"`
	Platform                  string `json:"platform,omitempty"`
	OSVersion                 string `json:"os_version,omitempty"`
}

// PairRequest carries the client ECDSA P-256 public key and proof-of-possession signature.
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

// PairResponse carries server pairing confirmation and cursor state.
type PairResponse struct {
	Status                string `json:"status"`
	KeyFingerprint        string `json:"key_fingerprint"`
	HardwareBacked        bool   `json:"hardware_backed"`
	UnlockPublicKeySPKI64 string `json:"unlock_public_key_spki_b64"`
	LastReportedPointMs   int64  `json:"last_reported_point_ms"`
	ReportIntervalMinutes int    `json:"report_interval_minutes,omitempty"`
}

// PingResponse carries server time and clock-drift status from GET /ingest/v1/ping.
type PingResponse struct {
	Status                string `json:"status"`
	ServerTimeMs          int64  `json:"server_time_ms"`
	ClientCertCN          string `json:"client_cert_cn"`
	PairedVerified        bool   `json:"paired_verified"`
	ClockDriftDetected    bool   `json:"clock_drift_detected"`
	UnlockPublicKeySPKI64 string `json:"unlock_public_key_spki_b64,omitempty"`
	LastReportedPointMs   int64  `json:"last_reported_point_ms,omitempty"`
	ReportIntervalMinutes int    `json:"report_interval_minutes,omitempty"`
}

// ReportResponse carries server acknowledgement and optional settings from POST /ingest/v1/report.
type ReportResponse struct {
	Status                string `json:"status"`
	BatchID               string `json:"batch_id,omitempty"`
	UnlockPublicKeySPKI64 string `json:"unlock_public_key_spki_b64,omitempty"`
	ReportIntervalMinutes int    `json:"report_interval_minutes,omitempty"`
}
