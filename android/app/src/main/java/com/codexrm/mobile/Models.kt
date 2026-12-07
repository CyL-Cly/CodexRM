package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject

internal data class Device(
    val clientId: String,
    val token: String,
    val serverUrl: String,
    val agentId: String,
    var serverName: String,
    var os: String = "",
    var appVersion: String = "",
    var online: Boolean = false,
    var pendingAgentUpdateFrom: String = "",
    val secureKey: String = "",
    var alias: String = "",
) {
    val displayName: String get() = alias.ifBlank { serverName.ifBlank { "未命名设备" } }

    fun toJson(): JSONObject = JSONObject()
        .put("clientId", clientId)
        .put("token", token)
        .put("secureKey", secureKey.takeIf { it.isNotEmpty() })
        .put("serverUrl", serverUrl)
        .put("agentId", agentId)
        .put("serverName", serverName)
        .put("alias", alias.takeIf { it.isNotBlank() })
        .put("os", os)
        .put("appVersion", appVersion)
        .put("pendingAgentUpdateFrom", pendingAgentUpdateFrom.takeIf { it.isNotBlank() })

    fun confirmAgentUpdate(version: String): Boolean {
        if (pendingAgentUpdateFrom.isBlank() || version.isBlank() || version == pendingAgentUpdateFrom) return false
        pendingAgentUpdateFrom = ""
        return true
    }

    companion object {
        fun fromJson(value: JSONObject): Device = Device(
            clientId = value.string("clientId"),
            token = value.string("token"),
            serverUrl = value.string("serverUrl"),
            agentId = value.string("agentId"),
            serverName = value.string("serverName").ifEmpty { "CodexRM" },
            os = value.string("os"),
            appVersion = value.string("appVersion"),
            pendingAgentUpdateFrom = value.string("pendingAgentUpdateFrom"),
            secureKey = value.string("secureKey"),
            alias = value.string("alias").trim(),
        )

        fun fromClaim(serverUrl: String, value: JSONObject): Device {
            val agent = value.objectAt("agent")
            return Device(
                clientId = value.string("clientId"),
                token = value.string("token"),
                serverUrl = serverUrl,
                agentId = agent.string("agentId"),
                serverName = agent.string("serverName").ifEmpty { "CodexRM" },
                os = agent.string("os"),
                appVersion = agent.string("appVersion"),
                online = agent.optBoolean("online"),
            ).also {
                require(it.clientId.isNotEmpty() && it.token.isNotEmpty() && it.agentId.isNotEmpty()) {
                    "配对响应缺少设备凭据"
                }
            }
        }
    }
}

internal const val WORKSPACE_THREAD_FOLD_THRESHOLD = 15
internal const val WORKSPACE_RECENT_THREAD_LIMIT = 10

internal data class ThreadSummary(
    val id: String,
    val title: String,
    val cwd: String,
    val active: Boolean,
    val updatedAt: Long = 0,
    val createdAt: Long = 0,
) {
    val lastActivityAt: Long get() = if (updatedAt != 0L) updatedAt else createdAt
}

internal data class Workspace(val name: String, val path: String, val replyButtonsDisabled: Boolean = false) {
    fun toJson(): JSONObject = JSONObject().put("name", name).put("path", path)
        .put("replyButtonsDisabled", replyButtonsDisabled)

    companion object {
        fun fromJson(value: JSONObject): Workspace? = value.string("path").takeIf(String::isNotBlank)?.let {
            Workspace(value.string("name"), it, value.optBoolean("replyButtonsDisabled"))
        }
    }
}

internal data class ModelOption(
    val providerId: String,
    val model: String,
    val label: String,
    val defaultEffort: String,
    val efforts: List<String>,
    val displayName: String = model,
    val providerNotes: String = "",
    val providerName: String = "",
)

internal enum class Delivery { RECEIVED, QUEUED, SENDING, UNKNOWN, REJECTED }

internal fun messageEpochMillis(value: Long): Long = when {
    value <= 0L -> 0L
    value < 100_000_000_000L -> value * 1000
    else -> value
}

internal enum class ReplyPhase { LEGACY, FINAL, NON_FINAL, NOT_ANSWER }

internal enum class MessageKind { USER, ASSISTANT, TOOL, ERROR, STATUS }

internal data class ChatMessage(
    val id: String,
    val kind: MessageKind,
    var title: String,
    var body: String,
    var status: String = "",
    var images: List<MessageImage> = emptyList(),
    var files: List<ArtifactCard> = emptyList(),
    var questions: List<AsyncQuestion> = emptyList(),
    var questionReplies: List<AsyncQuestionReply> = emptyList(),
    var sentAt: Long = 0L,
    var delivery: Delivery = Delivery.RECEIVED,
) {
    var turnId: String = ""
    var userInput: JSONArray? = null
    var outboxEchoId: String? = null
    var replyPhase = ReplyPhase.NOT_ANSWER
        set(value) { if (field != value) dirty = true; field = value }
    var legacyFinalReply = false
        set(value) { if (field != value) dirty = true; field = value }
    var replyStreaming = false
        set(value) {
            if (field != value) dirty = true
            field = value
        }
    private var presentedSource: String? = null
    private var presentedStreaming = false
    private var replyPresentation = ReplyPresentation("")
    fun presentation(): ReplyPresentation {
        if (replyPhase == ReplyPhase.NOT_ANSWER) return ReplyPresentation(body)
        val hideButtons = replyStreaming || replyPhase == ReplyPhase.NON_FINAL || replyPhase == ReplyPhase.LEGACY && !legacyFinalReply
        if (presentedSource != body || presentedStreaming != hideButtons) {
            replyPresentation = ReplyButtons.parse(body, hideButtons)
            presentedSource = body
            presentedStreaming = hideButtons
        }
        return replyPresentation
    }
    @Volatile var rendered: CharSequence? = null
    @Volatile var dirty = true
    fun change(title: String = this.title, body: String = this.body, status: String = this.status, images: List<MessageImage> = this.images, files: List<ArtifactCard> = this.files) {
        if (this.title == title && this.body == body && this.status == status && this.images == images && this.files == files) return
        this.title = title
        this.body = body
        this.status = status
        this.images = images
        this.files = files
        rendered = null
        dirty = true
    }
}

internal fun JSONObject.string(key: String): String = if (isNull(key)) "" else optString(key, "")
internal fun JSONObject.objectAt(key: String): JSONObject = optJSONObject(key) ?: JSONObject()
internal fun JSONObject.arrayAt(key: String) = optJSONArray(key) ?: org.json.JSONArray()
