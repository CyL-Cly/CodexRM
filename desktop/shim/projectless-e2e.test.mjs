import assert from 'node:assert/strict'
import fs from 'node:fs'
import vm from 'node:vm'
import test from 'node:test'

const source = file => fs.readFileSync(new URL(file, import.meta.url), 'utf8')
const projectCatalogSrc = source('project-catalog.js')
const modelCatalogSrc = source('model-catalog.js')
const preloadSrc = source('preload-shim.js')
const overlaySrc = source('overlay.js')
const plain = value => JSON.parse(JSON.stringify(value))
const ok = result => ({ ok: true, result })

async function waitFor(predicate, label = 'condition', timeoutMs = 3000) {
  const start = Date.now()
  for (;;) {
    const value = predicate()
    if (value) return value
    if (Date.now() - start > timeoutMs) throw new Error('Timed out waiting for ' + label)
    await new Promise(r => setImmediate(r))
  }
}

const OFFICIAL_PROJECT_ID = 'official-proj-1'
const OFFICIAL_ROOT = 'D:\\RealRepo'
const REMOTE_DEFAULT_ROOT = 'C:\\RemoteHome\\Documents\\Codex'

function createBackend() {
  const config = { desktop: { projectlessWorkspaceRoot: null, localeOverride: 'zh-CN' } }
  const threads = new Map()
  const dirs = new Set()
  const serverAtoms = {}
  const threadStartRequests = []
  const metadataUpdates = []
  const sendCalls = []
  const fsRequests = []
  let threadSeq = 0
  let fsMode = 'ok'
  let batchWriteShouldFail = false

  const sepFor = p => (p.includes('\\') ? '\\' : '/')
  const joinP = (a, b) => {
    const s = sepFor(a)
    return a.replace(/[\\/]+$/, '') + s + b
  }
  const keyOf = p => p.toLowerCase().replace(/\//g, '\\')
  const ensureDir = p => { dirs.add(keyOf(p)) }
  const isAbs = p => typeof p === 'string' && (/^[A-Za-z]:[\\/]/.test(p) || /^\\\\[^\\/]+[\\/][^\\/]+/.test(p) || (p.startsWith('/') && !p.startsWith('//')))

  function rpc(method, params = {}) {
    if (method === 'config/read') {
      return { ok: true, result: { config: structuredClone(config) } }
    }
    if (method === 'config/batchWrite') {
      if (params.filePath !== undefined && params.filePath !== null) {
        return { ok: false, code: -32602, error: { code: -32602, message: '远程配置写入不能指定本机文件路径' } }
      }
      if (batchWriteShouldFail) {
        return { ok: false, code: -32000, error: { code: -32000, message: '磁盘写入失败' } }
      }
      for (const edit of params.edits || []) {
        if (edit.keyPath === 'desktop.projectlessWorkspaceRoot') {
          config.desktop.projectlessWorkspaceRoot = edit.value
        }
        if (edit.keyPath === 'desktop.localeOverride') {
          config.desktop.localeOverride = edit.value
        }
      }
      return { ok: true, result: { status: 'ok' } }
    }
    if (method === 'codexrm/projectless/default-root') {
      return { ok: true, result: { workspaceRoot: REMOTE_DEFAULT_ROOT } }
    }
    if (method === 'codexrm/projectless/create-paths') {
      const root = typeof params.path === 'string' && params.path.trim() ? params.path.trim() : REMOTE_DEFAULT_ROOT
      if (!isAbs(root) || /^~(?:[\\/]|$)/.test(root)) {
        return { ok: false, code: -32602, error: { code: -32602, message: '项目外目录必须是绝对路径' } }
      }
      if (params.createSplitDirectories !== undefined && typeof params.createSplitDirectories !== 'boolean') {
        return { ok: false, code: -32602, error: { code: -32602, message: 'createSplitDirectories 必须是布尔值' } }
      }
      ensureDir(root)
      const dateDir = joinP(root, '2027-01-15')
      ensureDir(dateDir)
      const hasDirName = params.directoryName !== undefined && params.directoryName !== null
      const src = hasDirName ? String(params.directoryName) : String(params.prompt ?? '')
      const parts = src.toLowerCase().match(/[a-z0-9]+/g) || []
      const useParts = hasDirName ? parts : parts.slice(0, 6)
      const slug = (useParts.length ? useParts.join('-') : 'new-chat').slice(0, 80) || 'new-chat'
      let cwd = null
      for (let i = 0; i < 100; i++) {
        const candidate = joinP(dateDir, i === 0 ? slug : `${slug}-${i + 1}`)
        if (!dirs.has(keyOf(candidate))) { ensureDir(candidate); cwd = candidate; break }
      }
      if (!cwd) return { ok: false, code: -32000, error: { code: -32000, message: '无法分配唯一的聊天目录' } }
      const split = params.createSplitDirectories !== false
      let outputDirectory = cwd
      if (split) {
        ensureDir(joinP(cwd, 'outputs'))
        ensureDir(joinP(cwd, 'work'))
        outputDirectory = joinP(cwd, 'outputs')
      }
      return { ok: true, result: { cwd, outputDirectory, workspaceRoot: root } }
    }
    if (method === 'thread/start') {
      threadStartRequests.push(structuredClone(params))
      // Mimic legacy agent.go default cwd fallback if shim lets missing cwd pass through.
      const cwd = typeof params.cwd === 'string' && params.cwd ? params.cwd : 'D:\\AgentDefaultCwd'
      const id = `th-e2e-${++threadSeq}`
      const thread = {
        id, cwd, preview: '', source: 'vscode', model: params.model || 'gpt-6.3-astra',
        modelProvider: params.modelProvider || 'custom', status: { type: 'idle' },
        createdAt: 1798800000 + threadSeq, updatedAt: 1798800000 + threadSeq, turns: [],
      }
      threads.set(id, thread)
      return { ok: true, result: { thread } }
    }
    if (method === 'thread/resume' || method === 'thread/read') {
      const thread = threads.get(params.threadId) || {
        id: params.threadId, cwd: OFFICIAL_ROOT, modelProvider: 'custom', createdAt: 1798800000, updatedAt: 1798800000, turns: [],
      }
      return { ok: true, result: { thread: structuredClone(thread) } }
    }
    if (method === 'thread/list') {
      const data = [...threads.values()].map(t => {
        const row = structuredClone(t)
        delete row.workspaceKind // app-server thread/list omits workspaceKind
        return row
      })
      return { ok: true, result: { data, nextCursor: null } }
    }
    if (method === 'thread/metadata/update') {
      metadataUpdates.push(structuredClone(params))
      return { ok: true, result: {} }
    }
    if (method === 'codexrm/projects/list') {
      return {
        ok: true,
        result: {
          available: true,
          localProjects: {
            [OFFICIAL_PROJECT_ID]: { id: OFFICIAL_PROJECT_ID, name: 'RealRepo', rootPaths: [OFFICIAL_ROOT], createdAt: 1798800000000, updatedAt: 1798800000000 },
          },
          projectOrder: [OFFICIAL_PROJECT_ID],
          pinnedProjectIds: [],
          projectAppearances: {},
          sidebarProjectThreadOrders: {},
          threadProjectAssignments: {},
          projectlessThreadIds: [],
          threadWorkspaceRootHints: {},
          threadProjectlessOutputDirectories: {},
        },
      }
    }
    if (method === 'codexrm/thread/pins') return { ok: true, result: { ids: [] } }
    if (method === 'model/list') {
      return { ok: true, result: { data: [{ id: 'gpt-6.3-astra', model: 'gpt-6.3-astra', displayName: 'Astra' }], nextCursor: null } }
    }
    if (method === 'codexrm/model/list') return { ok: true, result: { providers: [] } }
    return { ok: true, result: {} }
  }

  function handleHttp(url, options = {}) {
    const method = (options.method || 'GET').toUpperCase()
    const body = typeof options.body === 'string' ? JSON.parse(options.body) : options.body
    if (url.endsWith('/api/client/bootstrap')) {
      return { status: 200, json: { ok: true, activeDeviceId: 'a', devices: [{ device: { id: 'a', alias: 'PC' } }], prefs: { theme: 'dark' } } }
    }
    if (url.includes('/api/client/auth')) return { status: 200, json: { ok: true } }
    if (url.includes('/api/client/drafts')) return { status: 200, json: { ok: true, drafts: [] } }
    if (url.includes('/api/client/persisted-atoms')) {
      if (method === 'GET') return { status: 200, json: { state: structuredClone(serverAtoms) } }
      for (const [k, v] of Object.entries(body?.state || {})) {
        if (v === null) delete serverAtoms[k]
        else serverAtoms[k] = v
      }
      return { status: 200, json: { ok: true, state: structuredClone(serverAtoms) } }
    }
    if (url.endsWith('/workspaces')) return { status: 200, json: { ok: true, result: { workspaces: [{ path: OFFICIAL_ROOT }] } } }
    if (url.endsWith('/overview')) return { status: 200, json: { ok: true, result: { cwd: OFFICIAL_ROOT } } }
    if (url.includes('/fs')) {
      fsRequests.push(url)
      if (fsMode === '403') return { status: 403, json: { ok: false, error: 'forbidden: file management disabled' } }
      if (fsMode === 'fallback') {
        return { status: 200, json: { ok: true, allowed: false, manualFallback: true, error: '此电脑未允许远程管理文件' } }
      }
      const u = new URL(url, 'http://127.0.0.1:10001/')
      const p = u.searchParams.get('path') || ''
      return {
        status: 200,
        json: {
          ok: true, allowed: true, path: p || 'E:\\root', parent: 'E:\\',
          directories: [{ name: 'sub', path: (p || 'E:\\root') + '\\sub' }],
          roots: [{ name: 'E:', path: 'E:\\' }],
        },
      }
    }
    if (url.endsWith('/send')) {
      sendCalls.push(structuredClone(body))
      return { status: 200, json: { ok: true, raw: { turn: { id: `turn-send-${sendCalls.length}`, status: 'inProgress', items: [] } } } }
    }
    if (url.endsWith('/rpc')) return { status: 200, json: rpc(body.method, body.params || {}) }
    return { status: 200, json: { ok: true } }
  }

  return {
    config, threads, serverAtoms, threadStartRequests, metadataUpdates, sendCalls, fsRequests, handleHttp, rpc,
    setFsMode: m => { fsMode = m },
    setBatchWriteFail: v => { batchWriteShouldFail = v },
  }
}

async function createHarness({ backend = createBackend(), savedStorage = new Map() } = {}) {
  const listeners = new Map()
  const docListeners = new Map()
  const pendingTimeouts = new Map()
  let timerSeq = 0
  let socket = null
  let services = null

  function fakeSetTimeout(fn, ms, ...args) {
    if (!ms) { queueMicrotask(() => fn(...args)); return 0 }
    const id = ++timerSeq
    pendingTimeouts.set(id, () => fn(...args))
    return id
  }
  function fakeClearTimeout(id) { pendingTimeouts.delete(id) }
  async function flushTimeouts(rounds = 2) {
    for (let r = 0; r < rounds; r++) {
      const batch = [...pendingTimeouts.entries()]
      for (const [id, run] of batch) {
        if (pendingTimeouts.delete(id)) run()
      }
      await new Promise(r => queueMicrotask(r))
    }
  }

  const makeEl = tag => {
    const handlers = new Map()
    const queries = new Map()
    const el = {
      tagName: String(tag || 'div').toUpperCase(),
      style: { setProperty() {}, removeProperty() {} },
      classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
      dataset: {},
      children: [],
      lastChild: null,
      parentNode: null,
      innerHTML: '',
      textContent: '',
      value: '',
      open: false,
      setAttribute(k, v) { this[k] = v; if (k === 'id') this.id = v },
      removeAttribute() {},
      getAttribute(k) { return this[k] ?? null },
      appendChild(node) {
        node.parentNode = el
        if (!el.children.includes(node)) el.children.push(node)
        el.lastChild = node
        return node
      },
      remove() {
        el.removed = true
        if (el.parentNode) el.parentNode.children = el.parentNode.children.filter(c => c !== el)
        el.parentNode = null
      },
      contains: () => false,
      addEventListener(type, fn) {
        if (!handlers.has(type)) handlers.set(type, [])
        handlers.get(type).push(fn)
      },
      removeEventListener(type, fn) {
        if (handlers.has(type)) handlers.set(type, handlers.get(type).filter(f => f !== fn))
      },
      fire(type, ev = {}) {
        for (const fn of [...(handlers.get(type) || [])]) fn({ type, target: el, preventDefault() {}, ...ev })
      },
      showModal() { el.open = true },
      close() { el.open = false; el.fire('close') },
      querySelector(sel) {
        if (!queries.has(sel)) queries.set(sel, makeEl('div'))
        return queries.get(sel)
      },
      querySelectorAll() { return [] },
    }
    return el
  }

  const documentElement = makeEl('html')
  const head = makeEl('head')
  const body = makeEl('body')
  const document = {
    readyState: 'loading',
    documentElement,
    head,
    body,
    hidden: false,
    visibilityState: 'visible',
    title: 'Codex',
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, [])
      docListeners.get(type).push(fn)
    },
    removeEventListener() {},
    querySelector() { return null },
    querySelectorAll() { return [] },
    getElementById() { return null },
    createElement: makeEl,
  }

  const localStorage = {
    getItem: k => (savedStorage.has(k) ? savedStorage.get(k) : null),
    setItem: (k, v) => savedStorage.set(k, String(v)),
    removeItem: k => savedStorage.delete(k),
  }

  const context = vm.createContext({
    Symbol, URL, URLSearchParams, Blob, FormData, Headers, Response, AbortController, ReadableStream,
    TextEncoder, TextDecoder, crypto, performance, console, setImmediate, queueMicrotask, structuredClone,
    setTimeout: fakeSetTimeout, clearTimeout: fakeClearTimeout,
    setInterval() { return 1 }, clearInterval() {},
    navigator: { language: 'zh-CN', sendBeacon: () => true, clipboard: { writeText: async () => {}, readText: async () => '' } },
    location: new URL('http://127.0.0.1:10001/'),
    history: { replaceState() {} },
    screen: { width: 1280, height: 800 },
    devicePixelRatio: 1,
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    localStorage,
    document,
    CustomEvent: class CustomEvent { constructor(type, init = {}) { this.type = type; Object.assign(this, init) } },
    MessageEvent: class MessageEvent { constructor(type, init = {}) { this.type = type; Object.assign(this, init) } },
    WebSocket: class FakeWS {
      constructor(url) { this.url = url; this.readyState = 0; socket = this }
      close() { this.readyState = 3 }
      send() {}
    },
    addEventListener(name, fn) {
      if (!listeners.has(name)) listeners.set(name, [])
      listeners.get(name).push(fn)
    },
    removeEventListener(name, fn) {
      if (listeners.has(name)) listeners.set(name, listeners.get(name).filter(f => f !== fn))
    },
    dispatchEvent(ev) {
      for (const fn of [...(listeners.get(ev.type) || [])]) fn(ev)
      return true
    },
    __crmSwManagers: { local: {} },
    __crmCapnweb: {
      RpcTarget: class {},
      createHostSession(port, host) {
        services = host.services
        return { remoteMain: { onRpcBroken() {} } }
      },
    },
    async fetch(url, options = {}) {
      const r = backend.handleHttp(url, options)
      return new Response(JSON.stringify(r.json), {
        status: r.status,
        headers: { 'Content-Type': 'application/json' },
      })
    },
  })
  vm.runInContext('globalThis.window = globalThis', context)
  vm.runInContext(projectCatalogSrc, context)
  vm.runInContext(modelCatalogSrc, context)
  vm.runInContext(preloadSrc, context)
  await context.CodexRM.ready
  vm.runInContext('dispatchEvent({ type: "message", source: window, data: { type: "connect-app-host", port: {} } })', context)

  const manager = services.appServerManagers.openAccount('local')
  const rpc = (method, params = {}) => manager.request({ request: { method, params } })

  function mountOverlay() {
    vm.runInContext(overlaySrc, context)
    vm.runInContext(`
      mount();
      installHostAndBridgeListeners();
      STATE.activeDeviceId = 'a';
      STATE.ready = true;
    `, context)
    return vm.runInContext(`({
      openProjectlessDirectoryPicker,
      getCurrent: () => projectlessDirPicker,
      STATE,
      handleAction,
    })`, context)
  }

  return {
    context, services, rpc, socket, savedStorage, localStorage, backend, flushTimeouts,
    mountOverlay,
    actTarget(act) {
      return {
        dataset: { crmPlAct: act },
        closest(sel) { return sel === '[data-crm-pl-act]' ? this : null },
      }
    },
    dirTarget(p) {
      return {
        dataset: { crmPlDir: p },
        closest(sel) { return sel === '[data-crm-pl-dir]' ? this : null },
      }
    },
  }
}

test('projectless end-to-end: config, chooseDirectory+overlay modal, createPaths, thread/start, hints, persistence and switching', async () => {
  const backend = createBackend()
  const h = await createHarness({ backend })
  const { services, rpc, context } = h

  assert.equal(services.copilot, null)

  // 1. Initial state: unconfigured root returns object from default-root; settings read has {configured,effective}.
  assert.deepEqual(plain(await services.settings.read('projectlessWorkspaceRoot')), { configured: null, effective: null })
  assert.deepEqual(plain(await services.projectlessThreads.readWorkspaceRoot()), { workspaceRoot: REMOTE_DEFAULT_ROOT })
  assert.equal(await services.projectCatalog.readSelection(), null)

  // 2. Settings Change via projectlessWorkspace.chooseDirectory + real overlay modal (remote fs browsing).
  const overlayUi = h.mountOverlay()
  let chosen = services.projectlessWorkspace.chooseDirectory({ title: 'Choose' })
  assert.equal(typeof chosen.then, 'function')
  let picker = await waitFor(() => overlayUi.getCurrent(), 'overlay modal open')
  await waitFor(() => !overlayUi.getCurrent()?.browseLoading, 'initial /fs browse to settle')
  assert.equal(picker.browseAvailable, true)
  const inputEl = picker.dialog.querySelector('#crm-pl-dir-input')
  assert.equal(inputEl.value, REMOTE_DEFAULT_ROOT)
  picker.dialog.querySelector('#crm-pl-dir-input').value = 'E:\\root'
  h.context.dispatchEvent({ type: 'noop' })
  picker.dialog.fire('click', { target: h.actTarget('confirm') })
  assert.equal(await chosen, 'E:\\root')
  assert.equal(overlayUi.getCurrent(), null)
  // chooseDirectory itself must not write settings.
  assert.equal(backend.config.desktop.projectlessWorkspaceRoot, null)

  await services.settings.write('projectlessWorkspaceRoot', 'E:\\root')
  assert.equal(backend.config.desktop.projectlessWorkspaceRoot, 'E:\\root')
  assert.deepEqual(plain(await services.projectlessThreads.readWorkspaceRoot()), { workspaceRoot: 'E:\\root' })

  // chooseDirectory cancel / ESC paths resolve null.
  chosen = services.projectlessWorkspace.chooseDirectory()
  picker = await waitFor(() => overlayUi.getCurrent(), 'modal open for cancel')
  picker.dialog.fire('cancel')
  assert.equal(await chosen, null)
  assert.equal(overlayUi.getCurrent(), null)

  chosen = services.projectlessWorkspace.chooseDirectory()
  picker = await waitFor(() => overlayUi.getCurrent(), 'modal open for ESC')
  picker.dialog.fire('keydown', { key: 'Escape' })
  assert.equal(await chosen, null)

  // Overlay directory browser navigation & choose current directory.
  chosen = services.projectlessWorkspace.chooseDirectory()
  picker = await waitFor(() => overlayUi.getCurrent(), 'modal open for browse')
  await waitFor(() => !overlayUi.getCurrent()?.browseLoading, 'initial browse')
  const subPath = REMOTE_DEFAULT_ROOT + '\\sub'
  picker.dialog.fire('click', { target: h.dirTarget(subPath) })
  await waitFor(() => overlayUi.getCurrent()?.browsePath === subPath, 'sub directory browse')
  picker = overlayUi.getCurrent()
  picker.dialog.fire('click', { target: h.actTarget('use-current') })
  assert.equal(picker.dialog.querySelector('#crm-pl-dir-input').value, subPath)
  picker.dialog.fire('click', { target: h.actTarget('confirm') })
  assert.equal(await chosen, subPath)

  // 3. Invalid settings rejected, remote batchWrite failure surfaces.
  await assert.rejects(services.settings.write('projectlessWorkspaceRoot', '~/nope'), /绝对路径/)
  await assert.rejects(services.settings.write('projectlessWorkspaceRoot', {}), /绝对路径/)
  backend.setBatchWriteFail(true)
  await assert.rejects(services.settings.write('projectlessWorkspaceRoot', 'E:\\other'), /磁盘写入失败/)
  backend.setBatchWriteFail(false)
  assert.equal(backend.config.desktop.projectlessWorkspaceRoot, 'E:\\root')

  // 4. First message preparation: createPaths with prompt, not selectedWorkspace.
  h.localStorage.setItem('codexrm:workspace:a', OFFICIAL_ROOT)
  const task = services.projectlessThreads.createPaths({ prompt: 'Plan trip to Kyoto' })
  const paths = plain(await task.wait())
  assert.equal(paths.workspaceRoot, 'E:\\root')
  assert.ok(paths.cwd.startsWith('E:\\root\\2027-01-15\\plan-trip-to-kyoto'), paths.cwd)
  assert.equal(paths.outputDirectory, paths.cwd + '\\outputs')

  // 5. thread/start carries cwd & runtimeWorkspaceRoots, NO projectId, even if a bogus local projectId is passed.
  await services.threadProjectAssignments.updateProjectlessThread({
    threadId: 'pre-existing-unassigned', projectless: false, outputDirectory: null,
  })
  // Official IDs known from remote snapshot are kept; non-official IDs removed (tested further below).
  const started = plain(await rpc('thread/start', {
    model: 'gpt-6.3-astra',
    cwd: paths.cwd,
    runtimeWorkspaceRoots: [paths.workspaceRoot],
    workspaceKind: 'projectless',
    projectId: 'crm-proj-deadbeefdeadbeef',
    config: { workspace_kind: 'projectless', model_provider: 'codex_vscode_copilot' },
    modelProvider: 'codex_vscode_copilot',
  }))
  assert.ok(started.thread.id)
  const startReq = backend.threadStartRequests.at(-1)
  assert.equal(startReq.cwd, paths.cwd)
  assert.deepEqual(startReq.runtimeWorkspaceRoots, ['E:\\root'])
  assert.equal('projectId' in startReq, false, 'thread/start must not carry projectId for projectless')
  assert.notEqual(startReq.modelProvider, 'codex_vscode_copilot')
  assert.notEqual(startReq.config?.model_provider, 'codex_vscode_copilot')
  const threadId = started.thread.id

  // 6. Metadata writes (fire-and-forget as official H366 does): two maps stay separate, membership mutually exclusive.
  await Promise.all([
    services.threadProjectAssignments.updateProjectlessThread({ threadId, projectless: true }),
    services.threadProjectAssignments.updateProjectlessThread({ threadId, workspaceRoot: paths.workspaceRoot }),
    services.threadProjectAssignments.updateProjectlessThread({ threadId, outputDirectory: paths.outputDirectory }),
    rpc('thread/metadata/update', { threadId, projectId: '' }),
  ])
  await services.localThreadCatalog.requestStartupSync()
  const K = context.CodexRMProjectCatalog.GLOBAL_KEYS
  const rootHints = plain(await services.applicationState.read(K.THREAD_WORKSPACE_ROOT_HINTS))
  const outHints = plain(await services.applicationState.read(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES))
  assert.equal(rootHints.value[threadId], 'E:\\root')
  assert.equal(outHints.value[threadId], paths.outputDirectory)
  let memberships = plain(await services.threadProjectAssignments.readMemberships())
  assert.ok(memberships.projectlessThreadIds.includes(threadId))
  assert.equal(memberships.assignments[threadId], undefined)
  const locals = plain(await services.projectCatalog.readLocalProjects())
  const projForKyoto = Object.values(locals).find(p => p.rootPaths.some(r => r.includes('plan-trip-to-kyoto')))
  assert.equal(projForKyoto, undefined, 'projectless thread cwd must not create pseudo project')

  // Pin works without projectId.
  await services.pinnedThreads.set({ threadId, pinned: true })
  assert.ok(plain(await services.pinnedThreads.list({})).threadIds.includes(threadId))

  // 7. Persist selected-project = null and sync mirror to server persisted-atoms (only whole-package key).
  await services.applicationState.write('selected-project', { type: 'local', projectId: OFFICIAL_PROJECT_ID })
  assert.deepEqual(plain(await services.projectCatalog.readSelection()), { type: 'local', projectId: OFFICIAL_PROJECT_ID })
  assert.deepEqual(plain(await services.applicationState.write('selected-project', null)), { success: true })
  assert.equal(await services.projectCatalog.readSelection(), null)
  assert.deepEqual(plain(await services.applicationState.read('selected-project')), { value: null })
  await h.flushTimeouts()
  await new Promise(r => setImmediate(r))
  const storageKey = 'codexrm:projects:v1:a'
  assert.ok(backend.serverAtoms[storageKey], 'server persisted-atoms must store whole-package snapshot')
  assert.equal(typeof backend.serverAtoms[storageKey], 'string')
  assert.equal(Object.hasOwn(backend.serverAtoms, 'selected-project'), false, 'bare global keys must not be written to global atom pool')
  assert.equal(Object.hasOwn(backend.serverAtoms, K.PROJECTLESS_THREAD_IDS), false)
  assert.equal(JSON.parse(backend.serverAtoms[storageKey]).selectedProject, null)

  // 8. Simulate full app restart on a NEW origin/port (empty localStorage) restoring ONLY server persisted-atoms.
  const h2 = await createHarness({ backend, savedStorage: new Map() })
  const services2 = h2.services
  assert.equal(await services2.projectCatalog.readSelection(), null, 'selected-project=null must survive reload without bouncing back to project')
  assert.deepEqual(plain(await services2.applicationState.read('selected-project')), { value: null })
  const memberships2 = plain(await services2.threadProjectAssignments.readMemberships())
  assert.ok(memberships2.projectlessThreadIds.includes(threadId))
  assert.equal(memberships2.assignments[threadId], undefined)
  assert.equal(plain((await services2.applicationState.read(K.THREAD_WORKSPACE_ROOT_HINTS))).value[threadId], 'E:\\root')
  assert.equal(plain((await services2.applicationState.read(K.THREAD_PROJECTLESS_OUTPUT_DIRECTORIES))).value[threadId], paths.outputDirectory)
  assert.deepEqual(plain(await services2.settings.read('projectlessWorkspaceRoot')), { configured: 'E:\\root', effective: 'E:\\root' })
  // getThreadStartProjectId only returns confirmed official local project IDs.
  assert.equal(await services2.threadProjectAssignments.getThreadStartProjectId({ projectKind: 'local', projectId: OFFICIAL_PROJECT_ID }), OFFICIAL_PROJECT_ID)
  assert.equal(await services2.threadProjectAssignments.getThreadStartProjectId({ projectKind: 'local', projectId: 'crm-proj-deadbeefdeadbeef' }), null)

  // 9. Switch project -> projectless -> switch thread membership -> project -> back to projectless.
  await services2.applicationState.write('selected-project', { type: 'local', projectId: OFFICIAL_PROJECT_ID })
  await h2.flushTimeouts()
  const h3 = await createHarness({ backend, savedStorage: new Map() })
  assert.deepEqual(plain(await h3.services.projectCatalog.readSelection()), { type: 'local', projectId: OFFICIAL_PROJECT_ID })
  await h3.services.applicationState.write('selected-project', null)
  await h3.flushTimeouts()
  const h4 = await createHarness({ backend, savedStorage: new Map() })
  assert.equal(await h4.services.projectCatalog.readSelection(), null)

  await h4.services.threadProjectAssignments.setMembership({
    threadId, assignment: { projectKind: 'local', projectId: OFFICIAL_PROJECT_ID },
  })
  let mAfterProject = plain(await h4.services.threadProjectAssignments.readMemberships())
  assert.deepEqual(mAfterProject.assignments[threadId], { projectKind: 'local', projectId: OFFICIAL_PROJECT_ID })
  assert.ok(!mAfterProject.projectlessThreadIds.includes(threadId))

  await h4.services.threadProjectAssignments.updateProjectlessThread({ threadId, projectless: true })
  mAfterProject = plain(await h4.services.threadProjectAssignments.readMemberships())
  assert.equal(mAfterProject.assignments[threadId], undefined)
  assert.ok(mAfterProject.projectlessThreadIds.includes(threadId))

  // 10. thread/start projectless missing cwd (~ or empty) is rejected in shim before hitting backend.
  const beforeStarts = backend.threadStartRequests.length
  for (const cwd of [undefined, '', '   ', '~', null]) {
    await assert.rejects(rpc('thread/start', {
      model: 'gpt-6.3-astra', workspaceKind: 'projectless', cwd,
    }), /项目外聊天缺少有效的远端工作目录/)
  }
  await assert.rejects(rpc('thread/start', {
    model: 'gpt-6.3-astra', config: { workspace_kind: 'projectless' }, cwd: '~',
  }), /项目外聊天缺少有效的远端工作目录/)
  assert.equal(backend.threadStartRequests.length, beforeStarts, 'guarded thread/start must not reach remote agent')

  // Official non-project thread/start with official projectId passes through, non-official projectId is dropped.
  await rpc('thread/start', { model: 'gpt-6.3-astra', cwd: OFFICIAL_ROOT, projectId: OFFICIAL_PROJECT_ID })
  assert.equal(backend.threadStartRequests.at(-1).projectId, OFFICIAL_PROJECT_ID)
  await rpc('thread/start', { model: 'gpt-6.3-astra', cwd: OFFICIAL_ROOT, projectId: 'crm-proj-0123456789abcdef' })
  assert.equal('projectId' in backend.threadStartRequests.at(-1), false)

  // 11. applicationState.write rules match official appServices.applicationState.
  await assert.rejects(services2.applicationState.write('project-order', []), /project-order/)
  for (const forbidden of ['thread-project-assignments', 'projectless-thread-ids', 'queued-follow-ups']) {
    assert.deepEqual(plain(await services2.applicationState.write(forbidden, forbidden === 'projectless-thread-ids' ? [] : {})), { success: false })
  }
  assert.deepEqual(plain(await services2.applicationState.write('new-task-project-by-computer', { v: 1 })), { success: true })

  // 12. Overlay modal fallback to pure input on fs 403 + input validation + cancel null.
  backend.setFsMode('403')
  const pFallback = services.projectlessWorkspace.chooseDirectory()
  picker = await waitFor(() => overlayUi.getCurrent(), 'modal open on 403')
  await waitFor(() => !overlayUi.getCurrent()?.browseLoading, '403 browse settle')
  picker = overlayUi.getCurrent()
  assert.equal(picker.browseAvailable, false)
  assert.match(picker.dialog.querySelector('#crm-pl-dir-status').textContent, /纯路径输入/)
  const fbInput = picker.dialog.querySelector('#crm-pl-dir-input')
  fbInput.value = '~/forbidden'
  picker.dialog.fire('click', { target: h.actTarget('confirm') })
  assert.ok(overlayUi.getCurrent(), 'modal must stay open for invalid ~ path')
  assert.match(picker.dialog.querySelector('#crm-pl-dir-error').textContent, /绝对路径/)
  fbInput.value = ''
  picker.dialog.fire('click', { target: h.actTarget('confirm') })
  assert.ok(overlayUi.getCurrent())
  fbInput.value = 'E:\\picked-from-overlay'
  picker.dialog.fire('click', { target: h.actTarget('confirm') })
  assert.equal(await pFallback, 'E:\\picked-from-overlay')
  assert.equal(overlayUi.getCurrent(), null)

  backend.setFsMode('fallback')
  const pFallback2 = services.projectlessWorkspace.chooseDirectory()
  picker = await waitFor(() => overlayUi.getCurrent(), 'modal open on manualFallback')
  await waitFor(() => !overlayUi.getCurrent()?.browseLoading, 'fallback browse settle')
  picker = overlayUi.getCurrent()
  assert.equal(picker.browseAvailable, false)
  picker.dialog.fire('click', { target: h.actTarget('cancel') })
  assert.equal(await pFallback2, null)
  backend.setFsMode('ok')

  // selectWorkspace soft refresh does not reload page and preserves persisted selected-project=null.
  assert.equal(typeof context.location.reload, 'undefined')
  const selRes = plain(await context.CodexRM.selectWorkspace('a', OFFICIAL_ROOT))
  assert.equal(selRes.ok, true)
  assert.equal(await services.projectCatalog.readSelection(), null)
})

test('persisted-atoms restore filters legacy bare global keys and runs before remote refresh merge', async () => {
  const backend = createBackend()
  const h1 = await createHarness({ backend })
  // Poison server pool with legacy bare global keys that disagree with snapshot; snapshot wins.
  await h1.services.applicationState.write('selected-project', { type: 'local', projectId: OFFICIAL_PROJECT_ID })
  await h1.flushTimeouts()
  await new Promise(r => setImmediate(r))
  const storageKey = 'codexrm:projects:v1:a'
  assert.ok(backend.serverAtoms[storageKey])

  backend.serverAtoms['selected-project'] = { type: 'local', projectId: 'stale-other-project' }
  backend.serverAtoms['projectless-thread-ids'] = ['stale-bare-id']
  backend.serverAtoms['codexrm:projects:v1:other-device'] = '{"deviceId":"other-device"}'

  const h2 = await createHarness({ backend, savedStorage: new Map() })
  assert.deepEqual(plain(await h2.services.projectCatalog.readSelection()), { type: 'local', projectId: OFFICIAL_PROJECT_ID })
  const memberships = plain(await h2.services.threadProjectAssignments.readMemberships())
  assert.ok(!memberships.projectlessThreadIds.includes('stale-bare-id'))

  // LocalStorage and server snapshot stay synchronized after restore.
  const storedLS = h2.localStorage.getItem(storageKey)
  assert.ok(typeof storedLS === 'string' && storedLS.length > 0)
  assert.equal(JSON.parse(storedLS).selectedProject.projectId, OFFICIAL_PROJECT_ID)
})
