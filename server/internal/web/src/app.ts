interface Heartbeat {
	timestamp_ms: number;
	usage_access_granted: boolean;
	notification_access_granted: boolean;
	accessibility_enabled: boolean;
	battery_opt_ignored: boolean;
	app_version: string;
	android_sdk: number;
	device_model: string;
	report_interval_minutes?: number;
	source?: string;
	device_class?: string;
	platform?: string;
	os_version?: string;
}

interface DeviceSummary {
	device_id: string;
	device_label: string;
	profile_id?: string;
	client_cert_cn?: string;
	device_class?: string;
	platform?: string;
	app_version?: string;
	report_interval_minutes?: number;
	irregular_checkins?: boolean;
	last_seen_ms: number;
	paired: boolean;
	paired_at_ms?: number;
	hardware_backed: boolean;
	key_fingerprint?: string;
	last_seq?: number;
	latest_heartbeat?: Heartbeat;
}

interface Profile {
	profile_id: string;
	display_name: string;
	created_at_ms: number;
	devices?: DeviceSummary[];
}

interface TamperEvent {
	id: number;
	device_id: string;
	timestamp_ms: number;
	event_type: string;
	details: string;
}

interface TimelineBucket {
	start_ms: number;
	end_ms: number;
	screen_on_ms: number;
	foreground_ms: number;
	pip_ms: number;
	locked_media_ms: number;
	hotspot_ms: number;
	heartbeat_count: number;
	server_checkin_count: number;
	missed_checkin?: boolean;
	tamper_events?: TamperEvent[];
	status: "alive" | "degraded" | "inactive" | "missing" | string;
	disabled_permissions?: string[];
	apps?: Record<string, number>;
	pip_apps?: Record<string, number>;
	locked_apps?: Record<string, number>;
	media_titles?: string[];
}

interface AppTotal {
	package_name: string;
	app_label: string;
	duration_ms: number;
}

interface PipTotal {
	pip_package: string;
	pip_app_label: string;
	under_package: string;
	under_app_label: string;
	duration_ms: number;
}

interface LockedMediaTotal {
	package_name: string;
	app_label: string;
	audio_output: string;
	duration_ms: number;
}

interface PipSession {
	id: string;
	device_id?: string;
	pip_package: string;
	pip_app_label: string;
	under_package: string;
	under_app_label: string;
	start_ms: number;
	end_ms: number;
	source: string;
}

interface MediaSession {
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

interface HotspotSession {
	id: string;
	device_id?: string;
	start_ms: number;
	end_ms: number;
	source: string;
}

interface DeviceTimelineSummary {
	device_id: string;
	total_screen_on_ms: number;
	total_foreground_ms: number;
	total_pip_ms: number;
	total_locked_media_ms: number;
	total_hotspot_ms: number;
	total_heartbeats: number;
	total_server_checkins: number;
	total_missed_checkins?: number;
	total_tamper_events?: number;
	buckets?: TimelineBucket[];
	app_totals?: AppTotal[];
	pip_totals?: PipTotal[];
	locked_media_totals?: LockedMediaTotal[];
}

interface TimelineSummary {
	window_start_ms?: number;
	window_end_ms?: number;
	bucket_minutes: number;
	total_screen_on_ms: number;
	total_foreground_ms: number;
	total_pip_ms: number;
	total_locked_media_ms: number;
	total_hotspot_ms: number;
	total_heartbeats: number;
	total_server_checkins: number;
	total_missed_checkins?: number;
	total_tamper_events?: number;
	buckets?: TimelineBucket[];
	app_totals?: AppTotal[];
	pip_totals?: PipTotal[];
	locked_media_totals?: LockedMediaTotal[];
	pip_sessions?: PipSession[];
	locked_media_sessions?: MediaSession[];
	media_sessions?: MediaSession[];
	hotspot_sessions?: HotspotSession[];
	tamper_events?: TamperEvent[];
	device_timelines?: DeviceTimelineSummary[];
}

interface DevicesResponse {
	devices?: DeviceSummary[];
}

interface ProfilesResponse {
	profiles?: Profile[];
}

interface TamperResponse {
	events?: TamperEvent[];
}

interface PairingStartResponse {
	pairing_token: string;
	device_id?: string;
	expires_at_ms: number;
}

interface UnlockStartResponse {
	device_id?: string;
	issued_at_ms: number;
	expires_at_ms: number;
	window_ms: number;
	nonce: string;
	signature_b64u: string;
	qr_uri: string;
}

interface ApiErrorBody {
	error?: string;
}

function requireElement<T extends HTMLElement>(id: string): T {
	const el = document.getElementById(id);
	if (!el) {
		throw new Error(`Missing required dashboard element: #${id}`);
	}
	return el as T;
}

const deviceSelect = requireElement<HTMLSelectElement>("deviceSelect");
const multiDevicePicker = requireElement<HTMLElement>("multiDevicePicker");
const multiDeviceBtn = requireElement<HTMLButtonElement>("multiDeviceBtn");
const multiDeviceMenu = requireElement<HTMLElement>("multiDeviceMenu");
const multiDeviceList = requireElement<HTMLElement>("multiDeviceList");
const multiDeviceClearBtn = requireElement<HTMLButtonElement>(
	"multiDeviceClearBtn",
);
const prevDayBtn = requireElement<HTMLButtonElement>("prevDayBtn");
const dateInput = requireElement<HTMLInputElement>("dateInput");
const nextDayBtn = requireElement<HTMLButtonElement>("nextDayBtn");
const todayBtn = requireElement<HTMLButtonElement>("todayBtn");
const rangeSelect = requireElement<HTMLSelectElement>("rangeSelect");
const bucketSelect = requireElement<HTMLSelectElement>("bucketSelect");
const autoRefreshSelect = document.getElementById(
	"autoRefreshSelect",
) as HTMLSelectElement | null;
const refreshBtn = requireElement<HTMLButtonElement>("refreshBtn");
const themeToggleBtn = document.getElementById(
	"themeToggleBtn",
) as HTMLButtonElement | null;
const themeIconSun = document.getElementById("themeIconSun");
const themeIconMoon = document.getElementById("themeIconMoon");
const themeDarkBtn = document.getElementById(
	"themeDarkBtn",
) as HTMLButtonElement | null;
const themeLightBtn = document.getElementById(
	"themeLightBtn",
) as HTMLButtonElement | null;
const settingsBtn = requireElement<HTMLButtonElement>("settingsBtn");
const backToDashboardBtn =
	requireElement<HTMLButtonElement>("backToDashboardBtn");
const dashboardControls = requireElement<HTMLElement>("dashboardControls");
const dashboardView = requireElement<HTMLElement>("dashboardView");
const settingsView = requireElement<HTMLElement>("settingsView");
const errorBanner = requireElement<HTMLElement>("errorBanner");
const profileIdInput = requireElement<HTMLInputElement>("profileIdInput");
const profileNameInput = requireElement<HTMLInputElement>("profileNameInput");
const saveProfileBtn = requireElement<HTMLButtonElement>("saveProfileBtn");
const pairIngestUrlInput = document.getElementById(
	"pairIngestUrlInput",
) as HTMLInputElement | null;
const pairDeviceIdInput = requireElement<HTMLInputElement>("pairDeviceIdInput");
const pairDeviceLabelInput = document.getElementById(
	"pairDeviceLabelInput",
) as HTMLInputElement | null;
const pairIntervalInput = document.getElementById(
	"pairIntervalInput",
) as HTMLInputElement | null;
const pairWifiOnlyInput = document.getElementById(
	"pairWifiOnlyInput",
) as HTMLInputElement | null;
const generateTokenBtn = requireElement<HTMLButtonElement>("generateTokenBtn");
const generateUnlockBtn =
	requireElement<HTMLButtonElement>("generateUnlockBtn");
const pairingTokenBox = requireElement<HTMLElement>("pairingTokenBox");
const serverVersionEl = document.getElementById("serverVersion");
const clientDownloadsWrap = document.getElementById("clientDownloadsWrap");

function requireHelpers(): PhoneMonHelpersModule {
	if (!window.PhoneMonHelpers) {
		throw new Error("Missing required PhoneMonHelpers module");
	}
	return window.PhoneMonHelpers;
}

const H = requireHelpers();
const {
	classifyReportFreshness,
	formatLastSeenText,
	isDesktopInactiveHeartbeat,
	minReportIntervalForDevice,
	resolveDeviceVersion,
	formatDeviceModelInfo,
	formatKpiBreakdownHtml,
	resolveExpectedDeviceVersion,
	classifyDeviceVersion,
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
} = H;

const timelineLayoutToggle = document.getElementById("timelineLayoutToggle");
const timelineLayoutByDeviceBtn = document.getElementById(
	"timelineLayoutByDevice",
) as HTMLButtonElement | null;
const timelineLayoutCombinedBtn = document.getElementById(
	"timelineLayoutCombined",
) as HTMLButtonElement | null;

let devicesCache: DeviceSummary[] = [];
let profilesCache: Profile[] = [];
let tamperCache: TamperEvent[] = [];
let tamperError = "";
let serverVersionCache = "";
let clientVersionsCache: Record<string, string> = {};
let currentSelection: DashboardSelection | null = null;
let pendingUrlTarget = "";
let timelineLayout: "device" | "combined" = "device";
let lastSummaryData: TimelineSummary | null = null;
let healthDetailsExpanded = false;
let directoryReqId = 0;
let timelineAbort: AbortController | null = null;
let autoRefreshTimer: number | null = null;
let pendingPeriodNav: PeriodNavTarget | null = null;
let activePeriodStepFn:
	| ((dir: "prev" | "next") => "stepped" | "loading" | "stopped")
	| null = null;
let activePeriodHold: {
	dir: "prev" | "next";
	viaKeyboard: boolean;
	waitingForLoad: boolean;
	delayTimer: number | null;
	intervalTimer: number | null;
} | null = null;

function prefersReducedMotion(): boolean {
	return Boolean(
		window.matchMedia?.("(prefers-reduced-motion: reduce)").matches,
	);
}

function stopPeriodHold(): void {
	if (!activePeriodHold) return;
	if (activePeriodHold.delayTimer !== null) {
		window.clearTimeout(activePeriodHold.delayTimer);
	}
	if (activePeriodHold.intervalTimer !== null) {
		window.clearInterval(activePeriodHold.intervalTimer);
	}
	activePeriodHold = null;
}

function schedulePeriodHoldInterval(): void {
	if (!activePeriodHold) return;
	const timing = getHoldRepeatTiming("period", prefersReducedMotion());
	activePeriodHold.intervalTimer = window.setInterval(() => {
		if (
			!activePeriodHold ||
			activePeriodHold.waitingForLoad ||
			!activePeriodStepFn
		) {
			return;
		}
		const outcome = activePeriodStepFn(activePeriodHold.dir);
		if (outcome === "stopped") {
			stopPeriodHold();
		} else if (outcome === "loading") {
			activePeriodHold.waitingForLoad = true;
		}
	}, timing.repeatIntervalMs);
}

function startPeriodHold(dir: "prev" | "next", viaKeyboard: boolean): void {
	stopPeriodHold();
	if (!activePeriodStepFn) return;
	const firstOutcome = activePeriodStepFn(dir);
	if (firstOutcome === "stopped") {
		return;
	}
	const timing = getHoldRepeatTiming("period", prefersReducedMotion());
	activePeriodHold = {
		dir,
		viaKeyboard,
		waitingForLoad: firstOutcome === "loading",
		delayTimer: null,
		intervalTimer: null,
	};
	activePeriodHold.delayTimer = window.setTimeout(() => {
		if (!activePeriodHold) return;
		activePeriodHold.delayTimer = null;
		if (!activePeriodHold.waitingForLoad && activePeriodStepFn) {
			const nextOutcome = activePeriodStepFn(activePeriodHold.dir);
			if (nextOutcome === "stopped") {
				stopPeriodHold();
				return;
			}
			if (nextOutcome === "loading") {
				activePeriodHold.waitingForLoad = true;
			}
		}
		schedulePeriodHoldInterval();
	}, timing.initialDelayMs);
}

window.addEventListener("pointerup", stopPeriodHold);
window.addEventListener("pointercancel", stopPeriodHold);
window.addEventListener("blur", stopPeriodHold);
window.addEventListener("keyup", (ev: KeyboardEvent) => {
	if (activePeriodHold?.viaKeyboard && (ev.key === "Enter" || ev.key === " ")) {
		stopPeriodHold();
	}
});

function bindDayHoldButton(
	button: HTMLButtonElement,
	stepFn: () => boolean,
): void {
	let delayTimer: number | null = null;
	let intervalTimer: number | null = null;
	let suppressNextClick = false;
	let keyboardHeld = false;

	const stop = (): void => {
		if (delayTimer !== null) {
			window.clearTimeout(delayTimer);
			delayTimer = null;
		}
		if (intervalTimer !== null) {
			window.clearInterval(intervalTimer);
			intervalTimer = null;
		}
		keyboardHeld = false;
	};

	const start = (): void => {
		stop();
		if (button.disabled || !stepFn()) {
			return;
		}
		const timing = getHoldRepeatTiming("day", prefersReducedMotion());
		delayTimer = window.setTimeout(() => {
			delayTimer = null;
			if (button.disabled || !stepFn()) {
				stop();
				return;
			}
			intervalTimer = window.setInterval(() => {
				if (button.disabled || !stepFn()) {
					stop();
				}
			}, timing.repeatIntervalMs);
		}, timing.initialDelayMs);
	};

	button.addEventListener("pointerdown", (ev: PointerEvent) => {
		if (ev.pointerType === "mouse" && ev.button !== 0) return;
		if (button.disabled) return;
		suppressNextClick = true;
		start();
	});
	button.addEventListener("pointerleave", stop);
	button.addEventListener("click", () => {
		if (suppressNextClick) {
			suppressNextClick = false;
			return;
		}
		if (!button.disabled) {
			stepFn();
		}
	});
	button.addEventListener("keydown", (ev: KeyboardEvent) => {
		if (ev.key !== "Enter" && ev.key !== " ") return;
		ev.preventDefault();
		if (ev.repeat || keyboardHeld) return;
		keyboardHeld = true;
		start();
	});
	button.addEventListener("keyup", (ev: KeyboardEvent) => {
		if (ev.key === "Enter" || ev.key === " ") {
			stop();
		}
	});
	button.addEventListener("blur", stop);
	window.addEventListener("pointerup", stop);
	window.addEventListener("pointercancel", stop);
	window.addEventListener("blur", stop);
}

const DEFAULT_BUCKET_DETAIL =
	"Select a time block to inspect apps for that window.";
const MIN_AUTO_REFRESH_MIN = 5;
const MAX_AUTO_REFRESH_MIN = 480;
const DEFAULT_AUTO_REFRESH_MIN = 15;
const PREF_AUTO_REFRESH_MIN = "phonemon_auto_refresh_min";
const PREF_BUCKET_MINUTES = "phonemon_bucket_minutes";
const PREF_RANGE_DAYS = "phonemon_range_days";
const PREF_SELECTED_TARGET = "phonemon_selected_target";
const PREF_PAIR_INGEST_URL = "phonemon_pair_ingest_url";
const PREF_PAIR_INTERVAL_MIN = "phonemon_pair_interval_min";
const PREF_PAIR_WIFI_ONLY = "phonemon_pair_wifi_only";

function readPref(key: string): string {
	try {
		return (localStorage.getItem(key) ?? "").trim();
	} catch {
		// Ignore storage errors in restricted browsers.
		return "";
	}
}

function writePref(key: string, value: string): void {
	try {
		localStorage.setItem(key, value);
	} catch {
		// Ignore storage errors in restricted browsers.
	}
}

function removePref(key: string): void {
	try {
		localStorage.removeItem(key);
	} catch {
		// Ignore storage errors in restricted browsers.
	}
}

function defaultIngestUrl(): string {
	return window.location.host
		? `https://${window.location.host}/ingest/v1`
		: "";
}

function persistPairIngestUrl(rawUrl: string): void {
	const toStore = shouldPersistPairIngestUrl(rawUrl, defaultIngestUrl());
	if (toStore === null) {
		removePref(PREF_PAIR_INGEST_URL);
		return;
	}
	writePref(PREF_PAIR_INGEST_URL, toStore);
}

function pad(n: number): string {
	return String(n).padStart(2, "0");
}

function todayLocalISO(): string {
	const d = new Date();
	return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

function fmtClock(ms: number): string {
	const d = new Date(ms);
	return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function fmtShortDate(ms: number): string {
	const d = new Date(ms);
	return d.toLocaleDateString(undefined, { month: "short", day: "numeric" });
}

function fmtDateTime(ms: number, includeDate: boolean): string {
	return includeDate ? `${fmtShortDate(ms)} ${fmtClock(ms)}` : fmtClock(ms);
}

function syncDayNavButtons(): void {
	const today = todayLocalISO();
	dateInput.max = today;
	const atOrPastToday = !dateInput.value || dateInput.value >= today;
	nextDayBtn.disabled = atOrPastToday;
	nextDayBtn.title = atOrPastToday ? "Already on today" : "Next day";
	todayBtn.disabled = dateInput.value === today;
	todayBtn.title =
		dateInput.value === today ? "Already on today" : "Jump to today";
}

function showError(msg: string): void {
	errorBanner.textContent = msg;
	errorBanner.hidden = false;
}

// Keep an active tamper error visible until loadDirectory clears it.
function syncErrorBanner(): void {
	if (tamperError) {
		showError(tamperError);
		return;
	}
	errorBanner.textContent = "";
	errorBanner.hidden = true;
}

function parseSelection(val: string): DashboardSelection | null {
	return parseDashboardSelection(val);
}

function setMultiDeviceMenuOpen(open: boolean): void {
	multiDeviceMenu.hidden = !open;
	multiDeviceBtn.setAttribute("aria-expanded", open ? "true" : "false");
}

function syncMultiDeviceButton(): void {
	const hasEnoughDevices = devicesCache.length >= 2;
	multiDeviceBtn.disabled = !hasEnoughDevices;
	if (!hasEnoughDevices) {
		setMultiDeviceMenuOpen(false);
		multiDeviceBtn.classList.remove("active");
		multiDeviceBtn.textContent = "Multi-device";
		multiDeviceBtn.title = "Add at least 2 devices to use multi-device view";
		return;
	}
	if (currentSelection?.kind === "devices") {
		multiDeviceBtn.classList.add("active");
		multiDeviceBtn.textContent = `Multi-device (${currentSelection.ids.length})`;
		multiDeviceBtn.title = "Edit selected devices";
	} else {
		multiDeviceBtn.classList.remove("active");
		multiDeviceBtn.textContent = "Multi-device";
		multiDeviceBtn.title = "Select multiple devices to view combined activity";
	}
}

function syncDeviceSelectCustomOption(): void {
	const existing = deviceSelect.querySelector<HTMLOptionElement>(
		'option[data-custom-multi="1"]',
	);
	if (currentSelection?.kind === "devices") {
		const val = serializeDashboardSelection(currentSelection);
		const label = `Selected devices (${currentSelection.ids.length})`;
		if (existing) {
			existing.value = val;
			existing.textContent = label;
		} else {
			const opt = document.createElement("option");
			opt.dataset.customMulti = "1";
			opt.value = val;
			opt.textContent = label;
			deviceSelect.insertBefore(opt, deviceSelect.firstChild);
		}
		deviceSelect.value = val;
		return;
	}
	if (existing) {
		existing.remove();
	}
	if (currentSelection) {
		const serialized = serializeDashboardSelection(currentSelection);
		if (
			Array.from(deviceSelect.options).some((opt) => opt.value === serialized)
		) {
			deviceSelect.value = serialized;
		}
	}
}

function renderMultiDevicePicker(): void {
	multiDeviceList.innerHTML = "";
	const checkedIds = new Set<string>();
	if (currentSelection?.kind === "devices") {
		for (const id of currentSelection.ids) {
			checkedIds.add(id);
		}
	} else if (currentSelection?.kind === "device") {
		checkedIds.add(currentSelection.id);
	}

	if (devicesCache.length === 0) {
		multiDeviceList.innerHTML =
			'<div class="empty">No devices registered yet.</div>';
		multiDeviceClearBtn.disabled = true;
		syncMultiDeviceButton();
		return;
	}

	multiDeviceClearBtn.disabled = checkedIds.size === 0;
	for (const d of devicesCache) {
		const row = document.createElement("label");
		row.className = "multi-device-item";

		const cb = document.createElement("input");
		cb.type = "checkbox";
		cb.value = d.device_id;
		cb.checked = checkedIds.has(d.device_id);
		cb.addEventListener("change", () => {
			handleMultiDeviceCheckboxChange();
		});

		const text = document.createElement("span");
		text.className = "multi-device-item-label";
		const label = d.device_label || d.device_id;
		text.innerHTML =
			label !== d.device_id
				? `${escapeHtml(label)} <span class="multi-device-item-id">(${escapeHtml(d.device_id)})</span>`
				: `<span class="multi-device-item-id">${escapeHtml(d.device_id)}</span>`;
		text.title = `${label} (${d.device_id})`;

		row.append(cb, text);
		multiDeviceList.appendChild(row);
	}
	syncMultiDeviceButton();
}

function handleMultiDeviceCheckboxChange(): void {
	const checked = Array.from(
		multiDeviceList.querySelectorAll<HTMLInputElement>(
			'input[type="checkbox"]:checked',
		),
	).map((cb) => cb.value);

	multiDeviceClearBtn.disabled = checked.length === 0;
	pendingPeriodNav = null;

	if (checked.length >= 2) {
		currentSelection = { kind: "devices", ids: checked };
	} else if (checked.length === 1 && checked[0] !== undefined) {
		currentSelection = { kind: "device", id: checked[0] };
	} else {
		currentSelection = null;
	}

	if (currentSelection) {
		writePref(
			PREF_SELECTED_TARGET,
			serializeDashboardSelection(currentSelection),
		);
	}
	syncDeviceSelectCustomOption();
	syncMultiDeviceButton();
	syncUrlState();
	if (!currentSelection) {
		renderHealthForSelection(null);
		clearSummary();
		return;
	}
	void loadTimeline();
}

async function parseErrorBody(res: Response): Promise<ApiErrorBody> {
	try {
		return (await res.json()) as ApiErrorBody;
	} catch {
		// Non-JSON error bodies fall back to HTTP status text.
		return {};
	}
}

async function loadDirectory(): Promise<void> {
	const reqId = ++directoryReqId;
	try {
		const [devRes, profRes, tamperRes] = await Promise.all([
			fetch("/api/v1/devices"),
			fetch("/api/v1/profiles"),
			fetch("/api/v1/tamper?limit=500"),
		]);
		if (reqId !== directoryReqId) return;
		if (!devRes.ok) {
			showError(
				`The dashboard failed to load devices (HTTP ${devRes.status}).`,
			);
			return;
		}
		if (!profRes.ok) {
			showError(
				`The dashboard failed to load profiles (HTTP ${profRes.status}).`,
			);
			return;
		}
		const devData = (await devRes.json()) as DevicesResponse;
		if (reqId !== directoryReqId) return;
		const profData = (await profRes.json()) as ProfilesResponse;
		if (reqId !== directoryReqId) return;
		let tamperData: TamperResponse = { events: [] };
		if (tamperRes.ok) {
			tamperData = (await tamperRes.json()) as TamperResponse;
			if (reqId !== directoryReqId) return;
			tamperError = "";
		} else {
			tamperError = `The dashboard failed to load tamper alerts (HTTP ${tamperRes.status}).`;
		}
		syncErrorBanner();
		devicesCache = devData.devices ?? [];
		profilesCache = profData.profiles ?? [];
		tamperCache = tamperData.events ?? [];

		const prev =
			pendingUrlTarget ||
			serializeDashboardSelection(currentSelection) ||
			deviceSelect.value ||
			readPref(PREF_SELECTED_TARGET);
		pendingUrlTarget = "";
		deviceSelect.innerHTML = "";

		const validValues = new Set<string>();
		const validDeviceIds = new Set<string>();
		if (profilesCache.length > 0) {
			const group = document.createElement("optgroup");
			group.label = "Profiles (Combined)";
			for (const p of profilesCache) {
				const opt = document.createElement("option");
				const val = `profile:${p.profile_id}`;
				const count = (p.devices ?? []).length;
				opt.value = val;
				opt.textContent = `All devices: ${p.display_name} (${count})`;
				group.appendChild(opt);
				validValues.add(val);
			}
			deviceSelect.appendChild(group);
		}

		if (devicesCache.length > 0) {
			const group = document.createElement("optgroup");
			group.label = "Devices";
			for (const d of devicesCache) {
				const opt = document.createElement("option");
				const val = `device:${d.device_id}`;
				opt.value = val;
				opt.textContent = `${d.device_label || d.device_id} (${d.device_id})`;
				group.appendChild(opt);
				validValues.add(val);
				validDeviceIds.add(d.device_id);
			}
			deviceSelect.appendChild(group);
		}

		if (validValues.size === 0) {
			const opt = document.createElement("option");
			opt.value = "";
			opt.textContent = "No profiles or devices available";
			deviceSelect.appendChild(opt);
			currentSelection = null;
			renderMultiDevicePicker();
			renderHealthForSelection(null);
		} else {
			const parsedPrev = parseSelection(prev);
			if (parsedPrev?.kind === "devices") {
				const surviving = parsedPrev.ids.filter((id) => validDeviceIds.has(id));
				if (surviving.length >= 2) {
					currentSelection = { kind: "devices", ids: surviving };
				} else if (surviving.length === 1 && surviving[0] !== undefined) {
					currentSelection = { kind: "device", id: surviving[0] };
				} else {
					currentSelection = parseSelection(deviceSelect.value);
				}
			} else if (prev && validValues.has(prev)) {
				currentSelection = parsedPrev;
			} else {
				currentSelection = parseSelection(deviceSelect.value);
			}
			syncDeviceSelectCustomOption();
			renderMultiDevicePicker();
			renderHealthForSelection(currentSelection);
			syncUrlState();
		}

		renderProfileManager();
		renderPairingAndTamper();
	} catch {
		if (reqId !== directoryReqId) return;
		showError(
			"The dashboard failed to load devices and profiles. Check the server connection.",
		);
	}
}

function formatVersionDisplay(ver: string): string {
	return /^[vV]\d/.test(ver) ? ver : `v${ver}`;
}

function renderDeviceVersionBadgeHtml(
	deviceVersion: string,
	serverVersion: string,
	compact: boolean,
): string {
	const ver = deviceVersion.trim();
	if (!ver) return "";
	const displayVer = formatVersionDisplay(ver);
	const displaySrv = serverVersion ? formatVersionDisplay(serverVersion) : "";
	const status = classifyDeviceVersion(ver, serverVersion);
	if (status === "behind") {
		const title = ` title="Device version ${escapeHtml(displayVer)} is behind latest version ${escapeHtml(displaySrv)}"`;
		if (compact) {
			return `<span class="pill stale mono"${title}>${escapeHtml(displayVer)} · behind</span>`;
		}
		return `<span class="pill stale"${title}>Version: ${escapeHtml(displayVer)} (behind)</span>`;
	}
	if (status === "current") {
		const title = ` title="Up to date with latest version ${escapeHtml(displaySrv)}"`;
		if (compact) {
			return `<span class="pill ok mono"${title}>${escapeHtml(displayVer)}</span>`;
		}
		return `<span class="pill ok"${title}>Version: ${escapeHtml(displayVer)}</span>`;
	}
	if (compact) {
		return `<span class="pill future mono">${escapeHtml(displayVer)}</span>`;
	}
	return `<span class="pill future">Version: ${escapeHtml(displayVer)}</span>`;
}

function renderSingleDeviceBadgesHtml(dev: DeviceSummary): string {
	const hb = dev.latest_heartbeat;
	const isDesktop =
		hb?.device_class === "desktop" ||
		hb?.platform === "linux" ||
		hb?.platform === "windows";
	const isCleanInactive = isDesktopInactiveHeartbeat(hb);
	const isIrregular = Boolean(dev.irregular_checkins);
	const freshness =
		isCleanInactive || isIrregular
			? "ok"
			: classifyReportFreshness(
					dev.last_seen_ms,
					hb?.report_interval_minutes || dev.report_interval_minutes || 15,
				);
	const seenText = formatLastSeenText(dev.last_seen_ms);
	const permPill = (ok: boolean, label: string): string => {
		const cls = !ok ? "warn" : freshness === "warn" ? "stale" : "ok";
		const title =
			ok && freshness === "warn" ? ' title="Status may be out of date"' : "";
		return `<span class="pill ${cls}"${title}>${label}: ${ok ? "OK" : "OFF"}</span>`;
	};
	let html = isCleanInactive
		? `<span class="pill future">Inactive (${escapeHtml(hb?.source ?? "off")} · ${escapeHtml(seenText)})</span>`
		: isIrregular
			? `<span class="pill future">Irregular check-ins · Last report: ${escapeHtml(seenText)}</span>`
			: `<span class="pill ${freshness}">Last report: ${escapeHtml(seenText)}</span>`;
	if (dev.paired) {
		const keyLabel = dev.hardware_backed ? "HW Key" : "Key";
		html += `<span class="pill ok">Paired (${keyLabel}: ${escapeHtml(dev.key_fingerprint ?? "")})</span>`;
	} else {
		html += '<span class="pill warn">Unpaired</span>';
	}
	const devVersion = resolveDeviceVersion(dev);
	if (devVersion) {
		const expectedVer = resolveExpectedDeviceVersion(
			dev,
			serverVersionCache,
			clientVersionsCache,
		);
		html += renderDeviceVersionBadgeHtml(devVersion, expectedVer, false);
	}
	if (hb) {
		if (isDesktop) {
			html += permPill(hb.usage_access_granted, "Session");
			html += permPill(hb.notification_access_granted, "Media");
			html += permPill(hb.accessibility_enabled, "Window Tracker");
			html += permPill(hb.battery_opt_ignored, "Watchdog");
		} else {
			html += permPill(hb.usage_access_granted, "Usage");
			html += permPill(hb.notification_access_granted, "Notifications");
			html += permPill(hb.accessibility_enabled, "Accessibility/PiP");
			html += permPill(hb.battery_opt_ignored, "No Battery Opt");
		}
	}
	return html;
}

function renderCombinedHealthBar(
	container: HTMLElement,
	headerHtml: string,
	devs: readonly DeviceSummary[],
): void {
	const sortedDevs = devs.slice().sort((a, b) => {
		const na = (a.device_label || a.device_id).toLowerCase();
		const nb = (b.device_label || b.device_id).toLowerCase();
		if (na !== nb) return na < nb ? -1 : 1;
		return a.device_id < b.device_id ? -1 : a.device_id > b.device_id ? 1 : 0;
	});
	const rollup = buildCombinedHealthRollup(
		sortedDevs,
		Date.now(),
		serverVersionCache,
		clientVersionsCache,
	);

	let summaryHtml = headerHtml;
	if (rollup.issues.length === 0) {
		const okLabel =
			rollup.totalDevices === 1
				? "Healthy"
				: `All ${rollup.totalDevices} devices healthy`;
		summaryHtml += ` <span class="pill ok">${okLabel}</span>`;
	} else {
		for (const issue of rollup.issues) {
			summaryHtml += ` <span class="pill ${issue.severity}">${escapeHtml(issue.device_name)}: ${escapeHtml(issue.label)}</span>`;
		}
	}

	container.innerHTML = "";
	const summaryRow = document.createElement("div");
	summaryRow.className = "health-bar-summary";
	summaryRow.innerHTML = summaryHtml;

	const toggleBtn = document.createElement("button");
	toggleBtn.type = "button";
	toggleBtn.className = "health-details-toggle";
	toggleBtn.setAttribute(
		"aria-expanded",
		healthDetailsExpanded ? "true" : "false",
	);
	toggleBtn.textContent = healthDetailsExpanded
		? `Hide devices (${sortedDevs.length}) ▴`
		: `Show devices (${sortedDevs.length}) ▾`;
	summaryRow.appendChild(toggleBtn);

	const detailsWrap = document.createElement("div");
	detailsWrap.className = "health-bar-details";
	detailsWrap.hidden = !healthDetailsExpanded;

	for (const d of sortedDevs) {
		const row = document.createElement("div");
		row.className = "health-device-row";

		const devBtn = document.createElement("button");
		devBtn.type = "button";
		devBtn.className = "health-device-link";
		devBtn.textContent = d.device_label || d.device_id;
		devBtn.title = `Inspect ${d.device_label || d.device_id} (${d.device_id})`;
		devBtn.addEventListener("click", () => {
			jumpToSingleDevice(d.device_id);
		});

		const badgesSpan = document.createElement("span");
		badgesSpan.innerHTML = renderSingleDeviceBadgesHtml(d);
		row.append(devBtn);
		while (badgesSpan.firstChild) {
			row.appendChild(badgesSpan.firstChild);
		}
		detailsWrap.appendChild(row);
	}

	toggleBtn.addEventListener("click", () => {
		healthDetailsExpanded = !healthDetailsExpanded;
		detailsWrap.hidden = !healthDetailsExpanded;
		toggleBtn.setAttribute(
			"aria-expanded",
			healthDetailsExpanded ? "true" : "false",
		);
		toggleBtn.textContent = healthDetailsExpanded
			? `Hide devices (${sortedDevs.length}) ▴`
			: `Show devices (${sortedDevs.length}) ▾`;
	});

	container.append(summaryRow, detailsWrap);
}

function renderHealthForSelection(sel: DashboardSelection | null): void {
	const el = requireElement<HTMLElement>("healthBar");
	if (!sel) {
		el.textContent =
			devicesCache.length === 0
				? "No devices send reports yet."
				: "Select a profile or one or more devices to inspect status.";
		return;
	}
	if (sel.kind === "profile") {
		const prof = profilesCache.find((p) => p.profile_id === sel.id);
		if (!prof) {
			el.textContent = "Selected profile does not exist.";
			return;
		}
		const devs = prof.devices ?? [];
		if (devs.length === 0) {
			el.innerHTML = `<strong>Profile:</strong> ${escapeHtml(prof.display_name)} <span class="pill warn">0 devices assigned</span>`;
			return;
		}
		renderCombinedHealthBar(
			el,
			`<strong>Profile:</strong> ${escapeHtml(prof.display_name)} (${devs.length} devices)`,
			devs,
		);
		return;
	}
	if (sel.kind === "devices") {
		const byId = new Map<string, DeviceSummary>();
		for (const d of devicesCache) {
			byId.set(d.device_id, d);
		}
		const devs = sel.ids
			.map((id) => byId.get(id))
			.filter((d): d is DeviceSummary => Boolean(d));
		if (devs.length === 0) {
			el.textContent = "Selected devices do not exist.";
			return;
		}
		const names = devs.map((d) => d.device_label || d.device_id);
		const summaryNames =
			names.length <= 3
				? names.join(", ")
				: `${names.slice(0, 2).join(", ")} +${names.length - 2} more`;
		const header = `<strong title="${escapeHtml(names.join(", "))}">Devices:</strong> <span title="${escapeHtml(names.join(", "))}">${escapeHtml(summaryNames)}</span> (${devs.length} devices)`;
		renderCombinedHealthBar(el, header, devs);
		return;
	}

	const dev = devicesCache.find((d) => d.device_id === sel.id);
	if (!dev) {
		el.textContent = "No devices send reports yet.";
		return;
	}
	el.innerHTML = renderSingleDeviceBadgesHtml(dev);
}

function renderProfileManager(): void {
	const profWrap = requireElement<HTMLElement>("profileListWrap");
	if (profilesCache.length === 0) {
		profWrap.innerHTML =
			'<div class="empty">Create a profile to group multiple devices.</div>';
	} else {
		const table = document.createElement("table");
		table.innerHTML =
			"<thead><tr><th>Name</th><th>ID</th><th>Devices</th><th>Action</th></tr></thead>";
		const tbody = document.createElement("tbody");
		for (const p of profilesCache) {
			const tr = document.createElement("tr");
			const tdName = document.createElement("td");
			tdName.textContent = p.display_name;
			const tdId = document.createElement("td");
			tdId.className = "mono";
			tdId.textContent = p.profile_id;
			const tdCount = document.createElement("td");
			tdCount.textContent = String((p.devices ?? []).length);
			const tdAct = document.createElement("td");
			const btn = document.createElement("button");
			btn.type = "button";
			btn.className = "btn-danger";
			btn.textContent = "Delete";
			btn.addEventListener("click", () => {
				void deleteProfile(p.profile_id);
			});
			tdAct.appendChild(btn);
			tr.append(tdName, tdId, tdCount, tdAct);
			tbody.appendChild(tr);
		}
		table.appendChild(tbody);
		profWrap.innerHTML = "";
		profWrap.appendChild(table);
	}

	const devWrap = requireElement<HTMLElement>("deviceAssignWrap");
	if (devicesCache.length === 0) {
		devWrap.innerHTML =
			'<div class="empty">No devices available for assignment.</div>';
		return;
	}
	const table = document.createElement("table");
	table.innerHTML =
		"<thead><tr><th>Device</th><th>Version</th><th>Model / OS</th><th>Cert CN</th><th>Profile</th><th>Report Interval</th><th>Check-ins</th></tr></thead>";
	const tbody = document.createElement("tbody");
	for (const d of devicesCache) {
		const tr = document.createElement("tr");
		const tdDev = document.createElement("td");
		const platformRaw = (
			d.platform ||
			d.latest_heartbeat?.platform ||
			""
		).toLowerCase();
		const platformBadge =
			platformRaw === "android"
				? "Android"
				: platformRaw === "linux"
					? "Linux"
					: platformRaw === "windows"
						? "Windows"
						: "";
		const badgeHtml = platformBadge
			? ` <span class="pill future">${escapeHtml(platformBadge)}</span>`
			: "";
		tdDev.innerHTML = `${escapeHtml(d.device_label || d.device_id)} <span class="mono">(${escapeHtml(d.device_id)})</span>${badgeHtml}`;

		const tdVer = document.createElement("td");
		const ver = resolveDeviceVersion(d);
		if (ver) {
			const expectedVer = resolveExpectedDeviceVersion(
				d,
				serverVersionCache,
				clientVersionsCache,
			);
			tdVer.innerHTML = renderDeviceVersionBadgeHtml(ver, expectedVer, true);
		} else {
			tdVer.innerHTML = '<span class="section-hint">—</span>';
		}

		const tdModel = document.createElement("td");
		const modelInfo = formatDeviceModelInfo(d.latest_heartbeat);
		if (modelInfo) {
			tdModel.className = "mono";
			tdModel.textContent = modelInfo;
		} else {
			tdModel.innerHTML = '<span class="section-hint">—</span>';
		}

		const tdCert = document.createElement("td");
		const certCn = (d.client_cert_cn ?? "").trim();
		if (certCn) {
			tdCert.className = "mono";
			tdCert.textContent = certCn;
		} else {
			tdCert.innerHTML = '<span class="section-hint">—</span>';
		}

		const tdSel = document.createElement("td");
		const sel = document.createElement("select");
		sel.setAttribute("aria-label", `Profile for ${d.device_id}`);
		const emptyOpt = document.createElement("option");
		emptyOpt.value = "";
		emptyOpt.textContent = "Unassigned";
		sel.appendChild(emptyOpt);
		for (const p of profilesCache) {
			const opt = document.createElement("option");
			opt.value = p.profile_id;
			opt.textContent = p.display_name;
			sel.appendChild(opt);
		}
		sel.value = d.profile_id ?? "";
		sel.addEventListener("change", () => {
			void assignDeviceProfile(d.device_id, sel.value);
		});
		tdSel.appendChild(sel);

		const tdInterval = document.createElement("td");
		const minInterval = minReportIntervalForDevice(d);
		const configuredInterval =
			d.report_interval_minutes && d.report_interval_minutes > 0
				? d.report_interval_minutes
				: d.latest_heartbeat?.report_interval_minutes &&
						d.latest_heartbeat.report_interval_minutes > 0
					? d.latest_heartbeat.report_interval_minutes
					: 15;
		const ivControl = document.createElement("div");
		ivControl.className = "interval-control";
		const ivInput = document.createElement("input");
		ivInput.type = "number";
		ivInput.className = "interval-input";
		ivInput.min = String(minInterval);
		ivInput.max = "1440";
		ivInput.step = "1";
		ivInput.value = String(configuredInterval);
		ivInput.setAttribute(
			"aria-label",
			`Report interval in minutes for ${d.device_id}`,
		);
		const ivUnit = document.createElement("span");
		ivUnit.className = "interval-unit";
		ivUnit.textContent = "min";
		const ivSaveBtn = document.createElement("button");
		ivSaveBtn.type = "button";
		ivSaveBtn.className = "btn-interval-save";
		ivSaveBtn.textContent = "Save";
		const submitInterval = (): void => {
			const parsed = parseInt(ivInput.value.trim(), 10);
			void setDeviceReportInterval(d.device_id, parsed, minInterval);
		};
		ivSaveBtn.addEventListener("click", submitInterval);
		ivInput.addEventListener("keydown", (ev: KeyboardEvent) => {
			if (ev.key === "Enter") {
				ev.preventDefault();
				submitInterval();
			}
		});
		ivControl.append(ivInput, ivUnit, ivSaveBtn);
		tdInterval.appendChild(ivControl);

		const reportedInterval = d.latest_heartbeat?.report_interval_minutes;
		const ivMeta = document.createElement("div");
		ivMeta.className = "interval-meta";
		if (
			d.report_interval_minutes &&
			d.report_interval_minutes > 0 &&
			reportedInterval &&
			reportedInterval !== d.report_interval_minutes
		) {
			ivMeta.textContent = `Device at ${reportedInterval}m (updates on next sync)`;
		} else {
			ivMeta.textContent = `Min ${minInterval}m`;
		}
		tdInterval.appendChild(ivMeta);

		const tdMode = document.createElement("td");
		const modeSel = document.createElement("select");
		modeSel.setAttribute(
			"aria-label",
			`Check-in expectation for ${d.device_id}`,
		);
		const regOpt = document.createElement("option");
		regOpt.value = "regular";
		regOpt.textContent = "Regular (default)";
		const irrOpt = document.createElement("option");
		irrOpt.value = "irregular";
		irrOpt.textContent = "Irregular (occasional)";
		modeSel.append(regOpt, irrOpt);
		modeSel.value = d.irregular_checkins ? "irregular" : "regular";
		modeSel.addEventListener("change", () => {
			void setDeviceIrregularCheckins(
				d.device_id,
				modeSel.value === "irregular",
			);
		});
		tdMode.appendChild(modeSel);

		tr.append(tdDev, tdVer, tdModel, tdCert, tdSel, tdInterval, tdMode);
		tbody.appendChild(tr);
	}
	table.appendChild(tbody);
	devWrap.innerHTML = "";
	devWrap.appendChild(table);
}

function renderPairingAndTamper(): void {
	const keysWrap = requireElement<HTMLElement>("pairedKeysWrap");
	if (devicesCache.length === 0) {
		keysWrap.innerHTML = '<div class="empty">No devices registered yet.</div>';
	} else {
		const table = document.createElement("table");
		table.innerHTML =
			"<thead><tr><th>Device</th><th>Key</th><th>Seq</th><th>Action</th></tr></thead>";
		const tbody = document.createElement("tbody");
		for (const d of devicesCache) {
			const tr = document.createElement("tr");
			const tdDev = document.createElement("td");
			tdDev.textContent = d.device_label || d.device_id;
			const tdKey = document.createElement("td");
			tdKey.className = "mono";
			tdKey.textContent = d.paired
				? `${d.hardware_backed ? "HW" : "SW"} ${d.key_fingerprint ?? ""}`
				: "Unpaired";
			const tdSeq = document.createElement("td");
			tdSeq.textContent = d.paired ? String(d.last_seq ?? 0) : "-";
			const tdAct = document.createElement("td");
			const renameBtn = document.createElement("button");
			renameBtn.type = "button";
			renameBtn.className = "btn-inline-gap";
			renameBtn.textContent = "Rename";
			renameBtn.addEventListener("click", () => {
				void promptRenameDevice(d.device_id, d.device_label || d.device_id);
			});
			tdAct.appendChild(renameBtn);

			if (d.paired) {
				const unlockBtn = document.createElement("button");
				unlockBtn.type = "button";
				unlockBtn.className = "btn-inline-gap";
				unlockBtn.textContent = "Unlock QR";
				unlockBtn.addEventListener("click", () => {
					void generateUnlockQr(d.device_id);
				});
				tdAct.appendChild(unlockBtn);

				const unpairBtn = document.createElement("button");
				unpairBtn.type = "button";
				unpairBtn.className = "btn-inline-gap btn-danger";
				unpairBtn.textContent = "Unpair";
				unpairBtn.addEventListener("click", () => {
					void revokeDevicePairing(d.device_id);
				});
				tdAct.appendChild(unpairBtn);
			}

			const deleteBtn = document.createElement("button");
			deleteBtn.type = "button";
			deleteBtn.className = "btn-danger";
			deleteBtn.textContent = "Delete";
			deleteBtn.addEventListener("click", () => {
				void confirmDeleteDevice(d.device_id, d.device_label || d.device_id);
			});
			tdAct.appendChild(deleteBtn);
			tr.append(tdDev, tdKey, tdSeq, tdAct);
			tbody.appendChild(tr);
		}
		table.appendChild(tbody);
		keysWrap.innerHTML = "";
		keysWrap.appendChild(table);
	}

	const tamperBadge = document.getElementById("tamperCountBadge");
	if (tamperBadge) {
		if (tamperCache.length > 0) {
			tamperBadge.textContent = `${tamperCache.length} ${tamperCache.length === 1 ? "alert" : "alerts"}`;
			tamperBadge.hidden = false;
		} else {
			tamperBadge.textContent = "";
			tamperBadge.hidden = true;
		}
	}

	const tamperWrap = requireElement<HTMLElement>("tamperEventsWrap");
	if (tamperError) {
		tamperWrap.innerHTML = `<div class="empty">${escapeHtml(tamperError)}</div>`;
		return;
	}
	if (tamperCache.length === 0) {
		tamperWrap.innerHTML =
			'<div class="empty">The server has recorded no security alerts.</div>';
		return;
	}
	const deviceLabelById = new Map<string, string>();
	for (const d of devicesCache) {
		deviceLabelById.set(d.device_id, d.device_label || d.device_id);
	}
	renderTable(
		"tamperEventsWrap",
		tamperCache,
		["Time", "Device", "Event", "Details"],
		(ev) => {
			const label = deviceLabelById.get(ev.device_id);
			const deviceCell =
				label && label !== ev.device_id
					? `<div class="app-title">${escapeHtml(label)}</div><div class="app-pkg">${escapeHtml(ev.device_id)}</div>`
					: `<span class="mono">${escapeHtml(ev.device_id || "unknown")}</span>`;
			return [
				fmtIsoDateTime(ev.timestamp_ms),
				deviceCell,
				`<span class="pill warn">${escapeHtml(ev.event_type)}</span>`,
				escapeHtml(ev.details || "No details recorded."),
			];
		},
	);
	if (tamperCache.length >= 500) {
		const notice = document.createElement("div");
		notice.className = "metric-sub";
		notice.textContent = "Showing the 500 most recent security alerts.";
		tamperWrap.appendChild(notice);
	}
}

async function generatePairingToken(): Promise<void> {
	const deviceId = pairDeviceIdInput.value.trim();
	const ingestUrl = pairIngestUrlInput
		? pairIngestUrlInput.value.trim().replace(/\/+$/, "")
		: "";
	const deviceLabel = pairDeviceLabelInput
		? pairDeviceLabelInput.value.trim()
		: "";
	const rawInterval = pairIntervalInput
		? parseInt(pairIntervalInput.value, 10)
		: 15;
	const interval =
		Number.isFinite(rawInterval) && rawInterval >= 1 && rawInterval <= 1440
			? rawInterval
			: 15;
	const wifiOnly = pairWifiOnlyInput
		? Boolean(pairWifiOnlyInput.checked)
		: true;
	persistPairIngestUrl(ingestUrl);
	try {
		const res = await fetch("/api/v1/pairing/start", {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({ device_id: deviceId }),
		});
		if (!res.ok) {
			const errBody = await parseErrorBody(res);
			showError(
				errBody.error ||
					`The dashboard failed to generate a pairing token (HTTP ${res.status}).`,
			);
			return;
		}
		const data = (await res.json()) as PairingStartResponse;
		syncErrorBanner();
		const exp = new Date(data.expires_at_ms).toLocaleTimeString();
		let qrUri = `phonemon://pair?token=${encodeURIComponent(data.pairing_token)}`;
		if (ingestUrl) {
			qrUri += `&url=${encodeURIComponent(ingestUrl)}`;
		}
		if (data.device_id) {
			qrUri += `&device_id=${encodeURIComponent(data.device_id)}`;
		}
		if (deviceLabel) {
			qrUri += `&label=${encodeURIComponent(deviceLabel)}`;
		}
		qrUri += `&interval=${interval}&wifi=${wifiOnly ? "1" : "0"}`;
		let qrSvg = "";
		let qrWarning = "";
		if (window.PhoneMonQR) {
			try {
				qrSvg = window.PhoneMonQR.renderSvg(qrUri, 212);
			} catch {
				qrWarning =
					"The pairing payload exceeds QR capacity. Use the manual token below.";
			}
		}
		const encodedSummary = [
			ingestUrl ? `URL: ${escapeHtml(ingestUrl)}` : null,
			data.device_id ? `ID: ${escapeHtml(data.device_id)}` : null,
			deviceLabel ? `Name: ${escapeHtml(deviceLabel)}` : null,
			`Interval: ${interval}m`,
			wifiOnly ? "Wi-Fi only" : "Any network",
		]
			.filter((part): part is string => part !== null)
			.join(" • ");
		const qrBlock = qrSvg ? `<div class="qr-frame">${qrSvg}</div>` : "";
		const qrWarningHtml = qrWarning
			? `<p class="token-warning">${escapeHtml(qrWarning)}</p>`
			: "";
		pairingTokenBox.innerHTML =
			qrBlock +
			`<div class="token-meta">` +
			`<p><strong>Scan in PhoneMon</strong> (expires ${escapeHtml(exp)}).</p>` +
			qrWarningHtml +
			`<p class="mono token-summary">${encodedSummary}</p>` +
			`<p>Manual token fallback:</p>` +
			`<div class="token-code-row">` +
			`<code class="token-code">${formatPairingTokenHtml(data.pairing_token)}</code>` +
			`<button type="button" class="btn-copy-token" id="copyPairingTokenBtn">Copy token</button>` +
			`</div>` +
			`</div>`;
		const copyBtn = document.getElementById(
			"copyPairingTokenBtn",
		) as HTMLButtonElement | null;
		if (copyBtn) {
			copyBtn.addEventListener("click", () => {
				void copyTextToClipboard(data.pairing_token, copyBtn);
			});
		}
		pairingTokenBox.hidden = false;
	} catch {
		showError("The dashboard failed to generate a pairing token.");
	}
}

async function copyTextToClipboard(
	text: string,
	btn: HTMLButtonElement,
): Promise<void> {
	const origLabel = btn.dataset.origLabel || btn.textContent || "Copy token";
	btn.dataset.origLabel = origLabel;
	let copied = false;
	if (
		navigator.clipboard &&
		typeof navigator.clipboard.writeText === "function"
	) {
		try {
			await navigator.clipboard.writeText(text);
			copied = true;
		} catch {
			copied = false;
		}
	}
	if (!copied) {
		const ta = document.createElement("textarea");
		ta.value = text;
		ta.setAttribute("readonly", "");
		ta.style.position = "fixed";
		ta.style.opacity = "0";
		document.body.appendChild(ta);
		ta.select();
		try {
			copied = document.execCommand("copy");
		} catch {
			copied = false;
		}
		document.body.removeChild(ta);
	}
	btn.textContent = copied ? "Copied!" : "Copy failed";
	window.setTimeout(() => {
		btn.textContent = origLabel;
	}, 2000);
}

async function generateUnlockQr(explicitDeviceId?: string): Promise<void> {
	const deviceId =
		typeof explicitDeviceId === "string"
			? explicitDeviceId.trim()
			: pairDeviceIdInput.value.trim();
	try {
		const res = await fetch("/api/v1/unlock/start", {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({ device_id: deviceId }),
		});
		if (!res.ok) {
			const errBody = await parseErrorBody(res);
			showError(
				errBody.error ||
					`The dashboard failed to generate an unlock QR code (HTTP ${res.status}).`,
			);
			return;
		}
		const data = (await res.json()) as UnlockStartResponse;
		syncErrorBanner();
		const exp = new Date(data.expires_at_ms).toLocaleTimeString();
		const scope = data.device_id
			? `device ${escapeHtml(data.device_id)}`
			: "any paired device";
		let qrSvg = "";
		let qrWarning = "";
		if (window.PhoneMonQR) {
			try {
				qrSvg = window.PhoneMonQR.renderSvg(
					data.qr_uri,
					212,
					"Settings unlock QR code",
				);
			} catch {
				qrWarning = "The unlock payload exceeds QR capacity.";
			}
		}
		const qrBlock = qrSvg ? `<div class="qr-frame">${qrSvg}</div>` : "";
		const qrWarningHtml = qrWarning
			? `<p class="token-warning">${escapeHtml(qrWarning)}</p>`
			: "";
		pairingTokenBox.innerHTML =
			qrBlock +
			`<div class="token-meta">` +
			`<p><strong>Settings Unlock QR</strong> for ${scope} (expires ${escapeHtml(exp)}, 3-minute window).</p>` +
			qrWarningHtml +
			`<p>Scan this code in PhoneMon to unlock settings once. PhoneMon blocks reuse.</p>` +
			`</div>`;
		pairingTokenBox.hidden = false;
	} catch {
		showError("The dashboard failed to generate an unlock QR code.");
	}
}

async function revokeDevicePairing(deviceId: string): Promise<void> {
	const confirmed = window.confirm(
		`Unpair device "${deviceId}"? The device must pair again to send signed reports.`,
	);
	if (!confirmed) {
		return;
	}
	try {
		const res = await fetch(
			`/api/v1/devices/pairing?device_id=${encodeURIComponent(deviceId)}`,
			{
				method: "DELETE",
			},
		);
		if (!res.ok) {
			showError(
				`The dashboard failed to unpair the device (HTTP ${res.status}).`,
			);
			return;
		}
		syncErrorBanner();
		await loadDirectory();
	} catch {
		showError("The dashboard failed to unpair the device.");
	}
}

async function promptRenameDevice(
	deviceId: string,
	currentLabel: string,
): Promise<void> {
	const nextLabel = window.prompt(
		`Enter a new name for device ${deviceId}:`,
		currentLabel,
	);
	if (nextLabel === null) {
		return;
	}
	const trimmed = nextLabel.trim();
	if (!trimmed) {
		showError("Device name must not be empty.");
		return;
	}
	try {
		const res = await fetch("/api/v1/devices/rename", {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({ device_id: deviceId, device_label: trimmed }),
		});
		if (!res.ok) {
			const errBody = await parseErrorBody(res);
			showError(
				errBody.error ||
					`The dashboard failed to rename the device (HTTP ${res.status}).`,
			);
			return;
		}
		syncErrorBanner();
		await loadDirectory();
	} catch {
		showError("The dashboard failed to rename the device.");
	}
}

async function confirmDeleteDevice(
	deviceId: string,
	label: string,
): Promise<void> {
	const confirmed = window.confirm(
		`Delete device "${label}" (${deviceId}) and all stored telemetry?`,
	);
	if (!confirmed) {
		return;
	}
	try {
		const res = await fetch(
			`/api/v1/devices?device_id=${encodeURIComponent(deviceId)}`,
			{
				method: "DELETE",
			},
		);
		if (!res.ok) {
			const errBody = await parseErrorBody(res);
			showError(
				errBody.error ||
					`The dashboard failed to delete the device (HTTP ${res.status}).`,
			);
			return;
		}
		syncErrorBanner();
		await loadDirectory();
		await loadTimeline();
	} catch {
		showError("The dashboard failed to delete the device.");
	}
}

async function saveProfile(): Promise<void> {
	const profileId = profileIdInput.value.trim();
	const displayName = profileNameInput.value.trim();
	if (!profileId || !displayName) {
		showError("Enter both a profile ID and a display name.");
		return;
	}
	try {
		const res = await fetch("/api/v1/profiles", {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({
				profile_id: profileId,
				display_name: displayName,
			}),
		});
		if (!res.ok) {
			const errBody = await parseErrorBody(res);
			showError(
				errBody.error ||
					`The dashboard failed to save the profile (HTTP ${res.status}).`,
			);
			return;
		}
		profileIdInput.value = "";
		profileNameInput.value = "";
		syncErrorBanner();
		await loadDirectory();
		await loadTimeline();
	} catch {
		showError("The dashboard failed to save the profile.");
	}
}

async function deleteProfile(profileId: string): Promise<void> {
	const confirmed = window.confirm(
		`Delete profile "${profileId}"? Devices remain registered as unassigned.`,
	);
	if (!confirmed) {
		return;
	}
	try {
		const res = await fetch(
			`/api/v1/profiles?profile_id=${encodeURIComponent(profileId)}`,
			{
				method: "DELETE",
			},
		);
		if (!res.ok) {
			showError(
				`The dashboard failed to delete the profile (HTTP ${res.status}).`,
			);
			return;
		}
		syncErrorBanner();
		await loadDirectory();
		await loadTimeline();
	} catch {
		showError("The dashboard failed to delete the profile.");
	}
}

async function assignDeviceProfile(
	deviceId: string,
	profileId: string,
): Promise<void> {
	try {
		const res = await fetch("/api/v1/devices/profile", {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({ device_id: deviceId, profile_id: profileId }),
		});
		if (!res.ok) {
			const errBody = await parseErrorBody(res);
			showError(
				errBody.error ||
					`The dashboard failed to assign the device (HTTP ${res.status}).`,
			);
			return;
		}
		syncErrorBanner();
		await loadDirectory();
		await loadTimeline();
	} catch {
		showError("The dashboard failed to assign the device.");
	}
}

async function setDeviceIrregularCheckins(
	deviceId: string,
	irregular: boolean,
): Promise<void> {
	try {
		const res = await fetch("/api/v1/devices/checkin-mode", {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({
				device_id: deviceId,
				irregular_checkins: irregular,
			}),
		});
		if (!res.ok) {
			const errBody = await parseErrorBody(res);
			showError(
				errBody.error ||
					`The dashboard failed to update check-in expectations (HTTP ${res.status}).`,
			);
			return;
		}
		syncErrorBanner();
		await loadDirectory();
		await loadTimeline();
	} catch {
		showError("The dashboard failed to update check-in expectations.");
	}
}

async function setDeviceReportInterval(
	deviceId: string,
	intervalMinutes: number,
	minInterval: number,
): Promise<void> {
	if (
		!Number.isInteger(intervalMinutes) ||
		intervalMinutes < minInterval ||
		intervalMinutes > 1440
	) {
		showError(
			`Report interval must be between ${minInterval} and 1440 minutes.`,
		);
		return;
	}
	try {
		const res = await fetch("/api/v1/devices/report-interval", {
			method: "POST",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({
				device_id: deviceId,
				report_interval_minutes: intervalMinutes,
			}),
		});
		if (!res.ok) {
			const errBody = await parseErrorBody(res);
			showError(
				errBody.error ||
					`The dashboard failed to update the report interval (HTTP ${res.status}).`,
			);
			return;
		}
		syncErrorBanner();
		await loadDirectory();
		await loadTimeline();
	} catch {
		showError("The dashboard failed to update the report interval.");
	}
}

async function loadTimeline(): Promise<void> {
	const sel = currentSelection ?? parseSelection(deviceSelect.value);
	if (!sel) {
		if (timelineAbort) {
			timelineAbort.abort();
			timelineAbort = null;
		}
		clearSummary();
		return;
	}
	renderHealthForSelection(sel);

	const rangeDays = parseInt(rangeSelect.value, 10) === 7 ? 7 : 1;
	const range = parseLocalDayRange(dateInput.value, rangeDays);
	if (!range) {
		if (timelineAbort) {
			timelineAbort.abort();
			timelineAbort = null;
		}
		showError("Select a valid date to load timeline data.");
		return;
	}

	if (timelineAbort) {
		timelineAbort.abort();
	}
	const controller = new AbortController();
	timelineAbort = controller;

	const bucket = bucketSelect.value;
	const url = `/api/v1/timeline?${buildTimelineQueryParams(sel, range.start, range.end, bucket)}`;

	try {
		const res = await fetch(url, { signal: controller.signal });
		if (timelineAbort !== controller) return;
		if (!res.ok) {
			showError(
				`The dashboard failed to load timeline data (HTTP ${res.status}).`,
			);
			return;
		}
		const data = (await res.json()) as TimelineSummary;
		if (timelineAbort !== controller) return;
		syncErrorBanner();
		renderSummary(data);
	} catch (err: unknown) {
		if (timelineAbort !== controller || controller.signal.aborted) {
			return;
		}
		if (err instanceof DOMException && err.name === "AbortError") {
			return;
		}
		showError(
			"The dashboard failed to load timeline data. Check the server connection.",
		);
	}
}

function renderAxisLabels(
	axis: HTMLElement,
	buckets: readonly TimelineBucket[],
	multiDay: boolean,
): void {
	axis.innerHTML = "";
	const lastBucket = buckets[buckets.length - 1];
	if (!lastBucket) {
		return;
	}
	const ticks = Math.min(multiDay ? 7 : 8, buckets.length);
	for (let i = 0; i <= ticks; i++) {
		const span = document.createElement("span");
		if (i === ticks) {
			const endMs = lastBucket.end_ms;
			span.textContent = multiDay ? fmtShortDate(endMs - 1) : fmtClock(endMs);
		} else {
			const idx = Math.floor((i * buckets.length) / ticks);
			const bucket = buckets[idx];
			if (!bucket) continue;
			span.textContent = multiDay
				? fmtShortDate(bucket.start_ms)
				: fmtClock(bucket.start_ms);
		}
		axis.appendChild(span);
	}
}

function deviceDisplayName(deviceId: string | undefined): string {
	if (!deviceId) return "";
	const found = devicesCache.find((d) => d.device_id === deviceId);
	return found ? found.device_label || found.device_id : deviceId;
}

function renderDeviceChip(deviceId: string | undefined, suffix = ""): string {
	if (!deviceId) return '<span class="section-hint">—</span>';
	const label = deviceDisplayName(deviceId);
	const text = suffix ? `${label} ${suffix}` : label;
	return `<button type="button" class="device-chip" data-jump-device="${escapeHtml(deviceId)}" title="View ${escapeHtml(label)} only">${escapeHtml(text)}</button>`;
}

function jumpToSingleDevice(deviceId: string): void {
	if (!deviceId) return;
	pendingPeriodNav = null;
	setMultiDeviceMenuOpen(false);
	currentSelection = { kind: "device", id: deviceId };
	writePref(
		PREF_SELECTED_TARGET,
		serializeDashboardSelection(currentSelection),
	);
	syncDeviceSelectCustomOption();
	renderMultiDevicePicker();
	renderHealthForSelection(currentSelection);
	syncUrlState(true);
	void loadTimeline();
}

function syncTimelineLayoutButtons(isMultiDevice: boolean): void {
	if (timelineLayoutToggle) {
		timelineLayoutToggle.hidden = !isMultiDevice;
	}
	if (timelineLayoutByDeviceBtn) {
		const active = timelineLayout === "device";
		timelineLayoutByDeviceBtn.classList.toggle("active", active);
		timelineLayoutByDeviceBtn.setAttribute("aria-pressed", String(active));
	}
	if (timelineLayoutCombinedBtn) {
		const active = timelineLayout === "combined";
		timelineLayoutCombinedBtn.classList.toggle("active", active);
		timelineLayoutCombinedBtn.setAttribute("aria-pressed", String(active));
	}
}

function renderKpiBreakdown(
	elId: string,
	deviceTimelines: readonly DeviceTimelineSummary[],
	pickMs: (dt: DeviceTimelineSummary) => number,
	showZero = false,
): void {
	const el = document.getElementById(elId);
	if (!el) return;
	if (deviceTimelines.length <= 1) {
		el.hidden = true;
		el.textContent = "";
		return;
	}
	const items = deviceTimelines
		.map((dt) => ({
			label: deviceDisplayName(dt.device_id),
			durationMs: pickMs(dt),
		}))
		.filter((item) => showZero || item.durationMs > 0);
	if (items.length === 0) {
		el.hidden = true;
		el.textContent = "";
		return;
	}
	el.hidden = false;
	el.innerHTML = formatKpiBreakdownHtml(items);
}

function clearSummary(): void {
	lastSummaryData = null;
	syncTimelineLayoutButtons(false);
	for (const id of [
		"metricScreenSub",
		"metricForegroundSub",
		"metricPipSub",
		"metricLockedSub",
		"metricHotspotSub",
	]) {
		const el = document.getElementById(id);
		if (el) {
			el.hidden = true;
			el.textContent = "";
		}
	}
	requireElement<HTMLElement>("metricScreen").textContent = "--";
	requireElement<HTMLElement>("metricForeground").textContent = "--";
	requireElement<HTMLElement>("foregroundListTotal").textContent = "--";
	requireElement<HTMLElement>("metricPip").textContent = "--";
	requireElement<HTMLElement>("metricLocked").textContent = "--";
	requireElement<HTMLElement>("mediaTotalCombined").textContent = "--";
	requireElement<HTMLElement>("mediaTotalLocked").textContent = "--";
	requireElement<HTMLElement>("mediaTotalUnlocked").textContent = "--";
	const mediaAppTotalsEl = document.getElementById("mediaAppTotals");
	if (mediaAppTotalsEl) {
		mediaAppTotalsEl.hidden = true;
		mediaAppTotalsEl.innerHTML = "";
	}
	requireElement<HTMLElement>("metricHotspot").textContent = "--";
	requireElement<HTMLElement>("metricHealth").textContent = "--";
	requireElement<HTMLElement>("timeline").innerHTML = "";
	requireElement<HTMLElement>("axisLabels").innerHTML = "";
	requireElement<HTMLElement>("bucketDetail").textContent =
		DEFAULT_BUCKET_DETAIL;
	requireElement<HTMLElement>("appTableWrap").innerHTML = "";
	requireElement<HTMLElement>("pipTableWrap").innerHTML = "";
	requireElement<HTMLElement>("lockedTableWrap").innerHTML = "";
	requireElement<HTMLElement>("sessionListWrap").innerHTML = "";
	requireElement<HTMLElement>("mediaSessionsWrap").innerHTML = "";
	requireElement<HTMLElement>("hotspotTableWrap").innerHTML = "";
}

function renderSummary(data: TimelineSummary): void {
	lastSummaryData = data;
	const deviceTimelines = data.device_timelines ?? [];
	const isMultiDevice = deviceTimelines.length > 1;
	syncTimelineLayoutButtons(isMultiDevice);

	requireElement<HTMLElement>("metricScreen").textContent = fmtDuration(
		data.total_screen_on_ms,
	);
	renderKpiBreakdown(
		"metricScreenSub",
		deviceTimelines,
		(dt) => dt.total_screen_on_ms,
		true,
	);
	requireElement<HTMLElement>("metricForeground").textContent = fmtDuration(
		data.total_foreground_ms,
	);
	renderKpiBreakdown(
		"metricForegroundSub",
		deviceTimelines,
		(dt) => dt.total_foreground_ms,
	);
	requireElement<HTMLElement>("foregroundListTotal").textContent = fmtDuration(
		data.total_foreground_ms,
	);
	requireElement<HTMLElement>("metricPip").textContent = fmtDuration(
		data.total_pip_ms,
	);
	renderKpiBreakdown("metricPipSub", deviceTimelines, (dt) => dt.total_pip_ms);
	requireElement<HTMLElement>("metricLocked").textContent = fmtDuration(
		data.total_locked_media_ms,
	);
	renderKpiBreakdown(
		"metricLockedSub",
		deviceTimelines,
		(dt) => dt.total_locked_media_ms,
	);
	requireElement<HTMLElement>("metricHotspot").textContent = fmtDuration(
		data.total_hotspot_ms,
	);
	renderKpiBreakdown(
		"metricHotspotSub",
		deviceTimelines,
		(dt) => dt.total_hotspot_ms,
	);
	const expectedCheckins =
		(data.total_server_checkins || 0) + (data.total_missed_checkins || 0);
	const tamperCount = data.total_tamper_events ?? 0;
	const tamperPill =
		tamperCount > 0
			? ` <span class="pill warn">${tamperCount} ${tamperCount === 1 ? "tamper alert" : "tamper alerts"}</span>`
			: "";
	requireElement<HTMLElement>("metricHealth").innerHTML =
		`<div class="health-metric-row">` +
		`<span>${data.total_heartbeats || 0} <span class="health-heart" aria-label="heartbeats">♥</span></span>` +
		`<span>${data.total_server_checkins || 0} <span class="health-check" aria-label="check-ins">✓</span></span>` +
		tamperPill +
		`</div>` +
		`<div class="metric-sub">Expected: ${expectedCheckins}</div>`;

	const timeline = requireElement<HTMLElement>("timeline");
	const axis = requireElement<HTMLElement>("axisLabels");
	const detail = requireElement<HTMLElement>("bucketDetail");
	timeline.innerHTML = "";
	detail.textContent = DEFAULT_BUCKET_DETAIL;

	const buckets = data.buckets ?? [];
	const defaultBucketWidthMs = (data.bucket_minutes || 5) * 60 * 1000;
	const firstBucket = buckets[0];
	const lastBucket = buckets[buckets.length - 1];
	const multiDay = Boolean(
		firstBucket &&
			lastBucket &&
			lastBucket.end_ms - firstBucket.start_ms > 26 * 60 * 60 * 1000,
	);

	const appLabels = new Map<string, string>();
	const registerAppLabel = (
		pkg: string | undefined,
		label: string | undefined,
	): void => {
		if (!pkg) return;
		if (label && label !== pkg) {
			appLabels.set(pkg, label);
		} else if (!appLabels.has(pkg)) {
			appLabels.set(pkg, label || pkg);
		}
	};
	for (const r of data.app_totals ?? [])
		registerAppLabel(r.package_name, r.app_label);
	for (const r of data.pip_totals ?? []) {
		registerAppLabel(r.pip_package, r.pip_app_label);
		registerAppLabel(r.under_package, r.under_app_label);
	}
	for (const r of data.locked_media_totals ?? [])
		registerAppLabel(r.package_name, r.app_label);
	for (const s of data.pip_sessions ?? []) {
		registerAppLabel(s.pip_package, s.pip_app_label);
		registerAppLabel(s.under_package, s.under_app_label);
	}
	for (const s of data.media_sessions ?? [])
		registerAppLabel(s.package_name, s.app_label);
	for (const s of data.locked_media_sessions ?? [])
		registerAppLabel(s.package_name, s.app_label);

	const fmtDetailApp = (pkg: string, durMs: number): string => {
		const label = appLabels.get(pkg) || pkg;
		return `<span class="detail-chip" title="${escapeHtml(pkg)}"><span class="detail-chip-name">${escapeHtml(label)}</span><span class="detail-chip-dur">${fmtDuration(durMs)}</span></span>`;
	};

	const barColsByIdx: HTMLElement[][] = buckets.map(() => []);
	let selectedIdx = -1;
	let lockedIdx = -1;
	const detailRefs: {
		prevBtn: HTMLButtonElement | null;
		nextBtn: HTMLButtonElement | null;
		headerMeta: HTMLElement | null;
		body: HTMLElement | null;
	} = {
		prevBtn: null,
		nextBtn: null,
		headerMeta: null,
		body: null,
	};

	const setLockedBucket = (nextLockedIdx: number): void => {
		if (lockedIdx >= 0) {
			for (const el of barColsByIdx[lockedIdx] ?? []) {
				el.classList.remove("locked");
				el.setAttribute("aria-pressed", "false");
			}
		}
		lockedIdx =
			nextLockedIdx >= 0 && nextLockedIdx < buckets.length ? nextLockedIdx : -1;
		if (lockedIdx >= 0) {
			for (const el of barColsByIdx[lockedIdx] ?? []) {
				el.classList.add("locked");
				el.setAttribute("aria-pressed", "true");
			}
		}
	};

	const stepPeriod = (
		dir: "prev" | "next",
	): "stepped" | "loading" | "stopped" => {
		if (selectedIdx < 0 || selectedIdx >= buckets.length) {
			return "stopped";
		}
		const current = buckets[selectedIdx];
		if (!current) {
			return "stopped";
		}
		if (dir === "prev") {
			if (selectedIdx > 0) {
				const nextIdx = selectedIdx - 1;
				if (lockedIdx >= 0) {
					setLockedBucket(nextIdx);
				}
				selectBucket(nextIdx);
				return "stepped";
			}
			const prevDay = shiftLocalISO(dateInput.value, -1);
			if (!prevDay) {
				return "stopped";
			}
			dateInput.value = prevDay;
			syncDayNavButtons();
			syncUrlState();
			pendingPeriodNav = { mode: "prev", boundaryMs: current.start_ms };
			void loadTimeline();
			return "loading";
		}
		if (
			!canStepForwardPeriod(
				buckets,
				selectedIdx,
				dateInput.value,
				todayLocalISO(),
				Date.now(),
			)
		) {
			if (detailRefs.nextBtn) {
				detailRefs.nextBtn.disabled = true;
			}
			return "stopped";
		}
		if (selectedIdx + 1 < buckets.length) {
			const nextIdx = selectedIdx + 1;
			if (lockedIdx >= 0) {
				setLockedBucket(nextIdx);
			}
			selectBucket(nextIdx);
			return "stepped";
		}
		const nextDay = shiftLocalISO(dateInput.value, 1);
		if (!nextDay || nextDay > todayLocalISO()) {
			if (detailRefs.nextBtn) {
				detailRefs.nextBtn.disabled = true;
			}
			return "stopped";
		}
		dateInput.value = nextDay;
		syncDayNavButtons();
		syncUrlState();
		pendingPeriodNav = { mode: "next", boundaryMs: current.end_ms };
		void loadTimeline();
		return "loading";
	};
	activePeriodStepFn = stepPeriod;

	const wirePeriodButton = (
		button: HTMLButtonElement,
		dir: "prev" | "next",
	): void => {
		let suppressNextClick = false;
		button.addEventListener("pointerdown", (ev: PointerEvent) => {
			if (ev.pointerType === "mouse" && ev.button !== 0) return;
			if (button.disabled) return;
			suppressNextClick = true;
			startPeriodHold(dir, false);
		});
		button.addEventListener("pointerleave", () => {
			if (activePeriodHold && !activePeriodHold.viaKeyboard) {
				stopPeriodHold();
			}
		});
		button.addEventListener("click", () => {
			if (suppressNextClick) {
				suppressNextClick = false;
				return;
			}
			if (!button.disabled) {
				stepPeriod(dir);
			}
		});
		button.addEventListener("keydown", (ev: KeyboardEvent) => {
			if (ev.key !== "Enter" && ev.key !== " ") return;
			ev.preventDefault();
			if (ev.repeat || activePeriodHold?.viaKeyboard) return;
			startPeriodHold(dir, true);
		});
		button.addEventListener("blur", () => {
			if (activePeriodHold?.viaKeyboard) {
				stopPeriodHold();
			}
		});
	};

	const ensureDetailShell = (): void => {
		if (
			detailRefs.prevBtn &&
			detailRefs.nextBtn &&
			detailRefs.headerMeta &&
			detailRefs.body
		) {
			return;
		}
		detail.innerHTML = "";
		const header = document.createElement("div");
		header.className = "detail-header";

		const nav = document.createElement("div");
		nav.className = "period-nav";

		const prevBtn = document.createElement("button");
		prevBtn.type = "button";
		prevBtn.setAttribute("data-period-nav", "prev");
		prevBtn.setAttribute("aria-label", "Previous period");
		prevBtn.title = "Previous period";
		prevBtn.textContent = "<";
		wirePeriodButton(prevBtn, "prev");

		const nextBtn = document.createElement("button");
		nextBtn.type = "button";
		nextBtn.setAttribute("data-period-nav", "next");
		nextBtn.setAttribute("aria-label", "Next period");
		nextBtn.title = "Next period";
		nextBtn.textContent = ">";
		wirePeriodButton(nextBtn, "next");

		nav.append(prevBtn, nextBtn);

		const headerMeta = document.createElement("div");
		headerMeta.className = "detail-header-meta";
		header.append(nav, headerMeta);

		const body = document.createElement("div");
		detail.append(header, body);

		detailRefs.prevBtn = prevBtn;
		detailRefs.nextBtn = nextBtn;
		detailRefs.headerMeta = headerMeta;
		detailRefs.body = body;
	};

	const selectBucket = (idx: number): void => {
		const b = buckets[idx];
		if (!b) return;
		if (selectedIdx >= 0) {
			for (const el of barColsByIdx[selectedIdx] ?? []) {
				el.classList.remove("selected");
			}
		}
		selectedIdx = idx;
		for (const el of barColsByIdx[idx] ?? []) {
			el.classList.add("selected");
		}

		ensureDetailShell();
		const { headerMeta, body, nextBtn } = detailRefs;
		if (!headerMeta || !body || !nextBtn) return;

		const nowMs = Date.now();
		const isFuture = b.start_ms > nowMs;
		const st =
			b.status === "alive" || b.status === "degraded" || b.status === "inactive"
				? b.status
				: "missing";
		const canGoNext = canStepForwardPeriod(
			buckets,
			idx,
			dateInput.value,
			todayLocalISO(),
			nowMs,
		);
		nextBtn.disabled = !canGoNext;

		const lockedBadgeHtml =
			lockedIdx === idx
				? '<button type="button" class="pill locked-pill" data-unlock-bucket="1" title="Click to unlock timeline selection">Locked &times;</button>'
				: "";

		if (isFuture && isEmptyFutureBucket(b, nowMs)) {
			headerMeta.innerHTML =
				`<span class="detail-time">${fmtDateTime(b.start_ms, multiDay)} – ${fmtClock(b.end_ms)}</span>` +
				`<span class="pill future">Future period</span>` +
				lockedBadgeHtml;
			body.innerHTML = `<div>This time period is in the future. No activity or heartbeat data exists yet.</div>`;
		} else {
			const sortBucketEntries = (
				entries: Record<string, number> | undefined,
			): Array<[string, number]> =>
				Object.entries(entries ?? {}).sort((a, c) => {
					if (c[1] !== a[1]) return c[1] - a[1];
					const la = (appLabels.get(a[0]) || a[0]).toLowerCase();
					const lc = (appLabels.get(c[0]) || c[0]).toLowerCase();
					if (la !== lc) return la < lc ? -1 : 1;
					return a[0] < c[0] ? -1 : a[0] > c[0] ? 1 : 0;
				});
			const appList = sortBucketEntries(b.apps)
				.map(([k, v]) => fmtDetailApp(k, v))
				.join("");
			const pipList = sortBucketEntries(b.pip_apps)
				.map(([k, v]) => fmtDetailApp(k, v))
				.join("");
			const lockedList = sortBucketEntries(b.locked_apps)
				.map(([k, v]) => fmtDetailApp(k, v))
				.join("");
			const mediaTitleList = (b.media_titles ?? [])
				.map((t) => `<div class="detail-stacked-item">${escapeHtml(t)}</div>`)
				.join("");
			const disabledList = (b.disabled_permissions ?? [])
				.map(escapeHtml)
				.join(", ");
			const tamperList = (b.tamper_events ?? [])
				.slice()
				.sort((a, c) => c.timestamp_ms - a.timestamp_ms || c.id - a.id)
				.map(
					(ev) =>
						`<div class="detail-stacked-item"><span class="mono">${escapeHtml(ev.event_type)}</span>: ${escapeHtml(ev.details)}</div>`,
				)
				.join("");
			const statusPillCls =
				st === "alive"
					? "ok"
					: st === "degraded"
						? "warn"
						: st === "inactive"
							? "future"
							: "stale";
			const statusText =
				st === "alive"
					? "Alive (all permissions OK)"
					: st === "degraded"
						? `Permissions OFF (${disabledList})`
						: st === "inactive"
							? "Inactive (powered off, asleep, or logged out)"
							: "No heartbeat (offline, force-stopped, or uninstalled)";

			headerMeta.innerHTML =
				`<span class="detail-time">${fmtDateTime(b.start_ms, multiDay)} – ${fmtClock(b.end_ms)}</span>` +
				`<span class="pill ${statusPillCls}">${statusText}</span>` +
				lockedBadgeHtml +
				(isFuture
					? '<span class="pill warn">Future timestamp / clock skew</span>'
					: "") +
				(b.missed_checkin
					? '<span class="pill warn">Missed check-in</span>'
					: "") +
				`<span class="detail-counts">` +
				`<span>${b.heartbeat_count || 0} <span class="health-heart">♥</span></span>` +
				`<span>${b.server_checkin_count || 0} <span class="health-check">✓</span></span>` +
				`</span>`;

			const perDeviceDetailHtml = isMultiDevice
				? (() => {
						const rows = deviceTimelines
							.map((dt) => {
								const db = dt.buckets?.[idx];
								if (!db) return "";
								const devApps = Object.entries(db.apps ?? {})
									.sort((a, c) => c[1] - a[1])
									.slice(0, 4)
									.map(([pkg, ms]) => fmtDetailApp(pkg, ms))
									.join("");
								const devSt =
									db.status === "alive" ||
									db.status === "degraded" ||
									db.status === "inactive"
										? db.status
										: "missing";
								const devStCls =
									devSt === "alive"
										? "ok"
										: devSt === "degraded"
											? "warn"
											: devSt === "inactive"
												? "future"
												: "stale";
								const devMetrics: string[] = [];
								if ((db.screen_on_ms || 0) > 0)
									devMetrics.push(`Screen ${fmtDuration(db.screen_on_ms)}`);
								if ((db.pip_ms || 0) > 0)
									devMetrics.push(`PiP ${fmtDuration(db.pip_ms)}`);
								if ((db.locked_media_ms || 0) > 0)
									devMetrics.push(`Locked ${fmtDuration(db.locked_media_ms)}`);
								if ((db.hotspot_ms || 0) > 0)
									devMetrics.push(`Hotspot ${fmtDuration(db.hotspot_ms)}`);
								const devTamper = (db.tamper_events ?? [])
									.map(
										(ev) =>
											`<span class="pill warn">${escapeHtml(ev.event_type)}</span>`,
									)
									.join("");
								return (
									`<div class="detail-device-row">` +
									renderDeviceChip(dt.device_id) +
									`<span class="pill ${devStCls}">${escapeHtml(devSt)}</span>` +
									(devMetrics.length > 0
										? `<span>${devMetrics.join(" · ")}</span>`
										: '<span class="section-hint">Idle</span>') +
									(devApps
										? `<div class="detail-chip-list">${devApps}</div>`
										: "") +
									devTamper +
									`</div>`
								);
							})
							.filter(Boolean)
							.join("");
						return rows ? `<div class="detail-device-list">${rows}</div>` : "";
					})()
				: "";

			body.innerHTML =
				`<div class="detail-metrics-grid">` +
				`<div class="detail-stat"><div class="detail-stat-label">Screen</div><div class="detail-stat-val">${fmtDuration(b.screen_on_ms)}</div></div>` +
				`<div class="detail-stat"><div class="detail-stat-label">Foreground</div><div class="detail-stat-val">${fmtDuration(b.foreground_ms)}</div></div>` +
				`<div class="detail-stat"><div class="detail-stat-label">PiP</div><div class="detail-stat-val">${fmtDuration(b.pip_ms)}</div></div>` +
				`<div class="detail-stat"><div class="detail-stat-label">Locked Media</div><div class="detail-stat-val">${fmtDuration(b.locked_media_ms)}</div></div>` +
				`<div class="detail-stat"><div class="detail-stat-label">Hotspot</div><div class="detail-stat-val">${fmtDuration(b.hotspot_ms)}</div></div>` +
				`</div>` +
				perDeviceDetailHtml +
				(tamperList
					? `<div class="detail-alert-row"><strong>Audit / Integrity:</strong><div class="detail-stacked-list">${tamperList}</div></div>`
					: "") +
				(appList
					? `<div class="detail-list-row"><span class="detail-list-label">Apps:</span><div class="detail-chip-list">${appList}</div></div>`
					: "") +
				(pipList
					? `<div class="detail-list-row"><span class="detail-list-label">PiP:</span><div class="detail-chip-list">${pipList}</div></div>`
					: "") +
				(lockedList
					? `<div class="detail-list-row"><span class="detail-list-label">Locked media:</span><div class="detail-chip-list">${lockedList}</div></div>`
					: "") +
				(mediaTitleList
					? `<div class="detail-list-row"><span class="detail-list-label">Media:</span><div class="detail-stacked-list">${mediaTitleList}</div></div>`
					: "");
		}
		const unlockBtn = headerMeta.querySelector<HTMLButtonElement>(
			'[data-unlock-bucket="1"]',
		);
		if (unlockBtn) {
			unlockBtn.addEventListener("click", () => {
				setLockedBucket(-1);
				if (selectedIdx >= 0) {
					selectBucket(selectedIdx);
				}
			});
		}
	};

	const buildBucketColumn = (
		b: TimelineBucket,
		idx: number,
		deviceLabelPrefix = "",
	): HTMLElement => {
		const col = document.createElement("div");
		col.className = "bar-col";
		col.setAttribute("tabindex", "0");
		col.setAttribute("role", "button");
		col.setAttribute("aria-pressed", "false");
		col.setAttribute(
			"aria-label",
			`${deviceLabelPrefix ? `${deviceLabelPrefix}: ` : ""}${fmtDateTime(b.start_ms, multiDay)} to ${fmtClock(b.end_ms)}`,
		);

		const bucketWidthMs = Math.max(
			1,
			b.end_ms - b.start_ms || defaultBucketWidthMs,
		);
		const screenMs = Math.max(b.screen_on_ms || 0, b.foreground_ms || 0);
		const lockedPct = Math.min(
			100,
			((b.locked_media_ms || 0) / bucketWidthMs) * 100,
		);
		const pipPct = Math.min(100, ((b.pip_ms || 0) / bucketWidthMs) * 100);
		const screenPct = Math.min(100, (screenMs / bucketWidthMs) * 100);
		const hotspotPct = Math.min(
			100,
			((b.hotspot_ms || 0) / bucketWidthMs) * 100,
		);

		// Stack hotspot, locked media, PiP, and screen usage (capped at 100% height).
		const totalPct = screenPct + pipPct + lockedPct + hotspotPct;
		const scale = totalPct > 100 ? 100 / totalPct : 1;

		const bucketTamper = b.tamper_events ?? [];
		if (bucketTamper.length > 0) {
			const tDot = document.createElement("div");
			tDot.className = "tamper-dot";
			tDot.title = `${bucketTamper.length} audit/integrity event(s)`;
			col.appendChild(tDot);
		}
		if (b.missed_checkin) {
			const mDot = document.createElement("div");
			mDot.className = "missed-dot";
			mDot.title = "Missed expected server check-in";
			col.appendChild(mDot);
		}
		if (b.server_checkin_count > 0) {
			const dot = document.createElement("div");
			dot.className = "checkin-dot";
			dot.title = `${b.server_checkin_count} live server check-in(s)`;
			col.appendChild(dot);
		}
		if (hotspotPct > 0) {
			const seg = document.createElement("div");
			seg.className = "bar-seg seg-hotspot";
			seg.style.height = `${hotspotPct * scale}%`;
			col.appendChild(seg);
		}
		if (lockedPct > 0) {
			const seg = document.createElement("div");
			seg.className = "bar-seg seg-locked";
			seg.style.height = `${lockedPct * scale}%`;
			col.appendChild(seg);
		}
		if (pipPct > 0) {
			const seg = document.createElement("div");
			seg.className = "bar-seg seg-pip";
			seg.style.height = `${pipPct * scale}%`;
			col.appendChild(seg);
		}
		if (screenPct > 0) {
			const seg = document.createElement("div");
			seg.className = "bar-seg seg-screen";
			seg.style.height = `${screenPct * scale}%`;
			col.appendChild(seg);
		}
		const statusStrip = document.createElement("div");
		const st =
			b.status === "alive" || b.status === "degraded" || b.status === "inactive"
				? b.status
				: "missing";
		const isEmptyFutureAtRender = isEmptyFutureBucket(b);
		statusStrip.className = `status-bar status-${isEmptyFutureAtRender ? "future" : st}`;
		col.appendChild(statusStrip);

		const toggleLockForBucket = (): void => {
			const nextLocked = toggleTimelineLock(lockedIdx, idx);
			setLockedBucket(nextLocked);
			selectBucket(idx);
		};
		col.addEventListener("mouseenter", () => {
			if (lockedIdx >= 0) {
				return;
			}
			const nowMs = Date.now();
			const combinedBucket = buckets[idx];
			if (combinedBucket && isEmptyFutureBucket(combinedBucket, nowMs)) {
				if (selectedIdx < 0) {
					const lastRealIdx = findLastNonFutureBucketIndex(buckets, nowMs);
					if (lastRealIdx >= 0) {
						selectBucket(lastRealIdx);
					}
				}
				return;
			}
			selectBucket(idx);
		});
		col.addEventListener("click", toggleLockForBucket);
		col.addEventListener("focus", () => {
			if (lockedIdx >= 0) {
				return;
			}
			selectBucket(idx);
		});
		col.addEventListener("keydown", (ev: KeyboardEvent) => {
			if (ev.key === "Enter" || ev.key === " ") {
				ev.preventDefault();
				toggleLockForBucket();
			} else if (ev.key === "Escape" && lockedIdx >= 0) {
				setLockedBucket(-1);
				if (selectedIdx >= 0) {
					selectBucket(selectedIdx);
				}
			}
		});
		barColsByIdx[idx]?.push(col);
		return col;
	};

	const useSwimlanes = isMultiDevice && timelineLayout === "device";
	timeline.className = useSwimlanes ? "timeline-swimlanes" : "timeline";
	axis.classList.toggle("with-swimlane-gutter", useSwimlanes);

	if (useSwimlanes) {
		for (const dt of deviceTimelines) {
			const lane = document.createElement("div");
			lane.className = "timeline-swimlane";

			const labelCol = document.createElement("div");
			labelCol.className = "swimlane-label";
			const devName = deviceDisplayName(dt.device_id);
			const btn = document.createElement("button");
			btn.type = "button";
			btn.className = "swimlane-device-btn";
			btn.dataset.jumpDevice = dt.device_id;
			btn.title = `View ${devName} only`;
			btn.textContent = devName;

			const meta = document.createElement("div");
			meta.className = "swimlane-meta";
			meta.textContent = `${fmtDuration(dt.total_screen_on_ms)} screen`;

			labelCol.append(btn, meta);

			const track = document.createElement("div");
			track.className = "timeline swimlane-track";
			const devBuckets = dt.buckets ?? [];
			devBuckets.forEach((db, idx) => {
				track.appendChild(buildBucketColumn(db, idx, devName));
			});

			lane.append(labelCol, track);
			timeline.appendChild(lane);
		}
	} else {
		buckets.forEach((b, idx) => {
			timeline.appendChild(buildBucketColumn(b, idx));
		});
	}

	if (pendingPeriodNav) {
		const target = pendingPeriodNav;
		pendingPeriodNav = null;
		const targetIdx = findContiguousBucketIndex(buckets, target);
		if (targetIdx >= 0) {
			selectBucket(targetIdx);
			if (activePeriodHold) {
				activePeriodHold.waitingForLoad = false;
				if (activePeriodHold.viaKeyboard) {
					const btnToFocus =
						activePeriodHold.dir === "prev"
							? detailRefs.prevBtn
							: detailRefs.nextBtn;
					if (btnToFocus && !btnToFocus.disabled) {
						btnToFocus.focus();
					}
				}
				if (activePeriodHold.dir === "next" && detailRefs.nextBtn?.disabled) {
					stopPeriodHold();
				}
			}
		} else {
			stopPeriodHold();
		}
	} else {
		stopPeriodHold();
	}

	renderAxisLabels(axis, buckets, multiDay);

	// Build per-device breakdown maps for totals tables when viewing multiple devices.
	const appByDev = new Map<string, Array<{ deviceId: string; ms: number }>>();
	const pipByDev = new Map<string, Array<{ deviceId: string; ms: number }>>();
	const lockedByDev = new Map<
		string,
		Array<{ deviceId: string; ms: number }>
	>();
	if (isMultiDevice) {
		for (const dt of deviceTimelines) {
			for (const a of dt.app_totals ?? []) {
				const list = appByDev.get(a.package_name) ?? [];
				list.push({ deviceId: dt.device_id, ms: a.duration_ms });
				appByDev.set(a.package_name, list);
			}
			const pipByPkgForDev = new Map<string, number>();
			for (const p of dt.pip_totals ?? []) {
				pipByPkgForDev.set(
					p.pip_package,
					(pipByPkgForDev.get(p.pip_package) ?? 0) + p.duration_ms,
				);
			}
			for (const [pkg, ms] of pipByPkgForDev.entries()) {
				const list = pipByDev.get(pkg) ?? [];
				list.push({ deviceId: dt.device_id, ms });
				pipByDev.set(pkg, list);
			}
			for (const l of dt.locked_media_totals ?? []) {
				const k = `${l.package_name}\u0000${l.audio_output}`;
				const list = lockedByDev.get(k) ?? [];
				list.push({ deviceId: dt.device_id, ms: l.duration_ms });
				lockedByDev.set(k, list);
			}
		}
	}
	const renderDevPills = (
		entries: readonly { deviceId: string; ms: number }[] | undefined,
	): string => {
		if (!isMultiDevice || !entries || entries.length === 0) return "";
		const chips = entries
			.filter((e) => e.ms > 0)
			.map((e) => renderDeviceChip(e.deviceId, fmtDuration(e.ms)))
			.join("");
		return chips ? `<div class="device-sub-pills">${chips}</div>` : "";
	};

	renderAppTotalsTable("appTableWrap", data.app_totals, (pkg) =>
		renderDevPills(appByDev.get(pkg)),
	);
	const aggregatedPipTotals = aggregatePipTotalsForDisplay(data.pip_totals);
	renderTable(
		"pipTableWrap",
		aggregatedPipTotals,
		["PiP App", "Over App", "Duration"],
		(r) => {
			const underHtml =
				r.under_apps.length <= 1
					? (() => {
							const only = r.under_apps[0];
							const title = only?.package_name || "Home / System";
							const label = only?.app_label || "Home / System";
							return `<div class="app-cell" title="${escapeHtml(title)}"><div class="app-title">${escapeHtml(label)}</div></div>`;
						})()
					: `<div class="pip-under-list">${r.under_apps
							.map(
								(u) =>
									`<div class="pip-under-row" title="${escapeHtml(u.package_name || "Home / System")}"><span class="pip-under-name">${escapeHtml(u.app_label)}</span><span class="pip-under-dur">${fmtDuration(u.duration_ms)}</span></div>`,
							)
							.join("")}</div>`;
			return [
				`<div class="app-cell" title="${escapeHtml(r.pip_package)}"><div class="app-title">${escapeHtml(r.pip_app_label)}</div><div class="app-pkg">${escapeHtml(r.pip_package)}</div>${renderDevPills(pipByDev.get(r.pip_package))}</div>`,
				underHtml,
				`<span class="col-dur">${fmtDuration(r.duration_ms)}</span>`,
			];
		},
	);
	renderTable(
		"lockedTableWrap",
		data.locked_media_totals,
		["Media App", "Output", "Duration"],
		(r) => [
			`<div class="app-cell" title="${escapeHtml(r.package_name)}"><div class="app-title">${escapeHtml(r.app_label)}</div><div class="app-pkg">${escapeHtml(r.package_name)}</div>${renderDevPills(lockedByDev.get(`${r.package_name}\u0000${r.audio_output}`))}</div>`,
			escapeHtml(r.audio_output),
			`<span class="col-dur">${fmtDuration(r.duration_ms)}</span>`,
		],
	);

	const displayPip = mergePipSessionsForDisplay(data.pip_sessions ?? []).slice(
		0,
		30,
	);
	const displayMedia = mergeMediaSessionsForDisplay(
		data.media_sessions ?? data.locked_media_sessions ?? [],
	);

	renderTable(
		"sessionListWrap",
		displayPip,
		isMultiDevice
			? ["Time", "Device", "Details", "Duration"]
			: ["Time", "Details", "Duration"],
		(s) => {
			const pipTitle = escapeHtml(s.pip_app_label || s.pip_package);
			const sourceBadge =
				s.sources.length > 0
					? `<span class="pip-source-tag">${escapeHtml(s.sources.join(", "))}</span>`
					: "";
			const underHtml =
				s.under_apps.length <= 1
					? (() => {
							const only = s.under_apps[0];
							const uPkg = only?.package_name || "Home / System";
							const uLabel = only?.app_label || "Home / System";
							return `<div class="pip-under-list"><div class="pip-under-row" title="${escapeHtml(uPkg)}"><span class="pip-under-name">over ${escapeHtml(uLabel)}</span></div></div>`;
						})()
					: `<div class="pip-under-list">${s.under_apps
							.map(
								(u) =>
									`<div class="pip-under-row" title="${escapeHtml(u.package_name || "Home / System")}"><span class="pip-under-name">${escapeHtml(u.app_label)}</span><span class="pip-under-dur">${fmtDuration(u.duration_ms)}</span></div>`,
							)
							.join("")}</div>`;
			const detailsCell =
				`<div class="pip-session-details">` +
				`<div class="pip-session-head" title="${escapeHtml(s.pip_package)}"><span class="app-title">${pipTitle}</span>${sourceBadge}</div>` +
				underHtml +
				`</div>`;
			return isMultiDevice
				? [
						`${fmtDateTime(s.start_ms, multiDay)}-${fmtClock(s.end_ms)}`,
						renderDeviceChip(s.device_id),
						detailsCell,
						`<span class="col-dur">${fmtDuration(s.duration_ms)}</span>`,
					]
				: [
						`${fmtDateTime(s.start_ms, multiDay)}-${fmtClock(s.end_ms)}`,
						detailsCell,
						`<span class="col-dur">${fmtDuration(s.duration_ms)}</span>`,
					];
		},
	);

	const rawMedia = data.media_sessions ?? data.locked_media_sessions ?? [];
	const mediaTotals = summarizeMediaSessionTotals(
		rawMedia,
		data.window_start_ms,
		data.window_end_ms,
	);
	requireElement<HTMLElement>("mediaTotalCombined").textContent = fmtDuration(
		mediaTotals.combinedMs,
	);
	requireElement<HTMLElement>("mediaTotalLocked").textContent = fmtDuration(
		mediaTotals.lockedMs,
	);
	requireElement<HTMLElement>("mediaTotalUnlocked").textContent = fmtDuration(
		mediaTotals.unlockedMs,
	);

	const mediaAppTotalsEl = document.getElementById("mediaAppTotals");
	if (mediaAppTotalsEl) {
		const appMediaTotals = summarizeMediaSessionTotalsByApp(
			rawMedia,
			data.window_start_ms,
			data.window_end_ms,
		);
		if (appMediaTotals.length === 0) {
			mediaAppTotalsEl.hidden = true;
			mediaAppTotalsEl.innerHTML = "";
		} else {
			mediaAppTotalsEl.hidden = false;
			mediaAppTotalsEl.innerHTML = appMediaTotals
				.map((item) => {
					const breakdownParts: string[] = [];
					if (item.unlockedMs > 0)
						breakdownParts.push(`Unlocked ${fmtDuration(item.unlockedMs)}`);
					if (item.lockedMs > 0)
						breakdownParts.push(`Locked ${fmtDuration(item.lockedMs)}`);
					const titleText =
						breakdownParts.length > 0
							? `${item.package_name} (${breakdownParts.join(", ")})`
							: item.package_name;
					return (
						`<div class="summary-badge" title="${escapeHtml(titleText)}">` +
						`<span class="summary-badge-label">${escapeHtml(item.app_label)}</span>` +
						`<span class="summary-badge-value">${fmtDuration(item.combinedMs)}</span>` +
						`</div>`
					);
				})
				.join("");
		}
	}

	const allMedia = displayMedia.slice(0, 60);
	renderTable(
		"mediaSessionsWrap",
		allMedia,
		isMultiDevice
			? [
					"Time",
					"Device",
					"App",
					"Title / Artist",
					"State / Output",
					"Duration",
				]
			: ["Time", "App", "Title / Artist", "State / Output", "Duration"],
		(s) => {
			const trackText =
				s.tracks.length > 0
					? `<div class="media-track-list">${s.tracks.map((t) => `<div class="media-track-item">${escapeHtml(t)}</div>`).join("")}</div>`
					: '<span class="section-hint">—</span>';
			const statePills =
				s.screen_state === "mixed"
					? `<span class="pill ok">Unlocked ${fmtDuration(s.unlocked_ms)}</span><span class="pill stale">Locked ${fmtDuration(s.locked_ms)}</span>`
					: s.screen_state === "locked"
						? '<span class="pill stale">Locked</span>'
						: '<span class="pill ok">Unlocked</span>';
			const outputLabels = s.audio_outputs
				.map((o) => `<span class="output-tag mono">${escapeHtml(o)}</span>`)
				.join("");
			const stateCell = `<div class="media-state-cell">${statePills}${outputLabels}</div>`;
			const appCell = `<div class="app-cell" title="${escapeHtml(s.package_name)}"><div class="app-title">${escapeHtml(s.app_label || s.package_name)}</div><div class="app-pkg">${escapeHtml(s.package_name)}</div></div>`;
			return isMultiDevice
				? [
						`${fmtDateTime(s.start_ms, multiDay)}-${fmtClock(s.end_ms)}`,
						renderDeviceChip(s.device_id),
						appCell,
						trackText,
						stateCell,
						`<span class="col-dur">${fmtDuration(s.duration_ms)}</span>`,
					]
				: [
						`${fmtDateTime(s.start_ms, multiDay)}-${fmtClock(s.end_ms)}`,
						appCell,
						trackText,
						stateCell,
						`<span class="col-dur">${fmtDuration(s.duration_ms)}</span>`,
					];
		},
	);

	const hotspots = (data.hotspot_sessions ?? [])
		.slice()
		.sort(
			(a, b) =>
				b.start_ms - a.start_ms ||
				b.end_ms - a.end_ms ||
				a.id.localeCompare(b.id),
		);
	renderTable(
		"hotspotTableWrap",
		hotspots,
		isMultiDevice
			? ["Time", "Device", "Source", "Duration"]
			: ["Time", "Source", "Duration"],
		(h) =>
			isMultiDevice
				? [
						`${fmtDateTime(h.start_ms, multiDay)}-${fmtClock(h.end_ms)}`,
						renderDeviceChip(h.device_id),
						escapeHtml(h.source),
						fmtDuration(h.end_ms - h.start_ms),
					]
				: [
						`${fmtDateTime(h.start_ms, multiDay)}-${fmtClock(h.end_ms)}`,
						escapeHtml(h.source),
						fmtDuration(h.end_ms - h.start_ms),
					],
	);
}

const FOREGROUND_MINOR_THRESHOLD_MS = 2 * 60 * 1000;

function renderAppTotalsTable(
	targetId: string,
	rows: readonly AppTotal[] | undefined,
	renderExtra?: (pkg: string) => string,
): void {
	const wrap = requireElement<HTMLElement>(targetId);
	if (!rows || rows.length === 0) {
		wrap.innerHTML =
			'<div class="empty">No activity exists in this window.</div>';
		return;
	}
	const renderRowHtml = (r: AppTotal, rowClass = "", hiddenAttr = ""): string => {
		const label = escapeHtml(r.app_label || r.package_name);
		const pkg = escapeHtml(r.package_name);
		const extra = renderExtra ? renderExtra(r.package_name) : "";
		const clsAttr = rowClass ? ` class="${rowClass}"` : "";
		return (
			`<tr${clsAttr}${hiddenAttr}>` +
			`<td><div class="app-cell" title="${pkg}">` +
			`<div class="app-title">${label}</div>` +
			`<div class="app-pkg">${pkg}</div>` +
			extra +
			`</div></td>` +
			`<td class="col-dur">${fmtDuration(r.duration_ms)}</td>` +
			`</tr>`
		);
	};

	const { major, minor, minorTotalMs } = partitionAppTotals(
		rows,
		FOREGROUND_MINOR_THRESHOLD_MS,
	);
	let tbodyHtml = major.map((r) => renderRowHtml(r)).join("");
	if (minor.length > 0) {
		const countLabel =
			minor.length === 1 ? "1 app" : `${minor.length} apps`;
		tbodyHtml +=
			`<tr class="app-minor-toggle-row">` +
			`<td><button type="button" class="app-minor-toggle" aria-expanded="false">` +
			`<span class="app-minor-caret" aria-hidden="true">&#9656;</span>` +
			`<span>Apps under 2 min (${escapeHtml(countLabel)})</span>` +
			`</button></td>` +
			`<td class="col-dur">${fmtDuration(minorTotalMs)}</td>` +
			`</tr>`;
		tbodyHtml += minor
			.map((r) => renderRowHtml(r, "app-minor-row", " hidden"))
			.join("");
	}

	wrap.innerHTML = `<table><thead><tr><th>App</th><th class="col-dur">Duration</th></tr></thead><tbody>${tbodyHtml}</tbody></table>`;

	if (minor.length > 0) {
		const toggleRow = wrap.querySelector<HTMLTableRowElement>(
			".app-minor-toggle-row",
		);
		const toggleBtn =
			wrap.querySelector<HTMLButtonElement>(".app-minor-toggle");
		const caret = wrap.querySelector<HTMLElement>(".app-minor-caret");
		const minorRows =
			wrap.querySelectorAll<HTMLTableRowElement>(".app-minor-row");
		let expanded = false;
		if (toggleRow && toggleBtn) {
			toggleRow.addEventListener("click", () => {
				expanded = !expanded;
				toggleBtn.setAttribute("aria-expanded", String(expanded));
				if (caret) {
					caret.textContent = expanded ? "▾" : "▸";
				}
				for (const row of minorRows) {
					row.hidden = !expanded;
				}
			});
		}
	}
}

function renderTable<T>(
	targetId: string,
	rows: readonly T[] | undefined,
	headers: readonly string[],
	mapRow: (row: T) => readonly string[],
): void {
	const wrap = requireElement<HTMLElement>(targetId);
	if (!rows || rows.length === 0) {
		wrap.innerHTML =
			'<div class="empty">No activity exists in this window.</div>';
		return;
	}
	const ths = headers.map((h) => `<th>${escapeHtml(h)}</th>`).join("");
	const trs = rows
		.map(
			(r) =>
				`<tr>${mapRow(r)
					.map((c) => `<td>${c}</td>`)
					.join("")}</tr>`,
		)
		.join("");
	wrap.innerHTML = `<table><thead><tr>${ths}</tr></thead><tbody>${trs}</tbody></table>`;
}

async function refreshDashboard(): Promise<void> {
	syncDayNavButtons();
	await loadDirectory();
	await loadTimeline();
}

function scheduleAutoRefresh(rawMinutes: number): void {
	let minutes: number;
	if (rawMinutes === 0) {
		minutes = 0;
	} else if (
		Number.isFinite(rawMinutes) &&
		rawMinutes >= MIN_AUTO_REFRESH_MIN
	) {
		minutes = Math.min(MAX_AUTO_REFRESH_MIN, Math.floor(rawMinutes));
	} else {
		minutes = DEFAULT_AUTO_REFRESH_MIN;
	}
	if (autoRefreshSelect) {
		autoRefreshSelect.value = String(minutes);
	}
	writePref(PREF_AUTO_REFRESH_MIN, String(minutes));
	if (autoRefreshTimer !== null) {
		window.clearInterval(autoRefreshTimer);
		autoRefreshTimer = null;
	}
	if (minutes > 0) {
		autoRefreshTimer = window.setInterval(
			() => {
				void refreshDashboard();
			},
			minutes * 60 * 1000,
		);
	}
}

const allowedBucketValues = Array.from(bucketSelect.options).map(
	(o) => o.value,
);
const initialUrlState = parseDashboardUrlState(
	window.location.search,
	window.location.hash,
	todayLocalISO(),
	allowedBucketValues,
);
pendingUrlTarget = initialUrlState.target;
timelineLayout = initialUrlState.layout;

dateInput.value = initialUrlState.date || todayLocalISO();
syncDayNavButtons();

// Restore saved dashboard preferences from URL first, falling back to localStorage.
const savedRange = initialUrlState.days || readPref(PREF_RANGE_DAYS);
if (savedRange === "1" || savedRange === "7") {
	rangeSelect.value = savedRange;
}
const savedBucket = initialUrlState.bucket || readPref(PREF_BUCKET_MINUTES);
if (savedBucket && allowedBucketValues.includes(savedBucket)) {
	bucketSelect.value = savedBucket;
}

if (pairIngestUrlInput) {
	const savedUrl = readPref(PREF_PAIR_INGEST_URL);
	const defUrl = defaultIngestUrl();
	if (
		savedUrl &&
		(!defUrl || savedUrl.toLowerCase() !== defUrl.toLowerCase())
	) {
		pairIngestUrlInput.value = savedUrl;
	} else if (defUrl) {
		pairIngestUrlInput.value = defUrl;
	}
	pairIngestUrlInput.addEventListener("change", () => {
		persistPairIngestUrl(pairIngestUrlInput.value);
	});
}
if (pairIntervalInput) {
	const savedPairInterval = parseInt(readPref(PREF_PAIR_INTERVAL_MIN), 10);
	if (
		Number.isFinite(savedPairInterval) &&
		savedPairInterval >= 1 &&
		savedPairInterval <= 1440
	) {
		pairIntervalInput.value = String(savedPairInterval);
	}
	pairIntervalInput.addEventListener("change", () => {
		const val = parseInt(pairIntervalInput.value, 10);
		if (Number.isFinite(val) && val >= 1 && val <= 1440) {
			writePref(PREF_PAIR_INTERVAL_MIN, String(val));
		}
	});
}
if (pairWifiOnlyInput) {
	const savedWifi = readPref(PREF_PAIR_WIFI_ONLY);
	if (savedWifi === "0" || savedWifi === "1") {
		pairWifiOnlyInput.checked = savedWifi === "1";
	}
	pairWifiOnlyInput.addEventListener("change", () => {
		writePref(PREF_PAIR_WIFI_ONLY, pairWifiOnlyInput.checked ? "1" : "0");
	});
}

if (autoRefreshSelect) {
	const allowedRefreshValues = Array.from(autoRefreshSelect.options)
		.map((o) => parseInt(o.value, 10))
		.filter((v) => Number.isFinite(v));
	const initialMin = validateAutoRefreshMinutes(
		readPref(PREF_AUTO_REFRESH_MIN),
		allowedRefreshValues,
		DEFAULT_AUTO_REFRESH_MIN,
		MAX_AUTO_REFRESH_MIN,
	);
	scheduleAutoRefresh(initialMin);
	autoRefreshSelect.addEventListener("change", () => {
		scheduleAutoRefresh(parseInt(autoRefreshSelect.value, 10));
	});
} else {
	scheduleAutoRefresh(DEFAULT_AUTO_REFRESH_MIN);
}
deviceSelect.addEventListener("change", () => {
	pendingPeriodNav = null;
	setMultiDeviceMenuOpen(false);
	currentSelection = parseSelection(deviceSelect.value);
	writePref(
		PREF_SELECTED_TARGET,
		serializeDashboardSelection(currentSelection),
	);
	syncDeviceSelectCustomOption();
	renderMultiDevicePicker();
	syncUrlState();
	void loadTimeline();
});
multiDeviceBtn.addEventListener("click", () => {
	if (multiDeviceBtn.disabled) return;
	setMultiDeviceMenuOpen(Boolean(multiDeviceMenu.hidden));
});
multiDeviceClearBtn.addEventListener("click", () => {
	const boxes = multiDeviceList.querySelectorAll<HTMLInputElement>(
		'input[type="checkbox"]:checked',
	);
	for (const cb of boxes) {
		cb.checked = false;
	}
	handleMultiDeviceCheckboxChange();
});
document.addEventListener("click", (ev: MouseEvent) => {
	if (multiDeviceMenu.hidden) return;
	const target = ev.target as Node | null;
	if (target && !multiDevicePicker.contains(target)) {
		setMultiDeviceMenuOpen(false);
	}
});
window.addEventListener("keydown", (ev: KeyboardEvent) => {
	if (ev.key === "Escape" && !multiDeviceMenu.hidden) {
		setMultiDeviceMenuOpen(false);
		multiDeviceBtn.focus();
	}
});
bindDayHoldButton(prevDayBtn, () => {
	pendingPeriodNav = null;
	stopPeriodHold();
	const prev = shiftLocalISO(dateInput.value, -1);
	if (!prev) return false;
	dateInput.value = prev;
	syncDayNavButtons();
	syncUrlState();
	void loadTimeline();
	return true;
});
bindDayHoldButton(nextDayBtn, () => {
	pendingPeriodNav = null;
	stopPeriodHold();
	const next = shiftLocalISO(dateInput.value, 1);
	const today = todayLocalISO();
	if (!next || next > today) return false;
	dateInput.value = next;
	syncDayNavButtons();
	syncUrlState();
	void loadTimeline();
	return true;
});
todayBtn.addEventListener("click", () => {
	pendingPeriodNav = null;
	stopPeriodHold();
	const today = todayLocalISO();
	if (dateInput.value === today) return;
	dateInput.value = today;
	syncDayNavButtons();
	syncUrlState();
	void loadTimeline();
});
dateInput.addEventListener("change", () => {
	pendingPeriodNav = null;
	syncDayNavButtons();
	syncUrlState();
	void loadTimeline();
});
rangeSelect.addEventListener("change", () => {
	pendingPeriodNav = null;
	writePref(PREF_RANGE_DAYS, rangeSelect.value);
	syncUrlState();
	void loadTimeline();
});
bucketSelect.addEventListener("change", () => {
	pendingPeriodNav = null;
	writePref(PREF_BUCKET_MINUTES, bucketSelect.value);
	syncUrlState();
	void loadTimeline();
});
saveProfileBtn.addEventListener("click", () => {
	void saveProfile();
});
generateTokenBtn.addEventListener("click", () => {
	void generatePairingToken();
});
generateUnlockBtn.addEventListener("click", () => {
	void generateUnlockQr();
});
function syncUrlState(push = false): void {
	const nextUrl = buildDashboardUrl(window.location.pathname, {
		view: settingsView.hidden ? "dashboard" : "settings",
		target: serializeDashboardSelection(currentSelection) || pendingUrlTarget,
		date: dateInput.value,
		days: rangeSelect.value,
		bucket: bucketSelect.value,
		layout: timelineLayout,
	});
	const curUrl = `${window.location.pathname}${window.location.search}${window.location.hash}`;
	if (nextUrl === curUrl) {
		return;
	}
	try {
		if (push) {
			window.history.pushState(null, "", nextUrl);
		} else {
			window.history.replaceState(null, "", nextUrl);
		}
	} catch {
		// Ignore history errors in restricted browser contexts.
	}
}

function setTimelineLayout(next: "device" | "combined"): void {
	if (timelineLayout === next) return;
	timelineLayout = next;
	syncUrlState(false);
	if (lastSummaryData) {
		renderSummary(lastSummaryData);
	}
}

timelineLayoutByDeviceBtn?.addEventListener("click", () => {
	setTimelineLayout("device");
});
timelineLayoutCombinedBtn?.addEventListener("click", () => {
	setTimelineLayout("combined");
});
dashboardView.addEventListener("click", (ev: MouseEvent) => {
	const target = ev.target as HTMLElement | null;
	const btn = target?.closest<HTMLElement>("[data-jump-device]");
	const devId = btn?.dataset.jumpDevice;
	if (devId) {
		jumpToSingleDevice(devId);
	}
});

function applyUrlStateFromLocation(): void {
	const state = parseDashboardUrlState(
		window.location.search,
		window.location.hash,
		todayLocalISO(),
		allowedBucketValues,
	);
	setActiveView(state.view, false);

	let timelineDirty = false;
	if (state.layout !== timelineLayout) {
		timelineLayout = state.layout;
		if (lastSummaryData) {
			renderSummary(lastSummaryData);
		}
	}
	if (state.date && state.date !== dateInput.value) {
		dateInput.value = state.date;
		syncDayNavButtons();
		timelineDirty = true;
	}
	if (state.days && state.days !== rangeSelect.value) {
		rangeSelect.value = state.days;
		timelineDirty = true;
	}
	if (state.bucket && state.bucket !== bucketSelect.value) {
		bucketSelect.value = state.bucket;
		timelineDirty = true;
	}
	if (state.target) {
		const curSerialized = serializeDashboardSelection(currentSelection);
		if (state.target !== curSerialized) {
			currentSelection = parseSelection(state.target);
			syncDeviceSelectCustomOption();
			renderMultiDevicePicker();
			renderHealthForSelection(currentSelection);
			timelineDirty = true;
		}
	}
	if (timelineDirty) {
		pendingPeriodNav = null;
		void loadTimeline();
	}
}

function setActiveView(view: "dashboard" | "settings", syncUrl = true): void {
	const isSettings = view === "settings";
	dashboardView.hidden = isSettings;
	dashboardControls.hidden = isSettings;
	settingsView.hidden = !isSettings;
	settingsBtn.classList.toggle("active", isSettings);
	settingsBtn.setAttribute("aria-pressed", isSettings ? "true" : "false");
	settingsBtn.setAttribute(
		"aria-label",
		isSettings ? "Close settings" : "Open settings",
	);
	if (syncUrl) {
		syncUrlState(true);
	}
}

let currentTheme: "light" | "dark" = "dark";

function applyTheme(theme: "light" | "dark", persistCookie: boolean): void {
	currentTheme = theme === "light" ? "light" : "dark";
	document.documentElement.dataset.theme = currentTheme;
	const isLight = currentTheme === "light";
	if (themeToggleBtn) {
		const label = isLight ? "Switch to dark mode" : "Switch to light mode";
		themeToggleBtn.setAttribute("aria-label", label);
		themeToggleBtn.setAttribute("title", label);
		themeToggleBtn.setAttribute("aria-pressed", isLight ? "true" : "false");
	}
	if (themeIconSun) themeIconSun.hidden = isLight;
	if (themeIconMoon) themeIconMoon.hidden = !isLight;
	if (themeDarkBtn) {
		themeDarkBtn.classList.toggle("active", !isLight);
		themeDarkBtn.setAttribute("aria-pressed", !isLight ? "true" : "false");
	}
	if (themeLightBtn) {
		themeLightBtn.classList.toggle("active", isLight);
		themeLightBtn.setAttribute("aria-pressed", isLight ? "true" : "false");
	}
	if (persistCookie) {
		// biome-ignore lint/suspicious/noDocumentCookie: buildThemeCookie formats a fixed safe cookie and works on plain HTTP and all browsers.
		document.cookie = buildThemeCookie(
			currentTheme,
			window.location.protocol === "https:",
		);
	}
}

const savedCookieTheme = parseThemeCookie(document.cookie);
applyTheme(savedCookieTheme || "dark", false);

themeToggleBtn?.addEventListener("click", () => {
	applyTheme(currentTheme === "light" ? "dark" : "light", true);
});
themeDarkBtn?.addEventListener("click", () => {
	applyTheme("dark", true);
});
themeLightBtn?.addEventListener("click", () => {
	applyTheme("light", true);
});

settingsBtn.addEventListener("click", () => {
	setActiveView(settingsView.hidden ? "settings" : "dashboard");
});
backToDashboardBtn.addEventListener("click", () => {
	setActiveView("dashboard");
});
window.addEventListener("popstate", () => {
	applyUrlStateFromLocation();
});
window.addEventListener("hashchange", () => {
	applyUrlStateFromLocation();
});
window.addEventListener("keydown", (e: KeyboardEvent) => {
	if (e.key === "Escape" && !settingsView.hidden) {
		const tag = (document.activeElement?.tagName ?? "").toLowerCase();
		if (tag !== "input" && tag !== "textarea" && tag !== "select") {
			setActiveView("dashboard");
		}
	}
});
setActiveView(initialUrlState.view, false);
syncUrlState(false);

interface DashboardAndroidDownload {
	version: string;
	filename: string;
	size_bytes: number;
	sha256: string;
	download_url: string;
}

interface DashboardClientArtifact {
	name: string;
	filename: string;
	size_bytes: number;
	sha256: string;
	download_url: string;
}

interface DashboardClientRelease {
	version: string;
	target: string;
	artifacts: DashboardClientArtifact[];
}

interface DashboardDownloadsResponse {
	android?: DashboardAndroidDownload;
	clients?: DashboardClientRelease[];
}

function formatBytes(bytes: number): string {
	if (bytes < 1024) return `${bytes} B`;
	const kb = bytes / 1024;
	if (kb < 1024) return `${kb.toFixed(1)} KB`;
	return `${(kb / 1024).toFixed(1)} MB`;
}

function formatTargetLabel(target: string): string {
	switch (target) {
		case "linux-amd64":
			return "Linux (amd64)";
		case "linux-arm64":
			return "Linux (arm64)";
		case "windows-amd64":
			return "Windows (amd64)";
		case "windows-arm64":
			return "Windows (arm64)";
		default:
			return target;
	}
}

async function loadClientDownloads(): Promise<void> {
	if (!clientDownloadsWrap) return;
	try {
		const res = await fetch("/api/v1/downloads");
		if (!res.ok) {
			clientDownloadsWrap.innerHTML = `<div class="empty">Unable to load client downloads (HTTP ${res.status}).</div>`;
			return;
		}
		const data = (await res.json()) as DashboardDownloadsResponse;
		const rows: string[] = [];

		if (data.android) {
			const a = data.android;
			rows.push(
				`<tr>` +
					`<td>Android (APK)</td>` +
					`<td><a class="download-link" href="${escapeHtml(a.download_url)}" download="${escapeHtml(a.filename)}">${escapeHtml(a.filename)}</a>` +
					`<span class="sha-short" title="SHA-256: ${escapeHtml(a.sha256)}">sha256: ${escapeHtml(a.sha256.slice(0, 16))}…</span></td>` +
					`<td class="mono">${escapeHtml(a.version)}</td>` +
					`<td class="col-dur">${escapeHtml(formatBytes(a.size_bytes))}</td>` +
					`</tr>`,
			);
		}

		for (const rel of data.clients ?? []) {
			const label = formatTargetLabel(rel.target);
			for (const art of rel.artifacts ?? []) {
				rows.push(
					`<tr>` +
						`<td>${escapeHtml(label)}</td>` +
						`<td><a class="download-link" href="${escapeHtml(art.download_url)}" download="${escapeHtml(art.filename)}">${escapeHtml(art.filename)}</a>` +
						`<span class="sha-short" title="SHA-256: ${escapeHtml(art.sha256)}">sha256: ${escapeHtml(art.sha256.slice(0, 16))}…</span></td>` +
						`<td class="mono">${escapeHtml(rel.version)}</td>` +
						`<td class="col-dur">${escapeHtml(formatBytes(art.size_bytes))}</td>` +
						`</tr>`,
				);
			}
		}

		if (rows.length === 0) {
			clientDownloadsWrap.innerHTML = `<div class="empty">No client downloads are configured on this server.</div>`;
			return;
		}

		clientDownloadsWrap.innerHTML =
			`<table><thead><tr><th>Platform</th><th>File</th><th>Version</th><th class="col-dur">Size</th></tr></thead>` +
			`<tbody>${rows.join("")}</tbody></table>`;
	} catch {
		clientDownloadsWrap.innerHTML = `<div class="empty">Unable to load client downloads.</div>`;
	}
}

async function loadServerVersion(): Promise<void> {
	try {
		const res = await fetch("/api/v1/version");
		if (!res.ok) return;
		const data = (await res.json()) as {
			version?: string;
			client_versions?: Record<string, string>;
		};
		const ver = (data.version ?? "").trim();
		if (data.client_versions && typeof data.client_versions === "object") {
			clientVersionsCache = { ...data.client_versions };
		}
		if (ver) {
			serverVersionCache = ver;
			if (serverVersionEl) {
				serverVersionEl.textContent = formatVersionDisplay(ver);
			}
			renderHealthForSelection(currentSelection);
			renderProfileManager();
		}
	} catch {
		// Ignore version fetch errors so the dashboard stays usable.
	}
}

refreshBtn.addEventListener("click", () => {
	void refreshDashboard();
});

void loadServerVersion();
void loadClientDownloads();
void refreshDashboard();
