package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Test

class RelayReconnectTest {
    @Test fun shortLivedSocketsBackOffWithJitterEvenAtTheCap() {
        val fastest = RelayReconnect { it.first }
        val slowest = RelayReconnect { it.last }
        var now = 0L
        for (base in listOf(1_000L, 2_000L, 4_000L, 8_000L, 16_000L, 24_000L, 24_000L)) {
            for (retry in listOf(fastest, slowest)) {
                retry.onWelcome(now)
                retry.onDisconnected(now + 9_999)
            }
            assertEquals(base, fastest.nextDelay())
            assertEquals(base + base / 4, slowest.nextDelay())
            now += 40_000
        }
    }

    @Test fun onlyStableWelcomeResetsFailuresAndAgentUpdatesDoNotRestartTheClock() {
        val retry = RelayReconnect { it.first }
        assertEquals(1_000L, retry.nextDelay())
        retry.onDisconnected(30_000) // Handshake timed out without a welcome.
        assertEquals(2_000L, retry.nextDelay())
        retry.onWelcome(40_000)
        retry.onWelcome(49_000)
        retry.onDisconnected(50_000)
        assertEquals(1_000L, retry.nextDelay())
    }

    @Test fun restoredNetworkRetriesImmediatelyAndClearsFailures() {
        val retry = RelayReconnect { it.last }
        repeat(100) { retry.nextDelay() }
        assertEquals(30_000L, retry.nextDelay())
        assertEquals(0L, retry.nextDelay(networkRestored = true))
        assertEquals(1_250L, retry.nextDelay())
    }
}
