// CodexRM remote client overlay UI — clean native panels layered over Codex webview.
// Connects to the Go loopback backend over same-origin HTTP + WS events (cookie auth).

const STATE = {
  ready: false,
  devices: [],
  activeDeviceId: null,
  prefs: {
    theme: 'dark', fontScale: 1, wallpaperUrl: '', wallpaperOpacity: 0.16,
    soundEnabled: true, soundVolume: 0.7, notificationsEnabled: true, autoReceiveFiles: true,
  },
  receipts: [],
  offline: [],
  transfers: [],
  inbox: {},
  update: null,
  deviceStatuses: {}, // deviceId -> TransportState
  capabilities: {},   // deviceId -> info map
  ui: {
    open: false,
    tab: 'devices',
    dockCollapsed: false,
    wide: false,
    notice: null, // { kind, text }
    pairInput: '',
    pairServer: '',
    pairAlias: '',
    pairAllowCleartext: false,
    pairPreview: null,
    pairBusy: false,
    showPairQr: false,
    qrDataUrl: '',
    qrText: '',
    transportMode: 'auto',
    nat: null,
    natLoading: false,
    workspaceList: null,
    workspacePath: '',
    browseSequence: 0,
    workspaceSaveSequence: 0,
    workspaceListSequence: 0,
    fileListSequence: 0,
    modelCatalog: null,
    modelCatalogLoading: false,
    modelCatalogError: '',
    conflict: null,
    toasts: [],
  },
};

let root = null;
let dockEl = null;
let panelEl = null;
let toastStackEl = null;
let panelRenderTimer = null;

function esc(v) {
  return String(v == null ? '' : v)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

function fmtBytes(n) {
  n = Number(n) || 0;
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
  if (n < 1024 * 1024 * 1024) return (n / (1024 * 1024)).toFixed(1) + ' MB';
  return (n / (1024 * 1024 * 1024)).toFixed(2) + ' GB';
}

function fmtTime(ms) {
  if (!ms) return '';
  try {
    const d = new Date(Number(ms) < 1e12 ? Number(ms) * 1000 : Number(ms));
    return d.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' });
  } catch (_) { return ''; }
}

function fmtSpeed(bps) {
  const n = Number(bps) || 0;
  if (n <= 0) return '';
  return fmtBytes(n) + '/s';
}

async function api(path, opts = {}) {
  const headers = { Accept: 'application/json', ...(opts.headers || {}) };
  let body = opts.body;
  const isForm = typeof FormData !== 'undefined' && body instanceof FormData;
  const isRawBlob = body instanceof Blob || body instanceof ArrayBuffer;
  if (body !== undefined && body !== null && !isForm && !isRawBlob && typeof body === 'object') {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(body);
  }
  const method = opts.method || (body !== undefined ? 'POST' : 'GET');
  if (/^(POST|PUT|PATCH|DELETE)$/i.test(method)) headers['X-CodexRM-CSRF'] = '1';
  const resp = await window.CodexRM.nativeFetch(path, {
    method,
    headers,
    body,
    credentials: 'same-origin',
  });
  let data = null;
  try { data = await resp.json(); } catch (_) { data = { ok: false, error: 'HTTP ' + resp.status }; }
  if (data === null || typeof data !== 'object') data = { ok: false, error: '响应格式异常' };
  if (!resp.ok) return { ...data, ok: false, status: resp.status };
  return data;
}

function checked(data) {
  if (!data?.ok) throw new Error(data?.error?.message || data?.error || data?.message || '远程操作失败');
  return data;
}

async function nativeAction(action, payload = {}) {
  if (!window.CodexRM) return { ok: false, error: 'bridge unavailable' };
  return window.CodexRM.postNative(action, payload);
}

function toast(title, body, kind = 'info', target = null, meta = null) {
  const id = 't' + Date.now() + Math.random().toString(36).slice(2, 6);
  const item = {
    id, title: String(title || ''), body: String(body || ''), kind, target, ts: Date.now(),
    threadId: meta && meta.threadId ? meta.threadId : '',
    deviceId: meta && meta.deviceId ? meta.deviceId : '',
    action: meta && meta.action ? String(meta.action) : '',
  };
  STATE.ui.toasts.unshift(item);
  if (STATE.ui.toasts.length > 5) STATE.ui.toasts.length = 5;
  renderToasts();
  const duration = meta && Number(meta.duration) > 0 ? Number(meta.duration) : 6500;
  setTimeout(() => {
    STATE.ui.toasts = STATE.ui.toasts.filter(t => t.id !== id);
    renderToasts();
  }, duration);
}

function notice(kind, text) {
  STATE.ui.notice = text ? { kind, text } : null;
}

let audioEl = null;
function playSound(file) {
  try {
    if (audioEl) { try { audioEl.pause(); } catch (_) {} }
    audioEl = new Audio('/codexrm/audio/' + file);
    audioEl.volume = Math.max(0, Math.min(1, Number(STATE.prefs.soundVolume) || 0));
    audioEl.play().catch(() => {});
  } catch (_) {}
}

// Reply speech is opt-in per click. Only non-sensitive prefs (toggle, rate, engine) are persisted.
const speechKey = 'codexrm:replySpeech';
const speechRates = [0.75, 1, 1.25, 1.5, 2];
const speechEngines = ['official', 'system'];
const speechPrefs = { enabled: true, rate: 1, engine: 'official' };
try {
  const saved = JSON.parse(window.localStorage.getItem(speechKey));
  if (typeof saved?.enabled === 'boolean') speechPrefs.enabled = saved.enabled;
  if (speechRates.includes(saved?.rate)) speechPrefs.rate = saved.rate;
  if (speechEngines.includes(saved?.engine)) speechPrefs.engine = saved.engine;
} catch (_) {} // Storage can be disabled by the host.

let speechJob = null;
let lastFailedSpeechText = '';

function stopSpeech() {
  const job = speechJob;
  if (!job) return;
  speechJob = null; // cancel() can synchronously dispatch callbacks for the old utterance.
  job.stopWaiting?.();
  job.stopAudio?.();
  if (job.abortController) {
    try { job.abortController.abort(); } catch (_) {}
  }
  if (job.utterance && job.engine) {
    try { job.engine.cancel(); } catch (_) {}
  }
  renderDock();
}

function speechLanguage(text) {
  const letters = text.slice(0, 1000).replace(/[^\p{L}]/gu, '').slice(0, 500);
  if (/[\u3040-\u30ff]/.test(letters)) return 'ja';
  if (/[\uac00-\ud7af]/.test(letters)) return 'ko';
  if ((letters.match(/[\u3400-\u9fff]/g) || []).length * 4 > letters.length) return 'zh';
  if (/^[a-z]+$/i.test(letters)) return 'en';
  return (window.navigator?.language || 'zh').split('-')[0].toLowerCase();
}

function* speechChunks(text) {
  // Keep each request short, preferring sentence boundaries and intact UTF-16 pairs.
  for (let start = 0; start < text.length;) {
    let end = Math.min(start + 240, text.length);
    if (end < text.length) {
      for (let i = end; i > start + 120; i--) {
        if (/[\s。！？；.!?;]/.test(text[i - 1])) { end = i; break; }
      }
      if (/[\uD800-\uDBFF]/.test(text[end - 1])) end--;
    }
    const part = text.slice(start, end).trim();
    if (part) yield part;
    start = end;
  }
}

function speakText(text, opts = {}) {
  stopSpeech();
  if (!speechPrefs.enabled && !opts.ignoreEnabled) return false;
  text = String(text || '').trim();
  if (!text) {
    toast('没有可朗读的正文', '请选择文字，或打开包含助手回复的页面。', 'info');
    return false;
  }
  const engine = speechEngines.includes(opts.engine) ? opts.engine : speechPrefs.engine;
  if (engine === 'official') return speakOfficialText(text);
  return speakSystemText(text);
}

function speakSystemText(text) {
  const job = { parts: speechChunks(text) };
  speechJob = job;
  const fail = (message = '请检查系统朗读服务是否可用。') => {
    if (speechJob !== job) return;
    stopSpeech();
    toast('无法朗读回复', message, 'warn');
  };
  function next() {
    if (speechJob !== job) return;
    try {
      const { value, done } = job.parts.next();
      if (done) {
        speechJob = null;
        renderDock();
        return;
      }
      const utterance = new window.SpeechSynthesisUtterance(value);
      utterance.voice = job.voice;
      utterance.lang = job.voice.lang;
      utterance.rate = speechPrefs.rate;
      utterance.onend = next;
      utterance.onerror = () => fail();
      job.utterance = utterance;
      job.engine.speak(utterance);
    } catch (_) { fail(); }
  }
  function start(waitForVoices) {
    if (speechJob !== job || job.utterance) return;
    try {
      const engine = job.engine;
      const voices = engine.getVoices();
      // Chromium may only populate the voice list after the first getVoices().
      if (!voices.length && waitForVoices && engine.addEventListener) {
        const retry = () => start(false);
        const timer = setTimeout(retry, 1500);
        job.stopWaiting = () => {
          clearTimeout(timer);
          engine.removeEventListener?.('voiceschanged', retry);
          job.stopWaiting = null;
        };
        engine.addEventListener('voiceschanged', retry);
        return;
      }
      job.stopWaiting?.();
      const language = speechLanguage(text);
      job.voice = voices.find(v => v.localService && v.lang.toLowerCase().split(/[-_]/)[0] === language);
      if (!job.voice) return fail('系统没有匹配的离线语音，请在系统朗读设置中安装对应语言的语音包。');
      next();
    } catch (_) { fail(); }
  }
  try {
    job.engine = window.speechSynthesis;
    if (!job.engine?.speak || !job.engine.cancel || !window.SpeechSynthesisUtterance) {
      fail('当前环境不支持系统朗读。');
    } else {
      start(true);
    }
  } catch (_) { fail(); }
  if (speechJob === job) renderDock();
  return speechJob === job;
}

function cleanupOfficialAudio(job) {
  const audio = job.audio;
  job.audio = null;
  if (audio) {
    try { audio.onended = null; audio.onerror = null; } catch (_) {}
    try { audio.pause?.(); } catch (_) {}
    try { audio.removeAttribute?.('src'); } catch (_) {}
  }
  const url = job.objectUrl;
  job.objectUrl = null;
  if (url) {
    try { (window.URL || URL).revokeObjectURL(url); } catch (_) {}
  }
}

function officialSpeechErrorMessage(res) {
  const code = String(res?.code || '');
  const status = Number(res?.status) || 0;
  if (code === 'TTS_NO_CHATGPT_AUTH') {
    return '当前配对电脑未登录 ChatGPT 官方账号，无法调用官方朗读接口。请在运行 codex app-server 的电脑上执行 codex login 登录 ChatGPT，或点击下方按钮本次使用系统离线语音。';
  }
  if (code === 'TTS_NO_DEVICE') return '尚未配对或选择远程电脑，无法调用官方朗读接口。可点击下方按钮本次使用系统离线语音。';
  if (code === 'TTS_DEVICE_OFFLINE') return '远程电脑当前离线，无法调用官方朗读接口。可点击下方按钮本次使用系统离线语音。';
  if (code === 'TTS_UPSTREAM_401' || status === 401) return 'ChatGPT 官方接口鉴权失败（401）：登录已过期或凭据无效。可重新登录后重试，或本次使用系统离线语音。';
  if (code === 'TTS_UPSTREAM_403' || status === 403) return 'ChatGPT 官方接口拒绝访问（403）：当前账号、套餐或地区可能无官方朗读权限。可本次使用系统离线语音。';
  if (code === 'TTS_QUOTA' || status === 429) return '官方朗读请求过于频繁或额度受限（429），请稍后再试，或本次使用系统离线语音。';
  if (code === 'TTS_ROUTE_UNSUPPORTED' || status === 404) return '配对电脑或上游不支持官方朗读接口（404）。可本次使用系统离线语音。';
  if (code === 'TTS_INVALID_FORMAT_OR_INPUT' || status === 422) return '官方朗读接口不接受当前文本或音频格式（422）。可本次使用系统离线语音。';
  const detail = typeof res?.error === 'string' && res.error.trim() ? res.error.trim() : '';
  if (detail) return detail + (detail.includes('系统离线语音') ? '' : '（可点击下方按钮本次使用系统离线语音）');
  return '官方朗读接口调用失败' + (status ? `（HTTP ${status}）` : '') + '。可点击下方按钮本次使用系统离线语音。';
}

function showOfficialSpeechError(message, sourceText) {
  lastFailedSpeechText = sourceText || '';
  toast('无法使用官方朗读', message, 'warn', null, { action: 'speech-system-fallback', duration: 20000 });
}

function createSpeechAudioElement() {
  const AudioCtor = window.Audio || (typeof Audio === 'function' ? Audio : null);
  if (typeof AudioCtor === 'function') return new AudioCtor();
  return document.createElement('audio');
}

async function playNextOfficialChunk(job, sourceText) {
  if (speechJob !== job) return;
  if (job.index >= job.chunks.length) {
    job.stopAudio?.();
    speechJob = null;
    renderDock();
    return;
  }
  const segment = job.chunks[job.index++];
  let res = null;
  try {
    const synthOpts = { text: segment, format: 'mp3', signal: job.abortController.signal };
    if (job.model) synthOpts.model = job.model;
    if (STATE.activeDeviceId) synthOpts.deviceId = STATE.activeDeviceId;
    res = await window.CodexRM.tts.synthesize(synthOpts);
  } catch (e) {
    if (speechJob !== job || job.abortController.signal.aborted) return;
    stopSpeech();
    showOfficialSpeechError('官方朗读请求异常：' + String(e && e.message || e || '未知错误'), sourceText);
    return;
  }
  if (speechJob !== job || job.abortController.signal.aborted || res?.code === 'TTS_ABORTED') return;
  if (!res || !res.ok || !res.blob) {
    const msg = officialSpeechErrorMessage(res);
    stopSpeech();
    showOfficialSpeechError(msg, sourceText);
    return;
  }
  if (res.model === 'latest' || res.model === 'legacy') job.model = res.model;
  try {
    const urlApi = window.URL || URL;
    const objectUrl = urlApi.createObjectURL(res.blob);
    job.objectUrl = objectUrl;
    const audio = createSpeechAudioElement();
    job.audio = audio;
    audio.playbackRate = speechPrefs.rate;
    audio.onended = () => {
      if (speechJob !== job) return;
      cleanupOfficialAudio(job);
      void playNextOfficialChunk(job, sourceText);
    };
    audio.onerror = () => {
      if (speechJob !== job) return;
      stopSpeech();
      showOfficialSpeechError('官方语音音频解码或播放失败，可点击下方按钮本次使用系统离线语音。', sourceText);
    };
    audio.src = objectUrl;
    const played = audio.play();
    if (played && typeof played.catch === 'function') {
      played.catch(err => {
        if (speechJob !== job || job.abortController.signal.aborted) return;
        stopSpeech();
        showOfficialSpeechError('官方语音播放失败：' + String(err && err.message || err || '未知错误'), sourceText);
      });
    }
  } catch (e) {
    if (speechJob !== job) return;
    stopSpeech();
    showOfficialSpeechError('官方语音播放初始化失败：' + String(e && e.message || e || '未知错误'), sourceText);
  }
}

function speakOfficialText(text) {
  const tts = window.CodexRM?.tts;
  if (!tts || typeof tts.synthesize !== 'function') {
    showOfficialSpeechError('当前客户端缺少官方朗读桥接接口，请更新客户端，或手动选择本次使用系统离线语音。', text);
    return false;
  }
  const job = {
    official: true,
    chunks: Array.from(speechChunks(text)),
    index: 0,
    model: '',
    abortController: new AbortController(),
    audio: null,
    objectUrl: null,
  };
  job.stopAudio = () => cleanupOfficialAudio(job);
  speechJob = job;
  renderDock();
  void playNextOfficialChunk(job, text);
  return true;
}

function speakWithSystemOnce(text) {
  const target = String(text || '').trim() || lastFailedSpeechText || selectedOrLatestReply();
  if (!target) {
    toast('没有可朗读的正文', '请选择文字，或打开包含助手回复的页面。', 'info');
    return false;
  }
  const started = speakText(target, { engine: 'system', ignoreEnabled: true });
  if (started) toast('已改用系统离线语音', '本次使用系统离线语音朗读，未更改默认官方朗读设置。', 'info');
  return started;
}

function selectedOrLatestReply() {
  const selection = window.getSelection?.();
  if (selection && !root?.contains(selection.anchorNode) && !root?.contains(selection.focusNode)) {
    const text = selection.toString().trim();
    if (text) return text;
  }
  const replies = document.querySelectorAll(
    '[data-local-conversation-final-assistant], [data-chatgpt-assistant-response], [data-message-author-role="assistant"]'
  );
  for (let i = replies.length - 1; i >= 0; i--) {
    const reply = replies[i];
    if (!reply.getClientRects().length || reply.closest('[aria-hidden="true"], [inert]')) continue;
    const body = reply.cloneNode(true);
    body.querySelectorAll('button, pre, img, svg, [hidden], [aria-hidden="true"], [data-markdown-copy="exclude"]').forEach(el => el.remove());
    body.querySelectorAll('p, li, br, h1, h2, h3, h4, h5, h6').forEach(el => el.after('\n'));
    return body.textContent.trim();
  }
  return '';
}

Object.assign(window.CodexRM ||= {}, { speakText, stopSpeech });

function activeDeviceEntry() {
  return STATE.devices.find(d => d.device && d.device.id === STATE.activeDeviceId) || null;
}

function activeDevice() {
  const e = activeDeviceEntry();
  return e ? e.device : null;
}

function deviceStatus(id) {
  const devId = id || STATE.activeDeviceId;
  if (STATE.deviceStatuses[devId]) return STATE.deviceStatuses[devId];
  const entry = STATE.devices.find(d => d.device && d.device.id === devId);
  if (entry && entry.status) return entry.status;
  return { deviceId: devId, transport: 'offline', online: false, rttMs: 0, mode: STATE.ui.transportMode };
}

function transportLabel(st) {
  switch (st && st.transport) {
    case 'lan-direct': return { text: '局域网直连', cls: 'green' };
    case 'p2p-direct': return { text: 'P2P 直连', cls: 'green' };
    case 'relay': return { text: '加密中继', cls: 'blue' };
    case 'connecting': return { text: '连接中', cls: 'amber' };
    default: return { text: '离线', cls: 'red' };
  }
}

const RFC3489_LABELS = {
  open_internet: '开放互联网 (Open Internet)',
  full_cone: '全锥形 NAT (Full Cone)',
  restricted_cone: '限制锥形 NAT (Restricted Cone)',
  port_restricted_cone: '端口限制锥形 NAT (Port-Restricted Cone)',
  symmetric: '对称型 NAT (Symmetric)',
  udp_firewall: 'UDP 防火墙 (UDP Blocked)',
  unknown: '未知',
  no_response: '无响应（STUN 不可达）',
  unsupported: '不支持检测',
};

const MAPPING_LABELS = {
  endpoint_independent: '端点无关映射 (EIM)',
  address_dependent: '地址相关映射 (ADM)',
  address_port_dependent: '地址与端口相关映射 (APDM)',
  unknown: '未知',
  no_response: '无响应',
  unsupported: '不支持',
};

const FILTER_LABELS = {
  endpoint_independent: '端点无关过滤 (EIF)',
  address_dependent: '地址相关过滤 (ADF)',
  address_port_dependent: '地址与端口相关过滤 (APDF)',
  unknown: '未知',
  no_response: '无响应',
  unsupported: '不支持',
};

const SAMPLE_LABELS = { stable: '端口映射稳定', linear: '线性端口递增', varies: '端口变化不规律' };

function themeIsLight() {
  const t = STATE.prefs.theme;
  if (t === 'light') return true;
  if (t === 'dark') return false;
  return !!(window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches);
}

// ---------- Dock & Panel scaffolding ----------

const TABS = [
  { id: 'devices', label: '设备' },
  { id: 'transport', label: '链路 / NAT' },
  { id: 'transfers', label: '文件助手' },
  { id: 'queue', label: '回执与离线队列' },
  { id: 'settings', label: '设置' },
];

function mount() {
  if (root) return;
  if (document.head && !document.querySelector('link[rel~="icon"]')) {
    const icon = document.createElement('link');
    icon.rel = 'icon';
    icon.href = 'data:image/svg+xml,' + encodeURIComponent(
      '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="8" fill="#3054cc"/><path d="m7 10 6 6-6 6m9 0h9" fill="none" stroke="white" stroke-width="3"/></svg>');
    document.head.appendChild(icon);
  }
  root = document.createElement('div');
  root.id = 'codexrm-root';
  if (themeIsLight()) root.classList.add('crm-light');
  root.innerHTML = `
    <div class="crm-dock" id="crm-dock"></div>
    <div class="crm-panel" id="crm-panel" style="display:none"></div>
    <div class="crm-snag-diag" id="crm-snag-diag" style="display:none"></div>
    <div class="crm-toast-stack" id="crm-toast-stack"></div>
  `;
  (document.body || document.documentElement).appendChild(root);
  dockEl = root.querySelector('#crm-dock');
  panelEl = root.querySelector('#crm-panel');
  const snagEl = root.querySelector('#crm-snag-diag');
  toastStackEl = root.querySelector('#crm-toast-stack');

  // Native window drag & double-click maximize across the top 44px bar (even on error screens).
  const isInteractive = el => !!(el && el.closest && el.closest('button,a,input,select,textarea,[role="button"],[role="menuitem"],[role="tab"],[contenteditable="true"],.ProseMirror,#crm-panel,#crm-snag-diag,.crm-toast-stack'));
  document.addEventListener('mousedown', e => {
    if (e.button !== 0 || e.detail > 1) return;
    const inTopBar = e.clientY >= 0 && e.clientY <= 44;
    const onDockBg = e.target === dockEl || (e.target && e.target.classList && e.target.classList.contains('crm-dock-sep'));
    if ((inTopBar || onDockBg) && !isInteractive(e.target)) {
      window.CodexRM?.postNative?.('window:startDrag', {});
    }
  }, true);
  document.addEventListener('dblclick', e => {
    if (e.button !== 0) return;
    const inTopBar = e.clientY >= 0 && e.clientY <= 44;
    if (inTopBar && !isInteractive(e.target)) {
      window.CodexRM?.postNative?.('window:toggleMaximize', {});
    }
  }, true);

  // Surface exact JS error when React falls back to "ChatGPT hit a snag".
  function updateSnagDiag() {
    if (!snagEl || document.hidden) return;
    const text = document.querySelector('#root')?.textContent || '';
    if (!/hit a snag/i.test(text)) { snagEl.style.display = 'none'; return; }
    const errs = window.CodexRM?.getDebug?.().errors || [];
    const last = errs.slice(-3).map(x => `[${x.kind}] ${x.message}`).join('\n') || '未捕获到具体 JS 异常，可点击 DevTools 查看 Console';
    snagEl.innerHTML = `
      <div class="crm-snag-head"><strong>CodexRM 诊断信息</strong><span>可拖动上方空白栏移动窗口</span></div>
      <pre class="crm-snag-pre">${esc(last)}</pre>
      <div class="crm-snag-actions">
        <button class="crm-btn crm-xs" data-snag="copy">复制诊断</button>
        <button class="crm-btn crm-xs" data-snag="devtools">打开 DevTools</button>
        <button class="crm-btn crm-xs crm-primary" data-snag="reload">重新加载</button>
      </div>
    `;
    snagEl.style.display = 'block';
  }
  snagEl.addEventListener('click', async e => {
    const b = e.target.closest('button[data-snag]');
    if (!b) return;
    if (b.dataset.snag === 'reload') window.location.reload();
    else if (b.dataset.snag === 'devtools') window.CodexRM?.postNative?.('app:openDevTools', {});
    else if (b.dataset.snag === 'copy') {
      const pre = snagEl.querySelector('.crm-snag-pre')?.textContent || '';
      try { await navigator.clipboard.writeText(pre); toast('诊断信息已复制', '', 'ok'); } catch (_) {}
    }
  });
  window.addEventListener('codexrm:renderer-error', () => setTimeout(updateSnagDiag, 120));
  setInterval(updateSnagDiag, 5000);

  dockEl.addEventListener('mousedown', e => {
    // Preserve the renderer selection until the read button receives its click.
    if (e.target.closest('[data-dock="speech"]')) e.preventDefault();
  });
  dockEl.addEventListener('click', onDockClick);
  panelEl.addEventListener('click', onPanelClick);
  panelEl.addEventListener('change', onPanelChange);
  window.matchMedia?.('(prefers-color-scheme: light)').addEventListener?.('change', () => {
    if (STATE.prefs.theme !== 'system') return;
    window.CodexRM.setTheme('system');
    root.classList.toggle('crm-light', themeIsLight());
  });
  panelEl.addEventListener('input', onPanelInput);
  panelEl.addEventListener('paste', e => {
    if (e.target.dataset.field !== 'pairInput') return;
    const image = Array.from(e.clipboardData?.files || []).find(f => f.type.startsWith('image/'));
    if (image) { e.preventDefault(); void decodeQrFromImageFile(image); }
  });
  panelEl.addEventListener('keydown', e => {
    if (e.key === 'Enter' && e.target && e.target.dataset && e.target.dataset.enterAction) {
      e.preventDefault();
      handleAction(e.target.dataset.enterAction, e.target);
    }
  });
  toastStackEl.addEventListener('click', onToastClick);

  window.addEventListener('codexrm:open-panel', e => {
    openPanel((e.detail && e.detail.panel) || 'devices');
  });
  window.addEventListener('codexrm:close-panel', () => closePanel());
  window.addEventListener('pagehide', stopOverlayMedia);
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) closeQrCamera();
  });
  window.addEventListener('keydown', e => {
    if (e.key === 'F12' || ((e.ctrlKey || e.metaKey) && e.shiftKey && (e.key === 'I' || e.key === 'i'))) {
      e.preventDefault();
      window.CodexRM?.postNative?.('app:openDevTools', {});
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.shiftKey && (e.key === 'R' || e.key === 'r')) {
      e.preventDefault();
      STATE.ui.open ? closePanel() : openPanel(STATE.ui.tab || 'devices');
    } else if (e.key === 'Escape') {
      if (qrCamera) { e.preventDefault(); closeQrCamera(); }
      else if (STATE.ui.open) closePanel();
      else stopSpeech();
    }
  });

  renderDock();
}

function onDockClick(e) {
  const btn = e.target.closest('button[data-dock]');
  if (!btn) return;
  const k = btn.dataset.dock;
  if (k === 'speech') {
    if (speechJob) stopSpeech();
    else speakText(selectedOrLatestReply());
    return;
  }
  if (k === 'win-min') { window.CodexRM?.postNative?.('window:minimize', {}); return; }
  if (k === 'win-max') { window.CodexRM?.postNative?.('window:toggleMaximize', {}); return; }
  if (k === 'win-close') { window.CodexRM?.postNative?.('window:close', {}); return; }
  if (k === 'toggle-collapse') {
    STATE.ui.dockCollapsed = !STATE.ui.dockCollapsed;
    if (STATE.ui.dockCollapsed) stopSpeech();
    renderDock();
    return;
  }
  if (k === 'hide-dock') {
    STATE.ui.dockCollapsed = true;
    closePanel();
    toast('CodexRM 面板已收起', '按 Ctrl+Shift+R 可随时打开 CodexRM 面板', 'info');
    return;
  }
  if (k === 'open-or-toggle') {
    if (STATE.ui.open) closePanel();
    else openPanel(STATE.ui.tab || 'devices');
    return;
  }
  if (STATE.ui.open && STATE.ui.tab === k) closePanel();
  else openPanel(k);
}

function openPanel(tab, opts = {}) {
  closeQrCamera();
  STATE.ui.open = true;
  STATE.ui.tab = TABS.some(t => t.id === tab) ? tab : 'devices';
  if (opts.wide !== undefined) STATE.ui.wide = opts.wide;
  notice(null, '');
  renderDock();
  renderPanel();
  hydrateAfterOpen();
}

function closePanel() {
  stopOverlayMedia();
  STATE.ui.open = false;
  renderDock();
  renderPanel();
}

function stopOverlayMedia() {
  closeQrCamera();
  stopSpeech();
}

function setActiveDevice(id) {
  if (STATE.activeDeviceId === id) return;
  stopOverlayMedia();
  STATE.activeDeviceId = id;
  const ui = STATE.ui;
  ui.workspaceList = ui.dirListing = ui.browseWorkspaces = ui.browseData = null;
  ui.workspacePath = ui.browseWorkspace = ui.browsePath = '';
  // Invalidate in-flight requests even if the user switches back to the same device.
  ui.browseSequence++;
  ui.workspaceSaveSequence++;
  ui.workspaceListSequence++;
  ui.fileListSequence++;
  // Soft refresh skips focused inputs, which can still contain paths from the old device.
  if (ui.open && (ui.tab === 'transport' || ui.tab === 'transfers')) renderPanel();
}

function hydrateAfterOpen() {
  const tab = STATE.ui.tab;
  if (tab === 'transport' && STATE.activeDeviceId && !STATE.ui.workspaceList) {
    browseWorkspace().catch(e => toast('工作区读取失败', e.message, 'warn'));
  } else if (tab === 'queue') loadReceiptsAndOffline();
  else if (tab === 'settings') {
    api('/api/client/update').then(u => { STATE.update = u; updateDynamicSections(); }).catch(() => {});
    loadModelCatalog(false);
  }
}

function renderDock() {
  if (!dockEl) return;
  dockEl.classList.toggle('crm-collapsed', STATE.ui.dockCollapsed);
  root.classList.toggle('crm-light', themeIsLight());
  const st = deviceStatus(STATE.activeDeviceId);
  const tl = transportLabel(st);
  const dev = activeDevice();
  const devCount = STATE.devices.length;
  const runningTransfers = STATE.transfers.filter(t => t.deviceId === STATE.activeDeviceId && (t.status === 'running' || t.status === 'queued')).length;
  const unconfirmed = STATE.receipts.filter(r => r.status === 'pending' && (!STATE.activeDeviceId || r.deviceId === STATE.activeDeviceId)).length;
  const offlineCount = STATE.offline.filter(o => o.status === 'queued' && (!STATE.activeDeviceId || o.deviceId === STATE.activeDeviceId)).length;
  const dotCls = st.online ? 'ok' : (st.transport === 'connecting' ? 'warn' : 'off');
  const detachText = detachCountdownText(st);

  if (STATE.ui.dockCollapsed) {
    dockEl.innerHTML = `
      <button data-dock="open-or-toggle" title="CodexRM 远程客户端 (Ctrl+Shift+R)"><span class="crm-dot ${dotCls}"></span><span class="crm-brand">RM</span></button>
      <button data-dock="toggle-collapse" title="展开快捷栏">▸</button>
    `;
    return;
  }

  dockEl.innerHTML = `
    <button data-dock="devices" class="${STATE.ui.open && STATE.ui.tab === 'devices' ? 'crm-active' : ''}" title="多设备切换与配对">
      <span class="crm-dot ${dotCls}"></span><span class="crm-dock-label">${esc(dev ? dev.alias || dev.agentName : '未配对')}</span>
      <span class="crm-count-pill">${devCount}</span>
    </button>
    <button data-dock="transport" class="${STATE.ui.open && STATE.ui.tab === 'transport' ? 'crm-active' : ''}" title="连接链路与 NAT 诊断">
      <span class="crm-dock-label">${esc(tl.text)}</span>
      ${st.rttMs > 0 ? `<span style="opacity:.8;font-size:11px">${Number(st.rttMs)}ms</span>` : ''}
      ${detachText ? `<span style="font-size:11px;color:var(--crm-amber)">${esc(detachText)}</span>` : ''}
    </button>
    <button data-dock="transfers" class="${STATE.ui.open && STATE.ui.tab === 'transfers' ? 'crm-active' : ''}" title="文件传输助手">
      <span class="crm-dock-label">收发</span>
      ${runningTransfers ? `<span class="crm-count-pill">${runningTransfers}</span>` : ''}
    </button>
    <button data-dock="queue" class="${STATE.ui.open && STATE.ui.tab === 'queue' ? 'crm-active' : ''}" title="投递回执与离线待发队列">
      <span class="crm-dock-label">队列</span>
      ${unconfirmed + offlineCount ? `<span class="crm-count-pill">${unconfirmed + offlineCount}</span>` : ''}
    </button>
    ${speechPrefs.enabled ? `<button data-dock="speech" class="${speechJob ? 'crm-active' : ''}" aria-pressed="${!!speechJob}" title="${speechJob ? '停止朗读' : (speechPrefs.engine === 'system' ? '使用系统离线语音朗读选中文字或最新助手回复' : '使用官方接口朗读选中文字或最新助手回复')}">${speechJob ? '停止朗读' : '朗读回复'}</button>` : ''}
    <button data-dock="settings" class="${STATE.ui.open && STATE.ui.tab === 'settings' ? 'crm-active' : ''}" title="外观、壁纸、声音与更新">设置</button>
    <button data-dock="toggle-collapse" title="收起快捷栏" style="padding:5px 7px">▾</button>
    <span class="crm-dock-sep" aria-hidden="true"></span>
    <button data-dock="win-min" class="crm-win-btn" title="最小化" aria-label="最小化">─</button>
    <button data-dock="win-max" class="crm-win-btn" title="最大化 / 还原" aria-label="最大化或还原">□</button>
    <button data-dock="win-close" class="crm-win-btn crm-win-close" title="关闭窗口" aria-label="关闭窗口">×</button>
  `;
}

function detachCountdownText(st) {
  if (!st) return '';
  if (st.relayParked) return '中继已断开';
  if (st.detachAt) {
    const remain = Math.max(0, (Number(st.detachAt) - Date.now()) / 1000);
    return `脱钩 ${remain.toFixed(0)}s`;
  }
  return '';
}

function renderPanel() {
  if (!panelEl) return;
  panelEl.style.display = STATE.ui.open ? 'flex' : 'none';
  panelEl.classList.toggle('crm-wide', STATE.ui.wide);
  if (!STATE.ui.open) return;

  const currentTab = TABS.find(t => t.id === STATE.ui.tab) || TABS[0];
  panelEl.innerHTML = `
    <div class="crm-panel-head">
      <div class="crm-panel-title">
        <span>${esc(currentTab.label)}</span>
        ${renderHeaderBadge()}
      </div>
      <div class="crm-head-actions">
        <button class="crm-btn crm-ghost crm-xs" data-act="toggle-wide" title="切换面板宽度">${panelEl.classList.contains('crm-wide') ? '窄屏' : '宽屏'}</button>
        <button class="crm-btn crm-ghost crm-xs" data-act="close-panel" title="关闭 (Esc)">✕</button>
      </div>
    </div>
    <div class="crm-tabs">
      ${TABS.map(t => `<button class="crm-tab ${STATE.ui.tab === t.id ? 'crm-active' : ''}" data-tab="${t.id}">${t.label}</button>`).join('')}
    </div>
    <div class="crm-body" id="crm-panel-body">${renderTabContent()}</div>
    <div class="crm-foot">
      <span>CodexRM 纯远程客户端 · 不启动本机 Codex/Agent</span>
      <span>Ctrl+Shift+R</span>
    </div>
  `;
}

function renderHeaderBadge() {
  const st = deviceStatus(STATE.activeDeviceId);
  const tl = transportLabel(st);
  return `<span class="crm-badge ${tl.cls}">${esc(tl.text)}</span>`;
}

function renderTabContent() {
  const noticeHtml = STATE.ui.notice
    ? `<div class="crm-banner ${STATE.ui.notice.kind}">${esc(STATE.ui.notice.text)}</div>` : '';
  switch (STATE.ui.tab) {
    case 'devices': return noticeHtml + renderDevicesTab();
    case 'transport': return noticeHtml + renderTransportTab();
    case 'transfers': return noticeHtml + renderTransfersTab();
    case 'queue': return noticeHtml + renderQueueTab();
    case 'settings': return noticeHtml + renderSettingsTab();
    default: return noticeHtml;
  }
}

// Live updates never overwrite inputs the user is currently editing.
function scheduleSoftRefresh() {
  if (!STATE.ui.open) {
    renderDock();
    return;
  }
  renderDock();
  const active = document.activeElement;
  const isTyping = active && panelEl && panelEl.contains(active) &&
    (active.tagName === 'INPUT' || active.tagName === 'TEXTAREA' || active.tagName === 'SELECT');
  if (isTyping) {
    updateDynamicSections();
    return;
  }
  if (panelRenderTimer) return;
  panelRenderTimer = setTimeout(() => {
    panelRenderTimer = null;
    if (!STATE.ui.open || panelEl?.querySelector('details[open]') || panelEl?.querySelector('input:focus,textarea:focus,select:focus')) return;
    const scroll = panelEl.querySelector('#crm-panel-body')?.scrollTop || 0;
    renderPanel();
    const body = panelEl.querySelector('#crm-panel-body');
    if (body) body.scrollTop = scroll;
  }, 180);
}

function updateDynamicSections() {
  renderDock();
}

setInterval(() => {
  if (STATE.ui.open && STATE.ui.tab === 'transport') {
    const st = deviceStatus(STATE.activeDeviceId);
    if (st.detachAt && !st.relayParked) updateDynamicSections();
  }
}, 1000);

// ---------- Devices & Pairing ----------

function renderDevicesTab() {
  const cards = STATE.devices.map(entry => {
    const d = entry.device || {};
    const st = entry.status || deviceStatus(d.id);
    const tl = transportLabel(st);
    const active = d.id === STATE.activeDeviceId;
    const info = (STATE.capabilities[d.id] || (st.info || {}));
    return `
      <div class="crm-card ${active ? 'crm-accent' : ''}" data-device-card="${esc(d.id)}">
        <div class="crm-card-title">
          <span>${active ? '● ' : '○ '}${esc(d.alias || d.agentName || '远程电脑')}</span>
          <span class="crm-badge ${tl.cls}">${esc(tl.text)}</span>
        </div>
        <div class="crm-sub">${esc(d.server)} · Agent ${esc(d.agentName || d.agentId || '').slice(0, 40)}</div>
        <div class="crm-sub">
          ${st.online ? '在线' : (st.transport === 'connecting' ? '连接中' : '离线')} ·
          ${d.secure ? 'Noise 端到端加密' : '兼容中继模式'} ·
          RTT ${st.rttMs || 0}ms
        </div>
        <div class="crm-row-tight">
          <button class="crm-btn crm-xs ${active ? 'crm-primary' : ''}" data-act="switch-device" data-id="${esc(d.id)}">${active ? '当前选中' : '切换到此电脑'}</button>
          <button class="crm-btn crm-xs" data-act="toggle-connect" data-id="${esc(d.id)}">${st.online || st.relayConnected || st.transport === 'connecting' ? '断开' : '连接'}</button>
          <button class="crm-btn crm-xs" data-act="rename-device" data-id="${esc(d.id)}">重命名</button>
          <button class="crm-btn crm-xs crm-danger" data-act="remove-device" data-id="${esc(d.id)}" title="撤销该设备在中继上的授权并移除">移除并撤销</button>
        </div>
        <details style="margin-top:8px">
          <summary style="cursor:pointer;font-size:12px;color:var(--crm-muted)">模型 / 推理强度 / 沙盒默认值</summary>
          <div class="crm-grid2">
            <div>
              <label class="crm-label">沙盒模式</label>
              <select class="crm-input" data-device-setting="sandbox" data-id="${esc(d.id)}">
                ${['workspace-write', 'read-only', 'danger-full-access'].map(v => `<option value="${v}" ${(d.sandbox || 'workspace-write') === v ? 'selected' : ''}>${v}</option>`).join('')}
              </select>
            </div>
            <div>
              <label class="crm-label">审批策略</label>
              <select class="crm-input" data-device-setting="approvalPolicy" data-id="${esc(d.id)}">
                ${['on-request', 'on-failure', 'untrusted', 'never'].map(v => `<option value="${v}" ${(d.approvalPolicy || 'on-request') === v ? 'selected' : ''}>${v}</option>`).join('')}
              </select>
            </div>
            <div>
              <label class="crm-label">模型（留空为默认）</label>
              <input class="crm-input" data-device-setting="model" data-id="${esc(d.id)}" value="${esc(d.model || '')}" placeholder="默认模型" />
            </div>
            <div>
              <label class="crm-label">推理强度</label>
              <select class="crm-input" data-device-setting="effort" data-id="${esc(d.id)}">
                ${['', 'low', 'medium', 'high', 'xhigh'].map(v => `<option value="${v}" ${(d.effort || '') === v ? 'selected' : ''}>${v || '默认'}</option>`).join('')}
              </select>
            </div>
          </div>
          <div class="crm-row-tight"><button class="crm-btn crm-xs crm-primary" data-act="save-device-settings" data-id="${esc(d.id)}">保存此电脑默认参数</button></div>
          ${info && info.directFiles !== undefined ? `<div class="crm-sub">远程文件管理: ${info.directFiles ? '已开启' : '未开启（仍支持提及文件下载与内联图表）'}</div>` : ''}
        </details>
      </div>
    `;
  }).join('');

  const pp = STATE.ui.pairPreview;
  const cleartextHtml = (pp && pp.requiresCleartextWarning)
    ? `<div class="crm-banner warn">
        <div><b>明文连接警告：</b>中继服务器使用 http://。建议使用 https:// 地址以保护传输链路。</div>
        <label class="crm-check"><input type="checkbox" id="crm-pair-cleartext" ${STATE.ui.pairAllowCleartext ? 'checked' : ''} /> 我已了解风险，允许通过 http:// 明文地址配对</label>
      </div>` : '';

  const qrHtml = STATE.ui.showPairQr ? `
    <div class="crm-hr"></div>
    <div class="crm-card-title">二维码预览</div>
    <div class="crm-row-tight">
      <input class="crm-input" id="crm-qr-text" value="${esc(STATE.ui.qrText || STATE.ui.pairInput || '')}" placeholder="输入要生成二维码的内容或配对码" />
      <button class="crm-btn crm-xs" data-act="generate-qr" style="margin-top:6px">生成</button>
    </div>
    ${STATE.ui.qrDataUrl ? `<div class="crm-qr-box"><img src="${esc(STATE.ui.qrDataUrl)}" alt="配对二维码" /><div class="crm-sub">使用手机或另一台 CodexRM 客户端扫描此二维码即可导入配对信息。</div></div>` : ''}
  ` : '';

  return `
    <div class="crm-card">
      <div class="crm-card-title">多设备切换</div>
      <div class="crm-sub">在多台已配对的电脑之间一键切换。切换时 Codex 前端会针对所选远程电脑重新加载会话列表；每台设备记住自己的模型、推理强度与沙盒配置。</div>
    </div>
    <div id="crm-device-list">
      ${cards || '<div class="crm-empty">还没有已配对的远程电脑。使用下方配对链接或配对码添加第一台电脑。</div>'}
    </div>
    <div class="crm-hr"></div>
    <div class="crm-card">
      <div class="crm-card-title">配对远程电脑</div>
      <div class="crm-sub">支持粘贴完整配对链接（<span class="crm-mono">https://…/#pair=rm2…</span>）、<span class="crm-mono">codexrm://</span> 链接、安全码 <span class="crm-mono">rm2.…</span> 或短配对码。</div>
      <label class="crm-label">配对码或配对链接</label>
      <textarea class="crm-input" id="crm-pair-input" data-field="pairInput" placeholder="rm2.route_… 或 https://…/#pair=rm2… 或短配对码">${esc(STATE.ui.pairInput)}</textarea>
      <div class="crm-grid2">
        <div>
          <label class="crm-label">中继服务器地址（裸码必填/自动填充）</label>
          <input class="crm-input" id="crm-pair-server" data-field="pairServer" value="${esc(STATE.ui.pairServer)}" placeholder="https://your-relay.example" />
        </div>
        <div>
          <label class="crm-label">备注名称（可选）</label>
          <input class="crm-input" id="crm-pair-alias" data-field="pairAlias" value="${esc(STATE.ui.pairAlias)}" placeholder="例如：办公室工作站" />
        </div>
      </div>
      ${cleartextHtml}
      ${STATE.ui.pairPreview && STATE.ui.pairPreview.valid !== false && !STATE.ui.pairPreview.error ? `
        <div class="crm-banner ok" style="margin-top:8px">
          已识别：${STATE.ui.pairPreview.kind === 'secure' ? '安全配对（rm2 + Noise NNpsk0）' : '兼容配对码'} · 服务器 ${esc(STATE.ui.pairPreview.server)}
          · 配对码 <span class="crm-mono">${esc(STATE.ui.pairPreview.maskedCode || '')}</span>
        </div>` : ''}
      <div class="crm-row">
        <button class="crm-btn" data-act="pair-preview" ${STATE.ui.pairBusy ? 'disabled' : ''}>解析预览</button>
        <button class="crm-btn" data-act="paste-pair" ${STATE.ui.pairBusy ? 'disabled' : ''}>粘贴剪贴板</button>
        <button class="crm-btn" data-act="scan-qr-file" ${STATE.ui.pairBusy ? 'disabled' : ''}>从二维码图片识别</button>
        <button class="crm-btn" data-act="scan-qr-camera" aria-haspopup="dialog" ${STATE.ui.pairBusy ? 'disabled' : ''}>摄像头扫码</button>
        <button class="crm-btn crm-primary" data-act="do-pair" ${STATE.ui.pairBusy ? 'disabled' : ''}>${STATE.ui.pairBusy ? '配对加密握手中…' : '配对并连接'}</button>
        <button class="crm-btn crm-ghost" data-act="toggle-pair-qr">${STATE.ui.showPairQr ? '收起二维码' : '显示二维码'}</button>
      </div>
      <input type="file" id="crm-qr-file" accept="image/*" style="display:none" />
      ${qrHtml}
    </div>
  `;
}

// ---------- Transport & NAT ----------

async function browseWorkspace(path = '') {
  const deviceId = STATE.activeDeviceId;
  if (!deviceId) return;
  const params = new URLSearchParams(path ? { path } : { rootsOnly: '1' });
  const seq = ++STATE.ui.browseSequence;
  const result = await api(`/api/client/devices/${encodeURIComponent(deviceId)}/fs?${params}`);
  if (deviceId !== STATE.activeDeviceId || seq !== STATE.ui.browseSequence) return;
  checked(result);
  STATE.ui.workspaceList = result.result || result;
  STATE.ui.workspacePath = STATE.ui.workspaceList.path || '';
  renderPanel();
}

function renderWorkspacePicker() {
  const page = STATE.ui.workspaceList;
  const current = STATE.ui.workspacePath;
  const entries = page?.path ? page.directories : page?.roots;
  const dirs = (entries || page?.workspacesRaw?.workspaces || []).map(dir =>
    `<button class="crm-btn crm-xs" data-act="workspace-browse" data-path="${esc(dir.path)}" title="${esc(dir.path)}">${esc(dir.name || dir.path)}</button>`
  ).join('');
  return `
    <div class="crm-card">
      <div class="crm-card-title">远程工作区
        <button class="crm-btn crm-xs" data-act="workspace-browse">查看盘符</button>
      </div>
      ${page?.manualFallback ? '<div class="crm-sub">目录浏览不可用，可输入电脑上的完整路径。</div>' : ''}
      ${page?.path ? `<button class="crm-btn crm-xs" data-act="workspace-browse" data-path="${esc(page.parent || '')}">上一级</button>` : ''}
      <div class="crm-row-tight crm-directories">${dirs}</div>
      <div class="crm-row">
        <input class="crm-input" data-field="workspacePath" aria-label="远程工作区" value="${esc(current)}" placeholder="电脑上的完整目录路径">
        <button class="crm-btn crm-xs crm-primary" data-act="workspace-select">设为默认</button>
      </div>
      <div class="crm-sub">保存后重新载入，新对话使用所选目录。</div>
    </div>`;
}

async function retryDirect(deviceId) {
  if (!deviceId || STATE.ui.retrying) return;
  STATE.ui.retrying = true;
  renderPanel();
  const base = `/api/client/devices/${encodeURIComponent(deviceId)}/transport`;
  try {
    // A relay-only device must opt into auto mode first. Changing the mode
    // already wakes the negotiator. In auto mode use the explicit retry flag.
    const body = deviceStatus(deviceId).mode === 'relay' ? { mode: 'auto' } : { mode: 'auto', retry: true };
    checked(await api(base, { method: 'POST', body }));
    toast('正在重新协商直连', '', 'info');
  } finally {
    STATE.ui.retrying = false;
    await refreshBootstrap();
    renderPanel();
  }
}

async function verifyOwnership(deviceId, threadId) {
  const reply = checked(await api(`/api/client/devices/${encodeURIComponent(deviceId)}/rpc`, {
    method: 'POST', body: { method: 'thread/resume', params: { threadId, excludeTurns: true }, allowCached: false },
  }));
  const result = reply.result;
  return !reply.cached && !reply.readOnly && !reply.conflict && !result?.readOnly && !result?.conflict &&
    result?.thread?.id === threadId && !result.thread.readOnly && !result.thread.codexrmProviderUnavailable;
}

function renderTransportTab() {
  const dev = activeDevice();
  const st = deviceStatus(STATE.activeDeviceId);
  const tl = transportLabel(st);
  const mode = st.mode || STATE.ui.transportMode || 'auto';
  const now = Date.now();
  let detachLine = '非局域网直连或普通中继下保持中继在线。';
  if (st.relayParked) detachLine = '局域网直连已稳定运行，RM 中继 WebSocket 已断开（独立 LAN 保活，断开中继不影响当前直连）。';
  else if (st.detachAt) detachLine = `局域网直连已建立，中继将于 ${Math.max(0, ((st.detachAt - now) / 1000)).toFixed(1)} 秒后自动脱钩。`;

  return `
    <div class="crm-card crm-accent">
      <div class="crm-card-title"><span>当前链路：${esc(tl.text)}</span><span class="crm-badge ${tl.cls}">${st.online ? '可用' : '未就绪'}</span></div>
      <div class="crm-kv">
        <div>当前设备</div><div>${esc(dev ? ((dev.alias || dev.agentName) + ' · ' + dev.server) : '未选择设备')}</div>
        <div>中继连接</div><div>${st.relayConnected ? '已连接' : '未连接'} ${st.relayParked ? '（已为直连脱钩）' : ''}</div>
        <div>Noise 加密</div><div>${st.secureReady ? '已建立端到端加密通道' : '未就绪'}</div>
        <div>电脑 Agent</div><div>${st.agentOnline ? '在线' : '离线 / 未知'}</div>
        <div>往返延迟 RTT</div><div>${st.rttMs || 0} ms</div>
        <div>直连尝试 / 成功</div><div>${st.attempts || 0} / ${st.directSuccesses || 0}</div>
        <div>最近直连信息</div><div class="crm-mono">${esc(st.lastDirectReason || '—')}</div>
        <div>直连保活与脱钩</div><div>${esc(detachLine)}</div>
      </div>
    </div>

    <div class="crm-card">
      <div class="crm-card-title">传输模式</div>
      <label class="crm-check"><input type="radio" name="crm-transport-mode" value="auto" ${mode !== 'relay' ? 'checked' : ''} /> 自动（优先局域网 / P2P 直连，失败回退中继）</label><br/>
      <label class="crm-check"><input type="radio" name="crm-transport-mode" value="relay" ${mode === 'relay' ? 'checked' : ''} /> 仅使用加密中继（主动断开当前 P2P/LAN 直连）</label>
      <div class="crm-row">
        <button class="crm-btn crm-xs" data-act="transport-mode" data-mode="auto" ${mode === 'auto' ? 'disabled' : ''}>设为自动直连</button>
        <button class="crm-btn crm-xs" data-act="transport-mode" data-mode="relay" ${mode === 'relay' ? 'disabled' : ''}>强制仅中继</button>
        <button class="crm-btn crm-xs" data-act="reconnect-direct" ${STATE.ui.retrying || !dev ? 'disabled' : ''}>重试直连</button>
      </div>
    </div>

    <div class="crm-card">
      <div class="crm-card-title">NAT 类型诊断</div>
      <div class="crm-sub">通过中继同时检测本机与远程电脑 Agent 的 RFC 3489 / RFC 5780 映射与过滤行为（最长约 15 秒）。</div>
      <div class="crm-row">
        <button class="crm-btn crm-primary" data-act="run-nat" ${STATE.ui.natLoading ? 'disabled' : ''}>${STATE.ui.natLoading ? '正在检测 NAT…' : '开始 NAT 诊断'}</button>
        ${STATE.ui.nat && STATE.ui.nat.retryAtMs ? `<span class="crm-sub">可重试时间：${esc(fmtTime(STATE.ui.nat.retryAtMs))}</span>` : ''}
      </div>
      <div id="crm-nat-result" style="margin-top:10px">${renderNatResult()}</div>
    </div>

    ${dev ? renderWorkspacePicker() : ''}
    <div class="crm-card">
      <div class="crm-card-title">会话被电脑端 Codex 占用？</div>
      <div class="crm-sub">当某个会话正在被电脑上的 Codex 桌面应用写入时，本客户端会自动回退到只读快照查看。需要在此设备继续对话时，可关闭电脑上的 Codex 桌面应用。</div>
      <div class="crm-row">
        <button class="crm-btn" data-act="close-desktop-codex">关闭电脑上的 Codex 桌面应用</button>
      </div>
    </div>
  `;
}

function renderNatReportHtml(title, r) {
  if (!r) return `<div class="crm-empty" style="padding:8px">${esc(title)}：未获得报告</div>`;
  const rfc = RFC3489_LABELS[r.rfc3489] || r.rfc3489 || '未知';
  const map = MAPPING_LABELS[r.mapping] || r.mapping || '未知';
  const filt = FILTER_LABELS[r.filtering] || r.filtering || '未知';
  const sample = r.mappingSample ? (SAMPLE_LABELS[r.mappingSample] || r.mappingSample) : '';
  return `
    <div class="crm-card" style="margin-bottom:8px">
      <div class="crm-card-title" style="font-size:12px">${esc(title)}</div>
      <div class="crm-kv">
        <div>RFC 3489 类型</div><div><b>${esc(rfc)}</b></div>
        <div>映射方式</div><div>${esc(map)}</div>
        <div>过滤方式</div><div>${esc(filt)}</div>
        ${sample ? `<div>端口映射样本</div><div>${esc(sample)}</div>` : ''}
      </div>
    </div>
  `;
}

function renderNatResult() {
  const n = STATE.ui.nat;
  if (!n) return '<div class="crm-sub">尚未运行 NAT 诊断。</div>';
  if (n.reason && !n.local && !n.agent) {
    return `<div class="crm-banner warn">诊断未完成：${esc(n.reason)}${n.usesP2PStun ? '（使用内置 P2P STUN 探测）' : ''}</div>`;
  }
  const symHint = (n.local && n.local.rfc3489 === 'symmetric') || (n.agent && n.agent.rfc3489 === 'symmetric')
    ? '<div class="crm-banner warn">检测到对称型 NAT（Symmetric），公网 P2P 打洞成功率可能降低；同局域网时会优先使用局域网直连。</div>' : '';
  return symHint +
    renderNatReportHtml('本机（Windows 客户端）NAT', n.local) +
    renderNatReportHtml('远程电脑（Agent）NAT', n.agent) +
    (n.reason ? `<div class="crm-sub">诊断说明：${esc(n.reason)}</div>` : '');
}

function renderTransfersTab() {
  const devId = STATE.activeDeviceId;
  const items = STATE.transfers.filter(t => t.deviceId === devId).sort((a, b) => (b.createdAt || 0) - (a.createdAt || 0)).slice(0, 60);
  const inboxEntries = (STATE.inbox[devId] || []);
  const links = window.CodexRM.mentionedFiles().filter(f => f.deviceId === devId).map(f =>
    `<div class="crm-row-tight">
      <span class="crm-file-name" title="${esc(f.path)}">${esc(f.title)}</span>
      <button class="crm-btn crm-xs" data-act="download-mentioned-file" data-device="${esc(devId)}" data-thread="${esc(f.threadId)}" data-path="${esc(f.path)}">下载</button>
    </div>`).join('');

  const itemHtml = items.map(t => {
    const dirIcon = t.direction === 'send' ? '⬆' : '⬇';
    const statusMap = {
      queued: ['', '排队中'], running: ['blue', '传输中'], done: ['green', '已完成'],
      error: ['red', '失败'], cancelled: ['amber', '已取消'],
    };
    const [cls, label] = statusMap[t.status] || ['', t.status];
    return `
      <div class="crm-card" data-transfer-card="${esc(t.id)}">
        <div class="crm-card-title" style="font-size:12px">
          <span>${dirIcon} ${esc(t.name)}</span>
          <span class="crm-badge ${cls}">${label}</span>
        </div>
        <div class="crm-sub">
          ${fmtBytes(t.transferred)} / ${fmtBytes(t.size)}
          ${t.speedBps && t.status === 'running' ? ' · ' + fmtSpeed(t.speedBps) : ''}
          · ${t.direction === 'send' ? '发送到电脑 Downloads' : (t.kind === 'assistant-recv' ? '电脑发来的文件（本机私密缓存）' : '工作区文件下载')}
        </div>
        ${t.status === 'running' || t.status === 'queued' ? `<div class="crm-progress"><div style="width:${Number(t.progress || 0)}%"></div></div>` : ''}
        ${t.error ? `<div class="crm-sub" style="color:var(--crm-red)">${esc(t.error)}</div>` : ''}
        <div class="crm-row-tight">
          ${(t.status === 'running' || t.status === 'queued') ? `<button class="crm-btn crm-xs crm-danger" data-act="cancel-transfer" data-id="${esc(t.id)}">取消</button>` : ''}
          ${t.status === 'done' ? `
            <button class="crm-btn crm-xs" data-act="save-transfer" data-id="${esc(t.id)}">另存为…</button>
            <button class="crm-btn crm-xs" data-act="open-transfer-file" data-id="${esc(t.id)}" data-path="${esc(t.localPath || '')}">打开</button>
            <button class="crm-btn crm-xs" data-act="reveal-transfer-file" data-id="${esc(t.id)}" data-path="${esc(t.localPath || '')}">在文件夹中显示</button>
          ` : ''}
        </div>
      </div>
    `;
  }).join('');

  const inboxHtml = inboxEntries.map(e => `
    <div class="crm-sub">• ${esc(e.name)} (${fmtBytes(e.size)})</div>
  `).join('');

  return `
    <div class="crm-card crm-accent">
      <div class="crm-card-title">文件传输助手（经 P2P / LAN 直连）</div>
      <div class="crm-sub">发送文件直达远程电脑 Downloads 文件夹；电脑端「发送到手机」收件箱的文件会自动同步到本机私密缓存目录（需 P2P/LAN 直连链路）。</div>
      <div class="crm-row">
        <button class="crm-btn crm-primary" data-act="send-file-to-computer">选择本地文件发送到电脑</button>
        <button class="crm-btn" data-act="sync-inbox">同步电脑收件箱</button>
      </div>
      <label class="crm-check"><input type="checkbox" id="crm-auto-receive" data-field="autoReceiveFiles" ${STATE.prefs.autoReceiveFiles ? 'checked' : ''} /> 自动接收电脑发来的文件到本机缓存</label>
      <div class="crm-sub" style="margin-top:6px">本机接收目录：<span class="crm-mono">%LOCALAPPDATA%\\CodexRM-Client\\received\\…</span></div>
      <input type="file" id="crm-assistant-file-input" multiple style="display:none" />
    </div>

    ${links ? `<div class="crm-card"><div class="crm-card-title">AI 回复中的文件</div>${links}</div>` : ''}
    ${inboxEntries.length ? `
      <div class="crm-card">
        <div class="crm-card-title">电脑待接收收件箱 (${inboxEntries.length})</div>
        ${inboxHtml}
      </div>` : ''}

    <div class="crm-card">
      <div class="crm-card-title"><span>远程文件浏览与下载</span><button class="crm-btn crm-xs" data-act="load-browse-workspaces">读取工作区</button></div>
      <div class="crm-sub">P2P/LAN 直连后可浏览电脑目录；未开启远程文件管理时仍可下载会话中提及的文件。</div>
      <div class="crm-grid2">
        <div>
          <label class="crm-label">工作区根目录 (workspace)</label>
          <input class="crm-input" id="crm-browse-ws" data-browse-field="workspace" value="${esc(STATE.ui.browseWorkspace || '')}" placeholder="远程工作区绝对路径" />
        </div>
        <div>
          <label class="crm-label">子路径 (path)</label>
          <input class="crm-input" id="crm-browse-path" data-browse-field="path" value="${esc(STATE.ui.browsePath || '')}" placeholder="留空或 . 查看根目录" />
        </div>
      </div>
      <div class="crm-row-tight">
        <button class="crm-btn crm-xs crm-primary" data-act="browse-files">浏览</button>
        <button class="crm-btn crm-xs" data-act="browse-up">上一级</button>
      </div>
      ${(STATE.ui.browseWorkspaces && STATE.ui.browseWorkspaces.length) ? `<div class="crm-row-tight">${STATE.ui.browseWorkspaces.map(w => `<button class="crm-btn crm-xs" data-act="browse-ws-select" data-ws="${esc(typeof w === 'string' ? w : (w.path || ''))}">${esc(typeof w === 'string' ? w : (w.name || w.path || ''))}</button>`).join('')}</div>` : ''}
      ${renderBrowseResults()}
    </div>

    <div class="crm-card">
      <div class="crm-card-title"><span>双向传输队列 (${items.length})</span><button class="crm-btn crm-xs" data-act="refresh-transfers">刷新</button></div>
      <div id="crm-transfer-list">${itemHtml || '<div class="crm-empty">暂无传输任务。点击上方「选择本地文件发送到电脑」开始。</div>'}</div>
    </div>
  `;
}

function renderBrowseResults() {
  const b = STATE.ui.browseData;
  if (!b) return '';
  if (b.directRequired) return `<div class="crm-banner warn" style="margin-top:8px">需建立 P2P / 局域网直连后才能直接浏览电脑文件。可在「链路」中切换为自动模式。${b.error ? ' (' + esc(b.error) + ')' : ''}</div>`;
  if (b.allowed === false) return `<div class="crm-banner warn" style="margin-top:8px">电脑端未开启远程文件管理。可下载上方 AI 回复中的文件。${b.error ? '<br/>' + esc(b.error) : ''}</div>`;
  const entries = (b.result && Array.isArray(b.result.entries)) ? b.result.entries : (Array.isArray(b.entries) ? b.entries : []);
  const rows = entries.slice(0, 120).map(e => {
    const nm = e.name || e.Name || '';
    const isDir = !!(e.directory || e.dir || e.Dir);
    return `<div class="crm-row" style="justify-content:space-between;margin-top:4px;padding:4px 6px;border-radius:6px;background:var(--crm-bg)">
      <span>${isDir ? '📁' : '📄'} ${esc(nm)} <span class="crm-sub" style="display:inline">${isDir ? '' : fmtBytes(e.size)}</span></span>
      ${isDir ? `<button class="crm-btn crm-xs" data-act="browse-enter" data-name="${esc(nm)}">打开</button>` : `<button class="crm-btn crm-xs" data-act="download-browse-file" data-name="${esc(nm)}">下载</button>`}
    </div>`;
  }).join('');
  return `<div style="margin-top:8px;max-height:260px;overflow-y:auto">${rows || '<div class="crm-sub">目录为空或路径不可读</div>'}</div>`;
}

// ---------- Receipts & Offline Queue ----------

function receiptBadge(r) {
  if (r.status === 'cancelled') return ['', '已取消'];
  if (r.status === 'failed') return ['red', '投递失败'];
  if (r.offline || r.kind === 'offline' || (r.offlineId && !r.autoSent && r.status === 'queued')) return ['amber', '本机待发'];
  if (r.remoteStatus === 'accepted') return ['green', '✓ 电脑已接收'];
  if (r.remoteStatus === 'queued') return ['blue', '✓ 电脑已排队'];
  if (r.remoteStatus === 'created') return ['amber', '已创建，待确认'];
  if (r.offlineId || r.status === 'queued') return ['amber', '本机待发'];
  return ['amber', '待核对'];
}

function renderQueueTab() {
  const receipts = STATE.receipts.filter(r => r.deviceId === STATE.activeDeviceId).slice(0, 80);
  const rHtml = receipts.map(r => {
    const [cls, label] = receiptBadge(r);
    return `
      <div class="crm-card">
        <div class="crm-card-title" style="font-size:12px">
          <span>${esc(r.preview || r.kind || '投递消息')}</span>
          <span class="crm-badge ${cls}">${label}</span>
        </div>
        <div class="crm-sub">回执 ID <span class="crm-mono">${esc(String(r.deliveryId || '').slice(0, 18))}…</span> · ${fmtTime(r.updatedAt || r.createdAt)}${r.remoteStatus ? ' · 电脑回执状态: ' + esc(r.remoteStatus) : ''}</div>
        ${r.error ? `<div class="crm-sub" style="color:${r.status === 'pending' ? 'var(--crm-amber)' : 'var(--crm-red)'}">${esc(r.error)}</div>` : ''}
        ${r.status === 'pending' || r.remoteStatus === 'created' ? `
          <div class="crm-row-tight">
            <button class="crm-btn crm-xs" data-act="refresh-receipt" data-delivery="${esc(r.deliveryId)}">核对回执状态（不重发）</button>
          </div>` : ''}
      </div>
    `;
  }).join('');

  const oItems = STATE.offline.filter(o => o.deviceId === STATE.activeDeviceId && o.status !== 'sent' && o.status !== 'cancelled');
  const oHtml = oItems.map(o => `
    <div class="crm-card crm-offline">
      <div class="crm-card-title">
        <span>${esc(o.status)} · 目标 ${esc(o.threadId || o.workspace || '新会话').slice(0, 24)} · ${fmtTime(o.createdAt)}</span>
        ${o.status === 'queued' ? `<button class="crm-btn crm-xs crm-danger" data-act="cancel-offline" data-id="${esc(o.id)}">取消</button>` : ''}
      </div>
      <div>${esc(o.text)}</div>
      ${o.error ? `<div class="crm-sub" style="color:var(--crm-amber);margin-top:4px">${esc(o.error)}</div>` : ''}
    </div>
  `).join('');

  return `
    <div class="crm-card">
      <div class="crm-card-title">离线待发队列</div>
      <div class="crm-sub">离线文本消息按目标会话先进先出保存；某一会话尚未确认的投递只会阻塞该会话，其他会话照常发送。可在未发出前取消。绝不在模糊结果下盲目重发。</div>
      <div class="crm-row">
        <button class="crm-btn crm-primary" data-act="flush-offline">立即尝试发送离线队列</button>
        <button class="crm-btn crm-xs" data-act="refresh-queue">刷新列表</button>
      </div>
      <div id="crm-offline-list" style="margin-top:10px">${oHtml || '<div class="crm-empty">当前没有离线待发送的消息。</div>'}</div>
    </div>

    <div class="crm-card">
      <div class="crm-card-title"><span>投递回执记录 (${receipts.length})</span><button class="crm-btn crm-xs" data-act="refresh-receipts">刷新</button></div>
      <div class="crm-sub" style="margin-bottom:8px">只有电脑确认接收或排队才显示对勾。结果未知时可核对回执，无需重新发送。</div>
      <div id="crm-receipt-list">${rHtml || '<div class="crm-empty">暂无投递回执记录。</div>'}</div>
    </div>
  `;
}

// ---------- Settings & Updates ----------

function currentLocaleChoice() {
  try {
    return window.CodexRM?.getLocale?.() || window.localStorage?.getItem('codexrm.locale') || 'zh-CN';
  } catch (_) {
    return 'zh-CN';
  }
}

async function loadModelCatalog(force = false) {
  if (!STATE.activeDeviceId || !window.CodexRM?.models?.list) return;
  if (STATE.ui.modelCatalogLoading) return;
  STATE.ui.modelCatalogLoading = true;
  STATE.ui.modelCatalogError = '';
  if (STATE.ui.open && STATE.ui.tab === 'settings') renderPanel();
  try {
    const res = await window.CodexRM.models.list({ force: !!force });
    STATE.ui.modelCatalog = res || null;
  } catch (e) {
    STATE.ui.modelCatalogError = String(e && e.message || e || '加载模型组失败');
  } finally {
    STATE.ui.modelCatalogLoading = false;
    if (STATE.ui.open && STATE.ui.tab === 'settings') renderPanel();
  }
}

function renderModelGroupsCard() {
  const cat = STATE.ui.modelCatalog;
  const groups = Array.isArray(cat?.groups) ? cat.groups : [];
  const selected = window.CodexRM?.models?.getSelection?.() || null;
  const body = STATE.ui.modelCatalogLoading
    ? '<div class="crm-sub">正在读取 CCSwitch 模型组与模型列表…</div>'
    : STATE.ui.modelCatalogError
      ? `<div class="crm-sub" style="color:var(--crm-red)">${esc(STATE.ui.modelCatalogError)}</div>`
      : !groups.length
        ? '<div class="crm-sub">暂未读取到额外模型组。点击「刷新模型组」重试，或直接打开输入框下方「选择模型」。</div>'
        : groups.map(g => {
            const models = Array.isArray(g.models) ? g.models : [];
            const activeBadge = g.isActiveGroup
              ? '<span class="crm-badge green">当前默认</span>'
              : (g.unavailable ? '<span class="crm-badge red">不可用</span>' : '<span class="crm-badge blue">CCSwitch</span>');
            const chips = models.length
              ? `<div class="crm-model-chips">${models.map(m => {
                  const raw = m.codexrmRawModel || m.model;
                  const pid = m.codexrmProviderId ?? g.id ?? '';
                  const isSel = selected && selected.providerId === pid && selected.model === raw;
                  return `<button class="crm-btn crm-xs ${isSel ? 'crm-primary' : ''}" data-act="select-model-group" data-provider-id="${esc(pid)}" data-model="${esc(raw)}" data-provider-name="${esc(g.name || '')}" ${g.unavailable ? 'disabled' : ''} title="${esc((g.name || '') + ' · ' + raw)}">${esc(m.rawDisplayName || raw)}</button>`;
                }).join('')}</div>`
              : `<div class="crm-sub">${esc(g.warning || '暂无可用模型')}</div>`;
            return `<div class="crm-model-group">
              <div class="crm-card-title"><span>${esc(g.name || '当前 Codex 配置')}</span>${activeBadge}</div>
              ${g.notes ? `<div class="crm-sub">${esc(g.notes)}</div>` : ''}
              ${g.warning && models.length ? `<div class="crm-sub" style="color:var(--crm-amber)">${esc(g.warning)}</div>` : ''}
              ${chips}
            </div>`;
          }).join('');
  return `
    <div class="crm-card">
      <div class="crm-card-title">
        <span>CCSwitch 模型组</span>
        <button class="crm-btn crm-xs" data-act="refresh-model-catalog" ${STATE.ui.modelCatalogLoading ? 'disabled' : ''}>刷新模型组</button>
      </div>
      <div class="crm-sub">输入框下方的「选择模型」已合并所有 CCSwitch 模型组；也可在此快速浏览并设为新对话默认模型。</div>
      ${body}
    </div>
  `;
}

function renderSettingsTab() {
  const p = STATE.prefs;
  const u = STATE.update || {};
  const locale = currentLocaleChoice();
  return `
    <div class="crm-card">
      <div class="crm-card-title">外观与主题</div>
      <label class="crm-label" for="crm-pref-locale">界面语言</label>
      <select class="crm-input" id="crm-pref-locale" data-field="prefLocale">
        <option value="zh-CN" ${locale === 'zh-CN' ? 'selected' : ''}>简体中文</option>
        <option value="zh-TW" ${locale === 'zh-TW' ? 'selected' : ''}>繁體中文</option>
        <option value="en-US" ${locale === 'en-US' ? 'selected' : ''}>English (US)</option>
      </select>
      <div class="crm-sub">切换语言后将自动同步到 Codex 主界面。</div>
      <label class="crm-label">颜色主题</label>
      <select class="crm-input" id="crm-pref-theme" data-field="prefTheme">
        <option value="dark" ${p.theme === 'dark' ? 'selected' : ''}>深色</option>
        <option value="light" ${p.theme === 'light' ? 'selected' : ''}>浅色</option>
        <option value="system" ${p.theme === 'system' ? 'selected' : ''}>跟随系统</option>
      </select>
      <label class="crm-label">字体缩放 (${Math.round((p.fontScale || 1) * 100)}%)</label>
      <input type="range" min="0.8" max="1.4" step="0.05" value="${Number(p.fontScale || 1)}" data-field="prefFontScale" style="width:100%" />
      <div class="crm-hr"></div>
      <label class="crm-label">自定义壁纸（PNG / JPG / WebP / GIF，最大 25 MB）</label>
      <div class="crm-row-tight">
        <button class="crm-btn crm-xs" data-act="upload-wallpaper">上传自定义壁纸</button>
        ${p.wallpaperUrl ? '<button class="crm-btn crm-xs" data-act="clear-wallpaper">清除壁纸</button>' : ''}
      </div>
      <input type="file" id="crm-wallpaper-input" accept="image/*" style="display:none" />
      ${p.wallpaperUrl ? `
        <div class="crm-sub" style="margin-top:6px">当前壁纸预览：</div>
        <img src="${esc(p.wallpaperUrl)}" style="max-width:100%;max-height:110px;border-radius:8px;margin-top:4px;border:1px solid var(--crm-border)" alt="wallpaper"/>
      ` : ''}
      <label class="crm-label">壁纸不透明度 (${Math.round((p.wallpaperOpacity || 0.16) * 100)}%)</label>
      <input type="range" min="0.04" max="0.6" step="0.02" value="${Number(p.wallpaperOpacity || 0.16)}" data-field="prefWallpaperOpacity" style="width:100%" />
    </div>

    ${renderModelGroupsCard()}

    <div class="crm-card">
      <div class="crm-card-title">声音与通知</div>
      <label class="crm-check"><input type="checkbox" data-field="speechEnabled" ${speechPrefs.enabled ? 'checked' : ''} /> 朗读回复</label>
      <div class="crm-sub">点击快捷栏的「朗读回复」，朗读选中文字或最新助手回复，再次点击即可停止。默认调用 ChatGPT 官方朗读接口（需运行 Codex 的配对电脑已登录 ChatGPT 官方账号）；不可用时不会静默改用系统音色冒充官方语音，可手动本次降级。</div>
      <label class="crm-label" for="crm-speech-engine">朗读引擎</label>
      <select class="crm-input" id="crm-speech-engine" data-field="speechEngine" ${speechPrefs.enabled ? '' : 'disabled'}>
        <option value="official" ${speechPrefs.engine === 'official' ? 'selected' : ''}>官方朗读接口（ChatGPT Read Aloud）</option>
        <option value="system" ${speechPrefs.engine === 'system' ? 'selected' : ''}>系统离线语音（Web Speech）</option>
      </select>
      <label class="crm-label" for="crm-speech-rate">朗读速度</label>
      <select class="crm-input" id="crm-speech-rate" data-field="speechRate" ${speechPrefs.enabled ? '' : 'disabled'}>
        ${speechRates.map(rate => `<option value="${rate}" ${rate === speechPrefs.rate ? 'selected' : ''}>${rate}×</option>`).join('')}
      </select>
      <div class="crm-row-tight" style="margin-top:6px">
        <button type="button" class="crm-btn crm-xs" data-act="speech-system-once">本次使用系统离线语音</button>
      </div>
      <div class="crm-hr"></div>
      <label class="crm-check"><input type="checkbox" data-field="prefSoundEnabled" ${p.soundEnabled ? 'checked' : ''} /> 回复完成 / 审批提示音</label>
      <label class="crm-label">提示音量 (${Math.round((p.soundVolume || 0.7) * 100)}%)</label>
      <input type="range" min="0" max="1" step="0.05" value="${Number(p.soundVolume || 0.7)}" data-field="prefSoundVolume" style="width:100%" />
      <label class="crm-check"><input type="checkbox" data-field="prefNotificationsEnabled" ${p.notificationsEnabled ? 'checked' : ''} /> 桌面气泡通知（任务完成/失败、审批、收到文件，点击跳转到对应会话或面板）</label>
      <div class="crm-row-tight">
        <button class="crm-btn crm-xs" data-act="test-sound">试听提示音</button>
        <button class="crm-btn crm-xs" data-act="test-notification">测试桌面通知跳转</button>
      </div>
    </div>

    <div class="crm-card">
      <div class="crm-card-title"><span>客户端自动更新</span><span class="crm-badge ${u.configured ? 'green' : ''}">${u.configured ? '已配置更新源' : '未配置更新源'}</span></div>
      <div class="crm-kv">
        <div>当前版本</div><div>${esc(u.currentVersionName || '')} (${u.currentVersionCode || ''})</div>
        <div>最新版本</div><div>${u.targetVersionName ? esc(u.targetVersionName) + ' (' + u.targetVersionCode + ')' : '—'}</div>
        <div>状态</div><div>${esc(u.phase || 'idle')}</div>
      </div>
      ${u.phase === 'downloading' ? `<div class="crm-progress"><div style="width:${Number(u.progress || 0)}%"></div></div>` : ''}
      ${u.releaseNotes ? `<div class="crm-sub" style="margin-top:6px">更新说明：${esc(u.releaseNotes)}</div>` : ''}
      ${u.lastError ? `<div class="crm-sub" style="color:var(--crm-red);margin-top:4px">${esc(u.lastError)}</div>` : ''}
      <div class="crm-row">
        <button class="crm-btn" data-act="update-check">检查更新</button>
        <button class="crm-btn" data-act="update-download" ${!u.configured || u.phase === 'downloading' ? 'disabled' : ''}>下载更新</button>
        <button class="crm-btn crm-primary" data-act="update-apply" ${!u.downloaded ? 'disabled' : ''}>安装 / 应用更新</button>
      </div>
    </div>

    <div class="crm-card">
      <div class="crm-card-title">远程电脑 Agent 更新</div>
      <div class="crm-sub">请求远程电脑上的 Agent 执行自带更新检查（通过安全链路转发 <span class="crm-mono">codexrm/update</span>）。</div>
      <div class="crm-row">
        <button class="crm-btn crm-xs" data-act="agent-update-check">检查电脑 Agent 更新</button>
      </div>
    </div>

    <div class="crm-card">
      <div class="crm-card-title">诊断信息</div>
      <div class="crm-sub">本地回环 WebSocket 状态、资源加载与桥接统计（不收集或上传任何数据）。</div>
      <div class="crm-row-tight">
        <button class="crm-btn crm-xs" data-act="copy-diagnostics">复制诊断 JSON</button>
        <button class="crm-btn crm-xs" data-act="open-devtools">打开 DevTools</button>
        <button class="crm-btn crm-xs" data-act="toggle-tray">切换最小化到托盘</button>
      </div>
    </div>
  `;
}

// ---------- Event & Data Loaders ----------

async function refreshBootstrap() {
  try {
    const b = await api('/api/client/bootstrap');
    if (!b || !b.ok) return;
    STATE.devices = Array.isArray(b.devices) ? b.devices : [];
    for (const d of STATE.devices) {
      if (d.device && d.status) {
        STATE.deviceStatuses[d.device.id] = d.status;
        if (d.status.info) STATE.capabilities[d.device.id] = d.status.info;
      }
    }
    setActiveDevice(b.activeDeviceId || null);
    STATE.prefs = Object.assign({}, STATE.prefs, b.prefs || {});
    STATE.receipts = Array.isArray(b.receipts) ? b.receipts : [];
    STATE.offline = Array.isArray(b.offline) ? b.offline : [];
    STATE.transfers = Array.isArray(b.transfers) ? b.transfers : [];
    STATE.inbox = b.inbox || {};
    STATE.update = b.update || STATE.update;
    window.CodexRM.applyPrefs(STATE.prefs);
    scheduleSoftRefresh();
    loadCapabilities(STATE.activeDeviceId);
  } catch (e) {
    // Backend temporarily unreachable during restart; retry quietly via WS reconnect.
  }
}

async function loadCapabilities(deviceId) {
  if (!deviceId) return;
  try {
    const ov = await api(`/api/client/devices/${encodeURIComponent(deviceId)}/overview`);
    if (ov && ov.ok && ov.info) {
      STATE.capabilities[deviceId] = ov.info;
      scheduleSoftRefresh();
    }
  } catch (_) {}
}

async function loadReceiptsAndOffline() {
  try {
    const [r, o] = await Promise.all([
      api('/api/client/receipts'),
      api('/api/client/offline'),
    ]);
    if (Array.isArray(r?.receipts ?? r?.items)) STATE.receipts = r.receipts ?? r.items;
    if (Array.isArray(o?.offline ?? o?.items)) STATE.offline = o.offline ?? o.items;
    scheduleSoftRefresh();
  } catch (_) {}
}

async function sendFilesToComputerFlow() {
  const devId = STATE.activeDeviceId;
  if (!devId) { toast('未选择电脑', '请先配对并选择远程电脑', 'warn'); return; }
  // Try native file picker first (gives real local paths without copying to staging).
  let nativePaths = [];
  let nativeTried = false;
  try {
    const res = await nativeAction('dialog:pickFiles', { multiple: true, title: '选择要发送到电脑 Downloads 的文件' });
    nativeTried = !!res && res.ok !== false;
    if (res && Array.isArray(res.paths)) nativePaths = res.paths.filter(Boolean);
    else if (Array.isArray(res)) nativePaths = res.filter(Boolean);
  } catch (_) {}

  if (nativePaths.length) {
    const r = await api('/api/client/transfers/send', {
      method: 'POST', body: { deviceId: devId, paths: nativePaths },
    });
    if (r && r.ok) {
      toast('已开始发送', `已创建 ${(r.items || []).length} 个文件传输任务（经 P2P 直流传输）`, 'ok', 'transfers');
      STATE.ui.tab = 'transfers';
      if (!STATE.ui.open) openPanel('transfers'); else renderPanel();
    } else {
      toast('无法发送文件', (r && r.error) || '发送失败（请确认 P2P/LAN 直连已建立）', 'err');
      if (r && /直连|P2P/i.test(String(r.error || ''))) {
        STATE.ui.tab = 'transfers';
        if (!STATE.ui.open) openPanel('transfers'); else renderPanel();
      }
    }
    return;
  }
  // A cancelled native picker must not immediately open another dialog.
  if (!nativeTried || !(window.chrome && window.chrome.webview)) {
    const input = panelEl && panelEl.querySelector('#crm-assistant-file-input');
    if (input) input.click();
    else openPanel('transfers');
  }
}

// ---------- Action dispatch ----------

async function handleAction(act, el) {
  const id = el ? (el.dataset.id || '') : '';
  try {
    switch (act) {
      case 'close-panel': closePanel(); return;
    case 'speech-system-once': speakWithSystemOnce(lastFailedSpeechText); return;
      case 'toggle-wide': STATE.ui.wide = !STATE.ui.wide; renderPanel(); return;
      case 'switch-device': {
        if (id === STATE.activeDeviceId) { toast('已是当前设备', '当前正在与此远程电脑通信', 'info'); return; }
        stopOverlayMedia();
        const sessionObj = sessionStorage;
        sessionObj.setItem('codexrm:switchedAt', String(Date.now()));
        await window.CodexRM.switchDevice(id);
        return;
      }
      case 'toggle-connect': {
        const st = deviceStatus(id);
        const endpoint = (st.online || st.relayConnected || st.transport === 'connecting') ? 'disconnect' : 'connect';
        await api(`/api/client/devices/${encodeURIComponent(id)}/${endpoint}`, { method: 'POST', body: {} });
        setTimeout(refreshBootstrap, 400);
        toast('设备连接操作', endpoint === 'connect' ? '正在重新连接…' : '已断开此设备连接', 'info');
        return;
      }
      case 'rename-device': {
        const cur = STATE.devices.map(x => x.device).find(d => d && d.id === id);
        const name = window.prompt('设备备注（留空恢复电脑名）', (cur && cur.alias) || '');
        if (name !== null) {
          const alias = name.trim();
          let r = checked(await api(`/api/client/devices/${encodeURIComponent(id)}`, { method: 'PATCH', body: { alias } }));
          await refreshBootstrap();
          renderPanel();
          toast('设备备注已更新', alias || r.device?.agentName || '已恢复电脑名', 'ok');
        }
        return;
      }
      case 'save-device-settings': {
        const card = panelEl.querySelector(`[data-device-card="${CSS.escape(id)}"]`) || panelEl;
        const get = k => { const inp = card.querySelector(`[data-device-setting="${k}"][data-id="${CSS.escape(id)}"]`) || panelEl.querySelector(`[data-device-setting="${k}"][data-id="${CSS.escape(id)}"]`); return inp ? inp.value : undefined; };
        checked(await api(`/api/client/devices/${encodeURIComponent(id)}`, {
          method: 'PATCH',
          body: { sandbox: get('sandbox'), approvalPolicy: get('approvalPolicy'), model: get('model'), effort: get('effort') },
        }));
        await refreshBootstrap();
        toast('已保存默认参数', '此设备的模型、推理强度与沙盒配置已记住', 'ok');
        return;
      }
      case 'remove-device': {
        const wasActive = STATE.activeDeviceId === id;
        const r = await api(`/api/client/devices/${encodeURIComponent(id)}?revoke=1`, { method: 'DELETE' });
        await refreshBootstrap();
        if (r && r.ok) {
          toast('设备已移除', '撤销请求已提交', 'ok');
          if (wasActive) {
            const newActive = (await api('/api/client/devices')).activeDeviceId;
            setActiveDevice(newActive);
            if (newActive) window.location.reload();
          }
        }
        renderPanel();
        return;
      }
      case 'pair-preview': {
        const r = await api('/api/client/pair/preview', { method: 'POST', body: { input: STATE.ui.pairInput, server: STATE.ui.pairServer } });
        STATE.ui.pairPreview = r;
        if (r && r.server && !STATE.ui.pairServer) STATE.ui.pairServer = r.server;
        scheduleSoftRefresh();
        return;
      }
      case 'paste-pair': {
        try {
          const text = await navigator.clipboard.readText();
          if (text) { STATE.ui.pairInput = text.trim(); STATE.ui.pairPreview = null; renderPanel(); }
        } catch (_) { toast('剪贴板读取失败', '请直接 Ctrl+V 粘贴到输入框', 'warn'); }
        return;
      }
      case 'scan-qr-camera': return openQrCamera();
      case 'scan-qr-file': {
        const input = panelEl.querySelector('#crm-qr-file');
        if (input) input.click();
        return;
      }
      case 'toggle-pair-qr': {
        STATE.ui.showPairQr = !STATE.ui.showPairQr;
        STATE.ui.qrText = STATE.ui.qrText || STATE.ui.pairInput || '';
        renderPanel();
        return;
      }
      case 'generate-qr': {
        const q = (panelEl.querySelector('#crm-qr-text') || {}).value || STATE.ui.qrText || '';
        STATE.ui.qrText = q.trim();
        if (!STATE.ui.qrText) { toast('二维码内容为空', '请输入要编码的配对链接或文本', 'warn'); return; }
        const r = await api('/api/client/qr', { method: 'POST', body: { text: STATE.ui.qrText } });
        if (r && r.ok) STATE.ui.qrDataUrl = r.dataUrl;
        else toast('二维码生成失败', (r && r.error) || '', 'err');
        renderPanel();
        return;
      }
      case 'do-pair': {
        if (!STATE.ui.pairInput.trim()) { notice('warn', '请先输入配对码或粘贴配对链接。'); renderPanel(); return; }
        if (STATE.ui.pairPreview && STATE.ui.pairPreview.requiresCleartextWarning) {
          const chk = panelEl.querySelector('#crm-pair-cleartext');
          STATE.ui.pairAllowCleartext = !!(chk && chk.checked);
        }
        STATE.ui.pairBusy = true;
        notice(null, '');
        renderPanel();
        try {
          const r = await api('/api/client/pair', {
            method: 'POST',
            body: {
              input: STATE.ui.pairInput, server: STATE.ui.pairServer,
              alias: STATE.ui.pairAlias, allowCleartext: STATE.ui.pairAllowCleartext,
            },
          });
          STATE.ui.pairBusy = false;
          if (r && r.ok) {
            STATE.ui.pairInput = '';
            STATE.ui.pairPreview = null;
            STATE.ui.pairAllowCleartext = false;
            setActiveDevice(r.activeDeviceId || (r.device && r.device.id) || STATE.activeDeviceId);
            notice('ok', '配对成功！已完成加密握手，正在连接此远程电脑。');
            toast('配对成功', (r.device && r.device.alias) || '远程电脑', 'ok');
            await refreshBootstrap();
            renderPanel();
          } else if (r && r.cleartextBlocked) {
            STATE.ui.pairAllowCleartext = false;
            STATE.ui.pairPreview = { requiresCleartextWarning: true, server: r.server };
            notice('warn', r.error || '明文 http:// 配对需要确认风险');
            renderPanel();
          } else {
            notice('err', /expired|过期|失效/i.test(r?.error || '') ? '配对码已过期，请在电脑端重新生成。' : '配对失败：' + (r?.error || '未知错误'));
            renderPanel();
          }
        } catch (e) {
          STATE.ui.pairBusy = false;
          notice('err', '配对异常：' + (e.message || e));
          renderPanel();
        }
        return;
      }
      case 'transport-mode': {
        const devId = STATE.activeDeviceId;
        if (!devId) { toast('未选择设备', '请先选择远程电脑', 'warn'); return; }
        const mode = el.dataset.mode || 'auto';
        STATE.ui.transportMode = mode;
        checked(await api(`/api/client/devices/${encodeURIComponent(devId)}/transport`, { method: 'POST', body: { mode } }));
        toast('传输模式已更新', mode === 'relay' ? '已切换为仅中继（直连已断开）' : '已切换为自动直连优先', 'info');
        setTimeout(refreshBootstrap, 500);
        renderPanel();
        return;
      }
      case 'reconnect-direct': return await retryDirect(STATE.activeDeviceId);
      case 'workspace-browse': return await browseWorkspace(el.dataset.path);
      case 'workspace-select': {
        const dev = STATE.activeDeviceId;
        const path = STATE.ui.workspacePath.trim();
        if (!dev || !path) throw new Error('请选择目录或填写完整路径');
        const seq = ++STATE.ui.workspaceSaveSequence;
        const saved = await api(`/api/client/devices/${encodeURIComponent(dev)}/workspaces`, {
          method: 'POST', body: { action: 'add', path },
        });
        if (dev !== STATE.activeDeviceId || seq !== STATE.ui.workspaceSaveSequence) return;
        checked(saved);
        await window.CodexRM.selectWorkspace(dev, saved.result?.path || path);
        return;
      }
      case 'run-nat': {
        if (!STATE.activeDeviceId) { toast('未选择设备', '', 'warn'); return; }
        STATE.ui.natLoading = true;
        renderPanel();
        try {
          const r = await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/nat`, { method: 'POST', body: {} });
          STATE.ui.nat = (r && r.nat) ? r.nat : { reason: (r && r.error) || '诊断失败' };
        } catch (e) {
          STATE.ui.nat = { reason: String(e.message || e) };
        }
        STATE.ui.natLoading = false;
        if (STATE.ui.open && STATE.ui.tab === 'transport') renderPanel();
        return;
      }
      case 'close-desktop-codex': {
        const dev = STATE.activeDeviceId;
        if (!dev || !window.confirm('将关闭这台电脑上的 Codex 桌面应用，确定继续？')) return;
        const conflict = STATE.ui.conflict;
        const r = checked(await api(`/api/client/devices/${encodeURIComponent(dev)}/close-desktop`, { method: 'POST', body: {} }));
        if (r.result?.closed !== true) {
          toast('电脑端 Codex 未关闭', r.result?.message || '请检查远程电脑状态', 'warn');
          return;
        }
        if (!conflict?.threadId || conflict.deviceId !== dev) {
          toast('电脑端 Codex 已关闭', '未指定需要接管的会话', 'info');
          return;
        }
        if (await verifyOwnership(dev, conflict.threadId)) {
          if (STATE.ui.conflict === conflict) STATE.ui.conflict = null;
          toast('已恢复写入权限', '点击返回原生会话', 'ok', null, conflict);
        } else toast('会话仍为只读', '未能确认写入权限，请检查占用情况', 'warn');
        return;
      }
      case 'download-mentioned-file': {
        const p = el.dataset.path || '';
        const threadId = el.dataset.thread;
        if (!p || !threadId || el.dataset.device !== STATE.activeDeviceId) return;
        const r = await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/files/download`, {
          method: 'POST', body: { path: p, threadId, mentioned: true },
        });
        if (r && r.ok) toast('已开始下载文件', (r.transfer && r.transfer.name) || p, 'ok', 'transfers');
        else toast('下载未完成', (r && r.error) || '需 P2P/LAN 直连链路', 'warn');
        return;
      }
      case 'send-file-to-computer': return await sendFilesToComputerFlow();
      case 'sync-inbox': {
        if (!STATE.activeDeviceId) return;
        const r = await api('/api/client/transfers/sync', { method: 'POST', body: { deviceId: STATE.activeDeviceId, manual: true } });
        if (r && r.ok) toast('已同步电脑收件箱', '文件列表已更新，满足直连条件时自动下载', 'ok');
        else toast('同步收件箱未完成', (r && r.error) || '稍后重试', 'warn');
        scheduleSoftRefresh();
        return;
      }
      case 'load-browse-workspaces': {
        const dev = STATE.activeDeviceId;
        if (!dev) return;
        const seq = ++STATE.ui.workspaceListSequence;
        const r = await api(`/api/client/devices/${encodeURIComponent(dev)}/workspaces`);
        if (dev !== STATE.activeDeviceId || seq !== STATE.ui.workspaceListSequence) return;
        const raw = r && r.result ? r.result : r;
        STATE.ui.browseWorkspaces = (raw && (raw.workspaces || raw.data)) || [];
        renderPanel();
        return;
      }
      case 'browse-ws-select': {
        STATE.ui.browseWorkspace = el.dataset.ws || '';
        STATE.ui.browsePath = '';
        renderPanel();
        handleAction('browse-files', el);
        return;
      }
      case 'browse-up': {
        const cur = (STATE.ui.browsePath || '').replace(/[\\/]+$/, '');
        const idx = Math.max(cur.lastIndexOf('/'), cur.lastIndexOf('\\'));
        STATE.ui.browsePath = idx >= 0 ? cur.slice(0, idx) : '.';
        renderPanel();
        handleAction('browse-files', el);
        return;
      }
      case 'browse-enter': {
        const nm = el.dataset.name || '';
        const base = STATE.ui.browsePath || '';
        STATE.ui.browsePath = base && base !== '.' ? base.replace(/[\\/]+$/, '') + '/' + nm : nm;
        renderPanel();
        handleAction('browse-files', el);
        return;
      }
      case 'browse-files': {
        const dev = STATE.activeDeviceId;
        if (!dev) return;
        const seq = ++STATE.ui.fileListSequence;
        const wsEl = panelEl.querySelector('#crm-browse-ws');
        const pEl = panelEl.querySelector('#crm-browse-path');
        if (wsEl) STATE.ui.browseWorkspace = wsEl.value.trim();
        if (pEl) STATE.ui.browsePath = pEl.value.trim();
        const r = await api(`/api/client/devices/${encodeURIComponent(dev)}/files/list`, {
          method: 'POST',
          body: { path: STATE.ui.browsePath || '.', workspace: STATE.ui.browseWorkspace || '' },
        });
        if (dev !== STATE.activeDeviceId || seq !== STATE.ui.fileListSequence) return;
        STATE.ui.browseData = r;
        renderPanel();
        return;
      }
      case 'download-browse-file': {
        const nm = el.dataset.name || '';
        const base = STATE.ui.browsePath || '';
        const rel = base && base !== '.' ? base.replace(/[\\/]+$/, '') + '/' + nm : nm;
        const r = await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/files/download`, {
          method: 'POST',
          body: { path: rel, workspace: STATE.ui.browseWorkspace || '', scope: STATE.ui.browseWorkspace ? 'workspace' : '' },
        });
        if (r && r.ok) toast('已开始下载', nm, 'ok');
        else toast('下载未完成', (r && r.error) || '', 'warn');
        return;
      }
      case 'refresh-transfers': {
        const r = await api('/api/client/transfers');
        if (r && r.items) STATE.transfers = r.items;
        renderPanel();
        return;
      }
      case 'cancel-transfer': {
        checked(await api(`/api/client/transfers/${encodeURIComponent(id)}/cancel`, { method: 'POST', body: {} }));
        const r = await api('/api/client/transfers');
        if (r && r.items) STATE.transfers = r.items;
        renderPanel();
        return;
      }
      case 'save-transfer': {
        const item = STATE.transfers.find(t => t.id === id);
        const defaultName = (item && item.name) || 'download.bin';
        let dest = '';
        if (window.chrome && window.chrome.webview) {
          const r = await nativeAction('dialog:saveFile', { defaultName, title: '保存文件到本地' });
          dest = (r && typeof r.path === 'string') ? r.path : (typeof r === 'string' ? r : '');
        }
        if (!dest) {
          // Fallback to direct HTTP download via browser.
          const a = document.createElement('a');
          a.href = `/api/client/transfers/${encodeURIComponent(id)}/file`;
          a.download = defaultName;
          document.body.appendChild(a);
          a.click();
          a.remove();
          return;
        }
        const r = await api(`/api/client/transfers/${encodeURIComponent(id)}/save`, { method: 'POST', body: { destPath: dest } });
        if (r && r.ok) toast('文件已保存', r.path || dest, 'ok');
        else toast('保存失败', (r && r.error) || '', 'err');
        return;
      }
      case 'open-transfer-file': {
        const p = el.dataset.path || '';
        if (p) await nativeAction('shell:openPath', { path: p });
        return;
      }
      case 'reveal-transfer-file': {
        const p = el.dataset.path || '';
        if (p) await nativeAction('shell:revealPath', { path: p });
        return;
      }
      case 'cancel-offline': {
        checked(await api(`/api/client/offline/${encodeURIComponent(id)}`, { method: 'DELETE' }));
        await loadReceiptsAndOffline();
        return;
      }
      case 'flush-offline': {
        checked(await api('/api/client/offline/flush', { method: 'POST', body: { deviceId: STATE.activeDeviceId } }));
        toast('已触发离线队列发送', '按各目标会话顺序投递，未确认项不会重发', 'info');
        setTimeout(loadReceiptsAndOffline, 1500);
        return;
      }
      case 'refresh-queue': case 'refresh-receipts': loadReceiptsAndOffline(); return;
      case 'refresh-receipt': {
        const delId = el.dataset.delivery || '';
        if (!delId) return;
        const r = await api(`/api/client/receipts/${encodeURIComponent(delId)}/refresh`, { method: 'POST', body: {} });
        await loadReceiptsAndOffline();
        const rec = checked(r).receipt;
        toast('回执核对完成', rec ? `当前状态：${receiptBadge(rec)[1]}（未重发）` : '', 'info');
        return;
      }
      case 'upload-wallpaper': {
        const inp = panelEl.querySelector('#crm-wallpaper-input');
        if (inp) inp.click();
        return;
      }
      case 'clear-wallpaper': {
        const r = await api('/api/client/wallpaper', { method: 'DELETE' });
        const p = (r && r.prefs) ? r.prefs : (r || STATE.prefs);
        if (!p.wallpaperUrl && r.prefs) STATE.prefs = Object.assign({}, STATE.prefs, p);
        else STATE.prefs.wallpaperUrl = '';
        window.CodexRM.applyPrefs(STATE.prefs);
        await refreshBootstrap();
        renderPanel();
        return;
      }
      case 'test-sound': playSound('done.wav'); return;
      case 'test-notification': {
        await nativeAction('app:notify', {
          title: 'CodexRM 通知测试',
          body: '点击此气泡可回到 CodexRM 窗口',
          threadId: '', deviceId: '',
        });
        toast('已发送测试通知', '若系统开启了专注助手可能静默显示在通知中心', 'ok');
        return;
      }
      case 'update-check': {
        toast('正在检查更新', '', 'info');
        const r = await api('/api/client/update/check', { method: 'POST', body: {} });
        STATE.update = (r && r.status) ? r.status : await api('/api/client/update');
        toast(r && r.ok ? '更新检查完成' : '检查更新失败', r && r.ok ? `当前阶段：${STATE.update.phase}` : ((r && r.error) || ''), r && r.ok ? 'ok' : 'warn');
        renderPanel();
        return;
      }
      case 'update-download': {
        checked(await api('/api/client/update/download', { method: 'POST', body: {} }));
        toast('已开始下载更新', '下载完成后会校验 SHA256，可随时查看进度', 'info');
        setTimeout(async () => { STATE.update = await api('/api/client/update'); renderPanel(); }, 800);
        renderPanel();
        return;
      }
      case 'update-apply': {
        const r = await api('/api/client/update/apply', { method: 'POST', body: {} });
        if (r && r.ok) {
          toast(r.mode === 'installer' ? '更新程序已启动' : '更新包已就绪', r.mode === 'installer' ? '安装程序已打开，请按向导完成安装' : `更新包路径：${r.localPath || ''}`, 'ok');
          if (r.mode === 'package' && r.localPath) await nativeAction('shell:openPath', { path: r.localPath });
        } else {
          toast('无法应用更新', (r && r.error) || '', 'err');
        }
        renderPanel();
        return;
      }
      case 'agent-update-check': {
        const r = await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/update/remote`, { method: 'POST', body: {} });
        if (r && r.ok) toast('电脑 Agent 更新检查完成', '远程 Agent 已返回检查结果', 'ok');
        else toast('电脑 Agent 更新检查', (r && r.error) || '当前 Agent 未开启远程更新', 'warn');
        return;
      }
      case 'refresh-model-catalog': {
        await loadModelCatalog(true);
        return;
      }
      case 'select-model-group': {
        const providerId = el.dataset.providerId || '';
        const model = el.dataset.model || '';
        const providerName = el.dataset.providerName || '当前 Codex 配置';
        if (!model) return;
        if (window.CodexRM?.models?.select) {
          await window.CodexRM.models.select(providerId, model);
          toast('已选择模型', `${providerName} · ${model}（新对话生效；已有对话请在「选择模型」中切换）`, 'ok');
          renderPanel();
        }
        return;
      }
      case 'copy-diagnostics': {
        const snap = window.CodexRM.startSmokeScreenshotState();
        try { await navigator.clipboard.writeText(JSON.stringify(snap, null, 2)); toast('已复制诊断 JSON', '', 'ok'); } catch (_) { toast('复制失败', '可通过 DevTools 查看 window.__CodexRMDebug', 'warn'); }
        return;
      }
      case 'open-devtools': await nativeAction('app:openDevTools', {}); return;
      case 'toggle-tray': {
        const s = await nativeAction('window:getState', {});
        const current = s && typeof s.minimizeToTray === 'boolean' ? s.minimizeToTray : true;
        await nativeAction('window:setMinimizeToTray', { enabled: !current });
        toast('最小化到托盘设置', !current ? '已开启' : '已关闭', 'info');
        return;
      }
    }
  } catch (e) {
    toast('操作失败', String(e && e.message || e), 'err');
  }
}

function onPanelClick(e) {
  const tabBtn = e.target.closest('button[data-tab]');
  if (tabBtn) {
    const nextTab = tabBtn.dataset.tab;
    openPanel(nextTab);
    return;
  }
  const actBtn = e.target.closest('button[data-act]');
  if (actBtn) {
    e.stopPropagation();
    handleAction(actBtn.dataset.act, actBtn);
  }
}

function onPanelChange(e) {
  const t = e.target;
  if (!t || !t.dataset) return;
  const f = t.dataset.field;
  const deviceSetting = t.dataset.deviceSetting;
  if (deviceSetting) return; // Saved on explicit button.

  switch (f) {
    case 'pairAllowCleartext': STATE.ui.pairAllowCleartext = !!t.checked; break;
    case 'autoReceiveFiles':
      STATE.prefs.autoReceiveFiles = !!t.checked;
      savePrefs({ autoReceiveFiles: STATE.prefs.autoReceiveFiles });
      break;
    case 'prefLocale':
      if (window.CodexRM?.setLocale) window.CodexRM.setLocale(t.value);
      else {
        try { window.localStorage?.setItem('codexrm.locale', t.value); } catch (_) {}
      }
      toast('界面语言已切换', t.value === 'en-US' ? 'Switched to English (US)' : (t.value === 'zh-TW' ? '已切換為繁體中文' : '已切换为简体中文'), 'ok');
      renderPanel();
      break;
    case 'prefTheme':
      STATE.prefs.theme = t.value;
      window.CodexRM.setTheme(t.value);
      if (root) root.classList.toggle('crm-light', themeIsLight());
      savePrefs({ theme: t.value });
      nativeAction('window:setTheme', { theme: themeIsLight() ? 'light' : 'dark' });
      renderPanel();
      break;
    case 'prefFontScale':
      STATE.prefs.fontScale = Number(t.value) || 1;
      window.CodexRM.applyPrefs(STATE.prefs);
      savePrefs({ fontScale: STATE.prefs.fontScale });
      renderPanel();
      break;
    case 'prefWallpaperOpacity':
      STATE.prefs.wallpaperOpacity = Number(t.value);
      window.CodexRM.applyPrefs(STATE.prefs);
      savePrefs({ wallpaperOpacity: STATE.prefs.wallpaperOpacity });
      break;
    case 'speechEnabled':
    case 'speechRate':
    case 'speechEngine': {
      if (f === 'speechEnabled') {
        speechPrefs.enabled = !!t.checked;
        if (!speechPrefs.enabled) stopSpeech();
        const rate = panelEl?.querySelector('#crm-speech-rate');
        if (rate) rate.disabled = !speechPrefs.enabled;
        const engineSelect = panelEl?.querySelector('#crm-speech-engine');
        if (engineSelect) engineSelect.disabled = !speechPrefs.enabled;
        renderDock();
      } else if (f === 'speechEngine') {
        if (speechEngines.includes(t.value)) {
          speechPrefs.engine = t.value;
          stopSpeech();
          renderDock();
        }
      } else if (speechRates.includes(Number(t.value))) {
        speechPrefs.rate = Number(t.value);
      }
      try { window.localStorage.setItem(speechKey, JSON.stringify(speechPrefs)); } catch (_) {}
      break;
    }
    case 'prefSoundEnabled':
      STATE.prefs.soundEnabled = !!t.checked;
      savePrefs({ soundEnabled: STATE.prefs.soundEnabled });
      break;
    case 'prefSoundVolume':
      STATE.prefs.soundVolume = Number(t.value);
      savePrefs({ soundVolume: STATE.prefs.soundVolume });
      break;
    case 'prefNotificationsEnabled':
      STATE.prefs.notificationsEnabled = !!t.checked;
      savePrefs({ notificationsEnabled: STATE.prefs.notificationsEnabled });
      break;
  }
  if (t.name === 'crm-transport-mode' && t.checked) {
    handleAction('transport-mode', { dataset: { mode: t.value } });
  }
  if (t.id === 'crm-pair-cleartext') {
    STATE.ui.pairAllowCleartext = !!t.checked;
  }
  if (t.id === 'crm-assistant-file-input' && t.files && t.files.length) {
    uploadAssistantBrowserFiles(Array.from(t.files)).catch(e => toast('发送失败', e.message, 'err'));
  }
  if (t.id === 'crm-wallpaper-input' && t.files && t.files[0]) {
    uploadWallpaperFile(t.files[0]).catch(e => toast('壁纸设置失败', e.message, 'err'));
  }
  if (t.id === 'crm-qr-file' && t.files && t.files[0]) {
    decodeQrFromImageFile(t.files[0]);
  }
}

function onPanelInput(e) {
  const t = e.target;
  if (!t || !t.dataset || !t.dataset.field) return;
  const f = t.dataset.field;
  switch (f) {
    case 'workspacePath': STATE.ui.workspacePath = t.value; break;
    case 'pairInput': STATE.ui.pairInput = t.value; break;
    case 'pairServer': STATE.ui.pairServer = t.value; break;
    case 'pairAlias': STATE.ui.pairAlias = t.value; break;
    case 'prefFontScale':
      STATE.prefs.fontScale = Number(t.value) || 1;
      window.CodexRM.applyPrefs(STATE.prefs);
      break;
    case 'prefWallpaperOpacity':
      STATE.prefs.wallpaperOpacity = Number(t.value);
      window.CodexRM.applyPrefs(STATE.prefs);
      break;
  }
}

async function savePrefs(patch) {
  try {
    const p = await api('/api/client/preferences', { method: 'PUT', body: patch });
    STATE.prefs = Object.assign({}, STATE.prefs, p);
    window.CodexRM.applyPrefs(STATE.prefs);
  } catch (_) {}
}

async function uploadAssistantBrowserFiles(files) {
  const devId = STATE.activeDeviceId;
  if (!devId) return;
  const staged = [];
  for (const f of files) {
    const res = await window.CodexRM.nativeFetch('/api/client/stage-file', {
      method: 'POST',
      headers: { 'X-CodexRM-CSRF': '1', 'X-File-Name': encodeURIComponent(f.name || 'file.bin'), 'Content-Type': f.type || 'application/octet-stream' },
      body: f,
      credentials: 'same-origin',
    }).then(r => r.json());
    if (res && res.ok && Array.isArray(res.files)) staged.push(...res.files);
  }
  if (!staged.length) { toast('没有可发送的文件', '', 'warn'); return; }
  const r = await api('/api/client/transfers/send', { method: 'POST', body: { deviceId: devId, files: staged } });
  if (r && r.ok) {
    toast('已开始发送文件', `已创建 ${(r.items || []).length} 个任务`, 'ok', 'transfers');
    openPanel('transfers');
  } else {
    toast('发送失败', (r && r.error) || '', 'err');
  }
}

async function uploadWallpaperFile(file) {
  const res = await window.CodexRM.nativeFetch('/api/client/wallpaper', {
    method: 'POST',
    headers: { 'X-CodexRM-CSRF': '1', 'Content-Type': file.type || 'application/octet-stream' },
    body: file,
    credentials: 'same-origin',
  }).then(r => r.json());
  if (res && res.ok && res.prefs) {
    STATE.prefs = Object.assign({}, STATE.prefs, res.prefs);
    window.CodexRM.applyPrefs(STATE.prefs);
  } else {
    toast('壁纸设置失败', (res && res.error) || '', 'err');
  }
  renderPanel();
}

function createQrDetector() {
  try {
    if (typeof window.BarcodeDetector === 'function') {
      return new window.BarcodeDetector({ formats: ['qr_code'] });
    }
  } catch (_) {}
  toast('当前环境不支持二维码识别', '请直接粘贴配对链接或配对码。', 'warn');
  return null;
}

function importPairQr(text) {
  STATE.ui.pairInput = text;
  STATE.ui.pairPreview = null;
  toast('已识别二维码', '配对码已填入输入框，点击「配对并连接」', 'ok');
  renderPanel();
  panelEl?.querySelector('#crm-pair-input')?.focus?.();
}

async function decodeQrFromImageFile(file) {
  const detector = createQrDetector();
  if (!detector) return;
  try {
    const bitmap = await createImageBitmap(file);
    let codes;
    try { codes = await detector.detect(bitmap); } finally { bitmap.close(); }
    const text = codes?.[0]?.rawValue?.trim();
    if (text) importPairQr(text);
    else toast('未识别到二维码', '请换一张更清晰的二维码图片', 'warn');
  } catch (_) {
    toast('二维码识别失败', '请换一张图片，或直接粘贴配对链接。', 'warn');
  }
}

// A separate dialog survives soft refreshes of the pairing form. Each acquisition
// owns its stream, including when permission arrives after the dialog has closed.
let qrCamera = null;

function stopQrTracks(stream) {
  for (const track of stream.getTracks()) {
    try { track.stop(); } catch (_) {}
  }
}

function closeQrCamera() {
  const scan = qrCamera;
  if (!scan) return;
  qrCamera = null;
  clearTimeout(scan.timer);
  if (scan.stream) stopQrTracks(scan.stream);
  scan.video.srcObject = null;
  if (scan.dialog.open) scan.dialog.close();
  scan.dialog.remove();
}

async function openQrCamera() {
  if (qrCamera) return;
  const detector = createQrDetector();
  if (!detector) return;
  const fallback = '可从二维码图片识别，或直接粘贴配对链接。';
  let media;
  try { media = window.navigator?.mediaDevices; } catch (_) {}
  if (typeof media?.getUserMedia !== 'function') {
    toast('当前环境不支持摄像头', fallback, 'warn');
    return;
  }
  const dialog = document.createElement('dialog');
  dialog.className = 'crm-scanner';
  dialog.setAttribute('aria-labelledby', 'crm-scanner-title');
  dialog.innerHTML = `
    <div class="crm-card-title"><span id="crm-scanner-title">摄像头扫码</span>
      <button type="button" class="crm-btn" autofocus>取消</button>
    </div>
    <video autoplay muted playsinline aria-label="摄像头预览"></video>
    <div class="crm-sub" role="status">正在打开摄像头，请允许访问。</div>`;
  const video = dialog.querySelector('video');
  const scan = { dialog, video };
  qrCamera = scan;
  function finish(error) {
    if (qrCamera !== scan) return;
    closeQrCamera();
    if (error) toast(error, fallback, 'warn');
  }
  const failed = () => finish('扫码中断，请检查摄像头后重试');
  dialog.querySelector('button').addEventListener('click', () => finish());
  dialog.addEventListener('cancel', () => finish());
  dialog.addEventListener('close', () => finish());
  video.addEventListener('error', failed);

  async function detect() {
    if (qrCamera !== scan) return;
    try {
      if (video.readyState >= 2) {
        const codes = await detector.detect(video);
        if (qrCamera !== scan) return;
        const text = codes?.[0]?.rawValue?.trim();
        if (text) {
          finish();
          importPairQr(text);
          return;
        }
      }
      scan.timer = setTimeout(detect, 180);
    } catch (_) { failed(); }
  }

  try {
    root.appendChild(dialog);
    dialog.showModal();
    if (window.BarcodeDetector.getSupportedFormats) {
      const formats = await window.BarcodeDetector.getSupportedFormats();
      if (qrCamera !== scan) return;
      if (!formats.includes('qr_code')) {
        finish();
        toast('当前环境不支持二维码识别', '请直接粘贴配对链接或配对码。', 'warn');
        return;
      }
    }
    const stream = await media.getUserMedia({ video: { facingMode: 'environment' } });
    if (qrCamera !== scan) { stopQrTracks(stream); return; }
    scan.stream = stream;
    const tracks = stream.getTracks();
    if (!tracks.length || tracks.every(track => track.readyState === 'ended')) return failed();
    for (const track of tracks) track.addEventListener?.('ended', failed);
    video.srcObject = stream;
    await video.play();
    if (qrCamera !== scan) return;
    dialog.querySelector('[role="status"]').textContent = '将配对二维码放入画面。识别成功后自动关闭摄像头，确认后再连接。';
    await detect();
  } catch (error) {
    if (error?.name === 'NotAllowedError') finish('未获摄像头权限，请在系统设置中允许访问');
    else if (scan.stream) failed();
    else finish('无法打开摄像头，请检查设备是否可用');
  }
}

function renderToasts() {
  if (!toastStackEl) return;
  toastStackEl.innerHTML = STATE.ui.toasts.map(t => `
    <div class="crm-toast ${t.kind === 'err' ? 'err' : t.kind === 'warn' ? 'warn' : t.kind === 'ok' ? 'ok' : ''}" data-toast-id="${esc(t.id)}">
      <div class="crm-toast-title">${esc(t.title)}</div>
      ${t.body ? `<div class="crm-toast-body">${esc(t.body)}</div>` : ''}
      ${t.action === 'speech-system-fallback' ? `<div class="crm-toast-actions"><button type="button" class="crm-btn crm-xs crm-primary" data-toast-action="speech-system-fallback">本次使用系统离线语音</button></div>` : ''}
    </div>
  `).join('');
  // Also apply wallpaper & light class consistency on root.
  if (root) root.classList.toggle('crm-light', themeIsLight());
}

function onToastClick(e) {
  const card = e.target.closest('[data-toast-id]');
  if (!card) return;
  const actionBtn = e.target.closest('[data-toast-action]');
  if (actionBtn) {
    const item = STATE.ui.toasts.find(x => x.id === card.dataset.toastId);
    e.stopPropagation?.();
    if (item) {
      STATE.ui.toasts = STATE.ui.toasts.filter(x => x.id !== item.id);
      renderToasts();
    }
    if (actionBtn.dataset.toastAction === 'speech-system-fallback') speakWithSystemOnce(lastFailedSpeechText);
    return;
  }
  const t = STATE.ui.toasts.find(x => x.id === card.dataset.toastId);
  STATE.ui.toasts = STATE.ui.toasts.filter(x => x.id !== card.dataset.toastId);
  renderToasts();
  if (t && t.target === 'transport') openPanel('transport');
  else if (t && t.target === 'transfers') openPanel('transfers');
  else if (t && t.target === 'queue') openPanel('queue');
  else if (t && t.threadId && t.deviceId) {
    if (t.deviceId && t.deviceId !== STATE.activeDeviceId) {
      openThreadForDeviceLater(t.deviceId, t.threadId);
    } else {
      openNativeThread(t.threadId);
    }
  }
}

function openNativeThread(threadId) {
  closePanel();
  window.CodexRM.navigate(threadId);
}

async function openThreadForDeviceLater(deviceId, threadId) {
  stopOverlayMedia();
  try { sessionStorage.setItem('codexrm:pendingOpenThread', JSON.stringify({ deviceId, threadId })); } catch (_) {}
  await window.CodexRM.switchDevice(deviceId);
}

function handleTrayAction(p) {
  if (!p) return;
  if (p.action === 'new-thread') {
    openNativeThread();
    return;
  }
  if (p.action === 'transfers') { openPanel('transfers'); return; }
  if (p.action === 'settings') { openPanel('settings'); return; }
  if (p.action === 'pair' || p.input) {
    if (p.input) { STATE.ui.pairInput = String(p.input); openPanel('devices'); renderPanel(); }
    return;
  }
  if (p.threadId) {
    const devId = p.deviceId;
    if (!devId) return;
    if (devId && devId !== STATE.activeDeviceId) openThreadForDeviceLater(devId, p.threadId);
    else openNativeThread(p.threadId);
    return;
  }
  if (!STATE.ui.open) openPanel(STATE.ui.tab || 'devices');
}

let projectlessDirPicker = null;

function renderProjectlessDirPicker() {
  const state = projectlessDirPicker;
  if (!state || !state.dialog) return;
  const listEl = state.dialog.querySelector('#crm-pl-dir-list');
  if (listEl) {
    if (!state.browseAvailable) {
      listEl.innerHTML = '<div class="crm-pl-empty">远端目录浏览不可用或需要手动输入，请直接填写下方远端绝对路径。</div>';
    } else {
      const page = state.page || {};
      const rawEntries = page.path ? (page.directories || []) : (page.roots || page.directories || []);
      const dirs = (Array.isArray(rawEntries) ? rawEntries : [])
        .map(d => typeof d === 'string' ? { name: d, path: d } : d)
        .filter(d => d && typeof d.path === 'string' && d.path);
      listEl.innerHTML = dirs.length
        ? dirs.map(d => `<button type="button" class="crm-btn crm-xs crm-pl-dir-item" data-crm-pl-dir="${esc(d.path)}" title="${esc(d.path)}">${esc(d.name || d.path)}</button>`).join('')
        : '<div class="crm-pl-empty">该目录下暂无可进入的子目录（仍可确定选择此目录）</div>';
    }
  }
  const currentEl = state.dialog.querySelector('#crm-pl-dir-current');
  if (currentEl) currentEl.textContent = state.browseAvailable && state.browsePath
    ? `远端当前位置：${state.browsePath}` : '输入模式：直接填写远端电脑上的绝对目录路径';
  const upBtn = state.dialog.querySelector('[data-crm-pl-act="up"]');
  if (upBtn) upBtn.disabled = !(state.browseAvailable && state.browsePath);
  const useCurBtn = state.dialog.querySelector('[data-crm-pl-act="use-current"]');
  if (useCurBtn) useCurBtn.disabled = !(state.browseAvailable && state.browsePath);
  const statusEl = state.dialog.querySelector('#crm-pl-dir-status');
  if (statusEl) statusEl.textContent = state.browseLoading ? '正在读取远端目录…' : (state.browseError || '');
  const errEl = state.dialog.querySelector('#crm-pl-dir-error');
  if (errEl) errEl.textContent = state.error || '';
}

function finishProjectlessDirPicker(value) {
  const state = projectlessDirPicker;
  if (!state || state.done) return;
  state.done = true;
  projectlessDirPicker = null;
  try { if (state.dialog.open && typeof state.dialog.close === 'function') state.dialog.close(); } catch (_) {}
  try { state.dialog.remove(); } catch (_) {}
  try { state.complete(value); } catch (_) {}
}

function confirmProjectlessDirPicker() {
  const state = projectlessDirPicker;
  if (!state || state.done) return false;
  const inputEl = state.dialog.querySelector('#crm-pl-dir-input');
  const raw = inputEl && typeof inputEl.value === 'string' ? inputEl.value : state.inputValue;
  const value = String(raw == null ? '' : raw).trim();
  if (!value || value.startsWith('~')) {
    state.error = '请输入非空的远端绝对路径（不能以 ~ 开头）';
    renderProjectlessDirPicker();
    return false;
  }
  finishProjectlessDirPicker(value);
  return true;
}

async function browseProjectlessDir(path) {
  const state = projectlessDirPicker;
  if (!state || state.done) return;
  const dev = state.deviceId || STATE.activeDeviceId || '';
  const seq = ++state.browseSeq;
  const target = typeof path === 'string' ? path.trim() : '';
  state.browseLoading = true;
  state.browseError = '';
  renderProjectlessDirPicker();
  let r = null;
  try {
    const params = target ? new URLSearchParams({ path: target }) : new URLSearchParams({ rootsOnly: '1' });
    r = await api(`/api/client/devices/${encodeURIComponent(dev)}/fs?${params}`);
  } catch (e) {
    r = { ok: false, error: String(e?.message || e || 'browse failed') };
  }
  if (projectlessDirPicker !== state || state.done || seq !== state.browseSeq) return;
  state.browseLoading = false;
  const page = r?.result && typeof r.result === 'object' &&
    (r.result.directories || r.result.roots || r.result.path !== undefined) ? r.result : r;
  const status = typeof r?.status === 'number' ? r.status : 200;
  const failed = !r || r.ok === false || r.allowed === false || page?.manualFallback || status === 403 || status >= 400;
  if (failed) {
    state.browseAvailable = false;
    const msg = r?.error ? (typeof r.error === 'string' ? r.error : r.error.message) : '';
    state.browseError = msg
      ? `远端目录浏览不可用（${msg}），已切换为纯路径输入模式。`
      : '远端目录浏览不可用，已切换为纯路径输入模式（请直接输入远端绝对路径）。';
  } else {
    state.browseAvailable = true;
    state.browseError = '';
    state.page = page && typeof page === 'object' ? page : {};
    state.browsePath = typeof state.page.path === 'string' ? state.page.path : target;
  }
  renderProjectlessDirPicker();
}

function openProjectlessDirectoryPicker(detail) {
  const d = detail && typeof detail === 'object' ? detail : {};
  if (projectlessDirPicker) finishProjectlessDirPicker(null);
  const completeRaw = typeof d.complete === 'function' ? d.complete : function () {};
  let called = false;
  const complete = value => {
    if (called) return;
    called = true;
    completeRaw(value);
  };
  if (typeof document === 'undefined' || typeof document.createElement !== 'function') {
    complete(null);
    return null;
  }
  if (!root) {
    try { mount(); } catch (_) {}
  }
  const defaultPath = typeof d.defaultPath === 'string' ? d.defaultPath : '';
  const dialog = document.createElement('dialog');
  dialog.className = 'crm-scanner crm-pl-picker';
  dialog.setAttribute('aria-labelledby', 'crm-pl-dir-title');
  dialog.innerHTML = `
    <div class="crm-pl-picker-head">
      <span class="crm-pl-picker-title" id="crm-pl-dir-title">选择项目外聊天文件夹（远端）</span>
      <button type="button" class="crm-btn crm-xs" data-crm-pl-act="cancel">取消</button>
    </div>
    <div class="crm-pl-picker-toolbar">
      <button type="button" class="crm-btn crm-xs" data-crm-pl-act="roots">盘符 / 根目录</button>
      <button type="button" class="crm-btn crm-xs" data-crm-pl-act="up">上一级</button>
      <button type="button" class="crm-btn crm-xs" data-crm-pl-act="browse">浏览输入的路径</button>
    </div>
    <div class="crm-pl-picker-current" id="crm-pl-dir-current"></div>
    <div class="crm-pl-dir-list" id="crm-pl-dir-list"></div>
    <label class="crm-pl-picker-label" for="crm-pl-dir-input">远端绝对路径</label>
    <input class="crm-input crm-pl-picker-input" id="crm-pl-dir-input" data-crm-pl-input="1" value="${esc(defaultPath)}" placeholder="例如 E:\\root 或 /home/user/Codex" />
    <div class="crm-pl-picker-status" id="crm-pl-dir-status" role="status"></div>
    <div class="crm-pl-picker-error" id="crm-pl-dir-error"></div>
    <div class="crm-pl-picker-footer">
      <button type="button" class="crm-btn crm-xs" data-crm-pl-act="use-current">选择当前浏览目录</button>
      <button type="button" class="crm-btn crm-primary" data-crm-pl-act="confirm">确定</button>
    </div>`;

  const initialInputEl = dialog.querySelector('#crm-pl-dir-input');
  if (initialInputEl) initialInputEl.value = defaultPath;
  const state = {
    dialog,
    complete,
    defaultPath,
    inputValue: defaultPath,
    deviceId: typeof d.deviceId === 'string' ? d.deviceId : (STATE.activeDeviceId || ''),
    page: null,
    browsePath: '',
    browseAvailable: true,
    browseLoading: false,
    browseError: '',
    browseSeq: 0,
    error: '',
    done: false,
  };
  projectlessDirPicker = state;

  dialog.addEventListener('click', e => {
    const target = e.target;
    if (!target || typeof target.closest !== 'function') return;
    const dirBtn = target.closest('[data-crm-pl-dir]');
    if (dirBtn) {
      const dirPath = dirBtn.dataset.crmPlDir;
      browseProjectlessDir(dirPath);
      return;
    }
    const actBtn = target.closest('[data-crm-pl-act]');
    if (!actBtn) return;
    const act = actBtn.dataset.crmPlAct;
    if (act === 'cancel') { finishProjectlessDirPicker(null); return; }
    if (act === 'confirm') { confirmProjectlessDirPicker(); return; }
    if (act === 'roots') { browseProjectlessDir(''); return; }
    if (act === 'up') { browseProjectlessDir(state.page?.parent || ''); return; }
    if (act === 'browse') {
      const inputEl = dialog.querySelector('#crm-pl-dir-input');
      browseProjectlessDir(inputEl && typeof inputEl.value === 'string' ? inputEl.value : state.inputValue);
      return;
    }
    if (act === 'use-current' && state.browseAvailable && state.browsePath) {
      state.inputValue = state.browsePath;
      const inputEl = dialog.querySelector('#crm-pl-dir-input');
      if (inputEl) inputEl.value = state.browsePath;
      state.error = '';
      renderProjectlessDirPicker();
    }
  });
  dialog.addEventListener('input', e => {
    const inputEl = dialog.querySelector('#crm-pl-dir-input');
    if (e.target === inputEl || e.target?.dataset?.crmPlInput !== undefined) {
      if (inputEl && typeof inputEl.value === 'string') state.inputValue = inputEl.value;
      state.error = '';
    }
  });
  dialog.addEventListener('cancel', e => {
    e.preventDefault?.();
    finishProjectlessDirPicker(null);
  });
  dialog.addEventListener('close', () => {
    if (!state.done) finishProjectlessDirPicker(null);
  });
  dialog.addEventListener('keydown', e => {
    if (e.key === 'Escape') {
      e.preventDefault?.();
      finishProjectlessDirPicker(null);
    }
  });

  const parentEl = root || document.body || document.documentElement;
  parentEl.appendChild(dialog);
  try { dialog.showModal(); } catch (_) {}
  renderProjectlessDirPicker();
  browseProjectlessDir(defaultPath || '');
  return state;
}

function installHostAndBridgeListeners() {
  window.addEventListener('codexrm:pick-projectless-directory', e => {
    openProjectlessDirectoryPicker(e?.detail || {});
  });
  window.addEventListener('pagehide', () => {
    if (projectlessDirPicker) finishProjectlessDirPicker(null);
  });
  window.addEventListener('codexrm:event', e => {
    const detail = e.detail || {};
    const type = detail.type;
    const p = detail.payload;
    switch (type) {
      case 'device.status': {
        if (p && p.deviceId) {
          STATE.deviceStatuses[p.deviceId] = p;
          const entry = STATE.devices.find(d => d.device && d.device.id === p.deviceId);
          if (entry) entry.status = p;
          scheduleSoftRefresh();
        }
        break;
      }
      case 'devices': {
        if (Array.isArray(p)) {
          STATE.devices = p;
          for (const d of p) if (d.device && d.status) STATE.deviceStatuses[d.device.id] = d.status;
          scheduleSoftRefresh();
        }
        break;
      }
      case 'devices.active': {
        if (p?.deviceId !== undefined) {
          setActiveDevice(p.deviceId || null);
          scheduleSoftRefresh();
        }
        break;
      }
      case 'prefs': {
        if (p && typeof p === 'object') {
          STATE.prefs = Object.assign({}, STATE.prefs, p);
          window.CodexRM.applyPrefs(STATE.prefs);
          scheduleSoftRefresh();
        }
        break;
      }
      case 'transfers': {
        if (Array.isArray(p)) {
          STATE.transfers = p;
          if (STATE.ui.open && STATE.ui.tab === 'transfers') {
            // Preserve focus on buttons only; list buttons re-render fast.
            const active = document.activeElement;
            const inList = active && active.closest && active.closest('#crm-transfer-list');
            if (!inList) scheduleSoftRefresh();
            else updateTransferCardsOnly();
          }
          renderDock();
        }
        break;
      }
      case 'transfers.inbox': {
        STATE.inbox = p || {};
        scheduleSoftRefresh();
        break;
      }
      case 'delivery':
      case 'receipt': {
        if (p && p.deliveryId) {
          const idx = STATE.receipts.findIndex(r => r.deliveryId === p.deliveryId);
          if (idx >= 0) STATE.receipts[idx] = p;
          else STATE.receipts.unshift(p);
          scheduleSoftRefresh();
        }
        break;
      }
      case 'offline':
      case 'offline.queue': {
        if (Array.isArray(p) && !p.length) void loadReceiptsAndOffline();
        else if (Array.isArray(p)) {
          // Merge per device list into global list.
          const devIds = new Set(p.map(m => m.deviceId));
          const rest = STATE.offline.filter(m => !devIds.has(m.deviceId));
          STATE.offline = rest.concat(p);
          scheduleSoftRefresh();
        }
        break;
      }
      case 'update': {
        STATE.update = p;
        scheduleSoftRefresh();
        break;
      }
      case 'toast': {
        if (p && typeof p === 'object') {
          toast(p.title || 'CodexRM 通知', p.body || '', p.kind === 'approval' ? 'warn' : 'info', p.target, { threadId: p.threadId, deviceId: p.deviceId });
          if (STATE.prefs.notificationsEnabled) {
            nativeAction('app:notify', {
              title: String(p.title || 'CodexRM').slice(0, 120),
              body: String(p.body || '').slice(0, 240),
              threadId: p.deviceId ? p.threadId || '' : '',
              deviceId: p.deviceId || '',
            });
          }
          if (STATE.prefs.soundEnabled) {
            if (p.kind === 'turn' || p.kind === 'file') playSound(/失败|中断/.test(p.title || '') ? 'fail.wav' : 'done.wav');
            else if (p.kind === 'approval') playSound('codex-notification.wav');
          }
        }
        break;
      }
    }
  });

  window.addEventListener('codexrm:conflict', e => {
    const d = e.detail || {};
    if (d.deviceId !== STATE.activeDeviceId || !d.threadId) return;
    STATE.ui.conflict = d;
    toast('会话当前只读', '点击查看电脑端占用情况', 'warn', 'transport');
    scheduleSoftRefresh();
  });
  window.addEventListener('codexrm:delivery', e => {
    if (e.detail?.deviceId !== STATE.activeDeviceId) return;
    toast(e.detail.offline ? '已加入本机离线队列' : '等待电脑确认', '点击查看回执和队列，请勿重复发送', 'warn', 'queue');
    void loadReceiptsAndOffline();
  });
  window.addEventListener('codexrm:approval-error', e => toast('审批未送达', e.detail.message, 'err'));
  window.addEventListener('codexrm:files-changed', () => {
    if (STATE.ui.tab === 'transfers') scheduleSoftRefresh();
  });

  window.addEventListener('codexrm:need-pairing', () => {
    if (!STATE.activeDeviceId && STATE.ui.open === false) {
      // Show gentle one-time hint toast instead of stealing focus on boot.
      if (!sessionStorage.getItem('codexrm:pairHintShown')) {
        try { sessionStorage.setItem('codexrm:pairHintShown', '1'); } catch (_) {}
        toast('欢迎使用 CodexRM 远程客户端', '点击右上角「设备」配对您的远程电脑', 'info');
      }
    }
  });

  try {
    if (window.chrome && window.chrome.webview) {
      window.chrome.webview.addEventListener('message', e => {
        const d = e && e.data;
        if (!d || typeof d !== 'object') return;
        if (d.event === 'tray:action' && d.payload) handleTrayAction(d.payload);
        else if (d.event === 'deep:link' && d.payload) {
          const inp = d.payload.input || d.payload.url || '';
          if (inp) { STATE.ui.pairInput = inp; openPanel('devices'); renderPanel(); }
        }
      });
    }
  } catch (_) {}
}

function updateTransferCardsOnly() {
  // Simple safe partial update: only when panel body not focused by user input (transfer tab has no text inputs except checkboxes).
  const body = panelEl && panelEl.querySelector('#crm-panel-body');
  if (!body) return;
  const st = body.scrollTop;
  body.innerHTML = renderTransfersTab();
  body.scrollTop = st;
}

function restorePendingNavigation() {
  try {
    const raw = sessionStorage.getItem('codexrm:pendingOpenThread');
    if (raw) {
      sessionStorage.removeItem('codexrm:pendingOpenThread');
      const obj = JSON.parse(raw);
      if (obj && obj.threadId && obj.deviceId && obj.deviceId === STATE.activeDeviceId) {
        openNativeThread(obj.threadId);
        return true;
      }
    }
  } catch (_) {}
  return false;
}

// Smoke test self-reporting when launched with --smoke-test by CodexRM.exe.
function installSmokeReporter() {
  if (!window.__CODEXRM_SMOKE_TEST__) return;
  const params = new URLSearchParams(window.location.search);
  const smokePanel = params.get('crm_smoke_panel') || '';
  const smokeThread = params.get('crm_smoke_thread') || '';

  const startAt = Date.now();
  const poll = setInterval(async () => {
    try {
      const rootDiv = document.getElementById('root');
      const hasChildren = rootDiv && rootDiv.childElementCount > 0;
      const rootText = rootDiv ? (rootDiv.innerText || '') : '';
      const loaderGone = !document.querySelector('.startup-loader') || !document.body.hasAttribute('data-desktop-starting');
      const elapsed = Date.now() - startAt;
      if ((!hasChildren || elapsed < 1800) && elapsed < 14000) return;
      if (hasChildren && elapsed < 4500 && document.querySelector('.startup-loader')) return; // allow startup settle
      clearInterval(poll);

      let extra = {};
      if (smokePanel || smokeThread) {
        if (smokeThread) openNativeThread(smokeThread);
        else if (TABS.some(t => t.id === smokePanel)) openPanel(smokePanel);
        await new Promise(r => setTimeout(r, 900));
      }

      const stateSnap = window.CodexRM.startSmokeScreenshotState();
      const loaderStillCovering = document.body && document.body.hasAttribute('data-desktop-starting');
      const currentText = rootDiv?.innerText || '';
      const ok = !/Couldn't load messages|ChatGPT hit a snag/i.test(currentText) && !!(hasChildren && window.CodexRM && window.CodexRM.getState().authenticated);
      const report = {
        ok: ok && !loaderStillCovering && rootText.trim().length > 0,
        frontendRendered: hasChildren,
        loaderStillCovering: loaderStillCovering,
        rootTextLength: rootText.trim().length,
        authenticated: !!(window.CodexRM && window.CodexRM.getState().authenticated),
        hostBridgeConnected: stateSnap.hostSessions > 0,
        snapshot: stateSnap,
        extra: extra,
        elapsedMs: Date.now() - startAt,
      };
      if (!report.ok && !report.frontendRendered) report.ok = false;

      await nativeAction('app:smokeReport', report);
    } catch (e) {
      // keep polling until timeout
    }
  }, 500);
}

function boot() {
  mount();
  installHostAndBridgeListeners();
  window.CodexRM.ready.then(async () => {
    STATE.ready = true;
    await refreshBootstrap();
    root.classList.toggle('crm-light', themeIsLight());
    if (!restorePendingNavigation()) {
      // Surface pairing panel on first run with zero devices so user can pair immediately.
      if (!STATE.devices.length) openPanel('devices');
    }
    installSmokeReporter();
  });
}

if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', boot, { once: true });
else boot();
