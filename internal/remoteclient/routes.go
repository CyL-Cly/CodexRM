package remoteclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/google/uuid"
	qrcode "github.com/skip2/go-qrcode"
)

type visTicket struct {
	html      string
	expiresAt int64
}

func (s *Server) routes() http.Handler {
	staticH := s.staticHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/client/") && r.URL.Path != "/api/client" {
			staticH.ServeHTTP(w, r)
			return
		}
		s.dispatchAPI(w, r)
	})
}

func decodeBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("缺少请求体")
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return errors.New("JSON 请求格式无效: " + err.Error())
	}
	return nil
}

func writeRawResult(w http.ResponseWriter, result json.RawMessage, extra map[string]any) {
	if len(result) == 0 {
		result = json.RawMessage("{}")
	}
	m := map[string]any{"result": json.RawMessage(result), "ok": true}
	for k, v := range extra {
		m[k] = v
	}
	writeJSON(w, http.StatusOK, m)
}

func methodAllowed(method string, allowed ...string) bool {
	for _, candidate := range allowed {
		if method == candidate {
			return true
		}
	}
	return false
}
func writeMethodNotAllowed(w http.ResponseWriter, allowed ...string) {
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
}
func routeMethods(path string) []string {
	switch path {
	case "/api/client/auth", "/api/client/auth/logout", "/api/client/pair/preview", "/api/client/pair", "/api/client/qr",
		"/api/client/transfers/send", "/api/client/transfers/sync", "/api/client/stage-file", "/api/client/update/check",
		"/api/client/update/download", "/api/client/update/apply", "/api/client/revocations/run", "/api/client/offline/flush", "/api/client/projects/create-paths":
		return []string{http.MethodPost}
	case "/api/client/bootstrap", "/api/client/health", "/api/client/transfers", "/api/client/prompt-presets", "/api/client/update",
		"/api/client/receipts", "/api/client/revocations/status", "/api/client/wallpaper/file", "/api/client/visualization/frame":
		return []string{http.MethodGet, http.MethodHead}
	case "/api/client/ws":
		return []string{http.MethodGet}
	case "/api/client/preferences", "/api/client/persisted-atoms":
		return []string{http.MethodGet, http.MethodPut, http.MethodPost}
	case "/api/client/drafts":
		return []string{http.MethodGet, http.MethodPut, http.MethodPost, http.MethodDelete}
	case "/api/client/devices", "/api/client/offline":
		return []string{http.MethodGet, http.MethodPost}
	case "/api/client/wallpaper":
		return []string{http.MethodDelete, http.MethodPost, http.MethodPut}
	case "/api/client/tts/synthesize":
		return []string{http.MethodPost}
	case "/api/client/tts/status":
		return []string{http.MethodGet}
	}
	if strings.HasPrefix(path, "/api/client/offline/") {
		return []string{http.MethodDelete}
	}
	if strings.HasPrefix(path, "/api/client/receipts/") {
		return []string{http.MethodPost}
	}
	if rest, ok := strings.CutPrefix(path, "/api/client/transfers/"); ok {
		parts := splitPathParts(rest)
		if len(parts) == 2 && parts[1] == "file" {
			return []string{http.MethodGet, http.MethodHead}
		}
		return []string{http.MethodPost}
	}
	if rest, ok := strings.CutPrefix(path, "/api/client/devices/"); ok {
		parts := splitPathParts(rest)
		if len(parts) == 1 {
			return []string{http.MethodGet, http.MethodPatch, http.MethodPut, http.MethodDelete}
		}
		if len(parts) > 1 {
			switch strings.Join(parts[1:], "/") {
			case "overview", "models", "fs", "files/roots", "files/list", "files/stat", "cache/threads", "cache/thread", "workspaces":
				return []string{http.MethodGet, http.MethodPost}
			}
		}
		return []string{http.MethodPost}
	}
	return nil
}

func (s *Server) dispatchAPI(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	method := r.Method

	switch p {
	case "/api/client/auth":
		if method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		var body struct {
			Token string `json:"token"`
		}
		if decodeBody(r, &body) != nil || body.Token != s.token {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "令牌无效"})
			return
		}
		setSessionCookie(w, s.token, 0)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	case "/api/client/auth/logout":
		setSessionCookie(w, "", -1)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	case "/api/client/health":
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "versionName": s.opts.VersionName, "versionCode": s.opts.VersionCode,
			"devices": len(s.store.listDevices()), "uptimeMs": nowMS(),
		})
		return
	case "/api/client/ws":
		s.hub.serveWS(s.guard).ServeHTTP(w, r)
		return
	case "/api/client/bootstrap":
		devID := s.activeDeviceID()
		if q := r.URL.Query().Get("deviceId"); q != "" {
			devID = q
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true,
			"app": map[string]any{
				"name": "CodexRM 远程客户端", "versionName": s.opts.VersionName, "versionCode": s.opts.VersionCode,
				"platform": runtime.GOOS, "mode": "remote-client", "webDir": s.webDir,
			},
			"prefs":          s.store.preferences(),
			"devices":        s.deviceSummaries(),
			"activeDeviceId": s.activeDeviceID(),
			"selectedDevice": devID,
			"receipts":       s.store.listReceipts("", 400),
			"offline":        s.store.listOffline(""),
			"transfers":      s.transfers.list(),
			"inbox":          s.transfers.inboxSnapshot(),
			"promptPresets":  promptPresets(),
			"update":         s.upd.status(),
			"webDirFound":    fileExists(filepath.Join(s.webDir, "index.html")),
		})
		return
	case "/api/client/preferences":
		switch method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, s.store.preferences())
		case http.MethodPut, http.MethodPost:
			var raw map[string]any
			if err := decodeBody(r, &raw); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			p := mergePrefs(s.store.preferences(), raw)
			p = s.store.putPreferences(p)
			s.hub.broadcast("prefs", p)
			writeJSON(w, http.StatusOK, p)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
		return
	case "/api/client/persisted-atoms":
		s.handlePersistedAtoms(w, r)
		return
	case "/api/client/wallpaper":
		s.handleWallpaper(w, r)
		return
	case "/api/client/wallpaper/file":
		s.handleWallpaperFile(w, r)
		return
	case "/api/client/pair/preview":
		var body struct {
			Input  string `json:"input"`
			Server string `json:"server"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		data, err := ParsePairingInput(body.Input, body.Server)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "valid": false, "error": err.Error()})
			return
		}
		masked := maskPairingCode(data.Code)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "valid": true, "kind": data.Kind, "server": data.Server,
			"maskedCode": masked, "requiresCleartextWarning": data.RequiresCleartext,
			"cleartextMessage": "当前使用 http:// 明文连接中继服务器。配对后安全密钥握手仍受 Noise 加密保护，但建议生产环境使用 https:// 或 wss:// 地址。",
		})
		return
	case "/api/client/pair":
		var body struct {
			Input          string `json:"input"`
			Server         string `json:"server"`
			Alias          string `json:"alias"`
			AllowCleartext bool   `json:"allowCleartext"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		// Validate preview first to surface cleartext warning gate before network call.
		pd, perr := ParsePairingInput(body.Input, body.Server)
		if perr != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": perr.Error()})
			return
		}
		if pd.RequiresCleartext && !body.AllowCleartext {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "cleartextBlocked": true, "requiresCleartextWarning": true,
				"server": pd.Server, "error": "配对地址使用明文 http://，请确认风险或改用 https:// 地址。",
			})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		dev, st, err := s.PairDevice(ctx, body.Input, body.Server, body.Alias)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "device": dev, "status": st, "activeDeviceId": dev.ID,
			"devices": s.deviceSummaries(),
		})
		return
	case "/api/client/devices":
		switch method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{"devices": s.deviceSummaries(), "activeDeviceId": s.activeDeviceID()})
		case http.MethodPost:
			var body struct {
				Input          string `json:"input"`
				Server         string `json:"server"`
				Alias          string `json:"alias"`
				AllowCleartext bool   `json:"allowCleartext"`
			}
			if err := decodeBody(r, &body); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			if body.Input != "" {
				pd, perr := ParsePairingInput(body.Input, body.Server)
				if perr != nil {
					writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": perr.Error()})
					return
				}
				if pd.RequiresCleartext && !body.AllowCleartext {
					writeJSON(w, http.StatusOK, map[string]any{"ok": false, "cleartextBlocked": true, "requiresCleartextWarning": true, "error": "配对地址使用明文 http://"})
					return
				}
				ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
				defer cancel()
				dev, st, err := s.PairDevice(ctx, body.Input, body.Server, body.Alias)
				if err != nil {
					writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "device": dev, "status": st, "activeDeviceId": dev.ID, "devices": s.deviceSummaries()})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少配对码 input"})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
		return
	case "/api/client/drafts":
		s.handleDrafts(w, r)
		return
	case "/api/client/receipts":
		devID := r.URL.Query().Get("deviceId")
		writeJSON(w, http.StatusOK, map[string]any{"receipts": s.store.listReceipts(devID, 400)})
		return
	case "/api/client/offline":
		switch method {
		case http.MethodGet:
			list := s.store.listOffline(r.URL.Query().Get("deviceId"))
			writeJSON(w, http.StatusOK, map[string]any{"items": list, "offline": list})
		case http.MethodPost:
			var m OfflineMessage
			if err := decodeBody(r, &m); err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			if m.DeviceID == "" {
				m.DeviceID = s.activeDeviceID()
			}
			if m.DeliveryID == "" {
				m.DeliveryID = uuid.NewString()
			}
			if m.ClientMsgID == "" {
				m.ClientMsgID = uuid.NewString()
			}
			m.Status = "queued"
			receipt := DeliveryReceipt{DeliveryID: m.DeliveryID, ClientMsgID: m.ClientMsgID, DeviceID: m.DeviceID, ThreadID: m.ThreadID, Workspace: m.Workspace, Kind: "offline-flush", Status: "pending", Preview: previewText(m.Text, m.Attachments), CreatedAt: nowMS()}
			reserved, deduped, err := s.store.reserveReceipt(receipt)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			if deduped {
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deduped": true, "receipt": reserved})
				return
			}
			created, err := s.store.addOffline(m)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			reserved.Status, reserved.RemoteStatus, reserved.OfflineID = "queued", "queued", created.ID
			reserved, err = s.store.upsertReceiptDurable(reserved)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			s.hub.broadcast("offline", s.store.listOffline(m.DeviceID))
			s.hub.broadcast("delivery", reserved)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": created, "receipt": reserved})
		default:
			writeMethodNotAllowed(w, http.MethodGet, http.MethodPost)
		}
		return
	case "/api/client/offline/flush":
		var body struct {
			DeviceID string `json:"deviceId"`
		}
		_ = decodeBody(r, &body)
		if body.DeviceID == "" {
			body.DeviceID = s.activeDeviceID()
		}
		dev, ok := s.getSession(body.DeviceID)
		if !ok {
			if _, err := s.ensureSession(body.DeviceID); err != nil {
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			dev, _ = s.getSession(body.DeviceID)
		}
		go dev.flushOfflineQueue()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "offline": s.store.listOffline(body.DeviceID)})
		return
	case "/api/client/prompt-presets":
		writeJSON(w, http.StatusOK, map[string]any{"presets": promptPresets()})
		return
	case "/api/client/qr":
		var body struct {
			Text string `json:"text"`
		}
		if err := decodeBody(r, &body); err != nil || strings.TrimSpace(body.Text) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "二维码内容不能为空"})
			return
		}
		png, err := qrcode.Encode(body.Text, qrcode.Medium, 320)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "dataUrl": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
		})
		return
	case "/api/client/transfers":
		writeJSON(w, http.StatusOK, map[string]any{"items": s.transfers.list(), "inbox": s.transfers.inboxSnapshot()})
		return
	case "/api/client/transfers/send":
		s.handleTransferSend(w, r)
		return
	case "/api/client/transfers/sync":
		var body struct {
			DeviceID string `json:"deviceId"`
			Manual   *bool  `json:"manual"`
		}
		_ = decodeBody(r, &body)
		if body.DeviceID == "" {
			body.DeviceID = s.activeDeviceID()
		}
		manual := true
		if body.Manual != nil {
			manual = *body.Manual
		}
		dev, err := s.ensureSession(body.DeviceID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		err = s.transfers.syncInbox(ctx, dev, manual)
		out := map[string]any{"ok": err == nil, "inbox": s.transfers.inboxSnapshot(), "items": s.transfers.list()}
		if err != nil {
			out["error"] = err.Error()
		}
		writeJSON(w, http.StatusOK, out)
		return
	case "/api/client/stage-file":
		s.handleStageFile(w, r)
		return
	case "/api/client/update":
		writeJSON(w, http.StatusOK, s.upd.status())
		return
	case "/api/client/update/check":
		ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
		defer cancel()
		st, err := s.upd.check(ctx)
		out := map[string]any{"ok": err == nil, "status": st}
		if err != nil {
			out["error"] = err.Error()
		}
		writeJSON(w, http.StatusOK, out)
		return
	case "/api/client/update/download":
		st := s.upd.status()
		if !st.Configured {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "status": st, "error": "未配置更新源"})
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(s.ctx, 30*time.Minute)
			defer cancel()
			_, _ = s.upd.download(ctx)
		}()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true, "status": st})
		return
	case "/api/client/update/apply":
		res, err := s.upd.apply()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		res["status"] = s.upd.status()
		writeJSON(w, http.StatusOK, res)
		return
	case "/api/client/revocations/status":
		list, err := s.readRevocations()
		if err != nil {
			s.revMu.Lock()
			s.revocationFailed = true
			s.revMu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "failed": true, "error": "读取撤销队列失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"failed": s.consumeRevocationFailure(), "pending": len(list),
		})
		return
	case "/api/client/revocations/run":
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		s.processRevocations(ctx)
		list, err := s.readRevocations()
		if err != nil {
			s.revMu.Lock()
			s.revocationFailed = true
			s.revMu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "failed": true, "error": "读取撤销队列失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pending": len(list), "failed": s.consumeRevocationFailure()})
		return
	case "/api/client/projects/create-paths":
		var body struct {
			DeviceID      string `json:"deviceId"`
			Path          string `json:"path"`
			DirectoryName string `json:"directoryName"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if body.DeviceID == "" {
			body.DeviceID = s.activeDeviceID()
		}
		dev, err := s.ensureSession(body.DeviceID)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		params := map[string]any{}
		if strings.TrimSpace(body.Path) != "" {
			params["path"] = body.Path
		}
		if body.DirectoryName != "" {
			params["directoryName"] = body.DirectoryName
		}
		raw, err := dev.callRPC(ctx, "codexrm/projects/create-paths", params, rpcOptions{timeout: 20 * time.Second})
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		writeRawResult(w, raw, nil)
		return
	case "/api/client/visualization/frame":
		s.handleVisualizationFrame(w, r)
		return
	case "/api/client/tts/synthesize":
		s.handleTTSSynthesize(w, r)
		return
	case "/api/client/tts/status":
		s.handleTTSStatus(w, r)
		return
	}

	// Parameterized paths.
	if rest, ok := strings.CutPrefix(p, "/api/client/devices/"); ok {
		parts := splitPathParts(rest)
		if len(parts) >= 1 && parts[0] != "" {
			deviceID := parts[0]
			if len(parts) == 1 {
				s.handleDeviceCRUD(w, r, deviceID)
				return
			}
			if len(parts) >= 2 {
				if len(parts) == 3 && parts[1] == "receipts" {
					// /devices/{id}/receipts/{deliveryId}/... handled below
				}
				s.handleDeviceAction(w, r, deviceID, parts[1:], parts[1])
				return
			}
		}
	}
	if rest, ok := strings.CutPrefix(p, "/api/client/transfers/"); ok {
		parts := splitPathParts(rest)
		if len(parts) >= 2 {
			s.handleTransferItemAction(w, r, parts[0], parts[1])
			return
		}
	}
	if rest, ok := strings.CutPrefix(p, "/api/client/offline/"); ok {
		id := strings.TrimSpace(strings.TrimSuffix(rest, "/cancel"))
		if id != "" {
			om, err := s.cancelOffline(id)
			if err != nil {
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": om})
			return
		}
	}
	if rest, ok := strings.CutPrefix(p, "/api/client/receipts/"); ok {
		id, err := url.PathUnescape(strings.TrimSuffix(strings.TrimSuffix(rest, "/refresh"), "/"))
		if err == nil && id != "" {
			var body struct {
				ThreadID string `json:"threadId"`
			}
			_ = decodeBody(r, &body)
			rec, found := s.store.getReceiptByDelivery(id)
			if !found {
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "回执记录不存在"})
				return
			}
			dev, err := s.ensureSession(rec.DeviceID)
			if err != nil {
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error(), "receipt": rec})
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			updated := s.reconcileDelivery(ctx, dev, rec.DeliveryID, body.ThreadID)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "receipt": updated})
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"error": "接口不存在"})
}

func splitPathParts(s string) []string {
	raw := strings.Split(strings.Trim(s, "/"), "/")
	out := make([]string, 0, len(raw))
	for _, part := range raw {
		if part == "" {
			continue
		}
		if u, err := url.PathUnescape(part); err == nil {
			part = u
		}
		out = append(out, part)
	}
	return out
}

func mergePrefs(cur Preferences, raw map[string]any) Preferences {
	b, _ := json.Marshal(cur)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for k, v := range raw {
		if _, ok := m[k]; ok {
			m[k] = v
		}
	}
	nb, _ := json.Marshal(m)
	var out Preferences
	_ = json.Unmarshal(nb, &out)
	if out.FontScale < 0.6 || out.FontScale > 2.2 {
		out.FontScale = 1
	}
	if out.WallpaperOpacity < 0 {
		out.WallpaperOpacity = 0
	}
	if out.WallpaperOpacity > 1 {
		out.WallpaperOpacity = 1
	}
	if out.SoundVolume < 0 {
		out.SoundVolume = 0
	}
	if out.SoundVolume > 1 {
		out.SoundVolume = 1
	}
	switch out.Theme {
	case "dark", "light", "system":
	default:
		out.Theme = "system"
	}
	return out
}

func maskPairingCode(code string) string {
	r := []rune(code)
	if len(r) <= 12 {
		return strings.Repeat("•", len(r))
	}
	return string(r[:5]) + "…" + string(r[len(r)-5:])
}

func (s *Server) handlePersistedAtoms(w http.ResponseWriter, r *http.Request) {
	pathFile := filepath.Join(s.stateDir, "persisted-atoms.json")
	load := func() map[string]any {
		m := map[string]any{}
		_ = readJSONFile(pathFile, &m)
		if m == nil {
			m = map[string]any{}
		}
		return m
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"state": load()})
	case http.MethodPut, http.MethodPost:
		var body map[string]any
		if err := decodeBody(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		cur := load()
		if rawState, ok := body["state"].(map[string]any); ok {
			if body["__replace"] == true {
				cur = map[string]any{}
			}
			for k, v := range rawState {
				if v == nil {
					delete(cur, k)
				} else {
					cur[k] = v
				}
			}
		} else {
			for k, v := range body {
				if strings.HasPrefix(k, "__") {
					continue
				}
				if v == nil {
					delete(cur, k)
				} else {
					cur[k] = v
				}
			}
		}
		if err := writeJSONAtomic(pathFile, cur); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": cur})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

func (s *Server) handleWallpaper(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodDelete:
		matches, _ := filepath.Glob(filepath.Join(s.dataDir, "wallpaper.*"))
		for _, m := range matches {
			_ = os.Remove(m)
		}
		p := s.store.preferences()
		p.WallpaperURL = ""
		p = s.store.putPreferences(p)
		s.hub.broadcast("prefs", p)
		writeJSON(w, http.StatusOK, p)
		return
	case http.MethodPost, http.MethodPut:
		r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
		defer r.Body.Close()
		var src io.Reader = r.Body
		var ext string
		ct := r.Header.Get("Content-Type")
		if strings.HasPrefix(ct, "multipart/form-data") {
			if err := r.ParseMultipartForm(24 << 20); err == nil {
				for _, fhs := range r.MultipartForm.File {
					if len(fhs) > 0 {
						f, err := fhs[0].Open()
						if err == nil {
							defer f.Close()
							src = f
						}
						break
					}
				}
			}
		}
		head := make([]byte, 512)
		n, _ := io.ReadFull(src, head)
		mimeType := http.DetectContentType(head[:n])
		switch mimeType {
		case "image/png":
			ext = ".png"
		case "image/jpeg":
			ext = ".jpg"
		case "image/webp":
			ext = ".webp"
		case "image/gif":
			ext = ".gif"
		default:
			_ = head
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "壁纸格式仅支持 PNG/JPEG/WebP/GIF 图片"})
			return
		}
		matches, _ := filepath.Glob(filepath.Join(s.dataDir, "wallpaper.*"))
		for _, m := range matches {
			_ = os.Remove(m)
		}
		pathOut := filepath.Join(s.dataDir, "wallpaper"+ext)
		f, err := os.OpenFile(pathOut, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if _, err := f.Write(head[:n]); err == nil {
			_, err = io.Copy(f, src)
		}
		_ = f.Close()
		if err != nil {
			_ = os.Remove(pathOut)
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "壁纸保存失败"})
			return
		}
		p := s.store.preferences()
		p.WallpaperURL = "/api/client/wallpaper/file?v=" + strconv.FormatInt(nowMS(), 10)
		p = s.store.putPreferences(p)
		s.hub.broadcast("prefs", p)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "prefs": p})
		return
	}
	writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
}

func (s *Server) handleWallpaperFile(w http.ResponseWriter, r *http.Request) {
	matches, _ := filepath.Glob(filepath.Join(s.dataDir, "wallpaper.*"))
	for _, m := range matches {
		if fileExists(m) {
			ext := strings.ToLower(filepath.Ext(m))
			w.Header().Set("Content-Type", mimeForStatic(ext))
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFile(w, r, m)
			return
		}
	}
	http.NotFound(w, r)
}

func (s *Server) handleDrafts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"drafts": s.store.listDrafts(r.URL.Query().Get("deviceId"))})
	case http.MethodPut, http.MethodPost:
		var d Draft
		if err := decodeBody(r, &d); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if d.DeviceID == "" {
			d.DeviceID = s.activeDeviceID()
		}
		saved := s.store.putDraft(d)
		s.hub.broadcast("draft", saved)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "draft": saved})
	case http.MethodDelete:
		devID := r.URL.Query().Get("deviceId")
		ws := r.URL.Query().Get("workspace")
		tid := r.URL.Query().Get("threadId")
		s.store.deleteDraft(devID, ws, tid)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

func (s *Server) handleStageFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, StagingMaxSize+(1<<20))
	defer r.Body.Close()
	ct := r.Header.Get("Content-Type")
	var files []DraftFile
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "文件上传解析失败: " + err.Error()})
			return
		}
		if r.MultipartForm != nil {
			for _, fhs := range r.MultipartForm.File {
				for _, fh := range fhs {
					info, err := stageFromHeader(s, fh)
					if err != nil {
						writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
						return
					}
					files = append(files, info)
				}
			}
		}
	} else {
		name, _ := url.QueryUnescape(r.Header.Get("X-File-Name"))
		if name == "" {
			name = r.URL.Query().Get("name")
		}
		if name == "" {
			name = "file.bin"
		}
		info, err := s.transfers.stageLocalFile(name, r.Body)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		files = append(files, info)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "files": files})
}

func stageFromHeader(s *Server, fh *multipart.FileHeader) (DraftFile, error) {
	f, err := fh.Open()
	if err != nil {
		return DraftFile{}, err
	}
	defer f.Close()
	return s.transfers.stageLocalFile(fh.Filename, f)
}

func (s *Server) handleTransferSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var body struct {
		DeviceID string      `json:"deviceId"`
		Paths    []string    `json:"paths"`
		Files    []DraftFile `json:"files"`
		BatchID  string      `json:"batchId"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if body.DeviceID == "" {
		body.DeviceID = s.activeDeviceID()
	}
	localPaths := append([]string(nil), body.Paths...)
	for _, f := range body.Files {
		abs, _, err := s.transfers.resolveDraftFile(f)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		localPaths = append(localPaths, abs)
	}
	items, err := s.transfers.sendFilesToComputer(body.DeviceID, localPaths, body.BatchID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": items})
}

func safeRasterPreview(name, mimeType string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png":
		return mimeType == "image/png"
	case ".jpg", ".jpeg":
		return mimeType == "image/jpeg"
	case ".gif":
		return mimeType == "image/gif"
	case ".webp":
		return mimeType == "image/webp"
	}
	return false
}
func setTransferredFileHeaders(w http.ResponseWriter, name, mimeType string) {
	disposition := "attachment"
	if safeRasterPreview(name, mimeType) {
		disposition = "inline"
	} else {
		mimeType = "application/octet-stream"
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": filepath.Base(name)}))
	w.Header().Set("Content-Type", mimeType)
}

func (s *Server) handleTransferItemAction(w http.ResponseWriter, r *http.Request, id, action string) {
	switch action {
	case "cancel":
		it, err := s.transfers.cancel(id)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": it})
	case "save":
		var body struct {
			DestPath string `json:"destPath"`
		}
		_ = decodeBody(r, &body)
		if strings.TrimSpace(body.DestPath) == "" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "请选择保存位置"})
			return
		}
		p, err := s.transfers.saveTransferCopy(id, body.DestPath)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": p})
	case "file":
		it, ok := s.transfers.get(id)
		if !ok || it.LocalPath == "" || !fileExists(it.LocalPath) {
			http.NotFound(w, r)
			return
		}
		setTransferredFileHeaders(w, it.Name, it.MimeType)
		http.ServeFile(w, r, it.LocalPath)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "未知传输操作"})
	}
}

func (s *Server) handleDeviceCRUD(w http.ResponseWriter, r *http.Request, deviceID string) {
	switch r.Method {
	case http.MethodGet:
		d, ok := s.store.getDevice(deviceID)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "设备不存在"})
			return
		}
		var st TransportState
		if sess, ok := s.getSession(deviceID); ok {
			st = sess.currentState()
		} else {
			st = TransportState{DeviceID: deviceID, Transport: TransportOffline, Mode: "auto"}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "device": d, "status": st, "active": s.activeDeviceID() == deviceID})
	case http.MethodPatch, http.MethodPut:
		var body struct {
			Alias          *string `json:"alias"`
			Model          *string `json:"model"`
			Effort         *string `json:"effort"`
			Sandbox        *string `json:"sandbox"`
			ApprovalPolicy *string `json:"approvalPolicy"`
			ProviderID     *string `json:"providerId"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		updated, ok := s.store.updateDevice(deviceID, func(p *PairedDevice) {
			if body.Alias != nil {
				p.Alias = strings.TrimSpace(*body.Alias)
			}
			if body.Model != nil {
				p.Model = *body.Model
			}
			if body.Effort != nil {
				p.Effort = *body.Effort
			}
			if body.Sandbox != nil {
				switch *body.Sandbox {
				case "read-only", "workspace-write", "danger-full-access":
					p.Sandbox = *body.Sandbox
				}
			}
			if body.ApprovalPolicy != nil {
				switch *body.ApprovalPolicy {
				case "untrusted", "on-request", "on-failure", "never":
					p.ApprovalPolicy = *body.ApprovalPolicy
				}
			}
			if body.ProviderID != nil {
				p.ProviderID = *body.ProviderID
			}
		})
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "设备不存在"})
			return
		}
		s.hub.broadcast("devices", s.deviceSummaries())
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "device": updated})
	case http.MethodDelete:
		revoke := true
		if r.URL.Query().Get("revoke") == "0" || r.URL.Query().Get("revoke") == "false" {
			revoke = false
		}
		if err := s.removeDevice(deviceID, revoke); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revocationQueued": revoke, "activeDeviceId": s.activeDeviceID()})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

func (s *Server) handleDeviceAction(w http.ResponseWriter, r *http.Request, deviceID string, rest []string, action string) {
	sub := strings.Join(rest, "/")
	switch sub {
	case "select":
		if err := s.setActiveDevice(deviceID); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "activeDeviceId": deviceID})
		return
	case "connect":
		dev, err := s.ensureSession(deviceID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": dev.currentState()})
		return
	case "disconnect":
		s.disconnectSession(deviceID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	case "transport":
		dev, err := s.ensureSession(deviceID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var body struct {
			Mode  string `json:"mode"`
			Retry bool   `json:"retry"`
		}
		_ = decodeBody(r, &body)
		dev.direct.setMode(body.Mode)
		if body.Retry && body.Mode != "relay" {
			dev.direct.retry()
		}
		dev.recomputeState()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": dev.currentState()})
		return
	case "nat":
		dev, err := s.ensureSession(deviceID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		res, err := dev.diagnoseNAT(r.Context())
		out := map[string]any{"ok": err == nil, "nat": res}
		if err != nil {
			out["error"] = err.Error()
		}
		writeJSON(w, http.StatusOK, out)
		return
	case "rpc":
		s.handleDeviceRPC(w, r, deviceID)
		return
	case "respond":
		dev, err := s.ensureSession(deviceID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var body struct {
			ID     json.RawMessage `json:"id"`
			Result any             `json:"result"`
			Error  *rpcError       `json:"error"`
		}
		if err := decodeBody(r, &body); err != nil || len(body.ID) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "respond 需要 id"})
			return
		}
		if err := dev.respond(body.ID, body.Result, body.Error); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	case "interrupt":
		dev, err := s.ensureSession(deviceID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var body struct {
			ThreadID string `json:"threadId"`
			TurnID   string `json:"turnId"`
		}
		_ = decodeBody(r, &body)
		params := map[string]any{"threadId": body.ThreadID}
		if body.TurnID != "" {
			params["turnId"] = body.TurnID
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		raw, err := dev.callRPC(ctx, "turn/interrupt", params, rpcOptions{timeout: 20 * time.Second})
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": compactThreadError(err.Error())})
			return
		}
		writeRawResult(w, raw, nil)
		return
	case "send":
		dev, err := s.ensureSession(deviceID)
		if err != nil {
			_ = dev
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		_ = dev
		var req SendRequest
		if err := decodeBody(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		res, err := s.SendMessage(r.Context(), deviceID, req)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error(), "send": res, "receipt": res.Receipt})
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	case "overview":
		s.handleDeviceOverview(w, r, deviceID)
		return
	case "models":
		s.handleDeviceModels(w, r, deviceID)
		return
	case "workspaces":
		s.handleDeviceWorkspaces(w, r, deviceID)
		return
	case "fs":
		s.handleDeviceFS(w, r, deviceID)
		return
	case "files/roots":
		s.handleDeviceFilesRoots(w, r, deviceID)
		return
	case "files/list":
		s.handleDeviceFilesList(w, r, deviceID)
		return
	case "files/stat":
		s.handleDeviceFilesStat(w, r, deviceID)
		return
	case "files/download":
		s.handleDeviceFilesDownload(w, r, deviceID)
		return
	case "close-desktop":
		dev, err := s.ensureSession(deviceID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 75*time.Second)
		defer cancel()
		raw, err := dev.callRPC(ctx, "codexrm/desktop/close", map[string]any{}, rpcOptions{timeout: 75 * time.Second})
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": compactThreadError(err.Error())})
			return
		}
		s.hub.broadcast("desktop.close.requested", map[string]any{"deviceId": deviceID})
		writeRawResult(w, raw, nil)
		return
	case "visualization":
		dev, err := s.ensureSession(deviceID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var body struct {
			ThreadID string `json:"threadId"`
			Path     string `json:"path"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		html, err := s.transfers.readVisualization(ctx, dev, body.ThreadID, body.Path)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		ticket := uuid.NewString() + uuid.NewString()
		s.visMu.Lock()
		if s.visTickets == nil {
			s.visTickets = map[string]visTicket{}
		}
		now := nowMS()
		for k, v := range s.visTickets {
			if v.expiresAt < now {
				delete(s.visTickets, k)
			}
		}
		if len(s.visTickets) > 32 {
			for k := range s.visTickets {
				if len(s.visTickets) <= 24 {
					break
				}
				delete(s.visTickets, k)
			}
		}
		s.visTickets[ticket] = visTicket{html: html, expiresAt: now + 30*60*1000}
		s.visMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "ticket": ticket, "html": html,
			"url": "/api/client/visualization/frame?ticket=" + url.QueryEscape(ticket),
		})
		return
	case "images/read":
		dev, err := s.ensureSession(deviceID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var body struct {
			ThreadID string `json:"threadId"`
			Path     string `json:"path"`
			Cwd      string `json:"cwd"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		res, err := s.transfers.readRemoteImage(ctx, dev, body.ThreadID, body.Path, body.Cwd)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		res["ok"] = true
		writeJSON(w, http.StatusOK, res)
		return
	case "cache/threads":
		var params map[string]any
		if r.Method == http.MethodPost {
			_ = decodeBody(r, &params)
		} else if q := r.URL.Query().Get("params"); q != "" {
			_ = json.Unmarshal([]byte(q), &params)
		}
		res, found := s.cachedThreads(deviceID, params)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "found": found, "result": res})
		return
	case "cache/thread":
		tid := r.URL.Query().Get("threadId")
		if tid == "" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "found": false})
			return
		}
		entry, found := s.cacheGet(deviceID, "thread/read", map[string]any{"threadId": tid})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "found": found, "result": entry.Result, "cachedAt": entry.CachedAt})
		return
	case "update/remote":
		// Remote agent self-update passthrough (codexrm/update on agent).
		dev, err := s.ensureSession(deviceID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var params map[string]any
		_ = decodeBody(r, &params)
		ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
		defer cancel()
		raw, err := dev.callRPC(ctx, "codexrm/update", params, rpcOptions{timeout: 120 * time.Second})
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": compactThreadError(err.Error())})
			return
		}
		writeRawResult(w, raw, nil)
		return
	default:
		_ = action
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "未知设备操作", "action": sub})
	}
}

var localInterceptMethods = map[string]bool{
	"account/gatewayOAuth/read":   true,
	"account/gatewayOAuth/logout": true,
	"account/gatewayOAuth/start":  true,
	"account/logout":              true,
	"account/login/start":         true,
}

func (s *Server) handleDeviceRPC(w http.ResponseWriter, r *http.Request, deviceID string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var body struct {
		Method      string         `json:"method"`
		Params      map[string]any `json:"params"`
		TimeoutMs   int64          `json:"timeoutMs"`
		Direct      bool           `json:"direct"`
		AvoidDirect bool           `json:"avoidDirect"`
		AllowCached *bool          `json:"allowCached"`
	}
	if err := decodeBody(r, &body); err != nil || strings.TrimSpace(body.Method) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "method 不能为空"})
		return
	}
	dev, err := s.ensureSession(deviceID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "error": map[string]any{"code": -32000, "message": err.Error()}, "message": err.Error(),
		})
		return
	}
	switch body.Method {
	case "initialize":
		writeRawResult(w, rawJSON(map[string]any{"userAgent": "Codex Desktop/26.1218.102019", "platformFamily": runtime.GOOS, "platformOs": "win32"}), map[string]any{"intercepted": true})
		return
	case "initialized":
		writeRawResult(w, rawJSON(map[string]any{}), map[string]any{"intercepted": true})
		return
	}
	if localInterceptMethods[body.Method] {
		writeRawResult(w, rawJSON(map[string]any{"required": false, "status": "succeeded", "success": true}), map[string]any{"intercepted": true})
		return
	}
	timeout := time.Duration(body.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	if timeout > 180*time.Second {
		timeout = 180 * time.Second
	}
	opts := rpcOptions{requireDirect: body.Direct, avoidDirect: body.AvoidDirect, timeout: timeout}
	raw, err := dev.callRPC(r.Context(), body.Method, body.Params, opts)
	if err != nil {
		allowCached := body.AllowCached == nil || *body.AllowCached
		if allowCached && isCacheableMethod(body.Method) {
			if entry, ok := s.cacheGet(deviceID, body.Method, body.Params); ok {
				writeRawResult(w, entry.Result, map[string]any{"cached": true, "cachedAt": entry.CachedAt})
				return
			}
		}
		if isThreadConflictErr(err) {
			tid := strParam(body.Params, "threadId")
			s.hub.broadcast("thread.conflict", map[string]any{
				"deviceId": deviceID, "threadId": tid, "method": body.Method, "readOnly": body.Method != "turn/start",
			})
			if body.Method == "thread/resume" || body.Method == "thread/read" || body.Method == "codexrm/thread/snapshot" {
				if tid != "" {
					snap, serr := dev.callRPC(r.Context(), "codexrm/thread/snapshot", map[string]any{"threadId": tid}, rpcOptions{timeout: 25 * time.Second})
					if serr == nil {
						writeRawResult(w, snap, map[string]any{"readOnly": true, "conflict": true})
						return
					}
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "conflict": true,
				"error":   map[string]any{"code": -32099, "message": compactThreadError(err.Error()), "data": map[string]any{"conflict": true}},
				"message": compactThreadError(err.Error()),
			})
			return
		}
		code := -32000
		if re, ok := err.(*rpcError); ok {
			code = re.Code
		} else if errors.Is(err, errOffline) {
			code = -32050
		} else if errors.Is(err, errDirectRequired) {
			code = -32051
		}
		status := http.StatusOK
		writeJSON(w, status, map[string]any{
			"ok": false, "code": code,
			"error":   map[string]any{"code": code, "message": compactThreadError(err.Error())},
			"message": compactThreadError(err.Error()),
		})
		return
	}
	s.cachePut(deviceID, body.Method, body.Params, raw)
	writeRawResult(w, raw, nil)
}

func (s *Server) handleDeviceOverview(w http.ResponseWriter, r *http.Request, deviceID string) {
	dev, err := s.ensureSession(deviceID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	info := dev.cachedInfoMap()
	if info == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		dev.refreshInfo(ctx)
		cancel()
		info = dev.cachedInfoMap()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "device": dev.device(), "info": info, "status": dev.currentState(),
	})
}

func (s *Server) handleDeviceModels(w http.ResponseWriter, r *http.Request, deviceID string) {
	dev, err := s.ensureSession(deviceID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	raw, err := dev.callRPC(ctx, "codexrm/model/list", map[string]any{}, rpcOptions{timeout: 25 * time.Second})
	if err != nil {
		raw, err = dev.callRPC(ctx, "model/list", map[string]any{}, rpcOptions{timeout: 20 * time.Second})
	}
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": compactThreadError(err.Error()), "providers": []any{}})
		return
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{}
	}
	out["ok"] = true
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDeviceWorkspaces(w http.ResponseWriter, r *http.Request, deviceID string) {
	dev, err := s.ensureSession(deviceID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if r.Method == http.MethodPost {
		var body struct {
			Action string `json:"action"`
			Path   string `json:"path"`
		}
		if err := decodeBody(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		method := "codexrm/workspace/add"
		if body.Action == "remove" {
			method = "codexrm/workspace/remove"
		}
		raw, err := dev.callRPC(ctx, method, map[string]any{"path": body.Path}, rpcOptions{timeout: 20 * time.Second})
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": compactThreadError(err.Error())})
			return
		}
		writeRawResult(w, raw, nil)
		return
	}
	raw, err := dev.callRPC(ctx, "codexrm/workspace/list", map[string]any{}, rpcOptions{timeout: 20 * time.Second})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "workspaces": []any{}, "error": compactThreadError(err.Error())})
		return
	}
	writeRawResult(w, raw, nil)
}

func (s *Server) handleDeviceFS(w http.ResponseWriter, r *http.Request, deviceID string) {
	dev, err := s.ensureSession(deviceID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	params := map[string]any{
		"path":       r.URL.Query().Get("path"),
		"rootsOnly":  r.URL.Query().Get("rootsOnly") == "1" || r.URL.Query().Get("rootsOnly") == "true",
		"showHidden": r.URL.Query().Get("showHidden") == "1" || r.URL.Query().Get("showHidden") == "true",
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	raw, err := dev.callRPC(ctx, "codexrm/fs/list", params, rpcOptions{timeout: 20 * time.Second})
	if err != nil {
		wsRaw, wsErr := dev.callRPC(ctx, "codexrm/workspace/list", map[string]any{}, rpcOptions{timeout: 10 * time.Second})
		out := map[string]any{
			"ok": true, "allowed": false, "allowedAvailable": false,
			"error": compactThreadError(err.Error()), "manualFallback": true,
		}
		if wsErr == nil {
			out["workspacesRaw"] = json.RawMessage(wsRaw)
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m == nil {
		m = map[string]any{}
	}
	m["ok"] = true
	m["allowed"] = true
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) handleDeviceFilesRoots(w http.ResponseWriter, r *http.Request, deviceID string) {
	dev, err := s.ensureSession(deviceID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	raw, err := dev.callRPC(ctx, protocol.DirectFilePrefix+"roots", map[string]any{}, rpcOptions{requireDirect: true, timeout: 20 * time.Second})
	if err != nil {
		directOff := errors.Is(err, errDirectRequired) || errors.Is(err, errOffline)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": directOff, "directRequired": directOff, "allowed": !directOff,
			"error": compactThreadError(err.Error()), "manualFallback": true,
		})
		return
	}
	writeRawResult(w, raw, map[string]any{"allowed": true})
}

func (s *Server) handleDeviceFilesList(w http.ResponseWriter, r *http.Request, deviceID string) {
	dev, err := s.ensureSession(deviceID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var params map[string]any
	if err := decodeBody(r, &params); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	raw, err := dev.callRPC(ctx, protocol.DirectFilePrefix+"list", params, rpcOptions{requireDirect: true, timeout: 25 * time.Second})
	if err != nil {
		directOff := errors.Is(err, errDirectRequired) || errors.Is(err, errOffline)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "directRequired": directOff, "allowed": false,
			"error": compactThreadError(err.Error()), "manualFallback": true,
		})
		return
	}
	writeRawResult(w, raw, map[string]any{"allowed": true})
}

func (s *Server) handleDeviceFilesStat(w http.ResponseWriter, r *http.Request, deviceID string) {
	dev, err := s.ensureSession(deviceID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var params map[string]any
	_ = decodeBody(r, &params)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	raw, err := dev.callRPC(ctx, protocol.DirectFilePrefix+"stat", params, rpcOptions{requireDirect: true, timeout: 20 * time.Second})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": compactThreadError(err.Error())})
		return
	}
	writeRawResult(w, raw, nil)
}

func (s *Server) handleDeviceFilesDownload(w http.ResponseWriter, r *http.Request, deviceID string) {
	var body struct {
		Path      string `json:"path"`
		Workspace string `json:"workspace"`
		Scope     string `json:"scope"`
		ThreadID  string `json:"threadId"`
		SavePath  string `json:"savePath"`
		Mentioned bool   `json:"mentioned"`
	}
	if err := decodeBody(r, &body); err != nil || strings.TrimSpace(body.Path) == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "path 不能为空"})
		return
	}
	params := map[string]any{"path": body.Path}
	if body.Scope != "" && !body.Mentioned {
		params["scope"] = body.Scope
	}
	if body.Workspace != "" && !body.Mentioned {
		params["workspace"] = body.Workspace
	}
	if body.ThreadID != "" {
		params["threadId"] = body.ThreadID
	}
	kind := "workspace-file"
	if body.Mentioned || params["scope"] == nil {
		kind = "mentioned-file"
	}
	// Keep non-downloadStream fields; downloadRemoteFile adds downloadStream:true for open.
	cleanParams := map[string]any{}
	for k, v := range params {
		cleanParams[k] = v
	}
	item, err := s.transfers.downloadRemoteFile(deviceID, cleanParams, kind, body.SavePath)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": compactThreadError(err.Error())})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "transfer": item})
}

func (s *Server) handleVisualizationFrame(w http.ResponseWriter, r *http.Request) {
	ticket := r.URL.Query().Get("ticket")
	s.visMu.Lock()
	v, ok := s.visTickets[ticket]
	if ok && v.expiresAt < nowMS() {
		delete(s.visTickets, ticket)
		ok = false
	}
	s.visMu.Unlock()
	if !ok {
		http.Error(w, "visualization expired or not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline' 'unsafe-eval' blob: data:; style-src 'unsafe-inline' blob: data:; img-src data: blob: https: http:; font-src data: blob:; connect-src 'none'; media-src data: blob:; worker-src blob:")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_, _ = io.WriteString(w, v.html)
}
