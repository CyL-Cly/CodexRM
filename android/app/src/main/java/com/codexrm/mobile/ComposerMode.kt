package com.codexrm.mobile

import org.json.JSONObject

/** Null selection means use the thread's setting without an experimental override. */
internal enum class ComposerMode(val wire: String) {
    DEFAULT("default"), PLAN("plan");

    fun toggle(): ComposerMode = if (this == PLAN) DEFAULT else PLAN

    fun applyTo(params: JSONObject, model: String, effort: String) {
        require(model.isNotBlank())
        params.put("collaborationMode", JSONObject().put("mode", wire).put("settings", JSONObject()
            .put("model", model)
            .put("reasoning_effort", effort.takeIf(String::isNotBlank) ?: JSONObject.NULL)
            .put("developer_instructions", JSONObject.NULL)))
    }

    companion object {
        fun fromWire(value: String): ComposerMode? = entries.firstOrNull { it.wire == value }
        fun fromResponse(result: JSONObject): ComposerMode? =
            fromWire(result.objectAt("collaborationMode").string("mode"))
    }
}

internal data class PlanCommand(val prompt: String) {
    companion object {
        fun isMenuPrefix(input: String): Boolean = input.startsWith('/') && "/plan".startsWith(input)

        fun parse(input: String): PlanCommand? {
            val text = input.trimStart()
            if (!text.startsWith("/plan") || (text.length > 5 && !text[5].isWhitespace())) return null
            return PlanCommand(text.drop(5).trimStart())
        }
    }
}

internal data class TurnModel(val name: String, val effort: String = "") {
    companion object {
        fun from(result: JSONObject, thread: JSONObject): TurnModel {
            val settings = result.objectAt("collaborationMode").objectAt("settings")
            return TurnModel(result.string("model").ifEmpty { settings.string("model") }.ifEmpty { thread.string("model") },
                result.string("reasoningEffort").ifEmpty { settings.string("reasoning_effort") })
        }
    }
}
