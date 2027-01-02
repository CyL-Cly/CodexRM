package remoteclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	ttsHTTPMaxBodyBytes     = 64 << 10
	ttsMaxTextUnits         = 4096
	ttsMaxMessageParts      = 256
	ttsMaxLegacyIDLen       = 256
	ttsMaxAudioBytes        = 8 * 1024 * 1024
	ttsSynthesizeRPCTimeout = 70 * time.Second
	ttsStatusRPCTimeout     = 15 * time.Second
	ttsNoAuthMessage        = "当前配对电脑未登录 ChatGPT 官方账号，无法调用官方朗读接口"
)

var (
	ttsBearerRedact  = regexp.MustCompile(`(?i)\bBearer\s+[^\s,"'}]+`)
	ttsJWTRedact     = regexp.MustCompile(`\beyJ[A-Za-z0-9_.-]{8,}`)
	ttsKeyRedact     = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{3,}`)
	ttsAuthHdrRedact = regexp.MustCompile(`(?i)\b(authorization|cookie|x-api-key|api[_-]?key)\s*[:=]\s*[^\s,;]+`)
	ttsCodeSafe      = regexp.MustCompile(`^[A-Z0-9_]{2,64}$`)
)

type ttsSynthesizeHTTPBody struct {
	Mode           string   `json:"mode"`
	Format         string   `json:"format"`
	Text           string   `json:"text"`
	MessageParts   []string `json:"messageParts"`
	ConversationID string   `json:"conversationId"`
	MessageID      string   `json:"messageId"`
	Model          string   `json:"model"`
	DeviceID       string   `json:"deviceId"`
}

func writeTTSJSONError(w http.ResponseWriter, status int, code, msg string) {
	if msg == "" {
		msg = "官方朗读请求失败"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      false,
		"code":    code,
		"error":   msg,
		"message": msg,
	})
}

func redactTTSErrorText(s string, maxRunes int) string {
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

func ttsUTF16UnitsRemote(s string) int {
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

func validRemoteTTSLegacyID(id string) bool {
	if id == "" || len(id) > ttsMaxLegacyIDLen || !utf8.ValidString(id) {
		return false
	}
	if strings.Contains(id, "..") || strings.ContainsAny(id, `/\?#`) {
		return false
	}
	return strings.IndexFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

func validateRemoteTTSBody(body *ttsSynthesizeHTTPBody) (map[string]any, string) {
	switch body.Mode {
	case "read-aloud", "legacy":
	default:
		return nil, "mode 必须是 read-aloud 或 legacy"
	}
	switch body.Format {
	case "", "aac", "mp3", "opus", "webm":
	default:
		return nil, "format 不在支持的白名单内"
	}
	switch body.Model {
	case "", "latest", "legacy":
	default:
		return nil, "model 不在支持的白名单内"
	}
	if !utf8.ValidString(body.Text) || ttsUTF16UnitsRemote(body.Text) > ttsMaxTextUnits {
		return nil, "text 超过 4096 字符上限或编码无效"
	}
	if len(body.MessageParts) > ttsMaxMessageParts {
		return nil, "messageParts 条数过多"
	}
	totalUnits := 0
	for _, part := range body.MessageParts {
		if !utf8.ValidString(part) || strings.TrimSpace(part) == "" {
			return nil, "messageParts 每项必须为非空字符串"
		}
		totalUnits += ttsUTF16UnitsRemote(part)
		if totalUnits > ttsMaxTextUnits {
			return nil, "messageParts 总长度超过 4096 字符上限"
		}
	}
	params := map[string]any{"mode": body.Mode}
	if body.Format != "" {
		params["format"] = body.Format
	}
	if body.Model != "" {
		params["model"] = body.Model
	}
	if body.Mode == "read-aloud" {
		if body.ConversationID != "" || body.MessageID != "" {
			return nil, "conversationId / messageId 仅支持 legacy 模式"
		}
		if strings.TrimSpace(body.Text) == "" && len(body.MessageParts) == 0 {
			return nil, "朗读内容不能为空：请提供 text 或 messageParts"
		}
		if body.Text != "" {
			params["text"] = body.Text
		}
		if len(body.MessageParts) > 0 {
			params["messageParts"] = body.MessageParts
		}
	} else {
		if body.Text != "" || len(body.MessageParts) > 0 {
			return nil, "legacy 模式不支持 text / messageParts"
		}
		if !validRemoteTTSLegacyID(body.ConversationID) || !validRemoteTTSLegacyID(body.MessageID) {
			return nil, "legacy 模式需要合法的 conversationId 与 messageId"
		}
		params["conversationId"] = body.ConversationID
		params["messageId"] = body.MessageID
	}
	return params, ""
}

func (s *Server) ttsDeviceIDFromRequest(r *http.Request, bodyDeviceID string) string {
	if q := strings.TrimSpace(r.URL.Query().Get("deviceId")); q != "" {
		return q
	}
	if d := strings.TrimSpace(bodyDeviceID); d != "" {
		return d
	}
	return s.activeDeviceID()
}

func validDeviceIDParam(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	return strings.IndexFunc(id, unicode.IsControl) < 0
}

// handleTTSStatus 只输出 { ok, available, mode, reason, message } 白名单字段，绝不泄露 token/accountId。
func (s *Server) handleTTSStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	writeStatus := func(ok, available bool, mode, reason, message string) {
		if mode != "chatgpt" && mode != "none" {
			mode = "none"
		}
		reason = strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
				return r
			}
			return -1
		}, reason)
		if len(reason) > 64 {
			reason = reason[:64]
		}
		message = redactTTSErrorText(message, 200)
		out := map[string]any{
			"ok":        ok,
			"available": available,
			"mode":      mode,
			"reason":    reason,
			"message":   message,
		}
		writeJSON(w, http.StatusOK, out)
	}

	deviceID := s.ttsDeviceIDFromRequest(r, "")
	if deviceID == "" || !validDeviceIDParam(deviceID) {
		writeStatus(true, false, "none", "no_device", "尚未配对或选择远程电脑")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), ttsStatusRPCTimeout)
	defer cancel()
	var raw json.RawMessage
	var err error
	if s.ttsCallRPC != nil {
		raw, err = s.ttsCallRPC(ctx, deviceID, "codexrm/tts/status", map[string]any{}, ttsStatusRPCTimeout)
	} else {
		var dev *deviceSession
		dev, err = s.ensureSession(deviceID)
		if err == nil {
			raw, err = dev.callRPC(ctx, "codexrm/tts/status", map[string]any{}, rpcOptions{timeout: ttsStatusRPCTimeout})
		}
	}
	if err != nil || r.Context().Err() != nil {
		writeStatus(true, false, "none", "status_unavailable", "暂时无法读取配对电脑的官方朗读登录状态")
		return
	}
	var st struct {
		Available bool   `json:"available"`
		Mode      string `json:"mode"`
		Reason    string `json:"reason"`
		Message   string `json:"message"`
	}
	if json.Unmarshal(raw, &st) != nil {
		writeStatus(true, false, "none", "status_unavailable", "配对电脑返回了无法识别的朗读状态")
		return
	}
	if st.Available && st.Mode == "chatgpt" {
		writeStatus(true, true, "chatgpt", st.Reason, st.Message)
		return
	}
	if st.Reason == "" {
		st.Reason = "no_chatgpt_auth"
	}
	if st.Message == "" && st.Reason == "no_chatgpt_auth" {
		st.Message = ttsNoAuthMessage
	}
	writeStatus(true, false, "none", st.Reason, st.Message)
}

func (s *Server) handleTTSSynthesize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Body == nil {
		writeTTSJSONError(w, http.StatusBadRequest, "TTS_INVALID_REQUEST", "缺少请求体")
		return
	}
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, ttsHTTPMaxBodyBytes))
	dec.DisallowUnknownFields()
	var body ttsSynthesizeHTTPBody
	if err := dec.Decode(&body); err != nil {
		writeTTSJSONError(w, http.StatusBadRequest, "TTS_INVALID_REQUEST", "朗读请求 JSON 无效、包含非白名单字段或超过 64 KiB 限制")
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeTTSJSONError(w, http.StatusBadRequest, "TTS_INVALID_REQUEST", "朗读请求包含多余 JSON 内容")
		return
	}

	params, verr := validateRemoteTTSBody(&body)
	if verr != "" {
		writeTTSJSONError(w, http.StatusBadRequest, "TTS_INVALID_PARAMS", verr)
		return
	}

	deviceID := s.ttsDeviceIDFromRequest(r, body.DeviceID)
	if deviceID == "" {
		writeTTSJSONError(w, http.StatusConflict, "TTS_NO_DEVICE", "尚未配对或选择远程电脑，无法调用官方朗读接口")
		return
	}
	if !validDeviceIDParam(deviceID) {
		writeTTSJSONError(w, http.StatusBadRequest, "TTS_INVALID_DEVICE", "deviceId 参数无效")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), ttsSynthesizeRPCTimeout)
	defer cancel()
	var raw json.RawMessage
	var err error
	if s.ttsCallRPC != nil {
		raw, err = s.ttsCallRPC(ctx, deviceID, "codexrm/tts/synthesize", params, ttsSynthesizeRPCTimeout)
	} else {
		var dev *deviceSession
		dev, err = s.ensureSession(deviceID)
		if err == nil {
			raw, err = dev.callRPC(ctx, "codexrm/tts/synthesize", params, rpcOptions{timeout: ttsSynthesizeRPCTimeout})
		}
	}
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if isRemoteTTSNoAuthErr(err) {
			writeTTSJSONError(w, http.StatusConflict, "TTS_NO_CHATGPT_AUTH", ttsNoAuthMessage)
			return
		}
		if errors.Is(err, errOffline) {
			writeTTSJSONError(w, http.StatusServiceUnavailable, "TTS_DEVICE_OFFLINE", "远程电脑当前离线，无法调用官方朗读接口")
			return
		}
		writeTTSJSONError(w, http.StatusBadGateway, "TTS_RPC_ERROR", redactTTSErrorText(err.Error(), 240))
		return
	}

	var res struct {
		OK           bool   `json:"ok"`
		Status       int    `json:"status"`
		ContentType  string `json:"contentType"`
		Model        string `json:"model"`
		AudioBase64  string `json:"audioBase64"`
		ErrorMessage string `json:"errorMessage"`
		Code         string `json:"code"`
	}
	if json.Unmarshal(raw, &res) != nil {
		writeTTSJSONError(w, http.StatusBadGateway, "TTS_BAD_RESPONSE", "配对电脑返回了无效的朗读响应")
		return
	}

	if !res.OK || res.Status < 200 || res.Status >= 300 {
		upstreamStatus := res.Status
		status := upstreamStatus
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		code := ""
		if ttsCodeSafe.MatchString(res.Code) {
			code = res.Code
		}
		if code == "" {
			code = remoteTTSUpstreamCode(upstreamStatus)
		}
		msg := redactTTSErrorText(res.ErrorMessage, 300)
		if msg == "" {
			msg = "官方朗读接口返回错误 (HTTP " + strconv.Itoa(upstreamStatus) + ")"
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":           false,
			"status":       upstreamStatus,
			"code":         code,
			"error":        msg,
			"message":      msg,
			"errorMessage": msg,
		})
		return
	}

	ct := whitelistRemoteTTSAudioType(res.ContentType)
	if ct == "" {
		writeTTSJSONError(w, http.StatusBadGateway, "TTS_INVALID_CONTENT_TYPE", "远端返回了非音频内容类型，已拒绝播放")
		return
	}
	audio, decErr := base64.StdEncoding.DecodeString(res.AudioBase64)
	if decErr != nil || len(audio) == 0 || len(audio) > ttsMaxAudioBytes {
		writeTTSJSONError(w, http.StatusBadGateway, "TTS_INVALID_AUDIO", "音频数据无效或超过 8 MiB 上限")
		return
	}

	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
	if res.Model == "latest" || res.Model == "legacy" {
		w.Header().Set("OAI-Read-Aloud-Model", res.Model)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(audio)
}

func isRemoteTTSNoAuthErr(err error) bool {
	if err == nil {
		return false
	}
	var re *rpcError
	if errors.As(err, &re) {
		if re.Code == -32010 {
			return true
		}
		if strings.Contains(re.Message, "TTS_NO_CHATGPT_AUTH") || strings.Contains(string(re.Data), "TTS_NO_CHATGPT_AUTH") {
			return true
		}
	}
	return strings.Contains(err.Error(), "TTS_NO_CHATGPT_AUTH")
}

func remoteTTSUpstreamCode(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "TTS_UPSTREAM_401"
	case http.StatusForbidden:
		return "TTS_UPSTREAM_403"
	case http.StatusNotFound:
		return "TTS_ROUTE_UNSUPPORTED"
	case http.StatusUnprocessableEntity:
		return "TTS_INVALID_FORMAT_OR_INPUT"
	case http.StatusTooManyRequests:
		return "TTS_QUOTA"
	case http.StatusRequestEntityTooLarge:
		return "TTS_AUDIO_TOO_LARGE"
	default:
		if status >= 500 {
			return "TTS_UPSTREAM_5XX"
		}
		return "TTS_UPSTREAM_ERROR"
	}
}

func whitelistRemoteTTSAudioType(raw string) string {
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
