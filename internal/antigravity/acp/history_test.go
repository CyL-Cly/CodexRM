package acp

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestACPResumeUsesOriginalSessionWithoutLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acp.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("Unix socket unavailable: %v", err)
	}
	defer ln.Close()
	fail := make(chan string, 1)
	release := make(chan struct{})
	defer close(release)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			fail <- "accept"
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		d, e := json.NewDecoder(c), json.NewEncoder(c)
		for _, method := range []string{"initialize", "session/resume"} {
			var msg rpcMessage
			if d.Decode(&msg) != nil || msg.Method != method {
				fail <- "wrong ACP method: " + msg.Method
				return
			}
			result := map[string]any{}
			if method == "initialize" {
				result = map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"sessionCapabilities": map[string]any{"resume": map[string]any{}}}}
			} else {
				var p struct {
					SessionID, Cwd string
					MCPServers     []any
				}
				if json.Unmarshal(msg.Params, &p) != nil || p.SessionID != "native-id" || p.Cwd != "/fixed" || p.MCPServers == nil {
					fail <- "wrong resume params"
					return
				}
			}
			if e.Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result}) != nil {
				fail <- "write"
				return
			}
		}
		fail <- ""
		<-release
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := (Config{Socket: path, Workspace: "/fixed"}).Resume(ctx, "native-id")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := <-fail; err != "" || c.SessionID() != "native-id" {
		t.Fatal("resume failed", err)
	}
}
