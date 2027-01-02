import { $, state as s, t, prefs, ib, button, esc, icon, menu, modeLabels, effortLabel, efforts, current,
  workspaceName, modelName, model, storage, handleError, banner } from './ui.js'
import { api } from './api.js'
import { playSound } from './sound.js'

let prompt, modeSelected = false
const draftKey = () => 'draft.' + JSON.stringify([s.cwd, s.id])
const pending = new Map()
const busy = new Set()
const reading = new Set()

export function defaults(thread) {
  s.model = thread?.model || prefs.defaultModel || s.models.find(m => m.isDefault)?.id || s.models[0]?.id || ''
  s.effort = thread?.effort || thread?.reasoningEffort || prefs.defaultEffort || model()?.defaultEffort || ''
  if (!thread && model() && !efforts(model()).includes(s.effort)) s.effort = model().defaultEffort || ''
  modeSelected = false
  s.sandbox = thread?.sandbox || current()?.sandbox || prefs.defaultSandbox || 'workspace-write'
}
function grow() {
  prompt.style.height = 'auto'
  prompt.style.height = prompt.scrollHeight + 'px'
}
export function loadDraft() {
  prompt.value = storage.get(draftKey())
  s.files = pending.get(draftKey()) || []
  grow()
  renderFiles()
  renderToolbar()
}
function renderFiles() {
  $('#attachments').innerHTML = s.files.map((f, i) => `<span class="pill">${f.mimeType.startsWith('image/') ?
    `<img alt="" src="data:${esc(f.mimeType)};base64,${esc(f.dataBase64)}">` : icon('file')}
    <span>${esc(f.name)}</span>${ib('detach', 'x', t('移除', 'Remove'), i)}</span>`).join('')
}
function pill(action, glyph, label, title, extra = '') {
  return `<button class="pill ${extra}" data-action="${action}" title="${esc(title)}" aria-label="${esc(title)}">
    ${icon(glyph, 15)}<span title="${esc(title)}">${esc(label)}</span>${icon('down', 12)}</button>`
}
export function renderToolbar() {
  const running = current()?.running
  if (!modeSelected && current()?.sandbox) s.sandbox = current().sandbox
  const selected = model() ? modelName(model()) : s.model || modelName()
  const effort = effortLabel(s.effort), mode = modeLabels()[s.sandbox]
  prompt.placeholder = t('描述任务，或将文件拖到这里…', 'Describe a task or drop files here…')
  prompt.setAttribute('aria-label', t('消息', 'Message'))
  $('#toolbar').innerHTML = `${ib('attach', 'clip', t('添加附件', 'Attach files'))}
    ${pill('workspaces', 'folder', workspaceName(s.cwd), s.cwd || workspaceName(s.cwd))}
    <div class="spacer"></div>${pill('models', 'cube', selected, selected)}
    ${pill('efforts', 'effort', effort, t('推理强度 · ', 'Reasoning · ') + effort)}
    ${pill('modes', 'shield', mode, mode, s.sandbox === 'danger-full-access' ? 'bad' : '')}
    ${ib(running ? 'stop' : 'send', running ? 'stop' : 'up', running ? t('停止', 'Stop') : t('发送', 'Send'), '', 'send ' + (running ? 'stop' : 'primary'))}`
  $('#toolbar .send').disabled = !s.loaded || (!running && (busy.has(draftKey()) || reading.has(draftKey())))
  $('#hint').innerHTML = t('Enter 发送 · Shift+Enter 换行 · ', 'Enter to send · Shift+Enter for newline · ') +
    `<button data-action="palette">Ctrl+K ${t('命令', 'Commands')}</button>`
  $('#jump').innerHTML = icon('down')
  $('#jump').title = t('回到最新消息', 'Jump to latest')
}

export function validateAttachments(files) {
  if (files.length > 16) throw new Error(t('最多添加 16 个附件', 'Attach at most 16 files'))
  let bytes = 0
  for (const file of files) {
    const data = file.dataBase64
    const size = data == null ? file.size : data.length * 3 / 4 - (data.endsWith('==') ? 2 : data.endsWith('=') ? 1 : 0)
    if (!(size > 0)) throw new Error(t('附件不能为空', 'Attachments must not be empty'))
    bytes += size
  }
  if (bytes > 24 * 1024 ** 2) throw new Error(t('附件总大小不能超过 24 MiB', 'Attachments exceed 24 MiB'))
}
export function validateMessage(message) {
  if (!message.text.trim() && !message.attachments.length) throw new Error(t('请输入消息或添加附件', 'Enter a message or attach a file'))
  validateAttachments(message.attachments)
  if (message.attachments.some(f => !f.dataBase64)) throw new Error(t('附件不能为空', 'Attachments must not be empty'))
  if (new TextEncoder().encode(JSON.stringify(message)).byteLength > 32 * 1024 ** 2) {
    throw new Error(t('编码后消息超过 32 MiB，请减少附件或文字', 'Encoded message exceeds 32 MiB. Remove files or shorten your message.'))
  }
}
function encode(file) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve({ name: file.name, mimeType: file.type || 'application/octet-stream', dataBase64: reader.result.split(',')[1] || '' })
    reader.onerror = () => reject(reader.error)
    reader.readAsDataURL(file)
  })
}
async function attach(files) {
  const key = draftKey()
  if (reading.has(key)) throw new Error(t('正在读取附件，请稍候', 'Please wait for attachments to finish loading'))
  const selected = [...files]
  validateAttachments([...(pending.get(key) || []), ...selected])
  reading.add(key)
  renderToolbar()
  try {
    const items = await Promise.all(selected.map(encode))
    pending.set(key, [...pending.get(key) || [], ...items])
    if (key === draftKey()) {
      s.files = pending.get(key)
      renderFiles()
      if (s.host.focused !== false) prompt.focus()
    }
  } finally {
    reading.delete(key)
    renderToolbar()
  }
}
function models(el) {
  const groups = new Map()
  for (const m of s.models) {
    const group = m.provider || m.group || 'Codex'
    if (!groups.has(group)) groups.set(group, [])
    groups.get(group).push(m)
  }
  menu(el, [...groups].map(([label, list]) =>
    `<section><h4>${esc(label)}</h4>${list.map(m => button('select-model', m.id === s.model ? 'check' : 'cube',
      modelName(m), m.id, m.id === s.model ? 'active' : '', m.description || modelName(m))).join('')}</section>`
  ).join('') || button('settings', 'settings', t('模型供应商', 'Providers'), 'providers'), true)
}

export function setupComposer({ upsert, pickWorkspace, render, sent }) {
  prompt = $('#prompt')
  const upload = $('#upload')
  prompt.oninput = () => { grow(); storage.set(draftKey(), prompt.value) }
  prompt.onkeydown = e => {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && e.keyCode !== 229) {
      e.preventDefault()
      if (!current()?.running) $('#toolbar .send')?.click()
    }
  }
  upload.onchange = () => {
    attach(upload.files).catch(handleError)
    upload.value = ''
  }
  document.addEventListener('paste', e => {
    if (document.querySelector('dialog[open]') || !e.clipboardData?.files.length) return
    e.preventDefault()
    attach(e.clipboardData.files).catch(handleError)
  })
  document.addEventListener('dragover', e => {
    if (!e.dataTransfer.types.includes('Files')) return
    e.preventDefault()
    $('#composer').classList.add('dragging')
  })
  document.addEventListener('dragleave', e => {
    if (!e.relatedTarget) $('#composer').classList.remove('dragging')
  })
  document.addEventListener('drop', e => {
    e.preventDefault()
    $('#composer').classList.remove('dragging')
    if (!document.querySelector('dialog[open]')) attach(e.dataTransfer.files).catch(handleError)
  })

  return {
    attach: () => upload.click(),
    detach(_, i) {
      s.files.splice(Number(i), 1)
      if (!s.files.length) pending.delete(draftKey())
      renderFiles()
    },
    models,
    'select-model'(_, id) {
      s.model = id
      if (!efforts(model()).includes(s.effort)) s.effort = model()?.defaultEffort || ''
      renderToolbar()
    },
    efforts(el) {
      menu(el, efforts(model()).map(v => button('select-effort', 'effort', effortLabel(v), v, v === s.effort ? 'active' : '')).join(''))
    },
    'select-effort'(_, value) { s.effort = value; renderToolbar() },
    modes(el) {
      menu(el, Object.entries(modeLabels()).map(([v, label]) =>
        button('select-mode', 'shield', label, v, v === s.sandbox ? 'active' : '')).join(''))
    },
    'select-mode'(_, value) { modeSelected = true; s.sandbox = value; renderToolbar() },
    stop: () => api.interrupt(s.id),
    async send() {
      if (busy.has(draftKey()) || reading.has(draftKey()) || current()?.running || !s.loaded) return
      if (!prompt.value.trim() && !s.files.length) { prompt.focus(); return }
      banner()
      const key = draftKey()
      const options = { model: s.model, effort: s.effort }
      // Older thread summaries omit the stored sandbox. Let the server retain it.
      if (!s.id || current()?.sandbox || modeSelected) options.sandbox = s.sandbox
      const text = prompt.value, attachments = [...s.files]
      const message = { text: text.trim(), attachments, ...options }
      validateMessage(message)
      let id = s.id, sendKey = key
      busy.add(key)
      renderToolbar()
      try {
        if (!id) {
          const cwd = s.cwd || await pickWorkspace()
          if (!cwd || draftKey() !== key) return
          // Opening a folder must never submit a previous draft saved for that folder.
          const { thread } = await api.createThread({ cwd, ...options })
          upsert({ ...thread, sandbox: thread.sandbox || options.sandbox })
          id = thread.id
          if (draftKey() === key) {
            s.cwd = cwd
            s.id = id
            s.archived = false
            sendKey = draftKey()
            storage.set(sendKey, prompt.value)
            storage.set(key, '')
            pending.delete(key)
            pending.set(sendKey, s.files)
            busy.add(sendKey)
            render()
          }
        }
        const result = await api.send(id, message)
        sent(id, result.turnId, options.sandbox)
        const remaining = (pending.get(sendKey) || []).filter(f => !attachments.includes(f))
        if (remaining.length) pending.set(sendKey, remaining)
        else pending.delete(sendKey)
        if (storage.get(sendKey) === text) storage.set(sendKey, '')
        if (draftKey() === sendKey) {
          if (prompt.value === text) {
            prompt.value = ''
            prompt.oninput()
          }
          s.files = remaining
          renderFiles()
          if (s.host.focused !== false) prompt.focus()
        }
        if (!s.connected && result.ok) playSound('start', prefs)
      } finally {
        busy.delete(key)
        busy.delete(sendKey)
        renderToolbar()
      }
    },
  }
}
