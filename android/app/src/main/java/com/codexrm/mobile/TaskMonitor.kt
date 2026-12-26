package com.codexrm.mobile

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import org.json.JSONObject

internal class TaskMonitor : Service() {
    private class ActiveTurn(val id: String = "", var misses: Int = 0)

    private var client: CodexClient? = null
    private var sharedListener: CodexClient.Listener? = null
    private lateinit var owner: Device
    private val activeTurns = mutableMapOf<String, ActiveTurn>()
    private val handler = Handler(Looper.getMainLooper())
    private val verifyTasks = Runnable { verifyActiveTasks() }
    private val notified = LinkedHashSet<String>()
    private val notifications get() = getSystemService(NotificationManager::class.java)

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val id = intent?.getStringExtra(DEVICE).orEmpty()
        val device = DeviceStore(this).load().firstOrNull { it.agentId == id }
        val threads = intent?.getStringArrayExtra(ACTIVE_THREADS).orEmpty().filter { it.isNotEmpty() && enabled(this, id) }
        if (device == null || (threads.isEmpty() && shared == null)) {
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
        startMonitoring()
        return START_NOT_STICKY
    }

    private fun startMonitoring() {
        val device = owner
        val title = when {
            shared?.syncingClipboard == true -> "正在通过局域网同步剪贴板"
            shared != null -> "正在保持 P2P 直连"
            else -> "正在监听 Codex 任务"
        }
        val notification = Notification.Builder(this, STATUS)
            .setSmallIcon(android.R.drawable.stat_notify_sync_noanim)
            .setContentTitle(title)
            .setContentText(device.displayName)
            .setContentIntent(open(device, ""))
            .setVisibility(Notification.VISIBILITY_PRIVATE)
            .setOngoing(true).build()
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(1, notification, if (shared != null) ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE
                else ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        } else startForeground(1, notification)
        val listener = object : CodexClient.Listener {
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
        }
        val existing = shared
        if (existing != null) {
            // A second RM login for this phone would evict the existing P2P session.
            client = existing
            sharedListener = listener
            if (activeTurns.isNotEmpty()) verifyActiveTasks()
        } else {
            client = CodexClient(this, device, listener, relayOnly = true).also { it.start() }
        }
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
        if (client === connection && activeTurns.isNotEmpty()) handler.postDelayed(verifyTasks, 15_000L)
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
        if (activeTurns.isEmpty() && sharedListener == null) stopMonitoring()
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
        if (sharedListener == null) connection?.stop()
        sharedListener = null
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
        private var shared: CodexClient? = null

        fun holding(connection: CodexClient?) = connection != null && shared === connection

        fun start(context: Context, device: String, threads: Map<String, String>, clipboard: CodexClient?) {
            if (threads.isEmpty() && clipboard == null) return
            shared = clipboard
            val intent = Intent(context, TaskMonitor::class.java)
                .putExtra(DEVICE, device).putExtra(ACTIVE_THREADS, threads.keys.toTypedArray())
                .putExtra(TURN_IDS, android.os.Bundle().apply { threads.forEach { (thread, id) -> putString(thread, id) } })
            runCatching { context.startForegroundService(intent) }.onFailure { shared = null }
        }

        fun forward(connection: CodexClient?, message: JSONObject) {
            val monitor = runningMonitor ?: return
            if (holding(connection) && monitor.activeTurns.isNotEmpty()) monitor.sharedListener?.onRpcEvent(message)
        }

        fun release(connection: CodexClient?) {
            if (!holding(connection)) return
            shared = null
            val monitor = runningMonitor ?: return
            if (monitor.sharedListener == null) return
            monitor.handler.removeCallbacks(monitor.verifyTasks)
            monitor.client = null
            monitor.sharedListener = null
            if (monitor.activeTurns.isEmpty()) monitor.stopMonitoring() else monitor.startMonitoring()
        }

        fun stop(context: Context) {
            shared = null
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
