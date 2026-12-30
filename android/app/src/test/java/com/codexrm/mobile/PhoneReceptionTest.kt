package com.codexrm.mobile

import com.codexrm.mobile.PhoneReception.Phase
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class PhoneReceptionTest {
    private fun file(id: String, size: Long = 4096) = TransferEntry(id, "$id.txt", size, 0, "remote")

    @Test fun legacyAndRelayDiscoveryDoNotWaitForWatchHeartbeat() {
        assertEquals(1500L, phoneListInterval(direct = true, watching = false))
        assertEquals(8000L, phoneListInterval(direct = true, watching = true))
        assertEquals(3000L, phoneListInterval(direct = false, watching = false))
    }

    @Test fun reconnectPreservesQueuePositionAndHonorsMinimize() {
        val first = PhoneReception(file("a"), setOf("b"), null)
        first.finish(Phase.RECEIVED)
        val second = PhoneReception(file("b"), emptySet(), first)
        second.sample(1024, 250)
        second.minimized = true
        second.finish(Phase.INTERRUPTED)
        val retry = PhoneReception(file("b"), emptySet(), second)
        assertEquals(2, retry.index)
        assertEquals(1, retry.successes)
        assertEquals(0, retry.percent)
        assertFalse(retry.visible(true, true))
    }

    @Test fun smoothsBurstsIgnoresDuplicateClocksAndStopsOnStall() {
        val state = PhoneReception(file("a"), emptySet(), null)
        state.sample(0, 100)
        state.sample(512, 100)
        state.sample(1024, 200)
        assertEquals(0L, state.speed)
        state.sample(1024, 600)
        assertEquals(2048L, state.speed)
        state.sample(768, 1100)
        assertEquals(1024L, state.speed)
        assertEquals(25, state.percent)
        state.sample(1024, 2100)
        assertEquals(0L, state.speed)
        state.sample(4097, 2600)
        assertEquals(2048L, state.speed)
        assertEquals(4096L, state.bytes)
        assertEquals(100, state.percent)
    }

    @Test fun emptyAndMaximumFilesUseSafeUnitsAndArithmetic() {
        val zero = PhoneReception(file("empty", 0), emptySet(), null)
        zero.sample(0, 0)
        assertEquals(100, zero.percent)
        assertEquals("0 B", transferSize(zero.speed))
        assertEquals("1.5 KB", transferSize(1536))
        val max = PhoneReception(file("large", TransferEntry.MAX_FILE), emptySet(), null)
        max.sample(0, 0)
        max.sample(TransferEntry.MAX_FILE, 500)
        assertEquals(100, max.percent)
        assertEquals("1024.0 MB", transferSize(max.speed))
    }

    @Test fun dismissalAppliesToKnownQueueOnlyAndEachFileGetsFreshProgress() {
        val first = PhoneReception(file("a"), setOf("b", "c"), null)
        assertEquals(1, first.index)
        assertEquals(3, first.total)
        assertTrue(first.visible(resumed = true, sameOwner = true))
        assertFalse(first.visible(resumed = false, sameOwner = true))
        assertFalse(first.visible(resumed = true, sameOwner = false))
        assertTrue(first.visible(resumed = true, sameOwner = true))
        first.minimized = true
        first.sample(4096, 1000)
        first.saving()
        first.finish(Phase.RECEIVED)
        val second = PhoneReception(file("b"), setOf("c", "d"), first)
        assertFalse(second.visible(true, true))
        assertEquals(2, second.index)
        assertEquals(4, second.total)
        assertEquals(1, second.successes)
        assertEquals(0, second.percent)
        assertEquals(0L, second.speed)
        second.finish(Phase.CANCELLED)
        val third = PhoneReception(file("c"), emptySet(), second)
        assertEquals(3, third.index)
        assertEquals(3, third.total)
        third.finish(Phase.FAILED, "空间不足")
        assertEquals("空间不足", third.reason)
        assertEquals(1, third.successes)
        val later = PhoneReception(file("new"), emptySet(), third)
        assertTrue(later.visible(true, true))
        assertEquals(1, later.index)
        assertEquals(0, later.successes)
    }

    @Test fun terminalStatesIgnoreLateCallbacksAndRetryStartsFresh() {
        for (result in listOf(Phase.CANCELLED, Phase.INTERRUPTED, Phase.FAILED, Phase.RECEIVED)) {
            val state = PhoneReception(file("a"), emptySet(), null)
            state.finish(result)
            state.sample(4096, 100)
            state.saving()
            state.finish(Phase.FAILED, "stale error")
            assertEquals(result, state.phase)
            assertEquals("", state.reason)
            assertEquals(0L, state.bytes)
            val next = PhoneReception(state.item, emptySet(), state)
            assertEquals(Phase.RECEIVING, next.phase)
            assertEquals(1, next.index)
        }
    }
}
