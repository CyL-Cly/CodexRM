package com.codexrm.mobile

import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test

class ConversationReadingTest {
    @Test fun filterKeepsFinalAnswerAcrossTurnsAndSearchCanStillSeeTools() {
        fun row(id: String, turn: String, phase: String = "", kind: MessageKind = MessageKind.ASSISTANT) =
            ChatMessage(id, kind, "Codex", "source $id", phase = phase).also { it.turnId = turn }
        val all = listOf(row("user", "a", kind = MessageKind.USER), row("thinking", "a", "commentary"),
            row("tool", "a", kind = MessageKind.TOOL), row("answer", "a", "final_answer"),
            row("earlier", "b"), row("latest", "b"), row("error", "c", kind = MessageKind.ERROR))
        assertEquals(listOf("user", "answer", "latest", "error"), finalReplies(all).map { it.id })
        assertEquals("tool", all.mapNotNull { conversationHit(it, "TOOL") }.single().id)
        assertEquals(7, all.mapNotNull { conversationHit(it, "source") }.size)
    }

    @Test fun searchCanMatchBeforeTheTruncatedToolPreview() {
        val item = JSONObject().put("type", "commandExecution").put("id", "long")
            .put("aggregatedOutput", "needle" + "x".repeat(70000))
        val turn = JSONObject().put("items", org.json.JSONArray().put(item))
        assertNull(conversationHit(TurnRenderer.messages(turn, false).single(), "needle"))
        val raw = TurnRenderer.messages(turn, false, fullText = true).single()
        assertEquals("long", conversationHit(raw, "needle")?.id)
    }

    @Test fun contextUsesLastRequestOnly() {
        val usage = JSONObject("""{"total":{"totalTokens":9000},"modelContextWindow":1000}""")
        assertNull(contextUsage(usage))
        usage.put("last", JSONObject().put("totalTokens", 375))
        assertEquals("上下文 38%", contextUsage(usage))
        assertNull(contextUsage(usage.put("modelContextWindow", 300)))
        assertNull(contextUsage(usage.put("modelContextWindow", JSONObject.NULL)))
    }

    @Test fun simultaneousApprovalsDoNotDoubleCount() {
        val timer = ApprovalTimer()
        timer.open("a", 1000)
        timer.open("b", 2000)
        timer.resolve("a", 3000)
        timer.resolve("a", 4000)
        assertEquals(4000L, timer.elapsed(5000))
        timer.resolve("b", 6000)
        assertEquals("执行 1:05 · 等待审批 0:05", taskTime(70000, timer.elapsed(70000)))
        assertEquals("耗时 1:10", taskTime(70000, null))
        val turn = JSONObject().put("startedAt", 100).put("completedAt", 170)
        assertEquals(70000L, turnDuration(turn))
        assertEquals(70456L, turnDuration(turn.put("durationMs", 70456)))
    }

    @Test fun anchorRoundTripIncludesTextAndGroup() {
        val anchor = ChatListView.Anchor("msg", 25, 480, 3, true)
        assertEquals(anchor, readBookmark(anchor.encode()))
        assertNull(readBookmark("broken"))
    }
}
