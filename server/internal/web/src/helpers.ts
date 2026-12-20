// Pure helper functions for the PhoneMon dashboard.
// Keep browser DOM and network side effects outside this file.

type ReportFreshness = "ok" | "stale" | "warn";

interface DayRange {
	start: number;
	end: number;
}

interface ProfileDeviceFreshnessInput {
	last_seen_ms: number;
	paired: boolean;
	latest_heartbeat?: {
		report_interval_minutes?: number;
		device_class?: string;
		platform?: string;
		source?: string;
	};
}

interface ProfileFreshnessSummary {
	freshness: ReportFreshness;
	newestMs: number;
	overdueCount: number;
	staleCount: number;
	staleOrOverdueCount: number;
	unpairedCount: number;
}

interface FutureBucketCheckInput {
	start_ms: number;
	status: string;
	screen_on_ms?: number;
	foreground_ms?: number;
	pip_ms?: number;
	locked_media_ms?: number;
	hotspot_ms?: number;
	heartbeat_count?: number;
	server_checkin_count?: number;
	missed_checkin?: boolean;
	tamper_events?: readonly unknown[];
	apps?: Readonly<Record<string, number>>;
	pip_apps?: Readonly<Record<string, number>>;
	locked_apps?: Readonly<Record<string, number>>;
}

interface BucketWindow {
	start_ms: number;
	end_ms: number;
}

interface PeriodNavTarget {
	mode: "prev" | "next";
	boundaryMs: number;
}

interface HoldRepeatTiming {
	initialDelayMs: number;
	repeatIntervalMs: number;
}

interface PhoneMonHelpersModule {
	classifyReportFreshness(
		lastSeenMs: number,
		reportIntervalMin: number,
		nowMs?: number,
	): ReportFreshness;
	formatLastSeenText(lastSeenMs: number, nowMs?: number): string;
	isDesktopInactiveHeartbeat(hb?: {
		device_class?: string;
		platform?: string;
		source?: string;
	}): boolean;
	aggregateProfileFreshness(
		devices: readonly ProfileDeviceFreshnessInput[],
		nowMs?: number,
	): ProfileFreshnessSummary;
	isEmptyFutureBucket(bucket: FutureBucketCheckInput, nowMs?: number): boolean;
	canStepForwardPeriod(
		buckets: readonly BucketWindow[],
		currentIndex: number,
		currentDateISO: string,
		todayISO: string,
		nowMs?: number,
	): boolean;
	findContiguousBucketIndex(
		buckets: readonly BucketWindow[],
		target: PeriodNavTarget,
	): number;
	findLastNonFutureBucketIndex(
		buckets: readonly BucketWindow[],
		nowMs?: number,
	): number;
	getHoldRepeatTiming(
		kind: "day" | "period",
		reducedMotion: boolean,
	): HoldRepeatTiming;
	escapeHtml(str: string | number | null | undefined): string;
	fmtDuration(ms: number | undefined): string;
	fmtMinutes(totalMin: number): string;
	fmtIsoDateTime(ms: number): string;
	parseLocalDayRange(value: string, rangeDays: number): DayRange | null;
	shiftLocalISO(isoDate: string, deltaDays: number): string | null;
	validateAutoRefreshMinutes(
		raw: string | number | null | undefined,
		allowedValues: readonly number[],
		defaultMin: number,
		maxMin?: number,
	): number;
	shouldPersistPairIngestUrl(rawUrl: string, defaultUrl: string): string | null;
}

interface Window {
	PhoneMonHelpers?: PhoneMonHelpersModule;
}

((global: typeof globalThis & Window): void => {
	const HTML_ESCAPE_MAP: Readonly<Record<string, string>> = {
		"&": "&amp;",
		"<": "&lt;",
		">": "&gt;",
		'"': "&quot;",
		"'": "&#39;",
	};

	const LEEWAY_MS = 5 * 60 * 1000;
	const MAX_AUTO_REFRESH_MIN = 480;

	function pad(n: number): string {
		return String(n).padStart(2, "0");
	}

	function escapeHtml(str: string | number | null | undefined): string {
		return String(str ?? "").replace(
			/[&<>"']/g,
			(c) => HTML_ESCAPE_MAP[c] ?? c,
		);
	}

	function fmtMinutes(totalMin: number): string {
		if (!Number.isFinite(totalMin) || totalMin <= 0) return "0m";
		const minsTotal = Math.round(totalMin);
		if (minsTotal <= 59) return `${minsTotal}m`;
		const d = Math.floor(minsTotal / 1440);
		const h = Math.floor((minsTotal % 1440) / 60);
		const m = minsTotal % 60;
		const parts: string[] = [];
		if (d > 0) parts.push(`${d}d`);
		if (h > 0) parts.push(`${h}h`);
		if (m > 0) parts.push(`${m}m`);
		return parts.join(" ");
	}

	function fmtDuration(ms: number | undefined): string {
		if (!ms || !Number.isFinite(ms) || ms <= 0) return "0m";
		const totalSec = Math.round(ms / 1000);
		const d = Math.floor(totalSec / 86400);
		const h = Math.floor((totalSec % 86400) / 3600);
		const m = Math.floor((totalSec % 3600) / 60);
		const s = totalSec % 60;
		if (d > 0 || h > 0) {
			const parts: string[] = [];
			if (d > 0) parts.push(`${d}d`);
			if (h > 0) parts.push(`${h}h`);
			if (m > 0) parts.push(`${m}m`);
			return parts.join(" ");
		}
		if (m > 0) return s > 0 ? `${m}m ${s}s` : `${m}m`;
		return `${s}s`;
	}

	function fmtIsoDateTime(ms: number): string {
		const d = new Date(ms);
		return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
	}

	// Flag a device yellow after 1 missed check-in and red after 4 missed check-ins (with 5-minute leeway).
	// Treat missing timestamps as warn and future timestamps beyond leeway as stale.
	function classifyReportFreshness(
		lastSeenMs: number,
		reportIntervalMin: number,
		nowMs: number = Date.now(),
	): ReportFreshness {
		if (!Number.isFinite(lastSeenMs) || lastSeenMs <= 0) {
			return "warn";
		}
		const safeInterval =
			Number.isFinite(reportIntervalMin) && reportIntervalMin > 0
				? reportIntervalMin
				: 15;
		const intervalMin = Math.max(15, safeInterval);
		const intervalMs = intervalMin * 60 * 1000;
		const ageMs = nowMs - lastSeenMs;
		if (ageMs < -LEEWAY_MS) {
			return "stale";
		}
		if (ageMs > 4 * intervalMs + LEEWAY_MS) {
			return "warn";
		}
		if (ageMs > intervalMs + LEEWAY_MS) {
			return "stale";
		}
		return "ok";
	}

	function formatLastSeenText(
		lastSeenMs: number,
		nowMs: number = Date.now(),
	): string {
		if (!Number.isFinite(lastSeenMs) || lastSeenMs <= 0) {
			return "Never";
		}
		const ageMs = nowMs - lastSeenMs;
		if (ageMs < -LEEWAY_MS) {
			return "clock ahead";
		}
		const seenAgoMin = Math.round(ageMs / 60000);
		return seenAgoMin <= 1 ? "just now" : `${fmtMinutes(seenAgoMin)} ago`;
	}

	function freshnessRank(level: ReportFreshness): number {
		if (level === "warn") return 2;
		if (level === "stale") return 1;
		return 0;
	}

	function isDesktopInactiveHeartbeat(hb?: {
		device_class?: string;
		platform?: string;
		source?: string;
	}): boolean {
		if (!hb) return false;
		const isDesktop =
			hb.device_class === "desktop" ||
			hb.platform === "linux" ||
			hb.platform === "windows";
		if (!isDesktop) return false;
		return (
			hb.source === "shutdown" ||
			hb.source === "sleep" ||
			hb.source === "user_logout"
		);
	}

	function aggregateProfileFreshness(
		devices: readonly ProfileDeviceFreshnessInput[],
		nowMs: number = Date.now(),
	): ProfileFreshnessSummary {
		if (devices.length === 0) {
			return {
				freshness: "warn",
				newestMs: 0,
				overdueCount: 0,
				staleCount: 0,
				staleOrOverdueCount: 0,
				unpairedCount: 0,
			};
		}
		let worst: ReportFreshness = "ok";
		let newestMs = 0;
		let overdueCount = 0;
		let staleCount = 0;
		let unpairedCount = 0;

		for (const d of devices) {
			const f = isDesktopInactiveHeartbeat(d.latest_heartbeat)
				? "ok"
				: classifyReportFreshness(
						d.last_seen_ms,
						d.latest_heartbeat?.report_interval_minutes || 15,
						nowMs,
					);
			if (freshnessRank(f) > freshnessRank(worst)) {
				worst = f;
			}
			if (f === "warn") {
				overdueCount++;
			} else if (f === "stale") {
				staleCount++;
			}
			if (!d.paired) {
				unpairedCount++;
			}
			if (Number.isFinite(d.last_seen_ms) && d.last_seen_ms > newestMs) {
				newestMs = d.last_seen_ms;
			}
		}

		return {
			freshness: worst,
			newestMs,
			overdueCount,
			staleCount,
			staleOrOverdueCount: overdueCount + staleCount,
			unpairedCount,
		};
	}

	function isEmptyFutureBucket(
		bucket: FutureBucketCheckInput,
		nowMs: number = Date.now(),
	): boolean {
		if (!(bucket.start_ms > nowMs)) {
			return false;
		}
		const st =
			bucket.status === "alive" ||
			bucket.status === "degraded" ||
			bucket.status === "inactive"
				? bucket.status
				: "missing";
		if (st !== "missing" && st !== "inactive") return false;
		if ((bucket.tamper_events ?? []).length > 0) return false;
		if (bucket.missed_checkin) return false;
		if ((bucket.heartbeat_count ?? 0) > 0) return false;
		if ((bucket.server_checkin_count ?? 0) > 0) return false;
		if ((bucket.screen_on_ms ?? 0) > 0) return false;
		if ((bucket.foreground_ms ?? 0) > 0) return false;
		if ((bucket.pip_ms ?? 0) > 0) return false;
		if ((bucket.locked_media_ms ?? 0) > 0) return false;
		if ((bucket.hotspot_ms ?? 0) > 0) return false;
		if (Object.keys(bucket.apps ?? {}).length > 0) return false;
		if (Object.keys(bucket.pip_apps ?? {}).length > 0) return false;
		if (Object.keys(bucket.locked_apps ?? {}).length > 0) return false;
		return true;
	}

	function parseLocalDayRange(
		value: string,
		rangeDays: number,
	): DayRange | null {
		if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) {
			return null;
		}
		const days = rangeDays === 7 ? 7 : 1;
		const parts = value.split("-").map(Number);
		const year = parts[0];
		const month = parts[1];
		const day = parts[2];
		if (year === undefined || month === undefined || day === undefined) {
			return null;
		}
		const endDayStart = new Date(year, month - 1, day, 0, 0, 0, 0);
		if (
			endDayStart.getFullYear() !== year ||
			endDayStart.getMonth() !== month - 1 ||
			endDayStart.getDate() !== day
		) {
			return null;
		}
		const start = new Date(
			year,
			month - 1,
			day - (days - 1),
			0,
			0,
			0,
			0,
		).getTime();
		const end = new Date(year, month - 1, day + 1, 0, 0, 0, 0).getTime();
		if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start) {
			return null;
		}
		return { start, end };
	}

	function shiftLocalISO(isoDate: string, deltaDays: number): string | null {
		if (!/^\d{4}-\d{2}-\d{2}$/.test(isoDate)) {
			return null;
		}
		const parts = isoDate.split("-").map(Number);
		const year = parts[0];
		const month = parts[1];
		const day = parts[2];
		if (year === undefined || month === undefined || day === undefined) {
			return null;
		}
		// Use local noon to avoid daylight saving time boundary shifts.
		const base = new Date(year, month - 1, day, 12, 0, 0, 0);
		if (
			base.getFullYear() !== year ||
			base.getMonth() !== month - 1 ||
			base.getDate() !== day
		) {
			return null;
		}
		const d = new Date(year, month - 1, day + deltaDays, 12, 0, 0, 0);
		if (!Number.isFinite(d.getTime())) {
			return null;
		}
		return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
	}

	function validateAutoRefreshMinutes(
		raw: string | number | null | undefined,
		allowedValues: readonly number[],
		defaultMin: number,
		maxMin: number = MAX_AUTO_REFRESH_MIN,
	): number {
		if (raw === null || raw === undefined) {
			return defaultMin;
		}
		let parsed: number;
		if (typeof raw === "string") {
			const trimmed = raw.trim();
			if (!/^\d+$/.test(trimmed)) {
				return defaultMin;
			}
			parsed = parseInt(trimmed, 10);
		} else if (typeof raw === "number") {
			if (!Number.isFinite(raw) || raw < 0) {
				return defaultMin;
			}
			parsed = Math.floor(raw);
		} else {
			return defaultMin;
		}
		if (!Number.isFinite(parsed) || parsed > maxMin) {
			return defaultMin;
		}
		if (allowedValues.length > 0 && !allowedValues.includes(parsed)) {
			return defaultMin;
		}
		return parsed;
	}

	function canStepForwardPeriod(
		buckets: readonly BucketWindow[],
		currentIndex: number,
		currentDateISO: string,
		todayISO: string,
		nowMs = Date.now(),
	): boolean {
		if (currentIndex < 0 || currentIndex >= buckets.length) {
			return false;
		}
		if (currentIndex + 1 < buckets.length) {
			const next = buckets[currentIndex + 1];
			return Boolean(next && next.start_ms <= nowMs);
		}
		const current = buckets[currentIndex];
		if (!current || current.end_ms > nowMs) {
			return false;
		}
		return Boolean(currentDateISO && todayISO && currentDateISO < todayISO);
	}

	function findContiguousBucketIndex(
		buckets: readonly BucketWindow[],
		target: PeriodNavTarget,
	): number {
		if (buckets.length === 0) {
			return -1;
		}
		if (target.mode === "prev") {
			const exactIdx = buckets.findIndex((b) => b.end_ms === target.boundaryMs);
			return exactIdx >= 0 ? exactIdx : buckets.length - 1;
		}
		const exactIdx = buckets.findIndex((b) => b.start_ms === target.boundaryMs);
		return Math.max(exactIdx, 0);
	}

	function findLastNonFutureBucketIndex(
		buckets: readonly BucketWindow[],
		nowMs = Date.now(),
	): number {
		for (let i = buckets.length - 1; i >= 0; i--) {
			const b = buckets[i];
			if (b && b.start_ms <= nowMs) {
				return i;
			}
		}
		return -1;
	}

	function getHoldRepeatTiming(
		kind: "day" | "period",
		reducedMotion: boolean,
	): HoldRepeatTiming {
		if (kind === "day") {
			return {
				initialDelayMs: 400,
				repeatIntervalMs: reducedMotion ? 500 : 350,
			};
		}
		return {
			initialDelayMs: 400,
			repeatIntervalMs: reducedMotion ? 350 : 100,
		};
	}

	function shouldPersistPairIngestUrl(
		rawUrl: string,
		defaultUrl: string,
	): string | null {
		const cleaned = rawUrl.trim().replace(/\/+$/, "");
		const cleanedDefault = defaultUrl.trim().replace(/\/+$/, "");
		if (
			!cleaned ||
			(cleanedDefault && cleaned.toLowerCase() === cleanedDefault.toLowerCase())
		) {
			return null;
		}
		return cleaned;
	}

	global.PhoneMonHelpers = {
		classifyReportFreshness,
		formatLastSeenText,
		isDesktopInactiveHeartbeat,
		aggregateProfileFreshness,
		isEmptyFutureBucket,
		canStepForwardPeriod,
		findContiguousBucketIndex,
		findLastNonFutureBucketIndex,
		getHoldRepeatTiming,
		escapeHtml,
		fmtDuration,
		fmtMinutes,
		fmtIsoDateTime,
		parseLocalDayRange,
		shiftLocalISO,
		validateAutoRefreshMinutes,
		shouldPersistPairIngestUrl,
	};
})(globalThis as typeof globalThis & Window);
