package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject

internal enum class PendingSendStage { QUEUED, WAITING, UNCONFIRMED, REJECTED }

/** A durable copy of a submission. It is removed only by an explicit RPC acknowledgement. */
internal data class PendingSend(
    val id: String,
    val agentId: String,
    val threadId: String,
    val cwd: String,
    val submittedText: String,
    val files: List<JSONObject>,
    val attachmentKey: String,
    val steer: Boolean,
    val expectedTurnId: String,
    val createdAt: Long,
    val stage: PendingSendStage = PendingSendStage.WAITING,
    val continuation: Boolean = false,
    val queuedSubmission: Boolean = false,
    val mode: ComposerMode? = null,
    val tracked: Boolean = false,
    val questionId: String = "",
) {
    fun toJson(): JSONObject = JSONObject()
        .put("id", id)
        .put("agentId", agentId)
        .put("threadId", threadId)
        .put("cwd", cwd)
        .put("submittedText", submittedText)
        .put("files", JSONArray(files))
        .put("attachmentKey", attachmentKey)
        .put("steer", steer)
        .put("expectedTurnId", expectedTurnId)
        .put("createdAt", createdAt)
        .put("stage", stage.name)
        .put("continuation", continuation)
        .put("queuedSubmission", queuedSubmission)
        .put("mode", mode?.wire)
        .put("tracked", tracked)
        .put("questionId", questionId)

    companion object {
        fun fromJson(value: JSONObject): PendingSend? {
            val id = value.string("id")
            val agentId = value.string("agentId")
            if (id.isEmpty() || agentId.isEmpty()) return null
            val files = value.arrayAt("files")
            return PendingSend(
                id = id,
                agentId = agentId,
                threadId = value.string("threadId"),
                cwd = value.string("cwd"),
                submittedText = value.string("submittedText"),
                files = (0 until files.length()).mapNotNull { files.optJSONObject(it) },
                attachmentKey = value.string("attachmentKey"),
                steer = value.optBoolean("steer"),
                expectedTurnId = value.string("expectedTurnId"),
                createdAt = value.optLong("createdAt"),
                continuation = value.optBoolean("continuation"),
                queuedSubmission = value.optBoolean("queuedSubmission", value.string("stage") == "QUEUED"),
                mode = ComposerMode.fromWire(value.string("mode")),
                tracked = value.optBoolean("tracked"),
                questionId = value.string("questionId"),
                stage = runCatching { PendingSendStage.valueOf(value.string("stage")) }
                    .getOrDefault(PendingSendStage.UNCONFIRMED),
            )
        }
    }
}

internal class OutboxState(initial: List<PendingSend> = emptyList()) {
    private val entries = LinkedHashMap<String, PendingSend>()

    init {
        initial.forEach {
            entries[it.id] = if (it.stage == PendingSendStage.WAITING) it.copy(stage = PendingSendStage.UNCONFIRMED) else it
        }
    }

    fun values(): List<PendingSend> = entries.values.toList()
    fun get(id: String): PendingSend? = entries[id]

    /** Roll back an in-memory mutation when its durable write failed. */
    fun restore(values: List<PendingSend>) {
        entries.clear()
        values.forEach { entries[it.id] = it }
    }

    fun stage(value: PendingSend, save: (List<PendingSend>) -> Boolean): Boolean {
        val previous = entries[value.id]
        begin(value)
        if (save(values())) return true
        if (previous == null) entries.remove(value.id) else entries[value.id] = previous
        return false
    }

    fun acknowledged(value: PendingSend, receipt: JSONObject): Boolean =
        canActOn(value, PendingSendStage.UNCONFIRMED) && value.tracked &&
            receipt.string("status") in setOf("accepted", "queued") &&
            value.threadId.isNotEmpty() && receipt.string("threadId") == value.threadId

    fun begin(value: PendingSend) {
        entries[value.id] = value.copy(stage = PendingSendStage.WAITING)
    }

    fun enqueue(value: PendingSend) {
        require(value.files.isEmpty() && !value.steer && !value.continuation)
        entries[value.id] = value.copy(stage = PendingSendStage.QUEUED, queuedSubmission = true)
    }

    fun next(binding: ComposerBinding, pathKey: (String) -> String): PendingSend? {
        val matching = matching(binding, pathKey)
        if (matching.any { it.stage != PendingSendStage.QUEUED }) return null
        return matching.firstOrNull()
    }

    /** A failure/unknown outcome blocks only that destination, not unrelated conversations. */
    fun nextOther(binding: ComposerBinding, pathKey: (String) -> String, eligible: (PendingSend) -> Boolean): PendingSend? =
        entries.values.firstOrNull { value ->
            value.agentId == binding.agentId && value.stage == PendingSendStage.QUEUED && eligible(value) &&
                !sameTarget(value, binding, pathKey) && next(ComposerBinding(value.agentId, value.threadId, value.cwd), pathKey) == value
        }

    private fun sameTarget(value: PendingSend, binding: ComposerBinding, pathKey: (String) -> String) =
        value.agentId == binding.agentId && value.threadId == binding.threadId &&
            (binding.threadId.isNotEmpty() || pathKey(value.cwd) == pathKey(binding.cwd))

    /** Dialog callbacks must still refer to the same record and never mutate an in-flight send. */
    fun canActOn(expected: PendingSend, vararg stages: PendingSendStage): Boolean =
        expected.stage != PendingSendStage.WAITING && expected.stage in stages && entries[expected.id] === expected

    fun requeue(expected: PendingSend): Boolean {
        if (!expected.queuedSubmission || !canActOn(expected, PendingSendStage.REJECTED, PendingSendStage.UNCONFIRMED)) return false
        enqueue(expected)
        return true
    }

    fun cancelQueued(id: String): Boolean {
        val state = entries[id]?.stage
        if (state != PendingSendStage.QUEUED && state != PendingSendStage.REJECTED) return false
        entries.remove(id)
        return true
    }

    fun moveQueued(from: ComposerBinding, to: ComposerBinding, pathKey: (String) -> String) {
        require(from.agentId == to.agentId)
        matching(from, pathKey).filter { it.stage == PendingSendStage.QUEUED }.forEach {
            update(it.copy(threadId = to.threadId, cwd = to.cwd, attachmentKey = to.attachmentKey(pathKey)))
        }
    }

    fun update(value: PendingSend) {
        if (entries.containsKey(value.id)) entries[value.id] = value
    }

    fun threadStarted(id: String, threadId: String, cwd: String, attachmentKey: String): PendingSend? {
        val current = entries[id] ?: return null
        val updated = current.copy(
            threadId = threadId,
            cwd = cwd,
            attachmentKey = attachmentKey,
            stage = PendingSendStage.WAITING,
        )
        entries[id] = updated
        return updated
    }

    /** A transport outcome does not prove that the server rejected the submission. */
    fun failed(id: String, outcomeUnknown: Boolean) {
        val current = entries[id] ?: return
        if (outcomeUnknown) entries[id] = current.copy(stage = PendingSendStage.UNCONFIRMED)
        else if (current.queuedSubmission) entries[id] = current.copy(stage = PendingSendStage.REJECTED)
        else entries.remove(id)
    }

    fun confirmed(id: String) {
        entries.remove(id)
    }

    fun matching(binding: ComposerBinding, pathKey: (String) -> String): List<PendingSend> =
        entries.values.filter { sameTarget(it, binding, pathKey) }
}

internal object OutboxRecovery {
    /** Restore the submission without duplicating it when edits were already saved together. */
    fun draft(savedDraft: String, pending: List<PendingSend>): String =
        pending.filter { it.questionId.isEmpty() && !it.tracked && !it.continuation && !it.queuedSubmission && it.stage != PendingSendStage.QUEUED }.sortedBy { it.createdAt }.fold(savedDraft) { current, value ->
            ComposerText.afterFailedSend(current, value.submittedText)
        }
}
