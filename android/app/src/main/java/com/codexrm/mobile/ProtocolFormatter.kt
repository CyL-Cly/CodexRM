package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject

internal object ProtocolFormatter {
    private const val ELICITATION_METHOD = "mcpServer/elicitation/request"
    private val computerUseServers = setOf("cua_repl", "node_repl")

    fun thread(value: JSONObject): ThreadSummary {
        val preview = value.string("preview").lineSequence().firstOrNull().orEmpty()
        return ThreadSummary(
            id = value.string("id"),
            title = value.string("name").ifEmpty { preview.ifEmpty { "新会话" } }.take(80),
            cwd = value.string("cwd"),
            active = value.objectAt("status").string("type") == "active",
            updatedAt = value.optLong("updatedAt", value.optLong("createdAt")),
            createdAt = value.optLong("createdAt"),
        )
    }

    fun fromItem(item: JSONObject, stableId: String = ""): ChatMessage {
        // Identity must survive re-parsing the same page; object identity does not.
        val id = item.string("id").ifEmpty { stableId.ifEmpty { "item-${item.toString().hashCode()}" } }
        val type = item.string("type")
        val images = MessageImages.fromItem(item)
        val userInput = if (type == "userMessage") item.optJSONArray("content")?.let(ReplyButtons::withoutRequest) else null
        return when (type) {
            "userMessage" -> {
                val content = userInput ?: JSONArray()
                val replies = AsyncQuestions.repliesIn(content)
                ChatMessage(id, MessageKind.USER, "", userText(content, replies), questionReplies = replies)
            }
            "agentMessage" -> ChatMessage(id, MessageKind.ASSISTANT, "Codex", item.string("text"),
                files = ArtifactCard.fromItem(item), questions = AsyncQuestions.fromItem(item))
            "planMessage" -> ChatMessage(id, MessageKind.ASSISTANT, "Codex", item.string("text"))
            "imageView", "imageGeneration" -> ChatMessage(id, MessageKind.ASSISTANT, "Codex", item.string("text"), item.string("status"))
            "reasoning" -> ChatMessage(id, MessageKind.TOOL, "思考过程", reasoningText(item).bounded())
            "commandExecution" -> ChatMessage(
                id, MessageKind.TOOL, "运行命令",
                listOf(item.string("command"), item.string("aggregatedOutput").bounded())
                    .filter { it.isNotEmpty() }.joinToString("\n\n"),
                commandStatus(item),
            )
            "fileChange" -> ChatMessage(id, MessageKind.TOOL, "文件变更", fileChanges(item.arrayAt("changes")), item.string("status"), files = ArtifactCard.fromItem(item))
            "diff" -> ChatMessage(id, MessageKind.TOOL, "本轮变更", item.string("diff").bounded(), "Diff")
            "plan" -> if (item.optJSONArray("plan") != null) ChatMessage(id, MessageKind.TOOL, "执行计划", planText(item))
                else ChatMessage(id, MessageKind.ASSISTANT, "建议计划", item.string("text"))
            "mcpToolCall" -> {
                val surface = computerUseSurface(item)
                if (surface != null) ChatMessage(id, MessageKind.TOOL, computerUseTitle(item, surface), computerUseBody(item), item.string("status"))
                else ChatMessage(
                    id, MessageKind.TOOL, "${item.string("server").ifEmpty { "MCP" }} / ${item.string("tool").ifEmpty { "工具" }}",
                    MessageImages.printable(item.opt("result") ?: item.opt("arguments") ?: JSONObject()).toPrettyString().bounded(), item.string("status"),
                )
            }
            "dynamicToolCall" -> ChatMessage(id, MessageKind.TOOL, item.string("tool").ifEmpty { "工具" },
                MessageImages.printable(item.opt("contentItems") ?: item.opt("arguments")).toPrettyString().bounded(), item.string("status"))
            "webSearch" -> ChatMessage(
                id, MessageKind.TOOL, "搜索 · ${item.string("query")}",
                item.opt("action").toPrettyString().bounded(), item.string("status"),
            )
            "contextCompaction" -> ChatMessage(id, MessageKind.STATUS, "", "上下文已压缩")
            else -> ChatMessage(id, MessageKind.TOOL, type.ifEmpty { "执行事件" }, item.toPrettyString().bounded())
        }.also {
            it.images = images
            it.sentAt = messageEpochMillis(item.optLong("createdAt", item.optLong("startedAt")))
            it.userInput = userInput
            if (type == "agentMessage") it.replyPhase = when (item.string("phase")) {
                "final_answer" -> ReplyPhase.FINAL
                "" -> ReplyPhase.LEGACY
                else -> ReplyPhase.NON_FINAL
            }
        }
    }

    fun update(message: ChatMessage, item: JSONObject) {
        val formatted = fromItem(item)
        message.userInput = formatted.userInput
        // Sparse snapshots can omit phase even when an item notification supplied it.
        if (formatted.replyPhase != ReplyPhase.LEGACY || message.replyPhase == ReplyPhase.NOT_ANSWER) {
            message.replyPhase = formatted.replyPhase
        }
        message.change(formatted.title, formatted.body, formatted.status, formatted.images, formatted.files)
        if (message.questions != formatted.questions || message.questionReplies != formatted.questionReplies) {
            message.questions = formatted.questions
            message.questionReplies = formatted.questionReplies
            message.dirty = true
        }
    }

    fun userText(item: JSONObject): String {
        val content = ReplyButtons.withoutRequest(item.arrayAt("content"))
        return userText(content, AsyncQuestions.repliesIn(content))
    }

    private fun userText(content: JSONArray, replies: List<AsyncQuestionReply>): String {
        if (replies.isNotEmpty()) return replies.joinToString("\n\n") { "${it.question}\n${it.answer}" }
        val parts = ArrayList<String>(content.length())
        for (index in 0 until content.length()) {
            val value = content.optJSONObject(index)
            val text = value?.string("text").orEmpty()
            if (text.isNotEmpty()) for (line in text.lineSequence()) {
                val file = MessageImages.attachment(line)
                if (file != null && file.string("name").isNotEmpty() && file.string("path").isNotEmpty()) {
                    if (!MessageImages.isImage(file)) parts += "📎 ${file.string("name")} · ${AttachmentStore.sizeLabel(file.optLong("size"))}"
                } else parts += line
            }
        }
        return parts.joinToString("\n")
    }

    fun sandboxPolicy(mode: String): JSONObject = when (mode) {
        "read-only" -> JSONObject().put("type", "readOnly").put("networkAccess", false)
        "danger-full-access" -> JSONObject().put("type", "dangerFullAccess")
        else -> JSONObject()
            .put("type", "workspaceWrite")
            .put("writableRoots", JSONArray())
            .put("networkAccess", true)
            .put("excludeTmpdirEnvVar", false)
            .put("excludeSlashTmp", false)
    }

    fun input(text: String, files: List<JSONObject> = emptyList()): JSONArray = AttachmentStore.input(text, files)

    fun requestTitle(message: JSONObject): String {
        val method = message.string("method")
        return when {
            method.contains("commandExecution") -> "允许执行这条命令？"
            method.contains("fileChange") -> "允许修改文件？"
            method.contains("requestUserInput") -> "Codex 需要你的回答"
            method.contains("permissions") -> "允许请求的权限？"
            isElicitationApproval(message) -> elicitationTitle(message)
            else -> "Codex 需要你的操作"
        }
    }

    fun requestDetails(message: JSONObject): String {
        val params = message.objectAt("params")
        if (isElicitationApproval(message)) return elicitationDetails(message)
        val parts = ArrayList<String>()
        listOf("reason", "command", "cwd").forEach { key ->
            params.string(key).takeIf { it.isNotEmpty() }?.let(parts::add)
        }
        params.optJSONObject("permissions")?.let { parts += it.toPrettyString().bounded() }
        if (parts.isEmpty() && !params.has("questions")) parts += params.toPrettyString().bounded(16_384)
        return parts.joinToString("\n\n")
    }

    fun permissionDecisions(message: JSONObject): List<String> {
        if (isElicitationApproval(message)) {
            val persist = message.objectAt("params").objectAt("_meta").string("persist")
            val decisions = ArrayList<String>(listOf("accept"))
            // A persistent grant is only offered when the server allows one.
            if (persist.isEmpty() || persist == "always" || persist == "session") decisions += "acceptForSession"
            decisions += "decline"
            return decisions
        }
        val standard = listOf("accept", "acceptForSession", "decline")
        val available = message.objectAt("params").optJSONArray("availableDecisions") ?: return standard
        val supported = (0 until available.length()).mapNotNull { available.opt(it) as? String }.toSet()
        return (standard + "cancel").filter { it in supported }
    }

    fun permissionResult(message: JSONObject, decision: String): Any {
        if (isElicitationApproval(message)) {
            val result = JSONObject().put("action", when (decision) {
                "decline" -> "decline"
                "cancel" -> "cancel"
                else -> "accept"
            })
            if (decision == "acceptForSession") {
                val persist = message.objectAt("params").objectAt("_meta").string("persist")
                result.put("_meta", JSONObject().put("persist", if (persist == "session") "session" else "always"))
            }
            return result
        }
        if (message.string("method") == "item/permissions/requestApproval") {
            return JSONObject()
                .put("permissions", if (decision == "decline") JSONObject() else message.objectAt("params").objectAt("permissions"))
                .put("scope", if (decision == "acceptForSession") "session" else "turn")
        }
        return JSONObject().put("decision", decision)
    }

    fun permissionLabel(message: JSONObject, decision: String): String? {
        val elicitation = isElicitationApproval(message)
        return when (decision) {
            "accept" -> if (elicitation) "允许" else "允许一次"
            "acceptForSession" -> if (elicitation) "始终允许" else "本次会话允许"
            "decline" -> "拒绝"
            "cancel" -> "取消当前任务"
            else -> null
        }
    }

    /** Computer use confirmations arrive as MCP elicitations; the other modes still need raw input. */
    fun isElicitationApproval(message: JSONObject): Boolean {
        if (message.string("method") != ELICITATION_METHOD) return false
        val params = message.objectAt("params")
        if (params.objectAt("_meta").string("codex_approval_kind").isNotEmpty()) return true
        // A form elicitation asks for structured input, not for a decision.
        if ((params.objectAt("requestedSchema").optJSONObject("properties")?.length() ?: 0) > 0) return false
        return params.string("serverName") in computerUseServers
    }

    private fun elicitationTitle(message: JSONObject): String {
        val params = message.objectAt("params")
        if (params.objectAt("_meta").string("codex_approval_kind") == "codex_sensitive_action") return "允许执行敏感操作？"
        val server = params.string("serverName")
        return if (server in computerUseServers) "允许操作电脑？" else "允许 ${server.ifEmpty { "MCP" }} 执行操作？"
    }

    private fun elicitationDetails(message: JSONObject): String {
        val params = message.objectAt("params")
        val meta = params.objectAt("_meta")
        val parts = ArrayList<String>()
        params.string("message").takeIf(String::isNotEmpty)?.let(parts::add)
        meta.string("tool_name").takeIf(String::isNotEmpty)?.let(parts::add)
        meta.opt("tool_params")?.takeIf { it != JSONObject.NULL }?.let { parts += it.toPrettyString().bounded(8_192) }
        if (parts.isEmpty()) parts += params.toPrettyString().bounded(16_384)
        return parts.joinToString("\n\n")
    }

    private fun computerUseSurface(item: JSONObject): JSONObject? {
        val surface = item.objectAt("result").objectAt("_meta").optJSONObject("codex/toolSurface")
        if (surface != null && surface.string("kind") == "computerUse") return surface
        return if (item.string("server") in computerUseServers) JSONObject().put("kind", "computerUse") else null
    }

    private fun computerUseTitle(item: JSONObject, surface: JSONObject): String {
        val app = surface.objectAt("app")
        // A tool call can carry a huge script; only its short label belongs in a title.
        val label = item.objectAt("arguments").string("title").take(80)
            .ifEmpty { app.string("displayName").ifEmpty { app.string("appId") }.take(80) }
        return listOf("操作电脑", label).filter(String::isNotEmpty).joinToString(" · ")
    }

    private fun computerUseBody(item: JSONObject): String {
        val parts = ArrayList<String>()
        item.objectAt("arguments").string("code").takeIf(String::isNotEmpty)?.let(parts::add)
        val content = item.objectAt("result").arrayAt("content")
        val texts = (0 until content.length()).mapNotNull(content::optJSONObject)
            .filter { it.string("type") == "text" }.map { it.string("text") }.filter(String::isNotEmpty)
        if (texts.isNotEmpty()) parts += texts.joinToString("\n\n")
        item.opt("error")?.takeIf { it != JSONObject.NULL }?.let { parts += it.toPrettyString().bounded(4_096) }
        if (parts.isEmpty()) return MessageImages.printable(item.opt("result") ?: item.opt("arguments") ?: JSONObject()).toPrettyString().bounded()
        return parts.joinToString("\n\n").bounded()
    }

    private fun reasoningText(item: JSONObject): String {
        item.string("reasoningText").takeIf { it.isNotEmpty() }?.let { return it }
        val parts = ArrayList<String>()
        for (key in listOf("summary", "content")) {
            val array = item.arrayAt(key)
            for (index in 0 until array.length()) {
                when (val value = array.opt(index)) {
                    is String -> parts += value
                    is JSONObject -> parts += value.string("text")
                }
            }
        }
        return parts.filter { it.isNotEmpty() }.joinToString("\n")
    }

    private fun commandStatus(item: JSONObject): String = when (item.string("status")) {
        "completed" -> "退出码 ${if (item.has("exitCode")) item.optInt("exitCode") else 0}"
        "declined" -> "已拒绝"
        "" -> ""
        else -> "执行中"
    }

    private fun fileChanges(changes: JSONArray): String {
        val parts = ArrayList<String>(changes.length())
        for (index in 0 until changes.length()) {
            val change = changes.optJSONObject(index) ?: continue
            parts += "${change.string("path")}\n${change.string("diff")}".trimEnd().bounded()
        }
        return parts.joinToString("\n\n")
    }

    private fun planText(item: JSONObject): String {
        val plan = item.arrayAt("plan")
        if (plan.length() == 0) return item.string("text")
        val lines = ArrayList<String>(plan.length())
        for (index in 0 until plan.length()) {
            val step = plan.optJSONObject(index) ?: continue
            val mark = when (step.string("status")) { "completed" -> "✓"; "inProgress" -> "→"; else -> "○" }
            lines += "$mark ${step.string("step")}"
        }
        return lines.joinToString("\n")
    }
}

internal fun String.bounded(limit: Int = 65_536): String =
    if (length <= limit) this else "… 已省略 ${length - limit} 个字符 …\n" + substring(length - limit)

internal fun Any?.toPrettyString(): String = when (this) {
    null -> ""
    is JSONObject -> toString(2)
    is JSONArray -> toString(2)
    else -> toString()
}
