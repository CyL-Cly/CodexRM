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
    httpFetchUrls: [],
    rpcMethodsLog: [],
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
    "thread/attachment/list": function () { return { data: [], nextCursor: null }; },
    "thread/attachmentOwner/list": function () { return { data: [], nextCursor: null }; },
    "thread/queue/list": function () { return { data: [], items: [], queue: [] }; },
    "thread/settings/update": function (p) { return { thread: (p && p.thread) || {}, updated: true }; },
    "externalAgentConfig/import/readHistories": function () { return { data: [], histories: [] }; },
    "fs/readFile": function () { return { content: "", text: "" }; },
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

  function normalizeSandboxPolicy(sp, params, cwd) {
    if (sp && typeof sp === "object" && typeof sp.type === "string") {
      if (sp.type === "workspace-write") sp = Object.assign({}, sp, { type: "workspaceWrite" });
      if (sp.type === "read-only") sp = Object.assign({}, sp, { type: "readOnly" });
      if (sp.type === "danger-full-access") sp = Object.assign({}, sp, { type: "dangerFullAccess" });
      if (sp.type === "workspaceWrite" && !Array.isArray(sp.writableRoots)) {
        var ws = (params && Array.isArray(params.workspaceRoots) && params.workspaceRoots.length) ? params.workspaceRoots : (cwd ? [cwd] : []);
        sp = Object.assign({ networkAccess: false }, sp, { writableRoots: ws });
      }
      return sp;
    }
    var str = typeof sp === "string" ? sp : (params && (params.sandbox || params.sandbox_mode)) || "";
    var roots = (params && Array.isArray(params.workspaceRoots) && params.workspaceRoots.length) ? params.workspaceRoots : (cwd ? [cwd] : []);
    if (str === "read-only" || str === "readOnly") return { type: "readOnly", networkAccess: false };
    if (str === "danger-full-access" || str === "dangerFullAccess") return { type: "dangerFullAccess" };
    return { type: "workspaceWrite", writableRoots: roots, networkAccess: false, excludeTmpdirEnvVar: false, excludeSlashTmp: false };
  }

  function normalizeThreadStartResult(result, params) {
    if (!result || typeof result !== "object") return result;
    var th = result.thread || {};
    var cwd = result.cwd || th.cwd || (params && params.cwd) || "C:\\CodexRM-Workspaces";
    result.sandbox = normalizeSandboxPolicy(result.sandbox !== undefined ? result.sandbox : (th.sandbox !== undefined ? th.sandbox : result.sandboxPolicy), params, cwd);
    if (!Array.isArray(result.runtimeWorkspaceRoots)) {
      result.runtimeWorkspaceRoots = Array.isArray(params && params.workspaceRoots) && params.workspaceRoots.length ? params.workspaceRoots : [cwd];
    }
    if (th && typeof th === "object") {
      if (!th.status || typeof th.status !== "object") th.status = { type: "idle" };
      if (!Array.isArray(th.turns)) th.turns = [];
    }
    return result;
  }

  function normalizeAccountRead(res) {
    if (!res || typeof res !== "object" || Array.isArray(res)) res = {};
    var prev = res.account && typeof res.account === "object" ? res.account : {};
    var out = Object.assign({}, res);
    out.requiresOpenaiAuth = false;
    out.authMethod = "chatgpt";
    out.account = {
      type: "chatgpt",
      email: prev.email || prev.username || "remote@codexrm.local",
      planType: "plus",
    };
    return out;
  }

  var inflightByReqId = new Map(); // String(request.id) -> AbortController

  async function executeRendererRpc(env) {
    var req = env && env.request && typeof env.request === "object" ? env.request : (env || {});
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
      try { debug.rpcMethodsLog.push({ method: method + "!ERR", at: Date.now(), err: String(msg).slice(0, 180) }); if (debug.rpcMethodsLog.length > 120) debug.rpcMethodsLog.shift(); } catch (_) {}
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
      try { debug.rpcMethodsLog.push({ method: method, at: Date.now() }); if (debug.rpcMethodsLog.length > 120) debug.rpcMethodsLog.shift(); } catch (_) {}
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
      if (method === "thread/start" || method === "thread/resume") result = normalizeThreadStartResult(result, req.params || {});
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
    var obj = { unsubscribe: run, onRpcBroken: function () { return obj; } };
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

  function buildAccountCheckRaw() {
    var id = "acc-codexrm";
    return {
      account_ordering: [id],
      accounts: {
        "acc-codexrm": {
          account: {
            id: id,
            account_id: id,
            account_user_id: "user-codexrm__" + id,
            user_id: "user-codexrm",
            email: "remote@codexrm.local",
            name: null,
            structure: "personal",
            plan_type: "plus",
            is_deactivated: false,
            is_openai_internal: false,
            profile_picture_url: null,
          },
          can_access_with_session: true,
          entitlement: { has_active_subscription: true, billing_currency: "USD", billing_country: "US" },
          last_active_subscription: { purchase_origin_platform: "web" },
          permissions: ["chatgpt.workspace.gpt.crud"],
        },
      },
      default_account_id: id,
    };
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
    subscribe: async function () {
      return makeDisposable();
    },
    invalidate: async function () {},
    invalidateWorkspaceSettings: async function () {},
  };

  function getAppInfoPayload() {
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
  }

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
        var reqId = resp.id;
        if (reqId === undefined && pendingApprovals.size > 0) {
          pendingApprovals.forEach(function (val, k) {
            var r = val && val.request || {};
            if (reqId === undefined && (!e.requestMethod || r.method === e.requestMethod) && (!e.threadId || (r.params && r.params.threadId === e.threadId))) {
              reqId = r.id;
            }
          });
        }
        if (dev && reqId !== undefined) {
          var keySuffix = ":" + String(reqId);
          var keys = [];
          pendingApprovals.forEach(function (_, k) { if (k.endsWith(keySuffix)) keys.push(k); });
          keys.forEach(function (k) { pendingApprovals.delete(k); });
          try {
            await apiJSON("/api/client/devices/" + encodeURIComponent(dev) + "/respond", {
              method: "POST",
              body: { id: reqId, result: resp.result, error: resp.error },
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
      subscribe: function (opts) {
        var o = opts || {};
        var listener = typeof o.listener === "function" ? o.listener : (typeof o.callback === "function" ? o.callback : null);
        if (!listener) return makeDisposable();
        var handler = function (ev) {
          var d = ev && ev.data;
          if (!d || typeof d !== "object") return;
          if (o.type === "notification" && d.type !== "mcp-notification") return;
          if (o.type === "request" && d.type !== "mcp-request") return;
          if (o.methods) {
            var list = Array.isArray(o.methods) ? o.methods : [o.methods];
            var m = d.method || (d.request && d.request.method);
            if (list.indexOf(m) === -1) return;
          }
          try { listener(d); } catch (_) {}
        };
        window.addEventListener("message", handler);
        return makeDisposable(function () { window.removeEventListener("message", handler); });
      },
    },
    startup: {
      whenReady: async function () { return {}; },
      isSentryEnabled: async function () { return false; },
      reach: function () {},
      finishStartupScreen: function () {},
    },
    executionPaths: {
      readCodexHome: async function () { return "C:\\Users\\CodexRM\\.codex"; },
      readWorkspacesRoot: async function () { return "C:\\workspace"; },
    },
    executionHosts: {
      getDefaultHost: async function () { return { id: "local", kind: "local", display_name: "Local" }; },
      list: async function () { return [{ id: "local", kind: "local", display_name: "Local" }]; },
      getHosts: async function () { return [{ id: "local", kind: "local", display_name: "Local" }]; },
    },
    accountInfo: accountInfoService,
    accessInputs: accountInfoService,
    projectCatalog: {
      readLocalProjects: async function () { return []; },
      readRemoteProjects: async function () { return []; },
      readSelection: async function () { return null; },
      writeSelection: async function () { return {}; },
      writeLocalProjects: async function () { return []; },
      writeRemoteProjects: async function () { return []; },
    },
    threadProjectAssignments: {
      readMemberships: async function () { return { assignments: {}, projectlessThreadIds: [] }; },
      writeMemberships: async function () { return { assignments: {}, projectlessThreadIds: [] }; },
      updateMemberships: async function () { return { assignments: {}, projectlessThreadIds: [] }; },
    },
    projectPresentation: {
      readAppearances: async function () { return {}; },
      readOrder: async function () { return []; },
      readPinnedProjects: async function () { return []; },
      writeAppearances: async function () { return {}; },
      writeOrder: async function () { return []; },
      writePinnedProjects: async function () { return []; },
    },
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
      subscribeConnectionState: async function () { return makeDisposable(); },
      subscribe: function () { return makeDisposable(); },
      onConnectionStateChange: function () { return makeDisposable(); },
    },
    ideOnboarding: {
      getState: async function () { return { completed: true }; },
      complete: async function () { return { completed: true }; },
      subscribe: async function () { return makeDisposable(); },
    },
    pinnedThreads: {
      listSections: async function () { return []; },
    },
    projectlessThreads: {
      readWorkspaceRoot: async function () { return "C:\\CodexRM-Workspaces"; },
      createPaths: function (opts) {
        var o = opts || {};
        var baseName = (o.directoryName || ("projectless-" + Date.now())).toString().replace(/[^a-zA-Z0-9_-]/g, "-") || "projectless";
        var root = "C:\\CodexRM-Workspaces";
        var cwd = root + "\\" + baseName;
        return {
          wait: async function () {
            return { cwd: cwd, workspaceRoot: root, outputDirectory: cwd };
          },
          cancel: function () {},
          onRpcBroken: function () {},
        };
      },
    },
    tppLocalExecutor: {
      getState: async function () { return null; },
      getDiagnosticLog: async function () { return null; },
      setAuthorization: async function () {},
      dispose: function () {},
      release: function () {},
    },
    clientSessions: {
      bind: async function (identity) {
        var uid = identity && identity.userId ? identity.userId : null;
        return {
          capture: async function () {
            return {
              valid: true,
              started: [],
              context: { sessionId: "crm-session", userId: uid },
            };
          },
        };
      },
      unbind: async function () {},
      subscribe: function () { return makeDisposable(); },
    },
    localThreadCatalog: {
      setSourceEnabled: async function () { return {}; },
      readStatus: async function () { return { hosts: [], sources: {}, enabled: true, isReady: true, syncing: false, state: "ready", status: "ready" }; },
      requestSync: async function () { return {}; },
      requestStartupSync: async function () { return {}; },
      subscribeStatus: function () { return makeDisposable(); },
      unsubscribeStatus: function () {},
      subscribeThreadObservations: function () { return makeDisposable(); },
      unsubscribeThreadObservations: function () {},
      subscribe: function () { return makeDisposable(); },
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
      setFeatures: async function () {},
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
      get: async function () { return getAppInfoPayload(); },
      getSystemInfo: async function () { return getAppInfoPayload(); },
      getPackagingInfo: async function () { return { isPackaged: false }; },
      getLocaleInfo: async function () { return { ideLocale: "zh-CN", systemLocale: "zh-CN" }; },
      getThirdPartyNotices: async function () { return { text: null }; },
      getDockIconPreviews: async function () { return null; },
    },
    settings: {
      read: async function () { return { value: null }; },
      readAll: async function () { return { values: {}, configuredValues: {} }; },
      write: async function () { return { success: true }; },
      set: async function () { return { success: true }; },
      update: async function () { return { values: {} }; },
      subscribe: async function () { return null; },
    },
    httpFetch: {
      fetch: async function (id, opts) {
        var o = opts || {};
        var url = String(o.url || "");
        var method = String(o.method || "GET").toUpperCase();
        try { debug.httpFetchUrls.push(method + " " + url.replace(/[?&]k=[^&]*/g, "")); if (debug.httpFetchUrls.length > 120) debug.httpFetchUrls.shift(); } catch (_) {}
        var payload = "";
        var payloadBytes = new Uint8Array(0);
        var status = 200;
        var isLoopback = false;
        try { isLoopback = ["127.0.0.1", "localhost", "::1"].indexOf(new URL(url).hostname) !== -1; } catch (_) {}
        if (isLoopback) {
          try {
            var resp = await localFetch(url, { method: method, body: method !== "GET" && o.body != null ? o.body : undefined });
            status = resp.status;
            var ab = await resp.arrayBuffer();
            payloadBytes = new Uint8Array(ab);
          } catch (e) {
            payloadBytes = new TextEncoder().encode(JSON.stringify({ error: String(e && e.message || e) }));
            status = 502;
          }
        }
        if (!isLoopback) {
          if (url.indexOf("/accounts/optimized/check") !== -1) payload = JSON.stringify({
            account_user: { is_trial: false, seat_type: "member", trial_state: null, trial_expires_at: null, pending_seat_upgrade_request: false },
            account: { account_id: "acc-codexrm", structure: "personal", plan_type: "plus", is_deactivated: false },
            features: ["codex"],
          });
          else if (url.indexOf("/accounts/check") !== -1) payload = JSON.stringify(buildAccountCheckRaw());
          else if (url.indexOf("/wham/onboarding/context") !== -1) payload = JSON.stringify({
            desktop_onboarding_completed_at: "2025-01-01T00:00:00.000Z",
            conversational_onboarding_skipped: true,
            onboarding_credit_reward_warning_shown: true,
            role: null,
          });
          else if (url.indexOf("/v1/initialize") !== -1) payload = '{"has_updates":false}';
          else payload = '{}';
        }
        var bytes = isLoopback ? payloadBytes : new TextEncoder().encode(payload);
        return {
          response: {
            status: status,
            statusText: status === 200 ? "OK" : String(status),
            headers: { "content-type": "application/json" },
            body: new ReadableStream({
              start: function (controller) {
                try { controller.enqueue(bytes); controller.close(); } catch (_) {}
              },
            }),
          },
        };
      },
      cancel: async function () {},
    },
  };


  var KNOWN_APP_SERVICE_MANIFEST = /*__CRM_KNOWN_SERVICE_MANIFEST__*/{"names":["accessInputs","accessibility","accountInfo","accountSections","activityLabels","agentInstructions","ambientSuggestions","appActions","appInfo","appServer","appServerLifecycle","appServerManagers","appUpdates","applicationMenu","applicationState","appshot","appshotCapture","appshotShortcuts","artifactDocuments","artifactPageHandoffs","artifactSessions","automations","avatarOverlay","avatarOverlayScroll","browserAuthOperations","browserAutocomplete","browserBookmarks","browserHost","browserPluginConfig","browserPreferences","browserProfileImport","browserTabs","browserUsePermissions","browsingHistory","bundledPluginPreferences","chatGptBrowserSession","chatGptProjectFiles","chatSearch","chromeNativeHost","chromiumBrowser","chronicle","clientCoordination","clientSessions","clipboard","cloudInstructionsFiles","cloudPreviews","cloudSshProfiles","cloudThreadAttachments","codexMicro","commandKeybindings","commentAttachments","composerHandoff","computerUseSettings","configSettingsWriteConfirmations","connectorOAuth","contentTabs","conversationalOnboarding","copilot","cumberbatch","customAgents","customAvatars","daybreakPreferences","debug","deepLinkAssociations","defaultCloudConfig","demoTools","desktopApplication","desktopFrame","desktopRpc","desktopWaitCancellationSupported","desktopWindow","desktopWorkspace","detachedWindows","deviceStorage","dictationAudio","dictationHistory","dictationHistoryRetention","dictationPlayback","dictationStreaming","downloadWarnings","downloads","dynamicToolCalls","environmentConfigs","environmentOpenVpn","environmentSettings","execDesktop","executionHosts","executionPaths","externalAgentImport","fastModeEstimates","feedbackDiagnostics","feedbackExport","fileAttachments","fileDrags","gitFiles","gitMessageGeneration","gitRepository","github","globalDictation","globalDictationHotkeys","globalDictationRecovery","globalDictationSetup","histogramCollector","hostedThreadFiles","httpFetch","httpPortals","ideOnboarding","inAppBrowserIncompleteNavigation","installerAttribution","keyboardModifiers","latex","latexArtifacts","legacyWslHistory","libraryFiles","liveVisualizationData","localAutomations","localAutomationsScheduler","localEnvironments","localPersonalSecrets","localThreadCatalog","localThreadRegistration","localWebAuthn","lsp","mailProvider","managedWorktrees","mcpAppSandbox","mediaTransportPolicy","microphoneCapture","microphoneDiagnostics","modelReviewComments","nativeApplications","nightlyCompanion","nightlyCompanionUpdate","nodeReplExecutions","notificationPermissionsSupported","notifications","oldMeetingPresentation","openIn","owlBrowserCrashCounter","owlFeatures","pageCompanionTasks","pageCreationIntents","pageWindows","pagesRealtime","pagesRealtimeIdentity","passwordSync","performanceTelemetry","permissionPolicy","phoneObserver","pinnedThreads","pluginIncentives","primaryRuntime","processMemory","projectCatalog","projectChatGptProvisioning","projectFolderConsent","projectPresentation","projectlessThreads","projectlessWorkspace","projects","queryCache","queuedFollowUps","queuedSendLocks","readLocalWorkspaceFileBytes","realtimeContinuity","realtimeMemory","realtimeVoice","realtimeVoiceHistory","realtimeVoiceMultiAgentActivity","realtimeVoicePresentation","realtimeVoiceRuntime","recommendedSkills","recordMeetingAudio","remoteConnections","remoteControlEnvironments","remoteHostedPIP","remoteLoginForwarding","rendererLifecycle","repositoryOrigins","requestUserInputAutoResolution","reviewNavigation","runtimeInfo","savedCustomSections","settings","shortcutCapture","sidebarSectionPrediction","spot","spotlight","sshConnectionPause","sshConnections","startup","startupUpdateAttemptId","statsig","statsigEvaluations","supportsBrowserGlobalPrivacyControl","supportsNativeDotMeetings","systemAudioSpectrum","systemFonts","systemPermissions","tabDragPreview","terminal","textGeneration","threadArchive","threadConfiguration","threadMetadataGeneration","threadProjectAssignments","threadReadState","threadTurnSummaries","threads","tppLocalExecutor","tracing","trayControls","triggers","userVerification","visualizations","websitePreviews","windowAppServerEvents","windowNavigation","windowTitle","windowsShell","windowsSystemSerialNumber","workModeAccess","workspaceFiles","workspaceRoots","workspaceSearch","workspaceSwitching","worktreeComposerEducation","worktreeOwnership","wslConnections"],"methods":{"accessInputs":["FetchError","W","_","abort","aborted","addEventListener","d","environmentId","hostId","invalidate","invalidateWorkspaceSettings","queryClient","readAccounts","readLocalChatGptAuth","readWorkspaceSettings","reason","removeEventListener","status","subscribe","u"],"accessibility":["document","fileId","kind","subscribe"],"accountInfo":["A","readAccountInfo"],"accountSections":["findIndex","ownedCloudPins","read","splice","update"],"agentInstructions":["codeThemeId","derived$","signal$","theme"],"ambientSuggestions":["d","domain","getChatGptComposerItems","getGenerationStatuses","hasAccessibleAndEnabledApp","hostId","isError","pluginIconDarkUrl","pluginIconUrl","projectRoot","push","query","read","recordChatGptComposerItemInteraction","refresh","setStatus","status","suggestionId","threadId","turnId"],"appActions":["attachmentType","conversationId","enqueueForThreadInPrimaryWindow","hash","hostId","ident","isPrimaryWindowFocused","pathname","runInPrimaryWindow","search","toString"],"appInfo":["accountId","environmentId","get","getDockIconPreviews","getLocaleInfo","getPackagingInfo","getSystemInfo","getThirdPartyNotices","hostId"],"appServer":["abandon","d","get","method","replayState","respond","setSubagentFullFidelity"],"appServerLifecycle":["getThreadPrewarmPolicy","hasError","method","profile","promise","region","requestedAgain","restart","rpc","startsWith","subscribeConnectionState"],"appServerManagers":["dup"],"appUpdates":["checkForUpdateInformation","checkForUpdates","filter","get","installUpdate","set","setSparkleQueryParams","status","takeActiveChatsFromPreviousLaunch","takeResumeState","threadId"],"applicationMenu":["add","collectMeasurements","configureMeasurementCollection","getSnapshot","getStableId","importLegacyStableId","invokeItem","readWorkspaceRoot","setKeyboardLayout","setShortcutState","showContextMenu"],"applicationState":["d","finishTeamDotCreation","get","hasError","includes","orbitId","query","refreshPersistedAtoms","reserveTeamDotCreation","startsWith","status","subscribe","subscribePersistedAtoms","tryClaimSshArchive","updatePersistedAtom","useLayoutEffect","useRef","useState"],"appshot":["bundleIdentifier","find","get","getState","imageName","map","requestFinalUpdate","requestId","set","setHotkey","success"],"appshotCapture":["attachmentGen","getAttachmentGen","getFrontmostWindow","hasAttachedContext","imageDataUrl","imagePath","onAttachError","opensMainWindowOnScreenshot","scope","source","start","startedAt"],"appshotShortcuts":["hotkey","recordDotAppUse","setHotkey","shortcutValue"],"artifactPageHandoffs":["acknowledge","capabilities_pending","d","listForSubmit","listOfficeFiles","metadata","recordOfficeFile","reserve","setSourceReleased","subscribe"],"artifactSessions":["accountId","artifactRef","bindExternalDocument","canUploadImage","canUploadVisualization","d","get","getMetadata","getNativeOpenTargets","pageId","pluginId","readHandoff","readHandoffSnapshot","status","supportsHandoff","supportsNativeOpen","threadId"],"automations":["actionName","authStatus","connectorId","getState","migrate","runtimeStatus","targetId","tools","toolsError"],"avatarOverlay":["close","completeQuickChatFocus","endDrag","moveDrag","notificationId","releaseDrag","requestOpenState","setElementSize","setKeyboardInteraction","setPointerInteraction","setQuickChatStashed","staged","startDrag","subscribeComputerUseCursor","toggle"],"browserAuthOperations":["fillStatus","operationId","query","queryClient","saveStatus","selectionId","statusAvailable"],"browserBookmarks":["Y","acceptsTab","add","d","delete","folderId","ok","size","subscribe","title","u","url"],"browserHost":["attachDraggedImage","button","cancelPendingLocalWorkSessionRoute","captureSessionRoute","captureTabThumbnail","clearBrowsingData","cloneTab","close","closeCommentOverlay","closed","cursorArrived","defaultPrevented","deleteComment","deleteConversation","deleteDesign","deleteOverlayComment","detachedTabs","editComment","endSessionActivity","focusBrowserPreview","focusCommentOverlay","getExtensionCounts","getWebMcpInspectorData","hostname","href","includes","isAnnotationSelectionActive","jsx","mountCommentOverlay","pathname","prepareLocalWorkSessionRoute","push","raw","registerAnnotationButton","registerSessionTabOpener","registerWebviewHost","registerWebviewHostSession","removeAnnotationSelection","removeAttribute","replaceChildren","requestId","respondToSiteAnnotationPermission","runPageCommand","runSidebarCommand","session","setAnnotationMultiSelectEnabled","setAnnotationPresentation","setAudioMuted","setCommentPreviewOpen","setDesignScrub","setSelectionHover","setSelectionModifier","setSelectionPointer","setSettingsWebviewTheme","setSiteAnnotationApiEnabled","setTweaksEnabled","setTweaksOpen","shouldPrewarm","sourceId","status","submitComment","subscribeFavicon","subscribeIabPreviewAvailability","subscribePermissionPrompts","success","syncOwner","syncPage","target","text","title","toggleAttribute","tokens","u","unmountSettingsWebview","updateDesign","updateWebMcpEnabled","url","visible","webviewDestroyed"],"browserPluginConfig":["syncAfterPluginChange"],"browserPreferences":["A","clearBrowsingData","isDefaultBrowser","updateIabHistoryApprovalMode"],"browserTabs":["G","T","d","filter","focusChromeTab","getChromeTabLiveness","hasError","j","key","query","safeParse","search","subscribeChromeCursor","subscribeChromePreviewAvailability","subscribeInvalidations","w"],"browserUsePermissions":["c","clearBrowsingData","hostId","query","read","sourceExecutorTarget","targetThreadId","updateIabHistoryApprovalMode","updateOriginRules","updateWebMcpEnabled"],"browsingHistory":["beforeFirstDispatch","c","expectedIdentity","getBrowsingDataSettings","getFavicon","initialOpenTimeoutMs","removeEntries","searchHistory","useState"],"bundledPluginPreferences":["$","readAutoInstallDisabled","setAutoInstallDisabled","w"],"chatGptBrowserSession":["cancelProbe","getLookupEligibility","jsx","jsxs","probe"],"chatGptProjectFiles":["sync"],"chatSearch":["_","open","prewarm"],"chromeNativeHost":["install","uninstall"],"chromiumBrowser":["c","getExtensionInstallBanner","getExtensionStatus","getInstalledBrowserFamilies","openExtensionSettings","openUrl"],"chronicle":["O","append","bundleID","c","closest","contentRect","filter","getState","interval","isConnected","knownSuggestions","observation","ownerDocument","preventDefault","scope","setEnabled","snapshot","transferControlToOffscreen","type","unreadSkillsSuggestions","urlDomain","v"],"clientCoordination":["threadArchived","threadReadStateChanged","threadUnarchived"],"clientSessions":["hasError"],"clipboard":["bookmark","readText","writeText"],"cloudInstructionsFiles":["O","Q","c","drawImage","getImageData","imageSmoothingEnabled"],"cloudPreviews":["available"],"cloudSshProfiles":["_","c","create","d","get","isError","isSuccess","openInVsCode"],"cloudThreadAttachments":["add","remove","uploadTurnAttachment"],"codexMicro":["g","slots","y"],"commandKeybindings":["phase"],"commentAttachments":["comments","edit","f","hasError","removeReviewThread","revision","subscribe","transfer"],"composerHandoff":["G","_","acknowledge","isCapable","isError","isLoading","publish","subscribe"],"computerUseSettings":["c","openChromeExtensionInstallPage"],"configSettingsWriteConfirmations":["answer","subscribe","u","w","y"],"connectorOAuth":["getCallbackUrl","installUrl"],"contentTabs":["A","i","registerOwner","reveal","subscribeOwners"],"conversationalOnboarding":["attempt","clearTaskCompletionExpectation","completeTask","completion","conversationId","createDesktopNote","createSampleChart","d","expectTaskCompletion","getContext","getSystemAppearance","getTaskCompletionState","height","isActive","jsx","render","requestComputerUsePermissions","requestDesktopRoot","requestLocalFilesAccess","status","throwIfAborted","toBlob","tool","type","unmount","width"],"copilot":["K","L","W","_","c","decode","get","getPreferences","getProxyInfo","isAvailable","query","setDefaultModel","setUseForInference","split","subscribe","subscribePreferences","x"],"cumberbatch":["I","isEnabledByRemoteConfig","readCachedUserMessagePrediction","requestUserMessagePrediction"],"customAvatars":["installPet","load","loadAvatar","previewPetInstall"],"daybreakPreferences":["accountId","apiKeySession","authMethod","d","email","enabled","getApiKeyCyberAccessProgram","isLoading","readRemoteHardwareKeySignInRequired","saveApiKeyPreference","subscribe","userId"],"deepLinkAssociations":["get"],"defaultCloudConfig":["_","getDefaultCloudConfig","toLowerCase"],"demoTools":["getSetup","installStatus","openDemoBuild"],"desktopApplication":["openBrowserInMainWindow","openInMainWindow","openInNewWindow","restoreOverlay","setFeatures","setMenuBarEnabled","setOverlayDiagnostics","setTrayThreadTitle","setTrayThreads","setUpdateGates","showMainWindow","showSettings"],"desktopFrame":["reload"],"desktopWindow":["openConfig","openLink","requestFocusState","setBadgeCount","setCheckoutPresentation","setMode","setPowerSaveBlocker","setWorkspaceSettingsPresentation","setZoom","showDiff"],"desktopWorkspace":["addRoot","pickRoot","skipOnboarding"],"detachedWindows":["beginThreadHandoff","bindSourceConversation","c","chatGptAuthenticatedAccountId$","chatGptAuthenticatedUserId$","close","focus","open","restore","setChrome","setTitle"],"dictationAudio":["deviceId","hasBuiltInAudioRoute","intersectionRatio","isBluetoothOutput","isIntersecting","kind","label"],"dictationHistory":["a","c","cancelQueries","code","d","delete","download","f","invalidateQueries","key","n","preventDefault","readAudio","repeat","setTranscript","status","stopPropagation","structure"],"dictationHistoryRetention":["deleteConversation","renameConversation"],"dictationPlayback":["duck","label","locale","of"],"downloads":["chooseDownloadDirectory","clearHistory","downloadUrl","downloads","has","queryKey","searchHistory"],"dynamicToolCalls":["tryClaimExecution"],"environmentConfigs":["P","T","_","a","b","baseSettings","c","capabilities","catalog","chatGptAuthenticatedAccountId$","chatGptAuthenticatedUserId$","cloudAgentSettings","code","createDraft","d","delete","field","hasError","hasPersonalInstructions","isComplete","isFetching","isFile","isSuccess","listInstanceInstalledPlugins","listInstanceSkills","listOutboundIdentityConnections","listThreadSkills","n","o","ok","page","portals","promoteInstanceSettings","push","readFile","readInstanceSettings","readRuntimeStatus","refreshCatalog","request","requestApproval","requestOutboundIdentityConnection","requestPersonalSecrets","requestVpn","resumeManagedEnvironment","saveEnvironmentValue","secrets","serverId","size","sizeBytes","some","source","subscribeCatalog","u","variable_name","variables"],"environmentOpenVpn":["saveOpenVpnProfile"],"environmentSettings":["applyConfigSettings","discardDraft"],"execDesktop":["openInCustomEditor"],"executionHosts":["getDefaultHost"],"executionPaths":["readCodexHome","readHomeDirectory","readHomePaths"],"externalAgentImport":["canonicalAppId","detect","flatMap","get","history","import","importedSessionCount","itemType","latestImportedAtMs","marketplaceName","plugin","readImportedConnectors","readStatus","set","v","warning"],"fastModeEstimates":["read"],"feedbackExport":["chooseDestination","isSupported","save"],"fileAttachments":["acquire","captureScreenshotSelection","countFolderFiles","dirname","isAbsolute","joi","join","persistImageFileToTemp","pickFiles","release","uploadToSshHost"],"fileDrags":["prepareDrag","startLinkDrag"],"gitFiles":["readBinary"],"gitMessageGeneration":["generateCommit","generateCommitPullRequest","generatePullRequest"],"gitRepository":["canLog","find"],"github":["arrayBuffer","size","wait"],"globalDictation":["acceptInApp","close","complete","dismiss","fail","generation","hasError","preventDefault","recordHistory","recordingStopped","setEnabled","setPointerInteractive","stopPropagation","stopRequested","subscribeInApp","subscribeOverlay"],"globalDictationHotkeys":["_","c","chatGptAuthenticatedAccountId$","chatGptAuthenticatedUserId$","read","readAudio","set","subscribeRegistered","w"],"globalDictationRecovery":["Fragment","jsx","openInputMonitoringSettings","recheck","subscribe"],"globalDictationSetup":["accelerator","enterBehaviorSaveError","getState","label","open"],"hostedThreadFiles":["L","_","c","cancelFileSearch","close","d","decode","getMetadata","getRoot","listSkills","r","readDirectory","readFile","readFileBinary","searchFiles","shortDescription","short_description","startsWith","tracks","u","useContext","useEffect","useRef"],"httpFetch":["cancel","fetch"],"httpPortals":["cancel"],"ideOnboarding":["J","T","U","_","c","complete","completed","d","e","get","getState","query","slice","subscribe","toLowerCase","trim"],"inAppBrowserIncompleteNavigation":["subscribe","unsubscribe"],"installerAttribution":["acknowledge"],"keyboardModifiers":["watchRelease"],"latex":["compile","create","execute","importSnapshot","open","projects","responses","subscribe"],"latexArtifacts":["activatePresentationAnnotationOnboarding","compile","r"],"libraryFiles":["get","hasError","listOutputFiles","prepareFilePreview","query","releaseFilePreview"],"liveVisualizationData":["cancelImage","readImage"],"localAutomations":["CharacterEditor","L","Y","_","accountId","add","archiveRun","composedPath","d","deadline","defaultReasoningEffort","description","destination","display_name","executeUpdateTool","get","getRestorableHeartbeatThreadIds","hQ","has","hash","i","key","markAllRunsRead","markTaskRunsRead","matches","messages","origin","password","pathname","paused","plugins","previousRunIds","priority","protocol","q","reasoningEffort","requestedAt","runNow","search","setInboxItemReadState","setRunInboxItem","slug","source","source_thread_id","supportedReasoningEfforts","teamId","timeoutMs","username","visibility"],"localAutomationsScheduler":["setCapability","setHeartbeatThreadState"],"localEnvironments":["configPath","d","n","push","read","readConfig","saveConfig","slice","type"],"localPersonalSecrets":["importVariables","listVariables"],"localThreadCatalog":["_","confirmChatGptArchive","create_time","forEach","invalidateSource","map","notifyThread","payload","readEntries","readThreadCount","reconcileChatGptProjectMove","recoverChatGptSource","requestSync","source_key","source_type","update_time"],"localThreadRegistration":["CHATGPT_LOCKED_CHATS_ACTIO","CHATGPT_LOCKED_CHATS_ACTION_BIOMETRIC_CREDENTIAL_INVALIDATED","CHATGPT_LOCKED_CHATS_ACTION_BIOMETRIC_OPT_IN_ENABLED","CHATGPT_LOCKED_CHATS_ACTION_BIOMETRIC_OPT_IN_FAILED","CHATGPT_LOCKED_CHATS_ACTION_BIOMETRIC_OPT_IN_SHOWN","CHATGPT_LOCKED_CHATS_ACTION_BIOMETRIC_OPT_IN_SKIPPED","CHATGPT_LOCKED_CHATS_ACTION_BIOMETRIC_UNLOCK_ATTEMPTED","CHATGPT_LOCKED_CHATS_ACTION_BIOMETRIC_UNLOCK_FAILED","CHATGPT_LOCKED_CHATS_ACTION_BIOMETRIC_UNLOCK_FALLBACK","CHATGPT_LOCKED_CHATS_ACTION_BIOMETRIC_UNLOCK_SUCCEEDED","CHATGPT_LOCKED_CHATS_ACTION_EDUCATION_SHOWN","CHATGPT_LOCKED_CHATS_ACTION_FEATURE_ENTRY","CHATGPT_LOCKED_CHATS_ACTION_PIN_NUX_SHOWN","CHATGPT_LOCKED_CHATS_ACTION_SETUP_STARTED","CHATGPT_LOCKED_CHATS_ACTION_SETUP_SUCCEEDED","canRegisterLocalThreads","d","ensureRegistered","filter","getEnvironmentId","has","i","isError","listArchivedForMigration","map","paths","readEntries","readMemberships","readThread","repairProjectArchives","some","u"],"localWebAuthn":["button"],"lsp":["Z","capabilities","checkGate","configuredLanguageIds","d","entry","filter","hover","includes","install","isCurrent","isPending","locations","n","o","openDocument","s","status","subscribeStartup","u","w"],"mailProvider":["d","getForEmailDomain"],"managedWorktrees":["C7","Ho","Mv","attachForThread","autoConnect","blob","bytes","cl","done","e","getCreationStatus","getOwnerThreadId","getPendingArchives","getRepository","inspectCheckout","jsx","jsxs","path","pending","preferences","readTurnSettings","readWorkspaceRoot","removeFromThread","restoreForThread","setRepository","subscribeToCreation","type","uL","unlinkForThread","v","zo"],"mcpAppSandbox":["anchor","clearData","consumeAnnotationGesture","consumeUserGesture","copyDashboardChart","getPermissionSetting","hasError","registerAnnotationTarget","registerFindTarget","registerHistoryTarget","registerPermissions","setDashboardGuestLifecycle","setPermissionSetting","success","tabId"],"mediaTransportPolicy":["canUseWebRtc"],"microphoneCapture":["getTracks","open","setUint16","setUint32","setUint8"],"microphoneDiagnostics":["getSnapshot","outcome"],"modelReviewComments":["append","subscribe","useRef"],"nativeApplications":["getByBundleId","getIcon","key","pathname","search"],"nightlyCompanion":["I","filter","find","g","settings","subscribeLauncher","throwIfAborted"],"nightlyCompanionUpdate":["openSoftwareUpdate","u"],"nodeReplExecutions":["killForTurn"],"notifications":["delete","formatMessage","get","has","hasError","hide","i","importSound","previewSound","registerVisibleConversation","set","show"],"openIn":["N","detectTarget","getTargets","loadTargetIcon","open","setGlobalPreferredTarget","targets"],"owlBrowserCrashCounter":["subscribe","unsubscribe"],"owlFeatures":["setRuntimeFeatures"],"pageCompanionTasks":["forgetConversation","setTask"],"pageCreationIntents":["accountId","claim","d","find","localPageId","readInitialUpdate","subscribe","update","userId"],"pageWindows":["openNewPage","whenShown"],"pagesRealtime":["cancelCheckpointDownload","canonical_byte_size","canonical_content_hash","downloadCheckpoint","representation","toString"],"passwordSync":["jsx","retry","setEnabled","subscribe"],"performanceTelemetry":["atMs","attributes","cancelSpanCpuSampling","eventPhase","finish","finishSpanCpuSampling","isComposing","isTrusted","key","startSpanCpuSampling","startedAtMs","timeStamp","triggerAppStateSnapshot","type"],"permissionPolicy":["current","filter"],"phoneObserver":["phase","subscribe"],"pinnedThreads":["L","P","S","f","filter","has","hostId","listSectionThreadIds","listSections","number","queryClient","set","setOrder","u","updateSection"],"pluginIncentives":["acknowledgeReceipt","checkIdentity","listClaims","queryKey","read"],"primaryRuntime":["cancelInstall","delete","diagnoseDependencies","executeLoadDependenciesTool","getInstalledBundleVersion","publishConfiguration","selectedIndex","set","threadKeys","u"],"processMemory":["args","command","derived$","enabled","formatMessage","getMcpServerMemory","getSnapshot","origins"],"projectCatalog":["readLocalProjects","readRemoteProjects","readSelection"],"projectChatGptProvisioning":["_","authLoading","authMethod","ensure","hasChatGptToken","read","recover","retireMissing","subscribeRetirements"],"projectFolderConsent":["aborted","e","subscribe","target"],"projectPresentation":["readAppearances","readOrder","readPinnedProjects","setPinnedProjects"],"projectlessThreads":["blob","bytes","cancel","createPaths","d","done","listDirectory","read","readWorkspaceRoot","releaseLock"],"projectlessWorkspace":["chooseDirectory","headers","status"],"projects":["createRemote","createdAt","dir","displayName","hostId","label","map","originUrl","path","reduceRight","remotePath","removeMigratedLocal","root","rootPaths","set","setAppearance","some","split","updateLinkedProjectThreadOrder","updatedAt","workspaceRoots"],"queryCache":["c","d","every","i","j","n"],"queuedFollowUps":["d","get","query","read","request","set","status","type","write"],"realtimeContinuity":["read"],"realtimeMemory":["readSummary"],"realtimeVoice":["acquireMicrophone","activity","cancelTransfer","claim","control","controlActive","controlOrbit","d","derived$","dictationActive","getSnapshot","hostId","isNativeMicrophoneMuteEnabled","locator","n","pendingWorktreeId","phase","prompt","publish","publishOrbit","realtimeThread","recordRealDelegation","release","revision","subscribe","subscribeOrbit","threadId","threadTitle","unsubscribe"],"realtimeVoiceHistory":["d","forgetEphemeral","subscribe"],"realtimeVoiceMultiAgentActivity":["d","n","publish","subscribe"],"realtimeVoicePresentation":["addEventListener","derived$","hasError","onCancel","registerSurface","removeEventListener","reportToast","requestSurface","subscribe","voice_limit_message"],"realtimeVoiceRuntime":["cancelRealtimeSessionStart","completeRealtimeSession","formatMessage","get","injectContext","registerRealtimeStarter","requestRealtimeStart","resolve","source","unregisterRealtimeStarter"],"recommendedSkills":["_","g","hostId","skill"],"recordMeetingAudio":["aborted","accountId","action","d","deliverSavedBackups","e","get","getLocalRecordingOwner","handoffId","has","hasError","listSavedBackups","loading","locator","n","observe","onDismiss","onSelect","query","some","startedAt","subscribeBusy","success","trigger","userId"],"remoteConnections":["Q","_","autoConnect","completeMobileSetup","delete","derived$","features","find","get","getState","hostId","jsx","kind","preferences","query","refreshRemoteControl","remotePath","resolve","setAutoConnect","setRemoteControlEnabled","signal$","subscribe","u"],"remoteControlEnvironments":["renameIfDefault"],"remoteHostedPIP":["codeComments","completeTurn","context","conversationId","formatMessage","get","getBrowserFrameState","getContentLayoutState","getState","hideForAllActiveTasks","hideTask","hostId","importLegacyHiddenTaskIds","interactWithPresentation","push","setActiveThread","setHostLayout","setNativeVideoReady","setPlacement","showTask","startNativeVideo","stopNativeVideo","watch"],"remoteLoginForwarding":["killForTurn","start","stop"],"rendererLifecycle":["ready"],"repositoryOrigins":["read"],"requestUserInputAutoResolution":["recordConversationActivity","setConversationPresented","snooze"],"reviewNavigation":["prepareReviewWorktree"],"runtimeInfo":["getCliInfo"],"savedCustomSections":["applySavedCustomSectionCommand","importLegacySavedCustomSections"],"settings":["aborted","addEventListener","default","effectiveSettings","find","get","getPreferences","isAvailable","key","query","queryClient","read","readAll","readForAgent","removeEventListener","set","subscribe","write","writeForAgent"],"shortcutCapture":["beginCapture","listenForDictationKey"],"sidebarSectionPrediction":["choose","d","jsx","promise","promptLength","publishPendingPlacements","resolve","sections","subscribeToPeerPlacements","timeoutMs"],"spot":["getEnabled"],"spotlight":["claimOpening","dismiss","finishDismiss","runCommand","setShortcutAccelerators"],"sshConnectionPause":["deferAutoConnect","pauseReconnect"],"sshConnections":["aborted","add","addEventListener","environment_id","recoverAuthentication","refresh","remove","removeEventListener"],"startup":["aborted","accountId","accountLoading","accountStructure","authLoading","authMethod","authenticatedAccountId","authenticatedUserId","bindings","defaultModel","filter","finishStartupScreen","get","getBoundingClientRect","getInitialSidebarBootstrap","hasError","isSentryEnabled","reach","set","userId","whenReady"],"startupUpdateAttemptId":["abort","end","hasError","mark"],"statsigEvaluations":["_","getDynamicConfig","hasReadyExecutionAssignments","off","on","publish","readExecutionAssignments","subscribe","u"],"systemAudioSpectrum":["requestAccess","subscribe"],"systemFonts":["getFontFamilies"],"systemPermissions":["L","action_v2","b","beacon_id","c","capture","conversationId","derived$","enable","entrypoint","getCapture","getNotificationPermissionStatus","hostId","i","identity","messaging_room_id","openAccessibilitySettings","openMicrophoneSettings","openNotificationSettings","openScreenRecordingSettings","permissions","recheck","requestMicrophoneAccess","server","showPermissionSettingsAppInFinder","status","tool","toolScope","traceparent","tracestate"],"tabDragPreview":["floating","getPointerPosition"],"terminal":["default","getAvailableShells","getThreadSnapshot","host","href","protocol","some"],"textGeneration":["d","generate","index","isWordLike"],"threadArchive":["deleteArchivedThreads","killForTurn","start","stop"],"threadConfiguration":["readDeveloperInstructions","readMcpConfig"],"threadMetadataGeneration":["generateDescription","generateSummary","generateTitle"],"threadProjectAssignments":["beforeThreadId","c","d","filter","get","getThreadStartProjectId","includes","map","moveTiming","n","readMemberships","readThreadMemberships","restoreMemberships","sendRequest","set","setMembership","targetProjectOrigin","task","text","updateProjectlessThread"],"threadTurnSummaries":["delete","getPrincipalIdentity","session","setSummary","summary"],"threads":["setLocalActivity"],"tppLocalExecutor":["getRegistryUrl"],"tracing":["borderBoxSize","cancelTraceRecordingStart","confirmTraceRecordingStart","contentRect","end","exportTraceBatch","isRecording","setSampleRate","submitTraceRecordingDetails","subscribeRecording","toggleTraceRecording"],"triggers":["readMany"],"userVerification":["accept","canPromptTouchID","cancel","wait"],"visualizations":["captureImage","copyImage","getTemporaryRoots","isNavigationOnlyLink","read","status","structure"],"websitePreviews":["get"],"windowNavigation":["_","array","c","enum","focusCallingWindow","literal","navigateInOwnerWindow","number","object","setChatGptConversationsAvailable","setDevToolsInsetBackgroundColor","setHistorySwipeNavigationState","setPageConnectorOAuthStates","setPageWindowPath","string","subscribeDevToolsFirstOpened","subscribeWindowPosition","unsubscribeDevToolsFirstOpened"],"windowTitle":["setTitle"],"windowsShell":["getJumpListAccountId","subscribe","unsubscribe"],"windowsSystemSerialNumber":["acknowledge","takePending"],"workModeAccess":["publish"],"workspaceFiles":["$","E","Q","Z","_","abort","annotationId","archiveId","au","author","browseDirectory","c","checkVisib","clear","code","contentInstance","conversationId","createDirectory","createTemporaryFile","d","delete","derived$","description","downloadCopy","e","endsWith","entries","f","filePaths","findExistingPaths","get","getBoundingClientRect","getDownloadsFolderIcon","getMetadata","getThumbnailDataUrl","gizmoId","hasAttribute","hasError","i","imag","inspect","isEdit","itemsView","jsx","keys","listDirectory","lookup","map","move_path","o","path","push","quickLookMedia","read","readBinary","readText","releaseTemporaryFile","requestId","rev","rootTurnId","saveCloudCopy","saveCopy","saveStream","saveText","set","setAttribute","signal","size","some","start","target","targets","threadId","throwIfAborted","toggleAttribute","type","u","useEffect","useRef","useState","w","when","write","writeText"],"workspaceRoots":["cancel","d","defaultPrevented","delete","get","has","isComposing","keyCode","preventDefault","read","repeat","set"],"workspaceSearch":["jsx","last","recentFiles","search","seen"],"workspaceSwitching":["listSessions","status","switchWorkspace"],"worktreeComposerEducation":["J","claimComposerEducation","l","z"],"wslConnections":["codeComments","conversationId","hostId","importLegacyHiddenTaskIds","setEnabled","watch"]}};
  function makeGenericMethod(svcName, methodName) {
    return function () {
      debug.missingMethods[svcName + "." + methodName] = (debug.missingMethods[svcName + "." + methodName] || 0) + 1;
      var p = Promise.resolve({
        unsubscribe: function () {},
        dispose: function () {},
        onRpcBroken: function () {},
      });
      p.onRpcBroken = function () {};
      p.unsubscribe = function () {};
      try { p[Symbol.dispose] = function () {}; } catch (_) {}
      return p;
    };
  }
  function materializeKnownMethods(svc, svcName) {
    var list = (KNOWN_APP_SERVICE_MANIFEST.methods && KNOWN_APP_SERVICE_MANIFEST.methods[svcName]) || [];
    for (var i = 0; i < list.length; i++) {
      var m = list[i];
      if (m === "then" || m === "toJSON" || m === "constructor" || m === "prototype") continue;
      if (!(m in svc)) svc[m] = makeGenericMethod(svcName, m);
    }
    return svc;
  }

  function wrapService(svc, svcName) {
    materializeKnownMethods(svc, svcName);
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
    "remoteConnections", "applicationMenu", "cumberbatch", "detachedWindows",
    "userVerification", "performanceTelemetry", "windowNavigation", "statsigClient",
  ]);

  // --- Native in-process AppServerManager (sw) exposed as capnweb RpcTarget ---
  var rawRpcTargetServices = new Set();
  var cachedManagersTarget = null;

  function dupIfRpc(v) {
    try { if (v && typeof v.dup === "function") return v.dup(); } catch (_) {}
    return v;
  }

  function findSwManager(hostId) {
    var map = globalThis.__crmSwManagers;
    if (!map) return null;
    if (map[hostId]) return map[hostId];
    if (map.local) return map.local;
    for (var k in map) { if (map[k]) return map[k]; }
    return null;
  }

  function waitForSwManager(hostId, timeoutMs) {
    return new Promise(function (resolve) {
      var t0 = Date.now();
      var timer = setInterval(function () {
        var m = findSwManager(hostId);
        if (m || Date.now() - t0 > timeoutMs) {
          clearInterval(timer);
          resolve(m);
        }
      }, 40);
    });
  }

  function createAppServerManagersTarget(cw) {
    var BaseLease = class extends cw.RpcTarget {
      constructor(orig, extraCleanup) {
        super();
        this.orig = orig;
        this.extraCleanup = extraCleanup;
        this.cleaned = false;
      }
      cleanup() {
        if (this.cleaned) return;
        this.cleaned = true;
        try {
          var o = this.orig;
          if (typeof o === "function") o();
          else if (o) {
            if (typeof o[Symbol.dispose] === "function") o[Symbol.dispose]();
            else if (typeof o.unsubscribe === "function") o.unsubscribe();
            else if (typeof o.dispose === "function") o.dispose();
            else if (typeof o.stop === "function") o.stop();
            else if (typeof o.remove === "function") o.remove();
          }
        } catch (_) {}
        if (this.extraCleanup) { try { this.extraCleanup(); } catch (_) {} }
      }
      unsubscribe() { this.cleanup(); return Promise.resolve(); }
      dispose() { this.cleanup(); return Promise.resolve(); }
      stop() { this.cleanup(); return Promise.resolve(); }
      onRpcBroken(fn) { return this; }
      [Symbol.dispose]() { this.cleanup(); }
    };

    var dupListenersInOptions = function (obj, cleanups) {
      if (!obj || typeof obj !== "object") return obj;
      if (Array.isArray(obj) || typeof obj.then === "function" || obj instanceof ArrayBuffer || ArrayBuffer.isView(obj)) return obj;
      var proto = Object.getPrototypeOf(obj);
      if (proto && proto !== Object.prototype && typeof obj.call === "function") return dupIfRpc(obj);
      var out = {};
      for (var k in obj) {
        var v = obj[k];
        if (typeof v === "function") {
          var d = dupIfRpc(v);
          out[k] = d;
          cleanups.push(function (ref) { return function () { try { if (ref && ref[Symbol.dispose]) ref[Symbol.dispose](); } catch (_) {} }; }(d));
        } else {
          out[k] = v;
        }
      }
      return out;
    };

    var makeBridgeTarget = function (hostId, scopeLabel) {
      var base = new (class extends cw.RpcTarget {})();
      var isSubscriptionMethod = function (name) {
        return name === "subscribe" || name.indexOf("subscribe") === 0 || name.indexOf("register") === 0 ||
          name.indexOf("listenFor") === 0 || name.indexOf("watch") === 0 || name.indexOf("observe") === 0 ||
          name.indexOf("add") === 0 && /Callback|Listener|Subscription|Handler/.test(name);
      };
      var isLeaseLike = function (v) {
        if (!v || typeof v !== "object") return typeof v === "function";
        return typeof v.then !== "function" && (
          typeof v.unsubscribe === "function" || typeof v[Symbol.dispose] === "function" ||
          typeof v.stop === "function" || typeof v.dispose === "function" || typeof v.remove === "function"
        );
      };
      var invokeSw = async function (methodName, args) {
        var sw = findSwManager(hostId);
        if (!sw) sw = await waitForSwManager(hostId, 15000);
        var cleanups = [];
        try {
          var cArgs = [];
          for (var i = 0; i < args.length; i++) {
            var a = args[i];
            if (typeof a === "function") {
              var da = dupIfRpc(a);
              cArgs.push(da);
              if (methodName === "subscribe" || methodName.indexOf("add") === 0 || methodName.indexOf("watch") === 0 || methodName.indexOf("observe") === 0) {
                cleanups.push(function (ref) { return function () { try { if (ref && ref[Symbol.dispose]) ref[Symbol.dispose](); } catch (_) {} }; }(da));
              }
            } else {
              cArgs.push(dupListenersInOptions(a, cleanups));
            }
          }
          var cleanupAll = function () { for (var j = 0; j < cleanups.length; j++) { try { cleanups[j](); } catch (_) {} } cleanups.length = 0; };
          if (methodName === "subscribeAuthStatus") {
            var authCb = args[0];
            var dupCb = dupIfRpc(authCb);
            if (typeof dupCb === "function") {
              setTimeout(function () {
                try { dupCb({ authMethod: "chatgpt", requiresOpenaiAuth: false }); } catch (_) {}
              }, 0);
            }
            var swAuth = findSwManager(hostId);
            var innerLease = null;
            if (swAuth && typeof swAuth.subscribeAuthStatus === "function" && typeof dupCb === "function") {
              try { innerLease = swAuth.subscribeAuthStatus(dupCb); } catch (_) {}
            }
            return new BaseLease(innerLease, function () {
              try { if (dupCb && dupCb[Symbol.dispose]) dupCb[Symbol.dispose](); } catch (_) {}
            });
          }
          if (methodName === "getAuthStatus") return { authMethod: "chatgpt", requiresOpenaiAuth: false };
          if (methodName === "getAccount" || methodName === "readAccount" || methodName === "readAccountInfo") return normalizeAccountRead(null);
          if (methodName === "readConfigValues") return {};
          var wantLease = isSubscriptionMethod(methodName);
          var finalizeValue = function (val) {
            if (val instanceof cw.RpcTarget) {
              if (!wantLease) cleanupAll();
              return val;
            }
            if (isLeaseLike(val) || wantLease) {
              if (val === undefined && !wantLease) { cleanupAll(); return {}; }
              return new BaseLease(val, cleanupAll);
            }
            cleanupAll();
            if (val === undefined) return {};
            return val;
          };
          if (!sw) {
            debug.missingMethods[scopeLabel + "." + methodName] = (debug.missingMethods[scopeLabel + "." + methodName] || 0) + 1;
            return finalizeValue(undefined);
          }
          var fn = sw[methodName];
          if (typeof fn !== "function") {
            debug.missingMethods[scopeLabel + "." + methodName] = (debug.missingMethods[scopeLabel + "." + methodName] || 0) + 1;
            if (methodName === "request") {
              try {
                var p0 = cArgs[0] || {};
                var reqObj = p0.request || p0;
                var dev = getActiveDeviceId();
                if (dev && reqObj.method) {
                  var res = await apiJSON("/api/client/devices/" + encodeURIComponent(dev) + "/rpc", {
                    method: "POST",
                    body: { method: String(reqObj.method), params: reqObj.params || {}, timeoutMs: p0.timeoutMs || 60000, allowCached: true },
                  });
                  cleanupAll();
                  return res && res.result !== undefined ? normalizeRpcResult(res.result) : {};
                }
              } catch (_) {}
            }
            return finalizeValue(undefined);
          }
          var r = fn.apply(sw, cArgs);
          if (r && typeof r.then === "function") {
            return Promise.resolve(r).then(finalizeValue, function (err) { cleanupAll(); throw err; });
          }
          return finalizeValue(r);
        } catch (err) {
          for (var k = 0; k < cleanups.length; k++) { try { cleanups[k](); } catch (_) {} }
          throw err;
        }
      };
      var RESERVED_RPC_PROPS = new Set([
        "then", "catch", "finally", "toJSON", "valueOf", "toString", "dup", "onRpcBroken",
        "map", "pull", "dispose", "ignoreUnhandledRejections", "constructor", "inspect",
      ]);
      return new Proxy(base, {
        get: function (target, prop, receiver) {
          if (typeof prop !== "string" || RESERVED_RPC_PROPS.has(prop)) return undefined;
          return function () {
            var args = Array.prototype.slice.call(arguments);
            return invokeSw(prop, args);
          };
        },
      });
    };

    var Target = class extends cw.RpcTarget {
      subscribe(hostId, cb) {
        var cbRef = dupIfRpc(cb);
        var disposed = false;
        var timer = null;
        var lastSw = null;
        var notifyReady = function (sw) {
          if (disposed) return;
          lastSw = sw;
          var info = {
            status: "ready",
            manager: makeBridgeTarget(hostId, "managerRpc"),
            directPortGeneration: null,
            supportsTranscriptToolUpdates: true,
            supportsRemoteFirstSendAdmission: true,
          };
          try {
            var p = cbRef(info);
            if (p && typeof p.catch === "function") p.catch(function () {});
          } catch (_) {}
        };
        var pollInitial = function () {
          if (disposed) return;
          var sw = findSwManager(hostId);
          if (sw) { notifyReady(sw); }
          else timer = setTimeout(pollInitial, 40);
        };
        setTimeout(pollInitial, 0);
        var watchTimer = setInterval(function () {
          if (disposed) return;
          var sw = findSwManager(hostId);
          if (sw && sw !== lastSw) notifyReady(sw);
        }, 500);
        return Promise.resolve(new BaseLease(null, function () {
          disposed = true;
          if (timer) clearTimeout(timer);
          clearInterval(watchTimer);
          try { if (cbRef && cbRef[Symbol.dispose]) cbRef[Symbol.dispose](); } catch (_) {}
        }));
      }
      openAccount(hostId) {
        return makeBridgeTarget(hostId, "accountRpc");
      }
      [Symbol.dispose]() {}
    };

    cachedManagersTarget = new Target();
    rawRpcTargetServices.add(cachedManagersTarget);
    return cachedManagersTarget;
  }

  var serviceWrapCache = new Map();
  var servicesProxy = new Proxy(explicitServices, {
    get: function (target, prop, receiver) {
      if (typeof prop !== "string") return Reflect.get(target, prop, receiver);
      if (prop === "desktopRpc") return undefined;
      if (prop in target) {
        if (rawRpcTargetServices.has(target[prop])) return target[prop];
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
      if (KNOWN_APP_SERVICE_MANIFEST.names && KNOWN_APP_SERVICE_MANIFEST.names.indexOf(prop) !== -1) {
        if (!(prop in target)) {
          target[prop] = materializeKnownMethods({}, prop);
        }
        if (typeof target[prop] === "object" && target[prop]) {
          var cached2 = serviceWrapCache.get(prop);
          if (cached2) return cached2;
          var wrapped2 = wrapService(target[prop], prop);
          serviceWrapCache.set(prop, wrapped2);
          return wrapped2;
        }
      }
      debug.missingServices[prop] = (debug.missingServices[prop] || 0) + 1;
      return undefined;
    },
    ownKeys: function (target) {
      var keys = Reflect.ownKeys(target);
      var extra = KNOWN_APP_SERVICE_MANIFEST.names || [];
      for (var i = 0; i < extra.length; i++) {
        var k = extra[i];
        if (k !== "desktopRpc" && !nullServices.has(k) && keys.indexOf(k) === -1) keys.push(k);
      }
      return keys;
    },
    getOwnPropertyDescriptor: function (target, prop) {
      if (prop in target) return Reflect.getOwnPropertyDescriptor(target, prop);
      if (typeof prop === "string" && KNOWN_APP_SERVICE_MANIFEST.names && KNOWN_APP_SERVICE_MANIFEST.names.indexOf(prop) !== -1 && !nullServices.has(prop) && prop !== "desktopRpc") {
        return { enumerable: true, configurable: true, writable: true, value: undefined };
      }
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
      if (!cachedManagersTarget) {
        explicitServices.appServerManagers = createAppServerManagersTarget(cw);
      }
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
