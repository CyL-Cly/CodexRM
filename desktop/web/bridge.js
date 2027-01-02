// The host posts either a serialized JSON envelope or a structured object.
export function createBridge(target, timeout = 12000) {
  const host = target?.chrome?.webview
  const pending = new Map()
  const listeners = new Map()
  let serial = 0

  function receive({ data }) {
    let message = data
    if (typeof data === 'string') {
      try { message = JSON.parse(data) } catch { return }
    }
    if (!message || typeof message !== 'object') return
    if (message.event) {
      for (const fn of listeners.get(message.event) || []) fn(message.payload)
      return
    }
    const job = pending.get(message.id)
    if (!job) return
    clearTimeout(job.timer)
    pending.delete(message.id)
    if (message.ok) job.resolve(message.result)
    else job.reject(new Error(message.error?.message || message.error || 'Native request failed'))
  }
  host?.addEventListener('message', receive)

  async function fallback(action, payload) {
    if (action === 'window:getState') return { focused: true, maximized: false, osVersion: target?.navigator?.platform }
    if (action === 'dialog:pickFolder') return { path: null }
    if (action === 'dialog:pickFiles') return { paths: [] }
    if (action === 'window:setTitle') target.document.title = payload.title
    if (action === 'shell:openExternal') target.open(payload.url, '_blank', 'noopener,noreferrer')
    if (['shell:revealPath', 'shell:openPath'].includes(action)) throw new Error('Requires CodexRM Desktop')
    return { ok: true }
  }

  async function invoke(action, payload = {}, wait = action.startsWith('dialog:') ? 300000 : timeout) {
    if (action === 'shell:openExternal' && !/^(https?:\/\/|mailto:)/i.test(payload.url)) {
      throw new Error('Unsupported link')
    }
    if (!host) return fallback(action, payload)
    const id = 'crm-' + (++serial)
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        pending.delete(id)
        reject(new Error(action + ' timed out'))
      }, wait)
      pending.set(id, { resolve, reject, timer })
      try { host.postMessage(JSON.stringify({ id, action, payload })) }
      catch (error) {
        clearTimeout(timer)
        pending.delete(id)
        reject(error)
      }
    })
  }

  function onEvent(type, fn) {
    if (!listeners.has(type)) listeners.set(type, new Set())
    listeners.get(type).add(fn)
    return () => listeners.get(type).delete(fn)
  }
  return { native: !!host, invoke, onEvent }
}

export const bridge = createBridge(globalThis.window)
if (globalThis.window) window.CodexRMBridge = bridge
