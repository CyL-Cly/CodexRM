package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/store"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/gorilla/websocket"
)

func newR3Server(t *testing.T) (*Server, *httptest.Server, *store.AgentRecord) {
	t.Helper()
	s, err := New(Config{DataDir: t.TempDir(), AdminToken: "r3-admin-key"})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(s.Handler())
	t.Cleanup(func() { s.Close(); h.Close() })
	a, err := s.store.EnrollAgent(protocol.EnrollRequest{InstallationID: "r3-" + t.Name()})
	if err != nil {
		t.Fatal(err)
	}
	return s, h, a
}

func r3Do(t *testing.T, method, url, token string, body []byte, extra http.Header) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, values := range extra {
		for _, v := range values {
			req.Header.Add(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

var r3ClaimIPSeq atomic.Int64

func r3Claim(t *testing.T, s *Server, h *httptest.Server, a *store.AgentRecord, name string) protocol.PairClaimResponse {
	t.Helper()
	pair, err := s.store.StartPairing(a.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]string{"code": pair.PairingCode, "clientName": name, "deviceType": "mobile"})
	seq := r3ClaimIPSeq.Add(1) % 200
	// Loopback test requests may use X-Real-IP to isolate rate-limit buckets.
	extra := http.Header{"X-Real-IP": []string{fmt.Sprintf("198.51.100.%d", seq+1)}}
	resp, data := r3Do(t, http.MethodPost, h.URL+"/api/v1/client/claim", "", payload, extra)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("claim status %d: %s", resp.StatusCode, data)
	}
	var out protocol.PairClaimResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestR3ListClientsETagAnd304(t *testing.T) {
	s, h, a := newR3Server(t)
	clientsURL := h.URL + "/api/v1/agent/clients"

	for i := 0; i < 5; i++ {
		r3Claim(t, s, h, a, fmt.Sprintf("dev-%d", i))
	}

	get := func(ifNoneMatch string) (*http.Response, []byte) {
		extra := http.Header{}
		if ifNoneMatch != "" {
			extra.Set("If-None-Match", ifNoneMatch)
		}
		return r3Do(t, http.MethodGet, clientsURL, a.Token, nil, extra)
	}

	resp, body := get("")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list status: %d %s", resp.StatusCode, body)
	}
	etag := resp.Header.Get("ETag")
	sum := sha256.Sum256(body)
	wantETag := `"` + hex.EncodeToString(sum[:]) + `"`
	if etag != wantETag {
		t.Fatalf("ETag %q want %q", etag, wantETag)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control: %q", cc)
	}

	// Deterministic across repeated reads (also exercises map/sort tie order).
	for i := 0; i < 10; i++ {
		r2, b2 := get("")
		if r2.StatusCode != http.StatusOK || r2.Header.Get("ETag") != etag || !bytes.Equal(b2, body) {
			t.Fatalf("non-deterministic list response on repeat %d: etag=%s", i, r2.Header.Get("ETag"))
		}
	}

	// Matching If-None-Match -> 304 with empty body and same validators.
	for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		r304, b304 := get(inm)
		if r304.StatusCode != http.StatusNotModified || len(b304) != 0 {
			t.Fatalf("If-None-Match %q: got status %d body %q", inm, r304.StatusCode, b304)
		}
		if r304.Header.Get("ETag") != etag || !strings.Contains(r304.Header.Get("Cache-Control"), "no-store") {
			t.Fatalf("304 validators missing: %+v", r304.Header)
		}
	}

	// Stale validator still gets a full 200.
	if rOld, bOld := get(`"stale-etag"`); rOld.StatusCode != http.StatusOK || len(bOld) == 0 {
		t.Fatalf("stale If-None-Match must return 200, got %d", rOld.StatusCode)
	}

	// Mirror header works when an intermediary strips standard If-None-Match.
	rMir, bMir := r3Do(t, http.MethodGet, clientsURL, a.Token, nil, http.Header{protocol.ClientsIfNoneMatchHeader: []string{etag}})
	if rMir.StatusCode != http.StatusNotModified || len(bMir) != 0 || rMir.Header.Get("ETag") != etag {
		t.Fatalf("mirror ETag header 304 failed: status=%d bytes=%d", rMir.StatusCode, len(bMir))
	}
	// Standard If-None-Match takes precedence when both are sent.
	rBoth, _ := r3Do(t, http.MethodGet, clientsURL, a.Token, nil, http.Header{"If-None-Match": []string{`"stale"`}, protocol.ClientsIfNoneMatchHeader: []string{etag}})
	if rBoth.StatusCode != http.StatusOK {
		t.Fatalf("standard If-None-Match should take precedence, got %d", rBoth.StatusCode)
	}

	// Unauthorized requests never get 304 even with a matching validator.
	if rUnauth, _ := r3Do(t, http.MethodGet, clientsURL, "bad-token", nil, http.Header{"If-None-Match": []string{etag}}); rUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized list with If-None-Match got %d, want 401", rUnauth.StatusCode)
	}

	// Add changes ETag.
	c1 := r3Claim(t, s, h, a, "added-device")
	respAfterAdd, _ := get("")
	etagAdd := respAfterAdd.Header.Get("ETag")
	if etagAdd == "" || etagAdd == etag {
		t.Fatalf("ETag did not change after adding client: %q -> %q", etag, etagAdd)
	}
	if r304, _ := get(etag); r304.StatusCode != http.StatusOK {
		t.Fatalf("old ETag should not yield 304 after add, got %d", r304.StatusCode)
	}

	// Rename changes ETag.
	profileBody := []byte(`{"clientName":"renamed-device","deviceType":"mobile"}`)
	if rProf, bProf := r3Do(t, http.MethodPost, h.URL+"/api/v1/client/profile", c1.Token, profileBody, nil); rProf.StatusCode != http.StatusOK {
		t.Fatalf("profile status %d: %s", rProf.StatusCode, bProf)
	}
	respAfterRename, _ := get("")
	etagRename := respAfterRename.Header.Get("ETag")
	if etagRename == "" || etagRename == etagAdd {
		t.Fatalf("ETag did not change after rename: %q -> %q", etagAdd, etagRename)
	}

	// Delete changes ETag and restores previous representation ETag.
	if rDel, _ := r3Do(t, http.MethodDelete, clientsURL+"/"+c1.ClientID, a.Token, nil, nil); rDel.StatusCode != http.StatusOK {
		t.Fatalf("delete status %d", rDel.StatusCode)
	}
	respAfterDel, _ := get("")
	if respAfterDel.Header.Get("ETag") != etag {
		t.Fatalf("ETag after deleting added client %q, want restored %q", respAfterDel.Header.Get("ETag"), etag)
	}
}

func TestR3AgentWSPushCapabilityHeader(t *testing.T) {
	s, h, a := newR3Server(t)
	c := r3Claim(t, s, h, a, "client-for-header")

	agentConn, agentResp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(h.URL, "http")+"/api/v1/agent/ws", http.Header{"Authorization": []string{"Bearer " + a.Token}})
	if err != nil {
		t.Fatalf("agent ws dial: %v", err)
	}
	defer agentConn.Close()
	if agentResp.StatusCode != http.StatusSwitchingProtocols || agentResp.Header.Get(protocol.ClientsPushHeader) != "1" {
		t.Fatalf("agent ws push header: status=%d header=%q", agentResp.StatusCode, agentResp.Header.Get(protocol.ClientsPushHeader))
	}

	clientConn, clientResp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(h.URL, "http")+"/api/v1/client/ws", http.Header{"Authorization": []string{"Bearer " + c.Token}})
	if err != nil {
		t.Fatalf("client ws dial: %v", err)
	}
	defer clientConn.Close()
	if clientResp.Header.Get(protocol.ClientsPushHeader) != "" {
		t.Fatalf("client ws should not advertise clients push header, got %q", clientResp.Header.Get(protocol.ClientsPushHeader))
	}
}

func dialR3AgentWS(t *testing.T, h *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(h.URL, "http")+"/api/v1/agent/ws", http.Header{"Authorization": []string{"Bearer " + token}})
	if err != nil {
		t.Fatalf("agent ws dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func expectClientsChanged(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var env protocol.Envelope
	if err := conn.ReadJSON(&env); err != nil {
		t.Fatalf("expected clients.changed push, read error: %v", err)
	}
	if env.Type != protocol.TypeClientsChanged {
		t.Fatalf("expected %q envelope, got %q", protocol.TypeClientsChanged, env.Type)
	}
}

func expectNoClientsChanged(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	var env protocol.Envelope
	if err := conn.ReadJSON(&env); err == nil {
		t.Fatalf("unexpected websocket message after failed mutation: %+v", env)
	} else if ne, ok := err.(interface{ Timeout() bool }); !ok || !ne.Timeout() {
		t.Fatalf("expected read timeout for no-push check, got %v", err)
	}
}

func TestR3ClientsChangedPushDelivered(t *testing.T) {
	s, h, a := newR3Server(t)

	t.Run("claim", func(t *testing.T) {
		conn := dialR3AgentWS(t, h, a.Token)
		c := r3Claim(t, s, h, a, "push-claim")
		if c.ClientID == "" {
			t.Fatal("empty claimed client id")
		}
		expectClientsChanged(t, conn)
	})

	t.Run("claimSecureRoute", func(t *testing.T) {
		conn := dialR3AgentWS(t, h, a.Token)
		pair, err := s.store.StartSecurePairing(a.AgentID)
		if err != nil {
			t.Fatal(err)
		}
		body := []byte(`{"route":"` + pair.PairingCode + `","clientName":"secure-push","deviceType":"desktop"}`)
		resp, data := r3Do(t, http.MethodPost, h.URL+"/api/v2/client/route", "", body, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("claimSecureRoute status %d: %s", resp.StatusCode, data)
		}
		expectClientsChanged(t, conn)
	})

	t.Run("profile", func(t *testing.T) {
		conn := dialR3AgentWS(t, h, a.Token)
		c := r3Claim(t, s, h, a, "before-profile")
		expectClientsChanged(t, conn) // claim push
		resp, data := r3Do(t, http.MethodPost, h.URL+"/api/v1/client/profile", c.Token, []byte(`{"clientName":"after-profile","deviceType":"browser"}`), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("profile status %d: %s", resp.StatusCode, data)
		}
		expectClientsChanged(t, conn)
	})

	t.Run("revoke", func(t *testing.T) {
		conn := dialR3AgentWS(t, h, a.Token)
		c := r3Claim(t, s, h, a, "to-revoke")
		expectClientsChanged(t, conn) // claim push
		resp, data := r3Do(t, http.MethodPost, h.URL+"/api/v1/client/revoke", c.Token, []byte(`{}`), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("revoke status %d: %s", resp.StatusCode, data)
		}
		expectClientsChanged(t, conn)
	})

	t.Run("delete", func(t *testing.T) {
		conn := dialR3AgentWS(t, h, a.Token)
		c := r3Claim(t, s, h, a, "to-delete")
		expectClientsChanged(t, conn) // claim push
		resp, data := r3Do(t, http.MethodDelete, h.URL+"/api/v1/agent/clients/"+c.ClientID, a.Token, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("delete status %d: %s", resp.StatusCode, data)
		}
		expectClientsChanged(t, conn)
	})
}

func TestR3NoClientsChangedPushOnFailure(t *testing.T) {
	s, h, a := newR3Server(t)

	t.Run("failed claim", func(t *testing.T) {
		conn := dialR3AgentWS(t, h, a.Token)
		resp, _ := r3Do(t, http.MethodPost, h.URL+"/api/v1/client/claim", "", []byte(`{"code":"nonexistent-code"}`), nil)
		if resp.StatusCode < 400 {
			t.Fatalf("expected failed claim, got %d", resp.StatusCode)
		}
		expectNoClientsChanged(t, conn)
	})

	t.Run("failed claimSecureRoute", func(t *testing.T) {
		conn := dialR3AgentWS(t, h, a.Token)
		resp, _ := r3Do(t, http.MethodPost, h.URL+"/api/v2/client/route", "", []byte(`{"route":"route_not-a-uuid"}`), nil)
		if resp.StatusCode < 400 {
			t.Fatalf("expected failed secure claim, got %d", resp.StatusCode)
		}
		expectNoClientsChanged(t, conn)
	})

	t.Run("failed profile", func(t *testing.T) {
		conn := dialR3AgentWS(t, h, a.Token)
		c := r3Claim(t, s, h, a, "profile-fail-base")
		expectClientsChanged(t, conn)
		resp, _ := r3Do(t, http.MethodPost, h.URL+"/api/v1/client/profile", c.Token, []byte(`{"clientName":"x","deviceType":"spaceship"}`), nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 profile, got %d", resp.StatusCode)
		}
		expectNoClientsChanged(t, conn)
	})

	t.Run("failed revoke", func(t *testing.T) {
		conn := dialR3AgentWS(t, h, a.Token)
		resp, _ := r3Do(t, http.MethodPost, h.URL+"/api/v1/client/revoke", "bad-token", []byte(`{}`), nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 revoke, got %d", resp.StatusCode)
		}
		expectNoClientsChanged(t, conn)
	})

	t.Run("failed delete", func(t *testing.T) {
		conn := dialR3AgentWS(t, h, a.Token)
		resp, _ := r3Do(t, http.MethodDelete, h.URL+"/api/v1/agent/clients/cli_00000000-0000-0000-0000-000000000000", a.Token, nil, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 delete, got %d", resp.StatusCode)
		}
		expectNoClientsChanged(t, conn)
	})
}

func TestR3DeleteClientMalformedIDValidation(t *testing.T) {
	s, h, a := newR3Server(t)

	for _, rawID := range []string{
		"cli_a%20cli_b",
		"%20",
		"cli_a%09cli_b",
		"cli_a%0Bcli_b",
		"cli_a%7Fcli_b",
		"cli_a%2Ccli_b",
	} {
		resp, data := r3Do(t, http.MethodDelete, h.URL+"/api/v1/agent/clients/"+rawID, a.Token, nil, nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("DELETE %s: status %d (%s), want 400", rawID, resp.StatusCode, data)
		}
		var payload map[string]any
		if err := json.Unmarshal(data, &payload); err != nil || payload["error"] == "" {
			t.Fatalf("DELETE %s: missing clear error message in %s", rawID, data)
		}
	}

	// Handler-level validation also rejects empty, unicode space, and control characters.
	for _, id := range []string{"", " ", "cli_a\u00a0cli_b", "cli_a\x00cli_b"} {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/agent/clients/target", nil)
		req.Header.Set("Authorization", "Bearer "+a.Token)
		req.SetPathValue("clientID", id)
		rec := httptest.NewRecorder()
		s.deleteClient(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("deleteClient(%q) status %d, want 400", id, rec.Code)
		}
	}

	// Unauthenticated malformed requests still return 401.
	respUnauth, _ := r3Do(t, http.MethodDelete, h.URL+"/api/v1/agent/clients/cli_a%20cli_b", "bad", nil, nil)
	if respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated malformed delete got %d, want 401", respUnauth.StatusCode)
	}

	// Well-formed unknown IDs keep returning 404 for compatibility.
	resp404, _ := r3Do(t, http.MethodDelete, h.URL+"/api/v1/agent/clients/cli_00000000-0000-0000-0000-000000000001", a.Token, nil, nil)
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("well-formed unknown clientID got %d, want 404", resp404.StatusCode)
	}
}
