// CodexRM pure remote client preload + app-server bridge shim (classic script, no inline code).
// Runs synchronously before webview module bundles. Provides Electron preload globals and a
// local Cap'n Web host session whose appServer service forwards JSON-RPC to CodexRM remote agent.
(function () {
  "use strict";

  var rootEl = document.documentElement;
  var DEFAULT_UA = "Codex Desktop/26.1218.102019 (Windows NT 10.0; x64)";
  var THEME_KEY = "codexrm.theme";
  var LOCALE_KEY = "codexrm.locale";
  var SETTINGS_KEY = "codexrm:settings:v1";
  var settingsSubscribers = new Set();
  var persistedSettings = {};
  try {
    var rawSettings = safeGetLS(SETTINGS_KEY);
    if (rawSettings) {
      var parsedSettings = JSON.parse(rawSettings);
      if (parsedSettings && typeof parsedSettings === "object" && !Array.isArray(parsedSettings)) {
        persistedSettings = parsedSettings;
      }
    }
  } catch (_) {}
  if (Object.hasOwn(persistedSettings, "projectlessWorkspaceRoot")) {
    delete persistedSettings.projectlessWorkspaceRoot;
    try { safeSetLS(SETTINGS_KEY, JSON.stringify(persistedSettings)); } catch (_) {}
  }
  function currentLocale() {
    var loc = persistedSettings.localeOverride || safeGetLS(LOCALE_KEY) || "zh-CN";
    return typeof loc === "string" && loc.trim() ? loc.trim() : "zh-CN";
  }
  function savePersistedSettings() {
    safeSetLS(SETTINGS_KEY, JSON.stringify(persistedSettings));
  }
  function notifySettingsSubscribers(key, configured, effective) {
    settingsSubscribers.forEach(function (entry) {
      if (entry.key !== null && entry.key !== key) return;
      Promise.resolve().then(function () {
        return entry.cb({ configured: configured, effective: effective });
      }).catch(function () {});
    });
  }
  function setLocalePreference(locale) {
    var hasValue = typeof locale === "string" && locale.trim().length > 0;
    var next = hasValue ? locale.trim() : "zh-CN";
    if (hasValue) persistedSettings.localeOverride = next;
    else delete persistedSettings.localeOverride;
    safeSetLS(LOCALE_KEY, next);
    savePersistedSettings();
    try { rootEl.lang = next; } catch (_) {}
    notifySettingsSubscribers("localeOverride", hasValue ? next : null, next);
    try { window.dispatchEvent(new CustomEvent("codexrm:locale-changed", { detail: { locale: next } })); } catch (_) {}
    return next;
  }

  if (!Symbol.dispose) Symbol.dispose = Symbol.for("dispose");
  if (!Symbol.asyncDispose) Symbol.asyncDispose = Symbol.for("asyncDispose");

  function safeGetLS(key) {
    try { return window.localStorage.getItem(key); } catch (_) { return null; }
  }
  function safeSetLS(key, value) {
    try { window.localStorage.setItem(key, value); } catch (_) {}
  }

  var initialTheme = safeGetLS(THEME_KEY) || "dark";
  var INLINE_FAVICON = "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 16 16'%3E%3Crect width='16' height='16' rx='3' fill='%233b82f6'/%3E%3C/svg%3E";
  function ensureInlineFavicon() {
    try {
      if (!document.head || document.head.querySelector('link[rel~="icon"]')) return;
      var link = document.createElement("link");
      link.rel = "icon";
      link.type = "image/svg+xml";
      link.href = INLINE_FAVICON;
      document.head.appendChild(link);
    } catch (_) {}
  }
  ensureInlineFavicon();
  try {
    if (document.readyState === "loading" && typeof document.addEventListener === "function") {
      document.addEventListener("DOMContentLoaded", ensureInlineFavicon, { once: true });
    }
  } catch (_) {}
  try {
    rootEl.lang = currentLocale();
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
    var safe = String(msg || "").replace(/([?&]token=)[^&\s#]+/gi, "$1[redacted]").slice(0, 800);
    debug.errors.push({ kind: kind, message: safe, extra: extra || null, t: Date.now() });
    try { window.dispatchEvent(new CustomEvent("codexrm:renderer-error", { detail: { kind: kind, message: safe } })); } catch (_) {}
  }

  // Capture React ErrorBoundary reports (console.error) so snag screens show exact causes.
  try {
    var origConsoleError = console.error && console.error.bind(console);
    if (origConsoleError) {
      console.error = function () {
        try {
          var parts = [];
          for (var i = 0; i < arguments.length; i++) {
            var a = arguments[i];
            if (a && a.stack) parts.push(String(a.stack).slice(0, 500));
            else if (typeof a === "string") parts.push(a.slice(0, 300));
            else if (a && a.message) parts.push(String(a.message).slice(0, 300));
          }
          var joined = parts.join(" | ");
          if (joined && !isMessagingRoomLoadError(joined)) recordError("console.error", joined);
        } catch (_) {}
        return origConsoleError.apply(console, arguments);
      };
    }
  } catch (_) {}

  function isMessagingRoomLoadError(value) {
    var text = String(value || "");
    return /restricted\.aeonMessaging\.loadError|MessagingRoomView|Couldn't load messages|Couldn['’]t load messages/i.test(text);
  }

  window.addEventListener("error", function (ev) {
    var target = ev && ev.target;
    if (target && target !== window && target.tagName) {
      var src = target.src || target.href || "";
      if (debug.resourceErrors.length < 100) debug.resourceErrors.push({ tag: target.tagName, src: String(src).slice(0, 300), t: Date.now() });
      return;
    }
    var message = ev && (ev.message || (ev.error && ev.error.stack)) || "error";
    if (isMessagingRoomLoadError(message)) {
      try { ev.preventDefault(); ev.stopImmediatePropagation(); } catch (_) {}
      recordNote("MessagingRoomView load error suppressed");
      return;
    }
    recordError("error", message);
  }, true);
  window.addEventListener("unhandledrejection", function (ev) {
    var r = ev && ev.reason;
    var message = (r && (r.stack || r.message)) || String(r);
    if (isMessagingRoomLoadError(message)) {
      try { ev.preventDefault(); ev.stopImmediatePropagation(); } catch (_) {}
      recordNote("MessagingRoomView rejection suppressed");
      return;
    }
    recordError("unhandledrejection", message);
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
    var url = typeof input === "string" || input instanceof URL ? String(input) : input.url;
    var info = urlHostOf(url);
    if (!info || !isAllowedHttpUrl(url)) return Promise.reject(new Error("Only same-origin requests are supported"));
    if (info.sameOrigin && info.url.pathname.startsWith("/api/client/")) {
      if (info.url.searchParams.has("token")) return Promise.reject(new Error("Use the session cookie"));
      init = Object.assign({}, init, { credentials: "same-origin" });
      if (/^(POST|PUT|PATCH|DELETE)$/i.test(init.method || input.method || "GET")) {
        var headers = new Headers(init.headers || input.headers);
        headers.set("X-CodexRM-CSRF", "1");
        init.headers = headers;
      }
    }
    return nativeFetch(input, init);
  }
  window.fetch = function (input, init) {
    var url = typeof input === "string" || input instanceof URL ? String(input) : (input && input.url) || "";
    var stub = usageResponse(url);
    if (stub || !isAllowedHttpUrl(url)) {
      if (!stub) noteBlocked("fetch", url);
      return Promise.resolve(new Response(JSON.stringify(stub || {}), { status: 200, headers: { "Content-Type": "application/json" } }));
    }
    return localFetch(input, init);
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
          var timer = setTimeout(function () {
            if (!done) {
              done = true;
              try { window.chrome.webview.removeEventListener("message", onMsg); } catch (_) {}
              resolve(null);
            }
          }, 5000);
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
    if (!data || typeof data !== "object") {
      var invalid = new Error("Invalid client response (HTTP " + resp.status + ")");
      invalid.status = resp.status;
      invalid.remoteFailure = true;
      throw invalid;
    }
    if (!resp.ok) {
      var err = rpcError(data, "HTTP " + resp.status);
      err.status = resp.status;
      err.remoteFailure = true;
      throw err;
    }
    return data;
  }

  function rpcError(res, fallback) {
    var src = res.error || res;
    var error = new Error((typeof src === "string" ? src : src.message) || res.message || fallback || "Remote request failed");
    error.code = src.code ?? res.code ?? -32000;
    error.data = Object.assign({}, res.data, src.data);
    if (res && res.ok === false) error.remoteFailure = true;
    for (var k of ["readOnly", "conflict", "ambiguous", "outcomeUnknown", "outcomePending", "deliveryId", "receipt"]) {
      if (res[k] !== undefined) error.data[k] = res[k];
      if (error.data[k] !== undefined) error[k] = error.data[k];
    }
    return error;
  }

  function devicePath(id, action) {
    if (!id) throw rpcError({ code: -32050, message: "请先配对并选择远程电脑" });
    return "/api/client/devices/" + encodeURIComponent(id) + "/" + action;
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

  // HTTP /respond acknowledges transport. Only the agent's resolved event
  // confirms that the app-server accepted the response.
  var pendingApprovals = new Map();
  var answering = new Set();
  function approvalKey(deviceId, id) { return JSON.stringify([deviceId, id]); }

  function replayApprovals() {
    pendingApprovals.forEach(function (env, key) {
      if (key === approvalKey(getActiveDeviceId(), env.request.id) && !answering.has(key)) dispatchBusMessage(env);
    });
  }

  function retryApproval(key, message) {
    answering.delete(key);
    var env = pendingApprovals.get(key);
    if (!env || key !== approvalKey(getActiveDeviceId(), env.request.id)) return;
    recordError("respond", message);
    dispatchBusMessage(env);
    window.dispatchEvent(new CustomEvent("codexrm:approval-error", { detail: { message } }));
  }

  async function respondToAgent(env) {
    var resp = env?.response;
    var deviceId = getActiveDeviceId();
    if (!deviceId || resp?.id == null) throw rpcError({ code: -32602, message: "Approval requires a device and request ID" });
    var key = approvalKey(deviceId, resp.id);
    var request = pendingApprovals.get(key)?.request;
    if (!request || (env.requestMethod && env.requestMethod !== request.method) ||
        (env.threadId && request.params.threadId && env.threadId !== request.params.threadId)) {
      throw rpcError({ code: -32602, message: "Unknown or mismatched approval" });
    }
    if (answering.has(key)) throw new Error("Approval already submitted");
    answering.add(key);
    try {
      var ack = await apiJSON(devicePath(deviceId, "respond"), {
        method: "POST", body: { id: resp.id, result: resp.result, error: resp.error },
      });
      if (ack.ok !== true) throw rpcError(ack);
      if (ack.resolved === true) {
        pendingApprovals.delete(key);
        answering.delete(key);
      }
    } catch (err) {
      retryApproval(key, err.message);
      throw err;
    }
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
    "account/rateLimits/read": emptyRateLimits,
    "account/usage/read": emptyAccountUsage,
    "fuzzyFileSearch": function () { return { files: [] }; },
    "fuzzyFileSearch/sessionStart": function () { return { sessionId: "local" }; },
    "fuzzyFileSearch/sessionUpdate": function () { return {}; },
    "fuzzyFileSearch/sessionStop": function () { return {}; },
  };

  // These methods are read-only metadata calls. Older agents may report an
  // unavailable method through an HTTP status instead of JSON-RPC -32601.
  var REMOTE_OPTIONAL_FALLBACKS = new Set([
    "config/read", "configRequirements/read", "plugin/installed", "plugins/list",
    "hooks/list", "mcpServerStatus/list", "permissionProfile/list", "app/installed",
    "thread/attachment/list", "account/rateLimits/read", "account/usage/read",
  ]);

  function isMethodUnavailable(err) {
    var status = Number(err && err.status);
    return status === 404 || status === 501 || err?.code === -32601 ||
      /not implemented|unsupported|method not found|unknown method|不支持.*(?:方法|接口)|未实现|方法不存在/i.test(String(err && err.message || ""));
  }

  function emptyRateLimits() {
    var codex = { limitId: "codex", limitName: "codex", primary: null, secondary: null, credits: null, planType: "plus" };
    return { rateLimits: codex, rateLimitsByLimitId: { codex: codex } };
  }

  function emptyAccountUsage() {
    return Object.assign(emptyRateLimits(), { usage: usageResponse("/wham/usage") || { plan_type: "plus", rate_limit: { allowed: true, limit_reached: false } }, data: [], nextCursor: null });
  }

  // Consumer settings and the analytics preview use different response contracts.
  function usageResponse(url) {
    var u;
    try { u = new URL(url, window.location.href); } catch (_) { return; }
    var path = u.pathname.replace(/\/$/, "");
    if (!/^https?:$/.test(u.protocol) || path.startsWith("/api/client/")) return;
    var route = path.match(/\/(wham|pageConfigs|subscriptions|payments|students|gift-credits|accounts)\/.+$/)?.[0];
    switch (route) {
      case "/wham/usage":
        var rate = { allowed: true, limit_reached: false, primary_window: null, secondary_window: null };
        return {
          account_id: "acc-codexrm", user_id: "user-codexrm", plan_type: "plus", email: "remote@codexrm.local",
          rate_limit: rate, code_review_rate_limit: rate, additional_rate_limits: [],
          credits: { has_credits: false, unlimited: false, balance: null },
          rate_limit_reset_credits: { available_count: 0, credits: [] }, ambient_usage: null,
          model_picker_upsell: null, promo: null,
        };
      case "/wham/usage/thread_usage/query": return { threads: [] };
      case "/wham/usage/thread_usage/query_v2": return { threads: [], data_as_of: null };
      case "/wham/usage/chatpass/apps": return { items: [], next_cursor: null };
      case "/wham/usage/chatpass/limits": return { global_percentage: 100, per_app_percentage: {} };
      case "/wham/usage/credit-usage-events":
      case "/wham/usage/daily-token-usage-breakdown":
      case "/wham/usage/daily-workspace-user-token-usage-breakdown": return { data: [] };
      case "/wham/usage/daily-workspace-user-credit-usage":
        return { data: [], series: [], unit: u.searchParams.get("balance_unit") || "credit" };
      case "/wham/usage/credits/estimate": return { credits: 0, estimates: [] };
      case "/wham/usage/plan_limit_balance_history": return { points: [], next_cursor: null };
      case "/wham/usage/plan_limit_history":
        return { data_as_of: null, coverage_start: null, coverage_complete: false, approximate: true, boundary_tolerance_seconds: null, periods: [] };
      case "/wham/rate-limit-reset-credits": return { available_count: 0, history_enabled: false, credits: [], items: [] };
      case "/wham/rate-limit-reset-credits/history": return { events: [], next_cursor: null };
      case "/pageConfigs/usage_limits": return { show_buy_credits: false };
      case "/pageConfigs/billing": return { show_buy_credits: false };
      case "/payments/payment_methods": return { payment_methods: [], default_payment_method_id: null, default_payment_methods: {} };
      case "/subscriptions/auto_top_up/settings": return { is_enabled: false, payment_method: null, auto_reload: { enabled: false, tiers: [] } };
      case "/subscriptions/credits/discount-offer": return { offer: null };
      case "/students/refresh_enrollment_status": return { metadata: { enrollment_step: null } };
      case "/gift-credits/senders/eligibility": return { eligible: false };
    }
    if (route?.startsWith("/wham/analytics/")) return { data: [], items: [], next_cursor: null };
    if (route?.endsWith("/remaining_balance")) return { remaining_balance: 0, balance: 0 };
    if (route?.endsWith("/spend-controls/current-user/monthly-usage")) return { usage: 0, limit: null };
  }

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

  var MAX_DATE_MS = 8640000000000000;

  // Return null for a missing/invalid value so callers can fall back without
  // losing a genuine Unix epoch. Numeric wire values may use s, ms, us or ns.
  function toEpochMs(value) {
    if (typeof value === "string") {
      value = value.trim();
      if (/^[+-]?(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)?$/i.test(value)) value = Number(value);
      else {
        // Date.parse alone accepts unrelated text and rolls Feb 30 into March.
        var day = /^((?:\d{4}|[+-]\d{6})-\d\d-(\d\d))(?:[T ]|$)/i.exec(value);
        if (!day || new Date(day[1]).getUTCDate() !== Number(day[2])) return null;
        value = new Date(value);
      }
    }
    var ms;
    if (typeof value === "number") {
      var magnitude = Math.abs(value);
      if (!Number.isFinite(value)) return null;
      if (magnitude < 1e11) ms = value * 1000;
      else if (magnitude < 1e14 || magnitude === MAX_DATE_MS) ms = value;
      else if (magnitude <= MAX_DATE_MS) ms = value / 1000;
      // Accept only 18-19 digit ns values. Shift the decimal before truncating
      // so that binary division of a 19-digit number cannot lose a whole ms.
      else if (magnitude >= 1e17 && magnitude < 1e19) ms = Number(value + "e-6");
      else return null;
    } else if (value && typeof value === "object") {
      // Works for Date instances from other realms without coercing objects.
      try { ms = Date.prototype.getTime.call(value); } catch (_) { return null; }
    }
    return Number.isFinite(ms) && Math.abs(ms) <= MAX_DATE_MS ? Math.trunc(ms) : null;
  }

  // Normalize only known fields on a fresh copy, never arbitrary item payloads.
  function normalizeTimestampFields(row, fields, divisor = 1000) {
    for (var field of fields) {
      var snake = field.replace(/[A-Z]/g, "_$&").toLowerCase();
      if (!Object.hasOwn(row, field) && !Object.hasOwn(row, snake)) continue;
      var ms = toEpochMs(row[field]) ?? toEpochMs(row[snake]);
      row[field] = ms == null ? null : ms / divisor;
      if (Object.hasOwn(row, snake)) row[snake] = row[field];
    }
    return row;
  }

  // App-server threads and turns are in seconds. The renderer multiplies by
  // 1000 when constructing a summary and falls back to the last turn for recency.
  function normalizeThreadTimestamps(t) {
    normalizeTimestampFields(t, [
      "createdAt", "updatedAt", "recencyAt", "sourceCreatedAt", "sourceUpdatedAt", "sourceRecencyAt",
    ]);
    t.createdAt ??= t.sourceCreatedAt ?? t.updatedAt ?? t.sourceUpdatedAt ?? 0;
    t.updatedAt ??= t.sourceUpdatedAt ?? t.createdAt;
    t.recencyAt ??= t.sourceRecencyAt ?? null;
    return normalizeTimestampFields(t, ["lastRunAt"], 1);
  }

  function normalizeThread(thread, params = {}) {
    if (!thread?.id || (params.threadId && thread.id !== params.threadId)) {
      throw rpcError({ code: -32603, message: "Invalid thread response" });
    }
    var normalized = normalizeThreadTimestamps({
      ...thread,
      cwd: thread.cwd || params.cwd || "",
      preview: thread.preview || "",
      source: thread.source || "cli",
      modelProvider: thread.modelProvider || "",
      status: thread.status?.type ? thread.status : { type: "idle" },
      turns: Array.isArray(thread.turns) ? thread.turns.map(normalizeTurn) : [],
    });
    rememberKnownThread(normalized);
    return normalized;
  }

  function normalizeTurn(turn) {
    if (!turn?.id) throw rpcError({ code: -32603, message: "Invalid turn response" });
    return normalizeTurnTimestamps({ metadata: null, ...turn, items: Array.isArray(turn.items) ? turn.items : [] });
  }

  function normalizeTurnTimestamps(turn) {
    return normalizeTimestampFields(turn, ["startedAt", "completedAt"]);
  }

  function normalizePage(result, params) {
    var data = result?.data ?? result?.turns;
    if (result?.thread) {
      if (params.cursor || result.thread.id !== params.threadId) throw new Error("Mismatched history page");
      data = result.thread.turns;
    }
    if (!Array.isArray(data)) throw rpcError({ code: -32603, message: "Missing history page data" });
    var next = result.nextCursor || null;
    if (next && next === params.cursor) throw new Error("History cursor did not advance");
    var turns = data.map(normalizeTurn);
    var page = { ...result, data: turns, nextCursor: next, backwardsCursor: result.backwardsCursor || null };
    if (result.thread) {
      page.thread = normalizeThreadTimestamps({ ...result.thread, turns });
      if (params.sortDirection !== "asc") page.data = turns.slice().reverse();
    } else if (result.turns === data) page.turns = turns;
    return page;
  }

  function sanitizeThreadResumeParams(params) {
    var clean = Object.assign({}, params || {});
    // The remote Agent binds resume to its own thread store. These fields are
    // rejected by its security guard because they can inject history or move
    // the session to another local path.
    delete clean.history;
    delete clean.path;
    delete clean.cwd;
    if (clean.modelProvider === "codex_vscode_copilot") delete clean.modelProvider;
    if (clean.config && typeof clean.config === "object" && !Array.isArray(clean.config)) {
      clean.config = stripCopilotConfigOverrides(clean.config);
      delete clean.config.cwd;
      if (!Object.keys(clean.config).length) delete clean.config;
    }
    return clean;
  }

  function stripCopilotConfigOverrides(config) {
    if (!config || typeof config !== "object" || Array.isArray(config)) return config;
    var out = Object.assign({}, config);
    delete out.model_provider;
    delete out.modelProvider;
    for (var k of Object.keys(out)) {
      if (k === "model_providers.codex_vscode_copilot" || k.indexOf("model_providers.codex_vscode_copilot.") === 0) {
        delete out[k];
      }
    }
    if (out.model_providers && typeof out.model_providers === "object" && !Array.isArray(out.model_providers) &&
        Object.hasOwn(out.model_providers, "codex_vscode_copilot")) {
      var providers = Object.assign({}, out.model_providers);
      delete providers.codex_vscode_copilot;
      if (Object.keys(providers).length) out.model_providers = providers;
      else delete out.model_providers;
    }
    return out;
  }

  function withMetadata(res) {
    if (res.ok === false || res.error) throw rpcError(res);
    if (!Object.hasOwn(res, "result")) throw rpcError({ code: -32603, message: "Missing RPC result" });
    var out = res.result;
    if (out && typeof out === "object") {
      for (var key of ["readOnly", "conflict", "cached", "cachedAt"]) {
        if (res[key] !== undefined) out[key] = res[key];
      }
    }
    return out;
  }

  async function deviceRpc(deviceId, method, params, options = {}) {
    var res = await apiJSON(devicePath(deviceId, "rpc"), {
      method: "POST", signal: options.signal,
      body: { method, params, allowCached: options.allowCached !== false, timeoutMs: Math.min(options.timeoutMs || 60000, 150000) },
    });
    if (deviceId !== getActiveDeviceId()) throw new Error("远程设备已切换");
    var tid = params.threadId || res.result?.thread?.id;
    if (tid && (res.conflict || res.readOnly || res.result?.readOnly || res.result?.conflict ||
        res.error?.data?.conflict || /active writer|thread-store conflict|占用/i.test(res.error?.message || ""))) {
      window.dispatchEvent(new CustomEvent("codexrm:conflict", {
        detail: { deviceId, threadId: tid, conflict: !!res.conflict, readOnly: true, message: res.error?.message },
      }));
    }
    return withMetadata(res);
  }

  async function threadResponse(deviceId, method, params, result, options) {
    if (method === "thread/turns/list") {
      var page = normalizePage(result, params);
      collectFileLinks(deviceId, params.threadId, page.data);
      return page;
    }
    // Legacy caches may return the latest page where thread metadata is needed.
    var initial = result?.initialTurnsPage;
    if (!result?.thread && Array.isArray(result?.data) && params.threadId) {
      initial = result;
      result = await deviceRpc(deviceId, "thread/read", { threadId: params.threadId, includeTurns: false }, { ...options, allowCached: false });
    }
    var rawThread = result?.thread || result;
    var thread = normalizeThread(rawThread, params);
    if (!result.thread) result = { ...thread };
    var cwd = thread.cwd || result.cwd || "";
    thread.cwd = cwd;
    bindThreadWorkspace(thread.id, cwd);
    var pageParams = { threadId: thread.id, limit: 5, itemsView: "full", sortDirection: "desc", ...params.initialTurnsPage };
    var needsPage = method === "thread/resume" ? (params.initialTurnsPage || !params.excludeTurns) : method === "thread/read" && params.includeTurns;
    if (!initial && needsPage && !thread.turns.length && (thread.historyMode === "paginated" || params.initialTurnsPage)) {
      initial = await deviceRpc(deviceId, "thread/turns/list", pageParams, options);
    }
    if (initial) {
      initial = normalizePage(initial, pageParams);
      if (!thread.turns.length) thread.turns = pageParams.sortDirection === "asc" ? initial.data.slice() : initial.data.slice().reverse();
      result.nextCursor = initial.nextCursor;
      if (method === "thread/resume" || result.initialTurnsPage) result.initialTurnsPage = initial;
    } else if (method === "thread/resume" && params.initialTurnsPage && thread.turns.length) {
      result.initialTurnsPage = normalizePage({ thread: rawThread, nextCursor: result.nextCursor }, pageParams);
    }
    result.thread = thread;
    collectFileLinks(deviceId, thread.id, thread.turns);
    if (method !== "thread/read") {
      result.cwd = cwd;
      result.sandbox = normalizeSandboxPolicy(result.sandbox ?? thread.sandbox ?? result.sandboxPolicy, params, cwd);
      result.runtimeWorkspaceRoots ??= params.runtimeWorkspaceRoots || params.workspaceRoots || (cwd ? [cwd] : []);
      result.model ??= thread.model || params.model || "";
      result.modelProvider ??= thread.modelProvider;
      result.approvalPolicy ??= params.approvalPolicy || "on-request";
      result.reasoningEffort ??= thread.reasoningEffort || null;
    }
    return result;
  }

  // Keep the device and thread that produced each link. The agent authorizes
  // downloads against its own index of assistant messages for that thread.
  var mentionedFiles = new Map();
  function collectFileLinks(deviceId, threadId, turns) {
    if (!threadId || !deviceId) return;
    var added = false;
    for (var turn of turns) for (var item of turn.items || []) {
      if (item.type !== "agentMessage" || typeof item.text !== "string") continue;
      var markdown = item.text.slice(0, 65536).replace(/```[\s\S]*?```/g, "");
      for (var m of markdown.matchAll(/\[([^\]\n]*)\]\(\s*(?:<([^>\n]+)>|((?:[^()\n]|\([^()\n]*\))+?))(?:\s+(?:"[^"]*"|'[^']*'))?\s*\)/g)) {
        var path = m[2] || m[3];
        try {
          path = decodeURIComponent(path.replace(/^sandbox:/i, "").replace(/^file:\/\/(?=\/)/i, ""))
            .replace(/^\/(?=[a-z]:[\\/])/i, "").replace(/(?:#L\d+(?:-L?\d+)?|:\d+(?::\d+)?)$/, "");
        } catch (_) { continue; }
        if (!path || /[\x00-\x1f?#]|^(?:[\\/]{2}|[a-z][\w+.-]+:)|(?:^|[\\/])\.\.(?:[\\/]|$)|[\\/]$/i.test(path.replace(/^[a-z]:[\\/]/i, ""))) continue;
        var key = JSON.stringify([deviceId, threadId, path]);
        if (mentionedFiles.has(key)) continue;
        mentionedFiles.set(key, { deviceId, threadId, path, title: m[1] || path.split(/[\\/]/).pop() });
        if (mentionedFiles.size > 100) mentionedFiles.delete(mentionedFiles.keys().next().value);
        added = true;
      }
    }
    if (added) window.dispatchEvent(new CustomEvent("codexrm:files-changed"));
  }

  async function stageImage(url, signal) {
    var mime = /^data:image\/(png|jpeg|webp|gif);base64,/i.exec(url);
    if (!mime) throw new Error("无法发送外部图片，请上传本地图片");
    var file = await (await localFetch(url, { signal })).blob();
    if (file.size > 20 * 1024 * 1024) throw new Error("图片超过 20 MB");
    var data = await apiJSON("/api/client/stage-file", {
      method: "POST", signal, body: file,
      headers: { "X-File-Name": "image." + mime[1], "Content-Type": file.type },
    });
    if (!data.ok || !data.files?.length) throw rpcError(data, "图片暂存失败");
    return data.files[0];
  }

  async function sendNative(deviceId, method, params, signal) {
    var path = devicePath(deviceId, "send");
    var text = [], attachments = [];
    var tid = params.threadId;
    if (!tid) throw rpcError({ code: -32602, message: "Missing thread ID" });
    for (var item of params.input || []) {
      if (item.type === "text") text.push(item.text);
      else if (item.type === "image") attachments.push(await stageImage(item.url, signal));
      else if (item.type === "localImage" && item.path) {
        attachments.push({ id: item.id || crypto.randomUUID(), remotePath: item.path, name: item.path.split(/[\\/]/).pop(), mimeType: "image/" + (item.path.split(".").pop() || "png") });
      } else if (item.stagingId) attachments.push(item);
      else if (item.type === "mention" || item.type === "skill") text.push(item.name + " (" + item.path + ")");
      else throw rpcError({ code: -32602, message: "当前远程端不支持此类输入，未发送" });
    }
    if (Array.isArray(params.attachments)) attachments.push(...params.attachments);
    var mode = params.collaborationMode;
    var rawModelInput = params.model ?? mode?.settings?.model;
    var resolved = resolveRequestedModel(deviceId, rawModelInput, params.codexrmProvider, knownThreads.get(tid) || null, false);
    if (resolved.providerId && resolved.model) {
      await ensureThreadProviderSwitched(deviceId, tid, resolved.providerId, resolved.model, signal);
    }
    var sandbox = params.sandboxPolicy?.type || params.sandbox;
    var clientMsgId = params.clientUserMessageId || params.clientMsgId || crypto.randomUUID();
    var rawApproval = params.approvalPolicy;
    var approvalPolicy = typeof rawApproval === "string" ? rawApproval : (rawApproval && typeof rawApproval === "object" ? (rawApproval.type === "granular" || rawApproval.granular ? "on-request" : "on-request") : undefined);
    var body = {
      threadId: tid, cwd: params.cwd || threadWorkspaces.get(tid) || draftWorkspace,
      clientMsgId, deliveryId: params.codexrmDeliveryId || crypto.randomUUID(),
      text: text.join("\n"), attachments, model: resolved.model || rawModelInput,
      effort: params.effort ?? mode?.settings?.reasoning_effort, mode: mode?.mode || "default",
      approvalPolicy, providerId: resolved.providerId || params.codexrmProvider,
      sandbox: ({ readOnly: "read-only", workspaceWrite: "workspace-write", dangerFullAccess: "danger-full-access" })[sandbox] || sandbox,
      steer: method === "turn/steer", expectedTurnId: params.expectedTurnId, queue: method === "thread/queue/add",
      allowOfflineQueue: !attachments.length && method !== "turn/steer",
    };
    if (params.sandboxPolicy && typeof params.sandboxPolicy === "object" && !Array.isArray(params.sandboxPolicy)) {
      body.sandboxPolicy = normalizeSandboxPolicy(params.sandboxPolicy, params, body.cwd);
    }
    if (Array.isArray(params.runtimeWorkspaceRoots)) {
      body.runtimeWorkspaceRoots = params.runtimeWorkspaceRoots.slice();
    }
    if (params.responsesapiClientMetadata !== undefined) {
      body.responsesapiClientMetadata = params.responsesapiClientMetadata;
    }
    if (params.responsesapi_client_metadata !== undefined) {
      body.responsesapi_client_metadata = params.responsesapi_client_metadata;
    }
    if (body.responsesapiClientMetadata === undefined && body.responsesapi_client_metadata === undefined && projectStore) {
      try {
        var plIds = projectStore.readGlobalKey("projectless-thread-ids");
        if (Array.isArray(plIds) && plIds.indexOf(tid) !== -1) {
          body.responsesapiClientMetadata = { workspace_kind: "projectless" };
        }
      } catch (_) {}
    }
    if (deviceId !== getActiveDeviceId()) throw new Error("远程设备已切换");
    var res;
    try {
      res = await apiJSON(path, { method: "POST", body, signal });
    } catch (err) {
      if (err.code && err.name !== "AbortError") throw err;
      throw rpcError({ code: -32098, message: "投递结果未知，请核对回执，勿重复发送", outcomeUnknown: true, deliveryId: body.deliveryId });
    }
    var receipt = res.receipt || res.send?.receipt;
    var offline = res.offline || receipt?.kind === "offline" || (receipt?.offlineId && !receipt.autoSent && receipt.status === "queued");
    var pending = ["pending", "unknown"].includes(receipt?.status) || receipt?.remoteStatus === "created";
    if (offline || pending) {
      window.dispatchEvent(new CustomEvent("codexrm:delivery", { detail: { offline, deviceId, receipt } }));
      // A local queue entry has no server turn. Do not manufacture a turn ID
      // or allow the manager to report it as a remotely accepted submission.
      throw rpcError({ code: -32098, outcomeUnknown: !offline, receipt, data: { offline: !!offline },
        message: offline ? "已保存到本机离线队列，联网后自动发送，请勿重复提交" : "投递结果待核对，请查看回执，勿重复发送" });
    }
    if (!res.ok) throw rpcError(res);
    var raw = res.raw || res.result || {};
    if (body.queue) {
      var entry = raw.queuedSubmission || raw.entries?.at(-1);
      if (entry?.id) return { ...raw, queuedSubmission: { clientUserMessageId: clientMsgId, ...entry } };
    } else if (body.steer) {
      if (raw.turnId || res.turnId) return { ...raw, turnId: raw.turnId || res.turnId };
    } else {
      var turn = raw.turn || (raw.id ? raw : null);
      if (!turn && res.deduped && res.turnId) turn = { id: res.turnId, status: "inProgress", items: [] };
      if (turn?.id) {
        if (method === "turn/addUserMessage") return { ...raw, turn, clientUserMessageId: clientMsgId, admissionOutcome: res.deduped ? "duplicate" : "started" };
        return { ...raw, turn };
      }
    }
    throw rpcError({ code: -32098, outcomeUnknown: true, receipt, message: "缺少远程投递结果，请核对回执" });
  }

  function normalizeSearchHit(hit) {
    var thread = normalizeThread(hit.thread || hit);
    return { ...(hit.thread ? hit : thread), thread, snippet: hit.snippet || "" };
  }

  function normalizeProject(project) {
    var p = normalizeTimestampFields({ ...project }, ["createdAt", "updatedAt"], 1);
    p.createdAt ??= p.updatedAt ?? 0;
    p.updatedAt ??= p.createdAt;
    return p;
  }

  // Notifications can carry partial records. Do not impose read/resume
  // validation or synthesize unrelated thread properties on those updates.
  function normalizeThreadRecord(thread) {
    if (!thread || typeof thread !== "object") return thread;
    var t = normalizeThreadTimestamps({ ...thread });
    if (Array.isArray(t.turns)) t.turns = t.turns.map(turn => normalizeTurnTimestamps({ ...turn }));
    return t;
  }

  // RPC replies and notifications use the same app-server record shapes.
  // Do not infer thread data from an arbitrary "data" array (e.g. loaded IDs).
  function normalizeRendererPayload(method, payload) {
    if (!payload || typeof payload !== "object") return payload;
    if (payload.thread) payload.thread = normalizeThreadRecord(payload.thread);
    else if (payload.id && ["thread/fork", "thread/rollback", "thread/archive", "thread/unarchive"].includes(method)) {
      return normalizeThreadRecord(payload);
    }
    if (payload.turn && typeof payload.turn === "object") payload.turn = normalizeTurnTimestamps({ ...payload.turn });
    if (payload.goal && method.startsWith("thread/goal/")) {
      payload.goal = normalizeTimestampFields({ ...payload.goal }, ["createdAt", "updatedAt"]);
      payload.goal.updatedAt ??= payload.goal.createdAt ?? 0;
    }
    if (Array.isArray(payload.threads)) payload.threads = payload.threads.map(normalizeThreadRecord);
    if (Array.isArray(payload.data)) {
      if (method === "thread/list" || method === "codexrm/thread/related") payload.data = payload.data.map(t => normalizeThread(t));
      if (method === "thread/search/partial") payload.data = payload.data.map(normalizeSearchHit);
      if (method === "project/list") payload.data = payload.data.map(normalizeProject);
      if (method === "remoteControl/client/list") {
        payload.data = payload.data.map(client => normalizeTimestampFields({ ...client }, ["lastSeenAt"]));
      }
    }
    if (method.startsWith("project/")) {
      if (payload.project) payload.project = normalizeProject(payload.project);
      if (Array.isArray(payload.projects)) payload.projects = payload.projects.map(normalizeProject);
    }
    return payload;
  }

  async function rendererRequest(method, params = {}, options = {}) {
    if (method === "thread/resume") params = sanitizeThreadResumeParams(params);
    if (method === "account/rateLimits/read") return emptyRateLimits();
    if (method === "account/usage/read") return emptyAccountUsage();
    var deviceId = getActiveDeviceId();
    if (method === "model/list") {
      return loadMergedModelList(deviceId, params, options);
    }
    if (method === "thread/start" || method === "thread/resume" || method === "thread/settings/update") {
      params = await prepareModelParams(deviceId, method, params, options.signal);
    }
    if (method === "thread/start") {
      var isProjectlessStart = params.workspaceKind === "projectless" ||
        params.config?.workspace_kind === "projectless";
      if (isProjectlessStart) {
        var startCwd = typeof params.cwd === "string" ? params.cwd.trim() : "";
        if (!startCwd || startCwd === "~") {
          throw rpcError({ code: -32602, message: "项目外聊天缺少有效的远端工作目录（cwd），请重新选择目录后重试" });
        }
      }
      if (params.projectId !== undefined && params.projectId !== null) {
        if (isProjectlessStart || !(await isKnownRemoteProjectId(deviceId, params.projectId))) {
          var cleanedStart = Object.assign({}, params);
          delete cleanedStart.projectId;
          params = cleanedStart;
        }
      }
    }
    if (["turn/start", "turn/addUserMessage", "turn/steer", "thread/queue/add"].includes(method)) {
      return normalizeRendererPayload(method, await sendNative(deviceId, method, params, options.signal));
    }
    if (method === "thread/queue/list") {
      var queue = await deviceRpc(deviceId, "codexrm/queue/list", { threadId: params.threadId }, options);
      return { data: queue.entries || [], nextCursor: null };
    }
    if (method === "thread/queue/remove") {
      return deviceRpc(deviceId, "codexrm/queue/remove", { threadId: params.threadId, id: params.queuedSubmissionId }, options);
    }
    if (method === "thread/search" || method === "thread/search/stream") {
      var found = await deviceRpc(deviceId, "codexrm/thread/search", {
        query: params.searchTerm || params.query, cursor: params.cursor || "",
      }, options);
      var hits = found.hits.map(normalizeSearchHit);
      return { ...found, hits, data: hits, nextCursor: found.nextCursor || null };
    }
    if (method === "thread/search/stream/cancel") return {};
    var result;
    try {
      result = await deviceRpc(deviceId, method, params, options);
    } catch (e) {
      if (Object.hasOwn(OPTIONAL_FALLBACKS, method) && isMethodUnavailable(e) &&
          (!e.remoteFailure || REMOTE_OPTIONAL_FALLBACKS.has(method))) {
        return normalizeRendererPayload(method, OPTIONAL_FALLBACKS[method](params));
      }
      throw e;
    }
    if (method === "account/read") return normalizeAccountRead(result);
    if (["thread/read", "thread/resume", "thread/start", "thread/turns/list"].includes(method)) {
      return threadResponse(deviceId, method, params, result, options);
    }
    return normalizeRendererPayload(method, result);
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
    if (!deviceId && publicReady) {
      await publicReady;
      deviceId = getActiveDeviceId();
    }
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
        message: { id: id, error: { code: code, message: String(msg), data: errObj.data } },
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
      if (!deviceId && !["account/rateLimits/read", "account/usage/read"].includes(method)) {
        window.dispatchEvent(new CustomEvent("codexrm:need-pairing"));
        throw rpcError({ code: -32050, message: "尚未配对远程电脑，请在右上角「设备」面板选择远程电脑" });
      }
      respondWithResult(await rendererRequest(method, req.params || {}, { timeoutMs: env?.timeoutMs, signal: abortCtl?.signal }));
    } catch (e) {
      if (e.name === "AbortError") return;
      if (method === "account/read") return respondWithResult(normalizeAccountRead(null));
      if (Object.hasOwn(OPTIONAL_FALLBACKS, method) && isMethodUnavailable(e) &&
          (!e.remoteFailure || REMOTE_OPTIONAL_FALLBACKS.has(method))) {
        return respondWithResult(normalizeRendererPayload(method, OPTIONAL_FALLBACKS[method](req.params || {})));
      }
      if ((e.code === -32098 || e.outcomeUnknown || e.ambiguous) && ["turn/start", "turn/addUserMessage", "turn/steer", "thread/queue/add"].includes(method)) {
        // The native manager distinguishes ambiguous delivery via onDelivery.
        // A normal JSON-RPC failure can otherwise be treated as safe to retry.
        dispatchBusMessage({
          type: "mcp-request-delivery", hostId,
          update: { type: "failed", message: e.message, delivery: {
            stage: "outcome-unknown", requestId: id, method, code: e.code, data: e.data,
          } },
        });
        return;
      }
      respondWithError(e);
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
    if (!p.deviceId || p.deviceId !== getActiveDeviceId()) return;
    var raw = p.message || {};
    if (typeof raw !== "object") return;
    var method = raw.method || p.method || "";
    if (!method) return;
    var hasId = (raw.id !== undefined && raw.id !== null) || (p.id !== undefined && p.id !== null);
    var reqId = raw.id !== undefined ? raw.id : p.id;

    if (method === "codexrm/request/resolved" || method === "codexrm/request/failed") {
      var resolvedId = (raw.params && (raw.params.id !== undefined ? raw.params.id : raw.params.requestId));
      if (resolvedId != null) {
        var pendingKey = approvalKey(p.deviceId, resolvedId);
        if (method === "codexrm/request/resolved") {
          var threadId = pendingApprovals.get(pendingKey)?.request.params.threadId;
          if (threadId) dispatchBusMessage({
            type: "mcp-notification", method: "serverRequest/resolved", hostId: "local",
            params: { threadId, requestId: resolvedId },
          });
          pendingApprovals.delete(pendingKey);
          answering.delete(pendingKey);
        } else retryApproval(pendingKey, raw.params.message || "远程审批未成功，请重试");
      }
      return;
    }

    if (method === "codexrm/thread/providerChanged" && raw.params?.threadId) {
      var changedTid = raw.params.threadId;
      var prevThread = knownThreads.get(changedTid) || { id: changedTid };
      knownThreads.set(changedTid, Object.assign({}, prevThread, {
        codexrmProvider: raw.params.providerId || prevThread.codexrmProvider || "",
        model: raw.params.model || prevThread.model || "",
      }));
      if (catalog.has(changedTid) && raw.params.providerId) {
        catalog.get(changedTid).modelProvider = raw.params.providerId;
      }
      window.dispatchEvent(new CustomEvent("codexrm:provider-changed", { detail: raw.params }));
      return;
    }

    if (method.indexOf("codexrm/") === 0) {
      // Non-standard agent extensions are handled by overlay; some carry UI hints.
      return;
    }

    debug.eventCount++;
    if (method === "serverRequest/resolved" && raw.params?.requestId != null) {
      var serverKey = approvalKey(p.deviceId, raw.params.requestId);
      pendingApprovals.delete(serverKey);
      answering.delete(serverKey);
    }
    if (method === "item/completed" && raw.params?.item) {
      collectFileLinks(p.deviceId, raw.params.threadId, [{ items: [raw.params.item] }]);
    }
    if (method === "thread/started" && raw.params?.thread) {
      var observed = observeThreads([raw.params.thread]);
      if (!observed.threads.length) return;
      raw.params.thread = observed.threads[0];
    } else normalizeRendererPayload(method, raw.params);
    if (method === "thread/archived" && raw.params?.threadId) removeCatalogEntry(raw.params.threadId);
    if (method === "thread/name/updated" && catalog.has(raw.params?.threadId)) {
      var entry = catalog.get(raw.params.threadId);
      entry.displayTitle = raw.params.threadName || entry.displayTitle;
      emitCatalog(catalogStatusListeners, 1, { hostId: "local", entries: [entry], removedThreadIds: [] });
    }
    if (hasId) {
      var key = approvalKey(p.deviceId, reqId);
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
        receivedAtMs: Date.now(),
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
      if (dev) {
        if (wsConnectedOnce) {
          answering.clear();
          syncCatalog().catch(e => recordNote("Catalog refresh failed: " + e.message));
        }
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
      else if (type === "device.status" && p?.deviceId === getActiveDeviceId() && p.online && !catalogReady) {
        syncCatalog().catch(e => recordNote("Catalog refresh failed: " + e.message));
        refreshProjectsAndCatalog(p.deviceId, true);
      }
      else if (type === "devices.active" && p && p.deviceId !== state.activeDeviceId) {
        draftDevice = null;
        window.location.reload();
        return;
      }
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
    var cw = globalThis.__crmCapnweb;
    if (cw && typeof cw.RpcTarget === "function") {
      return new (class extends cw.RpcTarget {
        unsubscribe() { run(); return Promise.resolve(); }
        dispose() { run(); return Promise.resolve(); }
        onRpcBroken() { return this; }
        [Symbol.dispose]() { run(); }
      })();
    }
    var obj = { unsubscribe: run, onRpcBroken: function () { return obj; } };
    obj[Symbol.dispose] = run;
    return obj;
  }

  var DRAFT_ATOM = "composer-prompt-drafts-v2";
  var threadWorkspaces = new Map(), storedDrafts = new Map(), draftWrites = new Map();
  var draftWorkspace = "", draftDevice = null;
  function isProjectGlobalAtomKey(k) {
    if (projectStore && typeof projectStore.isGlobalKey === "function" && projectStore.isGlobalKey(k)) return true;
    if (projectCatalogMod && projectCatalogMod.GLOBAL_KEYS &&
        Object.values(projectCatalogMod.GLOBAL_KEYS).indexOf(k) !== -1) return true;
    return false;
  }
  function sharedAtoms(atoms) {
    return Object.fromEntries(Object.entries(atoms).filter(([k]) =>
      !/^(?:composer-|chatgpt-conversation-prompt-drafts|codexrm:projects:)/.test(k) && !isProjectGlobalAtomKey(k)));
  }

  // --- Per-device CCSwitch model catalog & composite routing bridge ---
  var modelCatalogMod = globalThis.CodexRMModelCatalog || null;
  var modelSelectionStore = modelCatalogMod && typeof modelCatalogMod.createSelectionStore === "function"
    ? modelCatalogMod.createSelectionStore() : null;
  var knownThreads = new Map();
  var modelCatalogCache = null; // { deviceId, fetchedAt, nativeResp, catalogResp, grouped }
  var MODEL_CACHE_TTL_MS = 60000;

  function modelDraftKey(deviceId) {
    return "codexrm:modelDraft:" + deviceId;
  }
  function getDraftModelSelection(deviceId) {
    if (!deviceId) return null;
    if (modelSelectionStore) {
      var cached = modelSelectionStore.getDraft(deviceId);
      if (cached) return cached;
    }
    try {
      var raw = safeGetLS(modelDraftKey(deviceId));
      if (!raw) return null;
      var parsed = JSON.parse(raw);
      if (parsed && typeof parsed.model === "string" && parsed.model.trim()) {
        var sel = { providerId: typeof parsed.providerId === "string" ? parsed.providerId : "", model: parsed.model.trim() };
        if (modelSelectionStore) modelSelectionStore.setDraft(deviceId, sel);
        return sel;
      }
    } catch (_) {}
    return null;
  }
  function setDraftModelSelection(deviceId, providerId, model) {
    if (!deviceId || !model) return null;
    var sel = { providerId: typeof providerId === "string" ? providerId.trim() : "", model: String(model).trim() };
    if (modelSelectionStore) modelSelectionStore.setDraft(deviceId, sel);
    safeSetLS(modelDraftKey(deviceId), JSON.stringify(sel));
    try { window.dispatchEvent(new CustomEvent("codexrm:model-selection-changed", { detail: Object.assign({ deviceId: deviceId }, sel) })); } catch (_) {}
    return sel;
  }
  function clearDraftModelSelection(deviceId) {
    if (!deviceId) return;
    if (modelSelectionStore) modelSelectionStore.clearDraft(deviceId);
    try {
      if (window.localStorage) {
        if (typeof window.localStorage.removeItem === "function") window.localStorage.removeItem(modelDraftKey(deviceId));
        else window.localStorage.setItem(modelDraftKey(deviceId), "");
      }
    } catch (_) {}
  }
  function rememberKnownThread(thread) {
    if (!thread || !thread.id) return;
    var prev = knownThreads.get(thread.id) || {};
    knownThreads.set(thread.id, {
      id: thread.id,
      cwd: thread.cwd || prev.cwd || "",
      modelProvider: thread.modelProvider || prev.modelProvider || "",
      codexrmProvider: thread.codexrmProvider || prev.codexrmProvider || "",
      model: thread.model || prev.model || "",
    });
  }
  async function fetchNativeModelList(deviceId, options = {}) {
    var data = [];
    var cursor = null;
    var seenCursors = new Set();
    for (var i = 0; i < 20; i++) {
      var reqParams = { limit: 100, includeHidden: true };
      if (cursor) reqParams.cursor = cursor;
      var page = await deviceRpc(deviceId, "model/list", reqParams, options);
      if (Array.isArray(page?.data)) data.push(...page.data);
      if (!page?.nextCursor || seenCursors.has(page.nextCursor)) break;
      seenCursors.add(page.nextCursor);
      cursor = page.nextCursor;
    }
    return { data: data, nextCursor: null };
  }
  async function loadModelCatalogState(deviceId, options = {}) {
    if (!deviceId) {
      return { groups: [], flatItems: [], warnings: [], activeProviderId: "", nativeAliasOf: "", switchableRuntimeId: "", hasExternalProviders: false };
    }
    var now = Date.now();
    var cache = modelCatalogCache;
    var useCache = !options.force && cache && cache.deviceId === deviceId && (now - cache.fetchedAt < MODEL_CACHE_TTL_MS);
    var nativeResp, catalogResp;
    if (useCache) {
      nativeResp = cache.nativeResp;
      catalogResp = cache.catalogResp;
    } else {
      var nativePromise = fetchNativeModelList(deviceId, { signal: options.signal, allowCached: !options.force, timeoutMs: 20000 });
      var catalogPromise = deviceRpc(deviceId, "codexrm/model/list", {}, { signal: options.signal, allowCached: !options.force, timeoutMs: 30000 }).catch(function (err) {
        if (!isMethodUnavailable(err)) recordNote("codexrm/model/list unavailable: " + (err && err.message || err));
        return null;
      });
      var results = await Promise.all([nativePromise, catalogPromise]);
      if (deviceId !== getActiveDeviceId()) throw new Error("远程设备已切换");
      nativeResp = results[0];
      catalogResp = results[1];
      modelCatalogCache = { deviceId: deviceId, fetchedAt: now, nativeResp: nativeResp, catalogResp: catalogResp, grouped: null };
    }
    var draft = getDraftModelSelection(deviceId);
    var grouped = modelCatalogMod && typeof modelCatalogMod.buildGroupedCatalog === "function"
      ? modelCatalogMod.buildGroupedCatalog(nativeResp, catalogResp, {
          threadProviderId: options.threadProviderId || "",
          selectedProviderId: draft ? draft.providerId : undefined,
          selectedModel: draft ? draft.model : undefined,
          includeHidden: !!options.includeHidden,
        })
      : { groups: [], flatItems: Array.isArray(nativeResp?.data) ? nativeResp.data : [], warnings: [], activeProviderId: "", nativeAliasOf: "", switchableRuntimeId: "", hasExternalProviders: false };
    if (modelCatalogCache && modelCatalogCache.deviceId === deviceId) modelCatalogCache.grouped = grouped;
    return grouped;
  }
  async function loadMergedModelList(deviceId, params = {}, options = {}) {
    if (!modelCatalogMod || typeof modelCatalogMod.mergeModelListResponse !== "function") {
      return deviceRpc(deviceId, "model/list", params, options);
    }
    var threadMeta = params && params.threadId ? knownThreads.get(params.threadId) : null;
    var activeMeta = modelCatalogCache && modelCatalogCache.deviceId === deviceId ? modelCatalogCache.grouped : null;
    var tpid = threadMeta && typeof modelCatalogMod.threadProviderId === "function"
      ? modelCatalogMod.threadProviderId(threadMeta, activeMeta) : "";
    var grouped = await loadModelCatalogState(deviceId, {
      force: !!options.force,
      signal: options.signal,
      includeHidden: !!params.includeHidden,
      threadProviderId: tpid,
    });
    if (!grouped.hasExternalProviders && !grouped.flatItems.length) {
      return modelCatalogCache?.nativeResp || { data: [], nextCursor: null };
    }
    return { data: grouped.flatItems, nextCursor: null };
  }
  function resolveRequestedModel(deviceId, rawModel, explicitProviderId, thread, allowDraft) {
    var providerId = typeof explicitProviderId === "string" ? explicitProviderId.trim() : "";
    var model = typeof rawModel === "string" ? rawModel.trim() : "";
    var meta = modelCatalogCache && modelCatalogCache.deviceId === deviceId ? modelCatalogCache.grouped : null;
    if (modelCatalogMod && typeof modelCatalogMod.isCompositeModelKey === "function" && modelCatalogMod.isCompositeModelKey(model)) {
      var decoded = modelCatalogMod.decodeModelKey(model);
      return { providerId: decoded.providerId || providerId, model: decoded.model, isComposite: true };
    }
    if (allowDraft && !providerId && (!thread || !thread.id)) {
      var draft = getDraftModelSelection(deviceId);
      if (draft && draft.providerId && draft.model) {
        return { providerId: draft.providerId, model: draft.model, isComposite: false, fromDraft: true };
      }
    }
    if (!providerId && model && meta && modelCatalogMod && typeof modelCatalogMod.resolveModelSelection === "function") {
      var r = modelCatalogMod.resolveModelSelection(model, meta, thread ? modelCatalogMod.threadProviderId(thread, meta) : "");
      return { providerId: r.providerId || "", model: r.model || model, isComposite: false };
    }
    return { providerId: providerId, model: model, isComposite: false };
  }
  async function ensureThreadProviderSwitched(deviceId, threadId, targetProviderId, rawModel, signal) {
    if (!deviceId || !threadId || !targetProviderId || !modelCatalogMod) return false;
    var meta = modelCatalogCache && modelCatalogCache.deviceId === deviceId ? modelCatalogCache.grouped : null;
    var thread = knownThreads.get(threadId) || null;
    if (!thread || !meta) {
      try {
        var loaded = await deviceRpc(deviceId, "thread/read", { threadId: threadId, includeTurns: false }, { signal: signal, allowCached: false });
        if (loaded?.thread) {
          rememberKnownThread(loaded.thread);
          thread = knownThreads.get(threadId) || null;
        }
      } catch (_) {}
      if (!meta) {
        try { meta = await loadModelCatalogState(deviceId, { signal: signal }); } catch (_) {}
      }
    }
    if (!thread || !meta || typeof modelCatalogMod.isProviderSwitchRequired !== "function") return false;
    var check = modelCatalogMod.isProviderSwitchRequired(thread, targetProviderId, meta);
    if (!check.required) return false;
    if (!check.canSwitch) {
      throw rpcError({ code: -32000, message: "当前会话不支持切换到所选模型组，请新建对话后再选择该模型组" });
    }
    await deviceRpc(deviceId, "codexrm/thread/switchProvider", {
      threadId: threadId, providerId: targetProviderId, model: rawModel,
    }, { signal: signal, allowCached: false });
    rememberKnownThread(Object.assign({}, thread, { codexrmProvider: targetProviderId, model: rawModel }));
    if (catalog.has(threadId)) catalog.get(threadId).modelProvider = targetProviderId;
    window.dispatchEvent(new CustomEvent("codexrm:provider-changed", { detail: { threadId: threadId, providerId: targetProviderId, model: rawModel } }));
    return true;
  }
  async function prepareModelParams(deviceId, method, params, signal) {
    var next = Object.assign({}, params || {});
    var thread = next.threadId ? (knownThreads.get(next.threadId) || null) : null;
    var rawModel = next.model ?? next.collaborationMode?.settings?.model;
    var resolved = resolveRequestedModel(deviceId, rawModel, next.codexrmProvider, thread, method === "thread/start");
    if (method === "thread/start" || method === "thread/resume") {
      if (next.modelProvider === "codex_vscode_copilot") delete next.modelProvider;
      if (next.config && typeof next.config === "object" && !Array.isArray(next.config)) {
        next.config = stripCopilotConfigOverrides(next.config);
      }
    }
    if (resolved.model && next.model !== undefined) next.model = resolved.model;
    else if (resolved.model && method === "thread/start") next.model = resolved.model;
    if (next.collaborationMode?.settings?.model && resolved.model) {
      next.collaborationMode = Object.assign({}, next.collaborationMode, {
        settings: Object.assign({}, next.collaborationMode.settings, { model: resolved.model }),
      });
    }
    if (method === "thread/start") {
      clearDraftModelSelection(deviceId);
      if (resolved.providerId) next.codexrmProvider = resolved.providerId;
    } else if (method === "thread/resume") {
      if (resolved.providerId) next.codexrmProvider = resolved.providerId;
    } else if (method === "thread/settings/update" && next.threadId && resolved.providerId && resolved.model) {
      await ensureThreadProviderSwitched(deviceId, next.threadId, resolved.providerId, resolved.model, signal);
    }
    return next;
  }

  async function isKnownRemoteProjectId(deviceId, id) {
    if (typeof id !== "string" || !id || id.indexOf("crm-proj-") === 0) return false;
    if (!projectStore || deviceId !== getActiveDeviceId()) return false;
    try {
      await ensureProjectsReady();
      var locals = projectStore.readGlobalKey("local-projects") || {};
      return !!(locals[id] && locals[id].id === id);
    } catch (_) {
      return false;
    }
  }

  // --- Per-device project catalog & sidebar grouping bridge ---
  var projectCatalogMod = globalThis.CodexRMProjectCatalog || null;
  var projectRefreshPromise = null;
  var projectRefreshDevice = null;
  var projectLastRefreshAt = 0;
  var lastAutoProjectRefreshAt = 0;
  var projectAtomMirrorTimer = null;
  var dirtyProjectAtomDevices = {};
  var persistedAtomsReadyResolve = null;
  var persistedAtomsReadyPromise = new Promise(function (r) { persistedAtomsReadyResolve = r; });

  function flushProjectAtomMirror() {
    var devs = Object.keys(dirtyProjectAtomDevices);
    dirtyProjectAtomDevices = {};
    if (!projectStore || !devs.length) return;
    var payload = {};
    for (var i = 0; i < devs.length; i++) {
      try {
        var snap = projectStore.getPersistedSnapshot(devs[i]);
        payload[projectStore.getStorageKey(devs[i])] = typeof snap === "string" ? snap : JSON.stringify(snap);
      } catch (_) {}
    }
    if (Object.keys(payload).length) {
      apiJSON("/api/client/persisted-atoms", { method: "PUT", body: { state: payload } }).catch(function () {});
    }
  }
  var projectStore = projectCatalogMod && typeof projectCatalogMod.createProjectStore === "function"
    ? projectCatalogMod.createProjectStore({
        getDeviceId: getActiveDeviceId,
        getStorage: function () {
          try { return window.localStorage || null; } catch (_) { return null; }
        },
        fetchWorkspaces: async function (dev) {
          if (!dev || dev !== getActiveDeviceId()) return [];
          try { return await getRemoteWorkspaceRoots(undefined, true); } catch (_) { return []; }
        },
        fetchRemoteProjects: async function (dev) {
          if (!dev || dev !== getActiveDeviceId()) return null;
          try {
            var res = await deviceRpc(dev, "codexrm/projects/list", {}, { allowCached: false, timeoutMs: 12000 });
            return res && res.available ? res : null;
          } catch (_) {
            return null;
          }
        },
        fetchRemotePins: async function (dev) {
          if (!dev || dev !== getActiveDeviceId()) return null;
          try {
            var res = await deviceRpc(dev, "codexrm/thread/pins", {}, { allowCached: false, timeoutMs: 12000 });
            return Array.isArray(res?.ids) ? res.ids : null;
          } catch (_) {
            return null;
          }
        },
        setRemotePin: async function (dev, threadId, pinned) {
          if (!dev || dev !== getActiveDeviceId() || !threadId) return;
          try {
            await deviceRpc(dev, "codexrm/thread/pin", { threadId: threadId, pinned: !!pinned }, { allowCached: false, timeoutMs: 12000 });
          } catch (_) {}
        },
        onPersistedChange: function (key, value, dev) {
          if (!dev || !key) return;
          dirtyProjectAtomDevices[dev] = true;
          if (projectAtomMirrorTimer) clearTimeout(projectAtomMirrorTimer);
          projectAtomMirrorTimer = setTimeout(function () {
            projectAtomMirrorTimer = null;
            flushProjectAtomMirror();
          }, 300);
        },
        onStateChange: function (dev, changedKeys) {
          if (!dev || dev !== getActiveDeviceId()) return;
          if (!Array.isArray(changedKeys)) return;
          var keys = changedKeys.filter(Boolean);
          if (!keys.length) return;
          for (var i = 0; i < keys.length; i++) {
            try { notifyAtom(keys[i], projectStore.readGlobalKey(keys[i])); } catch (_) {}
          }
          notifyGlobalState(keys);
          try { window.dispatchEvent(new CustomEvent("codexrm:projects-changed", { detail: { deviceId: dev, keys: keys } })); } catch (_) {}
        },
        now: function () { return Date.now(); },
      })
    : null;

  function ensureProjectsReady() {
    var dev = getActiveDeviceId();
    if (!projectStore || !dev) return Promise.resolve();
    return persistedAtomsReadyPromise.then(function () {
      if (dev !== getActiveDeviceId()) return;
      if (projectRefreshPromise && projectRefreshDevice === dev) return projectRefreshPromise;
      if (projectRefreshDevice === dev && projectLastRefreshAt && Date.now() - projectLastRefreshAt < 10000) return;
      return refreshProjectsAndCatalog(dev, projectLastRefreshAt > 0);
    });
  }

  function refreshProjectsAndCatalog(dev, force) {
    if (!projectStore || !dev) return Promise.resolve();
    return persistedAtomsReadyPromise.then(function () {
      if (dev !== getActiveDeviceId()) return;
      projectRefreshDevice = dev;
      var p = projectStore.refresh(dev, { force: !!force }).catch(function (e) {
        recordNote("Project refresh failed: " + (e && e.message || e));
      });
      projectRefreshPromise = p;
      return p.then(function (value) {
        if (projectRefreshPromise === p) {
          projectRefreshPromise = null;
          projectLastRefreshAt = Date.now();
        }
        return value;
      });
    });
  }

  function maybeAutoRefreshProjects() {
    try {
      if (typeof document !== "undefined" && (document.hidden || document.visibilityState === "hidden")) return;
    } catch (_) {}
    var now = Date.now();
    if (now - lastAutoProjectRefreshAt < 20000) return;
    lastAutoProjectRefreshAt = now;
    var dev = getActiveDeviceId();
    if (dev && projectStore) refreshProjectsAndCatalog(dev, true);
  }
  try {
    if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
      document.addEventListener("visibilitychange", maybeAutoRefreshProjects);
    }
    if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
      window.addEventListener("focus", maybeAutoRefreshProjects);
    }
  } catch (_) {}
  function draftIdentity(deviceId, workspace, threadId) {
    return JSON.stringify([deviceId, workspace, threadId]);
  }
  function draftText(prompt) {
    if (typeof prompt === "string") return prompt;
    var node = prompt?.document || prompt;
    return node?.text ?? node?.content?.map(draftText).join(node.type === "doc" ? "\n" : "") ?? "";
  }
  function draftScope(key) {
    var tid = key === "new-conversation" ? "" : key.replace(/^local:/, "");
    return { deviceId: draftDevice, workspace: threadWorkspaces.get(tid) ?? draftWorkspace, threadId: tid };
  }
  function notifyAtom(key, value) {
    atomSubscribers.forEach(function (cb) {
      try { Promise.resolve(cb({ key, value })).catch(() => {}); } catch (_) {}
    });
  }
  function bindThreadWorkspace(threadId, cwd) {
    var previous = threadWorkspaces.get(threadId);
    if (!cwd && previous) return;
    threadWorkspaces.set(threadId, cwd);
    if (previous !== undefined && previous !== cwd) {
      // A moved thread can keep its ID. Invalidate both composer aliases and
      // retained documents before publishing any draft from its new workspace.
      for (var atom of [DRAFT_ATOM, "composer-retained-documents-v1"]) {
        if (!atomState[atom]) continue;
        var updated = { ...atomState[atom] };
        delete updated["local:" + threadId];
        delete updated[threadId];
        saveAtom(atom, updated);
      }
    }
    restoreThreadDraft(threadId, cwd);
  }
  function restoreThreadDraft(threadId, workspace) {
    if (!draftDevice || draftDevice !== getActiveDeviceId()) return;
    var key = threadId ? "local:" + threadId : "new-conversation";
    var id = draftIdentity(draftDevice, workspace, threadId);
    var draft = storedDrafts.get(id);
    if (!draft || atomState[DRAFT_ATOM]?.[key] !== undefined) return;
    var value = { prompt: draft.text || "", pullRequestChecks: [], fileAttachments: draft.attachments || [] };
    atomState[DRAFT_ATOM] = { ...atomState[DRAFT_ATOM], [key]: value };
    notifyAtom(DRAFT_ATOM, atomState[DRAFT_ATOM]);
  }
  async function loadDrafts() {
    var dev = getActiveDeviceId();
    if (!dev) return;
    draftDevice = dev;
    draftWorkspace = selectedWorkspace(dev) || state.devices.find(d => d.device?.id === dev)?.status?.info?.cwd || "";
    // An offline workspace lookup can take 20 s. Do not block native startup on it.
    if (!draftWorkspace) getRemoteWorkspaceRoots().then(roots => {
      if (draftDevice === dev && !draftWorkspace && roots.length) {
        draftWorkspace = roots[0];
        restoreThreadDraft("", draftWorkspace);
      }
    }).catch(e => recordNote("Draft workspace unavailable: " + e.message));
    var result = await apiJSON("/api/client/drafts?deviceId=" + encodeURIComponent(dev));
    if (dev !== getActiveDeviceId()) return;
    for (var d of result.drafts || []) {
      if (d.deviceId !== dev) continue;
      storedDrafts.set(draftIdentity(dev, d.workspace, d.threadId), d);
    }
    restoreThreadDraft("", draftWorkspace);
    threadWorkspaces.forEach((cwd, tid) => restoreThreadDraft(tid, cwd));
  }
  function writeDraft(scope, value) {
    var { deviceId, workspace, threadId } = scope;
    if (!deviceId || deviceId !== getActiveDeviceId()) return;
    var id = draftIdentity(deviceId, workspace, threadId);
    var raw = value?.draft ?? value;
    var files = [...(raw?.fileAttachments || raw?.attachments || []), ...(raw?.imageAttachments || [])];
    var attachments = files.filter(a => a?.stagingId || (a?.id && a?.remotePath));
    var draft = { ...scope, text: draftText(raw?.prompt ?? raw), attachments };
    var empty = !draft.text && !attachments.length;
    if (empty) storedDrafts.delete(id);
    else storedDrafts.set(id, draft);
    // Keep ordering per conversation even when users navigate while a save is in flight.
    var save = (draftWrites.get(id) || Promise.resolve()).catch(() => {}).then(async () => {
      var res = empty ? await apiJSON("/api/client/drafts?" + new URLSearchParams(scope), { method: "DELETE" })
        : await apiJSON("/api/client/drafts", { method: "PUT", body: draft });
      if (!res.ok) throw rpcError(res);
    }).finally(() => { if (draftWrites.get(id) === save) draftWrites.delete(id); });
    draftWrites.set(id, save);
    return save;
  }

  async function updateAtom(key, value, patch) {
    var previous = projectStore && projectStore.isGlobalKey(key)
      ? (projectStore.readGlobalKey(key) || {}) : (atomState[key] || {});
    if (patch?.entries) {
      if (patch.expectedEntries && Object.entries(patch.expectedEntries).some(([name, expected]) =>
        expected.absent ? Object.hasOwn(previous, name) : JSON.stringify(previous[name]) !== JSON.stringify(expected.value))) return;
      value = { ...previous };
      for (var [name, change] of Object.entries(patch.entries)) {
        if (change?.createOnly && Object.hasOwn(previous, name)) continue;
        if (change?.expectedValue !== undefined && JSON.stringify(previous[name]) !== JSON.stringify(change.expectedValue)) continue;
        if (change?.delete || change == null) delete value[name];
        else value[name] = change.value;
      }
    }
    if (projectStore && projectStore.isGlobalKey(key)) {
      var gVal = patch?.entries ? value : value;
      return projectStore.writeGlobalKey(key, gVal);
    }
    saveAtom(key, value);
    notifyGlobalState([key]);
    if (key !== DRAFT_ATOM) return;
    var changed = new Set([...Object.keys(previous), ...Object.keys(value || {})]);
    var writes = [];
    for (var name of changed) {
      if (value?.[name] === previous[name]) continue;
      // The native editor may save both a temporary client ID and a local: ID.
      if (name === "new-conversation" || name.startsWith("local:") || threadWorkspaces.has(name)) {
        writes.push(writeDraft(draftScope(name), value?.[name]));
      }
    }
    await Promise.all(writes);
  }

  var atomState = { "projectless-onboarding-completed": true };
  try {
    var savedAtoms = safeGetLS("codexrm:persistedAtoms");
    if (savedAtoms) {
      var parsed = JSON.parse(savedAtoms);
      if (parsed && typeof parsed === "object") atomState = Object.assign(atomState, sharedAtoms(parsed));
    }
  } catch (_) {}
  var atomSubscribers = new Set();
  var globalStateSubscribers = new Set();
  function notifyGlobalState(keys) {
    if (!Array.isArray(keys) || !keys.length) return;
    globalStateSubscribers.forEach(function (cb) {
      try { Promise.resolve(cb(keys.slice())).catch(function () {}); } catch (_) {}
    });
  }
  function saveAtom(key, value) {
    if (value === undefined || value === null) delete atomState[key];
    else atomState[key] = value;
    notifyAtom(key, value === undefined ? null : value);
    if (key.startsWith("composer-") || key.startsWith("chatgpt-conversation-prompt-drafts")) return;
    safeSetLS("codexrm:persistedAtoms", JSON.stringify(sharedAtoms(atomState)));
    scheduleAtomsMirror();
  }
  var atomMirrorTimer = null;
  function scheduleAtomsMirror() {
    if (atomMirrorTimer) return;
    atomMirrorTimer = setTimeout(function () {
      atomMirrorTimer = null;
      apiJSON("/api/client/persisted-atoms", { method: "PUT", body: { state: sharedAtoms(atomState) } }).catch(function () {});
    }, 500);
  }

  var workspaceRootsCache;
  function selectedWorkspace(deviceId) {
    return safeGetLS("codexrm:workspace:" + deviceId) || "";
  }

  function workspacePathsFromResponse(response) {
    var result = response?.result || response || {};
    var paths = [];
    function add(value) {
      if (typeof value === "string" && value.trim()) paths.push(value.trim());
      else if (value && typeof value === "object" && !Array.isArray(value)) {
        for (var key of ["path", "cwd", "workspaceRoot", "root", "directory"]) add(value[key]);
      }
    }
    for (var list of [result.workspaces, result.data, result.roots, result.directories]) {
      if (Array.isArray(list)) for (var item of list) add(item);
    }
    for (var key of ["cwd", "workspaceRoot", "currentWorkspace", "currentCwd", "path"]) add(result[key]);
    add(result.workspace);
    add(result.overview);
    if (result.overview && typeof result.overview === "object") {
      add(result.overview.workspace);
      add(result.overview.currentWorkspace);
    }
    return Array.from(new Set(paths));
  }

  function isWorkspaceEndpointUnavailable(err) {
    var status = Number(err && err.status);
    return status === 404 || status === 501 || err?.code === -32601 ||
      /not implemented|unsupported|method not found|unknown method|不支持.*(?:方法|接口)|未实现|方法不存在/i.test(String(err && err.message || ""));
  }

  async function getRemoteWorkspaceRoots(signal, fresh = false) {
    var dev = getActiveDeviceId();
    if (!dev) return [];
    if (!fresh && workspaceRootsCache?.deviceId === dev && Date.now() - workspaceRootsCache.at < 5000) {
      return workspaceRootsCache.roots.slice();
    }
    var response;
    var roots = [];
    try {
      response = await apiJSON(devicePath(dev, "workspaces"), { signal });
      if (response.ok === false || response.cached) throw rpcError(response, "工作区不可用");
      roots = workspacePathsFromResponse(response);
    } catch (err) {
      if (!isWorkspaceEndpointUnavailable(err)) throw err;
    }
    if (!roots.length) {
      try {
        var overview = await apiJSON(devicePath(dev, "overview"), { signal });
        if (overview.ok === false || overview.cached) throw rpcError(overview, "设备概览不可用");
        roots = workspacePathsFromResponse(overview);
      } catch (err) {
        if (!isWorkspaceEndpointUnavailable(err)) throw err;
      }
    }
    if (dev !== getActiveDeviceId()) throw new Error("远程设备已切换");
    var preferred = roots.indexOf(selectedWorkspace(dev));
    if (preferred > 0) roots.unshift(roots.splice(preferred, 1)[0]);
    workspaceRootsCache = { deviceId: dev, at: Date.now(), roots };
    return roots.slice();
  }

  async function remoteRoot(signal) {
    var roots = await getRemoteWorkspaceRoots(signal, true);
    if (!roots.length) throw rpcError({ code: -32050, message: "没有可用的远程工作区，请先连接电脑并选择目录" });
    return roots[0];
  }

  function isRemoteConfigSetting(key) {
    return key === "projectlessWorkspaceRoot";
  }

  var remoteDesktopConfigCache = { deviceId: null, desktop: null, ts: 0 };
  async function fetchRemoteDesktopConfig(force) {
    var dev = getActiveDeviceId();
    if (!dev) throw rpcError({ code: -32050, message: "请先配对并选择远程电脑" });
    var cache = remoteDesktopConfigCache;
    if (!force && cache.deviceId === dev && cache.desktop && Date.now() - cache.ts < 3000) return cache.desktop;
    var res = await deviceRpc(dev, "config/read", {
      includeLayers: false, cwd: null, excludeOrigins: true,
    }, { allowCached: false, timeoutMs: 20000 });
    var rawDesktop = res && res.config && typeof res.config.desktop === "object" && res.config.desktop !== null
      ? res.config.desktop : (res && typeof res.desktop === "object" && res.desktop !== null ? res.desktop : {});
    var rootVal = typeof rawDesktop.projectlessWorkspaceRoot === "string" && rawDesktop.projectlessWorkspaceRoot.trim()
      ? rawDesktop.projectlessWorkspaceRoot.trim() : null;
    var localeVal = typeof rawDesktop.localeOverride === "string" && rawDesktop.localeOverride.trim()
      ? rawDesktop.localeOverride.trim() : null;
    var desktop = { projectlessWorkspaceRoot: rootVal, localeOverride: localeVal };
    remoteDesktopConfigCache = { deviceId: dev, desktop: desktop, ts: Date.now() };
    return desktop;
  }

  function validateProjectlessRootValue(value) {
    if (value === null) return null;
    var s = typeof value === "string" ? value.trim() : "";
    var valid = s.length > 0 && !/^~(?:[\\/]|$)/.test(s) && s.indexOf("\0") === -1 &&
      (/^[A-Za-z]:[\\/]/.test(s) || /^\\\\[^\\/]+[\\/][^\\/]+/.test(s) || /^\/\/[^/]+\/[^/]+/.test(s) ||
        (s.startsWith("/") && !s.startsWith("//")));
    if (!valid) throw rpcError({ code: -32602, message: "项目外聊天目录必须是绝对路径（或 null）" });
    return s;
  }

  async function resolveProjectlessWorkspaceRootPath(deviceId) {
    var dev = deviceId || getActiveDeviceId();
    if (!dev) return null;
    var desktop = await fetchRemoteDesktopConfig(false);
    return desktop && typeof desktop.projectlessWorkspaceRoot === "string" && desktop.projectlessWorkspaceRoot
      ? desktop.projectlessWorkspaceRoot : null;
  }

  function validateProjectlessPathsResult(result) {
    if (!result || typeof result.cwd !== "string" || !result.cwd.trim() ||
        typeof result.outputDirectory !== "string" || !result.outputDirectory.trim() ||
        typeof result.workspaceRoot !== "string" || !result.workspaceRoot.trim()) {
      throw rpcError({ code: -32603, message: "远端项目外目录创建结果缺少有效的 cwd / outputDirectory / workspaceRoot" });
    }
    return { cwd: result.cwd, workspaceRoot: result.workspaceRoot, outputDirectory: result.outputDirectory };
  }

  async function createRemotePaths(opts, signal) {
    opts = opts || {};
    var deviceId = getActiveDeviceId();
    if (!deviceId) throw rpcError({ code: -32050, message: "请先连接远程电脑" });
    var args = {
      hostId: typeof opts.hostId === "string" && opts.hostId ? opts.hostId : "local",
      createSplitDirectories: opts.createSplitDirectories !== false,
    };
    if (opts.directoryName !== undefined && opts.directoryName !== null) args.directoryName = opts.directoryName;
    if (opts.prompt !== undefined && opts.prompt !== null) args.prompt = opts.prompt;
    if (typeof opts.path === "string" && opts.path.trim()) {
      args.path = opts.path.trim();
    } else {
      try {
        var configured = await resolveProjectlessWorkspaceRootPath(deviceId);
        if (configured) args.path = configured;
      } catch (_) {}
    }
    if (signal && typeof signal.throwIfAborted === "function") signal.throwIfAborted();
    var res;
    try {
      res = await deviceRpc(deviceId, "codexrm/projectless/create-paths", args, {
        allowCached: false, timeoutMs: 20000, signal: signal,
      });
    } catch (err) {
      if (!err || err.code !== -32601) throw err;
      if (signal && typeof signal.throwIfAborted === "function") signal.throwIfAborted();
      try {
        var legacyArgs = Object.assign({}, args, { projectless: true });
        res = await deviceRpc(deviceId, "codexrm/projects/create-paths", legacyArgs, {
          allowCached: false, timeoutMs: 20000, signal: signal,
        });
      } catch (legacyErr) {
        if (legacyErr && legacyErr.name === "AbortError") throw legacyErr;
        throw rpcError({
          code: legacyErr?.code ?? err.code ?? -32601,
          message: "远端 Agent 不支持新版项目外目录分配，请升级远端 Agent（" + (legacyErr?.message || err.message || "unknown method") + "）",
        });
      }
    }
    if (signal && typeof signal.throwIfAborted === "function") signal.throwIfAborted();
    return validateProjectlessPathsResult(res);
  }

  function createWorkspaceTask(opts = {}) {
    var controller = new AbortController();
    var task = createRemotePaths(opts, controller.signal);
    task.catch(() => {}); // A disposed task may never be awaited.
    var Target = globalThis.__crmCapnweb?.RpcTarget || class {};
    return new (class extends Target {
      wait() { return task; }
      cancel() { controller.abort(); }
      onRpcBroken(fn) { task.catch(fn); }
      [Symbol.dispose]() { this.cancel(); }
    })();
  }

  function catalogEntry(t) {
    // eg() in the sidebar reads all three source fields unconditionally in
    // seconds. Keep the existing millisecond fields for other catalog clients.
    var last = t.turns.at(-1);
    var recent = t.recencyAt ?? last?.completedAt ?? last?.startedAt;
    var title = t.name || t.preview || t.cwd || t.id;
    return {
      hostId: "local", threadId: t.id, sourceKind: typeof t.source === "string" ? t.source : "cli",
      displayTitle: title, isPlaceholderTitle: !t.name, threadSource: t.threadSource || "user",
      cwd: t.cwd, modelProvider: t.modelProvider, gitBranch: t.gitInfo?.branch || null,
      sourceCreatedAt: t.sourceCreatedAt ?? t.createdAt, sourceUpdatedAt: t.sourceUpdatedAt ?? t.updatedAt,
      sourceRecencyAt: t.sourceRecencyAt ?? recent ?? t.sourceUpdatedAt ?? t.updatedAt,
      createdAt: t.createdAt * 1000, updatedAt: t.updatedAt * 1000,
      recencyAt: (recent ?? t.updatedAt) * 1000, archived: !!t.archived,
      projectId: t.projectId ?? null, parentThreadId: t.parentThreadId ?? null,
    };
  }

  var catalog = new Map(), catalogEnabled = true, catalogReady = false, catalogComplete = false, catalogSync;
  var catalogStatusListeners = new Set(), catalogObservers = new Set();
  function catalogStatus() {
    return {
      hosts: catalogEnabled && getActiveDeviceId() ? [{ hostId: "local", isComplete: catalogComplete, syncing: !!catalogSync }] : [],
      enabled: catalogEnabled && !!getActiveDeviceId(), isReady: catalogEnabled && catalogReady, syncing: !!catalogSync,
    };
  }
  function emitCatalog(listeners, index, ...args) {
    for (var handlers of listeners) {
      var callback = handlers[index];
      if (typeof callback !== "function") continue;
      try { Promise.resolve(callback(...args)).catch(() => handlers.dispose()); }
      catch (_) { handlers.dispose(); }
    }
  }
  function listenCatalog(listeners, ...callbacks) {
    var handlers = callbacks.map(dupIfRpc);
    handlers.dispose = function () {
      if (!listeners.delete(handlers)) return;
      for (var cb of handlers) cb?.[Symbol.dispose]?.();
    };
    listeners.add(handlers);
    for (var cb of handlers) cb?.onRpcBroken?.(handlers.dispose);
    return makeDisposable(handlers.dispose);
  }
  function observeThreads(threads, publish = true) {
    var entries = [], normalized = [];
    for (var thread of Array.isArray(threads) ? threads : []) {
      try {
        var t = normalizeThread(thread);
        entries.push(catalogEntry(t));
        normalized.push(t);
      } catch (_) {}
    }
    for (var entry of entries) {
      catalog.set(entry.threadId, entry);
      if (!threadWorkspaces.has(entry.threadId)) bindThreadWorkspace(entry.threadId, entry.cwd);
    }
    if (entries.length) {
      var dev = getActiveDeviceId();
      if (projectStore && dev) {
        try { projectStore.observeThreads(dev, normalized); } catch (_) {}
      }
      emitCatalog(catalogObservers, 0, { hostId: "local", threads: normalized, readStates: {} });
      if (publish) emitCatalog(catalogStatusListeners, 1, { hostId: "local", entries, removedThreadIds: [] });
    }
    return { entries, threads: normalized };
  }
  function removeCatalogEntry(threadId) {
    catalog.delete(threadId);
    emitCatalog(catalogStatusListeners, 1, { hostId: "local", entries: [], removedThreadIds: [threadId] });
    return true;
  }
  async function readCatalogPage({ hostId = "local", cursor, limit = 50, sortKey, filter = {} } = {}) {
    var dev = getActiveDeviceId();
    if (!catalogEnabled || hostId !== "local" || !dev) return { entries: [], nextCursor: null, hasSourceMore: false };
    var useInMemory = !filter?.archived && projectCatalogMod && typeof projectCatalogMod.queryCatalogEntries === "function";
    if (useInMemory) {
      if (!catalogComplete) {
        try { await syncCatalog(["local"]); } catch (e) { recordNote("Catalog sync before readPage failed: " + (e && e.message || e)); }
      }
      if (dev !== getActiveDeviceId()) return { entries: [], nextCursor: null, hasSourceMore: false };
      if (catalogComplete) {
        return projectCatalogMod.queryCatalogEntries(Array.from(catalog.values()), { filter, sortKey, cursor, limit });
      }
    }
    var targetLimit = Number.isFinite(limit) && limit > 0 ? Math.min(200, Math.trunc(limit)) : 50;
    var scanCursor = cursor || null;
    var seenCursors = new Set();
    var collected = [];
    var hasMore = false;
    var scopedFilter = !!(filter?.cwdValues?.length || filter?.cwdPrefixes?.length || filter?.includeThreadIds?.length || filter?.excludeThreadIds?.length);
    var maxScanPages = scopedFilter ? 25 : 1;
    for (var i = 0; i < maxScanPages; i++) {
      var params = { limit: scopedFilter ? Math.max(targetLimit, 100) : targetLimit, cursor: scanCursor, archived: !!filter?.archived };
      if (sortKey) params.sortKey = sortKey;
      if (filter?.cwdValues?.length === 1 && !filter?.cwdPrefixes?.length) {
        var onlyCwd = filter.cwdValues[0];
        if (!projectCatalogMod || !/[\\/]$/.test(String(onlyCwd || ""))) params.cwd = onlyCwd;
      }
      var page = await deviceRpc(dev, "thread/list", params);
      if (!Array.isArray(page?.data)) throw new Error("Invalid catalog page");
      var entries = observeThreads(page.data, false).entries;
      if (projectCatalogMod && typeof projectCatalogMod.filterCatalogEntries === "function") {
        entries = projectCatalogMod.filterCatalogEntries(entries, filter);
      } else {
        entries = entries.filter(entry =>
          (!filter?.cwdValues?.length || filter.cwdValues.includes(entry.cwd)) &&
          !filter?.excludeThreadIds?.includes(entry.threadId));
      }
      collected.push(...entries);
      scanCursor = page.nextCursor || null;
      hasMore = !!scanCursor;
      if (!scanCursor || seenCursors.has(scanCursor) || collected.length >= targetLimit) break;
      seenCursors.add(scanCursor);
    }
    return { entries: collected, nextCursor: hasMore ? scanCursor : null, hasSourceMore: hasMore };
  }
  function syncCatalog(hostIds = ["local"]) {
    var dev = getActiveDeviceId();
    if (!catalogEnabled || !dev || !hostIds.includes("local")) return Promise.resolve();
    if (catalogSync) return catalogSync;
    catalogSync = (async function () {
      var cursor = null;
      var seenCursors = new Set();
      var allEntries = [];
      var seenIds = new Set();
      var complete = false;
      var maxPages = 200;
      for (var i = 0; i < maxPages; i++) {
        var page = await deviceRpc(dev, "thread/list", { limit: 100, cursor: cursor || null, archived: false }, { allowCached: false });
        if (dev !== getActiveDeviceId()) return;
        if (!Array.isArray(page?.data)) throw new Error("Invalid catalog page");
        var pageEntries = observeThreads(page.data, false).entries;
        for (var j = 0; j < pageEntries.length; j++) {
          var entry = pageEntries[j];
          if (!seenIds.has(entry.threadId)) {
            seenIds.add(entry.threadId);
            allEntries.push(entry);
          }
        }
        if (!page.nextCursor || seenCursors.has(page.nextCursor)) {
          complete = !page.nextCursor;
          break;
        }
        seenCursors.add(page.nextCursor);
        cursor = page.nextCursor;
      }
      var removedThreadIds = [];
      if (complete) {
        catalog.forEach(function (val, id) {
          if (!val.archived && !seenIds.has(id)) {
            catalog.delete(id);
            removedThreadIds.push(id);
          }
        });
      }
      catalogReady = true;
      catalogComplete = complete;
      if (projectStore) await refreshProjectsAndCatalog(dev, false);
      emitCatalog(catalogStatusListeners, 1, { hostId: "local", entries: allEntries, removedThreadIds: removedThreadIds });
    })().finally(() => {
      catalogSync = null;
      emitCatalog(catalogStatusListeners, 0, catalogStatus(), "local");
    });
    return catalogSync;
  }
  async function readCatalogEntries(keys) {
    var dev = getActiveDeviceId();
    if (!dev) return [];
    var local = (Array.isArray(keys) ? keys : []).filter(k => k && k.hostId === "local" && k.threadId);
    if (!catalogComplete && local.length > 1) {
      try { await syncCatalog(); } catch (_) {}
    }
    var missing = local.filter(k => !catalog.has(k.threadId));
    // A point lookup is also used before resume. Missing catalog metadata
    // must not prevent an uncatalogued thread from being opened.
    if (local.length === 1 && missing.length === 1) {
      var res = await deviceRpc(dev, "thread/read", { threadId: missing[0].threadId, includeTurns: false });
      if (res?.thread) observeThreads([res.thread], false);
    } else if (missing.length > 0 && missing.length <= 20) {
      await Promise.all(missing.map(function (item) {
        return deviceRpc(dev, "thread/read", { threadId: item.threadId, includeTurns: false })
          .then(function (r) { if (r?.thread) observeThreads([r.thread], false); })
          .catch(function () {});
      }));
    }
    return local.map(k => catalog.get(k.threadId)).filter(Boolean);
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

  // --- Narrow ChatGPT Read Aloud bridge (exact TTS endpoints -> same-origin Go API only) ---
  var ttsHttpFetchControllers = new Map();
  var TTS_FORMATS = { "": true, aac: true, mp3: true, opus: true, webm: true };

  function headerValueCI(headers, name) {
    if (!headers) return "";
    try {
      if (typeof headers.get === "function") return headers.get(name) || "";
    } catch (_) {}
    var lower = name.toLowerCase();
    if (Array.isArray(headers)) {
      for (var i = 0; i < headers.length; i++) {
        var pair = headers[i];
        if (Array.isArray(pair) && String(pair[0]).toLowerCase() === lower) return String(pair[1] == null ? "" : pair[1]);
      }
      return "";
    }
    try {
      for (var k in headers) {
        if (Object.prototype.hasOwnProperty.call(headers, k) && String(k).toLowerCase() === lower) {
          return String(headers[k] == null ? "" : headers[k]);
        }
      }
    } catch (_) {}
    return "";
  }

  function ttsWhitelistTarget(rawUrl) {
    var raw = String(rawUrl || "");
    if (!raw || (raw.charAt(0) === "/" && raw.charAt(1) === "/")) return null;
    var u = null;
    try { u = new URL(raw, "https://chatgpt.com"); } catch (_) { return null; }
    if (u.protocol !== "https:" && u.protocol !== "http:") return null;
    if (raw.charAt(0) !== "/") {
      var sameOrigin = false;
      try { sameOrigin = u.origin === window.location.origin; } catch (_) {}
      if (u.origin !== "https://chatgpt.com" && !sameOrigin) return null;
    }
    var p = u.pathname;
    if (p.indexOf("/backend-api/") === 0) p = p.slice("/backend-api".length);
    return { pathname: p, searchParams: u.searchParams };
  }

  function buildTtsHttpFetchBody(url, method, o) {
    var target = ttsWhitelistTarget(url);
    if (!target) return null;
    var mode = null;
    if (method === "POST" && target.pathname === "/read-aloud/synthesize") mode = "read-aloud";
    else if (method === "GET" && target.pathname === "/synthesize") mode = "legacy";
    if (!mode) return null;

    var q = target.searchParams;
    var out = { mode: mode };
    var qFormat = q.get("format");
    if (qFormat != null && Object.prototype.hasOwnProperty.call(TTS_FORMATS, qFormat)) out.format = qFormat;
    var qModel = q.get("model");
    if (qModel === "latest" || qModel === "legacy") out.model = qModel;
    var qDevice = q.get("deviceId");
    if (qDevice && qDevice.length <= 128) out.deviceId = qDevice;
    if (mode === "legacy") {
      var qCid = q.get("conversation_id");
      var qMid = q.get("message_id");
      if (qCid != null) out.conversationId = qCid;
      if (qMid != null) out.messageId = qMid;
    }

    var parsed = null;
    try {
      var rawBody = o.body;
      if (typeof rawBody === "string") parsed = JSON.parse(rawBody);
      else if (rawBody && typeof rawBody === "object" && !Array.isArray(rawBody)) {
        if (typeof ArrayBuffer !== "undefined" && (rawBody instanceof ArrayBuffer || ArrayBuffer.isView(rawBody))) {
          if (typeof TextDecoder !== "undefined") {
            var bytes = rawBody instanceof ArrayBuffer ? new Uint8Array(rawBody) : new Uint8Array(rawBody.buffer, rawBody.byteOffset, rawBody.byteLength);
            parsed = JSON.parse(new TextDecoder().decode(bytes));
          }
        } else if (typeof rawBody.getReader !== "function" && typeof rawBody.append !== "function") {
          parsed = rawBody;
        }
      }
    } catch (_) { parsed = null; }

    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      if (mode === "read-aloud") {
        if (typeof parsed.text === "string" && parsed.text.trim()) out.text = parsed.text;
        var rawParts = Array.isArray(parsed.messageParts) ? parsed.messageParts : (Array.isArray(parsed.message_parts) ? parsed.message_parts : null);
        if (rawParts) {
          var cleanParts = [];
          for (var i = 0; i < rawParts.length; i++) {
            if (typeof rawParts[i] === "string" && rawParts[i].trim()) cleanParts.push(rawParts[i]);
          }
          if (cleanParts.length) out.messageParts = cleanParts;
        }
      } else {
        if (!out.conversationId) {
          if (typeof parsed.conversationId === "string") out.conversationId = parsed.conversationId;
          else if (typeof parsed.conversation_id === "string") out.conversationId = parsed.conversation_id;
        }
        if (!out.messageId) {
          if (typeof parsed.messageId === "string") out.messageId = parsed.messageId;
          else if (typeof parsed.message_id === "string") out.messageId = parsed.message_id;
        }
      }
      if (out.format === undefined && typeof parsed.format === "string" && Object.prototype.hasOwnProperty.call(TTS_FORMATS, parsed.format)) {
        out.format = parsed.format;
      }
      if (!out.model && (parsed.model === "latest" || parsed.model === "legacy")) out.model = parsed.model;
      if (!out.deviceId && typeof parsed.deviceId === "string" && parsed.deviceId && parsed.deviceId.length <= 128) out.deviceId = parsed.deviceId;
    }

    if (!out.model) {
      var modelHeader = headerValueCI(o.headers, "OAI-Read-Aloud-Model");
      if (modelHeader === "latest" || modelHeader === "legacy") out.model = modelHeader;
    }
    return out;
  }

  function ttsStreamFromResponse(resp, onDone) {
    var body = resp && resp.body;
    if (!body || typeof body.getReader !== "function") {
      onDone();
      return new ReadableStream({ start: function (c) { try { c.close(); } catch (_) {} } });
    }
    var reader = body.getReader();
    return new ReadableStream({
      pull: function (controller) {
        return reader.read().then(function (r) {
          if (r.done) { onDone(); try { controller.close(); } catch (_) {} return; }
          try { controller.enqueue(r.value); } catch (_) { onDone(); }
        }, function (err) {
          onDone();
          try { controller.error(err); } catch (_) {}
        });
      },
      cancel: function (reason) {
        onDone();
        try { return reader.cancel(reason); } catch (_) { return undefined; }
      },
    });
  }

  async function performTtsHttpFetch(id, bodyObj) {
    var key = String(id);
    var prev = ttsHttpFetchControllers.get(key);
    if (prev) { try { prev.abort(); } catch (_) {} }
    var controller = new AbortController();
    ttsHttpFetchControllers.set(key, controller);
    var cleaned = false;
    function cleanup() {
      if (cleaned) return;
      cleaned = true;
      if (ttsHttpFetchControllers.get(key) === controller) ttsHttpFetchControllers.delete(key);
    }
    try {
      var resp = await nativeFetch("/api/client/tts/synthesize", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json", "X-CodexRM-CSRF": "1" },
        body: JSON.stringify(bodyObj),
        signal: controller.signal,
      });
      var respHeaders = {};
      var ct = "";
      try { ct = resp.headers.get("content-type") || ""; } catch (_) {}
      respHeaders["content-type"] = ct || "application/octet-stream";
      try {
        var model = resp.headers.get("oai-read-aloud-model") || "";
        if (model) respHeaders["oai-read-aloud-model"] = model;
        var cl = resp.headers.get("content-length");
        if (cl) respHeaders["content-length"] = cl;
      } catch (_) {}
      var status = Number(resp.status) || 502;
      return {
        response: {
          status: status,
          statusText: resp.statusText || (status === 200 ? "OK" : String(status)),
          headers: respHeaders,
          body: ttsStreamFromResponse(resp, cleanup),
        },
      };
    } catch (e) {
      cleanup();
      var aborted = controller.signal.aborted || (e && e.name === "AbortError");
      var st = aborted ? 499 : 502;
      var errBytes = new TextEncoder().encode(JSON.stringify({
        ok: false,
        code: aborted ? "TTS_ABORTED" : "TTS_NETWORK",
        error: aborted ? "朗读请求已取消" : String(e && e.message || e || "官方朗读网络请求失败"),
      }));
      return {
        response: {
          status: st,
          statusText: String(st),
          headers: { "content-type": "application/json; charset=utf-8" },
          body: new ReadableStream({
            start: function (c) { try { c.enqueue(errBytes); c.close(); } catch (_) {} },
          }),
        },
      };
    }
  }

  var ttsApi = {
    status: async function (deviceId, signal) {
      var url = "/api/client/tts/status";
      if (typeof deviceId === "string" && deviceId.trim()) url += "?deviceId=" + encodeURIComponent(deviceId.trim());
      try {
        var resp = await nativeFetch(url, { method: "GET", credentials: "same-origin", signal: signal });
        var data = null;
        try { data = await resp.json(); } catch (_) { data = null; }
        if (!data || typeof data !== "object") {
          return { ok: false, available: false, mode: "none", reason: "status_unavailable", message: "朗读状态接口返回异常（HTTP " + resp.status + "）", status: resp.status };
        }
        return {
          ok: !!(resp.ok && data.ok !== false),
          available: !!data.available,
          mode: data.mode === "chatgpt" ? "chatgpt" : "none",
          reason: typeof data.reason === "string" ? data.reason : "",
          message: typeof data.message === "string" ? data.message : "",
          status: resp.status,
        };
      } catch (e) {
        var aborted = !!(signal && signal.aborted) || (e && e.name === "AbortError");
        return { ok: false, available: false, mode: "none", reason: aborted ? "aborted" : "status_unavailable", message: aborted ? "已取消查询" : String(e && e.message || e || "网络请求失败") };
      }
    },
    synthesize: async function (opts) {
      var o = opts || {};
      var payload = { mode: o.mode === "legacy" ? "legacy" : "read-aloud" };
      if (typeof o.format === "string" && Object.prototype.hasOwnProperty.call(TTS_FORMATS, o.format)) payload.format = o.format;
      if (o.model === "latest" || o.model === "legacy") payload.model = o.model;
      if (typeof o.deviceId === "string" && o.deviceId.trim()) payload.deviceId = o.deviceId.trim();
      if (payload.mode === "read-aloud") {
        if (typeof o.text === "string" && o.text.trim()) payload.text = o.text;
        if (Array.isArray(o.messageParts)) {
          var parts = [];
          for (var i = 0; i < o.messageParts.length; i++) {
            if (typeof o.messageParts[i] === "string" && o.messageParts[i].trim()) parts.push(o.messageParts[i]);
          }
          if (parts.length) payload.messageParts = parts;
        }
      } else {
        if (typeof o.conversationId === "string" && o.conversationId) payload.conversationId = o.conversationId;
        if (typeof o.messageId === "string" && o.messageId) payload.messageId = o.messageId;
      }
      try {
        var resp = await nativeFetch("/api/client/tts/synthesize", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json", "X-CodexRM-CSRF": "1" },
          body: JSON.stringify(payload),
          signal: o.signal,
        });
        var contentType = "";
        var model = "";
        try { contentType = resp.headers.get("content-type") || ""; } catch (_) {}
        try { model = resp.headers.get("oai-read-aloud-model") || ""; } catch (_) {}
        var isJson = contentType.toLowerCase().indexOf("application/json") !== -1;
        if (resp.ok && !isJson) {
          var blob = await resp.blob();
          if (!contentType) contentType = blob.type || "audio/mpeg";
          return { ok: true, status: resp.status, contentType: contentType, model: model, blob: blob };
        }
        var errData = null;
        try { errData = await resp.json(); } catch (_) { errData = null; }
        var code = "";
        var errMsg = "";
        if (errData && typeof errData === "object") {
          if (typeof errData.code === "string") code = errData.code;
          if (typeof errData.error === "string") errMsg = errData.error;
          else if (errData.error && typeof errData.error === "object") {
            if (!code && typeof errData.error.code === "string") code = errData.error.code;
            if (typeof errData.error.message === "string") errMsg = errData.error.message;
          }
          if (!errMsg && typeof errData.message === "string") errMsg = errData.message;
        }
        return {
          ok: false,
          status: resp.status,
          contentType: contentType,
          model: model,
          code: code || "TTS_HTTP_" + resp.status,
          error: errMsg || ("官方朗读请求失败（HTTP " + resp.status + "）"),
        };
      } catch (e) {
        var aborted = !!(o.signal && o.signal.aborted) || (e && e.name === "AbortError");
        return {
          ok: false,
          status: aborted ? 499 : 0,
          contentType: "",
          model: "",
          code: aborted ? "TTS_ABORTED" : "TTS_NETWORK",
          error: aborted ? "已取消朗读" : String(e && e.message || e || "官方朗读网络请求失败"),
        };
      }
    },
  };

  var explicitServices = {
    appServer: {
      request: function (env) {
        void executeRendererRpc(env || {});
        return Promise.resolve(null);
      },
      respond: respondToAgent,
      replayState: function (includeInputSnapshot) {
        var emitAll = function () {
          emitConnectionSnapshot(true);
          emitInputSnapshot();
          replayApprovals();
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
        var rawListener = typeof o.listener === "function" ? o.listener : (typeof o.callback === "function" ? o.callback : null);
        if (!rawListener) return makeDisposable();
        var listener = dupIfRpc(rawListener);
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
          try {
            var r = listener(d);
            if (r && typeof r.catch === "function") r.catch(function () {});
          } catch (_) {}
        };
        window.addEventListener("message", handler);
        var dispose = makeDisposable(function () {
          window.removeEventListener("message", handler);
          try { if (listener && listener[Symbol.dispose]) listener[Symbol.dispose](); } catch (_) {}
        });
        try { if (listener && typeof listener.onRpcBroken === "function") listener.onRpcBroken(function () { dispose.unsubscribe(); }); } catch (_) {}
        return dispose;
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
      readHomeDirectory: async function () { return "C:\\Users\\CodexRM"; },
      readHomePaths: async function () { return { codexHome: "C:\\Users\\CodexRM\\.codex", homeDirectory: "C:\\Users\\CodexRM" }; },
      readWorkspacesRoot: function () { return remoteRoot(); },
    },
    workspaceFiles: {
      findExistingPaths: async function (opts) {
        var list = opts && Array.isArray(opts.paths) ? opts.paths.slice() : [];
        return { existingPaths: list };
      },
    },
    executionHosts: {
      getDefaultHost: async function () { return { id: "local", kind: "local", display_name: "Local" }; },
      list: async function () { return [{ id: "local", kind: "local", display_name: "Local" }]; },
      getHosts: async function () { return [{ id: "local", kind: "local", display_name: "Local" }]; },
    },
    accountInfo: accountInfoService,
    accessInputs: accountInfoService,
    projectCatalog: {
      readLocalProjects: async function () {
        if (!projectStore) return {};
        await ensureProjectsReady();
        return projectStore.projectCatalog.readLocalProjects();
      },
      readRemoteProjects: async function () {
        if (!projectStore) return [];
        await ensureProjectsReady();
        return projectStore.projectCatalog.readRemoteProjects();
      },
      readSelection: async function () {
        if (!projectStore) return null;
        await ensureProjectsReady();
        return projectStore.projectCatalog.readSelection();
      },
      writeSelection: async function (sel) {
        return projectStore ? projectStore.writeGlobalKey("selected-project", sel) : {};
      },
      writeLocalProjects: async function (lp) {
        return projectStore ? projectStore.writeGlobalKey("local-projects", lp) : {};
      },
      writeRemoteProjects: async function (rp) {
        return projectStore ? projectStore.writeGlobalKey("remote-projects", rp) : [];
      },
    },
    threadProjectAssignments: {
      readMemberships: async function () {
        if (!projectStore) return { assignments: {}, projectlessThreadIds: [] };
        await ensureProjectsReady();
        return projectStore.threadProjectAssignments.readMemberships();
      },
      readThreadMemberships: async function (ids) {
        if (!projectStore) return [];
        await ensureProjectsReady();
        return projectStore.threadProjectAssignments.readThreadMemberships(ids);
      },
      setMembership: async function (input) {
        return projectStore ? projectStore.threadProjectAssignments.setMembership(input) : { success: true };
      },
      setAssignment: async function (input) {
        return projectStore ? projectStore.threadProjectAssignments.setAssignment(input) : { success: true };
      },
      setProjectless: async function (input) {
        return projectStore ? projectStore.threadProjectAssignments.setProjectless(input) : { success: true };
      },
      updateProjectlessThread: async function (input) {
        return projectStore ? projectStore.threadProjectAssignments.updateProjectlessThread(input) : { success: true };
      },
      restoreMemberships: async function (prev) {
        return projectStore ? projectStore.threadProjectAssignments.restoreMemberships(prev) : { success: true };
      },
      getThreadStartProjectId: async function (assignment) {
        return projectStore ? projectStore.threadProjectAssignments.getThreadStartProjectId(assignment) : null;
      },
      writeMemberships: async function (m) {
        return projectStore ? projectStore.threadProjectAssignments.writeMemberships(m) : { assignments: {}, projectlessThreadIds: [] };
      },
      updateMemberships: async function (patch) {
        return projectStore ? projectStore.threadProjectAssignments.updateMemberships(patch) : { assignments: {}, projectlessThreadIds: [] };
      },
    },
    projectPresentation: {
      readAppearances: async function () {
        if (!projectStore) return {};
        await ensureProjectsReady();
        return projectStore.projectPresentation.readAppearances();
      },
      readOrder: async function () {
        if (!projectStore) return [];
        await ensureProjectsReady();
        return projectStore.projectPresentation.readOrder();
      },
      readPinnedProjects: async function () {
        if (!projectStore) return [];
        await ensureProjectsReady();
        return projectStore.projectPresentation.readPinnedProjects();
      },
      setPinnedProjects: async function (ids) {
        return projectStore ? projectStore.projectPresentation.setPinnedProjects(ids) : [];
      },
      writeAppearances: async function (map) {
        return projectStore ? projectStore.projectPresentation.writeAppearances(map) : {};
      },
      writeOrder: async function (ids) {
        return projectStore ? projectStore.projectPresentation.writeOrder(ids) : [];
      },
      writePinnedProjects: async function (ids) {
        return projectStore ? projectStore.projectPresentation.writePinnedProjects(ids) : [];
      },
    },
    projects: {
      createLocal: async function (opts) { return projectStore ? projectStore.projects.createLocal(opts) : null; },
      createOrSelectLocalProjects: async function (paths) { return projectStore ? projectStore.projects.createOrSelectLocalProjects(paths) : []; },
      renameLocal: async function (opts) { return projectStore ? projectStore.projects.renameLocal(opts) : null; },
      editLocal: async function (opts) { return projectStore ? projectStore.projects.editLocal(opts) : null; },
      removeLocal: async function (projectId) { return projectStore ? projectStore.projects.removeLocal(projectId) : null; },
      upsertLocal: async function (input, reason) { return projectStore ? projectStore.projects.upsertLocal(input, reason) : null; },
      setAppearance: async function (opts) { return projectStore ? projectStore.projects.setAppearance(opts) : null; },
      setProjectOrder: async function (ids) { return projectStore ? projectStore.projects.setProjectOrder(ids) : []; },
      createRemote: async function (opts) { return projectStore ? projectStore.projects.createRemote(opts) : null; },
      renameRemote: async function (opts) { return projectStore ? projectStore.projects.renameRemote(opts) : null; },
      removeRemote: async function (projectId) { return projectStore ? projectStore.projects.removeRemote(projectId) : null; },
      upsertRemote: async function (opts) { return projectStore ? projectStore.projects.upsertRemote(opts) : null; },
      updateLinkedProjectThreadOrder: async function (opts) { return projectStore ? projectStore.projects.updateLinkedProjectThreadOrder(opts) : []; },
    },
    applicationState: {
      read: async function (key) {
        if (projectStore && projectStore.isGlobalKey(key)) {
          await ensureProjectsReady();
          return { value: projectStore.readGlobalKey(key) };
        }
        return { value: atomState[key] };
      },
      write: async function (key, value) {
        if (key === "project-order") throw new Error('State key "project-order" cannot be written directly');
        if (["thread-project-assignments", "projectless-thread-ids", "queued-follow-ups"].indexOf(key) !== -1) {
          return { success: false };
        }
        var res = await updateAtom(key, value);
        return { success: res && typeof res.success === "boolean" ? res.success : true };
      },
      subscribe: function (cbStub) {
        var cb = dupIfRpc(cbStub);
        if (typeof cb !== "function") return makeDisposable();
        globalStateSubscribers.add(cb);
        var dispose = makeDisposable(function () {
          globalStateSubscribers.delete(cb);
          try { if (cb && cb[Symbol.dispose]) cb[Symbol.dispose](); } catch (_) {}
        });
        try { if (cb && typeof cb.onRpcBroken === "function") cb.onRpcBroken(function () { dispose.unsubscribe(); }); } catch (_) {}
        return dispose;
      },
      subscribePersistedAtoms: async function (cbStub) {
        var cb = cbStub && typeof cbStub.dup === "function" ? cbStub.dup() : cbStub;
        if (typeof cb !== "function") return makeDisposable();
        await publicReady;
        atomSubscribers.add(cb);
        try { await cb({ state: Object.assign({}, atomState) }); } catch (_) {}
        var dispose = makeDisposable(function () { atomSubscribers.delete(cb); try { if (cb && cb[Symbol.dispose]) cb[Symbol.dispose](); } catch (_) {} });
        try { if (cb && typeof cb.onRpcBroken === "function") cb.onRpcBroken(function () { dispose.unsubscribe(); }); } catch (_) {}
        return dispose;
      },
      updatePersistedAtom: updateAtom,
      refreshPersistedAtoms: async function () {},
      resetPersistedAtoms: async function () {
        atomState = { "projectless-onboarding-completed": true };
        if (projectStore) projectStore.applyDefaultAtoms(atomState);
        safeSetLS("codexrm:persistedAtoms", JSON.stringify(sharedAtoms(atomState)));
      },
      reserveTeamDotCreation: async function () { return true; },
      finishTeamDotCreation: async function () {},
      tryClaimSshArchive: async function () { return false; },
    },
    workspaceRoots: {
      read: async function (requestId, options) {
        var opts = (typeof requestId === "string" || requestId == null) ? options : requestId;
        if (projectStore) {
          await ensureProjectsReady();
          var ws = projectStore.readWorkspaceRoots(opts);
          if (ws && Array.isArray(ws.roots) && ws.roots.length) return ws;
        }
        return { roots: await getRemoteWorkspaceRoots(), labels: {}, canonicalPathByRoot: {} };
      },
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
      list: async function (opts) {
        if (!projectStore) return { threadIds: [], serverOrderedThreadIds: [], threadIdsByHostId: { local: [] } };
        await ensureProjectsReady();
        return projectStore.pinnedThreads.list(opts);
      },
      set: async function (opts) {
        return projectStore ? projectStore.pinnedThreads.set(opts) : { success: true };
      },
      setOrder: async function (opts) {
        return projectStore ? projectStore.pinnedThreads.setOrder(opts) : { success: true };
      },
      listSections: async function (opts) {
        return projectStore ? projectStore.pinnedThreads.listSections(opts) : { hostIds: ["local"], sections: [] };
      },
      listSectionThreadIds: async function (opts) {
        return projectStore ? projectStore.pinnedThreads.listSectionThreadIds(opts) : [];
      },
      createSection: async function (opts) {
        return projectStore ? projectStore.pinnedThreads.createSection(opts) : null;
      },
      setThreadSection: async function (opts) {
        return projectStore ? projectStore.pinnedThreads.setThreadSection(opts) : { success: false };
      },
      updateSection: async function (opts) {
        return projectStore ? projectStore.pinnedThreads.updateSection(opts) : null;
      },
      deleteSection: async function (opts) {
        return projectStore ? projectStore.pinnedThreads.deleteSection(opts) : { success: true };
      },
    },
    projectlessWorkspace: {
      chooseDirectory: async function (opts) {
        var dev = getActiveDeviceId();
        var defaultPath = "";
        try {
          defaultPath = await resolveProjectlessWorkspaceRootPath(dev) || "";
          if (!defaultPath) {
            var rootInfo = await explicitServices.projectlessThreads.readWorkspaceRoot();
            defaultPath = rootInfo && typeof rootInfo.workspaceRoot === "string" ? rootInfo.workspaceRoot : "";
          }
        } catch (_) { defaultPath = defaultPath || ""; }
        return new Promise(function (resolve) {
          var settled = false;
          var timer = setTimeout(function () {
            if (settled) return;
            settled = true;
            resolve(null);
          }, 5 * 60 * 1000);
          function complete(value) {
            if (settled) return;
            settled = true;
            try { clearTimeout(timer); } catch (_) {}
            resolve(typeof value === "string" && value.trim() ? value.trim() : null);
          }
          try {
            window.dispatchEvent(new CustomEvent("codexrm:pick-projectless-directory", {
              detail: { defaultPath: defaultPath, deviceId: dev, complete: complete },
            }));
          } catch (_) {
            settled = true;
            try { clearTimeout(timer); } catch (_) {}
            resolve(null);
          }
        });
      },
    },
    projectlessThreads: {
      readWorkspaceRoot: async function () {
        var dev = getActiveDeviceId();
        var configured = await resolveProjectlessWorkspaceRootPath(dev);
        if (configured) return { workspaceRoot: configured };
        try {
          var r = await deviceRpc(dev, "codexrm/projectless/default-root", {}, { allowCached: false, timeoutMs: 15000 });
          if (r && typeof r.workspaceRoot === "string" && r.workspaceRoot) return { workspaceRoot: r.workspaceRoot };
          throw rpcError({ code: -32603, message: "远端未返回有效的项目外默认目录" });
        } catch (e) {
          if (e && e.code === -32601) return { workspaceRoot: await remoteRoot() };
          throw e;
        }
      },
      createPaths: createWorkspaceTask,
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
      setSourceEnabled: async function (source, enabled) {
        if (source?.kind !== "app-server" || catalogEnabled === enabled) return;
        catalogEnabled = !!enabled;
        emitCatalog(catalogStatusListeners, 0, catalogStatus());
      },
      readStatus: async function () { return catalogStatus(); },
      readEntries: readCatalogEntries,
      readPage: readCatalogPage,
      readThreadCount: async function (hostId) {
        if (hostId !== "local") return 0;
        if (!catalogReady) await syncCatalog();
        return catalogComplete ? catalog.size : null;
      },
      notifyThread: async function (key, action) {
        if (!key || key.hostId !== "local") return;
        if (action === "remove") return removeCatalogEntry(key.threadId);
        return syncCatalog();
      },
      removeMissingEntry: async function (key) { return key?.threadId ? removeCatalogEntry(key.threadId) : false; },
      requestSync: syncCatalog,
      requestStartupSync: async function () { if (!catalogReady) await syncCatalog(); },
      subscribeStatus: function (status, changes) { return listenCatalog(catalogStatusListeners, status, changes); },
      unsubscribeStatus: function () { catalogStatusListeners.forEach(h => h.dispose()); },
      subscribeThreadObservations: function (cb) { return listenCatalog(catalogObservers, cb); },
      unsubscribeThreadObservations: function () { catalogObservers.forEach(h => h.dispose()); },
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
      getLocaleInfo: async function () { var loc = currentLocale(); return { ideLocale: loc, systemLocale: loc }; },
      getThirdPartyNotices: async function () { return { text: null }; },
      getDockIconPreviews: async function () { return null; },
    },
    settings: {
      read: async function (key) {
        if (isRemoteConfigSetting(key)) {
          var desktop = await fetchRemoteDesktopConfig(false);
          var configured = desktop && typeof desktop[key] === "string" && desktop[key] ? desktop[key] : null;
          return { configured: configured, effective: configured };
        }
        if (key === "localeOverride") {
          var localLoc = typeof persistedSettings.localeOverride === "string" && persistedSettings.localeOverride.trim()
            ? persistedSettings.localeOverride.trim() : null;
          if (localLoc) return { configured: localLoc, effective: localLoc };
          var remoteLoc = null;
          try {
            var rd = await fetchRemoteDesktopConfig(false);
            remoteLoc = rd && typeof rd.localeOverride === "string" && rd.localeOverride ? rd.localeOverride : null;
          } catch (_) {}
          return { configured: remoteLoc, effective: remoteLoc || currentLocale() };
        }
        var localVal = Object.hasOwn(persistedSettings, key) && persistedSettings[key] !== undefined
          ? persistedSettings[key] : null;
        return { configured: localVal, effective: localVal };
      },
      readAll: async function () {
        var dev = getActiveDeviceId();
        var rd = null;
        try {
          rd = await fetchRemoteDesktopConfig(false);
        } catch (_) {
          if (dev && remoteDesktopConfigCache.deviceId === dev) rd = remoteDesktopConfigCache.desktop;
        }
        var values = Object.assign({}, persistedSettings);
        var configuredValues = Object.assign({}, persistedSettings);
        delete values.projectlessWorkspaceRoot;
        delete configuredValues.projectlessWorkspaceRoot;
        var rootConfigured = rd && typeof rd.projectlessWorkspaceRoot === "string" && rd.projectlessWorkspaceRoot
          ? rd.projectlessWorkspaceRoot : null;
        values.projectlessWorkspaceRoot = rootConfigured;
        configuredValues.projectlessWorkspaceRoot = rootConfigured;
        var localLoc = typeof persistedSettings.localeOverride === "string" && persistedSettings.localeOverride.trim()
          ? persistedSettings.localeOverride.trim() : null;
        var locConfigured = localLoc || (rd && typeof rd.localeOverride === "string" && rd.localeOverride ? rd.localeOverride : null);
        values.localeOverride = locConfigured || currentLocale();
        configuredValues.localeOverride = locConfigured;
        return { values: values, configuredValues: configuredValues };
      },
      write: async function (key, value) {
        if (typeof key !== "string" || !key) return;
        if (isRemoteConfigSetting(key)) {
          var normalized = validateProjectlessRootValue(value);
          var dev = getActiveDeviceId();
          if (!dev) throw rpcError({ code: -32050, message: "请先配对并选择远程电脑" });
          await deviceRpc(dev, "config/batchWrite", {
            edits: [{ keyPath: "desktop.projectlessWorkspaceRoot", mergeStrategy: "replace", value: normalized }],
          }, { allowCached: false, timeoutMs: 20000 });
          if (Object.hasOwn(persistedSettings, "projectlessWorkspaceRoot")) {
            delete persistedSettings.projectlessWorkspaceRoot;
          }
          savePersistedSettings();
          var prevDesktop = remoteDesktopConfigCache.deviceId === dev && remoteDesktopConfigCache.desktop
            ? remoteDesktopConfigCache.desktop : { projectlessWorkspaceRoot: null, localeOverride: null };
          remoteDesktopConfigCache = {
            deviceId: dev,
            desktop: Object.assign({}, prevDesktop, { projectlessWorkspaceRoot: normalized }),
            ts: Date.now(),
          };
          notifySettingsSubscribers("projectlessWorkspaceRoot", normalized, normalized);
          return;
        }
        if (key === "localeOverride") {
          setLocalePreference(value);
          return;
        }
        persistedSettings[key] = value;
        savePersistedSettings();
        notifySettingsSubscribers(key, value === undefined ? null : value, value === undefined ? null : value);
      },
      set: async function (key, value) {
        return explicitServices.settings.write(key, value);
      },
      update: async function (patch) {
        if (patch && typeof patch === "object") {
          for (var k of Object.keys(patch)) {
            await explicitServices.settings.write(k, patch[k]);
          }
        }
        return explicitServices.settings.readAll();
      },
      subscribe: async function (keyOrNull, cbStub) {
        var key = null;
        var rawCb = cbStub;
        if (cbStub === undefined && (typeof keyOrNull === "function" ||
            (keyOrNull && typeof keyOrNull === "object" &&
              (typeof keyOrNull.dup === "function" || typeof keyOrNull.call === "function")))) {
          rawCb = keyOrNull;
        } else {
          key = keyOrNull == null ? null : String(keyOrNull);
        }
        var cb = dupIfRpc(rawCb);
        if (typeof cb !== "function") return makeDisposable();
        var entry = { key: key, cb: cb };
        settingsSubscribers.add(entry);
        var dispose = makeDisposable(function () {
          settingsSubscribers.delete(entry);
          try {
            if (cb && cb[Symbol.dispose]) cb[Symbol.dispose]();
            else if (cb && typeof cb.dispose === "function") cb.dispose();
          } catch (_) {}
        });
        try { if (cb && typeof cb.onRpcBroken === "function") cb.onRpcBroken(function () { dispose.unsubscribe(); }); } catch (_) {}
        return dispose;
      },
    },
    httpFetch: {
      fetch: async function (id, opts) {
        var o = opts || {};
        var url = String(o.url || "");
        var method = String(o.method || "GET").toUpperCase();
        try { debug.httpFetchUrls.push(method + " " + url.split(/[?#]/)[0]); if (debug.httpFetchUrls.length > 120) debug.httpFetchUrls.shift(); } catch (_) {}
        var ttsBody = buildTtsHttpFetchBody(url, method, o);
        if (ttsBody) return performTtsHttpFetch(id, ttsBody);
        var payload = "";
        var payloadBytes = new Uint8Array(0);
        var status = 200;
        var isLoopback = false;
        var stub = usageResponse(url);
        isLoopback = !stub && urlHostOf(url)?.sameOrigin && url.startsWith(window.location.origin + "/");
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
          if (stub) payload = JSON.stringify(stub);
          else if (url.indexOf("/accounts/optimized/check") !== -1) payload = JSON.stringify({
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
      cancel: async function (id) {
        var key = String(id);
        var ctrl = ttsHttpFetchControllers.get(key);
        if (ctrl) {
          ttsHttpFetchControllers.delete(key);
          try { ctrl.abort(); } catch (_) {}
        }
      },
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
    "savedCustomSections", "copilot",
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
      setHistoryViewport(...args) { return this.orig.setHistoryViewport(...args); }
      expandTurn(...args) { return this.orig.expandTurn(...args); }
      collapseTurn(...args) { return this.orig.collapseTurn(...args); }
      setItemDetailsOpen(...args) { return this.orig.setItemDetailsOpen(...args); }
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

    var makeBridgeTarget = function (hostId, scopeLabel, boundTarget) {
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
        var sw = boundTarget || findSwManager(hostId);
        if (!sw && !["request", "sendRequest", "getAuthStatus", "subscribeAuthStatus", "getAccount", "readAccount", "readAccountInfo", "readConfigValues"].includes(methodName)) {
          sw = await waitForSwManager(hostId, 15000);
        }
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
            var dupCb = cArgs[0];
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
          if (methodName === "readConfigValues" && !sw?.readConfigValues) return {};
          var wantLease = isSubscriptionMethod(methodName);
          var finalizeValue = function (val) {
            if (val instanceof cw.RpcTarget) {
              if (!wantLease) cleanupAll();
              return val;
            }
            // The renderer has its own Cap'n Web realm. Re-export the nested
            // coordinator through this session instead of cloning private fields.
            if (methodName === "getTurnCoordinator" && val) {
              cleanupAll();
              return makeBridgeTarget(hostId, "turnCoordinator", val);
            }
            if (isLeaseLike(val) || wantLease) {
              if (val === undefined && !wantLease) { cleanupAll(); return {}; }
              return new BaseLease(val, cleanupAll);
            }
            cleanupAll();
            return val;
          };
          var fn = sw?.[methodName];
          if (typeof fn !== "function") {
            debug.missingMethods[scopeLabel + "." + methodName] = (debug.missingMethods[scopeLabel + "." + methodName] || 0) + 1;
            if (methodName === "request" || methodName === "sendRequest") {
              var p0 = cArgs[0] || {};
              var reqObj = typeof p0 === "string" ? { method: p0, params: cArgs[1] } : p0.request || p0;
              if (!reqObj.method) throw rpcError({ code: -32602, message: "Missing RPC method" });
              var result = await rendererRequest(String(reqObj.method), reqObj.params || {}, { timeoutMs: p0.timeoutMs });
              cleanupAll();
              return result;
            }
            throw rpcError({ code: -32601, message: "Unsupported manager method: " + methodName });
          }
          var r = fn.apply(sw, cArgs);
          if (r && typeof r.then === "function") {
            return Promise.resolve(r).then(function (val) {
              if ((methodName === "request" || methodName === "sendRequest") && val && val.ok === false) {
                cleanupAll();
                throw rpcError(val);
              }
              return finalizeValue(val);
            }, function (err) { cleanupAll(); throw err; });
          }
          if ((methodName === "request" || methodName === "sendRequest") && r && r.ok === false) {
            cleanupAll();
            throw rpcError(r);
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
          if (prop === Symbol.dispose && boundTarget) return function () { boundTarget[Symbol.dispose]?.(); };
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
            supportsTranscriptToolUpdates: typeof sw.ensureConversationFirstPage === "function",
            supportsRemoteFirstSendAdmission: false,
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
    accountOwner: function () { return { kind: "chatgpt", accountId: "acc-codexrm", userId: "user-codexrm" }; },
    activeDeviceId: null,
    ready: publicReady,
    bridgeReady: bridgeReady,
    getActiveDeviceId: getActiveDeviceId,
    getState: function () { return state; },
    getDebug: function () { return debug; },
    getProjectStore: function () { return projectStore; },
    refreshProjects: function () { return refreshProjectsAndCatalog(getActiveDeviceId(), true); },
    getLocale: currentLocale,
    setLocale: setLocalePreference,
    models: {
      list: function (opts) { return loadModelCatalogState(getActiveDeviceId(), opts || {}); },
      select: function (providerId, model) { return setDraftModelSelection(getActiveDeviceId(), providerId, model); },
      getSelection: function () { return getDraftModelSelection(getActiveDeviceId()); },
      switchThread: function (threadId, providerId, model) {
        return ensureThreadProviderSwitched(getActiveDeviceId(), threadId, providerId, model);
      },
    },
    postNative: postNative,
    api: apiJSON,
    tts: ttsApi,
    nativeFetch: localFetch,
    mentionedFiles: function () { return Array.from(mentionedFiles.values()).filter(f => f.deviceId === getActiveDeviceId()).reverse(); },
    navigate: function (threadId) {
      dispatchBusMessage({ type: "navigate-to-route", path: threadId ? "/local/" + encodeURIComponent(threadId) : "/" });
    },
    selectWorkspace: async function (deviceId, path) {
      if (deviceId !== getActiveDeviceId()) throw new Error("远程设备已切换");
      await Promise.all(draftWrites.values());
      safeSetLS("codexrm:workspace:" + deviceId, path);
      workspaceRootsCache = null;
      if (typeof path === "string" && path.trim()) draftWorkspace = path.trim();
      await refreshProjectsAndCatalog(deviceId, true);
      try {
        window.dispatchEvent(new CustomEvent("codexrm:workspace-changed", { detail: { deviceId: deviceId, path: path } }));
      } catch (_) {}
      return { ok: true, path: path };
    },
    switchDevice: async function (deviceId) {
      await Promise.all(draftWrites.values());
      var res = await apiJSON("/api/client/devices/" + encodeURIComponent(deviceId) + "/select", { method: "POST", body: {} });
      if (res && res.ok) {
        draftDevice = null;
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
      replayApprovals();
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

  function resolvePersistedAtomsReady() {
    if (persistedAtomsReadyResolve) {
      persistedAtomsReadyResolve();
      persistedAtomsReadyResolve = null;
    }
  }
  setTimeout(resolvePersistedAtomsReady, 5000);

  function start() {
    try {
      installImgScrubber();
      if (!document.documentElement) { resolvePersistedAtomsReady(); return; }
      bootstrapAuth().then(async function (boot) {
        connectEventsWS();
        await Promise.all([
          loadDrafts().catch(e => recordError("drafts", e.message)),
          apiJSON("/api/client/persisted-atoms").then(function (res) {
            if (res?.state) {
              var dev = getActiveDeviceId();
              if (projectStore && dev) {
                var pKey = projectStore.getStorageKey(dev);
                if (res.state[pKey] != null && res.state[pKey] !== "") {
                  try {
                    projectStore.loadPersistedSnapshot(dev, res.state[pKey]);
                    var snap = projectStore.getPersistedSnapshot(dev);
                    safeSetLS(pKey, typeof snap === "string" ? snap : JSON.stringify(snap));
                  } catch (_) {}
                }
              }
              atomState = Object.assign({}, atomState, sharedAtoms(res.state));
            }
            if (projectStore) projectStore.applyDefaultAtoms(atomState);
            safeSetLS("codexrm:persistedAtoms", JSON.stringify(sharedAtoms(atomState)));
          }).catch(e => {
            if (projectStore) projectStore.applyDefaultAtoms(atomState);
            recordError("persisted-atoms", e.message);
          }).finally(function () {
            resolvePersistedAtomsReady();
          }),
        ]);
        var bootDev = getActiveDeviceId();
        if (projectStore && bootDev) {
          // Bound initial wait so offline startup stays snappy while online launches render projects immediately.
          await Promise.race([
            refreshProjectsAndCatalog(bootDev, true),
            new Promise(function (resolve) { setTimeout(resolve, 1800); }),
          ]);
        }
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
