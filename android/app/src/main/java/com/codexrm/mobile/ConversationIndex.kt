package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject

/** Bound cached transcripts independently from the live/paged transcript. */
internal fun cachedThreadTail(thread: JSONObject, characterBudget: Int = 1_500_000): JSONObject {
    val result = JSONObject()
    for (key in thread.keys()) if (key != "turns") result.put(key, thread.opt(key))
    val turns = thread.arrayAt("turns")
    val kept = ArrayList<JSONObject>()
    var remaining = characterBudget
    for (i in turns.length() - 1 downTo maxOf(0, turns.length() - 60)) {
        val turn = turns.optJSONObject(i) ?: continue
        val size = turn.toString().length + 1
        if (size > remaining) {
            // Keep the boundary visible instead of silently losing the newest reply.
            kept += JSONObject().put("id", turn.string("id")).put("status", turn.string("status"))
                .put("codexrmHistoryOmitted", true)
            break
        }
        kept += turn
        remaining -= size
    }
    return result.put("turns", JSONArray(kept.asReversed()))
}

/** Last authoritative sidebar list, scoped to the paired device. Activity is never replayed offline. */
internal data class ConversationIndex(val threads: List<ThreadSummary>, val workspaces: List<Workspace>) {
    fun toJson(): JSONObject = JSONObject()
        .put("threads", JSONArray(threads.map {
            JSONObject().put("id", it.id).put("title", it.title).put("cwd", it.cwd)
                .put("updatedAt", it.updatedAt).put("createdAt", it.createdAt)
        }))
        .put("workspaces", JSONArray(workspaces.map { JSONObject().put("name", it.name).put("path", it.path) }))

    companion object {
        fun fromJson(value: JSONObject): ConversationIndex {
            val threads = value.arrayAt("threads")
            val workspaces = value.arrayAt("workspaces")
            return ConversationIndex(
                (0 until threads.length()).mapNotNull { threads.optJSONObject(it) }.mapNotNull {
                    val id = it.string("id").takeIf(String::isNotBlank) ?: return@mapNotNull null
                    ThreadSummary(id, it.string("title"), it.string("cwd"), false, it.optLong("updatedAt"), it.optLong("createdAt"))
                }.distinctBy { it.id },
                (0 until workspaces.length()).mapNotNull { workspaces.optJSONObject(it) }.mapNotNull {
                    val path = it.string("path").takeIf(String::isNotBlank) ?: return@mapNotNull null
                    Workspace(it.string("name"), path)
                }.distinctBy { it.path },
            )
        }
    }
}
