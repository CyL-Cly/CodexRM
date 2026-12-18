package codexrm

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agyhistory"
)

// The RPC dispatcher serializes thread operations. Do not hold s.mu while
// waiting for an ACP process or a CLI command; other prompts can still stream.
func (s *appServer) releaseSession(ctx context.Context, t *thread) error {
	s.mu.Lock()
	if t.cancel != nil {
		s.mu.Unlock()
		return errors.New("stop the active Antigravity turn first")
	}
	a := t.agent
	t.agent = nil
	s.mu.Unlock()
	if a != nil {
		a.Close()
		if waiter, ok := a.(interface{ WaitClosed(context.Context) error }); ok {
			return waiter.WaitClosed(ctx)
		}
	}
	return nil
}

func (s *appServer) deleteThread(t *thread) (any, func(), error) {
	if s.backend.Delete == nil {
		return nil, nil, errors.New("Antigravity deletion is unavailable")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
	defer cancel()
	if err := s.releaseSession(ctx, t); err != nil {
		return nil, nil, err
	}
	if err := s.backend.Delete(ctx, t.sessionID); err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.threads, t.id)
	if err := s.annotate(t.id, func(a *annotation) { *a = annotation{} }); err != nil {
		// The native deletion cannot be rolled back. Keep the next save consistent.
		delete(s.annotations, t.id)
		log.Print("Antigravity conversation deleted but local metadata cleanup failed")
	}
	return map[string]any{}, func() { s.event("thread/deleted", map[string]any{"threadId": t.id}) }, nil
}

func branchPoint(turns []turn, req request) (*acp.ForkPoint, error) {
	before, last := req.Params.BeforeTurnID, req.Params.LastTurnID
	if before == "" && last == "" {
		return nil, nil
	}
	if before != "" && last != "" {
		return nil, errors.New("specify only one fork point")
	}
	point := &acp.ForkPoint{Keep: -1}
	for i, v := range turns {
		if before != "" && (v.ID == before || v.liveID == before) {
			point.Keep = i
		}
		if last != "" && (v.ID == last || v.liveID == last) {
			point.Keep = i + 1
		}
		text := ""
		for _, item := range v.Items {
			if item.Type != "userMessage" {
				continue
			}
			for _, part := range item.Content {
				if part.Type == "text" && !strings.HasPrefix(part.Text, attachmentMarker) {
					text = part.Text
					break
				}
			}
		}
		point.Users = append(point.Users, text)
	}
	if point.Keep < 0 {
		return nil, errors.New("Antigravity fork point not found; refresh history")
	}
	return point, nil
}

func (s *appServer) forkThread(t *thread, req request) (any, func(), error) {
	if s.backend.Fork == nil {
		return nil, nil, errors.New("Antigravity forking is unavailable")
	}
	p := req.Params
	if p.Cwd != "" && p.Cwd != s.workspace || p.ModelProvider != "" && p.ModelProvider != defaultModel {
		return nil, nil, errors.New("Antigravity forks use the original workspace and provider")
	}
	s.mu.Lock()
	active, full := t.cancel != nil, len(s.threads) >= 2048
	turns, model, effort, name := t.turns, t.model, t.effort, t.name
	s.mu.Unlock()
	if active {
		return nil, nil, errors.New("stop the active Antigravity turn first")
	}
	if full {
		return nil, nil, errors.New("Antigravity history limit reached")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 45*time.Second)
	defer cancel()
	// Don't refresh an already visible live turn into a different disk ID.
	if len(turns) == 0 && (p.BeforeTurnID != "" || p.LastTurnID != "") {
		read := req
		read.Method = "thread/turns/list"
		if _, err := s.prepareThread(read); err != nil {
			return nil, nil, err
		}
		turns = t.turns
	}
	point, err := branchPoint(turns, req)
	if err != nil {
		return nil, nil, err
	}
	if point != nil {
		if err := s.releaseSession(ctx, t); err != nil {
			return nil, nil, err
		}
	}
	if err := s.makeRoom(); err != nil {
		return nil, nil, err
	}
	a, err := s.backend.Fork(ctx, t.sessionID, point)
	if err != nil {
		return nil, nil, err
	}
	if a == nil {
		return nil, nil, errors.New("missing Antigravity branch")
	}
	keep := false
	defer func() {
		if !keep {
			a.Close()
		}
	}()
	id := a.SessionID()
	s.mu.Lock()
	exists := s.threads[historyID(id)] != nil
	s.mu.Unlock()
	if id == "" || id == t.sessionID || exists {
		return nil, nil, errors.New("Antigravity did not create a new conversation")
	}
	model, effort, err = applySelection(ctx, a, req, model, effort)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	child := &thread{id: historyID(id), sessionID: id, parent: t.id, model: model, effort: effort, name: limitedTitle("分支 · "+name, 256), agent: a, lastUsed: now, createdAt: now.Unix(), updatedAt: now.Unix(), local: true}
	// session/fork does not replay the copied history. Read the new native
	// session so all turn IDs and pagination belong to the child.
	var history []acp.HistoryTurn
	if s.backend.Read != nil {
		// The ACP reply can arrive just before the worker sees the new DB.
		for attempt := 0; ; attempt++ {
			history, err = s.backend.Read(ctx, id)
			if err == nil && (point == nil || point.Matches(history)) {
				break
			}
			if attempt == 3 || err != nil && !errors.Is(err, agyhistory.ErrNotFound) {
				return nil, nil, errors.New("cannot verify new Antigravity branch history; refresh the conversation list before retrying")
			}
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(100 * time.Millisecond << attempt):
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return nil, nil, s.ctx.Err()
	}
	if err := s.annotate(child.id, func(a *annotation) { *a = annotation{Parent: t.id, Title: child.name, Model: model, Effort: effort} }); err != nil {
		return nil, nil, err
	}
	s.setHistory(child, history)
	s.threads[child.id] = child
	keep = true
	out := s.threadReply(child, !p.ExcludeTurns)
	return out, func() { s.event("thread/started", map[string]any{"thread": out["thread"]}) }, nil
}
