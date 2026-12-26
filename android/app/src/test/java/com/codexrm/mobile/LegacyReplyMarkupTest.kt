package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class LegacyReplyMarkupTest {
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

    @Test fun oldWorkspaceSwitchIsDiscarded() {
        val old = JSONObject().put("path", "/qa").put("replyButtonsDisabled", true)
        val workspace = Workspace.fromJson(old)!!
        assertEquals("/qa", workspace.path)
        assertTrue(!workspace.toJson().has("replyButtonsDisabled"))
    }

    @Test fun oldActionsAreHiddenInHistoryAndDuringStreaming() {
        val item = JSONObject().put("type", "agentMessage").put("text", reply().replace("\n", "\r\n"))
        val message = ProtocolFormatter.fromItem(item)
        assertEquals("可选下一步", message.displayText)
        assertEquals(item.getString("text"), message.body)
        message.replyStreaming = true
        message.change(body = reply().substringBefore(buttons) + "[[")
        assertEquals("可选下一步", message.displayText)
    }

    @Test fun keepUserTextAndOrdinaryExamples() {
        assertEquals(reply(), ChatMessage("u", MessageKind.USER, "", reply()).displayText)
        val nested = "~~~~md\n${reply()}\n~~~~"
        for (source in listOf(nested, reply() + "\n正文", reply("invalid"), reply("[[{}]]"))) {
            assertEquals(source, ChatMessage("a", MessageKind.ASSISTANT, "", source).displayText)
        }
    }
}
