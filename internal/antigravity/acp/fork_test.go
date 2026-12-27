package acp

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestForkPointReplay(t *testing.T) {
	r := &forkReplay{}
	r.record("user_message_chunk", "u1", "text", "first")
	r.record("agent_message_chunk", "m1", "text", "reply")
	r.record("user_message_chunk", "u2", "text", "second")
	r.record("agent_message_chunk", "m2", "text", "reply")
	p := &ForkPoint{Users: []string{"first", "second"}}
	if id, err := r.resolve(p); err != nil || id != "" || !p.Matches(nil) {
		t.Fatal("expected an empty branch", id, err)
	}
	p.Users = []string{"second"}
	if id, err := r.resolve(p); err != nil || id != "m1" || !p.Matches([]HistoryTurn{{User: "first"}}) {
		t.Fatal("missing predecessor", id, err)
	}
	if p.Matches([]HistoryTurn{{User: "first"}, {User: "first"}}) {
		t.Fatal("accepted extra copied turns")
	}
	p.Users = []string{"wrong"}
	if _, err := r.resolve(p); err == nil {
		t.Fatal("accepted stale history")
	}
	r.turns[0].agentID = ""
	p.Users = []string{"second"}
	if _, err := r.resolve(p); err == nil {
		t.Fatal("missing point fell back to a full fork")
	}
}

func TestNativeForkACP(t *testing.T) {
	for _, mode := range []string{"full", "point", "same", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a.sock")
			ln, err := net.Listen("unix", path)
			if err != nil {
				t.Skip(err)
			}
			defer ln.Close()
			done := make(chan error, 1)
			release := make(chan struct{})
			defer close(release)
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					done <- err
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(4 * time.Second))
				dec, enc := json.NewDecoder(conn), json.NewEncoder(conn)
				methods := []string{"initialize", "session/fork"}
				if mode == "point" {
					methods = []string{"initialize", "session/load", "session/fork", "session/close"}
				}
				if mode == "unsupported" {
					methods = methods[:1]
				}
				for _, method := range methods {
					var msg rpcMessage
					if err := dec.Decode(&msg); err != nil {
						done <- err
						return
					}
					if msg.Method != method {
						t.Errorf("got %s want %s", msg.Method, method)
					}
					var result any = map[string]any{}
					switch method {
					case "initialize":
						caps := map[string]any{"close": map[string]any{}}
						if mode != "unsupported" {
							caps["fork"] = map[string]any{}
						}
						result = map[string]any{"protocolVersion": 1, "agentInfo": map[string]string{"name": "Antigravity ACP Server"}, "agentCapabilities": map[string]any{"loadSession": true, "sessionCapabilities": caps}}
					case "session/load":
						for _, v := range [][3]string{{"user_message_chunk", "u1", "first"}, {"agent_message_chunk", "native-1", "ok"}, {"user_message_chunk", "u2", "second"}, {"agent_message_chunk", "native-2", "ok"}} {
							enc.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "source", "update": map[string]any{"sessionUpdate": v[0], "messageId": v[1], "content": map[string]string{"type": "text", "text": v[2]}}}})
						}
					case "session/fork":
						var p struct {
							SessionID, Cwd string
							MCPServers     []any
						}
						if json.Unmarshal(msg.Params, &p) != nil || p.SessionID != "source" || p.Cwd != "/fixed" || p.MCPServers == nil {
							t.Error("incorrect source or workspace")
						}
						if strings.Contains(string(msg.Params), `"jetbrains":{"air":{"fork":{"messageId":"native-1","version":1}}}`) != (mode == "point") {
							t.Errorf("bad point %s", msg.Params)
						}
						id := "new"
						if mode == "same" {
							id = "source"
						}
						result = map[string]string{"sessionId": id}
					}
					if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result}); err != nil {
						done <- err
						return
					}
				}
				done <- nil
				<-release
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var p *ForkPoint
			if mode == "point" {
				p = &ForkPoint{Users: []string{"first", "second"}, Keep: 1}
			}
			c, err := (Config{Socket: path, Workspace: "/fixed"}).Fork(ctx, "source", p)
			if serverErr := <-done; serverErr != nil {
				t.Fatal(serverErr)
			}
			if mode == "unsupported" || mode == "same" {
				if err == nil {
					t.Fatal("unsafe fork accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if c.SessionID() != "new" {
				t.Fatal("wrong fork ID")
			}
		})
	}
}
