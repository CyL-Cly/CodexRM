package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ApprovalStateTest {
    private val scope = ApprovalScope("agent-a", "thread-a", "turn-a")

    @Test fun `approval is visible only to its own agent thread and turn`() {
        assertTrue(ApprovalFilter.visible(scope, "agent-a", "thread-a", "turn-a"))
        assertFalse(ApprovalFilter.visible(scope, "agent-b", "thread-a", "turn-a"))
        assertFalse(ApprovalFilter.visible(scope, "agent-a", "thread-b", "turn-a"))
        assertFalse(ApprovalFilter.visible(scope, "agent-a", "thread-a", "turn-b"))
    }

    @Test fun `nonblocking questions remain answerable across turns only in their own chat`() {
        val question = JSONObject().put("method", "item/tool/requestUserInput").put("params", JSONObject())
        assertFalse(ApprovalFilter.isNonBlockingQuestion(question))
        question.getJSONObject("params").put("isBlocking", false)
        assertTrue(ApprovalFilter.isNonBlockingQuestion(question))
        assertTrue(ApprovalFilter.visible(scope, "agent-a", "thread-a", "turn-b", nonBlockingQuestion = true))
        assertFalse(ApprovalFilter.visible(scope, "agent-b", "thread-a", "turn-b", nonBlockingQuestion = true))
        assertFalse(ApprovalFilter.visible(scope, "agent-a", "thread-b", "turn-b", nonBlockingQuestion = true))
        question.put("method", "item/commandExecution/requestApproval")
        assertFalse(ApprovalFilter.isNonBlockingQuestion(question))
    }

    @Test fun `new chat never exposes thread approvals`() {
        assertFalse(ApprovalFilter.visible(scope, "agent-a", "", "turn-a"))
        assertFalse(ApprovalFilter.visible(scope, "agent-a", "", ""))
        assertFalse(ApprovalFilter.visible(null, "agent-a", "thread-a", "turn-a"))
    }

    @Test fun `missing thread ownership is quarantined instead of leaking across threads`() {
        // A request without threadId must never be guessed into whichever chat is open.
        assertFalse(ApprovalFilter.visible(scope.copy(threadId = ""), "agent-a", "thread-a", "turn-a"))
        assertFalse(ApprovalFilter.visible(scope.copy(threadId = ""), "agent-a", "thread-b", "turn-a"))
        // Missing turnId is still answerable inside the exact owning thread.
        assertTrue(ApprovalFilter.visible(scope.copy(turnId = ""), "agent-a", "thread-a", "turn-a"))
        assertTrue(ApprovalFilter.visible(scope.copy(turnId = ""), "agent-a", "thread-a", ""))
        assertTrue(ApprovalFilter.visible(scope, "agent-a", "thread-a", ""))
    }

    @Test fun `command approval respects the server decision list`() {
        val request = JSONObject().put("method", "item/commandExecution/requestApproval")
        val params = JSONObject().put("availableDecisions", JSONArray()
            .put("accept").put(JSONObject().put("acceptWithExecpolicyAmendment", JSONObject())).put("cancel"))
        request.put("params", params)
        assertEquals(listOf("accept", "cancel"), ProtocolFormatter.permissionDecisions(request))
        params.put("availableDecisions", JSONArray().put("acceptForSession"))
        assertEquals(listOf("acceptForSession"), ProtocolFormatter.permissionDecisions(request))
        params.put("availableDecisions", JSONArray())
        assertTrue(ProtocolFormatter.permissionDecisions(request).isEmpty())
        params.remove("availableDecisions")
        assertEquals(listOf("accept", "acceptForSession", "decline"), ProtocolFormatter.permissionDecisions(request))
    }

    @Test fun `session permission reply grants only the requested permissions`() {
        val permissions = JSONObject().put("network", JSONObject().put("enabled", true))
        val request = JSONObject().put("method", "item/permissions/requestApproval")
            .put("params", JSONObject().put("permissions", permissions))
        assertTrue("acceptForSession" in ProtocolFormatter.permissionDecisions(request))
        val result = ProtocolFormatter.permissionResult(request, "acceptForSession") as JSONObject
        assertEquals("session", result.getString("scope"))
        assertEquals(permissions.toString(), result.getJSONObject("permissions").toString())
    }

    @Test fun `batch cannot cross agents or threads`() {
        assertTrue(ApprovalFilter.canBatch(listOf(scope, scope.copy(turnId = "turn-b"))))
        assertFalse(ApprovalFilter.canBatch(listOf(scope, scope.copy(threadId = "thread-b"))))
        assertFalse(ApprovalFilter.canBatch(listOf(scope, scope.copy(agentId = "agent-b"))))
        assertFalse(ApprovalFilter.canBatch(listOf(scope, scope.copy(threadId = ""))))
        assertFalse(ApprovalFilter.canBatch(listOf(scope)))
    }

    private fun elicitation(meta: JSONObject, params: JSONObject = JSONObject()): JSONObject = JSONObject()
        .put("method", "mcpServer/elicitation/request")
        .put("params", params.put("serverName", "cua_repl").put("threadId", "thread-a").put("_meta", meta))

    @Test fun `computer use elicitation is an approval with an optional persistent grant`() {
        val request = elicitation(
            JSONObject().put("codex_approval_kind", "mcp_tool_call").put("tool_name", "js")
                .put("tool_params", JSONObject().put("title", "点击登录")),
            JSONObject().put("message", "允许操作电脑？"),
        )
        assertTrue(ApprovalFilter.isPermissionRequest(request))
        assertEquals("允许操作电脑？", ProtocolFormatter.requestTitle(request))
        assertEquals(listOf("accept", "acceptForSession", "decline"), ProtocolFormatter.permissionDecisions(request))
        assertEquals(
            listOf("允许", "始终允许", "拒绝"),
            ProtocolFormatter.permissionDecisions(request).map { ProtocolFormatter.permissionLabel(request, it) },
        )
        val details = ProtocolFormatter.requestDetails(request)
        assertTrue(details.contains("允许操作电脑？"))
        assertTrue(details.contains("js"))
        val once = ProtocolFormatter.permissionResult(request, "accept") as JSONObject
        assertEquals("accept", once.getString("action"))
        assertFalse(once.has("_meta"))
        val always = ProtocolFormatter.permissionResult(request, "acceptForSession") as JSONObject
        assertEquals("accept", always.getString("action"))
        assertEquals("always", always.getJSONObject("_meta").getString("persist"))
        assertEquals("decline", (ProtocolFormatter.permissionResult(request, "decline") as JSONObject).getString("action"))
    }

    @Test fun `session persistence and refused persistence follow the server metadata`() {
        val session = elicitation(JSONObject().put("codex_approval_kind", "mcp_tool_call").put("persist", "session"))
        assertEquals(listOf("accept", "acceptForSession", "decline"), ProtocolFormatter.permissionDecisions(session))
        val granted = ProtocolFormatter.permissionResult(session, "acceptForSession") as JSONObject
        assertEquals("session", granted.getJSONObject("_meta").getString("persist"))
        val refused = elicitation(JSONObject().put("codex_approval_kind", "mcp_tool_call").put("persist", "never"))
        assertEquals(listOf("accept", "decline"), ProtocolFormatter.permissionDecisions(refused))
    }

    @Test fun `form elicitations and unrelated servers stay raw requests`() {
        val form = elicitation(
            JSONObject(),
            JSONObject().put("requestedSchema", JSONObject().put("properties", JSONObject().put("name", JSONObject().put("type", "string")))),
        )
        assertFalse(ProtocolFormatter.isElicitationApproval(form))
        assertFalse(ApprovalFilter.isPermissionRequest(form))
        assertEquals("Codex 需要你的操作", ProtocolFormatter.requestTitle(form))
        assertTrue(ProtocolFormatter.requestDetails(form).contains("requestedSchema"))
        val other = JSONObject().put("method", "mcpServer/elicitation/request")
            .put("params", JSONObject().put("serverName", "github").put("message", "选择仓库"))
        assertFalse(ApprovalFilter.isPermissionRequest(other))
        val sensitive = elicitation(JSONObject().put("codex_approval_kind", "codex_sensitive_action"))
        assertEquals("允许执行敏感操作？", ProtocolFormatter.requestTitle(sensitive))
    }
}
