package com.phonemon.app.sync

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream

class SyncProtocolTest {
    @Test
    fun parsesServerReportAck() {
        val accepted = SyncProtocol.parseReportAck("""{"status":"accepted","batch_id":"b1"}""")
        assertTrue(accepted.accepted)
        assertEquals("accepted", accepted.status)

        val duplicate = SyncProtocol.parseReportAck("""{"status":"duplicate"}""")
        assertTrue(duplicate.accepted)
        assertEquals("duplicate", duplicate.status)

        val rejected = SyncProtocol.parseReportAck("""{"status":"rejected"}""")
        assertFalse(rejected.accepted)
        assertEquals("rejected", rejected.status)

        val missing = SyncProtocol.parseReportAck("""{"ok":true}""")
        assertFalse(missing.accepted)

        val empty = SyncProtocol.parseReportAck("   ")
        assertFalse(empty.accepted)

        val invalidJson = SyncProtocol.parseReportAck("<html>error</html>")
        assertFalse(invalidJson.accepted)
    }

    @Test
    fun classifiesHttpStatusCodes() {
        assertEquals(SyncOutcomeKind.SUCCESS, SyncProtocol.classifyHttpStatus(200))
        assertEquals(SyncOutcomeKind.SUCCESS, SyncProtocol.classifyHttpStatus(204))

        for (code in listOf(408, 429, 500, 502, 503, 504)) {
            assertEquals("Expected TRANSIENT_FAILURE for HTTP $code", SyncOutcomeKind.TRANSIENT_FAILURE, SyncProtocol.classifyHttpStatus(code))
        }

        for (code in listOf(301, 302, 400, 401, 403, 404, 409, 413, 422)) {
            assertEquals("Expected PERMANENT_FAILURE for HTTP $code", SyncOutcomeKind.PERMANENT_FAILURE, SyncProtocol.classifyHttpStatus(code))
        }
    }

    @Test
    fun evaluatesReportResponses() {
        val ok = SyncProtocol.evaluateReportResponse(200, """{"status":"accepted"}""")
        assertEquals(SyncOutcomeKind.SUCCESS, ok.kind)

        val dup = SyncProtocol.evaluateReportResponse(200, """{"status":"duplicate"}""")
        assertEquals(SyncOutcomeKind.SUCCESS, dup.kind)

        val badAck = SyncProtocol.evaluateReportResponse(200, """{"status":"error"}""")
        assertEquals(SyncOutcomeKind.TRANSIENT_FAILURE, badAck.kind)

        val badJson = SyncProtocol.evaluateReportResponse(200, "not json")
        assertEquals(SyncOutcomeKind.TRANSIENT_FAILURE, badJson.kind)

        val badReq = SyncProtocol.evaluateReportResponse(400, """{"error":"invalid payload"}""")
        assertEquals(SyncOutcomeKind.PERMANENT_FAILURE, badReq.kind)

        val conflict = SyncProtocol.evaluateReportResponse(409, """{"error":"backdated telemetry"}""")
        assertEquals(SyncOutcomeKind.PERMANENT_FAILURE, conflict.kind)
        assertTrue(conflict.message.contains("409"))

        val unavailable = SyncProtocol.evaluateReportResponse(503, "service unavailable")
        assertEquals(SyncOutcomeKind.TRANSIENT_FAILURE, unavailable.kind)
    }

    @Test
    fun readsBoundedUtf8Responses() {
        assertEquals("", SyncProtocol.readBoundedUtf8(null))
        assertEquals("", SyncProtocol.readBoundedUtf8(ByteArrayInputStream("hello".toByteArray()), maxBytes = 0))
        assertEquals("", SyncProtocol.readBoundedUtf8(ByteArrayInputStream("hello".toByteArray()), maxBytes = -1))

        val small = "hello world"
        assertEquals(small, SyncProtocol.readBoundedUtf8(ByteArrayInputStream(small.toByteArray())))

        val oversized = "x".repeat(SyncProtocol.MAX_RESPONSE_BYTES + 2000)
        val bounded = SyncProtocol.readBoundedUtf8(ByteArrayInputStream(oversized.toByteArray()))
        assertEquals(SyncProtocol.MAX_RESPONSE_BYTES, bounded.length)
        assertEquals("x".repeat(SyncProtocol.MAX_RESPONSE_BYTES), bounded)
    }

    @Test
    fun truncatesAndNormalizesStatusMessages() {
        assertEquals("short message", SyncProtocol.truncateStatus("  short\n\tmessage  "))

        val exact = "a".repeat(SyncProtocol.MAX_STATUS_CHARS)
        assertEquals(exact, SyncProtocol.truncateStatus(exact))

        val tooLong = "b".repeat(SyncProtocol.MAX_STATUS_CHARS + 50)
        val truncated = SyncProtocol.truncateStatus(tooLong)
        assertEquals(SyncProtocol.MAX_STATUS_CHARS, truncated.length)
        assertTrue(truncated.endsWith("..."))

        assertEquals("abc", SyncProtocol.truncateStatus("abcdef", maxChars = 3))
        assertEquals("", SyncProtocol.truncateStatus("abcdef", maxChars = 0))
    }

    @Test
    fun classifiesQuarantinableReportRejections() {
        // Row-level rejections are eligible for quarantine.
        assertTrue(SyncProtocol.isQuarantinableReportRejection(400, """{"error":"invalid payload"}"""))
        assertTrue(SyncProtocol.isQuarantinableReportRejection(422, """{"error":"invalid session"}"""))
        assertTrue(
            SyncProtocol.isQuarantinableReportRejection(
                409,
                """{"error":"report contains past data before the most recently reported point"}"""
            )
        )
        assertTrue(
            SyncProtocol.isQuarantinableReportRejection(
                409,
                """{"error":"report contains future data beyond the 5-minute limit"}"""
            )
        )

        // Request-level 409 conflicts must not quarantine local telemetry rows.
        assertFalse(
            SyncProtocol.isQuarantinableReportRejection(
                409,
                """{"error":"request sequence number repeats or decreases"}"""
            )
        )
        assertFalse(
            SyncProtocol.isQuarantinableReportRejection(
                409,
                """{"error":"report sent_at_ms exceeds 5-minute clock drift limit"}"""
            )
        )
        assertFalse(
            SyncProtocol.isQuarantinableReportRejection(
                409,
                """{"error":"signed timestamp outside allowed clock skew"}"""
            )
        )
        assertFalse(
            SyncProtocol.isQuarantinableReportRejection(
                409,
                """{"error":"replay detected"}"""
            )
        )

        // Auth, rate-limit, and server errors must never quarantine rows.
        for (code in listOf(401, 403, 404, 429, 500, 503)) {
            assertFalse(
                "Expected non-quarantinable for HTTP $code",
                SyncProtocol.isQuarantinableReportRejection(code, """{"error":"failure"}""")
            )
        }

        // Detailed rejection classification for Option A + held-row flow.
        assertEquals(ReportRejectionKind.HOLDABLE, SyncProtocol.classifyReportRejection(400, """{"error":"bad field"}"""))
        assertEquals(ReportRejectionKind.HOLDABLE, SyncProtocol.classifyReportRejection(422, """{"error":"bad field"}"""))
        assertEquals(
            ReportRejectionKind.BACKDATED,
            SyncProtocol.classifyReportRejection(409, """{"error":"report contains past data before the most recently reported point"}""")
        )
        assertEquals(
            ReportRejectionKind.FUTURE,
            SyncProtocol.classifyReportRejection(409, """{"error":"report contains future data beyond the 5-minute limit"}""")
        )
        assertEquals(
            ReportRejectionKind.TRANSIENT,
            SyncProtocol.classifyReportRejection(409, """{"error":"request sequence number repeats or decreases"}""")
        )
    }

    @Test
    fun parsesPingCursor() {
        val parsed = SyncProtocol.parsePingCursor(
            """{"status":"ok","server_time_ms":1760000100000,"last_reported_point_ms":1760000050000}"""
        )
        assertEquals(1760000100000L, parsed.serverTimeMs)
        assertEquals(1760000050000L, parsed.lastReportedPointMs)

        val empty = SyncProtocol.parsePingCursor("not json")
        assertEquals(0L, empty.serverTimeMs)
        assertEquals(0L, empty.lastReportedPointMs)
    }

    @Test
    fun parsesServerReportIntervalMinutes() {
        assertEquals(5, SyncProtocol.parseServerReportIntervalMinutes("""{"status":"accepted","report_interval_minutes":5}"""))
        assertEquals(30, SyncProtocol.parseServerReportIntervalMinutes("""{"status":"ok","report_interval_minutes":30}"""))
        assertEquals(1440, SyncProtocol.parseServerReportIntervalMinutes("""{"report_interval_minutes":1440}"""))
        assertEquals(null, SyncProtocol.parseServerReportIntervalMinutes("""{"status":"accepted"}"""))
        assertEquals(null, SyncProtocol.parseServerReportIntervalMinutes("""{"report_interval_minutes":4}"""))
        assertEquals(null, SyncProtocol.parseServerReportIntervalMinutes("""{"report_interval_minutes":1441}"""))
        assertEquals(null, SyncProtocol.parseServerReportIntervalMinutes("""{"report_interval_minutes":0}"""))
        assertEquals(null, SyncProtocol.parseServerReportIntervalMinutes("not json"))
    }

    @Test
    fun evaluatesNetworkRegainSyncTrigger() {
        val now = 1_700_000_000_000L
        val min = 60_000L

        // Respects cooldown even with pending data.
        assertFalse(SyncProtocol.shouldTriggerNetworkRegainSync(now, now - 30_000L, 5, hasPendingData = true))
        // Triggers past cooldown when pending data exists.
        assertTrue(SyncProtocol.shouldTriggerNetworkRegainSync(now, now - 60_000L, 15, hasPendingData = true))
        // Skips when no pending data and within interval.
        assertFalse(SyncProtocol.shouldTriggerNetworkRegainSync(now, now - 4 * min, 5, hasPendingData = false))
        // Triggers when no pending data but sync interval has elapsed.
        assertTrue(SyncProtocol.shouldTriggerNetworkRegainSync(now, now - 5 * min, 5, hasPendingData = false))
        // Triggers on first sync (lastSyncMs = 0).
        assertTrue(SyncProtocol.shouldTriggerNetworkRegainSync(now, 0L, 15, hasPendingData = false))
    }
}
