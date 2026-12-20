package com.phonemon.app.service

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import com.phonemon.app.storage.AppConfig
import com.phonemon.app.sync.SyncRunner
import com.phonemon.app.sync.SyncScheduler

class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val action = intent.action
        if (action != Intent.ACTION_BOOT_COMPLETED &&
            action != Intent.ACTION_MY_PACKAGE_REPLACED
        ) {
            return
        }
        val appContext = context.applicationContext
        val pendingResult = goAsync()
        Thread({
            try {
                if (action == Intent.ACTION_BOOT_COMPLETED) {
                    // Clear stale carry-over state so powered-off time does not count as active usage.
                    AppConfig(appContext).usageCarryOverState = null
                }
                SyncRunner.checkWallClockJump(appContext)
                SyncRunner.recordLocalHeartbeat(appContext, source = "boot")
                SyncScheduler.ensureScheduled(appContext)
            } finally {
                pendingResult.finish()
            }
        }, "phonemon-boot-receiver").start()
    }
}
