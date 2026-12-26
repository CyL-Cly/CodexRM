package agent

import (
	"context"
	"encoding/json"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/clipboard"
	"github.com/CyL-Cly/CodexRM/protocol"
)

// Clipboard frames are private to one authenticated LAN control stream. They
// never enter the RPC dispatcher, broadcast queue, or relay fallback path.
const clipboardFrame = "lan_clipboard"

type clipboardSubscription struct {
	id     string
	cancel context.CancelFunc
	writes chan string
}

func (s *clipboardSubscription) stop() {
	if s.cancel != nil {
		s.cancel()
		*s = clipboardSubscription{}
	}
}

// Only the direct read loop changes subscriptions. A fresh stream ID prevents
// replies in flight from reaching a later subscription on the same link.
func (s *clipboardSubscription) handle(a *Agent, d *directSession, lan bool, env protocol.Envelope, open func(context.Context) clipboard.Board) {
	if !lan || d.secureKey == nil || !a.directLive(d) || env.StreamID == "" || len(env.StreamID) > 64 {
		return
	}
	var msg struct {
		Op   string `json:"op"`
		Text string `json:"text"`
	}
	if len(env.Message) > 6*clipboard.MaxBytes+128 || json.Unmarshal(env.Message, &msg) != nil {
		return
	}
	switch msg.Op {
	case "start":
		if s.id == env.StreamID {
			return
		}
		s.stop()
		ctx, cancel := context.WithCancel(d.ctx)
		s.id, s.cancel, s.writes = env.StreamID, cancel, make(chan string, 1)
		go s.run(ctx, a, d, open)
	case "stop":
		if s.id == env.StreamID {
			s.stop()
		}
	case "set":
		if s.id != env.StreamID || !clipboard.Valid(msg.Text) {
			return
		}
		// Coalesce rapid copies without blocking unrelated RPCs.
		select {
		case <-s.writes:
		default:
		}
		s.writes <- msg.Text
	}
}

func (s clipboardSubscription) run(ctx context.Context, a *Agent, d *directSession, open func(context.Context) clipboard.Board) {
	board := open(ctx)
	if board == nil {
		return
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case text := <-s.writes:
			if ctx.Err() != nil || !a.directLive(d) {
				return
			}
			board.Write(ctx, text)
		case <-ticker.C:
			if !a.directLive(d) {
				return
			}
			text := board.Next(ctx)
			if ctx.Err() != nil {
				return
			}
			if clipboard.Valid(text) {
				frame := protocol.Envelope{Type: clipboardFrame, StreamID: s.id, Message: mustJSON(map[string]string{"op": "set", "text": text})}
				if d.send(frame) != nil {
					return
				}
			}
		}
	}
}
