package com.codexrm.mobile

import android.Manifest
import android.animation.Animator
import android.animation.AnimatorListenerAdapter
import android.animation.ValueAnimator
import android.annotation.SuppressLint
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Dialog
import android.content.ActivityNotFoundException
import android.content.BroadcastReceiver
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.res.Configuration
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.graphics.Color
import android.graphics.Outline
import android.graphics.drawable.ColorDrawable
import android.graphics.BitmapFactory
import android.net.Uri
import android.os.Build
import android.text.InputType
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.provider.MediaStore
import android.provider.Settings
import android.text.method.ScrollingMovementMethod
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.KeyEvent
import android.view.KeyboardShortcutGroup
import android.view.KeyboardShortcutInfo
import android.view.Menu
import android.view.View
import android.view.ViewGroup
import android.view.ViewOutlineProvider
import android.view.Window
import android.view.WindowManager
import android.view.animation.AccelerateDecelerateInterpolator
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.ImageView
import android.widget.HorizontalScrollView
import android.widget.LinearLayout
import android.widget.ListView
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.core.content.FileProvider
import androidx.activity.ComponentActivity
import androidx.compose.foundation.combinedClickable
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.input.KeyboardType
import androidx.core.view.WindowCompat
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.widget.doAfterTextChanged
import androidx.core.widget.doOnTextChanged
import okhttp3.Call
import top.yukonga.miuix.kmp.basic.BasicComponent
import top.yukonga.miuix.kmp.basic.SmallTitle
import top.yukonga.miuix.kmp.basic.RadioButton
import org.json.JSONArray
import org.json.JSONObject
import org.json.JSONTokener
import java.io.File
import java.io.IOException
import java.util.Locale
import java.util.UUID
import kotlin.concurrent.thread
import kotlin.math.min

private const val PICK_COMPOSER_ATTACHMENT = 43
private const val PICK_APPEARANCE_IMAGE = 48
private const val CAPTURE_ATTACHMENT_PERMISSION = 46
private const val ALBUM_WRITE_PERMISSION = 47
private const val CLIPBOARD_FEATURE = "lan_clipboard"
private const val ATTACHMENT_CAMERA_URI_FLAGS = Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION
internal const val STARTUP_UPDATE_RETRY_COOLDOWN_MS = 60_000L
private const val INSTALL_CONFIRM_NOTIFICATION_ID = 9301
private const val INSTALL_CONFIRM_CHANNEL = "app_update_install"

private data class PendingInstallConfirmation(
    val info: UpdateChecker.VersionInfo,
    val confirmation: Intent,
    val sessionId: Int,
    val requestId: String,
)

internal class MainActivity : ComponentActivity() {
    private lateinit var store: DeviceStore
    private lateinit var attachmentStore: AttachmentStore
    private lateinit var imageLoader: MessageImageLoader
    private lateinit var workspaceFiles: WorkspaceFileUi
    private var attachmentFiles = mutableListOf<JSONObject>()
    private var preparingAttachments = false
    private var attachmentPickerKey = ""
    private var attachmentCameraFile = ""
    private var composerBinding = ComposerBinding("", "", "")
    private var composerRestoreToken = ComposerRestoreToken(composerBinding, 0)
    private var composerEditVersion = 0L
    private var applyingComposerText = false
    private var devices = mutableListOf<Device>()
    // Session-only marks: a 401 means the token is dead until re-paired, so never auto-return to it.
    private val expiredAgentIds = mutableSetOf<String>()
    private var device: Device? = null
    private var client: CodexClient? = null
    private var clipboardAvailable = false
    private val featurePrompt by lazy { FeaturePrompt(this) }
    private var pairCall: Call? = null
    private var cancelPairVerification: (() -> Unit)? = null
    private var pairOperation = 0
    private var outboxOwnerAgentId = ""
    private var pendingOpenThread: DeferredThreadOpen? = null
    private val processPendingOpen = Runnable { drainPendingOpen() }
    private val pendingShares = ArrayDeque<Intent>()
    private var bootstrapListVersion = 0
    private val conversationResults = LinkedHashMap<Int, MiuixDialog>()
    private var nextConversationPanelId = 0
    private var updateCall: Call? = null
    private var updateDialog: MiuixDialog? = null
    private enum class UpdateInstallPhase { IDLE, SILENT, INTERACTIVE, HANDED_OFF, FINISHED }

    private var updateFailureReceiver: BroadcastReceiver? = null
    private var updateInstallStatus: TextView? = null
    private var updateInstallRequest = ""
    private var updateInstallPhase = UpdateInstallPhase.IDLE
    private val updateWaitNotice = Runnable {
        if (updateInstallPhase == UpdateInstallPhase.SILENT || updateInstallPhase == UpdateInstallPhase.INTERACTIVE) {
            updateInstallStatus?.text = "仍在等待 Android 完成安装，请勿重复提交"
        }
    }
    private var connectionDialog: MiuixDialog? = null
    private var dialogDirectStatus: DirectStatus.Connected? = null
    private var directImagesReady = false
    private var infoImagesReady = false
    private var updateOperation = 0
    private var pendingUpdate: UpdateChecker.VersionInfo? = null
    private var startupUpdate: UpdateChecker.VersionInfo? = null
    private var lastUpdateCheckOkAt: Long = 0L
    private var lastUpdateCheckAttemptAt: Long = 0L
    private var pendingInstallConfirmation: PendingInstallConfirmation? = null
    private var installConfirmDialog: MiuixDialog? = null
    private var resumed = false
    private var started = false
    private var mainVisible = false
    private var mainBuilt = false
    private var pairMessage = ""
    private var pairPage: ScrollView? = null

    private lateinit var chatBody: View
    private var transferPage: View? = null
    private var transferSurface: ChatHeaderSurface? = null
    private lateinit var mainRoot: SidebarSwipeLayout
    private val quotaPrefs by lazy { getSharedPreferences("agy-quota", MODE_PRIVATE) }
    private var quotaOverlay: AgyQuotaOverlay? = null
    private var quotaRequest: Any? = null
    private var quotaError = false
    private lateinit var contentRoot: LinearLayout
    private lateinit var chatSurface: ChatHeaderSurface
    private lateinit var topbar: LinearLayout
    private lateinit var topbarIdentity: LinearLayout
    private lateinit var topbarAvatar: IconView
    private lateinit var topbarMenu: FrameLayout
    private lateinit var composerZone: LinearLayout
    private var readingMode = false
    private var mainThemeDark = true
    private lateinit var sidebar: LinearLayout
    private lateinit var sidebarHeader: ChatHeaderSurface
    private lateinit var sidebarShade: View
    private lateinit var deviceRows: LinearLayout
    private lateinit var deviceListScroll: ScrollView
    private lateinit var deviceDropdown: LinearLayout
    private lateinit var sidebarDeviceButton: LinearLayout
    private lateinit var sidebarDeviceName: TextView
    private lateinit var sidebarDeviceStatus: TextView
    private lateinit var sidebarDeviceChevron: IconView
    private lateinit var workspaceRows: LinearLayout
    private lateinit var historyLabel: TextView
    private var referenceSearch: ReferenceSearch? = null
    private lateinit var transfers: PhoneTransferUi
    private var configSheet: PredictiveBackDialog? = null
    private var configModelValue: TextView? = null
    private var configEffortValue: TextView? = null
    private var sidebarConnectionButton: FrameLayout? = null
    private lateinit var connectionNotice: TextView
    private lateinit var topbarTitle: TextView
    private lateinit var topbarStatus: TextView
    private lateinit var messageList: ChatListView
    private lateinit var latestButton: View
    private lateinit var diffButton: TextView
    private val conversationCache by lazy { ConversationCache(this) }
    private val conversationPrefs by lazy { getSharedPreferences("conversation_ui", MODE_PRIVATE) }
    private var cachedAt = 0L
    private var latestDiff = ""
    private var diffTurn = ""
    private val reasoningStarted = mutableMapOf<String, Long>()
    private val reasoningStatus = mutableMapOf<String, String>()
    private val attachmentProgress = mutableMapOf<String, TextView>()
    private var uploadingDraft = ""
    private var failedUploadDraft = ""
    private var markupDialog: MiuixDialog? = null
    private var openingMarkup = false
    private val reviewPendingShare = Runnable { reviewSharedDraft() }
    private var shareDialog: MiuixDialog? = null
    private var shareForThread: Pair<ComposerBinding, SharedContent>? = null
    private var pendingBranchDraft: BranchDraft? = null
    private var conversationJump: ConversationJump? = null
    private val searches = mutableMapOf<Pair<String, String>, ConversationSearchState>()
    private var searchDialog: MiuixDialog? = null
    private var returningToSearch = false
    private lateinit var searchReturn: View
    private var archivedThreadId = ""
    private var pinnedThreadIds = emptySet<String>()
    private var pinnedThreads = emptyList<ThreadSummary>()
    private var pinRequestVersion = 0
    private var pinChange: Any? = null
    private lateinit var welcome: ScrollView
    private lateinit var welcomeDescription: TextView
    private lateinit var welcomePrimary: MiuixButtonView
    private lateinit var welcomeSecondary: MiuixButtonView
    private lateinit var adapter: MessageAdapter
    private lateinit var composer: EditText
    private lateinit var attachButton: FrameLayout
    private var attachmentSheet: Dialog? = null
    private lateinit var sendButton: FrameLayout
    private lateinit var continueButton: FrameLayout
    private lateinit var attachmentScroll: HorizontalScrollView
    private lateinit var attachmentRows: LinearLayout
    private lateinit var attachmentStatus: TextView
    private lateinit var sendHint: TextView
    private lateinit var closeCodexDesktopButton: View
    private var closingCodexDesktop = false
    private lateinit var stopButton: FrameLayout
    private lateinit var workspaceButton: LinearLayout
    private lateinit var workspaceFilesButton: View
    private lateinit var modelButton: TextView
    private lateinit var modeButton: TextView
    private lateinit var cwdLabel: TextView
    private var queueSendLabel: String? = null
    private var steerFromMenu = false
    private lateinit var bootstrapArea: LinearLayout
    private lateinit var outboxArea: LinearLayout
    private lateinit var queueArea: LinearLayout
    private lateinit var activityRow: LinearLayout
    private lateinit var activityText: TextView
    private lateinit var elapsedText: TextView
    private lateinit var approvalScroll: ScrollView
    private lateinit var approvalArea: LinearLayout

    private var serverInput: EditText? = null
    private var codeInput: EditText? = null
    private var pairError: TextView? = null
    private var pairSubmit: MiuixButtonView? = null

    private var online = false
    private var connectionState = ConnectionState.CONNECTING
    private var loaded = false
    private var bootstrapping = false
    private var bootstrapAfterSend = false
    private var bootstrapError = ""
    private var approvalRecoveryMessage = ""
    private var loading = false
    private var sending = false
    private var activePendingSendId = ""
    private var outbox = OutboxState()
    private val sendWaiting = Runnable { drainWaitingMessages() }
    private data class OutboxTarget(val thread: String, val workspace: String)
    private val outboxWaitUntil = mutableMapOf<OutboxTarget, Long>()
    private var backgroundDelivery: PendingSend? = null
    private var backgroundSent = false
    private val backgroundTurns = BackgroundTurnStreams()
    private val flushBackgroundTurns = Runnable { flushBackgroundTranscript() }
    private var running = false
    private var readOnly = false
    private val providerUnavailable get() = currentThread?.optBoolean("codexrmProviderUnavailable") == true
    private val providerSwitchHint = "请切换到可用的供应商后继续对话"
    private var activeTurnId = ""
    private var latestTurn: TurnProgress? = null
    private var startedAt = 0L
    private var currentThread: JSONObject? = null
    private var currentThreadId = ""
    private var restoreThreadId = ""
    private var openingThreadId = ""
    private var currentCwd = ""
    private var info = JSONObject()
    private val threadList = ThreadListState()
    private val threads: List<ThreadSummary> get() = threadList.entries
    private var threadCursor: String? = null
    private var threadListLoading = false
    private var threadListError = ""
    private var threadListVersion = 0
    private val deletingThreads = HashSet<String>()
    private var workspaces = listOf<Workspace>()
    private var workspaceUsage = emptyMap<String, String>()
    private var workspaceUsageVersion = 0
    private var modelCatalog = ModelCatalog()
    private var modelLoadSequence = 0
    private var modelCatalogLoaded = false
    private var settingsPage: SettingsPage? = null
    private lateinit var appearance: ChatAppearance
    private var pendingBackgroundPicker: AppearanceArea? = null
    private var selectionDialog: Dialog? = null
    private val modelRefresh = object : Runnable {
        override fun run() {
            if (!resumed) return
            if (loaded && online) loadModels()
            handler.postDelayed(this, 180_000L)
        }
    }
    private var models = listOf<ModelOption>()
    private var selectedModelOption: ModelOption? = null
    private var explicitModelChoice: ModelChoice? = null
    private var effortSelection = ""
    private var generation = 0
    private var openGeneration = 0
    private var sidebarOpen = false
    private enum class BackTarget { QUOTA, DEVICES, SIDEBAR, TRANSFERS, SEARCH, PAIR }

    private class BackPreview(val draw: (Float) -> Unit, val restore: (committing: Boolean) -> Unit)

    private class BackGesture(val target: BackTarget, var preview: BackPreview?) {
        var progress = 0f
        var invalidated = false
        var completion: ValueAnimator? = null
        var completingBack = false
    }

    private var backGesture: BackGesture? = null
    private var backCallbackRegistered = false
    private val backCallback: Any? = SystemBackCompat.createCallback(
        onStarted = ::startBackGesture,
        onProgressed = ::progressBackGesture,
        onCancelled = ::cancelSystemBack,
        onBack = ::invokeSystemBack,
    )
    private var collapsedPaths = mutableSetOf<String>()
    private val expandedWorkspaceThreads = mutableSetOf<Pair<String, String>>()
    private var showSidebarWorkspaces = false
    private var sidebarThreadLimit = 30
    private lateinit var recentTab: TextView
    private lateinit var workspacesTab: TextView
    private lateinit var workspaceActions: LinearLayout
    private lateinit var sidebarScroll: ScrollView
    private var devicesExpanded = false
    private var devicePopup: MiuixDialogHost? = null
    private val items = LinkedHashMap<String, JSONObject>()
    private val userMessages = UserMessageReconciler()
    private data class DeltaBuffer(val id: String, val type: String, val turnId: String, val text: StringBuilder)
    private val deltaBuffers = HashMap<String, DeltaBuffer>()
    private val dirtyDeltaIds = LinkedHashSet<String>()
    private val dirtyMessageIds = LinkedHashSet<String>()
    private val requests = LinkedHashMap<String, JSONObject>()
    private val requestScopes = HashMap<String, ApprovalScope>()
    private val responding = HashSet<String>()
    private val messageQueues = HashMap<String, JSONObject>()
    private val pendingQueueRemovals = HashSet<String>()
    private var editingQueueDraft: ComposerBinding? = null
    private var historyCursor: String? = null
    private var historyOlder = false
    private val historyMessageIds = HashSet<String>()
    private var renderScheduled = false
    private var snapshotRunning = false
    private var snapshotRequestVersion = 0
    private val detachedThreads = DetachedThreadState()
    private val handler = Handler(Looper.getMainLooper())
    private val contextByThread = mutableMapOf<String, String>()
    private val timers = mutableMapOf<ApprovalScope, ApprovalTimer>()
    private fun timerScope(id: String = activeTurnId) = ApprovalScope(currentAgent(), currentThreadId, id)
    private val elapsedTicker = object : Runnable {
        override fun run() {
            if (running && online && startedAt > 0) {
                val wait = timers[timerScope()]?.elapsed(android.os.SystemClock.elapsedRealtime())
                elapsedText.text = taskTime((System.currentTimeMillis() - startedAt).coerceAtLeast(0L), wait)
                handler.postDelayed(this, 1000)
            }
        }
    }
    private val snapshotTicker = object : Runnable {
        override fun run() { refreshSnapshot() }
    }

    private val replySpeech by lazy { ReplySpeech(this, ::toast) }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        store = DeviceStore(this)
        transfers = PhoneTransferUi(this, { device }, { client.takeIf { online && mainVisible } }, { info }, ::toast) {
            client?.retryDirectForShare() ?: connect()
        }
        appearance = ChatAppearance(this, ::applyAppearance)
        pendingBackgroundPicker = AppearanceArea.entries.firstOrNull { it.key == savedInstanceState?.getString("backgroundPicker") }
        attachmentStore = AttachmentStore(this)
        attachmentStore.cleanupStaleFiles()
        imageLoader = MessageImageLoader(this) {
            val attachments = info.optJSONObject("attachments")
            ImageEnvironment(
                "${device?.serverUrl.orEmpty().trimEnd('/')}\n${currentAgent()}", currentCwd, client,
                info.optBoolean("images"),
                attachments?.optBoolean("relayImages") == true,
                currentThreadId,
                attachments?.optBoolean("relayHistoryImages") == true,
                info.optBoolean("computerUseImages"),
            )
        }
        workspaceFiles = WorkspaceFileUi(this, { client }, { device }, { supportsFileDownloads() }) {
            if (::adapter.isInitialized) adapter.refreshFileCards()
        }
        Ui.configure(this, store.darkThemeMode.isDark(systemDark(resources.configuration)))
        devices = store.load()
        val selectedId = store.selectedId
        val selected = devices.firstOrNull { it.agentId == selectedId }
        // A removed device's conversation and pending attachments must not follow the fallback device.
        val deviceState = savedInstanceState.takeIf { selected != null }
        attachmentPickerKey = deviceState?.getString("attachmentPickerKey").orEmpty()
        attachmentCameraFile = deviceState?.getString("attachmentCameraFile").orEmpty()
        restoreThreadId = deviceState?.getString("threadId").orEmpty()
        device = selected ?: devices.firstOrNull()
        outboxOwnerAgentId = currentAgent()
        if (device == null) showPair() else showMain(reset = true)
        restoreModelChoice(deviceState)
        if (savedInstanceState == null) acceptExternalIntent(intent)
        else {
            @Suppress("DEPRECATION")
            val queued = savedInstanceState.getParcelableArrayList<Intent>("pendingShares")
            if (queued != null) pendingShares.addAll(queued)
        }
        ChatEntryPoints.registerShortcuts(this)
        if (Build.VERSION.SDK_INT < 33 && !store.legacySystemWarningShown) {
            store.legacySystemWarningShown = true
            styledDialog(
                MiuixDialog.Builder(this)
                    .setTitle("系统版本提示")
                    .setMessage("当前系统版本低于 Android 13，本应用可能无法完全兼容 Android 13 以下的系统，部分功能可能出现异常。建议将系统更新到 Android 13 或更高版本。")
                    .setPositiveButton("我知道了", null),
            )
        }
        lastUpdateCheckOkAt = savedInstanceState?.getLong("lastUpdateCheckOkAt", 0L) ?: 0L
        lastUpdateCheckAttemptAt = savedInstanceState?.getLong("lastUpdateCheckAttemptAt", 0L) ?: 0L
        val currentVersionCode = UpdateChecker.currentVersionCode(this)
        startupUpdate = versionInfoFromJson(savedInstanceState?.getString("startupUpdate"))
            ?.takeIf { it.isNewerThan(currentVersionCode) }
        pendingUpdate = versionInfoFromJson(savedInstanceState?.getString("pendingUpdate"))
            ?.takeIf { it.isNewerThan(currentVersionCode) }
        val savedConfirmation: Intent? = if (Build.VERSION.SDK_INT >= 33) {
            savedInstanceState?.getParcelable("pendingInstallConfirmIntent", Intent::class.java)
        } else {
            @Suppress("DEPRECATION")
            savedInstanceState?.getParcelable("pendingInstallConfirmIntent")
        }
        val savedConfirmInfo = versionInfoFromJson(savedInstanceState?.getString("pendingInstallConfirmInfo"))
        if (savedConfirmation != null && savedConfirmInfo != null) {
            pendingInstallConfirmation = PendingInstallConfirmation(
                savedConfirmInfo,
                savedConfirmation,
                savedInstanceState?.getInt("pendingInstallConfirmSession", -1) ?: -1,
                savedInstanceState?.getString("pendingInstallConfirmRequestId").orEmpty(),
            )
            updateInstallPhase = UpdateInstallPhase.HANDED_OFF
        }
        checkForUpdatesOnStartup()
    }

    override fun onStart() {
        super.onStart()
        TaskMonitor.stop(this)
        started = true
        appearance.start()
        if (mainVisible && client == null) connect()
        else if (mainVisible && online && !loaded && !bootstrapping) bootstrap()
        else if (mainVisible && online) {
            scheduleSnapshot()
            scheduleOutboxDrain()
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        acceptExternalIntent(intent)
    }
    override fun onResume() {
        super.onResume()
        applyTheme(resources.configuration)
        TaskMonitor.stop(this)
        resumed = true
        transfers.resume()
        DeviceRevokeJob.onFailure = ::showRevocationFailure
        showRevocationFailure()
        if (store.pendingRevocations().isNotEmpty()) DeviceRevokeJob.schedule(this)
        handler.postDelayed(modelRefresh, 180_000L)
        val pending = pendingUpdate
        if (pending != null && UpdateChecker.canInstall(this)) {
            pendingUpdate = null
            startUpdateDownload(pending)
        } else if (UpdateChecker.isAvailable && updateCall == null && updateDialog == null &&
            pendingInstallConfirmation == null && updateInstallPhase == UpdateInstallPhase.IDLE &&
            shouldRetryStartupUpdateCheck(lastUpdateCheckOkAt, lastUpdateCheckAttemptAt, System.currentTimeMillis())
        ) {
            checkForUpdatesOnStartup()
        }
        showStartupUpdateIfReady()
        offerPendingInstallConfirmation()
        reviewSharedDraft()
        if (mainVisible) updateControls()
        refreshClipboard()
    }
    override fun onPause() {
        if (mainVisible) rememberReading()
        resumed = false
        transfers.pause()
        DeviceRevokeJob.onFailure = null
        handler.removeCallbacks(modelRefresh)
        if (mainVisible && !isChangingConfigurations) {
            val activeThreads = mutableSetOf<String>()
            if (TaskMonitor.enabled(this, currentAgent())) {
                activeThreads.addAll(threadList.activeIds)
                if (running && currentThreadId.isNotEmpty()) activeThreads.add(currentThreadId)
            }
            TaskMonitor.start(this, currentAgent(), activeThreads.associateWith {
                if (it == currentThreadId && running) activeTurnId else threadList.activeTurn(it)
            }, client?.takeIf { online && !isFinishing && keepDirect(it) })
        }
        super.onPause()
    }
    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus) {
            showStartupUpdateIfReady()
            refreshClipboard()
            client?.checkClipboard()
        }
    }
    override fun onStop() {
        started = false
        appearance.stop()
        finishBackGesture(commit = false)
        replySpeech.stop()
        workspaceFiles.activityStopped()
        saveDraft()
        devicePopup?.dismiss()
        handler.removeCallbacks(snapshotTicker)
        if (!TaskMonitor.holding(client) || client?.let(::keepDirect) != true) disconnect()
        super.onStop()
    }
    override fun onDestroy() {
        appearance.close()
        pairOperation++
        cancelPairRequest()
        pairCall = null
        transfers.destroy()
        referenceSearch?.dismiss()
        searchDialog?.dismiss()
        configSheet?.dismiss()
        shareDialog?.dismiss()
        settingsPage?.dismiss()
        settingsPage = null
        selectionDialog?.dismiss()
        selectionDialog = null
        attachmentSheet?.dismiss()
        markupDialog?.dismiss()
        if (backCallbackRegistered) {
            SystemBackCompat.unregister(this, backCallback)
        }
        cancelUpdateOperation()
        cancelPairRequest()
        installConfirmDialog?.dismiss()
        installConfirmDialog = null
        if (!isChangingConfigurations) pendingUpdate = null
        if (client != null) disconnect()
        handler.removeCallbacksAndMessages(null)
        replySpeech.close()
        imageLoader.close()
        workspaceFiles.close()
        super.onDestroy()
    }
    override fun onSaveInstanceState(outState: Bundle) {
        pendingBackgroundPicker?.let { outState.putString("backgroundPicker", it.key) }
        saveDraft()
        outState.putString("threadId", currentThreadId)
        explicitModelChoice?.let { choice ->
            outState.putString("modelChoiceThread", choice.threadId)
            outState.putString("modelChoiceProvider", choice.providerId)
            outState.putString("modelChoiceModel", choice.model)
            outState.putString("modelChoiceEffort", choice.effort)
        }
        outState.putString("attachmentPickerKey", attachmentPickerKey)
        outState.putString("attachmentCameraFile", attachmentCameraFile)
        outState.putParcelableArrayList("pendingShares", ArrayList(pendingShares))
        outState.putLong("lastUpdateCheckOkAt", lastUpdateCheckOkAt)
        outState.putLong("lastUpdateCheckAttemptAt", lastUpdateCheckAttemptAt)
        startupUpdate?.let { outState.putString("startupUpdate", versionInfoToJson(it)) }
        pendingUpdate?.let { outState.putString("pendingUpdate", versionInfoToJson(it)) }
        pendingInstallConfirmation?.let { pending ->
            outState.putParcelable("pendingInstallConfirmIntent", pending.confirmation)
            outState.putInt("pendingInstallConfirmSession", pending.sessionId)
            outState.putString("pendingInstallConfirmRequestId", pending.requestId)
            outState.putString("pendingInstallConfirmInfo", versionInfoToJson(pending.info))
        }
        super.onSaveInstanceState(outState)
    }

    private fun showPair() {
        closeTransfers()
        settingsPage?.dismiss()
        settingsPage = null
        pairOperation++
        cancelPairRequest()
        pairCall = null
        invalidateBackPreview()
        saveDraft()
        workspaceFiles.closeManager()
        disconnect()
        mainVisible = false
        if (mainBuilt) {
            sidebarOpen = false
            updateSidebarAccessibility()
            mainRoot.stopSidebarSwipe()
            sidebar.animate().cancel()
            sidebarShade.animate().cancel()
            drawSidebar(-sidebar.layoutParams.width.toFloat())
        }
        renderPairPage()
    }

    private fun renderPairPage() {
        val scroll = ScrollView(this).apply { isFillViewport = true; setBackgroundColor(Ui.BACKGROUND) }
        val outer = Ui.column(this).apply {
            setPadding(Ui.dp(context, 20), Ui.dp(context, 40), Ui.dp(context, 20), Ui.dp(context, 24))
            gravity = Gravity.CENTER
        }
        scroll.addView(outer)
        val card = Ui.column(this).apply {
            setPadding(Ui.dp(context, 24), Ui.dp(context, 26), Ui.dp(context, 24), Ui.dp(context, 24))
            background = Ui.rounded(Ui.BACKGROUND, Ui.dp(context, 20).toFloat(), Ui.BORDER)
        }
        outer.addView(card, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        val brand = Ui.column(this, false).apply { gravity = Gravity.CENTER_VERTICAL }
        val mark = FrameLayout(this).apply {
            background = Ui.rounded(Ui.SURFACE, Ui.dp(context, 12).toFloat(), Ui.BORDER)
            addView(IconView(context, "terminal", Ui.TEXT), FrameLayout.LayoutParams(Ui.dp(context, 24), Ui.dp(context, 24), Gravity.CENTER))
        }
        brand.addView(mark, LinearLayout.LayoutParams(Ui.dp(this, 43), Ui.dp(this, 43)))
        val names = Ui.column(this).apply { setPadding(Ui.dp(context, 12), 0, 0, 0) }
        names.addView(Ui.text(this, "CodexRM", 20f, bold = true))
        names.addView(Ui.text(this, "REMOTE WORKSPACE", 12f, Ui.DIM))
        brand.addView(names)
        card.addView(brand)
        card.addView(Ui.text(this, "连接你的电脑", 24f).apply { setPadding(0, Ui.dp(context, 28), 0, Ui.dp(context, 8)) })
        card.addView(Ui.text(this, "扫描连接器显示的二维码自动配对，或输入一次性配对码。", 13f, Ui.MUTED).apply {
            setLineSpacing(0f, 1.4f); setPadding(0, 0, 0, Ui.dp(context, 22))
        })
        card.addView(Ui.button(this, "扫描二维码", primary = true) {
            startActivityForResult(Intent(this, ScannerActivity::class.java), 42)
        }, matchWidth())
        card.addView(Ui.text(this, "设备配对码 / 完整配对链接", 12f, Ui.MUTED).apply { setPadding(0, Ui.dp(context, 22), 0, Ui.dp(context, 7)) })
        val code = Ui.boxInput(this, "rm2.?").apply {
            typeface = android.graphics.Typeface.MONOSPACE
            gravity = Gravity.CENTER
        }
        codeInput = code
        card.addView(code, matchWidth())
        val server = Ui.boxInput(this, "服务器地址（手动配对码需要）").apply { setText(store.lastServer); textSize = 12f }
        serverInput = server
        card.addView(server, matchWidth(top = 9))
        val error = Ui.text(this, pairMessage, 12f, Ui.DANGER).apply {
            visibility = if (pairMessage.isEmpty() || pairCall != null) View.GONE else View.VISIBLE
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_ASSERTIVE
        }
        pairError = error
        card.addView(error, matchWidth(top = 8))
        val submit = Ui.button(this, getString(if (pairCall == null) R.string.pair_connect else R.string.pair_connecting)) { submitManualPair() }.apply {
            isEnabled = pairCall == null
        }
        pairSubmit = submit
        card.addView(submit, matchWidth(top = 10))
        card.addView(Ui.text(this, "配对码有效期 10 分钟，仅可使用一次。\n只有完成配对的设备才能访问这台电脑。", 12f, Ui.DIM).apply {
            gravity = Gravity.CENTER; setLineSpacing(0f, 1.4f); setPadding(0, Ui.dp(context, 22), 0, 0)
        })
        if (devices.any { it.agentId !in expiredAgentIds }) card.addView(Ui.button(this, "返回设备") { showMain() }, matchWidth(top = 12))
        card.addView(Ui.button(this, "设置") { showAppSettings() }, matchWidth(top = 8))
        Ui.applyWindowInsets(scroll)
        pairPage = scroll
        setContentView(FrameLayout(this).apply { addView(scroll, backPageParams()) })
        updateBackHandling()
    }

    private fun submitManualPair() {
        try { pair(PairingLink.parse(codeInput?.text?.toString().orEmpty(), serverInput?.text?.toString().orEmpty())) }
        catch (error: Exception) { showPairError(error.message ?: getString(R.string.pair_invalid)) }
    }

    private fun cancelPairRequest() {
        pairCall?.cancel()
        cancelPairVerification?.invoke()
        cancelPairVerification = null
    }

    private fun pair(data: PairingData) {
        val invitation = try { SecureInvitation.parse(data.code) } catch (error: IllegalArgumentException) {
            showPairError(error.message ?: getString(R.string.pair_invalid))
            return
        }
        if (!NativeP2P.available) {
            showPairError(getString(R.string.pair_secure_unavailable))
            return
        }
        connectPair(data.serverUrl, invitation)
    }

    private fun connectPair(serverUrl: String, invitation: SecureInvitation) {
        cancelPairRequest()
        val operation = ++pairOperation
        pairSubmit?.isEnabled = false
        pairSubmit?.text = getString(R.string.pair_connecting)
        pairError?.visibility = View.GONE
        fun finishPairRequest() {
            pairSubmit?.isEnabled = true
            pairSubmit?.text = getString(R.string.pair_connect)
            pairCall = null
            cancelPairVerification = null
        }
        val body = JSONObject()
            .put("route", invitation.route)
            .put("clientName", "${Build.MANUFACTURER} ${Build.MODEL}".trim().take(80))
            .put("deviceType", "android")
        pairCall = Network.request(serverUrl, "/api/v2/client/route", body = body) { result, error ->
            if (isDestroyed || operation != pairOperation) return@request
            if (error != null || result == null) {
                finishPairRequest()
                showPairError(pairingClaimErrorMessage(error, getString(R.string.pair_failed)))
                return@request
            }
            val routed = try { Device.fromClaim(serverUrl, result) } catch (exception: Exception) {
                finishPairRequest()
                showPairError(exception.message ?: getString(R.string.pair_invalid_response))
                return@request
            }
            cancelPairVerification = verifySecurePairing(routed, invitation) { key, failure ->
                if (isDestroyed || operation != pairOperation) return@verifySecurePairing
                finishPairRequest()
                if (key == null) {
                    Network.request(routed.serverUrl, "/api/v1/client/revoke", routed.token, JSONObject()) { _, _ -> }
                    showPairError(failure ?: getString(R.string.pair_verification_failed))
                    return@verifySecurePairing
                }
                val paired = routed.copy(secureKey = key)
                expiredAgentIds.remove(paired.agentId)
                val old = devices.firstOrNull { it.agentId == paired.agentId }
                paired.alias = old?.alias.orEmpty()
                if (old != null && quotaKey(old) != quotaKey(paired)) quotaPrefs.edit().remove(quotaKey(old)).apply()
                devices.removeAll { it.agentId == paired.agentId }; devices.add(0, paired)
                store.save(devices); store.selectedId = paired.agentId; store.lastServer = paired.serverUrl
                disconnect()
                device = paired; pairMessage = ""; restoreThreadId = ""
                if (old != null && old.token != paired.token) Network.request(old.serverUrl, "/api/v1/client/revoke", old.token, JSONObject()) { _, _ -> }
                toast(getString(R.string.pair_success, paired.displayName))
                settingsPage?.dismiss()
                settingsPage = null
                showMain(reset = true)
            }
        }
    }

    private fun showPairError(message: String) {
        pairMessage = message; pairError?.text = message; pairError?.visibility = View.VISIBLE
    }

    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (workspaceFiles.onActivityResult(requestCode, resultCode, data)) {
            settingsPage?.refreshActionSummaries()
            return
        }
        if (requestCode == PICK_APPEARANCE_IMAGE) {
            val area = pendingBackgroundPicker
            pendingBackgroundPicker = null
            val uri = data?.data
            if (area != null && uri != null && resultCode == RESULT_OK) {
                if (settingsPage?.isShowing != true) showAppSettings()
                settingsPage?.cropLocalImage(area, uri)
            }
            return
        }
        if (requestCode == PICK_COMPOSER_ATTACHMENT) {
            receiveAttachments(resultCode, data)
            return
        }
        if (requestCode != 42 || resultCode != RESULT_OK) return
        try { pair(PairingLink.parse(data?.getStringExtra(ScannerActivity.EXTRA_TEXT).orEmpty(), store.lastServer)) }
        catch (error: Exception) { showPairError(error.message ?: "二维码内容无效") }
    }

    private fun showMain(reset: Boolean = false) {
        invalidateBackPreview()
        if (reset) { closeTransfers(); disconnect() }
        if (!mainBuilt) buildMain()
        else if (mainThemeDark != Ui.dark) rebuildMainForTheme()
        mainVisible = true
        pairPage = null
        setContentView(mainRoot)
        device = devices.firstOrNull { it.agentId == store.selectedId && it.agentId !in expiredAgentIds }
            ?: devices.firstOrNull { it.agentId !in expiredAgentIds }.also { store.selectedId = it?.agentId.orEmpty() }
        if (device == null) { showPair(); return }
        outboxOwnerAgentId = currentAgent()
        if (reset) {
            resetConversation()
            val id = restoreThreadId.ifEmpty { conversationPrefs.getString("last:${currentAgent()}", "").orEmpty() }
            if (id.isNotEmpty()) openCachedThread(id)
        }
        renderDevices(); renderWorkspaces(); updateControls()
        updateBackHandling()
        reviewSharedDraft()
        if (started) connect()
    }

    private fun buildMain() = buildMain(null)

    private fun buildMain(existingAdapter: MessageAdapter?) {
        closeQuota()
        mainBuilt = true
        mainThemeDark = Ui.dark
        sidebarOpen = false
        devicesExpanded = false
        devicePopup?.dismiss()
        adapter = existingAdapter ?: MessageAdapter(this, imageLoader, { file, done ->
            workspaceFiles.size(RemoteFile(currentCwd, currentThreadId, file.path), done)
        }, ::openMessageFile, { file ->
            workspaceFiles.isDownloaded(RemoteFile(currentCwd, currentThreadId, file.path))
        }, ::showAsyncQuestions, ::asyncQuestionStatus, { message -> replySpeech.toggle(message.id, message.displayText) },
            ::loadVisualization, ::showPendingSend)
        updateDirectFiles()
        mainRoot = SidebarSwipeLayout(
            this,
            canOpenSidebar = { mainVisible && quotaOverlay == null && !sidebarOpen && !readingMode && transferPage == null },
            startSidebarDrag = {
                sidebar.animate().cancel()
                sidebarShade.animate().cancel()
                sidebar.translationX
            },
            moveSidebar = ::drawSidebar,
            finishSidebarDrag = { open -> if (open) openSidebar() else closeSidebar() },
            canOpenQuota = { mainVisible && !sidebarOpen && quotaOverlay == null && transferPage == null && device?.let(::isAgyDevice) == true },
            openQuota = ::showQuota,
        ).apply {
            setBackgroundColor(Ui.BACKGROUND)
        }
        Ui.applyWindowInsets(mainRoot)
        contentRoot = Ui.column(this)
        chatSurface = ChatHeaderSurface(this, contentRoot)
        mainRoot.addView(chatSurface, FrameLayout.LayoutParams(-1, -1))
        chatSurface.addHeader(buildTopbar())
        val body = Ui.column(this)
        chatBody = body
        contentRoot.addView(body, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))
        welcome = ScrollView(this).apply {
            isFillViewport = true
            isVerticalScrollBarEnabled = false
            val greeting = Ui.column(context).apply {
                gravity = Gravity.CENTER_VERTICAL
                setPaddingRelative(Ui.dp(context, 28), Ui.dp(context, 16), Ui.dp(context, 28), Ui.dp(context, 16))
                addView(Ui.text(context, "接下来做什么？", 30f).apply {
                    isAccessibilityHeading = true
                }, matchWidth(bottom = 10))
                welcomeDescription = Ui.text(context, "连接电脑后即可发送任务", 14f, Ui.MUTED).apply {
                    accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
                }
                addView(welcomeDescription, matchWidth(bottom = 12))
                welcomePrimary = Ui.button(context, "开始输入", primary = true) { performHomeAction(HomeAction.START_INPUT) }
                welcomePrimary.visibility = View.GONE
                addView(welcomePrimary, matchWidth(top = 4))
                welcomeSecondary = Ui.button(context, "选择设备") { performHomeAction(HomeAction.CHOOSE_DEVICE) }
                welcomeSecondary.visibility = View.GONE
                addView(welcomeSecondary, matchWidth(top = 8))
            }
            addView(greeting, FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        }
        val transcript = Ui.column(this)
        diffButton = Ui.text(this, "查看改动", 13f, Ui.GREEN).apply {
            gravity = Gravity.CENTER
            visibility = View.GONE
            setOnClickListener { showConversationDiff() }
        }
        body.addView(diffButton, LinearLayout.LayoutParams(-1, Ui.dp(this, 40)))
        transcript.addView(welcome, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
        messageList = ChatListView(this).apply {
            divider = null; dividerHeight = 0; cacheColorHint = Color.TRANSPARENT; selector = Ui.rounded(Color.TRANSPARENT, 0f)
            clipToPadding = false; setStackFromBottom(true)
            // Check the last row's bottom before relayout, including growth within a long reply.
            transcriptMode = ListView.TRANSCRIPT_MODE_NORMAL
            adapter = this@MainActivity.adapter
            setPadding(Ui.dp(context, Ui.CHAT_LIST_GUTTER), Ui.dp(context, 8), Ui.dp(context, Ui.CHAT_LIST_GUTTER), 0)
            setOnItemLongClickListener { _, _, position, _ ->
                val message = this@MainActivity.adapter.getItem(position)
                if (outbox.get(message.id) != null) showPendingSend(message.id)
                else showMessageActions(message)
                true
            }
        }
        val list = messageList
        val messageAdapter = adapter
        messageAdapter.onStreamRendered = { id -> messageAdapter.refreshReply(list, id) }
        val messagePane = FrameLayout(this)
        messagePane.addView(messageList, FrameLayout.LayoutParams(-1, -1))
        latestButton = Ui.button(this, "↓ 最新消息") { jumpToLatest() }.apply { visibility = View.GONE }
        searchReturn = Ui.button(this, "返回搜索结果") { searchConversation() }.apply {
            visibility = if (returningToSearch) View.VISIBLE else View.GONE
        }
        messagePane.addView(Ui.column(this, false).apply {
            addView(searchReturn)
            addView(latestButton)
        }, FrameLayout.LayoutParams(-2, -2, Gravity.BOTTOM or Gravity.CENTER_HORIZONTAL).apply {
            bottomMargin = Ui.dp(this@MainActivity, 12)
        })
        messageList.setOnScrollListener(object : android.widget.AbsListView.OnScrollListener {
            override fun onScrollStateChanged(view: android.widget.AbsListView?, scrollState: Int) {
                if (scrollState == 0 && view === messageList && messageList.canScrollVertically(1)) rememberReading()
            }
            override fun onScroll(view: android.widget.AbsListView?, first: Int, visible: Int, total: Int) {
                latestButton.visibility = if (visible > 0 && messageList.canScrollVertically(1)) View.VISIBLE else View.GONE
                if (first == 0 && visible > 0 && historyCursor != null) loadOlderTurns()
            }
        })
        transcript.addView(messagePane, LinearLayout.LayoutParams(-1, -1))
        body.addView(transcript, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))
        buildComposer(body)
        buildSidebar()
        applyAppearance()
        applyReadingMode(resources.configuration)
    }

    override fun onConfigurationChanged(newConfig: Configuration) {
        super.onConfigurationChanged(newConfig)
        applyTheme(newConfig)
        if (mainBuilt) applyReadingMode(newConfig)
    }

    private fun applyReadingMode(config: Configuration) {
        val compactLandscape = config.orientation == Configuration.ORIENTATION_LANDSCAPE &&
            config.smallestScreenWidthDp in 1 until 600
        val enabled = compactLandscape
        val changed = enabled != readingMode
        readingMode = enabled
        updateTopbarLayout()
        composerZone.visibility = if (enabled) View.GONE else View.VISIBLE
        if (changed && enabled) {
            composer.clearFocus()
            if (sidebarOpen) closeSidebar()
            WindowCompat.getInsetsController(window, mainRoot).hide(WindowInsetsCompat.Type.ime())
        }
    }

    private fun buildTopbar(forTransfers: Boolean = false): LinearLayout {
        val pill = Ui.dp(this, ChatHeaderSurface.PILL_DP)
        val gap = Ui.dp(this, 6)
        val bar = Ui.column(this, false).apply {
            gravity = Gravity.CENTER_VERTICAL
            val inset = Ui.dp(context, 8)
            setPaddingRelative(inset, 0, inset, 0)
            // Prevent a tap in the gaps from activating a message under the header.
            setOnTouchListener { _, _ -> true }
        }
        val navigation = Ui.iconButton(this,
            if (forTransfers) "back" else "menu-minimal",
            if (forTransfers) "返回聊天" else "打开侧栏",
        ) {
            if (forTransfers) closeTransfers() else toggleSidebar()
        }.apply {
            background = ChatHeaderSurface.pillBackground(context)
            (getChildAt(0) as IconView).setColor(Ui.TEXT)
        }
        bar.addView(navigation, LinearLayout.LayoutParams(pill, pill))
        val title = Ui.text(this, if (forTransfers) "文件传输助手" else "CodexRM", 16f, bold = true).apply {
            isSingleLine = true
            includeFontPadding = false
            ellipsize = android.text.TextUtils.TruncateAt.END
        }
        val status = Ui.text(this, "", 12f, Ui.MUTED).apply {
            if (forTransfers) visibility = View.GONE
            isSingleLine = true
            includeFontPadding = false
            ellipsize = android.text.TextUtils.TruncateAt.END
        }
        val avatar = IconView(this, if (forTransfers) "transfer" else "terminal", if (Ui.dark) 0xffbadcff.toInt() else 0xff254d72.toInt()).apply {
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        val identity = Ui.column(this, false).apply {
            gravity = Gravity.CENTER_VERTICAL
            val avatarPad = Ui.dp(context, 7)
            setPaddingRelative(avatarPad, 0, Ui.dp(context, 12), 0)
            background = ChatHeaderSurface.pillBackground(context)
            if (!forTransfers) setOnClickListener { renameCurrentThread() }
            addView(FrameLayout(context).apply {
                addView(avatar, FrameLayout.LayoutParams(Ui.dp(context, 19), Ui.dp(context, 19), Gravity.CENTER))
                background = Ui.rounded(if (Ui.dark) 0xff304d68.toInt() else 0xffdcebf9.toInt(), Ui.dp(context, 17).toFloat())
            }, LinearLayout.LayoutParams(Ui.dp(context, 34), Ui.dp(context, 34)))
            addView(Ui.column(context).apply {
                gravity = Gravity.CENTER_VERTICAL
                addView(title, LinearLayout.LayoutParams(-1, -2))
                addView(status, LinearLayout.LayoutParams(-1, -2))
            }, LinearLayout.LayoutParams(0, -1, 1f).apply { marginStart = Ui.dp(context, 8) })
        }
        bar.addView(identity, LinearLayout.LayoutParams(0, pill, 1f).apply { marginStart = gap; marginEnd = gap })
        val menu = Ui.iconButton(this, "more-vertical", "顶栏更多操作", onClick = ::showTopbarMenu).apply {
            background = ChatHeaderSurface.pillBackground(context)
            (getChildAt(0) as IconView).setColor(Ui.TEXT)
        }
        bar.addView(menu, LinearLayout.LayoutParams(pill, pill))
        if (!forTransfers) {
            topbar = bar
            topbarIdentity = identity
            topbarAvatar = avatar
            topbarTitle = title
            topbarStatus = status
            topbarMenu = menu
        }
        return bar
    }

    private fun showTopbarMenu(anchor: View) {
        ChatCommandPopup.show(anchor, buildList {
            add(ChatCommand("chat-plus", "新会话", "开始一段独立的对话") { newChat(showKeyboard = true) })
            if (transferPage == null && currentThreadId.isNotEmpty()) {
                add(ChatCommand("search", "搜索当前会话", "搜索正文并跳到匹配消息", ::searchConversation))
                add(ChatCommand("eye", if (adapter.finalOnly) "显示完整过程" else "只看最终回复",
                    if (adapter.finalOnly) "展开思考和工具执行记录" else "保留提问和最终答复", ::toggleFinalOnly))
                if (bookmark() != null) add(ChatCommand("left", "回到上次阅读位置", "继续阅读之前的消息", ::returnToReading))
            }
            if (transferPage == null) {
                add(ChatCommand("transfer", "文件传输助手", "与当前设备互传文件") { openTransfers() })
            }
            add(ChatCommand("monitor", "选择设备", device?.displayName?.ifBlank { "切换已配对设备" } ?: "切换已配对设备") {
                showDevices(anchor)
            })
            add(ChatCommand("info", "连接状态", "查看当前设备的连接详情") {
                if (activeConnectionStatus() == null) showConnectionActions() else showConnectionDetails()
            })
        }, below = true)
    }

    private fun updateTopbarLayout() {
        val visible = !readingMode
        topbar.visibility = if (visible) View.VISIBLE else View.GONE
        val headerHeight = if (visible) Ui.dp(this, ChatHeaderSurface.HEIGHT_DP) else 0
        val hasDiffBanner = diffButton.visibility == View.VISIBLE
        chatBody.setPadding(0, if (hasDiffBanner) headerHeight else 0, 0, 0)
        welcome.setPadding(0, if (hasDiffBanner) 0 else headerHeight, 0, 0)
        val listTop = Ui.dp(this, 8) + if (hasDiffBanner) 0 else headerHeight
        if (messageList.paddingTop != listTop) {
            messageList.setPadding(messageList.paddingLeft, listTop, messageList.paddingRight, messageList.paddingBottom)
        }
    }

    private fun buildComposer(body: LinearLayout) {
        val zone = Ui.column(this).apply {
            val gutter = Ui.dp(context, Ui.CHAT_GUTTER)
            setPadding(gutter, Ui.dp(context, 8), gutter, Ui.dp(context, 2))
        }
        composerZone = zone
        connectionNotice = Ui.text(this, "", 12f, Ui.MUTED).apply {
            visibility = View.GONE
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
        }
        zone.addView(connectionNotice, matchWidth(bottom = 8))
        bootstrapArea = Ui.column(this).apply {
            visibility = View.GONE
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
        }
        zone.addView(bootstrapArea, matchWidth())
        outboxArea = Ui.column(this).apply {
            visibility = View.GONE
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
        }
        zone.addView(outboxArea, matchWidth())
        approvalScroll = object : ScrollView(this) {
            override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
                // Leave space for the transcript and composer when several cards are pending.
                val maxHeight = Ui.dp(context, (resources.configuration.screenHeightDp / 3).coerceIn(144, 300))
                val mode = View.MeasureSpec.getMode(heightMeasureSpec)
                val bound = if (mode == View.MeasureSpec.UNSPECIFIED) maxHeight else
                    minOf(maxHeight, View.MeasureSpec.getSize(heightMeasureSpec))
                super.onMeasure(widthMeasureSpec, if (mode == View.MeasureSpec.EXACTLY) heightMeasureSpec else
                    View.MeasureSpec.makeMeasureSpec(bound, View.MeasureSpec.AT_MOST))
            }
        }.apply { visibility = View.GONE; isFillViewport = false }
        approvalArea = Ui.column(this).apply {
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_ASSERTIVE
        }
        approvalScroll.addView(approvalArea)
        zone.addView(approvalScroll, matchWidth())
        queueArea = Ui.column(this).apply {
            visibility = View.GONE
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
        }
        zone.addView(queueArea, matchWidth())
        activityRow = Ui.column(this, false).apply {
            gravity = Gravity.CENTER_VERTICAL
            setPadding(Ui.dp(context, 4), 0, Ui.dp(context, 4), Ui.dp(context, 10))
            visibility = View.GONE
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
            addView(Ui.dot(context, Ui.GREEN, 5), LinearLayout.LayoutParams(Ui.dp(context, 5), Ui.dp(context, 5)))
            activityText = Ui.text(context, "Codex 正在处理", 12f, Ui.MUTED).apply { setPadding(Ui.dp(context, 8), 0, 0, 0) }
            addView(activityText, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            elapsedText = Ui.text(context, "", 12f, Ui.DIM); addView(elapsedText)
        }
        zone.addView(activityRow, matchWidth())
        val composerCard = Ui.column(this).apply {
            setPadding(Ui.dp(context, 5), Ui.dp(context, 4), Ui.dp(context, 5), Ui.dp(context, 4))
            background = Ui.rounded(TelegramChatStyle.composer, Ui.dp(context, 26).toFloat(), Ui.BORDER)
        }
        attachmentStatus = Ui.text(this, "", 12f, Ui.MUTED).apply {
            visibility = View.GONE
            maxLines = 2
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
        }
        composerCard.addView(attachmentStatus, matchWidth())
        attachmentRows = Ui.column(this, false)
        attachmentScroll = HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false; visibility = View.GONE
            addView(attachmentRows)
        }
        composerCard.addView(attachmentScroll, matchWidth(bottom = 4))
        composer = Ui.input(this, "输入消息", multiLine = true).apply {
            setHintTextColor(Ui.MUTED); minHeight = Ui.dp(context, 46); maxHeight = Ui.dp(context, 200)
            background = null; textSize = 16f; setPadding(Ui.dp(context, 10), Ui.dp(context, 7), Ui.dp(context, 10), Ui.dp(context, 4))
            filters = arrayOf(android.text.InputFilter.LengthFilter(200000))
            contentDescription = "消息输入，回车换行"
            imeOptions = EditorInfo.IME_ACTION_NONE or EditorInfo.IME_FLAG_NO_ENTER_ACTION
        }
        ViewCompat.setOnReceiveContentListener(composer, arrayOf("image/*")) { _, payload ->
            val parts = payload.partition { it.uri?.scheme == "content" && it.text == null && it.intent == null }
            val images = parts.first ?: return@setOnReceiveContentListener payload
            when {
                !attachButton.isEnabled -> toast("当前无法添加图片，请稍后重试")
                !online || !loaded -> toast("设备尚未连接或正在同步")
                !info.has("attachments") -> toast("请更新本地 Agent 以支持图片")
                else -> {
                    val uris = images.clip.let { clip -> (0 until minOf(10, clip.itemCount)).map { clip.getItemAt(it).uri } }.distinct()
                    // Keep the payload and any temporary IME grant alive until the copies finish.
                    stageAttachments(attachmentDraftKey(), uris) { java.lang.ref.Reference.reachabilityFence(payload) }
                }
            }
            parts.second
        }
        composer.doAfterTextChanged {
            if (!applyingComposerText) composerEditVersion++
            updateSendState()
        }
        composer.setOnKeyListener { _, key, event ->
            if (key != KeyEvent.KEYCODE_ENTER || event.isShiftPressed) return@setOnKeyListener false
            val command = PlanCommand.parse(composer.text.toString()) ?: return@setOnKeyListener false
            if (event.action == KeyEvent.ACTION_DOWN && event.repeatCount == 0 &&
                (sendButton.isEnabled || command.prompt.isEmpty() && modeButton.isEnabled)) sendMessage(false)
            true
        }
        val primary = Ui.column(this, false).apply { gravity = Gravity.BOTTOM }
        val menu = Ui.text(this, "☰ 菜单", 13f, Color.WHITE, true).apply {
            gravity = Gravity.CENTER
            contentDescription = "菜单"
            minimumHeight = Ui.dp(context, 48)
            setPaddingRelative(Ui.dp(context, 12), 0, Ui.dp(context, 12), 0)
            isFocusable = true
            background = Ui.ripple(TelegramChatStyle.accent, Ui.dp(context, 24).toFloat())
            setOnClickListener { showChatMenu(this) }
        }
        primary.addView(menu, LinearLayout.LayoutParams(-2, -2))
        primary.addView(composer, LinearLayout.LayoutParams(0, -2, 1f))
        attachButton = Ui.iconButton(this, "paperclip", "添加文件或图片") { showAttachmentSheet() }
        primary.addView(attachButton, LinearLayout.LayoutParams(Ui.dp(this, 48), Ui.dp(this, 48)))
        sendButton = circleButton("send", "发送消息") { sendMessage(false) }
        stopButton = circleButton("stop", "停止任务") { stopTurn() }.apply { visibility = View.GONE }
        val sendSlot = FrameLayout(this).apply {
            addView(sendButton, FrameLayout.LayoutParams(-1, -1))
            addView(stopButton, FrameLayout.LayoutParams(-1, -1))
        }
        primary.addView(sendSlot, LinearLayout.LayoutParams(Ui.dp(this, 48), Ui.dp(this, 48)))
        val toolbar = Ui.column(this, false).apply { gravity = Gravity.CENTER_VERTICAL }
        modelButton = Ui.text(this, InteractionCopy.composerModelLabel(null), 16f).apply {
            isSingleLine = true
            gravity = Gravity.CENTER_VERTICAL or Gravity.END
            setWidth(Ui.dp(context, 80))
            ellipsize = android.text.TextUtils.TruncateAt.END
            setPaddingRelative(Ui.dp(context, 6), 0, Ui.dp(context, 6), 0)
            background = Ui.ripple(Color.TRANSPARENT, Ui.dp(context, 23).toFloat())
            setOnClickListener { showConfiguration() }
        }
        modeButton = Ui.text(this, "计划模式 ×", 13f, TelegramChatStyle.accent, true).apply {
            visibility = View.GONE
            contentDescription = "退出计划模式"
            gravity = Gravity.CENTER
            setPaddingRelative(Ui.dp(context, 12), 0, Ui.dp(context, 12), 0)
            background = Ui.ripple(TelegramChatStyle.composer, Ui.dp(context, 16).toFloat())
            isFocusable = true
            setOnClickListener {
                val slash = PlanCommand.isMenuPrefix(composer.text.toString())
                if (setComposerMode(ComposerMode.DEFAULT) && slash) {
                    setComposerText("")
                    saveDraft()
                }
            }
        }
        toolbar.addView(modeButton, LinearLayout.LayoutParams(-2, Ui.dp(this, 48)))
        // The model slot flexes around the active-mode chip and resume action.
        val modelSlot = FrameLayout(this).apply {
            addView(modelButton, FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.MATCH_PARENT, Gravity.END,
            ))
        }
        toolbar.addView(modelSlot, LinearLayout.LayoutParams(0, Ui.dp(this, 48), 1f))
        continueButton = circleButton("play", "继续中断的任务") { continueTurn() }.apply { visibility = View.GONE }
        toolbar.addView(continueButton, LinearLayout.LayoutParams(Ui.dp(this, 48), Ui.dp(this, 48)).apply { marginStart = Ui.dp(this@MainActivity, 4) })
        zone.addView(toolbar, matchWidth())
        composerCard.addView(primary, matchWidth())
        sendHint = Ui.text(this, "", 12f, Ui.MUTED).apply {
            visibility = View.GONE
            maxLines = 2
            setPadding(Ui.dp(context, 4), Ui.dp(context, 4), Ui.dp(context, 4), 0)
            accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
        }
        composerCard.addView(sendHint, matchWidth())
        closeCodexDesktopButton = Ui.button(this, "关闭桌面 Codex") { confirmCodexDesktopClose() }.apply {
            visibility = View.GONE
        }
        composerCard.addView(closeCodexDesktopButton, matchWidth(top = 4))
        zone.addView(composerCard, matchWidth())
        val meta = Ui.column(this, false).apply { gravity = Gravity.CENTER_VERTICAL; setPadding(Ui.dp(context, 4), Ui.dp(context, 2), Ui.dp(context, 4), 0) }
        cwdLabel = Ui.text(this, "点击设置工作目录", 12f, Ui.MUTED).apply {
            maxLines = 1
            ellipsize = android.text.TextUtils.TruncateAt.MIDDLE
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        workspaceButton = Ui.column(this, false).apply {
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = Ui.dp(context, 48)
            isFocusable = true
            background = Ui.ripple(Color.TRANSPARENT, Ui.dp(context, 6).toFloat())
            setPadding(Ui.dp(context, 4), 0, Ui.dp(context, 12), 0)
            addView(cwdLabel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            addView(IconView(context, "chevron", Ui.MUTED), LinearLayout.LayoutParams(Ui.dp(context, 24), Ui.dp(context, 24)))
            setOnClickListener { showWorkspaceChoices() }
            setOnLongClickListener { openWorkspaceFiles(currentCwd, currentThreadId) }
        }
        meta.addView(workspaceButton, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        workspaceFilesButton = Ui.iconButton(this, "folder", "电脑文件管理") {
            openWorkspaceFiles(currentCwd, currentThreadId, startAtComputer = true)
        }.apply { visibility = View.GONE }
        meta.addView(workspaceFilesButton)
        // Keep workspace actions accessible from the configuration sheet; avoid a redundant footer.
        zone.addView(meta, matchWidth())
        meta.visibility = View.GONE
        body.addView(zone, matchWidth())
        refreshModelChoices()
    }

    private fun circleButton(icon: String, description: String, click: () -> Unit): FrameLayout = FrameLayout(this).apply {
        contentDescription = description; isClickable = true; isFocusable = true
        background = Ui.ripple(if (icon == "send") TelegramChatStyle.accent else Ui.TEXT, Ui.dp(context, 24).toFloat())
        addView(IconView(context, icon, if (icon == "send") Color.WHITE else Ui.BACKGROUND), FrameLayout.LayoutParams(Ui.dp(context, 20), Ui.dp(context, 20), Gravity.CENTER))
        setOnClickListener { click() }
    }

    private fun showChatMenu(anchor: View) {
        val commands = mutableListOf<ChatCommand>()
        queueSendLabel?.let { label ->
            commands += ChatCommand("send", label, "将输入内容加入待发队列") { sendMessage(steer = false) }
        }
        if (steerFromMenu) commands += ChatCommand("send", "立即发送", "将消息交给当前任务，不排队") { sendMessage(steer = true) }
        val sendActions = commands.size
        commands += listOf(
            ChatCommand("chat-plus", "新会话", "开始一段独立的对话") { newChat(showKeyboard = true) },
            ChatCommand("terminal", "代码审查", "把代码审查请求填入输入框") {
                insertSuggestedPrompt("请审查当前未提交的改动，按严重程度列出问题、证据和修复建议；暂不修改文件。")
            },
            ChatCommand("terminal", if (composerMode() == ComposerMode.PLAN) "退出计划模式" else "计划模式 · /plan",
                "切换 Codex 模式，不改动草稿、不发送消息") {
                setComposerMode((composerMode() ?: ComposerMode.DEFAULT).toggle())
            },
            ChatCommand("folder", "电脑文件", "打开当前工作区的文件") {
                if (!openWorkspaceFiles(currentCwd, currentThreadId)) toast("当前离线或设备不支持文件管理")
            },
            ChatCommand("info", "连接状态", "查看设备与连接详情") { showConnectionDetails() },
        )
        commands += ChatCommand("settings", "应用设置", "主题、模型和其他设置") { showAppSettings() }
        val pending = outbox.values().filter { it.stage != PendingSendStage.WAITING }
        if (pending.isNotEmpty()) commands.add(sendActions + 1, ChatCommand("info", "待发消息", "查看或取消 ${pending.size} 条待处理消息") {
            styledDialog(MiuixDialog.Builder(this).setTitle("待发消息")
                .setItems(pending.map {
                    val target = threads.firstOrNull { thread -> thread.id == it.threadId }?.title
                        ?: it.cwd.takeIf(String::isNotBlank)?.let(::folderName) ?: "新会话"
                    "${pendingLabel(it.stage)} · $target\n${it.submittedText.trim().take(65)}"
                }.toTypedArray()) { _, i ->
                    showPendingSend(pending[i].id)
                })
        })
        ChatCommandPopup.show(anchor, commands)
    }

    private fun composerMode(): ComposerMode? = store.composerMode(composerBinding, pathKey(composerBinding.cwd))
        ?: ComposerMode.fromWire(currentThread?.string("codexrmCollaborationMode").orEmpty())

    private fun setComposerMode(value: ComposerMode): Boolean {
        if (!composer.isEnabled || loading || sending) { toast("当前无法切换模式，请稍后重试"); return false }
        store.saveComposerMode(composerBinding, pathKey(composerBinding.cwd), value)
        updateSendState()
        return true
    }

    private fun insertSuggestedPrompt(prompt: String) {
        if (!composer.isEnabled) { toast("此会话当前不能输入，请先新建会话"); return }
        val before = composer.text.toString()
        val binding = composerBinding
        fun fill(text: String) {
            if (binding != composerBinding || composer.text.toString() != before) return
            if (text.length > 200_000) { toast("输入内容过长"); return }
            composer.setText(text)
            composer.setSelection(composer.text.length)
            saveDraft()
            val input = composer
            if (input.requestFocus()) input.post {
                if (input === composer && binding == composerBinding && input.isFocused) {
                    WindowCompat.getInsetsController(window, input).show(WindowInsetsCompat.Type.ime())
                }
            }
        }
        if (before.isBlank()) fill(prompt)
        else if (before != prompt) styledDialog(MiuixDialog.Builder(this).setTitle("添加到消息草稿？")
            .setMessage(prompt.take(1500))
            .setPositiveButton("追加到草稿") { _, _ -> fill("$before\n\n$prompt") }
            .setNegativeButton("取消", null))
    }

    private fun sidebarPill(radiusDp: Int = ChatHeaderSurface.PILL_DP / 2, selected: Boolean = false) =
        ChatHeaderSurface.pillBackground(this, radiusDp = radiusDp, blurred = false, selected = selected)

    private fun sidebarPillButton(icon: String, label: String, blurred: Boolean = false, click: (View) -> Unit) =
        Ui.iconButton(this, icon, label, onClick = click).apply {
            background = ChatHeaderSurface.pillBackground(context, blurred = blurred)
            (getChildAt(0) as IconView).setColor(Ui.TEXT)
        }

    private fun buildSidebarHeader(): ChatHeaderSurface {
        val size = Ui.dp(this, ChatHeaderSurface.PILL_DP)
        val gap = Ui.dp(this, 6)
        val header = Ui.column(this, false).apply {
            isBaselineAligned = false
            gravity = Gravity.CENTER_VERTICAL
            addView(sidebarPillButton("menu-minimal", "关闭侧栏", blurred = true) { closeSidebar() }, LinearLayout.LayoutParams(size, size))
            val search = Ui.column(context, false).apply {
                gravity = Gravity.CENTER
                setPaddingRelative(Ui.dp(context, 8), 0, Ui.dp(context, 8), 0)
                background = ChatHeaderSurface.pillBackground(context)
                contentDescription = "搜索对话"
                isFocusable = true
                setOnClickListener { openSearchEntry() }
                addView(IconView(context, "search", Ui.TEXT).apply {
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                }, LinearLayout.LayoutParams(Ui.dp(context, 18), Ui.dp(context, 18)))
                addView(Ui.text(context, "搜索对话", 14f, bold = true).apply {
                    isSingleLine = true
                    ellipsize = android.text.TextUtils.TruncateAt.END
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                }, LinearLayout.LayoutParams(-2, -2).apply { marginStart = gap })
            }
            addView(search, LinearLayout.LayoutParams(0, size, 1f).apply { marginStart = gap })
            addView(sidebarPillButton("transfer", "文件传输助手", blurred = true) { openTransfers() },
                LinearLayout.LayoutParams(size, size).apply { marginStart = gap })
            addView(sidebarPillButton("chat-plus", "新建会话", blurred = true) { newChat(showKeyboard = true) },
                LinearLayout.LayoutParams(size, size).apply { marginStart = gap })
        }
        return ChatHeaderSurface(this).apply { addHeader(header) }
    }

    private fun buildSidebar() {
        sidebarShade = View(this).apply {
            setBackgroundColor(if (Ui.dark) 0x8008101a.toInt() else 0x4d263a4f); alpha = 0f; visibility = View.GONE
            contentDescription = "关闭侧栏"
            isClickable = true
            isFocusable = true
            setOnClickListener { closeSidebar() }
        }
        mainRoot.addView(sidebarShade, FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
        sidebar = Ui.column(this).apply {
            setPaddingRelative(Ui.dp(context, 8), 0, Ui.dp(context, 8), Ui.dp(context, 8))
            val radius = Ui.dp(context, 20)
            outlineProvider = object : ViewOutlineProvider() {
                override fun getOutline(view: View, outline: Outline) {
                    // The drawer meets the left edge; curve only the corners facing the chat.
                    outline.setRoundRect(-radius, 0, view.width, view.height, radius.toFloat())
                }
            }
            clipToOutline = true
            elevation = Ui.dp(context, 12).toFloat()
            isFocusableInTouchMode = true
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS
        }
        sidebarHeader = buildSidebarHeader()
        sidebar.addView(sidebarHeader, LinearLayout.LayoutParams(-1, Ui.dp(this, ChatHeaderSurface.HEIGHT_DP)))
        val tabs = Ui.column(this, false).apply {
            isBaselineAligned = false
            background = Ui.rounded(appearanceOpacity(TelegramChatStyle.composer, 90), Ui.dp(context, 24).toFloat(), Ui.BORDER)
        }
        recentTab = sidebarTab("最近", false)
        workspacesTab = sidebarTab("工作区", true)
        tabs.addView(recentTab, LinearLayout.LayoutParams(0, Ui.dp(this, 48), 1f))
        tabs.addView(workspacesTab, LinearLayout.LayoutParams(0, Ui.dp(this, 48), 1f).apply { marginStart = Ui.dp(this@MainActivity, 6) })
        sidebar.addView(tabs, matchWidth(bottom = 4))
        workspaceActions = Ui.column(this, false).apply {
            gravity = Gravity.END or Gravity.CENTER_VERTICAL
            addView(Ui.iconButton(context, "refresh", "刷新工作区与会话") { refreshAll() })
            addView(Ui.iconButton(context, "plus", "添加工作区") { openWorkspacePicker() })
        }
        val workspaceContent = Ui.column(this)
        workspaceContent.addView(workspaceActions, matchWidth())
        historyLabel = Ui.text(this, "", 12f, Ui.MUTED).apply {
            isAccessibilityHeading = true
            setPaddingRelative(Ui.dp(context, 12), Ui.dp(context, 8), Ui.dp(context, 12), Ui.dp(context, 5))
        }
        workspaceContent.addView(historyLabel, matchWidth())
        workspaceRows = Ui.column(this)
        workspaceContent.addView(workspaceRows, matchWidth())
        sidebarScroll = ScrollView(this).apply {
            isFillViewport = true
            isVerticalScrollBarEnabled = false
            addView(workspaceContent)
        }
        sidebar.addView(sidebarScroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))
        sidebarDeviceButton = Ui.column(this, false).apply {
            gravity = Gravity.CENTER_VERTICAL
            background = sidebarPill()
            setPaddingRelative(Ui.dp(context, 8), 0, Ui.dp(context, 12), 0)
            isClickable = true; isFocusable = true
            setOnClickListener { toggleDevices() }
            val icon = FrameLayout(context).apply {
                background = Ui.rounded(TelegramChatStyle.inline, Ui.dp(context, 17).toFloat())
                addView(IconView(context, "monitor", Ui.TEXT), FrameLayout.LayoutParams(Ui.dp(context, 18), Ui.dp(context, 18), Gravity.CENTER))
            }
            addView(icon, LinearLayout.LayoutParams(Ui.dp(context, 34), Ui.dp(context, 34)))
            val labels = Ui.column(context).apply { setPadding(Ui.dp(context, 10), 0, 0, 0) }
            sidebarDeviceName = Ui.text(context, "选择设备", 12f, bold = true).apply {
                maxLines = 1; ellipsize = android.text.TextUtils.TruncateAt.END
            }
            sidebarDeviceStatus = Ui.text(context, "点击选择工作设备", 12f, Ui.MUTED).apply {
                maxLines = 1; ellipsize = android.text.TextUtils.TruncateAt.END
            }
            labels.addView(sidebarDeviceName)
            labels.addView(sidebarDeviceStatus)
            addView(labels, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            sidebarDeviceChevron = IconView(context, "chevron", Ui.MUTED)
            addView(sidebarDeviceChevron, LinearLayout.LayoutParams(Ui.dp(context, 18), Ui.dp(context, 18)))
        }
        deviceDropdown = Ui.column(this).apply {
            visibility = View.GONE
            background = sidebarPill(radiusDp = 18)
            setPadding(Ui.dp(context, 4), Ui.dp(context, 4), Ui.dp(context, 4), Ui.dp(context, 4))
        }
        deviceListScroll = ScrollView(this).apply {
            isFillViewport = true; isVerticalScrollBarEnabled = false
            overScrollMode = View.OVER_SCROLL_IF_CONTENT_SCROLLS
        }
        deviceRows = Ui.column(this)
        deviceListScroll.addView(deviceRows)
        deviceDropdown.addView(deviceListScroll, matchWidth())
        deviceDropdown.addView(View(this).apply { setBackgroundColor(Ui.BORDER) }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 1)).apply {
            topMargin = Ui.dp(this@MainActivity, 4); bottomMargin = Ui.dp(this@MainActivity, 4)
        })
        deviceDropdown.addView(addDeviceRow { showPair() }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 54)))
        sidebar.addView(deviceDropdown, matchWidth(top = 4))
        val profile = Ui.column(this, false).apply {
            gravity = Gravity.CENTER_VERTICAL
            val pill = Ui.dp(context, ChatHeaderSurface.PILL_DP)
            val gap = Ui.dp(context, 6)
            addView(sidebarDeviceButton, LinearLayout.LayoutParams(0, pill, 1f))
            addView(sidebarPillButton("wrench", "工具") { showTools() },
                LinearLayout.LayoutParams(pill, pill).apply { marginStart = gap })
            addView(sidebarPillButton("settings", "设置") { showAppSettings() },
                LinearLayout.LayoutParams(pill, pill).apply { marginStart = gap })
        }
        sidebar.addView(profile, matchWidth(top = 6))
        val width = min(Ui.dp(this, 336), (resources.displayMetrics.widthPixels * 0.88).toInt())
        sidebar.translationX = -width.toFloat()
        mainRoot.addView(sidebar, FrameLayout.LayoutParams(width, ViewGroup.LayoutParams.MATCH_PARENT))
    }

    private fun sidebarTab(label: String, workspaces: Boolean): TextView = Ui.text(this, label, 14f, bold = true).apply {
        gravity = Gravity.CENTER
        isFocusable = true
        setOnClickListener {
            if (showSidebarWorkspaces == workspaces) return@setOnClickListener
            showSidebarWorkspaces = workspaces
            refreshWorkspaceUsage()
            sidebarThreadLimit = 30
            sidebarScroll.scrollTo(0, 0)
            renderWorkspaces()
        }
    }


    private fun toggleSidebar() { if (sidebarOpen) closeSidebar() else openSidebar() }
    private fun openSidebar() {
        mainRoot.stopSidebarSwipe()
        sidebarOpen = true
        refreshWorkspaceUsage()
        sidebar.requestFocus()
        WindowCompat.getInsetsController(window, sidebar).hide(WindowInsetsCompat.Type.ime())
        renderWorkspaces()
        updateSidebarAccessibility()
        updateBackHandling()
        animateSidebar()
    }
    private fun closeSidebar(hideKeyboard: Boolean = true) {
        mainRoot.stopSidebarSwipe()
        if (hideKeyboard) WindowCompat.getInsetsController(window, sidebar).hide(WindowInsetsCompat.Type.ime())
        if (sidebar.hasFocus()) sidebar.clearFocus()
        sidebarOpen = false
        updateSidebarAccessibility()
        updateBackHandling()
        animateSidebar()
    }

    private fun updateSidebarAccessibility() {
        sidebar.importantForAccessibility = if (sidebarOpen) View.IMPORTANT_FOR_ACCESSIBILITY_AUTO else View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS
        chatSurface.importantForAccessibility = if (sidebarOpen) View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS else View.IMPORTANT_FOR_ACCESSIBILITY_AUTO
    }

    private fun drawSidebar(translationX: Float) {
        val width = sidebar.layoutParams.width.coerceAtLeast(1).toFloat()
        val offset = translationX.coerceIn(-width, 0f)
        sidebar.translationX = offset
        sidebarShade.alpha = 1f + offset / width
        val shadeVisibility = if (offset > -width) View.VISIBLE else View.GONE
        if (sidebarShade.visibility != shadeVisibility) sidebarShade.visibility = shadeVisibility
    }

    private fun animateSidebar() {
        sidebar.animate().cancel()
        sidebarShade.animate().cancel()
        val width = sidebar.layoutParams.width.coerceAtLeast(1)
        val targetX = if (sidebarOpen) 0f else -width.toFloat()
        val remaining = kotlin.math.abs(targetX - sidebar.translationX) / width
        val duration = (remaining * 180).toLong().coerceIn(60, 180)
        val easing = AccelerateDecelerateInterpolator()
        if (sidebarOpen) sidebarShade.visibility = View.VISIBLE
        sidebar.animate().translationX(targetX).setDuration(duration).setInterpolator(easing).start()
        sidebarShade.animate().alpha(if (sidebarOpen) 1f else 0f).setDuration(duration).setInterpolator(easing)
            .withEndAction { if (!sidebarOpen) sidebarShade.visibility = View.GONE }.start()
    }

    private fun connect() {
        val current = device ?: return
        if (client != null) return
        if (!started || !mainVisible) return
        online = false
        clipboardAvailable = false
        client = CodexClient(this, current, object : CodexClient.Listener {
            override fun onState(state: ConnectionState, agent: JSONObject?) {
                if (device !== current) return
                val wasOnline = online
                connectionState = state
                online = state == ConnectionState.ONLINE; current.online = online
                if (!online) clipboardAvailable = false
                refreshClipboard()
                if (transfers.sharing) transfers.connectionChanged()
                val announcedVersion = agent?.string("appVersion").orEmpty()
                val versionChanged = announcedVersion.isNotBlank() && announcedVersion != current.appVersion
                agent?.let {
                    val name = it.string("serverName").ifBlank { current.serverName }
                    val os = it.string("os").ifBlank { current.os }
                    if (name != current.serverName || os != current.os || versionChanged) {
                        current.serverName = name
                        current.os = os
                        if (versionChanged) current.appVersion = announcedVersion
                        store.save(devices)
                    }
                }
                renderDevices()
                if (!online && wasOnline) {
                    contextByThread.clear()
                    timers.clear()
                    quotaRequest = null
                    quotaError = false
                    renderQuota()
                }
                // A fast restart can replace the peer without an intervening offline status.
                if (online && (!wasOnline || (versionChanged && current.pendingAgentUpdateFrom.isNotBlank()))) {
                    conversationPrefs.edit().putLong("seen:${current.agentId}", System.currentTimeMillis()).apply()
                    bootstrap()
                    refreshQuota()
                } else {
                    if (!online && wasOnline) {
                        flushBackgroundTranscript()
                        abandonBackgroundDelivery()
                        renderApproval()
                    }
                    updateControls()
                }
            }
            override fun onRpcEvent(message: JSONObject) {
                if (device !== current) return
                TaskMonitor.forward(client, message)
                handleRpcEvent(message)
            }
            override fun onFailure(message: String) { if (mainVisible) toast(message) }
            override fun onDirectFallback() {
                if (online && device?.agentId == current.agentId) bootstrap()
            }
            override fun onClipboardStatusChanged() {
                if (device === current) settingsPage?.refreshActionSummaries()
            }
            override fun onDirectStatusChanged() {
                if (device?.agentId == current.agentId) {
                    refreshClipboard()
                    updateConnectionIndicator()
                    updateDirectFiles()
                    transfers.connectionChanged()
                }
            }
            override fun onAuthorizationExpired() {
                expiredAgentIds.add(current.agentId)
                val next = devices.firstOrNull { it.agentId !in expiredAgentIds }
                if (next != null) {
                    toast("“${current.displayName}”配对已失效，已切换到“${next.displayName}”")
                    disconnect()
                    store.selectedId = next.agentId
                    device = next
                    restoreThreadId = ""
                    showMain(reset = true)
                } else {
                    disconnect()
                    pairMessage = "此设备的配对已失效，请重新配对"
                    toast("配对已失效，请重新扫码"); showPair()
                }
            }
        })
        client?.start()
    }

    private fun disconnect() {
        TaskMonitor.release(client)
        clipboardAvailable = false
        quotaRequest = null
        quotaError = false
        pinChange = null
        closeQuota()
        generation++
        flushBackgroundTranscript()
        abandonBackgroundDelivery()
        outboxWaitUntil.clear()
        backgroundTurns.clear()
        activePendingSendId.takeIf { it.isNotEmpty() }?.let {
            outbox.failed(it, outcomeUnknown = true)
            activePendingSendId = ""
            persistOutbox()
        }
        val answers = outbox.values().filter { it.questionId.isNotEmpty() && it.stage == PendingSendStage.WAITING }
        answers.forEach { outbox.failed(it.id, true) }
        if (answers.isNotEmpty()) persistOutbox()
        bootstrapListVersion = 0
        pendingOpenThread = null
        conversationResults.values.forEach { it.dismiss() }
        conversationResults.clear()
        client?.stop(); client = null
        directImagesReady = false
        infoImagesReady = false
        updateDirectFiles()
        connectionDialog?.dismiss()
        invalidateSnapshots()
        devicePopup?.dismiss()
        devicesExpanded = false
        updateBackHandling()
        devices.forEach { it.online = false }
        online = false; loaded = false; bootstrapping = false; bootstrapAfterSend = false; sending = false; loading = false
        connectionState = ConnectionState.CONNECTING
        contextByThread.clear()
        timers.clear()
        if (requests.isNotEmpty()) approvalRecoveryMessage = "连接中断，原审批仅作保留展示；重连并同步前不可操作。"
        responding.clear(); messageQueues.clear()
        deletingThreads.clear()
        handler.removeCallbacks(elapsedTicker)
        if (mainBuilt) { renderApproval(); renderQueue(); renderDevices(); updateControls() }
    }

    private fun bootstrap() {
        val current = device ?: return
        if (bootstrapping || !online) return
        if (sending) { bootstrapAfterSend = true; return }
        bootstrapAfterSend = false
        bootstrapping = true
        bootstrapError = ""
        val currentGeneration = ++generation
        loaded = false
        if (requests.isNotEmpty()) approvalRecoveryMessage = "正在从设备恢复待处理审批…"
        responding.clear(); messageQueues.clear()
        renderApproval(); renderQueue(); updateControls()
        rpc("codexrm/info") { result, error ->
            if (!active(currentGeneration)) return@rpc
            if (error != null || result == null) {
                bootstrapping = false
                bootstrapError = compactThreadError(error, "无法读取设备信息")
                if (requests.isNotEmpty()) approvalRecoveryMessage = "审批尚未重新同步。请重试初始化，旧审批不会静默清除。"
                renderApproval(); updateControls()
                toast(bootstrapError)
                return@rpc
            }
            // codexrm/info replays the agent's authoritative pending requests after its response.
            val recoveringApprovals = requests.isNotEmpty()
            requests.clear(); requestScopes.clear(); responding.clear()
            approvalRecoveryMessage = if (recoveringApprovals) "审批状态已从设备重新同步；仍待处理的审批会重新显示。" else ""
            info = result
            outbox.values().filter { it.stage == PendingSendStage.UNCONFIRMED }.forEach { checkReceipt(it) }
            clipboardAvailable = result.optBoolean("lanClipboard")
            refreshClipboard()
            transfers.connectionChanged()
            settingsPage?.refreshActionSummaries()
            loadConversationPins()
            val version = info.string("version")
            val updated = current.confirmAgentUpdate(version)
            if (version.isNotBlank() && (version != current.appVersion || updated)) {
                current.appVersion = version
                store.save(devices)
                renderDevices()
            }
            if (updated) toast("电脑 Agent 更新成功（v$version）")
            updateDirectFiles()
            if (currentCwd.isEmpty()) currentCwd = store.selectedWorkspace(currentAgent()).ifEmpty { info.string("cwd") }
            bindNewSessionDraft()
            renderApproval()
            loadModels()
            loadWorkspaces(currentGeneration) {
                bootstrapListVersion = loadThreads(currentGeneration, reopenCurrent = true)
            }
        }
    }

    private fun refreshAll() {
        loadConversationPins()
        if (!online) { toast("设备尚未连接"); return }
        if (!loaded) { bootstrap(); return }
        loadWorkspaces(generation); loadModels(refresh = true); loadThreads(generation)
        if (currentThreadId.isNotEmpty()) openThread(currentThreadId, silent = true)
    }

    private fun loadWorkspaces(currentGeneration: Int, complete: () -> Unit = {}) {
        rpc("codexrm/workspace/list") { result, _ ->
            if (!active(currentGeneration)) return@rpc
            if (result != null) {
                val array = result.arrayAt("workspaces")
                workspaces = (0 until array.length()).mapNotNull { array.optJSONObject(it)?.let(Workspace::fromJson) }
                if (loaded) saveConversationIndex()
                val saved = store.selectedWorkspace(currentAgent())
                val inThread = currentThreadId.isNotEmpty() || openingThreadId.isNotEmpty()
                if (!inThread && (currentCwd.isEmpty() || workspaces.none { pathKey(it.path) == pathKey(currentCwd) })) {
                    currentCwd = saved.takeIf { saved.isNotEmpty() } ?: workspaces.firstOrNull()?.path ?: info.string("cwd")
                    bindNewSessionDraft()
                }
                renderWorkspaces(); updateControls()
            }
            complete()
        }
    }

    private fun refreshWorkspaceUsage() {
        if (!showSidebarWorkspaces || !sidebarOpen || !online || !info.optBoolean("workspaceTokenUsage")) return
        val owner = generation
        val version = ++workspaceUsageVersion
        val paths = (workspaces.asSequence().map { it.path } + threads.asSequence().map { it.cwd })
            .filter { it.isNotEmpty() }.distinctBy(::pathKey).toList()
        if (paths.isEmpty()) return
        rpc("codexrm/workspace/tokenUsage", JSONObject().put("paths", JSONArray(paths))) { result, _ ->
            if (!active(owner) || version != workspaceUsageVersion) return@rpc
            val usage = paths.mapNotNull { path ->
                workspaceUsageLabel(result?.optJSONObject(path))?.let { pathKey(path) to it }
            }.toMap()
            if (workspaceUsage != usage) {
                workspaceUsage = usage
                if (showSidebarWorkspaces) renderWorkspaces()
            }
        }
    }

    private fun loadThreads(
        currentGeneration: Int = generation,
        cursor: String? = null,
        accumulated: List<ThreadSummary> = emptyList(),
        seen: Set<String> = emptySet(),
        reopenCurrent: Boolean = false,
        listVersion: Int = ++threadListVersion,
    ): Int {
        if (cursor == null) {
            threadListLoading = true
            threadListError = ""
        }
        // A generic event refresh must never supersede the bootstrap's only completion path.
        if (!reopenCurrent && bootstrapListVersion != 0 && listVersion <= bootstrapListVersion) {
            return ++threadListVersion
        }
        if (cursor == null) threadList.beginRefresh()
        val params = JSONObject().put("limit", 100).put("sortKey", "updated_at").put("sortDirection", "desc")
            .put("modelProviders", JSONArray()).put("archived", false)
        cursor?.let { params.put("cursor", it) }
        rpc("thread/list", params) { result, error ->
            val authoritative = reopenCurrent || listVersion == bootstrapListVersion || bootstrapListVersion == 0
            if (!active(currentGeneration) || !authoritative || (!reopenCurrent && listVersion != threadListVersion)) return@rpc
            if (error != null || result == null) {
                threadList.cancelRefresh()
                threadListLoading = false
                threadListError = "会话加载失败：${compactThreadError(error, "响应无效")}"
                if (reopenCurrent) {
                    bootstrapListVersion = 0
                    bootstrapping = false
                    bootstrapError = "无法读取会话：${compactThreadError(error, "响应无效")}"
                }
                renderWorkspaces(); updateControls(); toast(threadListError); return@rpc
            }
            val array = result.arrayAt("data")
            val page = (0 until array.length()).mapNotNull { index ->
                array.optJSONObject(index)?.let(ProtocolFormatter::thread)?.takeIf { it.id.isNotEmpty() }
            }
            val staged = threadList.mergePage(accumulated, page)
            val nextCursor = result.string("nextCursor").takeIf { !result.isNull("nextCursor") && it.isNotEmpty() }
            if (nextCursor != null && !seen.contains(nextCursor) && seen.size < 20) {
                threadCursor = nextCursor
                loadThreads(currentGeneration, nextCursor, staged, seen + nextCursor, reopenCurrent, listVersion)
                return@rpc
            }
            // Repeated cursor/page limit is not a complete success: keep the last
            // committed list and expose a retryable error instead of truncating it.
            if (nextCursor != null) {
                threadList.cancelRefresh()
                threadListLoading = false
                threadListError = "会话列表未完整加载，请重试"
                if (reopenCurrent) {
                    bootstrapListVersion = 0
                    bootstrapping = false
                    bootstrapError = threadListError
                }
                renderWorkspaces(); updateControls(); toast(threadListError)
                return@rpc
            }
            threadList.commit(staged)
            refreshWorkspaceUsage()
            saveConversationIndex()
            threadListError = ""
            threadCursor = null
            threadListLoading = false
            val justLoaded = !loaded
            loaded = true
            if (reopenCurrent) { bootstrapListVersion = 0; bootstrapping = false; bootstrapError = "" }
            if (justLoaded) renderApproval()
            renderWorkspaces(); updateControls()
            bindNewSessionDraft()
            if (reopenCurrent) {
                val reopen = restoreThreadId.ifEmpty { currentThreadId }
                restoreThreadId = ""
                if (pendingOpenThread == null && reopen.isNotEmpty() && !loading && !sending) openThread(reopen, silent = true)
            }
            drainPendingOpen()
        }
        return listVersion
    }

    private fun isAgyDevice(item: Device): Boolean = item.serverName.equals("Antigravity", ignoreCase = true)

    private fun quotaKey(item: Device): String = "${item.serverUrl}|${item.agentId}|${item.clientId}"

    private fun showQuota(x: Float, y: Float) {
        if (quotaOverlay != null) return
        quotaOverlay = AgyQuotaOverlay(this, x - mainRoot.paddingLeft, y - mainRoot.paddingTop, ::closeQuota)
            .also { mainRoot.addView(it, backPageParams()) }
        chatSurface.importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS
        renderQuota()
        updateBackHandling()
        refreshQuota()
    }

    private fun closeQuota() {
        val overlay = quotaOverlay ?: return
        quotaOverlay = null
        mainRoot.removeView(overlay)
        chatSurface.importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_AUTO
        updateBackHandling()
    }

    private fun renderQuota() {
        val overlay = quotaOverlay ?: return
        val item = device ?: return
        val cached = quotaPrefs.getString(quotaKey(item), null)
            ?.let { runCatching { JSONObject(it) }.getOrNull() }?.let(AgyQuotaSnapshot::from)
        overlay.render(cached, online, quotaRequest != null, quotaError)
    }

    private fun refreshQuota() {
        val item = device?.takeIf(::isAgyDevice) ?: return
        val connection = client ?: return
        if (!online || quotaRequest != null) return
        val token = Any()
        quotaRequest = token
        quotaError = false
        renderQuota()
        connection.request("agy/quota/read", timeoutMs = 50_000) { result, _ ->
            if (device !== item || client !== connection || quotaRequest !== token) return@request
            quotaRequest = null
            val snapshot = result?.let(AgyQuotaSnapshot::from)
            quotaError = snapshot == null
            if (snapshot != null) quotaPrefs.edit().putString(quotaKey(item), result.toString()).apply()
            renderQuota()
        }
    }

    private fun loadModels(refresh: Boolean = false) {
        if (!online) return
        val requestGeneration = generation
        val sequence = ++modelLoadSequence
        if (info.optBoolean("providerModels")) {
            rpc("codexrm/model/list") { result, error ->
                if (requestGeneration != generation || sequence != modelLoadSequence) return@rpc
                if (result != null) {
                    if (device?.let(::isAgyDevice) == true) {
                        result.arrayAt("providers").optJSONObject(0)?.put("name", "Antigravity")
                    }
                    parseProviderModels(result, showWarnings = refresh || !modelCatalogLoaded)
                }
                if (refresh) toast(if (error == null) "模型列表已刷新" else error.message)
            }
        } else rpc("model/list", JSONObject().put("limit", 100)) { result, _ ->
            if (result == null || requestGeneration != generation || sequence != modelLoadSequence) return@rpc
            val provider = JSONObject().put("name", "当前 Codex 配置").put("models", result.arrayAt("data"))
            parseProviderModels(JSONObject().put("providers", JSONArray().put(provider)), showWarnings = false)
        }
    }

    private fun parseProviderModels(result: JSONObject, showWarnings: Boolean) {
        modelCatalogLoaded = true
        modelCatalog = ModelCatalog(result)
        refreshModelChoices()
        updateSendState()
        scheduleOutboxDrain()
        val warnings = result.arrayAt("warnings")
        if (showWarnings && warnings.length() > 0) toast((0 until warnings.length()).joinToString("；") { warnings.optString(it) })
    }

    private fun refreshModelChoices() {
        if (!mainBuilt) return
        val thread = currentThread
        val threadProvider = thread?.takeIf { it.string("model").isNotEmpty() }?.let(modelCatalog::threadProviderId)
        if (applyExplicitChoice(threadProvider)) return
        if (thread != null && thread.string("model").isNotEmpty()) {
            showModelOptions(modelCatalog.threadProviderId(thread), thread.string("model"), selectedEffort())
        } else {
            val (provider, model, effort) = store.modelPreference(currentAgent(), pathKey(currentCwd))
            showModelOptions(provider, model, effort)
        }
    }

    private fun showModelOptions(provider: String, model: String, effort: String) {
        models = modelCatalog.options(provider)
        selectedModelOption = modelCatalog.selectedOption(models, provider, model)
        updateModelButton()
        updateEfforts(preferred = effort)
    }

    private fun updateModelButton() {
        if (!mainBuilt || !::modelButton.isInitialized) return
        val selected = selectedModelOption
        val model = selected?.displayName ?: "选择模型"
        val intensity = InteractionCopy.effortLabel(effortSelection)
        modelButton.text = InteractionCopy.composerModelLabel(selected?.displayName)
        configModelValue?.text = "$model  ⌄"
        configEffortValue?.text = "$intensity  ⌄"
        modelButton.contentDescription = selected?.let { "选择模型，当前为${it.providerName} ${it.displayName}" } ?: "选择模型"
    }

    private fun showConfiguration() {
        if (configSheet?.isShowing == true) return
        val sheet = PredictiveBackDialog(this)
        sheet.requestWindowFeature(Window.FEATURE_NO_TITLE)
        sheet.setTitle("配置")
        val panel = Ui.column(this).apply {
            background = android.graphics.drawable.GradientDrawable().apply {
                val r = Ui.dp(context, 28).toFloat()
                cornerRadii = floatArrayOf(r, r, r, r, 0f, 0f, 0f, 0f)
                setColor(ReferenceUi.card)
            }
            setPadding(Ui.dp(context, 25), Ui.dp(context, 9), Ui.dp(context, 25), Ui.dp(context, 24))
        }
        panel.addView(View(this).apply { background = Ui.rounded(ReferenceUi.raised, Ui.dp(context, 3).toFloat()) },
            LinearLayout.LayoutParams(Ui.dp(this, 39), Ui.dp(this, 4)).apply { gravity = Gravity.CENTER_HORIZONTAL })
        panel.addView(Ui.text(this, "配置", 18f).apply { gravity = Gravity.CENTER; isAccessibilityHeading = true }, matchWidth(top = 12, bottom = 24))
        val card = Ui.column(this).apply {
            background = Ui.rounded(ReferenceUi.card, Ui.dp(context, 29).toFloat(), ReferenceUi.border)
            setPadding(Ui.dp(context, 17), 0, Ui.dp(context, 17), 0)
        }
        fun row(title: String, value: String, action: () -> Unit): TextView {
            if (card.childCount > 0) card.addView(View(this).apply { setBackgroundColor(ReferenceUi.border) }, LinearLayout.LayoutParams(-1, Ui.dp(this, 1)))
            val line = Ui.column(this, false).apply {
                gravity = Gravity.CENTER_VERTICAL; minimumHeight = Ui.dp(context, 59)
                background = Ui.ripple(Color.TRANSPARENT, Ui.dp(context, 16).toFloat()); setOnClickListener { action() }
            }
            line.addView(Ui.text(this, title, 17f), LinearLayout.LayoutParams(0, -2, 1f))
            val suffix = Ui.text(this, value, 16f, Ui.MUTED).apply { maxLines = 1; maxWidth = Ui.dp(context, 180); ellipsize = android.text.TextUtils.TruncateAt.END }
            line.addView(suffix)
            card.addView(line, matchWidth())
            return suffix
        }
        configModelValue = row("模型", "", ::showModelPicker)
        configEffortValue = row("强度", "") {
            val blocked = InteractionCopy.modelBlockReason(online, readOnly, running, sending, loading)
            if (blocked == null) showEffortChoices() else toast(blocked)
        }
        row("工作区", folderName(currentCwd).ifBlank { "选择" } + "  ⌄") { sheet.dismiss(); showWorkspaceChoices() }
        panel.addView(card, matchWidth())
        if (info.optBoolean("computerFiles") || info.optBoolean("directFiles")) {
            panel.addView(Ui.button(this, "电脑文件管理") { sheet.dismiss(); openWorkspaceFiles(currentCwd, currentThreadId, startAtComputer = true) }, matchWidth(top = 8))
        }
        panel.addView(Ui.text(this, "完成", 18f, if (Ui.dark) Color.BLACK else Color.WHITE).apply {
            gravity = Gravity.CENTER; minHeight = Ui.dp(context, 49)
            background = Ui.ripple(if (Ui.dark) Color.WHITE else Color.BLACK, Ui.dp(context, 25).toFloat())
            setOnClickListener { sheet.dismiss() }
        }, matchWidth(top = 26))
        val container = ScrollView(this).apply { addView(panel) }
        Ui.applyWindowInsets(container)
        sheet.setBackContent(container, BackMotion.SHEET)
        sheet.window?.apply {
            setBackgroundDrawable(ColorDrawable(Color.TRANSPARENT)); setGravity(Gravity.BOTTOM)
            addFlags(WindowManager.LayoutParams.FLAG_DIM_BEHIND); setDimAmount(.45f)
            setSoftInputMode(WindowManager.LayoutParams.SOFT_INPUT_STATE_ALWAYS_HIDDEN)
        }
        sheet.setOnDismissListener { configSheet = null; configModelValue = null; configEffortValue = null }
        configSheet = sheet
        updateModelButton()
        sheet.show()
        sheet.window?.setLayout(-1, -2)
    }

    private fun showModelPicker() {
        InteractionCopy.modelBlockReason(online, readOnly, running, sending, loading)?.let {
            toast(it)
            return
        }
        selectionDialog?.dismiss()
        selectionDialog = showMiuixSelectionDialog(this, "选择模型") { close ->
            MiuixModelChoices(models, selectedModelOption, close) { row ->
                close()
                row.option?.let(::chooseModel)
            }
        }
    }

    private fun chooseModel(model: ModelOption) {
        val thread = currentThread
        if (thread != null && model.providerId != modelCatalog.threadProviderId(thread)) {
            val sameModel = model.model == thread.string("model")
            val canSwitch = info.optBoolean("threadModelProviderSwitch") ||
                (sameModel && info.optBoolean("sameModelProviderSwitch"))
            val endpoint = if (canSwitch) modelCatalog.switchEndpoint(thread, model) else null
            if (endpoint == null) {
                toast("当前 Agent 或供应商不支持在此会话中切换到该模型")
                return
            }
            val currentOpen = openGeneration
            val effort = if (sameModel) selectedEffort() else model.defaultEffort
            loading = true; updateControls()
            val threadId = currentThreadId
            val params = JSONObject().put("threadId", threadId).put("providerId", endpoint).put("model", model.model)
            rpc("codexrm/thread/switchProvider", params) { result, error ->
                if (currentOpen != openGeneration || currentThreadId != threadId) return@rpc
                loading = false
                if (result != null && error == null) {
                    val provider = result.string("providerId")
                    val switchedModel = result.string("model")
                    currentThread?.put("codexrmProvider", provider)?.put("model", switchedModel)?.remove("codexrmProviderUnavailable")
                    renderQueue()
                    showModelOptions(provider, switchedModel, effort)
                    rememberExplicitChoice()
                    saveModelPreference()
                    toast("已在当前会话切换模型")
                } else toast(error?.message ?: "无法切换模型")
                updateControls()
            }
            return
        }
        selectedModelOption = model
        updateModelButton()
        updateEfforts(preferred = model.defaultEffort)
        rememberExplicitChoice()
        saveModelPreference()
        updateSendState()
        scheduleOutboxDrain()
    }

    private fun updateEfforts(preferred: String = "") {
        val model = selectedModel()
        val wanted = preferred.ifEmpty { model?.defaultEffort.orEmpty() }
        effortSelection = wanted.takeIf { it in model?.efforts.orEmpty() }.orEmpty()
        updateEffortButton()
    }

    private fun updateEffortButton() {
        updateModelButton()
    }

    private fun showEffortChoices() {
        val model = selectedModel()
        val values = listOf("") + model?.efforts.orEmpty()
        val pickerGeneration = generation
        MiuixDialog.Builder(this).setTitle("选择思考强度")
            .setSingleChoiceItems(values.map(InteractionCopy::effortLabel).toTypedArray(), values.indexOf(effortSelection)) { dialog, index ->
                dialog.dismiss()
                if (active(pickerGeneration) && selectedModel() == model && !running) {
                    effortSelection = values[index]
                    updateEffortButton()
                    rememberExplicitChoice()
                    saveModelPreference()
                }
            }.setNegativeButton("取消", null).show()
    }

    private fun saveModelPreference() {
        val model = selectedModel()
        store.saveModelPreference(currentAgent(), pathKey(currentCwd), model?.providerId.orEmpty(), model?.model.orEmpty(), selectedEffort())
    }

    private fun rememberExplicitChoice() {
        val model = selectedModel() ?: return
        explicitModelChoice = ModelChoice(currentThreadId, model.providerId, model.model, selectedEffort())
    }

    private fun applyExplicitChoice(threadProviderId: String?): Boolean {
        val retained = ModelSelection.retain(modelCatalog, explicitModelChoice, currentThreadId, threadProviderId) ?: return false
        explicitModelChoice = explicitModelChoice?.copy(providerId = retained.first, model = retained.second)
        showModelOptions(retained.first, retained.second, retained.third)
        return true
    }

    private fun restoreModelChoice(state: Bundle?) {
        val model = state?.getString("modelChoiceModel").orEmpty()
        if (model.isEmpty()) return
        explicitModelChoice = ModelChoice(
            state?.getString("modelChoiceThread").orEmpty(),
            state?.getString("modelChoiceProvider").orEmpty(),
            model,
            state?.getString("modelChoiceEffort").orEmpty(),
        )
        if (mainBuilt) refreshModelChoices()
    }

    private fun showWorkspaceChoices() {
        if (sending || loading) return
        val currentKey = pathKey(currentCwd)
        val paths = (sequenceOf(currentCwd) + workspaces.asSequence().map { it.path } +
            threads.asSequence().sortedByDescending { it.lastActivityAt }.map { it.cwd })
            .filter { it.isNotBlank() }.distinctBy(::pathKey).toList()
        val pickerGeneration = generation
        val picker = MiuixDialog.Builder(this)
            .setTitle("选择工作目录")
            .setSingleChoiceItems(paths.toTypedArray(), paths.indexOfFirst { pathKey(it) == currentKey }) { dialog, index ->
                dialog.dismiss()
                val path = paths[index]
                if (generation == pickerGeneration && pathKey(path) != pathKey(currentCwd)) selectWorkspace(path)
            }
            .setNegativeButton("取消", null)
        if (online) picker.setNeutralButton("浏览其他目录") { _, _ ->
            if (active(pickerGeneration) && online) openWorkspacePicker()
        }
        styledDialog(picker)
    }

    private fun selectedModel(): ModelOption? = selectedModelOption
    private fun selectedEffort(): String = effortSelection.takeIf { it in selectedModel()?.efforts.orEmpty() }.orEmpty()

    private fun resetConversation() {
        generation++; openGeneration++; invalidateSnapshots()
        currentThread = null; currentThreadId = ""; openingThreadId = ""
        currentCwd = store.selectedWorkspace(currentAgent()); info = JSONObject()
        infoImagesReady = false
        modelCatalog = ModelCatalog(); selectedModelOption = null
        explicitModelChoice = null
        modelCatalogLoaded = false
        threadList.clear()
        pinRequestVersion++
        pinChange = null
        pinnedThreads = emptyList()
        pinnedThreadIds = emptySet()
        conversationJump = null
        archivedThreadId = ""
        pendingBranchDraft = null
        threadListError = ""
        val cachedIndex = conversationCache.readIndex(currentAgent())
        if (cachedIndex != null) threadList.commit(cachedIndex.threads)
        workspaces = cachedIndex?.workspaces.orEmpty()
        workspaceUsage = emptyMap()
        workspaceUsageVersion++
        models = emptyList(); messageQueues.clear(); requests.clear(); requestScopes.clear()
        outboxOwnerAgentId = currentAgent()
        outbox = OutboxState(store.pendingSends(outboxOwnerAgentId)); activePendingSendId = ""
        persistOutbox()
        bootstrapping = false; bootstrapError = ""; approvalRecoveryMessage = ""
        running = false; readOnly = false; loading = false; historyCursor = null
        collapsedPaths = store.collapsed(currentAgent())
        rebindComposer(ComposerBinding(currentAgent(), "", currentCwd))
        clearTranscript()
        restoreDraft(composerRestoreToken)
        if (mainBuilt) { refreshModelChoices(); renderApproval(); renderQueue(); updateControls() }
    }

    private fun newChat(showKeyboard: Boolean = false) {
        if (sending || loading) { toast("请等待当前请求完成"); return }
        pendingOpenThread = null
        handler.removeCallbacks(processPendingOpen)
        if (showKeyboard) closeTransfers()
        rememberReading()
        restoreThreadId = ""
        conversationPrefs.edit().remove("last:${currentAgent()}").apply()
        saveDraft(); openGeneration++; invalidateSnapshots()
        currentThread = null; currentThreadId = ""; openingThreadId = ""; running = false; readOnly = false
        archivedThreadId = ""; conversationJump = null; pendingBranchDraft = null
        activeTurnId = ""; historyCursor = null; historyOlder = false; messageQueues.remove("")
        val restore = rebindComposer(ComposerBinding(currentAgent(), "", currentCwd))
        clearTranscript(); restoreDraft(restore); renderApproval(); renderQueue(); refreshModelChoices(); updateControls()
        if (showKeyboard) {
            if (sidebarOpen) closeSidebar(hideKeyboard = false)
            val input = composer
            val session = openGeneration
            if (input.requestFocus()) input.post {
                if (mainVisible && !sidebarOpen && composer === input && session == openGeneration && input.isFocused) {
                    WindowCompat.getInsetsController(window, input).show(WindowInsetsCompat.Type.ime())
                }
            }
        }
    }

    private fun clearTranscript() {
        replySpeech.stop()
        if (mainBuilt) {
            messageList.restoreReadingPosition(null)
            searchDialog?.dismiss()
            setSearchReturn(false)
            adapter.finalOnly = conversationPrefs.getBoolean("final:${currentAgent()}:$currentThreadId", false)
        }
        latestTurn = null
        latestDiff = ""
        diffTurn = ""
        cachedAt = 0
        reasoningStarted.clear()
        reasoningStatus.clear()
        items.clear(); deltaBuffers.clear(); dirtyDeltaIds.clear(); dirtyMessageIds.clear(); userMessages.clear(); historyMessageIds.clear()
        if (mainBuilt) adapter.clear()
    }

    private fun selectWorkspace(path: String, showKeyboard: Boolean = false) {
        if (sending || loading) return
        store.selectWorkspace(currentAgent(), path); currentCwd = path; collapsedPaths.remove(pathKey(path)); store.saveCollapsed(currentAgent(), collapsedPaths)
        restoreThreadId = ""
        newChat(showKeyboard); refreshModelChoices(); renderWorkspaces()
    }

    private fun openThread(
        id: String,
        silent: Boolean = false,
        archived: Boolean = false,
        onOpened: ((readOnly: Boolean) -> Unit)? = null,
    ) {
        if (id.isEmpty() || id in deletingThreads) return
        if (loading || sending || bootstrapping || backgroundTargets(id) && backgroundSent) {
            pendingOpenThread = DeferredThreadOpen(currentAgent(), id, silent, archived, openGeneration)
            return
        }
        pendingOpenThread = null
        if (!silent) closeTransfers()
        if (!online) {
            saveDraft()
            if (!openCachedThread(id, archived)) toast("电脑离线，此会话还没有本机记录")
            else if (!silent) closeSidebar()
            return
        }
        saveDraft(); val currentOpen = ++openGeneration
        loading = true; openingThreadId = id; invalidateSnapshots()
        if (conversationJump?.thread != id) conversationJump = null
        pendingBranchDraft = pendingBranchDraft?.takeIf { it.thread == id }
        if (!silent) closeSidebar(); updateControls()
        if (archived) {
            rpc("codexrm/thread/snapshot", JSONObject().put("threadId", id)) { result, error ->
                if (!openActive(id, currentOpen)) return@rpc
                if (result == null) failOpenThread(currentOpen, error?.message)
                else finishOpenThread(id, currentOpen, result.put("codexrmArchived", true), true)
            }
            return
        }
        rpc("thread/resume", JSONObject().put("threadId", id)) { result, error ->
            if (!openActive(id, currentOpen)) return@rpc
            if (result != null) { finishOpenThread(id, currentOpen, result, false, onOpened); return@rpc }
            val message = error?.message.orEmpty()
            when {
                desktopWriterConflict(error) -> {
                    val method = if (info.optBoolean("threadSnapshots")) "codexrm/thread/snapshot" else "thread/read"
                    val params = JSONObject().put("threadId", id); if (method == "thread/read") params.put("includeTurns", true)
                    rpc(method, params) fallback@{ fallback, fallbackError ->
                        if (!openActive(id, currentOpen)) return@fallback
                        if (fallback != null) finishOpenThread(id, currentOpen, fallback, true, onOpened)
                        else failOpenThread(currentOpen, fallbackError?.message)
                    }
                }
                message.contains("paginat", true) || message.contains("excludeTurns", true) || message.contains("history mode", true) ->
                    rpc("thread/resume", JSONObject().put("threadId", id).put("excludeTurns", true)) { fallback, fallbackError ->
                        if (fallback != null) finishOpenThread(id, currentOpen, fallback, false, onOpened)
                        else failOpenThread(currentOpen, fallbackError?.message)
                    }
                else -> failOpenThread(currentOpen, message)
            }
        }
    }

    private fun drainPendingOpen() {
        val pending = pendingOpenThread ?: return
        if (!pending.stillRequested(currentAgent(), openGeneration)) { pendingOpenThread = null; return }
        if (loading || sending || bootstrapping || backgroundTargets(pending.threadId) && backgroundSent) return
        pendingOpenThread = null
        openThread(pending.threadId, pending.silent, pending.archived)
    }

    private fun finishOpenThread(
        id: String,
        currentOpen: Int,
        result: JSONObject,
        isReadOnly: Boolean,
        onOpened: ((readOnly: Boolean) -> Unit)? = null,
    ) {
        if (!openActive(id, currentOpen)) return
        val thread = result.optJSONObject("thread"); if (thread == null) { failOpenThread(currentOpen, "会话响应无效"); return }
        ComposerMode.fromResponse(result)?.let { thread.put("codexrmCollaborationMode", it.wire) }
        fun render() {
            renderOpenThread(id, result, thread, isReadOnly)
            onOpened?.invoke(readOnly)
        }
        val hasSnapshotHistory = (isReadOnly && info.optBoolean("threadSnapshots")) ||
            (thread.optBoolean("codexrmProviderUnavailable") && result.has("nextCursor"))
        if (thread.string("historyMode") == "paginated" && !hasSnapshotHistory) {
            val params = JSONObject().put("threadId", id).put("limit", 30).put("sortDirection", "desc").put("itemsView", "full")
            rpc("thread/turns/list", params) { page, error ->
                if (!openActive(id, currentOpen)) return@rpc
                if (error != null || page == null) { failOpenThread(currentOpen, error?.message); return@rpc }
                val data = page.arrayAt("data"); val turns = JSONArray()
                for (index in data.length() - 1 downTo 0) turns.put(data.opt(index))
                thread.put("turns", turns); result.put("nextCursor", page.opt("nextCursor") ?: JSONObject.NULL)
                render()
            }
        } else render()
    }

    private fun renderOpenThread(id: String, result: JSONObject, thread: JSONObject, isReadOnly: Boolean) {
        val sameThread = id == currentThreadId
        if (!sameThread) rememberReading()
        val readingPosition = if (sameThread) messageList.readingPosition() else null
        val nextCursor = result.string("nextCursor").takeIf { !result.isNull("nextCursor") && it.isNotEmpty() }
        if (sameThread && nextCursor != null) retainOverlappingHistory(thread.arrayAt("turns"), readOnly)
        val retainedHistory = if (sameThread && nextCursor != null && historyOlder) {
            adapter.snapshot().filter { it.id in historyMessageIds }
        } else emptyList()
        val previousCursor = historyCursor
        saveDraft()
        currentThread = thread; currentThreadId = id; openingThreadId = ""; currentCwd = thread.string("cwd").ifEmpty { currentCwd }
        if (composerBinding.agentId != currentAgent() || composerBinding.threadId != id) {
            rebindComposer(ComposerBinding(currentAgent(), id, currentCwd))
        } else {
            val binding = composerBinding.copy(cwd = currentCwd)
            composerBinding = binding
            composerRestoreToken = composerRestoreToken.copy(binding = binding)
        }
        store.selectWorkspace(currentAgent(), currentCwd)
        archivedThreadId = if (result.optBoolean("codexrmArchived")) id else ""
        readOnly = isReadOnly; running = false; activeTurnId = ""; historyOlder = false
        historyCursor = nextCursor
        clearTranscript()
        val turns = thread.arrayAt("turns")
        for (index in 0 until turns.length()) renderTurn(turns.optJSONObject(index) ?: continue)
        if (readOnly) adapter.add(readOnlyMessage())
        if (retainedHistory.isNotEmpty()) {
            val merged = TranscriptState.prepend(adapter.snapshot(), retainedHistory)
            if (merged.historyIds.isNotEmpty()) {
                adapter.replace(merged.messages)
                historyMessageIds += merged.historyIds
                historyOlder = true
                historyCursor = previousCursor
            }
        }
        selectThreadModel(result, thread); loading = false; restoreDraft(composerRestoreToken); renderQueue(); loadMessageQueue(id)
        acceptShareForThread(id)
        if (archivedThreadId != id) {
            cacheConversation(thread)
            conversationPrefs.edit().putString("last:${currentAgent()}", id).apply()
        }
        pendingBranchDraft?.takeIf { it.thread == id }?.let(::applyBranchDraft)
        renderWorkspaces(); renderApproval(); updateControls()
        if (readingPosition != null && (readingPosition.anchor == null || adapter.positionOf(readingPosition.anchor.id) >= 0)) {
            messageList.restoreReadingPosition(readingPosition)
        } else {
            messageList.setSelection(adapter.count - 1)
        }
        if (archivedThreadId != id && readOnly) scheduleSnapshot()
        locateConversationJump()
    }

    private fun renderTurn(turn: JSONObject, collector: MutableList<ChatMessage>? = null) {
        if (collector != null) {
            val rows = TurnRenderer.messages(turn, readOnly).onEach { it.turnId = turn.string("id") }
            bindDuration(turn, rows)
            collector += rows
            return
        }
        latestTurn = TurnProgress.from(turn)
        userMessages.observeTurn(turn.string("id"))
        if (!readOnly && turn.string("status") == "inProgress") {
            running = true
            activeTurnId = turn.string("id")
            startedAt = turnStart(turn)
            val wait = turn.optLong("codexrmApprovalWaitMs", -1)
            if (wait >= 0 && online) {
                val scope = timerScope()
                val timer = ApprovalTimer(wait)
                for ((key, request) in requests) {
                    if (requestScopes[key] == scope && isPermission(request)) timer.open(key, android.os.SystemClock.elapsedRealtime())
                }
                timers[scope] = timer
            }
        }
        val turnItems = turn.arrayAt("items")
        for (itemIndex in 0 until turnItems.length()) turnItems.optJSONObject(itemIndex)?.let {
            if (it.string("id").isEmpty()) it.put("id", "${turn.string("id")}:item:$itemIndex")
            if (it.string("type") == "diff") latestDiff = it.string("diff")
            it.put("codexrmTurnTime", turn.optLong(if (it.string("type") == "userMessage") "startedAt" else "completedAt"))
            upsertItem(turn.string("id"), it, immediate = true,
                streaming = it.string("type") == "agentMessage" && turn.string("status") == "inProgress")
        }
        TurnRenderer.terminalMessages(turn, readOnly).forEach(adapter::add)
        bindDuration(turn, adapter.snapshot())
    }

    private fun bindDuration(turn: JSONObject, rows: List<ChatMessage>, observed: Long? = null, fallback: Long? = null) {
        if (turn.string("status") == "inProgress") return
        val duration = turnDuration(turn) ?: fallback ?: return
        val wait = turn.optLong("codexrmApprovalWaitMs", -1).takeIf { it >= 0 } ?: observed
        val id = turn.string("id")
        val last = rows.lastOrNull { it.turnId == id && it.kind == MessageKind.ASSISTANT && it.phase != "commentary" }
            ?: rows.lastOrNull { it.turnId == id && it.kind != MessageKind.TOOL } ?: return
        last.elapsed = taskTime(duration, wait)
        last.dirty = true
        dirtyMessageIds += last.id
    }

    private fun failOpenThread(currentOpen: Int, message: String?) {
        if (currentOpen != openGeneration) return
        shareForThread = null
        conversationJump = null
        pendingBranchDraft = null
        loading = false; openingThreadId = ""
        if (readOnly && archivedThreadId.isEmpty()) scheduleSnapshot()
        updateControls(); toast(compactThreadMessage(message).ifEmpty { "无法打开会话" })
    }

    private fun selectThreadModel(result: JSONObject, thread: JSONObject) {
        val (model, effort) = TurnModel.from(result, thread)
        if (model.isEmpty()) return
        if (effort.isNotEmpty()) thread.put("codexrmReasoningEffort", effort)
        val runtimeId = result.string("modelProvider").ifEmpty { thread.string("modelProvider") }
        thread.put("model", model)
        if (runtimeId.isNotEmpty()) thread.put("modelProvider", runtimeId)
        val provider = modelCatalog.threadProviderId(thread)
        if (applyExplicitChoice(provider)) return
        showModelOptions(provider, model, effort)
    }

    private fun loadOlderTurns() {
        val cursor = historyCursor ?: return
        if (!online || currentThreadId.isEmpty() || loading) return
        loading = true; updateControls()
        val id = currentThreadId
        val currentOpen = openGeneration
        val currentGeneration = generation
        val params = JSONObject().put("threadId", id).put("cursor", cursor).put("limit", 30).put("sortDirection", "desc").put("itemsView", "full")
        rpc("thread/turns/list", params) { page, error ->
            if (!active(currentGeneration) || currentOpen != openGeneration) return@rpc
            loading = false
            if (error != null || page == null || id != currentThreadId || cursor != historyCursor || cursor == page.string("nextCursor")) {
                conversationJump = null
                toast(error?.message ?: "无法读取更早的消息")
                updateControls()
                return@rpc
            }
            val data = page.arrayAt("data"); val older = ArrayList<ChatMessage>()
            for (index in data.length() - 1 downTo 0) {
                renderTurn(data.optJSONObject(index) ?: continue, older)
            }
            prependHistory(older)
            historyCursor = if (page.isNull("nextCursor")) null else page.string("nextCursor").takeIf { it.isNotEmpty() }
            historyOlder = true; updateControls()
            locateConversationJump()
        }
    }

    private fun prependHistory(older: List<ChatMessage>) {
        val merged = TranscriptState.prepend(adapter.snapshot(), older)
        val readingPosition = messageList.readingPosition()
        adapter.prepend(merged.messages.subList(0, merged.historyIds.size))
        historyMessageIds += merged.historyIds
        messageList.restoreReadingPosition(readingPosition)
    }

    private fun invalidateSnapshots() {
        snapshotRequestVersion++
        snapshotRunning = false
        handler.removeCallbacks(snapshotTicker)
        detachedThreads.reset()
    }

    private fun scheduleSnapshot() {
        handler.removeCallbacks(snapshotTicker)
        val polling = archivedThreadId != currentThreadId && (readOnly || detachedThreads.isDetached(currentThreadId))
        if (started && polling && currentThreadId.isNotEmpty() && online) handler.postDelayed(snapshotTicker, 3000)
    }

    private fun refreshSnapshot() {
        val detached = detachedThreads.isDetached(currentThreadId)
        if ((!readOnly && !detached) || snapshotRunning || !online || currentThreadId.isEmpty()) return
        snapshotRunning = true
        val requestVersion = ++snapshotRequestVersion
        val id = currentThreadId; val currentGeneration = generation
        rpc("codexrm/thread/snapshot", JSONObject().put("threadId", id)) { result, _ ->
            if (requestVersion != snapshotRequestVersion) return@rpc
            snapshotRunning = false
            val polling = readOnly || detachedThreads.isDetached(id)
            if (result != null && active(currentGeneration) && id == currentThreadId && polling) {
                val thread = result.optJSONObject("thread")
                if (thread != null) {
                    val cursor = result.optString("nextCursor").takeIf { !result.isNull("nextCursor") && it.isNotEmpty() }
                    replaceLatestSnapshot(thread, cursor)
                }
            }
            scheduleSnapshot()
        }
    }

    private fun retainOverlappingHistory(turns: JSONArray, wasReadOnly: Boolean) {
        val previous = currentThread?.arrayAt("turns")
        val oldest = turns.optJSONObject(0)?.string("id")?.takeIf { it.isNotEmpty() }
        val boundary = if (previous == null || oldest == null) -1 else
            (0 until previous.length()).indexOfFirst { previous.optJSONObject(it)?.string("id") == oldest }
        if (boundary < 0) {
            // A disjoint snapshot has a new cursor. Old pages can be loaded again.
            historyOlder = false
        } else if (boundary > 0 && previous != null) {
            for (index in 0 until boundary) {
                val turn = previous.optJSONObject(index) ?: continue
                TurnRenderer.messages(turn, wasReadOnly).mapTo(historyMessageIds) { it.id }
            }
            historyOlder = true
        }
    }

    private fun readOnlyMessage(): ChatMessage {
        val text = if (archivedThreadId == currentThreadId) "此会话已归档，可在侧栏底部的「工具」中恢复。"
            else "此会话被其他客户端占用，自动同步已保存的消息。结束原会话后可重新打开继续。"
        return ChatMessage("readonly", MessageKind.STATUS, "", text)
    }

    private fun replaceLatestSnapshot(thread: JSONObject, nextCursor: String?) {
        val wasReadOnly = readOnly
        val wasRunning = running
        val previousTurnId = activeTurnId
        val couldContinue = latestTurn?.canContinue == true
        val previousName = currentThread?.string("name").orEmpty()
        if (thread.objectAt("status").string("type") == "active") readOnly = true
        val turns = thread.arrayAt("turns")
        retainOverlappingHistory(turns, wasReadOnly)
        if (!historyOlder) historyCursor = nextCursor
        currentThread?.let { current ->
            for (key in listOf("model", "codexrmProvider", "codexrmProviderUnavailable")) {
                if (!thread.has(key) && current.has(key)) thread.put(key, current.opt(key))
            }
        }
        currentThread = thread
        latestTurn = turns.optJSONObject(turns.length() - 1)?.let(TurnProgress::from)
        running = false; activeTurnId = ""
        val latest = ArrayList<ChatMessage>()
        for (index in 0 until turns.length()) {
            val turn = turns.optJSONObject(index) ?: continue
            if (!readOnly && turn.string("status") == "inProgress") {
                running = true
                activeTurnId = turn.string("id")
                if (!wasRunning || previousTurnId != activeTurnId) startedAt = turnStart(turn)
            }
            renderTurn(turn, latest)
        }
        if (readOnly) latest += readOnlyMessage()
        val merged = TranscriptState.latest(adapter.snapshot(), historyMessageIds, latest, historyOlder)

        items.clear(); deltaBuffers.clear(); dirtyDeltaIds.clear(); dirtyMessageIds.clear(); userMessages.clear()
        for (index in 0 until turns.length()) {
            val turn = turns.optJSONObject(index) ?: continue
            userMessages.observeTurn(turn.string("id"))
            val turnItems = turn.arrayAt("items")
            for (itemIndex in 0 until turnItems.length()) {
                val item = turnItems.optJSONObject(itemIndex) ?: continue
                val itemId = item.string("id").ifEmpty { "${turn.string("id")}-${item.string("type")}" }
                if (!item.has("id")) item.put("id", itemId)
                if (item.string("type") == "commandExecution") item.put("aggregatedOutput", item.string("aggregatedOutput").bounded())
                items[itemId] = item
            }
        }
        historyMessageIds.clear(); historyMessageIds += merged.historyIds
        adapter.replaceSnapshot(merged.messages, messageList)
        if (previousTurnId != activeTurnId) renderApproval()
        if (wasReadOnly != readOnly || wasRunning != running || couldContinue != (latestTurn?.canContinue == true) ||
            previousName != thread.string("name")
        ) updateControls()
    }

    private fun attachmentDraftKey(): String = composerBinding.attachmentKey(::pathKey)

    private fun showAttachmentSheet() {
        if (attachmentSheet != null || !attachButton.isEnabled) return
        if (!online || !loaded) { toast("设备尚未连接或正在同步"); return }
        if (!info.has("attachments")) { toast("请更新本地 Agent 以支持文件和图片"); return }

        val sheet = PredictiveBackDialog(this)
        sheet.requestWindowFeature(Window.FEATURE_NO_TITLE)
        sheet.setTitle("添加附件")
        val panel = Ui.column(this).apply {
            accessibilityPaneTitle = "添加附件"
            background = Ui.rounded(ReferenceUi.card, Ui.dp(context, 30).toFloat(), ReferenceUi.border)
            setPadding(Ui.dp(context, 16), Ui.dp(context, 8), Ui.dp(context, 16), Ui.dp(context, 16))
        }
        fun addChoice(icon: String, label: String, action: () -> Unit) {
            val choice = Ui.column(this, false).apply {
                gravity = Gravity.CENTER_VERTICAL
                minimumHeight = Ui.dp(context, 65)
                background = Ui.ripple(Color.TRANSPARENT, Ui.dp(context, 22).toFloat())
                isFocusable = true
                contentDescription = label
                val bubble = FrameLayout(context).apply {
                    background = Ui.rounded(ReferenceUi.raised, Ui.dp(context, 24).toFloat())
                    addView(IconView(context, icon, Ui.TEXT), FrameLayout.LayoutParams(Ui.dp(context, 23), Ui.dp(context, 23), Gravity.CENTER))
                }
                addView(bubble, LinearLayout.LayoutParams(Ui.dp(context, 47), Ui.dp(context, 47)))
                addView(Ui.text(context, label, 17f).apply {
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                    setPaddingRelative(Ui.dp(context, 14), 0, 0, 0)
                })
                setOnClickListener { sheet.dismiss(); action() }
            }
            panel.addView(choice, matchWidth())
        }
        addChoice("camera", "拍照", ::startAttachmentCamera)
        addChoice("image", "照片") { pickAttachments(imagesOnly = true) }
        addChoice("paperclip", "文件") { pickAttachments(imagesOnly = false) }

        val container = ScrollView(this).apply {
            val margin = Ui.dp(context, 12)
            setPadding(margin, 0, margin, margin)
            addView(panel)
        }
        Ui.applyWindowInsets(container)
        sheet.setBackContent(container, BackMotion.SHEET)
        sheet.setCanceledOnTouchOutside(true)
        sheet.setOnDismissListener { if (attachmentSheet === sheet) attachmentSheet = null }
        sheet.window?.apply {
            setBackgroundDrawable(ColorDrawable(Color.TRANSPARENT))
            setGravity(Gravity.BOTTOM or Gravity.START)
            addFlags(WindowManager.LayoutParams.FLAG_DIM_BEHIND)
            setDimAmount(0.24f)
            addFlags(WindowManager.LayoutParams.FLAG_ALT_FOCUSABLE_IM)
        }
        attachmentSheet = sheet
        sheet.show()
        sheet.window?.setLayout(Ui.dp(this, minOf(320, (resources.configuration.screenWidthDp * .75).toInt())), ViewGroup.LayoutParams.WRAP_CONTENT)
    }

    private fun pickAttachments(imagesOnly: Boolean) {
        attachmentPickerKey = attachmentDraftKey()
        try {
            if (imagesOnly && Build.VERSION.SDK_INT >= 33) {
                try {
                    startActivityForResult(Intent(MediaStore.ACTION_PICK_IMAGES).apply {
                        type = "image/*"
                        putExtra(MediaStore.EXTRA_PICK_IMAGES_MAX, 10)
                    }, PICK_COMPOSER_ATTACHMENT)
                    return
                } catch (_: ActivityNotFoundException) {
                    // Fall back to the document picker if the system photo picker is absent.
                }
            }
            startActivityForResult(Intent(Intent.ACTION_OPEN_DOCUMENT).apply {
                addCategory(Intent.CATEGORY_OPENABLE)
                type = if (imagesOnly) "image/*" else "*/*"
                putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true)
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
            }, PICK_COMPOSER_ATTACHMENT)
        } catch (_: Exception) {
            attachmentPickerKey = ""
            toast(if (imagesOnly) "无法打开相册" else "无法打开文件选择器")
        }
    }

    private fun startAttachmentCamera() {
        attachmentPickerKey = attachmentDraftKey()
        // QR scanning declares CAMERA, so the permission must also be granted for ACTION_IMAGE_CAPTURE.
        if (checkSelfPermission(Manifest.permission.CAMERA) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(arrayOf(Manifest.permission.CAMERA), CAPTURE_ATTACHMENT_PERMISSION)
        } else {
            takeAttachmentPhoto()
        }
    }

    private var pendingAlbumSave: (() -> Unit)? = null

    internal fun withAlbumPermission(save: () -> Unit) {
        if (Build.VERSION.SDK_INT >= 29 || checkSelfPermission(Manifest.permission.WRITE_EXTERNAL_STORAGE) == PackageManager.PERMISSION_GRANTED) {
            save()
        } else if (pendingAlbumSave == null) {
            pendingAlbumSave = save
            requestPermissions(arrayOf(Manifest.permission.WRITE_EXTERNAL_STORAGE), ALBUM_WRITE_PERMISSION)
        }
    }

    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<String>, grantResults: IntArray) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == 907) {
            if (grantResults.firstOrNull() == PackageManager.PERMISSION_GRANTED) toast("任务通知已开启")
            else TaskMonitor.enable(this, currentAgent(), false)
            settingsPage?.refreshActionSummaries()
            return
        }
        if (workspaceFiles.onRequestPermissionsResult(requestCode, grantResults)) return
        if (requestCode == ALBUM_WRITE_PERMISSION) {
            val save = pendingAlbumSave
            pendingAlbumSave = null
            if (grantResults.firstOrNull() == PackageManager.PERMISSION_GRANTED) save?.invoke()
            else toast("保存到相册需要存储权限")
            return
        }
        if (requestCode != CAPTURE_ATTACHMENT_PERMISSION || attachmentPickerKey.isEmpty()) return
        if (grantResults.firstOrNull() == PackageManager.PERMISSION_GRANTED) {
            takeAttachmentPhoto()
        } else if (!shouldShowRequestPermissionRationale(Manifest.permission.CAMERA)) {
            showCameraPermissionSettings()
        } else {
            attachmentPickerKey = ""
            toast("拍照需要相机权限，也可以改用相册或文件")
        }
    }

    private fun showCameraPermissionSettings() {
        styledDialog(MiuixDialog.Builder(this)
            .setTitle("相机权限已关闭")
            .setMessage("系统不会再次弹出授权框。可在系统设置中允许相机；不授权也可以继续从相册或文件中添加。")
            .setPositiveButton("去系统设置") { _, _ ->
                try {
                    startActivity(Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:$packageName")))
                } catch (_: Exception) { toast("无法打开系统设置，请改用相册或文件") }
            }
            .setNeutralButton("选择相册") { _, _ -> pickAttachments(imagesOnly = true) }
            .setNegativeButton("选择文件") { _, _ -> pickAttachments(imagesOnly = false) })
    }

    private fun takeAttachmentPhoto() {
        var temporaryPhoto: File? = null
        try {
            val directory = File(cacheDir, "attachment-camera").apply { mkdirs() }
            val photo = File.createTempFile("IMG_", ".jpg", directory)
            temporaryPhoto = photo
            attachmentCameraFile = photo.name
            val uri = attachmentCameraUri(photo)
            startActivityForResult(Intent(MediaStore.ACTION_IMAGE_CAPTURE).apply {
                putExtra(MediaStore.EXTRA_OUTPUT, uri)
                clipData = ClipData.newRawUri("附件照片", uri)
                addFlags(ATTACHMENT_CAMERA_URI_FLAGS)
            }, PICK_COMPOSER_ATTACHMENT)
        } catch (_: Exception) {
            temporaryPhoto?.delete()
            attachmentCameraFile = ""
            attachmentPickerKey = ""
            toast("无法打开相机")
        }
    }

    private fun attachmentCameraUri(photo: File): Uri =
        FileProvider.getUriForFile(this, "$packageName.attachment-camera", photo)

    private fun receiveAttachments(resultCode: Int, data: Intent?) {
        val key = attachmentPickerKey
        attachmentPickerKey = ""
        val photo = attachmentCameraFile.takeIf(String::isNotEmpty)?.let { File(cacheDir, "attachment-camera/$it") }
        attachmentCameraFile = ""
        val uris = mutableListOf<Uri>()
        if (photo != null) {
            val uri = attachmentCameraUri(photo)
            revokeUriPermission(uri, ATTACHMENT_CAMERA_URI_FLAGS)
            if (resultCode == RESULT_OK && photo.length() > 0) uris += uri
            else if (resultCode == RESULT_OK) toast("相机没有返回照片")
        } else if (resultCode == RESULT_OK) {
            data?.clipData?.let { clips ->
                for (index in 0 until clips.itemCount) clips.getItemAt(index).uri?.let(uris::add)
            }
            if (uris.isEmpty()) data?.data?.let(uris::add)
        }
        if (key.isEmpty() || uris.isEmpty()) {
            photo?.delete()
            return
        }
        stageAttachments(key, uris) { photo?.delete() }
    }

    private fun stageAttachments(key: String, uris: List<Uri>, cleanup: () -> Unit = {}) {
        preparingAttachments = true
        renderAttachments()
        updateControls()
        attachmentStore.stage(key, uris) { error ->
            cleanup()
            if (isDestroyed) return@stage
            preparingAttachments = false
            renderAttachments()
            updateControls()
            toast(error)
        }
    }

    private fun editAttachmentMarkup(file: JSONObject, local: java.io.File) {
        if (openingMarkup || markupDialog != null || sending || preparingAttachments) return
        val key = attachmentDraftKey()
        val composerSession = openGeneration
        openingMarkup = true
        Thread({
            val result = runCatching { decodeMarkupBitmap(local) }
            handler.post {
                openingMarkup = false
                if (isDestroyed || !mainVisible || !resumed || sending || loading || preparingAttachments || composerSession != openGeneration ||
                    key != attachmentDraftKey() || attachmentFiles.none { it.string("draftId") == file.string("draftId") }) {
                    result.getOrNull()?.recycle()
                    return@post
                }
                result.onSuccess { bitmap ->
                    markupDialog = showAttachmentMarkup(this, bitmap, "标注图片") { annotated ->
                        preparingAttachments = true
                        renderAttachments()
                        updateControls()
                        attachmentStore.replaceWithMarkup(key, file, annotated) { error ->
                            if (!isDestroyed) {
                                preparingAttachments = false
                                renderAttachments()
                                updateControls()
                                toast(error ?: "标注已保存到草稿")
                            }
                        }
                    }.apply {
                        setOnDismissListener { markupDialog = null }
                    }
                }.onFailure { toast(if (it is IllegalArgumentException) it.message else "无法读取图片") }
            }
        }, "attachment-markup").start()
    }

    private fun renderAttachments() {
        if (!mainBuilt) return
        attachmentFiles = attachmentStore.load(attachmentDraftKey())
        attachmentScroll.visibility = if (attachmentFiles.isEmpty()) View.GONE else View.VISIBLE
        attachmentStatus.visibility = if (preparingAttachments || attachmentFiles.isNotEmpty()) View.VISIBLE else View.GONE
        attachmentStatus.text = if (preparingAttachments) "正在读取附件…" else "附件 · ${attachmentFiles.size}"
        attachmentRows.removeAllViews()
        attachmentProgress.clear()
        for (file in attachmentFiles) {
            val draftId = file.string("draftId")
            var imageProgress: TextView? = null
            val row = Ui.column(this, false).apply {
                gravity = Gravity.CENTER_VERTICAL
                background = Ui.rounded(Ui.SURFACE_ALT, Ui.dp(context, 9).toFloat(), Ui.BORDER)
                setPadding(Ui.dp(context, 6), Ui.dp(context, 4), Ui.dp(context, 4), Ui.dp(context, 4))
            }
            if (file.string("mimeType") in AttachmentStore.IMAGE_TYPES) {
                val local = runCatching { attachmentStore.localFile(file) }.getOrNull()
                if (local != null) {
                    val options = BitmapFactory.Options().apply { inJustDecodeBounds = true }
                    BitmapFactory.decodeFile(local.path, options)
                    options.inJustDecodeBounds = false
                    options.inSampleSize = 1
                    while (maxOf(options.outWidth, options.outHeight) / options.inSampleSize > 160) options.inSampleSize *= 2
                    val bitmap = BitmapFactory.decodeFile(local.path, options)
                    if (bitmap != null) {
                        val thumbnail = FrameLayout(this)
                        if (file.string("mimeType") != "image/gif" && !sending && !preparingAttachments) {
                            thumbnail.contentDescription = "标注 ${file.string("name")}"
                            thumbnail.isFocusable = true
                            thumbnail.background = Ui.ripple(Color.TRANSPARENT, Ui.dp(this, 6).toFloat())
                            thumbnail.setOnClickListener { editAttachmentMarkup(file, local) }
                        }
                        thumbnail.addView(ImageView(this).apply {
                            setImageBitmap(bitmap)
                            scaleType = ImageView.ScaleType.CENTER_CROP
                        }, FrameLayout.LayoutParams(-1, -1))
                        imageProgress = Ui.text(this, "", 11f, Color.WHITE).apply {
                            gravity = Gravity.CENTER
                            setBackgroundColor(0x99000000.toInt())
                            visibility = View.GONE
                        }
                        thumbnail.addView(imageProgress, FrameLayout.LayoutParams(-1, -1))
                        row.addView(thumbnail, LinearLayout.LayoutParams(Ui.dp(this, 48), Ui.dp(this, 48)))
                    }
                }
            }
            val state = if (draftId == failedUploadDraft) "上传失败 · 发送可重试" else AttachmentStore.sizeLabel(file.optLong("size"))
            val label = Ui.text(this, "${file.string("name")}\n$state", 12f).apply {
                maxLines = 2; maxWidth = Ui.dp(context, 140); ellipsize = android.text.TextUtils.TruncateAt.MIDDLE
                setPadding(Ui.dp(context, 6), 0, Ui.dp(context, 4), 0)
            }
            attachmentProgress[draftId] = imageProgress ?: label
            row.addView(label)
            row.addView(Ui.iconButton(this, "close", "移除 ${file.string("name")}", 36) {
                if (!sending && !preparingAttachments) { attachmentStore.remove(attachmentDraftKey(), file); renderAttachments(); updateSendState() }
            }.apply { isEnabled = !sending && !preparingAttachments })
            attachmentRows.addView(row, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, Ui.dp(this, 52)).apply { rightMargin = Ui.dp(this@MainActivity, 6) })
        }
    }

    private fun finishSentAttachments(key: String, files: List<JSONObject>) {
        for (file in files) attachmentStore.remove(key, file)
        saveDraft()
        if (key == attachmentDraftKey()) renderAttachments()
    }

    private fun retainSentAttachments(key: String, files: List<JSONObject>) {
        // Upload responses stay in their original agent/thread/cwd draft. Never migrate
        // Agent paths into whichever conversation happens to be visible on failure.
        if (key == attachmentDraftKey()) renderAttachments()
    }

    private fun canContinueTurn(): Boolean {
        if (currentThreadId.isEmpty() || readOnly || providerUnavailable || running || latestTurn?.canContinue != true) return false
        if (composer.text.isNotBlank() || attachmentFiles.isNotEmpty() || preparingAttachments || editingQueueDraft == composerBinding) return false
        val queue = messageQueues[currentThreadId]
        return queue == null || (!queue.optBoolean("dispatching") &&
            (queue.arrayAt("entries").length() == 0 || queue.optBoolean("paused")))
    }

    private fun stageSubmission(pending: PendingSend): Boolean {
        if (!outbox.stage(pending) { store.savePendingSends(pending.agentId, it) }) {
            toast("无法保存发送记录，消息未发送，输入内容已保留")
            return false
        }
        activePendingSendId = pending.id
        renderOutbox()
        return true
    }

    private fun deliveryParams(value: PendingSend, params: JSONObject): JSONObject = params.apply {
        if (value.tracked && info.optBoolean("deliveryReceipts")) put("codexrmDeliveryId", value.id)
    }

    private fun checkReceipt(value: PendingSend, attempt: Int = 0, manual: Boolean = false) {
        val transport = client
        if (!value.tracked || !online || transport == null || !info.optBoolean("deliveryReceipts")) {
            if (manual) verifyPendingSend(value)
            return
        }
        if (!outbox.canActOn(value, PendingSendStage.UNCONFIRMED) || value.agentId != currentAgent()) return
        val query = JSONObject().put("id", value.id).put("threadId", value.threadId)
        transport.request("codexrm/delivery/status", query, 10_000L) { receipt, _ ->
            if (client !== transport || currentAgent() != value.agentId ||
                !outbox.canActOn(value, PendingSendStage.UNCONFIRMED)) return@request
            if (receipt != null && outbox.acknowledged(value, receipt)) {
                outbox.confirmed(value.id)
                persistOutbox()
                if (value.questionId.isNotEmpty() && receipt.string("status") == "accepted") {
                    acceptedQuestionSubmissions.add(QuestionSubmission(value.agentId, value.threadId, value.questionId))
                }
                if (value.files.isNotEmpty()) finishSentAttachments(value.attachmentKey, value.files)
                toast(if (receipt.string("status") == "queued") "电脑已接收排队消息" else "已核实消息送达电脑")
                if (currentThreadId == value.threadId && loaded) {
                    scheduleSnapshot()
                    loadMessageQueue(value.threadId)
                }
                updateControls()
            } else if (manual) {
                if (receipt?.string("status") == "created" && value.threadId.isEmpty() && receipt.string("threadId").isNotEmpty()) {
                    toast("已找到新会话，尚未确认消息送达")
                    openThread(receipt.string("threadId"))
                } else verifyPendingSend(value)
            } else if (attempt < 3 && (receipt == null || receipt.string("status") == "pending")) {
                handler.postDelayed({ checkReceipt(value, attempt + 1) }, 2_000L shl attempt)
            }
        }
    }

    private fun continueTurn() {
        if (!canContinueTurn() || !online || !loaded || sending || loading || currentThreadId in deletingThreads) return
        val unresolved = outbox.matching(composerBinding, ::pathKey)
        if (unresolved.isNotEmpty()) { showPendingSend(unresolved.last().id); return }
        val text = "请从中断处继续完成上一项任务。先核对已完成的工作和当前状态，再处理剩余步骤。"
        val pending = PendingSend(
            UUID.randomUUID().toString(), currentAgent(), currentThreadId, currentCwd, text,
            emptyList(), attachmentDraftKey(), false, "", System.currentTimeMillis(), continuation = true, mode = composerMode(), tracked = info.optBoolean("deliveryReceipts"),
        )
        if (!stageSubmission(pending)) return
        sending = true; updateControls()
        startTurn(text, creating = false, openGeneration, emptyList(), pending)
    }

    private fun sendMessage(steer: Boolean) = submitMessage(steer)

    private fun submitMessage(steer: Boolean) {
        if (currentThreadId in deletingThreads) { toast("正在处理此对话"); return }
        if (editingQueueDraft == composerBinding) return
        val unresolved = outbox.matching(composerBinding, ::pathKey)
        val originalText = composer.text.toString()
        val command = PlanCommand.parse(originalText)
        if (command != null) {
            if (steer) return // A turn being steered cannot change its collaboration mode.
            if (!setComposerMode(if (command.prompt.isEmpty()) (composerMode() ?: ComposerMode.DEFAULT).toggle() else ComposerMode.PLAN)) return
            setComposerText(command.prompt)
            saveDraft()
        }
        val submittedText = command?.prompt ?: originalText
        val text = submittedText.trim()
        val files = attachmentFiles.toList()
        if (command?.prompt?.isEmpty() == true || (text.isEmpty() && files.isEmpty()) || loading || preparingAttachments) return
        if (!steer && files.isEmpty() && text.isNotEmpty() && canQueueText(unresolved)) {
            enqueueText(submittedText)
            return
        }
        unresolved.firstOrNull()?.let { showPendingSend(it.id); return }
        if (sending || backgroundTargets(currentThreadId) && backgroundSent) return
        if (providerUnavailable) { toast(providerSwitchHint); return }
        if (!online || !loaded) { toast("设备尚未连接或正在同步"); return }
        if (readOnly) {
            toast("此会话为只读，请新建会话")
            return
        }
        if (running && !steer && !info.optBoolean("messageQueue")) { toast("请更新本地 Agent 以支持排队发送"); return }
        if (files.isNotEmpty() && !info.has("attachments")) { toast("请更新本地 Agent 以支持文件和图片"); return }
        val sender = client ?: return
        val key = attachmentDraftKey()
        val pending = PendingSend(
            UUID.randomUUID().toString(), currentAgent(), currentThreadId, currentCwd,
            submittedText, files, key, steer, activeTurnId, System.currentTimeMillis(), mode = composerMode(),
            tracked = info.optBoolean("deliveryReceipts"),
        )
        if (!stageSubmission(pending)) return
        val currentGeneration = generation
        uploadingDraft = ""
        failedUploadDraft = ""
        sending = true; updateControls()
        val relayImages = info.optJSONObject("attachments")?.optBoolean("relayImages") == true
        AttachmentUploader(attachmentStore, sender, relayImages).upload(key, files, { file, percent ->
            if (active(currentGeneration)) {
                uploadingDraft = file.string("draftId")
                attachmentProgress[uploadingDraft]?.apply {
                    this.text = if (parent is FrameLayout) "$percent%" else "${file.string("name")}\n上传 $percent%"
                    visibility = View.VISIBLE
                }
            }
        }) { error ->
            if (!active(currentGeneration)) return@upload
            if (error != null) {
                failedUploadDraft = uploadingDraft
                outbox.failed(pending.id, outcomeUnknown = false); activePendingSendId = ""; persistOutbox()
                sending = false; renderAttachments(); updateControls(); toast(error.message); return@upload
            }
            uploadingDraft = ""
            imageLoader.retain(files, attachmentStore) { cacheError ->
                if (!active(currentGeneration)) return@retain
                if (cacheError != null) {
                    outbox.failed(pending.id, outcomeUnknown = false); activePendingSendId = ""; persistOutbox()
                    sending = false; renderAttachments(); updateControls(); toast(cacheError.message); return@retain
                }
                val remaining = ComposerText.afterSuccessfulSend(composer.text.toString(), submittedText)
                if (remaining != composer.text.toString()) setComposerText(remaining)
                saveDraft()
                dispatchMessage(text, steer, files, pending)
            }
        }
    }

    private fun canQueueText(pending: List<PendingSend> = outbox.matching(composerBinding, ::pathKey)): Boolean {
        val offlineOrSyncing = !online || !loaded || cachedAt != 0L
        return device != null && archivedThreadId.isEmpty() && (!readOnly || offlineOrSyncing) &&
            (offlineOrSyncing || sending || pending.any { it.stage == PendingSendStage.QUEUED })
    }

    private fun enqueueText(text: String) {
        val binding = composerBinding
        val before = outbox.values()
        val pending = PendingSend(UUID.randomUUID().toString(), binding.agentId, binding.threadId, binding.cwd,
            text, emptyList(), attachmentDraftKey(), false, "", System.currentTimeMillis(),
            mode = composerMode() ?: ComposerMode.DEFAULT)
        outbox.enqueue(pending)
        val workspace = if (binding.threadId.isEmpty()) pathKey(binding.cwd) else null
        if (!store.savePendingSends(binding.agentId, outbox.values(), binding, "", workspace)) {
            outbox.restore(before)
            toast("无法保存待发消息，输入内容已保留")
            return
        }
        setComposerText("")
        updateControls()
        jumpToLatest()
    }

    private fun drainWaitingMessages() {
        if (!canDrainOutbox() || backgroundDelivery != null) return
        val value = nextVisibleSend()
        if (value == null) {
            val other = outbox.nextOther(composerBinding, ::pathKey, ::canTryOtherSend) ?: return
            deliverInBackground(other)
            return
        }
        val inFlight = markSending(value) ?: return
        activePendingSendId = value.id
        sending = true
        dispatchMessage(value.submittedText.trim(), false, emptyList(), inFlight)
        updateControls()
    }

    private fun nextVisibleSend(): PendingSend? = if (!running && !readOnly && cachedAt == 0L && currentThreadId !in deletingThreads &&
        !providerUnavailable && !agentQueueBusy(currentThreadId)) {
        outbox.next(composerBinding, ::pathKey)
    } else null

    private fun canDrainOutbox() = started && mainVisible && online && loaded && !bootstrapping && !sending &&
        !loading && pendingOpenThread == null && client != null

    private fun agentQueueBusy(id: String): Boolean = messageQueues[id]?.let {
        it.optBoolean("dispatching") || it.arrayAt("entries").length() > 0
    } == true

    private fun target(value: PendingSend) = OutboxTarget(value.threadId,
        if (value.threadId.isEmpty()) pathKey(value.cwd) else "")

    private fun backgroundTargets(id: String) = id.isNotEmpty() && backgroundDelivery?.let { outbox.get(it.id)?.threadId == id || it.threadId == id } == true

    private fun canTryOtherTarget(value: PendingSend) = value.threadId !in deletingThreads &&
        (value.threadId.isEmpty() || threads.any { it.id == value.threadId })

    private fun canTryOtherSend(value: PendingSend): Boolean = canTryOtherTarget(value) &&
        (outboxWaitUntil[target(value)] ?: 0L) <= android.os.SystemClock.elapsedRealtime()

    private fun markSending(value: PendingSend): PendingSend? {
        if (outbox.get(value.id) != value) return null // Still cancellable during read-only prerequisites.
        val inFlight = value.copy(stage = PendingSendStage.WAITING, tracked = info.optBoolean("deliveryReceipts"))
        if (outbox.stage(inFlight) { store.savePendingSends(value.agentId, it) }) return inFlight
        toast("无法保存发送状态，消息仍在等待")
        return null
    }

    private fun abandonBackgroundDelivery() {
        backgroundTurns.abandonAttempt().forEach { cacheBackgroundTurn(it) }
        val value = backgroundDelivery ?: return
        if (backgroundSent) {
            outbox.failed(value.id, outcomeUnknown = true)
            persistOutbox()
        }
        backgroundDelivery = null
        backgroundSent = false
    }

    private fun deliverInBackground(value: PendingSend) {
        val transport = client ?: return
        backgroundDelivery = value
        backgroundSent = false
        // All async steps use the immutable destination, never the current UI's thread/model/draft.
        fun active() = backgroundDelivery === value && transport === client && online && currentAgent() == value.agentId
        fun finish(defer: Boolean = false) {
            backgroundTurns.finishAttempt()
            if (defer) outboxWaitUntil[target(value)] = android.os.SystemClock.elapsedRealtime() + 4_000L
            else outboxWaitUntil.remove(target(value))
            backgroundSent = false
            backgroundDelivery = null
            updateControls()
        }
        fun fail(error: Exception?) {
            val outcomeUnknown = error is RpcOutcomeUnknown
            if (outcomeUnknown) backgroundTurns.abandonAttempt().forEach { cacheBackgroundTurn(it) }
            outbox.failed(value.id, outcomeUnknown)
            persistOutbox()
            if (outcomeUnknown) outbox.get(value.id)?.let { checkReceipt(it) }
            finish()
        }
        fun reject(message: String) {
            outbox.update(value.copy(stage = PendingSendStage.REJECTED))
            persistOutbox()
            toast(message)
            finish()
        }
        fun start(destination: PendingSend, thread: JSONObject, result: JSONObject, creating: Boolean = false) {
            if (!active()) return
            val id = destination.threadId
            if (!creating && (id == currentThreadId || id == openingThreadId || id == pendingOpenThread?.threadId)) { finish(); return }
            if (id in deletingThreads || thread.optBoolean("codexrmArchived")) { finish(defer = true); return }
            val (model, effort) = TurnModel.from(result, thread)
            val params = turnParams(id, destination.submittedText.trim(), emptyList(), destination.mode, model, effort)
            if (params == null) {
                if (creating) fail(IllegalStateException("找不到计划模式所需的模型")) else reject("找不到计划模式所需的模型")
                return
            }
            val submission = if (creating) destination else markSending(destination)
            if (submission == null) { finish(defer = outbox.get(value.id) == value); return }
            backgroundSent = true
            backgroundTurns.awaitAcknowledgement(id)
            transport.request("turn/start", deliveryParams(submission, params)) { accepted, error ->
                if (!active()) return@request
                if (accepted == null || error != null) {
                    if (desktopWriterConflict(error)) {
                        // The writer rejected the turn before starting it. Keep the original
                        // destination and retry only after the writer can be acquired again.
                        val waiting = outbox.get(value.id)?.copy(stage = PendingSendStage.QUEUED)
                        if (waiting != null) {
                            outbox.update(waiting)
                            persistOutbox()
                        }
                        finish(defer = true)
                    } else fail(error)
                    return@request
                }
                outbox.confirmed(value.id)
                persistOutbox()
                val turn = accepted.optJSONObject("turn")
                if (turn != null) {
                    val receipt = backgroundTurns.acknowledge(id, turn)
                    cacheBackgroundTurn(receipt, thread, destination.submittedText.trim(), destination.mode)
                    if (receipt.turn.string("status") == "inProgress") {
                        threadList.updateActivity(id, active = true, updatedAt = System.currentTimeMillis() / 1000, turnId = receipt.turn.string("id"))
                    }
                }
                if (creating) transport.request("thread/name/set", JSONObject().put("threadId", id)
                    .put("name", destination.submittedText.lineSequence().first().take(40))) { _, _ -> }
                saveConversationIndex()
                renderWorkspaces()
                finish()
            }
        }
        if (value.threadId.isEmpty()) {
            val path = value.cwd.ifEmpty { info.string("cwd") }
            val (provider, model, preferredEffort) = store.modelPreference(value.agentId, pathKey(path))
            val choice = modelCatalog.selectedOption(modelCatalog.options(provider), provider, model)
            val submission = markSending(value) ?: run { finish(defer = outbox.get(value.id) == value); return }
            backgroundSent = true
            val params = threadStartParams(path, choice)
            transport.request("thread/start", deliveryParams(submission, params)) { result, error ->
                if (!active()) return@request
                val thread = result?.optJSONObject("thread")
                val id = thread?.string("id").orEmpty()
                if (result == null || thread == null || id.isEmpty()) { fail(error); return@request }
                val realPath = thread.string("cwd").ifEmpty { path }
                val binding = ComposerBinding(value.agentId, id, realPath)
                val updated = outbox.threadStarted(value.id, id, realPath, binding.attachmentKey(::pathKey))
                    ?: run { finish(); return@request }
                outbox.moveQueued(ComposerBinding(value.agentId, "", value.cwd), binding, ::pathKey)
                threadList.addCreated(ProtocolFormatter.thread(thread).copy(cwd = realPath, updatedAt = System.currentTimeMillis() / 1000))
                if (!persistOutbox()) { reject("无法保存新会话，消息未发送"); return@request }
                if (preferredEffort.isNotEmpty() && choice?.efforts?.contains(preferredEffort) == true) {
                    result.put("reasoningEffort", preferredEffort)
                }
                start(updated, thread, result, creating = true)
            }
            return
        }
        val id = value.threadId
        fun resume() {
            if (!active()) return
            if (outbox.get(value.id) != value || !canTryOtherTarget(value) || id == currentThreadId || id == openingThreadId) { finish(); return }
            transport.request("thread/resume", JSONObject().put("threadId", id).put("excludeTurns", true), timeoutMs = 20_000) { result, error ->
                if (!active()) return@request
                if (outbox.get(value.id) != value) { finish(); return@request }
                val thread = result?.optJSONObject("thread")
                when {
                    // This prerequisite has not submitted the user's message; keep it cancellable.
                    desktopWriterConflict(error) || error is RpcOutcomeUnknown -> finish(defer = true)
                    thread == null || thread.string("id") != id -> reject(compactThreadError(error, "无法恢复待发消息的会话"))
                    thread.optBoolean("codexrmProviderUnavailable") || result.optBoolean("codexrmArchived") ||
                        thread.objectAt("status").string("type") == "active" || agentQueueBusy(id) -> finish(defer = true)
                    else -> start(value, thread, result)
                }
            }
        }
        if (info.optBoolean("messageQueue")) {
            transport.request("codexrm/queue/list", JSONObject().put("threadId", id), timeoutMs = 15_000) { queue, _ ->
                if (!active()) return@request
                if (queue != null) acceptMessageQueue(queue)
                if (queue == null || agentQueueBusy(id)) finish(defer = true) else resume()
            }
        } else resume()
    }

    private fun cacheBackgroundTurn(
        update: BackgroundTurnUpdate, thread: JSONObject? = null, acknowledgedText: String = "", mode: ComposerMode? = null,
    ) {
        val agent = currentAgent()
        if (agent.isEmpty() || update.turn.string("id").isEmpty()) return
        val source = thread?.let { JSONObject(it.toString()) }
        conversationCache.update(agent, update.threadId) { existing ->
            val cached = existing?.optJSONObject("thread") ?: source ?: JSONObject().put("id", update.threadId)
            if (source != null) for (key in source.keys()) if (!cached.has(key) && key != "turns") cached.put(key, source.opt(key))
            val updated = update.mergeInto(cached, acknowledgedText)
            mode?.let { updated.put("codexrmCollaborationMode", it.wire) }
            (existing ?: JSONObject()).put("thread", cachedThreadTail(updated)).put("savedAt", System.currentTimeMillis())
        }
    }

    private fun flushBackgroundTranscript() {
        handler.removeCallbacks(flushBackgroundTurns)
        backgroundTurns.drainUpdates().forEach { cacheBackgroundTurn(it) }
    }

    private fun cancelQueuedMessage(value: PendingSend) {
        if (!outbox.canActOn(value, PendingSendStage.QUEUED, PendingSendStage.REJECTED)) {
            toast("消息状态已变化，请重新打开")
            return
        }
        val before = outbox.values()
        if (!outbox.cancelQueued(value.id)) return
        if (!store.savePendingSends(outboxOwnerAgentId, outbox.values())) {
            outbox.restore(before)
            toast("无法保存取消结果，消息仍在等待")
            return
        }
        updateControls()
        toast("已取消发送")
    }

    private fun threadStartParams(cwd: String, choice: ModelOption?): JSONObject = JSONObject().apply {
        put("sandbox", store.sandbox).put("approvalPolicy", store.approvalPolicy)
        if (cwd.isNotEmpty()) put("cwd", cwd)
        choice?.let { put("model", it.model).put("codexrmProvider", it.providerId) }
    }

    private fun dispatchMessage(text: String, steer: Boolean, files: List<JSONObject>, pending: PendingSend) {
        val sendOpenGeneration = openGeneration
        if (running) sendFollowup(text, steer, sendOpenGeneration, files, pending)
        else if (currentThread == null) {
            rpc("thread/start", deliveryParams(pending, threadStartParams(currentCwd, selectedModel()))) { result, error ->
                if (sendOpenGeneration != openGeneration) return@rpc
                if (error != null || result == null) { failSend(pending, error); return@rpc }
                val startedThread = result.optJSONObject("thread")
                val threadId = startedThread?.string("id").orEmpty()
                if (startedThread == null || threadId.isEmpty()) {
                    failSend(pending, null, "新会话响应无效")
                    return@rpc
                }
                currentThread = startedThread
                currentThreadId = threadId
                val (model, effort) = TurnModel.from(result, startedThread)
                if (model.isNotEmpty()) startedThread.put("model", model)
                if (effort.isNotEmpty()) startedThread.put("codexrmReasoningEffort", effort)
                val summary = ProtocolFormatter.thread(startedThread)
                currentCwd = summary.cwd.ifEmpty { currentCwd }
                threadList.addCreated(summary.copy(
                    cwd = currentCwd,
                    updatedAt = summary.lastActivityAt.takeIf { it != 0L } ?: System.currentTimeMillis() / 1000,
                ))
                val previousBinding = composerBinding
                val previousMode = composerMode()
                val pendingText = composer.text.toString()
                val newBinding = ComposerBinding(currentAgent(), currentThreadId, currentCwd)
                rebindComposer(newBinding)
                val newAttachmentKey = newBinding.attachmentKey(::pathKey)
                outbox.moveQueued(previousBinding, newBinding, ::pathKey)
                if (pending.attachmentKey != newAttachmentKey) {
                    val merged = LinkedHashMap<String, JSONObject>()
                    (attachmentStore.load(newAttachmentKey) + attachmentStore.load(pending.attachmentKey)).forEach {
                        merged[it.string("draftId").ifEmpty { it.string("path") }] = it
                    }
                    attachmentStore.save(newAttachmentKey, merged.values.toList())
                    attachmentStore.save(pending.attachmentKey, emptyList())
                }
                if (previousMode != null) {
                    store.saveComposerMode(composerBinding, pathKey(currentCwd), previousMode)
                    store.saveComposerMode(previousBinding, pathKey(previousBinding.cwd), null)
                }
                val threadPending = outbox.threadStarted(pending.id, currentThreadId, currentCwd, newAttachmentKey)
                    ?: pending.copy(threadId = currentThreadId, cwd = currentCwd, attachmentKey = newAttachmentKey)
                val bound = persistOutbox()
                setComposerText(pendingText); renderAttachments(); saveDraft()
                val previousWorkspace = if (previousBinding.threadId.isEmpty()) pathKey(previousBinding.cwd) else null
                store.saveDraft(previousBinding.agentId, previousBinding.threadId, "", previousWorkspace)
                conversationPrefs.edit().putString("last:${currentAgent()}", currentThreadId).apply()
                saveConversationIndex()
                renderWorkspaces()
                updateControls()
                if (!bound) failSend(threadPending, IOException("无法保存新会话，消息未发送"))
                else startTurn(text, creating = true, sendOpenGeneration, files, threadPending)
            }
        } else startTurn(text, creating = false, sendOpenGeneration, files, pending)
    }

    private fun startTurn(
        text: String,
        creating: Boolean,
        sendOpenGeneration: Int,
        files: List<JSONObject>,
        pending: PendingSend,
        resumeIfUnloaded: Boolean = !creating,
    ) {
        val threadId = currentThreadId
        val params = turnParams(threadId, text, files, pending.mode)
        if (params == null) { failStartTurn(pending, files, IllegalStateException("找不到计划模式所需的模型，请选择模型后重试")); return }
        rememberReading()
        val optimisticId = pending.id
        val input = params.arrayAt("input")
        userMessages.begin(optimisticId, input)
        adapter.add(optimisticUserMessage(optimisticId, input, pending.createdAt))
        val previousTurn = latestTurn
        rpc("turn/start", deliveryParams(pending, params)) { result, error ->
            if (sendOpenGeneration != openGeneration || currentThreadId != threadId || activePendingSendId != pending.id) return@rpc
            if (error != null || result == null) {
                userMessages.cancel(optimisticId); adapter.remove(optimisticId)
                if (resumeIfUnloaded && threadNeedsResume(error, threadId)) {
                    val params = JSONObject().put("threadId", threadId).put("excludeTurns", true)
                    rpc("thread/resume", params) resume@{ resumed, resumeError ->
                        if (sendOpenGeneration != openGeneration || currentThreadId != threadId || activePendingSendId != pending.id) return@resume
                        val resumedThread = resumed?.optJSONObject("thread")
                        if (resumedThread?.optBoolean("codexrmProviderUnavailable") == true) {
                            currentThread?.put("codexrmProviderUnavailable", true)
                            renderQueue()
                            failStartTurn(pending, files, IllegalStateException(providerSwitchHint))
                        } else if (resumedThread?.string("id") == threadId) {
                            startTurn(text, creating, sendOpenGeneration, files, pending, resumeIfUnloaded = false)
                        } else failStartTurn(pending, files, resumeError ?: error)
                    }
                } else failStartTurn(pending, files, error)
                return@rpc
            }
            confirmForegroundSend(pending.id)
            finishSentAttachments(pending.attachmentKey, files)
            params.string("model").takeIf { it.isNotEmpty() }?.let { currentThread?.put("model", it) }
            val turn = result.optJSONObject("turn"); if (turn == null) {
                reconcileUserMessage(optimisticId, "")
                updateControls(); return@rpc
            }
            val started = TurnProgress.from(turn)
            if (latestTurn == previousTurn) {
                latestTurn = started
                activeTurnId = started.id
                renderApproval()
                running = started.status == "inProgress"
                startedAt = turnStart(turn)
                if (running) {
                    timers.putIfAbsent(timerScope(), ApprovalTimer())
                    threadList.updateActivity(threadId, active = true, updatedAt = startedAt / 1000, turnId = started.id)
                    renderWorkspaces()
                }
            }
            reconcileUserMessage(optimisticId, started.id)
            val turnItems = turn.arrayAt("items")
            for (index in 0 until turnItems.length()) {
                val item = turnItems.optJSONObject(index) ?: continue
                upsertItem(started.id, item, immediate = true)
            }
            if (started.status != "inProgress") finishReplyRendering(started)
            pending.mode?.let { currentThread?.put("codexrmCollaborationMode", it.wire) }
            cacheTurn(turn, text)
            if (creating) rpc("thread/name/set", JSONObject().put("threadId", threadId).put("name", text.ifEmpty { files.firstOrNull()?.string("name").orEmpty() }.lineSequence().first().take(40))) { _, _ -> }
            updateControls()
        }
    }

    private fun sendFollowup(text: String, steer: Boolean, sendOpenGeneration: Int, files: List<JSONObject>, pending: PendingSend) {
        val threadId = currentThreadId
        val turnId = pending.expectedTurnId
        val params = if (steer) {
            val input = ProtocolFormatter.input(text, files)
            userMessages.begin(pending.id, input, turnId)
            adapter.add(optimisticUserMessage(pending.id, input, pending.createdAt))
            JSONObject().put("threadId", threadId).put("expectedTurnId", turnId).put("input", input)
        } else turnParams(threadId, text, files, pending.mode)
        if (params == null) { failSend(pending, null, "找不到计划模式所需的模型，请选择模型后重试"); return }
        rpc(if (steer) "turn/steer" else "codexrm/queue/add", deliveryParams(pending, params)) { result, error ->
            if (sendOpenGeneration != openGeneration) return@rpc
            if (error != null) {
                if (steer) { userMessages.cancel(pending.id); adapter.remove(pending.id) }
                retainSentAttachments(pending.attachmentKey, files)
                failSend(pending, error)
                return@rpc
            }
            confirmForegroundSend(pending.id)
            if (steer) reconcileUserMessage(pending.id, result?.string("turnId").ifNullOrEmpty(turnId))
            finishSentAttachments(pending.attachmentKey, files)
            if (!steer) result?.let(::acceptMessageQueue)
            toast(if (steer) "补充指令已发送" else "消息已排队")
            updateControls()
        }
    }

    private fun confirmForegroundSend(id: String) {
        sending = false
        activePendingSendId = ""
        outbox.confirmed(id)
        persistOutbox()
    }

    private fun failStartTurn(pending: PendingSend, files: List<JSONObject>, error: Exception?) {
        val conflict = desktopWriterConflict(error)
        retainSentAttachments(pending.attachmentKey, files)
        failSend(pending, error, showToast = !conflict)
        if (conflict) {
            if (canCloseCodexDesktop()) confirmCodexDesktopClose(writerConflict = true)
            else if (info.optBoolean("closeCodexDesktop")) toast("会话仍被占用，更新电脑 Agent 后可强制关闭桌面 Codex")
            else toast("会话仍被占用，请关闭桌面 Codex 后重试")
        }
    }

    private fun failSend(pending: PendingSend, error: Exception?, fallback: String = "消息发送失败", showToast: Boolean = true) {
        val unknown = error is RpcOutcomeUnknown
        sending = false; activePendingSendId = ""
        outbox.failed(pending.id, unknown); persistOutbox()
        if (unknown) outbox.get(pending.id)?.let { checkReceipt(it) }
        if (!unknown && !pending.continuation && !pending.queuedSubmission) {
            val restored = ComposerText.afterFailedSend(composer.text.toString(), pending.submittedText)
            if (restored != composer.text.toString()) setComposerText(restored)
            saveDraft()
        }
        updateControls()
        if (showToast) toast(if (unknown) "发送状态未确认，内容已保留。请先核对会话历史；不会自动重发。" else compactThreadError(error, fallback))
    }

    private fun turnParams(
        threadId: String, text: String, files: List<JSONObject> = emptyList(), mode: ComposerMode? = null,
        model: String = selectedModel()?.model.orEmpty().ifEmpty {
            currentThread?.string("model").orEmpty().ifEmpty { modelCatalog.defaultModel() }
        },
        effort: String = selectedEffort().ifEmpty {
            selectedModel()?.defaultEffort.orEmpty().ifEmpty { currentThread?.string("codexrmReasoningEffort").orEmpty() }
        },
    ): JSONObject? {
        val params = JSONObject().put("threadId", threadId).put("approvalPolicy", store.approvalPolicy)
            .put("sandboxPolicy", ProtocolFormatter.sandboxPolicy(store.sandbox))
            .put("input", ProtocolFormatter.input(text, files))
        if (mode != null) {
            if (model.isEmpty()) return null
            mode.applyTo(params, model, effort)
        } else if (threadId == currentThreadId && selectedModel() != null) {
            params.put("model", selectedModel()?.model)
            if (effort.isNotEmpty()) params.put("effort", effort)
        }
        return params
    }

    private fun stopTurn() {
        if (readOnly || !running || activeTurnId.isEmpty() || sending) return
        rpc("turn/interrupt", JSONObject().put("threadId", currentThreadId).put("turnId", activeTurnId)) { _, error -> toast(compactThreadError(error, "已请求停止任务，排队消息将保留")) }
    }

    // Keep a distinct name from Listener.onRpcEvent so forwarding cannot recurse into the listener.
    private fun handleRpcEvent(message: JSONObject) {
        if (message.has("id")) {
            val key = requestKey(message.opt("id"))
            val params = message.objectAt("params")
            if (requests.putIfAbsent(key, message) != null) return
            val scope = ApprovalScope(currentAgent(), params.string("threadId"), params.string("turnId"))
            requestScopes[key] = scope
            if (isPermission(message)) timers[scope]?.open(key, android.os.SystemClock.elapsedRealtime())
            renderApproval(); return
        }
        val method = message.string("method"); val params = message.objectAt("params")
        when (method) {
            "codexrm/thread/providerChanged" -> {
                if (currentThreadId != params.string("threadId")) return
                contextByThread.remove(currentThreadId)
                val provider = params.string("providerId")
                val model = params.string("model")
                val effort = if (currentThread?.string("model") == model) selectedEffort() else ""
                currentThread?.put("codexrmProvider", provider)?.put("model", model)?.remove("codexrmProviderUnavailable")
                showModelOptions(provider, model, effort)
                if (model.isNotEmpty()) explicitModelChoice = ModelChoice(currentThreadId, provider, model, selectedEffort())
                renderQueue(); updateControls()
                return
            }
            "codexrm/thread/detached" -> {
                if (detachedThreads.detach(currentThreadId, params.string("threadId"))) scheduleSnapshot()
                return
            }
            "codexrm/thread/loaded" -> {
                val id = params.string("threadId")
                if (id == currentThreadId) {
                    val wasDetached = detachedThreads.loaded(id)
                    if (wasDetached || readOnly) {
                        invalidateSnapshots()
                        readOnly = false
                        adapter.remove("readonly")
                        updateControls()
                    }
                }
                return
            }
            "codexrm/queue/updated" -> { acceptMessageQueue(params); return }
            "codexrm/request/resolved", "serverRequest/resolved" -> {
                val id = params.opt("id") ?: params.opt("requestId"); if (id != null) {
                    val key = requestKey(id)
                    requestScopes.remove(key)?.let { timers[it]?.resolve(key, android.os.SystemClock.elapsedRealtime()) }
                    requests.remove(key); responding.remove(key)
                }
                renderApproval(); return
            }
            "codexrm/request/failed" -> {
                params.opt("id")?.let { responding.remove(requestKey(it)) }
                toast(params.string("message").ifEmpty { "操作未发送，请重试" }); renderApproval(); return
            }
            "thread/started" -> { params.optJSONObject("thread")?.let { loadThreads(generation) }; return }
            "thread/name/updated" -> {
                if (currentThreadId == params.string("threadId")) {
                    currentThread?.put("name", params.string("threadName").ifEmpty { params.string("name") }); updateControls()
                }
                loadThreads(generation); return
            }
            "thread/archived", "thread/deleted" -> {
                refreshRemovedThread(params.string("threadId"), deleted = method == "thread/deleted")
                return
            }
            "thread/unarchived" -> { loadThreads(generation); loadConversationPins(); return }
        }
        val turn = params.optJSONObject("turn")
        val threadId = params.string("threadId").ifEmpty { turn?.string("threadId").orEmpty() }
        val scope = ApprovalScope(currentAgent(), threadId, turn?.string("id").orEmpty())
        if (method == "thread/tokenUsage/updated" || method == "thread/compacted" ||
            method == "item/completed" && params.objectAt("item").string("type") == "contextCompaction") {
            val label = contextUsage(params.objectAt("tokenUsage"))
            if (threadId.isNotBlank()) {
                if (label == null) contextByThread.remove(threadId) else contextByThread[threadId] = label
                if (currentThreadId == threadId) updateControls()
            }
            if (method != "item/completed") return
        }
        if (method == "turn/started" && scope.complete) {
            contextByThread.remove(threadId)
            timers.putIfAbsent(scope, ApprovalTimer())
        }
        val observedWait = if (method == "turn/completed") timers.remove(scope)?.elapsed(android.os.SystemClock.elapsedRealtime()) else null
        // Keep listening if the user opens a tracked chat while its background turn is still running.
        val wasDirty = backgroundTurns.hasPendingUpdates
        backgroundTurns.record(threadId, method, params)?.let { cacheBackgroundTurn(it) }
        if (!wasDirty && backgroundTurns.hasPendingUpdates) handler.postDelayed(flushBackgroundTurns, 500)
        if (method == "turn/started" || method == "turn/completed") {
            val updatedAt = System.currentTimeMillis() / 1000
            threadList.updateActivity(threadId, active = method == "turn/started", updatedAt = updatedAt, turnId = turn?.string("id").orEmpty())
            if (method == "turn/completed") {
                refreshWorkspaceUsage()
                saveConversationIndex()
                outboxWaitUntil.remove(OutboxTarget(threadId, ""))
                if (threadId.isNotEmpty() && threadId != currentThreadId) scheduleOutboxDrain()
            }
            renderWorkspaces()
        }
        if (method == "turn/completed" && turn != null) {
            val iterator = requests.entries.iterator()
            while (iterator.hasNext()) {
                val entry = iterator.next(); val p = entry.value.objectAt("params")
                if (p.string("threadId") == threadId && p.string("turnId") == turn.string("id") &&
                    (!ApprovalFilter.isNonBlockingQuestion(entry.value) || turn.string("status") != "completed")) {
                    responding.remove(entry.key); requestScopes.remove(entry.key); iterator.remove()
                }
            }
            renderApproval()
        }
        if (threadId.isNotEmpty() && threadId != currentThreadId) return
        when (method) {
            "turn/started" -> if (turn != null) {
                latestTurn = TurnProgress.from(turn)
                rememberReading()
                activeTurnId = turn.string("id"); running = true; startedAt = turnStart(turn)
                renderApproval()
                userMessages.started(activeTurnId)
                val turnItems = turn.arrayAt("items"); for (index in 0 until turnItems.length()) turnItems.optJSONObject(index)?.let { upsertItem(turn.string("id"), it) }
                updateControls()
            }
            "turn/completed" -> if (turn != null) {
                val finished = TurnProgress.from(turn)
                val replyCompleted = running && finished.id.isNotEmpty() && activeTurnId == finished.id &&
                    finished.status == "completed"
                if (!running || activeTurnId == finished.id) {
                    latestTurn = finished
                    running = false; handler.removeCallbacks(elapsedTicker)
                }
                val turnItems = turn.arrayAt("items"); for (index in 0 until turnItems.length()) turnItems.optJSONObject(index)?.let { upsertItem(turn.string("id"), it) }
                // Some terminal events omit items that have already been streamed.
                flushDeltas()
                finishReplyRendering(finished)
                val retryId = TurnRenderer.retryErrorId(finished.id)
                val error = turn.optJSONObject("error")
                if (error != null) {
                    adapter.replaceMessage(retryId, TurnRenderer.errorMessage(finished.id, error))
                } else {
                    adapter.remove(retryId)
                }
                if (turn.string("status") == "interrupted") adapter.add(ChatMessage("stopped-${turn.string("id")}", MessageKind.STATUS, "", "任务已停止"))
                adapter.snapshot().filter { it.turnId == finished.id && it.title == "思考过程" }.forEach { message ->
                    if (message.status == "思考中" || message.status.isBlank()) {
                        finishReasoning(message.id, finished.status == "interrupted")
                        dirtyMessageIds += message.id
                    }
                }
                bindDuration(turn, adapter.snapshot(), observedWait,
                    if (finished.id == activeTurnId && startedAt > 0) (System.currentTimeMillis() - startedAt).coerceAtLeast(0L) else null)
                cacheTurn(turn)
                deltaBuffers.values.filter { it.turnId == finished.id && it.type in listOf("agentMessage", "plan") }
                    .forEach { deltaBuffers.remove("${it.id}:text") }
                val completedThread = currentThreadId
                val completedGeneration = generation
                if (completedThread.isNotEmpty() && info.optBoolean("threadSnapshots")) {
                    rpc("codexrm/thread/snapshot", JSONObject().put("threadId", completedThread)) { snapshot, _ ->
                        if (completedGeneration == generation && completedThread == currentThreadId) {
                            val thread = snapshot?.optJSONObject("thread") ?: return@rpc
                            // A snapshot may race the rollout write; do not replace the local result
                            // with a transcript that has not caught up to this completion.
                            if (findCachedTurn(thread.arrayAt("turns"), finished.id) == null) return@rpc
                            cacheConversation(thread)
                        }
                    }
                }
                updateControls(); scheduleRender()
                if (replyCompleted && resumed && threadId.isNotEmpty()) {
                    mainRoot.performHapticFeedback(HapticFeedbackConstants.CLOCK_TICK)
                }
            }
            "item/started", "item/completed", "item/updated" -> params.optJSONObject("item")?.let {
                if (it.string("type") == "reasoning" && method != "item/updated") {
                    val id = it.string("id")
                    if (method == "item/started") reasoningStarted.putIfAbsent(id, android.os.SystemClock.elapsedRealtime())
                    else finishReasoning(id, false, it.optLong("durationMs", -1))
                }
                upsertItem(params.string("turnId"), if (method == "item/updated") mergeItem(it) else it, streaming = method == "item/started")
            }
            "item/agentMessage/delta" -> appendDelta(params, "agentMessage", "text")
            "item/plan/delta" -> appendDelta(params, "plan", "text")
            "item/commandExecution/outputDelta" -> appendDelta(params, "commandExecution", "aggregatedOutput")
            "item/reasoning/textDelta", "item/reasoning/summaryTextDelta" -> appendDelta(params, "reasoning", "reasoningText")
            "turn/plan/updated" -> upsertItem(params.string("turnId"), JSONObject().put("id", "plan-${params.string("turnId")}").put("type", "plan").put("text", params.string("explanation")).put("plan", params.arrayAt("plan")))
            "turn/diff/updated" -> {
                diffTurn = params.string("turnId")
                latestDiff = params.string("diff")
                updateDiffButton()
                upsertItem(diffTurn, JSONObject().put("id", "diff-$diffTurn").put("type", "diff").put("diff", latestDiff))
            }
            "error" -> {
                val turnId = params.string("turnId")
                val willRetry = params.optBoolean("willRetry")
                if (threadId == currentThreadId && turnId.isNotEmpty() && !willRetry &&
                    (latestTurn == null || latestTurn?.id == turnId)) {
                    latestTurn = TurnProgress(turnId, "failed")
                    running = false
                    handler.removeCallbacks(elapsedTicker)
                }
                val error = params.optJSONObject("error")
                val retryId = TurnRenderer.retryErrorId(turnId)
                when {
                    turnId.isEmpty() -> adapter.add(TurnRenderer.errorMessage(turnId, error, "error-${System.nanoTime()}"))
                    !willRetry -> adapter.replaceMessage(retryId, TurnRenderer.errorMessage(turnId, error))
                    adapter.message(TurnRenderer.errorId(turnId)) == null ->
                        adapter.replaceMessage(retryId, TurnRenderer.errorMessage(turnId, error, retryId))
                }
                scheduleRender(); updateControls()
            }
        }
    }

    private fun upsertItem(turnId: String, incoming: JSONObject, immediate: Boolean = false, streaming: Boolean = false) {
        // Sparse item updates must not clear text already received in deltas for this turn.
        val pendingText = deltaBuffers["${incoming.string("id")}:text"]?.takeIf { it.turnId == turnId }
        val item = if (incoming.string("text").isEmpty() && pendingText != null) {
            cachedReplyItem(incoming, pendingText.id, pendingText.type, pendingText.text.toString()) ?: incoming
        } else incoming
        val id = item.string("id").ifEmpty { "$turnId-${item.string("type")}" }; if (!item.has("id")) item.put("id", id)
        if (item.string("type") == "commandExecution") item.put("aggregatedOutput", item.string("aggregatedOutput").bounded())
        if (item.string("type") == "agentMessage" && item.string("phase").isEmpty()) {
            items[id]?.string("phase")?.takeIf(String::isNotBlank)?.let { item.put("phase", it) }
        }
        items[id] = item
        deltaBuffers.remove("$id:text"); deltaBuffers.remove("$id:reasoningText"); deltaBuffers.remove("$id:aggregatedOutput")
        dirtyDeltaIds.remove(id)
        val localId = if (item.string("type") == "userMessage") userMessages.accept(turnId, id, item.arrayAt("content")) else null
        val existing = adapter.message(id)
        if (localId != null) {
            adapter.replaceMessage(localId, confirmedUserMessage(localId, turnId, item))
            return
        }
        val message = existing ?: ProtocolFormatter.fromItem(item)
        message.turnId = turnId
        if (message.sentAt == 0L) {
            message.sentAt = if (immediate) messageEpochMillis(item.optLong("codexrmTurnTime")) else System.currentTimeMillis()
        }
        val previous = message.rendered
        val previousPhase = message.phase
        if (existing != null) ProtocolFormatter.update(message, item)
        if (previousPhase != message.phase) adapter.refreshFilter()
        if (item.string("type") == "reasoning") {
            val duration = item.optLong("durationMs", -1)
            message.change(status = reasoningStatus[id] ?: when {
                streaming -> "思考中"
                duration >= 0 -> "思考 ${duration / 1000} 秒"
                else -> ""
            })
        }
        if (message.kind == MessageKind.ASSISTANT && !immediate) adapter.prepareReply(message, streaming, previous)
        if (existing == null) adapter.add(message)
        else if (immediate) adapter.refreshRows(messageList, setOf(id))
        else if (message.kind != MessageKind.ASSISTANT || message.questions.isNotEmpty()) {
            dirtyMessageIds.add(id)
            scheduleRender()
        }
    }

    /** A sparse item/updated event carries only changed fields; the stored item keeps the rest. */
    private fun mergeItem(incoming: JSONObject): JSONObject {
        val existing = items[incoming.string("id")] ?: return incoming
        val merged = JSONObject(existing.toString())
        for (key in incoming.keys()) merged.put(key, incoming.opt(key))
        return merged
    }

    private fun finishReplyRendering(turn: TurnProgress) {
        val replies = adapter.snapshot().filter { it.turnId == turn.id && it.kind == MessageKind.ASSISTANT }
        replies.forEach { reply ->
            adapter.prepareReply(reply, streaming = false)
        }
    }

    private fun optimisticUserMessage(id: String, input: JSONArray, at: Long): ChatMessage =
        ProtocolFormatter.fromItem(JSONObject().put("id", id).put("type", "userMessage").put("content", input)).apply {
            sentAt = at
            delivery = Delivery.SENDING
        }

    private fun confirmedUserMessage(localId: String, turnId: String, item: JSONObject): ChatMessage =
        ProtocolFormatter.fromItem(item).apply {
            outboxEchoId = localId
            this.turnId = turnId
            if (sentAt == 0L) sentAt = adapter.message(localId)?.sentAt ?: 0L
        }

    private fun reconcileUserMessage(localId: String, turnId: String) {
        val itemId = userMessages.acknowledge(localId, turnId)
        val item = itemId?.let(items::get)
        if (item != null) adapter.replaceMessage(localId, confirmedUserMessage(localId, turnId, item))
        else adapter.message(localId)?.let {
            it.delivery = Delivery.RECEIVED
            it.turnId = turnId
            it.dirty = true
            adapter.refreshRows(messageList, setOf(localId))
        }
    }

    private fun appendDelta(params: JSONObject, type: String, field: String) {
        val id = params.string("itemId"); if (id.isEmpty()) return
        val key = "$id:$field"
        val buffer = deltaBuffers.getOrPut(key) {
            val baseline = items[id]?.string(field).orEmpty().ifEmpty { adapter.message(id)?.body.orEmpty() }
            DeltaBuffer(id, type, params.string("turnId"), StringBuilder(baseline))
        }
        buffer.text.append(params.string("delta"))
        if (type == "commandExecution" && buffer.text.length > 65_536) buffer.text.delete(0, buffer.text.length - 65_536)
        dirtyDeltaIds.add(id)
        scheduleRender()
    }

    private fun flushDeltas() {
        if (dirtyDeltaIds.isEmpty()) return
        val dirty = dirtyDeltaIds.toList(); dirtyDeltaIds.clear()
        dirty.forEach { id ->
            val buffer = deltaBuffers.values.firstOrNull { it.id == id } ?: return@forEach
            val text = buffer.text.toString()
            val existing = adapter.message(id)
            val message = existing ?: when (buffer.type) {
                "agentMessage" -> ChatMessage(id, MessageKind.ASSISTANT, "Codex", text)
                "plan" -> ChatMessage(id, MessageKind.ASSISTANT, "建议计划", text)
                "reasoning" -> ChatMessage(id, MessageKind.TOOL, "思考过程", text)
                else -> ChatMessage(id, MessageKind.TOOL, "运行命令", text, "执行中")
            }
            message.turnId = buffer.turnId
            val previous = message.rendered
            if (buffer.type == "commandExecution") {
                val command = items[id]?.string("command").orEmpty()
                message.change(body = listOf(command, text).filter { it.isNotEmpty() }.joinToString("\n\n"), status = "执行中")
            } else if (buffer.type == "reasoning") {
                reasoningStarted.putIfAbsent(id, android.os.SystemClock.elapsedRealtime())
                message.change(body = text, status = "思考中")
            }
            else message.change(body = text)
            if (message.kind == MessageKind.ASSISTANT) adapter.prepareReply(message, streaming = true, previous = previous)
            if (existing == null) adapter.add(message)
            else if (message.kind != MessageKind.ASSISTANT) dirtyMessageIds.add(id)
        }
    }

    private fun scheduleRender() {
        if (renderScheduled) return
        renderScheduled = true
        messageList.postDelayed({
            renderScheduled = false
            flushDeltas()
            adapter.refreshRows(messageList, dirtyMessageIds)
            dirtyMessageIds.clear()
        }, 80)
    }

    private fun loadMessageQueue(threadId: String) {
        if (!info.optBoolean("messageQueue") || threadId.isEmpty()) return
        rpc("codexrm/queue/list", JSONObject().put("threadId", threadId)) { result, _ -> if (result != null && currentThreadId == threadId) acceptMessageQueue(result) }
    }

    private fun acceptMessageQueue(queue: JSONObject) {
        val id = queue.string("threadId"); if (id.isEmpty()) return
        val previous = messageQueues[id]
        if (previous == null || previous.optLong("version") <= queue.optLong("version")) messageQueues[id] = queue
        if (id == currentThreadId) { renderQueue(); updateControls(); adapter.notifyDataSetChanged() }
        else {
            if (!agentQueueBusy(id)) outboxWaitUntil.remove(OutboxTarget(id, ""))
            scheduleOutboxDrain()
        }
    }

    private fun renderQueue() {
        if (!mainBuilt) return
        queueArea.removeAllViews(); val queue = messageQueues[currentThreadId]; val entries = queue?.arrayAt("entries")
        if (queue == null || entries == null || entries.length() == 0) { queueArea.visibility = View.GONE; return }
        queueArea.visibility = View.VISIBLE
        val card = Ui.column(this).apply { setPadding(Ui.dp(context, 12), Ui.dp(context, 10), Ui.dp(context, 12), Ui.dp(context, 10)); background = Ui.rounded(Ui.SURFACE, Ui.dp(context, 12).toFloat(), Ui.BORDER) }
        val header = Ui.column(this, false).apply { gravity = Gravity.CENTER_VERTICAL }
        header.addView(Ui.text(this, "${if (queue.optBoolean("paused")) "排队已暂停" else "待发送"} · ${entries.length()} 条", 12f, Ui.MUTED), LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        if (queue.optBoolean("paused") && !providerUnavailable) header.addView(Ui.button(this, "继续排队") { changeMessageQueue("resume") })
        card.addView(header, matchWidth())
        for (index in 0 until entries.length()) {
            val entry = entries.optJSONObject(index) ?: continue
            val row = Ui.column(this, false).apply { gravity = Gravity.CENTER_VERTICAL }
            val id = entry.string("id")
            val input = entry.arrayAt("input")
            val item = JSONObject().put("content", input)
            val text = ProtocolFormatter.userText(item).ifBlank {
                MessageImages.fromItem(item).joinToString("\n") { "📎 ${it.name}" }
            }
            row.addView(Ui.text(this, "${index + 1}. $text", 12f).apply { maxLines = 3 }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            val dispatching = queue.optBoolean("dispatching") && index == 0
            val removable = id.isNotEmpty() && !dispatching && id !in pendingQueueRemovals
            row.addView(Ui.button(this, if (dispatching) "发送中…" else "取消并编辑") {
                val draft = QueuedComposerDraft.fromInput(input)
                if (draft == null) toast("这条待发送消息包含当前输入框无法编辑的内容")
                else changeMessageQueue("remove", id, draft)
            }.apply { isEnabled = removable && editingQueueDraft == null; alpha = if (isEnabled) 1f else .4f })
            row.addView(Ui.iconButton(this, "close", "删除第 ${index + 1} 条待发送消息") {
                changeMessageQueue("remove", id)
            }.apply { isEnabled = removable; alpha = if (isEnabled) 1f else .4f })
            card.addView(row, matchWidth(top = 6))
        }
        queue.string("error").takeIf { it.isNotEmpty() }?.let { card.addView(Ui.text(this, it, 12f, Ui.MUTED), matchWidth(top = 6)) }
        queueArea.addView(card, matchWidth(bottom = 10))
    }

    private fun changeMessageQueue(action: String, id: String = "", draft: QueuedComposerDraft? = null) {
        val threadId = currentThreadId
        if (!online || sending || loading || readOnly || threadId.isEmpty()) return
        if (action == "resume" && providerUnavailable) return
        val binding = composerBinding
        if (draft != null && (preparingAttachments || editingQueueDraft != null || binding.threadId != threadId)) return
        val requestClient = client ?: return
        if (id.isNotEmpty() && !pendingQueueRemovals.add(id)) return
        if (draft != null) editingQueueDraft = binding
        if (id.isNotEmpty()) { renderQueue(); updateSendState() }

        val params = JSONObject().put("threadId", threadId)
        if (id.isNotEmpty()) params.put("id", id)
        requestClient.request("codexrm/queue/$action", params) { result, error ->
            pendingQueueRemovals.remove(id)
            if (draft != null) editingQueueDraft = null
            if (result != null && draft != null) restoreQueuedDraft(binding, draft)
            if (requestClient === client && result != null) acceptMessageQueue(result)
            if (requestClient === client && result == null) {
                toast(error?.message)
                if (currentThreadId == threadId && id.isNotEmpty()) loadMessageQueue(threadId)
            }
            if (id.isNotEmpty()) { renderQueue(); updateSendState() }
        }
    }

    private fun restoreQueuedDraft(binding: ComposerBinding, draft: QueuedComposerDraft) {
        val visible = mainVisible && mainBuilt && composerBinding == binding
        val existingText = if (visible) composer.text.toString() else store.draft(binding.agentId, binding.threadId)
        val text = draft.appendTo(existingText)
        if (draft.files.isNotEmpty()) {
            val key = binding.attachmentKey(::pathKey)
            val restored = draft.files.map { it.put("draftId", UUID.randomUUID().toString()) }
            attachmentStore.save(key, attachmentStore.load(key) + restored)
        }
        store.saveDraft(binding.agentId, binding.threadId, text)
        if (!visible) return

        composerEditVersion++
        setComposerText(text)
        composer.setSelection(composer.length())
        renderAttachments()
        if (!readingMode && composer.requestFocus()) getSystemService(InputMethodManager::class.java)?.showSoftInput(composer, InputMethodManager.SHOW_IMPLICIT)
    }

    private fun requestVisible(key: String, message: JSONObject): Boolean = ApprovalFilter.visible(
        requestScopes[key], currentAgent(), currentThreadId, activeTurnId,
        nonBlockingQuestion = ApprovalFilter.isNonBlockingQuestion(message),
    )

    private fun canRespond(key: String, message: JSONObject): Boolean =
        online && loaded && key !in responding && requests[key] === message && requestVisible(key, message)

    private fun renderApproval() {
        if (!mainBuilt) return
        approvalArea.removeAllViews()
        val visible = requests.filter { (key, message) -> requestVisible(key, message) }.values
        approvalScroll.visibility = if (visible.isEmpty() && approvalRecoveryMessage.isEmpty()) View.GONE else View.VISIBLE
        if (approvalRecoveryMessage.isNotEmpty()) {
            approvalArea.addView(Ui.text(this, approvalRecoveryMessage, 12f, Ui.MUTED).apply {
                setPadding(Ui.dp(context, 8), Ui.dp(context, 6), Ui.dp(context, 8), Ui.dp(context, 6))
            }, matchWidth())
        }
        val permissions = visible.filter(::isPermission)
        // Computer use confirmations act on the live desktop, so they are answered one by one.
        val batchable = permissions.filterNot(ProtocolFormatter::isElicitationApproval)
        val permissionKeys = batchable.map { requestKey(it.opt("id")) }
        val permissionScopes = permissionKeys.map { requestScopes[it] ?: ApprovalScope("", "", "") }
        if (ApprovalFilter.canBatch(permissionScopes)) {
            val batchEnabled = online && loaded && permissionKeys.none { it in responding }
            val batch = Ui.column(this)
            if (batchable.all { "accept" in ProtocolFormatter.permissionDecisions(it) }) {
                batch.addView(Ui.button(this, "全部允许 (${batchable.size})", primary = true) {
                    answerPermissions(batchable, "accept")
                }.apply { isEnabled = batchEnabled })
            }
            if (batchable.all { "decline" in ProtocolFormatter.permissionDecisions(it) }) {
                batch.addView(Ui.button(this, "全部拒绝") {
                    answerPermissions(batchable, "decline")
                }.apply { isEnabled = batchEnabled })
            }
            if (batch.childCount > 0) approvalArea.addView(batch, matchWidth())
        }
        for (message in visible) {
            val permission = isPermission(message)
            val key = requestKey(message.opt("id"))
            val busy = key in responding
            val card = Ui.column(this).apply {
                setPadding(Ui.dp(context, 16), Ui.dp(context, 14), Ui.dp(context, 16), Ui.dp(context, 14))
                background = Ui.rounded(Ui.SURFACE, Ui.dp(context, 12).toFloat(), 0x55bd9c55); alpha = if (busy) .65f else 1f
            }
            card.addView(Ui.text(this, ProtocolFormatter.requestTitle(message), 13f, bold = true))
            card.addView(Ui.text(this, ProtocolFormatter.requestDetails(message), 12f, Ui.MUTED).apply { maxLines = 7; ellipsize = android.text.TextUtils.TruncateAt.END }, matchWidth(top = 7))
            val actions = Ui.column(this)
            if (permission) {
                for (decision in ProtocolFormatter.permissionDecisions(message)) {
                    val label = ProtocolFormatter.permissionLabel(message, decision) ?: continue
                    actions.addView(Ui.button(this, label, primary = decision == "accept") {
                        answerPermissions(listOf(message), decision)
                    })
                }
            } else if (message.objectAt("params").has("questions")) {
                actions.addView(Ui.button(this, "提交回答", primary = true) { if (!busy) showUserInput(message) })
                actions.addView(Ui.button(this, "取消") { respondError(message) })
            } else {
                actions.addView(Ui.button(this, "返回结果", primary = true) { if (!busy) showRawResponse(message) })
                actions.addView(Ui.button(this, "取消") { respondError(message) })
            }
            for (index in 0 until actions.childCount) actions.getChildAt(index).isEnabled = !busy && online && loaded
            card.addView(actions, matchWidth(top = 10))
            approvalArea.addView(card, matchWidth(bottom = 12))
        }
    }

    private fun answerPermissions(messages: List<JSONObject>, decision: String) {
        if (!online || !loaded) return
        val connection = client ?: return
        for (message in messages) {
            val id = message.opt("id") ?: continue
            val key = requestKey(id)
            if (!canRespond(key, message) || decision !in ProtocolFormatter.permissionDecisions(message)) continue
            if (!connection.respond(id, ProtocolFormatter.permissionResult(message, decision))) break
            responding.add(key)
        }
        renderApproval()
    }

    private data class QuestionSubmission(val agentId: String, val threadId: String, val itemId: String)
    private val pendingQuestionSubmissions = HashSet<QuestionSubmission>()
    private val acceptedQuestionSubmissions = HashSet<QuestionSubmission>()

    private fun asyncQuestionStatus(message: ChatMessage): String? {
        val scope = QuestionSubmission(currentAgent(), currentThreadId, message.id)
        if (scope in pendingQuestionSubmissions) return "正在提交…"
        if (outbox.values().any { it.questionId == scope.itemId && it.threadId == scope.threadId }) return "回答待确认"
        if (scope in acceptedQuestionSubmissions) return "已回答"
        val ids = message.questions.mapTo(HashSet()) { it.id }
        if (adapter.snapshot().any { row -> row.questionReplies.any { it.id in ids } }) return "已回答"
        val entries = messageQueues[currentThreadId]?.arrayAt("entries") ?: return null
        for (index in 0 until entries.length()) {
            val input = entries.optJSONObject(index)?.arrayAt("input") ?: continue
            if (AsyncQuestions.repliesIn(LegacyReplyMarkup.withoutRequest(input)).any { it.id in ids }) return "回答已排队"
        }
        return null
    }

    private fun showAsyncQuestions(message: ChatMessage) {
        if (message.questions.isEmpty() || asyncQuestionStatus(message) != null) return
        if (!online || !loaded || loading) { toast("设备尚未连接或正在同步"); return }
        if (readOnly) { toast("此会话目前为只读"); return }
        val scope = QuestionSubmission(currentAgent(), currentThreadId, message.id)
        val column = Ui.column(this).apply { setPadding(Ui.dp(context, 22), Ui.dp(context, 8), Ui.dp(context, 22), 0) }
        val inputs = message.questions.map { question ->
            column.addView(Ui.text(this, question.title, 15f, bold = true), matchWidth(top = 12))
            val custom = MiuixFieldView(this, if (question.options.isEmpty()) "请输入回答" else "也可以输入自己的回答")
            val choices = MiuixChoicesView(this, question.options) { custom.text = "" }
            if (question.options.isNotEmpty()) column.addView(choices, matchWidth())
            column.addView(custom, matchWidth(bottom = 10))
            choices to custom
        }
        val scroll = ScrollView(this).apply { addView(column) }
        val dialog = styledDialog(MiuixDialog.Builder(this).setTitle("回答 Codex").setView(scroll)
            .setPositiveButton("提交", null).setNegativeButton("取消", null))
        val submit = dialog.getButton(MiuixDialog.POSITIVE)
        submit.setOnClickListener {
            val answers = inputs.map { (choices, custom) ->
                custom.text.trim().ifEmpty {
                    choices.value
                }
            }
            val missing = answers.indexOfFirst(String::isBlank)
            if (missing >= 0) {
                inputs[missing].second.error = "请输入回答"
                inputs[missing].second.focusInput()
                return@setOnClickListener
            }
            if (scope.agentId != currentAgent() || scope.threadId != currentThreadId ||
                adapter.message(scope.itemId)?.questions != message.questions ||
                asyncQuestionStatus(message) != null || scope.threadId in deletingThreads) {
                dialog.dismiss()
                return@setOnClickListener
            }
            if (!online || !loaded || loading || readOnly) { toast("当前会话暂时无法发送"); return@setOnClickListener }
            if (running && !info.optBoolean("messageQueue")) { toast("任务结束后可提交回答"); return@setOnClickListener }
            val queued = running
            pendingQuestionSubmissions.add(scope)
            submit.isEnabled = false
            adapter.notifyDataSetChanged()
            val params = turnParams(scope.threadId, AsyncQuestions.reply(message.questions, answers), mode = composerMode())
            if (params == null) {
                pendingQuestionSubmissions.remove(scope)
                submit.isEnabled = true
                toast("找不到计划模式所需的模型，请选择模型后重试")
                return@setOnClickListener
            }
            val answer = PendingSend(
                UUID.randomUUID().toString(), scope.agentId, scope.threadId, currentCwd,
                answers.joinToString("\n"), emptyList(), "", false, "", System.currentTimeMillis(),
                tracked = info.optBoolean("deliveryReceipts"), questionId = scope.itemId,
            )
            if (!outbox.stage(answer) { store.savePendingSends(scope.agentId, it) }) {
                pendingQuestionSubmissions.remove(scope)
                submit.isEnabled = true
                adapter.notifyDataSetChanged()
                toast("无法保存回答，未发送")
                return@setOnClickListener
            }
            rpc(if (queued) "codexrm/queue/add" else "turn/start", deliveryParams(answer, params)) { result, error ->
                pendingQuestionSubmissions.remove(scope)
                if (outbox.get(answer.id)?.stage == PendingSendStage.WAITING) {
                    if (error is RpcOutcomeUnknown) outbox.failed(answer.id, true) else outbox.confirmed(answer.id)
                    persistOutbox()
                    outbox.get(answer.id)?.let { checkReceipt(it) }
                }
                if (result != null) {
                    if (queued && scope.agentId == currentAgent()) acceptMessageQueue(result)
                    if (!queued) acceptedQuestionSubmissions.add(scope)
                    dialog.dismiss()
                    if (scope.agentId == currentAgent() && scope.threadId == currentThreadId) {
                        toast(if (queued) "回答已排队" else "回答已发送")
                    }
                } else {
                    submit.isEnabled = true
                    if (error is RpcOutcomeUnknown) {
                        dialog.dismiss()
                        toast("提交状态未确认，请查看会话和排队消息")
                        if (scope.agentId == currentAgent() && scope.threadId == currentThreadId) refreshAll()
                    } else toast(error?.message.ifNullOrEmpty("回答发送失败"))
                }
                if (mainBuilt) adapter.notifyDataSetChanged()
            }
        }
    }

    private fun showUserInput(message: JSONObject): MiuixDialog {
        val questions = message.objectAt("params").arrayAt("questions"); val scroll = ScrollView(this)
        val column = Ui.column(this).apply { setPadding(Ui.dp(context, 22), Ui.dp(context, 8), Ui.dp(context, 22), 0) }
        data class AnswerField(val id: String, val input: MiuixFieldView, val choices: MiuixChoicesView?) {
            fun value() = input.text.ifBlank { choices?.value.orEmpty() }
        }
        val fields = ArrayList<AnswerField>()
        for (index in 0 until questions.length()) {
            val question = questions.optJSONObject(index) ?: continue
            column.addView(Ui.text(this, question.string("question"), 14f, bold = true), matchWidth(top = 10))
            val options = question.arrayAt("options")
            val labels = (0 until options.length()).mapNotNull { options.optJSONObject(it)?.string("label")?.takeIf(String::isNotBlank) }
            val secret = question.optBoolean("isSecret")
            val input = MiuixFieldView(
                this, if (labels.isEmpty()) "请输入回答" else "也可以输入自己的回答",
                keyboardType = if (secret) KeyboardType.Password else KeyboardType.Text, secret = secret,
            )
            val choices = if (labels.isEmpty()) null else MiuixChoicesView(this, labels, dropdown = true) { input.text = "" }
            choices?.let { column.addView(it, matchWidth()) }
            column.addView(input, matchWidth())
            fields += AnswerField(question.string("id"), input, choices)
        }
        scroll.addView(column)
        val dialog = styledDialog(MiuixDialog.Builder(this).setTitle("回答 Codex").setView(scroll)
            .setPositiveButton("提交", null).setNegativeButton("取消", null))
        dialog.getButton(MiuixDialog.POSITIVE).setOnClickListener {
            val values = fields.map { it.value() }
            val missing = values.indexOfFirst(String::isBlank)
            if (missing >= 0) {
                fields[missing].input.apply { error = "请输入回答"; focusInput() }
                return@setOnClickListener
            }
            val answers = JSONObject()
            fields.zip(values).forEach { (field, value) -> answers.put(field.id, JSONObject().put("answers", JSONArray().put(value))) }
            if (respondResult(message, JSONObject().put("answers", answers))) dialog.dismiss()
        }
        return dialog
    }

    private fun showRawResponse(message: JSONObject) {
        val input = MiuixFieldView(this, "JSON 结果", "{}", supportingText = "例如 {}")
        val dialog = MiuixDialog.Builder(this).setTitle("返回 JSON 结果").setView(input)
            .setPositiveButton("返回结果", null).setNegativeButton("取消", null).show()
        dialog.getButton(MiuixDialog.POSITIVE).setOnClickListener {
            val parsed = try {
                JSONTokener(input.text).nextValue()
            } catch (_: org.json.JSONException) {
                input.error = "请输入有效的 JSON"
                input.focusInput()
                return@setOnClickListener
            }
            if (respondResult(message, parsed)) dialog.dismiss()
        }
    }

    private fun respondResult(message: JSONObject, result: Any): Boolean {
        val id = message.opt("id") ?: return false; val key = requestKey(id)
        if (!canRespond(key, message)) {
            toast(if (!online || !loaded) "设备尚未连接或正在同步" else "该请求已处理或不属于当前会话")
            return false
        }
        if (client?.respond(id, result) != true) return false
        responding.add(key)
        renderApproval()
        return true
    }
    private fun respondError(message: JSONObject) {
        val id = message.opt("id") ?: return; val key = requestKey(id)
        if (!canRespond(key, message)) return
        if (client?.respondError(id, "User cancelled remote interaction") == true) { responding.add(key); renderApproval() }
    }
    private fun isPermission(message: JSONObject): Boolean = ApprovalFilter.isPermissionRequest(message)

    private fun toggleDevices() {
        devicesExpanded = !devicesExpanded
        updateBackHandling()
        deviceDropdown.animate().cancel()
        renderDevices()
        if (devicesExpanded) {
            deviceDropdown.alpha = 0f
            deviceDropdown.translationY = -Ui.dp(this, 4).toFloat()
            deviceDropdown.animate().alpha(1f).translationY(0f).setDuration(140).setInterpolator(AccelerateDecelerateInterpolator()).start()
        }
    }

    private fun renderDevices() {
        if (!mainBuilt) return
        val currentName = device?.displayName ?: "未命名设备"
        sidebarDeviceName.text = currentName
        sidebarDeviceStatus.text = when {
            online -> "已连接 · 点击切换"
            devicesExpanded -> "选择已配对设备"
            else -> "待连接 · 点击切换"
        }
        sidebarDeviceStatus.setTextColor(if (online) Ui.GREEN else Ui.MUTED)
        sidebarDeviceButton.contentDescription = (if (devicesExpanded) "收起设备列表，当前设备：" else "展开设备列表，当前设备：") + currentName
        if (sidebarDeviceButton.isSelected != devicesExpanded) {
            sidebarDeviceButton.background = sidebarPill(selected = devicesExpanded)
            sidebarDeviceButton.isSelected = devicesExpanded
        }
        sidebarDeviceChevron.rotation = if (devicesExpanded) 180f else 0f
        deviceDropdown.visibility = if (devicesExpanded) View.VISIBLE else View.GONE
        deviceListScroll.layoutParams = LinearLayout.LayoutParams(
            ViewGroup.LayoutParams.MATCH_PARENT,
            if (devicesExpanded) min(Ui.dp(this, 56) * devices.size, Ui.dp(this, 224)) else 0,
        )
        sidebarConnectionButton = null
        deviceRows.removeAllViews()
        devices.forEach { item ->
            val selected = item.agentId == device?.agentId
            val row = deviceRow(item, selected, inSidebar = true) { scheduleDeviceActions(item) }
            row.setOnClickListener { selectDevice(item, closeSidebarAfter = true) }
            deviceRows.addView(row, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 56)))
        }
    }

    private fun selectDevice(item: Device, closeSidebarAfter: Boolean) {
        devicePopup?.dismiss()
        devicesExpanded = false
        if (closeSidebarAfter) closeSidebar() else updateBackHandling()
        if (item.agentId in expiredAgentIds) {
            pairMessage = "“${item.displayName}”的配对已失效，请重新配对"
            showPair()
            return
        }
        if (item.agentId == device?.agentId) {
            renderDevices()
            return
        }
        rememberReading()
        saveDraft()
        // Persist the old owner's outbox before changing currentAgent(), otherwise
        // disconnect() would save those records under the newly selected device.
        disconnect()
        device?.online = false
        store.selectedId = item.agentId
        device = item
        restoreThreadId = ""
        showMain(reset = true)
    }

    private fun deviceStatus(item: Device, selected: Boolean): String {
        val version = (if (selected) info.string("version").ifEmpty { item.appVersion } else item.appVersion)
            .takeIf { it.isNotEmpty() }?.let { "Agent v$it · " }.orEmpty()
        return when {
            item.agentId in expiredAgentIds -> "配对已失效 · 点击重新配对"
            selected && item.online -> "${version}当前设备 · 已连接"
            selected -> "${version}当前设备 · 等待连接"
            else -> "${version}已配对 · 点击切换"
        }
    }

    private fun deviceRow(
        item: Device,
        selected: Boolean,
        inSidebar: Boolean = false,
        onActions: (() -> Unit)? = null,
    ): LinearLayout = Ui.column(this, false).apply {
        gravity = Gravity.CENTER_VERTICAL
        minimumHeight = Ui.dp(context, 56)
        background = if (inSidebar && selected) sidebarPill(radiusDp = 16, selected = true)
            else Ui.ripple(if (selected) Ui.SURFACE_ALT else Color.TRANSPARENT, Ui.dp(context, 16).toFloat())
        setPadding(Ui.dp(context, 10), 0, Ui.dp(context, 10), 0)
        isClickable = true; isFocusable = true; isSelected = selected
        val name = item.displayName.ifBlank { "未命名设备" }
        val status = deviceStatus(item, selected)
        contentDescription = if (selected) "$name，$status" else "$name，$status，点击切换"
        if (onActions != null) {
            contentDescription = "$contentDescription，长按管理设备"
            setOnLongClickListener { onActions(); true }
        }
        val icon = FrameLayout(context).apply {
            background = Ui.rounded(if (selected) Ui.SURFACE else Ui.SURFACE_ALT, Ui.dp(context, 7).toFloat())
            addView(IconView(context, "monitor", if (selected) Ui.TEXT else Ui.MUTED), FrameLayout.LayoutParams(Ui.dp(context, 17), Ui.dp(context, 17), Gravity.CENTER))
        }
        addView(icon, LinearLayout.LayoutParams(Ui.dp(context, 30), Ui.dp(context, 30)))
        val labels = Ui.column(context).apply { setPadding(Ui.dp(context, 10), 0, Ui.dp(context, 6), 0) }
        labels.addView(Ui.text(context, name, 12f, bold = selected).apply {
            maxLines = 1; ellipsize = android.text.TextUtils.TruncateAt.END
        })
        labels.addView(Ui.text(context, status, 12f, if (selected && item.online) Ui.GREEN else Ui.MUTED))
        addView(labels, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        val iconSize = Ui.dp(context, 17)
        if (inSidebar && selected) {
            val button = Ui.iconButton(context, "check", "") { showConnectionDetails() }
            button.getChildAt(0).layoutParams = FrameLayout.LayoutParams(iconSize, iconSize, Gravity.END or Gravity.CENTER_VERTICAL)
            if (onActions != null) button.setOnLongClickListener { onActions(); true }
            sidebarConnectionButton = button
            updateSidebarConnectionButton(activeConnectionStatus())
            addView(button)
        } else {
            addView(IconView(context, if (selected) "check" else "right", if (selected) Ui.GREEN else Ui.DIM), LinearLayout.LayoutParams(iconSize, iconSize))
        }
    }

    private fun addDeviceRow(click: () -> Unit): LinearLayout = Ui.column(this, false).apply {
        gravity = Gravity.CENTER_VERTICAL
        background = Ui.ripple(Color.TRANSPARENT, Ui.dp(context, 9).toFloat())
        setPadding(Ui.dp(context, 10), 0, Ui.dp(context, 10), 0)
        isClickable = true; isFocusable = true; contentDescription = "添加新设备"
        val icon = FrameLayout(context).apply {
            background = Ui.rounded(Ui.SURFACE_ALT, Ui.dp(context, 7).toFloat())
            addView(IconView(context, "plus", Ui.TEXT), FrameLayout.LayoutParams(Ui.dp(context, 17), Ui.dp(context, 17), Gravity.CENTER))
        }
        addView(icon, LinearLayout.LayoutParams(Ui.dp(context, 30), Ui.dp(context, 30)))
        val labels = Ui.column(context).apply { setPadding(Ui.dp(context, 10), 0, 0, 0) }
        labels.addView(Ui.text(context, "添加新设备", 12f, bold = true))
        labels.addView(Ui.text(context, "扫码或输入配对码", 12f, Ui.MUTED))
        addView(labels, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        addView(IconView(context, "right", Ui.DIM), LinearLayout.LayoutParams(Ui.dp(context, 17), Ui.dp(context, 17)))
        setOnClickListener { click() }
    }

    private fun renderWorkspaces() {
        if (!mainBuilt) return
        workspaceRows.removeAllViews()
        for ((tab, selected) in listOf(recentTab to !showSidebarWorkspaces, workspacesTab to showSidebarWorkspaces)) {
            tab.isSelected = selected
            tab.contentDescription = "${tab.text}页签，${if (selected) "已选中" else "未选中"}"
            tab.setTextColor(if (selected) Ui.TEXT else Ui.MUTED)
            tab.background = if (selected) sidebarPill(selected = true) else Ui.ripple(Color.TRANSPARENT, Ui.dp(this, 24).toFloat())
        }
        workspaceActions.visibility = if (showSidebarWorkspaces) View.VISIBLE else View.GONE
        historyLabel.text = when {
            threadListLoading -> "正在加载会话…"
            threadListError.isNotEmpty() -> "会话加载失败"
            showSidebarWorkspaces -> "所有工作区"
            else -> "最近会话"
        }
        if (!showSidebarWorkspaces) {
            val pinned = pinnedConversationRows(pinnedThreadIds, threads, pinnedThreads)
            if (pinned.isNotEmpty()) {
                workspaceRows.addView(Ui.text(this, "已置顶", 12f, Ui.MUTED), matchWidth(top = 8))
                pinned.forEach { workspaceRows.addView(sidebarThreadRow(it), matchWidth()) }
            }
            val recent = threads.filterNot { it.id in pinnedThreadIds }.sortedWith(compareByDescending<ThreadSummary> { it.lastActivityAt }
                .thenByDescending { it.createdAt }.thenByDescending { it.id })
            for (thread in recent.take(sidebarThreadLimit)) workspaceRows.addView(sidebarThreadRow(thread), matchWidth())
            if (recent.size > sidebarThreadLimit) workspaceRows.addView(Ui.button(this, "显示更多会话") {
                sidebarThreadLimit += 30
                renderWorkspaces()
            }, matchWidth(top = 4))
            renderSidebarListEnd(recent.isEmpty() && pinned.isEmpty())
            return
        }
        val groups = LinkedHashMap<String, WorkspaceGroup>()
        workspaces.forEach { groups[pathKey(it.path)] = WorkspaceGroup(it.name, it.path, true) }
        threads.forEach { thread ->
            val key = pathKey(thread.cwd); val group = groups.getOrPut(key) { WorkspaceGroup(folderName(thread.cwd), thread.cwd, false) }
            group.threads += thread
        }
        var shown = 0
        groups.values.sortedWith(compareByDescending<WorkspaceGroup> { group ->
            group.threads.maxOfOrNull { it.lastActivityAt } ?: 0L
        }.thenBy { it.path }).forEach { group ->
            group.threads.sortWith(
                compareByDescending<ThreadSummary> { it.id in pinnedThreadIds }.thenByDescending { it.lastActivityAt }.thenByDescending { it.createdAt }.thenByDescending { it.id }
            )
            val matching = group.threads
            shown++
            val key = pathKey(group.path)
            val expanded = key !in collapsedPaths
            val heading = Ui.column(this, false).apply {
                gravity = Gravity.CENTER_VERTICAL
                background = if (expanded) sidebarPill(radiusDp = 16) else Ui.ripple(Color.TRANSPARENT, Ui.dp(context, 16).toFloat())
                setPaddingRelative(Ui.dp(context, 6), 0, Ui.dp(context, 4), 0)
            }
            val toggle = Ui.column(this, false).apply {
                gravity = Gravity.CENTER_VERTICAL; setOnClickListener {
                    if (!collapsedPaths.add(key)) collapsedPaths.remove(key)
                    store.saveCollapsed(currentAgent(), collapsedPaths)
                    renderWorkspaces()
                }
                setOnLongClickListener { openWorkspaceFiles(group.path, group.threads.firstOrNull()?.id.orEmpty()) }
                addView(IconView(context, if (expanded) "chevron" else "right", Ui.MUTED), LinearLayout.LayoutParams(Ui.dp(context, 16), Ui.dp(context, 16)))
                addView(IconView(context, "folder", Ui.MUTED), LinearLayout.LayoutParams(Ui.dp(context, 17), Ui.dp(context, 17)))
                minimumHeight = Ui.dp(context, 48)
                addView(Ui.column(context).apply {
                    setPaddingRelative(Ui.dp(context, 6), Ui.dp(context, 5), 0, Ui.dp(context, 5))
                    addView(Ui.text(context, "${group.name} (${group.threads.size})", 12f, if (expanded) Ui.TEXT else Ui.MUTED).apply {
                        isSingleLine = true
                        ellipsize = android.text.TextUtils.TruncateAt.END
                    })
                    if (group.path.isNotEmpty()) workspaceUsage[key]?.let { addView(Ui.text(context, it, 11f, Ui.MUTED)) }
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            }
            heading.addView(toggle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
            if (group.path.isNotEmpty()) {
                heading.addView(Ui.iconButton(this, "plus", "在此工作区新建会话", 36) { selectWorkspace(group.path, showKeyboard = true) })
                if (group.pinned) heading.addView(Ui.iconButton(this, "close", "取消固定工作区", 36) { removeWorkspace(group.path) })
            }
            workspaceRows.addView(heading, matchWidth())
            if (expanded) {
                val history = Ui.column(this).apply { setPadding(Ui.dp(context, 17), 0, 0, Ui.dp(context, 10)) }
                val folder = currentAgent() to key
                val canShowOlder = matching.size > WORKSPACE_THREAD_FOLD_THRESHOLD
                val showOlder = canShowOlder && folder in expandedWorkspaceThreads
                val visibleThreads = if (canShowOlder && !showOlder) matching.take(WORKSPACE_RECENT_THREAD_LIMIT) else matching
                visibleThreads.forEachIndexed { index, thread ->
                    history.addView(sidebarThreadRow(thread), matchWidth())
                    if (canShowOlder && index + 1 == WORKSPACE_RECENT_THREAD_LIMIT) {
                        val olderCount = matching.size - WORKSPACE_RECENT_THREAD_LIMIT
                        val label = if (showOlder) "收起旧对话" else "展开其余 $olderCount 条对话"
                        val older = Ui.button(this, label) {
                            if (showOlder) expandedWorkspaceThreads.remove(folder) else expandedWorkspaceThreads.add(folder)
                            renderWorkspaces()
                        }
                        history.addView(older, matchWidth())
                    }
                }
                if (matching.isEmpty()) history.addView(Ui.text(this, "还没有会话", 12f, Ui.DIM).apply {
                    setPadding(Ui.dp(context, 12), 0, 0, 0)
                    minimumHeight = Ui.dp(context, 48)
                }, matchWidth())
                workspaceRows.addView(history, matchWidth())
            }
        }
        renderSidebarListEnd(shown == 0)
    }

    private fun sidebarThreadRow(thread: ThreadSummary): LinearLayout = Ui.column(this, false).apply {
        val selected = thread.id == currentThreadId
        gravity = Gravity.CENTER_VERTICAL
        isFocusable = true
        isSelected = selected
        background = if (selected) sidebarPill(radiusDp = 18, selected = true)
            else Ui.ripple(Color.TRANSPARENT, Ui.dp(context, 18).toFloat())
        setPaddingRelative(Ui.dp(context, 12), 0, Ui.dp(context, 12), 0)
        setOnClickListener { openThread(thread.id) }
        setOnLongClickListener { showSidebarThreadActions(thread); true }
        addView(Ui.text(context, thread.title, 14f, if (selected) Ui.TEXT else Ui.MUTED).apply {
            isSingleLine = true
            ellipsize = android.text.TextUtils.TruncateAt.END
        }, LinearLayout.LayoutParams(0, Ui.dp(context, 48), 1f))
        if (thread.id in pinnedThreadIds && showSidebarWorkspaces) {
            addView(Ui.text(context, "置顶", 11f, Ui.MUTED))
        }
        if (thread.active) addView(MiuixProgressView(context, diameter = 14).apply {
            contentDescription = "进行中"
        }, LinearLayout.LayoutParams(Ui.dp(context, 14), Ui.dp(context, 14)).apply { marginStart = Ui.dp(this@MainActivity, 8) })
        addView(Ui.iconButton(context, "more", "会话操作：${thread.title}") { anchor ->
            showSidebarThreadActions(thread)
        })
    }

    private fun renderSidebarListEnd(empty: Boolean) {
        if (!threadListLoading && threadListError.isNotEmpty()) {
            workspaceRows.addView(Ui.text(this, threadListError, 12f, Ui.DANGER).apply {
                setPaddingRelative(Ui.dp(context, 12), Ui.dp(context, 6), Ui.dp(context, 12), Ui.dp(context, 6))
            }, matchWidth())
            workspaceRows.addView(Ui.button(this, "重试加载会话") {
                loadThreads(generation)
            }, matchWidth(top = 4))
        }
        if (empty && !threadListLoading && threadListError.isEmpty()) {
            val message = when {
                showSidebarWorkspaces -> "还没有工作区"
                online -> "还没有会话"
                else -> "连接设备后，会话会出现在这里"
            }
            workspaceRows.addView(Ui.text(this, message, 12f, Ui.MUTED).apply {
                setPaddingRelative(Ui.dp(context, 12), Ui.dp(context, 6), Ui.dp(context, 12), Ui.dp(context, 6))
            }, matchWidth())
            when {
                showSidebarWorkspaces -> workspaceRows.addView(Ui.button(this, "添加工作区", primary = true) {
                    openWorkspacePicker()
                }, matchWidth(top = 4))
            }
        }
        if (threadCursor != null && !threadListLoading) workspaceRows.addView(Ui.button(this, "加载更多会话") {
            loadThreads(generation)
        }, matchWidth(top = 4))
    }

    private data class WorkspaceGroup(val name: String, val path: String, val pinned: Boolean, val threads: MutableList<ThreadSummary> = mutableListOf())

    private fun removeWorkspace(path: String) {
        rpc("codexrm/workspace/remove", JSONObject().put("path", path)) { result, error ->
            if (result != null) { loadWorkspaces(generation); loadThreads(generation); toast("已取消固定；文件和会话仍保留") } else toast(error?.message)
        }
    }

    private fun openWorkspacePicker() {
        if (!online) { toast("先连接设备，再添加工作区"); return }
        if (!info.optBoolean("workspaces")) { toast("请更新本地连接器，以使用目录浏览"); return }
        val scroll = ScrollView(this); val column = Ui.column(this).apply { setPadding(Ui.dp(context, 20), 0, Ui.dp(context, 20), Ui.dp(context, 10)) }
        // Baseline alignment probes weighted Compose views with an unspecified width.
        val pathRow = Ui.column(this, false).apply { isBaselineAligned = false }
        val pathInput = MiuixFieldView(this, "输入设备上的绝对目录路径")
        pathRow.addView(pathInput, LinearLayout.LayoutParams(0, Ui.dp(this, 48), 1f))
        lateinit var browseDirectory: (String) -> Unit
        val canBrowse = info.optBoolean("directFiles")
        val go = Ui.button(this, "前往") { browseDirectory(pathInput.text) }; pathRow.addView(go)
        go.visibility = if (canBrowse) View.VISIBLE else View.GONE
        column.addView(pathRow, matchWidth())
        val shortcuts = Ui.column(this, false); column.addView(shortcuts, matchWidth(top = 10))
        val errorText = Ui.text(this, "", 12f, Ui.DANGER); column.addView(errorText, matchWidth())
        val list = Ui.column(this); column.addView(list, matchWidth())
        val hidden = MiuixCheckboxView(this, "显示隐藏目录").apply { visibility = if (canBrowse) View.VISIBLE else View.GONE }
        val add = Ui.button(this, "添加此文件夹", primary = true) { }
        add.isEnabled = false
        // Give the checkbox the full row, including on narrow screens or at large font sizes.
        column.addView(hidden, matchWidth(top = 14))
        column.addView(add, matchWidth(top = 8))
        column.addView(Ui.text(this, "添加后可切换多个工作区。移出列表只删除记录，保留文件和会话。", 12f, Ui.DIM), matchWidth(top = 10))
        scroll.addView(column)
        val dialog = styledDialog(MiuixDialog.Builder(this).setTitle("添加工作区").setView(scroll).setNegativeButton("取消", null))
        val pickerGeneration = generation
        var version = 0; var selectedPath = ""
        var adding = false
        fun render(result: JSONObject) {
            selectedPath = result.string("path"); pathInput.text = selectedPath
            errorText.text = ""; add.isEnabled = selectedPath.isNotEmpty(); shortcuts.removeAllViews(); list.removeAllViews()
            val links = ArrayList<Workspace>()
            result.string("parent").takeIf { it.isNotEmpty() }?.let { links += Workspace("上一级", it) }
            result.string("home").takeIf { it.isNotEmpty() }?.let { links += Workspace("主目录", it) }
            val roots = result.arrayAt("roots"); for (index in 0 until roots.length()) roots.optJSONObject(index)?.let { links += Workspace(it.string("name"), it.string("path")) }
            links.forEach { link -> shortcuts.addView(Ui.text(this, link.name, 12f, Ui.MUTED).apply {
                background = Ui.ripple(Ui.SURFACE, Ui.dp(context, 6).toFloat()); gravity = Gravity.CENTER
                setOnClickListener { browseDirectory(link.path) }
            }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, Ui.dp(this, 48)).apply { rightMargin = Ui.dp(this@MainActivity, 6) }) }
            val directories = result.arrayAt("directories")
            for (index in 0 until directories.length()) {
                val directory = directories.optJSONObject(index) ?: continue
                val row = Ui.column(this, false).apply {
                    gravity = Gravity.CENTER_VERTICAL; setPadding(Ui.dp(context, 8), 0, 0, 0)
                    addView(IconView(context, "folder", Ui.MUTED), LinearLayout.LayoutParams(Ui.dp(context, 18), Ui.dp(context, 18)))
                    addView(Ui.text(context, directory.string("name"), 13f).apply { setPadding(Ui.dp(context, 12), 0, 0, 0) }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                    addView(IconView(context, "right", Ui.MUTED), LinearLayout.LayoutParams(Ui.dp(context, 16), Ui.dp(context, 16)))
                    setOnClickListener { browseDirectory(directory.string("path")) }
                }
                list.addView(row, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(this, 48)))
            }
            if (directories.length() == 0) list.addView(Ui.text(this, "此目录没有可显示的子文件夹，可以直接添加。", 12f, Ui.DIM), matchWidth())
            if (result.optBoolean("truncated")) errorText.text = "仅显示前 500 个子目录，也可以输入完整路径。"
        }
        browseDirectory = fun(path: String) {
            if (adding || !active(pickerGeneration)) return
            val requestVersion = ++version; add.isEnabled = false; errorText.text = "正在读取…"
            rpc("codexrm/fs/list", JSONObject().put("path", path).put("showHidden", hidden.checked)) { result, error ->
                if (!active(pickerGeneration) || requestVersion != version || !dialog.isShowing) return@rpc
                if (result != null) render(result) else { errorText.text = error?.message; add.isEnabled = false }
            }
        }
        go.setOnClickListener { browseDirectory(pathInput.text) }
        hidden.onChanged = { if (selectedPath.isNotEmpty()) browseDirectory(selectedPath) }
        add.setOnClickListener {
            if (adding || !active(pickerGeneration) || sending || loading) return@setOnClickListener
            val path = if (canBrowse) selectedPath else pathInput.text.trim()
            if (path.isEmpty()) { errorText.text = "请输入电脑上的工作区绝对路径。"; return@setOnClickListener }
            adding = true
            add.isEnabled = false
            rpc("codexrm/workspace/add", JSONObject().put("path", path)) { result, error ->
                if (!active(pickerGeneration)) return@rpc
                adding = false
                if (result != null) {
                    if (dialog.isShowing && pathKey(path) != pathKey(currentCwd)) selectWorkspace(path)
                    loadWorkspaces(pickerGeneration) { refreshWorkspaceUsage() }
                    dialog.dismiss()
                    toast("工作区已添加")
                } else {
                    add.isEnabled = true
                    errorText.text = error?.message
                }
            }
        }
        val initialPath = currentCwd.ifEmpty { info.string("cwd") }
        if (canBrowse) browseDirectory(initialPath) else {
            pathInput.text = initialPath
            add.isEnabled = true
        }
    }

    private fun showDevices(anchor: View) {
        if (devicePopup?.isShowing == true) {
            devicePopup?.dismiss()
            return
        }
        val popup = MiuixDialogHost(this)
        val paired = devices.toList()
        popup.setPopup(anchor) { close ->
            SmallTitle("选择设备")
            paired.forEach { item ->
                val selected = item.agentId == device?.agentId
                BasicComponent(
                    title = item.displayName.ifBlank { "未命名设备" },
                    summary = deviceStatus(item, selected),
                    endActions = { RadioButton(selected = selected, onClick = null) },
                    modifier = Modifier.combinedClickable(
                        onClick = { close(); selectDevice(item, closeSidebarAfter = false) },
                        onLongClickLabel = InteractionCopy.DEVICE_ACTIONS_LABEL,
                        onLongClick = { scheduleDeviceActions(item) },
                    ),
                )
            }
            BasicComponent(title = "添加新设备", onClick = { close(); showPair() })
        }
        popup.setOnDismissListener { if (devicePopup === popup) devicePopup = null }
        devicePopup = popup
        popup.show()
    }

    private fun applyAppearance(area: AppearanceArea? = null) {
        if (mainBuilt) {
            if (area == null || area == AppearanceArea.CHAT) {
                mainRoot.background = appearance.drawable(AppearanceArea.CHAT)
                chatSurface.invalidate()
                transferSurface?.invalidate()
            }
            val sidebarUsesChat = appearance.source(AppearanceArea.SIDEBAR) == BackgroundSource.DEFAULT
            if (area == null || area == AppearanceArea.SIDEBAR || (area == AppearanceArea.CHAT && sidebarUsesChat)) {
                sidebar.background = appearance.drawable(if (sidebarUsesChat) AppearanceArea.CHAT else AppearanceArea.SIDEBAR)
                sidebarHeader.invalidate()
            }
            if (area == null) {
                adapter.bubbleOpacity = appearance.bubbleOpacity()
                renderBootstrapState()
            }
        }
        settingsPage?.refreshAppearance()
    }

    internal fun backgroundTarget(area: AppearanceArea): View? = when {
        !mainBuilt -> null
        area == AppearanceArea.CHAT -> mainRoot
        area == AppearanceArea.SIDEBAR -> sidebar
        else -> null
    }

    private fun pickBackgroundImage(area: AppearanceArea) {
        pendingBackgroundPicker = area
        try {
            startActivityForResult(Intent(Intent.ACTION_OPEN_DOCUMENT).apply {
                addCategory(Intent.CATEGORY_OPENABLE)
                type = "image/*"
            }, PICK_APPEARANCE_IMAGE)
        } catch (_: android.content.ActivityNotFoundException) {
            pendingBackgroundPicker = null
            reportBackgroundResult(false)
        }
    }

    private fun reportBackgroundResult(success: Boolean) {
        val message = if (success) "背景已更新" else "无法读取图片，请换一张或重试"
        android.widget.Toast.makeText(this, message, android.widget.Toast.LENGTH_SHORT).show()
    }

    private fun setClipboardSync(owner: Device, enabled: Boolean) {
        if (device !== owner) return
        if (enabled) featurePrompt.markSeen(CLIPBOARD_FEATURE)
        store.setSyncClipboard(owner.clientId, enabled)
        refreshClipboard()
        settingsPage?.refreshActionSummaries()
    }

    private fun keepDirect(connection: CodexClient) = connection.usingDirect &&
        device?.let { store.syncClipboard(it.clientId) } == true

    private fun refreshClipboard() {
        val owner = device ?: return
        val connection = client ?: return
        val enabled = store.syncClipboard(owner.clientId)
        connection.syncClipboard(enabled && clipboardAvailable, store.rootClipboard(owner.clientId))
        if (!started && TaskMonitor.holding(connection) && !keepDirect(connection)) {
            // Let the direct transport finish its fallback callback before closing it.
            handler.post { if (!started && client === connection && !keepDirect(connection)) disconnect() }
        }
        if (enabled || !clipboardAvailable || !connection.lanConnected || !mainVisible || !resumed ||
            !hasWindowFocus() || isFinishing || isDestroyed || pendingShares.isNotEmpty() || startupUpdate != null) return
        featurePrompt.showOnce(this, CLIPBOARD_FEATURE, "同步剪贴板",
            "与「${owner.displayName}」局域网直连时，双向同步新复制的文本。退到后台会保持连接，可在设置中开启 KernelSU 后台同步。请留意密码和验证码。") {
            setClipboardSync(owner, true)
        }
    }

    private fun clipboardToggles(owner: Device): List<SettingsPage.Toggle> = buildList {
        val id = owner.clientId
        add(SettingsPage.Toggle(
            title = "同步剪贴板",
            checked = { store.syncClipboard(id) },
            change = { setClipboardSync(owner, it) },
            summary = if (online && loaded && !clipboardAvailable)
                "当前电脑暂不支持，请更新 Agent 并确认电脑有可用的桌面剪贴板"
            else "仅与「${owner.displayName}」局域网直连时同步新复制的文本，退到后台保持连接",
        ))
        if (store.syncClipboard(id) && Build.VERSION.SDK_INT >= 29) {
            add(SettingsPage.Toggle(
                title = "KernelSU 后台同步",
                checked = { store.rootClipboard(id) },
                change = { enabled ->
                    if (owner === device) {
                        store.setRootClipboard(id, enabled)
                        refreshClipboard()
                    }
                },
                summary = when (client?.rootClipboardStatus) {
                    RootClipboardStatus.ACTIVE -> "已获得授权，其他应用中新复制的文本也会立即同步到这台电脑"
                    RootClipboardStatus.STARTING -> "正在通过 KernelSU 请求授权…"
                    RootClipboardStatus.UNAVAILABLE -> "未能启动。请在 KernelSU 中授予 CodexRM Root 权限后重新打开此开关。普通同步仍可用"
                    else -> if (store.rootClipboard(id)) "等待支持剪贴板的电脑通过局域网直连"
                        else "需要在 KernelSU 授予 Root 权限。在其他应用复制的文本将立即同步，请留意密码和验证码"
                },
            ))
        }
    }

    private fun showAppSettings() {
        if (mainVisible) closeSidebar()
        settingsPage?.dismiss()
        val agent = currentAgent()
        fun availability(): String? = when {
            agent != currentAgent() || !online -> "请连接这台电脑后重试。"
            !info.optBoolean("providerManagement") -> "此电脑 Agent 不支持供应商管理，请更新后重试。"
            else -> null
        }
        settingsPage = SettingsPage(
            this, device?.displayName.orEmpty(), ::availability,
            appearance = appearance,
            pickBackground = ::pickBackgroundImage,
            reportBackground = ::reportBackgroundResult,
            direct = { client?.usingDirect == true },
            agentVersion = { info.string("version").ifBlank { device?.appVersion.orEmpty() } },
            transportMode = {
                when {
                    client?.lanConnected == true -> "lan"
                    client?.usingDirect == true -> "p2p"
                    else -> "relay"
                }
            },
            request = { operation, params, requireDirect, callback ->
                val current = client
                val blocked = availability()
                if (blocked != null || current == null) callback.onComplete(null, IOException(blocked ?: "设备未连接"))
                else current.requestProviderSettings(operation, params, requireDirect) { result, error ->
                    if (current === client && agent == currentAgent()) callback.onComplete(result, error)
                    else callback.onComplete(null, IOException("电脑连接已切换，请重试"))
                }
            },
            catalogChanged = { if (agent == currentAgent()) loadModels() },
            sections = { agentSettings ->
                listOfNotNull(
                    SettingsPage.Section(
                        "外观", actions = listOf(SettingsPage.Action("背景与透明度", { settingsPage?.showAppearance() })),
                        choice = SettingsPage.Choice("深色模式", DarkThemeMode.entries.map { it.label },
                            { store.darkThemeMode.ordinal }, { setDarkThemeMode(DarkThemeMode.entries[it]) }),
                    ),
                    device?.let { current ->
                        SettingsPage.Section("通知", toggles = listOf(SettingsPage.Toggle(
                            title = "后台任务通知",
                            checked = { TaskMonitor.enabled(this, current.agentId) },
                            change = ::toggleTaskMonitor,
                            summary = "${current.displayName} · 完成、失败、中断与审批提醒",
                        )))
                    },
                    SettingsPage.Section("电脑与连接", toggles = device?.let(::clipboardToggles).orEmpty(), actions = listOfNotNull(
                        agentSettings,
                        device?.let { owner -> SettingsPage.Action("重命名设备", { renameDevice(owner) }) { owner.displayName } },
                        SettingsPage.Action("已配对电脑", ::showPairedComputers) { "${devices.size} 台" },
                        SettingsPage.Action("添加电脑", ::showPair),
                    )),
                    SettingsPage.Section(
                        title = "文件与系统分享",
                        actions = listOf(SettingsPage.Action("下载位置", ::showDownloadSettings) { workspaceFiles.downloadLocation }),
                        choice = SettingsPage.Choice(
                            title = "系统分享",
                            options = listOf("每次选择去向", "直接加入新会话草稿"),
                            selectedIndex = { if (store.shareToNewDraft) 1 else 0 },
                            select = { store.shareToNewDraft = it == 1 },
                        ),
                    ),
                    SettingsPage.Section("应用", actions = listOfNotNull(
                        SettingsPage.Action("检查更新", ::checkForUpdates).takeIf { UpdateChecker.isAvailable },
                        SettingsPage.Action("关于", ::showAbout) { UpdateChecker.currentVersionName(this) },
                        SettingsPage.Action("开放源代码许可", { settingsPage?.showOpenSourceLicenses() }),
                        SettingsPage.Action("开源仓库", { settingsPage?.openRepository() }) {
                            OpenSourceLicenses.REPOSITORY.removePrefix("https://")
                        },
                    )),
                )
            },
            agentSections = { providers ->
                val current = device
                buildList {
                    add(SettingsPage.Section("权限", actions = listOf(
                        SettingsPage.Action("工作区设置", ::showSettings) { "文件访问与审批策略" },
                    )))
                    if (current != null) {
                        add(SettingsPage.Section("服务与模型", actions = buildList {
                            add(providers)
                            add(SettingsPage.Action("检查并更新电脑 Agent", ::confirmAgentUpdate))
                            if (canCloseCodexDesktop()) {
                                add(SettingsPage.Action("关闭桌面 Codex", { confirmCodexDesktopClose() }))
                            }
                        }))
                    }
                }
            },
        ).also { it.show() }
    }

    private fun showDownloadSettings() {
        val builder = MiuixDialog.Builder(this)
            .setTitle("下载位置")
            .setMessage(workspaceFiles.downloadLocation)
            .setPositiveButton("选择文件夹") { _, _ -> workspaceFiles.chooseDownloadLocation() }
            .setNegativeButton("返回", null)
        if (workspaceFiles.hasCustomDownloadLocation) {
            builder.setNeutralButton("恢复默认") { _, _ ->
                workspaceFiles.resetDownloadLocation()
                settingsPage?.refreshActionSummaries()
            }
        }
        styledDialog(builder)
    }

    private fun showAbout() {
        val content = Ui.column(this).apply {
            setPadding(Ui.dp(context, 24), Ui.dp(context, 8), Ui.dp(context, 24), Ui.dp(context, 16))
        }
        val version = UpdateChecker.currentVersionName(this)
        val code = UpdateChecker.currentVersionCode(this)
        content.addView(Ui.text(this, "已安装 v$version ($code)", 12f, Ui.MUTED))
        val scroll = ScrollView(this).apply { addView(content) }
        val dialog = styledDialog(MiuixDialog.Builder(this).setTitle("关于 CodexRM").setView(scroll).setPositiveButton("关闭", null))
        if (!UpdateChecker.isAvailable) return

        content.addView(Ui.text(this, "版本更新日志", 14f, bold = true), matchWidth(top = 16))
        val history = Ui.column(this)
        content.addView(history, matchWidth(top = 8))
        var historyCall: Call? = null

        fun loadHistory() {
            history.removeAllViews()
            history.addView(Ui.text(this, "正在读取更新日志…", 12f, Ui.MUTED))
            historyCall = UpdateChecker.fetchHistory { releases, error ->
                if (!dialog.isShowing || isFinishing || isDestroyed) return@fetchHistory
                history.removeAllViews()
                if (error != null || releases == null) {
                    history.addView(Ui.text(this, "无法读取更新日志", 12f, Ui.MUTED))
                    history.addView(Ui.button(this, "重试") { loadHistory() }, matchWidth(top = 8))
                } else if (releases.isEmpty()) {
                    history.addView(Ui.text(this, "暂无 Android 更新记录", 12f, Ui.MUTED))
                } else {
                    for (release in releases) {
                        val title = listOf("v${release.versionName}", release.date).filter(String::isNotEmpty).joinToString(" · ")
                        history.addView(Ui.text(this, title, 13f, bold = true), matchWidth(top = 12))
                        history.addView(Ui.text(this, release.notes.ifEmpty { "未提供改动说明" }, 12f, Ui.MUTED), matchWidth(top = 4))
                    }
                }
            }
        }

        dialog.setOnDismissListener { historyCall?.cancel() }
        loadHistory()
    }

    private fun showSettings() {
        val sandboxModes = listOf("workspace-write", "read-only", "danger-full-access")
        val approvalPolicies = listOf("on-request", "untrusted", "never")
        val initialSandbox = sandboxModes.indexOf(store.sandbox).coerceAtLeast(0)
        val initialApproval = approvalPolicies.indexOf(store.approvalPolicy).coerceAtLeast(0)
        selectionDialog?.dismiss()
        selectionDialog = showMiuixSelectionDialog(this, "工作区设置", "在侧栏的“工作区”添加或切换文件夹。") { close ->
            MiuixWorkspaceChoices(initialSandbox, initialApproval, close) { sandbox, approval ->
                store.sandbox = sandboxModes[sandbox]
                store.approvalPolicy = approvalPolicies[approval]
                close()
                toast("设置已保存，将在新会话及下一次发送时生效")
            }
        }
    }

    private fun showPairedComputers() {
        val paired = devices.toList()
        val builder = MiuixDialog.Builder(this).setTitle("已配对电脑").setNegativeButton("返回", null)
        if (paired.isEmpty()) {
            builder.setMessage("暂无已配对电脑").setPositiveButton("添加电脑") { _, _ -> showPair() }
        } else {
            builder.setItems(paired.map { computer ->
                val status = when (computer.agentId) {
                    in expiredAgentIds -> " · 配对已失效"
                    currentAgent() -> " · 当前电脑"
                    else -> ""
                }
                computer.displayName + status
            }.toTypedArray()) { _, index -> showComputerSettings(paired[index]) }
                .setItemLongPress("管理设备") { _, index -> scheduleDeviceActions(paired[index]) }
        }
        styledDialog(builder)
    }

    private fun showComputerSettings(computer: Device) {
        val current = computer.agentId == currentAgent()
        val agentVersion = (if (current) info.string("version") else "")
            .ifBlank { computer.appVersion }.ifBlank { "未知" }
        val builder = MiuixDialog.Builder(this).setTitle(computer.displayName)
            .setMessage("${computer.os} · ${computer.agentId}\n电脑 Agent v$agentVersion\n${computer.serverUrl}")
            .setNegativeButton("返回") { _, _ -> showPairedComputers() }
            .setNeutralButton("管理设备") { _, _ -> scheduleDeviceActions(computer) }
        when {
            computer.agentId in expiredAgentIds -> builder.setPositiveButton("重新配对") { _, _ -> showPair() }
            current && mainVisible -> builder.setPositiveButton("重新连接") { _, _ -> disconnect(); connect() }
            current -> builder.setPositiveButton("返回已配对电脑") { _, _ ->
                settingsPage?.dismiss()
                showMain()
            }
            else -> builder.setPositiveButton("切换到此电脑") { _, _ ->
                settingsPage?.dismiss()
                selectDevice(computer, closeSidebarAfter = mainVisible)
            }
        }
        styledDialog(builder)
    }

    private fun canCloseCodexDesktop(): Boolean =
        online && currentAgent().isNotEmpty() && info.optBoolean("forceCloseCodexDesktop")

    private fun confirmCodexDesktopClose(writerConflict: Boolean = false) {
        val current = device ?: return
        val connection = client ?: return
        if (!canCloseCodexDesktop() || closingCodexDesktop) return
        val requestGeneration = generation
        val name = current.displayName.ifBlank { "当前电脑" }
        val explanation = if (writerConflict) "会话被占用，消息草稿已保留。\n\n" else ""
        styledDialog(MiuixDialog.Builder(this)
            .setTitle("关闭桌面 Codex")
            .setMessage("${explanation}强制结束「$name」上的 Codex 桌面进程？这会中断桌面版正在运行的任务，CodexRM Agent 会继续运行。")
            .setPositiveButton("强制关闭") { _, _ ->
                if (generation != requestGeneration || device !== current || client !== connection ||
                    !canCloseCodexDesktop() || closingCodexDesktop) return@setPositiveButton
                val thread = currentThreadId.takeIf { it.isNotEmpty() && it != archivedThreadId }
                val currentOpen = openGeneration
                closingCodexDesktop = true
                updateSendState()
                toast("正在关闭桌面 Codex…")
                connection.request("codexrm/desktop/close", timeoutMs = 15_000) { result, error ->
                    closingCodexDesktop = false
                    if (isFinishing || isDestroyed) return@request
                    updateSendState()
                    if (generation != requestGeneration || device !== current || client !== connection) return@request
                    toast(when {
                        error is RpcOutcomeUnknown -> "无法确认桌面 Codex 是否已退出，请在电脑上检查"
                        error != null || result == null -> error?.message ?: "关闭桌面 Codex 失败"
                        !result.optBoolean("closed") -> "未找到可关闭的桌面 Codex 进程"
                        else -> "桌面 Codex 已强制退出"
                    })
                    // Probe the actual writer status even after a failed or no-op close: a
                    // writer conflict can first appear on send, before the UI shows read-only.
                    // Never replace pending navigation or resend the saved draft.
                    if (thread != null && currentOpen == openGeneration && thread == currentThreadId && online &&
                        (openingThreadId.isEmpty() || openingThreadId == thread) && pendingOpenThread == null) {
                        openThread(thread, silent = true)
                    }
                }
            }
            .setNegativeButton("取消", null))
    }

    private fun confirmAgentUpdate() {
        if (!online || !info.optBoolean("remoteUpdate")) { toast("电脑 Agent 离线或不支持远程更新"); return }
        styledDialog(MiuixDialog.Builder(this)
            .setTitle("更新电脑 Agent")
            .setMessage("更新包将在电脑端校验，进行中的任务和排队消息结束后自动安装，随后电脑 Agent 会重启。")
            .setPositiveButton("检查并更新") { _, _ -> requestAgentUpdate() }
            .setNegativeButton("取消", null))
    }

    private fun requestAgentUpdate() {
        val current = device ?: return
        val connection = client ?: return
        if (!online || !info.optBoolean("remoteUpdate")) { toast("电脑 Agent 离线或不支持远程更新"); return }
        val requestGeneration = generation
        // Save before sending since a restart can interrupt the update response.
        val previousPending = current.pendingAgentUpdateFrom
        val versionBeforeUpdate = previousPending.ifBlank { current.appVersion.ifBlank { info.string("version") } }
        if (versionBeforeUpdate != previousPending) {
            current.pendingAgentUpdateFrom = versionBeforeUpdate
            store.save(devices)
        }
        val dialog = styledDialog(MiuixDialog.Builder(this).setTitle("更新电脑 Agent")
            .setView(updateSpinner("正在检查并校验电脑 Agent 更新…")))
        dialog.setCancelable(false)
        connection.request("codexrm/update", timeoutMs = 600_000) { result, error ->
            dialog.dismiss()
            if (device !== current || current.pendingAgentUpdateFrom != versionBeforeUpdate) return@request
            val pending = when {
                error is RpcOutcomeUnknown -> versionBeforeUpdate
                error != null || result == null -> previousPending
                !result.optBoolean("updateAvailable") -> ""
                else -> versionBeforeUpdate
            }
            if (pending != current.pendingAgentUpdateFrom) {
                current.pendingAgentUpdateFrom = pending
                store.save(devices)
            }
            if (generation != requestGeneration || !online) return@request
            when {
                error is RpcOutcomeUnknown -> toast("更新结果待确认，重连后将检查版本")
                error != null || result == null -> styledDialog(MiuixDialog.Builder(this)
                    .setTitle("电脑 Agent 更新")
                    .setMessage(error?.message ?: "更新请求失败")
                    .setPositiveButton("知道了", null))
                !result.optBoolean("updateAvailable") -> toast("电脑 Agent 已是最新版本")
                result.optBoolean("updatePending") -> toast("更新已校验，将在当前任务和排队消息结束后自动安装")
                else -> toast("更新已校验，电脑 Agent 将重启完成安装")
            }
        }
    }

    private fun checkForUpdatesOnStartup() {
        if (!UpdateChecker.isAvailable || updateCall != null || updateDialog != null) return
        val operation = updateOperation
        lastUpdateCheckAttemptAt = System.currentTimeMillis()
        updateCall = UpdateChecker.fetchLatest { latest, error ->
            if (operation != updateOperation || isFinishing || isDestroyed) return@fetchLatest
            updateCall = null
            if (error != null || latest == null) return@fetchLatest
            lastUpdateCheckOkAt = System.currentTimeMillis()
            if (!latest.isNewerThan(UpdateChecker.currentVersionCode(this))) return@fetchLatest
            startupUpdate = latest
            showStartupUpdateIfReady()
        }
    }

    private fun showStartupUpdateIfReady() {
        val latest = startupUpdate ?: return
        // Wait for the main window to regain focus if another dialog or activity is open.
        if (!resumed || !hasWindowFocus() || isFinishing || isDestroyed ||
            pendingInstallConfirmation != null || installConfirmDialog?.isShowing == true) return
        startupUpdate = null
        showUpdateAvailable(latest)
    }

    private fun checkForUpdates() {
        if (!UpdateChecker.isAvailable) return
        cancelUpdateOperation()
        val operation = updateOperation
        val dialog = showUpdateOperation(operation, "检查更新", updateSpinner("正在检查新版本…"), "取消")
        updateCall = UpdateChecker.fetchLatest { latest, error ->
            if (operation != updateOperation || isDestroyed) return@fetchLatest
            updateCall = null
            updateDialog = null
            dialog.dismiss()
            when {
                error != null -> showUpdateFailure(error.message ?: "网络或发布信息不可用") { checkForUpdates() }
                latest == null -> showUpdateFailure("更新服务器未返回有效版本") { checkForUpdates() }
                latest.versionCode <= UpdateChecker.currentVersionCode(this) -> styledDialog(
                    MiuixDialog.Builder(this)
                        .setTitle("已是最新版本")
                        .setMessage("当前版本 ${UpdateChecker.currentVersionName(this)} (${UpdateChecker.currentVersionCode(this)})")
                        .setPositiveButton("知道了", null),
                )
                else -> showUpdateAvailable(latest)
            }
        }
    }

    private fun updateSpinner(message: String) = Ui.column(this).apply {
        setPadding(Ui.dp(context, 24), Ui.dp(context, 4), Ui.dp(context, 24), Ui.dp(context, 8))
        gravity = Gravity.CENTER_HORIZONTAL
        addView(MiuixProgressView(context))
        addView(Ui.text(context, message, 13f, Ui.MUTED), matchWidth(top = 12))
    }

    private fun showUpdateOperation(operation: Int, title: String, content: View, cancelLabel: String): MiuixDialog =
        styledDialog(MiuixDialog.Builder(this)
            .setTitle(title)
            .setView(content)
            .setNegativeButton(cancelLabel) { _, _ -> cancelUpdateOperation() }).also { dialog ->
            updateDialog = dialog
            dialog.setOnCancelListener { if (operation == updateOperation) cancelUpdateOperation() }
        }

    private fun cancelUpdateOperation() {
        updateOperation++
        startupUpdate = null
        updateCall?.cancel()
        updateCall = null
        handler.removeCallbacks(updateWaitNotice)
        updateFailureReceiver?.let { runCatching { unregisterReceiver(it) } }
        updateFailureReceiver = null
        updateDialog?.dismiss()
        updateDialog = null
        updateInstallStatus = null
        updateInstallRequest = ""
        updateInstallPhase = UpdateInstallPhase.IDLE
    }

    private fun showUpdateFailure(message: String, retry: () -> Unit) {
        styledDialog(
            MiuixDialog.Builder(this)
                .setTitle("检查更新")
                .setMessage(message)
                .setPositiveButton("重试") { _, _ -> retry() }
                .setNegativeButton("关闭", null),
        )
    }

    private fun showUpdateAvailable(info: UpdateChecker.VersionInfo) {
        val notes = info.releaseNotes.ifBlank { "本次发布未提供更新说明。" }
        val size = String.format(Locale.US, "%.1f MiB", info.fileSize / 1048576.0)
        styledDialog(
            MiuixDialog.Builder(this)
                .setTitle("发现新版本 ${info.versionName}")
                .setMessage("当前版本 ${UpdateChecker.currentVersionName(this)}\n安装包 $size\n\n$notes\n\n下载校验完成后自动安装。")
                .setPositiveButton("立即更新") { _, _ ->
                    prepareUpdateDownload(info)
                }
                .setNegativeButton("稍后") { _, _ -> pendingUpdate = null },
        )
    }

    private fun prepareUpdateDownload(info: UpdateChecker.VersionInfo) {
        if (UpdateChecker.canInstall(this)) { startUpdateDownload(info); return }
        styledDialog(
            MiuixDialog.Builder(this)
                .setTitle("允许安装应用更新")
                .setMessage("首次安装或更新需要在系统设置中允许 CodexRM 安装未知应用。授权后返回即可继续下载。")
                .setPositiveButton("去授权") { _, _ ->
                    pendingUpdate = info
                    runCatching { UpdateChecker.requestInstallPermission(this) }.onFailure {
                        pendingUpdate = null
                        showUpdateFailure("无法打开安装权限设置") { prepareUpdateDownload(info) }
                    }
                }
                .setNegativeButton("取消") { _, _ -> pendingUpdate = null },
        )
    }

    private fun startUpdateDownload(info: UpdateChecker.VersionInfo) {
        if (!UpdateChecker.canInstall(this)) { prepareUpdateDownload(info); return }
        cancelUpdateOperation()
        val operation = updateOperation
        val status = Ui.text(this, "正在下载更新…0%", 13f, Ui.MUTED)
        val progress = MiuixProgressView(this, linear = true)
        val column = Ui.column(this).apply {
            setPadding(Ui.dp(context, 24), Ui.dp(context, 8), Ui.dp(context, 24), Ui.dp(context, 8))
            addView(status, matchWidth())
            addView(progress, matchWidth(top = 16))
        }
        val dialog = showUpdateOperation(operation, "下载 CodexRM ${info.versionName}", column, "取消下载")
        updateCall = UpdateChecker.download(this, info, { value ->
            if (operation != updateOperation || isDestroyed) return@download
            progress.progress = value
            status.text = if (value == 100) "正在校验安装包…" else "正在下载更新…$value%"
        }) { apk, error ->
            if (operation != updateOperation || isDestroyed) return@download
            updateCall = null
            if (error != null || apk == null) {
                updateDialog = null
                dialog.dismiss()
                showUpdateFailure(error?.message ?: "安装包下载失败") { startUpdateDownload(info) }
                return@download
            }

            dialog.setTitle("安装更新")
            dialog.setCancelable(false)
            dialog.getButton(MiuixDialog.NEGATIVE).visible = false
            status.accessibilityLiveRegion = View.ACCESSIBILITY_LIVE_REGION_POLITE
            status.text = "正在安装 CodexRM…"
            progress.isIndeterminate = true
            updateInstallStatus = status
            val silent = UpdateChecker.shouldUseSilentInstallFlag(Build.VERSION.SDK_INT)
            submitPackageInstall(operation, info, apk, silent)
        }
    }

    private fun submitPackageInstall(
        operation: Int,
        info: UpdateChecker.VersionInfo,
        apk: File,
        silent: Boolean,
    ) {
        if (operation != updateOperation || isFinishing || isDestroyed) return
        handler.removeCallbacks(updateWaitNotice)
        updateFailureReceiver?.let { runCatching { unregisterReceiver(it) } }
        updateFailureReceiver = null
        val requestId = UUID.randomUUID().toString()
        updateInstallRequest = requestId
        updateInstallPhase = if (silent) UpdateInstallPhase.SILENT else UpdateInstallPhase.INTERACTIVE
        val receiver = object : BroadcastReceiver() {
            override fun onReceive(context: Context, intent: Intent) {
                if (operation != updateOperation || isFinishing || isDestroyed) return
                if (intent.getStringExtra(UpdateInstallReceiver.EXTRA_REQUEST_ID) != requestId) return
                when (intent.action) {
                    UpdateInstallReceiver.ACTION_INSTALL_FINISHED -> {
                        handler.removeCallbacks(updateWaitNotice)
                        clearPendingInstallConfirmation(abandonSession = false)
                        updateInstallPhase = UpdateInstallPhase.FINISHED
                    }
                    UpdateInstallReceiver.ACTION_INSTALL_INTERACTIVE ->
                        openInteractiveInstall(info, intent)
                    UpdateInstallReceiver.ACTION_INSTALL_FAILED ->
                        onUpdateInstallFailed(operation, info, apk, intent)
                }
            }
        }
        ContextCompat.registerReceiver(
            this,
            receiver,
            IntentFilter().apply {
                addAction(UpdateInstallReceiver.ACTION_INSTALL_FAILED)
                addAction(UpdateInstallReceiver.ACTION_INSTALL_INTERACTIVE)
                addAction(UpdateInstallReceiver.ACTION_INSTALL_FINISHED)
            },
            ContextCompat.RECEIVER_NOT_EXPORTED,
        )
        updateFailureReceiver = receiver
        val appContext = applicationContext
        thread(name = "codexrm-update-install") {
            runCatching { UpdateChecker.install(appContext, apk, info, requestId, silent) }
                .onSuccess {
                    handler.post {
                        if (operation == updateOperation && updateInstallRequest == requestId &&
                            (updateInstallPhase == UpdateInstallPhase.SILENT || updateInstallPhase == UpdateInstallPhase.INTERACTIVE)) {
                            handler.postDelayed(updateWaitNotice, UpdateChecker.INSTALL_WAIT_NOTICE_MS)
                        }
                    }
                }
                .onFailure { error ->
                    handler.post {
                        if (operation != updateOperation || isFinishing || isDestroyed) return@post
                        handler.removeCallbacks(updateWaitNotice)
                        cancelUpdateOperation()
                        showUpdateFailure("无法提交安装：${error.message ?: "系统安装器不可用"}") {
                            startUpdateDownload(info)
                        }
                    }
                }
        }
    }

    private fun onUpdateInstallFailed(
        operation: Int,
        info: UpdateChecker.VersionInfo,
        apk: File,
        intent: Intent,
    ) {
        if (updateInstallPhase == UpdateInstallPhase.FINISHED) return
        clearPendingInstallConfirmation(abandonSession = false)
        val statusCode = intent.getIntExtra(UpdateInstallReceiver.EXTRA_STATUS, -1)
        handler.removeCallbacks(updateWaitNotice)
        if (updateInstallPhase == UpdateInstallPhase.SILENT &&
            UpdateChecker.shouldRetryWithInteractiveInstall(
                statusCode,
                silentAttempt = true,
                interactiveAlreadyStarted = false,
            )
        ) {
            updateInstallStatus?.text = "当前系统不支持静默安装，正在打开普通安装"
            submitPackageInstall(operation, info, apk, silent = false)
            return
        }
        val message = intent.getStringExtra(UpdateInstallReceiver.EXTRA_MESSAGE) ?: "更新安装失败"
        cancelUpdateOperation()
        showUpdateFailure(message) { startUpdateDownload(info) }
    }

    private fun openInteractiveInstall(info: UpdateChecker.VersionInfo, intent: Intent) {
        if (updateInstallPhase == UpdateInstallPhase.FINISHED || pendingInstallConfirmation != null) return
        handler.removeCallbacks(updateWaitNotice)
        val confirmation = UpdateInstallReceiver.interactiveConfirmation(intent)
        val sessionId = intent.getIntExtra(UpdateInstallReceiver.EXTRA_OWN_SESSION_ID, -1)
        if (confirmation == null) {
            UpdateChecker.abandonSession(applicationContext, sessionId)
            cancelUpdateOperation()
            showUpdateFailure("Android 未返回安装确认界面") { startUpdateDownload(info) }
            return
        }
        val pending = PendingInstallConfirmation(
            info,
            Intent(confirmation),
            sessionId,
            intent.getStringExtra(UpdateInstallReceiver.EXTRA_REQUEST_ID).orEmpty().ifEmpty { updateInstallRequest },
        )
        pendingInstallConfirmation = pending
        if (resumed && hasWindowFocus() && openInstallConfirmation(pending.confirmation)) {
            clearPendingInstallConfirmation(abandonSession = false)
            updateInstallPhase = UpdateInstallPhase.HANDED_OFF
            updateInstallStatus?.text = "Android 要求确认此次安装，请在系统界面继续"
            return
        }
        // Background activity launch may be blocked (Android 10+/SDK 36). Keep the verified
        // PackageInstaller session alive and finish confirmation from notification or next resume.
        updateInstallPhase = UpdateInstallPhase.INTERACTIVE
        updateInstallStatus?.text = "Android 要求确认此次安装，返回应用或点击通知继续"
        showInstallConfirmationNotification(pending)
    }

    private fun openInstallConfirmation(confirmation: Intent): Boolean {
        if (runCatching { startActivity(Intent(confirmation)); true }.getOrDefault(false)) return true
        return runCatching {
            startActivity(Intent(confirmation).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)); true
        }.getOrDefault(false)
    }

    private fun offerPendingInstallConfirmation() {
        val pending = pendingInstallConfirmation ?: return
        if (!resumed || isFinishing || isDestroyed || installConfirmDialog?.isShowing == true) return
        val dialog = styledDialog(MiuixDialog.Builder(this)
            .setTitle("继续安装 CodexRM")
            .setMessage("更新包 ${pending.info.versionName} 已通过校验，Android 仍在等待你的安装确认。")
            .setPositiveButton("继续安装") { _, _ ->
                if (openInstallConfirmation(pending.confirmation)) {
                    clearPendingInstallConfirmation(abandonSession = false)
                    updateInstallPhase = UpdateInstallPhase.HANDED_OFF
                    updateInstallStatus?.text = "Android 要求确认此次安装，请在系统界面继续"
                } else {
                    toast("无法打开系统安装界面，可点击通知稍后重试")
                }
            }
            .setNegativeButton("取消安装") { _, _ ->
                clearPendingInstallConfirmation(abandonSession = true)
                cancelUpdateOperation()
            })
        installConfirmDialog = dialog
        dialog.setOnDismissListener { if (installConfirmDialog === dialog) installConfirmDialog = null }
    }

    private fun clearPendingInstallConfirmation(abandonSession: Boolean) {
        val pending = pendingInstallConfirmation
        pendingInstallConfirmation = null
        installConfirmDialog?.dismiss()
        installConfirmDialog = null
        runCatching {
            getSystemService(NotificationManager::class.java)
                ?.cancel(INSTALL_CONFIRM_NOTIFICATION_ID)
        }
        if (abandonSession && pending != null && pending.sessionId >= 0) {
            UpdateChecker.abandonSession(applicationContext, pending.sessionId)
        }
    }

    private fun showInstallConfirmationNotification(pending: PendingInstallConfirmation) {
        val manager = getSystemService(NotificationManager::class.java) ?: return
        val confirmPendingIntent = runCatching {
            PendingIntent.getActivity(
                applicationContext,
                INSTALL_CONFIRM_NOTIFICATION_ID,
                Intent(pending.confirmation).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
            )
        }.getOrNull() ?: return
        runCatching {
            manager.createNotificationChannel(
                NotificationChannel(INSTALL_CONFIRM_CHANNEL, "应用更新安装", NotificationManager.IMPORTANCE_DEFAULT),
            )
            manager.notify(
                INSTALL_CONFIRM_NOTIFICATION_ID,
                Notification.Builder(this, INSTALL_CONFIRM_CHANNEL)
                    .setSmallIcon(android.R.drawable.stat_notify_more)
                    .setContentTitle("CodexRM ${pending.info.versionName} 等待安装确认")
                    .setContentText("点击确认安装，完成已校验的更新")
                    .setContentIntent(confirmPendingIntent)
                    .setVisibility(Notification.VISIBILITY_PRIVATE)
                    .setAutoCancel(true)
                    .build(),
            )
        }
    }

    private fun renameCurrentThread() {
        val thread = currentThread ?: return
        renameThread(currentThreadId, thread.string("name"))
    }

    private fun renameThread(targetId: String, currentName: String) {
        val targetAgent = currentAgent()
        if (targetId.isEmpty() || loading) return

        val input = MiuixFieldView(this, "会话标题", currentName)
        val dialog = styledDialog(MiuixDialog.Builder(this)
            .setTitle("修改会话标题")
            .setView(input)
            .setPositiveButton("保存", null)
            .setNegativeButton("取消", null))
        val save = dialog.getButton(MiuixDialog.POSITIVE)
        save.setOnClickListener {
            val name = input.text.trim()
            if (name.isEmpty()) {
                input.error = "请输入会话标题"
                input.focusInput()
                return@setOnClickListener
            }
            if (targetAgent != currentAgent()) {
                dialog.dismiss()
                return@setOnClickListener
            }
            save.isEnabled = false
            val renameGeneration = generation
            rpc("thread/name/set", JSONObject().put("threadId", targetId).put("name", name)) { _, error ->
                if (error != null) {
                    save.isEnabled = true
                    toast(error.message)
                } else {
                    dialog.dismiss()
                    if (renameGeneration == generation && currentAgent() == targetAgent) {
                        if (currentThreadId == targetId) {
                            currentThread?.put("name", name)
                            updateControls()
                        }
                        loadThreads(renameGeneration)
                    }
                }
            }
        }
    }

    private fun deviceStillPaired(target: Device): Boolean =
        devices.any { it === target }

    private fun scheduleDeviceActions(target: Device) {
        // Defer dismissing the Compose popup until after its long-press callback.
        handler.post {
            if (isFinishing || isDestroyed || !deviceStillPaired(target)) return@post
            devicePopup?.dismiss()
            val actions = linkedMapOf<String, () -> Unit>("重命名设备" to { renameDevice(target) })
            actions["删除设备"] = { confirmDeleteDevice(target) }
            styledDialog(MiuixDialog.Builder(this).setTitle(target.displayName)
                .setItems(actions.keys.toTypedArray()) { _, index -> actions.values.elementAt(index).invoke() }
                .setNegativeButton("取消", null))
        }
    }

    private fun renameDevice(target: Device) {
        if (!deviceStillPaired(target)) return
        val input = MiuixFieldView(this, "设备名称", target.displayName,
            supportingText = "仅在本机显示，留空可恢复默认名称。")
        val dialog = styledDialog(MiuixDialog.Builder(this).setTitle("重命名设备").setView(input)
            .setPositiveButton("保存", null).setNegativeButton("取消", null))
        dialog.getButton(MiuixDialog.POSITIVE).setOnClickListener {
            if (!deviceStillPaired(target)) { dialog.dismiss(); return@setOnClickListener }
            val name = input.text.trim()
            if (name.length > 80 || name.any { it.isISOControl() }) {
                input.error = "请输入不超过 80 字的单行名称"
                input.focusInput()
                return@setOnClickListener
            }
            val previous = target.alias
            target.alias = name.takeUnless { it == target.serverName }.orEmpty()
            val saved = runCatching {
                store.save(devices)
            }
            if (saved.isFailure) {
                target.alias = previous
                input.error = "无法保存设备名称，请重试"
                return@setOnClickListener
            }
            dialog.dismiss()
            renderDevices()
            if (mainBuilt) updateControls()
            settingsPage?.refreshActionSummaries()
            toast("设备名称已保存")
        }
    }

    private fun confirmDeleteDevice(target: Device) {
        devicePopup?.dismiss()
        styledDialog(MiuixDialog.Builder(this).setTitle("删除电脑？")
            .setMessage("将从此手机移除“${target.displayName}”，有网时会尝试解除授权，离线时等恢复网络再上报。上报失败不影响删除，再次连接需要重新配对。")
            .setPositiveButton("删除设备") { _, _ -> deleteDevice(target) }
            .setNegativeButton("取消", null))
    }

    private fun deleteDevice(target: Device) {
        // Ignore an outdated dialog if this computer has since been paired again.
        if (devices.none { it.agentId == target.agentId && it.token == target.token }) return
        val selected = device?.agentId == target.agentId
        if (selected) {
            settingsPage?.dismiss()
            settingsPage = null
            saveDraft()
            disconnect()
        }
        conversationCache.removeAgent(target.agentId)
        quotaPrefs.edit().remove(quotaKey(target)).apply()
        searches.keys.removeAll { it.first == target.agentId }
        val preferences = conversationPrefs.edit().remove("last:${target.agentId}").remove("seen:${target.agentId}")
        conversationPrefs.all.keys.filter { it.startsWith("read:${target.agentId}:") || it.startsWith("final:${target.agentId}:") }
            .forEach { preferences.remove(it) }
        preferences.apply()
        TaskMonitor.enable(this, target.agentId, false)
        devices.removeAll { it.agentId == target.agentId }
        expiredAgentIds.remove(target.agentId)
        store.saveRemoval(devices, target)
        if (selected) {
            device = devices.firstOrNull { it.agentId !in expiredAgentIds }; store.selectedId = device?.agentId.orEmpty(); restoreThreadId = ""
            if (device == null) { resetConversation(); showPair() } else showMain(reset = true)
        } else {
            if (mainBuilt) renderDevices()
            settingsPage?.refreshActionSummaries()
        }
        toast(if (DeviceRevokeJob.schedule(this)) "设备已删除" else "设备已删除，暂未能安排解除授权上报")
    }

    private fun showRevocationFailure() {
        if (store.consumeRevocationFailure()) toast("解除授权上报失败，电脑仍已从此手机删除")
    }

    private fun threadRemovalReason(id: String, archived: Boolean): String? = when {
        !online || !loaded -> "请先连接运行 Codex 的设备"
        sending || loading -> "请等待当前请求完成"
        id in deletingThreads -> "正在处理此对话"
        !archived && currentThreadId != id && threads.none { it.id == id } &&
            pinnedThreads.none { it.id == id } -> "对话已不在列表中"
        id in threadList.activeIds || pinnedThreads.any { it.id == id && it.active } ||
            currentThreadId == id && running -> "请先停止正在运行的对话"
        backgroundTargets(id) || outbox.values().any { it.threadId == id } || agentQueueBusy(id) -> "请先处理此对话的待发消息"
        else -> null
    }

    private fun confirmArchiveThread(id: String, title: String) {
        threadRemovalReason(id, archived = false)?.let { toast(it); return }
        val currentGeneration = generation
        styledDialog(MiuixDialog.Builder(this).setTitle("归档对话？")
            .setMessage("将“$title”移到已归档会话，之后可以恢复。")
            .setPositiveButton("归档") { _, _ ->
                if (currentGeneration != generation) return@setPositiveButton
                threadRemovalReason(id, archived = false)?.let { toast(it); return@setPositiveButton }
                deletingThreads.add(id); updateSendState()
                rpc("thread/archive", JSONObject().put("threadId", id)) { _, error ->
                    if (currentGeneration != generation) return@rpc
                    deletingThreads.remove(id); updateSendState()
                    if (error != null) toast("归档失败：${error.message}")
                    else { refreshRemovedThread(id, deleted = false); toast("对话已归档") }
                }
            }.setNegativeButton("取消", null))
    }

    private fun confirmDeleteThread(id: String, title: String, archived: Boolean = false, onDeleted: () -> Unit = {}) {
        threadRemovalReason(id, archived)?.let { toast(it); return }
        val ownerGeneration = generation
        val agentName = if (device?.let(::isAgyDevice) == true) "Antigravity" else "Codex"
        styledDialog(MiuixDialog.Builder(this).setTitle("删除对话？")
            .setMessage("将从运行 $agentName 的设备永久删除“$title”及其会话记录，可能同时删除由它启动的子会话。此操作无法撤销，不会删除工作区文件。")
            .setPositiveButton("永久删除") { _, _ ->
                if (ownerGeneration != generation) return@setPositiveButton
                threadRemovalReason(id, archived)?.let { toast(it); return@setPositiveButton }
                deletingThreads.add(id); updateSendState()
                rpc("thread/delete", JSONObject().put("threadId", id)) { _, error ->
                    if (ownerGeneration != generation) return@rpc
                    deletingThreads.remove(id); updateSendState()
                    when {
                        error == null -> {
                            refreshRemovedThread(id, deleted = true)
                            onDeleted()
                            toast("对话已删除")
                        }
                        error is CodexRpcError && error.isUnknownMethod("thread/delete") ->
                            toast("当前 Codex 版本不支持删除，请更新后重试，或使用归档")
                        error is RpcOutcomeUnknown -> {
                            loadThreads(); loadConversationPins()
                            toast("未收到删除结果，请刷新列表确认")
                        }
                        else -> toast("删除失败：${error.message}")
                    }
                }
            }.setNegativeButton("取消", null))
    }

    private fun refreshRemovedThread(id: String, deleted: Boolean) {
        if (id.isEmpty()) return
        conversationCache.remove(currentAgent(), id)
        backgroundTurns.forgetThread(id)
        outboxWaitUntil.remove(OutboxTarget(id, ""))
        if (conversationPrefs.getString("last:${currentAgent()}", null) == id) {
            conversationPrefs.edit().remove("last:${currentAgent()}").apply()
        }
        // Invalidate pages requested before the removal event or response.
        threadListVersion++; threadListLoading = false
        threadList.remove(id)
        saveConversationIndex()
        pinnedThreads = pinnedThreads.filterNot { it.id == id }
        pinnedThreadIds = pinnedThreadIds - id
        messageQueues.remove(id)
        val resolved = requests.filterValues { it.objectAt("params").string("threadId") == id }.keys.toSet()
        resolved.forEach { requests.remove(it); requestScopes.remove(it); responding.remove(it) }
        if (pendingOpenThread?.threadId == id) pendingOpenThread = null
        if (openingThreadId == id) {
            openGeneration++; invalidateSnapshots()
            openingThreadId = ""; loading = false
        }
        if (currentThreadId == id) newChat()
        if (deleted) {
            contextByThread.remove(id)
            searches.remove(currentAgent() to id)
            conversationPrefs.edit().remove("read:${currentAgent()}:$id").remove("final:${currentAgent()}:$id").apply()
            store.saveDraft(currentAgent(), id, "")
        }
        loadThreads(); loadConversationPins()
        renderWorkspaces(); renderApproval(); renderQueue(); updateControls()
    }

    private fun restylePairPage() {
        val oldCode = codeInput?.text?.toString()
        val oldServer = serverInput?.text?.toString()
        renderPairPage()
        if (oldCode != null) codeInput?.setText(oldCode)
        if (oldServer != null) serverInput?.setText(oldServer)
    }

    private fun setDarkThemeMode(mode: DarkThemeMode) {
        if (store.darkThemeMode == mode) return
        store.darkThemeMode = mode
        applyTheme(resources.configuration)
    }

    private fun systemDark(config: Configuration): Boolean =
        (config.uiMode and Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES

    private fun applyTheme(config: Configuration) {
        val dark = store.darkThemeMode.isDark(systemDark(config))
        if (Ui.dark == dark) return
        Ui.configure(this, dark)
        if (!mainVisible) {
            restylePairPage()
            settingsPage?.refreshAppearance()
        } else {
            rebuildMainForTheme()
        }
    }

    private fun rebuildMainForTheme() {
        invalidateBackPreview()
        saveDraft()
        val selectionStart = composer.selectionStart
        val selectionEnd = composer.selectionEnd
        val position = messageList.readingPosition()
        val reopenTransfers = transferPage != null
        val reopenSidebar = sidebarOpen
        val expandDevices = devicesExpanded
        val transcriptAdapter = adapter
        closeTransfers()
        messageList.adapter = null
        transcriptAdapter.refreshTheme()
        buildMain(transcriptAdapter)
        messageList.restoreReadingPosition(position)
        if (mainVisible) setContentView(mainRoot)
        if (reopenTransfers) openTransfers()
        devicesExpanded = expandDevices
        restoreDraft()
        if (selectionStart >= 0 && selectionEnd >= 0) {
            composer.setSelection(selectionStart.coerceAtMost(composer.length()), selectionEnd.coerceAtMost(composer.length()))
        }
        renderDevices(); renderWorkspaces(); renderApproval(); renderQueue(); refreshModelChoices(); updateControls()
        if (reopenSidebar && !readingMode) openSidebar()
        updateSidebarAccessibility()
        updateBackHandling()
    }

    private fun activeConnectionStatus(): DirectStatus? = client?.directStatus?.takeIf { online }

    private fun updateConnectionIndicator() {
        if (!mainBuilt) return
        val status = activeConnectionStatus()
        updateSidebarConnectionButton(status)
        if (status == null) {
            connectionDialog?.dismiss()
            return
        }
        connectionDialog?.let { updateConnectionDialog(it, status) }
    }

    private fun updateSidebarConnectionButton(status: DirectStatus?) {
        val button = sidebarConnectionButton ?: return
        if (status == null) {
            (button.getChildAt(0) as IconView).apply {
                setIcon("check")
                setColor(Ui.GREEN)
            }
            button.contentDescription = null
            button.tooltipText = null
        } else {
            updateConnectionButton(button, status)
        }
        button.isClickable = status != null
        button.isFocusable = status != null
    }

    private fun updateConnectionButton(button: FrameLayout, status: DirectStatus) {
        val connectionIcon = button.getChildAt(0) as IconView
        val direct = status is DirectStatus.Connected
        connectionIcon.setIcon(if (direct) "zap" else "relay")
        connectionIcon.setColor(if (direct) Ui.GREEN else Ui.MUTED)
        val description = when (status) {
            is DirectStatus.Connected -> "${status.label}，测试延迟"
            else -> "RM 中继，查看直连状态"
        }
        button.contentDescription = description
        button.tooltipText = description
    }

    private fun updateConnectionDialog(dialog: MiuixDialog, status: DirectStatus) {
        if (status !is DirectStatus.Connected) {
            dialogDirectStatus = null
            dialog.setTitle("RM 中继")
            dialog.setMessage((status as? DirectStatus.Relay)?.reason ?: "正在尝试 P2P 直连，当前通过 RM 中继。")
            return
        }
        if (dialogDirectStatus === status) return
        val connectedClient = client ?: return
        dialogDirectStatus = status
        dialog.setTitle(status.label)
        dialog.setMessage("正在测试延迟…")
        connectedClient.measureDirectLatency { latency, error ->
            if (client === connectedClient && connectionDialog === dialog && connectedClient.usingDirect &&
                activeConnectionStatus() === status) {
                dialog.setMessage(if (latency != null) "往返延迟：$latency ms" else error?.message ?: "延迟测试失败。")
            }
        }
    }

    private fun showConnectionDetails() {
        val status = activeConnectionStatus() ?: return
        connectionDialog?.dismiss()
        val dialog = MiuixDialog.Builder(this)
            .setNegativeButton("诊断") { _, _ -> showNATDiagnostic() }
            .setPositiveButton("关闭", null)
            .create()
        connectionDialog = dialog
        dialogDirectStatus = null
        dialog.setOnDismissListener { if (connectionDialog === dialog) connectionDialog = null }
        updateConnectionDialog(dialog, status)
        dialog.show()
    }

    private fun showNATDiagnostic() {
        val connectedClient = client ?: return
        val progress = "正在同时测试手机和 Agent 的 RFC 3489 / RFC 5780…"
        val dialog = MiuixDialog.Builder(this)
            .setTitle("NAT 诊断")
            .setMessage(progress)
            .setNegativeButton("重新诊断", null)
            .setPositiveButton("关闭", null)
            .create()
        val retry = dialog.getButton(MiuixDialog.NEGATIVE)
        var latestReport: String? = null
        val enableRetry = Runnable {
            if (dialog.isShowing && !isDestroyed) {
                latestReport?.let(dialog::setMessage)
                retry.isEnabled = true
            }
        }
        val runDiagnosis: () -> Unit = {
            handler.removeCallbacks(enableRetry)
            if (client !== connectedClient) {
                retry.isEnabled = false
                dialog.setMessage("当前连接已变更，请关闭后从连接状态重新打开诊断。")
            } else {
                retry.isEnabled = false
                latestReport = null
                dialog.setMessage(progress)
                connectedClient.diagnoseNAT { result ->
                    if (dialog.isShowing && !isDestroyed) {
                        val waitMs = (result.retryAtMs - android.os.SystemClock.elapsedRealtime()).coerceAtLeast(0)
                        val hint = if (waitMs > 0) "\n\n冷却结束后可重新诊断。" else ""
                        val report = result.displayText()
                        latestReport = report
                        dialog.setMessage(report + hint)
                        if (waitMs == 0L) enableRetry.run() else handler.postDelayed(enableRetry, waitMs)
                    }
                }
            }
        }
        retry.setOnClickListener(runDiagnosis)
        dialog.setOnDismissListener { handler.removeCallbacks(enableRetry) }
        dialog.show()
        runDiagnosis()
    }

    private fun performHomeAction(action: HomeAction) {
        when (action) {
            HomeAction.START_INPUT -> focusComposer()
            HomeAction.CHOOSE_WORKSPACE -> showWorkspaceChoices()
            HomeAction.CHOOSE_DEVICE -> showDevices(welcomeSecondary.takeIf { it.isShown } ?: topbarMenu)
            HomeAction.RETRY_CONNECTION -> {
                disconnect()
                connect()
                toast("正在重新连接设备")
            }
            HomeAction.RETRY_SYNC -> {
                if (online && !bootstrapping) bootstrap() else {
                    disconnect()
                    connect()
                }
            }
        }
    }

    private fun focusComposer() {
        if (composer.requestFocus()) composer.post {
            if (mainVisible && composer.isFocused) WindowCompat.getInsetsController(window, composer).show(WindowInsetsCompat.Type.ime())
        }
    }

    private fun updateWelcome() {
        if (welcome.visibility != View.VISIBLE) return
        if (online && loaded) { welcome.visibility = View.INVISIBLE; return }
        val guidance = InteractionCopy.home(online, bootstrapping || online && !loaded, currentCwd)
        welcomeDescription.text = guidance.description
        welcomePrimary.visibility = if (guidance.connectionActions) View.VISIBLE else View.GONE
        welcomePrimary.text = guidance.primaryLabel
        welcomePrimary.setOnClickListener { performHomeAction(guidance.primaryAction) }
        welcomeSecondary.visibility = if (guidance.connectionActions) View.VISIBLE else View.GONE
        welcomeSecondary.text = guidance.secondaryLabel
        welcomeSecondary.setOnClickListener { performHomeAction(guidance.secondaryAction) }
    }

    private fun updateControls() {
        if (!mainBuilt) return
        renderBootstrapState(); renderOutbox(); updateModelButton()
        updateConnectionIndicator()
        val notice = if (cachedAt > 0) {
            val time = java.text.DateFormat.getDateTimeInstance().format(java.util.Date(cachedAt))
            "本机记录 · $time · 等待同步"
        } else if (cachedAt < 0) {
            "暂无本机消息记录 · 连接后同步"
        } else if (!online && getSystemService(android.net.ConnectivityManager::class.java).activeNetwork == null) {
            "手机未连接网络 · 查看连接状态"
        } else when (connectionState) {
            ConnectionState.CONNECTING -> "正在连接中继…"
            ConnectionState.RECONNECTING -> "中继连接已断开，正在自动重连…"
            ConnectionState.OFFLINE -> "中继已连接，等待电脑 Agent 上线。"
            ConnectionState.ONLINE -> ""
        }
        if (connectionNotice.text.toString() != notice) connectionNotice.text = notice
        connectionNotice.visibility = if (device != null && started && notice.isNotEmpty()) View.VISIBLE else View.GONE
        connectionNotice.setOnClickListener { showConnectionActions() }
        updateDiffButton()
        val hasOpenThread = currentThreadId.isNotEmpty()
        topbarAvatar.setIcon(if (hasOpenThread) "chat" else "terminal")
        topbarTitle.text = if (hasOpenThread) currentThread?.string("name").orEmpty().ifBlank { "无题" } else "CodexRM"
        val status = when {
            running && online -> "Codex 正在处理…"
            online && loaded -> "设备在线"
            online -> "正在同步…"
            else -> "设备离线"
        }
        val deviceName = device?.displayName
        topbarStatus.text = when {
            !hasOpenThread && deviceName != null -> "$status · $deviceName"
            online && hasOpenThread -> listOfNotNull(status, contextByThread[currentThreadId],
                if (adapter.finalOnly) "只看最终回复" else null).joinToString(" · ")
            else -> status
        }
        val canRename = hasOpenThread && !loading
        topbarIdentity.apply {
            isClickable = canRename
            isFocusable = canRename
            tooltipText = if (canRename) "修改会话标题" else null
        }
        cwdLabel.text = currentCwd.ifEmpty { "点击设置工作目录" }
        workspaceButton.contentDescription = "选择工作目录，当前目录：${currentCwd.ifEmpty { "未设置" }}"
        workspaceButton.isEnabled = (online || workspaces.isNotEmpty()) && !sending && !loading
        welcome.visibility = if (currentThread == null && adapter.count == 0) View.VISIBLE else View.GONE
        updateWelcome()
        messageList.visibility = if (currentThread == null && adapter.count == 0) View.GONE else View.VISIBLE
        activityRow.visibility = if (running) View.VISIBLE else View.GONE
        handler.removeCallbacks(elapsedTicker)
        elapsedText.text = ""
        if (running && online) elapsedTicker.run()
        activityText.text = if (online) "Codex 正在处理" else "等待同步任务状态"
        composer.isEnabled = !readOnly || !online && archivedThreadId.isEmpty()
        val modelBlockReason = InteractionCopy.modelBlockReason(online, readOnly, running, sending, loading)
        modelButton.isEnabled = true
        modelButton.alpha = if (modelBlockReason == null) 1f else .65f
        modelButton.contentDescription = (selectedModelOption?.let { "选择模型，当前为${it.providerName} ${it.displayName}" } ?: "选择模型") +
            modelBlockReason?.let { "，当前不可用：$it" }.orEmpty()
        updateSendState()
        schedulePendingShare()
        if (bootstrapAfterSend && online && !sending) {
            bootstrapAfterSend = false
            handler.post { bootstrap() }
        }
        scheduleOutboxDrain()
        val pendingOpen = pendingOpenThread
        if (pendingOpen != null && !loading && !sending && !bootstrapping &&
            !(backgroundTargets(pendingOpen.threadId) && backgroundSent)) {
            handler.removeCallbacks(processPendingOpen)
            handler.post(processPendingOpen)
        }
    }

    private fun scheduleOutboxDrain() {
        handler.removeCallbacks(sendWaiting)
        if (!canDrainOutbox() || backgroundDelivery != null) return
        if (nextVisibleSend() != null || outbox.nextOther(composerBinding, ::pathKey, ::canTryOtherSend) != null) {
            handler.post(sendWaiting)
        } else if (outbox.nextOther(composerBinding, ::pathKey) { canTryOtherTarget(it) && target(it) in outboxWaitUntil } != null) {
            val now = android.os.SystemClock.elapsedRealtime()
            val delay = outboxWaitUntil.values.filter { it > now }.minOrNull()?.minus(now) ?: return
            handler.postDelayed(sendWaiting, delay)
        }
    }

    private fun updateSendState() {
        if (!mainBuilt || !::sendButton.isInitialized) return
        val command = PlanCommand.parse(composer.text.toString())
        val canSwitchMode = composer.isEnabled && !loading && !sending
        modeButton.visibility = if (composerMode() == ComposerMode.PLAN) View.VISIBLE else View.GONE
        modeButton.isEnabled = canSwitchMode
        val hasPayload = composer.text.isNotBlank() || attachmentFiles.isNotEmpty()
        val editingQueuedMessage = editingQueueDraft == composerBinding
        val sendState = SendUiState(
            hasPayload = hasPayload,
            online = online,
            loaded = loaded,
            sending = sending,
            loading = loading,
            preparingAttachments = preparingAttachments,
            readOnly = readOnly,
            editingQueuedMessage = editingQueuedMessage,
            running = running,
            messageQueue = info.optBoolean("messageQueue"),
            hasAttachments = attachmentFiles.isNotEmpty(),
            attachmentsSupported = info.has("attachments"),
        )
        val canWait = composer.text.isNotBlank() && attachmentFiles.isEmpty() && canQueueText() &&
            !loading && !preparingAttachments && !editingQueuedMessage && currentThreadId !in deletingThreads
        val blockReason = when {
            command?.prompt?.isEmpty() == true && canSwitchMode -> null
            canWait -> null
            providerUnavailable -> providerSwitchHint
            else -> InteractionCopy.sendBlockReason(sendState)
        }
        val showStop = running && !readOnly
        queueSendLabel = if (showStop && hasPayload && blockReason == null && command?.prompt != "") {
            if (canWait) "等待发送" else "排队发送"
        } else null
        steerFromMenu = showStop && command == null && !providerUnavailable &&
            InteractionCopy.sendBlockReason(sendState, steer = true) == null
        val showContinue = canContinueTurn()
        continueButton.visibility = if (showContinue) View.VISIBLE else View.GONE
        continueButton.isEnabled = showContinue && online && loaded && !loading && !sending && currentThreadId !in deletingThreads
        continueButton.alpha = if (continueButton.isEnabled) 1f else .35f
        sendButton.visibility = if (showStop) View.GONE else View.VISIBLE
        sendButton.isEnabled = !showStop && blockReason == null
        stopButton.visibility = if (showStop) View.VISIBLE else View.GONE
        stopButton.isEnabled = showStop && online && !sending && !loading && activeTurnId.isNotEmpty()
        sendButton.alpha = if (sendButton.isEnabled) 1f else .35f
        val sendAction = when {
            command?.prompt?.isEmpty() == true -> "切换计划模式"
            canWait -> "等待发送"
            running -> "排队发送"
            else -> "发送消息"
        }
        sendButton.contentDescription = sendAction + blockReason?.takeIf { hasPayload }?.let { "，当前不可用：$it" }.orEmpty()
        sendHint.text = blockReason.orEmpty()
        sendHint.visibility = if (blockReason != null && (hasPayload || readOnly || providerUnavailable || preparingAttachments || sending)) View.VISIBLE else View.GONE
        closeCodexDesktopButton.visibility = if (readOnly && currentThreadId.isNotEmpty() &&
            currentThreadId != archivedThreadId && canCloseCodexDesktop()) View.VISIBLE else View.GONE
        closeCodexDesktopButton.isEnabled = !closingCodexDesktop
        // Keep the button clickable when merely offline or unsupported so a tap explains
        // why (a disabled button gave Android 12 users silent "no response"); dim it instead.
        attachButton.isEnabled = !sending && !loading && !readOnly && !preparingAttachments && !editingQueuedMessage
        val attachReady = attachButton.isEnabled && online && loaded && info.has("attachments")
        attachButton.alpha = if (attachReady) 1f else .35f
        if (!attachReady) attachmentSheet?.dismiss()
    }

    private fun persistOutbox(): Boolean {
        val saved = outboxOwnerAgentId.isNotEmpty() && store.savePendingSends(outboxOwnerAgentId, outbox.values())
        if (!saved && outboxOwnerAgentId.isNotEmpty()) toast("无法保存待确认的消息，请保留此页面并检查存储空间")
        if (mainBuilt) renderOutbox()
        return saved
    }

    private fun renderBootstrapState() {
        if (!mainBuilt) return
        bootstrapArea.removeAllViews()
        if (!online || (!bootstrapping && bootstrapError.isEmpty())) {
            bootstrapArea.visibility = View.GONE
            return
        }
        bootstrapArea.visibility = View.VISIBLE
        val card = Ui.column(this).apply {
            Ui.padChatCard(this)
            background = Ui.chatCardBackground(context, adapter.bubbleOpacity, error = bootstrapError.isNotEmpty())
        }
        card.addView(Ui.text(this, if (bootstrapping) "正在同步设备信息与会话…" else "设备初始化失败：$bootstrapError", 12f, if (bootstrapError.isEmpty()) Ui.MUTED else Ui.DANGER))
        if (!bootstrapping && bootstrapError.isNotEmpty()) {
            card.addView(Ui.button(this, "重试初始化", primary = true) { bootstrap() }, matchWidth(top = 8))
        }
        bootstrapArea.addView(card, matchWidth(bottom = 8))
    }

    private fun renderOutbox() {
        if (!mainBuilt) return
        outboxArea.removeAllViews()
        val matching = outbox.matching(composerBinding, ::pathKey)
        adapter.setPendingRows(matching.filterNot { it.continuation }.map { value ->
                ChatMessage(value.id, MessageKind.USER, "", value.submittedText.trim().ifEmpty {
                    value.files.joinToString("\n") { it.string("name") }
                }, sentAt = value.createdAt, delivery = when (value.stage) {
                    PendingSendStage.QUEUED -> Delivery.QUEUED
                    PendingSendStage.REJECTED -> Delivery.REJECTED
                    PendingSendStage.WAITING -> Delivery.SENDING
                    PendingSendStage.UNCONFIRMED -> Delivery.UNKNOWN
                })
            })
        val pending = outbox.values().filter { it.stage == PendingSendStage.UNCONFIRMED && (it !in matching || it.continuation) }.takeLast(2)
        outboxArea.visibility = if (pending.isEmpty()) View.GONE else View.VISIBLE
        pending.forEach { value ->
            val preview = value.submittedText.trim().ifEmpty { value.files.firstOrNull()?.string("name").orEmpty() }.take(80)
            val target = if (value.threadId.isNotEmpty()) "会话 ${value.threadId}" else "新会话 · ${value.cwd}"
            val row = Ui.column(this).apply {
                setPadding(Ui.dp(context, 12), Ui.dp(context, 8), Ui.dp(context, 12), Ui.dp(context, 8))
                minimumHeight = Ui.dp(context, 56)
                background = Ui.ripple(Ui.SURFACE, Ui.dp(context, 12).toFloat(), Ui.BORDER)
                isFocusable = true
                contentDescription = "发送状态未确认：$preview"
                setOnClickListener { showPendingSend(value.id) }
            }
            row.addView(Ui.text(this, "发送状态未确认 · 不会自动重发", 12f, Ui.DANGER, true))
            row.addView(Ui.text(this, "$target\n$preview", 12f, Ui.MUTED).apply { maxLines = 3 })
            outboxArea.addView(row, matchWidth(bottom = 8))
        }
    }

    private fun pendingLabel(stage: PendingSendStage): String = when (stage) {
        PendingSendStage.QUEUED -> "等待发送"
        PendingSendStage.REJECTED -> "未发送"
        PendingSendStage.UNCONFIRMED -> "状态未确认"
        PendingSendStage.WAITING -> "发送中"
    }

    private fun showPendingSend(id: String) {
        val value = outbox.get(id) ?: return
        if (value.stage == PendingSendStage.WAITING) {
            toast("请求仍在等待设备确认")
            return
        }
        if (value.stage == PendingSendStage.QUEUED) {
            val dialog = MiuixDialog.Builder(this).setTitle("消息等待发送")
                .setMessage("尚未提交到设备。设备连接且此会话可发送后会自动发送。\n\n${value.submittedText.take(500)}")
                .setPositiveButton("取消发送") { _, _ -> cancelQueuedMessage(value) }
                .setNegativeButton("保留消息", null)
            if (value.threadId.isNotEmpty() && value.threadId != currentThreadId) {
                dialog.setNeutralButton("打开会话") { _, _ -> openThread(value.threadId) }
            } else if (value.threadId.isEmpty() && pathKey(value.cwd) != pathKey(currentCwd)) {
                dialog.setNeutralButton("切换工作区") { _, _ -> selectWorkspace(value.cwd) }
            }
            styledDialog(dialog)
            return
        }
        if (value.stage == PendingSendStage.REJECTED) {
            styledDialog(MiuixDialog.Builder(this).setTitle("消息未发送")
                .setMessage("设备没有接受这条消息。可以重试或取消。\n\n${value.submittedText.take(500)}")
                .setPositiveButton("重试") { _, _ -> requeuePendingSend(value) }
                .setNegativeButton("取消发送") { _, _ -> cancelQueuedMessage(value) })
            return
        }
        val canRestore = !value.continuation && value.questionId.isEmpty()
        val dialog = MiuixDialog.Builder(this)
            .setTitle("发送状态未确认")
            .setMessage("内容已保留，但无法确定设备是否已接受。请先核对会话历史；应用不会自动重发。\n\n${value.submittedText.take(500)}")
            .setPositiveButton("核对会话") { _, _ -> checkReceipt(value, manual = true) }
            .setNeutralButton(if (value.tracked && canRestore) "转为草稿" else "清除标记") { _, _ -> resolvePendingSend(value) }
        if (canRestore && !value.tracked) dialog.setNegativeButton("仍然重发") { _, _ -> retryPendingSend(value) }
        styledDialog(dialog)
    }

    private fun preservePendingDraft(value: PendingSend) {
        val workspace = if (value.threadId.isEmpty()) pathKey(value.cwd) else null
        if (value.continuation || value.questionId.isNotEmpty()) return
        val saved = store.draft(value.agentId, value.threadId, workspace)
        store.saveDraft(value.agentId, value.threadId, ComposerText.afterFailedSend(saved, value.submittedText), workspace)
    }

    private fun verifyPendingSend(value: PendingSend) {
        if (!outbox.canActOn(value, PendingSendStage.UNCONFIRMED)) { toast("消息状态已变化，请重新打开"); return }
        if (!value.tracked && !value.queuedSubmission) preservePendingDraft(value)
        if (value.threadId.isNotEmpty()) {
            if (sending || loading) { toast("请等待当前请求完成后核对"); return }
            openThread(value.threadId)
        } else {
            refreshAll()
            toast("尚未确认新会话是否创建，请核对会话列表后再决定是否重发")
        }
    }

    private fun requeuePendingSend(value: PendingSend) {
        if (!outbox.requeue(value)) { toast("消息状态已变化，请重新打开"); return }
        if (!store.savePendingSends(value.agentId, outbox.values())) {
            outbox.update(value)
            toast("无法保存重试状态")
        }
        updateControls()
    }

    private fun retryPendingSend(value: PendingSend) {
        if (!outbox.canActOn(value, PendingSendStage.UNCONFIRMED)) { toast("消息状态已变化，请重新打开"); return }
        if (value.queuedSubmission) { requeuePendingSend(value); return }
        if (outbox.matching(composerBinding, ::pathKey).none { it.id == value.id }) {
            toast("先打开对应会话并核对内容")
            return
        }
        preservePendingDraft(value)
        restoreDraft(ComposerRestoreToken(composerBinding, composerEditVersion))
        value.mode?.let { store.saveComposerMode(composerBinding, pathKey(composerBinding.cwd), it) }
        outbox.confirmed(value.id); persistOutbox()
        sendMessage(value.steer && running)
    }

    private fun resolvePendingSend(value: PendingSend) {
        if (!outbox.canActOn(value, PendingSendStage.UNCONFIRMED)) { toast("消息状态已变化，请重新打开"); return }
        preservePendingDraft(value)
        outbox.confirmed(value.id); persistOutbox()
        restoreDraft(ComposerRestoreToken(composerBinding, composerEditVersion))
        toast("已清除未确认标记，草稿与附件保留")
    }

    private fun recoverPendingAttachments(binding: ComposerBinding) {
        val targetKey = binding.attachmentKey(::pathKey)
        var changed = false
        outbox.matching(binding, ::pathKey).forEach { value ->
            if (value.attachmentKey.isEmpty() || value.attachmentKey == targetKey) return@forEach
            val source = attachmentStore.load(value.attachmentKey)
            val target = attachmentStore.load(targetKey)
            val merged = LinkedHashMap<String, JSONObject>()
            (target + source).forEach { merged[it.string("draftId").ifEmpty { it.string("path") }] = it }
            attachmentStore.save(targetKey, merged.values.toList())
            attachmentStore.save(value.attachmentKey, emptyList())
            outbox.update(value.copy(attachmentKey = targetKey))
            changed = true
        }
        if (changed) persistOutbox()
    }

    private fun rebindComposer(binding: ComposerBinding): ComposerRestoreToken {
        attachmentSheet?.dismiss()
        markupDialog?.dismiss()
        composerBinding = binding
        if (mainBuilt) {
            setComposerText("")
            renderAttachments()
        } else attachmentFiles = mutableListOf()
        return ComposerRestoreToken(binding, composerEditVersion).also { composerRestoreToken = it }
    }

    private fun bindNewSessionDraft() {
        if (!mainBuilt || currentThreadId.isNotEmpty() || openingThreadId.isNotEmpty() || restoreThreadId.isNotEmpty()) return
        if (composerBinding.agentId != currentAgent() || composerBinding.threadId.isNotEmpty()) return
        val previous = composerRestoreToken
        val binding = ComposerBinding(currentAgent(), "", currentCwd)
        if (binding != composerBinding) {
            // Only an unassigned workspace can follow discovery of the device default.
            if (previous.binding.cwd.isEmpty() && binding.cwd.isNotEmpty()) {
                store.composerMode(previous.binding, pathKey(previous.binding.cwd))?.let { mode ->
                    if (store.composerMode(binding, pathKey(binding.cwd)) == null) store.saveComposerMode(binding, pathKey(binding.cwd), mode)
                    store.saveComposerMode(previous.binding, pathKey(previous.binding.cwd), null)
                }
                outbox.moveQueued(previous.binding, binding, ::pathKey)
                persistOutbox()
            }
            composerBinding = binding
            composerRestoreToken = previous.copy(binding = binding)
        }
        // If input arrived while info/workspaces were in flight, keep it verbatim;
        // only an untouched binding may be populated from persistent state.
        restoreDraft(composerRestoreToken)
    }

    private fun restoreDraft(token: ComposerRestoreToken = ComposerRestoreToken(composerBinding, composerEditVersion)) {
        if (!mainBuilt || token.binding != composerBinding) return
        val binding = token.binding
        val workspace = if (binding.threadId.isEmpty()) pathKey(binding.cwd) else null
        recoverPendingAttachments(binding)
        if (token.editVersion == composerEditVersion) {
            val saved = store.draft(binding.agentId, binding.threadId, workspace)
            setComposerText(OutboxRecovery.draft(saved, outbox.matching(binding, ::pathKey)))
        }
        renderAttachments(); updateSendState()
    }

    private fun saveDraft() {
        if (!mainBuilt) return
        val binding = composerBinding
        val workspace = if (binding.threadId.isEmpty()) pathKey(binding.cwd) else null
        store.saveDraft(binding.agentId, binding.threadId, composer.text.toString(), workspace)
    }

    private fun setComposerText(value: String) {
        if (composer.text.toString() == value) return
        applyingComposerText = true
        try {
            composer.setText(value)
            composer.setSelection(composer.text.length)
        } finally {
            applyingComposerText = false
        }
    }
    private fun copyMessage(text: String) {
        (getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager).setPrimaryClip(ClipData.newPlainText("CodexRM", text))
        // Android 13+ shows its own clipboard confirmation overlay.
        if (Build.VERSION.SDK_INT < 33) toast("消息已复制")
    }

    private fun jumpToLatest() {
        if (adapter.count == 0) return
        if (messageList.canScrollVertically(1)) rememberReading()
        messageList.restoreReadingPosition(ChatListView.ReadingPosition(null))
        latestButton.visibility = View.GONE
    }

    private fun openCachedThread(id: String, archived: Boolean = false): Boolean {
        val cached = conversationCache.read(currentAgent(), id)
        val thread = cached?.optJSONObject("thread") ?: threads.firstOrNull { it.id == id }?.let {
            JSONObject().put("id", it.id).put("name", it.title).put("cwd", it.cwd)
        } ?: return false
        if (thread.string("id") != id) return false
        if (currentThreadId != id) rememberReading()
        currentThread = thread
        currentThreadId = id
        restoreThreadId = id
        currentCwd = thread.string("cwd").ifBlank { currentCwd }
        clearTranscript()
        cachedAt = cached?.optLong("savedAt")?.takeIf { it > 0 } ?: -1L
        readOnly = archived || cached?.optBoolean("readOnly") == true
        archivedThreadId = if (archived) id else ""
        historyCursor = null
        val turns = thread.arrayAt("turns")
        for (index in 0 until turns.length()) turns.optJSONObject(index)?.let(::renderTurn)
        running = false; activeTurnId = ""
        latestDiff = cached?.string("diff").orEmpty().ifBlank { latestDiff }
        rebindComposer(ComposerBinding(currentAgent(), id, currentCwd))
        restoreDraft(composerRestoreToken)
        acceptShareForThread(id)
        renderApproval()
        renderQueue()
        updateControls()
        jumpToLatest()
        return true
    }

    private fun saveConversationIndex() {
        currentAgent().takeIf(String::isNotEmpty)?.let { agent ->
            conversationCache.writeIndex(agent, ConversationIndex(threads, workspaces))
        }
    }

    /** Persist confirmed items immediately; a later authoritative snapshot can fill omitted details. */
    private fun cacheTurn(turn: JSONObject, acknowledgedText: String = "") {
        val thread = currentThread ?: return
        val id = turn.string("id")
        if (id.isEmpty() || thread.string("id") != currentThreadId || archivedThreadId == currentThreadId) return
        val liveItems = adapter.snapshot().filter { it.turnId == id }.mapNotNull { row ->
            val item = items[row.id]
            val buffer = deltaBuffers["${row.id}:text"]?.takeIf { it.turnId == id }
            if (buffer == null) item else cachedReplyItem(item, row.id, buffer.type, row.body) ?: item
        }
        thread.put("turns", mergeCachedTurn(thread, turn, liveItems, acknowledgedText).arrayAt("turns"))
        cacheConversation(thread)
    }

    private fun cacheConversation(thread: JSONObject) {
        val id = thread.string("id")
        if (id.isBlank() || id != currentThreadId) return
        val serialized = JSONObject().put("thread", cachedThreadTail(thread))
            .put("savedAt", System.currentTimeMillis()).put("diff", latestDiff.take(120_000)).put("readOnly", readOnly).toString()
        conversationCache.update(currentAgent(), id) { previous ->
            val snapshot = JSONObject(serialized)
            val tail = snapshot.getJSONObject("thread")
            val restored = previous?.optJSONObject("thread")?.let { preserveCachedReplyText(tail, it) }
            if (restored != null && restored !== tail) snapshot.put("thread", cachedThreadTail(restored))
            snapshot
        }
    }

    private fun finishReasoning(id: String, interrupted: Boolean, duration: Long = -1) {
        val start = reasoningStarted.remove(id)
        val elapsed = if (duration >= 0) duration else start?.let { android.os.SystemClock.elapsedRealtime() - it }
        val status = when {
            interrupted -> "已停止"
            elapsed != null -> "思考 ${elapsed / 1000} 秒"
            else -> "思考完成"
        }
        reasoningStatus[id] = status
        adapter.message(id)?.change(status = status)
    }

    override fun onKeyShortcut(keyCode: Int, event: KeyEvent): Boolean {
        if (!mainVisible || !mainBuilt || !event.hasModifiers(KeyEvent.META_CTRL_ON)) {
            return super.onKeyShortcut(keyCode, event)
        }
        val action: () -> Unit = when (keyCode) {
            KeyEvent.KEYCODE_N -> ::openNewChatEntry
            KeyEvent.KEYCODE_K -> ::openSearchEntry
            KeyEvent.KEYCODE_F -> if (currentThreadId.isNotEmpty() || adapter.count > 0) ::searchConversation else return super.onKeyShortcut(keyCode, event)
            else -> return super.onKeyShortcut(keyCode, event)
        }
        if (event.repeatCount == 0) action()
        return true
    }

    override fun onProvideKeyboardShortcuts(groups: MutableList<KeyboardShortcutGroup>, menu: Menu?, deviceId: Int) {
        super.onProvideKeyboardShortcuts(groups, menu, deviceId)
        if (!mainVisible || !mainBuilt) return
        val shortcuts = mutableListOf(
            KeyboardShortcutInfo("新建会话", KeyEvent.KEYCODE_N, KeyEvent.META_CTRL_ON),
            KeyboardShortcutInfo("搜索会话", KeyEvent.KEYCODE_K, KeyEvent.META_CTRL_ON),
        )
        if (adapter.count > 0) shortcuts += KeyboardShortcutInfo("搜索当前会话", KeyEvent.KEYCODE_F, KeyEvent.META_CTRL_ON)
        groups.add(KeyboardShortcutGroup("CodexRM", shortcuts))
    }

    private fun openNewChatEntry() {
        if (!mainVisible || !mainBuilt) return
        if (currentCwd.isEmpty()) currentCwd = store.selectedWorkspace(currentAgent())
        newChat(showKeyboard = true)
    }

    private fun openSearchEntry() {
        if (!mainVisible) return
        closeSidebar()
        showAllConversationSearch()
    }

    private fun openTransfers() {
        if (!mainVisible || !mainBuilt) return
        if (sidebarOpen) closeSidebar()
        if (transferPage != null) { closeTransfers(); return }
        if (device == null) { toast("请先配对一台电脑"); return }
        composer.clearFocus()
        WindowCompat.getInsetsController(window, mainRoot).hide(WindowInsetsCompat.Type.ime())
        val page = transfers.createPage()
        val surface = ChatHeaderSurface(this, page, wallpaperHost = mainRoot).apply {
            // Put the transfer controls below the header while moving both as one layer.
            page.layoutParams = (page.layoutParams as FrameLayout.LayoutParams).apply {
                topMargin = Ui.dp(this@MainActivity, ChatHeaderSurface.HEIGHT_DP)
            }
            addHeader(buildTopbar(forTransfers = true))
        }
        val host = FrameLayout(this).apply {
            // Do not send touches through the revealed part of the chat during a swipe.
            isClickable = true
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            addView(surface, backPageParams())
        }
        transferPage = page
        transferSurface = surface
        chatSurface.visibility = View.INVISIBLE
        mainRoot.addView(host, mainRoot.indexOfChild(chatSurface) + 1, backPageParams())
        updateTopbarLayout()
        updateControls()
        updateBackHandling()
    }

    private fun closeTransfers() {
        val page = transferPage ?: return
        if (backGesture?.target == BackTarget.TRANSFERS) invalidateBackPreview()
        transferPage = null
        if (page.hasFocus()) {
            page.findFocus()?.clearFocus()
            WindowCompat.getInsetsController(window, mainRoot).hide(WindowInsetsCompat.Type.ime())
        }
        (transferSurface?.parent as? View)?.let(mainRoot::removeView)
        transferSurface = null
        transfers.detachPage()
        chatSurface.visibility = View.VISIBLE
        updateTopbarLayout()
        updateControls()
        updateBackHandling()
    }


    private fun acceptExternalIntent(intent: Intent) {
        when (intent.action) {
            ChatEntryPoints.NEW_CHAT -> openNewChatEntry()
            ChatEntryPoints.SEARCH -> openSearchEntry()
            TaskMonitor.OPEN -> {
                val target = devices.firstOrNull { it.agentId == intent.getStringExtra(TaskMonitor.DEVICE) }
                    ?: return toast("找不到此会话绑定的电脑")
                val thread = intent.getStringExtra(TaskMonitor.THREAD).orEmpty()
                if (target.agentId != currentAgent()) selectDevice(target, closeSidebarAfter = true)
                if (thread.isNotEmpty()) {
                    restoreThreadId = thread
                    if (online && loaded && !loading && !sending) openThread(thread)
                    else if (!online && mainVisible) openCachedThread(thread)
                }
            }
            Intent.ACTION_SEND, Intent.ACTION_SEND_MULTIPLE, Intent.ACTION_PROCESS_TEXT -> {
                pendingShares.addLast(intent)
                reviewSharedDraft()
            }
        }
    }

    private fun canReviewShare() = mainVisible && mainBuilt && resumed && !isFinishing && !isDestroyed &&
        shareDialog == null && !sending && !loading && !preparingAttachments

    private fun schedulePendingShare() {
        if (pendingShares.isEmpty() || !canReviewShare()) return
        handler.removeCallbacks(reviewPendingShare)
        handler.post(reviewPendingShare)
    }

    private fun showShareDialog(builder: MiuixDialog.Builder): MiuixDialog = styledDialog(builder).also { dialog ->
        shareDialog = dialog
        dialog.setOnDismissListener {
            if (shareDialog === dialog) shareDialog = null
            schedulePendingShare()
        }
    }

    @Suppress("DEPRECATION")
    private fun reviewSharedDraft() {
        if (!canReviewShare()) return
        val share = pendingShares.removeFirstOrNull() ?: return
        val text = runCatching {
            share.getCharSequenceExtra(if (share.action == Intent.ACTION_PROCESS_TEXT) Intent.EXTRA_PROCESS_TEXT else Intent.EXTRA_TEXT)
                ?.toString().orEmpty().take(60_000)
        }.getOrDefault("")
        val uris = linkedSetOf<Uri>()
        share.clipData?.let { clips ->
            for (index in 0 until clips.itemCount) clips.getItemAt(index).uri?.let(uris::add)
        }
        when (share.action) {
            Intent.ACTION_SEND_MULTIPLE -> runCatching {
                share.getParcelableArrayListExtra<android.os.Parcelable>(Intent.EXTRA_STREAM)
                    .orEmpty().filterIsInstance<Uri>().forEach(uris::add)
            }
            Intent.ACTION_SEND -> runCatching {
                (share.getParcelableExtra<android.os.Parcelable>(Intent.EXTRA_STREAM) as? Uri)?.let(uris::add)
            }
        }
        val attachments = uris.filter { it.scheme == "content" }
        if (text.isBlank() && attachments.isEmpty()) {
            toast("没有可导入的分享内容")
            schedulePendingShare()
            return
        }
        val content = SharedContent(text, attachments)
        if (store.shareToNewDraft && (attachments.isEmpty() || currentCwd.isNotEmpty() || store.selectedWorkspace(currentAgent()).isNotEmpty())) {
            addToNewSharedDraft(content)
            schedulePendingShare()
            return
        }
        showShareDialog(MiuixDialog.Builder(this)
            .setTitle("分享至 CodexRM")
            .setItems(arrayOf("加入新会话草稿", "选择已有会话", "发给电脑")) { _, index ->
                when (index) {
                    0 -> addToNewSharedDraft(content)
                    1 -> showShareConversations(content)
                    2 -> showShareComputers(content)
                }
            }.setNegativeButton("取消", null))
    }

    private fun addToNewSharedDraft(content: SharedContent) {
        if (sending || loading || preparingAttachments) { toast("请等待当前操作完成"); return }
        restoreThreadId = ""
        if (currentCwd.isEmpty()) currentCwd = store.selectedWorkspace(currentAgent())
        if (content.files.isNotEmpty() && currentCwd.isEmpty()) {
            toast("连接电脑并选择工作目录后即可导入附件")
            return
        }
        closeTransfers()
        newChat(showKeyboard = false)
        if (sidebarOpen) closeSidebar()
        addToDraft(content)
    }

    private fun showShareConversations(content: SharedContent) {
        val current = currentThread?.takeIf { it.string("id").isNotBlank() }?.let(ProtocolFormatter::thread)
        val targetThreads = (listOfNotNull(current) + threads).distinctBy { it.id }
        lateinit var dialog: MiuixDialog
        dialog = showShareDialog(
            MiuixDialog.Builder(this).setTitle("加入对话").setContent {
                MiuixShareTargets(targetThreads) select@{ thread ->
                    if (sending || loading || preparingAttachments) {
                        toast("请等待当前操作完成")
                        return@select
                    }
                    if (thread != null && thread.id != currentThreadId && !online &&
                        conversationCache.read(currentAgent(), thread.id) == null) {
                        toast("电脑离线，暂时无法打开该对话")
                        return@select
                    }
                    dialog.dismiss()
                    when {
                        thread == null -> addToNewSharedDraft(content)
                        thread.id == currentThreadId -> addToDraft(content)
                        else -> {
                            shareForThread = ComposerBinding(currentAgent(), thread.id, thread.cwd) to content
                            openThread(thread.id)
                        }
                    }
                }
            }.setNegativeButton("取消", null),
        )
    }

    private fun acceptShareForThread(threadId: String) {
        val (target, content) = shareForThread ?: return
        if (target.agentId != currentAgent() || target.threadId != threadId) return
        shareForThread = null
        addToDraft(content)
    }

    private fun addToDraft(content: SharedContent) {
        if (content.text.isNotBlank()) {
            setComposerText(listOf(composer.text.toString(), content.text).filter(String::isNotBlank).joinToString("\n\n"))
            saveDraft()
        }
        if (content.files.isNotEmpty()) stageAttachments(attachmentDraftKey(), content.files)
        updateControls()
        toast("已加入对话草稿")
    }

    private fun showShareComputers(content: SharedContent) {
        val targets = devices.filterNot { it.agentId in expiredAgentIds }
        if (targets.isEmpty()) { toast("请先配对电脑"); return }
        showShareDialog(MiuixDialog.Builder(this).setTitle("发给电脑")
            .setItems(targets.map { it.displayName.ifBlank { "已配对电脑" } }.toTypedArray()) { _, index ->
                sendSystemShare(targets[index], content)
            }.setNegativeButton("取消", null))
    }

    private fun sendSystemShare(target: Device, content: SharedContent) {
        if (transfers.sharing) { toast("请先完成当前文件发送"); return }
        if (target !== device) selectDevice(target, closeSidebarAfter = true)
        if (device !== target) return
        if (transferPage == null) openTransfers()
        transfers.enqueue(target, content)
    }

    private fun showTools() {
        closeSidebar()
        val actions = linkedMapOf<String, () -> Unit>()
        if (currentThreadId.isNotEmpty() || adapter.count > 0) actions["搜索当前会话"] = ::searchConversation
        if (currentThreadId.isNotEmpty()) {
            actions["查看改动"] = ::showConversationDiff
            val id = currentThreadId
            val title = currentThread?.let(ProtocolFormatter::thread)?.title ?: "当前对话"
            if (info.optBoolean("threadFork")) {
                actions["从当前进度创建分支"] = {
                    if (currentThreadId == id) createBranch(JSONObject().put("threadId", id).put("excludeTurns", true))
                }
            }
            actions["删除对话"] = { confirmDeleteThread(id, title, id == archivedThreadId) }
        }
        if (info.optBoolean("conversationTools")) {
            actions["搜索所有会话正文"] = ::showAllConversationSearch
            actions["已归档会话"] = ::showArchivedConversations
            if (currentThreadId.isNotEmpty()) actions["关联分支"] = { showRelatedConversations(currentThreadId) }
            if (currentThreadId.isNotEmpty() && currentThreadId == archivedThreadId) {
                actions["恢复当前会话"] = { restoreConversation(currentThreadId) { openThread(it) } }
            }
        }
        actions["连接与重试"] = ::showConnectionActions
        styledDialog(MiuixDialog.Builder(this).setTitle("工具")
            .setItems(actions.keys.toTypedArray()) { _, which -> actions.values.elementAt(which).invoke() })
    }

    private fun toggleTaskMonitor(enabled: Boolean) {
        if (currentAgent().isEmpty()) return
        TaskMonitor.enable(this, currentAgent(), enabled)
        if (!enabled) {
            TaskMonitor.stop(this)
        } else if (Build.VERSION.SDK_INT >= 33 &&
            checkSelfPermission(android.Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(arrayOf(android.Manifest.permission.POST_NOTIFICATIONS), 907)
        } else toast("任务通知已开启，有任务运行时退到后台会继续监听")
    }

    private fun bookmark() = readBookmark(conversationPrefs.getString("read:${currentAgent()}:$currentThreadId", null))

    private fun rememberReading() {
        if (!mainBuilt || currentThreadId.isEmpty() || returningToSearch || conversationJump != null) return
        val anchor = messageList.bookmark() ?: return
        if (adapter.message(anchor.id) == null) return
        val key = "read:${currentAgent()}:$currentThreadId"
        if (!messageList.canScrollVertically(1) && conversationPrefs.contains(key)) return
        conversationPrefs.edit().putString(key, anchor.encode()).apply()
    }

    private fun returnToReading() {
        val anchor = bookmark() ?: return
        conversationJump = ConversationJump(currentThreadId, anchor.id, currentThreadId == archivedThreadId, anchor)
        locateConversationJump()
    }

    private fun toggleFinalOnly() {
        val position = messageList.readingPosition()
        val before = adapter.snapshot()
        adapter.finalOnly = !adapter.finalOnly
        conversationPrefs.edit().putBoolean("final:${currentAgent()}:$currentThreadId", adapter.finalOnly).apply()
        val anchor = position?.anchor
        if (anchor != null && adapter.positionOf(anchor.id) < 0) {
            val turn = before.firstOrNull { it.id == anchor.id }?.turnId
            val target = (0 until adapter.count).lastOrNull { adapter.getItem(it).turnId == turn }
            messageList.scrollToMessage(target ?: 0)
        } else messageList.restoreReadingPosition(position)
        updateControls()
    }

    private fun setSearchReturn(enabled: Boolean) {
        returningToSearch = enabled
        searchReturn.visibility = if (enabled) View.VISIBLE else View.GONE
        updateBackHandling()
    }

    private fun searchConversation() {
        val id = currentThreadId
        val agent = currentAgent()
        if (returningToSearch) {
            conversationJump = null
            adapter.finalOnly = conversationPrefs.getBoolean("final:$agent:$id", false)
            updateControls()
        }
        val state = searches.getOrPut(agent to id) { ConversationSearchState() }
        setSearchReturn(false)
        searchDialog?.dismiss()
        searchDialog = ConversationSearch(this, state, { agent == currentAgent() && id == currentThreadId },
            adapter::snapshot, { historyCursor }, { online && cachedAt == 0L },
            older = { cursor, done ->
                val params = JSONObject().put("threadId", id).put("limit", 30)
                    .put("sortDirection", "desc").put("itemsView", "full")
                if (cursor.isNotEmpty()) params.put("cursor", cursor)
                rpc("thread/turns/list", params) { result, _ -> done(result) }
            },
            jump = { item ->
                rememberReading()
                setSearchReturn(true)
                conversationJump = ConversationJump(id, item, id == archivedThreadId)
                locateConversationJump()
            }).show()
    }

    private fun loadConversationPins() {
        if (!online || !info.optBoolean("conversationTools")) return
        val deviceGeneration = generation
        val request = ++pinRequestVersion
        rpc("codexrm/thread/pins") { page, _ ->
            if (!active(deviceGeneration) || request != pinRequestVersion || page == null) return@rpc
            acceptConversationPins(page, includeSummaries = true)
        }
    }

    private fun acceptConversationPins(page: JSONObject, includeSummaries: Boolean) {
        val ids = page.optJSONArray("ids") ?: return
        pinnedThreadIds = (0 until ids.length()).mapNotNull { index ->
            (ids.opt(index) as? String)?.takeIf(String::isNotBlank)
        }.toSet()
        // The write response contains the ordered IDs but no summaries. Keep
        // metadata for existing pins until a full fetch replaces it.
        val summaries = if (includeSummaries) {
            val data = page.arrayAt("data")
            (0 until data.length()).mapNotNull { data.optJSONObject(it)?.let(ProtocolFormatter::thread) }
        } else pinnedThreads
        pinnedThreads = summaries.filter { it.id in pinnedThreadIds }
        renderWorkspaces()
    }

    private fun updateConversationPin(id: String, pinned: Boolean, ownerGeneration: Int) {
        if (ownerGeneration != generation) return
        if (!online) { toast("设备尚未连接"); return }
        if (pinChange != null) { toast("正在更新置顶，请稍候"); return }
        val change = Any()
        pinChange = change
        rpc("codexrm/thread/pin", JSONObject().put("threadId", id).put("pinned", pinned)) { result, error ->
            if (pinChange !== change) return@rpc
            pinChange = null
            if (!active(ownerGeneration)) return@rpc
            if (error != null) { toast(error.message); return@rpc }
            result?.let { acceptConversationPins(it, includeSummaries = false) }
            if (pinned && id in pinnedThreadIds && sidebarOpen && !showSidebarWorkspaces) sidebarScroll.scrollTo(0, 0)
            // This also invalidates older reads so they cannot revert a confirmed write.
            loadConversationPins()
        }
    }

    private fun sidebarThreadActions(thread: ThreadSummary): Map<String, () -> Unit> {
        val actions = linkedMapOf<String, () -> Unit>("重命名" to { renameThread(thread.id, thread.title) })
        if (info.optBoolean("conversationTools")) {
            val pinned = thread.id in pinnedThreadIds
            val ownerGeneration = generation
            actions[if (pinned) "取消置顶" else "置顶会话"] = { updateConversationPin(thread.id, !pinned, ownerGeneration) }
            actions["关联分支"] = { showRelatedConversations(thread.id) }
        }
        if (ChatEntryPoints.canPinThread(this)) {
            val agent = currentAgent()
            actions["添加到主屏幕"] = {
                if (!ChatEntryPoints.pinThread(this, agent, thread.id, thread.title)) toast("桌面暂时无法添加此快捷方式")
            }
        }
        actions["归档"] = { confirmArchiveThread(thread.id, thread.title) }
        actions["删除对话"] = { confirmDeleteThread(thread.id, thread.title) }
        return actions
    }

    private fun showSidebarThreadActions(thread: ThreadSummary) {
        val actions = sidebarThreadActions(thread)
        styledDialog(MiuixDialog.Builder(this).setTitle(thread.title)
            .setItems(actions.keys.toTypedArray()) { _, index -> actions.values.elementAt(index).invoke() })
    }

    private fun showAllConversationSearch() {
        val owner = device
        val version = generation
        fun sameDevice() = version == generation && owner === device
        referenceSearch?.dismiss()
        referenceSearch = ReferenceSearch(this, local = { query ->
            if (!sameDevice()) emptyList() else buildList {
                fun matches(vararg values: String) = values.any { it.contains(query, ignoreCase = true) }
                (threads + pinnedThreads).distinctBy { it.id }.filter { matches(it.title, it.cwd) }.take(60).forEach { entry ->
                    add(SearchResult("chat:${entry.id}", SearchKind.CHAT, entry.title, entry.cwd) {
                        if (sameDevice() && !loading && !sending) openThread(entry.id)
                    })
                }
                val projects = (workspaces + threads.mapNotNull { it.cwd.takeIf(String::isNotBlank)?.let { path -> Workspace(folderName(path), path) } }).distinctBy { pathKey(it.path) }
                projects.filter { matches(it.name, it.path) }.take(30).forEach { project ->
                    add(SearchResult("project:${project.path}", SearchKind.PROJECT, project.name, project.path) {
                        if (sameDevice()) selectWorkspace(project.path)
                    })
                }
                if (owner != null) transfers.searchableEntries(owner).filter { matches(it.name) }.take(60).forEach { entry ->
                    val ext = entry.name.substringAfterLast('.', "").lowercase(Locale.ROOT)
                    val kind = if (ext in setOf("png", "jpg", "jpeg", "gif", "webp", "svg", "heic", "avif", "bmp", "tiff")) SearchKind.IMAGE else SearchKind.FILE
                    add(SearchResult("file:${entry.id}", kind, entry.name, "文件传输助手 · ${owner.displayName}") { if (sameDevice() && transferPage == null) openTransfers() })
                }
            }
        }, fetch = { query, cursor, complete ->
            if (!active(version) || !info.optBoolean("conversationTools")) {
                complete(emptyList(), "", "连接已更新的电脑 Agent 后可搜索聊天正文")
            } else rpc("codexrm/thread/search", JSONObject().put("query", query).put("cursor", cursor)) { page, error ->
                if (!sameDevice() || page == null || error != null) {
                    complete(emptyList(), "", error?.message ?: "未能搜索聊天正文")
                    return@rpc
                }
                val data = page.arrayAt("hits")
                val hits = (0 until data.length()).mapNotNull { index ->
                    val hit = data.optJSONObject(index) ?: return@mapNotNull null
                    val thread = ProtocolFormatter.thread(hit)
                    val item = hit.string("itemId")
                    if (thread.id.isBlank() || item.isBlank()) return@mapNotNull null
                    val archived = hit.optBoolean("archived")
                    val title = if (archived) "${thread.title} · 已归档" else thread.title
                    SearchResult("chat:${thread.id}", SearchKind.CHAT, title, hit.string("snippet")) {
                        if (active(version) && !loading && !sending) {
                            conversationJump = ConversationJump(thread.id, item, archived)
                            if (currentThreadId == thread.id && (archivedThreadId == thread.id) == archived) locateConversationJump()
                            else openThread(thread.id, archived = archived)
                        }
                    }
                }.distinctBy { it.id }
                complete(hits, page.string("nextCursor"), if (page.optInt("skipped") > 0) "有部分历史无法读取" else "")
            }
        }).also { it.show() }
    }

    private fun locateConversationJump() {
        val target = conversationJump?.takeIf { it.thread == currentThreadId } ?: return
        val filtered = adapter.finalOnly
        if (target.anchor?.groupHeader != true || adapter.positionOf(target.item) < 0) adapter.reveal(target.item)
        if (filtered != adapter.finalOnly) updateControls()
        val position = adapter.positionOf(target.item)
        if (position >= 0) {
            conversationJump = null
            adapter.notifyDataSetChanged()
            if (target.anchor != null) messageList.restoreReadingPosition(ChatListView.ReadingPosition(target.anchor))
            else messageList.scrollToMessage(position)
        } else if (historyCursor != null && online) {
            loadOlderTurns()
        } else {
            conversationJump = null
            toast("这条消息已无法定位")
        }
    }

    private fun showArchivedConversations() {
        val deviceGeneration = generation
        if (!online) { toast("连接电脑后可查看归档会话"); return }
        val panel = ConversationResults(this, "已归档会话", ::styledDialog)
        val shown = mutableSetOf<String>()
        var cursor = ""
        fun load() {
            if (!active(deviceGeneration) || !panel.dialog.isShowing) return
            panel.status.text = "正在加载…"
            panel.more.visibility = View.GONE
            val params = JSONObject().put("archived", true).put("limit", 30)
            if (cursor.isNotEmpty()) params.put("cursor", cursor)
            rpc("thread/list", params) { page, error ->
                if (!active(deviceGeneration) || !panel.dialog.isShowing) return@rpc
                if (page == null || error != null) {
                    panel.status.text = error?.message ?: "无法读取归档会话"
                    panel.more.text = "重试"
                    panel.more.visibility = View.VISIBLE
                    return@rpc
                }
                val data = page.arrayAt("data")
                for (index in 0 until data.length()) {
                    val thread = ProtocolFormatter.thread(data.optJSONObject(index) ?: continue)
                    if (thread.id.isEmpty() || !shown.add(thread.id)) continue
                    val row = panel.row(thread.title, thread.cwd) {
                        if (active(deviceGeneration) && !loading && !sending) {
                            panel.dialog.dismiss()
                            openThread(thread.id, archived = true)
                        }
                    }
                    val restore = Ui.button(this, "恢复") { button ->
                        if (active(deviceGeneration)) {
                            button.isEnabled = false
                            restoreConversation(thread.id, onFailure = { button.isEnabled = true }) {
                                panel.results.removeView(row)
                                shown.remove(thread.id)
                                panel.status.text = if (shown.isEmpty() && cursor.isEmpty()) "暂无归档会话" else ""
                            }
                        }
                    }
                    row.addView(restore, LinearLayout.LayoutParams(-2, -2))
                    row.addView(Ui.button(this, "删除对话") {
                        if (active(deviceGeneration)) confirmDeleteThread(thread.id, thread.title, archived = true) {
                            panel.results.removeView(row)
                            shown.remove(thread.id)
                            panel.status.text = if (shown.isEmpty() && cursor.isEmpty()) "暂无归档会话" else ""
                        }
                    }, LinearLayout.LayoutParams(-2, -2))
                }
                val next = page.string("nextCursor")
                cursor = next.takeUnless { it == cursor }.orEmpty()
                panel.status.text = if (shown.isEmpty() && cursor.isEmpty()) "暂无归档会话" else ""
                panel.more.text = "加载更多归档"
                panel.more.visibility = if (cursor.isNotEmpty()) View.VISIBLE else View.GONE
            }
        }
        panel.more.setOnClickListener { load() }
        load()
    }

    private fun restoreConversation(id: String, onFailure: () -> Unit = {}, onRestored: (String) -> Unit) {
        val deviceGeneration = generation
        rpc("thread/unarchive", JSONObject().put("threadId", id)) { _, error ->
            if (!active(deviceGeneration)) return@rpc
            if (error != null) { onFailure(); toast(error.message); return@rpc }
            loadThreads()
            loadConversationPins()
            toast("会话已恢复")
            onRestored(id)
        }
    }

    private fun showRelatedConversations(id: String) {
        if (!online) { toast("连接电脑后可查看关联分支"); return }
        val panel = ConversationResults(this, "关联分支", ::styledDialog)
        val deviceGeneration = generation
        panel.status.text = "正在加载…"
        rpc("codexrm/thread/related", JSONObject().put("threadId", id)) { page, error ->
            if (!active(deviceGeneration) || !panel.dialog.isShowing) return@rpc
            if (page == null || error != null) { panel.status.text = error?.message ?: "无法读取关联分支"; return@rpc }
            val threads = page.arrayAt("data")
            panel.status.text = if (threads.length() < 2) "此会话还没有关联分支" else ""
            for (index in 0 until threads.length()) {
                val data = threads.optJSONObject(index) ?: continue
                val thread = ProtocolFormatter.thread(data)
                val archived = data.optBoolean("archived")
                val label = when {
                    thread.id == currentThreadId -> " · 当前会话"
                    archived -> " · 已归档"
                    data.string("forkedFromId").isEmpty() -> " · 源会话"
                    else -> ""
                }
                if (threads.length() > 1) panel.row(thread.title + label, thread.cwd) {
                    if (!active(deviceGeneration) || loading || sending) return@row
                    panel.dialog.dismiss()
                    if (thread.id != currentThreadId) openThread(thread.id, archived = archived)
                }
            }
        }
    }

    private fun showMessageActions(message: ChatMessage) {
        if (message.kind != MessageKind.USER || message.turnId.isEmpty() || !online || running || loading || sending || archivedThreadId.isNotEmpty()) {
            copyMessage(message.displayText)
            return
        }
        val actions = linkedMapOf<String, () -> Unit>(
            "复制消息" to { copyMessage(message.body) },
            "编辑并创建分支" to { forkMessage(message, edit = true) },
        )
        if (info.optBoolean("conversationTools")) {
            actions["用原指令重试"] = { forkMessage(message, edit = false) }
            actions["关联分支"] = { showRelatedConversations(currentThreadId) }
        }
        styledDialog(MiuixDialog.Builder(this).setItems(actions.keys.toTypedArray()) { _, index -> actions.values.elementAt(index).invoke() })
    }

    private fun branchDraft(message: ChatMessage): BranchDraft {
        val input = message.userInput
        val text = mutableListOf<String>()
        val files = mutableListOf<JSONObject>()
        var needsAttachments = false
        for (index in 0 until (input?.length() ?: 0)) {
            val item = input?.optJSONObject(index) ?: continue
            if (item.string("type") == "text") {
                val value = item.string("text")
                val file = MessageImages.attachment(value)
                if (file == null) text += value
                else if (file.string("path").isNotEmpty()) files += file.put("draftId", java.util.UUID.randomUUID().toString())
                else needsAttachments = true
            }
        }
        for (index in 0 until (input?.length() ?: 0)) {
            val item = input?.optJSONObject(index) ?: continue
            if (item.string("type") !in listOf("text", "localImage") ||
                item.string("type") == "localImage" && files.none { it.string("path") == item.string("path") }) needsAttachments = true
        }
        return BranchDraft("", if (input == null) message.body else text.joinToString("\n"), files, needsAttachments)
    }

    private fun applyBranchDraft(draft: BranchDraft) {
        pendingBranchDraft = null
        val previous = composer.text.toString()
        setComposerText(listOf(previous, draft.text).filter(String::isNotBlank).joinToString("\n\n"))
        val key = attachmentDraftKey()
        if (draft.files.isNotEmpty()) {
            attachmentStore.save(key, attachmentStore.load(key) + draft.files)
            renderAttachments()
        }
        saveDraft()
        composer.requestFocus()
        if (draft.needsAttachments) toast("部分原附件需要重新添加")
    }

    private fun forkMessage(message: ChatMessage, edit: Boolean) {
        if (currentThreadId.isEmpty() || running || loading || sending || !online) return
        val draft = branchDraft(message)
        val source = currentThreadId
        val params = JSONObject().put("threadId", source).put("excludeTurns", true)
        if (info.optBoolean("conversationTools")) params.put("beforeTurnId", message.turnId)
        else {
            val turns = adapter.snapshot().map(ChatMessage::turnId).filter(String::isNotEmpty).distinct()
            val index = turns.indexOf(message.turnId)
            if (index < 0) return
            if (index == 0) {
                if (historyCursor != null) { toast("请先加载此消息之前的历史"); return }
                newChat(showKeyboard = true)
                applyBranchDraft(draft)
                return
            }
            params.put("lastTurnId", turns[index - 1])
        }
        createBranch(params, draft, edit)
    }

    private fun createBranch(params: JSONObject, draft: BranchDraft? = null, edit: Boolean = false) {
        if (running || loading || sending || !online) { toast("请在连接正常且任务结束后创建分支"); return }
        val source = params.string("threadId")
        val currentGeneration = generation
        loading = true
        updateControls()
        rpc("thread/fork", params) { result, error ->
            if (currentGeneration != generation) return@rpc
            loading = false
            val id = result?.optJSONObject("thread")?.string("id").orEmpty()
            if (error != null || id.isBlank() || id == source) {
                toast(error?.message ?: "无法创建会话分支")
                updateControls()
                return@rpc
            }
            if (currentThreadId != source) {
                updateControls()
                loadThreads(generation)
                return@rpc
            }
            pendingBranchDraft = draft?.copy(thread = id)
            openThread(id)
            loadThreads(generation)
            if (draft != null && !edit) toast("原指令已放入新分支草稿")
        }
    }

    private fun updateDiffButton() {
        if (!::diffButton.isInitialized) return
        val visible = if (latestDiff.isNotBlank() && currentThreadId.isNotEmpty()) View.VISIBLE else View.GONE
        if (diffButton.visibility != visible) {
            diffButton.visibility = visible
            updateTopbarLayout()
        }
        if (visible == View.VISIBLE) {
            val files = diffFiles(latestDiff)
            diffButton.text = "本轮改动 · ${files.size} 个文件  +${files.sumOf { it.added }}  −${files.sumOf { it.removed }}"
        }
    }

    private fun showConversationDiff() {
        val choices = arrayOf("最新一轮改动", "工作区未提交改动")
        styledDialog(MiuixDialog.Builder(this).setTitle("查看改动").setItems(choices) { _, which ->
            if (which == 0) showDiffFiles(choices[0], latestDiff)
            else if (!online || currentCwd.isBlank()) toast("连接电脑并选择工作区后可查看")
            else {
                val agent = currentAgent()
                val cwd = currentCwd
                rpc("codexrm/workspace/diff", JSONObject().put("workspace", cwd).put("threadId", currentThreadId)) { result, error ->
                    if (agent != currentAgent() || cwd != currentCwd) return@rpc
                    if (result != null) {
                        val names = result.arrayAt("untracked")
                        val untracked = (0 until names.length()).mapNotNull { names.optString(it).takeIf(String::isNotBlank) }
                        showDiffFiles(choices[1], result.string("diff"), untracked)
                    }
                    else toast(error?.message ?: "无法读取工作区改动")
                }
            }
        })
    }

    private fun showDiffFiles(title: String, patch: String, untracked: List<String> = emptyList()) {
        val files = diffFiles(patch)
        if (files.isEmpty() && untracked.isEmpty()) { toast("没有可显示的改动"); return }
        val labels = files.map { "${it.name}  +${it.added}  −${it.removed}" } + untracked.map { "$it  未跟踪" }
        styledDialog(MiuixDialog.Builder(this).setTitle(title)
            .setItems(labels.toTypedArray()) { _, index ->
                if (index >= files.size) {
                    val path = untracked[index - files.size]
                    if (directFilesAvailable()) workspaceFiles.openOrDownload(RemoteFile(currentCwd, currentThreadId, path), path.substringAfterLast('/'))
                    else toast("电脑允许远程管理文件且 P2P 直连后，才可打开未跟踪文件")
                    return@setItems
                }
                val file = files[index]
                val content = Ui.text(this, file.patch, 12f).apply {
                    typeface = android.graphics.Typeface.MONOSPACE
                    setTextIsSelectable(true)
                    setPadding(Ui.dp(context, 16), Ui.dp(context, 10), Ui.dp(context, 16), Ui.dp(context, 10))
                }
                styledDialog(MiuixDialog.Builder(this).setTitle(file.name)
                    .setView(ScrollView(this).apply { addView(content) })
                    .setNeutralButton("复制差异") { _, _ -> copyMessage(file.patch) }.setPositiveButton("关闭", null))
            }.setNegativeButton("关闭", null))
    }

    private fun showConnectionActions() {
        val current = device ?: return
        val actions = linkedMapOf<String, () -> Unit>()
        actions["重新连接"] = { disconnect(); connect() }
        val onlineAt = conversationPrefs.getLong("seen:${current.agentId}", 0)
        val lastSeen = if (onlineAt > 0) "\n上次在线：${java.text.DateFormat.getDateTimeInstance().format(java.util.Date(onlineAt))}" else ""
        val status = connectionNotice.text.toString().ifBlank { "电脑已连接" }
        styledDialog(MiuixDialog.Builder(this).setTitle("${current.displayName}\n$status$lastSeen")
            .setItems(actions.keys.toTypedArray()) { _, which -> actions.values.elementAt(which).invoke() })
    }

    private fun rpc(method: String, params: JSONObject = JSONObject(), callback: RpcCallback) {
        val current = client
        if (current == null) callback.onComplete(null, IOException("设备未连接"))
        else current.request(method, params, callback = callback)
    }
    private fun active(value: Int): Boolean = value == generation && online && mainVisible
    private fun openActive(id: String, value: Int): Boolean = value == openGeneration && id == openingThreadId && online
    private fun currentAgent(): String = device?.agentId.orEmpty()
    private fun supportsFileDownloads(): Boolean = info.optBoolean("mentionedFileDownloads", info.optBoolean("directFiles"))
    private fun directFilesAvailable(): Boolean = client?.usingDirect == true && info.optBoolean("directFiles")
    private fun updateDirectFiles() {
        val management = online && info.optBoolean("directFiles")
        workspaceFiles.connectionChanged()
        if (!management) workspaceFiles.closeManager()
        if (::workspaceFilesButton.isInitialized) workspaceFilesButton.visibility = if (management) View.VISIBLE else View.GONE
        if (::workspaceButton.isInitialized) workspaceButton.isLongClickable = management
        val directReady = client?.usingDirect == true
        val imagesReady = online && (info.optBoolean("images") || info.optJSONObject("attachments")?.optBoolean("relayHistoryImages") == true)
        val retryImages = (directReady && !directImagesReady) || (imagesReady && !infoImagesReady)
        directImagesReady = directReady
        infoImagesReady = imagesReady
        if (::adapter.isInitialized) {
            adapter.showUnlinkedFileCards = directFilesAvailable()
            adapter.showFileCards = directReady && supportsFileDownloads()
            if (retryImages) adapter.refreshFailedImages()
        }
    }
    private fun loadVisualization(ref: VisualizationRef, done: (String?, String?) -> Unit) {
        val connection = client
        val thread = currentThreadId
        if (!online || connection == null || thread.isBlank()) {
            done(null, "连接运行 Codex 的设备后重试")
            return
        }
        if (!info.optBoolean("inlineVisualizations")) {
            done(null, "当前 Agent 不支持互动图表，请更新后重试")
            return
        }
        val scope = openGeneration
        connection.request("codexrm/visualization/read", JSONObject().put("threadId", thread).put("path", ref.path), 15_000) { result, error ->
            if (isDestroyed || client !== connection || currentThreadId != thread || openGeneration != scope) {
                done(null, "连接或会话已切换，请重试")
            } else {
                done(result?.string("html"), error?.message)
            }
        }
    }

    private fun openMessageFile(file: ArtifactCard) {
        workspaceFiles.openOrDownload(RemoteFile(currentCwd, currentThreadId, file.path), file.name)
    }

    private fun openWorkspaceFiles(path: String, threadId: String, startAtComputer: Boolean = false): Boolean {
        if (!info.optBoolean("directFiles")) return false
        val computerFiles = info.optBoolean("computerFiles")
        if (path.isEmpty() && !computerFiles) return false
        if (!directFilesAvailable()) {
            toast(if (client?.usingDirect == true) "此电脑未允许远程管理文件" else "P2P 直连后才能管理文件")
            return true
        }
        workspaceFiles.open(RemoteFile(path, threadId, ""), computerFiles, startAtComputer)
        return true
    }
    private fun requestKey(id: Any?): String = "${id?.javaClass?.simpleName}:${id.toString()}"
    private fun pathKey(path: String): String {
        var value = if (info.string("os") == "windows" || device?.os == "windows") path.replace('\\', '/').lowercase() else path
        value = value.trimEnd('/'); return value.ifEmpty { "/" }
    }
    private fun folderName(path: String): String = path.trimEnd('/', '\\').substringAfterLast('/').substringAfterLast('\\').ifEmpty { path }
    private fun matchWidth(top: Int = 0, bottom: Int = 0): LinearLayout.LayoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { topMargin = Ui.dp(this@MainActivity, top); bottomMargin = Ui.dp(this@MainActivity, bottom) }
    private fun String?.ifNullOrEmpty(fallback: String): String = if (isNullOrEmpty()) fallback else this
    private fun toast(message: String?) { if (!message.isNullOrEmpty()) Toast.makeText(this, message, Toast.LENGTH_LONG).show() }
    private fun styledDialog(builder: MiuixDialog.Builder): MiuixDialog = builder.show()


    private fun currentBackTarget(): BackTarget? = when {
        mainVisible && quotaOverlay != null -> BackTarget.QUOTA
        mainVisible && sidebarOpen && devicesExpanded -> BackTarget.DEVICES
        mainVisible && sidebarOpen -> BackTarget.SIDEBAR
        mainVisible && transferPage != null -> BackTarget.TRANSFERS
        mainVisible && returningToSearch -> BackTarget.SEARCH
        !mainVisible && devices.any { it.agentId !in expiredAgentIds } -> BackTarget.PAIR
        else -> null
    }

    private fun performBack(target: BackTarget) = when (target) {
        BackTarget.QUOTA -> closeQuota()
        BackTarget.DEVICES -> toggleDevices()
        BackTarget.SIDEBAR -> closeSidebar()
        BackTarget.TRANSFERS -> closeTransfers()
        BackTarget.SEARCH -> searchConversation()
        BackTarget.PAIR -> showMain()
    }

    private fun startBackGesture(progress: Float, fromRightEdge: Boolean) {
        backGesture?.let { finishBackGesture(commit = it.completingBack) }
        val target = currentBackTarget() ?: return
        val direction = if (fromRightEdge) -1 else 1
        val preview = when (target) {
            BackTarget.QUOTA, BackTarget.SEARCH -> null
            BackTarget.DEVICES -> panelBackPreview(deviceDropdown, -Ui.dp(this, 16).toFloat())
            BackTarget.SIDEBAR -> sidebarBackPreview()
            BackTarget.TRANSFERS -> transferBackPreview(direction)
            BackTarget.PAIR -> pairBackPreview(direction)
        }
        backGesture = BackGesture(target, preview)
        progressBackGesture(progress)
    }

    private fun sidebarBackPreview(): BackPreview {
        sidebar.animate().cancel()
        sidebarShade.animate().cancel()
        val startX = sidebar.translationX
        val width = sidebar.layoutParams.width.coerceAtLeast(1).toFloat()
        return BackPreview(
            draw = { progress -> drawSidebar(startX + (-width - startX) * progress) },
            restore = { committing -> if (!committing) animateSidebar() },
        )
    }

    private fun panelBackPreview(panel: View, offset: Float): BackPreview {
        panel.animate().cancel()
        val startY = panel.translationY
        val startAlpha = panel.alpha
        return BackPreview(
            draw = { progress ->
                panel.translationY = startY + (offset - startY) * progress
                panel.alpha = startAlpha * (1f - progress)
            },
            restore = {
                panel.translationY = 0f
                panel.alpha = 1f
            },
        )
    }

    private fun backPageParams() = FrameLayout.LayoutParams(
        ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT,
    )

    private fun transferBackPreview(direction: Int): BackPreview? {
        val surface = transferSurface?.takeIf { it.width > 0 } ?: return null
        val previousAccessibility = chatSurface.importantForAccessibility
        val previousFocusability = chatSurface.descendantFocusability
        chatSurface.importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS
        chatSurface.descendantFocusability = ViewGroup.FOCUS_BLOCK_DESCENDANTS
        chatSurface.visibility = View.VISIBLE
        return BackPreview(
            draw = { progress -> surface.translationX = direction * surface.width * progress },
            restore = { committing ->
                surface.translationX = 0f
                if (!committing) chatSurface.visibility = View.INVISIBLE
                chatSurface.importantForAccessibility = previousAccessibility
                chatSurface.descendantFocusability = previousFocusability
            },
        )
    }

    private fun pairBackPreview(direction: Int): BackPreview? {
        val page = pairPage ?: return null
        val host = page.parent as? FrameLayout ?: return null
        if (!mainBuilt || mainRoot.parent != null) return null
        val conversation = mainRoot
        val previousAccessibility = conversation.importantForAccessibility
        val previousFocusability = conversation.descendantFocusability
        // Reveal the conversation while keeping focus and input on the pairing form.
        conversation.importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS
        conversation.descendantFocusability = ViewGroup.FOCUS_BLOCK_DESCENDANTS
        val touchShield = View(this).apply {
            isClickable = true
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        host.addView(conversation, 0, backPageParams())
        host.addView(touchShield, 1, backPageParams())
        host.requestApplyInsets()
        return BackPreview(
            draw = { progress -> page.translationX = direction * host.width * progress },
            restore = {
                page.translationX = 0f
                host.removeView(touchShield)
                host.removeView(conversation)
                conversation.importantForAccessibility = previousAccessibility
                conversation.descendantFocusability = previousFocusability
            },
        )
    }

    private fun progressBackGesture(progress: Float) {
        val gesture = backGesture ?: return
        if (gesture.invalidated || gesture.completion != null) return
        gesture.progress = progress.coerceIn(0f, 1f)
        gesture.preview?.draw?.invoke(gesture.progress)
    }

    private fun invokeSystemBack() {
        val gesture = backGesture
        if (gesture == null) {
            currentBackTarget()?.let(::performBack)
            return
        }
        if (gesture.completion != null) {
            if (!gesture.completingBack) {
                finishBackGesture(commit = false)
                currentBackTarget()?.let(::performBack)
            }
            return
        }
        settleBackGesture(gesture, commit = true)
    }

    private fun cancelSystemBack() {
        val gesture = backGesture ?: return
        if (gesture.target == BackTarget.TRANSFERS && gesture.completion == null) {
            settleBackGesture(gesture, commit = false)
        } else {
            finishBackGesture(commit = false)
        }
    }

    private fun settleBackGesture(gesture: BackGesture, commit: Boolean) {
        val endProgress = if (commit) 1f else 0f
        val preview = gesture.preview
        if (gesture.invalidated || preview == null || gesture.progress == endProgress) {
            finishBackGesture(commit)
            return
        }
        // The platform may invoke before reaching the end of the slide (e.g. on a fling).
        val distance = kotlin.math.abs(endProgress - gesture.progress)
        val completion = ValueAnimator.ofFloat(gesture.progress, endProgress).apply {
            duration = (150 * distance).toLong().coerceIn(50, 150)
            addUpdateListener { preview.draw(it.animatedValue as Float) }
            addListener(object : AnimatorListenerAdapter() {
                override fun onAnimationEnd(animation: Animator) = finishBackGesture(commit)
            })
        }
        gesture.completingBack = commit
        gesture.completion = completion
        completion.start()
    }

    private fun invalidateBackPreview() {
        val gesture = backGesture ?: return
        if (gesture.invalidated) return
        // A network or UI update can replace the destination mid-swipe. Consume this swipe
        // without applying it to the new destination, even if the previous panel reopens.
        gesture.invalidated = true
        gesture.preview?.restore?.invoke(false)
        gesture.preview = null
        if (gesture.completion != null) finishBackGesture(commit = false)
    }

    private fun finishBackGesture(commit: Boolean) {
        val gesture = backGesture ?: return
        backGesture = null
        gesture.completion?.removeAllListeners()
        gesture.completion?.cancel()
        val committing = commit && !gesture.invalidated && currentBackTarget() == gesture.target
        gesture.preview?.restore?.invoke(committing)
        if (committing) performBack(gesture.target)
        updateBackHandling()
    }

    @SuppressLint("GestureBackNavigation") // API 28-32 fallback; newer versions use the platform dispatcher.
    @Suppress("DEPRECATION")
    @Deprecated("Deprecated in Java")
    override fun onBackPressed() {
        val target = currentBackTarget()
        if (target == null) super.onBackPressed() else performBack(target)
    }

    private fun updateBackHandling() {
        val callback = backCallback ?: return
        val target = currentBackTarget()
        if (backGesture?.let { it.target != target } == true) invalidateBackPreview()
        val interceptBack = target != null || backGesture != null
        if (interceptBack == backCallbackRegistered) return
        if (interceptBack) {
            SystemBackCompat.register(this, callback)
        } else {
            SystemBackCompat.unregister(this, callback)
        }
        backCallbackRegistered = interceptBack
    }
}

internal fun shouldRetryStartupUpdateCheck(
    lastCheckOkAt: Long,
    lastAttemptAt: Long,
    now: Long,
    cooldownMs: Long = STARTUP_UPDATE_RETRY_COOLDOWN_MS,
): Boolean {
    if (lastCheckOkAt > 0L) return false
    if (lastAttemptAt <= 0L) return true
    return now - lastAttemptAt >= cooldownMs
}

internal fun pairingClaimErrorMessage(error: Exception?, fallback: String = "配对失败"): String {
    if (error is ApiException) {
        if (!error.code.isNullOrBlank()) {
            val mapped = pairingErrorMessage(error.status, error.code, null)
            if (!mapped.startsWith("HTTP ")) return mapped
        }
        when (error.status) {
            404 -> return pairingErrorMessage(404, "pairing_not_found")
            409 -> return pairingErrorMessage(409, "pairing_claimed")
            410 -> return pairingErrorMessage(410, "pairing_expired")
            429 -> return pairingErrorMessage(429, "capacity_exceeded")
        }
        val message = error.message.orEmpty().trim()
        if (message.isNotEmpty() && message != "HTTP ${error.status}") return message
        return fallback
    }
    return error?.message?.takeIf { it.isNotBlank() } ?: fallback
}

internal fun versionInfoToJson(info: UpdateChecker.VersionInfo): String = JSONObject()
    .put("versionCode", info.versionCode)
    .put("versionName", info.versionName)
    .put("releaseNotes", info.releaseNotes)
    .put("downloadUrl", info.downloadUrl)
    .put("fileSize", info.fileSize)
    .put("sha256", info.sha256)
    .toString()

internal fun versionInfoFromJson(raw: String?): UpdateChecker.VersionInfo? {
    if (raw.isNullOrBlank()) return null
    return runCatching {
        val json = JSONObject(raw)
        val versionCode = json.getLong("versionCode")
        val versionName = json.getString("versionName")
        val downloadUrl = json.getString("downloadUrl")
        val fileSize = json.getLong("fileSize")
        val sha256 = json.getString("sha256")
        if (versionCode <= 0L || versionName.isBlank() || downloadUrl.isBlank() || fileSize <= 0L) {
            null
        } else {
            UpdateChecker.VersionInfo(versionCode, versionName, json.optString("releaseNotes", ""), downloadUrl, fileSize, sha256)
        }
    }.getOrNull()
}
