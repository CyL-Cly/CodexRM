package server

import (
	"bufio"
	"bytes"
	"compress/flate"
	"context"
	cryptorand "crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand/v2"
	"net"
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

type r15CountingConn struct {
	net.Conn
	n *atomic.Int64
}

func (c *r15CountingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.n.Add(int64(n))
	}
	return n, err
}

type r15EnvFixture struct {
	s           *Server
	h           *httptest.Server
	agent       *store.AgentRecord
	plainClient protocol.PairClaimResponse
	secure      *store.ClientRecord
}

func newR15EnvFixture(t *testing.T) *r15EnvFixture {
	t.Helper()
	s, err := New(Config{DataDir: t.TempDir(), AdminToken: "r15-admin"})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		s.Close()
		h.Close()
	})
	a, err := s.store.EnrollAgent(protocol.EnrollRequest{InstallationID: "r15-install-" + t.Name(), Name: "r15-agent"})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := s.store.StartPairing(a.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := s.store.ClaimPairing(pair.PairingCode, "r15-plain", "browser", "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	sp, err := s.store.StartSecurePairing(a.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	sc, _, err := s.store.ClaimSecureRoute(sp.PairingCode, "r15-secure", "mobile", "192.0.2.11")
	if err != nil {
		t.Fatal(err)
	}
	return &r15EnvFixture{
		s:           s,
		h:           h,
		agent:       a,
		plainClient: protocol.PairClaimResponse{ClientID: c.ClientID, Token: c.Token},
		secure:      sc,
	}
}

func r15Dial(t *testing.T, h *httptest.Server, path, token string, compress bool, subprotocolAuth bool) (*websocket.Conn, *http.Response, *atomic.Int64) {
	t.Helper()
	counter := &atomic.Int64{}
	d := &websocket.Dialer{
		EnableCompression: compress,
		HandshakeTimeout:  5 * time.Second,
		NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &r15CountingConn{Conn: c, n: counter}, nil
		},
	}
	headers := http.Header{}
	if subprotocolAuth {
		d.Subprotocols = []string{"codexrm", "codexrm.token." + token}
	} else {
		headers.Set("Authorization", "Bearer "+token)
	}
	wsURL := "ws" + strings.TrimPrefix(h.URL, "http") + path
	conn, resp, err := d.Dial(wsURL, headers)
	if err != nil {
		if resp != nil {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("dial %s failed: %v status=%d body=%s", path, err, resp.StatusCode, b)
		}
		t.Fatalf("dial %s failed: %v", path, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, resp, counter
}

func r15ReadEnvelope(t *testing.T, conn *websocket.Conn) protocol.Envelope {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read envelope: %v", err)
	}
	var env protocol.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	return env
}

func mustR15JSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func r15RandBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := cryptorand.Read(b); err != nil {
		panic(err)
	}
	return b
}

// r15ConversationPayload builds deterministic, varied conversation JSON similar
// to real thread/turns/list responses (turns with messages, shell commands,
// logs, diffs, reasoning). Content is not a single repeated byte run.
func r15ConversationPayload(seed int, approxBytes int) json.RawMessage {
	rng := mathrand.New(mathrand.NewPCG(uint64(seed+1), uint64(seed+99)))
	words := []string{
		"server", "client", "request", "response", "handler", "context", "timeout", "deadline",
		"websocket", "envelope", "message", "channel", "buffer", "compression", "relay", "session",
		"token", "header", "status", "reason", "failed", "completed", "streaming", "snapshot",
		"history", "thread", "cursor", "paginated", "turn", "items", "command", "output",
		"workspace", "package", "function", "variable", "config", "update", "health", "check",
		"connection", "connectionPool", "backpressure", "queue", "worker", "goroutine", "scheduler",
		"latency", "throughput", "bandwidth", "packet", "socket", "buffered", "reader", "writer",
		"authorization", "credential", "signature", "ciphertext", "plaintext", "handshake", "nonce",
		"metrics", "counter", "histogram", "trace", "span", "deadlineExceeded", "canceled", "retry",
	}
	phrase := func(n int) string {
		var sb strings.Builder
		for i := 0; i < n; i++ {
			if i > 0 {
				sb.WriteByte(' ')
			}
			sb.WriteString(words[rng.IntN(len(words))])
			if rng.IntN(5) == 0 {
				fmt.Fprintf(&sb, "_%d", rng.IntN(1000))
			}
		}
		return sb.String()
	}
	var allTurns []map[string]any
	for tIdx := 0; tIdx < 24; tIdx++ {
		items := make([]map[string]any, 0, 24)
		for iIdx := 0; iIdx < 24; iIdx++ {
			text := phrase(110) + fmt.Sprintf(" (item %d-%d)\n", tIdx, iIdx)
			cmd := fmt.Sprintf("Get-ChildItem -Path 'C:\\workspace\\module_%d' -Recurse -Filter '*.go' | Where-Object { $_.Length -gt %d }", rng.IntN(20), 1000+rng.IntN(9000))
			var out strings.Builder
			for line := 0; line < 14; line++ {
				fmt.Fprintf(&out, "2026-12-27T12:%02d:%02d.%03dZ INFO  pid=%d file=%s.go:%d method=%s status=%d latency_ms=%d msg=%q\n",
					rng.IntN(60), rng.IntN(60), rng.IntN(1000), 1000+rng.IntN(60000), phrase(2), 1+rng.IntN(900),
					words[rng.IntN(len(words))], 200+rng.IntN(5)*100, rng.IntN(250), phrase(8))
			}
			items = append(items, map[string]any{
				"type": "commandExecution", "id": fmt.Sprintf("item_%d_%d_%d", seed, tIdx, iIdx),
				"command": cmd, "aggregatedOutput": out.String(), "cwd": "C:\\workspace\\project",
				"status": "completed", "exitCode": 0, "durationMs": rng.IntN(8000),
			})
			items = append(items, map[string]any{
				"type": "agentMessage", "id": fmt.Sprintf("msg_%d_%d_%d", seed, tIdx, iIdx),
				"text": "### 分析结果\n\n" + text + "\n\n```go\nfunc handle(ctx context.Context, id string) error {\n\tif id == \"\" { return errors.New(\"missing id\") }\n\treturn nil\n}\n```\n",
			})
		}
		allTurns = append(allTurns, map[string]any{
			"id": fmt.Sprintf("turn-%d-%d", seed, tIdx), "status": "completed", "items": items,
		})
	}
	// Pick the smallest turn window that still reaches approxBytes.
	var turns []map[string]any
	for k := 2; k <= len(allTurns); k += 2 {
		turns = allTurns[len(allTurns)-k:]
		raw := mustR15JSON(map[string]any{"data": turns, "nextCursor": fmt.Sprintf("cursor_%d", k)})
		if len(raw) >= approxBytes {
			return raw
		}
	}
	return mustR15JSON(map[string]any{"data": allTurns, "nextCursor": "cursor_end"})
}

// r15RunHistoryTraffic drives n large history responses from agent to a client
// through the real relay and returns downstream wire bytes and decoded results.
func r15RunHistoryTraffic(t *testing.T, f *r15EnvFixture, clientToken string, compress bool, subprotocolAuth bool, payloadSize int, n int) (int64, []json.RawMessage, string) {
	t.Helper()
	agentConn, agentResp, _ := r15Dial(t, f.h, "/api/v1/agent/ws", f.agent.Token, false, false)
	defer agentConn.Close()
	if got := agentResp.Header.Get("Sec-WebSocket-Extensions"); got != "" {
		t.Fatalf("agent WS unexpectedly negotiated extensions: %q", got)
	}

	conn, resp, counter := r15Dial(t, f.h, "/api/v1/client/ws", clientToken, compress, subprotocolAuth)
	defer conn.Close()
	ext := resp.Header.Get("Sec-WebSocket-Extensions")
	welcome := r15ReadEnvelope(t, conn)
	if welcome.Type != protocol.TypeWelcome {
		t.Fatalf("expected welcome, got %+v", welcome)
	}

	go func() {
		for {
			_ = agentConn.SetReadDeadline(time.Now().Add(15 * time.Second))
			_, data, err := agentConn.ReadMessage()
			if err != nil {
				return
			}
			var env protocol.Envelope
			if json.Unmarshal(data, &env) != nil || env.Type != protocol.TypeClientMessage {
				continue
			}
			var req struct {
				ID     int `json:"id"`
				Params struct {
					Size int `json:"size"`
					Seed int `json:"seed"`
				} `json:"params"`
			}
			if json.Unmarshal(env.Message, &req) != nil {
				continue
			}
			msg := mustR15JSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": r15ConversationPayload(req.Params.Seed, req.Params.Size)})
			reply, _ := json.Marshal(protocol.Envelope{Type: protocol.TypeServerMessage, ClientID: env.ClientID, Message: msg})
			_ = agentConn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := agentConn.WriteMessage(websocket.TextMessage, reply); err != nil {
				return
			}
		}
	}()

	// Drain welcome-triggered traffic and settle buffered bytes before measuring.
	time.Sleep(80 * time.Millisecond)
	counter.Store(0)

	results := make([]json.RawMessage, 0, n)
	for i := 0; i < n; i++ {
		rpc := mustR15JSON(map[string]any{
			"jsonrpc": "2.0", "id": 1000 + i, "method": "thread/turns/list",
			"params": map[string]any{"threadId": "thread-r15", "size": payloadSize, "seed": 100 + i},
		})
		frame, _ := json.Marshal(protocol.Envelope{Type: protocol.TypeClientMessage, Message: rpc})
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := conn.WriteMessage(websocket.TextMessage, frame); err != nil {
			t.Fatalf("client write rpc %d: %v", i, err)
		}
		for {
			env := r15ReadEnvelope(t, conn)
			if env.Type != protocol.TypeServerMessage {
				continue
			}
			var res struct {
				ID int `json:"id"`
			}
			if err := json.Unmarshal(env.Message, &res); err != nil {
				t.Fatalf("decode rpc result: %v", err)
			}
			if res.ID != 1000+i {
				continue
			}
			results = append(results, env.Message)
			break
		}
	}
	time.Sleep(80 * time.Millisecond)
	return counter.Load(), results, ext
}

func TestR15PerMessageDeflateNegotiatesAndCompressesLargeJSON(t *testing.T) {
	f := newR15EnvFixture(t)
	const payloadSize = 600 << 10
	const count = 6

	rawBytes, uncompressedResults, uncompressedExt := r15RunHistoryTraffic(t, f, f.plainClient.Token, false, false, payloadSize, count)
	if uncompressedExt != "" {
		t.Fatalf("uncompressed client got Sec-WebSocket-Extensions: %q", uncompressedExt)
	}
	compBytes, compressedResults, compExt := r15RunHistoryTraffic(t, f, f.plainClient.Token, true, true, payloadSize, count)

	if !strings.Contains(compExt, "permessage-deflate") ||
		!strings.Contains(compExt, "server_no_context_takeover") ||
		!strings.Contains(compExt, "client_no_context_takeover") {
		t.Fatalf("unexpected Sec-WebSocket-Extensions: %q", compExt)
	}
	if len(compressedResults) != len(uncompressedResults) {
		t.Fatalf("result count mismatch: %d vs %d", len(compressedResults), len(uncompressedResults))
	}
	for i := range compressedResults {
		if !bytes.Equal(compressedResults[i], uncompressedResults[i]) {
			t.Fatalf("decompressed RPC %d differs from uncompressed payload (len %d vs %d)", i, len(compressedResults[i]), len(uncompressedResults[i]))
		}
	}
	ratio := float64(compBytes) / float64(rawBytes)
	reduction := 1 - ratio
	t.Logf("REALISTIC CONVERSATION WIRE BYTES: uncompressed=%d bytes (%.2f MiB), permessage-deflate=%d bytes (%.2f MiB), ratio=%.4f, reduction=%.2f%%",
		rawBytes, float64(rawBytes)/1048576, compBytes, float64(compBytes)/1048576, ratio, reduction*100)
	if reduction < 0.60 {
		t.Fatalf("expected >60%% wire byte reduction on conversation JSON, got %.2f%% (%d -> %d)", reduction*100, rawBytes, compBytes)
	}
	approxRaw := 0
	for _, r := range uncompressedResults {
		approxRaw += len(r) + 80
	}
	if rawBytes < int64(float64(approxRaw)*0.98) || rawBytes > int64(float64(approxRaw)*1.05) {
		t.Fatalf("uncompressed wire bytes %d implausible for %d payload bytes", rawBytes, approxRaw)
	}
}

func TestR15WithoutPerMessageDeflateAndUncompressedFramesCompatible(t *testing.T) {
	f := newR15EnvFixture(t)
	agentConn, agentResp, _ := r15Dial(t, f.h, "/api/v1/agent/ws", f.agent.Token, false, false)
	defer agentConn.Close()
	if agentResp.Header.Get(protocol.ClientsPushHeader) != "1" {
		t.Fatal("Clients-Push header lost on agent WS")
	}

	secondPair, err := f.s.store.StartPairing(f.agent.AgentID, true)
	if err != nil {
		t.Fatal(err)
	}
	secondClient, _, err := f.s.store.ClaimPairing(secondPair.PairingCode, "r15-plain-2", "browser", "192.0.2.12")
	if err != nil {
		t.Fatal(err)
	}

	legacy, legacyResp, _ := r15Dial(t, f.h, "/api/v1/client/ws", f.plainClient.Token, false, true)
	if legacyResp.Header.Get("Sec-WebSocket-Extensions") != "" {
		t.Fatalf("non-offering client got extensions: %q", legacyResp.Header.Get("Sec-WebSocket-Extensions"))
	}
	if legacy.Subprotocol() != "codexrm" {
		t.Fatalf("expected codexrm subprotocol, got %q", legacy.Subprotocol())
	}
	_ = r15ReadEnvelope(t, legacy) // welcome

	modern, modernResp, _ := r15Dial(t, f.h, "/api/v1/client/ws", secondClient.Token, true, true)
	if !strings.Contains(modernResp.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
		t.Fatalf("modern client did not negotiate permessage-deflate: %q", modernResp.Header.Get("Sec-WebSocket-Extensions"))
	}
	_ = r15ReadEnvelope(t, modern) // welcome

	// Both clients send uncompressed frames (modern explicitly disables write compression).
	modern.EnableWriteCompression(false)
	for _, sender := range []*websocket.Conn{legacy, modern} {
		small := protocol.Envelope{Type: protocol.TypePing, PingID: "ping-legacy-123"}
		b, _ := json.Marshal(small)
		_ = sender.SetWriteDeadline(time.Now().Add(3 * time.Second))
		if err := sender.WriteMessage(websocket.TextMessage, b); err != nil {
			t.Fatalf("write ping: %v", err)
		}
		got := r15ReadEnvelope(t, sender)
		if got.Type != protocol.TypePong || got.PingID != "ping-legacy-123" {
			t.Fatalf("unexpected pong reply: %+v", got)
		}
	}

	go func() {
		for i := 0; i < 2; i++ {
			_, data, err := agentConn.ReadMessage()
			if err != nil {
				return
			}
			var env protocol.Envelope
			if json.Unmarshal(data, &env) != nil || env.Type != protocol.TypeClientMessage {
				continue
			}
			reply, _ := json.Marshal(protocol.Envelope{Type: protocol.TypeServerMessage, ClientID: env.ClientID, Message: env.Message})
			_ = agentConn.WriteMessage(websocket.TextMessage, reply)
		}
	}()
	modern.EnableWriteCompression(true)
	for _, sender := range []*websocket.Conn{legacy, modern} {
		rpc := json.RawMessage(`{"jsonrpc":"2.0","id":77,"method":"codexrm/info","params":{"payload":"` + strings.Repeat("compress-me-", 2000) + `"}}`)
		frame, _ := json.Marshal(protocol.Envelope{Type: protocol.TypeClientMessage, Message: rpc})
		_ = sender.SetWriteDeadline(time.Now().Add(3 * time.Second))
		if err := sender.WriteMessage(websocket.TextMessage, frame); err != nil {
			t.Fatal(err)
		}
		got := r15ReadEnvelope(t, sender)
		if got.Type != protocol.TypeServerMessage || !bytes.Equal(got.Message, rpc) {
			t.Fatalf("RPC round trip mismatch: %+v", got)
		}
	}
}

func TestR15ReadLimitRejectsDecompressionBombAndOversizedFrames(t *testing.T) {
	f := newR15EnvFixture(t)
	agentConn, _, _ := r15Dial(t, f.h, "/api/v1/agent/ws", f.agent.Token, false, false)
	defer agentConn.Close()

	bombSize := protocol.MaxEnvelopeSize + (1 << 20)
	payload := make([]byte, 0, bombSize+64)
	payload = append(payload, `{"type":"client_message","message":{"id":1,"method":"bomb","pad":"`...)
	for len(payload) < bombSize-3 {
		payload = append(payload, 'A')
	}
	payload = append(payload, `"}}`...)

	var compressedBuf bytes.Buffer
	fw, err := flate.NewWriter(&compressedBuf, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("zip bomb test payload: uncompressed=%d bytes, flate-compressed=%d bytes (ratio %.5f)",
		len(payload), compressedBuf.Len(), float64(compressedBuf.Len())/float64(len(payload)))
	if compressedBuf.Len() >= 64<<10 {
		t.Fatalf("bomb compressed size %d not small enough", compressedBuf.Len())
	}

	t.Run("compressed_bomb_closed_with_1009", func(t *testing.T) {
		conn, resp, _ := r15Dial(t, f.h, "/api/v1/client/ws", f.plainClient.Token, true, false)
		defer conn.Close()
		if !strings.Contains(resp.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
			t.Fatalf("expected permessage-deflate, got %q", resp.Header.Get("Sec-WebSocket-Extensions"))
		}
		_ = r15ReadEnvelope(t, conn) // welcome

		conn.EnableWriteCompression(true)
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
			t.Fatalf("write bomb frame: %v", err)
		}

		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _, readErr := conn.ReadMessage()
		var ce *websocket.CloseError
		if readErr == nil {
			t.Fatal("expected connection close after zip bomb, got nil error")
		}
		if !errors.As(readErr, &ce) || ce.Code != websocket.CloseMessageTooBig {
			t.Fatalf("expected close 1009 (CloseMessageTooBig), got %v", readErr)
		}
	})

	t.Run("uncompressed_oversized_rejected", func(t *testing.T) {
		conn, _, _ := r15Dial(t, f.h, "/api/v1/client/ws", f.plainClient.Token, false, false)
		defer conn.Close()
		_ = r15ReadEnvelope(t, conn) // welcome
		big := make([]byte, protocol.MaxEnvelopeSize+1024)
		prefix := `{"type":"ping","pingId":"`
		copy(big, prefix)
		for i := len(prefix); i < len(big)-3; i++ {
			big[i] = 'x'
		}
		copy(big[len(big)-3:], `"}}`)
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = conn.WriteMessage(websocket.TextMessage, big)
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := conn.ReadMessage(); err == nil {
			t.Fatal("expected connection close after uncompressed oversized message")
		}
	})

	t.Run("large_valid_messages_still_delivered", func(t *testing.T) {
		agentDone := make(chan error, 2)
		go func() {
			for i := 0; i < 2; i++ {
				_, data, err := agentConn.ReadMessage()
				if err != nil {
					agentDone <- err
					return
				}
				var env protocol.Envelope
				if err := json.Unmarshal(data, &env); err != nil {
					agentDone <- err
					return
				}
				reply, _ := json.Marshal(protocol.Envelope{Type: protocol.TypeServerMessage, ClientID: env.ClientID, Message: env.Message})
				_ = agentConn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				agentDone <- agentConn.WriteMessage(websocket.TextMessage, reply)
			}
		}()
		for _, compress := range []bool{false, true} {
			conn, _, _ := r15Dial(t, f.h, "/api/v1/client/ws", f.plainClient.Token, compress, false)
			_ = r15ReadEnvelope(t, conn)
			inner := mustR15JSON(map[string]any{"id": 9, "method": "test/big", "pad": strings.Repeat("0123456789abcdef", 256<<10)}) // 4 MiB
			frame, _ := json.Marshal(protocol.Envelope{Type: protocol.TypeClientMessage, Message: inner})
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.WriteMessage(websocket.TextMessage, frame); err != nil {
				t.Fatalf("compress=%v write: %v", compress, err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			_, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("compress=%v read echo: %v", compress, err)
			}
			var env protocol.Envelope
			if err := json.Unmarshal(data, &env); err != nil || !bytes.Equal(env.Message, inner) {
				t.Fatalf("compress=%v echoed payload mismatch (len %d, err %v)", compress, len(env.Message), err)
			}
			_ = conn.Close()
			if err := <-agentDone; err != nil {
				t.Fatalf("agent forward err: %v", err)
			}
		}
	})
}

func TestR15ShouldCompressFramePolicy(t *testing.T) {
	largeSecure, _ := json.Marshal(protocol.Envelope{
		Type: protocol.TypeSecure, ClientID: "cli_x",
		Secure: &protocol.SecureFrame{Step: protocol.SecureData, Data: r15RandBytes(16 * 1024)},
	})
	largePlain, _ := json.Marshal(protocol.Envelope{
		Type: protocol.TypeServerMessage, ClientID: "cli_x",
		Message: json.RawMessage(`{"result":"` + strings.Repeat("history-content-", 400) + `"}`),
	})
	largeP2P, _ := json.Marshal(protocol.Envelope{
		Type: protocol.TypeP2P,
		P2P:  &protocol.P2PSignal{Version: 1, Kind: protocol.P2PKindOffer, ID: strings.Repeat("sdp-candidate-ice-ufrag-", 40)},
	})
	smallPing, _ := json.Marshal(protocol.Envelope{Type: protocol.TypePing, PingID: "p1"})
	smallPong, _ := json.Marshal(protocol.Envelope{Type: protocol.TypePong, PingID: "p1"})

	cases := []struct {
		name  string
		frame []byte
		want  bool
	}{
		{"large_plaintext_server_message", largePlain, true},
		{"large_p2p_signal", largeP2P, true},
		{"large_secure_ciphertext", largeSecure, false},
		{"tiny_ping", smallPing, false},
		{"tiny_pong", smallPong, false},
		{"empty", nil, false},
	}
	for _, tc := range cases {
		if got := shouldCompressFrame(tc.frame); got != tc.want {
			t.Errorf("%s: shouldCompressFrame(len=%d)=%v, want %v", tc.name, len(tc.frame), got, tc.want)
		}
	}
}

// r15ReadRawMessage reads one complete (possibly fragmented) WebSocket data
// message directly off the wire, returning RSV1 of the first frame and the
// concatenated wire payload without decompressing it.
func r15ReadRawMessage(br *bufio.Reader) (bool, []byte, error) {
	var out []byte
	started := false
	firstRSV1 := false
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			return false, nil, err
		}
		fin := hdr[0]&0x80 != 0
		rsv1 := hdr[0]&0x40 != 0
		opcode := hdr[0] & 0x0F
		if opcode >= 8 {
			return false, nil, fmt.Errorf("unexpected control opcode %d", opcode)
		}
		if !started {
			if opcode != websocket.TextMessage && opcode != websocket.BinaryMessage {
				return false, nil, fmt.Errorf("unexpected first opcode %d", opcode)
			}
			firstRSV1 = rsv1
			started = true
		} else {
			if opcode != 0 || rsv1 {
				return false, nil, fmt.Errorf("bad continuation frame opcode=%d rsv1=%v", opcode, rsv1)
			}
		}
		n := uint64(hdr[1] & 0x7F)
		if hdr[1]&0x80 != 0 {
			return false, nil, errors.New("unexpected masked server frame")
		}
		switch n {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(br, ext[:]); err != nil {
				return false, nil, err
			}
			n = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(br, ext[:]); err != nil {
				return false, nil, err
			}
			n = binary.BigEndian.Uint64(ext[:])
		}
		if n > 32<<20 {
			return false, nil, fmt.Errorf("wire fragment too large: %d", n)
		}
		chunk := make([]byte, n)
		if _, err := io.ReadFull(br, chunk); err != nil {
			return false, nil, err
		}
		out = append(out, chunk...)
		if fin {
			return firstRSV1, out, nil
		}
	}
}

func r15InflateRaw(payload []byte) ([]byte, error) {
	tail := "\x00\x00\xff\xff\x01\x00\x00\xff\xff"
	r := flate.NewReader(io.MultiReader(bytes.NewReader(payload), strings.NewReader(tail)))
	defer r.Close()
	return io.ReadAll(r)
}

func TestR15WritePumpWireFramesSmartCompression(t *testing.T) {
	connCh := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{EnableCompression: true, CheckOrigin: func(*http.Request) bool { return true }}
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		connCh <- conn
	}))
	defer srv.Close()

	// Raw TCP client so we inspect RSV1 and wire lengths directly.
	rawConn, err := net.DialTimeout("tcp", strings.TrimPrefix(srv.URL, "http://"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer rawConn.Close()
	_ = rawConn.SetDeadline(time.Now().Add(10 * time.Second))
	key := "dGhlIHNhbXBsZSBub25jZQ=="
	req := fmt.Sprintf("GET / HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Extensions: permessage-deflate; client_max_window_bits\r\n\r\n",
		strings.TrimPrefix(srv.URL, "http://"), key)
	if _, err := io.WriteString(rawConn, req); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(rawConn)
	var statusLine string
	headers := map[string]string{}
	for lineNo := 0; ; lineNo++ {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read handshake response: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if lineNo == 0 {
			statusLine = line
			continue
		}
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			headers[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	if !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 handshake, got %q", statusLine)
	}
	if !strings.Contains(headers["sec-websocket-extensions"], "permessage-deflate") {
		t.Fatalf("expected permessage-deflate in handshake response, got %v", headers)
	}

	serverConn := <-connCh
	_ = serverConn.SetCompressionLevel(1)
	p := &peer{
		conn:   serverConn,
		send:   make(chan []byte, 16),
		closed: make(chan struct{}),
	}
	s := &Server{}
	go s.writePump(p)
	defer p.close()

	plainJSON, _ := json.Marshal(protocol.Envelope{
		Type: protocol.TypeServerMessage, ClientID: "cli_wire",
		Message: json.RawMessage(`{"turns":"` + strings.Repeat("conversation-transcript-line-with-tool-output-", 12000) + `"}`),
	})
	secureData, _ := json.Marshal(protocol.Envelope{
		Type: protocol.TypeSecure, ClientID: "cli_wire",
		Secure: &protocol.SecureFrame{Step: protocol.SecureData, Data: r15RandBytes(200 * 1024)},
	})
	smallPing, _ := json.Marshal(protocol.Envelope{Type: protocol.TypePing, PingID: "ping-1"})

	for _, tc := range []struct {
		name       string
		frame      []byte
		wantRSV1   bool
		maxWireLen int
	}{
		{"small_ping_uncompressed", smallPing, false, len(smallPing)},
		{"large_plaintext_compressed", plainJSON, true, len(plainJSON) / 4},
		{"large_secure_ciphertext_uncompressed", secureData, false, len(secureData)},
	} {
		p.enqueue(append([]byte(nil), tc.frame...))
		rsv1, wirePayload, err := r15ReadRawMessage(br)
		if err != nil {
			t.Fatalf("%s: read raw message: %v", tc.name, err)
		}
		t.Logf("%s: orig=%d B, wire=%d B, RSV1=%v", tc.name, len(tc.frame), len(wirePayload), rsv1)
		if rsv1 != tc.wantRSV1 {
			t.Errorf("%s: RSV1=%v, want %v", tc.name, rsv1, tc.wantRSV1)
		}
		if len(wirePayload) > tc.maxWireLen {
			t.Errorf("%s: wire len %d exceeds max %d", tc.name, len(wirePayload), tc.maxWireLen)
		}
		var decoded []byte
		if rsv1 {
			decoded, err = r15InflateRaw(wirePayload)
			if err != nil {
				t.Fatalf("%s: inflate wire payload: %v", tc.name, err)
			}
		} else {
			decoded = wirePayload
		}
		if !bytes.Equal(decoded, tc.frame) {
			t.Errorf("%s: decoded frame differs from original (%d vs %d)", tc.name, len(decoded), len(tc.frame))
		}
	}
}

func TestR15SecureRelayForwardOverNegotiatedCompression(t *testing.T) {
	f := newR15EnvFixture(t)
	agentConn, _, _ := r15Dial(t, f.h, "/api/v1/agent/ws", f.agent.Token, false, false)
	defer agentConn.Close()

	secureConn, secureResp, _ := r15Dial(t, f.h, "/api/v1/client/ws", f.secure.Token, true, true)
	defer secureConn.Close()
	if !strings.Contains(secureResp.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
		t.Fatalf("secure client should negotiate permessage-deflate: %q", secureResp.Header.Get("Sec-WebSocket-Extensions"))
	}
	_ = r15ReadEnvelope(t, secureConn) // welcome

	// Wait until server has registered the client peer.
	deadline := time.Now().Add(3 * time.Second)
	for {
		f.s.mu.RLock()
		p := f.s.clients[f.secure.ClientID]
		f.s.mu.RUnlock()
		if p != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("secure client peer not registered")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Agent -> secure client: large Noise ciphertext in SecureData.
	ct := r15RandBytes(256 * 1024)
	down, _ := json.Marshal(protocol.Envelope{
		Type: protocol.TypeSecure, ClientID: f.secure.ClientID,
		Secure: &protocol.SecureFrame{Step: protocol.SecureData, Data: ct},
	})
	_ = agentConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := agentConn.WriteMessage(websocket.TextMessage, down); err != nil {
		t.Fatal(err)
	}
	gotDown := r15ReadEnvelope(t, secureConn)
	if gotDown.Type != protocol.TypeSecure || gotDown.Secure == nil || gotDown.Secure.Step != protocol.SecureData || !bytes.Equal(gotDown.Secure.Data, ct) {
		t.Fatalf("SecureRelay downstream ciphertext corrupted or misrouted: type=%s", gotDown.Type)
	}

	// Secure client -> agent: SecureData request forwarded over agent/ws.
	upCt := r15RandBytes(64 * 1024)
	upFrame, _ := json.Marshal(protocol.Envelope{
		Type:   protocol.TypeSecure,
		Secure: &protocol.SecureFrame{Step: protocol.SecureData, Data: upCt},
	})
	_ = secureConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := secureConn.WriteMessage(websocket.TextMessage, upFrame); err != nil {
		t.Fatal(err)
	}
	_ = agentConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, agentGotRaw, err := agentConn.ReadMessage()
	if err != nil {
		t.Fatalf("agent read secure upstream: %v", err)
	}
	var gotUp protocol.Envelope
	if err := json.Unmarshal(agentGotRaw, &gotUp); err != nil {
		t.Fatal(err)
	}
	if gotUp.Type != protocol.TypeSecure || gotUp.ClientID != f.secure.ClientID || gotUp.Secure == nil || !bytes.Equal(gotUp.Secure.Data, upCt) {
		t.Fatal("SecureRelay upstream ciphertext corrupted or ClientID not stamped")
	}
}

func BenchmarkR15FrameCompressionPlaintextVsSecureRelay(b *testing.B) {
	// Build ~500 KiB realistic JSON envelope and a simulated SecureRelay envelope
	// wrapping Noise/AES-GCM ciphertext (random bytes -> base64 in JSON).
	var sb strings.Builder
	for i := 0; i < 4500; i++ {
		fmt.Fprintf(&sb, "The quick brown fox #%d jumps over the lazy dog while analyzing relay bandwidth and compression ratios in production logs (request_id=req_%d_%d).\n", i, i*37%997, i*i%7919)
	}
	inner, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1,
		"result": map[string]any{"turns": "history", "text": sb.String()},
	})
	plainEnv, _ := json.Marshal(protocol.Envelope{Type: protocol.TypeServerMessage, ClientID: "cli_bench", Message: inner})
	ct := r15RandBytes(380 << 10)
	secureEnv, _ := json.Marshal(protocol.Envelope{
		Type: protocol.TypeSecure, ClientID: "cli_bench",
		Secure: &protocol.SecureFrame{Step: protocol.SecureData, Data: ct},
	})
	smallPing, _ := json.Marshal(protocol.Envelope{Type: protocol.TypePing, PingID: "ping-12345"})

	compressBestSpeed := func(src []byte) []byte {
		var buf bytes.Buffer
		w, _ := flate.NewWriter(&buf, flate.BestSpeed)
		_, _ = w.Write(src)
		_ = w.Close()
		return buf.Bytes()
	}
	compressDefault := func(src []byte) []byte {
		var buf bytes.Buffer
		w, _ := flate.NewWriter(&buf, flate.DefaultCompression)
		_, _ = w.Write(src)
		_ = w.Close()
		return buf.Bytes()
	}

	b.Logf("sizes: plaintext JSON=%d B, SecureRelay base64(ciphertext)=%d B, small ping=%d B", len(plainEnv), len(secureEnv), len(smallPing))
	b.Logf("one-shot size ratios: plaintext level1=%.2f%%, plaintext level6=%.2f%%, secure level1=%.2f%%, small ping level1=%.2f%%",
		float64(len(compressBestSpeed(plainEnv)))/float64(len(plainEnv))*100,
		float64(len(compressDefault(plainEnv)))/float64(len(plainEnv))*100,
		float64(len(compressBestSpeed(secureEnv)))/float64(len(secureEnv))*100,
		float64(len(compressBestSpeed(smallPing)))/float64(len(smallPing))*100)

	for _, tc := range []struct {
		name string
		fn   func() int
		size int64
	}{
		{"plaintext_json_level1", func() int { return len(compressBestSpeed(plainEnv)) }, int64(len(plainEnv))},
		{"plaintext_json_level6", func() int { return len(compressDefault(plainEnv)) }, int64(len(plainEnv))},
		{"secure_ciphertext_level1", func() int { return len(compressBestSpeed(secureEnv)) }, int64(len(secureEnv))},
		{"secure_ciphertext_skipped_memcpy", func() int { dst := make([]byte, len(secureEnv)); return copy(dst, secureEnv) }, int64(len(secureEnv))},
		{"small_ping_level1", func() int { return len(compressBestSpeed(smallPing)) }, int64(len(smallPing))},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(tc.size)
			for i := 0; i < b.N; i++ {
				_ = tc.fn()
			}
		})
	}
}

func BenchmarkR15ShouldCompressFrame(b *testing.B) {
	frame, _ := json.Marshal(protocol.Envelope{
		Type: protocol.TypeServerMessage, ClientID: "cli_bench",
		Message: json.RawMessage(`{"text":"` + strings.Repeat("hello world ", 200) + `"}`),
	})
	b.ReportAllocs()
	b.ResetTimer()
	var keep bool
	for i := 0; i < b.N; i++ {
		keep = shouldCompressFrame(frame)
	}
	_ = keep
}
