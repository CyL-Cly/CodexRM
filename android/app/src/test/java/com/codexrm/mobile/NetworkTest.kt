package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.json.JSONObject

class NetworkTest {
    @Test fun r6ErrorCodesMapToActionableChineseMessages() {
        val cases = listOf(
            Triple(404, "pairing_not_found", listOf("找不到这个配对码", "重新生成")),
            Triple(410, "pairing_expired", listOf("配对码已过期", "重新生成")),
            Triple(409, "pairing_claimed", listOf("已被使用", "重新生成")),
            Triple(429, "capacity_exceeded", listOf("上限", "稍后再试")),
            Triple(401, "unauthorized", listOf("失效", "重新扫码配对")),
            Triple(401, "secure_repair_required", listOf("安全配对已升级", "加密配对码")),
        )
        for ((status, code, fragments) in cases) {
            val serverError = "server english detail for $code"
            val body = JSONObject().put("code", code).put("error", serverError).toString()
            val error = parseApiError(status, body)
            assertEquals(status, error.status)
            assertEquals(code, error.code)
            assertEquals(serverError, error.serverError)
            assertEquals(pairingErrorMessage(status, code, serverError), error.message)
            for (fragment in fragments) {
                assertTrue("Expected '$fragment' in ${error.message} for $code", error.message!!.contains(fragment))
            }
            assertFalse(error.message!!.contains("server english detail"))
        }
        assertTrue(pairingErrorMessage(429, "capacity_exceeded").contains("移除"))
    }

    @Test fun codeMappingUsesCodeBeforeServerMessageOrStatus() {
        val notFound = parseApiError(404, """{"code":"pairing_expired","error":"weird upstream text"}""")
        assertEquals(404, notFound.status)
        assertEquals("pairing_expired", notFound.code)
        assertTrue(notFound.message!!.contains("配对码已过期"))

        val missingErrorText = parseApiError(410, """{"code":"pairing_expired"}""")
        assertEquals("pairing_expired", missingErrorText.code)
        assertTrue(missingErrorText.message!!.contains("配对码已过期"))

        val paddedCode = parseApiError(409, """{"code":"  pairing_claimed  ","error":""}""")
        assertEquals("pairing_claimed", paddedCode.code)
        assertTrue(paddedCode.message!!.contains("已被使用"))

        val nonStringCode = parseApiError(400, """{"code":42,"error":"keep server text"}""")
        assertNull(nonStringCode.code)
        assertEquals("keep server text", nonStringCode.message)
        assertEquals(400, nonStringCode.status)
    }

    @Test fun legacyFallbackWithoutCodePreservesServerMessageAndHttpFallback() {
        val legacy = parseApiError(404, """{"error":"legacy pairing missing"}""")
        assertEquals(404, legacy.status)
        assertNull(legacy.code)
        assertEquals("legacy pairing missing", legacy.message)

        assertEquals("custom server detail", pairingErrorMessage(400, null, "custom server detail"))
        assertEquals("future code detail", pairingErrorMessage(409, "future_code", "future code detail"))
        assertEquals("HTTP 503", pairingErrorMessage(503, null, null))
        assertEquals("HTTP 503", pairingErrorMessage(503, null, ""))
        assertEquals("HTTP 502", pairingErrorMessage(502, null, "   "))
        assertEquals("HTTP 429", pairingErrorMessage(429, "unknown_code", ""))
        assertEquals(0, ApiException("legacy ctor").status)
        assertNull(ApiException("legacy ctor").code)
        assertEquals(404, ApiException("not found", 404).status)
    }

    @Test fun nonJsonHtmlEmptyAndBomErrorBodiesPreserveHttpStatus() {
        val html = parseApiError(502, "<html><body>Bad Gateway</body></html>")
        assertEquals(502, html.status)
        assertNull(html.code)
        assertEquals("HTTP 502", html.message)

        val empty = parseApiError(401, "")
        assertEquals(401, empty.status)
        assertEquals("HTTP 401", empty.message)

        val bom = parseApiError(401, "\uFEFF{\"code\":\"secure_repair_required\",\"error\":\"re-pair\"}")
        assertEquals(401, bom.status)
        assertEquals("secure_repair_required", bom.code)
        assertTrue(bom.message!!.contains("安全配对已升级"))

        val plain = parseApiError(503, "maintenance in progress")
        assertEquals(503, plain.status)
        assertEquals("maintenance in progress", plain.message)
    }

    @Test fun claimFailedCodeGetsChineseGuidance() {
        val error = parseApiError(400, """{"code":"claim_failed","error":"pairing failed"}""")
        assertEquals(400, error.status)
        assertEquals("claim_failed", error.code)
        assertTrue(error.message!!.contains("配对"))
        assertFalse(error.message!!.contains("pairing failed"))
    }

    @Test fun blankOrWhitespaceTokensNeverSendAuthorizationHeader() {
        for (token in listOf("", " ", "   ", "\t", "\r\n", "  \t  ")) {
            assertNull(bearerAuthorization(token))
            val request = buildApiRequest("https://relay.example/", "/api/v1/client/revoke", token, JSONObject())
            assertNull(request.header("Authorization"))
            assertEquals("POST", request.method)
            assertEquals("https://relay.example/api/v1/client/revoke", request.url.toString())
        }

        val defaultTokenRequest = buildApiRequest(
            "https://relay.example",
            "/api/v2/client/route",
            body = JSONObject().put("route", "r2.example/route"),
        )
        assertNull(defaultTokenRequest.header("Authorization"))
        assertNotNull(defaultTokenRequest.body)

        val getRequest = buildApiRequest("https://relay.example", "/api/v1/agents")
        assertEquals("GET", getRequest.method)
        assertNull(getRequest.body)
        assertNull(getRequest.header("Authorization"))
    }

    @Test fun validTokenIsTrimmedIntoBearerHeaderAndNeverPlacedInUrl() {
        val token = "  secret-pairing-token-xyz  "
        assertEquals("Bearer secret-pairing-token-xyz", bearerAuthorization(token))
        val request = buildApiRequest("https://relay.example", "/api/v1/client/revoke", token, JSONObject())
        assertEquals("Bearer secret-pairing-token-xyz", request.header("Authorization"))
        assertFalse(request.url.toString().contains("secret-pairing-token-xyz"))
        assertEquals("https://relay.example/api/v1/client/revoke", request.url.toString())
    }
}
