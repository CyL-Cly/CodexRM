package com.codexrm.mobile

import android.app.Activity
import android.app.Instrumentation
import android.content.Intent
import android.os.Bundle
import android.widget.LinearLayout
import android.widget.TextView
import org.json.JSONArray
import org.json.JSONObject

internal object SidebarPinsCheck {
    fun run(test: Instrumentation) {
        val result = Bundle()
        var screen: Activity? = null
        try {
            val activity = test.startActivitySync(Intent().setClassName(test.targetContext.packageName, MainActivity::class.java.name)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
            screen = activity
            var failure: Throwable? = null
            test.runOnMainSync {
                failure = runCatching {
                    val type = activity.javaClass
                    fun field(name: String) = type.getDeclaredField(name).apply { isAccessible = true }
                    fun noArg(name: String) = type.getDeclaredMethod(name).apply { isAccessible = true }.invoke(activity)
                    if (!(field("mainBuilt").get(activity) as Boolean)) noArg("buildMain")
                    field("info").set(activity, JSONObject().put("conversationTools", true))
                    field("showSidebarWorkspaces").setBoolean(activity, false)
                    val latest = ThreadSummary("latest", "Latest", "/work", active = true, updatedAt = 200)
                    val recent = ThreadSummary("recent", "Recent from other provider", "/work", active = false, updatedAt = 100)
                    (field("threadList").get(activity) as ThreadListState).commit(listOf(latest, recent))
                    val list = field("workspaceRows").get(activity) as LinearLayout
                    fun labels() = List(list.childCount) { index ->
                        val row = list.getChildAt(index)
                        ((row as? TextView) ?: (row as? LinearLayout)?.getChildAt(0) as? TextView)?.text.toString()
                    }
                    fun accept(vararg ids: String, read: Boolean, data: JSONArray = JSONArray()) {
                        val page = JSONObject().put("ids", JSONArray(ids.toList())).put("data", data)
                        type.getDeclaredMethod("acceptConversationPins", JSONObject::class.java, Boolean::class.javaPrimitiveType)
                            .apply { isAccessible = true }.invoke(activity, page, read)
                    }
                    fun menu(thread: ThreadSummary) = (type.getDeclaredMethod("sidebarThreadActions", ThreadSummary::class.java)
                        .apply { isAccessible = true }.invoke(activity, thread) as Map<*, *>).keys
                    val pinnedHeader = "已置顶"
                    val pinAction = "置顶会话"
                    val unpinAction = "取消置顶"
                    noArg("renderWorkspaces")
                    check(labels() == listOf(latest.title, recent.title)) { labels() }
                    check(pinAction in menu(recent))
                    val oldPin = JSONArray().put(JSONObject().put("id", "old").put("name", "Outside the recent list"))
                    accept("old", read = true, data = oldPin)
                    accept("recent", "old", read = false)
                    val pinned = listOf(pinnedHeader, recent.title, "Outside the recent list", latest.title)
                    check(labels() == pinned) { "IDs-only write did not move the row: ${labels()}" }
                    check(unpinAction in menu(recent))
                    accept("recent", "old", read = true, data = oldPin)
                    check(labels() == pinned) { "Read missing the recent summary lost the pin: ${labels()}" }
                    accept("old", read = false)
                    check(labels() == listOf(pinnedHeader, "Outside the recent list", latest.title, recent.title)) { labels() }
                    check(pinAction in menu(recent))
                }.exceptionOrNull()
            }
            failure?.let { throw it }
            result.putString("result", "Recent tab reorders on an IDs-only pin, retains it after a partial read, and restores order on unpin")
            test.finish(Activity.RESULT_OK, result)
        } catch (failure: Throwable) {
            result.putString("error", failure.stackTraceToString())
            test.finish(Activity.RESULT_CANCELED, result)
        } finally {
            screen?.let { activity -> test.runOnMainSync { activity.finish() } }
        }
    }
}
