package com.codexrm.mobile

import android.content.Context
import android.text.TextUtils
import android.view.View
import android.widget.LinearLayout
import com.codexrm.mobile.PhoneReception.Phase

internal class PhoneReceiveDialog(
    context: Context,
    cancel: () -> Unit,
    save: () -> Unit,
    minimized: () -> Unit,
) {
    private val name = Ui.text(context, "", 16f, bold = true).apply {
        maxLines = 2
        ellipsize = TextUtils.TruncateAt.END
    }
    private val bar = MiuixProgressView(context, linear = true)
    private val details = Ui.text(context, "", 14f, Ui.MUTED)
    private val body = Ui.column(context).apply {
        val gap = Ui.dp(context, 12)
        addView(name)
        addView(bar, LinearLayout.LayoutParams(-1, -2).apply { topMargin = gap })
        details.setPadding(0, gap, 0, 0)
        addView(details)
    }
    private val dialog = MiuixDialog.Builder(context).setView(body)
        .setNegativeButton("取消接收", null)
        .setNeutralButton("保存到下载") { _, _ -> save() }
        .setPositiveButton("收起", null)
        .create().apply {
            getButton(MiuixDialog.NEGATIVE).setOnClickListener(cancel)
            setOnDismissListener { minimized() }
        }

    private var shown = false

    fun dismiss() = dialog.dismiss()

    fun show(state: PhoneReception) {
        val phase = state.phase
        val more = state.index < state.total
        val working = phase == Phase.RECEIVING || phase == Phase.SAVING || (phase == Phase.RECEIVED && more)
        val title = when (phase) {
            Phase.RECEIVING -> "正在接收"
            Phase.SAVING -> "正在保存"
            Phase.RECEIVED -> "已接收"
            Phase.CANCELLED -> "已取消接收"
            Phase.FAILED -> "接收失败"
            Phase.INTERRUPTED -> "P2P 直连已断开"
        }
        dialog.setTitle(if (state.total > 1) "$title · ${state.index}/${state.total}" else title)
        if (name.text != state.item.name) name.text = state.item.name
        bar.visibility = if (working) View.VISIBLE else View.GONE
        bar.progress = state.percent
        bar.contentDescription = "接收进度 ${state.percent}%"
        details.text = when (phase) {
            Phase.RECEIVING -> "${state.percent}%  ·  ${transferSize(state.bytes)} / ${transferSize(state.item.size)}\n${transferSize(state.speed)}/s"
            Phase.SAVING -> "100%  ·  ${transferSize(state.item.size)}"
            Phase.RECEIVED -> if (more) "100%  ·  ${transferSize(state.item.size)}\n已存入文件传输助手"
                else "${transferSize(state.item.size)} · 已存入文件传输助手\n可在助手中保存到「下载」并打开。"
            Phase.CANCELLED -> "已取消当前文件。"
            Phase.INTERRUPTED -> "恢复直连后将自动重试。"
            Phase.FAILED -> state.reason.ifBlank { "文件传输中断" }.take(120)
        } + if (!working && state.index > 1) "\n本次已接收 ${state.successes} 个文件" else ""
        dialog.getButton(MiuixDialog.NEGATIVE).visible = phase == Phase.RECEIVING
        dialog.getButton(MiuixDialog.NEUTRAL).apply {
            visible = phase == Phase.RECEIVED && !more
            label = if (state.total > 1) "保存此文件" else "保存到下载"
        }
        dialog.getButton(MiuixDialog.POSITIVE).label = if (working) "收起" else "关闭"
        // OnDismiss is posted asynchronously. A progress callback already in
        // the main queue must not reopen a window the user just closed.
        if (!shown) {
            shown = true
            dialog.show()
        }
    }
}
