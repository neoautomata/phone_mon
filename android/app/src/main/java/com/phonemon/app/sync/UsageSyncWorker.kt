package com.phonemon.app.sync

import android.app.KeyguardManager
import android.app.usage.UsageEvents
import android.app.usage.UsageStatsManager
import android.content.Context
import android.content.pm.PackageManager
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.Build
import android.os.PowerManager
import android.os.SystemClock
import android.provider.Settings
import androidx.work.Constraints
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.NetworkType
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import com.phonemon.app.PhoneMonApp
import com.phonemon.app.core.HeartbeatRecord
import com.phonemon.app.core.ReportBatchPayload
import com.phonemon.app.core.UsageEventParser
import com.phonemon.app.security.ClientCertStore
import com.phonemon.app.security.ClockJumpDetector
import com.phonemon.app.security.DeviceKeyStore
import com.phonemon.app.security.MtlsSslContextBuilder
import com.phonemon.app.security.RequestSigner
import com.phonemon.app.service.MediaMonitorService
import com.phonemon.app.service.PermissionHelper
import com.phonemon.app.service.PipAccessibilityService
import com.phonemon.app.storage.AppConfig
import com.phonemon.app.storage.ConfigValidator
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.security.GeneralSecurityException
import java.util.UUID
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

object SyncScheduler {
    private const val WORK_NAME = "phonemon_periodic_sync"

    fun ensureScheduled(context: Context) {
        val config = AppConfig(context)
        val intervalMinutes = config.reportIntervalMinutes.toLong()
        // Omit the network constraint so the worker records local heartbeats and usage events offline.
        val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.NOT_REQUIRED)
            .build()

        val req = PeriodicWorkRequestBuilder<UsageSyncWorker>(intervalMinutes, TimeUnit.MINUTES)
            .setConstraints(constraints)
            .build()

        WorkManager.getInstance(context).enqueueUniquePeriodicWork(
            WORK_NAME,
            ExistingPeriodicWorkPolicy.UPDATE,
            req
        )
    }

    fun cancel(context: Context) {
        WorkManager.getInstance(context).cancelUniqueWork(WORK_NAME)
    }
}

class UsageSyncWorker(
    appContext: Context,
    params: WorkerParameters
) : Worker(appContext, params) {

    override fun doWork(): Result {
        val outcome = SyncRunner.runPeriodicTick(applicationContext)
        return if (outcome.kind == SyncOutcomeKind.TRANSIENT_FAILURE) {
            Result.retry()
        } else {
            Result.success()
        }
    }
}

object SyncRunner {
    data class Outcome(
        val success: Boolean,
        val message: String,
        val kind: SyncOutcomeKind = if (success) SyncOutcomeKind.SUCCESS else SyncOutcomeKind.TRANSIENT_FAILURE
    )

    private val syncInProgress = AtomicBoolean(false)
    private val collectionLock = Any()
    private val networkLock = Any()
    private val clockCheckLock = Any()
    private val JSON_MEDIA = "application/json; charset=utf-8".toMediaType()
    private const val SEVEN_DAYS_MS = 7L * 24L * 60L * 60L * 1000L
    private const val INITIAL_LOOKBACK_MS = 24L * 60L * 60L * 1000L
    private const val APP_BATCH_LIMIT = 500
    private const val PIP_BATCH_LIMIT = 250
    private const val MEDIA_BATCH_LIMIT = 250
    private const val HOTSPOT_BATCH_LIMIT = 250
    private const val HEARTBEAT_BATCH_LIMIT = 500
    private const val MAX_PAGES_PER_RUN = 20

    fun recordLocalHeartbeat(
        context: Context,
        source: String = "periodic",
        nowMs: Long = System.currentTimeMillis()
    ): HeartbeatRecord {
        val config = AppConfig(context)
        val hb = buildHeartbeatRecord(context, config, source, nowMs)
        (context.applicationContext as PhoneMonApp).database.insertHeartbeat(hb)
        return hb
    }

    private fun buildHeartbeatRecord(
        context: Context,
        config: AppConfig,
        source: String,
        nowMs: Long
    ): HeartbeatRecord {
        val appVersion = try {
            context.packageManager.getPackageInfo(context.packageName, 0).versionName ?: "1.0.0"
        } catch (_: PackageManager.NameNotFoundException) {
            // Use the default version when PackageManager cannot find this package.
            "1.0.0"
        }
        return HeartbeatRecord(
            timestampMs = nowMs,
            usageAccessGranted = PermissionHelper.isUsageAccessGranted(context),
            notificationAccessGranted = PermissionHelper.isNotificationAccessGranted(context),
            accessibilityEnabled = PermissionHelper.isAccessibilityServiceEnabled(context),
            batteryOptIgnored = PermissionHelper.isBatteryOptimizationIgnored(context),
            appVersion = appVersion,
            androidSdk = Build.VERSION.SDK_INT,
            deviceModel = Build.MODEL,
            reportIntervalMinutes = config.reportIntervalMinutes,
            source = source
        )
    }

    fun canUploadNow(context: Context, wifiOnly: Boolean): Boolean {
        val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
            ?: return false
        val network = cm.activeNetwork ?: return false
        val caps = cm.getNetworkCapabilities(network) ?: return false
        if (!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)) {
            return false
        }
        if (wifiOnly && !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED)) {
            return false
        }
        return true
    }

    fun runPeriodicTick(context: Context): Outcome {
        val config = AppConfig(context)
        val nowMs = System.currentTimeMillis()
        try {
            collectLocalSnapshot(context, source = "periodic", nowMs = nowMs)
        } catch (e: Exception) {
            val msg = SyncProtocol.truncateStatus("Local collection error: ${e.javaClass.simpleName}: ${e.message}")
            config.lastSyncStatus = msg
            return Outcome(false, msg, SyncOutcomeKind.TRANSIENT_FAILURE)
        }

        if (!canUploadNow(context, config.wifiOnly)) {
            val msg = "Saved local heartbeat. Waiting for an allowed network."
            config.lastSyncStatus = msg
            return Outcome(true, msg, SyncOutcomeKind.SUCCESS)
        }
        // Keep connectivity pings and data reports separate: ping records live server check-in first.
        ping(context)
        return syncOnce(context, recordHeartbeat = false)
    }

    fun checkWallClockJump(context: Context, wallNowMs: Long = System.currentTimeMillis()) {
        checkWallClockJump(context, AppConfig(context), wallNowMs)
    }

    private fun checkWallClockJump(context: Context, config: AppConfig, wallNowMs: Long) {
        synchronized(clockCheckLock) {
            val elapsedNowMs = SystemClock.elapsedRealtime()
            val bootCount = try {
                Settings.Global.getInt(context.contentResolver, Settings.Global.BOOT_COUNT, -1)
            } catch (_: Exception) {
                // Return -1 when Android blocks BOOT_COUNT reads from unprivileged apps.
                -1
            }
            val res = ClockJumpDetector.evaluate(
                previous = config.loadClockBaseline(),
                wallNowMs = wallNowMs,
                elapsedNowMs = elapsedNowMs,
                bootCount = bootCount
            )
            when (res) {
                is ClockJumpDetector.CheckResult.Ok -> config.saveClockBaseline(res.nextBaseline)
                is ClockJumpDetector.CheckResult.JumpDetected -> {
                    config.addPendingIntegrityAlert(res.reason)
                    config.saveClockBaseline(res.nextBaseline)
                }
            }
        }
    }

    private fun collectLocalSnapshot(context: Context, source: String, nowMs: Long) {
        synchronized(collectionLock) {
            (context.applicationContext as PhoneMonApp).database.verifyIntegrity()
            checkWallClockJump(context, AppConfig(context), nowMs)
            collectUsageEvents(context, nowMs)
            PipAccessibilityService.checkpointActive()
            MediaMonitorService.checkpointActive()
            recordLocalHeartbeat(context, source = source, nowMs = nowMs)
        }
    }

    fun collectUsageEvents(context: Context, nowMs: Long = System.currentTimeMillis()) {
        synchronized(collectionLock) {
            val config = AppConfig(context)
            checkWallClockJump(context, config, nowMs)
            if (!PermissionHelper.isUsageAccessGranted(context)) return
            val previousQueryMs = config.lastUsageQueryMs

            // Reset the cursor and carry-over state when the system clock moves backward.
            val startMs = if (previousQueryMs > nowMs) {
                config.lastUsageQueryMs = 0L
                config.usageCarryOverState = null
                nowMs - INITIAL_LOOKBACK_MS
            } else if (previousQueryMs > 0L) {
                previousQueryMs.coerceAtLeast(nowMs - SEVEN_DAYS_MS)
            } else {
                nowMs - INITIAL_LOOKBACK_MS
            }
            if (nowMs <= startMs) return

            val usm = context.getSystemService(Context.USAGE_STATS_SERVICE) as UsageStatsManager
            val events = usm.queryEvents(startMs, nowMs) ?: return
            val rawList = mutableListOf<UsageEventParser.RawUsageEvent>()
            val ev = UsageEvents.Event()
            while (events.hasNextEvent()) {
                events.getNextEvent(ev)
                rawList.add(
                    UsageEventParser.RawUsageEvent(
                        timestampMs = ev.timeStamp,
                        packageName = ev.packageName ?: "",
                        eventType = ev.eventType,
                        className = ev.className ?: ""
                    )
                )
            }

            val pm = context.getSystemService(Context.POWER_SERVICE) as? PowerManager
            val km = context.getSystemService(Context.KEYGUARD_SERVICE) as? KeyguardManager
            val isScreenInteractive = (pm?.isInteractive == true) && (km?.isKeyguardLocked != true)

            val parsed = UsageEventParser.parseIncremental(
                events = rawList,
                windowEndMs = nowMs,
                previousStateJson = config.usageCarryOverState,
                isScreenInteractive = isScreenInteractive
            ) { pkg ->
                PermissionHelper.resolveAppLabel(context, pkg)
            }
            val db = (context.applicationContext as PhoneMonApp).database
            db.insertAppSessions(parsed.sessions)
            config.usageCarryOverState = parsed.nextStateJson
            config.lastUsageQueryMs = nowMs
        }
    }

    fun pairDevice(context: Context, rawPairingToken: String): Outcome = synchronized(networkLock) {
        val token = rawPairingToken.trim()
        if (token.isEmpty()) {
            return@synchronized Outcome(
                false,
                "Enter a one-time pairing token from the dashboard.",
                SyncOutcomeKind.PERMANENT_FAILURE
            )
        }
        val config = AppConfig(context)
        val urlValidation = ConfigValidator.validateIngestBaseUrl(config.ingestBaseUrl)
        if (urlValidation is ConfigValidator.ValidationResult.Invalid) {
            return@synchronized Outcome(false, urlValidation.reason, SyncOutcomeKind.PERMANENT_FAILURE)
        }
        val baseUrl = (urlValidation as ConfigValidator.ValidationResult.Valid).normalized

        var client: OkHttpClient? = null
        val keyStore = DeviceKeyStore()
        var stagingAlias: String? = null
        var aliasSwitched = false
        try {
            val deviceIdValidation = ConfigValidator.validateDeviceId(config.deviceId)
            if (deviceIdValidation is ConfigValidator.ValidationResult.Invalid) {
                return@synchronized Outcome(false, deviceIdValidation.reason, SyncOutcomeKind.PERMANENT_FAILURE)
            }
            val deviceId = (deviceIdValidation as ConfigValidator.ValidationResult.Valid).normalized

            val nowMs = System.currentTimeMillis()
            val tokenHash = RequestSigner.hashToken(token)
            val candidateAlias = "${DeviceKeyStore.DEFAULT_KEY_ALIAS}_${UUID.randomUUID()}"
            stagingAlias = candidateAlias
            val keyMaterial = keyStore.generatePairingKey(
                tokenHash.toByteArray(Charsets.UTF_8),
                candidateAlias
            )
            val spkiHash = RequestSigner.sha256Hex(keyMaterial.publicKeySpkiDer)
            val canonical = RequestSigner.canonicalPairPayload(deviceId, tokenHash, nowMs, spkiHash)
            val signature = keyStore.sign(canonical, candidateAlias)

            val attestArr = JSONArray()
            for (certDer in keyMaterial.attestationChainDer) {
                attestArr.put(RequestSigner.encodeBase64(certDer))
            }
            val payload = JSONObject()
                .put("pairing_token", token)
                .put("device_id", deviceId)
                .put("device_label", config.deviceLabel)
                .put("public_key_spki_b64", RequestSigner.encodeBase64(keyMaterial.publicKeySpkiDer))
                .put("attestation_chain_b64", attestArr)
                .put("hardware_backed", keyMaterial.hardwareBacked)
                .put("timestamp_ms", nowMs)
                .put("signature_b64", RequestSigner.encodeBase64(signature))
                .toString()

            client = buildHttpClient(context)
            val req = Request.Builder()
                .url("$baseUrl/pair")
                .post(payload.toRequestBody(JSON_MEDIA))
                .build()

            client.newCall(req).execute().use { resp ->
                val body = SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
                if (resp.isSuccessful) {
                    val obj = JSONObject(body)
                    if (obj.optString("status") == "paired") {
                        val previousAlias = config.activeKeyAlias
                        val unlockPubB64 = obj.optString("unlock_public_key_spki_b64", "").trim()
                        val lastReportedPointMs = obj.optLong("last_reported_point_ms", 0L)
                        config.savePairingState(
                            activeKeyAlias = candidateAlias,
                            fingerprint = keyMaterial.fingerprintHex,
                            hardwareBacked = keyMaterial.hardwareBacked,
                            unlockPublicKeySpkiB64 = unlockPubB64,
                            lastReportedPointMs = lastReportedPointMs
                        )
                        aliasSwitched = true
                        val database = (context.applicationContext as? PhoneMonApp)?.database
                        if (lastReportedPointMs > 0L) {
                            database?.markUnsyncedRowsBeforeAsSynced(lastReportedPointMs)
                        }
                        val resealed = database?.reseal() ?: false
                        if (resealed && previousAlias != candidateAlias) {
                            deleteKeySafely(keyStore, previousAlias)
                        }
                        val hwLabel = if (keyMaterial.hardwareBacked) "Hardware Key" else "Software Key"
                        Outcome(
                            true,
                            "Paired ($hwLabel, fp=${keyMaterial.fingerprintHex}). PhoneMon locked device settings.",
                            SyncOutcomeKind.SUCCESS
                        )
                    } else {
                        Outcome(false, "Unexpected pairing response: ${SyncProtocol.truncateStatus(body)}", SyncOutcomeKind.TRANSIENT_FAILURE)
                    }
                } else {
                    Outcome(
                        false,
                        SyncProtocol.truncateStatus("Pairing failed (HTTP ${resp.code}): $body"),
                        SyncProtocol.classifyHttpStatus(resp.code)
                    )
                }
            }
        } catch (e: GeneralSecurityException) {
            Outcome(false, SyncProtocol.truncateStatus("Keystore/TLS error: ${e.message ?: e.javaClass.simpleName}"), SyncOutcomeKind.PERMANENT_FAILURE)
        } catch (e: IOException) {
            Outcome(false, SyncProtocol.truncateStatus("Pairing connection failed: ${e.javaClass.simpleName}: ${e.message}"), SyncOutcomeKind.TRANSIENT_FAILURE)
        } catch (e: Exception) {
            Outcome(false, SyncProtocol.truncateStatus("Pairing failed: ${e.javaClass.simpleName}: ${e.message}"), SyncOutcomeKind.PERMANENT_FAILURE)
        } finally {
            if (!aliasSwitched) {
                val aliasToDelete = stagingAlias
                if (aliasToDelete != null) {
                    deleteKeySafely(keyStore, aliasToDelete)
                }
            }
            closeHttpClient(client)
        }
    }

    fun ping(context: Context): Outcome = synchronized(networkLock) {
        val config = AppConfig(context)
        val urlValidation = ConfigValidator.validateIngestBaseUrl(config.ingestBaseUrl)
        if (urlValidation is ConfigValidator.ValidationResult.Invalid) {
            return@synchronized Outcome(false, urlValidation.reason, SyncOutcomeKind.PERMANENT_FAILURE)
        }
        val baseUrl = (urlValidation as ConfigValidator.ValidationResult.Valid).normalized

        var client: OkHttpClient? = null
        try {
            client = buildHttpClient(context)
            val deviceId = config.deviceId
            val validDevice = ConfigValidator.validateDeviceId(deviceId) is ConfigValidator.ValidationResult.Valid
            val phoneTimeMs = System.currentTimeMillis()
            checkWallClockJump(context, config, phoneTimeMs)
            val pingUrl = if (validDevice) {
                "$baseUrl/ping?device_id=$deviceId&phone_time_ms=$phoneTimeMs"
            } else {
                "$baseUrl/ping?phone_time_ms=$phoneTimeMs"
            }
            val reqBuilder = Request.Builder().url(pingUrl).get()
            if (validDevice && config.isPaired) {
                attachSignedHeaders(reqBuilder, "GET", pingUrl, deviceId, ByteArray(0), config, timestampMs = phoneTimeMs)
            }
            client.newCall(reqBuilder.build()).execute().use { resp ->
                val body = SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
                val snippet = SyncProtocol.truncateStatus(body)
                val msg = if (snippet.isEmpty()) "HTTP ${resp.code}" else "HTTP ${resp.code}: $snippet"
                if (resp.isSuccessful) {
                    maybeCacheUnlockPublicKey(config, body)
                    Outcome(true, msg, SyncOutcomeKind.SUCCESS)
                } else {
                    Outcome(false, msg, SyncProtocol.classifyHttpStatus(resp.code))
                }
            }
        } catch (e: GeneralSecurityException) {
            Outcome(
                false,
                SyncProtocol.truncateStatus("TLS error: ${e.message ?: e.javaClass.simpleName}"),
                SyncOutcomeKind.PERMANENT_FAILURE
            )
        } catch (e: IllegalStateException) {
            Outcome(
                false,
                SyncProtocol.truncateStatus("Keystore error: ${e.message ?: e.javaClass.simpleName}"),
                SyncOutcomeKind.PERMANENT_FAILURE
            )
        } catch (e: IllegalArgumentException) {
            Outcome(
                false,
                SyncProtocol.truncateStatus("Configuration error: ${e.message ?: e.javaClass.simpleName}"),
                SyncOutcomeKind.PERMANENT_FAILURE
            )
        } catch (e: IOException) {
            Outcome(
                false,
                SyncProtocol.truncateStatus("Connection failed: ${e.javaClass.simpleName}: ${e.message}"),
                SyncOutcomeKind.TRANSIENT_FAILURE
            )
        } finally {
            closeHttpClient(client)
        }
    }

    fun syncOnce(context: Context, recordHeartbeat: Boolean = true): Outcome {
        if (!syncInProgress.compareAndSet(false, true)) {
            return Outcome(false, "Sync is already running.", SyncOutcomeKind.TRANSIENT_FAILURE)
        }

        return try {
            synchronized(networkLock) {
                syncOnceLocked(context, recordHeartbeat)
            }
        } finally {
            syncInProgress.set(false)
        }
    }

    private fun syncOnceLocked(context: Context, recordHeartbeat: Boolean): Outcome {
        var client: OkHttpClient? = null
        val config = AppConfig(context)
        return try {
            val nowMs = System.currentTimeMillis()
            checkWallClockJump(context, config, nowMs)
            if (recordHeartbeat) {
                collectLocalSnapshot(context, source = "sync", nowMs = nowMs)
            }

            val urlValidation = ConfigValidator.validateIngestBaseUrl(config.ingestBaseUrl)
            if (urlValidation is ConfigValidator.ValidationResult.Invalid) {
                config.lastSyncStatus = SyncProtocol.truncateStatus(urlValidation.reason)
                return Outcome(false, urlValidation.reason, SyncOutcomeKind.PERMANENT_FAILURE)
            }
            val baseUrl = (urlValidation as ConfigValidator.ValidationResult.Valid).normalized

            val deviceIdValidation = ConfigValidator.validateDeviceId(config.deviceId)
            if (deviceIdValidation is ConfigValidator.ValidationResult.Invalid) {
                config.lastSyncStatus = SyncProtocol.truncateStatus(deviceIdValidation.reason)
                return Outcome(false, deviceIdValidation.reason, SyncOutcomeKind.PERMANENT_FAILURE)
            }
            val deviceId = (deviceIdValidation as ConfigValidator.ValidationResult.Valid).normalized

            val db = (context.applicationContext as PhoneMonApp).database
            db.verifyIntegrity()
            client = buildHttpClient(context)
            var totalApps = 0
            var totalPips = 0
            var totalMedia = 0
            var totalHotspots = 0
            var totalHeartbeats = 0

            for (page in 0 until MAX_PAGES_PER_RUN) {
                val rawApps = db.getPendingAppSessions(APP_BATCH_LIMIT)
                val rawPips = db.getPendingPipSessions(PIP_BATCH_LIMIT)
                val rawMedia = db.getPendingMediaSessions(MEDIA_BATCH_LIMIT)
                val rawHotspots = db.getPendingHotspotSessions(HOTSPOT_BATCH_LIMIT)
                val rawHeartbeats = db.getPendingHeartbeats(HEARTBEAT_BATCH_LIMIT)

                // Align multi-page catch-up slices chronologically so the server's high-water mark
                // advances monotonically across pages without rejecting older rows on the next page.
                val pageLimitMs = listOfNotNull(
                    if (rawApps.size >= APP_BATCH_LIMIT) rawApps.last().endMs else null,
                    if (rawPips.size >= PIP_BATCH_LIMIT) rawPips.last().endMs else null,
                    if (rawMedia.size >= MEDIA_BATCH_LIMIT) rawMedia.last().endMs else null,
                    if (rawHotspots.size >= HOTSPOT_BATCH_LIMIT) rawHotspots.last().endMs else null,
                    if (rawHeartbeats.size >= HEARTBEAT_BATCH_LIMIT) rawHeartbeats.last().timestampMs else null
                ).minOrNull()

                val pendingApps = if (pageLimitMs != null) rawApps.filter { it.endMs <= pageLimitMs } else rawApps
                val pendingPips = if (pageLimitMs != null) rawPips.filter { it.endMs <= pageLimitMs } else rawPips
                val pendingMedia = if (pageLimitMs != null) rawMedia.filter { it.endMs <= pageLimitMs } else rawMedia
                val pendingHotspots = if (pageLimitMs != null) rawHotspots.filter { it.endMs <= pageLimitMs } else rawHotspots
                val pendingHeartbeats = if (pageLimitMs != null) rawHeartbeats.filter { it.timestampMs <= pageLimitMs } else rawHeartbeats
                val pendingAlerts = config.getPendingIntegrityAlerts()

                if (page > 0 && pendingApps.isEmpty() && pendingPips.isEmpty() &&
                    pendingMedia.isEmpty() && pendingHotspots.isEmpty() && pendingHeartbeats.isEmpty()
                ) {
                    break
                }

                val pageNowMs = System.currentTimeMillis()
                val batch = ReportBatchPayload(
                    batchId = UUID.randomUUID().toString(),
                    deviceId = deviceId,
                    deviceLabel = config.deviceLabel,
                    sentAtMs = pageNowMs,
                    appSessions = pendingApps,
                    pipSessions = pendingPips,
                    mediaSessions = pendingMedia,
                    heartbeat = pendingHeartbeats.lastOrNull(),
                    heartbeats = pendingHeartbeats,
                    hotspotSessions = pendingHotspots,
                    integrityAlerts = pendingAlerts
                )

                val jsonBytes = batch.toJsonString().toByteArray(Charsets.UTF_8)
                val reportUrl = "$baseUrl/report"
                val reqBuilder = Request.Builder()
                    .url(reportUrl)
                    .post(jsonBytes.toRequestBody(JSON_MEDIA))
                if (config.isPaired) {
                    attachSignedHeaders(
                        reqBuilder,
                        "POST",
                        reportUrl,
                        deviceId,
                        jsonBytes,
                        config,
                        timestampMs = pageNowMs
                    )
                }

                var responseBody = ""
                var httpCode = 0
                val eval = client.newCall(reqBuilder.build()).execute().use { resp ->
                    httpCode = resp.code
                    responseBody = SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
                    SyncProtocol.evaluateReportResponse(resp.code, responseBody)
                }

                if (eval.kind != SyncOutcomeKind.SUCCESS) {
                    val hasBatchRows = pendingApps.isNotEmpty() ||
                        pendingPips.isNotEmpty() ||
                        pendingMedia.isNotEmpty() ||
                        pendingHotspots.isNotEmpty() ||
                        pendingHeartbeats.isNotEmpty()
                    if ((httpCode == 409 || httpCode == 400 || httpCode == 422) && hasBatchRows) {
                        // Quarantine rejected rows so one bad batch cannot deadlock future syncs.
                        db.markSyncedAndPrune(
                            appIds = pendingApps.map { it.id },
                            pipIds = pendingPips.map { it.id },
                            mediaIds = pendingMedia.map { it.id },
                            heartbeatTimestamps = pendingHeartbeats.map { it.timestampMs },
                            hotspotIds = pendingHotspots.map { it.id },
                            retainAfterMs = pageNowMs - SEVEN_DAYS_MS
                        )
                        val quarantineAlert =
                            "Server rejected telemetry batch (HTTP $httpCode). PhoneMon quarantined rejected rows to resume sync."
                        config.addPendingIntegrityAlert(quarantineAlert)
                        if (pageLimitMs != null) {
                            // Do not send a now-stamped fallback heartbeat while older catch-up pages remain,
                            // or the server high-water mark would jump to now and reject remaining pages.
                            continue
                        }
                        val alertsToSend = config.getPendingIntegrityAlerts()
                        val freshNowMs = System.currentTimeMillis()
                        val freshHb = buildHeartbeatRecord(context, config, source = "sync", nowMs = freshNowMs)
                        val fallbackBatch = ReportBatchPayload(
                            batchId = UUID.randomUUID().toString(),
                            deviceId = deviceId,
                            deviceLabel = config.deviceLabel,
                            sentAtMs = freshNowMs,
                            appSessions = emptyList(),
                            pipSessions = emptyList(),
                            mediaSessions = emptyList(),
                            heartbeat = freshHb,
                            heartbeats = listOf(freshHb),
                            hotspotSessions = emptyList(),
                            integrityAlerts = alertsToSend
                        )
                        val fallbackBytes = fallbackBatch.toJsonString().toByteArray(Charsets.UTF_8)
                        val fallbackReq = Request.Builder()
                            .url(reportUrl)
                            .post(fallbackBytes.toRequestBody(JSON_MEDIA))
                        if (config.isPaired) {
                            attachSignedHeaders(
                                fallbackReq,
                                "POST",
                                reportUrl,
                                deviceId,
                                fallbackBytes,
                                config,
                                timestampMs = freshNowMs
                            )
                        }
                        var fallbackBody = ""
                        val fallbackEval = client.newCall(fallbackReq.build()).execute().use { resp ->
                            fallbackBody = SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
                            SyncProtocol.evaluateReportResponse(resp.code, fallbackBody)
                        }
                        if (fallbackEval.kind == SyncOutcomeKind.SUCCESS) {
                            maybeCacheUnlockPublicKey(config, fallbackBody)
                            if (alertsToSend.isNotEmpty()) {
                                config.clearPendingIntegrityAlerts(alertsToSend)
                            }
                            totalHeartbeats += 1
                            break
                        }
                        config.lastSyncStatus = SyncProtocol.truncateStatus(fallbackEval.message)
                        return Outcome(false, fallbackEval.message, fallbackEval.kind)
                    }
                    config.lastSyncStatus = SyncProtocol.truncateStatus(eval.message)
                    return Outcome(false, eval.message, eval.kind)
                }

                maybeCacheUnlockPublicKey(config, responseBody)
                if (pendingAlerts.isNotEmpty()) {
                    config.clearPendingIntegrityAlerts(pendingAlerts)
                }

                db.markSyncedAndPrune(
                    appIds = pendingApps.map { it.id },
                    pipIds = pendingPips.map { it.id },
                    mediaIds = pendingMedia.map { it.id },
                    heartbeatTimestamps = pendingHeartbeats.map { it.timestampMs },
                    hotspotIds = pendingHotspots.map { it.id },
                    retainAfterMs = pageNowMs - SEVEN_DAYS_MS
                )

                totalApps += pendingApps.size
                totalPips += pendingPips.size
                totalMedia += pendingMedia.size
                totalHotspots += pendingHotspots.size
                totalHeartbeats += pendingHeartbeats.size

                if (pageLimitMs == null) {
                    break
                }
            }

            config.lastSyncMs = System.currentTimeMillis()
            val msg = SyncProtocol.truncateStatus(
                "Synced $totalApps app, $totalPips PiP, $totalMedia media, $totalHotspots hotspot, and $totalHeartbeats heartbeats."
            )
            config.lastSyncStatus = msg
            Outcome(true, msg, SyncOutcomeKind.SUCCESS)
        } catch (e: GeneralSecurityException) {
            val msg = SyncProtocol.truncateStatus("TLS error: ${e.message ?: e.javaClass.simpleName}")
            config.lastSyncStatus = msg
            Outcome(false, msg, SyncOutcomeKind.PERMANENT_FAILURE)
        } catch (e: IllegalStateException) {
            val msg = SyncProtocol.truncateStatus("Keystore error: ${e.message ?: e.javaClass.simpleName}")
            config.lastSyncStatus = msg
            Outcome(false, msg, SyncOutcomeKind.PERMANENT_FAILURE)
        } catch (e: IllegalArgumentException) {
            val msg = SyncProtocol.truncateStatus("Configuration error: ${e.message ?: e.javaClass.simpleName}")
            config.lastSyncStatus = msg
            Outcome(false, msg, SyncOutcomeKind.PERMANENT_FAILURE)
        } catch (e: IOException) {
            val msg = SyncProtocol.truncateStatus("Upload failed: ${e.javaClass.simpleName}: ${e.message}")
            config.lastSyncStatus = msg
            Outcome(false, msg, SyncOutcomeKind.TRANSIENT_FAILURE)
        } catch (e: Exception) {
            val msg = SyncProtocol.truncateStatus("Sync failed: ${e.javaClass.simpleName}: ${e.message}")
            config.lastSyncStatus = msg
            Outcome(false, msg, SyncOutcomeKind.TRANSIENT_FAILURE)
        } finally {
            closeHttpClient(client)
        }
    }

    private fun attachSignedHeaders(
        builder: Request.Builder,
        method: String,
        fullUrl: String,
        deviceId: String,
        bodyBytes: ByteArray,
        config: AppConfig,
        timestampMs: Long = System.currentTimeMillis()
    ) {
        val path = fullUrl.toHttpUrlOrNull()?.encodedPath ?: "/"
        val seq = config.nextSequenceNumber()
        val bodyHash = RequestSigner.sha256Hex(bodyBytes)
        val canonical = RequestSigner.canonicalRequestPayload(method, path, deviceId, timestampMs, seq, bodyHash)
        val sig = DeviceKeyStore().sign(canonical, config.activeKeyAlias)
        builder
            .header(RequestSigner.HEADER_DEVICE_ID, deviceId)
            .header(RequestSigner.HEADER_TIMESTAMP, timestampMs.toString())
            .header(RequestSigner.HEADER_SEQ, seq.toString())
            .header(RequestSigner.HEADER_SIGNATURE, RequestSigner.encodeBase64(sig))
    }

    private fun buildHttpClient(context: Context): OkHttpClient {
        val store = ClientCertStore(context)
        val snapshot = store.loadTlsSnapshot()
        return try {
            MtlsSslContextBuilder.buildClient(
                clientP12Bytes = snapshot.p12Bytes,
                clientP12Password = snapshot.p12Password,
                customCaPemBytes = snapshot.customCaBytes
            )
        } finally {
            snapshot.clear()
        }
    }

    private fun maybeCacheUnlockPublicKey(config: AppConfig, rawBody: String) {
        if (!config.isPaired || config.unlockPublicKeySpkiB64.isNotBlank() || rawBody.isBlank()) {
            return
        }
        try {
            val unlockPub = JSONObject(rawBody).optString("unlock_public_key_spki_b64", "").trim()
            if (unlockPub.isNotEmpty()) {
                config.unlockPublicKeySpkiB64 = unlockPub
            }
        } catch (_: Exception) {
            // Ignore non-JSON or missing unlock key fields on older servers.
        }
    }

    private fun deleteKeySafely(keyStore: DeviceKeyStore, alias: String) {
        try {
            keyStore.deleteKey(alias)
        } catch (_: Exception) {
            // Ignore Keystore deletion errors so cleanup does not hide the primary outcome.
        }
    }

    private fun closeHttpClient(client: OkHttpClient?) {
        if (client == null) return
        client.dispatcher.executorService.shutdown()
        client.connectionPool.evictAll()
    }
}
