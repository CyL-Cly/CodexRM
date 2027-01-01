package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.IOException

class ThreadSendRecoveryTest {
    private val r9Full = "该会话正被电脑端 Codex 桌面应用占用（存在活跃写入者）。请先在桌面端关闭或切换该会话后重试，或新建会话继续。" +
        "（原始错误：failed to initialize thread persistence: thread-store conflict: thread 01a2b03d-7c2e-4f1a-9b8d-0123456789ab already has an active writer）"
    private val r9Clean = "该会话正被电脑端 Codex 桌面应用占用（存在活跃写入者）。请先在桌面端关闭或切换该会话后重试，或新建会话继续。"

    @Test fun `desktop writer conflict recognizes legacy markers and R9 friendly prefix`() {
        for (text in listOf(
            "failed to initialize thread persistence: thread-store conflict: thread 123 already has an active writer",
            "Thread 123 Already Has An Active Writer",
            "thread-store conflict: lock busy",
            "THREAD-STORE CONFLICT on resume",
            r9Full,
            "该会话正被电脑端 Codex 桌面应用占用（存在活跃写入者），请稍后重试",
            "该会话正被电脑端 Codex 桌面应用占用，请先关闭桌面端会话",
        )) {
            assertTrue("expected conflict for: $text", desktopWriterConflict(CodexRpcError(text)))
            assertTrue("expected conflict code -32000 for: $text", desktopWriterConflict(CodexRpcError(text, code = -32000)))
            assertTrue("text helper should agree for: $text", isThreadConflictMessage(text))
        }
    }

    @Test fun `desktop writer conflict keeps type and outcome unknown boundaries`() {
        assertFalse(desktopWriterConflict(null))
        assertFalse(desktopWriterConflict(IOException("active writer")))
        assertFalse(desktopWriterConflict(IllegalStateException("thread-store conflict")))
        assertFalse(desktopWriterConflict(RpcOutcomeUnknown("thread-store conflict: active writer")))
        assertFalse(desktopWriterConflict(CodexRpcError("thread-store conflict", code = -32098)))
        assertFalse(isThreadConflictMessage(null))
        assertFalse(isThreadConflictMessage(""))
        assertFalse(isThreadConflictMessage("网络连接超时，请检查网络"))
        assertFalse(isThreadConflictMessage("thread not found"))
        assertFalse(desktopWriterConflict(CodexRpcError("method not found", code = -32601)))
    }

    @Test fun `thread needs resume stays backwards compatible and never matches conflicts`() {
        val id = "01a2b03d"
        for (text in listOf(
            "thread not found",
            "Thread Not Found.",
            "thread $id not found",
            "thread not found: $id",
            "no thread found for $id",
            "thread is not loaded",
            "thread $id is not loaded anymore",
        )) {
            assertTrue("expected resume probe for: $text", threadNeedsResume(CodexRpcError(text), id))
        }
        assertFalse(threadNeedsResume(CodexRpcError("thread not found"), ""))
        assertFalse(threadNeedsResume(IOException("thread not found"), id))
        assertFalse(threadNeedsResume(CodexRpcError(r9Full), id))
        assertFalse(threadNeedsResume(CodexRpcError("thread-store conflict: thread not found? active writer"), id))
        assertFalse(threadNeedsResume(CodexRpcError("network timeout"), id))
    }

    @Test fun `compact conflict message strips raw cause and formats legacy English conflicts`() {
        assertEquals(r9Clean, compactThreadMessage(r9Full))
        assertEquals(r9Clean, compactThreadMessage("  $r9Full  "))
        assertEquals(r9Clean, compactThreadMessage("$r9Clean（原始错误：unclosed detail"))

        for (raw in listOf(
            "thread-store conflict: thread 123 already has an active writer",
            "Error: ACTIVE WRITER still present",
            "该会话正被电脑端 Codex 桌面应用占用: thread-store conflict active writer",
        )) {
            val compact = compactThreadMessage(raw)
            assertTrue(compact.contains(THREAD_CONFLICT_FRIENDLY_PREFIX))
            assertTrue(compact.contains("关闭桌面 Codex"))
            assertTrue(compact.contains("新建会话"))
            assertFalse(compact.contains("原始错误"))
            assertFalse(compact.contains("active writer", ignoreCase = true))
            assertFalse(compact.contains("thread-store", ignoreCase = true))
        }

        assertEquals(compactThreadMessage(r9Full), compactThreadError(CodexRpcError(r9Full)))
        assertEquals("自定义默认", compactThreadError(null, "自定义默认"))
        assertEquals("自定义默认", compactThreadError(CodexRpcError("   "), "自定义默认"))
    }

    @Test fun `compact message leaves normal copy intact`() {
        assertEquals("普通提示保持不变", compactThreadMessage("普通提示保持不变"))
        assertEquals("", compactThreadMessage(null))
        assertEquals("", compactThreadMessage("   "))
        assertEquals("无法连接（已重试 3 次）", compactThreadMessage("无法连接（已重试 3 次）"))
        assertEquals("超时", compactThreadMessage("超时（原始错误：socket closed）"))
    }

    @Test fun `legacy agent version detects 0x versions including 0-6-44`() {
        for (version in listOf("0.6.44", "v0.6.44", " 0.6.0 ", "0.6.15", "0.9.9", "V0.6.1")) {
            assertTrue("expected legacy for $version", isLegacyAgentVersion(version))
        }
        for (version in listOf("1.7.11", "v1.0.0", "10.0.0", "", "   ", "0", null)) {
            assertFalse("expected non-legacy for $version", isLegacyAgentVersion(version))
        }
        val hint = legacyAgentVersionHint("0.6.44")
        assertNotNull(hint)
        assertTrue(hint!!.contains("v0.6.44"))
        assertTrue(hint.contains("版本较旧") && hint.contains("建议更新"))
        assertNull(legacyAgentVersionHint("1.7.11"))
        assertNull(legacyAgentVersionHint(null))
    }

    @Test fun `transport labels map raw modes to Chinese without leaking stdio or websocket`() {
        for (mode in listOf("lan", "lan-direct", "local", "local-direct", "LAN", "局域网直连")) {
            assertEquals("局域网直连", transportModeLabel(mode))
        }
        for (mode in listOf("p2p", "p2p-direct", "direct", "direct-p2p", "quic", "P2P 直连")) {
            assertEquals("P2P 直连", transportModeLabel(mode))
        }
        for (mode in listOf("relay", "websocket", "stdio", "服务器中继", "", null, "unexpected")) {
            assertEquals("RM 中继", transportModeLabel(mode))
        }
    }

    @Test fun `outdated capability hint separates old agent from offline state`() {
        val unsupported = "此电脑 Agent 不支持供应商管理，请更新后重试。"
        assertEquals(unsupported, outdatedAgentCapabilityHint(unsupported))
        assertEquals("电脑 Agent 版本过旧，请更新", outdatedAgentCapabilityHint("电脑 Agent 版本过旧，请更新"))
        assertNull(outdatedAgentCapabilityHint("请连接这台电脑后重试。"))
        assertNull(outdatedAgentCapabilityHint(null))
        assertNull(outdatedAgentCapabilityHint("   "))
    }

    @Test fun `agent update summary prioritizes legacy version then capability and fallback`() {
        val legacy = agentUpdateSummary(version = "0.6.44", capabilityHint = "不支持", fallback = "旧摘要")
        assertTrue(legacy.contains("0.6.44") && legacy.contains("版本较旧"))

        val capability = "此电脑 Agent 不支持供应商管理，请更新后重试。"
        assertEquals(capability, agentUpdateSummary("1.7.11", capabilityHint = capability, fallback = "旧摘要"))
        assertEquals("旧摘要", agentUpdateSummary("1.7.11", fallback = " 旧摘要 "))
        val default = agentUpdateSummary(version = "")
        assertTrue(default.contains("自动安装") && default.contains("重启"))
    }

    @Test fun `provider P2P notes explain relay fallback and credential boundary`() {
        val directNote = providerDirectEditNote(true)
        assertTrue(directNote.contains("P2P 直连") && directNote.contains("RM 中继") && directNote.contains("回退"))

        val relayNote = providerDirectEditNote(false)
        assertTrue(relayNote.contains("RM 中继") && relayNote.contains("P2P 直连"))
        assertTrue(relayNote.contains("备注") && relayNote.contains("密钥"))

        val keyError = providerDirectRequiredError(isApiKey = true)
        val baseError = providerDirectRequiredError(isApiKey = false)
        assertTrue(keyError.contains("密钥") && keyError.contains("P2P 直连") && keyError.contains("RM 中继"))
        assertTrue(baseError.contains("接入地址") && baseError.contains("P2P 直连") && baseError.contains("RM 中继"))
    }
}
