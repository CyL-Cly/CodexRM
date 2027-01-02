#!/usr/bin/env node
// Reproducible extraction + adaptation pipeline for Codex desktop webview.asar.
// Extracts webview/** to a staging directory and generates a clean loopback-only
// index.html + our bridge/overlay scripts + capnweb IIFE extracted at build time
// from the archive's own ZG9f module (proprietary bundles are never committed to git).
import fs from 'node:fs'
import path from 'node:path'
import crypto from 'node:crypto'
import vm from 'node:vm'
import { fileURLToPath } from 'node:url'
import {
  classifyWebviewAsset,
  createTrimSummary,
  recordTrimDecision,
  finalizeTrimSummary,
} from './webview-trim.mjs'

const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..')
export const DEFAULT_CSP = [
  "default-src 'self'",
  "script-src 'self' 'wasm-unsafe-eval'",
  "style-src 'self' 'unsafe-inline'",
  "img-src 'self' data: blob:",
  "font-src 'self' data:",
  "connect-src 'self' ws://127.0.0.1:* http://127.0.0.1:* blob: data:",
  "worker-src 'self' blob:",
  "child-src 'self' blob: data:",
  "frame-src 'self' blob: data:",
  "media-src 'self' blob: data:",
  "object-src 'none'",
  "base-uri 'self'",
  "form-action 'self'",
].join('; ')

export function parseAsarHeaderBuffer(buf) {
  if (!Buffer.isBuffer(buf) || buf.length < 16) throw new Error('ASAR header is too small')
  const pickleSize = buf.readUInt32LE(0)
  const payloadSize = buf.readUInt32LE(4)
  if (payloadSize <= 8 || payloadSize > buf.length) throw new Error('Invalid ASAR pickle size')
  const dataOffset = 8 + payloadSize
  const jsonLength = buf.readUInt32LE(12)
  if (jsonLength <= 0 || 16 + jsonLength > dataOffset || 16 + jsonLength > buf.length) {
    throw new Error('Invalid ASAR JSON length')
  }
  const header = JSON.parse(buf.subarray(16, 16 + jsonLength).toString('utf8'))
  void pickleSize
  return { header, dataOffset, jsonLength }
}

export function openAsar(asarPath) {
  const fd = fs.openSync(asarPath, 'r')
  const first = Buffer.alloc(16)
  fs.readSync(fd, first, 0, 16, 0)
  const payloadSize = first.readUInt32LE(4)
  const jsonLength = first.readUInt32LE(12)
  const hb = Buffer.alloc(16 + jsonLength)
  fs.readSync(fd, hb, 0, hb.length, 0)
  const { header, dataOffset } = parseAsarHeaderBuffer(hb)
  return { fd, header, dataOffset, close: () => fs.closeSync(fd) }
}

function sha256Hex(buf) {
  return crypto.createHash('sha256').update(buf).digest('hex')
}

function verifyIntegrity(entry, bytes) {
  const it = entry.integrity
  if (!it || it.algorithm !== 'SHA256') throw new Error('Missing or unsupported ASAR integrity algorithm')
  const valid = hash => typeof hash === 'string' && /^[a-f0-9]{64}$/i.test(hash)
  if (!valid(it.hash) || sha256Hex(bytes) !== it.hash.toLowerCase()) {
    throw new Error('ASAR integrity file hash mismatch')
  }
  const { blockSize, blocks } = it
  if (!Number.isSafeInteger(blockSize) || blockSize <= 0 || !Array.isArray(blocks) ||
      blocks.length !== Math.ceil(bytes.length / blockSize)) {
    throw new Error('Invalid ASAR integrity block coverage')
  }
  for (const [i, hash] of blocks.entries()) {
    const start = i * blockSize
    if (!valid(hash) || sha256Hex(bytes.subarray(start, start + blockSize)) !== hash.toLowerCase()) {
      throw new Error('ASAR integrity block mismatch at block ' + i)
    }
  }
}

export function patchIndexHtml(html, opts = {}) {
  const csp = opts.csp || DEFAULT_CSP
  const appVersion = opts.appVersion || '26.1218.0'
  let out = html
  out = out.replace(/<meta\s+http-equiv=["']Content-Security-Policy["'][^>]*>/i,
    `<meta http-equiv="Content-Security-Policy" content="${csp}" />`)
  out = out.replace(/<meta\s+name=["']referrer["'][^>]*>/i, '<meta name="referrer" content="no-referrer" />')
  out = out.replace(/<title>[^<]*<\/title>/i, '<title>CodexRM</title>')
  // Replace the complete <html ...> open tag (respecting quoted values containing '>' or HTML comments
  // such as data-build="<!-- PROD_BUILD_TAG_HERE -->").
  out = out.replace(/<html\b(?:[^>"']|"[^"]*"|'[^']*')*>/i,
    '<html lang="zh-CN" data-build="codexrm-client" data-codex-window-type="electron" data-codex-os="win32" data-theme="dark">')

  const links = []
  if (opts.mainCssHref) links.push(`<link rel="stylesheet" href="/${opts.mainCssHref.replace(/^\/+/, '')}" />`)
  links.push('<link rel="stylesheet" href="/codexrm/overlay.css" />')
  const metaExtra = [
    `<meta name="codexrm-app-version" content="${String(appVersion).replace(/"/g, '')}" />`,
    `<meta name="codexrm-client" content="1" />`,
  ]
  const classicScripts = [
    '<script src="/codexrm/capnweb-iife.js"></script>',
    '<script src="/codexrm/project-catalog.js"></script>',
    '<script src="/codexrm/model-catalog.js"></script>',
    '<script src="/codexrm/preload-shim.js"></script>',
  ].join('')

  const headInject = [...metaExtra, ...links, classicScripts].join('\n    ')
  if (/<\/head>/i.test(out)) out = out.replace(/<\/head>/i, `    ${headInject}\n  </head>`)
  else out = headInject + out

  const overlayScript = '<script type="module" src="/codexrm/overlay.js"></script>'
  if (/<\/body>/i.test(out)) out = out.replace(/<\/body>/i, `    ${overlayScript}\n  </body>`)
  else out += overlayScript
  return out
}

export function buildCapnwebIife(fnSrc) {
  const src = String(fnSrc || '').trim()
  if (src.length < 10000 || !src.includes('workers-module')) {
    throw new Error('ZG9f module source does not look like capnweb runtime')
  }
  const body = src.slice(src.indexOf('{') + 1, src.lastIndexOf('}'))
  // Anchor on the exported client factory inside ZG9f:
  // a:function(e,t,r){let s=new <Transport>(e,r),o=new <Session>(s,t,r); ... o.getRemoteMain()}
  const aIdx = body.lastIndexOf('a:function(')
  const tail = aIdx >= 0 ? body.slice(aIdx, aIdx + 600) : body.slice(-1500)
  const m = /a\s*:\s*function\s*\(\s*\w+\s*,\s*\w+\s*,\s*\w+\s*\)\s*\{\s*(?:let|var|const)\s+\w+\s*=\s*new\s+([A-Za-z_$][\w$]*)\([^)]*\)\s*,\s*\w+\s*=\s*new\s+([A-Za-z_$][\w$]*)\(/.exec(tail)
  if (!m) throw new Error('Could not locate capnweb client factory (ZG9f.a) in ZG9f module')
  const transportName = m[1]
  const sessionName = m[2]
  // Sanity-check the resolved session class owns getRemoteMain.
  const sIdx = body.indexOf(sessionName + '=class')
  const sIdx2 = body.indexOf('class ' + sessionName)
  const clsAt = sIdx >= 0 ? sIdx : sIdx2
  if (clsAt < 0 || !body.slice(clsAt, clsAt + 6000).includes('getRemoteMain')) {
    throw new Error('Resolved capnweb session class does not expose getRemoteMain')
  }

  return `(function() {
// Generated at build time from webview.asar capnweb module (unmodified runtime body).
function createCapnwebBridgeLib() {
  const m = { exports: {} };
  const req = function (id) { throw new Error("unexpected require: " + id); };
  req.d = (t, g, v) => {
    for (const key of Object.keys(g || {})) Object.defineProperty(t, key, { get: g[key], enumerable: true });
    for (const key of Object.keys(v || {})) Object.defineProperty(t, key, { value: v[key], enumerable: true });
  };
  req.r = (t) => { Object.defineProperty(t, "__esModule", { value: true }); };
  req.o = (o, p) => Object.prototype.hasOwnProperty.call(o, p);
  const fn = function(e,t,r){${body};req.__internals = { Z: ${sessionName}, K: ${transportName} };\n};
  fn(m, m.exports, req);
  const { Z, K } = req.__internals;
  if (!Z || !K) throw new Error("capnweb session classes unavailable");
  return {
    RpcTarget: m.exports.T,
    RpcPromise: m.exports.A,
    connectClient: m.exports.a,
    createHostSession(port, localMain, opts) {
      const transport = new K(port, opts);
      const session = new Z(transport, localMain, opts);
      return {
        session,
        remoteMain: session.getRemoteMain(),
        close(err) { try { transport.abort && transport.abort(err || new Error("session closed")); } catch (e) {} },
      };
    },
  };
}
globalThis.__crmCapnweb = createCapnwebBridgeLib();
})();
`
}

export function extractCapnwebModuleFromFiles(fileContents) {
  // fileContents: iterable of { path, text } — evaluate only pure __webpack_modules__ object literals via V8 compile.
  for (const { path: filePath, text } of fileContents) {
    if (!text.includes('ZG9f') || !text.includes('__webpack_modules__')) continue
    const code = text.replace(/export\s+(const|let|var)\s+/g, '') +
      '\n;globalThis.__out = typeof __webpack_modules__ !== "undefined" ? __webpack_modules__ : null;'
    const sandbox = { globalThis: {} }
    try {
      vm.runInNewContext(code, sandbox, { timeout: 8000 })
    } catch {
      continue
    }
    const mods = sandbox.globalThis.__out
    if (mods && typeof mods.ZG9f === 'function') {
      const src = mods.ZG9f.toString()
      if (src.includes('workers-module')) return { file: filePath, fnSrc: src }
    }
  }
  return null
}

function readAsarFileRange(archive, entry) {
  const base = archive.dataOffset + Number(entry.offset)
  if (!Number.isSafeInteger(entry.size) || entry.size < 0 || !Number.isSafeInteger(base) ||
      base < archive.dataOffset || base + entry.size > fs.fstatSync(archive.fd).size) {
    throw new Error('Invalid ASAR entry range')
  }
  const b = Buffer.alloc(entry.size)
  let pos = 0
  while (pos < entry.size) {
    const n = fs.readSync(archive.fd, b, pos, Math.min(entry.size - pos, 8 * 1024 * 1024), base + pos)
    if (n <= 0) throw new Error('Unexpected EOF reading ASAR entry')
    pos += n
  }
  verifyIntegrity(entry, b)
  return b
}

function walkAsarFiles(node, prefix, out) {
  if (node.files) {
    for (const [k, v] of Object.entries(node.files)) walkAsarFiles(v, prefix ? prefix + '/' + k : k, out)
  } else if (node.offset !== undefined) {
    out.push({ rel: prefix, entry: node })
  }
  return out
}

function findWebviewRoot(header) {
  if (header.files && header.files.webview && header.files.webview.files) return header.files.webview.files
  return header.files
}

function findMainCssRel(files) {
  const cssFiles = files
    .filter(f => f.rel.startsWith('assets/') && !f.rel.slice('assets/'.length).includes('/') && f.rel.endsWith('.css'))
    .sort((a, b) => (b.entry.size || 0) - (a.entry.size || 0))
  return cssFiles.length ? cssFiles[0].rel : 'assets/c1686baad7bb.css'
}

function findAppVersion(resourcesDir) {
  const candidates = [path.join(resourcesDir, 'app.asar')]
  for (const c of candidates) {
    try {
      const a = openAsar(c)
      try {
        const files = walkAsarFiles({ files: a.header.files }, '', [])
        const pkgEntry = files.find(f => f.rel === 'package.json')
        if (pkgEntry) {
          const raw = readAsarFileRange(a, pkgEntry.entry)
          const pkg = JSON.parse(raw.toString('utf8'))
          if (pkg.version) return String(pkg.version)
        }
      } finally {
        a.close()
      }
    } catch {
      // optional metadata
    }
  }
  return '26.1218.102019'
}

function findChunkFilesForCapnweb(archive, files) {
  // Read only chunks likely containing ZG9f (match id token), sorted by size ascending.
  const candidates = files.filter(f => f.rel.endsWith('.js') && f.entry.size < 22000000 && /\/async\/|assets\/\d+\./.test(f.rel))
  candidates.sort((a, b) => (a.entry.size || 0) - (b.entry.size || 0))
  const matching = []
  for (const f of candidates) {
    // Quick raw scan before decoding full string.
    const buf = readAsarFileRange(archive, f.entry)
    if (buf.includes('ZG9f:(function') || buf.includes('"ZG9f":') || buf.includes('ZG9f:function') || buf.includes(',ZG9f:')) {
      matching.push({ path: f.rel, text: buf.toString('utf8') })
    }
  }
  return matching
}

export function copyRepoShimFiles(shimSrcDir, destDir) {
  fs.mkdirSync(destDir, { recursive: true })
  const names = ['preload-shim.js', 'overlay.js', 'overlay.css']
  for (const helper of ['model-catalog.js', 'project-catalog.js']) {
    if (fs.existsSync(path.join(shimSrcDir, helper))) names.unshift(helper)
  }
  for (const name of names) {
    fs.copyFileSync(path.join(shimSrcDir, name), path.join(destDir, name))
  }
  // Bundled notification sounds from the repository's own desktop assets.
  const audioOut = path.join(destDir, 'audio')
  fs.mkdirSync(audioOut, { recursive: true })
  const audioSrc = path.join(REPO_ROOT, 'desktop', 'web', 'assets', 'audio')
  for (const wav of ['start.wav', 'done.wav', 'fail.wav', 'codex-notification.wav']) {
    const p = path.join(audioSrc, wav)
    if (fs.existsSync(p)) fs.copyFileSync(p, path.join(audioOut, wav))
  }
}

export function patchRendererChunkForRemoteClient(text) {
  if (typeof text !== 'string' || text.indexOf('Desktop host did not provide its AppServerManager service') === -1) {
    return text
  }
  // Enable Codex's native in-process AppServerManager (sw) in this webview bundle so it uses
  // appServices.appServer (our remote bridge) instead of requiring Electron main's external sw.
  const flagAnchor = 'function Y(){return!1}function Q(e,t){let{port1:n,port2:i}'
  const mapAnchor = 'n.set(cH,i,r)'
  if (text.split(flagAnchor).length - 1 !== 1) {
    throw new Error('Renderer AppServerManager feature flag anchor missing or ambiguous')
  }
  if (text.split(mapAnchor).length - 1 !== 1) {
    throw new Error('Renderer AppServerManager registry anchor missing or ambiguous')
  }
  // The renderer uses its RPC adapter for conversation opening, hydration and
  // the turn coordinator. The internal manager alone lacks these methods.
  const hasAdapter = text.includes('class s2 extends p.T') && text.includes('new s2(()=>')
  if (!hasAdapter && text.includes('class sw extends p.T')) {
    throw new Error('Renderer conversation RPC adapter anchor missing')
  }
  const adapter = hasAdapter ? 'new s2(()=>r,"client",globalThis.CodexRM.accountOwner())' : 'r'
  let out = text.replace(flagAnchor, 'function Y(){return!0}function Q(e,t){let{port1:n,port2:i}')
  out = out.replace(mapAnchor,
    '(n.set(cH,i,r),globalThis.__crmSwManagers=globalThis.__crmSwManagers||Object.create(null),globalThis.__crmSwManagers[i]=' + adapter + ')')
  return out
}

export function patchMessagingRoomViewChunk(text) {
  if (typeof text !== 'string' || !text.includes('restricted.aeonMessaging.loadError')) return text
  const pattern = /errorFallback:\(0,[A-Za-z_$][\w$]*\.jsx\)\([A-Za-z_$][\w$]*\.[A-Za-z_$][\w$]*,\{className:"h-full",children:\(0,[A-Za-z_$][\w$]*\.jsx\)\([A-Za-z_$][\w$]*\.s,\{id:"restricted\.aeonMessaging\.loadError",defaultMessage:"[^"]*"\}\)\}\)/
  const out = text.replace(pattern, 'errorFallback:null')
  if (out === text) throw new Error('MessagingRoomView load-error fallback anchor missing or ambiguous')
  return out
}

export function patchI18nChunk(text) {
  if (typeof text !== 'string' || !text.includes('"72216192"') || !text.includes('"enable_i18n"') || !text.includes('"locale_source"')) {
    return text
  }
  const enabledAnchor = /\(\s*[A-Za-z_$][\w$]*\?\.get\(\s*"enable_i18n"\s*,\s*!0\s*\)\s*\?\?\s*!0\s*\)|[A-Za-z_$][\w$]*\?\.get\(\s*"enable_i18n"\s*,\s*!0\s*\)/g
  const disabledPattern = /[A-Za-z_$][\w$]*\?\.get\(\s*"enable_i18n"\s*,\s*!1\s*\)/g
  const disabledMatches = [...text.matchAll(disabledPattern)]
  const enabledMatches = [...text.matchAll(enabledAnchor)]
  if (disabledMatches.length + enabledMatches.length !== 1) {
    throw new Error('i18n enable_i18n anchor missing or ambiguous')
  }
  return disabledMatches.length === 1
    ? text.replace(disabledPattern, '!0')
    : text.replace(enabledAnchor, '!0')
}

export function extractWebviewTree(archive, outDir, opts = {}) {
  const webRoot = findWebviewRoot(archive.header)
  const files = walkAsarFiles({ files: webRoot }, '', [])
  const mainCssRel = findMainCssRel(files)
  const appVersion = opts.appVersion || '26.1218.102019'

  fs.mkdirSync(outDir, { recursive: true })
  let copied = 0
  let totalBytes = 0
  let capnwebChunkMap = null
  const wantCapnweb = opts.includeCapnweb !== false
  const trimEnabled = opts.trim !== false && opts.trimOptions?.enabled !== false
  const trimOpts = opts.trimOptions ? { ...opts.trimOptions, enabled: trimEnabled } : { enabled: trimEnabled }
  const trimSummary = createTrimSummary()
  const pendingWrites = []

  for (const { rel, entry } of files) {
    if (rel === 'index.html') continue // patched below
    const dest = path.join(outDir, rel.split('/').join(path.sep))
    if (!withinBase(outDir, dest)) throw new Error('Unsafe path in ASAR: ' + rel)

    // Validate the original bytes before decoding, patching, trimming or writing any entry.
    let bytes = readAsarFileRange(archive, entry)
    if (trimEnabled) {
      const decision = classifyWebviewAsset(rel, trimOpts)
      recordTrimDecision(trimSummary, rel, entry.size || bytes.length, decision)
      if (decision.trim) continue
    }
    if (rel.endsWith('.js')) {
      let text = bytes.toString('utf8')
      if (wantCapnweb && rel.startsWith('assets/') &&
          text.includes('Desktop host did not provide its AppServerManager service')) {
        text = patchRendererChunkForRemoteClient(text)
      }
      if (text.includes('AeonMessagingRoomView') && text.includes('restricted.aeonMessaging.loadError')) {
        text = patchMessagingRoomViewChunk(text)
      }
      if (text.includes('"72216192"') && text.includes('"enable_i18n"') && text.includes('"locale_source"')) {
        text = patchI18nChunk(text)
      }
      bytes = Buffer.from(text)
    }
    if (wantCapnweb && !capnwebChunkMap && rel.endsWith('.js') && bytes.includes('__webpack_modules__') &&
        (bytes.includes('ZG9f:(function') || bytes.includes('ZG9f:function') || bytes.includes('"ZG9f":'))) {
      capnwebChunkMap = { path: rel, text: bytes.toString('utf8') }
    }
    pendingWrites.push({ dest, bytes })
    copied++
    totalBytes += entry.size || 0
  }

  const rawIndexEntry = files.find(f => f.rel === 'index.html')
  if (!rawIndexEntry) throw new Error('Missing ASAR index.html')
  let indexHtml = readAsarFileRange(archive, rawIndexEntry.entry).toString('utf8')
  indexHtml = patchIndexHtml(indexHtml, { mainCssHref: mainCssRel, appVersion })
  pendingWrites.push({ dest: path.join(outDir, 'index.html'), bytes: Buffer.from(indexHtml) })
  copied++
  totalBytes += Buffer.byteLength(indexHtml)

  const bridgeDir = path.join(outDir, 'codexrm')
  fs.mkdirSync(bridgeDir, { recursive: true })

  if (wantCapnweb) {
    let found = capnwebChunkMap ? extractCapnwebModuleFromFiles([capnwebChunkMap]) : null
    if (!found) {
      const extra = findChunkFilesForCapnweb(archive, files)
      found = extractCapnwebModuleFromFiles(extra)
    }
    if (!found) throw new Error('Could not locate capnweb module ZG9f in webview.asar chunks')
    const iife = buildCapnwebIife(found.fnSrc)
    pendingWrites.push({ dest: path.join(bridgeDir, 'capnweb-iife.js'), bytes: Buffer.from(iife) })
  }

  const shimSrcDir = opts.shimSrcDir || path.join(REPO_ROOT, 'desktop', 'shim')
  const hasPreload = fs.existsSync(path.join(shimSrcDir, 'preload-shim.js'))
  if (hasPreload && !fs.existsSync(path.join(shimSrcDir, 'project-catalog.js'))) {
    throw new Error(`Missing project-catalog.js required by preload-shim.js in ${shimSrcDir}`)
  }
  if (hasPreload && !fs.existsSync(path.join(shimSrcDir, 'model-catalog.js'))) {
    throw new Error(`Missing model-catalog.js required by preload-shim.js in ${shimSrcDir}`)
  }

  for (const { dest, bytes } of pendingWrites) {
    fs.mkdirSync(path.dirname(dest), { recursive: true })
    fs.writeFileSync(dest, bytes)
  }

  if (hasPreload) copyRepoShimFiles(shimSrcDir, bridgeDir)

  const trimStats = trimEnabled ? finalizeTrimSummary(trimSummary) : null
  const manifest = {
    format: 1,
    appVersion,
    mainCss: mainCssRel,
    fileCount: copied,
    totalBytes,
    csp: DEFAULT_CSP,
    ...(trimStats ? { trim: trimStats } : {}),
  }
  fs.writeFileSync(path.join(outDir, 'codexrm-manifest.json'), JSON.stringify(manifest, null, 2), 'utf8')
  return manifest
}

function withinBase(base, target) {
  const rel = path.relative(base, target)
  return rel === '' || (!rel.startsWith('..') && !path.isAbsolute(rel))
}

export function extractWebviewAsar(asarPath, outDir, opts = {}) {
  const archive = openAsar(asarPath)
  try {
    const appVersion = opts.appVersion || findAppVersion(path.dirname(asarPath))
    return extractWebviewTree(archive, outDir, { ...opts, appVersion })
  } finally {
    archive.close()
  }
}

export function findDefaultAsar() {
  if (process.env.CODEXRM_CODEX_ASAR && fs.existsSync(process.env.CODEXRM_CODEX_ASAR)) {
    return process.env.CODEXRM_CODEX_ASAR
  }
  if (process.env.CODEXRM_CODEX_RESOURCES) {
    const p = path.join(process.env.CODEXRM_CODEX_RESOURCES, 'webview.asar')
    if (fs.existsSync(p)) return p
  }
  const roots = [
    'E:/code/输入预测/runtime',
    path.join(osHome(), 'AppData', 'Local'),
    'C:/Program Files/WindowsApps',
  ]
  for (const r of roots) {
    try {
      const entries = fs.readdirSync(r, { withFileTypes: true })
        .filter(e => e.isDirectory() && /^OpenAI\.Codex_/i.test(e.name))
        .map(e => e.name)
        .sort()
        .reverse()
      for (const name of entries) {
        const p = path.join(r, name, 'app', 'resources', 'webview.asar')
        if (fs.existsSync(p)) return p
      }
    } catch {
      // ignore unreadable roots
    }
  }
  return ''
}

function osHome() {
  return process.env.USERPROFILE || process.env.HOME || ''
}

function parseArgs(argv) {
  const out = { positional: [] }
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i]
    if (a.startsWith('--')) {
      const key = a.slice(2)
      const next = argv[i + 1]
      if (next && !next.startsWith('--')) {
        out[key] = next
        i++
      } else {
        out[key] = true
      }
    } else {
      out.positional.push(a)
    }
  }
  return out
}

function main() {
  const args = parseArgs(process.argv.slice(2))
  const asar = args.asar || args.positional[0] || findDefaultAsar()
  if (!asar || !fs.existsSync(asar)) {
    throw new Error('webview.asar not found. Pass --asar <path> or set CODEXRM_CODEX_ASAR / CODEXRM_CODEX_RESOURCES.')
  }
  const outDir = path.resolve(args.out || args.positional[1] || path.join(REPO_ROOT, 'build', 'bin', 'desktop', 'webview'))
  const trimEnabled = !args['no-trim']
  const trimOptions = args['hero-videos'] ? { enabled: trimEnabled, trimHeroVideos: true } : { enabled: trimEnabled }
  const start = Date.now()
  const manifest = extractWebviewAsar(asar, outDir, { trim: trimEnabled, trimOptions })
  process.stdout.write(JSON.stringify({
    ok: true,
    outDir,
    fileCount: manifest.fileCount,
    totalBytes: manifest.totalBytes,
    ...(manifest.trim ? {
      trimmedFiles: manifest.trim.trimmedFiles,
      savedMiB: manifest.trim.savedMiB,
      savedPercent: manifest.trim.savedPercent,
    } : {}),
    appVersion: manifest.appVersion,
    mainCss: manifest.mainCss,
    elapsedMs: Date.now() - start,
  }) + '\n')
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main()
  } catch (err) {
    process.stderr.write(String(err && err.stack ? err.stack : err) + '\n')
    process.exit(1)
  }
}
