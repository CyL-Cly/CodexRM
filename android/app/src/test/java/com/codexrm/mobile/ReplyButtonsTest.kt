package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ReplyButtonsTest {
    private val buttons = """[[{"label":"看差异","prompt":"请列出改动"},{"label":"文档","url":"https://example.org/docs"}],[{"label":"下一步","prompt":"继续"}]]"""
    private fun reply(json: String = buttons) = "可选下一步\n\n```codexrm-actions\n$json\n```"

    @Test fun `format guidance is sent separately and kept out of Android chat and editable drafts`() {
        val draft = "Review the changes"
        val file = JSONObject().put("path", "C:/qa/test.png").put("name", "test.png").put("mimeType", "image/png")
        val original = ProtocolFormatter.input(draft, listOf(file))
        assertEquals(original.toString(), ReplyButtons.request(ProtocolFormatter.input(draft, listOf(file)), false).toString())
        val withRequest = ReplyButtons.request(ProtocolFormatter.input(draft, listOf(file)), true)
        assertEquals(original.length() + 1, withRequest.length())
        assertTrue(withRequest.getJSONObject(withRequest.length() - 1).getString("text").contains("codexrm-actions"))
        assertEquals(original.toString(), ReplyButtons.withoutRequest(withRequest).toString())
        val echo = ProtocolFormatter.fromItem(JSONObject().put("type", "userMessage").put("content", withRequest))
        assertEquals(draft, echo.body)
        assertEquals(original.toString(), echo.userInput.toString())
        assertEquals(draft, QueuedComposerDraft.fromInput(withRequest)?.text)
        assertEquals(listOf("test.png"), QueuedComposerDraft.fromInput(withRequest)?.files?.map { it.string("name") })

        val suffix = ReplyButtons.request(JSONArray(), true).getJSONObject(0).getString("text")
        val merged = ProtocolFormatter.input(draft + suffix)
        assertEquals(draft, QueuedComposerDraft.fromInput(merged)?.text)
        assertEquals(draft + "\nAbout codexrm-actions", QueuedComposerDraft.fromInput(ProtocolFormatter.input(draft + "\nAbout codexrm-actions"))?.text)
    }

    @Test fun `outbox stores the switch state without changing the draft`() {
        val pending = PendingSend("id", "agent", "thread", "/qa", "draft", emptyList(), "key", false, "", 1L, replyButtons = true)
        assertEquals(pending, PendingSend.fromJson(pending.toJson()))
        assertEquals(pending.copy(replyButtons = false), PendingSend.fromJson(pending.toJson().apply { remove("replyButtons") }))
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
