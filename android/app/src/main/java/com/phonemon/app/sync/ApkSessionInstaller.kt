package com.phonemon.app.sync

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInstaller
import android.content.pm.PackageManager
import android.os.Build
import android.util.Log
import androidx.core.content.FileProvider
import androidx.core.content.IntentCompat
import java.io.File
import java.io.IOException

/**
 * Installs verified PhoneMon APK updates through the session-based PackageInstaller API.
 * Falls back to the legacy ACTION_VIEW installer if the session API fails on an OEM ROM.
 */
object ApkSessionInstaller {
    private const val TAG = "ApkSessionInstaller"
    private const val SESSION_ENTRY_NAME = "phonemon-update.apk"

    sealed class StartResult {
        data object SessionCommitted : StartResult()
        data class LegacyFallbackStarted(val reason: String) : StartResult()
        data class Failed(val message: String) : StartResult()
    }

    sealed class InstallResultAction {
        data object LaunchConfirmation : InstallResultAction()
        data object Succeeded : InstallResultAction()
        data object Cancelled : InstallResultAction()
        data class FallbackToLegacyInstaller(val reason: String) : InstallResultAction()
    }

    fun classifyInstallResult(status: Int, statusMessage: String?): InstallResultAction {
        val detail = statusMessage?.trim().orEmpty()
        return when (status) {
            PackageInstaller.STATUS_PENDING_USER_ACTION -> InstallResultAction.LaunchConfirmation
            PackageInstaller.STATUS_SUCCESS -> InstallResultAction.Succeeded
            PackageInstaller.STATUS_FAILURE_ABORTED -> InstallResultAction.Cancelled
            else -> {
                val reason = if (detail.isNotEmpty()) {
                    "PackageInstaller status $status: $detail"
                } else {
                    "PackageInstaller status $status"
                }
                InstallResultAction.FallbackToLegacyInstaller(reason)
            }
        }
    }

    fun startInstall(context: Context, apkFile: File): StartResult {
        if (!apkFile.isFile || apkFile.length() < 4L) {
            return StartResult.Failed("Downloaded APK file is missing or empty.")
        }
        val sessionError = try {
            commitSession(context, apkFile)
            return StartResult.SessionCommitted
        } catch (e: Exception) {
            Log.w(TAG, "PackageInstaller session failed; falling back to ACTION_VIEW.", e)
            e.message ?: e.javaClass.simpleName
        }

        return try {
            launchLegacyInstaller(context, apkFile)
            StartResult.LegacyFallbackStarted(sessionError)
        } catch (e: Exception) {
            StartResult.Failed(
                SyncProtocol.truncateStatus(
                    "Cannot open local installer: ${e.message ?: e.javaClass.simpleName}"
                )
            )
        }
    }

    private fun commitSession(context: Context, apkFile: File) {
        val appContext = context.applicationContext
        val installer = appContext.packageManager.packageInstaller
        val params = PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL).apply {
            setAppPackageName(appContext.packageName)
            setSize(apkFile.length())
            setInstallReason(PackageManager.INSTALL_REASON_USER)
        }

        val sessionId = installer.createSession(params)
        try {
            installer.openSession(sessionId).use { session ->
                session.openWrite(SESSION_ENTRY_NAME, 0L, apkFile.length()).use { out ->
                    apkFile.inputStream().use { input ->
                        val buf = ByteArray(16 * 1024)
                        while (true) {
                            val read = input.read(buf)
                            if (read <= 0) break
                            out.write(buf, 0, read)
                        }
                    }
                    session.fsync(out)
                }

                // Use an explicit component so PendingIntent.FLAG_MUTABLE complies with Android 14+ rules.
                val callbackIntent = Intent(appContext, ApkInstallReceiver::class.java).apply {
                    action = ApkInstallReceiver.ACTION_INSTALL_RESULT
                    putExtra(ApkInstallReceiver.EXTRA_APK_PATH, apkFile.absolutePath)
                }
                val flags = PendingIntent.FLAG_UPDATE_CURRENT or
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) PendingIntent.FLAG_MUTABLE else 0
                val pendingIntent = PendingIntent.getBroadcast(appContext, sessionId, callbackIntent, flags)
                session.commit(pendingIntent.intentSender)
            }
        } catch (e: Exception) {
            try {
                installer.abandonSession(sessionId)
            } catch (_: Exception) {
                // Ignore cleanup errors for a session that Android already closed.
            }
            throw e
        }
    }

    fun launchLegacyInstaller(context: Context, apkFile: File) {
        val apkUri = FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", apkFile)
        val installIntent = Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(apkUri, "application/vnd.android.package-archive")
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        context.startActivity(installIntent)
    }

    internal fun resolveVerifiedCachedApk(context: Context, reportedPath: String?): File? {
        val cached = AppUpdater.getDownloadedApk(context) ?: return null
        if (reportedPath.isNullOrBlank()) return cached
        return try {
            if (File(reportedPath).canonicalPath == cached.canonicalPath) cached else null
        } catch (_: IOException) {
            null
        }
    }
}

class ApkInstallReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != ACTION_INSTALL_RESULT) return
        val status = intent.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE)
        val statusMessage = intent.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE)
        val reportedPath = intent.getStringExtra(EXTRA_APK_PATH)

        when (val action = ApkSessionInstaller.classifyInstallResult(status, statusMessage)) {
            is ApkSessionInstaller.InstallResultAction.LaunchConfirmation -> {
                val confirmIntent = IntentCompat.getParcelableExtra(intent, Intent.EXTRA_INTENT, Intent::class.java)
                if (confirmIntent != null) {
                    confirmIntent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                    try {
                        context.startActivity(confirmIntent)
                        return
                    } catch (e: Exception) {
                        Log.w(TAG, "Cannot launch PackageInstaller confirmation; falling back to ACTION_VIEW.", e)
                    }
                }
                fallbackToLegacy(context, reportedPath)
            }
            is ApkSessionInstaller.InstallResultAction.Succeeded -> {
                Log.i(TAG, "PackageInstaller session completed.")
            }
            is ApkSessionInstaller.InstallResultAction.Cancelled -> {
                Log.i(TAG, "User cancelled PackageInstaller update.")
            }
            is ApkSessionInstaller.InstallResultAction.FallbackToLegacyInstaller -> {
                Log.w(TAG, "PackageInstaller failed (${action.reason}); falling back to ACTION_VIEW.")
                fallbackToLegacy(context, reportedPath)
            }
        }
    }

    private fun fallbackToLegacy(context: Context, reportedPath: String?) {
        val apkFile = ApkSessionInstaller.resolveVerifiedCachedApk(context, reportedPath) ?: return
        try {
            ApkSessionInstaller.launchLegacyInstaller(context, apkFile)
        } catch (e: Exception) {
            Log.e(TAG, "Cannot launch legacy APK installer fallback.", e)
        }
    }

    companion object {
        private const val TAG = "ApkInstallReceiver"
        const val ACTION_INSTALL_RESULT = "com.phonemon.app.action.APK_INSTALL_RESULT"
        const val EXTRA_APK_PATH = "com.phonemon.app.extra.APK_PATH"
    }
}
