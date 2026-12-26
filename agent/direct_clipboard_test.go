package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/clipboard"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
)

type testClipboard struct {
	copies, writes chan string
}

func (b testClipboard) Next(context.Context) string {
	select {
	case text := <-b.copies:
		return text
	default:
		return ""
	}
}

func (b testClipboard) Write(_ context.Context, text string) { b.writes <- text }

func TestClipboardRequiresAuthenticatedLiveLANSubscription(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := &directSession{client: "phone", ctx: ctx, cancel: cancel, persistent: true, active: true, out: make(chan []byte, 2)}
	a := &Agent{direct: map[string]*directSession{d.client: d}}
	board := testClipboard{make(chan string, 1), make(chan string, 4)}
	opened := make(chan context.Context, 2)
	var sub clipboardSubscription
	defer sub.stop()
	send := func(lan bool, id, op, text string) {
		env := protocol.Envelope{Type: clipboardFrame, StreamID: id, Message: mustJSON(map[string]string{"op": op, "text": text})}
		sub.handle(a, d, lan, env, func(ctx context.Context) clipboard.Board {
			opened <- ctx
			return board
		})
	}

	send(true, "unpaired", "start", "")
	d.secureKey = &securechannel.Key{}
	send(false, "public", "start", "")
	if sub.id != "" {
		t.Fatal("enabled clipboard outside authenticated LAN")
	}
	send(true, "one", "set", "before")
	send(true, "one", "start", "")
	var watch context.Context
	select {
	case watch = <-opened:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not start")
	}
	send(true, "one", "start", "")
	send(true, "old", "stop", "")
	send(true, "old", "set", "stale")
	send(false, "one", "set", "public")
	send(true, "one", "set", strings.Repeat("字", clipboard.MaxBytes/3+1))
	send(true, "one", "set", "a\x00b")
	if len(sub.writes) != 0 || len(board.writes) != 0 || watch.Err() != nil {
		t.Fatal("incorrect subscription or invalid write")
	}
	send(true, "one", "set", " 手机\n")
	select {
	case text := <-board.writes:
		if text != " 手机\n" {
			t.Fatal("phone copy was changed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no write")
	}

	board.copies <- " 电脑\n"
	select {
	case frame := <-d.out:
		var env protocol.Envelope
		var msg struct{ Op, Text string }
		if json.Unmarshal(frame, &env) != nil || env.Type != clipboardFrame || env.StreamID != "one" ||
			json.Unmarshal(env.Message, &msg) != nil || msg.Op != "set" || msg.Text != " 电脑\n" {
			t.Fatal("desktop copy did not use the private subscription")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no desktop copy")
	}
	send(true, "one", "stop", "")
	send(true, "one", "set", "after")
	if watch.Err() == nil || sub.id != "" || len(board.writes) != 0 {
		t.Fatal("watcher still active after stop")
	}
	send(true, "two", "start", "")
	select {
	case watch = <-opened:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not restart")
	}
	cancel()
	if watch.Err() == nil {
		t.Fatal("watcher survived session cancellation")
	}
	sub.stop()
	send(true, "dead", "start", "")
	if sub.id != "" {
		t.Fatal("dead session subscribed")
	}
}
