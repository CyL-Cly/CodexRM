import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import vm from 'node:vm'
import crypto from 'node:crypto'
import { Worker } from 'node:worker_threads'
import { fileURLToPath, pathToFileURL } from 'node:url'

import {
  DEFAULT_CSP,
  parseAsarHeaderBuffer,
  openAsar,
  patchIndexHtml,
  patchRendererChunkForRemoteClient,
  patchMessagingRoomViewChunk,
  patchI18nChunk,
  buildCapnwebIife,
  copyRepoShimFiles,
  extractWebviewAsar,
} from './extract-codex-app.mjs'

const HERE = path.dirname(fileURLToPath(import.meta.url))
const REPO = path.resolve(HERE, '..', '..')

function sha256Hex(b) {
  return crypto.createHash('sha256').update(b).digest('hex')
}

function align4(n) {
  return (4 - (n % 4)) % 4
}

// Build a minimal Chromium/Electron asar archive from entries { rel: 'path/in/webview', data: Buffer|string, withIntegrity?: boolean }
function buildMiniAsar(files) {
  const entries = {}
  let offset = 0
  const blocksData = []
  for (const f of files) {
    const buf = Buffer.isBuffer(f.data) ? f.data : Buffer.from(String(f.data), 'utf8')
    const parts = f.rel.split('/')
    let node = entries
    for (let i = 0; i < parts.length - 1; i++) {
      node[parts[i]] = node[parts[i]] || { files: {} }
      node = node[parts[i]].files
    }
    const leaf = parts[parts.length - 1]
    const entry = { size: buf.length, offset: String(offset), unpacked: false }
    if (f.withIntegrity !== false) {
      const blockSize = f.blockSize ?? 4 * 1024 * 1024
      const blocks = []
      for (let p = 0; p < buf.length; p += blockSize) blocks.push(sha256Hex(buf.subarray(p, p + blockSize)))
      entry.integrity = { algorithm: 'SHA256', hash: sha256Hex(buf), blockSize, blocks, ...f.integrity }
    }
    node[leaf] = entry
    blocksData.push(buf)
    offset += buf.length
  }

  const headerObj = { files: { webview: { files: entries } } }
  const json = Buffer.from(JSON.stringify(headerObj), 'utf8')
  const pad = align4(json.length)
  const payloadSize = 8 + json.length + pad
  const hdr = Buffer.alloc(16 + json.length + pad)
  hdr.writeUInt32LE(payloadSize + 4, 0)
  hdr.writeUInt32LE(payloadSize, 4)
  hdr.writeUInt32LE(json.length + pad + 4, 8)
  hdr.writeUInt32LE(json.length, 12)
  json.copy(hdr, 16)

  return { buf: Buffer.concat([hdr, ...blocksData]), headerSize: hdr.length, dataOffset: hdr.length }
}

const fixtureShims = ['project-catalog.js', 'model-catalog.js', 'preload-shim.js', 'overlay.js', 'overlay.css']

function makeFixtureShims(dir, names = fixtureShims) {
  const shimSrcDir = path.join(dir, 'fixture-shim')
  fs.mkdirSync(shimSrcDir)
  for (const name of names) fs.writeFileSync(path.join(shimSrcDir, name), `/* fixture ${name} */`)
  return shimSrcDir
}

function makeFixtureAsar(t, mutate) {
  const html = `<!doctype html>
<html lang="en" data-build="<!-- PROD_BUILD_TAG_HERE -->">
  <head>
    <meta http-equiv="Content-Security-Policy" content="default-src 'self' https://openai.com https://stripe.com; script-src 'self' 'unsafe-inline' https://openai.com" />
    <meta name="referrer" content="origin" />
    <title>Codex</title>
  </head>
  <body>
    <div id="root"></div>
    <script type="module" src="/assets/348410.b2dfa1a12d.js"></script>
  </body>
</html>`
  const files = [
    { rel: 'index.html', data: html },
    { rel: 'assets/c1686baad7bb.css', data: 'body { font-family: sans-serif; }'.repeat(50) },
    { rel: 'assets/348410.b2dfa1a12d.js', data: 'console.log("main-runtime");'.repeat(80) },
    { rel: '_octane/data-worker.js', data: 'self.onmessage = () => self.postMessage(1);' },
  ]
  const built = buildMiniAsar(files)
  const asarBuf = mutate ? mutate(Buffer.from(built.buf), built) : built.buf
  const dir = fs.mkdtempSync(path.join(HERE, 'crm-asar-test-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const asarPath = path.join(dir, 'webview.asar')
  fs.writeFileSync(asarPath, asarBuf)
  return { asarPath, outDir: path.join(dir, 'out'), built }
}

test('parseAsarHeaderBuffer parses offsets and rejects invalid sizes', () => {
  const { buf } = buildMiniAsar([{ rel: 'hello.txt', data: 'hello world' }])
  const parsed = parseAsarHeaderBuffer(buf)
  assert.equal(typeof parsed.dataOffset, 'number')
  assert.equal(parsed.header.files.webview.files['hello.txt'].size, 11)
  assert.throws(() => parseAsarHeaderBuffer(Buffer.alloc(10)))
  const bad = Buffer.from(buf)
  bad.writeUInt32LE(1, 12) // jsonLength = 1 invalid start
  assert.throws(() => parseAsarHeaderBuffer(bad))
})

test('patchIndexHtml cleans html tag with comment inside data-build and removes unsafe/external CSP', () => {
  const input = `<!doctype html>
<html lang="en" data-build="<!-- PROD_BUILD_TAG_HERE -->">
  <head>
    <meta http-equiv="Content-Security-Policy" content="script-src 'self' 'unsafe-inline' https://openai.com; connect-src https://plaid.com https://api.stripe.com" />
    <meta name="referrer" content="origin" />
    <title>Codex</title>
  </head>
  <body><div id="root"></div><script src="/assets/348410.abc.js" type="module"></script></body>
</html>`
  const out = patchIndexHtml(input, { mainCssHref: 'assets/c1686baad7bb.css', appVersion: '26.1218.102019' })
  assert.ok(out.includes('<html lang="zh-CN" data-build="codexrm-client" data-codex-window-type="electron" data-codex-os="win32" data-theme="dark">'))
  // No malformed quote/angle bracket garbage after <html>
  const htmlOpen = out.slice(out.indexOf('<html'), out.indexOf('>', out.indexOf('<html')) + 1)
  assert.ok(!htmlOpen.includes('PROD_BUILD_TAG_HERE'))
  assert.ok(!htmlOpen.includes('<!--'))

  assert.ok(out.includes('content="' + DEFAULT_CSP.replace(/"/g, '&quot;') + '"') || out.includes('content="' + DEFAULT_CSP + '"'))
  const cspMatch = out.match(/http-equiv="Content-Security-Policy" content="([^"]+)"/)
  assert.ok(cspMatch, 'CSP meta present')
  const csp = cspMatch[1]
  assert.ok(!csp.includes('openai.com'))
  assert.ok(!csp.includes('stripe.com'))
  assert.ok(!csp.includes('plaid.com'))
  const scriptSrc = csp.split(';').map(s => s.trim()).find(s => s.startsWith('script-src'))
  assert.equal(scriptSrc, "script-src 'self' 'wasm-unsafe-eval'")
  assert.ok(scriptSrc.indexOf('unsafe-inline') === -1)
  assert.ok(csp.includes("connect-src 'self' ws://127.0.0.1:* http://127.0.0.1:* blob: data:"))

  assert.ok(out.includes('<meta name="referrer" content="no-referrer" />'))
  assert.ok(out.includes('<title>CodexRM</title>'))
  assert.ok(out.includes('href="/assets/c1686baad7bb.css"'))
  assert.ok(out.includes('href="/codexrm/overlay.css"'))
  const head = out.slice(0, out.indexOf('</head>'))
  assert.deepEqual(head.match(/<script\b[^>]*><\/script>/gi), [
    '<script src="/codexrm/capnweb-iife.js"></script>',
    '<script src="/codexrm/project-catalog.js"></script>',
    '<script src="/codexrm/model-catalog.js"></script>',
    '<script src="/codexrm/preload-shim.js"></script>',
  ])
  assert.ok(out.includes('<script type="module" src="/codexrm/overlay.js"></script>'))
  // Every script tag with content is external src only; never add inline executable code.
  const scripts = [...out.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)]
  for (const m of scripts) assert.equal(m[2].trim(), '', 'inline script body must be empty: ' + m[0])
})

test('patchRendererChunkForRemoteClient enables in-process AppServerManager and captures sw managers', () => {
  const marker = 'if(null==t)throw Error("Desktop host did not provide its AppServerManager service");'
  const sample = marker + ';function Y(){return!1}function Q(e,t){let{port1:n,port2:i}=new MessageChannel}();n.set(cH,i,r),'
  const out = patchRendererChunkForRemoteClient(sample)
  assert.ok(out.includes('function Y(){return!0}'))
  assert.ok(!out.includes('function Y(){return!1}'))
  assert.ok(out.includes('globalThis.__crmSwManagers[i]=r'))
  // Non-target chunk untouched.
  const other = 'console.log("other chunk")'
  assert.equal(patchRendererChunkForRemoteClient(other), other)
  // Ambiguous/missing anchor with marker fails loudly.
  assert.throws(() => patchRendererChunkForRemoteClient(marker + ' no anchors here'), /anchor/i)
})

test('patchMessagingRoomViewChunk removes the remote-only load-error fallback', () => {
  const input = 'errorFallback:(0,o.jsx)(l.W,{className:"h-full",children:(0,r.jsx)(s.s,{id:"restricted.aeonMessaging.loadError",defaultMessage:"Couldn’t load messages"})})'
  const out = patchMessagingRoomViewChunk(input)
  assert.equal(out, 'errorFallback:null')
  assert.equal(patchMessagingRoomViewChunk('const ok = true'), 'const ok = true')
  assert.throws(() => patchMessagingRoomViewChunk('restricted.aeonMessaging.loadError'), /anchor/i)
})

test('patchI18nChunk hardens enable_i18n to constant true idempotently and rejects ambiguous chunks', () => {
  const expected = 'D=p.O("72216192");x[0]!==D?(t=!0,x[0]=D,x[1]=t):t=x[1];let L=t,U=D?.get("locale_source","IDE")'
  const input = 'D=p.O("72216192");x[0]!==D?(t=D?.get("enable_i18n",!1),x[0]=D,x[1]=t):t=x[1];let L=t,U=D?.get("locale_source","IDE")'
  const out = patchI18nChunk(input)
  assert.equal(out, expected)
  assert.equal(patchI18nChunk(out), out)

  const legacyPatched = 'D=p.O("72216192");x[0]!==D?(t=(D?.get("enable_i18n",!0)??!0),x[0]=D,x[1]=t):t=x[1];let L=t,U=D?.get("locale_source","IDE")'
  assert.equal(patchI18nChunk(legacyPatched), expected)
  assert.equal(patchI18nChunk(expected), expected)
  const bareEnabled = 'D=p.O("72216192");let t=D?.get("enable_i18n",!0),U=D?.get("locale_source","IDE")'
  assert.equal(patchI18nChunk(bareEnabled), 'D=p.O("72216192");let t=!0,U=D?.get("locale_source","IDE")')

  assert.equal(patchI18nChunk('const x = D?.get("enable_i18n",!1)'), 'const x = D?.get("enable_i18n",!1)')
  assert.throws(() => patchI18nChunk('"72216192" "enable_i18n" "locale_source"'), /anchor/i)
  assert.throws(() => patchI18nChunk('"72216192" "locale_source" a?.get("enable_i18n",!1) b?.get("enable_i18n",!1)'), /anchor/i)
  assert.throws(() => patchI18nChunk('"72216192" "enable_i18n" "locale_source" a?.get("enable_i18n",!1) (b?.get("enable_i18n",!0)??!0)'), /anchor/i)
})

test('extractWebviewAsar streams, verifies SHA256 integrity, patches index and stages shim', (t) => {
  const { asarPath, outDir } = makeFixtureAsar(t)
  const shimSrcDir = makeFixtureShims(path.dirname(asarPath))
  const summary = extractWebviewAsar(asarPath, outDir, { includeCapnweb: false, appVersion: '26.1218.102019', shimSrcDir })
  assert.ok(summary && summary.fileCount === 4)
  assert.equal(summary.fileCount, 4)
  assert.equal(summary.mainCss, 'assets/c1686baad7bb.css')

  // Files written directly under outDir (doc root), preserving assets/ and _octane/ structure.
  assert.ok(fs.existsSync(path.join(outDir, 'assets', 'c1686baad7bb.css')))
  assert.ok(fs.existsSync(path.join(outDir, '_octane', 'data-worker.js')))
  assert.ok(!fs.existsSync(path.join(outDir, 'webview', 'index.html')))

  const idx = fs.readFileSync(path.join(outDir, 'index.html'), 'utf8')
  assert.ok(idx.includes('<html lang="zh-CN"'))
  assert.ok(!fs.existsSync(path.join(outDir, 'codexrm', 'capnweb-iife.js'))) // disabled in unit test

  for (const f of fixtureShims) {
    assert.equal(fs.readFileSync(path.join(outDir, 'codexrm', f), 'utf8'), `/* fixture ${f} */`)
  }
  const manifest = JSON.parse(fs.readFileSync(path.join(outDir, 'codexrm-manifest.json'), 'utf8'))
  assert.equal(manifest.appVersion, '26.1218.102019')
  assert.equal(manifest.fileCount, 4)
  assert.ok(!JSON.stringify(manifest).includes('token'))
})

test('standalone shim copying supports older inputs but extraction requires the catalog with preload', (t) => {
  const { asarPath, outDir } = makeFixtureAsar(t)
  const shimSrcDir = makeFixtureShims(path.dirname(asarPath), ['preload-shim.js', 'overlay.js', 'overlay.css'])
  const legacyDir = path.join(path.dirname(asarPath), 'legacy')
  copyRepoShimFiles(shimSrcDir, legacyDir)
  assert.ok(fs.existsSync(path.join(legacyDir, 'preload-shim.js')))
  assert.throws(() => extractWebviewAsar(asarPath, outDir, { includeCapnweb: false, shimSrcDir }), /missing.*project-catalog\.js/i)
  assert.ok(!fs.existsSync(path.join(outDir, 'index.html')))
})

test('extractWebviewAsar rejects corrupted archive bytes and traversal paths', (t) => {
  const bad = makeFixtureAsar(t, (buf, built) => {
    // Corrupt last byte of archive payload -> integrity check must fail.
    buf[buf.length - 1] = buf[buf.length - 1] ^ 0xff
    void built
    return buf
  })
  assert.throws(() => extractWebviewAsar(bad.asarPath, bad.outDir, { includeCapnweb: false }), /integrity/i)
  void t

  // Path traversal entry -> refused.
  const evil = buildMiniAsar([{ rel: '..\\evil.txt', data: 'bad' }])
  const evilDir = fs.mkdtempSync(path.join(HERE, 'crm-asar-evil-'))
  t.after(() => fs.rmSync(evilDir, { recursive: true, force: true }))
  const evilPath = path.join(evilDir, 'webview.asar')
  fs.writeFileSync(evilPath, evil.buf)
  assert.throws(() => extractWebviewAsar(evilPath, path.join(evilDir, 'out'), { includeCapnweb: false }))
  assert.ok(!fs.existsSync(path.join(evilDir, 'evil.txt')))
})

test('reject tampered HTML, unsigned files and incorrect ASAR block coverage before writing', (t) => {
  const { asarPath, outDir } = makeFixtureAsar(t)
  const extract = () => extractWebviewAsar(asarPath, outDir, { includeCapnweb: false })
  for (const rel of ['index.html', 'other.html', 'binary.dat']) {
    const files = [{ rel, data: 'abcdef', blockSize: 3 }]
    if (rel !== 'index.html') files.push({ rel: 'index.html', data: '<html></html>' })
    const { buf, dataOffset } = buildMiniAsar(files)
    buf[dataOffset + 4] ^= 1
    fs.writeFileSync(asarPath, buf)
    assert.throws(extract, /integrity file hash/)
    assert.equal(fs.existsSync(path.join(outDir, rel)), false)
  }
  const hash = sha256Hex('abc')
  for (const [overrides, expected] of [
    [{ withIntegrity: false }, /integrity algorithm/],
    [{ integrity: { algorithm: 'unknown' } }, /integrity algorithm/],
    [{ integrity: { hash } }, /file hash/],
    [{ integrity: { blockSize: 0 } }, /coverage/],
    [{ integrity: { blocks: [] } }, /coverage/],
    [{ integrity: { blocks: [hash] } }, /coverage/],
    [{ integrity: { blocks: [hash, hash, hash] } }, /coverage/],
    [{ integrity: { blocks: [hash, hash] } }, /block mismatch/],
  ]) {
    fs.writeFileSync(asarPath, buildMiniAsar([{ rel: 'index.html', data: 'abcdef', blockSize: 3, ...overrides }]).buf)
    assert.throws(extract, expected)
    assert.equal(fs.existsSync(path.join(outDir, 'index.html')), false)
  }
})

test('buildCapnwebIife extracts runtime classes dynamically and exposes working bridge API', () => {
  // Build a mock webpack module body containing a tiny RpcTarget-compatible runtime and ZG9f.a factory.
  const filler = '/* ' + 'workers-module runtime padding '.repeat(600) + ' */'
  const fnSrc = `function(e,t,r){
    ${filler}
    class MainStub {}
    class Sess {
      constructor(transport, localMain, opts) { this.transport = transport; this.localMain = localMain; this.opts = opts; }
      getRemoteMain() { return { remote: true, session: this }; }
    }
    class Trsp {
      constructor(port, opts) { this.port = port; this.opts = opts; }
      abort(err) { this.aborted = err || true; }
    }
    r.d(t, {}, { A: class {}, T: class BaseTarget {}, a: function(e,t,r){let s=new Trsp(e,r),o=new Sess(s,t,r);return o.getRemoteMain()} });
  }`
  const iife = buildCapnwebIife(fnSrc)
  assert.ok(iife.includes('globalThis.__crmCapnweb'))
  const sandbox = { console }
  sandbox.globalThis = sandbox
  vm.createContext(sandbox)
  vm.runInContext(iife, sandbox)
  const lib = sandbox.__crmCapnweb
  assert.ok(lib && typeof lib.createHostSession === 'function' && typeof lib.connectClient === 'function')
  assert.equal(typeof lib.RpcTarget, 'function')
  const fakePort = { id: 'port-1' }
  const hs = lib.createHostSession(fakePort, { services: {} })
  assert.ok(hs && hs.session)
  assert.ok(hs.remoteMain && hs.remoteMain.remote === true)
  hs.close(new Error('done'))
  assert.ok(hs.session.transport.aborted)

  // Real webview.asar extraction check when Codex runtime is present on this machine.
  const realAsar = 'E:/code/输入预测/runtime/OpenAI.Codex_26.1218.14179.0/app/resources/webview.asar'
  if (fs.existsSync(realAsar)) {
    const dir = fs.mkdtempSync(path.join(HERE, 'crm-real-capnweb-'))
    try {
      extractWebviewAsar(realAsar, dir, { includeCapnweb: true, appVersion: '26.1218.102019', shimSrcDir: makeFixtureShims(dir) })
      const gen = fs.readFileSync(path.join(dir, 'codexrm', 'capnweb-iife.js'), 'utf8')
      assert.ok(gen.includes('createHostSession') && !gen.includes('SourceMappingURL'))
      const chunk = path.join(dir, 'assets', 'async', '509236.1786ba97b3.js')
      if (fs.existsSync(chunk)) {
        assert.match(fs.readFileSync(chunk, 'utf8'), /globalThis\.__crmSwManagers\[i\]=new s2\(\(\)=>r,"client",globalThis\.CodexRM\.accountOwner\(\)\)/)
      }
    } finally {
      fs.rmSync(dir, { recursive: true, force: true })
    }
  }
})

test('preload-shim.js + generated capnweb-iife.js pass full capnweb RPC contract in main realm', async () => {
  const root = REPO
  const iifePath = path.join(root, 'build', 'bin', 'desktop', 'webview', 'codexrm', 'capnweb-iife.js')
  const shimPath = path.join(root, 'desktop', 'shim', 'preload-shim.js')
  assert.ok(fs.existsSync(shimPath), 'preload-shim.js exists')
  // Syntax check overlay and shim as classic scripts.
  new vm.Script(fs.readFileSync(shimPath, 'utf8'))
  new vm.Script(fs.readFileSync(path.join(root, 'desktop', 'shim', 'overlay.js'), 'utf8'))

  if (!fs.existsSync(iifePath)) {
    tSkipNote('capnweb-iife.js not staged yet; run build-desktop.ps1 to enable capnweb live test')
    return
  }

  // The runtime and MessagePort clones must share a single realm.
  const source = buildCapnwebChildTest(iifePath, shimPath)
  const worker = new Worker(new URL('data:text/javascript,' + encodeURIComponent(source)))
  const messages = []
  worker.on('message', m => messages.push(m))
  const code = await new Promise((resolve, reject) => {
    const timer = setTimeout(() => { void worker.terminate(); reject(new Error('Capnweb test timed out')) }, 30000)
    worker.on('error', reject)
    worker.on('exit', code => { clearTimeout(timer); resolve(code) })
  })
  assert.equal(code, 0, messages.join('\n'))
  assert.ok(messages.includes('ALL SHIM CAPNWEB CONTRACT CHECKS PASSED'))
})

function tSkipNote(msg) {
  process.stdout.write('# note: ' + msg + '\n')
}

function buildCapnwebChildTest(iifePath, shimPath) {
  return `
import fs from 'node:fs'
import { MessageChannel, MessagePort, parentPort } from 'node:worker_threads'
import vm from 'node:vm'
const out = (m) => parentPort.postMessage(String(m))
globalThis.__log = out
const iife = fs.readFileSync(${JSON.stringify(iifePath.replace(/\\/g, '/'))}, 'utf8')
const shim = fs.readFileSync(${JSON.stringify(shimPath.replace(/\\/g, '/'))}, 'utf8')
const messages = []
const fetchCalls = []
function customFetch(input, init) {
  const url = String(input)
  fetchCalls.push(url)
  if (url.includes('/api/client/auth')) return Promise.resolve(new Response(JSON.stringify({ ok: true }), { status: 200 }))
  if (url.includes('/api/client/bootstrap')) return Promise.resolve(new Response(JSON.stringify({ ok: true, activeDeviceId: 'dev-1', devices: [], prefs: { theme: 'dark' } }), { status: 200 }))
  if (url.includes('/persisted-atoms')) return Promise.resolve(new Response(JSON.stringify({ state: { 'custom-atom': 42 } }), { status: 200 }))
  if (url.includes('/rpc')) {
    const body = JSON.parse(String(init.body || '{}'))
    if (body.method === 'thread/read') {
      return Promise.resolve(Response.json({ ok: false, error: { code: -32098, message: 'unknown', data: { ambiguous: true } } }))
    }
    if (body.method === 'account/gatewayOAuth/read') {
      return Promise.resolve(new Response(JSON.stringify({ ok: false, error: { code: -32601, message: 'not implemented' } }), { status: 200 }))
    }
    return new Promise(resolve => setTimeout(() => resolve(new Response(JSON.stringify({ ok: true, result: { data: [{ id: 't1' }], nextCursor: null } }), { status: 200 })), 10))
  }
  if (url.includes('/create-paths')) return Promise.resolve(Response.json({ok:true,result:{cwd:'/work'}}))
  if (url.includes('/workspaces')) return Promise.resolve(Response.json({ok:true,result:{workspaces:[{path:'/work'}]}}))
  if (url.includes('/respond')) return Promise.resolve(new Response(JSON.stringify({ ok: true }), { status: 200 }))
  return Promise.resolve(new Response('{}', { status: 200 }))
}
let socket
class FakeWS { constructor() { socket = this; this.readyState = 0 } close() {} send() {} }
globalThis.window = globalThis
globalThis.location = { href: 'http://127.0.0.1:19876/', origin: 'http://127.0.0.1:19876', host: '127.0.0.1:19876', hostname: '127.0.0.1', protocol: 'http:', port: '19876', pathname: '/' }
globalThis.history = { replaceState() {} }
globalThis.localStorage = { getItem() { return null; }, setItem() {}, removeItem() {} }
globalThis.matchMedia = () => ({ matches: false })
globalThis.screen = { width: 1280, height: 800 }
globalThis.devicePixelRatio = 1
const winListeners = new Map()
globalThis.addEventListener = function(type, fn) { if (!winListeners.has(type)) winListeners.set(type, []); winListeners.get(type).push(fn); }
globalThis.removeEventListener = function() {}
globalThis.dispatchEvent = function(ev) {
  if (ev && ev.type === 'message' && ev.data && ev.data.type !== 'connect-app-host') messages.push(ev.data)
  for (const fn of (winListeners.get(ev && ev.type) || []).slice()) fn(ev)
  return true
}
globalThis.postMessage = function(data, origin, ports) {
  this.dispatchEvent({ type: 'message', data, origin: globalThis.location.origin, source: globalThis, ports, stopImmediatePropagation() {} })
}
globalThis.open = function() { return null }
globalThis.WebSocket = FakeWS
globalThis.fetch = customFetch
globalThis.CustomEvent = class CustomEvent { constructor(type, init) { this.type = type; this.detail = init && init.detail } }
globalThis.document = { documentElement: { dataset: {}, style: { setProperty(){}, removeProperty(){} }, classList: { toggle(){}, add(){}, remove(){} } }, readyState: 'complete', body: null, querySelector() { return null; }, addEventListener() {} }
globalThis.MessageEvent = class MessageEvent { constructor(type, init) { this.type = type; Object.assign(this, init) } }
globalThis.CloseEvent = class CloseEvent { constructor(type, init) { this.type = type; Object.assign(this, init) } }

vm.runInThisContext(iife)
vm.runInThisContext(shim)

try {
  await new Promise(r => setTimeout(r, 200))
  const { port1, port2 } = new MessageChannel()
  window.postMessage({ type: 'connect-app-host', port: port2 }, window.location.origin, [port2])
  if (window.__CodexRMDebug.hostSessions < 1) throw new Error('host session not established: ' + JSON.stringify(window.__CodexRMDebug.errors))

  const appHost = globalThis.__crmCapnweb.connectClient(port1, { services: {} })
  const svcs = await appHost.services
  if (svcs.desktopRpc !== undefined) throw new Error('desktopRpc must be undefined')

  const acc = await svcs.accountInfo.readAccountInfo()
  if (acc.status !== 'ready' || !acc.data.hasChatGptToken) throw new Error('bad accountInfo')
  const wsAcc = await svcs.accountInfo.readWorkspaceSettings()
  if (!wsAcc || wsAcc.status !== 'ready') throw new Error('bad readWorkspaceSettings')

  const atoms = []
  await svcs.applicationState.subscribePersistedAtoms((m) => atoms.push(m))
  await new Promise(r => setTimeout(r, 100))
  if (!atoms.length || !atoms[0].state) throw new Error('persisted atoms initial callback missing')

  // Local intercept of gatewayOAuth (never forwarded to agent -32601) via window bus envelope check:
  // Find the app-server request envelope passed by frontend. Simulate calling request through services.
  const reqRet = await svcs.appServer.request({ hostId: 'local', request: { id: 501, method: 'account/gatewayOAuth/read', params: {} } })
  if (reqRet !== null) throw new Error('request must return null')
  await new Promise(r => setTimeout(r, 80))
  const gw = messages.filter(m => m && m.type === 'mcp-response' && m.message && m.message.id === 501)
  if (gw.length !== 1 || gw[0].message.result.required !== false) throw new Error('gatewayOAuth local intercept failed: ' + JSON.stringify(gw))

  await svcs.appServer.request({ hostId: 'local', request: { id: 502, method: 'thread/list', params: { limit: 5 } } })
  await new Promise(r => setTimeout(r, 120))
  const lr = messages.filter(m => m && m.type === 'mcp-response' && m.message && m.message.id === 502)
  if (lr.length !== 1 || !lr[0].message.result || lr[0].message.result.data[0].id !== 't1') throw new Error('thread/list mcp-response bad: ' + JSON.stringify(lr))

  socket.onmessage({data:JSON.stringify({type:'agent.message',payload:{deviceId:'dev-1',message:{method:'item/commandExecution/requestApproval',id:'ap-1',params:{threadId:'t1'}}}})})
  await svcs.appServer.respond({ hostId: 'local', response: { id: 'ap-1', result: { decision: 'accept' } } })
  if (!fetchCalls.some(u => u.includes('/respond'))) throw new Error('respond not sent to backend')

  await svcs.appServer.replayState(true)
  await new Promise(r => setTimeout(r, 80))
  if (!messages.some(m => m && m.type === 'codex-app-server-connection-changed' && m.state === 'connected')) throw new Error('missing connection-changed')
  if (!messages.some(m => m && m.type === 'codex-app-server-initialized')) throw new Error('missing initialized')

  const wr = await svcs.workspaceRoots.read('k')
  if (!wr || !Array.isArray(wr.roots) || wr.roots.length === 0 || typeof svcs.workspaceRoots.cancel !== 'function') throw new Error('workspaceRoots invalid')
  const dirs = svcs.projectlessThreads.createPaths({directoryName: 'project'})
  const wsPaths = await dirs.wait()
  dirs[Symbol.dispose]()
  if (wsPaths.cwd !== '/work') throw new Error('workspace task did not resolve through CapnWeb')
  const nativeCalls = []
  globalThis.__crmSwManagers = {local: {
    subscribe(opts) {
      if (opts.type !== 'conversation') throw new Error('unexpected subscription')
      opts.listener({type: 'reset', value: {turns: []}})
      return {
        setHistoryViewport(ids) {nativeCalls.push(['viewport', ...ids])},
        expandTurn(id) {nativeCalls.push(['expand', id])},
        collapseTurn(id) {nativeCalls.push(['collapse', id])},
        setItemDetailsOpen(t, id) {nativeCalls.push(['details', t, id])},
        unsubscribe() {nativeCalls.push(['disposed'])}
      }
    },
    getTurnCoordinator() {return {sendMessage(e) {return e.text}}},
  }}
  const mr = await svcs.appServerManagers.openAccount('local')
  const events = []
  const lease = await mr.subscribe({type:'conversation', key:{hostId:'local',threadId:'t1'}, listener: e=>{events.push(e)}})
  await lease.setHistoryViewport(['turn'])
  await lease.expandTurn('turn')
  await lease.collapseTurn('turn')
  await lease.setItemDetailsOpen('turn','file',true)
  await lease.unsubscribe()
  if (events[0]?.type !== 'reset' || nativeCalls.map(a=>a[0]).join(',') !== 'viewport,expand,collapse,details,disposed') throw new Error('broken transcript lease')
  const coordinator = await mr.getTurnCoordinator()
  if (await coordinator.sendMessage({text:'test'}) !== 'test') throw new Error('broken turn coordinator')
  let failure
  try { await mr.request({method:'thread/read',params:{threadId:'t1'}}) } catch (err) {failure = err}
  if (failure?.code !== -32098 || !failure.data?.ambiguous) throw new Error('manager error lost in transit: ' + failure)
  const quota = await mr.request({method:'account/rateLimits/read'})
  if (quota.rateLimitsByLimitId.codex.limitId !== 'codex') throw new Error('bad quota response')
  const dh = await svcs.executionHosts.getDefaultHost()
  if (!dh || dh.id !== 'local') throw new Error('defaultHost invalid')
  const sentry = await svcs.startup.isSentryEnabled()
  if (sentry !== false) throw new Error('sentry must be disabled')
  if (window.codexWindowType !== 'electron' || !window.electronBridge) throw new Error('electronBridge globals missing')

  out('ALL SHIM CAPNWEB CONTRACT CHECKS PASSED')
  process.exit(0)
} catch (e) {
  out('FAILED: ' + (e && e.stack || e))
  process.exit(1)
}
`
}

// Silence unused import helper warning if tree-shaken.
void openAsar
void pathToFileURL

test('extractWebviewAsar applies moderate trimming after integrity verification and honors trim: false', (t) => {
  const dir = fs.mkdtempSync(path.join(HERE, 'crm-asar-trim-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const files = [
    { rel: 'index.html', data: '<html><head><link rel="stylesheet" href="./assets/c1686baad7bb.css"></head><body></body></html>' },
    { rel: 'assets/c1686baad7bb.css', data: 'body{}' },
    { rel: 'assets/locales/keys.9a4479b386f00385.json.codex-gzip', data: 'idx' },
    { rel: 'assets/locales/zh-CN.keys.9a4479b386f00385.1d8f3847cbd1412d.json.codex-gzip', data: 'zh' },
    { rel: 'assets/locales/ja-JP.keys.9a4479b386f00385.7b93f97327aaa10b.json.codex-gzip', data: 'ja-drop' },
    { rel: 'assets/orbit-character-abc/runtime/orbit.wasm', data: 'orbit-drop' },
    { rel: 'assets/business-upgrade/v1/paperclip.glb', data: 'biz-drop' },
    { rel: 'assets/agent-live.111.mp4', data: 'vid-drop' },
    { rel: 'assets/appshot-demo.222.mp4', data: 'demo-drop' },
  ]
  const built = buildMiniAsar(files)
  const asarPath = path.join(dir, 'webview.asar')
  fs.writeFileSync(asarPath, built.buf)
  const outTrim = path.join(dir, 'out-trim')
  const m = extractWebviewAsar(asarPath, outTrim, { includeCapnweb: false, appVersion: '1.0.0' })
  assert.ok(m.trim && m.trim.trimmedFiles === 5)
  assert.ok(fs.existsSync(path.join(outTrim, 'assets/locales/keys.9a4479b386f00385.json.codex-gzip')))
  assert.ok(fs.existsSync(path.join(outTrim, 'assets/locales/zh-CN.keys.9a4479b386f00385.1d8f3847cbd1412d.json.codex-gzip')))
  assert.ok(!fs.existsSync(path.join(outTrim, 'assets/locales/ja-JP.keys.9a4479b386f00385.7b93f97327aaa10b.json.codex-gzip')))
  assert.ok(!fs.existsSync(path.join(outTrim, 'assets/orbit-character-abc/runtime/orbit.wasm')))
  assert.ok(!fs.existsSync(path.join(outTrim, 'assets/business-upgrade/v1/paperclip.glb')))
  assert.ok(!fs.existsSync(path.join(outTrim, 'assets/agent-live.111.mp4')))
  assert.ok(!fs.existsSync(path.join(outTrim, 'assets/appshot-demo.222.mp4')))

  // Disabling trim keeps everything.
  const outFull = path.join(dir, 'out-full')
  const mFull = extractWebviewAsar(asarPath, outFull, { includeCapnweb: false, appVersion: '1.0.0', trim: false })
  assert.equal(mFull.trim, undefined)
  assert.ok(fs.existsSync(path.join(outFull, 'assets/locales/ja-JP.keys.9a4479b386f00385.7b93f97327aaa10b.json.codex-gzip')))
  assert.ok(fs.existsSync(path.join(outFull, 'assets/business-upgrade/v1/paperclip.glb')))

  // Corrupting a trimmed entry must still fail ASAR integrity verification.
  const badBuf = Buffer.from(built.buf)
  const opened = openAsar(asarPath)
  let trimmedOffset = null
  try {
    trimmedOffset = Number(opened.header.files.webview.files.assets.files['agent-live.111.mp4'].offset)
  } finally {
    opened.close()
  }
  badBuf[built.dataOffset + trimmedOffset] ^= 1
  const badPath = path.join(dir, 'bad.asar')
  fs.writeFileSync(badPath, badBuf)
  assert.throws(() => extractWebviewAsar(badPath, path.join(dir, 'out-bad'), { includeCapnweb: false }), /integrity/i)
})
