import { $, state as s, t, prefs, button, ib, icon, esc, empty, confirmAction, toast, formatTime,
  efforts, effortLabel, modeLabels, modelName, handleError } from './ui.js'
import { api } from './api.js'
import { bridge } from './bridge.js'
import { playSound } from './sound.js'

let page = 'general', revision = 0, updatePending = ''
const sections = () => [
  ['general', 'settings', t('通用', 'General')],
  ['runtime', 'terminal', t('Codex 运行时', 'Codex runtime')],
  ['providers', 'cube', t('模型供应商', 'Providers')],
  ['relay', 'phone', t('远程中继与配对', 'Relay & pairing')],
  ['transfers', 'transfer', t('文件传输助手', 'Transfers')],
  ['about', 'info', t('更新与关于', 'Updates & about')],
]
const row = (label, content) => `<div class="setting"><span>${esc(label)}</span><div>${content}</div></div>`
const check = key => `<input aria-label="${key}" type="checkbox" role="switch" data-pref="${key}" ${prefs[key] ? 'checked' : ''}>`
const select = (key, list) => `<select aria-label="${key}" data-pref="${key}">${list.map(([id, label]) =>
  `<option value="${esc(id)}" ${id === prefs[key] ? 'selected' : ''}>${esc(label)}</option>`).join('')}</select>`
const action = (name, label, value, cls = '') => button(name, '', label, value, 'control ' + cls)
function general() {
  return row(t('外观', 'Appearance'), select('theme', [['system', t('跟随系统', 'System')], ['light', t('浅色', 'Light')], ['dark', t('深色', 'Dark')]])) +
    row(t('语言', 'Language'), select('language', [['zh-CN', '简体中文'], ['en-US', 'English (US)']])) +
    row(t('字体缩放', 'Text size'), select('fontScale', [.9, 1, 1.1, 1.2, 1.3].map(v => [v, Math.round(v * 100) + '%']))) +
    row(t('关闭时最小化到托盘', 'Minimize to tray on close'), check('minimizeToTray')) +
    row(t('通知音效', 'Notification sounds'), check('soundsEnabled')) +
    row(t('音量', 'Volume'), `<input type="range" aria-label="${t('音量', 'Volume')}" min="0" max="1" step=".01" data-pref="soundVolume" value="${Number(prefs.soundVolume)}">${action('test-sound', t('试听', 'Test'))}`)
}

function runtime() {
  const m = s.models.find(m => m.id === prefs.defaultModel)
  return row('Codex CLI', esc(s.codex.path || '—')) +
    row(t('版本', 'Version'), esc(s.codex.version || '—')) +
    row(t('运行状态', 'Status'), esc(s.codex.status || '—') + action('restart', t('重启 Codex', 'Restart Codex'))) +
    (s.codex.error ? `<p class="bad">${esc(s.codex.error)}</p>` : '') +
    row(t('默认模型', 'Default model'), select('defaultModel', [['', t('自动', 'Auto')], ...s.models.map(m => [m.id, modelName(m)])])) +
    row(t('推理强度', 'Reasoning'), select('defaultEffort', [['', t('自动', 'Auto')], ...efforts(m).map(v => [v, effortLabel(v)])])) +
    row(t('默认沙箱', 'Sandbox'), select('defaultSandbox', Object.entries(modeLabels())))
}

function warnings(entry) {
  return [entry.warning, entry.warnings].flat().filter(Boolean)
    .map(w => `<p class="notice">${esc(w.message || w)}</p>`).join('')
}
export function providerCatalog(result) {
  const list = result.providers || result.items || (Array.isArray(result) ? result : [])
  const commands = (actions, id = '') => (actions || []).map(a => {
    const key = a.action || a.id || a
    return action('provider', a.label || a.name || key, JSON.stringify([key, id]))
  }).join('')
  return warnings(result) + (list.map(p => {
    const models = (p.models || []).map(m => typeof m === 'string' ? m :
      m.displayName || m.label || m.name || m.model || m.id).filter(Boolean)
    return row(p.label || p.name || p.id || p, esc(p.source || p.status || p.type) + commands(p.actions, p.id)) +
      `<div class="provider-models">${models.map(m => `<span>${esc(m)}</span>`).join('') ||
        `<small>${t('暂无可用模型', 'No available models')}</small>`}</div>` + warnings(p)
  }).join('') || empty(t('尚未配置供应商，或当前后端不支持供应商管理', 'Providers are unconfigured or unsupported by this backend'))) +
    `<div class="end">${commands(result.actions)}${action('provider', t('刷新模型', 'Refresh models'), JSON.stringify(['refresh', '']))}</div>`
}
async function providers() {
  return providerCatalog(await api.providers())
}

export function deviceRows(result) {
  const devices = result.devices || (Array.isArray(result) ? result : [])
  return devices.map(d => {
    const id = String(d.clientId || d.id || d.deviceId || '')
    return row(d.clientName || d.name || d.deviceName || t('未命名设备', 'Unnamed device'),
      id.trim() ? action('revoke', t('撤销', 'Revoke'), id, 'bad') : esc(t('缺少设备 ID', 'Missing device ID')))
  }).join('') || empty(t('暂无设备', 'No devices'))
}
async function refreshDevices() {
  const target = $('#devices')
  if (!target) return
  const { state, lastConnectedAt, devicesCount } = s.relay
  const revision = JSON.stringify([state, lastConnectedAt, devicesCount])
  if (target.dataset.revision === revision) return
  target.dataset.revision = revision
  if (state !== 'connected') {
    target.innerHTML = empty(t('中继连接后显示设备', 'Devices will appear when connected'))
    return
  }
  target.innerHTML = '<i class="spinner"></i>'
  try {
    const result = await api.devices()
    if (target.isConnected && target.dataset.revision === revision) target.innerHTML = deviceRows(result)
  } catch (error) {
    if (target.isConnected && target.dataset.revision === revision) target.innerHTML = empty(error.message)
  }
}
async function relay() {
  const previous = s.relay.state
  const status = await api.relayStatus()
  if (s.relay.state === previous) Object.assign(s.relay, status.relay || status)
  const { server, state, allowFileManagement } = s.relay
  return `<form id="relay-form" autocomplete="off"><label>${t('服务器地址', 'Server URL')}
    <input type="url" required name="server" placeholder="https://" value="${esc(server)}"></label>
    <label>${t('注册密钥', 'Enrollment key')}<input type="password" name="enrollmentKey" autocomplete="new-password"
      placeholder="${t('更换服务器时请重新填写', 'Re-enter when changing servers')}"></label>
    ${row(t('允许远程文件管理', 'Allow remote file management'), `<input type="checkbox" role="switch" name="files" ${allowFileManagement ? 'checked' : ''}>`)}
    <div class="end"><small id="relay-state">${esc(state)}</small><button class="primary">${t('保存并连接', 'Save & connect')}</button></div></form>
    ${row(t('手机配对', 'Pair a phone'), action('pair', t('生成配对二维码', 'Generate QR code')))}
    <div id="qr"></div><h3>${t('已授权设备', 'Authorized devices')}</h3>
    <div id="devices"></div>`
}
export function transferRows(result) {
  const buckets = { outbox: [...(result.outbox || result.pending || [])], inbox: [...(result.inbox || result.received || [])] }
  if (!buckets.inbox.length && !buckets.outbox.length) {
    for (const f of result.transfers || result.items || (Array.isArray(result) ? result : [])) {
      const received = f.bucket === 'inbox' || (f.bucket !== 'outbox' &&
        (f.sender || f.path || f.localPath || ['done', 'received', 'completed'].includes(f.status)))
      buckets[received ? 'inbox' : 'outbox'].push(f)
    }
  }
  return Object.entries(buckets).map(([bucket, files]) => {
    if (!files.length) return ''
    const received = bucket === 'inbox'
    return `<h3>${received ? t('已接收', 'Received') : t('发件箱', 'Outgoing')}</h3>` + files.map(f => {
      const id = f.id || f.transferId
      const cancel = !received || ['pending', 'receiving'].includes(f.status)
      const details = [received ? f.sender : f.recipient, f.status, f.size != null && Number(f.size).toLocaleString(prefs.language) + ' B',
        formatTime(f.created || f.createdAt, true)].filter(Boolean)
      // Native outbox entries identify the recipient's queue separately from direction.
      const payload = JSON.stringify([cancel ? 'cancel' : 'open', id, /^[a-f0-9]{64}$/.test(f.bucket) ? f.bucket : bucket])
      return row(f.name || f.fileName || f.path || id,
        `<div class="metadata">${details.map(d => `<small>${esc(d)}</small>`).join('')}</div>` +
        (id ? action('transfer', cancel ? t('取消', 'Cancel') : t('打开', 'Open'), payload) : ''))
    }).join('')
  }).join('') || empty(t('暂无传输文件', 'No transfers'))
}
async function transfers() {
  return transferRows(await api.transfers())
}
function updateRow() {
  const u = s.update
  if (updatePending || ['checking', 'applying'].includes(u.status)) {
    const applying = updatePending === 'apply' || u.status === 'applying'
    return row(applying ? t('正在应用更新…', 'Applying update…') : t('正在检查更新…', 'Checking for updates…'), '<i class="spinner"></i>')
  }
  const status = u.available ? [t('可用更新', 'Update available'), u.versionName].filter(Boolean).join(' · ') :
    !u.status || u.status === 'idle' ? t('应用更新', 'App updates') : u.status
  return row(u.error || status,
    action('update', t('检查更新', 'Check for updates'), 'check') +
    (u.available && !u.error ? action('update', t('应用更新', 'Apply update'), 'apply', 'primary') : ''))
}
async function about() {
  const data = await api.update()
  s.update = data.update || data
  return row('CodexRM Desktop', esc(s.app.versionName || s.host.version || '—')) +
    row('WebView2', esc(s.host.webview2Version || '—')) +
    row(t('操作系统', 'Operating system'), esc([s.host.osVersion || s.app.platform, s.app.arch].filter(Boolean).join(' '))) +
    `<div id="update-row" role="status">${updateRow()}</div><p class="muted">CodexRM · MIT License</p>`
}
export function statusInSettings() {
  if ($('#relay-state')) {
    $('#relay-state').textContent = s.relay.state
    refreshDevices().catch(handleError)
  }
  if ($('#update-row')) $('#update-row').innerHTML = updateRow()
  if (page === 'runtime' && $('#settings').open) $('#setting-content').innerHTML = runtime()
}

export async function settings(key = 'general') {
  const dialog = $('#settings')
  const run = ++revision
  const sectionsList = sections()
  page = key
  dialog.innerHTML = `<nav><h2>${t('设置', 'Settings')}</h2>${sectionsList.map(([id, glyph, label]) =>
    button('settings', glyph, label, id, id === key ? 'active' : '')).join('')}</nav>
    <section class="scroll"><header><h2>${sectionsList.find(([id]) => id === key)[2]}</h2>
    ${ib('reload-page', 'refresh', t('刷新', 'Refresh'))}${ib('close-dialog', 'x', t('关闭', 'Close'))}</header>
    <div id="setting-content"><i class="spinner"></i></div><div class="dialog-error" role="alert"></div></section>`
  if (!dialog.open) dialog.showModal()
  try {
    const html = await ({ general, runtime, providers, relay, transfers, about })[key]()
    if (!dialog.open || revision !== run) return
    $('#setting-content').innerHTML = html
    if (key === 'relay') await refreshDevices()
  } catch (error) {
    if (dialog.open && revision === run) {
      $('#setting-content').innerHTML = empty(error.message)
    }
  }
}

export function setupSettings({ save, render, defaults, reloadModels, refresh }) {
  const dialog = $('#settings')
  dialog.onclose = () => { revision++; dialog.replaceChildren() }
  dialog.onchange = async ({ target }) => {
    const key = target.dataset.pref
    if (!key) return
    const value = target.type === 'checkbox' ? target.checked :
      typeof prefs[key] === 'number' ? Number(target.value) : target.value
    prefs[key] = value
    if (key === 'defaultModel') prefs.defaultEffort = ''
    if (!s.id && key.startsWith('default')) defaults()
    save()
    if (key === 'minimizeToTray') bridge.invoke('window:setMinimizeToTray', { enabled: value }).catch(handleError)
    render()
    if (['language', 'defaultModel'].includes(key)) settings(page).catch(handleError)
  }
  dialog.onsubmit = async event => {
    event.preventDefault()
    const form = event.target
    if (form.id !== 'relay-form') return
    const options = { server: form.elements.server.value.trim(), allowFileManagement: form.elements.files.checked }
    const input = form.elements.enrollmentKey
    if (input.value) options.enrollmentKey = input.value
    input.value = ''
    const submit = form.querySelector('button')
    submit.disabled = true
    try {
      await api.configureRelay(options)
      if (form.isConnected) await settings('relay')
      render()
    } catch (error) { handleError(error) }
    finally { submit.disabled = false }
  }
  return {
    settings: (_, key) => settings(key || 'general'),
    'reload-page': () => settings(page),
    'test-sound': () => Number(prefs.soundVolume) > 0 ? playSound('notify', prefs, true) :
      toast(t('音量当前为 0%', 'Volume is currently 0%')),
    async restart() {
      if (s.threads.some(x => x.running) && !await confirmAction(t('重启会中断当前任务，继续吗？', 'Restart and interrupt running tasks?'), t('重启', 'Restart'))) return
      await api.restart()
      await refresh()
      statusInSettings()
      toast(t('已重启 Codex', 'Codex restarted'))
    },
    async pair() {
      const target = $('#qr')
      const result = await api.pair()
      if (!target.isConnected) return
      target.replaceChildren()
      if (/^data:image\/(?:png|jpeg|webp);base64,/i.test(result.qrDataUrl)) {
        const img = document.createElement('img')
        img.alt = t('配对二维码', 'Pairing QR code')
        img.src = result.qrDataUrl
        target.append(img)
      }
      const caption = document.createElement('strong')
      caption.textContent = result.code
      const expiry = document.createElement('small')
      expiry.textContent = t('有效期至 ', 'Expires ') + formatTime(result.expiresAt, true)
      target.append(caption, expiry)
      target.scrollIntoView({ block: 'nearest' })
    },
    async revoke(_, id) {
      if (!id?.trim()) throw new Error(t('缺少设备 ID，请刷新列表', 'Missing device ID. Refresh the list.'))
      if (!await confirmAction(t('撤销此设备的访问权限？', 'Revoke device access?'), t('撤销', 'Revoke'), true)) return
      await api.revoke(id)
      await settings('relay')
    },
    async provider(_, value) {
      const [action, id] = JSON.parse(value)
      const run = revision
      let notice
      try {
        await api.provider(action, id ? { id } : {})
      } catch (error) {
        if (action !== 'refresh') throw error
        notice = t('刷新失败，请检查供应商配置和后端支持。', 'Refresh failed. Check provider configuration and backend support.') + ' ' + error.message
      }
      try {
        await Promise.all([reloadModels(), revision === run && settings('providers')])
      } finally {
        if (notice) toast(notice)
      }
    },
    async transfer(_, value) {
      const [action, id, bucket] = JSON.parse(value)
      await api.transfer(action, action === 'cancel' ? { id, bucket } : { id })
      await settings('transfers')
    },
    async update(_, action) {
      if (updatePending || !['check', 'apply'].includes(action)) return
      if (action === 'apply') {
        if (!s.update.available || s.update.error) return
        const version = s.update.versionName
        if (!await confirmAction(t('应用更新并重启？请先保存工作。', 'Save your work before updating and restarting.') +
          ' ' + (version || ''), t('应用更新', 'Apply update'))) return
        if (version !== s.update.versionName || !s.update.available || s.update.error) return
      }
      updatePending = action
      const previous = { ...s.update }
      statusInSettings()
      try {
        const result = await api.runUpdate(action)
        s.update = result.update || result
        if (s.update.error || s.update.status === 'error') throw new Error(s.update.error || t('更新失败', 'Update failed'))
        toast(action === 'apply' ? t('已提交更新请求', 'Update requested') :
          s.update.available ? t('发现可用更新，请确认后应用', 'Update available. Confirm to apply.') :
          t('检查完成，暂无可用更新', 'Check complete. No updates available.'))
      } catch (error) {
        if (s.update.status === 'checking') s.update = previous
        throw error
      } finally {
        updatePending = ''
        statusInSettings()
      }
    },
  }
}
