package com.codexrm.mobile

import org.json.JSONObject
import java.text.NumberFormat
import java.util.Locale

internal fun workspaceUsageLabel(usage: JSONObject?): String? {
    val total = usage?.optLong("totalTokens", -1L) ?: return null
    if (total < 0) return null
    val archived = usage.optLong("archivedTokens")
    val format = NumberFormat.getIntegerInstance(Locale.CHINA)
    return "累计 ${format.format(total)} Token" +
        if (archived > 0) " · 含归档 ${format.format(archived)}" else ""
}
