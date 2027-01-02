import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { createContext, runInContext } from "node:vm";
import "./project-catalog.js";

const { createProjectStore, GLOBAL_KEYS: K, officialPathKey } = globalThis.CodexRMProjectCatalog;
const read = name => readFileSync(new URL("../../build/bin/desktop/webview/assets/" + name, import.meta.url), "utf8");
const base = read("446058.9c86ee8e7d.js");
const sidebar = read("async/509236.1786ba97b3.js");
const archive = read("async/601139.74049dc331.js");
const sandbox = createContext({});
const evaluate = (code, filename) => runInContext(code, sandbox, { filename });
const plain = value => JSON.parse(JSON.stringify(value));

function between(source, first, after, from = 0) {
  const start = source.indexOf(first, from);
  const end = source.indexOf(after, start + first.length);
  assert.ok(start >= 0 && end > start, "Missing bundle fragment " + first + " ... " + after);
  return source.slice(start, end);
}

// Compile only the requested factories. There is no Electron bootstrap or
// evaluation of the surrounding app. The two export slots are getters and values.
function factory(source, id) {
  const start = source.search(new RegExp("\\b" + id + "(?:\\(|:\\(function\\()\\w,\\w,\\w\\)\\{"));
  assert.notEqual(start, -1, "Missing factory " + id);
  const rest = source.slice(start);
  const end = rest.search(/,(?:[\w$]{4}|\d+)(?:\(|:\(function\()\w,\w,\w\)\{|\};\s*\/\/# sourceMappingURL/);
  assert.ok(end > 0, "Missing end of " + id);
  return evaluate("({" + rest.slice(0, end) + "})." + id, id + ".bundle.js");
}

function instantiate(make, known) {
  const load = id => {
    if (!Object.hasOwn(known, id)) throw new Error("Missing dependency " + id);
    if (!built.has(id)) {
      const module = { exports: {} };
      built.set(id, module);
      make(known[id], id)(module, module.exports, load);
    }
    return built.get(id).exports;
  };
  const built = new Map();
  load.d = (target, getters, values) => {
    for (const [key, get] of Object.entries(getters)) Object.defineProperty(target, key, { get, enumerable: true });
    Object.assign(target, values);
  };
  load.n = value => () => value;
  load.r = () => {};
  return load;
}

function loadSchemas() {
  const chunks = {};
  for (const [file, names] of [
    ["158624.0c6b1a38da.js", "ASxG rrbL eESV XQrv QKjC"],
    ["311944.49a4b2a07b.js", "IWEP ygkR"],
    ["639359.03a6164522.js", "pZ3S fttz CsuQ"],
    ["883398.ea23aa2318.js", "BTwN oG25 mMAU fVBu MSU2"],
    ["958602.f88d2249a1.js", "bpsm"],
    ["203305.48655869ec.js", "ac24"],
    ["724965.2cb39a5541.js", "d7QT"],
  ]) {
    const source = read(file);
    for (const id of names.split(" ")) chunks[id] = source;
  }
  return instantiate(factory, chunks)("ASxG");
}

function loadOfficial() {
  const schemas = loadSchemas();
  const modules = { xMyB: base, pZx5: base, lCXo: base, yEyV: base, AAZr: base, mOwf: base, pse7: base,
    YZED: sidebar, jZmj: sidebar, MV8t: sidebar, UouY: sidebar };
  // Only ordinary local conversations are under test. Provide the collection
  // helpers and an empty Git/connection environment to the real factories.
  const support = {
    ASxG: schemas, slS7: { f: "local" },
    ewAR: (items, key) => Object.groupBy(items, typeof key === "function" ? key : item => item[key]),
    X6Gf: (values, key) => Object.fromEntries(Object.entries(Object.groupBy(Object.values(values), key))
      .map(([name, items]) => [name, items.length])),
    ZCez: (items, match) => [items.filter(match), items.filter(item => !match(item))],
    DsQj: fn => fn, ut4I: fn => fn,
    UR9c: { e: () => [], F: () => [] },
    zKw6: {}, f05G: {}, BSN9: {}, Q2YO: {}, z7Nm: {}, Khxn: {}, qDMZ: {}, Rhz8: {}, RVxF: {},
    XAqz: {}, W6El: {}, eetT: {}, CXzg: {},
  };
  const load = instantiate((source, id) => Object.hasOwn(modules, id) ? factory(source, id)
    : module => { module.exports = support[id]; }, { ...modules, ...support, LAOr: null, zi5V: null });
  const xMyB = load("xMyB");
  support.LAOr = xMyB;
  const zi5V = evaluate("(s,t5,to)=>{" +
    between(base, "let t9=s.object({accountId:", 'if("348410"==n.j)var no=') +
    between(base, 'let nj=["folder"', "function nG(") +
    between(base, "function r0(e){let t=to.J(", "function r1(") +
    "return {nn,nW,fq:nr,nq:ni,nv:r0}}", "zi5V.js")(schemas, load("pZx5"), xMyB);
  Object.assign(zi5V, { AD: () => false, qP: load("yEyV").Z, uL: load("lCXo").J, pN: "~" });
  support.zi5V = zi5V;

  const OLp1 = evaluate("m=>({eg:" +
    between(sidebar, "function eg(e,t){return{conversationId:", "function e_(") + "})", "OLp1.js")(zi5V);
  const g27P = evaluate("(eE,eS,L,e$,eI,ez)=>{" +
    between(archive, 'let eK="special:automations"', "function eG(") +
    between(archive, "function eH(e){return eE.J(", "function eU(") +
    "return {eW,eR}}", "g27P.js")(xMyB, support.slS7, load("yEyV"),
      { t: thread => thread.name }, { P: path => path }, { B: "dot" });
  const sortProjects = evaluate("(" + between(sidebar, "function l(e,t){let n=new Map;return e.forEach(({projectId:e}",
    "var s=", sidebar.indexOf("MnrL:(function")) + ")", "MnrL.js");
  return { zi5V, mOwf: load("mOwf"), pse7: load("pse7"), YZED: load("YZED"), jZmj: load("jZmj"),
    MV8t: load("MV8t"), OLp1, g27P, xMyB, sortProjects, projectKey: load("AAZr").e };
}
const official = loadOfficial();

const names = ["CodexRM", "习近平新时代中国特色社会主义思想概论", "数据结构", "gitcode", "数字电子技术基础", "workbuddy2api-panel"];
const roots = names.map((name, i) => (i === 0 ? "E:\\code\\multi-platform\\" : "D:\\示例\\") + name);
const order = ["p-rm", "p-xg", "p-ds", "p-gc", "p-de", "p-wb"];
const local = projectId => ({ projectKind: "local", projectId });
const project = (id, name, rootPaths) => ({ id, name, rootPaths, createdAt: 1798800000000, updatedAt: 1798803600000 });
const makeStore = deps => createProjectStore({ getDeviceId: () => "desktop", ...deps });
const sample = (id, cwd, index = 0) => ({
  id, cwd, name: "会话 " + id, createdAt: 1798800010 + index, updatedAt: 1798801600 + index, threadSource: "user",
});

function fixture() {
  // Deliberately reverse the record insertion order, so ordering has to work.
  const localProjects = Object.fromEntries(order.map((id, i) => [id, project(id, names[i], [roots[i]])]).reverse());
  const threads = [sample("t-pin", roots[0]), ...order.map((id, i) => sample("t-" + id.slice(2), roots[i], i + 1)),
    sample("t-chat", "~", 7)];
  const snapshot = {
    available: true, localProjects, projectOrder: order, projectlessThreadIds: ["t-chat"],
    threadProjectAssignments: { "t-pin": local("p-rm") },
    projectAppearances: { "p-rm": { color: "blue", marker: { kind: "icon", icon: "code" } } },
    sidebarProjectThreadOrders: { "p-rm": { threadIds: ["t-rm", "t-pin"] } },
  };
  return { threads, snapshot };
}

async function render(store, threads) {
  const { zi5V, YZED, mOwf, pse7, jZmj, g27P, OLp1, MV8t, sortProjects, projectKey } = official;
  const projects = store.projectCatalog.readLocalProjects();
  const validated = zi5V.nn(projects);
  assert.deepEqual(plain(validated), projects);
  const appearances = store.projectPresentation.readAppearances();
  const orders = store.readGlobalKey(K.SIDEBAR_PROJECT_THREAD_ORDERS);
  assert.deepEqual(plain(zi5V.nW(appearances)), appearances);
  assert.deepEqual(plain(pse7.K(orders)), orders);

  const memberships = store.threadProjectAssignments.readMemberships();
  const parsed = mOwf.b(memberships.assignments, memberships.projectlessThreadIds);
  assert.deepEqual(plain(parsed), memberships);
  assert.ok(parsed.projectlessThreadIds.every(id => !Object.hasOwn(parsed.assignments, id)));
  const options = {
    threadProjectAssignments: parsed.assignments, projectlessThreadIds: new Set(parsed.projectlessThreadIds),
    threadWorkspaceRootHints: store.readGlobalKey(K.THREAD_WORKSPACE_ROOT_HINTS),
  };
  const workspace = store.readWorkspaceRoots({ hostId: "local" });
  const nativeOrder = store.projectPresentation.readOrder();
  const groups = sortProjects(YZED.k(validated, workspace, []), nativeOrder);
  for (const group of groups) for (const root of group.rootPaths) assert.ok(workspace.roots.includes(root));
  const tasks = threads.map(thread => {
    const summary = OLp1.eg({
      hostId: "local", threadId: thread.id, cwd: thread.cwd, sourceCreatedAt: thread.createdAt,
      sourceUpdatedAt: thread.updatedAt, sourceRecencyAt: thread.updatedAt,
      displayTitle: thread.name, sourceKind: "appServer", threadSource: thread.threadSource,
    }, false);
    assert.equal(summary.createdAt, thread.createdAt * 1000);
    assert.equal(summary.title, thread.name);
    return { ...summary, key: "local:" + summary.conversationId };
  });
  const grouped = jZmj.a(tasks, groups, [], undefined, options);
  const pinned = await store.pinnedThreads.list({ useAppServerPins: true });
  const hiddenTaskKeys = new Set(pinned.threadIds.map(id => "local:" + id));
  const visible = jZmj.N({ groups: grouped, hiddenTaskKeys });
  const { pinnedGroups, unpinnedGroups } = jZmj.C(visible, store.projectPresentation.readPinnedProjects());
  const byTask = new Map(grouped.flatMap(group => group.threadKeys.map(key => [key, projectKey(group.projectId)])));
  const projectRow = (group, pinned) => ({ key: projectKey(group.projectId), kind: "project", source: "codex", pinned });
  const entries = [...pinnedGroups.map(group => projectRow(group, true)), ...tasks.map(task => ({
    kind: "conversation", source: "codex", key: "codex:thread:" + task.key, projectKey: byTask.get(task.key),
    pinned: hiddenTaskKeys.has(task.key), recencyAt: task.recencyAt,
  }))];
  const atoms = store.applyDefaultAtoms({});
  const layout = MV8t.D(entries, {
    mode: atoms["flat-project-sidebar-preferences-v1"].mode, source: "codex",
    projectEntries: unpinnedGroups.map(group => projectRow(group, false)),
    projectOrder: nativeOrder.map(projectKey), pinnedOrder: pinned.threadIds.map(id => "codex:thread:local:" + id),
    showProjectsInRecents: false,
  });
  const archived = g27P.eW({
    ...options, projects: groups.map(group => ({ ...group, groupId: g27P.eR(group) })), localThreads: threads,
  });
  return plain({ groups, grouped, pinnedGroups, unpinnedGroups, archived, layout, tasks });
}

test("official validators reject broken data and agree with path keys including literal suffixes", () => {
  const { xMyB, zi5V, mOwf, pse7 } = official;
  for (const path of ["C:\\", "c:/A//B/./", "/C:/A/../", "\\\\?\\C:\\中文\\", "\\\\?\\UNC\\Srv\\Share\\Root",
    "\\\\wsl.localhost\\Debian\\Home\\Me", "\\\\wsl$\\Ubuntu", "/tmp/Case/", " spaced "]) {
    assert.equal(officialPathKey(path), xMyB.J(path), path);
  }
  const valid = project("p", "名称", ["E:\\项目"]);
  assert.deepEqual(plain(zi5V.nn({ p: valid, bad: { ...valid, updatedAt: undefined } })), { p: valid });
  assert.deepEqual(plain(zi5V.nW({ bad: { color: "purple", marker: { kind: "icon", icon: "bad" } } })), {});
  assert.deepEqual(plain(mOwf.b({ ok: local("p"), bad: { projectId: "p" } }, [7])),
    { assignments: { ok: local("p") }, projectlessThreadIds: [] });
  assert.deepEqual(plain(pse7.K({ ok: { threadIds: [] }, bad: { threadIds: [], sortKey: "manual" } })),
    { ok: { threadIds: [] } });
});

test("six ordered projects, one pinned conversation, accurate native counts and archive membership", async () => {
  const { threads, snapshot } = fixture();
  const store = makeStore({ fetchRemoteProjects: () => snapshot, fetchRemotePins: () => ["t-pin"] });
  await store.refresh("desktop", { threads });
  const result = await render(store, threads);
  assert.deepEqual(result.unpinnedGroups.map(group => group.label), names);
  assert.deepEqual(result.layout.projectKeys, order.map(id => "codex:project:" + id));
  assert.equal(store.applyDefaultAtoms({})["sidebar-project-list-expanded-v1"], true);
  assert.deepEqual(result.layout.pinnedKeys, ["codex:thread:local:t-pin"]);
  assert.deepEqual(result.layout.chatKeys, ["codex:thread:local:t-chat"]);
  assert.equal(result.tasks.at(-1).workspaceKind, "projectless");
  assert.deepEqual(result.unpinnedGroups.map(group => group.threadKeys), order.map(id => ["local:t-" + id.slice(2)]));
  assert.equal(result.unpinnedGroups[0].totalThreadCount, 2);
  assert.equal(result.layout.projectChatKeys.length, 6);
  assert.equal(result.archived.find(item => item.thread.id === "t-chat").projectGroupId, null);
  assert.equal(result.archived.find(item => item.thread.id === "t-pin").projectGroupId, "project:local::p-rm");
});

test("native project pin moves gitcode into pinnedKeys without separately pinning its thread", async () => {
  const { threads, snapshot } = fixture();
  const store = makeStore({ fetchRemoteProjects: () => snapshot });
  await store.refresh("desktop", { threads });
  await store.pinnedThreads.set({ threadId: "t-pin", pinned: true });
  store.projectPresentation.setPinnedProjects(["p-gc"]);
  const result = await render(store, threads);
  assert.deepEqual(result.layout.projectKeys, order.filter(id => id !== "p-gc").map(id => "codex:project:" + id));
  assert.deepEqual(result.layout.pinnedKeys, ["codex:thread:local:t-pin", "codex:project:p-gc"]);
  assert.deepEqual(result.pinnedGroups.map(group => [group.label, group.threadKeys]), [["gitcode", ["local:t-gc"]]]);
  store.projectPresentation.setPinnedProjects([]);
  assert.equal((await render(store, threads)).layout.projectKeys.length, 6);
});

test("120 threads on six pages group by cwd alone, including noisy separators, Unicode and distinct drives", async () => {
  const store = makeStore();
  const paths = [...roots, "C:\\示例\\数据结构", "E:\\示例\\数据结构", "F:\\研发 & QA\\🌐 + [新]", "C:\\示例\\gitcode"];
  const variants = [
    path => path + "\\", path => path.replaceAll("\\", "/"), path => "\\\\?\\" + path,
    path => path.replaceAll("\\", "\\\\"), path => path.replace("\\", "\\.\\"),
    path => path.replace("\\", "/temp/../"), path => "/" + path.replaceAll("\\", "/") + "/",
    path => path.replace("\\", "\\\\./"), path => path + "/./", path => path + "\\child\\..",
    path => path.replaceAll("\\", "/\\") + "/", path => path,
  ];
  const threads = variants.flatMap((variant, page) => paths.map((path, i) =>
    sample("page-" + page + "-" + i, variant(path), page * 10 + i)));
  await store.refresh("desktop", { threads: threads.slice(0, 20) });
  for (let start = 20; start < threads.length; start += 20) {
    assert.equal(store.observeThreads("desktop", threads.slice(start, start + 20)), true);
  }
  const result = await render(store, threads);
  assert.equal(result.grouped.length, 10);
  assert.equal(result.layout.projectChatKeys.length, 120);
  const assignments = store.threadProjectAssignments.readMemberships().assignments;
  assert.equal(Object.keys(assignments).length, 120);
  assert.equal(result.archived.length, 120);
  for (const [i, root] of paths.entries()) {
    const group = result.grouped.find(item => item.path === root);
    assert.ok(group, root);
    const expected = threads.filter((_, n) => n % paths.length === i);
    assert.deepEqual(group.threadKeys, expected.map(thread => "local:" + thread.id));
    for (const thread of expected) {
      assert.deepEqual(assignments[thread.id], local(group.projectId));
      const archived = result.archived.find(item => item.thread.id === thread.id);
      assert.equal(archived.projectGroupId, "project:local::" + group.projectId);
    }
  }
  // A native lookup without explicit membership must actually fail on this fixture.
  const control = official.jZmj.a(result.tasks, result.groups, []);
  assert.ok(control.flatMap(group => group.threadKeys).length < 120);
});

test("269 remote projectless records suppress provisional groups in both official views", async () => {
  const { threads, snapshot } = fixture();
  const personal = Array.from({ length: 269 }, (_, i) => sample("loose-" + i, i ? "D:\\临时\\" + i : roots[0], i));
  snapshot.projectlessThreadIds = personal.map(thread => thread.id);
  snapshot.threadProjectAssignments["loose-0"] = local("p-rm");
  const store = makeStore({ fetchRemoteProjects: () => snapshot });
  store.observeThreads("desktop", personal.slice(0, 20));
  await store.refresh("desktop", { threads: [...threads.slice(0, 7), ...personal] });
  const result = await render(store, [...threads.slice(0, 7), ...personal]);
  assert.deepEqual(result.grouped.map(group => group.label), names);
  assert.equal(result.layout.chatKeys.length, 269);
  assert.equal(result.grouped.flatMap(group => group.threadKeys).length, 7);
  assert.equal(result.archived.filter(item => item.projectGroupId === null).length, 269);
  assert.equal(store.threadProjectAssignments.readMemberships().projectlessThreadIds.length, 269);
});

test("explicit membership disambiguates duplicate roots and secondary roots for g27P.eW and jZmj.a", async () => {
  const store = makeStore();
  const first = store.projects.createLocal({ name: "主项目", sources: [roots[0], roots[1]] });
  const second = store.projects.createLocal({ name: "另一项目", sources: [roots[0]] });
  const threads = [sample("a", roots[0]), sample("b", roots[1] + "\\."), sample("c", roots[0])];
  store.observeThreads("desktop", threads);
  store.threadProjectAssignments.setMembership({ threadId: "a", assignment: local(first.projectId), projectless: false });
  store.threadProjectAssignments.setProjectless({ threadId: "c", projectless: true });
  const result = await render(store, threads);
  assert.deepEqual(result.grouped.find(g => g.projectId === first.projectId).threadKeys, ["local:a", "local:b"]);
  assert.deepEqual(result.grouped.find(g => g.projectId === second.projectId).threadKeys, []);
  assert.deepEqual(result.archived.map(row => row.projectLabel), ["主项目", "主项目", null]);
  const control = official.g27P.eW({
    localThreads: [threads[0]], projects: result.groups.map(group => ({ ...group, groupId: official.g27P.eR(group) })),
  });
  assert.equal(control[0].projectGroupId, null);
});

test("native alias counting accepts one canonical target and rejects ambiguous mappings", () => {
  const { YZED, jZmj } = official;
  const store = makeStore();
  const concrete = "E:\\Alias\\Repo";
  const p = project("p", "first", [concrete + "\\."]);
  const q = project("q", "second", [concrete + "\\\\"]);
  const probe = [{ key: "local:probe", conversationId: "probe", cwd: concrete, hostId: "local" }];
  function grouped() {
    const projects = store.projectCatalog.readLocalProjects();
    return plain(jZmj.a(probe, YZED.k(projects, store.readWorkspaceRoots()), []));
  }
  store.writeGlobalKey(K.LOCAL_PROJECTS, { p });
  assert.deepEqual(grouped()[0].threadKeys, ["local:probe"]);
  store.writeGlobalKey(K.LOCAL_PROJECTS, { p, q });
  assert.deepEqual(grouped().flatMap(group => group.threadKeys), []);
  store.observeThreads("desktop", probe.map(task => sample(task.conversationId, task.cwd)));
  const assignments = store.threadProjectAssignments.readMemberships().assignments;
  const explicit = jZmj.a(probe, grouped(), [], undefined, { threadProjectAssignments: assignments });
  assert.deepEqual(plain(explicit.flatMap(group => group.threadKeys)), ["local:probe"]);
});
