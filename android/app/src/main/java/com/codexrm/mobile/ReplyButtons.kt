package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject
import java.net.URI

internal data class ReplyButton(val label: String, val prompt: String = "", val url: String = "")
internal data class ReplyPresentation(val text: String, val rows: List<List<ReplyButton>> = emptyList())

internal object ReplyButtons {
    const val FENCE = "codexrm-actions"
    const val PREF_KEY = "reply_buttons_enabled"
    private val instructions = "[CodexRM 回复按钮] 在最终回复末尾，如有适合用户选择的下一步，附一个 codexrm-actions 围栏。" +
        "围栏内是 JSON 二维数组（最多 3 行、每行 2 个按钮）。每个按钮是 " +
        "{\"label\":\"简短按钮名\",\"prompt\":\"可填入输入框的完整文本\"}，或用 url 代替 prompt（仅 HTTPS）。" +
        "仅当有用且不涉及敏感数据时提供；不要在正文里重复按钮 JSON。"

    // Use a separate text item rather than a mode override, so this also works on
    // older Agents and for turn/steer. The identical input is used for the RPC and its local echo.
    private val requestSuffix = "\n\n$instructions"

    fun request(input: JSONArray, enabled: Boolean): JSONArray = if (!enabled) input else input.put(
        JSONObject().put("type", "text").put("text", requestSuffix).put("text_elements", JSONArray()),
    )

    fun withoutRequest(input: JSONArray): JSONArray {
        var clean: JSONArray? = null
        for (index in 0 until input.length()) {
            val item = input.optJSONObject(index)
            val original = item?.takeIf { it.string("type") == "text" }?.string("text")
            val text = when {
                original == instructions -> ""
                else -> original?.removeSuffix(requestSuffix)
            }
            if (text != original) {
                val result = clean ?: JSONArray().also { copy ->
                    for (before in 0 until index) copy.put(input.opt(before))
                    clean = copy
                }
                if (!text.isNullOrEmpty()) result.put(JSONObject(item!!.toString()).put("text", text))
            } else clean?.put(input.opt(index))
        }
        return clean ?: input
    }

    private val fence = Regex("^ {0,3}(`{3,}|~{3,})(.*)$")

    fun parse(source: String, streaming: Boolean = false): ReplyPresentation {
        if (!source.contains(FENCE)) return ReplyPresentation(source)
        var open = ""
        var actionOffset = -1
        var bodyOffset = -1
        var offset = 0
        for (line in source.lineSequence()) {
            val lineEnd = offset + line.length
            var nextLine = lineEnd
            if (source.getOrNull(nextLine) == '\r') nextLine++
            if (source.getOrNull(nextLine) == '\n') nextLine++
            val match = fence.matchEntire(line)
            if (match != null) {
                val delimiter = match.groupValues[1]
                val info = match.groupValues[2].trim()
                if (open.isEmpty()) {
                    open = delimiter
                    if (delimiter[0] == '`' && info == FENCE) {
                        actionOffset = offset
                        bodyOffset = nextLine
                    }
                } else if (delimiter.first() == open.first() && delimiter.length >= open.length && info.isEmpty()) {
                    if (actionOffset >= 0 && (lineEnd until source.length).all { source[it].isWhitespace() }) {
                        if (streaming) return ReplyPresentation(source.take(actionOffset).trimEnd())
                        val json = source.substring(bodyOffset, offset).trim()
                        val rows = parseRows(json) ?: return ReplyPresentation(source)
                        return ReplyPresentation(source.take(actionOffset).trimEnd(), rows)
                    }
                    open = ""
                    actionOffset = -1
                }
            }
            offset = nextLine
        }
        return ReplyPresentation(if (streaming && actionOffset >= 0) source.take(actionOffset).trimEnd() else source)
    }

    private fun parseRows(text: String): List<List<ReplyButton>>? {
        if (text.length !in 2..6144 || !text.endsWith("]")) return null
        return runCatching {
            val input = org.json.JSONTokener(text)
            val rows = input.nextValue() as? JSONArray ?: return null
            if (input.nextClean() != '\u0000' || rows.length() !in 1..3) return null
            (0 until rows.length()).map { i ->
                val row = rows.optJSONArray(i) ?: return null
                if (row.length() !in 1..2) return null
                (0 until row.length()).map { j ->
                    val button = row.optJSONObject(j) ?: return null
                    val label = (button.opt("label") as? String)?.trim().orEmpty()
                    val prompt = (button.opt("prompt") as? String)?.trim().orEmpty()
                    val url = (button.opt("url") as? String)?.trim().orEmpty()
                    if (label.length !in 1..40 || label.any(Char::isISOControl) || prompt.length > 1500 ||
                        (prompt.isEmpty() == url.isEmpty()) || (url.isNotEmpty() && !isHttps(url))) return null
                    ReplyButton(label, prompt, url)
                }
            }
        }.getOrNull()
    }

    private fun isHttps(text: String): Boolean = text.length <= 2048 && runCatching {
        val uri = URI(text)
        uri.scheme.equals("https", ignoreCase = true) && !uri.host.isNullOrEmpty() && uri.userInfo == null
    }.getOrDefault(false)
}
