// Classic script shared by the desktop bridge and the standalone catalog tests.
(() => {
  "use strict";

  const GLOBAL_KEYS = Object.freeze({
    LOCAL_PROJECTS: "local-projects",
    REMOTE_PROJECTS: "remote-projects",
    SELECTED_PROJECT: "selected-project",
    THREAD_PROJECT_ASSIGNMENTS: "thread-project-assignments",
    PROJECTLESS_THREAD_IDS: "projectless-thread-ids",
    PROJECT_APPEARANCES: "project-appearances",
    PROJECT_ORDER: "project-order",
    PINNED_PROJECT_IDS: "pinned-project-ids",
    SIDEBAR_PROJECT_THREAD_ORDERS: "sidebar-project-thread-orders",
    THREAD_WORKSPACE_ROOT_HINTS: "thread-workspace-root-hints",
    THREAD_PROJECTLESS_OUTPUT_DIRECTORIES: "thread-projectless-output-directories",
  });
  const K = GLOBAL_KEYS;
  const keys = new Set(Object.values(K));
  const DEFAULT_SIDEBAR_ATOMS = Object.freeze({
    "flat-project-sidebar-preferences-v1": Object.freeze({
      initialized: true, mode: "project", chatSortMode: "updated_at", projectSortMode: "updated_at",
    }),
    "sidebar-project-list-expanded-v1": true,
    "sidebar-collapsed-sections-v1": Object.freeze({ pinned: false, threads: false, chats: false, cloud: false }),
    "sidebar-visible-recents-sections": Object.freeze({ pinned: true, projects: Object.freeze({ codex: true }) }),
    "sidebar-project-filters:codex": Object.freeze({ codex: true, chatgpt: true }),
  });

  const isString = value => typeof value === "string";
  const isId = value => isString(value) && value.length > 0 && !Object.hasOwn(Object.prototype, value);
  const strings = value => Array.isArray(value) && value.every(isString);
  const list = value => Array.isArray(value) ? value : [];
  const ids = value => [...new Set(list(value).filter(isId))];
  const record = value => value && typeof value === "object" && !Array.isArray(value) ? value : {};
  const trim = value => isString(value) ? value.trim() : "";
  const copy = value => value == null ? value : JSON.parse(JSON.stringify(value));
  const ok = () => ({ success: true });
  const stripExtended = path => /^[\\/]{2}\?[\\/](?:UNC[\\/]|[a-z]:[\\/])/i.test(path)
    ? path.slice(4).replace(/^UNC[\\/]/i, "\\\\") : path;

  // Keep this separate from filesystem comparison. The sidebar uses the literal
  // separators (including trailing slashes) to count unique canonical aliases.
  function officialPathKey(raw) {
    const path = stripExtended(isString(raw) ? raw : "").replace(/\\/g, "/").toLowerCase();
    const wsl = path.match(/^\/\/(?:wsl\$|wsl\.localhost)\/[^/]+(?:\/(.*))?$/);
    if (wsl) return "/" + (wsl[1] || "");
    const drive = path.match(/^\/?([a-z]):(?:\/(.*))?$/);
    return drive ? "/mnt/" + drive[1] + (drive[2] ? "/" + drive[2] : "") : path;
  }

  function cleanDisplayPath(raw) {
    const source = stripExtended(trim(raw));
    const path = source.replace(/\\/g, "/");
    const drive = path.match(/^\/?([a-z]:)(?:\/+|$)/i);
    const unc = /^\/\/[^/]/.test(path) || (source.startsWith("\\\\") && /[^/]/.test(path));
    const absolute = !!drive || path.startsWith("/");
    const parts = [];
    const rest = drive ? path.slice(drive[0].length) : path;
    for (const segment of rest.split("/")) {
      if (!segment || segment === ".") continue;
      if (segment === "..") {
        // Never walk above a drive, a POSIX root, or the server/share pair.
        if (parts.length > (unc ? 2 : 0) && parts.at(-1) !== "..") parts.pop();
        else if (!absolute) parts.push(segment);
      } else parts.push(segment);
    }
    if (drive) return drive[1] + "\\" + parts.join("\\");
    if (unc) return "\\\\" + parts.join("\\");
    return (absolute ? "/" : "") + parts.join("/");
  }

  function comparableProjectPath(raw) {
    const path = cleanDisplayPath(raw);
    return /^(?:[a-z]:\\|\\\\|\/mnt\/[a-z](?:\/|$))/i.test(path) ? officialPathKey(path) : path;
  }

  function isProjectlessCwd(raw) {
    const p = trim(raw);
    return p === "" || p === "~";
  }

  function projectDisplayName(rawPath, explicitName) {
    const path = cleanDisplayPath(rawPath);
    return trim(explicitName) || path.split(/[\\/]/).at(-1) || path;
  }

  function makeProjectId(deviceId, comparableKey) {
    // FNV-1a over both bytes of each UTF-16 code unit, with unambiguous framing.
    const input = JSON.stringify([deviceId, comparableKey]);
    let hash = 0xcbf29ce484222325n;
    for (let i = 0; i < input.length; i++) {
      const code = input.charCodeAt(i);
      hash = BigInt.asUintN(64, (hash ^ BigInt(code & 255)) * 0x100000001b3n);
      hash = BigInt.asUintN(64, (hash ^ BigInt(code >>> 8)) * 0x100000001b3n);
    }
    return "crm-proj-" + hash.toString(16).padStart(16, "0");
  }

  const colors = new Set(["black", "blue", "green", "orange", "pink", "purple", "red", "yellow"]);
  const icons = new Set([
    "folder", "currency-dollar", "book", "graduation-cap", "edit", "writing", "function", "terminal",
    "music", "popcorn", "customize", "palette", "stethoscope", "health", "lotus", "suitcase",
    "bar-chart", "kettlebell", "dumbbell", "logs", "scale", "desk-globe", "plane", "globe",
    "wrench", "paw", "flask", "brain", "heart", "plant",
  ]);
  const oldIcons = {
    "balancing-scale": "scale", building: "folder", bug: "folder", cat: "paw", code: "function",
    "code-brackets": "function", cube: "folder", gift: "folder", "globe-spin": "desk-globe",
    graduation: "graduation-cap", lightbulb: "brain", lightning: "folder", lite: "lotus",
    network: "brain", notebook: "logs", openai: "folder", pencil: "edit", pens: "customize",
    pointer: "folder", presentation: "bar-chart", puzzle: "customize", search: "globe",
    star: "folder", target: "folder", waveform: "music",
  };

  function validateAppearance(raw) {
    if (!colors.has(raw?.color)) return null;
    const { color, marker } = raw;
    if (marker?.kind === "emoji" && isString(marker.emoji) && marker.emoji.length) {
      return { color, marker: { kind: "emoji", emoji: marker.emoji } };
    }
    if (marker?.kind !== "icon" || !isString(marker.icon)) return null;
    const icon = oldIcons[marker.icon] ?? marker.icon;
    return icons.has(icon) ? { color, marker: { kind: "icon", icon } } : null;
  }

  function validateThreadOrder(raw) {
    if (!strings(raw?.threadIds)) return null;
    const result = { threadIds: [...raw.threadIds] };
    if (raw.sortKey !== undefined) {
      if (!["created_at", "updated_at"].includes(raw.sortKey)) return null;
      result.sortKey = raw.sortKey;
    }
    return result;
  }

  const catalogId = entry => entry?.threadId ?? entry?.id;

  function filterCatalogEntries(entries, filter) {
    const f = record(filter);
    const values = new Set(list(f.cwdValues).filter(isString).map(comparableProjectPath));
    const prefixes = list(f.cwdPrefixes).map(comparableProjectPath).filter(Boolean);
    const include = new Set(ids(f.includeThreadIds));
    const exclude = new Set(ids(f.excludeThreadIds));
    const sourceKinds = new Set(list(f.sourceKinds));
    const modelProviders = new Set(list(f.modelProviders));
    const scoped = Array.isArray(f.cwdValues) || Array.isArray(f.cwdPrefixes) || include.size > 0;
    return list(entries).filter(entry => {
      const id = catalogId(entry);
      if (!isId(id) || exclude.has(id)) return false;
      if (typeof f.archived === "boolean" && !!entry.archived !== f.archived) return false;
      if (sourceKinds.size && !sourceKinds.has(entry.sourceKind)) return false;
      if (modelProviders.size && !modelProviders.has(entry.modelProvider)) return false;
      if (!scoped || include.has(id)) return true;
      const path = comparableProjectPath(entry.cwd);
      return values.has(path) || prefixes.some(prefix =>
        path === prefix || path.startsWith(prefix === "/" ? "/" : prefix + "/"));
    });
  }

  const CATALOG_CURSOR_PREFIX = "crm-cat:v1:";
  const catalogCursorPattern = new RegExp("^" + CATALOG_CURSOR_PREFIX + "(\\d+)$");
  const finite = value => Number.isFinite(value) ? value : undefined;
  const sourceRecencySec = entry =>
    finite(entry.sourceRecencyAt) ?? finite(entry.sourceUpdatedAt) ?? finite(entry.sourceCreatedAt);

  // Without source timestamps, deduplicate by local update time even when activity differs.
  function revisionSec(entry) {
    return sourceRecencySec(entry) ?? (finite(entry.updatedAt) ?? 0) / 1000;
  }

  function recencySec(entry) {
    return sourceRecencySec(entry) ??
      (finite(entry.recencyAt) ?? finite(entry.updatedAt) ?? finite(entry.createdAt) ?? 0) / 1000;
  }

  function createdAtSec(entry) {
    return finite(entry.sourceCreatedAt) ?? finite(entry.sourceUpdatedAt) ??
      (finite(entry.createdAt) ?? finite(entry.updatedAt) ?? 0) / 1000;
  }

  function queryCatalogEntries(entries, options = {}) {
    const { filter = {}, sortKey = "updated_at", cursor = null, limit } = record(options);
    const latest = new Map();
    for (const entry of list(entries)) {
      const id = catalogId(entry);
      if (!isId(id)) continue;
      const previous = latest.get(id);
      if (!previous || revisionSec(entry) >= revisionSec(previous)) latest.set(id, entry);
    }

    const sorted = filterCatalogEntries([...latest.values()], filter);
    const total = sorted.length;
    let offset = 0;
    if (cursor != null && cursor !== "") {
      const match = isString(cursor) && catalogCursorPattern.exec(cursor);
      offset = match ? Number(match[1]) : NaN;
      if (!Number.isSafeInteger(offset)) {
        return { entries: [], nextCursor: null, hasSourceMore: false, total, invalidCursor: true };
      }
    }

    const [primary, secondary] = sortKey === "created_at" ? [createdAtSec, recencySec] : [recencySec, createdAtSec];
    sorted.sort((a, b) => primary(b) - primary(a) || secondary(b) - secondary(a) ||
      String(a.hostId || "").localeCompare(String(b.hostId || "")) || catalogId(a).localeCompare(catalogId(b)));

    const safeLimit = Number.isFinite(limit) ? Math.max(1, Math.min(1000, Math.trunc(limit))) : 50;
    const end = offset + safeLimit;
    const hasSourceMore = end < total;
    return {
      entries: sorted.slice(offset, end), nextCursor: hasSourceMore ? CATALOG_CURSOR_PREFIX + end : null,
      hasSourceMore, total,
    };
  }

  function validMap(raw, validate, allowCleared = false) {
    const result = {};
    for (const [id, value] of Object.entries(record(raw))) {
      if (!isId(id)) continue;
      const parsed = validate(value);
      if (parsed != null || (allowCleared && value === null)) result[id] = parsed;
    }
    return result;
  }

  function localProject(raw) {
    if (!isId(raw?.id) || !isString(raw.name) || !strings(raw.rootPaths) ||
        !Number.isFinite(raw.createdAt) || !Number.isFinite(raw.updatedAt)) return null;
    const { id, name, rootPaths, createdAt, updatedAt } = raw;
    const project = { id, name, rootPaths: [...rootPaths], createdAt, updatedAt };
    for (const field of ["chatGptBacking", "retiredChatGptBacking", "chatGptBackingCreation"]) {
      const link = raw[field];
      if (!isId(link?.accountId) || !isId(link.userId)) continue;
      const { accountId, userId, projectId, state } = link;
      if (field === "chatGptBackingCreation") {
        if (state === "requested") project[field] = { accountId, userId, state };
      } else if (isString(projectId) && projectId.startsWith("g-p-")) {
        project[field] = { accountId, userId, projectId };
      }
    }
    if (raw.chatGptBackingRecoveryPending === true) project.chatGptBackingRecoveryPending = true;
    return project;
  }

  function localProjects(raw) {
    const projects = {};
    for (const item of Object.values(record(raw))) {
      const project = localProject(item);
      if (project) projects[project.id] = project;
    }
    return projects;
  }

  function remoteProject(raw) {
    if (!isId(raw?.id) || !isId(raw.hostId) || !isString(raw.remotePath) || !isString(raw.label)) return null;
    const { id, hostId, remotePath, label } = raw;
    return { id, hostId, remotePath, label };
  }

  function assignment(raw) {
    if (!isId(raw?.projectId) || !["local", "remote"].includes(raw.projectKind)) return null;
    const { projectKind, projectId, projectOrigin, hostId } = raw;
    const result = { projectKind, projectId };
    if (projectKind === "local" && projectOrigin !== undefined) {
      if (projectOrigin !== "chatgpt") return null;
      result.projectOrigin = projectOrigin;
    }
    if (projectKind === "remote" && hostId !== undefined) {
      if (!isString(hostId)) return null;
      result.hostId = hostId;
    }
    return result;
  }

  function selection(raw) {
    return isId(raw?.projectId) && ["local", "remote"].includes(raw.type)
      ? { type: raw.type, projectId: raw.projectId } : null;
  }

  function parseRemote(raw) {
    const source = record(raw);
    return {
      localProjects: localProjects(source.localProjects),
      projectOrder: ids(source.projectOrder),
      pinnedProjectIds: ids(source.pinnedProjectIds),
      projectAppearances: validMap(source.projectAppearances, validateAppearance),
      sidebarProjectThreadOrders: validMap(source.sidebarProjectThreadOrders, validateThreadOrder),
      threadProjectAssignments: validMap(source.threadProjectAssignments, assignment),
      projectlessThreadIds: ids(source.projectlessThreadIds),
      threadWorkspaceRootHints: validMap(source.threadWorkspaceRootHints, pathValue),
      threadProjectlessOutputDirectories: validMap(source.threadProjectlessOutputDirectories, pathValue),
    };
  }

  function workspacePaths(raw) {
    const paths = Array.isArray(raw) ? raw : raw?.workspaces ?? raw?.roots ?? raw?.paths ?? raw?.workspaceRoots;
    return [...new Set(list(paths).map(item => cleanDisplayPath(isString(item) ? item : item?.path ?? item?.cwd ?? item?.rootPath))
      .filter(path => !isProjectlessCwd(path)))];
  }

  function insertBefore(items, id, before) {
    if (id === before && items.includes(id)) return items;
    const next = items.filter(item => item !== id);
    const index = next.indexOf(before);
    next.splice(index < 0 ? next.length : index, 0, id);
    return next;
  }

  function linkedOrder(previous, change) {
    if (change?.type === "prepend" && isId(change.key)) {
      return change.ifMissing && previous.includes(change.key) ? previous
        : [change.key, ...previous.filter(key => key !== change.key)];
    }
    if (change?.type === "replace" && isId(change.key) && isId(change.previousKey)) {
      return change.key === change.previousKey || !previous.includes(change.previousKey) ? previous
        : previous.filter(key => key !== change.key).map(key => key === change.previousKey ? change.key : key);
    }
    if (change?.type !== "reorder" || !strings(change.visibleKeys) || !strings(change.nextKeys)) {
      throw new TypeError("Invalid linked project order change");
    }
    const visible = new Set(change.visibleKeys);
    const next = change.nextKeys;
    if (visible.size !== change.visibleKeys.length || new Set(next).size !== next.length ||
        visible.size !== next.length || next.some(key => !key || !visible.has(key))) {
      throw new Error("Reordering must preserve visible threads");
    }
    let index = 0;
    return [...new Set([...previous, ...visible])].map(key => visible.has(key) ? next[index++] : key);
  }

  const getStorageKey = deviceId => "codexrm:projects:v1:" + deviceId;
  const pathValue = value => isString(value) ? value : null;

  function mergeRemoteHints(p) {
    const removed = new Set(p.removedProjectlessHintIds);
    for (const [id, value] of Object.entries(p.snapshot.threadWorkspaceRootHints || {})) {
      if (!removed.has(id) && !Object.hasOwn(p.threadWorkspaceRootHints, id)) p.threadWorkspaceRootHints[id] = value;
    }
    for (const [id, value] of Object.entries(p.snapshot.threadProjectlessOutputDirectories || {})) {
      if (!removed.has(id) && !Object.hasOwn(p.threadProjectlessOutputDirectories, id)) {
        p.threadProjectlessOutputDirectories[id] = value;
      }
    }
  }

  function parseStorage(deviceId, raw) {
    if (isString(raw)) {
      try { raw = JSON.parse(raw); } catch { raw = {}; }
    }
    let p = record(raw);
    if ((p.deviceId != null && p.deviceId !== deviceId) || (p.version != null && p.version !== 1)) p = {};
    const sections = [];
    const seenSectionIds = new Set();
    const taken = new Set();
    for (const item of list(p.sections)) {
      if (!isId(item?.id) || !trim(item.name) || seenSectionIds.has(item.id)) continue;
      seenSectionIds.add(item.id);
      const threadIds = ids(item.threadIds).filter(id => !taken.has(id) && taken.add(id));
      sections.push({ id: item.id, name: trim(item.name), threadIds });
    }
    return {
      version: 1, deviceId,
      localProjects: localProjects(p.localProjects),
      explicitProjectIds: ids(p.explicitProjectIds ?? Object.keys(record(p.localProjects))),
      removedProjectIds: ids(p.removedProjectIds),
      removedRoots: validMap(p.removedRoots, roots => strings(roots) ? [...roots] : null),
      snapshot: parseRemote(p.snapshot),
      workspaces: workspacePaths(p.workspaces),
      threadCwds: validMap(p.threadCwds, pathValue),
      manualAssignments: validMap(p.manualAssignments ?? p.assignments, assignment, true),
      manualProjectlessIds: ids(p.manualProjectlessIds ?? p.projectlessThreadIds),
      clearedProjectlessIds: ids(p.clearedProjectlessIds),
      membershipHosts: validMap(p.membershipHosts, pathValue),
      threadWorkspaceRootHints: validMap(p.threadWorkspaceRootHints, pathValue),
      threadProjectlessOutputDirectories: validMap(p.threadProjectlessOutputDirectories, pathValue),
      removedProjectlessHintIds: ids(p.removedProjectlessHintIds),
      remoteProjects: list(p.remoteProjects).map(remoteProject).filter(Boolean),
      selectedProject: selection(p.selectedProject),
      projectOrder: strings(p.projectOrder) ? ids(p.projectOrder) : null,
      pinnedProjectIds: strings(p.pinnedProjectIds) ? ids(p.pinnedProjectIds) : null,
      projectAppearances: validMap(p.projectAppearances, validateAppearance, true),
      sidebarProjectThreadOrders: validMap(p.sidebarProjectThreadOrders, validateThreadOrder, true),
      pinnedThreadIds: ids(p.pinnedThreadIds), unpinnedThreadIds: ids(p.unpinnedThreadIds),
      sections,
    };
  }

  function overlay(base, changes, removed) {
    const result = { ...base, ...changes };
    for (const [key, value] of Object.entries(result)) {
      if (value == null || removed.has(key)) delete result[key];
    }
    return result;
  }

  // Keep the inputs of the three layers separate. A late snapshot must be able
  // to replace provisional cwd groups, including ones from earlier pages.
  function reconcile(context, now) {
    const { data: p, deviceId } = context;
    const remote = p.snapshot;
    const removed = new Set(p.removedProjectIds);
    const blocked = new Set(Object.values(p.removedRoots).flat().map(comparableProjectPath));
    const explicit = new Set(p.explicitProjectIds);
    const projects = {};
    const index = new Map();
    function add(project) {
      if (!project || removed.has(project.id) || projects[project.id]) return;
      projects[project.id] = project;
      for (const [position, root] of project.rootPaths.entries()) {
        const key = comparableProjectPath(root);
        if (!key || isProjectlessCwd(key)) continue;
        const prior = index.get(key);
        // Match the native tie-breaker within a priority layer.
        const rank = (explicit.has(project.id) ? 4 : 0) + (project.rootPaths.length === 1 ? 2 : 0) + (position === 0 ? 1 : 0);
        if (!prior || rank > prior.rank || (rank === prior.rank &&
            (project.createdAt < prior.project.createdAt || (project.createdAt === prior.project.createdAt &&
            project.id.localeCompare(prior.project.id) > 0)))) index.set(key, { project, rank });
      }
    }
    for (const id of explicit) add(p.localProjects[id]);
    for (const project of Object.values(remote.localProjects)) add(project);

    function infer(path) {
      if (isProjectlessCwd(path)) return null;
      const display = cleanDisplayPath(path);
      const key = comparableProjectPath(display);
      if (!key || isProjectlessCwd(display)) return null;
      if (index.has(key)) return index.get(key).project;
      if (blocked.has(key)) return null;
      const id = makeProjectId(deviceId, key);
      if (removed.has(id) || projects[id]) return null;
      const previous = p.localProjects[id];
      const time = previous?.createdAt ?? now();
      add(previous && comparableProjectPath(previous.rootPaths[0]) === key ? previous : {
        id, name: projectDisplayName(display), rootPaths: [display], createdAt: time, updatedAt: time,
      });
      return projects[id];
    }
    for (const path of p.workspaces) infer(path);

    const assignments = {};
    const projectless = new Set(remote.projectlessThreadIds);
    for (const id of p.clearedProjectlessIds) projectless.delete(id);
    for (const [id, value] of Object.entries(remote.threadProjectAssignments)) {
      if (projectless.has(id) || removed.has(value.projectId)) continue;
      if (value.projectKind === "remote" || projects[value.projectId]) assignments[id] = value;
    }
    for (const [id, value] of Object.entries(p.manualAssignments)) {
      projectless.delete(id);
      if (value && !removed.has(value.projectId)) assignments[id] = value;
      else delete assignments[id];
    }
    for (const id of p.manualProjectlessIds) {
      delete assignments[id];
      projectless.add(id);
    }
    for (const [id, path] of Object.entries(p.threadCwds)) {
      if (projectless.has(id) || assignments[id] || Object.hasOwn(p.manualAssignments, id)) continue;
      const project = infer(path);
      if (project) assignments[id] = { projectKind: "local", projectId: project.id };
    }

    p.localProjects = projects;
    // Omitted IDs sort ahead of explicitly ordered ones in MnrL.l. Preserve
    // partial orders and an intentional empty order exactly as written.
    const order = p.projectOrder ?? (remote.projectOrder.length ? remote.projectOrder
      : [...Object.keys(projects), ...p.remoteProjects.map(project => project.id)]);
    context.index = index;
    context.globals = {
      [K.LOCAL_PROJECTS]: projects,
      [K.REMOTE_PROJECTS]: p.remoteProjects,
      [K.SELECTED_PROJECT]: p.selectedProject,
      [K.THREAD_PROJECT_ASSIGNMENTS]: assignments,
      [K.PROJECTLESS_THREAD_IDS]: [...projectless],
      [K.PROJECT_APPEARANCES]: overlay(remote.projectAppearances, p.projectAppearances, removed),
      [K.PROJECT_ORDER]: order.filter(id => !removed.has(id)),
      [K.PINNED_PROJECT_IDS]: (p.pinnedProjectIds ?? remote.pinnedProjectIds).filter(id => !removed.has(id)),
      [K.SIDEBAR_PROJECT_THREAD_ORDERS]: overlay(remote.sidebarProjectThreadOrders, p.sidebarProjectThreadOrders, removed),
      [K.THREAD_WORKSPACE_ROOT_HINTS]: p.threadWorkspaceRootHints,
      [K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES]: p.threadProjectlessOutputDirectories,
    };
  }

  function createProjectStore(deps = {}) {
    const devices = new Map();
    let activeId = "";
    let revision = 0;

    function call(name, ...args) {
      try {
        const result = deps[name]?.(...args);
        if (result && typeof result.then === "function") return Promise.resolve(result).catch(() => undefined);
        return result;
      } catch { return undefined; }
    }

    function now() {
      const value = call("now");
      return Number.isFinite(value) ? value : Date.now();
    }

    function currentId(requested) {
      const value = deps.getDeviceId ? call("getDeviceId") : requested ?? activeId;
      const id = isString(value) ? value : "";
      if (id !== activeId) {
        activeId = id;
        revision++;
      }
      return id;
    }

    function loadPersistedSnapshot(deviceId, obj) {
      const data = parseStorage(deviceId, obj);
      mergeRemoteHints(data);
      const context = { deviceId, data };
      reconcile(context, now);
      devices.set(deviceId, context);
      return copy(data);
    }

    function current(requested) {
      const deviceId = currentId(requested);
      if (!devices.has(deviceId)) {
        let raw;
        try { raw = call("getStorage")?.getItem(getStorageKey(deviceId)); } catch { /* memory only */ }
        loadPersistedSnapshot(deviceId, raw);
      }
      return devices.get(deviceId);
    }

    function isCurrent(context, epoch) {
      return currentId() === context.deviceId && revision === epoch && devices.get(activeId) === context;
    }

    function commit(context, edit) {
      const { data, deviceId, globals } = context;
      const before = JSON.stringify(data);
      // Only these globals can be edited in place. Defer the rest until we know data changed.
      const old = {
        [K.LOCAL_PROJECTS]: JSON.stringify(globals[K.LOCAL_PROJECTS]),
        [K.REMOTE_PROJECTS]: JSON.stringify(globals[K.REMOTE_PROJECTS]),
        [K.THREAD_WORKSPACE_ROOT_HINTS]: JSON.stringify(globals[K.THREAD_WORKSPACE_ROOT_HINTS]),
        [K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES]: JSON.stringify(globals[K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES]),
      };
      edit(data);
      reconcile(context, now);
      const next = JSON.stringify(data);
      if (before === next) return false;
      try { call("getStorage")?.setItem(getStorageKey(deviceId), next); } catch { /* memory only */ }
      const changedKeys = [];
      for (const key of keys) {
        const previous = old[key] ?? JSON.stringify(globals[key]);
        const serialized = JSON.stringify(context.globals[key]);
        if (previous !== serialized) {
          changedKeys.push(key);
          call("onPersistedChange", key, JSON.parse(serialized), deviceId);
        }
      }
      call("onStateChange", deviceId, changedKeys);
      return true;
    }

    function threadPaths(threads) {
      const context = current();
      const known = new Set([
        ...context.globals[K.PROJECTLESS_THREAD_IDS],
        ...context.data.manualProjectlessIds,
        ...context.data.snapshot.projectlessThreadIds,
      ]);
      const paths = {};
      for (const thread of list(threads)) {
        const id = thread?.id ?? thread?.threadId;
        if (!isId(id) || known.has(id) || thread.archived || thread.isArchived || thread.workspaceKind === "projectless" ||
            isProjectlessCwd(thread.cwd)) continue;
        const path = cleanDisplayPath(thread.cwd);
        if (!isProjectlessCwd(path)) paths[id] = path;
      }
      return paths;
    }

    function observeThreads(deviceId, threads) {
      if (deviceId !== currentId(deviceId)) return false;
      const context = current(deviceId);
      const paths = threadPaths(threads);
      if (Object.entries(paths).every(([id, path]) => context.data.threadCwds[id] === path)) return false;
      return commit(context, p => Object.assign(p.threadCwds, paths));
    }

    async function refresh(deviceId = currentId(), opts = {}) {
      if (deviceId !== currentId(deviceId)) return false;
      const context = current(deviceId);
      const epoch = revision;
      if (context.pending?.epoch === epoch) {
        context.pending.threads.push(...list(opts.threads));
        return context.pending.promise;
      }
      if (!opts.force && context.loaded === epoch) return observeThreads(deviceId, opts.threads);
      const request = { epoch, threads: [...list(opts.threads)] };
      context.pending = request;
      request.promise = Promise.all([call("fetchRemoteProjects", deviceId), call("fetchWorkspaces", deviceId)])
        .then(([snapshot, workspaces]) => {
          if (!isCurrent(context, epoch)) return false;
          if (!deps.fetchRemoteProjects || snapshot?.available === true) context.loaded = epoch;
          return commit(context, p => {
            if (snapshot?.available === true) {
              p.snapshot = parseRemote(snapshot);
              mergeRemoteHints(p);
            }
            if (workspaces != null && workspaces.available !== false) p.workspaces = workspacePaths(workspaces);
            Object.assign(p.threadCwds, threadPaths(request.threads));
          });
        }).finally(() => {
          if (context.pending === request) delete context.pending;
        });
      return request.promise;
    }

    function applyDefaultAtoms(atomState) {
      const state = record(atomState);
      for (const [key, value] of Object.entries(DEFAULT_SIDEBAR_ATOMS)) {
        if (!Object.hasOwn(state, key)) state[key] = copy(value);
      }
      return state;
    }

    function readWorkspaceRoots(options = {}) {
      const { data: p } = current();
      const roots = new Set();
      const labels = {};
      const canonicalPathByRoot = {};
      const counts = new Map();
      const remote = options?.hostId && options.hostId !== "local";
      function add(path, name) {
        if (!isString(path) || !path || roots.has(path)) return;
        roots.add(path);
        if (name) labels[path] = name;
      }
      if (remote) {
        for (const project of p.remoteProjects) {
          if (project.hostId === options.hostId) add(project.remotePath, project.label);
        }
      } else {
        for (const project of Object.values(p.localProjects)) {
          for (const root of project.rootPaths) add(root, project.name);
        }
        for (const path of p.workspaces) add(path);
      }
      const paths = new Set([...roots, ...list(options?.canonicalizeRoots).filter(isString)]);
      for (const path of paths) {
        const key = officialPathKey(cleanDisplayPath(path));
        counts.set(key, (counts.get(key) ?? 0) + 1);
      }
      for (const path of paths) {
        const clean = cleanDisplayPath(path);
        const key = officialPathKey(clean);
        canonicalPathByRoot[path] = counts.get(key) === 1 && key !== officialPathKey(path) ? clean : path;
      }
      return { roots: [...roots], labels, canonicalPathByRoot };
    }

    function getProjectForCwd(cwd) {
      return copy(current().index.get(comparableProjectPath(cwd))?.project ?? null);
    }

    const isGlobalKey = key => keys.has(key);
    const readGlobalKey = key => isGlobalKey(key) ? copy(current().globals[key]) : undefined;
    const read = key => () => readGlobalKey(key);
    const write = key => value => writeGlobalKey(key, value);

    function writeGlobalKey(key, value) {
      if (!isGlobalKey(key)) return { success: false };
      const context = current();
      const globals = context.globals;
      commit(context, p => {
        switch (key) {
          case K.LOCAL_PROJECTS: {
            const next = localProjects(value);
            for (const id of Object.keys(p.localProjects)) {
              if (!next[id]) forgetLocal(p, id, globals);
            }
            for (const item of Object.values(next)) saveLocal(p, item);
            break;
          }
          case K.REMOTE_PROJECTS: p.remoteProjects = list(value).map(remoteProject).filter(Boolean); break;
          case K.SELECTED_PROJECT: p.selectedProject = selection(value); break;
          case K.THREAD_PROJECT_ASSIGNMENTS: replaceMemberships(p, globals, { assignments: value }); break;
          case K.PROJECTLESS_THREAD_IDS: replaceMemberships(p, globals, { projectlessThreadIds: value }); break;
          case K.PROJECT_ORDER: p.projectOrder = ids(value); break;
          case K.PINNED_PROJECT_IDS: p.pinnedProjectIds = ids(value); break;
          case K.THREAD_WORKSPACE_ROOT_HINTS: p.threadWorkspaceRootHints = validMap(value, pathValue); break;
          case K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES: p.threadProjectlessOutputDirectories = validMap(value, pathValue); break;
          case K.PROJECT_APPEARANCES:
          case K.SIDEBAR_PROJECT_THREAD_ORDERS: {
            const appearances = key === K.PROJECT_APPEARANCES;
            const next = validMap(value, appearances ? validateAppearance : validateThreadOrder);
            const field = appearances ? "projectAppearances" : "sidebarProjectThreadOrders";
            for (const id of Object.keys({ ...p.snapshot[field], ...p[field] })) if (!next[id]) next[id] = null;
            p[field] = next;
            break;
          }
        }
      });
      return ok();
    }

    const projectCatalog = {
      readLocalProjects: read(K.LOCAL_PROJECTS),
      readRemoteProjects: read(K.REMOTE_PROJECTS),
      readSelection: read(K.SELECTED_PROJECT),
    };
    const projectPresentation = {
      readAppearances: read(K.PROJECT_APPEARANCES),
      readOrder: read(K.PROJECT_ORDER),
      readPinnedProjects: read(K.PINNED_PROJECT_IDS),
      setPinnedProjects: write(K.PINNED_PROJECT_IDS),
      writeAppearances: write(K.PROJECT_APPEARANCES),
      writeOrder: write(K.PROJECT_ORDER),
      writePinnedProjects: write(K.PINNED_PROJECT_IDS),
    };

    function readMemberships() {
      const globals = current().globals;
      return copy({
        assignments: globals[K.THREAD_PROJECT_ASSIGNMENTS],
        projectlessThreadIds: globals[K.PROJECTLESS_THREAD_IDS],
      });
    }

    function membershipRows(context, threadIds) {
      const { data: p, globals } = context;
      const projectless = new Set(globals[K.PROJECTLESS_THREAD_IDS]);
      return list(threadIds).filter(isId).map(threadId => {
        const value = globals[K.THREAD_PROJECT_ASSIGNMENTS][threadId] ?? null;
        return {
          threadId, assignment: copy(value), projectless: projectless.has(threadId),
          hostId: value?.hostId ?? p.membershipHosts[threadId] ?? "local",
        };
      });
    }

    // Single edits operate on the stored arrays. Bulk edits use ordered sets.
    function removeId(items, id) {
      if (items instanceof Set) {
        items.delete(id);
        return;
      }
      const index = items.indexOf(id);
      if (index >= 0) items.splice(index, 1);
    }

    function addId(items, id) {
      if (items instanceof Set) items.add(id);
      else if (!items.includes(id)) items.push(id);
    }

    function setManual(p, input, lists = p) {
      const id = input?.threadId;
      if (!isId(id)) return;
      const projectless = input.projectless === true;
      const value = projectless ? null : assignment(input.assignment);
      if (!projectless && input.assignment != null && !value) return;
      if (value?.projectKind === "remote" && !value.hostId && isId(input.hostId)) value.hostId = input.hostId;
      removeId(lists.clearedProjectlessIds, id);
      removeId(lists.manualProjectlessIds, id);
      if (projectless) {
        delete p.manualAssignments[id];
        addId(lists.manualProjectlessIds, id);
      } else {
        p.manualAssignments[id] = value;
        // A manually chosen destination must survive even if its only cwd disappears.
        if (value?.projectKind === "local" && p.localProjects[value.projectId] &&
            !p.snapshot.localProjects[value.projectId]) {
          addId(lists.explicitProjectIds, value.projectId);
        }
      }
      const host = input.hostId ?? value?.hostId;
      if (isId(host)) p.membershipHosts[id] = host;
      else if (value?.projectKind === "local") delete p.membershipHosts[id];
    }

    function clearProjectless(p, threadId, lists = p) {
      // Removing a projectless flag permits cwd matching again. In contrast,
      // explicitly clearing an assignment suppresses inference for that thread.
      removeId(lists.manualProjectlessIds, threadId);
      if (p.manualAssignments[threadId] === null) delete p.manualAssignments[threadId];
      addId(lists.clearedProjectlessIds, threadId);
    }

    function replaceMemberships(p, globals, input) {
      const assignments = globals[K.THREAD_PROJECT_ASSIGNMENTS];
      const lists = {
        manualProjectlessIds: new Set(p.manualProjectlessIds),
        clearedProjectlessIds: new Set(p.clearedProjectlessIds),
      };
      if (Object.hasOwn(input, "assignments")) {
        const next = validMap(input.assignments, assignment);
        lists.explicitProjectIds = new Set(p.explicitProjectIds);
        for (const id of new Set([...Object.keys(assignments), ...Object.keys(next)])) {
          setManual(p, { threadId: id, assignment: next[id] ?? null }, lists);
        }
        p.explicitProjectIds = [...lists.explicitProjectIds];
      }
      if (Object.hasOwn(input, "projectlessThreadIds")) {
        const next = new Set(list(input.projectlessThreadIds).filter(isId));
        for (const threadId of globals[K.PROJECTLESS_THREAD_IDS]) {
          if (!next.has(threadId) && !p.manualAssignments[threadId]) clearProjectless(p, threadId, lists);
        }
        // Delete before adding so existing IDs move to the end in input order.
        for (const threadId of next) setManual(p, { threadId, projectless: true }, lists);
      }
      p.manualProjectlessIds = [...lists.manualProjectlessIds];
      p.clearedProjectlessIds = [...lists.clearedProjectlessIds];
    }

    function setMembership(input) {
      commit(current(), p => setManual(p, input));
      return ok();
    }

    function updateProjectlessThread(input) {
      if (!input || typeof input !== "object" || Array.isArray(input)) {
        throw new TypeError("Projectless thread update must be an object");
      }
      const threadId = input.threadId;
      if (!isId(threadId)) throw new TypeError("threadId must be a non-empty string");
      if (input.projectless !== undefined && typeof input.projectless !== "boolean") {
        throw new TypeError("projectless must be a boolean");
      }
      if (input.outputDirectory !== undefined && input.outputDirectory !== null && typeof input.outputDirectory !== "string") {
        throw new TypeError("outputDirectory must be a string or null");
      }
      if (input.workspaceRoot !== undefined && input.workspaceRoot !== null && typeof input.workspaceRoot !== "string") {
        throw new TypeError("workspaceRoot must be a string or null");
      }
      const context = current();
      commit(context, p => {
        if (input.projectless === true) {
          setManual(p, input);
          p.removedProjectlessHintIds = p.removedProjectlessHintIds.filter(id => id !== threadId);
        }
        if (input.projectless === false) clearProjectless(p, threadId);
        if (input.projectless === false && input.outputDirectory == null) {
          if (!p.removedProjectlessHintIds.includes(threadId)) p.removedProjectlessHintIds.push(threadId);
          delete p.threadWorkspaceRootHints[threadId];
          delete p.threadProjectlessOutputDirectories[threadId];
          return;
        }
        if (p.removedProjectlessHintIds.includes(threadId)) return;
        if (input.outputDirectory !== undefined) {
          const output = trim(input.outputDirectory);
          if (output) p.threadProjectlessOutputDirectories[threadId] = output;
          else delete p.threadProjectlessOutputDirectories[threadId];
        }
        if (input.workspaceRoot !== undefined) {
          const root = trim(input.workspaceRoot);
          if (root) p.threadWorkspaceRootHints[threadId] = root;
          else delete p.threadWorkspaceRootHints[threadId];
        }
      });
      return ok();
    }

    function writeMemberships(input) {
      const context = current();
      commit(context, p => replaceMemberships(p, context.globals, record(input)));
      return ok();
    }

    function updateMemberships(patch) {
      if (typeof patch === "function") return writeMemberships(patch(readMemberships()));
      const changes = Array.isArray(patch) ? patch : patch?.threadId ? [patch] :
        Object.entries(record(patch?.memberships ?? patch)).map(([threadId, item]) => ({ ...item, threadId }));
      if (patch?.assignments || patch?.projectlessThreadIds) {
        const previous = readMemberships();
        return writeMemberships({
          assignments: { ...previous.assignments, ...patch.assignments },
          projectlessThreadIds: patch.projectlessThreadIds ?? previous.projectlessThreadIds.filter(
            id => !assignment(patch.assignments?.[id])),
        });
      }
      commit(current(), p => { for (const input of changes) setManual(p, input); });
      return ok();
    }

    const threadProjectAssignments = {
      readMemberships,
      readThreadMemberships: threadIds => membershipRows(current(), threadIds),
      setMembership, setAssignment: setMembership,
      setProjectless: updateProjectlessThread, updateProjectlessThread,
      restoreMemberships: updateMemberships,
      getThreadStartProjectId(value) {
        if (value?.projectless === true || value?.workspaceKind === "projectless") return null;
        const parsed = assignment(value) || (isId(value?.threadId)
          ? assignment(current().globals[K.THREAD_PROJECT_ASSIGNMENTS][value.threadId]) : null);
        if (!parsed || parsed.projectKind !== "local") return null;
        const p = current().data;
        if (p.removedProjectIds.includes(parsed.projectId)) return null;
        return Object.hasOwn(p.snapshot.localProjects, parsed.projectId) ? parsed.projectId : null;
      },
      writeMemberships, updateMemberships,
    };

    function saveLocal(p, project) {
      const { id } = project;
      p.localProjects[id] = project;
      if (!p.explicitProjectIds.includes(id)) p.explicitProjectIds.push(id);
      p.removedProjectIds = p.removedProjectIds.filter(other => other !== id);
      delete p.removedRoots[id];
    }

    function setAppearance(p, projectId, appearance) {
      const value = validateAppearance(appearance);
      if (isId(projectId) && (value || appearance === null)) p.projectAppearances[projectId] = value;
    }

    function uniqueId(context, seed) {
      const p = context.data;
      const taken = new Set([...Object.keys(p.localProjects), ...p.remoteProjects.map(project => project.id),
        ...p.sections.map(section => section.id)]);
      let id = makeProjectId(context.deviceId, seed);
      for (let n = 1; taken.has(id); n++) id = makeProjectId(context.deviceId, JSON.stringify([seed, n]));
      return id;
    }

    function upsertLocal(input, reason) {
      const context = current();
      const id = input?.projectId ?? input?.id;
      if (!isId(id)) return null;
      const previous = context.data.localProjects[id];
      const roots = input.sources ?? input.rootPaths ?? previous?.rootPaths ?? [];
      if (!strings(roots)) return null;
      const rootPaths = workspacePaths(roots);
      const name = trim(input.name) || previous?.name || projectDisplayName(rootPaths[0]);
      if (!name && !previous) return null;
      const time = now();
      const project = localProject({
        ...previous, ...input, id, name, rootPaths,
        createdAt: previous?.createdAt ?? (Number.isFinite(input.createdAt) ? input.createdAt : time),
        updatedAt: reason === "restore" && Number.isFinite(input.updatedAt) ? input.updatedAt : time,
      });
      commit(context, p => {
        saveLocal(p, project);
        setAppearance(p, id, input.appearance);
        if (input.setActive === true) p.selectedProject = { type: "local", projectId: id };
      });
      return { projectId: id, rootPaths: [...rootPaths] };
    }

    function createLocal(opts = {}) {
      const paths = workspacePaths(opts.sources ?? opts.rootPaths);
      const seed = paths.length ? comparableProjectPath(paths[0]) : ["empty", trim(opts.name)];
      const projectId = uniqueId(current(), seed);
      return upsertLocal({ ...opts, projectId, sources: paths, setActive: opts.setActive !== false }, "create");
    }

    function createOrSelectLocalProjects(paths) {
      const results = new Map();
      for (const path of workspacePaths(paths)) {
        const project = getProjectForCwd(path);
        const chosen = project ? { projectId: project.id, rootPaths: project.rootPaths }
          : createLocal({ sources: [path], setActive: false });
        if (chosen) results.set(chosen.projectId, chosen);
      }
      const [first] = results.keys();
      if (first) writeGlobalKey(K.SELECTED_PROJECT, { type: "local", projectId: first });
      return [...results.values()];
    }

    function clearPresentation(p, id, globals) {
      if (p.selectedProject?.projectId === id) p.selectedProject = null;
      p.projectOrder = globals[K.PROJECT_ORDER].filter(other => other !== id);
      p.pinnedProjectIds = globals[K.PINNED_PROJECT_IDS].filter(other => other !== id);
      p.projectAppearances[id] = null;
      p.sidebarProjectThreadOrders[id] = null;
    }

    function forgetLocal(p, id, globals) {
      const project = p.localProjects[id];
      if (!project) return;
      p.removedRoots[id] = project.rootPaths;
      if (!p.removedProjectIds.includes(id)) p.removedProjectIds.push(id);
      p.explicitProjectIds = p.explicitProjectIds.filter(other => other !== id);
      delete p.localProjects[id];
      for (const [threadId, value] of Object.entries(globals[K.THREAD_PROJECT_ASSIGNMENTS])) {
        if (value.projectKind === "local" && value.projectId === id) setManual(p, { threadId, projectless: true });
      }
      clearPresentation(p, id, globals);
    }

    function removeLocal(projectId) {
      const context = current();
      if (!isId(projectId) || !context.data.localProjects[projectId]) return null;
      const removedProject = copy(context.data.localProjects[projectId]);
      const affected = Object.entries(context.globals[K.THREAD_PROJECT_ASSIGNMENTS])
        .filter(([, value]) => value.projectKind === "local" && value.projectId === projectId).map(([id]) => id);
      const previousMemberships = membershipRows(context, affected);
      commit(context, p => forgetLocal(p, projectId, context.globals));
      return { removedProject, previousMemberships };
    }

    function upsertRemote(opts) {
      const project = remoteProject(opts?.project ?? opts);
      if (!project) return null;
      commit(current(), p => {
        const previous = p.remoteProjects.findIndex(item => item.id === project.id);
        const index = Number.isInteger(opts.index) ? Math.max(0, opts.index) :
          previous < 0 ? p.remoteProjects.length : previous;
        if (previous >= 0) p.remoteProjects.splice(previous, 1);
        p.remoteProjects.splice(index, 0, project);
        setAppearance(p, project.id, opts.appearance);
        if (opts.setActive === true) p.selectedProject = { type: "remote", projectId: project.id };
      });
      return copy(project);
    }

    function createRemote(opts = {}) {
      const { hostId } = opts;
      const remotePath = trim(opts.remotePath);
      if (!isId(hostId) || !remotePath) return null;
      const context = current();
      const key = comparableProjectPath(remotePath);
      const existing = context.data.remoteProjects.find(item =>
        item.hostId === hostId && comparableProjectPath(item.remotePath) === key);
      if (opts.reuseExisting && existing) return copy(existing);
      const id = uniqueId(context, ["remote", hostId, key]);
      const label = projectDisplayName(remotePath, opts.label);
      return upsertRemote({ ...opts, project: { id, hostId, remotePath, label }, setActive: opts.setActive !== false });
    }

    const projects = {
      createLocal, createOrSelectLocalProjects, upsertLocal, removeLocal,
      renameLocal({ projectId, name }) {
        if (!trim(name) || !isId(projectId) || !current().data.localProjects[projectId]) return null;
        return upsertLocal({ projectId, name }, "rename");
      },
      editLocal({ projectId, name, sources }) {
        if (!isId(projectId) || !current().data.localProjects[projectId]) return null;
        return upsertLocal({ projectId, name, sources }, "edit");
      },
      setAppearance({ projectId, appearance }) {
        commit(current(), p => setAppearance(p, projectId, appearance));
        return ok();
      },
      setProjectOrder: write(K.PROJECT_ORDER),
      createRemote, upsertRemote,
      renameRemote({ projectId, name }) {
        const project = current().data.remoteProjects.find(item => item.id === projectId);
        return project ? upsertRemote({ ...project, label: projectDisplayName(project.remotePath, name) }) : null;
      },
      removeRemote(projectId) {
        const context = current();
        const project = context.data.remoteProjects.find(item => item.id === projectId);
        if (!project) return null;
        commit(context, p => {
          p.remoteProjects = p.remoteProjects.filter(item => item.id !== projectId);
          clearPresentation(p, projectId, context.globals);
          for (const [threadId, value] of Object.entries(context.globals[K.THREAD_PROJECT_ASSIGNMENTS])) {
            if (value.projectKind === "remote" && value.projectId === projectId) setManual(p, { threadId, projectless: true });
          }
        });
        return copy(project);
      },
      updateLinkedProjectThreadOrder({ owner, projectId, change }) {
        const key = "linked:" + JSON.stringify([owner.accountId, owner.userId, projectId]);
        const context = current();
        const previous = context.globals[K.SIDEBAR_PROJECT_THREAD_ORDERS][key]?.threadIds ?? [];
        const threadIds = linkedOrder(previous, change);
        commit(context, p => { p.sidebarProjectThreadOrders[key] = { threadIds }; });
        return [...threadIds];
      },
    };

    function moveToSection(p, { threadId, sectionId, beforeThreadId }) {
      if (!isId(threadId) || (sectionId != null && !p.sections.some(s => s.id === sectionId))) return false;
      for (const section of p.sections) {
        section.threadIds = section.id === sectionId ? insertBefore(section.threadIds, threadId, beforeThreadId)
          : section.threadIds.filter(item => item !== threadId);
      }
      return true;
    }

    const pinnedThreads = {
      async list(opts) {
        const context = current();
        const epoch = revision;
        const remote = await call("fetchRemotePins", context.deviceId, opts);
        if (!isCurrent(context, epoch)) {
          return { threadIds: [], serverOrderedThreadIds: [], threadIdsByHostId: { local: [] } };
        }
        const fetched = ids(Array.isArray(remote) ? remote : remote?.threadIds ?? remote?.threadIdsByHostId?.local);
        if (fetched.length) commit(context, p => {
          const removed = new Set(p.unpinnedThreadIds);
          p.pinnedThreadIds = ids([...p.pinnedThreadIds, ...fetched.filter(id => !removed.has(id))]);
        });
        const threadIds = [...context.data.pinnedThreadIds];
        return { threadIds, serverOrderedThreadIds: [...threadIds], threadIdsByHostId: { local: [...threadIds] } };
      },
      async set(input) {
        const { threadId, pinned, beforeThreadId } = input;
        if (!isId(threadId) || typeof pinned !== "boolean") return { success: false };
        const context = current();
        commit(context, p => {
          p.pinnedThreadIds = pinned ? insertBefore(p.pinnedThreadIds, threadId, beforeThreadId)
            : p.pinnedThreadIds.filter(id => id !== threadId);
          p.unpinnedThreadIds = p.unpinnedThreadIds.filter(id => id !== threadId);
          if (!pinned) p.unpinnedThreadIds.push(threadId);
        });
        await call("setRemotePin", context.deviceId, { threadId, pinned, beforeThreadId });
        return ok();
      },
      setOrder({ threadIds, movedThreadId, beforeThreadId }) {
        commit(current(), p => {
          const next = strings(threadIds) ? ids(threadIds) : insertBefore(p.pinnedThreadIds, movedThreadId, beforeThreadId);
          const keep = new Set(next);
          p.unpinnedThreadIds = ids([...p.unpinnedThreadIds, ...p.pinnedThreadIds]).filter(id => !keep.has(id));
          p.pinnedThreadIds = ids(next);
        });
        return ok();
      },
      listSections() {
        return { hostIds: ["local"], sections: current().data.sections.map(({ id, name }) => ({ id, name, hostId: "local" })) };
      },
      listSectionThreadIds({ sectionId }) {
        return [...(current().data.sections.find(item => item.id === sectionId)?.threadIds ?? [])];
      },
      createSection({ logicalSectionId, name, threadIdToMove }) {
        const context = current();
        const id = isId(logicalSectionId) ? logicalSectionId : uniqueId(context, ["section", trim(name)]);
        if (!trim(name)) return null;
        commit(context, p => {
          if (!p.sections.some(item => item.id === id)) p.sections.push({ id, name: trim(name), threadIds: [] });
          if (threadIdToMove) moveToSection(p, { sectionId: id, threadId: threadIdToMove });
        });
        return { id, name: trim(name), hostId: "local" };
      },
      setThreadSection(input) {
        let success;
        commit(current(), p => { success = moveToSection(p, input); });
        return { success };
      },
      updateSection({ sectionId, id, name }) {
        const context = current();
        const section = context.data.sections.find(item => item.id === (sectionId ?? id));
        if (!section || !trim(name)) return { success: false };
        commit(context, () => { section.name = trim(name); });
        return ok();
      },
      deleteSection({ sectionId }) {
        commit(current(), p => { p.sections = p.sections.filter(item => item.id !== sectionId); });
        return ok();
      },
    };

    return {
      getStorageKey, loadPersistedSnapshot, observeThreads, refresh, isGlobalKey, readGlobalKey, writeGlobalKey,
      getPersistedSnapshot(deviceId) {
        const context = devices.get(deviceId) || current(deviceId);
        return JSON.stringify(context.data);
      },
      applyDefaultAtoms, readWorkspaceRoots, getProjectForCwd, projectCatalog, projectPresentation,
      threadProjectAssignments, projects, pinnedThreads,
    };
  }

  globalThis.CodexRMProjectCatalog = Object.freeze({
    version: 1, GLOBAL_KEYS, DEFAULT_SIDEBAR_ATOMS, cleanDisplayPath, comparableProjectPath, officialPathKey,
    isProjectlessCwd, projectDisplayName, makeProjectId, validateAppearance, validateThreadOrder,
    filterCatalogEntries, CATALOG_CURSOR_PREFIX, queryCatalogEntries, createProjectStore,
  });
})();
