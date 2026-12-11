package acp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"
)

func TestOnlyPublicThoughtAndTextAreCollected(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	_ = right.SetDeadline(time.Now().Add(3 * time.Second))
	c := newClient(left, true, nil)
	defer c.Close()
	c.mu.Lock()
	c.sessionID = "session"
	c.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		enc, dec := json.NewEncoder(right), json.NewDecoder(right)
		var req rpcMessage
		if err := dec.Decode(&req); err != nil {
			done <- err
			return
		}
		notify := func(session, kind, text string) error {
			return enc.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
				"sessionId": session, "update": map[string]any{"sessionUpdate": kind, "content": map[string]string{"type": "text", "text": text}},
			}})
		}
		for _, v := range [][3]string{{"session", "agent_thought_chunk", "Visible "}, {"other", "agent_thought_chunk", "wrong session"}, {"session", "tool_call_update", "private output"}, {"session", "agent_thought_chunk", "summary"}, {"session", "agent_message_chunk", "answer"}} {
			if err := notify(v[0], v[1], v[2]); err != nil {
				done <- err
				return
			}
		}
		err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]string{"stopReason": "end_turn"}})
		if err == nil {
			err = notify("session", "agent_message_chunk", "late background output")
		}
		done <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result, err := c.Prompt(ctx, "hello")
	if err != nil || result.Text != "answer" || result.Summary != "Visible summary" {
		t.Fatalf("got %+v, %v", result, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPermissionThenCancel(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	_ = right.SetDeadline(time.Now().Add(3 * time.Second))
	c := newClient(left, true, nil)
	defer c.Close()
	c.mu.Lock()
	c.sessionID = "s"
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ended := make(chan error, 1)
	go func() { _, err := c.Prompt(ctx, "hello"); ended <- err }()
	dec, enc := json.NewDecoder(right), json.NewEncoder(right)
	var prompt rpcMessage
	if err := dec.Decode(&prompt); err != nil {
		t.Fatal(err)
	}
	if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": "permission", "method": "session/request_permission", "params": map[string]any{
		"sessionId": "s", "options": []map[string]string{{"kind": "reject_once", "optionId": "no"}, {"kind": "allow_once", "optionId": "yes"}},
	}}); err != nil {
		t.Fatal(err)
	}
	var response rpcMessage
	if err := dec.Decode(&response); err != nil {
		t.Fatal(err)
	}
	var outcome struct {
		Outcome struct {
			ID string `json:"optionId"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(response.Result, &outcome); err != nil || outcome.Outcome.ID != "yes" {
		t.Fatalf("permission response: %+v", response)
	}
	cancel()
	var notification rpcMessage
	if err := dec.Decode(&notification); err != nil || notification.Method != "session/cancel" {
		t.Fatalf("cancel notification: %+v, %v", notification, err)
	}
	if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": prompt.ID, "result": map[string]string{"stopReason": "cancelled"}}); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; !errors.Is(err, context.Canceled) || c.Closed() {
		t.Fatalf("cancelled prompt should leave the agent open: %v", err)
	}
}

func TestPromptStreamReportsPublicProgressBeforeTurnEnds(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	_ = right.SetDeadline(time.Now().Add(3 * time.Second))
	c := newClient(left, false, nil)
	defer c.Close()
	c.mu.Lock()
	c.sessionID = "s"
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	updates := make(chan Result, 8)
	done := make(chan Result, 1)
	go func() {
		result, err := c.PromptStream(ctx, "question", func(r Result) { updates <- r })
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	dec, enc := json.NewDecoder(right), json.NewEncoder(right)
	var req rpcMessage
	if err := dec.Decode(&req); err != nil {
		t.Fatal(err)
	}
	notify := func(kind, text string) {
		t.Helper()
		if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
			"sessionId": "s", "update": map[string]any{"sessionUpdate": kind, "content": map[string]string{"type": "text", "text": text}},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	notify("agent_thought_chunk", "thought")
	notify("tool_call_update", "private tool output")
	notify("agent_message_chunk", "first\n\n")
	select {
	case r := <-updates:
		if r.Text != "first\n\n" || r.Summary != "thought" {
			t.Fatalf("bad progress: %+v", r)
		}
	case <-ctx.Done():
		t.Fatal("progress was not delivered before the final RPC")
	}
	notify("agent_message_chunk", "second")
	if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]string{"stopReason": "end_turn"}}); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.Text != "first\n\nsecond" || r.Summary != "thought" || r.StopReason != "end_turn" {
		t.Fatalf("bad final result: %+v", r)
	}
}

func TestPromptContentWire(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	_ = right.SetDeadline(time.Now().Add(3 * time.Second))
	c := newClient(left, false, nil)
	defer c.Close()
	caption := "Read both"
	content := []ContentBlock{
		{Type: "text", Text: &caption},
		{Type: "image", MimeType: "image/png", Data: []byte{1, 2, 3}},
		{Type: "resource_link", URI: "file:///run/inbox/report.txt", Name: "报告.txt", Size: 42, MimeType: "text/plain"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := c.PromptContent(ctx, content, nil); !errors.Is(err, ErrImageUnsupported) {
		t.Fatalf("missing capability handling: %v", err)
	}
	c.imagePrompts = true
	c.sessionID = "media"
	wire := make(chan rpcMessage, 1)
	go func() {
		var req rpcMessage
		_ = json.NewDecoder(right).Decode(&req)
		wire <- req
		_ = json.NewEncoder(right).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]string{"stopReason": "end_turn"}})
	}()
	if _, err := c.PromptContent(ctx, content, nil); err != nil {
		t.Fatal(err)
	}
	req := <-wire
	var params struct {
		SessionID string           `json:"sessionId"`
		Prompt    []map[string]any `json:"prompt"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil || req.Method != "session/prompt" || params.SessionID != "media" || len(params.Prompt) != 3 {
		t.Fatalf("invalid media prompt: %+v %s", req, req.Params)
	}
	if params.Prompt[0]["text"] != caption || params.Prompt[1]["type"] != "image" || params.Prompt[1]["mimeType"] != "image/png" || params.Prompt[1]["data"] != "AQID" ||
		params.Prompt[2]["type"] != "resource_link" || params.Prompt[2]["uri"] != content[2].URI || params.Prompt[2]["name"] != "报告.txt" || params.Prompt[2]["size"] != float64(42) {
		t.Fatalf("bad wire content: %+v", params.Prompt)
	}
}
