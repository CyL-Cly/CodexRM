package server

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/store"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/gorilla/websocket"
)

func r7Enroll(t *testing.T, s *Server, installationID string) *store.AgentRecord {
	t.Helper()
	a, err := s.store.EnrollAgent(protocol.EnrollRequest{InstallationID: installationID, Name: installationID})
	if err != nil {
		t.Fatalf("enroll %s: %v", installationID, err)
	}
	return a
}

func r7ClaimClient(t *testing.T, s *Server, agentID string) *store.ClientRecord {
	t.Helper()
	pair, err := s.store.StartPairing(agentID, true)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := s.store.ClaimPairing(pair.PairingCode, "r7-phone", "mobile", "192.0.2.30")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func r7WaitAgentRegistered(t *testing.T, s *Server, agentID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.mu.RLock()
		ok := s.agents[agentID] != nil
		s.mu.RUnlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent peer %s was not registered in time", agentID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestR7PruneExpiredAgentsWiringAndSafety(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	s1, err := New(Config{DataDir: dir, AdminToken: "r7-admin"})
	if err != nil {
		t.Fatal(err)
	}

	stale := r7Enroll(t, s1, "r7-stale")
	online := r7Enroll(t, s1, "r7-online")
	withinGrace := r7Enroll(t, s1, "r7-within-grace")
	boundary := r7Enroll(t, s1, "r7-boundary")
	recent := r7Enroll(t, s1, "r7-recent")
	withClient := r7Enroll(t, s1, "r7-with-client")
	activePairAgent := r7Enroll(t, s1, "r7-active-pair")
	zeroExpiry := r7Enroll(t, s1, "r7-zero-expiry")

	// Leftover expired pairing on stale must be cleaned up with its agent.
	leftoverPair, err := s1.store.StartPairing(stale.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	keepPair, err := s1.store.StartPairing(activePairAgent.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = r7ClaimClient(t, s1, withClient.AgentID)
	s1.Close()

	// Set ExpiresAt values through state.json and reload via New so the test
	// exercises the real store hydration path without unexported store access.
	statePath := filepath.Join(dir, "state.json")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted struct {
		Agents   map[string]*store.AgentRecord   `json:"agents"`
		Clients  map[string]*store.ClientRecord  `json:"clients"`
		Pairings map[string]*store.PairingRecord `json:"pairings"`
	}
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	persisted.Agents[stale.AgentID].ExpiresAt = now.Add(-8 * 24 * time.Hour)
	persisted.Agents[online.AgentID].ExpiresAt = now.Add(-30 * 24 * time.Hour)
	persisted.Agents[withinGrace.AgentID].ExpiresAt = now.Add(-store.DefaultAgentPruneGrace + time.Hour)
	persisted.Agents[boundary.AgentID].ExpiresAt = now.Add(-store.DefaultAgentPruneGrace)
	persisted.Agents[recent.AgentID].ExpiresAt = now.Add(10 * 24 * time.Hour)
	persisted.Agents[withClient.AgentID].ExpiresAt = now.Add(-60 * 24 * time.Hour)
	persisted.Agents[activePairAgent.AgentID].ExpiresAt = now.Add(-30 * 24 * time.Hour)
	persisted.Agents[zeroExpiry.AgentID].ExpiresAt = time.Time{}
	persisted.Pairings[leftoverPair.PairingCode].ExpiresAt = now.Add(-time.Hour)
	persisted.Pairings[keepPair.PairingCode].ExpiresAt = now.Add(time.Hour)
	updatedRaw, err := json.Marshal(persisted)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, updatedRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	s2, err := New(Config{DataDir: dir, AdminToken: "r7-admin"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s2.Close() })
	// Mark online in store (Open resets Online=false on load).
	s2.store.SetAgentOnline(online.AgentID, true)

	logs := captureDiagLogs(t)
	count, err := s2.pruneExpiredAgents(now)
	if err != nil || count != 1 {
		t.Fatalf("pruneExpiredAgents = (%d, %v), want (1, nil)", count, err)
	}
	if _, err := s2.store.GetAgent(stale.AgentID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("stale expired offline agent was not removed: %v", err)
	}
	kept := map[string]string{
		"online":      online.AgentID,
		"withinGrace": withinGrace.AgentID,
		"boundary":    boundary.AgentID,
		"recent":      recent.AgentID,
		"withClient":  withClient.AgentID,
		"activePair":  activePairAgent.AgentID,
		"zeroExpiry":  zeroExpiry.AgentID,
	}
	for label, id := range kept {
		if _, err := s2.store.GetAgent(id); err != nil {
			t.Fatalf("agent %s should be preserved: %v", label, err)
		}
	}

	out := logs.String()
	if !strings.Contains(out, "pruned expired agents: count=1") {
		t.Fatalf("missing count-only prune log:\n%s", out)
	}
	for _, secret := range []string{
		stale.AgentID, online.AgentID, withinGrace.AgentID, withClient.AgentID,
		stale.Token, online.Token, s2.cfg.AdminToken,
	} {
		if secret != "" && strings.Contains(out, secret) {
			t.Fatalf("prune log leaked %q:\n%s", secret, out)
		}
	}

	// Verify leftover pairing removal and atomic persistence on disk.
	onDisk, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var after struct {
		Agents   map[string]*store.AgentRecord   `json:"agents"`
		Pairings map[string]*store.PairingRecord `json:"pairings"`
	}
	if err := json.Unmarshal(onDisk, &after); err != nil {
		t.Fatal(err)
	}
	if _, ok := after.Agents[stale.AgentID]; ok {
		t.Fatal("stale agent still present in persisted state.json")
	}
	if _, ok := after.Pairings[leftoverPair.PairingCode]; ok {
		t.Fatal("leftover pairing of pruned agent still present in state.json")
	}
	if _, ok := after.Pairings[keepPair.PairingCode]; !ok {
		t.Fatal("active pairing of preserved agent was deleted")
	}

	// Idempotent second run removes nothing and emits no success log line.
	beforeSecond := logs.String()
	count, err = s2.pruneExpiredAgents(now)
	if err != nil || count != 0 {
		t.Fatalf("second pruneExpiredAgents = (%d, %v), want (0, nil)", count, err)
	}
	if delta := strings.TrimPrefix(logs.String(), beforeSecond); strings.Contains(delta, "pruned expired agents: count=") {
		t.Fatalf("zero-count prune emitted success log: %q", delta)
	}
	s2.Close()

	// Reopen from disk to confirm persisted state reloads cleanly.
	s3, err := New(Config{DataDir: dir, AdminToken: "r7-admin"})
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Close()
	if _, err := s3.store.GetAgent(stale.AgentID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("stale agent resurrected on reload: %v", err)
	}
	for label, id := range kept {
		if _, err := s3.store.GetAgent(id); err != nil {
			t.Fatalf("agent %s missing after reload: %v", label, err)
		}
	}
}

func TestR7PruneInactiveClientsNotifiesOnlineAgents(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), AdminToken: "r7-admin"})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(s.Handler())
	t.Cleanup(func() { s.Close(); h.Close() })

	a := r7Enroll(t, s, "r7-notify-agent")
	client := r7ClaimClient(t, s, a.AgentID)

	wsURL := "ws" + strings.TrimPrefix(h.URL, "http") + "/api/v1/agent/ws"
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Authorization": []string{"Bearer " + a.Token}})
	if err != nil {
		t.Fatalf("agent ws dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if resp == nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("agent ws status = %v, want 101", resp)
	}
	r7WaitAgentRegistered(t, s, a.AgentID)

	if err := s.store.RecordClientConnection(client.ClientID, "192.0.2.30", time.Now().Add(-store.ClientRetention-2*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	if err := s.pruneInactiveClients(time.Now()); err != nil {
		t.Fatal(err)
	}
	if rows := s.store.ListClients(a.AgentID); len(rows) != 0 {
		t.Fatalf("inactive client not pruned: %d rows remain", len(rows))
	}

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var env protocol.Envelope
	if err := conn.ReadJSON(&env); err != nil {
		t.Fatalf("online agent did not receive clients.changed push: %v", err)
	}
	if env.Type != protocol.TypeClientsChanged {
		t.Fatalf("agent push type = %q, want %q", env.Type, protocol.TypeClientsChanged)
	}

	// A no-op prune (removed == 0) must not push clients.changed.
	if err := s.pruneInactiveClients(time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	_, _, err = conn.ReadMessage()
	var netErr net.Error
	if err == nil || !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("expected read timeout after no-op prune, got %v", err)
	}
}

func TestR7DeleteClientErrorAccuracy(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), AdminToken: "r7-admin"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	a := r7Enroll(t, s, "r7-del-agent")
	other := r7Enroll(t, s, "r7-del-other")
	c1 := r7ClaimClient(t, s, a.AgentID)
	c2 := r7ClaimClient(t, s, a.AgentID)

	doDelete := func(agentToken, clientID string) (int, map[string]any, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/agent/clients/"+clientID, nil)
		req.Header.Set("Authorization", "Bearer "+agentToken)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("non-JSON delete response %q: %v", rec.Body.String(), err)
		}
		return rec.Code, body, rec.Body.String()
	}

	// Unknown client -> 404 client_not_found.
	status, body, _ := doDelete(a.Token, "r7-missing-client")
	if status != http.StatusNotFound || body["code"] != "client_not_found" || body["error"] != "client not found" {
		t.Fatalf("unknown client delete = %d %v, want 404 client_not_found", status, body)
	}

	// Another agent's client -> 404 client_not_found (no existence leak).
	status, body, _ = doDelete(other.Token, c1.ClientID)
	if status != http.StatusNotFound || body["code"] != "client_not_found" {
		t.Fatalf("cross-agent delete = %d %v, want 404 client_not_found", status, body)
	}

	// Happy path -> 200.
	status, _, raw := doDelete(a.Token, c1.ClientID)
	if status != http.StatusOK {
		t.Fatalf("delete existing client = %d %s, want 200", status, raw)
	}

	// Simulate real persistence failure on existing client c2. Closing the store
	// makes persistShapeLocked return os.ErrClosed while AuthenticateAgent and
	// lookup of c2 in memory still succeed.
	logs := captureDiagLogs(t)
	if err := s.store.Close(); err != nil {
		t.Fatal(err)
	}
	status, body, raw = doDelete(a.Token, c2.ClientID)
	if status != http.StatusInternalServerError || body["code"] != "internal_error" || body["error"] != "failed to delete client" {
		t.Fatalf("persistence failure delete = %d %v, want 500 internal_error", status, body)
	}
	if strings.Contains(raw, "closed") || strings.Contains(raw, "state.json") {
		t.Fatalf("500 response leaked internal error details: %s", raw)
	}
	out := logs.String()
	if !strings.Contains(out, "delete client failed:") {
		t.Fatalf("missing sanitized internal error log for 500 delete:\n%s", out)
	}
	for _, secret := range []string{a.Token, c2.Token, a.AgentID, c2.ClientID} {
		if strings.Contains(out, secret) {
			t.Fatalf("delete error log leaked %q:\n%s", secret, out)
		}
	}
	// Failed persistence must leave c2 in live memory (not silently deleted).
	stillThere := false
	for _, row := range s.store.ListClients(a.AgentID) {
		if row.ClientID == c2.ClientID {
			stillThere = true
		}
	}
	if !stillThere {
		t.Fatal("client c2 was removed from memory despite persistence failure")
	}
}

func TestR7WebSocketSubprotocolTokenSafety(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), AdminToken: "r7-admin"})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(s.Handler())
	t.Cleanup(func() { s.Close(); h.Close() })

	a := r7Enroll(t, s, "r7-subproto-agent")
	pair, err := s.store.StartPairing(a.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := s.store.ClaimPairing(pair.PairingCode, "r7-subproto-client", "browser")
	if err != nil {
		t.Fatal(err)
	}

	logs := captureDiagLogs(t)
	wsBase := "ws" + strings.TrimPrefix(h.URL, "http")

	okCases := []struct {
		name       string
		path       string
		token      string
		wantAuthOK string
		rawHeader  bool
	}{
		{
			name:       "agent dialer subprotocols",
			path:       "/api/v1/agent/ws",
			token:      a.Token,
			wantAuthOK: "auth_ok role=agent endpoint=/api/v1/agent/ws auth_via=subprotocol",
		},
		{
			name:       "agent default dialer header",
			path:       "/api/v1/agent/ws",
			token:      a.Token,
			wantAuthOK: "auth_ok role=agent endpoint=/api/v1/agent/ws auth_via=subprotocol",
			rawHeader:  true,
		},
		{
			name:       "client dialer subprotocols",
			path:       "/api/v1/client/ws",
			token:      c.Token,
			wantAuthOK: "auth_ok role=client endpoint=/api/v1/client/ws auth_via=subprotocol",
		},
	}

	for _, tc := range okCases {
		t.Run(tc.name, func(t *testing.T) {
			protos := []string{"codexrm", "codexrm.token." + tc.token}
			var (
				conn *websocket.Conn
				resp *http.Response
				err  error
			)
			if tc.rawHeader {
				conn, resp, err = websocket.DefaultDialer.Dial(wsBase+tc.path, http.Header{
					"Sec-WebSocket-Protocol": []string{strings.Join(protos, ", ")},
				})
			} else {
				d := *websocket.DefaultDialer
				d.Subprotocols = protos
				conn, resp, err = d.Dial(wsBase+tc.path, nil)
			}
			if err != nil {
				t.Fatalf("subprotocol WS dial failed: %v", err)
			}
			defer conn.Close()
			if resp == nil || resp.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("status = %v, want 101", resp)
			}
			gotProtos := resp.Header.Values("Sec-WebSocket-Protocol")
			if len(gotProtos) != 1 || gotProtos[0] != "codexrm" {
				t.Fatalf("Sec-WebSocket-Protocol response = %q, want exactly [codexrm]", gotProtos)
			}
			if conn.Subprotocol() != "codexrm" {
				t.Fatalf("conn.Subprotocol() = %q, want codexrm", conn.Subprotocol())
			}
			for key, values := range resp.Header {
				for _, v := range values {
					if strings.Contains(v, tc.token) || strings.Contains(v, "codexrm.token.") {
						t.Fatalf("response header %s leaked token subprotocol: %q", key, v)
					}
				}
			}
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "done"), time.Now().Add(time.Second))
		})
	}

	badCanary := "CANARY_R7_SUBPROTO_SECRET_0123456789abcdef"
	for _, tc := range []struct {
		role string
		path string
	}{
		{role: "agent", path: "/api/v1/agent/ws"},
		{role: "client", path: "/api/v1/client/ws"},
	} {
		d := *websocket.DefaultDialer
		d.Subprotocols = []string{"codexrm", "codexrm.token." + badCanary}
		conn, resp, err := d.Dial(wsBase+tc.path, nil)
		if conn != nil {
			_ = conn.Close()
		}
		if err == nil {
			t.Fatalf("invalid canary subprotocol unexpectedly authenticated on %s", tc.path)
		}
		if resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("invalid canary status = %v, want 401", resp)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if strings.Contains(string(body), badCanary) {
			t.Fatalf("401 body echoed canary: %s", body)
		}
		wantFail := "auth_fail role=" + tc.role + " endpoint=" + tc.path + " status=401 code=unauthorized auth_via=subprotocol"
		if !strings.Contains(logs.String(), wantFail) {
			t.Fatalf("missing %q in logs:\n%s", wantFail, logs.String())
		}
	}

	out := logs.String()
	for _, want := range []string{
		"auth_ok role=agent endpoint=/api/v1/agent/ws auth_via=subprotocol",
		"auth_ok role=client endpoint=/api/v1/client/ws auth_via=subprotocol",
		"auth_fail role=agent endpoint=/api/v1/agent/ws status=401 code=unauthorized auth_via=subprotocol",
		"auth_fail role=client endpoint=/api/v1/client/ws status=401 code=unauthorized auth_via=subprotocol",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("logs missing %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{badCanary, a.Token, c.Token, "codexrm.token."} {
		if strings.Contains(out, secret) {
			t.Fatalf("WS auth logs leaked secret/subprotocol value %q:\n%s", secret, out)
		}
	}
}
