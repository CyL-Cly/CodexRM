package com.codexrm.mobile

import android.content.Context
import android.graphics.Color
import android.os.Handler
import android.os.Looper
import android.text.SpannableString
import android.text.Spanned
import android.text.style.BackgroundColorSpan
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.BaseAdapter
import android.widget.LinearLayout
import android.widget.ListView
import android.widget.TextView
import androidx.core.widget.doAfterTextChanged
import org.json.JSONObject
import java.util.concurrent.Executors

internal data class ConversationHit(val id: String, val excerpt: String, val offset: Int)

internal fun conversationHit(message: ChatMessage, term: String): ConversationHit? {
    if (term.isBlank()) return null
    val body = if (message.kind == MessageKind.TOOL) message.title + "\n" + message.body else message.displayText
    val index = body.indexOf(term, ignoreCase = true)
    if (index < 0) return null
    val start = (index - 36).coerceAtLeast(0)
    return ConversationHit(message.id, body.substring(start, minOf(body.length, index + term.length + 84)), index - start)
}

/** Contains no views or raw transcript. Only the current process retains the results. */
internal class ConversationSearchState {
    var query = ""
    val hits = ArrayList<ConversationHit>()
    var selectedId = ""
    var first = 0
    var top = 0
    var complete = false
    var remaining: String? = null
    var omitted = false
}

internal class ConversationSearch(
    private val context: Context,
    private val state: ConversationSearchState,
    private val current: () -> Boolean,
    private val messages: () -> List<ChatMessage>,
    private val cursor: () -> String?,
    private val online: () -> Boolean,
    private val older: (String, (JSONObject?) -> Unit) -> Unit,
    private val jump: (String) -> Unit,
) {
    private val handler = Handler(Looper.getMainLooper())
    private val input = Ui.input(context, "搜索消息正文").apply {
        isSingleLine = true
        isSaveEnabled = false
        importantForAutofill = View.IMPORTANT_FOR_AUTOFILL_NO
        imeOptions = imeOptions or android.view.inputmethod.EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING
    }
    private val count = Ui.text(context, "", 12f, Ui.MUTED)
    private val list = ListView(context)
    private lateinit var dialog: MiuixDialog
    private var revision = 0
    private val rows = object : BaseAdapter() {
        override fun getCount() = state.hits.size
        override fun getItem(position: Int) = state.hits[position]
        override fun getItemId(position: Int) = position.toLong()
        override fun getView(position: Int, convertView: View?, parent: ViewGroup): View {
            val hit = getItem(position)
            val excerpt = SpannableString(hit.excerpt)
            excerpt.setSpan(BackgroundColorSpan(0x5575b7ff), hit.offset,
                hit.offset + state.query.trim().length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
            return (convertView as? TextView ?: Ui.text(context, size = 14f).apply {
                val pad = Ui.dp(context, 10)
                setPadding(pad, pad, pad, pad)
            }).apply {
                text = excerpt
                setBackgroundColor(if (hit.id == state.selectedId) Ui.SURFACE_ALT else Color.TRANSPARENT)
            }
        }
    }

    fun show(): MiuixDialog {
        list.adapter = rows
        list.setOnItemClickListener { _, _, position, _ -> select(position) }
        val controls = Ui.column(context, false).apply {
            gravity = Gravity.CENTER_VERTICAL
            addView(count, LinearLayout.LayoutParams(0, -2, 1f))
            addView(Ui.iconButton(context, "left", "上一个匹配项") { cycle(-1) })
            addView(Ui.iconButton(context, "right", "下一个匹配项") { cycle(1) })
        }
        val panel = Ui.column(context).apply {
            val pad = Ui.dp(context, 16)
            setPadding(pad, 0, pad, 0)
            addView(input, LinearLayout.LayoutParams(-1, -2))
            addView(controls, LinearLayout.LayoutParams(-1, -2))
            addView(list, LinearLayout.LayoutParams(-1, Ui.dp(context, 300)))
        }
        input.setText(state.query)
        input.setSelection(input.length())
        dialog = MiuixDialog.Builder(context).setTitle("搜索当前会话").setView(panel)
            .setNegativeButton("关闭", null).show()
        list.setOnScrollListener(object : android.widget.AbsListView.OnScrollListener {
            override fun onScrollStateChanged(view: android.widget.AbsListView?, scrollState: Int) = Unit
            override fun onScroll(view: android.widget.AbsListView?, first: Int, visible: Int, total: Int) {
                if (visible > 0) {
                    state.first = first
                    state.top = list.getChildAt(0)?.top ?: 0
                }
            }
        })
        dialog.setOnDismissListener {
            revision++
            handler.removeCallbacksAndMessages(null)
        }
        input.doAfterTextChanged {
            state.query = it.toString()
            state.selectedId = ""
            state.complete = false
            state.remaining = null
            state.omitted = false
            state.hits.clear()
            state.first = 0
            state.top = 0
            search()
        }
        list.setSelectionFromTop(state.first, state.top)
        search()
        return dialog
    }

    private fun select(index: Int) {
        state.selectedId = state.hits[index].id
        dialog.dismiss()
        jump(state.selectedId)
    }

    private fun cycle(by: Int) {
        val size = state.hits.size
        if (size == 0) return
        val index = state.hits.indexOfFirst { it.id == state.selectedId }
        val target = if (index == -1 && by < 0) size - 1 else (index + by + size) % size
        list.setSelection(target)
        select(target)
    }

    private fun report(detail: String = "") {
        count.text = if (state.query.isBlank()) "" else listOf("${state.hits.size} 条匹配", detail,
            if (state.omitted) "部分大消息未传输" else "").filter(String::isNotEmpty).joinToString(" · ")
        rows.notifyDataSetChanged()
    }

    private fun search() {
        val token = ++revision
        val term = state.query.trim()
        fun valid() = token == revision && dialog.isShowing && current()
        report(if (state.complete) "" else "搜索中…")
        if (term.isEmpty()) return
        handler.postDelayed({
            if (!valid()) return@postDelayed
            val local = messages().asReversed()
            val next = if (online() && cursor() != null) state.remaining ?: cursor() else null
            val seen = HashSet<String>()
            val visited = HashSet<String>()
            fun scan(page: JSONObject?, after: String?) {
                // Process one page at a time without adding every historical message to the chat.
                worker.execute {
                    val found = ArrayList<ConversationHit>()
                    var omitted = false
                    var truncated = false
                    fun accept(message: ChatMessage) {
                        if (message.id.startsWith("omitted-")) omitted = true
                        if (!seen.add(message.id)) return
                        val hit = conversationHit(message, term)
                        if (hit != null) found += hit
                        else if (page == null && message.kind == MessageKind.TOOL && "… 已省略 " in message.body) {
                            // Re-read the raw page if a tool preview lost the beginning of its output.
                            truncated = true
                            seen.remove(message.id)
                        }
                    }
                    if (page == null) local.forEach(::accept)
                    else {
                        val turns = page.arrayAt("data")
                        for (i in 0 until turns.length()) {
                            val turn = turns.optJSONObject(i) ?: continue
                            TurnRenderer.messages(turn, false, fullText = true).asReversed().forEach(::accept)
                        }
                    }
                    handler.post result@{
                        if (!valid()) return@result
                        val resume = if (truncated && state.remaining == null) "" else after
                        if (page == null) {
                            if (resume != null || !online()) {
                                found += state.hits.filter { seen.add(it.id) }
                            }
                            state.hits.clear()
                        }
                        state.hits.addAll(found)
                        if (online()) state.remaining = resume
                        state.omitted = state.omitted || omitted
                        when {
                            !online() -> report("仅本机记录")
                            resume == null || state.complete -> { state.complete = true; report() }
                            !visited.add(resume) -> report("历史分页中断")
                            else -> {
                                report("搜索中…")
                                older(resume) { data ->
                                    if (valid()) {
                                        if (data == null) {
                                            state.remaining = null
                                            report("未能读取全部历史")
                                        } else scan(data, data.string("nextCursor").ifEmpty { null })
                                    }
                                }
                            }
                        }
                    }
                }
            }
            scan(null, next)
        }, 180L)
    }

    companion object {
        private val worker = Executors.newSingleThreadExecutor()
    }
}
