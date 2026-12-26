package com.codexrm.mobile

internal class ThreadListState {
    var entries: List<ThreadSummary> = emptyList()
        private set

    // A newly created thread can be absent from thread/list until its first turn is persisted.
    private val unlistedIds = mutableSetOf<String>()
    private val unlistedActiveIds = mutableSetOf<String>()
    private data class ActivityUpdate(val active: Boolean, val updatedAt: Long)
    private var activityDuringRefresh: MutableMap<String, ActivityUpdate>? = null

    private val runningTurns = mutableMapOf<String, String>()
    fun activeTurn(thread: String) = runningTurns[thread].orEmpty()

    val activeIds: Set<String>
        get() = entries.filter { it.active }.mapTo(unlistedActiveIds.toMutableSet()) { it.id }

    fun addCreated(thread: ThreadSummary) {
        if (entries.any { it.id == thread.id }) return
        unlistedIds.add(thread.id)
        entries = listOf(thread) + entries
    }

    /** Build a candidate refresh without publishing it; only a complete refresh may commit. */
    fun mergePage(accumulated: List<ThreadSummary>, page: List<ThreadSummary>): List<ThreadSummary> {
        val merged = LinkedHashMap<String, ThreadSummary>()
        accumulated.forEach { merged[it.id] = it }
        page.forEach { merged[it.id] = it }
        return merged.values.toList()
    }

    fun beginRefresh() {
        activityDuringRefresh = mutableMapOf()
    }

    fun cancelRefresh() {
        activityDuringRefresh = null
    }

    fun commit(values: List<ThreadSummary>) {
        values.forEach {
            unlistedIds.remove(it.id)
            unlistedActiveIds.remove(it.id)
        }
        // Earlier pages can describe the thread before a live start or completion arrived.
        val activity = activityDuringRefresh
        entries = values.map { thread ->
            activity?.get(thread.id)?.let { thread.copy(active = it.active, updatedAt = maxOf(thread.updatedAt, it.updatedAt)) }
                ?: thread
        } + entries.filter { it.id in unlistedIds }
        runningTurns.keys.retainAll(activeIds)
        cancelRefresh()
    }

    fun updateActivity(id: String, active: Boolean, updatedAt: Long, turnId: String = "") {
        if (id.isEmpty()) return
        if (active && turnId.isNotEmpty()) runningTurns[id] = turnId else runningTurns.remove(id)
        activityDuringRefresh?.set(id, ActivityUpdate(active, updatedAt))
        if (active && entries.none { it.id == id }) unlistedActiveIds.add(id) else unlistedActiveIds.remove(id)
        entries = entries.map { if (it.id == id) it.copy(active = active, updatedAt = updatedAt) else it }
    }

    fun remove(id: String) {
        runningTurns.remove(id)
        activityDuringRefresh?.remove(id)
        unlistedIds.remove(id)
        unlistedActiveIds.remove(id)
        entries = entries.filterNot { it.id == id }
    }

    fun clear() {
        cancelRefresh()
        unlistedIds.clear()
        unlistedActiveIds.clear()
        runningTurns.clear()
        entries = emptyList()
    }
}
