package com.phonemon.app.sync

import org.json.JSONException
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.io.InputStream

/**
 * Classifies sync results for WorkManager retry policy.
 */
enum class SyncOutcomeKind {
    SUCCESS,
    TRANSIENT_FAILURE,
    PERMANENT_FAILURE
}

/**
 * Classifies rejected /report responses for hold, timestamp-filter, or transient retry.
 */
enum class ReportRejectionKind {
    TRANSIENT,
    HOLDABLE,
    BACKDATED,
    FUTURE,
    OTHER_409
}

/**
 * Provides pure protocol helpers for server ack parsing, bounded reads, and retry classification.
 */
object SyncProtocol {
    const val MAX_RESPONSE_BYTES = 4096
    const val MAX_STATUS_CHARS = 256

    data class PingCursor(
        val serverTimeMs: Long = 0L,
        val lastReportedPointMs: Long = 0L
    )

    data class AckResult(
        val accepted: Boolean,
        val status: String,
        val errorMessage: String? = null
    )

    data class ReportResponseEvaluation(
        val kind: SyncOutcomeKind,
        val message: String
    )

    fun readBoundedUtf8(stream: InputStream?, maxBytes: Int = MAX_RESPONSE_BYTES): String {
        if (stream == null || maxBytes <= 0) return ""
        val out = ByteArrayOutputStream()
        val buffer = ByteArray(minOf(1024, maxBytes))
        var remaining = maxBytes
        while (remaining > 0) {
            val read = stream.read(buffer, 0, minOf(buffer.size, remaining))
            if (read <= 0) break
            out.write(buffer, 0, read)
            remaining -= read
        }
        return out.toString(Charsets.UTF_8.name())
    }

    fun parseReportAck(body: String): AckResult {
        val trimmed = body.trim()
        if (trimmed.isEmpty()) {
            return AckResult(false, "", "Server returned an empty response.")
        }
        return try {
            val json = JSONObject(trimmed)
            val status = json.optString("status", "")
            if (status == "accepted" || status == "duplicate") {
                AckResult(true, status)
            } else {
                val label = truncateStatus(status.ifEmpty { "missing" })
                AckResult(false, status, "Server returned unexpected status: $label.")
            }
        } catch (_: JSONException) {
            // Report malformed JSON as an invalid server response.
            AckResult(false, "", "Server returned invalid JSON.")
        }
    }

    fun classifyHttpStatus(code: Int): SyncOutcomeKind {
        return when {
            code in 200..299 -> SyncOutcomeKind.SUCCESS
            code == 408 || code == 429 || code in 500..599 -> SyncOutcomeKind.TRANSIENT_FAILURE
            else -> SyncOutcomeKind.PERMANENT_FAILURE
        }
    }

    fun evaluateReportResponse(httpCode: Int, body: String): ReportResponseEvaluation {
        val httpKind = classifyHttpStatus(httpCode)
        if (httpKind != SyncOutcomeKind.SUCCESS) {
            val snippet = truncateStatus(body)
            val detail = if (snippet.isEmpty()) "HTTP $httpCode" else "HTTP $httpCode: $snippet"
            return ReportResponseEvaluation(httpKind, truncateStatus("Upload failed ($detail)."))
        }
        val ack = parseReportAck(body)
        if (!ack.accepted) {
            return ReportResponseEvaluation(
                SyncOutcomeKind.TRANSIENT_FAILURE,
                truncateStatus(ack.errorMessage ?: "Server rejected the report batch.")
            )
        }
        return ReportResponseEvaluation(SyncOutcomeKind.SUCCESS, "Accepted (${ack.status}).")
    }

    /**
     * Classifies a non-2xx /report response into transient, holdable (400/422), or row-level 409 conflict.
     */
    fun classifyReportRejection(httpCode: Int, body: String): ReportRejectionKind {
        return when (httpCode) {
            400, 422 -> ReportRejectionKind.HOLDABLE
            409 -> {
                val lower = body.lowercase()
                when {
                    lower.contains("sequence") ||
                        lower.contains("replay") ||
                        lower.contains("clock drift") ||
                        lower.contains("clock skew") ||
                        lower.contains("sent_at_ms") -> ReportRejectionKind.TRANSIENT
                    lower.contains("past data") ||
                        lower.contains("older than") ||
                        lower.contains("backdated") -> ReportRejectionKind.BACKDATED
                    lower.contains("future") -> ReportRejectionKind.FUTURE
                    else -> ReportRejectionKind.OTHER_409
                }
            }
            else -> ReportRejectionKind.TRANSIENT
        }
    }

    /**
     * Reports whether a rejected /report response indicates bad batch rows that can be quarantined.
     * Excludes request-level 409 conflicts such as sequence replays or clock drift.
     */
    fun isQuarantinableReportRejection(httpCode: Int, body: String): Boolean {
        return classifyReportRejection(httpCode, body) != ReportRejectionKind.TRANSIENT
    }

    /**
     * Extracts server_time_ms and last_reported_point_ms from a GET /ingest/v1/ping JSON body.
     */
    fun parsePingCursor(body: String): PingCursor {
        val trimmed = body.trim()
        if (trimmed.isEmpty()) return PingCursor()
        return try {
            val json = JSONObject(trimmed)
            val serverTime = json.optLong("server_time_ms", 0L).coerceAtLeast(0L)
            val cursor = json.optLong("last_reported_point_ms", 0L).coerceAtLeast(0L)
            PingCursor(serverTimeMs = serverTime, lastReportedPointMs = cursor)
        } catch (_: JSONException) {
            // Return an empty cursor when the ping body is not valid JSON.
            PingCursor()
        }
    }

    fun truncateStatus(message: String, maxChars: Int = MAX_STATUS_CHARS): String {
        if (maxChars <= 0) return ""
        val singleLine = message.replace(Regex("\\s+"), " ").trim()
        if (singleLine.length <= maxChars) return singleLine
        if (maxChars <= 3) return singleLine.take(maxChars)
        return singleLine.take(maxChars - 3) + "..."
    }

    /**
     * Extracts a valid server-configured report interval in minutes from a JSON response body.
     * Returns null when the field is absent, malformed, or outside the Android bounds (5 to 1440).
     */
    fun parseServerReportIntervalMinutes(body: String): Int? {
        val trimmed = body.trim()
        if (trimmed.isEmpty()) return null
        return try {
            val json = JSONObject(trimmed)
            if (!json.has("report_interval_minutes") || json.isNull("report_interval_minutes")) {
                return null
            }
            val parsed = json.optInt("report_interval_minutes", -1)
            if (parsed in com.phonemon.app.storage.ConfigValidator.MIN_REPORT_INTERVAL_MIN..com.phonemon.app.storage.ConfigValidator.MAX_REPORT_INTERVAL_MIN) {
                parsed
            } else {
                null
            }
        } catch (_: JSONException) {
            // Ignore non-JSON response bodies and keep the current report interval.
            null
        }
    }

    /**
     * Reports whether regaining an allowed network should enqueue an immediate sync.
     */
    fun shouldTriggerNetworkRegainSync(
        nowMs: Long,
        lastSyncMs: Long,
        intervalMinutes: Int,
        hasPendingData: Boolean,
        minCooldownMs: Long = 60_000L
    ): Boolean {
        if (nowMs <= 0L) return false
        val sinceLastSync = if (lastSyncMs > 0L) nowMs - lastSyncMs else Long.MAX_VALUE
        if (sinceLastSync in 0L until minCooldownMs) {
            return false
        }
        if (hasPendingData) {
            return true
        }
        val safeIntervalMin = intervalMinutes.coerceIn(
            com.phonemon.app.storage.ConfigValidator.MIN_REPORT_INTERVAL_MIN,
            com.phonemon.app.storage.ConfigValidator.MAX_REPORT_INTERVAL_MIN
        )
        val intervalMs = safeIntervalMin.toLong() * 60_000L
        return sinceLastSync >= intervalMs
    }
}
