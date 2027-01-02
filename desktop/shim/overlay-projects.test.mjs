import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'

const overlay = new vm.Script(readFileSync(new URL('./overlay.js', import.meta.url), 'utf8'), { filename: 'overlay.js' })

function setup() {
  const requests = []
  const selected = []
  const panel = {
    style: {}, classList: { toggle() {}, contains: () => false },
    querySelector: () => null, contains: () => true,
  }
  const context = vm.createContext({
    Blob, URLSearchParams, panel,
    document: { readyState: 'loading', addEventListener() {}, activeElement: { tagName: 'INPUT' } },
    setInterval() {}, setTimeout() {},
    window: { CodexRM: {
      mentionedFiles: () => [],
      nativeFetch(url, options) {
        return new Promise(resolve => requests.push({
          url, body: options.body && JSON.parse(options.body),
          finish(result) { resolve({ ok: true, json: async () => ({ ok: true, result }) }) },
        }))
      },
      selectWorkspace(...args) { selected.push(args) },
    } },
  })
  overlay.runInContext(context)
  const app = vm.runInContext(`
    panelEl = panel
    STATE.devices = ['A', 'B'].map(id => ({ device: { id, alias: id } }))
    setActiveDevice('A');
    ({ ui: STATE.ui, setActiveDevice, browseWorkspace, handleAction, onPanelInput, renderPanel, hydrateAfterOpen })
  `, context)
  return { ...app, panel, requests, selected }
}

test('switching devices clears the focused picker and reloads roots on next open, while a same-device refresh preserves edits', async () => {
  const { ui, panel, requests, setActiveDevice, browseWorkspace, onPanelInput, renderPanel, hydrateAfterOpen } = setup()
  ui.open = true
  ui.tab = 'transport'
  const listing = browseWorkspace('/old')
  requests[0].finish({ path: '/old', directories: [{ path: '/old/child' }] })
  await listing
  onPanelInput({ target: { dataset: { field: 'workspacePath' }, value: '/draft' } })
  ui.dirListing = ui.workspaceList
  renderPanel()
  setActiveDevice('A')
  assert.equal(ui.workspacePath, '/draft')
  assert.equal(ui.workspaceList.path, '/old')
  assert.match(panel.innerHTML, /\/old\/child/)
  assert.match(panel.innerHTML, /\/draft/)
  setActiveDevice('B')
  assert.equal(ui.workspaceList, null)
  assert.equal(ui.dirListing, null)
  assert.equal(ui.workspacePath, '')
  assert.doesNotMatch(panel.innerHTML, /\/old|\/draft/)
  hydrateAfterOpen()
  assert.equal(requests[1].url, '/api/client/devices/B/fs?rootsOnly=1')
  requests[1].finish({ roots: [{ path: '/new' }] })
  await new Promise(setImmediate)
  assert.match(panel.innerHTML, /\/new/)
})

test('late directory responses cannot overwrite a newer result or survive A to B to A', async () => {
  const { ui, requests, setActiveDevice, browseWorkspace } = setup()
  const older = browseWorkspace('/older')
  const newer = browseWorkspace('/newer')
  requests[1].finish({ path: '/newer' })
  await newer
  requests[0].finish({ path: '/older' })
  await older
  assert.equal(ui.workspacePath, '/newer')
  const late = browseWorkspace('/late')
  setActiveDevice('B')
  setActiveDevice('A')
  requests[2].finish({ path: '/late' })
  await late
  assert.equal(ui.workspaceList, null)
  assert.equal(ui.workspacePath, '')
})

for (const [scenario, switches, expected] of [
  ['switch to B', ['B'], []],
  ['switch to B and back to A', ['B', 'A'], []],
  ['refresh device A', ['A'], [['A', '/saved']]],
]) {
  test(`workspace add only selects a path on the original device after ${scenario}`, async () => {
    const { ui, selected, requests, setActiveDevice, handleAction } = setup()
    ui.workspacePath = ' /draft '
    const save = handleAction('workspace-select')
    const [request] = requests
    assert.equal(request.url, '/api/client/devices/A/workspaces')
    assert.deepEqual(request.body, { action: 'add', path: '/draft' })
    for (const id of switches) setActiveDevice(id)
    request.finish({ path: '/saved' })
    await save
    assert.deepEqual(selected, expected)
  })
}

test('the file browser discards workspace and directory drafts, lists and pending responses on switch', async () => {
  const { ui, panel, requests, setActiveDevice, handleAction, renderPanel } = setup()
  Object.assign(ui, {
    open: true, tab: 'transfers', browseWorkspace: '/old', browsePath: 'old-subdir',
    browseWorkspaces: [{ path: '/old' }], browseData: { entries: [{ name: 'old-file' }] },
  })
  renderPanel()
  assert.match(panel.innerHTML, /old-file/)
  const pending = [handleAction('load-browse-workspaces'), handleAction('browse-files')]
  assert.deepEqual(requests[1].body, { workspace: '/old', path: 'old-subdir' })
  setActiveDevice('B')
  assert.doesNotMatch(panel.innerHTML, /\/old|old-subdir|old-file/)
  assert.equal(ui.browseWorkspace, '')
  assert.equal(ui.browsePath, '')
  requests[0].finish({ workspaces: [{ path: '/late' }] })
  requests[1].finish({ entries: [{ name: 'late-file' }] })
  await Promise.all(pending)
  assert.equal(ui.browseWorkspaces, null)
  assert.equal(ui.browseData, null)
  assert.doesNotMatch(panel.innerHTML, /late-file|\/late/)
})

test('workspace and file lists update independently and ignore out-of-order replies', async () => {
  const { ui, requests, handleAction } = setup()
  const load = () => Promise.all([handleAction('load-browse-workspaces'), handleAction('browse-files')])
  const older = load()
  const newer = load()
  requests[3].finish({ entries: [{ name: 'new-file' }] })
  requests[2].finish({ workspaces: [{ path: '/new' }] })
  await newer
  requests[0].finish({ workspaces: [{ path: '/old' }] })
  requests[1].finish({ entries: [{ name: 'old-file' }] })
  await older
  assert.equal(ui.browseWorkspaces[0].path, '/new')
  assert.equal(ui.browseData.result.entries[0].name, 'new-file')
})
