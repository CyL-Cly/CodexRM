package com.codexrm.mobile

import android.content.Context
import android.graphics.Color
import android.graphics.Typeface
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.text.Spanned
import android.text.SpannedString
import android.widget.ListView
import java.util.concurrent.Executors
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.BaseAdapter
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.ImageView

internal class MessageAdapter(
    private val context: Context,
    private val images: MessageImageLoader,
    private val fileSize: (ArtifactCard, (Long?) -> Unit) -> Unit = { _, done -> done(null) },
    private val download: (ArtifactCard) -> Unit = {},
    private val isDownloaded: (ArtifactCard) -> Boolean = { false },
    private val answerQuestions: (ChatMessage) -> Unit = {},
    private val answerState: (ChatMessage) -> String? = { null },
    private val speak: ((ChatMessage) -> Unit)? = null,
    private val loadVisualization: VisualizationLoader = { _, done -> done(null, "无法加载可视化预览") },
    private val onReplyButton: (ReplyButton) -> Unit = {},
    private val onPendingMessage: (String) -> Unit = {},
) : BaseAdapter() {
    private val messages = ArrayList<ChatMessage>()
    private var pendingRows = emptyList<ChatMessage>()
    private val displayRows = ArrayList<MessageDisplayRow>()
    private val expanded = HashSet<String>()
    // Any member can keep a group open while streaming or paging changes its boundaries.
    private val expandedGroupMessageIds = HashSet<String>()
    private val failedImageMessages = HashSet<String>()
    private val failedMarkdownImageMessages = HashSet<String>()
    private fun markdownRenderer() = lazy {
        Markdown(context, images, onImageFailed = { failedMarkdownImageMessages.add(it) }, download = download)
    }
    private var markdown = markdownRenderer()
    private var streamMarkdown = markdownRenderer()
    private val handler = Handler(Looper.getMainLooper())
    private data class RenderRequest(val text: String, val streaming: Boolean)
    private class StreamRow(val message: ChatMessage) {
        var requested: RenderRequest? = null
        var submitted: RenderRequest? = null
        var nextStreamRenderAt = 0L
        var displayed: Spanned = SpannedString("")
    }
    private val streamRows = LinkedHashMap<String, StreamRow>()
    private var rendering = false
    private val renderTick = Runnable { renderNext() }
    var onStreamRendered: (String) -> Unit = {}
    var showReplyButtons = false
        set(value) {
            if (field == value) return
            field = value
            notifyDataSetChanged()
        }

    // Keep the last prepared frame visible and coalesce incoming tokens, without
    // delaying the first frame or a completed reply for the streaming interval.
    fun prepareReply(message: ChatMessage, streaming: Boolean, previous: CharSequence? = message.rendered) {
        val row = streamRows[message.id]?.takeIf { it.message === message } ?: StreamRow(message).also {
            it.displayed = previous as? Spanned ?: it.displayed
            streamRows[message.id] = it
        }
        message.replyStreaming = streaming
        row.requested = RenderRequest(message.presentation().text, streaming)
        renderNext()
    }

    private fun renderNext() {
        if (rendering) return
        handler.removeCallbacks(renderTick)
        val pending = streamRows.values.filter { it.requested != it.submitted }
        val row = pending.firstOrNull { it.requested?.streaming == false }
            ?: pending.minByOrNull { it.nextStreamRenderAt } ?: return
        val request = row.requested ?: return
        if (request.streaming && row.nextStreamRenderAt > SystemClock.uptimeMillis()) {
            handler.postAtTime(renderTick, row.nextStreamRenderAt)
            return
        }
        row.submitted = request
        rendering = true
        val renderer = streamMarkdown
        renderWorker.execute {
            val result = try {
                renderer.value.render(request.text, row.message.id, request.streaming, assistant = row.message.kind == MessageKind.ASSISTANT)
            } catch (_: RuntimeException) {
                SpannedString(request.text)
            }
            handler.post {
                rendering = false
                val latest = row.requested
                if (streamRows[row.message.id] === row && latest != null &&
                    (latest == request || (request.streaming && latest.streaming && latest.text.startsWith(request.text)))) {
                    row.nextStreamRenderAt = SystemClock.uptimeMillis() + STREAM_RENDER_INTERVAL_MS
                    row.displayed = result
                    if (!request.streaming && row.requested == request) {
                        row.message.rendered = result
                        streamRows.remove(row.message.id)
                    }
                    row.message.dirty = true
                    onStreamRendered(row.message.id)
                }
                renderNext()
            }
        }
    }

    // The frame is fully prepared. Rebind only the attached reply, without a
    // dataset notification that would make ListView lay out the transcript anew.
    fun refreshReply(list: ChatListView, id: String) {
        if (list.adapter !== this) return
        val position = positionOf(id)
        if (position < list.firstVisiblePosition || position > list.lastVisiblePosition) return
        val child = list.getChildAt(position - list.firstVisiblePosition) ?: return
        val message = displayRows.getOrNull(position)?.message ?: return
        if ((child.tag as? Holder)?.boundMessage !== message) return
        val atEnd = list.readingPosition() == ChatListView.ReadingPosition(null)
        getView(position, child, list)
        if (atEnd) list.restoreReadingPosition(ChatListView.ReadingPosition(null))
    }

    fun refreshRows(list: ListView, ids: Set<String>) {
        if (ids.isEmpty()) return
        val first = list.firstVisiblePosition
        val last = list.getChildAt(list.childCount - 1) ?: return
        val visible = (0 until list.childCount).filter { offset ->
            val row = displayRows.getOrNull(first + offset) ?: return@filter false
            val candidates = if (row.groupHeader && row.groupExpanded) row.group!!.messages else listOf(row.message)
            candidates.any { it.id in ids && it.dirty }
        }
        if (visible.isEmpty()) return
        if (list.lastVisiblePosition == count - 1 && last.bottom <= list.height - list.paddingBottom) {
            // Let ListView follow the bottom only if it was already in view.
            notifyDataSetChanged()
        } else {
            for (offset in visible) {
                val child = list.getChildAt(offset)
                val holder = child.tag as? Holder ?: continue
                if (holder.boundMessage === displayRows[first + offset].message) getView(first + offset, child, list)
            }
        }
    }

    var showFileCards = false
        set(value) {
            if (field == value) return
            field = value
            refreshFileCards()
        }

    var showUnlinkedFileCards = false
        set(value) {
            if (field == value) return
            field = value
            refreshFileCards()
        }

    fun refreshTheme() {
        markdown = markdownRenderer()
        streamMarkdown = markdownRenderer()
        messages.forEach { it.rendered = null; it.dirty = true }
        // In-flight results belong to the old palette; keep the visible frame until the new one is ready.
        streamRows.replaceAll { _, row -> StreamRow(row.message).apply {
            requested = row.requested
            displayed = row.displayed
        } }
        renderNext()
    }

    fun refreshFileCards() {
        messages.filter { it.files.isNotEmpty() }.forEach { it.dirty = true }
        notifyDataSetChanged()
    }

    fun refreshFailedImages() {
        if (failedImageMessages.isEmpty() && failedMarkdownImageMessages.isEmpty()) return
        val imageIds = failedImageMessages.toSet()
        val markdownIds = failedMarkdownImageMessages.toSet()
        failedImageMessages.clear()
        failedMarkdownImageMessages.clear()
        var changed = false
        var rerenderStream = false
        for (message in messages) {
            if (message.id in markdownIds) {
                message.rendered = null
                message.dirty = true
                streamRows[message.id]?.let {
                    it.submitted = null
                    rerenderStream = true
                }
                changed = true
            } else if (message.id in imageIds) {
                message.dirty = true
                changed = true
            }
        }
        if (rerenderStream) renderNext()
        if (changed) notifyDataSetChanged()
    }

    private fun rebuildDisplayRows() {
        val rows = MessageDisplayGrouping.rows(messages, expandedGroupMessageIds)
        displayRows.clear()
        displayRows.addAll(rows)
        // A send can be shown as an optimistic row, then as a server echo before its RPC returns.
        // Resolve both against the outbox when building the list, so neither transition draws a second bubble.
        if (pendingRows.isNotEmpty()) {
            val transcriptIds = messages.mapTo(HashSet()) { it.id }
            val echoedIds = messages.mapNotNullTo(HashSet()) { it.outboxEchoId }
            pendingRows.filterNot { it.id in transcriptIds || it.delivery == Delivery.SENDING && it.id in echoedIds }
                .forEach { displayRows.add(MessageDisplayRow(it)) }
        }
    }

    private fun changed() {
        rebuildDisplayRows()
        notifyDataSetChanged()
    }

    fun replace(values: List<ChatMessage>) {
        failedImageMessages.clear()
        failedMarkdownImageMessages.clear()
        values.forEach { it.dirty = true; it.rendered = null }
        setMessages(values)
    }

    fun replaceSnapshot(values: List<ChatMessage>, list: ChatListView) {
        if (messages.size == values.size && messages.indices.all { messages[it] === values[it] }) return
        val readingPosition = list.readingPosition()
        setMessages(values)
        list.restoreReadingPosition(readingPosition)
    }

    private fun setMessages(values: List<ChatMessage>) {
        val retained = values.associateBy { it.id }
        streamRows.values.removeAll { retained[it.message.id] !== it.message }
        messages.clear()
        messages.addAll(values)
        changed()
    }
    fun add(message: ChatMessage) { messages += message; changed() }
    fun replaceMessage(id: String, message: ChatMessage) {
        failedImageMessages.remove(id)
        failedMarkdownImageMessages.remove(id)
        streamRows.remove(id)
        messages.replaceMessage(id, message)
        changed()
    }
    fun prepend(values: List<ChatMessage>) {
        // Preserve an open standalone tool when the older page groups it with other tools.
        val first = displayRows.firstOrNull()
        if (values.lastOrNull()?.kind == MessageKind.TOOL && first?.message?.kind == MessageKind.TOOL &&
            first.group == null && first.message.id in expanded
        ) {
            expandedGroupMessageIds += first.message.id
        }
        messages.addAll(0, values)
        changed()
    }
    fun remove(id: String) {
        val index = messages.indexOfFirst { it.id == id }
        if (index >= 0) {
            failedImageMessages.remove(id)
            failedMarkdownImageMessages.remove(id)
            streamRows.remove(id)
            messages.removeAt(index)
            changed()
        }
    }
    fun setPendingRows(rows: List<ChatMessage>) {
        if (rows == pendingRows) return
        pendingRows = rows
        changed()
    }
    fun clear() {
        handler.removeCallbacks(renderTick)
        failedImageMessages.clear()
        failedMarkdownImageMessages.clear()
        streamRows.clear()
        messages.clear()
        pendingRows = emptyList()
        changed()
    }
    fun message(id: String): ChatMessage? = messages.firstOrNull { it.id == id }
    fun snapshot(): List<ChatMessage> = ArrayList(messages)
    override fun getCount(): Int = displayRows.size
    override fun getItem(position: Int): ChatMessage = displayRows[position].message
    fun getItemOrNull(position: Int): ChatMessage? = displayRows.getOrNull(position)?.message
    override fun getItemId(position: Int): Long = position.toLong()

    fun messageBody(row: View): TextView? = (row.tag as? Holder)?.body
    fun boundMessage(row: View): ChatMessage? = (row.tag as? Holder)?.boundMessage
    fun boundGroupHeader(row: View): Boolean = (row.tag as? Holder)?.boundRow?.groupHeader == true
    fun positionOf(id: String, groupHeader: Boolean? = null): Int =
        MessageDisplayGrouping.positionOf(displayRows, id, groupHeader)
    fun reveal(id: String) {
        val group = MessageDisplayGrouping.groupContaining(messages, id)
        if (group != null) {
            if (!group.isExpanded(expandedGroupMessageIds)) {
                expandedGroupMessageIds += id
                group.latest.dirty = true
                rebuildDisplayRows()
            }
        } else if (expanded.add(id)) {
            message(id)?.dirty = true
        }
    }

    private fun toggleGroup(group: ToolOperationGroup) {
        if (group.isExpanded(expandedGroupMessageIds)) {
            expandedGroupMessageIds.removeAll(group.messages.map { it.id }.toSet())
        } else {
            expandedGroupMessageIds += group.latest.id
        }
        group.latest.dirty = true
        changed()
    }

    private class Holder(
        val root: LinearLayout,
        val content: LinearLayout,
        val header: LinearLayout,
        val iconFrame: FrameLayout,
        val title: TextView,
        val status: TextView,
        val body: MathTextView,
        val receipt: TextView,
        val replyButtons: LinearLayout,
        val copy: TextView,
        val read: TextView,
        val answer: MiuixButtonView,
        val images: LinearLayout,
        val files: LinearLayout,
        val previews: MessagePreviews,
        var answerStatus: String? = null,
        var boundBubbleOpacity: Int = -1,
        var boundShowReplyButtons: Boolean = false,
        var boundMessage: ChatMessage? = null,
        var boundRow: MessageDisplayRow? = null,
    )

    var bubbleOpacity: Int = 100
        set(value) {
            if (field == value) return
            field = value
            notifyDataSetChanged()
        }

    override fun getView(position: Int, convertView: View?, parent: ViewGroup): View {
        val holder = convertView?.tag as? Holder ?: createHolder()
        val row = displayRows[position]
        val message = row.message
        val groupHeader = row.groupHeader
        val groupContent = row.groupContent
        val answerStatus = if (groupHeader || message.questions.isEmpty()) null else answerState(message)
        if (holder.boundRow == row && holder.boundMessage === message && !message.dirty &&
            holder.answerStatus == answerStatus && holder.boundBubbleOpacity == bubbleOpacity &&
            (message.kind != MessageKind.ASSISTANT || holder.boundShowReplyButtons == showReplyButtons)
        ) return holder.root
        holder.answerStatus = answerStatus
        holder.boundBubbleOpacity = bubbleOpacity
        holder.boundShowReplyButtons = showReplyButtons
        val sameMessage = holder.boundMessage === message && holder.boundRow?.groupHeader == groupHeader
        val prepared = streamRows[message.id]?.displayed
        if (!sameMessage) holder.previews.clear()
        holder.boundMessage = message
        holder.boundRow = row
        // An expanded header and its latest content share a message. Let the content clear dirty.
        if (!groupHeader || !row.groupExpanded) message.dirty = false
        val collapsible = message.kind == MessageKind.TOOL
        val open = when {
            groupHeader -> row.groupExpanded
            groupContent -> true
            else -> expanded.contains(message.id)
        }
        val arrowTitle = if (groupHeader) message.title.ifEmpty { "操作" } else message.title
        holder.title.text = if (collapsible && !groupContent) "${if (open) "⌄" else "›"}  $arrowTitle" else message.title
        holder.header.visibility = if (message.title.isEmpty() && !groupHeader) View.GONE else View.VISIBLE
        holder.header.isFocusable = collapsible && !groupContent
        if (collapsible) {
            Ui.padChatCard(holder.header)
            holder.header.minimumHeight = 0
        } else {
            holder.header.setPadding(Ui.dp(context, 2), Ui.dp(context, 6), Ui.dp(context, 2), Ui.dp(context, 6))
            holder.header.minimumHeight = Ui.dp(context, 48)
        }
        holder.title.typeface = Typeface.create("sans", if (collapsible) Typeface.NORMAL else Typeface.BOLD)
        holder.title.setPaddingRelative(if (collapsible) 0 else Ui.dp(context, 8), 0, Ui.dp(context, 8), 0)
        holder.iconFrame.visibility = if (message.kind == MessageKind.ASSISTANT) View.VISIBLE else View.GONE
        val status = if (groupHeader) {
            listOf(message.status, "${row.group!!.messages.size} 条操作").filter(String::isNotBlank).joinToString(" · ")
        } else message.status
        holder.status.text = status
        holder.status.visibility = if (status.isEmpty()) View.GONE else View.VISIBLE
        if (!open && message.title == "思考过程" && message.body.isNotBlank()) {
            holder.status.text = listOf(status, message.body.lineSequence().firstOrNull { it.isNotBlank() }.orEmpty().take(72))
                .filter(String::isNotBlank).joinToString(" · ")
            holder.status.visibility = View.VISIBLE
        }
        holder.body.visibility = if (groupHeader || (collapsible && !open) || (prepared ?: message.body).isEmpty()) View.GONE else View.VISIBLE
        val user = message.kind == MessageKind.USER
        val assistant = message.kind == MessageKind.ASSISTANT
        val presentation = message.presentation()
        val replyRows = if (showReplyButtons) presentation.rows else emptyList()
        holder.images.removeAllViews()
        holder.images.visibility = if (groupHeader || message.images.isEmpty()) View.GONE else View.VISIBLE
        val mediaInset = Ui.dp(context, if (collapsible) 14 else 0)
        holder.images.setPadding(mediaInset, 0, mediaInset, 0)
        if (holder.images.visibility == View.VISIBLE) for (source in message.images) {
            val image = source.copy(messageId = message.id)
            val alignment = if (user) Gravity.RIGHT else Gravity.LEFT
            val media = Ui.column(context).apply { gravity = alignment }
            val preview = ImageView(context).apply {
                scaleType = ImageView.ScaleType.FIT_CENTER
                adjustViewBounds = true
                maxWidth = Ui.dp(context, 320)
                maxHeight = Ui.dp(context, 320)
                contentDescription = image.name
                visibility = View.GONE
            }
            val status = Ui.text(context, size = 12f, color = Ui.MUTED).apply {
                setPadding(0, Ui.dp(context, 6), 0, Ui.dp(context, 6))
            }
            media.addView(preview, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            media.addView(status, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
            holder.images.addView(media, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                gravity = alignment
                topMargin = Ui.dp(context, 6)
            })
            fun load() {
                status.text = "${image.name} · 正在加载…"
                media.setOnClickListener(null)
                images.load(image) { result ->
                    if (holder.boundMessage !== message || media.parent !== holder.images) return@load
                    result.fold(onSuccess = { bitmap ->
                        preview.setImageBitmap(bitmap)
                        preview.visibility = View.VISIBLE
                        status.visibility = View.GONE
                        preview.setOnClickListener { showImagePreview(context, images, image, bitmap) }
                    }, onFailure = { error ->
                        failedImageMessages.add(message.id)
                        status.text = "${image.name} · ${error.message.orEmpty()} · 点击重试"
                        media.setOnClickListener { load() }
                    })
                }
            }
            load()
        }
        holder.files.removeAllViews()
        val fileCards = if (groupHeader) emptyList() else message.files.mapNotNull { file ->
            val saved = isDownloaded(file)
            if (saved || (if (file.linked) showFileCards else showUnlinkedFileCards)) file to saved else null
        }
        holder.files.visibility = if (fileCards.isEmpty()) View.GONE else View.VISIBLE
        for ((file, saved) in fileCards) {
            val card = Ui.column(context, false).apply {
                if (file.linked && !saved) visibility = View.GONE
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = Ui.dp(context, 58)
                setPadding(Ui.dp(context, 10), Ui.dp(context, 7), Ui.dp(context, 10), Ui.dp(context, 7))
                background = Ui.ripple(Ui.SURFACE_ALT, Ui.dp(context, 8).toFloat())
                setOnClickListener { download(file) }
                contentDescription = if (saved) "打开 ${file.name}" else "下载 ${file.name}"
            }
            card.addView(IconView(context, "file", Ui.TEXT), LinearLayout.LayoutParams(Ui.dp(context, 26), Ui.dp(context, 26)))
            val labels = Ui.column(context).apply { setPadding(Ui.dp(context, 9), 0, Ui.dp(context, 6), 0) }
            val name = Ui.text(context, file.name, 14f, Ui.TEXT, bold = true).apply {
                maxLines = 1; ellipsize = android.text.TextUtils.TruncateAt.MIDDLE
            }
            val detail = Ui.text(context, if (saved) "${file.type} · 已下载" else "${file.type} · ${file.change}", 12f, Ui.MUTED)
            labels.addView(name); labels.addView(detail)
            card.addView(labels, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            card.addView(IconView(context, if (saved) "arrow" else "update", Ui.MUTED), LinearLayout.LayoutParams(Ui.dp(context, 20), Ui.dp(context, 20)))
            holder.files.addView(card, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                setMargins(Ui.dp(context, 8), Ui.dp(context, 2), Ui.dp(context, 8), Ui.dp(context, 7))
            })
            if (!saved) fileSize(file) { size ->
                if (size != null && card.parent === holder.files) {
                    detail.text = "${file.type} · ${AttachmentStore.sizeLabel(size)} · ${file.change}"
                    card.visibility = View.VISIBLE
                }
            }
        }
        holder.body.setTextColor(if (message.kind == MessageKind.ERROR) Ui.DANGER else if (message.kind == MessageKind.TOOL) Ui.MUTED else Ui.TEXT)
        holder.root.gravity = if (user) Gravity.END else Gravity.START
        holder.content.gravity = holder.root.gravity
        holder.content.layoutParams = LinearLayout.LayoutParams(if (collapsible || replyRows.isNotEmpty()) -1 else -2, -2).apply {
            if (replyRows.isNotEmpty()) marginEnd = Ui.dp(context, 20)
        }
        holder.content.background = when {
            collapsible -> Ui.chatCardBackground(context, bubbleOpacity)
            user || assistant -> TelegramChatStyle.bubble(context, user, bubbleOpacity)
            else -> null
        }
        holder.content.setPadding(0, if (assistant) Ui.dp(context, 7) else 0, 0, 0)
        holder.body.wrapWidthPercent = if (user) 80 else 100
        bindMessageReceipt(holder.receipt, message)
        bindReplyButtons(holder.replyButtons, replyRows)
        val rowGutter = Ui.dp(context, Ui.CHAT_GUTTER) -
            if (collapsible) Ui.dp(context, Ui.CHAT_LIST_GUTTER) else 0
        val rowTop = Ui.dp(context, if (collapsible && !groupContent) 0 else 4)
        holder.root.setPadding(rowGutter, rowTop, rowGutter, Ui.dp(context, if (collapsible) 0 else 4))
        val padding = Ui.dp(context, when {
            user || assistant -> 12
            collapsible -> Ui.CHAT_CARD_HORIZONTAL_PADDING
            else -> 2
        })
        val bodyTop = Ui.dp(context, when {
            assistant -> 4
            collapsible && holder.header.visibility == View.VISIBLE -> 0
            else -> Ui.CHAT_CARD_VERTICAL_PADDING
        })
        val bodyBottom = if (collapsible) Ui.dp(context, Ui.CHAT_CARD_VERTICAL_PADDING) else
            if (holder.receipt.visibility == View.VISIBLE) Ui.dp(context, 2) else padding
        holder.body.setPadding(padding, bodyTop, padding, bodyBottom)
        holder.body.textSize = if (collapsible) 12f else 15f
        holder.body.setLineSpacing(0f, if (collapsible) 1.35f else 1.23f)
        holder.body.typeface = if (collapsible) android.graphics.Typeface.MONOSPACE else android.graphics.Typeface.create("sans", android.graphics.Typeface.NORMAL)
        val hasUserMarkdownImage = if (!groupHeader && (!collapsible || open)) {
            markdown.value.bind(holder.body, message, prepared, preserveMathScroll = sameMessage)
        } else {
            markdown.value.clear(holder.body)
            false
        }
        if (hasUserMarkdownImage) holder.body.setPadding(0, holder.body.paddingTop, 0, holder.body.paddingBottom)
        holder.body.background = when (message.kind) {
            MessageKind.ERROR -> Ui.rounded(
                appearanceOpacity(0x08ed9c96, bubbleOpacity), Ui.dp(context, 9).toFloat(), appearanceOpacity(0x30ed9c96, bubbleOpacity),
            )
            else -> null
        }
        (holder.body.layoutParams as LinearLayout.LayoutParams).gravity = holder.root.gravity
        holder.copy.visibility = if (assistant && presentation.text.isNotEmpty() && replyRows.isEmpty()) View.VISIBLE else View.GONE
        holder.read.visibility = if (speak != null && holder.copy.visibility == View.VISIBLE) View.VISIBLE else View.GONE
        holder.read.setOnClickListener { speak?.invoke(message) }
        holder.copy.setOnClickListener {
            val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as android.content.ClipboardManager
            clipboard.setPrimaryClip(android.content.ClipData.newPlainText("CodexRM", presentation.text))
            android.widget.Toast.makeText(context, "回复已复制", android.widget.Toast.LENGTH_SHORT).show()
        }
        holder.answer.visibility = if (groupHeader || message.questions.isEmpty()) View.GONE else View.VISIBLE
        holder.answer.text = answerStatus ?: "回答问题"
        holder.answer.isEnabled = answerStatus == null
        holder.answer.setOnClickListener { answerQuestions(message) }
        holder.header.setOnClickListener(null)
        holder.header.isClickable = collapsible && !groupContent
        holder.header.contentDescription = if (collapsible && !groupContent) {
            (if (open) "收起 " else "展开 ") + arrowTitle
        } else null
        if (groupHeader) holder.header.setOnClickListener { toggleGroup(row.group!!) }
        else if (collapsible && !groupContent) holder.header.setOnClickListener {
            if (!expanded.add(message.id)) expanded.remove(message.id)
            message.dirty = true
            notifyDataSetChanged()
        }
        return holder.root
    }

    private fun bindMessageReceipt(view: TextView, message: ChatMessage) = with(view) {
        val user = message.kind == MessageKind.USER
        val time = if (message.sentAt > 0 && (user || message.kind == MessageKind.ASSISTANT)) {
            android.text.format.DateFormat.getTimeFormat(context).format(java.util.Date(message.sentAt))
        } else ""
        val status = if (!user) "" else when (message.delivery) {
            Delivery.RECEIVED -> "已送达"
            Delivery.QUEUED -> "等待发送 · 点击取消"
            Delivery.SENDING -> "发送中"
            Delivery.UNKNOWN -> "发送状态未确认"
            Delivery.REJECTED -> "未发送 · 点击处理"
        }
        val symbol = if (user && message.delivery == Delivery.RECEIVED) "✓" else status
        text = listOf(time, symbol).filter(String::isNotEmpty).joinToString("  ")
        contentDescription = listOf(time, status).filter(String::isNotEmpty).joinToString("，")
        visibility = if (text.isEmpty()) View.GONE else View.VISIBLE
        setTextColor(if (user) TelegramChatStyle.outgoingMeta else TelegramChatStyle.incomingMeta)
        val actionable = user && (message.delivery == Delivery.QUEUED || message.delivery == Delivery.UNKNOWN || message.delivery == Delivery.REJECTED)
        minimumHeight = if (actionable) Ui.dp(context, 48) else 0
        setOnClickListener(if (actionable) View.OnClickListener { onPendingMessage(message.id) } else null)
        isClickable = actionable
        isFocusable = actionable
    }

    private fun bindReplyButtons(target: LinearLayout, rows: List<List<ReplyButton>>) {
        target.removeAllViews()
        target.visibility = if (rows.isEmpty()) View.GONE else View.VISIBLE
        for (values in rows) {
            val row = Ui.column(context, false)
            values.forEachIndexed { index, value ->
                val button = Ui.text(context, value.label + if (value.url.isEmpty()) "" else " ↗", 14f, Ui.TEXT, true).apply {
                    minimumHeight = Ui.dp(context, 48)
                    maxLines = 3
                    ellipsize = android.text.TextUtils.TruncateAt.END
                    gravity = Gravity.CENTER
                    isFocusable = true
                    background = Ui.ripple(TelegramChatStyle.inline, Ui.dp(context, 10).toFloat())
                    setPadding(Ui.dp(context, 8), 0, Ui.dp(context, 8), 0)
                    contentDescription = value.label + if (value.url.isEmpty()) "，填入输入框" else "，外部链接"
                    setOnClickListener { onReplyButton(value) }
                }
                row.addView(button, LinearLayout.LayoutParams(0, -1, 1f).apply { if (index > 0) marginStart = Ui.dp(context, 4) })
            }
            target.addView(row, LinearLayout.LayoutParams(-1, -2).apply { topMargin = Ui.dp(context, 4) })
        }
    }

    private companion object {
        const val STREAM_RENDER_INTERVAL_MS = 250L
        val renderWorker = Executors.newSingleThreadExecutor()
    }

    private fun createHolder(): Holder {
        val root = Ui.column(context)
        val content = Ui.column(context)
        val header = Ui.column(context, false).apply {
            gravity = Gravity.CENTER_VERTICAL
        }
        val iconFrame = FrameLayout(context).apply {
            background = Ui.rounded(Color.TRANSPARENT, Ui.dp(context, 6).toFloat(), Ui.BORDER)
            addView(IconView(context, "terminal", Ui.TEXT), FrameLayout.LayoutParams(Ui.dp(context, 13), Ui.dp(context, 13), Gravity.CENTER))
        }
        header.addView(iconFrame, LinearLayout.LayoutParams(Ui.dp(context, 22), Ui.dp(context, 22)))
        val title = Ui.text(context, size = 12f, color = Ui.MUTED)
        header.addView(title, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        val status = Ui.text(context, size = 12f, color = Ui.MUTED)
        header.addView(status)
        val body = MathTextView(context).apply {
            textSize = 14f; setTextColor(Ui.TEXT); gravity = Gravity.CENTER_VERTICAL
            setTextIsSelectable(true); movementMethod = MessageMovement.instance; highlightColor = 0x4465d6ad
            setLinkTextColor(Ui.GREEN); breakStrategy = android.graphics.text.LineBreaker.BREAK_STRATEGY_SIMPLE
        }
        fun replyAction(label: String, description: String) = Ui.text(context, label, 12f, Ui.DIM).apply {
            minimumWidth = Ui.dp(context, 48)
            minimumHeight = Ui.dp(context, 48)
            gravity = Gravity.CENTER
            contentDescription = description
            isFocusable = true
            background = Ui.ripple(Color.TRANSPARENT, Ui.dp(context, 8).toFloat())
            setPadding(Ui.dp(context, 12), 0, Ui.dp(context, 12), 0)
        }
        val copy = replyAction("复制回复", "复制回复到剪贴板")
        val read = replyAction("朗读", "朗读或停止朗读回复")
        val actions = Ui.column(context, false).apply { addView(copy); addView(read) }
        val images = Ui.column(context)
        val files = Ui.column(context)
        val diagramPanel = Ui.column(context).apply { visibility = View.GONE }
        val diagram = InlineMermaid(diagramPanel)
        val visualizationPanel = Ui.column(context).apply { visibility = View.GONE }
        val previews = MessagePreviews(diagram, InlineVisualization(visualizationPanel, loadVisualization))
        body.tag = previews
        root.addOnAttachStateChangeListener(object : View.OnAttachStateChangeListener {
            override fun onViewAttachedToWindow(view: View) = Unit
            override fun onViewDetachedFromWindow(view: View) = previews.clear()
        })
        val answer = Ui.button(context, "回答问题", primary = true) {}
        val receipt = Ui.text(context, size = 11f, color = Ui.MUTED).apply {
            setPaddingRelative(Ui.dp(context, 12), 0, Ui.dp(context, 10), Ui.dp(context, 5))
            gravity = Gravity.END or Gravity.CENTER_VERTICAL
        }
        val replyButtons = Ui.column(context)
        content.addView(header)
        content.addView(body, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        content.addView(diagramPanel, LinearLayout.LayoutParams(-1, -2))
        content.addView(visualizationPanel, LinearLayout.LayoutParams(-1, -2))
        content.addView(receipt, LinearLayout.LayoutParams(-1, -2))
        root.addView(content, LinearLayout.LayoutParams(-1, -2))
        root.addView(images, LinearLayout.LayoutParams(-1, -2))
        root.addView(files, LinearLayout.LayoutParams(-1, -2))
        root.addView(replyButtons, LinearLayout.LayoutParams(-1, -2).apply { marginEnd = Ui.dp(context, 20) })
        root.addView(answer)
        root.addView(actions)
        return Holder(root, content, header, iconFrame, title, status, body, receipt, replyButtons, copy, read, answer, images, files, previews).also { root.tag = it }
    }
}
