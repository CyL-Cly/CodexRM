import { api } from './api.js'
import { bridge } from './bridge.js'
import { $, state as s, prefs, t, current, pathKey, storage, banner, handleError, closeMenu } from './ui.js'
import { renderChrome, renderSidebar, renderTree, renderHero, setupNavigation, dark, applyLayout, dismiss, showSide, palette } from './navigation.js'
import { renderToolbar, setupComposer, loadDraft, defaults } from './composer.js'
import { renderConversation, updateMessage, updateRequest, conversationActions, atBottom, finishTurn } from './conversation.js'
import { inspect, showActivity, inspectorActions, pickFolder } from './inspector.js'
import { setupSettings, settings, statusInSettings } from './settings.js'
import { playSound } from './sound.js'

const systemTheme = matchMedia('(prefers-color-scheme: dark)')
const native = (action, payload) => bridge.invoke(action, payload).catch(handleError)
s.width = Number(storage.get('inspectorWidth')) || 392
let saveTimer, saveQueue = Promise.resolve(), navigation = 0, unsubscribe, lastTheme
let pollTimer, streamRevision = 0, snapshotRevision = 0
const listRevision = { true: 0, false: 0 }
const completedTurns = new Map()
function save() {
  clearTimeout(saveTimer)
  saveTimer = setTimeout(() => {
    if (!s.loaded) return
    const snapshot = { ...prefs }
    saveQueue = saveQueue.then(() => api.savePreferences(snapshot)).catch(handleError)
  }, 180)
}
function applyTheme() {
  const root = document.documentElement
  const theme = prefs.theme === 'system' ? (s.systemDark ?? systemTheme.matches) ? 'dark' : 'light' : prefs.theme
  root.dataset.theme = theme
  root.lang = prefs.language
  root.style.setProperty('--scale', Math.max(.8, Math.min(1.5, prefs.fontScale || 1)))
  storage.set('theme', prefs.theme)
  if (theme !== lastTheme) {
    native('window:setTheme', { theme })
    lastTheme = theme
  }
}
function render() {
  applyTheme()
  applyLayout()
  renderChrome()
  renderSidebar()
  renderHero()
  renderToolbar()
  inspect().catch(handleError)
}
function upsert(thread) {
  if (!thread?.id) return
  const th = s.threads.find(item => item.id === thread.id)
  if (th) Object.assign(th, thread, { sandbox: thread.sandbox || th.sandbox })
  else s.threads.unshift(thread)
  if (thread.id === s.id) current().unread = false
}
function reset(id, cwd, data = {}) {
  ++navigation
  dismiss()
  s.id = id
  s.cwd = cwd || ''
  s.messages = data.messages || []
  s.approvals = data.pendingApprovals || []
  s.inputs = data.pendingInputs || []
  if (id && current()) current().unread = false
  defaults(current() || data.thread)
  banner()
  render()
  loadDraft()
  renderConversation()
  if (s.host.focused !== false) $('#prompt').focus()
  pollRunning()
}
function create(path = s.cwd, archived = false) {
  s.archived = archived
  reset('', path)
}

async function open(id) {
  const version = ++navigation
  const data = await api.thread(id)
  if (version !== navigation || s.backendExited) return
  upsert(data.thread)
  reset(id, data.thread.cwd, data)
}
async function refreshThread(id) {
  const version = navigation, revision = streamRevision
  const data = await api.thread(id)
  if (version !== navigation || id !== s.id || revision !== streamRevision || s.backendExited) return
  upsert(data.thread)
  s.messages = data.messages || []
  s.approvals = data.pendingApprovals || []
  s.inputs = data.pendingInputs || []
  renderConversation(atBottom())
  renderChrome()
  renderTree()
  renderToolbar()
  trayStatus()
}
function pollRunning(delay = 1800) {
  clearTimeout(pollTimer)
  if (s.connected || !s.loaded || !current()?.running) return
  const id = s.id
  pollTimer = setTimeout(async () => {
    if (s.connected || s.id !== id || !s.loaded) return
    try {
      await refreshThread(id)
      if (s.id === id) pollRunning()
    } catch {
      if (s.id === id) pollRunning(5000)
    }
  }, delay)
}
function sent(id, turnId, sandbox) {
  const thread = s.threads.find(th => th.id === id)
  if (!thread) return
  if (sandbox) thread.sandbox = sandbox
  // A short turn can finish on the socket before the POST resolves.
  if (turnId && completedTurns.get(id) === turnId) return
  thread.running = true
  thread.status = 'active'
  if (id === s.id) {
    ++streamRevision
    pollRunning(600)
  }
  renderTree()
  renderToolbar()
  trayStatus()
}
function replaceThreads(archived, rows) {
  const existing = new Map(s.threads.map(th => [th.id, th]))
  const list = new Map()
  for (const th of rows) {
    const sandbox = th.sandbox || existing.get(th.id)?.sandbox
    list.set(th.id, { ...th, sandbox, archived, unread: th.id === s.id ? false : th.unread })
  }
  s.threads = [...list.values(), ...s.threads.filter(th => !!th.archived !== archived && !list.has(th.id))]
}
async function loadThreads(archived = false) {
  const version = ++listRevision[archived]
  const before = new Set(s.threads.map(th => th.id))
  const rows = []
  let offset = 0
  do {
    const data = await api.threads({ archived, limit: 100, offset })
    if (version !== listRevision[archived] || s.backendExited) return
    rows.push(...(data.threads || []))
    offset += data.threads?.length || 0
    if (!data.hasMore || !data.threads?.length) break
  } while (true)
  // Keep conversations created while the list request was in flight.
  for (const th of s.threads) {
    if (!!th.archived === archived && !before.has(th.id)) rows.push(th)
  }
  replaceThreads(archived, rows)
  renderTree()
  renderToolbar()
  trayStatus()
}
async function refreshWorkspaces() {
  s.workspaces = (await api.workspaces()).workspaces || []
  renderHero()
  renderTree()
  renderChrome()
  renderToolbar()
}
async function pickWorkspace() {
  const path = await pickFolder()
  if (path) {
    await api.openWorkspace(path)
    await refreshWorkspaces()
  }
  return path
}
async function reloadModels() {
  const { models, current } = await api.models()
  s.models = models || []
  if (!s.model) s.model = current?.model || ''
  if (!s.effort) s.effort = current?.effort || ''
  renderToolbar()
}
function changePanel(enabled, tab = prefs.inspectorTab, path) {
  dismiss()
  prefs.inspectorOpen = enabled
  prefs.inspectorTab = tab
  save()
  applyLayout()
  renderChrome()
  renderSidebar()
  return inspect(path)
}

function trayStatus() {
  const status = s.threads.some(th => th.hasApproval || th.hasUserInput) ? 'attention' :
    s.threads.some(th => th.running) ? 'running' : 'idle'
  if (!s.backendExited && status !== s.tray) native('app:setTrayState', { status })
  s.tray = status
}

function onEvent({ type, payload: p = {}, ts }) {
  if (s.backendExited) return
  if (type === 'connected') {
    snapshot(p)
    renderChrome()
    statusInSettings()
    showActivity()
    return
  }
  const active = p.threadId && s.id === p.threadId
  if (active) ++streamRevision
  const th = s.threads.find(x => x.id === p.threadId)
  if (type.startsWith('message.') || type.startsWith('item.')) {
    if (active) updateMessage(type, p)
    if (type === 'message.delta') return
    if (type === 'message.completed' && th && !active) th.unread = true
  } else if (type === 'thread.updated') {
    upsert(p.thread)
    renderChrome()
    renderToolbar()
  } else if (type === 'thread.deleted') {
    completedTurns.delete(p.threadId)
    s.threads = s.threads.filter(item => item.id !== p.threadId)
    if (active) create(s.cwd, s.archived)
  } else if (type.startsWith('turn.')) {
    const running = type === 'turn.started'
    if (th) th.running = running
    if (!running && p.turnId) completedTurns.set(p.threadId, p.turnId)
    if (!running && th) th.unread = !active && (p.unread ?? true)
    const error = p.status === 'failed' || p.status === 'error' || !!p.error
    playSound(running ? 'start' : error ? 'fail' : 'done', prefs)
    if (active) {
      renderToolbar()
      if (p.error) banner(p.error)
      if (!running) {
        finishTurn(p.status)
        // A detail read also acknowledges completion on older servers.
        if (p.unread !== false) api.thread(p.threadId).catch(handleError)
      }
    }
  } else if (/^(approval|userInput)\./.test(type)) {
    const pending = type.endsWith('requested')
    if (active) updateRequest(type, p)
    if (th) th[type.startsWith('approval.') ? 'hasApproval' : 'hasUserInput'] = pending
    if (pending) {
      playSound('notify', prefs)
      if (!document.hasFocus() || !active) native('app:notify', { title: 'CodexRM', body: t('有任务等待处理', 'Your input is needed'), threadId: p.threadId })
    }
  } else if (type === 'diff.updated') {
    if (prefs.inspectorOpen && prefs.inspectorTab === 'diff' && pathKey(p.cwd) === pathKey(s.cwd)) inspect()
  } else if (type.endsWith('.status')) {
    const key = type.split('.')[0]
    if (['codex', 'relay', 'update'].includes(key)) Object.assign(s[key], p)
    renderChrome()
    statusInSettings()
  }
  if (/^(turn|item|codex|relay|approval|userInput)\./.test(type)) {
    s.activity.unshift({ type, ts: ts || Date.now(), threadId: p.threadId, note: p.item?.command || p.status || p.state || p.turnId })
    s.activity.length = Math.min(s.activity.length, 150)
    showActivity()
  }
  if (!type.startsWith('item.')) renderTree()
  trayStatus()
}
function snapshot(data, includeStatus = true) {
  if (includeStatus) {
    ++snapshotRevision
    for (const name of ['app', 'codex', 'relay', 'update']) {
      if (data[name]) s[name] = data[name]
    }
  }
  if (data.workspaces) s.workspaces = data.workspaces
  if (data.models) s.models = data.models
  if (data.threads) {
    ++listRevision[false]
    replaceThreads(false, data.threads)
  }
}
async function refresh() {
  const revision = snapshotRevision
  const data = await api.bootstrap()
  if (s.backendExited) return
  snapshot(data, revision === snapshotRevision)
  await Promise.all([s.archived && loadThreads(true), s.id && refreshThread(s.id)])
  render()
  statusInSettings()
  trayStatus()
}
function connection(up, again) {
  s.connected = up
  renderChrome()
  showActivity()
  pollRunning(600)
  if (up && (again || current()?.running)) refresh().catch(handleError)
}
const actions = {
  ...setupNavigation({ save, open, create, changePanel, refreshWorkspaces, loadThreads, upsert }),
  ...setupSettings({ save, render, defaults, reloadModels, refresh }),
  ...setupComposer({ upsert, pickWorkspace, render, sent }),
  ...inspectorActions, ...conversationActions,
  new: () => create(),
  palette,
  'close-dialog': el => el.closest('dialog').close(),
  'dismiss-error': () => banner(),
  theme() {
    prefs.theme = dark() ? 'light' : 'dark'
    applyTheme()
    renderChrome()
    save()
  },
  inspector: () => changePanel(!prefs.inspectorOpen),
  tab: (_, key) => changePanel(true, key),
  'toggle-diff': () => changePanel(!(prefs.inspectorOpen && prefs.inspectorTab === 'diff'), 'diff'),
  'show-diff': (_, path) => changePanel(true, 'diff', path),
  async window(_, action) {
    const result = await bridge.invoke('window:' + action, action === 'close' ? { forceQuit: false } : {})
    if (action === 'toggleMaximize') { Object.assign(s.host, result); renderChrome() }
  },
  retry: () => boot(),
}
document.addEventListener('click', async e => {
  const link = e.target.closest('.markdown a')
  if (link) {
    e.preventDefault()
    native('shell:openExternal', { url: link.href })
    return
  }
  const el = e.target.closest('[data-action]')
  if (!el || el.disabled) return
  const { action, value } = el.dataset
  if (!Object.hasOwn(actions, action)) return
  if (el.closest('#palette')) $('#palette').close()
  if (el.closest('#popover')) closeMenu()
  if (el.closest('#sidebar nav')) dismiss()
  const error = document.querySelector('dialog[open] .dialog-error')
  if (error) error.textContent = ''
  el.disabled = true
  try { await actions[action](el, value) }
  catch (error) { handleError(error) }
  finally { el.disabled = false }
})
document.addEventListener('input', e => {
  if (e.target.id !== 'filter') return
  s.filter = e.target.value
  renderTree()
})
$('#conversation').onscroll = () => { $('#jump').hidden = atBottom() || !s.id }

document.addEventListener('keydown', e => {
  if (e.isComposing || e.defaultPrevented || document.querySelector('dialog[open]')) return
  const key = e.key.toLowerCase(), ctrl = e.ctrlKey || e.metaKey
  const typing = e.target.matches?.('input,textarea,select,[contenteditable]')
  if (key === 'escape') {
    if ($('#popover').matches(':popover-open')) return
    if (e.target.id === 'filter') {
      s.filter = e.target.value = ''
      renderTree()
      $('#prompt').focus()
    } else if (document.body.classList.contains('drawer')) dismiss()
    else if (prefs.inspectorOpen) changePanel(false)
    return
  }
  if (e.altKey || (!ctrl && (typing || key !== '/'))) return
  if (key === '/' || key === 'f') {
    showSide()
    save()
    $('#filter').focus()
    $('#filter').select()
  } else if (key === 'k') palette()
  else if (key === 'n' || (key === 'o' && e.shiftKey)) create()
  else if (key === 'b') actions.sidebar()
  else if (key === 'j') actions.inspector()
  else return
  e.preventDefault()
})

function resize(side, value) {
  if (side === 'left') prefs.sidebarWidth = Math.max(200, Math.min(420, value))
  else s.width = Math.max(360, Math.min(560, value))
  applyLayout()
  storage.set('inspectorWidth', s.width)
  save()
}
for (const bar of document.querySelectorAll('.resize')) {
  const side = bar.dataset.resize
  bar.onpointerdown = e => {
    bar.setPointerCapture(e.pointerId)
    document.body.classList.add('resizing')
    bar.onpointermove = e => resize(side, side === 'left' ? e.clientX : innerWidth - e.clientX)
    bar.onlostpointercapture = () => {
      bar.onpointermove = null
      document.body.classList.remove('resizing')
    }
  }
  bar.onkeydown = e => {
    if (!['ArrowLeft', 'ArrowRight'].includes(e.key)) return
    const step = e.key === 'ArrowRight' ? 12 : -12
    resize(side, side === 'left' ? prefs.sidebarWidth + step : s.width - step)
  }
}
function caption(e) {
  return !e.defaultPrevented && e.button === 0 && e.target.closest('[data-webview-drag]') &&
    !e.target.isContentEditable && !e.target.closest('button,a,input,select,textarea,[role=button],[data-no-drag],[data-webview-no-drag]')
}
$('#titlebar').onmousedown = e => {
  if (!caption(e)) return
  e.preventDefault() // Also suppress the bubbling drag listener in older hosts.
  if (e.detail < 2) native('window:startDrag')
}
$('#titlebar').ondblclick = e => { if (caption(e)) native('window:toggleMaximize') }
systemTheme.onchange = () => { s.systemDark = undefined; applyTheme(); renderChrome() }
bridge.onEvent('window:state', payload => { Object.assign(s.host, payload); renderChrome() })
bridge.onEvent('theme:system', ({ dark }) => { s.systemDark = dark; applyTheme(); renderChrome() })
function focusApp({ focused = true, threadId } = {}) {
  s.host.focused = focused
  if (!focused || s.backendExited) return
  if (threadId) open(threadId).catch(handleError)
  else if (!document.querySelector('dialog[open]')) $('#prompt').focus()
}
bridge.onEvent('app:focus', focusApp)
bridge.onEvent('tray:action', ({ action, threadId }) => {
  if (action === 'new-thread') create()
  else if (action === 'show') focusApp({ threadId })
  else settings(({ pairing: 'relay', transfers: 'transfers' })[action] || 'general').catch(handleError)
})
bridge.onEvent('backend:exited', () => {
  s.backendExited = true
  s.loaded = s.connected = false
  unsubscribe?.()
  clearTimeout(pollTimer)
  clearTimeout(saveTimer)
  s.relay.state = 'offline'
  renderChrome()
  renderToolbar()
  showActivity()
  banner()
  document.body.classList.add('ready')
})

async function boot() {
  try {
    await api.auth()
    const [data, host] = await Promise.all([api.bootstrap(), bridge.invoke('window:getState')])
    if (s.backendExited) return
    if (!data.app || !data.codex) throw new Error('Incomplete desktop bootstrap')
    s.host = host || {}
    snapshot(data)
    Object.assign(prefs, data.preferences)
    s.loaded = true
    s.cwd = s.workspaces.find(w => w.exists !== false)?.path || ''
    create()
    native('window:setMinimizeToTray', { enabled: !!prefs.minimizeToTray })
    unsubscribe?.()
    unsubscribe = api.subscribe(onEvent, connection)
    trayStatus()
    if (!s.models.length) reloadModels().catch(handleError)
    loadThreads().catch(handleError)
  } catch (error) {
    if (s.backendExited) return
    s.loaded = false
    render()
    banner(error)
    const retry = document.createElement('button')
    retry.dataset.action = 'retry'
    retry.textContent = t('重新连接', 'Retry')
    $('#banner').append(retry)
  }
  document.body.classList.add('ready')
  setTimeout(() => $('#splash')?.remove(), 350)
  if (!bridge.native || !(window.__CODEXRM_SMOKE_TEST__ || s.smokeTest === true)) return
  // Hidden smoke windows may throttle animation frames, so verify the DOM synchronously.
  const details = {
    bootstrap: s.loaded,
    sidebar: !!$('#sidebar .brand') && !!$('#tree'),
    composer: !!$('#composer textarea') && !!$('#toolbar .send'),
    titlebar: !!$('#titlebar[data-webview-drag] #crumb'),
    jsErrors: window.startupErrors.length,
  }
  const ok = details.bootstrap && details.sidebar && details.composer && details.titlebar && !details.jsErrors
  await bridge.invoke('app:smokeReport', {
    ok, title: document.title, errors: [...window.startupErrors, ...(!s.loaded ? ['Bootstrap failed'] : [])], details,
  }).catch(() => {})
}
boot()
