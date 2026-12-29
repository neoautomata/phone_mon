// Package store persists buffered desktop telemetry in an integrity-sealed SQLite WAL database.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	_ "modernc.org/sqlite"

	"phone_mon/desktop/internal/clock"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/wire"
)

const (
	localRetentionMs     int64 = 7 * 24 * 60 * 60 * 1000
	maxHeldAgeMs         int64 = 7 * 24 * 60 * 60 * 1000
	maxHeldRows          int   = 5000
	maxPendingAgeMs      int64 = 30 * 24 * 60 * 60 * 1000
	defaultMaxBatchRows  int   = 500
	defaultMaxBatchBytes int   = 1_500_000
)

var maxPendingRows = 20_000

// LocalActivitySummary holds the privacy-scoped 7-day activity view for one monitored user.
// It excludes media titles, artists, tamper events, and check-in markers.
type LocalActivitySummary struct {
	DeviceID          string           `json:"device_id"`
	WindowStartMs     int64            `json:"window_start_ms"`
	WindowEndMs       int64            `json:"window_end_ms"`
	TotalScreenOnMs   int64            `json:"total_screen_on_ms"`
	TotalForegroundMs int64            `json:"total_foreground_ms"`
	AppTotals         []LocalAppTotal  `json:"app_totals"`
	Buckets15m        []LocalBucket15m `json:"buckets_15m"`
}

// LocalAppTotal holds one application's total foreground duration in the 7-day window.
type LocalAppTotal struct {
	PackageName string `json:"package_name"`
	AppLabel    string `json:"app_label"`
	DurationMs  int64  `json:"duration_ms"`
}

// LocalBucket15m holds one 15-minute bucket of screen-on and foreground durations.
type LocalBucket15m struct {
	StartMs      int64 `json:"start_ms"`
	EndMs        int64 `json:"end_ms"`
	ScreenOnMs   int64 `json:"screen_on_ms"`
	ForegroundMs int64 `json:"foreground_ms"`
}

// PendingBatch holds all unsynced rows ready to upload for one device_id.
type PendingBatch struct {
	AppSessions     []wire.AppSession
	PipSessions     []wire.PipSession
	MediaSessions   []wire.MediaSession
	HotspotSessions []wire.HotspotSession
	Heartbeats      []wire.Heartbeat
	Alerts          []string
	RowIDs          map[string][]int64
	AllRowIDs       []int64
	SealViolated    bool
	HasMore         bool
}

// HasTelemetry reports whether the batch contains at least one session or heartbeat row.
func (p PendingBatch) HasTelemetry() bool {
	return len(p.AppSessions) > 0 ||
		len(p.PipSessions) > 0 ||
		len(p.MediaSessions) > 0 ||
		len(p.HotspotSessions) > 0 ||
		len(p.Heartbeats) > 0
}

// Store manages the local SQLite database with monotonic sequence numbers and ECDSA sealing.
type Store struct {
	mu sync.Mutex
	db *sql.DB
}

// Open opens or creates a SQLite WAL database at dsn (":memory:" or a regular file path).
// File-backed databases reject symlinks and enforce mode 0600 on the database and WAL sidecars.
func Open(dsn string) (*Store, error) {
	filePath := regularFilePath(dsn)
	openDSN := dsn
	if filePath != "" {
		for _, p := range []string{filePath, filePath + "-wal", filePath + "-shm"} {
			if err := ensureNotSymlink(p); err != nil {
				return nil, err
			}
		}
		if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
			return nil, fmt.Errorf("create store directory: %w", err)
		}
		openDSN = withSQLitePragmas(dsn)
	}

	db, err := sql.Open("sqlite", openDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	if err := initSchema(db); err != nil {
		// Ignore close failure because the schema initialization error takes precedence.
		_ = db.Close()
		return nil, err
	}
	if filePath != "" {
		for _, p := range []string{filePath, filePath + "-wal", filePath + "-shm"} {
			if err := ensureNotSymlink(p); err != nil {
				// Ignore close failure because the symlink rejection error takes precedence.
				_ = db.Close()
				return nil, err
			}
			if _, statErr := os.Stat(p); statErr == nil {
				if err := os.Chmod(p, 0o600); err != nil {
					// Ignore close failure because the chmod error takes precedence.
					_ = db.Close()
					return nil, fmt.Errorf("set permissions on %s: %w", p, err)
				}
			}
		}
	}
	return &Store{db: db}, nil
}

// Close closes the underlying SQLite database.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func initSchema(db *sql.DB) error {
	stmts := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA foreign_keys=ON;`,
		`PRAGMA busy_timeout=5000;`,
		`CREATE TABLE IF NOT EXISTS device_state (
			device_id TEXT PRIMARY KEY,
			last_seq INTEGER NOT NULL DEFAULT 0,
			last_reported_point_ms INTEGER NOT NULL DEFAULT 0,
			clock_wall_ms INTEGER NOT NULL DEFAULT 0,
			clock_boot_ms INTEGER NOT NULL DEFAULT 0,
			clock_boot_id TEXT NOT NULL DEFAULT '',
			seal_seq INTEGER NOT NULL DEFAULT 0,
			seal_digest TEXT NOT NULL DEFAULT '',
			seal_sig_b64 TEXT NOT NULL DEFAULT '',
			report_interval_minutes INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS pending_rows (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			device_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			row_key TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			end_ms INTEGER NOT NULL,
			held INTEGER NOT NULL DEFAULT 0,
			held_at_ms INTEGER NOT NULL DEFAULT 0,
			UNIQUE(device_id, kind, row_key)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_pending_rows_device ON pending_rows(device_id, id);`,
		`CREATE TABLE IF NOT EXISTS local_activity (
			device_id TEXT NOT NULL,
			session_id TEXT NOT NULL,
			package_name TEXT NOT NULL,
			app_label TEXT NOT NULL,
			start_ms INTEGER NOT NULL,
			end_ms INTEGER NOT NULL,
			category TEXT NOT NULL,
			PRIMARY KEY (device_id, session_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_local_activity_device_time ON local_activity(device_id, start_ms, end_ms);`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("init desktop store schema: %w", err)
		}
	}
	if err := ensureDeviceStateColumns(db); err != nil {
		return err
	}
	if err := ensurePendingRowsColumns(db); err != nil {
		return err
	}
	return nil
}

func ensurePendingRowsColumns(db *sql.DB) (retErr error) {
	rows, err := db.Query(`PRAGMA table_info(pending_rows)`)
	if err != nil {
		return fmt.Errorf("inspect pending_rows columns: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close pending_rows table_info rows: %w", closeErr)
		}
	}()

	hasHeld := false
	hasHeldAt := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan pending_rows table_info: %w", err)
		}
		if name == "held" {
			hasHeld = true
		}
		if name == "held_at_ms" {
			hasHeldAt = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate pending_rows table_info: %w", err)
	}
	if !hasHeld {
		if _, err := db.Exec(`ALTER TABLE pending_rows ADD COLUMN held INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add pending_rows.held column: %w", err)
		}
	}
	if !hasHeldAt {
		if _, err := db.Exec(`ALTER TABLE pending_rows ADD COLUMN held_at_ms INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add pending_rows.held_at_ms column: %w", err)
		}
	}
	return nil
}

func ensureDeviceStateColumns(db *sql.DB) (retErr error) {
	rows, err := db.Query(`PRAGMA table_info(device_state)`)
	if err != nil {
		return fmt.Errorf("inspect device_state columns: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close device_state table_info rows: %w", closeErr)
		}
	}()

	hasInterval := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan device_state table_info: %w", err)
		}
		if name == "report_interval_minutes" {
			hasInterval = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate device_state table_info: %w", err)
	}
	if !hasInterval {
		if _, err := db.Exec(`ALTER TABLE device_state ADD COLUMN report_interval_minutes INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add device_state.report_interval_minutes column: %w", err)
		}
	}
	return nil
}

// NextSeq atomically increments and returns the next request sequence number for deviceID.
func (s *Store) NextSeq(ctx context.Context, deviceID string) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin seq tx: %w", err)
	}
	defer func() {
		// Rollback after Commit returns sql.ErrTxDone and is safe to ignore.
		_ = tx.Rollback()
	}()

	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO device_state(device_id) VALUES (?)`, deviceID); err != nil {
		return 0, fmt.Errorf("init device_state: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE device_state SET last_seq = last_seq + 1 WHERE device_id = ?`, deviceID); err != nil {
		return 0, fmt.Errorf("increment seq: %w", err)
	}
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT last_seq FROM device_state WHERE device_id = ?`, deviceID).Scan(&seq); err != nil {
		return 0, fmt.Errorf("read seq: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit seq: %w", err)
	}
	return uint64(seq), nil
}

// EnsureInitialSeal writes the initial empty integrity seal for deviceID when no seal exists yet.
// It leaves tampered states untouched so verifySealTx still detects missing seals when rows or sequences exist.
func (s *Store) EnsureInitialSeal(ctx context.Context, deviceID string, signer crypto.Signer) error {
	if signer == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin initial seal tx: %w", err)
	}
	defer func() {
		// Rollback after Commit returns sql.ErrTxDone and is safe to ignore.
		_ = tx.Rollback()
	}()

	var pendingCount int64
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM pending_rows WHERE device_id = ?`,
		deviceID,
	).Scan(&pendingCount); err != nil {
		return fmt.Errorf("count pending rows for initial seal: %w", err)
	}

	var lastSeq, sealSeq int64
	err = tx.QueryRowContext(
		ctx,
		`SELECT last_seq, seal_seq FROM device_state WHERE device_id = ?`,
		deviceID,
	).Scan(&lastSeq, &sealSeq)
	if errors.Is(err, sql.ErrNoRows) {
		if pendingCount != 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO device_state(device_id) VALUES (?)`, deviceID); err != nil {
			return fmt.Errorf("init device_state for seal: %w", err)
		}
		if err := resealTx(ctx, tx, deviceID, signer); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err != nil {
		return fmt.Errorf("read seal state: %w", err)
	}
	if sealSeq == 0 && lastSeq == 0 && pendingCount == 0 {
		if err := resealTx(ctx, tx, deviceID, signer); err != nil {
			return err
		}
		return tx.Commit()
	}
	return nil
}

// Reseal updates the integrity seal over the current pending rows for deviceID.
func (s *Store) Reseal(ctx context.Context, deviceID string, signer crypto.Signer) error {
	if signer == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin reseal tx: %w", err)
	}
	defer func() {
		// Rollback after Commit returns sql.ErrTxDone and is safe to ignore.
		_ = tx.Rollback()
	}()

	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO device_state(device_id) VALUES (?)`, deviceID); err != nil {
		return fmt.Errorf("init device_state for reseal: %w", err)
	}
	if err := resealTx(ctx, tx, deviceID, signer); err != nil {
		return err
	}
	return tx.Commit()
}

// LoadClockBaseline returns the persisted clock baseline for deviceID.
func (s *Store) LoadClockBaseline(ctx context.Context, deviceID string) (clock.Baseline, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var b clock.Baseline
	err := s.db.QueryRowContext(
		ctx,
		`SELECT clock_wall_ms, clock_boot_ms, clock_boot_id FROM device_state WHERE device_id = ?`,
		deviceID,
	).Scan(&b.WallMs, &b.BootMs, &b.BootID)
	if errors.Is(err, sql.ErrNoRows) {
		return clock.Baseline{}, nil
	}
	if err != nil {
		return clock.Baseline{}, fmt.Errorf("load clock baseline: %w", err)
	}
	return b, nil
}

// SaveClockBaseline persists the updated clock baseline for deviceID.
func (s *Store) SaveClockBaseline(ctx context.Context, deviceID string, b clock.Baseline) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.ExecContext(
		ctx,
		`INSERT INTO device_state(device_id, clock_wall_ms, clock_boot_ms, clock_boot_id)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(device_id) DO UPDATE SET
			clock_wall_ms = excluded.clock_wall_ms,
			clock_boot_ms = excluded.clock_boot_ms,
			clock_boot_id = excluded.clock_boot_id`,
		deviceID, b.WallMs, b.BootMs, b.BootID,
	)
	if err != nil {
		return fmt.Errorf("save clock baseline: %w", err)
	}
	return nil
}

// LoadReportInterval returns the server-pushed report interval in minutes for deviceID, or 0 if unset.
func (s *Store) LoadReportInterval(ctx context.Context, deviceID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var interval int
	err := s.db.QueryRowContext(
		ctx,
		`SELECT report_interval_minutes FROM device_state WHERE device_id = ?`,
		deviceID,
	).Scan(&interval)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("load report interval: %w", err)
	}
	return interval, nil
}

// SaveReportInterval persists a server-configured report interval in minutes for deviceID.
func (s *Store) SaveReportInterval(ctx context.Context, deviceID string, minutes int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.ExecContext(
		ctx,
		`INSERT INTO device_state(device_id, report_interval_minutes)
		 VALUES (?, ?)
		 ON CONFLICT(device_id) DO UPDATE SET
			report_interval_minutes = excluded.report_interval_minutes`,
		deviceID, minutes,
	)
	if err != nil {
		return fmt.Errorf("save report interval: %w", err)
	}
	return nil
}

// AppendTelemetry writes flushed sessions, an optional heartbeat, and integrity alerts into
// pending_rows and local_activity, then reseals pending_rows with signer.
func (s *Store) AppendTelemetry(
	ctx context.Context,
	deviceID string,
	snap tracker.Snapshot,
	hb *wire.Heartbeat,
	alerts []string,
	signer crypto.Signer,
	nowMs int64,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin append tx: %w", err)
	}
	defer func() {
		// Rollback after Commit returns sql.ErrTxDone and is safe to ignore.
		_ = tx.Rollback()
	}()

	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO device_state(device_id) VALUES (?)`, deviceID); err != nil {
		return fmt.Errorf("init device_state: %w", err)
	}

	// Check the existing seal before mutating so the store records offline DB tampering.
	if signer != nil {
		ok, verifyErr := verifySealTx(ctx, tx, deviceID, signer.PublicKeySPKI())
		if verifyErr != nil {
			return verifyErr
		}
		if !ok {
			alerts = append(alerts, "db_integrity_seal_mismatch")
		}
	}

	for _, a := range snap.AppSessions {
		if err := insertPendingJSON(ctx, tx, deviceID, "app", a.ID, a, a.EndMs); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO local_activity(device_id, session_id, package_name, app_label, start_ms, end_ms, category)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			deviceID, a.ID, a.PackageName, a.AppLabel, a.StartMs, a.EndMs, a.Category,
		); err != nil {
			return fmt.Errorf("insert local activity: %w", err)
		}
	}
	for _, p := range snap.PipSessions {
		if err := insertPendingJSON(ctx, tx, deviceID, "pip", p.ID, p, p.EndMs); err != nil {
			return err
		}
	}
	for _, m := range snap.MediaSessions {
		if err := insertPendingJSON(ctx, tx, deviceID, "media", m.ID, m, m.EndMs); err != nil {
			return err
		}
	}
	for _, h := range snap.HotspotSessions {
		if err := insertPendingJSON(ctx, tx, deviceID, "hotspot", h.ID, h, h.EndMs); err != nil {
			return err
		}
	}
	if hb != nil {
		key := strconv.FormatInt(hb.TimestampMs, 10)
		if err := insertPendingJSON(ctx, tx, deviceID, "heartbeat", key, hb, hb.TimestampMs); err != nil {
			return err
		}
	}
	for i, alert := range alerts {
		trimmed := strings.TrimSpace(alert)
		if trimmed == "" {
			continue
		}
		key := fmt.Sprintf("%d-%d-%s", nowMs, i, crypto.SHA256Hex([]byte(trimmed))[:12])
		if err := insertPendingJSON(ctx, tx, deviceID, "alert", key, trimmed, nowMs); err != nil {
			return err
		}
	}

	// Prune local activity older than 7 days.
	if nowMs > localRetentionMs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM local_activity WHERE device_id = ? AND end_ms < ?`, deviceID, nowMs-localRetentionMs); err != nil {
			return fmt.Errorf("prune local activity: %w", err)
		}
	}

	// Bound unheld non-alert pending rows by age and count so offline queues cannot grow without limit.
	if nowMs > maxPendingAgeMs {
		if _, err := tx.ExecContext(
			ctx,
			`DELETE FROM pending_rows WHERE device_id = ? AND held = 0 AND kind != 'alert' AND end_ms < ?`,
			deviceID, nowMs-maxPendingAgeMs,
		); err != nil {
			return fmt.Errorf("prune expired pending rows: %w", err)
		}
	}
	var pendingCount int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM pending_rows WHERE device_id = ? AND held = 0 AND kind != 'alert'`,
		deviceID,
	).Scan(&pendingCount); err != nil {
		return fmt.Errorf("count pending rows: %w", err)
	}
	if pendingCount > maxPendingRows {
		excess := pendingCount - maxPendingRows
		if _, err := tx.ExecContext(
			ctx,
			`DELETE FROM pending_rows WHERE id IN (
				SELECT id FROM pending_rows
				WHERE device_id = ? AND held = 0 AND kind != 'alert'
				ORDER BY id ASC
				LIMIT ?
			)`,
			deviceID, excess,
		); err != nil {
			return fmt.Errorf("prune excess pending rows: %w", err)
		}
	}

	if signer != nil {
		if err := resealTx(ctx, tx, deviceID, signer); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LoadPending reads all unsynced rows for deviceID and checks the integrity seal.
func (s *Store) LoadPending(ctx context.Context, deviceID string, signer crypto.Signer) (PendingBatch, int64, error) {
	return s.loadPendingFiltered(ctx, deviceID, nil, 0, 0, signer)
}

// LoadPendingByHeld reads one bounded chunk of held (held=true) or fresh (held=false) rows for deviceID.
func (s *Store) LoadPendingByHeld(ctx context.Context, deviceID string, held bool, signer crypto.Signer) (PendingBatch, int64, error) {
	return s.loadPendingFiltered(ctx, deviceID, &held, defaultMaxBatchRows, defaultMaxBatchBytes, signer)
}

func (s *Store) loadPendingFiltered(
	ctx context.Context,
	deviceID string,
	heldFilter *bool,
	maxRows int,
	maxBytes int,
	signer crypto.Signer,
) (PendingBatch, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PendingBatch{}, 0, fmt.Errorf("begin load pending tx: %w", err)
	}
	defer func() {
		// Rollback on a read-only transaction releases the snapshot safely.
		_ = tx.Rollback()
	}()

	out := PendingBatch{
		RowIDs: make(map[string][]int64),
	}
	if signer != nil {
		ok, err := verifySealTx(ctx, tx, deviceID, signer.PublicKeySPKI())
		if err != nil {
			return PendingBatch{}, 0, err
		}
		if !ok {
			out.SealViolated = true
			out.Alerts = append(out.Alerts, "db_integrity_seal_mismatch")
		}
	}

	var query string
	var args []any
	if heldFilter == nil {
		query = `SELECT id, kind, payload_json FROM pending_rows WHERE device_id = ? ORDER BY id ASC`
		args = []any{deviceID}
	} else {
		heldInt := 0
		if *heldFilter {
			heldInt = 1
		}
		query = `SELECT id, kind, payload_json FROM pending_rows WHERE device_id = ? AND held = ? ORDER BY id ASC`
		args = []any{deviceID, heldInt}
	}
	if maxRows > 0 {
		query += ` LIMIT ?`
		args = append(args, maxRows+1)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return PendingBatch{}, 0, fmt.Errorf("query pending rows: %w", err)
	}
	defer func() {
		// Row iteration errors are checked via rows.Err before returning.
		_ = rows.Close()
	}()

	var maxRowID int64
	var estBytes int
	for rows.Next() {
		var rowID int64
		var kind, payload string
		if err := rows.Scan(&rowID, &kind, &payload); err != nil {
			return PendingBatch{}, 0, fmt.Errorf("scan pending row: %w", err)
		}
		if maxRows > 0 && len(out.AllRowIDs) >= maxRows {
			out.HasMore = true
			break
		}
		rowBytes := len(payload) + 64
		if maxBytes > 0 && len(out.AllRowIDs) > 0 && estBytes+rowBytes > maxBytes {
			out.HasMore = true
			break
		}
		estBytes += rowBytes
		if rowID > maxRowID {
			maxRowID = rowID
		}
		out.AllRowIDs = append(out.AllRowIDs, rowID)
		out.RowIDs[kind] = append(out.RowIDs[kind], rowID)
		switch kind {
		case "app":
			var v wire.AppSession
			if err := json.Unmarshal([]byte(payload), &v); err != nil {
				out.Alerts = append(out.Alerts, "pending_row_corrupt:"+kind)
			} else {
				out.AppSessions = append(out.AppSessions, v)
			}
		case "pip":
			var v wire.PipSession
			if err := json.Unmarshal([]byte(payload), &v); err != nil {
				out.Alerts = append(out.Alerts, "pending_row_corrupt:"+kind)
			} else {
				out.PipSessions = append(out.PipSessions, v)
			}
		case "media":
			var v wire.MediaSession
			if err := json.Unmarshal([]byte(payload), &v); err != nil {
				out.Alerts = append(out.Alerts, "pending_row_corrupt:"+kind)
			} else {
				out.MediaSessions = append(out.MediaSessions, v)
			}
		case "hotspot":
			var v wire.HotspotSession
			if err := json.Unmarshal([]byte(payload), &v); err != nil {
				out.Alerts = append(out.Alerts, "pending_row_corrupt:"+kind)
			} else {
				out.HotspotSessions = append(out.HotspotSessions, v)
			}
		case "heartbeat":
			var v wire.Heartbeat
			if err := json.Unmarshal([]byte(payload), &v); err != nil {
				out.Alerts = append(out.Alerts, "pending_row_corrupt:"+kind)
			} else {
				out.Heartbeats = append(out.Heartbeats, v)
			}
		case "alert":
			var v string
			if err := json.Unmarshal([]byte(payload), &v); err != nil {
				out.Alerts = append(out.Alerts, "pending_row_corrupt:"+kind)
			} else {
				out.Alerts = append(out.Alerts, v)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return PendingBatch{}, 0, fmt.Errorf("iterate pending rows: %w", err)
	}
	return out, maxRowID, nil
}

// AckPendingUpTo deletes synced or quarantined rows up to maxRowID and reseals remaining rows.
func (s *Store) AckPendingUpTo(ctx context.Context, deviceID string, maxRowID int64, signer crypto.Signer) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ack tx: %w", err)
	}
	defer func() {
		// Rollback after Commit returns sql.ErrTxDone and is safe to ignore.
		_ = tx.Rollback()
	}()

	if _, err := tx.ExecContext(ctx, `DELETE FROM pending_rows WHERE device_id = ? AND id <= ?`, deviceID, maxRowID); err != nil {
		return fmt.Errorf("delete synced rows: %w", err)
	}
	if signer != nil {
		if err := resealTx(ctx, tx, deviceID, signer); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AckRowIDs deletes specific synced or rescued pending_rows IDs and reseals remaining rows.
func (s *Store) AckRowIDs(ctx context.Context, deviceID string, rowIDs []int64, signer crypto.Signer) error {
	if len(rowIDs) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ack row ids tx: %w", err)
	}
	defer func() {
		// Rollback after Commit returns sql.ErrTxDone and is safe to ignore.
		_ = tx.Rollback()
	}()

	if err := deleteRowIDsTx(ctx, tx, deviceID, rowIDs); err != nil {
		return err
	}
	if signer != nil {
		if err := resealTx(ctx, tx, deviceID, signer); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MarkRowsHeld marks non-alert pending rows as held for later retry, enforces bounded
// retention on held rows, and reseals the database. Alerts stay pending so they are never hidden.
func (s *Store) MarkRowsHeld(ctx context.Context, deviceID string, rowIDs []int64, nowMs int64, signer crypto.Signer) (int, error) {
	if len(rowIDs) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin mark held tx: %w", err)
	}
	defer func() {
		// Rollback after Commit returns sql.ErrTxDone and is safe to ignore.
		_ = tx.Rollback()
	}()

	const chunkSize = 200
	for start := 0; start < len(rowIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(rowIDs) {
			end = len(rowIDs)
		}
		chunk := rowIDs[start:end]
		args := make([]any, 0, len(chunk)+2)
		args = append(args, nowMs, deviceID)
		placeholders := make([]string, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args = append(args, id)
		}
		q := `UPDATE pending_rows
			SET held = 1, held_at_ms = CASE WHEN held_at_ms = 0 THEN ? ELSE held_at_ms END
			WHERE device_id = ? AND kind != 'alert' AND id IN (` + strings.Join(placeholders, ",") + `)`
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return 0, fmt.Errorf("mark rows held: %w", err)
		}
	}

	pruned := 0
	if nowMs > maxHeldAgeMs {
		res, err := tx.ExecContext(
			ctx,
			`DELETE FROM pending_rows WHERE device_id = ? AND held = 1 AND kind != 'alert' AND held_at_ms > 0 AND held_at_ms < ?`,
			deviceID, nowMs-maxHeldAgeMs,
		)
		if err != nil {
			return 0, fmt.Errorf("prune expired held rows: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil {
			pruned += int(n)
		}
	}
	var heldCount int
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM pending_rows WHERE device_id = ? AND held = 1 AND kind != 'alert'`,
		deviceID,
	).Scan(&heldCount); err != nil {
		return 0, fmt.Errorf("count held rows: %w", err)
	}
	if heldCount > maxHeldRows {
		excess := heldCount - maxHeldRows
		res, err := tx.ExecContext(
			ctx,
			`DELETE FROM pending_rows WHERE id IN (
				SELECT id FROM pending_rows
				WHERE device_id = ? AND held = 1 AND kind != 'alert'
				ORDER BY id ASC
				LIMIT ?
			)`,
			deviceID, excess,
		)
		if err != nil {
			return 0, fmt.Errorf("prune excess held rows: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil {
			pruned += int(n)
		}
	}

	if signer != nil {
		if err := resealTx(ctx, tx, deviceID, signer); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return pruned, nil
}

// DropHeldTelemetry deletes held telemetry rows (preserving alert rows) and reseals.
func (s *Store) DropHeldTelemetry(ctx context.Context, deviceID string, rowIDs []int64, signer crypto.Signer) (int, error) {
	if len(rowIDs) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin drop held tx: %w", err)
	}
	defer func() {
		// Rollback after Commit returns sql.ErrTxDone and is safe to ignore.
		_ = tx.Rollback()
	}()

	dropped := 0
	const chunkSize = 200
	for start := 0; start < len(rowIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(rowIDs) {
			end = len(rowIDs)
		}
		chunk := rowIDs[start:end]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, deviceID)
		placeholders := make([]string, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args = append(args, id)
		}
		q := `DELETE FROM pending_rows WHERE device_id = ? AND held = 1 AND kind != 'alert' AND id IN (` + strings.Join(placeholders, ",") + `)`
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return 0, fmt.Errorf("drop held rows: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil {
			dropped += int(n)
		}
	}

	if signer != nil {
		if err := resealTx(ctx, tx, deviceID, signer); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return dropped, nil
}

// DropOutOfWindowRows deletes non-alert rows in rowIDs whose end_ms falls below minInclusiveMs
// (when > 0) or above maxInclusiveMs (when > 0), then reseals remaining rows.
func (s *Store) DropOutOfWindowRows(
	ctx context.Context,
	deviceID string,
	rowIDs []int64,
	minInclusiveMs int64,
	maxInclusiveMs int64,
	signer crypto.Signer,
) (int, error) {
	if len(rowIDs) == 0 || (minInclusiveMs <= 0 && maxInclusiveMs <= 0) {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin drop out-of-window tx: %w", err)
	}
	defer func() {
		// Rollback after Commit returns sql.ErrTxDone and is safe to ignore.
		_ = tx.Rollback()
	}()

	var conds []string
	var baseArgs []any
	baseArgs = append(baseArgs, deviceID)
	if minInclusiveMs > 0 {
		conds = append(conds, "end_ms < ?")
		baseArgs = append(baseArgs, minInclusiveMs)
	}
	if maxInclusiveMs > 0 {
		conds = append(conds, "end_ms > ?")
		baseArgs = append(baseArgs, maxInclusiveMs)
	}
	windowCond := "(" + strings.Join(conds, " OR ") + ")"

	dropped := 0
	const chunkSize = 200
	for start := 0; start < len(rowIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(rowIDs) {
			end = len(rowIDs)
		}
		chunk := rowIDs[start:end]
		args := make([]any, 0, len(baseArgs)+len(chunk))
		args = append(args, baseArgs...)
		placeholders := make([]string, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args = append(args, id)
		}
		q := `DELETE FROM pending_rows WHERE device_id = ? AND kind != 'alert' AND ` + windowCond + ` AND id IN (` + strings.Join(placeholders, ",") + `)`
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return 0, fmt.Errorf("drop out-of-window rows: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil {
			dropped += int(n)
		}
	}

	if dropped > 0 && signer != nil {
		if err := resealTx(ctx, tx, deviceID, signer); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return dropped, nil
}

func deleteRowIDsTx(ctx context.Context, tx *sql.Tx, deviceID string, rowIDs []int64) error {
	const chunkSize = 200
	for start := 0; start < len(rowIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(rowIDs) {
			end = len(rowIDs)
		}
		chunk := rowIDs[start:end]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, deviceID)
		placeholders := make([]string, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args = append(args, id)
		}
		q := `DELETE FROM pending_rows WHERE device_id = ? AND id IN (` + strings.Join(placeholders, ",") + `)`
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return fmt.Errorf("delete synced rows: %w", err)
		}
	}
	return nil
}

// QueryLocalActivity7d returns the privacy-scoped 7-day 15-minute activity view for deviceID.
func (s *Store) QueryLocalActivity7d(ctx context.Context, deviceID string, nowMs int64) (LocalActivitySummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	const bucketMs int64 = 15 * 60 * 1000
	winEnd := ((nowMs + bucketMs - 1) / bucketMs) * bucketMs
	winStart := winEnd - localRetentionMs

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT package_name, app_label, start_ms, end_ms, category
		 FROM local_activity
		 WHERE device_id = ? AND end_ms > ? AND start_ms < ?
		 ORDER BY start_ms ASC`,
		deviceID, winStart, winEnd,
	)
	if err != nil {
		return LocalActivitySummary{}, fmt.Errorf("query local activity: %w", err)
	}
	defer func() {
		// Row iteration errors are checked via rows.Err before returning.
		_ = rows.Close()
	}()

	bucketCount := int((winEnd - winStart) / bucketMs)
	buckets := make([]LocalBucket15m, bucketCount)
	for i := 0; i < bucketCount; i++ {
		buckets[i] = LocalBucket15m{
			StartMs: winStart + int64(i)*bucketMs,
			EndMs:   winStart + int64(i+1)*bucketMs,
		}
	}

	appDurations := make(map[string]int64)
	appLabels := make(map[string]string)
	var totalScreen, totalFg int64

	for rows.Next() {
		var pkg, lbl, cat string
		var st, en int64
		if err := rows.Scan(&pkg, &lbl, &st, &en, &cat); err != nil {
			return LocalActivitySummary{}, fmt.Errorf("scan local activity: %w", err)
		}
		if st < winStart {
			st = winStart
		}
		if en > winEnd {
			en = winEnd
		}
		if en <= st {
			continue
		}
		dur := en - st
		if cat == "screen_on" {
			totalScreen += dur
		} else {
			totalFg += dur
			appDurations[pkg] += dur
			if lbl != "" {
				appLabels[pkg] = lbl
			}
		}
		firstIdx := int((st - winStart) / bucketMs)
		lastIdx := int((en - 1 - winStart) / bucketMs)
		if firstIdx < 0 {
			firstIdx = 0
		}
		if lastIdx >= len(buckets) {
			lastIdx = len(buckets) - 1
		}
		for i := firstIdx; i <= lastIdx; i++ {
			oStart := st
			if buckets[i].StartMs > oStart {
				oStart = buckets[i].StartMs
			}
			oEnd := en
			if buckets[i].EndMs < oEnd {
				oEnd = buckets[i].EndMs
			}
			if oEnd > oStart {
				if cat == "screen_on" {
					buckets[i].ScreenOnMs += oEnd - oStart
				} else {
					buckets[i].ForegroundMs += oEnd - oStart
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return LocalActivitySummary{}, fmt.Errorf("iterate local activity: %w", err)
	}

	appTotals := make([]LocalAppTotal, 0, len(appDurations))
	for pkg, dur := range appDurations {
		lbl := appLabels[pkg]
		if lbl == "" {
			lbl = pkg
		}
		appTotals = append(appTotals, LocalAppTotal{
			PackageName: pkg,
			AppLabel:    lbl,
			DurationMs:  dur,
		})
	}
	sort.Slice(appTotals, func(i, j int) bool {
		if appTotals[i].DurationMs != appTotals[j].DurationMs {
			return appTotals[i].DurationMs > appTotals[j].DurationMs
		}
		return appTotals[i].PackageName < appTotals[j].PackageName
	})

	return LocalActivitySummary{
		DeviceID:          deviceID,
		WindowStartMs:     winStart,
		WindowEndMs:       winEnd,
		TotalScreenOnMs:   totalScreen,
		TotalForegroundMs: totalFg,
		AppTotals:         appTotals,
		Buckets15m:        buckets,
	}, nil
}

func insertPendingJSON(ctx context.Context, tx *sql.Tx, deviceID, kind, rowKey string, v any, endMs int64) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal pending %s: %w", kind, err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO pending_rows(device_id, kind, row_key, payload_json, end_ms) VALUES (?, ?, ?, ?, ?)`,
		deviceID, kind, rowKey, string(raw), endMs,
	); err != nil {
		return fmt.Errorf("insert pending %s: %w", kind, err)
	}
	return nil
}

func computePendingDigestTx(ctx context.Context, tx *sql.Tx, deviceID string, sealSeq int64) (string, error) {
	rows, err := tx.QueryContext(
		ctx,
		`SELECT kind, row_key, payload_json, held FROM pending_rows WHERE device_id = ? ORDER BY kind ASC, row_key ASC`,
		deviceID,
	)
	if err != nil {
		return "", fmt.Errorf("query rows for seal: %w", err)
	}
	defer func() {
		// Row iteration errors are checked via rows.Err before returning.
		_ = rows.Close()
	}()

	h := sha256.New()
	// hash.Hash.Write never returns an error.
	_, _ = h.Write([]byte("seal-v1\n" + deviceID + "\n" + strconv.FormatInt(sealSeq, 10) + "\n"))
	var buf []byte
	for rows.Next() {
		var kind, key, payload string
		var held int
		if err := rows.Scan(&kind, &key, &payload, &held); err != nil {
			return "", fmt.Errorf("scan row for seal: %w", err)
		}
		buf = buf[:0]
		buf = append(buf, kind...)
		buf = append(buf, 0)
		buf = append(buf, key...)
		buf = append(buf, 0)
		buf = append(buf, payload...)
		if held != 0 {
			buf = append(buf, 0)
			buf = append(buf, "held=1"...)
		}
		buf = append(buf, '\n')
		// hash.Hash.Write never returns an error.
		_, _ = h.Write(buf)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("iterate rows for seal: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifySealTx(ctx context.Context, tx *sql.Tx, deviceID string, pubSPKI []byte) (bool, error) {
	var pendingCount int64
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM pending_rows WHERE device_id = ?`,
		deviceID,
	).Scan(&pendingCount); err != nil {
		return false, fmt.Errorf("count pending rows for seal: %w", err)
	}

	var lastSeq, sealSeq int64
	var storedDigest, sigB64 string
	err := tx.QueryRowContext(
		ctx,
		`SELECT last_seq, seal_seq, seal_digest, seal_sig_b64 FROM device_state WHERE device_id = ?`,
		deviceID,
	).Scan(&lastSeq, &sealSeq, &storedDigest, &sigB64)
	if errors.Is(err, sql.ErrNoRows) {
		return pendingCount == 0, nil
	}
	if err != nil {
		return false, fmt.Errorf("read seal state: %w", err)
	}
	if sealSeq == 0 {
		return lastSeq == 0 && pendingCount == 0, nil
	}
	expectedDigest, err := computePendingDigestTx(ctx, tx, deviceID, sealSeq)
	if err != nil {
		return false, err
	}
	if expectedDigest != storedDigest {
		return false, nil
	}
	sigDER, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		return false, nil
	}
	return crypto.VerifySignature(pubSPKI, []byte(expectedDigest), sigDER), nil
}

func resealTx(ctx context.Context, tx *sql.Tx, deviceID string, signer crypto.Signer) error {
	var sealSeq int64
	if err := tx.QueryRowContext(ctx, `SELECT seal_seq FROM device_state WHERE device_id = ?`, deviceID).Scan(&sealSeq); err != nil {
		return fmt.Errorf("load seal_seq: %w", err)
	}
	nextSeq := sealSeq + 1
	digest, err := computePendingDigestTx(ctx, tx, deviceID, nextSeq)
	if err != nil {
		return err
	}
	sigDER, err := signer.SignPayload([]byte(digest))
	if err != nil {
		return fmt.Errorf("sign db seal: %w", err)
	}
	sigB64 := base64.StdEncoding.EncodeToString(sigDER)
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE device_state SET seal_seq = ?, seal_digest = ?, seal_sig_b64 = ? WHERE device_id = ?`,
		nextSeq, digest, sigB64, deviceID,
	); err != nil {
		return fmt.Errorf("update seal state: %w", err)
	}
	return nil
}

func withSQLitePragmas(dsn string) string {
	const pragmas = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"
	if strings.Contains(dsn, "?") {
		return dsn + "&" + pragmas
	}
	return dsn + "?" + pragmas
}

func regularFilePath(dsn string) string {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" || trimmed == ":memory:" || strings.HasPrefix(trimmed, "file::memory:") {
		return ""
	}
	trimmed = strings.TrimPrefix(trimmed, "file:")
	if idx := strings.IndexByte(trimmed, '?'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	return trimmed
}

func ensureNotSymlink(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lstat %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("path %s must not be a symlink", path)
	}
	return nil
}
