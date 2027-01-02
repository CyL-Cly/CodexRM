package desktopapp

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type hub struct {
	mu      sync.Mutex
	clients map[*websocket.Conn]chan []byte
	closed  bool
}

func envelope(kind string, payload any) []byte {
	data, _ := json.Marshal(event{kind, payload, time.Now().UnixMilli()})
	return data
}

func (h *hub) send(kind string, payload any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) == 0 {
		return
	}
	data := envelope(kind, payload)
	for conn, q := range h.clients {
		select {
		case q <- data:
		default:
			// A stalled webview must not block the app-server reader.
			delete(h.clients, conn)
			close(q)
			_ = conn.Close()
		}
	}
}
func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for conn, q := range h.clients {
		close(q)
		_ = conn.Close()
		delete(h.clients, conn)
	}
}

func (s *server) socket(g guard) http.HandlerFunc {
	up := websocket.Upgrader{CheckOrigin: g.allowed, HandshakeTimeout: 5 * time.Second}
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetReadLimit(4096)
		q := make(chan []byte, 128)
		h := &s.events
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			return
		}
		if h.clients == nil {
			h.clients = make(map[*websocket.Conn]chan []byte)
		}
		_, info := s.current()
		q <- envelope("connected", object{"app": s.appInfo(), "codex": info, "relay": s.relay(), "update": s.update()})
		h.clients[conn] = q
		h.mu.Unlock()
		defer func() {
			h.mu.Lock()
			if _, exists := h.clients[conn]; exists {
				delete(h.clients, conn)
				close(q)
			}
			h.mu.Unlock()
		}()
		go func() {
			defer conn.Close()
			for data := range q {
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if conn.WriteMessage(websocket.TextMessage, data) != nil {
					return
				}
			}
		}()
		for {
			if _, _, err := conn.NextReader(); err != nil {
				return
			}
		}
	}
}

func (c *session) updated(l *liveThread) {
	if !l.deleted && c.ctx.Err() == nil {
		c.events.send("thread.updated", object{"thread": l.summary})
	}
}

func (c *session) notification(raw json.RawMessage) {
	var n notification
	if json.Unmarshal(raw, &n) != nil {
		return
	}
	p := n.Params
	id := first(p.ThreadID, p.Thread.ID)
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return
	}
	l := c.state(id)
	if l.deleted {
		return
	}
	now := time.Now().UnixMilli()
	switch n.Method {
	case "thread/started":
		l.summary = c.summary(p.Thread, false)
		l.loaded = true
	case "thread/closed":
		l.loaded = false
	case "thread/name/updated":
		l.summary.Title = p.ThreadName
	case "thread/status/changed":
		l.summary.Status = p.Status.Type
		l.summary.Running = p.Status.Type == "active" || p.Status.Type == "inProgress" || l.turn != ""
	case "thread/archived", "thread/unarchived":
		l.summary.Archived = n.Method == "thread/archived"
		if l.summary.Archived && c.viewing == id {
			c.viewing = ""
		}
		l.loaded = false
	case "thread/deleted":
		if c.viewing == id {
			c.viewing = ""
		}
		*l = liveThread{deleted: true}
		c.events.send("thread.deleted", object{"threadId": id})
		return
	case "turn/started":
		l.turn, l.started = first(p.Turn.ID, p.TurnID), now
		l.summary.Status, l.summary.Running, l.summary.UpdatedAt = "active", true, now
		l.messages = map[string]message{}
		l.items = map[string]item{}
		l.itemOrder = nil
		c.events.send("turn.started", object{"threadId": id, "turnId": l.turn})
		for _, it := range p.Turn.Items {
			if it.Type == "userMessage" {
				c.onItem(l, it, true)
			}
		}
	case "turn/completed":
		turnID := first(p.Turn.ID, p.TurnID, l.turn)
		if turnID != "" && (turnID == l.lastDone || l.turn != "" && l.turn != turnID) {
			return
		}
		duration := p.Turn.DurationMs
		if duration == 0 && l.started > 0 {
			duration = max(0, now-l.started)
		}
		status := first(p.Turn.Status, "completed")
		for _, m := range l.messages {
			if m.Status == "streaming" {
				m.Status = messageStatus(status)
				l.attachItems(&m)
				c.events.send("message.completed", object{"threadId": id, "message": m})
			}
		}
		for _, req := range c.pending {
			if req.threadID == id && (req.turnID == "" || req.turnID == turnID) {
				c.resolved(req)
			}
		}
		l.summary.Status, l.summary.Running, l.summary.UpdatedAt = "idle", false, now
		l.summary.Unread = c.viewing != id
		l.turn, l.lastDone, l.started, l.messages, l.items = "", turnID, 0, nil, nil
		l.itemOrder = nil
		payload := object{"threadId": id, "turnId": turnID, "durationMs": duration, "status": status, "unread": l.summary.Unread}
		if p.Turn.Error != nil {
			payload["error"] = p.Turn.Error.Message
		}
		c.events.send("turn.completed", payload)
	case "item/started", "item/completed", "item/updated":
		c.onItem(l, p.Item, n.Method == "item/completed")
		return
	case "item/agentMessage/delta":
		if l.messages == nil {
			l.messages = map[string]message{}
		}
		m, ok := l.messages[p.ItemID]
		if !ok {
			m = newMessage(p.ItemID, "assistant", now, "streaming")
		}
		m.Text += p.Delta
		l.messages[m.ID] = m
		c.events.send("message.delta", object{"threadId": id, "messageId": m.ID, "role": m.Role, "delta": p.Delta, "text": m.Text})
		return
	case "item/commandExecution/outputDelta", "item/fileChange/outputDelta", "item/plan/delta", "item/reasoning/textDelta", "item/reasoning/summaryTextDelta":
		it, ok := l.items[p.ItemID]
		if !ok {
			it = activity(rpcItem{ID: p.ItemID, Type: strings.Split(n.Method, "/")[1]}, false)
		}
		it.Output += p.Delta
		l.recordItem(it)
		c.events.send("item.updated", object{"threadId": id, "item": it})
		return
	case "turn/diff/updated":
		added, removed := lineCounts(p.Diff)
		c.events.send("diff.updated", object{"cwd": l.summary.Cwd, "summary": object{"additions": added, "deletions": removed}})
		return
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval", "item/tool/requestUserInput":
		c.requested(n, raw, l)
	case "serverRequest/resolved":
		if req := c.pending[requestID(p.RequestID)]; req != nil {
			c.resolved(req)
		}
	default:
		return
	}
	c.updated(l)
}

func (c *session) onItem(l *liveThread, raw rpcItem, done bool) {
	id := l.summary.ID
	switch raw.Type {
	case "userMessage", "agentMessage":
		if l.messages == nil {
			l.messages = map[string]message{}
		}
		prev, exists := l.messages[raw.ID]
		m := chatMessage(raw, time.Now().UnixMilli(), "streaming")
		if exists {
			m.CreatedAt = prev.CreatedAt
			m.Text = first(m.Text, prev.Text)
			m.Items = prev.Items
		}
		if raw.Type == "userMessage" {
			if exists {
				return
			}
			m.Status = "done"
			if l.summary.Preview == "" {
				l.summary.Preview = m.Text
			}
			c.events.send("message.user", object{"threadId": id, "message": m})
		} else if done {
			m.Status = "done"
			l.attachItems(&m)
			c.events.send("message.completed", object{"threadId": id, "message": m})
		}
		l.messages[m.ID] = m
	default:
		items := activities(raw, done)
		for _, it := range items {
			event := "item.started"
			if prev, exists := l.items[it.ID]; exists {
				event = "item.updated"
				it.Output = first(it.Output, prev.Output)
			}
			if done {
				event = "item.completed"
			}
			l.recordItem(it)
			c.events.send(event, object{"threadId": id, "item": it})
		}
		if done && raw.Type == "fileChange" {
			c.events.send("diff.updated", object{"cwd": l.summary.Cwd, "summary": changesSummary([]message{{Items: items}})})
		}
	}
}

func (l *liveThread) recordItem(it item) {
	if l.items == nil {
		l.items = make(map[string]item)
	}
	if _, exists := l.items[it.ID]; !exists {
		l.itemOrder = append(l.itemOrder, it.ID)
	}
	l.items[it.ID] = it
}

// A reply consumes the preceding activities exactly once. A history read may
// have supplied some of the same items before their final notifications.
func (l *liveThread) attachItems(m *message) {
	for i, it := range m.Items {
		if latest, ok := l.items[it.ID]; ok {
			if it.Status == "running" || latest.Status != "running" {
				latest.Output = first(latest.Output, it.Output)
				if latest.Kind == "file_change" && latest.Diff == "" {
					latest.Path, latest.Diff = it.Path, it.Diff
					latest.Additions, latest.Deletions = it.Additions, it.Deletions
				}
				m.Items[i] = latest
			}
			delete(l.items, it.ID)
		}
	}
	for _, id := range l.itemOrder {
		if it, ok := l.items[id]; ok {
			m.Items = append(m.Items, it)
		}
	}
	l.items, l.itemOrder = nil, nil
}
