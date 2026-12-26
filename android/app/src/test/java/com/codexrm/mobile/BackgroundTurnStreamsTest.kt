package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class BackgroundTurnStreamsTest {
    private fun turn(status: String, id: String = "target", vararg items: JSONObject) =
        JSONObject().put("id", id).put("status", status).put("items", JSONArray(items.toList()))

    private fun agentItem(id: String, text: String) = JSONObject().put("id", id).put("type", "agentMessage").put("text", text)

    private fun delta(id: String, text: String, turnId: String = "target") =
        JSONObject().put("turnId", turnId).put("itemId", id).put("delta", text)

    private fun completion(turn: JSONObject) = JSONObject().put("turn", turn)

    private fun cachedTurn(thread: JSONObject) = JSONObject(cachedThreadTail(thread).toString()).getJSONArray("turns").getJSONObject(0)

    @Test fun `sparse completion retains already streamed reply and completed items`() {
        val streams = BackgroundTurnStreams()
        streams.awaitAcknowledgement("background")
        streams.record("background", "item/agentMessage/delta", delta("reply", "before "))
        val receipt = streams.acknowledge("background", turn("inProgress"))
        val cache = receipt.mergeInto(JSONObject().put("id", "background"), "sent text")
        streams.record("background", "item/agentMessage/delta", delta("reply", "and after"))
        streams.record("background", "item/completed", JSONObject().put("turnId", "target").put("item", agentItem("done", "Full item")))
        streams.record("background", "item/completed", JSONObject().put("turnId", "target").put("item", agentItem("done", "")))
        assertTrue(streams.hasPendingUpdates)
        val persisted = streams.drainUpdates().single().mergeInto(cache)
        assertFalse(streams.hasPendingUpdates)
        val done = streams.record("background", "turn/completed", completion(turn("interrupted")))!!
        val restored = cachedTurn(done.mergeInto(persisted))
        assertEquals("interrupted", restored.string("status"))
        val rows = TurnRenderer.messages(restored, readOnly = false)
        assertEquals(listOf("sent text", "before and after", "Full item"), rows.filter { it.kind != MessageKind.STATUS }.map { it.body })
        assertTrue(streams.drainUpdates().isEmpty())
    }

    @Test fun `matching completion before acknowledgement wins without mixing candidates`() {
        val streams = BackgroundTurnStreams()
        streams.awaitAcknowledgement("background")
        streams.record("other", "item/agentMessage/delta", delta("reply", "unrelated device chat"))
        streams.record("background", "item/agentMessage/delta", delta("reply", "other turn", turnId = "mismatch"))
        streams.record("background", "turn/completed", completion(turn("completed", "mismatch")))
        streams.record("background", "item/agentMessage/delta", delta("reply", "streamed draft"))
        streams.record("background", "item/plan/delta", delta("plan", "plan draft"))
        val user = JSONObject().put("id", "real-user").put("type", "userMessage").put("content", ProtocolFormatter.input("sent"))
        assertNull(streams.record("background", "turn/completed", completion(turn("completed", "target", user, agentItem("reply", "final reply")))))
        val update = streams.acknowledge("background", turn("inProgress"))
        assertEquals("completed", update.turn.string("status"))
        val restored = cachedTurn(update.mergeInto(JSONObject(), "sent"))
        val items = restored.getJSONArray("items")
        assertEquals(3, items.length())
        assertEquals("real-user", items.getJSONObject(0).string("id"))
        assertEquals("final reply", items.getJSONObject(1).string("text"))
        assertEquals("plan draft", items.getJSONObject(2).string("text"))
        assertTrue(streams.drainUpdates().isEmpty())
        assertNull(streams.record("background", "turn/completed", completion(turn("completed"))))
    }

    @Test fun `lost receipt keeps observed content without claiming the message was accepted`() {
        val streams = BackgroundTurnStreams()
        streams.awaitAcknowledgement("background")
        streams.record("background", "item/agentMessage/delta", delta("reply", "cached without receipt"))
        val observed = streams.abandonAttempt().single()
        val restored = cachedTurn(observed.mergeInto(JSONObject()))
        val rows = TurnRenderer.messages(restored, readOnly = false)
        assertEquals(listOf("cached without receipt"), rows.map { it.body })
        assertTrue(streams.abandonAttempt().isEmpty())
    }

    @Test fun `sparse item updates merge into the item already streamed`() {
        val streams = BackgroundTurnStreams()
        streams.awaitAcknowledgement("background")
        streams.record("background", "item/started", JSONObject().put("turnId", "target").put("item",
            JSONObject().put("id", "call").put("type", "mcpToolCall").put("server", "cua_repl").put("tool", "js")))
        streams.record("background", "item/updated", JSONObject().put("turnId", "target").put("item",
            JSONObject().put("id", "call").put("type", "mcpToolCall").put("status", "completed")))
        val restored = cachedTurn(streams.acknowledge("background", turn("inProgress")).mergeInto(JSONObject().put("id", "background")))
        val item = restored.getJSONArray("items").getJSONObject(0)
        assertEquals("cua_repl", item.string("server"))
        assertEquals("js", item.string("tool"))
        assertEquals("completed", item.string("status"))
    }
}
