package com.codexrm.mobile

import android.app.Instrumentation
import android.content.Intent
import android.content.res.Configuration
import android.os.SystemClock
import android.text.Spanned
import android.text.style.ClickableSpan
import android.view.View
import android.view.ViewGroup
import android.view.accessibility.AccessibilityNodeInfo
import android.widget.EditText
import android.widget.ListView
import org.json.JSONArray
import org.json.JSONObject
import java.util.concurrent.atomic.AtomicReference

internal object ConversationReadingCheck {
    fun run(test: Instrumentation): String {
        val context = test.targetContext
        check(context.packageName.endsWith(".p2pqa"))
        DeviceStore(context).apply {
            legacySystemWarningShown = true
            save(listOf(Device("cli_00000000-0000-4000-8000-000000000001", "reading-qa", "http://127.0.0.1:1",
                "reading-qa", "Reading QA", secureKey = android.util.Base64.encodeToString(ByteArray(32), android.util.Base64.NO_WRAP))))
            selectedId = "reading-qa"
        }
        val screen = test.startActivitySync(Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) as MainActivity
        fun <T> ui(block: () -> T): T {
            val result = AtomicReference<Result<T>>()
            test.runOnMainSync { result.set(runCatching(block)) }
            return result.get().getOrThrow()
        }
        fun waitFor(step: String, check: () -> Boolean) {
            val until = SystemClock.uptimeMillis() + 8000
            do {
                if (check()) return
                SystemClock.sleep(50)
            } while (SystemClock.uptimeMillis() < until)
            error("Timed out at $step")
        }
        fun field(name: String) = screen.javaClass.getDeclaredField(name).apply { isAccessible = true }
        fun call(name: String) = screen.javaClass.getDeclaredMethod(name).apply { isAccessible = true }.invoke(screen)
        fun list() = field("messageList").get(screen) as ChatListView
        fun messages() = list().adapter as MessageAdapter
        fun search() = (field("searchDialog").get(screen) as MiuixDialog).contentView as ViewGroup
        fun results() = search().getChildAt(2) as ListView
        fun click(label: String) = waitFor(label) {
            test.uiAutomation.rootInActiveWindow?.findAccessibilityNodeInfosByText(label)?.any {
                it.performAction(AccessibilityNodeInfo.ACTION_CLICK)
            } == true
        }
        try {
            ui {
                field("currentThreadId").set(screen, "reading")
                field("currentThread").set(screen, JSONObject().put("id", "reading"))
                messages().replace(List(150) { i ->
                    ChatMessage("m$i", MessageKind.ASSISTANT, "Codex", "Needle $i").apply { turnId = "t$i" }
                } + listOf(
                    ChatMessage("command", MessageKind.TOOL, "运行命令", "secret match").apply { turnId = "last" },
                    ChatMessage("code", MessageKind.ASSISTANT, "Codex", "```sh\nprintf hello\n```").apply { turnId = "last" }
                ))
                call("updateControls")
                list().scrollToMessage(32)
            }
            waitFor("scroll") { ui { list().bookmark()?.id == "m32" } }
            ui { call("jumpToLatest") }
            waitFor("latest") { ui { !list().canScrollVertically(1) } }
            ui { call("returnToReading") }
            waitFor("bookmark") { ui { list().bookmark()?.id == "m32" } }
            ui {
                call("toggleFinalOnly")
                check(messages().count == 151 && messages().snapshot().size == 152)
                call("toggleFinalOnly")
                call("searchConversation")
                (search().getChildAt(0) as EditText).setText("needle")
            }
            waitFor("150 matches") { ui { results().count == 150 && results().childCount > 0 } }
            ui { results().setSelectionFromTop(110, 0) }
            waitFor("scroll results") { ui { results().firstVisiblePosition == 110 } }
            ui { results().performItemClick(results().getChildAt(0), 110, 110) }
            waitFor("jump to hit") { ui { list().bookmark()?.id == "m39" } }
            ui { (field("searchReturn").get(screen) as View).performClick() }
            waitFor("search restored") { ui {
                results().count == 150 && results().firstVisiblePosition == 110 &&
                    (search().getChildAt(0) as EditText).text.toString() == "needle"
            } }
            val state = ConversationSearchState().apply { query = "old" }
            val pages = mutableListOf<String>()
            val paged = ui {
                (field("searchDialog").get(screen) as MiuixDialog).dismiss()
                ConversationSearch(screen, state, { true }, { emptyList() }, { "start" }, { true },
                    older = { cursor, done ->
                        pages += cursor
                        val reply = JSONObject().put("type", "agentMessage").put("text", "old").put("id", cursor)
                        val turn = JSONObject().put("id", cursor).put("items", JSONArray().put(reply))
                        done(JSONObject().put("data", JSONArray().put(turn)).apply {
                            if (cursor == "start") put("nextCursor", "end")
                        })
                    }, jump = {}).show()
            }
            waitFor("all history") { ui { state.complete && state.hits.size == 2 } }
            ui {
                check(pages == listOf("start", "end"))
                paged.dismiss()
                fun event(method: String, params: JSONObject) {
                    val message = JSONObject().put("method", method).put("params", params.put("threadId", "reading"))
                    screen.javaClass.getDeclaredMethod("handleRpcEvent", JSONObject::class.java).apply { isAccessible = true }
                        .invoke(screen, message)
                }
                val turn = JSONObject().put("id", "last").put("status", "inProgress")
                event("turn/started", JSONObject().put("turn", turn))
                event("thread/tokenUsage/updated", JSONObject().put("tokenUsage", JSONObject()
                    .put("modelContextWindow", 1000).put("last", JSONObject().put("totalTokens", 420))))
                check((field("contextByThread").get(screen) as Map<*, *>)["reading"] == "上下文 42%")
                event("turn/completed", JSONObject().put("turn", turn.put("status", "completed")
                    .put("durationMs", 83000).put("codexrmApprovalWaitMs", 13000)))
                check(messages().message("code")?.elapsed == "执行 1:10 · 等待审批 0:13")
            }
            waitFor("markdown ready") { ui { messages().message("code")?.rendered != null } }
            val previous = ui {
                val adapter = messages()
                val body = checkNotNull(adapter.messageBody(adapter.getView(adapter.count - 1, null, list())))
                val text = body.text as Spanned
                val start = text.indexOf("全屏阅读")
                check(start >= 0)
                text.getSpans(start, start + 1, ClickableSpan::class.java).single().onClick(body)
                screen.requestedOrientation
            }
            click("放大字号")
            click("切换横屏或竖屏")
            waitFor("landscape") { ui { screen.resources.configuration.orientation == Configuration.ORIENTATION_LANDSCAPE } }
            click("关闭")
            waitFor("orientation restored") { ui { screen.requestedOrientation == previous } }
            return "bookmark=pass finalOnly=pass search150=pass returnToResults=pass pagination=pass context=pass timing=pass codeZoomAndRotation=pass"
        } finally {
            ui { screen.finish() }
        }
    }
}
