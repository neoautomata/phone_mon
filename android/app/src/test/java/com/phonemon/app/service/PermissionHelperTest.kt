package com.phonemon.app.service

import org.junit.Assert.assertEquals
import org.junit.Test

class PermissionHelperTest {
    private data class Case(
        val name: String,
        val settingEnabled: Boolean,
        val inProcessConnected: Boolean,
        val managerBound: Boolean,
        val expected: PermissionHelper.AccessibilityStatus
    )

    @Test
    fun resolveAccessibilityStatusCoversAllPermutations() {
        val cases = listOf(
            Case(
                name = "all true is connected",
                settingEnabled = true,
                inProcessConnected = true,
                managerBound = true,
                expected = PermissionHelper.AccessibilityStatus.CONNECTED
            ),
            Case(
                name = "in-process connected without manager list is connected",
                settingEnabled = true,
                inProcessConnected = true,
                managerBound = false,
                expected = PermissionHelper.AccessibilityStatus.CONNECTED
            ),
            Case(
                name = "in-process connected even when setting read returns false is connected",
                settingEnabled = false,
                inProcessConnected = true,
                managerBound = true,
                expected = PermissionHelper.AccessibilityStatus.CONNECTED
            ),
            Case(
                name = "in-process connected alone is connected",
                settingEnabled = false,
                inProcessConnected = true,
                managerBound = false,
                expected = PermissionHelper.AccessibilityStatus.CONNECTED
            ),
            Case(
                name = "setting enabled and manager bound but process disconnected is unbound",
                settingEnabled = true,
                inProcessConnected = false,
                managerBound = true,
                expected = PermissionHelper.AccessibilityStatus.UNBOUND
            ),
            Case(
                name = "setting enabled but crashed or unbound is unbound",
                settingEnabled = true,
                inProcessConnected = false,
                managerBound = false,
                expected = PermissionHelper.AccessibilityStatus.UNBOUND
            ),
            Case(
                name = "manager bound without setting or process connection is unbound",
                settingEnabled = false,
                inProcessConnected = false,
                managerBound = true,
                expected = PermissionHelper.AccessibilityStatus.UNBOUND
            ),
            Case(
                name = "all false is disabled",
                settingEnabled = false,
                inProcessConnected = false,
                managerBound = false,
                expected = PermissionHelper.AccessibilityStatus.DISABLED
            )
        )

        for (tc in cases) {
            val actual = PermissionHelper.resolveAccessibilityStatus(
                settingEnabled = tc.settingEnabled,
                inProcessConnected = tc.inProcessConnected,
                managerBound = tc.managerBound
            )
            assertEquals(tc.name, tc.expected, actual)
        }
    }
}
