package com.phonemon.app.service

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import com.phonemon.app.storage.AppConfig
import com.phonemon.app.sync.SyncRunner
import com.phonemon.app.sync.SyncScheduler

class BootReceiver : BroadcastReceiver() {
    internal interface BootActions {
        fun reportShutdownBestEffort()
        fun clearUsageCarryOverState()
        fun collectLocalSnapshot(source: String)
        fun ensureScheduled()
        fun triggerImmediateSync(recordHeartbeat: Boolean, source: String)
        fun schedulePostUpdateAccessibilityCheck()
    }

    override fun onReceive(context: Context, intent: Intent) {
        val action = intent.action ?: return
        if (!isHandledAction(action)) {
            return
        }
        val appContext = context.applicationContext
        val actions = object : BootActions {
            override fun reportShutdownBestEffort() {
                SyncRunner.reportShutdownBestEffort(appContext)
            }

            override fun clearUsageCarryOverState() {
                AppConfig(appContext).usageCarryOverState = null
            }

            override fun collectLocalSnapshot(source: String) {
                SyncRunner.collectLocalSnapshot(appContext, source = source)
            }

            override fun ensureScheduled() {
                SyncScheduler.ensureScheduled(appContext)
            }

            override fun triggerImmediateSync(recordHeartbeat: Boolean, source: String) {
                SyncScheduler.triggerImmediateSync(
                    appContext,
                    recordHeartbeat = recordHeartbeat,
                    source = source
                )
            }

            override fun schedulePostUpdateAccessibilityCheck() {
                SyncScheduler.schedulePostUpdateAccessibilityCheck(appContext)
            }
        }
        val pendingResult = goAsync()
        Thread({
            try {
                handleAction(action, actions)
            } finally {
                pendingResult.finish()
            }
        }, "phonemon-boot-receiver").start()
    }

    companion object {
        internal const val ACTION_QUICKBOOT_POWEROFF = "android.intent.action.QUICKBOOT_POWEROFF"

        internal fun isHandledAction(action: String): Boolean {
            return action == Intent.ACTION_BOOT_COMPLETED ||
                action == Intent.ACTION_MY_PACKAGE_REPLACED ||
                action == Intent.ACTION_SHUTDOWN ||
                action == ACTION_QUICKBOOT_POWEROFF
        }

        internal fun handleAction(action: String, actions: BootActions) {
            if (action == Intent.ACTION_SHUTDOWN || action == ACTION_QUICKBOOT_POWEROFF) {
                actions.reportShutdownBestEffort()
                return
            }
            if (action != Intent.ACTION_BOOT_COMPLETED && action != Intent.ACTION_MY_PACKAGE_REPLACED) {
                return
            }
            if (action == Intent.ACTION_BOOT_COMPLETED) {
                // Clear stale carry-over state so powered-off time does not count as active usage.
                actions.clearUsageCarryOverState()
            }
            // Collect usage events before writing the boot heartbeat so the server high-water mark
            // does not advance past unqueried sessions.
            actions.collectLocalSnapshot(source = "boot")
            actions.ensureScheduled()
            actions.triggerImmediateSync(recordHeartbeat = false, source = "boot")
            if (action == Intent.ACTION_MY_PACKAGE_REPLACED) {
                actions.schedulePostUpdateAccessibilityCheck()
            }
        }
    }
}
