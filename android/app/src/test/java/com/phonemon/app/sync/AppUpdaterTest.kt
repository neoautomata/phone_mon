package com.phonemon.app.sync

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File
import java.security.MessageDigest
import java.util.Locale

class AppUpdaterTest {

    @get:Rule
    val tempFolder = TemporaryFolder()

    @Test
    fun isUpdateAvailableComparesTimestampAndHash() {
        assertTrue(AppUpdater.isUpdateAvailable("2026.12.20_1930-abc1234", "2026.12.21_0800-def5678"))
        assertTrue(AppUpdater.isUpdateAvailable("2026.12.20_1930", "2026.12.20_1931"))
        assertFalse(AppUpdater.isUpdateAvailable("2026.12.21_0800-def5678", "2026.12.20_1930-abc1234"))
        assertFalse(AppUpdater.isUpdateAvailable("2026.12.21_0800-def5678", "2026.12.21_0800-def5678"))
        assertTrue(AppUpdater.isUpdateAvailable("2026.12.21_0800-abc1234", "2026.12.21_0800-def5678"))
        assertFalse(AppUpdater.isUpdateAvailable("2026.12.21_0800", "2026.12.21_0800"))
        // Upgrading from legacy semver to timestamped build version.
        assertTrue(AppUpdater.isUpdateAvailable("1.0.0", "2026.12.21_0800-abc1234"))
        assertFalse(AppUpdater.isUpdateAvailable("2026.12.21_0800", ""))
    }

    @Test
    fun parseVersionHandlesValidAndInvalidFormats() {
        val withHash = AppUpdater.parseVersion("  2026.12.21_0800-AbC1234  ")
        assertNotNull(withHash)
        assertEquals("2026.12.21_0800", withHash!!.timestamp)
        assertEquals("abc1234", withHash.commitHash)

        val timestampOnly = AppUpdater.parseVersion("2026.12.21_0800")
        assertNotNull(timestampOnly)
        assertEquals("2026.12.21_0800", timestampOnly!!.timestamp)
        assertEquals("", timestampOnly.commitHash)

        for (invalid in listOf("", "   ", "1.0.0", "2026-12-21_0800", "2026.12.21_0800-", "2026.12.21_0800-xyz123")) {
            assertNull("Expected null for '$invalid'", AppUpdater.parseVersion(invalid))
        }
    }

    @Test
    fun parseLatestMetadataValidatesFieldsAndSizeBoundaries() {
        val validHash = "a".repeat(64)
        val validJson = """{"version":"2026.12.21_0800-abc1234","filename":"phonemon.apk","size_bytes":1024,"sha256":"$validHash"}"""
        val meta = AppUpdater.parseLatestMetadata(validJson)
        assertNotNull(meta)
        assertEquals("2026.12.21_0800-abc1234", meta!!.version)
        assertEquals("phonemon.apk", meta.filename)
        assertEquals(1024L, meta.sizeBytes)
        assertEquals(validHash, meta.sha256)

        // Exact lower and upper size_bytes boundaries.
        val minSizeMeta = AppUpdater.parseLatestMetadata(
            """{"version":"2026.12.21_0800","filename":"a.apk","size_bytes":4,"sha256":"$validHash"}"""
        )
        assertNotNull(minSizeMeta)
        assertEquals(4L, minSizeMeta!!.sizeBytes)

        val maxSizeMeta = AppUpdater.parseLatestMetadata(
            """{"version":"2026.12.21_0800","filename":"a.apk","size_bytes":${AppUpdater.MAX_APK_BYTES},"sha256":"$validHash"}"""
        )
        assertNotNull(maxSizeMeta)
        assertEquals(AppUpdater.MAX_APK_BYTES, maxSizeMeta!!.sizeBytes)

        // Out-of-bounds size_bytes (< 4 and > MAX_APK_BYTES).
        assertNull(
            AppUpdater.parseLatestMetadata(
                """{"version":"2026.12.21_0800","filename":"a.apk","size_bytes":3,"sha256":"$validHash"}"""
            )
        )
        assertNull(
            AppUpdater.parseLatestMetadata(
                """{"version":"2026.12.21_0800","filename":"a.apk","size_bytes":${AppUpdater.MAX_APK_BYTES + 1L},"sha256":"$validHash"}"""
            )
        )

        assertNull(AppUpdater.parseLatestMetadata(""))
        assertNull(AppUpdater.parseLatestMetadata("not json"))
        assertNull(AppUpdater.parseLatestMetadata("""{"version":"","filename":"a.apk","size_bytes":100,"sha256":"$validHash"}"""))
        assertNull(AppUpdater.parseLatestMetadata("""{"version":"2026.12.21_0800","filename":"a.apk","size_bytes":0,"sha256":"$validHash"}"""))
        assertNull(AppUpdater.parseLatestMetadata("""{"version":"2026.12.21_0800","filename":"a.apk","size_bytes":100,"sha256":"short"}"""))
    }

    @Test
    fun formatSizeFormatsByteKilobyteAndMegabyteBoundaries() {
        assertEquals("0 B", AppUpdater.formatSize(0L))
        assertEquals("1023 B", AppUpdater.formatSize(1023L))
        assertEquals("1.0 KB", AppUpdater.formatSize(1024L))
        assertEquals("1.5 KB", AppUpdater.formatSize(1536L))
        assertEquals("1023.9 KB", AppUpdater.formatSize(1024L * 1024L - 103L))
        assertEquals("1.0 MB", AppUpdater.formatSize(1024L * 1024L))
        assertEquals("100.0 MB", AppUpdater.formatSize(AppUpdater.MAX_APK_BYTES))
    }

    @Test
    fun formatSizeUsesDotDecimalSeparatorUnderCommaDecimalLocale() {
        val previous = Locale.getDefault()
        try {
            Locale.setDefault(Locale.GERMANY)
            assertEquals("1.5 KB", AppUpdater.formatSize(1536L))
            assertEquals("1.5 MB", AppUpdater.formatSize(1536L * 1024L))
        } finally {
            Locale.setDefault(previous)
        }
    }

    @Test
    fun verifyFileSha256HandlesValidMismatchUppercaseMissingAndMalformed() {
        val payload = "PK\u0003\u0004phonemon-test-apk-payload".toByteArray(Charsets.UTF_8)
        val file = tempFolder.newFile("test.apk")
        file.writeBytes(payload)

        val digestHex = MessageDigest.getInstance("SHA-256")
            .digest(payload)
            .joinToString("") { "%02x".format(it) }

        assertTrue(AppUpdater.verifyFileSha256(file, digestHex))
        assertTrue(AppUpdater.verifyFileSha256(file, "  ${digestHex.uppercase()}  "))

        val wrongHash = if (digestHex.startsWith("0")) "1" + digestHex.substring(1) else "0" + digestHex.substring(1)
        assertFalse(AppUpdater.verifyFileSha256(file, wrongHash))

        val missingFile = File(tempFolder.root, "does-not-exist.apk")
        assertFalse(AppUpdater.verifyFileSha256(missingFile, digestHex))
        assertFalse(AppUpdater.verifyFileSha256(tempFolder.root, digestHex))

        for (malformed in listOf("", "short", "g".repeat(64), digestHex + "0")) {
            assertFalse("Expected false for malformed hash '$malformed'", AppUpdater.verifyFileSha256(file, malformed))
        }
    }
}
