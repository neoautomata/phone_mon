package store

import (
	"context"
	"path/filepath"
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
	defer func() { _ = st.Close() }()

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
	if act.TotalScreenOnMs != 600_000 || act.TotalForegoundMs != 600_000 || len(act.AppTotals) != 1 {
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
