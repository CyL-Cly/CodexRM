package agent

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

func testWebSocketPair(t *testing.T) (*websocket.Conn, chan protocol.Envelope) {
	t.Helper()
	received := make(chan protocol.Envelope, 16)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			var env protocol.Envelope
			if err := c.ReadJSON(&env); err != nil {
				return
			}
			received <- env
		}
	}))
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, received
}

func newPairedTestAgent(t *testing.T, client string) (*Agent, securechannel.Key) {
	t.Helper()
	a, err := New(Config{DataDir: t.TempDir(), Cwd: t.TempDir(), ServerURL: "http://127.0.0.1:1", SecureRelay: true, Mock: true})
	if err != nil {
		t.Fatal(err)
	}
	key, err := securechannel.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	path := a.secureStatePath(client)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, key[:], 0600); err != nil {
		t.Fatal(err)
	}
	return a, key
}

func TestPersistentDirectStartStagesReplacementWithoutKillingLiveSession(t *testing.T) {
	const client = "cli_123e4567-e89b-12d3-a456-426614174000"
	a, key := newPairedTestAgent(t, client)
	conn, received := testWebSocketPair(t)

	oldCtx, oldCancel := context.WithCancel(context.Background())
	defer oldCancel()
	oldSession := &directSession{
		id:         uuid.NewString(),
		client:     client,
		ctx:        oldCtx,
		cancel:     oldCancel,
		secureKey:  &key,
		persistent: true,
		active:     true,
		created:    time.Now(),
		out:        make(chan []byte, 8),
	}
	a.direct = map[string]*directSession{client: oldSession}

	// Non-persistent start must still be rejected while a persistent session is live.
	nonPersistent := protocol.P2P(protocol.P2PKindStart, uuid.NewString())
	nonPersistent.Secret = hex.EncodeToString(make([]byte, 32))
	a.directSignalWithKey(context.Background(), context.Background(), nil, conn, make(chan struct{}, 1),
		protocol.Envelope{Type: protocol.TypeP2P, ClientID: client, P2P: nonPersistent}, &key)
	select {
	case env := <-received:
		if env.P2P == nil || env.P2P.Kind != protocol.P2PKindStop || env.P2P.ID != nonPersistent.ID {
			t.Fatalf("expected stop for non-persistent start, got %+v", env.P2P)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for stop on non-persistent start")
	}
	if oldCtx.Err() != nil || a.direct[client] != oldSession || len(a.pendingDirect) != 0 {
		t.Fatal("non-persistent start disturbed live persistent session")
	}

	// Authenticated persistent start stages in pendingDirect and leaves oldSession alive.
	newID := uuid.NewString()
	start := protocol.P2P(protocol.P2PKindStart, newID)
	start.Persistent = true
	start.ForceRelay = true // Keeps runDirect short so cleanup is exercised too.
	start.Secret = hex.EncodeToString(make([]byte, 32))
	a.directSignalWithKey(context.Background(), context.Background(), nil, conn, make(chan struct{}, 1),
		protocol.Envelope{Type: protocol.TypeP2P, ClientID: client, P2P: start}, &key)

	// Wait for runDirect (forceRelay) to finish and send Stop for newID.
	select {
	case env := <-received:
		if env.P2P == nil || env.P2P.Kind != protocol.P2PKindStop || env.P2P.ID != newID {
			t.Fatalf("expected stop for force-relay pending attempt, got %+v", env.P2P)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for pending attempt cleanup")
	}

	a.eventMu.Lock()
	stillOld := a.direct[client] == oldSession
	pendingCount := len(a.pendingDirect)
	a.eventMu.Unlock()
	if !stillOld || oldCtx.Err() != nil || pendingCount != 0 {
		t.Fatalf("failed pending replacement disturbed old session: stillOld=%t oldErr=%v pending=%d", stillOld, oldCtx.Err(), pendingCount)
	}
}

func TestPendingPersistentReplacementPromotesAndCancelsOldOnActivate(t *testing.T) {
	const client = "cli_123e4567-e89b-12d3-a456-426614174000"
	a, key := newPairedTestAgent(t, client)

	oldCtx, oldCancel := context.WithCancel(context.Background())
	defer oldCancel()
	oldSession := &directSession{
		id:         uuid.NewString(),
		client:     client,
		ctx:        oldCtx,
		cancel:     oldCancel,
		secureKey:  &key,
		persistent: true,
		active:     true,
		created:    time.Now(),
	}

	newCtx, newCancel := context.WithCancel(context.Background())
	defer newCancel()
	newSession := &directSession{
		id:         uuid.NewString(),
		client:     client,
		ctx:        newCtx,
		cancel:     newCancel,
		secureKey:  &key,
		persistent: true,
		created:    time.Now(),
		ready:      make(chan struct{}, 1),
		activate:   make(chan struct{}, 1),
	}

	a.direct = map[string]*directSession{client: oldSession}
	a.pendingDirect = map[string]*directSession{client: newSession}

	// Signals carrying newSession.id must route to pendingDirect, not oldSession.
	a.directSignalWithKey(context.Background(), context.Background(), nil, nil, nil,
		protocol.Envelope{Type: protocol.TypeP2P, ClientID: client, P2P: protocol.P2P(protocol.P2PKindReady, newSession.id)}, &key)
	select {
	case <-newSession.ready:
	default:
		t.Fatal("ready signal did not route to pendingDirect session")
	}

	// Activating newSession atomically promotes it to a.direct and cancels oldSession.
	a.eventMu.Lock()
	ok := a.activateDirectLocked(newSession, false, func() error { return nil })
	a.eventMu.Unlock()
	if !ok {
		t.Fatal("expected pending replacement activation to succeed")
	}
	if oldCtx.Err() == nil {
		t.Fatal("old persistent session was not canceled after replacement activated")
	}
	a.eventMu.Lock()
	promoted := a.direct[client] == newSession && newSession.active && a.pendingDirect[client] == nil
	a.eventMu.Unlock()
	if !promoted {
		t.Fatal("replacement session was not promoted cleanly")
	}

	// Cleanup of the replaced oldSession must not remove the newly promoted session.
	a.cleanupDirect(oldSession)
	a.eventMu.Lock()
	stillNew := a.direct[client] == newSession
	a.eventMu.Unlock()
	if !stillNew {
		t.Fatal("cleanup of replaced old session removed the active replacement")
	}
}
