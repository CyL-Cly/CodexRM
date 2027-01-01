import { readFileSync } from "node:fs";
import vm from "node:vm";
import test from "node:test";
import assert from "node:assert/strict";

class FakeEvent {
  constructor(type, { cancelable = false } = {}) {
    this.type = type;
    this.cancelable = cancelable;
    this.defaultPrevented = false;
  }
  preventDefault() {
    if (this.cancelable) this.defaultPrevented = true;
  }
}

class FakeCustomEvent extends FakeEvent {
  constructor(type, options = {}) {
    super(type, options);
    this.detail = options.detail;
  }
}

class FakeEventTarget {
  constructor() {
    this.listeners = new Map();
  }
  addEventListener(type, listener, options = {}) {
    const handlers = this.listeners.get(type) || [];
    handlers.push({ listener, once: options === true || options?.once === true });
    this.listeners.set(type, handlers);
  }
  removeEventListener(type, listener) {
    const handlers = this.listeners.get(type) || [];
    const index = handlers.findIndex((entry) => entry.listener === listener);
    if (index >= 0) handlers.splice(index, 1);
  }
  dispatchEvent(event) {
    event.target = this;
    for (const entry of [...(this.listeners.get(event.type) || [])]) {
      if (entry.once) {
        const handlers = this.listeners.get(event.type);
        const index = handlers.indexOf(entry);
        if (index >= 0) handlers.splice(index, 1);
      }
      entry.listener.call(this, event);
    }
    return !event.defaultPrevented;
  }
}

class FakeElement extends FakeEventTarget {
  constructor(tagName) {
    super();
    this.tagName = tagName.toUpperCase();
    this.children = [];
    this.attributes = new Map();
    this.style = {};
    this.hidden = false;
    this.disabled = false;
    this._textContent = "";
  }
  set textContent(value) {
    this._textContent = String(value);
    this.children = [];
  }
  get textContent() {
    return this._textContent + this.children.map((child) => child.textContent).join("");
  }
  setAttribute(name, value) {
    this.attributes.set(name, String(value));
  }
  getAttribute(name) {
    return this.attributes.get(name) ?? null;
  }
  append(...children) {
    for (const child of children) this.appendChild(child);
  }
  appendChild(child) {
    child.parentNode = this;
    this.children.push(child);
    return child;
  }
}

function createWorker(state = "waiting") {
  const worker = new FakeEventTarget();
  worker.state = state;
  worker.messages = [];
  worker.postMessage = (message) => worker.messages.push(message);
  return worker;
}

function settle() {
  return new Promise((resolve) => setImmediate(resolve));
}

function createHarness({
  serviceWorker = false,
  controller = null,
  waiting = null,
  registerError = null,
  online = undefined,
  readyState = undefined,
  sessionStorageData = new Map(),
  storageThrows = false,
  updateImpl = null,
} = {}) {
  const body = new FakeElement("body");
  const document = new FakeEventTarget();
  document.body = body;
  document.documentElement = body;
  document.visibilityState = "visible";
  if (readyState !== undefined) document.readyState = readyState;
  document.createElement = (tagName) => new FakeElement(tagName);
  const window = new FakeEventTarget();
  window.location = {
    reloads: 0,
    reload() { this.reloads += 1; },
  };

  const navigator = {};
  if (online !== undefined) navigator.onLine = online;
  let container = null;
  let registration = null;
  const registrations = [];
  const updateCalls = [];
  if (serviceWorker) {
    registration = new FakeEventTarget();
    registration.waiting = waiting;
    registration.installing = null;
    registration.update = () => {
      updateCalls.push(Date.now());
      if (updateImpl) return updateImpl(registration);
      return Promise.resolve();
    };
    container = new FakeEventTarget();
    container.controller = controller;
    container.register = async (path, options) => {
      registrations.push({ path, options });
      if (registerError) throw registerError;
      return registration;
    };
    navigator.serviceWorker = container;
  }

  const sessionStorage = storageThrows
    ? {
        getItem() { throw new Error("SecurityError"); },
        setItem() { throw new Error("SecurityError"); },
        removeItem() { throw new Error("SecurityError"); },
      }
    : {
        getItem: (key) => (sessionStorageData.has(key) ? sessionStorageData.get(key) : null),
        setItem: (key, value) => { sessionStorageData.set(key, String(value)); },
        removeItem: (key) => { sessionStorageData.delete(key); },
      };

  // Manual fake timers + clock: deterministic in tests and never keep Node's event loop alive.
  const clock = { now: 1_700_000_000_000 };
  class FakeDate extends Date {
    constructor(...args) {
      if (args.length === 0) super(clock.now);
      else super(...args);
    }
    static now() { return clock.now; }
  }
  const timers = new Map();
  let nextTimerId = 1;
  const fakeSetTimeout = (fn, ms = 0) => {
    const id = nextTimerId++;
    timers.set(id, { fn, at: clock.now + Number(ms || 0) });
    return id;
  };
  const fakeClearTimeout = (id) => { timers.delete(id); };
  const runDueTimers = (through) => {
    while (true) {
      const due = [...timers.entries()]
        .filter(([, entry]) => entry.at <= through)
        .sort((a, b) => a[1].at - b[1].at);
      if (!due.length) break;
      for (const [id] of due) timers.delete(id);
      for (const [, entry] of due) entry.fn();
    }
  };

  const warnings = [];
  const context = vm.createContext({
    window,
    document,
    navigator,
    sessionStorage,
    Date: FakeDate,
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
    CustomEvent: FakeCustomEvent,
    console: { warn: (...args) => warnings.push(args) },
  });
  const scriptSource = readFileSync(new URL("pwa.js", import.meta.url), "utf8");
  vm.runInContext(scriptSource, context);

  return {
    window,
    document,
    navigator,
    registration,
    container,
    registrations,
    warnings,
    updateCalls,
    sessionStorageData,
    reExecute() {
      vm.runInContext(scriptSource, context);
    },
    advanceTime(ms) {
      clock.now += ms;
      runDueTimers(clock.now);
    },
    runTimers() {
      runDueTimers(Infinity);
    },
    timerCount() {
      return timers.size;
    },
    async load() {
      window.dispatchEvent(new FakeEvent("load"));
      await settle();
    },
    async click(element) {
      element.dispatchEvent(new FakeEvent("click"));
      await settle();
    },
    statusRegions() {
      const regions = [];
      const visit = (node) => {
        if (node.getAttribute?.("role") === "status") regions.push(node);
        for (const child of node.children || []) visit(child);
      };
      visit(body);
      return regions;
    },
    visibleText() {
      const visit = (node) => {
        if (node.hidden) return "";
        return node._textContent + (node.children || []).map(visit).join("");
      };
      return visit(body);
    },
    updateButton() {
      let result = null;
      const visit = (node) => {
        if (node.tagName === "BUTTON" && node.textContent === "立即更新") result = node;
        for (const child of node.children || []) visit(child);
      };
      visit(body);
      return result;
    },
  };
}

test("PWA feedback stays inside the bottom and landscape safe areas", async () => {
  const harness = createHarness({ serviceWorker: true, controller: {}, waiting: createWorker() });
  await harness.load();
  const [status] = harness.statusRegions();
  assert.equal(status.style.bottom, "calc(16px + env(safe-area-inset-bottom, 0px))");
  assert.equal(status.style.right, "calc(16px + env(safe-area-inset-right, 0px))");
  assert.match(status.style.maxWidth, /100vw - 32px - env\(safe-area-inset-left, 0px\) - env\(safe-area-inset-right, 0px\)/);
  assert.equal(harness.updateButton().style.minHeight, "44px");
});

test("Apple home screens use the versioned 180px PNG", () => {
  const html = readFileSync(new URL("index.html", import.meta.url), "utf8");
  const version = html.match(/\/pwa\.js\?v=([\d-]+)/)[1];
  assert.ok(html.includes(`rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png?v=${version}"`));
  const png = readFileSync(new URL("apple-touch-icon.png", import.meta.url));
  assert.deepEqual([png.readUInt32BE(16), png.readUInt32BE(20)], [180, 180]);
});

test("service-worker registration failure produces non-blocking visible feedback", async () => {
  const harness = createHarness({ serviceWorker: true, registerError: new Error("registration denied") });
  await harness.load();
  assert.equal(harness.registrations.length, 1);
  assert.match(harness.visibleText(), /离线功能暂不可用.*不影响当前使用/);
  assert.equal(harness.warnings.length, 1);
});

test("waiting update honors cancellation, activates only when allowed and reloads once", async () => {
  const worker = createWorker();
  const harness = createHarness({ serviceWorker: true, controller: {}, waiting: worker });
  await harness.load();
  assert.match(harness.visibleText(), /新版本就绪/);
  const updateButton = harness.updateButton();
  assert.ok(updateButton);

  const preparing = [];
  harness.window.addEventListener("codexrm:pwa-before-reload", () => {
    preparing.push(harness.window.location.reloads);
  });
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.deepEqual(preparing, []);

  let reloadEvent;
  harness.window.addEventListener("codexrm:pwa-reload", (event) => {
    reloadEvent = event;
    event.preventDefault();
  }, { once: true });
  await harness.click(updateButton);
  assert.equal(reloadEvent.cancelable, true);
  assert.equal(worker.messages.length, 0);
  assert.equal(harness.window.location.reloads, 0);
  assert.equal(updateButton.disabled, false);
  assert.match(harness.visibleText(), /消息发送确认后可更新/);

  await harness.click(updateButton);
  assert.equal(worker.messages.length, 1);
  assert.equal(worker.messages[0].type, "SKIP_WAITING");
  assert.equal(updateButton.disabled, true);
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(harness.window.location.reloads, 1);
  assert.deepEqual(preparing, [0]);
});

test("updatefound shows ready UI only after an updated worker is installed", async () => {
  const harness = createHarness({ serviceWorker: true, controller: {} });
  await harness.load();
  assert.equal(harness.statusRegions().length, 0);

  const worker = createWorker("installing");
  harness.registration.installing = worker;
  harness.registration.dispatchEvent(new FakeEvent("updatefound"));
  assert.equal(harness.statusRegions().length, 0);
  worker.state = "installed";
  harness.registration.waiting = worker;
  worker.dispatchEvent(new FakeEvent("statechange"));
  assert.match(harness.visibleText(), /新版本就绪/);
  assert.ok(harness.updateButton());

  const firstInstall = createHarness({ serviceWorker: true });
  await firstInstall.load();
  const installing = createWorker("installing");
  firstInstall.registration.installing = installing;
  firstInstall.registration.dispatchEvent(new FakeEvent("updatefound"));
  installing.state = "installed";
  installing.dispatchEvent(new FakeEvent("statechange"));
  assert.equal(firstInstall.statusRegions().length, 0);
});

test("unrequested controllerchange never reloads and never shows prompts", async () => {
  const harness = createHarness({ serviceWorker: true, controller: {}, waiting: null });
  await harness.load();
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(harness.window.location.reloads, 0);
  assert.equal(harness.statusRegions().length, 0);

  // A waiting update that the user has not accepted must not reload on background controllerchange.
  const waiting = createWorker("waiting");
  const withPrompt = createHarness({ serviceWorker: true, controller: {}, waiting });
  await withPrompt.load();
  assert.match(withPrompt.visibleText(), /新版本就绪/);
  withPrompt.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(withPrompt.window.location.reloads, 0, "prompt alone never triggers reload");
});

test("cross-page reload-loop guard blocks repeated auto reloads sharing sessionStorage", async () => {
  const store = new Map();
  const worker1 = createWorker("waiting");
  const first = createHarness({ serviceWorker: true, controller: {}, waiting: worker1, sessionStorageData: store });
  await first.load();
  await first.click(first.updateButton());
  first.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(first.window.location.reloads, 1);
  assert.ok(store.get("codexrm:pwa-reload-at"), "reload timestamp persisted in sessionStorage");

  // Simulate the freshly reloaded page immediately seeing another waiting worker / controllerchange.
  const worker2 = createWorker("waiting");
  const second = createHarness({ serviceWorker: true, controller: {}, waiting: worker2, sessionStorageData: store });
  let beforeReloadCount = 0;
  second.window.addEventListener("codexrm:pwa-before-reload", () => { beforeReloadCount += 1; });
  await second.load();
  second.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(second.window.location.reloads, 0);

  await second.click(second.updateButton());
  assert.equal(worker2.messages.length, 1, "user-initiated SKIP_WAITING still attempted");
  second.container.dispatchEvent(new FakeEvent("controllerchange"));
  second.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(second.window.location.reloads, 0, "loop guard blocks immediate second auto reload");
  assert.equal(beforeReloadCount, 0, "pwa-before-reload is not dispatched when reload is blocked");
  assert.match(second.visibleText(), /手动刷新/);
  assert.match(second.visibleText(), /重复刷新/);
});

test("reload loop guard tolerates sessionStorage SecurityError and still reloads once", async () => {
  const worker = createWorker("waiting");
  const harness = createHarness({
    serviceWorker: true, controller: {}, waiting: worker, storageThrows: true,
  });
  await harness.load();
  await harness.click(harness.updateButton());
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(harness.window.location.reloads, 1);
  assert.equal(worker.messages.length, 1);
});

test("compose/send veto defers update and draft-save hook fires only on real reload", async () => {
  const worker = createWorker("waiting");
  const harness = createHarness({ serviceWorker: true, controller: {}, waiting: worker });
  let sending = true;
  let draftsSaved = 0;
  harness.window.addEventListener("codexrm:pwa-reload", (event) => {
    if (sending) event.preventDefault();
  });
  harness.window.addEventListener("codexrm:pwa-before-reload", () => { draftsSaved += 1; });

  await harness.load();
  const button = harness.updateButton();
  await harness.click(button);
  assert.equal(worker.messages.length, 0);
  assert.equal(draftsSaved, 0);

  // Even if controller changes elsewhere while user is composing/sending, never auto reload.
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(harness.window.location.reloads, 0);
  assert.equal(draftsSaved, 0);

  sending = false;
  await harness.click(button);
  assert.equal(worker.messages.length, 1);
  assert.equal(draftsSaved, 0, "draft session handoff happens at reload, not before confirmation");
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(harness.window.location.reloads, 1);
  assert.equal(draftsSaved, 1);
});

test("postMessage failure and activation timeout both recover and allow clean retry", async () => {
  // Case A: postMessage throws synchronously once.
  const worker = createWorker("waiting");
  const originalPost = worker.postMessage;
  let failPost = true;
  worker.postMessage = (message) => {
    if (failPost) throw new Error("worker gone");
    return originalPost(message);
  };
  const harness = createHarness({ serviceWorker: true, controller: {}, waiting: worker });
  await harness.load();
  const button = harness.updateButton();
  await harness.click(button);
  assert.equal(button.disabled, false, "button re-enabled after postMessage failure");
  assert.match(harness.visibleText(), /更新未能启动/);
  assert.equal(harness.warnings.length, 1);
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(harness.window.location.reloads, 0, "failed activation never reloads on stray controllerchange");

  failPost = false;
  await harness.click(button);
  assert.equal(worker.messages.length, 1);
  assert.equal(button.disabled, true);
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(harness.window.location.reloads, 1);

  // Case B: SKIP_WAITING posted but controllerchange never arrives (watchdog timeout).
  const worker2 = createWorker("waiting");
  const timeoutHarness = createHarness({ serviceWorker: true, controller: {}, waiting: worker2 });
  await timeoutHarness.load();
  const button2 = timeoutHarness.updateButton();
  await timeoutHarness.click(button2);
  assert.equal(button2.disabled, true);
  assert.equal(timeoutHarness.timerCount(), 1, "activation watchdog scheduled");
  timeoutHarness.runTimers();
  assert.equal(button2.disabled, false, "timeout re-enables update button");
  assert.match(timeoutHarness.visibleText(), /超时/);
  timeoutHarness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(timeoutHarness.window.location.reloads, 0, "late controllerchange after timeout does not reload");

  await timeoutHarness.click(button2);
  assert.equal(worker2.messages.length, 2, "retry posts SKIP_WAITING again");
  timeoutHarness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(timeoutHarness.window.location.reloads, 1);
});

test("redundant or still-installing workers never receive SKIP_WAITING and update busy UI stays intact", async () => {
  const redundant = createWorker("redundant");
  const harness = createHarness({ serviceWorker: true, controller: {}, waiting: redundant });
  await harness.load();
  await harness.click(harness.updateButton());
  assert.equal(redundant.messages.length, 0);
  assert.equal(harness.updateButton().disabled, false);
  assert.match(harness.visibleText(), /尚未就绪/);
  harness.container.dispatchEvent(new FakeEvent("controllerchange"));
  assert.equal(harness.window.location.reloads, 0);

  const ready = createWorker("waiting");
  const active = createHarness({ serviceWorker: true, controller: {}, waiting: ready });
  await active.load();
  await active.click(active.updateButton());
  assert.equal(active.updateButton().disabled, true);
  // A separate updatefound/statechange during an in-flight update must not reset the button to enabled.
  active.registration.waiting = ready;
  const extra = createWorker("installed");
  active.registration.installing = extra;
  active.registration.dispatchEvent(new FakeEvent("updatefound"));
  active.registration.dispatchEvent(new FakeEvent("updatefound"));
  assert.equal((extra.listeners.get("statechange") || []).length, 0, "already installed worker is not double-watched");
  assert.equal(active.updateButton().disabled, true, "busy update button stays disabled");
  assert.match(active.visibleText(), /正在更新/);
});

test("offline/online recovery shows single non-duplicate toast, auto-hides recovery and throttles update()", async () => {
  let resolveUpdate;
  const harness = createHarness({
    serviceWorker: true,
    controller: {},
    online: false,
    updateImpl: () => new Promise((resolve) => { resolveUpdate = resolve; }),
  });
  await harness.load();
  assert.equal(harness.updateCalls.length, 0, "register() already checked for updates; no immediate update()");

  harness.navigator.onLine = false;
  harness.window.dispatchEvent(new FakeEvent("offline"));
  harness.window.dispatchEvent(new FakeEvent("offline"));
  assert.equal(harness.statusRegions().length, 1, "offline feedback reuses one status region");
  assert.match(harness.visibleText(), /网络连接已断开/);

  // Spurious online while navigator.onLine is still false keeps offline state intact.
  harness.window.dispatchEvent(new FakeEvent("online"));
  assert.equal(harness.updateCalls.length, 0, "no update() while browser still reports offline");
  assert.match(harness.visibleText(), /网络连接已断开/);

  harness.advanceTime(61_000);
  harness.navigator.onLine = true;
  harness.window.dispatchEvent(new FakeEvent("online"));
  assert.equal(harness.updateCalls.length, 1, "online after cooldown checks for SW updates");
  assert.match(harness.visibleText(), /网络已恢复/);

  // Rapid repeated online events are throttled and do not re-toast recovery or spam update().
  for (let i = 0; i < 5; i++) harness.window.dispatchEvent(new FakeEvent("online"));
  assert.equal(harness.updateCalls.length, 1, "no update() spam from repeated online events");
  assert.equal((harness.visibleText().match(/网络已恢复/g) || []).length, 1, "recovery toast is not duplicated");
  resolveUpdate();
  await settle();
  for (let i = 0; i < 3; i++) harness.window.dispatchEvent(new FakeEvent("online"));
  assert.equal(harness.updateCalls.length, 1, "still throttled inside cooldown window after update resolves");

  // Recovery feedback auto-hides cleanly without leaving an empty visible card.
  harness.runTimers();
  assert.doesNotMatch(harness.visibleText(), /网络已恢复/);
  assert.equal(harness.statusRegions()[0].hidden, true);

  // A stale recovery timer must never hide a newer offline message.
  harness.navigator.onLine = false;
  harness.window.dispatchEvent(new FakeEvent("offline"));
  harness.navigator.onLine = true;
  harness.window.dispatchEvent(new FakeEvent("online"));
  harness.navigator.onLine = false;
  harness.window.dispatchEvent(new FakeEvent("offline"));
  harness.runTimers();
  assert.match(harness.visibleText(), /网络连接已断开/);
});

test("throttled update() surfaces newly waiting workers and rejects silently offline", async () => {
  const foundWorker = createWorker("waiting");
  let resolveCheck;
  const harness = createHarness({
    serviceWorker: true,
    controller: {},
    online: true,
    updateImpl: (reg) => new Promise((resolve) => {
      resolveCheck = () => {
        reg.waiting = foundWorker;
        resolve();
      };
    }),
  });
  await harness.load();
  assert.equal(harness.statusRegions().length, 0);
  harness.advanceTime(61_000);
  harness.window.dispatchEvent(new FakeEvent("online"));
  assert.equal(harness.updateCalls.length, 1);
  resolveCheck();
  await settle();
  await settle();
  assert.match(harness.visibleText(), /新版本就绪/);
  assert.ok(harness.updateButton());

  // Rejected update() (network failure right after online event) produces no warnings or unhandled errors.
  const flaky = createHarness({
    serviceWorker: true,
    controller: {},
    online: true,
    updateImpl: () => Promise.reject(new Error("offline fetch failed")),
  });
  await flaky.load();
  flaky.advanceTime(61_000);
  flaky.window.dispatchEvent(new FakeEvent("online"));
  await settle();
  await settle();
  assert.equal(flaky.updateCalls.length, 1);
  assert.equal(flaky.warnings.length, 0);
});

test("re-evaluating pwa.js does not duplicate listeners, registrations or status UI", async () => {
  const worker = createWorker("waiting");
  const harness = createHarness({ serviceWorker: true, controller: {}, waiting: worker });
  harness.reExecute();
  harness.reExecute();
  await harness.load();
  assert.equal(harness.registrations.length, 1, "only one serviceWorker.register call");

  harness.window.dispatchEvent(new FakeEvent("offline"));
  assert.equal(harness.statusRegions().length, 1);
  await harness.click(harness.updateButton());
  assert.equal(worker.messages.length, 1, "one click posts SKIP_WAITING once");
});

test("readyState complete registers immediately and visibilitychange triggers only throttled checks", async () => {
  const harness = createHarness({ serviceWorker: true, controller: {}, online: true, readyState: "complete" });
  await settle();
  assert.equal(harness.registrations.length, 1, "registered without needing load event");

  harness.document.visibilityState = "hidden";
  harness.document.dispatchEvent(new FakeEvent("visibilitychange"));
  assert.equal(harness.updateCalls.length, 0, "no update() while hidden");

  harness.advanceTime(61_000);
  harness.document.visibilityState = "visible";
  harness.document.dispatchEvent(new FakeEvent("visibilitychange"));
  harness.document.dispatchEvent(new FakeEvent("visibilitychange"));
  assert.equal(harness.updateCalls.length, 1, "visible check runs once and respects throttle");
});
