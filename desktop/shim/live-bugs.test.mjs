import assert from 'node:assert/strict'
import fs from 'node:fs'
import vm from 'node:vm'
import test from 'node:test'

const preload = fs.readFileSync(new URL('preload-shim.js', import.meta.url), 'utf8')
const ok = result => ({ ok: true, result })
const plain = value => JSON.parse(JSON.stringify(value))

async function client(handler = () => undefined) {
  const calls = [], messages = [], listeners = new Map(), saved = new Map(), faviconLinks = []
  let socket, services
  const head = {
    querySelector(selector) {
      return selector === 'link[rel~="icon"]' ? faviconLinks.find(link => /(^|\s)icon(?:\s|$)/i.test(link.rel || '')) || null : null
    },
    appendChild(node) { faviconLinks.push(node); return node },
  }
  const context = vm.createContext({
    Symbol, URL, URLSearchParams, Blob, FormData, Headers, Response, AbortController, ReadableStream,
    TextEncoder, crypto, performance, navigator: {}, console,
    location: new URL('http://127.0.0.1:10001/'),
    document: {
      readyState: 'complete', head,
      createElement(tagName) { return { tagName: tagName.toUpperCase(), rel: '', type: '', href: '' } },
      addEventListener() {}, querySelector() {},
      documentElement: { dataset: {}, style: { setProperty() {} }, classList: { toggle() {} } },
    },
    localStorage: { getItem: key => saved.get(key), setItem: (key, value) => saved.set(key, value) },
    setTimeout(fn, ms) { if (!ms) queueMicrotask(fn); return 1 }, clearTimeout() {}, setInterval() {}, clearInterval() {},
    addEventListener(name, fn) {
      if (!listeners.has(name)) listeners.set(name, [])
      listeners.get(name).push(fn)
    },
    removeEventListener() {},
    dispatchEvent(event) {
      if (event.type === 'message') messages.push(event.data)
      for (const fn of listeners.get(event.type) || []) fn(event)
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
      if (url.endsWith('/bootstrap')) return Response.json({ ok: true, activeDeviceId: 'a', devices: [] })
      if (url.endsWith('/persisted-atoms')) return Response.json({ ok: true })
      return Response.json({ ok: true })
    },
  })
  vm.runInContext('globalThis.window = globalThis', context)
  vm.runInContext(preload, context)
  await context.CodexRM.ready
  vm.runInContext('dispatchEvent({type:"message", source:window, data:{type:"connect-app-host", port:{}}})', context)
  const manager = services.appServerManagers.openAccount('local')
  const rpc = (method, params = {}) => manager.request({ request: { method, params } })
  return { context, services, calls, messages, socket, rpc, faviconLinks }
}

// 509236 builds a millisecond summary from a catalog entry (eg) or an
// app-server Thread (ra), then projects that summary into the task row.
function checkSidebarDates(summary, created, updated, recent) {
  const snapshot = { // offset 2839900
    createdAtMs: summary.createdAt, updatedAtMs: summary.updatedAt,
    recencyAtMs: summary.recencyAt ?? summary.updatedAt,
  }
  for (const tD of [undefined, snapshot]) {
    const tJ = tD?.createdAtMs ?? summary.createdAt
    const t0 = tD?.recencyAtMs ?? summary.recencyAt ?? summary.updatedAt ?? tJ
    const iso = t0 == null ? undefined : new Date(t0).toISOString() // ef, 1198:216624
    assert.equal(iso, new Date(recent).toISOString())
  }
  assert.equal(new Date(summary.recencyAt ?? summary.updatedAt).toISOString(), new Date(recent).toISOString()) // 14333281
  assert.equal(snapshot.createdAtMs, created)
  assert.equal(snapshot.updatedAtMs, updated)
}

test('startup catalog and live observations both survive the 509236 sidebar conversions', async () => {
  const ms = Date.parse('2027-01-02T12:34:56.123Z')
  const threads = [
    { id: 'normal', createdAt: ms / 1000, updatedAt: ms + 1, recencyAt: String((ms + 2) * 1000) },
    { id: 'missing' },
    { id: 'bad', createdAt: 'bad', recencyAt: 9e15, updatedAt: '1e20' },
    { id: 'zero', createdAt: ms, updatedAt: ms + 1, recencyAt: '0' },
    { id: 'turn', createdAt: ms, turns: [{ id: 'last', completedAt: new Date(ms + 2).toISOString() }] },
  ]
  const expected = [[ms, ms + 1, ms + 2], [0, 0, 0], [0, 0, 0], [ms, ms + 1, 0], [ms, ms, ms + 2]]
  const { services } = await client(({ body }) => {
    if (body?.method === 'thread/list') return body.params?.cursor ? ok({ data: [], nextCursor: null }) : ok({ data: threads, nextCursor: 'older' })
    if (body?.method === 'thread/read') return ok({ thread: { ...threads[0], id: body.params.threadId } })
  })
  const catalog = services.localThreadCatalog
  const observed = [], changes = []
  catalog.subscribeThreadObservations(e => observed.push(e.threads))
  catalog.subscribeStatus(() => {}, e => changes.push(e.entries))
  await catalog.requestStartupSync()
  const page = await catalog.readPage({})
  assert.equal(page.nextCursor, 'older')
  assert.equal(page.hasSourceMore, true)
  const cached = await catalog.readEntries(threads.map(t => ({ hostId: 'local', threadId: t.id })))
  const lookup = await catalog.readEntries([{ hostId: 'local', threadId: 'lookup' }])
  assert.equal(changes.length, 1)
  assert.equal(observed.length, 3)
  for (const entries of [changes[0], page.entries, cached, lookup]) {
    assert.equal(entries.length, entries === lookup ? 1 : threads.length)
    entries.forEach((e, i) => {
      const [created, updated, recent] = expected[i]
      checkSidebarDates({
        createdAt: 1e3 * e.sourceCreatedAt, updatedAt: 1e3 * e.sourceUpdatedAt, recencyAt: 1e3 * e.sourceRecencyAt,
      }, created, updated, recent)
      // Offsets 6429843 and 6430031 have no null guard.
      assert.equal(new Date(1e3 * e.sourceCreatedAt).toISOString(), new Date(created).toISOString())
      assert.equal(new Date(1e3 * e.sourceUpdatedAt).toISOString(), new Date(updated).toISOString())
      assert.deepEqual([e.createdAt, e.updatedAt, e.recencyAt], expected[i])
    })
  }
  for (const batch of observed) {
    batch.forEach((t, i) => {
      const last = t.turns.at(-1)
      const recent = t.recencyAt ?? last?.completedAt ?? last?.startedAt
      checkSidebarDates({ createdAt: 1e3 * t.createdAt, updatedAt: 1e3 * t.updatedAt,
        recencyAt: recent == null ? null : 1e3 * recent }, ...expected[i])
    })
  }
})

test('project dates are required milliseconds, while automation and remote client dates are nullable', async () => {
  const ms = Date.parse('2027-01-02T12:34:56.123Z')
  const { services, rpc } = await client(({ body }) => {
    if (body?.method === 'project/list') return ok({ data: [{ created_at: ms / 1000, updatedAt: ms * 1000 }, {}], nextCursor: 'p' })
    if (body?.method === 'project/read') return ok({ project: { createdAt: 'bad', updated_at: new Date(ms).toISOString() } })
    if (body?.method === 'thread/list') return ok({ data: [{ id: 'a', last_run_at: ms / 1000 }, { id: 'b', lastRunAt: 'bad' }] })
    if (body?.method === 'remoteControl/client/list') return ok({ data: [{ lastSeenAt: ms }, { lastSeenAt: 9e15 }] })
  })
  assert.deepEqual(plain(await services.projectCatalog.readLocalProjects()), {})
  assert.deepEqual(plain(await services.projectCatalog.readRemoteProjects()), [])
  const page = await rpc('project/list')
  assert.equal(page.nextCursor, 'p')
  const projects = [...page.data, (await rpc('project/read')).project]
  projects.forEach((r, i) => { // 14649863 / 14649910
    const expected = new Date(i === 1 ? 0 : ms).toISOString()
    assert.equal(new Date(r.createdAt).toISOString(), expected)
    assert.equal(new Date(r.updatedAt).toISOString(), expected)
  })
  const runs = (await rpc('thread/list')).data
  const lastRun = t => t.lastRunAt != null ? new Date(t.lastRunAt).toISOString() : 'never'
  assert.deepEqual([lastRun(runs[0]), lastRun(runs[1])], [new Date(ms).toISOString(), 'never'])
  const clients = (await rpc('remoteControl/client/list')).data
  const lastSeen = r => r.lastSeenAt == null ? null : new Date(1e3 * Number(r.lastSeenAt)).toISOString()
  assert.deepEqual([lastSeen(clients[0]), lastSeen(clients[1])], [new Date(ms).toISOString(), null])
})

test('live fixes sanitize resume, downgrade only listed metadata, and keep real errors', async () => {
  const seen = []
  const { rpc } = await client(({ body, url }) => {
    if (url.endsWith('/rpc')) {
      seen.push(body)
      if (body.method === 'thread/resume') return ok({ thread: { id: 'thread-1', cwd: 'D:\\ExistingWorkspace' } })
      if (body.method === 'thread/read') return Response.json({ error: { code: -32601, message: 'not implemented' } }, { status: 501 })
      if (body.method === 'config/read') return new Response('', { status: 501 })
      return Response.json({ error: { code: -32601, message: 'not implemented' } }, { status: 501 })
    }
  })
  const resumed = await rpc('thread/resume', {
    threadId: 'thread-1', history: [{ id: 'forged' }], path: 'C:\\forged', cwd: 'C:\\forged',
    config: { cwd: 'C:\\forged', model: 'gpt-remote' }, model: 'gpt-remote', effort: 'high', excludeTurns: true,
  })
  assert.equal(resumed.thread.id, 'thread-1')
  const resumeParams = seen.find(call => call.method === 'thread/resume').params
  assert.deepEqual(plain(resumeParams), { threadId: 'thread-1', config: { model: 'gpt-remote' }, model: 'gpt-remote', effort: 'high', excludeTurns: true })

  for (const method of [
    'config/read', 'configRequirements/read', 'plugin/installed', 'plugins/list', 'hooks/list',
    'mcpServerStatus/list', 'permissionProfile/list', 'app/installed', 'thread/attachment/list',
  ]) {
    try { await rpc(method) } catch (error) { throw new Error(`${method}: ${error.message}`) }
  }
  assert.equal((await rpc('account/rateLimits/read')).rateLimits.limitId, 'codex')
  assert.equal((await rpc('account/usage/read')).usage.plan_type, 'plus')
  await assert.rejects(rpc('thread/read', { threadId: 'thread-1' }), /not implemented/)
  await assert.rejects(rpc('fs/readFile', { path: 'x' }), /not implemented/)
})

test('live projectless create-paths rejects on 502 and business errors without shared workspace fallback', async () => {
  const first = await client(({ url, body }) => {
    if (url.endsWith('/workspaces')) return ok({ workspaces: [{ path: 'D:\\ExistingWorkspace' }] })
    if (url.endsWith('/rpc')) {
      if (body.method === 'config/read') return ok({ config: { desktop: { projectlessWorkspaceRoot: 'E:\\root' } } })
      if (body.method === 'codexrm/projectless/create-paths') {
        return Response.json({ error: 'gateway route unavailable' }, { status: 502 })
      }
    }
  })
  first.context.localStorage.setItem('codexrm:workspace:a', 'D:\\ExistingWorkspace')
  await assert.rejects(first.services.projectlessThreads.createPaths({ directoryName: 'demo' }).wait())
  assert.ok(!first.calls.some(c => !c.url.endsWith('/rpc') && c.url.endsWith('/create-paths')))

  const business = await client(({ url, body }) => {
    if (url.endsWith('/workspaces')) return ok({ workspaces: [{ path: 'D:\\ExistingWorkspace' }] })
    if (url.endsWith('/rpc')) {
      if (body.method === 'config/read') return ok({ config: { desktop: { projectlessWorkspaceRoot: null } } })
      if (body.method === 'codexrm/projectless/create-paths') {
        return { ok: false, code: -32602, error: { code: -32602, message: '聊天目录只能创建在合法绝对路径下' } }
      }
    }
  })
  business.context.localStorage.setItem('codexrm:workspace:a', 'D:\\ExistingWorkspace')
  await assert.rejects(
    business.services.projectlessThreads.createPaths({ prompt: 'Hello world' }).wait(),
    /聊天目录只能创建在合法绝对路径下/,
  )
  const createCalls = business.calls.filter(c => c.url.endsWith('/rpc') && c.body?.method === 'codexrm/projectless/create-paths')
  assert.equal(createCalls.length, 1)
  assert.equal(createCalls[0].method, 'POST')
  assert.equal(createCalls[0].url, '/api/client/devices/a/rpc')
  assert.equal(createCalls[0].body.params.path, undefined)
  assert.ok(!JSON.stringify(createCalls[0].body.params).includes('ExistingWorkspace'))
  assert.equal(createCalls[0].body.params.prompt, 'Hello world')
  assert.equal(createCalls[0].body.params.createSplitDirectories, true)
  assert.equal(typeof createCalls[0].body.params.hostId, 'string')

  // -32601 on new method tries legacy codexrm/projects/create-paths with projectless:true once, then fails visibly.
  const legacy = await client(({ url, body }) => {
    if (url.endsWith('/rpc')) {
      if (body.method === 'config/read') return ok({ config: { desktop: { projectlessWorkspaceRoot: 'E:\\legacy-root' } } })
      if (body.method === 'codexrm/projectless/create-paths') {
        return { ok: false, code: -32601, error: { code: -32601, message: 'Unknown method' } }
      }
      if (body.method === 'codexrm/projects/create-paths') {
        if (body.params.projectless !== true) throw new Error('missing projectless opt-in')
        return ok({ cwd: 'E:\\legacy-root\\d\\legacy-demo', workspaceRoot: 'E:\\legacy-root', outputDirectory: 'E:\\legacy-root\\d\\legacy-demo\\outputs' })
      }
    }
  })
  const legacyPaths = await legacy.services.projectlessThreads.createPaths({ directoryName: 'demo' }).wait()
  assert.equal(legacyPaths.cwd, 'E:\\legacy-root\\d\\legacy-demo')
  assert.ok(legacy.calls.some(c => c.body?.method === 'codexrm/projects/create-paths' && c.body.params.projectless === true))

  const legacyMissing = await client(({ url, body }) => {
    if (url.endsWith('/rpc')) {
      if (body.method === 'config/read') return ok({ config: { desktop: {} } })
      if (body.method === 'codexrm/projectless/create-paths' || body.method === 'codexrm/projects/create-paths') {
        return { ok: false, code: -32601, error: { code: -32601, message: 'Unknown CodexRM method' } }
      }
    }
  })
  await assert.rejects(legacyMissing.services.projectlessThreads.createPaths({}).wait(), /升级远端 Agent/)
})

test('live projectless readWorkspaceRoot returns { workspaceRoot } object from config, default-root, or -32601 compat', async () => {
  const configured = await client(({ url, body }) => {
    if (url.endsWith('/rpc') && body?.method === 'config/read') {
      return ok({ config: { desktop: { projectlessWorkspaceRoot: 'E:\\root' } } })
    }
  })
  assert.deepEqual(plain(await configured.services.projectlessThreads.readWorkspaceRoot()), { workspaceRoot: 'E:\\root' })

  const viaDefault = await client(({ url, body }) => {
    if (url.endsWith('/rpc')) {
      if (body.method === 'config/read') return ok({ config: { desktop: {} } })
      if (body.method === 'codexrm/projectless/default-root') return ok({ workspaceRoot: 'C:\\Users\\Remote\\Documents\\Codex' })
    }
  })
  assert.deepEqual(plain(await viaDefault.services.projectlessThreads.readWorkspaceRoot()),
    { workspaceRoot: 'C:\\Users\\Remote\\Documents\\Codex' })

  const compat = await client(({ url, body }) => {
    if (url.endsWith('/workspaces')) return ok({ workspaces: [{ path: 'D:\\ExistingWorkspace' }] })
    if (url.endsWith('/rpc')) {
      if (body.method === 'config/read') return ok({ config: { desktop: { projectlessWorkspaceRoot: null } } })
      if (body.method === 'codexrm/projectless/default-root') {
        return { ok: false, code: -32601, error: { code: -32601, message: 'Unknown method' } }
      }
    }
  })
  assert.deepEqual(plain(await compat.services.projectlessThreads.readWorkspaceRoot()), { workspaceRoot: 'D:\\ExistingWorkspace' })

  const denied = await client(({ url, body }) => {
    if (url.endsWith('/rpc')) {
      if (body.method === 'config/read') return ok({ config: { desktop: { projectlessWorkspaceRoot: null } } })
      if (body.method === 'codexrm/projectless/default-root') {
        return { ok: false, code: -32602, error: { code: -32602, message: '远端目录权限不足' } }
      }
    }
  })
  await assert.rejects(denied.services.projectlessThreads.readWorkspaceRoot(), /远端目录权限不足/)
})

test('inline favicon and Usage quota route stay type-safe', async () => {
  const { context, services, faviconLinks } = await client()
  assert.equal(faviconLinks.length, 1)
  assert.equal(faviconLinks[0].type, 'image/svg+xml')
  assert.match(faviconLinks[0].href, /^data:image\/svg\+xml,/)
  const usageRpc = await services.appServerManagers.openAccount('local').request({ request: { method: 'account/usage/read' } })
  assert.equal(usageRpc.usage.plan_type, 'plus')
  const { response } = await services.httpFetch.fetch(1, { url: 'https://example.invalid/backend-api/wham/usage' })
  const quota = await new Response(response.body).json()
  assert.equal(quota.rate_limit.limit_reached, false)
  assert.equal(quota.additional_rate_limits.length, 0)
  assert.equal(context.__CodexRMDebug.errors.some(error => /TypeError/.test(error.message)), false)
})
