package com.codexrm.mobile

import android.content.Context
import android.os.Parcel
import android.os.ParcelFileDescriptor
import android.os.PowerManager
import android.os.Process
import android.os.SystemClock
import android.os.UserHandle
import org.json.JSONObject
import java.io.Closeable
import java.io.File
import java.io.IOException
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.ScheduledThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

internal object LocalPhoneControl {
    private const val PREFS = "local_phone_control"
    private const val ENABLED = "enabled"
    private const val MIN_RUNTIME_VERSION = 7L

    fun supported(context: Context): Boolean = LocalCodex.supported &&
        Process.myUserHandle() == UserHandle.getUserHandleForUid(0) && LocalCodex.available(context) && runCatching {
            @Suppress("DEPRECATION")
            context.packageManager.getPackageInfo(LocalCodex.PACKAGE, 0).longVersionCode >= MIN_RUNTIME_VERSION
        }.getOrDefault(false)

    fun enabled(context: Context): Boolean =
        context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).getBoolean(ENABLED, false)

    fun setEnabled(context: Context, enabled: Boolean) {
        context.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit().putBoolean(ENABLED, enabled).apply()
    }
}

/** This runs in the UI APK UID. The unsandboxed Codex shell is in a different APK/UID. */
internal class PhoneControlSession(private val context: Context) : Closeable {
    private val requests = ParcelFileDescriptor.createPipe()
    private val responses = try { ParcelFileDescriptor.createPipe() }
        catch (failure: IOException) { requests.forEach { it.close() }; throw failure }
    private val closed = AtomicBoolean()
    private val lock = Any()
    private val wake = context.getSystemService(PowerManager::class.java).newWakeLock(
        PowerManager.PARTIAL_WAKE_LOCK, "CodexRM:PhoneScreen",
    ).apply { setReferenceCounted(false) }
    private val timer = ScheduledThreadPoolExecutor(1).apply { removeOnCancelPolicy = true }
    private var awakeUntil = 0L
    private var root: java.lang.Process? = null
    private var rootReplies: java.io.InputStream? = null

    fun writeDescriptors(parcel: Parcel) {
        responses[0].writeToParcel(parcel, 0)
        requests[1].writeToParcel(parcel, 0)
    }

    fun finishHandoff(accepted: Boolean) {
        closeQuietly(responses[0])
        closeQuietly(requests[1])
        if (accepted && !closed.get()) Thread(::serve, "codex-phone-controller").start() else close()
    }

    private fun serve() {
        try {
            ParcelFileDescriptor.AutoCloseInputStream(requests[0]).buffered().use { input ->
                ParcelFileDescriptor.AutoCloseOutputStream(responses[1]).bufferedWriter(Charsets.UTF_8).use { output ->
                    while (!closed.get()) {
                        val line = PhoneScreenMain.readLine(input, 32 * 1024) ?: break
                        if (!keepAwake()) return
                        val deadline = try { timer.schedule(::close, 31, TimeUnit.SECONDS) }
                        catch (_: RejectedExecutionException) { return }
                        val result = try { sendToRoot(line) } finally { deadline.cancel(false) }
                        output.write(result)
                        output.newLine()
                        output.flush()
                    }
                }
            }
        } catch (_: IOException) {
            // Local pipes closed. Don't log content.
        } finally { close() }
    }

    fun keepAwake(): Boolean = synchronized(lock) {
        if (closed.get()) return@synchronized false
        // Refresh only near expiry. This keeps the CPU awake, not the primary display.
        val now = SystemClock.elapsedRealtime()
        if (!wake.isHeld || now + 60_000 > awakeUntil) {
            if (wake.isHeld) wake.release()
            wake.acquire(TimeUnit.MINUTES.toMillis(5))
            awakeUntil = now + TimeUnit.MINUTES.toMillis(5)
        }
        true
    }

    private fun sendToRoot(line: String): String {
        val process = try {
            synchronized(lock) {
                if (closed.get()) throw IOException()
                root?.takeIf { it.isAlive } ?: startRoot().also { root = it; rootReplies = it.inputStream.buffered() }
            }
        } catch (_: IOException) {
            return error("KernelSU root unavailable. Grant root to CodexRM, not to the local runtime extension")
        }
        return try {
            val input = synchronized(lock) { rootReplies } ?: throw IOException()
            process.outputStream.write((line + "\n").toByteArray(Charsets.UTF_8))
            process.outputStream.flush()
            PhoneScreenMain.readLine(input, 192 * 1024) ?: throw IOException()
        } catch (_: IOException) {
            synchronized(lock) { stopRoot() }
            error("Root helper exited or permission was denied. Check CodexRM's KernelSU grant; the action may have run")
        }
    }

    private fun startRoot(): java.lang.Process {
        // Load only the installed, package-manager-owned APK. No workspace path or tool args become shell code.
        val apk = context.applicationInfo.sourceDir.replace("'", "'\\''")
        val command = "CLASSPATH='$apk' exec /system/bin/app_process /system/bin com.codexrm.mobile.PhoneScreenMain"
        return ProcessBuilder("su", "-c", command).directory(File("/"))
            .redirectError(ProcessBuilder.Redirect.to(File("/dev/null"))).start()
    }

    private fun stopRoot() {
        root?.let { process ->
            // EOF asks the root process to release its display. Binder death and its own watchdog
            // are fallbacks; an unprivileged Android UID cannot signal a UID-0 process directly.
            closeQuietly(process.outputStream)
            if (process.isAlive) process.destroy()
        }
        root = null
        rootReplies = null
    }

    override fun close() {
        if (!closed.compareAndSet(false, true)) return
        timer.shutdownNow()
        synchronized(lock) {
            runCatching { if (wake.isHeld) wake.release() }
            stopRoot()
        }
        requests.forEach(::closeQuietly)
        responses.forEach(::closeQuietly)
    }

    private fun closeQuietly(value: Closeable?) { runCatching { value?.close() } }
    private fun error(message: String) = JSONObject().put("ok", false).put("error", message).toString()
}
