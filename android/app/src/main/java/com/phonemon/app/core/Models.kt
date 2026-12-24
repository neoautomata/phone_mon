package com.phonemon.app.core

import org.json.JSONArray
import org.json.JSONObject

data class AppSessionRecord(
    val id: String,
    val packageName: String,
    val appLabel: String,
    val startMs: Long,
    val endMs: Long,
    val category: String // "foreground" or "screen_on"
)

data class PipSessionRecord(
    val id: String,
    val pipPackage: String,
    val pipAppLabel: String,
    val underPackage: String,
    val underAppLabel: String,
    val startMs: Long,
    val endMs: Long,
    val source: String // "accessibility" or "media_overlap"
)

data class MediaSessionRecord(
    val id: String,
    val packageName: String,
    val appLabel: String,
    val startMs: Long,
    val endMs: Long,
    val screenState: String, // "locked" or "screen_on"
    val audioOutput: String, // "earphones_bt", "earphones_wired", "speaker", or "other"
    val mediaTitle: String = "",
    val mediaArtist: String = ""
)

data class HotspotSessionRecord(
    val id: String,
    val startMs: Long,
    val endMs: Long,
    val source: String // "broadcast", "interface", or "notification"
)

data class HeartbeatRecord(
    val timestampMs: Long,
    val usageAccessGranted: Boolean,
    val notificationAccessGranted: Boolean,
    val accessibilityEnabled: Boolean,
    val batteryOptIgnored: Boolean,
    val appVersion: String,
    val androidSdk: Int,
    val deviceModel: String,
    val reportIntervalMinutes: Int = 15,
    val source: String = "periodic",
    val deviceClass: String = "mobile",
    val platform: String = "android",
    val osVersion: String = ""
) {
    fun toJsonObject(): JSONObject {
        val obj = JSONObject()
            .put("timestamp_ms", timestampMs)
            .put("usage_access_granted", usageAccessGranted)
            .put("notification_access_granted", notificationAccessGranted)
            .put("accessibility_enabled", accessibilityEnabled)
            .put("battery_opt_ignored", batteryOptIgnored)
            .put("app_version", appVersion)
            .put("android_sdk", androidSdk)
            .put("device_model", deviceModel)
            .put("report_interval_minutes", reportIntervalMinutes)
            .put("source", source)
            .put("device_class", deviceClass)
            .put("platform", platform)
        if (osVersion.isNotEmpty()) {
            obj.put("os_version", osVersion)
        }
        return obj
    }
}

data class ReportBatchPayload(
    val batchId: String,
    val deviceId: String,
    val deviceLabel: String,
    val sentAtMs: Long,
    val appSessions: List<AppSessionRecord>,
    val pipSessions: List<PipSessionRecord>,
    val mediaSessions: List<MediaSessionRecord>,
    val heartbeat: HeartbeatRecord?,
    val heartbeats: List<HeartbeatRecord> = emptyList(),
    val hotspotSessions: List<HotspotSessionRecord> = emptyList(),
    val integrityAlerts: List<String> = emptyList()
) {
    fun toJsonString(): String {
        val root = JSONObject()
        root.put("batch_id", batchId)
        root.put("device_id", deviceId)
        root.put("device_label", deviceLabel)
        root.put("sent_at_ms", sentAtMs)

        val appsArr = JSONArray()
        for (a in appSessions) {
            appsArr.put(
                JSONObject()
                    .put("id", a.id)
                    .put("package_name", a.packageName)
                    .put("app_label", a.appLabel)
                    .put("start_ms", a.startMs)
                    .put("end_ms", a.endMs)
                    .put("category", a.category)
            )
        }
        root.put("app_sessions", appsArr)

        val pipArr = JSONArray()
        for (p in pipSessions) {
            pipArr.put(
                JSONObject()
                    .put("id", p.id)
                    .put("pip_package", p.pipPackage)
                    .put("pip_app_label", p.pipAppLabel)
                    .put("under_package", p.underPackage)
                    .put("under_app_label", p.underAppLabel)
                    .put("start_ms", p.startMs)
                    .put("end_ms", p.endMs)
                    .put("source", p.source)
            )
        }
        root.put("pip_sessions", pipArr)

        val mediaArr = JSONArray()
        for (m in mediaSessions) {
            val mObj = JSONObject()
                .put("id", m.id)
                .put("package_name", m.packageName)
                .put("app_label", m.appLabel)
                .put("start_ms", m.startMs)
                .put("end_ms", m.endMs)
                .put("screen_state", m.screenState)
                .put("audio_output", m.audioOutput)
            if (m.mediaTitle.isNotEmpty()) {
                mObj.put("media_title", m.mediaTitle)
            }
            if (m.mediaArtist.isNotEmpty()) {
                mObj.put("media_artist", m.mediaArtist)
            }
            mediaArr.put(mObj)
        }
        root.put("media_sessions", mediaArr)

        if (hotspotSessions.isNotEmpty()) {
            val hotspotArr = JSONArray()
            for (h in hotspotSessions) {
                hotspotArr.put(
                    JSONObject()
                        .put("id", h.id)
                        .put("start_ms", h.startMs)
                        .put("end_ms", h.endMs)
                        .put("source", h.source)
                )
            }
            root.put("hotspot_sessions", hotspotArr)
        }

        if (heartbeat != null) {
            root.put("heartbeat", heartbeat.toJsonObject())
        }
        if (heartbeats.isNotEmpty()) {
            val hbArr = JSONArray()
            for (hb in heartbeats) {
                hbArr.put(hb.toJsonObject())
            }
            root.put("heartbeats", hbArr)
        }
        if (integrityAlerts.isNotEmpty()) {
            val alertArr = JSONArray()
            for (alert in integrityAlerts) {
                alertArr.put(alert)
            }
            root.put("integrity_alerts", alertArr)
        }
        return root.toString()
    }
}
