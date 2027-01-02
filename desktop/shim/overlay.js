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
  presets: [],
  update: null,
  deviceStatuses: {}, // deviceId -> TransportState
  capabilities: {},   // deviceId -> info map
  threadDeleteCapable: false,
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
    models: null,
    modelsLoading: false,
    modelQuery: '',
    transportMode: 'auto',
    nat: null,
    natLoading: false,
    threads: [],
    threadsCursor: null,
    threadsCwd: '',
    threadsArchived: false,
    threadsLoading: false,
    threadsCached: false,
    threadSearch: '',
    threadPins: new Set(),
    currentThreadId: '',
    currentThreadTitle: '',
    currentThreadWorkspace: '',
    threadTurns: [],
    threadReadOnly: false,
    threadConflict: false,
    threadLoading: false,
    composeText: '',
    composeModel: '',
    composeEffort: '',
    composeSandbox: 'workspace-write',
    composeApproval: 'on-request',
    composeProvider: '',
    composeMode: 'default', // default | plan
    composeSteer: false,
    composeQueue: false,
    composeAllowOffline: true,
    composeExpectedTurnId: '',
    composeFiles: [], // DraftFile list (staged)
    composeBusy: false,
    lastSendInfo: '',
    stagingBusy: false,
    toasts: [],
  },
};

const imageCache = new Map();
let root = null;
let dockEl = null;
let panelEl = null;
let toastStackEl = null;
let panelRenderTimer = null;
let pendingOpenThread = null;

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
  const resp = await window.CodexRM.nativeFetch(path, {
    method: opts.method || (body !== undefined ? 'POST' : 'GET'),
    headers,
    body,
    credentials: 'same-origin',
  });
  let data = null;
  try { data = await resp.json(); } catch (_) { data = { ok: false, error: 'HTTP ' + resp.status }; }
  if (data === null || typeof data !== 'object') data = { ok: false, error: '响应格式异常' };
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
  };
  STATE.ui.toasts.unshift(item);
  if (STATE.ui.toasts.length > 5) STATE.ui.toasts.length = 5;
  renderToasts();
  setTimeout(() => {
    STATE.ui.toasts = STATE.ui.toasts.filter(t => t.id !== id);
    renderToasts();
  }, 6500);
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

function activeDeviceEntry() {
  return STATE.devices.find(d => d.device && d.device.id === STATE.activeDeviceId) || STATE.devices[0] || null;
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
  { id: 'threads', label: '会话与发送' },
  { id: 'transfers', label: '文件助手' },
  { id: 'queue', label: '回执与离线队列' },
  { id: 'settings', label: '设置' },
];

function mount() {
  if (root) return;
  root = document.createElement('div');
  root.id = 'codexrm-root';
  if (themeIsLight()) root.classList.add('crm-light');
  root.innerHTML = `
    <div class="crm-dock" id="crm-dock"></div>
    <div class="crm-panel" id="crm-panel" style="display:none"></div>
    <div class="crm-toast-stack" id="crm-toast-stack"></div>
  `;
  (document.body || document.documentElement).appendChild(root);
  dockEl = root.querySelector('#crm-dock');
  panelEl = root.querySelector('#crm-panel');
  toastStackEl = root.querySelector('#crm-toast-stack');

  dockEl.addEventListener('click', onDockClick);
  panelEl.addEventListener('click', onPanelClick);
  panelEl.addEventListener('change', onPanelChange);
  panelEl.addEventListener('input', onPanelInput);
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
  window.addEventListener('keydown', e => {
    if ((e.ctrlKey || e.metaKey) && e.shiftKey && (e.key === 'R' || e.key === 'r')) {
      e.preventDefault();
      STATE.ui.open ? closePanel() : openPanel(STATE.ui.tab || 'devices');
    } else if (e.key === 'Escape' && STATE.ui.open) {
      closePanel();
    }
  });

  renderDock();
}

function onDockClick(e) {
  const btn = e.target.closest('button[data-dock]');
  if (!btn) return;
  const k = btn.dataset.dock;
  if (k === 'toggle-collapse') {
    STATE.ui.dockCollapsed = !STATE.ui.dockCollapsed;
    renderDock();
    return;
  }
  if (k === 'hide-dock') {
    STATE.ui.dockCollapsed = true;
    STATE.ui.open = false;
    renderDock();
    renderPanel();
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
  STATE.ui.open = true;
  if (tab) STATE.ui.tab = tab;
  if (opts.wide !== undefined) STATE.ui.wide = opts.wide;
  notice(null, '');
  renderDock();
  renderPanel();
  hydrateAfterOpen();
}

function closePanel() {
  STATE.ui.open = false;
  renderDock();
  renderPanel();
}

function hydrateAfterOpen() {
  const tab = STATE.ui.tab;
  if (tab === 'devices') loadModelsIfNeeded();
  else if (tab === 'transport') { /* status comes from WS + bootstrap */ }
  else if (tab === 'threads') {
    if (!STATE.ui.currentThreadId) loadThreads(false);
    else if (!STATE.ui.threadTurns.length) loadThreadDetail(STATE.ui.currentThreadId, false);
    loadModelsIfNeeded();
  } else if (tab === 'queue') loadReceiptsAndOffline();
  else if (tab === 'settings') { api('/api/client/update').then(u => { STATE.update = u; updateDynamicSections(); }).catch(() => {}); }
  else if (tab === 'transfers') { /* live transfers in state */ }
}

function renderDock() {
  if (!dockEl) return;
  dockEl.classList.toggle('crm-collapsed', STATE.ui.dockCollapsed);
  if (themeIsLight()) dockEl.classList.add('crm-light'); else dockEl.classList.remove('crm-light');
  const st = deviceStatus(STATE.activeDeviceId);
  const tl = transportLabel(st);
  const dev = activeDevice();
  const devCount = STATE.devices.length;
  const runningTransfers = STATE.transfers.filter(t => t.status === 'running' || t.status === 'queued').length;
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
      <span class="crm-dot ${dotCls}"></span><span class="crm-dock-label">${esc(dev ? dev.alias : '未配对')}</span>
      <span class="crm-count-pill">${devCount}</span>
    </button>
    <button data-dock="transport" class="${STATE.ui.open && STATE.ui.tab === 'transport' ? 'crm-active' : ''}" title="连接链路与 NAT 诊断">
      <span class="crm-dock-label">${esc(tl.text)}</span>
      ${st.rttMs > 0 ? `<span style="opacity:.8;font-size:11px">${Number(st.rttMs)}ms</span>` : ''}
      ${detachText ? `<span style="font-size:11px;color:var(--crm-amber)">${esc(detachText)}</span>` : ''}
    </button>
    <button data-dock="threads" class="${STATE.ui.open && STATE.ui.tab === 'threads' ? 'crm-active' : ''}" title="远程会话、提示菜单与模型选择">会话</button>
    <button data-dock="transfers" class="${STATE.ui.open && STATE.ui.tab === 'transfers' ? 'crm-active' : ''}" title="文件传输助手">
      <span class="crm-dock-label">收发</span>
      ${runningTransfers ? `<span class="crm-count-pill">${runningTransfers}</span>` : ''}
    </button>
    <button data-dock="queue" class="${STATE.ui.open && STATE.ui.tab === 'queue' ? 'crm-active' : ''}" title="投递回执与离线待发队列">
      <span class="crm-dock-label">队列</span>
      ${unconfirmed + offlineCount ? `<span class="crm-count-pill">${unconfirmed + offlineCount}</span>` : ''}
    </button>
    <button data-dock="settings" class="${STATE.ui.open && STATE.ui.tab === 'settings' ? 'crm-active' : ''}" title="外观、壁纸、声音与更新">设置</button>
    <button data-dock="toggle-collapse" title="收起快捷栏" style="padding:5px 7px">▾</button>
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
  panelEl.classList.toggle('crm-wide', STATE.ui.wide || (STATE.ui.tab === 'threads' && !!STATE.ui.currentThreadId));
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
  hydrateVisualizations(panelEl);
  hydrateInlineImages(panelEl);
  if (STATE.ui.tab === 'devices') updatePairQrPreviewIfNeeded();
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
    case 'threads': return noticeHtml + renderThreadsTab();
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
    if (!STATE.ui.open) return;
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
          <button class="crm-btn crm-xs" data-act="open-device-threads" data-id="${esc(d.id)}">查看会话</button>
          <button class="crm-btn crm-xs crm-danger" data-act="remove-device" data-id="${esc(d.id)}" title="撤销该设备在中继上的授权并移除">移除并撤销</button>
        </div>
        <details style="margin-top:8px" ${active ? '' : ''}>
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
        <button class="crm-btn crm-primary" data-act="do-pair" ${STATE.ui.pairBusy ? 'disabled' : ''}>${STATE.ui.pairBusy ? '配对加密握手中…' : '配对并连接'}</button>
        <button class="crm-btn crm-ghost" data-act="toggle-pair-qr">${STATE.ui.showPairQr ? '收起二维码' : '显示二维码'}</button>
      </div>
      <input type="file" id="crm-qr-file" accept="image/*" style="display:none" />
      ${qrHtml}
    </div>
  `;
}

function updatePairQrPreviewIfNeeded() {
  if (STATE.ui.showPairQr && !STATE.ui.qrDataUrl && (STATE.ui.qrText || STATE.ui.pairInput)) {
    // Do not auto-generate on each keystroke; wait for explicit button or leave blank.
  }
}

async function loadModelsIfNeeded(force = false) {
  if (STATE.ui.modelsLoading) return;
  if (STATE.ui.models && !force) return;
  const devId = STATE.activeDeviceId || (activeDevice() && activeDevice().id);
  if (!devId) return;
  STATE.ui.modelsLoading = true;
  try {
    const res = await api(`/api/client/devices/${encodeURIComponent(devId)}/models`);
    if (res && res.ok) STATE.ui.models = res;
  } catch (_) {}
  STATE.ui.modelsLoading = false;
  if (STATE.ui.open && (STATE.ui.tab === 'threads' || STATE.ui.tab === 'devices')) renderPanel();
}

// ---------- Transport & NAT ----------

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
        <div>当前设备</div><div>${esc(dev ? (dev.alias + ' · ' + dev.server) : '未选择设备')}</div>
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
        <button class="crm-btn crm-xs" data-act="reconnect-direct">重新协商直连</button>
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

// ---------- Threads, Models, Prompts, Visualize, Images ----------

function modelOptionsHtml(selectedModel, query) {
  const m = STATE.ui.models;
  if (!m) return `<option value="">默认模型</option>`;
  const q = (query || '').toLowerCase();
  let html = `<option value="" ${!selectedModel ? 'selected' : ''}>默认模型</option>`;
  if (Array.isArray(m.providers)) {
    for (const p of m.providers) {
      const models = Array.isArray(p.models) ? p.models : [];
      const filtered = models.filter(mod => {
        const label = `${mod.displayName || ''} ${mod.id || mod.model || ''}`.toLowerCase();
        return !q || label.includes(q) || String(p.name || p.id || '').toLowerCase().includes(q);
      });
      if (!filtered.length) continue;
      html += `<optgroup label="${esc(p.name || p.id || p.runtimeId || 'Provider')}">`;
      for (const mod of filtered) {
        if (mod.hidden) continue;
        const val = mod.id || mod.model || '';
        html += `<option value="${esc(val)}" ${selectedModel === val ? 'selected' : ''}>${esc(mod.displayName || val)}</option>`;
      }
      html += `</optgroup>`;
    }
  } else if (Array.isArray(m.data)) {
    for (const mod of m.data) {
      const val = mod.id || mod.model || '';
      html += `<option value="${esc(val)}" ${selectedModel === val ? 'selected' : ''}>${esc(mod.displayName || val)}</option>`;
    }
  }
  return html;
}

function selectedModelEntry() {
  const m = STATE.ui.models;
  const sel = STATE.ui.composeModel;
  if (!m || !sel) return null;
  if (Array.isArray(m.providers)) {
    for (const p of m.providers) {
      for (const mod of (p.models || [])) {
        if ((mod.id || mod.model) === sel) return mod;
      }
    }
  } else if (Array.isArray(m.data)) {
    for (const mod of m.data) if ((mod.id || mod.model) === sel) return mod;
  }
  return null;
}

function effortOptionsHtml() {
  const mod = selectedModelEntry();
  let efforts = ['low', 'medium', 'high', 'xhigh'];
  if (mod && Array.isArray(mod.supportedReasoningEfforts) && mod.supportedReasoningEfforts.length) {
    efforts = mod.supportedReasoningEfforts.map(e => (typeof e === 'string' ? e : e.reasoningEffort)).filter(Boolean);
  }
  return ['', ...efforts].map(v => `<option value="${esc(v)}" ${STATE.ui.composeEffort === v ? 'selected' : ''}>${v || '默认推理强度'}</option>`).join('');
}

function providerOptionsHtml() {
  const m = STATE.ui.models;
  let html = `<option value="" ${!STATE.ui.composeProvider ? 'selected' : ''}>默认模型提供商</option>`;
  if (m && Array.isArray(m.providers)) {
    for (const p of m.providers) {
      const id = p.id || p.runtimeId || '';
      if (!id) continue;
      html += `<option value="${esc(id)}" ${STATE.ui.composeProvider === id ? 'selected' : ''}>${esc(p.name || id)}</option>`;
    }
  }
  return html;
}

function renderThreadsTab() {
  if (STATE.ui.currentThreadId) return renderThreadDetailView();

  const rows = STATE.ui.threads.map(t => {
    const tid = t.id || t.threadId || '';
    const name = t.name || t.title || (t.preview ? String(t.preview).slice(0, 40) : '') || tid.slice(0, 12);
    const pinned = STATE.ui.threadPins.has(tid);
    const archived = !!t.archived;
    const statusType = t.status && t.status.type ? t.status.type : '';
    return `
      <div class="crm-thread-row" data-thread-open="${esc(tid)}">
        <div class="crm-thread-main">
          <div class="crm-thread-title">${pinned ? '📌 ' : ''}${esc(name)}</div>
          <div class="crm-thread-preview">${esc(t.preview || t.cwd || '')}</div>
          <div class="crm-sub">${esc(t.cwd || '')} · ${t.updatedAt ? fmtTime(t.updatedAt) : ''} ${statusType === 'active' ? '· 运行中' : ''}</div>
        </div>
        <div class="crm-thread-actions">
          <button class="crm-btn crm-xs" data-act="thread-pin" data-id="${esc(tid)}" data-pinned="${pinned ? '1' : '0'}" title="置顶/取消置顶">${pinned ? '取消顶' : '置顶'}</button>
          <button class="crm-btn crm-xs" data-act="thread-rename" data-id="${esc(tid)}" title="重命名">改名</button>
          <button class="crm-btn crm-xs" data-act="thread-archive" data-id="${esc(tid)}" data-archived="${archived ? '1' : '0'}">${archived ? '取消归档' : '归档'}</button>
          ${STATE.threadDeleteCapable ? `<button class="crm-btn crm-xs crm-danger" data-act="thread-delete" data-id="${esc(tid)}">永久删除</button>` : ''}
        </div>
      </div>
    `;
  }).join('');

  return `
    <div class="crm-card">
      <div class="crm-card-title"><span>远程会话列表</span><span class="crm-badge ${deviceStatus(STATE.activeDeviceId).online ? 'green' : 'amber'}">${deviceStatus(STATE.activeDeviceId).online ? '在线' : '离线/缓存'}</span></div>
      <div class="crm-grid2">
        <div>
          <label class="crm-label">工作目录过滤 (cwd，可选)</label>
          <input class="crm-input" id="crm-thread-cwd" data-field="threadsCwd" value="${esc(STATE.ui.threadsCwd)}" placeholder="按项目目录过滤" />
        </div>
        <div>
          <label class="crm-label">关键词搜索（电脑 Agent 索引）</label>
          <input class="crm-input" id="crm-thread-search" data-field="threadSearch" value="${esc(STATE.ui.threadSearch)}" placeholder="搜索会话标题/内容" />
        </div>
      </div>
      <div class="crm-row-tight">
        <label class="crm-check"><input type="checkbox" id="crm-thread-archived" data-field="threadsArchived" ${STATE.ui.threadsArchived ? 'checked' : ''} /> 显示已归档会话</label>
      </div>
      <div class="crm-row">
        <button class="crm-btn crm-xs crm-primary" data-act="load-threads">查询会话</button>
        <button class="crm-btn crm-xs" data-act="new-thread-compose">＋ 新会话</button>
        <button class="crm-btn crm-xs" data-act="refresh-workspaces">工作区列表</button>
        ${STATE.ui.threadsCached ? '<span class="crm-badge amber">本地离线缓存</span>' : ''}
      </div>
    </div>

    ${renderConflictBanner()}

    <div class="crm-card">
      <div class="crm-card-title">提示菜单预设</div>
      <div class="crm-row-tight">
        ${(STATE.presets || []).map(p => `<button class="crm-btn crm-xs" data-act="apply-preset" data-id="${esc(p.id)}" title="${esc(p.subtitle || '')}">${esc(p.title)}</button>`).join('')}
      </div>
      <div class="crm-sub" style="margin-top:6px">点击预设可填入下方输入框或直接打开输入面板编辑；「计划模式」切换 Plan 协作模式，不会立即发送。</div>
    </div>

    ${renderQuickComposer(false)}

    <div class="crm-card">
      <div class="crm-card-title"><span>会话列表 (${STATE.ui.threads.length})</span>${STATE.ui.threadsCursor ? '<button class="crm-btn crm-xs" data-act="load-more-threads">加载更多</button>' : ''}</div>
      <div id="crm-threads-list">${rows || '<div class="crm-empty">点击「查询会话」加载远程电脑上的会话。</div>'}</div>
    </div>
  `;
}

function renderConflictBanner() {
  if (!STATE.ui.threadConflict) return '';
  return `
    <div class="crm-banner warn">
      <div><b>会话正被电脑端 Codex 桌面应用占用（只读模式）</b></div>
      <div style="margin-top:4px">当前展示只读快照，不会与电脑端 Codex 争抢写入权。您可以在电脑上切换会话，或点击下方按钮关闭电脑端 Codex 桌面应用后在此继续。</div>
      <div class="crm-row-tight">
        <button class="crm-btn crm-xs" data-act="reload-readonly">刷新只读快照</button>
        <button class="crm-btn crm-xs crm-primary" data-act="close-desktop-codex">关闭桌面 Codex</button>
        <button class="crm-btn crm-xs crm-ghost" data-act="dismiss-conflict">知道了</button>
      </div>
    </div>
  `;
}

function renderQuickComposer(inThread) {
  const filesHtml = STATE.ui.composeFiles.map((f, i) => `
    <span class="crm-chip">${esc(f.name)} (${fmtBytes(f.size)}) <button class="crm-btn crm-xs crm-ghost" data-act="remove-compose-file" data-idx="${i}" style="padding:0 4px">✕</button></span>
  `).join('');

  return `
    <div class="crm-card">
      <div class="crm-card-title">
        <span>${inThread ? '在此会话中发送消息' : '发送远程消息 / 新建会话'}</span>
        ${STATE.ui.composeMode === 'plan' ? '<span class="crm-badge blue">计划模式 Plan</span>' : ''}
        ${STATE.ui.composeSteer ? '<span class="crm-badge amber">Steer 立即补充</span>' : ''}
      </div>
      ${!inThread ? `
      <div class="crm-grid2">
        <div>
          <label class="crm-label">目标会话 ID（留空自动新建会话）</label>
          <input class="crm-input" data-field="currentThreadTarget" value="${esc(STATE.ui.targetThreadId || '')}" placeholder="留空新建会话" />
        </div>
        <div>
          <label class="crm-label">工作目录 cwd（新建会话时使用）</label>
          <input class="crm-input" data-field="composeCwd" value="${esc(STATE.ui.composeCwd || '')}" placeholder="默认使用电脑 Agent 工作目录" />
        </div>
      </div>` : ''}
      <label class="crm-label">消息内容</label>
      <textarea class="crm-input" id="crm-compose-text" data-field="composeText" placeholder="输入要发送给远程 Codex 的指令…（离线时纯文本消息会进入可取消的发送队列）">${esc(STATE.ui.composeText)}</textarea>
      ${filesHtml ? `<div style="margin-top:4px">${filesHtml}</div>` : ''}
      <div class="crm-row-tight">
        <button class="crm-btn crm-xs" data-act="pick-compose-files" ${STATE.ui.stagingBusy ? 'disabled' : ''}>添加附件 (P2P/图片)</button>
        <button class="crm-btn crm-xs" data-act="open-model-selector">选择模型 / 强度</button>
        <button class="crm-btn crm-xs ${STATE.ui.composeMode === 'plan' ? 'crm-primary' : ''}" data-act="toggle-plan-mode">计划模式</button>
      </div>
      <div class="crm-grid2">
        <div>
          <label class="crm-label">模型（按提供商分组）</label>
          <select class="crm-input" id="crm-compose-model" data-field="composeModel">${modelOptionsHtml(STATE.ui.composeModel, '')}</select>
        </div>
        <div>
          <label class="crm-label">推理强度</label>
          <select class="crm-input" data-field="composeEffort">${effortOptionsHtml()}</select>
        </div>
        <div>
          <label class="crm-label">沙盒</label>
          <select class="crm-input" data-field="composeSandbox">
            ${['workspace-write', 'read-only', 'danger-full-access'].map(v => `<option value="${v}" ${STATE.ui.composeSandbox === v ? 'selected' : ''}>${v}</option>`).join('')}
          </select>
        </div>
        <div>
          <label class="crm-label">审批策略</label>
          <select class="crm-input" data-field="composeApproval">
            ${['on-request', 'on-failure', 'untrusted', 'never'].map(v => `<option value="${v}" ${STATE.ui.composeApproval === v ? 'selected' : ''}>${v}</option>`).join('')}
          </select>
        </div>
      </div>
      <details style="margin-top:8px">
        <summary style="cursor:pointer;font-size:12px;color:var(--crm-muted)">更多发送选项（模型提供商、搜索模型、Steer / 队列）</summary>
        <div class="crm-grid2">
          <div>
            <label class="crm-label">模型搜索过滤</label>
            <input class="crm-input" id="crm-model-search" data-field="modelQuery" value="${esc(STATE.ui.modelQuery)}" placeholder="搜索模型名称…" />
          </div>
          <div>
            <label class="crm-label">模型提供商 (codexrmProvider)</label>
            <select class="crm-input" data-field="composeProvider">${providerOptionsHtml()}</select>
          </div>
        </div>
        <div id="crm-model-filtered-list" style="margin-top:4px">
          ${STATE.ui.modelQuery ? `<div class="crm-row-tight">${filteredModelButtonsHtml()}</div>` : ''}
        </div>
        <div class="crm-row-tight">
          <label class="crm-check"><input type="checkbox" data-field="composeSteer" ${STATE.ui.composeSteer ? 'checked' : ''} /> Steer 补充当前任务</label>
          <label class="crm-check"><input type="checkbox" data-field="composeQueue" ${STATE.ui.composeQueue ? 'checked' : ''} /> 加入电脑端排队队列</label>
          <label class="crm-check"><input type="checkbox" data-field="composeAllowOffline" ${STATE.ui.composeAllowOffline ? 'checked' : ''} /> 离线时入队</label>
        </div>
        ${STATE.ui.composeSteer ? `
          <label class="crm-label">预期正在运行的 Turn ID（Steer 必填）</label>
          <input class="crm-input" data-field="composeExpectedTurnId" value="${esc(STATE.ui.composeExpectedTurnId)}" placeholder="turn_…" />
        ` : ''}
      </details>
      <div class="crm-row">
        <button class="crm-btn crm-primary" data-act="send-message" ${STATE.ui.composeBusy ? 'disabled' : ''}>${STATE.ui.composeBusy ? '发送中…' : '发送消息'}</button>
        <button class="crm-btn crm-xs" data-act="apply-preset" data-id="code-review">代码审查预设</button>
        <button class="crm-btn crm-xs" data-act="apply-preset" data-id="goal">目标预设</button>
        <button class="crm-btn crm-xs" data-act="insert-into-native-composer">填入 Codex 原生输入框</button>
      </div>
      ${STATE.ui.lastSendInfo ? `<div class="crm-sub" style="margin-top:6px">${esc(STATE.ui.lastSendInfo)}</div>` : ''}
      <input type="file" id="crm-compose-file-input" multiple style="display:none" />
    </div>
  `;
}

function filteredModelButtonsHtml() {
  const q = STATE.ui.modelQuery.toLowerCase();
  const out = [];
  const m = STATE.ui.models;
  const scan = (p, mod) => {
    const id = mod.id || mod.model || '';
    const label = `${mod.displayName || ''} ${id} ${(p && (p.name || p.id)) || ''}`.toLowerCase();
    if (label.includes(q) && id && out.length < 12) {
      out.push(`<button class="crm-btn crm-xs" data-act="choose-model" data-model="${esc(id)}" data-effort="${esc((mod.defaultReasoningEffort || ''))}">${esc(mod.displayName || id)}${p ? ' · ' + esc(p.name || p.id) : ''}</button>`);
    }
  };
  if (m && Array.isArray(m.providers)) {
    for (const p of m.providers) for (const mod of (p.models || [])) scan(p, mod);
  } else if (m && Array.isArray(m.data)) {
    for (const mod of m.data) scan(null, mod);
  }
  return out.join('') || '<span class="crm-sub">无匹配模型</span>';
}

function renderThreadDetailView() {
  const threadId = STATE.ui.currentThreadId;
  const receiptsHere = STATE.receipts.filter(r =>
    r.deviceId === STATE.activeDeviceId &&
    (r.threadId === threadId || (!r.threadId && r.workspace && r.workspace === STATE.ui.currentThreadWorkspace))
  ).slice(0, 8).reverse();

  const offlineHere = STATE.offline.filter(o =>
    o.deviceId === STATE.activeDeviceId &&
    (o.status === 'queued' || o.status === 'unconfirmed' || o.status === 'sending') &&
    (o.threadId === threadId || (!o.threadId && o.workspace && o.workspace === STATE.ui.currentThreadWorkspace))
  );

  const turnsHtml = STATE.ui.threadTurns.map(turn => {
    const items = Array.isArray(turn.items) ? turn.items : [];
    const inner = items.map(it => renderTurnItem(it, threadId)).join('');
    const st = turn.status || '';
    return `<div style="margin-bottom:10px"><div class="crm-sub" style="margin-bottom:4px">Turn ${esc(String(turn.id || '').slice(0, 10))} · ${esc(st)}</div>${inner}</div>`;
  }).join('');

  const receiptsBadges = receiptsHere.map(r => {
    const map = {
      confirmed: ['green', '✓ 已送达确认'],
      queued: ['blue', '已排队 ✓'],
      pending: ['amber', '⏳ 待核对回执'],
      failed: ['red', '未确认/发送失败'],
      cancelled: ['', '已取消'],
      unknown: ['amber', '未确认'],
    };
    const [cls, label] = map[r.status] || ['', r.status];
    return `<button class="crm-badge ${cls}" style="cursor:pointer" data-act="refresh-receipt" data-delivery="${esc(r.deliveryId)}" title="${esc(r.error || r.preview || '点击核对投递回执（只查状态，不重发）')}">${label} ${esc((r.preview || '').slice(0, 14))}</button>`;
  }).join(' ');

  const offlineBubbles = offlineHere.map(o => `
    <div class="crm-msg offline">
      <div class="crm-msg-meta">
        <span>⏳ 离线待发送（FIFO 按目标顺序自动补发，绝不重复）· ${fmtTime(o.createdAt)}</span>
        ${(o.status === 'queued' || o.status === 'failed') ? `<button class="crm-btn crm-xs crm-danger" data-act="cancel-offline" data-id="${esc(o.id)}">取消待发</button>` : '<span>正在发送/核实</span>'}
      </div>
      <div>${esc(o.text)}</div>
    </div>
  `).join('');

  return `
    <div class="crm-card">
      <div class="crm-row-tight">
        <button class="crm-btn crm-xs" data-act="back-to-threads">← 返回会话列表</button>
        <button class="crm-btn crm-xs" data-act="reload-thread">刷新会话</button>
        <button class="crm-btn crm-xs" data-act="thread-fork" data-id="${esc(threadId)}">Fork 分支</button>
      </div>
      <div class="crm-card-title" style="margin-top:8px;margin-bottom:0">${esc(STATE.ui.currentThreadTitle || threadId)}</div>
      <div class="crm-sub">${esc(STATE.ui.currentThreadWorkspace || '')} · <span class="crm-mono">${esc(threadId)}</span></div>
    </div>

    ${STATE.ui.threadConflict ? renderConflictBanner() : (STATE.ui.threadReadOnly ? `
      <div class="crm-banner warn" style="display:flex;justify-content:space-between;align-items:center;gap:8px">
        <span>只读快照模式（未抢占电脑端写入权）。若电脑端 Codex 正在占用此会话，可关闭桌面 Codex 后发送。</span>
        <button class="crm-btn crm-xs" data-act="close-desktop-codex">关闭桌面 Codex</button>
      </div>` : '')}

    <div class="crm-card" style="max-height:none">
      <div class="crm-card-title">对话内容 (${STATE.ui.threadTurns.length} turns)${STATE.ui.threadLoading ? '<span class="crm-sub">加载中…</span>' : ''}</div>
      <div id="crm-thread-turns">
        ${turnsHtml || '<div class="crm-empty">此会话暂无消息记录，或正在加载。</div>'}
        ${offlineBubbles}
      </div>
    </div>

    ${receiptsBadges ? `<div class="crm-card"><div class="crm-sub" style="margin-bottom:5px">投递回执（点击「待核对」仅向电脑查询状态，绝不自动重发）：</div><div class="crm-row-tight" style="margin-top:2px">${receiptsBadges}</div></div>` : ''}

    ${renderQuickComposer(true)}
  `;
}

const ATTACH_MARKER = '[CodexRM attachment] ';

function extractContentText(item) {
  if (!item) return '';
  if (typeof item.text === 'string') return item.text;
  const c = item.content;
  if (typeof c === 'string') return c;
  if (Array.isArray(c)) {
    return c.map(part => {
      if (typeof part === 'string') return part;
      if (part && typeof part.text === 'string') return part.text;
      return '';
    }).filter(Boolean).join('\n');
  }
  return '';
}

function parseVisualizationRefs(text) {
  const paths = [];
  const s = String(text || '');
  // Format 1: U+E200 "visualize" U+E202 {json/path} U+E201
  const re1 = new RegExp('\\uE200visualize\\uE202([\\s\\S]*?)\\uE201', 'g');
  let m;
  while ((m = re1.exec(s)) !== null) {
    const inner = m[1].trim();
    let p = inner;
    try { const j = JSON.parse(inner); if (j && typeof j.path === 'string') p = j.path; } catch (_) {}
    if (p && !paths.includes(p.trim())) paths.push(p.trim());
  }
  // Format 2: ::codex-inline-vis{file="..."}
  const re2 = /::codex-inline-vis\{([^}]*)\}/g;
  while ((m = re2.exec(s)) !== null) {
    const body = m[1];
    const fm = body.match(/file\s*=\s*"([^"]+)"/) || body.match(/file\s*=\s*'([^']+)'/) || body.match(/file\s*=\s*([^\s]+)/);
    if (fm && fm[1] && !paths.includes(fm[1])) paths.push(fm[1]);
  }
  return paths;
}

function renderInlineFormatting(escapedText) {
  // fenced code blocks -> <pre>, inline `code` -> <code>, paragraphs keep whitespace
  return escapedText
    .replace(/```([\w+-]*)\n([\s\S]*?)```/g, (_m, _lang, code) => `<pre>${code}</pre>`)
    .replace(/`([^`\n]+)`/g, '<code>$1</code>');
}

function renderTurnItem(it, threadId) {
  if (!it || typeof it !== 'object') return '';
  const type = String(it.type || '');

  if (type === 'localImage' || type === 'image' || (it.path && /image/i.test(it.type || ''))) {
    const p = it.path || (it.url && /^data:/.test(it.url) ? null : it.path);
    if (p) return `<div class="crm-inline-img-slot" data-img-path="${esc(p)}" data-thread="${esc(threadId)}"><div class="crm-sub">正在加载图片…</div></div>`;
    if (it.url && /^data:image\//.test(it.url)) return `<img class="crm-inline-img" src="${esc(it.url)}" alt="image"/>`;
  }

  if (type === 'userMessage' || type === 'user' || type === 'agentMessage' || type === 'assistant' || type === 'message' || type === 'agent') {
    let text = extractContentText(it);
    const visPaths = parseVisualizationRefs(text);
    const attChips = [];
    // Strip CodexRM attachment JSON lines into neat download chips.
    text = text.split('\n').map(line => {
      if (line.startsWith(ATTACH_MARKER)) {
        try {
          const j = JSON.parse(line.slice(ATTACH_MARKER.length));
          if (j && j.path) {
            attChips.push(`<div class="crm-row-tight"><span class="crm-chip">📎 ${esc(j.name || '附件')}</span><button class="crm-btn crm-xs" data-act="download-mentioned-file" data-path="${esc(j.path)}" data-thread="${esc(threadId)}">下载附件</button></div>`);
            return '';
          }
        } catch (_) {}
      }
      return line;
    }).filter(Boolean).join('\n');

    // Remove visual markup tokens from prose; render rich widgets beneath.
    text = text
      .replace(/\uE200visualize\uE202[\s\S]*?\uE201/g, '')
      .replace(new RegExp('\\uE200visualize\\uE202[\\s\\S]*?\\uE201', 'g'), '')
      .replace(/::codex-inline-vis\{[^}]*\}/g, '')
      .trim();

    const roleClass = (type === 'userMessage' || type === 'user') ? 'user' : 'assistant';
    const roleLabel = roleClass === 'user' ? '我' : 'Codex';
    const visHtml = visPaths.map(vp => `<div class="crm-vis-box" data-vis-path="${esc(vp)}" data-vis-thread="${esc(threadId)}"><div style="padding:14px;color:#444;font-size:12px">正在加载互动图表…</div></div>`).join('');

    // Inline local image mentions (image blocks inside userMessage content).
    let imgsHtml = '';
    if (Array.isArray(it.content)) {
      for (const part of it.content) {
        if (part && (part.type === 'localImage' || part.type === 'image') && part.path) {
          imgsHtml += `<div class="crm-inline-img-slot" data-img-path="${esc(part.path)}" data-thread="${esc(threadId)}"><div class="crm-sub">正在加载图片…</div></div>`;
        }
      }
    }

    return `<div class="crm-msg ${roleClass}">
      <div class="crm-msg-meta"><span>${roleLabel}</span></div>
      <div>${renderInlineFormatting(esc(text))}</div>
      ${attChips.join('')}
      ${imgsHtml}
      ${visHtml}
    </div>`;
  }

  // Structured activity items (commands, file changes, reasoning, tools).
  let summary = type || 'item';
  let detail = '';
  if (it.command) detail = typeof it.command === 'string' ? it.command : JSON.stringify(it.command, null, 2);
  else if (it.summary) detail = typeof it.summary === 'string' ? it.summary : JSON.stringify(it.summary, null, 2);
  else if (it.text) detail = String(it.text);
  else if (it.changes) detail = JSON.stringify(it.changes, null, 2).slice(0, 1500);
  if (it.status) summary += ' · ' + it.status;
  if (it.exitCode !== undefined && it.exitCode !== null) summary += ' (exit ' + it.exitCode + ')';
  return `<div class="crm-sub" style="margin:4px 0"><details><summary style="cursor:pointer;color:var(--crm-muted)">⚙ ${esc(summary)}</summary>${detail ? `<pre style="white-space:pre-wrap;font-size:11px;background:rgba(127,127,127,.12);padding:6px;border-radius:6px;margin-top:4px">${esc(detail.slice(0, 2000))}</pre>` : ''}</details></div>`;
}

const visTicketUrls = new Map(); // key deviceId:threadId:path -> frame url

async function hydrateVisualizations(scope) {
  if (!scope || !scope.querySelectorAll) return;
  const boxes = scope.querySelectorAll('.crm-vis-box[data-vis-path]');
  for (const box of boxes) {
    if (box.dataset.loaded === '1' || box.dataset.loading === '1') continue;
    box.dataset.loading = '1';
    const path = box.dataset.visPath;
    const threadId = box.dataset.visThread || STATE.ui.currentThreadId;
    const devId = STATE.activeDeviceId;
    const cacheKey = `${devId}:${threadId}:${path}`;
    try {
      let frameUrl = visTicketUrls.get(cacheKey);
      if (!frameUrl) {
        const res = await api(`/api/client/devices/${encodeURIComponent(devId)}/visualization`, {
          method: 'POST', body: { threadId, path },
        });
        if (!res || !res.ok) throw new Error((res && res.error) || '图表读取失败');
        frameUrl = res.url;
        visTicketUrls.set(cacheKey, frameUrl);
      }
      if (!box.isConnected) continue;
      box.innerHTML = '';
      const iframe = document.createElement('iframe');
      iframe.setAttribute('sandbox', 'allow-scripts');
      iframe.setAttribute('referrerpolicy', 'no-referrer');
      iframe.src = frameUrl;
      box.appendChild(iframe);
      box.dataset.loaded = '1';
    } catch (e) {
      box.dataset.loading = '';
      box.innerHTML = `<div class="crm-vis-fallback">互动图表暂不可读取：${esc(e.message || e)}<div class="crm-sub" style="margin-top:4px">路径：${esc(path)}（电脑端文件存在后即可内联渲染，无需开启远程文件管理）</div></div>`;
    }
  }
}

async function hydrateInlineImages(scope) {
  if (!scope || !scope.querySelectorAll) return;
  const slots = scope.querySelectorAll('.crm-inline-img-slot[data-img-path]');
  for (const slot of slots) {
    if (slot.dataset.loaded === '1' || slot.dataset.loading === '1') continue;
    slot.dataset.loading = '1';
    const path = slot.dataset.imgPath;
    const threadId = slot.dataset.thread || STATE.ui.currentThreadId;
    const devId = STATE.activeDeviceId;
    const key = `${devId}:${threadId}:${path}`;
    try {
      let dataUrl = imageCache.get(key);
      if (!dataUrl) {
        const res = await api(`/api/client/devices/${encodeURIComponent(devId)}/images/read`, {
          method: 'POST', body: { threadId, path },
        });
        if (!res || !res.ok || !res.dataUrl) throw new Error((res && res.error) || '图片读取失败');
        dataUrl = res.dataUrl;
        imageCache.set(key, dataUrl);
      }
      if (!slot.isConnected) continue;
      slot.innerHTML = `<img class="crm-inline-img" src="${esc(dataUrl)}" alt="inline image" />`;
      slot.dataset.loaded = '1';
    } catch (e) {
      slot.dataset.loading = '';
      slot.innerHTML = `<div class="crm-sub">图片暂不可预览：${esc(e.message || e)}</div>`;
    }
  }
}

// ---------- File Transfer Assistant ----------

function renderTransfersTab() {
  const devId = STATE.activeDeviceId;
  const items = STATE.transfers.slice().sort((a, b) => (b.createdAt || 0) - (a.createdAt || 0)).slice(0, 60);
  const inboxEntries = (STATE.inbox[devId] || []);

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
      <div class="crm-sub" style="margin-top:6px">本机接收目录：<span class="crm-mono">%LOCALAPPDATA%\CodexRM-Client\received\…</span></div>
      <input type="file" id="crm-assistant-file-input" multiple style="display:none" />
    </div>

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
  if (b.allowed === false) return `<div class="crm-banner warn" style="margin-top:8px">电脑端未开启远程文件管理。仍可在上方输入会话中提及的文件名并通过下方按钮下载，或在会话列表中下载附件。${b.error ? '<br/>' + esc(b.error) : ''}</div>`;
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

function renderQueueTab() {
  const receipts = STATE.receipts.slice(0, 80);
  const rHtml = receipts.map(r => {
    const map = {
      confirmed: ['green', '✓ 已确认'], queued: ['blue', '已排队'], pending: ['amber', '⏳ 待核对'],
      failed: ['red', '失败/未投递'], cancelled: ['', '已取消'], unknown: ['amber', '未确认'],
    };
    const [cls, label] = map[r.status] || ['', r.status];
    return `
      <div class="crm-card">
        <div class="crm-card-title" style="font-size:12px">
          <span>${esc(r.preview || r.kind || '投递消息')}</span>
          <span class="crm-badge ${cls}">${label}</span>
        </div>
        <div class="crm-sub">回执 ID <span class="crm-mono">${esc(String(r.deliveryId || '').slice(0, 18))}…</span> · ${fmtTime(r.updatedAt || r.createdAt)}${r.remoteStatus ? ' · 电脑回执状态: ' + esc(r.remoteStatus) : ''}</div>
        ${r.error ? `<div class="crm-sub" style="color:${r.status === 'pending' ? 'var(--crm-amber)' : 'var(--crm-red)'}">${esc(r.error)}</div>` : ''}
        ${r.status === 'pending' ? `
          <div class="crm-row-tight">
            <button class="crm-btn crm-xs" data-act="refresh-receipt" data-delivery="${esc(r.deliveryId)}">核对回执状态（不重发）</button>
          </div>` : ''}
      </div>
    `;
  }).join('');

  const oItems = STATE.offline.filter(o => o.status !== 'sent' && o.status !== 'cancelled');
  const oHtml = oItems.map(o => `
    <div class="crm-msg offline">
      <div class="crm-msg-meta">
        <span>${esc(o.status)} · 目标 ${esc(o.threadId || o.workspace || '新会话').slice(0, 24)} · ${fmtTime(o.createdAt)}</span>
        ${(o.status === 'queued' || o.status === 'failed') ? `<button class="crm-btn crm-xs crm-danger" data-act="cancel-offline" data-id="${esc(o.id)}">取消</button>` : ''}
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
      <div class="crm-sub" style="margin-bottom:8px">每条消息带有 <span class="crm-mono">codexrmDeliveryId</span> 防重键。显式成功即确认；超时、断连或 -32098 进入「待核对」并轮询 <span class="crm-mono">codexrm/delivery/status</span> 核实。</div>
      <div id="crm-receipt-list">${rHtml || '<div class="crm-empty">暂无投递回执记录。</div>'}</div>
    </div>
  `;
}

// ---------- Settings & Updates ----------

function renderSettingsTab() {
  const p = STATE.prefs;
  const u = STATE.update || {};
  return `
    <div class="crm-card">
      <div class="crm-card-title">外观与主题</div>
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

    <div class="crm-card">
      <div class="crm-card-title">声音与通知</div>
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
    STATE.activeDeviceId = b.activeDeviceId || STATE.activeDeviceId;
    STATE.prefs = Object.assign({}, STATE.prefs, b.prefs || {});
    STATE.receipts = Array.isArray(b.receipts) ? b.receipts : [];
    STATE.offline = Array.isArray(b.offline) ? b.offline : [];
    STATE.transfers = Array.isArray(b.transfers) ? b.transfers : [];
    STATE.inbox = b.inbox || {};
    STATE.presets = Array.isArray(b.promptPresets) ? b.promptPresets : [];
    STATE.update = b.update || STATE.update;
    window.CodexRM.applyPrefs(STATE.prefs);
    initComposeDefaultsFromDevice();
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
      STATE.threadDeleteCapable = STATE.activeDeviceId === deviceId ? !!ov.info.threadDelete : STATE.threadDeleteCapable;
      scheduleSoftRefresh();
    }
  } catch (_) {}
}

function initComposeDefaultsFromDevice() {
  const d = activeDevice();
  if (!d) return;
  if (!STATE.ui.composeModel && d.model) STATE.ui.composeModel = d.model;
  if (!STATE.ui.composeEffort && d.effort) STATE.ui.composeEffort = d.effort;
  if (d.sandbox) STATE.ui.composeSandbox = d.sandbox;
  if (d.approvalPolicy) STATE.ui.composeApproval = d.approvalPolicy;
  if (d.providerId !== undefined && !STATE.ui.composeProvider) STATE.ui.composeProvider = d.providerId || '';
  if (STATE.activeDeviceId) {
    loadPinsForActive();
  }
}

async function loadPinsForActive() {
  const devId = STATE.activeDeviceId;
  if (!devId) return;
  try {
    const r = await rpcCall('codexrm/thread/pins', {}, devId);
    const raw = r && (r.result || r);
    let ids = [];
    if (Array.isArray(raw)) ids = raw.map(x => typeof x === 'string' ? x : (x && (x.threadId || x.id)));
    else if (raw && Array.isArray(raw.threadIds)) ids = raw.threadIds;
    else if (raw && Array.isArray(raw.ids)) ids = raw.ids;
    else if (raw && Array.isArray(raw.pins)) ids = raw.pins.map(x => typeof x === 'string' ? x : (x && x.threadId));
    STATE.ui.threadPins = new Set(ids.filter(Boolean));
  } catch (_) {}
}

async function rpcCall(method, params, deviceId, extra = {}) {
  const devId = deviceId || STATE.activeDeviceId;
  if (!devId) throw new Error('尚未选择远程电脑');
  const res = await api(`/api/client/devices/${encodeURIComponent(devId)}/rpc`, {
    method: 'POST',
    body: { method, params: params || {}, timeoutMs: extra.timeoutMs || 45000, direct: !!extra.direct, avoidDirect: !!extra.avoidDirect },
  });
  if (res && res.ok === false) {
    const err = new Error((res.error && res.error.message) || res.message || 'RPC 失败');
    err.conflict = !!res.conflict || (res.error && (res.error.data || {}).conflict) || /active writer|thread-store conflict|占用/i.test(err.message);
    err.code = (res.error && res.error.code) || res.code;
    throw err;
  }
  const out = res && res.result !== undefined ? res.result : {};
  return out;
}

async function loadThreads(append) {
  if (STATE.ui.threadsLoading) return;
  const devId = STATE.activeDeviceId;
  if (!devId) { notice('warn', '请先配对并选择一台远程电脑。'); scheduleSoftRefresh(); return; }
  STATE.ui.threadsLoading = true;
  if (!append) {
    STATE.ui.threads = [];
    STATE.ui.threadsCursor = null;
  }
  try {
    let data;
    const query = (STATE.ui.threadSearch || '').trim();
    if (query) {
      try {
        const sr = await rpcCall('codexrm/thread/search', { query, limit: 50 }, devId);
        const list = (sr && (sr.data || sr.threads || sr.results)) || [];
        STATE.ui.threads = Array.isArray(list) ? list : [];
        STATE.ui.threadsCached = false;
        STATE.ui.threadsCursor = null;
        STATE.ui.threadsLoading = false;
        scheduleSoftRefresh();
        return;
      } catch (_) {
        // Fall back to listing + local filter below.
      }
    }
    const params = { limit: 30, archived: !!STATE.ui.threadsArchived };
    if (STATE.ui.threadsCwd.trim()) params.cwd = STATE.ui.threadsCwd.trim();
    if (append && STATE.ui.threadsCursor) params.cursor = STATE.ui.threadsCursor;
    const resp = await api(`/api/client/devices/${encodeURIComponent(devId)}/rpc`, {
      method: 'POST', body: { method: 'thread/list', params, timeoutMs: 30000, allowCached: true },
    });
    if (!resp || resp.ok === false) throw new Error((resp && resp.message) || '无法加载会话列表');
    data = resp.result || {};
    STATE.ui.threadsCached = !!resp.cached;
    let list = Array.isArray(data.data) ? data.data : (Array.isArray(data.threads) ? data.threads : []);
    if (query) {
      const lq = query.toLowerCase();
      list = list.filter(t => `${t.name || ''} ${t.title || ''} ${t.preview || ''}`.toLowerCase().includes(lq));
    }
    STATE.ui.threads = append ? STATE.ui.threads.concat(list) : list;
    STATE.ui.threadsCursor = data.nextCursor || null;
  } catch (e) {
    // Try local history cache endpoint when offline.
    try {
      const c = await api(`/api/client/devices/${encodeURIComponent(devId)}/cache/threads`, {
        method: 'POST', body: { limit: 30, archived: !!STATE.ui.threadsArchived, ...(STATE.ui.threadsCwd ? { cwd: STATE.ui.threadsCwd } : {}) },
      });
      if (c && c.found && c.result) {
        STATE.ui.threads = c.result.data || c.result.threads || [];
        STATE.ui.threadsCached = true;
      }
    } catch (_) {}
    notice('warn', '加载会话列表失败：' + (e.message || e));
  }
  STATE.ui.threadsLoading = false;
  loadPinsForActive().then(() => { if (STATE.ui.open && STATE.ui.tab === 'threads') renderPanel(); });
  scheduleSoftRefresh();
}

function extractThreadFromResult(res) {
  if (!res) return null;
  return res.thread || res;
}

async function loadThreadDetail(threadId, isSilent) {
  const devId = STATE.activeDeviceId;
  if (!devId || !threadId) return;
  STATE.ui.threadLoading = !isSilent;
  if (!isSilent) renderPanel();
  try {
    // Prefer non-conflicting read-only snapshot via agent (works even when desktop Codex owns writer).
    let snap = null;
    let readOnly = false;
    try {
      snap = await rpcCall('codexrm/thread/snapshot', { threadId }, devId);
    } catch (e) {
      if (e.conflict) {
        STATE.ui.threadConflict = true;
        STATE.ui.threadReadOnly = true;
      }
    }
    if (!snap) {
      try {
        snap = await rpcCall('thread/read', { threadId, includeTurns: true }, devId);
        readOnly = true;
      } catch (e) {
        if (e.conflict) {
          STATE.ui.threadConflict = true;
          STATE.ui.threadReadOnly = true;
          notice('warn', e.message);
          STATE.ui.threadLoading = false;
          if (STATE.ui.open) renderPanel();
          return;
        }
        throw e;
      }
    }
    const t = extractThreadFromResult(snap) || {};
    STATE.ui.currentThreadTitle = t.name || t.title || (t.preview ? String(t.preview).slice(0, 40) : '') || threadId;
    STATE.ui.currentThreadWorkspace = t.cwd || '';
    STATE.ui.threadTurns = Array.isArray(t.turns) ? t.turns : [];
    STATE.ui.threadReadOnly = readOnly || STATE.ui.threadConflict;
    // Auto-fill last active turnId for steer convenience.
    for (let i = STATE.ui.threadTurns.length - 1; i >= 0; i--) {
      const tu = STATE.ui.threadTurns[i];
      if (tu && tu.status === 'inProgress') { STATE.ui.composeExpectedTurnId = tu.id || ''; break; }
    }
  } catch (e) {
    notice('err', '读取会话失败：' + (e.message || e));
  }
  STATE.ui.threadLoading = false;
  if (STATE.ui.open && STATE.ui.tab === 'threads' && STATE.ui.currentThreadId === threadId) renderPanel();
}

function openThreadInViewer(threadId) {
  STATE.ui.currentThreadId = threadId || '';
  STATE.ui.currentThreadTitle = '';
  STATE.ui.threadTurns = [];
  STATE.ui.threadConflict = false;
  STATE.ui.threadReadOnly = false;
  openPanel('threads', { wide: true });
  if (threadId) loadThreadDetail(threadId, false);
}

async function sendCurrentCompose() {
  if (STATE.ui.composeBusy) return;
  const devId = STATE.activeDeviceId || (activeDevice() && activeDevice().id);
  if (!devId) { toast('无法发送', '请先配对远程电脑', 'warn'); return; }

  const text = STATE.ui.composeText.trim();
  if (!text && !STATE.ui.composeFiles.length) { toast('消息为空', '请输入消息内容或添加附件', 'warn'); return; }

  STATE.ui.composeBusy = true;
  STATE.ui.lastSendInfo = '正在提交…';
  renderPanel();
  try {
    // Persist chosen defaults per device so future sessions remember them.
    api(`/api/client/devices/${encodeURIComponent(devId)}`, {
      method: 'PATCH',
      body: { model: STATE.ui.composeModel, effort: STATE.ui.composeEffort, sandbox: STATE.ui.composeSandbox, approvalPolicy: STATE.ui.composeApproval, providerId: STATE.ui.composeProvider },
    }).catch(() => {});

    const body = {
      threadId: STATE.ui.currentThreadId || STATE.ui.targetThreadId || '',
      cwd: STATE.ui.composeCwd || STATE.ui.threadsCwd || STATE.ui.currentThreadWorkspace || '',
      text,
      attachments: STATE.ui.composeFiles,
      model: STATE.ui.composeModel,
      effort: STATE.ui.composeEffort,
      sandbox: STATE.ui.composeSandbox,
      approvalPolicy: STATE.ui.composeApproval,
      providerId: STATE.ui.composeProvider,
      mode: STATE.ui.composeMode === 'plan' ? 'plan' : 'default',
      steer: STATE.ui.composeSteer,
      expectedTurnId: STATE.ui.composeExpectedTurnId,
      queue: STATE.ui.composeQueue,
      clientMsgId: (crypto.randomUUID ? crypto.randomUUID() : 'm-' + Date.now() + '-' + Math.random().toString(36).slice(2)),
      allowOfflineQueue: STATE.ui.composeAllowOffline,
    };
    const res = await api(`/api/client/devices/${encodeURIComponent(devId)}/send`, { method: 'POST', body });
    STATE.ui.composeBusy = false;
    if (res && res.ok) {
      STATE.ui.composeText = '';
      STATE.ui.composeFiles = [];
      const r = res.receipt || {};
      if (res.offline || r.status === 'queued') {
        STATE.ui.lastSendInfo = '已加入离线待发队列（联网后自动发送，可在「回执与离线队列」取消）';
        toast('已加入离线队列', '消息将在恢复连接后自动发送', 'info', 'queue');
      } else if (r.status === 'pending') {
        STATE.ui.lastSendInfo = '投递结果待确认：已自动开始核对回执，绝不会自动重发以免重复执行。';
        toast('投递待确认', '正在向电脑核对回执，请勿重复提交', 'warn', 'queue');
      } else {
        STATE.ui.lastSendInfo = `已送达确认 · ${r.deliveryId ? '回执 ' + r.deliveryId.slice(0, 8) + '…' : ''}`;
        playSound('start.wav');
      }
      if (res.threadId && !STATE.ui.currentThreadId) {
        STATE.ui.currentThreadId = res.threadId;
      }
      if (STATE.ui.currentThreadId) {
        setTimeout(() => loadThreadDetail(STATE.ui.currentThreadId, true), 900);
      }
      await loadReceiptsAndOffline();
    } else {
      const msg = (res && (res.error || (res.receipt && res.receipt.error))) || '发送失败';
      STATE.ui.lastSendInfo = '发送失败：' + msg;
      if (/占用|active writer|thread-store conflict/i.test(String(msg))) {
        STATE.ui.threadConflict = true;
        STATE.ui.threadReadOnly = true;
      }
      toast('发送未完成', String(msg).slice(0, 160), 'err');
    }
  } catch (e) {
    STATE.ui.composeBusy = false;
    STATE.ui.lastSendInfo = '发送异常：' + (e.message || e);
    toast('发送异常', String(e.message || e), 'err');
  }
  renderPanel();
}

async function loadReceiptsAndOffline() {
  try {
    const [r, o] = await Promise.all([
      api('/api/client/receipts'),
      api('/api/client/offline'),
    ]);
    if (r && Array.isArray(r.receipts)) STATE.receipts = r.receipts;
    if (o && Array.isArray(o.offline)) STATE.offline = o.offline;
    scheduleSoftRefresh();
  } catch (_) {}
}

async function stageFilesFromList(files) {
  STATE.ui.stagingBusy = true;
  try {
    for (const file of files) {
      const data = await window.CodexRM.nativeFetch('/api/client/stage-file', {
        method: 'POST',
        headers: { 'X-File-Name': encodeURIComponent(file.name || 'file.bin'), 'Content-Type': file.type || 'application/octet-stream' },
        body: file,
        credentials: 'same-origin',
      }).then(r => r.json());
      if (data && data.ok && Array.isArray(data.files)) {
        for (const f of data.files) STATE.ui.composeFiles.push(f);
      } else {
        toast('附件暂存失败', (data && data.error) || file.name, 'err');
      }
    }
  } finally {
    STATE.ui.stagingBusy = false;
    renderPanel();
  }
}

async function sendFilesToComputerFlow() {
  const devId = STATE.activeDeviceId;
  if (!devId) { toast('未选择电脑', '请先配对并选择远程电脑', 'warn'); return; }
  // Try native file picker first (gives real local paths without copying to staging).
  let nativePaths = [];
  let nativeTried = false;
  try {
    const res = await nativeAction('dialog:pickFiles', { multiple: true, title: '选择要发送到电脑 Downloads 的文件' });
    nativeTried = true;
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
  // Browser file picker fallback (also when native picker cancelled? Only open fallback if native bridge unavailable).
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
      case 'toggle-wide': STATE.ui.wide = !STATE.ui.wide; renderPanel(); return;
      case 'switch-device': {
        if (id === STATE.activeDeviceId) { toast('已是当前设备', '当前正在与此远程电脑通信', 'info'); return; }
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
        const name = window.prompt('输入此设备的备注名称：', (cur && cur.alias) || '');
        if (name && name.trim()) {
          await api(`/api/client/devices/${encodeURIComponent(id)}`, { method: 'PATCH', body: { alias: name.trim() } });
          await refreshBootstrap();
          renderPanel();
          toast('已重命名设备', name.trim(), 'ok');
        }
        return;
      }
      case 'save-device-settings': {
        const card = panelEl.querySelector(`[data-device-card="${CSS.escape(id)}"]`) || panelEl;
        const get = k => { const inp = card.querySelector(`[data-device-setting="${k}"][data-id="${CSS.escape(id)}"]`) || panelEl.querySelector(`[data-device-setting="${k}"][data-id="${CSS.escape(id)}"]`); return inp ? inp.value : undefined; };
        await api(`/api/client/devices/${encodeURIComponent(id)}`, {
          method: 'PATCH',
          body: { sandbox: get('sandbox'), approvalPolicy: get('approvalPolicy'), model: get('model'), effort: get('effort') },
        });
        await refreshBootstrap();
        toast('已保存默认参数', '此设备的模型、推理强度与沙盒配置已记住', 'ok');
        return;
      }
      case 'remove-device': {
        if (!window.confirm('确定移除并远程撤销该设备的配对授权吗？\n撤销请求会立即通过中继服务器注销其令牌。')) return;
        const r = await api(`/api/client/devices/${encodeURIComponent(id)}?revoke=1`, { method: 'DELETE' });
        await refreshBootstrap();
        if (r && r.ok) {
          toast('已移除设备', '令牌撤销请求已提交中继服务器', 'ok');
          if (STATE.activeDeviceId !== STATE.activeDeviceId) return;
          const newActive = (await api('/api/client/devices')).activeDeviceId;
          if (newActive !== STATE.activeDeviceId) {
            STATE.activeDeviceId = newActive;
            window.location.reload();
            return;
          }
        }
        renderPanel();
        return;
      }
      case 'open-device-threads': {
        if (id !== STATE.activeDeviceId) {
          sessionStorage.setItem('codexrm:openThreadsAfterSwitch', '1');
          await window.CodexRM.switchDevice(id);
          return;
        }
        openPanel('threads');
        loadThreads(false);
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
            STATE.activeDeviceId = r.activeDeviceId || (r.device && r.device.id) || STATE.activeDeviceId;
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
            notice('err', '配对失败：' + ((r && r.error) || '未知错误'));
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
        await api(`/api/client/devices/${encodeURIComponent(devId)}/transport`, { method: 'POST', body: { mode } });
        toast('传输模式已更新', mode === 'relay' ? '已切换为仅中继（直连已断开）' : '已切换为自动直连优先', 'info');
        setTimeout(refreshBootstrap, 500);
        renderPanel();
        return;
      }
      case 'reconnect-direct': {
        await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/transport`, { method: 'POST', body: { mode: 'auto' } });
        await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/transport`, { method: 'POST', body: { mode: 'auto' } });
        toast('已重新触发直连协商', '', 'info');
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
        if (!STATE.activeDeviceId) return;
        toast('正在请求关闭电脑端 Codex', '已发送关闭电脑 Codex 桌面应用请求…', 'info');
        const r = await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/close-desktop`, { method: 'POST', body: {} });
        if (r && r.ok) toast('电脑端 Codex 处理完成', '已返回成功响应，可稍后重试接管会话', 'ok');
        else toast('关闭桌面 Codex 未完成', (r && r.error) || '当前电脑 Agent 不支持或未响应', 'warn');
        return;
      }
      case 'load-threads': loadThreads(false); return;
      case 'load-more-threads': loadThreads(true); return;
      case 'new-thread-compose': {
        STATE.ui.currentThreadId = '';
        STATE.ui.currentThreadTitle = '';
        STATE.ui.threadTurns = [];
        STATE.ui.targetThreadId = '';
        openPanel('threads');
        return;
      }
      case 'back-to-threads': {
        STATE.ui.currentThreadId = '';
        renderPanel();
        loadThreads(false);
        return;
      }
      case 'refresh-workspaces': {
        if (!STATE.activeDeviceId) return;
        const r = await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/workspaces`);
        const raw = r && r.result ? r.result : r;
        const list = (raw && (raw.workspaces || raw.data)) || [];
        toast('远程工作区 (' + list.length + ')', list.map(w => (w.path || w)).slice(0, 4).join('\n') || '未登记工作区', 'info');
        return;
      }
      case 'thread-pin': {
        const pinned = el.dataset.pinned === '1';
        await rpcCall('codexrm/thread/pin', { threadId: id, pinned: !pinned });
        if (pinned) STATE.ui.threadPins.delete(id); else STATE.ui.threadPins.add(id);
        scheduleSoftRefresh();
        return;
      }
      case 'thread-rename': {
        const cur = STATE.ui.threads.find(t => (t.id || t.threadId) === id);
        const name = window.prompt('新的会话名称：', (cur && (cur.name || cur.title)) || '');
        if (name && name.trim()) {
          await rpcCall('thread/name/set', { threadId: id, name: name.trim() });
          loadThreads(false);
        }
        return;
      }
      case 'thread-archive': {
        const archived = el.dataset.archived === '1';
        await rpcCall(archived ? 'thread/unarchive' : 'thread/archive', { threadId: id });
        loadThreads(false);
        return;
      }
      case 'thread-delete': {
        if (!window.confirm('永久删除该会话及其历史？此操作不可撤销。')) return;
        try {
          await rpcCall('thread/delete', { threadId: id }, null, { timeoutMs: 60000 });
          if (STATE.ui.currentThreadId === id) STATE.ui.currentThreadId = '';
          toast('已删除会话', '', 'ok');
          loadThreads(false);
        } catch (e) {
          toast('无法删除会话', String(e.message || e), 'err');
        }
        return;
      }
      case 'thread-fork': {
        try {
          const r = await rpcCall('thread/fork', { threadId: id }, null, { timeoutMs: 60000 });
          const nt = extractThreadFromResult(r);
          if (nt && nt.id) openThreadInViewer(nt.id);
          else toast('Fork 已返回', '可在会话列表查看新分支', 'ok');
        } catch (e) { toast('Fork 失败', String(e.message || e), 'err'); }
        return;
      }
      case 'apply-preset': {
        const p = (STATE.presets || []).find(x => x.id === id) || {
          'code-review': { action: 'draft', prompt: '请审查当前未提交的改动，按严重程度列出问题、证据和修复建议；暂不修改文件。' },
          goal: { action: 'draft', prompt: '请围绕以下目标持续推进，完成后验证结果并说明剩余风险。目标是：' },
          plan: { action: 'plan-mode' },
          'new-session': { action: 'new-session' },
        }[id];
        if (!p) return;
        if (p.action === 'new-session') {
          STATE.ui.currentThreadId = '';
          STATE.ui.currentThreadTitle = '';
          STATE.ui.threadTurns = [];
          STATE.ui.targetThreadId = '';
          openPanel('threads');
          return;
        }
        if (p.action === 'plan-mode') {
          STATE.ui.composeMode = STATE.ui.composeMode === 'plan' ? 'default' : 'plan';
          renderPanel();
          return;
        }
        STATE.ui.composeText = (STATE.ui.composeText ? STATE.ui.composeText + '\n' : '') + (p.prompt || '');
        openPanel('threads');
        setTimeout(() => { const ta = panelEl.querySelector('#crm-compose-text'); if (ta) { ta.focus(); ta.setSelectionRange(ta.value.length, ta.value.length); } }, 50);
        return;
      }
      case 'open-model-selector': {
        await loadModelsIfNeeded(true);
        const det = panelEl.querySelector('details');
        if (det) det.open = true;
        renderPanel();
        const det2 = panelEl.querySelector('details');
        if (det2) det2.open = true;
        return;
      }
      case 'choose-model': {
        STATE.ui.composeModel = el.dataset.model || '';
        if (el.dataset.effort) STATE.ui.composeEffort = el.dataset.effort;
        STATE.ui.modelQuery = '';
        renderPanel();
        return;
      }
      case 'toggle-plan-mode': {
        STATE.ui.composeMode = STATE.ui.composeMode === 'plan' ? 'default' : 'plan';
        renderPanel();
        return;
      }
      case 'pick-compose-files': {
        const inp = panelEl.querySelector('#crm-compose-file-input');
        if (inp) inp.click();
        return;
      }
      case 'remove-compose-file': {
        const idx = Number(el.dataset.idx);
        if (idx >= 0 && idx < STATE.ui.composeFiles.length) STATE.ui.composeFiles.splice(idx, 1);
        renderPanel();
        return;
      }
      case 'send-message': sendCurrentCompose(); return;
      case 'insert-into-native-composer': {
        const okInsert = insertIntoCodexComposer(STATE.ui.composeText);
        toast(okInsert ? '已填入 Codex 输入框' : '未找到原生输入框', okInsert ? '已在 Codex 原生输入框中填入文本，请确认后发送' : '可直接使用面板「发送消息」按钮发送', okInsert ? 'ok' : 'warn');
        if (okInsert) closePanel();
        return;
      }
      case 'reload-readonly': if (STATE.ui.currentThreadId) loadThreadDetail(STATE.ui.currentThreadId, false); return;
      case 'reload-thread': if (STATE.ui.currentThreadId) loadThreadDetail(STATE.ui.currentThreadId, false); return;
      case 'dismiss-conflict': STATE.ui.threadConflict = false; renderPanel(); return;
      case 'download-mentioned-file': {
        const p = el.dataset.path || '';
        const threadId = el.dataset.thread || STATE.ui.currentThreadId;
        const r = await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/files/download`, {
          method: 'POST', body: { path: p, threadId, mentioned: true },
        });
        if (r && r.ok) toast('已开始下载文件', (r.transfer && r.transfer.name) || p, 'ok', 'transfers');
        else toast('下载未完成', (r && r.error) || '需 P2P/LAN 直连链路', 'warn');
        return;
      }
      case 'send-file-to-computer': sendFilesToComputerFlow(); return;
      case 'sync-inbox': {
        if (!STATE.activeDeviceId) return;
        const r = await api('/api/client/transfers/sync', { method: 'POST', body: { deviceId: STATE.activeDeviceId, manual: true } });
        if (r && r.ok) toast('已同步电脑收件箱', '文件列表已更新，满足直连条件时自动下载', 'ok');
        else toast('同步收件箱未完成', (r && r.error) || '稍后重试', 'warn');
        scheduleSoftRefresh();
        return;
      }
      case 'load-browse-workspaces': {
        if (!STATE.activeDeviceId) return;
        const r = await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/workspaces`);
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
        if (!STATE.activeDeviceId) return;
        const wsEl = panelEl.querySelector('#crm-browse-ws');
        const pEl = panelEl.querySelector('#crm-browse-path');
        if (wsEl) STATE.ui.browseWorkspace = wsEl.value.trim();
        if (pEl) STATE.ui.browsePath = pEl.value.trim();
        const r = await api(`/api/client/devices/${encodeURIComponent(STATE.activeDeviceId)}/files/list`, {
          method: 'POST',
          body: { path: STATE.ui.browsePath || '.', workspace: STATE.ui.browseWorkspace || '' },
        });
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
        await api(`/api/client/transfers/${encodeURIComponent(id)}/cancel`, { method: 'POST', body: {} });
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
        await api(`/api/client/offline/${encodeURIComponent(id)}`, { method: 'DELETE' });
        await loadReceiptsAndOffline();
        if (STATE.ui.open && STATE.ui.tab === 'threads') renderPanel();
        return;
      }
      case 'flush-offline': {
        await api('/api/client/offline/flush', { method: 'POST', body: { deviceId: STATE.activeDeviceId } });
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
        if (STATE.ui.open && STATE.ui.tab === 'threads') renderPanel();
        const rec = r && r.receipt;
        toast('回执核对完成', rec ? `当前状态：${rec.status}（仅查询状态，未重发内容）` : '', rec && rec.status === 'confirmed' ? 'ok' : 'info');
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
          threadId: STATE.ui.currentThreadId || '',
          deviceId: STATE.activeDeviceId || '',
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
        await api('/api/client/update/download', { method: 'POST', body: {} });
        toast('已开始下载更新', '下载完成后会校验 SHA256，可随时查看进度', 'info');
        setTimeout(async () => { STATE.update = await api('/api/client/update'); renderPanel(); }, 800);
        renderPanel();
        return;
      }
      case 'update-apply': {
        const r = await api('/api/client/update/apply', { method: 'POST', body: {} });
        if (r && r.ok) {
          toast('更新程序已启动', r.mode === 'installer' ? '安装程序已打开，请按向导完成安装' : `更新包路径：${r.localPath || ''}`, 'ok');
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
    if (STATE.ui.tab === 'threads' && nextTab !== 'threads') {
      // keep currentThreadId so returning resumes quickly
    }
    openPanel(nextTab);
    return;
  }
  const openThread = e.target.closest('[data-thread-open]');
  if (openThread && !e.target.closest('button')) {
    openThreadInViewer(openThread.dataset.threadOpen);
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
    case 'threadsArchived':
      STATE.ui.threadsArchived = !!t.checked;
      loadThreads(false);
      break;
    case 'composeSteer': STATE.ui.composeSteer = !!t.checked; break;
    case 'composeQueue': STATE.ui.composeQueue = !!t.checked; break;
    case 'composeAllowOffline': STATE.ui.composeAllowOffline = !!t.checked; break;
    case 'composeModel': STATE.ui.composeModel = t.value; renderPanel(); break;
    case 'composeEffort': STATE.ui.composeEffort = t.value; break;
    case 'composeSandbox': STATE.ui.composeSandbox = t.value; break;
    case 'composeApproval': STATE.ui.composeApproval = t.value; break;
    case 'composeProvider': STATE.ui.composeProvider = t.value; break;
    case 'autoReceiveFiles':
      STATE.prefs.autoReceiveFiles = !!t.checked;
      savePrefs({ autoReceiveFiles: STATE.prefs.autoReceiveFiles });
      break;
    case 'prefTheme':
      STATE.prefs.theme = t.value;
      window.CodexRM.setTheme(t.value);
      if (root) root.classList.toggle('crm-light', themeIsLight());
      if (themeIsLight()) root.classList.add('crm-light'); else root.classList.remove('crm-light');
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
  if (t.id === 'crm-compose-file-input' && t.files && t.files.length) {
    stageFilesFromList(Array.from(t.files));
  }
  if (t.id === 'crm-assistant-file-input' && t.files && t.files.length) {
    uploadAssistantBrowserFiles(Array.from(t.files));
  }
  if (t.id === 'crm-wallpaper-input' && t.files && t.files[0]) {
    uploadWallpaperFile(t.files[0]);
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
    case 'pairInput': STATE.ui.pairInput = t.value; break;
    case 'pairServer': STATE.ui.pairServer = t.value; break;
    case 'pairAlias': STATE.ui.pairAlias = t.value; break;
    case 'threadsCwd': STATE.ui.threadsCwd = t.value; break;
    case 'threadSearch': STATE.ui.threadSearch = t.value; break;
    case 'composeText': STATE.ui.composeText = t.value; break;
    case 'composeCwd': STATE.ui.composeCwd = t.value; break;
    case 'currentThreadTarget': STATE.ui.targetThreadId = t.value; break;
    case 'composeExpectedTurnId': STATE.ui.composeExpectedTurnId = t.value; break;
    case 'modelQuery': {
      STATE.ui.modelQuery = t.value;
      const box = panelEl.querySelector('#crm-model-filtered-list');
      if (box) box.innerHTML = `<div class="crm-row-tight">${filteredModelButtonsHtml()}</div>`;
      break;
    }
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
      headers: { 'X-File-Name': encodeURIComponent(f.name || 'file.bin'), 'Content-Type': f.type || 'application/octet-stream' },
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
    headers: { 'Content-Type': file.type || 'application/octet-stream' },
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

async function decodeQrFromImageFile(file) {
  if (typeof window.BarcodeDetector !== 'function') {
    toast('当前运行时无条码解码器', '可手动粘贴二维码下方的配对码文本', 'warn');
    return;
  }
  try {
    const detector = new window.BarcodeDetector({ formats: ['qr_code'] });
    const bitmap = await createImageBitmap(file);
    const codes = await detector.detect(bitmap);
    bitmap.close();
    if (codes && codes.length && codes[0].rawValue) {
      STATE.ui.pairInput = String(codes[0].rawValue).trim();
      STATE.ui.pairPreview = null;
      toast('已识别二维码', '配对码已填入输入框，点击「配对并连接」', 'ok');
      renderPanel();
    } else {
      toast('未识别到二维码', '请换一张更清晰的二维码图片', 'warn');
    }
  } catch (e) {
    toast('二维码识别失败', String(e.message || e), 'err');
  }
}

function insertIntoCodexComposer(text) {
  if (!text || !text.trim()) return false;
  const candidates = Array.from(document.querySelectorAll('textarea, [contenteditable="true"]'))
    .filter(el => {
      if (root && root.contains(el)) return false;
      const r = el.getBoundingClientRect();
      return r.width > 100 && r.height > 20 && r.bottom > window.innerHeight * 0.4;
    });
  const el = candidates[candidates.length - 1];
  if (!el) return false;
  el.focus();
  try {
    if (el.tagName === 'TEXTAREA') {
      const setter = Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, 'value').set;
      setter.call(el, (el.value ? el.value + '\n' : '') + text);
      el.dispatchEvent(new Event('input', { bubbles: true }));
    } else {
      document.execCommand('insertText', false, text);
    }
    return true;
  } catch (_) { return false; }
}

// ---------- Toasts & Tray ----------

function renderToasts() {
  if (!toastStackEl) return;
  toastStackEl.innerHTML = STATE.ui.toasts.map(t => `
    <div class="crm-toast ${t.kind === 'err' ? 'err' : t.kind === 'warn' ? 'warn' : t.kind === 'ok' ? 'ok' : ''}" data-toast-id="${esc(t.id)}">
      <div class="crm-toast-title">${esc(t.title)}</div>
      ${t.body ? `<div class="crm-toast-body">${esc(t.body)}</div>` : ''}
    </div>
  `).join('');
  // Also apply wallpaper & light class consistency on root.
  if (root) root.classList.toggle('crm-light', themeIsLight());
}

function onToastClick(e) {
  const card = e.target.closest('[data-toast-id]');
  if (!card) return;
  const t = STATE.ui.toasts.find(x => x.id === card.dataset.toastId);
  STATE.ui.toasts = STATE.ui.toasts.filter(x => x.id !== card.dataset.toastId);
  renderToasts();
  if (t && t.target === 'transfers') openPanel('transfers');
  else if (t && t.target === 'queue') openPanel('queue');
  else if (t && t.threadId) {
    if (t.deviceId && t.deviceId !== STATE.activeDeviceId) {
      openThreadForDeviceLater(t.deviceId, t.threadId);
    } else {
      openThreadInViewer(t.threadId);
    }
  }
}

async function openThreadForDeviceLater(deviceId, threadId) {
  try { sessionStorage.setItem('codexrm:pendingOpenThread', JSON.stringify({ deviceId, threadId })); } catch (_) {}
  await window.CodexRM.switchDevice(deviceId);
}

function handleTrayAction(p) {
  if (!p) return;
  if (p.action === 'new-thread') {
    STATE.ui.currentThreadId = '';
    STATE.ui.targetThreadId = '';
    openPanel('threads');
    return;
  }
  if (p.action === 'transfers') { openPanel('transfers'); return; }
  if (p.action === 'settings') { openPanel('settings'); return; }
  if (p.action === 'pair' || p.input) {
    if (p.input) { STATE.ui.pairInput = String(p.input); openPanel('devices'); renderPanel(); }
    return;
  }
  if (p.threadId) {
    const devId = p.deviceId || STATE.activeDeviceId;
    if (devId && devId !== STATE.activeDeviceId) openThreadForDeviceLater(devId, p.threadId);
    else openThreadInViewer(p.threadId);
    return;
  }
  if (!STATE.ui.open) openPanel(STATE.ui.tab || 'devices');
}

function installHostAndBridgeListeners() {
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
        if (p && p.deviceId) STATE.activeDeviceId = p.deviceId;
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
      case 'receipt': {
        if (p && p.deliveryId) {
          const idx = STATE.receipts.findIndex(r => r.deliveryId === p.deliveryId);
          if (idx >= 0) STATE.receipts[idx] = p;
          else STATE.receipts.unshift(p);
          scheduleSoftRefresh();
        }
        break;
      }
      case 'offline.queue': {
        if (Array.isArray(p)) {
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
      case 'thread.conflict': {
        if (!p || !p.deviceId || p.deviceId === STATE.activeDeviceId) {
          STATE.ui.threadConflict = true;
          STATE.ui.threadReadOnly = true;
          if (p && p.threadId) {
            if (!STATE.ui.currentThreadId || STATE.ui.currentThreadId === p.threadId) {
              STATE.ui.currentThreadId = p.threadId;
              openThreadInViewer(p.threadId);
            }
          }
          scheduleSoftRefresh();
        }
        break;
      }
      case 'toast': {
        if (p && typeof p === 'object') {
          toast(p.title || 'CodexRM 通知', p.body || '', p.kind === 'approval' ? 'warn' : 'info', p.target, { threadId: p.threadId, deviceId: p.deviceId });
          if (STATE.prefs.notificationsEnabled) {
            nativeAction('app:notify', {
              title: String(p.title || 'CodexRM').slice(0, 120),
              body: String(p.body || '').slice(0, 240),
              threadId: p.threadId || '',
              deviceId: p.deviceId || STATE.activeDeviceId || '',
            });
          }
          if (STATE.prefs.soundEnabled) {
            if (p.kind === 'turn' || p.kind === 'file') playSound(/失败|中断/.test(p.title || '') ? 'fail.wav' : 'done.wav');
            else if (p.kind === 'approval') playSound('codex-notification.wav');
          }
        }
        break;
      }
      case 'agent.message': {
        if (p && p.deviceId === STATE.activeDeviceId && p.method === 'item/completed' && STATE.ui.open && STATE.ui.tab === 'threads' && STATE.ui.currentThreadId) {
          scheduleThreadPoll();
        } else if (p && p.deviceId === STATE.activeDeviceId && (p.method === 'turn/completed' || p.method === 'thread/name/updated' || p.method === 'turn/started') && STATE.ui.currentThreadId) {
          scheduleThreadPoll();
        }
        break;
      }
    }
  });

  window.addEventListener('codexrm:conflict', e => {
    const d = e.detail || {};
    if (!d.deviceId || d.deviceId === STATE.activeDeviceId) {
      STATE.ui.threadConflict = true;
      STATE.ui.threadReadOnly = true;
      if (d.threadId && !STATE.ui.currentThreadId) {
        STATE.ui.currentThreadId = d.threadId;
        openPanel('threads', { wide: true });
        loadThreadDetail(d.threadId, false);
      } else if (STATE.ui.open) renderPanel();
    }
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

let threadPollTimer = null;
function scheduleThreadPoll() {
  if (threadPollTimer) return;
  threadPollTimer = setTimeout(() => {
    threadPollTimer = null;
    if (STATE.ui.currentThreadId && STATE.ui.open && STATE.ui.tab === 'threads') {
      loadThreadDetail(STATE.ui.currentThreadId, true);
    }
  }, 900);
}

function restorePendingNavigation() {
  try {
    const raw = sessionStorage.getItem('codexrm:pendingOpenThread');
    if (raw) {
      sessionStorage.removeItem('codexrm:pendingOpenThread');
      const obj = JSON.parse(raw);
      if (obj && obj.threadId && (!obj.deviceId || obj.deviceId === STATE.activeDeviceId)) {
        openThreadInViewer(obj.threadId);
        return true;
      }
    }
    if (sessionStorage.getItem('codexrm:openThreadsAfterSwitch')) {
      sessionStorage.removeItem('codexrm:openThreadsAfterSwitch');
      openPanel('threads');
      loadThreads(false);
      return true;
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
      if (smokePanel) {
        openPanel(smokePanel, { wide: smokePanel === 'threads' });
        if (smokePanel === 'threads') {
          await loadThreads(false).catch(() => {});
          if (smokeThread) {
            STATE.ui.currentThreadId = smokeThread;
            await loadThreadDetail(smokeThread, false).catch(() => {});
          }
        }
        await new Promise(r => setTimeout(r, 900));
      }

      const stateSnap = window.CodexRM.startSmokeScreenshotState();
      const loaderStillCovering = document.body && document.body.hasAttribute('data-desktop-starting');
      const ok = !!(hasChildren && window.CodexRM && window.CodexRM.getState().authenticated);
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
    loadCapabilities(STATE.activeDeviceId);
    if (!restorePendingNavigation()) {
      // Surface pairing panel on first run with zero devices so user can pair immediately.
      if (!STATE.devices.length) openPanel('devices');
    }
    installSmokeReporter();
  });
}

if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', boot, { once: true });
else boot();
