package com.codexrm.mobile

import android.content.ContentResolver
import android.content.res.AssetFileDescriptor
import android.net.Uri
import android.os.CancellationSignal
import android.os.ParcelFileDescriptor
import android.provider.OpenableColumns
import java.io.Closeable
import java.io.IOException
import java.util.UUID

internal const val PHONE_SHARE_DIRECT_WAIT_MS = 3_000L

internal enum class PhoneShareReadiness { DIRECT, WAIT, CONFIRM }

internal fun phoneShareReadiness(direct: Boolean, now: Long, deadline: Long): PhoneShareReadiness = when {
    direct -> PhoneShareReadiness.DIRECT
    now < deadline -> PhoneShareReadiness.WAIT
    else -> PhoneShareReadiness.CONFIRM
}

internal data class PhoneSharePart(val id: String, val uri: Uri?)

internal class PhoneShareBatch(val owner: Device, content: SharedContent) {
    val id = UUID.randomUUID().toString()
    val text = content.text
    private val fileLimit = if (text.isNotBlank()) 63 else 64
    val truncated = content.files.size > fileLimit
    val parts = buildList {
        content.files.take(fileLimit).forEach { add(PhoneSharePart(UUID.randomUUID().toString(), it)) }
        if (text.isNotBlank()) add(PhoneSharePart(UUID.randomUUID().toString(), null))
    }
    var index = 0
        private set
    fun current(): PhoneSharePart? = parts.getOrNull(index)
    fun remaining(): List<PhoneSharePart> = parts.drop(index)
    fun advance() { index++ }
}

internal fun phoneShareFileName(raw: String): String = raw.map { ch ->
    if (ch in "<>:\"/\\|?*" || ch.isISOControl()) '_' else ch
}.joinToString("").take(180).trim().trimEnd('.').ifBlank { "文件" }

internal class OpenPhoneShare(
    val name: String, val size: Long, val source: DesktopUploadSource, private val asset: AssetFileDescriptor? = null,
) : Closeable {
    override fun close() { asset?.close() }
}

internal fun openPhoneShare(
    resolver: ContentResolver, uri: Uri?, text: String, signal: CancellationSignal,
): OpenPhoneShare {
    if (uri == null) {
        val bytes = text.toByteArray()
        if (bytes.size.toLong() > TransferEntry.MAX_FILE) throw IOException("单个文件最大 512 MB")
        return OpenPhoneShare("分享内容.txt", bytes.size.toLong(), DesktopUploadSource({ bytes.inputStream() }))
    }
    val asset = resolver.openAssetFileDescriptor(uri, "r", signal) ?: throw IOException("无法读取原文件")
    try {
        val part = asset.parcelFileDescriptor
        val statSize = part.statSize // Pipes and other non-regular sources return -1.
        val offset = asset.startOffset
        val available = if (offset in 0..statSize) statSize - offset else -1L
        val size = if (asset.declaredLength == AssetFileDescriptor.UNKNOWN_LENGTH) available else asset.declaredLength
        if (size < 0 || size > available) throw IOException("此文件来源不支持直接发送，可先缓存再发送")
        if (size > TransferEntry.MAX_FILE) throw IOException("单个文件最大 512 MB")
        var rawName = uri.lastPathSegment.orEmpty().substringAfterLast('/')
        if (uri.scheme == ContentResolver.SCHEME_CONTENT) {
            resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null, signal)?.use { cursor ->
                if (cursor.moveToFirst()) rawName = cursor.getString(0).orEmpty().ifBlank { rawName }
            }
        }
        val source = DesktopUploadSource(open = {
            // Older Agents can still pull chunks from the exact same source range.
            val input = ParcelFileDescriptor.AutoCloseInputStream(ParcelFileDescriptor.dup(part.fileDescriptor))
            try { input.channel.position(offset); input }
            catch (failure: Exception) { runCatching { input.close() }; throw failure }
        }) { direct, id, length -> direct.upload(id, part.fd, offset, length) }
        return OpenPhoneShare(phoneShareFileName(rawName), size, source, asset)
    } catch (failure: Exception) {
        runCatching { asset.close() }
        throw failure
    }
}
