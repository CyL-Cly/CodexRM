import assert from 'node:assert/strict'
import fs from 'node:fs'
import vm from 'node:vm'
import test from 'node:test'

const source = file => fs.readFileSync(new URL(file, import.meta.url), 'utf8')
const projectCatalogSrc = source('project-catalog.js')
const modelCatalogSrc = source('model-catalog.js')
const overlaySrc = source('overlay.js')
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
  vm.runInContext(modelCatalogSrc, context)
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

test('integrated bridge merges all 5 CCSwitch groups, routes composite keys, switches providers, and renders overlay card', async () => {
  const rpcCalls = []
  const sendCalls = []
  const { context, services, calls } = await createIntegratedClient({
    deviceId: 'dev-models',
    handler: ({ url, body }) => {
      if (url.endsWith('/send')) {
        sendCalls.push(body)
        return { ok: true, raw: { turn: { id: 'turn-1', status: 'inProgress', items: [] } } }
      }
      if (url.endsWith('/rpc')) {
        rpcCalls.push(body)
        if (body.method === 'model/list') {
          return ok({ data: [
            { id: 'gpt-6.3-astra', model: 'gpt-6.3-astra', displayName: '6.3 Astra', isDefault: true, supportedReasoningEfforts: [{ reasoningEffort: 'high', description: 'High' }] },
            { id: 'gpt-reserve', model: 'gpt-reserve', displayName: 'Reserve', supportedReasoningEfforts: [] },
          ], nextCursor: null })
        }
        if (body.method === 'codexrm/model/list') {
          return ok({
            providers: [
              { id: '', runtimeId: '', name: '当前 Codex 配置', aliasOf: 'ccswitch_sub2api', switchableRuntimeId: 'custom', models: [] },
              { id: 'ccswitch_sub2api', runtimeId: 'ccswitch_sub2api', name: '我的sub2api', source: 'CCSwitch', models: [
                { id: 'gpt-6.3-astra', model: 'gpt-6.3-astra', displayName: 'gpt-6.3-astra', isDefault: true },
                { id: 'gpt-reserve', model: 'gpt-reserve', displayName: 'gpt-reserve' },
              ] },
              { id: 'ccswitch_free', runtimeId: 'ccswitch_free', name: 'Free', source: 'CCSwitch', models: [
                { id: 'gpt-5.6-terra', model: 'gpt-5.6-terra', displayName: 'gpt-5.6-terra', isDefault: true },
              ] },
              { id: 'ccswitch_pirten', runtimeId: 'ccswitch_pirten', name: 'Pirten 开发者计划', source: 'CCSwitch', warning: '在线模型列表暂不可用，显示 CCSwitch 已保存的模型', models: [
                { id: 'gpt-6.3-astra', model: 'gpt-6.3-astra', displayName: 'gpt-6.3-astra', isDefault: true },
              ] },
              { id: 'ccswitch_pirten_copy', runtimeId: 'ccswitch_pirten_copy', name: 'Pirten 开发者计划 copy', source: 'CCSwitch', models: [
                { id: 'gpt-6.3-astra', model: 'gpt-6.3-astra', displayName: 'gpt-6.3-astra', isDefault: true },
              ] },
              { id: 'ccswitch_official', runtimeId: 'openai', name: 'OpenAI Official', source: 'CCSwitch 官方模型缓存', models: [
                { id: 'gpt-6-luna', model: 'gpt-6-luna', displayName: '6 Luna' },
              ] },
            ],
            warnings: [],
          })
        }
        if (body.method === 'thread/start') {
          return ok({ thread: { id: 't-new', cwd: 'E:\\work', modelProvider: body.params.codexrmProvider || 'custom', model: body.params.model } })
        }
        if (body.method === 'thread/read') {
          return ok({ thread: { id: body.params.threadId, cwd: 'E:\\work', modelProvider: 'custom', model: 'gpt-6.3-astra' } })
        }
        if (body.method === 'codexrm/thread/switchProvider') {
          return ok({ threadId: body.params.threadId, providerId: body.params.providerId, model: body.params.model })
        }
        if (body.method === 'codexrm/projects/list') return { ok: false, code: -32601, error: { code: -32601, message: 'Unknown' } }
      }
    },
  })

  const manager = services.appServerManagers.openAccount('local')
  const rpc = (method, params) => manager.request({ request: { method, params } })

  const merged = await rpc('model/list', {})
  assert.equal(merged.nextCursor, null)
  const ids = merged.data.map(m => m.id)
  assert.equal(new Set(ids).size, ids.length)
  assert.ok(merged.data.some(m => m.displayName === '6.3 Astra' && m.codexrmProviderId === ''))
  assert.ok(merged.data.some(m => m.displayName === 'Free · gpt-5.6-terra'))
  assert.ok(merged.data.some(m => m.displayName === 'Pirten 开发者计划 · gpt-6.3-astra'))
  assert.ok(merged.data.some(m => m.displayName === 'Pirten 开发者计划 copy · gpt-6.3-astra'))
  assert.ok(merged.data.some(m => m.displayName === 'OpenAI Official · 6 Luna'))

  const freeItem = merged.data.find(m => m.displayName === 'Free · gpt-5.6-terra')
  const started = await rpc('thread/start', { model: freeItem.model, cwd: 'E:\\work' })
  assert.equal(started.thread.id, 't-new')
  const startCall = rpcCalls.findLast(c => c.method === 'thread/start')
  assert.equal(startCall.params.model, 'gpt-5.6-terra')
  assert.equal(startCall.params.codexrmProvider, 'ccswitch_free')

  const pirtenCopyItem = merged.data.find(m => m.displayName === 'Pirten 开发者计划 copy · gpt-6.3-astra')
  const beforeSwitchCount = rpcCalls.filter(c => c.method === 'codexrm/thread/switchProvider').length
  await rpc('turn/start', { threadId: 't-active', model: pirtenCopyItem.model, input: [{ type: 'text', text: 'hello' }] })
  assert.equal(rpcCalls.filter(c => c.method === 'codexrm/thread/switchProvider').length, beforeSwitchCount + 1)
  const switchCall = rpcCalls.findLast(c => c.method === 'codexrm/thread/switchProvider')
  assert.deepEqual(plain(switchCall.params), { threadId: 't-active', providerId: 'ccswitch_pirten_copy', model: 'gpt-6.3-astra' })
  assert.equal(sendCalls[0].model, 'gpt-6.3-astra')
  assert.equal(sendCalls[0].providerId, 'ccswitch_pirten_copy')

  const officialItem = merged.data.find(m => m.displayName === 'OpenAI Official · 6 Luna')
  await assert.rejects(
    rpc('turn/start', { threadId: 't-active', model: officialItem.model, input: [{ type: 'text', text: 'no' }] }),
    /不支持切换到所选模型组/,
  )

  // Verify overlay Settings tab renders CCSwitch model groups and language selector cleanly.
  vm.runInContext(overlaySrc, context)
  const ui = vm.runInContext('STATE.activeDeviceId="dev-models"; ({ STATE, renderSettingsTab })', context)
  ui.STATE.ui.modelCatalog = await context.CodexRM.models.list()
  const html = ui.renderSettingsTab()
  assert.ok(html.includes('id="crm-pref-locale"'))
  assert.ok(html.includes('CCSwitch 模型组'))
  assert.ok(html.includes('Free'))
  assert.ok(html.includes('Pirten 开发者计划'))
  assert.ok(calls.length > 0)
})

test('integrated bridge defaults locale to zh-CN and persists localeOverride changes', async () => {
  const saved = new Map()
  const events = []
  const c1 = await createIntegratedClient({ deviceId: 'dev-loc', savedStorage: saved })
  assert.deepEqual(plain(await c1.services.appInfo.getLocaleInfo()), { ideLocale: 'zh-CN', systemLocale: 'zh-CN' })
  assert.deepEqual(plain(await c1.services.settings.read('localeOverride')), { value: 'zh-CN' })
  assert.equal((await c1.services.settings.readAll()).values.localeOverride, 'zh-CN')
  const sub = c1.services.settings.subscribe(patch => events.push(plain(patch)))
  await c1.services.settings.write('localeOverride', 'en-US')
  assert.deepEqual(plain(await c1.services.appInfo.getLocaleInfo()), { ideLocale: 'en-US', systemLocale: 'en-US' })
  assert.equal(c1.context.document.documentElement.lang, 'en-US')
  assert.deepEqual(events.at(-1), { localeOverride: 'en-US' })
  sub.unsubscribe()

  const c2 = await createIntegratedClient({ deviceId: 'dev-loc', savedStorage: saved })
  assert.deepEqual(plain(await c2.services.appInfo.getLocaleInfo()), { ideLocale: 'en-US', systemLocale: 'en-US' })
  await c2.services.settings.write('localeOverride', null)
  assert.deepEqual(plain(await c2.services.appInfo.getLocaleInfo()), { ideLocale: 'zh-CN', systemLocale: 'zh-CN' })
})

test('integrated bridge syncs 920 threads across 160 Windows projects once and returns complete filtered pages', async () => {
  const projects = [
    '\\\\?\\E:\\root\\2027-01-01\\e-code-js-yarn-shim',
    '\\\\?\\E:\\root\\2027-01-01\\e-code-go-port',
    '\\\\?\\E:\\code\\Go\\workbuddy2api-panel',
    '\\\\?\\C:\\Documents\\期末\\数据结构',
    '\\\\?\\C:\\Documents\\期末\\习近平新时代中国特色社会主义思想概论',
    '\\\\?\\E:\\code\\Go\\Gemini_mcp',
  ]
  for (let i = projects.length; i < 160; i++) projects.push(`\\\\?\\E:\\code\\proj-${i}`)
  const all = Array.from({ length: 920 }, (_, i) => ({
    id: `th-${String(i).padStart(4, '0')}`,
    name: `Thread ${i}`,
    cwd: projects[i < 20 ? i % 6 : (i % projects.length)],
    source: i < 120 ? 'exec' : 'vscode',
    modelProvider: i % 10 === 0 ? 'ccswitch_9ae421939080759e' : 'custom',
    createdAt: 1798800000 - i,
    updatedAt: 1798880000 - i,
    archived: false,
  }))
  let threadListCalls = 0
  const { services } = await createIntegratedClient({
    deviceId: 'dev-many',
    handler: ({ body }) => {
      if (body?.method === 'thread/list') {
        threadListCalls++
        const offset = Number(body.params?.cursor || 0)
        const limit = Number(body.params?.limit || 100)
        const slice = all.slice(offset, offset + limit)
        const nextCursor = offset + limit < all.length ? String(offset + limit) : null
        return ok({ data: slice, nextCursor })
      }
      if (body?.method === 'codexrm/projects/list') return { ok: false, code: -32601, error: { code: -32601, message: 'Unknown' } }
    },
  })

  const yarn = await services.localThreadCatalog.readPage({
    hostId: 'local', limit: 10,
    filter: {
      cwdValues: ['E:\\root\\2027-01-01\\e-code-js-yarn-shim'],
      cwdPrefixes: ['E:\\root\\2027-01-01\\e-code-js-yarn-shim\\'],
    },
  })
  assert.equal(threadListCalls, 10)
  assert.equal(yarn.hasSourceMore, false)
  assert.equal(yarn.nextCursor, null)
  assert.equal(yarn.entries.length, all.filter(t => t.cwd === projects[0]).length)
  assert.equal(await services.localThreadCatalog.readThreadCount('local'), 920)
  assert.equal((await services.localThreadCatalog.readStatus()).hosts[0].isComplete, true)

  for (const rawCwd of [
    'E:\\root\\2027-01-01\\e-code-go-port',
    'E:\\code\\Go\\workbuddy2api-panel',
    'C:\\Documents\\期末\\数据结构',
    'C:\\Documents\\期末\\习近平新时代中国特色社会主义思想概论',
    'E:\\code\\Go\\Gemini_mcp',
  ]) {
    const page = await services.localThreadCatalog.readPage({
      hostId: 'local', limit: 50,
      filter: { cwdValues: [rawCwd], cwdPrefixes: [rawCwd + '\\'] },
    })
    assert.equal(page.hasSourceMore, false)
    assert.equal(page.nextCursor, null)
    const want = all.filter(t => t.cwd === '\\\\?\\' + rawCwd).length
    assert.equal(page.entries.length, want, `count mismatch for ${rawCwd}`)
  }
  assert.equal(threadListCalls, 10)
})
