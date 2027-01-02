// Classic script shared by the desktop bridge and the standalone catalog tests.
(() => {
  "use strict";

  const COMPOSITE_PREFIX = "crm-model:";
  const trim = value => typeof value === "string" ? value.trim() : "";
  const list = value => Array.isArray(value) ? value : [];
  const record = value => value && typeof value === "object" && !Array.isArray(value);
  // In Unicode mode this matches only unpaired surrogates, which URI encoding rejects.
  const wellFormed = value => !/[\uD800-\uDFFF]/u.test(value);
  const isProvider = raw => record(raw) && typeof raw.id === "string" && wellFormed(raw.id);

  function text(value) {
    try { return String(value || "").trim(); } catch { return ""; }
  }

  function encodeModelKey(providerId, model) {
    providerId = trim(providerId);
    model = trim(model);
    if (!model || !wellFormed(providerId) || !wellFormed(model)) return "";
    if (!providerId && !model.startsWith(COMPOSITE_PREFIX)) return model;
    return COMPOSITE_PREFIX + encodeURIComponent(providerId) + ":" + encodeURIComponent(model);
  }

  function parseCompositeKey(value) {
    if (typeof value !== "string" || !value.startsWith(COMPOSITE_PREFIX)) return null;
    const parts = value.slice(COMPOSITE_PREFIX.length).split(":");
    if (parts.length !== 2 || !parts[1]) return null;
    try {
      const providerId = decodeURIComponent(parts[0]);
      const model = decodeURIComponent(parts[1]);
      return model.trim() ? { providerId, model, isComposite: true } : null;
    } catch {
      return null;
    }
  }

  function isCompositeModelKey(value) {
    return !!parseCompositeKey(value);
  }

  function decodeModelKey(value) {
    return parseCompositeKey(value) || { providerId: "", model: text(value), isComposite: false };
  }

  function normalizeReasoningEfforts(raw) {
    const efforts = [];
    const seen = new Set();
    for (const item of list(raw)) {
      const reasoningEffort = trim(item) || trim(item?.reasoningEffort) || trim(item?.effort);
      if (!reasoningEffort || seen.has(reasoningEffort)) continue;
      seen.add(reasoningEffort);
      efforts.push({ reasoningEffort, description: trim(item?.description) });
    }
    return efforts;
  }

  function normalizeModelEntry(raw, providerMeta = {}) {
    if (!record(raw)) return null;
    const model = trim(raw.model) || trim(raw.id) || trim(raw.slug);
    if (!model || !wellFormed(model)) return null;
    // Retain optional Codex fields across protocol versions without copying prototype keys.
    const entry = { ...raw };
    for (const key of Object.keys(entry)) {
      if (key === "prototype" || Object.hasOwn(Object.prototype, key)) delete entry[key];
    }
    const modalities = raw.inputModalities ?? raw.input_modalities;
    if (Array.isArray(modalities)) entry.inputModalities = [...modalities];
    else delete entry.inputModalities;
    if (typeof providerMeta?.id === "string") {
      entry.codexrmProviderId = trim(providerMeta.id);
      entry.codexrmProviderName = trim(providerMeta.name);
    }
    return {
      ...entry, model, id: trim(raw.id) || model,
      displayName: trim(raw.displayName) || trim(raw.display_name) || model,
      description: trim(raw.description), isDefault: !!raw.isDefault, hidden: !!raw.hidden,
      defaultReasoningEffort: trim(raw.defaultReasoningEffort) || trim(raw.default_reasoning_level),
      supportedReasoningEfforts: normalizeReasoningEfforts(raw.supportedReasoningEfforts ??
        raw.supported_reasoning_efforts ?? raw.supported_reasoning_levels),
    };
  }

  function normalizeModels(raw) {
    return list(raw).map(item => normalizeModelEntry(item)).filter(Boolean);
  }

  function normalizeProviderEntry(raw) {
    if (!isProvider(raw)) return null;
    const id = trim(raw.id);
    const runtimeId = trim(raw.runtimeId);
    return {
      id, runtimeId, name: trim(raw.name) || id, notes: trim(raw.notes), source: trim(raw.source),
      aliasOf: trim(raw.aliasOf), switchableRuntimeId: trim(raw.switchableRuntimeId),
      defaultModel: trim(raw.defaultModel), warning: text(raw.warning),
      unavailable: !!raw.unavailable, official: runtimeId === "openai", models: normalizeModels(raw.models),
    };
  }

  function normalizeCatalog(rawCatalog) {
    const byId = new Map();
    for (const raw of list(rawCatalog?.providers)) {
      const provider = normalizeProviderEntry(raw);
      if (!provider) continue;
      const previous = byId.get(provider.id);
      if (!previous || (previous.unavailable && !provider.unavailable)) byId.set(provider.id, provider);
      else if (!provider.unavailable) previous.models.push(...provider.models);
    }
    const providers = [...byId.values()];
    const native = byId.get("");
    const nativeAliasOf = native?.aliasOf || "";
    const active = nativeAliasOf && byId.get(nativeAliasOf);
    return {
      providers, warnings: list(rawCatalog?.warnings).map(trim).filter(Boolean),
      activeProviderId: active && !active.unavailable ? active.id : "", nativeAliasOf,
      switchableRuntimeId: native?.switchableRuntimeId || trim(rawCatalog?.switchableRuntimeId),
    };
  }

  // Sources are ordered by preference. A missing native capability can still be
  // supplied by a saved model, independently of the route used by the thread.
  function mergeModels(...sources) {
    const models = new Map();
    for (const source of sources) {
      for (const model of source) {
        const prior = models.get(model.model);
        if (!prior) {
          models.set(model.model, model);
          continue;
        }
        const merged = { ...model, ...prior };
        if (prior.displayName === prior.model) merged.displayName = model.displayName;
        if (!prior.description) merged.description = model.description;
        if (!prior.defaultReasoningEffort) merged.defaultReasoningEffort = model.defaultReasoningEffort;
        if (!prior.supportedReasoningEfforts.length) merged.supportedReasoningEfforts = model.supportedReasoningEfforts;
        if (!prior.inputModalities?.length && model.inputModalities?.length) merged.inputModalities = model.inputModalities;
        models.set(model.model, merged);
      }
    }
    return [...models.values()];
  }

  function modelListItem(model, provider, routeProviderId, isActiveGroup) {
    // A literal prefix is reserved even before the other groups have been built.
    const key = isActiveGroup && !model.model.startsWith(COMPOSITE_PREFIX)
      ? model.model : encodeModelKey(routeProviderId, model.model);
    const name = provider.name;
    const description = isActiveGroup
      ? [name && `当前 · ${name}`, model.description || provider.notes].filter(Boolean).join(" · ")
      : model.description || provider.notes || provider.source;
    return {
      ...model, id: key, model: key, isDefault: false, hidden: false,
      displayName: isActiveGroup ? model.displayName : `${name} · ${model.displayName}`, description,
      codexrmProviderId: routeProviderId, codexrmProviderName: name, codexrmRawModel: model.model,
      codexrmCompositeKey: key, codexrmIsActiveGroup: isActiveGroup,
    };
  }

  const nativeModels = resp => normalizeModels(Array.isArray(resp) ? resp : resp?.data);

  function buildGroupedCatalog(nativeResp, catalogResp, options = {}) {
    const catalog = normalizeCatalog(catalogResp);
    const { providers, warnings, activeProviderId, nativeAliasOf, switchableRuntimeId } = catalog;
    const native = providers.find(p => !p.id);
    const active = activeProviderId && providers.find(p => p.id === activeProviderId);
    const models = nativeModels(nativeResp);
    if (!native && models.length) providers.unshift(normalizeProviderEntry({ id: "" }));
    const threadProvider = trim(options.threadProviderId);
    const selectedId = trim(options.selectedProviderId ?? threadProvider);
    const selectedModel = trim(options.selectedModel);
    const activeRoute = threadProvider && selectedId ? activeProviderId : "";
    // Resolve defaults before merging so an alias's own default cannot win.
    const visibleDefault = model => model.isDefault && (!model.hidden || options.includeHidden);
    const defaultModel = models.find(visibleDefault)?.model ||
      native?.models.find(visibleDefault)?.model || native?.defaultModel;
    const groups = [];
    const flatItems = [];
    let selected, nativeDefault;
    for (const source of providers) {
      if (source === active) continue;
      const isActiveGroup = !source.id;
      const provider = isActiveGroup && active ? active : source;
      const routeProviderId = isActiveGroup ? activeRoute : provider.id;
      const group = { ...provider, isActiveGroup, routeProviderId, models: [] };
      groups.push(group);
      if (provider.unavailable) continue;
      const entries = isActiveGroup
        ? mergeModels(models, source.unavailable ? [] : source.models, active ? active.models : [])
        : mergeModels(provider.models);
      const matchesProvider = selectedId === provider.id || (isActiveGroup && !selectedId);
      for (const model of entries) {
        if (model.hidden && !options.includeHidden) continue;
        const item = modelListItem(model, provider, routeProviderId, isActiveGroup);
        group.models.push(item);
        flatItems.push(item);
        if (matchesProvider && selectedModel === model.model) selected = item;
        if (isActiveGroup && model.model === defaultModel) nativeDefault = item;
      }
    }
    const preferred = selected || nativeDefault || flatItems[0];
    if (preferred) preferred.isDefault = true;
    return {
      groups, flatItems, warnings, activeProviderId, nativeAliasOf, switchableRuntimeId,
      hasExternalProviders: providers.some(p => !!p.id),
    };
  }

  function mergeModelListResponse(nativeResp, catalogResp, options = {}) {
    if (!list(catalogResp?.providers).some(isProvider)) {
      return { data: nativeModels(nativeResp), nextCursor: nativeResp?.nextCursor ?? null };
    }
    return { data: buildGroupedCatalog(nativeResp, catalogResp, options).flatItems, nextCursor: null };
  }

  function resolveModelSelection(modelValue, catalogMetaOrResp, fallbackProviderId = "") {
    const key = trim(modelValue);
    const decoded = decodeModelKey(key);
    const providerId = decoded.isComposite ? decoded.providerId : trim(fallbackProviderId);
    const { model } = decoded;
    let meta = catalogMetaOrResp;
    if (Array.isArray(meta?.providers) && !meta.flatItems && !meta.groups) {
      meta = buildGroupedCatalog(meta.data, meta);
    }
    const items = list(meta?.flatItems ?? meta?.data ?? list(meta?.groups).flatMap(group => list(group?.models)));
    const candidates = items.filter(item => (item?.codexrmRawModel ?? item?.model) === model);
    const match = candidates.find(item => item.codexrmProviderId === providerId) ||
      candidates.find(item => (item.codexrmIsActiveGroup || item.codexrmProviderId == null) &&
        (!decoded.isComposite || !providerId || providerId === meta?.activeProviderId));
    return {
      providerId, model, compositeKey: decoded.isComposite ? key : match?.codexrmCompositeKey || key,
      providerName: match?.codexrmProviderName || "", matched: !!match,
    };
  }

  const providerList = meta => list(meta?.providers ?? meta?.groups);

  function threadProviderId(thread, catalogMetaOrResp) {
    const explicit = trim(thread?.codexrmProvider);
    if (explicit) return explicit;
    const runtimeId = trim(thread?.modelProvider);
    if (!runtimeId) return "";
    const provider = providerList(catalogMetaOrResp).find(p => trim(p?.runtimeId) === runtimeId);
    return trim(provider?.id) || (runtimeId.startsWith("ccswitch_") ? runtimeId : "");
  }

  function isProviderSwitchRequired(thread, targetProviderId, catalogMetaOrResp) {
    targetProviderId = trim(targetProviderId);
    const currentProviderId = threadProviderId(thread, catalogMetaOrResp);
    const result = (required, canSwitch, reason) =>
      ({ required, canSwitch, reason, currentProviderId, targetProviderId });
    if (!thread) return result(false, true, "draft");
    if (currentProviderId === targetProviderId) return result(false, true, "same-provider");
    const providers = providerList(catalogMetaOrResp);
    const target = providers.find(p => p && trim(p.id) === targetProviderId);
    if (!target || target.unavailable || target.official || trim(target.runtimeId) === "openai") {
      return result(true, false, "target-not-switchable");
    }
    const runtimeId = trim(thread.modelProvider);
    const switchableRuntimeId = trim(catalogMetaOrResp?.switchableRuntimeId) ||
      trim(providers.find(p => p?.id === "")?.switchableRuntimeId);
    const switchable = trim(thread.codexrmProvider) || runtimeId.startsWith("ccswitch_") ||
      (runtimeId && runtimeId === switchableRuntimeId);
    if (switchable && trim(target.runtimeId).startsWith("ccswitch_")) return result(true, true, "switch-endpoint");
    return result(true, false, "current-not-switchable");
  }

  function createSelectionStore() {
    const drafts = new Map();
    const threads = new Map();
    const copy = selection => selection == null ? null : { ...selection };
    return {
      getDraft: deviceId => copy(drafts.get(deviceId)),
      setDraft(deviceId, selection) { drafts.set(deviceId, copy(selection)); },
      clearDraft(deviceId) { drafts.delete(deviceId); },
      getThread: (deviceId, threadId) => copy(threads.get(deviceId)?.get(threadId)),
      setThread(deviceId, threadId, selection) {
        if (!threads.has(deviceId)) threads.set(deviceId, new Map());
        threads.get(deviceId).set(threadId, copy(selection));
      },
      clearDevice(deviceId) {
        drafts.delete(deviceId);
        threads.delete(deviceId);
      },
    };
  }

  globalThis.CodexRMModelCatalog = Object.freeze({
    version: 1, COMPOSITE_PREFIX, encodeModelKey, isCompositeModelKey, decodeModelKey,
    normalizeReasoningEfforts, normalizeModelEntry, normalizeProviderEntry, normalizeCatalog,
    buildGroupedCatalog, mergeModelListResponse, resolveModelSelection, threadProviderId,
    isProviderSwitchRequired, createSelectionStore,
  });
})();
