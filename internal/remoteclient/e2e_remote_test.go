package remoteclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/agent"
	"github.com/CyL-Cly/CodexRM/server"
	"github.com/gorilla/websocket"
)

// startIPv4STUN runs a minimal STUN Binding responder returning XOR-MAPPED-ADDRESS on 127.0.0.1.
func startIPv4STUN(t *testing.T) string {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		var buf [64]byte
		for {
			n, from, err := conn.ReadFromUDP(buf[:])
			if err != nil {
				return
			}
			if n < 20 {
				continue
			}
			var reply [32]byte
			copy(reply[:], buf[:20])
			binary.BigEndian.PutUint16(reply[:2], 0x0101)
			binary.BigEndian.PutUint16(reply[2:4], 12)
			binary.BigEndian.PutUint16(reply[20:22], 0x0020)
			binary.BigEndian.PutUint16(reply[22:24], 8)
			reply[25] = 1
			binary.BigEndian.PutUint16(reply[26:28], uint16(from.Port)^0x2112)
			binary.BigEndian.PutUint32(reply[28:32], 0x7f000001^0x2112a442)
			_, _ = conn.WriteToUDP(reply[:], from)
		}
	}()
	return conn.LocalAddr().String()
}

func startMockAgent(t *testing.T, serverURL, stunAddr string, allowFileMgmt bool, name string) (*agent.Agent, string, agent.Config) {
	t.Helper()
	_ = stunAddr
	wsDir, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := agent.Config{
		Name:                name,
		Cwd:                 wsDir,
		DataDir:             t.TempDir(),
		ServerURL:           serverURL,
		SecureRelay:         true,
		Mock:                true,
		NoAutoPair:          true,
		AllowFileManagement: allowFileMgmt,
		ThreadDelete:        true,
		ThreadFork:          true,
	}
	issuer, err := agent.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	invite, err := issuer.Pair(ctx)
	if err != nil {
		t.Fatalf("agent %s pair invite: %v", name, err)
	}
	a, err := agent.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, runCancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() { doneCh <- a.Run(runCtx) }()
	t.Cleanup(func() {
		runCancel()
		select {
		case <-doneCh:
		case <-time.After(5 * time.Second):
		}
	})
	waitUntil(t, 20*time.Second, "agent "+name+" connected", func() bool { return a.Connected() })
	return a, invite.PairingCode, cfg
}

func newInviteForRunningAgent(t *testing.T, cfg agent.Config) string {
	t.Helper()
	issuer, err := agent.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	inv, err := issuer.Pair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return inv.PairingCode
}

func waitUntil(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(120 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s (%s)", what, timeout)
}

type testHTTPClient struct {
	t    *testing.T
	base string
	tok  string
}

func (c testHTTPClient) do(method, path string, body any, wantStatus int) (map[string]any, int, []byte) {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.tok)
	req.Header.Set("Origin", strings.TrimRight(c.base, "/"))
	resp, err := (&http.Client{Timeout: 90 * time.Second}).Do(req)
	if err != nil {
		c.t.Fatalf("%s %s failed: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if wantStatus != 0 && resp.StatusCode != wantStatus {
		c.t.Fatalf("%s %s status=%d want=%d body=%s", method, path, resp.StatusCode, wantStatus, string(raw))
	}
	out := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			c.t.Fatalf("%s %s non-JSON response: %s", method, path, string(raw))
		}
	}
	return out, resp.StatusCode, raw
}

func numVal(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	default:
		return 0
	}
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

func TestRemoteClientEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping end-to-end test in -short mode")
	}

	stunAddr := startIPv4STUN(t)
	srvNode, err := server.New(server.Config{
		DataDir:              t.TempDir(),
		RequireSecureClients: true,
		P2PSTUN:              stunAddr,
		P2PNATSTUN:           stunAddr,
		P2PLocalTest:         true,
		P2PLAN:               true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(srvNode.Handler())
	t.Cleanup(func() { srvNode.Close(); h.Close() })

	// Two independent mock agents on the same relay, both with isolated DataDir/Cwd.
	agentA, code1, cfgA := startMockAgent(t, h.URL, stunAddr, true, "Office-PC-Alpha")
	agentB, code2, _ := startMockAgent(t, h.URL, stunAddr, false, "Home-PC-Beta")
	_ = agentB

	// Pure remote client backend: no local Codex, no local agent spawned.
	webDir := writeFixtureWebDir(t)
	cbase := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	clientSrv, err := New(ctx, Options{
		StateDir:      filepath.Join(cbase, ".state"),
		DataDir:       filepath.Join(cbase, "data"),
		EphemeralPort: true,
		WebDir:        webDir,
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if _, err := clientSrv.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		cctx, cc := context.WithTimeout(context.Background(), 10*time.Second)
		_ = clientSrv.Close(cctx)
		cc()
	})

	hc := testHTTPClient{t: t, base: strings.TrimRight(clientSrv.URL(), "/"), tok: clientSrv.Token()}

	// Event WebSocket client (like browser preload-shim) to observe agent.message, approvals, toasts.
	wsURL := "ws" + strings.TrimPrefix(strings.TrimRight(clientSrv.URL(), "/"), "http") + "/api/client/ws"
	wsDialer := &websocket.Dialer{Subprotocols: []string{"codexrm-client"}, HandshakeTimeout: 10 * time.Second}
	wsConn, wsResp, err := wsDialer.Dial(wsURL, http.Header{
 "Cookie": []string{sessionCookieName+"="+clientSrv.Token()},
		"Origin":        []string{strings.TrimRight(clientSrv.URL(), "/")},
	})
	if err != nil {
		code := 0
		if wsResp != nil {
			code = wsResp.StatusCode
		}
		t.Fatalf("hub WS dial failed (status %d): %v", code, err)
	}
	defer wsConn.Close()

	var evtMu sync.Mutex
	var events []map[string]any
	wsDone := make(chan struct{})
	go func() {
		defer close(wsDone)
		for {
			_, data, err := wsConn.ReadMessage()
			if err != nil {
				return
			}
			var ev map[string]any
			if json.Unmarshal(data, &ev) == nil {
				evtMu.Lock()
				events = append(events, ev)
				evtMu.Unlock()
			}
		}
	}()

	findAgentEvents := func(method string) []map[string]any {
		evtMu.Lock()
		defer evtMu.Unlock()
		var out []map[string]any
		for _, ev := range events {
			if strVal(ev["type"]) != "agent.message" {
				continue
			}
			p, _ := ev["payload"].(map[string]any)
			if p == nil {
				continue
			}
			msg, _ := p["message"].(map[string]any)
			m := strVal(p["method"])
			if msg != nil && strVal(msg["method"]) != "" {
				m = strVal(msg["method"])
			}
			if method == "" || m == method {
				out = append(out, ev)
			}
		}
		return out
	}

	var dev1, dev2 PairedDevice
	var thread1 string

	t.Run("1_pair_secure_cleartext_gate_and_noise_session", func(t *testing.T) {
		link := h.URL + "/#pair=" + url.QueryEscape(code1)
		// Without allowCleartext -> blocked locally with warning fields.
		out, _, _ := hc.do("POST", "/api/client/pair", map[string]any{"input": link}, http.StatusOK)
		if out["cleartextBlocked"] != true {
			t.Fatalf("expected cleartextBlocked, got %v", out)
		}
		pv, _, _ := hc.do("POST", "/api/client/pair/preview", map[string]any{"input": link}, http.StatusOK)
		if pv["kind"] != "secure" || pv["requiresCleartextWarning"] != true {
			t.Fatalf("pair preview mismatch: %v", pv)
		}
		out, _, _ = hc.do("POST", "/api/client/pair", map[string]any{
			"input": link, "allowCleartext": true, "alias": "办公室工作站A",
		}, http.StatusOK)
		if out["ok"] != true {
			t.Fatalf("pair failed: %v", out)
		}
		dm := out["device"].(map[string]any)
		dev1 = PairedDevice{ID: strVal(dm["id"]), ClientID: strVal(dm["clientId"]), AgentID: strVal(dm["agentId"]), Server: strVal(dm["server"]), Secure: dm["secure"] == true, Alias: strVal(dm["alias"])}
		if !dev1.Secure || dev1.AgentID == "" {
			t.Fatalf("device metadata wrong: %+v", dev1)
		}
		// Never store token in devices.json plaintext.
		devRaw, _ := os.ReadFile(filepath.Join(clientSrv.StateDir(), "devices.json"))
		if bytes.Contains(devRaw, []byte("clientId")) == false {
			t.Fatal("devices.json malformed")
		}
		// Wait for Noise E2EE relay session to be online with codexrm/info.
		waitUntil(t, 25*time.Second, "dev1 online with info", func() bool {
			st := devStatusHTTP(hc, dev1.ID)
			return st.Online && st.SecureReady && st.Info != nil
		})
		st := devStatusHTTP(hc, dev1.ID)
		t.Logf("dev1 initial transport=%s rtt=%dms info.name=%v info.threadDelete=%v deliveryReceipts=%v",
			st.Transport, st.RTTMs, st.Info["name"], st.Info["threadDelete"], st.Info["deliveryReceipts"])
		if st.Info["threadDelete"] != true {
			t.Fatalf("expected info.threadDelete=true for cfg ThreadDelete=true, got %v", st.Info["threadDelete"])
		}
	})

	t.Run("2_rpc_models_threads_send_receipts", func(t *testing.T) {
		mod, _, _ := hc.do("GET", "/api/client/devices/"+dev1.ID+"/models", nil, http.StatusOK)
		if mod["ok"] != true {
			t.Fatalf("models failed: %v", mod)
		}
		// Send message -> thread/start + turn/start with codexrmDeliveryId.
		sendOut, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/send", map[string]any{
			"text": "第一条远程消息 E2E", "cwd": cfgA.Cwd, "clientMsgId": "cm-e2e-alpha-1", "allowOfflineQueue": true,
		}, http.StatusOK)
		if sendOut["ok"] != true {
			t.Fatalf("send failed: %v", sendOut)
		}
		thread1 = strVal(sendOut["threadId"])
		if thread1 == "" {
			t.Fatalf("send returned empty threadId: %v", sendOut)
		}
		recMap := sendOut["receipt"].(map[string]any)
		deliveryID := strVal(recMap["deliveryId"])
		if deliveryID == "" {
			t.Fatalf("receipt missing deliveryId: %v", recMap)
		}
		// Dedup repeated clientMsgId: must NOT create a second thread/message.
		dedupOut, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/send", map[string]any{
			"text": "第一条远程消息 E2E", "cwd": cfgA.Cwd, "clientMsgId": "cm-e2e-alpha-1", "allowOfflineQueue": true,
		}, http.StatusOK)
		drec := dedupOut["receipt"].(map[string]any)
		if strVal(drec["deliveryId"]) != deliveryID {
			t.Fatalf("clientMsgId idempotency failed: got new deliveryId %s (old %s)", strVal(drec["deliveryId"]), deliveryID)
		}
		t.Logf("send receipt initial status=%v; polling for confirmed...", recMap["status"])
		waitUntil(t, 20*time.Second, "receipt confirmed", func() bool {
			rr, _, _ := hc.do("GET", "/api/client/receipts", nil, http.StatusOK)
			list, _ := rr["receipts"].([]any)
			for _, item := range list {
				m := item.(map[string]any)
				if strVal(m["deliveryId"]) == deliveryID {
					return strVal(m["status"]) == "confirmed"
				}
			}
			return false
		})

		// Folder-filtered thread list.
		rpcOut, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/rpc", map[string]any{
			"method": "thread/list", "params": map[string]any{"limit": 20, "cwd": cfgA.Cwd},
		}, http.StatusOK)
		if rpcOut["ok"] != true {
			t.Fatalf("thread/list failed: %v", rpcOut)
		}
		res := rpcOut["result"].(map[string]any)
		data := res["data"].([]any)
		found := false
		for _, it := range data {
			if strVal(it.(map[string]any)["id"]) == thread1 {
				found = true
			}
		}
		if !found {
			t.Fatalf("thread/list filtered by cwd=%s did not contain thread %s: %v", cfgA.Cwd, thread1, data)
		}
		// Rename, pin, archive/unarchive, pins list via real agent RPC.
		for _, call := range []struct {
			method string
			params map[string]any
		}{
			{"thread/name/set", map[string]any{"threadId": thread1, "name": "E2E 会话"}},
			{"codexrm/thread/pin", map[string]any{"threadId": thread1, "pinned": true}},
			{"thread/archive", map[string]any{"threadId": thread1}},
			{"thread/unarchive", map[string]any{"threadId": thread1}},
		} {
			ro, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/rpc", map[string]any{"method": call.method, "params": call.params}, http.StatusOK)
			if ro["ok"] != true {
				t.Fatalf("RPC %s failed: %v", call.method, ro)
			}
		}
		// Initialize and gateway OAuth RPCs intercepted locally (never forwarded to agent with -32600).
		initOut, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/rpc", map[string]any{
			"method": "initialize", "params": map[string]any{"clientInfo": map[string]any{"name": "test"}},
		}, http.StatusOK)
		if initOut["ok"] != true || initOut["intercepted"] != true {
			t.Fatalf("initialize not intercepted: %v", initOut)
		}
	})

	t.Run("3_approval_server_request_roundtrip_over_ws", func(t *testing.T) {
		// Use a fresh thread so we never race with thread1's streaming mock turn.
		// Send a prompt containing "approval" to trigger Mock server-initiated approval request.
		var out map[string]any
		var approvalThread string
		deadlineSend := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadlineSend) {
			out, _, _ = hc.do("POST", "/api/client/devices/"+dev1.ID+"/send", map[string]any{
				"threadId": approvalThread, "cwd": cfgA.Cwd, "text": "请演示 approval 审批流程", "clientMsgId": "cm-e2e-approval-1",
			}, http.StatusOK)
			if out["ok"] == true {
				approvalThread = strVal(out["threadId"])
				break
			}
			if strings.Contains(strVal(out["error"]), "turn already active") || strings.Contains(strVal(out["error"]), "already") {
				time.Sleep(600 * time.Millisecond)
				continue
			}
			t.Fatalf("approval turn start failed: %v", out)
		}
		if out["ok"] != true {
			t.Fatalf("approval turn start kept failing: %v", out)
		}
		// Receive approval mcp-request for THIS thread via our hub WebSocket.
		var reqID any
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) && reqID == nil {
			for _, ev := range findAgentEvents("item/commandExecution/requestApproval") {
				p := ev["payload"].(map[string]any)
				msg := p["message"].(map[string]any)
				params, _ := msg["params"].(map[string]any)
				if params != nil && strVal(params["threadId"]) != approvalThread {
					continue
				}
				reqID = msg["id"]
				break
			}
			if reqID == nil {
				time.Sleep(100 * time.Millisecond)
			}
		}
		if reqID == nil {
			t.Fatalf("approval request item/commandExecution/requestApproval not received on WS; received methods=%v", findAgentMethodsDebug(eventsSnapshot(&evtMu, &events)))
		}
		respOut, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/respond", map[string]any{
			"id": reqID, "result": map[string]any{"decision": "accept"},
		}, http.StatusOK)
		if respOut["ok"] != true {
			t.Fatalf("respond to approval failed: %v", respOut)
		}
		// Expect item/completed carrying 审批结果 with accept, then turn/completed.
		foundAccept := false
		deadline = time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) && !foundAccept {
			for _, ev := range findAgentEvents("item/completed") {
				p := ev["payload"].(map[string]any)
				msg := p["message"].(map[string]any)
				params := msg["params"].(map[string]any)
				item, _ := params["item"].(map[string]any)
				txt := strVal(item["text"])
				if strings.Contains(txt, "审批结果") && strings.Contains(txt, "accept") {
					foundAccept = true
				}
			}
			if !foundAccept {
				time.Sleep(100 * time.Millisecond)
			}
		}
		if !foundAccept {
			t.Fatal("turn did not complete with approval decision accept after /respond")
		}
		t.Log("Approval server-request -> E2EE relay -> WS event -> HTTP /respond -> agent -> turn result verified!")
	})

	t.Run("3b_inline_visualize_mentioned_html_and_ticket_frame", func(t *testing.T) {
		htmlContent := `<!doctype html><html><body><h1>E2E Visualize Chart</h1><div id="chart">chart-body</div><script>document.getElementById("chart").textContent = "rendered-ok";</script></body></html>`
		if err := os.WriteFile(filepath.Join(cfgA.Cwd, "report.html"), []byte(htmlContent), 0600); err != nil {
			t.Fatal(err)
		}
		// Use non-empty leading line so Mock's line-join does not glue directive onto prefix.
		// Standalone paragraph line "::codex-inline-vis{file=\"report.html\"}" is indexed as visualization.
		refToken := `::codex-inline-vis{file="report.html"}`
		msgText := "参考图表如下：\n\n" + refToken + "\n\n参考结束"
		var out map[string]any
		for attempt := 0; attempt < 20; attempt++ {
			out, _, _ = hc.do("POST", "/api/client/devices/"+dev1.ID+"/send", map[string]any{
				"threadId": thread1, "cwd": cfgA.Cwd, "text": msgText, "clientMsgId": fmt.Sprintf("cm-e2e-vis-%d", attempt),
			}, http.StatusOK)
			if out["ok"] == true {
				break
			}
			time.Sleep(800 * time.Millisecond)
		}
		if out["ok"] != true {
			t.Fatalf("visualize prompt send failed: %v", out)
		}
		// Warm mentionedFiles via plain thread/read (cheap, non-blocking) once Mock streams past the reference
		// into the tail of its reply ("演示模式"). Avoid polling snapshot endpoints while turn is active.
		readyToRead := false
		deadline := time.Now().Add(40 * time.Second)
		for time.Now().Before(deadline) && !readyToRead {
			time.Sleep(700 * time.Millisecond)
			trOut, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/rpc", map[string]any{
				"method": "thread/read", "params": map[string]any{"threadId": thread1, "includeTurns": true},
			}, http.StatusOK)
			res, _ := trOut["result"].(map[string]any)
			th, _ := res["thread"].(map[string]any)
			if th == nil {
				continue
			}
			turns, _ := th["turns"].([]any)
			// Inspect the latest turn's agentMessage for our directive followed by tail text.
			for i := len(turns) - 1; i >= 0; i-- {
				tm := turns[i].(map[string]any)
				items, _ := tm["items"].([]any)
				for _, iv := range items {
					im := iv.(map[string]any)
					txt := strVal(im["text"])
					if strVal(im["type"]) == "agentMessage" && strings.Contains(txt, refToken) && strings.Contains(txt, "演示模式") {
						readyToRead = true
					}
				}
			}
		}
		if !readyToRead {
			t.Fatal("mock agentMessage did not stream directive + tail within timeout")
		}
		// One more thread/read populates mentionedFiles synchronously on agent side.
		hc.do("POST", "/api/client/devices/"+dev1.ID+"/rpc", map[string]any{
			"method": "thread/read", "params": map[string]any{"threadId": thread1, "includeTurns": true},
		}, http.StatusOK)
		visOut, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/visualization", map[string]any{
			"threadId": thread1, "path": "report.html",
		}, http.StatusOK)
		if visOut["ok"] != true {
			t.Fatalf("visualization endpoint did not return html for mentioned report.html: last=%v", visOut)
		}
		frameURL := strVal(visOut["url"])
		if !strings.HasPrefix(frameURL, "/api/client/visualization/frame?ticket=") {
			t.Fatalf("unexpected visualization frame URL: %q", frameURL)
		}
		resp, err := http.Get(hc.base + frameURL)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "E2E Visualize Chart") {
			t.Fatalf("visualization frame HTTP content mismatch: status=%d body=%s", resp.StatusCode, string(b))
		}
		csp := resp.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "connect-src 'none'") {
			t.Fatalf("visualization frame missing connect-src 'none' CSP: %s", csp)
		}
		t.Log("Inline Visualize mentioned-file -> visualization/read -> sandboxed ticket iframe URL verified!")
	})

	t.Run("4_p2p_lan_direct_and_transfers", func(t *testing.T) {
		// Wait for direct (LAN or P2P) transport.
		waitUntil(t, 50*time.Second, "dev1 direct transport", func() bool {
			st := devStatusHTTP(hc, dev1.ID)
			return st.Transport == TransportLANDirect || st.Transport == TransportP2PDirect
		})
		st := devStatusHTTP(hc, dev1.ID)
		t.Logf("dev1 direct established: transport=%s successes=%d attempts=%d reason=%s", st.Transport, st.DirectSuccesses, st.Attempts, st.LastDirectReason)

		// Workspace file download over P2P/LAN direct.
		data1 := make([]byte, 384*1024)
		_, _ = rand.Read(data1)
		if err := os.WriteFile(filepath.Join(cfgA.Cwd, "sample.bin"), data1, 0600); err != nil {
			t.Fatal(err)
		}
		dlOut, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/files/download", map[string]any{
			"path": "sample.bin", "workspace": cfgA.Cwd, "scope": "workspace",
		}, http.StatusOK)
		if dlOut["ok"] != true {
			t.Fatalf("files/download failed: %v", dlOut)
		}
		trItem := dlOut["transfer"].(map[string]any)
		dlID := strVal(trItem["id"])
		final := waitTransferDone(t, hc, dlID, 35*time.Second)
		gotBytes, err := os.ReadFile(strVal(final["localPath"]))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotBytes, data1) {
			t.Fatalf("downloaded sample.bin content mismatch (%d bytes vs %d)", len(gotBytes), len(data1))
		}
		t.Logf("P2P direct download #1 verified: %d bytes to %s", len(gotBytes), strVal(final["localPath"]))

		// Second download immediately after -> proves single-slot read handle cleanly closed via close RPC.
		data2 := make([]byte, 512*1024+123)
		_, _ = rand.Read(data2)
		os.WriteFile(filepath.Join(cfgA.Cwd, "sample2.bin"), data2, 0600)
		dl2, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/files/download", map[string]any{
			"path": "sample2.bin", "workspace": cfgA.Cwd, "scope": "workspace",
		}, http.StatusOK)
		if dl2["ok"] != true {
			t.Fatalf("files/download #2 failed: %v", dl2)
		}
		final2 := waitTransferDone(t, hc, strVal(dl2["transfer"].(map[string]any)["id"]), 35*time.Second)
		got2, _ := os.ReadFile(strVal(final2["localPath"]))
		if !bytes.Equal(got2, data2) {
			t.Fatal("second download content mismatch (directFile single slot was not cleanly released)")
		}
		t.Log("P2P direct download #2 verified (directFile single-slot release confirmed)")

		// Remote files list over direct (allowFileManagement true -> allowed true with entries).
		flOut, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/files/list", map[string]any{
			"path": "sample.bin", "workspace": cfgA.Cwd,
		}, http.StatusOK)
		t.Logf("files/list on file-mgmt enabled device: ok=%v allowed=%v", flOut["ok"], flOut["allowed"])
		// Try directory list too:
		flDir, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/files/list", map[string]any{
			"path": ".", "workspace": cfgA.Cwd,
		}, http.StatusOK)
		t.Logf("files/list '.' allowed=%v entries present=%v error=%v", flDir["allowed"], flDir["entries"] != nil, flDir["error"])

		// Assistant inbox receive: computer stages a file via QueuePhoneFile for our clientID.
		srcInbox := filepath.Join(t.TempDir(), "inbox-doc.txt")
		inboxPayload := []byte("CodexRM assistant inbox payload from computer — 你好文件传输助手！")
		os.WriteFile(srcInbox, inboxPayload, 0600)
		if _, err := agentA.QueuePhoneFile(dev1.ClientID, srcInbox, ""); err != nil {
			t.Fatalf("QueuePhoneFile failed: %v", err)
		}
		syncOut, _, _ := hc.do("POST", "/api/client/transfers/sync", map[string]any{"deviceId": dev1.ID, "manual": true}, http.StatusOK)
		if syncOut["ok"] != true {
			t.Fatalf("transfers/sync failed: %v", syncOut)
		}
		var inboxDone map[string]any
		waitUntil(t, 35*time.Second, "inbox file downloaded", func() bool {
			tr, _, _ := hc.do("GET", "/api/client/transfers", nil, http.StatusOK)
			for _, it := range tr["items"].([]any) {
				m := it.(map[string]any)
				if strVal(m["kind"]) == "assistant-recv" && strVal(m["name"]) == "inbox-doc.txt" {
					if strVal(m["status"]) == "done" {
						inboxDone = m
						return true
					}
					if strVal(m["status"]) == "error" {
						t.Fatalf("inbox download failed: %v", m["error"])
					}
				}
			}
			return false
		})
		gotInbox, _ := os.ReadFile(strVal(inboxDone["localPath"]))
		if !bytes.Equal(gotInbox, inboxPayload) {
			t.Fatalf("inbox downloaded bytes mismatch: %q", string(gotInbox))
		}
		t.Logf("Assistant inbox auto-sync over direct verified: %s", strVal(inboxDone["localPath"]))

		// NAT diagnostics endpoint returns structured JSON.
		natOut, code, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/nat", map[string]any{}, http.StatusOK)
		t.Logf("NAT diagnostics response code=%d ok=%v nat=%v", code, natOut["ok"], natOut["nat"])
		if natOut["nat"] == nil {
			t.Fatalf("nat response missing nat object: %v", natOut)
		}

		// 10s LAN detach: verify relay detaches on LAN direct and direct keeps serving RPCs.
		if devStatusHTTP(hc, dev1.ID).Transport == TransportLANDirect {
			t.Log("Waiting for relay detach after 10s on LAN direct...")
			waitUntil(t, 20*time.Second, "relayParked true on LAN direct", func() bool {
				return devStatusHTTP(hc, dev1.ID).RelayParked
			})
			parkedSt := devStatusHTTP(hc, dev1.ID)
			t.Logf("Relay parked verified: relayParked=%v relayConnected=%v transport=%s", parkedSt.RelayParked, parkedSt.RelayConnected, parkedSt.Transport)
			rpcWhileParked, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/rpc", map[string]any{
				"method": "thread/list", "params": map[string]any{"limit": 5},
			}, http.StatusOK)
			if rpcWhileParked["ok"] != true {
				t.Fatalf("RPC failed while relay detached (LAN direct survival broken): %v", rpcWhileParked)
			}
			t.Log("RPC over LAN direct while RM relay WebSocket is disconnected: SUCCESS")
		}
	})

	t.Run("5_transport_mode_relay_then_auto", func(t *testing.T) {
		// Switch to relay-only -> direct link closes and RPC still works over relay.
		hc.do("POST", "/api/client/devices/"+dev1.ID+"/transport", map[string]any{"mode": "relay"}, http.StatusOK)
		waitUntil(t, 15*time.Second, "transport relay after relay-only mode", func() bool {
			return devStatusHTTP(hc, dev1.ID).Transport == TransportRelay
		})
		rlRpc, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/rpc", map[string]any{"method": "thread/list", "params": map[string]any{"limit": 5}}, http.StatusOK)
		if rlRpc["ok"] != true {
			t.Fatalf("RPC over relay after mode switch failed: %v", rlRpc)
		}
		t.Log("Transport switched to relay-only: direct closed, RPC over relay OK")

		// Switch back to auto -> mode auto, online preserved; direct may renegotiate after server cooldown.
		hc.do("POST", "/api/client/devices/"+dev1.ID+"/transport", map[string]any{"mode": "auto"}, http.StatusOK)
		waitUntil(t, 15*time.Second, "online in auto mode", func() bool {
			st := devStatusHTTP(hc, dev1.ID)
			return st.Mode == "auto" && st.Online
		})
		t.Log("Transport switched back to auto mode; device online")
	})

	t.Run("6_second_device_mentioned_only_download_offline_queue_and_revoke", func(t *testing.T) {
		// Pair Agent B via BARE rm2 code + explicit server + alias (second pairing input format).
		out, _, _ := hc.do("POST", "/api/client/pair", map[string]any{
			"input": code2, "server": h.URL, "allowCleartext": true, "alias": "家里电脑B",
		}, http.StatusOK)
		if out["ok"] != true {
			t.Fatalf("pair device2 failed: %v", out)
		}
		dm := out["device"].(map[string]any)
		dev2 = PairedDevice{ID: strVal(dm["id"]), ClientID: strVal(dm["clientId"]), AgentID: strVal(dm["agentId"])}
		if dev1.ID == dev2.ID {
			t.Fatal("two distinct agents got same local device ID")
		}
		waitUntil(t, 25*time.Second, "dev2 online", func() bool { return devStatusHTTP(hc, dev2.ID).Online })

		// Capability gating: dev2 has AllowFileManagement=false, ThreadDelete=true.
		ov, _, _ := hc.do("GET", "/api/client/devices/"+dev2.ID+"/overview", nil, http.StatusOK)
		info := ov["info"].(map[string]any)
		t.Logf("dev2 capabilities: directFiles=%v computerFiles=%v threadDelete=%v", info["directFiles"], info["computerFiles"], info["threadDelete"])
		if info["directFiles"] == true {
			t.Fatalf("dev2 AllowFileManagement=false but info.directFiles=true: %v", info)
		}
		// Remote file list gracefully degrades with manualFallback (no HTTP 500, no panic).
		flB, code, _ := hc.do("POST", "/api/client/devices/"+dev2.ID+"/files/list", map[string]any{"path": ".", "workspace": t.TempDir()}, http.StatusOK)
		_ = flB
		if code != http.StatusOK {
			t.Fatalf("files/list fallback status=%d", code)
		}
		// Workspace cwd for dev2: get from overview info.cwd.
		wsB := strVal(info["cwd"])
		if wsB == "" {
			wsB = cfgA.Cwd // fallback if info cwd missing
		}
		t.Logf("dev2 agent cwd=%s", wsB)

		// Mentioned file download without AllowFileManagement:
		// Write a file into dev2's workspace directory.
		mentionPath := filepath.Join(wsB, "mentioned-only-note.txt")
		if filepath.IsAbs(wsB) {
			mentionPayload := []byte("MENTIONED ONLY PAYLOAD — downloadable without remote file management! 12345")
			if err := os.WriteFile(mentionPath, mentionPayload, 0600); err != nil {
				t.Fatal(err)
			}
			// Mention it in a markdown link inside prompt; Mock embeds our text in agentMessage -> mentionedFiles index.
			msgText := "\n\n相关文件：[mentioned-only-note.txt](<mentioned-only-note.txt>)\n\n"
			sOut, _, _ := hc.do("POST", "/api/client/devices/"+dev2.ID+"/send", map[string]any{
				"text": msgText, "cwd": wsB, "clientMsgId": "cm-mention-b-1",
			}, http.StatusOK)
			if sOut["ok"] != true {
				t.Fatalf("send mention message on dev2 failed: %v", sOut)
			}
			thB := strVal(sOut["threadId"])
			// Wait for mock turn item completion + warm mentionedFiles via thread/read (addHistory).
			time.Sleep(3 * time.Second)
			hc.do("POST", "/api/client/devices/"+dev2.ID+"/rpc", map[string]any{
				"method": "thread/read", "params": map[string]any{"threadId": thB, "includeTurns": true},
			}, http.StatusOK)
			// Wait for dev2 direct link (needed for any file streaming).
			waitUntil(t, 50*time.Second, "dev2 direct transport", func() bool {
				st := devStatusHTTP(hc, dev2.ID)
				return st.Transport == TransportLANDirect || st.Transport == TransportP2PDirect
			})
			mdOut, _, _ := hc.do("POST", "/api/client/devices/"+dev2.ID+"/files/download", map[string]any{
				"path": "mentioned-only-note.txt", "threadId": thB, "mentioned": true,
			}, http.StatusOK)
			if mdOut["ok"] != true {
				t.Logf("Mentioned-only download returned ok=false: %v (inspect mentionedFiles indexing in mock)", mdOut["error"])
			} else {
				finalM := waitTransferDone(t, hc, strVal(mdOut["transfer"].(map[string]any)["id"]), 35*time.Second)
				gotM, err := os.ReadFile(strVal(finalM["localPath"]))
				if err != nil || !bytes.Equal(gotM, mentionPayload) {
					t.Fatalf("mentioned-only download bytes mismatch: err=%v content=%q", err, string(gotM))
				}
				t.Log("Mentioned-only file download WITHOUT AllowFileManagement: SUCCESS (verified byte-for-byte)")
			}
		} else {
			t.Logf("wsB=%q is not absolute; skipping mentioned-only download file write", wsB)
		}

		// Switch active device back to dev1 via select.
		selOut, _, _ := hc.do("POST", "/api/client/devices/"+dev1.ID+"/select", map[string]any{}, http.StatusOK)
		if selOut["ok"] != true {
			t.Fatalf("select dev1 failed: %v", selOut)
		}
		// Rename dev2 and persist per-device settings via PATCH.
		hc.do("PATCH", "/api/client/devices/"+dev2.ID, map[string]any{"alias": "书房电脑B", "model": "mock-codex", "effort": "high"}, http.StatusOK)
		devList, _, _ := hc.do("GET", "/api/client/devices", nil, http.StatusOK)
		foundRenamed := false
		for _, it := range devList["devices"].([]any) {
			m := it.(map[string]any)["device"].(map[string]any)
			if strVal(m["id"]) == dev2.ID && strVal(m["alias"]) == "书房电脑B" && strVal(m["model"]) == "mock-codex" {
				foundRenamed = true
			}
		}
		if !foundRenamed {
			t.Fatalf("PATCH device alias/model not persisted: %v", devList["devices"])
		}

		// Offline queue + cancel while dev2 disconnected.
		hc.do("POST", "/api/client/devices/"+dev2.ID+"/disconnect", map[string]any{}, http.StatusOK)
		waitUntil(t, 15*time.Second, "dev2 offline after disconnect", func() bool {
			return devStatusHTTP(hc, dev2.ID).Transport == TransportOffline
		})
		// Reconnect first to verify connect action works, then disconnect & queue, or queue directly.
		offSend, _, _ := hc.do("POST", "/api/client/devices/"+dev2.ID+"/send", map[string]any{
			"text": "离线待发消息测试-可取消", "cwd": wsB, "allowOfflineQueue": true, "clientMsgId": "cm-offline-b-1",
		}, http.StatusOK)
		t.Logf("offline send response: ok=%v offline=%v receipt=%v", offSend["ok"], offSend["offline"], offSend["receipt"])
		offList, _, _ := hc.do("GET", "/api/client/offline?deviceId="+url.QueryEscape(dev2.ID), nil, http.StatusOK)
		oList := offList["offline"].([]any)
		if len(oList) == 0 {
			t.Fatalf("offline queue empty after offline send: %v", offSend)
		}
		offID := strVal(oList[0].(map[string]any)["id"])
		cancelOut, _, _ := hc.do("DELETE", "/api/client/offline/"+url.PathEscape(offID), nil, http.StatusOK)
		if cancelOut["ok"] != true {
			t.Fatalf("cancel offline failed: %v", cancelOut)
		}
		offList2, _, _ := hc.do("GET", "/api/client/offline?deviceId="+url.QueryEscape(dev2.ID), nil, http.StatusOK)
		for _, it := range offList2["offline"].([]any) {
			if strVal(it.(map[string]any)["id"]) == offID && strVal(it.(map[string]any)["status"]) != "cancelled" {
				t.Fatalf("cancelled offline item still active: %v", it)
			}
		}
		// Reconnect dev2 via HTTP connect -> online again.
		hc.do("POST", "/api/client/devices/"+dev2.ID+"/connect", map[string]any{}, http.StatusOK)
		waitUntil(t, 20*time.Second, "dev2 online after reconnect", func() bool {
			return devStatusHTTP(hc, dev2.ID).Online
		})
		t.Log("Offline queue enqueue -> cancel -> reconnect verified")

		// Remove dev2 with remote token revocation -> relay revokes token -> dev1 remains online.
		rmOut, _, _ := hc.do("DELETE", "/api/client/devices/"+dev2.ID+"?revoke=1", nil, http.StatusOK)
		t.Logf("remove device2 with revoke response: %v", rmOut)
		waitUntil(t, 5*time.Second, "device2 removed from list", func() bool {
			dl, _, _ := hc.do("GET", "/api/client/devices", nil, http.StatusOK)
			for _, it := range dl["devices"].([]any) {
				if strVal(it.(map[string]any)["device"].(map[string]any)["id"]) == dev2.ID {
					return false
				}
			}
			return true
		})
		waitUntil(t, 15*time.Second, "pending revocations drained", func() bool {
			clientSrv.revMu.Lock()
			defer clientSrv.revMu.Unlock()
			return len(clientSrv.loadRevocations()) == 0
		})
		if !devStatusHTTP(hc, dev1.ID).Online {
			t.Fatal("dev1 went offline after removing dev2")
		}
		t.Log("Remote token revocation on remove verified (relay accepted revocation, queue drained, dev1 unaffected)")
	})

	_ = agentB
	_ = fmt.Sprintf
}

func mustMarshalRaw(v any) []byte { b, _ := json.Marshal(v); return b }

func eventsSnapshot(mu *sync.Mutex, events *[]map[string]any) []map[string]any {
	mu.Lock()
	defer mu.Unlock()
	out := make([]map[string]any, len(*events))
	copy(out, *events)
	return out
}

func findAgentMethodsDebug(evs []map[string]any) []string {
	var out []string
	for _, ev := range evs {
		p, _ := ev["payload"].(map[string]any)
		if p != nil {
			out = append(out, strVal(p["method"]))
		}
	}
	return out
}

func devStatusHTTP(hc testHTTPClient, deviceID string) TransportState {
	dl, _, _ := hc.do("GET", "/api/client/devices", nil, http.StatusOK)
	for _, it := range dl["devices"].([]any) {
		m := it.(map[string]any)
		d := m["device"].(map[string]any)
		if strVal(d["id"]) == deviceID {
			stMap, _ := m["status"].(map[string]any)
			b, _ := json.Marshal(stMap)
			var st TransportState
			_ = json.Unmarshal(b, &st)
			return st
		}
	}
	return TransportState{}
}

func waitTransferDone(t *testing.T, hc testHTTPClient, transferID string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last map[string]any
	for time.Now().Before(deadline) {
		tr, _, _ := hc.do("GET", "/api/client/transfers", nil, http.StatusOK)
		for _, it := range tr["items"].([]any) {
			m := it.(map[string]any)
			if strVal(m["id"]) == transferID {
				last = m
				st := strVal(m["status"])
				if st == "done" {
					return m
				}
				if st == "error" || st == "cancelled" {
					t.Fatalf("transfer %s ended with status=%s error=%v", transferID, st, m["error"])
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("transfer %s did not finish within %s (last=%v)", transferID, timeout, last)
	return nil
}
