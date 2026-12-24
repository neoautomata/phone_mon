package com.phonemon.app

import android.app.Application
import com.phonemon.app.service.NetworkSyncObserver
import com.phonemon.app.storage.LocalDatabase
import com.phonemon.app.sync.SyncScheduler
import java.util.concurrent.Executors

class PhoneMonApp : Application() {
    lateinit var database: LocalDatabase
        private set

    override fun onCreate() {
        super.onCreate()
        database = LocalDatabase(this)
        val exec = Executors.newSingleThreadExecutor()
        exec.execute {
            database.verifyIntegrity()
        }
        exec.shutdown()
        SyncScheduler.ensureScheduled(this)
        NetworkSyncObserver.register(this)
    }
}
