import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { renderMarkdown } from './markdown.js'
import { createBridge } from './bridge.js'
import { buildURL, consumeToken, createApi } from './api.js'
import { defaults, validateAttachments, validateMessage } from './composer.js'
import { approvalDetails, hasContent, messageItems, updateMessage } from './conversation.js'
import { deviceRows, providerCatalog, transferRows } from './settings.js'
import { pathKey, state, prefs } from './ui.js'
import { playSound } from './sound.js'

test('headings, inline code, lists, quotes, strong text and tables', () => {
  const html = renderMarkdown('# Hello\n**bold** `a < b`\n- first\n- second\n> note\n\n|A|B|\n|---|:---:|\n|1|2|')
  assert.match(html, /<h1>Hello<\/h1>/)
  assert.match(html, /<strong>bold<\/strong> <code>a &lt; b<\/code>/)
  assert.match(html, /<ul><li>first<\/li><li>second<\/li><\/ul>/)
  assert.match(html, /<blockquote>note<\/blockquote>/)
  assert.match(html, /<th>A<\/th><th>B<\/th>/)
  assert.match(html, /<td>1<\/td><td>2<\/td>/)
})
test('fenced code is highlighted, escaped and copyable even when incomplete', () => {
  const html = renderMarkdown('```js\nconst x = "<script>";\n// **literal**\n')
  assert.match(html, /<header>js<button .*data-action="copy-code"/)
  assert.match(html, /<span class="syn-keyword">const<\/span>/)
  assert.match(html, /&lt;script&gt;/)
  assert.doesNotMatch(html, /<script|<strong>/)
})
test('message content and fence labels cannot inject handlers, scripts or dangerous links', () => {
  const html = renderMarkdown('<script>alert(1)</script>\n<img src=x onerror="alert(1)">\n' +
    '[bad](javascript:alert(1)) [bad](data:text/html,hi)\n```"><svg/onload=alert(1)>\n</code><script>\n```')
  assert.doesNotMatch(html, /<(script|img|svg)|<[^>]*\sonerror=|href=/i)
  assert.match(html, /&lt;img src=x onerror=&quot;/)
})
test('allowed links have escaped attributes and opener isolation', () => {
  const html = renderMarkdown('[link](https://example.org/a?x=1&y=2) [mail](mailto:hi@example.org)')
  assert.match(html, /href="https:\/\/example.org\/a\?x=1&amp;y=2"/)
  assert.match(html, /rel="noopener noreferrer"/)
  assert.match(html, /href="mailto:hi@example.org"/)
})

function nativeFixture() {
  const posts = []
  let deliver
  const bridge = createBridge({ chrome: { webview: {
    postMessage(json) { posts.push(JSON.parse(json)) },
    addEventListener(type, fn) { assert.equal(type, 'message'); deliver = data => fn({ data }) },
  } } })
  return { bridge, posts, deliver }
}
test('bridge pairs out-of-order string and object responses, including errors', async () => {
  const { bridge, posts, deliver } = nativeFixture()
  const a = bridge.invoke('window:getState')
  const b = bridge.invoke('window:setTheme', { theme: 'dark' })
  assert.notEqual(posts[0].id, posts[1].id)
  assert.deepEqual(posts[1].payload, { theme: 'dark' })
  deliver({ id: posts[1].id, ok: false, error: 'rejected' })
  deliver(JSON.stringify({ id: posts[0].id, ok: true, result: { maximized: true } }))
  await assert.rejects(b, /rejected/)
  assert.deepEqual(await a, { maximized: true })
})
test('bridge delivers push events, unsubscribes, ignores invalid and late replies', async () => {
  const { bridge, posts, deliver } = nativeFixture()
  const events = []
  const off = bridge.onEvent('window:state', v => events.push(v))
  deliver('invalid')
  deliver({ event: 'window:state', payload: { focused: false } })
  off()
  deliver({ event: 'window:state', payload: true })
  assert.deepEqual(events, [{ focused: false }])
  await assert.rejects(bridge.invoke('window:close', {}, 5), /timed out/)
  deliver({ id: posts[0].id, ok: true })
})
test('browser fallback works without host and refuses scripting links', async () => {
  const target = { document: {}, open(...values) { this.opened = values } }
  const bridge = createBridge(target)
  assert.equal(bridge.native, false)
  await bridge.invoke('window:setTitle', { title: 'Desktop' })
  assert.equal(target.document.title, 'Desktop')
  assert.equal((await bridge.invoke('dialog:pickFolder')).path, null)
  await bridge.invoke('shell:openExternal', { url: 'https://example.org/' })
  assert.deepEqual(target.opened, ['https://example.org/', '_blank', 'noopener,noreferrer'])
  await assert.rejects(bridge.invoke('shell:openExternal', { url: 'javascript:alert(1)' }))
})

const origin = 'http://127.0.0.1:7000'
function browser(hash = '#token=test%2Bfragment') {
  const calls = [], history = { state: {}, replaceState(...args) { this.args = args } }
  const target = {
    location: { origin, pathname: '/', search: '?mock=1', hash }, history, calls,
    fetch(url, init) { calls.push({ url, ...init }); return Response.json({ ok: true }) },
  }
  return target
}
test('consumeToken removes hash immediately, preserving history state and search', () => {
  const w = browser()
  assert.equal(consumeToken(w), 'test+fragment')
  assert.deepEqual(w.history.args, [w.history.state, '', '/?mock=1'])
  const other = browser('#foo')
  assert.equal(consumeToken(other), '')
  assert.equal(other.history.args, undefined)
})
test('auth exchange and subsequent REST calls use bearer, never query credentials', async () => {
  const w = browser(), api = createApi(w)
  await api.auth()
  await api.send('a/b', { text: 'hi' })
  const [login, message] = w.calls
  assert.equal(login.method, 'POST')
  assert.equal(login.url, origin + '/api/desktop/auth')
  assert.deepEqual(JSON.parse(login.body), { token: 'test+fragment' })
  assert.equal(message.headers.Authorization, 'Bearer test+fragment')
  assert.equal(message.url, origin + '/api/desktop/threads/a%2Fb/messages')
  const cookie = browser('')
  await createApi(cookie).bootstrap()
  assert.equal(cookie.calls[0].headers.Authorization, undefined)
  assert.equal(cookie.calls[0].credentials, 'same-origin')
})
test('URL builder encodes Windows paths, booleans, paging, and websocket scheme', () => {
  const url = new URL(buildURL(origin, 'threads', { cwd: 'E:\\代码\\a ?#&', offset: 0, archived: false, limit: undefined }))
  assert.equal(url.searchParams.get('cwd'), 'E:\\代码\\a ?#&')
  assert.equal(url.searchParams.get('offset'), '0')
  assert.equal(url.searchParams.get('archived'), 'false')
  assert(!url.searchParams.has('limit'))
  assert.equal(buildURL('https://localhost', 'ws'), 'wss://localhost/api/desktop/ws')
})
test('socket authenticates, handles JSON envelopes and stops reconnecting on disposal', () => {
  const w = browser()
  let socket
  w.WebSocket = class {
    constructor(url) { socket = this; this.url = url }
    close() { this.closed = true }
  }
  const events = []
  const stop = createApi(w).subscribe(e => events.push(e.type))
  assert.equal(socket.url, 'ws://127.0.0.1:7000/api/desktop/ws?token=test%2Bfragment')
  socket.onopen()
  socket.onmessage({ data: 'not JSON' })
  socket.onmessage({ data: '{"type":"thread.updated","payload":{}}' })
  assert.deepEqual(events, ['thread.updated'])
  stop()
  assert(socket.closed && !socket.onclose)
})
test('opening after an initial socket failure requests a resync and forwards the snapshot', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const w = browser(), connections = [], events = []
  let attempts = 0, socket
  w.WebSocket = class {
    constructor() {
      if (!attempts++) throw new Error('offline')
      socket = this
    }
    close() {}
  }
  const stop = createApi(w).subscribe(event => events.push(event), (up, again) => connections.push([up, again]))
  t.mock.timers.tick(500)
  socket.onopen()
  const event = { type: 'connected', payload: { codex: { status: 'ready' } } }
  socket.onmessage({ data: JSON.stringify(event) })
  assert.deepEqual(connections, [[false, undefined], [true, true]])
  assert.deepEqual(events, [event])
  socket.onclose()
  stop()
  t.mock.timers.tick(30000)
  assert.equal(attempts, 2)
})
test('enrollment errors never echo server input', async () => {
  const w = browser()
  w.fetch = () => Response.json({ error: 'do not echo this' }, { status: 400 })
  await assert.rejects(createApi(w).configureRelay({}), { message: 'Desktop API · 400' })
})
test('contract sends distinct approval, user-input, transfer and update actions', async () => {
  const w = browser(), api = createApi(w)
  const answers = { color: { answers: ['blue'] } }
  await api.approve('r/1', 'acceptForSession')
  await api.answer('q1', answers)
  await api.transfer('cancel', { id: 'file', bucket: 'outbox' })
  await api.transfer('cancel', { id: 'other', bucket: 'inbox' })
  await api.transfer('open', { id: 'received' })
  await api.runUpdate('check')
  await api.runUpdate('apply')
  assert.deepEqual(w.calls.map(c => [c.method, new URL(c.url).pathname, JSON.parse(c.body)]), [
    ['POST', '/api/desktop/approvals/r%2F1', { decision: 'acceptForSession' }],
    ['POST', '/api/desktop/user-input/q1', { answers }],
    ['POST', '/api/desktop/transfers/cancel', { id: 'file', bucket: 'outbox' }],
    ['POST', '/api/desktop/transfers/cancel', { id: 'other', bucket: 'inbox' }],
    ['POST', '/api/desktop/transfers/open', { id: 'received' }],
    ['POST', '/api/desktop/update', { action: 'check' }],
    ['POST', '/api/desktop/update', { action: 'apply' }],
  ])
  await assert.rejects(api.transfer('cancel', { id: 'file' }), /bucket/)
  await assert.rejects(api.runUpdate('install'), /Invalid update action/)
  assert.equal(w.calls.length, 7)
})
test('thread and relay operations preserve HTTP verbs and encode IDs', async () => {
  const w = browser(), api = createApi(w)
  await api.editThread('t 1', { pinned: true })
  await api.archive('t 1', false)
  await api.configureRelay({ server: 'https://example.org', allowFileManagement: false })
  await api.revoke('local+A#1')
  await assert.rejects(api.revoke(''), /Invalid device ID/)
  await assert.rejects(api.revoke('  '), /Invalid device ID/)
  await api.removeWorkspace('E:\\项目')
  assert.deepEqual(w.calls.map(c => [c.method, new URL(c.url).pathname]), [
    ['PATCH', '/api/desktop/threads/t%201'], ['POST', '/api/desktop/threads/t%201/archive'],
    ['PUT', '/api/desktop/relay/config'], ['DELETE', '/api/desktop/relay/devices/local%2BA%231'],
    ['DELETE', '/api/desktop/workspaces'],
  ])
  assert.equal(new URL(w.calls.at(-1).url).searchParams.get('path'), 'E:\\项目')
})
test('saved thread sandbox wins over a different global setting on every switch', () => {
  defaults({ sandbox: 'read-only' })
  assert.equal(state.sandbox, 'read-only')
  defaults({ sandbox: 'danger-full-access' })
  assert.equal(state.sandbox, 'danger-full-access')
  defaults()
  assert.equal(state.sandbox, prefs.defaultSandbox)
})
test('approval details show escaped method, nested permissions and reason', () => {
  const html = approvalDetails({ method: 'permissions/request<test>', reason: '<script>',
    permissions: { fileSystem: { write: ['E:\\a&b'] }, network: { enabled: false } } })
  assert.match(html, /permissions\/request&lt;test&gt;/)
  assert.match(html, /fileSystem[\s\S]*write[\s\S]*a&amp;b[\s\S]*network[\s\S]*false/)
  assert.match(html, /&lt;script&gt;/)
  assert.doesNotMatch(html, /<test>|<script>/)
})
test('device names and IDs prefer client fields and omit revoke without an ID', () => {
  const html = deviceRows({ devices: [{ clientName: '<Phone>', name: 'old', clientId: 'real', id: 'old' },
    { deviceId: 'fallback', deviceName: 'Tablet' }, {}] })
  assert.match(html, /&lt;Phone&gt;/)
  assert.match(html, /data-value="real"/)
  assert.match(html, /data-value="fallback"/)
  assert.match(html, /未命名设备/)
  assert.doesNotMatch(html, /old|<Phone>/)
  assert.equal(html.match(/data-action="revoke"/g).length, 2)
})
test('transfer rows distinguish received files without paths from outgoing transfers', async () => {
  const bucket = '1a'.repeat(32)
  const html = transferRows({ inbox: [{ name: 'image', sender: 'Alice', size: 10, id: 'in' }],
    outbox: [{ name: 'archive', recipient: 'Bob', id: 'out' }, { name: 'native', bucket, id: 'n' }] })
  assert.match(html, /发件箱.*archive.*Bob.*已接收.*image.*Alice.*10 B/s)
  const actions = [...html.matchAll(/data-value="([^"]+)"/g)].map(m => JSON.parse(m[1].replaceAll('&quot;', '"')))
  assert.deepEqual(actions, [['cancel', 'out', 'outbox'], ['cancel', 'n', bucket], ['open', 'in', 'inbox']])
  const w = browser()
  await createApi(w).transfer('cancel', { id: 'n', bucket })
  assert.deepEqual(JSON.parse(w.calls[0].body), { id: 'n', bucket })
  assert.match(transferRows({ received: [{ id: 'x' }] }), /open/)
  assert.match(transferRows([{ id: 'x', fileName: 'test' }]), /cancel/)
})
test('provider catalog displays source, model labels and escaped warnings', () => {
  const html = providerCatalog({ providers: [{ name: 'Test', source: 'Local', warning: '<broken>',
    models: ['one', { displayName: 'Two' }, { model: 'three' }] }], warnings: ['offline'] })
  assert.match(html, /offline.*Test.*Local.*one.*Two.*three.*&lt;broken&gt;/s)
  assert.doesNotMatch(html, /<broken>|\[object Object\]/)
  assert.match(providerCatalog({ providers: [] }), /尚未配置/)
})
test('history skips empty placeholders, keeps attachments and renders each reasoning item once', () => {
  assert.equal(hasContent({ role: 'assistant', status: 'streaming', text: '', items: [] }), false)
  assert.equal(hasContent({ role: 'user', attachments: [{ name: 'report' }] }), true)
  const reasoning = { kind: 'reasoning', output: 'thinking' }
  assert.deepEqual(messageItems({ reasoning: 'thinking', items: [reasoning] }), [reasoning])
  assert.deepEqual(messageItems({ reasoning: 'thinking' }), [reasoning])
  const changes = messageItems({ items: [{ kind: 'file_change', changes: [
    { path: 'a', diff: '+++ b/a\n+new\n-old' }, { path: 'b', diff: '-gone' },
  ] }] })
  assert.deepEqual(changes.map(it => [it.path, it.additions, it.deletions]), [['a', 1, 1], ['b', 0, 1]])
})
test('completing a streamed reply with empty items keeps existing execution cards', () => {
  const command = { kind: 'command', id: 'cmd', command: 'example' }
  state.messages = [{ id: 'msg', text: 'partial', items: [command] }]
  globalThis.requestAnimationFrame = () => 0
  try {
    updateMessage('message.completed', { message: { id: 'msg', text: 'done', items: [] } })
    assert.equal(state.messages[0].text, 'done')
    assert.deepEqual(state.messages[0].items, [command])
  } finally {
    delete globalThis.requestAnimationFrame
    state.messages = []
  }
})
test('Windows workspace comparisons normalize slash direction, trailing separators and case', () => {
  assert.equal(pathKey('C:\\Project\\'), pathKey('c:/project'))
  assert.equal(pathKey('\\\\Server\\Share\\Folder'), pathKey('//server/share/folder'))
  assert.notEqual(pathKey('/home/Code'), pathKey('/home/code'))
})
test('validate file count, raw sizes and UTF-8 JSON limit before starting a thread', () => {
  const file = { size: 1 }
  assert.doesNotThrow(() => validateAttachments(Array(16).fill(file)))
  assert.throws(() => validateAttachments(Array(17).fill(file)), /16/)
  assert.throws(() => validateAttachments([{ size: 0 }]), /不能为空/)
  assert.doesNotThrow(() => validateAttachments([{ size: 24 << 20 }]))
  assert.throws(() => validateAttachments([{ size: 24 << 20 }, file]), /24 MiB/)
  assert.throws(() => validateMessage({ text: ' ', attachments: [] }), /请输入/)
  assert.throws(() => validateMessage({ text: 'x', attachments: [{ dataBase64: '' }] }), /不能为空/)
  assert.doesNotThrow(() => validateMessage({ text: '', attachments: [{ dataBase64: 'AQ==' }] }))
  assert.throws(() => validateMessage({ text: '文'.repeat(11 << 20), attachments: [] }), /32 MiB/)
})
test('preview bypasses disabled automatic sounds but still respects the selected volume', async () => {
  const calls = []
  globalThis.Audio = class { play() { calls.push(this.volume) } }
  try {
    const muted = { soundsEnabled: false, soundVolume: .35 }
    await playSound('notify', muted)
    await playSound('notify', muted, true)
    await playSound('notify', { ...muted, soundVolume: 0 }, true)
    assert.deepEqual(calls, [.35])
  } finally { delete globalThis.Audio }
})
test('new thread shortcut and light sidebar text meet the 4.5 contrast threshold', () => {
  const tokens = readFileSync(new URL('./tokens.css', import.meta.url), 'utf8')
  const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
  function luminance(hex) {
    const rgb = hex.match(/../g).map(v => parseInt(v, 16) / 255)
    const [r, g, b] = rgb.map(c => c <= .04045 ? c / 12.92 : ((c + .055) / 1.055) ** 2.4)
    return .2126 * r + .7152 * g + .0722 * b
  }
  function check(light, dark) {
    assert.ok((luminance(light) + .05) / (luminance(dark) + .05) >= 4.5, light + ' / ' + dark)
  }
  assert.match(css, /\.new kbd \{ color: #fff;/)
  for (const selector of ['.primary', '.new:hover']) {
    const rule = css.split(selector + ' {')[1].split('}')[0]
    const [, light, dark] = rule.match(/background: light-dark\(#(\w+), #(\w+)\)/)
    check('ffffff', light)
    check('ffffff', dark)
  }
  const light = name => tokens.split('--' + name + ': light-dark(#')[1].split(',')[0]
  for (const name of ['soft', 'muted']) check(light('crm-rail'), light(name))
})
test('reference manifest and disk only contain adapted tokens and four compact mono PCM clips', () => {
  const root = new URL('./assets/', import.meta.url)
  const manifest = JSON.parse(readFileSync(new URL('reference-manifest.json', root)))
  assert.equal(manifest.brandingAssetsCopied, false)
  assert.equal(manifest.bundleCopied, false)
  assert.equal(manifest.fontsCopied, false)
  const names = ['audio/codex-notification.wav', 'audio/done.wav', 'audio/fail.wav', 'audio/start.wav']
  assert.deepEqual(manifest.audio.map(f => f.path).sort(), names)
  assert.deepEqual(readdirSync(root, { recursive: true, withFileTypes: true }).filter(f => f.isFile()).map(f => f.name).sort(),
    [...names.map(p => p.slice(6)), 'reference-tokens.css', 'reference-manifest.json'].sort())
  let total = 0
  for (const { path, bytes } of manifest.audio) {
    const data = readFileSync(new URL(path, root))
    assert.equal(data.length, bytes)
    assert.equal(data.toString('ascii', 0, 4), 'RIFF')
    assert.equal(data.readUInt16LE(22), 1)
    assert.equal(data.readUInt32LE(24), 48000)
    assert.equal(data.readUInt16LE(34), 16)
    total += bytes
  }
  assert.equal(manifest.totalBytes, total)
  assert(total < 400000)
  const css = readFileSync(new URL('reference-tokens.css', root), 'utf8')
  assert(!/@font-face|url\(/i.test(css))
  assert([...css.matchAll(/(--[\w-]+):/g)].every(m => m[1].startsWith('--crm-')))
})
