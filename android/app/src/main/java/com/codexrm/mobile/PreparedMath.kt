package com.codexrm.mobile

import android.content.Context
import android.graphics.Canvas
import android.graphics.ColorFilter
import android.graphics.PixelFormat
import android.graphics.Rect
import android.graphics.drawable.Drawable
import android.util.LruCache
import android.util.TypedValue
import io.noties.markwon.AbstractMarkwonPlugin
import io.noties.markwon.MarkwonVisitor
import io.noties.markwon.ext.latex.JLatexMathBlock
import io.noties.markwon.ext.latex.JLatexMathNode
import io.noties.markwon.image.AsyncDrawable
import io.noties.markwon.image.AsyncDrawableLoader
import io.noties.markwon.image.ImageSizeResolver
import org.scilab.forge.jlatexmath.TeXIcon
import ru.noties.jlatexmath.JLatexMathDrawable
import ru.noties.jlatexmath.awt.AndroidGraphics2D

/** Give TextView the final formula size before its first layout. */
internal class PreparedMath(context: Context) : AbstractMarkwonPlugin() {
    private val textSize = TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_SP, 14f, context.resources.displayMetrics)
    private data class Compiled(val icon: TeXIcon?)
    // A Markdown renderer belongs to one thread and palette. Cache typesetting,
    // not the drawable bounds, callbacks or scroll position owned by a TextView.
    private val formulas = LruCache<String, Compiled>(48)
    private val naturalSize = object : ImageSizeResolver() {
        override fun resolveImageSize(drawable: AsyncDrawable) = Rect(drawable.result!!.bounds)
    }

    override fun configureVisitor(builder: MarkwonVisitor.Builder) {
        builder.on(JLatexMathBlock::class.java) { visitor, node ->
            visitor.blockStart(node)
            append(visitor, node.latex(), block = true)
            visitor.blockEnd(node)
        }
        builder.on(JLatexMathNode::class.java) { visitor, node ->
            append(visitor, node.latex(), block = false)
        }
    }

    private fun append(visitor: MarkwonVisitor, latex: String, block: Boolean) {
        val start = visitor.length()
        visitor.builder().append(latex.replace('\n', ' ').trim())
        val compiled = formulas.get(latex) ?: Compiled(compile(latex)).also {
            if (latex.length <= 4096) formulas.put(latex, it)
        }
        val result = TypesetMathDrawable(compiled.icon ?: return)
        val drawable = AsyncDrawable(latex, AsyncDrawableLoader.noOp(), naturalSize, null)
        drawable.setResult(result)
        val theme = visitor.configuration().theme()
        visitor.setSpans(start, if (block) ScrollableMathSpan(theme, drawable) else InlineMathSpan(theme, drawable))
    }

    private fun compile(latex: String): TeXIcon? = try {
        // The TeX engine shares parser data between instances.
        synchronized(texLock) {
            JLatexMathDrawable.builder(verticalDelimiter.replace(latex) { command ->
                if (command.value.endsWith("Vert")) "\\Vert" else "\\vert"
            }).textSize(textSize).color(Ui.TEXT).build().icon()
        }
    } catch (_: RuntimeException) {
        // Leave malformed TeX readable as text.
        null
    }

    private companion object {
        val texLock = Any()
        val verticalDelimiter = Regex("\\\\[lr](?:vert|Vert)(?![a-zA-Z])")
    }
}

/** The compiled icon is shared; Markwon is given independent drawables at the natural size. */
internal class TypesetMathDrawable(val icon: TeXIcon) : Drawable() {
    private val graphics = AndroidGraphics2D()
    private val width = icon.iconWidth.coerceAtLeast(1)
    private val height = icon.iconHeight.coerceAtLeast(1)
    val baseline = icon.baseLine

    init { setBounds(0, 0, width, height) }

    override fun draw(canvas: Canvas) {
        val saved = canvas.save()
        try {
            canvas.translate(bounds.left.toFloat(), bounds.top.toFloat())
            graphics.setCanvas(canvas)
            icon.paintIcon(null, graphics, 0, 0)
        } finally {
            graphics.setCanvas(null)
            canvas.restoreToCount(saved)
        }
    }

    override fun getIntrinsicWidth() = width
    override fun getIntrinsicHeight() = height
    override fun setAlpha(alpha: Int) = Unit
    override fun setColorFilter(colorFilter: ColorFilter?) = Unit
    @Deprecated("Deprecated in Android")
    override fun getOpacity() = PixelFormat.TRANSLUCENT
}
