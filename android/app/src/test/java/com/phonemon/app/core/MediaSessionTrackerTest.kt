package com.phonemon.app.core

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class MediaSessionTrackerTest {
    private val t0 = 1_700_000_000_000L
    private val hourMs = 60 * 60 * 1000L

    @Test
    fun splitsPlaybackAcrossScreenLockAndEarphoneRouting() {
        val tracker = MediaSessionTracker { pkg ->
            if (pkg == "com.spotify.music") "Spotify" else pkg
        }

        // Start Spotify with screen unlocked on speaker.
        tracker.onScreenStateChanged(isLocked = false, nowMs = t0)
        tracker.onAudioOutputChanged("speaker", nowMs = t0)
        assertTrue(tracker.onActivePlayingPackagesChanged(setOf("com.spotify.music"), t0).isEmpty())

        // Connect Bluetooth earphones after 60s.
        val afterBt = tracker.onAudioOutputChanged("earphones_bt", t0 + 60_000)
        assertEquals(1, afterBt.size)
        assertEquals("screen_on", afterBt[0].screenState)
        assertEquals("speaker", afterBt[0].audioOutput)
        assertEquals(60_000L, afterBt[0].endMs - afterBt[0].startMs)

        // Lock phone after another 30s.
        val afterLock = tracker.onScreenStateChanged(isLocked = true, t0 + 90_000)
        assertEquals(1, afterLock.size)
        assertEquals("screen_on", afterLock[0].screenState)
        assertEquals("earphones_bt", afterLock[0].audioOutput)
        assertEquals(30_000L, afterLock[0].endMs - afterLock[0].startMs)

        // Stop playback after 15 minutes of locked listening.
        val afterStop = tracker.onActivePlayingPackagesChanged(emptySet(), t0 + 990_000)
        assertEquals(1, afterStop.size)
        assertEquals("locked", afterStop[0].screenState)
        assertEquals("earphones_bt", afterStop[0].audioOutput)
        assertEquals("Spotify", afterStop[0].appLabel)
        assertEquals(900_000L, afterStop[0].endMs - afterStop[0].startMs)
    }

    @Test
    fun flushOpenSessionsAdvancesStartWithoutLossOrDoubleCount() {
        val tracker = MediaSessionTracker()
        tracker.onScreenStateChanged(isLocked = true, nowMs = t0)
        tracker.onAudioOutputChanged("earphones_wired", nowMs = t0)
        tracker.onActivePlayingPackagesChanged(setOf("com.spotify.music"), t0)

        // Sub-second flush emits nothing and retains original startMs.
        assertTrue(tracker.flushOpenSessions(t0 + 400L).isEmpty())

        val flush1 = tracker.flushOpenSessions(t0 + 30_000L)
        assertEquals(1, flush1.size)
        assertEquals(t0, flush1[0].startMs)
        assertEquals(t0 + 30_000L, flush1[0].endMs)

        val flush2 = tracker.flushOpenSessions(t0 + 90_000L)
        assertEquals(1, flush2.size)
        assertEquals(t0 + 30_000L, flush2[0].startMs)
        assertEquals(t0 + 90_000L, flush2[0].endMs)

        val stopped = tracker.stopAll(t0 + 120_000L)
        assertEquals(1, stopped.size)
        assertEquals(t0 + 90_000L, stopped[0].startMs)
        assertEquals(t0 + 120_000L, stopped[0].endMs)

        // Subsequent stopAll emits nothing because active sessions were cleared.
        assertTrue(tracker.stopAll(t0 + 180_000L).isEmpty())
    }

    @Test
    fun splitsLongMediaSessionsExceeding23Hours() {
        val tracker = MediaSessionTracker()
        tracker.onActivePlayingPackagesChanged(setOf("com.podcast.app"), t0)

        val chunks = tracker.flushOpenSessions(t0 + 25 * hourMs)
        assertEquals(2, chunks.size)
        assertEquals(23 * hourMs, chunks[0].endMs - chunks[0].startMs)
        assertEquals(2 * hourMs, chunks[1].endMs - chunks[1].startMs)
        assertEquals(chunks[0].endMs, chunks[1].startMs)
        assertNotEquals(chunks[0].id, chunks[1].id)

        val stopped = tracker.stopAll(t0 + 26 * hourMs)
        assertEquals(1, stopped.size)
        assertEquals(t0 + 25 * hourMs, stopped[0].startMs)
        assertEquals(t0 + 26 * hourMs, stopped[0].endMs)
    }

    @Test
    fun normalizesAudioOutputValues() {
        val cases = mapOf(
            "earphones_bt" to "earphones_bt",
            "earphones_wired" to "earphones_wired",
            "speaker" to "speaker",
            "other" to "other",
            "hdmi" to "other",
            "" to "other"
        )
        for ((input, expected) in cases) {
            assertEquals(expected, MediaSessionTracker.normalizeAudioOutput(input))
        }
    }

    @Test
    fun tracksConcurrentMultiAppPlayback() {
        val tracker = MediaSessionTracker()
        assertTrue(
            tracker.onActivePlayingPackagesChanged(setOf("com.spotify.music", "com.podcast.app"), t0).isEmpty()
        )

        // Stop Spotify while the podcast app continues.
        val onStopOne = tracker.onActivePlayingPackagesChanged(setOf("com.podcast.app"), t0 + 30_000L)
        assertEquals(1, onStopOne.size)
        assertEquals("com.spotify.music", onStopOne[0].packageName)
        assertEquals(30_000L, onStopOne[0].endMs - onStopOne[0].startMs)

        // Add a second app and split both on screen lock.
        assertTrue(
            tracker.onActivePlayingPackagesChanged(setOf("com.podcast.app", "com.youtube.music"), t0 + 40_000L)
                .isEmpty()
        )
        val onLock = tracker.onScreenStateChanged(isLocked = true, nowMs = t0 + 70_000L)
        assertEquals(2, onLock.size)
        val byPkg = onLock.associateBy { it.packageName }
        assertEquals(70_000L, byPkg["com.podcast.app"]!!.endMs - byPkg["com.podcast.app"]!!.startMs)
        assertEquals(30_000L, byPkg["com.youtube.music"]!!.endMs - byPkg["com.youtube.music"]!!.startMs)
    }

    @Test
    fun ignoresBlankPackageNames() {
        val tracker = MediaSessionTracker()
        assertTrue(tracker.onActivePlayingPackagesChanged(setOf("", "   ", "com.spotify.music"), t0).isEmpty())

        val stopped = tracker.stopAll(t0 + 20_000L)
        assertEquals(1, stopped.size)
        assertEquals("com.spotify.music", stopped[0].packageName)
    }

    @Test
    fun ignoresNoOpStateTransitions() {
        val tracker = MediaSessionTracker()
        tracker.onActivePlayingPackagesChanged(setOf("com.spotify.music"), t0)

        assertTrue(tracker.onScreenStateChanged(isLocked = false, nowMs = t0 + 10_000L).isEmpty())
        assertTrue(tracker.onAudioOutputChanged("speaker", nowMs = t0 + 15_000L).isEmpty())
        assertTrue(tracker.onActivePlayingPackagesChanged(setOf("com.spotify.music"), t0 + 20_000L).isEmpty())

        val stopped = tracker.stopAll(t0 + 30_000L)
        assertEquals(1, stopped.size)
        assertEquals(t0, stopped[0].startMs)
        assertEquals(t0 + 30_000L, stopped[0].endMs)
    }

    @Test
    fun capturesMediaTitleAndArtistAndSplitsOnTrackChange() {
        val tracker = MediaSessionTracker { "Spotify" }
        tracker.onScreenStateChanged(isLocked = true, nowMs = t0)
        tracker.onAudioOutputChanged("earphones_bt", nowMs = t0)

        assertTrue(
            tracker.onActiveMediaChanged(
                mapOf("com.spotify.music" to MediaSessionTracker.TrackInfo("Track One", "Artist A")),
                t0
            ).isEmpty()
        )

        val onTrackChange = tracker.onActiveMediaChanged(
            mapOf("com.spotify.music" to MediaSessionTracker.TrackInfo("Track Two", "Artist B")),
            t0 + 180_000L
        )
        assertEquals(1, onTrackChange.size)
        assertEquals("Track One", onTrackChange[0].mediaTitle)
        assertEquals("Artist A", onTrackChange[0].mediaArtist)
        assertEquals("locked", onTrackChange[0].screenState)
        assertEquals("earphones_bt", onTrackChange[0].audioOutput)

        val stopped = tracker.stopAll(t0 + 360_000L)
        assertEquals(1, stopped.size)
        assertEquals("Track Two", stopped[0].mediaTitle)
        assertEquals("Artist B", stopped[0].mediaArtist)
    }

    @Test
    fun discardsForwardWallClockJumpExceedingMaxSpan() {
        val tracker = MediaSessionTracker()
        tracker.onActivePlayingPackagesChanged(setOf("com.podcast.app"), t0)
        val jumpedMs = t0 + MediaSessionTracker.MAX_SPAN_MS + 60_000L

        assertTrue(tracker.flushOpenSessions(jumpedMs).isEmpty())

        // Subsequent flush emits normally from the advanced timestamp.
        val next = tracker.stopAll(jumpedMs + 45_000L)
        assertEquals(1, next.size)
        assertEquals(jumpedMs, next[0].startMs)
        assertEquals(jumpedMs + 45_000L, next[0].endMs)
    }

    @Test
    fun flushOpenSessionsResetsStartOnBackwardWallClockJump() {
        val tracker = MediaSessionTracker()
        tracker.onActivePlayingPackagesChanged(setOf("com.spotify.music"), t0)

        val earlierMs = t0 - hourMs
        assertTrue(tracker.flushOpenSessions(earlierMs).isEmpty())

        val next = tracker.flushOpenSessions(earlierMs + 25_000L)
        assertEquals(1, next.size)
        assertEquals(earlierMs, next[0].startMs)
        assertEquals(earlierMs + 25_000L, next[0].endMs)
    }

    @Test
    fun sanitizeMetadataCollapsesWhitespaceAndEnforcesLengthCap() {
        assertEquals("", MediaSessionTracker.sanitizeMetadata(null))
        assertEquals("", MediaSessionTracker.sanitizeMetadata("   \t\n  "))
        assertEquals("Song Title", MediaSessionTracker.sanitizeMetadata("  Song \t\n  Title  "))

        val longTitle = "A".repeat(200)
        val sanitized = MediaSessionTracker.sanitizeMetadata("  $longTitle  ")
        assertEquals(128, sanitized.length)
        assertEquals("A".repeat(128), sanitized)
    }

    @Test
    fun keepsSessionOpenAcrossBriefBufferingAndExpiresStalledBuffer() {
        val tracker = MediaSessionTracker { "YouTube" }
        val video = MediaSessionTracker.TrackInfo("This Cooler is Impossible", "Linus Tech Tips")

        // Start playing at t0.
        assertTrue(tracker.onActiveMediaChanged(mapOf("com.google.android.youtube" to video), t0).isEmpty())

        // Brief buffering at t0 + 30s, resumes playing 3s later -> must stay one continuous session.
        assertTrue(
            tracker.onActiveMediaChanged(
                playing = emptyMap(),
                nowMs = t0 + 30_000L,
                buffering = setOf("com.google.android.youtube")
            ).isEmpty()
        )
        assertTrue(
            tracker.onActiveMediaChanged(
                playing = mapOf("com.google.android.youtube" to video),
                nowMs = t0 + 33_000L
            ).isEmpty()
        )

        // Permanent buffer stall starting at t0 + 60s -> expires after BUFFERING_GRACE_MS (15s), closing at t0 + 60s.
        assertTrue(
            tracker.onActiveMediaChanged(
                playing = emptyMap(),
                nowMs = t0 + 60_000L,
                buffering = setOf("com.google.android.youtube")
            ).isEmpty()
        )
        val expired = tracker.expireStalledBuffering(t0 + 60_000L + MediaSessionTracker.BUFFERING_GRACE_MS)
        assertEquals(1, expired.size)
        assertEquals(t0, expired[0].startMs)
        assertEquals(t0 + 60_000L, expired[0].endMs)
        assertEquals("This Cooler is Impossible", expired[0].mediaTitle)
    }

    @Test
    fun ignoresEmptyMetadataFlickerAndAttachesLateMetadataInPlace() {
        val tracker = MediaSessionTracker { "YouTube" }
        val video = MediaSessionTracker.TrackInfo("Video One", "Creator A")

        // STATE_PLAYING arrives with empty metadata, then real metadata arrives 2s later -> attached in place.
        assertTrue(
            tracker.onActiveMediaChanged(
                mapOf("com.google.android.youtube" to MediaSessionTracker.TrackInfo("", "")),
                t0
            ).isEmpty()
        )
        assertTrue(
            tracker.onActiveMediaChanged(
                mapOf("com.google.android.youtube" to video),
                t0 + 2_000L
            ).isEmpty()
        )

        // Brief empty metadata flicker at t0 + 40s must not split the active session.
        assertTrue(
            tracker.onActiveMediaChanged(
                mapOf("com.google.android.youtube" to MediaSessionTracker.TrackInfo("", "")),
                t0 + 40_000L
            ).isEmpty()
        )

        val stopped = tracker.stopAll(t0 + 90_000L)
        assertEquals(1, stopped.size)
        assertEquals(t0, stopped[0].startMs)
        assertEquals(t0 + 90_000L, stopped[0].endMs)
        assertEquals("Video One", stopped[0].mediaTitle)
        assertEquals("Creator A", stopped[0].mediaArtist)
    }
}
