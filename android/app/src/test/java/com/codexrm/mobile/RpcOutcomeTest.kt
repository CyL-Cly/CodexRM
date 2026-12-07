package com.codexrm.mobile

import org.json.JSONObject
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RpcOutcomeTest {
    @Test fun preservesMethodNotFoundForUnsupportedConversationDeletion() {
        val error = decodeCodexRpcError(JSONObject().put("code", -32601).put("message", "unknown method"))
        assertTrue((error as CodexRpcError).isUnknownMethod("thread/delete"))
        assertTrue(CodexRpcError("Invalid request: unknown variant `thread/delete`", -32600).isUnknownMethod("thread/delete"))
        assertFalse(CodexRpcError("thread/delete cannot remove an active thread", -32600).isUnknownMethod("thread/delete"))
    }

    @Test fun decodeUnknownOutcomeSeparatelyFromDefiniteRejection() {
        assertTrue(decodeCodexRpcError(JSONObject().put("code", -32098).put("message", "lost reply")) is RpcOutcomeUnknown)
        assertTrue(decodeCodexRpcError(JSONObject().put("code", -32602).put("message", "invalid model")) is CodexRpcError)
    }
}
