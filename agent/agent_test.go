package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/internal/release"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/gorilla/websocket"
)

func TestPairingInstructionsIncludeScannableLink(t *testing.T) {
	a := &Agent{cfg: Config{ServerURL: "https://rm.example/base"}}
	output, err := a.PairingInstructions(&protocol.PairStartResponse{ManualPairingCode: "ABCD-EFGH", ExpiresAt: 1700000000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "https://rm.example/base/#pair=ABCD-EFGH") || !strings.Contains(output, "Scan with the CodexRM app") {
		t.Fatalf("incomplete pairing instructions: %s", output)
	}
}

func TestTurnStartSentWithoutReplyReportsUnknown(t *testing.T) {
	for _, reject := range []bool{false, true} {
		name, want := "lost reply", protocol.RPCOutcomeUnknownCode
		if reject {
			name, want = "explicit rejection", -32602
		}
		t.Run(name, func(t *testing.T) {
			upgrader := websocket.Upgrader{}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				var req struct {
					ID     json.RawMessage
					Method string
				}
				if conn.ReadJSON(&req) == nil && req.Method == "turn/start" && reject {
					_ = conn.WriteJSON(map[string]any{"id": req.ID, "error": &appserver.RPCError{Code: want, Message: "invalid model"}})
					// Drain until peer closes so Linux loopback does not RST the reply before it is read.
					_, _, _ = conn.ReadMessage()
				}
			}))
			defer upstream.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			app, err := appserver.Dial(ctx, "ws"+strings.TrimPrefix(upstream.URL, "http"))
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()
			a := &Agent{owners: map[string]string{}}
			var result struct {
				ID    int
				Error *appserver.RPCError
			}
			a.handle(ctx, app, func(reply protocol.Envelope) error {
				return json.Unmarshal(reply.Message, &result)
			}, protocol.Envelope{ClientID: "client", Message: json.RawMessage(`{"id":7,"method":"turn/start","params":{"threadId":"thread"}}`)}, nil)
			if result.ID != 7 || result.Error == nil || result.Error.Code != want {
				t.Fatalf("response = %+v, want error code %d", result, want)
			}
		})
	}
}

func TestDirectLatencyProbeDoesNotReplayApprovals(t *testing.T) {
	pending := json.RawMessage(`{"id":"p","method":"item/commandExecution/requestApproval"}`)
	a := &Agent{approvals: map[string]approval{"p": {Owner: "client", Raw: pending}}}
	for _, tc := range []struct {
		name   string
		direct *directSession
		params string
		probe  bool
	}{
		{"latency probe", &directSession{}, `{"latencyProbe":true}`, true},
		{"direct bootstrap", &directSession{}, `{}`, false},
		{"relay bootstrap", nil, `{"latencyProbe":true}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var frames []protocol.Envelope
			a.handle(t.Context(), nil, func(reply protocol.Envelope) error {
				frames = append(frames, reply)
				return nil
			}, protocol.Envelope{ClientID: "client", StreamID: "7", Message: json.RawMessage(`{"id":7,"method":"codexrm/info","params":` + tc.params + `}`)}, tc.direct)
			if len(frames) == 0 || frames[0].ClientID != "client" || frames[0].StreamID != "7" {
				t.Fatalf("missing or misrouted reply: %+v", frames)
			}
			var reply struct {
				ID     int
				Result map[string]any
			}
			if err := json.Unmarshal(frames[0].Message, &reply); err != nil || reply.ID != 7 || reply.Result == nil {
				t.Fatalf("invalid reply %s (%v)", frames[0].Message, err)
			}
			if tc.probe {
				if len(reply.Result) != 0 || len(frames) != 1 {
					t.Fatalf("probe unexpectedly included capability or approval data: %s", frames[0].Message)
				}
			} else if reply.Result["workspaces"] != true || len(frames) != 2 || string(frames[1].Message) != string(pending) {
				t.Fatal("bootstrap must still return capability and approval data")
			}
		})
	}
}

func TestPhoneListRPCReplyEnvelope(t *testing.T) {
	a := &Agent{cfg: Config{DataDir: t.TempDir()}}
	for _, tc := range []struct{ idField, want string }{
		{`"id":"list-1",`, `{"id":"list-1","result":{"files":[]}}`},
		{`"id":null,`, `{"id":null,"result":{"files":[]}}`},
		{"", ""}, // Notifications do not produce a response.
	} {
		request := protocol.Envelope{ClientID: "phone", StreamID: "stream",
			Message: json.RawMessage(`{` + tc.idField + `"method":"` + protocol.PhoneTransferPrefix + `list"}`)}
		var replies []protocol.Envelope
		a.handle(t.Context(), nil, func(reply protocol.Envelope) error {
			replies = append(replies, reply)
			return nil
		}, request, nil)
		if tc.want == "" && len(replies) == 0 {
			continue
		}
		if len(replies) != 1 || replies[0].Type != protocol.TypeServerMessage ||
			replies[0].ClientID != request.ClientID || replies[0].StreamID != request.StreamID || string(replies[0].Message) != tc.want {
			t.Fatalf("request %s: replies = %+v, want %s", request.Message, replies, tc.want)
		}
	}
}

func TestResolvedRequestsAreNotReplayed(t *testing.T) {
	a := &Agent{owners: map[string]string{"thread": "client"}, approvals: map[string]approval{}}
	a.forward(mustJSON(map[string]any{"id": 11, "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": "thread", "turnId": "turn"}}))
	if len(a.approvals) != 1 {
		t.Fatal("approval not cached")
	}
	a.forward(mustJSON(map[string]any{"method": "serverRequest/resolved", "params": map[string]any{"threadId": "thread", "requestId": 11}}))
	if len(a.approvals) != 0 {
		t.Fatal("resolved approval would be replayed")
	}
	a.forward(mustJSON(map[string]any{"id": "second", "method": "item/fileChange/requestApproval", "params": map[string]any{"threadId": "thread", "turnId": "turn"}}))
	a.forward(mustJSON(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "thread", "turn": map[string]any{"id": "turn", "status": "interrupted"}}}))
	if len(a.approvals) != 0 {
		t.Fatal("cancelled turn left stale approval")
	}
}

func TestFailedApprovalWriteRemainsRetryable(t *testing.T) {
	mock, err := appserver.StartMock("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mock.Close()
	app, err := appserver.Dial(context.Background(), "ws://"+mock.Addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = app.Close()
	a := &Agent{approvals: map[string]approval{"pending": {ID: mustJSON(12), Owner: "owner"}}}
	a.handle(context.Background(), app, nil, protocol.Envelope{ClientID: "owner", Message: mustJSON(map[string]any{"id": "pending", "result": map[string]any{"decision": "accept"}})}, nil)
	if p, ok := a.approvals["pending"]; !ok || p.Sending {
		t.Fatal("failed response was lost or left locked")
	}
}

func TestUpstream503NotificationPassesThrough(t *testing.T) {
	raw := mustJSON(map[string]any{"method": "error", "params": map[string]any{
		"threadId": "thread", "turnId": "turn",
		"error": map[string]any{"message": upstream503Message},
	}})
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		events := newRelayEventQueue(conn)
		a := &Agent{relay: conn, relayEvents: events}
		a.forward(raw)
		select {
		case frame := <-events.frames:
			_ = a.writeRelayFrame(conn, frame)
		default:
			t.Error("notification was not queued")
		}
	}))
	defer server.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var got protocol.Envelope
	if err := conn.ReadJSON(&got); err != nil {
		t.Fatal(err)
	}
	if got.Type != protocol.TypeServerMessage || string(got.Message) != string(raw) {
		t.Fatalf("forwarded notification = %s, want %s", got.Message, raw)
	}
}

func TestUpstream503InRPCResultPassesThrough(t *testing.T) {
	result := mustJSON(map[string]any{"turn": map[string]any{
		"status": "failed", "error": map[string]any{"message": upstream503Message},
	}})
	var got protocol.Envelope
	send := func(env protocol.Envelope) error {
		got = env
		return nil
	}
	a := &Agent{}
	a.respond(send, protocol.Envelope{Message: json.RawMessage(`{"id":1}`)}, result, nil)
	want := mustJSON(map[string]any{"id": 1, "result": result})
	if got.Type != protocol.TypeServerMessage || string(got.Message) != string(want) {
		t.Fatalf("forwarded RPC response = %s, want %s", got.Message, want)
	}
}

const upstream503Message = "unexpected status 503 Service Unavailable: Service temporarily unavailable, url: https://provider.example/responses, request id: upstream-123"

func TestUnsavedRenewalIsPersistedBeforeAnotherEnroll(t *testing.T) {
	var enrollRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		enrollRequests.Add(1)
		http.Error(w, "unexpected enroll", http.StatusInternalServerError)
	}))
	defer server.Close()

	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &Agent{
		cfg:        Config{ServerURL: server.URL, DataDir: filepath.Join(blocker, "state")},
		creds:      creds{Token: "renewed-token", ExpiresAt: time.Now().Add(time.Hour).Unix()},
		credsDirty: true,
	}
	if err := a.ensureEnrolled(context.Background()); err == nil {
		t.Fatal("expected the credential write to fail")
	}
	if got := enrollRequests.Load(); got != 0 {
		t.Fatalf("unsaved credentials triggered %d enrollment requests", got)
	}

	a.cfg.DataDir = t.TempDir()
	a.creds.ExpiresAt = time.Now().Add(48 * time.Hour).Unix()
	if err := a.ensureEnrolled(context.Background()); err != nil {
		t.Fatalf("retry credential write: %v", err)
	}
	if got := enrollRequests.Load(); got != 0 {
		t.Fatalf("successful retry triggered %d enrollment requests", got)
	}
	if a.credsDirty {
		t.Fatal("credentials remained dirty after a successful write")
	}
	data, err := os.ReadFile(filepath.Join(a.cfg.DataDir, "agent.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved creds
	if err = json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Token != "renewed-token" {
		t.Fatalf("saved token %q, want renewed token", saved.Token)
	}
}

func TestRelayConnectionReportsCurrentVersion(t *testing.T) {
	var reported atomic.Value
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reported.Store(r.Header.Get(protocol.AppVersionHeader))
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	defer server.Close()
	a := &Agent{cfg: Config{ServerURL: server.URL}, creds: creds{Token: "token", AgentID: "agent"}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.session(ctx, nil); err == nil {
		t.Fatal("closed relay was treated as a live session")
	}
	if reported.Load() != release.VersionName {
		t.Fatalf("reported version %v, want %s", reported.Load(), release.VersionName)
	}
}

func TestRunCodexStartLoopBackoffDedupRecoveryAndReset(t *testing.T) {
	sentinel := &appserver.Client{}
	missingErr := newCodexStartupError(errors.New("Codex CLI not found in Codex desktop installation or PATH; install Codex desktop or pass --codex"))

	runScenario := t.Run
	runScenario("backoff schedule, dedup reminders and recovery log", func(t *testing.T) {
		nowVal := time.Unix(1_700_000_000, 0)
		var sleeps []time.Duration
		var logs []string
		var statusErrs int
		var lastRetryAt time.Time

		app, err := runCodexStartLoop(t.Context(),
			func(context.Context) (*appserver.Client, error) {
				if len(sleeps) >= 8 {
					return sentinel, nil
				}
				return nil, missingErr
			},
			func(err error, retryAt time.Time) {
				if err == nil {
					t.Error("onStatus received nil error during failure")
				}
				statusErrs++
				lastRetryAt = retryAt
			},
			func(ctx context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				nowVal = nowVal.Add(d)
				return ctx.Err()
			},
			func() time.Time { return nowVal },
			func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		)
		if err != nil || app != sentinel {
			t.Fatalf("runCodexStartLoop returned %v, %v", app, err)
		}
		wantSleeps := []time.Duration{3 * time.Second, 3 * time.Second, 6 * time.Second, 12 * time.Second, 20 * time.Second,
			30 * time.Second, 30 * time.Second, 30 * time.Second}
		if !reflectDeepEqualDurations(sleeps, wantSleeps) {
			t.Fatalf("sleeps = %v, want %v", sleeps, wantSleeps)
		}
		if statusErrs != 8 || lastRetryAt.IsZero() {
			t.Fatalf("status updates = %d (lastRetryAt=%v), want 8 non-zero retry times", statusErrs, lastRetryAt)
		}
		if len(logs) != 4 {
			t.Fatalf("expected 4 log lines (initial + 2 reminders + recovery), got %d: %q", len(logs), logs)
		}
		if !strings.Contains(logs[0], "Codex CLI not found") {
			t.Fatalf("first log should show original failure immediately: %q", logs[0])
		}
		if !strings.Contains(logs[1], "still failing") || !strings.Contains(logs[2], "still failing") {
			t.Fatalf("expected sparse reminders, got %q", logs[1:3])
		}
		if !strings.Contains(logs[3], "Codex CLI recovered after 8 retries") {
			t.Fatalf("missing recovery line: %q", logs)
		}
	})

	runScenario("backoff resets after clean start", func(t *testing.T) {
		nowVal := time.Unix(1_700_000_000, 0)
		var sleeps []time.Duration
		var logs []string
		failuresLeft := 2
		attempt := func(context.Context) (*appserver.Client, error) {
			if failuresLeft > 0 {
				failuresLeft--
				return nil, missingErr
			}
			return sentinel, nil
		}
		sleep := func(ctx context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return ctx.Err()
		}
		logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

		if _, err := runCodexStartLoop(t.Context(), attempt, nil, sleep, func() time.Time { return nowVal }, logf); err != nil {
			t.Fatal(err)
		}
		if !reflectDeepEqualDurations(sleeps, []time.Duration{3 * time.Second, 3 * time.Second}) ||
			!strings.Contains(logs[len(logs)-1], "Codex CLI recovered after 2 retries") {
			t.Fatalf("first cycle sleeps=%v logs=%q", sleeps, logs)
		}

		// A fresh retry cycle (after Codex ran and exited) starts at 3s again.
		sleeps = nil
		logs = nil
		failuresLeft = 1
		if _, err := runCodexStartLoop(t.Context(), attempt, nil, sleep, func() time.Time { return nowVal }, logf); err != nil {
			t.Fatal(err)
		}
		if !reflectDeepEqualDurations(sleeps, []time.Duration{3 * time.Second}) ||
			!strings.Contains(logs[len(logs)-1], "Codex CLI recovered after 1 retry") {
			t.Fatalf("second cycle did not reset to 3s: sleeps=%v logs=%q", sleeps, logs)
		}
	})

	runScenario("clean start without prior failures logs no recovery", func(t *testing.T) {
		var logs []string
		app, err := runCodexStartLoop(t.Context(),
			func(context.Context) (*appserver.Client, error) { return sentinel, nil },
			nil,
			func(context.Context, time.Duration) error { t.Fatal("unexpected sleep"); return nil },
			time.Now,
			func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		)
		if err != nil || app != sentinel || len(logs) != 0 {
			t.Fatalf("clean start: app=%v err=%v logs=%v", app, err, logs)
		}
	})

	runScenario("context cancellation during backoff stops retrying promptly", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		attempts := 0
		_, err := runCodexStartLoop(ctx,
			func(context.Context) (*appserver.Client, error) {
				attempts++
				return nil, missingErr
			},
			nil,
			func(context.Context, time.Duration) error {
				cancel()
				return context.Canceled
			},
			time.Now,
			func(string, ...any) {},
		)
		if !errors.Is(err, context.Canceled) || attempts != 1 {
			t.Fatalf("cancelled loop err=%v attempts=%d, want context.Canceled after 1 attempt", err, attempts)
		}
	})
}

func reflectDeepEqualDurations(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAgentCodexStartupConnectionStatusFormatting(t *testing.T) {
	a := &Agent{}
	lockErr := fmt.Errorf("start Codex (install Codex desktop or pass --codex): %w",
		&os.PathError{Op: "fork/exec", Path: `D:\Program Files\WindowsApps\OpenAI.Codex_26.1215.5372.0_x64__2p2nqsd0c76g0\app\resources\codex.exe`,
			Err: errors.New("The process cannot access the file because it is being used by another process.")})
	err := newCodexStartupError(lockErr)
	nextRetry := time.Now().Add(6 * time.Second)
	a.setConnection(Degraded, err, nextRetry)

	snap := a.ConnectionSnapshot()
	if snap.State != Degraded || snap.NextRetryAt == nil || !snap.NextRetryAt.Equal(nextRetry.UTC()) {
		t.Fatalf("snapshot state/retryAt = %+v", snap)
	}
	if !strings.Contains(snap.Error, "更新") || !strings.Contains(snap.Error, "自动重试") ||
		snap.Error == "无法连接远程服务器；请检查服务器地址、网络和服务状态，稍后重试" {
		t.Fatalf("snapshot error = %q, want Codex update guidance", snap.Error)
	}
}

type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestAgentRunRetriesCodexStartupWithoutSpammingLogs(t *testing.T) {
	for _, mode := range []string{"missing explicit Codex CLI", "unreachable app-server URL"} {
		t.Run(mode, func(t *testing.T) {
			cfg := Config{
				ServerURL:    "http://127.0.0.1:1",
				DataDir:      t.TempDir(),
				Cwd:          t.TempDir(),
				NoAutoPair:   true,
				CodexPath:    filepath.Join(t.TempDir(), "codex-does-not-exist.exe"),
				AppServerURL: "",
			}
			if strings.HasPrefix(mode, "unreachable") {
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				addr := ln.Addr().String()
				_ = ln.Close()
				cfg.CodexPath = ""
				cfg.AppServerURL = "ws://" + addr
			}
			a, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			a.creds = creds{Token: "token", ExpiresAt: 0}

			buf := &lockedLogBuffer{}
			origOut := log.Writer()
			origFlags := log.Flags()
			log.SetOutput(buf)
			defer func() {
				log.SetOutput(origOut)
				log.SetFlags(origFlags)
			}()

			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx) }()

			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if snap := a.ConnectionSnapshot(); snap.State == Degraded && snap.NextRetryAt != nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			snap := a.ConnectionSnapshot()
			if snap.State != Degraded || snap.NextRetryAt == nil || snap.Error == "" {
				cancel()
				<-done
				t.Fatalf("Run did not publish Degraded status with retry time: %+v", snap)
			}
			if strings.Contains(snap.Error, "无法连接远程服务器") {
				t.Errorf("Codex startup error showed server network advice: %q", snap.Error)
			}

			time.Sleep(200 * time.Millisecond)
			select {
			case runErr := <-done:
				t.Fatalf("Run returned early instead of retrying Codex startup: %v", runErr)
			default:
			}

			cancel()
			select {
			case runErr := <-done:
				if !errors.Is(runErr, context.Canceled) {
					t.Fatalf("Run error after cancel = %v, want context.Canceled", runErr)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Run did not stop promptly after context cancel during backoff")
			}

			logs := buf.String()
			if count := strings.Count(logs, "agent connection:"); count != 1 {
				t.Fatalf("expected exactly 1 deduplicated agent connection log, got %d:\n%s", count, logs)
			}
		})
	}
}

func TestSecureRelayStopWithoutDirectKey(t *testing.T) {
	const (
		clientA   = "cli_aaaa0000-0000-0000-0000-00000000000a"
		clientB   = "cli_bbbb0000-0000-0000-0000-00000000000b"
		clientC   = "cli_cccc0000-0000-0000-0000-00000000000c"
		clientLAN = "cli_dddd0000-0000-0000-0000-00000000000d"
		clientNew = "cli_eeee0000-0000-0000-0000-00000000000e"
		sessA     = "11111111-1111-4111-8111-111111111111"
		sessB     = "22222222-2222-4222-8222-222222222222"
		sessC     = "33333333-3333-4333-8333-333333333333"
		sessLAN   = "44444444-4444-4444-8444-444444444444"
		sessNew   = "55555555-5555-4555-8555-555555555555"
	)

	serverConns := make(chan *websocket.Conn, 1)
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agent/ws" {
			http.NotFound(w, r)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		serverConns <- conn
	}))
	defer srv.Close()

	a := &Agent{
		cfg:          Config{ServerURL: srv.URL, SecureRelay: true, DataDir: t.TempDir()},
		creds:        creds{Token: "token", AgentID: "agent"},
		eventClients: map[string]bool{clientB: true},
	}

	newSession := func(client, id string) *directSession {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		return &directSession{
			id: id, client: client, ctx: ctx, cancel: cancel, created: time.Now(),
			offer: make(chan protocol.P2PSignal, 1), ready: make(chan struct{}, 1), activate: make(chan struct{}, 1),
		}
	}
	pendingA := newSession(clientA, sessA)
	otherB := newSession(clientB, sessB)
	activeC := newSession(clientC, sessC)
	lanD := newSession(clientLAN, sessLAN)
	lanD.lanAuth = &lanAuthorization{}

	// Fresh post-reconnect state: no Noise peers and no persisted keys, so directKey is nil.
	a.pendingDirect = map[string]*directSession{clientA: pendingA}
	a.direct = map[string]*directSession{clientB: otherB, clientC: activeC, clientLAN: lanD}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- a.session(ctx, nil) }()

	var wsServer *websocket.Conn
	select {
	case wsServer = <-serverConns:
	case <-time.After(3 * time.Second):
		t.Fatal("agent did not connect to relay websocket")
	}
	defer func() {
		cancel()
		_ = wsServer.Close()
		select {
		case <-errCh:
		case <-time.After(3 * time.Second):
			t.Error("agent session did not exit after relay close")
		}
	}()

	// Drain agent->RM frames so we can assert no P2P offer/start traffic is generated.
	unexpectedSignals := make(chan *protocol.P2PSignal, 16)
	go func() {
		for {
			var env protocol.Envelope
			if err := wsServer.ReadJSON(&env); err != nil {
				return
			}
			if env.Type == protocol.TypeP2P && env.P2P != nil && env.P2P.Kind != protocol.P2PKindHello {
				unexpectedSignals <- env.P2P
			}
		}
	}()

	sendSig := func(clientID string, sig *protocol.P2PSignal) {
		t.Helper()
		if err := wsServer.WriteJSON(protocol.Envelope{Type: protocol.TypeP2P, ClientID: clientID, P2P: sig}); err != nil {
			t.Fatal(err)
		}
	}

	// Negative probes sent before the positive stop for sessA. Because session()
	// processes WS frames sequentially on one goroutine, cancellation of sessA
	// proves every probe above has already been handled.
	sendSig(clientA, protocol.P2P(protocol.P2PKindStop, "99999999-9999-4999-8999-999999999999")) // wrong session ID
	sendSig(clientB, protocol.P2P(protocol.P2PKindStop, sessA))                                  // another client's ID
	sendSig("", protocol.P2P(protocol.P2PKindStop, sessA))                                       // empty ClientID
	badVersion := protocol.P2P(protocol.P2PKindStop, sessA)
	badVersion.Version = protocol.P2PVersion + 1
	sendSig(clientA, badVersion)

	// start/offer/ready/activate/lease must stay gated on directKey != nil.
	start := protocol.P2P(protocol.P2PKindStart, sessNew)
	start.Persistent = false
	sendSig(clientNew, start)
	sendSig(clientA, protocol.P2P(protocol.P2PKindOffer, sessA))
	sendSig(clientA, protocol.P2P(protocol.P2PKindReady, sessA))
	sendSig(clientA, protocol.P2P(protocol.P2PKindActivate, sessA))
	sendSig(clientA, protocol.P2P(protocol.P2PKindLease, sessA))

	// Leave without directKey is already allowed and must only touch eventClients.
	sendSig(clientB, protocol.P2P(protocol.P2PKindLeave, ""))

	// Positive stop for matching in-flight session with directKey == nil.
	sendSig(clientA, protocol.P2P(protocol.P2PKindStop, sessA))
	select {
	case <-pendingA.ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("P2PKindStop with nil directKey did not cancel matching in-flight session")
	}

	a.eventMu.Lock()
	_, pendingStillThere := a.pendingDirect[clientA]
	_, newSessionCreated := a.direct[clientNew]
	_, otherBDirect := a.direct[clientB]
	eventClientB := a.eventClients[clientB]
	otherBErr := otherB.ctx.Err()
	offerLen, readyLen, activateLen := len(pendingA.offer), len(pendingA.ready), len(pendingA.activate)
	a.eventMu.Unlock()

	if pendingStillThere {
		t.Fatal("canceled pending session was not removed from pendingDirect")
	}
	if newSessionCreated {
		t.Fatal("P2PKindStart without directKey created a session")
	}
	if !otherBDirect || otherBErr != nil {
		t.Fatal("mismatched ClientID stop canceled another client's session")
	}
	if eventClientB {
		t.Fatal("P2PKindLeave without directKey did not remove client from eventClients")
	}
	if offerLen != 0 || readyLen != 0 || activateLen != 0 {
		t.Fatalf("unauthenticated offer/ready/activate reached session channels: %d/%d/%d", offerLen, readyLen, activateLen)
	}

	// A non-LAN session in a.direct is also canceled, while LAN and mismatched stay alive.
	sendSig(clientLAN, protocol.P2P(protocol.P2PKindStop, sessLAN)) // lanAuth sessions must ignore relay stop
	sendSig(clientA, protocol.P2P(protocol.P2PKindStop, sessB))     // wrong ID for sessB
	sendSig(clientC, protocol.P2P(protocol.P2PKindStop, sessC))
	select {
	case <-activeC.ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("P2PKindStop with nil directKey did not cancel matching active non-persistent session")
	}

	a.eventMu.Lock()
	_, activeCStillThere := a.direct[clientC]
	_, lanDStillThere := a.direct[clientLAN]
	otherBErr = otherB.ctx.Err()
	lanErr := lanD.ctx.Err()
	a.eventMu.Unlock()

	if activeCStillThere {
		t.Fatal("canceled direct session was not removed from direct map")
	}
	if !lanDStillThere || lanErr != nil {
		t.Fatal("relay stop canceled a LAN-authenticated direct session")
	}
	if otherBErr != nil {
		t.Fatal("stop with wrong session ID canceled clientB session")
	}

	select {
	case sig := <-unexpectedSignals:
		t.Fatalf("unexpected agent P2P signal emitted during SecureRelay stop gating: %+v", sig)
	case <-time.After(100 * time.Millisecond):
	}
}
