package com.codexrm.mobile

import org.json.JSONObject

internal data class BackgroundTurnUpdate(val threadId: String, val turn: JSONObject, val items: List<JSONObject>) {
    fun mergeInto(thread: JSONObject, acknowledgedText: String = ""): JSONObject {
        // Items from the terminal event are authoritative; keep earlier streamed items it omits.
        val streamed = mergeCachedTurn(thread, JSONObject().put("id", turn.string("id")), items, acknowledgedText)
        return mergeCachedTurn(streamed, turn)
    }
}

/** Capture only background submissions. Events can arrive before the turn/start response. */
internal class BackgroundTurnStreams {
    private data class Key(val threadId: String, val turnId: String)
    private val early = LinkedHashMap<Key, Stream>()
    private val active = LinkedHashMap<Key, Stream>()
    private var awaitingThread = ""

    val hasPendingUpdates: Boolean get() = active.values.any { it.dirty }

    fun awaitAcknowledgement(threadId: String) {
        finishAttempt()
        awaitingThread = threadId
    }

    fun acknowledge(threadId: String, accepted: JSONObject): BackgroundTurnUpdate {
        val key = Key(threadId, accepted.string("id"))
        val stream = early[key] ?: Stream()
        finishAttempt()
        if (key.turnId.isNotEmpty() && stream.completed == null && accepted.string("status") == "inProgress") {
            if (active.size >= 24) active.remove(active.keys.first())
            active[key] = stream
            stream.dirty = false // The receipt carries all events captured so far.
        }
        return stream.snapshot(key, stream.completed ?: accepted)
    }

    fun record(threadId: String, method: String, params: JSONObject): BackgroundTurnUpdate? {
        if (threadId.isEmpty()) return null
        val completion = if (method == "turn/completed") params.optJSONObject("turn") ?: return null else null
        val turnId = completion?.string("id") ?: params.string("turnId")
        if (turnId.isEmpty() || method !in eventMethods) return null
        val key = Key(threadId, turnId)
        val tracked = active[key]
        val stream = tracked ?: if (awaitingThread == threadId) early.getOrPut(key) {
            if (early.size >= 4) early.remove(early.keys.first())
            Stream()
        } else return null
        if (completion != null) {
            if (tracked != null) {
                active.remove(key)
                return stream.snapshot(key, completion)
            }
            // Do not attribute another turn's events to this submission while its ID is still unknown.
            stream.completed = completion
            return null
        }
        when (method) {
            "item/started", "item/completed", "item/updated" ->
                params.optJSONObject("item")?.let { stream.item(it, method == "item/completed", method == "item/updated") }
            "item/agentMessage/delta" -> stream.delta(params.string("itemId"), "agentMessage", params.string("delta"))
            "item/plan/delta" -> stream.delta(params.string("itemId"), "plan", params.string("delta"))
        }
        return null
    }

    fun drainUpdates(): List<BackgroundTurnUpdate> = active.mapNotNull { (key, stream) ->
        if (!stream.dirty) return@mapNotNull null
        stream.dirty = false
        stream.snapshot(key, JSONObject().put("id", key.turnId))
    }

    /** A lost receipt does not invalidate stream events already observed for that thread. */
    fun abandonAttempt(): List<BackgroundTurnUpdate> {
        val observed = early.map { (key, stream) ->
            stream.snapshot(key, stream.completed ?: JSONObject().put("id", key.turnId))
        }
        finishAttempt()
        return observed
    }

    fun finishAttempt() {
        awaitingThread = ""
        early.clear()
    }

    fun forgetThread(threadId: String) {
        active.keys.removeAll { it.threadId == threadId }
        early.keys.removeAll { it.threadId == threadId }
        if (awaitingThread == threadId) finishAttempt()
    }

    fun clear() {
        finishAttempt()
        active.clear()
    }

    private class Stream {
        private class Item(val type: String) {
            var metadata: JSONObject? = null
            var size = 0
            var finalText = false
            val text = StringBuilder()
        }

        private val items = LinkedHashMap<String, Item>()
        private var remaining = 500_000
        var completed: JSONObject? = null
        var dirty = false

        fun item(value: JSONObject, complete: Boolean, merge: Boolean = false) {
            val id = value.string("id")
            val type = value.string("type")
            if (id.isEmpty() || type.isEmpty()) return
            val item = getOrAdd(id, type) ?: return
            // A sparse update carries only the changed fields; keep the rest of the known item.
            val known = item.metadata
            val source = if (merge && known != null) mergeFields(known, value) else value
            val incomingText = source.string("text")
            val previousText = item.metadata?.string("text").orEmpty()
            val preserve = incomingText.isEmpty() && previousText.isNotEmpty()
            val encoded = if (preserve) (cachedReplyItem(source, id, type, previousText) ?: source).toString() else source.toString()
            val replaceText = complete && incomingText.isNotEmpty()
            val available = remaining + item.size + if (replaceText) item.text.length else 0
            if (encoded.length > available) return
            remaining = available - encoded.length
            item.size = encoded.length
            item.metadata = JSONObject(encoded)
            if (replaceText) {
                item.finalText = true
                item.text.clear()
            }
            dirty = true
        }

        private fun mergeFields(existing: JSONObject, incoming: JSONObject): JSONObject {
            val merged = JSONObject(existing.toString())
            for (key in incoming.keys()) merged.put(key, incoming.opt(key))
            return merged
        }

        fun delta(id: String, type: String, value: String) {
            if (id.isEmpty() || value.isEmpty() || remaining == 0) return
            val item = getOrAdd(id, type) ?: return
            if (item.finalText) return
            val limit = minOf(remaining, value.length)
            val end = if (limit < value.length && Character.isHighSurrogate(value[limit - 1])) limit - 1 else limit
            if (end == 0) return
            item.text.append(value, 0, end)
            remaining -= end
            dirty = true
        }

        private fun getOrAdd(id: String, type: String): Item? {
            val existing = items[id]
            if (existing != null) return existing.takeIf { it.type == type }
            if (items.size >= 256) return null
            return Item(type).also { items[id] = it }
        }

        fun snapshot(key: Key, turn: JSONObject) = BackgroundTurnUpdate(key.threadId, turn,
            items.mapNotNull { (id, item) -> cachedReplyItem(item.metadata, id, item.type, item.text.toString()) ?: item.metadata })
    }

    companion object {
        private val eventMethods = setOf("turn/completed", "item/started", "item/completed", "item/updated", "item/agentMessage/delta", "item/plan/delta")
    }
}
