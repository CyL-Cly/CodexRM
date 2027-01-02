import assert from 'node:assert/strict'
import fs from 'node:fs'
import vm from 'node:vm'
import test from 'node:test'

const source = file => fs.readFileSync(new URL(file, import.meta.url), 'utf8')
const projectCatalogSrc = source('project-catalog.js')
const preloadSrc = source('preload-shim.js')
const plain = value => JSON.parse(JSON.stringify(value))
const ok = result => ({ ok: true, result })

async function createIntegratedClient({ deviceId = 'dev-a', savedStorage = new Map(), persistedAtoms = {}, handler = () => undefined } = {}) {
  const calls = [], messages = [], listeners = new Map(), timers = []
  let services, socket
  const context = vm.createContext({
    Symbol, URL, URLSearchParams, Blob, FormData, Headers, Response, AbortController, ReadableStream,
    TextEncoder, crypto, performance, navigator: {}, console,
    location: new URL('http://127.0.0.1:10001/'),
    document: {
      readyState: 'loading', addEventListener() {}, querySelector() { return null },
      documentElement: { dataset: {}, style: { setProperty() {} }, classList: { toggle() {} } },
    },
    localStorage: {
      getItem: k => savedStorage.has(k) ? savedStorage.get(k) : null,
      setItem: (k, v) => savedStorage.set(k, String(v)),
      removeItem: k => savedStorage.delete(k),
    },
    setTimeout(fn, ms) {
      if (!ms) queueMicrotask(fn)
      else timers.push(fn)
      return timers.length
    },
    clearTimeout() {},
    setInterval() { return 1 },
    clearInterval() {},
    addEventListener(name, fn) {
      if (!listeners.has(name)) listeners.set(name, [])
      listeners.get(name).push(fn)
    },
    removeEventListener() {},
    dispatchEvent(e) {
      if (e.type === 'message') messages.push(e.data)
      for (const fn of listeners.get(e.type) || []) fn(e)
    },
    CustomEvent: class { constructor(type, init) { Object.assign(this, { type }, init) } },
    MessageEvent: class { constructor(type, init) { Object.assign(this, { type }, init) } },
    WebSocket: class { constructor(url) { this.url = url; socket = this } },
    __crmSwManagers: { local: {} },
    __crmCapnweb: {
      RpcTarget: class {},
      createHostSession(port, host) {
        services = host.services
        return { remoteMain: { onRpcBroken() {} } }
      },
    },
    async fetch(url, options = {}) {
      const body = typeof options.body === 'string' ? JSON.parse(options.body) : options.body
      const call = { url, ...options, body }
      calls.push(call)
      const result = await handler(call)
      if (result instanceof Response) return result
      if (result !== undefined) return Response.json(result)
      if (url.endsWith('/bootstrap')) return Response.json({ ok: true, activeDeviceId: deviceId, devices: [] })
      if (url.includes('/persisted-atoms')) {
        if ((options.method || 'GET').toUpperCase() === 'GET') return Response.json({ state: persistedAtoms })
        Object.assign(persistedAtoms, body?.state || {})
        return Response.json({ ok: true, state: persistedAtoms })
      }
      if (url.endsWith('/drafts') || url.includes('/drafts?')) return Response.json({ ok: true, drafts: [] })
      if (url.endsWith('/workspaces')) return Response.json(ok({ workspaces: [] }))
      if (url.endsWith('/rpc')) return Response.json(ok({ data: [] }))
      return Response.json({ ok: true })
    },
  })
  vm.runInContext('globalThis.window = globalThis', context)
  vm.runInContext(projectCatalogSrc, context)
  vm.runInContext(preloadSrc, context)
  await context.CodexRM.ready
  vm.runInContext('dispatchEvent({type:"message", source:window, data:{type:"connect-app-host", port:{}}})', context)
  return { context, services, calls, messages, socket, savedStorage, persistedAtoms, timers }
}

test('integrated bridge imports remote official snapshot, syncs defaults, and keeps internal storage keys out of renderer atoms', async () => {
  const snapshot = {
    available: true,
    localProjects: {
      'p-rm': { id: 'p-rm', name: 'CodexRM', rootPaths: ['E:\\code\\multi-platform\\CodexRM'], createdAt: 1798800000000, updatedAt: 1798803600000 },
      'p-xg': { id: 'p-xg', name: '习近平新时代中国特色社会主义思想概论', rootPaths: ['C:\\Documents\\期末\\习近平新时代中国特色社会主义思想概论'], createdAt: 1798800001000, updatedAt: 1798803601000 },
      'p-ds': { id: 'p-ds', name: '数据结构', rootPaths: ['D:\\课程\\数据结构'], createdAt: 1798800002000, updatedAt: 1798803602000 },
      'p-gc': { id: 'p-gc', name: 'gitcode', rootPaths: ['E:\\code\\gitcode'], createdAt: 1798800003000, updatedAt: 1798803603000 },
      'p-de': { id: 'p-de', name: '数字电子技术基础', rootPaths: ['D:\\课程\\数字电子技术基础'], createdAt: 1798800004000, updatedAt: 1798803604000 },
      'p-wb': { id: 'p-wb', name: 'workbuddy2api-panel', rootPaths: ['E:\\code\\Go\\workbuddy2api-panel'], createdAt: 1798800005000, updatedAt: 1798803605000 },
    },
    projectOrder: ['p-rm', 'p-xg', 'p-ds', 'p-gc', 'p-de', 'p-wb'],
    pinnedProjectIds: [],
    projectAppearances: { 'p-rm': { color: 'blue', marker: { kind: 'icon', icon: 'terminal' } } },
    threadProjectAssignments: { 't-pin': { projectKind: 'local', projectId: 'p-rm' } },
    projectlessThreadIds: ['t-free'],
    sidebarProjectThreadOrders: { 'p-rm': { threadIds: ['t-pin'] } },
  }
  const { services } = await createIntegratedClient({
    persistedAtoms: { 'codexrm:projects:v1:dev-a': { schemaVersion: 1 } },
    handler: ({ url, body }) => {
      if (url.endsWith('/workspaces')) return ok({ workspaces: [{ path: 'E:\\code\\extra-ws' }] })
      if (url.endsWith('/rpc')) {
        if (body.method === 'codexrm/projects/list') return ok(snapshot)
        if (body.method === 'codexrm/thread/pins') return ok({ ids: ['t-pin'] })
      }
    },
  })

  const projects = plain(await services.projectCatalog.readLocalProjects())
  assert.ok(projects['p-rm'])
  assert.equal(projects['p-xg'].name, '习近平新时代中国特色社会主义思想概论')
  const extra = Object.values(projects).find(p => p.rootPaths.includes('E:\\code\\extra-ws'))
  assert.ok(extra, 'saved workspace not in snapshot should also appear as a project')
  assert.deepEqual(plain(await services.projectPresentation.readOrder()), snapshot.projectOrder)
  assert.deepEqual(plain(await services.projectPresentation.readAppearances()), snapshot.projectAppearances)
  assert.deepEqual(plain(await services.pinnedThreads.list({})), {
    threadIds: ['t-pin'],
    serverOrderedThreadIds: ['t-pin'],
    threadIdsByHostId: { local: ['t-pin'] },
  })
  const roots = plain(await services.workspaceRoots.read('req-1', { hostId: 'local' }))
  assert.ok(roots.roots.includes('E:\\code\\multi-platform\\CodexRM'))
  assert.ok(roots.roots.includes('E:\\code\\extra-ws'))

  let initialAtoms = null
  const lease = await services.applicationState.subscribePersistedAtoms(payload => {
    if (payload.state) initialAtoms = payload.state
  })
  lease.unsubscribe()
  assert.equal(initialAtoms['flat-project-sidebar-preferences-v1'].mode, 'project')
  assert.equal(initialAtoms['sidebar-project-list-expanded-v1'], true)
  assert.equal(Object.keys(initialAtoms).some(k => k.startsWith('codexrm:projects:')), false)

  // Verify applicationState.read stays synced with specialized reads.
  assert.deepEqual(plain((await services.applicationState.read('local-projects')).value), projects)
  assert.deepEqual(plain((await services.applicationState.read('project-order')).value), snapshot.projectOrder)
})

test('integrated bridge falls back to paginated thread/list cwd derivation on older agents and isolates devices', async () => {
  const mkThreads = (prefix, count, cwds) => Array.from({ length: count }, (_, i) => ({
    id: `${prefix}-${i}`,
    name: `会话 ${i}`,
    cwd: cwds[i % cwds.length],
    updatedAt: 1798800000 + i,
  }))
  const cwdsA = [
    'E:\\code\\multi-platform\\CodexRM',
    'e:/code/multi-platform/CodexRM/',
    '\\\\?\\E:\\code\\multi-platform\\CodexRM',
    'C:\\课程\\数据结构',
    'C:\\课程\\.\\数据结构\\',
    'E:\\课程\\数据结构',
    '~',
  ]
  const page1 = mkThreads('ta', 50, cwdsA)
  const page2 = mkThreads('tb', 50, cwdsA)
  const page3 = mkThreads('tc', 20, cwdsA)
  const saved = new Map()
  const persisted = {}

  const clientA = await createIntegratedClient({
    deviceId: 'dev-a',
    savedStorage: saved,
    persistedAtoms: persisted,
    handler: ({ url, body }) => {
      if (url.endsWith('/workspaces')) return ok({ workspaces: [{ path: 'E:\\code\\multi-platform\\CodexRM' }] })
      if (url.endsWith('/rpc')) {
        if (body.method === 'codexrm/projects/list') return { ok: false, code: -32601, error: { code: -32601, message: 'Unknown CodexRM method' } }
        if (body.method === 'codexrm/thread/pins') return { ok: false, code: -32601, error: { code: -32601, message: 'Unknown CodexRM method' } }
        if (body.method === 'thread/list') {
          if (!body.params.cursor) return ok({ data: page1, nextCursor: 'p2' })
          if (body.params.cursor === 'p2') return ok({ data: page2, nextCursor: 'p3' })
          if (body.params.cursor === 'p3') return ok({ data: page3, nextCursor: null })
        }
      }
    },
  })

  await clientA.services.localThreadCatalog.requestSync(['local'])
  const projectsA = plain(await clientA.services.projectCatalog.readLocalProjects())
  // Should create exactly 3 projects: E:\...\CodexRM, C:\课程\数据结构, E:\课程\数据结构 (not '~' and not duplicates).
  assert.equal(Object.keys(projectsA).length, 3, JSON.stringify(projectsA))
  const membershipsA = plain(await clientA.services.threadProjectAssignments.readMemberships())
  assert.equal(membershipsA.assignments['ta-0'].projectKind, 'local')
  assert.equal(membershipsA.assignments['ta-1'].projectId, membershipsA.assignments['ta-0'].projectId)
  assert.equal(membershipsA.assignments['ta-2'].projectId, membershipsA.assignments['ta-0'].projectId)
  assert.notEqual(membershipsA.assignments['ta-3'].projectId, membershipsA.assignments['ta-5'].projectId)
  assert.equal(membershipsA.assignments['ta-6'], undefined)

  // Normalized filter works through readCatalogPage even with trailing slash and lowercase drive.
  const filtered = await clientA.services.localThreadCatalog.readPage({
    filter: { cwdValues: ['e:/code/multi-platform/CodexRM/'] },
  })
  assert.ok(filtered.entries.length > 0)
  assert.ok(filtered.entries.every(e => /codexrm/i.test(e.cwd)))

  // Pin project and move thread to projectless via official APIs.
  const codexRmId = membershipsA.assignments['ta-0'].projectId
  await clientA.services.projectPresentation.setPinnedProjects([codexRmId])
  assert.deepEqual(plain(await clientA.services.projectPresentation.readPinnedProjects()), [codexRmId])
  await clientA.services.threadProjectAssignments.setMembership({
    threadId: 'ta-0', assignment: null, projectless: true, hostId: 'local',
  })
  const afterMove = plain(await clientA.services.threadProjectAssignments.readMemberships())
  assert.equal(afterMove.assignments['ta-0'], undefined)
  assert.ok(afterMove.projectlessThreadIds.includes('ta-0'))

  // Switch to device B: zero bleed from device A.
  const clientB = await createIntegratedClient({
    deviceId: 'dev-b',
    savedStorage: saved,
    persistedAtoms: persisted,
    handler: ({ url, body }) => {
      if (url.endsWith('/workspaces')) return ok({ workspaces: [{ path: 'D:\\OtherDevice\\RepoB' }] })
      if (url.endsWith('/rpc')) {
        if (body.method === 'codexrm/projects/list') return { ok: false, code: -32601, error: { code: -32601, message: 'Unknown CodexRM method' } }
      }
    },
  })
  const projectsB = plain(await clientB.services.projectCatalog.readLocalProjects())
  assert.equal(Object.keys(projectsB).length, 1)
  assert.equal(Object.values(projectsB)[0].name, 'RepoB')
  assert.deepEqual(plain(await clientB.services.projectPresentation.readPinnedProjects()), [])
})

test('integrated bridge implements findExistingPaths, readHomePaths, and scoped applicationState.subscribe', async () => {
  const { services } = await createIntegratedClient({
    deviceId: 'dev-sub',
    handler: ({ url, body }) => {
      if (url.endsWith('/workspaces')) return ok({ workspaces: [{ path: 'E:\\code\\multi-platform\\CodexRM' }] })
      if (url.endsWith('/rpc') && body.method === 'codexrm/projects/list') {
        return { ok: false, code: -32601, error: { code: -32601, message: 'Unknown CodexRM method' } }
      }
    },
  })

  const exists = plain(await services.workspaceFiles.findExistingPaths({ hostId: 'local', paths: ['E:\\A', 'C:\\中文'] }))
  assert.deepEqual(exists, { existingPaths: ['E:\\A', 'C:\\中文'] })
  const homes = plain(await services.executionPaths.readHomePaths({ hostId: 'local' }))
  assert.ok(homes.codexHome && homes.homeDirectory)

  const appEvents = [], lifecycleEvents = [], sessionEvents = []
  const l1 = services.applicationState.subscribe(keys => appEvents.push(keys))
  const l2 = services.appServerLifecycle.subscribe(keys => lifecycleEvents.push(keys))
  const l3 = services.clientSessions.subscribe(keys => sessionEvents.push(keys))

  await services.localThreadCatalog.readPage({ limit: 10 })
  await services.projects.createLocal({ name: '新建项目', sources: ['D:\\新建项目'] })
  assert.ok(appEvents.some(keys => Array.isArray(keys) && keys.includes('local-projects')))
  assert.ok(appEvents.some(keys => Array.isArray(keys) && keys.includes('thread-project-assignments')))
  assert.equal(lifecycleEvents.length, 0)
  assert.equal(sessionEvents.length, 0)

  l1.unsubscribe(); l2.unsubscribe(); l3.unsubscribe()
})
