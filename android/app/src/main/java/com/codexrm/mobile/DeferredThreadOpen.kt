package com.codexrm.mobile

/** A delayed open is valid only until the next explicit navigation intent. */
internal data class DeferredThreadOpen(
    val agentId: String,
    val threadId: String,
    val silent: Boolean,
    val archived: Boolean,
    val navigationGeneration: Int,
) {
    fun stillRequested(agentId: String, generation: Int): Boolean = this.agentId == agentId && navigationGeneration == generation
}
