package com.codexrm.mobile

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class OutboxTest {
    private fun pending(id: String = "send-1") = PendingSend(
        id, "agent-a", "", "/work", " original ",
        listOf(JSONObject().put("draftId", "file-1").put("name", "a.txt")),
        "agent-a:workspace:/work", false, "", 10,
    )

    @Test fun `json round trip retains submitted draft and attachment identity`() {
        val restored = PendingSend.fromJson(pending().toJson())!!
        assertEquals(" original ", restored.submittedText)
        assertEquals("agent-a:workspace:/work", restored.attachmentKey)
        assertEquals("file-1", restored.files.single().string("draftId"))
    }

    @Test fun `recovering an unconfirmed continuation preserves the real composer draft`() {
        val action = pending().copy(continuation = true)
        val recovered = OutboxState(listOf(PendingSend.fromJson(action.toJson())!!))
        assertEquals(true, recovered.values().single().continuation)
        assertEquals("new draft", OutboxRecovery.draft("new draft", recovered.values()))
    }

    @Test fun `only explicit confirmation or definite failure discards outbox`() {
        val state = OutboxState()
        state.begin(pending())
        state.failed("send-1", outcomeUnknown = true)
        assertEquals(PendingSendStage.UNCONFIRMED, state.get("send-1")?.stage)
        state.failed("send-1", outcomeUnknown = false)
        assertNull(state.get("send-1"))

        state.begin(pending())
        state.confirmed("send-1")
        assertNull(state.get("send-1"))
    }

    @Test fun `thread acknowledgement moves binding but not final confirmation`() {
        val state = OutboxState(); state.begin(pending())
        val moved = state.threadStarted("send-1", "thread-1", "/work", "agent-a:thread:thread-1")!!
        assertEquals("thread-1", moved.threadId)
        assertEquals(" original ", moved.submittedText)
        assertEquals(1, state.values().size)
        state.confirmed(moved.id)
        assertEquals(0, state.values().size)
    }

    @Test fun `process recovery is unconfirmed and preserves later edits`() {
        val recovered = OutboxState(listOf(pending()))
        assertEquals(PendingSendStage.UNCONFIRMED, recovered.values().single().stage)
        assertEquals(" original \n\nnew edit", OutboxRecovery.draft("new edit", recovered.values()))
        assertEquals(" original \nnew edit", OutboxRecovery.draft(" original \nnew edit", recovered.values()))
        assertEquals("new edit\n original ", OutboxRecovery.draft("new edit\n original ", recovered.values()))
    }

    @Test fun `failed durable restore rolls back the in-memory state`() {
        val state = OutboxState()
        val original = pending()
        state.begin(original)
        val before = state.values()
        state.confirmed("send-1")
        state.restore(before)
        assertEquals(listOf(original.copy(stage = PendingSendStage.WAITING)), state.values())
    }
    @Test fun `offline entries survive restart in fifo and cancelled entries never drain`() {
        val state = OutboxState()
        val first = pending("first").copy(files = emptyList())
        val second = pending("second").copy(files = emptyList())
        state.enqueue(first); state.enqueue(second)
        val restored = OutboxState(state.values().map { PendingSend.fromJson(it.toJson())!! })
        val here = ComposerBinding("agent-a", "", "/work")
        assertEquals("first", restored.next(here) { it }?.id)
        assertEquals("draft", OutboxRecovery.draft("draft", restored.matching(here) { it }))
        assertEquals(true, restored.cancelQueued("first"))
        val next = restored.next(here) { it }!!
        assertEquals("second", next.id)
        restored.begin(next)
        assertEquals(false, restored.cancelQueued("second"))
        assertNull(restored.next(here) { it })
        assertEquals(PendingSendStage.UNCONFIRMED, OutboxState(restored.values()).get("second")?.stage)
    }

    @Test fun `queued texts stay bound to their device and move with a newly created conversation`() {
        val state = OutboxState()
        state.enqueue(pending().copy(files = emptyList()))
        val here = ComposerBinding("agent-a", "", "/work")
        val there = ComposerBinding("agent-a", "thread-1", "/work")
        assertNull(state.next(here.copy(agentId = "agent-b")) { it })
        assertNull(state.next(here.copy(cwd = "/elsewhere")) { it })
        state.moveQueued(here, there) { it }
        assertNull(state.next(here) { it })
        assertEquals("send-1", state.next(there) { it }?.id)
    }

    @Test fun `uncertain attempt fences later submissions in that conversation only`() {
        val state = OutboxState()
        val first = pending("first").copy(files = emptyList())
        state.begin(first); state.failed(first.id, outcomeUnknown = true)
        state.enqueue(first.copy(id = "second"))
        state.enqueue(first.copy(id = "other", threadId = "separate"))
        assertNull(state.next(ComposerBinding("agent-a", "", "/work")) { it })
        assertEquals("other", state.next(ComposerBinding("agent-a", "separate", "/work")) { it }?.id)
    }
    @Test fun `definite rejection remains cancellable and does not discard other queued messages`() {
        val state = OutboxState()
        val entry = pending("first").copy(files = emptyList())
        state.enqueue(entry)
        state.enqueue(entry.copy(id = "second"))
        state.begin(state.get("first")!!)
        state.failed("first", outcomeUnknown = false)
        val here = ComposerBinding("agent-a", "", "/work")
        assertEquals(PendingSendStage.REJECTED, state.get("first")?.stage)
        assertNull(state.next(here) { it })
        assertEquals("draft", OutboxRecovery.draft("draft", state.values()))
        assertEquals(true, state.cancelQueued("first"))
        assertEquals("second", state.next(here) { it }?.id)
    }
    @Test fun `stale dialog cannot requeue or clear a background submission awaiting its receipt`() {
        val state = OutboxState()
        state.enqueue(pending().copy(files = emptyList(), threadId = "background"))
        val queuedAtOpen = state.get("send-1")!!
        state.begin(queuedAtOpen)
        val onWire = state.get("send-1")!!
        assertEquals(false, state.canActOn(queuedAtOpen, PendingSendStage.QUEUED))
        assertEquals(false, state.canActOn(onWire, PendingSendStage.WAITING))
        assertEquals(false, state.requeue(onWire))
        assertEquals(false, state.cancelQueued(onWire.id))
        val restarted = OutboxState(state.values().map { PendingSend.fromJson(it.toJson())!! })
        assertEquals(PendingSendStage.UNCONFIRMED, restarted.get(onWire.id)?.stage)
        assertNull(restarted.next(ComposerBinding("agent-a", "background", "/work")) { it })
    }

    @Test fun `explicit retry is allowed only on the current rejected or unconfirmed attempt`() {
        val state = OutboxState()
        state.enqueue(pending().copy(files = emptyList()))
        state.failed("send-1", outcomeUnknown = false)
        assertEquals(true, state.requeue(state.get("send-1")!!))
        state.begin(state.get("send-1")!!)
        state.failed("send-1", outcomeUnknown = true)
        val firstAttempt = state.get("send-1")!!
        assertEquals(true, state.requeue(firstAttempt))
        state.begin(state.get("send-1")!!)
        state.failed("send-1", outcomeUnknown = true)
        assertEquals(firstAttempt, state.get("send-1"))
        assertEquals(false, state.requeue(firstAttempt))
        assertEquals(true, state.requeue(state.get("send-1")!!))
    }

    @Test fun otherConversationsAreIndependentAndKeepTheirOriginalMode() {
        fun queued(id: String, thread: String, mode: ComposerMode? = null, path: String = "/work") =
            PendingSend(id, "agent", thread, path, id, emptyList(), "", false, "", 1L, mode = mode)
        val current = ComposerBinding("agent", "visible", "/work")
        val outbox = OutboxState()
        outbox.enqueue(queued("visible-1", "visible"))
        outbox.enqueue(queued("uncertain", "blocked"))
        outbox.failed("uncertain", outcomeUnknown = true)
        outbox.enqueue(queued("blocked-2", "blocked"))
        outbox.enqueue(queued("other-1", "other", ComposerMode.PLAN))
        outbox.enqueue(queued("other-2", "other", ComposerMode.DEFAULT))
        outbox.enqueue(queued("new-workspace", "", path = "/elsewhere"))
        val restored = OutboxState(outbox.values().map { PendingSend.fromJson(it.toJson())!! })
        assertEquals("other-1", restored.nextOther(current, { it }) { true }?.id)
        assertEquals(ComposerMode.PLAN, restored.nextOther(current, { it }) { true }?.mode)
        assertEquals("new-workspace", restored.nextOther(current, { it }) { it.threadId != "other" }?.id)
        restored.confirmed("other-1")
        assertEquals(ComposerMode.DEFAULT, restored.nextOther(current, { it }) { true }?.mode)
    }


    @Test fun failedStorageStopsOnlineSubmissionAndRestoresQueue() {
        val box = OutboxState()
        val value = pending().copy(files = emptyList())
        assertEquals(false, box.stage(value) { false })
        assertNull(box.get(value.id))
        box.enqueue(value)
        val queued = box.get(value.id)!!
        assertEquals(false, box.stage(queued) { false })
        assertEquals(queued, box.get(value.id))
    }

    @Test fun onlyMatchingReceiptResolvesCurrentUnknownDelivery() {
        val value = pending().copy(threadId = "thread", tracked = true)
        val box = OutboxState(listOf(PendingSend.fromJson(value.toJson())!!))
        val restored = box.get(value.id)!!
        assertEquals("new draft", OutboxRecovery.draft("new draft", box.values()))
        val result = JSONObject().put("threadId", "thread")
        for (status in listOf("created", "unknown", "pending")) {
            assertEquals(false, box.acknowledged(restored, result.put("status", status)))
        }
        for (status in listOf("accepted", "queued")) {
            assertEquals(true, box.acknowledged(restored, result.put("status", status)))
        }
        assertEquals(false, box.acknowledged(restored, result.put("threadId", "another")))
        box.confirmed(restored.id)
        assertEquals(false, box.acknowledged(restored, result.put("threadId", "thread")))
    }
}
