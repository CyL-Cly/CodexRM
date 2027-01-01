package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class DirectStatusTest {
    @Test fun directLabelShowsRouteAndActualAddressFamilyIndependently() {
        assertEquals("局域网直连 · IPv4", DirectStatus.Connected(lan = true, ipVersion = 4).label)
        assertEquals("局域网直连 · IPv6", DirectStatus.Connected(lan = true, ipVersion = 6).label)
        assertEquals("公网 P2P 直连 · IPv4", DirectStatus.Connected(lan = false, ipVersion = 4).label)
        assertEquals("公网 P2P 直连 · IPv6", DirectStatus.Connected(lan = false, ipVersion = 6).label)
    }

    @Test fun missingAddressFamilyIsNotAssumedToBeIpv4() {
        assertEquals("公网 P2P 直连 · IP 版本未知", DirectStatus.Connected(lan = false, ipVersion = 0).label)
    }

    @Test fun failedNegotiationExplainsTheCauseAndRelayChatWithoutShowingWireCodes() {
        val cases = mapOf(
            "passive_timeout" to "响应直连请求超时",
            "no_peer_candidate" to "未找到对方可用的直连地址",
            "dual_unpredictable_nat" to "双方网络",
            "punch_canceled" to "已取消",
            "agent_candidate_unverified" to "验证电脑端",
            "client_candidate_unverified" to "验证手机",
            "expired" to "协商已超时",
            "unexpected_remote_detail" to "未能建立直连",
        )
        for ((code, cause) in cases) {
            val suspended = code == "dual_unpredictable_nat"
            val message = directRelayStatus(directFailureReason(code), waitForChange = suspended).reason
            assertTrue(message, message.contains(cause))
            assertTrue(message, message.contains("RM 中继") && message.contains("聊天可正常使用"))
            assertFalse(message, message.contains(code))
            assertEquals(!suspended, message.contains("自动重试"))
            assertEquals(suspended, message.contains("连接变化"))
        }
    }

    @Test fun expiredActiveSessionIsDistinctFromNegotiationTimeout() {
        assertTrue(directFailureReason("expired", wasConnected = true).contains("会话已到期"))
        assertEquals("直连已断开。", directFailureReason("unknown", wasConnected = true))
    }
}
