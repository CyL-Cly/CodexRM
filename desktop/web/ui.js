import { escapeHTML as esc } from './markdown.js'
import { icon } from './icons.js'

export { esc, icon }
export const $ = selector => document.querySelector(selector)
export const state = {
  preferences: {
    theme: 'system', language: 'zh-CN', soundsEnabled: true, soundVolume: .5, fontScale: 1,
    sidebarWidth: 260, sidebarCollapsed: false, inspectorOpen: false, inspectorTab: 'diff',
    minimizeToTray: true, defaultModel: '', defaultEffort: '', defaultSandbox: 'workspace-write',
  },
  app: {}, codex: {}, relay: {}, update: {}, host: {}, workspaces: [], threads: [], models: [],
  loaded: false, connected: false, backendExited: false, filter: '', archived: false, cwd: '', id: '', model: '', effort: '',
  sandbox: '', messages: [], approvals: [], inputs: [], activity: [], files: [], sending: false,
}
export const prefs = state.preferences
export const t = (zh, en) => prefs.language === 'en-US' ? en : zh
export const base = path => path?.split(/[\\/]/).filter(Boolean).pop() || path
export function pathKey(path = '') {
  if (!/^(?:[a-z]:[\\/]|[\\/]{2})/i.test(path)) return path
  return path.replaceAll('\\', '/').replace(/\/+$/, '').toLowerCase()
}
export const workspaceName = path => state.workspaces.find(w => pathKey(w.path) === pathKey(path))?.name || base(path) || t('选择工作区', 'Select workspace')
export const current = () => state.threads.find(thread => thread.id === state.id)
export const threadName = thread => thread?.title || thread?.preview?.slice(0, 48) || t('新对话', 'New thread')
export const modelName = m => m?.label || m?.id || t('默认模型', 'Default model')
export const model = () => state.models.find(m => m.id === state.model)
export const modeLabels = () => ({
  'read-only': t('只读', 'Read only'), 'workspace-write': t('工作区写入', 'Workspace write'),
  'danger-full-access': t('完全访问', 'Full access'),
})
export function efforts(m) {
  const options = m?.efforts?.length ? m.efforts : ['low', 'medium', 'high']
  return options.map(e => typeof e === 'string' ? e : e.effort || e.id || e.value).filter(Boolean)
}
export function effortLabel(value) {
  return ({ minimal: t('最低', 'Minimal'), low: t('低', 'Low'), medium: t('中', 'Medium'),
    high: t('高', 'High'), xhigh: t('极高', 'Extra high') })[value] || value || t('推理', 'Reasoning')
}
export const button = (action, name, label, value = '', cls = '', title = label) =>
  `<button type="button" class="${cls}" data-action="${action}" data-value="${esc(value)}" title="${esc(title)}" aria-label="${esc(title)}">${name ? icon(name) : ''}${label ? `<span>${esc(label)}</span>` : ''}</button>`
export const ib = (action, name, title, value = '', cls = '') => button(action, name, '', value, 'icon ' + cls, title)
export const empty = label => `<div class="empty">${esc(label)}</div>`
export const stats = f => `<span class="stats"><b>+${Number(f.additions || 0)}</b> <b>−${Number(f.deletions || 0)}</b></span>`
export function formatTime(value, full = false) {
  if (!value) return ''
  const d = new Date(typeof value === 'number' && value < 1e11 ? value * 1000 : value)
  if (isNaN(d)) return ''
  return d.toLocaleString(prefs.language, {
    ...(full || d.toDateString() !== new Date().toDateString() ? { month: 'short', day: 'numeric' } : {}),
    hour: '2-digit', minute: '2-digit', hour12: false,
  })
}
const session = new Map()
export const storage = {
  get(key) {
    if (session.has(key)) return session.get(key)
    try { return localStorage.getItem('crm.' + key) || '' } catch { return '' }
  },
  set(key, value) {
    try {
      if (value) localStorage.setItem('crm.' + key, value)
      else localStorage.removeItem('crm.' + key)
      session.delete(key)
    } catch { session.set(key, String(value || '')) }
  },
}

export function toast(message) {
  const node = document.createElement('div')
  node.className = 'toast'
  node.textContent = message
  const modal = document.querySelector('dialog[open]')
  ;(modal || $('#toasts')).append(node)
  setTimeout(() => node.remove(), 3200)
}
export function banner(error) {
  const node = $('#banner')
  if (state.backendExited) {
    node.hidden = false
    node.textContent = t('桌面后端已退出。请重新加载窗口，或完全退出后重新启动应用。', 'Desktop backend exited. Reload the window or quit and reopen the app.')
    return
  }
  node.hidden = !error
  if (error) node.innerHTML = `<span>${esc(error.message || error)}</span>${ib('dismiss-error', 'x', t('关闭', 'Close'))}`
}
export function handleError(error) {
  if (state.backendExited) return
  const container = document.querySelector('dialog[open] .dialog-error')
  if (container) container.textContent = error.message
  else if (document.querySelector('dialog[open]')) toast(error.message)
  else banner(error)
}
export function confirmAction(message, label, danger = false) {
  const dialog = $('#confirm')
  dialog.innerHTML = `<form method="dialog"><h2>${esc(message)}</h2><div class="end">
    <button value="cancel" autofocus>${t('取消', 'Cancel')}</button>
    <button class="${danger ? 'danger' : 'primary'}" value="ok">${esc(label)}</button></div></form>`
  dialog.returnValue = ''
  dialog.showModal()
  return new Promise(resolve => dialog.addEventListener('close', () => resolve(dialog.returnValue === 'ok'), { once: true }))
}
export function closeMenu() { $('#popover').hidePopover() }

export function menu(anchor, html, searchable = false) {
  const pop = $('#popover')
  pop.innerHTML = (searchable ? `<input type="search" placeholder="${t('搜索模型', 'Search models')}">` : '') +
    `<div class="menu-items scroll">${html}</div>`
  const rect = anchor.getBoundingClientRect()
  pop.showPopover()
  pop.style.left = Math.max(8, Math.min(rect.left, innerWidth - pop.offsetWidth - 8)) + 'px'
  pop.style.top = Math.max(8, rect.bottom + 6 + pop.offsetHeight <= innerHeight ?
    rect.bottom + 6 : rect.top - pop.offsetHeight - 6) + 'px'
  if (searchable) {
    const input = pop.querySelector('input')
    input.oninput = () => {
      for (const item of pop.querySelectorAll('button')) {
        item.hidden = !(item.textContent + ' ' + item.dataset.value).toLowerCase().includes(input.value.trim().toLowerCase())
      }
      for (const group of pop.querySelectorAll('section')) group.hidden = !group.querySelector('button:not([hidden])')
    }
    input.focus()
  } else pop.querySelector('button')?.focus({ preventScroll: true })
  pop.onkeydown = event => {
    const items = [...pop.querySelectorAll('button:not([hidden])')]
    const index = items.indexOf(document.activeElement)
    if (event.key === 'Enter' && index === -1) items[0]?.click()
    if (['ArrowDown', 'ArrowUp'].includes(event.key)) {
      event.preventDefault()
      items[(index + (event.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length]?.focus()
    }
  }
}
