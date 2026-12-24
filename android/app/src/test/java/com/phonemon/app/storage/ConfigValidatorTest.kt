package com.phonemon.app.storage

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ConfigValidatorTest {
    @Test
    fun validatesHttpsIngestUrlsTableDriven() {
        val validCases = listOf(
            "https://mon.example.com/ingest/v1" to "https://mon.example.com/ingest/v1",
            "https://10.0.0.5:8443/ingest/v1/" to "https://10.0.0.5:8443/ingest/v1",
            "https://192.168.1.20/ingest/v1" to "https://192.168.1.20/ingest/v1",
            "https://127.0.0.1:9443" to "https://127.0.0.1:9443",
            "https://[::1]:8443/ingest/v1/" to "https://[::1]:8443/ingest/v1",
            "  HTTPS://MON.EXAMPLE.COM/ingest/v1///  " to "https://mon.example.com/ingest/v1"
        )
        for ((raw, expected) in validCases) {
            val res = ConfigValidator.validateIngestBaseUrl(raw)
            assertTrue("Expected Valid for '$raw'", res is ConfigValidator.ValidationResult.Valid)
            assertEquals(expected, (res as ConfigValidator.ValidationResult.Valid).normalized)
        }

        val invalidCases = listOf(
            "",
            "   ",
            "http://mon.example.com/ingest/v1",
            "http://192.168.1.10/ingest/v1",
            "ftp://mon.example.com/ingest/v1",
            "ws://mon.example.com/ingest/v1",
            "wss://mon.example.com/ingest/v1",
            "javascript:alert(1)",
            "not-a-url",
            "https://",
            "https://user:pass@mon.example.com/ingest/v1",
            "https://user@mon.example.com/ingest/v1",
            "https://mon.example.com/ingest/v1?a=1",
            "https://mon.example.com/ingest/v1?",
            "https://mon.example.com/ingest/v1#frag",
            "https://mon.example.com/ingest/v1#"
        )
        for (raw in invalidCases) {
            val res = ConfigValidator.validateIngestBaseUrl(raw)
            assertTrue("Expected Invalid for '$raw'", res is ConfigValidator.ValidationResult.Invalid)
        }
    }

    @Test
    fun validatesDeviceIdsTableDriven() {
        val validCases = listOf(
            "a" to "a",
            "0" to "0",
            "android-1234abcd" to "android-1234abcd",
            "kid.pixel_8a-01" to "kid.pixel_8a-01",
            "  trimmed_id.1  " to "trimmed_id.1",
            "Z".repeat(64) to "Z".repeat(64)
        )
        for ((raw, expected) in validCases) {
            val res = ConfigValidator.validateDeviceId(raw)
            assertTrue("Expected Valid for '$raw'", res is ConfigValidator.ValidationResult.Valid)
            assertEquals(expected, (res as ConfigValidator.ValidationResult.Valid).normalized)
        }

        val invalidCases = listOf(
            "",
            "   ",
            "A".repeat(65),
            "bad space",
            "bad/slash",
            "bad\\backslash",
            "bad:colon",
            "bad@at",
            "bad?query",
            "bad#hash",
            "bad\nnewline"
        )
        for (raw in invalidCases) {
            val res = ConfigValidator.validateDeviceId(raw)
            assertTrue("Expected Invalid for '$raw'", res is ConfigValidator.ValidationResult.Invalid)
        }
    }

    @Test
    fun validatesReportIntervalBoundaries() {
        val validCases = listOf(
            "5" to "5",
            " 5 " to "5",
            "15" to "15",
            " 15 " to "15",
            "30" to "30",
            "60" to "60",
            "1440" to "1440"
        )
        for ((raw, expected) in validCases) {
            val res = ConfigValidator.validateReportIntervalMinutes(raw)
            assertTrue("Expected Valid for '$raw'", res is ConfigValidator.ValidationResult.Valid)
            assertEquals(expected, (res as ConfigValidator.ValidationResult.Valid).normalized)
        }

        val invalidCases = listOf(
            "",
            "   ",
            "-15",
            "0",
            "1",
            "4",
            "1441",
            "99999",
            "15.5",
            "abc",
            "99999999999999999999"
        )
        for (raw in invalidCases) {
            val res = ConfigValidator.validateReportIntervalMinutes(raw)
            assertTrue("Expected Invalid for '$raw'", res is ConfigValidator.ValidationResult.Invalid)
        }
    }

    @Test
    fun checksFullConfigurationReadiness() {
        fun isConfigReady(url: String, deviceId: String, interval: String): Boolean {
            return ConfigValidator.validateIngestBaseUrl(url) is ConfigValidator.ValidationResult.Valid &&
                ConfigValidator.validateDeviceId(deviceId) is ConfigValidator.ValidationResult.Valid &&
                ConfigValidator.validateReportIntervalMinutes(interval) is ConfigValidator.ValidationResult.Valid
        }

        assertTrue(isConfigReady("https://mon.example.com/ingest/v1", "alex-pixel", "5"))
        assertTrue(isConfigReady("https://mon.example.com/ingest/v1", "alex-pixel", "15"))
        assertTrue(!isConfigReady("http://mon.example.com/ingest/v1", "alex-pixel", "15"))
        assertTrue(!isConfigReady("https://mon.example.com/ingest/v1", "", "15"))
        assertTrue(!isConfigReady("https://mon.example.com/ingest/v1", "alex-pixel", "4"))
    }
}
