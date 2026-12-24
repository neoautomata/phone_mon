package com.phonemon.app.service

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import com.phonemon.app.storage.AppConfig
import com.phonemon.app.sync.SyncRunner
import com.phonemon.app.sync.SyncScheduler

class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val action = intent.action ?: return
        val isBootOrUpdate = action == Intent.ACTION_BOOT_COMPLETED ||
            action == Intent.ACTION_MY_PACKAGE_REPLACED
        val isShutdown = action == Intent.ACTION_SHUTDOWN ||
            action == ACTION_QUICKBOOT_POWEROFF
        if (!isBootOrUpdate && !isShutdown) {
            return
        }
        val appContext = context.applicationContext
        val pendingResult = goAsync()
        Thread({
            try {
                if (isShutdown) {
                    SyncRunner.reportShutdownBestEffort(appContext)
                } else {
                    if (action == Intent.ACTION_BOOT_COMPLETED) {
                        // Clear stale carry-over state so powered-off time does not count as active usage.
                        AppConfig(appContext).usageCarryOverState = null
                    }
                    SyncRunner.checkWallClockJump(appContext)
                    SyncRunner.recordLocalHeartbeat(appContext, source = "boot")
                    SyncScheduler.ensureScheduled(appContext)
                    SyncScheduler.triggerImmediateSync(appContext, recordHeartbeat = false, source = "boot")
                }
            } finally {
                pendingResult.finish()
            }
        }, "phonemon-boot-receiver").start()
    }

    companion object {
        private const val ACTION_QUICKBOOT_POWEROFF = "android.intent.action.QUICKBOOT_POWEROFF"
    }
}
