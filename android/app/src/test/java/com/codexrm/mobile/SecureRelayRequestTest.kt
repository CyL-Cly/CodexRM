package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class SecureRelayRequestTest {
    private fun device(serverUrl: String, token: String) = Device(
        clientId = "client-test",
        token = token,
        serverUrl = serverUrl,
        agentId = "agent-test",
        serverName = "PC",
        secureKey = "c2VjdXJlLWtleS10ZXN0",
    )

    @Test fun relaySocketRequestUsesR17SubprotocolAuthWithoutQueryToken() {
        val token = "0123456789abcdef0123456789abcdef"
        for (serverUrl in listOf(
            "https://rm.example.test",
            "https://rm.example.test/",
            "http://192.168.1.50:8080/",
            "https://rm.example.test/subpath",
        )) {
            val request = relaySocketRequest(device(serverUrl, token))
            assertNotNull(request)
            request!!
            val expected = clientWebSocketRequest(serverUrl, token)!!
            assertEquals(expected.url, request.url)
            assertEquals(expected.headers, request.headers)
            assertEquals(null, request.url.query)
            assertNull(request.url.queryParameter("token"))
            assertNull(request.url.fragment)
            assertFalse(request.url.toString().contains("token="))
            assertFalse(request.url.toString().contains(token))
            assertTrue(request.url.toString().endsWith("/api/v1/client/ws"))
            assertEquals("codexrm, codexrm.token.$token", request.header("Sec-WebSocket-Protocol"))
            assertNull(request.header("Authorization"))
        }
        assertEquals(
            "https://rm.example.test/api/v1/client/ws",
            relaySocketRequest(device("https://rm.example.test/", token))!!.url.toString(),
        )
    }

    @Test fun relaySocketRequestStripsStaleQueryAndNeverLeaksTokenForSpecialTokens() {
        val request = relaySocketRequest(device("https://rm.example.test/base?token=stale#frag", "tok_valid"))!!
        assertEquals("https://rm.example.test/base/api/v1/client/ws", request.url.toString())
        assertNull(request.url.query)
        assertFalse(request.url.toString().contains("stale"))
        assertEquals("codexrm, codexrm.token.tok_valid", request.header("Sec-WebSocket-Protocol"))

        val special = relaySocketRequest(device("https://rm.example.test", "tok,en"))!!
        assertEquals("codexrm", special.header("Sec-WebSocket-Protocol"))
        assertEquals("Bearer tok,en", special.header("Authorization"))
        assertFalse(special.url.toString().contains("tok,en"))
        assertFalse(special.url.toString().contains("token="))
    }

    @Test fun relaySocketRequestRejectsBlankTokenOrInvalidUrl() {
        assertNull(relaySocketRequest(device("https://rm.example.test", "")))
        assertNull(relaySocketRequest(device("https://rm.example.test", "   ")))
        assertNull(relaySocketRequest(device("not a valid url", "valid_token")))
        assertNull(relaySocketRequest(device("ftp://rm.example.test", "valid_token")))
    }
}
