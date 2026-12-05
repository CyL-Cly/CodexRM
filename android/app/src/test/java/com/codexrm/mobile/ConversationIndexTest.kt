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
}
