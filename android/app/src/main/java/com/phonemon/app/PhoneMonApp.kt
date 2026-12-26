package com.phonemon.app

import android.app.Application
import com.phonemon.app.service.NetworkSyncObserver
import com.phonemon.app.storage.LocalDatabase
import com.phonemon.app.sync.SyncScheduler
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors

class PhoneMonApp : Application() {
    lateinit var database: LocalDatabase
        private set

    /**
     * Application-scoped executor for durable mutations so Activity rotation does not interrupt them.
     */
    val mutationExecutor: ExecutorService = Executors.newSingleThreadExecutor()

    override fun onCreate() {
        super.onCreate()
        database = LocalDatabase(this)
        mutationExecutor.execute {
            database.verifyIntegrity()
        }
        SyncScheduler.ensureScheduled(this)
        NetworkSyncObserver.register(this)
    }
}
