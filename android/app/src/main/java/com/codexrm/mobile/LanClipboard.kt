package com.codexrm.mobile

import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Context
import android.os.PersistableBundle
import org.json.JSONObject
import java.util.UUID

internal const val CLIP_LIMIT = 64 * 1024
private const val FROM_DESKTOP = "com.codexrm.mobile.FROM_DESKTOP"

internal fun validClipboardText(text: String) =
    text.length in 1..CLIP_LIMIT && '\u0000' !in text && text.toByteArray().size <= CLIP_LIMIT

private fun ClipDescription.skip() = extras?.getBoolean(FROM_DESKTOP) == true ||
    extras?.getBoolean("android.content.extra.IS_SENSITIVE") == true

internal fun ClipboardManager.newClipboardText(after: Long): Pair<Long, String>? {
    val description = primaryClipDescription ?: return null
    if (description.timestamp <= after || description.skip()) return null
    val clip = primaryClip ?: return null
    val current = clip.description
    if (current.timestamp <= after || current.skip() || clip.itemCount != 1) return null
    val item = clip.getItemAt(0)
    if (item.uri != null || item.intent != null) return null
    val text = item.text?.toString() ?: return null
    return if (validClipboardText(text)) current.timestamp to text else null
}

/** Owned by a single active LAN transport. No clipboard data is persisted. */
internal class LanClipboard(
    private val context: Context,
    private val statusChanged: () -> Unit,
    private val send: (String) -> Boolean,
) {
    private val manager = context.getSystemService(ClipboardManager::class.java)
    private val listener = ClipboardManager.OnPrimaryClipChangedListener { checkLocalCopy() }
    private var stream = ""
    private var observedAt = 0L
    private var root: KernelSuClipboard? = null
    var rootStatus = RootClipboardStatus.OFF
        private set(value) {
            if (field == value) return
            field = value
            statusChanged()
        }

    fun useKernelSu(enabled: Boolean) {
        if (!enabled || !active) {
            root?.close()
            root = null
            rootStatus = RootClipboardStatus.OFF
        } else if (root == null) {
            root = KernelSuClipboard(context.applicationInfo.sourceDir, { rootStatus = it }, ::localCopy)
            root?.start()
        }
    }

    val active get() = stream.isNotEmpty()

    fun start() {
        if (active) return
        stream = UUID.randomUUID().toString()
        observedAt = System.currentTimeMillis()
        if (runCatching { manager.addPrimaryClipChangedListener(listener) }.isFailure || !frame("start")) {
            stop(notify = false)
        }
    }

    fun stop(notify: Boolean = true) {
        useKernelSu(false)
        if (!active) return
        if (notify) frame("stop")
        stream = ""
        runCatching { manager.removePrimaryClipChangedListener(listener) }
    }

    private fun frame(op: String, text: String? = null): Boolean {
        val payload = JSONObject().put("op", op).put("text", text)
        return send(JSONObject().put("type", TYPE).put("streamId", stream).put("message", payload).toString())
    }

    private fun localCopy(time: Long, text: String) {
        if (!active || time <= observedAt || !validClipboardText(text)) return
        observedAt = time
        frame("set", text)
    }

    // Android 10+ can withhold listener callbacks while the app lacks focus.
    // Inspect metadata first and never send anything from before subscription.
    fun checkLocalCopy() {
        if (!active) return
        runCatching {
            val (time, text) = manager.newClipboardText(observedAt) ?: return
            localCopy(time, text)
        }
    }

    fun receive(envelope: JSONObject) {
        if (!active || envelope.string("streamId") != stream) return
        val message = envelope.optJSONObject("message") ?: return
        if (message.string("op") != "set") return
        val text = message.opt("text") as? String ?: return
        if (!validClipboardText(text)) return
        val clip = ClipData.newPlainText("CodexRM", text)
        clip.description.extras = PersistableBundle().apply { putBoolean(FROM_DESKTOP, true) }
        runCatching { manager.setPrimaryClip(clip) }
    }

    companion object {
        const val TYPE = "lan_clipboard"
    }
}
