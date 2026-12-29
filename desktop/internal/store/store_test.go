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

func TestStoreSealRejectsZeroedSealSeqWithStateOrPendingRows(t *testing.T) {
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

	// Fresh device with no state and no rows passes seal verification.
	emptyBatch, _, err := st.LoadPending(ctx, "dev-seal", signer)
	if err != nil {
		t.Fatalf("LoadPending empty: %v", err)
	}
	if emptyBatch.SealViolated {
		t.Fatalf("expected valid seal for brand-new empty device")
	}

	const nowMs int64 = 1_760_000_000_000
	snap := tracker.Snapshot{
		AppSessions: []wire.AppSession{
			{ID: "app-1", PackageName: "org.mozilla.firefox", AppLabel: "Firefox", StartMs: nowMs - 10_000, EndMs: nowMs, Category: "foreground"},
		},
	}
	if err := st.AppendTelemetry(ctx, "dev-seal", snap, nil, nil, signer, nowMs); err != nil {
		t.Fatalf("AppendTelemetry: %v", err)
	}

	// Tamper case 1: reset seal_seq = 0 while pending rows exist (last_seq is still 0).
	if _, err := st.db.ExecContext(ctx, `UPDATE device_state SET seal_seq = 0, seal_digest = '', seal_sig_b64 = '' WHERE device_id = 'dev-seal'`); err != nil {
		t.Fatalf("tamper seal_seq with pending rows: %v", err)
	}
	tamperedPending, _, err := st.LoadPending(ctx, "dev-seal", signer)
	if err != nil {
		t.Fatalf("LoadPending tampered pending: %v", err)
	}
	if !tamperedPending.SealViolated || !slices.Contains(tamperedPending.Alerts, "db_integrity_seal_mismatch") {
		t.Fatalf("expected seal violation when seal_seq=0 with pending rows, got %+v", tamperedPending)
	}

	// Tamper case 2: clear pending rows, advance last_seq > 0, and reset seal_seq = 0.
	if _, err := st.db.ExecContext(ctx, `DELETE FROM pending_rows WHERE device_id = 'dev-seal'`); err != nil {
		t.Fatalf("delete pending_rows: %v", err)
	}
	if _, err := st.NextSeq(ctx, "dev-seal"); err != nil {
		t.Fatalf("NextSeq: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE device_state SET seal_seq = 0, seal_digest = '', seal_sig_b64 = '' WHERE device_id = 'dev-seal'`); err != nil {
		t.Fatalf("tamper seal_seq with last_seq>0: %v", err)
	}
	tamperedSeq, _, err := st.LoadPending(ctx, "dev-seal", signer)
	if err != nil {
		t.Fatalf("LoadPending tampered seq: %v", err)
	}
	if !tamperedSeq.SealViolated || !slices.Contains(tamperedSeq.Alerts, "db_integrity_seal_mismatch") {
		t.Fatalf("expected seal violation when seal_seq=0 with last_seq>0, got %+v", tamperedSeq)
	}
}

func TestStoreLoadPendingByHeldChunksAndPendingRetentionCap(t *testing.T) {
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

	// Insert 505 fresh rows so LoadPendingByHeld chunks at defaultMaxBatchRows (500).
	const nowMs int64 = 1_760_000_000_000
	sessions := make([]wire.AppSession, 0, 505)
	for i := 0; i < 505; i++ {
		ts := nowMs - int64(505-i)*1000
		sessions = append(sessions, wire.AppSession{
			ID:          "sess-" + string(rune('a'+(i/26)%26)) + "-" + string(rune('a'+i%26)) + "-" + string(rune('0'+i/100)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10)),
			PackageName: "org.example.app",
			AppLabel:    "Example",
			StartMs:     ts - 500,
			EndMs:       ts,
			Category:    "foreground",
		})
	}
	if err := st.AppendTelemetry(ctx, "dev-chunk", tracker.Snapshot{AppSessions: sessions}, nil, nil, signer, nowMs); err != nil {
		t.Fatalf("AppendTelemetry 505: %v", err)
	}

	chunk1, maxID1, err := st.LoadPendingByHeld(ctx, "dev-chunk", false, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld chunk1: %v", err)
	}
	if len(chunk1.AllRowIDs) != defaultMaxBatchRows || !chunk1.HasMore || maxID1 <= 0 {
		t.Fatalf("chunk1 = (len=%d HasMore=%v maxID=%d), want (%d, true, >0)", len(chunk1.AllRowIDs), chunk1.HasMore, maxID1, defaultMaxBatchRows)
	}
	if chunk1.AppSessions[0].ID != sessions[0].ID {
		t.Fatalf("expected oldest-first ordering: got %q want %q", chunk1.AppSessions[0].ID, sessions[0].ID)
	}
	if err := st.AckRowIDs(ctx, "dev-chunk", chunk1.AllRowIDs, signer); err != nil {
		t.Fatalf("AckRowIDs chunk1: %v", err)
	}

	chunk2, _, err := st.LoadPendingByHeld(ctx, "dev-chunk", false, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld chunk2: %v", err)
	}
	if len(chunk2.AllRowIDs) != 5 || chunk2.HasMore {
		t.Fatalf("chunk2 = (len=%d HasMore=%v), want (5, false)", len(chunk2.AllRowIDs), chunk2.HasMore)
	}

	// Test retention cap (both age and row count) while preserving alerts.
	origMax := maxPendingRows
	maxPendingRows = 3
	t.Cleanup(func() { maxPendingRows = origMax })

	oldSession := wire.AppSession{
		ID:          "very-old",
		PackageName: "org.example.old",
		AppLabel:    "Old",
		StartMs:     nowMs - maxPendingAgeMs - 10_000,
		EndMs:       nowMs - maxPendingAgeMs - 5_000,
		Category:    "foreground",
	}
	if err := st.AppendTelemetry(ctx, "dev-cap", tracker.Snapshot{AppSessions: []wire.AppSession{oldSession}}, nil, []string{"must_keep_alert"}, signer, nowMs); err != nil {
		t.Fatalf("AppendTelemetry old + alert: %v", err)
	}
	capBatch, _, err := st.LoadPending(ctx, "dev-cap", signer)
	if err != nil {
		t.Fatalf("LoadPending dev-cap: %v", err)
	}
	if len(capBatch.AppSessions) != 0 || !slices.Contains(capBatch.Alerts, "must_keep_alert") {
		t.Fatalf("expected expired row pruned and alert preserved, got apps=%d alerts=%v", len(capBatch.AppSessions), capBatch.Alerts)
	}

	recent := make([]wire.AppSession, 0, 5)
	for i := 0; i < 5; i++ {
		recent = append(recent, wire.AppSession{
			ID:          "recent-" + string(rune('0'+i)),
			PackageName: "org.example.app",
			AppLabel:    "App",
			StartMs:     nowMs - int64(5-i)*1000,
			EndMs:       nowMs - int64(4-i)*1000,
			Category:    "foreground",
		})
	}
	if err := st.AppendTelemetry(ctx, "dev-cap", tracker.Snapshot{AppSessions: recent}, nil, nil, signer, nowMs); err != nil {
		t.Fatalf("AppendTelemetry recent 5: %v", err)
	}
	capped, _, err := st.LoadPending(ctx, "dev-cap", signer)
	if err != nil {
		t.Fatalf("LoadPending capped: %v", err)
	}
	if len(capped.AppSessions) != 3 || capped.AppSessions[0].ID != "recent-2" || !slices.Contains(capped.Alerts, "must_keep_alert") {
		t.Fatalf("expected newest 3 rows kept and alert preserved, got apps=%+v alerts=%v", capped.AppSessions, capped.Alerts)
	}
}

func TestStoreHeldAndOutOfWindowAndAckRowIDs(t *testing.T) {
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

	const nowMs int64 = 1_760_000_000_000
	snap := tracker.Snapshot{
		AppSessions: []wire.AppSession{
			{ID: "past", PackageName: "org.app", AppLabel: "App", StartMs: nowMs - 200_000, EndMs: nowMs - 100_000, Category: "foreground"},
			{ID: "valid", PackageName: "org.app", AppLabel: "App", StartMs: nowMs - 10_000, EndMs: nowMs, Category: "foreground"},
			{ID: "future", PackageName: "org.app", AppLabel: "App", StartMs: nowMs + 500_000, EndMs: nowMs + 600_000, Category: "foreground"},
		},
	}
	if err := st.AppendTelemetry(ctx, "dev-ops", snap, nil, []string{"alert-1"}, signer, nowMs); err != nil {
		t.Fatalf("AppendTelemetry: %v", err)
	}

	fresh, _, err := st.LoadPendingByHeld(ctx, "dev-ops", false, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld fresh: %v", err)
	}
	if len(fresh.AppSessions) != 3 || len(fresh.Alerts) != 1 {
		t.Fatalf("unexpected fresh batch: apps=%d alerts=%d", len(fresh.AppSessions), len(fresh.Alerts))
	}

	// DropOutOfWindowRows removes both past and future rows while keeping valid row and alert.
	dropped, err := st.DropOutOfWindowRows(ctx, "dev-ops", fresh.AllRowIDs, nowMs-50_000, nowMs+50_000, signer)
	if err != nil {
		t.Fatalf("DropOutOfWindowRows: %v", err)
	}
	if dropped != 2 {
		t.Fatalf("DropOutOfWindowRows dropped=%d, want 2", dropped)
	}

	remaining, _, err := st.LoadPendingByHeld(ctx, "dev-ops", false, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld after window filter: %v", err)
	}
	if len(remaining.AppSessions) != 1 || remaining.AppSessions[0].ID != "valid" || len(remaining.Alerts) != 1 {
		t.Fatalf("expected only valid row + alert remaining, got %+v", remaining)
	}

	// MarkRowsHeld marks telemetry held while keeping alerts unheld.
	if _, err := st.MarkRowsHeld(ctx, "dev-ops", remaining.AllRowIDs, nowMs, signer); err != nil {
		t.Fatalf("MarkRowsHeld: %v", err)
	}
	held, _, err := st.LoadPendingByHeld(ctx, "dev-ops", true, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld held: %v", err)
	}
	if len(held.AppSessions) != 1 || len(held.Alerts) != 0 {
		t.Fatalf("expected 1 held app session and 0 held alerts, got apps=%d alerts=%d", len(held.AppSessions), len(held.Alerts))
	}

	// DropHeldTelemetry drops held telemetry while leaving unheld alerts intact.
	droppedHeld, err := st.DropHeldTelemetry(ctx, "dev-ops", held.AllRowIDs, signer)
	if err != nil {
		t.Fatalf("DropHeldTelemetry: %v", err)
	}
	if droppedHeld != 1 {
		t.Fatalf("DropHeldTelemetry dropped=%d, want 1", droppedHeld)
	}

	// AckRowIDs removes the remaining alert cleanly and keeps seal valid.
	alertsOnly, _, err := st.LoadPendingByHeld(ctx, "dev-ops", false, signer)
	if err != nil {
		t.Fatalf("LoadPendingByHeld alertsOnly: %v", err)
	}
	if len(alertsOnly.Alerts) != 1 || alertsOnly.SealViolated {
		t.Fatalf("expected 1 valid alert remaining, got %+v", alertsOnly)
	}
	if err := st.AckRowIDs(ctx, "dev-ops", alertsOnly.AllRowIDs, signer); err != nil {
		t.Fatalf("AckRowIDs: %v", err)
	}
	finalBatch, maxID, err := st.LoadPending(ctx, "dev-ops", signer)
	if err != nil {
		t.Fatalf("LoadPending final: %v", err)
	}
	if maxID != 0 || finalBatch.SealViolated {
		t.Fatalf("expected empty valid store after AckRowIDs, got maxID=%d SealViolated=%v", maxID, finalBatch.SealViolated)
	}
}

func TestEnsureInitialSealAndReseal(t *testing.T) {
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

	// Case 1: Fresh device with no device_state row.
	if err := st.EnsureInitialSeal(ctx, "dev-fresh", signer); err != nil {
		t.Fatalf("EnsureInitialSeal fresh: %v", err)
	}
	if _, err := st.NextSeq(ctx, "dev-fresh"); err != nil {
		t.Fatalf("NextSeq fresh: %v", err)
	}
	batch, maxID, err := st.LoadPending(ctx, "dev-fresh", signer)
	if err != nil {
		t.Fatalf("LoadPending fresh: %v", err)
	}
	if maxID != 0 || batch.SealViolated {
		t.Fatalf("expected valid empty seal after EnsureInitialSeal+NextSeq, got maxID=%d SealViolated=%v", maxID, batch.SealViolated)
	}

	// Case 2: Device where SaveClockBaseline created device_state with seal_seq=0 and last_seq=0.
	if err := st.SaveClockBaseline(ctx, "dev-clock", clock.Baseline{WallMs: 1_760_000_000_000, BootMs: 1000, BootID: "boot-1"}); err != nil {
		t.Fatalf("SaveClockBaseline: %v", err)
	}
	if err := st.EnsureInitialSeal(ctx, "dev-clock", signer); err != nil {
		t.Fatalf("EnsureInitialSeal after clock baseline: %v", err)
	}
	if _, err := st.NextSeq(ctx, "dev-clock"); err != nil {
		t.Fatalf("NextSeq after clock baseline: %v", err)
	}
	clockBatch, _, err := st.LoadPending(ctx, "dev-clock", signer)
	if err != nil {
		t.Fatalf("LoadPending clock device: %v", err)
	}
	if clockBatch.SealViolated {
		t.Fatalf("expected valid seal after SaveClockBaseline+EnsureInitialSeal+NextSeq, got %+v", clockBatch)
	}

	// Case 3: Resetting seal_seq=0 after NextSeq still triggers SealViolated even if EnsureInitialSeal runs again.
	if _, err := st.db.ExecContext(ctx, `UPDATE device_state SET seal_seq = 0, seal_digest = '', seal_sig_b64 = '' WHERE device_id = 'dev-fresh'`); err != nil {
		t.Fatalf("tamper seal_seq=0: %v", err)
	}
	if err := st.EnsureInitialSeal(ctx, "dev-fresh", signer); err != nil {
		t.Fatalf("EnsureInitialSeal on tampered state: %v", err)
	}
	tampered, _, err := st.LoadPending(ctx, "dev-fresh", signer)
	if err != nil {
		t.Fatalf("LoadPending tampered: %v", err)
	}
	if !tampered.SealViolated || !slices.Contains(tampered.Alerts, "db_integrity_seal_mismatch") {
		t.Fatalf("expected SealViolated=true after resetting seal_seq=0, got %+v", tampered)
	}

	// Case 4: Reseal clears the violation on the empty queue.
	if err := st.Reseal(ctx, "dev-fresh", signer); err != nil {
		t.Fatalf("Reseal: %v", err)
	}
	resealed, _, err := st.LoadPending(ctx, "dev-fresh", signer)
	if err != nil {
		t.Fatalf("LoadPending resealed: %v", err)
	}
	if resealed.SealViolated {
		t.Fatalf("expected SealViolated=false after Reseal, got %+v", resealed)
	}

	// Case 5: Missing device_state row while pending rows exist is not masked by EnsureInitialSeal.
	if err := st.AppendTelemetry(ctx, "dev-orphan", tracker.Snapshot{}, nil, []string{"test_alert"}, signer, 1_760_000_000_000); err != nil {
		t.Fatalf("AppendTelemetry dev-orphan: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `DELETE FROM device_state WHERE device_id = 'dev-orphan'`); err != nil {
		t.Fatalf("delete device_state: %v", err)
	}
	if err := st.EnsureInitialSeal(ctx, "dev-orphan", signer); err != nil {
		t.Fatalf("EnsureInitialSeal orphan: %v", err)
	}
	orphanBatch, _, err := st.LoadPending(ctx, "dev-orphan", signer)
	if err != nil {
		t.Fatalf("LoadPending orphan: %v", err)
	}
	if !orphanBatch.SealViolated {
		t.Fatalf("expected SealViolated=true when device_state is missing with pending rows")
	}
}
