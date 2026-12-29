package aggregate

import (
	"math"
	"testing"

	"phone_mon/server/internal/model"
)

func TestBuildTimeline(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	appSessions := []model.AppSession{
		{
			ID:          "screen-1",
			PackageName: "_screen_",
			StartMs:     base,
			EndMs:       base + 10*minMs,
			Category:    "screen_on",
		},
		{
			ID:          "app-1",
			PackageName: "com.whatsapp",
			AppLabel:    "WhatsApp",
			StartMs:     base + 2*minMs,
			EndMs:       base + 8*minMs,
			Category:    "foreground",
		},
	}
	pipSessions := []model.PipSession{
		{
			ID:            "pip-1",
			PipPackage:    "com.netflix.mediaclient",
			PipAppLabel:   "Netflix",
			UnderPackage:  "com.whatsapp",
			UnderAppLabel: "WhatsApp",
			StartMs:       base + 3*minMs,
			EndMs:         base + 7*minMs,
			Source:        "accessibility",
		},
	}
	mediaSessions := []model.MediaSession{
		{
			ID:          "med-locked",
			PackageName: "com.spotify.music",
			AppLabel:    "Spotify",
			StartMs:     base + 10*minMs,
			EndMs:       base + 15*minMs,
			ScreenState: "locked",
			AudioOutput: "earphones_bt",
		},
		{
			ID:          "med-screen-on",
			PackageName: "com.spotify.music",
			AppLabel:    "Spotify",
			StartMs:     base + 1*minMs,
			EndMs:       base + 2*minMs,
			ScreenState: "screen_on",
			AudioOutput: "speaker",
		},
	}

	summary := BuildTimeline(base, base+20*minMs, 5, appSessions, pipSessions, mediaSessions)

	if len(summary.Buckets) != 4 {
		t.Fatalf("expected 4 buckets, got %d", len(summary.Buckets))
	}
	if summary.TotalScreenOnMs != 10*minMs {
		t.Fatalf("expected 10m screen_on, got %d", summary.TotalScreenOnMs)
	}
	if summary.TotalForegroundMs != 6*minMs {
		t.Fatalf("expected 6m foreground, got %d", summary.TotalForegroundMs)
	}
	if summary.TotalPipMs != 4*minMs {
		t.Fatalf("expected 4m pip, got %d", summary.TotalPipMs)
	}
	if summary.TotalLockedMediaMs != 5*minMs {
		t.Fatalf("expected 5m locked media, got %d", summary.TotalLockedMediaMs)
	}

	if summary.Buckets[0].ForegroundMs != 3*minMs || summary.Buckets[0].PipMs != 2*minMs {
		t.Fatalf("unexpected bucket 0: %+v", summary.Buckets[0])
	}
	if summary.Buckets[1].ForegroundMs != 3*minMs || summary.Buckets[1].PipMs != 2*minMs {
		t.Fatalf("unexpected bucket 1: %+v", summary.Buckets[1])
	}
	if summary.Buckets[2].LockedMediaMs != 5*minMs {
		t.Fatalf("unexpected bucket 2: %+v", summary.Buckets[2])
	}
	if summary.Buckets[3].ScreenOnMs != 0 || summary.Buckets[3].LockedMediaMs != 0 {
		t.Fatalf("unexpected bucket 3: %+v", summary.Buckets[3])
	}

	if len(summary.PipTotals) != 1 || summary.PipTotals[0].PipAppLabel != "Netflix" || summary.PipTotals[0].UnderAppLabel != "WhatsApp" {
		t.Fatalf("unexpected pip totals: %+v", summary.PipTotals)
	}
	if len(summary.LockedMediaTotals) != 1 || summary.LockedMediaTotals[0].AudioOutput != "earphones_bt" {
		t.Fatalf("unexpected locked totals: %+v", summary.LockedMediaTotals)
	}
}

func TestBuildTimelineMergesOverlappingIntervals(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	appSessions := []model.AppSession{
		{ID: "s1", PackageName: "_screen_", StartMs: base, EndMs: base + 6*minMs, Category: "screen_on"},
		{ID: "s2", PackageName: "_screen_", StartMs: base + 2*minMs, EndMs: base + 8*minMs, Category: "screen_on"},
		{ID: "f1", PackageName: "com.app.a", AppLabel: "App A", StartMs: base, EndMs: base + 4*minMs, Category: "foreground"},
		{ID: "f2", PackageName: "com.app.a", AppLabel: "App A", StartMs: base + 2*minMs, EndMs: base + 6*minMs, Category: "foreground"},
		{ID: "f3", PackageName: "com.app.b", AppLabel: "App B", StartMs: base + 4*minMs, EndMs: base + 7*minMs, Category: "foreground"},
	}
	pipSessions := []model.PipSession{
		{ID: "p1", PipPackage: "com.yt", PipAppLabel: "YouTube", UnderPackage: "com.app.a", StartMs: base + 1*minMs, EndMs: base + 5*minMs, Source: "accessibility"},
		{ID: "p2", PipPackage: "com.yt", PipAppLabel: "YouTube", UnderPackage: "com.app.a", StartMs: base + 3*minMs, EndMs: base + 6*minMs, Source: "media_overlap"},
	}
	mediaSessions := []model.MediaSession{
		{ID: "m1", PackageName: "com.spotify", AppLabel: "Spotify", StartMs: base + 1*minMs, EndMs: base + 4*minMs, ScreenState: "locked", AudioOutput: "earphones_bt"},
		{ID: "m2", PackageName: "com.spotify", AppLabel: "Spotify", StartMs: base + 2*minMs, EndMs: base + 5*minMs, ScreenState: "locked", AudioOutput: "earphones_bt"},
		{ID: "m3", PackageName: "com.podcast", AppLabel: "Podcast", StartMs: base + 4*minMs, EndMs: base + 7*minMs, ScreenState: "locked", AudioOutput: "speaker"},
	}

	summary := BuildTimeline(base, base+10*minMs, 5, appSessions, pipSessions, mediaSessions)

	if summary.TotalScreenOnMs != 8*minMs {
		t.Fatalf("TotalScreenOnMs = %d, want %d", summary.TotalScreenOnMs, 8*minMs)
	}
	if summary.TotalForegroundMs != 7*minMs {
		t.Fatalf("TotalForegroundMs = %d, want %d", summary.TotalForegroundMs, 7*minMs)
	}
	if summary.TotalPipMs != 5*minMs {
		t.Fatalf("TotalPipMs = %d, want %d", summary.TotalPipMs, 5*minMs)
	}
	if summary.TotalLockedMediaMs != 6*minMs {
		t.Fatalf("TotalLockedMediaMs = %d, want %d", summary.TotalLockedMediaMs, 6*minMs)
	}

	var sumScreen, sumFg, sumPip, sumLocked int64
	appBucketSums := make(map[string]int64)
	for _, b := range summary.Buckets {
		width := b.EndMs - b.StartMs
		if b.ScreenOnMs > width || b.ForegroundMs > width || b.PipMs > width || b.LockedMediaMs > width {
			t.Fatalf("bucket metric exceeds width %d: %+v", width, b)
		}
		sumScreen += b.ScreenOnMs
		sumFg += b.ForegroundMs
		sumPip += b.PipMs
		sumLocked += b.LockedMediaMs
		for pkg, dur := range b.Apps {
			appBucketSums[pkg] += dur
		}
	}

	if sumScreen != summary.TotalScreenOnMs {
		t.Fatalf("sum(buckets.ScreenOnMs) = %d, want %d", sumScreen, summary.TotalScreenOnMs)
	}
	if sumFg != summary.TotalForegroundMs {
		t.Fatalf("sum(buckets.ForegroundMs) = %d, want %d", sumFg, summary.TotalForegroundMs)
	}
	if sumPip != summary.TotalPipMs {
		t.Fatalf("sum(buckets.PipMs) = %d, want %d", sumPip, summary.TotalPipMs)
	}
	if sumLocked != summary.TotalLockedMediaMs {
		t.Fatalf("sum(buckets.LockedMediaMs) = %d, want %d", sumLocked, summary.TotalLockedMediaMs)
	}

	if len(summary.AppTotals) != 2 {
		t.Fatalf("expected 2 app totals, got %d", len(summary.AppTotals))
	}
	if summary.AppTotals[0].PackageName != "com.app.a" || summary.AppTotals[0].DurationMs != 6*minMs {
		t.Fatalf("unexpected AppTotals[0]: %+v", summary.AppTotals[0])
	}
	if summary.AppTotals[1].PackageName != "com.app.b" || summary.AppTotals[1].DurationMs != 3*minMs {
		t.Fatalf("unexpected AppTotals[1]: %+v", summary.AppTotals[1])
	}
	for _, at := range summary.AppTotals {
		if appBucketSums[at.PackageName] != at.DurationMs {
			t.Fatalf("bucket sum for %s = %d, want %d", at.PackageName, appBucketSums[at.PackageName], at.DurationMs)
		}
	}

	if len(summary.PipTotals) != 1 || summary.PipTotals[0].DurationMs != 5*minMs {
		t.Fatalf("unexpected PipTotals: %+v", summary.PipTotals)
	}
	if len(summary.LockedMediaTotals) != 2 {
		t.Fatalf("expected 2 locked totals, got %d", len(summary.LockedMediaTotals))
	}
	if summary.LockedMediaTotals[0].PackageName != "com.spotify" || summary.LockedMediaTotals[0].DurationMs != 4*minMs {
		t.Fatalf("unexpected LockedMediaTotals[0]: %+v", summary.LockedMediaTotals[0])
	}
	if summary.LockedMediaTotals[1].PackageName != "com.podcast" || summary.LockedMediaTotals[1].DurationMs != 3*minMs {
		t.Fatalf("unexpected LockedMediaTotals[1]: %+v", summary.LockedMediaTotals[1])
	}
}

func TestBuildTimelineSortTieBreakers(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	apps := []model.AppSession{
		{ID: "a2", PackageName: "com.zeta", StartMs: base, EndMs: base + 2*minMs, Category: "foreground"},
		{ID: "a1", PackageName: "com.alpha", StartMs: base + 2*minMs, EndMs: base + 4*minMs, Category: "foreground"},
	}
	pips := []model.PipSession{
		{ID: "p2", PipPackage: "com.yt", UnderPackage: "com.zeta", StartMs: base, EndMs: base + 2*minMs, Source: "accessibility"},
		{ID: "p1", PipPackage: "com.yt", UnderPackage: "com.alpha", StartMs: base + 2*minMs, EndMs: base + 4*minMs, Source: "accessibility"},
		{ID: "p0", PipPackage: "com.netflix", UnderPackage: "com.zeta", StartMs: base + 4*minMs, EndMs: base + 6*minMs, Source: "accessibility"},
	}
	media := []model.MediaSession{
		{ID: "m2", PackageName: "com.spotify", StartMs: base, EndMs: base + 2*minMs, ScreenState: "locked", AudioOutput: "speaker"},
		{ID: "m1", PackageName: "com.spotify", StartMs: base + 2*minMs, EndMs: base + 4*minMs, ScreenState: "locked", AudioOutput: "earphones_bt"},
	}

	summary := BuildTimeline(base, base+10*minMs, 5, apps, pips, media)

	if summary.AppTotals[0].PackageName != "com.alpha" || summary.AppTotals[1].PackageName != "com.zeta" {
		t.Fatalf("unexpected AppTotals order: %+v", summary.AppTotals)
	}
	if len(summary.PipTotals) != 3 ||
		summary.PipTotals[0].PipPackage != "com.netflix" ||
		summary.PipTotals[1].UnderPackage != "com.alpha" ||
		summary.PipTotals[2].UnderPackage != "com.zeta" {
		t.Fatalf("unexpected PipTotals order: %+v", summary.PipTotals)
	}
	if len(summary.LockedMediaTotals) != 2 ||
		summary.LockedMediaTotals[0].AudioOutput != "earphones_bt" ||
		summary.LockedMediaTotals[1].AudioOutput != "speaker" {
		t.Fatalf("unexpected LockedMediaTotals order: %+v", summary.LockedMediaTotals)
	}
}

func TestBuildTimelineEmptyAndGuardConditions(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	cases := []struct {
		name          string
		startMs       int64
		endMs         int64
		bucketMinutes int
	}{
		{name: "equal window bounds", startMs: base, endMs: base, bucketMinutes: 5},
		{name: "inverted window bounds", startMs: base + minMs, endMs: base, bucketMinutes: 5},
		{name: "unbounded bucket count", startMs: base, endMs: base + (maxBuckets+1)*minMs, bucketMinutes: 1},
		{name: "int64 span overflow", startMs: math.MinInt64 / 2, endMs: math.MaxInt64, bucketMinutes: 60},
		{name: "bucket minutes overflow", startMs: base, endMs: base + minMs, bucketMinutes: math.MaxInt},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := BuildTimeline(tc.startMs, tc.endMs, tc.bucketMinutes, nil, nil, nil)
			if s.Buckets == nil || len(s.Buckets) != 0 {
				t.Fatalf("Buckets must be non-nil empty slice, got %#v", s.Buckets)
			}
			if s.AppTotals == nil || len(s.AppTotals) != 0 {
				t.Fatalf("AppTotals must be non-nil empty slice, got %#v", s.AppTotals)
			}
			if s.PipTotals == nil || len(s.PipTotals) != 0 {
				t.Fatalf("PipTotals must be non-nil empty slice, got %#v", s.PipTotals)
			}
			if s.LockedMediaTotals == nil || len(s.LockedMediaTotals) != 0 {
				t.Fatalf("LockedMediaTotals must be non-nil empty slice, got %#v", s.LockedMediaTotals)
			}
			if s.PipSessions == nil || len(s.PipSessions) != 0 {
				t.Fatalf("PipSessions must be non-nil empty slice, got %#v", s.PipSessions)
			}
			if s.LockedSessions == nil || len(s.LockedSessions) != 0 {
				t.Fatalf("LockedSessions must be non-nil empty slice, got %#v", s.LockedSessions)
			}
		})
	}
}

func TestBuildTimelineClipsBoundarySessions(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	cases := []struct {
		name      string
		startMs   int64
		endMs     int64
		wantTotal int64
	}{
		{name: "starts before window", startMs: base - 5*minMs, endMs: base + 3*minMs, wantTotal: 3 * minMs},
		{name: "ends after window", startMs: base + 2*minMs, endMs: base + 10*minMs, wantTotal: 3 * minMs},
		{name: "spans entire window", startMs: base - 2*minMs, endMs: base + 10*minMs, wantTotal: 5 * minMs},
		{name: "completely before window", startMs: base - 5*minMs, endMs: base, wantTotal: 0},
		{name: "completely after window", startMs: base + 5*minMs, endMs: base + 10*minMs, wantTotal: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apps := []model.AppSession{
				{
					ID:          "cross-boundary",
					PackageName: "com.example.game",
					StartMs:     tc.startMs,
					EndMs:       tc.endMs,
					Category:    "foreground",
				},
			}
			summary := BuildTimeline(base, base+5*minMs, 5, apps, nil, nil)
			if summary.TotalForegroundMs != tc.wantTotal {
				t.Fatalf("TotalForegroundMs = %d, want %d", summary.TotalForegroundMs, tc.wantTotal)
			}
			if summary.Buckets[0].ForegroundMs != tc.wantTotal {
				t.Fatalf("Buckets[0].ForegroundMs = %d, want %d", summary.Buckets[0].ForegroundMs, tc.wantTotal)
			}
		})
	}
}

func TestAttachHealthClassifiesAliveDegradedMissingAndCheckins(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	// 1-hour window (12 five-minute buckets: [0..5m), [5..10m), ..., [55..60m)).
	summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
	hbs := []model.Heartbeat{
		{
			TimestampMs:               base + 15*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
			Source:                    "periodic",
		},
		{
			TimestampMs:               base + 55*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      false,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
			Source:                    "periodic",
		},
	}
	checkins := []model.ServerCheckin{
		{DeviceID: "kid-1", ReceivedAtMs: base + 15*minMs, Endpoint: "report"},
		{DeviceID: "kid-1", ReceivedAtMs: base + 56*minMs, Endpoint: "ping"},
	}

	AttachHealth(&summary, hbs, checkins)

	if summary.TotalHeartbeats != 2 || summary.TotalServerCheckins != 2 {
		t.Fatalf("unexpected totals: hbs=%d checkins=%d", summary.TotalHeartbeats, summary.TotalServerCheckins)
	}
	// Bucket 0 [0..5m) is covered by 15m healthy heartbeat -> alive.
	if summary.Buckets[0].Status != "alive" {
		t.Fatalf("expected bucket 0 alive, got %q", summary.Buckets[0].Status)
	}
	// Bucket 3 [15..20m) has the 15m heartbeat and report checkin -> alive, count 1/1.
	if summary.Buckets[3].Status != "alive" || summary.Buckets[3].HeartbeatCount != 1 || summary.Buckets[3].ServerCheckinCount != 1 {
		t.Fatalf("unexpected bucket 3: %+v", summary.Buckets[3])
	}
	// Bucket 5 [25..30m) is in the gap between 15m+5m=20m and 55m-15m=40m -> missing.
	if summary.Buckets[5].Status != "missing" {
		t.Fatalf("expected bucket 5 missing, got %q", summary.Buckets[5].Status)
	}
	// Bucket 10 [50..55m) is covered by 55m heartbeat with Accessibility OFF -> degraded.
	if summary.Buckets[10].Status != "degraded" || len(summary.Buckets[10].DisabledPermissions) != 1 || summary.Buckets[10].DisabledPermissions[0] != "accessibility" {
		t.Fatalf("unexpected bucket 10: %+v", summary.Buckets[10])
	}
	if summary.AliveBuckets == 0 || summary.DegradedBuckets == 0 || summary.MissingBuckets == 0 {
		t.Fatalf("expected non-zero alive/degraded/missing buckets: %d/%d/%d",
			summary.AliveBuckets, summary.DegradedBuckets, summary.MissingBuckets)
	}
}

func TestAttachHotspot(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	// Nil summary must not panic.
	AttachHotspot(nil, []model.HotspotSession{{ID: "h1", StartMs: base, EndMs: base + minMs, Source: "wifi_ap"}})

	// Nil HotspotSessions slice is normalized to an empty slice when sessions are empty or buckets are empty.
	emptyBuckets := TimelineSummary{WindowStartMs: base, WindowEndMs: base + 10*minMs, BucketMinutes: 5}
	AttachHotspot(&emptyBuckets, []model.HotspotSession{{ID: "h1", StartMs: base, EndMs: base + minMs, Source: "wifi_ap"}})
	if emptyBuckets.HotspotSessions == nil || len(emptyBuckets.HotspotSessions) != 0 || emptyBuckets.TotalHotspotMs != 0 {
		t.Fatalf("expected empty hotspot result for empty buckets, got %+v", emptyBuckets)
	}

	// Non-positive BucketMinutes falls back to 5 minutes.
	fallbackSummary := BuildTimeline(base, base+10*minMs, 5, nil, nil, nil)
	fallbackSummary.BucketMinutes = 0
	AttachHotspot(&fallbackSummary, []model.HotspotSession{
		{ID: "fb", StartMs: base + 3*minMs, EndMs: base + 7*minMs, Source: "wifi_ap"},
	})
	if fallbackSummary.TotalHotspotMs != 4*minMs || fallbackSummary.Buckets[0].HotspotMs != 2*minMs || fallbackSummary.Buckets[1].HotspotMs != 2*minMs {
		t.Fatalf("unexpected fallback bucket hotspot distribution: total=%d buckets=%+v", fallbackSummary.TotalHotspotMs, fallbackSummary.Buckets)
	}

	cases := []struct {
		name           string
		sessions       []model.HotspotSession
		wantTotalMs    int64
		wantBucketMs   []int64
		wantSessionLen int
	}{
		{
			name:           "empty sessions",
			sessions:       nil,
			wantTotalMs:    0,
			wantBucketMs:   []int64{0, 0, 0},
			wantSessionLen: 0,
		},
		{
			name: "zero width and inverted sessions",
			sessions: []model.HotspotSession{
				{ID: "z1", StartMs: base + 2*minMs, EndMs: base + 2*minMs, Source: "wifi_ap"},
				{ID: "z2", StartMs: base + 5*minMs, EndMs: base + 3*minMs, Source: "wifi_ap"},
			},
			wantTotalMs:    0,
			wantBucketMs:   []int64{0, 0, 0},
			wantSessionLen: 0,
		},
		{
			name: "outside window",
			sessions: []model.HotspotSession{
				{ID: "before", StartMs: base - 5*minMs, EndMs: base, Source: "wifi_ap"},
				{ID: "after", StartMs: base + 15*minMs, EndMs: base + 20*minMs, Source: "wifi_ap"},
			},
			wantTotalMs:    0,
			wantBucketMs:   []int64{0, 0, 0},
			wantSessionLen: 0,
		},
		{
			name: "clipped at start and end",
			sessions: []model.HotspotSession{
				{ID: "clip-start", StartMs: base - 4*minMs, EndMs: base + 2*minMs, Source: "wifi_ap"},
				{ID: "clip-end", StartMs: base + 12*minMs, EndMs: base + 20*minMs, Source: "tethering"},
			},
			wantTotalMs:    5 * minMs,
			wantBucketMs:   []int64{2 * minMs, 0, 3 * minMs},
			wantSessionLen: 2,
		},
		{
			name: "overlapping sessions merged across buckets",
			sessions: []model.HotspotSession{
				{ID: "o1", StartMs: base + 2*minMs, EndMs: base + 8*minMs, Source: "wifi_ap"},
				{ID: "o2", StartMs: base + 6*minMs, EndMs: base + 12*minMs, Source: "tethering"},
			},
			wantTotalMs:    10 * minMs,
			wantBucketMs:   []int64{3 * minMs, 5 * minMs, 2 * minMs},
			wantSessionLen: 2,
		},
		{
			name: "spans entire window",
			sessions: []model.HotspotSession{
				{ID: "full", StartMs: base - minMs, EndMs: base + 20*minMs, Source: "wifi_ap"},
			},
			wantTotalMs:    15 * minMs,
			wantBucketMs:   []int64{5 * minMs, 5 * minMs, 5 * minMs},
			wantSessionLen: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			summary := BuildTimeline(base, base+15*minMs, 5, nil, nil, nil)
			AttachHotspot(&summary, tc.sessions)

			if summary.TotalHotspotMs != tc.wantTotalMs {
				t.Fatalf("TotalHotspotMs = %d, want %d", summary.TotalHotspotMs, tc.wantTotalMs)
			}
			if len(summary.HotspotSessions) != tc.wantSessionLen {
				t.Fatalf("len(HotspotSessions) = %d, want %d", len(summary.HotspotSessions), tc.wantSessionLen)
			}
			for _, hs := range summary.HotspotSessions {
				if hs.StartMs < base || hs.EndMs > base+15*minMs || hs.EndMs <= hs.StartMs {
					t.Fatalf("clipped session out of bounds: %+v", hs)
				}
			}
			var bucketSum int64
			for i, want := range tc.wantBucketMs {
				if summary.Buckets[i].HotspotMs != want {
					t.Fatalf("Buckets[%d].HotspotMs = %d, want %d", i, summary.Buckets[i].HotspotMs, want)
				}
				bucketSum += summary.Buckets[i].HotspotMs
			}
			if bucketSum != summary.TotalHotspotMs {
				t.Fatalf("bucket sum = %d, want TotalHotspotMs %d", bucketSum, summary.TotalHotspotMs)
			}
		})
	}
}

func TestAttachMissedCheckinsAndTamperEvents(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
	hbs := []model.Heartbeat{{TimestampMs: base + 5*minMs, ReportIntervalMinutes: 15}}
	// Check-ins at +0m, +18m (within 15m + 5m leeway -> NOT missed), then +48m (30m gap -> 1 missed at +33m).
	checkins := []model.ServerCheckin{
		{DeviceID: "d1", ReceivedAtMs: base},
		{DeviceID: "d1", ReceivedAtMs: base + 18*minMs},
		{DeviceID: "d1", ReceivedAtMs: base + 48*minMs},
	}
	AttachMissedCheckins(&summary, hbs, checkins, base+55*minMs)
	if summary.TotalMissedCheckins != 1 {
		t.Fatalf("TotalMissedCheckins = %d, want 1", summary.TotalMissedCheckins)
	}
	// +33m falls in bucket 6 (30m..35m).
	if !summary.Buckets[6].MissedCheckin {
		t.Fatalf("expected Buckets[6].MissedCheckin = true")
	}

	events := []model.TamperEvent{
		{ID: 1, DeviceID: "d1", TimestampMs: base + 22*minMs, EventType: "ping_clock_drift", Details: "drifted"},
		{ID: 2, DeviceID: "d1", TimestampMs: base + 90*minMs, EventType: "sig_invalid", Details: "out of window"},
	}
	AttachTamperEvents(&summary, events)
	if summary.TotalTamperEvents != 1 || len(summary.TamperEvents) != 1 {
		t.Fatalf("TotalTamperEvents = %d, want 1", summary.TotalTamperEvents)
	}
	if len(summary.Buckets[4].TamperEvents) != 1 || summary.Buckets[4].TamperEvents[0].EventType != "ping_clock_drift" {
		t.Fatalf("unexpected Buckets[4].TamperEvents: %+v", summary.Buckets[4].TamperEvents)
	}
}

func TestMultiDeviceProfileMissedCheckinsAndHealth(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000
	const hourMs int64 = 60 * minMs

	summary := BuildTimeline(base, base+4*hourMs, 15, nil, nil, nil)

	// Device A sends heartbeats and check-ins every 15m across the full 4-hour window.
	// Device B checks in only at base and then goes silent for 4 hours.
	var hbs []model.Heartbeat
	var checkins []model.ServerCheckin
	for m := int64(0); m <= 240; m += 15 {
		ts := base + m*minMs
		hbs = append(hbs, model.Heartbeat{
			DeviceID:                  "dev-a",
			TimestampMs:               ts,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
		})
		if ts < base+4*hourMs {
			checkins = append(checkins, model.ServerCheckin{DeviceID: "dev-a", ReceivedAtMs: ts})
		}
	}
	hbs = append(hbs, model.Heartbeat{
		DeviceID:                  "dev-b",
		TimestampMs:               base,
		UsageAccessGranted:        true,
		NotificationAccessGranted: true,
		AccessibilityEnabled:      true,
		BatteryOptIgnored:         true,
		ReportIntervalMinutes:     15,
	})
	checkins = append(checkins, model.ServerCheckin{DeviceID: "dev-b", ReceivedAtMs: base})

	AttachHealth(&summary, hbs, checkins)
	AttachMissedCheckins(&summary, hbs, checkins, base+4*hourMs)

	// Bucket 0 [0..15m) is covered by both dev-a and dev-b (grace +5m overlaps bucket 0).
	// Buckets 1..15 lack dev-b coverage and must be marked missing even though dev-a is alive.
	if summary.Buckets[0].Status != "alive" {
		t.Fatalf("Buckets[0].Status = %q, want alive", summary.Buckets[0].Status)
	}
	if summary.MissingBuckets < 15 {
		t.Fatalf("MissingBuckets = %d, want at least 15 when dev-b goes silent", summary.MissingBuckets)
	}
	// Device B missed check-ins at +15m, +30m, ..., +225m (15 misses before 240m - 5m leeway).
	if summary.TotalMissedCheckins != 15 {
		t.Fatalf("TotalMissedCheckins = %d, want 15", summary.TotalMissedCheckins)
	}
	if !summary.Buckets[1].MissedCheckin || !summary.Buckets[15].MissedCheckin {
		t.Fatalf("expected buckets 1 and 15 to flag missed check-in for silent dev-b")
	}
}

func TestAttachMissedCheckinsWindowStartAndFullWindowSilence(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	t.Run("prior checkin before window start detects window-start silence", func(t *testing.T) {
		summary := BuildTimeline(base, base+60*minMs, 15, nil, nil, nil)
		hbs := []model.Heartbeat{{DeviceID: "d1", TimestampMs: base - 30*minMs, ReportIntervalMinutes: 15}}
		checkins := []model.ServerCheckin{
			{DeviceID: "d1", ReceivedAtMs: base - 30*minMs},
			{DeviceID: "d1", ReceivedAtMs: base + 30*minMs},
		}
		AttachMissedCheckins(&summary, hbs, checkins, base+40*minMs)
		// Expected at -15m (before window), 0m (in bucket 0), +15m (in bucket 1).
		if summary.TotalMissedCheckins != 2 {
			t.Fatalf("TotalMissedCheckins = %d, want 2", summary.TotalMissedCheckins)
		}
		if !summary.Buckets[0].MissedCheckin || !summary.Buckets[1].MissedCheckin {
			t.Fatalf("expected buckets 0 and 1 to be marked missed")
		}
	})

	t.Run("prior checkin with zero in-window checkins detects full-window silence", func(t *testing.T) {
		summary := BuildTimeline(base, base+60*minMs, 15, nil, nil, nil)
		hbs := []model.Heartbeat{{DeviceID: "d1", TimestampMs: base - 60*minMs, ReportIntervalMinutes: 15}}
		checkins := []model.ServerCheckin{
			{DeviceID: "d1", ReceivedAtMs: base - 60*minMs},
		}
		AttachMissedCheckins(&summary, hbs, checkins, base+60*minMs)
		// Expected in-window at 0m, +15m, +30m, +45m (all have expected+5m < 60m).
		if summary.TotalMissedCheckins != 4 {
			t.Fatalf("TotalMissedCheckins = %d, want 4", summary.TotalMissedCheckins)
		}
		for i := 0; i < 4; i++ {
			if !summary.Buckets[i].MissedCheckin {
				t.Fatalf("expected Buckets[%d].MissedCheckin = true", i)
			}
		}
	})
}

func TestAttachMissedCheckinsPerGapIntervalPreventsRetroactiveHiding(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000
	const hourMs int64 = 60 * minMs

	summary := BuildTimeline(base, base+13*hourMs, 60, nil, nil, nil)
	// At base, device reports 15m interval. After 12 hours of silence, device sends a 1440m heartbeat.
	hbs := []model.Heartbeat{
		{DeviceID: "d1", TimestampMs: base, ReportIntervalMinutes: 15},
		{DeviceID: "d1", TimestampMs: base + 12*hourMs, ReportIntervalMinutes: 1440},
	}
	checkins := []model.ServerCheckin{
		{DeviceID: "d1", ReceivedAtMs: base},
		{DeviceID: "d1", ReceivedAtMs: base + 12*hourMs},
	}
	AttachMissedCheckins(&summary, hbs, checkins, base+13*hourMs)
	// Gap [base, base+12h] uses the 15m interval active at base -> 47 missed check-ins.
	// Gap [base+12h, base+13h] uses the 1440m interval active at base+12h -> 0 missed check-ins.
	if summary.TotalMissedCheckins != 47 {
		t.Fatalf("TotalMissedCheckins = %d, want 47", summary.TotalMissedCheckins)
	}
}

func TestAttachMissedCheckinsLeewayBoundaryAndFutureClamping(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	t.Run("exact leeway 15m+5m is not missed", func(t *testing.T) {
		summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
		checkins := []model.ServerCheckin{
			{DeviceID: "d1", ReceivedAtMs: base},
			{DeviceID: "d1", ReceivedAtMs: base + 20*minMs},
		}
		AttachMissedCheckins(&summary, nil, checkins, base+20*minMs)
		if summary.TotalMissedCheckins != 0 {
			t.Fatalf("TotalMissedCheckins = %d, want 0 at exact 20m boundary", summary.TotalMissedCheckins)
		}
	})

	t.Run("15m+5m+1ms is missed", func(t *testing.T) {
		summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
		checkins := []model.ServerCheckin{
			{DeviceID: "d1", ReceivedAtMs: base},
			{DeviceID: "d1", ReceivedAtMs: base + 20*minMs + 1},
		}
		AttachMissedCheckins(&summary, nil, checkins, base+20*minMs+1)
		if summary.TotalMissedCheckins != 1 {
			t.Fatalf("TotalMissedCheckins = %d, want 1 at 20m+1ms boundary", summary.TotalMissedCheckins)
		}
	})

	t.Run("future nowMs clamps horizon so future buckets are not flagged", func(t *testing.T) {
		summary := BuildTimeline(base, base+120*minMs, 15, nil, nil, nil)
		checkins := []model.ServerCheckin{
			{DeviceID: "d1", ReceivedAtMs: base},
		}
		// nowMs is only +10m after base, so no check-in is overdue yet even though window ends at +120m.
		AttachMissedCheckins(&summary, nil, checkins, base+10*minMs)
		if summary.TotalMissedCheckins != 0 {
			t.Fatalf("TotalMissedCheckins = %d, want 0 when clamped by nowMs", summary.TotalMissedCheckins)
		}
	})
}

func TestAttachHealthAllDisabledPermissionsAndTamperBoundaries(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	summary := BuildTimeline(base, base+15*minMs, 5, nil, nil, nil)
	hbs := []model.Heartbeat{{
		DeviceID:                  "d1",
		TimestampMs:               base + 15*minMs,
		UsageAccessGranted:        false,
		NotificationAccessGranted: false,
		AccessibilityEnabled:      false,
		BatteryOptIgnored:         false,
		ReportIntervalMinutes:     15,
	}}
	AttachHealth(&summary, hbs, nil)
	if summary.DegradedBuckets != 3 {
		t.Fatalf("DegradedBuckets = %d, want 3", summary.DegradedBuckets)
	}
	wantPerms := []string{"accessibility", "battery_opt", "notifications", "usage"}
	for i, b := range summary.Buckets {
		if len(b.DisabledPermissions) != len(wantPerms) {
			t.Fatalf("Buckets[%d].DisabledPermissions = %v, want %v", i, b.DisabledPermissions, wantPerms)
		}
		for j, p := range wantPerms {
			if b.DisabledPermissions[j] != p {
				t.Fatalf("Buckets[%d].DisabledPermissions[%d] = %q, want %q", i, j, b.DisabledPermissions[j], p)
			}
		}
	}

	// Tamper event boundaries: start-1 (excluded), start (included), end-1 (included), end (excluded).
	events := []model.TamperEvent{
		{ID: 1, DeviceID: "d1", TimestampMs: base - 1, EventType: "before"},
		{ID: 2, DeviceID: "d1", TimestampMs: base, EventType: "at_start"},
		{ID: 3, DeviceID: "d1", TimestampMs: base + 15*minMs - 1, EventType: "before_end"},
		{ID: 4, DeviceID: "d1", TimestampMs: base + 15*minMs, EventType: "at_end"},
	}
	AttachTamperEvents(&summary, events)
	if summary.TotalTamperEvents != 2 {
		t.Fatalf("TotalTamperEvents = %d, want 2", summary.TotalTamperEvents)
	}
	if len(summary.Buckets[0].TamperEvents) != 1 || summary.Buckets[0].TamperEvents[0].EventType != "at_start" {
		t.Fatalf("unexpected Buckets[0].TamperEvents: %+v", summary.Buckets[0].TamperEvents)
	}
	if len(summary.Buckets[2].TamperEvents) != 1 || summary.Buckets[2].TamperEvents[0].EventType != "before_end" {
		t.Fatalf("unexpected Buckets[2].TamperEvents: %+v", summary.Buckets[2].TamperEvents)
	}
}

func TestBuildTimelineMediaSessionsAndTitles(t *testing.T) {
	base := int64(1_700_000_000_000)
	minMs := int64(60 * 1000)
	media := []model.MediaSession{
		{
			ID:          "m1",
			PackageName: "com.google.android.youtube",
			AppLabel:    "YouTube",
			StartMs:     base,
			EndMs:       base + 4*minMs,
			ScreenState: "unlocked",
			AudioOutput: "speaker",
			MediaTitle:  "Science Documentary",
			MediaArtist: "Channel One",
		},
		{
			ID:          "m2",
			PackageName: "com.spotify.music",
			AppLabel:    "Spotify",
			StartMs:     base + 5*minMs,
			EndMs:       base + 10*minMs,
			ScreenState: "locked",
			AudioOutput: "bluetooth",
			MediaTitle:  "Episode 42",
			MediaArtist: "History Cast",
		},
	}

	summary := BuildTimeline(base, base+15*minMs, 5, nil, nil, media)
	if len(summary.MediaSessions) != 2 {
		t.Fatalf("len(MediaSessions) = %d, want 2", len(summary.MediaSessions))
	}
	if len(summary.LockedSessions) != 1 || summary.LockedSessions[0].ID != "m2" {
		t.Fatalf("unexpected LockedSessions: %+v", summary.LockedSessions)
	}
	if summary.TotalLockedMediaMs != 5*minMs {
		t.Fatalf("TotalLockedMediaMs = %d, want %d", summary.TotalLockedMediaMs, 5*minMs)
	}
	wantB0 := "YouTube: Science Documentary — Channel One"
	if len(summary.Buckets[0].MediaTitles) != 1 || summary.Buckets[0].MediaTitles[0] != wantB0 {
		t.Fatalf("Buckets[0].MediaTitles = %v, want [%q]", summary.Buckets[0].MediaTitles, wantB0)
	}
	wantB1 := "Spotify: Episode 42 — History Cast"
	if len(summary.Buckets[1].MediaTitles) != 1 || summary.Buckets[1].MediaTitles[0] != wantB1 {
		t.Fatalf("Buckets[1].MediaTitles = %v, want [%q]", summary.Buckets[1].MediaTitles, wantB1)
	}
}

func TestAttachHealthMissingAssignedProfileDevice(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	summary := BuildTimeline(base, base+15*minMs, 5, nil, nil, nil)
	hbs := []model.Heartbeat{{
		DeviceID:                  "phone-1",
		TimestampMs:               base + 15*minMs,
		UsageAccessGranted:        true,
		NotificationAccessGranted: true,
		AccessibilityEnabled:      true,
		BatteryOptIgnored:         true,
		ReportIntervalMinutes:     15,
	}}
	// Device phone-2 is assigned to the profile and sent zero heartbeats.
	AttachHealth(&summary, hbs, nil, "phone-1", "phone-2")
	if summary.AliveBuckets != 0 {
		t.Fatalf("AliveBuckets = %d, want 0 when a second assigned device has no heartbeats", summary.AliveBuckets)
	}
	if summary.MissingBuckets != 3 {
		t.Fatalf("MissingBuckets = %d, want 3", summary.MissingBuckets)
	}
	for i, b := range summary.Buckets {
		if b.Status != "missing" {
			t.Fatalf("Buckets[%d].Status = %q, want missing", i, b.Status)
		}
	}
}

func TestAttachHealthDesktopInactiveAndProfileAggregation(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	// 1-hour window (12 buckets of 5m): desktop sends active heartbeat at +15m,
	// then clean shutdown at +20m. Remaining buckets must be inactive, not missing.
	summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
	desktopHBs := []model.Heartbeat{
		{
			DeviceID:                  "pc-linux-alex",
			TimestampMs:               base + 15*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
			Source:                    "periodic",
			DeviceClass:               "desktop",
			Platform:                  "linux",
		},
		{
			DeviceID:                  "pc-linux-alex",
			TimestampMs:               base + 20*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
			Source:                    "shutdown",
			DeviceClass:               "desktop",
			Platform:                  "linux",
		},
	}
	checkins := []model.ServerCheckin{{
		DeviceID:     "pc-linux-alex",
		ReceivedAtMs: base + 15*minMs,
		Endpoint:     "ping",
	}}
	AttachHealth(&summary, desktopHBs, checkins, "pc-linux-alex")
	AttachMissedCheckins(&summary, desktopHBs, checkins, base+60*minMs)

	if summary.MissingBuckets != 0 {
		t.Fatalf("MissingBuckets = %d, want 0 after clean desktop shutdown", summary.MissingBuckets)
	}
	if summary.InactiveBuckets == 0 {
		t.Fatalf("InactiveBuckets = 0, want > 0 after clean desktop shutdown")
	}
	if summary.TotalMissedCheckins != 0 {
		t.Fatalf("TotalMissedCheckins = %d, want 0 during clean desktop shutdown", summary.TotalMissedCheckins)
	}

	// Multi-device profile: phone is alive across the full hour while laptop is cleanly shut down.
	// Profile buckets must remain alive, not missing.
	profSummary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
	phoneHBs := []model.Heartbeat{
		{
			DeviceID:                  "phone-alex",
			TimestampMs:               base + 15*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
		},
		{
			DeviceID:                  "phone-alex",
			TimestampMs:               base + 30*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
		},
		{
			DeviceID:                  "phone-alex",
			TimestampMs:               base + 45*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
		},
		{
			DeviceID:                  "phone-alex",
			TimestampMs:               base + 60*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
		},
	}
	allHBs := append(phoneHBs, desktopHBs...)
	AttachHealth(&profSummary, allHBs, nil, "phone-alex", "pc-linux-alex")
	if profSummary.AliveBuckets != 12 || profSummary.MissingBuckets != 0 {
		t.Fatalf("profile AliveBuckets=%d MissingBuckets=%d, want 12 and 0", profSummary.AliveBuckets, profSummary.MissingBuckets)
	}
}

func TestAttachHealthDesktopDisabledPermissionsLabels(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	summary := BuildTimeline(base, base+15*minMs, 5, nil, nil, nil)
	hbs := []model.Heartbeat{{
		DeviceID:                  "pc-win-alex",
		TimestampMs:               base + 15*minMs,
		UsageAccessGranted:        true,
		NotificationAccessGranted: false,
		AccessibilityEnabled:      false,
		BatteryOptIgnored:         true,
		ReportIntervalMinutes:     15,
		DeviceClass:               "desktop",
		Platform:                  "windows",
	}}
	AttachHealth(&summary, hbs, nil, "pc-win-alex")
	if summary.DegradedBuckets != 3 {
		t.Fatalf("DegradedBuckets = %d, want 3", summary.DegradedBuckets)
	}
	got := summary.Buckets[0].DisabledPermissions
	if len(got) != 2 || got[0] != "media_helper" || got[1] != "window_tracker" {
		t.Fatalf("DisabledPermissions = %v, want [media_helper window_tracker]", got)
	}
}

func TestAttachMissedCheckinsResetsPhaseAfterDesktopWake(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	t.Run("post-wake checkin within interval after wake is not missed", func(t *testing.T) {
		summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
		// Desktop checks in at +0m, shuts down at +5m, wakes at +28m, and checks in at +38m.
		// Pre-shutdown phase would expect +30m, but post-wake schedule expects +43m (+28m + 15m).
		hbs := []model.Heartbeat{
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base,
				ReportIntervalMinutes: 15,
				Source:                "periodic",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base + 5*minMs,
				ReportIntervalMinutes: 15,
				Source:                "shutdown",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base + 28*minMs,
				ReportIntervalMinutes: 15,
				Source:                "startup",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
		}
		checkins := []model.ServerCheckin{
			{DeviceID: "pc-linux-alex", ReceivedAtMs: base, Endpoint: "ping"},
			{DeviceID: "pc-linux-alex", ReceivedAtMs: base + 38*minMs, Endpoint: "ping"},
		}
		AttachMissedCheckins(&summary, hbs, checkins, base+45*minMs)
		if summary.TotalMissedCheckins != 0 {
			t.Fatalf("TotalMissedCheckins = %d, want 0 after wake reset", summary.TotalMissedCheckins)
		}
	})

	t.Run("missing post-wake checkin flags post-wake expected slot", func(t *testing.T) {
		summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
		// Desktop wakes at +28m but does not check in until +55m (past +28m + 15m + 5m leeway).
		hbs := []model.Heartbeat{
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base,
				ReportIntervalMinutes: 15,
				Source:                "periodic",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base + 5*minMs,
				ReportIntervalMinutes: 15,
				Source:                "shutdown",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base + 28*minMs,
				ReportIntervalMinutes: 15,
				Source:                "startup",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
		}
		checkins := []model.ServerCheckin{
			{DeviceID: "pc-linux-alex", ReceivedAtMs: base, Endpoint: "ping"},
			{DeviceID: "pc-linux-alex", ReceivedAtMs: base + 55*minMs, Endpoint: "ping"},
		}
		AttachMissedCheckins(&summary, hbs, checkins, base+60*minMs)
		if summary.TotalMissedCheckins != 1 {
			t.Fatalf("TotalMissedCheckins = %d, want 1", summary.TotalMissedCheckins)
		}
		// Expected post-wake check-in at +43m falls in bucket 8 [40m..45m).
		if !summary.Buckets[8].MissedCheckin {
			t.Fatalf("expected Buckets[8].MissedCheckin = true")
		}
		if summary.Buckets[6].MissedCheckin {
			t.Fatalf("expected pre-shutdown phase Buckets[6].MissedCheckin = false")
		}
	})

	t.Run("consecutive inactive spans re-check later spans", func(t *testing.T) {
		summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
		// Shutdown [+5m..+28m), wake at +28m (next expected +43m), second sleep [+40m..+50m).
		hbs := []model.Heartbeat{
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base,
				ReportIntervalMinutes: 15,
				Source:                "periodic",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base + 5*minMs,
				ReportIntervalMinutes: 15,
				Source:                "shutdown",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base + 28*minMs,
				ReportIntervalMinutes: 15,
				Source:                "startup",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base + 40*minMs,
				ReportIntervalMinutes: 15,
				Source:                "sleep",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
			{
				DeviceID:              "pc-linux-alex",
				TimestampMs:           base + 50*minMs,
				ReportIntervalMinutes: 15,
				Source:                "startup",
				DeviceClass:           "desktop",
				Platform:              "linux",
			},
		}
		checkins := []model.ServerCheckin{
			{DeviceID: "pc-linux-alex", ReceivedAtMs: base, Endpoint: "ping"},
			{DeviceID: "pc-linux-alex", ReceivedAtMs: base + 58*minMs, Endpoint: "ping"},
		}
		AttachMissedCheckins(&summary, hbs, checkins, base+60*minMs)
		if summary.TotalMissedCheckins != 0 {
			t.Fatalf("TotalMissedCheckins = %d, want 0 across consecutive inactive spans", summary.TotalMissedCheckins)
		}
	})
}

func TestAttachHealthMultiDeviceProfileAllCleanlyInactive(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
	// Both profile devices shut down cleanly 30 minutes before the window starts.
	hbs := []model.Heartbeat{
		{
			DeviceID:                  "pc-linux-1",
			TimestampMs:               base - 30*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
			Source:                    "shutdown",
			DeviceClass:               "desktop",
			Platform:                  "linux",
		},
		{
			DeviceID:                  "pc-win-2",
			TimestampMs:               base - 30*minMs,
			UsageAccessGranted:        true,
			NotificationAccessGranted: true,
			AccessibilityEnabled:      true,
			BatteryOptIgnored:         true,
			ReportIntervalMinutes:     15,
			Source:                    "sleep",
			DeviceClass:               "desktop",
			Platform:                  "windows",
		},
	}

	AttachHealth(&summary, hbs, nil, "pc-linux-1", "pc-win-2")
	if summary.InactiveBuckets != 12 {
		t.Fatalf("InactiveBuckets = %d, want 12", summary.InactiveBuckets)
	}
	if summary.AliveBuckets != 0 || summary.DegradedBuckets != 0 || summary.MissingBuckets != 0 {
		t.Fatalf("unexpected counts alive=%d degraded=%d missing=%d, want 0/0/0",
			summary.AliveBuckets, summary.DegradedBuckets, summary.MissingBuckets)
	}
	for i, b := range summary.Buckets {
		if b.Status != "inactive" {
			t.Fatalf("Buckets[%d].Status = %q, want inactive", i, b.Status)
		}
	}
}

func TestIrregularCheckinDevicesAreInactiveAndSkipMissedCheckins(t *testing.T) {
	const minMs = 60 * 1000
	base := int64(1_700_000_000_000)

	t.Run("single irregular android device marks uncovered buckets inactive", func(t *testing.T) {
		summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
		hbs := []model.Heartbeat{
			{
				DeviceID:                  "boox-gocolor7",
				TimestampMs:               base + 15*minMs,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				ReportIntervalMinutes:     15,
			},
		}
		checkins := []model.ServerCheckin{
			{DeviceID: "boox-gocolor7", ReceivedAtMs: base + 15*minMs, Endpoint: "ping"},
		}

		AttachHealthWithOptions(&summary, hbs, checkins, []string{"boox-gocolor7"}, []string{"boox-gocolor7"})
		AttachMissedCheckinsWithOptions(&summary, hbs, checkins, base+60*minMs, []string{"boox-gocolor7"})

		if summary.MissingBuckets != 0 {
			t.Fatalf("MissingBuckets = %d, want 0", summary.MissingBuckets)
		}
		if summary.AliveBuckets == 0 {
			t.Fatalf("AliveBuckets = 0, want > 0 for covered heartbeat buckets")
		}
		if summary.InactiveBuckets == 0 {
			t.Fatalf("InactiveBuckets = 0, want > 0 for uncovered buckets")
		}
		if summary.TotalMissedCheckins != 0 {
			t.Fatalf("TotalMissedCheckins = %d, want 0", summary.TotalMissedCheckins)
		}
	})

	t.Run("profile with regular phone and silent irregular android device stays alive", func(t *testing.T) {
		summary := BuildTimeline(base, base+60*minMs, 5, nil, nil, nil)
		var hbs []model.Heartbeat
		var checkins []model.ServerCheckin
		for m := int64(15); m <= 60; m += 15 {
			hbs = append(hbs, model.Heartbeat{
				DeviceID:                  "phone-1",
				TimestampMs:               base + m*minMs,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				ReportIntervalMinutes:     15,
			})
			checkins = append(checkins, model.ServerCheckin{
				DeviceID:     "phone-1",
				ReceivedAtMs: base + m*minMs,
				Endpoint:     "ping",
			})
		}
		// Irregular device checked in once at base and then went silent for the full hour.
		checkins = append(checkins, model.ServerCheckin{
			DeviceID:     "boox-gocolor7",
			ReceivedAtMs: base,
			Endpoint:     "ping",
		})

		AttachHealthWithOptions(
			&summary,
			hbs,
			checkins,
			[]string{"phone-1", "boox-gocolor7"},
			[]string{"boox-gocolor7"},
		)
		AttachMissedCheckinsWithOptions(
			&summary,
			hbs,
			checkins,
			base+60*minMs,
			[]string{"boox-gocolor7"},
		)

		if summary.MissingBuckets != 0 {
			t.Fatalf("MissingBuckets = %d, want 0", summary.MissingBuckets)
		}
		if summary.AliveBuckets != 12 {
			t.Fatalf("AliveBuckets = %d, want 12", summary.AliveBuckets)
		}
		if summary.TotalMissedCheckins != 0 {
			t.Fatalf("TotalMissedCheckins = %d, want 0", summary.TotalMissedCheckins)
		}
	})
}

func TestBucketMediaTitlesSortedByDurationDescThenTitleAsc(t *testing.T) {
	base := int64(1_700_000_000_000)
	media := []model.MediaSession{
		{
			ID:          "m1",
			PackageName: "com.spotify.music",
			AppLabel:    "Spotify",
			StartMs:     base,
			EndMs:       base + 60_000, // 1m (tie with m3)
			ScreenState: "screen_on",
			AudioOutput: "speaker",
			MediaTitle:  "Zeta Song",
		},
		{
			ID:          "m2",
			PackageName: "com.spotify.music",
			AppLabel:    "Spotify",
			StartMs:     base + 60_000,
			EndMs:       base + 240_000, // 3m (longest)
			ScreenState: "screen_on",
			AudioOutput: "speaker",
			MediaTitle:  "Middle Song",
		},
		{
			ID:          "m3",
			PackageName: "com.spotify.music",
			AppLabel:    "Spotify",
			StartMs:     base + 240_000,
			EndMs:       base + 300_000, // 1m (tie with m1, A-Z before Zeta)
			ScreenState: "screen_on",
			AudioOutput: "speaker",
			MediaTitle:  "alpha song",
		},
	}

	summary := BuildTimeline(base, base+300_000, 5, nil, nil, media)
	if len(summary.Buckets) != 1 {
		t.Fatalf("len(Buckets) = %d, want 1", len(summary.Buckets))
	}
	want := []string{
		"Spotify: Middle Song",
		"Spotify: alpha song",
		"Spotify: Zeta Song",
	}
	got := summary.Buckets[0].MediaTitles
	if len(got) != len(want) {
		t.Fatalf("MediaTitles = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("MediaTitles[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}

func TestAttachHealthAndMissedCheckinsSub15MinIntervals(t *testing.T) {
	base := int64(1700000000000)
	minMs := int64(60 * 1000)

	t.Run("5-minute Android interval flags missed checkins after 10 minutes", func(t *testing.T) {
		summary := BuildTimeline(base, base+20*minMs, 5, nil, nil, nil)
		hbs := []model.Heartbeat{
			{
				DeviceID:                  "phone-5m",
				TimestampMs:               base,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				ReportIntervalMinutes:     5,
				Platform:                  "android",
				DeviceClass:               "mobile",
			},
		}
		checkins := []model.ServerCheckin{
			{DeviceID: "phone-5m", ReceivedAtMs: base, Endpoint: "report"},
			{DeviceID: "phone-5m", ReceivedAtMs: base + 16*minMs, Endpoint: "report"},
		}
		AttachHealth(&summary, hbs, checkins, "phone-5m")
		AttachMissedCheckins(&summary, hbs, checkins, base+20*minMs)

		// Expected at base+5m (overdue at +10m) and base+10m (overdue at +15m) before checkin at +16m.
		if summary.TotalMissedCheckins != 2 {
			t.Fatalf("TotalMissedCheckins = %d, want 2", summary.TotalMissedCheckins)
		}
	})

	t.Run("1-minute desktop interval does not pad coverage to 15 minutes", func(t *testing.T) {
		summary := BuildTimeline(base, base+20*minMs, 1, nil, nil, nil)
		hbs := []model.Heartbeat{
			{
				DeviceID:                  "linux-1m",
				TimestampMs:               base + 15*minMs,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				ReportIntervalMinutes:     1,
				Platform:                  "linux",
				DeviceClass:               "desktop",
			},
		}
		AttachHealth(&summary, hbs, nil, "linux-1m")

		// Coverage is [14m, 20m) = 6 buckets, leaving [0m, 14m) = 14 buckets missing.
		if summary.AliveBuckets != 6 || summary.MissingBuckets != 14 {
			t.Fatalf("AliveBuckets=%d MissingBuckets=%d, want 6 and 14", summary.AliveBuckets, summary.MissingBuckets)
		}
	})
}

func TestBuildDeviceTimelines(t *testing.T) {
	const base int64 = 1700000000000
	const minMs int64 = 60 * 1000

	t.Run("empty or single device returns nil", func(t *testing.T) {
		if got := BuildDeviceTimelines(base, base+20*minMs, 5, base+20*minMs, nil, nil, nil, nil, nil, nil, nil, nil, nil); got != nil {
			t.Fatalf("expected nil for empty deviceIDs, got %+v", got)
		}
		if got := BuildDeviceTimelines(base, base+20*minMs, 5, base+20*minMs, []string{"dev-a"}, nil, nil, nil, nil, nil, nil, nil, nil); got != nil {
			t.Fatalf("expected nil for single deviceID, got %+v", got)
		}
	})

	t.Run("multi-device isolates sessions, health, and tamper events", func(t *testing.T) {
		apps := []model.AppSession{
			{ID: "a-scr", DeviceID: "dev-a", PackageName: "_screen_", StartMs: base, EndMs: base + 10*minMs, Category: "screen_on"},
			{ID: "a-fg", DeviceID: "dev-a", PackageName: "com.alpha", AppLabel: "Alpha", StartMs: base, EndMs: base + 6*minMs, Category: "foreground"},
			{ID: "b-fg", DeviceID: "dev-b", PackageName: "com.beta", AppLabel: "Beta", StartMs: base + 5*minMs, EndMs: base + 9*minMs, Category: "foreground"},
			{ID: "c-fg", DeviceID: "dev-c", PackageName: "com.other", AppLabel: "Other", StartMs: base, EndMs: base + 10*minMs, Category: "foreground"},
		}
		pips := []model.PipSession{
			{ID: "a-pip", DeviceID: "dev-a", PipPackage: "com.yt", PipAppLabel: "YouTube", UnderPackage: "com.alpha", StartMs: base + minMs, EndMs: base + 4*minMs, Source: "accessibility"},
		}
		media := []model.MediaSession{
			{ID: "a-med", DeviceID: "dev-a", PackageName: "com.spotify", AppLabel: "Spotify", StartMs: base + 10*minMs, EndMs: base + 15*minMs, ScreenState: "locked", AudioOutput: "earphones_bt"},
		}
		hotspots := []model.HotspotSession{
			{ID: "a-hs", DeviceID: "dev-a", StartMs: base, EndMs: base + 5*minMs},
		}
		hbs := []model.Heartbeat{
			{
				DeviceID:                  "dev-a",
				TimestampMs:               base + 2*minMs,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
			},
			{
				DeviceID:                  "dev-b",
				TimestampMs:               base + 6*minMs,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
			},
		}
		checkins := []model.ServerCheckin{
			{DeviceID: "dev-a", ReceivedAtMs: base + 2*minMs, Endpoint: "report"},
			{DeviceID: "dev-a", ReceivedAtMs: base + 12*minMs, Endpoint: "ping"},
			{DeviceID: "dev-b", ReceivedAtMs: base + 6*minMs, Endpoint: "report"},
		}
		tampers := []model.TamperEvent{
			{ID: 1, DeviceID: "dev-a", EventType: "sig_invalid", Details: "bad sig", TimestampMs: base + 3*minMs},
			{ID: 2, DeviceID: "dev-c", EventType: "sig_invalid", Details: "ignored", TimestampMs: base + 3*minMs},
		}

		timelines := BuildDeviceTimelines(
			base, base+20*minMs, 5, base+20*minMs,
			[]string{"dev-a", "dev-b"}, nil,
			apps, pips, media, hotspots, hbs, checkins, tampers,
		)
		if len(timelines) != 2 {
			t.Fatalf("len(timelines) = %d, want 2", len(timelines))
		}

		ta := timelines[0]
		if ta.DeviceID != "dev-a" {
			t.Fatalf("timelines[0].DeviceID = %q, want dev-a", ta.DeviceID)
		}
		if ta.TotalScreenOnMs != 10*minMs || ta.TotalForegroundMs != 6*minMs || ta.TotalPipMs != 3*minMs || ta.TotalLockedMediaMs != 5*minMs || ta.TotalHotspotMs != 5*minMs {
			t.Fatalf("unexpected dev-a totals: %+v", ta)
		}
		if ta.TotalHeartbeats != 1 || ta.TotalServerCheckins != 2 || ta.TotalTamperEvents != 1 {
			t.Fatalf("unexpected dev-a health/tamper counts: hb=%d ck=%d tamper=%d", ta.TotalHeartbeats, ta.TotalServerCheckins, ta.TotalTamperEvents)
		}
		if len(ta.AppTotals) != 1 || ta.AppTotals[0].PackageName != "com.alpha" {
			t.Fatalf("unexpected dev-a AppTotals: %+v", ta.AppTotals)
		}

		tb := timelines[1]
		if tb.DeviceID != "dev-b" {
			t.Fatalf("timelines[1].DeviceID = %q, want dev-b", tb.DeviceID)
		}
		if tb.TotalScreenOnMs != 0 || tb.TotalForegroundMs != 4*minMs || tb.TotalPipMs != 0 || tb.TotalLockedMediaMs != 0 || tb.TotalHotspotMs != 0 {
			t.Fatalf("unexpected dev-b totals: %+v", tb)
		}
		if tb.TotalHeartbeats != 1 || tb.TotalServerCheckins != 1 || tb.TotalTamperEvents != 0 {
			t.Fatalf("unexpected dev-b health/tamper counts: hb=%d ck=%d tamper=%d", tb.TotalHeartbeats, tb.TotalServerCheckins, tb.TotalTamperEvents)
		}
		if len(tb.AppTotals) != 1 || tb.AppTotals[0].PackageName != "com.beta" {
			t.Fatalf("unexpected dev-b AppTotals: %+v", tb.AppTotals)
		}
	})

	t.Run("irregularDeviceIDs marks uncovered buckets inactive without missed checkins", func(t *testing.T) {
		hbs := []model.Heartbeat{
			{
				DeviceID:                  "dev-reg",
				TimestampMs:               base,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				ReportIntervalMinutes:     5,
			},
			{
				DeviceID:                  "dev-irreg",
				TimestampMs:               base,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				ReportIntervalMinutes:     5,
			},
		}
		checkins := []model.ServerCheckin{
			{DeviceID: "dev-reg", ReceivedAtMs: base, Endpoint: "report"},
			{DeviceID: "dev-irreg", ReceivedAtMs: base, Endpoint: "report"},
		}

		timelines := BuildDeviceTimelines(
			base, base+30*minMs, 5, base+30*minMs,
			[]string{"dev-reg", "dev-irreg"}, []string{"dev-irreg"},
			nil, nil, nil, nil, hbs, checkins, nil,
		)
		if len(timelines) != 2 {
			t.Fatalf("len(timelines) = %d, want 2", len(timelines))
		}

		reg := timelines[0]
		irreg := timelines[1]
		if reg.Buckets[5].Status != "missing" {
			t.Fatalf("dev-reg last bucket status = %q, want missing", reg.Buckets[5].Status)
		}
		if reg.TotalMissedCheckins == 0 {
			t.Fatalf("expected dev-reg to record missed checkins")
		}
		if irreg.Buckets[5].Status != "inactive" {
			t.Fatalf("dev-irreg last bucket status = %q, want inactive", irreg.Buckets[5].Status)
		}
		if irreg.TotalMissedCheckins != 0 {
			t.Fatalf("dev-irreg TotalMissedCheckins = %d, want 0", irreg.TotalMissedCheckins)
		}
	})
}
