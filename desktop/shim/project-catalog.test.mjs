import assert from "node:assert/strict";
import test from "node:test";
import { readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";
import "./project-catalog.js";

const api = globalThis.CodexRMProjectCatalog;
const { GLOBAL_KEYS: K, cleanDisplayPath: clean, comparableProjectPath: key, officialPathKey: official,
  isProjectlessCwd, projectDisplayName, makeProjectId, validateAppearance, validateThreadOrder,
  filterCatalogEntries, CATALOG_CURSOR_PREFIX, queryCatalogEntries, createProjectStore } = api;

const path = "E:\\代码\\项目";
const local = projectId => ({ projectKind: "local", projectId });
const thread = (id, cwd = path) => ({ id, cwd });
const project = (id = "p", rootPaths = [path], name = "项目") =>
  ({ id, name, rootPaths, createdAt: 1798800000000, updatedAt: 1798803600000 });
const icon = (icon, color = "green") => ({ color, marker: { kind: "icon", icon } });
const snapshot = (extra = {}) => ({ available: true, localProjects: { p: project() }, ...extra });
const locals = store => store.projectCatalog.readLocalProjects();
const memberships = store => store.threadProjectAssignments.readMemberships();
const assignmentOf = (store, id) => memberships(store).assignments[id];
const pending = () => Promise.withResolvers();

function environment(deps = {}) {
  const storage = new Map();
  const changes = [];
  const persisted = [];
  const state = { device: "one", storage, changes, persisted };
  const options = {
    getDeviceId: () => state.device,
    getStorage: () => ({ getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value) }),
    onStateChange: id => changes.push(id),
    onPersistedChange: (key, value, device) => persisted.push([key, value, device]),
    now: () => 1798800000000,
    ...deps,
  };
  return Object.assign(state, { store: createProjectStore(options), reload: () => createProjectStore(options) });
}

test("classic script works alone without a module loader, a document or external callbacks", async () => {
  const context = {};
  runInNewContext(readFileSync(new URL("./project-catalog.js", import.meta.url), "utf8"), context);
  const catalog = context.CodexRMProjectCatalog;
  assert.equal(catalog.version, 1);
  const store = catalog.createProjectStore();
  await store.refresh("device", { threads: [thread("a")] });
  assert.equal(store.getProjectForCwd(path).id, makeProjectId("device", key(path)));
  assert.equal(store.getStorageKey("device"), "codexrm:projects:v1:device");
  assert.equal(Object.keys(K).length, 11);
  for (const [name, value] of Object.entries(K)) {
    assert.equal(name.toLowerCase().replaceAll("_", "-"), value);
    assert.ok(store.isGlobalKey(value));
  }
  assert.equal(store.isGlobalKey("unknown"), false);
  assert.equal(store.readGlobalKey("unknown"), undefined);
});

test("clean paths preserve display case, Unicode, spaces, symbols and protected roots", () => {
  for (const [raw, display] of [
    ["  \\\\?\\E:\\代码\\资料 & QA\\..\\项目\\  ", path],
    ["/C:/Hello///./中文/../A (1) + #🌍/", "C:\\Hello\\A (1) + #🌍"],
    ["e:/../../", "e:\\"], ["/", "/"], ["/../User//ABC/./", "/User/ABC"],
    ["\\\\?\\UNC\\Srv\\Share\\..\\Hi\\", "\\\\Srv\\Share\\Hi"],
    ["\\\\\\Srv\\\\Share\\Hi\\", "\\\\Srv\\Share\\Hi"],
    ["//SERVER/Share///X/../中文/", "\\\\SERVER\\Share\\中文"],
    ["./资料/.../a..b", "资料/.../a..b"], [null, ""],
  ]) {
    assert.equal(clean(raw), display);
    assert.equal(clean(display), display);
  }
  assert.equal(projectDisplayName(path + "\\"), "项目");
  assert.equal(projectDisplayName(path, "  自定义 + 🌏 "), "自定义 + 🌏");
  assert.equal(projectDisplayName("E:/"), "E:\\");
  assert.equal(projectDisplayName("/"), "/");
});

test("comparison merges drive spellings and WSL, retains POSIX case and distinguishes official trailing slash keys", () => {
  for (const value of ["C:/Foo", "c:\\fOo\\", "\\\\?\\C:\\a\\..\\Foo", "/C:/FOO/./", "C:\\\\Foo//"]) {
    assert.equal(key(value), "/mnt/c/foo");
  }
  assert.equal(key("C:\\"), "/mnt/c");
  assert.equal(key("\\\\?\\UNC\\Srv\\Share\\A\\..\\B"), "//srv/share/b");
  assert.equal(key("\\\\wsl.localhost\\Ubuntu\\Home\\ME\\"), "/home/me");
  assert.equal(key("\\\\wsl$\\Ubuntu"), "/");
  assert.notEqual(key("/tmp/Example/"), key("/tmp/example"));
  assert.equal(official("/tmp/Example/"), "/tmp/example/");
  assert.equal(official("E:\\代码\\\\.\\项目\\"), "/mnt/e/代码//./项目/");
  assert.notEqual(official(path), official(path + "\\"));
});

test("projectless sentinels only match empty roots or exact tilde and preserve POSIX root", () => {
  for (const value of ["", "  ", "~", " ~ ", undefined, null]) assert.ok(isProjectlessCwd(value), String(value));
  for (const value of ["/", "\\", "///", "\\/\\", "~/", "~/foo", " ~/临时 ", "~\\chat",
    "~me", "C:\\", "/work", "D:/~/test", "E:\\root\\2027-01-02\\search", "C:\\Documents\\期末\\数据结构"]) {
    assert.equal(isProjectlessCwd(value), false, String(value));
  }
});

test("stable 64-bit project IDs include the full device and path, even for same-name folders", () => {
  const id = makeProjectId("one", key(path));
  assert.match(id, /^crm-proj-[0-9a-f]{16}$/);
  assert.equal(id, makeProjectId("one", key("e:/代码/项目/")));
  assert.notEqual(id, makeProjectId("two", key(path)));
  assert.notEqual(id, makeProjectId("one", key("C:/代码/项目")));
  assert.notEqual(makeProjectId("a", "bc"), makeProjectId("ab", "c"));
  assert.notEqual(makeProjectId("a", "项目🌱"), makeProjectId("a", "项目🌲"));
});

test("all 8 colors, 30 icons and 25 legacy mappings are accepted without leaking extra fields", () => {
  const colors = "black blue green orange pink purple red yellow".split(" ");
  const icons = ("folder currency-dollar book graduation-cap edit writing function terminal music popcorn customize " +
    "palette stethoscope health lotus suitcase bar-chart kettlebell dumbbell logs scale desk-globe plane globe " +
    "wrench paw flask brain heart plant").split(" ");
  for (const color of colors) for (const name of icons) {
    assert.deepEqual(validateAppearance({ ...icon(name, color), ignored: true }), icon(name, color));
  }
  const aliases = {
    scale: ["balancing-scale"], folder: ["building", "bug", "cube", "gift", "lightning", "openai", "pointer", "star", "target"],
    paw: ["cat"], function: ["code", "code-brackets"], "desk-globe": ["globe-spin"], "graduation-cap": ["graduation"],
    brain: ["lightbulb", "network"], lotus: ["lite"], logs: ["notebook"], edit: ["pencil"], customize: ["pens", "puzzle"],
    "bar-chart": ["presentation"], globe: ["search"], music: ["waveform"],
  };
  assert.equal(Object.values(aliases).flat().length, 25);
  for (const [expected, names] of Object.entries(aliases)) {
    for (const name of names) assert.deepEqual(validateAppearance(icon(name)), icon(expected));
  }
  const emoji = { color: "pink", marker: { kind: "emoji", emoji: "📘" } };
  assert.deepEqual(validateAppearance(emoji), emoji);
  for (const bad of [null, {}, icon("unknown"), icon("folder", "grey"), icon("constructor"), icon(["book"]),
    { color: "blue", marker: { kind: "emoji", emoji: "" } }, { color: "blue", marker: { kind: "symbol" } }]) {
    assert.equal(validateAppearance(bad), null);
  }
});

test("thread order validation rejects mixed IDs and unsupported sort keys", () => {
  for (const value of [{ threadIds: [] }, { threadIds: ["a"], sortKey: "created_at" },
    { threadIds: ["x", "y"], sortKey: "updated_at" }]) assert.deepEqual(validateThreadOrder({ ...value, extra: 1 }), value);
  for (const value of [null, {}, { threadIds: "x" }, { threadIds: ["x", 1] },
    { threadIds: [], sortKey: "manual" }, { threadIds: [], sortKey: null }]) assert.equal(validateThreadOrder(value), null);
});

test("catalog scopes union exact roots, bounded prefixes and included IDs, with archive and exclusions taking precedence", () => {
  const entries = [
    { threadId: "one", cwd: path + "\\" }, { threadId: "two", cwd: "e:/代码/项目/child" },
    { threadId: "three", cwd: path + "2" }, { threadId: "four", cwd: "~" },
    { threadId: "old", cwd: path, archived: true }, { threadId: "five", cwd: "/tmp/Repo/sub" },
  ];
  const query = filter => filterCatalogEntries(entries, filter).map(row => row.threadId);
  assert.deepEqual(query({ cwdValues: ["\\\\?\\E:\\代码\\.\\项目"] }), ["one", "old"]);
  assert.deepEqual(query({ cwdPrefixes: [path + "\\"], archived: false }), ["one", "two"]);
  assert.deepEqual(query({ cwdPrefixes: [path, "/tmp/Repo/"], includeThreadIds: ["four", "old", "two"],
    archived: false, excludeThreadIds: ["two"] }), ["one", "four", "five"]);
  assert.deepEqual(query({ cwdPrefixes: ["/tmp/repo"] }), []);
  assert.deepEqual(query({ includeThreadIds: ["four"] }), ["four"]);
  assert.deepEqual(query({ archived: true }), ["old"]);
  assert.deepEqual(query({ cwdValues: [], cwdPrefixes: [] }), []);
  assert.deepEqual(filterCatalogEntries(entries), entries);
});

test("catalog matches extended drive and UNC paths with mixed slashes only at directory boundaries", () => {
  const entries = [
    thread("app", "\\\\?\\E:\\code\\App\\"), thread("sub", "//?/e:/code/app\\sub/"),
    thread("other", "E:\\code\\app2"), thread("nested", "e:/code/app2/sub"),
    thread("share", "\\\\?\\UNC\\Server\\Share\\dir\\"), thread("child", "\\\\?\\UNC/Server/Share/dir\\子目录"),
    thread("sibling", "\\\\server\\share\\dir2"),
  ];
  const query = filter => filterCatalogEntries(entries, filter).map(row => row.id);
  for (const root of ["E:\\code\\app", "E:\\code\\app\\", "e:/code/app/", "\\\\?\\E:/code/app"]) {
    assert.deepEqual(query({ cwdValues: [root] }), ["app"]);
    assert.deepEqual(query({ cwdPrefixes: [root] }), ["app", "sub"]);
  }
  for (const root of ["\\\\server\\share\\dir", "//SERVER/share/dir/", "//?/UNC/server/share/dir"]) {
    assert.deepEqual(query({ cwdValues: [root] }), ["share"]);
    assert.deepEqual(query({ cwdPrefixes: [root] }), ["share", "child"]);
  }
  assert.equal(official("//?/E:/code/App/"), "/mnt/e/code/app/");
  assert.equal(clean("//?/UNC/Server/Share/dir/"), "\\\\Server\\Share\\dir");
});

test("catalog queries keep distinct Chinese project names and match their descendants", () => {
  const root = "C:\\Documents\\期末\\";
  const course = "习近平新时代中国特色社会主义思想概论";
  const entries = [
    thread("a", "\\\\?\\" + root + "数据结构"), thread("b", root + course),
    thread("c", root + course + "\\复习资料"), thread("d", root + "数据结构实验"),
  ];
  const query = filter => queryCatalogEntries(entries, { filter }).entries.map(row => row.id);
  assert.deepEqual(query({ cwdValues: ["c:/documents/期末/数据结构/"] }), ["a"]);
  assert.deepEqual(query({ cwdValues: ["\\\\?\\" + root + course] }), ["b"]);
  assert.deepEqual(query({ cwdPrefixes: ["c:/documents/期末/" + course + "/"] }), ["b", "c"]);
});

test("source kinds and model providers are independent optional restrictions, including for explicitly included IDs", () => {
  const entries = [
    { threadId: "a", sourceKind: "subagent", modelProvider: "openai" },
    { threadId: "b", sourceKind: "exec", modelProvider: "custom" },
    { threadId: "c", sourceKind: "vscode", modelProvider: "openai" },
    { threadId: "d" },
  ];
  const query = filter => filterCatalogEntries(entries, filter).map(row => row.threadId);
  assert.deepEqual(query({}), ["a", "b", "c", "d"]);
  assert.deepEqual(query({ sourceKinds: [], modelProviders: [] }), ["a", "b", "c", "d"]);
  assert.deepEqual(query({ sourceKinds: ["subagent", "exec"], modelProviders: [] }), ["a", "b"]);
  assert.deepEqual(query({ sourceKinds: [], modelProviders: ["openai"] }), ["a", "c"]);
  assert.deepEqual(query({ sourceKinds: ["vscode"], modelProviders: ["openai", "custom"] }), ["c"]);
  assert.deepEqual(query({ includeThreadIds: ["a", "b", "c"], sourceKinds: ["exec"], modelProviders: ["openai"] }), []);
  const filter = { sourceKinds: ["exec", "vscode"], modelProviders: ["openai"] };
  assert.deepEqual(queryCatalogEntries(entries, { filter }).entries, [entries[2]]);
});

test("included IDs extend the path scope but never override exclusions or archive status", () => {
  const entries = [
    thread("a"), thread("b", "~"), { ...thread("c", "~"), archived: true },
    { ...thread("d"), archived: true }, thread("e", "D:/elsewhere"),
  ];
  const filter = { cwdValues: [path], includeThreadIds: ["b", "c", "d", "e"], excludeThreadIds: ["d", "e"] };
  const query = archived => queryCatalogEntries(entries, { filter: { ...filter, archived } }).entries.map(row => row.id);
  assert.deepEqual(query(undefined), ["a", "b", "c"]);
  assert.deepEqual(query(false), ["a", "b"]);
  assert.deepEqual(query(true), ["c"]);
});

test("catalog pagination exhausts 960 threads across 160 projects, including partial and exact final pages", () => {
  assert.equal(CATALOG_CURSOR_PREFIX, "crm-cat:v1:");
  const entries = Array.from({ length: 960 }, (_, i) => ({
    threadId: "t-" + i, cwd: "\\\\?\\E:\\code\\项目" + (i % 160), sourceUpdatedAt: i,
  }));
  function checkPages(filter, limit, expected) {
    const collected = [];
    let cursor = null;
    for (let offset = 0; offset < expected.length; offset += limit) {
      const page = queryCatalogEntries(entries, { filter, cursor, limit });
      const end = offset + limit;
      assert.equal(page.total, expected.length);
      assert.equal(page.entries.length, Math.min(limit, expected.length - offset));
      assert.equal(page.hasSourceMore, end < expected.length);
      assert.equal(page.nextCursor, end < expected.length ? CATALOG_CURSOR_PREFIX + end : null);
      collected.push(...page.entries.map(row => row.threadId));
      cursor = page.nextCursor;
    }
    assert.equal(new Set(collected).size, expected.length);
    assert.deepEqual(collected, expected);
  }
  checkPages({ cwdPrefixes: ["e:/code/"] }, 48, entries.map(row => row.threadId).reverse());
  checkPages({ cwdValues: ["E:\\code\\项目1"] }, 4, ["t-801", "t-641", "t-481", "t-321", "t-161", "t-1"]);
});

test("catalog sorts descending by both clocks, then ascending by host and thread ID", () => {
  const entries = [
    { threadId: "c", hostId: "one", sourceCreatedAt: 10, sourceUpdatedAt: 30 },
    { threadId: "a", hostId: "two", sourceCreatedAt: 10, sourceUpdatedAt: 30 },
    { id: "b", hostId: "one", sourceCreatedAt: 10, sourceUpdatedAt: 30 },
    { threadId: "middle", sourceCreatedAt: 15, sourceUpdatedAt: 30 },
    { threadId: "recent", sourceCreatedAt: 15, sourceUpdatedAt: 20, sourceRecencyAt: 40 },
    { threadId: "new", sourceCreatedAt: 25, sourceUpdatedAt: 25 },
  ];
  const ids = rows => rows.map(row => row.threadId ?? row.id);
  const byUpdate = ["recent", "middle", "b", "c", "a", "new"];
  for (const sortKey of [undefined, "updated_at", "other"]) {
    assert.deepEqual(ids(queryCatalogEntries(entries, { sortKey }).entries), byUpdate);
  }
  const created = queryCatalogEntries(entries, { sortKey: "created_at" });
  assert.deepEqual(ids(created.entries), ["new", "recent", "middle", "b", "c", "a"]);

  // Split the equal timestamps across pages and change input order between reads.
  const first = queryCatalogEntries(entries, { limit: 3 });
  const second = queryCatalogEntries([...entries].reverse(), { limit: 3, cursor: first.nextCursor });
  assert.deepEqual(ids([...first.entries, ...second.entries]), byUpdate);
});

test("catalog sorting skips non-finite timestamps, respects zero and converts local milliseconds to seconds", () => {
  const entries = [
    { id: "z" }, { id: "y", sourceRecencyAt: NaN, sourceCreatedAt: null, updatedAt: Infinity, createdAt: NaN },
    { id: "source", sourceCreatedAt: 4, recencyAt: 90000 },
    { id: "local", recencyAt: 6000, updatedAt: 1000, createdAt: 2000 },
    { id: "updated", sourceRecencyAt: NaN, sourceUpdatedAt: 5, createdAt: 99000 },
    { id: "created", createdAt: 3500 }, { id: "ms", recencyAt: null, updatedAt: 4500 },
    { id: "zero", sourceRecencyAt: 0, sourceCreatedAt: 3, updatedAt: 80000 },
  ];
  const query = sortKey => queryCatalogEntries(entries, { sortKey }).entries.map(row => row.id);
  assert.deepEqual(query("updated_at"), ["local", "updated", "ms", "source", "created", "zero", "y", "z"]);
  assert.deepEqual(query("created_at"), ["updated", "ms", "source", "created", "zero", "local", "y", "z"]);
});

test("catalog deduplicates valid IDs before filtering, preferring newer records and later ties", () => {
  const newest = { threadId: "a", id: "alias", sourceRecencyAt: 10, sourceUpdatedAt: 1, archived: true };
  const tied = { id: "b", updatedAt: 8000, cwd: path };
  const localUpdate = { threadId: null, id: "c", updatedAt: 7000, recencyAt: 5000 };
  const entries = [
    null, {}, { id: 1 }, { id: "__proto__" }, { threadId: "", id: "invalid" },
    { id: "a", sourceCreatedAt: 9 }, newest, { threadId: "a", updatedAt: 9500 },
    { threadId: "b", sourceUpdatedAt: 8, cwd: "~" }, tied,
    localUpdate, { threadId: "c", sourceUpdatedAt: 6 },
  ];
  assert.deepEqual(queryCatalogEntries(entries), {
    entries: [newest, tied, localUpdate], total: 3, nextCursor: null, hasSourceMore: false,
  });
  assert.deepEqual(queryCatalogEntries(entries, { filter: { archived: false } }).entries, [tied, localUpdate]);
});

test("foreign, malformed and overflowing cursors terminate with the filtered total, valid offsets may be exhausted", () => {
  const entries = [thread("a"), thread("b"), thread("c", "~")];
  const filter = { cwdValues: [path] };
  const query = cursor => queryCatalogEntries(entries, { filter, cursor, limit: 1 });
  for (const cursor of ["upstream-token", "crm-cat:v0:1", "crm-cat:v1:", "crm-cat:v1:-1", "crm-cat:v1:1.5",
    "crm-cat:v1:2x", "crm-cat:v1:9007199254740992", 0, false, {}]) {
    assert.deepEqual(query(cursor), { entries: [], nextCursor: null, hasSourceMore: false, total: 2, invalidCursor: true });
  }
  for (const cursor of [null, "", "crm-cat:v1:0"]) {
    assert.deepEqual(query(cursor), { entries: [entries[0]], nextCursor: "crm-cat:v1:1", hasSourceMore: true, total: 2 });
  }
  assert.deepEqual(query("crm-cat:v1:001"), { entries: [entries[1]], nextCursor: null, hasSourceMore: false, total: 2 });
  for (const cursor of ["crm-cat:v1:2", "crm-cat:v1:9007199254740991"]) {
    assert.deepEqual(query(cursor), { entries: [], nextCursor: null, hasSourceMore: false, total: 2 });
  }
});

test("catalog limits clamp to 1..1000 and default to 50 for missing or non-finite values", () => {
  const entries = Array.from({ length: 1001 }, (_, i) => ({ id: String(i), sourceUpdatedAt: i }));
  for (const [limit, count] of [[0, 1], [-5, 1], [2.9, 2], [9999, 1000], [NaN, 50], [Infinity, 50], [undefined, 50]]) {
    const page = queryCatalogEntries(entries, { limit });
    assert.equal(page.entries.length, count);
    assert.equal(page.nextCursor, CATALOG_CURSOR_PREFIX + count);
    assert.equal(page.hasSourceMore, true);
  }
});

test("catalog queries leave frozen inputs, filters and nested lists untouched", () => {
  const entries = Object.freeze([Object.freeze(thread("b")), Object.freeze(thread("a"))]);
  const filter = Object.freeze({
    cwdValues: Object.freeze([path + "\\"]), cwdPrefixes: Object.freeze(["e:/代码/"]),
    includeThreadIds: Object.freeze(["b", "a"]), excludeThreadIds: Object.freeze([]),
    sourceKinds: Object.freeze([]), modelProviders: Object.freeze([]),
  });
  assert.deepEqual(queryCatalogEntries(entries, Object.freeze({ filter })).entries, [entries[1], entries[0]]);
});

test("default atoms fill only absent keys and never share nested mutable values", () => {
  const store = createProjectStore();
  const prefs = { mode: "list" };
  const state = { "flat-project-sidebar-preferences-v1": prefs, "sidebar-project-list-expanded-v1": false, custom: 1 };
  store.applyDefaultAtoms(state);
  assert.equal(state["flat-project-sidebar-preferences-v1"], prefs);
  assert.equal(state["sidebar-project-list-expanded-v1"], false);
  assert.equal(state.custom, 1);
  state["sidebar-visible-recents-sections"].projects.codex = false;
  assert.equal(store.applyDefaultAtoms({})["sidebar-visible-recents-sections"].projects.codex, true);
  assert.deepEqual(store.applyDefaultAtoms({})["flat-project-sidebar-preferences-v1"],
    { initialized: true, mode: "project", chatSortMode: "updated_at", projectSortMode: "updated_at" });
});

test("workspace and multi-page thread inference is idempotent, ignores archived threads and emits persisted changes", async () => {
  const env = environment({ fetchWorkspaces: () => [{ path }, "e:/代码/项目/", "C:/代码/项目"] });
  const { store } = env;
  await store.refresh("one", { threads: [thread("first", "E:/代码//项目/."), thread("none", "~"),
    { ...thread("old", "E:/old"), archived: true }, { threadId: "entry", cwd: "C:/代码/项目" }] });
  assert.equal(Object.keys(locals(store)).length, 2);
  assert.notEqual(assignmentOf(store, "first").projectId, assignmentOf(store, "entry").projectId);
  assert.deepEqual(Object.keys(memberships(store).assignments), ["first", "entry"]);
  assert.equal(store.observeThreads("one", [thread("later", "D:\\新项目")]), true);
  assert.equal(store.observeThreads("one", [thread("later", "D:/新项目/")]), false);
  assert.equal(env.changes.length, 2);
  assert.ok(env.persisted.some(([key, , id]) => key === K.THREAD_PROJECT_ASSIGNMENTS && id === "one"));
  assert.deepEqual(memberships(env.reload()), memberships(store));
  assert.deepEqual(locals(env.reload()), locals(store));
});

test("a late snapshot supersedes automatic projects, validates records and respects local overrides across reload", async () => {
  const remote = snapshot({
    localProjects: { p: { ...project(), extra: 1 }, q: project("q", ["C:\\Other"]),
      broken: { ...project("broken"), updatedAt: "bad" }, badRoots: project("badRoots", [123]) },
    threadProjectAssignments: { moved: local("q"), keep: local("q"), ignored: { projectKind: "other" } },
    projectlessThreadIds: ["loose"], projectOrder: ["q", "p"], pinnedProjectIds: ["q"],
    projectAppearances: { p: icon("pencil"), bad: icon("unknown") },
    sidebarProjectThreadOrders: { p: { threadIds: ["keep"] }, q: { threadIds: [1] } },
    extra: { wrong: "ignored" },
  });
  const env = environment({ fetchRemoteProjects: () => remote, fetchWorkspaces: () => [path] });
  const { store } = env;
  store.observeThreads("one", [thread("moved"), thread("keep"), thread("loose", "D:\\临时")]);
  await store.refresh("one");
  assert.deepEqual(locals(store), { p: project(), q: project("q", ["C:\\Other"]) });
  assert.deepEqual(assignmentOf(store, "keep"), local("q"));
  assert.equal(store.getProjectForCwd("D:\\临时"), null);
  assert.deepEqual(store.projectPresentation.readOrder(), ["q", "p"]);
  assert.deepEqual(store.projectPresentation.readPinnedProjects(), ["q"]);
  assert.deepEqual(store.projectPresentation.readAppearances(), { p: icon("edit") });
  assert.deepEqual(store.readGlobalKey(K.SIDEBAR_PROJECT_THREAD_ORDERS), { p: { threadIds: ["keep"] } });
  store.projects.renameLocal({ projectId: "p", name: "本地名" });
  store.projects.setAppearance({ projectId: "p", appearance: null });
  store.projects.setProjectOrder(["p", "q"]);
  store.projectPresentation.writePinnedProjects([]);
  store.threadProjectAssignments.setAssignment({ threadId: "moved", assignment: local("p") });
  store.threadProjectAssignments.setProjectless({ threadId: "keep", projectless: true });
  store.threadProjectAssignments.setAssignment({ threadId: "loose", assignment: local("q") });
  const reloaded = env.reload();
  await reloaded.refresh("one", { force: true, threads: [thread("loose"), thread("keep"), thread("moved")] });
  assert.equal(locals(reloaded).p.name, "本地名");
  assert.deepEqual(reloaded.projectPresentation.readAppearances(), {});
  assert.deepEqual(reloaded.projectPresentation.readOrder(), ["p", "q"]);
  assert.deepEqual(reloaded.projectPresentation.readPinnedProjects(), []);
  assert.deepEqual(memberships(reloaded), { assignments: { moved: local("p"), loose: local("q") }, projectlessThreadIds: ["keep"] });
});

test("global writes and dedicated services agree on raw shapes, selection, remote items, and defensive copies", () => {
  const { store } = environment();
  const { projectCatalog: catalog, projectPresentation: view } = store;
  const remote = { id: "r", label: "库", hostId: "h", remotePath: "/work" };
  for (const [key, value, read] of [
    [K.LOCAL_PROJECTS, { p: project() }, catalog.readLocalProjects],
    [K.REMOTE_PROJECTS, [remote], catalog.readRemoteProjects],
    [K.SELECTED_PROJECT, { type: "remote", projectId: "r" }, catalog.readSelection],
    [K.PROJECT_APPEARANCES, { p: icon("book") }, view.readAppearances],
    [K.PROJECT_ORDER, ["r", "p"], view.readOrder],
    [K.PINNED_PROJECT_IDS, ["p"], view.readPinnedProjects],
    [K.THREAD_PROJECT_ASSIGNMENTS, { t: local("p") }, () => memberships(store).assignments],
    [K.PROJECTLESS_THREAD_IDS, ["other"], () => memberships(store).projectlessThreadIds],
  ]) {
    assert.deepEqual(store.writeGlobalKey(key, value), { success: true });
    assert.deepEqual(store.readGlobalKey(key), value);
    assert.deepEqual(read(), value);
  }
  const result = catalog.readLocalProjects();
  result.p.rootPaths.pop();
  assert.deepEqual(catalog.readLocalProjects().p.rootPaths, [path]);
  view.writeAppearances({ p: icon("star") });
  assert.deepEqual(store.readGlobalKey(K.PROJECT_APPEARANCES), { p: icon("folder") });
  view.writeOrder(["p", "r"]);
  assert.deepEqual(store.readGlobalKey(K.PROJECT_ORDER), ["p", "r"]);
  assert.deepEqual(store.writeGlobalKey(K.SELECTED_PROJECT, null), { success: true });
  assert.equal(catalog.readSelection(), null);
});

test("manual local creation, edit, root lookup, duplicate names and selecting the same folder", () => {
  const { store } = environment();
  const a = store.projects.createLocal({ name: " 甲 ", sources: [path, "D:/共享"], appearance: icon("terminal") });
  const b = store.projects.createLocal({ name: "乙", sources: [path], setActive: false });
  assert.notEqual(a.projectId, b.projectId);
  assert.deepEqual(store.projectCatalog.readSelection(), { type: "local", projectId: a.projectId });
  assert.equal(store.getProjectForCwd(path).id, b.projectId);
  assert.equal(store.getProjectForCwd("d:\\共享\\").id, a.projectId);
  store.projects.editLocal({ projectId: a.projectId, name: "", sources: ["D:/共享", "F:/新根"] });
  assert.equal(locals(store)[a.projectId].name, "甲");
  assert.deepEqual(new Set(store.readWorkspaceRoots().roots), new Set(["D:\\共享", "F:\\新根", path]));
  const selected = store.projects.createOrSelectLocalProjects(["F:/新根", "D:/共享", "f:/新根/./", "C:/新根"]);
  assert.equal(selected.length, 2);
  assert.equal(selected[0].projectId, a.projectId);
  assert.equal(Object.keys(locals(store)).length, 3);
  assert.equal(store.projects.createLocal({ sources: [], name: "无目录" }).rootPaths.length, 0);
  assert.equal(store.projects.createLocal({ sources: [] }), null);
});

test("workspace roots retain raw project spellings and suppress ambiguous canonical aliases", async () => {
  const raw = "C:\\Repo\\.\\";
  const other = "C:/Repo///";
  const { store } = environment({ fetchWorkspaces: () => ({ roots: ["E:/Saved"] }) });
  await store.refresh("one");
  store.writeGlobalKey(K.LOCAL_PROJECTS, { p: project("p", [raw]) });
  const roots = store.readWorkspaceRoots();
  assert.ok(roots.roots.includes(raw));
  assert.ok(roots.roots.includes("E:\\Saved"));
  assert.equal(roots.canonicalPathByRoot[raw], "C:\\Repo");
  store.writeGlobalKey(K.LOCAL_PROJECTS, { p: project("p", [raw]), q: project("q", [other]) });
  const map = store.readWorkspaceRoots().canonicalPathByRoot;
  assert.equal(map[raw], raw);
  assert.equal(map[other], other);
});

test("deleting imported and inferred projects blocks reappearance from snapshots, workspaces and new pages, undo restores members", async () => {
  const env = environment({ fetchRemoteProjects: () => snapshot(), fetchWorkspaces: () => [path, "C:/Auto"] });
  const { store } = env;
  await store.refresh("one", { threads: [thread("a"), thread("b", "C:/Auto")] });
  const removed = store.projects.removeLocal("p");
  assert.deepEqual(removed.removedProject, project());
  store.projects.removeLocal(store.getProjectForCwd("C:/Auto").id);
  const next = env.reload();
  await next.refresh("one", { force: true, threads: [thread("c", "e:/代码/项目/"), thread("d", "C:/Auto")] });
  assert.deepEqual(locals(next), {});
  assert.deepEqual(memberships(next).assignments, {});
  assert.equal(next.readWorkspaceRoots().roots.length, 2);
  const old = removed.removedProject;
  next.projects.upsertLocal({ projectId: old.id, name: old.name, sources: old.rootPaths }, "restore");
  next.threadProjectAssignments.restoreMemberships(removed.previousMemberships);
  assert.deepEqual(assignmentOf(next, "a"), local("p"));
  assert.deepEqual(assignmentOf(next, "c"), local("p"));
  assert.equal(assignmentOf(next, "b"), undefined);
  assert.equal(next.projects.removeLocal("missing"), null);
});

test("assignment and projectless are mutually exclusive through individual, global, bulk and partial writes", () => {
  const { store } = environment();
  const service = store.threadProjectAssignments;
  store.writeGlobalKey(K.LOCAL_PROJECTS, { p: project() });
  service.writeMemberships({ assignments: { t: local("p"), other: local("p") }, projectlessThreadIds: ["t"] });
  assert.equal(assignmentOf(store, "t"), undefined);
  service.setMembership({ threadId: "t", assignment: local("p"), projectless: false });
  assert.deepEqual(memberships(store).projectlessThreadIds, []);
  store.writeGlobalKey(K.PROJECTLESS_THREAD_IDS, ["t", "other"]);
  assert.deepEqual(memberships(store).assignments, {});
  store.writeGlobalKey(K.THREAD_PROJECT_ASSIGNMENTS, { t: local("p") });
  assert.deepEqual(memberships(store).projectlessThreadIds, ["other"]);
  service.updateProjectlessThread({ threadId: "t", workspaceRoot: "D:/hint" });
  assert.deepEqual(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS), { t: "D:/hint" });
  assert.deepEqual(assignmentOf(store, "t"), local("p"));
  service.updateMemberships([{ threadId: "other", assignment: local("p") },
    { threadId: "t", assignment: null, projectless: true, hostId: "h1" }]);
  assert.deepEqual(service.readThreadMemberships(["t", "other", "missing"]), [
    { threadId: "t", assignment: null, projectless: true, hostId: "h1" },
    { threadId: "other", assignment: local("p"), projectless: false, hostId: "local" },
    { threadId: "missing", assignment: null, projectless: false, hostId: "local" },
  ]);
  service.setProjectless({ threadId: "t", projectless: false });
  assert.deepEqual(memberships(store).projectlessThreadIds, []);
  // "p" is a local-only project created on the client, not an official app-server project ID.
  assert.equal(service.getThreadStartProjectId(local("p")), null);
  assert.equal(service.getThreadStartProjectId(null), null);
  assert.equal(service.getThreadStartProjectId({ projectKind: "remote", projectId: "p" }), null);
});

test("updateProjectlessThread keeps workspaceRoot and outputDirectory maps separate and guards removed hints", () => {
  const stateEvents = [];
  const env = environment({
    onStateChange: (device, keys) => stateEvents.push([device, keys]),
  });
  const { store } = env;
  const service = store.threadProjectAssignments;

  for (const bad of [null, undefined, "t", [], {}, { threadId: "" }, { threadId: 7 },
    { threadId: "t", projectless: "true" }, { threadId: "t", projectless: 1 },
    { threadId: "t", outputDirectory: 123 }, { threadId: "t", outputDirectory: {} },
    { threadId: "t", workspaceRoot: false }, { threadId: "t", workspaceRoot: [] }]) {
    assert.throws(() => service.updateProjectlessThread(bad), TypeError);
  }

  stateEvents.length = 0;
  service.updateProjectlessThread({ threadId: "t1", workspaceRoot: "E:\\root" });
  service.updateProjectlessThread({ threadId: "t1", outputDirectory: "E:\\root\\2027-01-02\\a\\outputs" });
  assert.deepEqual(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS), { t1: "E:\\root" });
  assert.deepEqual(store.readGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES),
    { t1: "E:\\root\\2027-01-02\\a\\outputs" });
  assert.deepEqual(stateEvents.map(([, keys]) => keys), [
    [K.THREAD_WORKSPACE_ROOT_HINTS],
    [K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES],
  ]);

  service.updateProjectlessThread({ threadId: "t2", outputDirectory: "D:/out" });
  service.updateProjectlessThread({ threadId: "t2", workspaceRoot: "D:/root" });
  assert.equal(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).t2, "D:/root");
  assert.equal(store.readGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES).t2, "D:/out");

  // Deleting one hint map does not touch the other.
  stateEvents.length = 0;
  service.updateProjectlessThread({ threadId: "t1", outputDirectory: null });
  assert.equal(store.readGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES).t1, undefined);
  assert.equal(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).t1, "E:\\root");
  assert.deepEqual(stateEvents.at(-1), ["one", [K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES]]);

  service.updateProjectlessThread({ threadId: "t2", workspaceRoot: null });
  assert.equal(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).t2, undefined);
  assert.equal(store.readGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES).t2, "D:/out");

  // projectless:false with null/omitted outputDirectory clears both hints and blocks late hints.
  service.updateProjectlessThread({ threadId: "t1", workspaceRoot: "E:\\root", outputDirectory: "E:\\root\\out" });
  service.updateProjectlessThread({ threadId: "t1", projectless: true });
  assert.ok(memberships(store).projectlessThreadIds.includes("t1"));
  service.updateProjectlessThread({ threadId: "t1", projectless: false, outputDirectory: null });
  assert.ok(!memberships(store).projectlessThreadIds.includes("t1"));
  assert.equal(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).t1, undefined);
  assert.equal(store.readGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES).t1, undefined);
  service.updateProjectlessThread({ threadId: "t1", workspaceRoot: "E:\\late-root" });
  service.updateProjectlessThread({ threadId: "t1", outputDirectory: "E:\\late-out" });
  assert.equal(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).t1, undefined);
  assert.equal(store.readGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES).t1, undefined);

  // Survives reload from storage; projectless:true explicitly resets removal guard.
  const reloaded = env.reload();
  assert.equal(reloaded.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).t1, undefined);
  reloaded.threadProjectAssignments.updateProjectlessThread({
    threadId: "t1", projectless: true, workspaceRoot: "E:\\fresh-root",
  });
  assert.equal(reloaded.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).t1, "E:\\fresh-root");

  // writeGlobalKey / readGlobalKey for output directories & exact non-global empty key broadcast.
  stateEvents.length = 0;
  store.writeGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES, { tx: "E:\\out-x" });
  assert.deepEqual(store.readGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES), { tx: "E:\\out-x" });
  assert.deepEqual(stateEvents, [["one", [K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES]]]);
  stateEvents.length = 0;
  store.pinnedThreads.setOrder({ threadIds: ["tx"] });
  assert.deepEqual(stateEvents, [["one", []]]);

  // Global keys list & getPersistedSnapshot return JSON string with both maps and selectedProject:null.
  store.writeGlobalKey(K.SELECTED_PROJECT, { type: "local", projectId: "p" });
  assert.deepEqual(store.readGlobalKey(K.SELECTED_PROJECT), { type: "local", projectId: "p" });
  store.writeGlobalKey(K.SELECTED_PROJECT, null);
  assert.equal(store.projectCatalog.readSelection(), null);
  const snapJson = store.getPersistedSnapshot("one");
  assert.equal(typeof snapJson, "string");
  assert.equal(JSON.parse(snapJson).selectedProject, null);
  assert.equal(Object.hasOwn(JSON.parse(snapJson), "selectedProject"), true);
  const afterReload = env.reload();
  assert.equal(afterReload.projectCatalog.readSelection(), null);
  assert.equal(afterReload.readGlobalKey(K.SELECTED_PROJECT), null);
});

test("remote hints fill missing local entries without resurrecting removed hints, threadPaths skips known projectless", async () => {
  let snap = snapshot({
    projectlessThreadIds: ["pl-known"],
    threadWorkspaceRootHints: { r1: "E:\\remote-root", plKnownRoot: "E:\\pl-root" },
    threadProjectlessOutputDirectories: { r1: "E:\\remote-out", plKnownRoot: "E:\\pl-out" },
  });
  const env = environment({ fetchRemoteProjects: () => snap });
  const { store } = env;
  store.threadProjectAssignments.updateProjectlessThread({ threadId: "t1", workspaceRoot: "E:\\local-root" });
  store.threadProjectAssignments.updateProjectlessThread({ threadId: "plKnownRoot", projectless: false, outputDirectory: null });
  await store.refresh("one", { force: true, threads: [
    { id: "pl-known", cwd: "E:\\known-pl-dir" },
    { id: "pl-known", cwd: "/" },
  ] });
  assert.equal(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).r1, "E:\\remote-root");
  assert.equal(store.readGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES).r1, "E:\\remote-out");
  assert.equal(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).t1, "E:\\local-root");
  assert.equal(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).plKnownRoot, undefined);
  assert.equal(store.readGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES).plKnownRoot, undefined);

  const savedRaw = JSON.parse(env.storage.get(store.getStorageKey("one")));
  assert.equal(Object.hasOwn(savedRaw.threadCwds, "pl-known"), false);

  // Linux "/" is a legitimate project root now, not a projectless sentinel.
  await store.refresh("one", { force: true, threads: [{ id: "root-thread", cwd: "/" }] });
  assert.equal(store.readWorkspaceRoots().roots.includes("/"), true);

  // Late snapshot merge still respects local precedence and removal guard.
  snap = snapshot({
    threadWorkspaceRootHints: { t1: "E:\\should-not-override-local", t3: "E:\\remote-three" },
    threadProjectlessOutputDirectories: { t3: "E:\\remote-three\\out" },
  });
  await store.refresh("one", { force: true });
  assert.equal(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).t1, "E:\\local-root");
  assert.equal(store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS).t3, "E:\\remote-three");
  assert.equal(store.readGlobalKey(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES).t3, "E:\\remote-three\\out");
});

test("getThreadStartProjectId only returns confirmed official snapshot local project IDs", async () => {
  const store = createProjectStore({
    getDeviceId: () => "one",
    fetchRemoteProjects: () => snapshot({
      localProjects: { p: project() },
      projectOrder: ["p"],
    }),
    fetchWorkspaces: () => [],
  });
  await store.refresh("one");
  assert.equal(store.threadProjectAssignments.getThreadStartProjectId(local("p")), "p");
  assert.equal(store.threadProjectAssignments.getThreadStartProjectId({ threadId: "t", assignment: local("p") }), null);
  store.threadProjectAssignments.setMembership({ threadId: "t", assignment: local("p") });
  assert.equal(store.threadProjectAssignments.getThreadStartProjectId({ threadId: "t" }), "p");
  assert.equal(store.threadProjectAssignments.getThreadStartProjectId(local("crm-proj-0123456789abcdef")), null);
  assert.equal(store.threadProjectAssignments.getThreadStartProjectId(null), null);
});

test("remote create/reuse, host-scoped roots, rename, removal and indexed restore", () => {
  const { store } = environment();
  const { projects, projectCatalog } = store;
  const opts = { hostId: "h1", remotePath: "/work/Repo", label: " 组 " };
  const a = projects.createRemote(opts);
  assert.equal(a.label, "组");
  assert.deepEqual(projects.createRemote({ ...opts, reuseExisting: true }), a);
  const b = projects.createRemote({ ...opts, hostId: "h2" });
  assert.notEqual(a.id, b.id);
  assert.deepEqual(store.readWorkspaceRoots({ hostId: "h1" }).roots, ["/work/Repo"]);
  assert.deepEqual(store.readWorkspaceRoots().roots, []);
  projects.renameRemote({ projectId: b.id, name: "" });
  assert.equal(projectCatalog.readRemoteProjects()[1].label, "Repo");
  assert.deepEqual(projectCatalog.readSelection(), { type: "remote", projectId: b.id });
  projects.removeRemote(a.id);
  projects.upsertRemote({ project: a, index: 0 });
  assert.deepEqual(projectCatalog.readRemoteProjects().map(item => item.id), [a.id, b.id]);
  projects.removeRemote(b.id);
  assert.equal(projectCatalog.readSelection(), null);
});

test("linked project reorder preserves hidden slots, rejects changed membership and supports prepend/replace", () => {
  const { store } = environment();
  const owner = { accountId: "account", userId: "user" };
  const key = 'linked:["account","user","p"]';
  store.writeGlobalKey(K.SIDEBAR_PROJECT_THREAD_ORDERS, { [key]: { threadIds: ["a", "hidden", "b"] } });
  const update = change => store.projects.updateLinkedProjectThreadOrder({ owner, projectId: "p", change });
  assert.deepEqual(update({ type: "reorder", visibleKeys: ["a", "b"], nextKeys: ["b", "a"] }), ["b", "hidden", "a"]);
  for (const nextKeys of [["b", "b"], ["b", "c"], ["b"]]) {
    assert.throws(() => update({ type: "reorder", visibleKeys: ["a", "b"], nextKeys }));
  }
  assert.deepEqual(update({ type: "prepend", key: "a" }), ["a", "b", "hidden"]);
  assert.deepEqual(update({ type: "replace", previousKey: "b", key: "c" }), ["a", "c", "hidden"]);
  assert.deepEqual(update({ type: "prepend", key: "c", ifMissing: true }), ["a", "c", "hidden"]);
});

test("pin merge, insertion before, unpin and reorder survive stale remote pins and a failed remote write", async () => {
  const writes = [];
  const env = environment({ fetchRemotePins: () => ({ threadIds: ["a", "b", "a"] }),
    setRemotePin: async (device, input) => { writes.push([device, input]); throw new Error("offline"); } });
  const pins = env.store.pinnedThreads;
  assert.deepEqual(await pins.list(), { threadIds: ["a", "b"], serverOrderedThreadIds: ["a", "b"],
    threadIdsByHostId: { local: ["a", "b"] } });
  await pins.set({ threadId: "c", pinned: true, beforeThreadId: "b" });
  assert.deepEqual((await pins.list()).threadIds, ["a", "c", "b"]);
  await pins.set({ threadId: "a", pinned: false });
  assert.deepEqual((await pins.list()).threadIds, ["c", "b"]);
  assert.deepEqual(pins.setOrder({ threadIds: ["b", "c"], movedThreadId: "b", beforeThreadId: "c" }), { success: true });
  assert.deepEqual((await env.reload().pinnedThreads.list()).threadIds, ["b", "c"]);
  assert.equal(writes.length, 2);
  assert.equal(writes[0][0], "one");
  assert.equal(writes[0][1].threadId, "c");
});

test("custom sections move threads exclusively, retain order, rename and delete", () => {
  const env = environment();
  const pins = env.store.pinnedThreads;
  const first = pins.createSection({ logicalSectionId: "s", name: "第一组", threadIdToMove: "t" });
  const second = pins.createSection({ name: "第二组", threadIdToMove: "u" });
  assert.equal(first.id, "s");
  assert.deepEqual(pins.setThreadSection({ sectionId: second.id, threadId: "t", beforeThreadId: "u" }), { success: true });
  assert.deepEqual(pins.listSectionThreadIds({ sectionId: first.id }), []);
  assert.deepEqual(pins.listSectionThreadIds({ sectionId: second.id }), ["t", "u"]);
  pins.updateSection({ sectionId: second.id, name: "更名" });
  pins.setThreadSection({ sectionId: null, threadId: "t" });
  pins.deleteSection({ sectionId: first.id });
  const restored = env.reload().pinnedThreads;
  assert.deepEqual(restored.listSections(), { hostIds: ["local"], sections: [{ id: second.id, name: "更名", hostId: "local" }] });
  assert.deepEqual(restored.listSectionThreadIds({ sectionId: second.id }), ["u"]);
});

test("device isolation covers ordering, selection, appearance, assignments, pinned items, sections and storage", async () => {
  const env = environment();
  const { store } = env;
  const { projects, projectPresentation, projectCatalog, pinnedThreads } = store;
  const [a, b] = projects.createOrSelectLocalProjects([path, "C:/two"]);
  projects.setProjectOrder([b.projectId, a.projectId]);
  projects.setAppearance({ projectId: b.projectId, appearance: icon("heart") });
  projectPresentation.setPinnedProjects([a.projectId]);
  store.observeThreads("one", [thread("shared")]);
  await pinnedThreads.set({ threadId: "pinned", pinned: true });
  pinnedThreads.createSection({ name: "A" });
  env.device = "two";
  assert.deepEqual(locals(store), {});
  assert.deepEqual(projectPresentation.readOrder(), []);
  assert.equal(projectCatalog.readSelection(), null);
  assert.deepEqual(projectPresentation.readAppearances(), {});
  assert.deepEqual(projectPresentation.readPinnedProjects(), []);
  assert.deepEqual(memberships(store), { assignments: {}, projectlessThreadIds: [] });
  assert.deepEqual((await pinnedThreads.list()).threadIds, []);
  assert.deepEqual(pinnedThreads.listSections().sections, []);
  assert.equal(store.observeThreads("one", [thread("wrong")]), false);
  store.observeThreads("two", [thread("shared")]);
  assert.notEqual(assignmentOf(store, "shared").projectId, a.projectId);
  assert.deepEqual([...env.storage.keys()], ["codexrm:projects:v1:one", "codexrm:projects:v1:two"]);
  env.device = "one";
  assert.deepEqual(assignmentOf(store, "shared"), local(a.projectId));
  assert.deepEqual(projectPresentation.readOrder(), [b.projectId, a.projectId]);
  assert.deepEqual(projectPresentation.readPinnedProjects(), [a.projectId]);
  assert.deepEqual((await pinnedThreads.list()).threadIds, ["pinned"]);
  assert.deepEqual(memberships(store), memberships(env.reload()));
});

test("concurrent refresh coalesces both pages, preserves in-flight edits and force invalidates the cache", async () => {
  const first = pending();
  let calls = 0;
  const { store } = environment({ fetchRemoteProjects: () => { calls++; return first.promise; } });
  const a = store.refresh("one", { threads: [thread("a")] });
  const b = store.refresh("one", { force: true, threads: [thread("b")] });
  store.threadProjectAssignments.setProjectless({ threadId: "a", projectless: true });
  first.resolve(snapshot());
  await Promise.all([a, b]);
  assert.equal(calls, 1);
  assert.deepEqual(memberships(store), { assignments: { b: local("p") }, projectlessThreadIds: ["a"] });
  await store.refresh("one", { threads: [thread("c")] });
  assert.equal(calls, 1);
  assert.deepEqual(assignmentOf(store, "c"), local("p"));
  await store.refresh("one", { force: true });
  assert.equal(calls, 2);
});

test("late project and pin responses cannot write to either device, even after switching back", async () => {
  const remote = pending();
  const pins = pending();
  const env = environment({ fetchRemoteProjects: () => remote.promise, fetchRemotePins: () => pins.promise });
  const { store } = env;
  const inflight = store.refresh("one", { threads: [thread("old")] });
  const pinRequest = store.pinnedThreads.list();
  env.device = "two";
  assert.deepEqual(locals(store), {});
  pins.resolve(["old"]);
  assert.deepEqual((await pinRequest).threadIds, []);
  env.device = "one";
  remote.resolve(snapshot());
  assert.equal(await inflight, false);
  assert.deepEqual(locals(store), {});
  assert.equal(env.storage.size, 0);
  assert.deepEqual(env.changes, []);
});

test("wrong-device responses are dropped without requiring a read on the new device", async () => {
  const remote = pending();
  const env = environment({ fetchRemoteProjects: () => remote.promise });
  const inflight = env.store.refresh("one", { threads: [thread("old")] });
  env.device = "two";
  remote.resolve(snapshot());
  assert.equal(await inflight, false);
  assert.equal(env.storage.size, 0);
  assert.deepEqual(locals(env.store), {});
});

test("corrupt storage, invalid records and cross-device snapshots cannot inject projects or break later writes", () => {
  const env = environment();
  const { store } = env;
  env.storage.set(store.getStorageKey("one"), "{bad");
  assert.deepEqual(locals(store), {});
  for (const bad of [undefined, null, "bad", [], { version: 2, localProjects: { p: project() } },
    { deviceId: "two", localProjects: { p: project() } },
    { localProjects: { p: { ...project(), updatedAt: NaN } }, sections: [null], threadCwds: [false] }]) {
    store.loadPersistedSnapshot("one", bad);
    assert.deepEqual(locals(store), {});
  }
  store.loadPersistedSnapshot("one", { localProjects: { p: project(), q: { id: "q" } },
    assignments: { invalid: 1, a: local("p") }, projectlessThreadIds: ["a", "a"] });
  assert.deepEqual(locals(store), { p: project() });
  assert.deepEqual(memberships(store), { assignments: {}, projectlessThreadIds: ["a"] });
  store.observeThreads("one", [thread("b")]);
  assert.deepEqual(assignmentOf(env.reload(), "b"), local("p"));
});

test("unavailable snapshot retries, then offline refresh retains valid local and imported state", async () => {
  let response = { available: false };
  const { store } = environment({ fetchRemoteProjects: () => response, fetchWorkspaces: () => [path] });
  await store.refresh("one", { threads: [thread("t")] });
  assert.equal(store.getProjectForCwd(path).id, makeProjectId("one", key(path)));
  response = snapshot();
  await store.refresh("one");
  assert.deepEqual(assignmentOf(store, "t"), local("p"));
  response = { available: false };
  await store.refresh("one", { force: true, threads: [thread("new", "D:/other")] });
  assert.equal(Object.keys(locals(store)).length, 2);
  assert.deepEqual(assignmentOf(store, "t"), local("p"));
});

test("optional callback exceptions, rejected promises and storage failures leave a usable in-memory store", async () => {
  const fail = () => { throw new Error("offline"); };
  const reject = async () => fail();
  const store = createProjectStore({
    getDeviceId: () => "one", getStorage: () => ({ getItem: fail, setItem: fail }),
    fetchWorkspaces: fail, fetchRemoteProjects: reject, fetchRemotePins: reject, setRemotePin: fail,
    onStateChange: reject, onPersistedChange: fail, now: fail,
  });
  await store.refresh("one", { threads: [thread("t")] });
  assert.equal(store.getProjectForCwd(path).name, "项目");
  await store.pinnedThreads.set({ threadId: "t", pinned: true });
  assert.deepEqual((await store.pinnedThreads.list()).threadIds, ["t"]);
  assert.deepEqual(locals(createProjectStore({ getDeviceId: fail, getStorage: fail })), {});
});

test("clearing a remote projectless flag re-enables inference but an explicit removal stays removed", async () => {
  let remoteProjectless = [];
  const env = environment({ fetchRemoteProjects: () => snapshot({ projectlessThreadIds: remoteProjectless }) });
  const { store } = env;
  await store.refresh("one", { threads: [thread("x"), thread("y")] });
  remoteProjectless = ["x", "y"];
  await store.refresh("one", { force: true, threads: [thread("x"), thread("y")] });
  assert.deepEqual(memberships(store).assignments, {});
  store.threadProjectAssignments.setProjectless({ threadId: "x", projectless: false });
  assert.deepEqual(assignmentOf(store, "x"), local("p"));
  store.writeGlobalKey(K.PROJECTLESS_THREAD_IDS, []);
  assert.deepEqual(assignmentOf(store, "y"), local("p"));
  store.threadProjectAssignments.setAssignment({ threadId: "y", assignment: null });
  const reloaded = env.reload();
  await reloaded.refresh("one", { force: true, threads: [thread("x"), thread("y")] });
  assert.deepEqual(memberships(reloaded), { assignments: { x: local("p") }, projectlessThreadIds: [] });
});

test("partial and empty orders round-trip, cleared appearances and thread orders stay cleared after later edits", async () => {
  const env = environment({ fetchRemoteProjects: () => snapshot({
    localProjects: { p: project(), q: project("q", ["C:/other"]) },
    projectAppearances: { p: icon("book") }, sidebarProjectThreadOrders: { p: { threadIds: ["t"] } },
  }) });
  const { store } = env;
  await store.refresh("one");
  store.projectPresentation.writeOrder(["q"]);
  assert.deepEqual(store.projectPresentation.readOrder(), ["q"]);
  store.projects.setProjectOrder([]);
  store.projectPresentation.writeAppearances({});
  store.projectPresentation.writeAppearances({ q: icon("folder") });
  store.writeGlobalKey(K.SIDEBAR_PROJECT_THREAD_ORDERS, {});
  store.writeGlobalKey(K.SIDEBAR_PROJECT_THREAD_ORDERS, { q: { threadIds: ["w"] } });
  const next = env.reload();
  await next.refresh("one", { force: true });
  assert.deepEqual(next.projectPresentation.readOrder(), []);
  assert.deepEqual(next.projectPresentation.readAppearances(), { q: icon("folder") });
  assert.deepEqual(next.readGlobalKey(K.SIDEBAR_PROJECT_THREAD_ORDERS), { q: { threadIds: ["w"] } });
});

test("remote assignment accepts the separate host passed by the desktop service", () => {
  const { store } = environment();
  const service = store.threadProjectAssignments;
  service.setAssignment({ threadId: "r", hostId: "work", assignment: { projectKind: "remote", projectId: "repo" } });
  assert.deepEqual(assignmentOf(store, "r"), { projectKind: "remote", projectId: "repo", hostId: "work" });
  assert.equal(service.readThreadMemberships(["r"])[0].hostId, "work");
});
