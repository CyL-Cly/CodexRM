package com.codexrm.mobile

import android.content.ClipboardManager
import android.content.Context
import android.content.ContextWrapper
import android.os.Handler
import android.os.Looper
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.FileDescriptor
import java.io.FileInputStream
import java.io.FileOutputStream
import kotlin.concurrent.thread
import kotlin.system.exitProcess

internal enum class RootClipboardStatus { OFF, STARTING, ACTIVE, UNAVAILABLE }

private const val READY = 0x43524d31

/** One private pipe per LAN subscription. No clipboard data is passed to the shell. */
internal class KernelSuClipboard(
    private val apk: String,
    private val status: (RootClipboardStatus) -> Unit,
    private val copy: (Long, String) -> Unit,
) {
    private val main = Handler(Looper.getMainLooper())
    @Volatile private var process: Process? = null
    @Volatile private var closed = false
    private val timeout = Runnable { fail() }

    fun start() {
        status(RootClipboardStatus.STARTING)
        main.postDelayed(timeout, 10_000)
        thread(name = "codexrm-clipboard") {
            try {
                // Use the shell UID's background clipboard permission instead of running ART as UID 0.
                // Never let a work profile read the primary user's clipboard.
                check(android.os.Process.myUid() / 100000 == 0)
                val child = ProcessBuilder("su", "2000", "-c", command(apk))
                    .redirectError(ProcessBuilder.Redirect.to(java.io.File("/dev/null"))).start()
                process = child
                try {
                    if (closed) return@thread
                    DataInputStream(child.inputStream).use { input ->
                        check(input.readInt() == READY)
                        main.post {
                            main.removeCallbacks(timeout)
                            if (!closed) status(RootClipboardStatus.ACTIVE)
                        }
                        while (!closed) {
                            val timestamp = input.readLong()
                            val size = input.readInt()
                            check(size in 1..CLIP_LIMIT)
                            val bytes = ByteArray(size)
                            input.readFully(bytes)
                            val text = bytes.toString(Charsets.UTF_8)
                            main.post { if (!closed) copy(timestamp, text) }
                        }
                    }
                } finally {
                    runCatching { child.outputStream.close() }
                    child.destroy()
                    process = null
                }
            } catch (_: Exception) {
                // Missing su, denied KernelSU authorization, or unsupported ROM.
            } finally {
                main.post { if (!closed) fail() }
            }
        }
    }

    private fun fail() {
        close()
        status(RootClipboardStatus.UNAVAILABLE)
    }

    fun close() {
        closed = true
        main.removeCallbacks(timeout)
        process?.let { child ->
            // Closing stdin asks the shell-UID child to exit even if su wrapped it.
            runCatching { child.outputStream.close() }
            child.destroy()
        }
    }

    companion object {
        private fun command(apk: String): String {
            require(apk.startsWith('/') && '\'' !in apk)
            return "CLASSPATH='$apk' exec /system/bin/app_process /system/bin com.codexrm.mobile.ClipboardHelper"
        }
    }
}

/** Entry point for app_process, loaded from the installed, signed APK. */
internal object ClipboardHelper {
    @JvmStatic
    fun main(args: Array<String>) {
        check(android.os.Process.myUid() == 2000)
        @Suppress("DEPRECATION")
        Looper.prepareMainLooper()
        val activityThread = Class.forName("android.app.ActivityThread")
        val system = activityThread.getMethod("systemMain").invoke(null)
        val context = activityThread.getMethod("getSystemContext").invoke(system) as Context
        // A system context retains "android" for AppOps even after createPackageContext.
        // Attribute clipboard access to the actual shell UID and verify the package owner.
        val shell = object : ContextWrapper(context.createPackageContext("com.android.shell", 0)) {
            override fun getOpPackageName() = "com.android.shell"
        }
        check(shell.applicationInfo.uid == android.os.Process.myUid())
        check(shell.checkSelfPermission("android.permission.READ_CLIPBOARD_IN_BACKGROUND") == 0)
        val manager = ClipboardManager::class.java.getDeclaredConstructor(Context::class.java, Handler::class.java)
            .apply { isAccessible = true }.newInstance(shell, Handler(Looper.getMainLooper()))
        val output = DataOutputStream(FileOutputStream(FileDescriptor.out))
        var observedAt = System.currentTimeMillis()
        manager.primaryClipDescription // Verify that the service accepts this context before reporting ready.
        manager.addPrimaryClipChangedListener {
            try {
                val (time, text) = manager.newClipboardText(observedAt) ?: return@addPrimaryClipChangedListener
                observedAt = time
                val bytes = text.toByteArray()
                output.writeLong(time)
                output.writeInt(bytes.size)
                output.write(bytes)
                output.flush()
            } catch (_: Exception) {
                exitProcess(1)
            }
        }
        output.writeInt(READY)
        output.flush()
        // Parent disconnect, app termination and explicit disable all close this pipe.
        thread(name = "clipboard-lifetime") {
            try { FileInputStream(FileDescriptor.`in`).read() } finally { exitProcess(0) }
        }
        Looper.loop()
    }
}
