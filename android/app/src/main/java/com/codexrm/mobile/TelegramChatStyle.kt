package com.codexrm.mobile

import android.content.Context
import android.graphics.Canvas
import android.graphics.ColorFilter
import android.graphics.Paint
import android.graphics.Path
import android.graphics.PixelFormat
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable

internal object TelegramChatStyle {
    val wallpaperBase get() = if (Ui.dark) 0xff101a27.toInt() else 0xffe8f1f7.toInt()
    val accent get() = if (Ui.dark) 0xff1588c8.toInt() else 0xff126da5.toInt()
    val composer get() = if (Ui.dark) 0xff172637.toInt() else 0xfff6fbff.toInt()
    val inline get() = if (Ui.dark) 0xff293d52.toInt() else 0xffd9eaf6.toInt()
    val incomingMeta get() = if (Ui.dark) 0xffabc2d7.toInt() else 0xff4c6277.toInt()
    val outgoingMeta get() = if (Ui.dark) 0xffdce3ff.toInt() else 0xff3c4d81.toInt()

    fun bubble(context: Context, outgoing: Boolean, opacity: Int): GradientDrawable {
        val fill = if (outgoing) {
            if (Ui.dark) 0xff3f4085.toInt() else 0xffd9e1ff.toInt()
        } else {
            if (Ui.dark) 0xff233445.toInt() else 0xffedf5fb.toInt()
        }
        val large = Ui.dp(context, 16).toFloat()
        val small = Ui.dp(context, 4).toFloat()
        val rightTail = outgoing != (context.resources.configuration.layoutDirection == android.view.View.LAYOUT_DIRECTION_RTL)
        val bottomLeft = if (rightTail) large else small
        val bottomRight = if (rightTail) small else large
        return GradientDrawable().apply {
            setColor(appearanceOpacity(fill, opacity))
            cornerRadii = floatArrayOf(large, large, large, large, bottomRight, bottomRight, bottomLeft, bottomLeft)
        }
    }
}

/** Small original chat motifs; custom wallpaper choices continue to replace this default. */
internal class ChatWallpaper(private val density: Float, dark: Boolean) : Drawable() {
    private val fill = TelegramChatStyle.wallpaperBase
    private val line = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        color = if (dark) 0x22739cc2 else 0x227299b8
        style = Paint.Style.STROKE
        strokeWidth = 1.15f
        strokeCap = Paint.Cap.ROUND
        strokeJoin = Paint.Join.ROUND
    }
    private val plane = Path().apply {
        moveTo(-11f, 2f); lineTo(12f, -10f); lineTo(6f, 12f); lineTo(0f, 5f); close()
        moveTo(0f, 5f); lineTo(12f, -10f)
    }
    private val chat = Path().apply {
        moveTo(-10f, -7f); quadTo(-14f, -7f, -14f, -2f); lineTo(-14f, 3f)
        quadTo(-14f, 7f, -10f, 7f); lineTo(-8f, 7f); lineTo(-10f, 11f); lineTo(-3f, 7f)
        lineTo(9f, 7f); quadTo(13f, 7f, 13f, 3f); lineTo(13f, -3f)
        quadTo(13f, -7f, 9f, -7f); close()
        moveTo(-7f, 0f); lineTo(5f, 0f)
    }
    override fun draw(canvas: Canvas) {
        val save = canvas.save()
        canvas.clipRect(bounds)
        canvas.drawColor(fill)
        canvas.translate(bounds.left.toFloat(), bounds.top.toFloat())
        canvas.scale(density, density)
        val clip = canvas.clipBounds
        val step = 122
        for (y in (clip.top / step * step)..clip.bottom step step) {
            for (x in (clip.left / step * step)..clip.right step step) {
                canvas.save()
                canvas.translate(x.toFloat(), y.toFloat())
                canvas.translate(29f, 26f)
                canvas.rotate(-12f)
                canvas.drawPath(chat, line)
                canvas.restore()
                canvas.save()
                canvas.translate(x + 90f, y + 91f)
                canvas.rotate(14f)
                canvas.drawPath(plane, line)
                canvas.restore()
                canvas.drawLine(x + 83f, y + 27f, x + 93f, y + 27f, line)
                canvas.drawLine(x + 88f, y + 22f, x + 88f, y + 32f, line)
                canvas.drawCircle(x + 32f, y + 85f, 3f, line)
            }
        }
        canvas.restoreToCount(save)
    }
    override fun setAlpha(alpha: Int) = Unit
    override fun setColorFilter(colorFilter: ColorFilter?) = Unit
    @Deprecated("Deprecated in Android") override fun getOpacity() = PixelFormat.OPAQUE
}
