package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/store"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/release"
	"github.com/gorilla/websocket"
)

var r6IPSeq atomic.Int64

func r6IP() string {
	return fmt.Sprintf("198.51.100.%d", 1+r6IPSeq.Add(1)%250)
}

func newR6Server(t *testing.T, cfg Config) (*Server, *httptest.Server, *store.AgentRecord) {
	t.Helper()
	if cfg.DataDir == "" {
		cfg.DataDir = t.TempDir()
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(s.Handler())
	t.Cleanup(func() { s.Close(); h.Close() })
	a, err := s.store.EnrollAgent(protocol.EnrollRequest{InstallationID: "r6-" + t.Name()})
	if err != nil {
		t.Fatal(err)
	}
	return s, h, a
}

func r6ClaimHTTP(t *testing.T, h *httptest.Server, payload map[string]any) (int, http.Header, []byte) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	resp, data := r3Do(t, http.MethodPost, h.URL+"/api/v1/client/claim", "", body, http.Header{"X-Real-IP": []string{r6IP()}})
	return resp.StatusCode, resp.Header, data
}

func r6Object(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("invalid JSON response %q: %v", data, err)
	}
	return m
}

func r6RequireCode(t *testing.T, status, wantStatus int, data []byte, wantCode string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status=%d want %d body=%s", status, wantStatus, data)
	}
	m := r6Object(t, data)
	if m["code"] != wantCode {
		t.Fatalf("code=%v want %q body=%s", m["code"], wantCode, data)
	}
	msg, ok := m["error"].(string)
	if !ok || strings.TrimSpace(msg) == "" {
		t.Fatalf("missing legacy non-empty string error field: %s", data)
	}
}

func r6WSDial(rawURL string, header http.Header) (*websocket.Conn, *http.Response, []byte, error) {
	conn, resp, err := websocket.DefaultDialer.Dial(rawURL, header)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return conn, resp, data, err
	}
	return conn, resp, nil, err
}

func TestR6HealthzRouteParity(t *testing.T) {
	s, h, _ := newR6Server(t, Config{AdminToken: "r6-admin"})
	respV1, bodyV1 := r3Do(t, http.MethodGet, h.URL+"/api/v1/health", "", nil, nil)
	respHz, bodyHz := r3Do(t, http.MethodGet, h.URL+"/healthz", "", nil, nil)

	if respV1.StatusCode != http.StatusOK || respHz.StatusCode != http.StatusOK {
		t.Fatalf("health statuses: v1=%d healthz=%d", respV1.StatusCode, respHz.StatusCode)
	}
	if cc := respHz.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("/healthz Cache-Control=%q want no-store", cc)
	}
	if ct := respHz.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("/healthz Content-Type=%q", ct)
	}
	if !bytes.Equal(bodyV1, bodyHz) {
		t.Fatalf("body mismatch: v1=%s healthz=%s", bodyV1, bodyHz)
	}
	var health release.ServerHealth
	if err := json.Unmarshal(bodyHz, &health); err != nil {
		t.Fatal(err)
	}
	if !health.OK || health.Service != "codexrm" || health.ProtocolVersion != protocol.Version {
		t.Fatalf("unexpected health payload: %+v", health)
	}

	// Direct-port plain HTTP from a non-loopback address must also serve healthz.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18080/healthz", nil)
	req.RemoteAddr = "203.0.113.77:45678"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || rec.Body.String() != string(bodyHz) {
		t.Fatalf("direct healthz: status=%d cc=%q body=%s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
	}
}

func TestR6StaticCacheControlHeaders(t *testing.T) {
	webDir := t.TempDir()
	files := map[string]string{
		"index.html":           "<html>ok</html>",
		"favicon.ico":          "icon-bytes",
		"robots.txt":           "User-agent: *\n",
		"release-history.json": `[{"versionName":"1.0"}]`,
		"sw.js":                "self.addEventListener('install',()=>{})",
		"app.js":               "console.log('ok')",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(webDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, h, _ := newR6Server(t, Config{WebDir: webDir, TrustLoopbackWebProxy: true})

	for path, wantCC := range map[string]string{
		"/favicon.ico":          "public, max-age=86400",
		"/robots.txt":           "public, max-age=86400",
		"/release-history.json": "no-cache",
	} {
		req, err := http.NewRequest(http.MethodGet, h.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Forwarded-Proto", "https")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, resp.StatusCode, data)
		}
		if got := resp.Header.Get("Cache-Control"); got != wantCC {
			t.Fatalf("%s Cache-Control=%q want %q", path, got, wantCC)
		}
		if string(data) != files[strings.TrimPrefix(path, "/")] {
			t.Fatalf("%s body mismatch: %q", path, data)
		}
	}

	for _, tc := range []struct {
		target string
		wantCC string
	}{
		{"/favicon.ico", "public, max-age=86400"},
		{"/robots.txt", "public, max-age=86400"},
		{"/release-history.json", "no-cache"},
		{"/sw.js", "no-cache"},
		{"/manifest.webmanifest", "no-cache"},
		{"/icons/icon-192.png", "public, max-age=86400"},
		{"/app.js?v=20261227-1", "public, max-age=31536000, immutable"},
		{"/api/v1/health", "no-store"},
		{"/other.txt", ""},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.target, nil)
		rec := httptest.NewRecorder()
		staticResponseHeaders(rec, req)
		if got := rec.Header().Get("Cache-Control"); got != tc.wantCC {
			t.Fatalf("staticResponseHeaders(%s) Cache-Control=%q want %q", tc.target, got, tc.wantCC)
		}
	}
}

func TestR6ClaimCodesAndStatuses(t *testing.T) {
	s, h, a := newR6Server(t, Config{AdminToken: "r6-admin"})
	logs := captureDiagLogs(t)

	const missingCode = "missing-CANARY-PAIRING-CODE-404"
	status, _, body := r6ClaimHTTP(t, h, map[string]any{"code": missingCode})
	r6RequireCode(t, status, 404, body, "pairing_not_found")

	pair, err := s.store.StartPairing(a.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	status, _, body = r6ClaimHTTP(t, h, map[string]any{"code": pair.PairingCode, "clientName": "first"})
	if status != http.StatusOK {
		t.Fatalf("first claim failed: %d %s", status, body)
	}
	status, _, body = r6ClaimHTTP(t, h, map[string]any{"code": pair.PairingCode, "clientName": "second"})
	r6RequireCode(t, status, 409, body, "pairing_claimed")

	securePair, err := s.store.StartSecurePairing(a.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{http.StatusOK, http.StatusConflict} {
		payload, _ := json.Marshal(map[string]string{"route": securePair.PairingCode, "deviceType": "desktop"})
		resp, data := r3Do(t, http.MethodPost, h.URL+"/api/v2/client/route", "", payload, http.Header{"X-Real-IP": []string{r6IP()}})
		if resp.StatusCode != want {
			t.Fatalf("secure claim %d status=%d body=%s", i, resp.StatusCode, data)
		}
		if want == http.StatusConflict {
			r6RequireCode(t, resp.StatusCode, 409, data, "pairing_claimed")
		}
	}

	// 410 and 429 mappings plus wrapped sentinel errors on writeClaimResult.
	for _, tc := range []struct {
		err      error
		wantCode string
		wantHTTP int
	}{
		{store.ErrNotFound, "pairing_not_found", 404},
		{store.ErrExpired, "pairing_expired", 410},
		{store.ErrAlreadyClaimed, "pairing_claimed", 409},
		{store.ErrCapacity, "capacity_exceeded", 429},
		{fmt.Errorf("wrapped: %w", store.ErrExpired), "pairing_expired", 410},
		{errors.New("unexpected store failure"), "claim_failed", 400},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/client/claim", nil)
		rec := httptest.NewRecorder()
		s.writeClaimResult(rec, req, nil, nil, tc.err, time.Now())
		r6RequireCode(t, rec.Code, tc.wantHTTP, rec.Body.Bytes(), tc.wantCode)
	}

	out := logs.String()
	if strings.Contains(out, missingCode) || strings.Contains(out, pair.PairingCode) {
		t.Fatalf("claim_fail logs leaked pairing code:\n%s", out)
	}
	if !strings.Contains(out, "claim_fail role=client endpoint=/api/v1/client/claim status=404 code=pairing_not_found auth_via=") {
		t.Fatalf("missing structured 404 claim_fail log:\n%s", out)
	}
	if !strings.Contains(out, "claim_fail role=client endpoint=/api/v2/client/route status=409 code=pairing_claimed") {
		t.Fatalf("missing structured secure-route claim_fail log:\n%s", out)
	}
}

func TestR6ClaimExpiredEndToEnd410(t *testing.T) {
	dir := t.TempDir()
	s1, err := New(Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s1.store.EnrollAgent(protocol.EnrollRequest{InstallationID: "r6-expired-agent"})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := s1.store.StartPairing(a.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	s1.Close()

	statePath := filepath.Join(dir, "state.json")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Agents   map[string]*store.AgentRecord   `json:"agents"`
		Clients  map[string]*store.ClientRecord  `json:"clients"`
		Pairings map[string]*store.PairingRecord `json:"pairings"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	state.Pairings[pair.PairingCode].ExpiresAt = time.Now().UTC().Add(-time.Minute)
	raw, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	s2, err := New(Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	h2 := httptest.NewServer(s2.Handler())
	t.Cleanup(func() { s2.Close(); h2.Close() })

	status, _, body := r6ClaimHTTP(t, h2, map[string]any{"code": pair.ManualPairingCode})
	r6RequireCode(t, status, 410, body, "pairing_expired")
	status, _, body = r6ClaimHTTP(t, h2, map[string]any{"code": pair.PairingCode})
	r6RequireCode(t, status, 410, body, "pairing_expired")
}

func TestR6UnauthorizedCodesOnRevokeListAndWS(t *testing.T) {
	s, h, a := newR6Server(t, Config{AdminToken: "r6-admin-key"})

	resp, body := r3Do(t, http.MethodPost, h.URL+"/api/v1/client/revoke", "invalid-revoke-token", []byte(`{}`), nil)
	r6RequireCode(t, resp.StatusCode, 401, body, "unauthorized")
	if m := r6Object(t, body); m["error"] != "unauthorized" {
		t.Fatalf("unauthorized error message changed: %s", body)
	}

	resp, body = r3Do(t, http.MethodGet, h.URL+"/api/v1/agents", "", nil, nil)
	r6RequireCode(t, resp.StatusCode, 401, body, "unauthorized")
	resp, body = r3Do(t, http.MethodGet, h.URL+"/api/v1/agents", "wrong-token", nil, nil)
	r6RequireCode(t, resp.StatusCode, 401, body, "unauthorized")

	// Admin token and valid client token still work on /api/v1/agents.
	resp, _ = r3Do(t, http.MethodGet, h.URL+"/api/v1/agents", "r6-admin-key", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin list status=%d", resp.StatusCode)
	}

	wsBase := "ws" + strings.TrimPrefix(h.URL, "http")
	conn, wsResp, data, err := r6WSDial(wsBase+"/api/v1/agent/ws", http.Header{"Authorization": []string{"Bearer bad-agent-ws"}})
	if err == nil || conn != nil {
		t.Fatal("invalid agent ws unexpectedly connected")
	}
	if wsResp == nil || wsResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("agent ws status: %+v err=%v", wsResp, err)
	}
	r6RequireCode(t, wsResp.StatusCode, 401, data, "unauthorized")

	conn, wsResp, data, err = r6WSDial(wsBase+"/api/v1/client/ws?token=bad-client-ws-query", nil)
	if err == nil || conn != nil {
		t.Fatal("invalid client ws unexpectedly connected")
	}
	if wsResp == nil {
		t.Fatalf("client ws missing response: %v", err)
	}
	r6RequireCode(t, wsResp.StatusCode, 401, data, "unauthorized")

	// Revoke still invalidates real tokens (auth is not weakened).
	pair, err := s.store.StartPairing(a.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := s.store.ClaimPairing(pair.PairingCode, "phone", "mobile")
	if err != nil {
		t.Fatal(err)
	}
	resp, _ = r3Do(t, http.MethodGet, h.URL+"/api/v1/agents", c.Token, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("client token list status=%d", resp.StatusCode)
	}
	resp, _ = r3Do(t, http.MethodPost, h.URL+"/api/v1/client/revoke", c.Token, []byte(`{}`), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid revoke status=%d", resp.StatusCode)
	}
	resp, body = r3Do(t, http.MethodPost, h.URL+"/api/v1/client/revoke", c.Token, []byte(`{}`), nil)
	r6RequireCode(t, resp.StatusCode, 401, body, "unauthorized")
}

func TestR6ClientWSSecureRepairRequired(t *testing.T) {
	dir := t.TempDir()
	s1, err := New(Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s1.store.EnrollAgent(protocol.EnrollRequest{InstallationID: "r6-secure-repair"})
	if err != nil {
		t.Fatal(err)
	}
	legacyPair, err := s1.store.StartPairing(a.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	legacy, _, err := s1.store.ClaimPairing(legacyPair.PairingCode, "legacy-phone", "mobile")
	if err != nil {
		t.Fatal(err)
	}
	s1.Close()

	s2, err := New(Config{DataDir: dir, RequireSecureClients: true})
	if err != nil {
		t.Fatal(err)
	}
	h2 := httptest.NewServer(s2.Handler())
	t.Cleanup(func() { s2.Close(); h2.Close() })

	logs := captureDiagLogs(t)
	wsURL := "ws" + strings.TrimPrefix(h2.URL, "http") + "/api/v1/client/ws"
	conn, wsResp, data, err := r6WSDial(wsURL, http.Header{"Authorization": []string{"Bearer " + legacy.Token}})
	if err == nil || conn != nil {
		t.Fatal("legacy non-secure client connected despite RequireSecureClients")
	}
	if wsResp == nil {
		t.Fatalf("missing handshake response: %v", err)
	}
	r6RequireCode(t, wsResp.StatusCode, 401, data, "secure_repair_required")
	if m := r6Object(t, data); m["error"] != "re-pair with a secure code" {
		t.Fatalf("error message changed: %v", m["error"])
	}

	// A secure client still upgrades normally.
	sp, err := s2.store.StartSecurePairing(a.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	secureClient, _, err := s2.store.ClaimSecureRoute(sp.PairingCode, "secure-phone", "mobile", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	okConn, okResp, okData, err := r6WSDial(wsURL, http.Header{"Authorization": []string{"Bearer " + secureClient.Token}})
	if err != nil || okResp == nil || okResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("secure client ws failed: resp=%v err=%v body=%s", okResp, err, okData)
	}
	_ = okConn.Close()

	out := logs.String()
	if !strings.Contains(out, "auth_fail role=client endpoint=/api/v1/client/ws status=401 code=secure_repair_required auth_via=header") {
		t.Fatalf("missing secure_repair_required auth_fail log:\n%s", out)
	}
	if strings.Contains(out, legacy.Token) || strings.Contains(out, secureClient.Token) {
		t.Fatal("client token leaked into auth/ws logs")
	}
}

func TestR6BearerWithSource(t *testing.T) {
	for _, tc := range []struct {
		name       string
		target     string
		authHeader string
		subproto   string
		wantToken  string
		wantSource string
	}{
		{"header", "/ws", "Bearer tok_header", "", "tok_header", "header"},
		{"header case insensitive", "/ws", "bearer tok_lower", "", "tok_lower", "header"},
		{"header precedence", "/ws?token=tok_q", "Bearer tok_h", "codexrm,codexrm.token.tok_s", "tok_h", "header"},
		{"subprotocol", "/ws", "", "codexrm, codexrm.token.tok_sub", "tok_sub", "subprotocol"},
		{"subprotocol precedence", "/ws?token=tok_q", "", "codexrm.token.tok_sub", "tok_sub", "subprotocol"},
		{"query", "/ws?token=tok_q", "", "", "tok_q", "query"},
		{"empty query", "/ws?token=", "", "", "", "none"},
		{"basic auth ignored", "/ws", "Basic dXNlcjpwYXNz", "", "", "none"},
		{"none", "/ws", "", "codexrm", "", "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			if tc.subproto != "" {
				req.Header.Set("Sec-WebSocket-Protocol", tc.subproto)
			}
			gotToken, gotSource := bearerWithSource(req)
			if gotToken != tc.wantToken || gotSource != tc.wantSource {
				t.Fatalf("bearerWithSource=(%q,%q) want (%q,%q)", gotToken, gotSource, tc.wantToken, tc.wantSource)
			}
			if legacy := bearer(req); legacy != tc.wantToken {
				t.Fatalf("legacy bearer()=%q want %q", legacy, tc.wantToken)
			}
		})
	}
}

func TestR6StructuredDiagnosticsAndTokenCanaryPrivacy(t *testing.T) {
	s, h, a := newR6Server(t, Config{AdminToken: "admin-CANARY-TOKEN-778899"})
	pair, err := s.store.StartPairing(a.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	client, _, err := s.store.ClaimPairing(pair.PairingCode, "diag-client", "mobile")
	if err != nil {
		t.Fatal(err)
	}

	logs := captureDiagLogs(t)
	const (
		canaryHeader = "CANARY_HEADER_SECRET_abcdef0123456789"
		canaryQuery  = "CANARY_QUERY_SECRET_9876543210fedcba"
		canarySub    = "CANARY_SUBPROTO_SECRET_112233445566"
		canaryPair   = "CANARY_PAIRING_SECRET_QWERTY99"
	)
	wsBase := "ws" + strings.TrimPrefix(h.URL, "http")

	if conn, _, _, err := r6WSDial(wsBase+"/api/v1/client/ws?token="+canaryQuery, nil); err == nil {
		conn.Close()
		t.Fatal("expected query token auth failure")
	}
	if conn, _, _, err := r6WSDial(wsBase+"/api/v1/agent/ws", http.Header{"Authorization": []string{"Bearer " + canaryHeader}}); err == nil {
		conn.Close()
		t.Fatal("expected agent ws auth failure")
	}
	r3Do(t, http.MethodPost, h.URL+"/api/v1/client/revoke", canaryHeader, []byte(`{}`), http.Header{"X-Real-IP": []string{"198.51.100.201"}})
	r3Do(t, http.MethodGet, h.URL+"/api/v1/agents", "", nil, http.Header{"Sec-WebSocket-Protocol": []string{"codexrm.token." + canarySub}, "X-Real-IP": []string{"198.51.100.202"}})
	r3Do(t, http.MethodPost, h.URL+"/api/v1/client/claim", "", []byte(`{"code":"`+canaryPair+`"}`), http.Header{"X-Real-IP": []string{"198.51.100.203"}})

	// Authenticated client WS closed with Going Away (1001).
	clientConn, clientResp, _, err := r6WSDial(wsBase+"/api/v1/client/ws", http.Header{"Authorization": []string{"Bearer " + client.Token}})
	if err != nil || clientResp == nil || clientResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("client ws dial failed: resp=%v err=%v", clientResp, err)
	}
	_ = clientConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_ = clientConn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1001, "bye"), time.Now().Add(time.Second))
	_, _, _ = clientConn.ReadMessage()
	_ = clientConn.Close()

	// Authenticated agent WS closed normally (1000).
	agentConn, agentResp, _, err := r6WSDial(wsBase+"/api/v1/agent/ws", http.Header{"Sec-WebSocket-Protocol": []string{"codexrm, codexrm.token." + a.Token}})
	if err != nil || agentResp == nil || agentResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("agent ws dial failed: resp=%v err=%v", agentResp, err)
	}
	_ = agentConn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1000, "done"), time.Now().Add(time.Second))
	_ = agentConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, _, _ = agentConn.ReadMessage()
	_ = agentConn.Close()

	wantSubstrings := []string{
		"auth_fail role=client endpoint=/api/v1/client/ws status=401 code=unauthorized auth_via=query",
		"auth_fail role=agent endpoint=/api/v1/agent/ws status=401 code=unauthorized auth_via=header",
		"auth_fail role=client endpoint=/api/v1/client/revoke status=401 code=unauthorized auth_via=header",
		"auth_fail role=client endpoint=/api/v1/agents status=401 code=unauthorized auth_via=subprotocol",
		"claim_fail role=client endpoint=/api/v1/client/claim status=404 code=pairing_not_found",
		"ws_close role=client endpoint=/api/v1/client/ws close_code=1001 dur_ms=",
		"ws_close role=agent endpoint=/api/v1/agent/ws close_code=1000 dur_ms=",
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		out := logs.String()
		missing := ""
		for _, want := range wantSubstrings {
			if !strings.Contains(out, want) {
				missing = want
				break
			}
		}
		if missing == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for log %q; logs:\n%s", missing, out)
		}
		time.Sleep(20 * time.Millisecond)
	}

	out := logs.String()
	for _, secret := range []string{canaryHeader, canaryQuery, canarySub, canaryPair, client.Token, a.Token, "admin-CANARY-TOKEN-778899", "198.51.100.201", "198.51.100.202", "198.51.100.203"} {
		if strings.Contains(out, secret) {
			t.Fatalf("diagnostic logs leaked secret/IP %q:\n%s", secret, out)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.HasPrefix(line, "auth_fail ") || strings.HasPrefix(line, "claim_fail ") {
			for _, field := range []string{"role=", "endpoint=", "status=", "code=", "auth_via=", "dur_ms="} {
				if !strings.Contains(line, field) {
					t.Fatalf("diagnostic line missing %s: %s", field, line)
				}
			}
		}
		if strings.HasPrefix(line, "ws_close ") {
			for _, field := range []string{"role=", "endpoint=", "close_code=", "dur_ms="} {
				if !strings.Contains(line, field) {
					t.Fatalf("ws_close line missing %s: %s", field, line)
				}
			}
		}
	}
}

func r6DirectPeer(role protocol.Role, id, agentID string) *peer {
	return &peer{
		id: id, role: role, agentID: agentID, directIP: netip.MustParseAddr("203.0.113.50"),
		directCapable: true, send: make(chan []byte, 128), closed: make(chan struct{}),
	}
}

func TestR6SweepExpiredDirect(t *testing.T) {
	now := time.Now()
	agent := r6DirectPeer(protocol.RoleAgent, "peer-agent-r6", "ag-r6")
	agentToken := "agent-token-CANARY-SWEEP"
	agent.token = agentToken

	newClient := func(cid, pairID string, started, deadline time.Time, active, persistent bool) *peer {
		c := r6DirectPeer(protocol.RoleClient, "peer-"+cid, agent.agentID)
		c.clientID = cid
		c.token = "client-token-CANARY-" + cid
		p := &directPair{
			id: pairID, agent: agent, startedAt: started, deadline: deadline,
			active: active, persistent: persistent, clientOffer: true, agentOffer: true,
			agentMapping: "none", clientMapping: "none",
		}
		c.direct = p
		return c
	}

	cStalled := newClient("c-stalled", "pair-stalled-expired", now.Add(-30*time.Second), now.Add(-time.Second), false, false)
	cLeaseExpired := newClient("c-lease", "pair-lease-expired", now.Add(-60*time.Second), now.Add(-time.Second), true, false)
	cPersist := newClient("c-persist", "pair-persistent-active", now.Add(-time.Hour), now.Add(-time.Minute), true, true)
	cFresh := newClient("c-fresh", "pair-fresh-not-expired", now, now.Add(10*time.Second), false, false)
	cByAgentOnly := newClient("c-orphan", "pair-orphan-expired", now.Add(-30*time.Second), now.Add(-time.Second), false, false)

	s := &Server{
		stun:    []string{"192.0.2.1:3478"},
		agents:  map[string]*peer{agent.agentID: agent},
		clients: map[string]*peer{cStalled.clientID: cStalled, cLeaseExpired.clientID: cLeaseExpired, cPersist.clientID: cPersist, cFresh.clientID: cFresh},
		byAgent: map[string]map[string]*peer{agent.agentID: {
			cStalled.clientID: cStalled, cLeaseExpired.clientID: cLeaseExpired, cPersist.clientID: cPersist, cFresh.clientID: cFresh, cByAgentOnly.clientID: cByAgentOnly,
		}},
	}

	logs := captureDiagLogs(t)
	s.mu.Lock()
	s.sweepExpiredDirect(now)
	s.mu.Unlock()

	for _, c := range []*peer{cStalled, cLeaseExpired, cByAgentOnly} {
		if c.direct != nil {
			t.Fatalf("expired pair %s still attached", c.clientID)
		}
	}
	if cPersist.direct == nil || cPersist.direct.id != "pair-persistent-active" {
		t.Fatal("independent persistent pair was removed")
	}
	if cFresh.direct == nil || cFresh.direct.id != "pair-fresh-not-expired" {
		t.Fatal("non-expired pair was removed")
	}

	out := logs.String()
	for _, id := range []string{"pair-stalled-expired", "pair-lease-expired", "pair-orphan-expired"} {
		found := false
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "p2p end id="+id+" ") {
				if !strings.Contains(line, "outcome=expired") || !strings.Contains(line, "reason=expired") || !strings.Contains(line, "by=server") {
					t.Fatalf("unexpected end log for %s: %s", id, line)
				}
				found = true
			}
		}
		if !found {
			t.Fatalf("missing p2p end outcome=expired log for %s:\n%s", id, out)
		}
	}
	for _, id := range []string{"pair-persistent-active", "pair-fresh-not-expired"} {
		if strings.Contains(out, "id="+id+" ") {
			t.Fatalf("unexpected end log for retained pair %s", id)
		}
	}

	// Wire stop signals go out with empty Reason (security policy intact).
	stopIDs := map[string]int{}
	for _, frame := range diagDrain(agent) {
		if frame.Kind != protocol.P2PKindStop {
			t.Fatalf("unexpected signal to agent: %+v", frame)
		}
		if frame.Reason != "" {
			t.Fatalf("wire stop reason must stay empty, got %q", frame.Reason)
		}
		stopIDs[frame.ID]++
	}
	if len(stopIDs) != 3 {
		t.Fatalf("expected 3 distinct stop signals to agent, got %v", stopIDs)
	}
	for _, cid := range []string{cPersist.clientID, cFresh.clientID} {
		var p *peer
		switch cid {
		case cPersist.clientID:
			p = cPersist
		default:
			p = cFresh
		}
		if sigs := diagDrain(p); len(sigs) != 0 {
			t.Fatalf("retained pair %s received signals: %+v", cid, sigs)
		}
	}
	for _, c := range []*peer{cStalled, cLeaseExpired, cByAgentOnly} {
		for _, sig := range diagDrain(c) {
			if sig.Kind != protocol.P2PKindStop || sig.Reason != "" {
				t.Fatalf("unexpected client stop signal: %+v", sig)
			}
		}
	}

	// Second sweep at the same instant is a no-op and must not touch retained pairs.
	s.mu.Lock()
	s.sweepExpiredDirect(now)
	s.mu.Unlock()
	if len(diagDrain(agent)) != 0 || len(diagDrain(cPersist)) != 0 || len(diagDrain(cFresh)) != 0 {
		t.Fatal("second sweep emitted duplicate stops")
	}
	if cPersist.direct == nil || cFresh.direct == nil {
		t.Fatal("retained pair detached by second sweep")
	}
	if strings.Contains(logs.String(), agentToken) || strings.Contains(logs.String(), "client-token-CANARY-") {
		t.Fatal("sweep logs leaked peer token")
	}
}

func TestR6BeginIgnoredPairActiveAndCooldown(t *testing.T) {
	s, agent, client := diagPairFixture(t)
	logs := captureDiagLogs(t)

	begin := protocol.P2P(protocol.P2PKindBegin, "")
	diagSend(s, client, "", begin)
	if client.direct == nil {
		t.Fatal("initial begin did not create a direct pair")
	}
	first := client.direct
	diagDrain(client)
	diagDrain(agent)

	// 1. Duplicate begin while pair is active -> pair_active log, no wire signal, pair unchanged.
	diagSend(s, client, "", protocol.P2P(protocol.P2PKindBegin, ""))
	if client.direct != first {
		t.Fatal("duplicate begin replaced active pair")
	}
	if sigs := diagDrain(client); len(sigs) != 0 {
		t.Fatalf("duplicate begin sent client signal: %+v", sigs)
	}
	if sigs := diagDrain(agent); len(sigs) != 0 {
		t.Fatalf("duplicate begin sent agent signal: %+v", sigs)
	}
	out := logs.String()
	if !strings.Contains(out, "p2p begin_ignored reason=pair_active phase=") || !strings.Contains(out, "remaining_ms=") {
		t.Fatalf("missing pair_active begin_ignored log:\n%s", out)
	}
	if strings.Contains(out, "begin_ignored") && strings.Contains(out, "ip=") {
		t.Fatalf("begin_ignored leaked ip field: %s", out)
	}

	// 2. Expired pair is detached before suppression checks -> begin starts a fresh pair.
	s.mu.Lock()
	client.direct.deadline = time.Now().Add(-time.Second)
	client.lastDirect = time.Now().Add(-2 * protocol.P2PAttempt)
	s.mu.Unlock()
	diagSend(s, client, "", protocol.P2P(protocol.P2PKindBegin, ""))
	if client.direct == nil || client.direct.id == first.id {
		t.Fatal("expired pair was not replaced by fresh begin")
	}
	second := client.direct
	out = logs.String()
	if !strings.Contains(out, "p2p end id="+first.id+" outcome=expired") {
		t.Fatalf("expired pair was not ended with outcome=expired:\n%s", out)
	}
	startCount := 0
	for _, sig := range diagDrain(client) {
		if sig.Kind == protocol.P2PKindStart {
			startCount++
		}
	}
	if startCount != 1 {
		t.Fatalf("expected 1 start signal for fresh begin, got %d", startCount)
	}
	diagDrain(agent)

	// 3. Cooldown after early pair stop (pair == nil, lastDirect < P2PAttempt ago) -> cooldown log.
	s.mu.Lock()
	s.stopDirect(client)
	s.mu.Unlock()
	if client.direct != nil {
		t.Fatal("stopDirect did not clear client.direct")
	}
	diagDrain(client)
	diagDrain(agent)
	before := logs.String()

	diagSend(s, client, "", protocol.P2P(protocol.P2PKindBegin, ""))
	if client.direct != nil {
		t.Fatal("begin during cooldown created a pair")
	}
	if sigs := diagDrain(client); len(sigs) != 0 {
		t.Fatalf("cooldown-suppressed begin sent signals to client: %+v", sigs)
	}
	if sigs := diagDrain(agent); len(sigs) != 0 {
		t.Fatalf("cooldown-suppressed begin sent signals to agent: %+v", sigs)
	}
	out = logs.String()
	if len(out) <= len(before) {
		t.Fatalf("no log emitted for cooldown-suppressed begin")
	}
	delta := out[len(before):]
	if !strings.Contains(delta, "p2p begin_ignored reason=cooldown phase=starting remaining_ms=") {
		t.Fatalf("missing cooldown begin_ignored log: %q", delta)
	}
	for _, field := range strings.Fields(delta) {
		if strings.HasPrefix(field, "remaining_ms=") {
			ms, err := strconv.ParseInt(strings.TrimPrefix(field, "remaining_ms="), 10, 64)
			if err != nil || ms <= 0 || ms > int64(protocol.P2PAttempt/time.Millisecond) {
				t.Fatalf("invalid remaining_ms value: %q", field)
			}
		}
	}
	if strings.Contains(delta, second.id) {
		t.Fatalf("cooldown log referenced already-ended session id: %s", delta)
	}
	if strings.Contains(delta, agent.token) || strings.Contains(delta, client.token) {
		t.Fatal("begin_ignored log leaked token")
	}
}
