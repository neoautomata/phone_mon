package com.phonemon.app.sync

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class AppUpdaterTest {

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
    fun parseLatestMetadataValidatesFields() {
        val validHash = "a".repeat(64)
        val validJson = """{"version":"2026.12.21_0800-abc1234","filename":"phonemon.apk","size_bytes":1024,"sha256":"$validHash"}"""
        val meta = AppUpdater.parseLatestMetadata(validJson)
        assertNotNull(meta)
        assertEquals("2026.12.21_0800-abc1234", meta!!.version)
        assertEquals("phonemon.apk", meta.filename)
        assertEquals(1024L, meta.sizeBytes)
        assertEquals(validHash, meta.sha256)

        assertNull(AppUpdater.parseLatestMetadata(""))
        assertNull(AppUpdater.parseLatestMetadata("not json"))
        assertNull(AppUpdater.parseLatestMetadata("""{"version":"","filename":"a.apk","size_bytes":100,"sha256":"$validHash"}"""))
        assertNull(AppUpdater.parseLatestMetadata("""{"version":"2026.12.21_0800","filename":"a.apk","size_bytes":0,"sha256":"$validHash"}"""))
        assertNull(AppUpdater.parseLatestMetadata("""{"version":"2026.12.21_0800","filename":"a.apk","size_bytes":100,"sha256":"short"}"""))
    }
}
