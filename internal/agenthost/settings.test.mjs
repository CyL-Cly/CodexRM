import { readFileSync } from "node:fs";
import vm from "node:vm";
import test from "node:test";
import assert from "node:assert/strict";

const flush = () => new Promise(setImmediate);

function loadAgenthost({ providerRequest, confirm = () => true, deviceRows, deleteDevice } = {}) {
  class Element {
    constructor() {
      this.children = []; this.dataset = {}; this.value = ""; this.hidden = false;
      this.classList = { toggle() {} };
    }
    get childElementCount() { return this.children.length; }
    append(...nodes) { this.children.push(...nodes); }
    replaceChildren(...nodes) { this.children = nodes; }
    addEventListener(type, listener) { (this.listeners ||= new Map()).set(type, listener); }
    setAttribute(name, value) { this[name] = value; }
  }
  const elements = new Map();
  const document = {
    listeners: new Map(),
    addEventListener(type, listener) { this.listeners.set(type, listener); },
    getElementById(id) { if (!elements.has(id)) elements.set(id, new Element()); return elements.get(id); },
    createElement() { return new Element(); },
  };
  let interval;
  let settingsCalls = 0;
  let deviceCalls = 0;
  const settings = { server: "https://server.example", status: "已连接", version: "1.2.3", packaged: false };
  const context = vm.createContext({
    document, location: { hash: "#token" }, console, URL, Date, JSON, Error, Promise, Headers, FormData,
    window: { settingsNavigation: { init() {}, lock() {} } },
    Option: class Option { constructor(text, value) { this.text = text; this.value = value; } },
    navigator: { clipboard: { writeText: async () => {} } }, confirm,
    setInterval(callback) { interval = callback; },
    setTimeout() {}, clearTimeout() {},
    fetch: async (path, options) => {
      if (providerRequest && path.startsWith("/api/providers/")) {
        const result = await providerRequest(path.split("/").pop(), JSON.parse(options.body));
        return { ok: true, text: async () => JSON.stringify(result) };
      }
      if (path === "/api/settings") {
        settingsCalls++;
        if (settingsCalls === 1) throw new Error("temporarily unavailable");
        return { ok: true, text: async () => JSON.stringify(settings) };
      }
      if (path === "/api/wx/accounts") return { ok: true, text: async () => "[]" };
      if (path === "/api/devices") {
        deviceCalls++;
        return { ok: true, text: async () => JSON.stringify(deviceRows || [{ clientId: "browser", clientName: "Browser", deviceType: "desktop" }]) };
      }
      if (path.startsWith("/api/devices/") && options && options.method === "DELETE") {
        if (!deleteDevice) throw new Error(`unexpected ${path}`);
        try {
          const result = await deleteDevice(decodeURIComponent(path.slice("/api/devices/".length)));
          return { ok: true, text: async () => JSON.stringify(result || { ok: true }) };
        } catch (error) {
          return { ok: false, text: async () => JSON.stringify({ error: error.message || String(error) }) };
        }
      }
      throw new Error(`unexpected ${path}`);
    },
  });
  document.getElementById("login-form").hidden = true;
  for (const id of ["server", "version", "status", "devices"]) document.getElementById(id);
  vm.runInContext(readFileSync(new URL("./web/app.js", import.meta.url), "utf8"), context);
  return { context, document, elements, settings, poll: () => interval(), counts: () => ({ settingsCalls, deviceCalls }) };
}

test("agenthost polling after the first settings failure applies settings and restores devices", async () => {
  const harness = loadAgenthost();
  await flush();
  assert.equal(harness.elements.get("notice").hidden, false);
  assert.equal(harness.elements.get("server").value, "");
  await harness.poll();
  assert.equal(harness.elements.get("server").value, harness.settings.server);
  assert.equal(harness.elements.get("allow-file-management").checked, false);
  assert.equal(harness.elements.get("version").textContent, "1.2.3");
  assert.equal(harness.elements.get("status").textContent, "已连接");
  assert.equal(harness.elements.get("devices").children.length, 1);
  assert.equal(harness.elements.get("devices").children[0].children[1].children[0].textContent, "Browser");
  assert.deepEqual(harness.counts(), { settingsCalls: 2, deviceCalls: 1 });
  assert.equal(vm.runInContext("saved.server", harness.context), harness.settings.server);
});


test("agenthost provider deletion confirms the exact target and keeps the row until success", async () => {
  const providers = [{ id: "", name: "当前 Codex 配置" }, { id: "a", name: "同名供应商" }, { id: "b", name: "同名供应商" }];
  const confirmations = [];
  const deletions = [];
  let accept = false;
  let fail = true;
  const { context, document, elements } = loadAgenthost({
    confirm(message) {
      confirmations.push(message);
      return accept;
    },
    async providerRequest(operation, params) {
      if (operation === "catalog") return { providers };
      assert.equal(operation, "delete");
      deletions.push(params);
      if (fail) throw new Error("无法保存供应商设置");
      providers.splice(providers.findIndex(provider => provider.id === params.id), 1);
      return { deleted: true };
    },
  });
  vm.runInContext(readFileSync(new URL("./web/providers.js", import.meta.url), "utf8"), context);
  document.listeners.get("settings:view")({ detail: "providers" });
  await flush();
  const content = elements.get("provider-content");
  const click = button => button.listeners.get("click")();
  const manage = index => click(content.children[index + 1].children[1]);
  const deleteButton = () => content.children[0].children.find(button => button.textContent === "删除供应商");
  manage(0);
  assert.equal(deleteButton(), undefined);
  click(elements.get("provider-back"));
  await flush();
  manage(2);
  const remove = deleteButton();
  click(remove);
  assert.match(confirmations[0], /删除「同名供应商」/);
  assert.deepEqual(deletions, []);

  accept = true;
  click(remove);
  click(remove);
  await flush();
  assert.deepEqual(deletions, [{ id: "b" }]);
  assert.equal(elements.get("provider-status").textContent, "无法保存供应商设置");
  assert.equal(deleteButton(), remove);

  fail = false;
  click(remove);
  await flush();
  assert.deepEqual(deletions, [{ id: "b" }, { id: "b" }]);
  assert.equal(elements.get("provider-title").textContent, "供应商列表");
  assert.equal(elements.get("provider-status").textContent, "供应商已删除");
  assert.deepEqual(content.children.slice(1).map(row => row.children[0].children[0].textContent), ["当前 Codex 配置", "同名供应商"]);
});

test("agenthost retry countdown, Codex guidance, and transport hints render clearly", async () => {
  const harness = loadAgenthost();
  await flush();
  const { elements } = harness;
  const run = code => vm.runInContext(code, harness.context);

  assert.equal(run("formatRetryCountdown(1720000012000, 1720000000000)"), "约 12 秒后重试");
  assert.equal(run("formatRetryCountdown(1719999999500, 1720000000000)"), "即将重试");
  assert.equal(run("formatRetryCountdown(1720000000000 + 90000, 1720000000000)"), "约 1 分 30 秒后重试");
  assert.equal(run("formatRetryCountdown('not-a-date')"), "");

  run(`status({
    state: "degraded", status: "功能受限",
    error: "Codex 桌面版可能正在更新，Codex 组件暂时被占用；CodexRM 会自动重试，请稍候",
    nextRetryAt: new Date(Date.now() + 12000).toISOString()
  })`);
  assert.equal(elements.get("codex-status").hidden, false);
  assert.match(elements.get("codex-status").textContent, /Codex 桌面版更新或组件占用中/);
  assert.equal(elements.get("next-retry").hidden, false);
  assert.match(elements.get("next-retry").textContent, /约 \d+ 秒后重试/);
  assert.equal(elements.get("connection-error").textContent, "");
  assert.equal(elements.get("transport-hint").hidden, true);
  assert.equal(elements.get("devices-sync-hint").hidden, true);

  run(`status({
    state: "retrying", status: "等待重试",
    error: "连接服务器超时；请检查网络、防火墙和代理设置，稍后重试",
    nextRetryAt: new Date(Date.now() + 8000).toISOString()
  })`);
  assert.equal(elements.get("codex-status").hidden, true);
  assert.match(elements.get("connection-error").textContent, /超时/);
  assert.match(elements.get("next-retry").textContent, /秒后重试/);
  assert.equal(elements.get("transport-hint").hidden, false);
  assert.match(elements.get("transport-hint").textContent, /P2P/);
  assert.equal(elements.get("devices-sync-hint").hidden, true);

  run(`status({ state: "degraded", status: "功能受限", error: "未找到 Codex CLI（Codex 桌面版可能正在安装或更新）；CodexRM 会自动重试，也可通过 --codex 指定路径" })`);
  assert.equal(elements.get("codex-status").hidden, false);
  assert.match(elements.get("codex-status").textContent, /未找到 Codex CLI/);
  assert.equal(elements.get("next-retry").hidden, true);

  run(`status({ state: "connected", status: "已连接" })`);
  assert.equal(elements.get("codex-status").hidden, true);
  assert.equal(elements.get("next-retry").hidden, true);
  assert.equal(elements.get("transport-hint").hidden, false);
  assert.match(elements.get("transport-hint").textContent, /LAN \/ P2P 直连/);
  assert.equal(elements.get("devices-sync-hint").hidden, false);
  assert.match(elements.get("devices-sync-hint").textContent, /推送/);
});

test("agenthost device removal validates clientId and surfaces friendly Chinese errors", async () => {
  const invalidDeletes = [];
  let confirmCount = 0;
  const invalidHarness = loadAgenthost({
    deviceRows: [
      { clientId: "cli_bad id", clientName: "Bad", deviceType: "desktop" },
      { clientId: "", clientName: "Empty", deviceType: "desktop" },
    ],
    confirm: () => { confirmCount++; return true; },
    deleteDevice: async id => { invalidDeletes.push(id); return { ok: true }; },
  });
  await flush();
  await invalidHarness.poll();
  const invalidList = invalidHarness.elements.get("devices");
  assert.equal(invalidList.children.length, 2);
  invalidList.children[0].children[2].listeners.get("click")();
  invalidList.children[1].children[2].listeners.get("click")();
  assert.equal(confirmCount, 0);
  assert.deepEqual(invalidDeletes, []);
  assert.equal(invalidHarness.elements.get("notice").className, "toast error");
  assert.match(invalidHarness.elements.get("notice").textContent, /clientId/);

  const removedIds = [];
  const confirmations = [];
  let failRemove = true;
  const harness = loadAgenthost({
    confirm: message => { confirmations.push(message); return true; },
    deleteDevice: async id => {
      if (failRemove) throw new Error("HTTP 404");
      removedIds.push(id);
      return { ok: true };
    },
  });
  await flush();
  await harness.poll();
  const deviceList = harness.elements.get("devices");
  assert.equal(deviceList.children.length, 1);
  const removeButton = deviceList.children[0].children[2];

  removeButton.listeners.get("click")();
  await flush();
  assert.equal(confirmations.length, 1);
  assert.equal(harness.elements.get("notice").className, "toast error");
  assert.match(harness.elements.get("notice").textContent, /不存在/);
  assert.equal(deviceList.children.length, 1);
  assert.deepEqual(removedIds, []);

  failRemove = false;
  removeButton.listeners.get("click")();
  await flush();
  assert.deepEqual(removedIds, ["browser"]);
  assert.equal(harness.elements.get("notice").textContent, "设备授权已移除。");
  assert.deepEqual(harness.counts(), { settingsCalls: 2, deviceCalls: 2 });
});
