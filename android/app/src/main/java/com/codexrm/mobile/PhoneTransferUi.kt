package com.codexrm.mobile

import android.Manifest
import android.content.ActivityNotFoundException
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Color
import android.os.Build
import android.os.CancellationSignal
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.text.format.Formatter
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.BaseAdapter
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ListView
import android.widget.TextView
import androidx.activity.ComponentActivity
import androidx.activity.result.contract.ActivityResultContracts
import androidx.core.widget.doOnTextChanged
import com.codexrm.mobile.PhoneReception.Phase
import org.json.JSONObject
import java.io.IOException
import java.util.concurrent.Executors

internal class PhoneTransferUi(
    private val activity: ComponentActivity,
    private val selected: () -> Device?,
    private val connection: () -> CodexClient?,
    private val capabilities: () -> JSONObject,
    private val toast: (String) -> Unit,
    private val retryDirect: () -> Unit,
) {
    private class Share(val batch: PhoneShareBatch) {
        var deadline: Long? = null
        var preparing: CancellationSignal? = null
        var decision: String? = null
    }
    private class Active(val owner: Device, val item: TransferEntry, val share: Share? = null) {
        var cancel: (() -> Unit)? = null
        var cancelled = false
        var progress = ""
    }
    private data class Row(
        val item: TransferEntry, val working: Boolean, val cancellable: Boolean, val saved: Boolean, val fileActionBusy: Boolean,
    )

    private val store = TransferStorage(activity)
    private val downloads = WorkspaceDownloads(activity)
    private val handler = Handler(Looper.getMainLooper())
    private var resumed = false
    private var rows: TransferAdapter? = null
    private var status: TextView? = null
    private var pickOwner: Device? = null
    private var pendingStoragePermission: Pair<Device, TransferEntry>? = null
    private val fileActions = mutableSetOf<String>()
    private var knownOwner: Device? = null
    private var remote = emptyList<TransferEntry>()
    private var remoteClient: CodexClient? = null
    private var lastDirect: DirectTransport? = null
    private var watching = false
    private var refreshAfterList = false
    private var listRequest: Any? = null
    private var finishingBatch = false
    private var active: Active? = null
    private val changing = mutableSetOf<String>()
    private val staging = mutableSetOf<String>()
    private val drafts = mutableMapOf<String, String>()
    private val retryAfter = android.util.LruCache<String, Long>(128)
    private var error = ""
    private var sendNext = true
    private var download: DirectFileDownload? = null
    private var reception: PhoneReception? = null
    private var receiveDialog: PhoneReceiveDialog? = null
    private val idleSample = Runnable {
        reception?.let { updateProgress(it, it.bytes) }
    }
    private val poll = Runnable { sync() }
    private val shareTimeout = Runnable { sync() }
    private var share: Share? = null
    private var shareDecision: MiuixDialog? = null
    val sharing: Boolean get() = share != null
    private val picker = activity.registerForActivityResult(ActivityResultContracts.GetMultipleContents()) { files ->
        val owner = pickOwner.also { pickOwner = null }
        if (owner != null && files.isNotEmpty()) enqueue(owner, SharedContent("", files))
    }
    private val storagePermission = activity.registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        val (owner, item) = pendingStoragePermission.also { pendingStoragePermission = null } ?: return@registerForActivityResult
        if (selected() !== owner) return@registerForActivityResult
        if (granted) saveToDownloads(owner, item) else toast("需要存储权限才能保存到下载目录")
    }

    fun resume() {
        resumed = true
        sync()
        showReception()
    }
    fun pause() {
        resumed = false
        handler.removeCallbacks(poll)
        handler.removeCallbacks(shareTimeout)
        listRequest = null
        dismissReception()
    }
    fun destroy() {
        pause()
        share?.let(::endShare)
        download?.cancel()
        reception = null
        detachPage()
    }
    fun disconnected() {
        if (resumed) {
            dismissReception()
            reception = null
        }
        connectionChanged()
    }
    fun connectionChanged() = sync()

    fun outboxChanged() {
        if (!resumed || connection()?.usingDirect != true) return
        if (listRequest != null) refreshAfterList = true else schedule(0)
    }
    fun searchableEntries(owner: Device): List<TransferEntry> =
        (store.entries(owner) + if (owner === knownOwner) remote else emptyList()).distinctBy { it.id }

    fun createPage(): View {
        val owner = checkNotNull(selected())
        val page = Ui.column(activity)
        val pane = FrameLayout(activity)
        val gutter = Ui.dp(activity, Ui.CHAT_GUTTER)
        val list = ChatListView(activity).apply {
            divider = null; dividerHeight = 0; cacheColorHint = Color.TRANSPARENT
            selector = Ui.rounded(Color.TRANSPARENT, 0f)
            clipToPadding = false; setStackFromBottom(true)
            transcriptMode = ListView.TRANSCRIPT_MODE_NORMAL
            setPadding(gutter, Ui.dp(activity, 8), gutter, Ui.dp(activity, 8))
        }
        val empty = Ui.column(activity).apply {
            gravity = Gravity.CENTER
            setPadding(gutter, 0, gutter, 0)
            addView(Ui.text(activity, "暂无传输记录", 24f, bold = true))
            addView(Ui.text(activity, "在手机和电脑之间发送文件或文字", 14f, Ui.MUTED).apply { gravity = Gravity.CENTER })
        }
        pane.addView(list, FrameLayout.LayoutParams(-1, -1))
        pane.addView(empty, FrameLayout.LayoutParams(-1, -1))
        rows = TransferAdapter(owner).also { list.adapter = it }
        list.emptyView = empty
        page.addView(pane, LinearLayout.LayoutParams(-1, 0, 1f))
        val zone = Ui.column(activity).apply { setPadding(gutter, 0, gutter, Ui.dp(context, 4)) }
        status = Ui.text(activity, "", 12f, Ui.MUTED).also { zone.addView(it) }
        val card = Ui.column(activity, false).apply {
            gravity = Gravity.CENTER_VERTICAL
            setPadding(Ui.dp(context, 8), Ui.dp(context, 4), Ui.dp(context, 8), Ui.dp(context, 4))
            background = Ui.rounded(ReferenceUi.card, Ui.dp(context, 26).toFloat(), ReferenceUi.border)
        }
        card.addView(Ui.iconButton(activity, "plus", "选择文件发送") {
            if (pickOwner != null) return@iconButton
            pickOwner = owner
            runCatching { picker.launch("*/*") }.onFailure { pickOwner = null; toast("无法打开文件选择器") }
        })
        val input = Ui.input(activity, "给电脑发消息…", multiLine = true).apply {
            background = null; textSize = 16f
            minHeight = Ui.dp(context, 46); maxHeight = Ui.dp(context, 120)
            setPadding(Ui.dp(context, 8), Ui.dp(context, 6), Ui.dp(context, 8), Ui.dp(context, 6))
            filters = arrayOf(android.text.InputFilter.LengthFilter(200000))
            setText(drafts[owner.agentId].orEmpty())
        }
        card.addView(input, LinearLayout.LayoutParams(0, -2, 1f))
        val send = ReferenceUi.circle(activity, "arrow", "发送到电脑", 42) {
            val text = input.text.toString()
            if (text.isNotBlank()) {
                enqueue(owner, SharedContent(text, emptyList()))
                input.text.clear()
            }
        }
        send.isEnabled = input.text.isNotBlank()
        input.doOnTextChanged { text, _, _, _ ->
            val value = text.toString()
            if (value.isEmpty()) drafts.remove(owner.agentId) else drafts[owner.agentId] = value
            send.isEnabled = value.isNotBlank()
            send.alpha = if (send.isEnabled) 1f else 0.45f
        }
        send.alpha = if (send.isEnabled) 1f else 0.45f
        card.addView(send)
        zone.addView(card)
        page.addView(zone)
        sync()
        return page
    }

    fun detachPage() { rows = null; status = null }

    fun enqueue(owner: Device, content: SharedContent) {
        if (sharing) { toast("请先完成当前文件发送"); return }
        val batch = PhoneShareBatch(owner, content)
        if (batch.current() == null) return
        if (batch.truncated) toast("最多一次发送 64 项")
        staging.add(batch.id) // Do not close the computer's batch while more files are being sent.
        share = Share(batch).apply { deadline = SystemClock.elapsedRealtime() + PHONE_SHARE_DIRECT_WAIT_MS }
        connectionChanged()
    }

    private fun advanceShare(owner: Device, client: CodexClient?) {
        val job = share ?: return
        val batch = job.batch
        if (owner !== batch.owner) { endShare(job); return }
        job.decision?.let { showShareDecision(job, it); return }
        if (job.preparing != null || active?.share === job) return
        val part = batch.current()
        if (part == null) { endShare(job); return }
        val now = SystemClock.elapsedRealtime()
        val direct = client?.directTransport()
        val deadline = job.deadline ?: (now + PHONE_SHARE_DIRECT_WAIT_MS)
        handler.removeCallbacks(shareTimeout)
        when (phoneShareReadiness(direct != null, now, deadline)) {
            PhoneShareReadiness.WAIT -> {
                job.deadline = deadline
                handler.postDelayed(shareTimeout, deadline - now)
                return
            }
            PhoneShareReadiness.CONFIRM -> {
                askShareDecision(job, "3 秒内未连接到 ${owner.displayName} 的 P2P 直连。")
                return
            }
            PhoneShareReadiness.DIRECT -> job.deadline = null
        }
        if (client == null || direct == null || active != null || finishingBatch) return
        val signal = CancellationSignal()
        job.preparing = signal
        render()
        sourceWorker.execute {
            val opened = runCatching { openPhoneShare(activity.contentResolver, part.uri, batch.text, signal) }
            handler.post {
                job.preparing = null
                val source = opened.getOrNull()
                if (share !== job || activity.isDestroyed || !resumed || selected() !== owner ||
                    connection() !== client || client.directTransport() !== direct) {
                    runCatching { source?.close() }
                    schedule(0)
                    return@post
                }
                if (source == null) {
                    askShareDecision(job, opened.exceptionOrNull()?.message ?: "无法读取原文件")
                    return@post
                }
                val item = TransferEntry(part.id, source.name, source.size, System.currentTimeMillis(), "pending", batch.id)
                upload(owner, client, direct, item, source.source, job) { source.close() }
            }
        }
    }

    private fun askShareDecision(job: Share, message: String) {
        job.decision = message
        if (resumed) showShareDecision(job, message)
    }

    private fun showShareDecision(job: Share, message: String) {
        if (shareDecision != null || activity.isDestroyed || activity.isFinishing) return
        val dialog = MiuixDialog.Builder(activity).setTitle("未能直接发送")
            .setMessage("$message\n可重试直连，或确认将剩余文件缓存到手机，等直连可用后自动发送。")
            .setNegativeButton("取消") { _, _ -> endShare(job) }
            .setNeutralButton("重试直连") { _, _ ->
                if (share !== job) return@setNeutralButton
                job.decision = null
                job.deadline = SystemClock.elapsedRealtime() + PHONE_SHARE_DIRECT_WAIT_MS
                retryDirect()
                connectionChanged()
            }
            .setPositiveButton("缓存并重试") { _, _ ->
                if (share !== job) return@setPositiveButton
                endShare(job)
                cacheApproved(job.batch)
            }.create()
        shareDecision = dialog
        dialog.setOnCancelListener { endShare(job) }
        dialog.setOnDismissListener { if (shareDecision === dialog) shareDecision = null }
        dialog.show()
        render()
    }

    private fun endShare(job: Share) {
        if (share !== job) return
        share = null
        val dialog = shareDecision
        shareDecision = null
        dialog?.dismiss()
        job.preparing?.let { signal ->
            // Cancellation may call into the provider, so don't do it on the UI thread.
            Thread({ signal.cancel() }, "codexrm-cancel-share").start()
        }
        val task = active?.takeIf { it.share === job }
        if (task?.cancel != null) { task.cancelled = true; task.cancel?.invoke(); task.cancel = null }
        staging.remove(job.batch.id)
        handler.removeCallbacks(shareTimeout)
        schedule(0)
    }

    private fun cacheApproved(batch: PhoneShareBatch) {
        staging.add(batch.id)
        val remaining = batch.remaining()
        fun finish(queued: Int, issue: String?) {
            staging.remove(batch.id)
            if (activity.isDestroyed) return
            val saved = if (queued == 0) "" else "已将 $queued 项加入 ${batch.owner.displayName} 的传输队列"
            toast(listOfNotNull(saved.takeIf { it.isNotEmpty() }, issue).joinToString("；"))
            connectionChanged()
        }
        fun stageNext(index: Int) {
            if (index == remaining.size) { finish(index, null); return }
            TransferStorage.worker.execute {
                val outcome = runCatching { store.stage(batch.owner, remaining[index], batch.text, batch.id) }
                handler.post {
                    if (outcome.isFailure) finish(index, outcome.exceptionOrNull()?.message ?: "无法缓存文件")
                    else {
                        if (index + 1 < remaining.size && !activity.isDestroyed && selected() === batch.owner) connectionChanged()
                        stageNext(index + 1)
                    }
                }
            }
        }
        stageNext(0)
    }

    private fun schedule(delay: Long = phoneListInterval(lastDirect != null, watching)) {
        handler.removeCallbacks(poll)
        if (resumed) handler.postDelayed(poll, delay)
    }

    private fun sync() {
        val owner = selected()
        val client = connection()
        if (owner !== knownOwner || client !== remoteClient) {
            if (owner !== knownOwner) {
                error = ""
                dismissReception()
                reception = null
            }
            knownOwner = owner
            remoteClient = client
            remote = emptyList()
            listRequest = null
        }
        val direct = client?.directTransport()
        if (direct !== lastDirect) {
            lastDirect = direct
            watching = false
            listRequest = null
            if (download != null) {
                download?.cancel()
                active?.cancel = null
                reception?.finish(Phase.INTERRUPTED)
                showReception()
            }
            if (direct != null) {
                retryAfter.evictAll()
                if (active == null) error = ""
            }
        }
        render()
        if (!resumed) return
        share?.takeIf { it.batch.owner !== owner }?.let(::endShare)
        if (owner == null) return
        schedule()
        advanceShare(owner, client)
        if (client == null || !capabilities().optBoolean("phoneTransfer")) return

        // Uploads and batch completion do not depend on the computer's outbox list.
        dispatch(owner, client)
        // Don't overlap a list refresh with receiving/acknowledging an item, otherwise
        // a snapshot taken before ACK could put it back in the local incoming queue.
        if (listRequest != null || active?.item?.state == "remote") return
        val token = Any()
        listRequest = token
        refreshAfterList = false
        val options = JSONObject().put("watch", direct != null)
        client.request("codexrm/phoneTransfer/list", options, timeoutMs = 6_000) { result, failure ->
            if (listRequest !== token) return@request
            listRequest = null
            if (!resumed || selected() !== owner || connection() !== client || activity.isDestroyed) return@request
            if (refreshAfterList) schedule(0)
            if (failure != null || result == null) return@request
            watching = direct != null && result.optBoolean("watching")
            val files = result.arrayAt("files")
            val previous = remote
            remote = (0 until minOf(files.length(), 64)).mapNotNull { i ->
                files.optJSONObject(i)?.let { TransferEntry.parse(it, "remote") }
            }
            val local = store.entries(owner)
            render(local)
            val remoteIds = remote.mapTo(HashSet()) { it.id }
            local.filter { it.state == "cancelledIncoming" && it.id !in remoteIds && it.id !in changing }.forEach { item ->
                changeRecord(item.id, { store.acknowledgeCancellation(owner, item) })
            }
            dispatch(owner, client, local)
            if (direct == null && remote.any { file -> previous.none { it.id == file.id } }) retryDirect()
        }
    }

    private fun dispatch(owner: Device, client: CodexClient, entries: List<TransferEntry>? = null) {
        if (!client.usingDirect || active != null || finishingBatch || sharing) return
        val local = entries ?: store.entries(owner)
        val now = SystemClock.elapsedRealtime()
        fun eligible(id: String) = id !in changing && (retryAfter.get(id) ?: 0L) <= now
        val completedBatch = completedPhoneTransferBatch(local, staging, ::eligible)
        if (completedBatch != null) {
            if (capabilities().optBoolean("phoneTransferBatches")) {
                finishingBatch = true
                client.requestPhoneTransfer("finishBatch", JSONObject().put("id", completedBatch)) { _, issue ->
                    finishingBatch = false
                    if (issue == null) changeRecord(completedBatch, { store.finishBatch(owner, completedBatch) })
                    else retryAfter.put(completedBatch, SystemClock.elapsedRealtime() + 30_000)
                    schedule(0)
                }
            } else changeRecord(completedBatch, { store.finishBatch(owner, completedBatch) })
            return
        }
        val incoming = if (listRequest == null) remote else emptyList()
        val next = nextPhoneTransfer(local, incoming, capabilities().optBoolean("desktopShare"), sendNext, ::eligible) ?: return
        if (next.state == "pending") {
            sendNext = false
            send(owner, client, next)
        } else {
            sendNext = true
            val recorded = local.associateBy { it.id }
            val remaining = incoming.filter { it.id != next.id && it.id !in recorded && eligible(it.id) }
                .mapTo(mutableSetOf()) { it.id }
            receive(owner, client, next, recorded[next.id], remaining)
        }
    }

    private fun begin(owner: Device, item: TransferEntry, job: Share? = null): Active =
        Active(owner, item, job).also { active = it; error = "" }

    private fun send(owner: Device, client: CodexClient, item: TransferEntry) {
        val direct = client.directTransport() ?: return
        val source = store.payload(owner, item)
        if (!source.isFile || source.length() != item.size) {
            finished(begin(owner, item), IOException("${item.name} 的本地缓存不存在"))
            return
        }
        upload(owner, client, direct, item, DesktopUploadSource.file(source))
    }

    private fun upload(
        owner: Device, client: CodexClient, direct: DirectTransport, item: TransferEntry,
        source: DesktopUploadSource, job: Share? = null, close: () -> Unit = {},
    ) {
        val task = begin(owner, item, job)
        val control = DesktopUploadControl {
            task.cancel = null
            progress(task, "正在保存到电脑…")
            render()
        }
        task.cancel = control::cancel
        val metadata = item.json().put("destination", "downloads").put("sender", TransferStorage.sender).put("transferId", item.id)
        if (item.batch.isNotEmpty() && (job != null || capabilities().optBoolean("phoneTransferBatches"))) metadata.put("batchId", item.batch)
        render()
        client.uploadDesktopFile(direct, metadata, source, { percent -> progress(task, "发送 $percent%") }, control) { result, issue ->
            runCatching(close)
            if (result != null && issue == null) {
                task.cancel = null
                // Advance before persisting history: a failed local history write must not resend a saved file.
                job?.batch?.advance()
                persist({ store.sent(owner, item) }) { failure ->
                    if (job != null && failure != null) toast(failure.message ?: "已发送，但无法保存传输记录")
                    finished(task, failure)
                }
            } else finished(task, issue ?: IOException("发送失败"))
        }
    }

    private fun dismissReception() {
        handler.removeCallbacks(idleSample)
        val dialog = receiveDialog
        receiveDialog = null
        dialog?.dismiss()
    }

    private fun showReception() {
        handler.removeCallbacks(idleSample)
        val state = reception ?: return
        val owner = knownOwner ?: return
        if (!state.visible(resumed, selected() === owner) || activity.isFinishing || activity.isDestroyed) return
        if (receiveDialog == null) {
            lateinit var dialog: PhoneReceiveDialog
            dialog = PhoneReceiveDialog(activity, cancel = {
                val current = reception
                if (receiveDialog === dialog && selected() === owner && current?.phase == Phase.RECEIVING &&
                    active?.item === current.item) cancel(owner, current.item)
            }, save = {
                val current = reception
                if (receiveDialog === dialog && selected() === owner && current?.phase == Phase.RECEIVED) save(owner, current.item)
            }, minimized = {
                if (receiveDialog === dialog) {
                    reception?.minimized = true
                    receiveDialog = null
                    handler.removeCallbacks(idleSample)
                }
            })
            receiveDialog = dialog
        }
        receiveDialog?.show(state)
        if (state.phase == Phase.RECEIVING) handler.postDelayed(idleSample, 350)
    }

    private fun updateProgress(state: PhoneReception, count: Long) {
        val task = active ?: return
        if (state !== reception || state.phase != Phase.RECEIVING || task.item !== state.item) return
        state.sample(count, SystemClock.elapsedRealtime())
        progress(task, "接收 ${state.percent}% · ${transferSize(state.speed)}/s")
        showReception()
    }

    private fun receive(owner: Device, client: CodexClient, item: TransferEntry, local: TransferEntry?, remaining: Set<String>) {
        val task = begin(owner, item)
        fun ack(onAck: (() -> Unit)? = null) {
            if (connection() !== client || selected() !== owner || !client.usingDirect) { finished(task, null); return }
            client.requestPhoneTransfer("ack", JSONObject().put("id", item.id)) { _, issue ->
                if (selected() === owner && connection() === client && issue == null) remote = remote.filterNot { it.id == item.id }
                if (issue == null && onAck != null) persist(onAck) { finished(task, it) } else finished(task, issue)
            }
        }
        if (local?.state == "cancelledIncoming" || local?.state == "cancelledReceive") {
            ack { store.acknowledgeCancellation(owner, local) }
            return
        }
        if (local?.state == "received" && store.payload(owner, local).isFile) { ack(); return }
        val transfer = DirectFileDownload(client, phoneTransfer = true)
        download = transfer
        task.cancel = transfer::cancel
        val state = PhoneReception(item, remaining, reception)
        reception = state
        showReception()
        render()
        fun complete(failure: Throwable?) {
            state.finish(if (failure == null) Phase.RECEIVED else Phase.FAILED, failure?.message.orEmpty())
            if (reception === state) {
                showReception()
                if (resumed && selected() === owner && state.minimized && state.index == state.total) {
                    toast(when (state.phase) {
                        Phase.INTERRUPTED -> "P2P 已断开，恢复直连后将自动重试"
                        Phase.CANCELLED -> "已取消接收 ${item.name}"
                        Phase.FAILED -> "接收失败：${state.reason.ifBlank { item.name }}"
                        else -> "已接收 ${state.successes}/${state.total} 个文件，可在文件传输助手中查看"
                    })
                }
            }
            // A lost ACK is retried silently from the persisted record. A dropped
            // connection must not apply a failure backoff to the next session.
            if (failure == null) ack()
            else finished(task, failure.takeUnless { state.phase == Phase.INTERRUPTED })
        }
        transfer.start(activity.cacheDir, JSONObject().put("id", item.id), { count, _ ->
            updateProgress(state, count)
        }, reportCancellation = true) { outcome ->
            download = null
            task.cancel = null
            render()
            outcome.fold({ staged ->
                state.saving()
                if (reception === state) showReception()
                persist({ try { store.receive(owner, item, staged) } finally { staged.file.delete() } }, ::complete)
            }, ::complete)
        }
    }

    private fun cancel(owner: Device, item: TransferEntry) {
        val task = active?.takeIf { it.owner === owner && it.item.id == item.id }
        if (item.id in changing || (task != null && task.cancel == null)) return
        if (task != null) {
            task.cancelled = true
            reception?.takeIf { it.item === task.item }?.let {
                it.finish(Phase.CANCELLED)
                showReception()
            }
            task.cancel?.invoke()
            task.cancel = null
        }
        if (task?.share == null) changeRecord(item.id, { store.cancel(owner, item) })
        render()
    }

    private fun progress(task: Active, message: String) {
        if (task.cancelled) return
        task.progress = "${task.item.name} · $message"
        if (task.owner === knownOwner) status?.text = task.progress
    }

    private fun finished(task: Active, issue: Throwable?) {
        if (active !== task) return
        val failure = issue.takeUnless { task.cancelled }
        val job = task.share
        active = null
        if (job == null) {
            if (failure != null) retryAfter.put(task.item.id, SystemClock.elapsedRealtime() + 30_000)
            else retryAfter.remove(task.item.id)
        } else if (share === job) {
            if (task.cancelled && job.batch.current()?.id == task.item.id) job.batch.advance()
            else if (failure != null && job.batch.current()?.id == task.item.id) {
                askShareDecision(job, failure.message ?: "直连发送失败")
            }
        }
        if (task.owner === knownOwner) error = failure?.message.orEmpty()
        render(); schedule(0)
    }

    private fun persist(action: () -> Unit, result: (Throwable?) -> Unit) {
        TransferStorage.worker.execute {
            val issue = runCatching(action).exceptionOrNull()
            handler.post { if (!activity.isDestroyed) result(issue) }
        }
    }

    private fun changeRecord(id: String, action: () -> Unit) {
        if (!changing.add(id)) return
        persist(action) {
            changing.remove(id)
            if (it != null) { toast(it.message ?: "无法更新传输记录"); retryAfter.put(id, SystemClock.elapsedRealtime() + 30_000) }
            render(); schedule(0)
        }
    }

    private fun save(owner: Device, item: TransferEntry) {
        if (Build.VERSION.SDK_INT < 29 &&
            activity.checkSelfPermission(Manifest.permission.WRITE_EXTERNAL_STORAGE) != PackageManager.PERMISSION_GRANTED
        ) {
            if (pendingStoragePermission != null) return
            pendingStoragePermission = owner to item
            runCatching { storagePermission.launch(Manifest.permission.WRITE_EXTERNAL_STORAGE) }.onFailure {
                pendingStoragePermission = null
                toast("无法请求存储权限")
            }
        } else saveToDownloads(owner, item)
    }

    private fun saveToDownloads(owner: Device, item: TransferEntry) {
        val key = WorkspaceDownloads.transferKey(owner, item.id)
        fileAction(item, {
            if (downloads.findReadable(key) == null) {
                val file = store.payload(owner, item)
                if (!file.isFile) throw IOException("手机上的接收缓存已不存在")
                downloads.save(key, StagedDownload(item.name, file), folder = null)
            }
        }) { result -> toast(result.exceptionOrNull()?.message ?: "已保存到「下载」") }
    }

    private fun open(owner: Device, item: TransferEntry) {
        val key = WorkspaceDownloads.transferKey(owner, item.id)
        fileAction(item, { downloads.findReadable(key) }) { result ->
            if (rows?.owner !== owner || activity.isFinishing || !resumed) return@fileAction
            result.onSuccess { uri ->
                if (uri == null) { toast("文件已移动或删除，可重新保存"); return@onSuccess }
                try {
                    val mime = activity.contentResolver.getType(uri) ?: WorkspaceDownloads.mime(item.name)
                    activity.startActivity(Intent(Intent.ACTION_VIEW).setDataAndType(uri, mime)
                        .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION))
                } catch (_: ActivityNotFoundException) {
                    toast("没有可打开此文件的应用")
                } catch (_: SecurityException) {
                    toast("无法打开此文件，请检查文件权限")
                }
            }.onFailure { toast(it.message ?: "无法打开此文件") }
        }
    }

    private fun <T> fileAction(item: TransferEntry, action: () -> T, result: (Result<T>) -> Unit) {
        if (!fileActions.add(item.id)) return
        render()
        TransferStorage.worker.execute {
            val outcome = runCatching(action)
            handler.post {
                fileActions.remove(item.id)
                if (!activity.isDestroyed) { render(); result(outcome) }
            }
        }
    }

    private fun render(entries: List<TransferEntry>? = null) {
        val adapter = rows ?: return
        val owner = knownOwner ?: return
        if (adapter.owner !== owner) return
        val connectedClient = connection()
        val direct = connectedClient?.usingDirect == true
        val directPath = connectedClient?.directStatus as? DirectStatus.Connected
        val persisted = entries ?: store.entries(owner)
        val task = active?.takeIf { it.owner === owner }
        val transient = task?.takeIf { it.share != null && !it.cancelled }?.item?.takeIf { item -> persisted.none { it.id == item.id } }
        val local = if (transient == null) persisted else persisted + transient
        val pending = local.count { it.state == "pending" }
        val ids = local.mapTo(HashSet()) { it.id }
        val awaiting = remote.filterNot { it.id in ids }
        val sharingStatus = share?.takeIf { it.batch.owner === owner }?.let { job ->
            when {
                job.decision != null -> "等待选择发送方式"
                job.preparing != null -> "正在打开原文件…"
                !direct -> "正在尝试 P2P 直连…"
                task?.share !== job -> "等待当前传输完成…"
                else -> null
            }
        }
        status?.text = listOfNotNull(
            if (direct) directPath?.label ?: "P2P 直连" else "缓存管道 · 等待 P2P 直连",
            "$pending 个待发送 · ${awaiting.size} 个待接收",
            if (connection() != null && !capabilities().optBoolean("phoneTransfer")) "需更新电脑 Agent 后同步" else null,
            if (direct && pending > 0 && !capabilities().optBoolean("desktopShare")) "请在电脑 Agent 设置中允许远程管理文件" else null,
            task?.progress?.takeIf { it.isNotEmpty() && !task.cancelled } ?: sharingStatus ?: error.takeIf { it.isNotEmpty() },
        ).joinToString("\n")
        adapter.update((local + awaiting).sortedWith(compareBy({ it.created }, { it.id })).map { item ->
            val working = task?.item?.id == item.id
            val cancellable = item.state in setOf("pending", "remote") && item.id !in changing && (!working || task.cancel != null)
            val saved = item.state == "received" && downloads.contains(WorkspaceDownloads.transferKey(owner, item.id))
            Row(item, working, cancellable, saved, item.id in fileActions)
        })
    }

    private inner class TransferAdapter(val owner: Device) : BaseAdapter() {
        private var items = emptyList<Row>()
        fun update(value: List<Row>) { if (items != value) { items = value; notifyDataSetChanged() } }
        override fun getCount() = items.size
        override fun getItem(position: Int) = items[position]
        override fun getItemId(position: Int) = position.toLong()
        override fun isEnabled(position: Int) = false
        override fun getView(position: Int, convertView: View?, parent: ViewGroup): View {
            val (item, working, cancellable, saved, fileActionBusy) = getItem(position)
            val outgoing = item.state in setOf("pending", "sent", "cancelledSend")
            val row = FrameLayout(activity).apply {
                val inset = Ui.dp(context, 32)
                setPaddingRelative(if (outgoing) inset else 0, Ui.dp(context, 5), if (outgoing) 0 else inset, Ui.dp(context, 5))
            }
            val bubble = Ui.column(activity).apply {
                setPadding(Ui.dp(context, 14), Ui.dp(context, 9), Ui.dp(context, 14), Ui.dp(context, 7))
                background = Ui.rounded(if (outgoing) Ui.SURFACE_ALT else ReferenceUi.card, Ui.dp(context, 18).toFloat(), ReferenceUi.border)
            }
            row.addView(bubble, FrameLayout.LayoutParams(-2, -2, if (outgoing) Gravity.END else Gravity.START))
            bubble.addView(Ui.text(activity, item.name, 15f, bold = true).apply { maxLines = 4 })
            val label = when (item.state) {
                "pending" -> if (working) "正在发送" else "待发送"
                "sent" -> "已发送"
                "remote" -> if (working) "正在接收" else "待接收"
                "cancelledSend", "cancelledIncoming", "cancelledReceive" -> "已取消"
                else -> if (saved) "已保存" else "已接收"
            }
            val direction = if (outgoing) "手机 → 电脑" else "电脑 → 手机"
            bubble.addView(Ui.text(activity, "$direction · $label · ${Formatter.formatFileSize(activity, item.size)}", 12f, Ui.MUTED))
            val actions = Ui.column(activity, false)
            if (cancellable) actions.addView(Ui.button(activity, "取消传输") { cancel(owner, item) })
            if (item.state == "received" && !working) {
                val actionLabel = if (fileActionBusy && !saved) "正在保存…" else if (saved) "打开" else "保存"
                actions.addView(Ui.button(activity, actionLabel) {
                    if (saved) open(owner, item) else save(owner, item)
                }.apply { isEnabled = !fileActionBusy })
            }
            if (!working && !fileActionBusy && item.state in setOf("received", "sent", "cancelledSend", "cancelledReceive") &&
                !(item.state == "sent" && item.batch.isNotEmpty()) && remote.none { it.id == item.id }) {
                actions.addView(Ui.iconButton(activity, "close", "移除 ${item.name}", 36) {
                    MiuixDialog.Builder(activity).setTitle("移除文件记录？")
                        .setMessage(when {
                            item.state == "sent" -> "不会删除电脑中的文件。"
                            saved -> "将删除传输记录和缓存，不会删除已保存到下载目录的文件。"
                            else -> "将删除手机上的私有缓存。"
                        })
                        .setNegativeButton("取消", null).setPositiveButton("移除") { _, _ ->
                            changeRecord(item.id, {
                                store.remove(owner, item)
                                if (saved) downloads.forget(WorkspaceDownloads.transferKey(owner, item.id))
                            })
                        }.show()
                })
            }
            if (actions.childCount > 0) bubble.addView(actions)
            return row
        }
    }

    private companion object {
        val sourceWorker = Executors.newCachedThreadPool()
    }
}
