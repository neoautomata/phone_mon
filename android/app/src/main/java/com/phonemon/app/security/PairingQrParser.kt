package com.phonemon.app.security

/**
 * Parses pairing QR code contents (phonemon://pair?token=...&url=...&device_id=...&label=...&interval=...&wifi=...
 * or a plain manual token).
 */
object PairingQrParser {
    data class ParsedQr(
        val token: String,
        val ingestUrl: String? = null,
        val deviceId: String? = null,
        val deviceLabel: String? = null,
        val reportIntervalMinutes: Int? = null,
        val wifiOnly: Boolean? = null
    )

    fun parse(raw: String): ParsedQr? {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return null

        if (trimmed.startsWith("phonemon://pair", ignoreCase = true)) {
            val queryIdx = trimmed.indexOf('?')
            if (queryIdx < 0 || queryIdx == trimmed.length - 1) return null
            val params = QrQueryParser.parse(trimmed.substring(queryIdx + 1)) ?: return null
            val token = params["token"]?.trim().orEmpty()
            if (token.isEmpty()) return null
            val ingestUrl = (params["url"] ?: params["ingest_url"])?.trim()?.takeIf { it.isNotEmpty() }
            val deviceId = params["device_id"]?.trim()?.takeIf { it.isNotEmpty() }
            val deviceLabel = (params["label"] ?: params["device_label"])?.trim()?.takeIf { it.isNotEmpty() }
            val interval = (params["interval"] ?: params["report_interval_minutes"])?.trim()?.toIntOrNull()
            val wifiOnly = parseBool(params["wifi"] ?: params["wifi_only"])
            return ParsedQr(
                token = token,
                ingestUrl = ingestUrl,
                deviceId = deviceId,
                deviceLabel = deviceLabel,
                reportIntervalMinutes = interval,
                wifiOnly = wifiOnly
            )
        }

        // Reject unrelated URLs while allowing a plain pasted/scanned pairing token.
        if (trimmed.contains("://") || trimmed.contains(' ') || trimmed.contains('\n')) {
            return null
        }
        return ParsedQr(token = trimmed)
    }

    private fun parseBool(raw: String?): Boolean? {
        val v = raw?.trim()?.lowercase() ?: return null
        return when (v) {
            "1", "true", "yes" -> true
            "0", "false", "no" -> false
            else -> null
        }
    }
}
