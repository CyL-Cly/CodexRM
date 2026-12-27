package codexrm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agyhistory"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agyquota"
	"github.com/CyL-Cly/CodexRM/server"
	"github.com/gorilla/websocket"
)

type fakeSession struct {
	closed   atomic.Bool
	id       string
	model    string
	effort   byte
	textOnly bool
}

func (f *fakeSession) SessionID() string { return f.id }

func (f *fakeSession) Models() acp.ModelState {
	model, effort := f.model, f.effort
	if model == "" {
		model, effort = "neon", 'h'
	}
	return acp.ModelState{CurrentModel: model, CurrentEffort: effort, Choices: []acp.ModelChoice{
		{ID: "neon", Name: "Neon", Efforts: "he", EffortsKnown: true},
		{ID: "carbon", Name: "Carbon", Efforts: "lmx", EffortsKnown: true},
	}}
}
func (f *fakeSession) SelectModel(_ context.Context, model string, effort byte) error {
	for _, choice := range f.Models().Choices {
		if choice.ID != model {
			continue
		}
		if effort == 0 {
			effort = choice.Efforts[0]
		}
		if !strings.ContainsRune(choice.Efforts, rune(effort)) {
			return acp.ErrEffortUnavailable
		}
		f.model, f.effort = model, effort
		return nil
	}
	return acp.ErrModelUnavailable
}

func (f *fakeSession) Closed() bool         { return f.closed.Load() }
func (f *fakeSession) Close()               { f.closed.Store(true) }
func (f *fakeSession) SupportsImages() bool { return !f.textOnly }
func (f *fakeSession) PromptContent(ctx context.Context, content []acp.ContentBlock, update func(acp.Result)) (acp.Result, error) {
	var prompt string
	for _, b := range content {
		switch b.Type {
		case "text":
			prompt += *b.Text
		case "image":
			prompt += " [" + b.MimeType + ":" + base64.StdEncoding.EncodeToString(b.Data) + "]"
		}
	}
	update(acp.Result{Text: "ACP: "})
	if prompt == "interrupt" {
		<-ctx.Done()
		return acp.Result{}, ctx.Err()
	}
	return acp.Result{Text: "ACP: " + prompt, StopReason: "end_turn"}, nil
}
func fakeStart(context.Context) (Session, error) { return &fakeSession{id: randomID("session_")}, nil }

func TestLocalAdapterAuthentication(t *testing.T) {
	s, err := newAppServer(t.TempDir(), "", Backend{Start: fakeStart})
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	c, res, err := websocket.DefaultDialer.Dial(s.url(), nil)
	if c != nil {
		c.Close()
	}
	if err == nil || res == nil || res.StatusCode != 401 {
		t.Fatal("unauthenticated adapter access was not refused")
	}
	if res != nil {
		res.Body.Close()
	}
}

func TestSecureRelayEndToEnd(t *testing.T) {
	webDir := os.Getenv("CODEXRM_TEST_WEB_DIR")
	if webDir == "" {
		webDir = filepath.Join("..", "..", "..", "web")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is required for the official web client's secure-relay module")
	}
	relay, err := server.New(server.Config{DataDir: t.TempDir(), RequireSecureClients: true})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(relay.Handler())
	defer func() { relay.Close(); h.Close() }()
	var started atomic.Int32
	start := func(ctx context.Context) (Session, error) {
		started.Add(1)
		if socket := os.Getenv("CODEXRM_TEST_AGY_SOCKET"); socket != "" {
			cfg := acp.Config{Socket: socket, Workspace: os.Getenv("CODEXRM_TEST_AGY_WORKSPACE"), SkipPermissions: true}
			return cfg.Start(ctx)
		}
		return fakeStart(ctx)
	}
	backend := Backend{Start: start}
	if os.Getenv("CODEXRM_TEST_AGY_SOCKET") == "" {
		backend.ModelCatalog = fakeModelCatalog
		backend.Quota = func(ctx context.Context) (agyquota.Snapshot, error) {
			select {
			case <-ctx.Done():
				return agyquota.Snapshot{}, ctx.Err()
			case <-time.After(400 * time.Millisecond):
			}
			remaining := 0.65
			return agyquota.Snapshot{FetchedAt: time.Now(), Groups: []agyquota.Group{{Name: "Gemini", Buckets: []agyquota.Bucket{{Name: "Weekly", Window: "weekly", Remaining: &remaining}}}}}, nil
		}
		backend.List = func(context.Context) ([]acp.SessionInfo, error) {
			return []acp.SessionInfo{{ID: "durable-seed", Title: "Stored ACP session", UpdatedAt: time.Unix(10, 0)}}, nil
		}
		backend.Usage = func(context.Context) (map[string]int64, error) {
			return map[string]int64{"durable-seed": 1200, "session_other": 345}, nil
		}
		backend.Resume = func(_ context.Context, id string) (Session, error) { return &fakeSession{id: id}, nil }
		backend.Fork = func(_ context.Context, id string, point *acp.ForkPoint) (Session, error) {
			if id == "" || point != nil {
				return nil, agyhistory.ErrNotFound
			}
			return &fakeSession{id: "native-branch"}, nil
		}
		backend.Delete = func(_ context.Context, id string) error {
			if id != "native-branch" {
				return agyhistory.ErrNotFound
			}
			return nil
		}
		backend.Read = func(_ context.Context, id string) ([]acp.HistoryTurn, error) {
			if id == "native-branch" {
				return []acp.HistoryTurn{{User: "Reply with the exact word OREGON.", Assistant: "ACP: Reply with the exact word OREGON."}, {User: "What was that exact word? Repeat it.", Assistant: "ACP: What was that exact word? Repeat it."}}, nil
			}
			if id != "durable-seed" {
				return nil, agyhistory.ErrNotFound
			}
			return []acp.HistoryTurn{{User: "original prompt", Assistant: "original response"}}, nil
		}
	}
	r, err := newRuntime(t.TempDir(), h.URL, backend)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for !r.agent.Connected() {
		select {
		case <-ctx.Done():
			t.Fatal("Agent did not connect")
		case <-time.After(20 * time.Millisecond):
		}
	}
	instructions, err := PairingInstructions(ctx, r.agent.StateDir(), h.URL)
	if err != nil {
		t.Fatal(err)
	}
	code, _, _ := strings.Cut(strings.TrimPrefix(instructions, "Pairing code: "), "\n")
	if code == "" {
		t.Fatal("missing secure invitation in CLI pairing instructions")
	}
	raw, _ := json.Marshal(map[string]any{"url": h.URL, "code": code, "real": os.Getenv("CODEXRM_TEST_AGY_SOCKET") != ""})
	script, err := os.ReadFile(filepath.Join("testdata", "secure-smoke.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, node, "--input-type=module", "-")
	cmd.Dir = webDir
	cmd.Stdin = strings.NewReader("const options = " + string(raw) + ";\n" + string(script))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("secure client workflow failed: %v\n%s", err, strings.ReplaceAll(string(out), code, "[redacted]"))
	}
	if started.Load() != 1 {
		t.Fatalf("catalog lookup must not use the chat session path; got %d ACP chat starts", started.Load())
	}
	before, err := r.agent.ListDevices(ctx)
	if err != nil || len(before) != 1 {
		t.Fatalf("expected one authorized client after pairing: %v", err)
	}
	cancel()
	<-done
	reopened, err := newRuntime(r.agent.StateDir(), h.URL, backend)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.app.close()
	verifyCtx, stopVerify := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopVerify()
	after, err := reopened.agent.ListDevices(verifyCtx)
	if err != nil || len(after) != 1 || after[0].ClientID != before[0].ClientID {
		t.Fatalf("reopening the AGY state must preserve the authorized client: %v", err)
	}
}

// Optional live ACP smoke through the same loopback adapter used by the relay.
// It runs without a public relay and does not log responses.
func TestRealACPAdapter(t *testing.T) {
	socket := os.Getenv("CODEXRM_TEST_AGY_SOCKET")
	if socket == "" {
		t.Skip("requires the isolated Antigravity ACP socket")
	}
	cfg := acp.Config{Socket: socket, Workspace: os.Getenv("CODEXRM_TEST_AGY_WORKSPACE"), SkipPermissions: true}
	s, err := newAppServer(t.TempDir(), "", Backend{Start: func(ctx context.Context) (Session, error) { return cfg.Start(ctx) }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	c, _, err := websocket.DefaultDialer.Dial(s.url(), http.Header{"Authorization": {"Bearer " + s.token}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(90 * time.Second))
	call := func(id int, method string, params any) map[string]any {
		t.Helper()
		if err := c.WriteJSON(map[string]any{"id": id, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		for {
			var msg struct {
				ID     int
				Result map[string]any
				Error  any
			}
			if err := c.ReadJSON(&msg); err != nil {
				t.Fatalf("%s: %v", method, err)
			}
			if msg.ID != id {
				continue
			}
			if msg.Error != nil {
				t.Fatalf("%s failed", method)
			}
			return msg.Result
		}
	}
	call(1, "initialize", nil)
	started := call(2, "thread/start", map[string]string{"cwd": s.workspace})
	id := started["thread"].(map[string]any)["id"].(string)
	for i, text := range []string{"For this test remember the word OREGON. Reply with that word exactly.", "Repeat the word I asked you to remember. Reply with the word only."} {
		got := call(3+i, "turn/start", map[string]any{"threadId": id, "input": []input{{Type: "text", Text: text}}})
		turnID := got["turn"].(map[string]any)["id"].(string)
		for {
			var msg struct {
				Method string
				Params struct{ Turn turn }
			}
			if err := c.ReadJSON(&msg); err != nil {
				t.Fatal(err)
			}
			if msg.Method != "turn/completed" || msg.Params.Turn.ID != turnID {
				continue
			}
			v := msg.Params.Turn
			if v.Status != "completed" || len(v.Items) != 2 || !strings.Contains(v.Items[1].Text, "OREGON") {
				t.Fatalf("unexpected Antigravity result for turn %d (status=%s)", i+1, v.Status)
			}
			break
		}
	}
}

// Verify the real service account sees the same ACP session and model context
// after the adapter process lifetime ends. Use only a new synthetic conversation.
func TestRealACPRestore(t *testing.T) {
	socket := os.Getenv("CODEXRM_TEST_AGY_SOCKET")
	historySocket := os.Getenv("CODEXRM_TEST_HISTORY_SOCKET")
	if socket == "" || historySocket == "" {
		t.Skip("requires the isolated Antigravity ACP and file history sockets")
	}
	cfg := acp.Config{Socket: socket, Workspace: os.Getenv("CODEXRM_TEST_AGY_WORKSPACE"), SkipPermissions: true}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	original, err := cfg.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	id := original.SessionID()
	token := "OREGON-" + randomID("")[:8]
	first, err := original.Prompt(ctx, "Remember this exact token for the next message. Reply with it exactly: "+token)
	if err != nil || !strings.Contains(first.Text, token) {
		t.Fatal("failed to seed an ACP history turn")
	}
	original.Close()
	files := agyhistory.Socket(historySocket)
	s, err := newAppServer(t.TempDir(), "", Backend{
		List:   files.List,
		Read:   files.Read,
		Resume: func(ctx context.Context, id string) (Session, error) { return cfg.Resume(ctx, id) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	var req request
	req.Method = "thread/list"
	data, _, err := s.call(req)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range data.(map[string]any)["data"].([]map[string]any) {
		if d["id"] == historyID(id) {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("durable ACP session not found after reconnect")
	}
	req.Method = "thread/turns/list"
	req.Params.ThreadID = historyID(id)
	data, _, err = s.call(req)
	if err != nil {
		t.Fatal(err)
	}
	turns := data.(map[string]any)["data"].([]turn)
	if len(turns) == 0 || len(turns[0].Items) != 2 || !strings.Contains(turns[0].Items[1].Text, token) {
		t.Fatal("persisted assistant text was not restored")
	}
	if s.threads[req.Params.ThreadID].agent != nil {
		t.Fatal("viewing file history started ACP")
	}
	req.Method = "turn/start"
	tt, err := s.prepareThread(req)
	if err != nil {
		t.Fatal(err)
	}
	restored := tt.agent
	if restored.SessionID() != id {
		t.Fatal("adapter switched to a different ACP session")
	}
	question := "What exact token did I ask you to remember? Reply only with that token."
	result, err := restored.PromptContent(ctx, []acp.ContentBlock{{Type: "text", Text: &question}}, nil)
	if err != nil || !strings.Contains(result.Text, token) {
		t.Fatal("restored Antigravity turn did not preserve model context")
	}
}
