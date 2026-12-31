package com.phonemon.app.ui

import android.content.ActivityNotFoundException
import android.content.Intent
import android.content.res.ColorStateList
import android.graphics.Color
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.SystemClock
import android.provider.Settings
import android.text.TextUtils
import android.view.Gravity
import android.view.View
import android.widget.CheckBox
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import com.google.android.material.bottomnavigation.BottomNavigationView
import com.google.android.material.button.MaterialButton
import com.google.android.material.card.MaterialCardView
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.phonemon.app.BuildConfig
import com.phonemon.app.PhoneMonApp
import com.phonemon.app.R
import com.phonemon.app.core.LocalActivityAggregator
import com.phonemon.app.security.ClientCertStore
import com.phonemon.app.security.DeviceKeyStore
import com.phonemon.app.security.PairingQrParser
import com.phonemon.app.security.UnlockQrVerifier
import com.phonemon.app.service.PermissionHelper
import com.phonemon.app.storage.AppConfig
import com.phonemon.app.storage.ConfigValidator
import com.phonemon.app.sync.ApkSessionInstaller
import com.phonemon.app.sync.AppUpdater
import com.phonemon.app.sync.SyncProtocol
import com.phonemon.app.sync.SyncRunner
import com.phonemon.app.sync.SyncScheduler
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.text.SimpleDateFormat
import java.util.Calendar
import java.util.Date
import java.util.Locale
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors

class MainActivity : AppCompatActivity() {
    private lateinit var config: AppConfig
    private lateinit var certStore: ClientCertStore
    private val ioExecutor = Executors.newSingleThreadExecutor()
    private val mutationExecutor: ExecutorService
        get() = (application as PhoneMonApp).mutationExecutor

    private lateinit var activityScrollView: ScrollView
    private lateinit var settingsScrollView: ScrollView
    private lateinit var bottomNav: BottomNavigationView
    private lateinit var btnPrevDay: MaterialButton
    private lateinit var btnNextDay: MaterialButton
    private lateinit var txtActivityDate: TextView
    private lateinit var txtTotalScreen: TextView
    private lateinit var txtTotalForeground: TextView
    private lateinit var txtTotalPip: TextView
    private lateinit var txtTotalLockedMedia: TextView
    private lateinit var activityTimelineView: ActivityTimelineView
    private lateinit var appTotalsContainer: LinearLayout

    private lateinit var txtStatusSummary: TextView
    private lateinit var txtCertStatus: TextView
    private lateinit var txtPairingStatus: TextView
    private lateinit var txtResult: TextView
    private lateinit var cardSettingsLock: MaterialCardView
    private lateinit var txtLockStatus: TextView
    private lateinit var btnUnlockQr: MaterialButton
    private lateinit var btnLockSettings: MaterialButton
    private lateinit var editIngestUrl: EditText
    private lateinit var editDeviceId: EditText
    private lateinit var editDeviceLabel: EditText
    private lateinit var editReportInterval: EditText
    private lateinit var editP12Password: EditText
    private lateinit var editPairingToken: EditText
    private lateinit var checkWifiOnly: CheckBox
    private lateinit var btnUsageAccess: MaterialButton
    private lateinit var btnNotificationAccess: MaterialButton
    private lateinit var btnAccessibility: MaterialButton
    private lateinit var btnBatteryOpt: MaterialButton
    private lateinit var btnSaveConfig: MaterialButton
    private lateinit var btnImportP12: MaterialButton
    private lateinit var btnImportCa: MaterialButton
    private lateinit var btnClearCerts: MaterialButton
    private lateinit var btnScanQr: MaterialButton
    private lateinit var btnPairDevice: MaterialButton
    private lateinit var btnTestConnection: MaterialButton
    private lateinit var btnSyncNow: MaterialButton
    private lateinit var txtUpdateStatus: TextView
    private lateinit var btnCheckUpdate: MaterialButton
    private lateinit var btnDownloadInstallUpdate: MaterialButton
    private lateinit var btnClearLocalData: MaterialButton
    private lateinit var btnResetAllState: MaterialButton

    private var unlockedUntilElapsedMs: Long = 0L
    private var networkBusy: Boolean = false
    private var availableUpdate: AppUpdater.UpdateMetadata? = null
    private var downloadedApkFile: File? = null
    private var selectedDayOffset: Int = 0 // 0 = Today, -6 = 6 days ago (7 days total)

    private val pickP12 = registerForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
        if (uri != null) importP12(uri)
    }

    private val pickCa = registerForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
        if (uri != null) importCa(uri)
    }

    private val scanQrLauncher = registerForActivityResult(QrScannerActivity.Contract()) { raw ->
        if (raw == null) return@registerForActivityResult
        if (isSettingsLocked()) {
            txtResult.text = SETTINGS_LOCKED_MESSAGE
            return@registerForActivityResult
        }
        val parsed = PairingQrParser.parse(raw)
        if (parsed == null) {
            txtResult.text = "Scanned QR code is not a valid PhoneMon pairing code."
            return@registerForActivityResult
        }
        editPairingToken.setText(parsed.token)
        if (!parsed.ingestUrl.isNullOrBlank()) {
            val urlCheck = ConfigValidator.validateIngestBaseUrl(parsed.ingestUrl)
            if (urlCheck is ConfigValidator.ValidationResult.Valid) {
                editIngestUrl.setText(urlCheck.normalized)
            }
        }
        if (!parsed.deviceId.isNullOrBlank()) {
            val devCheck = ConfigValidator.validateDeviceId(parsed.deviceId)
            if (devCheck is ConfigValidator.ValidationResult.Valid) {
                editDeviceId.setText(devCheck.normalized)
            }
        }
        if (!parsed.deviceLabel.isNullOrBlank()) {
            editDeviceLabel.setText(parsed.deviceLabel.take(128))
        }
        if (parsed.reportIntervalMinutes != null) {
            val intCheck = ConfigValidator.validateReportIntervalMinutes(parsed.reportIntervalMinutes.toString())
            if (intCheck is ConfigValidator.ValidationResult.Valid) {
                editReportInterval.setText(intCheck.normalized)
            }
        }
        if (parsed.wifiOnly != null) {
            checkWifiOnly.isChecked = parsed.wifiOnly
        }
        if (!persistFormSettings()) {
            return@registerForActivityResult
        }
        SyncScheduler.ensureScheduled(this, forceReschedule = true)
        startPairing(parsed.token)
    }

    private val scanUnlockQrLauncher = registerForActivityResult(QrScannerActivity.Contract()) { raw ->
        if (raw == null) return@registerForActivityResult
        val wallNowMs = System.currentTimeMillis()
        val effectiveNowMs = try {
            config.advanceUnlockClockHighWaterMs(wallNowMs)
        } catch (_: IOException) {
            // Fall back to the in-memory high-water mark when persisting the clock update fails.
            UnlockQrVerifier.effectiveNowMs(wallNowMs, config.unlockClockHighWaterMs)
        }
        val verifyResult = UnlockQrVerifier.verify(
            rawQr = raw,
            expectedDeviceId = config.deviceId,
            unlockPublicKeySpkiB64 = config.unlockPublicKeySpkiB64,
            nowMs = effectiveNowMs,
            isNonceUsed = { nonce -> config.isUnlockNonceUsed(nonce) }
        )
        when (verifyResult) {
            is UnlockQrVerifier.VerifyResult.Valid -> {
                try {
                    config.recordUsedUnlockNonce(verifyResult.nonce, verifyResult.issuedAtMs, effectiveNowMs)
                } catch (e: IOException) {
                    txtResult.text = SyncProtocol.truncateStatus(
                        "Cannot save unlock state: ${e.message ?: e.javaClass.simpleName}"
                    )
                    return@registerForActivityResult
                }
                unlockedUntilElapsedMs = SystemClock.elapsedRealtime() + UNLOCK_SESSION_MS
                txtResult.text = "PhoneMon unlocked settings for this session."
                applyLockUiState()
                refreshStatus()
            }
            is UnlockQrVerifier.VerifyResult.Rejected -> {
                txtResult.text = verifyResult.reason
            }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        // Own system bar and IME insets explicitly so adjustResize does not double-pad
        // mainRootContainer and squash the bottom navigation bar to the top of the screen.
        WindowCompat.setDecorFitsSystemWindows(window, false)
        setContentView(R.layout.activity_main)

        val mainRoot = findViewById<LinearLayout>(R.id.mainRootContainer)
        bottomNav = findViewById(R.id.bottomNav)
        ViewCompat.setOnApplyWindowInsetsListener(mainRoot) { view, insets ->
            val sysBars = insets.getInsets(WindowInsetsCompat.Type.systemBars())
            val ime = insets.getInsets(WindowInsetsCompat.Type.ime())
            val imeVisible = insets.isVisible(WindowInsetsCompat.Type.ime())
            bottomNav.visibility = if (imeVisible) View.GONE else View.VISIBLE
            val bottomInset = maxOf(sysBars.bottom, ime.bottom)
            view.setPadding(sysBars.left, sysBars.top, sysBars.right, bottomInset)
            WindowInsetsCompat.CONSUMED
        }

        config = AppConfig(this)
        certStore = ClientCertStore(this)

        activityScrollView = findViewById(R.id.activityScrollView)
        settingsScrollView = findViewById(R.id.rootScrollView)
        btnPrevDay = findViewById(R.id.btnPrevDay)
        btnNextDay = findViewById(R.id.btnNextDay)
        txtActivityDate = findViewById(R.id.txtActivityDate)
        txtTotalScreen = findViewById(R.id.txtTotalScreen)
        txtTotalForeground = findViewById(R.id.txtTotalForeground)
        txtTotalPip = findViewById(R.id.txtTotalPip)
        txtTotalLockedMedia = findViewById(R.id.txtTotalLockedMedia)
        activityTimelineView = findViewById(R.id.activityTimelineView)
        appTotalsContainer = findViewById(R.id.appTotalsContainer)

        btnPrevDay.setOnClickListener {
            if (selectedDayOffset > -(MAX_HISTORY_DAYS - 1)) {
                selectedDayOffset -= 1
                loadActivityForSelectedDay()
            }
        }
        btnNextDay.setOnClickListener {
            if (selectedDayOffset < 0) {
                selectedDayOffset += 1
                loadActivityForSelectedDay()
            }
        }
        bottomNav.setOnItemSelectedListener { item ->
            when (item.itemId) {
                R.id.nav_activity -> {
                    showTab(showActivity = true)
                    true
                }
                R.id.nav_settings -> {
                    showTab(showActivity = false)
                    true
                }
                else -> false
            }
        }

        txtStatusSummary = findViewById(R.id.txtStatusSummary)
        txtCertStatus = findViewById(R.id.txtCertStatus)
        txtPairingStatus = findViewById(R.id.txtPairingStatus)
        txtResult = findViewById(R.id.txtResult)
        findViewById<TextView>(R.id.txtAppVersion).text = "Version ${BuildConfig.VERSION_NAME}"
        cardSettingsLock = findViewById(R.id.cardSettingsLock)
        txtLockStatus = findViewById(R.id.txtLockStatus)
        btnUnlockQr = findViewById(R.id.btnUnlockQr)
        btnLockSettings = findViewById(R.id.btnLockSettings)
        editIngestUrl = findViewById(R.id.editIngestUrl)
        editDeviceId = findViewById(R.id.editDeviceId)
        editDeviceLabel = findViewById(R.id.editDeviceLabel)
        editReportInterval = findViewById(R.id.editReportInterval)
        editP12Password = findViewById(R.id.editP12Password)
        editPairingToken = findViewById(R.id.editPairingToken)
        checkWifiOnly = findViewById(R.id.checkWifiOnly)
        btnUsageAccess = findViewById(R.id.btnUsageAccess)
        btnNotificationAccess = findViewById(R.id.btnNotificationAccess)
        btnAccessibility = findViewById(R.id.btnAccessibility)
        btnBatteryOpt = findViewById(R.id.btnBatteryOpt)
        btnSaveConfig = findViewById(R.id.btnSaveConfig)
        btnImportP12 = findViewById(R.id.btnImportP12)
        btnImportCa = findViewById(R.id.btnImportCa)
        btnClearCerts = findViewById(R.id.btnClearCerts)
        btnScanQr = findViewById(R.id.btnScanQr)
        btnPairDevice = findViewById(R.id.btnPairDevice)
        btnTestConnection = findViewById(R.id.btnTestConnection)
        btnSyncNow = findViewById(R.id.btnSyncNow)
        txtUpdateStatus = findViewById(R.id.txtUpdateStatus)
        btnCheckUpdate = findViewById(R.id.btnCheckUpdate)
        btnDownloadInstallUpdate = findViewById(R.id.btnDownloadInstallUpdate)
        btnClearLocalData = findViewById(R.id.btnClearLocalData)
        btnResetAllState = findViewById(R.id.btnResetAllState)

        btnUnlockQr.setOnClickListener {
            scanUnlockQrLauncher.launch("Scan the unlock QR code on the PhoneMon dashboard. It expires after 3 minutes.")
        }
        btnLockSettings.setOnClickListener {
            unlockedUntilElapsedMs = 0L
            txtResult.text = "PhoneMon locked settings."
            applyLockUiState()
            refreshStatus()
        }

        editIngestUrl.setText(config.ingestBaseUrl)
        editDeviceId.setText(config.deviceId)
        editDeviceLabel.setText(config.deviceLabel)
        editReportInterval.setText(config.reportIntervalMinutes.toString())
        checkWifiOnly.isChecked = config.wifiOnly

        btnUsageAccess.setOnClickListener {
            openSettings(
                Intent(Settings.ACTION_USAGE_ACCESS_SETTINGS),
                "The settings screen for Usage Access is not available on this device."
            )
        }
        btnNotificationAccess.setOnClickListener {
            openSettings(
                Intent(Settings.ACTION_NOTIFICATION_LISTENER_SETTINGS),
                "The settings screen for Notification Access is not available on this device."
            )
        }
        btnAccessibility.setOnClickListener {
            openSettings(
                Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS),
                "The settings screen for Accessibility is not available on this device."
            )
        }
        btnBatteryOpt.setOnClickListener {
            val intent = Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS).apply {
                data = Uri.parse("package:$packageName")
            }
            openSettings(
                intent,
                "The settings screen for Battery Optimization is not available on this device."
            )
        }

        btnSaveConfig.setOnClickListener {
            if (isSettingsLocked()) {
                txtResult.text = SETTINGS_LOCKED_MESSAGE
                return@setOnClickListener
            }
            if (!persistFormSettings()) {
                return@setOnClickListener
            }
            SyncScheduler.ensureScheduled(this, forceReschedule = true)
            txtResult.text = "PhoneMon saved settings."
        }

        btnImportP12.setOnClickListener {
            if (isSettingsLocked()) {
                txtResult.text = SETTINGS_LOCKED_MESSAGE
                return@setOnClickListener
            }
            pickP12.launch(arrayOf("application/x-pkcs12", "application/octet-stream", "*/*"))
        }
        btnImportCa.setOnClickListener {
            if (isSettingsLocked()) {
                txtResult.text = SETTINGS_LOCKED_MESSAGE
                return@setOnClickListener
            }
            pickCa.launch(arrayOf("application/x-x509-ca-cert", "application/x-pem-file", "*/*"))
        }
        btnClearCerts.setOnClickListener {
            if (isSettingsLocked()) {
                txtResult.text = SETTINGS_LOCKED_MESSAGE
                return@setOnClickListener
            }
            txtResult.text = "Deleting saved certificates..."
            mutationExecutor.execute {
                val message = try {
                    certStore.clearClientCertificate()
                    certStore.clearCustomCa()
                    "Deleted saved certificates."
                } catch (e: Exception) {
                    SyncProtocol.truncateStatus("Cannot delete certificates: ${e.message ?: e.javaClass.simpleName}")
                }
                runIfActive {
                    txtResult.text = message
                    refreshStatus()
                }
            }
        }

        btnScanQr.setOnClickListener {
            if (isSettingsLocked()) {
                txtResult.text = SETTINGS_LOCKED_MESSAGE
                return@setOnClickListener
            }
            scanQrLauncher.launch("Scan the pairing QR code on the PhoneMon dashboard.")
        }

        btnPairDevice.setOnClickListener {
            if (isSettingsLocked()) {
                txtResult.text = SETTINGS_LOCKED_MESSAGE
                return@setOnClickListener
            }
            startPairing(editPairingToken.text.toString())
        }

        btnTestConnection.setOnClickListener {
            setNetworkButtonsEnabled(false)
            txtResult.text = "Testing mTLS connection..."
            ioExecutor.execute {
                val res = SyncRunner.ping(applicationContext)
                runIfActive {
                    txtResult.text = if (isSettingsLocked()) {
                        if (res.success) "Connection OK" else "Connection failed"
                    } else {
                        res.message
                    }
                    setNetworkButtonsEnabled(true)
                }
            }
        }

        btnSyncNow.setOnClickListener {
            setNetworkButtonsEnabled(false)
            txtResult.text = "Collecting and uploading..."
            ioExecutor.execute {
                val res = SyncRunner.syncOnce(applicationContext)
                runIfActive {
                    txtResult.text = if (isSettingsLocked()) {
                        if (res.success) "Sync completed" else "Sync failed. PhoneMon will retry automatically."
                    } else {
                        res.message
                    }
                    setNetworkButtonsEnabled(true)
                    refreshStatus()
                }
            }
        }

        btnCheckUpdate.setOnClickListener {
            checkForAppUpdate()
        }

        btnDownloadInstallUpdate.setOnClickListener {
            downloadAndInstallAppUpdate()
        }

        btnClearLocalData.setOnClickListener {
            if (isSettingsLocked()) {
                txtResult.text = SETTINGS_LOCKED_MESSAGE
                return@setOnClickListener
            }
            MaterialAlertDialogBuilder(this)
                .setTitle("Clear Local Data?")
                .setMessage(
                    "PhoneMon will delete all local activity records on this device. Pairing, certificates, and server settings stay intact."
                )
                .setNegativeButton("Cancel", null)
                .setPositiveButton("Clear Data") { _, _ ->
                    clearLocalDataConfirmed()
                }
                .show()
        }

        btnResetAllState.setOnClickListener {
            if (isSettingsLocked()) {
                txtResult.text = SETTINGS_LOCKED_MESSAGE
                return@setOnClickListener
            }
            MaterialAlertDialogBuilder(this)
                .setTitle("Reset All State?")
                .setMessage(
                    "PhoneMon will delete all local data, saved certificates, pairing keys, and settings. Import certificates again. Then pair this device again."
                )
                .setNegativeButton("Cancel", null)
                .setPositiveButton("Reset Everything") { _, _ ->
                    resetAllStateConfirmed()
                }
                .show()
        }

        val initialTab = if (config.isPaired) R.id.nav_activity else R.id.nav_settings
        bottomNav.selectedItemId = initialTab
        showTab(showActivity = (initialTab == R.id.nav_activity))
    }

    override fun onResume() {
        super.onResume()
        applyLockUiState()
        refreshStatus()
        if (activityScrollView.visibility == View.VISIBLE) {
            loadActivityForSelectedDay()
        }
    }

    private fun showTab(showActivity: Boolean) {
        activityScrollView.visibility = if (showActivity) View.VISIBLE else View.GONE
        settingsScrollView.visibility = if (showActivity) View.GONE else View.VISIBLE
        if (showActivity) {
            loadActivityForSelectedDay()
        } else {
            applyLockUiState()
            refreshStatus()
        }
    }

    private fun loadActivityForSelectedDay() {
        val offset = selectedDayOffset.coerceIn(-(MAX_HISTORY_DAYS - 1), 0)
        selectedDayOffset = offset
        btnPrevDay.isEnabled = offset > -(MAX_HISTORY_DAYS - 1)
        btnNextDay.isEnabled = offset < 0

        val cal = Calendar.getInstance().apply {
            set(Calendar.HOUR_OF_DAY, 0)
            set(Calendar.MINUTE, 0)
            set(Calendar.SECOND, 0)
            set(Calendar.MILLISECOND, 0)
            add(Calendar.DAY_OF_YEAR, offset)
        }
        val dayStartMs = cal.timeInMillis
        cal.add(Calendar.DAY_OF_YEAR, 1)
        val dayEndMs = cal.timeInMillis

        val dateFmt = SimpleDateFormat("EEE, MMM d", Locale.getDefault())
        val dayLabel = when (offset) {
            0 -> "Today (${dateFmt.format(Date(dayStartMs))})"
            -1 -> "Yesterday (${dateFmt.format(Date(dayStartMs))})"
            else -> dateFmt.format(Date(dayStartMs))
        }
        txtActivityDate.text = dayLabel

        val appContext = applicationContext
        ioExecutor.execute {
            if (offset == 0) {
                try {
                    SyncRunner.collectUsageEvents(appContext)
                } catch (_: Exception) {
                    // Display already stored local data if live usage collection fails.
                }
            }
            val db = (appContext as PhoneMonApp).database
            val apps = db.getAppSessionsInRange(dayStartMs, dayEndMs)
            val pips = db.getPipSessionsInRange(dayStartMs, dayEndMs)
            val lockedMedia = db.getLockedMediaSessionsInRange(dayStartMs, dayEndMs)
            val summary = LocalActivityAggregator.summarizeDay(
                dayStartMs = dayStartMs,
                dayEndMs = dayEndMs,
                appSessions = apps,
                pipSessions = pips,
                lockedMediaSessions = lockedMedia
            )
            runIfActive {
                if (selectedDayOffset != offset) return@runIfActive
                txtTotalScreen.text = LocalActivityAggregator.formatDuration(summary.totalScreenMs)
                txtTotalForeground.text = LocalActivityAggregator.formatDuration(summary.totalForegroundMs)
                txtTotalPip.text = LocalActivityAggregator.formatDuration(summary.totalPipMs)
                txtTotalLockedMedia.text = LocalActivityAggregator.formatDuration(summary.totalLockedMediaMs)
                activityTimelineView.setBuckets(summary.buckets)
                renderAppTotalsList(summary.appTotals)
            }
        }
    }

    private fun renderAppTotalsList(items: List<LocalActivityAggregator.AppTotal>) {
        appTotalsContainer.removeAllViews()
        if (items.isEmpty()) {
            val empty = TextView(this).apply {
                text = "PhoneMon recorded no app activity for this day."
                textSize = 13f
                setPadding(0, dp(6), 0, dp(6))
            }
            appTotalsContainer.addView(empty)
            return
        }
        for (item in items) {
            val row = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
                setPadding(0, dp(8), 0, dp(8))
            }
            val nameView = TextView(this).apply {
                text = item.appLabel
                textSize = 14f
                maxLines = 1
                ellipsize = TextUtils.TruncateAt.END
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            }
            val durView = TextView(this).apply {
                text = LocalActivityAggregator.formatDuration(item.durationMs)
                textSize = 14f
                setPadding(dp(12), 0, 0, 0)
            }
            row.addView(nameView)
            row.addView(durView)
            appTotalsContainer.addView(row)
        }
    }

    private fun dp(value: Int): Int = (value * resources.displayMetrics.density).toInt()

    override fun onDestroy() {
        unlockedUntilElapsedMs = 0L
        ioExecutor.shutdown()
        super.onDestroy()
    }

    private fun isSettingsLocked(): Boolean {
        if (!config.isPaired) return false
        return SystemClock.elapsedRealtime() >= unlockedUntilElapsedMs
    }

    private fun applyLockUiState() {
        val paired = config.isPaired
        val locked = isSettingsLocked()
        cardSettingsLock.visibility = if (paired) View.VISIBLE else View.GONE
        if (paired) {
            if (locked) {
                txtLockStatus.text =
                    "PhoneMon locks settings while this device is paired. To edit settings, scan an unlock QR code from the dashboard."
                btnUnlockQr.visibility = View.VISIBLE
                btnLockSettings.visibility = View.GONE
            } else {
                txtLockStatus.text =
                    "PhoneMon unlocked settings for this session. Tap Lock Settings Now when you finish."
                btnUnlockQr.visibility = View.GONE
                btnLockSettings.visibility = View.VISIBLE
            }
        }

        val editable = !locked
        editIngestUrl.isEnabled = editable
        editDeviceId.isEnabled = editable
        editDeviceLabel.isEnabled = editable
        editReportInterval.isEnabled = editable
        checkWifiOnly.isEnabled = editable
        btnSaveConfig.isEnabled = editable
        editP12Password.isEnabled = editable
        btnImportP12.isEnabled = editable
        btnImportCa.isEnabled = editable
        btnClearCerts.isEnabled = editable
        editPairingToken.isEnabled = editable
        btnScanQr.isEnabled = editable && !networkBusy
        btnPairDevice.isEnabled = editable && !networkBusy
        btnTestConnection.isEnabled = !networkBusy
        btnSyncNow.isEnabled = !networkBusy
        btnCheckUpdate.isEnabled = !networkBusy
        btnDownloadInstallUpdate.isEnabled = !networkBusy
        btnClearLocalData.isEnabled = editable && !networkBusy
        btnResetAllState.isEnabled = editable && !networkBusy
    }

    private fun clearLocalDataConfirmed() {
        if (isSettingsLocked()) {
            txtResult.text = SETTINGS_LOCKED_MESSAGE
            return
        }
        setNetworkButtonsEnabled(false)
        txtResult.text = "Clearing local data..."
        val appContext = applicationContext
        mutationExecutor.execute {
            val message = try {
                val db = (appContext as PhoneMonApp).database
                db.clearAllTelemetry(reseal = true)
                config.clearLocalTrackingState(System.currentTimeMillis())
                "PhoneMon cleared all local activity data."
            } catch (e: Exception) {
                SyncProtocol.truncateStatus("Cannot clear local data: ${e.message ?: e.javaClass.simpleName}")
            }
            runIfActive {
                txtResult.text = message
                setNetworkButtonsEnabled(true)
                refreshStatus()
                loadActivityForSelectedDay()
            }
        }
    }

    private fun resetAllStateConfirmed() {
        if (isSettingsLocked()) {
            txtResult.text = SETTINGS_LOCKED_MESSAGE
            return
        }
        setNetworkButtonsEnabled(false)
        txtResult.text = "Resetting all state..."
        val appContext = applicationContext
        mutationExecutor.execute {
            val message = try {
                SyncScheduler.cancel(appContext)
                val activeAlias = config.activeKeyAlias
                val db = (appContext as PhoneMonApp).database
                db.clearAllTelemetry(reseal = false)
                val keyStore = DeviceKeyStore()
                for (alias in setOf(activeAlias, AppConfig.DEFAULT_KEY_ALIAS, DeviceKeyStore.DB_INTEGRITY_KEY_ALIAS)) {
                    try {
                        keyStore.deleteKey(alias)
                    } catch (_: Exception) {
                        // Continue clearing remaining state when an alias does not exist in Keystore.
                    }
                }
                certStore.clearClientCertificate()
                certStore.clearCustomCa()
                config.resetAllState()
                "PhoneMon reset all local data, certificates, pairing keys, and settings."
            } catch (e: Exception) {
                SyncProtocol.truncateStatus("Cannot reset state: ${e.message ?: e.javaClass.simpleName}")
            }
            runIfActive {
                unlockedUntilElapsedMs = 0L
                editIngestUrl.setText(config.ingestBaseUrl)
                editDeviceId.setText(config.deviceId)
                editDeviceLabel.setText(config.deviceLabel)
                editReportInterval.setText(config.reportIntervalMinutes.toString())
                editP12Password.setText("")
                editPairingToken.setText("")
                checkWifiOnly.isChecked = config.wifiOnly
                txtResult.text = message
                setNetworkButtonsEnabled(true)
                applyLockUiState()
                refreshStatus()
                loadActivityForSelectedDay()
            }
        }
    }

    private fun persistFormSettings(): Boolean {
        val urlValidation = ConfigValidator.validateIngestBaseUrl(editIngestUrl.text.toString())
        if (urlValidation is ConfigValidator.ValidationResult.Invalid) {
            txtResult.text = urlValidation.reason
            return false
        }
        val deviceIdValidation = ConfigValidator.validateDeviceId(editDeviceId.text.toString())
        if (deviceIdValidation is ConfigValidator.ValidationResult.Invalid) {
            txtResult.text = deviceIdValidation.reason
            return false
        }
        val intervalValidation = ConfigValidator.validateReportIntervalMinutes(editReportInterval.text.toString())
        if (intervalValidation is ConfigValidator.ValidationResult.Invalid) {
            txtResult.text = intervalValidation.reason
            return false
        }

        val normalizedUrl = (urlValidation as ConfigValidator.ValidationResult.Valid).normalized
        val normalizedDeviceId = (deviceIdValidation as ConfigValidator.ValidationResult.Valid).normalized
        val normalizedInterval = (intervalValidation as ConfigValidator.ValidationResult.Valid).normalized.toInt()

        try {
            config.saveServerSettings(
                ingestBaseUrl = normalizedUrl,
                deviceId = normalizedDeviceId,
                deviceLabel = editDeviceLabel.text.toString(),
                reportIntervalMinutes = normalizedInterval,
                wifiOnly = checkWifiOnly.isChecked
            )
        } catch (e: IOException) {
            txtResult.text = SyncProtocol.truncateStatus(
                "Cannot save settings: ${e.message ?: e.javaClass.simpleName}"
            )
            return false
        }
        editIngestUrl.setText(normalizedUrl)
        editDeviceId.setText(normalizedDeviceId)
        editReportInterval.setText(normalizedInterval.toString())
        return true
    }

    private fun startPairing(token: String) {
        if (!persistFormSettings()) {
            return
        }
        setNetworkButtonsEnabled(false)
        txtResult.text = "Generating hardware key and pairing..."
        mutationExecutor.execute {
            val res = SyncRunner.pairDevice(applicationContext, token)
            runIfActive {
                if (res.success) {
                    editPairingToken.setText("")
                    unlockedUntilElapsedMs = 0L
                }
                txtResult.text = res.message
                setNetworkButtonsEnabled(true)
                applyLockUiState()
                refreshStatus()
            }
        }
    }

    private fun checkForAppUpdate() {
        setNetworkButtonsEnabled(false)
        txtUpdateStatus.text = "Checking server for updates..."
        val appContext = applicationContext
        ioExecutor.execute {
            val result = AppUpdater.checkForUpdate(appContext)
            val verifiedCachedApk = if (result is AppUpdater.CheckResult.UpdateAvailable) {
                val cached = AppUpdater.getDownloadedApk(appContext)
                if (cached != null && AppUpdater.verifyFileSha256(cached, result.metadata.sha256)) {
                    cached
                } else {
                    null
                }
            } else {
                null
            }
            runIfActive {
                when (result) {
                    is AppUpdater.CheckResult.UpdateAvailable -> {
                        availableUpdate = result.metadata
                        downloadedApkFile = verifiedCachedApk
                        val alreadyCached = verifiedCachedApk != null
                        val sizeText = AppUpdater.formatSize(result.metadata.sizeBytes)
                        txtUpdateStatus.text = "Update available: ${result.metadata.version} ($sizeText)."
                        btnDownloadInstallUpdate.text = if (alreadyCached) {
                            "Install Downloaded Update"
                        } else {
                            "Download and Install Update"
                        }
                        btnDownloadInstallUpdate.visibility = View.VISIBLE
                    }
                    is AppUpdater.CheckResult.UpToDate -> {
                        availableUpdate = null
                        downloadedApkFile = null
                        txtUpdateStatus.text = "PhoneMon is up to date (${result.currentVersion})."
                        btnDownloadInstallUpdate.visibility = View.GONE
                    }
                    is AppUpdater.CheckResult.Unavailable -> {
                        availableUpdate = null
                        downloadedApkFile = null
                        txtUpdateStatus.text = result.message
                        btnDownloadInstallUpdate.visibility = View.GONE
                    }
                    is AppUpdater.CheckResult.Error -> {
                        txtUpdateStatus.text = result.message
                    }
                }
                setNetworkButtonsEnabled(true)
            }
        }
    }

    private fun downloadAndInstallAppUpdate() {
        val meta = availableUpdate
        if (meta == null) {
            txtUpdateStatus.text = "Check for an update before downloading."
            return
        }
        val existing = downloadedApkFile
        setNetworkButtonsEnabled(false)
        txtUpdateStatus.text = if (existing != null) {
            "Verifying ${meta.version}..."
        } else {
            "Downloading ${meta.version} (${AppUpdater.formatSize(meta.sizeBytes)})..."
        }
        val appContext = applicationContext
        mutationExecutor.execute {
            if (existing != null && AppUpdater.verifyFileSha256(existing, meta.sha256)) {
                runIfActive {
                    setNetworkButtonsEnabled(true)
                    txtUpdateStatus.text = "Verified ${meta.version}. Starting local installer..."
                    launchApkInstaller(existing)
                }
                return@execute
            }
            if (existing != null) {
                runIfActive {
                    txtUpdateStatus.text = "Downloading ${meta.version} (${AppUpdater.formatSize(meta.sizeBytes)})..."
                }
            }
            val res = AppUpdater.downloadUpdate(appContext, meta)
            runIfActive {
                setNetworkButtonsEnabled(true)
                when (res) {
                    is AppUpdater.DownloadResult.Success -> {
                        downloadedApkFile = res.apkFile
                        btnDownloadInstallUpdate.text = "Install Downloaded Update"
                        txtUpdateStatus.text = "Verified ${res.metadata.version}. Starting local installer..."
                        launchApkInstaller(res.apkFile)
                    }
                    is AppUpdater.DownloadResult.Error -> {
                        txtUpdateStatus.text = res.message
                    }
                }
            }
        }
    }

    private fun launchApkInstaller(apkFile: File) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O && !packageManager.canRequestPackageInstalls()) {
            txtUpdateStatus.text =
                "Allow unknown apps for PhoneMon in Android Settings or Family Link. Then tap Install Downloaded Update."
            openSettings(
                Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:$packageName")),
                "Allow unknown apps for PhoneMon in Android Settings. Then tap Install Downloaded Update."
            )
            return
        }
        val appContext = applicationContext
        mutationExecutor.execute {
            val result = ApkSessionInstaller.startInstall(appContext, apkFile)
            runIfActive {
                when (result) {
                    is ApkSessionInstaller.StartResult.SessionCommitted -> {
                        txtUpdateStatus.text = "Started Android package installer session."
                    }
                    is ApkSessionInstaller.StartResult.LegacyFallbackStarted -> {
                        txtUpdateStatus.text = "Opened local package installer."
                    }
                    is ApkSessionInstaller.StartResult.Failed -> {
                        txtUpdateStatus.text = result.message
                    }
                }
            }
        }
    }

    private fun openSettings(intent: Intent, unavailableMessage: String) {
        try {
            startActivity(intent)
        } catch (_: ActivityNotFoundException) {
            // OEM builds can omit optional Settings intents. Show guidance instead of crashing.
            txtResult.text = unavailableMessage
        }
    }

    private fun setNetworkButtonsEnabled(enabled: Boolean) {
        networkBusy = !enabled
        applyLockUiState()
    }

    private fun runIfActive(action: () -> Unit) {
        runOnUiThread {
            if (!isFinishing && !isDestroyed) {
                action()
            }
        }
    }

    private fun stylePermissionButton(button: MaterialButton, label: String, granted: Boolean) {
        if (granted) {
            button.text = "Granted: $label"
            button.backgroundTintList = ColorStateList.valueOf(Color.parseColor("#14532D"))
            button.setTextColor(Color.parseColor("#DCFCE7"))
            button.strokeColor = ColorStateList.valueOf(Color.parseColor("#22C55E"))
        } else {
            button.text = "Grant $label (Required)"
            button.backgroundTintList = ColorStateList.valueOf(Color.TRANSPARENT)
            button.setTextColor(Color.parseColor("#F8FAFC"))
            button.strokeColor = ColorStateList.valueOf(Color.parseColor("#475569"))
        }
    }

    private fun readBoundedUriBytes(uri: Uri): ByteArray {
        val input = contentResolver.openInputStream(uri)
            ?: throw IOException("Cannot read selected file.")
        input.use { stream ->
            val out = ByteArrayOutputStream()
            val buf = ByteArray(8192)
            var total = 0
            while (true) {
                val read = stream.read(buf)
                if (read == -1) break
                total += read
                if (total > MAX_IMPORT_BYTES) {
                    throw IOException("Selected file exceeds the 256 KiB size limit.")
                }
                out.write(buf, 0, read)
            }
            return out.toByteArray()
        }
    }

    private fun importP12(uri: Uri) {
        if (isSettingsLocked()) {
            txtResult.text = SETTINGS_LOCKED_MESSAGE
            return
        }
        val passChars = editP12Password.text.toString().toCharArray()
        txtResult.text = "Importing client certificate..."
        mutationExecutor.execute {
            val resultMessage = try {
                val bytes = readBoundedUriBytes(uri)
                certStore.saveClientCertificate(bytes, passChars)
                null
            } catch (e: Exception) {
                SyncProtocol.truncateStatus(
                    "Cannot import client certificate: ${e.message ?: e.javaClass.simpleName}"
                )
            } finally {
                passChars.fill('\u0000')
            }
            runIfActive {
                if (resultMessage == null) {
                    editP12Password.setText("")
                    txtResult.text = "PhoneMon imported the client certificate."
                } else {
                    txtResult.text = resultMessage
                }
                refreshStatus()
            }
        }
    }

    private fun importCa(uri: Uri) {
        if (isSettingsLocked()) {
            txtResult.text = SETTINGS_LOCKED_MESSAGE
            return
        }
        txtResult.text = "Importing custom CA..."
        mutationExecutor.execute {
            val resultMessage = try {
                val bytes = readBoundedUriBytes(uri)
                certStore.saveCustomCa(bytes)
                "PhoneMon imported the custom CA certificate."
            } catch (e: Exception) {
                SyncProtocol.truncateStatus(
                    "Cannot import custom CA: ${e.message ?: e.javaClass.simpleName}"
                )
            }
            runIfActive {
                txtResult.text = resultMessage
                refreshStatus()
            }
        }
    }

    private fun refreshStatus() {
        val appContext = applicationContext
        ioExecutor.execute {
            val usage = PermissionHelper.isUsageAccessGranted(appContext)
            val notif = PermissionHelper.isNotificationAccessGranted(appContext)
            val accessStatus = PermissionHelper.getAccessibilityServiceStatus(appContext)
            val access = accessStatus == PermissionHelper.AccessibilityStatus.CONNECTED
            val batt = PermissionHelper.isBatteryOptimizationIgnored(appContext)
            val pending = (appContext as PhoneMonApp).database.pendingCount()
            val lastStatus = config.lastSyncStatus
            val hasClientCert = certStore.hasClientCertificate()
            val hasCustomCa = certStore.hasCustomCa()

            val grantedCount = listOf(usage, notif, access, batt).count { it }
            val integrityStatus = config.lastIntegrityStatus
            val unlockedSummaryText =
                "Permissions: $grantedCount / 4 granted  •  Pending queue: $pending\n" +
                "Last sync: $lastStatus\n" +
                "DB integrity: $integrityStatus"
            val lockedSummaryText =
                "Permissions: $grantedCount / 4 granted\nMonitoring: Active"
            val certText =
                "Client certificate (.p12): ${if (hasClientCert) "Loaded" else "None"}\n" +
                "Custom CA (.pem): ${if (hasCustomCa) "Loaded" else "System CAs only"}"
            val pairText = if (config.isPaired) {
                val hw = if (config.pairedHardwareBacked) "Hardware Key" else "Software Key"
                "Hardware pairing: Paired ($hw, fp=${config.pairedKeyFingerprint})"
            } else {
                "Hardware pairing: Unpaired"
            }

            runIfActive {
                val locked = isSettingsLocked()
                stylePermissionButton(btnUsageAccess, "Usage Access", usage)
                stylePermissionButton(btnNotificationAccess, "Notification Access", notif)
                stylePermissionButton(btnAccessibility, "Accessibility (PiP)", access)
                if (accessStatus == PermissionHelper.AccessibilityStatus.UNBOUND) {
                    btnAccessibility.text = "Re-enable Accessibility (PiP)"
                }
                stylePermissionButton(btnBatteryOpt, "Ignore Battery Opt", batt)
                txtStatusSummary.text = if (locked) lockedSummaryText else unlockedSummaryText
                txtCertStatus.text = certText
                txtPairingStatus.text = pairText
                if (locked) {
                    val configuredInterval = config.reportIntervalMinutes.toString()
                    if (editReportInterval.text.toString() != configuredInterval) {
                        editReportInterval.setText(configuredInterval)
                    }
                }
                applyLockUiState()
            }
        }
    }

    companion object {
        private const val SETTINGS_LOCKED_MESSAGE = "PhoneMon locked settings. Scan an unlock QR code first."
        private const val MAX_IMPORT_BYTES = 256 * 1024
        private const val UNLOCK_SESSION_MS = 10L * 60L * 1000L
        private const val MAX_HISTORY_DAYS = 7
    }
}
