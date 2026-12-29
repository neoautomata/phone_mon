// Package storage persists telemetry batches and queries sessions in SQLite.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"phone_mon/server/internal/model"
	"phone_mon/server/internal/version"
)

const sqlitePragmas = "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"

// ErrDeviceOwnerMismatch indicates that a client certificate does not match the recorded device owner.
var ErrDeviceOwnerMismatch = errors.New("client certificate does not own device_id")

// ErrNotFound indicates that a requested device or profile does not exist.
var ErrNotFound = errors.New("record does not exist")

// ErrAmbiguousDevice indicates that more than one device shares the same client certificate CN.
var ErrAmbiguousDevice = errors.New("multiple devices share client certificate CN")

// ErrAlreadyPaired indicates that a device already has an active hardware key binding.
var ErrAlreadyPaired = errors.New("device is already paired")

// ErrInvalidPairingToken indicates that a pairing token is unknown, expired, or already used.
var ErrInvalidPairingToken = errors.New("pairing token is invalid, expired, or already used")

// ErrSequenceReplay indicates that a signed request reused or rolled back its sequence number.
var ErrSequenceReplay = errors.New("request sequence number is not greater than the last accepted sequence")

// ErrBackdatedReport indicates that a report batch contains timestamps older than the device's last reported point.
var ErrBackdatedReport = errors.New("report contains data older than the most recently reported point")

// TimelineData holds a consistent snapshot of sessions, health, and tamper events for one timeline query.
type TimelineData struct {
	AppSessions        []model.AppSession
	PipSessions        []model.PipSession
	MediaSessions      []model.MediaSession
	HotspotSessions    []model.HotspotSession
	Heartbeats         []model.Heartbeat
	ServerCheckins     []model.ServerCheckin
	TamperEvents       []model.TamperEvent
	DeviceIDs          []string
	IrregularDeviceIDs []string
}

// Store defines persistence operations required by the HTTP server.
type Store interface {
	Ping(ctx context.Context) error
	SaveBatch(ctx context.Context, batch model.ReportBatch, clientCertCN string, receivedAtMs int64) (bool, error)
	SaveSignedBatch(ctx context.Context, batch model.ReportBatch, clientCertCN string, receivedAtMs int64, seq uint64) (bool, error)
	RecordSignedRejection(
		ctx context.Context,
		deviceID string,
		seq uint64,
		eventType, details string,
		integrityAlerts []string,
		nowMs int64,
	) error
	ListDevices(ctx context.Context) ([]model.DeviceSummary, error)
	QuerySessions(ctx context.Context, deviceID string, startMs, endMs int64) (
		[]model.AppSession, []model.PipSession, []model.MediaSession, error,
	)
	QueryDeviceTimelineData(ctx context.Context, deviceID string, startMs, endMs int64) (TimelineData, error)
	QueryDevicesTimelineData(ctx context.Context, deviceIDs []string, startMs, endMs int64) (TimelineData, error)
	ListProfiles(ctx context.Context) ([]model.Profile, error)
	UpsertProfile(ctx context.Context, profileID, displayName string, nowMs int64) error
	DeleteProfile(ctx context.Context, profileID string) error
	AssignDeviceProfile(ctx context.Context, deviceID, profileID string) error
	SetDeviceIrregularCheckins(ctx context.Context, deviceID string, irregular bool) error
	SetDeviceReportInterval(ctx context.Context, deviceID string, intervalMinutes int) error
	GetDeviceReportInterval(ctx context.Context, deviceID string) (int, error)
	GetDevicePlatform(ctx context.Context, deviceID string) (platform, deviceClass string, err error)
	UpdateDeviceMetadata(ctx context.Context, deviceID, appVersion, platform, deviceClass string, nowMs int64) error
	QueryProfileSessions(ctx context.Context, profileID string, startMs, endMs int64) (
		[]model.AppSession, []model.PipSession, []model.MediaSession, error,
	)
	QueryProfileTimelineData(ctx context.Context, profileID string, startMs, endMs int64) (TimelineData, error)
	RecordServerCheckin(ctx context.Context, deviceID, endpoint, clientCertCN string, receivedAtMs int64) error
	RecordSignedServerCheckin(ctx context.Context, deviceID, endpoint, clientCertCN string, receivedAtMs int64, seq uint64) error
	QueryHealth(ctx context.Context, deviceID string, startMs, endMs int64) (
		[]model.Heartbeat, []model.ServerCheckin, error,
	)
	QueryProfileHealth(ctx context.Context, profileID string, startMs, endMs int64) (
		[]model.Heartbeat, []model.ServerCheckin, error,
	)
	QueryHotspotSessions(ctx context.Context, deviceID string, startMs, endMs int64) ([]model.HotspotSession, error)
	QueryProfileHotspotSessions(ctx context.Context, profileID string, startMs, endMs int64) ([]model.HotspotSession, error)
	CreatePairingToken(ctx context.Context, tokenHash, restrictedDeviceID string, createdAtMs, expiresAtMs int64) error
	CompletePairing(
		ctx context.Context,
		tokenHash, deviceID, deviceLabel, clientCertCN string,
		spkiDER []byte,
		keyFingerprint string,
		hardwareBacked bool,
		attestationJSON string,
		nowMs int64,
	) error
	GetDeviceKey(ctx context.Context, deviceID string) (*model.DeviceKeyRecord, error)
	GetDeviceCertCN(ctx context.Context, deviceID string) (string, error)
	ResolveDeviceByCertCN(ctx context.Context, clientCertCN string) (string, error)
	GetDeviceLastReportedPoint(ctx context.Context, deviceID string) (int64, error)
	RevokeDevicePairing(ctx context.Context, deviceID string) error
	RecordTamperEvent(ctx context.Context, deviceID, eventType, details string, nowMs int64) error
	ListTamperEvents(ctx context.Context, limit int) ([]model.TamperEvent, error)
	ListTamperEventsFiltered(ctx context.Context, deviceID, eventType string, limit int) ([]model.TamperEvent, error)
	QueryTamperEvents(ctx context.Context, deviceID string, startMs, endMs int64) ([]model.TamperEvent, error)
	QueryProfileTamperEvents(ctx context.Context, profileID string, startMs, endMs int64) ([]model.TamperEvent, error)
	RenameDevice(ctx context.Context, deviceID, deviceLabel string) error
	DeleteDevice(ctx context.Context, deviceID string) error
	GetOrCreateServerKey(
		ctx context.Context,
		keyID string,
		nowMs int64,
		generate func() ([]byte, []byte, error),
	) ([]byte, []byte, error)
	Close() error
}

// SQLiteStore implements Store backed by a single SQLite database file.
type SQLiteStore struct {
	db *sql.DB
	mu sync.Mutex
}

// OpenSQLite opens or creates a SQLite database and initializes its schema.
func OpenSQLite(dsn string) (*SQLiteStore, error) {
	filePath, hasFile := dbFilePath(dsn)
	if hasFile {
		if err := ensureDBFile(filePath); err != nil {
			return nil, err
		}
	}

	db, err := sql.Open("sqlite", sqliteDSN(dsn))
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Limit SQLite to one connection to prevent SQLITE_BUSY under concurrent writes.
	db.SetMaxOpenConns(1)

	if err := initSchema(db); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			return nil, errors.Join(err, fmt.Errorf("close sqlite: %w", closeErr))
		}
		return nil, err
	}
	if hasFile {
		if err := chmodSQLiteFiles(filePath); err != nil {
			if closeErr := db.Close(); closeErr != nil {
				return nil, errors.Join(err, fmt.Errorf("close sqlite: %w", closeErr))
			}
			return nil, err
		}
	}
	return &SQLiteStore{db: db}, nil
}

func ensureDBFile(path string) error {
	if err := rejectSQLiteSymlinks(path); err != nil {
		return err
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		f, err := openSQLiteFileNoFollow(p)
		if err != nil {
			return fmt.Errorf("create sqlite file %s: %w", p, err)
		}
		info, statErr := f.Stat()
		closeErr := f.Close()
		if statErr != nil {
			return fmt.Errorf("stat sqlite file %s: %w", p, statErr)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("sqlite file %s must be a regular file", p)
		}
		if closeErr != nil {
			return fmt.Errorf("close sqlite file %s: %w", p, closeErr)
		}
	}
	return nil
}

func rejectSQLiteSymlinks(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := rejectSymlink(p); err != nil {
			return err
		}
	}
	return nil
}

func rejectSymlink(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect sqlite file %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("sqlite file %s must not be a symlink", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("sqlite file %s must be a regular file", path)
	}
	return nil
}

func chmodSQLiteFiles(path string) error {
	if err := rejectSQLiteSymlinks(path); err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("chmod sqlite file: %w", err)
	}
	for _, sidecar := range []string{path + "-wal", path + "-shm"} {
		if err := os.Chmod(sidecar, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("chmod sqlite sidecar %s: %w", sidecar, err)
		}
	}
	return nil
}

func sqliteDSN(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == ":memory:" {
		return "file::memory:?" + sqlitePragmas
	}
	if strings.Contains(trimmed, "?") {
		return trimmed + "&" + sqlitePragmas
	}
	return trimmed + "?" + sqlitePragmas
}

func dbFilePath(dsn string) (string, bool) {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" || trimmed == ":memory:" || strings.HasPrefix(trimmed, "file::memory:") {
		return "", false
	}
	path := trimmed
	if idx := strings.IndexByte(path, '?'); idx >= 0 {
		path = path[:idx]
	}
	path = strings.TrimPrefix(path, "file:")
	if path == "" || path == ":memory:" {
		return "", false
	}
	return path, true
}

func initSchema(db *sql.DB) error {
	stmts := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA foreign_keys=ON;`,
		`CREATE TABLE IF NOT EXISTS profiles (
			profile_id TEXT PRIMARY KEY,
			display_name TEXT NOT NULL,
			created_at_ms INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS devices (
			device_id TEXT PRIMARY KEY,
			device_label TEXT NOT NULL,
			profile_id TEXT NOT NULL DEFAULT '',
			client_cert_cn TEXT NOT NULL DEFAULT '',
			last_seen_ms INTEGER NOT NULL,
			last_reported_point_ms INTEGER NOT NULL DEFAULT 0,
			irregular_checkins INTEGER NOT NULL DEFAULT 0,
			report_interval_minutes INTEGER NOT NULL DEFAULT 0,
			app_version TEXT NOT NULL DEFAULT '',
			platform TEXT NOT NULL DEFAULT '',
			device_class TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE IF NOT EXISTS batches (
			batch_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			received_at_ms INTEGER NOT NULL,
			PRIMARY KEY (device_id, batch_id)
		);`,
		`CREATE TABLE IF NOT EXISTS app_sessions (
			id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			package_name TEXT NOT NULL,
			app_label TEXT NOT NULL,
			start_ms INTEGER NOT NULL,
			end_ms INTEGER NOT NULL,
			category TEXT NOT NULL,
			PRIMARY KEY (device_id, id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_app_sessions_device_time
			ON app_sessions(device_id, start_ms, end_ms);`,
		`CREATE TABLE IF NOT EXISTS pip_sessions (
			id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			pip_package TEXT NOT NULL,
			pip_app_label TEXT NOT NULL,
			under_package TEXT NOT NULL,
			under_app_label TEXT NOT NULL,
			start_ms INTEGER NOT NULL,
			end_ms INTEGER NOT NULL,
			source TEXT NOT NULL,
			PRIMARY KEY (device_id, id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_pip_sessions_device_time
			ON pip_sessions(device_id, start_ms, end_ms);`,
		`CREATE TABLE IF NOT EXISTS media_sessions (
			id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			package_name TEXT NOT NULL,
			app_label TEXT NOT NULL,
			start_ms INTEGER NOT NULL,
			end_ms INTEGER NOT NULL,
			screen_state TEXT NOT NULL,
			audio_output TEXT NOT NULL,
			media_title TEXT NOT NULL DEFAULT '',
			media_artist TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (device_id, id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_media_sessions_device_time
			ON media_sessions(device_id, start_ms, end_ms);`,
		`CREATE TABLE IF NOT EXISTS hotspot_sessions (
			id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			start_ms INTEGER NOT NULL,
			end_ms INTEGER NOT NULL,
			source TEXT NOT NULL,
			PRIMARY KEY (device_id, id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_hotspot_sessions_device_time
			ON hotspot_sessions(device_id, start_ms, end_ms);`,
		`CREATE TABLE IF NOT EXISTS heartbeats (
			device_id TEXT NOT NULL,
			timestamp_ms INTEGER NOT NULL,
			usage_access_granted INTEGER NOT NULL,
			notification_access_granted INTEGER NOT NULL,
			accessibility_enabled INTEGER NOT NULL,
			battery_opt_ignored INTEGER NOT NULL,
			app_version TEXT NOT NULL,
			android_sdk INTEGER NOT NULL,
			device_model TEXT NOT NULL,
			report_interval_minutes INTEGER NOT NULL DEFAULT 15,
			source TEXT NOT NULL DEFAULT '',
			device_class TEXT NOT NULL DEFAULT '',
			platform TEXT NOT NULL DEFAULT '',
			os_version TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (device_id, timestamp_ms)
		);`,
		`CREATE TABLE IF NOT EXISTS server_checkins (
			device_id TEXT NOT NULL,
			received_at_ms INTEGER NOT NULL,
			endpoint TEXT NOT NULL,
			client_cert_cn TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (device_id, received_at_ms, endpoint)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_server_checkins_device_time
			ON server_checkins(device_id, received_at_ms);`,
		`CREATE TABLE IF NOT EXISTS pairing_tokens (
			token_hash TEXT PRIMARY KEY,
			device_id TEXT NOT NULL DEFAULT '',
			created_at_ms INTEGER NOT NULL,
			expires_at_ms INTEGER NOT NULL,
			used_at_ms INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS device_keys (
			device_id TEXT PRIMARY KEY,
			public_key_spki BLOB NOT NULL,
			key_fingerprint TEXT NOT NULL,
			hardware_backed INTEGER NOT NULL DEFAULT 0,
			attestation_json TEXT NOT NULL DEFAULT '',
			paired_at_ms INTEGER NOT NULL,
			last_seq INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS tamper_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			device_id TEXT NOT NULL,
			timestamp_ms INTEGER NOT NULL,
			event_type TEXT NOT NULL,
			details TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_tamper_events_time
			ON tamper_events(timestamp_ms DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_tamper_events_device_time
			ON tamper_events(device_id, timestamp_ms);`,
		`CREATE TABLE IF NOT EXISTS server_keys (
			key_id TEXT PRIMARY KEY,
			private_key_pkcs8 BLOB NOT NULL,
			public_key_spki BLOB NOT NULL,
			created_at_ms INTEGER NOT NULL
		);`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("init schema: %w", err)
		}
	}
	if err := ensureDeviceProfileColumn(db); err != nil {
		return err
	}
	if err := ensureDeviceLastReportedColumn(db); err != nil {
		return err
	}
	if err := ensureDeviceIrregularCheckinsColumn(db); err != nil {
		return err
	}
	if err := ensureDeviceMetadataColumns(db); err != nil {
		return err
	}
	if err := ensureMediaMetadataColumns(db); err != nil {
		return err
	}
	if err := ensureHeartbeatColumns(db); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_devices_profile_id ON devices(profile_id);`); err != nil {
		return fmt.Errorf("create devices profile index: %w", err)
	}
	return nil
}

func ensureHeartbeatColumns(db *sql.DB) (retErr error) {
	rows, err := db.Query(`PRAGMA table_info(heartbeats)`)
	if err != nil {
		return fmt.Errorf("inspect heartbeats columns: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close heartbeats table_info rows: %w", closeErr)
		}
	}()

	hasInterval := false
	hasSource := false
	hasDeviceClass := false
	hasPlatform := false
	hasOSVersion := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan heartbeats table_info: %w", err)
		}
		switch name {
		case "report_interval_minutes":
			hasInterval = true
		case "source":
			hasSource = true
		case "device_class":
			hasDeviceClass = true
		case "platform":
			hasPlatform = true
		case "os_version":
			hasOSVersion = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate heartbeats table_info: %w", err)
	}
	if !hasInterval {
		if _, err := db.Exec(`ALTER TABLE heartbeats ADD COLUMN report_interval_minutes INTEGER NOT NULL DEFAULT 15`); err != nil {
			return fmt.Errorf("add heartbeats.report_interval_minutes column: %w", err)
		}
	}
	if !hasSource {
		if _, err := db.Exec(`ALTER TABLE heartbeats ADD COLUMN source TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add heartbeats.source column: %w", err)
		}
	}
	if !hasDeviceClass {
		if _, err := db.Exec(`ALTER TABLE heartbeats ADD COLUMN device_class TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add heartbeats.device_class column: %w", err)
		}
	}
	if !hasPlatform {
		if _, err := db.Exec(`ALTER TABLE heartbeats ADD COLUMN platform TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add heartbeats.platform column: %w", err)
		}
	}
	if !hasOSVersion {
		if _, err := db.Exec(`ALTER TABLE heartbeats ADD COLUMN os_version TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add heartbeats.os_version column: %w", err)
		}
	}
	return nil
}

func ensureDeviceIrregularCheckinsColumn(db *sql.DB) (retErr error) {
	rows, err := db.Query(`PRAGMA table_info(devices)`)
	if err != nil {
		return fmt.Errorf("inspect devices columns: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close devices table_info rows: %w", closeErr)
		}
	}()

	hasCol := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan devices table_info: %w", err)
		}
		if name == "irregular_checkins" {
			hasCol = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate devices table_info: %w", err)
	}
	if !hasCol {
		if _, err := db.Exec(`ALTER TABLE devices ADD COLUMN irregular_checkins INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add devices.irregular_checkins column: %w", err)
		}
	}
	return nil
}

func ensureDeviceMetadataColumns(db *sql.DB) (retErr error) {
	rows, err := db.Query(`PRAGMA table_info(devices)`)
	if err != nil {
		return fmt.Errorf("inspect devices columns: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close devices table_info rows: %w", closeErr)
		}
	}()

	var hasInterval, hasAppVersion, hasPlatform, hasDeviceClass bool
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan devices table_info: %w", err)
		}
		switch name {
		case "report_interval_minutes":
			hasInterval = true
		case "app_version":
			hasAppVersion = true
		case "platform":
			hasPlatform = true
		case "device_class":
			hasDeviceClass = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate devices table_info: %w", err)
	}
	if !hasInterval {
		if _, err := db.Exec(`ALTER TABLE devices ADD COLUMN report_interval_minutes INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add devices.report_interval_minutes column: %w", err)
		}
	}
	if !hasAppVersion {
		if _, err := db.Exec(`ALTER TABLE devices ADD COLUMN app_version TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add devices.app_version column: %w", err)
		}
	}
	if !hasPlatform {
		if _, err := db.Exec(`ALTER TABLE devices ADD COLUMN platform TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add devices.platform column: %w", err)
		}
	}
	if !hasDeviceClass {
		if _, err := db.Exec(`ALTER TABLE devices ADD COLUMN device_class TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add devices.device_class column: %w", err)
		}
	}
	return nil
}

func ensureDeviceProfileColumn(db *sql.DB) (retErr error) {
	rows, err := db.Query(`PRAGMA table_info(devices)`)
	if err != nil {
		return fmt.Errorf("inspect devices columns: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close table_info rows: %w", closeErr)
		}
	}()

	hasProfileID := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan table_info: %w", err)
		}
		if name == "profile_id" {
			hasProfileID = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate table_info: %w", err)
	}
	if !hasProfileID {
		if _, err := db.Exec(`ALTER TABLE devices ADD COLUMN profile_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add devices.profile_id column: %w", err)
		}
	}
	return nil
}

func ensureDeviceLastReportedColumn(db *sql.DB) (retErr error) {
	rows, err := db.Query(`PRAGMA table_info(devices)`)
	if err != nil {
		return fmt.Errorf("inspect devices columns: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close table_info rows: %w", closeErr)
		}
	}()

	hasCol := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan table_info: %w", err)
		}
		if name == "last_reported_point_ms" {
			hasCol = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate table_info: %w", err)
	}
	if !hasCol {
		if _, err := db.Exec(`ALTER TABLE devices ADD COLUMN last_reported_point_ms INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add devices.last_reported_point_ms column: %w", err)
		}
	}
	return nil
}

func ensureMediaMetadataColumns(db *sql.DB) (retErr error) {
	rows, err := db.Query(`PRAGMA table_info(media_sessions)`)
	if err != nil {
		return fmt.Errorf("inspect media_sessions columns: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close media_sessions table_info rows: %w", closeErr)
		}
	}()

	var hasTitle, hasArtist bool
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan media_sessions table_info: %w", err)
		}
		if name == "media_title" {
			hasTitle = true
		}
		if name == "media_artist" {
			hasArtist = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate media_sessions table_info: %w", err)
	}
	if !hasTitle {
		if _, err := db.Exec(`ALTER TABLE media_sessions ADD COLUMN media_title TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add media_sessions.media_title column: %w", err)
		}
	}
	if !hasArtist {
		if _, err := db.Exec(`ALTER TABLE media_sessions ADD COLUMN media_artist TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add media_sessions.media_artist column: %w", err)
		}
	}
	return nil
}

// SaveBatch stores one report batch atomically without advancing a device sequence counter.
// It returns true when the batch is new, or false when the batch already exists.
func (s *SQLiteStore) SaveBatch(
	ctx context.Context,
	batch model.ReportBatch,
	clientCertCN string,
	receivedAtMs int64,
) (bool, error) {
	return s.saveBatchInternal(ctx, batch, clientCertCN, receivedAtMs, false, 0)
}

// SaveSignedBatch atomically verifies and advances last_seq and stores one signed report batch.
func (s *SQLiteStore) SaveSignedBatch(
	ctx context.Context,
	batch model.ReportBatch,
	clientCertCN string,
	receivedAtMs int64,
	seq uint64,
) (bool, error) {
	return s.saveBatchInternal(ctx, batch, clientCertCN, receivedAtMs, true, seq)
}

func (s *SQLiteStore) saveBatchInternal(
	ctx context.Context,
	batch model.ReportBatch,
	clientCertCN string,
	receivedAtMs int64,
	enforceSeq bool,
	seq uint64,
) (inserted bool, retErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && retErr == nil {
			retErr = fmt.Errorf("rollback tx: %w", rbErr)
		}
	}()

	if enforceSeq {
		var lastSeq int64
		err := tx.QueryRowContext(
			ctx,
			`SELECT last_seq FROM device_keys WHERE device_id = ?`,
			batch.DeviceID,
		).Scan(&lastSeq)
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrNotFound
		}
		if err != nil {
			return false, fmt.Errorf("query device sequence: %w", err)
		}
		if seq == 0 || seq > math.MaxInt64 || int64(seq) <= lastSeq {
			return false, ErrSequenceReplay
		}
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE device_keys SET last_seq = ? WHERE device_id = ?`,
			int64(seq), batch.DeviceID,
		); err != nil {
			return false, fmt.Errorf("advance device sequence: %w", err)
		}
	}

	var (
		existingCN          string
		lastReportedPointMs int64
		existingAppVersion  string
		deviceExists        bool
	)
	err = tx.QueryRowContext(
		ctx,
		`SELECT client_cert_cn, last_reported_point_ms, app_version FROM devices WHERE device_id = ?`,
		batch.DeviceID,
	).Scan(&existingCN, &lastReportedPointMs, &existingAppVersion)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("query device metadata: %w", err)
	}
	if err == nil {
		deviceExists = true
	}
	if clientCertCN != "" && deviceExists && existingCN != "" && existingCN != clientCertCN {
		return false, ErrDeviceOwnerMismatch
	}

	// Check for idempotent duplicate batch retry before enforcing the monotonic high-water mark.
	var existingBatch int
	dupErr := tx.QueryRowContext(
		ctx,
		`SELECT 1 FROM batches WHERE device_id = ? AND batch_id = ?`,
		batch.DeviceID, batch.BatchID,
	).Scan(&existingBatch)
	if dupErr == nil {
		if err := insertServerCheckinTx(ctx, tx, batch.DeviceID, "report", clientCertCN, receivedAtMs); err != nil {
			return false, err
		}
		if err := tx.Commit(); err != nil {
			return false, fmt.Errorf("commit duplicate tx: %w", err)
		}
		return false, nil
	}
	if !errors.Is(dupErr, sql.ErrNoRows) {
		return false, fmt.Errorf("query existing batch: %w", dupErr)
	}

	if lastReportedPointMs > 0 && batchHasDataBefore(batch, lastReportedPointMs) {
		return false, ErrBackdatedReport
	}

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO batches(batch_id, device_id, received_at_ms) VALUES (?, ?, ?)`,
		batch.BatchID, batch.DeviceID, receivedAtMs,
	); err != nil {
		return false, fmt.Errorf("insert batch: %w", err)
	}

	hbs := make([]model.Heartbeat, 0, len(batch.Heartbeats)+1)
	hbs = append(hbs, batch.Heartbeats...)
	if batch.Heartbeat != nil {
		hbs = append(hbs, *batch.Heartbeat)
	}
	var latestAppVersion, latestPlatform, latestDeviceClass string
	var latestHBTs int64
	for _, hb := range hbs {
		if hb.TimestampMs >= latestHBTs {
			latestHBTs = hb.TimestampMs
			if v := strings.TrimSpace(hb.AppVersion); v != "" {
				latestAppVersion = v
			}
			if p := strings.TrimSpace(hb.Platform); p != "" {
				latestPlatform = p
			}
			if dc := strings.TrimSpace(hb.DeviceClass); dc != "" {
				latestDeviceClass = dc
			}
		}
	}

	batchMaxPointMs := maxBatchPointMs(batch)
	label := batch.DeviceLabel
	if label == "" {
		label = batch.DeviceID
	}
	appVersionToStore := latestAppVersion
	var rollbackDetails string
	if deviceExists {
		appVersionToStore, rollbackDetails = evaluateAppVersionUpdate(existingAppVersion, latestAppVersion)
	}
	_, err = tx.ExecContext(
		ctx,
		`INSERT INTO devices(
			device_id, device_label, client_cert_cn, last_seen_ms, last_reported_point_ms,
			app_version, platform, device_class
		 )
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(device_id) DO UPDATE SET
			device_label = CASE WHEN devices.device_label = '' OR devices.device_label = devices.device_id THEN excluded.device_label ELSE devices.device_label END,
			client_cert_cn = CASE WHEN excluded.client_cert_cn != '' THEN excluded.client_cert_cn ELSE devices.client_cert_cn END,
			last_seen_ms = MAX(devices.last_seen_ms, excluded.last_seen_ms),
			last_reported_point_ms = MAX(devices.last_reported_point_ms, excluded.last_reported_point_ms),
			app_version = CASE WHEN excluded.app_version != '' THEN excluded.app_version ELSE devices.app_version END,
			platform = CASE WHEN excluded.platform != '' THEN excluded.platform ELSE devices.platform END,
			device_class = CASE WHEN excluded.device_class != '' THEN excluded.device_class ELSE devices.device_class END`,
		batch.DeviceID, label, clientCertCN, receivedAtMs, batchMaxPointMs,
		appVersionToStore, latestPlatform, latestDeviceClass,
	)
	if err != nil {
		return false, fmt.Errorf("upsert device: %w", err)
	}

	if err := insertAppSessions(ctx, tx, batch.DeviceID, batch.AppSessions); err != nil {
		return false, err
	}
	if err := insertPipSessions(ctx, tx, batch.DeviceID, batch.PipSessions); err != nil {
		return false, err
	}
	if err := insertMediaSessions(ctx, tx, batch.DeviceID, batch.MediaSessions); err != nil {
		return false, err
	}
	if err := insertHotspotSessions(ctx, tx, batch.DeviceID, batch.HotspotSessions); err != nil {
		return false, err
	}

	if err := insertHeartbeats(ctx, tx, batch.DeviceID, hbs); err != nil {
		return false, err
	}

	for _, alert := range batch.IntegrityAlerts {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO tamper_events(device_id, timestamp_ms, event_type, details)
			 VALUES (?, ?, ?, ?)`,
			batch.DeviceID, receivedAtMs, "db_integrity_tampered", strings.TrimSpace(alert),
		); err != nil {
			return false, fmt.Errorf("insert integrity alert: %w", err)
		}
	}

	if rollbackDetails != "" {
		if err := insertTamperEventTx(
			ctx, tx, batch.DeviceID, receivedAtMs, "version_rollback", rollbackDetails,
		); err != nil {
			return false, fmt.Errorf("insert version_rollback tamper event: %w", err)
		}
	}

	if lastReportedPointMs > 0 && batchHasBackdatedStart(batch, lastReportedPointMs) {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO tamper_events(device_id, timestamp_ms, event_type, details)
			 VALUES (?, ?, ?, ?)`,
			batch.DeviceID,
			receivedAtMs,
			"report_backdated_start",
			"report contains session starting more than 2 hours before last reported point",
		); err != nil {
			return false, fmt.Errorf("insert backdated start alert: %w", err)
		}
	}

	if err := insertServerCheckinTx(ctx, tx, batch.DeviceID, "report", clientCertCN, receivedAtMs); err != nil {
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit tx: %w", err)
	}
	return true, nil
}

const backdatedStartToleranceMs = 2 * 60 * 60 * 1000

func batchHasBackdatedStart(batch model.ReportBatch, cutoffMs int64) bool {
	if cutoffMs <= backdatedStartToleranceMs {
		return false
	}
	minStartMs := cutoffMs - backdatedStartToleranceMs
	for _, s := range batch.AppSessions {
		if s.EndMs >= cutoffMs && s.StartMs < minStartMs {
			return true
		}
	}
	for _, s := range batch.PipSessions {
		if s.EndMs >= cutoffMs && s.StartMs < minStartMs {
			return true
		}
	}
	for _, s := range batch.MediaSessions {
		if s.EndMs >= cutoffMs && s.StartMs < minStartMs {
			return true
		}
	}
	for _, s := range batch.HotspotSessions {
		if s.EndMs >= cutoffMs && s.StartMs < minStartMs {
			return true
		}
	}
	return false
}

func batchHasDataBefore(batch model.ReportBatch, cutoffMs int64) bool {
	for _, s := range batch.AppSessions {
		if s.EndMs < cutoffMs {
			return true
		}
	}
	for _, s := range batch.PipSessions {
		if s.EndMs < cutoffMs {
			return true
		}
	}
	for _, s := range batch.MediaSessions {
		if s.EndMs < cutoffMs {
			return true
		}
	}
	for _, s := range batch.HotspotSessions {
		if s.EndMs < cutoffMs {
			return true
		}
	}
	if batch.Heartbeat != nil && batch.Heartbeat.TimestampMs < cutoffMs {
		return true
	}
	for _, hb := range batch.Heartbeats {
		if hb.TimestampMs < cutoffMs {
			return true
		}
	}
	return false
}

func maxBatchPointMs(batch model.ReportBatch) int64 {
	var maxMs int64
	for _, s := range batch.AppSessions {
		if s.EndMs > maxMs {
			maxMs = s.EndMs
		}
	}
	for _, s := range batch.PipSessions {
		if s.EndMs > maxMs {
			maxMs = s.EndMs
		}
	}
	for _, s := range batch.MediaSessions {
		if s.EndMs > maxMs {
			maxMs = s.EndMs
		}
	}
	for _, s := range batch.HotspotSessions {
		if s.EndMs > maxMs {
			maxMs = s.EndMs
		}
	}
	if batch.Heartbeat != nil && batch.Heartbeat.TimestampMs > maxMs {
		maxMs = batch.Heartbeat.TimestampMs
	}
	for _, hb := range batch.Heartbeats {
		if hb.TimestampMs > maxMs {
			maxMs = hb.TimestampMs
		}
	}
	return maxMs
}

func insertHeartbeats(ctx context.Context, tx *sql.Tx, deviceID string, heartbeats []model.Heartbeat) (retErr error) {
	if len(heartbeats) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(
		ctx,
		`INSERT OR IGNORE INTO heartbeats(
			device_id, timestamp_ms, usage_access_granted, notification_access_granted,
			accessibility_enabled, battery_opt_ignored, app_version, android_sdk,
			device_model, report_interval_minutes, source, device_class, platform, os_version
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
	)
	if err != nil {
		return fmt.Errorf("prepare heartbeat insert: %w", err)
	}
	defer func() {
		if closeErr := stmt.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close heartbeat stmt: %w", closeErr)
		}
	}()

	for _, hb := range heartbeats {
		interval := hb.ReportIntervalMinutes
		if interval <= 0 {
			interval = 15
		}
		if _, err := stmt.ExecContext(
			ctx,
			deviceID,
			hb.TimestampMs,
			boolToInt(hb.UsageAccessGranted),
			boolToInt(hb.NotificationAccessGranted),
			boolToInt(hb.AccessibilityEnabled),
			boolToInt(hb.BatteryOptIgnored),
			hb.AppVersion,
			hb.AndroidSDK,
			hb.DeviceModel,
			interval,
			hb.Source,
			hb.DeviceClass,
			hb.Platform,
			hb.OSVersion,
		); err != nil {
			return fmt.Errorf("insert heartbeat: %w", err)
		}
	}
	return nil
}

func insertAppSessions(ctx context.Context, tx *sql.Tx, deviceID string, sessions []model.AppSession) (retErr error) {
	if len(sessions) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(
		ctx,
		`INSERT OR IGNORE INTO app_sessions(id, device_id, package_name, app_label, start_ms, end_ms, category)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
	)
	if err != nil {
		return fmt.Errorf("prepare app session insert: %w", err)
	}
	defer func() {
		if closeErr := stmt.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close app session stmt: %w", closeErr)
		}
	}()

	for _, a := range sessions {
		if _, err := stmt.ExecContext(
			ctx,
			a.ID, deviceID, a.PackageName, a.AppLabel, a.StartMs, a.EndMs, a.Category,
		); err != nil {
			return fmt.Errorf("insert app session: %w", err)
		}
	}
	return nil
}

func insertPipSessions(ctx context.Context, tx *sql.Tx, deviceID string, sessions []model.PipSession) (retErr error) {
	if len(sessions) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(
		ctx,
		`INSERT OR IGNORE INTO pip_sessions(id, device_id, pip_package, pip_app_label, under_package, under_app_label, start_ms, end_ms, source)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
	)
	if err != nil {
		return fmt.Errorf("prepare pip session insert: %w", err)
	}
	defer func() {
		if closeErr := stmt.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close pip session stmt: %w", closeErr)
		}
	}()

	for _, p := range sessions {
		if _, err := stmt.ExecContext(
			ctx,
			p.ID, deviceID, p.PipPackage, p.PipAppLabel, p.UnderPackage, p.UnderAppLabel, p.StartMs, p.EndMs, p.Source,
		); err != nil {
			return fmt.Errorf("insert pip session: %w", err)
		}
	}
	return nil
}

func insertMediaSessions(ctx context.Context, tx *sql.Tx, deviceID string, sessions []model.MediaSession) (retErr error) {
	if len(sessions) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(
		ctx,
		`INSERT OR IGNORE INTO media_sessions(
			id, device_id, package_name, app_label, start_ms, end_ms,
			screen_state, audio_output, media_title, media_artist
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
	)
	if err != nil {
		return fmt.Errorf("prepare media session insert: %w", err)
	}
	defer func() {
		if closeErr := stmt.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close media session stmt: %w", closeErr)
		}
	}()

	for _, m := range sessions {
		if _, err := stmt.ExecContext(
			ctx,
			m.ID, deviceID, m.PackageName, m.AppLabel, m.StartMs, m.EndMs,
			m.ScreenState, m.AudioOutput, m.MediaTitle, m.MediaArtist,
		); err != nil {
			return fmt.Errorf("insert media session: %w", err)
		}
	}
	return nil
}

// ListDevices returns all known devices sorted by display name (case-insensitive) and device ID.
func (s *SQLiteStore) ListDevices(ctx context.Context) ([]model.DeviceSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listDevicesLocked(ctx)
}

func (s *SQLiteStore) listDevicesLocked(ctx context.Context) (devices []model.DeviceSummary, retErr error) {

	rows, err := s.db.QueryContext(
		ctx,
		`WITH latest_heartbeats AS (
			SELECT
				device_id,
				timestamp_ms,
				usage_access_granted,
				notification_access_granted,
				accessibility_enabled,
				battery_opt_ignored,
				app_version,
				android_sdk,
				device_model,
				report_interval_minutes,
				source,
				device_class,
				platform,
				os_version,
				ROW_NUMBER() OVER (PARTITION BY device_id ORDER BY timestamp_ms DESC) AS rn
			FROM heartbeats
		)
		SELECT
			d.device_id,
			d.device_label,
			d.profile_id,
			d.client_cert_cn,
			d.last_seen_ms,
			d.irregular_checkins,
			d.report_interval_minutes,
			d.app_version,
			d.platform,
			d.device_class,
			k.paired_at_ms,
			k.hardware_backed,
			k.key_fingerprint,
			k.last_seq,
			h.timestamp_ms,
			h.usage_access_granted,
			h.notification_access_granted,
			h.accessibility_enabled,
			h.battery_opt_ignored,
			h.app_version,
			h.android_sdk,
			h.device_model,
			h.report_interval_minutes,
			h.source,
			h.device_class,
			h.platform,
			h.os_version
		FROM devices d
		LEFT JOIN device_keys k
			ON k.device_id = d.device_id
		LEFT JOIN latest_heartbeats h
			ON h.device_id = d.device_id AND h.rn = 1
		ORDER BY LOWER(CASE WHEN d.device_label != '' THEN d.device_label ELSE d.device_id END) ASC, d.device_id ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("query devices: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close device rows: %w", closeErr)
		}
	}()

	devices = []model.DeviceSummary{}
	for rows.Next() {
		var d model.DeviceSummary
		var irregularCheckins int
		var devInterval int
		var devAppVer, devPlatform, devClassCol string
		var pairedAt, hwBacked, lastSeq sql.NullInt64
		var keyFP sql.NullString
		var hbTS, usage, notif, access, batt, sdk, intervalMin sql.NullInt64
		var appVer, devModel, hbSource, devClass, platform, osVer sql.NullString
		if err := rows.Scan(
			&d.DeviceID, &d.DeviceLabel, &d.ProfileID, &d.ClientCertCN, &d.LastSeenMs,
			&irregularCheckins,
			&devInterval, &devAppVer, &devPlatform, &devClassCol,
			&pairedAt, &hwBacked, &keyFP, &lastSeq,
			&hbTS, &usage, &notif, &access, &batt, &appVer, &sdk, &devModel, &intervalMin, &hbSource,
			&devClass, &platform, &osVer,
		); err != nil {
			return nil, fmt.Errorf("scan device: %w", err)
		}
		d.IrregularCheckins = irregularCheckins != 0
		if devInterval > 0 {
			d.ReportIntervalMinutes = devInterval
		}
		d.AppVersion = devAppVer
		d.Platform = devPlatform
		d.DeviceClass = devClassCol
		if pairedAt.Valid {
			d.Paired = true
			d.PairedAtMs = pairedAt.Int64
			d.HardwareBacked = hwBacked.Int64 != 0
			d.KeyFingerprint = keyFP.String
			if lastSeq.Int64 > 0 {
				d.LastSeq = uint64(lastSeq.Int64)
			}
		}
		if hbTS.Valid {
			if devClass.String != "" {
				d.DeviceClass = devClass.String
			}
			if platform.String != "" {
				d.Platform = platform.String
			}
			if appVer.String != "" {
				d.AppVersion = appVer.String
			}
			d.LatestHeartbeat = &model.Heartbeat{
				TimestampMs:               hbTS.Int64,
				UsageAccessGranted:        usage.Int64 != 0,
				NotificationAccessGranted: notif.Int64 != 0,
				AccessibilityEnabled:      access.Int64 != 0,
				BatteryOptIgnored:         batt.Int64 != 0,
				AppVersion:                appVer.String,
				AndroidSDK:                int(sdk.Int64),
				DeviceModel:               devModel.String,
				ReportIntervalMinutes:     int(intervalMin.Int64),
				Source:                    hbSource.String,
				DeviceClass:               devClass.String,
				Platform:                  platform.String,
				OSVersion:                 osVer.String,
			}
		}
		devices = append(devices, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate devices: %w", err)
	}
	return devices, nil
}

// QuerySessions loads all app, PiP, and media sessions overlapping [startMs, endMs).
func (s *SQLiteStore) QuerySessions(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) ([]model.AppSession, []model.PipSession, []model.MediaSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	apps, err := s.queryAppSessionsLocked(ctx, deviceID, startMs, endMs)
	if err != nil {
		return nil, nil, nil, err
	}
	pips, err := s.queryPipSessionsLocked(ctx, deviceID, startMs, endMs)
	if err != nil {
		return nil, nil, nil, err
	}
	media, err := s.queryMediaSessionsLocked(ctx, deviceID, startMs, endMs)
	if err != nil {
		return nil, nil, nil, err
	}
	return apps, pips, media, nil
}

func (s *SQLiteStore) queryAppSessionsLocked(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) (apps []model.AppSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, package_name, app_label, start_ms, end_ms, category
		 FROM app_sessions
		 WHERE device_id = ? AND end_ms > ? AND start_ms < ?
		 ORDER BY start_ms ASC`,
		deviceID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query app sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close app session rows: %w", closeErr)
		}
	}()

	for rows.Next() {
		var a model.AppSession
		if err := rows.Scan(&a.ID, &a.PackageName, &a.AppLabel, &a.StartMs, &a.EndMs, &a.Category); err != nil {
			return nil, fmt.Errorf("scan app session: %w", err)
		}
		apps = append(apps, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate app sessions: %w", err)
	}
	return apps, nil
}

func (s *SQLiteStore) queryPipSessionsLocked(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) (pips []model.PipSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, pip_package, pip_app_label, under_package, under_app_label, start_ms, end_ms, source
		 FROM pip_sessions
		 WHERE device_id = ? AND end_ms > ? AND start_ms < ?
		 ORDER BY start_ms ASC`,
		deviceID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query pip sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close pip session rows: %w", closeErr)
		}
	}()

	for rows.Next() {
		var p model.PipSession
		if err := rows.Scan(
			&p.ID, &p.PipPackage, &p.PipAppLabel, &p.UnderPackage, &p.UnderAppLabel,
			&p.StartMs, &p.EndMs, &p.Source,
		); err != nil {
			return nil, fmt.Errorf("scan pip session: %w", err)
		}
		pips = append(pips, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pip sessions: %w", err)
	}
	return pips, nil
}

func (s *SQLiteStore) queryMediaSessionsLocked(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) (media []model.MediaSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, package_name, app_label, start_ms, end_ms, screen_state, audio_output, media_title, media_artist
		 FROM media_sessions
		 WHERE device_id = ? AND end_ms > ? AND start_ms < ?
		 ORDER BY start_ms ASC`,
		deviceID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query media sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close media session rows: %w", closeErr)
		}
	}()

	for rows.Next() {
		var m model.MediaSession
		if err := rows.Scan(
			&m.ID, &m.PackageName, &m.AppLabel, &m.StartMs, &m.EndMs,
			&m.ScreenState, &m.AudioOutput, &m.MediaTitle, &m.MediaArtist,
		); err != nil {
			return nil, fmt.Errorf("scan media session: %w", err)
		}
		media = append(media, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate media sessions: %w", err)
	}
	return media, nil
}

// Close closes the underlying SQLite database handle.
func (s *SQLiteStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.db.Close()
}

// Ping verifies that the SQLite database responds to a live query.
func (s *SQLiteStore) Ping(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var one int
	if err := s.db.QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil {
		return fmt.Errorf("ping sqlite: %w", err)
	}
	return nil
}

// QueryDeviceTimelineData loads all sessions, health records, and tamper events for deviceID under one lock.
func (s *SQLiteStore) QueryDeviceTimelineData(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) (TimelineData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	apps, err := s.queryAppSessionsLocked(ctx, deviceID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	pips, err := s.queryPipSessionsLocked(ctx, deviceID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	media, err := s.queryMediaSessionsLocked(ctx, deviceID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	hotspots, err := s.queryHotspotSessionsLocked(ctx, deviceID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	hbStart, hbEnd := clampHealthWindow(startMs, endMs)
	heartbeats, err := s.queryHeartbeatsLocked(ctx, deviceID, hbStart, hbEnd)
	if err != nil {
		return TimelineData{}, err
	}
	checkins, err := s.queryCheckinsLocked(ctx, deviceID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	tamperEvents, err := s.queryTamperEventsLocked(ctx, deviceID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	var irregularCheckins int
	var irregularIDs []string
	err = s.db.QueryRowContext(
		ctx,
		`SELECT irregular_checkins FROM devices WHERE device_id = ?`,
		deviceID,
	).Scan(&irregularCheckins)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return TimelineData{}, fmt.Errorf("query device irregular_checkins: %w", err)
	}
	if irregularCheckins != 0 {
		irregularIDs = []string{deviceID}
	}
	return TimelineData{
		AppSessions:        apps,
		PipSessions:        pips,
		MediaSessions:      media,
		HotspotSessions:    hotspots,
		Heartbeats:         heartbeats,
		ServerCheckins:     checkins,
		TamperEvents:       tamperEvents,
		DeviceIDs:          []string{deviceID},
		IrregularDeviceIDs: irregularIDs,
	}, nil
}

// QueryDevicesTimelineData loads sessions, health records, and tamper events across multiple deviceIDs under one lock.
func (s *SQLiteStore) QueryDevicesTimelineData(
	ctx context.Context,
	deviceIDs []string,
	startMs, endMs int64,
) (TimelineData, error) {
	seen := make(map[string]struct{}, len(deviceIDs))
	uniqueIDs := make([]string, 0, len(deviceIDs))
	for _, id := range deviceIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) == 0 {
		return TimelineData{}, nil
	}
	if len(uniqueIDs) == 1 {
		return s.QueryDeviceTimelineData(ctx, uniqueIDs[0], startMs, endMs)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	irregularIDs, err := s.queryIrregularDeviceIDsLocked(ctx, uniqueIDs)
	if err != nil {
		return TimelineData{}, err
	}
	apps, err := s.queryDevicesAppSessionsLocked(ctx, uniqueIDs, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	pips, err := s.queryDevicesPipSessionsLocked(ctx, uniqueIDs, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	media, err := s.queryDevicesMediaSessionsLocked(ctx, uniqueIDs, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	hotspots, err := s.queryDevicesHotspotSessionsLocked(ctx, uniqueIDs, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	hbStart, hbEnd := clampHealthWindow(startMs, endMs)
	heartbeats, err := s.queryDevicesHeartbeatsLocked(ctx, uniqueIDs, hbStart, hbEnd)
	if err != nil {
		return TimelineData{}, err
	}
	checkins, err := s.queryDevicesCheckinsLocked(ctx, uniqueIDs, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	tamperEvents, err := s.queryDevicesTamperEventsLocked(ctx, uniqueIDs, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	return TimelineData{
		AppSessions:        apps,
		PipSessions:        pips,
		MediaSessions:      media,
		HotspotSessions:    hotspots,
		Heartbeats:         heartbeats,
		ServerCheckins:     checkins,
		TamperEvents:       tamperEvents,
		DeviceIDs:          uniqueIDs,
		IrregularDeviceIDs: irregularIDs,
	}, nil
}

func sqlInPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func stringArgs(ids []string, extra ...any) []any {
	args := make([]any, 0, len(ids)+len(extra))
	for _, id := range ids {
		args = append(args, id)
	}
	return append(args, extra...)
}

func (s *SQLiteStore) queryIrregularDeviceIDsLocked(
	ctx context.Context,
	deviceIDs []string,
) (irregularIDs []string, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT device_id FROM devices WHERE device_id IN (`+sqlInPlaceholders(len(deviceIDs))+`) AND irregular_checkins != 0 ORDER BY device_id ASC`,
		stringArgs(deviceIDs)...,
	)
	if err != nil {
		return nil, fmt.Errorf("query irregular devices: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close irregular device rows: %w", closeErr)
		}
	}()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan irregular device: %w", err)
		}
		irregularIDs = append(irregularIDs, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate irregular devices: %w", err)
	}
	return irregularIDs, nil
}

func (s *SQLiteStore) queryDevicesAppSessionsLocked(
	ctx context.Context,
	deviceIDs []string,
	startMs, endMs int64,
) (apps []model.AppSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, device_id, package_name, app_label, start_ms, end_ms, category
		 FROM app_sessions
		 WHERE device_id IN (`+sqlInPlaceholders(len(deviceIDs))+`) AND end_ms > ? AND start_ms < ?
		 ORDER BY start_ms ASC`,
		stringArgs(deviceIDs, startMs, endMs)...,
	)
	if err != nil {
		return nil, fmt.Errorf("query multi-device app sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close multi-device app session rows: %w", closeErr)
		}
	}()
	for rows.Next() {
		var a model.AppSession
		if err := rows.Scan(&a.ID, &a.DeviceID, &a.PackageName, &a.AppLabel, &a.StartMs, &a.EndMs, &a.Category); err != nil {
			return nil, fmt.Errorf("scan multi-device app session: %w", err)
		}
		apps = append(apps, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate multi-device app sessions: %w", err)
	}
	return apps, nil
}

func (s *SQLiteStore) queryDevicesPipSessionsLocked(
	ctx context.Context,
	deviceIDs []string,
	startMs, endMs int64,
) (pips []model.PipSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, device_id, pip_package, pip_app_label, under_package, under_app_label, start_ms, end_ms, source
		 FROM pip_sessions
		 WHERE device_id IN (`+sqlInPlaceholders(len(deviceIDs))+`) AND end_ms > ? AND start_ms < ?
		 ORDER BY start_ms ASC`,
		stringArgs(deviceIDs, startMs, endMs)...,
	)
	if err != nil {
		return nil, fmt.Errorf("query multi-device pip sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close multi-device pip session rows: %w", closeErr)
		}
	}()
	for rows.Next() {
		var p model.PipSession
		if err := rows.Scan(
			&p.ID, &p.DeviceID, &p.PipPackage, &p.PipAppLabel, &p.UnderPackage, &p.UnderAppLabel,
			&p.StartMs, &p.EndMs, &p.Source,
		); err != nil {
			return nil, fmt.Errorf("scan multi-device pip session: %w", err)
		}
		pips = append(pips, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate multi-device pip sessions: %w", err)
	}
	return pips, nil
}

func (s *SQLiteStore) queryDevicesMediaSessionsLocked(
	ctx context.Context,
	deviceIDs []string,
	startMs, endMs int64,
) (media []model.MediaSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, device_id, package_name, app_label, start_ms, end_ms, screen_state, audio_output, media_title, media_artist
		 FROM media_sessions
		 WHERE device_id IN (`+sqlInPlaceholders(len(deviceIDs))+`) AND end_ms > ? AND start_ms < ?
		 ORDER BY start_ms ASC`,
		stringArgs(deviceIDs, startMs, endMs)...,
	)
	if err != nil {
		return nil, fmt.Errorf("query multi-device media sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close multi-device media session rows: %w", closeErr)
		}
	}()
	for rows.Next() {
		var m model.MediaSession
		if err := rows.Scan(
			&m.ID, &m.DeviceID, &m.PackageName, &m.AppLabel, &m.StartMs, &m.EndMs,
			&m.ScreenState, &m.AudioOutput, &m.MediaTitle, &m.MediaArtist,
		); err != nil {
			return nil, fmt.Errorf("scan multi-device media session: %w", err)
		}
		media = append(media, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate multi-device media sessions: %w", err)
	}
	return media, nil
}

func (s *SQLiteStore) queryDevicesHotspotSessionsLocked(
	ctx context.Context,
	deviceIDs []string,
	startMs, endMs int64,
) (hotspots []model.HotspotSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, device_id, start_ms, end_ms, source
		 FROM hotspot_sessions
		 WHERE device_id IN (`+sqlInPlaceholders(len(deviceIDs))+`) AND end_ms > ? AND start_ms < ?
		 ORDER BY start_ms ASC`,
		stringArgs(deviceIDs, startMs, endMs)...,
	)
	if err != nil {
		return nil, fmt.Errorf("query multi-device hotspot sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close multi-device hotspot session rows: %w", closeErr)
		}
	}()
	return scanHotspotsWithDevice(rows)
}

func (s *SQLiteStore) queryDevicesHeartbeatsLocked(
	ctx context.Context,
	deviceIDs []string,
	startMs, endMs int64,
) (hbs []model.Heartbeat, retErr error) {
	ph := sqlInPlaceholders(len(deviceIDs))
	priorRows, err := s.db.QueryContext(
		ctx,
		`WITH ranked AS (
			SELECT device_id, timestamp_ms, usage_access_granted, notification_access_granted,
			       accessibility_enabled, battery_opt_ignored, app_version, android_sdk,
			       device_model, report_interval_minutes, source, device_class, platform, os_version,
			       ROW_NUMBER() OVER (PARTITION BY device_id ORDER BY timestamp_ms DESC) AS rn
			FROM heartbeats
			WHERE device_id IN (`+ph+`) AND timestamp_ms < ?
		)
		SELECT device_id, timestamp_ms, usage_access_granted, notification_access_granted,
		       accessibility_enabled, battery_opt_ignored, app_version, android_sdk,
		       device_model, report_interval_minutes, source, device_class, platform, os_version
		FROM ranked
		WHERE rn = 1
		ORDER BY timestamp_ms ASC`,
		stringArgs(deviceIDs, startMs)...,
	)
	if err != nil {
		return nil, fmt.Errorf("query prior multi-device heartbeats: %w", err)
	}
	priors, scanErr := scanHeartbeats(priorRows)
	closeErr := priorRows.Close()
	if scanErr != nil {
		return nil, scanErr
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close prior multi-device heartbeat rows: %w", closeErr)
	}
	hbs = append(hbs, priors...)

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT device_id, timestamp_ms, usage_access_granted, notification_access_granted,
		        accessibility_enabled, battery_opt_ignored, app_version, android_sdk,
		        device_model, report_interval_minutes, source, device_class, platform, os_version
		 FROM heartbeats
		 WHERE device_id IN (`+ph+`) AND timestamp_ms >= ? AND timestamp_ms <= ?
		 ORDER BY timestamp_ms ASC`,
		stringArgs(deviceIDs, startMs, endMs)...,
	)
	if err != nil {
		return nil, fmt.Errorf("query multi-device heartbeats: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close multi-device heartbeat rows: %w", closeErr)
		}
	}()
	inWindow, err := scanHeartbeats(rows)
	if err != nil {
		return nil, err
	}
	return append(hbs, inWindow...), nil
}

func (s *SQLiteStore) queryDevicesCheckinsLocked(
	ctx context.Context,
	deviceIDs []string,
	startMs, endMs int64,
) (checkins []model.ServerCheckin, retErr error) {
	ph := sqlInPlaceholders(len(deviceIDs))
	priorRows, err := s.db.QueryContext(
		ctx,
		`WITH prior AS (
			SELECT device_id, received_at_ms, endpoint, client_cert_cn,
			       ROW_NUMBER() OVER (PARTITION BY device_id ORDER BY received_at_ms DESC) AS rn
			FROM server_checkins
			WHERE device_id IN (`+ph+`) AND received_at_ms < ?
		)
		SELECT device_id, received_at_ms, endpoint, client_cert_cn
		FROM prior
		WHERE rn = 1
		ORDER BY received_at_ms ASC`,
		stringArgs(deviceIDs, startMs)...,
	)
	if err != nil {
		return nil, fmt.Errorf("query prior multi-device server checkins: %w", err)
	}
	priors, scanErr := scanCheckins(priorRows)
	closePriorErr := priorRows.Close()
	if scanErr != nil {
		return nil, scanErr
	}
	if closePriorErr != nil {
		return nil, fmt.Errorf("close prior multi-device server checkin rows: %w", closePriorErr)
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT device_id, received_at_ms, endpoint, client_cert_cn
		 FROM server_checkins
		 WHERE device_id IN (`+ph+`) AND received_at_ms >= ? AND received_at_ms < ?
		 ORDER BY received_at_ms ASC`,
		stringArgs(deviceIDs, startMs, endMs)...,
	)
	if err != nil {
		return nil, fmt.Errorf("query multi-device server checkins: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close multi-device server checkin rows: %w", closeErr)
		}
	}()
	inWindow, err := scanCheckins(rows)
	if err != nil {
		return nil, err
	}
	if len(priors) == 0 {
		return inWindow, nil
	}
	out := make([]model.ServerCheckin, 0, len(priors)+len(inWindow))
	out = append(out, priors...)
	out = append(out, inWindow...)
	return out, nil
}

func (s *SQLiteStore) queryDevicesTamperEventsLocked(
	ctx context.Context,
	deviceIDs []string,
	startMs, endMs int64,
) (events []model.TamperEvent, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, device_id, timestamp_ms, event_type, details
		 FROM tamper_events
		 WHERE device_id IN (`+sqlInPlaceholders(len(deviceIDs))+`) AND timestamp_ms >= ? AND timestamp_ms < ?
		 ORDER BY timestamp_ms ASC, id ASC`,
		stringArgs(deviceIDs, startMs, endMs)...,
	)
	if err != nil {
		return nil, fmt.Errorf("query multi-device tamper events: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close multi-device tamper event rows: %w", closeErr)
		}
	}()
	return scanTamperEvents(rows)
}

// QueryProfileTimelineData loads all sessions, health records, tamper events, and assigned devices for profileID under one lock.
func (s *SQLiteStore) QueryProfileTimelineData(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) (TimelineData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM profiles WHERE profile_id = ?`, profileID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return TimelineData{}, ErrNotFound
	}
	if err != nil {
		return TimelineData{}, fmt.Errorf("query profile: %w", err)
	}

	deviceIDs, irregularIDs, err := s.queryProfileDeviceIDsLocked(ctx, profileID)
	if err != nil {
		return TimelineData{}, err
	}
	apps, err := s.queryProfileAppSessionsLocked(ctx, profileID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	pips, err := s.queryProfilePipSessionsLocked(ctx, profileID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	media, err := s.queryProfileMediaSessionsLocked(ctx, profileID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	hotspots, err := s.queryProfileHotspotSessionsLocked(ctx, profileID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	hbStart, hbEnd := clampHealthWindow(startMs, endMs)
	heartbeats, err := s.queryProfileHeartbeatsLocked(ctx, profileID, hbStart, hbEnd)
	if err != nil {
		return TimelineData{}, err
	}
	checkins, err := s.queryProfileCheckinsLocked(ctx, profileID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	tamperEvents, err := s.queryProfileTamperEventsLocked(ctx, profileID, startMs, endMs)
	if err != nil {
		return TimelineData{}, err
	}
	return TimelineData{
		AppSessions:        apps,
		PipSessions:        pips,
		MediaSessions:      media,
		HotspotSessions:    hotspots,
		Heartbeats:         heartbeats,
		ServerCheckins:     checkins,
		TamperEvents:       tamperEvents,
		DeviceIDs:          deviceIDs,
		IrregularDeviceIDs: irregularIDs,
	}, nil
}

func (s *SQLiteStore) queryProfileDeviceIDsLocked(
	ctx context.Context,
	profileID string,
) (deviceIDs []string, irregularIDs []string, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT device_id, irregular_checkins FROM devices WHERE profile_id = ? ORDER BY device_id ASC`,
		profileID,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("query profile devices: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close profile device rows: %w", closeErr)
		}
	}()

	for rows.Next() {
		var id string
		var irregular int
		if err := rows.Scan(&id, &irregular); err != nil {
			return nil, nil, fmt.Errorf("scan profile device: %w", err)
		}
		deviceIDs = append(deviceIDs, id)
		if irregular != 0 {
			irregularIDs = append(irregularIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate profile devices: %w", err)
	}
	return deviceIDs, irregularIDs, nil
}

// ListProfiles returns all profiles with their assigned devices sorted by display name.
func (s *SQLiteStore) ListProfiles(ctx context.Context) (profiles []model.Profile, retErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	devices, err := s.listDevicesLocked(ctx)
	if err != nil {
		return nil, err
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT profile_id, display_name, created_at_ms
		 FROM profiles
		 ORDER BY display_name COLLATE NOCASE ASC, profile_id ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("query profiles: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close profile rows: %w", closeErr)
		}
	}()

	byProfile := make(map[string][]model.DeviceSummary)
	for _, d := range devices {
		if d.ProfileID != "" {
			byProfile[d.ProfileID] = append(byProfile[d.ProfileID], d)
		}
	}

	profiles = []model.Profile{}
	for rows.Next() {
		var p model.Profile
		if err := rows.Scan(&p.ProfileID, &p.DisplayName, &p.CreatedAtMs); err != nil {
			return nil, fmt.Errorf("scan profile: %w", err)
		}
		if assigned := byProfile[p.ProfileID]; len(assigned) > 0 {
			p.Devices = assigned
		} else {
			p.Devices = []model.DeviceSummary{}
		}
		profiles = append(profiles, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profiles: %w", err)
	}
	return profiles, nil
}

// UpsertProfile creates or renames a profile.
func (s *SQLiteStore) UpsertProfile(ctx context.Context, profileID, displayName string, nowMs int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.ExecContext(
		ctx,
		`INSERT INTO profiles(profile_id, display_name, created_at_ms)
		 VALUES (?, ?, ?)
		 ON CONFLICT(profile_id) DO UPDATE SET display_name = excluded.display_name`,
		profileID, displayName, nowMs,
	)
	if err != nil {
		return fmt.Errorf("upsert profile: %w", err)
	}
	return nil
}

// DeleteProfile unassigns all devices from profileID and deletes the profile.
func (s *SQLiteStore) DeleteProfile(ctx context.Context, profileID string) (retErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && retErr == nil {
			retErr = fmt.Errorf("rollback tx: %w", rbErr)
		}
	}()

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE devices SET profile_id = '' WHERE profile_id = ?`,
		profileID,
	); err != nil {
		return fmt.Errorf("unassign profile devices: %w", err)
	}

	res, err := tx.ExecContext(
		ctx,
		`DELETE FROM profiles WHERE profile_id = ?`,
		profileID,
	)
	if err != nil {
		return fmt.Errorf("delete profile: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read deleted profile rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// AssignDeviceProfile links deviceID to profileID, or unassigns it when profileID is empty.
func (s *SQLiteStore) AssignDeviceProfile(ctx context.Context, deviceID, profileID string) (retErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && retErr == nil {
			retErr = fmt.Errorf("rollback tx: %w", rbErr)
		}
	}()

	if profileID != "" {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM profiles WHERE profile_id = ?`, profileID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("query profile: %w", err)
		}
	}

	res, err := tx.ExecContext(
		ctx,
		`UPDATE devices SET profile_id = ? WHERE device_id = ?`,
		profileID, deviceID,
	)
	if err != nil {
		return fmt.Errorf("assign device profile: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read assigned device rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// SetDeviceIrregularCheckins sets whether deviceID is expected to check in irregularly.
func (s *SQLiteStore) SetDeviceIrregularCheckins(ctx context.Context, deviceID string, irregular bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	val := 0
	if irregular {
		val = 1
	}
	res, err := s.db.ExecContext(
		ctx,
		`UPDATE devices SET irregular_checkins = ? WHERE device_id = ?`,
		val, deviceID,
	)
	if err != nil {
		return fmt.Errorf("update device irregular_checkins: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read updated device rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// SetDeviceReportInterval saves the server-configured report interval in minutes for deviceID.
func (s *SQLiteStore) SetDeviceReportInterval(ctx context.Context, deviceID string, intervalMinutes int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.db.ExecContext(
		ctx,
		`UPDATE devices SET report_interval_minutes = ? WHERE device_id = ?`,
		intervalMinutes, deviceID,
	)
	if err != nil {
		return fmt.Errorf("update device report_interval_minutes: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read updated device rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// GetDeviceReportInterval returns the server-configured report interval in minutes for deviceID, or 0 if unset.
func (s *SQLiteStore) GetDeviceReportInterval(ctx context.Context, deviceID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var interval int
	err := s.db.QueryRowContext(
		ctx,
		`SELECT report_interval_minutes FROM devices WHERE device_id = ?`,
		deviceID,
	).Scan(&interval)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("query device report_interval_minutes: %w", err)
	}
	return interval, nil
}

// GetDevicePlatform returns the known platform and device_class for deviceID.
func (s *SQLiteStore) GetDevicePlatform(ctx context.Context, deviceID string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var devPlatform, devClass string
	var hbPlatform, hbClass sql.NullString
	err := s.db.QueryRowContext(
		ctx,
		`SELECT
			d.platform,
			d.device_class,
			(SELECT h.platform FROM heartbeats h WHERE h.device_id = d.device_id ORDER BY h.timestamp_ms DESC LIMIT 1),
			(SELECT h.device_class FROM heartbeats h WHERE h.device_id = d.device_id ORDER BY h.timestamp_ms DESC LIMIT 1)
		FROM devices d
		WHERE d.device_id = ?`,
		deviceID,
	).Scan(&devPlatform, &devClass, &hbPlatform, &hbClass)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("query device platform: %w", err)
	}
	platform := devPlatform
	if hbPlatform.Valid && hbPlatform.String != "" {
		platform = hbPlatform.String
	}
	deviceClass := devClass
	if hbClass.Valid && hbClass.String != "" {
		deviceClass = hbClass.String
	}
	return platform, deviceClass, nil
}

// evaluateAppVersionUpdate checks whether reportedAppVersion rolls back or breaks a parseable baseline.
// It returns the version string to store and any version_rollback event details.
func evaluateAppVersionUpdate(existingAppVersion, reportedAppVersion string) (appVersionToStore, rollbackDetails string) {
	if version.IsParseable(existingAppVersion) && reportedAppVersion != "" && !version.IsParseable(reportedAppVersion) {
		return "", fmt.Sprintf("client reported unparseable version %q after %s", reportedAppVersion, existingAppVersion)
	}
	if version.IsRollback(existingAppVersion, reportedAppVersion) {
		return reportedAppVersion, fmt.Sprintf("client version rolled back from %s to %s", existingAppVersion, reportedAppVersion)
	}
	return reportedAppVersion, ""
}

func insertTamperEventTx(
	ctx context.Context,
	tx *sql.Tx,
	deviceID string,
	timestampMs int64,
	eventType, details string,
) error {
	_, err := tx.ExecContext(
		ctx,
		`INSERT INTO tamper_events(device_id, timestamp_ms, event_type, details)
		 VALUES (?, ?, ?, ?)`,
		deviceID, timestampMs, eventType, details,
	)
	return err
}

// UpdateDeviceMetadata updates non-empty version and platform metadata for an existing device
// and records a version_rollback tamper event when appVersion regresses or becomes unparseable.
func (s *SQLiteStore) UpdateDeviceMetadata(ctx context.Context, deviceID, appVersion, platform, deviceClass string, nowMs int64) (retErr error) {
	appVersion = strings.TrimSpace(appVersion)
	platform = strings.TrimSpace(platform)
	deviceClass = strings.TrimSpace(deviceClass)
	if appVersion == "" && platform == "" && deviceClass == "" {
		return nil
	}
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update device metadata tx: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && retErr == nil {
			retErr = fmt.Errorf("rollback update device metadata tx: %w", rbErr)
		}
	}()

	var existingAppVersion string
	err = tx.QueryRowContext(
		ctx,
		`SELECT app_version FROM devices WHERE device_id = ?`,
		deviceID,
	).Scan(&existingAppVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("query existing device version: %w", err)
	}

	appVersionToStore, rollbackDetails := evaluateAppVersionUpdate(existingAppVersion, appVersion)

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE devices SET
			app_version = CASE WHEN ? != '' THEN ? ELSE app_version END,
			platform = CASE WHEN ? != '' THEN ? ELSE platform END,
			device_class = CASE WHEN ? != '' THEN ? ELSE device_class END
		WHERE device_id = ?`,
		appVersionToStore, appVersionToStore,
		platform, platform,
		deviceClass, deviceClass,
		deviceID,
	); err != nil {
		return fmt.Errorf("update device metadata: %w", err)
	}

	if rollbackDetails != "" {
		if err := insertTamperEventTx(
			ctx, tx, deviceID, nowMs, "version_rollback", rollbackDetails,
		); err != nil {
			return fmt.Errorf("insert version_rollback tamper event: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update device metadata tx: %w", err)
	}
	return nil
}

// QueryProfileSessions loads all sessions across every device assigned to profileID overlapping [startMs, endMs).
func (s *SQLiteStore) QueryProfileSessions(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) ([]model.AppSession, []model.PipSession, []model.MediaSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM profiles WHERE profile_id = ?`, profileID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("query profile: %w", err)
	}

	apps, err := s.queryProfileAppSessionsLocked(ctx, profileID, startMs, endMs)
	if err != nil {
		return nil, nil, nil, err
	}
	pips, err := s.queryProfilePipSessionsLocked(ctx, profileID, startMs, endMs)
	if err != nil {
		return nil, nil, nil, err
	}
	media, err := s.queryProfileMediaSessionsLocked(ctx, profileID, startMs, endMs)
	if err != nil {
		return nil, nil, nil, err
	}
	return apps, pips, media, nil
}

func (s *SQLiteStore) queryProfileAppSessionsLocked(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) (apps []model.AppSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT a.id, a.device_id, a.package_name, a.app_label, a.start_ms, a.end_ms, a.category
		 FROM app_sessions a
		 INNER JOIN devices d ON d.device_id = a.device_id
		 WHERE d.profile_id = ? AND a.end_ms > ? AND a.start_ms < ?
		 ORDER BY a.start_ms ASC`,
		profileID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query profile app sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close profile app session rows: %w", closeErr)
		}
	}()

	for rows.Next() {
		var a model.AppSession
		if err := rows.Scan(&a.ID, &a.DeviceID, &a.PackageName, &a.AppLabel, &a.StartMs, &a.EndMs, &a.Category); err != nil {
			return nil, fmt.Errorf("scan profile app session: %w", err)
		}
		apps = append(apps, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profile app sessions: %w", err)
	}
	return apps, nil
}

func (s *SQLiteStore) queryProfilePipSessionsLocked(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) (pips []model.PipSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT p.id, p.device_id, p.pip_package, p.pip_app_label, p.under_package, p.under_app_label, p.start_ms, p.end_ms, p.source
		 FROM pip_sessions p
		 INNER JOIN devices d ON d.device_id = p.device_id
		 WHERE d.profile_id = ? AND p.end_ms > ? AND p.start_ms < ?
		 ORDER BY p.start_ms ASC`,
		profileID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query profile pip sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close profile pip session rows: %w", closeErr)
		}
	}()

	for rows.Next() {
		var p model.PipSession
		if err := rows.Scan(
			&p.ID, &p.DeviceID, &p.PipPackage, &p.PipAppLabel, &p.UnderPackage, &p.UnderAppLabel,
			&p.StartMs, &p.EndMs, &p.Source,
		); err != nil {
			return nil, fmt.Errorf("scan profile pip session: %w", err)
		}
		pips = append(pips, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profile pip sessions: %w", err)
	}
	return pips, nil
}

func (s *SQLiteStore) queryProfileMediaSessionsLocked(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) (media []model.MediaSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT m.id, m.device_id, m.package_name, m.app_label, m.start_ms, m.end_ms, m.screen_state, m.audio_output, m.media_title, m.media_artist
		 FROM media_sessions m
		 INNER JOIN devices d ON d.device_id = m.device_id
		 WHERE d.profile_id = ? AND m.end_ms > ? AND m.start_ms < ?
		 ORDER BY m.start_ms ASC`,
		profileID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query profile media sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close profile media session rows: %w", closeErr)
		}
	}()

	for rows.Next() {
		var m model.MediaSession
		if err := rows.Scan(
			&m.ID, &m.DeviceID, &m.PackageName, &m.AppLabel, &m.StartMs, &m.EndMs,
			&m.ScreenState, &m.AudioOutput, &m.MediaTitle, &m.MediaArtist,
		); err != nil {
			return nil, fmt.Errorf("scan profile media session: %w", err)
		}
		media = append(media, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profile media sessions: %w", err)
	}
	return media, nil
}

// RecordServerCheckin records a server contact for a known device inside one transaction.
// It resolves an empty deviceID by clientCertCN and ignores unknown devices.
// It returns ErrDeviceOwnerMismatch when clientCertCN conflicts with the recorded device owner.
func (s *SQLiteStore) RecordServerCheckin(
	ctx context.Context,
	deviceID, endpoint, clientCertCN string,
	receivedAtMs int64,
) (retErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && retErr == nil {
			retErr = fmt.Errorf("rollback tx: %w", rbErr)
		}
	}()

	targetID := deviceID
	if targetID != "" {
		var existingCN string
		err := tx.QueryRowContext(
			ctx,
			`SELECT client_cert_cn FROM devices WHERE device_id = ?`,
			targetID,
		).Scan(&existingCN)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("query device owner: %w", err)
		}
		if clientCertCN != "" && existingCN != "" && existingCN != clientCertCN {
			return ErrDeviceOwnerMismatch
		}
	} else if clientCertCN != "" {
		rows, err := tx.QueryContext(
			ctx,
			`SELECT device_id FROM devices WHERE client_cert_cn = ? LIMIT 2`,
			clientCertCN,
		)
		if err != nil {
			return fmt.Errorf("resolve device by cert cn: %w", err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				// Ignore close error because rows.Scan already failed.
				_ = rows.Close()
				return fmt.Errorf("scan device by cert cn: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			// Ignore close error because row iteration already failed.
			_ = rows.Close()
			return fmt.Errorf("iterate devices by cert cn: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close device rows: %w", err)
		}
		if len(ids) != 1 {
			return nil
		}
		targetID = ids[0]
	}
	if targetID == "" {
		return nil
	}

	if err := insertServerCheckinTx(ctx, tx, targetID, endpoint, clientCertCN, receivedAtMs); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// RecordSignedServerCheckin checks last_seq and records a server contact in one transaction.
// It returns ErrNotFound for unpaired devices, ErrSequenceReplay on replay, and ErrDeviceOwnerMismatch on owner conflict.
func (s *SQLiteStore) RecordSignedServerCheckin(
	ctx context.Context,
	deviceID, endpoint, clientCertCN string,
	receivedAtMs int64,
	seq uint64,
) (retErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && retErr == nil {
			retErr = fmt.Errorf("rollback tx: %w", rbErr)
		}
	}()

	var lastSeq int64
	err = tx.QueryRowContext(
		ctx,
		`SELECT last_seq FROM device_keys WHERE device_id = ?`,
		deviceID,
	).Scan(&lastSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("query device sequence: %w", err)
	}
	if seq == 0 || seq > math.MaxInt64 || int64(seq) <= lastSeq {
		return ErrSequenceReplay
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE device_keys SET last_seq = ? WHERE device_id = ?`,
		int64(seq), deviceID,
	); err != nil {
		return fmt.Errorf("advance device sequence: %w", err)
	}

	var existingCN string
	err = tx.QueryRowContext(
		ctx,
		`SELECT client_cert_cn FROM devices WHERE device_id = ?`,
		deviceID,
	).Scan(&existingCN)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("query device owner: %w", err)
	}
	if clientCertCN != "" && existingCN != "" && existingCN != clientCertCN {
		return ErrDeviceOwnerMismatch
	}

	if err := insertServerCheckinTx(ctx, tx, deviceID, endpoint, clientCertCN, receivedAtMs); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

func insertServerCheckinTx(
	ctx context.Context,
	tx *sql.Tx,
	deviceID, endpoint, clientCertCN string,
	receivedAtMs int64,
) error {
	if _, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO server_checkins(device_id, received_at_ms, endpoint, client_cert_cn)
		 VALUES (?, ?, ?, ?)`,
		deviceID, receivedAtMs, endpoint, clientCertCN,
	); err != nil {
		return fmt.Errorf("record server checkin: %w", err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE devices SET last_seen_ms = MAX(last_seen_ms, ?) WHERE device_id = ?`,
		receivedAtMs, deviceID,
	); err != nil {
		return fmt.Errorf("update device last_seen_ms: %w", err)
	}
	return nil
}

const healthLookaroundMs = 24 * 60 * 60 * 1000

func clampHealthWindow(startMs, endMs int64) (int64, int64) {
	hbStart := int64(0)
	if startMs >= healthLookaroundMs {
		hbStart = startMs - healthLookaroundMs
	}
	hbEnd := int64(math.MaxInt64)
	if endMs <= math.MaxInt64-healthLookaroundMs {
		hbEnd = endMs + healthLookaroundMs
	}
	return hbStart, hbEnd
}

// QueryHealth loads device heartbeats (with boundary lookaround) and live server contacts for [startMs, endMs).
func (s *SQLiteStore) QueryHealth(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) ([]model.Heartbeat, []model.ServerCheckin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	hbStart, hbEnd := clampHealthWindow(startMs, endMs)
	hbs, err := s.queryHeartbeatsLocked(ctx, deviceID, hbStart, hbEnd)
	if err != nil {
		return nil, nil, err
	}
	checkins, err := s.queryCheckinsLocked(ctx, deviceID, startMs, endMs)
	if err != nil {
		return nil, nil, err
	}
	return hbs, checkins, nil
}

// QueryProfileHealth loads heartbeats and live server contacts across all devices in profileID.
func (s *SQLiteStore) QueryProfileHealth(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) ([]model.Heartbeat, []model.ServerCheckin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	hbStart, hbEnd := clampHealthWindow(startMs, endMs)
	hbs, err := s.queryProfileHeartbeatsLocked(ctx, profileID, hbStart, hbEnd)
	if err != nil {
		return nil, nil, err
	}
	checkins, err := s.queryProfileCheckinsLocked(ctx, profileID, startMs, endMs)
	if err != nil {
		return nil, nil, err
	}
	return hbs, checkins, nil
}

func (s *SQLiteStore) queryHeartbeatsLocked(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) (hbs []model.Heartbeat, retErr error) {
	// Include one prior heartbeat before startMs so multi-day clean desktop
	// shutdown or sleep periods remain classified as inactive.
	var prior model.Heartbeat
	var pUsage, pNotif, pAccess, pBatt int
	err := s.db.QueryRowContext(
		ctx,
		`SELECT device_id, timestamp_ms, usage_access_granted, notification_access_granted,
		        accessibility_enabled, battery_opt_ignored, app_version, android_sdk,
		        device_model, report_interval_minutes, source, device_class, platform, os_version
		 FROM heartbeats
		 WHERE device_id = ? AND timestamp_ms < ?
		 ORDER BY timestamp_ms DESC
		 LIMIT 1`,
		deviceID, startMs,
	).Scan(
		&prior.DeviceID, &prior.TimestampMs, &pUsage, &pNotif, &pAccess, &pBatt,
		&prior.AppVersion, &prior.AndroidSDK, &prior.DeviceModel,
		&prior.ReportIntervalMinutes, &prior.Source, &prior.DeviceClass, &prior.Platform, &prior.OSVersion,
	)
	if err == nil {
		prior.UsageAccessGranted = pUsage != 0
		prior.NotificationAccessGranted = pNotif != 0
		prior.AccessibilityEnabled = pAccess != 0
		prior.BatteryOptIgnored = pBatt != 0
		hbs = append(hbs, prior)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("query prior heartbeat: %w", err)
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT device_id, timestamp_ms, usage_access_granted, notification_access_granted,
		        accessibility_enabled, battery_opt_ignored, app_version, android_sdk,
		        device_model, report_interval_minutes, source, device_class, platform, os_version
		 FROM heartbeats
		 WHERE device_id = ? AND timestamp_ms >= ? AND timestamp_ms <= ?
		 ORDER BY timestamp_ms ASC`,
		deviceID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query heartbeats: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close heartbeat rows: %w", closeErr)
		}
	}()
	inWindow, err := scanHeartbeats(rows)
	if err != nil {
		return nil, err
	}
	return append(hbs, inWindow...), nil
}

func (s *SQLiteStore) queryProfileHeartbeatsLocked(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) (hbs []model.Heartbeat, retErr error) {
	// Include one prior heartbeat per profile device before startMs for multi-day
	// clean desktop inactive periods.
	priorRows, err := s.db.QueryContext(
		ctx,
		`WITH ranked AS (
			SELECT h.device_id, h.timestamp_ms, h.usage_access_granted, h.notification_access_granted,
			       h.accessibility_enabled, h.battery_opt_ignored, h.app_version, h.android_sdk,
			       h.device_model, h.report_interval_minutes, h.source, h.device_class, h.platform, h.os_version,
			       ROW_NUMBER() OVER (PARTITION BY h.device_id ORDER BY h.timestamp_ms DESC) AS rn
			FROM heartbeats h
			INNER JOIN devices d ON d.device_id = h.device_id
			WHERE d.profile_id = ? AND h.timestamp_ms < ?
		)
		SELECT device_id, timestamp_ms, usage_access_granted, notification_access_granted,
		       accessibility_enabled, battery_opt_ignored, app_version, android_sdk,
		       device_model, report_interval_minutes, source, device_class, platform, os_version
		FROM ranked
		WHERE rn = 1
		ORDER BY timestamp_ms ASC`,
		profileID, startMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query prior profile heartbeats: %w", err)
	}
	priors, scanErr := scanHeartbeats(priorRows)
	closeErr := priorRows.Close()
	if scanErr != nil {
		return nil, scanErr
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close prior profile heartbeat rows: %w", closeErr)
	}
	hbs = append(hbs, priors...)

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT h.device_id, h.timestamp_ms, h.usage_access_granted, h.notification_access_granted,
		        h.accessibility_enabled, h.battery_opt_ignored, h.app_version, h.android_sdk,
		        h.device_model, h.report_interval_minutes, h.source, h.device_class, h.platform, h.os_version
		 FROM heartbeats h
		 INNER JOIN devices d ON d.device_id = h.device_id
		 WHERE d.profile_id = ? AND h.timestamp_ms >= ? AND h.timestamp_ms <= ?
		 ORDER BY h.timestamp_ms ASC`,
		profileID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query profile heartbeats: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close profile heartbeat rows: %w", closeErr)
		}
	}()
	inWindow, err := scanHeartbeats(rows)
	if err != nil {
		return nil, err
	}
	return append(hbs, inWindow...), nil
}

func scanHeartbeats(rows *sql.Rows) ([]model.Heartbeat, error) {
	var out []model.Heartbeat
	for rows.Next() {
		var hb model.Heartbeat
		var usage, notif, access, batt int
		if err := rows.Scan(
			&hb.DeviceID, &hb.TimestampMs, &usage, &notif, &access, &batt,
			&hb.AppVersion, &hb.AndroidSDK, &hb.DeviceModel,
			&hb.ReportIntervalMinutes, &hb.Source, &hb.DeviceClass, &hb.Platform, &hb.OSVersion,
		); err != nil {
			return nil, fmt.Errorf("scan heartbeat: %w", err)
		}
		hb.UsageAccessGranted = usage != 0
		hb.NotificationAccessGranted = notif != 0
		hb.AccessibilityEnabled = access != 0
		hb.BatteryOptIgnored = batt != 0
		out = append(out, hb)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate heartbeats: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) queryCheckinsLocked(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) (checkins []model.ServerCheckin, retErr error) {
	var prior model.ServerCheckin
	err := s.db.QueryRowContext(
		ctx,
		`SELECT device_id, received_at_ms, endpoint, client_cert_cn
		 FROM server_checkins
		 WHERE device_id = ? AND received_at_ms < ?
		 ORDER BY received_at_ms DESC
		 LIMIT 1`,
		deviceID, startMs,
	).Scan(&prior.DeviceID, &prior.ReceivedAtMs, &prior.Endpoint, &prior.ClientCertCN)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("query prior server checkin: %w", err)
	}
	hasPrior := err == nil

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT device_id, received_at_ms, endpoint, client_cert_cn
		 FROM server_checkins
		 WHERE device_id = ? AND received_at_ms >= ? AND received_at_ms < ?
		 ORDER BY received_at_ms ASC`,
		deviceID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query server checkins: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close server checkin rows: %w", closeErr)
		}
	}()
	inWindow, err := scanCheckins(rows)
	if err != nil {
		return nil, err
	}
	if !hasPrior {
		return inWindow, nil
	}
	out := make([]model.ServerCheckin, 0, len(inWindow)+1)
	out = append(out, prior)
	out = append(out, inWindow...)
	return out, nil
}

func (s *SQLiteStore) queryProfileCheckinsLocked(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) (checkins []model.ServerCheckin, retErr error) {
	priorRows, err := s.db.QueryContext(
		ctx,
		`WITH prior AS (
			SELECT c.device_id, c.received_at_ms, c.endpoint, c.client_cert_cn,
			       ROW_NUMBER() OVER (PARTITION BY c.device_id ORDER BY c.received_at_ms DESC) AS rn
			FROM server_checkins c
			INNER JOIN devices d ON d.device_id = c.device_id
			WHERE d.profile_id = ? AND c.received_at_ms < ?
		)
		SELECT device_id, received_at_ms, endpoint, client_cert_cn
		FROM prior
		WHERE rn = 1
		ORDER BY received_at_ms ASC`,
		profileID, startMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query prior profile server checkins: %w", err)
	}
	priors, scanErr := scanCheckins(priorRows)
	closePriorErr := priorRows.Close()
	if scanErr != nil {
		return nil, scanErr
	}
	if closePriorErr != nil {
		return nil, fmt.Errorf("close prior profile server checkin rows: %w", closePriorErr)
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT c.device_id, c.received_at_ms, c.endpoint, c.client_cert_cn
		 FROM server_checkins c
		 INNER JOIN devices d ON d.device_id = c.device_id
		 WHERE d.profile_id = ? AND c.received_at_ms >= ? AND c.received_at_ms < ?
		 ORDER BY c.received_at_ms ASC`,
		profileID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query profile server checkins: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close profile server checkin rows: %w", closeErr)
		}
	}()
	inWindow, err := scanCheckins(rows)
	if err != nil {
		return nil, err
	}
	if len(priors) == 0 {
		return inWindow, nil
	}
	out := make([]model.ServerCheckin, 0, len(priors)+len(inWindow))
	out = append(out, priors...)
	out = append(out, inWindow...)
	return out, nil
}

func scanCheckins(rows *sql.Rows) ([]model.ServerCheckin, error) {
	var out []model.ServerCheckin
	for rows.Next() {
		var ck model.ServerCheckin
		if err := rows.Scan(&ck.DeviceID, &ck.ReceivedAtMs, &ck.Endpoint, &ck.ClientCertCN); err != nil {
			return nil, fmt.Errorf("scan server checkin: %w", err)
		}
		out = append(out, ck)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate server checkins: %w", err)
	}
	return out, nil
}

// CreatePairingToken stores a hashed one-time pairing token with an expiration timestamp.
func (s *SQLiteStore) CreatePairingToken(
	ctx context.Context,
	tokenHash, restrictedDeviceID string,
	createdAtMs, expiresAtMs int64,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO pairing_tokens(token_hash, device_id, created_at_ms, expires_at_ms, used_at_ms)
		 VALUES (?, ?, ?, ?, 0)`,
		tokenHash, restrictedDeviceID, createdAtMs, expiresAtMs,
	); err != nil {
		return fmt.Errorf("insert pairing token: %w", err)
	}
	return nil
}

// CompletePairing consumes a one-time pairing token and binds a hardware public key to deviceID.
func (s *SQLiteStore) CompletePairing(
	ctx context.Context,
	tokenHash, deviceID, deviceLabel, clientCertCN string,
	spkiDER []byte,
	keyFingerprint string,
	hardwareBacked bool,
	attestationJSON string,
	nowMs int64,
) (retErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && retErr == nil {
			retErr = fmt.Errorf("rollback tx: %w", rbErr)
		}
	}()

	var restrictedDevice string
	var expiresAt, usedAt int64
	err = tx.QueryRowContext(
		ctx,
		`SELECT device_id, expires_at_ms, used_at_ms FROM pairing_tokens WHERE token_hash = ?`,
		tokenHash,
	).Scan(&restrictedDevice, &expiresAt, &usedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidPairingToken
	}
	if err != nil {
		return fmt.Errorf("query pairing token: %w", err)
	}
	if usedAt != 0 || nowMs > expiresAt {
		return ErrInvalidPairingToken
	}
	if restrictedDevice != "" && restrictedDevice != deviceID {
		return ErrInvalidPairingToken
	}

	var existingKey int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM device_keys WHERE device_id = ?`, deviceID).Scan(&existingKey)
	if err == nil {
		return ErrAlreadyPaired
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check existing device key: %w", err)
	}

	if clientCertCN != "" {
		var existingCN string
		err := tx.QueryRowContext(ctx, `SELECT client_cert_cn FROM devices WHERE device_id = ?`, deviceID).Scan(&existingCN)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("query device owner: %w", err)
		}
		if err == nil && existingCN != "" && existingCN != clientCertCN {
			return ErrDeviceOwnerMismatch
		}
	}

	if _, err := tx.ExecContext(
		ctx,
		`UPDATE pairing_tokens SET used_at_ms = ? WHERE token_hash = ?`,
		nowMs, tokenHash,
	); err != nil {
		return fmt.Errorf("consume pairing token: %w", err)
	}

	label := deviceLabel
	if label == "" {
		label = deviceID
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO devices(device_id, device_label, client_cert_cn, last_seen_ms)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(device_id) DO UPDATE SET
			device_label = CASE WHEN devices.device_label = '' OR devices.device_label = devices.device_id THEN excluded.device_label ELSE devices.device_label END,
			client_cert_cn = CASE WHEN excluded.client_cert_cn != '' THEN excluded.client_cert_cn ELSE devices.client_cert_cn END,
			last_seen_ms = MAX(devices.last_seen_ms, excluded.last_seen_ms)`,
		deviceID, label, clientCertCN, nowMs,
	); err != nil {
		return fmt.Errorf("upsert paired device: %w", err)
	}

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO device_keys(
			device_id, public_key_spki, key_fingerprint, hardware_backed,
			attestation_json, paired_at_ms, last_seq
		) VALUES (?, ?, ?, ?, ?, ?, 0)`,
		deviceID, spkiDER, keyFingerprint, boolToInt(hardwareBacked), attestationJSON, nowMs,
	); err != nil {
		return fmt.Errorf("insert device key: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// GetDeviceCertCN returns the recorded client certificate CN for deviceID, or ErrNotFound if unknown.
func (s *SQLiteStore) GetDeviceCertCN(ctx context.Context, deviceID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var cn string
	err := s.db.QueryRowContext(
		ctx,
		`SELECT client_cert_cn FROM devices WHERE device_id = ?`,
		deviceID,
	).Scan(&cn)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("query device cert cn: %w", err)
	}
	return cn, nil
}

// ResolveDeviceByCertCN returns the unique device_id bound to clientCertCN.
// It returns ErrNotFound when no device matches and ErrAmbiguousDevice when multiple devices share clientCertCN.
func (s *SQLiteStore) ResolveDeviceByCertCN(ctx context.Context, clientCertCN string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT device_id FROM devices WHERE client_cert_cn = ? LIMIT 2`,
		clientCertCN,
	)
	if err != nil {
		return "", fmt.Errorf("resolve device by cert cn: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			// Ignore close error because rows.Scan already failed.
			_ = rows.Close()
			return "", fmt.Errorf("scan device by cert cn: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		// Ignore close error because row iteration already failed.
		_ = rows.Close()
		return "", fmt.Errorf("iterate devices by cert cn: %w", err)
	}
	if err := rows.Close(); err != nil {
		return "", fmt.Errorf("close device rows: %w", err)
	}
	if len(ids) == 0 {
		return "", ErrNotFound
	}
	if len(ids) > 1 {
		return "", ErrAmbiguousDevice
	}
	return ids[0], nil
}

// GetDeviceLastReportedPoint returns the highest telemetry timestamp accepted for deviceID, or 0 if none exists.
func (s *SQLiteStore) GetDeviceLastReportedPoint(ctx context.Context, deviceID string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var lastPointMs int64
	err := s.db.QueryRowContext(
		ctx,
		`SELECT last_reported_point_ms FROM devices WHERE device_id = ?`,
		deviceID,
	).Scan(&lastPointMs)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("query device last reported point: %w", err)
	}
	return lastPointMs, nil
}

// GetDeviceKey loads the paired public key record for deviceID.
func (s *SQLiteStore) GetDeviceKey(ctx context.Context, deviceID string) (*model.DeviceKeyRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var rec model.DeviceKeyRecord
	var hw int
	var lastSeq int64
	err := s.db.QueryRowContext(
		ctx,
		`SELECT device_id, public_key_spki, key_fingerprint, hardware_backed, attestation_json, paired_at_ms, last_seq
		 FROM device_keys
		 WHERE device_id = ?`,
		deviceID,
	).Scan(&rec.DeviceID, &rec.PublicKeySPKI, &rec.KeyFingerprint, &hw, &rec.AttestationJSON, &rec.PairedAtMs, &lastSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("query device key: %w", err)
	}
	rec.HardwareBacked = hw != 0
	if lastSeq > 0 {
		rec.LastSeq = uint64(lastSeq)
	}
	return &rec, nil
}

// RevokeDevicePairing deletes the hardware key binding for deviceID so an operator can re-pair it.
func (s *SQLiteStore) RevokeDevicePairing(ctx context.Context, deviceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.db.ExecContext(ctx, `DELETE FROM device_keys WHERE device_id = ?`, deviceID)
	if err != nil {
		return fmt.Errorf("delete device key: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read revoked key rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// RecordSignedRejection advances last_seq and inserts rejection tamper events in one transaction.
func (s *SQLiteStore) RecordSignedRejection(
	ctx context.Context,
	deviceID string,
	seq uint64,
	eventType, details string,
	integrityAlerts []string,
	nowMs int64,
) (retErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin signed rejection tx: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && retErr == nil {
			retErr = fmt.Errorf("rollback signed rejection tx: %w", rbErr)
		}
	}()

	var lastSeq int64
	err = tx.QueryRowContext(
		ctx,
		`SELECT last_seq FROM device_keys WHERE device_id = ?`,
		deviceID,
	).Scan(&lastSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("query device sequence: %w", err)
	}
	if seq == 0 || seq > math.MaxInt64 || int64(seq) <= lastSeq {
		return ErrSequenceReplay
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE device_keys SET last_seq = ? WHERE device_id = ?`,
		int64(seq), deviceID,
	); err != nil {
		return fmt.Errorf("advance device sequence: %w", err)
	}

	for _, alert := range integrityAlerts {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO tamper_events(device_id, timestamp_ms, event_type, details)
			 VALUES (?, ?, ?, ?)`,
			deviceID, nowMs, "db_integrity_tampered", strings.TrimSpace(alert),
		); err != nil {
			return fmt.Errorf("insert integrity alert: %w", err)
		}
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO tamper_events(device_id, timestamp_ms, event_type, details)
		 VALUES (?, ?, ?, ?)`,
		deviceID, nowMs, eventType, details,
	); err != nil {
		return fmt.Errorf("insert rejection tamper event: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit signed rejection tx: %w", err)
	}
	return nil
}

// RecordTamperEvent appends a security alert for a rejected signature, replay, or pairing attempt.
func (s *SQLiteStore) RecordTamperEvent(
	ctx context.Context,
	deviceID, eventType, details string,
	nowMs int64,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO tamper_events(device_id, timestamp_ms, event_type, details)
		 VALUES (?, ?, ?, ?)`,
		deviceID, nowMs, eventType, details,
	); err != nil {
		return fmt.Errorf("insert tamper event: %w", err)
	}
	return nil
}

// ListTamperEvents returns recent tamper events sorted newest first.
func (s *SQLiteStore) ListTamperEvents(ctx context.Context, limit int) ([]model.TamperEvent, error) {
	return s.ListTamperEventsFiltered(ctx, "", "", limit)
}

// ListTamperEventsFiltered returns recent tamper events filtered by optional deviceID and eventType.
func (s *SQLiteStore) ListTamperEventsFiltered(
	ctx context.Context,
	deviceID, eventType string,
	limit int,
) (events []model.TamperEvent, retErr error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var where []string
	var args []any
	if deviceID != "" {
		where = append(where, "device_id = ?")
		args = append(args, deviceID)
	}
	if eventType != "" {
		where = append(where, "event_type = ?")
		args = append(args, eventType)
	}
	query := `SELECT id, device_id, timestamp_ms, event_type, details FROM tamper_events`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY timestamp_ms DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query tamper events: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close tamper event rows: %w", closeErr)
		}
	}()
	return scanTamperEvents(rows)
}

func insertHotspotSessions(ctx context.Context, tx *sql.Tx, deviceID string, sessions []model.HotspotSession) (retErr error) {
	if len(sessions) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(
		ctx,
		`INSERT OR IGNORE INTO hotspot_sessions(id, device_id, start_ms, end_ms, source)
		 VALUES (?, ?, ?, ?, ?)`,
	)
	if err != nil {
		return fmt.Errorf("prepare hotspot session insert: %w", err)
	}
	defer func() {
		if closeErr := stmt.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close hotspot session stmt: %w", closeErr)
		}
	}()

	for _, h := range sessions {
		if _, err := stmt.ExecContext(ctx, h.ID, deviceID, h.StartMs, h.EndMs, h.Source); err != nil {
			return fmt.Errorf("insert hotspot session: %w", err)
		}
	}
	return nil
}

// QueryHotspotSessions loads all hotspot sessions for deviceID overlapping [startMs, endMs).
func (s *SQLiteStore) QueryHotspotSessions(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) ([]model.HotspotSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queryHotspotSessionsLocked(ctx, deviceID, startMs, endMs)
}

func (s *SQLiteStore) queryHotspotSessionsLocked(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) (hotspots []model.HotspotSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, start_ms, end_ms, source
		 FROM hotspot_sessions
		 WHERE device_id = ? AND end_ms > ? AND start_ms < ?
		 ORDER BY start_ms ASC`,
		deviceID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query hotspot sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close hotspot session rows: %w", closeErr)
		}
	}()
	return scanHotspots(rows)
}

// QueryProfileHotspotSessions loads hotspot sessions across all devices in profileID overlapping [startMs, endMs).
func (s *SQLiteStore) QueryProfileHotspotSessions(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) ([]model.HotspotSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queryProfileHotspotSessionsLocked(ctx, profileID, startMs, endMs)
}

func (s *SQLiteStore) queryProfileHotspotSessionsLocked(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) (hotspots []model.HotspotSession, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT h.id, h.device_id, h.start_ms, h.end_ms, h.source
		 FROM hotspot_sessions h
		 INNER JOIN devices d ON d.device_id = h.device_id
		 WHERE d.profile_id = ? AND h.end_ms > ? AND h.start_ms < ?
		 ORDER BY h.start_ms ASC`,
		profileID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query profile hotspot sessions: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close profile hotspot session rows: %w", closeErr)
		}
	}()
	return scanHotspotsWithDevice(rows)
}

func scanHotspotsWithDevice(rows *sql.Rows) ([]model.HotspotSession, error) {
	var out []model.HotspotSession
	for rows.Next() {
		var h model.HotspotSession
		if err := rows.Scan(&h.ID, &h.DeviceID, &h.StartMs, &h.EndMs, &h.Source); err != nil {
			return nil, fmt.Errorf("scan hotspot session: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate hotspot sessions: %w", err)
	}
	return out, nil
}

func scanHotspots(rows *sql.Rows) ([]model.HotspotSession, error) {
	var out []model.HotspotSession
	for rows.Next() {
		var h model.HotspotSession
		if err := rows.Scan(&h.ID, &h.StartMs, &h.EndMs, &h.Source); err != nil {
			return nil, fmt.Errorf("scan hotspot session: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate hotspot sessions: %w", err)
	}
	return out, nil
}

// QueryTamperEvents loads tamper and audit events for deviceID within [startMs, endMs).
func (s *SQLiteStore) QueryTamperEvents(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) ([]model.TamperEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queryTamperEventsLocked(ctx, deviceID, startMs, endMs)
}

func (s *SQLiteStore) queryTamperEventsLocked(
	ctx context.Context,
	deviceID string,
	startMs, endMs int64,
) (events []model.TamperEvent, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, device_id, timestamp_ms, event_type, details
		 FROM tamper_events
		 WHERE device_id = ? AND timestamp_ms >= ? AND timestamp_ms < ?
		 ORDER BY timestamp_ms ASC, id ASC`,
		deviceID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query tamper events: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close tamper event rows: %w", closeErr)
		}
	}()
	return scanTamperEvents(rows)
}

// QueryProfileTamperEvents loads tamper and audit events for all devices in profileID within [startMs, endMs).
func (s *SQLiteStore) QueryProfileTamperEvents(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) ([]model.TamperEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queryProfileTamperEventsLocked(ctx, profileID, startMs, endMs)
}

func (s *SQLiteStore) queryProfileTamperEventsLocked(
	ctx context.Context,
	profileID string,
	startMs, endMs int64,
) (events []model.TamperEvent, retErr error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT t.id, t.device_id, t.timestamp_ms, t.event_type, t.details
		 FROM tamper_events t
		 INNER JOIN devices d ON d.device_id = t.device_id
		 WHERE d.profile_id = ? AND t.timestamp_ms >= ? AND t.timestamp_ms < ?
		 ORDER BY t.timestamp_ms ASC, t.id ASC`,
		profileID, startMs, endMs,
	)
	if err != nil {
		return nil, fmt.Errorf("query profile tamper events: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close profile tamper event rows: %w", closeErr)
		}
	}()
	return scanTamperEvents(rows)
}

func scanTamperEvents(rows *sql.Rows) ([]model.TamperEvent, error) {
	events := []model.TamperEvent{}
	for rows.Next() {
		var ev model.TamperEvent
		if err := rows.Scan(&ev.ID, &ev.DeviceID, &ev.TimestampMs, &ev.EventType, &ev.Details); err != nil {
			return nil, fmt.Errorf("scan tamper event: %w", err)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tamper events: %w", err)
	}
	return events, nil
}

// RenameDevice updates the display label for an existing device.
func (s *SQLiteStore) RenameDevice(ctx context.Context, deviceID, deviceLabel string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.db.ExecContext(
		ctx,
		`UPDATE devices SET device_label = ? WHERE device_id = ?`,
		deviceLabel, deviceID,
	)
	if err != nil {
		return fmt.Errorf("rename device: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read renamed device rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteDevice deletes a device, its pairing key, and all stored telemetry atomically.
func (s *SQLiteStore) DeleteDevice(ctx context.Context, deviceID string) (retErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete device tx: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) && retErr == nil {
			retErr = fmt.Errorf("rollback delete device tx: %w", rbErr)
		}
	}()

	res, err := tx.ExecContext(ctx, `DELETE FROM devices WHERE device_id = ?`, deviceID)
	if err != nil {
		return fmt.Errorf("delete device: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read deleted device rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}

	tables := []string{
		"app_sessions",
		"pip_sessions",
		"media_sessions",
		"hotspot_sessions",
		"heartbeats",
		"server_checkins",
		"batches",
		"device_keys",
		"pairing_tokens",
		"tamper_events",
	}
	for _, table := range tables {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE device_id = ?`, deviceID); err != nil {
			return fmt.Errorf("delete device rows from %s: %w", table, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete device tx: %w", err)
	}
	return nil
}

// GetOrCreateServerKey loads an existing persistent server signing key or creates and stores one.
func (s *SQLiteStore) GetOrCreateServerKey(
	ctx context.Context,
	keyID string,
	nowMs int64,
	generate func() ([]byte, []byte, error),
) ([]byte, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var privDER, pubDER []byte
	err := s.db.QueryRowContext(
		ctx,
		`SELECT private_key_pkcs8, public_key_spki FROM server_keys WHERE key_id = ?`,
		keyID,
	).Scan(&privDER, &pubDER)
	if err == nil {
		return privDER, pubDER, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, fmt.Errorf("query server key: %w", err)
	}

	privDER, pubDER, err = generate()
	if err != nil {
		return nil, nil, fmt.Errorf("generate server key: %w", err)
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO server_keys(key_id, private_key_pkcs8, public_key_spki, created_at_ms)
		 VALUES (?, ?, ?, ?)`,
		keyID, privDER, pubDER, nowMs,
	); err != nil {
		return nil, nil, fmt.Errorf("insert server key: %w", err)
	}
	return privDER, pubDER, nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
