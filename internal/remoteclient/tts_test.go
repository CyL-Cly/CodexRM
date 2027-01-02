package remoteclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func setupTTSServerWithDevices(t *testing.T) *Server {
	t.Helper()
	s := startTestServer(t, Options{})
	if err := s.store.saveDevice(PairedDevice{
		ID: "dev-tts-1", Server: "https://relay.example", AgentID: "agent-1", ClientID: "cli-1", Alias: "远端电脑1",
	}, &deviceSecrets{}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.saveDevice(PairedDevice{
		ID: "dev-tts-2", Server: "https://relay.example", AgentID: "agent-2", ClientID: "cli-2", Alias: "远端电脑2",
	}, &deviceSecrets{}); err != nil {
		t.Fatal(err)
	}
	return s
}

func ttsAuthHeaders(s *Server) map[string]string {
	return map[string]string{"Authorization": "Bearer " + s.Token(), "X-CodexRM-CSRF": "1"}
}

func TestTTSHTTPRouteGuardsAndMethodWhitelist(t *testing.T) {
	s := setupTTSServerWithDevices(t)
	s.ttsCallRPC = func(ctx context.Context, deviceID, method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
		return rawJSON(map[string]any{
			"ok": true, "status": 200, "contentType": "audio/mpeg", "audioBase64": base64.StdEncoding.EncodeToString([]byte("mp3")),
		}), nil
	}
	base := strings.TrimRight(s.URL(), "/")
	bearer := ttsAuthHeaders(s)

	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodHead} {
		code, hdr, _ := doTestRequest(t, m, base+"/api/client/tts/synthesize", []byte(`{}`), "application/json", bearer)
		if code != http.StatusMethodNotAllowed || hdr.Get("Allow") != http.MethodPost {
			t.Fatalf("%s /tts/synthesize = %d Allow=%q, want 405 POST", m, code, hdr.Get("Allow"))
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		code, hdr, _ := doTestRequest(t, m, base+"/api/client/tts/status", []byte(`{}`), "application/json", bearer)
		if code != http.StatusMethodNotAllowed || hdr.Get("Allow") != http.MethodGet {
			t.Fatalf("%s /tts/status = %d Allow=%q, want 405 GET", m, code, hdr.Get("Allow"))
		}
	}

	// 无 session cookie 且无 Bearer -> 401。
	code, _, _ := doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize", []byte(`{"mode":"read-aloud","text":"hi"}`), "application/json", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated synthesize = %d, want 401", code)
	}
	code, _, _ = doTestRequest(t, http.MethodGet, base+"/api/client/tts/status", nil, "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", code)
	}

	// 只有 session cookie 但缺 CSRF 头 -> 403。
	cookieOnly := map[string]string{"Cookie": sessionCookieName + "=" + s.Token(), "Origin": base}
	code, _, _ = doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize", []byte(`{"mode":"read-aloud","text":"hi"}`), "application/json", cookieOnly)
	if code != http.StatusForbidden {
		t.Fatalf("cookie without CSRF = %d, want 403", code)
	}

	// cookie + CSRF 但跨域 Origin -> 403。
	cookieBadOrigin := map[string]string{
		"Cookie": sessionCookieName + "=" + s.Token(), "X-CodexRM-CSRF": "1", "Origin": "http://evil.example",
	}
	code, _, _ = doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize", []byte(`{"mode":"read-aloud","text":"hi"}`), "application/json", cookieBadOrigin)
	if code != http.StatusForbidden {
		t.Fatalf("cookie with evil origin = %d, want 403", code)
	}

	// cookie + CSRF + 同源 Origin -> 200 二进制。
	cookieOK := map[string]string{
		"Cookie": sessionCookieName + "=" + s.Token(), "X-CodexRM-CSRF": "1", "Origin": base,
	}
	code, hdr, body := doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize", []byte(`{"mode":"read-aloud","text":"hi"}`), "application/json", cookieOK)
	if code != http.StatusOK || string(body) != "mp3" || hdr.Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("cookie+csrf valid request = %d ct=%s body=%q", code, hdr.Get("Content-Type"), body)
	}

	// 非 loopback Host -> 403。
	badHost := map[string]string{"Authorization": "Bearer " + s.Token(), "Host": "attacker.example"}
	code, _, _ = doTestRequest(t, http.MethodGet, base+"/api/client/tts/status", nil, "", badHost)
	if code != http.StatusForbidden {
		t.Fatalf("bad host status = %d, want 403", code)
	}

	// 既有 GET / CSP 断言保持不变（严格等于 webviewCSP），POST /backend-api/synthesize 仍 405。
	code, hdr, _ = doTestRequest(t, http.MethodGet, base+"/", nil, "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET / = %d", code)
	}
	csp := hdr.Get("Content-Security-Policy")
	if csp != webviewCSP || !strings.Contains(csp, "connect-src 'self'") || strings.Contains(csp, "chatgpt.com") {
		t.Fatalf("CSP changed or relaxed: %s", csp)
	}
	code, hdr, _ = doTestRequest(t, http.MethodPost, base+"/backend-api/synthesize", []byte(`{}`), "application/json", bearer)
	if code != http.StatusMethodNotAllowed || hdr.Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST /backend-api/synthesize = %d Allow=%q, want 405 GET, HEAD", code, hdr.Get("Allow"))
	}
}

func TestTTSStatusReturnsOnlyWhitelistFields(t *testing.T) {
	s := setupTTSServerWithDevices(t)
	var mu sync.Mutex
	var seenDevices, seenMethods []string
	mode := "chatgpt"
	s.ttsCallRPC = func(ctx context.Context, deviceID, method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
		mu.Lock()
		seenDevices = append(seenDevices, deviceID)
		seenMethods = append(seenMethods, method)
		mu.Unlock()
		if method != "codexrm/tts/status" {
			t.Errorf("status RPC method = %q", method)
		}
		if mode == "chatgpt" {
			return rawJSON(map[string]any{
				"available": true, "mode": "chatgpt",
				"authToken": "eyJhbGciOiJIUzI1NiJ9.supersecretpayload.sig",
				"token":     "another-secret", "accountId": "acct-secret-123",
				"email": "user@example.com", "reason": "ok", "extra": "drop-me",
			}), nil
		}
		return rawJSON(map[string]any{
			"available": false, "mode": "none", "reason": "no_chatgpt_auth",
			"message": "当前配对电脑未登录 ChatGPT 官方账号，无法调用官方朗读接口", "authToken": "",
		}), nil
	}

	base := strings.TrimRight(s.URL(), "/")
	bearer := ttsAuthHeaders(s)
	allowedKeys := map[string]bool{"ok": true, "available": true, "mode": true, "reason": true, "message": true}

	code, hdr, body := doTestRequest(t, http.MethodGet, base+"/api/client/tts/status", nil, "", bearer)
	if code != http.StatusOK {
		t.Fatalf("status code = %d body=%s", code, body)
	}
	if cc := hdr.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("status Cache-Control = %q", cc)
	}
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		t.Fatalf("status not JSON: %s", body)
	}
	for k := range m {
		if !allowedKeys[k] {
			t.Fatalf("status contains non-whitelist field %q: %s", k, body)
		}
	}
	rawStr := string(body)
	for _, leak := range []string{"eyJ", "supersecretpayload", "another-secret", "acct-secret", "user@example.com", "drop-me"} {
		if strings.Contains(rawStr, leak) {
			t.Fatalf("status leaked %q: %s", leak, rawStr)
		}
	}
	if m["available"] != true || m["mode"] != "chatgpt" || m["ok"] != true {
		t.Fatalf("status fields = %#v", m)
	}

	mode = "none"
	code, _, body = doTestRequest(t, http.MethodGet, base+"/api/client/tts/status?deviceId=dev-tts-2", nil, "", bearer)
	if code != http.StatusOK {
		t.Fatalf("status none code = %d", code)
	}
	if json.Unmarshal(body, &m) != nil || m["available"] != false || m["mode"] != "none" || m["reason"] != "no_chatgpt_auth" || m["message"] == "" {
		t.Fatalf("status none body = %s", body)
	}
	mu.Lock()
	defer mu.Unlock()
	if seenDevices[0] != "dev-tts-1" || seenDevices[1] != "dev-tts-2" {
		t.Fatalf("device selection wrong: %v", seenDevices)
	}
	for _, sm := range seenMethods {
		if sm != "codexrm/tts/status" {
			t.Fatalf("wrong RPC method: %v", seenMethods)
		}
	}
}

func TestTTSSynthesizeBinaryAudioAndNeverCachesOrWritesFiles(t *testing.T) {
	s := setupTTSServerWithDevices(t)
	audio := []byte{0x49, 0x44, 0x33, 0x04, 0x00, 0xff, 0xfb, 0x90, 0x64, 0x00, 0x01, 0x02, '{', '}', 0x00, 0xfe}

	snapshotFiles := func() map[string]bool {
		out := map[string]bool{}
		for _, dir := range []string{s.stateDir, s.dataDir} {
			_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
				if err == nil && info != nil && !info.IsDir() {
					out[p] = true
				}
				return nil
			})
		}
		return out
	}
	before := snapshotFiles()

	var gotMethod, gotDevice string
	var gotParams map[string]any
	s.ttsCallRPC = func(ctx context.Context, deviceID, method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
		gotMethod, gotDevice, gotParams = method, deviceID, params
		return rawJSON(map[string]any{
			"ok": true, "status": 200, "contentType": "audio/mpeg", "model": "latest",
			"audioBase64": base64.StdEncoding.EncodeToString(audio),
		}), nil
	}

	base := strings.TrimRight(s.URL(), "/")
	code, hdr, body := doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize",
		[]byte(`{"mode":"read-aloud","text":"你好","format":"mp3","model":"latest"}`), "application/json", ttsAuthHeaders(s))
	if code != http.StatusOK {
		t.Fatalf("synthesize status = %d body=%s", code, body)
	}
	if !bytes.Equal(body, audio) {
		t.Fatalf("audio bytes mismatch: got %d bytes %x, want %x", len(body), body, audio)
	}
	if hdr.Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("Content-Type = %q, want audio/mpeg", hdr.Get("Content-Type"))
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("nosniff header missing: %v", hdr)
	}
	if cc := hdr.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if hdr.Get("OAI-Read-Aloud-Model") != "latest" {
		t.Fatalf("OAI-Read-Aloud-Model = %q", hdr.Get("OAI-Read-Aloud-Model"))
	}
	if gotMethod != "codexrm/tts/synthesize" || gotDevice != "dev-tts-1" {
		t.Fatalf("RPC called with method=%q device=%q", gotMethod, gotDevice)
	}
	if _, ok := gotParams["deviceId"]; ok {
		t.Fatalf("deviceId leaked into agent params: %#v", gotParams)
	}
	if gotParams["mode"] != "read-aloud" || gotParams["text"] != "你好" || gotParams["format"] != "mp3" {
		t.Fatalf("params = %#v", gotParams)
	}

	// 不写 s.cache（history-cache 目录不产生），也不写任何音频文件到 .state / dataDir。
	if _, err := os.Stat(filepath.Join(s.dataDir, "history-cache")); !os.IsNotExist(err) {
		t.Fatalf("history-cache directory created: err=%v", err)
	}
	after := snapshotFiles()
	for p := range after {
		if !before[p] {
			t.Fatalf("unexpected file created by TTS: %s", p)
		}
	}
	for _, ext := range []string{".mp3", ".aac", ".ogg", ".webm", ".wav"} {
		for p := range after {
			if strings.HasSuffix(strings.ToLower(p), ext) {
				t.Fatalf("audio file written to disk: %s", p)
			}
		}
	}
}

func TestTTSSynthesizePassesThroughUpstreamStatusCodes(t *testing.T) {
	s := setupTTSServerWithDevices(t)
	statuses := []int{401, 403, 404, 422}
	current := 401
	secretMsg := "upstream rejected: Bearer superSecretToken999 eyJhbGciOiJIUzI1NiJ9.payloadpart123.sigpart sk-liveSecretKey123456789 "
	s.ttsCallRPC = func(ctx context.Context, deviceID, method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
		return rawJSON(map[string]any{
			"ok": false, "status": current, "contentType": "application/json", "errorMessage": secretMsg,
		}), nil
	}

	base := strings.TrimRight(s.URL(), "/")
	for _, st := range statuses {
		current = st
		code, hdr, body := doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize",
			[]byte(`{"mode":"legacy","conversationId":"conv1","messageId":"msg1","format":"webm"}`), "application/json", ttsAuthHeaders(s))
		if code != st {
			t.Fatalf("upstream %d became HTTP %d (must never fake 200), body=%s", st, code, body)
		}
		if !strings.HasPrefix(hdr.Get("Content-Type"), "application/json") {
			t.Fatalf("expected JSON error body for upstream %d, got %q", st, hdr.Get("Content-Type"))
		}
		bodyStr := string(body)
		var m map[string]any
		if json.Unmarshal(body, &m) != nil || m["ok"] != false {
			t.Fatalf("expected ok=false JSON for %d: %s", st, bodyStr)
		}
		for _, leak := range []string{"superSecretToken999", "eyJhbGciOiJIUzI1NiJ9", "sk-liveSecretKey123456789"} {
			if strings.Contains(bodyStr, leak) {
				t.Fatalf("HTTP %d error body leaked %q: %s", st, leak, bodyStr)
			}
		}
	}

	// 上游 3xx 不得让浏览器跟随重定向（映射为 502 且不输出 Location）。
	current = 302
	code, hdr, _ := doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize",
		[]byte(`{"mode":"read-aloud","text":"hi"}`), "application/json", ttsAuthHeaders(s))
	if code != http.StatusBadGateway || hdr.Get("Location") != "" {
		t.Fatalf("upstream 302 mapping = %d Location=%q", code, hdr.Get("Location"))
	}
}

func TestTTSSynthesizeMapsNoChatGPTAuth(t *testing.T) {
	s := setupTTSServerWithDevices(t)
	s.ttsCallRPC = func(ctx context.Context, deviceID, method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
		return nil, &rpcError{
			Code:    -32010,
			Message: "TTS_NO_CHATGPT_AUTH: 当前配对电脑未登录 ChatGPT 官方账号，无法调用官方朗读接口",
			Data:    json.RawMessage(`{"code":"TTS_NO_CHATGPT_AUTH"}`),
		}
	}
	base := strings.TrimRight(s.URL(), "/")
	code, _, body := doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize",
		[]byte(`{"mode":"read-aloud","text":"hi"}`), "application/json", ttsAuthHeaders(s))
	if code != http.StatusConflict && code != http.StatusUnauthorized {
		t.Fatalf("TTS_NO_CHATGPT_AUTH status = %d, want 409 or 401 (body=%s)", code, body)
	}
	var m map[string]any
	if json.Unmarshal(body, &m) != nil || m["ok"] != false || m["code"] != "TTS_NO_CHATGPT_AUTH" {
		t.Fatalf("TTS_NO_CHATGPT_AUTH body = %s", body)
	}
	errStr, ok := m["error"].(string)
	if !ok || !strings.Contains(errStr, "未登录 ChatGPT 官方账号") {
		t.Fatalf("error field must be Chinese string message, got %#v", m["error"])
	}

	// 普通 RPC 错误 -> 502 且脱敏。
	s.ttsCallRPC = func(ctx context.Context, deviceID, method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
		return nil, &rpcError{Code: -32603, Message: "boom Bearer tokensecretvalue123456"}
	}
	code, _, body = doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize",
		[]byte(`{"mode":"read-aloud","text":"hi"}`), "application/json", ttsAuthHeaders(s))
	if code != http.StatusBadGateway || strings.Contains(string(body), "tokensecretvalue123456") {
		t.Fatalf("generic RPC error = %d body=%s", code, body)
	}
}

func TestTTSSynthesizeStrictValidationAndDeviceSelection(t *testing.T) {
	s := setupTTSServerWithDevices(t)
	var calls atomic.Int32
	var lastDevice string
	s.ttsCallRPC = func(ctx context.Context, deviceID, method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
		calls.Add(1)
		lastDevice = deviceID
		return rawJSON(map[string]any{
			"ok": true, "status": 200, "contentType": "audio/ogg",
			"audioBase64": base64.StdEncoding.EncodeToString([]byte("opus-bytes")),
		}), nil
	}

	base := strings.TrimRight(s.URL(), "/")
	bearer := ttsAuthHeaders(s)

	badBodies := []string{
		``,
		`{}`,
		`{"mode":"invalid","text":"hi"}`,
		`{"mode":"read-aloud","text":"hi","format":"wav"}`,
		`{"mode":"read-aloud","text":"hi","model":"gpt-4"}`,
		`{"mode":"read-aloud","text":""}`,
		`{"mode":"read-aloud","text":"   "}`,
		`{"mode":"read-aloud","text":123}`,
		`{"mode":"read-aloud","messageParts":[""]}`,
		`{"mode":"read-aloud","messageParts":["ok",""]}`,
		`{"mode":"read-aloud","messageParts":"text"}`,
		`{"mode":"legacy","conversationId":"c"}`,
		`{"mode":"legacy","conversationId":"c/1","messageId":"m"}`,
		`{"mode":"legacy","conversationId":"c..1","messageId":"m"}`,
		`{"mode":"legacy","conversationId":"c 1","messageId":"m"}`,
		`{"mode":"legacy","conversationId":"c1","messageId":"m1","text":"x"}`,
		`{"mode":"read-aloud","text":"hi","conversationId":"c1"}`,
		`{"mode":"read-aloud","text":"hi","url":"https://evil.example"}`,
		`{"mode":"read-aloud","text":"hi","base_url":"https://evil.example"}`,
		`{"mode":"read-aloud","text":"hi","headers":{"Authorization":"Bearer x"}}`,
		`{"mode":"read-aloud","text":"hi","Authorization":"Bearer x"}`,
		`{"mode":"read-aloud","text":"hi","Cookie":"a=b"}`,
		`{"mode":"read-aloud","text":"hi","Host":"evil.example"}`,
		`{"mode":"read-aloud","text":"hi","endpoint":"/synthesize"}`,
		`{"mode":"read-aloud","text":"hi"} {"extra":1}`,
		`{"mode":"read-aloud","text":"` + strings.Repeat("字", 4097) + `"}`,
		`{"mode":"read-aloud","messageParts":["` + strings.Repeat("a", 3000) + `","` + strings.Repeat("b", 2000) + `"]}`,
		`{"mode":"read-aloud","text":"hi","deviceId":123}`,
	}
	for i, raw := range badBodies {
		code, _, _ := doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize", []byte(raw), "application/json", bearer)
		if code != http.StatusBadRequest {
			t.Fatalf("case %d body=%s expected 400, got %d", i, raw, code)
		}
	}
	// 超过 64 KiB 的 body。
	big := `{"mode":"read-aloud","text":"hi","deviceId":"` + strings.Repeat("a", 70<<10) + `"}`
	if len(big) <= ttsHTTPMaxBodyBytes {
		t.Fatal("test body must exceed 64 KiB")
	}
	code, _, _ := doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize", []byte(big), "application/json", bearer)
	if code != http.StatusBadRequest {
		t.Fatalf("oversize body expected 400, got %d", code)
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid requests triggered %d RPC calls, want 0", calls.Load())
	}

	// 非白名单 contentType 拒绝当音频输出。
	s.ttsCallRPC = func(ctx context.Context, deviceID, method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
		calls.Add(1)
		lastDevice = deviceID
		return rawJSON(map[string]any{
			"ok": true, "status": 200, "contentType": "application/json",
			"audioBase64": base64.StdEncoding.EncodeToString([]byte("{}")),
		}), nil
	}
	code, _, _ = doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize", []byte(`{"mode":"read-aloud","text":"hi"}`), "application/json", bearer)
	if code != http.StatusBadGateway {
		t.Fatalf("non-audio contentType should return 502, got %d", code)
	}
	s.ttsCallRPC = func(ctx context.Context, deviceID, method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
		calls.Add(1)
		lastDevice = deviceID
		return rawJSON(map[string]any{
			"ok": true, "status": 200, "contentType": "audio/ogg",
			"audioBase64": base64.StdEncoding.EncodeToString([]byte("opus-bytes")),
		}), nil
	}
	beforeValid := calls.Load()

	// query deviceId 优先。
	code, hdr, body := doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize?deviceId=dev-tts-2",
		[]byte(`{"mode":"read-aloud","text":"hi","deviceId":"dev-tts-1"}`), "application/json", bearer)
	if code != http.StatusOK || lastDevice != "dev-tts-2" || hdr.Get("Content-Type") != "audio/ogg" || string(body) != "opus-bytes" {
		t.Fatalf("query deviceId routing failed: code=%d device=%s", code, lastDevice)
	}
	// body deviceId 次之。
	code, _, _ = doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize",
		[]byte(`{"mode":"read-aloud","text":"hi","deviceId":"dev-tts-2"}`), "application/json", bearer)
	if code != http.StatusOK || lastDevice != "dev-tts-2" {
		t.Fatalf("body deviceId routing failed: code=%d device=%s", code, lastDevice)
	}
	// 默认当前活跃设备。
	code, _, _ = doTestRequest(t, http.MethodPost, base+"/api/client/tts/synthesize",
		[]byte(`{"mode":"read-aloud","text":"hi"}`), "application/json", bearer)
	if code != http.StatusOK || lastDevice != "dev-tts-1" {
		t.Fatalf("default active device routing failed: code=%d device=%s", code, lastDevice)
	}
	if calls.Load() != beforeValid+3 {
		t.Fatalf("expected 3 valid RPC calls, got %d extra", calls.Load()-beforeValid)
	}
}

func TestTTSSynthesizePropagatesRequestContextCancellation(t *testing.T) {
	s := &Server{}
	started := make(chan struct{})
	sawCancel := make(chan bool, 1)
	s.ttsCallRPC = func(ctx context.Context, deviceID, method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
		close(started)
		<-ctx.Done()
		sawCancel <- ctx.Err() != nil
		return nil, ctx.Err()
	}

	req := httptest.NewRequest(http.MethodPost, "/api/client/tts/synthesize?deviceId=dev-tts-1", strings.NewReader(`{"mode":"read-aloud","text":"hi"}`))
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.handleTTSSynthesize(rec, req)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("hook did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not return promptly after context cancellation")
	}
	if !<-sawCancel {
		t.Fatal("downstream RPC context did not observe cancellation")
	}
}

func TestTTSRPCMethodNotInCacheableList(t *testing.T) {
	if isCacheableMethod("codexrm/tts/synthesize") || isCacheableMethod("codexrm/tts/status") {
		t.Fatal("TTS methods must never be cacheable")
	}
	if isSideEffectingMethod("codexrm/tts/synthesize") {
		t.Fatal("TTS synthesize must not be marked as outcome-unknown side-effecting chat method")
	}
}
