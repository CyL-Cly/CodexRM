package com.codexrm.mobile

import android.content.Context
import android.content.res.ColorStateList
import android.view.View
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.ScrollView
import org.json.JSONObject
import java.text.DateFormat
import java.time.Instant
import java.util.Date
import kotlin.math.roundToInt

internal data class AgyQuotaSnapshot(val fetchedAt: Instant, val groups: List<Group>) {
    data class Group(val name: String, val buckets: List<Bucket>)
    data class Bucket(val name: String, val window: String, val remaining: Double?, val resetAt: Instant?)

    companion object {
        fun from(value: JSONObject): AgyQuotaSnapshot? {
            val fetched = instant(value.string("fetchedAt")) ?: return null
            val groups = value.arrayAt("groups")
            val parsed = (0 until minOf(groups.length(), 16)).mapNotNull { i ->
                val group = groups.optJSONObject(i) ?: return@mapNotNull null
                val buckets = group.arrayAt("buckets")
                val rows = (0 until minOf(buckets.length(), 16)).mapNotNull bucket@{ j ->
                    val row = buckets.optJSONObject(j) ?: return@bucket null
                    val remaining = (row.opt("remaining") as? Number)?.toDouble()?.takeIf { it in 0.0..1.0 }
                    val reset = instant(row.string("resetAt"))
                    if (remaining == null && reset == null) return@bucket null
                    Bucket(row.string("name"), row.string("window"), remaining, reset)
                }
                Group(group.string("name"), rows).takeIf { rows.isNotEmpty() }
            }
            return AgyQuotaSnapshot(fetched, parsed).takeIf { parsed.isNotEmpty() }
        }

        private fun instant(value: String): Instant? = runCatching { Instant.parse(value) }.getOrNull()
    }
}

internal fun quotaCardOrigin(anchor: Float, extent: Int, size: Int, margin: Int): Int =
    (anchor - size / 2f).roundToInt().coerceIn(margin, (extent - margin - size).coerceAtLeast(margin))

/** A touch-modal overlay in the main viewport, centered at the swipe origin and clamped to the safe area. */
internal class AgyQuotaOverlay(
    context: Context,
    private val anchorX: Float,
    private val anchorY: Float,
    dismiss: () -> Unit,
) : FrameLayout(context) {
    private val margin = Ui.dp(context, 12)
    private val card = ScrollView(context).apply {
        isClickable = true // Never let a tap inside the card dismiss the overlay.
        accessibilityPaneTitle = "AGY 额度"
        background = Ui.rounded(Ui.SURFACE, Ui.dp(context, 20).toFloat(), Ui.BORDER)
        elevation = Ui.dp(context, 8).toFloat()
        clipToOutline = true
    }
    private val content = Ui.column(context).apply {
        val pad = Ui.dp(context, 16)
        setPadding(pad, pad, pad, pad)
    }

    init {
        elevation = Ui.dp(context, 16).toFloat()
        addView(View(context).apply {
            setBackgroundColor(0x34000000)
            contentDescription = "关闭额度卡片"
            setOnClickListener { dismiss() }
        }, LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.MATCH_PARENT))
        card.addView(content)
        addView(card, LayoutParams(LayoutParams.WRAP_CONTENT, LayoutParams.WRAP_CONTENT))
    }

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
        super.onMeasure(widthMeasureSpec, heightMeasureSpec)
        val width = minOf(Ui.dp(context, 330), (measuredWidth - 2 * margin).coerceAtLeast(0))
        val maxHeight = minOf(Ui.dp(context, 470), (measuredHeight - 2 * margin).coerceAtLeast(0))
        card.measure(MeasureSpec.makeMeasureSpec(width, MeasureSpec.EXACTLY), MeasureSpec.makeMeasureSpec(maxHeight, MeasureSpec.AT_MOST))
    }

    override fun onLayout(changed: Boolean, left: Int, top: Int, right: Int, bottom: Int) {
        getChildAt(0).layout(0, 0, width, height)
        val x = quotaCardOrigin(anchorX, width, card.measuredWidth, margin)
        val y = quotaCardOrigin(anchorY, height, card.measuredHeight, margin)
        card.layout(x, y, x + card.measuredWidth, y + card.measuredHeight)
    }

    fun render(snapshot: AgyQuotaSnapshot?, online: Boolean, loading: Boolean, error: Boolean) {
        val previousScroll = card.scrollY
        content.removeAllViews()
        content.addView(Ui.text(context, "AGY 额度", 19f, bold = true).apply { isAccessibilityHeading = true })
        val status = when {
            !online -> if (snapshot == null) "设备未连接，暂无缓存" else "设备未连接 · 显示缓存"
            loading -> if (snapshot == null) "正在读取额度…" else "正在刷新…"
            error -> if (snapshot == null) "暂时无法读取额度，请检查设备上的 AGY 登录和版本" else "刷新失败 · 显示上次额度"
            else -> if (snapshot == null) "正在读取额度…" else "剩余额度"
        }
        text(status, size = 13f, muted = true, top = 4).accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
        if (snapshot != null) {
            snapshot.groups.forEach { group ->
                text(group.name.ifBlank { "Antigravity" }, size = 15f, bold = true, top = 14)
                group.buckets.forEach { bucket ->
                    val name = when (bucket.window) {
                        "5h" -> "5 小时额度"
                        "weekly" -> "每周额度"
                        else -> bucket.name.ifBlank { "额度" }
                    }
                    val percent = bucket.remaining?.let { (it * 100).roundToInt() }
                    text(if (percent != null) "$name · 剩余 $percent%" else "$name · 剩余未知", top = 6)
                    if (percent != null) {
                        content.addView(ProgressBar(context, null, android.R.attr.progressBarStyleHorizontal).apply {
                            max = 100
                            progress = percent
                            progressTintList = ColorStateList.valueOf(Ui.GREEN)
                            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                        }, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, Ui.dp(context, 6)).apply {
                            topMargin = Ui.dp(context, 5)
                        })
                    }
                    bucket.resetAt?.let { text("重置：${format(it)}", size = 12f, muted = true, top = 4) }
                }
            }
            text("上次更新：${format(snapshot.fetchedAt)}", size = 12f, muted = true, top = 14)
        }
        if (previousScroll > 0) card.post { card.scrollTo(0, previousScroll) }
    }

    private fun text(value: String, size: Float = 14f, muted: Boolean = false, bold: Boolean = false, top: Int = 0) =
        Ui.text(context, value, size, if (muted) Ui.MUTED else Ui.TEXT, bold).apply {
            content.addView(this, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                topMargin = Ui.dp(context, top)
            })
        }

    private fun format(value: Instant): String = DateFormat.getDateTimeInstance(DateFormat.SHORT, DateFormat.SHORT)
        .format(Date.from(value))
}
