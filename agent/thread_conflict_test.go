package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/gorilla/websocket"
)

const testThreadConflictRaw = "thread-store conflict: thread 01a2b03d-7c2e-4f1a-9b8d-0123456789ab already has an active writer"

func newThreadConflictApp(t *testing.T, onCall func(method string, attempt int, params map[string]any) (any, *appserver.RPCError)) (*appserver.Client, func() map[string]int) {
	t.Helper()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var mu sync.Mutex
	attempts := map[string]int{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params map[string]any  `json:"params"`
			}
			if err := conn.ReadJSON(&req); err != nil {
				return
			}
			mu.Lock()
			attempts[req.Method]++
			attempt := attempts[req.Method]
			mu.Unlock()
			result, rpcErr := onCall(req.Method, attempt, req.Params)
			resp := map[string]any{"id": req.ID}
			if rpcErr != nil {
				resp["error"] = rpcErr
			} else {
				if result == nil {
					result = map[string]any{}
				}
				resp["result"] = result
			}
			if err := conn.WriteJSON(resp); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	app, err := appserver.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app, func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]int, len(attempts))
		for k, v := range attempts {
			out[k] = v
		}
		return out
	}
}

func conflictAppServerError() *appserver.RPCError {
	return &appserver.RPCError{Code: -32000, Message: testThreadConflictRaw}
}

func assertFriendlyConflictError(t *testing.T, err error) *appserver.RPCError {
	t.Helper()
	if err == nil {
		t.Fatal("expected thread conflict error, got nil")
	}
	var unknown *appserver.OutcomeUnknown
	if errors.As(err, &unknown) {
		t.Fatalf("conflict must never be OutcomeUnknown: %v", err)
	}
	var rpcErr *appserver.RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("conflict error must be *appserver.RPCError for queue/delivery rejection handling, got %T: %v", err, err)
	}
	if rpcErr.Code == protocol.RPCOutcomeUnknownCode {
		t.Fatalf("conflict error must not use RPCOutcomeUnknownCode: %+v", rpcErr)
	}
	if !strings.HasPrefix(rpcErr.Message, "该会话正被电脑端 Codex 桌面应用占用") ||
		!strings.Contains(rpcErr.Message, "请先在桌面端关闭或切换该会话后重试") ||
		!strings.Contains(rpcErr.Message, "「关闭桌面 Codex」") {
		t.Fatalf("missing friendly Chinese guidance: %s", rpcErr.Message)
	}
	// Web and Android match "active writer" to fall back to read-only view or offer desktop close.
	if !strings.Contains(rpcErr.Message, "active writer") {
		t.Fatalf("message must retain active writer marker for client compatibility: %s", rpcErr.Message)
	}
	return rpcErr
}

func TestIsThreadStoreConflictDetection(t *testing.T) {
	logLines := []string{
		testThreadConflictRaw,
		"failed to initialize thread persistence: thread-store conflict: thread 01a2b03d-... already has an active writer",
		"Failed to create session: thread-store conflict: thread 01a2b03d-... already has an active writer",
		"ERROR codex_core::session: Failed to create session: thread-store conflict: thread 01a2b03d already has an active writer",
		"Thread 01a2b03d Already Has An Active Writer",
	}
	for _, line := range logLines {
		if !isThreadStoreConflict(&appserver.RPCError{Code: -32000, Message: line}) {
			t.Errorf("expected conflict for log string: %q", line)
		}
		if !isThreadStoreConflict(errors.New(line)) {
			t.Errorf("expected conflict for plain error: %q", line)
		}
	}
	if !isThreadStoreConflict(&appserver.RPCError{Code: -32603, Message: testThreadConflictRaw, Data: json.RawMessage(`{"kind":"conflict"}`)}) {
		t.Error("expected conflict regardless of RPC code")
	}

	nonConflicts := []error{
		nil,
		errors.New("invalid model"),
		errors.New("thread not found"),
		&appserver.RPCError{Code: -32602, Message: "Invalid params: active turn mismatch"},
		&appserver.OutcomeUnknown{Cause: errors.New(testThreadConflictRaw)},
		&appserver.OutcomeUnknown{Cause: context.DeadlineExceeded},
	}
	for _, err := range nonConflicts {
		if isThreadStoreConflict(err) {
			t.Errorf("unexpected conflict match for %v", err)
		}
	}
}

func TestThreadConflictErrorShapeAndRetryPolicy(t *testing.T) {
	original := &appserver.RPCError{Code: -32603, Message: "failed to initialize thread persistence: " + testThreadConflictRaw, Data: json.RawMessage(`{"retryable":true}`)}
	converted := asThreadConflictError(original)
	rpcErr := assertFriendlyConflictError(t, converted)
	if rpcErr.Code != -32603 || string(rpcErr.Data) != `{"retryable":true}` {
		t.Fatalf("code/data not preserved: %+v", rpcErr)
	}
	// Idempotent when wrapped again on an outer lifecycle path.
	if again := asThreadConflictError(rpcErr); again != rpcErr {
		t.Fatalf("asThreadConflictError must be idempotent, got %+v", again)
	}
	long := errors.New("thread-store conflict: " + strings.Repeat("x", threadConflictMaxDetail) + " active writer")
	assertFriendlyConflictError(t, asThreadConflictError(long))

	sentinel := errors.New("some other failure")
	if got := asThreadConflictError(sentinel); got != sentinel {
		t.Fatalf("non-conflict error changed: %v", got)
	}

	for _, method := range []string{"turn/start", "turn/steer", "thread/start", "thread/fork", switchProviderMethod} {
		if canRetryThreadConflict(method) {
			t.Errorf("method %s must never be auto-retried on conflict", method)
		}
	}
	for _, method := range []string{"thread/resume", "thread/read", "thread/turns/list", "thread/list", "thread/loaded/list"} {
		if !canRetryThreadConflict(method) {
			t.Errorf("method %s should allow bounded conflict retries", method)
		}
	}

	// Delivery reservations must be released for a rejected conflict so the user can retry.
	dir := t.TempDir()
	claimPath := filepath.Join(dir, "receipt.json")
	if err := os.WriteFile(claimPath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	claim := &deliveryClaim{path: claimPath}
	claim.finish(nil, rpcErr)
	if _, err := os.Stat(claimPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("conflict rejection must release delivery reservation, stat err = %v", err)
	}

	// respond forwards the same JSON-RPC error code/message to Web/Android.
	a := &Agent{}
	var frame protocol.Envelope
	a.respond(func(env protocol.Envelope) error { frame = env; return nil },
		protocol.Envelope{ClientID: "c1", Message: json.RawMessage(`{"id":42,"method":"turn/start"}`)}, nil, rpcErr)
	var resp struct {
		ID    int                 `json:"id"`
		Error *appserver.RPCError `json:"error"`
	}
	if err := json.Unmarshal(frame.Message, &resp); err != nil || resp.ID != 42 || resp.Error == nil {
		t.Fatalf("invalid JSON-RPC response: %s (%v)", frame.Message, err)
	}
	if resp.Error.Code != rpcErr.Code || resp.Error.Message != rpcErr.Message {
		t.Fatalf("RPC error shape changed: %+v vs %+v", resp.Error, rpcErr)
	}
}

func TestThreadConflictRecoversOnThirdRetry(t *testing.T) {
	var attempts []time.Time
	raw, err := callWithThreadConflictRetry(t.Context(), "thread/read", func(context.Context) (json.RawMessage, error) {
		attempts = append(attempts, time.Now())
		if len(attempts) < 4 {
			return nil, conflictAppServerError()
		}
		return json.RawMessage(`{"ok":true}`), nil
	})
	if err != nil || string(raw) != `{"ok":true}` || len(attempts) != 4 {
		t.Fatalf("attempts=%d result=%s err=%v", len(attempts), raw, err)
	}
	for i, want := range []time.Duration{200 * time.Millisecond, 500 * time.Millisecond, time.Second} {
		if got := attempts[i+1].Sub(attempts[i]); got < want {
			t.Fatalf("retry %d after %v, want at least %v", i+1, got, want)
		}
	}
}

func TestThreadConflictCancellationDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var last time.Time
	calls := 0
	_, err := callWithThreadConflictRetry(ctx, "thread/resume", func(context.Context) (json.RawMessage, error) {
		calls++
		if calls == 3 {
			last = time.Now()
			time.AfterFunc(20*time.Millisecond, cancel)
		}
		return nil, conflictAppServerError()
	})
	if !errors.Is(err, context.Canceled) || calls != 3 || time.Since(last) >= time.Second {
		t.Fatalf("cancellation during final wait: calls=%d err=%v elapsed=%v", calls, err, time.Since(last))
	}
}

func TestThreadConflictResumeRetries(t *testing.T) {
	t.Run("transient conflict recovers on retry", func(t *testing.T) {
		app, counts := newThreadConflictApp(t, func(method string, attempt int, params map[string]any) (any, *appserver.RPCError) {
			if method == "thread/resume" && attempt == 1 {
				return nil, conflictAppServerError()
			}
			if method == "thread/resume" {
				return map[string]any{"thread": map[string]any{"id": "t-resume", "status": map[string]any{"type": "idle"}, "turns": []any{}}}, nil
			}
			return nil, &appserver.RPCError{Code: -32601, Message: "unexpected method " + method}
		})
		a := &Agent{cfg: Config{Mock: true}, owners: map[string]string{}}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		start := time.Now()
		raw, err := a.callThread(ctx, app, "owner", "thread/resume", map[string]any{"threadId": "t-resume", "excludeTurns": true})
		if err != nil {
			t.Fatalf("expected resume retry to succeed, got %v", err)
		}
		if time.Since(start) < 200*time.Millisecond {
			t.Fatalf("expected a brief delay before retry, elapsed %s", time.Since(start))
		}
		if counts()["thread/resume"] != 2 {
			t.Fatalf("resume calls = %d, want 2", counts()["thread/resume"])
		}
		var out struct{ Thread struct{ ID string } }
		if json.Unmarshal(raw, &out) != nil || out.Thread.ID != "t-resume" {
			t.Fatalf("unexpected resume result: %s", raw)
		}
	})

	t.Run("persistent conflict exhausts three retries then formats", func(t *testing.T) {
		app, counts := newThreadConflictApp(t, func(method string, attempt int, params map[string]any) (any, *appserver.RPCError) {
			return nil, conflictAppServerError()
		})
		a := &Agent{cfg: Config{Mock: true}, owners: map[string]string{}}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := a.callThread(ctx, app, "owner", "thread/resume", map[string]any{"threadId": "t-resume", "excludeTurns": true})
		assertFriendlyConflictError(t, err)
		if counts()["thread/resume"] != 4 {
			t.Fatalf("resume calls = %d, want exactly 4 (initial + 3 retries)", counts()["thread/resume"])
		}
	})
}

func TestThreadConflictTurnStartNeverDoubleSubmits(t *testing.T) {
	turnResult := map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}
	resumeResult := map[string]any{"thread": map[string]any{"id": "t1", "status": map[string]any{"type": "idle"}, "turns": []any{}}}

	t.Run("direct turn/start conflict is never retried", func(t *testing.T) {
		app, counts := newThreadConflictApp(t, func(method string, attempt int, params map[string]any) (any, *appserver.RPCError) {
			if method == "turn/start" {
				return nil, conflictAppServerError()
			}
			return turnResult, nil
		})
		a := &Agent{cfg: Config{Mock: true}, owners: map[string]string{}}
		_, err := a.callThread(context.Background(), app, "owner", "turn/start", queueInput("t1", "hello"))
		assertFriendlyConflictError(t, err)
		if counts()["turn/start"] != 1 {
			t.Fatalf("turn/start calls = %d, want exactly 1", counts()["turn/start"])
		}
	})

	t.Run("turn/steer conflict is never retried", func(t *testing.T) {
		app, counts := newThreadConflictApp(t, func(method string, attempt int, params map[string]any) (any, *appserver.RPCError) {
			return nil, conflictAppServerError()
		})
		a := &Agent{cfg: Config{Mock: true}, owners: map[string]string{}}
		_, err := a.callThread(context.Background(), app, "owner", "turn/steer", map[string]any{"threadId": "t1", "input": "hello"})
		assertFriendlyConflictError(t, err)
		if counts()["turn/steer"] != 1 {
			t.Fatalf("turn/steer calls = %d, want exactly 1", counts()["turn/steer"])
		}
	})

	t.Run("detached auto-resume conflict blocks turn submission", func(t *testing.T) {
		app, counts := newThreadConflictApp(t, func(method string, attempt int, params map[string]any) (any, *appserver.RPCError) {
			if method == "thread/resume" {
				return nil, conflictAppServerError()
			}
			return turnResult, nil
		})
		a := &Agent{cfg: Config{Mock: true}, owners: map[string]string{}}
		q := a.threadQueue("t1")
		q.Loaded, q.Detached, q.ResumeParams = true, true, map[string]any{}
		_, err := a.callThread(context.Background(), app, "owner", "turn/start", queueInput("t1", "must not send"))
		assertFriendlyConflictError(t, err)
		if counts()["thread/resume"] != 4 {
			t.Fatalf("pre-turn thread/resume calls = %d, want 4", counts()["thread/resume"])
		}
		if counts()["turn/start"] != 0 {
			t.Fatalf("turn/start must not be submitted when resume conflicts, got %d calls", counts()["turn/start"])
		}
	})

	t.Run("detached transient resume conflict recovers and submits turn once", func(t *testing.T) {
		app, counts := newThreadConflictApp(t, func(method string, attempt int, params map[string]any) (any, *appserver.RPCError) {
			if method == "thread/resume" {
				if attempt == 1 {
					return nil, conflictAppServerError()
				}
				return resumeResult, nil
			}
			return turnResult, nil
		})
		a := &Agent{cfg: Config{Mock: true}, owners: map[string]string{}}
		q := a.threadQueue("t1")
		q.Loaded, q.Detached, q.ResumeParams = true, true, map[string]any{}
		_, err := a.callThread(context.Background(), app, "owner", "turn/start", queueInput("t1", "send once"))
		if err != nil {
			t.Fatalf("expected recovered turn/start, got %v", err)
		}
		if counts()["thread/resume"] != 2 || counts()["turn/start"] != 1 {
			t.Fatalf("calls = %v, want thread/resume=2 and turn/start=1", counts())
		}
	})
}

func TestCallThreadNonConflictErrorsUnchanged(t *testing.T) {
	app, counts := newThreadConflictApp(t, func(method string, attempt int, params map[string]any) (any, *appserver.RPCError) {
		return nil, &appserver.RPCError{Code: -32602, Message: "invalid model"}
	})
	a := &Agent{cfg: Config{Mock: true}, owners: map[string]string{}}
	_, err := a.callThread(context.Background(), app, "owner", "thread/resume", map[string]any{"threadId": "t1", "excludeTurns": true})
	var rpcErr *appserver.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32602 || rpcErr.Message != "invalid model" {
		t.Fatalf("non-conflict RPC error altered: %v", err)
	}
	if counts()["thread/resume"] != 1 {
		t.Fatalf("non-conflict error was retried: %d calls", counts()["thread/resume"])
	}
}

func TestListConversationsThreadConflictFriendlyError(t *testing.T) {
	app, counts := newThreadConflictApp(t, func(method string, attempt int, params map[string]any) (any, *appserver.RPCError) {
		return nil, conflictAppServerError()
	})
	_, _, err := listConversations(context.Background(), app, false, "")
	assertFriendlyConflictError(t, err)
	if counts()["thread/list"] != 4 {
		t.Fatalf("thread/list calls = %d, want 4", counts()["thread/list"])
	}
}
