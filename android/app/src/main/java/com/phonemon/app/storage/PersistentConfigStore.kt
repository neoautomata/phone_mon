package com.phonemon.app.storage

import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.io.FileOutputStream
import java.io.IOException

/**
 * Persists critical configuration in an fsynced atomic JSON file in private app storage.
 * Serves as a durable backup mirror alongside SharedPreferences.
 */
class PersistentConfigStore(private val file: File) {
    data class Snapshot(
        val ingestBaseUrl: String = "",
        val deviceId: String = "",
        val deviceLabel: String = "",
        val wifiOnly: Boolean = true,
        val reportIntervalMinutes: Int = ConfigValidator.DEFAULT_REPORT_INTERVAL_MIN,
        val isPaired: Boolean = false,
        val pairedKeyFingerprint: String = "",
        val pairedHardwareBacked: Boolean = false,
        val activeKeyAlias: String = AppConfig.DEFAULT_KEY_ALIAS,
        val lastSeq: Long = 0L,
        val unlockPublicKeySpkiB64: String = "",
        val dbIntegritySeq: Long = 0L,
        val dbIntegrityDigest: String = "",
        val usedUnlockNonces: Map<String, Long> = emptyMap(),
        val pendingIntegrityAlerts: List<String> = emptyList(),
        val clockBaselineWallMs: Long = 0L,
        val clockBaselineElapsedMs: Long = 0L,
        val clockBaselineBootCount: Int = -1,
        val unlockClockHighWaterMs: Long = 0L
    )

    fun load(): Snapshot? {
        synchronized(fileLock) {
            if (!file.exists() || file.length() <= 0L) return null
            return try {
                val raw = file.readText(Charsets.UTF_8)
                parseSnapshot(raw)
            } catch (_: Exception) {
                // Return null when the backup file is unreadable or corrupt so the caller uses SharedPreferences.
                null
            }
        }
    }

    fun save(snapshot: Snapshot) {
        synchronized(fileLock) {
            val parent = file.parentFile
            if (parent != null && !parent.exists() && !parent.mkdirs() && !parent.isDirectory) {
                throw IOException("Cannot create persistent config directory.")
            }
            val payload = encodeSnapshot(snapshot).toByteArray(Charsets.UTF_8)
            val tmp = File(file.parentFile, "${file.name}.tmp")
            try {
                FileOutputStream(tmp).use { fos ->
                    fos.write(payload)
                    fos.flush()
                    fos.fd.sync()
                }
                if (!tmp.renameTo(file)) {
                    throw IOException("Cannot replace persistent config file.")
                }
            } catch (e: IOException) {
                if (tmp.exists()) {
                    // Delete the partial temp file on failure. The next save overwrites it if delete returns false.
                    tmp.delete()
                }
                throw e
            }
        }
    }

    fun delete() {
        synchronized(fileLock) {
            if (file.exists() && !file.delete()) {
                // Ignore failed delete during best-effort state reset.
            }
            val tmp = File(file.parentFile, "${file.name}.tmp")
            if (tmp.exists() && !tmp.delete()) {
                // Ignore failed temp delete because the next save overwrites it.
            }
        }
    }

    companion object {
        private val fileLock = Any()

        internal fun encodeSnapshot(s: Snapshot): String {
            val noncesObj = JSONObject()
            for ((nonce, ts) in s.usedUnlockNonces) {
                noncesObj.put(nonce, ts)
            }
            val alertsArr = JSONArray()
            for (alert in s.pendingIntegrityAlerts) {
                val trimmed = alert.trim()
                if (trimmed.isNotEmpty()) {
                    alertsArr.put(trimmed)
                }
            }
            return JSONObject()
                .put("ingest_base_url", s.ingestBaseUrl)
                .put("device_id", s.deviceId)
                .put("device_label", s.deviceLabel)
                .put("wifi_only", s.wifiOnly)
                .put("report_interval_minutes", s.reportIntervalMinutes)
                .put("is_paired", s.isPaired)
                .put("paired_key_fingerprint", s.pairedKeyFingerprint)
                .put("paired_hardware_backed", s.pairedHardwareBacked)
                .put("active_key_alias", s.activeKeyAlias)
                .put("last_seq", s.lastSeq)
                .put("unlock_public_key_spki_b64", s.unlockPublicKeySpkiB64)
                .put("db_integrity_seq", s.dbIntegritySeq)
                .put("db_integrity_digest", s.dbIntegrityDigest)
                .put("used_unlock_nonces", noncesObj)
                .put("pending_integrity_alerts", alertsArr)
                .put("clock_baseline_wall_ms", s.clockBaselineWallMs)
                .put("clock_baseline_elapsed_ms", s.clockBaselineElapsedMs)
                .put("clock_baseline_boot_count", s.clockBaselineBootCount)
                .put("unlock_clock_high_water_ms", s.unlockClockHighWaterMs)
                .toString()
        }

        internal fun parseSnapshot(raw: String): Snapshot? {
            if (raw.isBlank()) return null
            val obj = JSONObject(raw)
            val nonces = mutableMapOf<String, Long>()
            val noncesObj = obj.optJSONObject("used_unlock_nonces")
            if (noncesObj != null) {
                val keys = noncesObj.keys()
                while (keys.hasNext()) {
                    val k = keys.next()
                    val v = noncesObj.optLong(k, 0L)
                    if (k.isNotBlank() && v > 0L) {
                        nonces[k] = v
                    }
                }
            }
            val alerts = mutableListOf<String>()
            val alertsArr = obj.optJSONArray("pending_integrity_alerts")
            if (alertsArr != null) {
                for (i in 0 until alertsArr.length()) {
                    val item = alertsArr.optString(i, "").trim()
                    if (item.isNotEmpty()) {
                        alerts.add(item)
                    }
                }
            }
            val interval = obj.optInt("report_interval_minutes", ConfigValidator.DEFAULT_REPORT_INTERVAL_MIN)
                .coerceIn(ConfigValidator.MIN_REPORT_INTERVAL_MIN, ConfigValidator.MAX_REPORT_INTERVAL_MIN)
            val alias = obj.optString("active_key_alias", AppConfig.DEFAULT_KEY_ALIAS)
                .trim()
                .ifEmpty { AppConfig.DEFAULT_KEY_ALIAS }
            return Snapshot(
                ingestBaseUrl = obj.optString("ingest_base_url", "").trim().trimEnd('/'),
                deviceId = obj.optString("device_id", "").trim(),
                deviceLabel = obj.optString("device_label", "").trim(),
                wifiOnly = obj.optBoolean("wifi_only", true),
                reportIntervalMinutes = interval,
                isPaired = obj.optBoolean("is_paired", false),
                pairedKeyFingerprint = obj.optString("paired_key_fingerprint", ""),
                pairedHardwareBacked = obj.optBoolean("paired_hardware_backed", false),
                activeKeyAlias = alias,
                lastSeq = obj.optLong("last_seq", 0L).coerceAtLeast(0L),
                unlockPublicKeySpkiB64 = obj.optString("unlock_public_key_spki_b64", "").trim(),
                dbIntegritySeq = obj.optLong("db_integrity_seq", 0L).coerceAtLeast(0L),
                dbIntegrityDigest = obj.optString("db_integrity_digest", ""),
                usedUnlockNonces = nonces,
                pendingIntegrityAlerts = alerts,
                clockBaselineWallMs = obj.optLong("clock_baseline_wall_ms", 0L).coerceAtLeast(0L),
                clockBaselineElapsedMs = obj.optLong("clock_baseline_elapsed_ms", 0L).coerceAtLeast(0L),
                clockBaselineBootCount = obj.optInt("clock_baseline_boot_count", -1),
                unlockClockHighWaterMs = obj.optLong("unlock_clock_high_water_ms", 0L).coerceAtLeast(0L)
            )
        }
    }
}
