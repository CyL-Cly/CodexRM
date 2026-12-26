package com.codexrm.mobile

import android.app.Activity
import android.app.Instrumentation
import android.content.Intent
import android.os.Bundle
import android.view.View
import android.view.ViewGroup
import android.widget.LinearLayout
import android.widget.TextView
import okhttp3.Request
import okhttp3.WebSocket
import okio.ByteString
import org.json.JSONArray
import org.json.JSONObject

// Native-device check for Codex computer use, run with -Pcodexrm.imageQa.
internal object ComputerUseCheck {
    private const val THREAD = "cua-thread"

    fun run(test: Instrumentation) {
        var activity: Activity? = null
        try {
            val context = test.targetContext
            check(context.packageName.endsWith(".imageqa")) { "Use -Pcodexrm.imageQa to protect the user's installed app" }
            val screen = test.startActivitySync(
                Intent().setClassName(context.packageName, MainActivity::class.java.name).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
            )
            activity = screen
            val type = screen.javaClass
            fun field(name: String) = type.getDeclaredField(name).apply { isAccessible = true }
            val handleEvent = type.getDeclaredMethod("handleRpcEvent", JSONObject::class.java).apply { isAccessible = true }
            val applySnapshot = type.getDeclaredMethod("replaceLatestSnapshot", JSONObject::class.java, String::class.java)
                .apply { isAccessible = true }
            fun onMain(block: () -> Unit) {
                var failure: Throwable? = null
                test.runOnMainSync { failure = runCatching(block).exceptionOrNull() }
                failure?.let { throw it }
            }

            val item = JSONObject()
                .put("id", "call_1").put("type", "mcpToolCall").put("server", "cua_repl").put("tool", "js")
                .put("status", "completed")
                .put("arguments", JSONObject().put("code", "await cua.getState();").put("title", "查看桌面"))
                .put(
                    "result",
                    JSONObject()
                        .put(
                            "content",
                            JSONArray()
                                .put(JSONObject().put("type", "text").put("text", "已读取桌面状态"))
                                .put(
                                    JSONObject().put("type", "image").put("mimeType", "image/png")
                                        .put("codexrmImage", JSONObject().put("id", "img-1").put("size", 12).put("mimeType", "image/png")),
                                ),
                        )
                        .put("_meta", JSONObject().put("codex/toolSurface", JSONObject().put("kind", "computerUse"))),
                )

            // The Agent sends a reference instead of an inline screenshot, and the loader must use the computer use RPC.
            val images = MessageImages.fromItem(item)
            check(images.size == 1) { "expected one screenshot reference, got $images" }
            check(images[0].referenceId == "img-1" && images[0].source.isEmpty()) { "screenshot was not kept as a reference: ${images[0]}" }
            val (method, params) = imageReadRequest(
                images[0],
                ImageEnvironment("computer-use-qa", "/workspace", null, localImages = false, computerUseImages = true),
                0L,
                "",
            )
            check(method == COMPUTER_USE_IMAGE_RPC) { "unexpected screenshot RPC: $method" }
            check(params.getString("imageId") == "img-1" && params.getLong("offset") == 0L) { "unexpected screenshot params: $params" }

            val frames = mutableListOf<JSONObject>()
            val transport = object : WebSocket {
                override fun request() = Request.Builder().url("ws://127.0.0.1").build()
                override fun queueSize() = 0L
                override fun send(text: String): Boolean {
                    val frame = JSONObject(text)
                    check(frame.getString("type") == "client_message")
                    frames += frame.getJSONObject("message")
                    return true
                }
                override fun send(bytes: ByteString) = error("Unexpected binary frame")
                override fun close(code: Int, reason: String?) = true
                override fun cancel() = Unit
            }
            val qaDevice = Device("qa-client", "", "", "qa-agent", "QA")
            val connection = CodexClient(screen, qaDevice, object : CodexClient.Listener {
                override fun onState(state: ConnectionState, agent: JSONObject?) = Unit
                override fun onRpcEvent(message: JSONObject) = Unit
                override fun onFailure(message: String) = Unit
                override fun onAuthorizationExpired() = Unit
                override fun onDirectFallback() = Unit
            })
            for ((name, value) in listOf("socket" to transport, "active" to true, "online" to true)) {
                CodexClient::class.java.getDeclaredField(name).apply { isAccessible = true }.set(connection, value)
            }

            onMain {
                if (field("mainBuilt").get(screen) != true) {
                    type.getDeclaredMethod("buildMain").apply { isAccessible = true }.invoke(screen)
                }
                field("currentThreadId").set(screen, THREAD)
                field("readOnly").setBoolean(screen, false)
                field("device").set(screen, qaDevice)
                field("client").set(screen, connection)
                field("online").setBoolean(screen, true)
                field("loaded").setBoolean(screen, true)
                field("activeTurnId").set(screen, "cua-turn")
                screen.setContentView(field("mainRoot").get(screen) as View)
                applySnapshot.invoke(
                    screen,
                    JSONObject().put("id", THREAD).put("name", "Computer use check")
                        .put("status", JSONObject().put("type", "active"))
                        .put("turns", JSONArray().put(JSONObject().put("id", "cua-turn").put("status", "completed").put("items", JSONArray().put(item)))),
                    null,
                )
                val list = field("messageList").get(screen) as ChatListView
                val adapter = list.adapter as MessageAdapter
                val message = adapter.message("call_1") ?: error("computer use item was not rendered")
                check(message.title.contains("操作电脑")) { "unexpected computer use title: ${message.title}" }
                check(message.body.contains("await cua.getState();") && message.body.contains("已读取桌面状态")) {
                    "unexpected computer use body: ${message.body}"
                }
                check(message.images.singleOrNull()?.referenceId == "img-1") { "rendered message lost the screenshot reference" }
            }

            onMain {
                val area = field("approvalArea").get(screen) as LinearLayout
                fun children(view: View): Sequence<View> = sequence {
                    yield(view)
                    if (view is ViewGroup) for (index in 0 until view.childCount) yieldAll(children(view.getChildAt(index)))
                }
                fun buttons(label: String) = children(area).filterIsInstance<MiuixButtonView>().filter { it.text == label }.toList()
                fun texts() = children(area).filterIsInstance<TextView>().map { it.text.toString() }

                handleEvent.invoke(
                    screen,
                    JSONObject().put("id", "cua1").put("method", "mcpServer/elicitation/request")
                        .put(
                            "params",
                            JSONObject().put("threadId", THREAD).put("serverName", "cua_repl").put("message", "允许点击「保存」？")
                                .put("_meta", JSONObject().put("codex_approval_kind", "mcp_tool_call").put("tool_name", "js")),
                        ),
                )
                check(texts().any { it == "允许操作电脑？" }) { "computer use approval heading is missing: ${texts()}" }
                // Desktop actions are never batched.
                check(buttons("全部允许 (1)").isEmpty()) { "computer use approvals must not join batch actions" }
                check(buttons("允许").size == 1 && buttons("始终允许").size == 1 && buttons("拒绝").size == 1) {
                    "unexpected computer use decisions: ${texts()}"
                }
                check(buttons("始终允许").single().performClick())
                // Clear the answered card so the next assertions only see the new request.
                handleEvent.invoke(
                    screen,
                    JSONObject().put("method", "codexrm/request/resolved").put("params", JSONObject().put("id", "cua1")),
                )

                handleEvent.invoke(
                    screen,
                    JSONObject().put("id", "form1").put("method", "mcpServer/elicitation/request")
                        .put(
                            "params",
                            JSONObject().put("threadId", THREAD).put("serverName", "other").put("mode", "form").put("message", "填写信息")
                                .put("requestedSchema", JSONObject().put("type", "object").put("properties", JSONObject().put("name", JSONObject().put("type", "string")))),
                        ),
                )
                check(buttons("允许").isEmpty() && buttons("始终允许").isEmpty()) { "form elicitations must keep the raw response path" }
                check(texts().any { it.contains("填写信息") }) { "form elicitation details are missing: ${texts()}" }
            }

            check(frames.size == 1) { "expected one approval reply, got ${frames.map { it.optString("id") }}" }
            val reply = frames.single()
            check(reply.getString("id") == "cua1") { "unexpected reply id: ${reply.optString("id")}" }
            val result = reply.getJSONObject("result")
            check(result.getString("action") == "accept") { "unexpected elicitation action: $result" }
            check(result.getJSONObject("_meta").getString("persist") == "always") { "persistent grant was not sent: $result" }

            test.finish(Activity.RESULT_OK, Bundle().apply {
                putString("stream", "Computer use references, rendering and elicitation approvals passed\n")
            })
        } catch (error: Throwable) {
            test.finish(Activity.RESULT_CANCELED, Bundle().apply { putString("stream", error.stackTraceToString()) })
        } finally {
            activity?.let { screen -> test.runOnMainSync { screen.finish() } }
        }
    }
}
