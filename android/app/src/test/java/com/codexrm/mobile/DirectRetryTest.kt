package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DirectRetryTest {
    @Test
    fun establishedConnectionRetriesOneSecondAfterLoss() {
        val retry = DirectRetry()
        retry.requested(10_000)
        retry.started(10_100)
        retry.connected()

        retry.failed(33_000, wasConnected = true)

        assertEquals(1_000L, retry.delay(33_000))
        assertEquals(0L, retry.delay(34_000))
    }

    @Test
    fun earlyDisconnectWaitsForRelayCooldownAfterDelayedStart() {
        val retry = DirectRetry()
        retry.requested(10_000)
        retry.started(12_000)
        retry.connected()

        retry.failed(13_000, wasConnected = true)

        assertEquals(19_000L, retry.delay(13_000))
        assertEquals(0L, retry.delay(32_000))
    }

    @Test
    fun missingStartRetriesAfterRelayCooldown() {
        val retry = DirectRetry()
        retry.requested(10_000)

        retry.failed(18_000, wasConnected = false)

        assertEquals(13_000L, retry.delay(18_000))
        assertEquals(0L, retry.delay(31_000))
    }

    @Test
    fun repeatedNegotiationFailuresBackOffAndSuccessfulConnectionClearsBackoff() {
        val retry = DirectRetry()
        var now = 100_000L
        val progression = listOf(
            4_000L, 8_000L, 16_000L, 32_000L, 64_000L, 128_000L, 256_000L, 300_000L, 300_000L,
        )
        for ((index, delay) in progression.withIndex()) {
            retry.requested(now)
            now += 21_000
            retry.failed(now, wasConnected = false)
            assertEquals(index + 1, retry.consecutiveFailures)
            assertEquals(delay, retry.delay(now))
            now += delay
        }

        retry.connected()
        assertEquals(0, retry.consecutiveFailures)
        retry.failed(now, wasConnected = true)
        assertEquals(1_000L, retry.delay(now))
        retry.requested(now + 1_000)
        now += 22_000
        retry.failed(now, wasConnected = false)
        assertEquals(4_000L, retry.delay(now))
    }

    @Test
    fun backoffCapHoldsWithoutOverflowAcrossManyConsecutiveFailures() {
        val retry = DirectRetry()
        var now = 1_000_000L
        repeat(100) { index ->
            retry.requested(now)
            now += 21_000
            retry.failed(now, wasConnected = false)
            val expected = if (index < 7) 4_000L shl index else 300_000L
            assertEquals(expected, retry.delay(now))
            now += retry.delay(now)!!
        }
        assertTrue(retry.consecutiveFailures in 1..30)
    }

    @Test
    fun networkChangeClearsAccumulatedBackoffButKeepsRelayWindow() {
        val retry = DirectRetry()
        val now = 2_000_000L
        repeat(8) { retry.failed(now, wasConnected = false) }
        assertTrue(retry.delay(now + 100)!! > 200_000L)

        retry.onNetworkChanged()
        assertEquals(0, retry.consecutiveFailures)
        assertEquals(0L, retry.delay(now + 100))

        retry.requested(now)
        retry.failed(now + 1_000, wasConnected = false)
        retry.failed(now + 2_000, wasConnected = false)
        assertEquals(2, retry.consecutiveFailures)
        retry.onNetworkChanged()
        assertEquals(0, retry.consecutiveFailures)
        // Only RM's per-WebSocket relay window remains (21s from requested()).
        assertEquals(19_000L, retry.delay(now + 2_000))
        assertEquals(4_000L, retry.failed(now + 31_000, wasConnected = false).let { retry.delay(now + 31_000) })
    }

    @Test
    fun manualRetryResetsBackoffWhileRespectingRelayWindow() {
        val retry = DirectRetry()
        val start = 3_000_000L
        retry.requested(start)
        repeat(6) { retry.failed(start + 22_000, wasConnected = false) }
        retry.suspendForMapping()

        val checkAt = start + 30_000
        assertNull(retry.delay(checkAt))

        retry.onManualRetry()
        assertEquals(0, retry.consecutiveFailures)
        assertEquals(0L, retry.delay(checkAt))
        retry.failed(checkAt, wasConnected = false)
        assertEquals(4_000L, retry.delay(checkAt))

        val relayBound = DirectRetry()
        relayBound.requested(start)
        relayBound.failed(start + 1_000, wasConnected = false)
        relayBound.onManualRetry()
        assertEquals(20_000L, relayBound.delay(start + 1_000))
        assertEquals(0L, relayBound.delay(start + 21_000))
    }

    @Test
    fun deadUdpNetworkStaysUnderDailyAttemptBudgetAndRecoversOnNetworkChange() {
        val retry = DirectRetry()
        val dayMs = 24L * 60 * 60 * 1_000
        var now = 0L
        var attempts = 0
        while (now < dayMs) {
            val wait = retry.delay(now) ?: error("unexpected mapping suspension")
            now += wait
            if (now >= dayMs) break
            retry.requested(now)
            retry.started(now)
            attempts++
            now += 20_000 // full native attempt window ends in punch/handshake failure
            retry.failed(now, wasConnected = false)
        }
        // Once capped at 5 minutes, probing continues cleanly without hammering szz (~276/day, vs >1700/day uncapped).
        assertTrue("expected bounded daily probes, got $attempts", attempts in 200..300)

        val changedAt = now + 25_000
        retry.onNetworkChanged()
        assertEquals(0, retry.consecutiveFailures)
        assertEquals(0L, retry.delay(changedAt))
    }

    @Test
    fun incompatibleMappingsSuspendRetryUntilAConnectionChanges() {
        val retry = DirectRetry()
        retry.requested(10_000)
        retry.suspendForMapping()

        assertNull(retry.delay(600_000))
        retry.onAgentAvailable()
        assertEquals(0L, retry.delay(600_000))

        retry.suspendForMapping()
        retry.reset()
        assertEquals(0L, retry.delay(600_000))
    }

    @Test
    fun networkChangeResumesNegotiationWithoutBypassingRelayCooldown() {
        val retry = DirectRetry()
        retry.requested(10_000)
        retry.suspendForMapping()

        retry.onNetworkChanged()

        assertEquals(11_000L, retry.delay(20_000))
        assertEquals(0L, retry.delay(31_000))
    }

    @Test
    fun replacementWebSocketCanNegotiateImmediately() {
        val retry = DirectRetry()
        retry.requested(10_000)
        retry.failed(10_500, wasConnected = false)

        retry.reset()

        assertEquals(0L, retry.delay(10_500))
    }
}
