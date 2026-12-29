// Pure helper functions for the PhoneMon dashboard.
// Keep browser DOM and network side effects outside this file.

type ReportFreshness = "ok" | "stale" | "warn";
type DeviceVersionStatus = "current" | "behind" | "unknown";

interface DayRange {
	start: number;
	end: number;
}

interface ProfileDeviceFreshnessInput {
	last_seen_ms: number;
	paired: boolean;
	irregular_checkins?: boolean;
	report_interval_minutes?: number;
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

interface DeviceHealthInput extends ProfileDeviceFreshnessInput {
	device_id: string;
	device_label?: string;
	app_version?: string;
	latest_heartbeat?: {
		report_interval_minutes?: number;
		device_class?: string;
		platform?: string;
		source?: string;
		app_version?: string;
		usage_access_granted?: boolean;
		notification_access_granted?: boolean;
		accessibility_enabled?: boolean;
		battery_opt_ignored?: boolean;
	};
}

interface DeviceHealthIssue {
	device_id: string;
	device_name: string;
	severity: "warn" | "stale";
	label: string;
}

interface CombinedHealthRollup {
	totalDevices: number;
	healthyCount: number;
	issues: DeviceHealthIssue[];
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

interface MediaSessionInput {
	id: string;
	device_id?: string;
	package_name: string;
	app_label: string;
	start_ms: number;
	end_ms: number;
	screen_state: string;
	audio_output: string;
	media_title?: string;
	media_artist?: string;
}

interface DisplayMediaSession {
	device_id?: string;
	package_name: string;
	app_label: string;
	start_ms: number;
	end_ms: number;
	duration_ms: number;
	locked_ms: number;
	unlocked_ms: number;
	screen_state: string;
	audio_outputs: string[];
	tracks: string[];
	merged_count: number;
}

interface PipSessionInput {
	id?: string;
	device_id?: string;
	pip_package: string;
	pip_app_label: string;
	under_package: string;
	under_app_label: string;
	start_ms: number;
	end_ms: number;
	source?: string;
}

interface DisplayPipUnderApp {
	package_name: string;
	app_label: string;
	duration_ms: number;
}

interface DisplayPipSession {
	device_id?: string;
	pip_package: string;
	pip_app_label: string;
	start_ms: number;
	end_ms: number;
	duration_ms: number;
	under_apps: DisplayPipUnderApp[];
	sources: string[];
	merged_count: number;
}

interface PipTotalInput {
	pip_package: string;
	pip_app_label: string;
	under_package: string;
	under_app_label: string;
	duration_ms: number;
}

interface DisplayPipTotal {
	pip_package: string;
	pip_app_label: string;
	duration_ms: number;
	under_apps: DisplayPipUnderApp[];
}

interface MediaTotalsSummary {
	combinedMs: number;
	lockedMs: number;
	unlockedMs: number;
}

interface MediaAppTotalSummary {
	package_name: string;
	app_label: string;
	combinedMs: number;
	lockedMs: number;
	unlockedMs: number;
}

interface AppTotalsPartition<T extends { duration_ms: number }> {
	major: T[];
	minor: T[];
	minorTotalMs: number;
}

type DashboardSelection =
	| { kind: "profile"; id: string }
	| { kind: "device"; id: string }
	| { kind: "devices"; ids: string[] };

interface DashboardUrlState {
	view: "dashboard" | "settings";
	target: string;
	date: string;
	days: string;
	bucket: string;
	layout: "device" | "combined";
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
	minReportIntervalForDevice(device?: {
		device_class?: string;
		platform?: string;
		latest_heartbeat?: {
			device_class?: string;
			platform?: string;
		};
	}): number;
	resolveDeviceVersion(device?: {
		app_version?: string;
		latest_heartbeat?: {
			app_version?: string;
		};
	}): string;
	formatDeviceModelInfo(hb?: {
		device_class?: string;
		platform?: string;
		device_model?: string;
		os_version?: string;
		android_sdk?: number;
	}): string;
	formatKpiBreakdownHtml(
		items: readonly { label: string; durationMs: number }[],
	): string;
	resolveExpectedDeviceVersion(
		device?: {
			platform?: string;
			device_class?: string;
			latest_heartbeat?: {
				platform?: string;
				device_class?: string;
			};
		},
		serverVersion?: string,
		clientVersions?: Readonly<Record<string, string>>,
	): string;
	classifyDeviceVersion(
		deviceVersion?: string | null,
		serverVersion?: string | null,
	): DeviceVersionStatus;
	aggregateProfileFreshness(
		devices: readonly ProfileDeviceFreshnessInput[],
		nowMs?: number,
	): ProfileFreshnessSummary;
	buildCombinedHealthRollup(
		devices: readonly DeviceHealthInput[],
		nowMs?: number,
		serverVersion?: string,
		clientVersions?: Readonly<Record<string, string>>,
	): CombinedHealthRollup;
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
	toggleTimelineLock(lockedIdx: number, clickedIdx: number): number;
	getHoldRepeatTiming(
		kind: "day" | "period",
		reducedMotion: boolean,
	): HoldRepeatTiming;
	escapeHtml(str: string | number | null | undefined): string;
	formatPairingTokenHtml(token: string): string;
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
	mergeMediaSessionsForDisplay(
		sessions: readonly MediaSessionInput[],
		maxGapMs?: number,
	): DisplayMediaSession[];
	mergePipSessionsForDisplay(
		sessions: readonly PipSessionInput[],
		maxGapMs?: number,
	): DisplayPipSession[];
	aggregatePipTotalsForDisplay(
		totals: readonly PipTotalInput[] | null | undefined,
	): DisplayPipTotal[];
	summarizeMediaSessionTotals(
		sessions: readonly MediaSessionInput[] | null | undefined,
		windowStartMs?: number,
		windowEndMs?: number,
	): MediaTotalsSummary;
	summarizeMediaSessionTotalsByApp(
		sessions: readonly MediaSessionInput[] | null | undefined,
		windowStartMs?: number,
		windowEndMs?: number,
	): MediaAppTotalSummary[];
	partitionAppTotals<T extends { duration_ms: number }>(
		rows: readonly T[] | null | undefined,
		thresholdMs?: number,
	): AppTotalsPartition<T>;
	parseDashboardSelection(raw: string): DashboardSelection | null;
	serializeDashboardSelection(sel: DashboardSelection | null): string;
	buildTimelineQueryParams(
		sel: DashboardSelection,
		startMs: number,
		endMs: number,
		bucketMinutes: string | number,
	): string;
	parseDashboardUrlState(
		search: string,
		hash: string,
		todayIso?: string,
		allowedBuckets?: readonly string[],
	): DashboardUrlState;
	buildDashboardUrl(
		pathname: string,
		state: Partial<DashboardUrlState>,
	): string;
	parseThemeCookie(cookieHeader: string): "light" | "dark" | "";
	buildThemeCookie(theme: "light" | "dark", isHttps: boolean): string;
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
	const DEFAULT_LOCKED_MERGE_GAP_MS = 60 * 1000;

	function pad(n: number): string {
		return String(n).padStart(2, "0");
	}

	function escapeHtml(str: string | number | null | undefined): string {
		return String(str ?? "").replace(
			/[&<>"']/g,
			(c) => HTML_ESCAPE_MAP[c] ?? c,
		);
	}

	function formatPairingTokenHtml(token: string): string {
		const raw = String(token ?? "");
		if (raw.length === 0) {
			return "";
		}
		const chunks: string[] = [];
		for (let i = 0; i < raw.length; i += 4) {
			const slice = raw.slice(i, i + 4);
			let inner = "";
			for (let j = 0; j < slice.length; j++) {
				const ch = slice.charAt(j);
				const escaped = escapeHtml(ch);
				if (ch >= "0" && ch <= "9") {
					inner += `<span class="tok-digit">${escaped}</span>`;
				} else if ((ch >= "A" && ch <= "Z") || (ch >= "a" && ch <= "z")) {
					inner += `<span class="tok-letter">${escaped}</span>`;
				} else {
					inner += `<span class="tok-sym">${escaped}</span>`;
				}
			}
			chunks.push(`<span class="tok-chunk">${inner}</span>`);
		}
		return chunks.join("");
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
		const intervalMin = Math.max(1, safeInterval);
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

	function minReportIntervalForDevice(device?: {
		device_class?: string;
		platform?: string;
		latest_heartbeat?: {
			device_class?: string;
			platform?: string;
		};
	}): number {
		const platform = (
			device?.platform ||
			device?.latest_heartbeat?.platform ||
			""
		).toLowerCase();
		const deviceClass = (
			device?.device_class ||
			device?.latest_heartbeat?.device_class ||
			""
		).toLowerCase();
		if (
			deviceClass === "desktop" ||
			platform === "linux" ||
			platform === "windows"
		) {
			return 1;
		}
		return 5;
	}

	const BUILD_VERSION_RE = /^(\d{4}\.\d{2}\.\d{2}_\d{4})(?:-([0-9a-fA-F]+))?$/;
	const SEMVER_RE = /^(\d+)\.(\d+)(?:\.(\d+))?(?:[-+].*)?$/;

	function resolveDeviceVersion(device?: {
		app_version?: string;
		latest_heartbeat?: {
			app_version?: string;
		};
	}): string {
		const direct = (device?.app_version ?? "").trim();
		if (direct) return direct;
		return (device?.latest_heartbeat?.app_version ?? "").trim();
	}

	function formatDeviceModelInfo(hb?: {
		device_class?: string;
		platform?: string;
		device_model?: string;
		os_version?: string;
		android_sdk?: number;
	}): string {
		if (!hb) return "";
		const isDesktop =
			hb.device_class === "desktop" ||
			hb.platform === "linux" ||
			hb.platform === "windows";
		const model = (hb.device_model ?? "").trim();
		if (isDesktop) {
			const osInfo = (hb.os_version || hb.platform || "desktop").trim();
			if (model && osInfo) return `${model} (${osInfo})`;
			return model || osInfo;
		}
		const sdk =
			typeof hb.android_sdk === "number" && hb.android_sdk > 0
				? `SDK ${hb.android_sdk}`
				: "";
		if (model && sdk) return `${model} (${sdk})`;
		return model || sdk;
	}

	function formatKpiBreakdownHtml(
		items: readonly { label: string; durationMs: number }[],
	): string {
		return items
			.map(
				(item) =>
					`<div class="kpi-breakdown-row">${escapeHtml(item.label)}: ${fmtDuration(item.durationMs)}</div>`,
			)
			.join("");
	}

	function resolveExpectedDeviceVersion(
		device?: {
			platform?: string;
			device_class?: string;
			latest_heartbeat?: {
				platform?: string;
				device_class?: string;
			};
		},
		serverVersion: string = "",
		clientVersions?: Readonly<Record<string, string>>,
	): string {
		const rawPlatform = (
			device?.platform ||
			device?.latest_heartbeat?.platform ||
			""
		)
			.trim()
			.toLowerCase();
		const platformKey =
			rawPlatform === "linux" || rawPlatform === "windows"
				? rawPlatform
				: "android";
		const published = (clientVersions?.[platformKey] ?? "").trim();
		if (published) {
			return published;
		}
		return (serverVersion ?? "").trim();
	}

	function normalizeVersionToken(raw?: string | null): string {
		const trimmed = (raw ?? "").trim();
		return trimmed.replace(/^[vV](?=\d)/, "");
	}

	function classifyDeviceVersion(
		deviceVersion?: string | null,
		serverVersion?: string | null,
	): DeviceVersionStatus {
		const dev = normalizeVersionToken(deviceVersion);
		const srv = normalizeVersionToken(serverVersion);
		if (!dev || !srv) {
			return "unknown";
		}
		if (dev.toLowerCase() === srv.toLowerCase()) {
			return "current";
		}

		const devBuild = BUILD_VERSION_RE.exec(dev);
		const srvBuild = BUILD_VERSION_RE.exec(srv);
		if (devBuild && srvBuild) {
			const devTs = devBuild[1] ?? "";
			const srvTs = srvBuild[1] ?? "";
			const devHash = (devBuild[2] ?? "").toLowerCase();
			const srvHash = (srvBuild[2] ?? "").toLowerCase();
			// Treat builds from the same commit hash as current even when built minutes apart.
			if (devHash && srvHash && devHash === srvHash) {
				return "current";
			}
			if (devTs < srvTs) {
				return "behind";
			}
			if (devTs > srvTs) {
				return "current";
			}
			if (devHash && srvHash && devHash !== srvHash) {
				return "behind";
			}
			return "current";
		}
		if (srvBuild && !devBuild) {
			return "behind";
		}
		if (devBuild && !srvBuild) {
			return "current";
		}

		const devSem = SEMVER_RE.exec(dev);
		const srvSem = SEMVER_RE.exec(srv);
		if (devSem && srvSem) {
			const devParts = [
				parseInt(devSem[1] ?? "0", 10),
				parseInt(devSem[2] ?? "0", 10),
				parseInt(devSem[3] ?? "0", 10),
			];
			const srvParts = [
				parseInt(srvSem[1] ?? "0", 10),
				parseInt(srvSem[2] ?? "0", 10),
				parseInt(srvSem[3] ?? "0", 10),
			];
			for (let i = 0; i < 3; i++) {
				const dPart = devParts[i] ?? 0;
				const sPart = srvParts[i] ?? 0;
				if (dPart < sPart) return "behind";
				if (dPart > sPart) return "current";
			}
			return "current";
		}

		return "unknown";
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
			const f =
				d.irregular_checkins || isDesktopInactiveHeartbeat(d.latest_heartbeat)
					? "ok"
					: classifyReportFreshness(
							d.last_seen_ms,
							d.latest_heartbeat?.report_interval_minutes ||
								d.report_interval_minutes ||
								15,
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

	function compareDeviceNames(
		a: { device_id: string; device_label?: string },
		b: { device_id: string; device_label?: string },
	): number {
		const nameA = (a.device_label || a.device_id).toLowerCase();
		const nameB = (b.device_label || b.device_id).toLowerCase();
		if (nameA !== nameB) {
			return nameA < nameB ? -1 : 1;
		}
		if (a.device_id !== b.device_id) {
			return a.device_id < b.device_id ? -1 : 1;
		}
		return 0;
	}

	function buildCombinedHealthRollup(
		devices: readonly DeviceHealthInput[],
		nowMs: number = Date.now(),
		serverVersion: string = "",
		clientVersions?: Readonly<Record<string, string>>,
	): CombinedHealthRollup {
		const sorted = devices.slice().sort(compareDeviceNames);
		const issues: DeviceHealthIssue[] = [];
		let healthyCount = 0;

		for (const d of sorted) {
			const name = d.device_label || d.device_id;
			const hb = d.latest_heartbeat;
			const isDesktop =
				hb?.device_class === "desktop" ||
				hb?.platform === "linux" ||
				hb?.platform === "windows";
			const isCleanInactive = isDesktopInactiveHeartbeat(hb);
			const isIrregular = Boolean(d.irregular_checkins);
			const freshness: ReportFreshness =
				isCleanInactive || isIrregular
					? "ok"
					: classifyReportFreshness(
							d.last_seen_ms,
							hb?.report_interval_minutes || d.report_interval_minutes || 15,
							nowMs,
						);

			const devIssues: DeviceHealthIssue[] = [];
			if (freshness === "warn") {
				devIssues.push({
					device_id: d.device_id,
					device_name: name,
					severity: "warn",
					label: "overdue",
				});
			} else if (freshness === "stale") {
				devIssues.push({
					device_id: d.device_id,
					device_name: name,
					severity: "stale",
					label: "stale",
				});
			}
			if (!d.paired) {
				devIssues.push({
					device_id: d.device_id,
					device_name: name,
					severity: "warn",
					label: "unpaired",
				});
			}
			const expectedVersion = resolveExpectedDeviceVersion(
				d,
				serverVersion,
				clientVersions,
			);
			if (
				expectedVersion &&
				classifyDeviceVersion(resolveDeviceVersion(d), expectedVersion) ===
					"behind"
			) {
				devIssues.push({
					device_id: d.device_id,
					device_name: name,
					severity: "stale",
					label: "update available",
				});
			}
			if (hb) {
				const checks: Array<[boolean | undefined, string]> = isDesktop
					? [
							[hb.usage_access_granted, "Session OFF"],
							[hb.notification_access_granted, "Media OFF"],
							[hb.accessibility_enabled, "Window Tracker OFF"],
							[hb.battery_opt_ignored, "Watchdog OFF"],
						]
					: [
							[hb.usage_access_granted, "Usage OFF"],
							[hb.notification_access_granted, "Notifications OFF"],
							[hb.accessibility_enabled, "Accessibility/PiP OFF"],
							[hb.battery_opt_ignored, "No Battery Opt OFF"],
						];
				for (const [ok, label] of checks) {
					if (!ok) {
						devIssues.push({
							device_id: d.device_id,
							device_name: name,
							severity: "warn",
							label,
						});
					}
				}
			}

			if (devIssues.length === 0) {
				healthyCount++;
			} else {
				for (const issue of devIssues) {
					issues.push(issue);
				}
			}
		}

		return {
			totalDevices: sorted.length,
			healthyCount,
			issues,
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

	function toggleTimelineLock(lockedIdx: number, clickedIdx: number): number {
		if (!Number.isInteger(clickedIdx) || clickedIdx < 0) {
			return -1;
		}
		return lockedIdx === clickedIdx ? -1 : clickedIdx;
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

	function formatMediaTrack(s: MediaSessionInput): string {
		const parts: string[] = [];
		if (s.media_title) parts.push(s.media_title);
		if (s.media_artist) parts.push(s.media_artist);
		return parts.join(" — ");
	}

	function pushUnique(list: string[], value: string): void {
		if (value && !list.includes(value)) {
			list.push(value);
		}
	}

	function computeUnionDurationMs(
		sessions: readonly { start_ms: number; end_ms: number }[],
	): number {
		const intervals: Array<{ start: number; end: number }> = [];
		for (const s of sessions) {
			if (
				Number.isFinite(s.start_ms) &&
				Number.isFinite(s.end_ms) &&
				s.end_ms > s.start_ms
			) {
				intervals.push({ start: s.start_ms, end: s.end_ms });
			}
		}
		if (intervals.length === 0) return 0;
		intervals.sort((a, b) => a.start - b.start || a.end - b.end);
		const first = intervals[0];
		if (!first) return 0;
		let total = 0;
		let curStart = first.start;
		let curEnd = first.end;
		for (let i = 1; i < intervals.length; i++) {
			const iv = intervals[i];
			if (!iv) continue;
			if (iv.start <= curEnd) {
				if (iv.end > curEnd) curEnd = iv.end;
			} else {
				total += curEnd - curStart;
				curStart = iv.start;
				curEnd = iv.end;
			}
		}
		total += curEnd - curStart;
		return total;
	}

	function resolveDisplayAppLabel(
		pkg: string,
		sessions: readonly MediaSessionInput[],
	): string {
		let fallback = pkg;
		for (const s of sessions) {
			if (s.app_label) {
				if (s.app_label !== pkg) {
					return s.app_label;
				}
				fallback = s.app_label;
			}
		}
		return fallback;
	}

	// Pass 1: Merge consecutive sessions for the same (device, app, track) regardless of screen_state
	// when the silence gap is strictly less than maxGapMs, tracking locked and unlocked durations.
	// Pass 2 (hybrid): Merge adjacent purely locked rows for the same (device, app) within maxGapMs
	// across track changes so locked playlists stay compact without creating overlapping spans.
	function mergeMediaSessionsForDisplay(
		sessions: readonly MediaSessionInput[],
		maxGapMs: number = DEFAULT_LOCKED_MERGE_GAP_MS,
	): DisplayMediaSession[] {
		if (!sessions || sessions.length === 0) {
			return [];
		}
		const gapLimit =
			Number.isFinite(maxGapMs) && maxGapMs >= 0
				? maxGapMs
				: DEFAULT_LOCKED_MERGE_GAP_MS;

		interface MediaGroup {
			device_id?: string;
			package_name: string;
			start_ms: number;
			end_ms: number;
			members: MediaSessionInput[];
			purelyLocked: boolean;
		}

		// Pass 1: group by (device, app, track) across locked and unlocked states.
		const byTrackKey: Record<string, MediaSessionInput[]> = Object.create(null);
		for (const s of sessions) {
			const key = `${s.device_id || ""}\u0000${s.package_name || ""}\u0000${formatMediaTrack(s)}`;
			let bucket = byTrackKey[key];
			if (!bucket) {
				bucket = [];
				byTrackKey[key] = bucket;
			}
			bucket.push(s);
		}

		const pass1ByPkg: Record<string, MediaGroup[]> = Object.create(null);
		for (const key of Object.keys(byTrackKey)) {
			const rawList = byTrackKey[key];
			if (!rawList) continue;
			const list = rawList
				.slice()
				.sort((a, b) => a.start_ms - b.start_ms || a.end_ms - b.end_ms);
			const trackGroups: MediaGroup[] = [];
			for (const s of list) {
				const prev = trackGroups[trackGroups.length - 1];
				if (prev && s.start_ms - prev.end_ms < gapLimit) {
					if (s.end_ms > prev.end_ms) {
						prev.end_ms = s.end_ms;
					}
					prev.members.push(s);
					if (s.screen_state !== "locked") {
						prev.purelyLocked = false;
					}
				} else {
					trackGroups.push({
						device_id: s.device_id,
						package_name: s.package_name || "",
						start_ms: s.start_ms,
						end_ms: s.end_ms,
						members: [s],
						purelyLocked: s.screen_state === "locked",
					});
				}
			}
			for (const g of trackGroups) {
				const pkgKey = `${g.device_id || ""}\u0000${g.package_name}`;
				let pkgList = pass1ByPkg[pkgKey];
				if (!pkgList) {
					pkgList = [];
					pass1ByPkg[pkgKey] = pkgList;
				}
				pkgList.push(g);
			}
		}

		// Pass 2: merge adjacent purely locked groups for the same (device, app) across tracks.
		const finalGroups: MediaGroup[] = [];
		for (const pkgKey of Object.keys(pass1ByPkg)) {
			const groups = pass1ByPkg[pkgKey];
			if (!groups) continue;
			groups.sort((a, b) => a.start_ms - b.start_ms || a.end_ms - b.end_ms);
			const mergedPkg: MediaGroup[] = [];
			for (const g of groups) {
				const prev = mergedPkg[mergedPkg.length - 1];
				if (
					prev &&
					prev.purelyLocked &&
					g.purelyLocked &&
					g.start_ms - prev.end_ms < gapLimit
				) {
					if (g.end_ms > prev.end_ms) {
						prev.end_ms = g.end_ms;
					}
					for (const m of g.members) {
						prev.members.push(m);
					}
				} else {
					mergedPkg.push(g);
				}
			}
			for (const g of mergedPkg) {
				finalGroups.push(g);
			}
		}

		const result: DisplayMediaSession[] = [];
		for (const g of finalGroups) {
			const members = g.members
				.slice()
				.sort((a, b) => a.start_ms - b.start_ms || a.end_ms - b.end_ms);
			const lockedMembers: MediaSessionInput[] = [];
			const unlockedMembers: MediaSessionInput[] = [];
			const outputs: string[] = [];
			const tracks: string[] = [];
			for (const m of members) {
				if (m.screen_state === "locked") {
					lockedMembers.push(m);
				} else {
					unlockedMembers.push(m);
				}
				pushUnique(outputs, m.audio_output);
				pushUnique(tracks, formatMediaTrack(m));
			}
			const lockedMs = computeUnionDurationMs(lockedMembers);
			const unlockedMs = computeUnionDurationMs(unlockedMembers);
			const durationMs = computeUnionDurationMs(members);
			const screenState =
				lockedMs > 0 && unlockedMs > 0
					? "mixed"
					: lockedMs > 0 || (durationMs === 0 && lockedMembers.length > 0)
						? "locked"
						: "screen_on";
			const entry: DisplayMediaSession = {
				package_name: g.package_name,
				app_label: resolveDisplayAppLabel(g.package_name, members),
				start_ms: g.start_ms,
				end_ms: g.end_ms,
				duration_ms: durationMs,
				locked_ms: lockedMs,
				unlocked_ms: unlockedMs,
				screen_state: screenState,
				audio_outputs: outputs,
				tracks,
				merged_count: members.length,
			};
			if (g.device_id) {
				entry.device_id = g.device_id;
			}
			result.push(entry);
		}

		result.sort(
			(a, b) =>
				b.start_ms - a.start_ms ||
				b.end_ms - a.end_ms ||
				a.package_name.localeCompare(b.package_name),
		);
		return result;
	}

	function resolvePreferredLabel(
		pkg: string,
		candidates: readonly string[],
		emptyFallback: string,
	): string {
		let fallback = pkg || emptyFallback;
		for (const label of candidates) {
			if (label) {
				if (label !== pkg) {
					return label;
				}
				fallback = label;
			}
		}
		return fallback;
	}

	// Merge consecutive PiP sessions for the same (device, pip_app) when the silence gap is
	// strictly less than maxGapMs, summarizing underlying apps sorted by duration descending.
	function mergePipSessionsForDisplay(
		sessions: readonly PipSessionInput[],
		maxGapMs: number = DEFAULT_LOCKED_MERGE_GAP_MS,
	): DisplayPipSession[] {
		if (!sessions || sessions.length === 0) {
			return [];
		}
		const gapLimit =
			Number.isFinite(maxGapMs) && maxGapMs >= 0
				? maxGapMs
				: DEFAULT_LOCKED_MERGE_GAP_MS;

		const byPipKey: Record<string, PipSessionInput[]> = Object.create(null);
		for (const s of sessions) {
			const key = `${s.device_id || ""}\u0000${s.pip_package || ""}`;
			let bucket = byPipKey[key];
			if (!bucket) {
				bucket = [];
				byPipKey[key] = bucket;
			}
			bucket.push(s);
		}

		const result: DisplayPipSession[] = [];
		for (const key of Object.keys(byPipKey)) {
			const rawList = byPipKey[key];
			if (!rawList) continue;
			const list = rawList
				.slice()
				.sort((a, b) => a.start_ms - b.start_ms || a.end_ms - b.end_ms);
			const groups: Array<{
				device_id?: string;
				pip_package: string;
				start_ms: number;
				end_ms: number;
				members: PipSessionInput[];
			}> = [];
			for (const s of list) {
				const prev = groups[groups.length - 1];
				if (prev && s.start_ms - prev.end_ms < gapLimit) {
					if (s.end_ms > prev.end_ms) {
						prev.end_ms = s.end_ms;
					}
					prev.members.push(s);
				} else {
					groups.push({
						device_id: s.device_id,
						pip_package: s.pip_package || "",
						start_ms: s.start_ms,
						end_ms: s.end_ms,
						members: [s],
					});
				}
			}

			for (const g of groups) {
				const sources: string[] = [];
				const underByPkg: Record<string, PipSessionInput[]> =
					Object.create(null);
				for (const m of g.members) {
					if (m.source) {
						pushUnique(sources, m.source);
					}
					const uPkg = m.under_package || "";
					let uList = underByPkg[uPkg];
					if (!uList) {
						uList = [];
						underByPkg[uPkg] = uList;
					}
					uList.push(m);
				}
				const underApps: DisplayPipUnderApp[] = [];
				for (const uPkg of Object.keys(underByPkg)) {
					const uMembers = underByPkg[uPkg];
					if (!uMembers) continue;
					underApps.push({
						package_name: uPkg,
						app_label: resolvePreferredLabel(
							uPkg,
							uMembers.map((m) => m.under_app_label),
							"Home / System",
						),
						duration_ms: computeUnionDurationMs(uMembers),
					});
				}
				underApps.sort(
					(a, b) =>
						b.duration_ms - a.duration_ms ||
						a.app_label.localeCompare(b.app_label) ||
						a.package_name.localeCompare(b.package_name),
				);
				const entry: DisplayPipSession = {
					pip_package: g.pip_package,
					pip_app_label: resolvePreferredLabel(
						g.pip_package,
						g.members.map((m) => m.pip_app_label),
						g.pip_package,
					),
					start_ms: g.start_ms,
					end_ms: g.end_ms,
					duration_ms: computeUnionDurationMs(g.members),
					under_apps: underApps,
					sources,
					merged_count: g.members.length,
				};
				if (g.device_id) {
					entry.device_id = g.device_id;
				}
				result.push(entry);
			}
		}

		result.sort(
			(a, b) =>
				b.start_ms - a.start_ms ||
				b.end_ms - a.end_ms ||
				a.pip_package.localeCompare(b.pip_package),
		);
		return result;
	}

	// Aggregate PiP overlap totals into one row per PiP app with a sorted list of underlying apps.
	function aggregatePipTotalsForDisplay(
		totals: readonly PipTotalInput[] | null | undefined,
	): DisplayPipTotal[] {
		if (!totals || totals.length === 0) {
			return [];
		}
		interface PipAcc {
			pip_package: string;
			pip_labels: string[];
			duration_ms: number;
			underByPkg: Record<
				string,
				{
					package_name: string;
					labels: string[];
					duration_ms: number;
				}
			>;
		}
		const byPip: Record<string, PipAcc> = Object.create(null);
		for (const r of totals) {
			const dur =
				Number.isFinite(r.duration_ms) && r.duration_ms > 0 ? r.duration_ms : 0;
			const pipPkg = r.pip_package || "";
			let acc = byPip[pipPkg];
			if (!acc) {
				acc = {
					pip_package: pipPkg,
					pip_labels: [],
					duration_ms: 0,
					underByPkg: Object.create(null),
				};
				byPip[pipPkg] = acc;
			}
			if (r.pip_app_label) {
				acc.pip_labels.push(r.pip_app_label);
			}
			acc.duration_ms += dur;
			const uPkg = r.under_package || "";
			let uAcc = acc.underByPkg[uPkg];
			if (!uAcc) {
				uAcc = {
					package_name: uPkg,
					labels: [],
					duration_ms: 0,
				};
				acc.underByPkg[uPkg] = uAcc;
			}
			if (r.under_app_label) {
				uAcc.labels.push(r.under_app_label);
			}
			uAcc.duration_ms += dur;
		}

		const result: DisplayPipTotal[] = [];
		for (const pipPkg of Object.keys(byPip)) {
			const acc = byPip[pipPkg];
			if (!acc) continue;
			const underApps: DisplayPipUnderApp[] = [];
			for (const uPkg of Object.keys(acc.underByPkg)) {
				const uAcc = acc.underByPkg[uPkg];
				if (!uAcc) continue;
				underApps.push({
					package_name: uPkg,
					app_label: resolvePreferredLabel(uPkg, uAcc.labels, "Home / System"),
					duration_ms: uAcc.duration_ms,
				});
			}
			underApps.sort(
				(a, b) =>
					b.duration_ms - a.duration_ms ||
					a.app_label.localeCompare(b.app_label) ||
					a.package_name.localeCompare(b.package_name),
			);
			result.push({
				pip_package: acc.pip_package,
				pip_app_label: resolvePreferredLabel(
					acc.pip_package,
					acc.pip_labels,
					acc.pip_package,
				),
				duration_ms: acc.duration_ms,
				under_apps: underApps,
			});
		}
		result.sort(
			(a, b) =>
				b.duration_ms - a.duration_ms ||
				a.pip_app_label.localeCompare(b.pip_app_label) ||
				a.pip_package.localeCompare(b.pip_package),
		);
		return result;
	}

	function parseDashboardSelection(raw: string): DashboardSelection | null {
		if (!raw) return null;
		if (raw.startsWith("profile:")) {
			const id = raw.slice("profile:".length).trim();
			return id ? { kind: "profile", id } : null;
		}
		if (raw.startsWith("device:")) {
			const id = raw.slice("device:".length).trim();
			return id ? { kind: "device", id } : null;
		}
		if (raw.startsWith("devices:")) {
			const parts = raw
				.slice("devices:".length)
				.split(",")
				.map((s) => s.trim())
				.filter((s) => s.length > 0);
			const seen = new Set<string>();
			const ids: string[] = [];
			for (const id of parts) {
				if (!seen.has(id)) {
					seen.add(id);
					ids.push(id);
				}
			}
			const firstId = ids[0];
			if (firstId === undefined) return null;
			if (ids.length === 1) return { kind: "device", id: firstId };
			return { kind: "devices", ids };
		}
		return null;
	}

	function serializeDashboardSelection(sel: DashboardSelection | null): string {
		if (!sel) return "";
		if (sel.kind === "profile") return `profile:${sel.id}`;
		if (sel.kind === "device") return `device:${sel.id}`;
		const firstId = sel.ids[0];
		if (firstId === undefined) return "";
		if (sel.ids.length === 1) return `device:${firstId}`;
		return `devices:${sel.ids.join(",")}`;
	}

	function buildTimelineQueryParams(
		sel: DashboardSelection,
		startMs: number,
		endMs: number,
		bucketMinutes: string | number,
	): string {
		const targetParams =
			sel.kind === "profile"
				? `profile_id=${encodeURIComponent(sel.id)}`
				: sel.kind === "device"
					? `device_id=${encodeURIComponent(sel.id)}`
					: sel.ids
							.map((id) => `device_id=${encodeURIComponent(id)}`)
							.join("&");
		return (
			`${targetParams}` +
			`&start_ms=${startMs}&end_ms=${endMs}` +
			`&bucket_minutes=${encodeURIComponent(String(bucketMinutes))}`
		);
	}

	function sumMergedIntervals(intervals: Array<[number, number]>): number {
		if (intervals.length === 0) {
			return 0;
		}
		intervals.sort((a, b) => a[0] - b[0] || a[1] - b[1]);
		let total = 0;
		const first = intervals[0];
		if (!first) {
			return 0;
		}
		let curStart = first[0];
		let curEnd = first[1];
		for (let i = 1; i < intervals.length; i++) {
			const next = intervals[i];
			if (!next) continue;
			if (next[0] <= curEnd) {
				if (next[1] > curEnd) {
					curEnd = next[1];
				}
			} else {
				total += curEnd - curStart;
				curStart = next[0];
				curEnd = next[1];
			}
		}
		total += curEnd - curStart;
		return total;
	}

	function summarizeMediaSessionTotals(
		sessions: readonly MediaSessionInput[] | null | undefined,
		windowStartMs?: number,
		windowEndMs?: number,
	): MediaTotalsSummary {
		if (!sessions || sessions.length === 0) {
			return { combinedMs: 0, lockedMs: 0, unlockedMs: 0 };
		}
		const hasBounds =
			typeof windowStartMs === "number" &&
			typeof windowEndMs === "number" &&
			Number.isFinite(windowStartMs) &&
			Number.isFinite(windowEndMs) &&
			windowEndMs > windowStartMs;

		const allIntervals: Array<[number, number]> = [];
		const lockedIntervals: Array<[number, number]> = [];
		const unlockedIntervals: Array<[number, number]> = [];

		for (const s of sessions) {
			if (
				!s ||
				!Number.isFinite(s.start_ms) ||
				!Number.isFinite(s.end_ms) ||
				s.end_ms <= s.start_ms
			) {
				continue;
			}
			let start = s.start_ms;
			let end = s.end_ms;
			if (hasBounds) {
				if (start < windowStartMs) start = windowStartMs;
				if (end > windowEndMs) end = windowEndMs;
				if (end <= start) continue;
			}
			allIntervals.push([start, end]);
			if (s.screen_state === "locked") {
				lockedIntervals.push([start, end]);
			} else {
				unlockedIntervals.push([start, end]);
			}
		}

		return {
			combinedMs: sumMergedIntervals(allIntervals),
			lockedMs: sumMergedIntervals(lockedIntervals),
			unlockedMs: sumMergedIntervals(unlockedIntervals),
		};
	}

	function summarizeMediaSessionTotalsByApp(
		sessions: readonly MediaSessionInput[] | null | undefined,
		windowStartMs?: number,
		windowEndMs?: number,
	): MediaAppTotalSummary[] {
		if (!sessions || sessions.length === 0) {
			return [];
		}
		const hasBounds =
			typeof windowStartMs === "number" &&
			typeof windowEndMs === "number" &&
			Number.isFinite(windowStartMs) &&
			Number.isFinite(windowEndMs) &&
			windowEndMs > windowStartMs;

		const byPkg: Record<
			string,
			{
				package_name: string;
				labels: string[];
				all: Array<[number, number]>;
				locked: Array<[number, number]>;
				unlocked: Array<[number, number]>;
			}
		> = Object.create(null);

		for (const s of sessions) {
			if (
				!s ||
				!Number.isFinite(s.start_ms) ||
				!Number.isFinite(s.end_ms) ||
				s.end_ms <= s.start_ms
			) {
				continue;
			}
			let start = s.start_ms;
			let end = s.end_ms;
			if (hasBounds) {
				if (start < windowStartMs) start = windowStartMs;
				if (end > windowEndMs) end = windowEndMs;
				if (end <= start) continue;
			}
			const pkg = s.package_name || "";
			let acc = byPkg[pkg];
			if (!acc) {
				acc = {
					package_name: pkg,
					labels: [],
					all: [],
					locked: [],
					unlocked: [],
				};
				byPkg[pkg] = acc;
			}
			if (s.app_label) {
				acc.labels.push(s.app_label);
			}
			acc.all.push([start, end]);
			if (s.screen_state === "locked") {
				acc.locked.push([start, end]);
			} else {
				acc.unlocked.push([start, end]);
			}
		}

		const result: MediaAppTotalSummary[] = [];
		for (const pkg of Object.keys(byPkg)) {
			const acc = byPkg[pkg];
			if (!acc) continue;
			const combinedMs = sumMergedIntervals(acc.all);
			if (combinedMs <= 0) continue;
			result.push({
				package_name: acc.package_name,
				app_label: resolvePreferredLabel(
					acc.package_name,
					acc.labels,
					acc.package_name || "Unknown",
				),
				combinedMs,
				lockedMs: sumMergedIntervals(acc.locked),
				unlockedMs: sumMergedIntervals(acc.unlocked),
			});
		}

		result.sort(
			(a, b) =>
				b.combinedMs - a.combinedMs ||
				a.app_label.localeCompare(b.app_label) ||
				a.package_name.localeCompare(b.package_name),
		);
		return result;
	}

	function partitionAppTotals<T extends { duration_ms: number }>(
		rows: readonly T[] | null | undefined,
		thresholdMs: number = 2 * 60 * 1000,
	): AppTotalsPartition<T> {
		const major: T[] = [];
		const minor: T[] = [];
		let minorTotalMs = 0;
		if (!rows || rows.length === 0) {
			return { major, minor, minorTotalMs };
		}
		const limit =
			Number.isFinite(thresholdMs) && thresholdMs > 0
				? thresholdMs
				: 2 * 60 * 1000;
		for (const r of rows) {
			const dur = Number.isFinite(r.duration_ms) ? r.duration_ms : 0;
			if (dur < limit) {
				minor.push(r);
				if (dur > 0) {
					minorTotalMs += dur;
				}
			} else {
				major.push(r);
			}
		}
		return { major, minor, minorTotalMs };
	}

	function parseQueryString(search: string): Record<string, string> {
		const out: Record<string, string> = {};
		const raw = (search || "").replace(/^\?/, "");
		if (!raw) return out;
		for (const part of raw.split("&")) {
			if (!part) continue;
			const eq = part.indexOf("=");
			const rawKey = eq >= 0 ? part.slice(0, eq) : part;
			const rawVal = eq >= 0 ? part.slice(eq + 1) : "";
			try {
				const key = decodeURIComponent(rawKey.replace(/\+/g, " "));
				const val = decodeURIComponent(rawVal.replace(/\+/g, " "));
				if (key && !(key in out)) {
					out[key] = val;
				}
			} catch {
				// Ignore malformed percent-encoding.
			}
		}
		return out;
	}

	function parseDashboardUrlState(
		search: string,
		hash: string,
		todayIso = "",
		allowedBuckets: readonly string[] = ["5", "15", "60"],
	): DashboardUrlState {
		const params = parseQueryString(search);
		const view: "dashboard" | "settings" =
			params.view === "settings" || hash === "#settings"
				? "settings"
				: "dashboard";

		const parsedTarget = parseDashboardSelection(params.target ?? "");
		const target = parsedTarget
			? serializeDashboardSelection(parsedTarget)
			: "";

		let date = "";
		const rawDate = (params.date ?? "").trim();
		if (rawDate && parseLocalDayRange(rawDate, 1) !== null) {
			date = todayIso && rawDate > todayIso ? todayIso : rawDate;
		}

		const rawDays = (params.days ?? "").trim();
		const days = rawDays === "1" || rawDays === "7" ? rawDays : "";

		const rawBucket = (params.bucket ?? "").trim();
		const bucket =
			rawBucket && allowedBuckets.includes(rawBucket) ? rawBucket : "";

		const layout: "device" | "combined" =
			params.layout === "combined" ? "combined" : "device";

		return { view, target, date, days, bucket, layout };
	}

	function buildDashboardUrl(
		pathname: string,
		state: Partial<DashboardUrlState>,
	): string {
		const pairs: string[] = [];
		const push = (k: string, v: string): void => {
			pairs.push(`${encodeURIComponent(k)}=${encodeURIComponent(v)}`);
		};
		if (state.view === "settings") {
			push("view", "settings");
		}
		if (state.target) {
			const parsed = parseDashboardSelection(state.target);
			if (parsed) {
				push("target", serializeDashboardSelection(parsed));
			}
		}
		if (state.date && parseLocalDayRange(state.date, 1) !== null) {
			push("date", state.date);
		}
		if (state.days === "1" || state.days === "7") {
			push("days", state.days);
		}
		if (state.bucket && /^\d+$/.test(state.bucket)) {
			push("bucket", state.bucket);
		}
		if (state.layout === "combined") {
			push("layout", "combined");
		}
		const base = pathname || "/";
		return pairs.length > 0 ? `${base}?${pairs.join("&")}` : base;
	}

	function parseThemeCookie(cookieHeader: string): "light" | "dark" | "" {
		if (!cookieHeader) return "";
		for (const part of cookieHeader.split(";")) {
			const trimmed = part.trim();
			if (!trimmed) continue;
			const eq = trimmed.indexOf("=");
			if (eq < 0) continue;
			const name = trimmed.slice(0, eq).trim();
			if (name !== "phonemon_theme") continue;
			const value = trimmed
				.slice(eq + 1)
				.trim()
				.toLowerCase();
			if (value === "light" || value === "dark") {
				return value;
			}
		}
		return "";
	}

	function buildThemeCookie(theme: "light" | "dark", isHttps: boolean): string {
		const normalized = theme === "light" ? "light" : "dark";
		const secure = isHttps ? "; Secure" : "";
		return `phonemon_theme=${normalized}; Path=/; Max-Age=31536000; SameSite=Lax${secure}`;
	}

	global.PhoneMonHelpers = {
		classifyReportFreshness,
		formatLastSeenText,
		isDesktopInactiveHeartbeat,
		minReportIntervalForDevice,
		resolveDeviceVersion,
		formatDeviceModelInfo,
		formatKpiBreakdownHtml,
		resolveExpectedDeviceVersion,
		classifyDeviceVersion,
		aggregateProfileFreshness,
		buildCombinedHealthRollup,
		isEmptyFutureBucket,
		canStepForwardPeriod,
		findContiguousBucketIndex,
		findLastNonFutureBucketIndex,
		toggleTimelineLock,
		getHoldRepeatTiming,
		escapeHtml,
		formatPairingTokenHtml,
		fmtDuration,
		fmtMinutes,
		fmtIsoDateTime,
		parseLocalDayRange,
		shiftLocalISO,
		validateAutoRefreshMinutes,
		shouldPersistPairIngestUrl,
		mergeMediaSessionsForDisplay,
		mergePipSessionsForDisplay,
		aggregatePipTotalsForDisplay,
		summarizeMediaSessionTotals,
		summarizeMediaSessionTotalsByApp,
		partitionAppTotals,
		parseDashboardSelection,
		serializeDashboardSelection,
		buildTimelineQueryParams,
		parseDashboardUrlState,
		buildDashboardUrl,
		parseThemeCookie,
		buildThemeCookie,
	};
})(globalThis as typeof globalThis & Window);
