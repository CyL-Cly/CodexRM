package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test

class ConversationIndexTest {
    @Test fun `cached recent list round trips without restoring stale online activity`() {
        val source = ConversationIndex(listOf(ThreadSummary("id", "Title", "/work", true, 100L, 42L)),
            listOf(Workspace("Work", "/work")))
        val result = ConversationIndex.fromJson(JSONObject(source.toJson().toString()))
        val thread = result.threads.single()
        assertEquals("id", thread.id)
        assertEquals("Title", thread.title)
        assertEquals("/work", thread.cwd)
        assertEquals(100L, thread.lastActivityAt)
        assertEquals(42L, thread.createdAt)
        assertFalse(thread.active)
        assertEquals(source.workspaces, result.workspaces)
    }

    @Test fun `incomplete and duplicate cached index entries are ignored`() {
        val thread = JSONObject().put("id", "kept")
        val json = JSONObject().put("threads", JSONArray().put(JSONObject()).put(thread).put(thread))
        val result = ConversationIndex.fromJson(json)
        assertEquals(listOf("kept"), result.threads.map { it.id })
        assertEquals(emptyList<Workspace>(), result.workspaces)
    }
    @Test fun `cached history retains the latest turns and marks a truncated older boundary`() {
        val huge = JSONObject().put("id", "large").put("items", "x".repeat(400))
        val recent = JSONObject().put("id", "recent")
        val thread = JSONObject().put("id", "test").put("turns", JSONArray().put(huge).put(recent))
        val turns = cachedThreadTail(thread, characterBudget = 60).getJSONArray("turns")
        assertEquals(true, turns.getJSONObject(0).optBoolean("codexrmHistoryOmitted"))
        assertEquals("recent", turns.getJSONObject(1).string("id"))
        assertEquals(400, thread.getJSONArray("turns").getJSONObject(0).string("items").length)
    }

    @Test fun `delta only reply survives sparse completion and offline rendering`() {
        val reply = cachedReplyItem(null, "reply", "agentMessage", "Streamed answer")!!
        val done = JSONObject().put("id", "turn").put("status", "completed")
        val cached = mergeCachedTurn(JSONObject().put("id", "thread"), done, listOf(reply))
        val reloaded = JSONObject(cachedThreadTail(cached).toString())
        val messages = TurnRenderer.messages(reloaded.getJSONArray("turns").getJSONObject(0), readOnly = false)
        assertEquals("reply", messages.single().id)
        assertEquals("Streamed answer", messages.single().body)
    }

    @Test fun `sparse snapshots retain streamed text without replacing authoritative text`() {
        val partial = JSONObject().put("id", "reply").put("type", "agentMessage").put("phase", "final_answer")
        val streamed = cachedReplyItem(partial, "reply", "agentMessage", "Streamed answer")!!
        fun snapshot(vararg items: JSONObject) = JSONObject().put("id", "thread").put("turns", JSONArray().put(
            JSONObject().put("id", "turn").put("status", "completed").put("items", JSONArray(items.toList())),
        ))
        val cached = snapshot(streamed)
        fun reply(thread: JSONObject) = thread.getJSONArray("turns").getJSONObject(0).getJSONArray("items").getJSONObject(0)
        assertEquals("Streamed answer", reply(preserveCachedReplyText(snapshot(), cached)).string("text"))
        val placeholder = JSONObject(partial.toString()).apply { remove("phase") }.put("createdAt", 123)
        val recovered = reply(preserveCachedReplyText(snapshot(placeholder), cached))
        assertEquals("Streamed answer", recovered.string("text"))
        assertEquals("final_answer", recovered.string("phase"))
        assertEquals(123, recovered.getInt("createdAt"))
        assertEquals("Server answer", reply(preserveCachedReplyText(snapshot(placeholder.put("text", "Server answer")), cached)).string("text"))
        assertFalse(partial.has("text"))
    }
}
