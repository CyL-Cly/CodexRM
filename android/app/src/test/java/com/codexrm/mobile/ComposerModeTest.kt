package com.codexrm.mobile

import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test

class ComposerModeTest {
    @Test fun slashCommandLeavesOnlyThePrompt() {
        assertEquals("", PlanCommand.parse(" /plan ")?.prompt)
        assertEquals("Check this\nfile", PlanCommand.parse("/plan Check this\nfile")?.prompt)
        assertTrue(PlanCommand.isMenuPrefix("/pl"))
        assertFalse(PlanCommand.isMenuPrefix("/planner"))
        assertNull(PlanCommand.parse("/planner"))
        assertNull(PlanCommand.parse("Show /plan"))
        assertEquals(ComposerMode.DEFAULT, ComposerMode.PLAN.toggle())
    }

    @Test fun modeUsesNativeInstructionsAndSelectedModel() {
        val params = JSONObject()
        ComposerMode.PLAN.applyTo(params, "model-a", "high")
        val mode = params.getJSONObject("collaborationMode")
        val settings = mode.getJSONObject("settings")
        assertEquals("plan", mode.getString("mode"))
        assertEquals("model-a", settings.getString("model"))
        assertEquals("high", settings.getString("reasoning_effort"))
        assertTrue(settings.has("developer_instructions"))
        assertTrue(settings.isNull("developer_instructions"))
        ComposerMode.DEFAULT.applyTo(params, "model-b", "")
        assertEquals(ComposerMode.DEFAULT, ComposerMode.fromResponse(params))
        assertEquals(TurnModel("model-b"), TurnModel.from(params, JSONObject()))
    }
}
