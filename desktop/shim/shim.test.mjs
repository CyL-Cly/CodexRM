import assert from 'node:assert/strict'
import fs from 'node:fs'
import vm from 'node:vm'
import test from 'node:test'

const source = file => fs.readFileSync(new URL(file, import.meta.url), 'utf8')
const preload = source('preload-shim.js')
const overlay = source('overlay.js')
const plain = value => JSON.parse(JSON.stringify(value))
const ok = result => ({ ok: true, result })

async function client(handler = () => undefined, sw = {}) {
  const calls = [], messages = [], listeners = new Map(), saved = new Map()
  let socket, services
  const context = vm.createContext({
    Symbol, URL, URLSearchParams, Blob, FormData, Headers, Response, AbortController, ReadableStream,
    TextEncoder, crypto, performance, navigator: {}, console,
    location: new URL('http://127.0.0.1:10001/'),
    document: {
      readyState: 'loading', addEventListener() {}, querySelector() {},
      documentElement: { dataset: {}, style: { setProperty() {} }, classList: { toggle() {} } },
    },
    localStorage: { getItem: k => saved.get(k), setItem: (k, v) => saved.set(k, v) },
    setTimeout(fn, ms) { if (!ms) queueMicrotask(fn) }, clearTimeout() {}, setInterval() {}, clearInterval() {},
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
    __crmSwManagers: { local: sw },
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
      if (url.endsWith('/create-paths')) return Response.json({error:'unknown method'}, {status:502})
      if (url.endsWith('/workspaces')) return Response.json(ok({ workspaces: [{ path: '/work' }] }))
      if (url.endsWith('/rpc')) return Response.json(ok({ data: [] }))
      return Response.json({ ok: true })
    },
  })
  vm.runInContext('globalThis.window = globalThis', context)
  vm.runInContext(preload, context)
  await context.CodexRM.ready
  vm.runInContext('dispatchEvent({type:"message", source:window, data:{type:"connect-app-host", port:{}}})', context)
  const manager = services.appServerManagers.openAccount('local')
  const rpc = (method, params) => manager.request({ request: { method, params } })
  const event = (message, deviceId = 'a') => socket.onmessage({ data: JSON.stringify({ type: 'agent.message', payload: { deviceId, message } }) })
  function drawer() {
    vm.runInContext(overlay, context)
    return vm.runInContext(`STATE.activeDeviceId='a'; ({
      STATE, TABS, api, receiptBadge, renderTabContent, renderQueueTab, renderTransfersTab, handleAction,
      browseWorkspace, verifyOwnership, retryDirect, installHostAndBridgeListeners, handleTrayAction
    })`, context)
  }
  return { context, services, calls, socket, messages, event, rpc, manager, drawer, saved }
}

test('quota and every Usage subview have non-null data contracts', async () => {
  const { rpc, services, calls } = await client()
  const limits = await rpc('account/rateLimits/read')
  assert.deepEqual(plain(limits.rateLimits), { limitId: 'codex', limitName: 'codex', primary: null, secondary: null, credits: null, planType: 'plus' })
  assert.equal(limits.rateLimitsByLimitId.codex, limits.rateLimits)
  assert.equal((await rpc('account/usage/read')).usage.plan_type, 'plus')
  const read = async path => {
    const { response } = await services.httpFetch.fetch(1, { url: 'https://example.invalid/backend-api' + path })
    return new Response(response.body).json()
  }
  const usage = await read('/wham/usage?test')
  assert.ok(usage.rate_limit.allowed)
  assert.deepEqual(usage.additional_rate_limits, [])
  assert.equal(usage.credits.has_credits, false)
  for (const [path, attr] of Object.entries({
    'daily-workspace-user-token-usage-breakdown': 'data', 'daily-token-usage-breakdown': 'data',
    'credit-usage-events': 'data', 'daily-workspace-user-credit-usage': 'series',
    'thread_usage/query': 'threads', 'thread_usage/query_v2': 'threads', 'chatpass/apps': 'items',
    'plan_limit_balance_history': 'points', 'plan_limit_history': 'periods',
  })) assert.deepEqual((await read('/wham/usage/' + path))[attr].map(x => x), [])
  assert.deepEqual((await read('/wham/rate-limit-reset-credits/history')).events, [])
  assert.equal((await read('/pageConfigs/usage_limits')).show_buy_credits, false)
  assert.ok(calls.every(c => c.url.startsWith('/api/client/')))
})

test('cookie-only WebSocket, JSON, raw file and overlay mutation headers', async () => {
  const { context, calls, socket, drawer } = await client()
  assert.equal(socket.url, 'ws://127.0.0.1:10001/api/client/ws')
  const ui = drawer()
  for (const method of ['POST', 'put', 'PATCH', 'DELETE']) {
    await context.CodexRM.api('/api/client/test', { method, body: {} })
    await ui.api('/api/client/test', { method, body: {} })
  }
  await context.fetch('/api/client/stage-file', { method: 'POST', body: new Blob(['demo']) })
  const mutations = calls.filter(c => c.method && c.method !== 'GET')
  assert.equal(mutations.length, 9)
  for (const c of mutations) {
    assert.equal(new Headers(c.headers).get('X-CodexRM-CSRF'), '1')
    assert.equal(c.credentials, 'same-origin')
    assert.ok(!c.url.includes('token='))
  }
})

test('fallback manager and native bus preserve structured ambiguous errors', async () => {
  const { rpc, services, messages } = await client(({ url }) => url.endsWith('/rpc') ? {
    ok: false, error: { code: -32098, message: 'outcome unknown', data: { ambiguous: true } }, result: {},
  } : undefined)
  await assert.rejects(rpc('thread/read'), e => e.code === -32098 && e.data.ambiguous && e.message === 'outcome unknown')
  await services.appServer.request({ request: { id: 9, method: 'thread/read' } })
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(messages.find(m => m.message?.id === 9).message.error.data.ambiguous, true)
})

test('projectless task creates paths through generic device RPC with prompt and split defaults', async () => {
  const { services, calls } = await client(({ url, body }) => {
    if (url.endsWith('/rpc') && body?.method === 'config/read') return ok({ config: { desktop: { projectlessWorkspaceRoot: '/linux/root' } } })
    if (url.endsWith('/rpc') && body?.method === 'codexrm/projectless/create-paths') {
      return ok({ cwd: '/linux/root/2027-01-02/example', workspaceRoot: '/linux/root', outputDirectory: '/linux/root/2027-01-02/example/outputs' })
    }
  })
  const paths = await services.projectlessThreads.createPaths({ directoryName: 'example', prompt: 'Build example' }).wait()
  assert.deepEqual(plain(paths), {
    cwd: '/linux/root/2027-01-02/example',
    workspaceRoot: '/linux/root',
    outputDirectory: '/linux/root/2027-01-02/example/outputs',
  })
  const rpcCall = calls.filter(c => c.url === '/api/client/devices/a/rpc' && c.body?.method === 'codexrm/projectless/create-paths').at(-1)
  assert.equal(rpcCall.method, 'POST')
  assert.equal(rpcCall.url, '/api/client/devices/a/rpc')
  assert.equal(rpcCall.body.params.directoryName, 'example')
  assert.equal(rpcCall.body.params.prompt, 'Build example')
  assert.equal(rpcCall.body.params.createSplitDirectories, true)
  assert.equal(rpcCall.body.params.path, '/linux/root')
})

test('projectless task keeps task handle contract, rejects business errors without fallback, and honors abort', async () => {
  let failMode = null
  const { services } = await client(({ url, body }) => {
    if (url.endsWith('/rpc') && body?.method === 'config/read') return ok({ config: { desktop: {} } })
    if (url.endsWith('/rpc') && body?.method === 'codexrm/projectless/default-root') return ok({ workspaceRoot: '/remote/Documents/Codex' })
    if (url.endsWith('/rpc') && body?.method === 'codexrm/projectless/create-paths') {
      if (failMode === 'denied') return { ok: false, code: -32602, error: { code: -32602, message: '目录创建权限不足' } }
      if (failMode === 'offline') return { ok: false, code: -32050, error: { code: -32050, message: 'offline' } }
      return ok({
        cwd: '/remote/Documents/Codex/2027-01-02/example',
        workspaceRoot: '/remote/Documents/Codex',
        outputDirectory: '/remote/Documents/Codex/2027-01-02/example/outputs',
      })
    }
  })
  const root = await services.projectlessThreads.readWorkspaceRoot()
  assert.deepEqual(plain(root), { workspaceRoot: '/remote/Documents/Codex' })
  const task = services.projectlessThreads.createPaths({ directoryName: 'example' })
  for (const k of ['wait', 'cancel', 'onRpcBroken', Symbol.dispose]) assert.equal(typeof task[k], 'function')
  const paths = plain(await task.wait())
  assert.ok(paths.cwd.startsWith('/remote/Documents/Codex/'))
  assert.notEqual(paths.cwd, '/work')
  assert.notEqual(paths.cwd, paths.workspaceRoot)
  task[Symbol.dispose]()

  failMode = 'denied'
  await assert.rejects(services.projectlessThreads.createPaths().wait(), /目录创建权限不足/)

  const cancelled = services.projectlessThreads.createPaths()
  cancelled.cancel()
  await assert.rejects(cancelled.wait(), { name: 'AbortError' })

  failMode = 'offline'
  await assert.rejects(services.projectlessThreads.createPaths().wait(), /offline/)
})

test('native history attaches actual turns, cursors, tools, diffs, conflict flags and scoped Markdown links', async () => {
  const items = [
    { type: 'userMessage', content: [{ type: 'text', text: 'hello' }] },
    { type: 'agentMessage', text: '[file](sandbox:/work/A%20B.md) [bare](README.md) [site](https://example.invalid) [parent](../other)' },
    { type: 'reasoning', summary: ['thinking'], content: [] },
    { type: 'commandExecution', command: 'echo hello', aggregatedOutput: 'hello' },
    { type: 'fileChange', changes: [{ path: 'index.js', diff: '+ OK' }] },
  ]
  const { rpc, context, drawer, calls } = await client(({ body }) => {
    if (body?.method === 'thread/turns/list') return ok({ data: [{ id: '2', items }, { id: '1' }], nextCursor: 'older', backwardsCursor: 'later' })
    if (body?.method === 'thread/read' || body?.method === 'thread/resume') return {
      ...ok({ thread: { id: 't', cwd: '/remote', historyMode: 'paginated' } }), readOnly: true, conflict: true,
    }
  })
  const resumed = await rpc('thread/resume', { threadId: 't', excludeTurns: true, initialTurnsPage: { limit: 5 } })
  assert.equal(resumed.readOnly && resumed.conflict, true)
  assert.deepEqual(plain(resumed.initialTurnsPage.data[0].items), items)
  assert.deepEqual(plain(resumed.thread.turns.map(t => t.id)), ['1', '2'])
  assert.deepEqual(plain(resumed.thread.turns[0].items), [])
  assert.equal(resumed.initialTurnsPage.backwardsCursor, 'later')
  assert.equal(resumed.nextCursor, 'older')
  assert.equal((await rpc('thread/read', { threadId: 't', includeTurns: true })).thread.turns.length, 2)
  const ui = drawer()
  const files = context.CodexRM.mentionedFiles()
  assert.equal(files.length, 2)
  assert.match(ui.renderTransfersTab(), /A B.md/)
  const file = files.find(f => f.path === '/work/A B.md')
  await ui.handleAction('download-mentioned-file', { dataset: { thread: 't', path: file.path, device: 'a' } })
  assert.deepEqual(calls.at(-1).body, { threadId: 't', mentioned: true, path: '/work/A B.md' })
})

test('thread timestamps accept wire units, numeric text, RFC3339 and cross-realm Dates', async () => {
  const ms = Date.parse('2027-01-02T12:34:56.123Z')
  const values = [
    [ms / 1000, ms], [ms, ms], [ms * 1000, ms], [ms * 1e6, ms],
    [String(ms / 1000), ms], [String(ms), ms], [String(ms * 1000), ms], [ms + '000000', ms],
    ['  +1.7e9  ', 1700000000000], ['-1.7e12', -1700000000000], ['-.25', -250], ['-123.5', -123500],
    [0, 0], ['0', 0], ['0.0', 0], [-ms, -ms], [-ms * 1000, -ms], [-ms * 1e6, -ms],
    ['2027-01-02T12:34:56.123Z', ms], ['2027-01-02T07:34:56.123-05:00', ms],
    [new Date(ms), ms], [8640000000000000, 8640000000000000], [new Date(8640000000000000), 8640000000000000],
    [new Date(-8640000000000000), -8640000000000000],
  ]
  // Bypass JSON serialization for values that JSON would stringify or turn into null.
  const { rpc } = await client(({ body }) => {
    if (body?.method === 'thread/list') return Object.assign(Response.json({}), {
      json: async () => ok({ data: values.map(([v], i) => ({
        id: String(i), createdAt: v, updated_at: v, recencyAt: v, sourceCreatedAt: v, source_updated_at: v, lastRunAt: v,
      })) }),
    })
  })
  const { data } = await rpc('thread/list')
  assert.equal(data.length, values.length)
  data.forEach((t, i) => {
    const [input, expected] = values[i]
    for (const field of ['createdAt', 'updatedAt', 'updated_at', 'recencyAt', 'sourceCreatedAt', 'sourceUpdatedAt', 'source_updated_at']) {
      assert.equal(t[field], expected / 1000, field + ' for ' + input)
      assert.equal(new Date(t[field] * 1000).toISOString(), new Date(expected).toISOString())
    }
    assert.equal(t.lastRunAt, expected)
  })
})

test('invalid dates fall back by field and never hide a valid zero or a usable snake_case value', async () => {
  const invalid = [NaN, Infinity, -Infinity, '', ' ', 'not-a-date', '2027-99-99', {}, [], true, 1e20, -1e20,
    9e15, -9e15, 8640000000000001, '1e309', '0x10', '9e15', '2027-02-30', new Date(NaN), undefined, null]
  const { rpc } = await client(({ body }) => {
    if (body?.method === 'thread/list') return Object.assign(Response.json({}), {
      json: async () => ok({ data: invalid.flatMap((v, i) => [
        { id: 'bad-' + i, createdAt: v, updatedAt: v, recencyAt: v, lastRunAt: v },
        { id: 'alias-' + i, createdAt: v, created_at: '10', updatedAt: 0, updated_at: 8,
          recencyAt: v, recency_at: 0, sourceCreatedAt: v, source_created_at: 20, sourceUpdatedAt: v, source_updated_at: 30 },
      ]) }),
    })
  })
  const { data } = await rpc('thread/list')
  for (let i = 0; i < data.length; i += 2) {
    const t = data[i], alias = data[i + 1]
    assert.deepEqual([t.createdAt, t.updatedAt, t.recencyAt, t.lastRunAt], [0, 0, null, null], t.id)
    assert.deepEqual([alias.createdAt, alias.updatedAt, alias.updated_at, alias.recencyAt, alias.sourceCreatedAt, alias.sourceUpdatedAt],
      [10, 0, 0, 0, 20, 30], alias.id)
  }
})

test('RPC thread timestamps retain cursors, metadata, search hits, and the original fork identity', async () => {
  const ms = 1798761600123
  const turn = { id: 'turn', started_at: ms * 1000, completedAt: 'bad', items: [{ type: 'other', createdAt: 'opaque' }] }
  const thread = { id: 't', created_at: ms, updatedAt: ms * 1000, recencyAt: '0', turns: [turn] }
  const metadata = { nextCursor: 'next', backwardsCursor: 'prev', total: 1 }
  const { services, messages, rpc } = await client(({ body }) => {
    const method = body?.method
    if (method === 'thread/list') return { ...ok({ data: [thread], ...metadata }), cached: true, cachedAt: ms, readOnly: true }
    if (method === 'thread/loaded/list') return ok({ data: ['t'], ...metadata })
    if (method === 'codexrm/thread/search') return ok({ hits: [{ ...thread, snippet: 'match' }, { thread, turnId: 'turn' }], ...metadata })
    if (method === 'thread/turns/list') return ok({ turns: [turn], ...metadata })
    if (method?.startsWith('thread/')) return ok({ thread, ...metadata })
  })
  function check(t) {
    assert.equal(t.id, 't')
    assert.deepEqual([t.createdAt, t.updatedAt, t.recencyAt], [ms / 1000, ms / 1000, 0])
    assert.equal(t.turns[0].startedAt, ms / 1000)
    assert.equal(t.turns[0].completedAt, null)
    assert.equal(t.turns[0].items[0].createdAt, 'opaque')
  }
  const list = await rpc('thread/list')
  check(list.data[0])
  assert.deepEqual([list.nextCursor, list.backwardsCursor, list.total, list.cached, list.cachedAt, list.readOnly],
    ['next', 'prev', 1, true, ms, true])
  await services.appServer.request({ request: { id: 45, method: 'thread/list' } })
  await new Promise(resolve => setImmediate(resolve))
  check(messages.find(m => m.message?.id === 45).message.result.data[0])
  assert.deepEqual(plain(await rpc('thread/loaded/list')), { data: ['t'], ...metadata })
  for (const method of ['thread/read', 'thread/resume', 'thread/start', 'thread/fork', 'thread/rollback', 'thread/archive', 'thread/unarchive']) {
    const result = await rpc(method, method === 'thread/fork' ? { threadId: 'parent' } : {})
    check(result.thread)
    assert.equal(result.nextCursor, 'next')
  }
  const page = await rpc('thread/turns/list', { threadId: 't' })
  assert.equal(page.data[0].startedAt, ms / 1000)
  assert.equal(page.turns[0].startedAt, ms / 1000)
  const resumed = await rpc('thread/resume', { threadId: 't', initialTurnsPage: { limit: 1 } })
  check(resumed.initialTurnsPage.thread)
  assert.equal(resumed.initialTurnsPage.data[0].startedAt, ms / 1000)
  for (const method of ['thread/search', 'thread/search/stream']) {
    const found = await rpc(method, { searchTerm: 'match' })
    for (const hit of [...found.data, ...found.hits]) check(hit.thread)
    assert.equal(found.data[0].createdAt, ms / 1000)
    assert.equal(found.data[0].snippet, 'match')
    assert.equal(found.data[1].turnId, 'turn')
    assert.equal(found.nextCursor, 'next')
  }
})

test('bare RPC and nested history timestamps retain order and are converted only once', async () => {
  const thread = { id: 't', createdAt: 100, turns: [
    { id: 'first', startedAt: '2027-01-02T12:34:56.123Z' }, { id: 'last', completedAt: '0' },
  ] }
  const { rpc, services } = await client(({ body }) => {
    if (body?.method === 'thread/turns/list') return ok({ thread, nextCursor: 'older' })
    if (body?.method === 'thread/list') return ok({ data: [{ ...thread, sourceCreatedAt: '1.5e9', source_updated_at: 1798761600123,
      sourceRecencyAt: 'invalid', source_recency_at: 0 }] })
    if (body?.method === 'thread/fork' || body?.method === 'thread/read') return ok(thread)
  })
  for (const method of ['thread/read', 'thread/fork']) {
    const result = await rpc(method)
    assert.equal(result.turns[0].startedAt, Date.parse(thread.turns[0].startedAt) / 1000)
    assert.equal(result.turns[1].completedAt, 0)
  }
  const page = await rpc('thread/turns/list', { threadId: 't', sortDirection: 'desc' })
  assert.deepEqual(plain(page.data.map(t => t.id)), ['last', 'first'])
  assert.deepEqual(plain(page.thread.turns.map(t => t.id)), ['first', 'last'])
  assert.equal(page.thread.updatedAt, 100)
  assert.equal(page.thread.turns[0].startedAt, page.data[1].startedAt)
  const [entry] = (await services.localThreadCatalog.readPage()).entries
  assert.deepEqual([entry.sourceCreatedAt, entry.sourceUpdatedAt, entry.sourceRecencyAt], [1500000000, 1798761600.123, 0])
})

test('WS threads, partial results, turns and completed goals cannot poison sidebar recency', async () => {
  const ms = 1798761600123
  const turn = { id: 'u', startedAt: 1e20, completed_at: String(ms) }
  const thread = { id: 't', source_created_at: ms, source_updated_at: ms, recencyAt: 'bad', turns: [turn] }
  const { services, messages, event, rpc } = await client(({ url }) => url.endsWith('/send') ? { ok: true, raw: { turn } } : undefined)
  const seen = []
  const catalog = services.localThreadCatalog
  catalog.subscribeThreadObservations(e => seen.push(e.threads[0]))
  for (const method of ['thread/started', 'thread/updated', 'thread/status/changed']) {
    event({ method, params: { thread, threadId: 't', status: 'idle' } })
    const p = messages.at(-1).params
    assert.equal(p.status, 'idle')
    assert.equal(p.thread.updatedAt, ms / 1000)
    assert.equal(p.thread.turns[0].completedAt, ms / 1000)
    assert.equal(p.thread.recencyAt, null)
  }
  assert.equal(seen[0].sourceCreatedAt, ms / 1000)
  const [entry] = await catalog.readEntries([{ hostId: 'local', threadId: 't' }])
  assert.equal(entry.sourceRecencyAt, ms / 1000)
  event({ method: 'thread/search/partial', params: { data: [{ thread }], requestId: 'r' } })
  assert.equal(messages.at(-1).params.data[0].thread.createdAt, ms / 1000)
  for (const method of ['turn/started', 'turn/completed']) {
    event({ method, params: { threadId: 't', turn } })
    const t = messages.at(-1).params.turn
    assert.equal(t.startedAt, null)
    assert.equal(t.completedAt, ms / 1000)
  }
  event({ method: 'thread/goal/updated', params: { threadId: 't', goal: { status: 'complete', updatedAt: 'bad' } } })
  assert.equal(Math.max(ms, 1000 * messages.at(-1).params.goal.updatedAt), ms)
  const sent = await rpc('turn/start', { threadId: 't', input: [{ type: 'text', text: 'hello' }] })
  assert.equal(sent.turn.completedAt, ms / 1000)
})

test('catalog returns entries and pages, publishes observations, maps search hits and forwards nextCursor', async () => {
  const thread = { id: 't', name: 'Project', cwd: '/work', updatedAt: 100 }
  const { services, rpc, calls } = await client(({ body }) => {
    if (body?.method === 'thread/list') return ok({ data: [thread], nextCursor: null })
    if (body?.method === 'codexrm/thread/search') return ok({ hits: [{ ...thread, snippet: 'needle', turnId: 'turn' }], nextCursor: 'next' })
  })
  const catalog = services.localThreadCatalog
  const observed = []
  const lease = catalog.subscribeThreadObservations(e => observed.push(e))
  await catalog.requestSync(['local'])
  assert.equal(observed[0].threads[0].id, 't')
  lease[Symbol.dispose]()
  assert.equal((await catalog.readPage({})).entries[0].displayTitle, 'Project')
  assert.equal(observed.length, 1)
  assert.equal((await catalog.readEntries([{ hostId: 'local', threadId: 't' }])).find(e => e.threadId === 't').cwd, '/work')
  assert.equal(await catalog.readThreadCount('local'), 1)
  assert.equal((await catalog.readStatus()).hosts[0].isComplete, true)
  const search = await rpc('thread/search', { searchTerm: 'needle', cursor: 'previous' })
  assert.deepEqual(calls.at(-1).body.params, { query: 'needle', cursor: 'previous' })
  assert.equal(search.data[0].thread.id, 't')
  assert.equal(search.data[0].snippet, 'needle')
  assert.equal(search.nextCursor, 'next')
})

test('agent events forward native deltas and retain approval until exact agent acknowledgement', async () => {
  let accepted = false
  const { services, messages, event, calls } = await client(({ url }) => url.endsWith('/respond') ? { ok: accepted } : undefined)
  const params = { threadId: 't', turnId: 'turn', delta: 'text' }
  for (const method of ['item/agentMessage/delta', 'item/reasoning/summaryTextDelta', 'item/commandExecution/outputDelta', 'turn/diff/updated']) {
    event({ method, params })
    assert.equal(messages.at(-1).method, method)
    assert.equal(messages.at(-1).params.delta, params.delta)
  }
  const n = messages.length
  event({ method: 'item/agentMessage/delta', params }, 'different')
  assert.equal(messages.length, n)
  const approval = { id: 'a1', method: 'item/commandExecution/requestApproval', params: { threadId: 't' } }
  const reply = { threadId: 't', response: { id: 'a1', result: { decision: 'accept' } } }
  event(approval)
  const respond = services.appServer.respond
  await assert.rejects(respond({ response: {} }))
  await assert.rejects(respond({ ...reply, threadId: 'other' }))
  await assert.rejects(respond(reply))
  assert.equal(messages.at(-1).request.id, 'a1')
  accepted = true
  await respond(reply)
  event({ method: 'codexrm/request/failed', params: { id: 'a1' } })
  await respond(reply)
  event({ method: 'codexrm/request/resolved', params: { id: 'a1' } })
  await assert.rejects(respond(reply))
  assert.equal(calls.filter(c => c.url.endsWith('/respond')).length, 3)
})

test('native turn, steer and queued input use durable delivery exactly once, including unknown and offline outcomes', async () => {
  const responses = [
    { ok: true, raw: { turn: { id: 'turn', items: [] } } },
    { ok: true, raw: { turnId: 'turn' } },
    { ok: true, raw: { entries: [{ id: 'q1' }] } },
    { ok: true, offline: true, receipt: { status: 'queued', offlineId: 'off' } },
    { ok: true, receipt: { status: 'pending', deliveryId: 'pending' } },
    { ok: false, error: { code: -32098, message: 'unknown', data: { outcomeUnknown: true } } },
  ]
  const { calls, rpc } = await client(({ url }) => url.endsWith('/send') ? responses.shift() : undefined)
  const params = { threadId: 't', input: [{ type: 'text', text: 'hi' }], clientUserMessageId: 'dedup', sandboxPolicy: { type: 'readOnly' } }
  assert.equal((await rpc('turn/start', params)).turn.id, 'turn')
  assert.equal((await rpc('turn/steer', { ...params, expectedTurnId: 'turn' })).turnId, 'turn')
  assert.equal((await rpc('thread/queue/add', params)).queuedSubmission.id, 'q1')
  await assert.rejects(rpc('turn/start', params), e => e.data.offline)
  await assert.rejects(rpc('turn/start', params), e => e.code === -32098 && e.receipt.deliveryId === 'pending')
  await assert.rejects(rpc('turn/start', params), e => e.code === -32098 && e.data.outcomeUnknown)
  const sent = calls.filter(c => c.url.endsWith('/send'))
  assert.equal(sent.length, 6)
  assert.ok(!calls.some(c => c.url.endsWith('/rpc')))
  assert.equal(sent[0].body.text, 'hi')
  assert.equal(sent[0].body.sandbox, 'read-only')
  assert.equal(sent[0].body.clientMsgId, 'dedup')
  assert.ok(sent[0].body.allowOfflineQueue && sent[1].body.steer && sent[2].body.queue)
})

test('composer atom patches isolate device, workspace, thread and attachments without global persistence', async () => {
  const { services, calls, rpc, saved } = await client(({ url, body }) => {
    if (url.startsWith('/api/client/drafts?') && !body) return { drafts: [
      { deviceId: 'a', threadId: 't', workspace: '/work', text: 'saved' },
      { deviceId: 'a', threadId: 'other', workspace: '/wrong', text: 'wrong' },
      { deviceId: 'b', threadId: 't', workspace: '/work', text: 'foreign' },
    ], ok: true }
    if (body?.method === 'thread/read') return ok({ thread: { id: body.params.threadId, cwd: '/work' } })
  })
  await rpc('thread/read', { threadId: 't' })
  await rpc('thread/read', { threadId: 'other' })
  const key = 'composer-prompt-drafts-v2'
  const app = services.applicationState
  const restored = (await app.read(key)).value
  assert.equal(restored['local:t'].prompt, 'saved')
  assert.equal(restored['local:other'], undefined)
  const edits = { entries: { 'local:t': { value: { prompt: 'alpha', fileAttachments: [{ stagingId: 'f1' }] } } } }
  await app.updatePersistedAtom(key, undefined, edits)
  await app.updatePersistedAtom(key, undefined, { entries: { 'local:other': { value: { prompt: 'beta' } } } })
  const puts = calls.filter(c => c.url.endsWith('/drafts') && c.method === 'PUT')
  assert.deepEqual(puts.map(c => c.body), [
    { deviceId: 'a', workspace: '/work', threadId: 't', text: 'alpha', attachments: [{ stagingId: 'f1' }] },
    { deviceId: 'a', workspace: '/work', threadId: 'other', text: 'beta', attachments: [] },
  ])
  await app.updatePersistedAtom(key, undefined, { entries: { 'local:t': { delete: true } } })
  assert.equal(calls.at(-1).method, 'DELETE')
  assert.equal((await app.read(key)).value['local:other'].prompt, 'beta')
  assert.ok(!saved.get('codexrm:persistedAtoms')?.includes('alpha'))
})

// Exercise the actual dock, panel and native-dialog event handlers in the shim VM.
async function mountedOverlay(handler) {
  const { context, drawer, saved, calls } = await client(handler)
  const ui = drawer()
  const timers = new Map()
  context.setTimeout = (fn, ms) => { timers.set(fn, ms); return fn }
  context.clearTimeout = fn => timers.delete(fn)
  function element(tagName) {
    const children = new Map()
    const handlers = new Map()
    return {
      tagName, style: {}, classList: { add() {}, remove() {}, toggle() {}, contains() { return false } },
      setAttribute() {}, contains() { return false },
      appendChild(node) { this.lastChild = node },
      querySelector(selector) {
        if (!children.has(selector)) children.set(selector, element(selector))
        return children.get(selector)
      },
      addEventListener(type, fn) { handlers.set(type, fn) },
      fire(type, event = {}) { return handlers.get(type)?.(event) },
      showModal() { this.open = true }, close() { this.open = false }, remove() { this.removed = true },
      readyState: 4, async play() {},
    }
  }
  const head = element('head'), body = element('body')
  const { addEventListener, fire } = element('document')
  Object.assign(context.document, { head, body, createElement: element, addEventListener, fire })
  vm.runInContext('mount(); installHostAndBridgeListeners()', context)
  const root = body.lastChild
  const dock = root.querySelector('#crm-dock'), panel = root.querySelector('#crm-panel')
  const clickSpeech = () => dock.fire('click', { target: { closest: () => ({ dataset: { dock: 'speech' } }) } })
  const change = (field, props) => panel.fire('change', { target: { dataset: { field }, ...props } })
  const activate = deviceId => context.dispatchEvent({ type: 'codexrm:event', detail: { type: 'devices.active', payload: { deviceId } } })
  const open = panel => context.dispatchEvent({ type: 'codexrm:open-panel', detail: { panel } })
  const close = () => context.dispatchEvent({ type: 'codexrm:close-panel' })
  return { ui, context, root, dock, panel, timers, saved, calls, clickSpeech, change, activate, open, close }
}

function mockSpeech(context) {
  const spoken = []
  context.SpeechSynthesisUtterance = class { constructor(text) { this.text = text } }
  context.speechSynthesis = {
    getVoices: () => [
      { lang: 'zh-CN', localService: false }, { lang: 'zh-CN', localService: true },
      { lang: 'en-US', localService: true },
    ],
    speak(item) { spoken.push(item) },
    canceled: 0, cancel() { this.canceled++ },
  }
  return spoken
}

test('reply speech reads the selection first, falls back to the latest assistant and stops on toggle or close', async () => {
  const { context, clickSpeech, open, close, dock, change } = await mountedOverlay()
  const spoken = mockSpeech(context)
  change('speechEngine', { value: 'system' })
  const reply = textContent => ({
    getClientRects: () => [1], closest: () => null,
    cloneNode: () => ({ textContent, querySelectorAll: () => [] }),
  })
  context.document.querySelectorAll = selector => {
    assert.match(selector, /data-local-conversation-final-assistant/)
    return [reply('old'), reply('latest reply'), { getClientRects: () => [] }]
  }
  context.getSelection = () => '  选中文字  '
  clickSpeech()
  assert.equal(spoken[0].text, '选中文字')
  assert.equal(spoken[0].voice.localService, true)
  assert.match(dock.innerHTML, /停止朗读/)
  clickSpeech()
  assert.equal(context.speechSynthesis.canceled, 1)
  context.getSelection = () => ''
  open('devices')
  clickSpeech()
  assert.equal(spoken[1].text, 'latest reply')
  assert.equal(spoken[1].lang, 'en-US')
  spoken[0].onend()
  assert.match(dock.innerHTML, /停止朗读/)
  close()
  assert.equal(context.speechSynthesis.canceled, 2)
  assert.doesNotMatch(dock.innerHTML, /停止朗读/)
})

test('reply speech persists only the toggle and rate, chunks safely and cancels on device changes', async () => {
  const { context, saved, change, open, panel, dock, activate } = await mountedOverlay()
  const spoken = mockSpeech(context)
  const { speakText, stopSpeech } = context.CodexRM
  open('settings')
  assert.match(panel.innerHTML, /data-field="speechEnabled"/)
  assert.match(panel.innerHTML, /data-field="speechEngine"/)
  change('speechEngine', { value: 'system' })
  change('speechRate', { value: '1.5' })
  const longText = 'a'.repeat(239) + '😀ok'
  assert.equal(speakText(longText), true)
  assert.equal(spoken[0].rate, 1.5)
  spoken[0].onend()
  assert.equal(spoken[1].text, '😀ok')
  spoken[1].onend()
  assert.doesNotMatch(dock.innerHTML, /停止朗读/)
  speakText(longText)
  activate('a')
  assert.equal(context.speechSynthesis.canceled, 0)
  activate('b')
  spoken[2].onend()
  assert.equal(spoken.length, 3)
  assert.equal(context.speechSynthesis.canceled, 1)
  speakText('read me')
  change('speechEnabled', { checked: false })
  assert.equal(context.speechSynthesis.canceled, 2)
  assert.doesNotMatch(dock.innerHTML, /data-dock="speech"/)
  assert.equal(speakText('disabled'), false)
  const prefs = saved.get('codexrm:replySpeech')
  assert.deepEqual(JSON.parse(prefs), { enabled: false, rate: 1.5, engine: 'system' })
  const reloaded = await client()
  reloaded.saved.set('codexrm:replySpeech', prefs)
  const ui = reloaded.drawer()
  ui.STATE.ui.tab = 'settings'
  assert.match(ui.renderTabContent(), /value="1.5" selected/)
  assert.equal(reloaded.context.CodexRM.speakText('disabled'), false)
  change('speechEnabled', { checked: true })
  speakText('new')
  stopSpeech()
  stopSpeech()
  assert.equal(context.speechSynthesis.canceled, 3)
})

test('reply speech is safe without an engine, a matching local voice or working storage', async () => {
  const { context, drawer } = await client()
  context.localStorage = { getItem() { throw Error() }, setItem() { throw Error() } }
  const ui = drawer()
  const { speakText, stopSpeech } = context.CodexRM
  vm.runInContext("onPanelChange({target:{dataset:{field:'speechEngine'},value:'system'}})", context)
  assert.equal(speakText('hello'), false)
  stopSpeech()
  assert.match(ui.STATE.ui.toasts[0].body, /不支持系统朗读/)
  const spoken = mockSpeech(context)
  context.speechSynthesis.getVoices = () => []
  assert.equal(speakText('你好'), false)
  assert.match(ui.STATE.ui.toasts[0].body, /离线语音/)
  context.speechSynthesis.getVoices = () => [{ lang: 'zh', localService: false }]
  assert.equal(speakText('你好'), false)
  assert.equal(spoken.length, 0)
  vm.runInContext("onPanelChange({target:{dataset:{field:'speechRate'},value:'1.25'}})", context)
})

test('reply speech waits for voice discovery but ignores late events after stop', async () => {
  const { context, timers, ui, change } = await mountedOverlay()
  const spoken = mockSpeech(context)
  change('speechEngine', { value: 'system' })
  const engine = context.speechSynthesis
  const voices = engine.getVoices()
  let retry
  engine.getVoices = () => []
  engine.addEventListener = (name, fn) => { assert.equal(name, 'voiceschanged'); retry = fn }
  engine.removeEventListener = () => { retry = null }
  context.CodexRM.speakText('hello')
  const late = retry
  context.CodexRM.stopSpeech()
  assert.equal(retry, null)
  assert.equal(timers.size, 0)
  context.CodexRM.speakText('hello')
  engine.getVoices = () => voices
  late()
  assert.equal(spoken.length, 0)
  retry()
  assert.equal(spoken.length, 1)
  assert.equal(timers.size, 0)
  spoken[0].onerror()
  assert.match(ui.STATE.ui.toasts[0].title, /无法朗读/)
  engine.getVoices = () => []
  context.CodexRM.speakText('hello')
  const timeout = retry
  assert.ok(timers.has(timeout))
  timeout()
  assert.equal(retry, null)
  assert.ok(!timers.has(timeout))
  assert.match(ui.STATE.ui.toasts[0].body, /离线语音/)
  assert.equal(spoken.length, 1)
})

const flushAsync = async (turns = 3) => {
  for (let i = 0; i < turns; i++) await new Promise(resolve => setImmediate(resolve))
}

function mockAudioElements(context) {
  const OriginalURL = context.URL
  const created = [], revoked = [], audios = []
  class MockURL extends OriginalURL {}
  MockURL.createObjectURL = blob => {
    const url = 'blob:tts-test-' + (created.length + 1)
    created.push({ url, blob })
    return url
  }
  MockURL.revokeObjectURL = url => { revoked.push(url) }
  context.URL = MockURL
  context.Audio = class {
    constructor() {
      this.src = ''
      this.playbackRate = 1
      this.paused = false
      this.playCount = 0
      this.onended = null
      this.onerror = null
      audios.push(this)
    }
    play() { this.playCount++; return Promise.resolve() }
    pause() { this.paused = true }
    removeAttribute(name) { if (name === 'src') this.src = '' }
    load() {}
  }
  return { created, revoked, audios }
}

test('httpFetch forwards only exact TTS endpoints and whitelisted fields with binary fidelity', async () => {
  const audioBytes = new Uint8Array([0x49, 0x44, 0x33, 0, 1, 2, 3, 0xff, 0xfb, 0x90, 0x64])
  const { services, calls } = await client(({ url }) => {
    if (url === '/api/client/tts/synthesize') {
      return new Response(audioBytes, {
        status: 200,
        headers: { 'Content-Type': 'audio/mpeg', 'OAI-Read-Aloud-Model': 'latest', 'Content-Length': String(audioBytes.length) },
      })
    }
  })

  const hostileHeaders = {
    'Content-Type': 'application/json',
    'X-OpenAI-Attach-Auth': '1',
    Authorization: 'Bearer should-not-leak',
    Cookie: 'session=secret',
    Host: 'evil.example',
    'OAI-Read-Aloud-Model': 'legacy',
  }
  const { response } = await services.httpFetch.fetch('r1', {
    url: '/read-aloud/synthesize?format=mp3&evil=drop-me&token=bad',
    method: 'POST',
    headers: hostileHeaders,
    body: '{"text":"你好世界","extra":"not-whitelisted"}',
  })
  assert.equal(response.status, 200)
  assert.equal(response.headers['content-type'], 'audio/mpeg')
  assert.equal(response.headers['oai-read-aloud-model'], 'latest')
  assert.equal(response.headers['content-length'], String(audioBytes.length))
  assert.equal(response.headers['set-cookie'], undefined)
  const roundTrip = new Uint8Array(await new Response(response.body).arrayBuffer())
  assert.deepEqual([...roundTrip], [...audioBytes])

  const ttsCalls = () => calls.filter(c => c.url === '/api/client/tts/synthesize')
  assert.equal(ttsCalls().length, 1)
  const first = ttsCalls()[0]
  assert.equal(first.method, 'POST')
  assert.equal(first.credentials, 'same-origin')
  assert.deepEqual(Object.keys(first.headers).map(k => k.toLowerCase()).sort(), ['content-type', 'x-codexrm-csrf'])
  assert.equal(new Headers(first.headers).get('Content-Type'), 'application/json')
  assert.equal(new Headers(first.headers).get('X-CodexRM-CSRF'), '1')
  assert.equal(first.body.mode, 'read-aloud')
  assert.equal(first.body.format, 'mp3')
  assert.equal(first.body.text, '你好世界')
  assert.equal(first.body.model, 'legacy') // mapped from whitelisted OAI-Read-Aloud-Model value, not raw header
  const serializedFirst = JSON.stringify(first.body)
  for (const forbidden of ['X-OpenAI-Attach-Auth', 'should-not-leak', 'Cookie', 'Host', 'evil', 'token', 'not-whitelisted', 'bad']) {
    assert.ok(!serializedFirst.includes(forbidden), `leaked ${forbidden} in ${serializedFirst}`)
  }

  const urlsAndBodies = [
    ['POST', 'https://chatgpt.com/backend-api/read-aloud/synthesize?format=opus', '{"message_parts":["甲","乙"]}', 'read-aloud'],
    ['POST', '/backend-api/read-aloud/synthesize', '{"text":"relative backend-api"}', 'read-aloud'],
    ['GET', 'https://chatgpt.com/backend-api/synthesize?conversation_id=c1&message_id=m1&format=aac&evil=1', null, 'legacy'],
    ['GET', '/synthesize?conversation_id=c2&message_id=m2&format=webm', null, 'legacy'],
    ['GET', '/backend-api/synthesize?conversation_id=c3&message_id=m3', null, 'legacy'],
  ]
  for (const [method, url, body, expectedMode] of urlsAndBodies) {
    const { response: r } = await services.httpFetch.fetch('multi-' + ttsCalls().length, {
      url, method, body, headers: { 'Content-Type': 'application/json', 'X-OpenAI-Attach-Auth': '1' },
    })
    const got = new Uint8Array(await new Response(r.body).arrayBuffer())
    assert.deepEqual([...got], [...audioBytes])
    const sent = ttsCalls().at(-1).body
    assert.equal(sent.mode, expectedMode)
    const allowedKeys = ['mode', 'format', 'text', 'messageParts', 'conversationId', 'messageId', 'model', 'deviceId']
    for (const key of Object.keys(sent)) assert.ok(allowedKeys.includes(key), `unexpected key ${key}`)
  }
  assert.equal(ttsCalls()[1].body.format, 'opus')
  assert.deepEqual(plain(ttsCalls()[1].body.messageParts), ['甲', '乙'])
  assert.equal(ttsCalls()[2].body.text, 'relative backend-api')
  const legacyOne = ttsCalls()[3].body
  assert.deepEqual(plain(legacyOne), { mode: 'legacy', format: 'aac', conversationId: 'c1', messageId: 'm1' })
  const legacyThree = ttsCalls()[5].body
  assert.equal(legacyThree.conversationId, 'c3')
  assert.equal(legacyThree.messageId, 'm3')

  // Non-whitelist paths, wrong methods and foreign origins never reach nativeFetch or the TTS endpoint.
  const before = calls.length
  const rejected = [
    ['POST', '/read-aloud/synthesize-evil'],
    ['POST', '/backend-api/read-aloud/synthesize-evil'],
    ['POST', '/read-aloud/synthesize/extra'],
    ['POST', '/backend-api/anything'],
    ['GET', '/read-aloud/synthesize?format=mp3'],
    ['POST', '/synthesize'],
    ['GET', '/synthesize-evil'],
    ['POST', 'https://evil.example/read-aloud/synthesize'],
    ['POST', '//evil.example/read-aloud/synthesize'],
    ['POST', 'http://chatgpt.com.evil.example/backend-api/synthesize'],
  ]
  for (const [method, url] of rejected) {
    const { response: r } = await services.httpFetch.fetch('reject', { url, method, body: '{"text":"nope"}' })
    assert.ok(r && r.body)
  }
  assert.equal(calls.length, before, 'non-whitelist TTS-like paths must not call nativeFetch')

  // Existing usage/account stubs remain untouched.
  const usage = await services.httpFetch.fetch('u1', { url: 'https://chatgpt.com/backend-api/wham/usage' })
  assert.equal(usage.response.status, 200)
  assert.ok((await new Response(usage.response.body).json()).rate_limit.allowed)
})

test('httpFetch passes through real TTS error statuses and cancel aborts in-flight requests', async () => {
  let currentStatus = 401
  let inFlightSignal = null
  const { services } = await client(({ url, signal }) => {
    if (url !== '/api/client/tts/synthesize') return undefined
    if (currentStatus === 0) {
      inFlightSignal = signal
      return new Promise((resolve, reject) => {
        signal.addEventListener('abort', () => reject(Object.assign(new Error('aborted'), { name: 'AbortError' })), { once: true })
      })
    }
    return Response.json({ ok: false, code: currentStatus === 401 ? 'TTS_NO_CHATGPT_AUTH' : 'TTS_ERR', error: 'upstream failed' }, { status: currentStatus })
  })

  for (const status of [401, 403, 404, 409, 422, 429]) {
    currentStatus = status
    const { response } = await services.httpFetch.fetch('err-' + status, {
      url: '/read-aloud/synthesize?format=mp3', method: 'POST', body: '{"text":"hi"}',
    })
    assert.equal(response.status, status, `status ${status} must pass through unchanged`)
    assert.match(response.headers['content-type'], /application\/json/)
    const errBody = await new Response(response.body).json()
    assert.equal(errBody.ok, false)
    assert.equal(errBody.code, status === 401 ? 'TTS_NO_CHATGPT_AUTH' : 'TTS_ERR')
  }

  currentStatus = 0
  const pending = services.httpFetch.fetch('cancel-me', { url: '/read-aloud/synthesize?format=mp3', method: 'POST', body: '{"text":"hi"}' })
  await flushAsync(1)
  assert.ok(inFlightSignal, 'in-flight TTS request started')
  assert.equal(inFlightSignal.aborted, false)
  await services.httpFetch.cancel('cancel-me')
  assert.equal(inFlightSignal.aborted, true)
  const cancelledResult = await pending
  assert.notEqual(cancelledResult.response.status, 200)
})

test('CodexRM.tts status and synthesize use only same-origin APIs and whitelist JSON fields', async () => {
  const audioBytes = new Uint8Array([1, 2, 3, 4, 5])
  let failNext = false
  const { context, calls } = await client(({ url }) => {
    if (url.startsWith('/api/client/tts/status')) {
      return { ok: true, available: true, mode: 'chatgpt', reason: '', message: '' }
    }
    if (url === '/api/client/tts/synthesize') {
      if (failNext) return Response.json({ ok: false, code: 'TTS_NO_CHATGPT_AUTH', error: '未登录 ChatGPT 官方账号' }, { status: 409 })
      return new Response(audioBytes, { status: 200, headers: { 'Content-Type': 'audio/mpeg', 'OAI-Read-Aloud-Model': 'legacy' } })
    }
  })

  const st = await context.CodexRM.tts.status('dev 1')
  assert.deepEqual(plain(st), { ok: true, available: true, mode: 'chatgpt', reason: '', message: '', status: 200 })
  const statusCall = calls.at(-1)
  assert.equal(statusCall.url, '/api/client/tts/status?deviceId=dev%201')
  assert.equal(statusCall.credentials, 'same-origin')

  const ctrl = new AbortController()
  const res = await context.CodexRM.tts.synthesize({
    text: '官方朗读文本', format: 'mp3', model: 'latest', signal: ctrl.signal,
    url: 'https://evil.invalid', headers: { Authorization: 'Bearer x' }, cookie: 'a=b',
  })
  assert.equal(res.ok, true)
  assert.equal(res.status, 200)
  assert.equal(res.contentType, 'audio/mpeg')
  assert.equal(res.model, 'legacy')
  assert.equal(res.blob.size, audioBytes.length)
  const synthCall = calls.at(-1)
  assert.equal(synthCall.url, '/api/client/tts/synthesize')
  assert.equal(synthCall.method, 'POST')
  assert.equal(synthCall.credentials, 'same-origin')
  assert.equal(new Headers(synthCall.headers).get('X-CodexRM-CSRF'), '1')
  assert.deepEqual(plain(synthCall.body), { mode: 'read-aloud', format: 'mp3', model: 'latest', text: '官方朗读文本' })
  assert.equal(synthCall.signal, ctrl.signal)

  failNext = true
  const err = await context.CodexRM.tts.synthesize({ text: 'fail' })
  assert.deepEqual(plain(err), {
    ok: false, status: 409, contentType: 'application/json', model: '', code: 'TTS_NO_CHATGPT_AUTH', error: '未登录 ChatGPT 官方账号',
  })
})

test('reply speech defaults to official TTS, plays sequential audio blobs and revokes URLs', async () => {
  const audioBytes = new Uint8Array([0x49, 0x44, 0x33, 9, 8, 7])
  const { context, calls, dock, change, open } = await mountedOverlay(({ url }) => url === '/api/client/tts/synthesize'
    ? new Response(audioBytes, { status: 200, headers: { 'Content-Type': 'audio/mpeg', 'OAI-Read-Aloud-Model': 'latest' } })
    : undefined)
  const spoken = mockSpeech(context)
  const media = mockAudioElements(context)
  assert.equal(vm.runInContext('speechPrefs.engine', context), 'official')

  open('settings')
  change('speechRate', { value: '1.5' })
  const text = '一'.repeat(230) + '。' + '二'.repeat(30)
  assert.equal(context.CodexRM.speakText(text), true)
  assert.match(dock.innerHTML, /停止朗读/)
  await flushAsync()

  const ttsCalls = () => calls.filter(c => c.url === '/api/client/tts/synthesize')
  assert.equal(ttsCalls().length, 1, 'second segment must wait until first audio finishes')
  assert.equal(media.audios.length, 1)
  assert.equal(media.audios[0].src, media.created[0].url)
  assert.match(media.audios[0].src, /^blob:/)
  assert.equal(media.audios[0].playbackRate, 1.5)
  assert.equal(media.audios[0].playCount, 1)
  assert.equal(spoken.length, 0, 'official mode must never use speechSynthesis')
  assert.equal(ttsCalls()[0].body.text, '一'.repeat(230) + '。')
  assert.equal(ttsCalls()[0].body.format, 'mp3')
  assert.equal(ttsCalls()[0].body.mode, 'read-aloud')
  assert.equal(ttsCalls()[0].credentials, 'same-origin')
  assert.equal(new Headers(ttsCalls()[0].headers).get('X-CodexRM-CSRF'), '1')

  media.audios[0].onended()
  assert.deepEqual(media.revoked, [media.created[0].url], 'first objectURL revoked on ended')
  await flushAsync()
  assert.equal(ttsCalls().length, 2)
  assert.equal(ttsCalls()[1].body.text, '二'.repeat(30))
  assert.equal(ttsCalls()[0].body.model, undefined)
  assert.equal(ttsCalls()[1].body.model, 'latest')
  assert.equal(media.audios.length, 2)
  assert.equal(media.audios[1].src, media.created[1].url)

  media.audios[1].onended()
  await flushAsync()
  assert.deepEqual(media.revoked, [media.created[0].url, media.created[1].url])
  assert.equal(vm.runInContext('speechJob', context), null)
  assert.doesNotMatch(dock.innerHTML, /停止朗读/)
  assert.equal(spoken.length, 0)
})

test('official TTS missing auth reports Chinese error and only falls back on explicit user action', async () => {
  const { context, calls, root, ui, saved } = await mountedOverlay(({ url }) => url === '/api/client/tts/synthesize'
    ? Response.json({ ok: false, code: 'TTS_NO_CHATGPT_AUTH', error: '当前配对电脑未登录 ChatGPT 官方账号' }, { status: 409 })
    : undefined)
  const spoken = mockSpeech(context)
  const media = mockAudioElements(context)

  assert.equal(context.CodexRM.speakText('测试回复内容'), true)
  await flushAsync()
  assert.equal(vm.runInContext('speechJob', context), null)
  assert.equal(spoken.length, 0, 'must not silently fall back to speechSynthesis on TTS_NO_CHATGPT_AUTH')
  assert.equal(media.audios.length, 0)
  const toastItem = ui.STATE.ui.toasts[0]
  assert.match(toastItem.body, /当前配对电脑未登录 ChatGPT 官方账号/)
  assert.equal(toastItem.action, 'speech-system-fallback')
  const toastStack = root.querySelector('#crm-toast-stack')
  assert.match(toastStack.innerHTML, /本次使用系统离线语音/)
  assert.match(toastStack.innerHTML, /data-toast-action="speech-system-fallback"/)
  assert.ok(calls.some(c => c.url === '/api/client/tts/synthesize'))

  // Explicitly click the "本次使用系统离线语音" button inside the toast.
  const toastId = toastItem.id
  vm.runInContext(`onToastClick({
    target: { closest: sel => sel === '[data-toast-id]' ? { dataset: { toastId: ${JSON.stringify(toastId)} } } : { dataset: { toastAction: 'speech-system-fallback' } } },
    stopPropagation() {},
  })`, context)
  assert.equal(spoken.length, 1, 'explicit fallback button starts system speech')
  assert.equal(spoken[0].text, '测试回复内容')
  assert.equal(spoken[0].voice.localService, true)
  assert.equal(vm.runInContext('speechPrefs.engine', context), 'official')
  const persisted = saved.get('codexrm:replySpeech')
  if (persisted) assert.notEqual(JSON.parse(persisted).engine, 'system')
})

test('official TTS stop and Escape abort unfinished requests and revoke active object URLs', async () => {
  const audioBytes = new Uint8Array([1, 2, 3])
  let hang = true
  const { context, calls } = await mountedOverlay(({ url, signal }) => {
    if (url !== '/api/client/tts/synthesize') return undefined
    if (hang) {
      return new Promise((resolve, reject) => {
        signal.addEventListener('abort', () => reject(Object.assign(new Error('aborted'), { name: 'AbortError' })), { once: true })
      })
    }
    return new Response(audioBytes, { status: 200, headers: { 'Content-Type': 'audio/mpeg' } })
  })
  const spoken = mockSpeech(context)
  const media = mockAudioElements(context)

  assert.equal(context.CodexRM.speakText('等待中的请求'), true)
  await flushAsync()
  const pendingCall = calls.find(c => c.url === '/api/client/tts/synthesize')
  assert.ok(pendingCall?.signal, 'synthesize request carries an AbortSignal')
  assert.equal(pendingCall.signal.aborted, false)

  context.dispatchEvent({ type: 'keydown', key: 'Escape' })
  assert.equal(pendingCall.signal.aborted, true, 'Escape aborts in-flight request signal')
  assert.equal(vm.runInContext('speechJob', context), null)
  await flushAsync()
  assert.equal(media.audios.length, 0)
  assert.equal(spoken.length, 0)

  hang = false
  context.dispatchEvent({ type: 'keydown', key: 'Escape' })
  assert.equal(context.CodexRM.speakText('正在播放的段落'), true)
  await flushAsync()
  assert.equal(media.audios.length, 1)
  assert.equal(media.created.length, 1)
  context.CodexRM.stopSpeech()
  assert.equal(media.audios[0].paused, true)
  assert.deepEqual(media.revoked, [media.created[0].url])
  assert.equal(vm.runInContext('speechJob', context), null)
  assert.equal(spoken.length, 0)
})

async function cameraOverlay() {
  const app = await mountedOverlay()
  const { context, open, ui } = app
  const tracks = [0, 1].map(() => ({
    stops: 0, stop() { this.stops++ }, addEventListener(name, fn) { this[name] = fn },
  }))
  const stream = { getTracks: () => tracks }
  const requested = []
  context.navigator.mediaDevices = {
    async getUserMedia(options) { requested.push(plain(options)); return stream },
  }
  context.BarcodeDetector = class {
    constructor(options) { assert.deepEqual(plain(options.formats), ['qr_code']) }
    async detect() { return [] }
  }
  open('devices')
  const scan = () => ui.handleAction('scan-qr-camera')
  const stopped = dialog => {
    assert.deepEqual(tracks.map(t => t.stops), [1, 1])
    assert.equal(dialog.querySelector('video').srcObject, null)
    assert.equal(dialog.removed, true)
    assert.equal(dialog.open, false)
  }
  return { ...app, scan, stopped, tracks, stream, requested }
}

test('QR camera stops every track on cancel, close, Escape, device switch, track end and page exit', async () => {
  for (const action of ['button', 'cancel', 'close', 'Escape', 'panel', 'switch', 'end', 'hidden', 'pagehide']) {
    const { root, context, scan, stopped, activate, close, tracks, stream, ui, timers } = await cameraOverlay()
    await scan()
    const [nextFrame] = timers.keys()
    assert.equal(typeof nextFrame, 'function')
    const dialog = root.lastChild
    assert.equal(dialog.open, true)
    assert.equal(dialog.querySelector('video').srcObject, stream)
    switch (action) {
      case 'button': dialog.querySelector('button').fire('click'); break
      case 'cancel': case 'close': dialog.fire(action); break
      case 'Escape':
        context.dispatchEvent({ type: 'keydown', key: 'Escape', preventDefault() {} })
        assert.equal(ui.STATE.ui.open, true)
        break
      case 'panel': close(); break
      case 'switch': activate('b'); break
      case 'end': tracks[0].ended(); break
      case 'hidden':
        context.document.hidden = true
        context.document.fire('visibilitychange')
        break
      case 'pagehide': context.dispatchEvent({ type: 'pagehide' }); break
    }
    dialog.fire('close')
    stopped(dialog)
    assert.ok(!timers.has(nextFrame), action)
  }
})

test('QR camera decodes subsequent frames, closes before filling the form and never submits it', async () => {
  const { context, scan, root, stopped, ui, panel, requested, calls, timers } = await cameraOverlay()
  assert.match(panel.innerHTML, /从二维码图片识别[\s\S]*摄像头扫码/)
  let frames = 0
  ui.STATE.ui.pairPreview = { valid: true }
  context.BarcodeDetector.prototype.detect = async source => {
    assert.equal(source, root.lastChild.querySelector('video'))
    return ++frames === 1 ? [] : [{ rawValue: '  sample text  ' }]
  }
  await scan()
  assert.deepEqual(requested, [{ video: { facingMode: 'environment' } }])
  const dialog = root.lastChild
  const [nextFrame] = timers.keys()
  await nextFrame()
  stopped(dialog)
  assert.ok(!timers.has(nextFrame))
  assert.equal(ui.STATE.ui.pairInput, 'sample text')
  assert.equal(ui.STATE.ui.pairPreview, null)
  assert.equal(calls.some(c => c.url.endsWith('/pair')), false)
})

test('QR camera releases delayed streams and discards results after cancellation', async () => {
  const { context, scan, root, stopped, stream } = await cameraOverlay()
  let grant
  context.navigator.mediaDevices.getUserMedia = () => new Promise(resolve => { grant = resolve })
  const pending = scan()
  const dialog = root.lastChild
  dialog.fire('cancel')
  grant(stream)
  await pending
  stopped(dialog)

  const app = await cameraOverlay()
  let resolveFrame
  app.context.BarcodeDetector.prototype.detect = () => new Promise(resolve => { resolveFrame = resolve })
  const decoding = app.scan()
  await new Promise(resolve => setImmediate(resolve))
  app.close()
  app.stopped(app.root.lastChild)
  app.ui.STATE.ui.pairInput = 'manual'
  resolveFrame([{ rawValue: 'stale' }])
  await decoding
  assert.equal(app.ui.STATE.ui.pairInput, 'manual')
  app.stopped(app.root.lastChild)
})

test('QR camera handles denied permission, playback errors and failed detection without leaking tracks', async () => {
  const denied = await cameraOverlay()
  denied.context.navigator.mediaDevices.getUserMedia = async () => { throw { name: 'NotAllowedError' } }
  await denied.scan()
  assert.equal(denied.root.lastChild.removed, true)
  assert.match(denied.ui.STATE.ui.toasts[0].title, /权限/)
  for (const action of ['play', 'detect', 'video']) {
    const { context, scan, root, stopped, ui } = await cameraOverlay()
    const reject = async () => { throw Error('unavailable') }
    if (action === 'detect') context.BarcodeDetector.prototype.detect = reject
    const opening = scan()
    const dialog = root.lastChild
    if (action === 'play') dialog.querySelector('video').play = reject
    await opening
    if (action === 'video') dialog.querySelector('video').fire('error')
    stopped(dialog)
    assert.match(ui.STATE.ui.toasts[0].body, /二维码图片.*粘贴配对链接/)
  }
})

test('QR camera falls back without mediaDevices or QR support, and the file picker still works', async () => {
  const { context, ui, scan, requested } = await cameraOverlay()
  const media = context.navigator.mediaDevices
  delete context.navigator.mediaDevices
  await scan()
  assert.match(ui.STATE.ui.toasts[0].body, /二维码图片.*粘贴配对链接/)
  let closed = false
  context.createImageBitmap = async () => ({ close() { closed = true } })
  context.BarcodeDetector.prototype.detect = async () => [{ rawValue: 'image' }]
  await vm.runInContext('decodeQrFromImageFile({})', context)
  assert.equal(ui.STATE.ui.pairInput, 'image')
  assert.equal(closed, true)
  context.navigator.mediaDevices = media
  context.BarcodeDetector.getSupportedFormats = async () => ['code_128']
  await scan()
  assert.match(ui.STATE.ui.toasts[0].title, /不支持二维码识别/)
  delete context.BarcodeDetector
  await scan()
  assert.match(ui.STATE.ui.toasts[0].body, /粘贴配对链接/)
  assert.equal(requested.length, 0)
})

test('overlay supplies its own favicon, packaged sounds and no chat drawer or top button', async () => {
  const { context, dock, panel, open } = await mountedOverlay()
  assert.match(context.document.head.lastChild.href, /^data:image\/svg\+xml,/)
  for (const [, name] of overlay.matchAll(/'([\w-]+\.wav)'/g)) {
    assert.ok(fs.existsSync(new URL('../web/assets/audio/' + name, import.meta.url)), name)
  }
  assert.doesNotMatch(source('overlay.css'), /会话与发送|url\s*\(/)
  open('threads')
  assert.doesNotMatch(dock.innerHTML + panel.innerHTML, /会话与发送|>\s*会话\s*<|data-(dock|tab)="threads"/)
})

test('only remote features remain, and only confirmed remote admission earns a checkmark', async () => {
  const { drawer } = await client()
  const ui = drawer()
  assert.deepEqual(plain(ui.TABS.map(t => t.id)), ['devices', 'transport', 'transfers', 'queue', 'settings'])
  assert.doesNotMatch(overlay, /会话与发送|data-dock="threads"|renderQuickComposer|threadTurns|composeFiles/)
  assert.doesNotMatch(source('overlay.css'), /crm-thread-row|crm-msg|crm-inline-img|crm-vis-box/)
  assert.match(source('overlay.css'), /html\.codexrm-has-wallpaper body::before/)
  for (const { id } of ui.TABS) {
    ui.STATE.ui.tab = id
    assert.match(ui.renderTabContent(), /crm-card/)
  }
  for (const receipt of [
    { status: 'confirmed', remoteStatus: 'created' }, { status: 'queued' }, { status: 'confirmed' },
    { status: 'queued', remoteStatus: 'queued', offlineId: 'local' }, { kind: 'offline', remoteStatus: 'queued' },
  ]) assert.doesNotMatch(ui.receiptBadge(receipt)[1], /✓/)
  for (const remoteStatus of ['accepted', 'queued']) assert.match(ui.receiptBadge({ remoteStatus })[1], /✓/)
})

test('workspace picker opens drives first, retry is explicit and ownership requires a live writable resume', async () => {
  let conflict = true
  const { calls, drawer } = await client(({ url, body }) => {
    if (url.includes('/fs?')) return { ok: true, roots: [{ name: 'D', path: 'D:/' }] }
    if (url.endsWith('/transport')) return { ok: true }
    if (body?.method === 'thread/resume') return { ...ok({ thread: { id: 't' } }), readOnly: conflict }
  })
  const ui = drawer()
  await ui.browseWorkspace()
  assert.ok(calls.at(-1).url.endsWith('/fs?rootsOnly=1'))
  assert.equal(ui.STATE.ui.workspaceList.roots[0].path, 'D:/')
  await ui.retryDirect('a')
  const transport = calls.filter(c => c.url.includes('/transport'))
  assert.equal(transport.length, 1)
  assert.ok(transport[0].url.endsWith('/transport'))
  assert.deepEqual(transport[0].body, { mode: 'auto', retry: true })
  assert.equal(await ui.verifyOwnership('a', 't'), false)
  assert.equal(calls.at(-1).body.allowCached, false)
  conflict = false
  assert.equal(await ui.verifyOwnership('a', 't'), true)
})

test('notifications never navigate using an unrelated active device', async () => {
  const { context, drawer, messages } = await client()
  const ui = drawer()
  const notifications = []
  context.CodexRM.postNative = async (_, payload) => notifications.push(payload)
  ui.installHostAndBridgeListeners()
  const notify = payload => context.dispatchEvent({ type: 'codexrm:event', detail: { type: 'toast', payload } })
  notify({ deviceId: 'b', threadId: 'other' })
  notify({ threadId: 'orphan' })
  assert.equal(notifications[0].deviceId, 'b')
  assert.equal(notifications[1].deviceId, '')
  assert.equal(notifications[1].threadId, '')
  ui.handleTrayAction({ threadId: 'orphan' })
  assert.ok(!messages.some(m => m.type === 'navigate-to-route'))
  ui.handleTrayAction({ deviceId: 'a', threadId: 'mine' })
  assert.equal(messages.at(-1).path, '/local/mine')
})

// Run the pinned Desktop build's own parser and transcript mapper when staged.
// Only instantiate their dependency graph. No renderer entrypoint or network.
test('staged Codex Usage parser and transcript mapper accept bridge responses', async t => {
  const base = new URL('../../output/webview/assets/', import.meta.url)
  const core = new URL('async/509236.1786ba97b3.js', base)
  if (!fs.existsSync(core)) return t.skip('Matching native renderer is not staged')
  const modules = {}, cache = new Map()
  const header = 'export const __webpack_modules__='
  const chunks = fs.readdirSync(base).filter(name => /^\d+\..+\.js$/.test(name))
  chunks.push('async/451501.83ee92752d.js', 'async/509236.1786ba97b3.js')
  for (const name of chunks) {
    const text = fs.readFileSync(new URL(name, base), 'utf8')
    if (!text.includes(header)) continue
    const body = text.slice(text.indexOf(header) + header.length).replaceAll('import.meta.url', '"local"')
    Object.assign(modules, vm.runInNewContext('var modules=' + body + '\nmodules', { URL }, { filename: name }))
  }
  function load(id) {
    if (!cache.has(id)) {
      const module = { exports: {} }
      cache.set(id, module)
      modules[id](module, module.exports, load)
    }
    return cache.get(id).exports
  }
  load.j = 348410
  load.r = obj => Object.defineProperty(obj, '__esModule', { value: true })
  load.n = mod => () => mod
  load.nmd = mod => mod
  load.d = (obj, getters, values) => {
    for (const key in getters) Object.defineProperty(obj, key, { get: getters[key] })
    Object.assign(obj, values)
  }
  const items = [
    { id: 'u', type: 'userMessage', content: [{ type: 'text', text: 'prompt' }] },
    { id: 'a', type: 'agentMessage', text: 'reply' },
    { id: 'r', type: 'reasoning', summary: ['step'], content: [] },
    { id: 'cmd', type: 'commandExecution', command: 'echo ok', aggregatedOutput: 'ok', commandActions: [], status: 'completed', cwd: '/work' },
    { id: 'diff', type: 'fileChange', changes: [{ path: 'file', kind: { type: 'add' }, diff: '+ok' }] },
  ]
  const { context, manager, services, rpc } = await client(({ body }) => body?.method === 'thread/turns/list'
    ? ok({ data: [{ id: 'turn', items, status: 'completed' }] }) : undefined)
  const { response } = await services.httpFetch.fetch(1, { url: '/wham/usage' })
  assert.equal(load('j4R8').M(await new Response(response.body).json()).plan_type, 'plus')
  const page = await rpc('thread/turns/list', { threadId: 't', sortDirection: 'desc' })
  const turns = load('W2wh').p({
    threadId: 't', turns: page.data.slice().reverse(), cwd: '/work', model: 'test',
    permissions: { approvalPolicy: 'on-request', sandboxPolicy: { type: 'workspaceWrite', writableRoots: ['/work'] } },
  })
  assert.deepEqual(plain(turns[0].items.map(item => item.type)), items.map(item => item.type))

  // Exercise the actual adapter method that the native history route calls.
  const moduleText = modules.TEmE.toString()
  const adapter = moduleText.slice(moduleText.indexOf('class s2 extends p.T'), moduleText.indexOf('function s5(e)', moduleText.indexOf('class s2 extends p.T')))
  const Adapter = vm.runInNewContext('(' + adapter + ')', {
    p: { T: class {} }, c: Symbol.dispose, sW: x => x,
  })
  let conversation, loaded
  const sw = {
    isConversationSuppressedAfterArchive: () => false,
    getConversation: () => conversation,
    hydrateBackgroundThreads: async ([id]) => { conversation = { id } },
    loadOlderConversationHistoryPage: async id => { loaded = await rpc('thread/turns/list', { threadId: id }) },
    startConversation: (_, options) => options.requestOwner,
  }
  const owner = context.CodexRM.accountOwner()
  context.__crmSwManagers.local = new Adapter(() => sw, 'client', owner)
  assert.equal(await manager.ensureConversationFirstPage('t'), true)
  assert.equal(loaded.data[0].items.length, items.length)
  assert.equal((await manager.startConversation({}, { requestOwner: owner })).accountId, owner.accountId)
})

test('a workspace change invalidates old text and attachments for the same thread id', async () => {
  let cwd = '/one'
  const { services, rpc, calls } = await client(({ body }) => {
    if (body?.method === 'thread/read') return ok({ thread: { id: 't', cwd } })
  })
  const app = services.applicationState
  const key = 'composer-prompt-drafts-v2'
  await rpc('thread/read', { threadId: 't' })
  await app.updatePersistedAtom(key, { 'local:t': { prompt: 'one', attachments: [{ stagingId: 'staged' }] } })
  cwd = '/two'
  await rpc('thread/read', { threadId: 't' })
  assert.equal((await app.read(key)).value['local:t'], undefined)
  await app.updatePersistedAtom(key, { 'local:t': { prompt: 'two' } })
  assert.equal(calls.at(-1).body.workspace, '/two')
  assert.deepEqual(calls.at(-1).body.attachments, [])
  cwd = '/one'
  await rpc('thread/read', { threadId: 't' })
  assert.equal((await app.read(key)).value['local:t'].fileAttachments[0].stagingId, 'staged')
})

test('ambiguous native submissions use the renderer delivery error, without retry or synthetic turn', async () => {
  const { calls, messages, services } = await client(({ url }) => {
    if (url.endsWith('/send')) return { ok: true, receipt: { status: 'pending', deliveryId: 'p' } }
  })
  await services.appServer.request({ request: { id: 15, method: 'turn/start', params: { threadId: 't', input: [{ type: 'text', text: 'hello' }] } } })
  await new Promise(resolve => setImmediate(resolve))
  const update = messages.find(m => m.type === 'mcp-request-delivery')?.update
  assert.equal(update.delivery.stage, 'outcome-unknown')
  assert.equal(update.delivery.requestId, 15)
  assert.equal(update.delivery.data.receipt.deliveryId, 'p')
  assert.ok(!messages.some(m => m.message?.id === 15 && m.message.result))
  assert.equal(calls.filter(c => c.url.endsWith('/send')).length, 1)
})

test('reversed cached pages hydrate metadata and invalid pages fail explicitly', async () => {
  const { rpc } = await client(({ body }) => {
    if (body?.method === 'thread/resume') return { ...ok({ data: [{ id: 'newer' }, { id: 'older' }], nextCursor: 'cursor' }), cached: true }
    if (body?.method === 'thread/read') return ok({ thread: { id: 't', cwd: '/work' } })
    if (body?.method === 'thread/turns/list') return ok({})
  })
  const res = await rpc('thread/resume', { threadId: 't' })
  assert.deepEqual(plain(res.thread.turns.map(turn => turn.id)), ['older', 'newer'])
  assert.equal(res.nextCursor, 'cursor')
  await assert.rejects(rpc('thread/turns/list', { threadId: 't' }), /Missing history page/)
})

test('offline entries are cancelable by id and device alias may be cleared', async () => {
  const { calls, context, drawer } = await client(({ url, method }) => {
    if (url === '/api/client/offline') return { items: [] }
    if (method === 'PATCH') return { ok: true, device: { id: 'a', alias: '', agentName: 'PC' } }
  })
  const ui = drawer()
  ui.STATE.devices = [{ device: { id: 'a', agentName: 'PC', alias: 'alias' } }]
  context.prompt = () => ''
  await ui.handleAction('rename-device', { dataset: { id: 'a' } })
  assert.deepEqual(calls.find(c => c.method === 'PATCH').body, { alias: '' })
  ui.STATE.offline = [{ deviceId: 'a', id: 'local', status: 'queued' }]
  assert.match(ui.renderQueueTab(), /data-act="cancel-offline"/)
  await ui.handleAction('cancel-offline', { dataset: { id: 'local' } })
  assert.equal(calls.find(c => c.method === 'DELETE').url, '/api/client/offline/local')
  assert.equal(ui.STATE.offline.length, 0)
})
