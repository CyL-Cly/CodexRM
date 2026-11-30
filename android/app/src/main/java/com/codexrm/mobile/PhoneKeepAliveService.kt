package com.codexrm.mobile

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.os.IBinder

/** Keeps the user-authorized root pipe proxy alive while a local phone turn is running. */
internal class PhoneKeepAliveService : Service() {
    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == STOP || stopRequested == null) {
            stopRequested?.invoke()
            stopSelf()
            return START_NOT_STICKY
        }
        val notifications = getSystemService(NotificationManager::class.java)
        notifications.createNotificationChannel(NotificationChannel(CHANNEL, "本机虚拟屏", NotificationManager.IMPORTANCE_LOW))
        val open = PendingIntent.getActivity(this, 25, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE)
        val stop = PendingIntent.getService(this, 25, Intent(this, PhoneKeepAliveService::class.java).setAction(STOP), PendingIntent.FLAG_IMMUTABLE)
        startForeground(25, Notification.Builder(this, CHANNEL)
            .setSmallIcon(android.R.drawable.ic_menu_manage)
            .setContentTitle("本机 Codex 虚拟屏已授权")
            .setContentText("仅在本机 Codex 会话中使用")
            .setVisibility(Notification.VISIBILITY_PRIVATE)
            .setContentIntent(open).setOngoing(true)
            .addAction(Notification.Action.Builder(null, "停止本机任务", stop).build())
            .build())
        return START_NOT_STICKY
    }

    override fun onTaskRemoved(rootIntent: Intent?) {
        stopRequested?.invoke()
        stopSelf()
    }

    companion object {
        private const val CHANNEL = "local_phone_screen"
        private const val STOP = "com.codexrm.mobile.STOP_PHONE_SCREEN"
        // Both the service and connection callbacks run on the UI process's main thread.
        private var stopRequested: (() -> Unit)? = null

        fun start(context: Context, stop: () -> Unit): Boolean {
            stopRequested = stop
            val started = runCatching { context.startForegroundService(Intent(context, PhoneKeepAliveService::class.java)) != null }
                .getOrDefault(false)
            if (!started) stopRequested = null
            return started
        }

        fun stop(context: Context, callback: () -> Unit) {
            if (stopRequested !== callback) return
            stopRequested = null
            runCatching { context.stopService(Intent(context, PhoneKeepAliveService::class.java)) }
        }
    }
}
