package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"phone_mon/server/internal/model"
)

func openTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	store, err := OpenSQLite(":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite(:memory:) failed: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() failed: %v", err)
		}
	})
	return store
}

func sampleBatch(deviceID, batchID string, baseMs int64) model.ReportBatch {
	return model.ReportBatch{
		BatchID:     batchID,
		DeviceID:    deviceID,
		DeviceLabel: "Label " + deviceID,
		SentAtMs:    baseMs + 5000,
		AppSessions: []model.AppSession{
			{
				ID:          "app-1",
				PackageName: "com.whatsapp",
				AppLabel:    "WhatsApp",
				StartMs:     baseMs,
				EndMs:       baseMs + 60000,
				Category:    "foreground",
			},
		},
		PipSessions: []model.PipSession{
			{
				ID:            "pip-1",
				PipPackage:    "com.netflix.mediaclient",
				PipAppLabel:   "Netflix",
				UnderPackage:  "com.whatsapp",
				UnderAppLabel: "WhatsApp",
				StartMs:       baseMs + 10000,
				EndMs:         baseMs + 40000,
				Source:        "accessibility",
			},
		},
		MediaSessions: []model.MediaSession{
			{
				ID:          "med-1",
				PackageName: "com.spotify.music",
				AppLabel:    "Spotify",
				StartMs:     baseMs + 70000,
				EndMs:       baseMs + 120000,
				ScreenState: "locked",
				AudioOutput: "earphones_bt",
			},
		},
		Heartbeat: &model.Heartbeat{
			TimestampMs:               baseMs + 120000,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      false,
			BatteryOptIgnored:         true,
			AppVersion:                "1.0.0",
			AndroidSDK:                35,
			DeviceModel:               "Pixel 7a",
		},
	}
}

func TestOpenSQLiteFilePermissionsAndPragmas(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "phonemon.db")
	store, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite(%q) failed: %v", dbPath, err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() failed: %v", err)
		}
	}()

	info, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("os.Stat(%q) failed: %v", dbPath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("db file permissions = %04o, want 0600", perm)
	}

	var foreignKeys int
	if err := store.db.QueryRow(`PRAGMA foreign_keys;`).Scan(&foreignKeys); err != nil {
		t.Fatalf("query foreign_keys pragma: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 1", foreignKeys)
	}

	var busyTimeout int
	if err := store.db.QueryRow(`PRAGMA busy_timeout;`).Scan(&busyTimeout); err != nil {
		t.Fatalf("query busy_timeout pragma: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("PRAGMA busy_timeout = %d, want 5000", busyTimeout)
	}
}

func TestSaveBatchAndIdempotentDuplicate(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	batch := sampleBatch("kid-1", "batch-001", base)
	inserted, err := store.SaveBatch(ctx, batch, "kid-1", base+200000)
	if err != nil {
		t.Fatalf("SaveBatch failed: %v", err)
	}
	if !inserted {
		t.Fatalf("expected inserted=true for new batch")
	}

	inserted, err = store.SaveBatch(ctx, batch, "kid-1", base+300000)
	if err != nil {
		t.Fatalf("duplicate SaveBatch failed: %v", err)
	}
	if inserted {
		t.Fatalf("expected inserted=false for duplicate batch")
	}

	apps, pips, media, err := store.QuerySessions(ctx, "kid-1", base, base+200000)
	if err != nil {
		t.Fatalf("QuerySessions failed: %v", err)
	}
	if len(apps) != 1 || len(pips) != 1 || len(media) != 1 {
		t.Fatalf("expected 1 session each, got apps=%d pips=%d media=%d", len(apps), len(pips), len(media))
	}
}

func TestSaveBatchCrossDevicePrimaryKeyIsolation(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	b1 := sampleBatch("kid-1", "shared-batch-id", base)
	b2 := sampleBatch("kid-2", "shared-batch-id", base)
	b2.AppSessions[0].PackageName = "com.youtube"

	inserted, err := store.SaveBatch(ctx, b1, "kid-1", base+1000)
	if err != nil || !inserted {
		t.Fatalf("SaveBatch kid-1: inserted=%v err=%v", inserted, err)
	}

	inserted, err = store.SaveBatch(ctx, b2, "kid-2", base+2000)
	if err != nil || !inserted {
		t.Fatalf("SaveBatch kid-2 with same batch_id and session IDs: inserted=%v err=%v", inserted, err)
	}

	apps1, pips1, media1, err := store.QuerySessions(ctx, "kid-1", base, base+200000)
	if err != nil {
		t.Fatalf("QuerySessions kid-1 failed: %v", err)
	}
	apps2, pips2, media2, err := store.QuerySessions(ctx, "kid-2", base, base+200000)
	if err != nil {
		t.Fatalf("QuerySessions kid-2 failed: %v", err)
	}

	if len(apps1) != 1 || apps1[0].PackageName != "com.whatsapp" || len(pips1) != 1 || len(media1) != 1 {
		t.Fatalf("unexpected kid-1 sessions: apps=%+v pips=%+v media=%+v", apps1, pips1, media1)
	}
	if len(apps2) != 1 || apps2[0].PackageName != "com.youtube" || len(pips2) != 1 || len(media2) != 1 {
		t.Fatalf("unexpected kid-2 sessions: apps=%+v pips=%+v media=%+v", apps2, pips2, media2)
	}
}

func TestSaveBatchDeviceOwnerMismatch(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	// First upload without cert CN leaves client_cert_cn empty.
	b0 := sampleBatch("kid-1", "batch-0", base)
	if inserted, err := store.SaveBatch(ctx, b0, "", base+1000); err != nil || !inserted {
		t.Fatalf("initial SaveBatch without cert: inserted=%v err=%v", inserted, err)
	}

	// Claiming the device with a non-empty cert CN succeeds.
	b1 := sampleBatch("kid-1", "batch-1", base+200000)
	if inserted, err := store.SaveBatch(ctx, b1, "cert-owner-1", base+201000); err != nil || !inserted {
		t.Fatalf("claim SaveBatch with cert-owner-1: inserted=%v err=%v", inserted, err)
	}

	// Uploading with a different cert CN returns ErrDeviceOwnerMismatch without mutating data.
	b2 := sampleBatch("kid-1", "batch-2", base+400000)
	b2.DeviceLabel = "Spoofed Label"
	b2.AppSessions[0].ID = "spoofed-app"
	inserted, err := store.SaveBatch(ctx, b2, "cert-attacker", base+500000)
	if !errors.Is(err, ErrDeviceOwnerMismatch) {
		t.Fatalf("expected ErrDeviceOwnerMismatch, got inserted=%v err=%v", inserted, err)
	}
	if inserted {
		t.Fatalf("expected inserted=false on owner mismatch")
	}

	// Verify device label, last_seen_ms, and sessions were not modified.
	devices, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices failed: %v", err)
	}
	if len(devices) != 1 || devices[0].ClientCertCN != "cert-owner-1" || devices[0].DeviceLabel == "Spoofed Label" {
		t.Fatalf("device was unexpectedly modified: %+v", devices)
	}
	apps, _, _, err := store.QuerySessions(ctx, "kid-1", base+400000, base+600000)
	if err != nil {
		t.Fatalf("QuerySessions failed: %v", err)
	}
	if len(apps) != 0 {
		t.Fatalf("expected 0 spoofed sessions, got %d", len(apps))
	}

	// The rightful owner can still upload using batch-2 because the rejected attempt rolled back.
	if inserted, err := store.SaveBatch(ctx, b2, "cert-owner-1", base+500000); err != nil || !inserted {
		t.Fatalf("owner retry SaveBatch failed: inserted=%v err=%v", inserted, err)
	}
}

func TestListDevicesWithAndWithoutHeartbeats(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	empty, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices on empty db failed: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v", empty)
	}

	// Device A with two heartbeats (ensure only latest is returned).
	bA1 := sampleBatch("dev-a", "b1", base)
	bA1.Heartbeat.TimestampMs = base + 1000
	bA1.Heartbeat.AppVersion = "1.0.0"
	if _, err := store.SaveBatch(ctx, bA1, "cn-a", base+1000); err != nil {
		t.Fatalf("SaveBatch dev-a b1: %v", err)
	}

	bA2 := sampleBatch("dev-a", "b2", base+600000)
	bA2.Heartbeat.TimestampMs = base + 650000
	bA2.Heartbeat.AppVersion = "1.2.0"
	bA2.Heartbeat.AccessibilityEnabled = true
	if _, err := store.SaveBatch(ctx, bA2, "cn-a", base+650000); err != nil {
		t.Fatalf("SaveBatch dev-a b2: %v", err)
	}

	// Device B without any heartbeat, with a newer last_seen_ms.
	bB := sampleBatch("dev-b", "b1", base+700000)
	bB.DeviceLabel = ""
	bB.Heartbeat = nil
	if _, err := store.SaveBatch(ctx, bB, "cn-b", base+700000); err != nil {
		t.Fatalf("SaveBatch dev-b b1: %v", err)
	}

	devices, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices failed: %v", err)
	}
	if len(devices) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(devices))
	}

	// Ordered by display name (case-insensitive) then device_id: "dev-b" precedes "Kid Phone".
	if devices[0].DeviceID != "dev-b" || devices[0].DeviceLabel != "dev-b" || devices[0].LatestHeartbeat != nil {
		t.Fatalf("unexpected devices[0]: %+v", devices[0])
	}
	if devices[1].DeviceID != "dev-a" || devices[1].LatestHeartbeat == nil {
		t.Fatalf("unexpected devices[1]: %+v", devices[1])
	}
	if devices[1].LatestHeartbeat.AppVersion != "1.2.0" || !devices[1].LatestHeartbeat.AccessibilityEnabled {
		t.Fatalf("expected latest heartbeat v1.2.0, got %+v", devices[1].LatestHeartbeat)
	}
}

func TestListDevicesSortedByNameCaseInsensitiveWithIDTieBreaker(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	for i, tc := range []struct {
		id    string
		label string
	}{
		{"dev-z", "zeta"},
		{"dev-b", "Alpha"},
		{"dev-a", "alpha"},
		{"dev-m", ""},
	} {
		b := sampleBatch(tc.id, "b1", base+int64(i*60_000))
		b.DeviceLabel = tc.label
		if _, err := store.SaveBatch(ctx, b, "cn-"+tc.id, base+int64(i*60_000)); err != nil {
			t.Fatalf("SaveBatch(%s): %v", tc.id, err)
		}
	}

	devices, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices failed: %v", err)
	}
	wantIDs := []string{"dev-a", "dev-b", "dev-m", "dev-z"}
	if len(devices) != len(wantIDs) {
		t.Fatalf("len(devices) = %d, want %d", len(devices), len(wantIDs))
	}
	for i, want := range wantIDs {
		if devices[i].DeviceID != want {
			t.Fatalf("devices[%d].DeviceID = %q, want %q (full order: %+v)", i, devices[i].DeviceID, want, devices)
		}
	}
}

func TestQuerySessionsWindowBoundaries(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	batch := model.ReportBatch{
		BatchID:  "b-win",
		DeviceID: "kid-1",
		SentAtMs: base + 100000,
		AppSessions: []model.AppSession{
			{ID: "before", PackageName: "p1", StartMs: base, EndMs: base + 1000, Category: "foreground"},
			{ID: "overlap-start", PackageName: "p2", StartMs: base + 500, EndMs: base + 1500, Category: "foreground"},
			{ID: "inside", PackageName: "p3", StartMs: base + 1200, EndMs: base + 1800, Category: "foreground"},
			{ID: "overlap-end", PackageName: "p4", StartMs: base + 1900, EndMs: base + 2500, Category: "foreground"},
			{ID: "after", PackageName: "p5", StartMs: base + 2000, EndMs: base + 3000, Category: "foreground"},
		},
	}
	if _, err := store.SaveBatch(ctx, batch, "kid-1", base+5000); err != nil {
		t.Fatalf("SaveBatch failed: %v", err)
	}

	apps, pips, media, err := store.QuerySessions(ctx, "kid-1", base+1000, base+2000)
	if err != nil {
		t.Fatalf("QuerySessions failed: %v", err)
	}
	if len(apps) != 3 {
		t.Fatalf("expected 3 overlapping app sessions, got %d: %+v", len(apps), apps)
	}
	if apps[0].ID != "overlap-start" || apps[1].ID != "inside" || apps[2].ID != "overlap-end" {
		t.Fatalf("unexpected session IDs: %+v", apps)
	}
	if len(pips) != 0 || len(media) != 0 {
		t.Fatalf("expected 0 pip/media sessions, got pips=%d media=%d", len(pips), len(media))
	}
}

func TestClose(t *testing.T) {
	store, err := OpenSQLite(":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if _, err := store.ListDevices(context.Background()); err == nil {
		t.Fatalf("expected error querying closed store, got nil")
	}
}

func TestProfilesAndMultiDeviceQueries(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(filepath.Join(t.TempDir(), "profiles.db"))
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	const base int64 = 1700000000000
	phoneBatch := model.ReportBatch{
		BatchID:     "p-b1",
		DeviceID:    "alex-phone",
		DeviceLabel: "Alex Phone",
		SentAtMs:    base + 300000,
		AppSessions: []model.AppSession{
			{ID: "s1", PackageName: "com.whatsapp", AppLabel: "WhatsApp", StartMs: base, EndMs: base + 180000, Category: "foreground"},
		},
		PipSessions: []model.PipSession{
			{ID: "p1", PipPackage: "com.netflix.mediaclient", PipAppLabel: "Netflix", UnderPackage: "com.whatsapp", UnderAppLabel: "WhatsApp", StartMs: base, EndMs: base + 60000, Source: "accessibility"},
		},
	}
	tabletBatch := model.ReportBatch{
		BatchID:     "t-b1",
		DeviceID:    "alex-tablet",
		DeviceLabel: "Alex Tablet",
		SentAtMs:    base + 300000,
		AppSessions: []model.AppSession{
			{ID: "s1", PackageName: "com.google.android.youtube", AppLabel: "YouTube", StartMs: base + 120000, EndMs: base + 300000, Category: "foreground"},
		},
		MediaSessions: []model.MediaSession{
			{ID: "m1", PackageName: "com.spotify.music", AppLabel: "Spotify", StartMs: base + 180000, EndMs: base + 300000, ScreenState: "locked", AudioOutput: "earphones_bt"},
		},
	}
	if _, err := store.SaveBatch(ctx, phoneBatch, "alex-phone-cn", base+300000); err != nil {
		t.Fatalf("SaveBatch phone: %v", err)
	}
	if _, err := store.SaveBatch(ctx, tabletBatch, "alex-tablet-cn", base+300000); err != nil {
		t.Fatalf("SaveBatch tablet: %v", err)
	}

	if err := store.UpsertProfile(ctx, "alex", "Alex", base); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "alex-phone", "alex"); err != nil {
		t.Fatalf("AssignDeviceProfile phone: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "alex-tablet", "alex"); err != nil {
		t.Fatalf("AssignDeviceProfile tablet: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "missing-dev", "alex"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing device, got %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "alex-phone", "missing-profile"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing profile, got %v", err)
	}

	profiles, err := store.ListProfiles(ctx)
	if err != nil {
		t.Fatalf("ListProfiles: %v", err)
	}
	if len(profiles) != 1 || profiles[0].DisplayName != "Alex" || len(profiles[0].Devices) != 2 {
		t.Fatalf("unexpected profiles: %+v", profiles)
	}

	apps, pips, media, err := store.QueryProfileSessions(ctx, "alex", base, base+300000)
	if err != nil {
		t.Fatalf("QueryProfileSessions: %v", err)
	}
	if len(apps) != 2 || len(pips) != 1 || len(media) != 1 {
		t.Fatalf("expected 2 apps, 1 pip, 1 media; got apps=%d pips=%d media=%d", len(apps), len(pips), len(media))
	}

	if _, _, _, err := store.QueryProfileSessions(ctx, "unknown", base, base+300000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unknown profile, got %v", err)
	}

	// Deleting a profile unassigns devices and keeps their telemetry intact.
	if err := store.DeleteProfile(ctx, "alex"); err != nil {
		t.Fatalf("DeleteProfile: %v", err)
	}
	if err := store.DeleteProfile(ctx, "alex"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting missing profile, got %v", err)
	}
	remainingApps, _, _, err := store.QuerySessions(ctx, "alex-phone", base, base+300000)
	if err != nil || len(remainingApps) != 1 {
		t.Fatalf("expected phone telemetry to remain after profile delete, got len=%d err=%v", len(remainingApps), err)
	}
}

func TestOpenSQLiteMigratesLegacyDevicesTable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	_, err = rawDB.Exec(`CREATE TABLE devices (
		device_id TEXT PRIMARY KEY,
		device_label TEXT NOT NULL,
		client_cert_cn TEXT NOT NULL DEFAULT '',
		last_seen_ms INTEGER NOT NULL
	);`)
	if err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	store, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite migration failed: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close migrated store: %v", err)
		}
	}()

	if err := store.UpsertProfile(context.Background(), "sam", "Sam", 1700000000000); err != nil {
		t.Fatalf("UpsertProfile after migration: %v", err)
	}
}

func TestOpenSQLiteMigratesLegacyHeartbeatsTable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-hb.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	_, err = rawDB.Exec(`CREATE TABLE heartbeats (
		device_id TEXT NOT NULL,
		timestamp_ms INTEGER NOT NULL,
		usage_access_granted INTEGER NOT NULL,
		notification_access_granted INTEGER NOT NULL,
		accessibility_enabled INTEGER NOT NULL,
		battery_opt_ignored INTEGER NOT NULL,
		app_version TEXT NOT NULL,
		android_sdk INTEGER NOT NULL,
		device_model TEXT NOT NULL,
		PRIMARY KEY (device_id, timestamp_ms)
	);`)
	if err != nil {
		t.Fatalf("create legacy heartbeats table: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	store, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite migration failed: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close migrated store: %v", err)
		}
	}()

	ctx := context.Background()
	const base int64 = 1700000000000
	batch := sampleBatch("kid-legacy", "b-legacy", base)
	batch.Heartbeat.ReportIntervalMinutes = 30
	batch.Heartbeat.Source = "worker"
	if inserted, err := store.SaveBatch(ctx, batch, "kid-legacy-cn", base+1000); err != nil || !inserted {
		t.Fatalf("SaveBatch after heartbeats migration: inserted=%v err=%v", inserted, err)
	}

	hbs, _, err := store.QueryHealth(ctx, "kid-legacy", base, base+300000)
	if err != nil {
		t.Fatalf("QueryHealth after migration: %v", err)
	}
	if len(hbs) != 1 || hbs[0].ReportIntervalMinutes != 30 || hbs[0].Source != "worker" {
		t.Fatalf("unexpected migrated heartbeat: %+v", hbs)
	}
}

func TestOpenSQLiteEnforcesWALAndSHMPermissions(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "wal-perms.db")
	store, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite initial: %v", err)
	}

	// Write a batch so SQLite creates WAL and SHM sidecar files.
	ctx := context.Background()
	const base int64 = 1700000000000
	if _, err := store.SaveBatch(ctx, sampleBatch("kid-wal", "b1", base), "kid-wal-cn", base+1000); err != nil {
		t.Fatalf("SaveBatch: %v", err)
	}

	// Loosen permissions on DB and any existing sidecar files, then reopen to verify tightening.
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if err := os.Chmod(p, 0o644); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("chmod %s to 0644: %v", p, err)
		}
	}

	reopened, err := OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite reopen: %v", err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("close reopened store: %v", err)
		}
	}()
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close initial store: %v", err)
		}
	}()

	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		info, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) && p != dbPath {
			continue
		}
		if err != nil {
			t.Fatalf("os.Stat(%s): %v", p, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("file %s permissions = %04o, want 0600", p, perm)
		}
	}
}

func TestPairingLifecycleAndErrors(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	// Unknown device key returns ErrNotFound.
	if _, err := store.GetDeviceKey(ctx, "kid-pair"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetDeviceKey before pairing = %v, want ErrNotFound", err)
	}
	if err := store.RevokeDevicePairing(ctx, "kid-pair"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RevokeDevicePairing before pairing = %v, want ErrNotFound", err)
	}

	// Expired token is rejected.
	if err := store.CreatePairingToken(ctx, "tok-expired", "", base, base+1000); err != nil {
		t.Fatalf("CreatePairingToken expired: %v", err)
	}
	err := store.CompletePairing(ctx, "tok-expired", "kid-pair", "Kid Pair", "cn-owner", []byte("spki-1"), "fp-1", true, `{"v":1}`, base+2000)
	if !errors.Is(err, ErrInvalidPairingToken) {
		t.Fatalf("CompletePairing expired = %v, want ErrInvalidPairingToken", err)
	}

	// Unknown token is rejected.
	err = store.CompletePairing(ctx, "tok-missing", "kid-pair", "Kid Pair", "cn-owner", []byte("spki-1"), "fp-1", true, "", base+500)
	if !errors.Is(err, ErrInvalidPairingToken) {
		t.Fatalf("CompletePairing missing = %v, want ErrInvalidPairingToken", err)
	}

	// Restricted device_id mismatch is rejected without consuming the token.
	if err := store.CreatePairingToken(ctx, "tok-restricted", "kid-pair", base, base+60000); err != nil {
		t.Fatalf("CreatePairingToken restricted: %v", err)
	}
	err = store.CompletePairing(ctx, "tok-restricted", "other-device", "Other", "cn-other", []byte("spki-1"), "fp-1", true, "", base+500)
	if !errors.Is(err, ErrInvalidPairingToken) {
		t.Fatalf("CompletePairing wrong device = %v, want ErrInvalidPairingToken", err)
	}

	// Pre-register kid-pair under cn-owner so owner mismatch can be verified.
	if _, err := store.SaveBatch(ctx, sampleBatch("kid-pair", "pre-b1", base), "cn-owner", base+100); err != nil {
		t.Fatalf("SaveBatch pre-register: %v", err)
	}
	err = store.CompletePairing(ctx, "tok-restricted", "kid-pair", "Kid Pair", "cn-attacker", []byte("spki-1"), "fp-1", true, "", base+600)
	if !errors.Is(err, ErrDeviceOwnerMismatch) {
		t.Fatalf("CompletePairing wrong cert CN = %v, want ErrDeviceOwnerMismatch", err)
	}

	// Happy path succeeds for the rightful owner and restricted device_id.
	err = store.CompletePairing(ctx, "tok-restricted", "kid-pair", "Kid Pair", "cn-owner", []byte("spki-1"), "fp-1", true, `{"hw":true}`, base+700)
	if err != nil {
		t.Fatalf("CompletePairing happy path: %v", err)
	}

	// Reusing the consumed token fails.
	err = store.CompletePairing(ctx, "tok-restricted", "kid-pair", "Kid Pair", "cn-owner", []byte("spki-2"), "fp-2", true, "", base+800)
	if !errors.Is(err, ErrInvalidPairingToken) {
		t.Fatalf("CompletePairing reused token = %v, want ErrInvalidPairingToken", err)
	}

	// Pairing an already-paired device with a fresh token returns ErrAlreadyPaired.
	if err := store.CreatePairingToken(ctx, "tok-second", "kid-pair", base, base+60000); err != nil {
		t.Fatalf("CreatePairingToken second: %v", err)
	}
	err = store.CompletePairing(ctx, "tok-second", "kid-pair", "Kid Pair", "cn-owner", []byte("spki-2"), "fp-2", false, "", base+900)
	if !errors.Is(err, ErrAlreadyPaired) {
		t.Fatalf("CompletePairing already paired = %v, want ErrAlreadyPaired", err)
	}

	rec, err := store.GetDeviceKey(ctx, "kid-pair")
	if err != nil {
		t.Fatalf("GetDeviceKey: %v", err)
	}
	if rec.DeviceID != "kid-pair" || string(rec.PublicKeySPKI) != "spki-1" || rec.KeyFingerprint != "fp-1" || !rec.HardwareBacked || rec.AttestationJSON != `{"hw":true}` || rec.LastSeq != 0 {
		t.Fatalf("unexpected DeviceKeyRecord: %+v", rec)
	}

	// Revoke pairing and confirm key is removed and re-pairing works.
	if err := store.RevokeDevicePairing(ctx, "kid-pair"); err != nil {
		t.Fatalf("RevokeDevicePairing: %v", err)
	}
	if _, err := store.GetDeviceKey(ctx, "kid-pair"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetDeviceKey after revoke = %v, want ErrNotFound", err)
	}
	err = store.CompletePairing(ctx, "tok-second", "kid-pair", "", "cn-owner", []byte("spki-2"), "fp-2", false, "", base+1000)
	if err != nil {
		t.Fatalf("CompletePairing after revoke: %v", err)
	}
}

func TestSaveSignedBatchSequenceAndIdempotency(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	// Unpaired device returns ErrNotFound.
	b0 := sampleBatch("kid-signed", "sb-0", base)
	if inserted, err := store.SaveSignedBatch(ctx, b0, "cn-signed", base+100, 1); !errors.Is(err, ErrNotFound) || inserted {
		t.Fatalf("SaveSignedBatch unpaired: inserted=%v err=%v, want ErrNotFound", inserted, err)
	}

	// Pair the device.
	if err := store.CreatePairingToken(ctx, "tok-sign", "kid-signed", base, base+60000); err != nil {
		t.Fatalf("CreatePairingToken: %v", err)
	}
	if err := store.CompletePairing(ctx, "tok-sign", "kid-signed", "Kid Signed", "cn-signed", []byte("spki"), "fp", true, "", base+200); err != nil {
		t.Fatalf("CompletePairing: %v", err)
	}

	// Sequence 0 is rejected as replay.
	if inserted, err := store.SaveSignedBatch(ctx, b0, "cn-signed", base+300, 0); !errors.Is(err, ErrSequenceReplay) || inserted {
		t.Fatalf("SaveSignedBatch seq=0: inserted=%v err=%v, want ErrSequenceReplay", inserted, err)
	}

	// Valid sequence advancement succeeds.
	b1 := sampleBatch("kid-signed", "sb-1", base)
	if inserted, err := store.SaveSignedBatch(ctx, b1, "cn-signed", base+400, 5); err != nil || !inserted {
		t.Fatalf("SaveSignedBatch seq=5: inserted=%v err=%v", inserted, err)
	}

	rec, err := store.GetDeviceKey(ctx, "kid-signed")
	if err != nil {
		t.Fatalf("GetDeviceKey: %v", err)
	}
	if rec.LastSeq != 5 {
		t.Fatalf("LastSeq = %d, want 5", rec.LastSeq)
	}

	// Same or lower sequence is rejected.
	b2 := sampleBatch("kid-signed", "sb-2", base+1000)
	if inserted, err := store.SaveSignedBatch(ctx, b2, "cn-signed", base+500, 5); !errors.Is(err, ErrSequenceReplay) || inserted {
		t.Fatalf("SaveSignedBatch replay seq=5: inserted=%v err=%v, want ErrSequenceReplay", inserted, err)
	}
	if inserted, err := store.SaveSignedBatch(ctx, b2, "cn-signed", base+500, 4); !errors.Is(err, ErrSequenceReplay) || inserted {
		t.Fatalf("SaveSignedBatch rollback seq=4: inserted=%v err=%v, want ErrSequenceReplay", inserted, err)
	}

	// Duplicate batch_id with higher sequence returns inserted=false, err=nil.
	if inserted, err := store.SaveSignedBatch(ctx, b1, "cn-signed", base+600, 6); err != nil || inserted {
		t.Fatalf("SaveSignedBatch duplicate batch_id: inserted=%v err=%v, want inserted=false err=nil", inserted, err)
	}
}

func TestTamperEventsRecordAndList(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	empty, err := store.ListTamperEvents(ctx, 10)
	if err != nil {
		t.Fatalf("ListTamperEvents empty: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty tamper events slice, got %#v", empty)
	}

	if err := store.RecordTamperEvent(ctx, "kid-1", "sig_invalid", "bad sig", base+1000); err != nil {
		t.Fatalf("RecordTamperEvent 1: %v", err)
	}
	if err := store.RecordTamperEvent(ctx, "kid-2", "seq_replay", "seq=3", base+2000); err != nil {
		t.Fatalf("RecordTamperEvent 2: %v", err)
	}
	if err := store.RecordTamperEvent(ctx, "kid-1", "clock_skew", "skew=900s", base+2000); err != nil {
		t.Fatalf("RecordTamperEvent 3: %v", err)
	}

	// Limit <= 0 and > 500 default cleanly to 50 and return newest-first.
	events, err := store.ListTamperEvents(ctx, 0)
	if err != nil {
		t.Fatalf("ListTamperEvents limit=0: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}
	if events[0].EventType != "clock_skew" || events[1].EventType != "seq_replay" || events[2].EventType != "sig_invalid" {
		t.Fatalf("unexpected tamper event ordering: %+v", events)
	}

	limited, err := store.ListTamperEvents(ctx, 2)
	if err != nil {
		t.Fatalf("ListTamperEvents limit=2: %v", err)
	}
	if len(limited) != 2 || limited[0].EventType != "clock_skew" || limited[1].EventType != "seq_replay" {
		t.Fatalf("unexpected limited events: %+v", limited)
	}
}

func TestRecordServerCheckinOwnershipAndResolution(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	// Nonexistent deviceID is ignored without inserting a check-in.
	if err := store.RecordServerCheckin(ctx, "ghost-device", "ping", "cn-ghost", base+1000); err != nil {
		t.Fatalf("RecordServerCheckin nonexistent device: %v", err)
	}
	_, checkins, err := store.QueryHealth(ctx, "ghost-device", base, base+10000)
	if err != nil {
		t.Fatalf("QueryHealth ghost: %v", err)
	}
	if len(checkins) != 0 {
		t.Fatalf("expected 0 checkins for nonexistent device, got %+v", checkins)
	}

	// Unknown cert CN with empty deviceID and empty both are ignored cleanly.
	if err := store.RecordServerCheckin(ctx, "", "ping", "cn-unknown", base+1000); err != nil {
		t.Fatalf("RecordServerCheckin unknown cert CN: %v", err)
	}
	if err := store.RecordServerCheckin(ctx, "", "ping", "", base+1000); err != nil {
		t.Fatalf("RecordServerCheckin empty identifiers: %v", err)
	}

	// Register a real device owned by cn-owner.
	if _, err := store.SaveBatch(ctx, sampleBatch("kid-1", "b1", base), "cn-owner", base+100); err != nil {
		t.Fatalf("SaveBatch kid-1: %v", err)
	}

	// Matching deviceID and cert CN records the check-in.
	if err := store.RecordServerCheckin(ctx, "kid-1", "ping", "cn-owner", base+2000); err != nil {
		t.Fatalf("RecordServerCheckin owner match: %v", err)
	}

	// Empty deviceID resolves via clientCertCN.
	if err := store.RecordServerCheckin(ctx, "", "ping", "cn-owner", base+3000); err != nil {
		t.Fatalf("RecordServerCheckin cert CN lookup: %v", err)
	}

	// Cross-device spoofing with a different cert CN returns ErrDeviceOwnerMismatch.
	err = store.RecordServerCheckin(ctx, "kid-1", "ping", "cn-attacker", base+4000)
	if !errors.Is(err, ErrDeviceOwnerMismatch) {
		t.Fatalf("RecordServerCheckin wrong cert CN = %v, want ErrDeviceOwnerMismatch", err)
	}

	_, checkins, err = store.QueryHealth(ctx, "kid-1", base, base+10000)
	if err != nil {
		t.Fatalf("QueryHealth kid-1: %v", err)
	}
	// Expect 1 report checkin + 2 valid pings in server_checkins. The spoofed ping must not exist.
	if len(checkins) != 3 {
		t.Fatalf("expected 3 checkins (1 report + 2 pings), got %d: %+v", len(checkins), checkins)
	}
	for _, ck := range checkins {
		if ck.ClientCertCN == "cn-attacker" {
			t.Fatalf("spoofed checkin was stored: %+v", ck)
		}
	}
}

func TestQueryHealthAndProfileHealthAndWindowClamping(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	b1 := sampleBatch("kid-a", "hb-a", base)
	b1.Heartbeat.TimestampMs = base + 5000
	b2 := sampleBatch("kid-b", "hb-b", base)
	b2.Heartbeat.TimestampMs = base + 15000

	if _, err := store.SaveBatch(ctx, b1, "cn-a", base+6000); err != nil {
		t.Fatalf("SaveBatch kid-a: %v", err)
	}
	if _, err := store.SaveBatch(ctx, b2, "cn-b", base+16000); err != nil {
		t.Fatalf("SaveBatch kid-b: %v", err)
	}
	if err := store.RecordServerCheckin(ctx, "kid-a", "ping", "cn-a", base+7000); err != nil {
		t.Fatalf("RecordServerCheckin kid-a: %v", err)
	}

	if err := store.UpsertProfile(ctx, "family", "Family", base); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "kid-a", "family"); err != nil {
		t.Fatalf("AssignDeviceProfile kid-a: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "kid-b", "family"); err != nil {
		t.Fatalf("AssignDeviceProfile kid-b: %v", err)
	}

	// Normal device health query (1 report checkin + 1 ping checkin for kid-a).
	hbs, checkins, err := store.QueryHealth(ctx, "kid-a", base, base+20000)
	if err != nil {
		t.Fatalf("QueryHealth: %v", err)
	}
	if len(hbs) != 1 || len(checkins) != 2 {
		t.Fatalf("QueryHealth got hbs=%d checkins=%d, want 1 and 2", len(hbs), len(checkins))
	}

	// Normal profile health query aggregates both devices (2 report checkins + 1 ping checkin).
	phbs, pcheckins, err := store.QueryProfileHealth(ctx, "family", base, base+20000)
	if err != nil {
		t.Fatalf("QueryProfileHealth: %v", err)
	}
	if len(phbs) != 2 || len(pcheckins) != 3 {
		t.Fatalf("QueryProfileHealth got hbs=%d checkins=%d, want 2 and 3", len(phbs), len(pcheckins))
	}

	// Boundary clamping: startMs=0 and endMs=math.MaxInt64 must not overflow int64.
	hbs, checkins, err = store.QueryHealth(ctx, "kid-a", 0, math.MaxInt64)
	if err != nil {
		t.Fatalf("QueryHealth MaxInt64: %v", err)
	}
	if len(hbs) != 1 || len(checkins) != 2 {
		t.Fatalf("QueryHealth MaxInt64 got hbs=%d checkins=%d, want 1 and 2", len(hbs), len(checkins))
	}

	phbs, pcheckins, err = store.QueryProfileHealth(ctx, "family", 0, math.MaxInt64)
	if err != nil {
		t.Fatalf("QueryProfileHealth MaxInt64: %v", err)
	}
	if len(phbs) != 2 || len(pcheckins) != 3 {
		t.Fatalf("QueryProfileHealth MaxInt64 got hbs=%d checkins=%d, want 2 and 3", len(phbs), len(pcheckins))
	}
}

func TestQueryHotspotSessionsAndProfileHotspotSessions(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	b1 := model.ReportBatch{
		BatchID:  "hs-b1",
		DeviceID: "kid-1",
		SentAtMs: base + 10000,
		HotspotSessions: []model.HotspotSession{
			{ID: "before", StartMs: base, EndMs: base + 1000, Source: "wifi_ap"},
			{ID: "overlap-start", StartMs: base + 500, EndMs: base + 1500, Source: "wifi_ap"},
			{ID: "inside", StartMs: base + 1200, EndMs: base + 1800, Source: "tethering"},
			{ID: "after", StartMs: base + 2000, EndMs: base + 3000, Source: "wifi_ap"},
		},
	}
	b2 := model.ReportBatch{
		BatchID:  "hs-b2",
		DeviceID: "kid-2",
		SentAtMs: base + 10000,
		HotspotSessions: []model.HotspotSession{
			{ID: "other-dev", StartMs: base + 1300, EndMs: base + 1900, Source: "wifi_ap"},
		},
	}
	b3 := model.ReportBatch{
		BatchID:  "hs-b3",
		DeviceID: "unassigned-dev",
		SentAtMs: base + 10000,
		HotspotSessions: []model.HotspotSession{
			{ID: "excluded", StartMs: base + 1400, EndMs: base + 1700, Source: "wifi_ap"},
		},
	}
	for _, b := range []model.ReportBatch{b1, b2, b3} {
		if _, err := store.SaveBatch(ctx, b, b.DeviceID+"-cn", base+10000); err != nil {
			t.Fatalf("SaveBatch %s: %v", b.DeviceID, err)
		}
	}

	got, err := store.QueryHotspotSessions(ctx, "kid-1", base+1000, base+2000)
	if err != nil {
		t.Fatalf("QueryHotspotSessions: %v", err)
	}
	if len(got) != 2 || got[0].ID != "overlap-start" || got[1].ID != "inside" || got[1].Source != "tethering" {
		t.Fatalf("unexpected kid-1 hotspot sessions: %+v", got)
	}

	if err := store.UpsertProfile(ctx, "fam", "Family", base); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "kid-1", "fam"); err != nil {
		t.Fatalf("AssignDeviceProfile kid-1: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "kid-2", "fam"); err != nil {
		t.Fatalf("AssignDeviceProfile kid-2: %v", err)
	}

	profGot, err := store.QueryProfileHotspotSessions(ctx, "fam", base+1000, base+2000)
	if err != nil {
		t.Fatalf("QueryProfileHotspotSessions: %v", err)
	}
	if len(profGot) != 3 {
		t.Fatalf("expected 3 profile hotspot sessions, got %d: %+v", len(profGot), profGot)
	}
	if profGot[0].ID != "overlap-start" || profGot[1].ID != "inside" || profGot[2].ID != "other-dev" {
		t.Fatalf("unexpected profile hotspot order: %+v", profGot)
	}
}

func TestGetOrCreateServerKey(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	genErr := errors.New("entropy failure")
	_, _, err := store.GetOrCreateServerKey(ctx, "unlock-key", base, func() ([]byte, []byte, error) {
		return nil, nil, genErr
	})
	if !errors.Is(err, genErr) {
		t.Fatalf("GetOrCreateServerKey generator error = %v, want %v", err, genErr)
	}

	calls := 0
	priv1, pub1, err := store.GetOrCreateServerKey(ctx, "unlock-key", base+1000, func() ([]byte, []byte, error) {
		calls++
		return []byte("priv-der-1"), []byte("pub-der-1"), nil
	})
	if err != nil {
		t.Fatalf("GetOrCreateServerKey create: %v", err)
	}
	if calls != 1 || string(priv1) != "priv-der-1" || string(pub1) != "pub-der-1" {
		t.Fatalf("unexpected created key: calls=%d priv=%q pub=%q", calls, priv1, pub1)
	}

	// Second call must reload the stored key without invoking generate.
	priv2, pub2, err := store.GetOrCreateServerKey(ctx, "unlock-key", base+2000, func() ([]byte, []byte, error) {
		calls++
		return []byte("priv-der-2"), []byte("pub-der-2"), nil
	})
	if err != nil {
		t.Fatalf("GetOrCreateServerKey reload: %v", err)
	}
	if calls != 1 || string(priv2) != "priv-der-1" || string(pub2) != "pub-der-1" {
		t.Fatalf("unexpected reloaded key: calls=%d priv=%q pub=%q", calls, priv2, pub2)
	}
}

func TestSaveBatchRejectsBackdatedReportAndAllowsDuplicateRetry(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	initial := sampleBatch("kid-backdate", "b-init", base+100000)
	if inserted, err := store.SaveBatch(ctx, initial, "cn-bd", base+300000); err != nil || !inserted {
		t.Fatalf("initial SaveBatch: inserted=%v err=%v", inserted, err)
	}

	// Duplicate retry of the initial batch succeeds idempotently.
	if inserted, err := store.SaveBatch(ctx, initial, "cn-bd", base+310000); err != nil || inserted {
		t.Fatalf("duplicate retry SaveBatch: inserted=%v err=%v, want inserted=false err=nil", inserted, err)
	}

	backdatedCases := []struct {
		name  string
		batch model.ReportBatch
	}{
		{
			name: "older app session",
			batch: model.ReportBatch{
				BatchID:  "b-old-app",
				DeviceID: "kid-backdate",
				SentAtMs: base + 320000,
				AppSessions: []model.AppSession{
					{ID: "a-old", PackageName: "com.a", StartMs: base, EndMs: base + 1000, Category: "foreground"},
				},
			},
		},
		{
			name: "older pip session",
			batch: model.ReportBatch{
				BatchID:  "b-old-pip",
				DeviceID: "kid-backdate",
				SentAtMs: base + 320000,
				PipSessions: []model.PipSession{
					{ID: "p-old", PipPackage: "com.p", StartMs: base, EndMs: base + 1000, Source: "accessibility"},
				},
			},
		},
		{
			name: "older media session",
			batch: model.ReportBatch{
				BatchID:  "b-old-media",
				DeviceID: "kid-backdate",
				SentAtMs: base + 320000,
				MediaSessions: []model.MediaSession{
					{ID: "m-old", PackageName: "com.m", StartMs: base, EndMs: base + 1000, ScreenState: "locked", AudioOutput: "speaker"},
				},
			},
		},
		{
			name: "older hotspot session",
			batch: model.ReportBatch{
				BatchID:  "b-old-hs",
				DeviceID: "kid-backdate",
				SentAtMs: base + 320000,
				HotspotSessions: []model.HotspotSession{
					{ID: "h-old", StartMs: base, EndMs: base + 1000, Source: "wifi_ap"},
				},
			},
		},
		{
			name: "older single heartbeat",
			batch: model.ReportBatch{
				BatchID:  "b-old-hb",
				DeviceID: "kid-backdate",
				SentAtMs: base + 320000,
				Heartbeat: &model.Heartbeat{
					TimestampMs: base + 1000,
				},
			},
		},
		{
			name: "older heartbeat slice",
			batch: model.ReportBatch{
				BatchID:  "b-old-hbs",
				DeviceID: "kid-backdate",
				SentAtMs: base + 320000,
				Heartbeats: []model.Heartbeat{
					{TimestampMs: base + 1000},
				},
			},
		},
	}

	for _, tc := range backdatedCases {
		t.Run(tc.name, func(t *testing.T) {
			inserted, err := store.SaveBatch(ctx, tc.batch, "cn-bd", base+330000)
			if !errors.Is(err, ErrBackdatedReport) || inserted {
				t.Fatalf("SaveBatch(%s) = inserted=%v err=%v, want ErrBackdatedReport", tc.name, inserted, err)
			}
		})
	}

	// A newer batch with timestamps at or after the high-water mark succeeds.
	forward := sampleBatch("kid-backdate", "b-forward", base+300000)
	if inserted, err := store.SaveBatch(ctx, forward, "cn-bd", base+500000); err != nil || !inserted {
		t.Fatalf("forward SaveBatch: inserted=%v err=%v", inserted, err)
	}
}

func TestRecordSignedServerCheckin(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	// Unpaired device returns ErrNotFound.
	if err := store.RecordSignedServerCheckin(ctx, "kid-signed-ping", "ping", "cn-owner", base+1000, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RecordSignedServerCheckin unpaired = %v, want ErrNotFound", err)
	}

	// Pair the device.
	if err := store.CreatePairingToken(ctx, "tok-ping", "kid-signed-ping", base, base+60000); err != nil {
		t.Fatalf("CreatePairingToken: %v", err)
	}
	if err := store.CompletePairing(ctx, "tok-ping", "kid-signed-ping", "Kid Ping", "cn-owner", []byte("spki"), "fp", true, "", base+100); err != nil {
		t.Fatalf("CompletePairing: %v", err)
	}

	// Sequence 0 is rejected as replay.
	if err := store.RecordSignedServerCheckin(ctx, "kid-signed-ping", "ping", "cn-owner", base+2000, 0); !errors.Is(err, ErrSequenceReplay) {
		t.Fatalf("RecordSignedServerCheckin seq=0 = %v, want ErrSequenceReplay", err)
	}

	// Valid signed check-in advances last_seq and stores the check-in.
	if err := store.RecordSignedServerCheckin(ctx, "kid-signed-ping", "ping", "cn-owner", base+3000, 5); err != nil {
		t.Fatalf("RecordSignedServerCheckin seq=5: %v", err)
	}
	rec, err := store.GetDeviceKey(ctx, "kid-signed-ping")
	if err != nil {
		t.Fatalf("GetDeviceKey: %v", err)
	}
	if rec.LastSeq != 5 {
		t.Fatalf("LastSeq = %d, want 5", rec.LastSeq)
	}

	// Same or lower sequence is rejected as replay.
	if err := store.RecordSignedServerCheckin(ctx, "kid-signed-ping", "ping", "cn-owner", base+4000, 5); !errors.Is(err, ErrSequenceReplay) {
		t.Fatalf("RecordSignedServerCheckin replay seq=5 = %v, want ErrSequenceReplay", err)
	}
	if err := store.RecordSignedServerCheckin(ctx, "kid-signed-ping", "ping", "cn-owner", base+4000, 4); !errors.Is(err, ErrSequenceReplay) {
		t.Fatalf("RecordSignedServerCheckin rollback seq=4 = %v, want ErrSequenceReplay", err)
	}

	// Owner mismatch rolls back the sequence update and rejects the check-in.
	if err := store.RecordSignedServerCheckin(ctx, "kid-signed-ping", "ping", "cn-attacker", base+5000, 6); !errors.Is(err, ErrDeviceOwnerMismatch) {
		t.Fatalf("RecordSignedServerCheckin wrong cert CN = %v, want ErrDeviceOwnerMismatch", err)
	}
	rec, err = store.GetDeviceKey(ctx, "kid-signed-ping")
	if err != nil {
		t.Fatalf("GetDeviceKey after owner mismatch: %v", err)
	}
	if rec.LastSeq != 5 {
		t.Fatalf("LastSeq after owner mismatch = %d, want 5", rec.LastSeq)
	}

	// Confirm only the single valid check-in exists and last_seen_ms updated.
	_, checkins, err := store.QueryHealth(ctx, "kid-signed-ping", base, base+10000)
	if err != nil {
		t.Fatalf("QueryHealth: %v", err)
	}
	if len(checkins) != 1 || checkins[0].ReceivedAtMs != base+3000 || checkins[0].ClientCertCN != "cn-owner" {
		t.Fatalf("unexpected checkins: %+v", checkins)
	}
	devices, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devices) != 1 || devices[0].LastSeenMs != base+3000 {
		t.Fatalf("unexpected devices: %+v", devices)
	}
}

func TestOpenSQLiteRejectsSymlinks(t *testing.T) {
	cases := []struct {
		name   string
		suffix string
	}{
		{name: "db file symlink", suffix: ""},
		{name: "wal sidecar symlink", suffix: "-wal"},
		{name: "shm sidecar symlink", suffix: "-shm"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "target.file")
			if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
				t.Fatalf("WriteFile target: %v", err)
			}
			dbPath := filepath.Join(dir, "phonemon.db")
			if err := os.Symlink(target, dbPath+tc.suffix); err != nil {
				t.Fatalf("Symlink: %v", err)
			}
			store, err := OpenSQLite(dbPath)
			if err == nil {
				if closeErr := store.Close(); closeErr != nil {
					t.Errorf("Close: %v", closeErr)
				}
				t.Fatalf("expected OpenSQLite to reject %s", tc.name)
			}
		})
	}
}

func TestRenameAndDeleteDeviceClearsAllTables(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	// Rename and delete on unknown device return ErrNotFound.
	if err := store.RenameDevice(ctx, "missing-dev", "New Label"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RenameDevice missing: got %v, want ErrNotFound", err)
	}
	if err := store.DeleteDevice(ctx, "missing-dev"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteDevice missing: got %v, want ErrNotFound", err)
	}

	// Populate all 10 device-scoped tables plus devices.
	batch := sampleBatch("kid-del", "b-del-1", base)
	batch.HotspotSessions = []model.HotspotSession{
		{ID: "hs-1", StartMs: base, EndMs: base + 60000, Source: "broadcast"},
	}
	batch.IntegrityAlerts = []string{"sqlite checksum mismatch"}
	if inserted, err := store.SaveBatch(ctx, batch, "cn-del", base+1000); err != nil || !inserted {
		t.Fatalf("SaveBatch: inserted=%v err=%v", inserted, err)
	}
	if err := store.RecordServerCheckin(ctx, "kid-del", "ping", "cn-del", base+2000); err != nil {
		t.Fatalf("RecordServerCheckin: %v", err)
	}
	if err := store.CreatePairingToken(ctx, "tok-hash-del", "kid-del", base, base+600000); err != nil {
		t.Fatalf("CreatePairingToken: %v", err)
	}
	if err := store.CompletePairing(ctx, "tok-hash-del", "kid-del", "Orig", "cn-del", []byte("spki"), "fp", true, "", base+3000); err != nil {
		t.Fatalf("CompletePairing: %v", err)
	}
	if err := store.CreatePairingToken(ctx, "tok-hash-del-2", "kid-del", base+4000, base+600000); err != nil {
		t.Fatalf("CreatePairingToken 2: %v", err)
	}

	// Rename succeeds and updates label.
	if err := store.RenameDevice(ctx, "kid-del", "Renamed Phone"); err != nil {
		t.Fatalf("RenameDevice: %v", err)
	}
	devs, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devs) != 1 || devs[0].DeviceLabel != "Renamed Phone" {
		t.Fatalf("unexpected devices after rename: %+v", devs)
	}

	// DeleteDevice removes device and all 10 related tables including pairing_tokens.
	if err := store.DeleteDevice(ctx, "kid-del"); err != nil {
		t.Fatalf("DeleteDevice: %v", err)
	}
	tables := []string{
		"devices", "app_sessions", "pip_sessions", "media_sessions", "hotspot_sessions",
		"heartbeats", "server_checkins", "batches", "device_keys", "pairing_tokens", "tamper_events",
	}
	for _, tbl := range tables {
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+tbl+` WHERE device_id = ?`, "kid-del").Scan(&count); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if count != 0 {
			t.Fatalf("table %s still has %d rows for deleted device", tbl, count)
		}
	}
}

func TestTamperQueriesFilteringAndLastReportedPoint(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	// Unknown device returns 0 last reported point and ErrNotFound for cert CN lookups.
	pt, err := store.GetDeviceLastReportedPoint(ctx, "unknown-dev")
	if err != nil || pt != 0 {
		t.Fatalf("GetDeviceLastReportedPoint unknown: pt=%d err=%v", pt, err)
	}
	if _, err := store.GetDeviceCertCN(ctx, "unknown-dev"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetDeviceCertCN unknown: got %v, want ErrNotFound", err)
	}
	if _, err := store.ResolveDeviceByCertCN(ctx, "unknown-cn"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ResolveDeviceByCertCN unknown: got %v, want ErrNotFound", err)
	}

	if err := store.UpsertProfile(ctx, "kid-prof", "Kid Profile", base); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	b1 := sampleBatch("dev-1", "b1", base)
	b2 := sampleBatch("dev-2", "b2", base)
	if _, err := store.SaveBatch(ctx, b1, "cn-1", base+1000); err != nil {
		t.Fatalf("SaveBatch dev-1: %v", err)
	}
	if _, err := store.SaveBatch(ctx, b2, "cn-2", base+1000); err != nil {
		t.Fatalf("SaveBatch dev-2: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "dev-1", "kid-prof"); err != nil {
		t.Fatalf("AssignDeviceProfile dev-1: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "dev-2", "kid-prof"); err != nil {
		t.Fatalf("AssignDeviceProfile dev-2: %v", err)
	}

	pt, err = store.GetDeviceLastReportedPoint(ctx, "dev-1")
	if err != nil || pt != base+120000 {
		t.Fatalf("GetDeviceLastReportedPoint dev-1: pt=%d err=%v, want %d", pt, err, base+120000)
	}
	cn, err := store.GetDeviceCertCN(ctx, "dev-1")
	if err != nil || cn != "cn-1" {
		t.Fatalf("GetDeviceCertCN dev-1: cn=%q err=%v", cn, err)
	}
	resolved, err := store.ResolveDeviceByCertCN(ctx, "cn-1")
	if err != nil || resolved != "dev-1" {
		t.Fatalf("ResolveDeviceByCertCN cn-1: resolved=%q err=%v", resolved, err)
	}

	// Record tamper events across boundaries and devices.
	if err := store.RecordTamperEvent(ctx, "dev-1", "sig_invalid", "before window", base-1); err != nil {
		t.Fatalf("RecordTamperEvent 1: %v", err)
	}
	if err := store.RecordTamperEvent(ctx, "dev-1", "ping_clock_drift", "in window start", base); err != nil {
		t.Fatalf("RecordTamperEvent 2: %v", err)
	}
	if err := store.RecordTamperEvent(ctx, "dev-2", "sig_invalid", "in window dev2", base+5000); err != nil {
		t.Fatalf("RecordTamperEvent 3: %v", err)
	}
	if err := store.RecordTamperEvent(ctx, "dev-1", "sig_invalid", "at end excluded", base+10000); err != nil {
		t.Fatalf("RecordTamperEvent 4: %v", err)
	}

	devEvents, err := store.QueryTamperEvents(ctx, "dev-1", base, base+10000)
	if err != nil {
		t.Fatalf("QueryTamperEvents: %v", err)
	}
	if len(devEvents) != 1 || devEvents[0].EventType != "ping_clock_drift" {
		t.Fatalf("QueryTamperEvents got %+v, want 1 ping_clock_drift event", devEvents)
	}

	profEvents, err := store.QueryProfileTamperEvents(ctx, "kid-prof", base, base+10000)
	if err != nil {
		t.Fatalf("QueryProfileTamperEvents: %v", err)
	}
	if len(profEvents) != 2 {
		t.Fatalf("QueryProfileTamperEvents got %d events, want 2: %+v", len(profEvents), profEvents)
	}

	filtered, err := store.ListTamperEventsFiltered(ctx, "dev-1", "sig_invalid", 10)
	if err != nil {
		t.Fatalf("ListTamperEventsFiltered: %v", err)
	}
	if len(filtered) != 2 {
		t.Fatalf("ListTamperEventsFiltered got %d events, want 2", len(filtered))
	}
	limited, err := store.ListTamperEventsFiltered(ctx, "", "", 1)
	if err != nil {
		t.Fatalf("ListTamperEventsFiltered limit 1: %v", err)
	}
	if len(limited) != 1 {
		t.Fatalf("ListTamperEventsFiltered limit 1 got %d events", len(limited))
	}
}

func TestAtomicIntegrityAlertsCompletePairingPreservesLabelAndRollback(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000

	// 1. SaveBatch atomically stores integrity_alerts. Duplicate retry does not duplicate them.
	b1 := sampleBatch("kid-atom", "b-atom-1", base)
	b1.IntegrityAlerts = []string{"  corrupt wal header  "}
	if inserted, err := store.SaveBatch(ctx, b1, "cn-atom", base+1000); err != nil || !inserted {
		t.Fatalf("SaveBatch 1: inserted=%v err=%v", inserted, err)
	}
	if inserted, err := store.SaveBatch(ctx, b1, "cn-atom", base+2000); err != nil || inserted {
		t.Fatalf("SaveBatch duplicate: inserted=%v err=%v", inserted, err)
	}
	alerts, err := store.ListTamperEventsFiltered(ctx, "kid-atom", "db_integrity_tampered", 10)
	if err != nil {
		t.Fatalf("ListTamperEventsFiltered: %v", err)
	}
	if len(alerts) != 1 || alerts[0].Details != "corrupt wal header" {
		t.Fatalf("expected 1 atomic integrity alert, got %+v", alerts)
	}

	// 2. Rename device, then CompletePairing must preserve operator label and last_reported_point_ms.
	if err := store.RenameDevice(ctx, "kid-atom", "Operator Custom Label"); err != nil {
		t.Fatalf("RenameDevice: %v", err)
	}
	if err := store.CreatePairingToken(ctx, "tok-atom", "kid-atom", base, base+600000); err != nil {
		t.Fatalf("CreatePairingToken: %v", err)
	}
	if err := store.CompletePairing(ctx, "tok-atom", "kid-atom", "Android Default", "cn-atom", []byte("spki"), "fp", true, "", base+5000); err != nil {
		t.Fatalf("CompletePairing: %v", err)
	}
	devs, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devs) != 1 || devs[0].DeviceLabel != "Operator Custom Label" {
		t.Fatalf("CompletePairing overwrote operator label: %+v", devs)
	}
	pt, err := store.GetDeviceLastReportedPoint(ctx, "kid-atom")
	if err != nil || pt != base+120000 {
		t.Fatalf("CompletePairing altered last_reported_point_ms: got %d, want %d", pt, base+120000)
	}

	// 3. SaveSignedBatch rolls back last_seq on ErrBackdatedReport and ErrDeviceOwnerMismatch.
	backdated := model.ReportBatch{
		BatchID:  "b-backdated",
		DeviceID: "kid-atom",
		SentAtMs: base + 400000,
		AppSessions: []model.AppSession{{
			ID: "a-old", PackageName: "com.a", StartMs: base, EndMs: base + 100000, Category: "foreground",
		}},
	}
	if _, err := store.SaveSignedBatch(ctx, backdated, "cn-atom", base+400000, 5); !errors.Is(err, ErrBackdatedReport) {
		t.Fatalf("expected ErrBackdatedReport, got %v", err)
	}
	keyRec, err := store.GetDeviceKey(ctx, "kid-atom")
	if err != nil || keyRec.LastSeq != 0 {
		t.Fatalf("last_seq was not rolled back on ErrBackdatedReport: keyRec=%+v err=%v", keyRec, err)
	}

	validNext := model.ReportBatch{
		BatchID:  "b-wrong-cn",
		DeviceID: "kid-atom",
		SentAtMs: base + 500000,
		AppSessions: []model.AppSession{{
			ID: "a-new", PackageName: "com.a", StartMs: base + 300000, EndMs: base + 500000, Category: "foreground",
		}},
	}
	if _, err := store.SaveSignedBatch(ctx, validNext, "cn-other", base+500000, 6); !errors.Is(err, ErrDeviceOwnerMismatch) {
		t.Fatalf("expected ErrDeviceOwnerMismatch, got %v", err)
	}
	keyRec, err = store.GetDeviceKey(ctx, "kid-atom")
	if err != nil || keyRec.LastSeq != 0 {
		t.Fatalf("last_seq was not rolled back on ErrDeviceOwnerMismatch: keyRec=%+v err=%v", keyRec, err)
	}

	// 4. Backdated StartMs detection: StartMs < cutoff - 2h logs report_backdated_start without rejecting.
	const hourMs int64 = 60 * 60 * 1000
	cutoff := base + 5*hourMs
	advanceBatch := model.ReportBatch{
		BatchID:  "b-advance",
		DeviceID: "kid-atom",
		SentAtMs: cutoff,
		AppSessions: []model.AppSession{{
			ID: "a-adv", PackageName: "com.a", StartMs: cutoff - 60000, EndMs: cutoff, Category: "foreground",
		}},
	}
	if _, err := store.SaveSignedBatch(ctx, advanceBatch, "cn-atom", cutoff, 1); err != nil {
		t.Fatalf("SaveSignedBatch advance: %v", err)
	}

	// Legitimate 90m continuous session (StartMs >= cutoff - 2h) must NOT trigger report_backdated_start.
	legitSpan := model.ReportBatch{
		BatchID:  "b-legit-span",
		DeviceID: "kid-atom",
		SentAtMs: cutoff + 60000,
		MediaSessions: []model.MediaSession{{
			ID: "m-legit", PackageName: "com.spotify", StartMs: cutoff - 90*60*1000, EndMs: cutoff + 60000, ScreenState: "locked", AudioOutput: "speaker",
		}},
	}
	if _, err := store.SaveSignedBatch(ctx, legitSpan, "cn-atom", cutoff+60000, 2); err != nil {
		t.Fatalf("SaveSignedBatch legitSpan: %v", err)
	}
	backStartEvents, err := store.ListTamperEventsFiltered(ctx, "kid-atom", "report_backdated_start", 10)
	if err != nil || len(backStartEvents) != 0 {
		t.Fatalf("expected 0 report_backdated_start for 90m span, got %+v err=%v", backStartEvents, err)
	}

	// Suspicious 3h backdated StartMs (StartMs < cutoff - 2h, EndMs >= cutoff) triggers detection.
	suspiciousSpan := model.ReportBatch{
		BatchID:  "b-suspicious-span",
		DeviceID: "kid-atom",
		SentAtMs: cutoff + 120000,
		AppSessions: []model.AppSession{{
			ID: "a-susp", PackageName: "com.a", StartMs: cutoff - 3*hourMs, EndMs: cutoff + 120000, Category: "foreground",
		}},
	}
	if inserted, err := store.SaveSignedBatch(ctx, suspiciousSpan, "cn-atom", cutoff+120000, 3); err != nil || !inserted {
		t.Fatalf("SaveSignedBatch suspiciousSpan: inserted=%v err=%v", inserted, err)
	}
	backStartEvents, err = store.ListTamperEventsFiltered(ctx, "kid-atom", "report_backdated_start", 10)
	if err != nil || len(backStartEvents) != 1 {
		t.Fatalf("expected 1 report_backdated_start event, got %+v err=%v", backStartEvents, err)
	}
}

func TestQueryHealthIncludesPriorCheckinAndHeartbeatDeviceID(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	if err := store.UpsertProfile(ctx, "p-prior", "Prior Profile", base); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	for _, devID := range []string{"dev-p1", "dev-p2"} {
		b := model.ReportBatch{
			BatchID:  "b-" + devID,
			DeviceID: devID,
			SentAtMs: base,
			Heartbeat: &model.Heartbeat{
				TimestampMs: base + 5*minMs, ReportIntervalMinutes: 15,
			},
		}
		if _, err := store.SaveBatch(ctx, b, "cn-"+devID, base); err != nil {
			t.Fatalf("SaveBatch %s: %v", devID, err)
		}
		if err := store.AssignDeviceProfile(ctx, devID, "p-prior"); err != nil {
			t.Fatalf("AssignDeviceProfile %s: %v", devID, err)
		}
	}

	// Prior check-ins before window start (base) for both devices, plus one in-window for dev-p1 only.
	if err := store.RecordServerCheckin(ctx, "dev-p1", "ping", "cn-dev-p1", base-45*minMs); err != nil {
		t.Fatalf("checkin p1 older: %v", err)
	}
	if err := store.RecordServerCheckin(ctx, "dev-p1", "ping", "cn-dev-p1", base-15*minMs); err != nil {
		t.Fatalf("checkin p1 prior: %v", err)
	}
	if err := store.RecordServerCheckin(ctx, "dev-p1", "ping", "cn-dev-p1", base+10*minMs); err != nil {
		t.Fatalf("checkin p1 in-window: %v", err)
	}
	if err := store.RecordServerCheckin(ctx, "dev-p2", "ping", "cn-dev-p2", base-20*minMs); err != nil {
		t.Fatalf("checkin p2 prior: %v", err)
	}

	hbs, checkins, err := store.QueryHealth(ctx, "dev-p1", base, base+60*minMs)
	if err != nil {
		t.Fatalf("QueryHealth: %v", err)
	}
	if len(hbs) != 1 || hbs[0].DeviceID != "dev-p1" {
		t.Fatalf("expected heartbeat with DeviceID=dev-p1, got %+v", hbs)
	}
	if len(checkins) != 3 || checkins[0].ReceivedAtMs != base-15*minMs || checkins[1].ReceivedAtMs != base || checkins[2].ReceivedAtMs != base+10*minMs {
		t.Fatalf("expected [prior, report, in-window ping] checkins, got %+v", checkins)
	}

	phbs, pcheckins, err := store.QueryProfileHealth(ctx, "p-prior", base, base+60*minMs)
	if err != nil {
		t.Fatalf("QueryProfileHealth: %v", err)
	}
	if len(phbs) != 2 || phbs[0].DeviceID == "" || phbs[1].DeviceID == "" {
		t.Fatalf("expected 2 profile heartbeats with DeviceID populated, got %+v", phbs)
	}
	// Expect 2 priors (dev-p2 at -20m, dev-p1 at -15m) + 2 reports at base + 1 in-window ping (dev-p1 at +10m).
	if len(pcheckins) != 5 {
		t.Fatalf("expected 5 profile checkins (2 prior + 2 reports + 1 in-window), got %+v", pcheckins)
	}
}

func TestDesktopHeartbeatFieldsAndMultiDayPriorLookup(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	const dayMs int64 = 24 * 60 * 60 * 1000
	const shutdownTs int64 = 1700000000000

	inserted, err := store.SaveBatch(ctx, model.ReportBatch{
		BatchID:     "desk-1",
		DeviceID:    "pc-linux-alex",
		DeviceLabel: "Alex Laptop",
		SentAtMs:    shutdownTs,
		Heartbeat: &model.Heartbeat{
			TimestampMs:               shutdownTs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			AppVersion:                "0.1.0",
			DeviceModel:               "ThinkPad",
			ReportIntervalMinutes:     15,
			Source:                    "shutdown",
			DeviceClass:               "desktop",
			Platform:                  "linux",
			OSVersion:                 "Debian testing",
		},
	}, "cn-desk", shutdownTs)
	if err != nil || !inserted {
		t.Fatalf("SaveBatch: inserted=%v err=%v", inserted, err)
	}

	// Query 3 days later (beyond 24h healthLookaroundMs). QueryHealth must still return the prior shutdown heartbeat.
	winStart := shutdownTs + 3*dayMs
	winEnd := winStart + dayMs
	hbs, _, err := store.QueryHealth(ctx, "pc-linux-alex", winStart, winEnd)
	if err != nil {
		t.Fatalf("QueryHealth: %v", err)
	}
	if len(hbs) != 1 {
		t.Fatalf("expected 1 prior shutdown heartbeat, got %d", len(hbs))
	}
	if hbs[0].Source != "shutdown" || hbs[0].DeviceClass != "desktop" || hbs[0].Platform != "linux" || hbs[0].OSVersion != "Debian testing" {
		t.Fatalf("unexpected desktop heartbeat metadata: %+v", hbs[0])
	}

	// QueryProfileHealth must also return the multi-day prior shutdown heartbeat for assigned desktop devices.
	if err := store.UpsertProfile(ctx, "p-desk", "Alex Desktop Profile", shutdownTs); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "pc-linux-alex", "p-desk"); err != nil {
		t.Fatalf("AssignDeviceProfile: %v", err)
	}
	phbs, _, err := store.QueryProfileHealth(ctx, "p-desk", winStart, winEnd)
	if err != nil {
		t.Fatalf("QueryProfileHealth: %v", err)
	}
	if len(phbs) != 1 {
		t.Fatalf("expected 1 prior profile shutdown heartbeat, got %d", len(phbs))
	}
	if phbs[0].DeviceID != "pc-linux-alex" || phbs[0].Source != "shutdown" || phbs[0].DeviceClass != "desktop" || phbs[0].Platform != "linux" || phbs[0].OSVersion != "Debian testing" {
		t.Fatalf("unexpected profile desktop heartbeat metadata: %+v", phbs[0])
	}

	devs, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devs) != 1 || devs[0].DeviceClass != "desktop" || devs[0].Platform != "linux" {
		t.Fatalf("unexpected DeviceSummary desktop fields: %+v", devs)
	}
}

func TestSetDeviceIrregularCheckins(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	now := int64(1_700_000_000_000)

	if err := store.SetDeviceIrregularCheckins(ctx, "missing-dev", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing device, got %v", err)
	}

	batch := model.ReportBatch{
		BatchID:     "batch-boox-1",
		DeviceID:    "boox-gocolor7",
		DeviceLabel: "Boox GoColor7_2",
		SentAtMs:    now,
	}
	if _, err := store.SaveBatch(ctx, batch, "kid-boox", now); err != nil {
		t.Fatalf("SaveBatch: %v", err)
	}
	if err := store.UpsertProfile(ctx, "alex", "Alex", now); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	if err := store.AssignDeviceProfile(ctx, "boox-gocolor7", "alex"); err != nil {
		t.Fatalf("AssignDeviceProfile: %v", err)
	}

	// Default must expect regular check-ins (false).
	devs, err := store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devs) != 1 || devs[0].IrregularCheckins {
		t.Fatalf("expected IrregularCheckins=false by default, got %+v", devs)
	}

	if err := store.SetDeviceIrregularCheckins(ctx, "boox-gocolor7", true); err != nil {
		t.Fatalf("SetDeviceIrregularCheckins(true): %v", err)
	}
	devs, err = store.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices after enable: %v", err)
	}
	if len(devs) != 1 || !devs[0].IrregularCheckins {
		t.Fatalf("expected IrregularCheckins=true, got %+v", devs)
	}

	td, err := store.QueryDeviceTimelineData(ctx, "boox-gocolor7", now-3600_000, now+3600_000)
	if err != nil {
		t.Fatalf("QueryDeviceTimelineData: %v", err)
	}
	if len(td.IrregularDeviceIDs) != 1 || td.IrregularDeviceIDs[0] != "boox-gocolor7" {
		t.Fatalf("Device TimelineData.IrregularDeviceIDs = %v, want [boox-gocolor7]", td.IrregularDeviceIDs)
	}

	ptd, err := store.QueryProfileTimelineData(ctx, "alex", now-3600_000, now+3600_000)
	if err != nil {
		t.Fatalf("QueryProfileTimelineData: %v", err)
	}
	if len(ptd.IrregularDeviceIDs) != 1 || ptd.IrregularDeviceIDs[0] != "boox-gocolor7" {
		t.Fatalf("Profile TimelineData.IrregularDeviceIDs = %v, want [boox-gocolor7]", ptd.IrregularDeviceIDs)
	}

	if err := store.SetDeviceIrregularCheckins(ctx, "boox-gocolor7", false); err != nil {
		t.Fatalf("SetDeviceIrregularCheckins(false): %v", err)
	}
	td, err = store.QueryDeviceTimelineData(ctx, "boox-gocolor7", now-3600_000, now+3600_000)
	if err != nil {
		t.Fatalf("QueryDeviceTimelineData after disable: %v", err)
	}
	if len(td.IrregularDeviceIDs) != 0 {
		t.Fatalf("expected empty IrregularDeviceIDs after disable, got %v", td.IrregularDeviceIDs)
	}
}

func TestQueryDevicesTimelineDataCombinesSelectedDevicesOnly(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	base := int64(1700000000000)

	saveOne := func(devID, pkg, label string, startOffset, endOffset int64) {
		t.Helper()
		_, err := store.SaveBatch(ctx, model.ReportBatch{
			BatchID:     "b-" + devID,
			DeviceID:    devID,
			DeviceLabel: devID,
			SentAtMs:    base + endOffset,
			AppSessions: []model.AppSession{
				{
					ID:          "s-" + devID,
					PackageName: pkg,
					AppLabel:    label,
					StartMs:     base + startOffset,
					EndMs:       base + endOffset,
					Category:    "foreground",
				},
			},
			Heartbeat: &model.Heartbeat{
				TimestampMs:               base + endOffset,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				AppVersion:                "1.0",
				DeviceModel:               "Test",
				ReportIntervalMinutes:     15,
			},
		}, devID+"-cn", base+endOffset)
		if err != nil {
			t.Fatalf("SaveBatch(%s): %v", devID, err)
		}
	}

	saveOne("dev-a", "com.alpha", "Alpha", 0, 120_000)
	saveOne("dev-b", "com.beta", "Beta", 120_000, 300_000)
	saveOne("dev-c", "com.gamma", "Gamma", 0, 600_000)

	if err := store.SetDeviceIrregularCheckins(ctx, "dev-b", true); err != nil {
		t.Fatalf("SetDeviceIrregularCheckins: %v", err)
	}

	// Duplicate IDs should be deduplicated and dev-c excluded.
	td, err := store.QueryDevicesTimelineData(ctx, []string{"dev-a", "dev-b", "dev-a"}, base, base+600_000)
	if err != nil {
		t.Fatalf("QueryDevicesTimelineData: %v", err)
	}
	if len(td.DeviceIDs) != 2 || td.DeviceIDs[0] != "dev-a" || td.DeviceIDs[1] != "dev-b" {
		t.Fatalf("DeviceIDs = %v, want [dev-a dev-b]", td.DeviceIDs)
	}
	if len(td.IrregularDeviceIDs) != 1 || td.IrregularDeviceIDs[0] != "dev-b" {
		t.Fatalf("IrregularDeviceIDs = %v, want [dev-b]", td.IrregularDeviceIDs)
	}
	if len(td.AppSessions) != 2 {
		t.Fatalf("AppSessions len = %d, want 2 (dev-a and dev-b only)", len(td.AppSessions))
	}
	if len(td.Heartbeats) != 2 {
		t.Fatalf("Heartbeats len = %d, want 2", len(td.Heartbeats))
	}

	// Empty list returns empty TimelineData without error.
	emptyTD, err := store.QueryDevicesTimelineData(ctx, nil, base, base+600_000)
	if err != nil {
		t.Fatalf("QueryDevicesTimelineData(nil): %v", err)
	}
	if len(emptyTD.DeviceIDs) != 0 || len(emptyTD.AppSessions) != 0 {
		t.Fatalf("expected empty TimelineData, got %+v", emptyTD)
	}
}

func TestSaveBatchRecordsReportCheckin(t *testing.T) {
	store, err := OpenSQLite(filepath.Join(t.TempDir(), "report_checkin.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	ctx := context.Background()
	base := int64(1700000000000)

	// Unsigned SaveBatch records a "report" check-in for both new batches and duplicate retries.
	b1 := sampleBatch("dev-unsigned", "batch-u1", base)
	inserted, err := store.SaveBatch(ctx, b1, "cn-u", base+1000)
	if err != nil || !inserted {
		t.Fatalf("SaveBatch initial: inserted=%v err=%v", inserted, err)
	}
	inserted, err = store.SaveBatch(ctx, b1, "cn-u", base+2000)
	if err != nil || inserted {
		t.Fatalf("SaveBatch duplicate: inserted=%v err=%v", inserted, err)
	}
	_, checkins, err := store.QueryHealth(ctx, "dev-unsigned", base, base+10000)
	if err != nil {
		t.Fatalf("QueryHealth unsigned: %v", err)
	}
	if len(checkins) != 2 {
		t.Fatalf("unsigned checkins = %+v, want 2 rows", checkins)
	}
	if checkins[0].Endpoint != "report" || checkins[0].ReceivedAtMs != base+1000 ||
		checkins[1].Endpoint != "report" || checkins[1].ReceivedAtMs != base+2000 {
		t.Fatalf("unexpected unsigned checkins: %+v", checkins)
	}

	// Signed SaveSignedBatch records a "report" check-in for both new batches and duplicate retries.
	if err := store.CreatePairingToken(ctx, "tok-hash-rpt", "dev-signed", base, base+60000); err != nil {
		t.Fatalf("CreatePairingToken: %v", err)
	}
	if err := store.CompletePairing(ctx, "tok-hash-rpt", "dev-signed", "Signed Phone", "cn-s", []byte("spki"), "fp", true, "", base); err != nil {
		t.Fatalf("CompletePairing: %v", err)
	}
	b2 := sampleBatch("dev-signed", "batch-s1", base)
	inserted, err = store.SaveSignedBatch(ctx, b2, "cn-s", base+3000, 1)
	if err != nil || !inserted {
		t.Fatalf("SaveSignedBatch initial: inserted=%v err=%v", inserted, err)
	}
	inserted, err = store.SaveSignedBatch(ctx, b2, "cn-s", base+4000, 2)
	if err != nil || inserted {
		t.Fatalf("SaveSignedBatch duplicate: inserted=%v err=%v", inserted, err)
	}
	_, signedCheckins, err := store.QueryHealth(ctx, "dev-signed", base, base+10000)
	if err != nil {
		t.Fatalf("QueryHealth signed: %v", err)
	}
	if len(signedCheckins) != 2 {
		t.Fatalf("signed checkins = %+v, want 2 rows", signedCheckins)
	}
	if signedCheckins[0].Endpoint != "report" || signedCheckins[0].ReceivedAtMs != base+3000 ||
		signedCheckins[1].Endpoint != "report" || signedCheckins[1].ReceivedAtMs != base+4000 {
		t.Fatalf("unexpected signed checkins: %+v", signedCheckins)
	}
}

func TestResolveDeviceByCertCNAmbiguous(t *testing.T) {
	store, err := OpenSQLite(filepath.Join(t.TempDir(), "ambiguous_cn.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	ctx := context.Background()
	base := int64(1700000000000)
	if _, err := store.SaveBatch(ctx, sampleBatch("dev-a", "b-a", base), "shared-cn", base+1000); err != nil {
		t.Fatalf("SaveBatch dev-a: %v", err)
	}
	resolved, err := store.ResolveDeviceByCertCN(ctx, "shared-cn")
	if err != nil || resolved != "dev-a" {
		t.Fatalf("ResolveDeviceByCertCN single: resolved=%q err=%v", resolved, err)
	}

	if _, err := store.SaveBatch(ctx, sampleBatch("dev-b", "b-b", base), "shared-cn", base+2000); err != nil {
		t.Fatalf("SaveBatch dev-b: %v", err)
	}
	if _, err := store.ResolveDeviceByCertCN(ctx, "shared-cn"); !errors.Is(err, ErrAmbiguousDevice) {
		t.Fatalf("ResolveDeviceByCertCN ambiguous: got %v, want ErrAmbiguousDevice", err)
	}
}

func TestDeviceReportIntervalAndMetadataPersistence(t *testing.T) {
	store, err := OpenSQLite(filepath.Join(t.TempDir(), "device_settings.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()

	ctx := context.Background()
	base := int64(1700000000000)

	if err := store.SetDeviceReportInterval(ctx, "missing", 5); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetDeviceReportInterval missing = %v, want ErrNotFound", err)
	}
	if _, err := store.GetDeviceReportInterval(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetDeviceReportInterval missing = %v, want ErrNotFound", err)
	}

	b := sampleBatch("linux-1", "batch-linux-1", base)
	b.Heartbeat = &model.Heartbeat{
		TimestampMs:           base + 1000,
		UsageAccessGranted:    true,
		AppVersion:            "2026.12.24_1200-abc1234",
		ReportIntervalMinutes: 1,
		Platform:              "linux",
		DeviceClass:           "desktop",
		Source:                "boot",
	}
	if _, err := store.SaveBatch(ctx, b, "cn-linux", base+2000); err != nil {
		t.Fatalf("SaveBatch: %v", err)
	}

	plat, cls, err := store.GetDevicePlatform(ctx, "linux-1")
	if err != nil || plat != "linux" || cls != "desktop" {
		t.Fatalf("GetDevicePlatform = (%q, %q, %v), want (linux, desktop, nil)", plat, cls, err)
	}

	if err := store.SetDeviceReportInterval(ctx, "linux-1", 2); err != nil {
		t.Fatalf("SetDeviceReportInterval: %v", err)
	}
	gotInterval, err := store.GetDeviceReportInterval(ctx, "linux-1")
	if err != nil || gotInterval != 2 {
		t.Fatalf("GetDeviceReportInterval = (%d, %v), want (2, nil)", gotInterval, err)
	}

	devs, err := store.ListDevices(ctx)
	if err != nil || len(devs) != 1 {
		t.Fatalf("ListDevices = (%+v, %v), want 1 device", devs, err)
	}
	if devs[0].AppVersion != "2026.12.24_1200-abc1234" || devs[0].Platform != "linux" || devs[0].DeviceClass != "desktop" || devs[0].ReportIntervalMinutes != 2 {
		t.Fatalf("unexpected device summary: %+v", devs[0])
	}

	if err := store.UpdateDeviceMetadata(ctx, "linux-1", "2026.12.24_1500-def5678", "", "", base+250000); err != nil {
		t.Fatalf("UpdateDeviceMetadata: %v", err)
	}
	// The latest heartbeat still has the older version. A newer heartbeat updates it.
	b2 := sampleBatch("linux-1", "batch-linux-2", base+300000)
	b2.AppSessions = nil
	b2.PipSessions = nil
	b2.MediaSessions = nil
	b2.Heartbeat = &model.Heartbeat{
		TimestampMs:           base + 301000,
		UsageAccessGranted:    true,
		AppVersion:            "2026.12.24_1500-def5678",
		ReportIntervalMinutes: 2,
		Platform:              "linux",
		DeviceClass:           "desktop",
		Source:                "periodic",
	}
	if _, err := store.SaveBatch(ctx, b2, "cn-linux", base+302000); err != nil {
		t.Fatalf("SaveBatch b2: %v", err)
	}
	devs, err = store.ListDevices(ctx)
	if err != nil || len(devs) != 1 || devs[0].AppVersion != "2026.12.24_1500-def5678" {
		t.Fatalf("ListDevices after version update = %+v err=%v", devs, err)
	}
}

func TestSQLiteStorePing(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLite(":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite(:memory:) failed: %v", err)
	}

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("Ping on live database failed: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if err := store.Ping(ctx); err == nil {
		t.Fatalf("Ping on closed database returned nil, want error")
	}
}

func TestRecordSignedRejection(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	base := int64(1700000000000)

	// Unpaired or unknown device returns ErrNotFound and inserts no tamper events.
	err := store.RecordSignedRejection(ctx, "unknown-dev", 1, "backdated_report", "too old", []string{"alert-1"}, base)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("RecordSignedRejection(unknown) = %v, want ErrNotFound", err)
	}
	events, err := store.ListTamperEvents(ctx, 10)
	if err != nil {
		t.Fatalf("ListTamperEvents: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected 0 tamper events after ErrNotFound, got %d", len(events))
	}

	// Pair a device so it has a device_keys row starting at last_seq = 0.
	if err := store.CreatePairingToken(ctx, "tok-rej", "dev-rej", base, base+60000); err != nil {
		t.Fatalf("CreatePairingToken: %v", err)
	}
	if err := store.CompletePairing(ctx, "tok-rej", "dev-rej", "Device Rej", "cn-rej", []byte("spki"), "fp-rej", true, "", base+100); err != nil {
		t.Fatalf("CompletePairing: %v", err)
	}

	// Happy path advances last_seq and inserts both integrity alerts and the rejection event.
	if err := store.RecordSignedRejection(
		ctx,
		"dev-rej",
		5,
		"backdated_report",
		"batch predates last point",
		[]string{"  integrity alert A  ", "integrity alert B"},
		base+200,
	); err != nil {
		t.Fatalf("RecordSignedRejection happy path failed: %v", err)
	}

	keyRec, err := store.GetDeviceKey(ctx, "dev-rej")
	if err != nil {
		t.Fatalf("GetDeviceKey: %v", err)
	}
	if keyRec.LastSeq != 5 {
		t.Fatalf("LastSeq = %d, want 5", keyRec.LastSeq)
	}

	events, err = store.ListTamperEvents(ctx, 10)
	if err != nil {
		t.Fatalf("ListTamperEvents: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 tamper events, got %d: %+v", len(events), events)
	}

	// Replay (seq == 5), rollback (seq == 4), and zero (seq == 0) must return ErrSequenceReplay and roll back.
	for _, badSeq := range []uint64{0, 4, 5, uint64(math.MaxInt64) + 1} {
		err := store.RecordSignedRejection(ctx, "dev-rej", badSeq, "backdated_report", "replayed", []string{"should-not-persist"}, base+300)
		if !errors.Is(err, ErrSequenceReplay) {
			t.Fatalf("RecordSignedRejection(seq=%d) = %v, want ErrSequenceReplay", badSeq, err)
		}
	}

	keyRec, err = store.GetDeviceKey(ctx, "dev-rej")
	if err != nil {
		t.Fatalf("GetDeviceKey after replay: %v", err)
	}
	if keyRec.LastSeq != 5 {
		t.Fatalf("LastSeq after replay = %d, want 5", keyRec.LastSeq)
	}
	events, err = store.ListTamperEvents(ctx, 10)
	if err != nil {
		t.Fatalf("ListTamperEvents after replay: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected tamper event count to remain 3 after replay rollback, got %d", len(events))
	}
}

func TestVersionRollbackRecordsTamperEvent(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	base := int64(1700000000000)

	// Initial report at 2026.12.28_1200-bbbbbbb.
	b1 := sampleBatch("dev-ver", "b-ver-1", base)
	b1.AppSessions = nil
	b1.PipSessions = nil
	b1.MediaSessions = nil
	b1.Heartbeat = &model.Heartbeat{
		TimestampMs:        base + 1000,
		UsageAccessGranted: true,
		AppVersion:         "2026.12.28_1200-bbbbbbb",
		Source:             "periodic",
	}
	if _, err := store.SaveBatch(ctx, b1, "cn-ver", base+2000); err != nil {
		t.Fatalf("SaveBatch b1: %v", err)
	}

	// Same commit built slightly earlier must not alert.
	b2 := sampleBatch("dev-ver", "b-ver-2", base+60000)
	b2.AppSessions = nil
	b2.PipSessions = nil
	b2.MediaSessions = nil
	b2.Heartbeat = &model.Heartbeat{
		TimestampMs:        base + 61000,
		UsageAccessGranted: true,
		AppVersion:         "2026.12.28_1158-bbbbbbb",
		Source:             "periodic",
	}
	if _, err := store.SaveBatch(ctx, b2, "cn-ver", base+62000); err != nil {
		t.Fatalf("SaveBatch b2: %v", err)
	}
	events, err := store.ListTamperEventsFiltered(ctx, "dev-ver", "version_rollback", 10)
	if err != nil || len(events) != 0 {
		t.Fatalf("expected 0 version_rollback events for same commit, got %+v err=%v", events, err)
	}

	// Report rollback to older version records one version_rollback tamper event.
	b3 := sampleBatch("dev-ver", "b-ver-3", base+120000)
	b3.AppSessions = nil
	b3.PipSessions = nil
	b3.MediaSessions = nil
	b3.Heartbeat = &model.Heartbeat{
		TimestampMs:        base + 121000,
		UsageAccessGranted: true,
		AppVersion:         "2026.12.20_0900-aaaaaaa",
		Source:             "periodic",
	}
	if _, err := store.SaveBatch(ctx, b3, "cn-ver", base+122000); err != nil {
		t.Fatalf("SaveBatch b3: %v", err)
	}
	events, err = store.ListTamperEventsFiltered(ctx, "dev-ver", "version_rollback", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("expected 1 version_rollback event after report rollback, got %+v err=%v", events, err)
	}
	if !strings.Contains(events[0].Details, "2026.12.28_1158-bbbbbbb") || !strings.Contains(events[0].Details, "2026.12.20_0900-aaaaaaa") {
		t.Fatalf("unexpected version_rollback details: %q", events[0].Details)
	}

	// Repeating the same older version must not spam duplicate alerts.
	b4 := sampleBatch("dev-ver", "b-ver-4", base+180000)
	b4.AppSessions = nil
	b4.PipSessions = nil
	b4.MediaSessions = nil
	b4.Heartbeat = &model.Heartbeat{
		TimestampMs:        base + 181000,
		UsageAccessGranted: true,
		AppVersion:         "2026.12.20_0900-aaaaaaa",
		Source:             "periodic",
	}
	if _, err := store.SaveBatch(ctx, b4, "cn-ver", base+182000); err != nil {
		t.Fatalf("SaveBatch b4: %v", err)
	}
	events, err = store.ListTamperEventsFiltered(ctx, "dev-ver", "version_rollback", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("expected 1 version_rollback event after repeat, got %+v err=%v", events, err)
	}

	// Rollback via UpdateDeviceMetadata (ping/pair path) also records version_rollback.
	if err := store.UpdateDeviceMetadata(ctx, "dev-ver", "2026.12.15_0800-9999999", "", "", base+240000); err != nil {
		t.Fatalf("UpdateDeviceMetadata rollback: %v", err)
	}
	events, err = store.ListTamperEventsFiltered(ctx, "dev-ver", "version_rollback", 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("expected 2 version_rollback events after ping rollback, got %+v err=%v", events, err)
	}
}

func TestUnparseableVersionPreservesRollbackBaseline(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	base := int64(1700000000000)

	readStoredAppVersion := func(t *testing.T, deviceID string) string {
		t.Helper()
		var got string
		if err := store.db.QueryRowContext(
			ctx,
			`SELECT app_version FROM devices WHERE device_id = ?`,
			deviceID,
		).Scan(&got); err != nil {
			t.Fatalf("query devices.app_version for %s: %v", deviceID, err)
		}
		return got
	}

	const baseline = "2026.12.28_1200-2222222"
	const older = "2026.12.20_0900-1111111"

	cases := []struct {
		name        string
		deviceID    string
		unparseable string
		viaMetadata bool
	}{
		{name: "save batch dev", deviceID: "dev-unp-batch-dev", unparseable: "dev", viaMetadata: false},
		{name: "save batch test", deviceID: "dev-unp-batch-test", unparseable: "0.0.0-test", viaMetadata: false},
		{name: "metadata dev", deviceID: "dev-unp-meta-dev", unparseable: "dev", viaMetadata: true},
		{name: "metadata test", deviceID: "dev-unp-meta-test", unparseable: "0.0.0-test", viaMetadata: true},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			initBatch := sampleBatch(tc.deviceID, fmt.Sprintf("b-init-%d", i), base)
			initBatch.AppSessions = nil
			initBatch.PipSessions = nil
			initBatch.MediaSessions = nil
			initBatch.Heartbeat = &model.Heartbeat{
				TimestampMs:        base + 1000,
				UsageAccessGranted: true,
				AppVersion:         baseline,
				Source:             "periodic",
			}
			if _, err := store.SaveBatch(ctx, initBatch, "cn-"+tc.deviceID, base+2000); err != nil {
				t.Fatalf("SaveBatch init: %v", err)
			}

			sendVersion := func(step string, ts int64, ver string) {
				if tc.viaMetadata {
					if err := store.UpdateDeviceMetadata(ctx, tc.deviceID, ver, "", "", ts); err != nil {
						t.Fatalf("UpdateDeviceMetadata(%s): %v", step, err)
					}
					return
				}
				b := sampleBatch(tc.deviceID, fmt.Sprintf("b-%s-%d", step, i), ts)
				b.AppSessions = nil
				b.PipSessions = nil
				b.MediaSessions = nil
				b.Heartbeat = &model.Heartbeat{
					TimestampMs:        ts + 1000,
					UsageAccessGranted: true,
					AppVersion:         ver,
					Source:             "periodic",
				}
				if _, err := store.SaveBatch(ctx, b, "cn-"+tc.deviceID, ts+2000); err != nil {
					t.Fatalf("SaveBatch(%s): %v", step, err)
				}
			}

			sendVersion("unparseable", base+60000, tc.unparseable)

			if got := readStoredAppVersion(t, tc.deviceID); got != baseline {
				t.Fatalf("devices.app_version = %q after %q, want preserved baseline %q", got, tc.unparseable, baseline)
			}
			events, err := store.ListTamperEventsFiltered(ctx, tc.deviceID, "version_rollback", 10)
			if err != nil {
				t.Fatalf("ListTamperEventsFiltered after unparseable: %v", err)
			}
			if len(events) != 1 {
				t.Fatalf("expected 1 version_rollback event after unparseable version, got %+v", events)
			}
			if !strings.Contains(events[0].Details, tc.unparseable) || !strings.Contains(events[0].Details, baseline) {
				t.Fatalf("unexpected unparseable rollback details: %q", events[0].Details)
			}

			sendVersion("older", base+120000, older)

			if got := readStoredAppVersion(t, tc.deviceID); got != older {
				t.Fatalf("devices.app_version = %q after %q, want %q", got, older, older)
			}
			events, err = store.ListTamperEventsFiltered(ctx, tc.deviceID, "version_rollback", 10)
			if err != nil {
				t.Fatalf("ListTamperEventsFiltered after older: %v", err)
			}
			if len(events) != 2 {
				t.Fatalf("expected 2 version_rollback events after subsequent older version, got %+v", events)
			}
			if !strings.Contains(events[0].Details, baseline) || !strings.Contains(events[0].Details, older) {
				t.Fatalf("unexpected subsequent rollback details: %q", events[0].Details)
			}
		})
	}

	// Upgrading from an initial unparseable version to a parseable baseline must not alert.
	bInitUnp := sampleBatch("dev-unp-initial", "b-unp-0", base)
	bInitUnp.AppSessions = nil
	bInitUnp.PipSessions = nil
	bInitUnp.MediaSessions = nil
	bInitUnp.Heartbeat = &model.Heartbeat{
		TimestampMs:        base + 1000,
		UsageAccessGranted: true,
		AppVersion:         "dev",
		Source:             "periodic",
	}
	if _, err := store.SaveBatch(ctx, bInitUnp, "cn-unp-init", base+2000); err != nil {
		t.Fatalf("SaveBatch initial unparseable: %v", err)
	}
	if err := store.UpdateDeviceMetadata(ctx, "dev-unp-initial", baseline, "", "", base+60000); err != nil {
		t.Fatalf("UpdateDeviceMetadata upgrade from unparseable: %v", err)
	}
	if got := readStoredAppVersion(t, "dev-unp-initial"); got != baseline {
		t.Fatalf("devices.app_version = %q after upgrade, want %q", got, baseline)
	}
	events, err := store.ListTamperEventsFiltered(ctx, "dev-unp-initial", "version_rollback", 10)
	if err != nil || len(events) != 0 {
		t.Fatalf("expected 0 version_rollback events when upgrading from unparseable, got %+v err=%v", events, err)
	}
}
