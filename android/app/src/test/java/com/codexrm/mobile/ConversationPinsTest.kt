package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Test

class ConversationPinsTest {
    private val recent = ThreadSummary("recent", "Live title", "/work", active = true, updatedAt = 300)
    private val otherProvider = ThreadSummary("other", "Other provider", "/work", active = false, updatedAt = 100)
    private val oldPin = ThreadSummary("old", "Outside current page", "/old", active = false)

    @Test fun `pin order uses live threads even when the Agent omits their summaries`() {
        assertEquals(
            listOf(otherProvider, oldPin, recent),
            pinnedConversationRows(linkedSetOf(otherProvider.id, oldPin.id, recent.id), listOf(recent, otherProvider),
                listOf(recent.copy(title = "Old title", active = false), oldPin)),
        )
    }

    @Test fun `an unresolved ID or an unpinned summary does not create a sidebar row`() {
        assertEquals(
            listOf(otherProvider),
            pinnedConversationRows(linkedSetOf("unavailable", otherProvider.id), listOf(recent, otherProvider), listOf(oldPin)),
        )
    }
}
