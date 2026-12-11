package acp

import (
	"context"
	"errors"
	"strings"
	"time"
)

const HistoryMaxTurns = 128

type SessionInfo struct {
	ID        string    `json:"sessionId"`
	Cwd       string    `json:"cwd"`
	Title     string    `json:"title"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type HistoryTurn struct{ StepID, User, Assistant string }

// Resume only reattaches to the existing native context; history is read from
// files independently. Never create a new session if reattachment fails.
func (cfg Config) Resume(ctx context.Context, id string) (*Client, error) {
	if id == "" || len(id) > 256 || strings.ContainsAny(id, "/\\\x00\r\n\t ") || id == "." || id == ".." {
		return nil, errors.New("invalid Antigravity session ID")
	}
	c, err := cfg.connect(ctx)
	if err != nil {
		return nil, err
	}
	if !c.canResume {
		c.Close()
		return nil, errors.New("Antigravity does not support ACP session/resume")
	}
	c.mu.Lock()
	c.sessionID = id
	c.mu.Unlock()
	if err := c.call(ctx, "session/resume", map[string]any{"sessionId": id, "cwd": cfg.Workspace, "mcpServers": []any{}}, nil); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}
