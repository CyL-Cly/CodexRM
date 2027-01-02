package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/gorilla/websocket"
)

type fakeTTSAuthCaller struct {
	mu    sync.Mutex
	calls []map[string]any
	fn    func(idx int, params map[string]any) (json.RawMessage, error)
}

func (f *fakeTTSAuthCaller) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if method != "getAuthStatus" {
		return nil, errors.New("unexpected app method: " + method)
	}
	m, _ := params.(map[string]any)
	cp := make(map[string]any, len(m))
	for k, v := range m {
		cp[k] = v
	}
	f.mu.Lock()
	idx := len(f.calls)
	f.calls = append(f.calls, cp)
	f.mu.Unlock()
	return f.fn(idx, cp)
}

func (f *fakeTTSAuthCaller) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func makeTTSTestJWT(t *testing.T, accountID string) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payload, _ := json.Marshal(map[string]any{
		"iss": "https://auth.openai.com",
		"sub": "user-1",
		"exp": time.Now().Add(time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": accountID,
		},
	})
	return hdr + "." + base64.RawURLEncoding.EncodeToString(payload) + ".fakesignaturepart"
}

func withTTSMockEnv(t *testing.T, serverURL string) {
	t.Helper()
	oldBase := ttsBaseURL
	ttsBaseURL = serverURL
	t.Cleanup(func() { ttsBaseURL = oldBase })
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("NO_PROXY", "")
}

func newFakeAppServerClient(t *testing.T, handler func(method string, params map[string]any) (any, *appserver.RPCError)) *appserver.Client {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params map[string]any  `json:"params"`
			}
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Method == "" {
				continue
			}
			res, rpcErr := handler(msg.Method, msg.Params)
			resp := map[string]any{"id": msg.ID}
			if rpcErr != nil {
				resp["error"] = rpcErr
			} else {
				resp["result"] = res
			}
			if err := conn.WriteJSON(resp); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app, err := appserver.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"))
	if err != nil {
		t.Fatalf("dial fake app-server: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

func resultInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	default:
		return 0
	}
}

func TestTTSStatus(t *testing.T) {
	ctx := context.Background()
	a := &Agent{}
	for _, method := range []string{"chatgpt", "chatgptAuthTokens"} {
		app := &fakeTTSAuthCaller{fn: func(_ int, params map[string]any) (json.RawMessage, error) {
			if params["includeToken"] != false || params["refreshToken"] != false {
				t.Errorf("status getAuthStatus params wrong: %#v", params)
			}
			return mustJSON(map[string]any{
				"authMethod": method, "authToken": "eyJsupersecrettoken123456", "accountId": "acct-secret-xyz",
			}), nil
		}}
		res, err := a.ttsRPC(ctx, app, "codexrm/tts/status", nil)
		if err != nil {
			t.Fatalf("status err: %v", err)
		}
		if res["available"] != true || res["mode"] != "chatgpt" {
			t.Fatalf("status = %#v", res)
		}
		encoded := string(mustJSON(res))
		if strings.Contains(encoded, "eyJ") || strings.Contains(encoded, "token") || strings.Contains(encoded, "acct-") {
			t.Fatalf("status leaked sensitive data: %s", encoded)
		}
	}

	for _, method := range []string{"apikey", "none", ""} {
		app := &fakeTTSAuthCaller{fn: func(_ int, _ map[string]any) (json.RawMessage, error) {
			return mustJSON(map[string]any{"authMethod": method, "authToken": ""}), nil
		}}
		res, err := a.ttsStatus(ctx, app, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res["available"] != false || res["mode"] != "none" || res["reason"] != "no_chatgpt_auth" || res["message"] == "" {
			t.Fatalf("unauth status = %#v", res)
		}
	}
}

func TestTTSNoChatGPTAuthSendsZeroUpstreamRequests(t *testing.T) {
	var upstreamHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("should never be fetched"))
	}))
	defer srv.Close()
	withTTSMockEnv(t, srv.URL+"/backend-api")

	for _, st := range []map[string]any{
		{"authMethod": "apikey", "authToken": "sk-apikeysecret9999"},
		{"authMethod": "chatgpt", "authToken": ""},
		{"authMethod": "chatgptAuthTokens", "authToken": ""},
		{"authMethod": "", "authToken": ""},
	} {
		app := &fakeTTSAuthCaller{fn: func(_ int, _ map[string]any) (json.RawMessage, error) {
			return mustJSON(st), nil
		}}
		_, err := (&Agent{}).ttsRPC(context.Background(), app, "codexrm/tts/synthesize", map[string]any{"mode": "read-aloud", "text": "你好"})
		var rpcErr *appserver.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32010 {
			t.Fatalf("err = %v, want code -32010", err)
		}
		if !strings.Contains(err.Error(), "TTS_NO_CHATGPT_AUTH") || !strings.Contains(err.Error(), "当前配对电脑未登录 ChatGPT 官方账号，无法调用官方朗读接口") {
			t.Fatalf("err message wrong: %v", err)
		}
		if strings.Contains(err.Error(), "sk-apikeysecret9999") {
			t.Fatalf("err leaked api key: %v", err)
		}
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("upstream received %d requests, want 0", upstreamHits.Load())
	}
}

func TestTTSRobotClientRejected(t *testing.T) {
	a := &Agent{}
	for _, method := range []string{"codexrm/tts/synthesize", "codexrm/tts/status"} {
		var reply json.RawMessage
		send := func(out protocol.Envelope) error { reply = out.Message; return nil }
		msg := mustJSON(map[string]any{"id": 7, "method": method, "params": map[string]any{"mode": "read-aloud", "text": "hi"}})
		a.handle(t.Context(), nil, send, protocol.Envelope{
			Type: protocol.TypeClientMessage, ClientID: "robot-1", ClientKind: protocol.ClientKindRobot, Message: msg,
		}, nil)
		var resp struct {
			Error *appserver.RPCError
		}
		if json.Unmarshal(reply, &resp) != nil || resp.Error == nil {
			t.Fatalf("%s robot reply = %s, want error", method, reply)
		}
		if resp.Error.Code != -32601 && resp.Error.Code != -32603 {
			t.Fatalf("%s robot error code = %d, want -32601 or -32603", method, resp.Error.Code)
		}
	}
}

func TestTTSReadAloudAndLegacyRequests(t *testing.T) {
	token := makeTTSTestJWT(t, "acct-123-uuid")
	audio := []byte{0x49, 0x44, 0x33, 0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x21, 0xff, 0xfb}

	type capturedReq struct {
		method      string
		path        string
		rawQuery    string
		auth        string
		accountID   string
		modelHeader string
		cookie      string
		attachAuth  string
		hostHdr     string
		reqHost     string
		body        []byte
	}
	var mu sync.Mutex
	var captured []capturedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = append(captured, capturedReq{
			method: r.Method, path: r.URL.Path, rawQuery: r.URL.RawQuery,
			auth: r.Header.Get("Authorization"), accountID: r.Header.Get("ChatGPT-Account-Id"),
			modelHeader: r.Header.Get("OAI-Read-Aloud-Model"), cookie: r.Header.Get("Cookie"),
			attachAuth: r.Header.Get("X-OpenAI-Attach-Auth"), hostHdr: r.Header.Get("Host"), reqHost: r.Host, body: b,
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("OAI-Read-Aloud-Model", "latest")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(audio)
	}))
	defer srv.Close()
	withTTSMockEnv(t, srv.URL+"/backend-api")

	app := &fakeTTSAuthCaller{fn: func(_ int, params map[string]any) (json.RawMessage, error) {
		if params["includeToken"] != true || params["refreshToken"] != false {
			t.Errorf("synthesize auth params = %#v", params)
		}
		return mustJSON(map[string]any{"authMethod": "chatgpt", "authToken": token}), nil
	}}
	ctx := context.Background()
	a := &Agent{}

	// 1. read-aloud text POST
	res, err := a.ttsSynthesize(ctx, app, map[string]any{
		"mode": "read-aloud", "format": "mp3", "text": "你好，世界", "model": "latest",
		// 试图夹带非法字段会被拒绝；此处仅白名单字段
	})
	if err != nil {
		t.Fatalf("read-aloud err: %v", err)
	}
	if res["ok"] != true || resultInt(res["status"]) != 200 || res["contentType"] != "audio/mpeg" || res["model"] != "latest" {
		t.Fatalf("read-aloud result = %#v", res)
	}
	gotAudio, err := base64.StdEncoding.DecodeString(res["audioBase64"].(string))
	if err != nil || !bytes.Equal(gotAudio, audio) {
		t.Fatalf("audio mismatch: %v %x", err, gotAudio)
	}

	// 2. read-aloud messageParts POST
	res2, err := a.ttsSynthesize(ctx, app, map[string]any{
		"mode": "read-aloud", "messageParts": []any{"第一段", "第二段"},
	})
	if err != nil || res2["ok"] != true {
		t.Fatalf("messageParts res=%#v err=%v", res2, err)
	}

	// 3. legacy GET
	res3, err := a.ttsSynthesize(ctx, app, map[string]any{
		"mode": "legacy", "format": "aac", "conversationId": "conv_123-abc", "messageId": "msg_456-def", "model": "legacy",
	})
	if err != nil || res3["ok"] != true {
		t.Fatalf("legacy res=%#v err=%v", res3, err)
	}
	gotAudio3, _ := base64.StdEncoding.DecodeString(res3["audioBase64"].(string))
	if !bytes.Equal(gotAudio3, audio) {
		t.Fatalf("legacy audio mismatch")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 3 {
		t.Fatalf("captured %d requests", len(captured))
	}
	c0 := captured[0]
	if c0.method != http.MethodPost || c0.path != "/backend-api/read-aloud/synthesize" || c0.rawQuery != "format=mp3" {
		t.Fatalf("req0 target = %s %s?%s", c0.method, c0.path, c0.rawQuery)
	}
	var body0 map[string]any
	if json.Unmarshal(c0.body, &body0) != nil || body0["text"] != "你好，世界" || len(body0) != 1 {
		t.Fatalf("req0 body = %s", c0.body)
	}
	if c0.auth != "Bearer "+token || c0.accountID != "acct-123-uuid" || c0.modelHeader != "latest" {
		t.Fatalf("req0 headers wrong: %#v", c0)
	}
	if c0.cookie != "" || c0.attachAuth != "" {
		t.Fatalf("req0 carried cookie/attach-auth: %#v", c0)
	}

	c1 := captured[1]
	if c1.path != "/backend-api/read-aloud/synthesize" || c1.rawQuery != "" || c1.modelHeader != "" {
		t.Fatalf("req1 target/headers = %#v", c1)
	}
	var body1 map[string]any
	if json.Unmarshal(c1.body, &body1) != nil {
		t.Fatalf("req1 body json: %v", c1.body)
	}
	parts, ok := body1["message_parts"].([]any)
	if !ok || len(parts) != 2 || parts[0] != "第一段" || parts[1] != "第二段" || len(body1) != 1 {
		t.Fatalf("req1 body = %s", c1.body)
	}

	c2 := captured[2]
	if c2.method != http.MethodGet || c2.path != "/backend-api/synthesize" || len(c2.body) != 0 {
		t.Fatalf("req2 method/path/body = %s %s %q", c2.method, c2.path, c2.body)
	}
	q, _ := url.ParseQuery(c2.rawQuery)
	if q.Get("conversation_id") != "conv_123-abc" || q.Get("message_id") != "msg_456-def" || q.Get("format") != "aac" || len(q) != 3 {
		t.Fatalf("req2 query = %v", q)
	}
	if c2.auth != "Bearer "+token || c2.accountID != "acct-123-uuid" || c2.modelHeader != "legacy" {
		t.Fatalf("req2 headers = %#v", c2)
	}
}

func TestTTSParameterValidationBlocksBeforeNetwork(t *testing.T) {
	var upstreamHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(200)
	}))
	defer srv.Close()
	withTTSMockEnv(t, srv.URL+"/backend-api")

	invalid := []map[string]any{
		{"mode": "evil", "text": "hi"},
		{"mode": "", "text": "hi"},
		{"text": "hi"},
		{"mode": "read-aloud", "format": "wav", "text": "hi"},
		{"mode": "read-aloud", "format": "MP3", "text": "hi"},
		{"mode": "read-aloud", "model": "gpt-4o", "text": "hi"},
		{"mode": "read-aloud", "text": strings.Repeat("汉", 4097)},
		{"mode": "read-aloud", "text": strings.Repeat("😀", 2049)}, // >4096 UTF-16 units
		{"mode": "read-aloud", "text": "   "},
		{"mode": "read-aloud"},
		{"mode": "read-aloud", "text": "hi", "messageParts": []string{"ok", ""}},
		{"mode": "read-aloud", "text": "hi", "messageParts": []string{"ok", "  "}},
		{"mode": "read-aloud", "messageParts": []string{strings.Repeat("a", 3000), strings.Repeat("b", 1200)}},
		{"mode": "read-aloud", "messageParts": []any{"ok", 123}},
		{"mode": "read-aloud", "text": 12345},
		{"mode": "read-aloud", "text": "hi", "conversationId": "conv-1"},
		{"mode": "read-aloud", "text": "hi", "messageId": "msg-1"},
		{"mode": "legacy", "messageId": "msg-1"},
		{"mode": "legacy", "conversationId": "conv-1"},
		{"mode": "legacy", "conversationId": "conv/1", "messageId": "msg-1"},
		{"mode": "legacy", "conversationId": `conv\1`, "messageId": "msg-1"},
		{"mode": "legacy", "conversationId": "conv..1", "messageId": "msg-1"},
		{"mode": "legacy", "conversationId": "conv 1", "messageId": "msg-1"},
		{"mode": "legacy", "conversationId": "conv\t1", "messageId": "msg-1"},
		{"mode": "legacy", "conversationId": "conv\n1", "messageId": "msg-1"},
		{"mode": "legacy", "conversationId": "conv1", "messageId": "msg 1"},
		{"mode": "legacy", "conversationId": "conv1", "messageId": "msg1", "text": "no"},
		{"mode": "read-aloud", "text": "hi", "url": "https://evil.example/steal"},
		{"mode": "read-aloud", "text": "hi", "base_url": "https://evil.example"},
		{"mode": "read-aloud", "text": "hi", "headers": map[string]any{"Authorization": "Bearer x"}},
		{"mode": "read-aloud", "text": "hi", "Authorization": "Bearer x"},
		{"mode": "read-aloud", "text": "hi", "Cookie": "session=x"},
		{"mode": "read-aloud", "text": "hi", "Host": "evil.example"},
	}
	for i, p := range invalid {
		err := remoteRPCPermission("codexrm/tts/synthesize", p)
		var rpcErr *appserver.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32602 {
			t.Fatalf("case %d params %#v: remoteRPCPermission err = %v, want -32602", i, p, err)
		}
		app := &fakeTTSAuthCaller{fn: func(_ int, _ map[string]any) (json.RawMessage, error) {
			t.Errorf("case %d: getAuthStatus should not be called on invalid params", i)
			return mustJSON(map[string]any{"authMethod": "chatgpt", "authToken": "tok"}), nil
		}}
		if _, err := (&Agent{}).ttsSynthesize(context.Background(), app, p); !errors.As(err, &rpcErr) || rpcErr.Code != -32602 {
			t.Fatalf("case %d ttsSynthesize err = %v, want -32602", i, err)
		}
		if app.callCount() != 0 {
			t.Fatalf("case %d: getAuthStatus called for invalid params", i)
		}
	}
	// 边界恰好 4096 个 BMP 字符 / 2048 个 emoji (4096 UTF-16 units) 应通过权限校验。
	for _, okText := range []string{strings.Repeat("汉", 4096), strings.Repeat("😀", 2048)} {
		if err := remoteRPCPermission("codexrm/tts/synthesize", map[string]any{"mode": "read-aloud", "text": okText}); err != nil {
			t.Fatalf("valid boundary text rejected: %v", err)
		}
	}
	if err := remoteRPCPermission("codexrm/tts/status", nil); err != nil {
		t.Fatalf("status nil params rejected: %v", err)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("invalid params reached upstream %d times", upstreamHits.Load())
	}
}

func TestTTS401RefreshRetryAndErrorRedaction(t *testing.T) {
	t.Run("401 then 200 refreshes once", func(t *testing.T) {
		jwt1 := makeTTSTestJWT(t, "acct-old")
		jwt2 := makeTTSTestJWT(t, "acct-new")
		audio := []byte("fresh-audio-bytes")
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			if n == 1 {
				if r.Header.Get("Authorization") != "Bearer "+jwt1 {
					t.Errorf("req1 auth = %q", r.Header.Get("Authorization"))
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"expired token"}}`))
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+jwt2 || r.Header.Get("ChatGPT-Account-Id") != "acct-new" {
				t.Errorf("req2 headers wrong: auth=%q acct=%q", r.Header.Get("Authorization"), r.Header.Get("ChatGPT-Account-Id"))
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(audio)
		}))
		defer srv.Close()
		withTTSMockEnv(t, srv.URL+"/backend-api")

		app := &fakeTTSAuthCaller{fn: func(idx int, params map[string]any) (json.RawMessage, error) {
			if idx == 0 {
				return mustJSON(map[string]any{"authMethod": "chatgpt", "authToken": jwt1}), nil
			}
			return mustJSON(map[string]any{"authMethod": "chatgpt", "authToken": jwt2}), nil
		}}
		res, err := (&Agent{}).ttsSynthesize(context.Background(), app, map[string]any{"mode": "read-aloud", "text": "hi"})
		if err != nil || res["ok"] != true {
			t.Fatalf("res=%#v err=%v", res, err)
		}
		if hits.Load() != 2 || app.callCount() != 2 {
			t.Fatalf("hits=%d authCalls=%d, want 2/2", hits.Load(), app.callCount())
		}
		if app.calls[0]["refreshToken"] != false || app.calls[1]["refreshToken"] != true {
			t.Fatalf("refresh flags wrong: %#v", app.calls)
		}
	})

	t.Run("401 twice returns redacted status 401 and stops at 2 requests", func(t *testing.T) {
		jwt1 := makeTTSTestJWT(t, "acct-1")
		jwt2 := makeTTSTestJWT(t, "acct-1")
		secretJWT := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.verysecretsignature12345"
		secretKey := "sk-liveABCDEFGHIJKLMNOPQRSTUVWXYZ123456"
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"denied for Bearer supersecretbearer123 ` + secretJWT + ` ` + secretKey + `"}}`))
		}))
		defer srv.Close()
		withTTSMockEnv(t, srv.URL+"/backend-api")

		app := &fakeTTSAuthCaller{fn: func(idx int, _ map[string]any) (json.RawMessage, error) {
			tok := jwt1
			if idx > 0 {
				tok = jwt2
			}
			return mustJSON(map[string]any{"authMethod": "chatgptAuthTokens", "authToken": tok}), nil
		}}
		res, err := (&Agent{}).ttsSynthesize(context.Background(), app, map[string]any{"mode": "read-aloud", "text": "hi"})
		if err != nil {
			t.Fatalf("non-2xx upstream should return structured result, got err %v", err)
		}
		if res["ok"] != false || resultInt(res["status"]) != 401 {
			t.Fatalf("res = %#v, want ok=false status=401", res)
		}
		if hits.Load() != 2 {
			t.Fatalf("upstream hits = %d, want 2", hits.Load())
		}
		if app.callCount() != 2 || app.calls[0]["refreshToken"] != false || app.calls[1]["refreshToken"] != true {
			t.Fatalf("auth call sequence wrong: %#v", app.calls)
		}
		encoded := string(mustJSON(res))
		for _, leak := range []string{"supersecretbearer123", "eyJhbGci", secretJWT, "sk-live", secretKey} {
			if strings.Contains(encoded, leak) {
				t.Fatalf("result leaked secret %q: %s", leak, encoded)
			}
		}
	})

	t.Run("401 then refresh returns non-chatgpt sends no second upstream request", func(t *testing.T) {
		jwt1 := makeTTSTestJWT(t, "acct-1")
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized"))
		}))
		defer srv.Close()
		withTTSMockEnv(t, srv.URL+"/backend-api")
		app := &fakeTTSAuthCaller{fn: func(idx int, _ map[string]any) (json.RawMessage, error) {
			if idx == 0 {
				return mustJSON(map[string]any{"authMethod": "chatgpt", "authToken": jwt1}), nil
			}
			return mustJSON(map[string]any{"authMethod": "apikey", "authToken": "sk-key"}), nil
		}}
		_, err := (&Agent{}).ttsSynthesize(context.Background(), app, map[string]any{"mode": "read-aloud", "text": "hi"})
		if err == nil || !strings.Contains(err.Error(), "TTS_NO_CHATGPT_AUTH") {
			t.Fatalf("err = %v, want TTS_NO_CHATGPT_AUTH", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("upstream hits = %d, want 1", hits.Load())
		}
	})
}

func TestTTSUpstreamStatusPassthroughAndLongErrorTruncation(t *testing.T) {
	jwt := makeTTSTestJWT(t, "acct-1")
	for _, st := range []int{403, 404, 422, 429, 500} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			_, _ = w.Write([]byte(`{"detail":"bad request eyJhbGciOiJIUzI1NiJ9abcdefg.payload.sig sk-secretkey9999 ` + strings.Repeat("x", 20000) + `"}`))
		}))
		withTTSMockEnv(t, srv.URL+"/backend-api")
		app := &fakeTTSAuthCaller{fn: func(_ int, _ map[string]any) (json.RawMessage, error) {
			return mustJSON(map[string]any{"authMethod": "chatgpt", "authToken": jwt}), nil
		}}
		res, err := (&Agent{}).ttsSynthesize(context.Background(), app, map[string]any{"mode": "read-aloud", "text": "hi"})
		srv.Close()
		if err != nil || res["ok"] != false || resultInt(res["status"]) != st {
			t.Fatalf("status %d: res=%#v err=%v", st, res, err)
		}
		msg := res["errorMessage"].(string)
		if strings.Contains(msg, "eyJhbGci") || strings.Contains(msg, "sk-secret") {
			t.Fatalf("status %d errorMessage not redacted: %s", st, msg)
		}
		if n := len([]rune(msg)); n > ttsMaxErrorSummaryRun+1 {
			t.Fatalf("errorMessage not truncated: %d runes", n)
		}
	}
}

func TestTTSCrossOriginRedirectBlockedAndSameOriginAllowed(t *testing.T) {
	jwt := makeTTSTestJWT(t, "acct-1")
	var evilHits atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("evil"))
	}))
	defer evil.Close()

	var sameOriginHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/backend-api/read-aloud/synthesize", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+"/collect?auth=leak", http.StatusFound)
	})
	mux.HandleFunc("/backend-api/same-origin", func(w http.ResponseWriter, r *http.Request) {
		sameOriginHits.Add(1)
		http.Redirect(w, r, "/backend-api/final-audio", http.StatusFound)
	})
	mux.HandleFunc("/backend-api/final-audio", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Errorf("same-origin redirect lost Authorization")
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("redirected-audio-ok"))
	})
	mux.HandleFunc("/backend-api/loop1", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/backend-api/loop2", http.StatusFound)
	})
	mux.HandleFunc("/backend-api/loop2", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/backend-api/loop3", http.StatusFound)
	})
	mux.HandleFunc("/backend-api/loop3", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/backend-api/final-audio", http.StatusFound)
	})
	mux.HandleFunc("/backend-api/chain", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/backend-api/loop1", http.StatusFound)
	})
	mainSrv := httptest.NewServer(mux)
	defer mainSrv.Close()

	// 1. 跨域重定向必须被阻断，evil 收到 0 请求。
	withTTSMockEnv(t, mainSrv.URL+"/backend-api")
	app := &fakeTTSAuthCaller{fn: func(_ int, _ map[string]any) (json.RawMessage, error) {
		return mustJSON(map[string]any{"authMethod": "chatgpt", "authToken": jwt}), nil
	}}
	res, err := (&Agent{}).ttsSynthesize(context.Background(), app, map[string]any{"mode": "read-aloud", "text": "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if res["ok"] != false || evilHits.Load() != 0 {
		t.Fatalf("cross-origin redirect leaked: res=%#v evilHits=%d", res, evilHits.Load())
	}

	// 2. 同 host 重定向（≤2 跳）允许并保留鉴权头。
	for _, target := range []string{"/backend-api/same-origin", "/backend-api/chain"} {
		targetURL := mainSrv.URL + target
		req, _ := http.NewRequest(http.MethodGet, targetURL, nil)
		req.Header.Set("Authorization", "Bearer "+jwt)
		httpRes, err := ttsHTTPClient.Do(req)
		if err != nil {
			t.Fatalf("same-origin redirect chain %s failed: %v", target, err)
		}
		b, _ := io.ReadAll(httpRes.Body)
		_ = httpRes.Body.Close()
		if target == "/backend-api/same-origin" {
			if httpRes.StatusCode != 200 || !bytes.Equal(b, []byte("redirected-audio-ok")) {
				t.Fatalf("same-origin 2-hop redirect should succeed, got %d %q", httpRes.StatusCode, b)
			}
		} else if httpRes.StatusCode == 200 && bytes.Equal(b, []byte("redirected-audio-ok")) {
			t.Fatalf(">2 hop redirect chain should be capped at 2 hops, got final audio")
		}
	}
}

func TestTTSAudioSizeLimitAndContentTypeCheck(t *testing.T) {
	jwt := makeTTSTestJWT(t, "acct-1")
	mode := "oversize"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "oversize":
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("Content-Length", "8388609")
			_, _ = io.CopyN(w, bytes.NewReader(make([]byte, ttsMaxAudioBytes+1)), ttsMaxAudioBytes+1)
		case "exact":
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(make([]byte, ttsMaxAudioBytes))
		case "html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html>challenge</html>"))
		}
	}))
	defer srv.Close()
	withTTSMockEnv(t, srv.URL+"/backend-api")
	app := &fakeTTSAuthCaller{fn: func(_ int, _ map[string]any) (json.RawMessage, error) {
		return mustJSON(map[string]any{"authMethod": "chatgpt", "authToken": jwt}), nil
	}}
	a := &Agent{}

	res, err := a.ttsSynthesize(context.Background(), app, map[string]any{"mode": "read-aloud", "text": "hi"})
	if err != nil || res["ok"] != false {
		t.Fatalf("oversize 8 MiB+1 must be rejected: res=%#v err=%v", res, err)
	}

	mode = "html"
	res, err = a.ttsSynthesize(context.Background(), app, map[string]any{"mode": "read-aloud", "text": "hi"})
	if err != nil || res["ok"] != false {
		t.Fatalf("text/html 200 must not be returned as audio: res=%#v err=%v", res, err)
	}

	mode = "exact"
	res, err = a.ttsSynthesize(context.Background(), app, map[string]any{"mode": "read-aloud", "text": "hi"})
	if err != nil || res["ok"] != true {
		t.Fatalf("exact 8 MiB should be accepted: err=%v ok=%v", err, res["ok"])
	}
	dec, err := base64.StdEncoding.DecodeString(res["audioBase64"].(string))
	if err != nil || len(dec) != ttsMaxAudioBytes {
		t.Fatalf("exact 8 MiB decoded len = %d err=%v", len(dec), err)
	}
}

func TestTTSSecureRelayPayloadFitsMaxPlaintext(t *testing.T) {
	audio := make([]byte, ttsMaxAudioBytes)
	for i := range audio {
		audio[i] = byte((i * 31) & 0xff)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("OAI-Read-Aloud-Model", "latest")
		_, _ = w.Write(audio)
	}))
	defer srv.Close()
	withTTSMockEnv(t, srv.URL+"/backend-api")

	jwt := makeTTSTestJWT(t, "acct-secure")
	app := newFakeAppServerClient(t, func(method string, params map[string]any) (any, *appserver.RPCError) {
		if method == "getAuthStatus" {
			return map[string]any{"authMethod": "chatgpt", "authToken": jwt}, nil
		}
		return nil, &appserver.RPCError{Code: -32601, Message: "unexpected"}
	})

	relay, clientChannel, clientConn := testEncryptedRelay(t)
	relay.agent.cfg.SecureRelay = true
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	innerReq := mustJSON(map[string]any{
		"id": 99, "method": "codexrm/tts/synthesize",
		"params": map[string]any{"mode": "read-aloud", "text": "hello", "format": "mp3"},
	})
	innerEnv := protocol.Envelope{Type: protocol.TypeClientMessage, StreamID: "s-tts", Message: innerReq}
	plainInner, err := json.Marshal(innerEnv)
	if err != nil {
		t.Fatal(err)
	}
	sealedInner, err := clientChannel.Seal(plainInner)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		relay.receive(protocol.Envelope{
			Type: protocol.TypeSecure, ClientID: testSecureRelayClient,
			Secure: &protocol.SecureFrame{Step: protocol.SecureData, Data: sealedInner},
		}, func(inner protocol.Envelope, reply sendEnvelope) {
			relay.agent.handle(ctx, app, reply, inner, nil)
		})
	}()

	_ = clientConn.SetReadDeadline(time.Now().Add(15 * time.Second))
	var outer protocol.Envelope
	if err := clientConn.ReadJSON(&outer); err != nil {
		t.Fatalf("read secure relay response frame: %v (agent handle did not emit frame or frame > MaxEnvelopeSize)", err)
	}
	<-done
	if outer.Secure == nil || outer.Secure.Step != protocol.SecureData {
		t.Fatalf("expected SecureData reply, got %+v", outer)
	}
	plain, err := clientChannel.Open(outer.Secure.Data)
	if err != nil {
		t.Fatalf("open secure relay reply: %v", err)
	}
	if len(plain) >= securechannel.MaxPlaintext {
		t.Fatalf("plaintext %d >= MaxPlaintext %d", len(plain), securechannel.MaxPlaintext)
	}
	var replyEnv protocol.Envelope
	if json.Unmarshal(plain, &replyEnv) != nil {
		t.Fatalf("inner reply envelope invalid")
	}
	var rpcResp struct {
		Result struct {
			OK          bool   `json:"ok"`
			AudioBase64 string `json:"audioBase64"`
		} `json:"result"`
		Error *appserver.RPCError `json:"error"`
	}
	if json.Unmarshal(replyEnv.Message, &rpcResp) != nil || rpcResp.Error != nil || !rpcResp.Result.OK {
		t.Fatalf("TTS RPC over SecureRelay failed: err=%+v len=%d", rpcResp.Error, len(replyEnv.Message))
	}
	gotAudio, err := base64.StdEncoding.DecodeString(rpcResp.Result.AudioBase64)
	if err != nil || !bytes.Equal(gotAudio, audio) {
		t.Fatalf("SecureRelay audio roundtrip mismatch: len=%d err=%v", len(gotAudio), err)
	}
}

func TestTTSParseWindowsProxyServer(t *testing.T) {
	cases := []struct {
		raw    string
		scheme string
		want   string // expected URL string, "" means nil proxy
	}{
		{"", "https", ""},
		{"   ", "https", ""},
		{"127.0.0.1:8848", "https", "http://127.0.0.1:8848"},
		{"http://127.0.0.1:7890", "https", "http://127.0.0.1:7890"},
		{"https://127.0.0.1:8443", "https", "https://127.0.0.1:8443"},
		{"https=127.0.0.1:8443;http=127.0.0.1:8080", "https", "http://127.0.0.1:8443"},
		{"https=127.0.0.1:8443;http=127.0.0.1:8080", "http", "http://127.0.0.1:8080"},
		{"http=127.0.0.1:8080", "https", "http://127.0.0.1:8080"},
		{" https = http://127.0.0.1:8443 ; http = http://127.0.0.1:8080 ;", "https", "http://127.0.0.1:8443"},
	}
	for _, tc := range cases {
		u, err := parseWindowsProxyServer(tc.raw, tc.scheme)
		if err != nil {
			t.Fatalf("parseWindowsProxyServer(%q, %q) err = %v", tc.raw, tc.scheme, err)
		}
		got := ""
		if u != nil {
			got = u.String()
		}
		if got != tc.want {
			t.Fatalf("parseWindowsProxyServer(%q, %q) = %q, want %q", tc.raw, tc.scheme, got, tc.want)
		}
	}
}

func TestTTSEnvProxyPriority(t *testing.T) {
	// 非 loopback 目标：优先环境变量代理，而非系统注册表代理。
	// 注意 Windows 环境变量大小写不敏感，不要再用小写同名变量覆盖。
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:18888")
	t.Setenv("NO_PROXY", "")

	oldSys := ttsSystemProxyFunc
	ttsSystemProxyFunc = func(string) (*url.URL, error) {
		return url.Parse("http://127.0.0.1:29999")
	}
	t.Cleanup(func() { ttsSystemProxyFunc = oldSys })

	req, _ := http.NewRequest(http.MethodGet, "https://chatgpt.com/backend-api/synthesize", nil)
	u, err := ttsProxyForRequest(req)
	if err != nil || u == nil || u.Host != "127.0.0.1:18888" {
		t.Fatalf("env proxy not preferred: u=%v err=%v", u, err)
	}

	// 环境变量为空时回落到系统代理函数。
	t.Setenv("HTTPS_PROXY", "")
	u, err = ttsProxyForRequest(req)
	if err != nil || u == nil || u.Host != "127.0.0.1:29999" {
		t.Fatalf("system proxy fallback failed: u=%v err=%v", u, err)
	}

	// loopback 请求绕过代理。
	loopReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:9999/x", nil)
	u, err = ttsProxyForRequest(loopReq)
	if err != nil || u != nil {
		t.Fatalf("loopback should bypass proxy: u=%v err=%v", u, err)
	}
}
