import { readFileSync } from "node:fs";
import vm from "node:vm";
import test from "node:test";
import assert from "node:assert/strict";
import { renderChatMarkdown } from "./chat-markdown.js";
import { secureSocketTarget, verifyPairing } from "./secure-relay.js";

// Run the shipped script with a small DOM double; browser QA covers layout.
const fixtureRoute = "route_01234567-89ab-cdef-0123-456789abcdef";
const fixtureCode = `rm2.${fixtureRoute}.${"A".repeat(43)}`;

function loadApp(storage = new Map(), hash = "", { hidden = false, webgl = null, navigator = {}, serverName = "Computer", session = new Map(), webSocket = null, fetchImpl = null } = {}) {
  class Element {
    constructor(tagName = "div") {
      this.tagName = tagName.toUpperCase();
      this.children = []; this.dataset = {}; this.style = {
        setProperty(name, value) { this[name] = value; },
        removeProperty(name) { delete this[name]; },
      };
      this.value = ""; this.textContent = ""; this.scrollTop = 0;
      const classes = new Set();
      this.classList = { toggle(name, force = !classes.has(name)) { if (force) classes.add(name); else classes.delete(name); }, add(name) { classes.add(name); }, remove(name) { classes.delete(name); }, contains(name) { return classes.has(name); } };
    }
    get firstElementChild() { return this.children[0] || null; }
    get childElementCount() { return this.children.length; }
    get nextElementSibling() {
      return this.parentNode?.children[this.parentNode.children.indexOf(this) + 1] || null;
    }
    get innerHTML() { return this.children.length ? this.children.map((node) => node.outerHTML).join("") : this.html || ""; }
    set innerHTML(html) { this.replaceChildren(); this.html = html; }
    get outerHTML() { return (this.openTag || `<${this.tagName.toLowerCase()}>`) + this.innerHTML + `</${this.tagName.toLowerCase()}>`; }
    insertBefore(node, cursor) {
      node.remove();
      this.children.splice(cursor ? this.children.indexOf(cursor) : this.children.length, 0, node);
      node.parentNode = this;
    }
    remove() {
      if (!this.parentNode) return;
      this.parentNode.children.splice(this.parentNode.children.indexOf(this), 1);
      this.parentNode = null;
    }
    replaceWith(node) { this.parentNode.insertBefore(node, this); this.remove(); }
    append(...nodes) { for (const node of nodes) this.insertBefore(node, null); }
    replaceChildren(...nodes) {
      for (const node of this.children) node.parentNode = null;
      this.children = [];
      this.html = "";
      this.append(...nodes);
    }
    setAttribute(name, value) { this[name] = value; }
    removeAttribute(name) { delete this[name]; }
    getAttribute(name) { return this[name] ?? null; }
    addEventListener(type, listener) { (this.listeners ||= new Map()).set(type, listener); }
    closest() { return null; }
    matches(selector) {
      return selector.split(",").some((part) => {
        const name = part.trim();
        return name.startsWith(".") ? this.classList.contains(name.slice(1)) : name.toUpperCase() === this.tagName;
      });
    }
    querySelector() { return null; }
    getBoundingClientRect() { return { left: 100, top: 500 }; }
    focus() {}
    click() { return this.onclick?.({ target: this }); }
    setSelectionRange(start, end) { this.selectionStart = start; this.selectionEnd = end; }
    select() { this.selected = true; }
    requestSubmit() { return this.onsubmit?.({ preventDefault() {} }); }
    close() { this.open = false; this.listeners?.get("close")?.(); }
    showModal() { this.open = true; }
    setPointerCapture(id) { this.pointerID = id; }
    hasPointerCapture(id) { return this.pointerID === id; }
    releasePointerCapture() { delete this.pointerID; }
    contains(node) { return this === node || this.children.some((n) => n.contains?.(node)); }
    querySelectorAll(selector) {
      return this.children.flatMap((n) => [
        ...(selector.split(",").map((s) => s.trim().toUpperCase()).includes(n.tagName) ? [n] : []),
        ...(n.querySelectorAll?.(selector) || []),
      ]);
    }
    get options() { return this.children.flatMap((node) => node.tagName === "OPTGROUP" ? node.options : [node]); }
  }
  // The transcript patcher parses one top-level block at a time. Model that
  // element here; the real browser tests cover its nested DOM and layout.
  class Template extends Element {
    content = new Element("fragment");
    set innerHTML(html) {
      const [, openTag, tag, body] = html.match(/^(<([\w-]+)[^>]*>)([\s\S]*)<\/\2>$/);
      const node = new Element(tag);
      node.openTag = openTag;
      node.classList.add(...(openTag.match(/class="([^"]*)"/)?.[1]?.split(" ") || []));
      node.innerHTML = body;
      this.content.replaceChildren(node);
    }
  }
  const elements = new Map();
  const documentListeners = new Map();
  const windowListeners = new Map();
  const timers = new Map();
  let nextTimer = 0;
  let timerNow = 0;
  const contextRequests = [];
  const document = {
    hidden,
    get visibilityState() { return this.hidden ? "hidden" : "visible"; },
    getElementById: (id) => {
      if (!elements.has(id)) elements.set(id, new Element());
      return elements.get(id);
    },
    createElement: (tag) => {
      const element = tag === "template" ? new Template(tag) : new Element(tag);
      if (tag === "canvas") element.getContext = (kind) => {
        contextRequests.push(kind);
        return typeof webgl === "function" ? webgl(kind) : webgl;
      };
      return element;
    },
    querySelectorAll: () => [], querySelector: () => null,
    addEventListener(type, listener) { documentListeners.set(type, listener); }, body: new Element(), documentElement: new Element(),
    activeElement: new Element("body"),
  };
  const claims = [];
  const profiles = [];
  const history = { replaceState(_state, _title, url) { this.url = url; } };
  const context = vm.createContext({
    document, renderChatMarkdown, localStorage: { getItem: (key) => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value) },
    sessionStorage: { getItem: (key) => session.get(key) ?? null, setItem: (key, value) => session.set(key, value), removeItem: (key) => session.delete(key) },
    window: { innerWidth: 1200, innerHeight: 800, addEventListener(type, listener) { windowListeners.set(type, listener); } },
    location: { origin: "http://localhost", href: `http://localhost/?keep=1${hash}`, protocol: "http:", pathname: "/", search: "?keep=1", hash },
    history, URL, URLSearchParams, console, navigator, Blob, Uint8Array, TextEncoder, btoa, atob,
    matchMedia: () => ({ matches: false }),
    fetch: fetchImpl || (async (path, options) => {
      if (path === "/api/v2/client/route") claims.push(JSON.parse(options.body));
      if (path === "/api/v1/client/profile") profiles.push({ ...JSON.parse(options.body), authorization: options.headers.Authorization });
      return { ok: true, status: 200, json: async () => ({ token: "token", agent: { agentId: "device", serverName } }) };
    }),
    Option: class extends Element { constructor(label, value) { super("option"); this.textContent = label; this.value = value; } },
    setTimeout: (callback, delay = 0) => { const id = ++nextTimer; timers.set(id, { callback, delay, deadline: timerNow + delay }); return id; },
    clearTimeout: (id) => timers.delete(id), setInterval() {}, clearInterval() {},
    requestAnimationFrame() {}, WebSocket: webSocket || class { static OPEN = 1; close() {} },
  });
  context.testSecureRelay = {
    parsePairingCode(code) {
      assert.equal(code, fixtureCode);
      return { route: fixtureRoute };
    },
    async verifyPairing() { return "device-key"; },
    connectSecure() { return {}; },
  };
  const appSource = readFileSync(new URL("app.js", import.meta.url), "utf8").replace(/^import \{ renderChatMarkdown \} from [^\n]+\n/, "").replace(
    /const secureRelayModule = \(\) => import\([^\n]+\);/,
    "const secureRelayModule = async () => testSecureRelay;",
  );
  vm.runInContext(appSource, context);
  const advance = (milliseconds) => {
    const deadline = timerNow + milliseconds;
    while (true) {
      const next = [...timers].filter(([, timer]) => timer.deadline <= deadline)
        .sort((a, b) => a[1].deadline - b[1].deadline)[0];
      if (!next) break;
      timerNow = next[1].deadline;
      timers.delete(next[0]);
      next[1].callback();
    }
    timerNow = deadline;
  };
  return { context, elements, claims, profiles, contextRequests, history, document, documentListeners, windowListeners, timers,
    advance,
    profile: vm.runInContext("({browserClientProfile, syncClientProfile})", context),
    app: vm.runInContext("({state, workspaceGroups, renderThreads, renderWorkspacePath, setHome, displayedTurnStatus, loadThreads, onEvent, renderApprovals, sandboxPolicy, answerRequest, newChat, selectWorkspace, restoreDraft, resizePrompt, submit, stopTurn, acceptMessageQueue, loadMessageQueue, connect, disconnectSocket, toast, showError, renderConnection, openPair, pairingErrorMessage, isThreadConflictError, compactErrorMessage, clientSocketTarget, clientSocketURL, isLegacyAgentVersion, transportModeLabel, handleClientUnauthorized, loadModels, selectThreadModel, selectedModel, threadProviderId, modelKey, turnParams, makeOutboxEntry, stageOutbox, bindOutbox, clearOutbox, syncOutbox, keepOutboxDraft, renderPersistentNotice, addAttachments, currentAttachments, userContent, messageInput, readAttachment, itemHTML, groupOperationItems, operationGroupHTML, rememberDisclosure, disclosureOpen, renderMessages, requestThreadDeletion, removeThread, openThread, olderTurns, scheduleSnapshot, bootstrap, resetView, selectDevice, settings, updateAgent, closeCodexDesktop, createDeviceButton, setOnlyFinalReplies, toggleOnlyFinalReplies, finalReplyItemIds, threadSearchMatches, setThreadSearchQuery, stepThreadSearch, openThreadSearch, closeThreadSearch, updateJumpLatest, jumpToLatest, isNearBottom})", context) };
}

const deferred = () => {
  let resolve, reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
};
const flush = () => new Promise(setImmediate);
function newThreadApp(storage = new Map()) {
  const harness = loadApp(storage);
  Object.assign(harness.app.state, {
    selected: "device", devices: [{ token: "token", agent: { agentId: "device" } }],
    online: true, loaded: true, info: { cwd: "/project" }, current: null,
  });
  return harness;
}

test("home uses a task-focused hero and live device/workspace context", () => {
  const { app, elements } = newThreadApp();
  app.state.devices[0].agent.serverName = "Workstation";
  app.state.info.cwd = "E:\\repo\\CodexRM";
  app.state.info.os = "windows";
  app.renderWorkspacePath();
  assert.match(readFileSync(new URL("index.html", import.meta.url), "utf8"), /<h1 id="welcome-title">接下来做什么？<\/h1>/);
  assert.equal(elements.get("welcome-description").textContent, "在 CodexRM 中开始，任务由 Workstation 执行。");
  app.state.browserOnline = false;
  app.renderWorkspacePath();
  assert.match(elements.get("welcome-description").textContent, /浏览器已离线/);
  app.state.browserOnline = true;
  app.state.online = false;
  app.renderWorkspacePath();
  assert.match(elements.get("welcome-description").textContent, /等待本地连接器上线/);
  const empty = loadApp();
  empty.app.renderWorkspacePath();
  assert.equal(empty.elements.get("welcome-description").textContent, "连接你的电脑，让 Codex 继续手边的工作。");
});

function composerApp(harness = newThreadApp()) {
  const { document, elements, context } = harness;
  const prompt = elements.get("prompt");
  const menu = elements.get("slash-menu");
  menu.hidden = true;
  prompt.focus = () => { document.activeElement = prompt; };
  prompt.scrollHeight = 86;
  const sends = [];
  context.submit = (...args) => sends.push(args);
  function type(value, isComposing = false) {
    prompt.value = value;
    prompt.oninput({ isComposing });
  }
  function key(key, modifiers = {}, listener = prompt.onkeydown) {
    const event = { key, ...modifiers, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
    listener(event);
    return event.defaultPrevented;
  }
  return { ...harness, prompt, menu, type, key, sends };
}

test("welcome chips set editable, focused workspace drafts without submitting", () => {
  const { app, elements, prompt, document, sends } = composerApp();
  const html = readFileSync(new URL("index.html", import.meta.url), "utf8");
  const welcome = html.match(/<section id="welcome"[\s\S]*?<\/section>/)[0];
  const chips = [...welcome.matchAll(/<button type="button" data-starter="(\w+)">([^<]+)<\/button>/g)];
  assert.deepEqual(chips.map(([, , label]) => label), ["审查改动", "定位报错", "解释结构", "补写测试"]);
  const expected = [
    "请审查当前工作区改动，指出潜在 bug、边界情况和回归风险。",
    "请帮我定位最近报错的根因，并给出最小修复方案。",
    "请简要说明当前项目目录结构、核心入口和运行方式。",
    "请分析当前未覆盖的关键逻辑，并补充精简的单元测试。",
  ];
  for (const [i, [, starter]] of chips.entries()) {
    const target = { closest: (selector) => selector === "[data-starter]" ? { dataset: { starter } } : null };
    elements.get("prompt-starters").onclick({ target });
    assert.equal(prompt.value, expected[i]);
    assert.equal(app.state.drafts[`${app.state.selected}:workspace:/project`], expected[i]);
    assert.equal(prompt.style.height, "86px");
    assert.equal(document.activeElement, prompt);
    assert.deepEqual([prompt.selectionStart, prompt.selectionEnd], [prompt.value.length, prompt.value.length]);
  }
  app.setHome(false);
  assert.equal(elements.get("welcome").hidden, true);
  assert.equal(sends.length, 0);
});

test("Ctrl/Cmd+K groups and filters commands, handles IME and Escape, and leaves Ctrl+Shift+O for new chats", () => {
  const { app, documentListeners, elements, key, prompt, type, sends } = composerApp();
  const shortcut = documentListeners.get("keydown");
  const current = { id: "active", name: "会话", cwd: "/active" };
  app.state.current = current;
  app.state.workspaces = Array.from({ length: 9 }, (_, i) => ({ path: `/dev/<dir${i}>` }));
  app.state.threads = Array.from({ length: 10 }, (_, i) => ({
    id: "t" + i, name: `<script>Task ${i}`, cwd: `/dev/<dir${i}>`, updatedAt: i,
  }));
  type("继续写的草稿");
  assert.equal(key("k", { ctrlKey: true, isComposing: true }, shortcut), false);
  assert.ok(key("k", { ctrlKey: true }, shortcut));
  const palette = elements.get("command-palette");
  const input = elements.get("command-input");
  const results = elements.get("command-results");
  const filter = (value) => { input.value = value; input.oninput(); };
  assert.ok(palette.open);
  assert.deepEqual(results.children.map((g) => g.getAttribute("aria-label")), ["常用操作", "工作区", "最近会话"]);
  assert.deepEqual(results.children.map((g) => g.childElementCount), [8, 6, 8]);
  assert.match(results.children[2].children[0].innerHTML, /&lt;script&gt;Task 9/);
  assert.doesNotMatch(results.innerHTML, /<script>|<dir/);
  filter("DIR8");
  assert.deepEqual(results.children.map((g) => g.childElementCount), [1, 1]);
  assert.match(results.innerHTML, /&lt;dir8&gt;/);
  filter("task 4");
  assert.equal(results.children[0].getAttribute("aria-label"), "最近会话");
  filter("不存在");
  assert.equal(elements.get("command-empty").hidden, false);
  assert.equal(input.getAttribute("aria-activedescendant"), null);
  assert.ok(key("Enter", {}, input.onkeydown));
  assert.ok(palette.open);
  filter("只看最终回复");
  assert.equal(results.children[0].childElementCount, 1);
  assert.equal(key("Enter", { isComposing: true }, input.onkeydown), false);
  assert.equal(key("Escape", { keyCode: 229 }, input.onkeydown), false);
  assert.ok(palette.open);
  assert.ok(key("Escape", {}, input.onkeydown));
  assert.equal(palette.open, false);
  assert.equal(app.state.current, current);
  assert.equal(prompt.value, "继续写的草稿");
  assert.ok(key("K", { metaKey: true }, shortcut));
  assert.equal(input.value, "");
  filter("切换");
  assert.ok(key("ArrowUp", {}, input.onkeydown));
  assert.equal(input.getAttribute("aria-activedescendant"), "command-1");
  assert.ok(key("ArrowDown", {}, input.onkeydown));
  assert.equal(input.getAttribute("aria-activedescendant"), "command-0");
  assert.ok(key("Enter", {}, input.onkeydown));
  assert.equal(app.state.onlyFinalReplies, true);
  assert.equal(palette.open, false);
  assert.ok(key("O", { ctrlKey: true, shiftKey: true }, shortcut));
  assert.equal(app.state.current, null);
  assert.equal(app.state.drafts["device:thread:active"], "继续写的草稿");
  assert.deepEqual(sends, []);
});

test("palette switches workspaces and recent threads and hides unavailable actions", () => {
  const { app, elements, context, key } = composerApp();
  const open = () => { elements.get("header-more").click(); elements.get("header-commands").click(); };
  app.state.workspaces = [{ path: "/repo", name: "Pinned" }];
  app.state.threads = [{ id: "other", preview: "Other task", cwd: "/repo" }];
  open();
  const input = elements.get("command-input");
  const results = elements.get("command-results");
  assert.equal(elements.get("header-actions-dialog").open, false);
  assert.doesNotMatch(results.innerHTML, /搜索当前会话|只看最终回复/);
  input.value = "pinned";
  input.oninput();
  results.children[0].children[0].click();
  assert.equal(app.state.workspaceViews.device.selected, "/repo");
  let opened;
  context.openThread = (id) => { opened = id; };
  open();
  input.value = "other";
  input.oninput();
  key("Enter", {}, input.onkeydown);
  assert.equal(opened, "other");
  app.state.online = false;
  open();
  assert.doesNotMatch(results.innerHTML, /模型选择器|刷新会话列表/);
  assert.match(results.innerHTML, /请先连接在线设备/);
  assert.equal(results.children[0].children[1].disabled, true);
});

test("palette opens workspace diff with full stats, escaped patch and paths, then prepares an editable review", async () => {
  const { app, context, elements, key, document, documentListeners, prompt, sends } = composerApp();
  app.state.current = { id: "active", cwd: "/project/thread" };
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push([method, { ...params }]);
    return {
      diff: 'diff --git a/test b/test\n--- a/test\n+++ b/test\n@@ -1 +1 @@\n-old & bad\n+<script>alert("x")</script>\n',
      summary: { files: 2, added: 42, deleted: 15, untracked: 1 },
      files: [{ path: 'test"><img>', added: 42, deleted: 15 }, { path: "asset.png", binary: true }],
      untracked: ["<script>.txt"], truncated: true,
    };
  };
  key("k", { ctrlKey: true }, documentListeners.get("keydown"));
  const input = elements.get("command-input");
  input.value = "diff";
  input.oninput();
  key("Enter", {}, input.onkeydown);
  await flush();
  assert.deepEqual(calls, [["codexrm/workspace/diff", { workspace: "/project/thread", allowTruncated: true }]]);
  assert.equal(elements.get("command-palette").open, false);
  const dialog = elements.get("diff-dialog");
  assert.ok(dialog.open);
  assert.equal(elements.get("diff-summary").textContent, "2 个文件 · +42 / -15 · 1 个未跟踪");
  assert.equal(elements.get("diff-truncated").hidden, false);
  const lines = elements.get("diff-lines").innerHTML;
  assert.match(lines, /diff-file">\+\+\+ b\/test/);
  assert.match(lines, /diff-hunk">@@/);
  assert.match(lines, /diff-del">-old &amp; bad/);
  assert.match(lines, /diff-add">\+&lt;script&gt;alert\(&quot;x&quot;\)&lt;\/script&gt;/);
  const chips = elements.get("diff-files").innerHTML;
  assert.doesNotMatch(lines + chips, /<script>|<img>/);
  assert.match(chips, /test&quot;&gt;&lt;img&gt;/);
  assert.match(chips, /二进制/);
  assert.match(chips, /未跟踪.*&lt;script&gt;\.txt/);
  assert.equal(chips.match(/data-diff-file/g).length, 1);
  elements.get("diff-wrap").click();
  assert.ok(elements.get("diff-content").classList.contains("wrap"));
  assert.equal(elements.get("diff-review").hidden, false);
  elements.get("diff-review").click();
  assert.equal(dialog.open, false);
  assert.match(prompt.value, /请审查.*2 个已跟踪文件，1 个未跟踪文件/);
  assert.equal(prompt.value, app.state.drafts["device:thread:active"]);
  assert.equal(prompt.style.height, "86px");
  assert.equal(document.activeElement, prompt);
  assert.deepEqual(sends, []);
});

test("/diff handles legacy patches and refreshes to an empty or untracked-only workspace without submitting", async () => {
  const { context, elements, key, type, prompt, menu, sends } = composerApp();
  const responses = [
    { diff: "diff --git a/a b/a\r\n--- a/a\r\n+++ b/a\r\n@@ -1 +1,2 @@\r\n-old\r\n+++ new\r\n+next\r\ndiff --git a/b b/b\r\nBinary files differ", untracked: ["one", "two"] },
    { diff: "", untracked: null }, { diff: "", untracked: ["new.js"] },
  ];
  context.rpc = async () => responses.shift();
  type("/diff");
  assert.ok(key("Enter"));
  assert.equal(menu.hidden, true);
  assert.equal(prompt.value, "");
  assert.ok(elements.get("diff-dialog").open);
  await flush();
  const summary = elements.get("diff-summary");
  assert.equal(summary.textContent, "2 个文件 · +2 / -1 · 2 个未跟踪");
  assert.ok(elements.get("diff-truncated").hidden);
  await elements.get("diff-refresh").click();
  assert.equal(summary.textContent, "当前工作区没有未提交的改动");
  for (const id of ["diff-content", "diff-files", "diff-review"]) assert.ok(elements.get(id).hidden);
  await elements.get("diff-refresh").click();
  assert.equal(summary.textContent, "0 个文件 · +0 / -0 · 1 个未跟踪");
  assert.match(elements.get("diff-files").innerHTML, /new\.js/);
  assert.equal(elements.get("diff-review").hidden, false);
  assert.deepEqual(sends, []);
});

test("header diff guards offline and missing workspaces, ignores stale requests and preserves unsent drafts", async () => {
  const { app, context, elements, type, prompt, sends } = composerApp();
  const header = elements.get("header-diff");
  const first = deferred();
  const responses = [first.promise, Promise.resolve({ diff: "+new", untracked: [] })];
  context.rpc = () => responses.shift();
  app.state.browserOnline = false;
  app.renderWorkspacePath();
  assert.ok(header.disabled);
  app.state.browserOnline = true;
  app.state.info.cwd = "";
  app.renderWorkspacePath();
  assert.ok(header.disabled);
  assert.match(elements.get("header-diff-hint").textContent, /选择工作区/);
  app.state.info.cwd = "/project";
  type("未发送的文字");
  elements.get("header-more").click();
  assert.equal(header.disabled, false);
  const pending = header.click();
  assert.equal(elements.get("header-actions-dialog").open, false);
  assert.ok(elements.get("diff-refresh").disabled);
  elements.get("diff-dialog").close();
  await header.click();
  first.resolve({ diff: "-old" });
  await pending;
  assert.match(elements.get("diff-lines").innerHTML, /\+new/);
  elements.get("diff-review").click();
  assert.equal(prompt.value, "未发送的文字");
  assert.equal(elements.get("diff-dialog").open, false);
  assert.match(elements.get("toast").textContent, /已有草稿/);
  assert.deepEqual(sends, []);
});

test("unavailable /diff keeps the input, and a failed read can be retried without losing an attachment draft", async () => {
  const { app, context, elements, type, prompt, menu, key, sends } = composerApp();
  app.state.online = false;
  let requests = 0;
  context.rpc = async () => {
    if (!requests++) throw new Error("当前工作区不是 Git 仓库");
    return { diff: "", untracked: ["README"] };
  };
  type("/diff");
  assert.equal(menu.children[0].getAttribute("aria-disabled"), "true");
  key("Enter");
  assert.equal(prompt.value, "/diff");
  assert.equal(requests, 0);
  assert.match(elements.get("toast").textContent, /请先连接/);
  app.state.online = true;
  app.state.attachmentDrafts["device:workspace:/project"] = [{ id: "file" }];
  type("/diff");
  key("Enter");
  await flush();
  assert.match(elements.get("diff-summary").textContent, /不是 Git 仓库/);
  assert.ok(elements.get("diff-review").hidden);
  assert.equal(elements.get("diff-refresh").disabled, false);
  await elements.get("diff-refresh").click();
  elements.get("diff-review").click();
  assert.equal(prompt.value, "");
  assert.equal(app.currentAttachments().length, 1);
  assert.deepEqual(sends, []);
});

test("an unpinned cwd can be verified by the Agent against the active thread only", async () => {
  const { app, context, elements } = composerApp();
  app.state.current = { id: "active", cwd: "/unpinned" };
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push({ ...params });
    if (!params.threadId) throw new Error("只能访问已登记的工作区或会话工作目录");
    return { diff: "+verified" };
  };
  await elements.get("header-diff").click();
  assert.deepEqual(calls, [
    { workspace: "/unpinned", allowTruncated: true },
    { workspace: "/unpinned", allowTruncated: true, threadId: "active" },
  ]);
  assert.match(elements.get("diff-lines").innerHTML, /verified/);
  const pending = elements.get("diff-refresh").click();
  elements.get("diff-dialog").close();
  await pending;
  assert.equal(calls.length, 3, "a closed dialog must not retry");
});

test("large patches keep short runs together and file chips jump only to rendered headers", async () => {
  const { context, elements, document } = composerApp();
  context.rpc = async () => ({
    diff: "diff --git a/a b/a\n@@ -0,0 +1,65536 @@\n" + "+<b>\n".repeat(65536) + "diff --git a/b b/b\n-old",
    files: [{ path: "a", added: 65536, deleted: 0 }, { path: "b", added: 0, deleted: 1 }],
  });
  await elements.get("header-diff").click();
  const lines = elements.get("diff-lines").innerHTML;
  assert.equal(lines.match(/class="diff-add"/g).length, 1);
  assert.equal(lines.match(/&lt;b&gt;/g).length, 65536);
  assert.match(elements.get("diff-summary").textContent, /2 个文件 · \+65536 \/ -1/);
  assert.match(lines, /id="diff-file-1"/);
  let jumped = false;
  document.getElementById("diff-file-1").scrollIntoView = () => { jumped = true; };
  elements.get("diff-files").onclick({ target: { closest: () => ({ dataset: { diffFile: "1" } }) } });
  assert.ok(jumped);
});

test("slash commands filter, wrap selection and accept with Enter, Tab or click without sending", () => {
  const { app, prompt, menu, type, key, sends, document } = composerApp();
  type("/");
  assert.equal(menu.hidden, false);
  assert.deepEqual(menu.children.map((button) => button.id), ["slash-review", "slash-plan", "slash-goal", "slash-model", "slash-diff", "slash-clear", "slash-new"]);
  assert.equal(prompt.getAttribute("aria-activedescendant"), "slash-review");
  assert.ok(key("ArrowUp"));
  assert.equal(prompt.getAttribute("aria-activedescendant"), "slash-new");
  assert.ok(key("ArrowDown"));
  assert.ok(key("ArrowDown"));
  assert.deepEqual(menu.children.map((b) => b.getAttribute("aria-selected")), ["false", "true", "false", "false", "false", "false", "false"]);
  assert.ok(key("Enter"));
  assert.match(prompt.value, /分步实施方案/);
  assert.equal(menu.hidden, true);
  assert.equal(prompt.getAttribute("aria-activedescendant"), null);
  for (const [prefix, expected] of [["/re", /审查当前工作区改动/], ["/pl", /分步实施方案/], ["/go", /目标/]]) {
    type(prefix);
    assert.equal(menu.children.length, 1);
    if (prefix === "/go") menu.children[0].click();
    else assert.ok(key("Tab"));
    assert.match(prompt.value, expected);
    assert.equal(app.state.drafts[`${app.state.selected}:workspace:/project`], prompt.value);
    assert.equal(document.activeElement, prompt);
    assert.equal(menu.hidden, true);
  }
  assert.equal(sends.length, 0);
});

test("slash actions open model choices, clear only text and start a new chat without carrying the command over", () => {
  const { app, elements, menu, type, key, prompt, sends } = composerApp();
  app.state.current = { id: "old" };
  const draft = `${app.state.selected}:thread:old`;
  app.state.attachmentDrafts[draft] = [{ id: "file" }];
  type("/cl");
  assert.ok(key("Enter"));
  assert.equal(prompt.value, "");
  assert.equal(app.state.drafts[draft], undefined);
  assert.equal(app.currentAttachments().length, 1);
  type("/mo");
  assert.ok(key("Tab"));
  assert.equal(menu.hidden, true);
  assert.equal(elements.get("model-menu").hidden, false);
  assert.equal(elements.get("model-menu").dataset.pane, "models");
  assert.equal(prompt.value, "");
  assert.ok(key("Escape", {}, elements.get("model-menu").listeners.get("keydown")));
  assert.equal(elements.get("model-menu").hidden, true);
  app.state.drafts[`${app.state.selected}:workspace:/project`] = "原来的草稿";
  type("/new");
  assert.ok(key("Enter"));
  assert.equal(app.state.current, null);
  assert.equal(app.state.drafts[draft], undefined);
  assert.equal(prompt.value, "原来的草稿");
  assert.equal(sends.length, 0);
});

test("paths, whitespace, IME and dismissal leave normal composer input alone", () => {
  const { type, key, prompt, menu, sends, documentListeners, document } = composerApp();
  for (const value of ["看 /review", " /", "/etc/hosts", "/review/file", "/plan ", "/go\n", "/\t", "//", "/other"]) {
    type("/");
    type(value);
    assert.equal(menu.hidden, true, value);
    assert.equal(key("Tab"), false);
    assert.equal(prompt.value, value);
  }
  type("/etc/hosts");
  assert.ok(key("Enter"));
  assert.equal(sends.length, 1);
  type("/re", true);
  assert.equal(menu.hidden, true);
  type("/re");
  for (const keyName of ["Enter", "Tab", "Escape", "ArrowDown"]) assert.equal(key(keyName, { isComposing: true }), false);
  assert.equal(key("Enter", { keyCode: 229 }), false);
  assert.equal(key("Enter", { shiftKey: true }), false);
  assert.equal(menu.hidden, false);
  assert.ok(key("Escape"));
  assert.equal(menu.hidden, true);
  assert.equal(prompt.value, "/re");
  type("/go");
  assert.equal(key("Tab", { shiftKey: true }), false);
  assert.equal(menu.hidden, true);
  type("/go");
  documentListeners.get("pointerdown")({ target: document.body });
  assert.equal(menu.hidden, true);
  assert.equal(sends.length, 1);
});

test("Escape consumes one layer at a time before falling through to other shortcuts", () => {
  const { app, elements, type, key, menu, documentListeners } = composerApp(deletionApp());
  app.renderConnection();
  const row = elements.get("workspaces").children[0].children[1].children.find((row) => row.dataset.threadId === "other");
  row.onkeydown({ key: "ContextMenu", preventDefault() {} });
  app.openThreadSearch();
  elements.get("model-trigger").onclick();
  type("/");
  const layers = () => [!menu.hidden, !elements.get("model-menu").hidden, app.state.threadSearch.open, !elements.get("thread-menu").hidden];
  assert.deepEqual(layers(), [true, true, true, true]);
  const escape = () => key("Escape", {}, documentListeners.get("keydown"));
  assert.ok(escape());
  assert.deepEqual(layers(), [false, true, true, true]);
  assert.ok(escape());
  assert.deepEqual(layers(), [false, false, true, true]);
  assert.ok(escape());
  assert.deepEqual(layers(), [false, false, false, true]);
  assert.ok(escape());
  assert.deepEqual(layers(), [false, false, false, false]);
  assert.equal(escape(), false);
});

test("ArrowUp recalls only the latest sent text in this conversation into an empty non-composing prompt", () => {
  const { app, prompt, key, type, document, sends } = composerApp(messageActionsApp());
  app.state.turns.at(-1).items.push({ type: "userMessage", content: [{ type: "localImage", path: "/pic" }] });
  app.state.turns.push({ status: "pending", items: [{ type: "userMessage", content: [{ type: "text", text: "待发送" }] }] });
  for (const modifiers of [{ isComposing: true }, { keyCode: 229 }, { shiftKey: true }, { ctrlKey: true }, { metaKey: true }, { altKey: true }])
    assert.equal(key("ArrowUp", modifiers), false);
  assert.equal(prompt.value, "");
  for (const value of [" ", "已有草稿"]) {
    type(value);
    assert.equal(key("ArrowUp"), false);
    assert.equal(prompt.value, value);
  }
  type("");
  assert.ok(key("ArrowUp"));
  assert.equal(prompt.value, "新的请求\n第二行");
  assert.equal(prompt.style.height, "86px");
  assert.equal(document.activeElement, prompt);
  assert.deepEqual([prompt.selectionStart, prompt.selectionEnd], [prompt.value.length, prompt.value.length]);
  assert.equal(app.state.drafts[`${app.state.selected}:thread:thread`], prompt.value);
  app.newChat();
  assert.equal(key("ArrowUp"), false);
  assert.equal(prompt.value, "");
  assert.equal(sends.length, 0);
});

test("consecutive operations use one closed card headed by the latest operation", () => {
  const { app } = loadApp();
  const items = [
    { id: "think", type: "reasoning", reasoningText: "先检查实现" },
    { id: "command", type: "commandExecution", command: "pnpm test", aggregatedOutput: "ok", status: "completed", exitCode: 0 },
    { id: "search", type: "webSearch", query: "latest <query>", action: {}, status: "已完成" },
    { id: "reply", type: "agentMessage", text: "处理完成" },
    { id: "single", type: "fileChange", changes: [], status: "completed" },
  ];
  const groups = app.groupOperationItems(items);
  assert.equal(groups.length, 3);
  assert.equal(groups[0].operation, true);
  assert.deepEqual(Array.from(groups[0].items, (item) => item.id), ["think", "command", "search"]);
  assert.deepEqual(Array.from(groups[1].items, (item) => item.id), ["reply"]);
  assert.deepEqual(Array.from(groups[2].items, (item) => item.id), ["single"]);

  const html = app.operationGroupHTML(groups[0].items);
  assert.match(html, /^<details class="operation-group" data-detail="operations:think"/);
  assert.doesNotMatch(html, /^<details[^>]*\sopen[\s>]/);
  assert.match(html, /<span class="operation-group-title[^"]*">搜索 · latest &lt;query&gt;<\/span>/);
  assert.match(html, /<span class="operation-group-meta">3 条操作 · 已完成<\/span>/);
  assert.ok(html.indexOf('data-item-id="think"') < html.indexOf('data-item-id="command"'));
  assert.ok(html.indexOf('data-item-id="command"') < html.indexOf('data-item-id="search"'));
  assert.doesNotMatch(html.match(/<summary[^>]*>.*?<\/summary>/s)[0], /pnpm test/);
});

test("active reasoning shimmers and completed reasoning collapses unless the user chose otherwise", () => {
  const { app } = loadApp();
  const item = { id: "think", type: "reasoning", reasoningText: "先检查实现" };
  const active = app.itemHTML(item, undefined, true);
  assert.match(active, /data-active="true" open/);
  assert.match(active, /aria-expanded="true"/);
  assert.match(active, /class="reasoning-title thinking-shimmer" role="status">正在思考/);
  const completed = app.itemHTML(item, undefined, false);
  assert.match(completed, /data-active="false"/);
  assert.doesNotMatch(completed, /^<details[^>]*\sopen[\s>]/);
  assert.match(completed, /<span class="reasoning-title" role="status">已思考<\/span>/);
  assert.match(completed, /先检查实现/);
  app.rememberDisclosure("think", true);
  assert.match(app.itemHTML(item, undefined, false), /^<details[^>]*\sopen[\s>]/);
  app.rememberDisclosure("think", false);
  assert.doesNotMatch(app.itemHTML(item, undefined, true), /^<details[^>]*\sopen[\s>]/);
});

test("operation groups stay collapsed by default and preserve manual disclosure", () => {
  const { app } = loadApp();
  const items = [
    { id: "think", type: "reasoning", reasoningText: "分析输入" },
    { id: "command", type: "commandExecution", command: "node test.mjs", status: "inProgress" },
  ];
  const active = app.operationGroupHTML(items, true);
  assert.match(active, /data-active="true"/);
  assert.doesNotMatch(active, /^<details[^>]*\sopen[\s>]/);
  assert.match(active, /aria-expanded="false" aria-controls="operations:think-body"/);
  assert.match(active, /aria-label="展开：node test.mjs"/);
  assert.match(active, /operation-group-title thinking-shimmer/);
  assert.match(active, /2 条操作 · 执行中/);
  const completed = app.operationGroupHTML(items, false);
  assert.doesNotMatch(completed, /^<details[^>]*\sopen[\s>]/);
  assert.match(completed, /aria-expanded="false"/);
  app.rememberDisclosure("operations:think", true);
  assert.match(app.operationGroupHTML(items, true), /^<details[^>]*\sopen[\s>]/);
  assert.match(app.operationGroupHTML(items, false), /^<details[^>]*\sopen[\s>]/);
  app.rememberDisclosure("operations:think", false);
  assert.doesNotMatch(app.operationGroupHTML(items, true), /^<details[^>]*\sopen[\s>]/);
});

function messageActionsApp() {
  const harness = newThreadApp();
  const { app, document, elements, context } = harness;
  const user = (id, text) => ({ type: "userMessage", id, content: [{ type: "text", text }] });
  app.state.current = { id: "thread", cwd: "/project" };
  app.state.turns = [
    { id: "first", status: "completed", items: [user("old", "先前的消息")] },
    { id: "last", status: "completed", items: [
      user("latest", "新的请求\n第二行"),
      { id: "reply", type: "agentMessage", text: "回答\n\n~~~js\nlet x = 1;\n~~~" },
    ] },
  ];
  app.renderMessages();
  const root = elements.get("messages");
  const prompt = elements.get("prompt");
  prompt.scrollHeight = 82;
  prompt.focus = () => { document.activeElement = prompt; };
  const copied = [];
  context.navigator.clipboard = { async writeText(text) { copied.push(text); } };
  // Model the nested buttons from the actual transcript markup, including the
  // SVG inside the Markdown renderer's code-copy button.
  function action(name, id = "") {
    const attr = "data-" + name + (id ? '="' + id + '"' : "");
    const match = [...root.innerHTML.matchAll(/<button ([^>]+)>([\s\S]*?)<\/button>/g)]
      .find(([, attrs]) => attrs.includes(attr));
    assert.ok(match, "missing action " + attr);
    const button = document.createElement("button");
    button.innerHTML = match[2];
    Object.defineProperty(button, "textContent", {
      get: () => button.innerHTML.replace(/<[^>]+>/g, ""),
      set: (value) => { button.innerHTML = value; },
    });
    button.dataset[name.replace(/-(\w)/g, (_, c) => c.toUpperCase())] = id;
    button.dataset.focusId = match[1].match(/data-focus-id="([^"]+)"/)[1];
    const label = match[1].match(/aria-label="([^"]+)"/)?.[1];
    if (label) button.setAttribute("aria-label", label);
    button.closest = (selector) => {
      if (selector === ".code-block") return { querySelector: (s) => s === "pre > code" ? { textContent: "let x = 1;\n" } : null };
      return selector.split(", ").includes("[data-" + name + "]") ? button : null;
    };
    button.click = () => root.listeners.get("click")({ target: button });
    return button;
  }
  return { ...harness, root, prompt, copied, action };
}

test("user messages expose copy and edit, and only the latest idle editable message offers retry", () => {
  const { app, root } = messageActionsApp();
  for (const id of ["old", "latest"]) {
    assert.ok(root.innerHTML.includes('data-copy-user="' + id + '"'));
    assert.ok(root.innerHTML.includes('data-edit-user="' + id + '"'));
  }
  assert.deepEqual(root.innerHTML.match(/data-retry-user="[^"]*"/g), ['data-retry-user="latest"']);
  const latest = app.state.turns.at(-1);
  for (const status of ["inProgress", "pending"]) {
    latest.status = status;
    app.renderMessages();
    assert.doesNotMatch(root.innerHTML, /data-retry-user/);
  }
  latest.status = "completed";
  app.state.readOnly = true;
  app.renderMessages();
  assert.doesNotMatch(root.innerHTML, /data-retry-user/);
  assert.match(root.innerHTML, /data-copy-user="latest"/);
  app.state.readOnly = false;
  latest.items.push({ id: "photo", type: "userMessage", content: [{ type: "image" }] });
  app.renderMessages();
  assert.doesNotMatch(root.innerHTML, /data-retry-user|data-edit-user="photo"|data-copy-user="photo"/);
});

test("only the active trailing assistant message gets a streaming cursor, removed on completion", () => {
  const { app, root } = messageActionsApp();
  const turn = app.state.turns.at(-1);
  turn.status = "inProgress";
  turn.items.push({ id: "delta", type: "agentMessage", text: "流式" });
  app.renderMessages();
  assert.equal(root.innerHTML.match(/class="markdown is-streaming"/g)?.length, 1);
  assert.match(root.children.at(-1).innerHTML, /class="markdown is-streaming"><p>流式/);
  turn.status = "completed";
  app.renderMessages();
  assert.doesNotMatch(root.innerHTML, /is-streaming/);
  assert.match(root.innerHTML, /data-retry-user="latest"/);
});

test("reply, code and user copy confirm inline, extend on repeat and restore markup and accessible names", async () => {
  const { app, action, copied, elements, advance } = messageActionsApp();
  for (const [name, id, expected] of [
    ["copy", "reply", app.state.turns.at(-1).items[1].text],
    ["copy-code", "", "let x = 1;\n"],
    ["copy-user", "latest", "新的请求\n第二行"],
  ]) {
    const button = action(name, id);
    const markup = button.innerHTML;
    const label = button.getAttribute("aria-label");
    const dataset = { ...button.dataset };
    await button.click();
    assert.equal(copied.at(-1), expected);
    assert.equal(button.textContent, "已复制");
    assert.ok(button.classList.contains("is-copied"));
    assert.equal(button.getAttribute("aria-label"), "已复制");
    assert.equal(elements.get("copy-status").textContent, "已" + label);
    advance(1000);
    await button.click();
    advance(1799);
    assert.equal(button.textContent, "已复制");
    advance(1);
    assert.equal(button.innerHTML, markup);
    assert.equal(button.getAttribute("aria-label"), label);
    assert.deepEqual(button.dataset, dataset);
    assert.ok(!button.classList.contains("is-copied"));
    assert.equal(elements.get("copy-status").textContent, "");
  }
});

test("code controls keep the full copy source, restore active views on streaming and use updated line counts", async () => {
  const { app, document, action, copied, context, advance } = messageActionsApp();
  const source = "long line ".repeat(20) + "\n" + "row\n".repeat(23);
  const items = app.state.turns.at(-1).items;
  items[1] = { ...items[1], text: "~~~text\n" + source };
  app.renderMessages();
  function controls(lines) {
    const block = document.createElement("div");
    block.classList.add("is-collapsed");
    block.querySelector = (selector) => selector === "pre > code" ? { textContent: source } : null;
    const wrap = action("toggle-wrap");
    const expand = action("toggle-code-expand", String(lines));
    const copy = action("copy-code");
    for (const button of [wrap, expand, copy]) {
      const closest = button.closest;
      button.closest = (selector) => selector === ".code-block" ? block : closest(selector);
    }
    return { block, wrap, expand, copy };
  }
  const first = controls(24);
  await first.copy.click();
  assert.equal(copied.at(-1), source);
  assert.equal(first.copy.textContent, "已复制");
  await first.wrap.click();
  await first.expand.click();
  assert.ok(first.block.classList.contains("is-wrapped"));
  assert.ok(!first.block.classList.contains("is-collapsed"));
  assert.equal(first.wrap.getAttribute("aria-pressed"), "true");
  assert.equal(first.expand.getAttribute("aria-expanded"), "true");
  assert.equal(first.wrap.textContent, "不换行");
  assert.equal(first.expand.textContent, "收起");
  advance(1800);
  assert.equal(first.copy.textContent, "复制");
  items[1] = { ...items[1], text: items[1].text + "new line\n" };
  app.renderMessages();
  const next = controls(25);
  const other = document.createElement("button");
  other.dataset.focusId = "code:reply:1:wrap";
  const node = document.createElement("div");
  node.querySelectorAll = (selector) => selector.includes("aria-pressed") ? [first.wrap, first.expand] : [next.wrap, next.expand, other];
  context.replaceMessageHTML(node, app.itemHTML(items[1]));
  assert.ok(next.block.classList.contains("is-wrapped"));
  assert.ok(!next.block.classList.contains("is-collapsed"));
  await next.expand.click();
  await next.wrap.click();
  assert.equal(next.expand.getAttribute("aria-expanded"), "false");
  assert.equal(next.expand.textContent, "展开全部 25 行");
  assert.equal(next.wrap.getAttribute("aria-pressed"), "false");
  assert.equal(next.wrap.textContent, "换行");
  assert.ok(next.block.classList.contains("is-collapsed"));
  assert.ok(!next.block.classList.contains("is-wrapped"));
});

test("streaming preserves a code confirmation across button replacement without restarting its timer", async () => {
  const { app, action, advance } = messageActionsApp();
  const turn = app.state.turns.at(-1);
  turn.status = "inProgress";
  app.renderMessages();
  const original = action("copy-code");
  const markup = original.innerHTML;
  const replacement = action("copy-code");
  const item = { isConnected: true, querySelectorAll: () => [action("copy", "reply"), replacement] };
  const closest = original.closest;
  original.closest = (selector) => selector === ".message-item" ? item : closest(selector);
  original.isConnected = true;
  await original.click();
  advance(600);
  original.isConnected = false;
  replacement.isConnected = true;
  app.onEvent({ method: "item/agentMessage/delta", params: {
    threadId: "thread", turnId: turn.id, itemId: "reply", delta: "\n补充",
  } });
  app.renderMessages();
  assert.equal(replacement.textContent, "已复制");
  advance(1200);
  assert.equal(replacement.innerHTML, markup);
  assert.equal(replacement.getAttribute("aria-label"), "复制代码");
});

test("clipboard rejection leaves copy controls intact and gives a manual fallback", async () => {
  const { action, context, elements } = messageActionsApp();
  context.navigator.clipboard.writeText = async () => { throw new Error("denied"); };
  const button = action("copy-code");
  const markup = button.innerHTML;
  await button.click();
  assert.equal(button.innerHTML, markup);
  assert.ok(!button.classList.contains("is-copied"));
  assert.match(elements.get("toast").textContent, /选择文本复制/);
});

test("edit fills, resizes, saves and focuses the composer without changing history or sending", async () => {
  const { app, action, context, prompt, document, elements } = messageActionsApp();
  const history = JSON.stringify(app.state.turns);
  let sends = 0;
  context.rpc = async () => { sends++; };
  await action("edit-user", "latest").click();
  assert.equal(prompt.value, "新的请求\n第二行");
  assert.equal(prompt.style.height, "82px");
  assert.equal(document.activeElement, prompt);
  assert.deepEqual([prompt.selectionStart, prompt.selectionEnd], [prompt.value.length, prompt.value.length]);
  assert.equal(app.state.drafts[`${app.state.selected}:thread:thread`], prompt.value);
  assert.match(elements.get("toast").textContent, /已填入/);
  assert.equal(JSON.stringify(app.state.turns), history);
  assert.equal(sends, 0);
});

test("edit and retry protect unsent text, whitespace, stored drafts and staged files", async () => {
  const { app, action, context, document, prompt, elements } = messageActionsApp();
  let sends = 0;
  context.rpc = async () => { sends++; };
  const key = `${app.state.selected}:thread:thread`;
  for (const button of [action("edit-user", "old"), action("retry-user", "latest")]) {
    for (const value of ["未发送", "  \n"]) {
      prompt.value = value;
      await button.click();
      assert.equal(prompt.value, value);
      assert.equal(document.activeElement, prompt);
      assert.match(elements.get("toast").textContent, /已保留/);
    }
    prompt.value = "";
    app.state.drafts[key] = "本地草稿";
    await button.click();
    assert.equal(app.state.drafts[key], "本地草稿");
    delete app.state.drafts[key];
    app.state.attachmentDrafts[key] = [{ id: "file" }];
    await button.click();
    assert.equal(app.state.attachmentDrafts[key].length, 1);
    assert.equal(prompt.value, "");
    delete app.state.attachmentDrafts[key];
  }
  assert.equal(sends, 0);
});

test("retry goes through the existing send path once, blocking stale, offline or ambiguous clicks", async () => {
  const { app, action, context, prompt } = messageActionsApp();
  const state = app.state;
  const retry = action("retry-user", "latest");
  const sent = [];
  const result = deferred();
  context.rpc = (method, params) => { sent.push({ method, params }); return result.promise; };
  for (const [field, blocked] of [["readOnly", true], ["browserOnline", false], ["online", false], ["loading", true], ["sending", true]]) {
    const previous = state[field];
    state[field] = blocked;
    await retry.click();
    state[field] = previous;
  }
  state.turns.at(-1).status = "inProgress";
  await retry.click();
  state.turns.at(-1).status = "completed";
  state.turns.push({ id: "later", items: [{ id: "new", type: "userMessage", content: [] }] });
  await retry.click();
  state.turns.pop();
  state.outbox.push({ agentId: state.selected, threadId: state.current.id });
  await retry.click();
  state.outbox.pop();
  state.messageQueues.set(state.current.id, { entries: [{ id: "queued" }] });
  await retry.click();
  state.messageQueues.clear();
  assert.equal(sent.length, 0);
  assert.equal(prompt.value, "");
  const sending = retry.click();
  await retry.click();
  assert.equal(sent.length, 1);
  assert.equal(sent[0].method, "turn/start");
  assert.equal(sent[0].params.threadId, "thread");
  assert.equal(sent[0].params.input[0].text, "新的请求\n第二行");
  assert.equal(state.outbox.length, 1);
  result.resolve({ turn: { id: "resent", status: "inProgress", items: [] } });
  await sending;
  assert.equal(state.outbox.length, 0);
  assert.equal(prompt.value, "");
});

test("retrying a mixed image and text message requests review before sending", async () => {
  const { app, action, context, document, prompt, elements } = messageActionsApp();
  app.state.turns.at(-1).items[0].content.push({ type: "localImage", path: "/example.png" });
  let sends = 0;
  context.rpc = async () => { sends++; };
  await action("retry-user", "latest").click();
  assert.equal(sends, 0);
  assert.equal(prompt.value, "新的请求\n第二行");
  assert.equal(document.activeElement, prompt);
  assert.match(elements.get("toast").textContent, /核对内容和附件/);
});

test("a failed plain text retry restores the composer and leaves the original turn in place", async () => {
  const { app, action, context, prompt } = messageActionsApp();
  const history = JSON.stringify(app.state.turns);
  context.rpc = async () => { throw new Error("send rejected"); };
  await action("retry-user", "latest").click();
  assert.equal(prompt.value, "新的请求\n第二行");
  assert.equal(JSON.stringify(app.state.turns), history);
  assert.equal(app.state.sending, false);
  assert.equal(app.state.outbox.length, 0);
});

test("touch layouts keep chat actions visible, avoid input zoom and limit animation to motion opt-in", () => {
  const css = readFileSync(new URL("styles.css", import.meta.url), "utf8");
  const touch = css.match(/@media \(max-width: 760px\), \(pointer: coarse\)[^{]*\{([\s\S]*?)\n\}/)?.[1] || "";
  const fonts = touch.match(/([^{}]+)\{\s*font-size: 16px;\s*\}/)?.[1] || "";
  for (const id of ["search", "thread-search-input", "model-search", "directory-path", "prompt"])
    assert.ok(fonts.split(",").map((name) => name.trim()).includes("#" + id), id);
  assert.match(touch, /\.user \.message-tools\s*\{\s*opacity: 1/);
  assert.match(touch, /\.message-tools button, \.code-copy,[^{}]*\.composer-options button\s*\{[^}]*min-height: 44px/);
  assert.match(touch, /\.jump-latest\s*\{\s*min-height: 44px/);
  const motion = css.match(/@media \(prefers-reduced-motion: no-preference\)\s*\{([\s\S]*?)\n\}/)?.[1] || "";
  assert.match(motion, /\.markdown\.is-streaming\s*\{[^}]*--stream-cursor-animation: pulse/);
  assert.match(motion, /\.jump-latest\.has-new \.jump-latest-dot\s*\{[^}]*animation: pulse/);
  assert.match(css, /\.markdown\.is-streaming::after[^{]*\{[^}]*animation: var\(--stream-cursor-animation, none\)/);
});

test("streaming keeps operation groups collapsed unless the user opened them", () => {
  const { app, elements } = loadApp();
  app.state.current = { id: "thread" };
  app.state.turns = [{ id: "turn", status: "inProgress", items: [
    { id: "think", type: "reasoning", reasoningText: "分析" },
    { id: "command", type: "commandExecution", command: "node test.mjs", status: "inProgress" },
  ] }];
  app.renderMessages();
  assert.match(elements.get("messages").innerHTML, /data-detail="operations:think" data-active="true">/);
  assert.doesNotMatch(elements.get("messages").innerHTML, /data-detail="operations:think"[^>]*\sopen/);
  app.rememberDisclosure("operations:think", false);
  app.renderMessages();
  assert.match(elements.get("messages").innerHTML, /data-detail="operations:think" data-active="true">/);
  app.state.turns[0].status = "completed";
  app.renderMessages();
  assert.match(elements.get("messages").innerHTML, /data-detail="operations:think" data-active="false">/);
  app.rememberDisclosure("operations:think", true);
  app.state.turns[0].items[1].status = "completed";
  app.renderMessages();
  assert.match(elements.get("messages").innerHTML, /data-detail="operations:think" data-active="false" open/);
});

test("operation events and history pagination patch blocks without remounting existing messages", () => {
  const { app, elements } = loadApp();
  app.state.current = { id: "thread" };
  const history = { id: "history", status: "completed", items: [{ id: "old", type: "agentMessage", text: "History" }] };
  const live = { id: "live", status: "inProgress", items: [] };
  app.state.historyCursor = "earlier";
  app.state.turns = [history, live];
  app.renderMessages();
  const root = elements.get("messages");
  const [olderButton, oldMessage] = root.children;
  for (const item of [
    { id: "command", type: "commandExecution", command: "go test", status: "inProgress" },
    { id: "search", type: "webSearch", query: "results" },
  ]) {
    app.onEvent({ method: "item/started", params: { threadId: "thread", turnId: "live", item } });
    app.renderMessages();
    assert.equal(root.children[0], olderButton);
    assert.equal(root.children[1], oldMessage);
  }
  const group = root.children[2];
  assert.match(group.outerHTML, /data-detail="operations:command"/);
  app.state.historyCursor = null;
  app.state.turns.unshift({ id: "earlier", status: "completed", items: [{ id: "earliest", type: "agentMessage", text: "Earlier" }] });
  app.renderMessages();
  assert.match(root.children[0].outerHTML, /data-item-id="earliest"/);
  assert.equal(root.children[1], oldMessage);
  assert.equal(root.children[2], group);
  assert.equal(olderButton.parentNode, null);
});

test("history, detached, read-only and interrupted states use readable Chinese copy", () => {
  const { app, elements } = newThreadApp();
  Object.assign(app.state, {
    current: { id: "thread", codexrmTurnStates: { stopped: "interrupted", running: "inProgress" } }, historyCursor: "earlier", readOnly: true,
    info: { cwd: "/project", closeCodexDesktop: true },
    turns: [
      { id: "omitted", status: "completed", codexrmHistoryOmitted: true, items: [] },
      { id: "stopped", status: "interrupted", items: [] },
      { id: "running", status: "inProgress", items: [] },
      { id: "unknown", status: "unknown", items: [] },
    ],
  });
  app.renderMessages();
  const readOnly = elements.get("messages").innerHTML;
  for (const text of [
    "加载更早的消息",
    "此会话由另一个 Codex 实例运行，请先结束原会话或新建会话",
    "关闭桌面 Codex",
    "部分历史记录已被 Codex 省略，无法完整显示",
    "任务已中断",
    "任务正在运行 · 只读模式",
    "任务状态未知 · 只读模式",
  ]) assert.ok(readOnly.includes(text), `missing status copy: ${text}`);
  assert.doesNotMatch(readOnly, /\?\?\?/);

  app.state.readOnly = false;
  app.state.detached = true;
  app.renderMessages();
  const detached = elements.get("messages").innerHTML;
  assert.match(detached, /会话已分离，正在同步最新状态/);
  assert.doesNotMatch(detached, /\?\?\?/);
});

test("429 exhaustion enables Continue in the same thread and suppresses duplicate clicks", async () => {
  const { app, context, elements } = newThreadApp();
  const thread = { id: "existing-thread", cwd: "/project", turns: [{ id: "original-turn", status: "inProgress", items: [] }] };
  context.rpc = async () => ({ thread });
  await app.openThread(thread.id);
  const button = elements.get("continue-turn");
  const reportError = (willRetry) => app.onEvent({ method: "error", params: {
    threadId: thread.id, turnId: "original-turn", willRetry, error: { message: "429 Too Many Requests" },
  } });
  reportError(true);
  assert.equal(button.hidden, true);
  reportError(false);
  assert.equal(button.hidden, false);
  assert.equal(button.disabled, false);
  const started = deferred();
  const calls = [];
  context.rpc = (method, params) => { calls.push({ method, params }); return started.promise; };
  const click = button.onclick();
  await button.onclick();
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, "turn/start");
  assert.equal(calls[0].params.threadId, thread.id);
  assert.match(calls[0].params.input[0].text, /请从中断处继续/);
  assert.equal(app.state.outbox[0].afterTurnId, "original-turn");
  elements.get("prompt").value = "new draft";
  started.resolve({ turn: { id: "new-turn", status: "inProgress", items: [] } });
  await click;
  assert.equal(elements.get("prompt").value, "new draft");
  assert.equal(button.hidden, true);
  assert.equal(app.state.outbox.length, 0);
});

test("reopening a stopped thread restores Continue and preserves its paused queue", async () => {
  const storage = new Map();
  const { app, context, elements } = newThreadApp(storage);
  const thread = { id: "existing-thread", cwd: "/project", turns: [{ id: "stopped", status: "interrupted", items: [] }] };
  context.rpc = async () => ({ thread });
  await app.openThread(thread.id);
  const button = elements.get("continue-turn");
  assert.equal(button.hidden, false);
  app.acceptMessageQueue({ threadId: thread.id, entries: [{ id: "queued", input: [] }], paused: true });
  context.rpc = async (method) => {
    assert.equal(method, "turn/start");
    throw new Error("device rejected continuation");
  };
  await button.onclick();
  assert.equal(button.hidden, false);
  assert.equal(button.disabled, false);
  assert.equal(elements.get("prompt").value, "");
  assert.equal(app.state.messageQueues.get(thread.id).entries.length, 1);
  context.rpc = async () => { throw Object.assign(new Error("connection closed"), { uncertain: true }); };
  await button.onclick();
  assert.equal(button.disabled, true);
  assert.equal(app.state.outbox.length, 1);
  const reloaded = newThreadApp(storage);
  reloaded.context.rpc = async () => ({ thread });
  await reloaded.app.openThread(thread.id);
  assert.equal(reloaded.elements.get("continue-turn").disabled, true);
});

const gpuRenderer = "ANGLE (AMD, AMD Radeon 780M Graphics (0x00001900) Direct3D11 vs_5_0 ps_5_0, D3D11)";
test("mobile device settings show the Agent version and request a remote update", async () => {
  const { app, context, elements } = loadApp();
  Object.assign(app.state, {
    selected: "device",
    devices: [{ token: "token", agent: { agentId: "device", serverName: "Computer", os: "windows", arch: "amd64", appVersion: "0.6.0" } }],
    online: true,
    info: { version: "0.6.0", remoteUpdate: true, transport: "websocket" },
  });
  context.window.confirm = () => true;
  app.settings();
  assert.match(elements.get("device-detail").textContent, /电脑 Agent v0\.6\.0/);
  assert.equal(elements.get("update-agent").hidden, false);
  assert.match(app.createDeviceButton(app.state.devices[0]).innerHTML, /v0\.6\.0/);
  let method;
  context.rpc = async (name) => { method = name; return { updateAvailable: true, updatePending: true }; };
  await app.updateAgent();
  assert.equal(method, "codexrm/update");
  assert.equal(elements.get("update-agent").disabled, false);
});

test("remote desktop close is capability-gated and requires confirmation", async () => {
  const { app, context, elements } = newThreadApp();
  const button = elements.get("close-codex-desktop");
  app.settings();
  assert.equal(button.hidden, true);
  app.state.info.closeCodexDesktop = true;
  app.settings();
  assert.equal(button.hidden, false);
  let calls = 0;
  const response = deferred();
  context.rpc = (name, params, timeout) => {
    assert.equal(name, "codexrm/desktop/close");
    assert.equal(JSON.stringify(params), "{}");
    assert.equal(timeout, 15000);
    calls++;
    return response.promise;
  };
  context.window.confirm = () => false;
  await button.onclick();
  assert.equal(calls, 0);
  context.window.confirm = (message) => {
    assert.match(message, /任务可能会中断/);
    return true;
  };
  const pending = button.onclick();
  assert.equal(button.disabled, true);
  await button.onclick();
  assert.equal(calls, 1);
  response.resolve({ closed: false });
  await pending;
  assert.equal(button.disabled, false);
  app.state.online = false;
  app.settings();
  assert.equal(button.hidden, true);
  await button.onclick();
  assert.equal(calls, 1);
});

test("closing desktop Codex from a read-only conversation reopens it without sending a message", async () => {
  const { app, context, elements } = newThreadApp();
  const thread = { id: "occupied", cwd: "/project", turns: [] };
  app.state.info.closeCodexDesktop = true;
  Object.assign(app.state, { readOnly: true, current: thread });
  app.renderMessages();
  assert.match(elements.get("messages").innerHTML, /id="close-codex-from-thread"/);
  const calls = [];
  context.window.confirm = () => true;
  context.rpc = async (method) => {
    calls.push(method);
    return method === "codexrm/desktop/close" ? { closed: true } : { thread };
  };
  await app.closeCodexDesktop();
  assert.deepEqual(calls, ["codexrm/desktop/close", "thread/resume"]);
  assert.equal(app.state.current.id, thread.id);
  assert.equal(app.state.readOnly, false);
});

function rendererContext(renderer = gpuRenderer) {
  const gl = {
    releases: 0,
    getExtension(name) {
      if (name === "WEBGL_debug_renderer_info") return { UNMASKED_RENDERER_WEBGL: 0x9246 };
      if (name === "WEBGL_lose_context") return { loseContext() { gl.releases++; } };
    },
    getParameter(parameter) { assert.equal(parameter, 0x9246); return renderer; },
  };
  return gl;
}

test("pairing uses the complete WebGL GPU renderer and releases the temporary context", async () => {
  const gl = rendererContext();
  const { claims, profile, contextRequests } = loadApp(new Map(), `#pair=${fixtureCode}`, {
    webgl: gl, navigator: { userAgent: "Mozilla/5.0 (Windows NT 10.0) Chrome/130.0.0.0" },
  });
  await new Promise(setImmediate);
  assert.equal(claims[0].clientName, gpuRenderer);
  assert.equal(claims[0].deviceType, "desktop");
  assert.equal(profile.browserClientProfile().clientName, gpuRenderer);
  assert.deepEqual(contextRequests, ["webgl2"]);
  assert.equal(gl.releases, 1);
});

test("WebGL 1 devices retain their GPU name and mobile type when WebGL 2 is unavailable", () => {
  const gl = rendererContext("Adreno (TM) 750");
  const { profile, contextRequests } = loadApp(new Map(), "", {
    webgl: (kind) => kind === "webgl" ? gl : null,
    navigator: { userAgent: "Mozilla/5.0 (Linux; Android 14) Chrome/130 Mobile" },
  });
  const detected = profile.browserClientProfile();
  assert.equal(detected.clientName, "Adreno (TM) 750");
  assert.equal(detected.deviceType, "mobile");
  assert.deepEqual(contextRequests, ["webgl2", "webgl"]);
  assert.equal(gl.releases, 1);
});

test("blocked, missing and empty WebGL renderer information still permits pairing with a useful fallback", async () => {
  for (const webgl of [null, () => { throw new Error("WebGL blocked"); }, { getExtension() { return null; } }, rendererContext("  ")]) {
    const { claims } = loadApp(new Map(), `#pair=${fixtureCode}`, {
      webgl, navigator: { userAgent: "Mozilla/5.0 (Windows NT 10.0) Firefox/130.0" },
    });
    await new Promise(setImmediate);
    assert.equal(claims[0].clientName, "Windows · Firefox");
    assert.equal(claims[0].deviceType, "desktop");
  }
});

test("existing pairings update their own profile on connection without re-pairing or repeated writes", async () => {
  const storage = new Map([["codexrm.devices.v2", JSON.stringify([{ token: "existing-token", agent: { agentId: "device" } }])]]);
  const { app, profiles, claims } = loadApp(storage, "", { webgl: rendererContext() });
  app.state.socket.onopen();
  await new Promise(setImmediate);
  assert.equal(claims.length, 0);
  assert.equal(profiles.length, 1);
  assert.equal(profiles[0].clientName, gpuRenderer);
  assert.equal(profiles[0].authorization, "Bearer existing-token");
  app.connect({ reconnect: true });
  app.state.socket.onopen();
  await new Promise(setImmediate);
  assert.equal(profiles.length, 1);
});

test("profile synchronization failures leave the connection usable and retry on reconnect", async () => {
  const { app, context } = loadApp(new Map(), "", { webgl: rendererContext() });
  app.state.devices = [{ token: "existing-token", agent: { agentId: "device" } }];
  app.state.selected = "device";
  let attempts = 0;
  context.api = async () => { if (++attempts === 1) throw new Error("temporarily offline"); return {}; };
  app.connect();
  const firstSocket = app.state.socket;
  firstSocket.onopen();
  await new Promise(setImmediate);
  assert.equal(app.state.socket, firstSocket);
  app.connect({ reconnect: true });
  app.state.socket.onopen();
  await new Promise(setImmediate);
  assert.equal(attempts, 2);
});

function providerApp(storage) {
  const loaded = loadApp(storage);
  Object.assign(loaded.app.state, {
    selected: "device", devices: [{ token: "token", agent: { agentId: "device" } }],
    online: true, loaded: true, info: { providerModels: true, cwd: "/project" },
  });
  const model = (name) => ({ model: name, supportedReasoningEfforts: [{ reasoningEffort: "low" }, { reasoningEffort: "high" }] });
  const providers = [
    { id: "", runtimeId: "", name: "Current", models: [model("shared")] },
    { id: "ccswitch_a", runtimeId: "ccswitch_a", name: "A", models: [model("shared"), model("alternate")] },
    { id: "ccswitch_b", runtimeId: "ccswitch_b", name: "B", models: [model("shared"), model("other")] },
  ];
  loaded.context.rpc = async () => ({ providers });
  return { ...loaded, providers };
}

test("the model menu combines the active catalog and searches CC Switch notes", async () => {
  const { app, elements, providers } = providerApp();
  providers[0].aliasOf = "ccswitch_a";
  providers[1].name = providers[2].name = "Sub2API";
  providers[1].notes = "日常使用";
  providers[2].notes = "备用账号";
  app.state.current = { id: "native", modelProvider: "custom", model: "shared" };
  await app.loadModels();
  elements.get("choose-model").onclick();
  const groups = () => elements.get("model-choices").children;
  const labels = (group) => group.children.map((child) => child.textContent || child.children[0]?.textContent);
  assert.equal(groups().length, 2);
  assert.deepEqual(labels(groups()[0]), ["Sub2API", "日常使用", "shared", "alternate"]);
  assert.deepEqual(labels(groups()[1]), ["Sub2API", "备用账号", "shared", "other"]);
  assert.equal(groups()[0].children[2].getAttribute("aria-checked"), "true");
  elements.get("model-search").value = "备用账号";
  elements.get("model-search").oninput();
  assert.deepEqual(groups().map(labels), [["Sub2API", "备用账号", "shared", "other"]]);
});

test("same-provider model changes keep the chat and unsupported changes never open a new chat", async () => {
  const { app, elements } = providerApp();
  await app.loadModels();
  app.state.current = { id: "thread-a", modelProvider: "ccswitch_a", model: "shared", cwd: "/project" };
  app.selectThreadModel({ thread: app.state.current });
  elements.get("model").value = app.modelKey("ccswitch_a", "alternate");
  elements.get("model").onchange();
  assert.equal(app.state.current.id, "thread-a");
  assert.equal(app.turnParams("test").model, "alternate");
  elements.get("model").value = app.modelKey("ccswitch_b", "shared");
  elements.get("model").onchange();
  assert.equal(app.state.current.id, "thread-a");
  assert.equal(app.selectedModel().providerId, "ccswitch_a");
});

test("switching to a different model and endpoint keeps the chat, history and draft", async () => {
  const { app, context, elements } = providerApp();
  await app.loadModels();
  app.state.info.threadModelProviderSwitch = true;
  app.state.current = { id: "thread-a", modelProvider: "ccswitch_a", model: "shared" };
  app.state.turns = [{ id: "previous", items: [] }];
  app.selectThreadModel({ thread: app.state.current });
  elements.get("effort").value = "high";
  elements.get("prompt").value = "draft";
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push([method, { ...params }]);
    if (method === "codexrm/thread/switchProvider") return { providerId: "ccswitch_b", model: "other" };
    return { turn: { id: "next", status: "inProgress", items: [] } };
  };
  elements.get("model").value = app.modelKey("ccswitch_b", "other");
  await elements.get("model").onchange();
  assert.deepEqual(calls[0], ["codexrm/thread/switchProvider", { threadId: "thread-a", providerId: "ccswitch_b", model: "other" }]);
  assert.equal(app.state.current.id, "thread-a");
  assert.equal(app.threadProviderId(), "ccswitch_b");
  assert.equal(app.state.turns[0].id, "previous");
  assert.equal(elements.get("prompt").value, "draft");
  assert.equal(app.state.current.model, "other");
  await app.submit();
  assert.deepEqual(calls.map(([method]) => method), ["codexrm/thread/switchProvider", "turn/start"]);
  assert.equal(calls[1][1].threadId, "thread-a");
  assert.equal(calls[1][1].model, "other");
});

test("a failed same-model endpoint switch keeps the old provider and draft", async () => {
  const { app, context, elements } = providerApp();
  await app.loadModels();
  app.state.info.sameModelProviderSwitch = true;
  app.state.current = { id: "thread-a", modelProvider: "ccswitch_a", model: "shared" };
  app.selectThreadModel({ thread: app.state.current });
  elements.get("prompt").value = "draft";
  context.rpc = async () => { throw new Error("busy"); };
  elements.get("model").value = app.modelKey("ccswitch_b", "shared");
  await elements.get("model").onchange();
  assert.equal(app.state.current.id, "thread-a");
  assert.equal(app.selectedModel().providerId, "ccswitch_a");
  assert.equal(elements.get("prompt").value, "draft");
  assert.equal(app.state.loading, false);
});

test("refresh preserves an unsent model and effort selection within the current supplier", async () => {
  const { app, elements } = providerApp();
  await app.loadModels();
  app.state.current = { id: "thread-a", modelProvider: "ccswitch_a", model: "shared", cwd: "/project" };
  app.selectThreadModel({ thread: app.state.current });
  elements.get("model").value = app.modelKey("ccswitch_a", "alternate");
  elements.get("model").onchange();
  elements.get("effort").value = "low";
  await app.loadModels(true);
  assert.equal(app.selectedModel().model, "alternate");
  assert.equal(app.turnParams("test").effort, "low");
});

test("opening another thread clears the previous thread's explicit reasoning choice", async () => {
  const { app, elements } = providerApp();
  await app.loadModels();
  const first = { id: "first", modelProvider: "ccswitch_a", model: "shared" };
  app.state.current = first;
  app.selectThreadModel({ thread: first, reasoningEffort: "high" });
  elements.get("effort").value = "high";
  const second = { id: "second", modelProvider: "ccswitch_b", model: "shared" };
  app.state.current = second;
  app.selectThreadModel({ thread: second, reasoningEffort: null });
  assert.equal(elements.get("effort").value, "");
  assert.equal(app.turnParams("test").effort, undefined);
});

test("a missing supplier remains distinct from the current Codex configuration", async () => {
  const { app, context, elements, providers } = providerApp();
  await app.loadModels();
  app.state.current = { id: "thread-a", modelProvider: "ccswitch_a", model: "shared", cwd: "/project" };
  app.selectThreadModel({ thread: app.state.current });
  context.rpc = async () => ({ providers: providers.filter((p) => p.id !== "ccswitch_a") });
  await app.loadModels(true);
  assert.equal(app.threadProviderId(), "ccswitch_a");
  assert.equal(app.selectedModel().providerId, "ccswitch_a");
  elements.get("model").value = app.modelKey("", "shared");
  elements.get("model").onchange();
  assert.equal(app.state.current.id, "thread-a");
  assert.equal(app.selectedModel().providerId, "ccswitch_a");
});

test("opening a conversation with a missing supplier shows history and blocks only sending until switch", async () => {
  const { app, context, elements, providers } = providerApp();
  providers.splice(1, 1);
  await app.loadModels();
  app.state.info.threadModelProviderSwitch = true;
  const calls = [];
  context.rpc = async (method) => {
    calls.push(method);
    if (method === "thread/resume") return { nextCursor: "older", thread: {
      id: "thread-a", modelProvider: "ccswitch_a", model: "shared", historyMode: "paginated",
      codexrmProviderUnavailable: true, turns: [{ id: "previous", status: "interrupted", items: [] }],
    } };
    if (method === "codexrm/thread/switchProvider") return { providerId: "ccswitch_b", model: "other" };
    if (method === "turn/start") return { turn: { id: "next", status: "inProgress", items: [] } };
    throw new Error(`unexpected ${method}`);
  };
  await app.openThread("thread-a");
  assert.equal(app.state.turns[0].id, "previous");
  assert.equal(app.state.historyCursor, "older");
  assert.equal(elements.get("model").disabled, false);
  elements.get("prompt").value = "draft";
  app.resizePrompt();
  assert.equal(elements.get("send").disabled, true);
  assert.equal(elements.get("continue-turn").hidden, true);
  assert.match(elements.get("composer-hint").textContent, /切换到可用的供应商/);
  await app.submit();
  assert.deepEqual(calls, ["thread/resume"]);
  elements.get("model").value = app.modelKey("ccswitch_b", "other");
  await elements.get("model").onchange();
  assert.equal(app.state.current.id, "thread-a");
  assert.equal(app.state.turns[0].id, "previous");
  assert.equal(elements.get("prompt").value, "draft");
  assert.equal(elements.get("send").disabled, false);
  await app.submit();
  assert.deepEqual(calls, ["thread/resume", "codexrm/thread/switchProvider", "turn/start"]);
});

test("new chats keep the current Codex model instead of substituting a catalog default", async () => {
  const { app, providers } = providerApp();
  providers[0].models.push({ model: "gpt-6.2-sol", displayName: "6.2 Sol", isDefault: true });
  await app.loadModels();
  assert.equal(app.selectedModel(), undefined);
  app.newChat();
  assert.equal(app.selectedModel(), undefined);
});

test("new chats reuse the last provider, model and effort across workspaces and reloads", async () => {
  const storage = new Map();
  const { app, elements } = providerApp(storage);
  await app.loadModels();
  elements.get("model").value = app.modelKey("ccswitch_b", "shared");
  elements.get("model").onchange();
  elements.get("effort").value = "high";
  elements.get("effort").onchange();
  await app.selectWorkspace("/other");
  assert.equal(app.selectedModel().providerId, "ccswitch_b");
  assert.equal(elements.get("effort").value, "high");
  const reloaded = providerApp(storage);
  await reloaded.app.loadModels();
  assert.equal(reloaded.app.selectedModel().providerId, "ccswitch_b");
  assert.equal(reloaded.elements.get("effort").value, "high");
  reloaded.app.newChat();
  assert.equal(reloaded.elements.get("effort").value, "high");
});

test("the last model wins over older workspace preferences and stays scoped to its device", async () => {
  const { app, elements } = providerApp();
  await app.loadModels();
  elements.get("model").value = app.modelKey("ccswitch_a", "alternate");
  elements.get("model").onchange();
  await app.selectWorkspace("/other");
  elements.get("model").value = app.modelKey("ccswitch_b", "shared");
  elements.get("model").onchange();
  await app.selectWorkspace("/project");
  assert.equal(app.selectedModel().providerId, "ccswitch_b");
  app.state.selected = "another-device";
  app.newChat();
  assert.equal(app.selectedModel(), undefined);
});

test("removed and unavailable last models fall back without leaking the previous effort", async () => {
  const { app, context, elements, providers } = providerApp();
  await app.loadModels();
  elements.get("model").value = app.modelKey("ccswitch_b", "shared");
  elements.get("model").onchange();
  elements.get("effort").value = "high";
  elements.get("effort").onchange();
  context.rpc = async () => ({ providers: providers.map((p) => ({ ...p, unavailable: p.id === "ccswitch_b" })) });
  await app.loadModels(true);
  assert.equal(app.selectedModel(), undefined);
  assert.equal(elements.get("effort").value, "");
  context.rpc = async () => ({ providers: [] });
  await app.loadModels(true);
  app.newChat();
  assert.equal(app.selectedModel(), undefined);
  elements.get("effort").onchange();
  context.rpc = async () => ({ providers });
  await app.loadModels();
  assert.equal(app.selectedModel().providerId, "ccswitch_b");
});

test("reading history preserves the default until a message uses that model", async () => {
  const { app, context, elements } = providerApp();
  await app.loadModels();
  elements.get("model").value = app.modelKey("ccswitch_b", "shared");
  elements.get("model").onchange();
  app.state.current = { id: "history", modelProvider: "ccswitch_a", model: "alternate" };
  app.selectThreadModel({ thread: app.state.current });
  app.newChat();
  assert.equal(app.selectedModel().providerId, "ccswitch_b");
  app.state.current = { id: "history", modelProvider: "ccswitch_a", model: "alternate" };
  app.selectThreadModel({ thread: app.state.current });
  elements.get("prompt").value = "continue";
  context.rpc = async () => ({ turn: { id: "next", status: "inProgress", items: [] } });
  await app.submit();
  app.newChat();
  assert.equal(app.selectedModel().providerId, "ccswitch_a");
  assert.equal(app.selectedModel().model, "alternate");
});

test("accepted queued and priority messages remember their model; failed sends preserve the earlier choice", async () => {
  for (const mode of ["queue", "steer"]) for (const fail of [false, true]) {
    const { app, context, elements } = providerApp();
    await app.loadModels();
    elements.get("model").value = app.modelKey("ccswitch_b", "shared");
    elements.get("model").onchange();
    app.state.info.messageQueue = true;
    app.state.current = { id: "history", modelProvider: "ccswitch_a", model: "alternate" };
    app.state.turns = [{ id: "active", status: "inProgress", items: [] }];
    app.selectThreadModel({ thread: app.state.current });
    elements.get("prompt").value = "continue";
    context.rpc = async () => {
      if (fail) throw new Error("offline");
      return { threadId: "history", version: 1, entries: [], turnId: "active" };
    };
    await app.submit(null, mode);
    app.newChat();
    assert.equal(app.selectedModel().providerId, fail ? "ccswitch_b" : "ccswitch_a");
  }
});

test("the DSH model menu searches providers and models and applies model and effort choices", async () => {
  const { app, elements, windowListeners } = providerApp();
  await app.loadModels();
  elements.get("model-trigger").onclick();
  assert.equal(elements.get("model-trigger")["aria-expanded"], "true");
  elements.get("choose-model").onclick();
  elements.get("model-search").value = "alternate";
  elements.get("model-search").oninput();
  windowListeners.get("resize")();
  assert.equal(elements.get("model-menu").hidden, false);
  assert.equal(elements.get("model-search").value, "alternate");
  const groups = elements.get("model-choices").children;
  assert.equal(groups.length, 1);
  groups[0].children.at(-1).onclick();
  assert.equal(app.selectedModel().model, "alternate");
  assert.equal(elements.get("model-menu").hidden, true);
  elements.get("model-trigger").onclick();
  elements.get("choose-effort").onclick();
  elements.get("effort-choices").children.at(-1).onclick();
  assert.equal(elements.get("effort").value, "high");
  assert.equal(elements.get("model-effort-label").textContent, "high");
  app.newChat();
  assert.equal(app.selectedModel().model, "alternate");
  assert.equal(elements.get("effort").value, "high");
});

function connectionApp(options = {}) {
  const harness = loadApp(new Map(), "", options);
  const { app, context, timers } = harness;
  const sockets = [];
  context.WebSocket = class {
    static CONNECTING = 0;
    static OPEN = 1;
    constructor() { this.readyState = 0; this.sent = []; sockets.push(this); }
    open() { this.readyState = 1; this.onopen?.(); }
    send(message) { this.sent.push(JSON.parse(message)); }
    receive(envelope) { this.onmessage?.({ data: JSON.stringify(envelope) }); }
    close() { this.readyState = 3; return this.onclose?.(); }
  };
  context.bootstrap = async () => { app.state.loaded = true; context.renderConnection(); };
  app.state.devices = [{ token: "test-token", agent: { agentId: "device", serverName: "Computer" } }];
  app.state.selected = "device";
  app.connect();
  const tick = (id) => {
    assert.ok(timers.has(id), `expected timer ${id}`);
    const { callback } = timers.get(id);
    timers.delete(id);
    callback();
  };
  return { ...harness, sockets, tick };
}

test("a secure module loaded before the socket opens still bootstraps and renders conversations", async () => {
  const { app, context, elements, sockets } = connectionApp();
  const calls = [];
  let initializedAt;
  context.bootstrap = app.bootstrap;
  app.state.devices[0].secureKey = "device-key";
  const replies = {
    "codexrm/info": { name: "测试电脑", cwd: "/project", workspaces: false },
    "thread/list": { data: [{ id: "existing-thread", name: "已有对话", cwd: "/project" }], nextCursor: null },
    "model/list": { data: [] },
  };
  context.testSecureRelay.connectSecure = (socket, _client, _key, { onReady, onMessage }) => {
    initializedAt = socket.readyState;
    return {
      consume() { onReady(); },
      send({ message: { id, method } }) {
        calls.push(method);
        queueMicrotask(() => onMessage({ type: "server_message", message: { id, result: replies[method] } }));
        return true;
      },
    };
  };

  app.connect();
  await flush();
  assert.equal(initializedAt, 0, "module loads while the WebSocket is still connecting");
  const socket = sockets.at(-1);
  socket.open();
  socket.receive({ type: "welcome", status: "connected" });
  await flush();

  assert.ok(calls.includes("thread/list"), "authenticated connection must send the conversation list request");
  assert.equal(app.state.loaded, true);
  assert.equal(app.state.threads[0]?.id, "existing-thread");
  const workspace = elements.get("workspaces").children[0];
  assert.equal(workspace.children[1].children[0].dataset.threadId, "existing-thread");
});

test("foreground reconnect keeps a spinner until the device returns, then shows one success toast", async () => {
  const { app, elements, document, documentListeners, windowListeners, sockets, timers, tick } = connectionApp();
  const first = sockets[0];
  first.open();
  first.receive({ type: "welcome", status: "connected" });
  const notice = elements.get("connection-notice");
  assert.equal(notice.hidden, true, "initial connection is not a reconnection");
  elements.get("prompt").value = "unfinished draft";
  document.hidden = true;
  await first.close();
  assert.equal(notice.dataset.status, "reconnecting");
  assert.equal(elements.get("connection-notice-text").textContent, "连接被断开，重连中");
  assert.equal(notice.hidden, false);
  assert.equal(timers.has(app.state.connectionNoticeTimer), false, "reconnecting does not auto-dismiss");
  const scheduledRetry = app.state.reconnectTimer;
  document.hidden = false;
  documentListeners.get("visibilitychange")();
  windowListeners.get("pageshow")();
  assert.equal(sockets.length, 2, "foreground events share one retry");
  assert.equal(timers.has(scheduledRetry), false);
  const retry = sockets[1];
  retry.open();
  assert.equal(notice.dataset.status, "reconnecting", "an open relay alone is not success");
  retry.receive({ type: "welcome", status: "connecting" });
  assert.equal(notice.dataset.status, "reconnecting");
  app.toast("another notification");
  assert.equal(notice.hidden, false, "ordinary toasts cannot replace the connection notice");
  assert.equal(elements.get("prompt").value, "unfinished draft");
  assert.notEqual(elements.get("prompt").disabled, true);
  retry.receive({ type: "agent_status", status: "connected" });
  assert.equal(notice.dataset.status, "success");
  assert.equal(elements.get("connection-notice-text").textContent, "重连成功");
  const successTimer = app.state.connectionNoticeTimer;
  retry.receive({ type: "agent_status", status: "connected" });
  assert.equal(app.state.connectionNoticeTimer, successTimer, "duplicate statuses do not repeat success");
  assert.equal(timers.get(successTimer).delay, 4500);
  tick(successTimer);
  assert.equal(notice.hidden, true);
});

test("foreground probes healthy sockets and replaces sockets that silently stopped responding", () => {
  const { app, documentListeners, windowListeners, elements, sockets, timers, tick } = connectionApp();
  const first = sockets[0];
  first.open();
  first.receive({ type: "welcome", status: "connected" });
  documentListeners.get("visibilitychange")();
  windowListeners.get("online")();
  assert.equal(first.sent.length, 1, "do not send overlapping probes");
  const ping = first.sent[0];
  const deadline = app.state.pongTimer;
  first.receive({ type: "pong", pingId: "stale-ping" });
  assert.equal(timers.has(deadline), true);
  first.receive({ type: "pong", pingId: ping.pingId });
  assert.equal(timers.has(deadline), false);
  assert.equal(sockets.length, 1, "healthy foreground connections stay open");
  assert.equal(elements.get("connection-notice").hidden, true);
  documentListeners.get("visibilitychange")();
  tick(app.state.pongTimer);
  assert.equal(sockets.length, 2);
  assert.equal(first.readyState, 3);
  assert.equal(app.state.online, false);
  assert.equal(elements.get("connection-notice").dataset.status, "reconnecting");
});

test("retries continue when the auth check stalls; expired pairings stop retrying on foreground", async () => {
  const { app, context, sockets, timers, tick, documentListeners, elements } = connectionApp();
  let rejectAuth;
  context.api = () => new Promise((_resolve, reject) => { rejectAuth = reject; });
  const closing = sockets[0].close();
  tick(app.state.reconnectTimer);
  rejectAuth(Object.assign(new Error("old unauthorized response"), { status: 401 }));
  await closing;
  assert.equal(app.state.pairingExpired, false, "old auth checks cannot change a new connection");
  context.api = async () => { throw Object.assign(new Error("unauthorized"), { status: 401 }); };
  await sockets[1].close();
  assert.equal(app.state.pairingExpired, true);
  assert.equal(timers.has(app.state.reconnectTimer), false);
  assert.equal(elements.get("connection-notice").hidden, false);
  assert.equal(elements.get("connection-label").textContent, "配对已过期");
  assert.match(elements.get("connection-notice-text").textContent, /草稿会保留/);
  const repair = elements.get("connection-notice").querySelectorAll("button")[0];
  assert.equal(repair.textContent, "重新配对");
  repair.onclick();
  assert.equal(elements.get("pair-dialog").open, true);
  documentListeners.get("visibilitychange")();
  assert.equal(sockets.length, 2);
});

test("agent reconnects and background success remain visible until the user returns", () => {
  const { app, sockets, document, documentListeners, elements, timers, tick } = connectionApp();
  const socket = sockets[0];
  socket.open();
  socket.receive({ type: "welcome", status: "connected" });
  socket.receive({ type: "agent_status", status: "connecting" });
  assert.equal(elements.get("connection-notice").dataset.status, "reconnecting");
  document.hidden = true;
  socket.receive({ type: "agent_status", status: "connected" });
  assert.equal(timers.has(app.state.connectionNoticeTimer), false);
  document.hidden = false;
  documentListeners.get("visibilitychange")();
  assert.equal(elements.get("connection-notice").hidden, false);
  assert.equal(timers.get(app.state.connectionNoticeTimer).delay, 4500);
  tick(app.state.connectionNoticeTimer);
  assert.equal(elements.get("connection-notice").hidden, true);
  app.disconnectSocket();
  assert.equal(app.state.connectionStatus, "");
  assert.equal(app.state.pingID, null);
  assert.equal(elements.get("connection-notice").hidden, true);
});

test("a stalled connection attempt has a deadline and manual connections clear reconnect state", () => {
  const { app, sockets, tick, elements } = connectionApp();
  tick(app.state.connectionTimer);
  assert.equal(sockets.length, 2);
  assert.equal(app.state.connectionStatus, "reconnecting");
  app.connect();
  assert.equal(sockets.length, 3);
  assert.equal(app.state.connectionStatus, "");
  sockets[2].open();
  sockets[2].receive({ type: "welcome", status: "connected" });
  assert.equal(elements.get("connection-notice").hidden, true);
});

test("five seconds hidden suspends the socket until the page becomes visible", async () => {
  const { app, elements, document, documentListeners, windowListeners, sockets, advance } = connectionApp();
  const first = sockets[0];
  first.open();
  first.receive({ type: "welcome", status: "connected" });
  const staleClose = first.onclose;
  app.state.current = { id: "running-thread" };
  app.state.turns = [{ id: "turn", status: "inProgress", items: [] }];
  elements.get("prompt").value = "unfinished draft";
  document.hidden = true;
  documentListeners.get("visibilitychange")();
  advance(4999);
  assert.equal(first.readyState, 1);
  assert.equal(app.state.online, true);
  advance(1);
  assert.equal(first.readyState, 3);
  assert.equal(app.state.socket, null);
  assert.equal(app.state.online, false);
  assert.equal(app.state.pending.size, 0);
  assert.equal(elements.get("connection-notice").hidden, true, "an intentional pause is silent");
  assert.equal(first.sent.length, 0, "hiding the page does not interrupt the running task");
  assert.equal(app.state.current.id, "running-thread");
  assert.equal(app.state.turns[0].status, "inProgress");
  assert.equal(elements.get("prompt").value, "unfinished draft");
  await staleClose();
  first.receive({ type: "agent_status", status: "connected" });
  windowListeners.get("pageshow")();
  windowListeners.get("online")();
  app.connect();
  advance(30000);
  assert.equal(sockets.length, 1, "background callbacks cannot reopen the socket");
  assert.equal(app.state.online, false, "stale messages cannot undo the pause");
  document.hidden = false;
  documentListeners.get("visibilitychange")();
  windowListeners.get("pageshow")();
  assert.equal(sockets.length, 2, "foreground events create a single connection");
  sockets[1].open();
  sockets[1].receive({ type: "welcome", status: "connected" });
  assert.equal(app.state.online, true);
  assert.equal(app.state.loaded, true);
  assert.equal(elements.get("prompt").value, "unfinished draft");
});

test("brief background visits preserve the socket and restart the grace period", () => {
  const { document, documentListeners, sockets, advance } = connectionApp();
  const first = sockets[0];
  first.open();
  first.receive({ type: "welcome", status: "connected" });
  document.hidden = true;
  documentListeners.get("visibilitychange")();
  advance(4999);
  document.hidden = false;
  documentListeners.get("visibilitychange")();
  first.receive({ type: "pong", pingId: first.sent.at(-1).pingId });
  advance(1);
  assert.equal(first.readyState, 1);
  assert.equal(sockets.length, 1);
  document.hidden = true;
  documentListeners.get("visibilitychange")();
  advance(4999);
  assert.equal(first.readyState, 1, "a new background visit gets a full five seconds");
  documentListeners.get("visibilitychange")();
  advance(1);
  assert.equal(first.readyState, 3, "duplicate events cannot extend the grace period");
});

test("a retry during the background grace period still suspends at the original deadline", async () => {
  const { document, documentListeners, sockets, advance } = connectionApp();
  document.hidden = true;
  documentListeners.get("visibilitychange")();
  await sockets[0].close();
  advance(3000);
  assert.equal(sockets.length, 2);
  assert.equal(sockets[1].readyState, 0);
  advance(2000);
  assert.equal(sockets[1].readyState, 3);
  advance(30000);
  assert.equal(sockets.length, 2, "connection deadlines cannot reconnect after suspension");
});

test("suspending an in-flight send releases the composer for the next connection", async () => {
  const { app, elements, document, documentListeners, sockets, advance } = connectionApp();
  sockets[0].open();
  sockets[0].receive({ type: "welcome", status: "connected" });
  app.state.current = { id: "thread" };
  elements.get("prompt").value = "send this";
  const sending = app.submit({ preventDefault() {} });
  assert.equal(app.state.sending, true);
  assert.equal(app.state.pending.size, 1);
  document.hidden = true;
  documentListeners.get("visibilitychange")();
  advance(5000);
  await sending;
  assert.equal(app.state.pending.size, 0);
  assert.equal(app.state.sending, false);
  document.hidden = false;
  documentListeners.get("visibilitychange")();
  elements.get("prompt").value = "next message";
  sockets[1].open();
  sockets[1].receive({ type: "welcome", status: "connected" });
  assert.equal(elements.get("send").disabled, false);
});

test("a background pause preserves expired pairing status", async () => {
  const { app, context, document, documentListeners, sockets, advance } = connectionApp();
  context.api = async () => { throw Object.assign(new Error("unauthorized"), { status: 401 }); };
  await sockets[0].close();
  assert.equal(app.state.pairingExpired, true);
  document.hidden = true;
  documentListeners.get("visibilitychange")();
  advance(5000);
  assert.equal(app.state.pairingExpired, true);
  document.hidden = false;
  documentListeners.get("visibilitychange")();
  advance(30000);
  assert.equal(sockets.length, 1, "visibility changes cannot revive expired credentials");
});

test("a page opened in the background also disconnects after five seconds", () => {
  const { document, documentListeners, sockets, advance } = connectionApp({ hidden: true });
  advance(4999);
  assert.equal(sockets[0].readyState, 0);
  advance(1);
  assert.equal(sockets[0].readyState, 3);
  advance(30000);
  assert.equal(sockets.length, 1);
  document.hidden = false;
  documentListeners.get("visibilitychange")();
  assert.equal(sockets.length, 2);
});

test("pairing links claim the code once and display the Chinese success message", async () => {
  const { app, claims, history, elements } = loadApp(new Map(), `#view=welcome&pair=${fixtureCode}`, {
    serverName: "测试电脑",
  });
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(claims.length, 1);
  assert.equal(claims[0].route, fixtureRoute);
  assert.equal(claims[0].code, undefined);
  assert.equal(app.state.devices[0].secureKey, "device-key");
  assert.equal(app.state.devices[0].token, "token");
  assert.equal(history.url, "/?keep=1#view=welcome");
  assert.equal(elements.get("toast").textContent, "配对成功：测试电脑");
});

test("post-pairing initialization shows a readable error when the secure channel cannot send", async () => {
  const { app, elements } = newThreadApp();
  app.state.devices[0].secureKey = "device-key";
  app.state.socket = { readyState: 1 };
  app.state.secureRelay = { send: () => false };

  await app.bootstrap(app.state.generation);

  assert.equal(elements.get("toast").textContent, "加密连接暂不可用，请重新连接设备。");
  assert.equal(app.state.pending.size, 0);
  assert.equal(app.state.loaded, false);
});

test("pairing dialog click handlers do not use the event as a pair code", () => {
  const { elements, document } = loadApp();
  const pairCode = document.getElementById("pair-code");
  const click = { type: "click", toString: () => "[object PointerEvent]" };
  const buttons = [
    ["add-device", elements.get("add-device")],
    ["empty-device", elements.get("devices").children[0]],
  ];
  for (const [name, button] of buttons) {
    pairCode.value = "stale";
    button.onclick(click);
    assert.equal(pairCode.value, "", name);
  }
});

test("Android download is available without pairing and opens the Releases guide", () => {
  const { elements, document } = loadApp();
  const dialog = document.getElementById("android-download-dialog");
  let opened = false;
  dialog.showModal = () => { opened = true; };
  elements.get("android-download").onclick();
  assert.equal(opened, true);

  const html = readFileSync(new URL("index.html", import.meta.url), "utf8");
  const button = html.match(/<button\b[^>]*id="android-download"[^>]*>/)?.[0];
  assert.ok(button);
  assert.doesNotMatch(button, /\s(?:disabled|hidden)\b/);
  const guide = html.match(/<dialog id="android-download-dialog"[^>]*>[\s\S]*?<\/dialog>/)?.[0];
  assert.ok(guide);
  assert.match(guide, /向部署方获取已签名的 Android ARM64 APK/);
  assert.match(guide, /检查更新/);
  assert.doesNotMatch(guide, /github\.com.*\/releases/);
});

test("connection button opens device selection instead of the pairing dialog", () => {
  const { app, context, elements, document } = loadApp();
  const deviceDialog = document.getElementById("device-dialog");
  const pairDialog = document.getElementById("pair-dialog");
  let deviceOpen = false;
  let pairOpen = false;
  let connections = 0;
  deviceDialog.showModal = () => { deviceOpen = true; };
  deviceDialog.close = () => { deviceOpen = false; };
  pairDialog.showModal = () => { pairOpen = true; };
  context.connect = () => { connections++; };
  const click = { type: "click", toString: () => "[object PointerEvent]" };

  elements.get("connection-button").onclick(click);
  assert.equal(deviceOpen, true);
  assert.equal(pairOpen, false);
  assert.match(elements.get("device-options").children[0].textContent, /尚未配对设备/);

  app.state.devices = [
    { token: "one", agent: { agentId: "first", serverName: "First" } },
    { token: "two", agent: { agentId: "second", serverName: "Second" } },
  ];
  app.state.selected = "first";
  elements.get("connection-button").onclick(click);
  const options = elements.get("device-options").children;
  assert.equal(options.length, 2);
  assert.match(options[0].className, /selected/);
  options[1].onclick(click);
  assert.equal(deviceOpen, false);
  assert.equal(pairOpen, false);
  assert.equal(app.state.selected, "second");
  assert.equal(connections, 1);
});

test("workspace section collapse persists across reloads", () => {
  const storage = new Map();
  const { app, elements } = loadApp(storage);
  const toggle = elements.get("toggle-workspaces");
  const history = elements.get("workspace-history");
  assert.equal(history.hidden, false);
  assert.equal(toggle["aria-expanded"], "true");

  toggle.onclick({ type: "click" });
  assert.equal(app.state.workspaceSectionCollapsed, true);
  assert.equal(history.hidden, true);
  assert.equal(toggle["aria-expanded"], "false");
  assert.equal(toggle["aria-label"], "展开工作区");
  assert.equal(JSON.parse(storage.get("codexrm.workspaceSectionCollapsed")), true);

  const reloaded = loadApp(storage);
  assert.equal(reloaded.app.state.workspaceSectionCollapsed, true);
  assert.equal(reloaded.elements.get("workspace-history").hidden, true);
  reloaded.elements.get("toggle-workspaces").onclick({ type: "click" });
  assert.equal(reloaded.app.state.workspaceSectionCollapsed, false);
  assert.equal(reloaded.elements.get("workspace-history").hidden, false);
  assert.equal(JSON.parse(storage.get("codexrm.workspaceSectionCollapsed")), false);
});

test("sidebar pointer resizing clamps width, captures the pointer and persists only the final value", () => {
  const storage = new Map();
  const { elements, document } = loadApp(storage);
  const handle = elements.get("sidebar-resize");
  elements.get("sidebar").getBoundingClientRect = () => ({ width: 260 });
  handle.onpointerdown({ button: 0, pointerId: 1, clientX: 258, preventDefault() {} });
  assert.equal(handle.hasPointerCapture(1), true);
  assert.equal(document.body.classList.contains("sidebar-resizing"), true);
  handle.onpointermove({ pointerId: 2, clientX: 500 });
  assert.equal(handle["aria-valuenow"], "260");
  handle.onpointermove({ pointerId: 1, clientX: 438 });
  assert.equal(document.documentElement.style["--sidebar-width"], "440px");
  assert.equal(storage.has("codexrm.sidebarWidth"), false);
  handle.onpointermove({ pointerId: 1, clientX: 5000 });
  assert.equal(handle["aria-valuenow"], "520");
  handle.onpointerup({ pointerId: 1 });
  assert.equal(handle.hasPointerCapture(1), false);
  assert.equal(document.body.classList.contains("sidebar-resizing"), false);
  assert.equal(JSON.parse(storage.get("codexrm.sidebarWidth")), 520);
  assert.equal(loadApp(storage).elements.get("sidebar-resize")["aria-valuenow"], "520");
  handle.onpointerdown({ button: 0, pointerId: 3, clientX: 260, preventDefault() {} });
  handle.onpointermove({ pointerId: 3, clientX: -500 });
  handle.onpointercancel({ pointerId: 3 });
  assert.equal(JSON.parse(storage.get("codexrm.sidebarWidth")), 220);
});

test("sidebar width supports keys and reset, adapts to the viewport and ignores mobile or collapsed drags", () => {
  const storage = new Map([["codexrm.sidebarWidth", "420"]]);
  const { elements, context, document, windowListeners } = loadApp(storage);
  const handle = elements.get("sidebar-resize");
  handle.onkeydown({ key: "ArrowRight", preventDefault() {} });
  assert.equal(handle["aria-valuenow"], "430");
  context.window.innerWidth = 800;
  windowListeners.get("resize")();
  assert.equal(handle["aria-valuenow"], "360");
  assert.equal(JSON.parse(storage.get("codexrm.sidebarWidth")), 430);
  handle.onkeydown({ key: "Home", preventDefault() {} });
  assert.equal(handle["aria-valuenow"], "220");
  handle.onkeydown({ key: "End", preventDefault() {} });
  assert.equal(handle["aria-valuenow"], "360");
  handle.ondblclick();
  assert.equal(handle["aria-valuenow"], "240");
  assert.equal(document.documentElement.style["--sidebar-width"], undefined);
  assert.equal(JSON.parse(storage.get("codexrm.sidebarWidth")), null);
  context.matchMedia = () => ({ matches: true });
  handle.onpointerdown({ button: 0, pointerId: 1, clientX: 240, preventDefault() { assert.fail("mobile drag"); } });
  context.matchMedia = () => ({ matches: false });
  document.body.classList.add("sidebar-collapsed");
  handle.onpointerdown({ button: 0, pointerId: 2, clientX: 240, preventDefault() { assert.fail("collapsed drag"); } });
});

function deletionApp() {
  const harness = loadApp();
  harness.app.state.online = true;
  harness.app.state.loaded = true;
  harness.app.state.selected = "device";
  harness.app.state.current = { id: "current", name: "当前对话", cwd: "/project" };
  harness.app.state.threads = [{ ...harness.app.state.current }, { id: "other", name: "另一个对话", cwd: "/project" }];
  harness.app.renderThreads();
  return harness;
}

test("right-click targets the listed conversation without opening it and confirmation deletes only that target", async () => {
  const { app, elements, context } = deletionApp();
  const calls = [];
  context.rpc = async (method, params) => { calls.push({ method, params }); return {}; };
  const row = elements.get("workspaces").children[0].children[1].children.find(row => row.dataset.threadId === "other");
  row.oncontextmenu({ clientX: 1195, clientY: 795, preventDefault() {} });
  assert.equal(elements.get("thread-menu").hidden, false);
  assert.equal(elements.get("thread-menu").style.left, "1024px");
  assert.equal(elements.get("thread-menu").style.top, "744px");
  assert.equal(app.state.current.id, "current");
  elements.get("delete-thread").onclick();
  assert.equal(elements.get("delete-thread-dialog").open, true);
  assert.equal(elements.get("delete-thread-name").textContent, "另一个对话");
  assert.equal(calls.length, 0);
  await elements.get("confirm-delete-thread").onclick();
  assert.deepEqual(calls.map(({ method, params }) => [method, params.threadId]), [["thread/archive", "other"]]);
  assert.deepEqual(Array.from(app.state.threads, t => t.id), ["current"]);
  assert.equal(app.state.current.id, "current");
  assert.equal(elements.get("delete-thread-dialog").open, false);
});

test("Antigravity separates permanent deletion from archive and honors deletion events", async () => {
  const {app, elements, context} = deletionApp();
  app.state.info = {threadDelete: true};
  app.state.drafts["device:thread:other"] = "forgotten";
  app.state.drafts["device:thread:current"] = "keep";
  app.state.attachmentDrafts["device:thread:other"] = [];
  const calls = [];
  context.rpc = async (method, {threadId}) => { calls.push([method, threadId]); return {}; };
  app.requestThreadDeletion("other");
  assert.match(elements.get("delete-thread-description").textContent, /无法撤销/);
  assert.equal(elements.get("confirm-delete-thread").textContent, "永久删除");
  await elements.get("confirm-delete-thread").onclick();
  await elements.get("archive-thread").onclick();
  assert.deepEqual(calls, [["thread/delete","other"],["thread/archive","current"]]);
  assert.equal(app.state.drafts["device:thread:other"], undefined);
  assert.equal(app.state.attachmentDrafts["device:thread:other"], undefined);
  assert.equal(app.state.drafts["device:thread:current"], "keep");
  app.state.threads.push({id:"elsewhere"});
  app.onEvent({method:"thread/deleted",params:{threadId:"elsewhere"}});
  assert.equal(app.state.threads.length, 0);
});

test("Antigravity branches from a selected reply or the whole conversation", async () => {
  const {app, elements, context} = deletionApp();
  const item = {type:"agentMessage",id:"reply",text:"answer"};
  assert.doesNotMatch(app.itemHTML(item), /data-fork-item/);
  app.state.info = {threadFork:true,name:"Antigravity"};
  assert.match(app.itemHTML(item), /data-fork-item="reply"/);
  const calls = [], opened = [];
  context.rpc = async (method, params) => {
    calls.push([method, params.threadId, params.lastTurnId, params.excludeTurns]);
    return {thread:{id:"branch",name:"Branch",cwd:"/project"}};
  };
  context.openThread = async id => opened.push(id);
  await context.forkThread("turn-1");
  await elements.get("fork-thread").onclick();
  assert.deepEqual(calls, [["thread/fork","current","turn-1",true],["thread/fork","current",undefined,true]]);
  assert.deepEqual(opened, ["branch","branch"]);
});

test("cancelling deletion makes no request; failures keep the conversation and allow a retry", async () => {
  const { app, elements, context } = deletionApp();
  let calls = 0;
  context.rpc = async () => { calls++; throw new Error("archive failed"); };
  app.requestThreadDeletion("other");
  elements.get("delete-thread-dialog").close();
  await elements.get("confirm-delete-thread").onclick();
  assert.equal(calls, 0);
  app.requestThreadDeletion("other");
  await elements.get("confirm-delete-thread").onclick();
  assert.equal(calls, 1);
  assert.equal(elements.get("delete-thread-dialog").open, true);
  assert.equal(elements.get("delete-thread-error").textContent, "archive failed");
  assert.equal(elements.get("confirm-delete-thread").disabled, false);
  assert.equal(app.state.threads.length, 2);
  context.rpc = async () => ({});
  await elements.get("confirm-delete-thread").onclick();
  assert.equal(app.state.threads.length, 1);
});

test("deleting the current conversation returns home and duplicate confirmation sends only once", async () => {
  const { app, elements, context } = deletionApp();
  let resolve;
  let calls = 0;
  context.rpc = () => { calls++; return new Promise(r => resolve = r); };
  app.requestThreadDeletion("current");
  const pending = elements.get("confirm-delete-thread").onclick();
  await elements.get("confirm-delete-thread").onclick();
  assert.equal(calls, 1);
  resolve({});
  await pending;
  assert.equal(app.state.current, null);
  assert.equal(elements.get("welcome").hidden, false);
  assert.deepEqual(Array.from(app.state.threads, t => t.id), ["other"]);
});

test("offline and running conversations cannot be deleted and keyboard menus close on Escape", () => {
  const { app, elements } = deletionApp();
  const row = elements.get("workspaces").children[0].children[1].children.find(row => row.dataset.threadId === "other");
  app.state.online = false;
  row.onkeydown({ key: "F10", shiftKey: true, preventDefault() {} });
  assert.equal(elements.get("delete-thread").disabled, true);
  elements.get("thread-menu").listeners.get("keydown")({ key: "Escape", preventDefault() {}, stopPropagation() {} });
  assert.equal(elements.get("thread-menu").hidden, true);
  row.onkeydown({ key: "ContextMenu", preventDefault() {} });
  elements.get("search").oninput();
  assert.equal(elements.get("thread-menu").hidden, true);
  row.onkeydown({ key: "ContextMenu", preventDefault() {} });
  elements.get("sidebar").listeners.get("scroll")();
  assert.equal(elements.get("thread-menu").hidden, true);
  app.state.online = true;
  app.state.threads[1].status = { type: "active" };
  app.requestThreadDeletion("other");
  assert.notEqual(elements.get("delete-thread-dialog").open, true);
});

test("late archive results preserve a newly selected conversation or device", async () => {
  for (const switchDevice of [false, true]) {
    const { app, context } = deletionApp();
    let resolve;
    context.rpc = () => new Promise(r => resolve = r);
    const pending = app.removeThread("current");
    app.state.current = { id: "other" };
    if (switchDevice) {
      app.state.generation++;
      app.state.selected = "new-device";
      app.state.threads = [{ id: "current" }];
    }
    resolve({});
    await pending;
    assert.equal(app.state.current.id, "other");
    assert.equal(app.state.threads.some(t => t.id === "current"), switchDevice);
  }
});

test("an in-flight history response cannot restore an archived conversation", async () => {
  const { app, context } = deletionApp();
  let resolve;
  context.rpc = () => new Promise(r => resolve = r);
  const pending = app.loadThreads();
  app.onEvent({ method: "thread/archived", params: { threadId: "other" } });
  resolve({ data: [{ id: "current" }, { id: "other" }], nextCursor: null });
  await pending;
  assert.deepEqual(Array.from(app.state.threads, t => t.id), ["current"]);
  assert.equal(app.state.threadListLoading, false);
});

test("discover every cwd, merge Windows aliases, sort folders and chats by update", () => {
  const { app } = loadApp();
  app.state.info = { os: "windows" };
  app.state.workspaces = [{ name: "Pinned", path: "C:/pinned" }];
  app.state.threads = [
    { id: "old", cwd: "C:/A/", updatedAt: 1 },
    { id: "other", cwd: "C:/B", updatedAt: 20 },
    { id: "new", cwd: "c:\\a", updatedAt: 30 },
  ];
  const groups = app.workspaceGroups();
  assert.deepEqual(Array.from(groups, (g) => g.path), ["c:\\a", "C:/B", "C:/pinned"]);
  assert.deepEqual(Array.from(groups[0].threads, (t) => t.id), ["new", "old"]);
});

test("workspace totals include archives and survive filtering, folding and a background turn", async () => {
  const { app, context, elements } = loadApp();
  app.state.selected = "device";
  app.state.online = true;
  app.state.info = { os: "windows", workspaceTokenUsage: true };
  app.state.workspaces = [{ name: "Empty", path: "C:/empty" }];
  let total = 3000000070;
  const batches = [];
  context.rpc = async (method, params) => {
    if (method === "thread/list") return { data: [
      { id: "a", name: "visible", cwd: "C:/app", updatedAt: 20 },
      { id: "b", name: "hidden", cwd: "c:/APP/", updatedAt: 2 },
    ] };
    batches.push([method, ...params.paths]);
    return { "C:/app": { totalTokens: total, archivedTokens: 50 }, "C:/empty": { totalTokens: 0, archivedTokens: 0 } };
  };
  await app.loadThreads();
  await flush();
  assert.deepEqual(batches, [["codexrm/workspace/tokenUsage", "C:/app", "C:/empty"]]);
  const heading = (index = 0) => elements.get("workspaces").children[index].children[0].children[0];
  assert.match(heading(1).innerHTML, /累计 0 Token/);
  heading().onclick();
  assert.match(heading().innerHTML, /累计 3,000,000,070 Token · 含归档 50/);
  elements.get("search").value = "visible";
  app.renderThreads();
  assert.match(heading().innerHTML, /累计 3,000,000,070 Token/);
  total++;
  app.onEvent({ method: "turn/completed", params: { threadId: "a", turn: { id: "turn", status: "completed" } } });
  await flush();
  assert.match(heading().innerHTML, /累计 3,000,000,071 Token/);
});

test("late or unavailable workspace usage never becomes another device's total or zero", async () => {
  const { app, context } = loadApp();
  app.state.online = true;
  app.state.info = { workspaceTokenUsage: true };
  app.state.workspaces = [{ name: "A", path: "/app" }];
  const late = deferred();
  context.rpc = () => late.promise;
  const first = context.refreshWorkspaceUsage();
  app.state.generation++;
  late.resolve({ "/app": { totalTokens: 123 } });
  await first;
  assert.equal(app.state.workspaceUsage.size, 0);
  context.rpc = async () => { throw new Error("unavailable"); };
  await context.refreshWorkspaceUsage();
  assert.equal(app.state.workspaceUsage.size, 0);
});

test("folders over 15 show their 10 most recently active chats and reveal older chats independently", () => {
  const { app, elements } = loadApp();
  app.state.selected = "device-a";
  app.state.threads = [["large", 16], ["other", 17], ["small", 15]].flatMap(([folder, size]) =>
    Array.from({ length: size }, (_, index) => ({
      id: `${folder}-${index + 1}`,
      name: `${folder} chat ${index + 1}`,
      cwd: `/${folder}`,
      updatedAt: index + 1,
    })),
  );
  const history = (folder) => elements.get("workspaces").children.find((g) => g.dataset.path === `/${folder}`)?.children[1];
  const ids = (folder) => history(folder).children.flatMap((row) => row.dataset.threadId ? [row.dataset.threadId] : []);
  const older = (folder) => history(folder).children.find((row) => row.className === "workspace-older-threads");
  app.renderThreads();
  assert.deepEqual(ids("large"), Array.from({ length: 10 }, (_, i) => `large-${16 - i}`));
  assert.equal(ids("small").length, 15);
  assert.equal(older("small"), undefined);
  assert.equal(older("large").textContent, "展开其余 6 条对话");
  assert.equal(older("large").getAttribute("aria-expanded"), "false");

  older("large").onclick();
  assert.equal(ids("large").length, 16);
  assert.equal(older("large").getAttribute("aria-expanded"), "true");
  assert.equal(ids("other").length, 10);
  app.state.selected = "device-b";
  app.renderThreads();
  assert.equal(ids("large").length, 10);
  app.state.selected = "device-a";
  app.renderThreads();
  assert.equal(ids("large").length, 16);
  older("large").onclick();
  assert.equal(ids("large").length, 10);

  elements.get("search").value = "large chat 2";
  app.renderThreads();
  assert.deepEqual(ids("large"), ["large-2"]);
  assert.equal(older("large"), undefined);
  elements.get("search").value = "";
  app.onEvent({ method: "turn/started", params: { threadId: "large-1", turn: { id: "turn" } } });
  assert.equal(ids("large")[0], "large-1");
  assert.equal(ids("large").length, 10);
});

test("running conversations show a spinner before the title and clear it on completion", () => {
  const { app, elements } = loadApp();
  app.state.current = { id: "thread", name: "运行任务", cwd: "/project" };
  app.state.threads = [{ ...app.state.current, status: { type: "idle" } }];
  app.renderThreads();
  const button = () => elements.get("workspaces").children[0].children[1].children[0].children[0];
  assert.equal(button().children[0].className, "thread-name");
  app.onEvent({ method: "turn/started", params: {
    threadId: "thread", turn: { id: "turn", status: "inProgress", items: [] },
  } });
  assert.equal(button().children[0].className, "thread-spinner");
  assert.equal(button().children[0]["aria-hidden"], "true");
  assert.equal(button().children[1].textContent, "运行任务");
  assert.equal(button().children[2].textContent, "进行中");
  app.onEvent({ method: "turn/completed", params: {
    threadId: "thread", turn: { id: "turn", status: "completed", items: [] },
  } });
  assert.equal(button().children.length, 1);
  assert.equal(button().children[0].className, "thread-name");
});

test("streaming lifecycle is announced once without flooding the message log", () => {
  const { app, elements } = loadApp();
  app.state.current = { id: "thread", name: "任务", cwd: "/project" };
  app.onEvent({ method: "turn/started", params: {
    threadId: "thread", turn: { id: "turn", status: "inProgress", items: [] },
  } });
  assert.match(elements.get("turn-status").textContent, /开始处理/);
  app.onEvent({ method: "item/agentMessage/delta", params: { threadId: "thread", turnId: "turn", itemId: "reply", delta: "chunk" } });
  assert.match(elements.get("turn-status").textContent, /开始处理/, "deltas must not re-announce");
  app.onEvent({ method: "turn/completed", params: {
    threadId: "thread", turn: { id: "turn", status: "completed", items: [] },
  } });
  assert.match(elements.get("turn-status").textContent, /已完成/);
  app.onEvent({ method: "turn/completed", params: {
    threadId: "thread", turn: { id: "turn2", status: "completed", error: { message: "boom" }, items: [] },
  } });
  assert.match(elements.get("turn-status").textContent, /失败：boom/);
});

test("header overflow keeps home actions available and hands off to the existing dialogs", () => {
  const { app, document, elements } = loadApp();
  const trigger = elements.get("header-more");
  const menu = elements.get("header-actions-dialog");
  assert.equal(elements.get("thread-actions").hidden, true);
  trigger.onclick();
  assert.equal(menu.open, true);
  assert.equal(trigger.getAttribute("aria-expanded"), "true");
  elements.get("header-device").onclick();
  assert.equal(menu.open, false);
  assert.equal(trigger.getAttribute("aria-expanded"), "false");
  assert.equal(elements.get("device-dialog").open, true);
  elements.get("device-dialog").close();
  trigger.onclick();
  elements.get("header-theme").onclick();
  assert.equal(document.documentElement.dataset.theme, "light");
  assert.equal(menu.open, false);
  app.state.current = { id: "thread", name: "远程工作区" };
  app.setHome(false);
  assert.equal(elements.get("thread-actions").hidden, false);
  trigger.onclick();
  elements.get("header-new-chat").onclick();
  assert.equal(menu.open, false);
  assert.equal(app.state.current, null);
  assert.equal(elements.get("header-title").hidden, false);
});

test("topbar keeps the sidebar menu icon on home and in a conversation", () => {
  const { app, context, elements, document } = loadApp();
  const html = readFileSync(new URL("index.html", import.meta.url), "utf8");
  const buttonIcon = html.match(/<button\b[^>]*\bid="toggle-sidebar"[^>]*\bdata-icon="([^"]+)"/);
  assert.equal(buttonIcon?.[1], "menu");
  const button = elements.get("toggle-sidebar");
  // The DOM double does not hydrate icons from static markup.
  const menuIcon = vm.runInContext('icon("menu")', context);
  button.innerHTML = menuIcon;
  app.setHome(true);
  assert.equal(button.innerHTML, menuIcon);
  app.state.current = { id: "thread", name: "Conversation" };
  app.setHome(false);
  assert.equal(button.innerHTML, menuIcon);
  context.matchMedia = () => ({ matches: true });
  button.onclick();
  assert.equal(document.body.classList.contains("sidebar-open"), true);
  assert.equal(button.getAttribute("aria-expanded"), "true");
  assert.equal(app.state.current.id, "thread");
  button.onclick();
  assert.equal(document.body.classList.contains("sidebar-open"), false);
  assert.equal(button.getAttribute("aria-expanded"), "false");
});

test("conversation title edits inline and retains the dialog rename entry", async () => {
  const { app, context, elements } = loadApp();
  app.state.current = { id: "thread", name: "旧标题", cwd: "/project" };
  app.state.threads = [{ ...app.state.current }];
  app.setHome(false);
  assert.equal(elements.get("header-title").hidden, true);
  assert.equal(elements.get("header-subtitle").hidden, false);
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push({ method, params });
    return {};
  };
  const button = elements.get("header-subtitle");
  const form = elements.get("title-rename-form");
  const input = elements.get("title-rename-input");
  button.onclick();
  assert.equal(form.hidden, false);
  assert.equal(button.hidden, true);
  assert.equal(input.value, "旧标题");
  assert.equal(input.selected, true);
  input.value = "  新标题  ";
  await form.requestSubmit();
  assert.equal(calls[0].method, "thread/name/set");
  assert.equal(calls[0].params.threadId, "thread");
  assert.equal(calls[0].params.name, "新标题");
  assert.equal(app.state.current.name, "新标题");
  assert.equal(app.state.threads[0].name, "新标题");
  assert.equal(button.textContent, "新标题");
  assert.equal(form.hidden, true);
  assert.equal(button.hidden, false);

  elements.get("thread-actions").onclick();
  elements.get("thread-name").value = "对话框标题";
  await elements.get("rename-form").requestSubmit();
  assert.equal(app.state.current.name, "对话框标题");
  assert.equal(calls.length, 2);

  button.onclick();
  input.value = "不保存";
  let prevented = false;
  input.onkeydown({ key: "Escape", preventDefault() { prevented = true; } });
  assert.equal(prevented, true);
  assert.equal(form.hidden, true);
  assert.equal(button.hidden, false);
  assert.equal(app.state.current.name, "对话框标题");
  assert.equal(calls.length, 2);
});

test("typing and streaming deltas do not rebuild unrelated composer lists", () => {
  const { app, elements } = runningApp();
  let workspaceRebuilds = 0;
  let queueRebuilds = 0;
  for (const [id, count] of [["workspace-select", () => workspaceRebuilds++], ["message-queue", () => queueRebuilds++]]) {
    const element = elements.get(id);
    const original = element.replaceChildren;
    element.replaceChildren = (...nodes) => { count(); return original.apply(element, nodes); };
  }
  elements.get("prompt").value = "fast input";
  app.resizePrompt();
  app.onEvent({ method: "item/agentMessage/delta", params: { threadId: "thread", turnId: "active", itemId: "reply", delta: "chunk" } });
  assert.equal(workspaceRebuilds, 0);
  assert.equal(queueRebuilds, 0);
  assert.equal(elements.get("send").disabled, false);
});

test("load all pages without cwd or provider restrictions; deduplicate page overlap", async () => {
  const { app, context } = loadApp();
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push({ method, params });
    return params.cursor
      ? { data: [{ id: "a", cwd: "/a", updatedAt: 2 }, { id: "b", cwd: "/b", updatedAt: 1 }], nextCursor: null }
      : { data: [{ id: "a", cwd: "/a", updatedAt: 2 }], nextCursor: "page2" };
  };
  await app.loadThreads();
  assert.equal(calls.length, 2);
  assert.equal(calls[0].params.cwd, undefined);
  assert.equal(calls[0].params.sortDirection, "desc");
  assert.equal(calls[0].params.modelProviders.length, 0);
  assert.equal(app.state.threads.length, 2);
  assert.equal(app.state.threadListLoading, false);
});

test("external interrupted snapshot requires durable evidence before showing stopped", () => {
  const { app } = loadApp();
  app.state.readOnly = true;
  app.state.current = { codexrmTurnStates: { running: "inProgress", stopped: "interrupted", done: "completed" } };
  for (const [id, want] of [["running", "inProgress"], ["stopped", "interrupted"], ["done", "completed"], ["missing", "unknown"]])
    assert.equal(app.displayedTurnStatus({ id, status: "interrupted" }), want);
  app.state.readOnly = false;
  assert.equal(app.displayedTurnStatus({ id: "running", status: "interrupted" }), "interrupted");
});

test("parallel approvals retain answers, await acknowledgements and permit retries", () => {
  const { app, elements } = loadApp();
  const sent = [];
  app.state.online = true;
  app.state.socket = { readyState: 1, send: (raw) => sent.push(JSON.parse(raw)) };
  app.state.current = { id: "thread" };
  app.onEvent({ id: "question", method: "item/tool/requestUserInput", params: { threadId: "thread", questions: [{ id: "q", question: "Answer?" }] } });
  const question = app.state.approvalCards.get("question");
  question.querySelectorAll("textarea")[0].value = "keep this answer";
  for (const id of ["cmd1", "cmd2", "cmd3"])
    app.onEvent({ id, method: "item/commandExecution/requestApproval", params: { threadId: "thread", turnId: "turn", itemId: "same-item" } });
  assert.equal(app.state.approvalCards.get("question"), question);
  assert.equal(question.querySelectorAll("textarea")[0].value, "keep this answer");
  elements.get("approval-area").querySelectorAll("button").find((b) => b.textContent === "全部允许 (3)").onclick();
  assert.deepEqual(sent.map((s) => s.message.id), ["cmd1", "cmd2", "cmd3"]);
  assert.equal(app.state.requests.size, 4);
  assert.equal(app.state.responding.size, 3);
  app.onEvent({ method: "codexrm/request/resolved", params: { id: "cmd2" } });
  assert.equal(app.state.requests.has("cmd1"), true);
  assert.equal(app.state.requests.has("cmd2"), false);
  app.onEvent({ method: "codexrm/request/failed", params: { id: "cmd1", message: "retry" } });
  assert.equal(app.state.responding.has("cmd1"), false);
  assert.equal(app.answerRequest("cmd1", { decision: "accept" }), true);
  assert.equal(question.querySelectorAll("textarea")[0].value, "keep this answer");
});

test("command approvals expose only decisions offered by Codex", () => {
  const { app, elements } = loadApp();
  const sent = [];
  app.state.online = true;
  app.state.socket = { readyState: 1, send: (raw) => sent.push(JSON.parse(raw)) };
  app.state.current = { id: "thread" };
  const method = "item/commandExecution/requestApproval";
  app.onEvent({ id: "one-off", method, params: { threadId: "thread", availableDecisions: ["accept", "cancel"] } });
  app.onEvent({ id: "session", method, params: { threadId: "thread", availableDecisions: ["accept", "acceptForSession", "decline"] } });
  const buttons = app.state.approvalCards.get("one-off").querySelectorAll("button");
  assert.deepEqual(buttons.map((button) => button.textContent), ["允许一次", "取消当前任务"]);
  assert.equal(elements.get("approval-area").querySelectorAll("button").some((b) => b.textContent === "全部拒绝"), false);
  buttons[1].onclick();
  assert.deepEqual(sent.map(({ message }) => message.result), [{ decision: "cancel" }]);
});

test("Codex questions submit selected or custom answers, multiline text and secrets with retry", () => {
  for (const customAnswer of [false, true]) {
    const { app } = loadApp();
    const sent = [];
    app.state.online = true;
    app.state.socket = { readyState: 1, send: (raw) => sent.push(JSON.parse(raw)) };
    app.state.current = { id: "thread" };
    app.onEvent({ id: 0, method: "item/tool/requestUserInput", params: {
      threadId: "thread", turnId: "turn", isBlocking: false,
      questions: [
        { id: "choice", header: "方式", question: "选择实现方式？", options: [
          { label: "直接实现（推荐）", description: "修改并测试。" },
          { label: "先看方案", description: "先解释方案。" },
        ] },
        { id: "details", header: "要求", question: "补充要求？" },
        { id: "secret", header: "密钥", question: "输入测试值？", isSecret: true },
      ],
    } });
    const card = app.state.approvalCards.get(0);
    assert.equal(card.querySelectorAll("span").some((span) => span.textContent === "先解释方案。"), true);
    const form = card.querySelectorAll("form")[0];
    form.requestSubmit();
    assert.equal(sent.length, 0, "blank answers must not silently submit");
    const [choice, details] = card.querySelectorAll("textarea");
    const radios = card.querySelectorAll("input").filter((input) => input.type === "radio");
    assert.equal(radios[0].checked, true);
    if (customAnswer) {
      choice.value = "我自己的方案";
      choice.oninput();
      assert.equal(radios.some((radio) => radio.checked), false);
    } else {
      choice.value = "previous custom draft";
      radios[0].checked = false;
      radios[1].checked = true;
      radios[1].onchange();
      assert.equal(choice.value, "");
    }
    details.value = "保留中文\n以及第二行";
    const secret = card.querySelectorAll("input").find((input) => input.type === "password");
    assert.equal(secret.autocomplete, "off");
    secret.value = "test-only-value";
    assert.equal(sent.length, 0, "selecting an option requires an explicit submit");
    form.requestSubmit();
    form.requestSubmit();
    assert.equal(sent.length, 1, "an in-flight answer must not be sent twice");
    assert.deepEqual(sent[0].message, { id: 0, result: { answers: {
      choice: { answers: [customAnswer ? "我自己的方案" : "先看方案"] },
      details: { answers: ["保留中文\n以及第二行"] },
      secret: { answers: ["test-only-value"] },
    } } });
    assert.equal(card.querySelectorAll("button, input, textarea").every((control) => control.disabled), true);
    app.onEvent({ method: "codexrm/request/failed", params: { id: 0, message: "test retry" } });
    assert.equal(details.disabled, false);
    assert.equal(details.value, "保留中文\n以及第二行");
    form.requestSubmit();
    assert.equal(sent.length, 2);
    app.onEvent({ method: "codexrm/request/resolved", params: { id: 0 } });
    assert.equal(app.state.approvalCards.has(0), false);
  }
});

test("questions can be explicitly skipped without fabricating empty answers", () => {
  const { app } = loadApp();
  const sent = [];
  app.state.online = true;
  app.state.socket = { readyState: 1, send: (raw) => sent.push(JSON.parse(raw)) };
  app.onEvent({ id: "skip-question", method: "item/tool/requestUserInput", params: {
    questions: [{ id: "q", question: "可选问题？" }],
  } });
  app.state.approvalCards.get("skip-question").querySelectorAll("button").find((button) => button.textContent === "跳过").onclick();
  assert.deepEqual(sent[0].message, { id: "skip-question", result: { answers: {} } });
});

test("async questions submit the selected answer in the original thread and recognize it in history", async () => {
  const { app, context, elements } = loadApp();
  const { openAsyncQuestions, questionStatuses } = vm.runInContext("({ openAsyncQuestions, questionStatuses })", context);
  const item = {
    type: "agentMessage", id: "call_1", delivery: "async", text: "选择？\n- 第一项\n- 第二项",
    questions: [{ title: "选择？", options: ["第一项", "第二项"] }, { title: "补充要求？" }],
  };
  app.state.current = { id: "thread" };
  app.state.online = true;
  app.state.turns = [{ id: "turn", status: "completed", items: [item] }];
  elements.get("prompt").value = "未发送草稿";
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push({ method, params });
    return { turn: { id: "next" } };
  };
  assert.match(app.itemHTML(item), /data-answer-question="call_1"/);
  openAsyncQuestions(item);
  const fields = elements.get("async-question-fields");
  const form = fields.querySelectorAll("form")[0];
  await form.requestSubmit();
  assert.equal(calls.length, 0);
  const radios = fields.querySelectorAll("input");
  radios[0].checked = false;
  radios[1].checked = true;
  radios[1].onchange();
  fields.querySelectorAll("textarea")[1].value = "保留\n换行";
  await Promise.all([form.requestSubmit(), form.requestSubmit()]);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, "turn/start");
  assert.equal(calls[0].params.threadId, "thread");
  assert.equal(elements.get("prompt").value, "未发送草稿");
  const { input } = calls[0].params;
  assert.deepEqual(JSON.parse(input[0].text.split("\n")[1]), [
    { questionItemId: '["request_user_input_async","call_1",0]', question: "选择？", answer: "第二项" },
    { questionItemId: '["request_user_input_async","call_1",1]', question: "补充要求？", answer: "保留\n换行" },
  ]);
  const restored = loadApp();
  const restoredStatuses = vm.runInContext("questionStatuses", restored.context);
  assert.equal(restoredStatuses([item, { type: "userMessage", content: input }]).get(item.id), "已回答");
  assert.equal(restored.app.userContent(input).text, "选择？\n第二项\n\n补充要求？\n保留\n换行");
  assert.equal(questionStatuses([item]).get(item.id), "已回答");
});

test("nonblocking questions remain answerable after completion until resolved or interrupted", () => {
  const { app } = loadApp();
  app.state.current = { id: "thread" };
  for (const [id, isBlocking] of [["async", false], ["blocking", true], ["legacy", undefined]])
    app.onEvent({ id, method: "item/tool/requestUserInput", params: {
      threadId: "thread", turnId: "turn", isBlocking, questions: [{ id: "q", question: "继续？" }],
    } });
  const card = app.state.approvalCards.get("async");
  const field = card.querySelectorAll("textarea")[0];
  field.value = "keep this draft";
  app.onEvent({ method: "turn/completed", params: { threadId: "thread", turn: { id: "turn", status: "completed", items: [] } } });
  assert.deepEqual([...app.state.requests.keys()], ["async"]);
  assert.equal(app.state.approvalCards.get("async"), card);
  assert.equal(field.value, "keep this draft");
  app.onEvent({ method: "serverRequest/resolved", params: { threadId: "thread", requestId: "async" } });
  assert.equal(app.state.requests.size, 0);
  for (const status of ["interrupted", "failed"]) {
    app.onEvent({ id: status, method: "item/tool/requestUserInput", params: {
      threadId: "thread", turnId: status, isBlocking: false, questions: [{ id: "q", question: "继续？" }],
    } });
    app.onEvent({ method: "turn/completed", params: { threadId: "thread", turn: { id: status, status, items: [] } } });
    assert.equal(app.state.requests.size, 0);
  }
});

test("default turn permissions grant full access", () => {
  const { app } = loadApp();
  assert.equal(app.sandboxPolicy().type, "dangerFullAccess");
  app.state.settings.sandbox = "read-only";
  assert.equal(app.sandboxPolicy().networkAccess, false);
});

test("drafts survive workspace switches and reloads without crossing threads", async () => {
  const storage = new Map();
  const { app, elements } = loadApp(storage);
  app.state.selected = "device";
  app.state.info = { os: "windows", cwd: "C:/A" };
  app.state.workspaces = [{ name: "A", path: "C:/A" }, { name: "B", path: "C:/B" }];
  const prompt = elements.get("prompt");

  prompt.value = "workspace A draft";
  app.resizePrompt();
  app.state.current = { id: "thread-one", cwd: "C:/A" };
  prompt.value = "thread draft";
  app.resizePrompt();
  app.newChat();
  assert.equal(prompt.value, "workspace A draft");

  await app.selectWorkspace("C:/B");
  assert.equal(app.state.workspaceViews.device.selected, "C:/B");
  assert.equal(prompt.value, "");
  prompt.value = "workspace B draft";
  app.resizePrompt();
  await app.selectWorkspace("C:/A");
  assert.equal(prompt.value, "workspace A draft");

  app.state.current = { id: "thread-one", cwd: "C:/A" };
  app.restoreDraft();
  assert.equal(prompt.value, "thread draft");
  const reloaded = loadApp(storage);
  reloaded.app.state.selected = "device";
  reloaded.app.state.info = { os: "windows", cwd: "C:/A" };
  reloaded.app.state.current = { id: "thread-one", cwd: "C:/A" };
  reloaded.app.restoreDraft();
  assert.equal(reloaded.elements.get("prompt").value, "thread draft");

  reloaded.elements.get("prompt").value = "";
  reloaded.app.resizePrompt();
  assert.equal(JSON.parse(storage.get("codexrm.drafts.v1"))["device:thread:thread-one"], undefined);
});

test("Windows offline drafts keep one workspace key and migrate legacy raw paths", () => {
  const rawPath = String.raw`D:\Work\Proj`;
  const canonicalKey = "device:workspace:d:/work/proj";
  const legacyKey = `device:workspace:${rawPath}`;
  const storage = new Map();
  const { app, elements } = loadApp(storage);
  Object.assign(app.state, {
    selected: "device",
    devices: [{ token: "token", agent: { agentId: "device", os: "windows" } }],
    info: null,
    workspaceViews: { device: { selected: rawPath } },
  });
  elements.get("prompt").value = "offline draft";
  app.resizePrompt();
  assert.deepEqual(Object.keys(JSON.parse(storage.get("codexrm.drafts.v1"))), [canonicalKey]);
  app.state.info = { os: "windows", cwd: rawPath };
  app.restoreDraft();
  assert.equal(elements.get("prompt").value, "offline draft");
  app.resizePrompt();
  assert.deepEqual(Object.keys(JSON.parse(storage.get("codexrm.drafts.v1"))), [canonicalKey]);

  const legacyStorage = new Map([["codexrm.drafts.v1", JSON.stringify({ [legacyKey]: "legacy offline draft" })]]);
  const migrated = loadApp(legacyStorage);
  Object.assign(migrated.app.state, {
    selected: "device",
    devices: [{ token: "token", agent: { agentId: "device", os: "windows" } }],
    info: null,
    workspaceViews: { device: { selected: rawPath } },
  });
  migrated.app.restoreDraft();
  assert.equal(migrated.elements.get("prompt").value, "legacy offline draft");
  migrated.app.state.info = { os: "windows", cwd: rawPath };
  migrated.app.restoreDraft();
  assert.equal(migrated.elements.get("prompt").value, "legacy offline draft");
  const migratedDrafts = JSON.parse(legacyStorage.get("codexrm.drafts.v1"));
  assert.equal(migratedDrafts[canonicalKey], "legacy offline draft");
  assert.equal(migratedDrafts[legacyKey], undefined);

  const linux = loadApp(new Map());
  Object.assign(linux.app.state, {
    selected: "device",
    devices: [{ token: "token", agent: { agentId: "device", os: "linux" } }],
    info: null,
    workspaceViews: { device: { selected: "/Work/Proj" } },
  });
  linux.elements.get("prompt").value = "case sensitive";
  linux.app.resizePrompt();
  const linuxDrafts = JSON.parse(linux.context.localStorage.getItem("codexrm.drafts.v1"));
  assert.equal(linuxDrafts["device:workspace:/Work/Proj"], "case sensitive");
  assert.equal(linuxDrafts["device:workspace:/work/proj"], undefined);
});

test("failed sends restore drafts and successful sends clear them", async () => {
  const storage = new Map();
  const { app, context, elements } = loadApp(storage);
  app.state.selected = "device";
  app.state.devices = [{ token: "token", agent: { agentId: "device" } }];
  app.state.online = true;
  app.state.loaded = true;
  app.state.current = { id: "thread-one", cwd: "/project" };
  const prompt = elements.get("prompt");
  prompt.value = "keep on failure";
  app.resizePrompt();

  context.rpc = async () => { throw new Error("offline"); };
  await app.submit();
  assert.equal(prompt.value, "keep on failure");
  assert.equal(JSON.parse(storage.get("codexrm.drafts.v1"))["device:thread:thread-one"], "keep on failure");

  context.rpc = async () => ({ turn: { id: "turn-one", status: "inProgress", items: [] } });
  await app.submit();
  assert.equal(prompt.value, "");
  assert.equal(JSON.parse(storage.get("codexrm.drafts.v1"))["device:thread:thread-one"], undefined);
});

test("an uncertain send keeps the outbox record and never restores an ambiguous draft", async () => {
  const storage = new Map();
  const { app, context, elements } = loadApp(storage);
  app.state.selected = "device";
  app.state.devices = [{ token: "token", agent: { agentId: "device" } }];
  app.state.online = true;
  app.state.loaded = true;
  app.state.current = { id: "thread-one", cwd: "/project" };
  const prompt = elements.get("prompt");
  prompt.value = "maybe delivered";
  app.resizePrompt();

  context.rpc = async () => {
    const error = new Error("请求超时，请检查本地 Codex 是否正常运行");
    error.uncertain = true;
    throw error;
  };
  await app.submit();
  assert.equal(JSON.parse(storage.get("codexrm.outbox.v1")).length, 1, "an unknown outcome must keep the pending record");
  assert.equal(prompt.value, "", "ambiguous text must not be restored into the composer");
  assert.equal(elements.get("connection-notice").hidden, false);
  assert.match(elements.get("connection-notice-text").textContent, /发送状态未确认/);
});

test("disconnect during thread/start keeps the unconfirmed outbox and never restores the original", async () => {
  const { app, elements, sockets } = connectionApp();
  const socket = sockets[0];
  socket.open();
  socket.receive({ type: "welcome", status: "connected" });
  Object.assign(app.state, { online: true, loaded: true, info: { cwd: "/project" }, current: null });
  const prompt = elements.get("prompt");
  prompt.value = "possibly created";
  app.resizePrompt();
  const sending = app.submit();
  const request = socket.sent.find((envelope) => envelope.message?.method === "thread/start");
  assert.ok(request, "thread/start must still be in flight");
  prompt.value = "newer draft";
  app.resizePrompt();
  app.disconnectSocket();
  await sending;
  assert.equal(app.state.outbox.length, 1);
  assert.equal(app.state.outbox[0].text, "possibly created");
  assert.equal(app.state.outbox[0].threadId, null);
  assert.equal(prompt.value, "newer draft");
  assert.doesNotMatch(prompt.value, /possibly created/);
  assert.equal(elements.get("connection-notice").hidden, false);
  assert.match(elements.get("connection-notice-text").textContent, /发送状态未确认.*不会自动重发/);
});

test("a late thread/start result after disconnect only binds the outbox", async () => {
  const { app, context, elements } = newThreadApp();
  const started = deferred();
  const calls = [];
  context.rpc = (method) => { calls.push(method); return started.promise; };
  elements.get("prompt").value = "possibly created";
  app.resizePrompt();
  const sending = app.submit();
  elements.get("prompt").value = "newer draft";
  app.resizePrompt();
  app.disconnectSocket();
  started.resolve({ thread: { id: "created", cwd: "/project", turns: [] } });
  await sending;
  assert.deepEqual(calls, ["thread/start"], "a late result must not start the first turn");
  assert.equal(app.state.outbox.length, 1);
  assert.equal(app.state.outbox[0].threadId, "created");
  assert.equal(app.state.outbox[0].draftKey, "device:thread:created");
  assert.equal(elements.get("prompt").value, "newer draft");
  assert.equal(app.state.drafts["device:workspace:/project"], "newer draft");
});

test("the Agent's unknown-outcome response preserves the outbox while a rejection restores the draft", async () => {
  for (const code of [-32098, -32602]) {
    const { app, elements, sockets } = connectionApp();
    const socket = sockets[0];
    socket.open();
    socket.receive({ type: "welcome", status: "connected" });
    app.state.current = { id: "thread", cwd: "/project" };
    const prompt = elements.get("prompt");
    prompt.value = "original message";
    app.resizePrompt();
    const submitted = app.submit();
    const request = socket.sent.findLast((envelope) => envelope.message?.method === "turn/start");
    assert.ok(request);
    socket.receive({ type: "server_message", message: { id: request.message.id, error: { code, message: "upstream error" } } });
    await submitted;
    assert.equal(app.state.outbox.length, code === -32098 ? 1 : 0);
    assert.equal(prompt.value, code === -32098 ? "" : "original message");
  }
});

test("outbox persists complete send context until explicit RPC success and preserves newer edits", async () => {
  const storage = new Map();
  const { app, context, elements } = runningApp(storage);
  app.state.turns = [];
  app.state.info.attachments = { maxSize: 20 * 1024 * 1024 };
  const file = { ...readyAttachment(), file: new File(["secret"], "报告.txt") };
  app.state.attachmentDrafts["device:thread:thread"] = [file];
  elements.get("prompt").value = "message";
  const turn = deferred();
  context.rpc = () => turn.promise;
  const sending = app.submit();
  const notice = elements.get("connection-notice");
  assert.equal(notice.hidden, true, "waiting for the send response does not show a connection notice");
  const stored = JSON.parse(storage.get("codexrm.outbox.v1"));
  assert.equal(stored.length, 1);
  assert.ok(stored[0].id);
  assert.ok(stored[0].createdAt);
  assert.equal(stored[0].agentId, "device");
  assert.equal(stored[0].threadId, "thread");
  assert.equal(stored[0].cwd, "/project");
  assert.equal(stored[0].text, "message");
  assert.equal(stored[0].files[0].path, file.path);
  assert.equal(stored[0].files[0].file, undefined);
  elements.get("prompt").value = "new edit";
  app.resizePrompt();
  turn.resolve({ turn: { id: "turn", status: "inProgress", items: [] } });
  await sending;
  assert.deepEqual(JSON.parse(storage.get("codexrm.outbox.v1")), []);
  assert.equal(elements.get("prompt").value, "new edit");
  assert.equal(notice.hidden, true, "waiting for the AI reply does not show a connection notice");
});

test("an interrupted first turn reloads bound to its new thread without resending", async () => {
  const storage = new Map();
  const { app, context, elements } = newThreadApp(storage);
  const started = deferred();
  const turn = deferred();
  context.rpc = (method) => method === "thread/start" ? started.promise : turn.promise;
  elements.get("prompt").value = "possibly sent";
  const sending = app.submit();
  started.resolve({ thread: { id: "created", cwd: "/project", turns: [] } });
  await flush();
  const entry = JSON.parse(storage.get("codexrm.outbox.v1"))[0];
  assert.equal(entry.threadId, "created");
  assert.equal(entry.draftKey, "device:thread:created");

  const reloaded = loadApp(storage);
  Object.assign(reloaded.app.state, {
    selected: "device", devices: [{ token: "token", agent: { agentId: "device" } }],
    online: true, loaded: true, current: { id: "created", cwd: "/project" }, info: { cwd: "/project" },
  });
  reloaded.context.rpc = async () => { assert.fail("recovery must not resend automatically"); };
  reloaded.app.renderPersistentNotice();
  const notice = reloaded.elements.get("connection-notice");
  assert.equal(notice.hidden, false);
  assert.match(reloaded.elements.get("connection-notice-text").textContent, /发送状态未确认.*不会自动重发/);
  const buttons = notice.querySelectorAll("button");
  assert.deepEqual(buttons.map((button) => button.textContent), ["同步会话", "确认已发送", "保留为新草稿"]);
  let synced;
  reloaded.context.openThread = async (id) => { synced = id; };
  await buttons[0].onclick();
  assert.equal(synced, "created");
  assert.equal(JSON.parse(storage.get("codexrm.outbox.v1")).length, 1, "sync alone does not assume failure");
  reloaded.elements.get("prompt").value = "new edit";
  buttons[2].onclick();
  assert.equal(reloaded.elements.get("prompt").value, "possibly sent\n\nnew edit");
  assert.deepEqual(JSON.parse(storage.get("codexrm.outbox.v1")), []);
  assert.equal(notice.hidden, true, "clearing the outbox dismisses its notice");
  void sending;
});

test("outbox entries persist only attachment metadata", () => {
  const { app } = loadApp();
  const entry = app.makeOutboxEntry({
    id: "id", createdAt: "now", agentId: "agent", threadId: "thread", cwd: "/cwd",
    draftKey: "agent:thread:thread", text: "text",
    files: [{ id: "file", name: "a.txt", path: "/a", size: 1, mimeType: "text/plain", file: "bytes", uploading: true }],
  });
  assert.deepEqual(JSON.parse(JSON.stringify(entry.files)), [{ id: "file", name: "a.txt", path: "/a", size: 1, mimeType: "text/plain" }]);
});

test("turn completion clears only that thread's requests, including background threads", () => {
  const { app } = loadApp();
  app.state.current = { id: "foreground" };
  for (const threadId of ["foreground", "background"])
    app.onEvent({ id: threadId, method: "item/fileChange/requestApproval", params: { threadId, turnId: "same-turn" } });
  app.onEvent({ method: "turn/completed", params: { threadId: "foreground", turn: { id: "same-turn", status: "completed" } } });
  assert.equal(app.state.requests.has("foreground"), false);
  assert.equal(app.state.requests.has("background"), true);
  app.onEvent({ method: "turn/completed", params: { threadId: "background", turn: { id: "same-turn", status: "completed" } } });
  assert.equal(app.state.requests.size, 0);
});

function runningApp(storage) {
  const loaded = loadApp(storage);
  Object.assign(loaded.app.state, {
    selected: "device", devices: [{ token: "token", agent: { agentId: "device" } }],
    online: true, loaded: true, info: { messageQueue: true },
    current: { id: "thread", cwd: "/project" },
    turns: [{ id: "active", status: "inProgress", items: [] }],
  });
  return loaded;
}

const readyAttachment = (overrides = {}) => ({
  id: "12345678-1234-4234-9234-123456789abc", name: "报告.txt", path: "/agent/attachments/file-report.txt",
  size: 3, mimeType: "text/plain", ...overrides,
});

test("image paste reaches the composer from the editor and elsewhere on the page exactly once", async () => {
  for (const source of ["prompt", "body"]) {
    const { app, context, elements, document, documentListeners } = runningApp();
    app.state.info.attachments = { maxSize: 20 * 1024 * 1024 };
    const image = new File(["png"], "clipboard.png", { type: "image/png" });
    let uploads = 0;
    context.rpc = async (method) => {
      if (method.endsWith("begin")) { uploads++; return { id: "image" }; }
      if (method.endsWith("chunk")) return { offset: 3 };
      return readyAttachment({ name: image.name, mimeType: image.type });
    };
    const event = {
      target: source === "prompt" ? elements.get("prompt") : document.body,
      clipboardData: { items: [{ kind: "string" }, { kind: "file", getAsFile: () => image }], files: [image] },
      preventDefault() { this.defaultPrevented = true; },
    };
    await documentListeners.get("paste")(event);
    assert.equal(event.defaultPrevented, true);
    assert.equal(uploads, 1);
    assert.equal(app.currentAttachments()[0].mimeType, "image/png");
    await documentListeners.get("paste")(event);
    assert.equal(uploads, 1);
  }
});

test("clipboard file lists work without items and plain text keeps native paste", async () => {
  const { app, context, document, documentListeners } = runningApp();
  app.state.info.attachments = { maxSize: 20 * 1024 * 1024 };
  context.rpc = async (method) => method.endsWith("begin") ? { id: "file" } : method.endsWith("chunk") ? { offset: 3 } : readyAttachment();
  const event = {
    target: document.body, clipboardData: { files: [new File(["abc"], "file.txt")] },
    preventDefault() { this.defaultPrevented = true; },
  };
  await documentListeners.get("paste")(event);
  assert.equal(event.defaultPrevented, true);
  assert.equal(app.currentAttachments().length, 1);
  event.defaultPrevented = false;
  event.clipboardData = { items: [{ kind: "string" }], files: [] };
  await documentListeners.get("paste")(event);
  assert.equal(event.defaultPrevented, false);
  assert.equal(app.currentAttachments().length, 1);
});

test("paste respects other editors, shadow editors, modal dialogs and blocked composer states", async () => {
  for (const blocked of ["offline", "unloaded", "loading", "readOnly", "sending", "unsupported", "editor", "shadow", "dialog", "hidden", "menu"]) {
    const { app, context, elements, document, documentListeners } = runningApp();
    app.state.info.attachments = { maxSize: 20 * 1024 * 1024 };
    if (blocked === "offline") app.state.online = false;
    else if (blocked === "unloaded") app.state.loaded = false;
    else if (["loading", "readOnly", "sending"].includes(blocked)) app.state[blocked] = true;
    else if (blocked === "unsupported") delete app.state.info.attachments;
    else if (blocked === "dialog") document.querySelector = () => ({ contains: () => false });
    else if (blocked === "hidden") elements.get("composer").closest = () => ({});
    else if (blocked === "menu") elements.get("model-menu").hidden = false;
    context.rpc = async () => { assert.fail(`paste uploaded while blocked: ${blocked}`); };
    const editor = { closest: () => editor };
    const event = {
      target: blocked === "editor" ? editor : document.body,
      composedPath: () => blocked === "shadow" ? [editor, document.body] : [],
      clipboardData: { items: [{ kind: "file", getAsFile: () => new File(["abc"], "file.txt") }] },
      preventDefault() { assert.fail(`paste was consumed while blocked: ${blocked}`); },
    };
    await documentListeners.get("paste")(event);
    assert.equal(app.currentAttachments().length, 0, blocked);
  }
});

test("attachments upload in bounded chunks and persist only finalized metadata", async () => {
  const { app, context, elements } = runningApp();
  app.state.info.attachments = { maxSize: 20 * 1024 * 1024 };
  const data = new Uint8Array(262144 + 17).fill(65);
  const received = [];
  const file = readyAttachment({ name: "report.txt", size: data.length });
  context.rpc = async (method, params) => {
    if (method.endsWith("begin")) return { id: file.id, chunkSize: 262144 };
    if (method.endsWith("chunk")) {
      const bytes = Buffer.from(params.data, "base64");
      assert.ok(bytes.length <= 262144);
      assert.equal(params.offset, received.reduce((sum, b) => sum + b.length, 0));
      received.push(bytes);
      return { offset: params.offset + bytes.length };
    }
    assert.equal(method, "codexrm/attachment/finish");
    return file;
  };
  await app.addAttachments([new File([data], "report.txt", { type: "text/plain" })]);
  assert.deepEqual(Buffer.concat(received), Buffer.from(data));
  assert.equal(app.currentAttachments()[0].path, file.path);
  assert.equal(app.currentAttachments()[0].file, undefined);
  assert.equal(elements.get("queue-send").disabled, false);
  const storage = JSON.parse(vm.runInContext('localStorage.getItem("codexrm.attachments.v1")', context));
  assert.deepEqual(storage["device:thread:thread"], [file]);
  app.state.current = { id: "other" };
  app.restoreDraft();
  assert.equal(app.currentAttachments().length, 0);
  assert.equal(elements.get("attachments").hidden, true);
});

test("attachment-only messages work for new turns, queues and steering", async () => {
  for (const mode of ["auto", "queue", "steer"]) {
    const { app, context, elements } = runningApp();
    app.state.info.attachments = { maxSize: 20 * 1024 * 1024 };
    const file = readyAttachment({ name: "图片.png", mimeType: "image/png" });
    app.state.attachmentDrafts["device:thread:thread"] = [file];
    if (mode === "auto") app.state.turns = [];
    const calls = [];
    context.rpc = async (method, params) => {
      calls.push({ method, params });
      return method === "turn/start" ? { turn: { id: "new", status: "inProgress", items: [] } }
        : { threadId: "thread", entries: [{ id: "q", input: params.input }] };
    };
    app.resizePrompt();
    assert.equal(elements.get(mode === "auto" ? "send" : "queue-send").disabled, false);
    await app.submit(null, mode);
    assert.equal(calls[0].method, { auto: "turn/start", queue: "codexrm/queue/add", steer: "turn/steer" }[mode]);
    assert.equal(calls[0].params.input[1].type, "localImage");
    assert.equal(calls[0].params.input[1].path, file.path);
    assert.equal(app.currentAttachments().length, 0);
  }
});

test("a direct-only relay allows chat image upload and preview without enabling other files", async () => {
  const { app, context, elements } = runningApp();
  app.state.fileTransferDirectOnly = true;
  app.state.info.attachments = { maxSize: 20 * 1024 * 1024, relayImages: true };
  const file = readyAttachment({ name: "image.PNG", mimeType: "image/png", path: "/agent/photo.png" });
  const methods = [];
  context.rpc = async (method, params) => {
    methods.push(method);
    switch (method) {
      case "codexrm/chatImage/begin": return { id: file.id, chunkSize: 2 };
      case "codexrm/chatImage/chunk": return { offset: params.offset + Buffer.from(params.data, "base64").length };
      case "codexrm/chatImage/finish": return file;
      default: assert.fail(`Unexpected upload method: ${method}`);
    }
  };
  await app.addAttachments([new File(["abc"], "notes.txt", { type: "text/plain" }), new File(["abc"], file.name)]);
  assert.deepEqual(methods, ["codexrm/chatImage/begin", "codexrm/chatImage/chunk", "codexrm/chatImage/chunk", "codexrm/chatImage/finish"]);
  assert.equal(elements.get("attach-files").disabled, false);
  assert.match(elements.get("file-input").accept, /\.png/);
  assert.equal(app.currentAttachments().length, 1);
  const input = app.messageInput("look", app.currentAttachments());
  assert.equal(input[2].type, "localImage");
  assert.equal(input[2].path, file.path);

  app.state.attachmentCache.clear();
  context.rpc = async (method, params) => {
    assert.equal(method, "codexrm/chatImage/read");
    assert.equal(params.id, file.id);
    return { file, offset: 3, data: "YWJj" };
  };
  assert.equal(await (await app.readAttachment(file.id, true)).blob.text(), "abc");
  await assert.rejects(app.readAttachment("ordinary-file"), /P2P/);
  const readHistoryImage = vm.runInContext("readHistoryImage", context);
  await assert.rejects(readHistoryImage("/workspace/output.png", "item", "/workspace"), /不支持中继预览/);
});

test("reply images in sandbox artifacts use bounded relay reads without persistent caching", async () => {
  const { app, context } = runningApp();
  app.state.fileTransferDirectOnly = true;
  app.state.info.attachments = { relayHistoryImages: true };
  const image = "![pairing QR](sandbox:/mnt/data/gemini-agent-pair.png)";
  assert.match(app.itemHTML({id: "reply", type: "agentMessage", text: image}), /data-history-image="\/mnt\/data\/gemini-agent-pair\.png"/);
  const readHistoryImage = vm.runInContext("readHistoryImage", context);
  vm.runInContext(`
    historyImageDisk.get = () => { throw new Error("unexpected disk read"); };
    historyImageDisk.put = () => { throw new Error("unexpected disk write"); };
  `, context);
  const calls = [];
  context.rpc = async (method, params) => {
    assert.equal(method, "codexrm/chatImage/readHistory");
    assert.equal(params.path, "/mnt/data/gemini-agent-pair.png");
    assert.equal(params.threadId, "thread");
    assert.equal(params.cwd, undefined);
    calls.push(params.offset);
    const file = { mimeType: "image/png", size: 3, version: "qr1" };
    if (!params.offset) return { file, offset: 2, data: "YWI=" };
    assert.equal(params.version, "qr1");
    return { file, offset: 3, data: "Yw==" };
  };
  const read = itemId => readHistoryImage("/mnt/data/gemini-agent-pair.png", itemId, "/root");
  assert.equal(await (await read("reply")).blob.text(), "abc");
  assert.equal(await (await read("reply")).blob.text(), "abc");
  assert.equal(await (await read("next-qr")).blob.text(), "abc");
  assert.deepEqual(calls, [0, 2, 0, 2]);
});

test("streamed reply image waits until the completed item can authorize the path", () => {
  const { app, context, elements } = runningApp();
  app.state.fileTransferDirectOnly = true;
  const turnId = app.state.turns.at(-1).id;
  const text = "![pairing QR](sandbox:/mnt/data/pair.png)";
  const params = { threadId: "thread", turnId };
  app.onEvent({ method: "item/agentMessage/delta", params: { ...params, itemId: "reply", delta: text } });
  const reply = () => app.state.turns.at(-1).items.find(item => item.id === "reply");
  assert.match(app.itemHTML(reply()), /data-image-preview-pending/);
  const observed = [];
  const image = { closest: () => reply().imagePreviewPending ? {} : null };
  elements.get("messages").querySelectorAll = () => [image];
  context.IntersectionObserver = class {
    disconnect() {}
    observe(target) { observed.push(target); }
  };
  const hydrate = vm.runInContext("hydrateAttachmentImages", context);
  hydrate();
  assert.deepEqual(observed, []);
  app.onEvent({ method: "item/completed", params: { ...params, item: { id: "reply", type: "agentMessage", text } } });
  assert.doesNotMatch(app.itemHTML(reply()), /data-image-preview-pending/);
  hydrate();
  assert.deepEqual(observed, [image]);
});

test("failed attachment sends retain files alongside text typed during the request", async () => {
  for (const mode of ["auto", "queue", "steer"]) {
    const { app, context, elements } = runningApp();
    app.state.info.attachments = { maxSize: 20 * 1024 * 1024 };
    if (mode === "auto") app.state.turns = [];
    const file = readyAttachment();
    app.state.attachmentDrafts["device:thread:thread"] = [file];
    elements.get("prompt").value = "original";
    let reject;
    context.rpc = () => new Promise((_, fail) => { reject = fail; });
    const sending = app.submit(null, mode);
    assert.equal(app.currentAttachments().length, 0);
    elements.get("prompt").value = "new draft";
    reject(new Error("connection lost"));
    await sending;
    assert.equal(app.currentAttachments()[0].id, file.id);
    assert.equal(elements.get("prompt").value, "original\n\nnew draft");
  }
});

test("uploads in progress or in error block sending, and a removed upload aborts", async () => {
  const { app, context, elements } = runningApp();
  app.state.info.attachments = { maxSize: 20 * 1024 * 1024 };
  let finishChunk;
  const methods = [];
  context.rpc = async (method, params) => {
    methods.push(method);
    if (method.endsWith("begin")) return { id: "upload", chunkSize: 262144 };
    if (method.endsWith("chunk")) return new Promise((resolve) => { finishChunk = () => resolve({ offset: 3 }); });
    return {};
  };
  const uploading = app.addAttachments([new File(["abc"], "report.txt")]);
  await new Promise(setImmediate);
  assert.equal(elements.get("queue-send").disabled, true);
  await app.submit();
  assert.equal(methods.includes("codexrm/queue/add"), false);
  elements.get("attachments").children[0].children.at(-1).onclick();
  finishChunk();
  await uploading;
  assert.equal(app.currentAttachments().length, 0);
  assert.equal(methods.includes("codexrm/attachment/abort"), true);
  assert.equal(methods.includes("codexrm/attachment/finish"), false);
});

test("attachment rendering restores merged history and escapes filenames", () => {
  const { app } = runningApp();
  const file = readyAttachment({ name: '<img src=x onerror="alert(1)">.txt' });
  const content = app.messageInput("look", [file]);
  const merged = [{ type: "text", text: content.map((c) => c.text).join("\n") }];
  const view = app.userContent(merged);
  assert.equal(view.text, "look");
  assert.equal(view.files[0].name, file.name);
  const html = app.itemHTML({ type: "userMessage", content: merged });
  assert.ok(html.includes("&lt;img"));
  assert.equal(html.includes('<img src=x onerror="alert(1)">'), false);
  assert.equal(html.includes("/agent/attachments/file-report.txt"), false);
});

test("history images reuse disk bytes and stay scoped to the pairing and message", async () => {
  const stored = new Map();
  const creates = () => {
    const harness = newThreadApp();
    const { app, context } = harness;
    app.state.devices[0].clientId = "paired-client";
    const disk = vm.runInContext("historyImageDisk", context);
    disk.get = async (key) => stored.get(key);
    disk.put = async (key, _scope, blob, file) => { stored.set(key, { blob, file }); };
    return harness;
  };
  const before = creates();
  let calls = 0;
  before.context.rpc = async (method, params) => {
    assert.equal(method, "codexrm/attachment/read");
    calls++;
    return { file: { id: params.id, mimeType: "image/png", size: 1 }, offset: 1, data: "YQ==" };
  };
  const results = await Promise.all([before.app.readAttachment("image"), before.app.readAttachment("image")]);
  assert.equal(calls, 1);
  assert.equal(results[0].url, results[1].url);
  const after = creates();
  after.context.rpc = async () => { throw new Error("cache miss"); };
  assert.equal(await (await after.app.readAttachment("image")).blob.text(), "a");
  after.app.state.devices[0].clientId = "different-pairing";
  await assert.rejects(after.app.readAttachment("image"), /cache miss/);
});

test("the workspace control starts at drives, goes up to the computer and confirms the edited path", async () => {
  const { app, context, elements } = newThreadApp();
  const el = (id) => elements.get(id);
  app.state.info = { workspaces: true, directFiles: true, os: "windows", cwd: "C:\\old" };
  app.state.current = { id: "original", cwd: "C:\\old" };
  el("prompt").value = "draft in the old thread";
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push([method, params.path]);
    if (method === "codexrm/workspace/add") return { path: "E:\\项目", workspaces: [{ name: "项目", path: "E:\\项目" }] };
    assert.equal(method, "codexrm/fs/list");
    if (params.rootsOnly) {
      // Old agents include the requested directory even when only the drives are needed.
      return { path: "C:\\Home", roots: [{ name: "D:\\", path: "D:\\" }], directories: [{ name: "ignored" }] };
    }
    return { path: params.path, parent: "", directories: [{ name: "Other", path: "D:\\Other" }] };
  };
  app.renderWorkspacePath();
  await el("workspace-select").onclick();
  assert.equal(el("directory-path").value, "");
  assert.equal(el("directory-list").childElementCount, 1);
  assert.equal(el("directory-list").firstElementChild.title, "D:\\");
  assert.equal(el("select-directory").disabled, true);
  assert.equal(el("directory-hidden-row").hidden, true);
  await el("directory-list").firstElementChild.onclick();
  assert.equal(el("directory-path").value, "D:\\");
  assert.equal(el("select-directory").disabled, false);
  assert.equal(el("directory-up").hidden, false);
  await el("directory-up").onclick();
  assert.equal(el("directory-path").value, "");
  assert.equal(el("directory-up").hidden, true);
  await el("directory-list").firstElementChild.onclick();
  el("directory-path").value = "E:/项目/.";
  el("directory-path").oninput();
  assert.equal(el("directory-list").hidden, true);
  assert.equal(el("directory-up").hidden, true);
  await el("select-directory").onclick();
  assert.deepEqual(calls.map(([, path]) => path), ["~", "D:\\", "~", "D:\\", "E:/项目/."]);
  assert.equal(el("workspace-label").textContent, "E:\\项目");
  assert.equal(el("workspace-dialog").open, false);
  assert.equal(app.state.current, null);
  assert.equal(app.state.drafts["device:thread:original"], "draft in the old thread");
  let started;
  context.rpc = async (method, params) => {
    if (method === "thread/start") {
      started = params.cwd;
      return { thread: { id: "new", cwd: started } };
    }
    return { turn: { id: "first", status: "inProgress", items: [] } };
  };
  el("prompt").value = "start in the new folder";
  await app.submit();
  assert.equal(started, "E:\\项目");
});

test("Unix starts at / and a pending listing cannot overwrite a typed path", async () => {
  const { app, context, elements } = newThreadApp();
  app.state.info = { workspaces: true, directFiles: true, os: "linux", cwd: "/missing" };
  const pending = deferred();
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push([method, params.path]);
    if (params.path === "/") return { path: "/", directories: [{ name: "var", path: "/var" }] };
    return pending.promise;
  };
  await elements.get("add-workspace").onclick();
  const path = elements.get("directory-path");
  assert.equal(path.value, "/");
  assert.equal(elements.get("directory-up").hidden, true);
  assert.equal(elements.get("select-directory").disabled, false);
  const request = elements.get("directory-list").firstElementChild.onclick();
  path.value = "/srv/custom";
  path.oninput();
  pending.resolve({ path: "/var", directories: [] });
  await request;
  assert.deepEqual(calls, [["codexrm/fs/list", "/"], ["codexrm/fs/list", "/var"]]);
  assert.equal(path.value, "/srv/custom");
  assert.equal(elements.get("select-directory").disabled, false);
  assert.equal(elements.get("directory-list")["aria-busy"], "false");
});

test("root and home stay usable after a failed listing and after manual edits", async () => {
  const { app, context, elements } = newThreadApp();
  const el = (id) => elements.get(id);
  app.state.info = { workspaces: true, directFiles: true, os: "Windows", cwd: "C:\\project" };
  const calls = [];
  context.rpc = async (method, params) => {
    assert.equal(method, "codexrm/fs/list");
    calls.push([params.path, !!params.rootsOnly, params.showHidden]);
    if (calls.length === 1) throw new Error("目录不可用");
    const home = "D:\\Home";
    if (params.rootsOnly) return { roots: [{ name: "D:\\", path: "D:\\" }], home };
    return { path: home, home, parent: "D:\\", directories: [] };
  };
  await el("workspace-select").onclick();
  assert.equal(el("directory-error").textContent, "目录不可用");
  assert.equal(el("select-directory").disabled, true);
  assert.equal(el("directory-root").textContent, "此电脑");
  await el("directory-home").onclick();
  assert.equal(el("directory-path").value, "D:\\Home");
  assert.equal(el("directory-hidden-row").hidden, false);
  el("directory-hidden").checked = true;
  await el("directory-hidden").onchange();
  el("directory-path").value = "";
  el("directory-path").oninput();
  assert.equal(el("select-directory").disabled, true);
  await el("directory-path-form").requestSubmit();
  assert.equal(el("directory-list").firstElementChild.title, "D:\\");
  assert.deepEqual(calls, [["~", true, false], ["~", false, false], ["D:\\Home", false, true], ["~", true, true]]);
});

test("a recent directory can still be selected without adding it again", async () => {
  const { app, context, elements } = newThreadApp();
  app.state.workspaces = [{ path: "/saved", name: "saved" }];
  app.state.info = { workspaces: true, directFiles: false, cwd: "/old" };
  const calls = [];
  context.rpc = async (method) => { calls.push(method); };
  await elements.get("workspace-select").onclick();
  const recent = elements.get("recent-directories");
  assert.equal(recent.hidden, false);
  assert.ok(recent.options.some((option) => option.value === "/saved"));
  recent.value = "/saved";
  await recent.onchange();
  assert.deepEqual(calls, []);
  assert.equal(elements.get("workspace-label").textContent, "/saved");
});

test("a restricted computer accepts a known workspace path without browsing its directory", async () => {
  const { app, context, elements } = newThreadApp();
  app.state.info = { workspaces: true, directFiles: false, cwd: "/root" };
  app.state.online = true;
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push([method, params?.path]);
    if (method === "codexrm/workspace/add") throw new Error("fixture stopped after verifying add");
    throw new Error(`unexpected ${method}`);
  };
  elements.get("add-workspace").onclick();
  assert.equal(elements.get("workspace-dialog").open, true);
  assert.equal(elements.get("browse-directory").hidden, true);
  assert.deepEqual(calls, []);
  const path = elements.get("directory-path");
  assert.equal(path.value, "");
  assert.equal(elements.get("select-directory").disabled, true);
  path.value = "/project";
  path.oninput();
  assert.equal(elements.get("select-directory").disabled, false);
  await elements.get("select-directory").onclick();
  assert.deepEqual(calls, [["codexrm/workspace/add", "/project"]]);
});

test("local history previews resolve the path and keep separate message cache identities", async () => {
  const { app, context } = newThreadApp();
  const html = app.itemHTML({ id: "old", type: "agentMessage", text: "![图](file:///E:/a%20b.png)" });
  assert.match(html, /data-history-image="E:\/a b\.png" data-image-item="old"/);
  assert.doesNotMatch(app.itemHTML({ id: "old", type: "agentMessage", text: "![图](javascript:alert(1))" }), /<img/);
  const readHistoryImage = vm.runInContext("readHistoryImage", context);
  let calls = 0;
  context.rpc = async (method, params) => {
    assert.equal(method, "codexrm/image/read");
    assert.equal(params.path, "E:/a b.png");
    assert.equal(params.threadId, "thread-a");
    calls++;
    return { file: { mimeType: "image/png", size: 1, version: "v1" }, offset: 1, data: "YQ==" };
  };
  await readHistoryImage("E:/a b.png", "old", "/project", "thread-a");
  await readHistoryImage("E:/a b.png", "old", "/project", "thread-a");
  assert.equal(calls, 1);
  await readHistoryImage("E:/a b.png", "new", "/project", "thread-a");
  assert.equal(calls, 2);
});

test("attachment drafts survive reload without storing file bytes", async () => {
  const storage = new Map();
  const loaded = loadApp(storage);
  const { app, context } = loaded;
  Object.assign(app.state, {
    selected: "device", online: true, loaded: true, current: { id: "thread" },
    info: { attachments: { maxSize: 20 * 1024 * 1024 } },
  });
  context.rpc = async (method) => method.endsWith("begin") ? { id: "ready" } : method.endsWith("chunk") ? { offset: 3 } : readyAttachment();
  await app.addAttachments([new File(["abc"], "report.txt")]);
  const reloaded = loadApp(storage);
  reloaded.app.state.selected = "device";
  reloaded.app.state.current = { id: "thread" };
  reloaded.app.restoreDraft();
  assert.equal(reloaded.app.currentAttachments()[0].name, "报告.txt");
  assert.equal(reloaded.app.currentAttachments()[0].file, undefined);
  assert.equal(reloaded.elements.get("attachments").hidden, false);
});

test("Enter queues during a running turn; Ctrl and Command Enter steer that exact turn", async () => {
  const { app, context, elements } = runningApp();
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push({ method, params });
    if (method === "turn/steer") return { turnId: "active" };
    return { threadId: "thread", version: calls.length, entries: [{ id: "queued", input: params.input }] };
  };
  const prompt = elements.get("prompt");
  prompt.value = "do this after";
  app.resizePrompt();
  assert.equal(elements.get("queue-send").disabled, false);
  assert.equal(elements.get("send").hidden, true);
  assert.equal(elements.get("stop").hidden, false);
  await prompt.onkeydown({ key: "Enter", preventDefault() {} });
  assert.equal(calls[0].method, "codexrm/queue/add");
  assert.equal(calls[0].params.input[0].text, "do this after");
  assert.equal(app.state.turns.length, 1);
  assert.equal(prompt.value, "");
  assert.equal(elements.get("message-queue").hidden, false);
  for (const modifier of ["ctrlKey", "metaKey"]) {
    prompt.value = modifier;
    await prompt.onkeydown({ key: "Enter", [modifier]: true, preventDefault() {} });
    assert.equal(calls.at(-1).method, "turn/steer");
    assert.equal(calls.at(-1).params.expectedTurnId, "active");
    assert.equal(calls.at(-1).params.threadId, "thread");
    assert.equal(calls.at(-1).params.model, undefined);
  }
  assert.equal(app.state.turns.length, 1);
  assert.equal(calls.some((c) => c.method === "turn/interrupt"), false);
});

test("steering echoes replace only the matching optimistic message", async () => {
  const { app, context, elements } = runningApp();
  context.rpc = async () => ({ turnId: "active" });
  for (const text of ["first", "second"]) {
    elements.get("prompt").value = text;
    await app.submit(null, "steer");
  }
  const item = { id: "real-first", type: "userMessage", content: [{ type: "text", text: "first", text_elements: [] }] };
  for (const method of ["item/started", "item/completed"])
    app.onEvent({ method, params: { threadId: "thread", turnId: "active", item } });
  assert.equal(app.state.turns[0].items.length, 2);
  assert.equal(app.state.turns[0].items[0].id, "real-first");
  assert.equal(app.state.turns[0].items[1].content[0].text, "second");
});

test("failed queue and steer requests retain the message and any draft typed in flight", async () => {
  for (const mode of ["queue", "steer"]) {
    const { app, context, elements } = runningApp();
    let reject;
    context.rpc = () => new Promise((resolve, fail) => { reject = fail; });
    const prompt = elements.get("prompt");
    prompt.value = "keep failed message";
    const sending = app.submit(null, mode);
    prompt.value = "new draft";
    app.resizePrompt();
    reject(new Error("turn changed or offline"));
    await sending;
    assert.equal(prompt.value, "keep failed message\n\nnew draft");
    assert.equal(app.state.turns[0].items.length, 0);
    assert.equal(app.state.sending, false);
  }
});

test("queue snapshots ignore stale versions and stay scoped to their thread", async () => {
  const { app, context, elements } = runningApp();
  const snapshot = { threadId: "thread", version: 4, entries: [{ id: "a", input: [{ type: "text", text: "waiting" }] }], paused: true };
  app.acceptMessageQueue(snapshot);
  app.acceptMessageQueue({ ...snapshot, version: 3, entries: [] });
  app.onEvent({ method: "codexrm/queue/updated", params: { threadId: "other", version: 20, entries: [] } });
  assert.equal(app.state.messageQueues.get("thread").entries.length, 1);
  assert.equal(elements.get("message-queue").hidden, false);
  assert.equal(elements.get("message-queue").querySelectorAll("button")[0].textContent, "继续排队");
  app.state.turns[0].status = "completed";
  context.rpc = async (method, params) => {
    assert.equal(method, "codexrm/queue/add");
    return { ...snapshot, version: 5, entries: [...snapshot.entries, { id: "b", input: params.input }] };
  };
  elements.get("prompt").value = "after paused messages";
  await app.submit();
  assert.equal(app.state.messageQueues.get("thread").entries.length, 2);
});

test("stop is explicit; composing, read-only, offline and empty messages do not dispatch", async () => {
  const { app, context, elements } = runningApp();
  const calls = [];
  context.rpc = async (method) => { calls.push(method); return {}; };
  const prompt = elements.get("prompt");
  await prompt.onkeydown({ key: "Enter", preventDefault() {} });
  prompt.value = "message";
  await prompt.onkeydown({ key: "Enter", isComposing: true });
  await prompt.onkeydown({ key: "Enter", shiftKey: true });
  app.state.readOnly = true;
  await app.submit(null, "steer");
  app.state.readOnly = false;
  app.state.online = false;
  await app.submit(null, "queue");
  assert.deepEqual(calls, []);
  app.state.online = true;
  await app.stopTurn();
  assert.deepEqual(calls, ["turn/interrupt"]);
  assert.equal(prompt.value, "message");
});

test("thread/start success preserves text typed while waiting and scopes it to the new thread", async () => {
  const storage = new Map();
  const { app, context, elements } = newThreadApp(storage);
  const started = deferred();
  const turn = deferred();
  context.rpc = (method) => method === "thread/start" ? started.promise : turn.promise;
  elements.get("prompt").value = "original message";
  app.resizePrompt();
  const sending = app.submit();
  assert.equal(elements.get("prompt").value, "");
  elements.get("prompt").value = "new draft";
  app.resizePrompt();
  started.resolve({ thread: { id: "created", cwd: "/project", turns: [] } });
  await flush();
  assert.equal(app.state.current.id, "created");
  assert.equal(elements.get("prompt").value, "new draft");
  const drafts = JSON.parse(storage.get("codexrm.drafts.v1"));
  assert.equal(drafts["device:workspace:/project"], undefined);
  assert.equal(drafts["device:thread:created"], "new draft");
  turn.resolve({ turn: { id: "turn", status: "inProgress", items: [] } });
  await sending;
  assert.equal(elements.get("prompt").value, "new draft");
  assert.equal(app.state.sending, false);
});

test("thread/start and first-turn failures restore both the original and newer draft", async () => {
  for (const failure of ["thread/start", "turn/start"]) {
    const storage = new Map();
    const { app, context, elements } = newThreadApp(storage);
    context.rpc = async (method) => {
      if (method === failure) throw new Error("request failed");
      if (method === "thread/start") return { thread: { id: "created", cwd: "/project", turns: [] } };
      return {};
    };
    elements.get("prompt").value = "original message";
    app.resizePrompt();
    const sending = app.submit();
    elements.get("prompt").value = "new draft";
    app.resizePrompt();
    await sending;
    const key = failure === "thread/start" ? "device:workspace:/project" : "device:thread:created";
    assert.equal(elements.get("prompt").value, "original message\n\nnew draft", failure);
    assert.equal(JSON.parse(storage.get("codexrm.drafts.v1"))[key], "original message\n\nnew draft", failure);
    assert.equal(app.state.sending, false, failure);
  }
});

test("opening another thread preserves the pending creation and ignores its late result", async () => {
  const { app, context, elements } = newThreadApp();
  const started = deferred();
  const calls = [];
  context.rpc = async (method) => {
    calls.push(method);
    if (method === "thread/start") return started.promise;
    if (method === "thread/resume") return { thread: { id: "other", cwd: "/project", turns: [] } };
    throw new Error(`unexpected ${method}`);
  };
  elements.get("prompt").value = "original message";
  app.resizePrompt();
  const sending = app.submit();
  elements.get("prompt").value = "new draft";
  app.resizePrompt();
  await app.openThread("other");
  assert.equal(app.state.current.id, "other");
  assert.equal(app.state.sending, false);
  started.resolve({ thread: { id: "created", cwd: "/project", turns: [] } });
  await sending;
  assert.equal(app.state.current.id, "other");
  assert.equal(calls.includes("turn/start"), false);
  assert.equal(app.state.outbox.length, 1);
  assert.equal(app.state.outbox[0].threadId, "created");
  assert.equal(app.state.drafts["device:workspace:/project"], "new draft");
  assert.equal(app.state.drafts["device:thread:other"], undefined);
});

test("a paginated resume cannot restore a thread archived while its turn page was in flight", async () => {
  const { app, context } = deletionApp();
  const page = deferred();
  context.rpc = async (method) => {
    if (method === "thread/resume") return { thread: { id: "other", historyMode: "paginated", cwd: "/project" } };
    if (method === "thread/turns/list") return page.promise;
    throw new Error(`unexpected ${method}`);
  };
  const opening = app.openThread("other");
  await flush();
  app.onEvent({ method: "thread/archived", params: { threadId: "other" } });
  page.resolve({ data: [{ id: "turn", items: [] }], nextCursor: null });
  await opening;
  assert.equal(app.state.current.id, "current");
  assert.equal(app.state.threads.some((thread) => thread.id === "other"), false);
  assert.equal(app.state.archivedThreads.has("other"), true);
});

test("the PWA can update mid-reply and reconnect to the same running conversation with its draft", async () => {
  const storage = new Map();
  const session = new Map();
  const before = loadApp(storage, "", { session });
  const id = "thread";
  const turn = { id: "running", status: "inProgress", items: [] };
  const thread = { id, cwd: "/project", turns: [turn] };
  Object.assign(before.app.state, { selected: "device", current: thread, turns: [turn] });
  const requestUpdate = () => {
    const event = new Event("codexrm:pwa-reload", { cancelable: true });
    before.windowListeners.get(event.type)(event);
    return event.defaultPrevented;
  };
  before.app.state.sending = true;
  assert.equal(requestUpdate(), true);
  before.app.state.sending = false;
  assert.equal(requestUpdate(), false);
  assert.equal(session.size, 0, "don't record a reload until the new worker takes control");

  const draft = "继续写但尚未发送的内容";
  before.elements.get("prompt").value = draft;
  before.windowListeners.get("codexrm:pwa-before-reload")();
  assert.equal(turn.status, "inProgress");
  const after = loadApp(storage, "", { session });
  Object.assign(after.app.state, { selected: "device", online: true });
  const calls = [];
  after.context.rpc = async (method, params) => {
    calls.push(method);
    if (method === "codexrm/info") return { name: "Computer", cwd: "/project", messageQueue: true };
    if (["thread/list", "model/list"].includes(method)) return { data: [] };
    if (method === "thread/resume") {
      assert.equal(params.threadId, id);
      return { thread };
    }
    if (method === "codexrm/queue/list") return { threadId: id, entries: [] };
    throw new Error(`unexpected ${method}`);
  };
  await after.app.bootstrap(after.app.state.generation);
  assert.equal(after.app.state.current.id, id);
  assert.equal(after.app.state.turns[0].status, "inProgress");
  assert.equal(after.elements.get("prompt").value, draft);
  assert.ok(calls.includes("codexrm/queue/list"));
  assert.ok(!calls.some((method) => method.startsWith("turn/")), "never resend or interrupt the turn");
  assert.equal(session.size, 0);
});

test("refresh after an early bootstrap failure retries full initialization and restores loaded", async () => {
  const { app, context, elements } = loadApp();
  app.state.online = true;
  let infos = 0;
  context.rpc = async () => { infos++; throw new Error("info unavailable"); };
  await app.bootstrap(app.state.generation);
  assert.equal(app.state.loaded, false);
  assert.equal(app.state.bootstrapPromise, null);
  context.rpc = async (method) => {
    if (method === "codexrm/info") { infos++; return { name: "Computer", cwd: "/project", workspaces: false }; }
    if (method === "thread/list") return { data: [], nextCursor: null };
    if (method === "model/list") return { data: [] };
    throw new Error(`unexpected ${method}`);
  };
  await elements.get("refresh").onclick();
  assert.equal(infos, 2);
  assert.equal(app.state.loaded, true);
  assert.equal(app.state.info.name, "Computer");
  assert.equal(app.state.bootstrapPromise, null);
});

test("older turns have one in-flight request, deduplicate overlap and ignore stale responses", async () => {
  const { app, context } = loadApp();
  app.state.current = { id: "thread" };
  app.state.turns = [{ id: "current", items: [{ id: "newest" }] }];
  app.state.historyCursor = "page-2";
  const firstPage = deferred();
  const stalePage = deferred();
  let calls = 0;
  context.rpc = () => ++calls === 1 ? firstPage.promise : stalePage.promise;
  const first = app.olderTurns();
  await app.olderTurns();
  assert.equal(calls, 1);
  firstPage.resolve({ data: [{ id: "older", items: [] }, { id: "current", items: [] }], nextCursor: "page-3" });
  await first;
  assert.deepEqual(Array.from(app.state.turns, (turn) => turn.id), ["older", "current"]);
  assert.equal(app.state.turns[1].items[0].id, "newest");
  const stale = app.olderTurns();
  app.newChat();
  stalePage.resolve({ data: [{ id: "stale", items: [] }], nextCursor: null });
  await stale;
  assert.equal(app.state.current, null);
  assert.equal(app.state.turns.length, 0);
  assert.equal(app.state.historyCursor, null);
});

test("detached snapshots enter read-only on active and loaded restores normal cleanup", async () => {
  const { app, context, advance } = loadApp();
  Object.assign(app.state, {
    online: true, loaded: true, info: { threadSnapshots: true },
    current: { id: "thread", turns: [] }, turns: [],
  });
  let snapshots = 0;
  context.rpc = async (method) => {
    assert.equal(method, "codexrm/thread/snapshot");
    snapshots++;
    return { active: snapshots >= 2, thread: { id: "thread", turns: [] }, nextCursor: null };
  };
  app.onEvent({ method: "codexrm/thread/detached", params: { threadId: "thread" } });
  assert.equal(app.state.detached, true);
  advance(2999);
  assert.equal(snapshots, 0);
  advance(1);
  await flush();
  assert.equal(snapshots, 1);
  assert.equal(app.state.detached, true, "inactive snapshot keeps detached polling");
  assert.equal(app.state.readOnly, false);
  advance(3000);
  await flush();
  assert.equal(snapshots, 2);
  assert.equal(app.state.detached, false, "active snapshot enters read-only");
  assert.equal(app.state.readOnly, true);
  advance(3000);
  await flush();
  assert.equal(snapshots, 3);
  app.onEvent({ method: "codexrm/thread/loaded", params: { threadId: "thread" } });
  assert.equal(app.state.detached, false);
  assert.equal(app.state.readOnly, false);
  advance(6000);
  await flush();
  assert.equal(snapshots, 3);
});

test("shrinking snapshots retain previous pages and disjoint snapshots reset the cursor", async () => {
  const { app, context, advance } = loadApp();
  const turn = (id) => ({ id, items: [] });
  Object.assign(app.state, {
    online: true, loaded: true, info: { threadSnapshots: true },
    current: { id: "thread" }, turns: [turn("one"), turn("two"), turn("three")],
    historyCursor: "before-one",
  });
  const replies = [
    { thread: { id: "thread", turns: [turn("three"), turn("four")] }, nextCursor: "before-three" },
    { thread: { id: "thread", turns: [turn("eight")] }, nextCursor: "before-eight" },
  ];
  context.rpc = async (method) => {
    assert.equal(method, "codexrm/thread/snapshot");
    return replies.shift();
  };
  app.onEvent({ method: "codexrm/thread/detached", params: { threadId: "thread" } });
  advance(3000);
  await flush();
  assert.deepEqual(Array.from(app.state.turns, (item) => item.id), ["one", "two", "three", "four"]);
  assert.equal(app.state.historyCursor, "before-one");
  advance(3000);
  await flush();
  assert.deepEqual(Array.from(app.state.turns, (item) => item.id), ["eight"]);
  assert.equal(app.state.historyCursor, "before-eight");
});

test("open, new chat, device switch and reset clear detached polling", async () => {
  for (const action of ["open", "new", "device", "reset"]) {
    const { app, context, advance } = loadApp();
    Object.assign(app.state, {
      online: true, loaded: true, info: { threadSnapshots: true },
      current: { id: "thread", turns: [] }, turns: [],
      devices: [{ token: "one", agent: { agentId: "device" } }, { token: "two", agent: { agentId: "other-device" } }],
      selected: "device",
    });
    let snapshots = 0;
    context.rpc = async (method) => {
      if (method === "codexrm/thread/snapshot") { snapshots++; return { active: false, thread: { id: "thread", turns: [] } }; }
      if (method === "thread/resume") return { thread: { id: "other", turns: [] } };
      throw new Error(`unexpected ${method}`);
    };
    app.onEvent({ method: "codexrm/thread/detached", params: { threadId: "thread" } });
    if (action === "open") await app.openThread("other");
    else if (action === "new") app.newChat();
    else if (action === "device") app.selectDevice(app.state.devices[1]);
    else app.resetView();
    assert.equal(app.state.detached, false, action);
    assert.equal(app.state.readOnly, false, action);
    advance(6000);
    await flush();
    assert.equal(snapshots, 0, action);
  }
});

test("loading dragover and drop both reject files with a visible reason", async () => {
  const { app, context, elements } = runningApp();
  app.state.info.attachments = { maxSize: 20 * 1024 * 1024 };
  app.state.loading = true;
  context.rpc = async () => { assert.fail("loading drop must not upload"); };
  const dataTransfer = { types: ["Files"], files: [new File(["abc"], "file.txt")], dropEffect: "copy" };
  const event = { dataTransfer, preventDefault() { this.defaultPrevented = true; } };
  elements.get("composer").listeners.get("dragover")(event);
  assert.equal(dataTransfer.dropEffect, "none");
  elements.get("composer").listeners.get("drop")(event);
  assert.equal(event.defaultPrevented, true);
  assert.equal(elements.get("toast").hidden, false);
  assert.match(elements.get("toast").textContent, /正在同步工作区/);
  app.state.loading = false;
  elements.get("composer").listeners.get("dragover")(event);
  assert.equal(dataTransfer.dropEffect, "copy");
});

test("receipt reconciles a lost reply by ID, without dispatching another turn", async () => {
  const { app, context, elements } = loadApp();
  Object.assign(app.state, {selected:"device", online:true, loaded:true, info:{deliveryReceipts:true},
    devices:[{token:"token",agent:{agentId:"device"}}], current:{id:"t",cwd:"/qa"}});
  elements.get("prompt").value = "repeatable text";
  const calls = [];
  context.rpc = async (method, params) => {
    calls.push([method, params]);
    if (method === "turn/start") throw Object.assign(new Error("lost"), {uncertain:true});
    return {status:"accepted",threadId:"t"};
  };
  await app.submit();
  await new Promise(setImmediate);
  assert.deepEqual(calls.map(([name]) => name), ["turn/start", "codexrm/delivery/status"]);
  assert.ok(calls[0][1].codexrmDeliveryId);
  assert.equal(calls[0][1].codexrmDeliveryId, calls[1][1].id);
  assert.equal(app.state.outbox.length, 0);
});

test("failed local persistence leaves input intact and sends no RPC", async () => {
  const { app, context, elements } = loadApp();
  Object.assign(app.state, {selected:"device",online:true,loaded:true,devices:[{token:"token",agent:{agentId:"device"}}]});
  elements.get("prompt").value = "preserve me";
  context.localStorage.setItem = () => { throw new Error("full"); };
  let calls = 0;
  context.rpc = async () => { calls++; };
  await app.submit();
  assert.equal(calls, 0);
  assert.equal(app.state.outbox.length, 0);
  assert.equal(elements.get("prompt").value, "preserve me");
});

test("receipt must match the intended conversation and creation alone is not delivery", async () => {
  const { app, context, elements } = loadApp();
  Object.assign(app.state, {selected:"device",online:true,loaded:true,info:{deliveryReceipts:true},
    devices:[{token:"token",agent:{agentId:"device"}}], current:{id:"t",cwd:"/qa"}});
  elements.get("prompt").value = "hello";
  for (const receipt of [{status:"created",threadId:"t"},{status:"accepted",threadId:"other"}]) {
    context.rpc = async (method) => {
      if (method === "turn/start") throw Object.assign(new Error("lost"), {uncertain:true});
      return receipt;
    };
    await app.submit();
    await new Promise(setImmediate);
    assert.equal(app.state.outbox.length, 1);
    app.clearOutbox(app.state.outbox[0]);
    elements.get("prompt").value = "hello";
  }
});

test("background turn failure alerts once and retrying errors are silent", () => {
  const { app, elements } = loadApp();
  app.toast("previous");
  const toast = elements.get("toast");
  const previous = toast.textContent;
  app.onEvent({method:"error",params:{threadId:"other",turnId:"turn",willRetry:true}});
  assert.equal(toast.textContent, previous);
  const event = {method:"turn/completed",params:{threadId:"other",turn:{id:"turn",status:"failed"}}};
  app.onEvent(event);
  assert.match(toast.textContent, /任务失败/);
  toast.textContent = "next";
  app.onEvent(event);
  assert.equal(toast.textContent, "next");
});

test("computer use tool calls render the action, code and screenshot reference", () => {
  const { app } = loadApp();
  const html = app.itemHTML({
    id: "call_1", type: "mcpToolCall", server: "cua_repl", tool: "js", status: "completed",
    arguments: { code: "await cua.getState();", title: "查看桌面" },
    result: {
      content: [
        { type: "text", text: "已读取桌面状态" },
        { type: "image", codexrmImage: { id: "img-1", size: 12, mimeType: "image/png" } },
      ],
      _meta: { "codex/toolSurface": { kind: "computerUse", app: { kind: "displayName", displayName: "记事本" } } },
    },
  });
  assert.match(html, /操作电脑 · 记事本 · 查看桌面/);
  assert.match(html, /await cua\.getState\(\);/);
  assert.match(html, /已读取桌面状态/);
  assert.match(html, /data-computer-use-image="img-1"/);
  assert.doesNotMatch(html, /\[图片\]/);
});

test("computer use confirmations answer with MCP elicitation actions", () => {
  const { app } = loadApp();
  const sent = [];
  app.state.online = true;
  app.state.socket = { readyState: 1, send: (raw) => sent.push(JSON.parse(raw)) };
  app.state.current = { id: "thread" };
  app.onEvent({
    id: "cua1", method: "mcpServer/elicitation/request",
    params: { threadId: "thread", serverName: "cua_repl", message: "允许点击「保存」？", _meta: { codex_approval_kind: "mcp_tool_call", tool_name: "js", tool_params: { action: "click" } } },
  });
  const card = app.state.approvalCards.get("cua1");
  assert.equal(card.querySelectorAll("h3")[0].textContent, "允许操作你的电脑？");
  const buttons = card.querySelectorAll("button");
  assert.deepEqual(buttons.map((button) => button.textContent), ["允许一次", "始终允许", "拒绝"]);
  buttons[1].onclick();
  assert.deepEqual(sent.map(({ message }) => message.result), [{ action: "accept", _meta: { persist: "always" } }]);
});

test("form elicitations keep the raw JSON response path", () => {
  const { app } = loadApp();
  app.state.online = true;
  app.state.socket = { readyState: 1, send: () => {} };
  app.state.current = { id: "thread" };
  app.onEvent({
    id: "form1", method: "mcpServer/elicitation/request",
    params: { threadId: "thread", serverName: "other", mode: "form", message: "填写信息", requestedSchema: { type: "object", properties: { name: { type: "string" } } } },
  });
  const buttons = app.state.approvalCards.get("form1").querySelectorAll("button");
  assert.equal(buttons.some((button) => button.textContent === "允许一次"), false);
  assert.equal(buttons.some((button) => button.textContent === "返回结果"), true);
});

test("item/updated notifications merge into the existing item", () => {
  const { app } = loadApp();
  app.state.current = { id: "thread" };
  app.onEvent({ method: "item/started", params: { threadId: "thread", turnId: "turn", item: { id: "call_1", type: "mcpToolCall", server: "cua_repl", status: "inProgress" } } });
  app.onEvent({ method: "item/updated", params: { threadId: "thread", turnId: "turn", item: { id: "call_1", type: "mcpToolCall", server: "cua_repl", status: "completed" } } });
  const item = app.state.turns.flatMap((turn) => turn.items || []).find((entry) => entry.id === "call_1");
  assert.equal(item.status, "completed");
});

function mockWebSocketClass() {
  const sockets = [];
  class MockWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url, protocols) {
      this.url = String(url);
      this.protocols = protocols;
      this.readyState = 0;
      this.sent = [];
      sockets.push(this);
    }
    open() { if (this.readyState !== 0) return; this.readyState = 1; return this.onopen?.(); }
    send(data) { this.sent.push(JSON.parse(data)); }
    receive(envelope) { this.onmessage?.({ data: JSON.stringify(envelope) }); }
    close() {
      if (this.readyState === 3) return;
      this.readyState = 3;
      return this.onclose?.();
    }
    fail() {
      if (this.readyState === 3) return;
      this.readyState = 3;
      this.onerror?.();
      return this.onclose?.();
    }
  }
  return { MockWebSocket, sockets };
}

const storedDevice = (token = "0123456789abcdef0123456789abcdef", appVersion = "1.7.11") => ({
  token, clientId: "cli_01234567-89ab-cdef-0123-456789abcdef",
  agent: { agentId: "device", serverName: "测试电脑", os: "windows", arch: "amd64", appVersion },
});
const deviceStorage = (devices) => new Map([["codexrm.devices.v2", JSON.stringify(devices)]]);

test("client WebSocket authenticates via subprotocols with zero ?token= in the URL", () => {
  const appSource = readFileSync(new URL("app.js", import.meta.url), "utf8");
  const relaySource = readFileSync(new URL("secure-relay.js", import.meta.url), "utf8");
  assert.ok(!appSource.includes("?token="), "app.js must never build a ?token= WebSocket URL");
  assert.ok(!relaySource.includes("?token="), "secure-relay.js must never build a ?token= WebSocket URL");

  const { MockWebSocket, sockets } = mockWebSocketClass();
  const token = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08";
  const { app } = loadApp(deviceStorage([storedDevice(token)]), "", { webSocket: MockWebSocket });
  assert.equal(sockets.length, 1, "startup with a stored token opens the client WebSocket");
  assert.equal(sockets[0].url, "ws://localhost/api/v1/client/ws");
  assert.ok(!sockets[0].url.includes("token"), "token never appears in the WebSocket URL");
  assert.deepEqual(Array.from(sockets[0].protocols), ["codexrm", `codexrm.token.${token}`]);

  const specialTokenChars = "Tok!#$%&'*+-.^_`|~019AZaz";
  const valid = app.clientSocketTarget(specialTokenChars);
  assert.equal(new URL(valid.url.href).search, "");
  assert.deepEqual(Array.from(valid.protocols), ["codexrm", `codexrm.token.${specialTokenChars}`]);

  for (const nonToken of ["has space", "comma,separated", "quote\"char", "中文token"]) {
    const fallback = app.clientSocketTarget(nonToken);
    assert.deepEqual(Array.from(fallback.protocols), ["codexrm"], `no invalid subprotocol sent for ${nonToken}`);
    assert.equal(new URL(fallback.url.href).searchParams.get("token"), nonToken);
    assert.equal(new URL(fallback.url.href).pathname, "/api/v1/client/ws");
  }
});

test("secure-relay pairing WebSocket also uses token subprotocols with RFC 6455 guard", async () => {
  const token = "a1b2c3d4e5f6";
  const target = secureSocketTarget("wss://relay.example.test/api/v1/client/ws", token);
  assert.equal(target.url, "wss://relay.example.test/api/v1/client/ws");
  assert.deepEqual(target.protocols, ["codexrm", `codexrm.token.${token}`]);

  const fallback = secureSocketTarget("wss://relay.example.test/api/v1/client/ws", "bad token");
  assert.deepEqual(fallback.protocols, ["codexrm"]);
  assert.equal(new URL(fallback.url).searchParams.get("token"), "bad token");

  const seen = [];
  const OriginalWebSocket = globalThis.WebSocket;
  globalThis.WebSocket = class {
    constructor(url, protocols) {
      seen.push({ url: String(url), protocols });
      this.readyState = 0;
      queueMicrotask(() => this.onclose?.());
    }
    close() { this.readyState = 3; }
  };
  try {
    await assert.rejects(
      verifyPairing("wss://relay.example.test/api/v1/client/ws", { token, clientId: "cli_01234567-89ab-cdef-0123-456789abcdef" }, { route: fixtureRoute, secret: "c2VjcmV0" }),
      /配对连接已断开/,
    );
  } finally {
    globalThis.WebSocket = OriginalWebSocket;
  }
  assert.equal(seen.length, 1);
  assert.equal(seen[0].url, "wss://relay.example.test/api/v1/client/ws");
  assert.deepEqual(seen[0].protocols, ["codexrm", `codexrm.token.${token}`]);
});

test("zero-401 startup: no client token opens zero sockets and fires zero /api/v1/agents", () => {
  for (const storage of [
    new Map(),
    deviceStorage([]),
    deviceStorage([{ agent: { agentId: "device", serverName: "No token" } }]),
    deviceStorage([{ token: "", agent: { agentId: "device", serverName: "Empty token" } }]),
  ]) {
    const { MockWebSocket, sockets } = mockWebSocketClass();
    const fetched = [];
    const { app, documentListeners, windowListeners, document, advance } = loadApp(storage, "", {
      webSocket: MockWebSocket,
      fetchImpl: async (path) => { fetched.push(String(path)); return { ok: true, status: 200, json: async () => ({ data: [] }) }; },
    });
    app.state.devices.push({ token: "", agent: { agentId: "manual-empty" } });
    app.state.selected = "manual-empty";
    app.connect();
    app.connect({ reconnect: true });
    windowListeners.get("pageshow")();
    windowListeners.get("online")();
    document.hidden = true;
    documentListeners.get("visibilitychange")();
    advance(10000);
    document.hidden = false;
    documentListeners.get("visibilitychange")();
    advance(60000);
    assert.equal(sockets.length, 0, "no WebSocket may open without a client token");
    assert.deepEqual(fetched, [], "no HTTP API (especially /api/v1/agents) fires without a token");
  }
});

test("confirmed 401 clears stored token, cancels reconnect timers and prevents all further 401s", async () => {
  const { MockWebSocket, sockets } = mockWebSocketClass();
  const fetched = [];
  const storage = deviceStorage([storedDevice("stale-token-value-123")]);
  const { app, elements, timers, windowListeners, documentListeners, document, advance } = loadApp(storage, "", {
    webSocket: MockWebSocket,
    fetchImpl: async (path, options = {}) => {
      fetched.push({ path: String(path), auth: options.headers?.Authorization });
      return { ok: false, status: 401, json: async () => ({ error: "unauthorized", code: "unauthorized" }) };
    },
  });
  assert.equal(sockets.length, 1);
  const staleOnclose = sockets[0].onclose;
  const closing = sockets[0].fail();
  const retryTimer = app.state.reconnectTimer;
  assert.ok(retryTimer, "reconnect timer scheduled while auth probe is in flight");
  await closing;
  await flush();
  assert.equal(timers.has(retryTimer), false, "401 cancels the scheduled reconnect timer");
  assert.equal(app.state.reconnectTimer, null);
  assert.equal(app.state.devices.length, 0, "invalid pairing removed from active devices");
  assert.equal(storage.get("codexrm.devices.v2"), "[]", "invalid token cleared from localStorage");
  assert.ok(!storage.get("codexrm.devices.v2").includes("stale-token-value-123"));
  assert.equal(app.state.selected, null);
  assert.equal(app.state.pairingExpired, true);
  assert.equal(app.state.socket, null);
  assert.equal(app.state.online, false);
  const agentsCalls = fetched.filter((entry) => entry.path === "/api/v1/agents");
  assert.equal(agentsCalls.length, 1);
  assert.equal(agentsCalls[0].auth, "Bearer stale-token-value-123");

  const notice = elements.get("connection-notice");
  assert.equal(notice.hidden, false);
  assert.equal(notice.dataset.status, "pairing-expired");
  assert.match(elements.get("connection-notice-text").textContent, /连接凭据已失效或被移除，请重新扫码配对/);
  assert.match(elements.get("connection-notice-text").textContent, /草稿会保留/);
  assert.equal(elements.get("connection-label").textContent, "配对已过期");
  assert.match(elements.get("toast").textContent, /连接凭据已失效或被移除，请重新扫码配对/);
  assert.ok(notice.querySelectorAll("button").some((button) => button.textContent === "重新配对"));

  const callsAfter401 = fetched.length;
  advance(120000);
  await staleOnclose();
  windowListeners.get("online")();
  windowListeners.get("pageshow")();
  document.hidden = true;
  documentListeners.get("visibilitychange")();
  advance(10000);
  document.hidden = false;
  documentListeners.get("visibilitychange")();
  app.connect({ reconnect: true });
  advance(120000);
  assert.equal(sockets.length, 1, "no client/ws reconnect attempts after confirmed 401");
  assert.equal(fetched.length, callsAfter401, "no further /api/v1/agents (or other) requests after confirmed 401");
});

test("secure_repair_required 401 clears token and shows secure re-pair guidance without retry storm", async () => {
  for (const viaProfile of [false, true]) {
    const { MockWebSocket, sockets } = mockWebSocketClass();
    const fetched = [];
    const token = `secure-repair-token-${viaProfile}`;
    const storage = deviceStorage([storedDevice(token)]);
    const { app, elements, advance } = loadApp(storage, "", {
      webSocket: MockWebSocket,
      fetchImpl: async (path) => {
        fetched.push(String(path));
        if (viaProfile && String(path) === "/api/v1/client/profile") {
          return { ok: false, status: 401, json: async () => ({ error: "unauthorized", code: "secure_repair_required" }) };
        }
        if (viaProfile) return { ok: true, status: 200, json: async () => ({ data: [] }) };
        return { ok: false, status: 401, json: async () => ({ error: "re-pair with a secure code", code: "secure_repair_required" }) };
      },
    });
    if (viaProfile) {
      sockets[0].open();
      await flush();
      await flush();
    } else {
      await sockets[0].fail();
      await flush();
    }
    assert.equal(app.state.pairingExpired, true, `viaProfile=${viaProfile}`);
    assert.equal(app.state.reconnectTimer, null);
    assert.equal(storage.get("codexrm.devices.v2"), "[]");
    assert.match(elements.get("toast").textContent, /安全配对已升级，请重新扫码配对/);
    assert.match(elements.get("connection-notice-text").textContent, /安全配对已升级，请重新扫码配对/);
    const socketCount = sockets.length;
    const fetchCount = fetched.length;
    advance(120000);
    app.connect({ reconnect: true });
    advance(120000);
    assert.equal(sockets.length, socketCount, "no reconnect sockets after secure_repair_required");
    assert.equal(fetched.length, fetchCount, "no retry HTTP storm after secure_repair_required");
  }
});

test("repeated pre-open WS rejection with healthy HTTP /agents stops retrying instead of looping 401s", async () => {
  const { MockWebSocket, sockets } = mockWebSocketClass();
  let agentsCalls = 0;
  const { app, elements, advance } = loadApp(deviceStorage([storedDevice()]), "", {
    webSocket: MockWebSocket,
    fetchImpl: async (path) => {
      if (String(path) === "/api/v1/agents") agentsCalls++;
      return { ok: true, status: 200, json: async () => ({ data: [] }) };
    },
  });
  await sockets[0].fail();
  await flush();
  assert.equal(app.state.pairingExpired, false, "one transient pre-open failure is retried");
  advance(3000);
  assert.equal(sockets.length, 2, "one automatic retry is allowed");

  await sockets[1].fail();
  await flush();
  assert.equal(app.state.pairingExpired, true, "repeated policy rejection stops auto-retry");
  assert.equal(app.state.reconnectTimer, null);
  assert.equal(elements.get("connection-notice").hidden, false);
  assert.match(elements.get("connection-notice-text").textContent, /重新扫码配对/);
  advance(120000);
  assert.equal(sockets.length, 2, "no further WebSocket attempts");
  assert.equal(agentsCalls, 2, "no further /api/v1/agents probes");
});

test("revoke 401 is treated as already revoked and cleanly clears local state", async () => {
  const { MockWebSocket, sockets } = mockWebSocketClass();
  const calls = [];
  const storage = deviceStorage([storedDevice("revoked-already-token")]);
  const { app, elements } = loadApp(storage, "", {
    webSocket: MockWebSocket,
    fetchImpl: async (path, options = {}) => {
      calls.push({ path: String(path), method: options.method, auth: options.headers?.Authorization });
      if (String(path) === "/api/v1/client/revoke") {
        return { ok: false, status: 401, json: async () => ({ error: "unauthorized", code: "unauthorized" }) };
      }
      return { ok: true, status: 200, json: async () => ({}) };
    },
  });
  app.settings();
  assert.equal(elements.get("disconnect").hidden, false);
  elements.get("settings-dialog").showModal();
  await elements.get("disconnect").onclick();

  assert.ok(calls.some((entry) => entry.path === "/api/v1/client/revoke" && entry.method === "POST" && entry.auth === "Bearer revoked-already-token"));
  assert.equal(app.state.devices.length, 0);
  assert.equal(storage.get("codexrm.devices.v2"), "[]");
  assert.equal(app.state.selected, null);
  assert.equal(app.state.socket, null);
  assert.equal(app.state.online, false);
  assert.equal(elements.get("settings-dialog").open, false);
  assert.equal(elements.get("disconnect").disabled, false);
  assert.equal(elements.get("toast").textContent, "已解除配对", "401 on revoke is silent success, not a scary alert");
  assert.doesNotMatch(elements.get("toast").textContent, /401|unauthorized|HTTP/i);

  const socketCount = sockets.length;
  app.connect();
  assert.equal(sockets.length, socketCount, "revoked device cannot reconnect");
});

test("revoke non-401 server failure keeps local pairing and re-enables button", async () => {
  const { MockWebSocket } = mockWebSocketClass();
  const storage = deviceStorage([storedDevice()]);
  const { app, elements } = loadApp(storage, "", {
    webSocket: MockWebSocket,
    fetchImpl: async (path) => String(path) === "/api/v1/client/revoke"
      ? { ok: false, status: 500, json: async () => ({ error: "database busy" }) }
      : { ok: true, status: 200, json: async () => ({}) },
  });
  app.settings();
  await elements.get("disconnect").onclick();
  assert.equal(app.state.devices.length, 1, "non-401 failure does not silently drop pairing");
  assert.equal(elements.get("disconnect").disabled, false);
  assert.equal(elements.get("toast").textContent, "database busy");
});

test("R6 pairing error codes map to actionable Chinese messages with old-server fallback", async () => {
  const expected = [
    { status: 404, code: "pairing_not_found", pattern: /找不到这个配对码.*重新生成/ },
    { status: 410, code: "pairing_expired", pattern: /配对码已过期.*重新生成配对码/ },
    { status: 409, code: "pairing_claimed", pattern: /已被使用.*重新生成/ },
    { status: 429, code: "capacity_exceeded", pattern: /上限.*(稍后再试|移除)/ },
    { status: 401, code: "secure_repair_required", pattern: /安全配对已升级，请重新扫码配对.*加密配对码/ },
  ];
  const { app } = loadApp();
  for (const { code, pattern } of expected) {
    assert.match(app.pairingErrorMessage({ code, message: "english server detail", status: 400 }), pattern, `code ${code} message`);
  }
  assert.equal(app.pairingErrorMessage({ status: 404, message: "pairing code not found" }), "找不到这个配对码，请确认输入正确。");
  assert.equal(app.pairingErrorMessage({ status: 410, message: "expired" }), "配对码已过期，请在电脑上重新生成。");
  assert.equal(app.pairingErrorMessage({ status: 409, message: "claimed" }), "配对码已使用，请重新生成。");
  assert.equal(app.pairingErrorMessage({ status: 400, message: "legacy server custom detail" }), "legacy server custom detail");

  for (const item of [...expected, { status: 404, code: null, pattern: /找不到这个配对码，请确认输入正确。/ }]) {
    const { elements: el, app: formApp, document } = loadApp(new Map(), "", {
      fetchImpl: async (path) => {
        assert.equal(String(path), "/api/v2/client/route");
        return {
          ok: false,
          status: item.status,
          json: async () => item.code ? { error: "english server error", code: item.code } : { error: "pairing code not found" },
        };
      },
    });
    document.getElementById("pair-code").value = fixtureCode;
    await el.get("pair-form").requestSubmit();
    assert.match(el.get("pair-error").textContent, item.pattern, `submit error for ${item.code || item.status}`);
    assert.doesNotMatch(el.get("pair-error").textContent, /english server error/);
    assert.equal(el.get("pair-submit").disabled, false, "submit button re-enabled after failure");
    assert.equal(formApp.state.devices.length, 0, "failed claim never leaves a half-paired device");
  }
});

test("outdated 0.x agent shows subtle update hint and transport badges show Chinese mode labels", () => {
  const html = readFileSync(new URL("index.html", import.meta.url), "utf8");
  assert.match(html, /id="transport-badge"[^>]*role="status"/);
  assert.match(html, /id="agent-version-badge"[^>]*role="status"/);
  assert.match(html, /id="agent-version-hint"/);

  const legacyDevice = storedDevice("legacy-token", "0.6.44");
  const { app, elements } = loadApp(deviceStorage([legacyDevice]), "", { webSocket: mockWebSocketClass().MockWebSocket });
  app.state.online = true;
  app.state.browserOnline = true;
  app.state.info = { version: "0.6.44", transport: "stdio", remoteUpdate: true };
  app.renderConnection();

  assert.equal(elements.get("agent-version-badge").hidden, false);
  assert.equal(elements.get("agent-version-badge").textContent, "电脑端版本较旧，建议更新");
  assert.match(app.createDeviceButton(legacyDevice).innerHTML, /电脑端版本较旧，建议更新/);
  assert.match(app.createDeviceButton(legacyDevice).innerHTML, /v0\.6\.44/);

  app.settings();
  assert.equal(elements.get("agent-version-hint").hidden, false);
  assert.match(elements.get("agent-version-hint").textContent, /电脑端版本较旧，建议更新/);
  assert.match(elements.get("device-detail").textContent, /电脑 Agent v0\.6\.44/);
  assert.match(elements.get("device-detail").textContent, /连接方式：服务器中继/);
  assert.doesNotMatch(elements.get("device-detail").textContent, /stdio|websocket/);

  assert.equal(elements.get("transport-badge").hidden, false);
  assert.equal(elements.get("transport-badge").textContent, "服务器中继");
  assert.match(elements.get("sidebar-status").textContent, /服务器中继/);
  for (const [mode, label] of [["lan", "局域网直连"], ["p2p", "P2P 直连"], ["relay", "服务器中继"]]) {
    app.state.transportMode = mode;
    app.renderConnection();
    assert.equal(elements.get("transport-badge").textContent, label);
  }
  assert.equal(app.transportModeLabel("lan-direct"), "局域网直连");
  assert.equal(app.transportModeLabel("quic"), "P2P 直连");
  assert.equal(app.transportModeLabel("websocket"), "服务器中继");

  const modern = storedDevice("modern-token", "1.7.11");
  const modernApp = loadApp(deviceStorage([modern]), "", { webSocket: mockWebSocketClass().MockWebSocket });
  modernApp.app.state.online = true;
  modernApp.app.state.info = { version: "1.7.11", remoteUpdate: true };
  modernApp.app.renderConnection();
  modernApp.app.settings();
  assert.equal(modernApp.elements.get("agent-version-badge").hidden, true);
  assert.equal(modernApp.elements.get("agent-version-hint").hidden, true);
  assert.doesNotMatch(modernApp.app.createDeviceButton(modern).innerHTML, /电脑端版本较旧/);
  assert.match(modernApp.app.createDeviceButton(modern).innerHTML, /v1\.7\.11/);
});

test("thread-store conflicts auto-open read-only views and format compact toasts without raw causes", async () => {
  const r9 = "该会话正被电脑端 Codex 桌面应用占用（存在活跃写入者）。请先在桌面端关闭或切换该会话后重试，或新建会话继续。（原始错误：failed to initialize thread persistence: thread-store conflict: thread 01a2b03d-7c2e-4f1a-9b8d-0123456789ab already has an active writer）";
  const cleanR9 = "该会话正被电脑端 Codex 桌面应用占用（存在活跃写入者）。请先在桌面端关闭或切换该会话后重试，或新建会话继续。";

  const first = newThreadApp();
  assert.equal(first.app.isThreadConflictError("Error: ACTIVE WRITER still present"), true);
  assert.equal(first.app.isThreadConflictError("thread-store conflict on open"), true);
  assert.equal(first.app.isThreadConflictError("该会话正被电脑端 Codex 桌面应用占用（存在活跃写入者），请稍后重试"), true);
  assert.equal(first.app.isThreadConflictError(r9), true);
  assert.equal(first.app.isThreadConflictError("网络连接超时，请检查网络"), false);

  first.app.showError(new Error(r9));
  assert.equal(first.elements.get("toast").textContent, cleanR9);
  assert.doesNotMatch(first.elements.get("toast").textContent, /原始错误|thread-store|active writer/i);

  first.app.toast("thread-store conflict: thread 123 already has an active writer");
  assert.match(first.elements.get("toast").textContent, /该会话正被电脑端 Codex 桌面应用占用/);
  assert.doesNotMatch(first.elements.get("toast").textContent, /active writer|thread-store|原始错误/i);

  first.app.toast("普通提示保持不变");
  assert.equal(first.elements.get("toast").textContent, "普通提示保持不变");

  const snapshotApp = loadApp();
  snapshotApp.app.state.online = true;
  snapshotApp.app.state.info = { threadSnapshots: true, cwd: "/project" };
  const calls = [];
  snapshotApp.context.rpc = async (method) => {
    calls.push(method);
    if (method === "thread/resume") throw new Error(r9);
    if (method === "codexrm/thread/snapshot") return { active: true, thread: { id: "occupied", cwd: "/project", turns: [{ id: "t1", status: "completed", items: [] }] } };
    throw new Error(`unexpected RPC ${method}`);
  };
  await snapshotApp.app.openThread("occupied");
  assert.deepEqual(calls, ["thread/resume", "codexrm/thread/snapshot"]);
  assert.equal(snapshotApp.app.state.readOnly, true, "R9 Chinese prefix triggers read-only fallback");
  assert.equal(snapshotApp.app.state.current.id, "occupied");
  assert.equal(snapshotApp.app.state.turns.length, 1);

  const zhOnly = "该会话正被电脑端 Codex 桌面应用占用，请先关闭桌面端会话";
  const fallback = loadApp();
  fallback.app.state.online = true;
  fallback.app.state.info = { threadSnapshots: false, cwd: "/project" };
  fallback.context.rpc = async (method) => {
    if (method === "thread/resume") throw new Error(zhOnly);
    if (method === "thread/read") return { thread: { id: "occupied", cwd: "/project", turns: [] } };
    throw new Error(`unexpected ${method}`);
  };
  await fallback.app.openThread("occupied");
  assert.equal(fallback.app.state.readOnly, true, "Chinese-only conflict falls back to thread/read read-only");

  fallback.app.state.current = { id: "occupied" };
  fallback.app.state.turns = [{ id: "turn-err", status: "failed", items: [], error: { message: r9 } }];
  fallback.app.renderMessages();
  const html = fallback.elements.get("messages").innerHTML;
  assert.ok(html.includes(cleanR9));
  assert.doesNotMatch(html, /原始错误|active writer/);
});

test("only-final-replies filter hides tool and commentary noise, persists, and stays non-destructive", () => {
  const storage = new Map();
  const { app, elements } = loadApp(storage);
  app.state.current = { id: "thread-1" };
  app.setHome(false);
  app.state.turns = [
    { id: "turn-1", status: "completed", items: [
      { id: "u1", type: "userMessage", content: [{ type: "text", text: "请修复登录问题" }] },
      { id: "r1", type: "reasoning", reasoningText: "需要检查 auth token" },
      { id: "c1", type: "commandExecution", command: "pnpm test --filter login", aggregatedOutput: "ok", status: "completed" },
      { id: "a1", type: "agentMessage", phase: "commentary", text: "先跑一遍测试看看" },
      { id: "a2", type: "agentMessage", phase: "final_answer", text: "登录问题已修复完成" },
      { id: "cmp", type: "contextCompaction" },
    ] },
    { id: "turn-2", status: "completed", items: [
      { id: "u2", type: "userMessage", content: [{ type: "text", text: "再补充文档" }] },
      { id: "a3", type: "agentMessage", text: "我先看看 README" },
      { id: "a4", type: "agentMessage", text: "文档已补充到 README.md" },
    ] },
  ];
  assert.deepEqual(Array.from(app.finalReplyItemIds(app.state.turns)).sort(), ["a2", "a4", "u1", "u2"]);

  app.renderMessages();
  const fullHtml = elements.get("messages").innerHTML;
  for (const text of ["pnpm test --filter login", "先跑一遍测试看看", "我先看看 README", "登录问题已修复完成"])
    assert.ok(fullHtml.includes(text), `full view includes: ${text}`);

  elements.get("final-only-toggle").onclick();
  assert.equal(app.state.onlyFinalReplies, true);
  assert.equal(storage.get("codexrm.onlyFinalReplies"), "true");
  assert.equal(elements.get("final-only-toggle").getAttribute("aria-pressed"), "true");
  assert.equal(elements.get("final-only-toggle").classList.contains("active"), true);
  assert.equal(elements.get("header-final-only").getAttribute("aria-pressed"), "true");
  assert.equal(elements.get("header-final-only-label").textContent, "显示完整过程");

  app.renderMessages(); // incremental pass must skip hidden items cleanly
  const filtered = elements.get("messages").innerHTML;
  for (const text of ["请修复登录问题", "登录问题已修复完成", "再补充文档", "文档已补充到 README.md"])
    assert.ok(filtered.includes(text), `filtered view keeps: ${text}`);
  for (const text of ["pnpm test --filter login", "先跑一遍测试看看", "我先看看 README", "auth token", "上下文已压缩"])
    assert.ok(!filtered.includes(text), `filtered view hides: ${text}`);
  assert.equal(app.state.turns[0].items.length, 6, "filter never deletes items from state");

  app.state.turns.push({ id: "turn-3", status: "failed", items: [], error: { message: "网络超时请重试" } });
  app.renderMessages();
  assert.ok(elements.get("messages").innerHTML.includes("网络超时请重试"), "errors remain visible in final-only mode");

  const reloaded = loadApp(storage);
  assert.equal(reloaded.app.state.onlyFinalReplies, true, "preference restores from localStorage");
  assert.equal(reloaded.elements.get("final-only-toggle").getAttribute("aria-pressed"), "true");
  assert.equal(reloaded.elements.get("header-final-only-label").textContent, "显示完整过程");

  elements.get("header-final-only").onclick();
  assert.equal(app.state.onlyFinalReplies, false);
  assert.equal(storage.get("codexrm.onlyFinalReplies"), "false");
  assert.equal(elements.get("final-only-toggle").getAttribute("aria-pressed"), "false");
  assert.ok(elements.get("messages").innerHTML.includes("先跑一遍测试看看"), "toggling off restores full process");
});

test("in-thread search matches case-insensitively, navigates with wrap-around, highlights, and clears on Escape", () => {
  const { app, elements, document, documentListeners } = loadApp();
  app.state.current = { id: "thread-1" };
  app.setHome(false);
  app.state.turns = [
    { id: "turn-1", status: "completed", items: [
      { id: "u1", type: "userMessage", content: [{ type: "text", text: "部署 Alpha 服务" }] },
      { id: "a1", type: "agentMessage", phase: "final_answer", text: "Alpha 部署步骤如下" },
      { id: "c1", type: "commandExecution", command: "echo alpha", aggregatedOutput: "done", status: "completed" },
      { id: "a2", type: "agentMessage", phase: "final_answer", text: "无关的 Gamma 内容" },
    ] },
  ];
  app.renderMessages();
  assert.equal(elements.get("thread-search-toggle").hidden, false);
  assert.equal(elements.get("sidebar-search-kbd").hidden, true, "sidebar / hint hides when / searches the thread");

  let nativeFindPrevented = false;
  documentListeners.get("keydown")({ key: "f", ctrlKey: true, preventDefault() { nativeFindPrevented = true; } });
  assert.equal(nativeFindPrevented, false, "native Ctrl+F is never hijacked");
  assert.equal(app.state.threadSearch.open, false);

  let searchFocused = false;
  elements.get("thread-search-input").focus = () => { searchFocused = true; };
  let shortcutPrevented = false;
  documentListeners.get("keydown")({ key: "F", ctrlKey: true, shiftKey: true, preventDefault() { shortcutPrevented = true; } });
  assert.equal(shortcutPrevented, true);
  assert.equal(app.state.threadSearch.open, true);
  assert.equal(elements.get("thread-search-bar").hidden, false);
  assert.equal(elements.get("thread-search-toggle").getAttribute("aria-expanded"), "true");
  assert.equal(searchFocused, true);

  const root = elements.get("messages");
  const nodes = Object.fromEntries(["u1", "a1", "c1", "a2"].map((id) => {
    const node = document.createElement("div");
    node.dataset.itemId = id;
    node.scrollIntoViewCalls = [];
    node.scrollIntoView = (options) => node.scrollIntoViewCalls.push(options);
    return [id, node];
  }));
  const collapsedGroup = document.createElement("details");
  collapsedGroup.open = false;
  collapsedGroup.dataset.detail = "operations:c1";
  nodes.c1.parentNode = collapsedGroup;
  collapsedGroup.parentNode = root;
  root.querySelectorAll = (selector) => selector === "[data-item-id]" ? Object.values(nodes) : [];

  elements.get("thread-search-input").oninput({ target: { value: "alpha" } });
  assert.equal(elements.get("thread-search-input").value, "alpha");
  assert.deepEqual(Array.from(app.state.threadSearch.matches), ["u1", "a1", "c1"]);
  assert.equal(elements.get("thread-search-count").textContent, "1/3");
  assert.equal(elements.get("thread-search-count").getAttribute("aria-label"), "第 1 个匹配，共 3 个");
  assert.equal(elements.get("thread-search-prev").disabled, false);
  assert.equal(elements.get("thread-search-next").disabled, false);
  assert.equal(nodes.u1.classList.contains("search-match"), true);
  assert.equal(nodes.u1.classList.contains("search-current"), true);
  assert.equal(nodes.a1.classList.contains("search-match"), true);
  assert.equal(nodes.a1.classList.contains("search-current"), false);
  assert.equal(nodes.a2.classList.contains("search-match"), false);

  elements.get("thread-search-next").onclick();
  assert.equal(app.state.threadSearch.index, 1);
  assert.equal(elements.get("thread-search-count").textContent, "2/3");
  assert.equal(nodes.a1.classList.contains("search-current"), true);
  assert.equal(nodes.a1.scrollIntoViewCalls.at(-1).block, "center");
  assert.equal(nodes.a1.scrollIntoViewCalls.at(-1).behavior, "auto");

  elements.get("thread-search-input").onkeydown({ key: "Enter", shiftKey: true, preventDefault() {} });
  assert.equal(app.state.threadSearch.index, 0);
  assert.equal(elements.get("thread-search-count").textContent, "1/3");

  elements.get("thread-search-prev").onclick(); // wraps backward to last match
  assert.equal(app.state.threadSearch.index, 2);
  assert.equal(elements.get("thread-search-count").textContent, "3/3");
  assert.equal(nodes.c1.classList.contains("search-current"), true);
  assert.equal(collapsedGroup.open, true, "jumping into a collapsed operation group expands it");
  assert.equal(app.disclosureOpen("operations:c1", false), true);

  elements.get("thread-search-input").onkeydown({ key: "Enter", preventDefault() {} });
  assert.equal(app.state.threadSearch.index, 0, "Enter wraps forward to first match");

  // Only-final filter restricts search to visible final replies.
  app.setOnlyFinalReplies(true, false);
  assert.deepEqual(Array.from(app.state.threadSearch.matches), ["u1", "a1"]);
  app.setThreadSearchQuery("echo");
  assert.equal(app.state.threadSearch.matches.length, 0);
  assert.equal(elements.get("thread-search-count").textContent, "0/0");
  assert.equal(elements.get("thread-search-prev").disabled, true);
  assert.equal(elements.get("thread-search-next").disabled, true);
  app.setOnlyFinalReplies(false, false);
  app.setThreadSearchQuery("gamma");
  assert.deepEqual(Array.from(app.state.threadSearch.matches), ["a2"]);

  let toggleFocused = false;
  elements.get("thread-search-toggle").focus = () => { toggleFocused = true; };
  elements.get("thread-search-input").onkeydown({ key: "Escape", preventDefault() {}, stopPropagation() {} });
  assert.equal(app.state.threadSearch.open, false);
  assert.equal(app.state.threadSearch.query, "");
  assert.equal(app.state.threadSearch.matches.length, 0);
  assert.equal(elements.get("thread-search-input").value, "");
  assert.equal(elements.get("thread-search-bar").hidden, true);
  assert.equal(elements.get("thread-search-toggle").getAttribute("aria-expanded"), "false");
  assert.equal(elements.get("thread-search-count").textContent, "");
  assert.equal(toggleFocused, true, "Escape returns focus to the search toggle");
  for (const node of Object.values(nodes)) {
    assert.equal(node.classList.contains("search-match"), false);
    assert.equal(node.classList.contains("search-current"), false);
  }

  // Global "/" searches the open thread; on home it focuses sidebar session search.
  documentListeners.get("keydown")({ key: "/", preventDefault() {} });
  assert.equal(app.state.threadSearch.open, true);
  documentListeners.get("keydown")({ key: "Escape", preventDefault() {} });
  assert.equal(app.state.threadSearch.open, false);

  app.state.current = null;
  app.setHome(true);
  assert.equal(elements.get("sidebar-search-kbd").hidden, false);
  let sidebarFocused = false;
  elements.get("search").focus = () => { sidebarFocused = true; };
  documentListeners.get("keydown")({ key: "/", preventDefault() {} });
  assert.equal(sidebarFocused, true, "on home / still focuses session search");
  assert.equal(app.state.threadSearch.open, false);
});

test("jump-to-latest uses a 200px threshold, flags streaming while reading up, and resets on bottom", () => {
  const { app, elements, context } = loadApp();
  app.state.current = { id: "thread-1" };
  app.state.turns = [{ id: "turn-1", status: "inProgress", items: [{ id: "m1", type: "agentMessage", text: "开始处理" }] }];
  app.setHome(false);
  const area = elements.get("scroll-area");
  area.scrollHeight = 3000;
  area.clientHeight = 600;
  const button = elements.get("jump-latest");
  const onScroll = area.listeners.get("scroll");
  assert.equal(typeof onScroll, "function");

  area.scrollTop = 2400;
  onScroll();
  assert.equal(button.hidden, true, "hidden at bottom");

  area.scrollTop = 2200; // distance === 200 is not above threshold
  onScroll();
  assert.equal(button.hidden, true, "hidden at exact 200px boundary");
  area.scrollTop = 2199; // distance === 201
  onScroll();
  assert.equal(button.hidden, false, "appears above 200px from bottom");
  assert.equal(button.classList.contains("has-new"), false);
  assert.equal(elements.get("jump-latest-label").textContent, "最新");
  assert.equal(button.getAttribute("aria-label"), "回到底部最新");

  context.requestAnimationFrame = (callback) => callback();
  app.onEvent({ method: "item/agentMessage/delta", params: { threadId: "thread-1", turnId: "turn-1", itemId: "m1", delta: "追加内容" } });
  assert.equal(button.hidden, false);
  assert.equal(button.classList.contains("has-new"), true, "streaming while reading up sets new indicator");
  assert.equal(elements.get("jump-latest-label").textContent, "新消息");
  assert.match(button.getAttribute("aria-label"), /有新消息/);

  let scrollRequest = null;
  area.scrollTo = (options) => { scrollRequest = options; area.scrollTop = options.top; };
  button.onclick();
  assert.equal(scrollRequest.top, 3000);
  assert.equal(scrollRequest.behavior, "smooth");
  assert.equal(button.hidden, true, "button hides once at bottom");
  assert.equal(button.classList.contains("has-new"), false, "new indicator resets on jump-to-bottom");
  assert.equal(elements.get("jump-latest-label").textContent, "最新");

  area.scrollTop = 1000;
  area.scrollTo = undefined; // fallback path
  app.updateJumpLatest({ newActivity: true });
  assert.equal(button.hidden, false);
  assert.equal(button.classList.contains("has-new"), true);
  app.jumpToLatest();
  assert.equal(area.scrollTop, 3000);
  assert.equal(button.hidden, true);

  area.scrollTop = 1000;
  app.updateJumpLatest({ newActivity: true });
  area.scrollTop = 2250; // 150px from bottom -> back within threshold manually
  onScroll();
  assert.equal(button.hidden, true);
  assert.equal(button.classList.contains("has-new"), false);

  area.scrollTop = 0;
  app.state.current = null;
  app.setHome(true);
  onScroll();
  assert.equal(button.hidden, true, "never shown on home screen");
});

test("pruned header status, legacy pair-code styling, mobile targets and CSP rules stay clean", async () => {
  const { app, elements } = newThreadApp();
  app.renderConnection();
  assert.equal(elements.get("header-status").hidden, true, "routine '设备在线' copy is hidden");
  assert.equal(elements.get("header-status").textContent, "");

  app.state.current = { id: "t1", turns: [{ id: "turn", status: "inProgress", items: [] }] };
  app.state.turns = app.state.current.turns;
  app.renderConnection();
  assert.equal(elements.get("activity").hidden, false, "activity bar shows running progress once");
  assert.equal(elements.get("header-status").hidden, true, "running status is not duplicated under title");

  app.state.readOnly = true;
  app.renderConnection();
  assert.equal(elements.get("header-status").hidden, false);
  assert.equal(elements.get("header-status").textContent, "只读模式");
  app.state.readOnly = false;
  app.state.online = false;
  app.renderConnection();
  assert.equal(elements.get("header-status").hidden, false);
  assert.equal(elements.get("header-status").textContent, "设备离线");

  const fresh = loadApp();
  assert.equal(fresh.elements.get("final-only-toggle").hidden, true);
  assert.equal(fresh.elements.get("thread-search-toggle").hidden, true);
  assert.equal(fresh.elements.get("jump-latest").hidden, true);

  const html = readFileSync(new URL("index.html", import.meta.url), "utf8");
  const css = readFileSync(new URL("styles.css", import.meta.url), "utf8");
  assert.ok(html.includes('placeholder="rm2.…"'));
  assert.ok(!html.includes("rm2.?"), "legacy regex-like placeholder removed");
  assert.match(html, /id="pair-code"[\s\S]*?aria-describedby="pair-error"/);
  const pairRule = css.match(/\.dialog \.pair-code \{[^}]*\}/)?.[0] || "";
  assert.match(pairRule, /text-transform:\s*none/);
  assert.doesNotMatch(pairRule, /uppercase|letter-spacing:\s*6px/);
  assert.ok(css.includes("max-height: 32dvh"), "approval cards use dynamic viewport units on mobile");
  assert.match(css, /\.thread-search-bar \.icon-button \{ width: 40px; height: 40px; \}/);
  assert.doesNotMatch(html, /\s(?:style|on[a-z]+)\s*=/i, "no inline style or event handler attributes in HTML");
  assert.doesNotMatch(html, /<script(?![^>]*\bsrc=)[^>]*>/i, "no inline scripts under CSP");

  fresh.context.testSecureRelay.parsePairingCode = () => { throw new Error("配对码格式无效"); };
  const pairCode = fresh.elements.get("pair-code");
  pairCode.value = "broken";
  let focused = false;
  pairCode.focus = () => { focused = true; };
  await fresh.elements.get("pair-form").onsubmit({ preventDefault() {} });
  assert.equal(fresh.elements.get("pair-error").textContent, "配对码格式无效");
  assert.equal(pairCode.getAttribute("aria-invalid"), "true");
  assert.equal(focused, true, "failed pairing focuses the code input");

  pairCode.value = "rm2.corrected";
  pairCode.oninput();
  assert.equal(fresh.elements.get("pair-error").textContent, "", "editing clears stale pairing error");
  assert.equal(pairCode.getAttribute("aria-invalid"), null);

  pairCode.setAttribute("aria-invalid", "true");
  fresh.app.openPair();
  assert.equal(pairCode.getAttribute("aria-invalid"), null, "reopening pair dialog resets invalid state");
});
