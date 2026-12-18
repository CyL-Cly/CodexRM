package com.codexrm.mobile

import android.app.Activity
import android.app.Instrumentation
import android.content.Intent
import android.os.Bundle
import android.os.SystemClock
import android.view.MotionEvent
import android.view.View
import android.view.ViewGroup
import android.widget.TextView
import java.util.concurrent.atomic.AtomicReference

internal object AgyQuotaCheck {
    fun run(test: Instrumentation, args: Bundle): String {
        check(test.targetContext.packageName.endsWith(".securerelayqa"))
        val device = SecureRelayCheck.pair(args)
        check(device.serverName == "Antigravity")
        val context = test.targetContext
        DeviceStore(context).apply { save(listOf(device)); selectedId = device.agentId; legacySystemWarningShown = true }
        val prefs = context.getSharedPreferences("agy-quota", 0)
        val key = "${device.serverUrl}|${device.agentId}|${device.clientId}"
        check(prefs.edit().remove(key).commit())
        fun launch(): Activity = test.startActivitySync(Intent().setClassName(context.packageName, "com.codexrm.mobile.MainActivity")
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        fun <T> ui(block: () -> T): T {
            val output = AtomicReference<Result<T>>()
            test.runOnMainSync { output.set(runCatching(block)) }
            return output.get().getOrThrow()
        }
        fun await(label: String, condition: () -> Boolean) {
            val limit = SystemClock.uptimeMillis() + 18_000
            while (SystemClock.uptimeMillis() < limit && !condition()) SystemClock.sleep(40)
            check(condition()) { "Timed out waiting for $label" }
        }
        fun root(activity: Activity): SidebarSwipeLayout = activity.findViewById<ViewGroup>(android.R.id.content)
            .getChildAt(0) as SidebarSwipeLayout
        fun overlay(root: ViewGroup): AgyQuotaOverlay? = (0 until root.childCount).map(root::getChildAt)
            .filterIsInstance<AgyQuotaOverlay>().firstOrNull()
        fun text(view: View?): String = when (view) {
            is TextView -> view.text.toString()
            is ViewGroup -> (0 until view.childCount).joinToString("\n") { text(view.getChildAt(it)) }
            else -> ""
        }
        fun touch(root: View, x: Float, y: Float, swipe: Boolean = false) {
            val down = SystemClock.uptimeMillis()
            fun event(action: Int, px: Float) = MotionEvent.obtain(down, SystemClock.uptimeMillis(), action, px, y, 0).let {
                root.dispatchTouchEvent(it)
                it.recycle()
            }
            event(MotionEvent.ACTION_DOWN, x)
            if (swipe) event(MotionEvent.ACTION_MOVE, x - root.width * 0.25f)
            event(MotionEvent.ACTION_UP, if (swipe) x - root.width * 0.45f else x)
        }
        var activity = launch()
        try {
            await("main viewport") { ui { root(activity).width > 0 } }
            ui {
                val root = root(activity)
                touch(root, root.width * 0.8f, root.height * 0.26f, swipe = true)
                check(text(overlay(root)).contains("AGY 额度")) { "Left swipe did not show the card immediately" }
            }
            await("first quota") { ui { text(overlay(root(activity))).contains("55%") } }
            val top = ui { checkNotNull(overlay(root(activity))).getChildAt(1).top }
            ui {
                val root = root(activity)
                val overlay = checkNotNull(overlay(root))
                val card = overlay.getChildAt(1)
                touch(root, overlay.x + card.x + card.width / 2, overlay.y + card.y + card.height / 2)
            }
            test.waitForIdleSync()
            ui {
                val root = root(activity)
                val overlay = checkNotNull(overlay(root)) { "Inside touch closed card" }
                touch(root, overlay.x + 2f, overlay.y + 2f)
            }
            await("outside touch to dismiss the card") { ui { overlay(root(activity)) == null } }
            ui {
                val root = root(activity)
                touch(root, root.width * 0.8f, root.height * 0.68f, swipe = true)
                val visible = text(overlay(root))
                check("55%" in visible && "正在刷新" in visible) { "Swipe did not show cached data while refreshing: $visible" }
            }
            await("second quota and new anchor") { ui {
                val card = overlay(root(activity))
                text(card).contains("60%") && checkNotNull(card).getChildAt(1).top > top
            } }
            ui { activity.finish() }
            await("activity destroyed") { ui { activity.isDestroyed } }
            activity = launch()
            await("quota refreshed on reconnect without opening card") {
                prefs.getString(key, null)?.contains("0.65") == true
            }
            if (args.containsKey("branch")) {
                val source = requireNotNull(args.getString("source"))
                val branch = requireNotNull(args.getString("branch"))
                fun field(name: String) = activity.javaClass.getDeclaredField(name).apply { isAccessible = true }.get(activity)
                fun tools() = ui { activity.javaClass.getDeclaredMethod("showTools").apply { isAccessible = true }.invoke(activity) }
                fun click(label: String) {
                    test.waitForIdleSync()
                    var clicked = false
                    fun match(node: android.view.accessibility.AccessibilityNodeInfo?): android.view.accessibility.AccessibilityNodeInfo? {
                        if (node == null || node.packageName?.toString() != context.packageName) return null
                        if (node.text?.toString() == label || node.contentDescription?.toString() == label) return node
                        return (0 until node.childCount).firstNotNullOfOrNull { match(node.getChild(it)) }
                    }
                    await(label) {
                        if (!clicked) {
                            var node = match(test.uiAutomation.rootInActiveWindow)
                            while (node != null && !node.isClickable) node = node.parent
                            clicked = node?.performAction(android.view.accessibility.AccessibilityNodeInfo.ACTION_CLICK) == true
                        }
                        clicked
                    }
                }
                await("connected") { ui { field("loaded") == true } }
                ui {
                    activity.javaClass.declaredMethods.single { it.name == "openThread" && it.parameterCount == 4 }
                        .apply { isAccessible = true }.invoke(activity, source, false, false, null)
                }
                await("QA parent") { ui { field("currentThreadId") == source && field("loading") == false } }
                ui { check((field("info") as org.json.JSONObject).optBoolean("threadFork")) { "missing threadFork capability" } }
                tools()
                click("从当前进度创建分支")
                await("QA branch") { ui { field("currentThreadId") == branch && field("loading") == false } }
                tools()
                click("删除对话")
                click("永久删除")
                await("removed branch") { ui { field("currentThreadId") != branch } }
                return "AGY quota, create branch, open branch, confirm deletion OK"
            }
            return "AGY quota: immediate card, swipe anchor, outside dismissal, cache-first refresh, connection refresh OK"
        } finally { ui { activity.finish() } }
    }
}
