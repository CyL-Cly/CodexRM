package codexrm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
)

const catalogTTL = 5 * time.Second

// Use a stable public ID without depending on the syntax of backend session IDs.
func historyID(sessionID string) string {
	key := sha256.Sum256([]byte(sessionID))
	return "thread_acp_" + hex.EncodeToString(key[:16])
}

type annotation struct {
	Parent   string `json:"forkedFromId,omitempty"`
	Title    string `json:"title,omitempty"`
	Archived bool   `json:"archived,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

func (s *appServer) annotationPath() string {
	return filepath.Join(s.workspace, ".codexrm-thread-metadata.json")
}

func (s *appServer) readAnnotations() error {
	s.annotations = map[string]annotation{}
	data, err := os.ReadFile(s.annotationPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(data) > 2<<20 || json.Unmarshal(data, &s.annotations) != nil || s.annotations == nil {
		return errors.New("invalid Antigravity adapter history metadata")
	}
	return nil
}

// Save only local conversation metadata, not chat contents.
// The app-server dispatcher holds s.mu.
func (s *appServer) annotate(id string, update func(*annotation)) error {
	prev, found := s.annotations[id]
	a := prev
	update(&a)
	if a == (annotation{}) {
		delete(s.annotations, id)
	} else {
		s.annotations[id] = a
	}
	rollback := func() {
		if found {
			s.annotations[id] = prev
		} else {
			delete(s.annotations, id)
		}
	}
	if len(s.annotations) > 4096 {
		rollback()
		return errors.New("Antigravity adapter history metadata limit exceeded")
	}
	tmp, err := os.CreateTemp(s.workspace, ".codexrm-metadata-*")
	if err != nil {
		rollback()
		return errors.New("could not persist Antigravity history metadata")
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(s.annotations)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.annotationPath())
	}
	if err != nil {
		rollback()
		return errors.New("could not persist Antigravity history metadata")
	}
	return nil
}

func limitedTitle(title string, n int) string {
	title = strings.TrimSpace(title)
	if len(title) <= n {
		return title
	}
	for n > 0 && !utf8.RuneStart(title[n]) {
		n--
	}
	return title[:n]
}

func (s *appServer) refreshCatalog() error {
	if s.backend.List == nil {
		return nil
	}
	s.mu.Lock()
	if time.Since(s.catalogAt) < catalogTTL {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, 12*time.Second)
	defer cancel()
	entries, err := s.backend.List(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.catalogAt = time.Now()
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		id := historyID(entry.ID)
		if entry.Empty && s.annotations[id].Parent == "" {
			continue
		}
		seen[id] = true
		t := s.threads[id]
		if t == nil {
			a := s.annotations[id]
			t = &thread{id: id, sessionID: entry.ID, parent: a.Parent, model: a.Model, effort: a.Effort}
			s.threads[id] = t
		}
		t.local = false // known to the native file catalog
		stamp := entry.UpdatedAt.Unix()
		if entry.UpdatedAt.IsZero() {
			stamp = 0
		}
		if t.createdAt == 0 {
			t.createdAt = stamp
		}
		if t.cancel == nil && stamp > t.updatedAt {
			t.updatedAt = stamp
		}
		if !t.fileUpdatedAt.Equal(entry.UpdatedAt) {
			t.fileUpdatedAt = entry.UpdatedAt
			t.historyAt = time.Time{}
		}
		a := s.annotations[id]
		if a.Title != "" {
			t.name = a.Title
		} else if title := limitedTitle(entry.Title, 256); title != "" {
			t.name = title
		} else if t.name == "" {
			t.name = "Antigravity"
		}
		t.archived = a.Archived
	}
	for id, t := range s.threads {
		if !seen[id] && !t.local && t.cancel == nil && (t.agent == nil || t.agent.Closed()) {
			delete(s.threads, id)
		}
	}
	return nil
}

func (s *appServer) listThreads(req request) (any, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := []map[string]any{}
	p := req.Params
	for _, t := range s.threads {
		if t.archived == p.Archived && (p.Cwd == "" || p.Cwd == s.workspace) {
			data = append(data, s.snapshot(t, false))
		}
	}
	sort.Slice(data, func(i, j int) bool {
		a, b := data[i]["updatedAt"].(int64), data[j]["updatedAt"].(int64)
		if a == b {
			return data[i]["id"].(string) < data[j]["id"].(string)
		}
		if p.SortDirection == "asc" {
			return a < b
		}
		return a > b
	})
	offset, err := strconv.Atoi(p.Cursor)
	if p.Cursor != "" && (err != nil || offset < 0) {
		return nil, nil, errors.New("invalid Antigravity history cursor")
	}
	offset = min(offset, len(data))
	limit := p.Limit
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	end := min(offset+limit, len(data))
	var next any
	if end < len(data) {
		next = strconv.Itoa(end)
	}
	return map[string]any{"data": data[offset:end], "nextCursor": next}, nil, nil
}

// Session sockets consume a service process. Evict only an idle connection;
// even when it is evicted, history remains available from the source file.
func (s *appServer) makeRoom() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	var oldest *thread
	for _, t := range s.threads {
		if t.agent == nil {
			continue
		}
		if t.cancel == nil && t.agent.Closed() {
			t.agent = nil
			t.turns = nil
			t.historyAt = time.Time{}
			continue
		}
		n++
		if t.cancel == nil && (oldest == nil || t.lastUsed.Before(oldest.lastUsed)) {
			oldest = t
		}
	}
	if n < maxLoaded {
		return nil
	}
	if oldest == nil {
		return errors.New("all Antigravity sessions are busy; try again when a turn finishes")
	}
	oldest.agent.Close()
	oldest.agent = nil
	oldest.turns = nil
	oldest.historyAt = time.Time{}
	return nil
}

func (s *appServer) prepareThread(req request) (*thread, error) {
	id := req.Params.ThreadID
	if id == "" {
		return nil, errors.New("Antigravity thread ID is required")
	}
	s.mu.Lock()
	t := s.threads[id]
	s.mu.Unlock()
	if t == nil {
		// Refresh at most once per catalog TTL even for unknown, user-supplied IDs.
		if err := s.refreshCatalog(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		t = s.threads[id]
		s.mu.Unlock()
	}
	if t == nil {
		return nil, errors.New("Antigravity conversation not found in the configured workspace")
	}
	write := req.Method == "turn/start" || (req.Method == "thread/resume" && req.hasSelection())
	view := req.Method == "thread/turns/list" || (req.Method == "thread/read" && req.Params.IncludeTurns)
	if !write && !view {
		// CodexRM's thread/resume opens the UI; its paged turn list is separate.
		return t, nil
	}
	s.mu.Lock()
	t.lastUsed = time.Now()
	if write && t.archived {
		s.mu.Unlock()
		return nil, errors.New("unarchive the Antigravity conversation before continuing")
	}
	if t.cancel != nil || (write && t.agent != nil && !t.agent.Closed()) {
		s.mu.Unlock()
		return t, nil // preserve the live stream and its IDs
	}
	if t.agent != nil && t.agent.Closed() {
		t.agent = nil
		t.historyAt = time.Time{}
	}
	local := t.local
	hasLive := t.agent != nil
	// Disk history is text-only; keep attachment references while the live session is loaded.
	read := !(hasLive && hasImageTurns(t.turns)) && s.backend.Read != nil && (!local || len(t.turns) != 0) && (write || time.Since(t.historyAt) >= catalogTTL)
	s.mu.Unlock()
	if read {
		ctx, cancel := context.WithTimeout(s.ctx, 12*time.Second)
		history, err := s.backend.Read(ctx, t.sessionID)
		cancel()
		if err != nil {
			if hasLive && !write {
				return t, nil
			}
			return nil, err
		}
		s.mu.Lock()
		// ACP can emit completion before agy flushes the newest turn.
		// Do not replace a more complete live view with an older snapshot.
		if !hasLive || coversLiveTail(t, history) {
			s.setHistory(t, history)
		}
		s.mu.Unlock()
	}
	if !write {
		return t, nil
	}
	if s.backend.Resume == nil {
		return nil, errors.New("Antigravity cannot resume the existing session")
	}
	if err := s.makeRoom(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, 25*time.Second)
	defer cancel()
	a, err := s.backend.Resume(ctx, t.sessionID)
	if err != nil || a == nil {
		return nil, errors.New("could not resume the original Antigravity conversation")
	}
	if a.SessionID() != t.sessionID || s.ctx.Err() != nil {
		a.Close()
		return nil, errors.New("could not resume the original Antigravity conversation")
	}
	s.mu.Lock()
	t.agent = a
	s.mu.Unlock()
	return t, nil
}

// Called with s.mu held. Bound disk snapshots separately from live sessions.
func (s *appServer) setHistory(t *thread, history []acp.HistoryTurn) {
	t.historyAt = time.Now()
	n := 0
	var oldest *thread
	for _, other := range s.threads {
		if other == t || other.agent != nil || other.cancel != nil || len(other.turns) == 0 {
			continue
		}
		n++
		if oldest == nil || other.lastUsed.Before(oldest.lastUsed) {
			oldest = other
		}
	}
	if n >= maxLoaded && oldest != nil {
		oldest.historyAt = time.Time{}
		oldest.turns = nil
	}
	previous := t.turns
	t.turns = make([]turn, 0, len(history))
	for i, h := range history {
		key := h.StepID
		if key == "" {
			key = strconv.Itoa(i)
		}
		id := t.id + "_history_" + key
		v := turn{ID: id, Status: "completed", Items: []item{}}
		if h.User != "" {
			v.Items = append(v.Items, item{ID: id + "_user", Type: "userMessage", Content: []input{{Type: "text", Text: h.User}}})
		}
		if h.Assistant != "" {
			v.Items = append(v.Items, item{ID: id + "_agent", Type: "agentMessage", Text: h.Assistant})
		}
		// A background history refresh may race the user's branch action.
		// Accept an old live ID only for an exact matching turn at the same
		// position from the tail, or a previously associated stable step.
		if j := len(previous) - len(history) + i; j >= 0 {
			old := previous[j]
			if old.ID == id {
				v.liveID = old.liveID
			} else if strings.HasPrefix(old.ID, "turn_") && len(old.Items) == 2 && len(old.Items[0].Content) == 1 && old.Items[0].Content[0].Text == h.User && strings.TrimSpace(old.Items[1].Text) == h.Assistant {
				v.liveID = old.ID
			}
		}
		t.turns = append(t.turns, v)
		if t.preview == "" {
			t.preview = limitedTitle(h.User, 256)
		}
	}
}

func coversLiveTail(t *thread, history []acp.HistoryTurn) bool {
	if len(t.turns) == 0 {
		return true
	}
	last := t.turns[len(t.turns)-1]
	if strings.Contains(last.ID, "_history_") {
		return true
	}
	if len(history) == 0 || len(last.Items) == 0 || len(last.Items[0].Content) == 0 {
		return false
	}
	disk := history[len(history)-1]
	return disk.User == strings.TrimSpace(last.Items[0].Content[0].Text) && (len(last.Items) == 1 || disk.Assistant == strings.TrimSpace(last.Items[1].Text))
}
