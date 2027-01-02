package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
)

const (
	ttsDefaultBaseURL     = "https://chatgpt.com/backend-api"
	ttsMaxTextUnits       = 4096
	ttsMaxMessageParts    = 256
	ttsMaxLegacyIDLen     = 256
	ttsMaxAudioBytes      = 8 * 1024 * 1024
	ttsMaxErrorBodyBytes  = 64 * 1024
	ttsMaxErrorSummaryRun = 200
	ttsSynthesizeTimeout  = 60 * time.Second
	ttsStatusTimeout      = 15 * time.Second
	ttsNoAuthMessage      = "当前配对电脑未登录 ChatGPT 官方账号，无法调用官方朗读接口"
)

var (
	// ttsBaseURL 仅允许包内测试覆盖；生产固定为 ChatGPT 官方 backend-api。
	ttsBaseURL = ttsDefaultBaseURL
	// ttsSystemProxyFunc 由平台 build-tag 文件实现（Windows 读注册表，其他平台返回 nil）。
	ttsSystemProxyFunc = systemProxyForScheme
	ttsHTTPClient      = newTTSHTTPClient()

	ttsBearerRedact  = regexp.MustCompile(`(?i)\bBearer\s+[^\s,"'}]+`)
	ttsJWTRedact     = regexp.MustCompile(`\beyJ[A-Za-z0-9_.-]{8,}`)
	ttsKeyRedact     = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{3,}`)
	ttsAuthHdrRedact = regexp.MustCompile(`(?i)\b(authorization|cookie|x-api-key|api[_-]?key)\s*[:=]\s*[^\s,;]+`)
)

var ttsAllowedSynthesizeKeys = map[string]bool{
	"mode": true, "format": true, "text": true, "messageParts": true,
	"conversationId": true, "messageId": true, "model": true,
}

type ttsSynthesizeRequest struct {
	Mode           string
	Format         string
	Text           string
	MessageParts   []string
	ConversationID string
	MessageID      string
	Model          string
}

type ttsAuthCaller interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

func ttsInvalidParams(msg string) *appserver.RPCError {
	return &appserver.RPCError{Code: -32602, Message: msg}
}

func ttsNoAuthError() *appserver.RPCError {
	return &appserver.RPCError{
		Code:    -32010,
		Message: "TTS_NO_CHATGPT_AUTH: " + ttsNoAuthMessage,
		Data:    mustJSON(map[string]any{"code": "TTS_NO_CHATGPT_AUTH", "message": ttsNoAuthMessage}),
	}
}

func ttsOptionalString(params map[string]any, key string) (string, error) {
	v, ok := params[key]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", ttsInvalidParams("朗读参数 " + key + " 必须是字符串")
	}
	return s, nil
}

// ttsUTF16Units counts UTF-16 code units so neither rune nor UTF-16 length can exceed 4096.
func ttsUTF16Units(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
		if n > ttsMaxTextUnits {
			return n
		}
	}
	return n
}

func validTTSLegacyID(id string) bool {
	if id == "" || len(id) > ttsMaxLegacyIDLen || !utf8.ValidString(id) {
		return false
	}
	if strings.Contains(id, "..") || strings.ContainsAny(id, `/\?#`) {
		return false
	}
	return strings.IndexFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

func parseTTSSynthesizeParams(params map[string]any) (ttsSynthesizeRequest, error) {
	var req ttsSynthesizeRequest
	for k := range params {
		if !ttsAllowedSynthesizeKeys[k] {
			return req, ttsInvalidParams("不支持的官方朗读参数")
		}
	}
	mode, err := ttsOptionalString(params, "mode")
	if err != nil || (mode != "read-aloud" && mode != "legacy") {
		return req, ttsInvalidParams("朗读参数 mode 必须是 read-aloud 或 legacy")
	}
	format, err := ttsOptionalString(params, "format")
	if err != nil {
		return req, err
	}
	switch format {
	case "", "aac", "mp3", "opus", "webm":
	default:
		return req, ttsInvalidParams("朗读参数 format 不在白名单内")
	}
	model, err := ttsOptionalString(params, "model")
	if err != nil {
		return req, err
	}
	switch model {
	case "", "latest", "legacy":
	default:
		return req, ttsInvalidParams("朗读参数 model 不在白名单内")
	}
	text, err := ttsOptionalString(params, "text")
	if err != nil {
		return req, err
	}
	if !utf8.ValidString(text) || ttsUTF16Units(text) > ttsMaxTextUnits {
		return req, ttsInvalidParams("朗读文本超过 4096 字符上限或编码无效")
	}
	var parts []string
	if rawParts, ok := params["messageParts"]; ok && rawParts != nil {
		switch list := rawParts.(type) {
		case []string:
			parts = append([]string(nil), list...)
		case []any:
			if len(list) > ttsMaxMessageParts {
				return req, ttsInvalidParams("messageParts 条数过多")
			}
			parts = make([]string, 0, len(list))
			for _, item := range list {
				s, ok := item.(string)
				if !ok {
					return req, ttsInvalidParams("messageParts 每项必须是字符串")
				}
				parts = append(parts, s)
			}
		default:
			return req, ttsInvalidParams("messageParts 必须是字符串数组")
		}
	}
	if len(parts) > ttsMaxMessageParts {
		return req, ttsInvalidParams("messageParts 条数过多")
	}
	totalUnits := 0
	for _, part := range parts {
		if !utf8.ValidString(part) || strings.TrimSpace(part) == "" {
			return req, ttsInvalidParams("messageParts 每项必须非空且编码有效")
		}
		u := ttsUTF16Units(part)
		totalUnits += u
		if totalUnits > ttsMaxTextUnits {
			return req, ttsInvalidParams("messageParts 总长度超过 4096 字符上限")
		}
	}
	conversationID, err := ttsOptionalString(params, "conversationId")
	if err != nil {
		return req, err
	}
	messageID, err := ttsOptionalString(params, "messageId")
	if err != nil {
		return req, err
	}

	if mode == "read-aloud" {
		if conversationID != "" || messageID != "" {
			return req, ttsInvalidParams("conversationId / messageId 仅支持 legacy 模式")
		}
		if strings.TrimSpace(text) == "" && len(parts) == 0 {
			return req, ttsInvalidParams("朗读内容不能为空：请提供 text 或 messageParts")
		}
	} else {
		if text != "" || len(parts) > 0 {
			return req, ttsInvalidParams("legacy 模式不支持 text / messageParts")
		}
		if !validTTSLegacyID(conversationID) || !validTTSLegacyID(messageID) {
			return req, ttsInvalidParams("legacy 模式需要合法的 conversationId 与 messageId")
		}
	}

	return ttsSynthesizeRequest{
		Mode: mode, Format: format, Text: text, MessageParts: parts,
		ConversationID: conversationID, MessageID: messageID, Model: model,
	}, nil
}

func validTTSStatusParams(params map[string]any) error {
	for k, v := range params {
		if k != "deviceId" {
			return ttsInvalidParams("官方朗读状态查询不接受该参数")
		}
		if v != nil {
			if _, ok := v.(string); !ok {
				return ttsInvalidParams("deviceId 必须是字符串")
			}
		}
	}
	return nil
}

func (a *Agent) ttsRPC(ctx context.Context, app ttsAuthCaller, method string, params map[string]any) (map[string]any, error) {
	switch method {
	case "codexrm/tts/status":
		return a.ttsStatus(ctx, app, params)
	case "codexrm/tts/synthesize":
		return a.ttsSynthesize(ctx, app, params)
	default:
		return nil, &appserver.RPCError{Code: -32601, Message: "Unknown CodexRM method"}
	}
}

func isChatGPTAuthMethod(method string) bool {
	return method == "chatgpt" || method == "chatgptAuthTokens"
}

func (a *Agent) ttsStatus(ctx context.Context, app ttsAuthCaller, params map[string]any) (map[string]any, error) {
	if err := validTTSStatusParams(params); err != nil {
		return nil, err
	}
	if app == nil {
		return map[string]any{
			"available": false, "mode": "none", "reason": "no_chatgpt_auth", "message": ttsNoAuthMessage,
		}, nil
	}
	raw, err := app.Call(ctx, "getAuthStatus", map[string]any{"includeToken": false, "refreshToken": false})
	if err != nil {
		return map[string]any{
			"available": false, "mode": "none", "reason": "auth_status_unavailable", "message": "无法读取配对电脑的登录状态，请稍后重试",
		}, nil
	}
	// 只解析 authMethod，绝不读取或回传 token / accountId / JWT。
	var st struct {
		AuthMethod string `json:"authMethod"`
	}
	if json.Unmarshal(raw, &st) != nil {
		return map[string]any{
			"available": false, "mode": "none", "reason": "auth_status_unavailable", "message": "配对电脑登录状态格式异常",
		}, nil
	}
	if isChatGPTAuthMethod(st.AuthMethod) {
		return map[string]any{"available": true, "mode": "chatgpt"}, nil
	}
	return map[string]any{
		"available": false, "mode": "none", "reason": "no_chatgpt_auth", "message": ttsNoAuthMessage,
	}, nil
}

func (a *Agent) ttsAuthToken(ctx context.Context, app ttsAuthCaller, refresh bool) (token, accountID string, err error) {
	raw, callErr := app.Call(ctx, "getAuthStatus", map[string]any{"includeToken": true, "refreshToken": refresh})
	if callErr != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return "", "", ttsNoAuthError()
	}
	var st struct {
		AuthMethod string `json:"authMethod"`
		AuthToken  string `json:"authToken"`
	}
	if json.Unmarshal(raw, &st) != nil || !isChatGPTAuthMethod(st.AuthMethod) || st.AuthToken == "" {
		return "", "", ttsNoAuthError()
	}
	if strings.ContainsAny(st.AuthToken, " \t\r\n") {
		return "", "", ttsNoAuthError()
	}
	return st.AuthToken, chatGPTAccountIDFromJWT(st.AuthToken), nil
}

func chatGPTAccountIDFromJWT(token string) string {
	if len(token) > 64<<10 {
		return ""
	}
	parts := strings.Split(token, ".")
	if len(parts) < 2 || len(parts[1]) > 64<<10 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		payload, err = base64.URLEncoding.DecodeString(parts[1])
		if err != nil || len(payload) > 128<<10 {
			return ""
		}
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	id := ""
	if ns, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
		id, _ = ns["chatgpt_account_id"].(string)
	}
	if id == "" {
		id, _ = claims["chatgpt_account_id"].(string)
	}
	if len(id) == 0 || len(id) > 128 {
		return ""
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return ""
	}
	return id
}

func (a *Agent) ttsSynthesize(ctx context.Context, app ttsAuthCaller, params map[string]any) (map[string]any, error) {
	reqParams, err := parseTTSSynthesizeParams(params)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, ttsNoAuthError()
	}

	token, accountID, err := a.ttsAuthToken(ctx, app, false)
	if err != nil {
		return nil, err
	}

	base := strings.TrimRight(ttsBaseURL, "/")
	if base == "" {
		return ttsFailureResult(http.StatusBadGateway, "application/json", "官方朗读服务地址未配置"), nil
	}
	method := http.MethodPost
	targetURL := base + "/read-aloud/synthesize"
	var bodyBytes []byte
	if reqParams.Mode == "legacy" {
		method = http.MethodGet
		q := url.Values{}
		q.Set("conversation_id", reqParams.ConversationID)
		q.Set("message_id", reqParams.MessageID)
		if reqParams.Format != "" {
			q.Set("format", reqParams.Format)
		}
		targetURL = base + "/synthesize?" + q.Encode()
	} else {
		if reqParams.Format != "" {
			q := url.Values{}
			q.Set("format", reqParams.Format)
			targetURL += "?" + q.Encode()
		}
		if len(reqParams.MessageParts) > 0 {
			bodyBytes, err = json.Marshal(map[string]any{"message_parts": reqParams.MessageParts})
		} else {
			bodyBytes, err = json.Marshal(map[string]any{"text": reqParams.Text})
		}
		if err != nil {
			return nil, ttsInvalidParams("无法编码朗读请求内容")
		}
	}

	sendOnce := func(tok, acct string) (*http.Response, error) {
		var reader io.Reader
		if bodyBytes != nil {
			reader = bytes.NewReader(bodyBytes)
		}
		httpReq, reqErr := http.NewRequestWithContext(ctx, method, targetURL, reader)
		if reqErr != nil {
			return nil, reqErr
		}
		httpReq.Header.Set("Authorization", "Bearer "+tok)
		if acct != "" {
			httpReq.Header.Set("ChatGPT-Account-Id", acct)
		}
		if reqParams.Model != "" {
			httpReq.Header.Set("OAI-Read-Aloud-Model", reqParams.Model)
		}
		if method == http.MethodPost {
			httpReq.Header.Set("Content-Type", "application/json")
		}
		httpReq.Header.Set("originator", "Codex Desktop")
		httpReq.Header.Set("x-openai-web-frontend", "codex_webview")
		httpReq.Header.Set("x-openai-codex-window-type", "electron")
		return ttsHTTPClient.Do(httpReq)
	}

	resp, sendErr := sendOnce(token, accountID)
	if sendErr != nil {
		return ttsFailureResult(http.StatusBadGateway, "application/json", "无法连接 ChatGPT 官方朗读接口："+redactTTSSecrets(sendErr.Error(), 120)), nil
	}
	if resp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, ttsMaxErrorBodyBytes))
		_ = resp.Body.Close()
		refreshToken, refreshAcct, refreshErr := a.ttsAuthToken(ctx, app, true)
		if refreshErr != nil {
			return nil, refreshErr
		}
		resp, sendErr = sendOnce(refreshToken, refreshAcct)
		if sendErr != nil {
			return ttsFailureResult(http.StatusBadGateway, "application/json", "刷新凭据后请求官方朗读接口失败："+redactTTSSecrets(sendErr.Error(), 120)), nil
		}
	}
	defer resp.Body.Close()

	contentType := sanitizeTTSHeaderValue(resp.Header.Get("Content-Type"), 100)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		audioType := whitelistTTSAudioContentType(contentType)
		if audioType == "" {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, ttsMaxErrorBodyBytes))
			return ttsFailureResult(http.StatusBadGateway, contentType, "上游返回的内容类型不是支持的音频格式"), nil
		}
		audio, readErr := io.ReadAll(io.LimitReader(resp.Body, ttsMaxAudioBytes+1))
		if readErr != nil {
			return ttsFailureResult(http.StatusBadGateway, audioType, "读取官方朗读音频流失败"), nil
		}
		if len(audio) > ttsMaxAudioBytes {
			out := ttsFailureResult(http.StatusRequestEntityTooLarge, audioType, "TTS_AUDIO_TOO_LARGE: 合成音频超过 8 MiB 上限，请分段朗读")
			out["code"] = "TTS_AUDIO_TOO_LARGE"
			return out, nil
		}
		if len(audio) == 0 {
			return ttsFailureResult(http.StatusBadGateway, audioType, "上游返回了空音频内容"), nil
		}
		model := resp.Header.Get("OAI-Read-Aloud-Model")
		if model != "latest" && model != "legacy" {
			model = ""
		}
		return map[string]any{
			"ok":          true,
			"status":      resp.StatusCode,
			"contentType": audioType,
			"model":       model,
			"audioBase64": base64.StdEncoding.EncodeToString(audio),
		}, nil
	}

	errBody, _ := io.ReadAll(io.LimitReader(resp.Body, ttsMaxErrorBodyBytes))
	summary := summarizeTTSUpstreamError(errBody, resp.StatusCode)
	return map[string]any{
		"ok":           false,
		"status":       resp.StatusCode,
		"contentType":  contentType,
		"errorMessage": summary,
	}, nil
}

func ttsFailureResult(status int, contentType, msg string) map[string]any {
	if status == 0 {
		status = http.StatusBadGateway
	}
	return map[string]any{
		"ok":           false,
		"status":       status,
		"contentType":  contentType,
		"errorMessage": redactTTSSecrets(msg, ttsMaxErrorSummaryRun),
	}
}

func whitelistTTSAudioContentType(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "audio/aac"
	}
	mt, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return ""
	}
	switch strings.ToLower(mt) {
	case "audio/aac":
		return "audio/aac"
	case "audio/mpeg", "audio/mp3":
		return "audio/mpeg"
	case "audio/ogg":
		return "audio/ogg"
	case "audio/opus":
		return "audio/opus"
	case "audio/webm":
		return "audio/webm"
	case "audio/mp4":
		return "audio/mp4"
	case "audio/wav", "audio/x-wav":
		return "audio/wav"
	default:
		return ""
	}
}

func redactTTSSecrets(s string, maxRunes int) string {
	s = ttsBearerRedact.ReplaceAllString(s, "Bearer ***")
	s = ttsAuthHdrRedact.ReplaceAllString(s, "$1=***")
	s = ttsJWTRedact.ReplaceAllString(s, "***")
	s = ttsKeyRedact.ReplaceAllString(s, "sk-***")
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if maxRunes > 0 && len(r) > maxRunes {
		return string(r[:maxRunes]) + "…"
	}
	return s
}

func sanitizeTTSHeaderValue(v string, maxLen int) string {
	if len(v) > maxLen {
		v = v[:maxLen]
	}
	v = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, v)
	return strings.TrimSpace(v)
}

func summarizeTTSUpstreamError(body []byte, status int) string {
	text := string(body)
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") {
		var m map[string]any
		if json.Unmarshal([]byte(trimmed), &m) == nil {
			if msg, ok := m["message"].(string); ok && strings.TrimSpace(msg) != "" {
				text = msg
			} else if e, ok := m["error"].(map[string]any); ok {
				if msg, ok := e["message"].(string); ok && strings.TrimSpace(msg) != "" {
					text = msg
				} else {
					text = trimmed
				}
			} else if es, ok := m["error"].(string); ok && strings.TrimSpace(es) != "" {
				text = es
			}
		}
	}
	redacted := redactTTSSecrets(text, ttsMaxErrorSummaryRun)
	if redacted == "" {
		return "官方朗读接口返回 HTTP " + itoaTTS(status)
	}
	return redacted
}

func itoaTTS(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func newTTSHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = ttsProxyForRequest
	tr.TLSHandshakeTimeout = 15 * time.Second
	tr.ResponseHeaderTimeout = 45 * time.Second
	tr.MaxIdleConns = 32
	tr.MaxIdleConnsPerHost = 8
	// 保持默认 TLS 证书与域名验证，绝不设置 InsecureSkipVerify。
	return &http.Client{
		Transport:     tr,
		Timeout:       55 * time.Second,
		CheckRedirect: ttsCheckRedirect,
	}
}

func ttsCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 || len(via) > 2 {
		return http.ErrUseLastResponse
	}
	orig := via[0].URL
	// 只允许同 scheme + 同 host 重定向，跨域重定向一律不跟随（不泄露 Authorization）。
	if !strings.EqualFold(req.URL.Scheme, orig.Scheme) || !strings.EqualFold(req.URL.Host, orig.Host) {
		return http.ErrUseLastResponse
	}
	return nil
}

func isLoopbackHostname(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func noProxyMatch(host string) bool {
	raw := os.Getenv("NO_PROXY")
	if raw == "" {
		raw = os.Getenv("no_proxy")
	}
	if raw == "" {
		return false
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, item := range strings.Split(raw, ",") {
		item = strings.ToLower(strings.TrimSpace(item))
		if item == "" {
			continue
		}
		if item == "*" {
			return true
		}
		if h, _, err := net.SplitHostPort(item); err == nil {
			item = h
		}
		item = strings.TrimPrefix(item, ".")
		if item != "" && (host == item || strings.HasSuffix(host, "."+item)) {
			return true
		}
	}
	return false
}

func envProxyForScheme(scheme string) string {
	var names []string
	if strings.EqualFold(scheme, "https") {
		names = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"}
	} else {
		names = []string{"HTTP_PROXY", "http_proxy"}
	}
	for _, n := range names {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

func ttsProxyForRequest(req *http.Request) (*url.URL, error) {
	host := req.URL.Hostname()
	if isLoopbackHostname(host) || noProxyMatch(host) {
		return nil, nil
	}
	if raw := envProxyForScheme(req.URL.Scheme); raw != "" {
		return parseSingleProxyURL(raw)
	}
	return ttsSystemProxyFunc(req.URL.Scheme)
}

func parseSingleProxyURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		// 不把代理原文拼进错误，避免泄露 URL 中的 user:pass。
		return nil, errors.New("代理服务器地址格式无效")
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https":
		u.Scheme = scheme
	case "socks5", "socks":
		u.Scheme = "socks5"
	default:
		return nil, errors.New("不支持的代理协议")
	}
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u, nil
}

// parseWindowsProxyServer 解析 Windows 注册表 ProxyServer 字符串，支持
// "host:port"、"http://..."、"https://..." 以及 "https=...;http=..." 复合格式。
func parseWindowsProxyServer(raw, targetScheme string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if strings.Contains(raw, ";") || strings.Contains(raw, "=") {
		entries := map[string]string{}
		for _, part := range strings.Split(raw, ";") {
			k, v, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			k = strings.ToLower(strings.TrimSpace(k))
			v = strings.TrimSpace(v)
			if k != "" && v != "" {
				entries[k] = v
			}
		}
		pick := ""
		if strings.EqualFold(targetScheme, "https") {
			pick = firstNonEmptyTTS(entries["https"], entries["http"])
		} else {
			pick = firstNonEmptyTTS(entries["http"], entries["https"])
		}
		return parseSingleProxyURL(pick)
	}
	return parseSingleProxyURL(raw)
}

func firstNonEmptyTTS(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
