package com.phonemon.app.service

import android.accessibilityservice.AccessibilityServiceInfo
import android.app.AppOpsManager
import android.app.NotificationManager
import android.content.ComponentName
import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import android.os.PowerManager
import android.os.Process
import android.provider.Settings
import android.text.TextUtils
import android.view.accessibility.AccessibilityManager

object PermissionHelper {
    enum class AccessibilityStatus {
        CONNECTED,
        UNBOUND,
        DISABLED
    }

    fun isUsageAccessGranted(context: Context): Boolean {
        val appOps = context.getSystemService(Context.APP_OPS_SERVICE) as AppOpsManager
        val mode = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            appOps.unsafeCheckOpNoThrow(
                AppOpsManager.OPSTR_GET_USAGE_STATS,
                Process.myUid(),
                context.packageName
            )
        } else {
            @Suppress("DEPRECATION")
            appOps.checkOpNoThrow(
                AppOpsManager.OPSTR_GET_USAGE_STATS,
                Process.myUid(),
                context.packageName
            )
        }
        return mode == AppOpsManager.MODE_ALLOWED
    }

    fun isNotificationAccessGranted(context: Context): Boolean {
        val component = ComponentName(context, MediaMonitorService::class.java)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O_MR1) {
            val nm = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager?
            return nm?.isNotificationListenerAccessGranted(component) == true
        }
        val enabled = Settings.Secure.getString(
            context.contentResolver,
            "enabled_notification_listeners"
        ) ?: return false
        val target = component.flattenToString()
        val shortTarget = component.flattenToShortString()
        return enabled.split(":").any { it.equals(target, ignoreCase = true) || it.equals(shortTarget, ignoreCase = true) }
    }

    fun isAccessibilitySettingEnabled(context: Context): Boolean {
        val accessibilityEnabled = Settings.Secure.getInt(
            context.contentResolver,
            Settings.Secure.ACCESSIBILITY_ENABLED,
            0
        )
        if (accessibilityEnabled != 1) return false

        val enabled = Settings.Secure.getString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES
        ) ?: return false
        val target = ComponentName(context, PipAccessibilityService::class.java).flattenToString()
        val shortTarget = ComponentName(context, PipAccessibilityService::class.java).flattenToShortString()
        val splitter = TextUtils.SimpleStringSplitter(':')
        splitter.setString(enabled)
        while (splitter.hasNext()) {
            val component = splitter.next()
            if (component.equals(target, ignoreCase = true) || component.equals(shortTarget, ignoreCase = true)) {
                return true
            }
        }
        return false
    }

    fun isAccessibilityServiceBoundInManager(context: Context): Boolean {
        val am = context.getSystemService(Context.ACCESSIBILITY_SERVICE) as? AccessibilityManager
            ?: return false
        val enabledServices = am.getEnabledAccessibilityServiceList(AccessibilityServiceInfo.FEEDBACK_ALL_MASK)
            ?: return false
        val target = ComponentName(context, PipAccessibilityService::class.java)
        val fullName = target.flattenToString()
        val shortName = target.flattenToShortString()
        return enabledServices.any { info ->
            val serviceInfo = info.resolveInfo?.serviceInfo
            if (serviceInfo != null &&
                serviceInfo.packageName == target.packageName &&
                serviceInfo.name == target.className
            ) {
                return@any true
            }
            val id = info.id ?: return@any false
            id.equals(fullName, ignoreCase = true) || id.equals(shortName, ignoreCase = true)
        }
    }

    internal fun resolveAccessibilityStatus(
        settingEnabled: Boolean,
        inProcessConnected: Boolean,
        managerBound: Boolean
    ): AccessibilityStatus {
        if (inProcessConnected) {
            return AccessibilityStatus.CONNECTED
        }
        if (settingEnabled || managerBound) {
            return AccessibilityStatus.UNBOUND
        }
        return AccessibilityStatus.DISABLED
    }

    fun getAccessibilityServiceStatus(context: Context): AccessibilityStatus {
        val settingEnabled = isAccessibilitySettingEnabled(context)
        val inProcessConnected = PipAccessibilityService.isConnected()
        val managerBound = isAccessibilityServiceBoundInManager(context)
        return resolveAccessibilityStatus(
            settingEnabled = settingEnabled,
            inProcessConnected = inProcessConnected,
            managerBound = managerBound
        )
    }

    fun isAccessibilityServiceEnabled(context: Context): Boolean {
        return getAccessibilityServiceStatus(context) == AccessibilityStatus.CONNECTED
    }

    fun isBatteryOptimizationIgnored(context: Context): Boolean {
        val pm = context.getSystemService(Context.POWER_SERVICE) as PowerManager
        return pm.isIgnoringBatteryOptimizations(context.packageName)
    }

    fun resolveAppLabel(context: Context, packageName: String): String {
        if (packageName.isBlank()) return ""
        val pm = context.packageManager
        return try {
            val info = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                pm.getApplicationInfo(packageName, PackageManager.ApplicationInfoFlags.of(0))
            } else {
                @Suppress("DEPRECATION")
                pm.getApplicationInfo(packageName, 0)
            }
            pm.getApplicationLabel(info).toString()
        } catch (_: PackageManager.NameNotFoundException) {
            // Return the raw package name when the app is uninstalled or hidden.
            packageName
        }
    }
}
