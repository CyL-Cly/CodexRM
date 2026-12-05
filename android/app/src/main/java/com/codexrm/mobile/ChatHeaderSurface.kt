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
import android.view.View
import android.widget.FrameLayout
import android.widget.LinearLayout

/** Draw the same chat content below the header and, blurred, inside its three pills. */
internal class ChatHeaderSurface(context: Context, private val content: View) : FrameLayout(context) {
    private lateinit var header: LinearLayout
    private val pillPath = Path()
    private val blurRadius = Ui.dp(context, 14).toFloat()
    private val blur = if (Build.VERSION.SDK_INT >= 31) Blur(blurRadius) else null

    init {
        addView(content, LayoutParams(-1, -1))
    }

    fun addHeader(header: LinearLayout) {
        this.header = header
        addView(header, LayoutParams(-1, Ui.dp(context, HEIGHT_DP)))
    }

    override fun drawChild(canvas: Canvas, child: View, drawingTime: Long): Boolean {
        if (child === header && canvas.isHardwareAccelerated && blur != null && width > 0 && child.height > 0) {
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
            sample.drawColor(Ui.BACKGROUND)
            // The wallpaper belongs to the inset-aware parent, so keep its original alignment.
            val root = parent as? View
            if (root != null) {
                val save = sample.save()
                sample.translate(-left.toFloat(), -top.toFloat())
                root.background?.draw(sample)
                sample.restoreToCount(save)
            }
            // Reuse the content child's hardware display list, not a bitmap capture or the header itself.
            super.drawChild(sample, content, drawingTime)
        } finally {
            layer.end()
        }
        pillPath.rewind()
        for (i in 0 until header.childCount) {
            val pill = header.getChildAt(i)
            if (pill.visibility != View.VISIBLE) continue
            val radius = pill.height / 2f
            pillPath.addRoundRect(
                (header.left + pill.left).toFloat(), (header.top + pill.top).toFloat(),
                (header.left + pill.right).toFloat(), (header.top + pill.bottom).toFloat(),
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

        fun pillBackground(context: Context): Drawable {
            val radius = Ui.dp(context, PILL_DP / 2).toFloat()
            val supportsBlur = Build.VERSION.SDK_INT >= 31
            val surface = GradientDrawable(GradientDrawable.Orientation.TOP_BOTTOM, when {
                Ui.dark && supportsBlur -> intArrayOf(0xd326394c.toInt(), 0xd31a2b3a.toInt())
                Ui.dark -> intArrayOf(0xf226394c.toInt(), 0xf21a2b3a.toInt())
                supportsBlur -> intArrayOf(0xe1f8fbff.toInt(), 0xe1e9f1fa.toInt())
                else -> intArrayOf(0xf7f8fbff.toInt(), 0xf7e9f1fa.toInt())
            }).apply {
                cornerRadius = radius
                setStroke(Ui.dp(context, 0.5f).coerceAtLeast(1), if (Ui.dark) 0x289ec2e4 else 0x28658eae)
            }
            return RippleDrawable(ColorStateList.valueOf(if (Ui.dark) 0x24ffffff else 0x1a24587e), surface, null)
        }
    }
}
