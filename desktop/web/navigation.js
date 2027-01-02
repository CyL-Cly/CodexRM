import { $, state as s, prefs, esc, button, ib, icon, t, workspaceName, pathKey, threadName, current, empty, menu, formatTime, confirmAction, handleError } from './ui.js'
import { emblem } from './icons.js'
import { bridge } from './bridge.js'
import { api } from './api.js'
import { pickFolder } from './inspector.js'

const folded = new Set()
const narrow = matchMedia('(max-width: 820px)')
const overlay = matchMedia('(max-width: 1120px)')
const body = document.body
let lastTitle
const status = (connected, error) => `<i class="dot ${connected ? 'online' : error ? 'error' : ''}"></i>`
export const dark = () => document.documentElement.dataset.theme === 'dark'
export function applyLayout() {
  body.classList.toggle('collapsed', prefs.sidebarCollapsed)
  body.classList.toggle('with-panel', prefs.inspectorOpen)
  body.style.setProperty('--left', Math.max(200, Math.min(420, prefs.sidebarWidth)) + 'px')
  body.style.setProperty('--right', Math.max(360, Math.min(560, s.width)) + 'px')
}
export function dismiss() { body.classList.remove('drawer') }
export function showSide() {
  if (narrow.matches) {
    if (prefs.inspectorOpen) $('#tabs [data-action="inspector"]')?.click()
    body.classList.add('drawer')
  } else prefs.sidebarCollapsed = false
  applyLayout()
}
export function renderChrome() {
  const { codex, relay, host } = s
  const local = s.connected && (codex.found || s.app.mock) && !codex.error && !['offline', 'error', 'stopped'].includes(codex.status)
  const remote = ['connected', 'online', 'ready'].includes(relay.state)
  const title = workspaceName(s.cwd)
  const windowTitle = (s.id ? threadName(current()) + ' · ' : '') + 'CodexRM Desktop'
  if (lastTitle !== windowTitle) {
    lastTitle = windowTitle
    bridge.invoke('window:setTitle', { title: windowTitle }).catch(handleError)
  }
  $('#titlebar').innerHTML = `${ib('sidebar', 'side', t('切换侧栏', 'Toggle sidebar') + '  Ctrl+B')}
    <div id="crumb">${icon('folder', 15)}<span>${esc(title)}</span>${icon('next', 12)}<b>${esc(threadName(current()))}</b></div>
    <div class="drag-space"></div>
    <button class="chip" data-action="settings" data-value="runtime" title="${esc(codex.error || codex.status)}">${status(local, codex.error)}Local Codex</button>
    <button class="chip" data-action="settings" data-value="relay" title="${esc(relay.state)}">${status(remote, relay.error)}Remote Relay</button>
    ${ib('inspector', 'panel', t('检查器', 'Inspector') + '  Ctrl+J', '', prefs.inspectorOpen ? 'active' : '')}
    ${ib('theme', dark() ? 'sun' : 'moon', t('切换主题', 'Toggle theme'))}
    ${bridge.native ? `<div id="captions">${ib('window', 'minus', t('最小化', 'Minimize'), 'minimize')}
      ${ib('window', host.maximized ? 'restore' : 'max', host.maximized ? t('还原', 'Restore') : t('最大化', 'Maximize'), 'toggleMaximize')}
      ${ib('window', 'x', t('关闭', 'Close'), 'close')}</div>` : ''}`
  $('#hub').innerHTML = `<button data-action="settings" data-value="relay">
    <span class="hub-icon">${icon('hub', 20)}</span><span><b>CodexRM Hub</b>
    <small>${status(local, codex.error)}Local Codex · ${local ? t('在线', 'Online') : s.loaded && !s.connected ? t('重连中', 'Reconnecting') : t('离线', 'Offline')}</small></span>${icon('next', 14)}</button>`
}

export function renderSidebar() {
  const home = !prefs.inspectorOpen
  $('#sidebar-top').innerHTML = `<div class="brand">${emblem(29)}<strong>CodexRM</strong><small>Desktop</small></div>
    <button class="primary new" data-action="new" title="Ctrl+N / Ctrl+Shift+O">${icon('plus', 18)}${t('新建对话', 'New thread')}<kbd>Ctrl N</kbd></button>
    <label class="search">${icon('search')}<input id="filter" type="search" value="${esc(s.filter)}" placeholder="${t('搜索对话', 'Search threads')}"><kbd>/</kbd></label>
    <nav>${button('home', 'home', t('工作台', 'Workspace'), '', home ? 'active' : '')}
    ${button('show-diff', 'diff', t('变更 Diff', 'Diff'), '', !home && prefs.inspectorTab === 'diff' ? 'active' : '')}
    ${button('settings', 'phone', t('手机配对', 'Pair phone'), 'relay')}
    ${button('settings', 'transfer', t('文件传输', 'Transfers'), 'transfers')}
    ${button('settings', 'settings', t('设置', 'Settings'), 'general')}</nav>
    <div class="section-head">
    ${button('fold-all', s.fold ? 'next' : 'down', s.archived ? t('已归档', 'Archived') : t('工作区', 'Workspaces'))}
    ${ib('archives', 'archive', t('切换归档', 'Toggle archive'), '', s.archived ? 'active' : '')}
    ${ib('add-workspace', 'plus', t('打开工作区', 'Open workspace'))}</div>`
  renderTree()
}
function threadRow(th) {
  const flag = th.hasApproval || th.hasUserInput ? '<i class="dot attention"></i>' :
    th.running ? '<i class="spinner"></i>' : th.unread ? '<i class="dot unread"></i>' : ''
  return `<div class="tree-row thread ${s.id === th.id ? 'active' : ''}">
    <button data-action="thread" data-value="${esc(th.id)}" title="${esc(threadName(th))}">
    ${flag}${th.pinned ? icon('pin', 13) : ''}<span>${esc(threadName(th))}</span><time>${formatTime(th.updatedAt)}</time></button>
    ${ib('thread-menu', 'more', t('对话操作', 'Thread actions'), th.id)}</div>`
}
export function renderTree() {
  const query = s.filter.trim().toLowerCase()
  const groups = new Map(s.workspaces.map(w => [pathKey(w.path), { ...w, threads: [] }]))
  for (const th of s.threads) {
    if (!!th.archived !== s.archived) continue
    const key = pathKey(th.cwd)
    if (!groups.has(key)) groups.set(key, { path: th.cwd, threads: [] })
    groups.get(key).threads.push(th)
  }
  const ordered = (a, b) => Number(!!b.pinned) - Number(!!a.pinned)
  $('#tree').hidden = s.fold
  $('#tree').innerHTML = [...groups.values()].sort(ordered).map(w => {
    const match = (w.path + ' ' + (w.name || '')).toLowerCase().includes(query)
    const threads = w.threads.filter(th => match || (threadName(th) + ' ' + th.preview).toLowerCase().includes(query))
    if ((!match || s.archived) && !threads.length) return ''
    const closed = folded.has(pathKey(w.path)) && !query
    return `<div class="tree-row folder"><button data-action="fold" data-value="${esc(w.path)}" aria-expanded="${!closed}" title="${esc(w.path)}">
      ${icon(closed ? 'next' : 'down', 13)}${icon('folder', 16)}<span>${esc(workspaceName(w.path))}</span>${w.pinned ? icon('pin', 13) : ''}</button>
      ${ib('workspace-menu', 'more', t('工作区操作', 'Workspace actions'), w.path)}</div>
      ${closed ? '' : threads.sort(ordered).map(threadRow).join('') ||
      button('workspace', 'plus', t('在此新建对话', 'Start a thread'), w.path, 'first-thread')}`
  }).join('') || empty(query || s.archived ? t('没有匹配的对话', 'No matches') : t('打开文件夹开始工作', 'Open a folder to begin'))
}
const starters = () => [
  ['book', t('了解项目', 'Explore project'), t('梳理架构与运行方式', 'Map structure and setup'), t('请浏览当前项目，说明核心架构、主要入口和本地运行方式。', 'Explore this project. Explain its architecture, entry points and local setup.')],
  ['diff', t('审查变更', 'Review changes'), t('检查未提交的代码', 'Check uncommitted code'), t('请审查未提交的代码变更，按严重程度列出问题和建议。', 'Review the uncommitted changes and prioritize findings by severity.')],
  ['bug', t('排查问题', 'Debug an issue'), t('定位原因并给出修复建议', 'Trace causes and suggest fixes'), t('请帮我定位以下问题，先分析原因，再给出修复建议。\n', 'Investigate this issue and suggest a fix.\n')],
  ['code', t('补充测试', 'Add tests'), t('覆盖边界与异常场景', 'Cover edge and error cases'), t('请检查现有测试，为关键路径补充边界条件和异常场景测试。', 'Inspect existing tests and cover missing edge cases and errors on critical paths.')],
]
export function renderHero() {
  if (s.id) { $('#hero').hidden = true; return }
  const recent = s.workspaces.filter(w => pathKey(w.path) !== pathKey(s.cwd)).slice(0, 3)
  $('#hero').hidden = false
  $('#hero').innerHTML = `<div class="welcome"><div class="hero-mark">${emblem(62)}</div>
    <h1>${t('今天想一起做点什么？', 'What should we build today?')}</h1>
    <button class="choose" data-action="workspaces" title="${esc(s.cwd)}">${icon('folder', 18)}<span>${esc(workspaceName(s.cwd))}</span>${icon('down', 14)}</button>
    <div class="starters">${starters().map(([glyph, title, note], i) => `<button data-action="start" data-value="${i}">
      <span class="tile">${icon(glyph, 19)}</span><span><b>${title}</b><small>${note}</small></span>${icon('arrow', 15)}</button>`).join('')}</div>
    ${recent.length ? `<div class="recent">${icon('history', 15)}${t('最近', 'Recent')}
      ${recent.map(w => button('workspace', '', workspaceName(w.path), w.path, '', w.path)).join('')}</div>` : ''}</div>`
}

function fuzzy(label, query) {
  const text = label.toLowerCase()
  let i = 0, score = 0
  for (const char of query.toLowerCase().replace(/\s/g, '')) {
    const next = text.indexOf(char, i)
    if (next < 0) return Infinity
    score += next - i
    i = next + 1
  }
  return score
}
export function palette() {
  const dialog = $('#palette')
  const actions = [
    ['new', 'plus', t('新建对话', 'New thread'), '', 'Ctrl N'],
    ['theme', 'moon', t('切换主题', 'Toggle theme')], ['sidebar', 'side', t('切换侧栏', 'Toggle sidebar'), '', 'Ctrl B'],
    ['toggle-diff', 'diff', t('切换 Diff 面板', 'Toggle Diff')], ['settings', 'phone', t('手机配对', 'Pair phone'), 'relay'],
    ['settings', 'transfer', t('文件传输', 'Transfers'), 'transfers'], ['settings', 'settings', t('打开设置', 'Settings'), 'general'],
    ['restart', 'refresh', t('重启 Codex', 'Restart Codex')], ['add-workspace', 'folder', t('打开文件夹', 'Open folder')],
    ...s.workspaces.map(w => ['workspace', 'folder', workspaceName(w.path), w.path, w.path]),
    ...s.threads.map(th => ['thread', 'chat', threadName(th), th.id, workspaceName(th.cwd)]),
  ]
  dialog.innerHTML = `<label>${icon('search', 20)}<input autofocus placeholder="${t('输入命令，搜索对话或工作区…', 'Find commands, threads or workspaces…')}"><kbd>Esc</kbd></label><div class="scroll"></div>`
  const input = dialog.querySelector('input'), results = dialog.querySelector('.scroll')
  input.oninput = () => {
    const matches = actions.map(item => [fuzzy(item[2] + ' ' + (item[4] || ''), input.value), item])
      .filter(([n]) => isFinite(n)).sort((a, b) => a[0] - b[0]).slice(0, 60)
    results.innerHTML = matches.map(([, [key, glyph, label, value, note]], i) =>
      `<button class="${i ? '' : 'active'}" data-action="${key}" data-value="${esc(value)}">${icon(glyph)}<span>${esc(label)}</span><small>${esc(note)}</small></button>`
    ).join('') || empty(t('没有匹配结果', 'No matches'))
    results.scrollTop = 0
  }
  input.onkeydown = e => {
    const active = dialog.querySelector('.active')
    if (!active || e.isComposing) return
    if (e.key === 'Enter') { e.preventDefault(); active.click() }
    if (!['ArrowDown', 'ArrowUp'].includes(e.key)) return
    e.preventDefault()
    const next = e.key === 'ArrowDown' ? active.nextElementSibling || results.firstElementChild :
      active.previousElementSibling || results.lastElementChild
    active.classList.remove('active')
    next.classList.add('active')
    next.scrollIntoView({ block: 'nearest' })
  }
  input.oninput()
  dialog.showModal()
  input.focus()
}

export function setupNavigation({ save, open, create, changePanel, refreshWorkspaces, loadThreads, upsert }) {
  function edit(id, update) {
    return api.editThread(id, update).then(data => {
      upsert(data.thread)
      renderTree()
      renderChrome()
    })
  }
  return {
    sidebar() {
      if (narrow.matches) {
        if (body.classList.contains('drawer')) dismiss()
        else showSide()
      } else {
        prefs.sidebarCollapsed = !prefs.sidebarCollapsed
        save()
        applyLayout()
      }
    },
    dismiss() { dismiss(); if (overlay.matches && prefs.inspectorOpen) changePanel(false) },
    home() { dismiss(); changePanel(false); $('#prompt').focus() },
    'fold-all'() { s.fold = !s.fold; renderSidebar() },
    fold(_, path) {
      const key = pathKey(path)
      if (folded.has(key)) folded.delete(key)
      else folded.add(key)
      renderTree()
    },
    async archives() {
      s.archived = !s.archived
      renderSidebar()
      await loadThreads(s.archived)
    },
    async 'add-workspace'() {
      const path = await pickFolder()
      if (path) await this.workspace(null, path)
    },
    async workspace(_, path) {
      await api.openWorkspace(path)
      folded.delete(pathKey(path))
      s.archived = false
      create(path)
      await refreshWorkspaces()
    },
    workspaces(el) {
      if (!s.workspaces.length) return this['add-workspace']()
      menu(el, s.workspaces.map(w => button('workspace', 'folder', workspaceName(w.path), w.path, pathKey(s.cwd) === pathKey(w.path) ? 'active' : '', w.path)).join('') +
        button('add-workspace', 'plus', t('打开文件夹', 'Open folder')))
    },
    'workspace-menu'(el, path) {
      const w = s.workspaces.find(x => pathKey(x.path) === pathKey(path))
      menu(el, button('workspace', 'plus', t('新建对话', 'New thread'), path) +
        button('pin-folder', 'pin', w?.pinned ? t('取消置顶', 'Unpin') : t('置顶工作区', 'Pin workspace'), path) +
        (w ? button('remove-folder', 'minus', t('从最近列表移除', 'Remove from recent'), path) : ''))
    },
    async 'pin-folder'(_, path) {
      await api.openWorkspace(path, !s.workspaces.find(w => pathKey(w.path) === pathKey(path))?.pinned)
      await refreshWorkspaces()
    },
    async 'remove-folder'(_, path) {
      await api.removeWorkspace(path)
      await refreshWorkspaces()
    },
    thread: (_, id) => open(id),
    'thread-menu'(el, id) {
      const th = s.threads.find(x => x.id === id)
      menu(el, button('pin', 'pin', th.pinned ? t('取消置顶', 'Unpin') : t('置顶', 'Pin'), id) +
        button('rename', 'edit', t('重命名', 'Rename'), id) +
        button('archive', 'archive', th.archived ? t('取消归档', 'Unarchive') : t('归档', 'Archive'), id) +
        button('delete', 'trash', t('删除', 'Delete'), id, 'bad'))
    },
    pin: (_, id) => edit(id, { pinned: !s.threads.find(x => x.id === id).pinned }),
    rename(_, id) {
      const el = [...$('#tree').querySelectorAll('[data-action="thread"]')].find(b => b.dataset.value === id)
      const input = document.createElement('input')
      input.value = threadName(s.threads.find(x => x.id === id))
      el.parentElement.replaceChildren(input)
      input.focus()
      input.select()
      input.onblur = renderTree
      input.onkeydown = event => {
        if (event.isComposing) return
        if (event.key === 'Escape') input.blur()
        if (event.key === 'Enter' && input.value.trim()) {
          const value = input.value.trim()
          input.blur()
          edit(id, { title: value }).catch(handleError)
        }
      }
    },
    async archive(_, id) {
      const th = s.threads.find(x => x.id === id)
      const archived = !th.archived
      await api.archive(id, archived)
      upsert({ id, archived })
      if (s.id === id) create(s.cwd, s.archived)
      renderTree()
    },
    async delete(_, id) {
      if (!await confirmAction(t('永久删除此对话？', 'Permanently delete this thread?'), t('删除', 'Delete'), true)) return
      await api.deleteThread(id)
      s.threads = s.threads.filter(x => x.id !== id)
      if (s.id === id) create(s.cwd, s.archived)
      renderTree()
    },
    start(_, i) {
      const input = $('#prompt')
      input.value = starters()[i][3]
      input.dispatchEvent(new Event('input'))
      input.focus()
    },
  }
}
