package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DirectRelayLifetimeTest {
    @Test fun lanParksRmTenSecondsAfterActivation() {
        val lan = DirectRelayLifetime(independentLan = true, persistent = false, lanPath = true, activatedAtMs = 300L)
        val negotiatedLan = DirectRelayLifetime(independentLan = false, persistent = true, lanPath = true, activatedAtMs = 300L)
        for (link in listOf(lan, negotiatedLan)) {
            assertTrue(link.survivesRelayLoss)
            assertEquals(10_000L, link.parkDelay(300L))
            assertEquals(1L, link.parkDelay(10_299L))
            assertEquals(0L, link.parkDelay(10_300L))
            assertEquals(0L, link.parkDelay(20_300L))
        }
    }

    @Test fun persistentWanKeepsRmIfPresentButDoesNotDependOnIt() {
        val link = DirectRelayLifetime(independentLan = false, persistent = true, lanPath = false, activatedAtMs = 10L)
        assertTrue(link.survivesRelayLoss)
        assertNull(link.parkDelay(30_000L))
    }

    @Test fun legacyNegotiationCannotParkEvenOnLan() {
        val link = DirectRelayLifetime(independentLan = false, persistent = false, lanPath = true, activatedAtMs = 10L)
        assertFalse(link.survivesRelayLoss)
        assertNull(link.parkDelay(30_000L))
    }
}
