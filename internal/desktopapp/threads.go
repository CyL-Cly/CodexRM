package desktopapp

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

func (c *session) list(ctx context.Context, archived bool) ([]thread, error) {
	threads := []thread{}
	params := object{"archived": archived, "limit": 100, "sortKey": "updated_at"}
	seen := map[string]bool{}
	for {
		var page struct {
			Data       []rpcThread
			NextCursor string
		}
		if err := c.call(ctx, "thread/list", params, &page); err != nil {
			return nil, err
		}
		c.mu.Lock()
		for _, raw := range page.Data {
			if l := c.live[raw.ID]; l != nil && l.deleted || seen[raw.ID] {
				continue
			}
			seen[raw.ID] = true
			t := c.summary(raw, archived)
			// A list can discover a running turn before its first notification.
			// Include it in the desktop update guard even if it was never opened.
			if c.live[raw.ID] != nil || t.Running {
				c.state(raw.ID).summary = t
			}
			threads = append(threads, t)
		}
		c.mu.Unlock()
		if page.NextCursor == "" || page.NextCursor == params["cursor"] {
			break
		}
		params["cursor"] = page.NextCursor
	}
	// Codex may omit new threads until their first turn is persisted.
	c.mu.Lock()
	for id, l := range c.live {
		if !seen[id] && l.loaded && !l.deleted && l.summary.Preview == "" && l.summary.Archived == archived {
			threads = append(threads, l.summary)
		}
	}
	c.mu.Unlock()
	slices.SortStableFunc(threads, func(a, b thread) int {
		if a.Pinned != b.Pinned {
			if a.Pinned {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.UpdatedAt, a.UpdatedAt)
	})
	return threads, nil
}

func (c *session) threads(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	archived, _ := strconv.ParseBool(q.Get("archived"))
	threads, err := c.list(r.Context(), archived)
	if err != nil {
		rpcError(w, err)
		return
	}
	cwd, query := q.Get("cwd"), strings.ToLower(strings.TrimSpace(q.Get("query")))
	filtered := threads[:0]
	for _, t := range threads {
		if cwd != "" && pathID(cwd) != pathID(t.Cwd) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(t.Title+"\n"+t.Preview), query) {
			continue
		}
		filtered = append(filtered, t)
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	if limit <= 0 {
		limit = 100
	}
	total := len(filtered)
	offset = min(max(0, offset), total)
	end := offset + min(limit, total-offset)
	respond(w, object{"threads": filtered[offset:end], "total": total, "hasMore": end < total})
}

func (c *session) start(ctx context.Context, in createRequest) (thread, error) {
	prefs := c.store.preferences()
	in.Model = first(in.Model, prefs.DefaultModel)
	in.Effort = first(in.Effort, prefs.DefaultEffort)
	in.Sandbox = first(in.Sandbox, prefs.DefaultSandbox)
	params := object{"cwd": in.Cwd, "sandbox": in.Sandbox, "approvalPolicy": "on-request"}
	if in.Model != "" {
		params["model"] = in.Model
	}
	if in.Effort != "" {
		params["config"] = object{"model_reasoning_effort": in.Effort}
	}
	var result threadResult
	if err := c.call(ctx, "thread/start", params, &result); err != nil {
		return thread{}, err
	}
	raw := result.thread()
	if raw.ID == "" {
		return thread{}, errors.New("missing thread ID")
	}
	in.Model = first(raw.Model, in.Model)
	if err := c.store.setMeta(raw.ID, threadMeta{threadOptions: in.threadOptions}); err != nil {
		return thread{}, err
	}
	if name := strings.TrimSpace(in.Title); name != "" {
		if err := c.call(ctx, "thread/name/set", object{"threadId": raw.ID, "name": name}, nil); err != nil {
			return thread{}, err
		}
		raw.Name = name
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.state(raw.ID)
	l.summary = c.summary(raw, false)
	l.loaded = true
	c.updated(l)
	return l.summary, nil
}
func (c *session) create(w http.ResponseWriter, r *http.Request) {
	var in createRequest
	if !decode(w, r, &in, 32<<10) {
		return
	}
	path, err := localDir(in.Cwd)
	if err != nil || (in.Sandbox != "" && !validSandbox(in.Sandbox)) {
		fail(w, 400, "invalid workspace or sandbox")
		return
	}
	in.Cwd = path
	if _, err = c.store.changeWorkspace(path, nil, false); err != nil {
		fail(w, 500, err.Error())
		return
	}
	t, err := c.start(r.Context(), in)
	if err != nil {
		rpcError(w, err)
		return
	}
	c.mu.Lock()
	c.viewing = t.ID
	c.mu.Unlock()
	respond(w, object{"thread": t})
}

func (c *session) read(ctx context.Context, id string, history bool) (thread, []rpcTurn, error) {
	c.mu.Lock()
	l := c.live[id]
	if l != nil && l.deleted {
		c.mu.Unlock()
		return thread{}, nil, errNotFound
	}
	c.mu.Unlock()
	var result threadResult
	err := c.call(ctx, "thread/read", object{"threadId": id, "includeTurns": history}, &result)
	c.mu.Lock()
	defer c.mu.Unlock()
	l = c.live[id]
	if l != nil && l.deleted {
		return thread{}, nil, errNotFound
	}
	if err != nil {
		if l != nil && l.loaded && l.summary.Preview == "" && !l.summary.Running {
			return l.summary, nil, nil
		}
		return thread{}, nil, err
	}
	if result.Thread.ID != id {
		return thread{}, nil, errNotFound
	}
	l = c.state(id)
	l.summary = c.summary(result.thread(), l.summary.Archived)
	return l.summary, result.Thread.Turns, nil
}

func (c *session) detail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, turns, err := c.read(r.Context(), id, true)
	if err != nil {
		rpcError(w, err)
		return
	}
	messages := history(turns, t)
	approvals, inputs := []object{}, []object{}
	c.mu.Lock()
	for _, p := range c.pending {
		if p.threadID != id {
			continue
		}
		if p.input {
			inputs = append(inputs, p.payload)
		} else {
			approvals = append(approvals, p.payload)
		}
	}
	l := c.state(id)
	if len(turns) > 0 {
		l.rememberHistory(turns[len(turns)-1], messages)
	}
	c.viewing = id
	l.summary.Unread = false
	t = l.summary
	c.mu.Unlock()
	respond(w, object{"thread": t, "messages": messages, "pendingApprovals": approvals, "pendingInputs": inputs, "diffSummary": changesSummary(messages)})
}

// A reconnect can miss item events. Keep activities from the active snapshot
// for the later message.completed event, without replacing newer stream data.
func (l *liveThread) rememberHistory(turn rpcTurn, messages []message) {
	if messageStatus(turn.Status) != "streaming" || turn.ID == l.lastDone || l.turn != "" && turn.ID != l.turn {
		return
	}
	for _, m := range messages {
		if m.Status != "streaming" || len(m.Items) == 0 {
			continue
		}
		if m.ID == "item-"+m.Items[0].ID {
			if _, exists := l.items[m.Items[0].ID]; !exists {
				l.recordItem(m.Items[0])
			}
			continue
		}
		if l.messages == nil {
			l.messages = make(map[string]message)
		}
		prev, exists := l.messages[m.ID]
		if !exists {
			prev = m
			prev.Items = nil
		}
		if prev.Status == "streaming" && len(prev.Items) == 0 {
			prev.Items = slices.Clone(m.Items)
			l.messages[m.ID] = prev
		}
	}
}

func (c *session) patch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title   *string
		Pinned  *bool
		Sandbox *string
	}
	if !decode(w, r, &in, 16<<10) {
		return
	}
	if in.Sandbox != nil && !validSandbox(*in.Sandbox) {
		fail(w, 400, "invalid sandbox")
		return
	}
	id := r.PathValue("id")
	if _, _, err := c.read(r.Context(), id, false); err != nil {
		rpcError(w, err)
		return
	}
	if in.Title != nil {
		*in.Title = strings.TrimSpace(*in.Title)
		if *in.Title == "" {
			fail(w, 400, "empty title")
			return
		}
		if err := c.call(r.Context(), "thread/name/set", object{"threadId": id, "name": *in.Title}, nil); err != nil {
			rpcError(w, err)
			return
		}
	}
	if in.Pinned != nil || in.Sandbox != nil {
		meta := c.store.metadata(id)
		if in.Pinned != nil {
			meta.Pinned = *in.Pinned
		}
		if in.Sandbox != nil {
			meta.Sandbox = *in.Sandbox
		}
		if err := c.store.setMeta(id, meta); err != nil {
			fail(w, 500, "cannot save thread settings")
			return
		}
	}
	c.mu.Lock()
	l := c.state(id)
	if in.Title != nil {
		l.summary.Title = *in.Title
	}
	if in.Pinned != nil {
		l.summary.Pinned = *in.Pinned
	}
	if in.Sandbox != nil {
		l.summary.Sandbox = *in.Sandbox
	}
	t := l.summary
	c.updated(l)
	c.mu.Unlock()
	respond(w, object{"thread": t})
}

func (c *session) archive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	remove := r.Method == "DELETE"
	var in struct{ Archived *bool }
	if !remove {
		if !decode(w, r, &in, 4096) {
			return
		}
		if in.Archived == nil {
			fail(w, 400, "missing archived")
			return
		}
	}
	t, _, err := c.read(r.Context(), id, false)
	if err != nil {
		rpcError(w, err)
		return
	}
	if t.Running {
		fail(w, 409, "interrupt the active turn first")
		return
	}
	archived := remove || *in.Archived
	method := "thread/archive"
	if remove && c.mock == nil {
		method = "thread/delete"
	} else if !archived {
		method = "thread/unarchive"
	}
	if err = c.call(r.Context(), method, object{"threadId": id}, nil); err != nil {
		rpcError(w, err)
		return
	}
	if remove {
		_ = c.store.setMeta(id, threadMeta{})
	}
	c.mu.Lock()
	l := c.state(id)
	if archived && c.viewing == id {
		c.viewing = ""
	}
	if remove {
		if !l.deleted {
			c.events.send("thread.deleted", object{"threadId": id})
		}
		*l = liveThread{deleted: true}
	} else {
		l.summary.Archived = archived
		l.loaded = false
		c.updated(l)
	}
	c.mu.Unlock()
	ok(w)
}
