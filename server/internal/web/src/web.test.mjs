import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import vm from "node:vm";

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const staticDir = path.resolve(__dirname, "..", "static");

function loadBrowserBundle(filename) {
	const code = fs.readFileSync(path.join(staticDir, filename), "utf8");
	const sandbox = {
		TextEncoder,
		Date,
		Math,
		Number,
		String,
		Array,
		Object,
		RegExp,
		Error,
		Infinity,
		parseInt,
	};
	sandbox.globalThis = sandbox;
	sandbox.window = sandbox;
	vm.runInNewContext(code, sandbox, { filename });
	return sandbox;
}

const helpersSandbox = loadBrowserBundle("helpers.js");
const qrSandbox = loadBrowserBundle("qr.js");

const H = helpersSandbox.PhoneMonHelpers;
const QR = qrSandbox.PhoneMonQR;

test("bundles export PhoneMonHelpers and PhoneMonQR globals", () => {
	assert.ok(H, "PhoneMonHelpers must exist");
	assert.ok(QR, "PhoneMonQR must exist");
	assert.equal(typeof H.classifyReportFreshness, "function");
	assert.equal(typeof H.isDesktopInactiveHeartbeat, "function");
	assert.equal(typeof QR.renderSvg, "function");
});

test("classifyReportFreshness handles missing, future, and exact threshold boundaries", () => {
	const now = 1_700_000_000_000;
	const min = 60_000;
	const interval = 15; // 15m interval + 5m leeway -> 20m stale, 65m warn

	assert.equal(H.classifyReportFreshness(0, interval, now), "warn");
	assert.equal(H.classifyReportFreshness(-1000, interval, now), "warn");
	assert.equal(H.classifyReportFreshness(Number.NaN, interval, now), "warn");

	// Clock ahead beyond 5-minute leeway returns stale.
	assert.equal(H.classifyReportFreshness(now + 5 * min, interval, now), "ok");
	assert.equal(
		H.classifyReportFreshness(now + 5 * min + 1, interval, now),
		"stale",
	);

	// Exact 1-missed check-in boundary (interval + 5m leeway = 20m).
	assert.equal(H.classifyReportFreshness(now - 20 * min, interval, now), "ok");
	assert.equal(
		H.classifyReportFreshness(now - 20 * min - 1, interval, now),
		"stale",
	);

	// Exact 4-missed check-ins boundary (4 * interval + 5m leeway = 65m).
	assert.equal(
		H.classifyReportFreshness(now - 65 * min, interval, now),
		"stale",
	);
	assert.equal(
		H.classifyReportFreshness(now - 65 * min - 1, interval, now),
		"warn",
	);

	// Custom 30-minute interval: stale > 35m, warn > 125m.
	assert.equal(H.classifyReportFreshness(now - 35 * min, 30, now), "ok");
	assert.equal(H.classifyReportFreshness(now - 35 * min - 1, 30, now), "stale");
	assert.equal(H.classifyReportFreshness(now - 125 * min, 30, now), "stale");
	assert.equal(H.classifyReportFreshness(now - 125 * min - 1, 30, now), "warn");

	// Sub-15m intervals: 5-minute Android (stale > 10m, warn > 25m) and 1-minute desktop (stale > 6m, warn > 9m).
	assert.equal(H.classifyReportFreshness(now - 10 * min, 5, now), "ok");
	assert.equal(H.classifyReportFreshness(now - 10 * min - 1, 5, now), "stale");
	assert.equal(H.classifyReportFreshness(now - 25 * min, 5, now), "stale");
	assert.equal(H.classifyReportFreshness(now - 25 * min - 1, 5, now), "warn");

	assert.equal(H.classifyReportFreshness(now - 6 * min, 1, now), "ok");
	assert.equal(H.classifyReportFreshness(now - 6 * min - 1, 1, now), "stale");
	assert.equal(H.classifyReportFreshness(now - 9 * min, 1, now), "stale");
	assert.equal(H.classifyReportFreshness(now - 9 * min - 1, 1, now), "warn");
});

test("minReportIntervalForDevice and resolveDeviceVersion handle desktop and mobile devices", () => {
	assert.equal(H.minReportIntervalForDevice({ platform: "linux" }), 1);
	assert.equal(H.minReportIntervalForDevice({ platform: "windows" }), 1);
	assert.equal(H.minReportIntervalForDevice({ device_class: "desktop" }), 1);
	assert.equal(
		H.minReportIntervalForDevice({ latest_heartbeat: { platform: "windows" } }),
		1,
	);
	assert.equal(H.minReportIntervalForDevice({ platform: "android" }), 5);
	assert.equal(H.minReportIntervalForDevice({}), 5);

	assert.equal(
		H.resolveDeviceVersion({
			app_version: "2026.12.24_1400-abc1234",
			latest_heartbeat: { app_version: "2026.12.20_0900-old0000" },
		}),
		"2026.12.24_1400-abc1234",
	);
	assert.equal(
		H.resolveDeviceVersion({
			latest_heartbeat: { app_version: "2026.12.24_1400-abc1234" },
		}),
		"2026.12.24_1400-abc1234",
	);
	assert.equal(H.resolveDeviceVersion({}), "");
});

test("classifyDeviceVersion compares timestamped, commit-hashed, legacy, and semver versions", () => {
	const cases = [
		["", "2026.12.24_1400-abc1234", "unknown"],
		["2026.12.24_1400-abc1234", "", "unknown"],
		["2026.12.24_1400-abc1234", "2026.12.24_1400-abc1234", "current"],
		["2026.12.20_0900-1111111", "2026.12.24_1400-2222222", "behind"],
		["2026.12.24_1359", "2026.12.24_1400", "behind"],
		["2026.12.24_1405-2222222", "2026.12.24_1400-1111111", "current"],
		// Same commit hash built minutes apart counts as current.
		["2026.12.24_1400-abc1234", "2026.12.24_1402-abc1234", "current"],
		["2026.12.24_1400-ABC1234", "2026.12.24_1402-abc1234", "current"],
		// Same minute with a different commit hash counts as behind.
		["2026.12.24_1400-1111111", "2026.12.24_1400-2222222", "behind"],
		["2026.12.24_1400-1111111", "2026.12.24_1400", "current"],
		// Legacy semver device vs timestamped server.
		["1.0.0", "2026.12.24_1400-abc1234", "behind"],
		["0.2.0-linux", "2026.12.24_1400-abc1234", "behind"],
		["2026.12.24_1400-abc1234", "1.0.0", "current"],
		// Semver fallback.
		["1.0.0", "1.2.0", "behind"],
		["1.2.0", "1.2.0", "current"],
		["1.3.0", "1.2.0", "current"],
		// Leading v prefix tolerated.
		["v2026.12.20_0900-1111111", "v2026.12.24_1400-2222222", "behind"],
		// Unordered opaque strings.
		["custom-a", "custom-b", "unknown"],
		["custom-a", "custom-a", "current"],
	];
	for (const [devVer, srvVer, want] of cases) {
		assert.equal(
			H.classifyDeviceVersion(devVer, srvVer),
			want,
			`classifyDeviceVersion(${JSON.stringify(devVer)}, ${JSON.stringify(srvVer)})`,
		);
	}
});

test("buildCombinedHealthRollup flags devices behind server version as yellow stale issues", () => {
	const now = 1_700_000_000_000;
	const min = 60_000;
	const healthyHb = {
		report_interval_minutes: 15,
		usage_access_granted: true,
		notification_access_granted: true,
		accessibility_enabled: true,
		battery_opt_ignored: true,
	};
	const rollup = H.buildCombinedHealthRollup(
		[
			{
				device_id: "dev-old",
				device_label: "Old Phone",
				last_seen_ms: now - 2 * min,
				paired: true,
				app_version: "2026.12.20_0900-1111111",
				latest_heartbeat: {
					...healthyHb,
					app_version: "2026.12.20_0900-1111111",
				},
			},
			{
				device_id: "dev-current",
				device_label: "Current Linux",
				last_seen_ms: now - 1 * min,
				paired: true,
				app_version: "2026.12.24_1400-abc1234",
				latest_heartbeat: {
					...healthyHb,
					device_class: "desktop",
					platform: "linux",
					app_version: "2026.12.24_1400-abc1234",
				},
			},
		],
		now,
		"2026.12.24_1402-abc1234",
	);
	assert.equal(rollup.totalDevices, 2);
	assert.equal(rollup.healthyCount, 1);
	assert.deepEqual(JSON.parse(JSON.stringify(rollup.issues)), [
		{
			device_id: "dev-old",
			device_name: "Old Phone",
			severity: "stale",
			label: "update available",
		},
	]);
});

test("formatLastSeenText formats never, clock ahead, just now, and elapsed minutes", () => {
	const now = 1_700_000_000_000;
	const min = 60_000;

	assert.equal(H.formatLastSeenText(0, now), "Never");
	assert.equal(H.formatLastSeenText(-50, now), "Never");
	assert.equal(H.formatLastSeenText(now + 6 * min, now), "clock ahead");
	assert.equal(H.formatLastSeenText(now - 30_000, now), "just now");
	assert.equal(H.formatLastSeenText(now - 10 * min, now), "10m ago");
	assert.equal(H.formatLastSeenText(now - 125 * min, now), "2h 5m ago");
});

test("isDesktopInactiveHeartbeat identifies clean desktop inactive sources", () => {
	assert.equal(H.isDesktopInactiveHeartbeat(undefined), false);
	assert.equal(H.isDesktopInactiveHeartbeat({}), false);
	assert.equal(
		H.isDesktopInactiveHeartbeat({
			device_class: "desktop",
			source: "shutdown",
		}),
		true,
	);
	assert.equal(
		H.isDesktopInactiveHeartbeat({
			platform: "linux",
			source: "sleep",
		}),
		true,
	);
	assert.equal(
		H.isDesktopInactiveHeartbeat({
			platform: "windows",
			source: "user_logout",
		}),
		true,
	);
	assert.equal(
		H.isDesktopInactiveHeartbeat({
			device_class: "desktop",
			source: "periodic",
		}),
		false,
	);
	assert.equal(
		H.isDesktopInactiveHeartbeat({
			device_class: "mobile",
			platform: "android",
			source: "shutdown",
		}),
		false,
	);
});

test("aggregateProfileFreshness computes worst severity and device counts across a profile", () => {
	const now = 1_700_000_000_000;
	const min = 60_000;

	const empty = H.aggregateProfileFreshness([], now);
	assert.equal(empty.freshness, "warn");
	assert.equal(empty.newestMs, 0);

	const allOk = H.aggregateProfileFreshness(
		[
			{
				last_seen_ms: now - 2 * min,
				paired: true,
				latest_heartbeat: { report_interval_minutes: 15 },
			},
			{
				last_seen_ms: now - 10 * min,
				paired: true,
				latest_heartbeat: { report_interval_minutes: 15 },
			},
		],
		now,
	);
	assert.equal(allOk.freshness, "ok");
	assert.equal(allOk.overdueCount, 0);
	assert.equal(allOk.staleCount, 0);
	assert.equal(allOk.unpairedCount, 0);
	assert.equal(allOk.newestMs, now - 2 * min);

	// One online device must not mask an offline or unpaired device in the same profile.
	const mixed = H.aggregateProfileFreshness(
		[
			{
				last_seen_ms: now - 1 * min,
				paired: true,
				latest_heartbeat: { report_interval_minutes: 15 },
			},
			{
				last_seen_ms: now - 25 * min,
				paired: true,
				latest_heartbeat: { report_interval_minutes: 15 },
			},
			{
				last_seen_ms: now - 120 * min,
				paired: false,
				latest_heartbeat: { report_interval_minutes: 15 },
			},
		],
		now,
	);
	assert.equal(mixed.freshness, "warn");
	assert.equal(mixed.overdueCount, 1);
	assert.equal(mixed.staleCount, 1);
	assert.equal(mixed.staleOrOverdueCount, 2);
	assert.equal(mixed.unpairedCount, 1);
	assert.equal(mixed.newestMs, now - 1 * min);

	// A cleanly shut-down desktop does not mark a multi-device profile overdue.
	const phonePlusOffDesktop = H.aggregateProfileFreshness(
		[
			{
				last_seen_ms: now - 5 * min,
				paired: true,
				latest_heartbeat: { report_interval_minutes: 15 },
			},
			{
				last_seen_ms: now - 12 * 60 * min,
				paired: true,
				latest_heartbeat: {
					report_interval_minutes: 15,
					device_class: "desktop",
					platform: "linux",
					source: "shutdown",
				},
			},
		],
		now,
	);
	assert.equal(phonePlusOffDesktop.freshness, "ok");
	assert.equal(phonePlusOffDesktop.overdueCount, 0);
	assert.equal(phonePlusOffDesktop.staleCount, 0);
});

test("freshness helpers fall back to device report_interval_minutes when heartbeat omits it", () => {
	const now = 1_700_000_000_000;
	const min = 60_000;

	// With a 60-minute device interval (stale > 65m), 40m ago is ok even without a heartbeat interval.
	const aggDeviceInterval = H.aggregateProfileFreshness(
		[
			{
				last_seen_ms: now - 40 * min,
				paired: true,
				report_interval_minutes: 60,
			},
		],
		now,
	);
	assert.equal(aggDeviceInterval.freshness, "ok");

	// Heartbeat interval takes precedence over device-level interval when present.
	const aggHbWins = H.aggregateProfileFreshness(
		[
			{
				last_seen_ms: now - 40 * min,
				paired: true,
				report_interval_minutes: 60,
				latest_heartbeat: { report_interval_minutes: 15 },
			},
		],
		now,
	);
	assert.equal(aggHbWins.freshness, "stale");

	// When neither heartbeat nor device specifies an interval, default 15m applies (40m ago is stale).
	const aggDefault = H.aggregateProfileFreshness(
		[
			{
				last_seen_ms: now - 40 * min,
				paired: true,
			},
		],
		now,
	);
	assert.equal(aggDefault.freshness, "stale");

	// buildCombinedHealthRollup also falls back to device report_interval_minutes.
	const rollup = H.buildCombinedHealthRollup(
		[
			{
				device_id: "dev-60m",
				device_label: "Long Interval Device",
				last_seen_ms: now - 40 * min,
				paired: true,
				report_interval_minutes: 60,
			},
		],
		now,
	);
	assert.equal(rollup.totalDevices, 1);
	assert.equal(rollup.healthyCount, 1);
	assert.equal(rollup.issues.length, 0);
});

test("isEmptyFutureBucket returns true only for empty future buckets", () => {
	const now = 1_700_000_000_000;
	const futureStart = now + 60_000;
	const pastStart = now - 60_000;

	const emptyFuture = {
		start_ms: futureStart,
		status: "missing",
		screen_on_ms: 0,
		foreground_ms: 0,
		pip_ms: 0,
		locked_media_ms: 0,
		hotspot_ms: 0,
		heartbeat_count: 0,
		server_checkin_count: 0,
		missed_checkin: false,
		tamper_events: [],
	};

	assert.equal(H.isEmptyFutureBucket(emptyFuture, now), true);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, start_ms: pastStart }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, status: "alive" }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, status: "degraded" }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, tamper_events: [{ id: 1 }] }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, missed_checkin: true }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, heartbeat_count: 1 }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, server_checkin_count: 1 }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, screen_on_ms: 5000 }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, foreground_ms: 5000 }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, pip_ms: 1000 }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, locked_media_ms: 1000 }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket({ ...emptyFuture, hotspot_ms: 1000 }, now),
		false,
	);
	assert.equal(
		H.isEmptyFutureBucket(
			{ ...emptyFuture, apps: { "com.example": 1000 } },
			now,
		),
		false,
	);
});

test("escapeHtml neutralizes HTML and attribute XSS vectors", () => {
	assert.equal(
		H.escapeHtml('<script>alert("xss")</script>'),
		"&lt;script&gt;alert(&quot;xss&quot;)&lt;/script&gt;",
	);
	assert.equal(H.escapeHtml(`a & 'b'`), "a &amp; &#39;b&#39;");
	assert.equal(H.escapeHtml(null), "");
	assert.equal(H.escapeHtml(undefined), "");
	assert.equal(H.escapeHtml(42), "42");
});

test("fmtMinutes and fmtDuration format boundary and negative values", () => {
	assert.equal(H.fmtMinutes(-5), "0m");
	assert.equal(H.fmtMinutes(0), "0m");
	assert.equal(H.fmtMinutes(59), "59m");
	assert.equal(H.fmtMinutes(60), "1h");
	assert.equal(H.fmtMinutes(379), "6h 19m");
	assert.equal(H.fmtMinutes(1440), "1d");
	assert.equal(H.fmtMinutes(1505), "1d 1h 5m");
	assert.equal(H.fmtMinutes(Number.NaN), "0m");

	assert.equal(H.fmtDuration(undefined), "0m");
	assert.equal(H.fmtDuration(-1000), "0m");
	assert.equal(H.fmtDuration(0), "0m");
	assert.equal(H.fmtDuration(45_000), "45s");
	assert.equal(H.fmtDuration(60_000), "1m");
	assert.equal(H.fmtDuration(95_000), "1m 35s");
	assert.equal(H.fmtDuration(59 * 60_000), "59m");
	assert.equal(H.fmtDuration(60 * 60_000), "1h");
	assert.equal(H.fmtDuration(379 * 60_000), "6h 19m");
	assert.equal(H.fmtDuration(1440 * 60_000), "1d");
	assert.equal(H.fmtDuration(1505 * 60_000), "1d 1h 5m");
});

test("parseLocalDayRange and shiftLocalISO handle 1d, 7d, rollover, and invalid dates", () => {
	const oneDay = H.parseLocalDayRange("2026-06-15", 1);
	assert.ok(oneDay);
	assert.equal(oneDay.end - oneDay.start, 24 * 60 * 60 * 1000);

	const sevenDays = H.parseLocalDayRange("2026-06-15", 7);
	assert.ok(sevenDays);
	assert.equal(sevenDays.end - sevenDays.start, 7 * 24 * 60 * 60 * 1000);

	assert.equal(H.parseLocalDayRange("2026-02-30", 1), null);
	assert.equal(H.parseLocalDayRange("not-a-date", 1), null);
	assert.equal(H.parseLocalDayRange("", 1), null);

	assert.equal(H.shiftLocalISO("2026-06-15", -1), "2026-06-14");
	assert.equal(H.shiftLocalISO("2026-06-15", 1), "2026-06-16");
	assert.equal(H.shiftLocalISO("2026-01-01", -1), "2025-12-31");
	assert.equal(H.shiftLocalISO("2026-02-30", 1), null);
	assert.equal(H.shiftLocalISO("bad", 1), null);
});

test("validateAutoRefreshMinutes accepts allowed values and rejects invalid or oversized inputs", () => {
	const allowed = [0, 5, 10, 15, 30, 60, 120, 240, 480];
	assert.equal(H.validateAutoRefreshMinutes("0", allowed, 15), 0);
	assert.equal(H.validateAutoRefreshMinutes("5", allowed, 15), 5);
	assert.equal(H.validateAutoRefreshMinutes("480", allowed, 15), 480);
	assert.equal(H.validateAutoRefreshMinutes("7", allowed, 15), 15);
	assert.equal(H.validateAutoRefreshMinutes("35792", allowed, 15), 15);
	assert.equal(H.validateAutoRefreshMinutes("abc", allowed, 15), 15);
	assert.equal(H.validateAutoRefreshMinutes(null, allowed, 15), 15);
	assert.equal(H.validateAutoRefreshMinutes("", allowed, 15), 15);
	assert.equal(H.validateAutoRefreshMinutes(-10, allowed, 15), 15);
});

test("shouldPersistPairIngestUrl clears default or empty URLs and normalizes custom URLs", () => {
	const defUrl = "https://mon.example.com/ingest/v1";
	assert.equal(H.shouldPersistPairIngestUrl("", defUrl), null);
	assert.equal(H.shouldPersistPairIngestUrl("   ", defUrl), null);
	assert.equal(
		H.shouldPersistPairIngestUrl(
			"https://MON.EXAMPLE.COM/ingest/v1///",
			defUrl,
		),
		null,
	);
	assert.equal(
		H.shouldPersistPairIngestUrl(
			" https://custom.example.com/ingest/v1/ ",
			defUrl,
		),
		"https://custom.example.com/ingest/v1",
	);
});

test("canStepForwardPeriod blocks stepping into future periods and future days", () => {
	const step = 15 * 60_000;
	const now = 1_700_000_000_000;
	const buckets = [
		{ start_ms: now - 2 * step, end_ms: now - step },
		{ start_ms: now - step, end_ms: now + 10_000 },
		{ start_ms: now + 10_000, end_ms: now + step + 10_000 },
	];
	// Can step from past bucket into current in-progress bucket.
	assert.equal(
		H.canStepForwardPeriod(buckets, 0, "2026-06-15", "2026-06-15", now),
		true,
	);
	// Cannot step from current bucket into a future-starting bucket.
	assert.equal(
		H.canStepForwardPeriod(buckets, 1, "2026-06-15", "2026-06-15", now),
		false,
	);
	// Cannot step past the last bucket when on today.
	assert.equal(
		H.canStepForwardPeriod(buckets, 2, "2026-06-15", "2026-06-15", now),
		false,
	);

	const pastBuckets = [
		{ start_ms: now - 4 * step, end_ms: now - 3 * step },
		{ start_ms: now - 3 * step, end_ms: now - 2 * step },
	];
	// Can step past the last bucket on a past day (crosses into next day).
	assert.equal(
		H.canStepForwardPeriod(pastBuckets, 1, "2026-06-14", "2026-06-15", now),
		true,
	);
	// Cannot step past the last bucket when already on today even if bucket ended.
	assert.equal(
		H.canStepForwardPeriod(pastBuckets, 1, "2026-06-15", "2026-06-15", now),
		false,
	);
	// Out-of-range indices return false.
	assert.equal(
		H.canStepForwardPeriod(pastBuckets, -1, "2026-06-14", "2026-06-15", now),
		false,
	);
	assert.equal(
		H.canStepForwardPeriod(pastBuckets, 5, "2026-06-14", "2026-06-15", now),
		false,
	);
});

test("findContiguousBucketIndex selects exact prior or next period across day rollovers", () => {
	const buckets = [
		{ start_ms: 1000, end_ms: 2000 },
		{ start_ms: 2000, end_ms: 3000 },
		{ start_ms: 3000, end_ms: 4000 },
	];
	// 1-day backward rollover matches the last bucket of the prior day.
	assert.equal(
		H.findContiguousBucketIndex(buckets, { mode: "prev", boundaryMs: 4000 }),
		2,
	);
	// 7-day backward rollover matches the exact contiguous bucket.
	assert.equal(
		H.findContiguousBucketIndex(buckets, { mode: "prev", boundaryMs: 3000 }),
		1,
	);
	// Missing exact match falls back to last bucket for prev and first bucket for next.
	assert.equal(
		H.findContiguousBucketIndex(buckets, { mode: "prev", boundaryMs: 9999 }),
		2,
	);
	assert.equal(
		H.findContiguousBucketIndex(buckets, { mode: "next", boundaryMs: 1000 }),
		0,
	);
	assert.equal(
		H.findContiguousBucketIndex(buckets, { mode: "next", boundaryMs: 2000 }),
		1,
	);
	assert.equal(
		H.findContiguousBucketIndex(buckets, { mode: "next", boundaryMs: 9999 }),
		0,
	);
	assert.equal(
		H.findContiguousBucketIndex([], { mode: "prev", boundaryMs: 1000 }),
		-1,
	);
});

test("findLastNonFutureBucketIndex returns the last bucket starting at or before now", () => {
	const now = 5000;
	assert.equal(
		H.findLastNonFutureBucketIndex(
			[
				{ start_ms: 1000, end_ms: 2000 },
				{ start_ms: 4000, end_ms: 6000 },
				{ start_ms: 6000, end_ms: 8000 },
			],
			now,
		),
		1,
	);
	assert.equal(
		H.findLastNonFutureBucketIndex([{ start_ms: 6000, end_ms: 8000 }], now),
		-1,
	);
	assert.equal(H.findLastNonFutureBucketIndex([], now), -1);
});

test("toggleTimelineLock locks clicked bucket, switches lock to another bucket, and unlocks on second click", () => {
	assert.equal(H.toggleTimelineLock(-1, 5), 5);
	assert.equal(H.toggleTimelineLock(5, 8), 8);
	assert.equal(H.toggleTimelineLock(8, 8), -1);
	assert.equal(H.toggleTimelineLock(5, -1), -1);
	assert.equal(H.toggleTimelineLock(-1, Number.NaN), -1);
});

test("getHoldRepeatTiming returns accessible standard and reduced-motion intervals", () => {
	assert.deepEqual(
		{ ...H.getHoldRepeatTiming("period", false) },
		{ initialDelayMs: 400, repeatIntervalMs: 100 },
	);
	assert.deepEqual(
		{ ...H.getHoldRepeatTiming("period", true) },
		{ initialDelayMs: 400, repeatIntervalMs: 350 },
	);
	assert.deepEqual(
		{ ...H.getHoldRepeatTiming("day", false) },
		{ initialDelayMs: 400, repeatIntervalMs: 350 },
	);
	assert.deepEqual(
		{ ...H.getHoldRepeatTiming("day", true) },
		{ initialDelayMs: 400, repeatIntervalMs: 500 },
	);
});

test("PhoneMonQR.renderSvg handles Version 1, Version 12 boundary, overflow, and ariaLabel escaping", () => {
	const v1Svg = QR.renderSvg("hello", 200);
	assert.match(
		v1Svg,
		/^<svg xmlns="http:\/\/www\.w3\.org\/2000\/svg" viewBox="0 0 29 29" width="200" height="200" role="img" aria-label="Device pairing QR code" class="qr-svg">/,
	);
	assert.match(v1Svg, /<\/svg>$/);

	// Version 12 EC Level M holds 287 UTF-8 bytes (290 data codewords minus 3 header/length bytes).
	const maxPayload = "a".repeat(287);
	const v12Svg = QR.renderSvg(maxPayload, 212, "Settings unlock QR code");
	// Version 12 size = 12 * 4 + 17 = 65; plus 4-module quiet zone on each side = 73.
	assert.match(v12Svg, /viewBox="0 0 73 73"/);
	assert.match(v12Svg, /aria-label="Settings unlock QR code"/);

	// Overflow beyond 287 bytes must throw.
	assert.throws(
		() => QR.renderSvg("a".repeat(288), 212),
		/exceeds supported length/,
	);

	// Custom ariaLabel must escape HTML attribute special characters.
	const escapedSvg = QR.renderSvg("test", 180, 'Unlock "A" & <B>');
	assert.match(escapedSvg, /aria-label="Unlock &quot;A&quot; &amp; &lt;B&gt;"/);
});

test("mergeMediaSessionsForDisplay merges alternating locked/unlocked segments by track and merges purely locked playlists across tracks", () => {
	const t0 = 1_700_000_000_000;
	const sec = 1000;

	// Netflix-style alternating unlocked/locked on the same episode plus a 3s next-episode start.
	const netflix = H.mergeMediaSessionsForDisplay([
		{
			id: "n1",
			device_id: "xiaomi-17t",
			package_name: "com.netflix.mediaclient",
			app_label: "Netflix",
			start_ms: t0,
			end_ms: t0 + 300 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
			media_title: "The One with the Worst Best Man Ever",
			media_artist: "S4:E22",
		},
		{
			id: "n2",
			device_id: "xiaomi-17t",
			package_name: "com.netflix.mediaclient",
			app_label: "Netflix",
			start_ms: t0 + 300 * sec,
			end_ms: t0 + 335 * sec,
			screen_state: "locked",
			audio_output: "earphones_bt",
			media_title: "The One with the Worst Best Man Ever",
			media_artist: "S4:E22",
		},
		{
			id: "n3",
			device_id: "xiaomi-17t",
			package_name: "com.netflix.mediaclient",
			app_label: "Netflix",
			start_ms: t0 + 335 * sec,
			end_ms: t0 + 780 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
			media_title: "The One with the Worst Best Man Ever",
			media_artist: "S4:E22",
		},
		{
			id: "n4",
			device_id: "xiaomi-17t",
			package_name: "com.netflix.mediaclient",
			app_label: "Netflix",
			start_ms: t0 + 780 * sec,
			end_ms: t0 + 795 * sec,
			screen_state: "locked",
			audio_output: "earphones_bt",
			media_title: "The One with the Worst Best Man Ever",
			media_artist: "S4:E22",
		},
		{
			id: "n5",
			device_id: "xiaomi-17t",
			package_name: "com.netflix.mediaclient",
			app_label: "Netflix",
			start_ms: t0 + 795 * sec,
			end_ms: t0 + 1046 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
			media_title: "The One with the Worst Best Man Ever",
			media_artist: "S4:E22",
		},
		{
			id: "n6",
			device_id: "xiaomi-17t",
			package_name: "com.netflix.mediaclient",
			app_label: "Netflix",
			start_ms: t0 + 1046 * sec,
			end_ms: t0 + 1049 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
			media_title: "The One with Ross's Wedding: Part 1",
			media_artist: "S4:E23",
		},
	]);

	assert.equal(netflix.length, 2);
	assert.equal(netflix[0].screen_state, "screen_on");
	assert.equal(netflix[0].duration_ms, 3 * sec);
	assert.equal(netflix[0].unlocked_ms, 3 * sec);
	assert.equal(netflix[0].locked_ms, 0);
	assert.deepEqual(
		[...netflix[0].tracks],
		["The One with Ross's Wedding: Part 1 — S4:E23"],
	);

	assert.equal(netflix[1].screen_state, "mixed");
	assert.equal(netflix[1].start_ms, t0);
	assert.equal(netflix[1].end_ms, t0 + 1046 * sec);
	assert.equal(netflix[1].duration_ms, 1046 * sec);
	assert.equal(netflix[1].locked_ms, 50 * sec);
	assert.equal(netflix[1].unlocked_ms, 996 * sec);
	assert.equal(netflix[1].merged_count, 5);

	// Purely locked playlist merges across tracks into one locked row.
	const lockedPlaylist = H.mergeMediaSessionsForDisplay([
		{
			id: "m1",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0,
			end_ms: t0 + 300 * sec,
			screen_state: "locked",
			audio_output: "earphones_bt",
			media_title: "Song A",
			media_artist: "Artist 1",
		},
		{
			id: "m2",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 300 * sec,
			end_ms: t0 + 600 * sec,
			screen_state: "locked",
			audio_output: "speaker",
			media_title: "Song B",
			media_artist: "Artist 2",
		},
	]);

	assert.equal(lockedPlaylist.length, 1);
	assert.equal(lockedPlaylist[0].screen_state, "locked");
	assert.equal(lockedPlaylist[0].duration_ms, 600 * sec);
	assert.equal(lockedPlaylist[0].locked_ms, 600 * sec);
	assert.equal(lockedPlaylist[0].unlocked_ms, 0);
	assert.equal(lockedPlaylist[0].merged_count, 2);
	assert.deepEqual(
		[...lockedPlaylist[0].audio_outputs],
		["earphones_bt", "speaker"],
	);
	assert.deepEqual(
		[...lockedPlaylist[0].tracks],
		["Song A — Artist 1", "Song B — Artist 2"],
	);
});

test("mergeMediaSessionsForDisplay enforces strict < 1 min silence gap and never overlaps across tracks", () => {
	const t0 = 1_700_000_000_000;
	const sec = 1000;

	// Silence gap of 59,999 ms merges.
	const underOneMin = H.mergeMediaSessionsForDisplay([
		{
			id: "a1",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0,
			end_ms: t0 + 60 * sec,
			screen_state: "locked",
			audio_output: "speaker",
		},
		{
			id: "a2",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 120 * sec - 1,
			end_ms: t0 + 180 * sec,
			screen_state: "locked",
			audio_output: "speaker",
		},
	]);
	assert.equal(underOneMin.length, 1);
	// Silence gap is excluded; only actual session durations are summed.
	assert.equal(underOneMin[0].duration_ms, 60 * sec + (60 * sec + 1));
	assert.equal(underOneMin[0].locked_ms, 60 * sec + (60 * sec + 1));
	assert.equal(underOneMin[0].unlocked_ms, 0);

	// Exact 60,000 ms silence gap does not merge.
	const exactOneMin = H.mergeMediaSessionsForDisplay([
		{
			id: "b1",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0,
			end_ms: t0 + 60 * sec,
			screen_state: "locked",
			audio_output: "speaker",
		},
		{
			id: "b2",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 120 * sec,
			end_ms: t0 + 180 * sec,
			screen_state: "locked",
			audio_output: "speaker",
		},
	]);
	assert.equal(exactOneMin.length, 2);
	assert.equal(exactOneMin[0].start_ms, t0 + 120 * sec);
	assert.equal(exactOneMin[1].start_ms, t0);

	// An unlocked track between two purely locked tracks keeps all three non-overlapping.
	const noBridge = H.mergeMediaSessionsForDisplay([
		{
			id: "c1",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0,
			end_ms: t0 + 60 * sec,
			screen_state: "locked",
			audio_output: "speaker",
			media_title: "Song 1",
		},
		{
			id: "c2",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 60 * sec,
			end_ms: t0 + 80 * sec,
			screen_state: "screen_on",
			audio_output: "speaker",
			media_title: "Song 2",
		},
		{
			id: "c3",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 80 * sec,
			end_ms: t0 + 140 * sec,
			screen_state: "locked",
			audio_output: "speaker",
			media_title: "Song 3",
		},
	]);
	assert.equal(noBridge.length, 3);
	assert.equal(noBridge[0].tracks[0], "Song 3");
	assert.equal(noBridge[1].tracks[0], "Song 2");
	assert.equal(noBridge[2].tracks[0], "Song 1");
});

test("mergeMediaSessionsForDisplay chains lock/unlock alternation on the same app/track while keeping different apps separate", () => {
	const t0 = 1_700_000_000_000;
	const sec = 1000;
	const merged = H.mergeMediaSessionsForDisplay([
		// Unsorted input order to verify chronological grouping.
		{
			id: "s5",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 240 * sec,
			end_ms: t0 + 300 * sec,
			screen_state: "locked",
			audio_output: "earphones_bt",
		},
		{
			id: "s1",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0,
			end_ms: t0 + 100 * sec,
			screen_state: "locked",
			audio_output: "earphones_bt",
		},
		{
			id: "s2",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 100 * sec,
			end_ms: t0 + 130 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
		},
		{
			id: "s3",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 130 * sec,
			end_ms: t0 + 200 * sec,
			screen_state: "locked",
			audio_output: "earphones_bt",
		},
		{
			id: "s4",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 200 * sec,
			end_ms: t0 + 240 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
		},
		{
			id: "s6",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 300 * sec,
			end_ms: t0 + 330 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
		},
		// Different app in the middle is neither merged nor absorbed.
		{
			id: "yt1",
			package_name: "com.google.android.youtube",
			app_label: "YouTube",
			start_ms: t0 + 105 * sec,
			end_ms: t0 + 125 * sec,
			screen_state: "screen_on",
			audio_output: "speaker",
		},
	]);

	assert.equal(merged.length, 2);
	// Sorted descending by start_ms: yt1 (105s), merged Spotify mixed (0s).
	assert.equal(merged[0].package_name, "com.google.android.youtube");
	assert.equal(merged[0].screen_state, "screen_on");
	assert.equal(merged[0].duration_ms, 20 * sec);
	assert.equal(merged[0].unlocked_ms, 20 * sec);
	assert.equal(merged[0].locked_ms, 0);

	assert.equal(merged[1].package_name, "com.spotify.music");
	assert.equal(merged[1].screen_state, "mixed");
	assert.equal(merged[1].start_ms, t0);
	assert.equal(merged[1].end_ms, t0 + 330 * sec);
	assert.equal(merged[1].duration_ms, 330 * sec);
	assert.equal(merged[1].locked_ms, 230 * sec);
	assert.equal(merged[1].unlocked_ms, 100 * sec);
	assert.equal(merged[1].merged_count, 6);

	assert.deepEqual([...H.mergeMediaSessionsForDisplay([])], []);
});

test("aggregateProfileFreshness treats irregular_checkins devices as ok even when last_seen_ms is old", () => {
	const now = 1_700_100_000_000;
	const agg = H.aggregateProfileFreshness(
		[
			{
				last_seen_ms: now - 5 * 60_000,
				paired: true,
				latest_heartbeat: { report_interval_minutes: 15 },
			},
			{
				last_seen_ms: now - 72 * 3600_000,
				paired: true,
				irregular_checkins: true,
				latest_heartbeat: { report_interval_minutes: 15 },
			},
		],
		now,
	);
	assert.equal(agg.freshness, "ok");
	assert.equal(agg.overdueCount, 0);
	assert.equal(agg.staleCount, 0);
	assert.equal(agg.staleOrOverdueCount, 0);
});

test("formatPairingTokenHtml chunks by 4 without spaces and classifies letters, digits, and symbols", () => {
	const token = "Ab12-_Z9x";
	const html = H.formatPairingTokenHtml(token);

	// Stripping HTML tags must reproduce the exact token with zero inserted spaces.
	const stripped = html.replace(/<[^>]+>/g, "");
	assert.equal(stripped, token);

	// 9 characters -> 3 chunks (4, 4, 1).
	const chunkMatches = html.match(/class="tok-chunk"/g) ?? [];
	assert.equal(chunkMatches.length, 3);

	// Uppercase and lowercase letters share the same tok-letter class.
	assert.ok(html.includes('<span class="tok-letter">A</span>'));
	assert.ok(html.includes('<span class="tok-letter">b</span>'));
	assert.ok(html.includes('<span class="tok-letter">Z</span>'));
	assert.ok(html.includes('<span class="tok-letter">x</span>'));

	// Digits use tok-digit.
	assert.ok(html.includes('<span class="tok-digit">1</span>'));
	assert.ok(html.includes('<span class="tok-digit">2</span>'));
	assert.ok(html.includes('<span class="tok-digit">9</span>'));

	// Symbols use tok-sym.
	assert.ok(html.includes('<span class="tok-sym">-</span>'));
	assert.ok(html.includes('<span class="tok-sym">_</span>'));

	// Empty input returns empty string, and HTML special chars are escaped.
	assert.equal(H.formatPairingTokenHtml(""), "");
	assert.ok(H.formatPairingTokenHtml("<&>").includes("&lt;"));
});

test("summarizeMediaSessionTotals computes merged combined, locked, and unlocked durations with window clipping", () => {
	const t0 = 1_700_000_000_000;
	const min = 60_000;

	assert.deepEqual(
		{ ...H.summarizeMediaSessionTotals([]) },
		{
			combinedMs: 0,
			lockedMs: 0,
			unlockedMs: 0,
		},
	);

	const sessions = [
		// Locked: [0m..10m), overlaps with unlocked [5m..15m) -> combined is [0m..15m) = 15m.
		{
			id: "m1",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0,
			end_ms: t0 + 10 * min,
			screen_state: "locked",
			audio_output: "earphones_bt",
		},
		{
			id: "m2",
			package_name: "com.google.android.youtube",
			app_label: "YouTube",
			start_ms: t0 + 5 * min,
			end_ms: t0 + 15 * min,
			screen_state: "screen_on",
			audio_output: "speaker",
		},
		// Separate unlocked session extending past window end [20m..35m), clipped to 30m.
		{
			id: "m3",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: t0 + 20 * min,
			end_ms: t0 + 35 * min,
			screen_state: "screen_on",
			audio_output: "speaker",
		},
	];

	const got = H.summarizeMediaSessionTotals(sessions, t0, t0 + 30 * min);
	assert.equal(got.lockedMs, 10 * min);
	assert.equal(got.unlockedMs, 20 * min);
	assert.equal(got.combinedMs, 25 * min);

	const byApp = JSON.parse(
		JSON.stringify(
			H.summarizeMediaSessionTotalsByApp(sessions, t0, t0 + 30 * min),
		),
	);
	assert.deepEqual(byApp, [
		{
			package_name: "com.spotify.music",
			app_label: "Spotify",
			combinedMs: 20 * min,
			lockedMs: 10 * min,
			unlockedMs: 10 * min,
		},
		{
			package_name: "com.google.android.youtube",
			app_label: "YouTube",
			combinedMs: 10 * min,
			lockedMs: 0,
			unlockedMs: 10 * min,
		},
	]);
	assert.deepEqual([...H.summarizeMediaSessionTotalsByApp([])], []);
});

test("mergeMediaSessionsForDisplay merges consecutive unlocked fragments of the same video while keeping distinct videos separate", () => {
	const t0 = 1_700_000_000_000;
	const sec = 1000;

	const merged = H.mergeMediaSessionsForDisplay([
		{
			id: "yt1",
			package_name: "com.google.android.youtube",
			app_label: "YouTube",
			start_ms: t0,
			end_ms: t0 + 4 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
			media_title: "This Cooler is Impossible",
			media_artist: "Linus Tech Tips",
		},
		{
			id: "yt2",
			package_name: "com.google.android.youtube",
			app_label: "YouTube",
			start_ms: t0 + 6 * sec,
			end_ms: t0 + 78 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
			media_title: "This Cooler is Impossible",
			media_artist: "Linus Tech Tips",
		},
		{
			id: "yt3",
			package_name: "com.google.android.youtube",
			app_label: "YouTube",
			start_ms: t0 + 82 * sec,
			end_ms: t0 + 113 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
			media_title: "This Cooler is Impossible",
			media_artist: "Linus Tech Tips",
		},
		{
			id: "yt4",
			package_name: "com.google.android.youtube",
			app_label: "YouTube",
			start_ms: t0 + 115 * sec,
			end_ms: t0 + 129 * sec,
			screen_state: "screen_on",
			audio_output: "earphones_bt",
			media_title: "A Windows Mac Mini?",
			media_artist: "ShortCircuit",
		},
	]);

	assert.equal(merged.length, 2);
	assert.equal(merged[0].tracks[0], "A Windows Mac Mini? — ShortCircuit");
	assert.equal(merged[0].duration_ms, 14 * sec);
	assert.equal(merged[0].merged_count, 1);

	assert.equal(
		merged[1].tracks[0],
		"This Cooler is Impossible — Linus Tech Tips",
	);
	assert.equal(merged[1].duration_ms, (4 + 72 + 31) * sec);
	assert.equal(merged[1].merged_count, 3);
});

test("parseDashboardSelection, serializeDashboardSelection, and buildTimelineQueryParams handle profiles, single devices, and multi-device selections", () => {
	assert.equal(H.parseDashboardSelection(""), null);
	assert.equal(H.parseDashboardSelection("unknown:foo"), null);
	assert.equal(H.parseDashboardSelection("devices:"), null);

	const plain = (v) => JSON.parse(JSON.stringify(v));

	assert.deepEqual(plain(H.parseDashboardSelection("profile:alex")), {
		kind: "profile",
		id: "alex",
	});
	assert.deepEqual(plain(H.parseDashboardSelection("device:pixel-8")), {
		kind: "device",
		id: "pixel-8",
	});
	// Single ID under devices: collapses to single device selection.
	assert.deepEqual(plain(H.parseDashboardSelection("devices:pixel-8")), {
		kind: "device",
		id: "pixel-8",
	});
	// Multiple IDs are deduplicated in order.
	assert.deepEqual(
		plain(
			H.parseDashboardSelection("devices:pixel-8,laptop-1,pixel-8, ,tablet-2"),
		),
		{
			kind: "devices",
			ids: ["pixel-8", "laptop-1", "tablet-2"],
		},
	);

	assert.equal(H.serializeDashboardSelection(null), "");
	assert.equal(
		H.serializeDashboardSelection({ kind: "profile", id: "alex" }),
		"profile:alex",
	);
	assert.equal(
		H.serializeDashboardSelection({ kind: "device", id: "pixel-8" }),
		"device:pixel-8",
	);
	assert.equal(
		H.serializeDashboardSelection({ kind: "devices", ids: ["pixel-8"] }),
		"device:pixel-8",
	);
	assert.equal(
		H.serializeDashboardSelection({
			kind: "devices",
			ids: ["pixel-8", "laptop-1"],
		}),
		"devices:pixel-8,laptop-1",
	);

	assert.equal(
		H.buildTimelineQueryParams({ kind: "profile", id: "alex" }, 1000, 2000, 5),
		"profile_id=alex&start_ms=1000&end_ms=2000&bucket_minutes=5",
	);
	assert.equal(
		H.buildTimelineQueryParams(
			{ kind: "device", id: "pixel-8" },
			1000,
			2000,
			15,
		),
		"device_id=pixel-8&start_ms=1000&end_ms=2000&bucket_minutes=15",
	);
	assert.equal(
		H.buildTimelineQueryParams(
			{ kind: "devices", ids: ["pixel-8", "laptop-1"] },
			1000,
			2000,
			60,
		),
		"device_id=pixel-8&device_id=laptop-1&start_ms=1000&end_ms=2000&bucket_minutes=60",
	);
});

test("buildCombinedHealthRollup reports only real device issues with native platform labels", () => {
	const now = 1_700_000_000_000;
	const min = 60_000;
	const plain = (v) => JSON.parse(JSON.stringify(v));

	// All healthy (including clean desktop shutdown, irregular device, and paired device without heartbeat yet).
	const healthy = plain(
		H.buildCombinedHealthRollup(
			[
				{
					device_id: "phone-1",
					device_label: "Pixel 8",
					last_seen_ms: now - 3 * min,
					paired: true,
					latest_heartbeat: {
						report_interval_minutes: 15,
						usage_access_granted: true,
						notification_access_granted: true,
						accessibility_enabled: true,
						battery_opt_ignored: true,
					},
				},
				{
					device_id: "linux-1",
					device_label: "Laptop",
					last_seen_ms: now - 10 * 60 * min,
					paired: true,
					latest_heartbeat: {
						device_class: "desktop",
						platform: "linux",
						source: "shutdown",
						usage_access_granted: true,
						notification_access_granted: true,
						accessibility_enabled: true,
						battery_opt_ignored: true,
					},
				},
				{
					device_id: "boox-1",
					device_label: "Boox",
					last_seen_ms: now - 48 * 60 * min,
					paired: true,
					irregular_checkins: true,
				},
			],
			now,
		),
	);
	assert.equal(healthy.totalDevices, 3);
	assert.equal(healthy.healthyCount, 3);
	assert.deepEqual(healthy.issues, []);

	// Issues are sorted by device display name A-Z and use native Android/Desktop labels.
	const withIssues = plain(
		H.buildCombinedHealthRollup(
			[
				{
					device_id: "tab-1",
					device_label: "Tablet",
					last_seen_ms: now - 120 * min,
					paired: false,
					latest_heartbeat: {
						report_interval_minutes: 15,
						usage_access_granted: true,
						notification_access_granted: false,
						accessibility_enabled: true,
						battery_opt_ignored: true,
					},
				},
				{
					device_id: "desk-1",
					device_label: "Alpha Laptop",
					last_seen_ms: now - 25 * min,
					paired: true,
					latest_heartbeat: {
						device_class: "desktop",
						platform: "linux",
						report_interval_minutes: 15,
						usage_access_granted: true,
						notification_access_granted: true,
						accessibility_enabled: false,
						battery_opt_ignored: true,
					},
				},
			],
			now,
		),
	);
	assert.equal(withIssues.totalDevices, 2);
	assert.equal(withIssues.healthyCount, 0);
	assert.deepEqual(withIssues.issues, [
		{
			device_id: "desk-1",
			device_name: "Alpha Laptop",
			severity: "stale",
			label: "stale",
		},
		{
			device_id: "desk-1",
			device_name: "Alpha Laptop",
			severity: "warn",
			label: "Window Tracker OFF",
		},
		{
			device_id: "tab-1",
			device_name: "Tablet",
			severity: "warn",
			label: "overdue",
		},
		{
			device_id: "tab-1",
			device_name: "Tablet",
			severity: "warn",
			label: "unpaired",
		},
		{
			device_id: "tab-1",
			device_name: "Tablet",
			severity: "warn",
			label: "Notifications OFF",
		},
	]);
});

test("parseDashboardUrlState and buildDashboardUrl persist view, target, date, days, and bucket", () => {
	// Roundtrip full dashboard URL state (single profile).
	const built = H.buildDashboardUrl("/", {
		view: "dashboard",
		target: "profile:alex",
		date: "2026-12-27",
		days: "7",
		bucket: "15",
	});
	assert.equal(
		built,
		"/?target=profile%3Aalex&date=2026-12-27&days=7&bucket=15",
	);
	assert.deepEqual(
		{
			...H.parseDashboardUrlState(
				built.slice(built.indexOf("?")),
				"",
				"2026-12-28",
				["5", "15", "60"],
			),
		},
		{
			view: "dashboard",
			target: "profile:alex",
			date: "2026-12-27",
			days: "7",
			bucket: "15",
			layout: "device",
		},
	);

	// Settings view + combined layout are persisted in URL.
	const settingsUrl = H.buildDashboardUrl("/", {
		view: "settings",
		target: "devices:win-1,pixel-7a",
		date: "2026-12-28",
		days: "1",
		bucket: "5",
		layout: "combined",
	});
	assert.equal(
		settingsUrl,
		"/?view=settings&target=devices%3Awin-1%2Cpixel-7a&date=2026-12-28&days=1&bucket=5&layout=combined",
	);
	assert.deepEqual(
		{
			...H.parseDashboardUrlState(
				settingsUrl.slice(settingsUrl.indexOf("?")),
				"",
				"2026-12-28",
				["5", "15", "60"],
			),
		},
		{
			view: "settings",
			target: "devices:win-1,pixel-7a",
			date: "2026-12-28",
			days: "1",
			bucket: "5",
			layout: "combined",
		},
	);

	// Legacy #settings hash still opens settings view.
	assert.equal(
		H.parseDashboardUrlState("", "#settings", "2026-12-28", ["5", "15", "60"])
			.view,
		"settings",
	);

	// Future dates clamp to todayIso; invalid params are ignored safely.
	assert.deepEqual(
		{
			...H.parseDashboardUrlState(
				"?view=unknown&target=bad&date=2099-01-01&days=30&bucket=999&layout=other",
				"",
				"2026-12-28",
				["5", "15", "60"],
			),
		},
		{
			view: "dashboard",
			target: "",
			date: "2026-12-28",
			days: "",
			bucket: "",
			layout: "device",
		},
	);
	assert.equal(
		H.parseDashboardUrlState("?date=2026-02-30", "", "2026-12-28").date,
		"",
	);
});

test("mergeMediaSessionsForDisplay keeps sessions from different devices separate", () => {
	const base = 1_760_000_000_000;
	const merged = H.mergeMediaSessionsForDisplay([
		{
			id: "m1",
			device_id: "pixel-7a",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: base,
			end_ms: base + 60_000,
			screen_state: "locked",
			audio_output: "earphones_bt",
		},
		{
			id: "m2",
			device_id: "family-pc",
			package_name: "com.spotify.music",
			app_label: "Spotify",
			start_ms: base + 10_000,
			end_ms: base + 70_000,
			screen_state: "locked",
			audio_output: "speaker",
		},
	]);
	assert.equal(merged.length, 2);
	const devIds = Array.from(merged, (m) => m.device_id).sort();
	assert.deepEqual(devIds, ["family-pc", "pixel-7a"]);
});

test("fmtIsoDateTime formats local timestamps with zero-padded fields", () => {
	assert.equal(
		H.fmtIsoDateTime(new Date(2026, 0, 5, 4, 7, 30).getTime()),
		"2026-01-05 04:07",
	);
	assert.equal(
		H.fmtIsoDateTime(new Date(2026, 11, 31, 23, 59, 0).getTime()),
		"2026-12-31 23:59",
	);
	assert.equal(
		H.fmtIsoDateTime(new Date(2026, 5, 15, 0, 0, 0).getTime()),
		"2026-06-15 00:00",
	);
});

test("parseThemeCookie and buildThemeCookie handle valid, missing, and invalid theme cookies", () => {
	assert.equal(H.parseThemeCookie(""), "");
	assert.equal(H.parseThemeCookie("other=1; foo=bar"), "");
	assert.equal(H.parseThemeCookie("phonemon_theme=light"), "light");
	assert.equal(H.parseThemeCookie("a=1; phonemon_theme=DARK; b=2"), "dark");
	assert.equal(H.parseThemeCookie("phonemon_theme=sepia"), "");
	assert.equal(
		H.buildThemeCookie("light", false),
		"phonemon_theme=light; Path=/; Max-Age=31536000; SameSite=Lax",
	);
	assert.equal(
		H.buildThemeCookie("dark", true),
		"phonemon_theme=dark; Path=/; Max-Age=31536000; SameSite=Lax; Secure",
	);
});

test("resolveExpectedDeviceVersion uses per-platform published client versions before falling back to server version", () => {
	const clients = {
		android: "2026.12.20_0900-1111111",
		linux: "2026.12.24_1200-2222222",
		windows: "2026.12.26_1500-3333333",
	};
	const srv = "2026.12.29_1000-9999999";
	assert.equal(
		H.resolveExpectedDeviceVersion({ platform: "android" }, srv, clients),
		"2026.12.20_0900-1111111",
	);
	assert.equal(
		H.resolveExpectedDeviceVersion(
			{ latest_heartbeat: { platform: "linux" } },
			srv,
			clients,
		),
		"2026.12.24_1200-2222222",
	);
	assert.equal(
		H.resolveExpectedDeviceVersion({ platform: "windows" }, srv, clients),
		"2026.12.26_1500-3333333",
	);
	// Falls back to server version when no published client version exists.
	assert.equal(
		H.resolveExpectedDeviceVersion({ platform: "linux" }, srv, {
			android: "2026.12.20_0900-1111111",
		}),
		srv,
	);
	// Unchanged Android device stays healthy when only server version advanced.
	const rollup = H.buildCombinedHealthRollup(
		[
			{
				device_id: "pixel-8",
				device_label: "Pixel 8",
				last_seen_ms: 1_700_000_000_000,
				paired: true,
				platform: "android",
				app_version: "2026.12.20_0900-1111111",
			},
		],
		1_700_000_060_000,
		srv,
		clients,
	);
	assert.equal(rollup.healthyCount, 1);
	assert.equal(rollup.issues.length, 0);
});

test("formatDeviceModelInfo formats Android and desktop model and OS labels", () => {
	assert.equal(H.formatDeviceModelInfo(undefined), "");
	assert.equal(
		H.formatDeviceModelInfo({
			device_model: "Pixel 8a",
			android_sdk: 35,
		}),
		"Pixel 8a (SDK 35)",
	);
	assert.equal(
		H.formatDeviceModelInfo({
			device_model: "Pixel 8a",
			android_sdk: 0,
		}),
		"Pixel 8a",
	);
	assert.equal(
		H.formatDeviceModelInfo({
			device_class: "desktop",
			platform: "linux",
			device_model: "ThinkPad X1",
			os_version: "Ubuntu 24.04",
		}),
		"ThinkPad X1 (Ubuntu 24.04)",
	);
	assert.equal(
		H.formatDeviceModelInfo({
			platform: "windows",
			device_model: "Family PC",
		}),
		"Family PC (windows)",
	);
	assert.equal(
		H.formatDeviceModelInfo({
			device_class: "desktop",
		}),
		"desktop",
	);
});

test("formatKpiBreakdownHtml renders each device on its own row and escapes labels", () => {
	assert.equal(H.formatKpiBreakdownHtml([]), "");
	const html = H.formatKpiBreakdownHtml([
		{ label: "Pixel 8a", durationMs: 90 * 60_000 },
		{ label: "Alex's <PC>", durationMs: 45_000 },
	]);
	assert.equal(
		html,
		'<div class="kpi-breakdown-row">Pixel 8a: 1h 30m</div><div class="kpi-breakdown-row">Alex&#39;s &lt;PC&gt;: 45s</div>',
	);
});

test("mergePipSessionsForDisplay merges consecutive same-device same-PiP sessions across different underlying apps", () => {
	const t0 = 1_700_000_000_000;
	const sec = 1000;
	const merged = H.mergePipSessionsForDisplay([
		{
			id: "p1",
			device_id: "xiaomi-17t",
			pip_package: "com.netflix.mediaclient",
			pip_app_label: "Netflix",
			under_package: "com.miui.home",
			under_app_label: "Systemlauncher",
			start_ms: t0,
			end_ms: t0 + 2 * sec,
			source: "accessibility",
		},
		{
			id: "p2",
			device_id: "xiaomi-17t",
			pip_package: "com.netflix.mediaclient",
			pip_app_label: "Netflix",
			under_package: "com.google.android.apps.maps",
			under_app_label: "Maps",
			start_ms: t0 + 2 * sec,
			end_ms: t0 + 9 * sec,
			source: "accessibility",
		},
		{
			id: "p3",
			device_id: "xiaomi-17t",
			pip_package: "com.netflix.mediaclient",
			pip_app_label: "Netflix",
			under_package: "com.chess",
			under_app_label: "Schach",
			start_ms: t0 + 11 * sec,
			end_ms: t0 + 131 * sec,
			source: "accessibility",
		},
		{
			id: "p4",
			device_id: "xiaomi-17t",
			pip_package: "com.netflix.mediaclient",
			pip_app_label: "Netflix",
			under_package: "com.chess",
			under_app_label: "Schach",
			start_ms: t0 + 132 * sec,
			end_ms: t0 + 252 * sec,
			source: "accessibility",
		},
		{
			id: "p5",
			device_id: "xiaomi-17t",
			pip_package: "com.netflix.mediaclient",
			pip_app_label: "Netflix",
			under_package: "com.miui.home",
			under_app_label: "Systemlauncher",
			start_ms: t0 + 252 * sec,
			end_ms: t0 + 255 * sec,
			source: "accessibility",
		},
		// Separate session after an exact 60s gap stays distinct.
		{
			id: "p6",
			device_id: "xiaomi-17t",
			pip_package: "com.netflix.mediaclient",
			pip_app_label: "Netflix",
			under_package: "com.google.android.gm",
			under_app_label: "Gmail",
			start_ms: t0 + 315 * sec,
			end_ms: t0 + 345 * sec,
			source: "accessibility",
		},
		// Different device stays separate even during the same time range.
		{
			id: "p7",
			device_id: "pixel-8a",
			pip_package: "com.netflix.mediaclient",
			pip_app_label: "Netflix",
			under_package: "com.chess",
			under_app_label: "Schach",
			start_ms: t0 + 10 * sec,
			end_ms: t0 + 40 * sec,
			source: "accessibility",
		},
	]);

	assert.equal(merged.length, 3);
	assert.equal(merged[0].start_ms, t0 + 315 * sec);
	assert.equal(merged[0].duration_ms, 30 * sec);
	assert.equal(merged[0].under_apps.length, 1);
	assert.equal(merged[0].under_apps[0].app_label, "Gmail");

	assert.equal(merged[1].device_id, "pixel-8a");
	assert.equal(merged[1].duration_ms, 30 * sec);

	assert.equal(merged[2].device_id, "xiaomi-17t");
	assert.equal(merged[2].start_ms, t0);
	assert.equal(merged[2].end_ms, t0 + 255 * sec);
	// Union excludes the 2s and 1s silence gaps between segments.
	assert.equal(merged[2].duration_ms, (2 + 7 + 120 + 120 + 3) * sec);
	assert.equal(merged[2].merged_count, 5);
	assert.deepEqual(JSON.parse(JSON.stringify(merged[2].under_apps)), [
		{ package_name: "com.chess", app_label: "Schach", duration_ms: 240 * sec },
		{
			package_name: "com.google.android.apps.maps",
			app_label: "Maps",
			duration_ms: 7 * sec,
		},
		{
			package_name: "com.miui.home",
			app_label: "Systemlauncher",
			duration_ms: 5 * sec,
		},
	]);
	assert.deepEqual([...merged[2].sources], ["accessibility"]);
	assert.deepEqual([...H.mergePipSessionsForDisplay([])], []);
});

test("aggregatePipTotalsForDisplay collapses per-pair PiP totals into one row per PiP app", () => {
	const agg = H.aggregatePipTotalsForDisplay([
		{
			pip_package: "com.netflix.mediaclient",
			pip_app_label: "Netflix",
			under_package: "com.miui.home",
			under_app_label: "Systemlauncher",
			duration_ms: 26_000,
		},
		{
			pip_package: "com.netflix.mediaclient",
			pip_app_label: "Netflix",
			under_package: "com.chess",
			under_app_label: "Schach",
			duration_ms: 423_000,
		},
		{
			pip_package: "com.netflix.mediaclient",
			pip_app_label: "Netflix",
			under_package: "",
			under_app_label: "",
			duration_ms: 3_000,
		},
		{
			pip_package: "com.google.android.youtube",
			pip_app_label: "YouTube",
			under_package: "com.google.android.gm",
			under_app_label: "Gmail",
			duration_ms: 60_000,
		},
	]);

	assert.equal(agg.length, 2);
	assert.deepEqual(JSON.parse(JSON.stringify(agg[0])), {
		pip_package: "com.netflix.mediaclient",
		pip_app_label: "Netflix",
		duration_ms: 452_000,
		under_apps: [
			{ package_name: "com.chess", app_label: "Schach", duration_ms: 423_000 },
			{
				package_name: "com.miui.home",
				app_label: "Systemlauncher",
				duration_ms: 26_000,
			},
			{ package_name: "", app_label: "Home / System", duration_ms: 3_000 },
		],
	});
	assert.deepEqual(JSON.parse(JSON.stringify(agg[1])), {
		pip_package: "com.google.android.youtube",
		pip_app_label: "YouTube",
		duration_ms: 60_000,
		under_apps: [
			{
				package_name: "com.google.android.gm",
				app_label: "Gmail",
				duration_ms: 60_000,
			},
		],
	});
	assert.deepEqual([...H.aggregatePipTotalsForDisplay([])], []);
});

test("partitionAppTotals separates apps below 2 minutes and sums their duration", () => {
	const min = 60_000;
	const part = H.partitionAppTotals([
		{ package_name: "com.netflix", app_label: "Netflix", duration_ms: 10 * min },
		{ package_name: "com.exact", app_label: "Exact 2m", duration_ms: 2 * min },
		{
			package_name: "com.under",
			app_label: "Under 2m",
			duration_ms: 2 * min - 1,
		},
		{ package_name: "com.brief", app_label: "Brief", duration_ms: 15_000 },
	]);
	assert.deepEqual(
		Array.from(part.major, (r) => r.package_name),
		["com.netflix", "com.exact"],
	);
	assert.deepEqual(
		Array.from(part.minor, (r) => r.package_name),
		["com.under", "com.brief"],
	);
	assert.equal(part.minorTotalMs, 2 * min - 1 + 15_000);

	const empty = H.partitionAppTotals([]);
	assert.equal(empty.major.length, 0);
	assert.equal(empty.minor.length, 0);
	assert.equal(empty.minorTotalMs, 0);
});
