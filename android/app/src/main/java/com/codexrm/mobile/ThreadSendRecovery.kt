package com.codexrm.mobile

internal const val THREAD_CONFLICT_FRIENDLY_PREFIX = "该会话正被电脑端 Codex 桌面应用占用"

private const val THREAD_CONFLICT_GUIDANCE =
    "该会话正被电脑端 Codex 桌面应用占用。请先在电脑上切换会话，或关闭桌面 Codex 后重试。也可以新建会话继续。"
private val closedRawDetail = Regex("（原始错误：[\\s\\S]*?）")
private val trailingRawDetail = Regex("（原始错误：[\\s\\S]*$")
private val repeatedInlineSpace = Regex("[ \\t]{2,}")
private val spaceBeforeChinesePunctuation = Regex("[ \\t]+([。！？；，])")
private val legacyAgentVersionPattern = Regex("^\\s*[vV]?0\\.")

// Mirrors RPC_OUTCOME_UNKNOWN in CodexClient: unknown-outcome requests were never rejected by a writer lock.
private const val rpcOutcomeUnknownCode = -32098

internal fun desktopWriterConflict(error: Exception?): Boolean =
    error is CodexRpcError && error.code != rpcOutcomeUnknownCode && isThreadConflictMessage(error.message)

internal fun isThreadConflictMessage(message: String?): Boolean {
    if (message.isNullOrEmpty()) return false
    return message.contains("active writer", ignoreCase = true) ||
        message.contains("thread-store conflict", ignoreCase = true) ||
        message.contains(THREAD_CONFLICT_FRIENDLY_PREFIX)
}

/** Toast/banner copy without the agent's trailing （原始错误：…） cause or raw English lock markers. */
internal fun compactThreadMessage(message: String?): String {
    val raw = message.orEmpty().trim()
    if (raw.isEmpty()) return ""
    val cleaned = raw
        .replace(closedRawDetail, "")
        .replace(trailingRawDetail, "")
        .replace(repeatedInlineSpace, " ")
        .replace(spaceBeforeChinesePunctuation, "$1")
        .trim()
    if (isThreadConflictMessage(raw)) {
        val cleanFriendly = cleaned.contains(THREAD_CONFLICT_FRIENDLY_PREFIX) &&
            !cleaned.contains("active writer", ignoreCase = true) &&
            !cleaned.contains("thread-store conflict", ignoreCase = true)
        return if (cleanFriendly) cleaned else THREAD_CONFLICT_GUIDANCE
    }
    return cleaned.ifEmpty { raw }
}

internal fun compactThreadError(error: Exception?, fallback: String = "操作失败，请重试"): String {
    val message = compactThreadMessage(error?.message)
    return message.ifEmpty { fallback }
}

/** Pre-1.0 agents (0.x, e.g. 0.6.44) predate friendly conflict guidance and newer capabilities. */
internal fun isLegacyAgentVersion(version: String?): Boolean =
    version != null && legacyAgentVersionPattern.containsMatchIn(version)

internal fun legacyAgentVersionHint(version: String?): String? {
    if (version == null || !isLegacyAgentVersion(version)) return null
    val normalized = version.trim().removePrefix("v").removePrefix("V")
    return "电脑端版本较旧（v$normalized），建议更新 Agent 以获得完整的连接与协作功能"
}

/** Maps raw peer transport strings (stdio/websocket/lan/p2p) to user-facing Chinese labels. */
internal fun transportModeLabel(mode: String?): String = when (mode?.trim()?.lowercase()) {
    "lan", "lan-direct", "local", "local-direct", "局域网直连" -> "局域网直连"
    "p2p", "p2p-direct", "direct", "direct-p2p", "quic", "p2p 直连" -> "P2P 直连"
    else -> "RM 中继"
}

/** Capability-based outdated hint; offline/connection messages stay transport diagnostics, not version hints. */
internal fun outdatedAgentCapabilityHint(message: String?): String? {
    val text = message?.trim().orEmpty()
    if (text.isEmpty()) return null
    if (!text.contains("不支持") && !text.contains("版本过旧") && !text.contains("版本过低")) return null
    return text
}

internal fun agentUpdateSummary(
    version: String?,
    capabilityHint: String? = null,
    fallback: String? = null,
): String {
    legacyAgentVersionHint(version)?.let { return it }
    capabilityHint?.trim()?.takeIf { it.isNotEmpty() }?.let { return it }
    fallback?.trim()?.takeIf { it.isNotEmpty() }?.let { return it }
    return "任务与排队消息结束后自动安装并重启"
}

internal fun providerDirectEditNote(direct: Boolean): String = if (direct) {
    "当前为 P2P 直连，可修改接入地址和密钥。直连中断时会自动回退到 RM 中继并重试直连，回退期间需恢复直连后才能保存密钥或现有接入地址。保存后选择该供应商即可使用新配置。"
} else {
    "当前通过 RM 中继连接，后台会自动重试 P2P 直连。名称、备注和默认模型现在即可保存；为保护凭据安全，密钥和现有接入地址需等 P2P 直连恢复后再修改。"
}

internal fun providerDirectRequiredError(isApiKey: Boolean): String =
    if (isApiKey) "当前通过 RM 中继连接，为保护密钥安全，请等待 P2P 直连恢复后再修改密钥"
    else "当前通过 RM 中继连接，请等待 P2P 直连恢复后再修改接入地址"

/** An unloaded thread also occurs after an Agent restart. Probe by resuming it before offering to close anything. */
internal fun threadNeedsResume(error: Exception?, threadId: String): Boolean {
    if (error !is CodexRpcError || threadId.isBlank()) return false
    if (isThreadConflictMessage(error.message)) return false
    val message = error.message.orEmpty().trim().trimEnd('.')
    return message.equals("thread not found", ignoreCase = true) ||
        message.equals("thread $threadId not found", ignoreCase = true) ||
        message.equals("thread not found: $threadId", ignoreCase = true) ||
        message.equals("no thread found for $threadId", ignoreCase = true) ||
        message.startsWith("thread is not loaded", ignoreCase = true) ||
        message.startsWith("thread $threadId is not loaded", ignoreCase = true)
}
