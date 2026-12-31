package com.phonemon.app.sync

import android.content.pm.PackageInstaller
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ApkSessionInstallerTest {
    @Test
    fun classifyInstallResultMapsPendingSuccessAndCancelled() {
        assertEquals(
            ApkSessionInstaller.InstallResultAction.LaunchConfirmation,
            ApkSessionInstaller.classifyInstallResult(PackageInstaller.STATUS_PENDING_USER_ACTION, null)
        )
        assertEquals(
            ApkSessionInstaller.InstallResultAction.Succeeded,
            ApkSessionInstaller.classifyInstallResult(PackageInstaller.STATUS_SUCCESS, "")
        )
        assertEquals(
            ApkSessionInstaller.InstallResultAction.Cancelled,
            ApkSessionInstaller.classifyInstallResult(PackageInstaller.STATUS_FAILURE_ABORTED, "User cancelled")
        )
    }

    @Test
    fun classifyInstallResultFallsBackOnInstallerFailures() {
        val failureStatuses = listOf(
            PackageInstaller.STATUS_FAILURE,
            PackageInstaller.STATUS_FAILURE_BLOCKED,
            PackageInstaller.STATUS_FAILURE_CONFLICT,
            PackageInstaller.STATUS_FAILURE_INCOMPATIBLE,
            PackageInstaller.STATUS_FAILURE_INVALID,
            PackageInstaller.STATUS_FAILURE_STORAGE
        )

        for (status in failureStatuses) {
            val withDetail = ApkSessionInstaller.classifyInstallResult(status, "INSTALL_FAILED_TEST")
            assertTrue("Expected fallback for status $status", withDetail is ApkSessionInstaller.InstallResultAction.FallbackToLegacyInstaller)
            assertEquals(
                "PackageInstaller status $status: INSTALL_FAILED_TEST",
                (withDetail as ApkSessionInstaller.InstallResultAction.FallbackToLegacyInstaller).reason
            )

            val withoutDetail = ApkSessionInstaller.classifyInstallResult(status, "   ")
            assertTrue("Expected fallback for status $status", withoutDetail is ApkSessionInstaller.InstallResultAction.FallbackToLegacyInstaller)
            assertEquals(
                "PackageInstaller status $status",
                (withoutDetail as ApkSessionInstaller.InstallResultAction.FallbackToLegacyInstaller).reason
            )
        }
    }
}
