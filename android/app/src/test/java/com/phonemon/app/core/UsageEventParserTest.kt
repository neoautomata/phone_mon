package com.phonemon.app.core

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class UsageEventParserTest {
    private val base = 1_700_000_000_000L
    private val hourMs = 60 * 60 * 1000L

    @Test
    fun parsesForegroundAndScreenOnIntervals() {
        val events = listOf(
            UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
            UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_KEYGUARD_HIDDEN),
            UsageEventParser.RawUsageEvent(base + 5_000, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED),
            UsageEventParser.RawUsageEvent(base + 125_000, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_PAUSED),
            UsageEventParser.RawUsageEvent(base + 130_000, "com.netflix.mediaclient", UsageEventParser.EVENT_ACTIVITY_RESUMED),
            UsageEventParser.RawUsageEvent(base + 300_000, "android", UsageEventParser.EVENT_SCREEN_NON_INTERACTIVE)
        )

        val sessions = UsageEventParser.parse(events, base + 310_000) { pkg ->
            when (pkg) {
                "com.whatsapp" -> "WhatsApp"
                "com.netflix.mediaclient" -> "Netflix"
                else -> pkg
            }
        }

        val whatsapp = sessions.first { it.packageName == "com.whatsapp" }
        assertEquals("WhatsApp", whatsapp.appLabel)
        assertEquals(120_000L, whatsapp.endMs - whatsapp.startMs)
        assertEquals("foreground", whatsapp.category)

        val netflix = sessions.first { it.packageName == "com.netflix.mediaclient" }
        assertEquals(170_000L, netflix.endMs - netflix.startMs)

        val screen = sessions.first { it.category == "screen_on" }
        assertEquals(300_000L, screen.endMs - screen.startMs)
    }

    @Test
    fun filtersSubSecondNoiseAndClosesDanglingSessionAtWindowEnd() {
        val events = listOf(
            UsageEventParser.RawUsageEvent(base, "com.noise.app", UsageEventParser.EVENT_ACTIVITY_RESUMED),
            UsageEventParser.RawUsageEvent(base + 500, "com.noise.app", UsageEventParser.EVENT_ACTIVITY_PAUSED),
            UsageEventParser.RawUsageEvent(base + 2_000, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED)
        )

        val sessions = UsageEventParser.parse(events, base + 62_000)
        assertTrue(sessions.none { it.packageName == "com.noise.app" })
        val whatsapp = sessions.first { it.packageName == "com.whatsapp" }
        assertEquals(60_000L, whatsapp.endMs - whatsapp.startMs)
    }

    @Test
    fun parseIncrementalCarriesStateAcrossWindowsWithoutLossOrDoubleCount() {
        val w1End = base + 900_000L
        val w2End = base + 1_800_000L
        val w3End = base + 2_700_000L

        val w1 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
                UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_KEYGUARD_HIDDEN),
                UsageEventParser.RawUsageEvent(
                    base + 10_000L,
                    "com.google.android.youtube",
                    UsageEventParser.EVENT_ACTIVITY_RESUMED,
                    "com.google.android.youtube.WatchActivity"
                )
            ),
            windowEndMs = w1End,
            previousStateJson = null
        )

        // Window 2 has no events while playback continues.
        val w2 = UsageEventParser.parseIncremental(
            events = emptyList(),
            windowEndMs = w2End,
            previousStateJson = w1.nextStateJson
        )

        // Window 3 closes the activity and turns the screen off.
        val w3 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(
                    base + 2_000_000L,
                    "com.google.android.youtube",
                    UsageEventParser.EVENT_ACTIVITY_PAUSED,
                    "com.google.android.youtube.WatchActivity"
                ),
                UsageEventParser.RawUsageEvent(
                    base + 2_010_000L,
                    "android",
                    UsageEventParser.EVENT_SCREEN_NON_INTERACTIVE
                )
            ),
            windowEndMs = w3End,
            previousStateJson = w2.nextStateJson
        )

        val all = w1.sessions + w2.sessions + w3.sessions
        val ytChunks = all.filter { it.packageName == "com.google.android.youtube" }.sortedBy { it.startMs }
        assertEquals(3, ytChunks.size)
        assertEquals(base + 10_000L, ytChunks[0].startMs)
        assertEquals(w1End, ytChunks[0].endMs)
        assertEquals(w1End, ytChunks[1].startMs)
        assertEquals(w2End, ytChunks[1].endMs)
        assertEquals(w2End, ytChunks[2].startMs)
        assertEquals(base + 2_000_000L, ytChunks[2].endMs)
        assertEquals(1_990_000L, ytChunks.sumOf { it.endMs - it.startMs })

        val screenChunks = all.filter { it.category == "screen_on" }.sortedBy { it.startMs }
        assertEquals(3, screenChunks.size)
        assertEquals(2_010_000L, screenChunks.sumOf { it.endMs - it.startMs })

        // Window 4 with no events emits nothing after everything closed.
        val w4 = UsageEventParser.parseIncremental(
            events = emptyList(),
            windowEndMs = w3End + 900_000L,
            previousStateJson = w3.nextStateJson
        )
        assertTrue(w4.sessions.isEmpty())
    }

    @Test
    fun parseIncrementalPreservesSubSecondSessionAcrossWindowBoundary() {
        val w1End = base + 900_000L
        val w2End = base + 1_800_000L

        val w1 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(
                    w1End - 500L,
                    "com.whatsapp",
                    UsageEventParser.EVENT_ACTIVITY_RESUMED,
                    "MainActivity"
                )
            ),
            windowEndMs = w1End,
            previousStateJson = null
        )
        assertTrue(w1.sessions.isEmpty())

        val w2 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(
                    w1End + 700L,
                    "com.whatsapp",
                    UsageEventParser.EVENT_ACTIVITY_PAUSED,
                    "MainActivity"
                )
            ),
            windowEndMs = w2End,
            previousStateJson = w1.nextStateJson
        )

        val whatsapp = w2.sessions.first { it.packageName == "com.whatsapp" }
        assertEquals(w1End - 500L, whatsapp.startMs)
        assertEquals(w1End + 700L, whatsapp.endMs)
    }

    @Test
    fun parseIncrementalRecoversFromCorruptedStateJson() {
        val result = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED),
                UsageEventParser.RawUsageEvent(base + 5_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_PAUSED)
            ),
            windowEndMs = base + 10_000L,
            previousStateJson = "{not-valid-json"
        )
        val whatsapp = result.sessions.first { it.packageName == "com.whatsapp" }
        assertEquals(5_000L, whatsapp.endMs - whatsapp.startMs)
    }

    @Test
    fun keepsPackageOpenAcrossMultiActivityTransitions() {
        val events = listOf(
            UsageEventParser.RawUsageEvent(base, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "HomeActivity"),
            UsageEventParser.RawUsageEvent(base + 10_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "ChatActivity"),
            UsageEventParser.RawUsageEvent(base + 10_200L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_PAUSED, "HomeActivity"),
            UsageEventParser.RawUsageEvent(base + 10_500L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_STOPPED, "HomeActivity"),
            UsageEventParser.RawUsageEvent(base + 60_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_PAUSED, "ChatActivity")
        )

        val sessions = UsageEventParser.parse(events, base + 70_000L)
        val fg = sessions.filter { it.category == "foreground" }
        assertEquals(1, fg.size)
        assertEquals("com.whatsapp", fg[0].packageName)
        assertEquals(base, fg[0].startMs)
        assertEquals(base + 60_000L, fg[0].endMs)
    }

    @Test
    fun sortsEqualTimestampEventsByDeterministicPriority() {
        // Unsorted input with identical timestamps at transitions.
        val events = listOf(
            UsageEventParser.RawUsageEvent(base, "com.app.a", UsageEventParser.EVENT_ACTIVITY_RESUMED, "A"),
            UsageEventParser.RawUsageEvent(base + 10_000L, "com.app.b", UsageEventParser.EVENT_ACTIVITY_RESUMED, "B"),
            UsageEventParser.RawUsageEvent(base + 10_000L, "com.app.a", UsageEventParser.EVENT_ACTIVITY_PAUSED, "A"),
            UsageEventParser.RawUsageEvent(base + 25_000L, "android", UsageEventParser.EVENT_SCREEN_NON_INTERACTIVE),
            UsageEventParser.RawUsageEvent(base + 25_000L, "com.app.c", UsageEventParser.EVENT_ACTIVITY_RESUMED, "C"),
            UsageEventParser.RawUsageEvent(base + 25_000L, "android", UsageEventParser.EVENT_KEYGUARD_SHOWN)
        )

        val sessions = UsageEventParser.parse(events, base + 60_000L)
        val appA = sessions.first { it.packageName == "com.app.a" }
        assertEquals(10_000L, appA.endMs - appA.startMs)

        val appB = sessions.first { it.packageName == "com.app.b" }
        assertEquals(15_000L, appB.endMs - appB.startMs)

        // App C resumed at the same instant as KEYGUARD_SHOWN and SCREEN_NON_INTERACTIVE, so it closed at 0ms.
        assertTrue(sessions.none { it.packageName == "com.app.c" })

        val screen = sessions.first { it.category == "screen_on" }
        assertEquals(25_000L, screen.endMs - screen.startMs)
    }

    @Test
    fun splitsSessionsExceeding23HoursIntoBoundedChunks() {
        val totalMs = 30 * hourMs
        val events = listOf(
            UsageEventParser.RawUsageEvent(base, "com.video.app", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Player"),
            UsageEventParser.RawUsageEvent(base + totalMs, "com.video.app", UsageEventParser.EVENT_ACTIVITY_PAUSED, "Player")
        )

        val sessions = UsageEventParser.parse(events, base + totalMs + 1_000L)
        val fg = sessions.filter { it.packageName == "com.video.app" }.sortedBy { it.startMs }
        assertEquals(2, fg.size)
        assertEquals(23 * hourMs, fg[0].endMs - fg[0].startMs)
        assertEquals(7 * hourMs, fg[1].endMs - fg[1].startMs)
        assertEquals(fg[0].endMs, fg[1].startMs)
        assertNotEquals(fg[0].id, fg[1].id)
    }

    @Test
    fun deviceShutdownClosesActiveAppsAndScreen() {
        val events = listOf(
            UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_KEYGUARD_HIDDEN),
            UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
            UsageEventParser.RawUsageEvent(base + 5_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main"),
            UsageEventParser.RawUsageEvent(base + 65_000L, "android", UsageEventParser.EVENT_DEVICE_SHUTDOWN)
        )

        val w1 = UsageEventParser.parseIncremental(events, base + 120_000L, previousStateJson = null)
        val app = w1.sessions.first { it.packageName == "com.whatsapp" }
        assertEquals(base + 5_000L, app.startMs)
        assertEquals(base + 65_000L, app.endMs)

        val screen = w1.sessions.first { it.category == "screen_on" }
        assertEquals(base, screen.startMs)
        assertEquals(base + 65_000L, screen.endMs)

        // Next empty window emits nothing because shutdown cleared active state.
        val w2 = UsageEventParser.parseIncremental(emptyList(), base + 240_000L, w1.nextStateJson)
        assertTrue(w2.sessions.isEmpty())
    }

    @Test
    fun deviceStartupClearsCarryOverWithoutEmittingPowerOffGap() {
        val w1 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
                UsageEventParser.RawUsageEvent(base + 1_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main")
            ),
            windowEndMs = base + 60_000L,
            previousStateJson = null
        )

        // Simulate an abrupt power-off followed by boot two hours later.
        val bootMs = base + 2 * hourMs
        val w2 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(bootMs, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
                UsageEventParser.RawUsageEvent(bootMs, "android", UsageEventParser.EVENT_KEYGUARD_HIDDEN),
                UsageEventParser.RawUsageEvent(bootMs, "android", UsageEventParser.EVENT_DEVICE_STARTUP),
                UsageEventParser.RawUsageEvent(bootMs + 10_000L, "com.spotify.music", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main"),
                UsageEventParser.RawUsageEvent(bootMs + 40_000L, "com.spotify.music", UsageEventParser.EVENT_ACTIVITY_PAUSED, "Main")
            ),
            windowEndMs = bootMs + 60_000L,
            previousStateJson = w1.nextStateJson
        )

        assertTrue(w2.sessions.none { it.packageName == "com.whatsapp" })
        val spotify = w2.sessions.first { it.packageName == "com.spotify.music" }
        assertEquals(bootMs + 10_000L, spotify.startMs)
        assertEquals(bootMs + 40_000L, spotify.endMs)

        // Screen session starts at bootMs and closes at Spotify pause (no app active afterward).
        val screen = w2.sessions.first { it.category == "screen_on" }
        assertEquals(bootMs, screen.startMs)
        assertEquals(bootMs + 40_000L, screen.endMs)
    }

    @Test
    fun discardsForwardWallClockJumpExceedingMaxSpan() {
        val jumpEnd = base + UsageEventParser.MAX_SPAN_MS + 60_000L
        val events = listOf(
            UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
            UsageEventParser.RawUsageEvent(base, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main"),
            UsageEventParser.RawUsageEvent(jumpEnd, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_PAUSED, "Main")
        )

        val closed = UsageEventParser.parse(events, jumpEnd + 1_000L)
        assertTrue(closed.none { it.packageName == "com.whatsapp" })
        assertTrue(closed.none { it.category == "screen_on" })

        // Verify incremental window-end jump discards bogus span and advances carry-over.
        val w1 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main")
            ),
            windowEndMs = base + 5_000L,
            previousStateJson = null
        )
        val w2 = UsageEventParser.parseIncremental(
            events = emptyList(),
            windowEndMs = jumpEnd,
            previousStateJson = w1.nextStateJson
        )
        assertTrue(w2.sessions.isEmpty())

        val w3 = UsageEventParser.parseIncremental(
            events = emptyList(),
            windowEndMs = jumpEnd + 30_000L,
            previousStateJson = w2.nextStateJson
        )
        val fg = w3.sessions.first { it.packageName == "com.whatsapp" }
        assertEquals(jumpEnd, fg.startMs)
        assertEquals(jumpEnd + 30_000L, fg.endMs)
    }

    @Test
    fun resetsCarryOverStartOnBackwardWallClockJump() {
        val w1 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
                UsageEventParser.RawUsageEvent(base + 1_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main")
            ),
            windowEndMs = base + 60_000L,
            previousStateJson = null
        )

        // Wall clock jumps backward by one hour.
        val earlierWindowEnd = base - hourMs
        val w2 = UsageEventParser.parseIncremental(
            events = emptyList(),
            windowEndMs = earlierWindowEnd,
            previousStateJson = w1.nextStateJson
        )
        assertTrue(w2.sessions.isEmpty())

        // Next window advances from the reset timestamp and emits normally.
        val w3 = UsageEventParser.parseIncremental(
            events = emptyList(),
            windowEndMs = earlierWindowEnd + 30_000L,
            previousStateJson = w2.nextStateJson
        )
        val app = w3.sessions.first { it.packageName == "com.whatsapp" }
        assertEquals(earlierWindowEnd, app.startMs)
        assertEquals(earlierWindowEnd + 30_000L, app.endMs)

        val screen = w3.sessions.first { it.category == "screen_on" }
        assertEquals(earlierWindowEnd, screen.startMs)
        assertEquals(earlierWindowEnd + 30_000L, screen.endMs)
    }

    @Test
    fun resetsActiveStartWhenEventTimestampIsEarlierThanStart() {
        val w1 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Home")
            ),
            windowEndMs = base + 60_000L,
            previousStateJson = null
        )

        val earlier = base - 120_000L
        val w2 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(earlier, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Chat"),
                UsageEventParser.RawUsageEvent(earlier + 20_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_PAUSED, "Home"),
                UsageEventParser.RawUsageEvent(earlier + 45_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_PAUSED, "Chat")
            ),
            windowEndMs = earlier + 60_000L,
            previousStateJson = w1.nextStateJson
        )

        val app = w2.sessions.first { it.packageName == "com.whatsapp" }
        assertEquals(earlier, app.startMs)
        assertEquals(earlier + 45_000L, app.endMs)
    }

    @Test
    fun handlesMixedNamedAndUnnamedActivityPauses() {
        val events = listOf(
            // Unnamed resume closed by a named pause when no named classes exist.
            UsageEventParser.RawUsageEvent(base, "com.app.one", UsageEventParser.EVENT_ACTIVITY_RESUMED, ""),
            UsageEventParser.RawUsageEvent(base + 10_000L, "com.app.one", UsageEventParser.EVENT_ACTIVITY_PAUSED, "MainActivity"),
            // Named resume closed by an unnamed pause when unnamedCount is zero.
            UsageEventParser.RawUsageEvent(base + 20_000L, "com.app.two", UsageEventParser.EVENT_ACTIVITY_RESUMED, "MainActivity"),
            UsageEventParser.RawUsageEvent(base + 35_000L, "com.app.two", UsageEventParser.EVENT_ACTIVITY_PAUSED, ""),
            // Two unnamed resumes require two unnamed pauses to close.
            UsageEventParser.RawUsageEvent(base + 40_000L, "com.app.three", UsageEventParser.EVENT_ACTIVITY_RESUMED, ""),
            UsageEventParser.RawUsageEvent(base + 45_000L, "com.app.three", UsageEventParser.EVENT_ACTIVITY_RESUMED, ""),
            UsageEventParser.RawUsageEvent(base + 50_000L, "com.app.three", UsageEventParser.EVENT_ACTIVITY_PAUSED, ""),
            UsageEventParser.RawUsageEvent(base + 60_000L, "com.app.three", UsageEventParser.EVENT_ACTIVITY_PAUSED, "")
        )

        val sessions = UsageEventParser.parse(events, base + 70_000L)
        val one = sessions.first { it.packageName == "com.app.one" }
        assertEquals(10_000L, one.endMs - one.startMs)

        val two = sessions.first { it.packageName == "com.app.two" }
        assertEquals(15_000L, two.endMs - two.startMs)

        val three = sessions.first { it.packageName == "com.app.three" }
        assertEquals(20_000L, three.endMs - three.startMs)
    }

    @Test
    fun keyguardShownClosesScreenOnAndNonInteractiveSyncClearsStuckCarryOver() {
        // 1. KEYGUARD_SHOWN must close screen_on immediately so locked time is not counted.
        val lockEvents = listOf(
            UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_KEYGUARD_HIDDEN),
            UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
            UsageEventParser.RawUsageEvent(base + 2_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main"),
            UsageEventParser.RawUsageEvent(base + 60_000L, "android", UsageEventParser.EVENT_KEYGUARD_SHOWN)
        )
        val afterLock = UsageEventParser.parseIncremental(lockEvents, base + 900_000L, previousStateJson = null)
        val screen = afterLock.sessions.first { it.category == "screen_on" }
        assertEquals(60_000L, screen.endMs - screen.startMs)

        // 2. If SCREEN_NON_INTERACTIVE was missed, a sync while screen is off/locked clears carry-over without inflating screen_on.
        val openWindow = UsageEventParser.parseIncremental(
            events = listOf(UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_KEYGUARD_HIDDEN)),
            windowEndMs = base + 60_000L,
            previousStateJson = null,
            isScreenInteractive = true
        )
        val lockedSync = UsageEventParser.parseIncremental(
            events = emptyList(),
            windowEndMs = base + 960_000L,
            previousStateJson = openWindow.nextStateJson,
            isScreenInteractive = false
        )
        assertTrue(lockedSync.sessions.isEmpty())

        // Subsequent sync also stays clean (carry-over was cleared).
        val nextSync = UsageEventParser.parseIncremental(
            events = emptyList(),
            windowEndMs = base + 1_860_000L,
            previousStateJson = lockedSync.nextStateJson,
            isScreenInteractive = true
        )
        assertTrue(nextSync.sessions.isEmpty())
    }

    @Test
    fun nonInteractiveSyncIgnoresTrailingUnrecognizedBackgroundEvents() {
        val standbyBucketChanged = 11

        // 1. Carry-over with only an unrecognized background event clears state without emitting.
        val openWindow = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
                UsageEventParser.RawUsageEvent(base + 1_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main")
            ),
            windowEndMs = base + 60_000L,
            previousStateJson = null,
            isScreenInteractive = true
        )
        val bgOnlySync = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base + 600_000L, "com.android.systemui", standbyBucketChanged)
            ),
            windowEndMs = base + 900_000L,
            previousStateJson = openWindow.nextStateJson,
            isScreenInteractive = false
        )
        assertTrue(bgOnlySync.sessions.isEmpty())

        // 2. Interactive event followed by a later background event closes at the interactive event.
        val mixedSync = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_KEYGUARD_HIDDEN),
                UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
                UsageEventParser.RawUsageEvent(base + 5_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main"),
                UsageEventParser.RawUsageEvent(base + 30_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Chat"),
                UsageEventParser.RawUsageEvent(base + 600_000L, "com.whatsapp", standbyBucketChanged)
            ),
            windowEndMs = base + 900_000L,
            previousStateJson = null,
            isScreenInteractive = false
        )
        val app = mixedSync.sessions.first { it.packageName == "com.whatsapp" }
        assertEquals(base + 5_000L, app.startMs)
        assertEquals(base + 30_000L, app.endMs)

        val screen = mixedSync.sessions.first { it.category == "screen_on" }
        assertEquals(base, screen.startMs)
        assertEquals(base + 30_000L, screen.endMs)
    }

    @Test
    fun ignoresPluggedInAndLockedScreenInteractiveWakes() {
        // Overnight charging / lock-screen wake on a freshly added phone without unlock or app resume.
        val overnightPluggedIn = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
                UsageEventParser.RawUsageEvent(base + 3 * hourMs, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE),
                UsageEventParser.RawUsageEvent(base + 6 * hourMs, "android", UsageEventParser.EVENT_KEYGUARD_HIDDEN),
                UsageEventParser.RawUsageEvent(base + 6 * hourMs + 2_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main"),
                UsageEventParser.RawUsageEvent(base + 6 * hourMs + 602_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_PAUSED, "Main"),
                UsageEventParser.RawUsageEvent(base + 6 * hourMs + 605_000L, "android", UsageEventParser.EVENT_KEYGUARD_SHOWN),
                // Plugged back in after locking -> SCREEN_INTERACTIVE while locked must not start screen_on.
                UsageEventParser.RawUsageEvent(base + 6 * hourMs + 610_000L, "android", UsageEventParser.EVENT_SCREEN_INTERACTIVE)
            ),
            windowEndMs = base + 8 * hourMs,
            previousStateJson = null,
            isScreenInteractive = true
        )

        val screenSessions = overnightPluggedIn.sessions.filter { it.category == "screen_on" }
        assertEquals(1, screenSessions.size)
        assertEquals(base + 6 * hourMs, screenSessions[0].startMs)
        assertEquals(base + 6 * hourMs + 605_000L, screenSessions[0].endMs)

        val fgSessions = overnightPluggedIn.sessions.filter { it.category == "foreground" }
        assertEquals(1, fgSessions.size)
        assertEquals(600_000L, fgSessions[0].endMs - fgSessions[0].startMs)
    }

    @Test
    fun closesScreenOnAtLastActivityPauseWhenPluggedInOmitsScreenOff() {
        // User uses WhatsApp for 10m, pauses it, and plugs the phone in for 6 hours with no SCREEN_NON_INTERACTIVE.
        val events = listOf(
            UsageEventParser.RawUsageEvent(base, "android", UsageEventParser.EVENT_KEYGUARD_HIDDEN),
            UsageEventParser.RawUsageEvent(base + 1_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main"),
            UsageEventParser.RawUsageEvent(base + 601_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_PAUSED, "Main"),
            // Charging screensaver / delayed screen-off arrives 6 hours later.
            UsageEventParser.RawUsageEvent(base + 6 * hourMs, "android", UsageEventParser.EVENT_SCREEN_NON_INTERACTIVE)
        )
        val result = UsageEventParser.parseIncremental(
            events = events,
            windowEndMs = base + 6 * hourMs + 60_000L,
            previousStateJson = null,
            isScreenInteractive = true
        )

        val screen = result.sessions.filter { it.category == "screen_on" }
        assertEquals(1, screen.size)
        assertEquals(base, screen[0].startMs)
        assertEquals(base + 601_000L, screen[0].endMs)
    }

    @Test
    fun bridgesShortAppSwitchAcrossWindowBoundaryWithinGraceWindow() {
        val w1End = base + 120_000L
        val w2End = base + 240_000L

        // WhatsApp pauses 20s before w1End. Chrome resumes 15s after w1End (35s gap <= 60s grace).
        val w1 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(base, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main"),
                UsageEventParser.RawUsageEvent(w1End - 20_000L, "com.whatsapp", UsageEventParser.EVENT_ACTIVITY_PAUSED, "Main")
            ),
            windowEndMs = w1End,
            previousStateJson = null,
            isScreenInteractive = true
        )
        val w1Screen = w1.sessions.filter { it.category == "screen_on" }
        assertEquals(1, w1Screen.size)
        assertEquals(base, w1Screen[0].startMs)
        assertEquals(w1End - 20_000L, w1Screen[0].endMs)

        val w2 = UsageEventParser.parseIncremental(
            events = listOf(
                UsageEventParser.RawUsageEvent(w1End + 15_000L, "com.android.chrome", UsageEventParser.EVENT_ACTIVITY_RESUMED, "Main"),
                UsageEventParser.RawUsageEvent(w1End + 75_000L, "com.android.chrome", UsageEventParser.EVENT_ACTIVITY_PAUSED, "Main")
            ),
            windowEndMs = w2End,
            previousStateJson = w1.nextStateJson,
            isScreenInteractive = true
        )
        val w2Screen = w2.sessions.filter { it.category == "screen_on" }
        assertEquals(1, w2Screen.size)
        assertEquals(w1End - 20_000L, w2Screen[0].startMs)
        assertEquals(w1End + 75_000L, w2Screen[0].endMs)
    }
}
