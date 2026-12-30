package com.phonemon.app.security

import com.phonemon.app.core.AppSessionRecord
import com.phonemon.app.core.HeartbeatRecord
import com.phonemon.app.core.HotspotSessionRecord
import com.phonemon.app.core.MediaSessionRecord
import com.phonemon.app.core.PipSessionRecord
import java.security.MessageDigest
import java.security.PublicKey

/**
 * Pure cryptographic integrity commitment and verification for local SQLite telemetry tables.
 */
object DatabaseIntegrity {
    sealed class IntegrityResult {
        data class Valid(val seq: Long) : IntegrityResult()
        data class Tampered(val reason: String) : IntegrityResult()
    }

    /**
     * Computes a deterministic SHA-256 digest over all unsynced local records and the seal sequence.
     */
    fun computeStateDigest(
        seq: Long,
        apps: List<AppSessionRecord>,
        pips: List<PipSessionRecord>,
        media: List<MediaSessionRecord>,
        hotspots: List<HotspotSessionRecord>,
        heartbeats: List<HeartbeatRecord>,
        includeMediaMetadata: Boolean = true,
        includeHeartbeatOsVersion: Boolean = true,
        heldRowKeys: List<String> = emptyList()
    ): String {
        val md = MessageDigest.getInstance("SHA-256")
        updateField(md, "db-state-v1")
        updateField(md, seq.toString())

        updateField(md, "apps:${apps.size}")
        for (a in apps.sortedBy { it.id }) {
            updateField(md, a.id)
            updateField(md, a.packageName)
            updateField(md, a.appLabel)
            updateField(md, a.startMs.toString())
            updateField(md, a.endMs.toString())
            updateField(md, a.category)
        }

        updateField(md, "pips:${pips.size}")
        for (p in pips.sortedBy { it.id }) {
            updateField(md, p.id)
            updateField(md, p.pipPackage)
            updateField(md, p.pipAppLabel)
            updateField(md, p.underPackage)
            updateField(md, p.underAppLabel)
            updateField(md, p.startMs.toString())
            updateField(md, p.endMs.toString())
            updateField(md, p.source)
        }

        updateField(md, "media:${media.size}")
        for (m in media.sortedBy { it.id }) {
            updateField(md, m.id)
            updateField(md, m.packageName)
            updateField(md, m.appLabel)
            updateField(md, m.startMs.toString())
            updateField(md, m.endMs.toString())
            updateField(md, m.screenState)
            updateField(md, m.audioOutput)
            if (includeMediaMetadata) {
                updateField(md, m.mediaTitle)
                updateField(md, m.mediaArtist)
            }
        }

        updateField(md, "hotspots:${hotspots.size}")
        for (h in hotspots.sortedBy { it.id }) {
            updateField(md, h.id)
            updateField(md, h.startMs.toString())
            updateField(md, h.endMs.toString())
            updateField(md, h.source)
        }

        updateField(md, "heartbeats:${heartbeats.size}")
        for (hb in heartbeats.sortedBy { it.timestampMs }) {
            updateField(md, hb.timestampMs.toString())
            updateField(md, if (hb.usageAccessGranted) "1" else "0")
            updateField(md, if (hb.notificationAccessGranted) "1" else "0")
            updateField(md, if (hb.accessibilityEnabled) "1" else "0")
            updateField(md, if (hb.batteryOptIgnored) "1" else "0")
            updateField(md, hb.appVersion)
            updateField(md, hb.androidSdk.toString())
            updateField(md, hb.deviceModel)
            updateField(md, hb.reportIntervalMinutes.toString())
            updateField(md, hb.source)
            if (includeHeartbeatOsVersion) {
                updateField(md, hb.osVersion)
            }
        }

        if (heldRowKeys.isNotEmpty()) {
            updateField(md, "held:${heldRowKeys.size}")
            for (k in heldRowKeys.sorted()) {
                updateField(md, k)
            }
        }

        return md.digest().joinToString("") { "%02x".format(it) }
    }

    fun canonicalSealPayload(seq: Long, stateDigestHex: String): ByteArray {
        return "db-v1\n$seq\n${stateDigestHex.lowercase()}".toByteArray(Charsets.UTF_8)
    }

    fun verifySeal(
        sealedSeq: Long,
        expectedMinSeq: Long,
        sealedDigestHex: String,
        actualDigestHex: String,
        signatureDer: ByteArray,
        publicKey: PublicKey?,
        expectedKeyFingerprint: String = ""
    ): IntegrityResult {
        if (sealedSeq <= 0L) {
            return IntegrityResult.Tampered("The database seal sequence is invalid.")
        }
        if (sealedSeq < expectedMinSeq) {
            return IntegrityResult.Tampered("The verifier detected a database rollback (seq=$sealedSeq < expected=$expectedMinSeq).")
        }
        if (!sealedDigestHex.equals(actualDigestHex, ignoreCase = true)) {
            return IntegrityResult.Tampered("Local database rows do not match the hardware-signed digest.")
        }
        if (publicKey == null) {
            return IntegrityResult.Tampered("Android Keystore does not contain the database signing key.")
        }
        if (expectedKeyFingerprint.isNotEmpty() &&
            !RequestSigner.keyFingerprint(publicKey.encoded).equals(expectedKeyFingerprint, ignoreCase = true)
        ) {
            return IntegrityResult.Tampered("The database signing key fingerprint does not match the seal.")
        }
        val payload = canonicalSealPayload(sealedSeq, actualDigestHex)
        val ok = try {
            RequestSigner.verifyEcdsaSha256(publicKey, payload, signatureDer)
        } catch (_: Exception) {
            // Treat signature verification errors as a tampered seal.
            false
        }
        if (!ok) {
            return IntegrityResult.Tampered("The hardware signature on the database seal is invalid.")
        }
        return IntegrityResult.Valid(sealedSeq)
    }

    private fun updateField(md: MessageDigest, value: String) {
        val bytes = value.toByteArray(Charsets.UTF_8)
        md.update(bytes.size.toString().toByteArray(Charsets.US_ASCII))
        md.update(':'.code.toByte())
        md.update(bytes)
        md.update('\n'.code.toByte())
    }
}
