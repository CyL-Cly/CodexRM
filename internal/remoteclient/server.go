package remoteclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/release"
)

// DefaultClientRoot returns the default %LOCALAPPDATA%\CodexRM-Client root directory.
func DefaultClientRoot() string {
	if env := strings.TrimSpace(os.Getenv("CODEXRM_CLIENT_DATA_DIR")); env != "" {
		return env
	}
	if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
		return filepath.Join(local, "CodexRM-Client")
	}
	cfg, err := os.UserConfigDir()
	if err == nil {
		return filepath.Join(cfg, "CodexRM-Client")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codexrm-client")
}

// ResolveClientPaths resolves stateDir and dataDir using options, environment, then defaults.
func ResolveClientPaths(opts Options) (stateDir, dataDir string) {
	dataDir = strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = strings.TrimSpace(os.Getenv("CODEXRM_CLIENT_DATA_DIR"))
	}
	if dataDir == "" {
		dataDir = DefaultClientRoot()
	}
	stateDir = strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		stateDir = strings.TrimSpace(os.Getenv("CODEXRM_CLIENT_STATE_DIR"))
	}
	if stateDir == "" {
		stateDir = filepath.Join(dataDir, ".state")
	}
	dataDir, _ = filepath.Abs(dataDir)
	stateDir, _ = filepath.Abs(stateDir)
	return stateDir, dataDir
}

type Server struct {
	ctx    context.Context
	cancel context.CancelFunc

	opts      Options
	store     *store
	hub       *hub
	transfers *transferManager

	clientName string
	stateDir   string
	dataDir    string
	webDir     string
	token      string

	guard guardConfig

	mu        sync.Mutex
	sessions  map[string]*deviceSession
	activeID  string
	started   bool
	closed    bool
	httpSrv   *http.Server
	ln        net.Listener
	url       string
	closeOnce sync.Once

	revMu            sync.Mutex
	revocationFailed bool
	revWake          chan struct{}

	upd *updateManager

	toastMu   sync.Mutex
	toastSeen map[string]int64

	cacheMu sync.Mutex

	visMu      sync.Mutex
	visTickets map[string]visTicket
}

// New constructs a pure remote client backend without spawning any local Codex or agent process.
func New(parent context.Context, opts Options) (*Server, error) {
	stateDir, dataDir := ResolveClientPaths(opts)
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, err
	}
	st, err := openStore(stateDir)
	if err != nil {
		return nil, fmt.Errorf("打开客户端状态失败: %w", err)
	}
	if opts.ClientName == "" {
		opts.ClientName = "CodexRM Windows"
	}
	if opts.VersionName == "" {
		opts.VersionName = release.VersionName
	}
	if opts.VersionCode == 0 {
		opts.VersionCode = release.VersionCode
	}
	rawTok := make([]byte, 32)
	if _, err := rand.Read(rawTok); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(rawTok)

	webDir := opts.WebDir
	if webDir == "" {
		webDir = strings.TrimSpace(os.Getenv("CODEXRM_CLIENT_WEB_DIR"))
	}
	webDir = resolveWebDir(webDir)

	ctx, cancel := context.WithCancel(parent)
	s := &Server{
		ctx:        ctx,
		cancel:     cancel,
		opts:       opts,
		store:      st,
		hub:        newHub(),
		clientName: opts.ClientName,
		stateDir:   stateDir,
		dataDir:    dataDir,
		webDir:     webDir,
		token:      token,
		sessions:   map[string]*deviceSession{},
		toastSeen:  map[string]int64{},
		visTickets: map[string]visTicket{},
		revWake:    make(chan struct{}, 4),
	}
	s.transfers = newTransferManager(s)
	s.upd = newUpdateManager(s, opts)
	prefs := st.preferences()
	if prefs.LastDeviceID != "" {
		s.activeID = prefs.LastDeviceID
	}
	return s, nil
}

// Start binds the loopback HTTP server, starts device sessions, and returns the base URL.
func (s *Server) Start() (string, error) {
	s.mu.Lock()
	if s.started {
		u := s.url
		s.mu.Unlock()
		return u, nil
	}
	if s.closed {
		s.mu.Unlock()
		return "", errors.New("客户端服务已关闭")
	}
	s.started = true
	s.mu.Unlock()

	port, err := s.preferredPort()
	if err != nil {
		return "", err
	}
	var ln net.Listener
	if s.opts.EphemeralPort {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	} else if port > 0 {
		// Prefer stable loopback port for localStorage persistence; fall back to nearby ports on conflict.
		for p := port; p < port+20 && ln == nil; p++ {
			ln, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
			if err == nil {
				port = p
			}
		}
		if ln == nil {
			ln, err = net.Listen("tcp", "127.0.0.1:0")
		}
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		s.cancel()
		return "", err
	}
	_, actualPortStr, _ := net.SplitHostPort(ln.Addr().String())
	if actualPort, perr := strconv.Atoi(actualPortStr); perr == nil && actualPort > 0 && !s.opts.EphemeralPort {
		_ = os.WriteFile(filepath.Join(s.stateDir, "client-port.txt"), []byte(strconv.Itoa(actualPort)), 0600)
	}

	s.guard = guardConfig{host: ln.Addr().String(), token: s.token}
	s.mu.Lock()
	s.ln = ln
	s.url = "http://" + ln.Addr().String() + "/"
	s.httpSrv = &http.Server{
		Handler:           s.guardMiddleware(s.routes()),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	srv := s.httpSrv
	s.mu.Unlock()

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && s.ctx.Err() == nil {
			s.setServerErr(err)
		}
	}()

	go s.revocationLoop(s.ctx)
	for _, dev := range s.store.listDevices() {
		if _, err := s.ensureSession(dev.ID); err != nil {
			continue
		}
	}
	return s.URL(), nil
}

func (s *Server) setServerErr(err error) {
	// Surface fatal loopback HTTP errors via toast log; server cannot keep running without listener.
	s.hub.broadcast("server.error", map[string]string{"message": err.Error()})
}

func (s *Server) preferredPort() (int, error) {
	if s.opts.Port > 0 {
		return s.opts.Port, nil
	}
	if env := strings.TrimSpace(os.Getenv("CODEXRM_CLIENT_PORT")); env != "" {
		if p, err := strconv.Atoi(env); err == nil && p > 0 && p < 65536 {
			return p, nil
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.stateDir, "client-port.txt")); err == nil {
		if p, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && p > 0 && p < 65536 {
			return p, nil
		}
	}
	return 19876, nil
}

// Run runs the remote client backend, printing the winhost ready handshake on stdout.
func Run(ctx context.Context, opts Options) error {
	s, err := New(ctx, opts)
	if err != nil {
		return err
	}
	baseURL, err := s.Start()
	if err != nil {
		_ = s.Close(context.Background())
		return err
	}
	if opts.Stdout != nil {
		line, _ := jsonMarshalNoEscape(readyHandshake{
			Type:        "ready",
			URL:         baseURL,
			Token:       s.token,
			VersionName: opts.VersionName,
			VersionCode: opts.VersionCode,
		})
		_, _ = opts.Stdout.Write(append(line, '\n'))
	}
	<-ctx.Done()
	cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.Close(cctx)
	return nil
}

func (s *Server) URL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.url
}

func (s *Server) Token() string { return s.token }

func (s *Server) StateDir() string { return s.stateDir }
func (s *Server) DataDir() string  { return s.dataDir }

func (s *Server) Close(ctx context.Context) error {
	var err error
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		srv := s.httpSrv
		s.mu.Unlock()
		s.cancel()
		s.hub.closeAll()
		s.mu.Lock()
		all := make([]*deviceSession, 0, len(s.sessions))
		for id, d := range s.sessions {
			all = append(all, d)
			delete(s.sessions, id)
		}
		s.mu.Unlock()
		for _, d := range all {
			d.stop()
		}
		if srv != nil {
			if e := srv.Shutdown(ctx); e != nil && !errors.Is(e, context.DeadlineExceeded) {
				_ = srv.Close()
				err = e
			}
		}
	})
	return err
}

func (s *Server) activeDeviceID() string {
	s.mu.Lock()
	id := s.activeID
	s.mu.Unlock()
	if id != "" {
		if _, ok := s.store.getDevice(id); ok {
			return id
		}
	}
	devs := s.store.listDevices()
	if len(devs) > 0 {
		return devs[0].ID
	}
	return ""
}

func (s *Server) setActiveDevice(id string) error {
	if _, ok := s.store.getDevice(id); !ok {
		return errors.New("设备不存在")
	}
	s.mu.Lock()
	s.activeID = id
	s.mu.Unlock()
	p := s.store.preferences()
	p.LastDeviceID = id
	s.store.putPreferences(p)
	s.hub.broadcast("devices.active", map[string]any{"deviceId": id})
	return nil
}

func (s *Server) getSession(deviceID string) (*deviceSession, bool) {
	if deviceID == "" {
		deviceID = s.activeDeviceID()
	}
	if deviceID == "" {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.sessions[deviceID]
	if !ok || d == nil {
		return nil, false
	}
	d.mu.RLock()
	closed := d.closed
	d.mu.RUnlock()
	return d, !closed
}

func (s *Server) ensureSession(deviceID string) (*deviceSession, error) {
	if deviceID == "" {
		deviceID = s.activeDeviceID()
	}
	if deviceID == "" {
		return nil, errors.New("尚未选择远程电脑，请先配对设备")
	}
	if _, ok := s.store.getDevice(deviceID); !ok {
		return nil, errors.New("设备不存在或已移除")
	}
	s.mu.Lock()
	d := s.sessions[deviceID]
	if d != nil {
		d.mu.RLock()
		closed := d.closed
		d.mu.RUnlock()
		if closed {
			delete(s.sessions, deviceID)
			d = nil
		}
	}
	if d == nil {
		d = newDeviceSession(s, deviceID)
		s.sessions[deviceID] = d
		d.start()
	}
	s.mu.Unlock()
	return d, nil
}

func (s *Server) disconnectSession(deviceID string) {
	s.mu.Lock()
	d := s.sessions[deviceID]
	delete(s.sessions, deviceID)
	s.mu.Unlock()
	if d != nil {
		d.stop()
	}
	s.hub.broadcast("device.status", TransportState{DeviceID: deviceID, Transport: TransportOffline, UpdatedAt: nowMS()})
}

func (s *Server) deviceSummaries() []map[string]any {
	devs := s.store.listDevices()
	out := make([]map[string]any, 0, len(devs))
	active := s.activeDeviceID()
	for _, d := range devs {
		var st TransportState
		if sess, ok := s.getSession(d.ID); ok {
			st = sess.currentState()
		} else {
			st = TransportState{DeviceID: d.ID, Transport: TransportOffline, Mode: "auto", UpdatedAt: nowMS()}
		}
		sec, _ := s.store.getSecrets(d.ID)
		out = append(out, map[string]any{
			"device":    d,
			"status":    st,
			"active":    d.ID == active,
			"hasSecret": sec.Token != "",
		})
	}
	return out
}

// PairDevice claims an invitation, performs Noise NNpsk0 pairing if rm2 secure, persists
// credentials DPAPI-protected, revokes replaced prior credentials, and connects the session.
func (s *Server) PairDevice(ctx context.Context, rawInput, serverOverride, alias string) (PairedDevice, TransportState, error) {
	if strings.TrimSpace(rawInput) == "" {
		return PairedDevice{}, TransportState{}, errors.New("请输入配对码或粘贴配对链接")
	}
	data, err := ParsePairingInput(rawInput, serverOverride)
	if err != nil {
		return PairedDevice{}, TransportState{}, err
	}
	if strings.TrimSpace(serverOverride) != "" {
		if u := strings.TrimSpace(serverOverride); u != "" && (strings.HasPrefix(rawInput, "rm2.") || !strings.Contains(rawInput, "://")) {
			srv, nerr := normalizeServerURL(u)
			if nerr != nil {
				return PairedDevice{}, TransportState{}, nerr
			}
			data.Server = srv
			data.RequiresCleartext = strings.HasPrefix(strings.ToLower(srv), "http://")
		}
	}
	if data.RequiresCleartext {
		// Cleartext warning is returned to UI via PairPreview; explicit caller opt-in continues.
	}
	out, err := claimPairing(ctx, data, s.clientName)
	if err != nil {
		return PairedDevice{}, TransportState{}, err
	}

	agentID := out.Claim.Agent.AgentID
	agentName := out.Claim.Agent.ServerName
	type replaceTarget struct {
		id  string
		srv string
		tok string
	}
	var toReplace []replaceTarget
	for _, existing := range s.store.listDevices() {
		sameClient := existing.Server == out.Server && existing.ClientID == out.Claim.ClientID
		sameAgent := agentID != "" && existing.AgentID == agentID && existing.Server == out.Server
		if sameClient || sameAgent {
			if alias == "" && sameAgent && existing.Alias != "" {
				alias = existing.Alias
			}
			sec, _ := s.store.getSecrets(existing.ID)
			toReplace = append(toReplace, replaceTarget{id: existing.ID, srv: existing.Server, tok: sec.Token})
		}
	}
	if alias == "" {
		alias = agentName
	}
	if alias == "" {
		alias = "远程电脑"
	}
	now := nowMS()
	p := PairedDevice{
		ID:             newLocalID(),
		Server:         out.Server,
		AgentID:        agentID,
		AgentName:      agentName,
		EnvironmentID:  out.Claim.EnvironmentID,
		OS:             out.Claim.Agent.OS,
		Arch:           out.Claim.Agent.Arch,
		ClientID:       out.Claim.ClientID,
		Secure:         out.Secure,
		Alias:          alias,
		Sandbox:        "workspace-write",
		ApprovalPolicy: "on-request",
		CreatedAt:      now,
	}
	sec := deviceSecrets{Token: out.Claim.Token, Key: out.DeviceKey}
	if err := s.store.saveDevice(p, &sec); err != nil {
		revokeTokenBestEffort(out.Server, out.Claim.Token)
		return PairedDevice{}, TransportState{}, fmt.Errorf("保存配对凭据失败: %w", err)
	}
	for _, target := range toReplace {
		if target.tok != "" {
			s.enqueueRevocation(target.srv, target.tok)
		}
		s.disconnectSession(target.id)
		s.store.removeDevice(target.id)
	}
	_ = s.setActiveDevice(p.ID)
	sess, err := s.ensureSession(p.ID)
	if err != nil {
		return p, TransportState{}, err
	}
	go sess.refreshInfo(sess.ctx)
	st := sess.currentState()
	s.hub.broadcast("devices", s.deviceSummaries())
	return p, st, nil
}

func (s *Server) removeDevice(deviceID string, revokeToken bool) error {
	dev, ok := s.store.getDevice(deviceID)
	if !ok {
		return errors.New("设备不存在")
	}
	if revokeToken {
		if sec, ok := s.store.getSecrets(deviceID); ok && sec.Token != "" {
			s.enqueueRevocation(dev.Server, sec.Token)
		}
	}
	s.disconnectSession(deviceID)
	s.store.removeDevice(deviceID)
	prefs := s.store.preferences()
	if prefs.LastDeviceID == deviceID {
		prefs.LastDeviceID = ""
		s.store.putPreferences(prefs)
		s.mu.Lock()
		if s.activeID == deviceID {
			s.activeID = ""
		}
		s.mu.Unlock()
	}
	s.hub.broadcast("devices", s.deviceSummaries())
	return nil
}

func (s *Server) emitToast(payload map[string]any) {
	if payload == nil {
		return
	}
	if _, ok := payload["deviceId"]; !ok {
		if id := s.activeDeviceID(); id != "" {
			payload["deviceId"] = id
		}
	}
	s.hub.broadcast("toast", payload)
}

func (s *Server) markToastOnce(key string, ttl time.Duration) bool {
	if key == "" {
		return true
	}
	now := nowMS()
	s.toastMu.Lock()
	defer s.toastMu.Unlock()
	if ts, ok := s.toastSeen[key]; ok && now-ts < ttl.Milliseconds() {
		return false
	}
	s.toastSeen[key] = now
	if len(s.toastSeen) > 4096 {
		for k, ts := range s.toastSeen {
			if now-ts > ttl.Milliseconds() {
				delete(s.toastSeen, k)
			}
		}
	}
	return true
}

var approvalMethods = map[string]string{
	"item/commandExecution/requestApproval": "命令执行需要审批",
	"item/fileChange/requestApproval":       "文件修改需要审批",
	"item/permissions/requestApproval":      "权限申请需要审批",
	"mcpServer/elicitation/request":         "外部工具请求确认",
	"item/tool/requestUserInput":            "任务需要你的输入",
	"execCommandApproval":                   "命令执行需要审批",
	"applyPatchApproval":                    "补丁修改需要审批",
}

// handleAgentNotification must return fast without blocking (called on P2P reader / WS reader).
func (s *Server) handleAgentNotification(d *deviceSession, raw json.RawMessage, id json.RawMessage, method string, params json.RawMessage) {
	msg := map[string]any{
		"deviceId": d.id,
		"method":   method,
		"message":  json.RawMessage(raw),
	}
	if len(bytes.TrimSpace(id)) > 0 {
		msg["id"] = json.RawMessage(id)
	}
	s.hub.broadcast("agent.message", msg)

	switch method {
	case protocol_PhoneTransferChanged():
		go func() {
			ctx, cancel := context.WithTimeout(s.ctx, 25*time.Second)
			defer cancel()
			_ = s.transfers.syncInbox(ctx, d, false)
		}()
		return
	}

	prefs := s.store.preferences()
	threadID := extractThreadID(params)

	if title, ok := approvalMethods[method]; ok {
		key := "req:" + d.id + ":" + string(bytes.TrimSpace(id))
		if len(bytes.TrimSpace(id)) == 0 {
			key = "req-notid:" + d.id + ":" + method
		}
		if !s.markToastOnce(key, 15*time.Minute) {
			return
		}
		body := title
		var p struct {
			Reason    string `json:"reason"`
			Command   string `json:"command"`
			Questions []struct {
				Question string `json:"question"`
			} `json:"questions"`
		}
		_ = json.Unmarshal(params, &p)
		if method == "item/tool/requestUserInput" && len(p.Questions) > 0 && p.Questions[0].Question != "" {
			body = truncateRunes(p.Questions[0].Question, 90)
		} else if p.Reason != "" {
			body = truncateRunes(p.Reason, 90)
		} else if p.Command != "" {
			body = truncateRunes(p.Command, 90)
		}
		s.hub.broadcast("approval.pending", map[string]any{
			"deviceId": d.id, "id": json.RawMessage(id), "method": method, "params": params, "threadId": threadID,
		})
		if prefs.NotificationsEnabled {
			s.emitToast(map[string]any{
				"key": key, "kind": "approval", "target": "thread",
				"title": title, "body": body, "threadId": threadID,
				"requestId": string(bytes.TrimSpace(id)),
			})
		}
		return
	}

	if method == "turn/completed" || method == "turn/failed" || method == "turn/interrupted" {
		var p struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"turn"`
		}
		_ = json.Unmarshal(params, &p)
		if p.ThreadID != "" {
			threadID = p.ThreadID
		}
		turnID := p.Turn.ID
		dedupID := turnID
		if dedupID == "" {
			dedupID = strconv.FormatInt(nowMS()/3000, 10)
		}
		if !s.markToastOnce("turn:"+d.id+":"+dedupID, 5*time.Minute) {
			return
		}
		title := "任务已完成"
		body := "电脑端 Codex 回复完成"
		if method == "turn/failed" || p.Turn.Status == "failed" {
			title = "任务执行失败"
			body = "任务未完成，点击查看详情"
			if p.Turn.Error != nil && p.Turn.Error.Message != "" {
				body = truncateRunes(p.Turn.Error.Message, 90)
			}
		} else if method == "turn/interrupted" || p.Turn.Status == "interrupted" {
			title = "任务已中断"
			body = "任务已中断"
		}
		s.hub.broadcast("turn.finished", map[string]any{
			"deviceId": d.id, "threadId": threadID, "turnId": turnID,
			"status": p.Turn.Status, "method": method,
		})
		if prefs.NotificationsEnabled {
			s.emitToast(map[string]any{
				"key": "turn-" + dedupID, "kind": "turn", "target": "thread",
				"title": title, "body": body, "threadId": threadID, "turnId": turnID,
			})
		}
	}
}

func protocol_PhoneTransferChanged() string { return "codexrm/phoneTransfer/changed" }

func extractThreadID(params json.RawMessage) string {
	var p struct {
		ThreadID string `json:"threadId"`
		Thread   struct {
			ID string `json:"id"`
		} `json:"thread"`
		Turn struct {
			ThreadID string `json:"threadId"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(params, &p)
	if p.ThreadID != "" {
		return p.ThreadID
	}
	if p.Thread.ID != "" {
		return p.Thread.ID
	}
	return p.Turn.ThreadID
}

func truncateRunes(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

// --- Offline history cache ---

type historyCacheEntry struct {
	DeviceID string          `json:"deviceId"`
	Method   string          `json:"method"`
	CacheKey string          `json:"cacheKey"`
	ThreadID string          `json:"threadId,omitempty"`
	Result   json.RawMessage `json:"result"`
	CachedAt int64           `json:"cachedAt"`
}

func isCacheableMethod(method string) bool {
	switch method {
	case "thread/list", "thread/read", "thread/resume", "thread/turns/list", "codexrm/thread/snapshot":
		return true
	}
	return false
}

func cacheKeyAndThread(method string, params map[string]any) (string, string) {
	threadID := strParam(params, "threadId")
	if threadID != "" && method != "thread/list" {
		return "thread:" + threadID, threadID
	}
	if threadID != "" {
		return "list:" + method + ":" + threadID, threadID
	}
	// Normalize map serialization so equivalent requests hit the same cache key.
	clean := map[string]any{}
	for _, k := range []string{"cwd", "archived", "cursor", "limit", "sortKey", "modelProviders"} {
		if v, ok := params[k]; ok && v != nil {
			clean[k] = v
		}
	}
	b, _ := jsonMarshalNoEscape(clean)
	return "list:" + method + ":" + string(b), ""
}

func (s *Server) cacheFile(deviceID, cacheKey string) string {
	sum := sha256.Sum256([]byte(deviceID + "\x00" + cacheKey))
	return filepath.Join(s.dataDir, "history-cache", hex.EncodeToString(sum[:16])+".json")
}

func (s *Server) cachePut(deviceID, method string, params map[string]any, result json.RawMessage) {
	if !isCacheableMethod(method) || len(result) == 0 || len(result) > 24<<20 {
		return
	}
	cacheKey, threadID := cacheKeyAndThread(method, params)
	entry := historyCacheEntry{
		DeviceID: deviceID, Method: method, CacheKey: cacheKey,
		ThreadID: threadID, Result: result, CachedAt: nowMS(),
	}
	path := s.cacheFile(deviceID, cacheKey)
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	dir := filepath.Join(s.dataDir, "history-cache")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	if err := writeJSONAtomic(path, entry); err != nil {
		return
	}
	// Also index latest thread detail by threadID key for offline thread/snapshot lookups.
	if threadID != "" && method != "thread/list" {
		_ = writeJSONAtomic(s.cacheFile(deviceID, "thread:"+threadID), entry)
	}
	s.pruneCacheLocked(dir, 120)
}

func (s *Server) pruneCacheLocked(dir string, maxFiles int) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= maxFiles {
		return
	}
	type fitem struct {
		path string
		mod  time.Time
	}
	files := make([]fitem, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if fi, err := e.Info(); err == nil {
			files = append(files, fitem{path: filepath.Join(dir, e.Name()), mod: fi.ModTime()})
		}
	}
	for len(files) > maxFiles {
		oldest := 0
		for i := 1; i < len(files); i++ {
			if files[i].mod.Before(files[oldest].mod) {
				oldest = i
			}
		}
		_ = os.Remove(files[oldest].path)
		files = append(files[:oldest], files[oldest+1:]...)
	}
}

func (s *Server) cacheGet(deviceID, method string, params map[string]any) (historyCacheEntry, bool) {
	cacheKey, _ := cacheKeyAndThread(method, params)
	path := s.cacheFile(deviceID, cacheKey)
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	var entry historyCacheEntry
	if readJSONFile(path, &entry) != nil || len(entry.Result) == 0 {
		// Fallback: for thread detail methods try generic thread:<id> cache.
		tid := strParam(params, "threadId")
		if tid == "" {
			return historyCacheEntry{}, false
		}
		if readJSONFile(s.cacheFile(deviceID, "thread:"+tid), &entry) != nil || len(entry.Result) == 0 {
			return historyCacheEntry{}, false
		}
	}
	return entry, true
}

// OfflineHistory returns cached thread list/detail for UI panels.
func (s *Server) cachedThreads(deviceID string, params map[string]any) (map[string]any, bool) {
	candidates := []map[string]any{}
	if params != nil {
		candidates = append(candidates, params)
	}
	candidates = append(candidates, map[string]any{"limit": 50}, map[string]any{"limit": 50, "archived": false})
	seen := map[string]bool{}
	for _, p := range candidates {
		key, _ := cacheKeyAndThread("thread/list", p)
		if seen[key] {
			continue
		}
		seen[key] = true
		s.cacheMu.Lock()
		var entry historyCacheEntry
		ok := readJSONFile(s.cacheFile(deviceID, key), &entry) == nil
		s.cacheMu.Unlock()
		if ok {
			var m map[string]any
			if json.Unmarshal(entry.Result, &m) == nil {
				m["_cached"] = true
				m["_cachedAt"] = entry.CachedAt
				return m, true
			}
		}
	}
	return nil, false
}
