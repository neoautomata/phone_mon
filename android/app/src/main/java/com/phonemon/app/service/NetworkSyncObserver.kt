package com.phonemon.app.service

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.util.Log
import com.phonemon.app.PhoneMonApp
import com.phonemon.app.storage.AppConfig
import com.phonemon.app.sync.SyncProtocol
import com.phonemon.app.sync.SyncRunner
import com.phonemon.app.sync.SyncScheduler
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Observes default network connectivity and triggers an immediate sync when an allowed network returns.
 */
object NetworkSyncObserver {
    private const val TAG = "NetworkSyncObserver"
    private val registered = AtomicBoolean(false)
    private val wasAllowed = AtomicBoolean(false)
    private val checkExecutor = Executors.newSingleThreadExecutor()

    fun register(context: Context) {
        if (!registered.compareAndSet(false, true)) return
        val appContext = context.applicationContext ?: context
        val cm = appContext.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager ?: return
        val config = AppConfig(appContext)
        wasAllowed.set(SyncRunner.canUploadNow(appContext, config.wifiOnly))

        val callback = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                evaluateConnectivity(appContext, cm.getNetworkCapabilities(network))
            }

            override fun onCapabilitiesChanged(network: Network, networkCapabilities: NetworkCapabilities) {
                evaluateConnectivity(appContext, networkCapabilities)
            }

            override fun onLost(network: Network) {
                val allowed = SyncRunner.canUploadNow(appContext, AppConfig(appContext).wifiOnly)
                wasAllowed.set(allowed)
            }
        }
        try {
            cm.registerDefaultNetworkCallback(callback)
        } catch (e: Exception) {
            registered.set(false)
            Log.w(TAG, "Cannot register default network callback.", e)
        }
    }

    private fun evaluateConnectivity(appContext: Context, caps: NetworkCapabilities?) {
        val config = AppConfig(appContext)
        val allowedNow = isNetworkAllowed(caps, config.wifiOnly)
        val previouslyAllowed = wasAllowed.getAndSet(allowedNow)
        if (!allowedNow || previouslyAllowed) {
            return
        }
        if (!config.isPaired) {
            return
        }
        checkExecutor.execute {
            try {
                val app = appContext as? PhoneMonApp ?: return@execute
                val hasPending = app.database.pendingCount() > 0 || config.getPendingIntegrityAlerts().isNotEmpty()
                val shouldSync = SyncProtocol.shouldTriggerNetworkRegainSync(
                    nowMs = System.currentTimeMillis(),
                    lastSyncMs = config.lastSyncMs,
                    intervalMinutes = config.reportIntervalMinutes,
                    hasPendingData = hasPending
                )
                if (shouldSync) {
                    SyncScheduler.triggerImmediateSync(appContext, recordHeartbeat = false, source = "sync")
                }
            } catch (e: Exception) {
                Log.w(TAG, "Cannot evaluate network regain sync.", e)
            }
        }
    }

    private fun isNetworkAllowed(caps: NetworkCapabilities?, wifiOnly: Boolean): Boolean {
        if (caps == null) return false
        if (!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)) return false
        if (wifiOnly && !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED)) return false
        return true
    }
}
