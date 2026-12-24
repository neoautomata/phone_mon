package com.phonemon.app.core

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ModelsTest {
    @Test
    fun serializesFullReportBatchPayloadToJson() {
        val payload = ReportBatchPayload(
            batchId = "batch-1",
            deviceId = "dev-1",
            deviceLabel = "Pixel 8",
            sentAtMs = 1_700_000_500_000L,
            appSessions = listOf(
                AppSessionRecord(
                    id = "app-1",
                    packageName = "com.whatsapp",
                    appLabel = "WhatsApp",
                    startMs = 1_700_000_000_000L,
                    endMs = 1_700_000_060_000L,
                    category = "foreground"
                )
            ),
            pipSessions = listOf(
                PipSessionRecord(
                    id = "pip-1",
                    pipPackage = "com.google.android.youtube",
                    pipAppLabel = "YouTube",
                    underPackage = "com.whatsapp",
                    underAppLabel = "WhatsApp",
                    startMs = 1_700_000_010_000L,
                    endMs = 1_700_000_040_000L,
                    source = "accessibility"
                )
            ),
            mediaSessions = listOf(
                MediaSessionRecord(
                    id = "media-1",
                    packageName = "com.spotify.music",
                    appLabel = "Spotify",
                    startMs = 1_700_000_000_000L,
                    endMs = 1_700_000_300_000L,
                    screenState = "locked",
                    audioOutput = "earphones_bt"
                )
            ),
            heartbeat = HeartbeatRecord(
                timestampMs = 1_700_000_500_000L,
                usageAccessGranted = true,
                notificationAccessGranted = true,
                accessibilityEnabled = true,
                batteryOptIgnored = false,
                appVersion = "1.0.0",
                androidSdk = 35,
                deviceModel = "Pixel 8"
            )
        )

        val json = JSONObject(payload.toJsonString())
        assertEquals("batch-1", json.getString("batch_id"))
        assertEquals("dev-1", json.getString("device_id"))
        assertEquals("Pixel 8", json.getString("device_label"))
        assertEquals(1_700_000_500_000L, json.getLong("sent_at_ms"))

        val appJson = json.getJSONArray("app_sessions").getJSONObject(0)
        assertEquals("app-1", appJson.getString("id"))
        assertEquals("com.whatsapp", appJson.getString("package_name"))
        assertEquals("foreground", appJson.getString("category"))

        val pipJson = json.getJSONArray("pip_sessions").getJSONObject(0)
        assertEquals("pip-1", pipJson.getString("id"))
        assertEquals("com.google.android.youtube", pipJson.getString("pip_package"))
        assertEquals("com.whatsapp", pipJson.getString("under_package"))
        assertEquals("accessibility", pipJson.getString("source"))

        val mediaJson = json.getJSONArray("media_sessions").getJSONObject(0)
        assertEquals("media-1", mediaJson.getString("id"))
        assertEquals("locked", mediaJson.getString("screen_state"))
        assertEquals("earphones_bt", mediaJson.getString("audio_output"))

        assertTrue(json.has("heartbeat"))
        val hbJson = json.getJSONObject("heartbeat")
        assertEquals(1_700_000_500_000L, hbJson.getLong("timestamp_ms"))
        assertTrue(hbJson.getBoolean("usage_access_granted"))
        assertFalse(hbJson.getBoolean("battery_opt_ignored"))
        assertEquals(35, hbJson.getInt("android_sdk"))
        assertEquals("mobile", hbJson.getString("device_class"))
        assertEquals("android", hbJson.getString("platform"))
    }

    @Test
    fun omitsHeartbeatKeyWhenNull() {
        val payload = ReportBatchPayload(
            batchId = "batch-2",
            deviceId = "dev-2",
            deviceLabel = "Phone",
            sentAtMs = 1_700_000_000_000L,
            appSessions = emptyList(),
            pipSessions = emptyList(),
            mediaSessions = emptyList(),
            heartbeat = null
        )

        val json = JSONObject(payload.toJsonString())
        assertFalse(json.has("heartbeat"))
        assertFalse(json.has("heartbeats"))
        assertEquals(0, json.getJSONArray("app_sessions").length())
        assertEquals(0, json.getJSONArray("pip_sessions").length())
        assertEquals(0, json.getJSONArray("media_sessions").length())
    }

    @Test
    fun serializesHeartbeatsArrayWithIntervalAndSource() {
        val payload = ReportBatchPayload(
            batchId = "batch-3",
            deviceId = "dev-3",
            deviceLabel = "Pixel 9",
            sentAtMs = 1_700_000_900_000L,
            appSessions = emptyList(),
            pipSessions = emptyList(),
            mediaSessions = emptyList(),
            heartbeat = null,
            heartbeats = listOf(
                HeartbeatRecord(
                    timestampMs = 1_700_000_100_000L,
                    usageAccessGranted = true,
                    notificationAccessGranted = false,
                    accessibilityEnabled = true,
                    batteryOptIgnored = true,
                    appVersion = "1.2.0",
                    androidSdk = 35,
                    deviceModel = "Pixel 9",
                    reportIntervalMinutes = 15,
                    source = "periodic"
                ),
                HeartbeatRecord(
                    timestampMs = 1_700_000_900_000L,
                    usageAccessGranted = true,
                    notificationAccessGranted = true,
                    accessibilityEnabled = true,
                    batteryOptIgnored = true,
                    appVersion = "1.2.0",
                    androidSdk = 35,
                    deviceModel = "Pixel 9",
                    reportIntervalMinutes = 30,
                    source = "manual"
                )
            )
        )

        val json = JSONObject(payload.toJsonString())
        assertFalse(json.has("heartbeat"))
        assertTrue(json.has("heartbeats"))

        val hbArr = json.getJSONArray("heartbeats")
        assertEquals(2, hbArr.length())

        val first = hbArr.getJSONObject(0)
        assertEquals(1_700_000_100_000L, first.getLong("timestamp_ms"))
        assertEquals(15, first.getInt("report_interval_minutes"))
        assertEquals("periodic", first.getString("source"))
        assertFalse(first.getBoolean("notification_access_granted"))

        val second = hbArr.getJSONObject(1)
        assertEquals(1_700_000_900_000L, second.getLong("timestamp_ms"))
        assertEquals(30, second.getInt("report_interval_minutes"))
        assertEquals("manual", second.getString("source"))
        assertTrue(second.getBoolean("notification_access_granted"))
    }

    @Test
    fun serializesHotspotSessionsIntegrityAlertsAndMediaMetadata() {
        val payload = ReportBatchPayload(
            batchId = "batch-4",
            deviceId = "dev-4",
            deviceLabel = "Pixel 9",
            sentAtMs = 1_700_001_000_000L,
            appSessions = emptyList(),
            pipSessions = emptyList(),
            mediaSessions = listOf(
                MediaSessionRecord(
                    id = "media-meta-1",
                    packageName = "com.spotify.music",
                    appLabel = "Spotify",
                    startMs = 1_700_000_000_000L,
                    endMs = 1_700_000_120_000L,
                    screenState = "locked",
                    audioOutput = "earphones_bt",
                    mediaTitle = "Midnight City",
                    mediaArtist = "M83"
                )
            ),
            heartbeat = null,
            hotspotSessions = listOf(
                HotspotSessionRecord(
                    id = "hs-1",
                    startMs = 1_700_000_200_000L,
                    endMs = 1_700_000_500_000L,
                    source = "broadcast"
                )
            ),
            integrityAlerts = listOf(
                "PhoneMon detected a wall-clock jump (backward by 400s).",
                "The database integrity seal is missing."
            )
        )

        val json = JSONObject(payload.toJsonString())
        val mediaJson = json.getJSONArray("media_sessions").getJSONObject(0)
        assertEquals("Midnight City", mediaJson.getString("media_title"))
        assertEquals("M83", mediaJson.getString("media_artist"))

        assertTrue(json.has("hotspot_sessions"))
        val hsArr = json.getJSONArray("hotspot_sessions")
        assertEquals(1, hsArr.length())
        val hsJson = hsArr.getJSONObject(0)
        assertEquals("hs-1", hsJson.getString("id"))
        assertEquals(1_700_000_200_000L, hsJson.getLong("start_ms"))
        assertEquals(1_700_000_500_000L, hsJson.getLong("end_ms"))
        assertEquals("broadcast", hsJson.getString("source"))

        assertTrue(json.has("integrity_alerts"))
        val alertsArr = json.getJSONArray("integrity_alerts")
        assertEquals(2, alertsArr.length())
        assertEquals("PhoneMon detected a wall-clock jump (backward by 400s).", alertsArr.getString(0))
        assertEquals("The database integrity seal is missing.", alertsArr.getString(1))
    }
}
