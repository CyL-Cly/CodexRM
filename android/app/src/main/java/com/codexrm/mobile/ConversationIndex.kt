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

/** Build a protocol item from the raw streamed text, keeping metadata from item events. */
internal fun cachedReplyItem(item: JSONObject?, id: String, type: String, text: String): JSONObject? {
    if (text.isEmpty() || (type != "agentMessage" && type != "plan" && type != "planMessage") ||
        item != null && (item.string("type") != type || item.optJSONArray("plan") != null)) return null
    return JSONObject(item?.toString() ?: "{}").put("id", id).put("type", type).put("text", text)
}

internal fun findCachedTurn(turns: JSONArray, id: String): JSONObject? =
    (0 until turns.length()).asSequence().mapNotNull(turns::optJSONObject).firstOrNull { it.string("id") == id }

/** Keep text from local deltas when a server snapshot omits it for a known turn. */
internal fun preserveCachedReplyText(snapshot: JSONObject, cachedThread: JSONObject): JSONObject {
    val cachedTurns = cachedThread.arrayAt("turns")
    val cachedById = (0 until cachedTurns.length()).mapNotNull(cachedTurns::optJSONObject).associateBy { it.string("id") }
    val turns = snapshot.arrayAt("turns")
    var changed = false
    val recoveredTurns = (0 until turns.length()).mapNotNull(turns::optJSONObject).map { turn ->
        val old = cachedById[turn.string("id")]?.arrayAt("items") ?: return@map turn
        val current = turn.arrayAt("items")
        val items = (0 until current.length()).mapNotNull(current::optJSONObject).toMutableList()
        val positions = items.mapIndexed { i, item -> item.string("id") to i }.toMap()
        var recoveredAny = false
        for (i in 0 until old.length()) {
            val item = old.optJSONObject(i) ?: continue
            val id = item.string("id").takeIf(String::isNotEmpty) ?: continue
            val position = positions[id]
            val latest = position?.let(items::get)
            if (!latest?.string("text").isNullOrEmpty()) continue
            val recovered = cachedReplyItem(latest ?: item, id, item.string("type"), item.string("text")) ?: continue
            if (recovered.string("phase").isEmpty() && item.string("phase").isNotEmpty()) recovered.put("phase", item.string("phase"))
            if (position == null) items.add(recovered) else items[position] = recovered
            recoveredAny = true
        }
        if (!recoveredAny) turn else {
            changed = true
            JSONObject(turn.toString()).put("items", JSONArray(items))
        }
    }
    return if (changed) JSONObject(snapshot.toString()).put("turns", JSONArray(recoveredTurns)) else snapshot
}

/** Merge sparse lifecycle events without discarding streamed items or confirmed user input. */
internal fun mergeCachedTurn(
    thread: JSONObject, turn: JSONObject, liveItems: List<JSONObject> = emptyList(), acknowledgedText: String = "",
): JSONObject {
    val id = turn.string("id")
    if (id.isEmpty()) return thread
    val existing = thread.arrayAt("turns")
    val previous = (0 until existing.length()).mapNotNull(existing::optJSONObject)
    val old = previous.firstOrNull { it.string("id") == id }
    val merged = LinkedHashMap<String, JSONObject>()
    fun addItems(values: JSONArray, source: String) {
        for (i in 0 until values.length()) values.optJSONObject(i)?.let { item ->
            val key = item.string("id").ifEmpty { "$source-$i" }
            val earlier = merged[key]
            val text = earlier?.string("text").orEmpty()
            val withText = if (item.string("text").isEmpty() && earlier?.string("type") == item.string("type")) {
                cachedReplyItem(item, key, item.string("type"), text) ?: item
            } else item
            val phase = earlier?.string("phase").orEmpty()
            merged[key] = if (phase.isNotBlank() && withText.string("phase").isEmpty()) {
                JSONObject(withText.toString()).put("phase", phase)
            } else withText
        }
    }
    old?.let { addItems(it.arrayAt("items"), "older") }
    addItems(turn.arrayAt("items"), "latest")
    addItems(JSONArray(liveItems), "live")
    val localKey = "$id:codexrm-acknowledged"
    val realUser = merged.entries.firstOrNull { (key, item) -> key != localKey && item.string("type") == "userMessage" }
    val replacedReceipt = if (realUser != null && merged.remove(localKey) != null) realUser.key else null
    if (realUser == null && acknowledgedText.isNotEmpty()) merged[localKey] = JSONObject().put("id", localKey).put("type", "userMessage")
        .put("content", ProtocolFormatter.input(acknowledgedText))
    val value = JSONObject(old?.toString() ?: "{}")
    for (key in turn.keys()) if (key != "items") value.put(key, turn.opt(key))
    // The initial turn/start response can follow an already received completion notification.
    if (old != null && old.string("status") in listOf("completed", "failed", "interrupted") && turn.string("status") == "inProgress") {
        value.put("status", old.string("status"))
    }
    // A real user item can arrive after streamed replies. Replace the synthetic receipt in its original position.
    val first = replacedReceipt ?: localKey.takeIf(merged::containsKey)
    val items = if (first == null) merged.values else listOf(merged.getValue(first)) + merged.filterKeys { it != first }.values
    value.put("items", JSONArray(items))
    val updated = if (old == null) previous + value else previous.map { if (it === old) value else it }
    return JSONObject(thread.toString()).put("turns", JSONArray(updated))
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
