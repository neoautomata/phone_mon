package com.phonemon.app.service

import android.accessibilityservice.AccessibilityService
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.graphics.Rect
import android.os.Build
import android.util.Log
import android.view.accessibility.AccessibilityEvent
import androidx.core.content.ContextCompat
import com.phonemon.app.PhoneMonApp
import com.phonemon.app.core.PipSessionRecord
import com.phonemon.app.core.PipSessionTracker
import com.phonemon.app.core.PipWindowAnalyzer
import com.phonemon.app.sync.SyncScheduler
import java.util.concurrent.ExecutionException
import java.util.concurrent.Executors
import java.util.concurrent.RejectedExecutionException

/**
 * Inspects visible application window bounds and PiP flags to record picture-in-picture sessions.
 * Reads only root package names and window bounds. Does not read screen text.
 */
class PipAccessibilityService : AccessibilityService() {
    private val trackerLock = Any()
    private lateinit var tracker: PipSessionTracker
    private val dbExecutor = Executors.newSingleThreadExecutor()
    @Volatile
    private var wasConnected = false

    private val screenOffReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context?, intent: Intent?) {
            if (intent?.action == Intent.ACTION_SCREEN_OFF) {
                flushActive()
            }
        }
    }

    override fun onServiceConnected() {
        super.onServiceConnected()
        unregisterScreenReceiver()
        synchronized(trackerLock) {
            tracker = PipSessionTracker { pkg -> PermissionHelper.resolveAppLabel(this, pkg) }
        }
        val filter = IntentFilter(Intent.ACTION_SCREEN_OFF)
        ContextCompat.registerReceiver(this, screenOffReceiver, filter, ContextCompat.RECEIVER_NOT_EXPORTED)
        wasConnected = true
        activeInstance = this
    }

    override fun onAccessibilityEvent(event: AccessibilityEvent?) {
        if (event == null) return
        if (event.eventType != AccessibilityEvent.TYPE_WINDOWS_CHANGED &&
            event.eventType != AccessibilityEvent.TYPE_WINDOW_STATE_CHANGED
        ) {
            return
        }
        evaluateWindows()
    }

    override fun onInterrupt() {
        flushActive()
    }

    override fun onUnbind(intent: Intent?): Boolean {
        if (activeInstance === this) {
            activeInstance = null
        }
        return super.onUnbind(intent)
    }

    override fun onDestroy() {
        if (activeInstance === this) {
            activeInstance = null
        }
        val shouldReportDisconnect = wasConnected
        wasConnected = false
        unregisterScreenReceiver()
        flushActive()
        if (shouldReportDisconnect) {
            SyncScheduler.triggerImmediateSync(applicationContext, recordHeartbeat = true, source = "sync")
        }
        dbExecutor.shutdown()
        super.onDestroy()
    }

    private fun evaluateWindows() {
        if (!::tracker.isInitialized) return
        val metrics = resources.displayMetrics
        val currentWindows = windows ?: return
        val snapshots = currentWindows.mapNotNull { w ->
            val rect = Rect()
            w.getBoundsInScreen(rect)
            val root = w.root
            val pkg = try {
                root?.packageName?.toString()
            } finally {
                if (root != null && Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) {
                    @Suppress("DEPRECATION")
                    root.recycle()
                }
            } ?: return@mapNotNull null
            if (!PipWindowAnalyzer.isValidPackageName(pkg)) return@mapNotNull null

            val inPip = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                w.isInPictureInPictureMode
            } else {
                false
            }
            PipWindowAnalyzer.WindowSnapshot(
                packageName = pkg,
                windowType = w.type,
                left = rect.left,
                top = rect.top,
                right = rect.right,
                bottom = rect.bottom,
                isInPictureInPictureMode = inPip
            )
        }

        val state = PipWindowAnalyzer.detect(
            screenWidthPx = metrics.widthPixels,
            screenHeightPx = metrics.heightPixels,
            windows = snapshots
        )
        val completed = synchronized(trackerLock) {
            if (!::tracker.isInitialized) return
            tracker.onSnapshot(state, System.currentTimeMillis())
        }
        persistAsync(completed)
    }

    private fun flushActive() {
        val completed = synchronized(trackerLock) {
            if (!::tracker.isInitialized) return
            tracker.flush(System.currentTimeMillis())
        }
        persistAsync(completed)
    }

    private fun checkpointNow() {
        val completed = synchronized(trackerLock) {
            if (!::tracker.isInitialized) return
            tracker.checkpoint(System.currentTimeMillis())
        }
        if (completed.isEmpty()) return
        val app = application as PhoneMonApp
        try {
            dbExecutor.submit {
                for (record in completed) {
                    app.database.insertPipSession(record)
                }
            }.get()
        } catch (_: RejectedExecutionException) {
            // Write directly because the tracker already advanced its start timestamp before shutdown.
            try {
                for (record in completed) {
                    app.database.insertPipSession(record)
                }
            } catch (e: Exception) {
                Log.e(TAG, "Cannot write checkpointed PiP sessions during shutdown.", e)
            }
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
        } catch (e: ExecutionException) {
            // Log database write failures because the tracker already advanced its state.
            Log.e(TAG, "Cannot write checkpointed PiP sessions.", e)
        }
    }

    private fun persistAsync(records: List<PipSessionRecord>) {
        if (records.isEmpty()) return
        val app = application as PhoneMonApp
        try {
            dbExecutor.execute {
                try {
                    for (record in records) {
                        app.database.insertPipSession(record)
                    }
                } catch (e: Exception) {
                    // Log database write failures so background errors remain visible.
                    Log.e(TAG, "Cannot write PiP sessions.", e)
                }
            }
        } catch (_: RejectedExecutionException) {
            // The executor already stopped during service shutdown.
        }
    }

    private fun unregisterScreenReceiver() {
        try {
            unregisterReceiver(screenOffReceiver)
        } catch (_: IllegalArgumentException) {
            // Android throws IllegalArgumentException when the receiver is not registered.
        }
    }

    companion object {
        private const val TAG = "PipAccessibilityService"

        @Volatile
        private var activeInstance: PipAccessibilityService? = null

        @JvmStatic
        fun isConnected(): Boolean = activeInstance != null

        @JvmStatic
        fun checkpointActive() {
            activeInstance?.checkpointNow()
        }
    }
}
