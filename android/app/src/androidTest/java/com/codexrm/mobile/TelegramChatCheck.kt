package com.codexrm.mobile

import android.app.Activity
import android.app.Instrumentation
import android.content.Context
import android.content.Intent
import android.os.Bundle
import android.os.SystemClock
import android.view.View
import android.view.accessibility.AccessibilityNodeInfo
import android.widget.EditText
import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONObject
import java.io.File
import java.util.concurrent.atomic.AtomicReference

/** Exercise real widgets and the existing JSON-RPC transport against tools/chat-qa-relay.go. */
internal object TelegramChatCheck {
    fun run(test: Instrumentation, args: Bundle): String {
        val context = test.targetContext
        val endpoint = requireNotNull(args.getString("rm"))
        val http = OkHttpClient()
        fun control(action: String): JSONObject = http.newCall(Request.Builder().url("$endpoint/qa/$action").build()).execute().use {
            check(it.isSuccessful) { "fixture $action returned ${it.code}" }
            JSONObject(it.body!!.string())
        }
        fun await(label: String, condition: () -> Boolean) {
            val deadline = SystemClock.elapsedRealtime() + 18_000
            do {
                if (condition()) return
                SystemClock.sleep(120)
            } while (SystemClock.elapsedRealtime() < deadline)
            error("Timed out: $label")
        }
        fun <T> ui(block: () -> T): T {
            val result = AtomicReference<Result<T>>()
            test.runOnMainSync { result.set(runCatching(block)) }
            return result.get().getOrThrow()
        }
        test.uiAutomation.serviceInfo = test.uiAutomation.serviceInfo.apply {
            flags = flags or android.accessibilityservice.AccessibilityServiceInfo.FLAG_RETRIEVE_INTERACTIVE_WINDOWS
        }
        fun node(query: String, editable: Boolean = false, exact: Boolean = false): AccessibilityNodeInfo? {
            fun matches(label: CharSequence?) = if (exact) label?.toString() == query else label?.contains(query) == true
            val automation = test.uiAutomation
            val roots = listOfNotNull(automation.rootInActiveWindow) + automation.windows.mapNotNull { it.root }
            val remaining = ArrayDeque(roots)
            while (remaining.isNotEmpty()) {
                val view = remaining.removeFirst()
                if (view.packageName == context.packageName && view.isVisibleToUser && (!editable || view.isEditable) &&
                    (matches(view.text) || matches(view.contentDescription))) return view
                for (i in 0 until view.childCount) view.getChild(i)?.let(remaining::addLast)
            }
            return null
        }
        fun click(query: String, exact: Boolean = false) {
            var target: AccessibilityNodeInfo? = null
            await("find $query") { node(query, exact = exact).also { target = it } != null }
            val bounds = android.graphics.Rect().also(checkNotNull(target)::getBoundsInScreen)
            val now = SystemClock.uptimeMillis()
            for (action in listOf(android.view.MotionEvent.ACTION_DOWN, android.view.MotionEvent.ACTION_UP)) {
                val event = android.view.MotionEvent.obtain(now, SystemClock.uptimeMillis(), action,
                    bounds.exactCenterX(), bounds.exactCenterY(), 0).apply { source = android.view.InputDevice.SOURCE_TOUCHSCREEN }
                try { check(test.uiAutomation.injectInputEvent(event, true)) } finally { event.recycle() }
            }
            test.waitForIdleSync()
        }
        fun capture(name: String) {
            val path = File(context.getExternalFilesDir(null), "$name.png")
            val screenshot = checkNotNull(test.uiAutomation.takeScreenshot())
            path.outputStream().use { screenshot.compress(android.graphics.Bitmap.CompressFormat.PNG, 100, it) }
            screenshot.recycle()
        }
        val agent = "chat-qa-agent"
        val id = "chat-qa-existing"
        val other = "chat-qa-other"
        val store = DeviceStore(context)
        control("reset")
        store.apply {
            save(listOf(Device("cli_00000000-0000-4000-8000-000000000001", "qa-token", endpoint, agent, "Android Chat QA",
                secureKey = android.util.Base64.encodeToString(ByteArray(32), android.util.Base64.NO_WRAP))))
            selectedId = agent
            selectWorkspace(agent, "/qa")
            legacySystemWarningShown = true
            // This fixture deliberately leaves an unconfirmed send at the end of each run.
            check(savePendingSends(agent, emptyList()))
            for (thread in listOf(id, other, "")) {
                saveDraft(agent, thread, "", "/qa")
                saveComposerMode(ComposerBinding(agent, thread, "/qa"), "/qa", null)
            }
        }
        val cache = ConversationCache(context)
        cache.writeIndex(agent, ConversationIndex(listOf(ThreadSummary(id, "聊天缓存验收", "/qa", false, 1),
            ThreadSummary(other, "独立 QA 聊天", "/qa", false, 1)), listOf(Workspace("QA", "/qa"))))
        cache.write(agent, id, control("snapshot").put("savedAt", System.currentTimeMillis()).toString())
        await("cache written") { cache.readIndex(agent)?.threads?.map { it.id } == listOf(id, other) && cache.read(agent, id) != null }
        context.getSharedPreferences("conversation_ui", Context.MODE_PRIVATE).edit()
            .putString("last:$agent", id).commit()
        fun launch(): Activity = test.startActivitySync(Intent().setClassName(context.packageName, MainActivity::class.java.name)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        var activity = launch()
        fun field(name: String): Any? = activity.javaClass.getDeclaredField(name).apply { isAccessible = true }.get(activity)
        fun open(thread: String) = ui {
            val method = activity.javaClass.getDeclaredMethod("openThread", String::class.java, Boolean::class.javaPrimitiveType,
                Boolean::class.javaPrimitiveType, Function1::class.java).apply { isAccessible = true }
            method.invoke(activity, thread, true, false, null)
        }
        fun submission(text: String) = control("state").getJSONArray("submissions").let { rows ->
            (0 until rows.length()).map(rows::getJSONObject).single { it.getString("text") == text }
        }
        fun composer() = field("composer") as EditText
        fun hideIme() {
            ui {
                androidx.core.view.WindowCompat.getInsetsController(activity.window, composer())
                    .hide(androidx.core.view.WindowInsetsCompat.Type.ime())
            }
            await("keyboard hidden") { ui {
                androidx.core.view.ViewCompat.getRootWindowInsets(composer())
                    ?.isVisible(androidx.core.view.WindowInsetsCompat.Type.ime()) != true
            } }
            SystemClock.sleep(350)
        }
        fun send(text: String) {
            ui {
                check(composer().isEnabled)
                composer().setText(text)
                val send = field("sendButton") as View
                check(send.isEnabled) { "${send.contentDescription}" }
                check(send.performClick())
            }
            await("composer cleared") { ui { composer().text.isEmpty() } }
        }
        fun texts() = control("state").getJSONArray("sent").let { a -> List(a.length()) { a.getString(it) } }
        fun adapter() = field("adapter") as MessageAdapter
        fun messages() = adapter().snapshot()
        fun displayed(text: String) = adapter().let { list -> (0 until list.count).map(list::getItem).filter { it.body == text } }
        fun visible(name: String) = (field(name) as View).visibility == View.VISIBLE
        try {
            if (args.getString("delivery") == "true") {
                val notifications = context.getSystemService(android.app.NotificationManager::class.java)
                notifications.cancelAll()
                TaskMonitor.enable(context, agent, true)
                fun ready() = await("ready") { ui { field("loaded") == true && field("currentThreadId") == id && field("loading") == false } }
                control("online")
                ready()
                send("receipt-lost")
                await("submitted") { texts() == listOf("receipt-lost") }
                control("lose-reply")
                await("awaiting receipt") { store.pendingSends(agent).singleOrNull()?.stage == PendingSendStage.UNCONFIRMED }
                control("online")
                ready()
                await("confirmed by receipt") { store.pendingSends(agent).isEmpty() }
                check(texts() == listOf("receipt-lost"))
                for ((action, title) in listOf("complete-silently" to "Codex 任务已完成", "fail" to "Codex 任务失败")) {
                    ready()
                    send(action)
                    await("sent $action") { texts().lastOrNull() == action }
                    control("ack-running")
                    await("running") { ui { field("running") == true } }
                    val checks = control("state").getInt("checks")
                    ui { check(activity.moveTaskToBack(true)) }
                    await("background monitoring") { control("state").getInt("checks") > checks }
                    if (action == "complete-silently") control("offline")
                    control(action)
                    if (action == "complete-silently") control("online")
                    fun results() = notifications.activeNotifications.filter { it.notification.extras.getString("android.title") == title }
                    await(title) { results().isNotEmpty() }
                    results().single().notification.contentIntent.send()
                    await("notification opened") { ui { field("started") == true && field("currentThreadId") == id } }
                }
                check(texts().size == 3)
                return "lost-receipt=pass no-duplicate=pass recovered-completion=pass failure=pass notification-open=pass"
            }
            if (args.getString("deviceConversationActions") == "true") {
                fun invoke(name: String) = ui {
                    activity.javaClass.getDeclaredMethod(name).apply { isAccessible = true }.invoke(activity)
                }
                invoke("openSidebar")
                ui { (field("sidebarDeviceButton") as View).performClick() }
                ui { ((field("deviceRows") as android.view.ViewGroup).getChildAt(0)).performLongClick() }
                click("重命名设备")
                var editor: AccessibilityNodeInfo? = null
                await("device alias editor") { node("Android Chat QA", editable = true).also { editor = it } != null }
                check(editor!!.performAction(AccessibilityNodeInfo.ACTION_SET_TEXT, Bundle().apply {
                    putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE, "QA renamed device")
                }))
                click("保存")
                await("stored device alias") { store.load().single().displayName == "QA renamed device" }
                check(store.load().single().serverName == "Android Chat QA")
                await("sidebar device title") { ui { (field("sidebarDeviceName") as android.widget.TextView).text == "QA renamed device" } }

                control("online")
                await("fixture conversation ready") { ui { field("loaded") == true && field("currentThreadId") == id } }
                open(id)
                await("opened conversation") { ui { field("loading") == false } }
                fun confirmDialog() {
                    invoke("showTools")
                    click("删除对话")
                    await("confirmation before deleting") { node("永久删除", exact = true) != null }
                }
                confirmDialog()
                click("取消")
                check(control("state").getInt("deleteCalls") == 0)
                control("delete-unsupported")
                confirmDialog()
                click("永久删除", exact = true)
                await("unsupported delete result kept the conversation") {
                    control("state").getInt("deleteCalls") == 1 && ui {
                        (field("deletingThreads") as Set<*>).isEmpty() && field("currentThreadId") == id
                    }
                }
                control("delete-supported")
                confirmDialog()
                click("永久删除", exact = true)
                await("confirmed conversation deletion") {
                    control("state").getInt("deleteCalls") == 2 && ui { field("currentThreadId") == "" } &&
                        cache.read(agent, id) == null &&
                        cache.readIndex(agent)?.threads?.map { it.id } == listOf(other)
                }
                return "deviceAlias=pass dataRetained=pass cancelDelete=pass unsupportedDelete=pass permanentDelete=pass"
            }
            if (args.getString("sidebarActivity") == "true") {
                fun setSidebar(open: Boolean) {
                    ui {
                        if (open) activity.javaClass.getDeclaredMethod("openSidebar").apply { isAccessible = true }.invoke(activity)
                        else activity.javaClass.getDeclaredMethod("closeSidebar", Boolean::class.javaPrimitiveType)
                            .apply { isAccessible = true }.invoke(activity, true)
                    }
                    await("sidebar settled (open=$open)") { ui {
                        val drawer = field("sidebar") as View
                        drawer.width > 0 && drawer.translationX == (if (open) 0f else -drawer.width.toFloat())
                    } }
                }
                fun hasSpinner(): Boolean = ui {
                    val rows = field("workspaceRows") as android.view.ViewGroup
                    val title = (field("threadList") as ThreadListState).entries.first { it.id == id }.title
                    (0 until rows.childCount).map(rows::getChildAt).filterIsInstance<android.view.ViewGroup>().any { row ->
                        val children = (0 until row.childCount).map(row::getChildAt)
                        children.filterIsInstance<android.widget.TextView>().any { it.text.toString() == title } &&
                            children.filterIsInstance<MiuixProgressView>().any {
                                it.contentDescription == "进行中" && it.isIndeterminate && it.isShown && it.width > 0
                            }
                    }
                }
                control("online")
                await("open fixture conversation") { ui {
                    field("loaded") == true && field("currentThreadId") == id && field("loading") == false && field("readOnly") == false
                } }
                setSidebar(open = true)
                check(!hasSpinner())
                setSidebar(open = false)
                ui {
                    composer().setText("Sidebar activity check")
                    val send = field("sendButton") as View
                    check(send.isEnabled && send.performClick())
                }
                await("turn start submitted") { texts() == listOf("Sidebar activity check") }
                // Only the RPC response arrives; there is no turn/started notification.
                control("ack-running")
                await("running reply enables stop") { ui { (field("stopButton") as View).isEnabled } }
                setSidebar(open = true)
                await("running reply shows sidebar spinner") { hasSpinner() }
                capture("sidebar-running-first")
                SystemClock.sleep(270)
                capture("sidebar-running-second")
                setSidebar(open = false)
                ui { check((field("stopButton") as View).performClick()) }
                await("interrupted turn restores send") { ui { !visible("stopButton") } }
                setSidebar(open = true)
                check(!hasSpinner()) { "Sidebar still shows a spinner after interruption" }
                return "sidebar-start-receipt=pass sidebar-completion=pass"
            }
            if (args.getString("workspaceReplyButtons") == "true") {
                control("online")
                await("workspace capabilities ready") { ui {
                    field("loaded") == true && field("workspaceReplyButtonsSupported") == true && field("currentThreadId") == id
                } }
                ui { composer().setText("Keep this draft") }
                click("菜单")
                check(node("回复按钮")?.let { it.isCheckable && it.isChecked } == true)
                click("回复按钮")
                await("workspace disabled") { ui { !adapter().showReplyButtons } }
                check(ui { composer().text.toString() == "Keep this draft" })
                check(texts().isEmpty())
                click("菜单")
                check(node("回复按钮")?.isChecked == false)
                check(test.uiAutomation.performGlobalAction(android.accessibilityservice.AccessibilityService.GLOBAL_ACTION_BACK))
                await("menu dismissed") { node("回复按钮") == null }
                fun select(path: String) = ui {
                    activity.javaClass.getDeclaredMethod("selectWorkspace", String::class.java, Boolean::class.javaPrimitiveType)
                        .apply { isAccessible = true }.invoke(activity, path, false)
                }
                select("/qa-other")
                await("other workspace defaults on") { ui { field("currentCwd") == "/qa-other" && adapter().showReplyButtons } }
                open(id)
                await("same workspace still disabled") { ui { field("currentThreadId") == id && !adapter().showReplyButtons } }
                ui { activity.finish() }
                activity = launch()
                await("opt-out restored after reopening") { ui { field("loaded") == true && field("currentThreadId") == id && !adapter().showReplyButtons } }
                check(texts().isEmpty())
                return "workspace-reply-switch=pass draft-unchanged=pass workspace-isolation=pass persisted-opt-out=pass"
            }
            if (args.getString("desktopClose") == "true") {
                control("desktop-writer")
                control("online")
                await("read-only desktop conversation") { ui {
                    field("online") == true && field("loaded") == true && field("currentThreadId") == id &&
                        field("readOnly") == true && visible("closeCodexDesktopButton")
                } }
                // Codex can exit on its own before the phone's request arrives.
                control("desktop-gone")
                ui { check((field("closeCodexDesktopButton") as View).performClick()) }
                click("强制关闭")
                await("no process to close, but writer status refreshed") {
                    control("state").getInt("desktopCloseCalls") == 1 && ui { field("readOnly") == false && composer().isEnabled }
                }
                control("desktop-writer")
                ui {
                    composer().setText("draft after writer conflict")
                    val send = field("sendButton") as View
                    check(send.isEnabled && send.performClick())
                }
                await("conflict on a previously writable conversation") { node("草稿已保留") != null }
                check(ui { field("readOnly") == false })
                val before = ui { field("openGeneration") as Int }
                click("强制关闭")
                await("force-close resumes the same conversation and restores the draft") {
                    control("state").getInt("desktopCloseCalls") == 2 && ui {
                        (field("openGeneration") as Int) > before && field("currentThreadId") == id &&
                            field("loading") == false && field("readOnly") == false && composer().isEnabled &&
                            composer().text.toString() == "draft after writer conflict"
                    }
                }
                check(texts().isEmpty())
                return "desktop-close=pass read-only-no-op-refresh=pass writer-conflict-refresh=pass draft-not-resent=pass"
            }
            await("offline cached chat") { node("离线也能读到这条回复") != null }
            check(ui { messages().single { it.id == "progress" }.presentation().let { it.rows.isEmpty() && !it.text.contains("codexrm-actions") } })
            check(ui { !visible("modeButton") && visible("sendButton") && !visible("stopButton") })
            capture("telegram-offline")
            click("菜单")
            await("command popup") { node("代码审查") != null && node("连接状态") != null }
            capture("telegram-menu")
            click("代码审查")
            await("code review draft") { ui { composer().text.toString().startsWith("请审查") } }
            ui { composer().setText("") }
            SystemClock.sleep(400)
            hideIme()
            click("列出改动")
            await("inline action draft") { ui { composer().text.toString() == "请列出改动。" } }
            check(texts().isEmpty())
            ui { composer().setText("") }
            SystemClock.sleep(400)
            hideIme()
            send("cancel-me")
            click("等待发送 · 点击取消")
            click("取消发送")
            await("cancel removed locally") { store.pendingSends(agent).isEmpty() }
            send("survive-restart")
            send("second-in-order")
            await("durable queue") { store.pendingSends(agent).map { it.stage } == listOf(PendingSendStage.QUEUED, PendingSendStage.QUEUED) }
            ui { activity.finish() }
            activity = launch()
            await("offline composer restored without sent draft") {
                ui { composer().isEnabled && composer().text.isEmpty() } && node("second-in-order") != null
            }
            check(ui { adapter().showReplyButtons })
            SystemClock.sleep(1800) // Let the earlier cancellation toast clear from the evidence capture.
            capture("telegram-waiting")
            check(texts().isEmpty())
            control("online")
            await("wire submission") { texts() == listOf("survive-restart") }
            check(submission("survive-restart").getJSONObject("mode").getString("mode") == "default")
            check(submission("survive-restart").getJSONArray("input").length() == 1)
            check(ui { displayed("survive-restart").single().delivery == Delivery.SENDING })
            check(ui { displayed("second-in-order").single().delivery == Delivery.QUEUED })
            control("early-echo")
            await("server user item before acknowledgement") {
                ui { messages().any { it.body == "survive-restart" && it.delivery == Delivery.RECEIVED } }
            }
            check(store.pendingSends(agent).first().stage == PendingSendStage.WAITING)
            check(ui {
                displayed("survive-restart").single().delivery == Delivery.RECEIVED &&
                    !visible("sendButton") && visible("stopButton") &&
                    (field("sendButton") as View).parent === (field("stopButton") as View).parent
            })
            control("ack-running")
            await("stop available after acknowledgement") { ui { (field("stopButton") as View).isEnabled } }
            ui {
                check(composer().text.isEmpty())
                composer().setText("Follow-up draft")
            }
            check(node("立即发送") == null && node("排队发送") == null)
            click("菜单")
            await("running follow-up actions are in the menu") {
                node("立即发送") != null && node("等待发送，将输入内容加入待发队列") != null
            }
            test.sendKeyDownUpSync(android.view.KeyEvent.KEYCODE_BACK)
            await("menu dismissed") { node("立即发送") == null }
            ui { composer().setText("") }
            click("停止任务")
            await("interrupted turn restores send and releases the next queued message") {
                ui { visible("sendButton") && !visible("stopButton") && messages().any { it.body == "任务已停止" } } &&
                    texts() == listOf("survive-restart", "second-in-order")
            }
            check(ui { displayed("survive-restart").single().delivery == Delivery.RECEIVED })
            control("ack-streamed")
            await("received and removed from queue") {
                store.pendingSends(agent).isEmpty() && ui { messages().any { it.body == "second-in-order" && it.delivery == Delivery.RECEIVED } }
            }
            await("record persisted after acknowledgement") {
                cache.read(agent, id)?.optJSONObject("thread")?.toString()?.contains("second-in-order") == true
            }
            await("streamed answer persisted after sparse completion") {
                cache.read(agent, id)?.optJSONObject("thread")?.toString()
                    ?.contains("A streamed answer survives offline.") == true
            }
            capture("telegram-delivered")
            control("offline")
            await("went offline") { ui { field("online") == false } }
            open(id)
            await("delta-only reply restored from offline cache") {
                ui { messages().any { it.id == "qa-streamed-reply" && it.body == "A streamed answer survives offline." } }
            }
            send("/plan")
            check(texts() == listOf("survive-restart", "second-in-order"))
            check(ui { visible("modeButton") && (field("modeButton") as View).contentDescription == "退出计划模式" })
            capture("telegram-plan")
            send("/plan Plan from A without opening it")
            send("/plan")
            check(ui { !visible("modeButton") })
            send("Default from A after the plan")
            open(other)
            await("B remains visible offline") { ui { field("currentThreadId") == other } }
            ui { composer().setText("Keep B draft untouched") }
            control("online")
            await("A sends even while B is visible") { texts().lastOrNull() == "Plan from A without opening it" }
            val planned = submission("Plan from A without opening it")
            check(planned.getString("threadId") == id && planned.getJSONObject("mode").getString("mode") == "plan")
            check(planned.getJSONObject("mode").getJSONObject("settings").getString("model") == "qa-model")
            check(ui { field("currentThreadId") == other && composer().text.toString() == "Keep B draft untouched" })
            val inFlight = store.pendingSends(agent).first { it.submittedText == "Plan from A without opening it" }
            check(inFlight.stage == PendingSendStage.WAITING)
            // Emulate tapping an entry from a list opened before the background send began.
            ui {
                activity.javaClass.getDeclaredMethod("showPendingSend", String::class.java).apply { isAccessible = true }
                    .invoke(activity, inFlight.id)
            }
            test.waitForIdleSync()
            check(node("仍然重发") == null && node("清除标记") == null)
            check(store.pendingSends(agent).first { it.id == inFlight.id }.stage == PendingSendStage.WAITING)
            open(id)
            check(ui { field("pendingOpenThread") != null && field("currentThreadId") == other })
            ui {
                activity.javaClass.getDeclaredMethod("newChat", Boolean::class.javaPrimitiveType).apply { isAccessible = true }
                    .invoke(activity, false)
                check(field("pendingOpenThread") == null && field("currentThreadId") == "")
            }
            control("ack-background-streamed")
            await("second message preserves explicit default and follows A FIFO") { texts().lastOrNull() == "Default from A after the plan" }
            check(submission("Default from A after the plan").getJSONObject("mode").getString("mode") == "default")
            control("ack")
            await("offscreen receipts and both reply item types persisted") {
                store.pendingSends(agent).isEmpty() && cache.read(agent, id)?.toString()?.let {
                    "Default from A after the plan" in it && "Background reply survives sparse completion." in it &&
                        "Background item was retained." in it
                } == true
            }
            check(ui { field("currentThreadId") == "" })
            control("offline")
            await("went offline after cross-chat sends") { ui { field("online") == false } }
            open(id)
            await("offscreen sent bubble and streamed content restore offline") {
                ui {
                    val rows = messages()
                    rows.any { it.body == "Default from A after the plan" && it.delivery == Delivery.RECEIVED } &&
                        rows.any { it.id == "qa-background-reply" && it.body == "Background reply survives sparse completion." } &&
                        rows.any { it.id == "qa-background-note" && it.body == "Background item was retained." }
                }
            }
            send("uncertain-no-auto-retry")
            control("online")
            await("unconfirmed submission reaches transport") { texts().lastOrNull() == "uncertain-no-auto-retry" }
            control("offline")
            await("ambiguous result recorded") { store.pendingSends(agent).singleOrNull()?.stage == PendingSendStage.UNCONFIRMED }
            control("online")
            await("reconnected") { ui { field("loaded") == true && field("loading") == false } }
            check(store.pendingSends(agent).single().stage == PendingSendStage.UNCONFIRMED)
            check(texts() == listOf("survive-restart", "second-in-order", "Plan from A without opening it", "Default from A after the plan", "uncertain-no-auto-retry"))
            check(ui { messages().none { it.body == "uncertain-no-auto-retry" && it.delivery == Delivery.RECEIVED } })
            check(submission("second-in-order").getJSONArray("input").length() == 1)
            return "offline-cache=pass streamed-cache=pass delivered-cache=pass command-menu=pass reply-button-draft=pass cancel=pass restart=pass FIFO=pass acknowledgement=pass single-bubble=pass send-stop-slot=pass running-menu=pass inactive-plan-hidden=pass uncertain-not-resent=pass offscreen=pass background-streamed-cache=pass waiting-guard=pass superseded-navigation=pass native-plan=pass default-switch=pass final-buttons=pass"
        } catch (failure: Throwable) {
            runCatching { capture("telegram-failure") }
            throw failure
        } finally {
            ui { activity.finish() }
        }
    }
}
