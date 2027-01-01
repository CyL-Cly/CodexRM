package com.codexrm.mobile

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network as AndroidNetwork
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.net.wifi.WifiManager
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.util.Log
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.json.JSONObject
import org.json.JSONArray
import java.io.IOException
import java.net.Inet4Address
import java.net.Inet6Address

private const val RPC_OUTCOME_UNKNOWN = -32098
private const val DIRECT_START_TIMEOUT_MS = 8_000L
// Allow the start signal and a full native P2P negotiation (P2PAttempt in Go).
private const val DESKTOP_SHARE_CONNECT_TIMEOUT_MS = 30_000L
private const val DUAL_UNPREDICTABLE_NAT = "dual_unpredictable_nat"
private const val WS_PROTOCOL_BASE = "codexrm"
private const val WS_PROTOCOL_TOKEN_PREFIX = "codexrm.token."
private const val WS_AUTH_BODY_PEEK_BYTES = 4_096L
private const val WS_AUTH_CODE_SECURE_REPAIR = "secure_repair_required"
private const val WS_AUTH_CODE_UNAUTHORIZED = "unauthorized"
private val wsPairingErrors = setOf(WS_AUTH_CODE_SECURE_REPAIR, "pairing_claimed", "pairing_expired", "pairing_not_found")
internal const val WS_BLANK_TOKEN_MESSAGE = "连接凭据为空，请重新扫码配对。"
internal const val WS_INVALID_URL_MESSAGE = "服务器地址无效，无法建立连接，请检查配对地址。"

internal enum class ConnectionState { CONNECTING, RECONNECTING, ONLINE, OFFLINE }
internal class RpcOutcomeUnknown(message: String) : IOException(message)
internal class CodexRpcError(message: String, val code: Int = 0) : IOException(message) {
    fun isUnknownMethod(method: String): Boolean = code == -32601 || code == -32600 &&
        message.orEmpty().let { it.contains(method) && (it.contains("unknown variant") || it.contains("unknown method")) }
}

internal fun decodeCodexRpcError(error: JSONObject): IOException {
    val message = error.string("message").ifEmpty { "Codex 请求失败" }
    val code = error.optInt("code")
    return if (code == RPC_OUTCOME_UNKNOWN) RpcOutcomeUnknown(message) else CodexRpcError(message, code)
}

private fun isRfc6455Token(value: String): Boolean {
    if (value.isEmpty()) return false
    for (c in value) {
        val ok = c in 'A'..'Z' || c in 'a'..'z' || c in '0'..'9' || c in "!#$%&'*+-.^_`|~"
        if (!ok) return false
    }
    return true
}

private fun isBearerHeaderSafe(value: String): Boolean {
    if (value.isEmpty()) return false
    for (c in value) {
        if (c.code < 0x21 || c.code > 0x7e) return false
    }
    return true
}

internal fun clientWebSocketRequest(serverUrl: String, token: String): Request? {
    if (token.isBlank()) return null
    val base = serverUrl.trimEnd('/').toHttpUrlOrNull() ?: return null
    val url = base.newBuilder()
        .addPathSegments("api/v1/client/ws")
        .query(null)
        .fragment(null)
        .build()
    val builder = Request.Builder().url(url)
    if (isRfc6455Token(token)) {
        // Server selects only "codexrm" in Sec-WebSocket-Protocol response; OkHttp does not reject it.
        builder.header("Sec-WebSocket-Protocol", "$WS_PROTOCOL_BASE, $WS_PROTOCOL_TOKEN_PREFIX$token")
    } else {
        builder.header("Sec-WebSocket-Protocol", WS_PROTOCOL_BASE)
        // Server bearerWithSource prefers Authorization header > subprotocol > query (never use query).
        if (isBearerHeaderSafe(token)) builder.header("Authorization", "Bearer $token")
    }
    return builder.build()
}

internal data class RelaySocketFailure(
    val stopRetrying: Boolean,
    val code: String?,
    val message: String?,
)

internal fun parseWsAuthErrorCode(body: String?): String {
    if (!body.isNullOrBlank()) {
        val json = runCatching { JSONObject(body.removePrefix("\uFEFF").trim()) }.getOrNull()
        json?.string("code")?.trim()?.takeIf { it in wsPairingErrors }?.let { return it }
    }
    return WS_AUTH_CODE_UNAUTHORIZED
}

internal fun wsAuthFailureMessage(code: String, status: Int = 401): String = when (code) {
    in wsPairingErrors -> pairingErrorMessage(status, code)
    else -> "连接凭据已失效或被移除，请重新扫码配对。"
}

internal fun resolveRelaySocketFailure(statusCode: Int?, body: String?): RelaySocketFailure {
    if (statusCode != null && statusCode in 400..499) {
        val code = parseWsAuthErrorCode(body)
        // Only 401 is terminal by status alone. An unrelated proxy 404/409/410 can recover.
        if (statusCode == 401 || code in wsPairingErrors) {
            return RelaySocketFailure(stopRetrying = true, code = code, message = wsAuthFailureMessage(code, statusCode))
        }
    }
    return RelaySocketFailure(stopRetrying = false, code = null, message = null)
}

internal fun resolveRelaySocketFailure(response: Response?): RelaySocketFailure {
    val statusCode = response?.code ?: return resolveRelaySocketFailure(null, null)
    // Must peek synchronously in onFailure: OkHttp closes response.body as soon as onFailure returns.
    val body = if (statusCode in 400..499) {
        runCatching { response.peekBody(WS_AUTH_BODY_PEEK_BYTES).string() }.getOrNull()
    } else null
    return resolveRelaySocketFailure(statusCode, body)
}

internal fun sanitizeP2PReason(reason: String?): String? {
    if (reason.isNullOrEmpty()) return null
    val truncated = reason.take(40)
    return if (truncated.all { it in 'A'..'Z' || it in 'a'..'z' || it in '0'..'9' || it == '_' }) truncated else null
}

internal fun buildP2PSignal(kind: String, id: String = "", reason: String? = null): JSONObject {
    val signal = JSONObject().put("version", 1).put("kind", kind)
    if (id.isNotEmpty()) signal.put("id", id)
    sanitizeP2PReason(reason)?.let { signal.put("reason", it) }
    return signal
}

internal fun interface RpcCallback { fun onComplete(result: JSONObject?, error: Exception?) }

internal sealed interface DirectStatus {
    data class Connected(val lan: Boolean, val ipVersion: Int) : DirectStatus {
        val label: String get() {
            val route = if (lan) "局域网直连" else "公网 P2P 直连"
            val family = when (ipVersion) {
                4 -> "IPv4"
                6 -> "IPv6"
                else -> "IP 版本未知"
            }
            return "$route · $family"
        }
    }
    data object Negotiating : DirectStatus
    data class Relay(val reason: String) : DirectStatus
}

// Both the native transport and RM's stop signal can report these reasons.
internal fun directFailureReason(code: String, wasConnected: Boolean = false): String = when (code) {
    "passive_timeout" -> "等待对方响应直连请求超时。"
    "no_peer_candidate" -> "未找到对方可用的直连地址。"
    DUAL_UNPREDICTABLE_NAT -> "双方网络的公网端口都不固定，暂时无法直连。"
    "punch_canceled" -> "本次直连尝试已取消。"
    "agent_candidate_unverified" -> "RM 未能验证电脑端的直连地址。"
    "client_candidate_unverified" -> "RM 未能验证手机的直连地址。"
    "invalid_offer" -> "RM 拒绝了格式无效的直连候选。"
    "expired" -> if (wasConnected) "本次直连会话已到期。" else "本次直连协商已超时。"
    else -> if (wasConnected) "直连已断开。" else "本次未能建立直连。"
}

internal fun directRelayStatus(reason: String, waitForChange: Boolean = false): DirectStatus.Relay {
    val retry = if (waitForChange) "网络或电脑端连接变化后会重新尝试直连。" else "稍后会自动重试直连。"
    return DirectStatus.Relay("${reason}当前通过 RM 中继，聊天可正常使用。$retry")
}

internal class CodexClient(
    context: Context,
    private val device: Device,
    private val listener: Listener,
    private val relayOnly: Boolean = false,
) {
    internal interface Listener {
        fun onState(state: ConnectionState, agent: JSONObject?)
        fun onRpcEvent(message: JSONObject)
        fun onFailure(message: String)
        fun onAuthorizationExpired()
        fun onDirectFallback()
        fun onDirectStatusChanged() = Unit
    }

    private data class Pending(val callback: RpcCallback, val timeout: Runnable, val direct: Boolean)
    private class PendingNAT(val id: String, val callback: (NatDiagnosticResult) -> Unit, val timeout: Runnable) {
        var started = false
        var phoneDone = false
        var usesP2PStun = false
        var phone: JSONObject? = null
        var agent: JSONObject? = null
    }
    private var pendingNAT: PendingNAT? = null
    private var queuedNAT: ((NatDiagnosticResult) -> Unit)? = null
    private var natRetryAtMs = 0L
    private val main = Handler(Looper.getMainLooper())
    private val pending = HashMap<Int, Pending>()
    private var socket: WebSocket? = null
    private var active = false
    private var online = false
    private var relayOnline = false
    private var generation = 0
    private var nextId = 0
    private val relayReconnect = RelayReconnect()
    private var reconnect: Runnable? = null
    private var secureRelay: SecureRelay? = null
    private val welcomeTimeout = Runnable { scheduleReconnect() }
    private var direct: DirectTransport? = null
    private var lanAttempt: DirectTransport? = null
    private var independentLAN = false
    private var directId = ""
    private var directLifetime: DirectRelayLifetime? = null
    private val directActive get() = directLifetime != null
    private var persistentDirect = false
    private val directSurvivesRelayLoss get() = directLifetime?.survivesRelayLoss == true
    private var directPath = DirectStatus.Connected(lan = false, ipVersion = 0)
    private var directNetworkHandle = 0L
    private val appContext = context.applicationContext
    val lanConnected get() = active && online && directActive && directPath.lan && device.secureKey.isNotEmpty()

    private var directWifiLock: WifiManager.WifiLock? = null
    internal val usingDirect: Boolean get() = directActive
    internal fun directTransport(): DirectTransport? = activeDirectTransport
    private val activeDirectTransport: DirectTransport? get() = direct.takeIf { directActive }

    internal fun withDesktopShareTransport(ready: (DirectTransport?) -> Unit): () -> Unit {
        val started = SystemClock.elapsedRealtime()
        val connection = socket
        val check = object : Runnable {
            private var negotiated = directStatus == DirectStatus.Negotiating
            override fun run() {
                val transport = activeDirectTransport
                val now = SystemClock.elapsedRealtime()
                negotiated = negotiated || directStatus == DirectStatus.Negotiating
                if (transport != null || !active || !online || socket !== connection || relayOnly || !NativeP2P.available ||
                    (negotiated && directStatus is DirectStatus.Relay) || directRetry.delay(now) == null ||
                    (!directAvailable && now - started >= DIRECT_START_TIMEOUT_MS) ||
                    now - started >= DESKTOP_SHARE_CONNECT_TIMEOUT_MS
                ) ready(transport)
                else main.postDelayed(this, 100)
            }
        }
        main.post(check)
        return { main.removeCallbacks(check) }
    }
    var directStatus: DirectStatus = initialDirectStatus()
        private set
    private var startTimeout: Runnable? = null
    // An available signal may arrive before agent_status. Keep it for this RM socket.
    private var directAvailable = false
    private var legacyDirectLease = 0L
    private val parkRelay = Runnable {
        if (active && directLifetime?.parkDelay(SystemClock.elapsedRealtime()) == 0L && pendingNAT == null && queuedNAT == null) {
            detachRelay("LAN direct", graceful = true)
        }
    }
    private val directRetry = DirectRetry()
    private val retryDirect = Runnable { tryDirect() }
    private val connectivity = context.getSystemService(ConnectivityManager::class.java)
    private var defaultNetwork: AndroidNetwork? = null
    private val networkCallback = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(network: AndroidNetwork) {
            main.post {
                if (!active || connectivity?.activeNetwork != network || network == defaultNetwork) return@post
                val changed = defaultNetwork != null || socket != null || reconnect != null
                defaultNetwork = network
                if (changed && !directSurvivesRelayLoss) scheduleReconnect(networkRestored = true)
            }
        }
        override fun onLost(network: AndroidNetwork) {
            main.post {
                if (active && network == defaultNetwork && connectivity?.activeNetwork != network) {
                    defaultNetwork = null
                    if (!directSurvivesRelayLoss) scheduleReconnect()
                }
            }
        }
    }
    private var directSources = emptyList<DirectSource>()
    private val refreshDirectSources = Runnable {
        if (active) {
            val sources = collectDirectSources()
            if (sources != directSources) {
                directSources = sources
                directRetry.onNetworkChanged()
                cancelLANAttempt()
                if (independentLAN && sources.none { it.lan && it.handle == directNetworkHandle }) {
                    dropDirect("局域网已切换。")
                }
                startLAN()
                tryDirect()
            }
        }
    }
    private val directNetworksCallback = object : ConnectivityManager.NetworkCallback() {
        private fun changed() {
            main.removeCallbacks(refreshDirectSources)
            main.postDelayed(refreshDirectSources, 500)
        }
        override fun onAvailable(network: AndroidNetwork) = changed()
        override fun onLost(network: AndroidNetwork) = changed()
        override fun onLinkPropertiesChanged(network: AndroidNetwork, linkProperties: LinkProperties) = changed()
        override fun onCapabilitiesChanged(network: AndroidNetwork, networkCapabilities: NetworkCapabilities) = changed()
    }
    // Compatibility with peers that did not negotiate RM-independent P2P.
    private val renewLegacyDirectLease = object : Runnable {
        override fun run() {
            if (!active || !relayOnline || !directActive || directSurvivesRelayLoss) return
            if (SystemClock.elapsedRealtime() >= legacyDirectLease) dropDirect("旧版直连授权续期超时。", stopReason = "lease_timeout")
            else if (!sendSignal("renew", directId)) dropDirect("无法通过 RM 续期旧版直连授权。", stopReason = "lease_renew_failed")
            else main.postDelayed(this, 4_000)
        }
    }

    fun start() {
        if (active) return
        active = true
        directRetry.reset()
        defaultNetwork = connectivity?.activeNetwork
        runCatching { connectivity?.registerDefaultNetworkCallback(networkCallback) }
        if (!relayOnly && NativeP2P.available) {
            directSources = collectDirectSources()
            val networks = NetworkRequest.Builder().addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN).build()
            runCatching { connectivity?.registerNetworkCallback(networks, directNetworksCallback) }
        }
        listener.onState(ConnectionState.CONNECTING, null)
        startLAN()
        open()
    }

    private fun open() {
        reconnect = null
        if (!active || socket != null || (directSurvivesRelayLoss && queuedNAT == null)) return
        if (device.token.isBlank()) {
            haltRelayAuth(WS_BLANK_TOKEN_MESSAGE)
            return
        }
        if (device.secureKey.isEmpty() && device.serverUrl.startsWith("http://", ignoreCase = true)) {
            stop()
            listener.onAuthorizationExpired()
            return
        }
        val request = clientWebSocketRequest(device.serverUrl, device.token)
        if (request == null) {
            haltRelayAuth(WS_INVALID_URL_MESSAGE, notifyExpired = false)
            return
        }
        directAvailable = false
        directRetry.onRelayReplaced()
        if (!directActive && lanAttempt == null) resetDirectStatus()
        val currentGeneration = ++generation
        closeSecureRelay()
        if (device.secureKey.isNotEmpty()) {
            secureRelay = SecureRelay(device.clientId, device.secureKey,
                write = { socket?.send(it) == true },
                onReady = { handle(JSONObject().put("type", "welcome").put("status", "connected").toString(), authenticated = true) },
                onMessage = { handle(it.toString(), authenticated = true) },
                onFailure = { if (active && currentGeneration == generation) scheduleReconnect() })
        }
        socket = Network.webSocketClient.newWebSocket(request, object : WebSocketListener() {
            override fun onMessage(webSocket: WebSocket, text: String) {
                main.post {
                    if (active && currentGeneration == generation) handle(text)
                }
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                val failure = resolveRelaySocketFailure(response)
                main.post {
                    if (!active || currentGeneration != generation) return@post
                    if (failure.stopRetrying) {
                        haltRelayAuth(failure.message ?: wsAuthFailureMessage(""))
                    } else {
                        Log.d("CodexRM", "Relay WebSocket failed", t)
                        scheduleReconnect()
                    }
                }
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                main.post {
                    if (active && currentGeneration == generation) scheduleReconnect()
                }
            }

            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                webSocket.close(code, null)
                main.post { if (active && currentGeneration == generation) scheduleReconnect() }
            }
        })
        // The WebSocket ping timer starts only after the handshake.
        main.postDelayed(welcomeTimeout, 15_000)
    }

    private fun handle(text: String, onDirect: Boolean = false, authenticated: Boolean = false) {
        val envelope = try { JSONObject(text) } catch (_: Exception) { return }
        val type = envelope.string("type")
        if (!onDirect && !authenticated && secureRelay != null && type != "p2p") {
            secureRelay?.receive(envelope)
            return
        }
        if (onDirect && (!directActive || type != "server_message")) return
        when (type) {
            "welcome", "agent_status" -> {
                main.removeCallbacks(welcomeTimeout)
                relayReconnect.onWelcome(SystemClock.elapsedRealtime())
                val wasRelayOnline = relayOnline
                relayOnline = envelope.string("status") == "connected"
                online = relayOnline || directSurvivesRelayLoss
                listener.onState(if (online) ConnectionState.ONLINE else ConnectionState.OFFLINE, envelope.optJSONObject("agent"))
                if (!relayOnline && wasRelayOnline) {
                    if (!directSurvivesRelayLoss) {
                        dropDirect(signalPeer = false)
                        if (lanAttempt == null) resetDirectStatus()
                    }
                    rejectPending("远程设备已离线", onDirect = false)
                    finishNAT("远程设备已离线。")
                }
                if (relayOnline) {
                    queuedNAT?.let { callback ->
                        queuedNAT = null
                        diagnoseNAT(callback)
                    }
                    tryDirect()
                }
            }
            "p2p" -> envelope.optJSONObject("p2p")?.let {
                if (it.string("kind").startsWith("diagnose_")) handleNAT(it) else directSignal(it)
            }
            "server_message" -> {
                val message = envelope.optJSONObject("message") ?: return
                if (message.has("method")) {
                    listener.onRpcEvent(message)
                    return
                }
                val id = (message.opt("id") as? Number)?.toInt() ?: return
                val request = pending[id]?.takeIf { it.direct == onDirect } ?: return
                pending.remove(id)
                main.removeCallbacks(request.timeout)
                val error = message.optJSONObject("error")
                if (error == null) request.callback.onComplete(message.optJSONObject("result") ?: JSONObject(), null)
                else request.callback.onComplete(null, decodeCodexRpcError(error))
            }
            "error" -> {
                val id = envelope.string("streamId").toIntOrNull()
                val request = if (id == null) null else pending[id]?.takeUnless { it.direct }?.also { pending.remove(id) }
                if (request == null) {
                    listener.onFailure(envelope.string("error").ifEmpty { "中继请求失败" })
                } else {
                    main.removeCallbacks(request.timeout)
                    request.callback.onComplete(null, IOException(envelope.string("error")))
                }
            }
        }
    }

    private fun sendSignal(kind: String, id: String = "", reason: String? = null): Boolean {
        val signal = buildP2PSignal(kind, id, reason)
        if (kind == "begin") {
            signal.put("dualNatPunch", true)
            signal.put("clientInitiated", true)
            signal.put("ipv6", true)
            if (device.secureKey.isNotEmpty()) signal.put("persistent", true)
            if (collectDirectSources().any { it.lan }) signal.put("lan", true)
        }
        return socket?.send(JSONObject().put("type", "p2p").put("p2p", signal).toString()) == true
    }

    fun diagnoseNAT(callback: (NatDiagnosticResult) -> Unit) {
        val unavailable = when {
            !active || (!relayOnline && !directSurvivesRelayLoss) -> "RM 尚未连接，无法进行 NAT 诊断。"
            !NativeP2P.available -> "手机无法加载 P2P 原生库。"
            pendingNAT != null || queuedNAT != null -> "诊断已在进行，请稍后再试。"
            SystemClock.elapsedRealtime() < natRetryAtMs -> "诊断刚刚发起过，请稍后重试。"
            else -> null
        }
        if (unavailable != null) {
            callback(NatDiagnosticResult(null, null, unavailable, retryAtMs = natRetryAtMs))
            return
        }
        if (!relayOnline) {
            if (socket != null) {
                callback(NatDiagnosticResult(null, null, "RM 尚未连接，无法进行 NAT 诊断。"))
            } else {
                queuedNAT = callback
                main.removeCallbacks(parkRelay)
                open()
            }
            return
        }
        val id = java.util.UUID.randomUUID().toString()
        val timeout = Runnable {
            val reason = if (pendingNAT?.started == true) "部分诊断未在时限内返回。" else "RM 未响应诊断请求，请检查 RM 是否已升级。"
            finishNAT(reason)
        }
        pendingNAT = PendingNAT(id, callback, timeout)
        main.postDelayed(timeout, 4_000)
        if (!sendSignal("diagnose", id)) finishNAT("无法通过 RM 发送诊断请求。")
    }

    private fun handleNAT(signal: JSONObject) {
        val request = pendingNAT ?: return
        if (signal.optInt("version") != 1 || signal.string("id") != request.id) return
        when (signal.string("kind")) {
            "diagnose_error" -> {
                val reason = signal.string("reason")
                if (reason == "diagnose_busy") setNATCooldown(signal, 14_000)
                finishNAT(when (reason) {
                    "agent_unavailable" -> "Agent 未连接。"
                    "agent_unsupported" -> "Agent 不支持 NAT 诊断，请更新 Agent。"
                    "no_ipv4_stun" -> "RM 没有可用的 IPv4 诊断端点，请管理员配置 CODEXRM_P2P_NAT_STUN。"
                    "diagnose_busy" -> "诊断刚刚发起过，请稍后重试。"
                    else -> "RM 无法启动 NAT 诊断。"
                })
            }
            "diagnose_start" -> {
                if (request.started) return
                val endpoints = signal.optJSONArray("stun")?.takeIf { it.length() in 1..4 }
                if (endpoints == null) { finishNAT("RM 没有下发可用的 STUN 端点。"); return }
                request.started = true
                request.usesP2PStun = signal.optBoolean("natUsesP2PStun")
                setNATCooldown(signal, 14_000)
                main.removeCallbacks(request.timeout)
                main.postDelayed(request.timeout, 14_000)
                val data = endpoints.toString().toByteArray(Charsets.UTF_8)
                Thread({
                    val report = runCatching {
                        NativeP2P.diagnoseNat(data)?.let { JSONObject(it.toString(Charsets.UTF_8)) }
                    }.getOrNull()
                    main.post {
                        if (pendingNAT !== request) return@post
                        request.phone = report
                        request.phoneDone = true
                        if (request.agent != null) finishNAT()
                    }
                }, "codexrm-nat-diagnostic").start()
            }
            "diagnose_result" -> if (request.started) {
                request.agent = signal.optJSONObject("natResult") ?: return
                if (request.phoneDone) finishNAT()
            }
        }
    }

    private fun setNATCooldown(signal: JSONObject, fallbackMs: Long) {
        val waitMs = signal.optLong("natRetryAfterMs", fallbackMs).coerceIn(1, 14_000)
        natRetryAtMs = SystemClock.elapsedRealtime() + waitMs
    }

    private fun finishNAT(reason: String? = null) {
        val queued = queuedNAT
        val request = pendingNAT
        queuedNAT = null
        pendingNAT = null
        queued?.invoke(NatDiagnosticResult(null, null, reason, retryAtMs = natRetryAtMs))
        if (request != null) {
            main.removeCallbacks(request.timeout)
            request.callback(NatDiagnosticResult(request.phone, request.agent, reason, request.usesP2PStun, natRetryAtMs))
        }
        scheduleRelayParking()
    }

    private fun directBecameActive() {
        val lifetime = DirectRelayLifetime(independentLAN, persistentDirect, directPath.lan, SystemClock.elapsedRealtime())
        directLifetime = lifetime
        if (!lifetime.survivesRelayLoss) {
            main.postDelayed(renewLegacyDirectLease, 4_000)
            return
        }
        reconnect?.let(main::removeCallbacks)
        reconnect = null
        scheduleRelayParking()
    }

    private fun scheduleRelayParking() {
        main.removeCallbacks(parkRelay)
        if (active && socket != null && pendingNAT == null && queuedNAT == null) {
            directLifetime?.parkDelay(SystemClock.elapsedRealtime())?.let { main.postDelayed(parkRelay, it) }
        }
    }

    private data class DirectSource(val handle: Long, val prefix: String, val lan: Boolean)

    @Suppress("DEPRECATION")
    private fun collectDirectSources(): List<DirectSource> {
        val manager = connectivity ?: return emptyList()
        val default = manager.activeNetwork
        if (default != null && manager.getNetworkCapabilities(default)?.hasTransport(NetworkCapabilities.TRANSPORT_VPN) == true) {
            return emptyList()
        }
        val networks = (listOfNotNull(default) + manager.allNetworks.sortedBy { it.networkHandle }).distinct()
        val addresses = networks.mapNotNull { network ->
            val caps = manager.getNetworkCapabilities(network) ?: return@mapNotNull null
            val lan = caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) || caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)
            val cell = caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)
            if (caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN) || (!lan && !cell) ||
                (cell && (!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET) ||
                    (network != default && !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED))))) return@mapNotNull null
            manager.getLinkProperties(network)?.linkAddresses.orEmpty().asSequence()
                .filter { link ->
                    val address = link.address
                    !address.isAnyLocalAddress && !address.isLoopbackAddress && !address.isLinkLocalAddress && !address.isMulticastAddress &&
                        (address is Inet4Address || (address is Inet6Address && address.address[0].toInt() and 0xe0 == 0x20))
                }
                .sortedBy { it.address.hostAddress }
                .groupBy { it.address is Inet6Address }.values.map { family ->
                    family.take(2).map { link ->
                        val ip = link.address.hostAddress.orEmpty().substringBefore('%')
                        DirectSource(network.networkHandle, "$ip/${link.prefixLength}",
                            lan && link.address is Inet4Address && link.address.isSiteLocalAddress && link.prefixLength in 1..31)
                    }
                }
        }.flatten()
        return ((addresses.mapNotNull { it.getOrNull(0) }) + addresses.mapNotNull { it.getOrNull(1) }).take(12)
    }

    private val retryLAN = Runnable { startLAN() }

    private fun cancelLANAttempt() {
        main.removeCallbacks(retryLAN)
        val attempt = lanAttempt
        lanAttempt = null
        attempt?.close()
    }

    private fun startLAN() {
        if (!active || relayOnly || device.secureKey.isEmpty() || direct != null || lanAttempt != null || !NativeP2P.available) return
        val sources = directSources.filter { it.lan }
        if (sources.isEmpty()) return
        cancelDirectTimers()
        main.removeCallbacks(retryLAN)
        val hints = appContext.getSharedPreferences("lan_peers", Context.MODE_PRIVATE)
        val hintKey = "${device.agentId}:${device.clientId}"
        val config = JSONObject().put("kind", "local_lan").put("version", 1)
            .put("clientId", device.clientId).put("pairKey", device.secureKey)
            .put("cachedHost", hints.getString(hintKey, "").orEmpty())
            .put("localSources", JSONArray(sources.map {
                JSONObject().put("network", it.handle.toString()).put("prefix", it.prefix).put("lan", true)
            }))
        val transport = DirectTransport.open(config) ?: return
        lanAttempt = transport
        reportDirectStatus(DirectStatus.Negotiating)
        transport.read(main, { text ->
            if (lanAttempt === transport) {
                val frame = runCatching { JSONObject(text) }.getOrNull()
                if (frame?.string("type") == "native_lan_active") {
                    lanAttempt = null
                    direct = transport
                    independentLAN = true
                    directPath = DirectStatus.Connected(lan = true, ipVersion = frame.optInt("ipVersion"))
                    directNetworkHandle = frame.string("network").toLongOrNull() ?: 0L
                    acquireDirectWifiLock()
                    hints.edit().putString(hintKey, frame.string("host")).apply()
                    val wasOnline = online
                    online = true
                    directBecameActive()
                    if (!wasOnline) listener.onState(ConnectionState.ONLINE, null)
                    reportDirectStatus(directPath)
                }
            } else if (direct === transport && independentLAN) {
                handle(text, onDirect = true)
            }
        }, {
            if (lanAttempt === transport) {
                lanAttempt = null
                resetDirectStatus()
                tryDirect()
                main.postDelayed(retryLAN, 30_000)
            } else if (direct === transport && independentLAN) {
                dropDirect("局域网直连已断开。")
            }
        })
    }

    internal fun retryDirectForShare() {
        if (!active || relayOnly || directActive) return
        directRetry.onManualRetry()
        // Wake the scheduled reconnect without replacing a live socket.
        if (socket == null) reconnect?.let { main.removeCallbacks(it); open() }
        // Respect an in-progress handshake and the relay's per-client retry window.
        if (startTimeout == null) startLAN()
        tryDirect()
    }

    private fun tryDirect() {
        if (relayOnly) return
        val now = SystemClock.elapsedRealtime()
        if (!active || !relayOnline || !directAvailable || direct != null || lanAttempt != null || startTimeout != null || !NativeP2P.available) return
        main.removeCallbacks(retryDirect)
        val delay = directRetry.delay(now)
        if (delay == null || delay > 0) {
            // A LAN probe or relay reconnect may have reset the displayed status during cooldown.
            val reason = directRetry.lastFailure ?: "暂未建立直连。"
            reportDirectStatus(directRelayStatus(reason, waitForChange = delay == null))
            if (delay != null) main.postDelayed(retryDirect, delay)
            return
        }
        if (!sendSignal("begin")) {
            scheduleReconnect()
            return
        }
        directRetry.requested(now)
        reportDirectStatus(DirectStatus.Negotiating)
        val timeout = Runnable {
            startTimeout = null
            retryAfterDirectFailure("等待 RM 开始直连协商超时。")
        }
        startTimeout = timeout
        main.postDelayed(timeout, DIRECT_START_TIMEOUT_MS)
    }

    private fun initialDirectStatus() = DirectStatus.Relay(
        if (!NativeP2P.available) "此应用无法加载 P2P 原生库。"
        else "当前连接未收到 RM 的 P2P 能力通知。请检查 RM 和 Agent 是否支持直连，以及 RM 是否正确接收两端的源地址。"
    )

    private fun reportDirectStatus(status: DirectStatus) {
        if (directStatus == status) return
        directStatus = status
        listener.onDirectStatusChanged()
    }

    private fun clearStartTimeout() {
        startTimeout?.let(main::removeCallbacks)
        startTimeout = null
    }

    private fun cancelDirectTimers() {
        clearStartTimeout()
        main.removeCallbacks(retryDirect)
    }

    private fun resetDirectStatus() {
        cancelDirectTimers()
        reportDirectStatus(initialDirectStatus())
    }

    private fun retryAfterDirectFailure(reason: String, wasConnected: Boolean = false) {
        if (!active || !online) return
        directRetry.failed(SystemClock.elapsedRealtime(), wasConnected, reason)
        reportDirectStatus(directRelayStatus(reason))
        tryDirect()
    }

    private fun suspendDirectForMapping(signalPeer: Boolean) {
        val reason = directFailureReason(DUAL_UNPREDICTABLE_NAT)
        directRetry.suspendForMapping(SystemClock.elapsedRealtime(), reason)
        cancelDirectTimers()
        dropDirect(signalPeer = signalPeer, stopReason = DUAL_UNPREDICTABLE_NAT)
        reportDirectStatus(directRelayStatus(reason, waitForChange = true))
    }

    private fun nativeFailure(reason: String): String = when (reason) {
        "prepare" -> "手机无法准备 UDP 直连候选地址。"
        "force_relay" -> "已跳过直连打洞，改用 RM 中继。"
        "peer_offer_timeout", "offer_timeout" -> "等待 Agent 的直连候选地址超时。"
        "offer_send_timeout" -> "发送手机直连候选地址超时。"
        "start_timeout" -> "等待 RM 开始直连协商超时。"
        "punch_timeout" -> "UDP 打洞超时，双方未能建立直连路径。"
        "punch_no_udp" -> "手机未收到 UDP 打洞回包。"
        "punch_no_valid_udp" -> "手机收到 UDP 数据，但没有通过本次直连校验的打洞包。"
        "punch_unconfirmed" -> "手机收到了有效打洞包，但双方未完成路径确认。"
        "peer_ready" -> "未能完成直连就绪信令。"
        "quic_handshake" -> "UDP 路径已确认，但 QUIC 握手未完成。"
        "control_stream" -> "QUIC 已连接，但直连控制流未能建立。"
        "handshake" -> "直连握手失败或超时。"
        "activation_timeout" -> "等待 Agent 确认启用直连超时。"
        "auto_loss" -> "直连丢包过高，已切换到 RM 中继。"
        "manual_switch" -> "已按要求切换网络，当前使用 RM 中继。"
        "negotiate_canceled" -> "直连协商已取消。"
        else -> directFailureReason(reason, directActive)
    }

    private fun directSignal(signal: JSONObject) {
        if (signal.optInt("version") != 1) return
        val id = signal.string("id")
        when (signal.string("kind")) {
            "available" -> {
                directAvailable = true
                // RM sends this when a P2P-capable Agent connects or when the RM socket is new.
                directRetry.onAgentAvailable()
                tryDirect()
            }
            "busy" -> if (online && startTimeout != null) {
                clearStartTimeout()
                retryAfterDirectFailure("RM 的直连会话已满。")
            }
            "start" -> {
                if (!relayOnline || !directAvailable || id.length != 36 || !NativeP2P.available) return
                if (lanAttempt != null || independentLAN) {
                    sendSignal("stop", id, "lan_active")
                    return
                }
                if (direct != null) return
                cancelDirectTimers()
                directRetry.started(SystemClock.elapsedRealtime())
                directPath = DirectStatus.Connected(lan = false, ipVersion = 0)
                directNetworkHandle = 0L
                val sources = collectDirectSources()
                directSources = sources
                signal.put("localSources", JSONArray(sources.map {
                    JSONObject().put("network", it.handle.toString()).put("prefix", it.prefix).put("lan", it.lan)
                }))
                val transport = DirectTransport.open(signal) ?: run {
                    sendSignal("stop", id, "prepare")
                    retryAfterDirectFailure("手机无法启动 P2P 直连。")
                    return
                }
                direct = transport
                persistentDirect = device.secureKey.isNotEmpty() && signal.optBoolean("persistent")
                directId = id
                reportDirectStatus(DirectStatus.Negotiating)
                transport.read(main, { text ->
                    if (direct === transport) {
                        val message = runCatching { JSONObject(text) }.getOrNull()
                        val outgoing = message?.optJSONObject("p2p")
                        when {
                            message?.string("type") == "native_direct_failure" -> {
                                val reason = message.string("reason")
                                if (reason == DUAL_UNPREDICTABLE_NAT) suspendDirectForMapping(signalPeer = true)
                                else dropDirect(nativeFailure(reason), stopReason = reason)
                            }
                            !directActive && message?.string("type") == "native_direct_path" -> {
                                directPath = DirectStatus.Connected(message.optBoolean("lan"), message.optInt("ipVersion"))
                                directNetworkHandle = message.string("network").toLongOrNull() ?: 0L
                            }
                            !directActive && message?.string("type") == "p2p" && outgoing?.string("id") == id -> {
                                if (device.secureKey.isNotEmpty() && outgoing.string("kind") == "offer") {
                                    outgoing.put("pinMac", signedDirectPin(device, id, "client", outgoing.string("pin")))
                                }
                                if (socket?.send(message.toString()) != true) dropDirect("无法通过 RM 交换直连信令。", stopReason = "signal_send_failed")
                            }
                            directActive -> handle(text, onDirect = true)
                        }
                    }
                }, {
                    if (direct === transport) {
                        dropDirect(
                            if (directActive) "QUIC 连接已断开。" else "手机端直连协商已结束。",
                            stopReason = if (directActive) "transport_closed" else "handshake",
                        )
                    }
                })
            }
            "offer" -> if (id == directId) {
                if (device.secureKey.isNotEmpty() && !verifyDirectPin(device, id, signal)) {
                    dropDirect("直连身份验证失败。", stopReason = "pin_verify_failed")
                } else direct?.signal(signal) ?: Unit
            }
            "ready" -> if (id == directId) direct?.signal(signal) ?: Unit
            "active" -> if (id == directId && direct != null && !directActive) {
                if (!persistentDirect) legacyDirectLease = SystemClock.elapsedRealtime() + 12_000
                directBecameActive()
                directRetry.connected()
                direct?.signal(signal)
                acquireDirectWifiLock()
                reportDirectStatus(directPath)
                Log.i("CodexRM-P2P", "Direct transport active (lan=${directPath.lan}, ipVersion=${directPath.ipVersion})")
            }
            "lease" -> if (id == directId && directActive && !persistentDirect && SystemClock.elapsedRealtime() < legacyDirectLease) {
                legacyDirectLease = SystemClock.elapsedRealtime() + 12_000
            }
            "stop" -> if (direct != null && id == directId && !directSurvivesRelayLoss) {
                val code = signal.string("reason")
                if (!directActive && code == DUAL_UNPREDICTABLE_NAT) {
                    suspendDirectForMapping(signalPeer = false)
                    return
                }
                dropDirect(directFailureReason(code, directActive), signalPeer = false)
            }
        }
    }

    private fun acquireDirectWifiLock() {
        if (!directPath.lan || directWifiLock != null || Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return
        // Android only applies this mode while the app is foreground and screen on.
        // Do not hold it for cellular, Ethernet, public P2P, or the RM relay.
        runCatching {
            val network = if (directNetworkHandle != 0L) AndroidNetwork.fromNetworkHandle(directNetworkHandle)
                else connectivity?.activeNetwork
            if (connectivity?.getNetworkCapabilities(network)?.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) == true) {
                directWifiLock = appContext.getSystemService(WifiManager::class.java)
                    ?.createWifiLock(WifiManager.WIFI_MODE_FULL_LOW_LATENCY, "CodexRM:LAN")
                    ?.apply { acquire() }
            }
        }.onFailure { Log.w("CodexRM-P2P", "Wi-Fi low latency mode unavailable", it) }
    }

    private fun dropDirect(failure: String? = null, signalPeer: Boolean = true, stopReason: String? = null) {
        val previous = direct ?: return
        val wasActive = directActive
        val wasIndependent = independentLAN
        val survivedRelayLoss = directSurvivesRelayLoss
        if (signalPeer && !wasIndependent) sendSignal("stop", directId, stopReason)
        independentLAN = false
        persistentDirect = false
        directLifetime = null
        if (survivedRelayLoss) online = active && relayOnline
        main.removeCallbacks(renewLegacyDirectLease)
        main.removeCallbacks(parkRelay)
        directId = ""
        direct = null
        directWifiLock?.let { lock ->
            runCatching { lock.release() }.onFailure { Log.w("CodexRM-P2P", "Wi-Fi lock release failed", it) }
        }
        directWifiLock = null
        previous.close()
        rejectPending("直连已中断，请求结果未知，请先同步状态", onDirect = true)
        if (wasIndependent && active && failure != null) {
            if (relayOnline) {
                reportDirectStatus(directRelayStatus(failure))
            } else if (socket != null) {
                listener.onState(ConnectionState.RECONNECTING, null)
                resetDirectStatus()
            }
            main.postDelayed(retryLAN, 1_000)
        } else if (failure != null) {
            if (survivedRelayLoss && !relayOnline && active && socket != null) {
                listener.onState(ConnectionState.RECONNECTING, null)
                resetDirectStatus()
            } else {
                retryAfterDirectFailure(failure, wasActive)
            }
        }
        if (wasActive && failure != null && online) listener.onDirectFallback()
        if (survivedRelayLoss && failure != null && active && socket == null) scheduleReconnect()
    }

    private fun sendBusiness(text: String, onDirect: Boolean): Boolean {
        if (!onDirect) return secureRelay?.send(text) ?: (device.secureKey.isEmpty() && socket?.send(text) == true)
        val transport = direct
        if (transport?.send(text) == true) return true
        main.post { if (directActive && direct === transport) dropDirect("QUIC 无法发送数据。", stopReason = "quic_send_failed") }
        return false
    }

    fun request(method: String, params: JSONObject = JSONObject(), timeoutMs: Long = 120_000, callback: RpcCallback) {
        val directOnly = method.startsWith("codexrm/attachment/") || method == "codexrm/image/read"
        if (directOnly && !usingDirect) {
            main.post { callback.onComplete(null, IOException("此文件传输需要 P2P 直连")) }
            return
        }
        request(method, params, requireDirect = directOnly, timeoutMs = timeoutMs, callback = callback)
    }

    fun requestDesktopShare(transport: DirectTransport, operation: String, params: JSONObject, callback: RpcCallback) {
        if (activeDirectTransport !== transport) {
            main.post { callback.onComplete(null, IOException(DESKTOP_SHARE_DIRECT_REQUIRED)) }
            return
        }
        request("codexrm/attachment/$operation", params, requireDirect = true, timeoutMs = 120_000, callback = callback)
    }

    fun requestProviderSettings(operation: String, params: JSONObject, requireDirect: Boolean, callback: RpcCallback) {
        request("codexrm/provider/$operation", params, requireDirect, timeoutMs = 35_000, callback)
    }

    fun requestPhoneTransfer(operation: String, params: JSONObject, callback: RpcCallback) {
        request("codexrm/phoneTransfer/$operation", params, requireDirect = true, timeoutMs = 20_000, callback = callback)
    }

    fun requestDirectFile(operation: String, params: JSONObject, callback: RpcCallback) {
        request("codexrm/directFile/$operation", params, requireDirect = true, timeoutMs = 20_000, callback = callback)
    }

    fun measureDirectLatency(callback: (Long?, Exception?) -> Unit) {
        val transport = activeDirectTransport
        if (transport == null) {
            main.post { callback(null, IOException("P2P 直连已断开。")) }
            return
        }
        transport.measureLatency(main) { elapsedNanos ->
            when {
                activeDirectTransport !== transport -> callback(null, IOException("P2P 直连已断开。"))
                elapsedNanos <= 0L -> callback(null, IOException("延迟测试没有收到有效响应，请重试。"))
                else -> callback(((elapsedNanos + 500_000) / 1_000_000).coerceAtLeast(1), null)
            }
        }
    }

    private fun request(method: String, params: JSONObject, requireDirect: Boolean, timeoutMs: Long, callback: RpcCallback) {
        if (requireDirect && !directActive) {
            main.post { callback.onComplete(null, IOException("P2P 直连已断开。")) }
            return
        }
        if (!active || !online || (socket == null && !directActive)) {
            main.post { callback.onComplete(null, IOException("设备未连接，请确认本地 Agent 正在运行")) }
            return
        }
        nextId = if (nextId == Int.MAX_VALUE) 1 else nextId + 1
        val id = nextId
        val timeout = Runnable {
            val request = pending.remove(id)
            request?.callback?.onComplete(null, RpcOutcomeUnknown(if (requireDirect) "P2P 直连请求超时" else "请求超时，请检查本地 Codex 是否正常运行"))
        }
        val onDirect = directActive
        pending[id] = Pending(callback, timeout, onDirect)
        val message = JSONObject().put("id", id).put("method", method).put("params", params)
        val envelope = JSONObject()
            .put("type", "client_message")
            .put("streamId", id.toString())
            .put("message", message)
        if (!sendBusiness(envelope.toString(), onDirect)) {
            pending.remove(id)
            callback.onComplete(null, IOException("消息发送失败"))
            return
        }
        main.postDelayed(timeout, timeoutMs)
    }

    fun respond(id: Any, result: Any): Boolean {
        val message = JSONObject().put("id", id).put("result", result)
        return sendResponse(message)
    }

    fun respondError(id: Any, message: String): Boolean {
        val error = JSONObject().put("code", -32000).put("message", message)
        return sendResponse(JSONObject().put("id", id).put("error", error))
    }

    private fun sendResponse(message: JSONObject): Boolean {
        if (!active || !online) {
            listener.onFailure("连接已断开，操作未发送")
            return false
        }
        val envelope = JSONObject().put("type", "client_message").put("message", message)
        val sent = sendBusiness(envelope.toString(), directActive)
        if (!sent) listener.onFailure("连接已断开，操作未发送")
        return sent
    }

    private fun closeSecureRelay() {
        secureRelay?.close()
        secureRelay = null
    }

    private fun detachRelay(reason: String, graceful: Boolean = false) {
        relayReconnect.onDisconnected(SystemClock.elapsedRealtime())
        main.removeCallbacks(welcomeTimeout)
        main.removeCallbacks(parkRelay)
        reconnect?.let(main::removeCallbacks)
        reconnect = null
        relayOnline = false
        generation++
        closeSecureRelay()
        val previous = socket
        socket = null
        if (graceful) previous?.close(1000, reason) else previous?.cancel()
        rejectPending("服务器连接中断", onDirect = false)
        finishNAT("服务器连接中断。")
    }

    private fun haltRelayAuth(message: String, notifyExpired: Boolean = true) {
        stop()
        listener.onFailure(message)
        listener.onState(ConnectionState.OFFLINE, null)
        if (notifyExpired) listener.onAuthorizationExpired()
    }

    private fun scheduleReconnect(networkRestored: Boolean = false) {
        if (!active) return
        online = directSurvivesRelayLoss
        detachRelay("RM disconnected")
        if (directSurvivesRelayLoss) return
        dropDirect(signalPeer = false)
        if (lanAttempt == null) resetDirectStatus()
        listener.onState(ConnectionState.RECONNECTING, null)
        if (networkRestored) directRetry.onNetworkChanged()
        val delay = relayReconnect.nextDelay(networkRestored)
        val task = Runnable { open() }
        reconnect = task
        main.postDelayed(task, delay)
    }

    private fun rejectPending(message: String, onDirect: Boolean? = null) {
        val requests = pending.filterValues { onDirect == null || it.direct == onDirect }.keys.mapNotNull { pending.remove(it) }
        requests.forEach {
            main.removeCallbacks(it.timeout)
            it.callback.onComplete(null, RpcOutcomeUnknown(message))
        }
    }

    fun stop() {
        if (!active && socket == null) return
        active = false
        online = false
        relayOnline = false
        cancelLANAttempt()
        runCatching { connectivity?.unregisterNetworkCallback(networkCallback) }
        runCatching { connectivity?.unregisterNetworkCallback(directNetworksCallback) }
        main.removeCallbacks(refreshDirectSources)
        main.removeCallbacks(renewLegacyDirectLease)
        main.removeCallbacks(parkRelay)
        main.removeCallbacks(welcomeTimeout)
        dropDirect()
        cancelDirectTimers()
        generation++
        reconnect?.let(main::removeCallbacks)
        reconnect = null
        rejectPending("连接已关闭")
        finishNAT("连接已关闭。")
        closeSecureRelay()
        socket?.close(1000, "Activity stopped")
        socket = null
    }
}
