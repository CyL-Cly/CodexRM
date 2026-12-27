package codexrm

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	rmagent "github.com/CyL-Cly/CodexRM/agent"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agymodels"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agyquota"
	"github.com/gorilla/websocket"
)

const (
	maxLoaded    = 8
	maxTurns     = acp.HistoryMaxTurns
	defaultModel = "antigravity"
)

type Session interface {
	PromptContent(context.Context, []acp.ContentBlock, func(acp.Result)) (acp.Result, error)
	SupportsImages() bool
	Closed() bool
	SessionID() string
	Models() acp.ModelState
	SelectModel(context.Context, string, byte) error
	Close()
}
type Backend struct {
	Delete       func(context.Context, string) error
	Fork         func(context.Context, string, *acp.ForkPoint) (Session, error)
	ModelCatalog agymodels.Reader
	Start        func(context.Context) (Session, error)
	List         func(context.Context) ([]acp.SessionInfo, error)
	Read         func(context.Context, string) ([]acp.HistoryTurn, error)
	Usage        func(context.Context) (map[string]int64, error)
	Resume       func(context.Context, string) (Session, error)
	Quota        agyquota.Reader
}

type appServer struct {
	workspace, token string
	attachmentDir    string
	backend          Backend
	ctx              context.Context
	cancel           context.CancelFunc
	listener         net.Listener
	http             *http.Server
	mu               sync.Mutex
	peer             *peer // app-server transport has a sole consumer: the in-process CodexRM Agent
	threads          map[string]*thread
	annotations      map[string]annotation
	catalogAt        time.Time
	models           *modelCache
	quotaBusy        chan struct{}
	quotaMu          sync.Mutex
	quotaFlight      *quotaFlight
}

type peer struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (p *peer) write(v any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = p.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return p.conn.WriteJSON(v)
}

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		BeforeTurnID      string
		LastTurnID        string
		ExcludeTurns      bool
		ThreadID          string `json:"threadId"`
		TurnID            string `json:"turnId"`
		Name              string `json:"name"`
		Cwd               string `json:"cwd"`
		Model             string `json:"model"`
		ReasoningEffort   string `json:"reasoningEffort"`
		Effort            string `json:"effort"`
		CollaborationMode struct {
			Settings struct {
				Model  string `json:"model"`
				Effort string `json:"reasoning_effort"`
			} `json:"settings"`
		} `json:"collaborationMode"`
		ModelProvider string  `json:"modelProvider"`
		Cursor        string  `json:"cursor"`
		SortDirection string  `json:"sortDirection"`
		Limit         int     `json:"limit"`
		Archived      bool    `json:"archived"`
		IncludeTurns  bool    `json:"includeTurns"`
		Input         []input `json:"input"`
	} `json:"params"`
}
type input struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	Path string `json:"path,omitempty"`
}
type item struct {
	ID      string  `json:"id"`
	Type    string  `json:"type"`
	Text    string  `json:"text,omitempty"`
	Content []input `json:"content,omitempty"`
}
type turn struct {
	liveID string         // previous live ID retained when a matching disk step replaces it
	ID     string         `json:"id"`
	Status string         `json:"status"`
	Items  []item         `json:"items"`
	Error  map[string]any `json:"error"`
}
type thread struct {
	id, name, preview, parent          string
	sessionID, model, effort           string
	lastUsed, historyAt, fileUpdatedAt time.Time
	local                              bool
	createdAt, updatedAt               int64
	archived                           bool
	turns                              []turn
	agent                              Session
	cancel                             context.CancelFunc
}

func randomID(prefix string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b[:])
}

func newAppServer(workspace, attachmentDir string, backend Backend) (*appServer, error) {
	if err := os.MkdirAll(workspace, 0700); err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &appServer{workspace: workspace, attachmentDir: attachmentDir, token: randomID("") + randomID(""), backend: backend, ctx: ctx, cancel: cancel, listener: l, threads: map[string]*thread{}, quotaBusy: make(chan struct{}, 8)}
	if err := s.readAnnotations(); err != nil {
		cancel()
		_ = l.Close()
		return nil, err
	}
	s.models = newModelCache(ctx, workspace, backend.ModelCatalog)
	s.http = &http.Server{Handler: http.HandlerFunc(s.serve), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = s.http.Serve(l) }()
	return s, nil
}
func (s *appServer) url() string { return "ws://" + s.listener.Addr().String() + "/rpc" }

func (s *appServer) workspaceTokenUsage(ctx context.Context, paths []string) (map[string]rmagent.WorkspaceUsage, error) {
	if s.backend.Usage == nil {
		return nil, errors.New("当前设备不支持工作区 Token 统计")
	}
	bySession, err := s.backend.Usage(ctx)
	if err != nil {
		return nil, errors.New("暂时无法读取 Antigravity 的 Token 统计")
	}
	s.mu.Lock()
	archived := make(map[string]bool, len(s.annotations))
	for id, meta := range s.annotations {
		if meta.Archived {
			archived[id] = true
		}
	}
	s.mu.Unlock()
	var totals rmagent.WorkspaceUsage
	for sessionID, tokens := range bySession {
		if tokens <= 0 {
			continue
		}
		if tokens > math.MaxInt64-totals.Total {
			return nil, errors.New("暂时无法读取 Antigravity 的 Token 统计")
		}
		totals.Total += tokens
		if archived[historyID(sessionID)] {
			totals.Archived += tokens
		}
	}
	workspaceKey := rmagent.UsagePathKey(s.workspace)
	result := make(map[string]rmagent.WorkspaceUsage, len(paths))
	for _, cwd := range paths {
		if rmagent.UsagePathKey(cwd) == workspaceKey {
			result[cwd] = totals
		} else {
			result[cwd] = rmagent.WorkspaceUsage{}
		}
	}
	return result, nil
}
func (s *appServer) close() {
	s.cancel()
	_ = s.http.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer != nil {
		_ = s.peer.conn.Close()
	}
	for _, t := range s.threads {
		if t.agent != nil {
			t.agent.Close()
		}
	}
}
func (s *appServer) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/rpc" || r.Host != s.listener.Addr().String() || r.Header.Get("Origin") != "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20)
	p := &peer{conn: conn}
	s.mu.Lock()
	if s.ctx.Err() != nil || s.peer != nil {
		s.mu.Unlock()
		return
	}
	s.peer = p
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.peer = nil; s.mu.Unlock() }()
	for s.ctx.Err() == nil {
		var req request
		if err := conn.ReadJSON(&req); err != nil {
			return
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}
		if req.Method == "agy/quota/read" {
			// A quota refresh must not hold up the app-server read loop or chat RPCs.
			select {
			case s.quotaBusy <- struct{}{}:
				go func(req request) {
					defer func() { <-s.quotaBusy }()
					if !s.dispatch(p, req) {
						_ = p.conn.Close()
					}
				}(req)
			default:
				if p.write(map[string]any{"id": req.ID, "error": map[string]any{"code": -32000, "message": "Antigravity quota refresh is already in progress"}}) != nil {
					return
				}
			}
			continue
		}
		if !s.dispatch(p, req) {
			return
		}
	}
}

func (s *appServer) event(method string, params any) {
	s.mu.Lock()
	p := s.peer
	s.mu.Unlock()
	if p != nil && p.write(map[string]any{"method": method, "params": params}) != nil {
		_ = p.conn.Close()
	}
}

func (s *appServer) dispatch(p *peer, req request) bool {
	result, after, err := s.call(req)
	msg := map[string]any{"id": req.ID}
	if err != nil {
		msg["error"] = map[string]any{"code": -32000, "message": err.Error()}
	} else {
		msg["result"] = result
	}
	delivered := p.write(msg) == nil
	// Execute an accepted turn even if its reply was lost, so snapshots can recover it.
	if after != nil {
		after()
	}
	return delivered
}

func (s *appServer) snapshot(t *thread, include bool) map[string]any {
	v := map[string]any{"id": t.id, "name": t.name, "preview": t.preview, "cwd": s.workspace, "createdAt": t.createdAt, "updatedAt": t.updatedAt, "model": t.model, "modelProvider": defaultModel, "archived": t.archived, "historyMode": "paginated"}
	if t.parent != "" {
		v["forkedFromId"] = t.parent
	}
	if t.effort != "" {
		v["codexrmReasoningEffort"] = t.effort
	}
	status := "idle"
	if t.cancel != nil {
		status = "active"
	}
	v["status"] = map[string]string{"type": status}
	if include {
		v["turns"] = append([]turn{}, t.turns...)
	}
	return v
}
func (s *appServer) call(req request) (any, func(), error) {
	p := req.Params
	empty := map[string]any{}
	switch req.Method {
	case "initialize":
		return map[string]any{"userAgent": "antigravity-acp-adapter", "platformFamily": "unix"}, nil, nil
	case "agy/quota/read":
		snapshot, err := s.readQuota()
		return snapshot, nil, err
	case "model/list":
		models, err := s.listModels()
		return models, nil, err
	case "experimentalFeature/list":
		return map[string]any{"data": []any{}, "nextCursor": nil}, nil, nil
	case "account/read":
		return map[string]any{"account": nil, "requiresOpenaiAuth": false}, nil, nil
	case "thread/start":
		return s.startThread(req)
	}
	if req.Method == "thread/list" {
		if err := s.refreshCatalog(); err != nil {
			return nil, nil, err
		}
		return s.listThreads(req)
	}
	if req.Method == "thread/loaded/list" {
		s.mu.Lock()
		defer s.mu.Unlock()
		ids := []string{}
		for _, t := range s.threads {
			if t.agent != nil && !t.agent.Closed() {
				ids = append(ids, t.id)
			}
		}
		return map[string]any{"data": ids, "nextCursor": nil}, nil, nil
	}
	var prompt turnInput
	if req.Method == "turn/start" {
		var err error
		prompt, err = parseTurnInput(s.attachmentDir, p.Input)
		if err != nil {
			return nil, nil, err
		}
	}
	t, err := s.prepareThread(req)
	if err != nil {
		return nil, nil, err
	}
	switch req.Method {
	case "thread/delete":
		return s.deleteThread(t)
	case "thread/fork":
		return s.forkThread(t, req)
	}
	if req.Method == "turn/start" || (req.Method == "thread/resume" && req.hasSelection()) {
		if err := s.selectThreadModel(t, req); err != nil {
			return nil, nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch req.Method {
	case "thread/read":
		return map[string]any{"thread": s.snapshot(t, p.IncludeTurns)}, nil, nil
	case "thread/resume":
		return s.threadReply(t, false), nil, nil
	case "thread/unsubscribe":
		return map[string]string{"status": "unsubscribed"}, nil, nil
	case "thread/turns/list":
		offset, err := strconv.Atoi(p.Cursor)
		if p.Cursor != "" && (err != nil || offset < 0 || offset > len(t.turns)) {
			return nil, nil, errors.New("invalid turn cursor")
		}
		limit := p.Limit
		if limit <= 0 || limit > 16 {
			limit = 16
		}
		n := min(offset+limit, len(t.turns))
		data := make([]turn, 0, n-offset)
		for i := offset; i < n; i++ {
			j := len(t.turns) - 1 - i
			if p.SortDirection == "asc" {
				j = i
			}
			data = append(data, t.turns[j])
		}
		var cursor any
		if n < len(t.turns) {
			cursor = strconv.Itoa(n)
		}
		return map[string]any{"data": data, "nextCursor": cursor}, nil, nil
	case "thread/name/set":
		if strings.TrimSpace(p.Name) == "" || len(p.Name) > 256 {
			return nil, nil, errors.New("invalid thread name")
		}
		if err := s.annotate(t.id, func(a *annotation) { a.Title = p.Name }); err != nil {
			return nil, nil, err
		}
		t.name = p.Name
		return empty, func() { s.event("thread/name/updated", map[string]any{"threadId": t.id, "threadName": p.Name}) }, nil
	case "thread/archive", "thread/unarchive":
		if t.cancel != nil {
			return nil, nil, errors.New("stop the active turn before archiving")
		}
		name := "thread/unarchived"
		archived := req.Method == "thread/archive"
		if err := s.annotate(t.id, func(a *annotation) { a.Archived = archived }); err != nil {
			return nil, nil, err
		}
		t.archived = archived
		if t.archived {
			name = "thread/archived"
		}
		return empty, func() { s.event(name, map[string]any{"threadId": t.id}) }, nil
	case "turn/start":
		return s.startTurn(t, prompt)
	case "turn/interrupt":
		if t.cancel != nil && len(t.turns) > 0 && t.turns[len(t.turns)-1].ID == p.TurnID {
			t.cancel()
		}
		return empty, nil, nil
	default:
		return nil, nil, errors.New("this operation is not supported by Antigravity ACP")
	}
}

func (s *appServer) threadReply(t *thread, include bool) map[string]any {
	return map[string]any{"thread": s.snapshot(t, include), "cwd": s.workspace, "model": t.model, "reasoningEffort": t.effort, "modelProvider": defaultModel, "approvalPolicy": "never"}
}
func (s *appServer) startThread(req request) (any, func(), error) {
	p := req.Params
	if p.Cwd != "" && p.Cwd != s.workspace {
		return nil, nil, errors.New("Antigravity uses its fixed workspace")
	}
	if p.ModelProvider != "" && p.ModelProvider != defaultModel {
		return nil, nil, errors.New("unsupported Antigravity model provider")
	}
	s.mu.Lock()
	full := len(s.threads) >= 2048
	s.mu.Unlock()
	if full {
		return nil, nil, errors.New("Antigravity history limit reached")
	}
	if err := s.makeRoom(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	a, err := s.backend.Start(ctx)
	if err != nil {
		return nil, nil, errors.New("could not start an Antigravity ACP session")
	}
	model, effort, err := applySelection(ctx, a, req, "", "")
	if err != nil {
		a.Close()
		return nil, nil, err
	}
	now := time.Now().Unix()
	id := a.SessionID()
	if id == "" {
		a.Close()
		return nil, nil, errors.New("missing Antigravity session identity")
	}
	t := &thread{id: historyID(id), sessionID: id, model: model, effort: effort, local: true, lastUsed: time.Now(), name: "Antigravity", agent: a, createdAt: now, updatedAt: now}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		a.Close()
		return nil, nil, s.ctx.Err()
	}
	if err := s.saveSelection(t, model, effort); err != nil {
		a.Close()
		return nil, nil, err
	}
	s.threads[t.id] = t
	out := s.threadReply(t, true)
	return out, func() { s.event("thread/started", map[string]any{"thread": out["thread"]}) }, nil
}

// Called with s.mu held.
func (s *appServer) startTurn(t *thread, prompt turnInput) (any, func(), error) {
	if t.cancel != nil {
		return nil, nil, errors.New("an Antigravity turn is already running")
	}
	if t.archived || t.agent == nil || t.agent.Closed() {
		return nil, nil, errors.New("Antigravity session is not active")
	}
	if prompt.hasImages && !t.agent.SupportsImages() {
		return nil, nil, errors.New("this Antigravity ACP session does not support image input")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Minute)
	t.cancel = cancel
	user := item{ID: randomID("item_"), Type: "userMessage", Content: prompt.transcript}
	v := turn{ID: randomID("turn_"), Status: "inProgress", Items: []item{user}}
	if len(t.turns) >= maxTurns {
		t.turns[0] = turn{}
		t.turns = t.turns[1:]
	}
	t.turns = append(t.turns, v)
	t.updatedAt = time.Now().Unix()
	var name string
	if t.preview == "" {
		runes := []rune(prompt.preview)
		t.preview = string(runes[:min(120, len(runes))])
		if t.name == "Antigravity" {
			name = string(runes[:min(32, len(runes))])
			t.name = name
		}
	}
	return map[string]any{"turn": v}, func() {
		s.event("turn/started", map[string]any{"threadId": t.id, "turn": v})
		if name != "" {
			s.event("thread/name/updated", map[string]any{"threadId": t.id, "threadName": name})
		}
		go s.prompt(ctx, t, v, prompt.content, cancel)
	}, nil
}

func (s *appServer) prompt(ctx context.Context, t *thread, v turn, prompt []acp.ContentBlock, cancel context.CancelFunc) {
	defer cancel()
	answer := item{ID: randomID("item_"), Type: "agentMessage"}
	event := func(method string, field string, value any) {
		s.event(method, map[string]any{"threadId": t.id, "turnId": v.ID, field: value})
	}
	progress := func(result acp.Result) {
		if len(result.Text) <= len(answer.Text) || !strings.HasPrefix(result.Text, answer.Text) {
			return
		}
		if answer.Text == "" {
			event("item/started", "item", answer)
		}
		delta := result.Text[len(answer.Text):]
		answer.Text = result.Text
		s.mu.Lock()
		live := &t.turns[len(t.turns)-1]
		live.Items = []item{v.Items[0], answer}
		s.mu.Unlock()
		s.event("item/agentMessage/delta", map[string]any{"threadId": t.id, "turnId": v.ID, "itemId": answer.ID, "delta": delta})
	}
	result, err := t.agent.PromptContent(ctx, prompt, progress)
	progress(result)
	if answer.Text != "" {
		v.Items = []item{v.Items[0], answer}
		event("item/completed", "item", answer)
	}
	switch {
	case errors.Is(ctx.Err(), context.Canceled) || result.StopReason == "cancelled":
		v.Status = "interrupted"
	case err != nil || result.StopReason == "refusal" || answer.Text == "":
		v.Status = "failed"
		message := "Antigravity did not return a reply; check its sign-in and service status"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			message = "Antigravity timed out"
		}
		v.Error = map[string]any{"message": message}
	default:
		v.Status = "completed"
	}
	s.mu.Lock()
	t.turns[len(t.turns)-1] = v
	t.cancel = nil
	t.lastUsed = time.Now()
	t.updatedAt = time.Now().Unix()
	s.mu.Unlock()
	s.event("turn/completed", map[string]any{"threadId": t.id, "turn": v})
}
