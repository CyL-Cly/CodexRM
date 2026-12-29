package com.codexrm.mobile

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import org.json.JSONObject

internal class TaskMonitor : Service() {
    private class ActiveTurn(val id: String = "", var misses: Int = 0)

    private var client: CodexClient? = null
    private lateinit var owner: Device
    private val activeTurns = mutableMapOf<String, ActiveTurn>()
    private val handler = Handler(Looper.getMainLooper())
    private val verifyTasks = Runnable { verifyActiveTasks() }
    private val notified = LinkedHashSet<String>()
    private val notifications get() = getSystemService(NotificationManager::class.java)

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val id = intent?.getStringExtra(DEVICE).orEmpty()
        val device = DeviceStore(this).load().firstOrNull { it.agentId == id && enabled(this, id) }
        val threads = intent?.getStringArrayExtra(ACTIVE_THREADS).orEmpty().filter { it.isNotEmpty() }
        if (device == null || threads.isEmpty()) {
            stopMonitoring()
            return START_NOT_STICKY
        }
        if (client != null) return START_NOT_STICKY
        owner = device
        val ids = intent?.getBundleExtra(TURN_IDS)
        threads.forEach { activeTurns[it] = ActiveTurn(ids?.getString(it).orEmpty()) }
        runningMonitor = this
        notifications.createNotificationChannel(NotificationChannel(STATUS, "后台任务监听", NotificationManager.IMPORTANCE_LOW))
        notifications.createNotificationChannel(NotificationChannel(EVENTS, "任务提醒", NotificationManager.IMPORTANCE_DEFAULT))
        startForeground(1, Notification.Builder(this, STATUS)
            .setSmallIcon(android.R.drawable.stat_notify_sync_noanim)
            .setContentTitle("正在监听 Codex 任务")
            .setContentText(device.displayName)
            .setContentIntent(open(device, ""))
            .setVisibility(Notification.VISIBILITY_PRIVATE)
            .setOngoing(true).build())
        client = CodexClient(this, device, object : CodexClient.Listener {
            override fun onState(state: ConnectionState, agent: JSONObject?) {
                handler.removeCallbacks(verifyTasks)
                if (state == ConnectionState.ONLINE) {
                    client?.request("codexrm/info", JSONObject()) { _, _ -> }
                    verifyActiveTasks()
                }
            }
            override fun onFailure(message: String) = Unit
            override fun onAuthorizationExpired() { stopMonitoring() }
            override fun onDirectFallback() = Unit
            override fun onRpcEvent(message: JSONObject) {
                val params = message.objectAt("params")
                val turn = params.objectAt("turn")
                val thread = params.string("threadId").ifEmpty { turn.string("threadId") }
                val method = message.string("method")
                val id = message.string("id")
                if (method == "serverRequest/resolved" || method == "codexrm/request/resolved") {
                    val resolved = params.string("requestId").ifBlank { params.string("id") }
                    if (resolved.isNotEmpty()) notifications.cancel("${device.agentId}:request:$resolved", 2)
                    return
                }
                if (thread.isEmpty()) return
                val terminal = TaskResult.terminal(method, params)
                if (terminal != null) {
                    val active = activeTurns[thread] ?: return
                    if (active.id.isNotEmpty() && active.id != terminal.string("id")) return
                    notifyTaskEvent(device, "turn/completed", thread, "", terminal)
                    finishTask(thread)
                    return
                }
                notifyTaskEvent(device, method, thread, id, turn, approval = ProtocolFormatter.isElicitationApproval(message))
                when (method) {
                    "turn/started" -> activeTurns[thread] = ActiveTurn(turn.string("id"))
                    "thread/archived", "thread/deleted" -> finishTask(thread)
                }
            }
        }, relayOnly = true).also { it.start() }
        return START_NOT_STICKY
    }

    private fun notifyTaskEvent(device: Device, method: String, thread: String, id: String, turn: JSONObject, approval: Boolean = false) {
        val event = when {
            id.isNotEmpty() && method == "item/tool/requestUserInput" -> "request:$id" to "Codex 需要回答"
            id.isNotEmpty() && (approval || method.endsWith("/requestApproval") ||
                method == "execCommandApproval" || method == "applyPatchApproval") -> "request:$id" to "Codex 需要审批"
            method == "turn/completed" && turn.string("id").isNotEmpty() ->
                "done:$thread:${turn.string("id")}" to (TaskResult.title(turn.string("status")) ?: return)
            else -> return
        }
        if (!notified.add(event.first)) return
        if (notified.size > 256) notified.remove(notified.first())
        val tag = "${device.agentId}:${event.first}"
        if (method == "turn/completed") {
            val prefs = getSharedPreferences(STATUS, MODE_PRIVATE)
            val recent = org.json.JSONArray(prefs.getString("recentResults", "[]"))
            if ((0 until recent.length()).any { recent.optString(it) == tag }) return
            if (recent.length() >= 128) recent.remove(0)
            prefs.edit().putString("recentResults", recent.put(tag).toString()).apply()
        }
        notifications.notify(tag, 2, Notification.Builder(this, EVENTS)
            .setSmallIcon(android.R.drawable.stat_notify_more)
            .setContentTitle(event.second)
            .setContentText(device.displayName)
            .setContentIntent(open(device, thread))
            .setVisibility(Notification.VISIBILITY_PRIVATE)
            .setAutoCancel(true).build())
    }

    private fun verifyActiveTasks() {
        val connection = client ?: return
        handler.removeCallbacks(verifyTasks)
        // A task may finish during the handoff to the service or while disconnected.
        for ((thread, active) in activeTurns.toMap()) {
            connection.request("thread/read", JSONObject().put("threadId", thread).put("includeTurns", false), 10_000L) { result, error ->
                if (client !== connection || activeTurns[thread] !== active) return@request
                val status = result?.objectAt("thread")?.objectAt("status")?.string("type")
                if (status == "idle" || status == "notLoaded" || status == "systemError" || threadNeedsResume(error, thread)) {
                    recoverResult(connection, thread, active)
                }
            }
        }
        if (client === connection) handler.postDelayed(verifyTasks, 15_000L)
    }

    private fun recoverResult(connection: CodexClient, thread: String, active: ActiveTurn) {
        val params = JSONObject().put("threadId", thread).put("sortDirection", "desc")
            .put("limit", if (active.id.isEmpty()) 1 else 4).put("itemsView", "notLoaded")
        connection.request("thread/turns/list", params, 10_000L) { result, error ->
            if (client !== connection || activeTurns[thread] !== active) return@request
            if (error is RpcOutcomeUnknown) return@request
            val turn = result?.let { TaskResult.find(it, active.id) }
            if (turn != null && TaskResult.title(turn.string("status")) != null) {
                notifyTaskEvent(owner, "turn/completed", thread, "", turn)
                finishTask(thread)
            } else if (++active.misses >= 3) {
                finishTask(thread)
            }
        }
    }

    private fun finishTask(thread: String) {
        activeTurns.remove(thread)
        if (activeTurns.isEmpty()) stopMonitoring()
    }

    private fun stopMonitoring() {
        closeClient()
        stopSelf()
    }

    private fun open(device: Device, thread: String): PendingIntent = PendingIntent.getActivity(
        this, 0,
        Intent(this, MainActivity::class.java).setAction(OPEN)
            .setData(android.net.Uri.Builder().scheme("codexrm-task").authority("open")
                .appendPath(device.agentId).appendPath(thread).build())
            .putExtra(DEVICE, device.agentId).putExtra(THREAD, thread),
        PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
    )

    override fun onDestroy() {
        closeClient()
        super.onDestroy()
    }

    private fun closeClient() {
        if (runningMonitor === this) runningMonitor = null
        handler.removeCallbacks(verifyTasks)
        activeTurns.clear()
        val connection = client
        client = null
        connection?.stop()
        stopForeground(STOP_FOREGROUND_REMOVE)
    }

    companion object {
        const val OPEN = "com.codexrm.mobile.OPEN_TASK"
        const val DEVICE = "device"
        const val THREAD = "thread"
        const val ACTIVE_THREADS = "activeThreads"
        private const val TURN_IDS = "turnIds"
        private const val STATUS = "task-monitor"
        private const val EVENTS = "task-events"
        private var runningMonitor: TaskMonitor? = null

        fun start(context: Context, device: String, threads: Map<String, String>) {
            if (threads.isEmpty()) return
            val intent = Intent(context, TaskMonitor::class.java)
                .putExtra(DEVICE, device).putExtra(ACTIVE_THREADS, threads.keys.toTypedArray())
                .putExtra(TURN_IDS, android.os.Bundle().apply { threads.forEach { (thread, id) -> putString(thread, id) } })
            runCatching { context.startForegroundService(intent) }
        }

        fun stop(context: Context) {
            runningMonitor?.closeClient()
            context.stopService(Intent(context, TaskMonitor::class.java))
        }
        fun enabled(context: Context, agent: String) =
            context.getSharedPreferences(STATUS, Context.MODE_PRIVATE).getBoolean(agent, false)
        fun enable(context: Context, agent: String, enabled: Boolean) {
            context.getSharedPreferences(STATUS, Context.MODE_PRIVATE).edit().putBoolean(agent, enabled).apply()
        }
    }
}
