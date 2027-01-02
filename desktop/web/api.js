// Credentials stay in this module's closure. Never persist them or surface request URLs in errors.
export function consumeToken({ location, history }) {
  const params = new URLSearchParams(location.hash.slice(1))
  const value = params.get('token')
  if (value !== null) history.replaceState(history.state, '', location.pathname + location.search)
  return value || ''
}

export function buildURL(origin, path, params = {}) {
  const url = new URL('/api/desktop/' + path, origin)
  for (const [key, value] of Object.entries(params)) {
    if (value != null) url.searchParams.set(key, String(value))
  }
  if (path === 'ws') url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  return url.href
}

const part = encodeURIComponent
const threadPath = id => 'threads/' + part(id)

/**
 * @typedef {{model?:string,effort?:string,sandbox?:'read-only'|'workspace-write'|'danger-full-access'}} Options
 * @typedef {Options & {cwd:string,title?:string}} ThreadOptions
 * @typedef {ThreadOptions & {id:string,status?:string,running?:boolean,archived?:boolean,pinned?:boolean,unread?:boolean,hasApproval?:boolean,hasUserInput?:boolean,preview?:string,createdAt?:number,updatedAt?:number}} Thread
 * @typedef {{name:string,mimeType:string,dataBase64?:string}} Attachment
 * @typedef {{id:string,role:'assistant'|'system'|'user',text:string,reasoning?:string,status?:string,createdAt?:number,attachments?:Attachment[],items?:object[]}} Message
 * @typedef {{path:string,name:string,pinned?:boolean,exists?:boolean,lastOpenedAt?:number,threadCount?:number}} Workspace
 * @typedef {{id:string,label:string,provider:string,group?:string,description?:string,efforts?:string[],defaultEffort?:string,isDefault?:boolean}} Model
 * @typedef {{theme:'system'|'light'|'dark',language:'zh-CN'|'en-US',soundsEnabled:boolean,soundVolume:number,fontScale:number,minimizeToTray:boolean,sidebarWidth:number,sidebarCollapsed:boolean,inspectorOpen:boolean,inspectorTab:'diff'|'files'|'activity',defaultModel:string,defaultEffort:string,defaultSandbox:string}} Preferences
 * @typedef {{server:string,configured?:boolean,state:string,error?:string,allowFileManagement?:boolean,lastConnectedAt?:string|null,devicesCount?:number}} Relay
 * @typedef {{status:string,available?:boolean,versionName?:string,error?:string}} Update
 * @typedef {{app:{versionName:string,versionCode:number,mock:boolean,platform:string,arch:string},codex:{found:boolean,path:string,version:string,status:string,error?:string},preferences:Preferences,workspaces:Workspace[],threads:Thread[],models:Model[],relay:Relay,devicesCount:number,update:Update}} Bootstrap
 * @typedef {{type:string,payload:object,ts:number}} Envelope
 * @typedef {{ok:boolean}} Result
 * @typedef {Record<string,any>} ActionResult
 * @typedef {object} DesktopAPI
 * @property {()=>Promise<Result>} auth
 * @property {()=>Promise<Bootstrap>} bootstrap
 * @property {()=>Promise<Preferences>} preferences
 * @property {(preferences:Preferences)=>Promise<Preferences>} savePreferences
 * @property {()=>Promise<{workspaces:Workspace[]}>} workspaces
 * @property {(path:string,pin?:boolean)=>Promise<ActionResult>} openWorkspace
 * @property {(path:string)=>Promise<Result>} removeWorkspace
 * @property {(path:string)=>Promise<{path:string,parent:string,canGoUp?:boolean,entries:{name:string,path:string,isDir:boolean,size:number,modTime:number}[]}>} listFiles
 * @property {(params?:{cwd?:string,query?:string,archived?:boolean,limit?:number,offset?:number})=>Promise<{threads:Thread[],total:number,hasMore:boolean}>} threads
 * @property {(options:ThreadOptions)=>Promise<{thread:Thread}>} createThread
 * @property {(id:string)=>Promise<{thread:Thread,messages:Message[],pendingApprovals:object[],pendingInputs:object[],diffSummary:object}>} thread
 * @property {(id:string,patch:{title?:string,pinned?:boolean,sandbox?:string})=>Promise<{thread:Thread}>} editThread
 * @property {(id:string,archived:boolean)=>Promise<Result>} archive
 * @property {(id:string)=>Promise<Result>} deleteThread
 * @property {(id:string,message:Options & {text:string,attachments?:Attachment[]})=>Promise<Result & {turnId:string}>} send
 * @property {(id:string)=>Promise<Result>} interrupt
 * @property {(id:string,decision:'accept'|'acceptForSession'|'decline'|'cancel')=>Promise<Result>} approve
 * @property {(id:string,answers:Record<string,{answers:string[]}>)=>Promise<Result>} answer
 * @property {()=>Promise<{models:Model[],current:Options}>} models
 * @property {(cwd:string)=>Promise<{cwd:string,isGitRepo:boolean,branch:string,files:{path:string,status:string,additions:number,deletions:number,patch:string}[]}>} diff
 * @property {()=>Promise<ActionResult>} restart
 * @property {()=>Promise<Relay>} relayStatus
 * @property {(config:{server:string,enrollmentKey?:string,allowFileManagement?:boolean})=>Promise<ActionResult>} configureRelay
 * @property {()=>Promise<{qrDataUrl:string,code:string,url:string,expiresAt:string|number}>} pair
 * @property {()=>Promise<ActionResult>} devices
 * @property {(id:string)=>Promise<Result>} revoke
 * @property {()=>Promise<ActionResult>} providers
 * @property {(action:string,payload?:object)=>Promise<ActionResult>} provider
 * @property {()=>Promise<ActionResult>} transfers
 * @property {(action:'open'|'cancel',payload:{id:string,bucket?:string})=>Promise<ActionResult>} transfer
 * @property {()=>Promise<Update>} update
 * @property {(action:'check'|'apply')=>Promise<Update>} runUpdate
 * @property {(dispatch:(event:Envelope)=>void,connection?:(up:boolean,again?:boolean)=>void)=>()=>void} subscribe
 */
/** @returns {DesktopAPI} */
export function createApi(target) {
  const token = consumeToken(target)
  const url = (path, params) => buildURL(target.location.origin, path, params)

  async function request(method, path, body, params) {
    const headers = { Accept: 'application/json' }
    if (token) headers.Authorization = 'Bearer ' + token
    if (body !== undefined) headers['Content-Type'] = 'application/json'
    const res = await target.fetch(url(path, params), {
      method, headers, credentials: 'same-origin', redirect: 'error', cache: 'no-store',
      body: JSON.stringify(body),
    })
    if (res.status === 204) return {}
    const result = await res.json().catch(() => null)
    if (!res.ok || result?.ok === false || result == null) {
      // Never forward authentication or enrollment error bodies to the UI.
      const safe = path !== 'auth' && path !== 'relay/config'
      const reason = safe && (result?.error?.message || result?.error || result?.message)
      throw new Error(typeof reason === 'string' ? reason : 'Desktop API · ' + res.status)
    }
    return result
  }
  const get = (path, params) => request('GET', path, undefined, params)
  const post = (path, data = {}) => request('POST', path, data)
  const put = (path, data) => request('PUT', path, data)
  const remove = (path, params) => request('DELETE', path, undefined, params)

  /** @param {(event: Envelope) => void} dispatch */
  function subscribe(dispatch, connection = () => {}) {
    let socket, timer, stopped = false, retries = 0, opened = false
    function reconnect() {
      if (stopped) return
      connection(false)
      timer = setTimeout(connect, Math.min(30000, 500 * 2 ** Math.min(retries++, 6)))
    }
    function connect() {
      if (stopped) return
      try { socket = new target.WebSocket(url('ws', token ? { token } : {})) }
      catch { reconnect(); return }
      socket.onopen = () => {
        const again = opened || retries > 0
        retries = 0
        connection(true, again)
        opened = true
      }
      socket.onmessage = ({ data }) => {
        let envelope
        try { envelope = JSON.parse(data) } catch { return }
        if (typeof envelope?.type === 'string') dispatch(envelope)
      }
      socket.onclose = reconnect
    }
    connect()
    return () => {
      stopped = true
      clearTimeout(timer)
      if (socket) {
        socket.onopen = socket.onmessage = socket.onclose = null
        socket.close()
      }
    }
  }

  return {
    auth: () => token ? post('auth', { token }) : Promise.resolve({ ok: true }),
    bootstrap: () => get('bootstrap'),
    preferences: () => get('preferences'),
    savePreferences: settings => put('preferences', settings),
    workspaces: () => get('workspaces'),
    openWorkspace: (path, pin) => post('workspaces', { path, pin }),
    removeWorkspace: path => remove('workspaces', { path }),
    listFiles: path => get('fs/list', { path }),
    threads: params => get('threads', params),
    createThread: options => post('threads', options),
    thread: id => get(threadPath(id)),
    editThread: (id, patch) => request('PATCH', threadPath(id), patch),
    archive: (id, archived) => post(threadPath(id) + '/archive', { archived }),
    deleteThread: id => remove(threadPath(id)),
    send: (id, message) => post(threadPath(id) + '/messages', message),
    interrupt: id => post(threadPath(id) + '/interrupt'),
    approve: (id, decision) => post('approvals/' + part(id), { decision }),
    answer: (id, answers) => post('user-input/' + part(id), { answers }),
    models: () => get('models'),
    diff: cwd => get('diff', { cwd }),
    restart: () => post('codex/restart'),
    relayStatus: () => get('relay/status'),
    configureRelay: options => put('relay/config', options),
    pair: () => post('relay/pair'),
    devices: () => get('relay/devices'),
    async revoke(id) {
      if (typeof id !== 'string' || !id || id === '.' || id === '..' || /[\s\p{Cc}/\\,]/u.test(id)) throw new Error('Invalid device ID')
      return remove('relay/devices/' + part(id))
    },
    providers: () => get('providers'),
    provider: (action, payload) => post('providers/' + part(action), payload),
    transfers: () => get('transfers'),
    async transfer(action, { id, bucket }) {
      if (!id || !['open', 'cancel'].includes(action)) throw new Error('Invalid transfer')
      if (action === 'cancel' && !['inbox', 'outbox'].includes(bucket) && !/^[a-f0-9]{64}$/.test(bucket)) {
        throw new Error('Invalid transfer bucket')
      }
      return post('transfers/' + action, action === 'cancel' ? { id, bucket } : { id })
    },
    update: () => get('update'),
    async runUpdate(action) {
      if (action !== 'check' && action !== 'apply') throw new Error('Invalid update action')
      return post('update', { action })
    },
    subscribe,
  }
}
export const api = globalThis.window ? createApi(window) : null
