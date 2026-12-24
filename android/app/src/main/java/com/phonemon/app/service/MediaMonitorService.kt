package com.phonemon.app.service

import android.app.KeyguardManager
import android.content.BroadcastReceiver
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.media.AudioDeviceCallback
import android.media.AudioDeviceInfo
import android.media.AudioManager
import android.media.MediaMetadata
import android.media.session.MediaController
import android.media.session.MediaSessionManager
import android.media.session.PlaybackState
import android.os.Handler
import android.os.Looper
import android.os.PowerManager
import android.service.notification.NotificationListenerService
import android.service.notification.StatusBarNotification
import android.util.Log
import androidx.core.content.ContextCompat
import com.phonemon.app.PhoneMonApp
import com.phonemon.app.core.HotspotSessionRecord
import com.phonemon.app.core.HotspotTracker
import com.phonemon.app.core.MediaSessionRecord
import com.phonemon.app.core.MediaSessionTracker
import com.phonemon.app.sync.SyncRunner
import com.phonemon.app.sync.SyncScheduler
import java.util.concurrent.ExecutionException
import java.util.concurrent.Executors
import java.util.concurrent.RejectedExecutionException

/**
 * Observes active media playback, screen lock state, and audio output routing.
 * Records locked and unlocked media listening sessions.
 */
class MediaMonitorService : NotificationListenerService() {
    private val trackerLock = Any()
    private lateinit var tracker: MediaSessionTracker
    private val hotspotTracker = HotspotTracker()
    private val dbExecutor = Executors.newSingleThreadExecutor()
    private var mediaSessionManager: MediaSessionManager? = null
    private var audioManager: AudioManager? = null
    private val mainHandler = Handler(Looper.getMainLooper())
    private val controllers = mutableMapOf<MediaController, MediaController.Callback>()
    private val bufferingExpiryRunnable = Runnable {
        val expired = synchronized(trackerLock) {
            if (!::tracker.isInitialized) emptyList() else tracker.expireStalledBuffering(System.currentTimeMillis())
        }
        persistAsync(expired)
    }

    private val sessionsListener = MediaSessionManager.OnActiveSessionsChangedListener { activeList ->
        rebindControllers(activeList ?: emptyList())
    }

    private val screenReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context?, intent: Intent?) {
            val action = intent?.action ?: return
            if (action == Intent.ACTION_TIME_CHANGED) {
                val appCtx = applicationContext
                try {
                    dbExecutor.execute {
                        try {
                            if (SyncRunner.checkWallClockJump(appCtx)) {
                                SyncScheduler.triggerImmediateSync(appCtx, recordHeartbeat = true, source = "sync")
                            }
                        } catch (e: Exception) {
                            Log.e(TAG, "Cannot check wall-clock jump.", e)
                        }
                    }
                } catch (_: RejectedExecutionException) {
                    // The executor already stopped during service shutdown.
                }
                return
            }
            if (action == HotspotDetector.ACTION_WIFI_AP_STATE_CHANGED) {
                val state = intent.getIntExtra(HotspotDetector.EXTRA_WIFI_AP_STATE, -1)
                val enabled = state == HotspotDetector.WIFI_AP_STATE_ENABLED
                val completedHotspot = synchronized(trackerLock) {
                    hotspotTracker.onStateChanged(enabled, "broadcast", System.currentTimeMillis())
                }
                persistHotspotAsync(completedHotspot)
                return
            }
            val completed = synchronized(trackerLock) {
                if (!::tracker.isInitialized) return
                tracker.onScreenStateChanged(isDeviceLocked(), System.currentTimeMillis())
            }
            persistAsync(completed)
        }
    }

    private val audioCallback = object : AudioDeviceCallback() {
        override fun onAudioDevicesAdded(addedDevices: Array<out AudioDeviceInfo>?) {
            updateAudioOutput()
        }

        override fun onAudioDevicesRemoved(removedDevices: Array<out AudioDeviceInfo>?) {
            updateAudioOutput()
        }
    }

    override fun onListenerConnected() {
        super.onListenerConnected()
        cleanup()

        synchronized(trackerLock) {
            tracker = MediaSessionTracker { pkg -> PermissionHelper.resolveAppLabel(this, pkg) }
            tracker.onScreenStateChanged(isDeviceLocked(), System.currentTimeMillis())
        }

        audioManager = getSystemService(Context.AUDIO_SERVICE) as AudioManager
        audioManager?.registerAudioDeviceCallback(audioCallback, mainHandler)
        updateAudioOutput()

        val filter = IntentFilter().apply {
            addAction(Intent.ACTION_SCREEN_OFF)
            addAction(Intent.ACTION_SCREEN_ON)
            addAction(Intent.ACTION_USER_PRESENT)
            addAction(Intent.ACTION_TIME_CHANGED)
            addAction(HotspotDetector.ACTION_WIFI_AP_STATE_CHANGED)
        }
        ContextCompat.registerReceiver(this, screenReceiver, filter, ContextCompat.RECEIVER_NOT_EXPORTED)

        val initialHotspot = HotspotDetector.probe(this)
        if (initialHotspot.enabled) {
            synchronized(trackerLock) {
                hotspotTracker.onStateChanged(
                    enabled = true,
                    source = initialHotspot.source,
                    nowMs = System.currentTimeMillis()
                )
            }
        }

        mediaSessionManager = getSystemService(Context.MEDIA_SESSION_SERVICE) as MediaSessionManager
        val component = ComponentName(this, MediaMonitorService::class.java)
        try {
            mediaSessionManager?.addOnActiveSessionsChangedListener(sessionsListener, component, mainHandler)
            rebindControllers(mediaSessionManager?.getActiveSessions(component) ?: emptyList())
        } catch (_: SecurityException) {
            // The user revoked notification access. The heartbeat reports this permission as disabled.
        }
        activeInstance = this
    }

    override fun onNotificationPosted(sbn: StatusBarNotification?) {
        if (sbn == null || !isSystemHotspotNotification(sbn)) return
        val completed = synchronized(trackerLock) {
            hotspotTracker.onStateChanged(true, "notification", System.currentTimeMillis())
        }
        persistHotspotAsync(completed)
    }

    override fun onNotificationRemoved(sbn: StatusBarNotification?) {
        if (sbn == null || !isSystemHotspotNotification(sbn)) return
        val snap = HotspotDetector.probe(this)
        if (!snap.enabled) {
            val completed = synchronized(trackerLock) {
                hotspotTracker.onStateChanged(false, "notification", System.currentTimeMillis())
            }
            persistHotspotAsync(completed)
        }
    }

    private fun isSystemHotspotNotification(sbn: StatusBarNotification): Boolean {
        val pkg = sbn.packageName ?: return false
        if (pkg != "android" && pkg != "com.android.systemui" && pkg != "com.android.settings") {
            return false
        }
        val extras = sbn.notification?.extras ?: return false
        val title = extras.getCharSequence(android.app.Notification.EXTRA_TITLE)?.toString().orEmpty().lowercase()
        val text = extras.getCharSequence(android.app.Notification.EXTRA_TEXT)?.toString().orEmpty().lowercase()
        return title.contains("hotspot") || title.contains("tethering") ||
            text.contains("hotspot") || text.contains("tethering")
    }

    override fun onListenerDisconnected() {
        cleanup()
        SyncScheduler.triggerImmediateSync(applicationContext, recordHeartbeat = true, source = "sync")
        super.onListenerDisconnected()
    }

    override fun onDestroy() {
        cleanup()
        dbExecutor.shutdown()
        super.onDestroy()
    }

    private fun rebindControllers(list: List<MediaController>) {
        for ((ctrl, cb) in controllers) {
            ctrl.unregisterCallback(cb)
        }
        controllers.clear()

        for (ctrl in list) {
            val cb = object : MediaController.Callback() {
                override fun onPlaybackStateChanged(state: PlaybackState?) {
                    evaluatePlayingPackages()
                }

                override fun onMetadataChanged(metadata: MediaMetadata?) {
                    evaluatePlayingPackages()
                }

                override fun onSessionDestroyed() {
                    controllers.remove(ctrl)?.let { removedCb ->
                        ctrl.unregisterCallback(removedCb)
                    }
                    evaluatePlayingPackages()
                }
            }
            ctrl.registerCallback(cb, mainHandler)
            controllers[ctrl] = cb
        }
        evaluatePlayingPackages()
    }

    private fun evaluatePlayingPackages() {
        val playing = mutableMapOf<String, MediaSessionTracker.TrackInfo>()
        val buffering = mutableSetOf<String>()
        for (ctrl in controllers.keys) {
            val state = ctrl.playbackState?.state ?: continue
            val pkg = ctrl.packageName ?: continue
            if (state == PlaybackState.STATE_BUFFERING ||
                state == PlaybackState.STATE_FAST_FORWARDING ||
                state == PlaybackState.STATE_REWINDING
            ) {
                // Track transient buffering/seeking states so MediaSessionTracker keeps an active session open
                // across brief seeks or bitrate switches instead of splitting one video into short fragments.
                buffering.add(pkg)
                continue
            }
            if (state != PlaybackState.STATE_PLAYING) continue
            val meta = ctrl.metadata
            val title = meta?.getString(MediaMetadata.METADATA_KEY_TITLE)
                ?: meta?.getString(MediaMetadata.METADATA_KEY_DISPLAY_TITLE)
                ?: ""
            val artist = meta?.getString(MediaMetadata.METADATA_KEY_ARTIST)
                ?: meta?.getString(MediaMetadata.METADATA_KEY_ALBUM_ARTIST)
                ?: meta?.getString(MediaMetadata.METADATA_KEY_AUTHOR)
                ?: meta?.getString(MediaMetadata.METADATA_KEY_DISPLAY_SUBTITLE)
                ?: ""
            val candidate = MediaSessionTracker.TrackInfo(title = title, artist = artist)
            val prev = playing[pkg]
            // When one package exposes multiple MediaControllers (e.g., browser tabs or a stale + live session),
            // prefer non-empty metadata so an empty secondary controller does not overwrite the active track.
            if (prev == null ||
                candidate.title.isNotBlank() ||
                candidate.artist.isNotBlank() ||
                (prev.title.isBlank() && prev.artist.isBlank())
            ) {
                playing[pkg] = candidate
            }
        }
        mainHandler.removeCallbacks(bufferingExpiryRunnable)
        val completed = synchronized(trackerLock) {
            if (!::tracker.isInitialized) return
            tracker.onActiveMediaChanged(playing, System.currentTimeMillis(), buffering)
        }
        if (buffering.isNotEmpty()) {
            // Close stalled buffers after BUFFERING_GRACE_MS even if the player emits no further callbacks.
            mainHandler.postDelayed(bufferingExpiryRunnable, MediaSessionTracker.BUFFERING_GRACE_MS)
        }
        persistAsync(completed)
    }

    private fun updateAudioOutput() {
        val out = detectAudioOutput(audioManager)
        val completed = synchronized(trackerLock) {
            if (!::tracker.isInitialized) return
            tracker.onAudioOutputChanged(out, System.currentTimeMillis())
        }
        persistAsync(completed)
    }

    private fun isDeviceLocked(): Boolean {
        val pm = getSystemService(Context.POWER_SERVICE) as PowerManager
        val km = getSystemService(Context.KEYGUARD_SERVICE) as KeyguardManager
        return !pm.isInteractive || km.isKeyguardLocked
    }

    private fun hasActiveHotspotNotification(): Boolean {
        return try {
            activeNotifications?.any { sbn -> sbn != null && isSystemHotspotNotification(sbn) } == true
        } catch (_: SecurityException) {
            // The user revoked notification access. Skip active notification checks.
            false
        } catch (_: RuntimeException) {
            // Android can reject activeNotifications while the listener disconnects.
            false
        }
    }

    private fun checkpointNow() {
        val nowMs = System.currentTimeMillis()
        val probe = HotspotDetector.probe(this)
        val hotspotEnabled: Boolean
        val hotspotSource: String
        if (probe.enabled) {
            hotspotEnabled = true
            hotspotSource = probe.source
        } else if (hasActiveHotspotNotification()) {
            hotspotEnabled = true
            hotspotSource = "notification"
        } else {
            hotspotEnabled = false
            hotspotSource = probe.source
        }
        val completed = synchronized(trackerLock) {
            if (!::tracker.isInitialized) emptyList() else tracker.flushOpenSessions(nowMs)
        }
        val completedHotspots = synchronized(trackerLock) {
            val fromProbe = hotspotTracker.onStateChanged(hotspotEnabled, hotspotSource, nowMs)
            fromProbe + hotspotTracker.checkpoint(nowMs)
        }
        if (completed.isEmpty() && completedHotspots.isEmpty()) return
        val app = application as PhoneMonApp
        try {
            dbExecutor.submit {
                if (completed.isNotEmpty()) app.database.insertMediaSessions(completed)
                if (completedHotspots.isNotEmpty()) app.database.insertHotspotSessions(completedHotspots)
            }.get()
        } catch (_: RejectedExecutionException) {
            // Write directly because the tracker already advanced its start timestamp before shutdown.
            try {
                if (completed.isNotEmpty()) app.database.insertMediaSessions(completed)
                if (completedHotspots.isNotEmpty()) app.database.insertHotspotSessions(completedHotspots)
            } catch (e: Exception) {
                Log.e(TAG, "Cannot write checkpointed media or hotspot sessions during shutdown.", e)
            }
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
        } catch (e: ExecutionException) {
            // Log database write failures because the tracker already advanced its state.
            Log.e(TAG, "Cannot write checkpointed media or hotspot sessions.", e)
        }
    }

    private fun persistHotspotAsync(records: List<HotspotSessionRecord>) {
        if (records.isEmpty()) return
        val app = application as PhoneMonApp
        try {
            dbExecutor.execute {
                try {
                    app.database.insertHotspotSessions(records)
                } catch (e: Exception) {
                    // Log database write failures so background errors remain visible.
                    Log.e(TAG, "Cannot write hotspot sessions.", e)
                }
            }
        } catch (_: RejectedExecutionException) {
            // The executor already stopped during service shutdown.
        }
    }

    private fun persistAsync(records: List<MediaSessionRecord>) {
        if (records.isEmpty()) return
        val app = application as PhoneMonApp
        try {
            dbExecutor.execute {
                try {
                    app.database.insertMediaSessions(records)
                } catch (e: Exception) {
                    // Log database write failures so background errors remain visible.
                    Log.e(TAG, "Cannot write media sessions.", e)
                }
            }
        } catch (_: RejectedExecutionException) {
            // The executor already stopped during service shutdown.
        }
    }

    private fun cleanup() {
        if (activeInstance === this) {
            activeInstance = null
        }
        mainHandler.removeCallbacks(bufferingExpiryRunnable)
        try {
            unregisterReceiver(screenReceiver)
        } catch (_: IllegalArgumentException) {
            // Android throws IllegalArgumentException when the receiver is not registered.
        }
        audioManager?.unregisterAudioDeviceCallback(audioCallback)
        mediaSessionManager?.removeOnActiveSessionsChangedListener(sessionsListener)
        for ((ctrl, cb) in controllers) {
            ctrl.unregisterCallback(cb)
        }
        controllers.clear()
        val nowMs = System.currentTimeMillis()
        val stopped = synchronized(trackerLock) {
            if (!::tracker.isInitialized) {
                emptyList()
            } else {
                tracker.stopAll(nowMs)
            }
        }
        val stoppedHotspots = synchronized(trackerLock) {
            hotspotTracker.stop(nowMs)
        }
        persistAsync(stopped)
        persistHotspotAsync(stoppedHotspots)
    }

    companion object {
        private const val TAG = "MediaMonitorService"

        @Volatile
        private var activeInstance: MediaMonitorService? = null

        @JvmStatic
        fun checkpointActive() {
            activeInstance?.checkpointNow()
        }

        fun detectAudioOutput(am: AudioManager?): String {
            val devices = am?.getDevices(AudioManager.GET_DEVICES_OUTPUTS) ?: return "speaker"
            var hasWired = false
            var hasBt = false
            var hasSpeaker = false
            for (d in devices) {
                when (d.type) {
                    AudioDeviceInfo.TYPE_BLUETOOTH_A2DP,
                    AudioDeviceInfo.TYPE_BLUETOOTH_SCO,
                    AudioDeviceInfo.TYPE_BLE_HEADSET,
                    AudioDeviceInfo.TYPE_BLE_SPEAKER,
                    AudioDeviceInfo.TYPE_HEARING_AID -> hasBt = true
                    AudioDeviceInfo.TYPE_WIRED_HEADSET,
                    AudioDeviceInfo.TYPE_WIRED_HEADPHONES,
                    AudioDeviceInfo.TYPE_USB_HEADSET -> hasWired = true
                    AudioDeviceInfo.TYPE_BUILTIN_SPEAKER -> hasSpeaker = true
                }
            }
            return when {
                hasBt -> "earphones_bt"
                hasWired -> "earphones_wired"
                hasSpeaker -> "speaker"
                else -> "other"
            }
        }
    }
}
