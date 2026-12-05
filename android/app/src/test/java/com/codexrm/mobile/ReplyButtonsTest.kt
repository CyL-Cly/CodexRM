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
}
