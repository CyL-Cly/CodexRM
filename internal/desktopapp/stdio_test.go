package desktopapp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Exercise Launch, Initialize and process shutdown without invoking an installed CLI.
func TestMain(m *testing.M) {
	if len(os.Args) > 3 && os.Args[len(os.Args)-3] == "app-server" && os.Args[len(os.Args)-1] == "stdio://" {
		reader := json.NewDecoder(os.Stdin)
		writer := json.NewEncoder(os.Stdout)
		for {
			var req struct {
				ID     json.RawMessage
				Method string
			}
			if reader.Decode(&req) != nil {
				return
			}
			if req.Method == "initialize" {
				if writer.Encode(object{"id": req.ID, "result": object{"userAgent": "test-cli/1.2.3"}}) != nil {
					return
				}
			}
		}
	}
	os.Exit(m.Run())
}

func TestManagedStdioRestart(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	s := server{ctx: ctx, opts: Options{Cwd: dir, ConfigPath: filepath.Join(dir, "isolated-settings.json"), CodexPath: exe, StateDir: dir}, store: openStore(dir, false)}
	if err := s.configure(); err != nil {
		t.Fatal(err)
	}
	if s.relay().State != "unconfigured" || s.host.Configured() {
		t.Fatal("fresh desktop unexpectedly configured")
	}
	defer s.stopCodex()
	if err := s.restart(); err != nil {
		t.Fatal(err)
	}
	first, info := s.current()
	if first == nil || !info.Found || info.Status != "ready" || info.Version != "1.2.3" {
		t.Fatal("failed stdio initialization")
	}
	if err := s.restart(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first.client.Done():
	case <-time.After(4 * time.Second):
		t.Fatal("previous app-server not stopped")
	}
	second, _ := s.current()
	if second == nil || second == first {
		t.Fatal("missing new session")
	}
	stop()
	s.stopCodex()
	select {
	case <-second.client.Done():
	case <-time.After(4 * time.Second):
		t.Fatal("app-server not closed")
	}
}

func TestActivityHistory(t *testing.T) {
	var raw rpcThread
	err := json.Unmarshal([]byte(`{"id":"t","turns":[{"id":"a","status":"completed","items":[
 {"type":"userMessage","id":"u","content":[{"type":"text","text":"please check"}]},
 {"type":"reasoning","id":"r","summary":["testing"]},
 {"type":"commandExecution","id":"c","command":"example","exitCode":0,"aggregatedOutput":"success"},
 {"type":"fileChange","id":"f","changes":[{"path":"a.txt","diff":"@@ -1 +1 @@\n-old\n+new\n"}]},
 {"type":"agentMessage","id":"m","text":"done"}
 ]}]}`), &raw)
	if err != nil {
		t.Fatal(err)
	}
	messages := history(raw.Turns, thread{})
	if len(messages) != 2 || len(messages[1].Items) != 3 || messages[1].Items[0].Kind != "reasoning" || messages[1].Items[0].Output != "testing" || messages[1].Items[1].Output != "success" || changesSummary(messages)["additions"] != 1 {
		t.Fatal("activity mapping")
	}
}
