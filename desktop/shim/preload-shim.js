// CodexRM pure remote client preload + app-server bridge shim (classic script, no inline code).
// Runs synchronously before webview module bundles. Provides Electron preload globals and a
// local Cap'n Web host session whose appServer service forwards JSON-RPC to CodexRM remote agent.
(function () {
  "use strict";

  var rootEl = document.documentElement;
  var DEFAULT_UA = "Codex Desktop/26.1218.102019 (Windows NT 10.0; x64)";
  var THEME_KEY = "codexrm.theme";

  if (!Symbol.dispose) Symbol.dispose = Symbol.for("dispose");
  if (!Symbol.asyncDispose) Symbol.asyncDispose = Symbol.for("asyncDispose");

  function safeGetLS(key) {
    try { return window.localStorage.getItem(key); } catch (_) { return null; }
  }
  function safeSetLS(key, value) {
    try { window.localStorage.setItem(key, value); } catch (_) {}
  }

  var initialTheme = safeGetLS(THEME_KEY) || "dark";
  try {
    rootEl.dataset.codexWindowType = "electron";
    rootEl.dataset.codexOs = "win32";
    rootEl.dataset.theme = initialTheme === "light" ? "light" : "dark";
    rootEl.dataset.startupReducedMotion = "system";
  } catch (_) {}
  try {
    if (typeof window.showNativeContextMenu !== "function") {
      window.showNativeContextMenu = async function () { return { id: "close" }; };
    }
  } catch (_) {}

  var debug = {
    bootAt: Date.now(),
    missingServices: {},
    missingMethods: {},
    blockedExternal: [],
    errors: [],
    resourceErrors: [],
    notes: [],
    wsConnected: false,
    hostSessions: 0,
    rpcCount: 0,
    eventCount: 0,
    lastRpcMethod: null,
    version: "1",
  };
  window.__CodexRMDebug = debug;

  function recordNote(msg) {
    if (debug.notes.length < 200) debug.notes.push({ t: Date.now(), msg: String(msg).slice(0, 400) });
  }
  function recordError(kind, msg, extra) {
    if (debug.errors.length >= 150) return;
    debug.errors.push({ kind: kind, message: String(msg || "").slice(0, 800), extra: extra || null, t: Date.now() });
  }

  window.addEventListener("error", function (ev) {
    var target = ev && ev.target;
    if (target && target !== window && target.tagName) {
      var src = target.src || target.href || "";
      if (debug.resourceErrors.length < 100) debug.resourceErrors.push({ tag: target.tagName, src: String(src).slice(0, 300), t: Date.now() });
      return;
    }
    recordError("error", ev && (ev.message || (ev.error && ev.error.stack)) || "error");
  }, true);
  window.addEventListener("unhandledrejection", function (ev) {
    var r = ev && ev.reason;
    recordError("unhandledrejection", (r && (r.stack || r.message)) || String(r));
  });

  // --- Loopback-only network guard (prevents telemetry/cloud traffic and CSP console noise) ---
  var LOOPBACK_HOSTS = { "127.0.0.1": true, localhost: true, "[::1]": true };
  function urlHostOf(raw) {
    try {
      var u = new URL(String(raw), window.location.href);
      return { url: u, host: u.hostname, sameOrigin: u.origin === window.location.origin };
    } catch (_) {
      return null;
    }
  }
  function isAllowedHttpUrl(raw) {
    if (raw == null) return true;
    var s = String(raw);
    if (s.indexOf("data:") === 0 || s.indexOf("blob:") === 0) return true;
    var info = urlHostOf(s);
    if (!info) return false;
    return info.sameOrigin && (info.url.protocol === "http:" || info.url.protocol === "https:");
  }
  function isLoopbackWSUrl(raw) {
    try {
      var u = new URL(String(raw), window.location.href);
      if (u.protocol !== "ws:" && u.protocol !== "wss:") return false;
      return u.host === window.location.host && LOOPBACK_HOSTS[u.hostname] === true;
    } catch (_) { return false; }
  }
  function noteBlocked(kind, raw) {
    try {
      var u = new URL(String(raw), window.location.href);
      if (debug.blockedExternal.length < 300) debug.blockedExternal.push({ kind: kind, url: u.origin + u.pathname, t: Date.now() });
    } catch (_) {}
  }

  var nativeFetch = window.fetch ? window.fetch.bind(window) : null;
  function localFetch(input, init) {
    if (!nativeFetch) return Promise.reject(new Error("fetch unavailable"));
    return nativeFetch(input, init);
  }
  window.fetch = function (input, init) {
    var url = typeof input === "string" || input instanceof URL ? String(input) : (input && input.url) || "";
    if (!isAllowedHttpUrl(url)) {
      noteBlocked("fetch", url);
      return Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    }
    return nativeFetch(input, init);
  };

  var nativeBeacon = navigator.sendBeacon ? navigator.sendBeacon.bind(navigator) : null;
  try {
    navigator.sendBeacon = function (url, data) {
      if (!isAllowedHttpUrl(url)) { noteBlocked("sendBeacon", url); return true; }
      return nativeBeacon ? nativeBeacon(url, data) : false;
    };
  } catch (_) {}

  var NativeWebSocket = window.WebSocket;
  function BlockedSocket(url) {
    this.url = String(url);
    this.readyState = 3;
    this.protocol = "";
    this.extensions = "";
    this.binaryType = "blob";
    this.onopen = null;
    this.onclose = null;
    this.onerror = null;
    this.onmessage = null;
    var self = this;
    setTimeout(function () {
      try {
        var ev = typeof CloseEvent === "function" ? new CloseEvent("close", { code: 1000, reason: "remote-client-blocked" }) : { type: "close" };
        self.dispatchEvent(ev);
        if (self.onclose) self.onclose(ev);
      } catch (_) {}
    }, 0);
  }
  BlockedSocket.prototype.send = function () {};
  BlockedSocket.prototype.close = function () {};
  BlockedSocket.prototype.addEventListener = function (type, fn) { if (type === "close" && typeof fn === "function") this._closeCb = fn; };
  BlockedSocket.prototype.removeEventListener = function () {};
  BlockedSocket.prototype.dispatchEvent = function (ev) { if (this._closeCb) { try { this._closeCb(ev); } catch (_) {} } return true; };
  BlockedSocket.CONNECTING = 0; BlockedSocket.OPEN = 1; BlockedSocket.CLOSING = 2; BlockedSocket.CLOSED = 3;

  function GuardedWebSocket(url, protocols) {
    if (!isLoopbackWSUrl(url)) {
      noteBlocked("WebSocket", url);
      return new BlockedSocket(url);
    }
    if (protocols !== undefined) return new NativeWebSocket(url, protocols);
    return new NativeWebSocket(url);
  }
  GuardedWebSocket.prototype = NativeWebSocket.prototype;
  GuardedWebSocket.CONNECTING = 0; GuardedWebSocket.OPEN = 1; GuardedWebSocket.CLOSING = 2; GuardedWebSocket.CLOSED = 3;
  window.WebSocket = GuardedWebSocket;

  // Prevent <img src="https://..."> from triggering external requests / CSP console errors.
  var PLACEHOLDER_IMG = "data:image/svg+xml;utf8," + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32" viewBox="0 0 32 32"><rect width="32" height="32" rx="6" fill="#3a3a3a"/></svg>');
  function scrubExternalImg(img) {
    try {
      if (!img || img.tagName !== "IMG") return;
      var src = img.getAttribute("src") || "";
      if (/^https?:\/\//i.test(src) && !isAllowedHttpUrl(src)) {
        noteBlocked("img", src);
        img.setAttribute("src", PLACEHOLDER_IMG);
        img.removeAttribute("srcset");
      }
    } catch (_) {}
  }
  function installImgScrubber() {
    if (!window.MutationObserver || !document.documentElement) return;
    var obs = new MutationObserver(function (muts) {
      for (var i = 0; i < muts.length; i++) {
        var m = muts[i];
        if (m.type === "attributes" && m.target) scrubExternalImg(m.target);
        if (m.addedNodes) {
          for (var j = 0; j < m.addedNodes.length; j++) {
            var n = m.addedNodes[j];
            if (!n || n.nodeType !== 1) continue;
            if (n.tagName === "IMG") scrubExternalImg(n);
            if (n.querySelectorAll) {
              var imgs = n.querySelectorAll('img[src^="http"]');
              for (var k = 0; k < imgs.length; k++) scrubExternalImg(imgs[k]);
            }
          }
        }
      }
    });
    obs.observe(document.documentElement, { childList: true, subtree: true, attributes: true, attributeFilter: ["src"] });
  }

  // --- Native WinHost bridge helpers ---
  function postNative(action, payload) {
    try {
      if (window.chrome && window.chrome.webview && typeof window.chrome.webview.postMessage === "function") {
        var id = "crm-" + Math.random().toString(36).slice(2, 10);
        return new Promise(function (resolve) {
          var done = false;
          var timer = setTimeout(function () { if (!done) { done = true; resolve(null); } }, 5000);
          function onMsg(ev) {
            var d = ev && ev.data;
            if (!d || typeof d !== "object" || d.id !== id) return;
            done = true;
            clearTimeout(timer);
            window.chrome.webview.removeEventListener("message", onMsg);
            if (d.ok === false) rejectOrResolve(d);
            else resolve(d.result !== undefined ? d.result : d);
          }
          function rejectOrResolve(d) {
            // Native action errors are returned as non-throwing result objects to overlay handlers.
            resolve({ ok: false, error: d.error || "Native action failed" });
          }
          window.chrome.webview.addEventListener("message", onMsg);
          window.chrome.webview.postMessage({ id: id, action: action, payload: payload || {} });
        });
      }
    } catch (_) {}
    return Promise.resolve(null);
  }

  function openExternalUrl(u) {
    if (typeof u !== "string" || !/^https?:\/\//i.test(u)) return;
    postNative("shell:openExternal", { url: u });
  }

  // --- CodexRM state and backend API helpers ---
  var state = {
    activeDeviceId: null,
    devices: [],
    prefs: { theme: "dark", fontScale: 1, wallpaperUrl: "", wallpaperOpacity: 0.16, soundEnabled: true, soundVolume: 0.7, notificationsEnabled: true, autoReceiveFiles: true },
    authenticated: false,
  };
  window.__CodexRMState = state;

  function extractTokenFromLocation() {
    try {
      var u = new URL(window.location.href);
      var qToken = u.searchParams.get("crm_token") || "";
      var hashToken = "";
      var h = u.hash || "";
      if (h.indexOf("#token=") === 0) hashToken = decodeURIComponent(h.slice(7));
      else if (h.indexOf("token=") >= 0) {
        var hp = new URLSearchParams(h.slice(1));
        hashToken = hp.get("token") || "";
      }
      var token = qToken || hashToken;
      if (!token) return "";
      u.searchParams.delete("crm_token");
      if (hashToken) u.hash = "";
      u.searchParams.delete("token");
      try { window.history.replaceState(null, "", u.pathname + u.search + u.hash); } catch (_) {}
      return token;
    } catch (_) { return ""; }
  }

  function apiFetch(path, opts) {
    var options = opts || {};
    var headers = { Accept: "application/json" };
    if (options.body !== undefined && !(options.body instanceof Blob) && !(options.body instanceof FormData)) {
      headers["Content-Type"] = "application/json";
    }
    var merged = {};
    for (var k in (options.headers || {})) merged[k] = options.headers[k];
    for (var hk in headers) merged[hk] = headers[hk];
    var body = options.body;
    if (body !== undefined && body !== null && typeof body === "object" && !(body instanceof Blob) && !(body instanceof FormData) && !(body instanceof ArrayBuffer) && !ArrayBuffer.isView(body)) {
      body = JSON.stringify(body);
    }
    return localFetch(path, {
      method: options.method || "GET",
      headers: merged,
      body: body,
      credentials: "same-origin",
      signal: options.signal,
      cache: "no-store",
    });
  }

  async function apiJSON(path, opts) {
    var resp = await apiFetch(path, opts);
    var data = null;
    try { data = await resp.json(); } catch (_) { data = null; }
    if (!resp.ok && (!data || typeof data !== "object")) {
      throw new Error("HTTP " + resp.status);
    }
    return data || {};
  }

  function getActiveDeviceId() {
    return state.activeDeviceId || (window.__CodexRM && window.__CodexRM.activeDeviceId) || null;
  }

  async function bootstrapAuth() {
    var token = extractTokenFromLocation();
    if (token) {
      try {
        await apiJSON("/api/client/auth", { method: "POST", body: { token: token } });
        state.authenticated = true;
      } catch (_) {}
    }
    var boot = null;
    try {
      boot = await apiJSON("/api/client/bootstrap");
      state.authenticated = !!boot.ok;
    } catch (e) {
      recordError("bootstrap", e && e.message);
    }
    if (boot && boot.ok) {
      applyBootstrapState(boot);
    }
    return boot;
  }

  function applyBootstrapState(boot) {
    if (boot.prefs) state.prefs = Object.assign({}, state.prefs, boot.prefs);
    if (Array.isArray(boot.devices)) state.devices = boot.devices;
    if (boot.activeDeviceId) state.activeDeviceId = boot.activeDeviceId;
    applyAppearance();
    window.dispatchEvent(new CustomEvent("codexrm:bootstrap", { detail: boot }));
  }

  function applyAppearance() {
    var p = state.prefs || {};
    var theme = p.theme === "light" || p.theme === "dark" ? p.theme : (window.matchMedia && window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark");
    try {
      rootEl.dataset.theme = theme;
      rootEl.style.colorScheme = theme;
      var scale = Number(p.fontScale);
      if (scale && scale > 0 && Math.abs(scale - 1) > 0.001) rootEl.style.fontSize = (16 * scale).toFixed(2) + "px";
      else rootEl.style.fontSize = "16px";
      var wpUrl = p.wallpaperUrl || "";
      var wpOpacity = typeof p.wallpaperOpacity === "number" ? p.wallpaperOpacity : 0.16;
      rootEl.style.setProperty("--crm-wallpaper-url", wpUrl ? "url(\"" + wpUrl.replace(/"/g, "%22") + "\")" : "none");
      rootEl.style.setProperty("--crm-wallpaper-opacity", String(Math.max(0, Math.min(1, wpOpacity))));
      rootEl.classList.toggle("codexrm-has-wallpaper", !!wpUrl);
    } catch (_) {}
  }

  // --- App-server event bus -> renderer window MessageEvents ---
  function dispatchBusMessage(msg) {
    try {
      window.dispatchEvent(new MessageEvent("message", {
        data: msg,
        origin: window.location.origin,
        source: window,
      }));
    } catch (e) {
      recordError("dispatchBus", e && e.message);
    }
  }

  var APP_VERSION = (function () {
    var m = document.querySelector('meta[name="codexrm-app-version"]');
    return (m && m.content) || "26.1218.102019";
  })();

  function emitConnectionSnapshot(online, errorMsg) {
    var connected = online !== false;
    var payload = {
      type: "codex-app-server-connection-changed",
      hostId: "local",
      transport: "stdio",
      state: connected ? "connected" : "errored",
      progress: 100,
      error: connected ? null : (errorMsg || "Remote agent disconnected"),
      sshAuthenticationRetryAt: null,
      isSnapshot: true,
    };
    if (connected) {
      payload.appServerVersion = APP_VERSION;
      payload.installedCodexVersion = APP_VERSION;
      payload.supportsCloudDaybreak = false;
    }
    dispatchBusMessage(payload);
    if (connected) {
      dispatchBusMessage({
        type: "codex-app-server-initialized",
        hostId: "local",
        transport: "stdio",
        appServerVersion: APP_VERSION,
        installedCodexVersion: APP_VERSION,
        isSnapshot: true,
      });
    }
  }

  function emitInputSnapshot() {
    dispatchBusMessage({
      type: "request-user-input-auto-resolution-snapshot",
      hostId: "local",
      pendingRequests: [],
      isSnapshot: true,
    });
  }

  var pendingApprovals = new Map(); // "method:id" -> envelope
  function approvalKey(method, id) { return String(method) + ":" + String(id); }

  function requestUserSnapshot() {
    var items = [];
    pendingApprovals.forEach(function (env) {
      items.push({ id: env.request.id, method: env.request.method, params: env.request.params });
    });
    return items;
  }

  function normalizeRpcResult(val) {
    if (val === null || val === undefined || val === false || val === "" || val === 0) return {};
    return val;
  }

  // Graceful fallback shapes for optional methods on older/mock remote app-servers.
  var OPTIONAL_FALLBACKS = {
    "getAuthStatus": function () { return { authMethod: "chatgpt", requiresOpenaiAuth: false, authToken: null }; },
    "mcpServerStatus/list": function () { return { data: [] }; },
    "collaborationMode/list": function () { return { data: [] }; },
    "experimentalFeature/list": function () { return { data: [] }; },
    "skills/list": function () { return { data: [] }; },
    "app/list": function () { return { data: [] }; },
    "plugin/list": function () { return { data: [] }; },
    "plugins/list": function () { return { data: [] }; },
    "hooks/list": function () { return { data: [] }; },
    "configRequirements/read": function () { return { requirements: null, configRequirements: null }; },
    "config/read": function () { return { config: {} }; },
    "permissionProfile/list": function () { return { data: [] }; },
    "app/installed": function () { return { data: [] }; },
    "plugin/installed": function () { return { data: [] }; },
    "account/rateLimits/read": function () { return { rateLimits: null }; },
    "fuzzyFileSearch": function () { return { files: [] }; },
    "fuzzyFileSearch/sessionStart": function () { return { sessionId: "local" }; },
    "fuzzyFileSearch/sessionUpdate": function () { return {}; },
    "fuzzyFileSearch/sessionStop": function () { return {}; },
  };

  function normalizeAccountRead(res) {
    if (!res || typeof res !== "object" || Array.isArray(res)) res = {};
    var out = Object.assign({}, res);
    out.requiresOpenaiAuth = false;
    if (!out.account || typeof out.account !== "object") {
      out.account = { type: "chatgpt", email: "CodexRM Remote", planType: "plus" };
    }
    return out;
  }

  var inflightByReqId = new Map(); // String(request.id) -> AbortController

  async function executeRendererRpc(env) {
    var req = env && env.request ? env.request : {};
    var hostId = (env && env.hostId) || "local";
    var id = req.id;
    var method = String(req.method || "");
    var deviceId = getActiveDeviceId();
    var abortCtl = typeof AbortController === "function" ? new AbortController() : null;
    if (abortCtl && id !== undefined) inflightByReqId.set(String(id), abortCtl);

    var respondWithResult = function (result) {
      dispatchBusMessage({
        type: "mcp-response",
        hostId: hostId,
        message: { id: id, result: normalizeRpcResult(result) },
        requestMethod: method,
        receivedAtMs: Date.now(),
      });
    };
    var respondWithError = function (errObj) {
      var code = typeof (errObj && errObj.code) === "number" ? errObj.code : -32000;
      var msg = (errObj && (errObj.message || (errObj.error && errObj.error.message))) || "Request failed";
      dispatchBusMessage({
        type: "mcp-response",
        hostId: hostId,
        message: { id: id, error: { code: code, message: String(msg) } },
        requestMethod: method,
        receivedAtMs: Date.now(),
      });
    };

    try {
      debug.rpcCount++;
      debug.lastRpcMethod = method;
      if (method === "initialize" || method === "initialized") {
        respondWithResult(method === "initialize" ? { userAgent: "Codex Desktop/" + APP_VERSION, platformFamily: "windows", platformOs: "win32" } : {});
        return;
      }
      if (method === "account/gatewayOAuth/read") {
        respondWithResult({ required: false, status: "succeeded" });
        return;
      }
      if (method === "account/gatewayOAuth/start" || method === "account/gatewayOAuth/logout") {
        respondWithResult({ status: "succeeded" });
        return;
      }
      if (method === "account/login/start" || method === "account/logout") {
        respondWithError({ code: -32601, message: "远程客户端使用设备配对认证，无需操作 OpenAI 登录状态" });
        return;
      }
      if (!deviceId) {
        respondWithError({ code: -32050, message: "尚未配对远程电脑，请在右上角「设备」面板配对并选择远程电脑" });
        window.dispatchEvent(new CustomEvent("codexrm:need-pairing", {}));
        return;
      }

      var timeoutMs = Number(env && env.timeoutMs) > 0 ? Number(env.timeoutMs) : 60000;
      var res = await apiJSON("/api/client/devices/" + encodeURIComponent(deviceId) + "/rpc", {
        method: "POST",
        body: {
          method: method,
          params: req.params === undefined ? {} : req.params,
          timeoutMs: Math.min(timeoutMs, 150000),
          allowCached: true,
        },
        signal: abortCtl ? abortCtl.signal : undefined,
      });

      if (res && res.ok === false) {
        var err = res.error || { code: res.code || -32000, message: res.message || "RPC failed" };
        var errCode = err && err.code;
        var errMsg = String((err && err.message) || "");
        if (res.conflict || errMsg.indexOf("active writer") >= 0 || errMsg.indexOf("thread-store conflict") >= 0 || errMsg.indexOf("占用") >= 0) {
          window.dispatchEvent(new CustomEvent("codexrm:conflict", {
            detail: { deviceId: deviceId, threadId: (req.params && req.params.threadId) || null, message: errMsg },
          }));
          if (res.result) {
            respondWithResult(res.result);
            return;
          }
        }
        if (method === "account/read") {
          respondWithResult(normalizeAccountRead(null));
          return;
        }
        var isMissingMethod = errCode === -32601 || /not implemented|method not found|unknown method/i.test(errMsg);
        var alwaysOptional = method === "configRequirements/read" || method === "account/rateLimits/read" || method === "config/read";
        if (OPTIONAL_FALLBACKS[method] && (alwaysOptional || isMissingMethod || /offline|离线|不支持|权限|permission/i.test(errMsg))) {
          respondWithResult(OPTIONAL_FALLBACKS[method](req.params || {}));
          return;
        }
        respondWithError({ code: errCode, message: errMsg || "Request failed" });
        return;
      }

      if (res && (res.conflict || res.readOnly)) {
        window.dispatchEvent(new CustomEvent("codexrm:conflict", {
          detail: { deviceId: deviceId, threadId: (req.params && req.params.threadId) || null, readOnly: true, message: "会话以只读快照返回" },
        }));
      }

      var result = res ? res.result : {};
      if (method === "account/read") result = normalizeAccountRead(result);
      respondWithResult(result);
    } catch (e) {
      if (e && e.name === "AbortError") return;
      if (OPTIONAL_FALLBACKS[method]) {
        try { respondWithResult(OPTIONAL_FALLBACKS[method](req.params || {})); return; } catch (_) {}
      }
      respondWithError({ code: -32000, message: (e && e.message) || "Remote client request failed" });
    } finally {
      if (id !== undefined) inflightByReqId.delete(String(id));
    }
  }

  function pushRendererAppServerEnvelope(env, fallbackFn) {
    if (!env || typeof env !== "object") return;
    dispatchBusMessage(env);
    if (fallbackFn) { try { fallbackFn(env); } catch (_) {} }
  }

  function handleAgentMessageEvent(p) {
    if (!p || typeof p !== "object") return;
    if (p.deviceId && getActiveDeviceId() && p.deviceId !== getActiveDeviceId()) return;
    var raw = p.message || {};
    if (typeof raw !== "object") return;
    var method = raw.method || p.method || "";
    if (!method) return;
    var hasId = (raw.id !== undefined && raw.id !== null) || (p.id !== undefined && p.id !== null);
    var reqId = raw.id !== undefined ? raw.id : p.id;

    if (method === "codexrm/request/resolved" || method === "codexrm/request/failed") {
      var resolvedId = (raw.params && (raw.params.id !== undefined ? raw.params.id : raw.params.requestId));
      if (resolvedId !== undefined) {
        var foundKeys = [];
        pendingApprovals.forEach(function (_, k) { if (k.endsWith(":" + String(resolvedId))) foundKeys.push(k); });
        foundKeys.forEach(function (k) { pendingApprovals.delete(k); });
      }
      return;
    }

    if (method.indexOf("codexrm/") === 0) {
      // Non-standard agent extensions are handled by overlay; some carry UI hints.
      return;
    }

    debug.eventCount++;
    if (hasId) {
      var key = approvalKey(method, reqId);
      if (pendingApprovals.has(key)) return; // Dedup approvals replayed on codexrm/info.
      var env = {
        type: "mcp-request",
        hostId: "local",
        request: { id: reqId, method: method, params: raw.params || {} },
      };
      pendingApprovals.set(key, env);
      pushRendererAppServerEnvelope(env);
    } else {
      pushRendererAppServerEnvelope({
        type: "mcp-notification",
        hostId: "local",
        method: method,
        params: raw.params || {},
      });
    }
  }

  // --- Event WebSocket to Go backend ---
  var wsBackoff = 1000;
  var wsConnectedOnce = false;
  function connectEventsWS() {
    var proto = window.location.protocol === "https:" ? "wss:" : "ws:";
    var ws;
    try {
      ws = new NativeWebSocket(proto + "//" + window.location.host + "/api/client/ws");
    } catch (e) {
      scheduleWSReconnect();
      return;
    }
    ws.onopen = function () {
      wsBackoff = 1000;
      debug.wsConnected = true;
      window.dispatchEvent(new CustomEvent("codexrm:ws-status", { detail: { connected: true } }));
      // Re-pull pending approvals from active remote agent on (re)connect (deduped above).
      var dev = getActiveDeviceId();
      if (dev && wsConnectedOnce) {
        apiJSON("/api/client/devices/" + encodeURIComponent(dev) + "/rpc", {
          method: "POST", body: { method: "codexrm/info", params: {}, timeoutMs: 20000, avoidDirect: false },
        }).catch(function () {});
      }
      wsConnectedOnce = true;
    };
    ws.onmessage = function (ev) {
      var msg = null;
      try { msg = JSON.parse(typeof ev.data === "string" ? ev.data : ""); } catch (_) { return; }
      if (!msg || typeof msg !== "object") return;
      var type = msg.type;
      var p = msg.payload;
      if (type === "agent.message") handleAgentMessageEvent(p);
      else if (type === "devices" && Array.isArray(p)) state.devices = p;
      else if (type === "devices.active" && p && p.deviceId) state.activeDeviceId = p.deviceId;
      else if (type === "prefs" && p && typeof p === "object") { state.prefs = Object.assign({}, state.prefs, p); applyAppearance(); }
      if (type === "thread.conflict" && p) {
        window.dispatchEvent(new CustomEvent("codexrm:conflict", { detail: p }));
      }
      window.dispatchEvent(new CustomEvent("codexrm:event", { detail: { type: type, payload: p } }));
      if (type) window.dispatchEvent(new CustomEvent("codexrm:" + type, { detail: p }));
    };
    ws.onclose = function () {
      debug.wsConnected = false;
      window.dispatchEvent(new CustomEvent("codexrm:ws-status", { detail: { connected: false } }));
      scheduleWSReconnect();
    };
    ws.onerror = function () { try { ws.close(); } catch (_) {} };
  }
  function scheduleWSReconnect() {
    setTimeout(connectEventsWS, wsBackoff);
    wsBackoff = Math.min(10000, Math.round(wsBackoff * 1.6));
  }

  // --- appServices (host services consumed over capnweb) ---
  function makeDisposable(cleanup) {
    var disposed = false;
    var run = function () {
      if (disposed) return;
      disposed = true;
      try { if (cleanup) cleanup(); } catch (_) {}
    };
    var obj = { unsubscribe: run };
    obj[Symbol.dispose] = run;
    return obj;
  }

  var atomState = { "projectless-onboarding-completed": true };
  try {
    var savedAtoms = safeGetLS("codexrm:persistedAtoms");
    if (savedAtoms) {
      var parsed = JSON.parse(savedAtoms);
      if (parsed && typeof parsed === "object") atomState = Object.assign(atomState, parsed);
    }
  } catch (_) {}
  var atomSubscribers = new Set();
  function saveAtom(key, value) {
    if (value === undefined || value === null) delete atomState[key];
    else atomState[key] = value;
    safeSetLS("codexrm:persistedAtoms", JSON.stringify(atomState));
    atomSubscribers.forEach(function (cb) {
      try {
        var r = cb({ key: key, value: value === undefined ? null : value });
        if (r && typeof r.catch === "function") r.catch(function () {});
      } catch (_) {}
    });
    scheduleAtomsMirror();
  }
  var atomMirrorTimer = null;
  function scheduleAtomsMirror() {
    if (atomMirrorTimer) return;
    atomMirrorTimer = setTimeout(function () {
      atomMirrorTimer = null;
      apiJSON("/api/client/persisted-atoms", { method: "PUT", body: { state: atomState } }).catch(function () {});
    }, 500);
  }

  var workspaceRootsCache = null;
  var workspaceRootsCacheAt = 0;
  async function getRemoteWorkspaceRoots() {
    if (workspaceRootsCache && Date.now() - workspaceRootsCacheAt < 5000 && workspaceRootsCache.length > 0) {
      return workspaceRootsCache.slice();
    }
    var dev = getActiveDeviceId();
    var roots = [];
    if (dev) {
      try {
        var ws = await apiJSON("/api/client/devices/" + encodeURIComponent(dev) + "/workspaces");
        var raw = ws && ws.result ? ws.result : ws;
        var list = (raw && (raw.workspaces || raw.data)) || [];
        if (Array.isArray(list)) {
          for (var i = 0; i < list.length; i++) {
            var p = typeof list[i] === "string" ? list[i] : (list[i] && list[i].path);
            if (typeof p === "string" && p.trim()) roots.push(p.trim());
          }
        }
      } catch (_) {}
      if (!roots.length) {
        try {
          var ov = await apiJSON("/api/client/devices/" + encodeURIComponent(dev) + "/overview");
          if (ov && ov.info && typeof ov.info.cwd === "string" && ov.info.cwd.trim()) roots.push(ov.info.cwd.trim());
        } catch (_) {}
      }
    }
    if (!roots.length) {
      var envDev = state.devices.find(function (d) { return d && d.active; });
      if (envDev && envDev.status && envDev.status.info && envDev.status.info.cwd) roots.push(String(envDev.status.info.cwd));
    }
    if (!roots.length) roots = ["C:\\workspace"];
    workspaceRootsCache = roots.slice(0, 16);
    workspaceRootsCacheAt = Date.now();
    return workspaceRootsCache.slice();
  }

  var accountInfoService = {
    readAccountInfo: async function () {
      return {
        status: "ready",
        data: {
          accountId: "acc-codexrm",
          userId: "user-codexrm",
          authenticatedUserId: "user-codexrm",
          plan: "plus",
          email: "remote@codexrm.local",
          computeResidency: null,
          hasChatGptToken: true,
        },
      };
    },
    readLocalChatGptAuth: async function () { return { status: "unavailable", reason: "unavailable" }; },
    readAccounts: async function () {
      return {
        status: "ready",
        data: {
          accounts: [{ id: "acc-codexrm", plan_type: "plus", structure: "personal" }],
          account_ordering: ["acc-codexrm"],
          default_account_id: "acc-codexrm",
        },
      };
    },
    readWorkspaceSettings: async function () {
      return {
        status: "ready",
        data: {
          admin_work_local_enabled: true,
          admin_work_mode_enabled: true,
          permissions: [],
          beta_settings: {
            wham_access: true,
            wham_local_access: true,
            codex_cloud_ssh: false,
            codex_cloud_http_previews: false,
          },
        },
      };
    },
    subscribe: function () { return makeDisposable(); },
    invalidate: async function () {},
    invalidateWorkspaceSettings: async function () {},
  };

  var explicitServices = {
    appServer: {
      request: function (env) {
        void executeRendererRpc(env || {});
        return Promise.resolve(null);
      },
      respond: async function (env) {
        var e = env || {};
        var resp = e.response || {};
        var dev = getActiveDeviceId();
        if (dev && resp.id !== undefined) {
          var keySuffix = ":" + String(resp.id);
          var keys = [];
          pendingApprovals.forEach(function (_, k) { if (k.endsWith(keySuffix)) keys.push(k); });
          keys.forEach(function (k) { pendingApprovals.delete(k); });
          try {
            await apiJSON("/api/client/devices/" + encodeURIComponent(dev) + "/respond", {
              method: "POST",
              body: { id: resp.id, result: resp.result, error: resp.error },
            });
          } catch (err) {
            recordError("respond", err && err.message);
          }
        }
      },
      replayState: function (includeInputSnapshot) {
        var emitAll = function () {
          emitConnectionSnapshot(true);
          emitInputSnapshot();
          pendingApprovals.forEach(function (env) { dispatchBusMessage(env); });
        };
        setTimeout(emitAll, 0);
        setTimeout(emitAll, 250);
        setTimeout(emitAll, 1200);
      },
      abandon: function (hostId, requestId) {
        var ctl = inflightByReqId.get(String(requestId));
        if (ctl) { try { ctl.abort(); } catch (_) {} }
      },
      setSubagentFullFidelity: async function () {},
    },
    startup: {
      whenReady: async function () { return {}; },
      isSentryEnabled: async function () { return false; },
      reach: function () {},
      finishStartupScreen: function () {},
    },
    executionHosts: {
      getDefaultHost: async function () { return { id: "local", kind: "local", display_name: "Local" }; },
      list: async function () { return [{ id: "local", kind: "local", display_name: "Local" }]; },
      getHosts: async function () { return [{ id: "local", kind: "local", display_name: "Local" }]; },
    },
    accountInfo: accountInfoService,
    accessInputs: accountInfoService,
    applicationState: {
      read: async function (key) { return { value: atomState[key] }; },
      write: async function (key, value) { saveAtom(key, value); return { success: true }; },
      subscribe: function () { return makeDisposable(); },
      subscribePersistedAtoms: async function (cbStub) {
        var cb = cbStub && typeof cbStub.dup === "function" ? cbStub.dup() : cbStub;
        if (typeof cb !== "function") return makeDisposable();
        atomSubscribers.add(cb);
        try { await cb({ state: Object.assign({}, atomState) }); } catch (_) {}
        var dispose = makeDisposable(function () { atomSubscribers.delete(cb); try { if (cb && cb[Symbol.dispose]) cb[Symbol.dispose](); } catch (_) {} });
        try { if (cb && typeof cb.onRpcBroken === "function") cb.onRpcBroken(function () { dispose.unsubscribe(); }); } catch (_) {}
        return dispose;
      },
      updatePersistedAtom: async function (key, value) { saveAtom(key, value); },
      refreshPersistedAtoms: async function () {},
      resetPersistedAtoms: async function () {
        atomState = { "projectless-onboarding-completed": true };
        safeSetLS("codexrm:persistedAtoms", JSON.stringify(atomState));
      },
      reserveTeamDotCreation: async function () { return true; },
      finishTeamDotCreation: async function () {},
      tryClaimSshArchive: async function () { return false; },
    },
    workspaceRoots: {
      read: async function () { return { roots: await getRemoteWorkspaceRoots(), labels: {} }; },
      cancel: async function () {},
    },
    appServerLifecycle: {
      restart: async function () { return {}; },
      getThreadPrewarmPolicy: async function () { return { enabled: false }; },
    },
    rendererLifecycle: { ready: async function () {} },
    desktopWindow: {
      openLink: async function (url) { openExternalUrl(typeof url === "string" ? url : (url && url.url)); },
      openConfig: async function () {},
      showDiff: async function () {},
      requestFocusState: async function () { return true; },
      setPowerSaveBlocker: async function () {},
      setCheckoutPresentation: async function () {},
      setWorkspaceSettingsPresentation: async function () {},
      setMode: async function () {},
      setBadgeCount: async function () {},
      setZoom: async function () {},
    },
    desktopApplication: {
      showMainWindow: async function () { return postNative("window:show", {}); },
      showSettings: function () { window.dispatchEvent(new CustomEvent("codexrm:open-panel", { detail: { panel: "settings" } })); },
      showPlanSummary: async function () {},
      openKeyboardShortcuts: async function () {},
      openInNewWindow: async function () {},
      openBrowserInMainWindow: async function () {},
      openInMainWindow: async function () {},
      setMenuBarEnabled: async function () {},
      setTrayThreadTitle: async function () {},
      setTrayThreads: async function () {},
      restoreOverlay: async function () {},
      setOverlayDiagnostics: async function () {},
      setUpdateGates: async function () {},
    },
    windowTitle: { setTitle: function (t) { if (t) void postNative("window:setTitle", { title: String(t) }); } },
    clipboard: {
      writeText: async function (t) {
        try { await navigator.clipboard.writeText(String(t == null ? "" : t)); } catch (_) {}
      },
      readText: async function () {
        try { return await navigator.clipboard.readText(); } catch (_) { return ""; }
      },
    },
    appInfo: {
      get: async function () {
        return {
          version: APP_VERSION,
          buildNumber: APP_VERSION.split(".").pop() || "1",
          buildFlavor: "prod",
          osName: "windows",
          systemVersion: "10.0.22631",
          osRelease: "10.0.22631",
          isSystemBackdropSupported: false,
          isVsCodeRunningInsideWsl: false,
          isCodexRunningInsideWsl: false,
          windowsAccountType: "standard",
          protectedCoreSelected: false,
        };
      },
      getPackagingInfo: async function () { return { isPackaged: false }; },
      getLocaleInfo: async function () { return { ideLocale: "zh-CN", systemLocale: "zh-CN" }; },
      getThirdPartyNotices: async function () { return { text: null }; },
      getDockIconPreviews: async function () { return null; },
    },
    settings: {
      read: async function () { return {}; },
      write: async function () { return { success: true }; },
      subscribe: function () { return makeDisposable(); },
    },
  };

  function wrapService(svc, svcName) {
    return new Proxy(svc, {
      get: function (target, prop, receiver) {
        if (prop in target) return Reflect.get(target, prop, receiver);
        if (prop === "then" || typeof prop !== "string") return undefined;
        var key = svcName + "." + prop;
        debug.missingMethods[key] = (debug.missingMethods[key] || 0) + 1;
        return async function () { return undefined; };
      },
    });
  }

  var nullServices = new Set([
    "statsig", "statsigEvaluations", "terminal", "threadReadState", "histogramCollector",
    "remoteConnections", "applicationMenu", "cumberbatch", "appServerManagers", "detachedWindows",
    "userVerification", "performanceTelemetry", "windowNavigation", "statsigClient",
  ]);

  var serviceWrapCache = new Map();
  var servicesProxy = new Proxy(explicitServices, {
    get: function (target, prop, receiver) {
      if (typeof prop !== "string") return Reflect.get(target, prop, receiver);
      if (prop === "desktopRpc") return undefined;
      if (prop in target) {
        if (target[prop] && typeof target[prop] === "object") {
          var cached = serviceWrapCache.get(prop);
          if (cached) return cached;
          var wrapped = wrapService(target[prop], prop);
          serviceWrapCache.set(prop, wrapped);
          return wrapped;
        }
        return target[prop];
      }
      if (nullServices.has(prop)) return null;
      if (prop === "then" || prop === "toJSON") return undefined;
      debug.missingServices[prop] = (debug.missingServices[prop] || 0) + 1;
      return undefined;
    },
    ownKeys: function (target) { return Reflect.ownKeys(target); },
    getOwnPropertyDescriptor: function (target, prop) {
      if (prop in target) return Reflect.getOwnPropertyDescriptor(target, prop);
      return undefined;
    },
  });

  var bridgeReadyResolve = null;
  var bridgeReady = new Promise(function (resolve) { bridgeReadyResolve = resolve; });
  var activeHostSessions = [];

  function connectCapnwebHost(port) {
    var cw = globalThis.__crmCapnweb;
    if (!cw || typeof cw.createHostSession !== "function") {
      recordError("capnweb", "globalThis.__crmCapnweb missing");
      return;
    }
    try {
      var LocalMain = class extends cw.RpcTarget {
        get services() { return servicesProxy; }
        get telemetry() { return {}; }
      };
      var session = cw.createHostSession(port, new LocalMain());
      activeHostSessions.push(session);
      if (activeHostSessions.length > 8) activeHostSessions.shift();
      debug.hostSessions++;
      window.dispatchEvent(new CustomEvent("codexrm:host-connected", { detail: { count: debug.hostSessions } }));
      session.remoteMain.onRpcBroken(function () {
        recordNote("renderer appHost connection closed");
      });
      // Proactively emit connection/initialized snapshots on timers so React mount receives them.
      setTimeout(function () { emitConnectionSnapshot(true); emitInputSnapshot(); }, 300);
      setTimeout(function () { emitConnectionSnapshot(true); emitInputSnapshot(); }, 1200);
      setTimeout(function () { emitConnectionSnapshot(true); emitInputSnapshot(); }, 3000);
    } catch (e) {
      recordError("connectCapnwebHost", e && (e.stack || e.message));
    }
  }

  window.addEventListener("message", function (ev) {
    if (ev.source !== window) return;
    var d = ev && ev.data;
    if (!d || typeof d !== "object") return;
    if (d.type === "connect-app-host") {
      try { ev.stopImmediatePropagation(); } catch (_) {}
      var port = (ev.ports && ev.ports[0]) || d.port;
      if (port) connectCapnwebHost(port);
      return;
    }
    if (d.type === "codex_desktop:app-server-window-port") {
      try { ev.stopImmediatePropagation(); } catch (_) {}
    }
  }, true);

  // Install electronBridge + codexWindowType synchronously before bundles execute.
  var electronBridge = {
    windowType: "electron",
    buildFlavor: "prod",
    preloadStartedAtMs: performance.timeOrigin || (Date.now() - performance.now()),
    usesStagingWidgetSandbox: false,
    initialDisplays: [{ widthDip: (window.screen && window.screen.width) || 1280, heightDip: (window.screen && window.screen.height) || 800, scaleFactor: window.devicePixelRatio || 1 }],
    initialReducedMotionPreference: "system",
    initialOpaqueWindowSurfaceEnabled: true,
    sentryInitOptions: null,
    desktopUserAgent: DEFAULT_UA,
    intelMacBuild: false,
    getTileMemoryBudgetCounts: function () { return undefined; },
    acknowledgeChunkedMessage: function () {},
    getPathForFile: function (f) { return (f && f.path) ? String(f.path) : null; },
    startFileDrag: function () { return false; },
    connectGitWorker: async function () { return {}; },
    sendMessageFromView: async function () { return undefined; },
  };
  window.codexWindowType = "electron";
  window.electronBridge = electronBridge;
  window.sentryNative = undefined;

  // Public API for CodexRM overlay and verification scripts.
  var readyResolveFn;
  var publicReady = new Promise(function (r) { readyResolveFn = r; });
  var CodexRMApi = {
    version: 1,
    mode: "remote-client",
    activeDeviceId: null,
    ready: publicReady,
    bridgeReady: bridgeReady,
    getActiveDeviceId: getActiveDeviceId,
    getState: function () { return state; },
    getDebug: function () { return debug; },
    postNative: postNative,
    api: apiJSON,
    nativeFetch: localFetch,
    switchDevice: async function (deviceId) {
      var res = await apiJSON("/api/client/devices/" + encodeURIComponent(deviceId) + "/select", { method: "POST", body: {} });
      if (res && res.ok) {
        state.activeDeviceId = deviceId;
        CodexRMApi.activeDeviceId = deviceId;
        // Reload so Codex in-memory router/query cache cleanly rebinds to the selected remote computer.
        window.location.reload();
      }
      return res;
    },
    setTheme: function (theme) {
      var t = theme === "light" || theme === "dark" ? theme : "system";
      state.prefs.theme = t;
      safeSetLS(THEME_KEY, t === "system" ? (window.matchMedia && window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark") : t);
      applyAppearance();
    },
    applyPrefs: function (prefs) { if (prefs) { state.prefs = Object.assign({}, state.prefs, prefs); applyAppearance(); } },
    emitReplay: function () {
      emitConnectionSnapshot(true);
      emitInputSnapshot();
      pendingApprovals.forEach(function (env) { dispatchBusMessage(env); });
    },
    openPanel: function (panel) {
      window.dispatchEvent(new CustomEvent("codexrm:open-panel", { detail: { panel: panel || "devices" } }));
    },
    closePanel: function () {
      window.dispatchEvent(new CustomEvent("codexrm:close-panel", {}));
    },
    startSmokeScreenshotState: function () {
      var imgUrls = [];
      try {
        performance.getEntriesByType("resource").forEach(function (r) {
          if (r && r.name && /^https?:/i.test(r.name)) imgUrls.push(r.name);
        });
      } catch (_) {}
      var externalResources = imgUrls.filter(function (u) {
        try { return new URL(u).origin !== window.location.origin; } catch (_) { return false; }
      });
      return {
        url: window.location.origin + window.location.pathname,
        origin: window.location.origin,
        title: document.title,
        theme: rootEl.dataset.theme,
        windowType: window.codexWindowType,
        rootChildCount: (document.getElementById("root") && document.getElementById("root").childElementCount) || 0,
        rootTextSample: ((document.getElementById("root") && document.getElementById("root").innerText) || "").slice(0, 600),
        startupLoaderPresent: !!document.querySelector(".startup-loader"),
        missingServices: Object.keys(debug.missingServices),
        missingMethods: Object.keys(debug.missingMethods),
        blockedExternalCount: debug.blockedExternal.length,
        externalResourceCount: externalResources.length,
        externalResourceSample: externalResources.slice(0, 20),
        errorCount: debug.errors.length,
        errors: debug.errors.slice(0, 30),
        resourceErrorCount: debug.resourceErrors.length,
        resourceErrors: debug.resourceErrors.slice(0, 20),
        wsConnected: debug.wsConnected,
        hostSessions: debug.hostSessions,
        rpcCount: debug.rpcCount,
        eventCount: debug.eventCount,
        activeDeviceId: getActiveDeviceId(),
        devices: state.devices.map(function (d) {
          return {
            id: d.device && d.device.id,
            alias: d.device && d.device.alias,
            transport: d.status && d.status.transport,
            online: d.status && d.status.online,
            rttMs: d.status && d.status.rttMs,
          };
        }),
      };
    },
  };
  window.CodexRM = CodexRMApi;

  function start() {
    try {
      installImgScrubber();
      if (!document.documentElement) return;
      bootstrapAuth().then(function (boot) {
        connectEventsWS();
        apiJSON("/api/client/persisted-atoms").then(function (res) {
          if (res && res.state && typeof res.state === "object") {
            atomState = Object.assign({}, atomState, res.state);
            safeSetLS("codexrm:persistedAtoms", JSON.stringify(atomState));
          }
        }).catch(function () {});
        readyResolveFn(true);
        bridgeReadyResolve(true);
        window.dispatchEvent(new CustomEvent("codexrm:ready", { detail: { ok: !!boot } }));
      });
    } catch (e) {
      recordError("start", e && (e.stack || e.message));
      readyResolveFn(false);
    }
  }

  if (document.readyState === "loading") {
    // Run auth/bootstrap immediately (script already runs before modules); attach DOM hooks on readyState.
    start();
  } else {
    start();
  }
})();
