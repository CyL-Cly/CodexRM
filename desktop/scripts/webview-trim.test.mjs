import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { basename, dirname, join, resolve } from 'node:path'
import test from 'node:test'
import {
  DEFAULT_TRIM_OPTIONS,
  auditWebviewDirectory,
  classifyWebviewAsset,
  createTrimSummary,
  finalizeTrimSummary,
  formatTrimSummary,
  normalizeAssetPath,
  parseTrimCliArgs,
  recordTrimDecision,
  runTrimCli,
  shouldTrimWebviewAsset,
} from './webview-trim.mjs'

const ORBIT = 'assets/orbit-character-0c00b3b7469cd4fd'
const INDEX = 'assets/locales/shared.0123456789abcdef.json.codex-gzip'
const ALL_ENABLED = Object.freeze({ ...DEFAULT_TRIM_OPTIONS, trimHeroVideos: true })

function localePath(language) {
  return `assets/locales/${language}.messages.0123456789abcdef.FEDCBA9876543210.json.codex-gzip`
}

function assertKept(path, category = 'keep', options) {
  assert.deepEqual(classifyWebviewAsset(path, options), { trim: false, reason: null, category, path }, path)
}

function assertTrimmed(path, reason, category = reason, options) {
  assert.deepEqual(classifyWebviewAsset(path, options), { trim: true, reason, category, path }, path)
}

test('默认开关和语言列表均冻结，不能被调用方改写', () => {
  assert.deepEqual(DEFAULT_TRIM_OPTIONS, {
    enabled: true,
    trimLocales: true,
    keepLocales: ['zh-CN', 'zh-HK', 'zh-TW', 'en', 'en-US'],
    trimOrbitCharacters: true,
    trimBusinessUpgrade: true,
    trimUnusedVideos: true,
    trimDemoVideos: true,
    trimHeroVideos: false,
  })
  assert.ok(Object.isFrozen(DEFAULT_TRIM_OPTIONS))
  assert.ok(Object.isFrozen(DEFAULT_TRIM_OPTIONS.keepLocales))
  assert.throws(() => { DEFAULT_TRIM_OPTIONS.enabled = false }, TypeError)
  assert.throws(() => DEFAULT_TRIM_OPTIONS.keepLocales.push('fr-FR'), TypeError)
})

test('归一化 Windows 分隔符、交替的前导 ./ 和 /、重复斜杠，保留大小写与合法点号', () => {
  for (const [input, expected] of [
    [String.raw`.\assets\business-upgrade\v1\paperclip.glb`, 'assets/business-upgrade/v1/paperclip.glb'],
    ['////././//./assets////async//Main.js', 'assets/async/Main.js'],
    [String.raw`\\.\./\assets\\locales///meta.json`, 'assets/locales/meta.json'],
    ['.///././', ''],
    ['assets/.hidden/..name/name..js', 'assets/.hidden/..name/name..js'],
    ['assets/dir/.../index.js', 'assets/dir/.../index.js'],
    ['assets///sub//', 'assets/sub/'],
  ]) {
    assert.equal(normalizeAssetPath(input), expected, input)
    assert.equal(normalizeAssetPath(expected), expected)
  }
})

test('非字符串、空路径、NUL 和任意位置的 .. 段一律不裁剪', () => {
  for (const input of [
    null, undefined, 123, false, {}, [], Symbol('path'), '', '///', '././', '..',
    '../assets/business-upgrade/a.glb', 'assets/business-upgrade/../index.html',
    'assets/business-upgrade/v1/..', '././../assets/agent-live.a.mp4',
    String.raw`assets\orbit-character-a\\..\a.wasm`,
    'assets/locales/fr-FR.x.aaa.bbb.json.codex-gzip\0', 'assets/business-upgrade/a\0b.glb',
  ]) {
    assert.equal(normalizeAssetPath(input), '')
    assert.deepEqual(classifyWebviewAsset(input, ALL_ENABLED), {
      trim: false, reason: null, category: null, path: '',
    })
    assert.equal(shouldTrimWebviewAsset(input, ALL_ENABLED), false)
  }
})

test('分类先归一化，返回值中的 path 也是归一化结果', () => {
  assert.deepEqual(classifyWebviewAsset(String.raw`./\./assets\\business-upgrade//file.glb`), {
    trim: true, reason: 'business-upgrade', category: 'business-upgrade', path: 'assets/business-upgrade/file.glb',
  })
  assert.deepEqual(classifyWebviewAsset('///./codexrm//bridge.js'), {
    trim: false, reason: null, category: 'protected', path: 'codexrm/bridge.js',
  })
})

test('所有开关开启时，绝对保护文件与前缀仍优先，前缀不匹配近似名称', () => {
  for (const path of [
    'codexrm/audio/demo.mp4', 'codexrm/audio/ping.wav', 'codexrm/bridge.js', 'index.html',
    'codexrm-manifest.json', 'licenses/license.txt', 'apps/assets/agent-live.a.mp4',
    'images/assets/business-upgrade/v1/model.glb', `codexrm/${localePath('ar')}`,
  ]) {
    assertKept(path, 'protected', ALL_ENABLED)
  }
  for (const path of ['codexrm-old/bridge.js', 'images2/poster.png', 'index.html.bak', 'appstore/a']) {
    assertKept(path)
  }
})

test('四段共享索引保留不同哈希和大小写，即使语言白名单为空', () => {
  for (const path of [INDEX, 'assets/locales/common.ABCDEF9876543210.json.codex-gzip', 'assets/locales/shared.f.JSON.CODEX-GZIP']) {
    assertKept(path, 'locale-index')
    assertKept(path, 'locale-index', { keepLocales: [] })
  }
})

test('六段语言包按完整语言码匹配，默认中英文及其大小写变体均保留', () => {
  for (const language of ['zh-CN', 'zh-HK', 'zh-TW', 'en', 'en-US', 'ZH-cn', 'zH-Hk', 'Zh-tW', 'EN', 'En-uS']) {
    assertKept(localePath(language), 'locale-keep')
  }
})

test('其它六段语言包按 unused-locale 裁剪，支持短哈希、长哈希和混合大小写', () => {
  for (const language of ['ja-JP', 'fr-FR', 'de-DE', 'hi-Latn', 'es-419', 'ar', 'tl', 'en-GB', 'zh']) {
    assertTrimmed(localePath(language), 'unused-locale', 'locales')
  }
  assertTrimmed('assets/locales/fr-FR.x.aaa.bbb.json.codex-gzip', 'unused-locale', 'locales')
  assertTrimmed('assets/locales/AR.x.F.0123456789ABCDEF0.JSON.CODEX-GZIP', 'unused-locale', 'locales')
})

test('自定义 keepLocales 替换而非追加默认值，忽略非字符串项', () => {
  const options = { keepLocales: [null, 42, {}, false, 'ZH-cn', 'zh-CN'] }
  assertKept(localePath('zh-CN'), 'locale-keep', options)
  assertTrimmed(localePath('zh-TW'), 'unused-locale', 'locales', { keepLocales: ['zh-CN'] })
  assertTrimmed(localePath('en'), 'unused-locale', 'locales', options)
  assertTrimmed(localePath('zh-CN'), 'unused-locale', 'locales', { keepLocales: [] })
  assertKept(localePath('en-US'), 'locale-keep', { keepLocales: null })
  assertKept(localePath('en'), 'locale-keep', { keepLocales: 'ar' })
})

test('未知元信息、子目录、段数不符、空段、非法哈希或后缀均保留', () => {
  for (const base of [
    'meta.json', 'manifest.json', 'sub/foo.json.codex-gzip', 'sub/index.123.json.codex-gzip',
    'sub/fr-FR.x.aaa.bbb.json.codex-gzip', 'index.not-hex.json.codex-gzip',
    'fr-FR.x.aaa.json.codex-gzip', 'fr-FR.x.extra.aaa.bbb.json.codex-gzip',
    '.x.aaa.bbb.json.codex-gzip', 'fr-FR..aaa.bbb.json.codex-gzip',
    'fr-FR.x..bbb.json.codex-gzip', 'fr-FR.x.aaa..json.codex-gzip',
    'fr-FR.x.aag.bbb.json.codex-gzip', 'fr-FR.x.aaa.b-b.json.codex-gzip',
    'fr-FR.x.aaa.bbb.txt.codex-gzip', 'fr-FR.x.aaa.bbb.json.gz', 'fr-FR.x.aaa.bbb.json.codex-gzip.bak',
  ]) {
    assertKept(`assets/locales/${base}`, 'locale-other')
  }
  assertKept('assets/locales-old/fr-FR.x.aaa.bbb.json.codex-gzip')
})

test('orbit-character 整树裁剪，包括一般会保留的扩展名，且要求完整目录边界', () => {
  for (const file of ['main.wasm', 'scene.data', 'config.json', 'sub/mesh.glb', 'sub/img.webp', 'sub/lib.js']) {
    assertTrimmed(`${ORBIT}/${file}`, 'orbit-character')
  }
  assertTrimmed('ASSETS/ORBIT-CHARACTER-Foo/nested/x.png', 'orbit-character')
  for (const path of [
    'assets/orbit-character/a.wasm', 'assets/orbit-character-/a.wasm', 'assets/orbit-characterxyz/main.data',
    'assets/async/orbit-character-x.js', 'assets/async/orbit-character-x/main.js', `${ORBIT}.js`,
  ]) {
    assertKept(path)
  }
})

test('business-upgrade 只裁完整子树，不影响同名 JS 和相似前缀', () => {
  for (const file of ['v1/paperclip.glb', 'v1/security/dot_alfred.glb', 'img.png', 'v1/img.webp', 'theme.css', 'ui.svg']) {
    assertTrimmed(`assets/business-upgrade/${file}`, 'business-upgrade')
  }
  assertTrimmed('Assets/BUSINESS-UPGRADE/v1/data.json', 'business-upgrade')
  for (const path of [
    'assets/business-upgrade-note.js', 'assets/business-upgrade', 'assets/business-upgrade-v2/v1/model.glb',
    'assets/async/business-upgrade/main.js', 'other/assets/business-upgrade/v1/model.glb',
  ]) {
    assertKept(path)
  }
})

test('普通文件名与裁剪目录同名时保留，只有后接路径分隔符才匹配子树', () => {
  for (const [path, reason] of [
    ['assets/orbit-character-abc', 'orbit-character'],
    ['assets/business-upgrade', 'business-upgrade'],
  ]) {
    assertKept(path, 'keep', ALL_ENABLED)
    assertTrimmed(`${path}/model.glb`, reason)
    assert.equal(shouldTrimWebviewAsset(`./${path}\\model.glb`), true)
  }
})

test('混合大小写语言目录、索引和 MP4 匹配一致，保留返回路径的原始大小写', () => {
  const french = 'Assets/Locales/Fr-fR.x.aa.BB.JSON.CODEX-GZIP'
  assertTrimmed(french, 'unused-locale', 'locales')
  assertKept(french, 'keep', { trimLocales: false })
  assertKept('ASSETS/Locales/eN-us.x.a.b.json.codex-gzip', 'locale-keep')
  assertKept('Assets/LOCALES/Index.abc.JSON.CODEX-GZIP', 'locale-index')
  assertKept('Assets/Locales/Sub/Fr-FR.x.a.b.json.codex-gzip', 'locale-other')
  assertTrimmed('Assets/Agent-Live.a.MP4', 'unused-video', 'videos')
  assertTrimmed('Assets/APPSHOT-DEMO.b.MP4', 'demo-video', 'videos')
  const hero = 'Assets/Codex-Home-Hero-DARK.c.MP4'
  assertKept(hero)
  assertTrimmed(hero, 'hero-video', 'videos', ALL_ENABLED)
})

test('语言白名单去空白、忽略空项和重复项，不修改传入列表', () => {
  const keepLocales = Object.freeze(['  FR-fr ', '', 'fr-FR', ' \t ', null, ' zh-CN\n', 'ZH-CN'])
  const options = Object.freeze({ keepLocales })
  assertKept(localePath('fr-FR'), 'locale-keep', options)
  assertKept(localePath('zh-cn'), 'locale-keep', options)
  assertTrimmed(localePath('en'), 'unused-locale', 'locales', options)
  assertTrimmed(localePath('en'), 'unused-locale', 'locales', { keepLocales: ['', ' ', false] })
  assert.equal(keepLocales[0], '  FR-fr ')
})

test('根目录视频按类型给出原因，浅色和深色 hero 均需显式开启', () => {
  assertTrimmed('assets/agent-live.aa12.mp4', 'unused-video', 'videos')
  assertTrimmed('assets/appshot-demo.bb34.mp4', 'demo-video', 'videos')
  assertTrimmed('ASSETS/AGENT-LIVE.HASH.MP4', 'unused-video', 'videos')
  assertTrimmed('assets/Appshot-Demo.v1.abc.Mp4', 'demo-video', 'videos')
  for (const theme of ['light', 'dark']) {
    const path = `assets/codex-home-hero-${theme}.cc56.mp4`
    assertKept(path)
    assertTrimmed(path, 'hero-video', 'videos', { trimHeroVideos: true })
  }
})

test('视频规则不跨目录、不接受无哈希或错误前后缀、不裁无关 MP4', () => {
  for (const path of [
    'assets/custom-demo.mp4', 'assets/agent-live.mp4', 'assets/appshot-demo..mp4',
    'assets/codex-home-hero-blue.x.mp4', 'assets/codex-home-hero-light.mp4',
    'assets/sub/agent-live.a.mp4', 'assets/appshot-demo.a/b.mp4', 'assets/codex-home-hero-dark.a/b.mp4',
    'assets/agent-live.x.webm', 'assets/agent-live.x.mp4.json', 'assets/not-appshot-demo.x.mp4',
    'agent-live.x.mp4', 'other/assets/appshot-demo.hash.mp4',
  ]) {
    assertKept(path, 'keep', ALL_ENABLED)
  }
})

test('脚本、样式、字典、字体、普通 WASM 和其它静态资源默认保留', () => {
  for (const path of [
    'assets/spell.dict', 'assets/DocumentFormat.OpenXml.w63bngdn6h.wasm', 'assets/Walnut.8ahi88l5nm.wasm',
    'assets/async/main.js', 'assets/main.js', 'assets/core.mjs', 'assets/helpers.cjs', 'assets/main.css',
    'assets/panel.html', 'assets/settings.json', 'assets/brand.woff', 'assets/brand.woff2', 'assets/logo.svg',
    'assets/hoots-spritesheet-v8.8626efc137.webp', 'assets/other/scene.glb', 'assets/unknown.bin',
  ]) {
    assertKept(path, 'keep', ALL_ENABLED)
  }
})

const SWITCH_CASES = [
  ['trimLocales', localePath('de-DE')],
  ['trimOrbitCharacters', `${ORBIT}/files/blob.data`],
  ['trimBusinessUpgrade', 'assets/business-upgrade/model.glb'],
  ['trimUnusedVideos', 'assets/agent-live.a.mp4'],
  ['trimDemoVideos', 'assets/appshot-demo.b.mp4'],
  ['trimHeroVideos', 'assets/codex-home-hero-dark.c.mp4'],
]

test('总开关优先于保护和所有裁剪分支，仍返回归一化路径', () => {
  const options = { ...ALL_ENABLED, enabled: false }
  for (const [, path] of SWITCH_CASES) assertKept(path, null, options)
  assertKept('index.html', null, options)
  assertKept(INDEX, null, options)
  assert.deepEqual(classifyWebviewAsset('./assets//agent-live.x.mp4', options), {
    trim: false, reason: null, category: null, path: 'assets/agent-live.x.mp4',
  })
})

test('逐个关闭单项只影响对应规则，非布尔真值也不启用裁剪', () => {
  for (const [disabled, candidate] of SWITCH_CASES) {
    const options = { ...ALL_ENABLED, [disabled]: false }
    assertKept(candidate, 'keep', options)
    assertKept(candidate, 'keep', { ...ALL_ENABLED, [disabled]: 1 })
    for (const [flag, path] of SWITCH_CASES) {
      assert.equal(shouldTrimWebviewAsset(path, options), flag !== disabled, `${disabled}: ${path}`)
    }
  }
  assertKept(INDEX, 'keep', { trimLocales: false })
})

test('extract 调用契约：严格布尔结果，不改写或缓存调用方的选项和数组', () => {
  const options = Object.freeze({ keepLocales: Object.freeze(['Fr-FR']), trimHeroVideos: true })
  assert.equal(shouldTrimWebviewAsset(localePath('FR-fr'), options), false)
  assert.equal(shouldTrimWebviewAsset(localePath('zh-CN'), options), true)
  assert.equal(shouldTrimWebviewAsset('assets/codex-home-hero-light.aaa.mp4', options), true)
  assert.deepEqual(options, { keepLocales: ['Fr-FR'], trimHeroVideos: true })

  const mutable = { keepLocales: ['ar'] }
  assert.equal(shouldTrimWebviewAsset(localePath('ar'), mutable), false)
  mutable.keepLocales.length = 0
  assert.equal(shouldTrimWebviewAsset(localePath('ar'), mutable), true)
  assert.equal(shouldTrimWebviewAsset(localePath('zh-CN')), false)
})

test('初始统计为空，各次创建互不共享，空集合的节省比例为零', () => {
  const summary = createTrimSummary()
  assert.notEqual(summary.byCategory, createTrimSummary().byCategory)
  assert.deepEqual({ ...summary, byCategory: { ...summary.byCategory } }, {
    keptFiles: 0, keptBytes: 0, trimmedFiles: 0, trimmedBytes: 0, byCategory: {},
  })
  const result = finalizeTrimSummary(summary)
  assert.equal(result.totalFiles, 0)
  assert.equal(result.totalBytes, 0)
  assert.equal(result.savedMiB, 0)
  assert.equal(result.savedPercent, 0)
  assert.equal(formatTrimSummary(result), '保留 0 个文件，裁剪 0 个文件，节省 0.00 MiB（0.00%）')
})

test('保留与裁剪的文件数、精确字节和分类总和一致，MiB 与百分比保留两位小数', () => {
  const summary = createTrimSummary()
  for (const [path, size] of [
    ['assets/main.js', 1_600_000], ['assets/agent-live.a.mp4', 1_300_000], ['assets/appshot-demo.b.mp4', 100_000],
  ]) {
    recordTrimDecision(summary, path, size, classifyWebviewAsset(path))
  }
  const result = finalizeTrimSummary(summary)
  assert.deepEqual({ ...result, byCategory: { ...result.byCategory } }, {
    totalFiles: 3,
    totalBytes: 3_000_000,
    keptFiles: 1,
    keptBytes: 1_600_000,
    trimmedFiles: 2,
    trimmedBytes: 1_400_000,
    savedMiB: 1.34,
    savedPercent: 46.67,
    byCategory: { keep: { files: 1, bytes: 1_600_000 }, videos: { files: 2, bytes: 1_400_000 } },
  })
  const expected = '保留 1 个文件，裁剪 2 个文件，节省 1.34 MiB（46.67%）'
  assert.equal(formatTrimSummary(result), expected)
  assert.equal(formatTrimSummary(summary), expected)
})

test('统计快照逐层只读，继续记录不会改写之前的分类或总计', () => {
  const summary = createTrimSummary()
  const path = 'assets/agent-live.a.mp4'
  const decision = classifyWebviewAsset(path)
  recordTrimDecision(summary, path, 1_048_576, decision)
  const first = finalizeTrimSummary(summary)
  assert.ok(Object.isFrozen(first))
  assert.ok(Object.isFrozen(first.byCategory))
  assert.ok(Object.isFrozen(first.byCategory.videos))
  assert.throws(() => { first.byCategory.videos.bytes = 0 }, TypeError)
  recordTrimDecision(summary, path, 20, decision)
  recordTrimDecision(summary, 'index.html', 10, classifyWebviewAsset('index.html'))
  assert.equal(first.totalFiles, 1)
  assert.equal(first.savedMiB, 1)
  assert.equal(first.savedPercent, 100)
  assert.deepEqual({ ...first.byCategory }, { videos: { files: 1, bytes: 1_048_576 } })
  assert.equal(finalizeTrimSummary(summary).totalBytes, 1_048_606)
})

test('异常大小仍计文件数但不计字节，非空零字节集合不产生 NaN', () => {
  const summary = createTrimSummary()
  const invalidSizes = [-10, NaN, Infinity, -Infinity, '30', null, undefined]
  for (const size of invalidSizes) {
    for (const path of ['index.html', localePath('fr-FR')]) {
      recordTrimDecision(summary, path, size, classifyWebviewAsset(path))
    }
  }
  const result = finalizeTrimSummary(summary)
  assert.equal(result.keptFiles, invalidSizes.length)
  assert.equal(result.trimmedFiles, invalidSizes.length)
  assert.equal(result.keptBytes, 0)
  assert.equal(result.trimmedBytes, 0)
  assert.equal(result.savedPercent, 0)
  assert.equal(result.savedMiB, 0)
  assert.deepEqual(result.byCategory.protected, { files: invalidSizes.length, bytes: 0 })
  assert.deepEqual(result.byCategory.locales, { files: invalidSizes.length, bytes: 0 })
})

test('原型同名分类按自有键累计，不改动原型，空分类归入保留项', () => {
  const summary = createTrimSummary()
  const prototype = Object.getPrototypeOf(summary.byCategory)
  const categories = ['__proto__', 'constructor', 'toString', 'hasOwnProperty']
  for (const category of categories) {
    recordTrimDecision(summary, 'one', 3, { trim: false, category })
    recordTrimDecision(summary, 'two', 4, { trim: false, category })
  }
  recordTrimDecision(summary, null, 5, classifyWebviewAsset(null))
  const result = finalizeTrimSummary(summary)
  assert.equal(Object.getPrototypeOf(summary.byCategory), prototype)
  for (const category of categories) {
    assert.ok(Object.hasOwn(result.byCategory, category))
    assert.deepEqual(result.byCategory[category], { files: 2, bytes: 7 })
  }
  assert.deepEqual(result.byCategory.keep, { files: 1, bytes: 5 })
  assert.equal(result.keptBytes, 33)
})

test('分类键异常时不隐式转换对象，也不让符号键的统计从快照中丢失', () => {
  const summary = createTrimSummary()
  for (const category of ['', undefined, Symbol('category'), Object.create(null)]) {
    recordTrimDecision(summary, 'assets/main.js', 2, { trim: false, category })
    recordTrimDecision(summary, 'assets/agent-live.a.mp4', 3, { trim: true, category })
  }
  const result = finalizeTrimSummary(summary)
  assert.deepEqual({ ...result.byCategory }, {
    keep: { files: 4, bytes: 8 },
    trimmed: { files: 4, bytes: 12 },
  })
  assert.equal(result.totalBytes, 20)
})

function tempDirectory(context) {
  const parent = resolve(tmpdir())
  const root = mkdtempSync(join(parent, 'webview-trim-'))
  context.after(() => {
    assert.equal(dirname(resolve(root)), parent)
    assert.ok(basename(root).startsWith('webview-trim-'))
    rmSync(root, { recursive: true, force: true })
  })
  return root
}

function writeFixture(root, path, bytes) {
  const target = join(root, path)
  mkdirSync(dirname(target), { recursive: true })
  writeFileSync(target, Buffer.alloc(bytes))
}

test('审计不存在的目录时抛出包含原路径的中文错误', context => {
  const missing = join(tempDirectory(context), '缺失目录')
  assert.throws(() => auditWebviewDirectory(missing), {
    message: `审计路径不存在：${missing}`,
  })
})

test('审计普通文件路径时明确报错，不把它统计成目录下的文件', context => {
  const root = tempDirectory(context)
  writeFixture(root, 'not a directory.txt', 4)
  const file = join(root, 'not a directory.txt')
  assert.throws(() => auditWebviewDirectory(file), {
    message: `审计路径不是目录：${file}`,
  })
})

test('合成目录审计精确统计所有分类，裁剪路径使用 POSIX 分隔符并按字典序排列', context => {
  const root = tempDirectory(context)
  const files = [
    ['index.html', 1],
    ['codexrm/audio/demo.mp4', 2],
    [INDEX, 3],
    [localePath('zh-TW'), 4],
    [localePath('fr-FR'), 5],
    [`${ORBIT}/sub/avatar.wasm`, 6],
    [`${ORBIT}/mesh.json`, 7],
    ['assets/business-upgrade/v1/security/dot_alfred.glb', 8],
    ['assets/agent-live.aaa.mp4', 9],
    ['assets/appshot-demo.bbb.mp4', 10],
    ['assets/codex-home-hero-light.ccc.mp4', 11],
    ['assets/codex-home-hero-dark.ddd.mp4', 12],
    ['assets/async/main.js', 13],
    ['assets/main.css', 14],
    ['assets/regular.wasm', 15],
  ]
  for (const [path, bytes] of files) writeFixture(root, path, bytes)

  const result = auditWebviewDirectory(root)
  assert.deepEqual({ ...result, byCategory: { ...result.byCategory } }, {
    totalFiles: 15,
    totalBytes: 120,
    keptFiles: 9,
    keptBytes: 75,
    trimmedFiles: 6,
    trimmedBytes: 45,
    savedMiB: 0,
    savedPercent: 37.5,
    byCategory: {
      protected: { files: 2, bytes: 3 },
      'locale-index': { files: 1, bytes: 3 },
      'locale-keep': { files: 1, bytes: 4 },
      locales: { files: 1, bytes: 5 },
      'orbit-character': { files: 2, bytes: 13 },
      'business-upgrade': { files: 1, bytes: 8 },
      videos: { files: 2, bytes: 19 },
      keep: { files: 5, bytes: 65 },
    },
    trimmedPaths: [
      'assets/agent-live.aaa.mp4',
      'assets/appshot-demo.bbb.mp4',
      'assets/business-upgrade/v1/security/dot_alfred.glb',
      localePath('fr-FR'),
      `${ORBIT}/mesh.json`,
      `${ORBIT}/sub/avatar.wasm`,
    ],
  })
  assert.ok(Object.isFrozen(result))
  assert.ok(Object.isFrozen(result.trimmedPaths))

  const disabled = auditWebviewDirectory(root, { enabled: false })
  assert.equal(disabled.keptFiles, 15)
  assert.equal(disabled.keptBytes, 120)
  assert.equal(disabled.trimmedFiles, 0)
  assert.deepEqual(disabled.trimmedPaths, [])
  assert.deepEqual({ ...disabled.byCategory }, { keep: { files: 15, bytes: 120 } })
})

test('审计忽略空目录，零字节文件照常分类，并传递自定义语言与视频选项', context => {
  const root = tempDirectory(context)
  mkdirSync(join(root, 'assets', 'business-upgrade', 'v1'), { recursive: true })
  const empty = auditWebviewDirectory(root)
  assert.equal(empty.totalFiles, 0)
  assert.equal(empty.savedPercent, 0)
  assert.deepEqual(empty.trimmedPaths, [])

  writeFixture(root, localePath('fr-FR'), 3)
  writeFixture(root, localePath('en'), 0)
  writeFixture(root, 'assets/codex-home-hero-dark.aaa.mp4', 7)
  const result = auditWebviewDirectory(root, { keepLocales: ['fr-fr'], trimHeroVideos: true })
  assert.equal(result.keptFiles, 1)
  assert.equal(result.trimmedFiles, 2)
  assert.equal(result.trimmedBytes, 7)
  assert.equal(result.savedPercent, 70)
  assert.deepEqual(result.trimmedPaths, ['assets/codex-home-hero-dark.aaa.mp4', localePath('en')])
})

function tryLink(context, target, path, type) {
  try {
    symlinkSync(target, path, type)
    return true
  } catch (error) {
    if (!['EPERM', 'EACCES', 'ENOSYS', 'ENOTSUP'].includes(error.code)) throw error
    context.skip(`无法在临时目录创建 ${type} 链接：${error.code}`)
    return false
  }
}

test('审计跳过指向目录外部和自身的目录链接，也不跟随作为根的链接', context => {
  const sandbox = tempDirectory(context)
  const root = join(sandbox, 'webview')
  const outside = join(sandbox, 'outside')
  writeFixture(root, 'assets/main.js', 11)
  writeFixture(outside, 'secret.glb', 99)
  const type = process.platform === 'win32' ? 'junction' : 'dir'
  const externalLink = join(root, 'assets', 'business-upgrade')
  if (!tryLink(context, outside, externalLink, type)) return
  if (!tryLink(context, root, join(root, 'loop'), type)) return

  const result = auditWebviewDirectory(root)
  assert.equal(result.totalFiles, 1)
  assert.equal(result.totalBytes, 11)
  assert.deepEqual(result.trimmedPaths, [])
  assert.equal(auditWebviewDirectory(externalLink).totalFiles, 0)
})

test('审计跳过指向外部普通文件的符号链接，不计入文件数或字节', context => {
  const sandbox = tempDirectory(context)
  const root = join(sandbox, 'webview')
  writeFixture(sandbox, 'outside.mp4', 99)
  writeFixture(root, 'assets/main.css', 5)
  const link = join(root, 'assets', 'agent-live.hash.mp4')
  if (!tryLink(context, join(sandbox, 'outside.mp4'), link, 'file')) return
  const result = auditWebviewDirectory(root)
  assert.equal(result.totalFiles, 1)
  assert.equal(result.totalBytes, 5)
  assert.deepEqual(result.trimmedPaths, [])
})

test('15,000 条模拟路径在 2 秒内完成判定且计数准确', context => {
  const paths = []
  for (let index = 0; index < 2500; index++) {
    paths.push(
      `assets/locales/zh-CN.x.${index}.bbb.json.codex-gzip`,
      `assets/locales/ja-JP.x.${index}.bbb.json.codex-gzip`,
      `./assets//async/main.${index}.js`,
      `assets\\orbit-character-${index}\\scene.data`,
      `assets/agent-live.${index}.mp4`,
      `assets/codex-home-hero-light.${index}.mp4`,
    )
  }
  const start = performance.now()
  let trimmed = 0
  for (const path of paths) {
    if (shouldTrimWebviewAsset(path)) trimmed++
  }
  const elapsed = performance.now() - start
  context.diagnostic(`${paths.length} 条路径，裁剪 ${trimmed} 条，耗时 ${elapsed.toFixed(2)} ms`)
  assert.equal(paths.length, 15_000)
  assert.equal(trimmed, 7500)
  assert.ok(elapsed < 2000, `耗时 ${elapsed} ms`)
})

test('CLI 解析全部开关，允许参数任意排序且保留目录中的空格', () => {
  const argv = Object.freeze([
    '--no-locales', '--no-orbit', '--json', '--audit', 'WebView Assets',
    '--no-business-upgrade', '--no-unused-videos', '--no-demo-videos', '--hero-videos',
  ])
  assert.deepEqual(parseTrimCliArgs(argv), {
    auditDir: 'WebView Assets',
    options: {
      trimLocales: false,
      trimOrbitCharacters: false,
      trimBusinessUpgrade: false,
      trimUnusedVideos: false,
      trimDemoVideos: false,
      trimHeroVideos: true,
    },
    json: true,
    help: false,
  })
  assert.deepEqual(parseTrimCliArgs(['--audit', 'dir']), {
    auditDir: 'dir', options: {}, json: false, help: false,
  })
})

test('CLI 解析 CSV 清理空项并按大小写无关的语言码去重，保留首次拼写', () => {
  const parsed = parseTrimCliArgs(['--keep-locales', ' zh-CN, , en ,ZH-cn,\tFR-fr,EN,,', '--audit', 'dir'])
  assert.deepEqual(parsed.options.keepLocales, ['zh-CN', 'en', 'FR-fr'])
  const empty = parseTrimCliArgs(['--audit', 'dir', '--keep-locales', ', , ,'])
  assert.deepEqual(empty.options.keepLocales, [])
  assertKept(INDEX, 'locale-index', empty.options)
  assertTrimmed(localePath('en'), 'unused-locale', 'locales', empty.options)
})

test('CLI 缺少必填目录、选项值为空或后接另一开关时指出缺值的选项', () => {
  for (const argv of [[], ['--json'], ['--audit'], ['--audit', '  '], ['--audit', '--hero-videos']]) {
    const { error } = parseTrimCliArgs(argv)
    assert.match(error, /缺少/)
    assert.match(error, /--audit/)
  }
  for (const value of [[], [''], ['--json'], ['-h'], [123]]) {
    const { error } = parseTrimCliArgs(['--audit', 'dir', '--keep-locales', ...value])
    assert.match(error, /--keep-locales.*缺少.*语言/)
  }
})

test('CLI 拒绝未知参数、额外位置参数、原型属性名和非字符串输入', () => {
  for (const arg of ['--bogus', '--audit=dir', 'extra', 'constructor', '__proto__']) {
    assert.equal(parseTrimCliArgs(['--audit', 'dir', arg]).error, `未知参数：${arg}`)
  }
  for (const argv of [null, undefined, 'dir', [null], [42], [Symbol('option')]]) {
    assert.match(parseTrimCliArgs(argv).error, /参数.*字符串/)
  }
})

function invokeCli(argv) {
  const logs = []
  const errors = []
  const code = runTrimCli(argv, {
    log: message => logs.push(message),
    error: message => errors.push(message),
  })
  return { code, logs, errors }
}

test('CLI --help 和 -h 无需目录，帮助列出所有选项且不触发审计', () => {
  for (const flag of ['--help', '-h']) {
    assert.equal(parseTrimCliArgs([flag]).help, true)
    const { code, logs, errors } = invokeCli([flag])
    assert.equal(code, 0)
    assert.deepEqual(errors, [])
    assert.equal(logs.length, 1)
    assert.match(logs[0], /用法.*webview-trim\.mjs/)
    for (const option of [
      '--audit', '--no-locales', '--keep-locales', '--no-orbit', '--no-business-upgrade',
      '--no-unused-videos', '--no-demo-videos', '--hero-videos', '--json', '--help', '-h',
    ]) {
      assert.ok(logs[0].includes(option), option)
    }
  }
})

test('CLI 文本模式只输出单行中文统计，开关实际改变审计结果', context => {
  const root = tempDirectory(context)
  writeFixture(root, 'assets/agent-live.a.mp4', 2)
  writeFixture(root, 'assets/appshot-demo.b.mp4', 3)
  writeFixture(root, 'assets/codex-home-hero-dark.c.mp4', 5)
  assert.deepEqual(invokeCli(['--audit', root, '--no-unused-videos', '--hero-videos']), {
    code: 0,
    logs: ['保留 1 个文件，裁剪 2 个文件，节省 0.00 MiB（80.00%）'],
    errors: [],
  })
})

test('CLI JSON 模式只有一个可解析的完整摘要，包含分类和排序路径', context => {
  const root = tempDirectory(context)
  const english = 'assets/Locales/en.messages.aaa.bbb.json.codex-gzip'
  writeFixture(root, english, 4)
  writeFixture(root, 'assets/Locales/fr-FR.messages.aaa.bbb.json.codex-gzip', 5)
  writeFixture(root, `${ORBIT}/avatar.data`, 9)
  writeFixture(root, 'assets/business-upgrade/model.glb', 2)
  const result = invokeCli(['--json', '--audit', root, '--keep-locales', ' fr-FR, ', '--no-orbit'])
  assert.equal(result.code, 0)
  assert.deepEqual(result.errors, [])
  assert.equal(result.logs.length, 1)
  assert.deepEqual(JSON.parse(result.logs[0]), {
    totalFiles: 4,
    totalBytes: 20,
    keptFiles: 2,
    keptBytes: 14,
    trimmedFiles: 2,
    trimmedBytes: 6,
    savedMiB: 0,
    savedPercent: 30,
    byCategory: {
      'locale-keep': { files: 1, bytes: 5 },
      locales: { files: 1, bytes: 4 },
      keep: { files: 1, bytes: 9 },
      'business-upgrade': { files: 1, bytes: 2 },
    },
    trimmedPaths: [english, 'assets/business-upgrade/model.glb'],
  })
})

test('CLI 路径不存在、普通文件或文件系统拒绝的路径均仅报告错误并返回 1', context => {
  const root = tempDirectory(context)
  writeFixture(root, 'file.txt', 1)
  for (const name of ['missing', 'file.txt', 'invalid\0name']) {
    const path = join(root, name)
    const { code, logs, errors } = invokeCli(['--audit', path, '--json'])
    assert.equal(code, 1)
    assert.deepEqual(logs, [])
    assert.equal(errors.length, 1)
    assert.match(errors[0], /^审计失败/)
    if (!name.includes('\0')) assert.ok(errors[0].includes(path))
  }
})

test('CLI 参数错误仅写错误流并返回 2', () => {
  for (const argv of [[], ['--audit'], ['--keep-locales', '--json'], ['--unknown']]) {
    const { code, logs, errors } = invokeCli(argv)
    assert.equal(code, 2)
    assert.deepEqual(logs, [])
    assert.equal(errors.length, 1)
    assert.match(errors[0], /^参数错误：.*--help/)
  }
})

test('重新 import 模块不会处理宿主脚本参数、输出消息或修改退出码', async context => {
  const argv = process.argv
  const exitCode = process.exitCode
  const log = context.mock.method(console, 'log', () => {})
  const error = context.mock.method(console, 'error', () => {})
  try {
    process.argv = [argv[0], argv[1], '--help']
    process.exitCode = 73
    const imported = await import('./webview-trim.mjs?import-only')
    assert.equal(typeof imported.runTrimCli, 'function')
    assert.equal(process.exitCode, 73)
    assert.equal(log.mock.callCount(), 0)
    assert.equal(error.mock.callCount(), 0)
  } finally {
    process.argv = argv
    process.exitCode = exitCode
  }
})
