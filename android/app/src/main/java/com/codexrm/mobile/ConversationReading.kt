package com.codexrm.mobile

import org.json.JSONObject
import java.util.Locale

/** Keep questions and generated media usable even if the provider marks them as commentary. */
internal fun finalReplies(messages: List<ChatMessage>): List<ChatMessage> {
    val last = HashMap<String, ChatMessage>()
    for (row in messages) {
        if (row.kind != MessageKind.ASSISTANT || row.turnId.isEmpty()) continue
        if (row.phase == "final_answer" || row.phase.isEmpty() && last[row.turnId]?.phase != "final_answer") {
            last[row.turnId] = row
        }
    }
    return messages.filter { row ->
        when (row.kind) {
            MessageKind.TOOL -> false
            MessageKind.ASSISTANT -> row.questions.isNotEmpty() || row.images.isNotEmpty() || row.phase == "final_answer" ||
                row.phase.isEmpty() && (row.turnId.isEmpty() || last[row.turnId] === row)
            else -> true
        }
    }
}

internal fun contextUsage(usage: JSONObject): String? {
    val window = usage.optLong("modelContextWindow", -1)
    val used = usage.objectAt("last").optLong("totalTokens", -1)
    if (window <= 0 || used !in 0..window) return null
    return String.format(Locale.US, "上下文 %.0f%%", 100.0 * used / window)
}

internal fun turnStart(turn: JSONObject): Long =
    messageEpochMillis(turn.optLong("startedAt")).takeIf { it > 0 } ?: System.currentTimeMillis()

internal fun turnDuration(turn: JSONObject): Long? {
    turn.optLong("durationMs", -1).takeIf { it >= 0 }?.let { return it }
    val start = messageEpochMillis(turn.optLong("startedAt"))
    val end = messageEpochMillis(turn.optLong("completedAt"))
    return if (start > 0 && end >= start) end - start else null
}

internal fun taskTime(total: Long, wait: Long?): String {
    fun clock(ms: Long): String = String.format(Locale.US, "%d:%02d", ms / 60000, ms / 1000 % 60)
    if (wait == null) return "耗时 ${clock(total)}"
    val approval = wait.coerceIn(0, total)
    return "执行 ${clock(total - approval)} · 等待审批 ${clock(approval)}"
}

/** Union of overlapping approval intervals, keyed by turn. Duplicate resolutions are harmless. */
internal class ApprovalTimer(private var waited: Long = 0L) {
    private val pending = mutableSetOf<String>()
    private var since = 0L

    fun open(id: String, now: Long) {
        if (pending.add(id) && pending.size == 1) since = now
    }

    fun resolve(id: String, now: Long) {
        if (pending.remove(id) && pending.isEmpty()) waited += (now - since).coerceAtLeast(0)
    }

    fun elapsed(now: Long): Long = waited + if (pending.isEmpty()) 0 else (now - since).coerceAtLeast(0)
}

internal fun ChatListView.Anchor.encode(): String = JSONObject()
    .put("id", id).put("inset", rowInset).put("text", textOffset)
    .put("line", lineInset).put("header", groupHeader).toString()

internal fun readBookmark(value: String?): ChatListView.Anchor? = runCatching {
    val data = JSONObject(value ?: return null)
    ChatListView.Anchor(data.getString("id"), data.getInt("inset"), data.optInt("text", -1).takeIf { it >= 0 },
        data.getInt("line"), data.optBoolean("header"))
}.getOrNull()
