(() => {
  "use strict";

  if (typeof window === "undefined" || typeof document === "undefined" || typeof navigator === "undefined") return;

  // Prevent duplicate SW listeners and duplicate toast DOM if the script is evaluated twice.
  const INIT_FLAG = "__codexrmPwaInitialized";
  if (window[INIT_FLAG]) return;
  try {
    window[INIT_FLAG] = true;
  } catch {
    // Non-extensible window mocks still work via per-listener state guards below.
  }

  if (!("serviceWorker" in navigator) || !navigator.serviceWorker) return;

  const RELOAD_GUARD_KEY = "codexrm:pwa-reload-at";
  const RELOAD_GUARD_WINDOW_MS = 30_000;
  const ACTIVATION_TIMEOUT_MS = 15_000;
  const UPDATE_CHECK_MIN_INTERVAL_MS = 60_000;
  const RECOVERY_FEEDBACK_MS = 6_000;

  let statusUI = null;
  let registration = null;
  let waitingWorker = null;
  let updateRequested = false;
  let reloading = false;
  let updateCheckInFlight = false;
  let lastUpdateCheckAt = 0;
  let activationTimer = null;
  let feedbackTimer = null;
  let offlineNotified = navigator.onLine === false;
  let memoryReloadAt = 0;
  const watchedWorkers = new WeakSet();

  const scheduleTimeout = (fn, ms) => (typeof setTimeout === "function" ? setTimeout(fn, ms) : null);
  const cancelTimeout = (id) => {
    if (id !== null && typeof clearTimeout === "function") clearTimeout(id);
  };

  function readReloadStamp() {
    try {
      if (typeof sessionStorage !== "undefined" && sessionStorage) {
        const stored = Number(sessionStorage.getItem(RELOAD_GUARD_KEY) || 0);
        if (Number.isFinite(stored) && stored > 0) return Math.max(stored, memoryReloadAt);
      }
    } catch {
      // Storage can be denied in private/sandboxed contexts; fall back to memory stamp.
    }
    return memoryReloadAt;
  }

  function recordReloadStamp(now) {
    memoryReloadAt = now;
    try {
      if (typeof sessionStorage !== "undefined" && sessionStorage) {
        sessionStorage.setItem(RELOAD_GUARD_KEY, String(now));
      }
    } catch {
      // Memory stamp still guards this page lifetime.
    }
  }

  function reloadRecentlyAttempted() {
    const last = readReloadStamp();
    return last > 0 && Math.abs(Date.now() - last) < RELOAD_GUARD_WINDOW_MS;
  }

  function ensureStatusUI() {
    if (statusUI) return statusUI;

    const element = document.createElement("div");
    element.setAttribute("role", "status");
    element.setAttribute("aria-live", "polite");
    Object.assign(element.style, {
      position: "fixed",
      right: "calc(16px + env(safe-area-inset-right, 0px))",
      bottom: "calc(16px + env(safe-area-inset-bottom, 0px))",
      zIndex: "10000",
      maxWidth: "min(420px, calc(100vw - 32px - env(safe-area-inset-left, 0px) - env(safe-area-inset-right, 0px)))",
      padding: "12px",
      border: "1px solid var(--border, #34465a)",
      borderRadius: "16px",
      background: "var(--surface, #1d2b3a)",
      color: "var(--text, #eef4fb)",
      boxShadow: "0 8px 30px rgb(0 0 0 / 35%)",
      font: "14px/1.5 system-ui, sans-serif",
    });
    element.hidden = true;

    const feedback = document.createElement("p");
    feedback.style.margin = "0";
    feedback.hidden = true;

    const updateSection = document.createElement("div");
    updateSection.style.marginTop = "8px";
    updateSection.hidden = true;
    const updateText = document.createElement("span");
    const updateButton = document.createElement("button");
    updateButton.type = "button";
    updateButton.textContent = "立即更新";
    updateButton.style.marginLeft = "12px";
    updateButton.style.minHeight = "44px";
    updateSection.append(updateText, updateButton);

    const dismiss = document.createElement("button");
    dismiss.type = "button";
    dismiss.textContent = "关闭提示";
    dismiss.style.marginTop = "8px";
    dismiss.style.minHeight = "44px";
    dismiss.hidden = true;

    element.append(feedback, updateSection, dismiss);
    const host = document.body || document.documentElement;
    if (host) host.appendChild(element);

    statusUI = { element, feedback, updateSection, updateText, updateButton, dismiss, updateAction: null };

    const syncVisibility = () => {
      statusUI.dismiss.hidden = statusUI.feedback.hidden;
      statusUI.element.hidden = statusUI.feedback.hidden && statusUI.updateSection.hidden;
    };
    dismiss.addEventListener("click", () => {
      cancelTimeout(feedbackTimer);
      feedbackTimer = null;
      statusUI.feedback.hidden = true;
      statusUI.feedback.textContent = "";
      syncVisibility();
    });
    updateButton.addEventListener("click", () => {
      const action = statusUI.updateAction;
      if (typeof action !== "function") return;
      try {
        action();
      } catch (error) {
        console.warn("CodexRM update action failed", error);
        updateRequested = false;
        setUpdateMessage("新版本就绪 · 更新出现异常，请重试", false);
      }
    });
    statusUI.syncVisibility = syncVisibility;
    return statusUI;
  }

  function showFeedback(message, { autoHideMs = 0 } = {}) {
    const ui = ensureStatusUI();
    cancelTimeout(feedbackTimer);
    feedbackTimer = null;
    ui.feedback.textContent = message;
    ui.feedback.hidden = false;
    ui.syncVisibility();
    if (autoHideMs > 0) {
      feedbackTimer = scheduleTimeout(() => {
        feedbackTimer = null;
        // Never let a stale timer hide a newer message or touch the update prompt.
        if (ui.feedback.textContent !== message) return;
        ui.feedback.hidden = true;
        ui.feedback.textContent = "";
        ui.syncVisibility();
      }, autoHideMs);
    }
  }

  function showUpdate(action) {
    if (reloading) return;
    const ui = ensureStatusUI();
    ui.updateAction = action;
    ui.updateText.textContent = "新版本就绪";
    ui.updateButton.disabled = false;
    ui.updateSection.hidden = false;
    ui.syncVisibility();
  }

  function setUpdateMessage(message, busy = false) {
    const ui = ensureStatusUI();
    ui.updateText.textContent = message;
    ui.updateButton.disabled = busy;
    ui.updateSection.hidden = false;
    ui.syncVisibility();
  }

  function clearActivationTimer() {
    cancelTimeout(activationTimer);
    activationTimer = null;
  }

  function showReadyUpdate(worker) {
    if (!worker || updateRequested || reloading) return;
    waitingWorker = worker;
    showUpdate(requestUpdate);
  }

  function requestUpdate() {
    if (updateRequested || reloading) return;

    let worker = registration?.waiting || waitingWorker;
    if (worker && worker.state === "redundant" && registration?.waiting && registration.waiting !== worker) {
      worker = registration.waiting;
    }
    if (!worker) {
      setUpdateMessage("暂无可用的新版本，请稍后重试", false);
      return;
    }
    if (worker.state && worker.state !== "installed" && worker.state !== "waiting") {
      waitingWorker = null;
      setUpdateMessage("新版本尚未就绪，请稍后重试", false);
      showFeedback("当前版本还未完成安装，暂不能更新，请稍后再试。", { autoHideMs: 6_000 });
      return;
    }

    let allowed = false;
    try {
      const event = new CustomEvent("codexrm:pwa-reload", { cancelable: true });
      allowed = window.dispatchEvent(event) !== false && !event.defaultPrevented;
    } catch (error) {
      console.warn("CodexRM update preparation failed", error);
      setUpdateMessage("新版本就绪 · 无法确认发送状态，请稍后重试", false);
      return;
    }
    if (!allowed) {
      setUpdateMessage("新版本就绪 · 消息发送确认后可更新", false);
      return;
    }

    updateRequested = true;
    setUpdateMessage("正在更新…", true);
    try {
      worker.postMessage({ type: "SKIP_WAITING" });
    } catch (error) {
      updateRequested = false;
      setUpdateMessage("新版本就绪 · 更新未能启动，请重试", false);
      console.warn("CodexRM update activation failed", error);
      showFeedback("无法启动更新，当前页面保持不变。");
      return;
    }

    clearActivationTimer();
    activationTimer = scheduleTimeout(() => {
      activationTimer = null;
      if (!updateRequested || reloading) return;
      // Never leave the UI stuck at "正在更新…" if SKIP_WAITING gets no response.
      updateRequested = false;
      setUpdateMessage("新版本就绪 · 更新响应超时，请重试", false);
      showFeedback("更新等待超时，当前页面未刷新，可重试更新或手动刷新。", { autoHideMs: 10_000 });
    }, ACTIVATION_TIMEOUT_MS);
  }

  function watchInstalling(worker) {
    if (!worker || watchedWorkers.has(worker)) return;
    watchedWorkers.add(worker);
    let settled = false;
    const cleanup = () => worker.removeEventListener?.("statechange", checkState);
    const checkState = () => {
      if (settled) return;
      if (worker.state === "installed") {
        settled = true;
        cleanup();
        if (navigator.serviceWorker.controller) {
          showReadyUpdate(registration?.waiting || worker);
        }
      } else if (worker.state === "redundant") {
        settled = true;
        cleanup();
        if (waitingWorker === worker) waitingWorker = null;
      }
    };
    worker.addEventListener("statechange", checkState);
    checkState();
  }

  function checkForUpdate() {
    if (!registration || typeof registration.update !== "function") return;
    if (updateRequested || reloading || updateCheckInFlight) return;
    if (navigator.onLine === false) return;
    const now = Date.now();
    if (now - lastUpdateCheckAt < UPDATE_CHECK_MIN_INTERVAL_MS) return;

    updateCheckInFlight = true;
    lastUpdateCheckAt = now;
    let request;
    try {
      request = registration.update();
    } catch {
      updateCheckInFlight = false;
      return;
    }
    Promise.resolve(request)
      .catch(() => {
        // Reconnect checks on flaky networks are best-effort; never spam toasts.
      })
      .then(() => {
        updateCheckInFlight = false;
        if (registration?.waiting && !updateRequested && !reloading) {
          showReadyUpdate(registration.waiting);
        }
      });
  }

  navigator.serviceWorker.addEventListener?.("controllerchange", () => {
    if (!updateRequested || reloading) return;
    if (reloadRecentlyAttempted()) {
      // Cross-page reload-loop guard: a recent reload already ran, so never auto-reload again.
      updateRequested = false;
      reloading = true;
      clearActivationTimer();
      setUpdateMessage("新版本已就绪 · 为避免重复刷新，请稍后手动刷新", false);
      showFeedback("已阻止短时间内重复自动刷新；新版本已激活，您可在方便时手动刷新页面。", { autoHideMs: 15_000 });
      return;
    }

    reloading = true;
    clearActivationTimer();
    try {
      window.dispatchEvent(new CustomEvent("codexrm:pwa-before-reload"));
    } catch (error) {
      console.warn("CodexRM pre-reload preparation failed", error);
    }
    recordReloadStamp(Date.now());
    try {
      window.location.reload();
    } catch (error) {
      console.warn("CodexRM page reload failed", error);
    }
  });

  window.addEventListener("offline", () => {
    offlineNotified = true;
    if (reloading) return;
    showFeedback("网络连接已断开，离线缓存仍可使用；恢复联网后将自动重连。");
  });

  window.addEventListener("online", () => {
    if (reloading || navigator.onLine === false) return;
    const shouldNotify = offlineNotified;
    offlineNotified = false;
    if (registration?.waiting && !updateRequested) showReadyUpdate(registration.waiting);
    if (shouldNotify) {
      showFeedback("网络已恢复，正在重新连接并检查更新。", { autoHideMs: RECOVERY_FEEDBACK_MS });
    }
    checkForUpdate();
  });

  document.addEventListener?.("visibilitychange", () => {
    if (reloading || document.visibilityState !== "visible") return;
    if (navigator.onLine === false) return;
    checkForUpdate();
  });

  const onLoad = async () => {
    try {
      registration = await navigator.serviceWorker.register("/sw.js", { scope: "/" });
      // register() already performs an update check; avoid immediate redundant update() calls.
      lastUpdateCheckAt = Date.now();
      if (registration.waiting) showReadyUpdate(registration.waiting);
      watchInstalling(registration.installing);
      registration.addEventListener("updatefound", () => {
        if (reloading) return;
        watchInstalling(registration.installing);
      });
    } catch (error) {
      console.warn("CodexRM offline cache registration failed", error);
      showFeedback("离线功能暂不可用，但不影响当前使用；可稍后刷新重试。");
    }
  };

  if (document.readyState === "complete") {
    void onLoad();
  } else {
    window.addEventListener("load", () => void onLoad(), { once: true });
  }
})();
