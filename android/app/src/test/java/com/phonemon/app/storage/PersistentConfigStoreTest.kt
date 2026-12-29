package com.phonemon.app.storage

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.io.File
import java.io.IOException
import java.nio.file.Files

class PersistentConfigStoreTest {
    @Test
    fun roundTripsSnapshotAtomicallyToDisk() {
        val dir = Files.createTempDirectory("phonemon-cfg-test").toFile()
        try {
            val file = File(dir, "phonemon_persistent_config.json")
            val store = PersistentConfigStore(file)
            assertNull(store.load())

            val expected = PersistentConfigStore.Snapshot(
                ingestBaseUrl = "https://mon.example.com/ingest/v1",
                deviceId = "alex-pixel",
                deviceLabel = "Alex Pixel 8a",
                wifiOnly = false,
                reportIntervalMinutes = 30,
                isPaired = true,
                pairedKeyFingerprint = "aaaa1111bbbb2222",
                pairedHardwareBacked = true,
                activeKeyAlias = "phonemon_device_signing_key_123",
                lastSeq = 42L,
                unlockPublicKeySpkiB64 = "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEtest",
                dbIntegritySeq = 17L,
                dbIntegrityDigest = "abcd1234",
                usedUnlockNonces = mapOf("nonce1" to 1_700_000_000_000L),
                pendingIntegrityAlerts = listOf(
                    "PhoneMon detected a wall-clock jump (backward by 600s).",
                    "The database integrity seal is missing."
                ),
                clockBaselineWallMs = 1_700_000_123_000L,
                clockBaselineElapsedMs = 456_789L,
                clockBaselineBootCount = 5,
                unlockClockHighWaterMs = 1_700_000_999_000L
            )
            store.save(expected)
            val loaded = store.load()
            assertNotNull(loaded)
            assertEquals(expected, loaded)
            assertFalse(File(dir, "${file.name}.tmp").exists())
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun returnsNullForCorruptJsonAndEmptyFile() {
        val dir = Files.createTempDirectory("phonemon-cfg-corrupt").toFile()
        try {
            val file = File(dir, "phonemon_persistent_config.json")
            val store = PersistentConfigStore(file)

            file.writeText("", Charsets.UTF_8)
            assertNull(store.load())

            file.writeText("   \n\t  ", Charsets.UTF_8)
            assertNull(store.load())

            file.writeText("{not valid json", Charsets.UTF_8)
            assertNull(store.load())

            file.writeText("[1, 2, 3]", Charsets.UTF_8)
            assertNull(store.load())
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun clampsOutOfRangeIntervalAndSequencesAndFallsBackBlankAlias() {
        val raw = """
            {
              "ingest_base_url": "  https://mon.example.com/ingest/v1///  ",
              "device_id": "  dev-1  ",
              "device_label": "  Pixel  ",
              "report_interval_minutes": 2,
              "active_key_alias": "   ",
              "last_seq": -10,
              "db_integrity_seq": -3,
              "clock_baseline_wall_ms": -50,
              "clock_baseline_elapsed_ms": -20,
              "unlock_clock_high_water_ms": -99
            }
        """.trimIndent()
        val parsed = PersistentConfigStore.parseSnapshot(raw)
        assertNotNull(parsed)
        parsed!!
        assertEquals("https://mon.example.com/ingest/v1", parsed.ingestBaseUrl)
        assertEquals("dev-1", parsed.deviceId)
        assertEquals("Pixel", parsed.deviceLabel)
        assertEquals(ConfigValidator.MIN_REPORT_INTERVAL_MIN, parsed.reportIntervalMinutes)
        assertEquals(AppConfig.DEFAULT_KEY_ALIAS, parsed.activeKeyAlias)
        assertEquals(0L, parsed.lastSeq)
        assertEquals(0L, parsed.dbIntegritySeq)
        assertEquals(emptyList<String>(), parsed.pendingIntegrityAlerts)
        assertEquals(0L, parsed.clockBaselineWallMs)
        assertEquals(0L, parsed.clockBaselineElapsedMs)
        assertEquals(-1, parsed.clockBaselineBootCount)
        assertEquals(0L, parsed.unlockClockHighWaterMs)

        val highInterval = PersistentConfigStore.parseSnapshot("""{"report_interval_minutes": 99999}""")
        assertNotNull(highInterval)
        assertEquals(ConfigValidator.MAX_REPORT_INTERVAL_MIN, highInterval!!.reportIntervalMinutes)
    }

    @Test
    fun cleansUpTempFileWhenRenameFails() {
        val dir = Files.createTempDirectory("phonemon-cfg-tmp").toFile()
        try {
            // Create a non-empty directory at the target path so renameTo fails on Linux.
            val targetAsDir = File(dir, "phonemon_persistent_config.json")
            assertTrue(targetAsDir.mkdir())
            File(targetAsDir, "blocker").writeText("x", Charsets.UTF_8)

            val store = PersistentConfigStore(targetAsDir)
            try {
                store.save(PersistentConfigStore.Snapshot(deviceId = "dev-1"))
                fail("Expected IOException when target path is a non-empty directory.")
            } catch (_: IOException) {
                // Expected failure when atomic replace cannot overwrite a directory.
            }
            val tmpFile = File(dir, "${targetAsDir.name}.tmp")
            assertFalse("Temp file must be deleted on save failure.", tmpFile.exists())
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun deleteRemovesMirrorAndTempFiles() {
        val dir = Files.createTempDirectory("phonemon-cfg-del").toFile()
        try {
            val file = File(dir, "phonemon_persistent_config.json")
            val tmp = File(dir, "phonemon_persistent_config.json.tmp")
            val store = PersistentConfigStore(file)
            store.save(PersistentConfigStore.Snapshot(deviceId = "dev-reset"))
            tmp.writeText("partial")
            assertTrue(file.exists())
            assertTrue(tmp.exists())

            store.delete()
            assertFalse(file.exists())
            assertFalse(tmp.exists())
            assertNull(store.load())
        } finally {
            dir.deleteRecursively()
        }
    }
}
