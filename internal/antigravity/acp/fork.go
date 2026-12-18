package acp

import (
	"context"
	"errors"
	"strings"
)

func validSessionID(id string) bool {
	return id != "" && len(id) <= 256 && !strings.ContainsAny(id, "/\\\x00\r\n\t ") && id != "." && id != ".."
}

// ForkPoint references the adapter's visible suffix, never a client-provided
// ACP message ID. Keep is the number of those turns included in the fork.
type ForkPoint struct {
	Users     []string
	Keep      int
	expected  []replayTurn
	truncated bool
}

type forkMeta struct {
	JetBrains struct {
		Air struct {
			Fork struct {
				Version   int
				Inclusive bool
			}
		}
	}
}

type replayTurn struct {
	user, agentID string
	answered      bool
}
type forkReplay struct {
	turns   []replayTurn
	dropped bool
}

func (r *forkReplay) record(kind, id, typ, text string) {
	switch kind {
	case "user_message_chunk":
		if len(r.turns) == 0 || r.turns[len(r.turns)-1].answered {
			if len(r.turns) > HistoryMaxTurns {
				r.turns = r.turns[1:]
				r.dropped = true
			}
			r.turns = append(r.turns, replayTurn{})
		}
		t := &r.turns[len(r.turns)-1]
		if typ == "text" && len(t.user)+len(text) <= 64<<10 {
			t.user += text
		}
	case "agent_message_chunk", "agent_thought_chunk", "tool_call":
		if len(r.turns) == 0 {
			return
		}
		t := &r.turns[len(r.turns)-1]
		t.answered = true
		if kind == "agent_message_chunk" && id != "" && len(id) <= 512 {
			t.agentID = id
		}
	}
}

var errPoint = errors.New("cannot match the Antigravity fork point; refresh the conversation and retry")

func (r *forkReplay) resolve(p *ForkPoint) (string, error) {
	start := len(r.turns) - len(p.Users)
	if start < 0 || len(p.Users) == 0 || p.Keep < 0 || p.Keep > len(p.Users) {
		return "", errPoint
	}
	for i, user := range p.Users {
		if strings.TrimSpace(r.turns[start+i].user) != strings.TrimSpace(user) {
			return "", errPoint
		}
	}
	n := start + p.Keep
	p.expected = r.turns[:n]
	p.truncated = r.dropped
	if n == 0 && !r.dropped {
		return "", nil
	}
	if n <= 0 || r.turns[n-1].agentID == "" {
		return "", errPoint
	}
	return r.turns[n-1].agentID, nil
}

// Verify that a CLI that ignored the optional message selector did not
// silently copy the later turns. Both histories can be bounded suffixes.
func (p *ForkPoint) Matches(history []HistoryTurn) bool {
	if p.expected == nil || !p.truncated && len(history) > len(p.expected) || len(history) < p.Keep {
		return false
	}
	if len(p.expected) == 0 || len(history) == 0 {
		return len(p.expected) == len(history)
	}
	n := min(len(history), len(p.expected))
	for i := 1; i <= n; i++ {
		if strings.TrimSpace(p.expected[len(p.expected)-i].user) != strings.TrimSpace(history[len(history)-i].User) {
			return false
		}
	}
	return true
}

// A replay is needed only for a specific point. Keep an extra predecessor
// so the oldest visible turn of a paginated history isn't mistaken for turn 1.
func (cfg Config) Fork(ctx context.Context, id string, point *ForkPoint) (*Client, error) {
	if !validSessionID(id) {
		return nil, errors.New("invalid Antigravity session ID")
	}
	c, err := cfg.connect(ctx)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			c.Close()
		}
	}()
	params := map[string]any{"sessionId": id, "cwd": cfg.Workspace, "mcpServers": []any{}}
	if point != nil {
		if !c.canLoad {
			return nil, errors.New("Antigravity does not support ACP history replay")
		}
		replay := &forkReplay{}
		c.mu.Lock()
		c.sessionID, c.replay = id, replay
		c.mu.Unlock()
		if err := c.call(ctx, "session/load", params, nil); err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.replay = nil
		c.mu.Unlock()
		message, err := replay.resolve(point)
		if err != nil {
			return nil, err
		}
		if message == "" {
			// Before the first prompt there is no context to copy.
			c.Close()
			return cfg.Start(ctx)
		}
		if !c.canForkMessage {
			return nil, errors.New("update Antigravity CLI to fork from a specific message")
		}
		params["_meta"] = map[string]any{"jetbrains": map[string]any{"air": map[string]any{"fork": map[string]any{"version": 1, "messageId": message}}}}
	}
	if !c.canFork {
		return nil, errors.New("update Antigravity CLI to support ACP session/fork")
	}
	var result struct{ SessionID string }
	if err := c.call(ctx, "session/fork", params, &result); err != nil {
		return nil, err
	}
	if !validSessionID(result.SessionID) || result.SessionID == id {
		return nil, errors.New("Antigravity did not return an independent session")
	}
	if point != nil && c.canClose {
		// Do not leave the source locked for the lifetime of its branch.
		if err := c.call(ctx, "session/close", map[string]string{"sessionId": id}, nil); err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	c.sessionID = result.SessionID
	c.mu.Unlock()
	keep = true
	return c, nil
}
