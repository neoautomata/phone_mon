package store

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"phone_mon/desktop/internal/clock"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/wire"
)

func TestStoreSealDetectsTamperingAndQueriesLocalActivity(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "agent.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("st.Close: %v", err)
		}
	}()

	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}

	const nowMs int64 = 1700000000000
	snap := tracker.Snapshot{
		AppSessions: []wire.AppSession{
			{ID: "scr-1", PackageName: "system.screen_on", AppLabel: "Screen On", StartMs: nowMs - 600_000, EndMs: nowMs, Category: "screen_on"},
			{ID: "fg-1", PackageName: "org.mozilla.firefox", AppLabel: "Firefox", StartMs: nowMs - 600_000, EndMs: nowMs, Category: "foreground"},
		},
	}
	hb := &wire.Heartbeat{
		TimestampMs: nowMs,
		DeviceClass: "desktop",
		Platform:    "linux",
		Source:      "periodic",
	}

	if err := st.AppendTelemetry(ctx, "pc-linux-alex", snap, hb, nil, signer, nowMs); err != nil {
		t.Fatalf("AppendTelemetry: %v", err)
	}

	pending, maxID, err := st.LoadPending(ctx, "pc-linux-alex", signer)
	if err != nil {
		t.Fatalf("LoadPending: %v", err)
	}
	if pending.SealViolated || len(pending.AppSessions) != 2 || len(pending.Heartbeats) != 1 || maxID <= 0 {
		t.Fatalf("unexpected pending batch: %+v maxID=%d", pending, maxID)
	}

	// Simulate offline SQLite tampering by deleting a pending row directly.
	if _, err := st.db.ExecContext(ctx, `DELETE FROM pending_rows WHERE row_key = 'fg-1'`); err != nil {
		t.Fatalf("tamper delete: %v", err)
	}
	tampered, _, err := st.LoadPending(ctx, "pc-linux-alex", signer)
	if err != nil {
		t.Fatalf("LoadPending after tamper: %v", err)
	}
	if !tampered.SealViolated || len(tampered.Alerts) == 0 {
		t.Fatalf("expected SealViolated=true after offline DB edit, got %+v", tampered)
	}

	// Local 7-day activity view returns totals without exposing tamper events.
	act, err := st.QueryLocalActivity7d(ctx, "pc-linux-alex", nowMs)
	if err != nil {
		t.Fatalf("QueryLocalActivity7d: %v", err)
	}
	if act.TotalScreenOnMs != 600_000 || act.TotalForegroundMs != 600_000 || len(act.AppTotals) != 1 {
		t.Fatalf("unexpected local activity summary: %+v", act)
	}

	// Clock baseline round-trip and monotonic sequence.
	bl := clock.Baseline{WallMs: nowMs, BootMs: 50_000, BootID: "boot-1"}
	if err := st.SaveClockBaseline(ctx, "pc-linux-alex", bl); err != nil {
		t.Fatalf("SaveClockBaseline: %v", err)
	}
	gotBL, err := st.LoadClockBaseline(ctx, "pc-linux-alex")
	if err != nil || gotBL != bl {
		t.Fatalf("LoadClockBaseline = (%+v, %v), want %+v", gotBL, err, bl)
	}
	s1, err := st.NextSeq(ctx, "pc-linux-alex")
	if err != nil || s1 != 1 {
		t.Fatalf("NextSeq 1 = (%d, %v)", s1, err)
	}
	s2, err := st.NextSeq(ctx, "pc-linux-alex")
	if err != nil || s2 != 2 {
		t.Fatalf("NextSeq 2 = (%d, %v)", s2, err)
	}
}

func TestStoreAckPendingUpToAndCorruptRowAlert(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("st.Close: %v", err)
		}
	}()

	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}

	const nowMs int64 = 1700000000000
	snap1 := tracker.Snapshot{
		AppSessions: []wire.AppSession{
			{ID: "fg-1", PackageName: "org.mozilla.firefox", AppLabel: "Firefox", StartMs: nowMs - 60_000, EndMs: nowMs, Category: "foreground"},
		},
	}
	if err := st.AppendTelemetry(ctx, "dev-1", snap1, nil, nil, signer, nowMs); err != nil {
		t.Fatalf("AppendTelemetry 1: %v", err)
	}
	_, firstMaxID, err := st.LoadPending(ctx, "dev-1", signer)
	if err != nil || firstMaxID <= 0 {
		t.Fatalf("LoadPending 1 = (maxID=%d, err=%v)", firstMaxID, err)
	}

	snap2 := tracker.Snapshot{
		AppSessions: []wire.AppSession{
			{ID: "fg-2", PackageName: "org.mozilla.firefox", AppLabel: "Firefox", StartMs: nowMs, EndMs: nowMs + 60_000, Category: "foreground"},
		},
	}
	if err := st.AppendTelemetry(ctx, "dev-1", snap2, nil, nil, signer, nowMs+60_000); err != nil {
		t.Fatalf("AppendTelemetry 2: %v", err)
	}

	if err := st.AckPendingUpTo(ctx, "dev-1", firstMaxID, signer); err != nil {
		t.Fatalf("AckPendingUpTo: %v", err)
	}
	remaining, _, err := st.LoadPending(ctx, "dev-1", signer)
	if err != nil {
		t.Fatalf("LoadPending after ack: %v", err)
	}
	if remaining.SealViolated || len(remaining.AppSessions) != 1 || remaining.AppSessions[0].ID != "fg-2" {
		t.Fatalf("unexpected remaining batch after ack: %+v", remaining)
	}

	// Corrupt a pending row payload to verify LoadPending emits pending_row_corrupt:app.
	if _, err := st.db.ExecContext(ctx, `UPDATE pending_rows SET payload_json = '{bad-json' WHERE row_key = 'fg-2'`); err != nil {
		t.Fatalf("corrupt row: %v", err)
	}
	corruptBatch, _, err := st.LoadPending(ctx, "dev-1", nil)
	if err != nil {
		t.Fatalf("LoadPending corrupt: %v", err)
	}
	if !slices.Contains(corruptBatch.Alerts, "pending_row_corrupt:app") {
		t.Fatalf("expected pending_row_corrupt:app alert, got %v", corruptBatch.Alerts)
	}
}

func TestStoreOpenRejectsSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.db")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatalf("WriteFile target: %v", err)
	}
	link := filepath.Join(dir, "link.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("Symlink db: %v", err)
	}
	if st, err := Open(link); err == nil {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("st.Close: %v", closeErr)
		}
		t.Fatalf("expected Open to reject symlink db path")
	}

	// Also reject a symlinked WAL sidecar.
	dbPath := filepath.Join(dir, "waltest.db")
	walTarget := filepath.Join(dir, "real.wal")
	if err := os.WriteFile(walTarget, nil, 0o600); err != nil {
		t.Fatalf("WriteFile walTarget: %v", err)
	}
	if err := os.Symlink(walTarget, dbPath+"-wal"); err != nil {
		t.Fatalf("Symlink wal: %v", err)
	}
	if st, err := Open(dbPath); err == nil {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("st.Close: %v", closeErr)
		}
		t.Fatalf("expected Open to reject symlinked WAL sidecar")
	}
}

func TestStoreLoadAndSaveReportInterval(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("st.Close: %v", err)
		}
	}()

	got, err := st.LoadReportInterval(ctx, "dev-1")
	if err != nil || got != 0 {
		t.Fatalf("LoadReportInterval unset = (%d, %v), want (0, nil)", got, err)
	}
	if err := st.SaveReportInterval(ctx, "dev-1", 5); err != nil {
		t.Fatalf("SaveReportInterval 5: %v", err)
	}
	got, err = st.LoadReportInterval(ctx, "dev-1")
	if err != nil || got != 5 {
		t.Fatalf("LoadReportInterval after save 5 = (%d, %v), want (5, nil)", got, err)
	}
	if err := st.SaveReportInterval(ctx, "dev-1", 30); err != nil {
		t.Fatalf("SaveReportInterval 30: %v", err)
	}
	got, err = st.LoadReportInterval(ctx, "dev-1")
	if err != nil || got != 30 {
		t.Fatalf("LoadReportInterval after update 30 = (%d, %v), want (30, nil)", got, err)
	}
}
