package com.codexrm.mobile

import android.annotation.TargetApi
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Canvas
import android.graphics.Path
import android.graphics.RenderEffect
import android.graphics.RenderNode
import android.graphics.Shader
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.os.Build
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.FrameLayout
import android.widget.LinearLayout

/** Draw a shared wallpaper and optional page content, blurred inside the header pills. */
internal class ChatHeaderSurface(
    context: Context,
    private val content: View? = null,
    private val wallpaperHost: View? = null,
) : FrameLayout(context) {
    private lateinit var header: LinearLayout
    private val pillPath = Path()
    private val blurRadius = Ui.dp(context, 14).toFloat()
    private val blur = if (Build.VERSION.SDK_INT >= 31) Blur(blurRadius) else null

    init {
        if (wallpaperHost != null) setWillNotDraw(false)
        content?.let { addView(it, LayoutParams(-1, -1)) }
    }

    override fun onDraw(canvas: Canvas) {
        super.onDraw(canvas)
        if (wallpaperHost != null) drawWallpaper(canvas)
    }

    private fun drawWallpaper(canvas: Canvas) {
        val save = canvas.save()
        canvas.clipRect(0, 0, width, height)
        canvas.drawColor(Ui.BACKGROUND)
        // Both layers use the inset-aware root's wallpaper. For a sliding page, use its
        // layout offset (not translationX) so the wallpaper moves with the page.
        val host = wallpaperHost ?: (parent as? View)
        val wrapper = if (wallpaperHost != null) parent as? View else null
        canvas.translate(-(left + (wrapper?.left ?: 0)).toFloat(), -(top + (wrapper?.top ?: 0)).toFloat())
        host?.background?.draw(canvas)
        canvas.restoreToCount(save)
    }

    fun addHeader(header: LinearLayout) {
        if (::header.isInitialized && this.header !== header) removeView(this.header)
        (header.parent as? ViewGroup)?.removeView(header)
        this.header = header
        addView(header, LayoutParams(-1, Ui.dp(context, HEIGHT_DP), Gravity.TOP))
    }

    override fun drawChild(canvas: Canvas, child: View, drawingTime: Long): Boolean {
        if (::header.isInitialized && child === header && canvas.isHardwareAccelerated && blur != null && width > 0 && child.height > 0) {
            drawBlurredPills(canvas, drawingTime)
        }
        return super.drawChild(canvas, child, drawingTime)
    }

    @TargetApi(31)
    private fun drawBlurredPills(canvas: Canvas, drawingTime: Long) {
        val layer = blur ?: return
        val sampleHeight = minOf(height, header.bottom + (blurRadius * 3).toInt())
        if (sampleHeight <= 0) return
        val sample = layer.begin(width, sampleHeight)
        try {
            drawWallpaper(sample)
            // Reuse the content child's hardware display list, not a bitmap capture or the header itself.
            if (content != null) super.drawChild(sample, content, drawingTime)
        } finally {
            layer.end()
        }
        pillPath.rewind()
        for (i in 0 until header.childCount) {
            val pill = header.getChildAt(i)
            if (pill.visibility != View.VISIBLE || pill.alpha <= 0f) continue
            val radius = pill.height / 2f
            val tx = header.translationX + pill.translationX
            val ty = header.translationY + pill.translationY
            pillPath.addRoundRect(
                header.left + pill.left + tx, header.top + pill.top + ty,
                header.left + pill.right + tx, header.top + pill.bottom + ty,
                radius, radius, Path.Direction.CW,
            )
        }
        val save = canvas.save()
        canvas.clipPath(pillPath)
        layer.draw(canvas)
        canvas.restoreToCount(save)
    }

    @TargetApi(31)
    private class Blur(radius: Float) {
        private val node = RenderNode("chat-header-backdrop").apply {
            setRenderEffect(RenderEffect.createBlurEffect(radius, radius, Shader.TileMode.CLAMP))
        }

        fun begin(width: Int, height: Int): Canvas {
            node.setPosition(0, 0, width, height)
            return node.beginRecording()
        }

        fun end() = node.endRecording()
        fun draw(canvas: Canvas) = canvas.drawRenderNode(node)
    }

    companion object {
        const val HEIGHT_DP = 64
        const val PILL_DP = 48

        fun pillBackground(
            context: Context,
            radiusDp: Int = PILL_DP / 2,
            blurred: Boolean = true,
            selected: Boolean = false,
        ): Drawable {
            val useBlur = blurred && Build.VERSION.SDK_INT >= 31
            val surface = GradientDrawable(GradientDrawable.Orientation.TOP_BOTTOM, when {
                selected && Ui.dark -> intArrayOf(0xf53b5470.toInt(), 0xf5293f57.toInt())
                selected -> intArrayOf(0xffe6f3ff.toInt(), 0xffd5e7f8.toInt())
                Ui.dark && useBlur -> intArrayOf(0xd326394c.toInt(), 0xd31a2b3a.toInt())
                Ui.dark -> intArrayOf(0xf226394c.toInt(), 0xf21a2b3a.toInt())
                useBlur -> intArrayOf(0xe1f8fbff.toInt(), 0xe1e9f1fa.toInt())
                else -> intArrayOf(0xf7f8fbff.toInt(), 0xf7e9f1fa.toInt())
            }).apply {
                cornerRadius = Ui.dp(context, radiusDp).toFloat()
                setStroke(Ui.dp(context, 0.5f).coerceAtLeast(1), when {
                    selected && Ui.dark -> 0x609ec2e4
                    selected -> 0x60658eae
                    Ui.dark -> 0x289ec2e4
                    else -> 0x28658eae
                })
            }
            return RippleDrawable(ColorStateList.valueOf(if (Ui.dark) 0x24ffffff else 0x1a24587e), surface, null)
        }
    }
}
