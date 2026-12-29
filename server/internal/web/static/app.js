"use strict";
function requireElement(id) {
    const el = document.getElementById(id);
    if (!el) {
        throw new Error(`Missing required dashboard element: #${id}`);
    }
    return el;
}
const deviceSelect = requireElement("deviceSelect");
const multiDevicePicker = requireElement("multiDevicePicker");
const multiDeviceBtn = requireElement("multiDeviceBtn");
const multiDeviceMenu = requireElement("multiDeviceMenu");
const multiDeviceList = requireElement("multiDeviceList");
const multiDeviceClearBtn = requireElement("multiDeviceClearBtn");
const prevDayBtn = requireElement("prevDayBtn");
const dateInput = requireElement("dateInput");
const nextDayBtn = requireElement("nextDayBtn");
const todayBtn = requireElement("todayBtn");
const rangeSelect = requireElement("rangeSelect");
const bucketSelect = requireElement("bucketSelect");
const autoRefreshSelect = document.getElementById("autoRefreshSelect");
const refreshBtn = requireElement("refreshBtn");
const themeToggleBtn = document.getElementById("themeToggleBtn");
const themeIconSun = document.getElementById("themeIconSun");
const themeIconMoon = document.getElementById("themeIconMoon");
const themeDarkBtn = document.getElementById("themeDarkBtn");
const themeLightBtn = document.getElementById("themeLightBtn");
const settingsBtn = requireElement("settingsBtn");
const backToDashboardBtn = requireElement("backToDashboardBtn");
const dashboardControls = requireElement("dashboardControls");
const dashboardView = requireElement("dashboardView");
const settingsView = requireElement("settingsView");
const errorBanner = requireElement("errorBanner");
const profileIdInput = requireElement("profileIdInput");
const profileNameInput = requireElement("profileNameInput");
const saveProfileBtn = requireElement("saveProfileBtn");
const pairIngestUrlInput = document.getElementById("pairIngestUrlInput");
const pairDeviceIdInput = requireElement("pairDeviceIdInput");
const pairDeviceLabelInput = document.getElementById("pairDeviceLabelInput");
const pairIntervalInput = document.getElementById("pairIntervalInput");
const pairWifiOnlyInput = document.getElementById("pairWifiOnlyInput");
const generateTokenBtn = requireElement("generateTokenBtn");
const generateUnlockBtn = requireElement("generateUnlockBtn");
const pairingTokenBox = requireElement("pairingTokenBox");
const serverVersionEl = document.getElementById("serverVersion");
const clientDownloadsWrap = document.getElementById("clientDownloadsWrap");
function requireHelpers() {
    if (!window.PhoneMonHelpers) {
        throw new Error("Missing required PhoneMonHelpers module");
    }
    return window.PhoneMonHelpers;
}
const H = requireHelpers();
const { classifyReportFreshness, formatLastSeenText, isDesktopInactiveHeartbeat, minReportIntervalForDevice, resolveDeviceVersion, formatDeviceModelInfo, formatKpiBreakdownHtml, resolveExpectedDeviceVersion, classifyDeviceVersion, buildCombinedHealthRollup, isEmptyFutureBucket, canStepForwardPeriod, findContiguousBucketIndex, findLastNonFutureBucketIndex, toggleTimelineLock, getHoldRepeatTiming, escapeHtml, formatPairingTokenHtml, fmtDuration, fmtIsoDateTime, parseLocalDayRange, shiftLocalISO, validateAutoRefreshMinutes, shouldPersistPairIngestUrl, mergeMediaSessionsForDisplay, mergePipSessionsForDisplay, aggregatePipTotalsForDisplay, summarizeMediaSessionTotals, summarizeMediaSessionTotalsByApp, partitionAppTotals, parseDashboardSelection, serializeDashboardSelection, buildTimelineQueryParams, parseDashboardUrlState, buildDashboardUrl, parseThemeCookie, buildThemeCookie, } = H;
const timelineLayoutToggle = document.getElementById("timelineLayoutToggle");
const timelineLayoutByDeviceBtn = document.getElementById("timelineLayoutByDevice");
const timelineLayoutCombinedBtn = document.getElementById("timelineLayoutCombined");
let devicesCache = [];
let profilesCache = [];
let tamperCache = [];
let tamperError = "";
let serverVersionCache = "";
let clientVersionsCache = {};
let currentSelection = null;
let pendingUrlTarget = "";
let timelineLayout = "device";
let lastSummaryData = null;
let healthDetailsExpanded = false;
let directoryReqId = 0;
let timelineAbort = null;
let autoRefreshTimer = null;
let pendingPeriodNav = null;
let activePeriodStepFn = null;
let activePeriodHold = null;
function prefersReducedMotion() {
    return Boolean(window.matchMedia?.("(prefers-reduced-motion: reduce)").matches);
}
function stopPeriodHold() {
    if (!activePeriodHold)
        return;
    if (activePeriodHold.delayTimer !== null) {
        window.clearTimeout(activePeriodHold.delayTimer);
    }
    if (activePeriodHold.intervalTimer !== null) {
        window.clearInterval(activePeriodHold.intervalTimer);
    }
    activePeriodHold = null;
}
function schedulePeriodHoldInterval() {
    if (!activePeriodHold)
        return;
    const timing = getHoldRepeatTiming("period", prefersReducedMotion());
    activePeriodHold.intervalTimer = window.setInterval(() => {
        if (!activePeriodHold ||
            activePeriodHold.waitingForLoad ||
            !activePeriodStepFn) {
            return;
        }
        const outcome = activePeriodStepFn(activePeriodHold.dir);
        if (outcome === "stopped") {
            stopPeriodHold();
        }
        else if (outcome === "loading") {
            activePeriodHold.waitingForLoad = true;
        }
    }, timing.repeatIntervalMs);
}
function startPeriodHold(dir, viaKeyboard) {
    stopPeriodHold();
    if (!activePeriodStepFn)
        return;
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
        if (!activePeriodHold)
            return;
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
window.addEventListener("keyup", (ev) => {
    if (activePeriodHold?.viaKeyboard && (ev.key === "Enter" || ev.key === " ")) {
        stopPeriodHold();
    }
});
function bindDayHoldButton(button, stepFn) {
    let delayTimer = null;
    let intervalTimer = null;
    let suppressNextClick = false;
    let keyboardHeld = false;
    const stop = () => {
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
    const start = () => {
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
    button.addEventListener("pointerdown", (ev) => {
        if (ev.pointerType === "mouse" && ev.button !== 0)
            return;
        if (button.disabled)
            return;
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
    button.addEventListener("keydown", (ev) => {
        if (ev.key !== "Enter" && ev.key !== " ")
            return;
        ev.preventDefault();
        if (ev.repeat || keyboardHeld)
            return;
        keyboardHeld = true;
        start();
    });
    button.addEventListener("keyup", (ev) => {
        if (ev.key === "Enter" || ev.key === " ") {
            stop();
        }
    });
    button.addEventListener("blur", stop);
    window.addEventListener("pointerup", stop);
    window.addEventListener("pointercancel", stop);
    window.addEventListener("blur", stop);
}
const DEFAULT_BUCKET_DETAIL = "Select a time block to inspect apps for that window.";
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
function readPref(key) {
    try {
        return (localStorage.getItem(key) ?? "").trim();
    }
    catch {
        // Ignore storage errors in restricted browsers.
        return "";
    }
}
function writePref(key, value) {
    try {
        localStorage.setItem(key, value);
    }
    catch {
        // Ignore storage errors in restricted browsers.
    }
}
function removePref(key) {
    try {
        localStorage.removeItem(key);
    }
    catch {
        // Ignore storage errors in restricted browsers.
    }
}
function defaultIngestUrl() {
    return window.location.host
        ? `https://${window.location.host}/ingest/v1`
        : "";
}
function persistPairIngestUrl(rawUrl) {
    const toStore = shouldPersistPairIngestUrl(rawUrl, defaultIngestUrl());
    if (toStore === null) {
        removePref(PREF_PAIR_INGEST_URL);
        return;
    }
    writePref(PREF_PAIR_INGEST_URL, toStore);
}
function pad(n) {
    return String(n).padStart(2, "0");
}
function todayLocalISO() {
    const d = new Date();
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}
function fmtClock(ms) {
    const d = new Date(ms);
    return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}
function fmtShortDate(ms) {
    const d = new Date(ms);
    return d.toLocaleDateString(undefined, { month: "short", day: "numeric" });
}
function fmtDateTime(ms, includeDate) {
    return includeDate ? `${fmtShortDate(ms)} ${fmtClock(ms)}` : fmtClock(ms);
}
function syncDayNavButtons() {
    const today = todayLocalISO();
    dateInput.max = today;
    const atOrPastToday = !dateInput.value || dateInput.value >= today;
    nextDayBtn.disabled = atOrPastToday;
    nextDayBtn.title = atOrPastToday ? "Already on today" : "Next day";
    todayBtn.disabled = dateInput.value === today;
    todayBtn.title =
        dateInput.value === today ? "Already on today" : "Jump to today";
}
function showError(msg) {
    errorBanner.textContent = msg;
    errorBanner.hidden = false;
}
// Keep an active tamper error visible until loadDirectory clears it.
function syncErrorBanner() {
    if (tamperError) {
        showError(tamperError);
        return;
    }
    errorBanner.textContent = "";
    errorBanner.hidden = true;
}
function parseSelection(val) {
    return parseDashboardSelection(val);
}
function setMultiDeviceMenuOpen(open) {
    multiDeviceMenu.hidden = !open;
    multiDeviceBtn.setAttribute("aria-expanded", open ? "true" : "false");
}
function syncMultiDeviceButton() {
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
    }
    else {
        multiDeviceBtn.classList.remove("active");
        multiDeviceBtn.textContent = "Multi-device";
        multiDeviceBtn.title = "Select multiple devices to view combined activity";
    }
}
function syncDeviceSelectCustomOption() {
    const existing = deviceSelect.querySelector('option[data-custom-multi="1"]');
    if (currentSelection?.kind === "devices") {
        const val = serializeDashboardSelection(currentSelection);
        const label = `Selected devices (${currentSelection.ids.length})`;
        if (existing) {
            existing.value = val;
            existing.textContent = label;
        }
        else {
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
        if (Array.from(deviceSelect.options).some((opt) => opt.value === serialized)) {
            deviceSelect.value = serialized;
        }
    }
}
function renderMultiDevicePicker() {
    multiDeviceList.innerHTML = "";
    const checkedIds = new Set();
    if (currentSelection?.kind === "devices") {
        for (const id of currentSelection.ids) {
            checkedIds.add(id);
        }
    }
    else if (currentSelection?.kind === "device") {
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
function handleMultiDeviceCheckboxChange() {
    const checked = Array.from(multiDeviceList.querySelectorAll('input[type="checkbox"]:checked')).map((cb) => cb.value);
    multiDeviceClearBtn.disabled = checked.length === 0;
    pendingPeriodNav = null;
    if (checked.length >= 2) {
        currentSelection = { kind: "devices", ids: checked };
    }
    else if (checked.length === 1 && checked[0] !== undefined) {
        currentSelection = { kind: "device", id: checked[0] };
    }
    else {
        currentSelection = null;
    }
    if (currentSelection) {
        writePref(PREF_SELECTED_TARGET, serializeDashboardSelection(currentSelection));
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
async function parseErrorBody(res) {
    try {
        return (await res.json());
    }
    catch {
        // Non-JSON error bodies fall back to HTTP status text.
        return {};
    }
}
async function loadDirectory() {
    const reqId = ++directoryReqId;
    try {
        const [devRes, profRes, tamperRes] = await Promise.all([
            fetch("/api/v1/devices"),
            fetch("/api/v1/profiles"),
            fetch("/api/v1/tamper?limit=500"),
        ]);
        if (reqId !== directoryReqId)
            return;
        if (!devRes.ok) {
            showError(`The dashboard failed to load devices (HTTP ${devRes.status}).`);
            return;
        }
        if (!profRes.ok) {
            showError(`The dashboard failed to load profiles (HTTP ${profRes.status}).`);
            return;
        }
        const devData = (await devRes.json());
        if (reqId !== directoryReqId)
            return;
        const profData = (await profRes.json());
        if (reqId !== directoryReqId)
            return;
        let tamperData = { events: [] };
        if (tamperRes.ok) {
            tamperData = (await tamperRes.json());
            if (reqId !== directoryReqId)
                return;
            tamperError = "";
        }
        else {
            tamperError = `The dashboard failed to load tamper alerts (HTTP ${tamperRes.status}).`;
        }
        syncErrorBanner();
        devicesCache = devData.devices ?? [];
        profilesCache = profData.profiles ?? [];
        tamperCache = tamperData.events ?? [];
        const prev = pendingUrlTarget ||
            serializeDashboardSelection(currentSelection) ||
            deviceSelect.value ||
            readPref(PREF_SELECTED_TARGET);
        pendingUrlTarget = "";
        deviceSelect.innerHTML = "";
        const validValues = new Set();
        const validDeviceIds = new Set();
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
        }
        else {
            const parsedPrev = parseSelection(prev);
            if (parsedPrev?.kind === "devices") {
                const surviving = parsedPrev.ids.filter((id) => validDeviceIds.has(id));
                if (surviving.length >= 2) {
                    currentSelection = { kind: "devices", ids: surviving };
                }
                else if (surviving.length === 1 && surviving[0] !== undefined) {
                    currentSelection = { kind: "device", id: surviving[0] };
                }
                else {
                    currentSelection = parseSelection(deviceSelect.value);
                }
            }
            else if (prev && validValues.has(prev)) {
                currentSelection = parsedPrev;
            }
            else {
                currentSelection = parseSelection(deviceSelect.value);
            }
            syncDeviceSelectCustomOption();
            renderMultiDevicePicker();
            renderHealthForSelection(currentSelection);
            syncUrlState();
        }
        renderProfileManager();
        renderPairingAndTamper();
    }
    catch {
        if (reqId !== directoryReqId)
            return;
        showError("The dashboard failed to load devices and profiles. Check the server connection.");
    }
}
function formatVersionDisplay(ver) {
    return /^[vV]\d/.test(ver) ? ver : `v${ver}`;
}
function renderDeviceVersionBadgeHtml(deviceVersion, serverVersion, compact) {
    const ver = deviceVersion.trim();
    if (!ver)
        return "";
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
function renderSingleDeviceBadgesHtml(dev) {
    const hb = dev.latest_heartbeat;
    const isDesktop = hb?.device_class === "desktop" ||
        hb?.platform === "linux" ||
        hb?.platform === "windows";
    const isCleanInactive = isDesktopInactiveHeartbeat(hb);
    const isIrregular = Boolean(dev.irregular_checkins);
    const freshness = isCleanInactive || isIrregular
        ? "ok"
        : classifyReportFreshness(dev.last_seen_ms, hb?.report_interval_minutes || dev.report_interval_minutes || 15);
    const seenText = formatLastSeenText(dev.last_seen_ms);
    const permPill = (ok, label) => {
        const cls = !ok ? "warn" : freshness === "warn" ? "stale" : "ok";
        const title = ok && freshness === "warn" ? ' title="Status may be out of date"' : "";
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
    }
    else {
        html += '<span class="pill warn">Unpaired</span>';
    }
    const devVersion = resolveDeviceVersion(dev);
    if (devVersion) {
        const expectedVer = resolveExpectedDeviceVersion(dev, serverVersionCache, clientVersionsCache);
        html += renderDeviceVersionBadgeHtml(devVersion, expectedVer, false);
    }
    if (hb) {
        if (isDesktop) {
            html += permPill(hb.usage_access_granted, "Session");
            html += permPill(hb.notification_access_granted, "Media");
            html += permPill(hb.accessibility_enabled, "Window Tracker");
            html += permPill(hb.battery_opt_ignored, "Watchdog");
        }
        else {
            html += permPill(hb.usage_access_granted, "Usage");
            html += permPill(hb.notification_access_granted, "Notifications");
            html += permPill(hb.accessibility_enabled, "Accessibility/PiP");
            html += permPill(hb.battery_opt_ignored, "No Battery Opt");
        }
    }
    return html;
}
function renderCombinedHealthBar(container, headerHtml, devs) {
    const sortedDevs = devs.slice().sort((a, b) => {
        const na = (a.device_label || a.device_id).toLowerCase();
        const nb = (b.device_label || b.device_id).toLowerCase();
        if (na !== nb)
            return na < nb ? -1 : 1;
        return a.device_id < b.device_id ? -1 : a.device_id > b.device_id ? 1 : 0;
    });
    const rollup = buildCombinedHealthRollup(sortedDevs, Date.now(), serverVersionCache, clientVersionsCache);
    let summaryHtml = headerHtml;
    if (rollup.issues.length === 0) {
        const okLabel = rollup.totalDevices === 1
            ? "Healthy"
            : `All ${rollup.totalDevices} devices healthy`;
        summaryHtml += ` <span class="pill ok">${okLabel}</span>`;
    }
    else {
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
    toggleBtn.setAttribute("aria-expanded", healthDetailsExpanded ? "true" : "false");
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
        toggleBtn.setAttribute("aria-expanded", healthDetailsExpanded ? "true" : "false");
        toggleBtn.textContent = healthDetailsExpanded
            ? `Hide devices (${sortedDevs.length}) ▴`
            : `Show devices (${sortedDevs.length}) ▾`;
    });
    container.append(summaryRow, detailsWrap);
}
function renderHealthForSelection(sel) {
    const el = requireElement("healthBar");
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
        renderCombinedHealthBar(el, `<strong>Profile:</strong> ${escapeHtml(prof.display_name)} (${devs.length} devices)`, devs);
        return;
    }
    if (sel.kind === "devices") {
        const byId = new Map();
        for (const d of devicesCache) {
            byId.set(d.device_id, d);
        }
        const devs = sel.ids
            .map((id) => byId.get(id))
            .filter((d) => Boolean(d));
        if (devs.length === 0) {
            el.textContent = "Selected devices do not exist.";
            return;
        }
        const names = devs.map((d) => d.device_label || d.device_id);
        const summaryNames = names.length <= 3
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
function renderProfileManager() {
    const profWrap = requireElement("profileListWrap");
    if (profilesCache.length === 0) {
        profWrap.innerHTML =
            '<div class="empty">Create a profile to group multiple devices.</div>';
    }
    else {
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
    const devWrap = requireElement("deviceAssignWrap");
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
        const platformRaw = (d.platform ||
            d.latest_heartbeat?.platform ||
            "").toLowerCase();
        const platformBadge = platformRaw === "android"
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
            const expectedVer = resolveExpectedDeviceVersion(d, serverVersionCache, clientVersionsCache);
            tdVer.innerHTML = renderDeviceVersionBadgeHtml(ver, expectedVer, true);
        }
        else {
            tdVer.innerHTML = '<span class="section-hint">—</span>';
        }
        const tdModel = document.createElement("td");
        const modelInfo = formatDeviceModelInfo(d.latest_heartbeat);
        if (modelInfo) {
            tdModel.className = "mono";
            tdModel.textContent = modelInfo;
        }
        else {
            tdModel.innerHTML = '<span class="section-hint">—</span>';
        }
        const tdCert = document.createElement("td");
        const certCn = (d.client_cert_cn ?? "").trim();
        if (certCn) {
            tdCert.className = "mono";
            tdCert.textContent = certCn;
        }
        else {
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
        const configuredInterval = d.report_interval_minutes && d.report_interval_minutes > 0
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
        ivInput.setAttribute("aria-label", `Report interval in minutes for ${d.device_id}`);
        const ivUnit = document.createElement("span");
        ivUnit.className = "interval-unit";
        ivUnit.textContent = "min";
        const ivSaveBtn = document.createElement("button");
        ivSaveBtn.type = "button";
        ivSaveBtn.className = "btn-interval-save";
        ivSaveBtn.textContent = "Save";
        const submitInterval = () => {
            const parsed = parseInt(ivInput.value.trim(), 10);
            void setDeviceReportInterval(d.device_id, parsed, minInterval);
        };
        ivSaveBtn.addEventListener("click", submitInterval);
        ivInput.addEventListener("keydown", (ev) => {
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
        if (d.report_interval_minutes &&
            d.report_interval_minutes > 0 &&
            reportedInterval &&
            reportedInterval !== d.report_interval_minutes) {
            ivMeta.textContent = `Device at ${reportedInterval}m (updates on next sync)`;
        }
        else {
            ivMeta.textContent = `Min ${minInterval}m`;
        }
        tdInterval.appendChild(ivMeta);
        const tdMode = document.createElement("td");
        const modeSel = document.createElement("select");
        modeSel.setAttribute("aria-label", `Check-in expectation for ${d.device_id}`);
        const regOpt = document.createElement("option");
        regOpt.value = "regular";
        regOpt.textContent = "Regular (default)";
        const irrOpt = document.createElement("option");
        irrOpt.value = "irregular";
        irrOpt.textContent = "Irregular (occasional)";
        modeSel.append(regOpt, irrOpt);
        modeSel.value = d.irregular_checkins ? "irregular" : "regular";
        modeSel.addEventListener("change", () => {
            void setDeviceIrregularCheckins(d.device_id, modeSel.value === "irregular");
        });
        tdMode.appendChild(modeSel);
        tr.append(tdDev, tdVer, tdModel, tdCert, tdSel, tdInterval, tdMode);
        tbody.appendChild(tr);
    }
    table.appendChild(tbody);
    devWrap.innerHTML = "";
    devWrap.appendChild(table);
}
function renderPairingAndTamper() {
    const keysWrap = requireElement("pairedKeysWrap");
    if (devicesCache.length === 0) {
        keysWrap.innerHTML = '<div class="empty">No devices registered yet.</div>';
    }
    else {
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
        }
        else {
            tamperBadge.textContent = "";
            tamperBadge.hidden = true;
        }
    }
    const tamperWrap = requireElement("tamperEventsWrap");
    if (tamperError) {
        tamperWrap.innerHTML = `<div class="empty">${escapeHtml(tamperError)}</div>`;
        return;
    }
    if (tamperCache.length === 0) {
        tamperWrap.innerHTML =
            '<div class="empty">The server has recorded no security alerts.</div>';
        return;
    }
    const deviceLabelById = new Map();
    for (const d of devicesCache) {
        deviceLabelById.set(d.device_id, d.device_label || d.device_id);
    }
    renderTable("tamperEventsWrap", tamperCache, ["Time", "Device", "Event", "Details"], (ev) => {
        const label = deviceLabelById.get(ev.device_id);
        const deviceCell = label && label !== ev.device_id
            ? `<div class="app-title">${escapeHtml(label)}</div><div class="app-pkg">${escapeHtml(ev.device_id)}</div>`
            : `<span class="mono">${escapeHtml(ev.device_id || "unknown")}</span>`;
        return [
            fmtIsoDateTime(ev.timestamp_ms),
            deviceCell,
            `<span class="pill warn">${escapeHtml(ev.event_type)}</span>`,
            escapeHtml(ev.details || "No details recorded."),
        ];
    });
    if (tamperCache.length >= 500) {
        const notice = document.createElement("div");
        notice.className = "metric-sub";
        notice.textContent = "Showing the 500 most recent security alerts.";
        tamperWrap.appendChild(notice);
    }
}
async function generatePairingToken() {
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
    const interval = Number.isFinite(rawInterval) && rawInterval >= 1 && rawInterval <= 1440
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
            showError(errBody.error ||
                `The dashboard failed to generate a pairing token (HTTP ${res.status}).`);
            return;
        }
        const data = (await res.json());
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
            }
            catch {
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
            .filter((part) => part !== null)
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
        const copyBtn = document.getElementById("copyPairingTokenBtn");
        if (copyBtn) {
            copyBtn.addEventListener("click", () => {
                void copyTextToClipboard(data.pairing_token, copyBtn);
            });
        }
        pairingTokenBox.hidden = false;
    }
    catch {
        showError("The dashboard failed to generate a pairing token.");
    }
}
async function copyTextToClipboard(text, btn) {
    const origLabel = btn.dataset.origLabel || btn.textContent || "Copy token";
    btn.dataset.origLabel = origLabel;
    let copied = false;
    if (navigator.clipboard &&
        typeof navigator.clipboard.writeText === "function") {
        try {
            await navigator.clipboard.writeText(text);
            copied = true;
        }
        catch {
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
        }
        catch {
            copied = false;
        }
        document.body.removeChild(ta);
    }
    btn.textContent = copied ? "Copied!" : "Copy failed";
    window.setTimeout(() => {
        btn.textContent = origLabel;
    }, 2000);
}
async function generateUnlockQr(explicitDeviceId) {
    const deviceId = typeof explicitDeviceId === "string"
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
            showError(errBody.error ||
                `The dashboard failed to generate an unlock QR code (HTTP ${res.status}).`);
            return;
        }
        const data = (await res.json());
        syncErrorBanner();
        const exp = new Date(data.expires_at_ms).toLocaleTimeString();
        const scope = data.device_id
            ? `device ${escapeHtml(data.device_id)}`
            : "any paired device";
        let qrSvg = "";
        let qrWarning = "";
        if (window.PhoneMonQR) {
            try {
                qrSvg = window.PhoneMonQR.renderSvg(data.qr_uri, 212, "Settings unlock QR code");
            }
            catch {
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
    }
    catch {
        showError("The dashboard failed to generate an unlock QR code.");
    }
}
async function revokeDevicePairing(deviceId) {
    const confirmed = window.confirm(`Unpair device "${deviceId}"? The device must pair again to send signed reports.`);
    if (!confirmed) {
        return;
    }
    try {
        const res = await fetch(`/api/v1/devices/pairing?device_id=${encodeURIComponent(deviceId)}`, {
            method: "DELETE",
        });
        if (!res.ok) {
            showError(`The dashboard failed to unpair the device (HTTP ${res.status}).`);
            return;
        }
        syncErrorBanner();
        await loadDirectory();
    }
    catch {
        showError("The dashboard failed to unpair the device.");
    }
}
async function promptRenameDevice(deviceId, currentLabel) {
    const nextLabel = window.prompt(`Enter a new name for device ${deviceId}:`, currentLabel);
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
            showError(errBody.error ||
                `The dashboard failed to rename the device (HTTP ${res.status}).`);
            return;
        }
        syncErrorBanner();
        await loadDirectory();
    }
    catch {
        showError("The dashboard failed to rename the device.");
    }
}
async function confirmDeleteDevice(deviceId, label) {
    const confirmed = window.confirm(`Delete device "${label}" (${deviceId}) and all stored telemetry?`);
    if (!confirmed) {
        return;
    }
    try {
        const res = await fetch(`/api/v1/devices?device_id=${encodeURIComponent(deviceId)}`, {
            method: "DELETE",
        });
        if (!res.ok) {
            const errBody = await parseErrorBody(res);
            showError(errBody.error ||
                `The dashboard failed to delete the device (HTTP ${res.status}).`);
            return;
        }
        syncErrorBanner();
        await loadDirectory();
        await loadTimeline();
    }
    catch {
        showError("The dashboard failed to delete the device.");
    }
}
async function saveProfile() {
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
            showError(errBody.error ||
                `The dashboard failed to save the profile (HTTP ${res.status}).`);
            return;
        }
        profileIdInput.value = "";
        profileNameInput.value = "";
        syncErrorBanner();
        await loadDirectory();
        await loadTimeline();
    }
    catch {
        showError("The dashboard failed to save the profile.");
    }
}
async function deleteProfile(profileId) {
    const confirmed = window.confirm(`Delete profile "${profileId}"? Devices remain registered as unassigned.`);
    if (!confirmed) {
        return;
    }
    try {
        const res = await fetch(`/api/v1/profiles?profile_id=${encodeURIComponent(profileId)}`, {
            method: "DELETE",
        });
        if (!res.ok) {
            showError(`The dashboard failed to delete the profile (HTTP ${res.status}).`);
            return;
        }
        syncErrorBanner();
        await loadDirectory();
        await loadTimeline();
    }
    catch {
        showError("The dashboard failed to delete the profile.");
    }
}
async function assignDeviceProfile(deviceId, profileId) {
    try {
        const res = await fetch("/api/v1/devices/profile", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ device_id: deviceId, profile_id: profileId }),
        });
        if (!res.ok) {
            const errBody = await parseErrorBody(res);
            showError(errBody.error ||
                `The dashboard failed to assign the device (HTTP ${res.status}).`);
            return;
        }
        syncErrorBanner();
        await loadDirectory();
        await loadTimeline();
    }
    catch {
        showError("The dashboard failed to assign the device.");
    }
}
async function setDeviceIrregularCheckins(deviceId, irregular) {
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
            showError(errBody.error ||
                `The dashboard failed to update check-in expectations (HTTP ${res.status}).`);
            return;
        }
        syncErrorBanner();
        await loadDirectory();
        await loadTimeline();
    }
    catch {
        showError("The dashboard failed to update check-in expectations.");
    }
}
async function setDeviceReportInterval(deviceId, intervalMinutes, minInterval) {
    if (!Number.isInteger(intervalMinutes) ||
        intervalMinutes < minInterval ||
        intervalMinutes > 1440) {
        showError(`Report interval must be between ${minInterval} and 1440 minutes.`);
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
            showError(errBody.error ||
                `The dashboard failed to update the report interval (HTTP ${res.status}).`);
            return;
        }
        syncErrorBanner();
        await loadDirectory();
        await loadTimeline();
    }
    catch {
        showError("The dashboard failed to update the report interval.");
    }
}
async function loadTimeline() {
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
        if (timelineAbort !== controller)
            return;
        if (!res.ok) {
            showError(`The dashboard failed to load timeline data (HTTP ${res.status}).`);
            return;
        }
        const data = (await res.json());
        if (timelineAbort !== controller)
            return;
        syncErrorBanner();
        renderSummary(data);
    }
    catch (err) {
        if (timelineAbort !== controller || controller.signal.aborted) {
            return;
        }
        if (err instanceof DOMException && err.name === "AbortError") {
            return;
        }
        showError("The dashboard failed to load timeline data. Check the server connection.");
    }
}
function renderAxisLabels(axis, buckets, multiDay) {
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
        }
        else {
            const idx = Math.floor((i * buckets.length) / ticks);
            const bucket = buckets[idx];
            if (!bucket)
                continue;
            span.textContent = multiDay
                ? fmtShortDate(bucket.start_ms)
                : fmtClock(bucket.start_ms);
        }
        axis.appendChild(span);
    }
}
function deviceDisplayName(deviceId) {
    if (!deviceId)
        return "";
    const found = devicesCache.find((d) => d.device_id === deviceId);
    return found ? found.device_label || found.device_id : deviceId;
}
function renderDeviceChip(deviceId, suffix = "") {
    if (!deviceId)
        return '<span class="section-hint">—</span>';
    const label = deviceDisplayName(deviceId);
    const text = suffix ? `${label} ${suffix}` : label;
    return `<button type="button" class="device-chip" data-jump-device="${escapeHtml(deviceId)}" title="View ${escapeHtml(label)} only">${escapeHtml(text)}</button>`;
}
function jumpToSingleDevice(deviceId) {
    if (!deviceId)
        return;
    pendingPeriodNav = null;
    setMultiDeviceMenuOpen(false);
    currentSelection = { kind: "device", id: deviceId };
    writePref(PREF_SELECTED_TARGET, serializeDashboardSelection(currentSelection));
    syncDeviceSelectCustomOption();
    renderMultiDevicePicker();
    renderHealthForSelection(currentSelection);
    syncUrlState(true);
    void loadTimeline();
}
function syncTimelineLayoutButtons(isMultiDevice) {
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
function renderKpiBreakdown(elId, deviceTimelines, pickMs, showZero = false) {
    const el = document.getElementById(elId);
    if (!el)
        return;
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
function clearSummary() {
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
    requireElement("metricScreen").textContent = "--";
    requireElement("metricForeground").textContent = "--";
    requireElement("foregroundListTotal").textContent = "--";
    requireElement("metricPip").textContent = "--";
    requireElement("metricLocked").textContent = "--";
    requireElement("mediaTotalCombined").textContent = "--";
    requireElement("mediaTotalLocked").textContent = "--";
    requireElement("mediaTotalUnlocked").textContent = "--";
    const mediaAppTotalsEl = document.getElementById("mediaAppTotals");
    if (mediaAppTotalsEl) {
        mediaAppTotalsEl.hidden = true;
        mediaAppTotalsEl.innerHTML = "";
    }
    requireElement("metricHotspot").textContent = "--";
    requireElement("metricHealth").textContent = "--";
    requireElement("timeline").innerHTML = "";
    requireElement("axisLabels").innerHTML = "";
    requireElement("bucketDetail").textContent =
        DEFAULT_BUCKET_DETAIL;
    requireElement("appTableWrap").innerHTML = "";
    requireElement("pipTableWrap").innerHTML = "";
    requireElement("lockedTableWrap").innerHTML = "";
    requireElement("sessionListWrap").innerHTML = "";
    requireElement("mediaSessionsWrap").innerHTML = "";
    requireElement("hotspotTableWrap").innerHTML = "";
}
function renderSummary(data) {
    lastSummaryData = data;
    const deviceTimelines = data.device_timelines ?? [];
    const isMultiDevice = deviceTimelines.length > 1;
    syncTimelineLayoutButtons(isMultiDevice);
    requireElement("metricScreen").textContent = fmtDuration(data.total_screen_on_ms);
    renderKpiBreakdown("metricScreenSub", deviceTimelines, (dt) => dt.total_screen_on_ms, true);
    requireElement("metricForeground").textContent = fmtDuration(data.total_foreground_ms);
    renderKpiBreakdown("metricForegroundSub", deviceTimelines, (dt) => dt.total_foreground_ms);
    requireElement("foregroundListTotal").textContent = fmtDuration(data.total_foreground_ms);
    requireElement("metricPip").textContent = fmtDuration(data.total_pip_ms);
    renderKpiBreakdown("metricPipSub", deviceTimelines, (dt) => dt.total_pip_ms);
    requireElement("metricLocked").textContent = fmtDuration(data.total_locked_media_ms);
    renderKpiBreakdown("metricLockedSub", deviceTimelines, (dt) => dt.total_locked_media_ms);
    requireElement("metricHotspot").textContent = fmtDuration(data.total_hotspot_ms);
    renderKpiBreakdown("metricHotspotSub", deviceTimelines, (dt) => dt.total_hotspot_ms);
    const expectedCheckins = (data.total_server_checkins || 0) + (data.total_missed_checkins || 0);
    const tamperCount = data.total_tamper_events ?? 0;
    const tamperPill = tamperCount > 0
        ? ` <span class="pill warn">${tamperCount} ${tamperCount === 1 ? "tamper alert" : "tamper alerts"}</span>`
        : "";
    requireElement("metricHealth").innerHTML =
        `<div class="health-metric-row">` +
            `<span>${data.total_heartbeats || 0} <span class="health-heart" aria-label="heartbeats">♥</span></span>` +
            `<span>${data.total_server_checkins || 0} <span class="health-check" aria-label="check-ins">✓</span></span>` +
            tamperPill +
            `</div>` +
            `<div class="metric-sub">Expected: ${expectedCheckins}</div>`;
    const timeline = requireElement("timeline");
    const axis = requireElement("axisLabels");
    const detail = requireElement("bucketDetail");
    timeline.innerHTML = "";
    detail.textContent = DEFAULT_BUCKET_DETAIL;
    const buckets = data.buckets ?? [];
    const defaultBucketWidthMs = (data.bucket_minutes || 5) * 60 * 1000;
    const firstBucket = buckets[0];
    const lastBucket = buckets[buckets.length - 1];
    const multiDay = Boolean(firstBucket &&
        lastBucket &&
        lastBucket.end_ms - firstBucket.start_ms > 26 * 60 * 60 * 1000);
    const appLabels = new Map();
    const registerAppLabel = (pkg, label) => {
        if (!pkg)
            return;
        if (label && label !== pkg) {
            appLabels.set(pkg, label);
        }
        else if (!appLabels.has(pkg)) {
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
    const fmtDetailApp = (pkg, durMs) => {
        const label = appLabels.get(pkg) || pkg;
        return `<span class="detail-chip" title="${escapeHtml(pkg)}"><span class="detail-chip-name">${escapeHtml(label)}</span><span class="detail-chip-dur">${fmtDuration(durMs)}</span></span>`;
    };
    const barColsByIdx = buckets.map(() => []);
    let selectedIdx = -1;
    let lockedIdx = -1;
    const detailRefs = {
        prevBtn: null,
        nextBtn: null,
        headerMeta: null,
        body: null,
    };
    const setLockedBucket = (nextLockedIdx) => {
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
    const stepPeriod = (dir) => {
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
        if (!canStepForwardPeriod(buckets, selectedIdx, dateInput.value, todayLocalISO(), Date.now())) {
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
    const wirePeriodButton = (button, dir) => {
        let suppressNextClick = false;
        button.addEventListener("pointerdown", (ev) => {
            if (ev.pointerType === "mouse" && ev.button !== 0)
                return;
            if (button.disabled)
                return;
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
        button.addEventListener("keydown", (ev) => {
            if (ev.key !== "Enter" && ev.key !== " ")
                return;
            ev.preventDefault();
            if (ev.repeat || activePeriodHold?.viaKeyboard)
                return;
            startPeriodHold(dir, true);
        });
        button.addEventListener("blur", () => {
            if (activePeriodHold?.viaKeyboard) {
                stopPeriodHold();
            }
        });
    };
    const ensureDetailShell = () => {
        if (detailRefs.prevBtn &&
            detailRefs.nextBtn &&
            detailRefs.headerMeta &&
            detailRefs.body) {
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
    const selectBucket = (idx) => {
        const b = buckets[idx];
        if (!b)
            return;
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
        if (!headerMeta || !body || !nextBtn)
            return;
        const nowMs = Date.now();
        const isFuture = b.start_ms > nowMs;
        const st = b.status === "alive" || b.status === "degraded" || b.status === "inactive"
            ? b.status
            : "missing";
        const canGoNext = canStepForwardPeriod(buckets, idx, dateInput.value, todayLocalISO(), nowMs);
        nextBtn.disabled = !canGoNext;
        const lockedBadgeHtml = lockedIdx === idx
            ? '<button type="button" class="pill locked-pill" data-unlock-bucket="1" title="Click to unlock timeline selection">Locked &times;</button>'
            : "";
        if (isFuture && isEmptyFutureBucket(b, nowMs)) {
            headerMeta.innerHTML =
                `<span class="detail-time">${fmtDateTime(b.start_ms, multiDay)} – ${fmtClock(b.end_ms)}</span>` +
                    `<span class="pill future">Future period</span>` +
                    lockedBadgeHtml;
            body.innerHTML = `<div>This time period is in the future. No activity or heartbeat data exists yet.</div>`;
        }
        else {
            const sortBucketEntries = (entries) => Object.entries(entries ?? {}).sort((a, c) => {
                if (c[1] !== a[1])
                    return c[1] - a[1];
                const la = (appLabels.get(a[0]) || a[0]).toLowerCase();
                const lc = (appLabels.get(c[0]) || c[0]).toLowerCase();
                if (la !== lc)
                    return la < lc ? -1 : 1;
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
                .map((ev) => `<div class="detail-stacked-item"><span class="mono">${escapeHtml(ev.event_type)}</span>: ${escapeHtml(ev.details)}</div>`)
                .join("");
            const statusPillCls = st === "alive"
                ? "ok"
                : st === "degraded"
                    ? "warn"
                    : st === "inactive"
                        ? "future"
                        : "stale";
            const statusText = st === "alive"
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
                        if (!db)
                            return "";
                        const devApps = Object.entries(db.apps ?? {})
                            .sort((a, c) => c[1] - a[1])
                            .slice(0, 4)
                            .map(([pkg, ms]) => fmtDetailApp(pkg, ms))
                            .join("");
                        const devSt = db.status === "alive" ||
                            db.status === "degraded" ||
                            db.status === "inactive"
                            ? db.status
                            : "missing";
                        const devStCls = devSt === "alive"
                            ? "ok"
                            : devSt === "degraded"
                                ? "warn"
                                : devSt === "inactive"
                                    ? "future"
                                    : "stale";
                        const devMetrics = [];
                        if ((db.screen_on_ms || 0) > 0)
                            devMetrics.push(`Screen ${fmtDuration(db.screen_on_ms)}`);
                        if ((db.pip_ms || 0) > 0)
                            devMetrics.push(`PiP ${fmtDuration(db.pip_ms)}`);
                        if ((db.locked_media_ms || 0) > 0)
                            devMetrics.push(`Locked ${fmtDuration(db.locked_media_ms)}`);
                        if ((db.hotspot_ms || 0) > 0)
                            devMetrics.push(`Hotspot ${fmtDuration(db.hotspot_ms)}`);
                        const devTamper = (db.tamper_events ?? [])
                            .map((ev) => `<span class="pill warn">${escapeHtml(ev.event_type)}</span>`)
                            .join("");
                        return (`<div class="detail-device-row">` +
                            renderDeviceChip(dt.device_id) +
                            `<span class="pill ${devStCls}">${escapeHtml(devSt)}</span>` +
                            (devMetrics.length > 0
                                ? `<span>${devMetrics.join(" · ")}</span>`
                                : '<span class="section-hint">Idle</span>') +
                            (devApps
                                ? `<div class="detail-chip-list">${devApps}</div>`
                                : "") +
                            devTamper +
                            `</div>`);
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
        const unlockBtn = headerMeta.querySelector('[data-unlock-bucket="1"]');
        if (unlockBtn) {
            unlockBtn.addEventListener("click", () => {
                setLockedBucket(-1);
                if (selectedIdx >= 0) {
                    selectBucket(selectedIdx);
                }
            });
        }
    };
    const buildBucketColumn = (b, idx, deviceLabelPrefix = "") => {
        const col = document.createElement("div");
        col.className = "bar-col";
        col.setAttribute("tabindex", "0");
        col.setAttribute("role", "button");
        col.setAttribute("aria-pressed", "false");
        col.setAttribute("aria-label", `${deviceLabelPrefix ? `${deviceLabelPrefix}: ` : ""}${fmtDateTime(b.start_ms, multiDay)} to ${fmtClock(b.end_ms)}`);
        const bucketWidthMs = Math.max(1, b.end_ms - b.start_ms || defaultBucketWidthMs);
        const screenMs = Math.max(b.screen_on_ms || 0, b.foreground_ms || 0);
        const lockedPct = Math.min(100, ((b.locked_media_ms || 0) / bucketWidthMs) * 100);
        const pipPct = Math.min(100, ((b.pip_ms || 0) / bucketWidthMs) * 100);
        const screenPct = Math.min(100, (screenMs / bucketWidthMs) * 100);
        const hotspotPct = Math.min(100, ((b.hotspot_ms || 0) / bucketWidthMs) * 100);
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
        const st = b.status === "alive" || b.status === "degraded" || b.status === "inactive"
            ? b.status
            : "missing";
        const isEmptyFutureAtRender = isEmptyFutureBucket(b);
        statusStrip.className = `status-bar status-${isEmptyFutureAtRender ? "future" : st}`;
        col.appendChild(statusStrip);
        const toggleLockForBucket = () => {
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
        col.addEventListener("keydown", (ev) => {
            if (ev.key === "Enter" || ev.key === " ") {
                ev.preventDefault();
                toggleLockForBucket();
            }
            else if (ev.key === "Escape" && lockedIdx >= 0) {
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
    }
    else {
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
                    const btnToFocus = activePeriodHold.dir === "prev"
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
        }
        else {
            stopPeriodHold();
        }
    }
    else {
        stopPeriodHold();
    }
    renderAxisLabels(axis, buckets, multiDay);
    // Build per-device breakdown maps for totals tables when viewing multiple devices.
    const appByDev = new Map();
    const pipByDev = new Map();
    const lockedByDev = new Map();
    if (isMultiDevice) {
        for (const dt of deviceTimelines) {
            for (const a of dt.app_totals ?? []) {
                const list = appByDev.get(a.package_name) ?? [];
                list.push({ deviceId: dt.device_id, ms: a.duration_ms });
                appByDev.set(a.package_name, list);
            }
            const pipByPkgForDev = new Map();
            for (const p of dt.pip_totals ?? []) {
                pipByPkgForDev.set(p.pip_package, (pipByPkgForDev.get(p.pip_package) ?? 0) + p.duration_ms);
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
    const renderDevPills = (entries) => {
        if (!isMultiDevice || !entries || entries.length === 0)
            return "";
        const chips = entries
            .filter((e) => e.ms > 0)
            .map((e) => renderDeviceChip(e.deviceId, fmtDuration(e.ms)))
            .join("");
        return chips ? `<div class="device-sub-pills">${chips}</div>` : "";
    };
    renderAppTotalsTable("appTableWrap", data.app_totals, (pkg) => renderDevPills(appByDev.get(pkg)));
    const aggregatedPipTotals = aggregatePipTotalsForDisplay(data.pip_totals);
    renderTable("pipTableWrap", aggregatedPipTotals, ["PiP App", "Over App", "Duration"], (r) => {
        const underHtml = r.under_apps.length <= 1
            ? (() => {
                const only = r.under_apps[0];
                const title = only?.package_name || "Home / System";
                const label = only?.app_label || "Home / System";
                return `<div class="app-cell" title="${escapeHtml(title)}"><div class="app-title">${escapeHtml(label)}</div></div>`;
            })()
            : `<div class="pip-under-list">${r.under_apps
                .map((u) => `<div class="pip-under-row" title="${escapeHtml(u.package_name || "Home / System")}"><span class="pip-under-name">${escapeHtml(u.app_label)}</span><span class="pip-under-dur">${fmtDuration(u.duration_ms)}</span></div>`)
                .join("")}</div>`;
        return [
            `<div class="app-cell" title="${escapeHtml(r.pip_package)}"><div class="app-title">${escapeHtml(r.pip_app_label)}</div><div class="app-pkg">${escapeHtml(r.pip_package)}</div>${renderDevPills(pipByDev.get(r.pip_package))}</div>`,
            underHtml,
            `<span class="col-dur">${fmtDuration(r.duration_ms)}</span>`,
        ];
    });
    renderTable("lockedTableWrap", data.locked_media_totals, ["Media App", "Output", "Duration"], (r) => [
        `<div class="app-cell" title="${escapeHtml(r.package_name)}"><div class="app-title">${escapeHtml(r.app_label)}</div><div class="app-pkg">${escapeHtml(r.package_name)}</div>${renderDevPills(lockedByDev.get(`${r.package_name}\u0000${r.audio_output}`))}</div>`,
        escapeHtml(r.audio_output),
        `<span class="col-dur">${fmtDuration(r.duration_ms)}</span>`,
    ]);
    const displayPip = mergePipSessionsForDisplay(data.pip_sessions ?? []).slice(0, 30);
    const displayMedia = mergeMediaSessionsForDisplay(data.media_sessions ?? data.locked_media_sessions ?? []);
    renderTable("sessionListWrap", displayPip, isMultiDevice
        ? ["Time", "Device", "Details", "Duration"]
        : ["Time", "Details", "Duration"], (s) => {
        const pipTitle = escapeHtml(s.pip_app_label || s.pip_package);
        const sourceBadge = s.sources.length > 0
            ? `<span class="pip-source-tag">${escapeHtml(s.sources.join(", "))}</span>`
            : "";
        const underHtml = s.under_apps.length <= 1
            ? (() => {
                const only = s.under_apps[0];
                const uPkg = only?.package_name || "Home / System";
                const uLabel = only?.app_label || "Home / System";
                return `<div class="pip-under-list"><div class="pip-under-row" title="${escapeHtml(uPkg)}"><span class="pip-under-name">over ${escapeHtml(uLabel)}</span></div></div>`;
            })()
            : `<div class="pip-under-list">${s.under_apps
                .map((u) => `<div class="pip-under-row" title="${escapeHtml(u.package_name || "Home / System")}"><span class="pip-under-name">${escapeHtml(u.app_label)}</span><span class="pip-under-dur">${fmtDuration(u.duration_ms)}</span></div>`)
                .join("")}</div>`;
        const detailsCell = `<div class="pip-session-details">` +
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
    });
    const rawMedia = data.media_sessions ?? data.locked_media_sessions ?? [];
    const mediaTotals = summarizeMediaSessionTotals(rawMedia, data.window_start_ms, data.window_end_ms);
    requireElement("mediaTotalCombined").textContent = fmtDuration(mediaTotals.combinedMs);
    requireElement("mediaTotalLocked").textContent = fmtDuration(mediaTotals.lockedMs);
    requireElement("mediaTotalUnlocked").textContent = fmtDuration(mediaTotals.unlockedMs);
    const mediaAppTotalsEl = document.getElementById("mediaAppTotals");
    if (mediaAppTotalsEl) {
        const appMediaTotals = summarizeMediaSessionTotalsByApp(rawMedia, data.window_start_ms, data.window_end_ms);
        if (appMediaTotals.length === 0) {
            mediaAppTotalsEl.hidden = true;
            mediaAppTotalsEl.innerHTML = "";
        }
        else {
            mediaAppTotalsEl.hidden = false;
            mediaAppTotalsEl.innerHTML = appMediaTotals
                .map((item) => {
                const breakdownParts = [];
                if (item.unlockedMs > 0)
                    breakdownParts.push(`Unlocked ${fmtDuration(item.unlockedMs)}`);
                if (item.lockedMs > 0)
                    breakdownParts.push(`Locked ${fmtDuration(item.lockedMs)}`);
                const titleText = breakdownParts.length > 0
                    ? `${item.package_name} (${breakdownParts.join(", ")})`
                    : item.package_name;
                return (`<div class="summary-badge" title="${escapeHtml(titleText)}">` +
                    `<span class="summary-badge-label">${escapeHtml(item.app_label)}</span>` +
                    `<span class="summary-badge-value">${fmtDuration(item.combinedMs)}</span>` +
                    `</div>`);
            })
                .join("");
        }
    }
    const allMedia = displayMedia.slice(0, 60);
    renderTable("mediaSessionsWrap", allMedia, isMultiDevice
        ? [
            "Time",
            "Device",
            "App",
            "Title / Artist",
            "State / Output",
            "Duration",
        ]
        : ["Time", "App", "Title / Artist", "State / Output", "Duration"], (s) => {
        const trackText = s.tracks.length > 0
            ? `<div class="media-track-list">${s.tracks.map((t) => `<div class="media-track-item">${escapeHtml(t)}</div>`).join("")}</div>`
            : '<span class="section-hint">—</span>';
        const statePills = s.screen_state === "mixed"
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
    });
    const hotspots = (data.hotspot_sessions ?? [])
        .slice()
        .sort((a, b) => b.start_ms - a.start_ms ||
        b.end_ms - a.end_ms ||
        a.id.localeCompare(b.id));
    renderTable("hotspotTableWrap", hotspots, isMultiDevice
        ? ["Time", "Device", "Source", "Duration"]
        : ["Time", "Source", "Duration"], (h) => isMultiDevice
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
        ]);
}
const FOREGROUND_MINOR_THRESHOLD_MS = 2 * 60 * 1000;
function renderAppTotalsTable(targetId, rows, renderExtra) {
    const wrap = requireElement(targetId);
    if (!rows || rows.length === 0) {
        wrap.innerHTML =
            '<div class="empty">No activity exists in this window.</div>';
        return;
    }
    const renderRowHtml = (r, rowClass = "", hiddenAttr = "") => {
        const label = escapeHtml(r.app_label || r.package_name);
        const pkg = escapeHtml(r.package_name);
        const extra = renderExtra ? renderExtra(r.package_name) : "";
        const clsAttr = rowClass ? ` class="${rowClass}"` : "";
        return (`<tr${clsAttr}${hiddenAttr}>` +
            `<td><div class="app-cell" title="${pkg}">` +
            `<div class="app-title">${label}</div>` +
            `<div class="app-pkg">${pkg}</div>` +
            extra +
            `</div></td>` +
            `<td class="col-dur">${fmtDuration(r.duration_ms)}</td>` +
            `</tr>`);
    };
    const { major, minor, minorTotalMs } = partitionAppTotals(rows, FOREGROUND_MINOR_THRESHOLD_MS);
    let tbodyHtml = major.map((r) => renderRowHtml(r)).join("");
    if (minor.length > 0) {
        const countLabel = minor.length === 1 ? "1 app" : `${minor.length} apps`;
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
        const toggleRow = wrap.querySelector(".app-minor-toggle-row");
        const toggleBtn = wrap.querySelector(".app-minor-toggle");
        const caret = wrap.querySelector(".app-minor-caret");
        const minorRows = wrap.querySelectorAll(".app-minor-row");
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
function renderTable(targetId, rows, headers, mapRow) {
    const wrap = requireElement(targetId);
    if (!rows || rows.length === 0) {
        wrap.innerHTML =
            '<div class="empty">No activity exists in this window.</div>';
        return;
    }
    const ths = headers.map((h) => `<th>${escapeHtml(h)}</th>`).join("");
    const trs = rows
        .map((r) => `<tr>${mapRow(r)
        .map((c) => `<td>${c}</td>`)
        .join("")}</tr>`)
        .join("");
    wrap.innerHTML = `<table><thead><tr>${ths}</tr></thead><tbody>${trs}</tbody></table>`;
}
async function refreshDashboard() {
    syncDayNavButtons();
    await loadDirectory();
    await loadTimeline();
}
function scheduleAutoRefresh(rawMinutes) {
    let minutes;
    if (rawMinutes === 0) {
        minutes = 0;
    }
    else if (Number.isFinite(rawMinutes) &&
        rawMinutes >= MIN_AUTO_REFRESH_MIN) {
        minutes = Math.min(MAX_AUTO_REFRESH_MIN, Math.floor(rawMinutes));
    }
    else {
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
        autoRefreshTimer = window.setInterval(() => {
            void refreshDashboard();
        }, minutes * 60 * 1000);
    }
}
const allowedBucketValues = Array.from(bucketSelect.options).map((o) => o.value);
const initialUrlState = parseDashboardUrlState(window.location.search, window.location.hash, todayLocalISO(), allowedBucketValues);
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
    if (savedUrl &&
        (!defUrl || savedUrl.toLowerCase() !== defUrl.toLowerCase())) {
        pairIngestUrlInput.value = savedUrl;
    }
    else if (defUrl) {
        pairIngestUrlInput.value = defUrl;
    }
    pairIngestUrlInput.addEventListener("change", () => {
        persistPairIngestUrl(pairIngestUrlInput.value);
    });
}
if (pairIntervalInput) {
    const savedPairInterval = parseInt(readPref(PREF_PAIR_INTERVAL_MIN), 10);
    if (Number.isFinite(savedPairInterval) &&
        savedPairInterval >= 1 &&
        savedPairInterval <= 1440) {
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
    const initialMin = validateAutoRefreshMinutes(readPref(PREF_AUTO_REFRESH_MIN), allowedRefreshValues, DEFAULT_AUTO_REFRESH_MIN, MAX_AUTO_REFRESH_MIN);
    scheduleAutoRefresh(initialMin);
    autoRefreshSelect.addEventListener("change", () => {
        scheduleAutoRefresh(parseInt(autoRefreshSelect.value, 10));
    });
}
else {
    scheduleAutoRefresh(DEFAULT_AUTO_REFRESH_MIN);
}
deviceSelect.addEventListener("change", () => {
    pendingPeriodNav = null;
    setMultiDeviceMenuOpen(false);
    currentSelection = parseSelection(deviceSelect.value);
    writePref(PREF_SELECTED_TARGET, serializeDashboardSelection(currentSelection));
    syncDeviceSelectCustomOption();
    renderMultiDevicePicker();
    syncUrlState();
    void loadTimeline();
});
multiDeviceBtn.addEventListener("click", () => {
    if (multiDeviceBtn.disabled)
        return;
    setMultiDeviceMenuOpen(Boolean(multiDeviceMenu.hidden));
});
multiDeviceClearBtn.addEventListener("click", () => {
    const boxes = multiDeviceList.querySelectorAll('input[type="checkbox"]:checked');
    for (const cb of boxes) {
        cb.checked = false;
    }
    handleMultiDeviceCheckboxChange();
});
document.addEventListener("click", (ev) => {
    if (multiDeviceMenu.hidden)
        return;
    const target = ev.target;
    if (target && !multiDevicePicker.contains(target)) {
        setMultiDeviceMenuOpen(false);
    }
});
window.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && !multiDeviceMenu.hidden) {
        setMultiDeviceMenuOpen(false);
        multiDeviceBtn.focus();
    }
});
bindDayHoldButton(prevDayBtn, () => {
    pendingPeriodNav = null;
    stopPeriodHold();
    const prev = shiftLocalISO(dateInput.value, -1);
    if (!prev)
        return false;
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
    if (!next || next > today)
        return false;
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
    if (dateInput.value === today)
        return;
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
function syncUrlState(push = false) {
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
        }
        else {
            window.history.replaceState(null, "", nextUrl);
        }
    }
    catch {
        // Ignore history errors in restricted browser contexts.
    }
}
function setTimelineLayout(next) {
    if (timelineLayout === next)
        return;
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
dashboardView.addEventListener("click", (ev) => {
    const target = ev.target;
    const btn = target?.closest("[data-jump-device]");
    const devId = btn?.dataset.jumpDevice;
    if (devId) {
        jumpToSingleDevice(devId);
    }
});
function applyUrlStateFromLocation() {
    const state = parseDashboardUrlState(window.location.search, window.location.hash, todayLocalISO(), allowedBucketValues);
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
function setActiveView(view, syncUrl = true) {
    const isSettings = view === "settings";
    dashboardView.hidden = isSettings;
    dashboardControls.hidden = isSettings;
    settingsView.hidden = !isSettings;
    settingsBtn.classList.toggle("active", isSettings);
    settingsBtn.setAttribute("aria-pressed", isSettings ? "true" : "false");
    settingsBtn.setAttribute("aria-label", isSettings ? "Close settings" : "Open settings");
    if (syncUrl) {
        syncUrlState(true);
    }
}
let currentTheme = "dark";
function applyTheme(theme, persistCookie) {
    currentTheme = theme === "light" ? "light" : "dark";
    document.documentElement.dataset.theme = currentTheme;
    const isLight = currentTheme === "light";
    if (themeToggleBtn) {
        const label = isLight ? "Switch to dark mode" : "Switch to light mode";
        themeToggleBtn.setAttribute("aria-label", label);
        themeToggleBtn.setAttribute("title", label);
        themeToggleBtn.setAttribute("aria-pressed", isLight ? "true" : "false");
    }
    if (themeIconSun)
        themeIconSun.hidden = isLight;
    if (themeIconMoon)
        themeIconMoon.hidden = !isLight;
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
        document.cookie = buildThemeCookie(currentTheme, window.location.protocol === "https:");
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
window.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !settingsView.hidden) {
        const tag = (document.activeElement?.tagName ?? "").toLowerCase();
        if (tag !== "input" && tag !== "textarea" && tag !== "select") {
            setActiveView("dashboard");
        }
    }
});
setActiveView(initialUrlState.view, false);
syncUrlState(false);
function formatBytes(bytes) {
    if (bytes < 1024)
        return `${bytes} B`;
    const kb = bytes / 1024;
    if (kb < 1024)
        return `${kb.toFixed(1)} KB`;
    return `${(kb / 1024).toFixed(1)} MB`;
}
function formatTargetLabel(target) {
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
async function loadClientDownloads() {
    if (!clientDownloadsWrap)
        return;
    try {
        const res = await fetch("/api/v1/downloads");
        if (!res.ok) {
            clientDownloadsWrap.innerHTML = `<div class="empty">Unable to load client downloads (HTTP ${res.status}).</div>`;
            return;
        }
        const data = (await res.json());
        const rows = [];
        if (data.android) {
            const a = data.android;
            rows.push(`<tr>` +
                `<td>Android (APK)</td>` +
                `<td><a class="download-link" href="${escapeHtml(a.download_url)}" download="${escapeHtml(a.filename)}">${escapeHtml(a.filename)}</a>` +
                `<span class="sha-short" title="SHA-256: ${escapeHtml(a.sha256)}">sha256: ${escapeHtml(a.sha256.slice(0, 16))}…</span></td>` +
                `<td class="mono">${escapeHtml(a.version)}</td>` +
                `<td class="col-dur">${escapeHtml(formatBytes(a.size_bytes))}</td>` +
                `</tr>`);
        }
        for (const rel of data.clients ?? []) {
            const label = formatTargetLabel(rel.target);
            for (const art of rel.artifacts ?? []) {
                rows.push(`<tr>` +
                    `<td>${escapeHtml(label)}</td>` +
                    `<td><a class="download-link" href="${escapeHtml(art.download_url)}" download="${escapeHtml(art.filename)}">${escapeHtml(art.filename)}</a>` +
                    `<span class="sha-short" title="SHA-256: ${escapeHtml(art.sha256)}">sha256: ${escapeHtml(art.sha256.slice(0, 16))}…</span></td>` +
                    `<td class="mono">${escapeHtml(rel.version)}</td>` +
                    `<td class="col-dur">${escapeHtml(formatBytes(art.size_bytes))}</td>` +
                    `</tr>`);
            }
        }
        if (rows.length === 0) {
            clientDownloadsWrap.innerHTML = `<div class="empty">No client downloads are configured on this server.</div>`;
            return;
        }
        clientDownloadsWrap.innerHTML =
            `<table><thead><tr><th>Platform</th><th>File</th><th>Version</th><th class="col-dur">Size</th></tr></thead>` +
                `<tbody>${rows.join("")}</tbody></table>`;
    }
    catch {
        clientDownloadsWrap.innerHTML = `<div class="empty">Unable to load client downloads.</div>`;
    }
}
async function loadServerVersion() {
    try {
        const res = await fetch("/api/v1/version");
        if (!res.ok)
            return;
        const data = (await res.json());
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
    }
    catch {
        // Ignore version fetch errors so the dashboard stays usable.
    }
}
refreshBtn.addEventListener("click", () => {
    void refreshDashboard();
});
void loadServerVersion();
void loadClientDownloads();
void refreshDashboard();
