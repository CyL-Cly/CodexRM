package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ReplyButtonsTest {
    private val buttons = """[[{"label":"看差异","prompt":"请列出改动"},{"label":"文档","url":"https://example.org/docs"}],[{"label":"下一步","prompt":"继续"}]]"""
    private fun reply(json: String = buttons) = "可选下一步\n\n```codexrm-actions\n$json\n```"

    @Test fun `legacy format guidance stays out of editable and displayed history`() {
        val draft = "Review the changes"
        val file = JSONObject().put("path", "C:/qa/test.png").put("name", "test.png").put("mimeType", "image/png")
        val original = ProtocolFormatter.input(draft, listOf(file))
        val legacy = "\n\n[CodexRM 回复按钮] 在最终回复末尾，如有适合用户选择的下一步，附一个 codexrm-actions 围栏。" +
            "围栏内是 JSON 二维数组（最多 3 行、每行 2 个按钮）。每个按钮是 " +
            "{\"label\":\"简短按钮名\",\"prompt\":\"可填入输入框的完整文本\"}，或用 url 代替 prompt（仅 HTTPS）。" +
            "仅当有用且不涉及敏感数据时提供；不要在正文里重复按钮 JSON。"
        val history = JSONArray(original.toString()).put(JSONObject().put("type", "text").put("text", legacy))
        val echo = ProtocolFormatter.fromItem(JSONObject().put("type", "userMessage").put("content", history))
        assertEquals(draft, echo.body)
        assertEquals(original.toString(), echo.userInput.toString())
        assertEquals(draft, QueuedComposerDraft.fromInput(history)?.text)
        assertEquals(draft, QueuedComposerDraft.fromInput(ProtocolFormatter.input(draft + legacy))?.text)
    }

    @Test fun `workspace cache keeps each opt-out and defaults old entries to enabled`() {
        val workspaces = listOf(Workspace("A", "/qa", replyButtonsDisabled = true), Workspace("B", "/qa-other"))
        val index = ConversationIndex(emptyList(), workspaces)
        assertEquals(workspaces, ConversationIndex.fromJson(index.toJson()).workspaces)
        assertEquals(false, Workspace.fromJson(JSONObject().put("path", "/old"))?.replyButtonsDisabled)
    }

    @Test fun `terminal rows are extracted with two different actions`() {
        val result = ReplyButtons.parse(reply().replace("\n", "\r\n"))
        assertEquals("可选下一步", result.text)
        assertEquals(listOf(2, 1), result.rows.map { it.size })
        assertEquals("请列出改动", result.rows[0][0].prompt)
        assertEquals("https://example.org/docs", result.rows[0][1].url)
    }

    @Test fun `partial or complete streaming markup never exposes live actions`() {
        assertEquals(ReplyPresentation("可选下一步"), ReplyButtons.parse(reply(), streaming = true))
        assertEquals(ReplyPresentation("可选下一步"), ReplyButtons.parse(reply().substringBefore(buttons) + "[[", streaming = true))
    }

    @Test fun `misplaced unsafe and malformed markup remains ordinary text`() {
        val invalid = listOf(reply(buttons.replace("https://example.org/docs", "javascript:alert(1)")),
            reply(buttons.replace("https://example.org/docs", "https://trusted.example@elsewhere.example")),
            reply(buttons.replace("https://example.org/docs", "intent://scan")),
            reply(buttons.dropLast(1)), reply() + "\n不是末尾", "````md\n${reply()}\n````")
        invalid.forEach { assertEquals(ReplyPresentation(it), ReplyButtons.parse(it)) }
        assertTrue(ChatMessage("u", MessageKind.USER, "", reply()).presentation().rows.isEmpty())
    }
    @Test fun progressAndPartialAnswersNeverOfferActions() {
        val body = "Report\n\n```codexrm-actions\n[[{\"label\":\"Next\",\"prompt\":\"Continue\"}]]\n```"
        fun item(id: String, phase: String = "") = org.json.JSONObject().put("type", "agentMessage")
            .put("id", id).put("text", body).put("phase", phase)
        val turn = org.json.JSONObject().put("status", "completed").put("items", org.json.JSONArray(listOf(
            item("commentary", "commentary"), item("partial", "partial_answer"), item("legacy-progress"), item("final", "final_answer"),
        )))
        val rows = TurnRenderer.messages(turn, false)
        assertEquals(listOf("final"), rows.filter { it.presentation().rows.isNotEmpty() }.map { it.id })
        val live = ProtocolFormatter.fromItem(item("commentary", "commentary"))
        ProtocolFormatter.update(live, item("commentary"))
        assertTrue(live.presentation().rows.isEmpty())
        val restored = TurnRenderer.messages(turn.put("items", org.json.JSONArray(listOf(item("old-1"), item("old-2")))), false)
        assertEquals(listOf("old-2"), restored.filter { it.presentation().rows.isNotEmpty() }.map { it.id })
        val streaming = TurnRenderer.messages(turn.put("status", "inProgress"), false)
        assertTrue(streaming.all { it.presentation().rows.isEmpty() })
    }

}
