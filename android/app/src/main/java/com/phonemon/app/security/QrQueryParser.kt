package com.phonemon.app.security

import java.net.URLDecoder

/**
 * Parses URL-encoded query strings from PhoneMon QR payloads.
 */
internal object QrQueryParser {
    fun parse(query: String): Map<String, String>? {
        val out = mutableMapOf<String, String>()
        for (pair in query.split('&')) {
            if (pair.isEmpty()) continue
            val eq = pair.indexOf('=')
            val key = if (eq >= 0) pair.substring(0, eq) else pair
            val value = if (eq >= 0) pair.substring(eq + 1) else ""
            val decKey = try {
                URLDecoder.decode(key, "UTF-8")
            } catch (_: IllegalArgumentException) {
                // Return null when the query contains malformed percent-encoding.
                return null
            }
            val decVal = try {
                URLDecoder.decode(value, "UTF-8")
            } catch (_: IllegalArgumentException) {
                // Return null when the query contains malformed percent-encoding.
                return null
            }
            out[decKey] = decVal
        }
        return out
    }
}
