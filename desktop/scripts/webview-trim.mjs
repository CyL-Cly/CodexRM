import { lstatSync, readdirSync } from 'node:fs'
import { join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

export const DEFAULT_TRIM_OPTIONS = Object.freeze({
  enabled: true,
  trimLocales: true,
  keepLocales: Object.freeze(['zh-CN', 'zh-HK', 'zh-TW', 'en', 'en-US']),
  trimOrbitCharacters: true,
  trimBusinessUpgrade: true,
  trimUnusedVideos: true,
  trimDemoVideos: true,
  trimHeroVideos: false,
})

const LOCALE_PREFIX = 'assets/locales/'
const HEX_HASH = /^[0-9a-f]+$/i
const PROTECTED_PREFIXES = ['codexrm/', 'licenses/', 'apps/', 'images/']

export function normalizeAssetPath(relPath) {
  if (typeof relPath !== 'string' || !relPath || relPath.includes('\0')) return ''

  const path = relPath
    .replaceAll('\\', '/')
    .replace(/^(?:\.\/|\/)+/, '')
    .replace(/\/{2,}/g, '/')
  return path.split('/').includes('..') ? '' : path
}

function keep(path, category = 'keep') {
  return { trim: false, reason: null, category, path }
}

function trim(path, reason, category = reason) {
  return { trim: true, reason, category, path }
}

function localeLookup(locales) {
  const codes = new Map()
  for (const value of locales) {
    if (typeof value !== 'string') continue
    const code = value.trim()
    const key = code.toLowerCase()
    if (code && !codes.has(key)) codes.set(key, code)
  }
  return codes
}

function classifyLocale(path, keepLocales) {
  const base = path.slice(LOCALE_PREFIX.length)
  if (base.includes('/')) return keep(path, 'locale-other')
  if (/^[^.]+\.[0-9a-f]+\.json\.codex-gzip$/i.test(base)) return keep(path, 'locale-index')

  const parts = base.toLowerCase().split('.')
  const [lang, name, firstHash, secondHash, format, compression] = parts
  if (
    parts.length !== 6 || !lang || !name ||
    !HEX_HASH.test(firstHash) || !HEX_HASH.test(secondHash) ||
    format !== 'json' || compression !== 'codex-gzip'
  ) {
    return keep(path, 'locale-other')
  }

  const locales = Array.isArray(keepLocales) ? keepLocales : DEFAULT_TRIM_OPTIONS.keepLocales
  return localeLookup(locales).has(lang) ? keep(path, 'locale-keep') : trim(path, 'unused-locale', 'locales')
}

export function classifyWebviewAsset(relPath, options = {}) {
  const path = normalizeAssetPath(relPath)
  if (!path) return keep('', null)

  const opts = { ...DEFAULT_TRIM_OPTIONS, ...options }
  if (!opts.enabled) return keep(path, null)
  if (
    path === 'index.html' || path === 'codexrm-manifest.json' ||
    PROTECTED_PREFIXES.some(prefix => path.startsWith(prefix))
  ) {
    return keep(path, 'protected')
  }

  if (opts.trimLocales === true && path.toLowerCase().startsWith(LOCALE_PREFIX)) {
    return classifyLocale(path, opts.keepLocales)
  }
  if (opts.trimOrbitCharacters === true && /^assets\/orbit-character-[^/]+\//i.test(path)) {
    return trim(path, 'orbit-character')
  }
  if (opts.trimBusinessUpgrade === true && /^assets\/business-upgrade\//i.test(path)) {
    return trim(path, 'business-upgrade')
  }
  if (opts.trimUnusedVideos === true && /^assets\/agent-live\.[^/]+\.mp4$/i.test(path)) {
    return trim(path, 'unused-video', 'videos')
  }
  if (opts.trimDemoVideos === true && /^assets\/appshot-demo\.[^/]+\.mp4$/i.test(path)) {
    return trim(path, 'demo-video', 'videos')
  }
  if (opts.trimHeroVideos === true && /^assets\/codex-home-hero-(?:light|dark)\.[^/]+\.mp4$/i.test(path)) {
    return trim(path, 'hero-video', 'videos')
  }
  return keep(path)
}

export function shouldTrimWebviewAsset(relPath, options = {}) {
  return classifyWebviewAsset(relPath, options).trim
}

export function createTrimSummary() {
  return {
    keptFiles: 0,
    keptBytes: 0,
    trimmedFiles: 0,
    trimmedBytes: 0,
    byCategory: Object.create(null),
  }
}

export function recordTrimDecision(summary, relPath, sizeBytes, decision) {
  const { trim: isTrimmed, category } = decision ?? classifyWebviewAsset(relPath)
  const bytes = Number.isFinite(sizeBytes) && sizeBytes >= 0 ? sizeBytes : 0
  if (isTrimmed) {
    summary.trimmedFiles++
    summary.trimmedBytes += bytes
  } else {
    summary.keptFiles++
    summary.keptBytes += bytes
  }

  const fallback = isTrimmed ? 'trimmed' : 'keep'
  const key = typeof category === 'string' && category.length > 0 ? category : fallback
  const { byCategory } = summary
  if (!Object.hasOwn(byCategory, key)) byCategory[key] = { files: 0, bytes: 0 }
  byCategory[key].files++
  byCategory[key].bytes += bytes
}

export function finalizeTrimSummary(summary) {
  const { keptFiles, keptBytes, trimmedFiles, trimmedBytes } = summary
  const totalBytes = keptBytes + trimmedBytes
  const byCategory = Object.create(null)
  for (const [category, counts] of Object.entries(summary.byCategory)) {
    byCategory[category] = Object.freeze({ ...counts })
  }

  return Object.freeze({
    totalFiles: keptFiles + trimmedFiles,
    totalBytes,
    keptFiles,
    keptBytes,
    trimmedFiles,
    trimmedBytes,
    savedMiB: Number((trimmedBytes / (1024 * 1024)).toFixed(2)),
    savedPercent: totalBytes === 0 ? 0 : Number((trimmedBytes / totalBytes * 100).toFixed(2)),
    byCategory: Object.freeze(byCategory),
  })
}

export function formatTrimSummary(summary) {
  const stats = Object.hasOwn(summary, 'savedMiB') ? summary : finalizeTrimSummary(summary)
  const saved = `${stats.savedMiB.toFixed(2)} MiB（${stats.savedPercent.toFixed(2)}%）`
  return `保留 ${stats.keptFiles} 个文件，裁剪 ${stats.trimmedFiles} 个文件，节省 ${saved}`
}

export function auditWebviewDirectory(rootDir, options = {}) {
  const summary = createTrimSummary()
  const trimmedPaths = []
  const pending = [rootDir]

  while (pending.length) {
    const entry = pending.pop()
    const stat = lstatSync(entry, { throwIfNoEntry: false })
    if (!stat) throw new Error(`审计路径不存在：${entry}`)
    if (stat.isSymbolicLink()) continue
    if (stat.isDirectory()) {
      for (const name of readdirSync(entry)) pending.push(join(entry, name))
    } else if (entry === rootDir) {
      throw new Error(`审计路径不是目录：${rootDir}`)
    } else if (stat.isFile()) {
      const relPath = relative(rootDir, entry)
      const decision = classifyWebviewAsset(relPath, options)
      recordTrimDecision(summary, decision.path, stat.size, decision)
      if (decision.trim) trimmedPaths.push(decision.path)
    }
  }

  return Object.freeze({
    ...finalizeTrimSummary(summary),
    trimmedPaths: Object.freeze(trimmedPaths.sort()),
  })
}

const CLI_SWITCHES = {
  '--no-locales': { trimLocales: false },
  '--no-orbit': { trimOrbitCharacters: false },
  '--no-business-upgrade': { trimBusinessUpgrade: false },
  '--no-unused-videos': { trimUnusedVideos: false },
  '--no-demo-videos': { trimDemoVideos: false },
  '--hero-videos': { trimHeroVideos: true },
}

const CLI_HELP = `用法：node desktop/scripts/webview-trim.mjs --audit <dir> [选项]

只读审计 WebView 目录，统计预计裁剪的文件和字节，不修改任何文件。

  --audit <dir>          要审计的目录（必填）
  --no-locales           保留所有语言包
  --keep-locales <csv>   指定保留的语言，逗号分隔，例如 zh-CN,en
  --no-orbit             保留 3D 角色动画
  --no-business-upgrade  保留企业升级资源
  --no-unused-videos     保留 agent-live 视频
  --no-demo-videos       保留 appshot-demo 视频
  --hero-videos          裁剪首页浅色和深色 hero 视频
  --json                 输出 JSON 摘要和裁剪路径列表
  --help, -h             显示帮助`

export function parseTrimCliArgs(argv) {
  if (!Array.isArray(argv)) return { error: '命令行参数必须是字符串数组' }
  const parsed = { auditDir: null, options: {}, json: false, help: false }
  for (let index = 0; index < argv.length; index++) {
    const arg = argv[index]
    if (typeof arg !== 'string' || !arg.trim()) return { error: `第 ${index + 1} 个参数必须是非空字符串` }

    if (arg === '--help' || arg === '-h') {
      parsed.help = true
    } else if (arg === '--json') {
      parsed.json = true
    } else if (Object.hasOwn(CLI_SWITCHES, arg)) {
      Object.assign(parsed.options, CLI_SWITCHES[arg])
    } else if (arg === '--audit' || arg === '--keep-locales') {
      const value = argv[index + 1]
      if (typeof value !== 'string' || !value.trim() || value.startsWith('-')) {
        return { error: `${arg} 缺少${arg === '--audit' ? '目录路径' : '逗号分隔的语言列表'}` }
      }
      index++
      if (arg === '--audit') parsed.auditDir = value
      else parsed.options.keepLocales = [...localeLookup(value.split(',')).values()]
    } else {
      return { error: `未知参数：${arg}` }
    }
  }

  if (!parsed.help && !parsed.auditDir) return { error: '缺少必填参数 --audit <dir>' }
  return parsed
}

export function runTrimCli(argv, io = console) {
  const parsed = parseTrimCliArgs(argv)
  if (parsed.error) {
    io.error(`参数错误：${parsed.error}。使用 --help 查看用法。`)
    return 2
  }
  if (parsed.help) {
    io.log(CLI_HELP)
    return 0
  }

  let summary
  try {
    summary = auditWebviewDirectory(parsed.auditDir, parsed.options)
  } catch (error) {
    io.error(`审计失败：${error.message}`)
    return 1
  }
  io.log(parsed.json ? JSON.stringify(summary, null, 2) : formatTrimSummary(summary))
  return 0
}

function isMainScript() {
  if (!process.argv[1]) return false
  const script = resolve(process.argv[1])
  const modulePath = fileURLToPath(import.meta.url)
  return process.platform === 'win32'
    ? script.toLowerCase() === modulePath.toLowerCase()
    : script === modulePath
}

if (isMainScript()) process.exitCode = runTrimCli(process.argv.slice(2))
