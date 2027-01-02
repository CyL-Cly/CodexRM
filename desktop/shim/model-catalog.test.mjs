import assert from "node:assert/strict";
import test from "node:test";
import { readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";
import "./model-catalog.js";

const api = globalThis.CodexRMModelCatalog;
const { COMPOSITE_PREFIX, encodeModelKey, isCompositeModelKey, decodeModelKey,
  normalizeReasoningEfforts, normalizeModelEntry, normalizeProviderEntry, normalizeCatalog,
  buildGroupedCatalog, mergeModelListResponse, resolveModelSelection, threadProviderId,
  isProviderSwitchRequired, createSelectionStore } = api;

const slug = "gpt-6.3-astra";
const model = (model, extra = {}) => ({ model, ...extra });
const provider = (id, name, models = [], extra = {}) => ({ id, name, runtimeId: "ccswitch_" + id, models, ...extra });
const current = (extra = {}) => provider("", "Native", [], {
  aliasOf: "a", runtimeId: "local", switchableRuntimeId: "local", ...extra,
});
const catalog = () => ({ providers: [
  current(), provider("a", "甲", [model(slug), model("saved")]),
  provider("b", "乙", [model(slug)]), provider("c", "丙", [model(slug)]),
] });
const native = () => ({ data: [model("first"), model(slug, {
  id: "native-id", displayName: "GPT-6.3 Astra", isDefault: true, inputModalities: ["text", "image"],
  supportedReasoningEfforts: ["medium", { reasoningEffort: "high", description: "More" }],
  defaultReasoningEffort: "high", showReasoningSummary: true,
})], nextCursor: "page-2" });
const defaults = grouped => grouped.flatItems.filter(item => item.isDefault).map(item => item.model);

test("classic script runs alone in a fresh VM and publishes only the frozen versioned API", () => {
  const context = {};
  runInNewContext(readFileSync(new URL("./model-catalog.js", import.meta.url), "utf8"), context);
  assert.deepEqual(Object.keys(context), ["CodexRMModelCatalog"]);
  const isolated = context.CodexRMModelCatalog;
  assert.ok(Object.isFrozen(isolated));
  assert.equal(isolated.version, 1);
  assert.equal(isolated.COMPOSITE_PREFIX, "crm-model:");
  assert.equal(isolated.buildGroupedCatalog(native(), catalog()).flatItems.length, 5);
  assert.equal(isolated.createSelectionStore().getDraft("one"), null);
});

test("keys round-trip trimmed IDs and literal prefix names without confusing providers", () => {
  assert.equal(encodeModelKey("a", "   "), "");
  assert.equal(encodeModelKey("", "  a/b:c d  "), "a/b:c d");
  assert.equal(encodeModelKey(" p/q ", " a:b % "), "crm-model:p%2Fq:a%3Ab%20%25");
  assert.equal(encodeModelKey("", "crm-model:x:y"), "crm-model::crm-model%3Ax%3Ay");
  for (const providerId of ["", "a :/ b", "供应商 中文/%", "constructor"]) {
    for (const name of [slug, "gpt / %:中文", "crm-model:", "crm-model:x:y", "crm-model::%"]) {
      const key = encodeModelKey(" " + providerId + " ", " " + name + " ");
      const isComposite = !!providerId || name.startsWith(COMPOSITE_PREFIX);
      assert.equal(isCompositeModelKey(key), isComposite);
      assert.deepEqual(decodeModelKey(key), { providerId, model: name, isComposite });
    }
  }
});

test("malformed prefixes, segment counts and URI escapes fall back to the complete literal value", () => {
  for (const value of [null, undefined, 42, "", "  bare  ", "xcrm-model:a:b", "CRM-model:a:b",
    "crm-model:", "crm-model::", "crm-model:a:", "crm-model:a", "crm-model:a:b:c",
    "crm-model:a:%", "crm-model:%ZZ:model", "crm-model:%E0%A4:x", "crm-model:a:%ED%A0%80"]) {
    assert.equal(isCompositeModelKey(value), false);
    assert.deepEqual(decodeModelKey(value), { providerId: "", model: String(value || "").trim(), isComposite: false });
  }
});

test("efforts keep the first occurrence and description, skip empty items and preserve names", () => {
  assert.deepEqual(normalizeReasoningEfforts([" low ", { effort: "medium", description: " Normal " },
    { reasoningEffort: "high", description: "High" }, "medium", { effort: "low", description: "Later" },
    {}, "", "   ", null, 1, { effort: " __proto__ " }]), [
    { reasoningEffort: "low", description: "" }, { reasoningEffort: "medium", description: "Normal" },
    { reasoningEffort: "high", description: "High" }, { reasoningEffort: "__proto__", description: "" },
  ]);
  for (const raw of [null, undefined, [], "high", {}]) assert.deepEqual(normalizeReasoningEfforts(raw), []);
});

test("model normalization accepts alternate field names, keeps optional metadata and rejects empty entries", () => {
  for (const raw of [null, undefined, false, [], {}, { id: " ", slug: " " }]) assert.equal(normalizeModelEntry(raw), null);
  const item = normalizeModelEntry({ slug: " raw ", display_name: " Model Name ", description: " note ",
    isDefault: 1, hidden: 0, default_reasoning_level: " high ", supported_reasoning_levels: [{ effort: "high" }],
    inputModalities: ["text"], upgrade: "next", availabilityNux: { message: "new" }, showReasoningSummary: false });
  assert.equal(item.id, "raw");
  assert.equal(item.model, "raw");
  assert.equal(item.displayName, "Model Name");
  assert.equal(item.description, "note");
  assert.equal(item.hidden, false);
  assert.equal(item.isDefault, true);
  assert.equal(item.defaultReasoningEffort, "high");
  assert.deepEqual(item.supportedReasoningEfforts, [{ reasoningEffort: "high", description: "" }]);
  assert.deepEqual(item.inputModalities, ["text"]);
  assert.equal(item.upgrade, "next");
  assert.deepEqual(item.availabilityNux, { message: "new" });
  assert.equal(item.showReasoningSummary, false);
  assert.equal(normalizeModelEntry({ id: "from-id", slug: "other" }).model, "from-id");
  assert.equal(normalizeModelEntry({ id: "alias", model: "raw" }).id, "alias");
});

test("empty and corrupt catalogs are safe, invalid providers cannot create an accidental native alias", () => {
  const empty = { providers: [], warnings: [], activeProviderId: "", nativeAliasOf: "", switchableRuntimeId: "" };
  for (const raw of [null, undefined, false, [], "bad", {}, { providers: {} },
    { providers: [null, 1, [], {}, { id: {} }], warnings: [null, {}, " "] }]) {
    assert.deepEqual(normalizeCatalog(raw), empty);
  }
  const raw = { providers: [current(), provider("a", "A", [null, {}], { unavailable: true })],
    warnings: ["  offline ", "", null] };
  assert.deepEqual(normalizeCatalog(raw), { ...empty, providers: raw.providers.map(normalizeProviderEntry),
    nativeAliasOf: "a", warnings: ["offline"], switchableRuntimeId: "local" });
  assert.equal(normalizeCatalog(catalog()).activeProviderId, "a");
  assert.equal(normalizeProviderEntry({ id: "official", runtimeId: " openai " }).official, true);
  assert.equal(normalizeProviderEntry({ id: "other", official: true }).official, false);
  assert.equal(normalizeProviderEntry({ id: "other", warning: 503 }).warning, "503");
});

test("malformed Unicode identifiers cannot break encoding or silently select the native route", () => {
  const bad = "\uD800";
  const good = "路由 🌏";
  const raw = { providers: [provider(bad, "Bad", [model(slug)]), provider(good, "Good", [model(bad), model(slug)])] };
  assert.deepEqual(buildGroupedCatalog([], raw).flatItems.map(item => item.model), [encodeModelKey(good, slug)]);
  assert.deepEqual(mergeModelListResponse(native(), { providers: [raw.providers[0]] }),
    mergeModelListResponse(native(), null));
  assert.equal(decodeModelKey(encodeModelKey(good, slug)).providerId, good);
  assert.equal(decodeModelKey({ toString: null }).model, "");
});

test("alias merges native list, native catalog and saved models while preserving the requested route", () => {
  const raw = catalog();
  raw.providers[0].models = [model("catalog-only"), model(slug)];
  const before = structuredClone(raw);
  for (const [options, route] of [[{}, ""], [{ threadProviderId: "" }, ""], [{ threadProviderId: "a" }, "a"],
    [{ threadProviderId: "b" }, "a"], [{ threadProviderId: "a", selectedProviderId: "" }, ""]]) {
    const grouped = buildGroupedCatalog(native(), raw, options);
    assert.equal(grouped.activeProviderId, "a");
    assert.equal(grouped.nativeAliasOf, "a");
    assert.equal(grouped.switchableRuntimeId, "local");
    assert.equal(grouped.hasExternalProviders, true);
    assert.deepEqual(grouped.groups.map(g => g.id), ["a", "b", "c"]);
    const active = grouped.groups[0];
    assert.deepEqual(active.models.map(item => item.model), ["first", slug, "catalog-only", "saved"]);
    for (const item of active.models) {
      assert.equal(item.codexrmProviderId, route);
      assert.equal(item.codexrmProviderName, "甲");
      assert.ok(item.codexrmIsActiveGroup);
      assert.equal(item.codexrmCompositeKey, item.codexrmRawModel);
    }
  }
  assert.deepEqual(raw, before);
});

test("three providers with one slug remain separately selectable and native capabilities win over alias data", () => {
  const raw = catalog();
  raw.providers[1].models[0] = model(slug, { displayName: "Saved", supportedReasoningEfforts: ["low"],
    defaultReasoningEffort: "low", inputModalities: ["text"], upgrade: "new" });
  const { flatItems } = buildGroupedCatalog(native(), raw, { threadProviderId: "a", labelStyle: "provider-model" });
  const shared = flatItems.filter(item => item.codexrmRawModel === slug);
  assert.deepEqual(shared.map(item => item.model), [slug, encodeModelKey("b", slug), encodeModelKey("c", slug)]);
  assert.deepEqual(shared.map(item => item.codexrmProviderId), ["a", "b", "c"]);
  assert.deepEqual(shared.map(item => item.displayName), ["GPT-6.3 Astra", "乙 · " + slug, "丙 · " + slug]);
  assert.equal(shared[0].description, "当前 · 甲");
  assert.deepEqual(shared[0].inputModalities, ["text", "image"]);
  assert.deepEqual(shared[0].supportedReasoningEfforts, [
    { reasoningEffort: "medium", description: "" }, { reasoningEffort: "high", description: "More" },
  ]);
  assert.equal(shared[0].defaultReasoningEffort, "high");
  assert.equal(shared[0].showReasoningSummary, true);
  assert.equal(shared[0].upgrade, "new");
  assert.equal(new Set(flatItems.map(item => item.id)).size, flatItems.length);
  assert.equal(new Set(flatItems.map(item => item.model)).size, flatItems.length);
  assert.ok(flatItems.every(item => item.id === item.model && item.model === item.codexrmCompositeKey));
});

test("a sparse native entry can take individual missing capabilities from its alias", () => {
  const raw = catalog();
  raw.providers[1].models[0] = model(slug, { displayName: "Astra", defaultReasoningEffort: "high",
    inputModalities: ["text", "image"], supportedReasoningEfforts: ["high"] });
  const [item] = buildGroupedCatalog([model(slug, { inputModalities: [] })], raw).flatItems;
  assert.equal(item.displayName, "Astra");
  assert.deepEqual(item.inputModalities, ["text", "image"]);
  assert.deepEqual(item.supportedReasoningEfforts, [{ reasoningEffort: "high", description: "" }]);
  assert.equal(item.defaultReasoningEffort, "high");
});

test("cached models with discovery warnings stay selectable, empty and unavailable groups retain warnings", () => {
  const warning = "在线模型列表暂不可用，显示 CCSwitch 已保存的模型";
  const raw = { warnings: [warning], providers: [
    provider("cached", "Cached", [model(slug), model("other", { description: "Model notes" })],
      { warning: " " + warning, notes: "Provider notes", source: "Source" }),
    provider("empty", "Empty", [], { warning: "offline" }),
    provider("disabled", "Disabled", [model(slug)], { unavailable: true, warning: "disabled" }),
  ] };
  const grouped = buildGroupedCatalog(null, raw);
  assert.deepEqual(grouped.warnings, [warning]);
  assert.deepEqual(grouped.groups.map(g => [g.warning, g.unavailable, g.models.length]),
    [[warning, false, 2], ["offline", false, 0], ["disabled", true, 0]]);
  assert.deepEqual(grouped.flatItems.map(item => item.description), ["Provider notes", "Model notes"]);
  assert.ok(grouped.flatItems.every(item => item.codexrmProviderId === "cached" && !item.codexrmIsActiveGroup));
  assert.deepEqual(defaults(grouped), [encodeModelKey("cached", slug)]);
});

test("a missing or unavailable alias leaves the native group intact and excludes unavailable models", () => {
  const raw = { providers: [current(), provider("a", "A", [model(slug)], { unavailable: true, warning: "offline" })] };
  const grouped = buildGroupedCatalog(native(), raw);
  assert.equal(grouped.activeProviderId, "");
  assert.deepEqual(grouped.groups.map(g => g.id), ["", "a"]);
  assert.deepEqual(grouped.groups[1].models, []);
  assert.deepEqual(grouped.flatItems.map(item => item.model), ["first", slug]);
  const standalone = buildGroupedCatalog(native(), null);
  assert.equal(standalone.hasExternalProviders, false);
  assert.deepEqual(standalone.flatItems.map(item => item.model), ["first", slug]);
  assert.deepEqual(buildGroupedCatalog([], null).flatItems, []);
});

test("exactly one default follows explicit provider and raw model, then native default, then first visible item", () => {
  const raw = catalog();
  raw.providers[2].models[0].isDefault = true;
  const selected = (id, name) => defaults(buildGroupedCatalog(native(), raw, { selectedProviderId: id, selectedModel: name }));
  assert.deepEqual(selected("b", slug), [encodeModelKey("b", slug)]);
  assert.deepEqual(selected("", "saved"), ["saved"]);
  assert.deepEqual(selected("a", "first"), ["first"]);
  assert.deepEqual(selected("unknown", slug), [slug]);
  assert.deepEqual(selected("c", "missing"), [slug]);
  assert.deepEqual(defaults(buildGroupedCatalog([model("first")], raw)), ["first"]);
  assert.deepEqual(defaults(buildGroupedCatalog([model("first", { isDefault: true }), model("second", { isDefault: true })],
    null)), ["first"]);
  assert.deepEqual(defaults(buildGroupedCatalog(null, { providers: [provider("empty", "Empty")] })), []);
});

test("an alias default cannot override the native provider default or the first visible item", () => {
  const raw = catalog();
  raw.providers[1].models[1].isDefault = true;
  const data = [model("first"), model(slug)];
  assert.deepEqual(defaults(buildGroupedCatalog(data, raw)), ["first"]);
  raw.providers[0].defaultModel = slug;
  assert.deepEqual(defaults(buildGroupedCatalog(data, raw)), [slug]);
  raw.providers[0].models = [model("first", { isDefault: true })];
  assert.deepEqual(defaults(buildGroupedCatalog(data, raw)), ["first"]);
  assert.deepEqual(defaults(buildGroupedCatalog(native(), raw)), [slug]);
});

test("hidden models are excluded by default and explicitly included entries are visible to the picker", () => {
  const resp = [model("secret", { hidden: true, isDefault: true }), model("public")];
  const raw = { providers: [current(), provider("a", "A", [model("secret")]),
    provider("b", "B", [model("external", { hidden: true })])] };
  const normal = buildGroupedCatalog(resp, raw);
  assert.deepEqual(defaults(normal), ["public"]);
  assert.deepEqual(normal.flatItems.map(item => item.model), ["public"]);
  const all = buildGroupedCatalog(resp, raw, { includeHidden: true });
  assert.deepEqual(all.flatItems.map(item => item.model), ["secret", "public", encodeModelKey("b", "external")]);
  assert.ok(all.flatItems.every(item => item.hidden === false));
  assert.deepEqual(defaults(all), ["secret"]);
});

test("native pagination survives absent and unusable catalogs, combined lists are complete", () => {
  const resp = native();
  for (const raw of [undefined, null, {}, { providers: [] }, { providers: [null, {}, { id: false }] }]) {
    assert.deepEqual(mergeModelListResponse(resp, raw), { data: resp.data.map(m => normalizeModelEntry(m)), nextCursor: "page-2" });
  }
  assert.deepEqual(mergeModelListResponse(null, null), { data: [], nextCursor: null });
  assert.deepEqual(mergeModelListResponse([{ id: slug }, null], null), { data: [normalizeModelEntry({ id: slug })], nextCursor: null });
  assert.equal(mergeModelListResponse({ data: [], nextCursor: "" }, null).nextCursor, "");
  const options = { selectedProviderId: "b", selectedModel: slug };
  assert.deepEqual(mergeModelListResponse(resp, catalog(), options),
    { data: buildGroupedCatalog(resp, catalog(), options).flatItems, nextCursor: null });
});

test("composite selections resolve without a catalog and never fall back to another provider with the same slug", () => {
  const key = encodeModelKey("供应 商/a:b", slug);
  const expected = { providerId: "供应 商/a:b", model: slug, compositeKey: key, providerName: "", matched: false };
  assert.deepEqual(resolveModelSelection(key, null, "b"), expected);
  assert.deepEqual(resolveModelSelection(key, buildGroupedCatalog(native(), catalog())), expected);
  const external = encodeModelKey("b", slug);
  const grouped = buildGroupedCatalog(native(), catalog());
  for (const source of [catalog(), normalizeCatalog(catalog()), grouped, { groups: grouped.groups },
    { flatItems: grouped.flatItems }, mergeModelListResponse(native(), catalog())]) {
    assert.deepEqual(resolveModelSelection(external, source, "c"), {
      providerId: "b", model: slug, compositeKey: external, providerName: "乙", matched: true,
    });
  }
});

test("bare selections prefer the fallback provider, retain native routing and do not guess unknown values", () => {
  const grouped = buildGroupedCatalog(native(), catalog(), { threadProviderId: "a" });
  for (const providerId of ["", "a"]) {
    assert.deepEqual(resolveModelSelection(slug, grouped, providerId),
      { providerId, model: slug, compositeKey: slug, providerName: "甲", matched: true });
  }
  assert.deepEqual(resolveModelSelection(slug, grouped, "c"),
    { providerId: "c", model: slug, compositeKey: encodeModelKey("c", slug), providerName: "丙", matched: true });
  assert.deepEqual(resolveModelSelection(" unknown ", grouped, "c"),
    { providerId: "c", model: "unknown", compositeKey: "unknown", providerName: "", matched: false });
  assert.deepEqual(resolveModelSelection("crm-model:x:%", null),
    { providerId: "", model: "crm-model:x:%", compositeKey: "crm-model:x:%", providerName: "", matched: false });
  const onlyExternal = { providers: [provider("b", "B", [model(slug)])] };
  assert.equal(resolveModelSelection(slug, onlyExternal).matched, false);
  assert.equal(resolveModelSelection(slug, onlyExternal, "b").matched, true);
  const combined = { ...normalizeCatalog(catalog()), ...grouped };
  assert.deepEqual(resolveModelSelection("first", combined),
    { providerId: "", model: "first", compositeKey: "first", providerName: "甲", matched: true });
});

test("literal composite names cannot collide with real keys, even when the external provider appears first", () => {
  const literal = encodeModelKey("b", slug);
  const raw = { providers: [provider("b", "B", [model(slug)]), current(), provider("a", "A", [model(literal)])] };
  for (const route of ["", "a"]) {
    const grouped = buildGroupedCatalog([model(literal)], raw, { threadProviderId: route });
    const escaped = encodeModelKey(route, literal);
    assert.deepEqual(grouped.flatItems.map(item => item.id), [literal, escaped]);
    assert.deepEqual(resolveModelSelection(escaped, grouped), {
      providerId: route, model: literal, compositeKey: escaped, providerName: "A", matched: true,
    });
    assert.deepEqual(resolveModelSelection(literal, grouped), {
      providerId: "b", model: slug, compositeKey: literal, providerName: "B", matched: true,
    });
  }
});

test("Map keys, repeated provider rows and repeated model IDs cannot collide or modify prototypes", () => {
  const injected = { model: "constructor", ["__proto__"]: { polluted: true }, constructor: "x", prototype: "x" };
  const raw = { providers: [
    provider("__proto__", "P", [injected, injected]), provider("__proto__", "P", [model("toString")]),
    provider("constructor", "C", [model("__proto__")]),
  ] };
  const grouped = buildGroupedCatalog([model("__proto__"), model("__proto__"), model("constructor")], raw);
  assert.deepEqual(grouped.flatItems.map(item => item.model), [
    "__proto__", "constructor", "crm-model:__proto__:constructor", "crm-model:__proto__:toString",
    "crm-model:constructor:__proto__",
  ]);
  for (const item of grouped.flatItems) {
    assert.equal(Object.getPrototypeOf(item), Object.prototype);
    for (const key of ["__proto__", "prototype", "constructor"]) assert.ok(!Object.hasOwn(item, key));
  }
  assert.equal({}.polluted, undefined);
  assert.equal(resolveModelSelection("constructor", grouped, "__proto__").providerName, "P");
});

test("thread provider prefers explicit routing, then runtime mapping, then the CCSwitch runtime itself", () => {
  for (const source of [catalog(), normalizeCatalog(catalog()), buildGroupedCatalog(native(), catalog())]) {
    assert.equal(threadProviderId(null, source), "");
    assert.equal(threadProviderId({ codexrmProvider: "b", modelProvider: "ccswitch_a" }, source), "b");
    assert.equal(threadProviderId({ modelProvider: "ccswitch_a" }, source), "a");
    assert.equal(threadProviderId({ modelProvider: "ccswitch_unknown" }, source), "ccswitch_unknown");
    assert.equal(threadProviderId({ modelProvider: "local" }, source), "");
    assert.equal(threadProviderId({ modelProvider: "other" }, source), "");
  }
  assert.equal(threadProviderId({ modelProvider: "ccswitch_b" }, null), "ccswitch_b");
  assert.equal(threadProviderId({ modelProvider: "runtime" },
    { providers: [provider("custom", "Custom", [], { runtimeId: "runtime" })] }), "custom");
});

test("switch decisions are the same for raw, normalized and grouped catalogs", () => {
  const raw = catalog();
  raw.providers.push(provider("official", "Official", [], { runtimeId: "openai" }),
    provider("disabled", "Disabled", [model(slug)], { unavailable: true }));
  for (const meta of [raw, normalizeCatalog(raw), buildGroupedCatalog(native(), raw)]) {
    const check = (thread, targetProviderId, currentProviderId, reason, required, canSwitch) =>
      assert.deepEqual(isProviderSwitchRequired(thread, targetProviderId, meta),
        { required, canSwitch, reason, currentProviderId, targetProviderId });
    check(null, "official", "", "draft", false, true);
    check({ modelProvider: "openai" }, "official", "official", "same-provider", false, true);
    check({ modelProvider: "local" }, "", "", "same-provider", false, true);
    check({ modelProvider: "ccswitch_a" }, "b", "a", "switch-endpoint", true, true);
    check({ modelProvider: "ccswitch_unknown" }, "b", "ccswitch_unknown", "switch-endpoint", true, true);
    check({ modelProvider: "local" }, "a", "", "switch-endpoint", true, true);
    check({ codexrmProvider: "c" }, "b", "c", "switch-endpoint", true, true);
    check({ codexrmProvider: "a" }, "official", "a", "target-not-switchable", true, false);
    check({ codexrmProvider: "b" }, "disabled", "b", "target-not-switchable", true, false);
    check({ modelProvider: "other" }, "b", "", "current-not-switchable", true, false);
    check({ modelProvider: "openai" }, "a", "official", "current-not-switchable", true, false);
    check({}, "b", "", "current-not-switchable", true, false);
  }
  assert.equal(isProviderSwitchRequired({}, "b", { providers: [provider("b", "B")] }).canSwitch, false);
});

test("selection store isolates devices, threads and drafts, including IDs that resemble object properties", () => {
  const store = createSelectionStore();
  const first = { providerId: "a", model: slug };
  const second = { providerId: "b", model: "other" };
  store.setDraft("one", first);
  store.setThread("one", "shared", second);
  store.setDraft("two", second);
  store.setThread("two", "shared", first);
  store.setThread("two", "other", second);
  store.setThread("__proto__", "constructor", first);
  assert.deepEqual(store.getDraft("one"), first);
  assert.deepEqual(store.getDraft("two"), second);
  assert.deepEqual(store.getThread("one", "shared"), second);
  assert.deepEqual(store.getThread("two", "shared"), first);
  assert.deepEqual(store.getThread("two", "other"), second);
  assert.deepEqual(store.getThread("__proto__", "constructor"), first);
  assert.equal(store.getThread("one", "other"), null);
  assert.equal(createSelectionStore().getDraft("one"), null);
  store.getDraft("one").model = "modified";
  assert.deepEqual(store.getDraft("one"), first);
  store.clearDraft("one");
  assert.equal(store.getDraft("one"), null);
  assert.deepEqual(store.getThread("one", "shared"), second);
  store.clearDevice("two");
  assert.equal(store.getDraft("two"), null);
  assert.equal(store.getThread("two", "shared"), null);
  assert.equal(store.getThread("two", "other"), null);
  assert.deepEqual(store.getThread("one", "shared"), second);
});
