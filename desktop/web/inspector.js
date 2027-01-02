import { $, t, state as s, prefs, esc, button, ib, icon, base, pathKey, empty, formatTime, stats, handleError } from './ui.js'
import { api } from './api.js'
import { bridge } from './bridge.js'

let version = 0, diff, selected = '', directory, previous = ''
const sizeLabel = size => size >= 1048576 ? (size / 1048576).toFixed(1) + ' MB' :
  size >= 1024 ? (size / 1024).toFixed(1) + ' KB' : Number(size || 0) + ' B'
function patch(text) {
  return `<pre class="patch">${String(text || '').split(/\r?\n/).map(line => {
    const type = line.startsWith('@@') ? 'range' : line.startsWith('+') ? 'added' : line.startsWith('-') ? 'removed' : ''
    return `<span class="${type}">${esc(line)}\n</span>`
  }).join('')}</pre>`
}
function fileKey(path) {
  return pathKey(/^(?:[a-z]:|[\\/])/i.test(path) ? path : s.cwd.replace(/[\\/]+$/, '') + '/' + path)
}
function showDiff() {
  const node = $('#inspection')
  const files = diff.files || []
  const file = selected ? files.find(f => fileKey(f.path) === fileKey(selected)) : files[0]
  if (file) selected = file.path
  node.innerHTML = `<h3>${icon('diff')}${esc(diff.branch || base(s.cwd))}<small>${files.length}</small></h3>` +
    (files.length ? `<div class="file-list scroll">${files.map(f => `<button data-action="diff-file" data-value="${esc(f.path)}" class="${file === f ? 'active' : ''}">
      <small>${esc(f.status)}</small><span title="${esc(f.path)}">${esc(f.path)}</span>${stats(f)}</button>`).join('')}</div>` : '') +
    (file ? `<h4>${esc(file.path)}</h4>${file.patch ? patch(file.patch) : empty(t('没有文本差异', 'No text diff'))}` :
      selected ? empty(t('当前差异中找不到文件 · ', 'File missing from current diff · ') + selected) :
      empty(diff.isGitRepo === false ? t('当前目录不是 Git 仓库', 'Not a Git repository') : t('工作区没有变更', 'No changes')))
}
function entries(data, picker) {
  const action = picker ? 'pick-dir' : 'open-dir'
  const canGoUp = data.canGoUp === true || data.parent || !!data.path
  return `<div class="dir-head">${canGoUp && (picker || pathKey(data.path) !== pathKey(s.cwd)) ? ib(action, 'up', t('上级目录', 'Parent'), data.parent ?? '') : icon('folder')}
    <span title="${esc(data.path)}">${esc(data.path)}</span>
    ${bridge.native && !picker ? ib('reveal', 'arrow', t('在资源管理器中显示', 'Show in Explorer'), data.path) : ''}</div>
    ${(data.entries || []).filter(f => !picker || f.isDir).map((f, i) => f.isDir ?
      button(action, 'folder', f.name, f.path, 'entry', f.path) :
      `<details class="entry"><summary>${icon('file')}${esc(f.name)}<small>${sizeLabel(f.size)}</small></summary>
        <div>${esc(f.path)}<br>${formatTime(f.modTime, true)} ${bridge.native ? ib('reveal', 'arrow', t('显示文件', 'Show file'), f.path) : ''}</div></details>`
    ).join('') || empty(t('空目录', 'Empty directory'))}`
}
export function showActivity() {
  if (!prefs.inspectorOpen || prefs.inspectorTab !== 'activity') return
  const list = s.activity.filter(e => !e.threadId || e.threadId === s.id)
  const items = s.messages.flatMap(m => m.items || []).filter(it => it.command)
  $('#inspection').innerHTML = `<h3>${icon('pulse')}${t('运行诊断', 'Diagnostics')}</h3>
    <div class="diagnostic">Codex ${esc(s.codex.version)} · ${esc(s.codex.status)}<br>
      WebSocket · ${s.backendExited ? t('后端已退出', 'Backend exited') : s.connected ? t('已连接', 'Connected') : t('重连中', 'Reconnecting')}<br>${esc(s.codex.path || s.codex.error)}</div>
    <h3>${t('回合时间线', 'Turn timeline')}</h3>
    ${list.map(e => `<div class="event"><time>${formatTime(e.ts)}</time><div>${esc(e.type)} <small>${esc(e.note)}</small></div></div>`).join('') || empty(t('暂无活动', 'No activity'))}
    <h3>${t('执行记录', 'Commands')}</h3>${items.map(i => `<pre>${esc(i.command)}</pre>`).join('') || empty(t('暂无命令', 'No commands'))}`
}

export async function inspect(path) {
  const run = ++version, tab = prefs.inspectorTab
  $('#inspector').hidden = !prefs.inspectorOpen
  if (!prefs.inspectorOpen) return
  $('#tabs').innerHTML = [['diff', 'Diff'], ['files', t('文件', 'Files')], ['activity', t('活动', 'Activity')]]
    .map(([key, label]) => button('tab', '', label, key, tab === key ? 'active' : '')).join('') +
    ib('refresh', 'refresh', t('刷新', 'Refresh')) + ib('inspector', 'x', t('关闭', 'Close'))
  const node = $('#inspection')
  if (pathKey(previous) !== pathKey(s.cwd)) {
    directory = s.cwd
    previous = s.cwd
    selected = ''
    diff = null
  }
  if (tab === 'activity') return showActivity()
  if (!s.cwd) { node.innerHTML = empty(t('请先打开工作区', 'Open a workspace first')); return }
  const top = node.scrollTop
  if (!diff || tab === 'files') node.innerHTML = '<i class="spinner"></i>'
  try {
    const data = tab === 'diff' ? await api.diff(s.cwd) : await api.listFiles(path ?? directory)
    if (version !== run) return
    if (tab === 'diff') {
      diff = data
      selected = path ?? selected
      showDiff()
    } else {
      directory = data.path
      node.innerHTML = entries(data, false)
    }
    node.scrollTop = path ? 0 : top
  } catch (error) {
    if (version === run) node.innerHTML = empty(error.message)
  }
}

let pickVersion = 0
async function browse(path) {
  const run = ++pickVersion
  const dialog = $('#picker')
  const data = await api.listFiles(path)
  if (run !== pickVersion || !dialog.open) return
  dialog.querySelector('.scroll').innerHTML = entries(data, true)
  dialog.querySelector('input').value = data.path || ''
}

export async function pickFolder() {
  const title = t('打开工作区', 'Open workspace')
  if (bridge.native) return (await bridge.invoke('dialog:pickFolder', { title, defaultPath: s.cwd })).path
  const dialog = $('#picker')
  dialog.innerHTML = `<form method="dialog"><h2>${title}</h2><input required placeholder="${t('文件夹路径', 'Folder path')}">
    <div class="scroll"></div><div class="dialog-error"></div><div class="end">
    ${button('close-dialog', '', t('取消', 'Cancel'))}<button value="open" class="primary">${title}</button></div></form>`
  dialog.returnValue = ''
  dialog.showModal()
  browse(s.cwd).catch(handleError)
  await new Promise(resolve => dialog.addEventListener('close', resolve, { once: true }))
  return dialog.returnValue === 'open' ? dialog.querySelector('input').value.trim() : null
}

export const inspectorActions = {
  'diff-file': (_, path) => { selected = path; showDiff() },
  'pick-dir': (_, path) => browse(path),
  'open-dir': (_, path) => inspect(path),
  reveal: (_, path) => bridge.invoke('shell:revealPath', { path }),
  refresh: () => inspect(),
}
