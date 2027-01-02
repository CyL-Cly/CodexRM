package desktopapp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
)

// A session owns exactly one app-server generation. Do not hold mu across
// calls: the same reader dispatches notifications and completes RPC calls.
type session struct {
	ctx    context.Context
	cancel context.CancelFunc
	client *appserver.Client
	mock   *appserver.MockServer
	store  *store
	events *hub

	mu       sync.Mutex
	live     map[string]*liveThread
	pending  map[string]*pendingRequest
	viewing  string // Most recent thread opened in the desktop window.
	applying bool
}
type liveThread struct {
	summary         thread
	loaded, deleted bool
	turn, lastDone  string
	mutating        bool
	started         int64
	messages        map[string]message
	items           map[string]item
	itemOrder       []string
}

func newSession(s *server) *session {
	ctx, cancel := context.WithCancel(s.ctx)
	return &session{ctx: ctx, cancel: cancel, store: s.store, events: &s.events, live: make(map[string]*liveThread), pending: make(map[string]*pendingRequest)}
}
func (c *session) close() {
	c.cancel()
	if c.client != nil {
		_ = c.client.Close()
	}
	if c.mock != nil {
		_ = c.mock.Close()
	}
}

func (c *session) call(ctx context.Context, method string, params any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	raw, err := c.client.Call(ctx, method, params)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

var errNotFound = errors.New("thread not found")

func rpcError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound), strings.Contains(strings.ToLower(err.Error()), "thread not found"):
		fail(w, 404, "thread not found")
	case errors.Is(err, context.DeadlineExceeded):
		fail(w, 504, "Codex request timed out")
	case strings.Contains(err.Error(), "already active"):
		fail(w, 409, "turn already active")
	default:
		fail(w, 502, "Codex could not complete this request")
	}
}

type rpcStatus struct{ Type string }
type rpcThread struct {
	ID, Name, Preview, Cwd, Model, ReasoningEffort, Sandbox string
	CreatedAt, UpdatedAt                                    int64
	Archived                                                bool
	Status                                                  rpcStatus
	Turns                                                   []rpcTurn
}
type rpcTurn struct {
	ID, Status                         string
	StartedAt, CompletedAt, DurationMs int64
	Error                              *struct{ Message string }
	Items                              []rpcItem
}
type rpcItem struct {
	ID, Type, Text, Status, Command, AggregatedOutput, Path, HTML, Tool, Server string
	Content                                                                     json.RawMessage
	Summary                                                                     []string
	ExitCode                                                                    *int
	DurationMs                                                                  int64
	Changes                                                                     []struct{ Path, Diff string }
}
type threadResult struct {
	Thread                 rpcThread
	Model, ReasoningEffort string
}

func (r threadResult) thread() rpcThread {
	t := r.Thread
	t.Model = first(r.Model, t.Model)
	t.ReasoningEffort = first(r.ReasoningEffort, t.ReasoningEffort)
	return t
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
func millis(ts int64) int64 {
	if ts > 0 && ts < 1e12 {
		return ts * 1000
	}
	return ts
}

func (c *session) state(id string) *liveThread {
	l := c.live[id]
	if l == nil {
		l = &liveThread{summary: thread{ID: id, Status: "idle"}}
		c.live[id] = l
	}
	return l
}

// Keep send, patch and archive from racing each other without holding the
// notification reader's lock during RPCs. Interrupts must remain independent.
type rpcHandler func(*session, http.ResponseWriter, *http.Request)

func mutate(fn rpcHandler) rpcHandler {
	return func(c *session, w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		l := c.state(r.PathValue("id"))
		if l.deleted {
			c.mu.Unlock()
			fail(w, 404, "thread not found")
			return
		}
		if l.mutating || c.applying {
			c.mu.Unlock()
			fail(w, 409, "another thread change is in progress")
			return
		}
		l.mutating = true
		c.mu.Unlock()
		defer func() { c.mu.Lock(); l.mutating = false; c.mu.Unlock() }()
		fn(c, w, r)
	}
}

func (c *session) summary(raw rpcThread, archived bool) thread {
	t := thread{ID: raw.ID, Title: first(raw.Name, raw.Preview, "新会话"), Preview: raw.Preview, Cwd: raw.Cwd, Status: first(raw.Status.Type, "idle"), CreatedAt: millis(raw.CreatedAt), UpdatedAt: millis(raw.UpdatedAt), Archived: archived || raw.Archived}
	meta := c.store.metadata(raw.ID)
	t.Model, t.Effort, t.Pinned = first(meta.Model, raw.Model), first(meta.Effort, raw.ReasoningEffort), meta.Pinned
	t.Sandbox = first(meta.Sandbox, raw.Sandbox)
	if l := c.live[raw.ID]; l != nil {
		t.HasApproval, t.HasUserInput, t.Unread = l.summary.HasApproval, l.summary.HasUserInput, l.summary.Unread
		if l.turn != "" {
			t.Status = "active"
		}
		if raw.Name == "" && l.summary.Title != "" {
			t.Title = l.summary.Title
		}
		t.Model = first(t.Model, l.summary.Model)
		t.Effort = first(t.Effort, l.summary.Effort)
		t.Sandbox = first(t.Sandbox, l.summary.Sandbox)
	}
	if !validSandbox(t.Sandbox) {
		t.Sandbox = c.store.preferences().DefaultSandbox
	}
	t.Running = t.Status == "active" || t.Status == "inProgress"
	return t
}

func (c *session) modelList(ctx context.Context) ([]model, error) {
	models := []model{}
	params := object{"limit": 100}
	for {
		var result struct {
			Data []struct {
				ID, Model, DisplayName, Description, DefaultReasoningEffort, ModelProvider, Provider, Group string
				SupportedReasoningEfforts                                                                   []struct{ ReasoningEffort string }
				IsDefault                                                                                   bool
			}
			NextCursor string
		}
		if err := c.call(ctx, "model/list", params, &result); err != nil {
			return nil, err
		}
		for _, m := range result.Data {
			provider := first(m.ModelProvider, m.Provider, "Codex")
			entry := model{ID: first(m.Model, m.ID), Label: first(m.DisplayName, m.Model, m.ID), Provider: provider, Group: first(m.Group, provider), Description: m.Description, DefaultEffort: m.DefaultReasoningEffort, Efforts: []string{}, IsDefault: m.IsDefault}
			for _, e := range m.SupportedReasoningEfforts {
				entry.Efforts = append(entry.Efforts, e.ReasoningEffort)
			}
			if entry.DefaultEffort == "" && len(entry.Efforts) > 0 {
				entry.DefaultEffort = entry.Efforts[0]
			}
			models = append(models, entry)
		}
		if result.NextCursor == "" || result.NextCursor == params["cursor"] {
			return models, nil
		}
		params["cursor"] = result.NextCursor
	}
}
func (c *session) models(w http.ResponseWriter, r *http.Request) {
	models, err := c.modelList(r.Context())
	if err != nil {
		rpcError(w, err)
		return
	}
	p := c.store.preferences()
	for _, m := range models {
		if m.IsDefault && p.DefaultModel == "" {
			p.DefaultModel = m.ID
			break
		}
	}
	respond(w, object{"models": models, "current": object{"model": p.DefaultModel, "effort": p.DefaultEffort}})
}
