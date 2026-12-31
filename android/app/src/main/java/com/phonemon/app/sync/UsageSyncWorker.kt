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
import android.util.Log
import androidx.work.Constraints
import androidx.work.Data
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import com.phonemon.app.BuildConfig
import com.phonemon.app.PhoneMonApp
import java.net.URLEncoder
import com.phonemon.app.core.AppSessionRecord
import com.phonemon.app.core.HeartbeatRecord
import com.phonemon.app.core.HotspotSessionRecord
import com.phonemon.app.core.MediaSessionRecord
import com.phonemon.app.core.PipSessionRecord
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
    private const val WORK_NAME_FAST = "phonemon_fast_sync"
    private const val WORK_NAME_IMMEDIATE = "phonemon_immediate_sync"
    private const val WORK_NAME_POST_UPDATE_CHECK = "phonemon_post_update_accessibility_check"
    private const val WORKMANAGER_MIN_PERIODIC_MIN = 15L
    internal const val POST_UPDATE_CHECK_DELAY_SECONDS = 15L

    internal const val KEY_IS_WATCHDOG = "is_watchdog"
    internal const val KEY_IS_FAST = "is_fast"
    internal const val KEY_IMMEDIATE = "immediate"
    internal const val KEY_RECORD_HEARTBEAT = "record_heartbeat"
    internal const val KEY_SOURCE = "source"
    internal val fastWorkerRunning = AtomicBoolean(false)

    fun ensureScheduled(context: Context, forceReschedule: Boolean = false) {
        val config = AppConfig(context)
        val intervalMinutes = config.reportIntervalMinutes.toLong()
        val wm = WorkManager.getInstance(context)
        // Omit the network constraint so the worker records local heartbeats and usage events offline.
        val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.NOT_REQUIRED)
            .build()

        if (intervalMinutes >= WORKMANAGER_MIN_PERIODIC_MIN) {
            if (!fastWorkerRunning.get()) {
                wm.cancelUniqueWork(WORK_NAME_FAST)
            }
            val req = PeriodicWorkRequestBuilder<UsageSyncWorker>(intervalMinutes, TimeUnit.MINUTES)
                .setConstraints(constraints)
                .setInputData(
                    Data.Builder()
                        .putBoolean(KEY_IS_WATCHDOG, false)
                        .putBoolean(KEY_IS_FAST, false)
                        .build()
                )
                .build()
            wm.enqueueUniquePeriodicWork(
                WORK_NAME,
                ExistingPeriodicWorkPolicy.UPDATE,
                req
            )
            return
        }

        // WorkManager clamps PeriodicWorkRequest to 15 minutes, so run a 15-minute watchdog
        // alongside a self-rescheduling unique OneTimeWorkRequest for 5 to 14 minute intervals.
        val watchdog = PeriodicWorkRequestBuilder<UsageSyncWorker>(WORKMANAGER_MIN_PERIODIC_MIN, TimeUnit.MINUTES)
            .setConstraints(constraints)
            .setInputData(
                Data.Builder()
                    .putBoolean(KEY_IS_WATCHDOG, true)
                    .putBoolean(KEY_IS_FAST, false)
                    .build()
            )
            .build()
        wm.enqueueUniquePeriodicWork(
            WORK_NAME,
            ExistingPeriodicWorkPolicy.UPDATE,
            watchdog
        )

        if (fastWorkerRunning.get()) {
            // The active fast worker schedules the next tick with the updated interval in its finally block.
            return
        }
        val fastReq = OneTimeWorkRequestBuilder<UsageSyncWorker>()
            .setInitialDelay(intervalMinutes, TimeUnit.MINUTES)
            .setConstraints(constraints)
            .setInputData(
                Data.Builder()
                    .putBoolean(KEY_IS_FAST, true)
                    .build()
            )
            .build()
        wm.enqueueUniqueWork(
            WORK_NAME_FAST,
            if (forceReschedule) ExistingWorkPolicy.REPLACE else ExistingWorkPolicy.KEEP,
            fastReq
        )
    }

    fun scheduleNextFastTick(context: Context, appendAfterCurrent: Boolean = false) {
        if (!appendAfterCurrent && fastWorkerRunning.get()) {
            return
        }
        val config = AppConfig(context)
        val intervalMinutes = config.reportIntervalMinutes.toLong()
        if (intervalMinutes >= WORKMANAGER_MIN_PERIODIC_MIN) {
            if (!appendAfterCurrent) {
                WorkManager.getInstance(context).cancelUniqueWork(WORK_NAME_FAST)
            }
            return
        }
        val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.NOT_REQUIRED)
            .build()
        val fastReq = OneTimeWorkRequestBuilder<UsageSyncWorker>()
            .setInitialDelay(intervalMinutes, TimeUnit.MINUTES)
            .setConstraints(constraints)
            .setInputData(
                Data.Builder()
                    .putBoolean(KEY_IS_FAST, true)
                    .build()
            )
            .build()
        val policy = if (appendAfterCurrent) {
            ExistingWorkPolicy.APPEND_OR_REPLACE
        } else {
            ExistingWorkPolicy.REPLACE
        }
        WorkManager.getInstance(context).enqueueUniqueWork(
            WORK_NAME_FAST,
            policy,
            fastReq
        )
    }

    fun triggerImmediateSync(
        context: Context,
        recordHeartbeat: Boolean = true,
        source: String = "sync"
    ) {
        val config = AppConfig(context)
        if (!config.isPaired) return
        if (ConfigValidator.validateIngestBaseUrl(config.ingestBaseUrl) !is ConfigValidator.ValidationResult.Valid) {
            return
        }
        val netType = if (config.wifiOnly) NetworkType.UNMETERED else NetworkType.CONNECTED
        val constraints = Constraints.Builder()
            .setRequiredNetworkType(netType)
            .build()
        val data = Data.Builder()
            .putBoolean(KEY_IMMEDIATE, true)
            .putBoolean(KEY_RECORD_HEARTBEAT, recordHeartbeat)
            .putString(KEY_SOURCE, source)
            .build()
        val req = OneTimeWorkRequestBuilder<UsageSyncWorker>()
            .setConstraints(constraints)
            .setInputData(data)
            .build()
        WorkManager.getInstance(context).enqueueUniqueWork(
            WORK_NAME_IMMEDIATE,
            ExistingWorkPolicy.REPLACE,
            req
        )
    }

    /**
     * Checks live AccessibilityService binding shortly after an app update and records a heartbeat.
     * Runs without a network constraint so offline devices still persist the post-update state.
     */
    fun schedulePostUpdateAccessibilityCheck(context: Context) {
        val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.NOT_REQUIRED)
            .build()
        val data = Data.Builder()
            .putBoolean(KEY_IMMEDIATE, true)
            .putBoolean(KEY_RECORD_HEARTBEAT, true)
            .putString(KEY_SOURCE, "update")
            .build()
        val req = OneTimeWorkRequestBuilder<UsageSyncWorker>()
            .setInitialDelay(POST_UPDATE_CHECK_DELAY_SECONDS, TimeUnit.SECONDS)
            .setConstraints(constraints)
            .setInputData(data)
            .build()
        WorkManager.getInstance(context).enqueueUniqueWork(
            WORK_NAME_POST_UPDATE_CHECK,
            ExistingWorkPolicy.REPLACE,
            req
        )
    }

    fun cancel(context: Context) {
        val wm = WorkManager.getInstance(context)
        wm.cancelUniqueWork(WORK_NAME)
        wm.cancelUniqueWork(WORK_NAME_FAST)
        wm.cancelUniqueWork(WORK_NAME_IMMEDIATE)
        wm.cancelUniqueWork(WORK_NAME_POST_UPDATE_CHECK)
    }
}

class UsageSyncWorker(
    appContext: Context,
    params: WorkerParameters
) : Worker(appContext, params) {

    override fun doWork(): Result {
        if (inputData.getBoolean(SyncScheduler.KEY_IMMEDIATE, false)) {
            val recordHeartbeat = inputData.getBoolean(SyncScheduler.KEY_RECORD_HEARTBEAT, true)
            val source = inputData.getString(SyncScheduler.KEY_SOURCE) ?: "sync"
            val outcome = SyncRunner.runImmediateLifecycleSync(applicationContext, recordHeartbeat, source)
            return if (outcome.kind == SyncOutcomeKind.TRANSIENT_FAILURE) {
                Result.retry()
            } else {
                Result.success()
            }
        }

        val config = AppConfig(applicationContext)
        val intervalMinutes = config.reportIntervalMinutes
        val isWatchdog = inputData.getBoolean(SyncScheduler.KEY_IS_WATCHDOG, false)
        val isFast = inputData.getBoolean(SyncScheduler.KEY_IS_FAST, false)
        if (isWatchdog && intervalMinutes < 15) {
            val intervalMs = intervalMinutes.toLong() * 60_000L
            val sinceLast = System.currentTimeMillis() - config.lastPeriodicTickMs
            if (config.lastPeriodicTickMs > 0L && sinceLast in 0L until (intervalMs - 30_000L)) {
                SyncScheduler.ensureScheduled(applicationContext, forceReschedule = false)
                return Result.success()
            }
        }

        if (isFast) {
            SyncScheduler.fastWorkerRunning.set(true)
        }
        return try {
            val outcome = SyncRunner.runPeriodicTick(applicationContext)
            if (!isFast && outcome.kind == SyncOutcomeKind.TRANSIENT_FAILURE) {
                Result.retry()
            } else {
                Result.success()
            }
        } finally {
            if (isFast) {
                SyncScheduler.fastWorkerRunning.set(false)
            }
            if (!isStopped && AppConfig(applicationContext).reportIntervalMinutes < 15) {
                SyncScheduler.scheduleNextFastTick(
                    applicationContext,
                    appendAfterCurrent = isFast
                )
            }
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
    private const val CLOCK_SKEW_WINDOW_MS = 5L * 60L * 1000L
    private const val APP_BATCH_LIMIT = 500
    private const val PIP_BATCH_LIMIT = 250
    private const val MEDIA_BATCH_LIMIT = 250
    private const val HOTSPOT_BATCH_LIMIT = 250
    private const val HEARTBEAT_BATCH_LIMIT = 500
    private const val MAX_PAGES_PER_RUN = 20

    internal fun <T> withNetworkLock(block: () -> T): T = synchronized(networkLock) {
        block()
    }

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

    internal fun resolveAppVersion(context: Context): String {
        return try {
            context.packageManager.getPackageInfo(context.packageName, 0).versionName
                ?.takeIf { it.isNotBlank() }
                ?: BuildConfig.VERSION_NAME
        } catch (_: PackageManager.NameNotFoundException) {
            // Fall back to BuildConfig.VERSION_NAME when PackageManager cannot resolve this package.
            BuildConfig.VERSION_NAME
        }
    }

    private fun buildHeartbeatRecord(
        context: Context,
        config: AppConfig,
        source: String,
        nowMs: Long
    ): HeartbeatRecord {
        val appVersion = resolveAppVersion(context)
        val release = Build.VERSION.RELEASE?.takeIf { it.isNotBlank() }
        val osVersion = if (release != null) "Android $release" else "Android SDK ${Build.VERSION.SDK_INT}"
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
            source = source,
            deviceClass = "mobile",
            platform = "android",
            osVersion = osVersion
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
            config.lastPeriodicTickMs = nowMs
        } catch (e: Exception) {
            val msg = SyncProtocol.truncateStatus("Local collection error: ${e.javaClass.simpleName}: ${e.message}")
            config.lastSyncStatus = msg
            return Outcome(false, msg, SyncOutcomeKind.TRANSIENT_FAILURE)
        }

        if (!canUploadNow(context, config.wifiOnly)) {
            val msg = "PhoneMon saved the local heartbeat. Waiting for an allowed network."
            config.lastSyncStatus = msg
            return Outcome(true, msg, SyncOutcomeKind.SUCCESS)
        }
        return syncOnce(context, recordHeartbeat = false)
    }

    fun runImmediateLifecycleSync(
        context: Context,
        recordHeartbeat: Boolean = true,
        source: String = "sync"
    ): Outcome {
        val config = AppConfig(context)
        val nowMs = System.currentTimeMillis()
        if (recordHeartbeat) {
            try {
                collectLocalSnapshot(context, source = source, nowMs = nowMs)
            } catch (e: Exception) {
                val msg = SyncProtocol.truncateStatus("Local collection error: ${e.javaClass.simpleName}: ${e.message}")
                config.lastSyncStatus = msg
                return Outcome(false, msg, SyncOutcomeKind.TRANSIENT_FAILURE)
            }
        }
        if (!canUploadNow(context, config.wifiOnly)) {
            val msg = "PhoneMon saved lifecycle telemetry. Waiting for an allowed network."
            config.lastSyncStatus = msg
            return Outcome(true, msg, SyncOutcomeKind.SUCCESS)
        }
        return syncOnce(context, recordHeartbeat = false)
    }

    fun reportShutdownBestEffort(context: Context) {
        val config = AppConfig(context)
        val nowMs = System.currentTimeMillis()
        try {
            collectLocalSnapshot(context, source = "shutdown", nowMs = nowMs)
        } catch (_: Exception) {
            // Best-effort collection during OS shutdown must not crash the broadcast receiver.
            return
        }
        if (!config.isPaired || !canUploadNow(context, config.wifiOnly)) {
            return
        }
        try {
            syncOnce(context, recordHeartbeat = false, shortTimeout = true)
        } catch (_: Exception) {
            // Ignore shutdown upload errors because the OS may already tear down network interfaces.
        }
    }

    fun checkWallClockJump(context: Context, wallNowMs: Long = System.currentTimeMillis()): Boolean {
        return checkWallClockJump(context, AppConfig(context), wallNowMs)
    }

    private fun checkWallClockJump(context: Context, config: AppConfig, wallNowMs: Long): Boolean {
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
            return when (res) {
                is ClockJumpDetector.CheckResult.Ok -> {
                    config.saveClockBaseline(res.nextBaseline)
                    false
                }
                is ClockJumpDetector.CheckResult.JumpDetected -> {
                    config.addPendingIntegrityAlert(res.reason)
                    config.saveClockBaseline(res.nextBaseline)
                    true
                }
            }
        }
    }

    fun collectLocalSnapshot(
        context: Context,
        source: String,
        nowMs: Long = System.currentTimeMillis()
    ) {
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
                .put("app_version", resolveAppVersion(context))
                .put("platform", "android")
                .put("device_class", "mobile")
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
                        // Keep the candidate key once the server binds it, even if local persistence fails.
                        aliasSwitched = true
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
                        val database = (context.applicationContext as? PhoneMonApp)?.database
                        if (lastReportedPointMs > 0L) {
                            database?.markUnsyncedRowsBeforeAsSynced(lastReportedPointMs)
                        }
                        val resealed = database?.reseal() ?: false
                        if (resealed && previousAlias != candidateAlias) {
                            deleteKeySafely(keyStore, previousAlias)
                        }
                        maybeApplyServerReportInterval(context, config, body)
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
            val encodedVersion = URLEncoder.encode(resolveAppVersion(context), "UTF-8")
            val pingUrl = if (validDevice) {
                "$baseUrl/ping?device_id=$deviceId&phone_time_ms=$phoneTimeMs&app_version=$encodedVersion"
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
                    val cursor = SyncProtocol.parsePingCursor(body)
                    advanceUnlockClockSafely(config, phoneTimeMs, cursor.serverTimeMs)
                    maybeCacheUnlockPublicKey(config, body)
                    maybeApplyServerReportInterval(context, config, body)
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

    fun syncOnce(
        context: Context,
        recordHeartbeat: Boolean = true,
        shortTimeout: Boolean = false
    ): Outcome {
        if (!syncInProgress.compareAndSet(false, true)) {
            return Outcome(false, "Sync is already running.", SyncOutcomeKind.TRANSIENT_FAILURE)
        }

        return try {
            synchronized(networkLock) {
                syncOnceLocked(context, recordHeartbeat, shortTimeout)
            }
        } finally {
            syncInProgress.set(false)
        }
    }

    private fun syncOnceLocked(
        context: Context,
        recordHeartbeat: Boolean,
        shortTimeout: Boolean
    ): Outcome {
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
            client = buildHttpClient(context, shortTimeout = shortTimeout)
            val reportUrl = "$baseUrl/report"

            // 1. Fetch authoritative server_time_ms and last_reported_point_ms via /ping.
            val pingCursor = fetchPingCursor(context, client, baseUrl, deviceId, config)

            var totalApps = 0
            var totalPips = 0
            var totalMedia = 0
            var totalHotspots = 0
            var totalHeartbeats = 0

            // 2. Retry any held rows first (before new rows advance the server's last_reported_point_ms).
            var heldRemainingApps = emptyList<AppSessionRecord>()
            var heldRemainingPips = emptyList<PipSessionRecord>()
            var heldRemainingMedia = emptyList<MediaSessionRecord>()
            var heldRemainingHotspots = emptyList<HotspotSessionRecord>()
            var heldRemainingHeartbeats = emptyList<HeartbeatRecord>()
            var heldRejectHttpCode = 0
            var heldRemains = false

            val heldApps = db.getPendingAppSessions(APP_BATCH_LIMIT, com.phonemon.app.storage.LocalDatabase.SYNCED_HELD)
            val heldPips = db.getPendingPipSessions(PIP_BATCH_LIMIT, com.phonemon.app.storage.LocalDatabase.SYNCED_HELD)
            val heldMedia = db.getPendingMediaSessions(MEDIA_BATCH_LIMIT, com.phonemon.app.storage.LocalDatabase.SYNCED_HELD)
            val heldHotspots = db.getPendingHotspotSessions(HOTSPOT_BATCH_LIMIT, com.phonemon.app.storage.LocalDatabase.SYNCED_HELD)
            val heldHeartbeats = db.getPendingHeartbeats(HEARTBEAT_BATCH_LIMIT, com.phonemon.app.storage.LocalDatabase.SYNCED_HELD)
            val hasHeldRows = heldApps.isNotEmpty() || heldPips.isNotEmpty() ||
                heldMedia.isNotEmpty() || heldHotspots.isNotEmpty() || heldHeartbeats.isNotEmpty()

            if (hasHeldRows) {
                val heldNowMs = System.currentTimeMillis()
                val heldAlerts = config.getPendingIntegrityAlerts()
                val heldRes = uploadReportBatch(
                    context = context,
                    client = client,
                    reportUrl = reportUrl,
                    deviceId = deviceId,
                    config = config,
                    apps = heldApps,
                    pips = heldPips,
                    media = heldMedia,
                    hotspots = heldHotspots,
                    heartbeats = heldHeartbeats,
                    alerts = heldAlerts,
                    nowMs = heldNowMs
                )
                if (heldRes.eval.kind == SyncOutcomeKind.SUCCESS) {
                    db.markSyncedAndPrune(
                        appIds = heldApps.map { it.id },
                        pipIds = heldPips.map { it.id },
                        mediaIds = heldMedia.map { it.id },
                        heartbeatTimestamps = heldHeartbeats.map { it.timestampMs },
                        hotspotIds = heldHotspots.map { it.id },
                        retainAfterMs = heldNowMs - SEVEN_DAYS_MS
                    )
                    totalApps += heldApps.size
                    totalPips += heldPips.size
                    totalMedia += heldMedia.size
                    totalHotspots += heldHotspots.size
                    totalHeartbeats += heldHeartbeats.size
                } else {
                    when (SyncProtocol.classifyReportRejection(heldRes.httpCode, heldRes.body)) {
                        ReportRejectionKind.TRANSIENT -> {
                            config.lastSyncStatus = SyncProtocol.truncateStatus(heldRes.eval.message)
                            return Outcome(false, heldRes.eval.message, heldRes.eval.kind)
                        }
                        ReportRejectionKind.BACKDATED, ReportRejectionKind.FUTURE, ReportRejectionKind.OTHER_409 -> {
                            val rescue409 = rescueTimestampConflict(
                                context = context,
                                client = client,
                                db = db,
                                baseUrl = baseUrl,
                                reportUrl = reportUrl,
                                deviceId = deviceId,
                                config = config,
                                apps = heldApps,
                                pips = heldPips,
                                media = heldMedia,
                                hotspots = heldHotspots,
                                heartbeats = heldHeartbeats,
                                pingCursor = pingCursor,
                                nowMs = heldNowMs
                            )
                            if (rescue409.transientFailure != null) {
                                config.lastSyncStatus = SyncProtocol.truncateStatus(rescue409.transientFailure.message)
                                return rescue409.transientFailure
                            }
                            totalApps += rescue409.syncedApps
                            totalPips += rescue409.syncedPips
                            totalMedia += rescue409.syncedMedia
                            totalHotspots += rescue409.syncedHotspots
                            totalHeartbeats += rescue409.syncedHeartbeats
                        }
                        ReportRejectionKind.HOLDABLE -> {
                            val catRes = rescueBatchByCategory(
                                context = context,
                                client = client,
                                db = db,
                                reportUrl = reportUrl,
                                deviceId = deviceId,
                                config = config,
                                apps = heldApps,
                                pips = heldPips,
                                media = heldMedia,
                                hotspots = heldHotspots,
                                heartbeats = heldHeartbeats,
                                nowMs = heldNowMs
                            )
                            if (catRes.transientFailure != null) {
                                config.lastSyncStatus = SyncProtocol.truncateStatus(catRes.transientFailure.message)
                                return catRes.transientFailure
                            }
                            totalApps += catRes.syncedApps
                            totalPips += catRes.syncedPips
                            totalMedia += catRes.syncedMedia
                            totalHotspots += catRes.syncedHotspots
                            totalHeartbeats += catRes.syncedHeartbeats
                            heldRemainingApps = catRes.remainingApps
                            heldRemainingPips = catRes.remainingPips
                            heldRemainingMedia = catRes.remainingMedia
                            heldRemainingHotspots = catRes.remainingHotspots
                            heldRemainingHeartbeats = catRes.remainingHeartbeats
                            heldRemains = heldRemainingApps.isNotEmpty() || heldRemainingPips.isNotEmpty() ||
                                heldRemainingMedia.isNotEmpty() || heldRemainingHotspots.isNotEmpty() ||
                                heldRemainingHeartbeats.isNotEmpty()
                            heldRejectHttpCode = heldRes.httpCode
                        }
                    }
                }
            }

            fun dropRemainingHeldRows(nowMs: Long) {
                if (!heldRemains) return
                db.markSyncedAndPrune(
                    appIds = heldRemainingApps.map { it.id },
                    pipIds = heldRemainingPips.map { it.id },
                    mediaIds = heldRemainingMedia.map { it.id },
                    heartbeatTimestamps = heldRemainingHeartbeats.map { it.timestampMs },
                    hotspotIds = heldRemainingHotspots.map { it.id },
                    retainAfterMs = nowMs - SEVEN_DAYS_MS
                )
                config.addPendingIntegrityAlert("batch_quarantined_http_$heldRejectHttpCode")
                heldRemains = false
            }

            // 3. Upload fresh (non-held) rows page by page.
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

                val hasBatchRows = pendingApps.isNotEmpty() || pendingPips.isNotEmpty() ||
                    pendingMedia.isNotEmpty() || pendingHotspots.isNotEmpty() || pendingHeartbeats.isNotEmpty()
                if (!hasBatchRows && pendingAlerts.isEmpty()) {
                    if (heldRemains) {
                        val msg = SyncProtocol.truncateStatus("Held batch rejected (HTTP $heldRejectHttpCode).")
                        config.lastSyncStatus = msg
                        return Outcome(false, msg, SyncOutcomeKind.TRANSIENT_FAILURE)
                    }
                    break
                }

                val pageNowMs = System.currentTimeMillis()
                val res = uploadReportBatch(
                    context = context,
                    client = client,
                    reportUrl = reportUrl,
                    deviceId = deviceId,
                    config = config,
                    apps = pendingApps,
                    pips = pendingPips,
                    media = pendingMedia,
                    hotspots = pendingHotspots,
                    heartbeats = pendingHeartbeats,
                    alerts = pendingAlerts,
                    nowMs = pageNowMs
                )

                if (res.eval.kind != SyncOutcomeKind.SUCCESS) {
                    val rejKind = SyncProtocol.classifyReportRejection(res.httpCode, res.body)
                    when {
                        rejKind == ReportRejectionKind.HOLDABLE && hasBatchRows -> {
                            // New rows were also rejected: hold them instead of dropping existing held rows.
                            val pruned = db.markHeldAndPrune(
                                appIds = pendingApps.map { it.id },
                                pipIds = pendingPips.map { it.id },
                                mediaIds = pendingMedia.map { it.id },
                                heartbeatTimestamps = pendingHeartbeats.map { it.timestampMs },
                                hotspotIds = pendingHotspots.map { it.id },
                                retainAfterMs = pageNowMs - SEVEN_DAYS_MS
                            )
                            if (pruned > 0) {
                                config.addPendingIntegrityAlert("held_rows_expired_http_${res.httpCode}")
                            }
                            config.lastSyncStatus = SyncProtocol.truncateStatus(res.eval.message)
                            return Outcome(false, res.eval.message, SyncOutcomeKind.TRANSIENT_FAILURE)
                        }
                        (rejKind == ReportRejectionKind.BACKDATED ||
                            rejKind == ReportRejectionKind.FUTURE ||
                            rejKind == ReportRejectionKind.OTHER_409) && hasBatchRows -> {
                            val rescue409 = rescueTimestampConflict(
                                context = context,
                                client = client,
                                db = db,
                                baseUrl = baseUrl,
                                reportUrl = reportUrl,
                                deviceId = deviceId,
                                config = config,
                                apps = pendingApps,
                                pips = pendingPips,
                                media = pendingMedia,
                                hotspots = pendingHotspots,
                                heartbeats = pendingHeartbeats,
                                pingCursor = pingCursor,
                                nowMs = pageNowMs
                            )
                            if (rescue409.transientFailure != null) {
                                config.lastSyncStatus = SyncProtocol.truncateStatus(rescue409.transientFailure.message)
                                return rescue409.transientFailure
                            }
                            totalApps += rescue409.syncedApps
                            totalPips += rescue409.syncedPips
                            totalMedia += rescue409.syncedMedia
                            totalHotspots += rescue409.syncedHotspots
                            totalHeartbeats += rescue409.syncedHeartbeats
                            if (rescue409.advancedCursor) {
                                dropRemainingHeldRows(pageNowMs)
                            }
                            if (rescue409.rescued) {
                                if (pageLimitMs == null) {
                                    break
                                }
                                continue
                            }
                            config.lastSyncStatus = SyncProtocol.truncateStatus(res.eval.message)
                            return Outcome(false, res.eval.message, SyncOutcomeKind.TRANSIENT_FAILURE)
                        }
                        else -> {
                            config.lastSyncStatus = SyncProtocol.truncateStatus(res.eval.message)
                            return Outcome(false, res.eval.message, res.eval.kind)
                        }
                    }
                }

                db.markSyncedAndPrune(
                    appIds = pendingApps.map { it.id },
                    pipIds = pendingPips.map { it.id },
                    mediaIds = pendingMedia.map { it.id },
                    heartbeatTimestamps = pendingHeartbeats.map { it.timestampMs },
                    hotspotIds = pendingHotspots.map { it.id },
                    retainAfterMs = pageNowMs - SEVEN_DAYS_MS
                )

                if (hasBatchRows) {
                    // Fresh rows succeeded, so the server high-water mark moved past remaining held rows.
                    dropRemainingHeldRows(pageNowMs)
                }

                totalApps += pendingApps.size
                totalPips += pendingPips.size
                totalMedia += pendingMedia.size
                totalHotspots += pendingHotspots.size
                totalHeartbeats += pendingHeartbeats.size

                if (pageLimitMs == null) {
                    if (!hasBatchRows && heldRemains) {
                        val msg = SyncProtocol.truncateStatus("Held batch rejected (HTTP $heldRejectHttpCode).")
                        config.lastSyncStatus = msg
                        return Outcome(false, msg, SyncOutcomeKind.TRANSIENT_FAILURE)
                    }
                    break
                }
            }

            val completedAtMs = System.currentTimeMillis()
            config.lastSyncMs = completedAtMs
            advanceUnlockClockSafely(config, completedAtMs)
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

    private fun buildHttpClient(context: Context, shortTimeout: Boolean = false): OkHttpClient {
        val store = ClientCertStore(context)
        val snapshot = store.loadTlsSnapshot()
        return try {
            if (shortTimeout) {
                MtlsSslContextBuilder.buildClient(
                    clientP12Bytes = snapshot.p12Bytes,
                    clientP12Password = snapshot.p12Password,
                    customCaPemBytes = snapshot.customCaBytes,
                    connectTimeoutSec = 3,
                    readTimeoutSec = 4,
                    callTimeoutSec = 4
                )
            } else {
                MtlsSslContextBuilder.buildClient(
                    clientP12Bytes = snapshot.p12Bytes,
                    clientP12Password = snapshot.p12Password,
                    customCaPemBytes = snapshot.customCaBytes
                )
            }
        } finally {
            snapshot.clear()
        }
    }

    private fun maybeApplyServerReportInterval(context: Context, config: AppConfig, rawBody: String) {
        val serverInterval = SyncProtocol.parseServerReportIntervalMinutes(rawBody) ?: return
        if (serverInterval == config.reportIntervalMinutes) {
            return
        }
        try {
            config.reportIntervalMinutes = serverInterval
            SyncScheduler.ensureScheduled(context, forceReschedule = true)
        } catch (_: Exception) {
            // Keep existing schedule if persisting or rescheduling fails.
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

    private fun advanceUnlockClockSafely(config: AppConfig, vararg candidateTimestampsMs: Long) {
        try {
            config.advanceUnlockClockHighWaterMs(*candidateTimestampsMs)
        } catch (_: Exception) {
            // Keep sync running when updating the secondary unlock high-water mark fails.
        }
    }

    private fun deleteKeySafely(keyStore: DeviceKeyStore, alias: String) {
        try {
            keyStore.deleteKey(alias)
        } catch (_: Exception) {
            // Ignore Keystore deletion errors so cleanup does not hide the primary outcome.
        }
    }

    private data class UploadAttemptResult(
        val httpCode: Int,
        val body: String,
        val eval: SyncProtocol.ReportResponseEvaluation
    )

    private data class CategoryRescueResult(
        val syncedApps: Int = 0,
        val syncedPips: Int = 0,
        val syncedMedia: Int = 0,
        val syncedHotspots: Int = 0,
        val syncedHeartbeats: Int = 0,
        val syncedAny: Boolean = false,
        val remainingApps: List<AppSessionRecord> = emptyList(),
        val remainingPips: List<PipSessionRecord> = emptyList(),
        val remainingMedia: List<MediaSessionRecord> = emptyList(),
        val remainingHotspots: List<HotspotSessionRecord> = emptyList(),
        val remainingHeartbeats: List<HeartbeatRecord> = emptyList(),
        val transientFailure: Outcome? = null
    )

    private data class TimestampRescueResult(
        val rescued: Boolean,
        val advancedCursor: Boolean = false,
        val syncedApps: Int = 0,
        val syncedPips: Int = 0,
        val syncedMedia: Int = 0,
        val syncedHotspots: Int = 0,
        val syncedHeartbeats: Int = 0,
        val transientFailure: Outcome? = null
    )

    private fun fetchPingCursor(
        context: Context,
        client: OkHttpClient,
        baseUrl: String,
        deviceId: String,
        config: AppConfig
    ): SyncProtocol.PingCursor {
        return try {
            val phoneTimeMs = System.currentTimeMillis()
            val encodedVersion = URLEncoder.encode(resolveAppVersion(context), "UTF-8")
            val pingUrl = "$baseUrl/ping?device_id=$deviceId&phone_time_ms=$phoneTimeMs&app_version=$encodedVersion"
            val reqBuilder = Request.Builder().url(pingUrl).get()
            if (config.isPaired) {
                attachSignedHeaders(reqBuilder, "GET", pingUrl, deviceId, ByteArray(0), config, timestampMs = phoneTimeMs)
            }
            client.newCall(reqBuilder.build()).execute().use { resp ->
                if (!resp.isSuccessful) {
                    return SyncProtocol.PingCursor()
                }
                val body = SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
                maybeCacheUnlockPublicKey(config, body)
                maybeApplyServerReportInterval(context, config, body)
                val cursor = SyncProtocol.parsePingCursor(body)
                advanceUnlockClockSafely(config, phoneTimeMs, cursor.serverTimeMs)
                cursor
            }
        } catch (e: Exception) {
            // Return an empty cursor on ping failure so the upload continues without server cursor hints.
            Log.w("UsageSyncWorker", "Server ping failed before upload: ${e.javaClass.simpleName}")
            SyncProtocol.PingCursor()
        }
    }

    private fun uploadReportBatch(
        context: Context,
        client: OkHttpClient,
        reportUrl: String,
        deviceId: String,
        config: AppConfig,
        apps: List<AppSessionRecord>,
        pips: List<PipSessionRecord>,
        media: List<MediaSessionRecord>,
        hotspots: List<HotspotSessionRecord>,
        heartbeats: List<HeartbeatRecord>,
        alerts: List<String>,
        nowMs: Long
    ): UploadAttemptResult {
        val batch = ReportBatchPayload(
            batchId = UUID.randomUUID().toString(),
            deviceId = deviceId,
            deviceLabel = config.deviceLabel,
            sentAtMs = nowMs,
            appSessions = apps,
            pipSessions = pips,
            mediaSessions = media,
            heartbeat = heartbeats.lastOrNull(),
            heartbeats = heartbeats,
            hotspotSessions = hotspots,
            integrityAlerts = alerts
        )
        val jsonBytes = batch.toJsonString().toByteArray(Charsets.UTF_8)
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
                timestampMs = nowMs
            )
        }
        var responseBody = ""
        var httpCode = 0
        val eval = client.newCall(reqBuilder.build()).execute().use { resp ->
            httpCode = resp.code
            responseBody = SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
            SyncProtocol.evaluateReportResponse(resp.code, responseBody)
        }
        if (eval.kind == SyncOutcomeKind.SUCCESS) {
            maybeCacheUnlockPublicKey(config, responseBody)
            maybeApplyServerReportInterval(context, config, responseBody)
            if (alerts.isNotEmpty()) {
                config.clearPendingIntegrityAlerts(alerts)
            }
        }
        return UploadAttemptResult(httpCode, responseBody, eval)
    }

    private fun rescueBatchByCategory(
        context: Context,
        client: OkHttpClient,
        db: com.phonemon.app.storage.LocalDatabase,
        reportUrl: String,
        deviceId: String,
        config: AppConfig,
        apps: List<AppSessionRecord>,
        pips: List<PipSessionRecord>,
        media: List<MediaSessionRecord>,
        hotspots: List<HotspotSessionRecord>,
        heartbeats: List<HeartbeatRecord>,
        nowMs: Long
    ): CategoryRescueResult {
        val nonEmptyCount = listOf(
            apps.isNotEmpty(),
            heartbeats.isNotEmpty(),
            media.isNotEmpty(),
            pips.isNotEmpty(),
            hotspots.isNotEmpty()
        ).count { it }
        if (nonEmptyCount <= 1) {
            return CategoryRescueResult(
                remainingApps = apps,
                remainingPips = pips,
                remainingMedia = media,
                remainingHotspots = hotspots,
                remainingHeartbeats = heartbeats
            )
        }

        var syncedApps = 0
        var syncedPips = 0
        var syncedMedia = 0
        var syncedHotspots = 0
        var syncedHeartbeats = 0
        var syncedAny = false
        var remApps = apps
        var remPips = pips
        var remMedia = media
        var remHotspots = hotspots
        var remHeartbeats = heartbeats

        if (apps.isNotEmpty()) {
            val r = uploadReportBatch(context, client, reportUrl, deviceId, config, apps, emptyList(), emptyList(), emptyList(), emptyList(), emptyList(), System.currentTimeMillis())
            if (r.eval.kind == SyncOutcomeKind.SUCCESS) {
                db.markSyncedAndPrune(appIds = apps.map { it.id }, pipIds = emptyList(), mediaIds = emptyList(), retainAfterMs = nowMs - SEVEN_DAYS_MS)
                syncedApps = apps.size
                remApps = emptyList()
                syncedAny = true
            } else if (SyncProtocol.classifyReportRejection(r.httpCode, r.body) == ReportRejectionKind.TRANSIENT) {
                return CategoryRescueResult(transientFailure = Outcome(false, r.eval.message, r.eval.kind))
            }
        }
        if (heartbeats.isNotEmpty()) {
            val r = uploadReportBatch(context, client, reportUrl, deviceId, config, emptyList(), emptyList(), emptyList(), emptyList(), heartbeats, emptyList(), System.currentTimeMillis())
            if (r.eval.kind == SyncOutcomeKind.SUCCESS) {
                db.markSyncedAndPrune(appIds = emptyList(), pipIds = emptyList(), mediaIds = emptyList(), heartbeatTimestamps = heartbeats.map { it.timestampMs }, retainAfterMs = nowMs - SEVEN_DAYS_MS)
                syncedHeartbeats = heartbeats.size
                remHeartbeats = emptyList()
                syncedAny = true
            } else if (SyncProtocol.classifyReportRejection(r.httpCode, r.body) == ReportRejectionKind.TRANSIENT) {
                return CategoryRescueResult(transientFailure = Outcome(false, r.eval.message, r.eval.kind))
            }
        }
        if (media.isNotEmpty()) {
            val r = uploadReportBatch(context, client, reportUrl, deviceId, config, emptyList(), emptyList(), media, emptyList(), emptyList(), emptyList(), System.currentTimeMillis())
            if (r.eval.kind == SyncOutcomeKind.SUCCESS) {
                db.markSyncedAndPrune(appIds = emptyList(), pipIds = emptyList(), mediaIds = media.map { it.id }, retainAfterMs = nowMs - SEVEN_DAYS_MS)
                syncedMedia = media.size
                remMedia = emptyList()
                syncedAny = true
            } else if (SyncProtocol.classifyReportRejection(r.httpCode, r.body) == ReportRejectionKind.TRANSIENT) {
                return CategoryRescueResult(transientFailure = Outcome(false, r.eval.message, r.eval.kind))
            }
        }
        if (pips.isNotEmpty()) {
            val r = uploadReportBatch(context, client, reportUrl, deviceId, config, emptyList(), pips, emptyList(), emptyList(), emptyList(), emptyList(), System.currentTimeMillis())
            if (r.eval.kind == SyncOutcomeKind.SUCCESS) {
                db.markSyncedAndPrune(appIds = emptyList(), pipIds = pips.map { it.id }, mediaIds = emptyList(), retainAfterMs = nowMs - SEVEN_DAYS_MS)
                syncedPips = pips.size
                remPips = emptyList()
                syncedAny = true
            } else if (SyncProtocol.classifyReportRejection(r.httpCode, r.body) == ReportRejectionKind.TRANSIENT) {
                return CategoryRescueResult(transientFailure = Outcome(false, r.eval.message, r.eval.kind))
            }
        }
        if (hotspots.isNotEmpty()) {
            val r = uploadReportBatch(context, client, reportUrl, deviceId, config, emptyList(), emptyList(), emptyList(), hotspots, emptyList(), emptyList(), System.currentTimeMillis())
            if (r.eval.kind == SyncOutcomeKind.SUCCESS) {
                db.markSyncedAndPrune(appIds = emptyList(), pipIds = emptyList(), mediaIds = emptyList(), hotspotIds = hotspots.map { it.id }, retainAfterMs = nowMs - SEVEN_DAYS_MS)
                syncedHotspots = hotspots.size
                remHotspots = emptyList()
                syncedAny = true
            } else if (SyncProtocol.classifyReportRejection(r.httpCode, r.body) == ReportRejectionKind.TRANSIENT) {
                return CategoryRescueResult(transientFailure = Outcome(false, r.eval.message, r.eval.kind))
            }
        }

        return CategoryRescueResult(
            syncedApps = syncedApps,
            syncedPips = syncedPips,
            syncedMedia = syncedMedia,
            syncedHotspots = syncedHotspots,
            syncedHeartbeats = syncedHeartbeats,
            syncedAny = syncedAny,
            remainingApps = remApps,
            remainingPips = remPips,
            remainingMedia = remMedia,
            remainingHotspots = remHotspots,
            remainingHeartbeats = remHeartbeats
        )
    }

    private fun rescueTimestampConflict(
        context: Context,
        client: OkHttpClient,
        db: com.phonemon.app.storage.LocalDatabase,
        baseUrl: String,
        reportUrl: String,
        deviceId: String,
        config: AppConfig,
        apps: List<AppSessionRecord>,
        pips: List<PipSessionRecord>,
        media: List<MediaSessionRecord>,
        hotspots: List<HotspotSessionRecord>,
        heartbeats: List<HeartbeatRecord>,
        pingCursor: SyncProtocol.PingCursor,
        nowMs: Long
    ): TimestampRescueResult {
        val refreshedCursor = fetchPingCursor(context, client, baseUrl, deviceId, config)
        val effectiveCursor = SyncProtocol.PingCursor(
            serverTimeMs = if (refreshedCursor.serverTimeMs > 0L) {
                refreshedCursor.serverTimeMs
            } else {
                pingCursor.serverTimeMs
            },
            lastReportedPointMs = maxOf(refreshedCursor.lastReportedPointMs, pingCursor.lastReportedPointMs)
        )
        val minMs = effectiveCursor.lastReportedPointMs
        val maxMs = if (effectiveCursor.serverTimeMs > 0L) {
            effectiveCursor.serverTimeMs + CLOCK_SKEW_WINDOW_MS
        } else {
            0L
        }

        fun outOfWindow(tsMs: Long): Boolean {
            return (minMs > 0L && tsMs < minMs) || (maxMs > 0L && tsMs > maxMs)
        }

        if (minMs > 0L || maxMs > 0L) {
            val badApps = apps.filter { outOfWindow(it.endMs) }
            val goodApps = apps.filterNot { outOfWindow(it.endMs) }
            val badPips = pips.filter { outOfWindow(it.endMs) }
            val goodPips = pips.filterNot { outOfWindow(it.endMs) }
            val badMedia = media.filter { outOfWindow(it.endMs) }
            val goodMedia = media.filterNot { outOfWindow(it.endMs) }
            val badHotspots = hotspots.filter { outOfWindow(it.endMs) }
            val goodHotspots = hotspots.filterNot { outOfWindow(it.endMs) }
            val badHbs = heartbeats.filter { outOfWindow(it.timestampMs) }
            val goodHbs = heartbeats.filterNot { outOfWindow(it.timestampMs) }

            val droppedAny = badApps.isNotEmpty() || badPips.isNotEmpty() ||
                badMedia.isNotEmpty() || badHotspots.isNotEmpty() || badHbs.isNotEmpty()
            if (droppedAny) {
                db.markSyncedAndPrune(
                    appIds = badApps.map { it.id },
                    pipIds = badPips.map { it.id },
                    mediaIds = badMedia.map { it.id },
                    heartbeatTimestamps = badHbs.map { it.timestampMs },
                    hotspotIds = badHotspots.map { it.id },
                    retainAfterMs = nowMs - SEVEN_DAYS_MS
                )
                config.addPendingIntegrityAlert("batch_quarantined_http_409")

                val hasGood = goodApps.isNotEmpty() || goodPips.isNotEmpty() ||
                    goodMedia.isNotEmpty() || goodHotspots.isNotEmpty() || goodHbs.isNotEmpty()
                if (!hasGood) {
                    return TimestampRescueResult(rescued = true, advancedCursor = false)
                }
                val retryAlerts = config.getPendingIntegrityAlerts()
                val retryRes = uploadReportBatch(
                    context = context,
                    client = client,
                    reportUrl = reportUrl,
                    deviceId = deviceId,
                    config = config,
                    apps = goodApps,
                    pips = goodPips,
                    media = goodMedia,
                    hotspots = goodHotspots,
                    heartbeats = goodHbs,
                    alerts = retryAlerts,
                    nowMs = System.currentTimeMillis()
                )
                if (retryRes.eval.kind == SyncOutcomeKind.SUCCESS) {
                    db.markSyncedAndPrune(
                        appIds = goodApps.map { it.id },
                        pipIds = goodPips.map { it.id },
                        mediaIds = goodMedia.map { it.id },
                        heartbeatTimestamps = goodHbs.map { it.timestampMs },
                        hotspotIds = goodHotspots.map { it.id },
                        retainAfterMs = nowMs - SEVEN_DAYS_MS
                    )
                    return TimestampRescueResult(
                        rescued = true,
                        advancedCursor = true,
                        syncedApps = goodApps.size,
                        syncedPips = goodPips.size,
                        syncedMedia = goodMedia.size,
                        syncedHotspots = goodHotspots.size,
                        syncedHeartbeats = goodHbs.size
                    )
                }
                return when (SyncProtocol.classifyReportRejection(retryRes.httpCode, retryRes.body)) {
                    ReportRejectionKind.TRANSIENT -> {
                        TimestampRescueResult(
                            rescued = false,
                            transientFailure = Outcome(false, retryRes.eval.message, retryRes.eval.kind)
                        )
                    }
                    ReportRejectionKind.HOLDABLE -> {
                        val catRes = rescueBatchByCategory(
                            context = context,
                            client = client,
                            db = db,
                            reportUrl = reportUrl,
                            deviceId = deviceId,
                            config = config,
                            apps = goodApps,
                            pips = goodPips,
                            media = goodMedia,
                            hotspots = goodHotspots,
                            heartbeats = goodHbs,
                            nowMs = nowMs
                        )
                        if (catRes.transientFailure != null) {
                            return TimestampRescueResult(
                                rescued = false,
                                syncedApps = catRes.syncedApps,
                                syncedPips = catRes.syncedPips,
                                syncedMedia = catRes.syncedMedia,
                                syncedHotspots = catRes.syncedHotspots,
                                syncedHeartbeats = catRes.syncedHeartbeats,
                                transientFailure = catRes.transientFailure
                            )
                        }
                        val hasRemaining = catRes.remainingApps.isNotEmpty() ||
                            catRes.remainingPips.isNotEmpty() ||
                            catRes.remainingMedia.isNotEmpty() ||
                            catRes.remainingHotspots.isNotEmpty() ||
                            catRes.remainingHeartbeats.isNotEmpty()
                        if (hasRemaining) {
                            val pruned = db.markHeldAndPrune(
                                appIds = catRes.remainingApps.map { it.id },
                                pipIds = catRes.remainingPips.map { it.id },
                                mediaIds = catRes.remainingMedia.map { it.id },
                                heartbeatTimestamps = catRes.remainingHeartbeats.map { it.timestampMs },
                                hotspotIds = catRes.remainingHotspots.map { it.id },
                                retainAfterMs = nowMs - SEVEN_DAYS_MS
                            )
                            if (pruned > 0) {
                                config.addPendingIntegrityAlert("held_rows_expired_http_${retryRes.httpCode}")
                            }
                        }
                        TimestampRescueResult(
                            rescued = !hasRemaining,
                            advancedCursor = catRes.syncedAny,
                            syncedApps = catRes.syncedApps,
                            syncedPips = catRes.syncedPips,
                            syncedMedia = catRes.syncedMedia,
                            syncedHotspots = catRes.syncedHotspots,
                            syncedHeartbeats = catRes.syncedHeartbeats
                        )
                    }
                    else -> {
                        db.markSyncedAndPrune(
                            appIds = goodApps.map { it.id },
                            pipIds = goodPips.map { it.id },
                            mediaIds = goodMedia.map { it.id },
                            heartbeatTimestamps = goodHbs.map { it.timestampMs },
                            hotspotIds = goodHotspots.map { it.id },
                            retainAfterMs = nowMs - SEVEN_DAYS_MS
                        )
                        TimestampRescueResult(rescued = false)
                    }
                }
            }
        }

        // Cursor unknown or no rows matched window: quarantine rejected telemetry rows while preserving alerts.
        db.markSyncedAndPrune(
            appIds = apps.map { it.id },
            pipIds = pips.map { it.id },
            mediaIds = media.map { it.id },
            heartbeatTimestamps = heartbeats.map { it.timestampMs },
            hotspotIds = hotspots.map { it.id },
            retainAfterMs = nowMs - SEVEN_DAYS_MS
        )
        config.addPendingIntegrityAlert("batch_quarantined_http_409")
        return TimestampRescueResult(rescued = false)
    }

    private fun closeHttpClient(client: OkHttpClient?) {
        if (client == null) return
        client.dispatcher.executorService.shutdown()
        client.connectionPool.evictAll()
    }
}
