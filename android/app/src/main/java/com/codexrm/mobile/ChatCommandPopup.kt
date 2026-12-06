package com.codexrm.mobile

import android.graphics.Color
import android.graphics.drawable.ColorDrawable
import android.text.TextUtils
import android.view.Gravity
import android.view.View
import android.widget.LinearLayout
import android.widget.PopupWindow
import android.widget.ScrollView
import android.widget.Switch

internal data class ChatCommand(
    val icon: String,
    val title: String,
    val detail: String,
    val checked: Boolean? = null,
    val action: () -> Unit,
)

internal object ChatCommandPopup {
    fun show(anchor: View, commands: List<ChatCommand>, below: Boolean = false) {
        val context = anchor.context
        val density = context.resources.displayMetrics.density
        val popup = PopupWindow(context)
        val list = Ui.column(context).apply { setPadding(Ui.dp(context, 5), Ui.dp(context, 5), Ui.dp(context, 5), Ui.dp(context, 5)) }
        val frame = ScrollView(context).apply {
            background = Ui.rounded(TelegramChatStyle.composer, 16 * density, Ui.BORDER)
            clipToOutline = true
            addView(list, LinearLayout.LayoutParams(-1, -2))
        }
        for (command in commands) {
            val row = Ui.column(context, false).apply {
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = Ui.dp(context, 52)
                setPaddingRelative(Ui.dp(context, 12), 0, Ui.dp(context, 8), 0)
                background = Ui.ripple(Color.TRANSPARENT, 10 * density)
            }
            row.addView(IconView(context, command.icon, TelegramChatStyle.incomingMeta),
                LinearLayout.LayoutParams(Ui.dp(context, 19), Ui.dp(context, 19)))
            val labels = Ui.column(context).apply {
                setPaddingRelative(Ui.dp(context, 12), Ui.dp(context, 4), 0, Ui.dp(context, 4))
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS
                addView(Ui.text(context, command.title, 15f, bold = true))
                addView(Ui.text(context, command.detail, 12f, Ui.MUTED).apply {
                    maxLines = 2
                    ellipsize = TextUtils.TruncateAt.END
                })
            }
            row.addView(labels, LinearLayout.LayoutParams(0, -2, 1f))
            val description = "${command.title}，${command.detail}"
            if (command.checked == null) {
                row.isFocusable = true
                row.contentDescription = description
                row.setOnClickListener { popup.dismiss(); command.action() }
            } else {
                val toggle = Switch(context).apply {
                    contentDescription = description
                    isChecked = command.checked
                    minimumHeight = Ui.dp(context, 48)
                    setOnCheckedChangeListener { _, _ -> popup.dismiss(); command.action() }
                }
                row.addView(toggle, LinearLayout.LayoutParams(-2, -2).apply { marginStart = Ui.dp(context, 8) })
                row.setOnClickListener { toggle.performClick() }
                row.importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            list.addView(row, LinearLayout.LayoutParams(-1, -2))
        }
        val location = IntArray(2)
        anchor.getLocationOnScreen(location)
        val visible = android.graphics.Rect().also(anchor::getWindowVisibleDisplayFrame)
        val gap = Ui.dp(context, 8)
        val available = if (below) visible.bottom - location[1] - anchor.height - gap else location[1] - visible.top - gap
        val height = minOf(Ui.dp(context, 10 + commands.size * 52), available.coerceAtLeast(Ui.dp(context, 96)))
        popup.apply {
            contentView = frame
            width = minOf(Ui.dp(context, 340), visible.width() - Ui.dp(context, 20)).coerceAtLeast(Ui.dp(context, 140))
            this.height = height
            isFocusable = true
            isOutsideTouchable = true
            inputMethodMode = PopupWindow.INPUT_METHOD_NOT_NEEDED
            elevation = Ui.dp(context, 12).toFloat()
            setBackgroundDrawable(ColorDrawable(Color.TRANSPARENT))
            if (below) showAsDropDown(anchor, 0, gap, Gravity.END)
            else showAsDropDown(anchor, 0, -height - anchor.height - gap, Gravity.START)
        }
    }
}
