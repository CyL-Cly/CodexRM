package com.codexrm.mobile

import org.json.JSONObject

internal data class ApprovalScope(
    val agentId: String,
    val threadId: String,
    val turnId: String,
) {
    val complete: Boolean get() = agentId.isNotEmpty() && threadId.isNotEmpty() && turnId.isNotEmpty()
}

internal object ApprovalFilter {
    /**
     * A request is shown only in the exact thread it belongs to; a new chat shows
     * no thread-level requests. Missing thread ownership is quarantined rather than
     * guessed, because approving it in an unrelated chat would act on the original
     * request ID. Ordinary requests are scoped to the active turn when known;
     * unanswered non-blocking questions can outlive a successfully completed turn.
     */
    fun visible(
        scope: ApprovalScope?, agentId: String, threadId: String, turnId: String,
        nonBlockingQuestion: Boolean = false,
    ): Boolean {
        if (scope == null || threadId.isEmpty()) return false
        if (scope.agentId != agentId) return false
        if (scope.threadId.isEmpty() || scope.threadId != threadId) return false
        return nonBlockingQuestion || scope.turnId.isEmpty() || turnId.isEmpty() || scope.turnId == turnId
    }

    fun isNonBlockingQuestion(message: JSONObject): Boolean = message.string("method") == "item/tool/requestUserInput" &&
        !message.objectAt("params").optBoolean("isBlocking", true)

    /** Computer use confirmations are approvals delivered as MCP elicitations. */
    fun isPermissionRequest(message: JSONObject): Boolean = message.string("method") in setOf(
        "item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval",
    ) || ProtocolFormatter.isElicitationApproval(message)

    /** Batch actions never cross agents or threads, even if their request methods match. */
    fun canBatch(scopes: List<ApprovalScope>): Boolean {
        if (scopes.size < 2 || scopes.any { it.agentId.isEmpty() || it.threadId.isEmpty() }) return false
        return scopes.map { it.agentId to it.threadId }.distinct().size == 1
    }
}
