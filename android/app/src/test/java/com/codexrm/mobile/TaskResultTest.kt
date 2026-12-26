package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class TaskResultTest {
    @Test fun terminalStatesDoNotIncludeTransientErrors() {
        val params = JSONObject().put("turnId", "a").put("willRetry", true)
        assertNull(TaskResult.terminal("error", params))
        assertEquals("failed", TaskResult.terminal("error", params.put("willRetry", false))?.string("status"))
        assertNull(TaskResult.title("inProgress"))
        for ((status, title) in mapOf("failed" to "Codex 任务失败", "completed" to "Codex 任务已完成", "interrupted" to "Codex 任务已中断")) {
            params.put("turn", JSONObject().put("id", "a").put("status", status))
            assertEquals(title, TaskResult.title(TaskResult.terminal("turn/completed", params)!!.string("status")))
        }
    }

    @Test fun recoveryMatchesTheTrackedTurnEvenAfterAnotherTurnStarted() {
        val page = JSONObject().put("data", JSONArray()
            .put(JSONObject().put("id", "new").put("status", "inProgress"))
            .put(JSONObject().put("id", "tracked").put("status", "failed"))
            .put(JSONObject().put("id", "old").put("status", "completed")))
        assertEquals("failed", TaskResult.find(page, "tracked")?.string("status"))
        assertEquals("inProgress", TaskResult.find(page, "")?.string("status"))
        assertNull(TaskResult.find(page, "missing"))
    }

    @Test fun activeTurnSurvivesListRefreshUntilCompletion() {
        val state = ThreadListState()
        state.updateActivity("t", true, 1, "a")
        state.commit(listOf(ThreadSummary("t", "title", "/work", true)))
        assertEquals("a", state.activeTurn("t"))
        state.updateActivity("t", false, 2, "a")
        assertEquals("", state.activeTurn("t"))
    }
}
