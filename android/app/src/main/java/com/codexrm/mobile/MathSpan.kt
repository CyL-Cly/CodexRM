package com.codexrm.mobile

import android.graphics.Canvas
import android.graphics.Paint
import android.graphics.RectF
import io.noties.markwon.core.MarkwonTheme
import io.noties.markwon.image.AsyncDrawable
import io.noties.markwon.image.AsyncDrawableSpan
import io.noties.markwon.utils.SpanUtils
import ru.noties.jlatexmath.JLatexMathDrawable
import kotlin.math.ceil
import kotlin.math.max
import kotlin.math.min

/** Shared layout and horizontal panning for formulas drawn at their natural size. */
internal abstract class MathSpan(theme: MarkwonTheme, drawable: AsyncDrawable) :
    AsyncDrawableSpan(theme, drawable, ALIGN_BASELINE, false), HorizontalOverflow {
    final override val viewport = RectF()
    var offset = 0f
        protected set
    final override val scrollRange: Float get() = (drawable.bounds.width() - viewport.width()).coerceAtLeast(0f)

    final override fun panBy(distance: Float) { offset = (offset + distance).coerceIn(0f, scrollRange) }

    final override fun getSize(paint: Paint, text: CharSequence, start: Int, end: Int, fm: Paint.FontMetricsInt?): Int {
        if (!drawable.hasResult()) return super.getSize(paint, text, start, end, fm)
        val width = drawable.bounds.width()
        val available = contentWidth(text).takeIf { it > 0 } ?: width
        if (fm != null) setFormulaMetrics(paint, fm, available)
        return min(width, available)
    }

    final override fun draw(canvas: Canvas, text: CharSequence, start: Int, end: Int, x: Float, top: Int, y: Int, bottom: Int, paint: Paint) {
        drawable.initWithKnownDimensions(SpanUtils.width(canvas, text), paint.textSize)
        if (drawable.hasResult()) drawFormula(canvas, text, x, y, paint)
        else {
            viewport.setEmpty()
            super.draw(canvas, text, start, end, x, top, y, bottom, paint)
        }
    }

    protected abstract fun setFormulaMetrics(paint: Paint, fm: Paint.FontMetricsInt, available: Int)
    protected abstract fun drawFormula(canvas: Canvas, text: CharSequence, x: Float, y: Int, paint: Paint)

    protected fun drawInViewport(canvas: Canvas) {
        panBy(0f)
        val saved = canvas.save()
        try {
            canvas.clipRect(viewport)
            canvas.translate(viewport.left - offset, viewport.top)
            drawable.draw(canvas)
        } finally {
            canvas.restoreToCount(saved)
        }
    }
}

/** Keep a formula's TeX baseline aligned with surrounding text, including extra line spacing. */
internal class InlineMathSpan(theme: MarkwonTheme, drawable: AsyncDrawable) :
    MathSpan(theme, drawable) {
    override fun setFormulaMetrics(paint: Paint, fm: Paint.FontMetricsInt, available: Int) {
        val height = drawable.bounds.height()
        val baseline = baseline(height)
        val metrics = paint.fontMetricsInt
        fm.ascent = min(metrics.ascent, -ceil(baseline).toInt())
        fm.descent = max(metrics.descent, ceil(height - baseline).toInt())
        fm.top = min(metrics.top, fm.ascent)
        fm.bottom = max(metrics.bottom, fm.descent)
    }

    override fun drawFormula(canvas: Canvas, text: CharSequence, x: Float, y: Int, paint: Paint) {
        val bounds = drawable.bounds
        val hostWidth = contentWidth(text)
        val width = if (hostWidth > 0) min(bounds.width().toFloat(), (hostWidth - x).coerceAtLeast(1f)) else bounds.width().toFloat()
        val formulaTop = y - baseline(bounds.height())
        viewport.set(x, formulaTop, x + width, formulaTop + bounds.height())
        drawInViewport(canvas)
    }

    private fun baseline(height: Int): Float =
        height * ((drawable.result as? JLatexMathDrawable)?.icon()?.baseLine ?: 1f)
}

/** Center a display formula when it fits and pan it at natural size when it overflows. */
internal class ScrollableMathSpan(theme: MarkwonTheme, drawable: AsyncDrawable) :
    MathSpan(theme, drawable) {
    private val indicator = Paint(Paint.ANTI_ALIAS_FLAG)

    fun restoreOffset(value: Float) { offset = value }

    override fun setFormulaMetrics(paint: Paint, fm: Paint.FontMetricsInt, available: Int) {
        fm.ascent = -drawable.bounds.height()
        fm.descent = if (drawable.bounds.width() > available) (paint.textSize * .3f).toInt() else 0
        fm.top = fm.ascent
        fm.bottom = fm.descent
    }

    override fun drawFormula(canvas: Canvas, text: CharSequence, x: Float, y: Int, paint: Paint) {
        val available = (SpanUtils.width(canvas, text) - x).coerceAtLeast(1f)
        val width = min(drawable.bounds.width().toFloat(), available)
        val left = x + (available - width) / 2f
        val height = drawable.bounds.height()
        val extra = if (drawable.bounds.width() > width) paint.textSize * .3f else 0f
        viewport.set(left, y - height.toFloat(), left + width, y + extra)
        drawInViewport(canvas)
        if (scrollRange > 0) {
            val thumbWidth = (width * width / drawable.bounds.width()).coerceAtLeast(paint.textSize)
            val thumbX = viewport.left + (width - thumbWidth) * offset / scrollRange
            indicator.color = Ui.BORDER
            canvas.drawRect(viewport.left, y + extra * .45f, viewport.right, y + extra * .7f, indicator)
            indicator.color = Ui.MUTED
            canvas.drawRoundRect(thumbX, y + extra * .35f, thumbX + thumbWidth, y + extra * .8f, extra, extra, indicator)
        }
    }
}
