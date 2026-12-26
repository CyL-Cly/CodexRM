package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject

/** Hide metadata in old transcripts without creating actions or changing the original messages. */
internal object LegacyReplyMarkup {
    private const val FENCE = "codexrm-actions"

    // Read compatibility for conversations saved by the version that appended a user input item.
    private val instructions = "[CodexRM 回复按钮] 在最终回复末尾，如有适合用户选择的下一步，附一个 codexrm-actions 围栏。" +
        "围栏内是 JSON 二维数组（最多 3 行、每行 2 个按钮）。每个按钮是 " +
        "{\"label\":\"简短按钮名\",\"prompt\":\"可填入输入框的完整文本\"}，或用 url 代替 prompt（仅 HTTPS）。" +
        "仅当有用且不涉及敏感数据时提供；不要在正文里重复按钮 JSON。"

    private val requestSuffix = "\n\n$instructions"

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

    fun withoutActions(source: String, streaming: Boolean): String {
        if (!source.contains(FENCE)) return source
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
                        val payload = source.substring(bodyOffset, offset).trim()
                        if (streaming || isLegacyPayload(payload)) return source.take(actionOffset).trimEnd()
                        return source
                    }
                    open = ""
                    actionOffset = -1
                }
            }
            offset = nextLine
        }
        return if (streaming && actionOffset >= 0) source.take(actionOffset).trimEnd() else source
    }

    private fun isLegacyPayload(text: String): Boolean {
        if (text.length !in 2..6144 || !text.endsWith("]")) return false
        return runCatching {
            val rows = JSONArray(text)
            rows.length() in 1..3 && (0 until rows.length()).all { i ->
                val row = rows.getJSONArray(i)
                row.length() in 1..2 && (0 until row.length()).all { j ->
                    val entry = row.getJSONObject(j)
                    entry.has("label") && (entry.has("prompt") || entry.has("url"))
                }
            }
        }.getOrDefault(false)
    }
}
