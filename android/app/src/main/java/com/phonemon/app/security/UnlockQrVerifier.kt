package com.phonemon.app.security

import java.net.URLDecoder
import java.security.PublicKey

/**
 * Parses and cryptographically verifies time-limited settings-unlock QR codes from the server.
 * Enforces a 3-minute window from generation and single-use nonce replay protection.
 */
object UnlockQrVerifier {
    const val MAX_UNLOCK_WINDOW_MS = 3L * 60L * 1000L
    const val MAX_FUTURE_SKEW_MS = 30L * 1000L

    data class ParsedUnlockQr(
        val issuedAtMs: Long,
        val nonce: String,
        val signatureDer: ByteArray,
        val deviceId: String
    )

    sealed class VerifyResult {
        data class Valid(
            val nonce: String,
            val issuedAtMs: Long,
            val deviceId: String
        ) : VerifyResult()

        data class Rejected(val reason: String) : VerifyResult()
    }

    fun canonicalUnlockPayload(deviceId: String, issuedAtMs: Long, nonce: String): ByteArray {
        val text = "unlock-v1\n${deviceId.trim()}\n$issuedAtMs\n${nonce.trim()}"
        return text.toByteArray(Charsets.UTF_8)
    }

    /**
     * Computes a monotonic verification timestamp from the wall clock and stored high-water mark.
     */
    fun effectiveNowMs(wallNowMs: Long, highWaterMs: Long): Long {
        return maxOf(wallNowMs.coerceAtLeast(0L), highWaterMs.coerceAtLeast(0L))
    }

    /**
     * Prunes used nonces older than the retention window relative to the monotonic clock.
     */
    fun pruneUsedNonces(
        nonces: Map<String, Long>,
        effectiveNowMs: Long,
        retentionMs: Long
    ): Map<String, Long> {
        val cutoff = effectiveNowMs - retentionMs
        return nonces.filterValues { issuedAtMs -> issuedAtMs >= cutoff }
    }

    fun parse(raw: String): ParsedUnlockQr? {
        val trimmed = raw.trim()
        if (!trimmed.startsWith("phonemon://unlock", ignoreCase = true)) {
            return null
        }
        val queryIdx = trimmed.indexOf('?')
        if (queryIdx < 0 || queryIdx == trimmed.length - 1) return null
        val params = parseQuery(trimmed.substring(queryIdx + 1)) ?: return null

        val tsRaw = params["ts"]?.trim().orEmpty()
        val issuedAtMs = tsRaw.toLongOrNull() ?: return null
        if (issuedAtMs <= 0L) return null

        val nonce = params["nonce"]?.trim().orEmpty()
        if (nonce.length < 8 || nonce.length > 128) return null

        val sigRaw = params["sig"]?.trim().orEmpty()
        if (sigRaw.isEmpty()) return null
        val sigDer = try {
            RequestSigner.decodeBase64Url(sigRaw)
        } catch (_: Exception) {
            return null
        }
        if (sigDer.isEmpty() || sigDer.size > 256) return null

        val deviceId = params["device_id"]?.trim().orEmpty()
        return ParsedUnlockQr(
            issuedAtMs = issuedAtMs,
            nonce = nonce,
            signatureDer = sigDer,
            deviceId = deviceId
        )
    }

    fun verify(
        rawQr: String,
        expectedDeviceId: String,
        unlockPublicKeySpkiB64: String,
        nowMs: Long,
        isNonceUsed: (String) -> Boolean
    ): VerifyResult {
        val parsed = parse(rawQr)
            ?: return VerifyResult.Rejected("This QR code is not a valid PhoneMon unlock code.")

        if (parsed.deviceId.isNotEmpty() && parsed.deviceId != expectedDeviceId.trim()) {
            return VerifyResult.Rejected("This unlock QR code applies to a different device (${parsed.deviceId}).")
        }

        val ageMs = nowMs - parsed.issuedAtMs
        if (ageMs > MAX_UNLOCK_WINDOW_MS) {
            return VerifyResult.Rejected("The unlock QR code expired. The 3-minute window ended.")
        }
        if (parsed.issuedAtMs - nowMs > MAX_FUTURE_SKEW_MS) {
            return VerifyResult.Rejected("The timestamp in the unlock QR code is too far in the future.")
        }

        if (isNonceUsed(parsed.nonce)) {
            return VerifyResult.Rejected("This device already used the unlock QR code.")
        }

        if (unlockPublicKeySpkiB64.isBlank()) {
            return VerifyResult.Rejected("This device does not have the server unlock key. Tap Sync Now first.")
        }

        val publicKey: PublicKey = try {
            val spki = RequestSigner.decodeBase64(unlockPublicKeySpkiB64)
            RequestSigner.parseEcPublicKeySpki(spki)
        } catch (_: Exception) {
            return VerifyResult.Rejected("The stored unlock key from the server is invalid.")
        }

        val payload = canonicalUnlockPayload(parsed.deviceId, parsed.issuedAtMs, parsed.nonce)
        val sigOk = try {
            RequestSigner.verifyEcdsaSha256(publicKey, payload, parsed.signatureDer)
        } catch (_: Exception) {
            false
        }
        if (!sigOk) {
            return VerifyResult.Rejected("The signature on the unlock QR code is invalid.")
        }

        return VerifyResult.Valid(
            nonce = parsed.nonce,
            issuedAtMs = parsed.issuedAtMs,
            deviceId = parsed.deviceId
        )
    }

    private fun parseQuery(query: String): Map<String, String>? {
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
