package com.codexrm.mobile

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class WorkspaceUsageTest {
    @Test fun totalsIncludeArchivedTokensOnceAndKeepLongPrecision() {
        val usage = JSONObject().put("totalTokens", 3_000_000_070L).put("archivedTokens", 50L)
        assertEquals("累计 3,000,000,070 Token · 含归档 50", workspaceUsageLabel(usage))
    }

    @Test fun unavailableUsageIsDifferentFromZero() {
        assertNull(workspaceUsageLabel(null))
        assertNull(workspaceUsageLabel(JSONObject()))
        assertNull(workspaceUsageLabel(JSONObject().put("totalTokens", -1)))
        assertEquals("累计 0 Token", workspaceUsageLabel(JSONObject().put("totalTokens", 0)))
    }
}
