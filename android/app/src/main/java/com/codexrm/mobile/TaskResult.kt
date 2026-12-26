package com.codexrm.mobile

import org.json.JSONObject

internal object TaskResult {
    fun title(status: String): String? = when (status) {
        "completed" -> "Codex 任务已完成"
        "failed" -> "Codex 任务失败"
        "interrupted" -> "Codex 任务已中断"
        else -> null
    }

    fun terminal(method: String, params: JSONObject): JSONObject? {
        if (method == "error" && !params.optBoolean("willRetry") && params.string("turnId").isNotEmpty()) {
            return JSONObject().put("id", params.string("turnId")).put("status", "failed")
        }
        val turn = params.optJSONObject("turn") ?: return null
        return turn.takeIf { method == "turn/completed" && it.string("id").isNotEmpty() && title(it.string("status")) != null }
    }

    // Never report an older success when the tracked turn has not been saved yet.
    fun find(page: JSONObject, expected: String): JSONObject? {
        val turns = page.arrayAt("data")
        for (index in 0 until turns.length()) {
            val turn = turns.optJSONObject(index) ?: continue
            if (expected.isEmpty() || turn.string("id") == expected) return turn.takeIf { it.string("id").isNotEmpty() }
        }
        return null
    }
}
