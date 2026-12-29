package com.phonemon.app.security

import com.phonemon.app.core.AppSessionRecord
import com.phonemon.app.core.HeartbeatRecord
import com.phonemon.app.core.HotspotSessionRecord
import com.phonemon.app.core.MediaSessionRecord
import com.phonemon.app.core.PipSessionRecord
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.security.KeyPairGenerator
import java.security.spec.ECGenParameterSpec

class DatabaseIntegrityTest {
    private fun generateKeyPair() = KeyPairGenerator.getInstance("EC").apply {
        initialize(ECGenParameterSpec("secp256r1"))
    }.generateKeyPair()

    @Test
    fun verifiesValidSealAndDetectsRowTamperingAndRollback() {
        val kp = generateKeyPair()
        val apps = listOf(
            AppSessionRecord("a1", "com.whatsapp", "WhatsApp", 1000L, 61_000L, "foreground")
        )
        val heartbeats = listOf(
            HeartbeatRecord(
                timestampMs = 62_000L,
                usageAccessGranted = true,
                notificationAccessGranted = true,
                accessibilityEnabled = true,
                batteryOptIgnored = true,
                appVersion = "1.0.0",
                androidSdk = 35,
                deviceModel = "Pixel"
            )
        )

        val seq = 5L
        val digest = DatabaseIntegrity.computeStateDigest(seq, apps, emptyList(), emptyList(), emptyList(), heartbeats)
        val sig = RequestSigner.signEcdsaSha256(kp.private, DatabaseIntegrity.canonicalSealPayload(seq, digest))

        val valid = DatabaseIntegrity.verifySeal(
            sealedSeq = seq,
            expectedMinSeq = 5L,
            sealedDigestHex = digest,
            actualDigestHex = digest,
            signatureDer = sig,
            publicKey = kp.public
        )
        assertTrue(valid is DatabaseIntegrity.IntegrityResult.Valid)

        // Modified row changes actual digest -> Tampered.
        val tamperedApps = listOf(
            AppSessionRecord("a1", "com.whatsapp", "WhatsApp", 1000L, 2_000L, "foreground")
        )
        val tamperedDigest = DatabaseIntegrity.computeStateDigest(seq, tamperedApps, emptyList(), emptyList(), emptyList(), heartbeats)
        val modified = DatabaseIntegrity.verifySeal(
            sealedSeq = seq,
            expectedMinSeq = 5L,
            sealedDigestHex = digest,
            actualDigestHex = tamperedDigest,
            signatureDer = sig,
            publicKey = kp.public
        )
        assertTrue(modified is DatabaseIntegrity.IntegrityResult.Tampered)

        // Rollback to an older sealed sequence -> Tampered.
        val rollback = DatabaseIntegrity.verifySeal(
            sealedSeq = seq,
            expectedMinSeq = 6L,
            sealedDigestHex = digest,
            actualDigestHex = digest,
            signatureDer = sig,
            publicKey = kp.public
        )
        assertTrue(rollback is DatabaseIntegrity.IntegrityResult.Tampered)

        // Wrong public key / forged signature -> Tampered.
        val otherKp = generateKeyPair()
        val wrongKey = DatabaseIntegrity.verifySeal(
            sealedSeq = seq,
            expectedMinSeq = 5L,
            sealedDigestHex = digest,
            actualDigestHex = digest,
            signatureDer = sig,
            publicKey = otherKp.public
        )
        assertTrue(wrongKey is DatabaseIntegrity.IntegrityResult.Tampered)

        // Flipping a row to held (synced=2) without resealing -> digest changes -> Tampered.
        val heldDigest = DatabaseIntegrity.computeStateDigest(
            seq = seq,
            apps = apps,
            pips = emptyList(),
            media = emptyList(),
            hotspots = emptyList(),
            heartbeats = heartbeats,
            heldRowKeys = listOf("app_sessions:a1")
        )
        val heldTampered = DatabaseIntegrity.verifySeal(
            sealedSeq = seq,
            expectedMinSeq = 5L,
            sealedDigestHex = digest,
            actualDigestHex = heldDigest,
            signatureDer = sig,
            publicKey = kp.public
        )
        assertTrue(heldTampered is DatabaseIntegrity.IntegrityResult.Tampered)
    }

    @Test
    fun computeStateDigestSupportsLegacyV5ModeWithoutMediaMetadata() {
        val mediaWithMeta = listOf(
            MediaSessionRecord(
                id = "m1",
                packageName = "com.spotify.music",
                appLabel = "Spotify",
                startMs = 1_000L,
                endMs = 61_000L,
                screenState = "locked",
                audioOutput = "earphones_bt",
                mediaTitle = "Track One",
                mediaArtist = "Artist A"
            )
        )
        val mediaWithoutMeta = listOf(
            mediaWithMeta[0].copy(mediaTitle = "", mediaArtist = "")
        )

        val v5DigestA = DatabaseIntegrity.computeStateDigest(
            seq = 1L,
            apps = emptyList(),
            pips = emptyList(),
            media = mediaWithMeta,
            hotspots = emptyList(),
            heartbeats = emptyList(),
            includeMediaMetadata = false
        )
        val v5DigestB = DatabaseIntegrity.computeStateDigest(
            seq = 1L,
            apps = emptyList(),
            pips = emptyList(),
            media = mediaWithoutMeta,
            hotspots = emptyList(),
            heartbeats = emptyList(),
            includeMediaMetadata = false
        )
        assertEquals(v5DigestA, v5DigestB)

        val v6DigestWithMeta = DatabaseIntegrity.computeStateDigest(
            seq = 1L,
            apps = emptyList(),
            pips = emptyList(),
            media = mediaWithMeta,
            hotspots = emptyList(),
            heartbeats = emptyList()
        )
        val v6DigestWithoutMeta = DatabaseIntegrity.computeStateDigest(
            seq = 1L,
            apps = emptyList(),
            pips = emptyList(),
            media = mediaWithoutMeta,
            hotspots = emptyList(),
            heartbeats = emptyList()
        )
        assertNotEquals(v6DigestWithMeta, v6DigestWithoutMeta)
        assertNotEquals(v5DigestA, v6DigestWithoutMeta)
    }

    @Test
    fun computeStateDigestSupportsLegacyV6ModeWithoutHeartbeatOsVersion() {
        val hbWithOs = listOf(
            HeartbeatRecord(
                timestampMs = 62_000L,
                usageAccessGranted = true,
                notificationAccessGranted = true,
                accessibilityEnabled = true,
                batteryOptIgnored = true,
                appVersion = "1.0.0",
                androidSdk = 35,
                deviceModel = "Pixel",
                osVersion = "Android 15"
            )
        )
        val hbWithoutOs = listOf(hbWithOs[0].copy(osVersion = ""))

        val v6DigestA = DatabaseIntegrity.computeStateDigest(
            seq = 2L,
            apps = emptyList(),
            pips = emptyList(),
            media = emptyList(),
            hotspots = emptyList(),
            heartbeats = hbWithOs,
            includeMediaMetadata = true,
            includeHeartbeatOsVersion = false
        )
        val v6DigestB = DatabaseIntegrity.computeStateDigest(
            seq = 2L,
            apps = emptyList(),
            pips = emptyList(),
            media = emptyList(),
            hotspots = emptyList(),
            heartbeats = hbWithoutOs,
            includeMediaMetadata = true,
            includeHeartbeatOsVersion = false
        )
        assertEquals(v6DigestA, v6DigestB)

        val v7DigestWithOs = DatabaseIntegrity.computeStateDigest(
            seq = 2L,
            apps = emptyList(),
            pips = emptyList(),
            media = emptyList(),
            hotspots = emptyList(),
            heartbeats = hbWithOs
        )
        val v7DigestTamperedOs = DatabaseIntegrity.computeStateDigest(
            seq = 2L,
            apps = emptyList(),
            pips = emptyList(),
            media = emptyList(),
            hotspots = emptyList(),
            heartbeats = listOf(hbWithOs[0].copy(osVersion = "Android 14"))
        )
        assertNotEquals(v7DigestWithOs, v7DigestTamperedOs)
        assertNotEquals(v6DigestA, v7DigestWithOs)
    }

    @Test
    fun rejectsInvalidSequenceNullKeyInvalidDerAndFingerprintMismatch() {
        val kp = generateKeyPair()
        val seq = 3L
        val digest = DatabaseIntegrity.computeStateDigest(seq, emptyList(), emptyList(), emptyList(), emptyList(), emptyList())
        val sig = RequestSigner.signEcdsaSha256(kp.private, DatabaseIntegrity.canonicalSealPayload(seq, digest))
        val fp = RequestSigner.keyFingerprint(kp.public.encoded)

        val validWithFp = DatabaseIntegrity.verifySeal(
            sealedSeq = seq,
            expectedMinSeq = seq,
            sealedDigestHex = digest,
            actualDigestHex = digest,
            signatureDer = sig,
            publicKey = kp.public,
            expectedKeyFingerprint = fp
        )
        assertTrue(validWithFp is DatabaseIntegrity.IntegrityResult.Valid)

        for (badSeq in listOf(0L, -1L)) {
            val res = DatabaseIntegrity.verifySeal(
                sealedSeq = badSeq,
                expectedMinSeq = 0L,
                sealedDigestHex = digest,
                actualDigestHex = digest,
                signatureDer = sig,
                publicKey = kp.public
            )
            assertTrue("Expected Tampered for seq=$badSeq", res is DatabaseIntegrity.IntegrityResult.Tampered)
        }

        val nullKey = DatabaseIntegrity.verifySeal(
            sealedSeq = seq,
            expectedMinSeq = seq,
            sealedDigestHex = digest,
            actualDigestHex = digest,
            signatureDer = sig,
            publicKey = null
        )
        assertTrue(nullKey is DatabaseIntegrity.IntegrityResult.Tampered)

        val badDer = DatabaseIntegrity.verifySeal(
            sealedSeq = seq,
            expectedMinSeq = seq,
            sealedDigestHex = digest,
            actualDigestHex = digest,
            signatureDer = byteArrayOf(0x01, 0x02, 0x03),
            publicKey = kp.public
        )
        assertTrue(badDer is DatabaseIntegrity.IntegrityResult.Tampered)

        val wrongFp = DatabaseIntegrity.verifySeal(
            sealedSeq = seq,
            expectedMinSeq = seq,
            sealedDigestHex = digest,
            actualDigestHex = digest,
            signatureDer = sig,
            publicKey = kp.public,
            expectedKeyFingerprint = "0000000000000000"
        )
        assertTrue(wrongFp is DatabaseIntegrity.IntegrityResult.Tampered)
    }

    @Test
    fun detectsTamperingAcrossPipHotspotMediaMetadataAndHeartbeatPermissions() {
        val pip = PipSessionRecord("p1", "com.youtube", "YouTube", "com.whatsapp", "WhatsApp", 1_000L, 5_000L, "accessibility")
        val hotspot = HotspotSessionRecord("h1", 1_000L, 10_000L, "broadcast")
        val media = MediaSessionRecord("m1", "com.spotify", "Spotify", 1_000L, 20_000L, "locked", "earphones_bt", "Song A", "Artist A")
        val hb = HeartbeatRecord(
            timestampMs = 30_000L,
            usageAccessGranted = true,
            notificationAccessGranted = true,
            accessibilityEnabled = true,
            batteryOptIgnored = true,
            appVersion = "1.0.0",
            androidSdk = 35,
            deviceModel = "Pixel"
        )

        val baseDigest = DatabaseIntegrity.computeStateDigest(1L, emptyList(), listOf(pip), listOf(media), listOf(hotspot), listOf(hb))

        val pipTampered = DatabaseIntegrity.computeStateDigest(
            1L, emptyList(), listOf(pip.copy(underPackage = "com.chrome")), listOf(media), listOf(hotspot), listOf(hb)
        )
        assertNotEquals(baseDigest, pipTampered)

        val hotspotTampered = DatabaseIntegrity.computeStateDigest(
            1L, emptyList(), listOf(pip), listOf(media), listOf(hotspot.copy(endMs = 11_000L)), listOf(hb)
        )
        assertNotEquals(baseDigest, hotspotTampered)

        val titleTampered = DatabaseIntegrity.computeStateDigest(
            1L, emptyList(), listOf(pip), listOf(media.copy(mediaTitle = "Song B")), listOf(hotspot), listOf(hb)
        )
        assertNotEquals(baseDigest, titleTampered)

        val artistTampered = DatabaseIntegrity.computeStateDigest(
            1L, emptyList(), listOf(pip), listOf(media.copy(mediaArtist = "Artist B")), listOf(hotspot), listOf(hb)
        )
        assertNotEquals(baseDigest, artistTampered)

        for (tamperedHb in listOf(
            hb.copy(usageAccessGranted = false),
            hb.copy(notificationAccessGranted = false),
            hb.copy(accessibilityEnabled = false),
            hb.copy(batteryOptIgnored = false)
        )) {
            val hbTampered = DatabaseIntegrity.computeStateDigest(
                1L, emptyList(), listOf(pip), listOf(media), listOf(hotspot), listOf(tamperedHb)
            )
            assertNotEquals(baseDigest, hbTampered)
        }
    }
}
