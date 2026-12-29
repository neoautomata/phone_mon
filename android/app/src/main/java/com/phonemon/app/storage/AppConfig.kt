package com.phonemon.app.storage

import android.content.Context
import android.content.SharedPreferences
import android.os.Build
import android.util.Log
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.io.IOException
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Stores user-configured endpoint settings, pairing state, unlock verification state, and sync state.
 * Commits all persistent settings synchronously to SharedPreferences and mirrors them to an
 * fsynced atomic JSON file in private app storage.
 */
class AppConfig(context: Context) {
    private val appContext = context.applicationContext ?: context
    private val prefs = appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    private val persistentFile = File(appContext.filesDir, PERSISTENT_FILE_NAME)
    private val persistentStore = PersistentConfigStore(persistentFile)

    init {
        restoreFromPersistentMirrorIfNeeded()
    }

    var ingestBaseUrl: String
        get() = prefs.getString(KEY_INGEST_URL, "") ?: ""
        set(value) {
            synchronized(configLock) {
                commitOrThrow(prefs.edit().putString(KEY_INGEST_URL, value.trim().trimEnd('/')))
                mirrorToDiskLocked()
            }
        }

    var deviceId: String
        get() {
            val existing = prefs.getString(KEY_DEVICE_ID, null)
            if (!existing.isNullOrBlank()) return existing
            synchronized(configLock) {
                val rechecked = prefs.getString(KEY_DEVICE_ID, null)
                if (!rechecked.isNullOrBlank()) return rechecked
                val generated = "android-" + UUID.randomUUID().toString().take(8)
                commitOrThrow(prefs.edit().putString(KEY_DEVICE_ID, generated))
                mirrorToDiskLocked()
                return generated
            }
        }
        set(value) {
            synchronized(configLock) {
                commitOrThrow(prefs.edit().putString(KEY_DEVICE_ID, value.trim()))
                mirrorToDiskLocked()
            }
        }

    var deviceLabel: String
        get() = prefs.getString(KEY_DEVICE_LABEL, Build.MODEL) ?: Build.MODEL
        set(value) {
            synchronized(configLock) {
                commitOrThrow(prefs.edit().putString(KEY_DEVICE_LABEL, value.trim()))
                mirrorToDiskLocked()
            }
        }

    var wifiOnly: Boolean
        get() = prefs.getBoolean(KEY_WIFI_ONLY, true)
        set(value) {
            synchronized(configLock) {
                commitOrThrow(prefs.edit().putBoolean(KEY_WIFI_ONLY, value))
                mirrorToDiskLocked()
            }
        }

    var reportIntervalMinutes: Int
        get() = prefs.getInt(KEY_REPORT_INTERVAL_MIN, ConfigValidator.DEFAULT_REPORT_INTERVAL_MIN)
            .coerceIn(ConfigValidator.MIN_REPORT_INTERVAL_MIN, ConfigValidator.MAX_REPORT_INTERVAL_MIN)
        set(value) {
            val clamped = value.coerceIn(
                ConfigValidator.MIN_REPORT_INTERVAL_MIN,
                ConfigValidator.MAX_REPORT_INTERVAL_MIN
            )
            synchronized(configLock) {
                commitOrThrow(prefs.edit().putInt(KEY_REPORT_INTERVAL_MIN, clamped))
                mirrorToDiskLocked()
            }
        }

    var lastUsageQueryMs: Long
        get() = prefs.getLong(KEY_LAST_USAGE_QUERY_MS, 0L)
        set(value) = prefs.edit().putLong(KEY_LAST_USAGE_QUERY_MS, value).apply()

    var usageCarryOverState: String?
        get() = prefs.getString(KEY_USAGE_CARRY_OVER_STATE, null)
        set(value) {
            if (value == null) {
                prefs.edit().remove(KEY_USAGE_CARRY_OVER_STATE).apply()
            } else {
                prefs.edit().putString(KEY_USAGE_CARRY_OVER_STATE, value).apply()
            }
        }

    var lastSyncMs: Long
        get() = prefs.getLong(KEY_LAST_SYNC_MS, 0L)
        set(value) = prefs.edit().putLong(KEY_LAST_SYNC_MS, value).apply()

    var lastPeriodicTickMs: Long
        get() = prefs.getLong(KEY_LAST_PERIODIC_TICK_MS, 0L)
        set(value) = prefs.edit().putLong(KEY_LAST_PERIODIC_TICK_MS, value).apply()

    var lastSyncStatus: String
        get() = prefs.getString(KEY_LAST_SYNC_STATUS, "Never synced") ?: "Never synced"
        set(value) = prefs.edit().putString(KEY_LAST_SYNC_STATUS, value).apply()

    var isPaired: Boolean
        get() = prefs.getBoolean(KEY_IS_PAIRED, false)
        set(value) {
            synchronized(configLock) {
                commitOrThrow(prefs.edit().putBoolean(KEY_IS_PAIRED, value))
                mirrorToDiskLocked(requireMirrorSync = !value)
            }
        }

    var pairedKeyFingerprint: String
        get() = prefs.getString(KEY_PAIRED_FP, "") ?: ""
        set(value) {
            synchronized(configLock) {
                commitOrThrow(prefs.edit().putString(KEY_PAIRED_FP, value))
                mirrorToDiskLocked()
            }
        }

    var pairedHardwareBacked: Boolean
        get() = prefs.getBoolean(KEY_PAIRED_HW, false)
        set(value) {
            synchronized(configLock) {
                commitOrThrow(prefs.edit().putBoolean(KEY_PAIRED_HW, value))
                mirrorToDiskLocked()
            }
        }

    var activeKeyAlias: String
        get() {
            val alias = prefs.getString(KEY_ACTIVE_KEY_ALIAS, null)
            return if (alias.isNullOrBlank()) DEFAULT_KEY_ALIAS else alias
        }
        set(value) {
            val trimmed = value.trim()
            require(trimmed.isNotEmpty()) { "Active key alias cannot be blank." }
            synchronized(configLock) {
                commitOrThrow(prefs.edit().putString(KEY_ACTIVE_KEY_ALIAS, trimmed))
                mirrorToDiskLocked()
            }
        }

    var unlockPublicKeySpkiB64: String
        get() = prefs.getString(KEY_UNLOCK_PUB_SPKI_B64, "") ?: ""
        set(value) {
            synchronized(configLock) {
                commitOrThrow(prefs.edit().putString(KEY_UNLOCK_PUB_SPKI_B64, value.trim()))
                mirrorToDiskLocked()
            }
        }

    val unlockClockHighWaterMs: Long
        get() = prefs.getLong(KEY_UNLOCK_CLOCK_HIGH_WATER_MS, 0L).coerceAtLeast(0L)

    fun advanceUnlockClockHighWaterMs(vararg candidateTimestampsMs: Long): Long {
        synchronized(configLock) {
            val current = prefs.getLong(KEY_UNLOCK_CLOCK_HIGH_WATER_MS, 0L).coerceAtLeast(0L)
            var next = current
            for (ts in candidateTimestampsMs) {
                if (ts > next) {
                    next = ts
                }
            }
            if (next > current) {
                commitOrThrow(prefs.edit().putLong(KEY_UNLOCK_CLOCK_HIGH_WATER_MS, next))
                mirrorToDiskLocked()
            }
            return next
        }
    }

    var dbIntegritySeq: Long
        get() = prefs.getLong(KEY_DB_INTEGRITY_SEQ, 0L)
        private set(value) {
            commitOrThrow(prefs.edit().putLong(KEY_DB_INTEGRITY_SEQ, value))
        }

    var dbIntegrityDigest: String
        get() = prefs.getString(KEY_DB_INTEGRITY_DIGEST, "") ?: ""
        private set(value) {
            commitOrThrow(prefs.edit().putString(KEY_DB_INTEGRITY_DIGEST, value))
        }

    var lastIntegrityStatus: String
        get() = prefs.getString(KEY_LAST_INTEGRITY_STATUS, "Not yet verified") ?: "Not yet verified"
        set(value) {
            prefs.edit().putString(KEY_LAST_INTEGRITY_STATUS, value).apply()
        }

    fun saveServerSettings(
        ingestBaseUrl: String,
        deviceId: String,
        deviceLabel: String,
        reportIntervalMinutes: Int,
        wifiOnly: Boolean
    ) {
        val clamped = reportIntervalMinutes.coerceIn(
            ConfigValidator.MIN_REPORT_INTERVAL_MIN,
            ConfigValidator.MAX_REPORT_INTERVAL_MIN
        )
        synchronized(configLock) {
            commitOrThrow(
                prefs.edit()
                    .putString(KEY_INGEST_URL, ingestBaseUrl.trim().trimEnd('/'))
                    .putString(KEY_DEVICE_ID, deviceId.trim())
                    .putString(KEY_DEVICE_LABEL, deviceLabel.trim())
                    .putInt(KEY_REPORT_INTERVAL_MIN, clamped)
                    .putBoolean(KEY_WIFI_ONLY, wifiOnly)
            )
            mirrorToDiskLocked()
        }
    }

    fun savePairingState(
        activeKeyAlias: String,
        fingerprint: String,
        hardwareBacked: Boolean,
        unlockPublicKeySpkiB64: String,
        lastReportedPointMs: Long = 0L
    ) {
        val trimmedAlias = activeKeyAlias.trim()
        require(trimmedAlias.isNotEmpty()) { "Active key alias cannot be blank." }
        synchronized(configLock) {
            val editor = prefs.edit()
                .putString(KEY_ACTIVE_KEY_ALIAS, trimmedAlias)
                .putBoolean(KEY_IS_PAIRED, true)
                .putString(KEY_PAIRED_FP, fingerprint)
                .putBoolean(KEY_PAIRED_HW, hardwareBacked)
                .putLong(KEY_LAST_SEQ, 0L)
            if (unlockPublicKeySpkiB64.isNotBlank()) {
                editor.putString(KEY_UNLOCK_PUB_SPKI_B64, unlockPublicKeySpkiB64.trim())
            }
            // Advance the local usage cursor on re-pair so collection resumes after server history without backdate collisions.
            val currentCursor = prefs.getLong(KEY_LAST_USAGE_QUERY_MS, 0L)
            if (lastReportedPointMs > 0L && lastReportedPointMs > currentCursor) {
                editor.putLong(KEY_LAST_USAGE_QUERY_MS, lastReportedPointMs)
                editor.remove(KEY_USAGE_CARRY_OVER_STATE)
            }
            commitOrThrow(editor)
            mirrorToDiskLocked(requireMirrorSync = true)
        }
    }

    fun recordDbIntegritySeal(seq: Long, stateDigestHex: String) {
        synchronized(configLock) {
            commitOrThrow(
                prefs.edit()
                    .putLong(KEY_DB_INTEGRITY_SEQ, seq)
                    .putString(KEY_DB_INTEGRITY_DIGEST, stateDigestHex)
            )
            mirrorToDiskLocked()
        }
    }

    fun addPendingIntegrityAlert(reason: String) {
        val trimmed = reason.trim().take(256)
        if (trimmed.isEmpty()) return
        synchronized(configLock) {
            val list = loadPendingIntegrityAlertsLocked().toMutableList()
            if (!list.contains(trimmed)) {
                list.add(trimmed)
                if (list.size > MAX_PENDING_ALERTS) {
                    list.remove(OVERFLOW_ALERT)
                    while (list.size >= MAX_PENDING_ALERTS) {
                        list.removeAt(0)
                    }
                    list.add(0, OVERFLOW_ALERT)
                }
                val arr = JSONArray()
                for (item in list) arr.put(item)
                commitOrThrow(prefs.edit().putString(KEY_PENDING_INTEGRITY_ALERTS, arr.toString()))
                mirrorToDiskLocked()
            }
        }
    }

    fun getPendingIntegrityAlerts(): List<String> {
        synchronized(configLock) {
            return loadPendingIntegrityAlertsLocked()
        }
    }

    fun clearPendingIntegrityAlerts(sent: List<String>) {
        if (sent.isEmpty()) return
        synchronized(configLock) {
            val remaining = loadPendingIntegrityAlertsLocked().filterNot { sent.contains(it) }
            val arr = JSONArray()
            for (item in remaining) arr.put(item)
            commitOrThrow(prefs.edit().putString(KEY_PENDING_INTEGRITY_ALERTS, arr.toString()))
            mirrorToDiskLocked()
        }
    }

    fun isUnlockNonceUsed(nonce: String): Boolean {
        synchronized(configLock) {
            val nonces = loadUsedUnlockNoncesLocked() ?: return true
            return nonces.containsKey(nonce)
        }
    }

    fun recordUsedUnlockNonce(nonce: String, issuedAtMs: Long, nowMs: Long) {
        synchronized(configLock) {
            val nonces = loadUsedUnlockNoncesLocked()?.toMutableMap()
                ?: throw IOException("Stored unlock nonce map is corrupt.")
            val effectiveNow = com.phonemon.app.security.UnlockQrVerifier.effectiveNowMs(
                nowMs,
                prefs.getLong(KEY_UNLOCK_CLOCK_HIGH_WATER_MS, 0L)
            )
            // Prune nonces older than 15 minutes relative to the monotonic high-water clock.
            val pruned = com.phonemon.app.security.UnlockQrVerifier.pruneUsedNonces(
                nonces,
                effectiveNow,
                UNLOCK_NONCE_RETENTION_MS
            ).toMutableMap()
            pruned[nonce] = issuedAtMs
            val obj = JSONObject()
            for ((k, v) in pruned) obj.put(k, v)
            commitOrThrow(
                prefs.edit()
                    .putString(KEY_USED_UNLOCK_NONCES, obj.toString())
                    .putLong(KEY_UNLOCK_CLOCK_HIGH_WATER_MS, effectiveNow)
            )
            mirrorToDiskLocked()
        }
    }

    fun clearLocalTrackingState(nowMs: Long = System.currentTimeMillis()) {
        synchronized(configLock) {
            val editor = prefs.edit().remove(KEY_USAGE_CARRY_OVER_STATE)
            if (prefs.getBoolean(KEY_IS_PAIRED, false)) {
                editor.putLong(KEY_LAST_USAGE_QUERY_MS, nowMs)
            } else {
                editor.putLong(KEY_LAST_USAGE_QUERY_MS, 0L)
            }
            commitOrThrow(editor)
        }
    }

    fun resetAllState() {
        synchronized(configLock) {
            commitOrThrow(prefs.edit().clear())
            persistentStore.delete()
            mirrorRestored.set(false)
        }
    }

    fun loadClockBaseline(): com.phonemon.app.security.ClockJumpDetector.Baseline? {
        val wall = prefs.getLong(KEY_CLOCK_WALL_MS, 0L)
        val elapsed = prefs.getLong(KEY_CLOCK_ELAPSED_MS, -1L)
        val boot = prefs.getInt(KEY_CLOCK_BOOT_COUNT, -1)
        if (wall <= 0L || elapsed < 0L) return null
        return com.phonemon.app.security.ClockJumpDetector.Baseline(wall, elapsed, boot)
    }

    fun saveClockBaseline(baseline: com.phonemon.app.security.ClockJumpDetector.Baseline) {
        synchronized(configLock) {
            val nextHighWater = maxOf(
                prefs.getLong(KEY_UNLOCK_CLOCK_HIGH_WATER_MS, 0L).coerceAtLeast(0L),
                baseline.wallMs.coerceAtLeast(0L)
            )
            commitOrThrow(
                prefs.edit()
                    .putLong(KEY_CLOCK_WALL_MS, baseline.wallMs)
                    .putLong(KEY_CLOCK_ELAPSED_MS, baseline.elapsedMs)
                    .putInt(KEY_CLOCK_BOOT_COUNT, baseline.bootCount)
                    .putLong(KEY_UNLOCK_CLOCK_HIGH_WATER_MS, nextHighWater)
            )
            mirrorToDiskLocked()
        }
    }

    fun nextSequenceNumber(): Long {
        synchronized(configLock) {
            val next = prefs.getLong(KEY_LAST_SEQ, 0L) + 1L
            commitOrThrow(prefs.edit().putLong(KEY_LAST_SEQ, next))
            mirrorToDiskLocked()
            return next
        }
    }

    fun resetSequenceNumber() {
        synchronized(configLock) {
            commitOrThrow(prefs.edit().putLong(KEY_LAST_SEQ, 0L))
            mirrorToDiskLocked()
        }
    }

    private fun restoreFromPersistentMirrorIfNeeded() {
        if (mirrorRestored.get()) return
        synchronized(configLock) {
            if (mirrorRestored.get()) return
            val disk = persistentStore.load()
            if (disk == null) {
                mirrorRestored.set(true)
                return
            }
            val prefUrl = prefs.getString(KEY_INGEST_URL, "").orEmpty()
            val prefPaired = prefs.getBoolean(KEY_IS_PAIRED, false)
            val prefSeq = prefs.getLong(KEY_LAST_SEQ, 0L)
            val prefDbSeq = prefs.getLong(KEY_DB_INTEGRITY_SEQ, 0L)
            val prefUnlockKey = prefs.getString(KEY_UNLOCK_PUB_SPKI_B64, "").orEmpty()
            val prefNonces = loadUsedUnlockNoncesLocked()
            val missingNonces = prefNonces != null &&
                disk.usedUnlockNonces.keys.any { !prefNonces.containsKey(it) }
            val prefAlerts = loadPendingIntegrityAlertsLocked()
            val missingAlerts = disk.pendingIntegrityAlerts.any { !prefAlerts.contains(it) }
            val missingClockBaseline = prefs.getLong(KEY_CLOCK_WALL_MS, 0L) <= 0L &&
                disk.clockBaselineWallMs > 0L
            val prefUnlockHighWater = prefs.getLong(KEY_UNLOCK_CLOCK_HIGH_WATER_MS, 0L).coerceAtLeast(0L)

            val needsRestore =
                (prefUrl.isBlank() && disk.ingestBaseUrl.isNotBlank()) ||
                (!prefPaired && disk.isPaired) ||
                (prefSeq < disk.lastSeq) ||
                (prefDbSeq < disk.dbIntegritySeq) ||
                (prefUnlockKey.isBlank() && disk.unlockPublicKeySpkiB64.isNotBlank()) ||
                missingNonces ||
                missingAlerts ||
                missingClockBaseline ||
                (prefUnlockHighWater < disk.unlockClockHighWaterMs)

            if (!needsRestore) {
                mirrorRestored.set(true)
                return
            }

            val editor = prefs.edit()
            if (prefUrl.isBlank() && disk.ingestBaseUrl.isNotBlank()) {
                editor.putString(KEY_INGEST_URL, disk.ingestBaseUrl)
            }
            if (prefs.getString(KEY_DEVICE_ID, null).isNullOrBlank() && disk.deviceId.isNotBlank()) {
                editor.putString(KEY_DEVICE_ID, disk.deviceId)
            }
            if (prefs.getString(KEY_DEVICE_LABEL, null).isNullOrBlank() && disk.deviceLabel.isNotBlank()) {
                editor.putString(KEY_DEVICE_LABEL, disk.deviceLabel)
            }
            if (!prefs.contains(KEY_WIFI_ONLY)) {
                editor.putBoolean(KEY_WIFI_ONLY, disk.wifiOnly)
            }
            if (!prefs.contains(KEY_REPORT_INTERVAL_MIN)) {
                editor.putInt(KEY_REPORT_INTERVAL_MIN, disk.reportIntervalMinutes)
            }
            if (!prefPaired && disk.isPaired) {
                editor.putBoolean(KEY_IS_PAIRED, true)
                editor.putString(KEY_PAIRED_FP, disk.pairedKeyFingerprint)
                editor.putBoolean(KEY_PAIRED_HW, disk.pairedHardwareBacked)
                editor.putString(KEY_ACTIVE_KEY_ALIAS, disk.activeKeyAlias)
            }
            if (prefSeq < disk.lastSeq) {
                editor.putLong(KEY_LAST_SEQ, disk.lastSeq)
            }
            if (prefUnlockKey.isBlank() && disk.unlockPublicKeySpkiB64.isNotBlank()) {
                editor.putString(KEY_UNLOCK_PUB_SPKI_B64, disk.unlockPublicKeySpkiB64)
            }
            if (prefDbSeq < disk.dbIntegritySeq) {
                editor.putLong(KEY_DB_INTEGRITY_SEQ, disk.dbIntegritySeq)
                editor.putString(KEY_DB_INTEGRITY_DIGEST, disk.dbIntegrityDigest)
            }
            if (missingNonces) {
                val merged = prefNonces.toMutableMap()
                for ((k, v) in disk.usedUnlockNonces) {
                    merged[k] = v
                }
                val obj = JSONObject()
                for ((k, v) in merged) obj.put(k, v)
                editor.putString(KEY_USED_UNLOCK_NONCES, obj.toString())
            }
            if (missingAlerts) {
                val mergedAlerts = prefAlerts.toMutableList()
                for (alert in disk.pendingIntegrityAlerts) {
                    if (!mergedAlerts.contains(alert)) {
                        mergedAlerts.add(alert)
                    }
                }
                if (mergedAlerts.size > MAX_PENDING_ALERTS) {
                    mergedAlerts.remove(OVERFLOW_ALERT)
                    while (mergedAlerts.size >= MAX_PENDING_ALERTS) {
                        mergedAlerts.removeAt(0)
                    }
                    mergedAlerts.add(0, OVERFLOW_ALERT)
                }
                val arr = JSONArray()
                for (item in mergedAlerts) arr.put(item)
                editor.putString(KEY_PENDING_INTEGRITY_ALERTS, arr.toString())
            }
            if (missingClockBaseline) {
                editor.putLong(KEY_CLOCK_WALL_MS, disk.clockBaselineWallMs)
                editor.putLong(KEY_CLOCK_ELAPSED_MS, disk.clockBaselineElapsedMs)
                editor.putInt(KEY_CLOCK_BOOT_COUNT, disk.clockBaselineBootCount)
            }
            if (prefUnlockHighWater < disk.unlockClockHighWaterMs) {
                editor.putLong(KEY_UNLOCK_CLOCK_HIGH_WATER_MS, disk.unlockClockHighWaterMs)
            }
            if (editor.commit()) {
                mirrorRestored.set(true)
            } else {
                Log.w(TAG, "Cannot commit restored configuration to SharedPreferences.")
            }
        }
    }

    private fun mirrorToDiskLocked(requireMirrorSync: Boolean = false) {
        val nonces = loadUsedUnlockNoncesLocked()
            ?: persistentStore.load()?.usedUnlockNonces
            ?: emptyMap()
        val snap = PersistentConfigStore.Snapshot(
            ingestBaseUrl = prefs.getString(KEY_INGEST_URL, "") ?: "",
            deviceId = prefs.getString(KEY_DEVICE_ID, "") ?: "",
            deviceLabel = prefs.getString(KEY_DEVICE_LABEL, Build.MODEL) ?: Build.MODEL,
            wifiOnly = prefs.getBoolean(KEY_WIFI_ONLY, true),
            reportIntervalMinutes = prefs.getInt(KEY_REPORT_INTERVAL_MIN, ConfigValidator.DEFAULT_REPORT_INTERVAL_MIN)
                .coerceIn(ConfigValidator.MIN_REPORT_INTERVAL_MIN, ConfigValidator.MAX_REPORT_INTERVAL_MIN),
            isPaired = prefs.getBoolean(KEY_IS_PAIRED, false),
            pairedKeyFingerprint = prefs.getString(KEY_PAIRED_FP, "") ?: "",
            pairedHardwareBacked = prefs.getBoolean(KEY_PAIRED_HW, false),
            activeKeyAlias = prefs.getString(KEY_ACTIVE_KEY_ALIAS, DEFAULT_KEY_ALIAS)
                ?.ifBlank { DEFAULT_KEY_ALIAS } ?: DEFAULT_KEY_ALIAS,
            lastSeq = prefs.getLong(KEY_LAST_SEQ, 0L),
            unlockPublicKeySpkiB64 = prefs.getString(KEY_UNLOCK_PUB_SPKI_B64, "") ?: "",
            dbIntegritySeq = prefs.getLong(KEY_DB_INTEGRITY_SEQ, 0L),
            dbIntegrityDigest = prefs.getString(KEY_DB_INTEGRITY_DIGEST, "") ?: "",
            usedUnlockNonces = nonces,
            pendingIntegrityAlerts = loadPendingIntegrityAlertsLocked(),
            clockBaselineWallMs = prefs.getLong(KEY_CLOCK_WALL_MS, 0L).coerceAtLeast(0L),
            clockBaselineElapsedMs = prefs.getLong(KEY_CLOCK_ELAPSED_MS, 0L).coerceAtLeast(0L),
            clockBaselineBootCount = prefs.getInt(KEY_CLOCK_BOOT_COUNT, -1),
            unlockClockHighWaterMs = prefs.getLong(KEY_UNLOCK_CLOCK_HIGH_WATER_MS, 0L).coerceAtLeast(0L)
        )
        try {
            persistentStore.save(snap)
        } catch (e: IOException) {
            if (requireMirrorSync) {
                // Delete the stale mirror file so a failed mirror write cannot restore pairing state.
                if (persistentFile.exists() && !persistentFile.delete()) {
                    throw IOException("Cannot update or delete stale persistent config mirror.", e)
                }
                throw e
            }
            // SharedPreferences commit already succeeded. Keep running if the secondary mirror fails.
            Log.w(TAG, "Cannot write persistent config mirror.", e)
        }
    }

    private fun loadPendingIntegrityAlertsLocked(): List<String> {
        val raw = prefs.getString(KEY_PENDING_INTEGRITY_ALERTS, null) ?: return emptyList()
        return try {
            val arr = JSONArray(raw)
            val out = mutableListOf<String>()
            for (i in 0 until arr.length()) {
                val item = arr.optString(i, "").trim()
                if (item.isNotEmpty()) out.add(item)
            }
            out
        } catch (e: Exception) {
            // Emit a diagnostic alert when stored alert JSON is corrupt.
            Log.w(TAG, "Cannot parse pending integrity alerts JSON.", e)
            listOf(CORRUPT_ALERTS_SENTINEL)
        }
    }

    private fun loadUsedUnlockNoncesLocked(): Map<String, Long>? {
        val raw = prefs.getString(KEY_USED_UNLOCK_NONCES, null) ?: return emptyMap()
        return try {
            val obj = JSONObject(raw)
            val out = mutableMapOf<String, Long>()
            val keys = obj.keys()
            while (keys.hasNext()) {
                val k = keys.next()
                val v = obj.optLong(k, 0L)
                if (k.isNotBlank() && v > 0L) out[k] = v
            }
            out
        } catch (e: Exception) {
            // Return null on corrupt nonce JSON so callers fail closed instead of accepting replays.
            Log.w(TAG, "Cannot parse used unlock nonces JSON.", e)
            null
        }
    }

    private fun commitOrThrow(editor: SharedPreferences.Editor) {
        if (!editor.commit()) {
            throw IOException("Failed to save configuration.")
        }
    }

    companion object {
        const val DEFAULT_KEY_ALIAS = "phonemon_device_signing_key"
        private const val TAG = "AppConfig"
        private val configLock = Any()
        private val mirrorRestored = AtomicBoolean(false)
        private const val PREFS_NAME = "phonemon_config"
        private const val PERSISTENT_FILE_NAME = "phonemon_persistent_config.json"
        private const val KEY_INGEST_URL = "ingest_base_url"
        private const val KEY_DEVICE_ID = "device_id"
        private const val KEY_DEVICE_LABEL = "device_label"
        private const val KEY_WIFI_ONLY = "wifi_only"
        private const val KEY_REPORT_INTERVAL_MIN = "report_interval_minutes"
        private const val KEY_LAST_USAGE_QUERY_MS = "last_usage_query_ms"
        private const val KEY_USAGE_CARRY_OVER_STATE = "usage_carry_over_state"
        private const val KEY_LAST_SYNC_MS = "last_sync_ms"
        private const val KEY_LAST_PERIODIC_TICK_MS = "last_periodic_tick_ms"
        private const val KEY_LAST_SYNC_STATUS = "last_sync_status"
        private const val KEY_IS_PAIRED = "is_paired"
        private const val KEY_PAIRED_FP = "paired_key_fingerprint"
        private const val KEY_PAIRED_HW = "paired_hardware_backed"
        private const val KEY_LAST_SEQ = "last_seq"
        private const val KEY_ACTIVE_KEY_ALIAS = "active_key_alias"
        private const val KEY_UNLOCK_PUB_SPKI_B64 = "unlock_public_key_spki_b64"
        private const val KEY_DB_INTEGRITY_SEQ = "db_integrity_seq"
        private const val KEY_DB_INTEGRITY_DIGEST = "db_integrity_digest"
        private const val KEY_LAST_INTEGRITY_STATUS = "last_integrity_status"
        private const val KEY_PENDING_INTEGRITY_ALERTS = "pending_integrity_alerts"
        private const val KEY_USED_UNLOCK_NONCES = "used_unlock_nonces"
        private const val KEY_CLOCK_WALL_MS = "clock_baseline_wall_ms"
        private const val KEY_CLOCK_ELAPSED_MS = "clock_baseline_elapsed_ms"
        private const val KEY_CLOCK_BOOT_COUNT = "clock_baseline_boot_count"
        private const val KEY_UNLOCK_CLOCK_HIGH_WATER_MS = "unlock_clock_high_water_ms"
        private const val MAX_PENDING_ALERTS = 16
        private const val UNLOCK_NONCE_RETENTION_MS = 15L * 60L * 1000L
        private const val CORRUPT_ALERTS_SENTINEL =
            "PhoneMon detected corrupt pending integrity alert storage."
        private const val OVERFLOW_ALERT =
            "PhoneMon dropped older integrity alerts after queue overflow."
    }
}
