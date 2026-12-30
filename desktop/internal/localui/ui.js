(function () {
  const headers = { "X-PhoneMon-UI": "1" };

  function fmtDur(ms) {
    if (!ms || ms < 60000) return ms > 0 ? "<1m" : "0m";
    const totalMin = Math.round(ms / 60000);
    const h = Math.floor(totalMin / 60);
    const m = totalMin % 60;
    return h > 0 ? h + "h " + m + "m" : m + "m";
  }

  function fmtTime(ms) {
    if (!ms) return "Never";
    return new Date(ms).toLocaleString();
  }

  function showFeedback(msg) {
    const box = document.getElementById("feedbackBox");
    box.textContent = msg;
    box.hidden = !msg;
  }

  async function api(method, path) {
    const res = await fetch(path, { method, headers });
    const data = await res.json();
    if (!res.ok) throw new Error(data.error || "Request failed");
    return data;
  }

  function renderStatus(resp) {
    const s = resp.status;
    if (!resp.monitored || !s) {
      document.getElementById("deviceSubtitle").textContent = "This account is not monitored.";
      document.getElementById("healthPill").textContent = "Not monitored";
      document.getElementById("healthPill").className = "pill";
      return;
    }
    document.getElementById("deviceSubtitle").textContent = s.device_label || "Monitored Device";
    document.getElementById("versionLabel").textContent = s.app_version ? "v" + s.app_version : "";
    const pill = document.getElementById("healthPill");
    pill.textContent = s.healthy ? "Running" : "Attention Needed";
    pill.className = "pill " + (s.healthy ? "ok" : "warn");
    document.getElementById("lastSyncVal").textContent = fmtTime(s.last_sync_ms);
    document.getElementById("syncStateVal").textContent =
      s.last_sync_ms === 0 ? "Pending" : s.last_sync_ok ? "OK" : "Retrying";
    document.getElementById("intervalVal").textContent =
      s.report_interval_minutes > 0 ? s.report_interval_minutes + " min" : "--";
    document.getElementById("updateBtn").disabled = !s.auto_update_enabled;
  }

  function renderActivity(resp) {
    const act = resp.activity;
    const barsEl = document.getElementById("dailyBars");
    const appsEl = document.getElementById("appsTable");
    if (!act) {
      barsEl.innerHTML = "";
      appsEl.innerHTML = '<div class="empty">PhoneMon recorded no local activity yet.</div>';
      return;
    }
    document.getElementById("weekTotal").textContent = fmtDur(act.total_screen_on_ms);

    const now = new Date();
    const y = now.getFullYear();
    const m = now.getMonth();
    const dayOfMonth = now.getDate();
    const days = [];
    for (let i = 6; i >= 0; i--) {
      const start = new Date(y, m, dayOfMonth - i);
      const end = new Date(y, m, dayOfMonth - i + 1);
      days.push({
        start: start.getTime(),
        end: end.getTime(),
        label: start.toLocaleDateString(undefined, { weekday: "short" }),
        ms: 0
      });
    }
    for (const b of act.buckets_15m || []) {
      for (const day of days) {
        if (b.start_ms >= day.start && b.start_ms < day.end) {
          day.ms += b.screen_on_ms || 0;
          break;
        }
      }
    }
    document.getElementById("todayTotal").textContent = fmtDur(days[days.length - 1].ms);
    const maxMs = Math.max(60000, ...days.map((d) => d.ms));
    barsEl.innerHTML = "";
    for (const day of days) {
      const col = document.createElement("div");
      col.className = "day-col";
      const dur = document.createElement("div");
      dur.className = "day-dur";
      dur.textContent = fmtDur(day.ms);
      const bar = document.createElement("div");
      bar.className = "day-bar";
      bar.style.height = Math.max(2, Math.round((day.ms / maxMs) * 80)) + "px";
      const lbl = document.createElement("div");
      lbl.className = "day-lbl";
      lbl.textContent = day.label;
      col.append(dur, bar, lbl);
      barsEl.appendChild(col);
    }

    const apps = (act.app_totals || []).slice(0, 25);
    if (apps.length === 0) {
      appsEl.innerHTML = '<div class="empty">PhoneMon recorded no foreground app usage in the last 7 days.</div>';
      return;
    }
    const table = document.createElement("table");
    const thead = document.createElement("thead");
    thead.innerHTML = '<tr><th>Application</th><th class="dur">7-Day Time</th></tr>';
    const tbody = document.createElement("tbody");
    for (const app of apps) {
      const tr = document.createElement("tr");
      const tdName = document.createElement("td");
      tdName.textContent = app.app_label || app.package_name;
      const tdDur = document.createElement("td");
      tdDur.className = "dur";
      tdDur.textContent = fmtDur(app.duration_ms);
      tr.append(tdName, tdDur);
      tbody.appendChild(tr);
    }
    table.append(thead, tbody);
    appsEl.innerHTML = "";
    appsEl.appendChild(table);
  }

  async function refreshAll() {
    try {
      const [st, act] = await Promise.all([
        api("GET", "/api/status"),
        api("GET", "/api/activity")
      ]);
      renderStatus(st);
      renderActivity(act);
    } catch (err) {
      showFeedback("Failed to load status: " + err.message);
    }
  }

  document.getElementById("syncBtn").addEventListener("click", async () => {
    const btn = document.getElementById("syncBtn");
    btn.disabled = true;
    showFeedback("Syncing...");
    try {
      const resp = await api("POST", "/api/sync");
      showFeedback((resp.action && resp.action.message) || "Sync completed.");
      await refreshAll();
    } catch (err) {
      showFeedback("Sync failed: " + err.message);
    } finally {
      btn.disabled = false;
    }
  });

  document.getElementById("updateBtn").addEventListener("click", async () => {
    const btn = document.getElementById("updateBtn");
    btn.disabled = true;
    showFeedback("Checking for updates...");
    try {
      const resp = await api("POST", "/api/update");
      showFeedback((resp.action && resp.action.message) || "Update check completed.");
      await refreshAll();
    } catch (err) {
      showFeedback("Update check failed: " + err.message);
    } finally {
      btn.disabled = false;
    }
  });

  document.getElementById("refreshBtn").addEventListener("click", () => {
    showFeedback("");
    void refreshAll();
  });

  void refreshAll();
})();
