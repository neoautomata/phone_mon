package com.phonemon.app.service

import android.content.Intent
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class BootReceiverTest {

    private class RecordingBootActions : BootReceiver.BootActions {
        val calls = mutableListOf<String>()

        override fun reportShutdownBestEffort() {
            calls.add("reportShutdownBestEffort")
        }

        override fun clearUsageCarryOverState() {
            calls.add("clearUsageCarryOverState")
        }

        override fun collectLocalSnapshot(source: String) {
            calls.add("collectLocalSnapshot:$source")
        }

        override fun ensureScheduled() {
            calls.add("ensureScheduled")
        }

        override fun triggerImmediateSync(recordHeartbeat: Boolean, source: String) {
            calls.add("triggerImmediateSync:$recordHeartbeat:$source")
        }

        override fun schedulePostUpdateAccessibilityCheck() {
            calls.add("schedulePostUpdateAccessibilityCheck")
        }
    }

    @Test
    fun packageReplacedCollectsFullSnapshotBeforeSyncWithoutClearingCarryOver() {
        val actions = RecordingBootActions()

        BootReceiver.handleAction(Intent.ACTION_MY_PACKAGE_REPLACED, actions)

        assertEquals(
            listOf(
                "collectLocalSnapshot:boot",
                "ensureScheduled",
                "triggerImmediateSync:false:boot",
                "schedulePostUpdateAccessibilityCheck"
            ),
            actions.calls
        )
    }

    @Test
    fun bootCompletedClearsCarryOverThenCollectsFullSnapshotBeforeSync() {
        val actions = RecordingBootActions()

        BootReceiver.handleAction(Intent.ACTION_BOOT_COMPLETED, actions)

        assertEquals(
            listOf(
                "clearUsageCarryOverState",
                "collectLocalSnapshot:boot",
                "ensureScheduled",
                "triggerImmediateSync:false:boot"
            ),
            actions.calls
        )
    }

    @Test
    fun shutdownActionsOnlyReportShutdown() {
        for (action in listOf(Intent.ACTION_SHUTDOWN, BootReceiver.ACTION_QUICKBOOT_POWEROFF)) {
            val actions = RecordingBootActions()

            BootReceiver.handleAction(action, actions)

            assertEquals(listOf("reportShutdownBestEffort"), actions.calls)
        }
    }

    @Test
    fun unknownActionDoesNothing() {
        val actions = RecordingBootActions()

        assertFalse(BootReceiver.isHandledAction("android.intent.action.AIRPLANE_MODE"))
        assertTrue(BootReceiver.isHandledAction(Intent.ACTION_MY_PACKAGE_REPLACED))

        BootReceiver.handleAction("android.intent.action.AIRPLANE_MODE", actions)

        assertTrue(actions.calls.isEmpty())
    }
}
