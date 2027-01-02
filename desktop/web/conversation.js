import { $, t, state as s, button, ib, icon, esc, stats, formatTime, toast } from './ui.js'
import { renderMarkdown } from './markdown.js'
import { api } from './api.js'
import { emblem } from './icons.js'

const views = new Map()
const dirty = new Set()
let frame = 0

export function hasContent(message) {
  return !!(message.text?.trim() || message.reasoning?.trim() || message.items?.length || message.attachments?.length)
}
export function messageItems(message) {
  const items = (message.items || []).flatMap(item => {
    if (item.kind !== 'file_change' || !item.changes?.length) return [item]
    return item.changes.map(change => {
      const diff = change.diff || change.patch || ''
      const lines = diff.split(/\r?\n/)
      return { kind: item.kind, status: item.status, path: change.path, diff,
        additions: change.additions ?? lines.filter(line => line.startsWith('+') && !line.startsWith('+++ ')).length,
        deletions: change.deletions ?? lines.filter(line => line.startsWith('-') && !line.startsWith('--- ')).length }
    })
  })
  if (message.reasoning && !items.some(item => item.kind === 'reasoning')) {
    items.unshift({ kind: 'reasoning', output: message.reasoning })
  }
  return items
}

function itemCard(item) {
  const { kind, title, command, output, status, durationMs, exitCode, diff, path } = item
  const labels = {
    command: ['terminal', t('执行命令', 'Command')], reasoning: ['sparkle', t('思考过程', 'Reasoning')],
    file_change: ['diff', t('文件变更', 'Change')], tool: ['cube', t('工具调用', 'Tool')],
    plan: ['book', t('计划', 'Plan')], visualization: ['home', t('交互预览', 'Preview')],
  }
  const [glyph, text] = labels[kind] || labels.tool
  if (kind === 'visualization') return `<section class="preview"><header>${icon(glyph)}${esc(title || text)}</header></section>`
  const result = status === 'running' ? '<i class="spinner"></i>' :
    exitCode != null || status === 'failed' ? `<small class="exit ${exitCode || status === 'failed' ? 'bad' : ''}">${exitCode == null ? 'failed' : 'exit ' + Number(exitCode)}</small>` : ''
  const label = (kind === 'file_change' && path) || title || command || path || text
  return `<div class="item"><details><summary>${icon(glyph, 15)}<span title="${esc(label)}">${esc(label)}</span>
    ${result}${durationMs != null ? `<small>${(durationMs / 1000).toFixed(2)} s</small>` : ''}${icon('next', 14)}</summary>
    ${command ? `<pre>$ ${esc(command)}</pre>` : ''}${output || diff ? `<pre>${esc(diff || output)}</pre>` : ''}</details>
    ${kind === 'file_change' && path ? `<button data-action="show-diff" title="${esc(path)}" data-value="${esc(path)}">${stats(item)}</button>` : ''}</div>`
}

function renderMessage(node, message) {
  const user = message.role === 'user'
  const items = messageItems(message)
  const open = [...node.querySelectorAll('details')].map(d => d.open)
  node.className = 'message ' + (user ? 'user' : 'assistant') + (message.status === 'error' ? ' bad' : '')
  const attachments = (message.attachments || []).map(a =>
    `<span class="pill">${icon('file', 14)}${esc(a.name)}</span>`).join('')
  node.innerHTML = `<div class="byline">${user ? '' : emblem(19)}${user ? t('你', 'You') : message.role === 'system' ? t('系统', 'System') : 'CodexRM'}
    <time>${formatTime(message.createdAt)}</time></div>
    ${items.map(itemCard).join('')}
    ${attachments ? `<div class="pills">${attachments}</div>` : ''}
    ${user ? `<div class="bubble">${esc(message.text)}</div>` : `<div class="markdown">${renderMarkdown(message.text, t('复制', 'Copy'))}</div>`}
    ${message.status === 'streaming' ? '<i class="cursor"></i>' : ''}
    ${message.status === 'interrupted' ? `<small>${t('已停止', 'Stopped')}</small>` : ''}`
  node.querySelectorAll('details').forEach((d, i) => { d.open = !!open[i] })
  const previews = items.filter(item => item.kind === 'visualization')
  node.querySelectorAll('.preview').forEach((panel, i) => {
    const frame = document.createElement('iframe')
    frame.setAttribute('sandbox', 'allow-scripts')
    frame.referrerPolicy = 'no-referrer'
    frame.title = panel.textContent
    frame.srcdoc = `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; base-uri 'none'; form-action 'none'">` +
      String(previews[i].html || '')
    panel.append(frame)
  })
}

export function atBottom() {
  const el = $('#conversation')
  return el.scrollHeight - el.clientHeight - el.scrollTop < 72
}
export function latest() {
  const el = $('#conversation')
  el.scrollTop = el.scrollHeight
}
function flush() {
  frame = 0
  const stick = atBottom()
  for (const message of dirty) {
    if (!hasContent(message)) continue
    let view = views.get(message.id)
    if (!view) {
      view = document.createElement('article')
      $('#transcript').append(view)
      views.set(message.id, view)
    }
    renderMessage(view, message)
  }
  dirty.clear()
  if (stick) latest()
}
function schedule(message) {
  dirty.add(message)
  if (!frame) frame = requestAnimationFrame(flush)
}

// Minimized or occluded WebViews can suspend animation frames indefinitely.
export function finishTurn(status) {
  for (const m of s.messages) {
    if (m.status === 'streaming') {
      m.status = status || 'done'
      dirty.add(m)
    }
  }
  cancelAnimationFrame(frame)
  flush()
}

export function renderConversation(scroll = true) {
  cancelAnimationFrame(frame)
  dirty.clear()
  views.clear()
  $('#transcript').replaceChildren()
  $('#hero').hidden = !!s.id
  s.messages = s.messages.filter(hasContent)
  s.messages.forEach((message, i) => {
    message.id ??= 'history-' + i
    dirty.add(message)
  })
  flush()
  renderRequests()
  if (scroll) latest()
}

export function updateMessage(type, payload) {
  let id = payload.messageId || payload.message?.id
  if (type.startsWith('item.')) {
    const item = payload.item
    let message = s.messages.find(m => m.items?.some(it => it.id === item.id))
    message ??= s.messages.find(m => m.id === id && id)
    if (!message) {
      message = { role: 'assistant', id: id || 'item-' + item.id, items: [] }
      s.messages.push(message)
    }
    message.items ||= []
    const existing = message.items.find(it => it.id === item.id)
    if (existing) Object.assign(existing, item)
    else message.items.push(item)
    schedule(message)
    return
  }
  id ||= 'message-' + s.messages.length
  let message = s.messages.find(m => m.id === id)
  if (!message && !payload.text && !payload.delta && !hasContent(payload.message || {})) return
  if (!message) {
    message = { id, role: payload.role || 'assistant', text: '' }
    s.messages.push(message)
  }
  if (type === 'message.delta') {
    message.status = 'streaming'
    message.text = payload.text || (message.text || '') + (payload.delta || '')
  } else {
    const previous = message.items, streamedText = message.text
    Object.assign(message, { status: 'done' }, payload.message)
    if (!message.items?.length && previous?.length) message.items = previous
    if (!message.text && streamedText) message.text = streamedText
    // A completed message can absorb previously streamed standalone execution items.
    const ids = new Set(message.items?.map(it => 'item-' + it.id))
    for (const other of [...s.messages]) {
      if (other === message || !ids.has(other.id)) continue
      dirty.delete(other)
      views.get(other.id)?.remove()
      views.delete(other.id)
      s.messages.splice(s.messages.indexOf(other), 1)
    }
  }
  schedule(message)
}

const requestId = r => String(r.id ?? r.requestId ?? r.approvalId)
function questions(request) {
  return request.questions?.length ? request.questions : [request]
}
export function approvalDetails(a) {
  const format = value => typeof value === 'object' ? JSON.stringify(value, null, 2) : value
  const detail = [a.reason, a.description, a.command, a.cwd, a.path, a.diff, a.details, a.params]
    .filter(Boolean).map(format).join('\n') || a.kind || a.type
  return (a.method ? `<p>${t('请求方法', 'Method')} · <code>${esc(a.method)}</code></p>` : '') +
    (a.permissions != null ? `<p>${t('请求的权限', 'Requested permissions')}</p><pre>${esc(format(a.permissions))}</pre>` : '') +
    (detail ? `<pre>${esc(detail)}</pre>` : '')
}
export function renderRequests() {
  const root = $('#requests')
  const drafts = new Map([...root.querySelectorAll('textarea')].map(el => [el.dataset.field, el.value]))
  root.innerHTML = s.approvals.map(a => {
    return `<section class="request approval" data-id="${esc(requestId(a))}">
      <h3>${icon('shield')}${esc(a.title || t('需要你的批准', 'Approval required'))}</h3>
      ${approvalDetails(a)}
      <div class="pills">${button('approve', 'check', t('允许一次', 'Allow once'), 'accept', 'primary')}
      ${button('approve', '', t('本次会话允许', 'Allow for session'), 'acceptForSession')}
      ${button('approve', '', t('拒绝', 'Decline'), 'decline', 'bad')}</div></section>`
  }).join('') + s.inputs.map(r => `<section class="request" data-id="${esc(requestId(r))}">
    ${questions(r).map((q, i) => `<fieldset><legend>${esc(q.header || r.title || t('需要你的输入', 'Input requested'))}</legend>
      <p>${esc(q.question || q.prompt || q.text)}</p>
      <div class="pills">${(q.options || q.choices || []).map(o =>
        button('choice', '', o.label || o, o.value || o.label || o, 'pill', o.description || o.label || o)).join('')}</div>
      <textarea rows="2" data-field="${esc(JSON.stringify([s.id, requestId(r), i]))}" placeholder="${t('选择或输入回答', 'Choose or enter an answer')}"></textarea></fieldset>`).join('')}
    ${button('answer', 'up', t('提交回答', 'Submit answers'), '', 'primary')}</section>`).join('')
  root.querySelectorAll('textarea').forEach(el => { el.value = drafts.get(el.dataset.field) || '' })
}
export function updateRequest(type, data) {
  const approval = type.startsWith('approval.')
  const key = approval ? 'approvals' : 'inputs'
  const req = data.approval || data.request || data
  const stick = atBottom()
  s[key] = s[key].filter(r => requestId(r) !== requestId(req))
  if (type.endsWith('.requested')) s[key].push(req)
  renderRequests()
  if (stick) latest()
}

export const conversationActions = {
  latest,
  async 'copy-code'(el) {
    const text = el.closest('.codeblock').querySelector('code').textContent
    await navigator.clipboard.writeText(text)
    toast(t('已复制代码', 'Code copied'))
  },
  async approve(el, value) {
    const id = el.closest('.request').dataset.id
    const thread = s.id
    await api.approve(id, value)
    if (thread === s.id) updateRequest('approval.resolved', { id })
  },
  choice(el, value) {
    const field = el.closest('fieldset')
    field.querySelectorAll('button').forEach(b => b.classList.toggle('active', b === el))
    const input = field.querySelector('textarea')
    input.value = value
    input.focus()
  },
  async answer(el) {
    const card = el.closest('.request')
    const id = card.dataset.id, thread = s.id
    const request = s.inputs.find(r => requestId(r) === id)
    const answers = Object.fromEntries(questions(request).map((q, i) => {
      const input = card.querySelectorAll('textarea')[i]
      if (!input.value.trim()) {
        input.focus()
        throw new Error(t('请填写回答', 'Answer each question'))
      }
      return [q.id || q.key || 'answer', { answers: [input.value.trim()] }]
    }))
    await api.answer(id, answers)
    if (thread === s.id) updateRequest('userInput.resolved', { id })
  },
}
