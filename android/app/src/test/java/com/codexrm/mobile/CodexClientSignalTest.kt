package com.codexrm.mobile

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Test

class CodexClientSignalTest {
    private val attemptId = "123e4567-e89b-12d3-a456-426614174000"

    @Test
    fun stopSignalAttachesSafeNativeFailureCodes() {
        val codes = listOf(
            "no_peer_candidate", "punch_no_udp", "punch_no_valid_udp", "punch_unconfirmed",
            "quic_handshake", "control_stream", "start_timeout", "offer_timeout", "peer_offer_timeout",
            "prepare", "handshake", "activation_timeout", "passive_timeout", "offer_send_timeout",
            "dual_unpredictable_nat", "lan_active", "pin_verify_failed",
        )
        for (code in codes) {
            val signal = buildP2PSignal("stop", attemptId, code)
            assertEquals(1, signal.getInt("version"))
            assertEquals("stop", signal.string("kind"))
            assertEquals(attemptId, signal.string("id"))
            assertEquals(code, signal.string("reason"))

            // Same envelope wrapping as sendSignal(): server reads p2p.reason into sig.Reason.
            val wire = JSONObject().put("type", "p2p").put("p2p", signal).toString()
            val decoded = JSONObject(wire)
            assertEquals("p2p", decoded.string("type"))
            assertEquals(code, decoded.getJSONObject("p2p").string("reason"))
        }
    }

    @Test
    fun stopSignalOmitsReasonForNullOrEmptySoServerUsesClientStopFallback() {
        for (signal in listOf(
            buildP2PSignal("stop", attemptId),
            buildP2PSignal("stop", attemptId, null),
            buildP2PSignal("stop", attemptId, ""),
        )) {
            assertFalse(signal.has("reason"))
            assertEquals("stop", signal.string("kind"))
            assertEquals(attemptId, signal.string("id"))
        }
        val noId = buildP2PSignal("stop")
        assertFalse(noId.has("id"))
        assertFalse(noId.has("reason"))
    }

    @Test
    fun stopSignalRejectsUnsafeReasonsMatchingServerAllowlist() {
        val unsafe = listOf(
            "bad\nreason", "bad\r\nid=fake", "reason with spaces", "1.2.3.4", "pin=123456",
            "token:abcdef", "evil;rm", "slash/arg", "quote\"x", "tab\there", "utf8_é",
            "123.45.67.89:9000", "punch_no_udp\nid=forged", "punch-no-udp", "punch.no.udp",
            "token_deadbeef\noutcome=active by=client reason=punch_no_udp", "超时",
        )
        for (raw in unsafe) {
            assertNull("expected null for unsafe reason <$raw>", sanitizeP2PReason(raw))
            val signal = buildP2PSignal("stop", attemptId, raw)
            assertFalse("unsafe reason must be omitted: <$raw>", signal.has("reason"))
            assertEquals("stop", signal.string("kind"))
        }
    }

    @Test
    fun reasonTruncatesTo40CharsMatchingServerSanitizeP2PReason() {
        assertEquals("valid_reason_42", sanitizeP2PReason("valid_reason_42"))
        assertEquals("a".repeat(40), sanitizeP2PReason("a".repeat(60)))
        assertEquals("a".repeat(40), sanitizeP2PReason("a".repeat(40)))
        assertNull(sanitizeP2PReason("a".repeat(39) + "é"))

        val signal = buildP2PSignal("stop", attemptId, "b".repeat(64))
        assertEquals("b".repeat(40), signal.string("reason"))
        assertEquals(40, signal.string("reason").length)
    }

    @Test
    fun nonStopSignalsKeepOptionalReasonAndVersionShape() {
        val begin = buildP2PSignal("begin")
        assertEquals(1, begin.getInt("version"))
        assertEquals("begin", begin.string("kind"))
        assertFalse(begin.has("reason"))

        val renew = buildP2PSignal("renew", attemptId)
        assertEquals("renew", renew.string("kind"))
        assertEquals(attemptId, renew.string("id"))
        assertFalse(renew.has("reason"))
    }
}
