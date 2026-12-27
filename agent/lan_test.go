package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/gorilla/websocket"
)

func TestEstablishedDirectSurvivesRosterExpiryButNotRemoval(t *testing.T) {
	now := time.Now()
	auth := &lanAuthorization{}
	agent := &Agent{direct: map[string]*directSession{}}
	for _, client := range []string{"lan", "p2p", "new"} {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		d := &directSession{client: client, ctx: ctx, cancel: cancel, active: true,
			persistent: true, created: now.Add(-time.Second), out: make(chan []byte, 1)}
		if client == "lan" {
			d.lanAuth = auth
		}
		if client == "new" {
			d.created = now.Add(time.Second)
		}
		agent.direct[client] = d
	}
	lan, p2p, newcomer := agent.direct["lan"], agent.direct["p2p"], agent.direct["new"]
	auth.roster.Store(&lanRoster{until: now.Add(-time.Second), clients: map[string]bool{"lan": true}})
	if auth.permits("lan", now) {
		t.Fatal("an expired roster must not allow a new LAN handshake")
	}
	frame := protocol.Envelope{Type: protocol.TypeServerMessage, Message: json.RawMessage(`{"method":"turn/completed"}`)}
	agent.publishEvent(frame)
	for _, d := range []*directSession{lan, p2p, newcomer} {
		select {
		case <-d.out:
		default:
			t.Fatalf("%s lost direct events when RM authorization stopped refreshing", d.client)
		}
	}
	agent.updateDirectRoster(auth, now, &lanRoster{until: now.Add(time.Minute), clients: map[string]bool{}})
	if lan.ctx.Err() == nil || p2p.ctx.Err() == nil || newcomer.ctx.Err() != nil {
		t.Fatal("agent did not revoke confirmed removals or dropped a newer session")
	}
}

func TestRemoveSecureDeviceRevokesDirectBeforeRMRequest(t *testing.T) {
	const client = "cli_123e4567-e89b-12d3-a456-426614174000"
	a, err := New(Config{DataDir: t.TempDir(), Cwd: t.TempDir(), ServerURL: "http://127.0.0.1:1", SecureRelay: true, Mock: true})
	if err != nil {
		t.Fatal(err)
	}
	path := a.secureStatePath(client)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	var key securechannel.Key
	if err := os.WriteFile(path, key[:], 0600); err != nil {
		t.Fatal(err)
	}
	life, end := context.WithCancel(context.Background())
	defer end()
	a.direct = map[string]*directSession{client: {client: client, ctx: life, cancel: end, active: true, persistent: true}}
	offline, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.RemoveDevice(offline, client); err == nil {
		t.Fatal("expected the RM operation to fail")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || life.Err() == nil || a.direct[client] != nil {
		t.Fatalf("local revocation failed: key=%v life=%v", err, life.Err())
	}
}

type fakeClientsBackend struct {
	mu            sync.Mutex
	calls         int
	lastValidator string
	lastMirror    string
	etag          string
	status        int
	items         []protocol.ClientInfo
	requests      chan struct{}
}

func (f *fakeClientsBackend) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls++
	inm := r.Header.Get("If-None-Match")
	f.lastValidator = inm
	f.lastMirror = r.Header.Get(protocol.ClientsIfNoneMatchHeader)
	status, etag := f.status, f.etag
	items := append([]protocol.ClientInfo(nil), f.items...)
	f.mu.Unlock()
	if f.requests != nil {
		select {
		case f.requests <- struct{}{}:
		default:
		}
	}
	if status == 0 {
		status = http.StatusOK
	}
	if status == http.StatusOK && etag != "" {
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "no-store")
		if inm == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": items})
}

func (f *fakeClientsBackend) set(status int, etag string, items []protocol.ClientInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.etag, f.items = status, etag, items
}

func (f *fakeClientsBackend) snapshot() (int, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.lastValidator
}

func (f *fakeClientsBackend) mirror() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastMirror
}

func newLANTestAgent(t *testing.T, serverURL string) *Agent {
	t.Helper()
	a, err := New(Config{DataDir: t.TempDir(), Cwd: t.TempDir(), ServerURL: serverURL, SecureRelay: true, Mock: true})
	if err != nil {
		t.Fatal(err)
	}
	// Pre-seed valid credentials so ensureEnrolled never calls /enroll.
	a.creds.AgentID = "ag_r3_test"
	a.creds.Token = "tok-r3"
	a.creds.ExpiresAt = time.Now().Add(48 * time.Hour).Unix()
	a.creds.ServerURL = a.cfg.ServerURL
	return a
}

func TestListDevicesETagCacheCloneAndInvalidation(t *testing.T) {
	baseItem := protocol.ClientInfo{ClientID: "cli_1", ClientName: "one", DeviceType: "browser", CreatedAt: "2026-12-27T00:00:00Z"}
	backend := &fakeClientsBackend{etag: `"v1"`, items: []protocol.ClientInfo{baseItem}}
	srv := httptest.NewServer(http.HandlerFunc(backend.handler))
	defer srv.Close()
	a := newLANTestAgent(t, srv.URL)
	ctx := context.Background()

	out1, err := a.ListDevices(ctx)
	if err != nil || len(out1) != 1 || out1[0].ClientName != "one" {
		t.Fatalf("initial ListDevices: %+v err=%v", out1, err)
	}
	if calls, inm := backend.snapshot(); calls != 1 || inm != "" {
		t.Fatalf("first call should have no validator: calls=%d inm=%q", calls, inm)
	}

	// Mutating returned slices must never corrupt the cache.
	out1[0].ClientName = "mutated-by-caller"
	out1[0].ClientID = "mutated-id"
	out2, err := a.ListDevices(ctx)
	if err != nil || len(out2) != 1 || out2[0].ClientName != "one" || out2[0].ClientID != "cli_1" {
		t.Fatalf("304 ListDevices did not return clean cached data: %+v err=%v", out2, err)
	}
	if calls, inm := backend.snapshot(); calls != 2 || inm != `"v1"` {
		t.Fatalf("second call should send cached validator: calls=%d inm=%q", calls, inm)
	}
	out2[0].ClientName = "mutated-again"
	out3, err := a.ListDevices(ctx)
	if err != nil || len(out3) != 1 || out3[0].ClientName != "one" {
		t.Fatalf("cached slice was mutated through previous return: %+v err=%v", out3, err)
	}

	// Server-side change invalidates via 200 + new ETag.
	backend.set(200, `"v2"`, []protocol.ClientInfo{baseItem, {ClientID: "cli_2", ClientName: "two", DeviceType: "desktop"}})
	out4, err := a.ListDevices(ctx)
	if err != nil || len(out4) != 2 {
		t.Fatalf("updated list: %+v err=%v", out4, err)
	}
	if _, inm := backend.snapshot(); inm != `"v1"` {
		t.Fatalf("expected If-None-Match v1 on changed fetch, got %q", inm)
	}
	out5, err := a.ListDevices(ctx)
	if err != nil || len(out5) != 2 {
		t.Fatalf("expected 304 on v2, got %+v err=%v", out5, err)
	}
	if _, inm := backend.snapshot(); inm != `"v2"` || backend.mirror() != `"v2"` {
		t.Fatalf("expected If-None-Match and mirror header v2, got %q / %q", inm, backend.mirror())
	}

	// 5xx errors must not be masked by stale cache nor flush cache validators.
	backend.set(http.StatusInternalServerError, `"v2"`, nil)
	if got, err := a.ListDevices(ctx); err == nil || got != nil {
		t.Fatalf("500 must return error without cached list, got %+v err=%v", got, err)
	}
	backend.set(200, `"v2"`, []protocol.ClientInfo{baseItem, {ClientID: "cli_2", ClientName: "two", DeviceType: "desktop"}})
	if _, err := a.ListDevices(ctx); err != nil {
		t.Fatalf("304 after 500 should succeed from cache: %v", err)
	}

	// 401 and 403 invalidate cache and validators.
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		backend.set(code, `"v2"`, nil)
		_, err := a.ListDevices(ctx)
		var statusErr *httpStatusError
		if !errors.As(err, &statusErr) || statusErr.status != code {
			t.Fatalf("expected HTTP %d status error, got %v", code, err)
		}
		backend.set(200, `"v3"`, []protocol.ClientInfo{baseItem})
		if _, err := a.ListDevices(ctx); err != nil {
			t.Fatalf("refetch after %d failed: %v", code, err)
		}
		if _, inm := backend.snapshot(); inm != "" || backend.mirror() != "" {
			t.Fatalf("cache validator not invalidated after %d: inm=%q mirror=%q", code, inm, backend.mirror())
		}
		backend.set(200, `"v3"`, []protocol.ClientInfo{baseItem})
	}

	// Changing agentID must not reuse the old agent's ETag.
	a.credsMu.Lock()
	a.creds.AgentID = "ag_other"
	a.credsMu.Unlock()
	if _, err := a.ListDevices(ctx); err != nil {
		t.Fatal(err)
	}
	if _, inm := backend.snapshot(); inm != "" {
		t.Fatalf("agentID change reused validator: %q", inm)
	}

	// Changing ServerURL must not reuse the old URL's ETag.
	backend2 := &fakeClientsBackend{etag: `"other"`, items: []protocol.ClientInfo{baseItem}}
	srv2 := httptest.NewServer(http.HandlerFunc(backend2.handler))
	defer srv2.Close()
	a.cfg.ServerURL = srv2.URL
	if _, err := a.ListDevices(ctx); err != nil {
		t.Fatal(err)
	}
	if _, inm := backend2.snapshot(); inm != "" {
		t.Fatalf("ServerURL change reused validator: %q", inm)
	}
}

func TestLANPollPolicyIntervalsTTLAndJitter(t *testing.T) {
	a := &Agent{}
	for _, mode := range []int32{lanWSOffline, lanWSConnected} {
		a.wsPushState.Store(mode)
		interval, ttl := a.lanPollPolicy()
		if interval != 15*time.Second || ttl != 75*time.Second {
			t.Fatalf("mode %d: interval=%v ttl=%v, want 15s/75s", mode, interval, ttl)
		}
	}
	a.wsPushState.Store(lanWSPushCapable)
	interval, ttl := a.lanPollPolicy()
	if interval != 120*time.Second || ttl != 300*time.Second {
		t.Fatalf("push-capable policy: interval=%v ttl=%v, want 120s/300s", interval, ttl)
	}
	seen := map[time.Duration]bool{}
	for i := 0; i < 200; i++ {
		j := lanRefreshJitter(lanAuthorizationRefreshConnected)
		if j < 108*time.Second || j > 132*time.Second {
			t.Fatalf("push jitter out of bounds: %v", j)
		}
		seen[j] = true
		shortJ := lanRefreshJitter(lanAuthorizationRefresh)
		if shortJ < 13500*time.Millisecond || shortJ > 16500*time.Millisecond {
			t.Fatalf("fallback jitter out of bounds: %v", shortJ)
		}
	}
	if len(seen) < 10 {
		t.Fatalf("jitter appears constant (%d distinct values)", len(seen))
	}
}

func TestPollLANAuthorizationPushTTLAndImmediateRefresh(t *testing.T) {
	const keepID = "cli_keep"
	const dropID = "cli_drop"
	backend := &fakeClientsBackend{
		etag:     `"r1"`,
		items:    []protocol.ClientInfo{{ClientID: keepID}, {ClientID: dropID}},
		requests: make(chan struct{}, 16),
	}
	srv := httptest.NewServer(http.HandlerFunc(backend.handler))
	defer srv.Close()
	a := newLANTestAgent(t, srv.URL)
	a.direct = map[string]*directSession{}
	lifeCtx := func(client string) *directSession {
		ctx, cancel := context.WithCancel(context.Background())
		d := &directSession{id: "dir-" + client, client: client, ctx: ctx, cancel: cancel, active: true, persistent: true, created: time.Now().Add(-time.Minute), out: make(chan []byte, 1)}
		a.direct[client] = d
		return d
	}
	keepD, dropD := lifeCtx(keepID), lifeCtx(dropID)

	a.wsPushState.Store(lanWSPushCapable)
	auth := &lanAuthorization{refresh: make(chan struct{}, 1)}
	a.lanAuth.Store(auth)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.pollLANAuthorization(ctx, auth)

	waitFor := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}
	waitFor("initial roster fetch", func() bool {
		r := auth.roster.Load()
		return r != nil && r.clients[keepID] && r.clients[dropID]
	})
	if until := auth.roster.Load().until.Sub(time.Now()); until < 280*time.Second || until > 301*time.Second {
		t.Fatalf("push-capable roster TTL %v, want ~300s", until)
	}
	// Push-capable connection must not poll again on a 15s cadence (nor busy-loop).
	select {
	case <-backend.requests:
		// Drain the initial request signal that was already buffered.
	default:
	}
	select {
	case <-backend.requests:
		t.Fatal("unexpected extra poll without refresh signal or interval timer")
	case <-time.After(250 * time.Millisecond):
	}

	// Simulate a clients.changed hint after a revocation: refreshLANAuthorization
	// must fetch immediately, apply a short TTL (WS still push-capable -> push TTL),
	// and cancel the persistent direct session for the removed client.
	backend.set(200, `"r2"`, []protocol.ClientInfo{{ClientID: keepID}})
	a.refreshLANAuthorization()
	waitFor("immediate refresh after hint", func() bool {
		return !auth.permits(dropID, time.Now()) && auth.permits(keepID, time.Now())
	})
	if dropD.ctx.Err() == nil {
		t.Fatal("revoked client's active persistent direct session was not cancelled")
	}
	if keepD.ctx.Err() != nil {
		t.Fatal("still-authorized client's direct session was cancelled")
	}
	a.eventMu.Lock()
	_, stillMapped := a.direct[dropID]
	a.eventMu.Unlock()
	if stillMapped {
		t.Fatal("revoked client still present in direct session map")
	}
}

func TestSessionClientsChangedPushHookAndWSState(t *testing.T) {
	for _, tc := range []struct {
		name        string
		pushHeader  bool
		secureRelay bool
		wantState   int32
	}{
		{name: "push-capable", pushHeader: true, wantState: lanWSPushCapable},
		{name: "push-capable-secure-relay", pushHeader: true, secureRelay: true, wantState: lanWSPushCapable},
		{name: "old-server-no-push-header", pushHeader: false, wantState: lanWSConnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverConns := make(chan *websocket.Conn, 1)
			up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/agent/ws" {
					http.NotFound(w, r)
					return
				}
				hdr := http.Header{}
				if tc.pushHeader {
					hdr.Set(protocol.ClientsPushHeader, "1")
				}
				conn, err := up.Upgrade(w, r, hdr)
				if err != nil {
					return
				}
				serverConns <- conn
			}))
			defer srv.Close()

			a := newLANTestAgent(t, srv.URL)
			a.cfg.SecureRelay = tc.secureRelay
			auth := &lanAuthorization{refresh: make(chan struct{}, 4)}
			a.lanAuth.Store(auth)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			errCh := make(chan error, 1)
			go func() { errCh <- a.session(ctx, nil) }()

			var wsServer *websocket.Conn
			select {
			case wsServer = <-serverConns:
			case <-time.After(3 * time.Second):
				t.Fatal("agent did not connect to ws server")
			}
			defer wsServer.Close()

			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) && a.wsPushState.Load() != tc.wantState {
				time.Sleep(5 * time.Millisecond)
			}
			if got := a.wsPushState.Load(); got != tc.wantState || !a.Connected() {
				t.Fatalf("connected wsPushState=%d, want %d (Connected=%v)", got, tc.wantState, a.Connected())
			}
			// Initial WS connect signals an immediate refresh.
			select {
			case <-auth.refresh:
			case <-time.After(time.Second):
				t.Fatal("WS connect did not trigger refreshLANAuthorization")
			}

			// Unknown envelope types are safely ignored and do not trigger refresh.
			_ = wsServer.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if err := wsServer.WriteJSON(protocol.Envelope{Type: "future.unknown.type"}); err != nil {
				t.Fatal(err)
			}
			if err := wsServer.WriteJSON(protocol.Envelope{Type: protocol.TypeAgentStatus, Status: "connected"}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-auth.refresh:
				t.Fatal("unknown envelope type triggered LAN refresh")
			case <-time.After(100 * time.Millisecond):
			}

			// TypeClientsChanged triggers refreshLANAuthorization.
			if err := wsServer.WriteJSON(protocol.Envelope{Type: protocol.TypeClientsChanged}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-auth.refresh:
			case <-time.After(2 * time.Second):
				t.Fatal("clients.changed envelope did not trigger refreshLANAuthorization")
			}

			// Closing WS marks state offline and triggers reconnect-safe refresh.
			_ = wsServer.Close()
			select {
			case <-errCh:
			case <-time.After(3 * time.Second):
				t.Fatal("session did not exit after server close")
			}
			if a.wsPushState.Load() != lanWSOffline || a.Connected() {
				t.Fatalf("after disconnect wsPushState=%d Connected=%v, want offline", a.wsPushState.Load(), a.Connected())
			}
			select {
			case <-auth.refresh:
			default:
				t.Fatal("WS disconnect did not trigger refreshLANAuthorization")
			}
		})
	}
}
