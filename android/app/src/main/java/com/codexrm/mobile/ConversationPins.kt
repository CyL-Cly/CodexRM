package com.codexrm.mobile

/** Resolve pins in the Agent's order, even if its metadata lookup omits a recent conversation. */
internal fun pinnedConversationRows(
    orderedIds: Set<String>,
    threads: List<ThreadSummary>,
    pinSummaries: List<ThreadSummary>,
): List<ThreadSummary> {
    if (orderedIds.isEmpty()) return emptyList()
    val byId = pinSummaries.associateByTo(HashMap()) { it.id }
    // Current list entries carry fresher titles and live activity.
    threads.forEach { if (it.id in orderedIds) byId[it.id] = it }
    return orderedIds.mapNotNull(byId::get)
}
