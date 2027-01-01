package com.codexrm.mobile

import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class CodexClientWsAuthTest {
    private fun unauthorizedResponse(code: Int, body: String?): Response {
        val builder = Response.Builder()
            .request(Request.Builder().url("https://rm.example.test/api/v1/client/ws").build())
            .protocol(Protocol.HTTP_1_1)
            .code(code)
            .message("Status $code")
        if (body != null) {
            builder.body(body.toResponseBody("application/json; charset=utf-8".toMediaType()))
        }
        return builder.build()
    }

    private fun containsChinese(text: String): Boolean = text.any { it in '\u4e00'..'\u9fff' }

    @Test
    fun wsRequestUsesSubprotocolAndNeverLeaksTokenInUrl() {
        val token = "0123456789abcdef0123456789abcdef"
        for (serverUrl in listOf(
            "https://rm.example.test",
            "https://rm.example.test/",
            "http://192.168.1.50:8080/",
            "https://rm.example.test/subpath",
        )) {
            val request = clientWebSocketRequest(serverUrl, token)
            assertNotNull(request)
            request!!
            assertNull(request.url.query)
            assertNull(request.url.queryParameter("token"))
            assertEquals(null, request.url.fragment)
            assertFalse(request.url.toString().contains("token="))
            assertFalse(request.url.toString().contains(token))
            assertTrue(request.url.toString().endsWith("/api/v1/client/ws"))
            assertEquals("codexrm, codexrm.token.$token", request.header("Sec-WebSocket-Protocol"))
            assertNull(request.header("Authorization"))
        }
        val exact = clientWebSocketRequest("https://rm.example.test", token)!!
        assertEquals("https://rm.example.test/api/v1/client/ws", exact.url.toString())
    }

    @Test
    fun wsRequestStripsUnexpectedQueryAndFragmentFromBaseUrl() {
        val request = clientWebSocketRequest("https://rm.example.test/base?token=stale#frag", "tok_valid")!!
        assertEquals("https://rm.example.test/base/api/v1/client/ws", request.url.toString())
        assertNull(request.url.query)
        assertFalse(request.url.toString().contains("stale"))
    }

    @Test
    fun wsRequestFallsBackSafelyOnlyWhenTokenHasInvalidRfc6455Chars() {
        val tcharToken = "Az09-._~!#$%&'*+^`|"
        val tcharRequest = clientWebSocketRequest("https://rm.example.test", tcharToken)!!
        assertEquals("codexrm, codexrm.token.$tcharToken", tcharRequest.header("Sec-WebSocket-Protocol"))
        assertNull(tcharRequest.header("Authorization"))

        // Invalid RFC 6455 separators, but header-safe ASCII: fall back to Authorization Bearer header.
        for (token in listOf("tok,en", "tok:en", "tok/en", "tok(en)", "tok=en", "tok@en")) {
            val request = clientWebSocketRequest("https://rm.example.test", token)!!
            assertEquals("codexrm", request.header("Sec-WebSocket-Protocol"))
            assertEquals("Bearer $token", request.header("Authorization"))
            assertFalse(request.header("Sec-WebSocket-Protocol")!!.contains("codexrm.token."))
            assertNull(request.url.query)
            assertFalse(request.url.toString().contains("token="))
            assertFalse(request.url.toString().contains(token))
        }

        // Tokens unsafe in any HTTP header value must not throw and must not enter URL or subprotocol header.
        for (token in listOf("tok en", "tok\nen", "tok\ren", "中文token", "tok\ttab", "tok\u007f")) {
            val request = clientWebSocketRequest("https://rm.example.test", token)!!
            assertEquals("codexrm", request.header("Sec-WebSocket-Protocol"))
            assertNull(request.header("Authorization"))
            assertNull(request.url.query)
            assertFalse(request.url.toString().contains("token="))
        }
    }

    @Test
    fun wsRequestRefusesBlankTokenOrInvalidServerUrl() {
        for (token in listOf("", "   ", "\t\n")) {
            assertNull(clientWebSocketRequest("https://rm.example.test", token))
        }
        for (serverUrl in listOf("", "not a valid url", "ftp://rm.example.test", "https://")) {
            assertNull(clientWebSocketRequest(serverUrl, "valid_token"))
        }
    }

    @Test
    fun http401UnauthorizedStopsRetriesAndEmitsChineseMessage() {
        val response = unauthorizedResponse(401, "{\"error\":\"unauthorized\",\"code\":\"unauthorized\"}")
        val failure = resolveRelaySocketFailure(response)

        assertTrue(failure.stopRetrying)
        assertEquals("unauthorized", failure.code)
        assertNotNull(failure.message)
        assertTrue(containsChinese(failure.message!!))
        assertTrue(failure.message.contains("重新扫码"))
        // peekBody must not consume the underlying body.
        assertEquals("{\"error\":\"unauthorized\",\"code\":\"unauthorized\"}", response.body?.string())

        // Simulate repeated handshake 401s feeding CodexClient's failure handler: no reconnect is scheduled.
        var reconnectsScheduled = 0
        val surfaced = mutableListOf<String>()
        repeat(20) {
            val decision = resolveRelaySocketFailure(unauthorizedResponse(401, "{\"code\":\"unauthorized\"}"))
            if (decision.stopRetrying) surfaced.add(decision.message!!) else reconnectsScheduled++
        }
        assertEquals(0, reconnectsScheduled)
        assertEquals(20, surfaced.size)
        assertTrue(surfaced.all { it == failure.message })
    }

    @Test
    fun http401SecureRepairRequiredStopsRetriesWithSpecificChineseGuidance() {
        // Exact payload from server failWithCode(401, "secure_repair_required", "re-pair with a secure code").
        val body = "{\"error\":\"re-pair with a secure code\",\"code\":\"secure_repair_required\"}"
        val fromResponse = resolveRelaySocketFailure(unauthorizedResponse(401, body))
        val fromParts = resolveRelaySocketFailure(401, body)

        assertTrue(fromResponse.stopRetrying)
        assertEquals("secure_repair_required", fromResponse.code)
        assertEquals(fromResponse, fromParts)
        assertNotNull(fromResponse.message)
        assertTrue(containsChinese(fromResponse.message!!))
        assertTrue(fromResponse.message.contains("安全配对"))
        assertTrue(fromResponse.message.contains("加密配对码"))
        assertTrue(fromResponse.message.contains("重新扫码"))

        val generic = resolveRelaySocketFailure(401, "{\"code\":\"unauthorized\"}")
        assertNotEquals(generic.message, fromResponse.message)
    }

    @Test
    fun http401WithMissingMalformedOrUnknownBodyStillHaltsReconnects() {
        val bodies = listOf<String?>(
            null, "", "   ", "not json", "{", "{}", "{\"code\":null}", "{\"code\":401}",
            "{\"code\":\"unknown_code\"}", "{\"code\":\"evil\\ncode\"}", "x".repeat(20_000),
        )
        for (body in bodies) {
            val decision = resolveRelaySocketFailure(401, body)
            assertTrue(decision.stopRetrying)
            assertEquals("unauthorized", decision.code)
            assertNotNull(decision.message)
            assertTrue(containsChinese(decision.message!!))

            val responseDecision = resolveRelaySocketFailure(unauthorizedResponse(401, body))
            assertTrue(responseDecision.stopRetrying)
            assertTrue(containsChinese(responseDecision.message!!))
        }
        // Response without an explicit body and null response handling:
        assertTrue(resolveRelaySocketFailure(unauthorizedResponse(401, null)).stopRetrying)
        assertFalse(resolveRelaySocketFailure(null as Response?).stopRetrying)
    }

    @Test
    fun explicitPairingFailuresStopRetriesWithTheSameGuidanceAsThePairingPage() {
        for ((status, code) in listOf(
            409 to "pairing_claimed", 410 to "pairing_expired", 404 to "pairing_not_found",
            403 to "secure_repair_required",
        )) {
            val body = """{"code":" $code ","error":"upstream detail"}"""
            val response = unauthorizedResponse(status, body)
            val failure = resolveRelaySocketFailure(response)
            assertTrue(code, failure.stopRetrying)
            assertEquals(code, failure.code)
            assertEquals(pairingErrorMessage(status, code), failure.message)
            assertTrue(failure.message!!.contains("重新生成"))
            assertEquals(body, response.body?.string())
            assertEquals(failure, resolveRelaySocketFailure(status, "\uFEFF$body"))
        }
    }

    @Test
    fun unrelatedHttpFailuresMustNotInvalidatePairing() {
        for (status in listOf(404, 409, 410)) {
            for (body in listOf(null, "not json", """{"code":"other_conflict"}""")) {
                assertFalse(resolveRelaySocketFailure(unauthorizedResponse(status, body)).stopRetrying)
            }
        }
        assertFalse(resolveRelaySocketFailure(503, """{"code":"pairing_expired"}""").stopRetrying)
    }

    @Test
    fun non401FailuresKeepReconnectingUntilAuthFailureStopsThem() {
        val codes = listOf<Int?>(null, 403, 408, 500, 502, 503)
        for (code in codes) {
            val decision = resolveRelaySocketFailure(code, "{\"code\":\"unauthorized\"}")
            assertFalse("HTTP $code must not be treated as 401", decision.stopRetrying)
            assertNull(decision.code)
            assertNull(decision.message)
        }
        assertFalse(resolveRelaySocketFailure(unauthorizedResponse(502, "Bad Gateway")).stopRetrying)

        // Model a reconnect loop: transient errors schedule retries, one 401 stops further retries.
        var reconnectCount = 0
        var active = true
        val sequence = listOf(
            resolveRelaySocketFailure(null, null),
            resolveRelaySocketFailure(503, null),
            resolveRelaySocketFailure(502, null),
            resolveRelaySocketFailure(401, "{\"code\":\"secure_repair_required\"}"),
            resolveRelaySocketFailure(503, null),
            resolveRelaySocketFailure(null, null),
        )
        for (decision in sequence) {
            if (!active) break
            if (decision.stopRetrying) active = false else reconnectCount++
        }
        assertFalse(active)
        assertEquals(3, reconnectCount)
    }

    @Test
    fun blankTokenGuardConstantsCarryClearChineseGuidance() {
        assertTrue(containsChinese(WS_BLANK_TOKEN_MESSAGE))
        assertTrue(WS_BLANK_TOKEN_MESSAGE.contains("重新扫码"))
        assertTrue(containsChinese(WS_INVALID_URL_MESSAGE))
    }
}
