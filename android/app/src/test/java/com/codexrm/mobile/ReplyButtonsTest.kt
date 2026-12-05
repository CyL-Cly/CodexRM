package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ReplyButtonsTest {
    private val buttons = """[[{"label":"看差异","prompt":"请列出改动"},{"label":"文档","url":"https://example.org/docs"}],[{"label":"下一步","prompt":"继续"}]]"""
    private fun reply(json: String = buttons) = "可选下一步\n\n```codexrm-actions\n$json\n```"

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
