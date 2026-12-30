package com.phonemon.app.storage

import android.content.ContentValues
import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import android.util.Log
import com.phonemon.app.core.AppSessionRecord
import com.phonemon.app.core.HeartbeatRecord
import com.phonemon.app.core.HotspotSessionRecord
import com.phonemon.app.core.MediaSessionRecord
import com.phonemon.app.core.PipSessionRecord
import com.phonemon.app.security.DatabaseIntegrity
import com.phonemon.app.security.DeviceKeyStore
import com.phonemon.app.security.RequestSigner
import java.io.IOException
import java.security.GeneralSecurityException

/**
 * Buffers session records in local SQLite storage until the server accepts them.
 * Seals unsynced records with an Android Keystore ECDSA P-256 signature on every mutation.
 */
class LocalDatabase(context: Context) : SQLiteOpenHelper(context, DB_NAME, null, DB_VERSION) {
    private val appContext = context.applicationContext ?: context
    private val config = AppConfig(appContext)
    private val keyStore = DeviceKeyStore()

    @Volatile
    private var verifiedBeforeWrite = false

    @Volatile
    private var pendingReseal = false
    override fun onConfigure(db: SQLiteDatabase) {
        super.onConfigure(db)
        // Enable WAL mode for concurrent reads. SQLite uses the default journal mode if WAL fails.
        db.enableWriteAheadLogging()
    }

    override fun onCreate(db: SQLiteDatabase) {
        db.execSQL(
            """
            CREATE TABLE app_sessions (
                id TEXT PRIMARY KEY,
                package_name TEXT NOT NULL,
                app_label TEXT NOT NULL,
                start_ms INTEGER NOT NULL,
                end_ms INTEGER NOT NULL,
                category TEXT NOT NULL,
                synced INTEGER NOT NULL DEFAULT 0
            )
            """.trimIndent()
        )
        db.execSQL(
            """
            CREATE TABLE pip_sessions (
                id TEXT PRIMARY KEY,
                pip_package TEXT NOT NULL,
                pip_app_label TEXT NOT NULL,
                under_package TEXT NOT NULL,
                under_app_label TEXT NOT NULL,
                start_ms INTEGER NOT NULL,
                end_ms INTEGER NOT NULL,
                source TEXT NOT NULL,
                synced INTEGER NOT NULL DEFAULT 0
            )
            """.trimIndent()
        )
        db.execSQL(
            """
            CREATE TABLE media_sessions (
                id TEXT PRIMARY KEY,
                package_name TEXT NOT NULL,
                app_label TEXT NOT NULL,
                start_ms INTEGER NOT NULL,
                end_ms INTEGER NOT NULL,
                screen_state TEXT NOT NULL,
                audio_output TEXT NOT NULL,
                media_title TEXT NOT NULL DEFAULT '',
                media_artist TEXT NOT NULL DEFAULT '',
                synced INTEGER NOT NULL DEFAULT 0
            )
            """.trimIndent()
        )
        createHeartbeatsTable(db)
        createHotspotTable(db)
        createIntegrityTable(db)
        createIndexes(db)
        createHeartbeatIndexes(db)
        createHotspotIndexes(db)
    }

    override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) {
        if (oldVersion < 2) {
            createIndexes(db)
        }
        if (oldVersion < 3) {
            createHeartbeatsTable(db)
            createHeartbeatIndexes(db)
        }
        if (oldVersion < 4) {
            createHotspotTable(db)
            createHotspotIndexes(db)
        }
        if (oldVersion < 5) {
            createIntegrityTable(db)
        }
        if (oldVersion < 6) {
            db.execSQL("ALTER TABLE media_sessions ADD COLUMN media_title TEXT NOT NULL DEFAULT ''")
            db.execSQL("ALTER TABLE media_sessions ADD COLUMN media_artist TEXT NOT NULL DEFAULT ''")
        }
        if (oldVersion < 7) {
            db.execSQL("ALTER TABLE heartbeats ADD COLUMN os_version TEXT NOT NULL DEFAULT ''")
        }
    }

    private fun createIntegrityTable(db: SQLiteDatabase) {
        db.execSQL(
            """
            CREATE TABLE IF NOT EXISTS db_integrity (
                id INTEGER PRIMARY KEY CHECK (id = 1),
                seq INTEGER NOT NULL,
                state_digest TEXT NOT NULL,
                signature_b64 TEXT NOT NULL,
                key_alias TEXT NOT NULL,
                key_fingerprint TEXT NOT NULL,
                updated_at_ms INTEGER NOT NULL
            )
            """.trimIndent()
        )
    }

    private fun createHotspotTable(db: SQLiteDatabase) {
        db.execSQL(
            """
            CREATE TABLE IF NOT EXISTS hotspot_sessions (
                id TEXT PRIMARY KEY,
                start_ms INTEGER NOT NULL,
                end_ms INTEGER NOT NULL,
                source TEXT NOT NULL,
                synced INTEGER NOT NULL DEFAULT 0
            )
            """.trimIndent()
        )
    }

    private fun createHotspotIndexes(db: SQLiteDatabase) {
        db.execSQL(
            "CREATE INDEX IF NOT EXISTS idx_hotspot_sessions_synced_start ON hotspot_sessions (synced, start_ms)"
        )
        db.execSQL(
            "CREATE INDEX IF NOT EXISTS idx_hotspot_sessions_synced_end ON hotspot_sessions (synced, end_ms)"
        )
    }

    private fun createHeartbeatsTable(db: SQLiteDatabase) {
        db.execSQL(
            """
            CREATE TABLE IF NOT EXISTS heartbeats (
                timestamp_ms INTEGER PRIMARY KEY,
                usage_access_granted INTEGER NOT NULL,
                notification_access_granted INTEGER NOT NULL,
                accessibility_enabled INTEGER NOT NULL,
                battery_opt_ignored INTEGER NOT NULL,
                app_version TEXT NOT NULL,
                android_sdk INTEGER NOT NULL,
                device_model TEXT NOT NULL,
                report_interval_minutes INTEGER NOT NULL DEFAULT 15,
                source TEXT NOT NULL DEFAULT 'periodic',
                os_version TEXT NOT NULL DEFAULT '',
                synced INTEGER NOT NULL DEFAULT 0
            )
            """.trimIndent()
        )
    }

    private fun createHeartbeatIndexes(db: SQLiteDatabase) {
        db.execSQL(
            "CREATE INDEX IF NOT EXISTS idx_heartbeats_synced_ts ON heartbeats (synced, timestamp_ms)"
        )
    }

    private fun createIndexes(db: SQLiteDatabase) {
        db.execSQL(
            "CREATE INDEX IF NOT EXISTS idx_app_sessions_synced_start ON app_sessions (synced, start_ms)"
        )
        db.execSQL(
            "CREATE INDEX IF NOT EXISTS idx_app_sessions_synced_end ON app_sessions (synced, end_ms)"
        )
        db.execSQL(
            "CREATE INDEX IF NOT EXISTS idx_pip_sessions_synced_start ON pip_sessions (synced, start_ms)"
        )
        db.execSQL(
            "CREATE INDEX IF NOT EXISTS idx_pip_sessions_synced_end ON pip_sessions (synced, end_ms)"
        )
        db.execSQL(
            "CREATE INDEX IF NOT EXISTS idx_media_sessions_synced_start ON media_sessions (synced, start_ms)"
        )
        db.execSQL(
            "CREATE INDEX IF NOT EXISTS idx_media_sessions_synced_end ON media_sessions (synced, end_ms)"
        )
    }

    @Synchronized
    fun insertAppSessions(sessions: List<AppSessionRecord>) {
        if (sessions.isEmpty()) return
        val db = writableDatabase
        ensureVerifiedBeforeMutationLocked(db)
        var seal: SealCommit? = null
        db.beginTransaction()
        try {
            for (s in sessions) {
                val cv = ContentValues().apply {
                    put("id", s.id)
                    put("package_name", s.packageName)
                    put("app_label", s.appLabel)
                    put("start_ms", s.startMs)
                    put("end_ms", s.endMs)
                    put("category", s.category)
                    put("synced", 0)
                }
                db.insertWithOnConflict("app_sessions", null, cv, SQLiteDatabase.CONFLICT_IGNORE)
            }
            pruneExcessUnsynced(db, "app_sessions")
            seal = sealDatabaseLocked(db)
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
        if (seal != null) {
            recordSealAfterCommit(seal)
        }
    }

    @Synchronized
    fun insertPipSession(s: PipSessionRecord) {
        val db = writableDatabase
        ensureVerifiedBeforeMutationLocked(db)
        var seal: SealCommit? = null
        db.beginTransaction()
        try {
            val cv = ContentValues().apply {
                put("id", s.id)
                put("pip_package", s.pipPackage)
                put("pip_app_label", s.pipAppLabel)
                put("under_package", s.underPackage)
                put("under_app_label", s.underAppLabel)
                put("start_ms", s.startMs)
                put("end_ms", s.endMs)
                put("source", s.source)
                put("synced", 0)
            }
            db.insertWithOnConflict("pip_sessions", null, cv, SQLiteDatabase.CONFLICT_IGNORE)
            pruneExcessUnsynced(db, "pip_sessions")
            seal = sealDatabaseLocked(db)
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
        if (seal != null) {
            recordSealAfterCommit(seal)
        }
    }

    @Synchronized
    fun insertMediaSessions(sessions: List<MediaSessionRecord>) {
        if (sessions.isEmpty()) return
        val db = writableDatabase
        ensureVerifiedBeforeMutationLocked(db)
        var seal: SealCommit? = null
        db.beginTransaction()
        try {
            for (s in sessions) {
                val cv = ContentValues().apply {
                    put("id", s.id)
                    put("package_name", s.packageName)
                    put("app_label", s.appLabel)
                    put("start_ms", s.startMs)
                    put("end_ms", s.endMs)
                    put("screen_state", s.screenState)
                    put("audio_output", s.audioOutput)
                    put("media_title", s.mediaTitle)
                    put("media_artist", s.mediaArtist)
                    put("synced", 0)
                }
                db.insertWithOnConflict("media_sessions", null, cv, SQLiteDatabase.CONFLICT_IGNORE)
            }
            pruneExcessUnsynced(db, "media_sessions")
            seal = sealDatabaseLocked(db)
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
        if (seal != null) {
            recordSealAfterCommit(seal)
        }
    }

    @Synchronized
    fun getPendingAppSessions(limit: Int = 2000, syncedState: Int = SYNCED_PENDING): List<AppSessionRecord> {
        val out = mutableListOf<AppSessionRecord>()
        readableDatabase.rawQuery(
            "SELECT id, package_name, app_label, start_ms, end_ms, category FROM app_sessions WHERE synced = ? ORDER BY end_ms ASC, start_ms ASC LIMIT ?",
            arrayOf(syncedState.toString(), limit.toString())
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    AppSessionRecord(
                        id = c.getString(0),
                        packageName = c.getString(1),
                        appLabel = c.getString(2),
                        startMs = c.getLong(3),
                        endMs = c.getLong(4),
                        category = c.getString(5)
                    )
                )
            }
        }
        return out
    }

    @Synchronized
    fun getPendingPipSessions(limit: Int = 1000, syncedState: Int = SYNCED_PENDING): List<PipSessionRecord> {
        val out = mutableListOf<PipSessionRecord>()
        readableDatabase.rawQuery(
            "SELECT id, pip_package, pip_app_label, under_package, under_app_label, start_ms, end_ms, source FROM pip_sessions WHERE synced = ? ORDER BY end_ms ASC, start_ms ASC LIMIT ?",
            arrayOf(syncedState.toString(), limit.toString())
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    PipSessionRecord(
                        id = c.getString(0),
                        pipPackage = c.getString(1),
                        pipAppLabel = c.getString(2),
                        underPackage = c.getString(3),
                        underAppLabel = c.getString(4),
                        startMs = c.getLong(5),
                        endMs = c.getLong(6),
                        source = c.getString(7)
                    )
                )
            }
        }
        return out
    }

    @Synchronized
    fun getPendingMediaSessions(limit: Int = 1000, syncedState: Int = SYNCED_PENDING): List<MediaSessionRecord> {
        val out = mutableListOf<MediaSessionRecord>()
        readableDatabase.rawQuery(
            "SELECT id, package_name, app_label, start_ms, end_ms, screen_state, audio_output, media_title, media_artist FROM media_sessions WHERE synced = ? ORDER BY end_ms ASC, start_ms ASC LIMIT ?",
            arrayOf(syncedState.toString(), limit.toString())
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    MediaSessionRecord(
                        id = c.getString(0),
                        packageName = c.getString(1),
                        appLabel = c.getString(2),
                        startMs = c.getLong(3),
                        endMs = c.getLong(4),
                        screenState = c.getString(5),
                        audioOutput = c.getString(6),
                        mediaTitle = c.getString(7),
                        mediaArtist = c.getString(8)
                    )
                )
            }
        }
        return out
    }

    @Synchronized
    fun insertHeartbeat(hb: HeartbeatRecord) {
        val db = writableDatabase
        ensureVerifiedBeforeMutationLocked(db)
        var seal: SealCommit? = null
        db.beginTransaction()
        try {
            val cv = ContentValues().apply {
                put("timestamp_ms", hb.timestampMs)
                put("usage_access_granted", if (hb.usageAccessGranted) 1 else 0)
                put("notification_access_granted", if (hb.notificationAccessGranted) 1 else 0)
                put("accessibility_enabled", if (hb.accessibilityEnabled) 1 else 0)
                put("battery_opt_ignored", if (hb.batteryOptIgnored) 1 else 0)
                put("app_version", hb.appVersion)
                put("android_sdk", hb.androidSdk)
                put("device_model", hb.deviceModel)
                put("report_interval_minutes", hb.reportIntervalMinutes)
                put("source", hb.source)
                put("os_version", hb.osVersion)
                put("synced", 0)
            }
            db.insertWithOnConflict("heartbeats", null, cv, SQLiteDatabase.CONFLICT_REPLACE)
            pruneExcessUnsyncedHeartbeats(db)
            seal = sealDatabaseLocked(db)
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
        if (seal != null) {
            recordSealAfterCommit(seal)
        }
    }

    @Synchronized
    fun getPendingHeartbeats(limit: Int = 500, syncedState: Int = SYNCED_PENDING): List<HeartbeatRecord> {
        val out = mutableListOf<HeartbeatRecord>()
        readableDatabase.rawQuery(
            """
            SELECT timestamp_ms, usage_access_granted, notification_access_granted,
                   accessibility_enabled, battery_opt_ignored, app_version, android_sdk,
                   device_model, report_interval_minutes, source, os_version
            FROM heartbeats
            WHERE synced = ?
            ORDER BY timestamp_ms ASC
            LIMIT ?
            """.trimIndent(),
            arrayOf(syncedState.toString(), limit.toString())
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    HeartbeatRecord(
                        timestampMs = c.getLong(0),
                        usageAccessGranted = c.getInt(1) != 0,
                        notificationAccessGranted = c.getInt(2) != 0,
                        accessibilityEnabled = c.getInt(3) != 0,
                        batteryOptIgnored = c.getInt(4) != 0,
                        appVersion = c.getString(5),
                        androidSdk = c.getInt(6),
                        deviceModel = c.getString(7),
                        reportIntervalMinutes = c.getInt(8),
                        source = c.getString(9),
                        osVersion = c.getString(10)
                    )
                )
            }
        }
        return out
    }

    @Synchronized
    fun insertHotspotSessions(sessions: List<HotspotSessionRecord>) {
        if (sessions.isEmpty()) return
        val db = writableDatabase
        ensureVerifiedBeforeMutationLocked(db)
        var seal: SealCommit? = null
        db.beginTransaction()
        try {
            for (h in sessions) {
                val cv = ContentValues().apply {
                    put("id", h.id)
                    put("start_ms", h.startMs)
                    put("end_ms", h.endMs)
                    put("source", h.source)
                    put("synced", 0)
                }
                db.insertWithOnConflict("hotspot_sessions", null, cv, SQLiteDatabase.CONFLICT_IGNORE)
            }
            pruneExcessUnsynced(db, "hotspot_sessions")
            seal = sealDatabaseLocked(db)
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
        if (seal != null) {
            recordSealAfterCommit(seal)
        }
    }

    @Synchronized
    fun getPendingHotspotSessions(limit: Int = 500, syncedState: Int = SYNCED_PENDING): List<HotspotSessionRecord> {
        val out = mutableListOf<HotspotSessionRecord>()
        readableDatabase.rawQuery(
            "SELECT id, start_ms, end_ms, source FROM hotspot_sessions WHERE synced = ? ORDER BY end_ms ASC, start_ms ASC LIMIT ?",
            arrayOf(syncedState.toString(), limit.toString())
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    HotspotSessionRecord(
                        id = c.getString(0),
                        startMs = c.getLong(1),
                        endMs = c.getLong(2),
                        source = c.getString(3)
                    )
                )
            }
        }
        return out
    }

    @Synchronized
    fun markSyncedAndPrune(
        appIds: List<String>,
        pipIds: List<String>,
        mediaIds: List<String>,
        heartbeatTimestamps: List<Long> = emptyList(),
        hotspotIds: List<String> = emptyList(),
        retainAfterMs: Long
    ) {
        val db = writableDatabase
        ensureVerifiedBeforeMutationLocked(db)
        var seal: SealCommit? = null
        db.beginTransaction()
        try {
            markTableSynced(db, "app_sessions", appIds)
            markTableSynced(db, "pip_sessions", pipIds)
            markTableSynced(db, "media_sessions", mediaIds)
            markTableSynced(db, "hotspot_sessions", hotspotIds)
            markHeartbeatsSynced(db, heartbeatTimestamps)

            // Delete synced rows older than retainAfterMs to bound local storage.
            val args = arrayOf(retainAfterMs.toString())
            db.delete("app_sessions", "synced = 1 AND end_ms < ?", args)
            db.delete("pip_sessions", "synced = 1 AND end_ms < ?", args)
            db.delete("media_sessions", "synced = 1 AND end_ms < ?", args)
            db.delete("hotspot_sessions", "synced = 1 AND end_ms < ?", args)
            db.delete("heartbeats", "synced = 1 AND timestamp_ms < ?", args)
            seal = sealDatabaseLocked(db)
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
        if (seal != null) {
            recordSealAfterCommit(seal)
        }
    }

    @Synchronized
    fun markHeldAndPrune(
        appIds: List<String>,
        pipIds: List<String>,
        mediaIds: List<String>,
        heartbeatTimestamps: List<Long> = emptyList(),
        hotspotIds: List<String> = emptyList(),
        retainAfterMs: Long
    ): Int {
        val db = writableDatabase
        ensureVerifiedBeforeMutationLocked(db)
        var seal: SealCommit? = null
        var pruned = 0
        db.beginTransaction()
        try {
            markTableSyncedState(db, "app_sessions", appIds, SYNCED_HELD)
            markTableSyncedState(db, "pip_sessions", pipIds, SYNCED_HELD)
            markTableSyncedState(db, "media_sessions", mediaIds, SYNCED_HELD)
            markTableSyncedState(db, "hotspot_sessions", hotspotIds, SYNCED_HELD)
            markHeartbeatsSyncedState(db, heartbeatTimestamps, SYNCED_HELD)

            // Bound held rows by retention window and row cap so a persistent protocol mismatch cannot fill disk.
            val args = arrayOf(retainAfterMs.toString())
            for (table in listOf("app_sessions", "pip_sessions", "media_sessions", "hotspot_sessions")) {
                pruned += db.delete(table, "synced = 2 AND end_ms < ?", args)
                pruned += pruneExcessHeldTable(db, table)
            }
            pruned += db.delete("heartbeats", "synced = 2 AND timestamp_ms < ?", args)
            pruned += pruneExcessHeldHeartbeats(db)
            seal = sealDatabaseLocked(db)
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
        if (seal != null) {
            recordSealAfterCommit(seal)
        }
        return pruned
    }

    @Synchronized
    fun markUnsyncedRowsBeforeAsSynced(cutoffMs: Long) {
        if (cutoffMs <= 0L) return
        val db = writableDatabase
        ensureVerifiedBeforeMutationLocked(db)
        var seal: SealCommit? = null
        db.beginTransaction()
        try {
            var updated = 0
            val cv = ContentValues().apply { put("synced", 1) }
            val args = arrayOf(cutoffMs.toString())
            for (table in listOf("app_sessions", "pip_sessions", "media_sessions", "hotspot_sessions")) {
                updated += db.update(table, cv, "synced IN (0, 2) AND end_ms <= ?", args)
            }
            updated += db.update("heartbeats", cv, "synced IN (0, 2) AND timestamp_ms <= ?", args)
            if (updated > 0) {
                seal = sealDatabaseLocked(db)
            }
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
        if (seal != null) {
            recordSealAfterCommit(seal)
        }
    }

    @Synchronized
    fun getAppSessionsInRange(startMs: Long, endMs: Long): List<AppSessionRecord> {
        val out = mutableListOf<AppSessionRecord>()
        readableDatabase.rawQuery(
            "SELECT id, package_name, app_label, start_ms, end_ms, category FROM app_sessions WHERE end_ms > ? AND start_ms < ? ORDER BY start_ms ASC",
            arrayOf(startMs.toString(), endMs.toString())
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    AppSessionRecord(
                        id = c.getString(0),
                        packageName = c.getString(1),
                        appLabel = c.getString(2),
                        startMs = c.getLong(3),
                        endMs = c.getLong(4),
                        category = c.getString(5)
                    )
                )
            }
        }
        return out
    }

    @Synchronized
    fun getPipSessionsInRange(startMs: Long, endMs: Long): List<PipSessionRecord> {
        val out = mutableListOf<PipSessionRecord>()
        readableDatabase.rawQuery(
            "SELECT id, pip_package, pip_app_label, under_package, under_app_label, start_ms, end_ms, source FROM pip_sessions WHERE end_ms > ? AND start_ms < ? ORDER BY start_ms ASC",
            arrayOf(startMs.toString(), endMs.toString())
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    PipSessionRecord(
                        id = c.getString(0),
                        pipPackage = c.getString(1),
                        pipAppLabel = c.getString(2),
                        underPackage = c.getString(3),
                        underAppLabel = c.getString(4),
                        startMs = c.getLong(5),
                        endMs = c.getLong(6),
                        source = c.getString(7)
                    )
                )
            }
        }
        return out
    }

    /**
     * Queries locked-screen media intervals for the local activity view without loading titles or artists.
     */
    @Synchronized
    fun getLockedMediaSessionsInRange(startMs: Long, endMs: Long): List<MediaSessionRecord> {
        val out = mutableListOf<MediaSessionRecord>()
        readableDatabase.rawQuery(
            "SELECT id, package_name, app_label, start_ms, end_ms, screen_state, audio_output FROM media_sessions WHERE screen_state = 'locked' AND end_ms > ? AND start_ms < ? ORDER BY start_ms ASC",
            arrayOf(startMs.toString(), endMs.toString())
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    MediaSessionRecord(
                        id = c.getString(0),
                        packageName = c.getString(1),
                        appLabel = c.getString(2),
                        startMs = c.getLong(3),
                        endMs = c.getLong(4),
                        screenState = c.getString(5),
                        audioOutput = c.getString(6)
                    )
                )
            }
        }
        return out
    }

    @Synchronized
    fun pendingCount(): Int {
        var total = 0
        for (table in listOf("app_sessions", "pip_sessions", "media_sessions", "hotspot_sessions", "heartbeats")) {
            readableDatabase.rawQuery("SELECT COUNT(*) FROM $table WHERE synced IN (0, 2)", null).use { c ->
                if (c.moveToFirst()) total += c.getInt(0)
            }
        }
        return total
    }

    private fun markHeartbeatsSynced(db: SQLiteDatabase, timestamps: List<Long>) {
        markHeartbeatsSyncedState(db, timestamps, SYNCED_DONE)
    }

    private fun markHeartbeatsSyncedState(db: SQLiteDatabase, timestamps: List<Long>, state: Int) {
        if (timestamps.isEmpty()) return
        val cv = ContentValues().apply { put("synced", state) }
        for (chunk in timestamps.chunked(UPDATE_CHUNK_SIZE)) {
            val placeholders = chunk.joinToString(",") { "?" }
            db.update("heartbeats", cv, "timestamp_ms IN ($placeholders)", chunk.map { it.toString() }.toTypedArray())
        }
    }

    private fun pruneExcessUnsyncedHeartbeats(db: SQLiteDatabase) {
        val unsyncedCount = db.rawQuery(
            "SELECT COUNT(*) FROM heartbeats WHERE synced = 0",
            null
        ).use { c ->
            if (c.moveToFirst()) c.getInt(0) else 0
        }
        val excess = unsyncedCount - MAX_UNSYNCED_ROWS_PER_TABLE
        if (excess <= 0) return
        // Delete oldest unsynced heartbeats to cap disk usage during extended offline periods.
        db.execSQL(
            """
            DELETE FROM heartbeats
            WHERE timestamp_ms IN (
                SELECT timestamp_ms FROM heartbeats
                WHERE synced = 0
                ORDER BY timestamp_ms ASC
                LIMIT ?
            )
            """.trimIndent(),
            arrayOf(excess)
        )
    }

    private fun markTableSynced(db: SQLiteDatabase, table: String, ids: List<String>) {
        markTableSyncedState(db, table, ids, SYNCED_DONE)
    }

    private fun markTableSyncedState(db: SQLiteDatabase, table: String, ids: List<String>, state: Int) {
        if (ids.isEmpty()) return
        val cv = ContentValues().apply { put("synced", state) }
        for (chunk in ids.chunked(UPDATE_CHUNK_SIZE)) {
            val placeholders = chunk.joinToString(",") { "?" }
            db.update(table, cv, "id IN ($placeholders)", chunk.toTypedArray())
        }
    }

    private fun pruneExcessHeldTable(db: SQLiteDatabase, table: String): Int {
        val count = db.rawQuery("SELECT COUNT(*) FROM $table WHERE synced = 2", null).use { c ->
            if (c.moveToFirst()) c.getInt(0) else 0
        }
        val excess = count - MAX_HELD_ROWS_PER_TABLE
        if (excess <= 0) return 0
        db.execSQL(
            """
            DELETE FROM $table
            WHERE id IN (
                SELECT id FROM $table
                WHERE synced = 2
                ORDER BY end_ms ASC
                LIMIT ?
            )
            """.trimIndent(),
            arrayOf(excess)
        )
        return excess
    }

    private fun pruneExcessHeldHeartbeats(db: SQLiteDatabase): Int {
        val count = db.rawQuery("SELECT COUNT(*) FROM heartbeats WHERE synced = 2", null).use { c ->
            if (c.moveToFirst()) c.getInt(0) else 0
        }
        val excess = count - MAX_HELD_ROWS_PER_TABLE
        if (excess <= 0) return 0
        db.execSQL(
            """
            DELETE FROM heartbeats
            WHERE timestamp_ms IN (
                SELECT timestamp_ms FROM heartbeats
                WHERE synced = 2
                ORDER BY timestamp_ms ASC
                LIMIT ?
            )
            """.trimIndent(),
            arrayOf(excess)
        )
        return excess
    }

    private fun pruneExcessUnsynced(db: SQLiteDatabase, table: String) {
        val unsyncedCount = db.rawQuery(
            "SELECT COUNT(*) FROM $table WHERE synced = 0",
            null
        ).use { c ->
            if (c.moveToFirst()) c.getInt(0) else 0
        }
        val excess = unsyncedCount - MAX_UNSYNCED_ROWS_PER_TABLE
        if (excess <= 0) return
        // Delete oldest unsynced rows to cap disk usage during extended offline periods.
        db.execSQL(
            """
            DELETE FROM $table
            WHERE id IN (
                SELECT id FROM $table
                WHERE synced = 0
                ORDER BY start_ms ASC
                LIMIT ?
            )
            """.trimIndent(),
            arrayOf(excess)
        )
    }

    private data class VerificationOutcome(
        val result: DatabaseIntegrity.IntegrityResult,
        val verifiedCryptographically: Boolean
    )

    @Synchronized
    fun verifyIntegrity(): DatabaseIntegrity.IntegrityResult {
        val db = writableDatabase
        val outcome = verifyIntegrityLocked(db)
        verifiedBeforeWrite = outcome.verifiedCryptographically
        return outcome.result
    }

    private fun ensureVerifiedBeforeMutationLocked(db: SQLiteDatabase) {
        if (!verifiedBeforeWrite) {
            val outcome = verifyIntegrityLocked(db)
            verifiedBeforeWrite = outcome.verifiedCryptographically
        }
    }

    private fun verifyIntegrityLocked(db: SQLiteDatabase): VerificationOutcome {
        val sealRow = readIntegrityRowLocked(db)
        if (pendingReseal) {
            // Local rows changed while Android Keystore was unavailable. Reseal cleanly when Keystore recovers.
            val recoveredSeal = resealInTransactionLocked(db)
            if (recoveredSeal == null) {
                config.lastIntegrityStatus = "Keystore unavailable"
                return VerificationOutcome(
                    DatabaseIntegrity.IntegrityResult.Valid(sealRow?.seq ?: 0L),
                    verifiedCryptographically = false
                )
            }
            val hwTag = if (config.isPaired && config.pairedHardwareBacked) "HW key" else "Keystore"
            config.lastIntegrityStatus = "Verified ($hwTag, seq=${recoveredSeal.seq})"
            return VerificationOutcome(
                DatabaseIntegrity.IntegrityResult.Valid(recoveredSeal.seq),
                verifiedCryptographically = true
            )
        }

        if (sealRow == null) {
            if (config.dbIntegritySeq > 0L) {
                val reason = "The database integrity seal is missing."
                config.addPendingIntegrityAlert(reason)
                config.lastIntegrityStatus = "TAMPERED: $reason"
                val resealed = resealInTransactionLocked(db)
                return VerificationOutcome(
                    DatabaseIntegrity.IntegrityResult.Tampered(reason),
                    verifiedCryptographically = (resealed != null)
                )
            }
            // Create the initial hardware-signed seal for a fresh or newly upgraded v5 database.
            val initialSeal = resealInTransactionLocked(db)
            if (initialSeal == null) {
                config.lastIntegrityStatus = "Keystore unavailable"
                return VerificationOutcome(
                    DatabaseIntegrity.IntegrityResult.Valid(0L),
                    verifiedCryptographically = false
                )
            }
            config.lastIntegrityStatus = "Verified (seq=${initialSeal.seq})"
            return VerificationOutcome(
                DatabaseIntegrity.IntegrityResult.Valid(initialSeal.seq),
                verifiedCryptographically = true
            )
        }

        val actualDigest = computeCurrentDigestLocked(db, sealRow.seq)
        val sigBytes = try {
            RequestSigner.decodeBase64(sealRow.signatureB64)
        } catch (_: Exception) {
            // Treat malformed Base64 as an invalid signature during verification.
            ByteArray(0)
        }
        val pubKey = try {
            keyStore.getPublicKeyOrThrow(sealRow.keyAlias)
        } catch (e: GeneralSecurityException) {
            Log.e(TAG, "Cannot load database signing key from keystore.", e)
            config.addPendingIntegrityAlert(KEYSTORE_VERIFY_ALERT)
            config.lastIntegrityStatus = "Keystore unavailable"
            return VerificationOutcome(
                DatabaseIntegrity.IntegrityResult.Valid(sealRow.seq),
                verifiedCryptographically = false
            )
        } catch (e: IOException) {
            Log.e(TAG, "Cannot load database signing key from keystore.", e)
            config.addPendingIntegrityAlert(KEYSTORE_VERIFY_ALERT)
            config.lastIntegrityStatus = "Keystore unavailable"
            return VerificationOutcome(
                DatabaseIntegrity.IntegrityResult.Valid(sealRow.seq),
                verifiedCryptographically = false
            )
        } catch (e: RuntimeException) {
            Log.e(TAG, "Cannot load database signing key from keystore.", e)
            config.addPendingIntegrityAlert(KEYSTORE_VERIFY_ALERT)
            config.lastIntegrityStatus = "Keystore unavailable"
            return VerificationOutcome(
                DatabaseIntegrity.IntegrityResult.Valid(sealRow.seq),
                verifiedCryptographically = false
            )
        }

        val expectedSeq = config.dbIntegritySeq
        val expectedDigest = config.dbIntegrityDigest
        if (sealRow.seq == expectedSeq &&
            expectedDigest.isNotEmpty() &&
            !sealRow.stateDigest.equals(expectedDigest, ignoreCase = true)
        ) {
            val reason = "The database seal digest does not match the recorded digest."
            config.addPendingIntegrityAlert(reason)
            config.lastIntegrityStatus = "TAMPERED: $reason"
            val resealed = resealInTransactionLocked(db)
            return VerificationOutcome(
                DatabaseIntegrity.IntegrityResult.Tampered(reason),
                verifiedCryptographically = (resealed != null)
            )
        }

        val result = DatabaseIntegrity.verifySeal(
            sealedSeq = sealRow.seq,
            expectedMinSeq = expectedSeq,
            sealedDigestHex = sealRow.stateDigest,
            actualDigestHex = actualDigest,
            signatureDer = sigBytes,
            publicKey = pubKey,
            expectedKeyFingerprint = sealRow.keyFingerprint
        )
        if (result is DatabaseIntegrity.IntegrityResult.Tampered &&
            !sealRow.stateDigest.equals(actualDigest, ignoreCase = true) &&
            sealRow.seq == expectedSeq
        ) {
            // Accept valid v6 or v5 seals after schema upgrades and reseal cleanly with the v7 digest.
            for ((incMedia, incOs) in listOf(true to false, false to false)) {
                val legacyDigest = computeCurrentDigestLocked(
                    db,
                    sealRow.seq,
                    includeMediaMetadata = incMedia,
                    includeHeartbeatOsVersion = incOs
                )
                val legacyResult = DatabaseIntegrity.verifySeal(
                    sealedSeq = sealRow.seq,
                    expectedMinSeq = expectedSeq,
                    sealedDigestHex = sealRow.stateDigest,
                    actualDigestHex = legacyDigest,
                    signatureDer = sigBytes,
                    publicKey = pubKey,
                    expectedKeyFingerprint = sealRow.keyFingerprint
                )
                if (legacyResult is DatabaseIntegrity.IntegrityResult.Valid) {
                    val upgradedSeal = resealInTransactionLocked(db)
                    if (upgradedSeal == null) {
                        config.lastIntegrityStatus = "Keystore unavailable"
                        return VerificationOutcome(
                            DatabaseIntegrity.IntegrityResult.Valid(legacyResult.seq),
                            verifiedCryptographically = false
                        )
                    }
                    val hwTag = if (config.isPaired && config.pairedHardwareBacked) "HW key" else "Keystore"
                    config.lastIntegrityStatus = "Verified ($hwTag, seq=${upgradedSeal.seq})"
                    return VerificationOutcome(
                        DatabaseIntegrity.IntegrityResult.Valid(upgradedSeal.seq),
                        verifiedCryptographically = true
                    )
                }
            }
        }
        return when (result) {
            is DatabaseIntegrity.IntegrityResult.Valid -> {
                if (sealRow.seq > expectedSeq || expectedDigest.isEmpty()) {
                    recordSealAfterCommit(SealCommit(sealRow.seq, sealRow.stateDigest))
                }
                val hwTag = if (config.isPaired && config.pairedHardwareBacked) "HW key" else "Keystore"
                config.lastIntegrityStatus = "Verified ($hwTag, seq=${result.seq})"
                VerificationOutcome(result, verifiedCryptographically = true)
            }
            is DatabaseIntegrity.IntegrityResult.Tampered -> {
                config.addPendingIntegrityAlert(result.reason)
                config.lastIntegrityStatus = "TAMPERED: ${result.reason}"
                val resealed = resealInTransactionLocked(db)
                VerificationOutcome(result, verifiedCryptographically = (resealed != null))
            }
        }
    }

    @Synchronized
    fun clearAllTelemetry(reseal: Boolean = true) {
        val db = writableDatabase
        var sealCommit: SealCommit? = null
        db.beginTransaction()
        try {
            db.delete("app_sessions", null, null)
            db.delete("pip_sessions", null, null)
            db.delete("media_sessions", null, null)
            db.delete("hotspot_sessions", null, null)
            db.delete("heartbeats", null, null)
            if (reseal) {
                sealCommit = sealDatabaseLocked(db)
            } else {
                db.delete("db_integrity", null, null)
            }
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
        if (reseal) {
            verifiedBeforeWrite = (sealCommit != null)
            sealCommit?.let { recordSealAfterCommit(it) }
        } else {
            verifiedBeforeWrite = false
            pendingReseal = false
        }
    }

    @Synchronized
    fun reseal(): Boolean {
        return resealInTransactionLocked(writableDatabase) != null
    }

    private data class SealCommit(
        val seq: Long,
        val digest: String
    )

    private data class IntegrityRow(
        val seq: Long,
        val stateDigest: String,
        val signatureB64: String,
        val keyAlias: String,
        val keyFingerprint: String
    )

    private fun readIntegrityRowLocked(db: SQLiteDatabase): IntegrityRow? {
        db.rawQuery(
            "SELECT seq, state_digest, signature_b64, key_alias, key_fingerprint FROM db_integrity WHERE id = 1",
            null
        ).use { c ->
            if (!c.moveToFirst()) return null
            return IntegrityRow(
                seq = c.getLong(0),
                stateDigest = c.getString(1),
                signatureB64 = c.getString(2),
                keyAlias = c.getString(3),
                keyFingerprint = c.getString(4)
            )
        }
    }

    private fun resealInTransactionLocked(db: SQLiteDatabase): SealCommit? {
        var seal: SealCommit? = null
        db.beginTransaction()
        try {
            seal = sealDatabaseLocked(db)
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
        if (seal != null) {
            recordSealAfterCommit(seal)
        }
        return seal
    }

    private fun recordSealAfterCommit(seal: SealCommit) {
        pendingReseal = false
        try {
            config.recordDbIntegritySeal(seal.seq, seal.digest)
        } catch (e: IOException) {
            // SQLite already committed the seal row. Log the config mirror failure instead of aborting.
            Log.e(TAG, "Cannot save database integrity seal to AppConfig.", e)
        }
    }

    private fun sealDatabaseLocked(db: SQLiteDatabase): SealCommit? {
        val currentDbSeq = readIntegrityRowLocked(db)?.seq ?: 0L
        val nextSeq = maxOf(currentDbSeq, config.dbIntegritySeq) + 1L
        val digest = computeCurrentDigestLocked(db, nextSeq)
        val payload = DatabaseIntegrity.canonicalSealPayload(nextSeq, digest)

        return try {
            val (alias, fingerprint) = selectIntegrityKeyAlias()
            val sig = keyStore.sign(payload, alias)
            val sigB64 = RequestSigner.encodeBase64(sig)
            val cv = ContentValues().apply {
                put("id", 1)
                put("seq", nextSeq)
                put("state_digest", digest)
                put("signature_b64", sigB64)
                put("key_alias", alias)
                put("key_fingerprint", fingerprint)
                put("updated_at_ms", System.currentTimeMillis())
            }
            db.insertWithOnConflict("db_integrity", null, cv, SQLiteDatabase.CONFLICT_REPLACE)
            SealCommit(nextSeq, digest)
        } catch (e: Exception) {
            // Keep telemetry writes working when Android Keystore is temporarily unavailable.
            // Mark pendingReseal so the next verify/write reseals cleanly instead of reporting tampering.
            Log.e(TAG, "Cannot sign local database integrity seal.", e)
            pendingReseal = true
            verifiedBeforeWrite = false
            try {
                config.addPendingIntegrityAlert(KEYSTORE_VERIFY_ALERT)
                config.lastIntegrityStatus = "Keystore unavailable"
            } catch (cfgErr: Exception) {
                Log.e(TAG, "Cannot record keystore alert in AppConfig.", cfgErr)
            }
            null
        }
    }

    private fun selectIntegrityKeyAlias(): Pair<String, String> {
        if (config.isPaired && keyStore.hasKey(config.activeKeyAlias)) {
            return config.activeKeyAlias to config.pairedKeyFingerprint
        }
        val mat = keyStore.getOrCreateIntegrityKey()
        return DeviceKeyStore.DB_INTEGRITY_KEY_ALIAS to mat.fingerprintHex
    }

    private fun computeCurrentDigestLocked(
        db: SQLiteDatabase,
        seq: Long,
        includeMediaMetadata: Boolean = true,
        includeHeartbeatOsVersion: Boolean = true
    ): String {
        val apps = queryUnsyncedAppsLocked(db)
        val pips = queryUnsyncedPipsLocked(db)
        val media = queryUnsyncedMediaLocked(db)
        val hotspots = queryUnsyncedHotspotsLocked(db)
        val heartbeats = queryUnsyncedHeartbeatsLocked(db)
        val heldKeys = queryHeldRowKeysLocked(db)
        return DatabaseIntegrity.computeStateDigest(
            seq = seq,
            apps = apps,
            pips = pips,
            media = media,
            hotspots = hotspots,
            heartbeats = heartbeats,
            includeMediaMetadata = includeMediaMetadata,
            includeHeartbeatOsVersion = includeHeartbeatOsVersion,
            heldRowKeys = heldKeys
        )
    }

    private fun queryHeldRowKeysLocked(db: SQLiteDatabase): List<String> {
        val out = mutableListOf<String>()
        for (table in listOf("app_sessions", "pip_sessions", "media_sessions", "hotspot_sessions")) {
            db.rawQuery("SELECT id FROM $table WHERE synced = 2 ORDER BY id ASC", null).use { c ->
                while (c.moveToNext()) {
                    out.add("$table:${c.getString(0)}")
                }
            }
        }
        db.rawQuery("SELECT timestamp_ms FROM heartbeats WHERE synced = 2 ORDER BY timestamp_ms ASC", null).use { c ->
            while (c.moveToNext()) {
                out.add("heartbeats:${c.getLong(0)}")
            }
        }
        return out
    }

    private fun queryUnsyncedAppsLocked(db: SQLiteDatabase): List<AppSessionRecord> {
        val out = mutableListOf<AppSessionRecord>()
        db.rawQuery(
            "SELECT id, package_name, app_label, start_ms, end_ms, category FROM app_sessions WHERE synced IN (0, 2) ORDER BY id ASC",
            null
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    AppSessionRecord(
                        id = c.getString(0),
                        packageName = c.getString(1),
                        appLabel = c.getString(2),
                        startMs = c.getLong(3),
                        endMs = c.getLong(4),
                        category = c.getString(5)
                    )
                )
            }
        }
        return out
    }

    private fun queryUnsyncedPipsLocked(db: SQLiteDatabase): List<PipSessionRecord> {
        val out = mutableListOf<PipSessionRecord>()
        db.rawQuery(
            "SELECT id, pip_package, pip_app_label, under_package, under_app_label, start_ms, end_ms, source FROM pip_sessions WHERE synced IN (0, 2) ORDER BY id ASC",
            null
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    PipSessionRecord(
                        id = c.getString(0),
                        pipPackage = c.getString(1),
                        pipAppLabel = c.getString(2),
                        underPackage = c.getString(3),
                        underAppLabel = c.getString(4),
                        startMs = c.getLong(5),
                        endMs = c.getLong(6),
                        source = c.getString(7)
                    )
                )
            }
        }
        return out
    }

    private fun queryUnsyncedMediaLocked(db: SQLiteDatabase): List<MediaSessionRecord> {
        val out = mutableListOf<MediaSessionRecord>()
        db.rawQuery(
            "SELECT id, package_name, app_label, start_ms, end_ms, screen_state, audio_output, media_title, media_artist FROM media_sessions WHERE synced IN (0, 2) ORDER BY id ASC",
            null
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    MediaSessionRecord(
                        id = c.getString(0),
                        packageName = c.getString(1),
                        appLabel = c.getString(2),
                        startMs = c.getLong(3),
                        endMs = c.getLong(4),
                        screenState = c.getString(5),
                        audioOutput = c.getString(6),
                        mediaTitle = c.getString(7),
                        mediaArtist = c.getString(8)
                    )
                )
            }
        }
        return out
    }

    private fun queryUnsyncedHotspotsLocked(db: SQLiteDatabase): List<HotspotSessionRecord> {
        val out = mutableListOf<HotspotSessionRecord>()
        db.rawQuery(
            "SELECT id, start_ms, end_ms, source FROM hotspot_sessions WHERE synced IN (0, 2) ORDER BY id ASC",
            null
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    HotspotSessionRecord(
                        id = c.getString(0),
                        startMs = c.getLong(1),
                        endMs = c.getLong(2),
                        source = c.getString(3)
                    )
                )
            }
        }
        return out
    }

    private fun queryUnsyncedHeartbeatsLocked(db: SQLiteDatabase): List<HeartbeatRecord> {
        val out = mutableListOf<HeartbeatRecord>()
        db.rawQuery(
            """
            SELECT timestamp_ms, usage_access_granted, notification_access_granted,
                   accessibility_enabled, battery_opt_ignored, app_version, android_sdk,
                   device_model, report_interval_minutes, source, os_version
            FROM heartbeats
            WHERE synced IN (0, 2)
            ORDER BY timestamp_ms ASC
            """.trimIndent(),
            null
        ).use { c ->
            while (c.moveToNext()) {
                out.add(
                    HeartbeatRecord(
                        timestampMs = c.getLong(0),
                        usageAccessGranted = c.getInt(1) != 0,
                        notificationAccessGranted = c.getInt(2) != 0,
                        accessibilityEnabled = c.getInt(3) != 0,
                        batteryOptIgnored = c.getInt(4) != 0,
                        appVersion = c.getString(5),
                        androidSdk = c.getInt(6),
                        deviceModel = c.getString(7),
                        reportIntervalMinutes = c.getInt(8),
                        source = c.getString(9),
                        osVersion = c.getString(10)
                    )
                )
            }
        }
        return out
    }

    companion object {
        const val SYNCED_PENDING = 0
        const val SYNCED_DONE = 1
        const val SYNCED_HELD = 2

        private const val TAG = "LocalDatabase"
        private const val DB_NAME = "phonemon_local.db"
        private const val DB_VERSION = 7
        private const val UPDATE_CHUNK_SIZE = 500
        private const val MAX_UNSYNCED_ROWS_PER_TABLE = 20_000
        private const val MAX_HELD_ROWS_PER_TABLE = 5_000
        private const val KEYSTORE_VERIFY_ALERT =
            "PhoneMon could not verify local database seal with device keystore."
    }
}
