package com.codexrm.mobile

import android.os.Handler
import android.os.Looper
import org.json.JSONObject
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.Executors

private val desktopUploadWorker = Executors.newSingleThreadExecutor()
internal const val DESKTOP_SHARE_DIRECT_REQUIRED = "发送到电脑需要 P2P 直连，请重新连接后重试"

internal class DesktopUploadSource(
    val open: () -> InputStream,
    val stream: ((DirectTransport, String, Long) -> Boolean)? = null,
) {
    companion object {
        fun file(file: File) = DesktopUploadSource(file::inputStream) { direct, id, size -> direct.upload(id, file, size) }
    }
}

internal class DesktopUploadControl(private val onCommit: () -> Unit) {
    @Volatile var cancelled = false
        private set
    var abort: (() -> Unit)? = null
    fun cancel() {
        cancelled = true
        abort?.invoke()
        abort = null
    }
    fun committing() {
        abort = null
        onCommit()
    }
}

internal fun CodexClient.uploadDesktopFile(metadata: JSONObject, file: File, progress: (Int) -> Unit, complete: RpcCallback) {
    withDesktopShareTransport { transport ->
        if (transport == null) complete.onComplete(null, IOException(DESKTOP_SHARE_DIRECT_REQUIRED))
        else uploadDesktopFile(transport, metadata, file, progress, complete = complete)
    }
}

internal fun CodexClient.uploadDesktopFile(
    transport: DirectTransport, metadata: JSONObject, file: File, progress: (Int) -> Unit,
    control: DesktopUploadControl? = null, complete: RpcCallback,
) {
    uploadDesktopFile(transport, metadata, DesktopUploadSource.file(file), progress, control, complete)
}

internal fun CodexClient.uploadDesktopFile(
    transport: DirectTransport, metadata: JSONObject, source: DesktopUploadSource, progress: (Int) -> Unit,
    control: DesktopUploadControl? = null, complete: RpcCallback,
) {
    val size = metadata.optLong("size")
    val main = Handler(Looper.getMainLooper())
    val params = JSONObject(metadata.toString()).put("uploadStream", source.stream != null)
    progress(0)
    requestDesktopShare(transport, "begin", params) { result, error ->
        if (error != null || result == null) {
            complete.onComplete(null, error ?: IOException("文件上传失败"))
            return@requestDesktopShare
        }
        if (result.optBoolean("alreadySaved")) {
            complete.onComplete(result, null)
            return@requestDesktopShare
        }
        val id = result.string("id")
        val reference = JSONObject().put("id", id)
        val abort = { requestDesktopShare(transport, "abort", reference) { _, _ -> } }
        fun fail(failure: Exception) {
            abort()
            control?.abort = null
            complete.onComplete(null, failure)
        }
        if (control?.cancelled == true) {
            fail(IOException("发送已取消"))
            return@requestDesktopShare
        }
        control?.abort = abort
        if (!result.optBoolean("uploadStream")) {
            uploadAttachment(metadata, source.open, progress, begun = result, desktopTransport = transport,
                desktopControl = control, complete = complete)
            return@requestDesktopShare
        }
        val stream = source.stream
        if (stream == null) {
            fail(IOException("当前文件无法使用直连流"))
            return@requestDesktopShare
        }
        val poll = object : Runnable {
            private var last = 0
            override fun run() {
                if (control?.cancelled == true) return
                val percent = transport.uploadProgress()
                if (percent > last) {
                    last = percent
                    progress(percent)
                }
                main.postDelayed(this, 200)
            }
        }
        main.postDelayed(poll, 200)
        desktopUploadWorker.execute {
            val sent = control?.cancelled != true && runCatching { stream(transport, id, size) }.getOrDefault(false)
            main.post {
                main.removeCallbacks(poll)
                if (control?.cancelled == true) {
                    fail(IOException("发送已取消"))
                    return@post
                }
                if (!sent) {
                    fail(IOException("直连文件上传失败"))
                    return@post
                }
                control?.committing()
                requestDesktopShare(transport, "finish", reference) { finished, failure ->
                    if (finished == null || failure != null) fail(failure ?: IOException("文件保存失败"))
                    else {
                        progress(100)
                        complete.onComplete(finished, null)
                    }
                }
            }
        }
    }
}
