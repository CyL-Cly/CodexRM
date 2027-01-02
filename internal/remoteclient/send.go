package remoteclient

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

const friendlyConflictPrefix = "该会话正被电脑端 Codex 桌面应用占用"
const friendlyConflictGuidance = "该会话正被电脑端 Codex 桌面应用占用。请先在电脑上切换会话，或关闭桌面 Codex 后重试，也可以新建会话继续，或点击「关闭桌面 Codex」。"

var (
	closedDetailRE   = regexp.MustCompile(`（原始错误：[\s\S]*?）`)
	trailingDetailRE = regexp.MustCompile(`（原始错误：[\s\S]*$`)
	multiSpaceRE     = regexp.MustCompile(`[ \t]{2,}`)
	spacePunctRE     = regexp.MustCompile(`[ \t]+([。！？；，])`)
)

func isConflictText(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "active writer") ||
		strings.Contains(strings.ToLower(msg), "thread-store conflict") ||
		strings.Contains(msg, friendlyConflictPrefix)
}

// compactThreadError mirrors Android ThreadSendRecovery.compactThreadMessage.
func compactThreadError(msg string) string {
	raw := strings.TrimSpace(msg)
	if raw == "" {
		return ""
	}
	cleaned := closedDetailRE.ReplaceAllString(raw, "")
	cleaned = trailingDetailRE.ReplaceAllString(cleaned, "")
	cleaned = multiSpaceRE.ReplaceAllString(cleaned, " ")
	cleaned = spacePunctRE.ReplaceAllString(cleaned, "$1")
	cleaned = strings.TrimSpace(cleaned)
	if isConflictText(raw) {
		if strings.Contains(cleaned, friendlyConflictPrefix) && !strings.Contains(cleaned, "active writer") && !strings.Contains(cleaned, "thread-store conflict") {
			return cleaned
		}
		return friendlyConflictGuidance
	}
	if cleaned == "" {
		return raw
	}
	return cleaned
}

func threadNeedsResume(err error) bool {
	if err == nil || isThreadConflictErr(err) {
		return false
	}
	var re *rpcError
	if errors.As(err, &re) && re.Code == RPCOutcomeUnknownCode {
		return false
	}
	m := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(err.Error(), ".")))
	return m == "thread not found" ||
		(strings.HasPrefix(m, "thread ") && strings.HasSuffix(m, " not found")) ||
		strings.HasPrefix(m, "thread not found:") ||
		strings.HasPrefix(m, "no thread found for ") ||
		strings.HasPrefix(m, "thread is not loaded") ||
		(strings.HasPrefix(m, "thread ") && strings.Contains(m, " is not loaded"))
}

func isThreadConflictErr(err error) bool {
	return err != nil && isConflictText(err.Error())
}

func isOutcomeUnknown(err error) bool {
	var re *rpcError
	if errors.As(err, &re) && re.Code == RPCOutcomeUnknownCode {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}

func sandboxPolicyMap(mode string) map[string]any {
	switch mode {
	case "read-only":
		return map[string]any{"type": "readOnly", "networkAccess": false}
	case "danger-full-access":
		return map[string]any{"type": "dangerFullAccess"}
	default:
		return map[string]any{"type": "workspaceWrite", "writableRoots": []any{}, "networkAccess": true, "excludeTmpdirEnvVar": false, "excludeSlashTmp": false}
	}
}

type SendRequest struct {
	ThreadID          string      `json:"threadId"`
	Cwd               string      `json:"cwd"`
	Workspace         string      `json:"workspace"`
	Text              string      `json:"text"`
	Attachments       []DraftFile `json:"attachments"`
	Model             string      `json:"model"`
	Effort            string      `json:"effort"`
	Sandbox           string      `json:"sandbox"`
	ApprovalPolicy    string      `json:"approvalPolicy"`
	ProviderID        string      `json:"providerId"`
	Mode              string      `json:"mode"` // default, plan
	Steer             bool        `json:"steer"`
	ExpectedTurnID    string      `json:"expectedTurnId"`
	Queue             bool        `json:"queue"` // codexrm/queue/add
	ClientMsgID       string      `json:"clientMsgId"`
	DeliveryID        string      `json:"deliveryId"`
	AllowOfflineQueue bool        `json:"allowOfflineQueue"`
}

type SendResult struct {
	OK       bool            `json:"ok"`
	Offline  bool            `json:"offline,omitempty"`
	Deduped  bool            `json:"deduped,omitempty"`
	Receipt  DeliveryReceipt `json:"receipt"`
	ThreadID string          `json:"threadId,omitempty"`
	TurnID   string          `json:"turnId,omitempty"`
	Thread   json.RawMessage `json:"thread,omitempty"`
	Raw      json.RawMessage `json:"raw,omitempty"`
}

type promptPreset struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Action   string `json:"action"` // new-session, draft, plan-mode
	Prompt   string `json:"prompt,omitempty"`
	Command  string `json:"command,omitempty"`
}

func promptPresets() []promptPreset {
	return []promptPreset{
		{ID: "new-session", Title: "新会话", Subtitle: "开始一段独立的对话", Action: "new-session"},
		{ID: "code-review", Title: "代码审查", Subtitle: "把代码审查请求填入输入框", Action: "draft", Prompt: "请审查当前未提交的改动，按严重程度列出问题、证据和修复建议；暂不修改文件。"},
		{ID: "goal", Title: "目标 · /goal", Subtitle: "填入目标驱动任务提示词", Action: "draft", Prompt: "请围绕以下目标持续推进，完成后验证结果并说明剩余风险。目标是："},
		{ID: "plan", Title: "计划模式 · /plan", Subtitle: "切换 Codex 计划模式，不发送消息", Action: "plan-mode", Command: "/plan"},
	}
}

func (req *SendRequest) normalize(device PairedDevice, info map[string]any) {
	if req.Cwd == "" {
		req.Cwd = req.Workspace
	}
	if req.Sandbox == "" {
		req.Sandbox = device.Sandbox
	}
	if req.Sandbox == "" {
		req.Sandbox = "workspace-write"
	}
	if req.ApprovalPolicy == "" {
		req.ApprovalPolicy = device.ApprovalPolicy
	}
	if req.ApprovalPolicy == "" {
		req.ApprovalPolicy = "on-request"
	}
	if req.Model == "" {
		req.Model = device.Model
	}
	if req.Effort == "" {
		req.Effort = device.Effort
	}
	if req.Cwd == "" && info != nil {
		req.Cwd, _ = info["cwd"].(string)
	}
	if req.ClientMsgID == "" {
		req.ClientMsgID = uuid.NewString()
	}
	if req.DeliveryID == "" {
		req.DeliveryID = uuid.NewString()
	}
}

func buildInput(text string, atts []RemoteAttachment) []map[string]any {
	input := []map[string]any{}
	if text != "" {
		input = append(input, map[string]any{"type": "text", "text": text, "text_elements": []any{}})
	}
	for _, f := range atts {
		meta := map[string]any{"id": f.ID, "name": f.Name, "path": f.Path, "size": f.Size, "mimeType": f.MimeType}
		mb, _ := json.Marshal(meta)
		input = append(input, map[string]any{"type": "text", "text": AttachmentMarker + string(mb), "text_elements": []any{}})
		switch f.MimeType {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			input = append(input, map[string]any{"type": "localImage", "path": f.Path})
		}
	}
	return input
}

func (s *Server) SendMessage(ctx context.Context, deviceID string, req SendRequest) (SendResult, error) {
	dev, err := s.ensureSession(deviceID)
	if err != nil {
		return SendResult{}, err
	}
	device := dev.device()
	info := dev.cachedInfoMap()
	req.normalize(device, info)

	// Client-side idempotency: repeated UI submit with same clientMsgId never sends twice.
	if existing, ok := s.store.getReceiptByClientMsg(deviceID, req.ClientMsgID); ok {
		if existing.Status == "pending" || existing.Status == "confirmed" || existing.Status == "queued" {
			return SendResult{OK: true, Deduped: true, Receipt: existing, ThreadID: existing.ThreadID, TurnID: existing.TurnID}, nil
		}
	}

	if req.Steer && strings.TrimSpace(req.ExpectedTurnID) == "" {
		// Still allow steer without expectedTurnId only when caller omitted it? Android always passes expectedTurnId.
		return SendResult{}, errors.New("立即补充指令需要当前任务 ID")
	}

	hasUnuploadedFiles := false
	totalBytes := int64(0)
	for _, f := range req.Attachments {
		if f.RemotePath == "" {
			hasUnuploadedFiles = true
		}
		totalBytes += f.Size
	}
	if len(req.Attachments) > AttachmentMaxCount {
		return SendResult{}, errors.New("单条消息最多附带 10 个文件")
	}
	if totalBytes > AttachmentMaxTotal {
		return SendResult{}, errors.New("单条消息附件总大小不能超过 50 MB")
	}
	for _, f := range req.Attachments {
		if f.Size > AttachmentMaxSize {
			return SendResult{}, errors.New("单个聊天附件不能超过 20 MB")
		}
	}

	st := dev.currentState()
	if !st.Online {
		// Offline text queue: only text-only, non-steer submissions (PendingSend.enqueue rule).
		if hasUnuploadedFiles || len(req.Attachments) > 0 || req.Steer || !req.AllowOfflineQueue {
			return SendResult{}, errors.New("当前离线且包含附件或需要在线发送，消息未发送")
		}
		if strings.TrimSpace(req.Text) == "" {
			return SendResult{}, errors.New("消息不能为空")
		}
		offlineID := uuid.NewString()
		om, err := s.store.addOffline(OfflineMessage{
			ID: offlineID, DeliveryID: req.DeliveryID, DeviceID: deviceID,
			ThreadID: req.ThreadID, Workspace: req.Cwd, Text: req.Text,
			Model: req.Model, Effort: req.Effort, Sandbox: req.Sandbox, ApprovalPolicy: req.ApprovalPolicy,
			ProviderID: req.ProviderID, Status: "queued",
		})
		if err != nil {
			return SendResult{}, err
		}
		preview := req.Text
		if len([]rune(preview)) > 80 {
			preview = string([]rune(preview)[:80])
		}
		r := s.store.upsertReceipt(DeliveryReceipt{
			DeliveryID: req.DeliveryID, ClientMsgID: req.ClientMsgID, DeviceID: deviceID,
			ThreadID: req.ThreadID, Workspace: req.Cwd, Kind: "offline", Status: "queued",
			OfflineID: om.ID, Preview: preview, AutoSent: false, CreatedAt: nowMS(),
		})
		s.hub.broadcast("offline.queue", s.store.listOffline(deviceID))
		s.hub.broadcast("receipt", r)
		return SendResult{OK: true, Offline: true, Receipt: r, ThreadID: req.ThreadID}, nil
	}

	tracked := false
	if info != nil {
		tracked, _ = info["deliveryReceipts"].(bool)
	}
	receipt := DeliveryReceipt{
		DeliveryID: req.DeliveryID, ClientMsgID: req.ClientMsgID, DeviceID: deviceID,
		ThreadID: req.ThreadID, Workspace: req.Cwd, Kind: "turn", Status: "pending",
		Preview: previewText(req.Text, req.Attachments), CreatedAt: nowMS(),
	}
	if req.ThreadID == "" {
		receipt.Kind = "thread-start"
	} else if req.Steer {
		receipt.Kind = "steer"
	} else if req.Queue {
		receipt.Kind = "queue"
	}
	receipt = s.store.upsertReceipt(receipt)
	s.hub.broadcast("receipt", receipt)

	return s.deliverOnline(ctx, dev, req, receipt, tracked, "")
}

func previewText(text string, files []DraftFile) string {
	if text != "" {
		r := []rune(text)
		if len(r) > 80 {
			return string(r[:80])
		}
		return text
	}
	if len(files) > 0 {
		return "📎 " + files[0].Name
	}
	return ""
}

func (s *Server) deliverOnline(ctx context.Context, dev *deviceSession, req SendRequest, receipt DeliveryReceipt, tracked bool, offlineItemID string) (SendResult, error) {
	deviceID := dev.id
	markReceipt := func(status, remoteStatus, threadID, turnID, errMsg string) DeliveryReceipt {
		cur, ok := s.store.getReceiptByDelivery(receipt.DeliveryID)
		if !ok {
			cur = receipt
		}
		cur.Status = status
		cur.RemoteStatus = remoteStatus
		if threadID != "" {
			cur.ThreadID = threadID
		}
		cur.TurnID = turnID
		cur.Error = errMsg
		cur.OfflineID = ""
		updated := s.store.upsertReceipt(cur)
		s.hub.broadcast("receipt", updated)
		return updated
	}

	// Upload attachments (P2P direct for files; relay allowed for images).
	var remoteAtts []RemoteAttachment
	if len(req.Attachments) > 0 {
		atts, err := s.transfers.uploadChatFiles(ctx, dev, req.Attachments)
		if err != nil {
			r := markReceipt("failed", "", req.ThreadID, "", compactThreadError(err.Error()))
			return SendResult{OK: false, Receipt: r}, errors.New(r.Error)
		}
		remoteAtts = atts
	}

	input := buildInput(req.Text, remoteAtts)
	if len(input) == 0 {
		r := markReceipt("failed", "", req.ThreadID, "", "消息不能为空")
		return SendResult{OK: false, Receipt: r}, errors.New("消息不能为空")
	}

	trackedID := func(params map[string]any) map[string]any {
		if tracked {
			params["codexrmDeliveryId"] = receipt.DeliveryID
		}
		return params
	}

	threadID := req.ThreadID
	// Step 1: create thread when needed (same delivery ID is safe: agent namespaces create=true slot).
	if threadID == "" {
		threadParams := trackedID(map[string]any{
			"sandbox": req.Sandbox, "approvalPolicy": req.ApprovalPolicy,
		})
		if req.Cwd != "" {
			threadParams["cwd"] = req.Cwd
		}
		if req.Model != "" {
			threadParams["model"] = req.Model
		}
		if req.ProviderID != "" {
			threadParams["codexrmProvider"] = req.ProviderID
		}
		raw, err := dev.callRPC(ctx, "thread/start", threadParams, rpcOptions{timeout: 90 * time.Second})
		if err != nil {
			if isOutcomeUnknown(err) {
				r := markReceipt("pending", "unknown", "", "", "新会话提交状态未确认，不会自动重发")
				if offlineItemID != "" {
					s.store.updateOffline(offlineItemID, func(m *OfflineMessage) { m.Status = "unconfirmed" })
					s.hub.broadcast("offline.queue", s.store.listOffline(deviceID))
				}
				s.scheduleReceiptChecks(dev, receipt.DeliveryID, "")
				return SendResult{OK: true, Receipt: r}, nil
			}
			r := markReceipt("failed", "", "", "", compactThreadError(err.Error()))
			if offlineItemID != "" {
				s.store.updateOffline(offlineItemID, func(m *OfflineMessage) { m.Status = "failed"; m.Error = r.Error })
				s.hub.broadcast("offline.queue", s.store.listOffline(deviceID))
			}
			return SendResult{OK: false, Receipt: r}, errors.New(r.Error)
		}
		var created struct {
			Thread json.RawMessage `json:"thread"`
		}
		if json.Unmarshal(raw, &created) != nil || len(created.Thread) == 0 {
			r := markReceipt("pending", "unknown", "", "", "新会话响应不完整，不会自动重发")
			if offlineItemID != "" {
				s.store.updateOffline(offlineItemID, func(m *OfflineMessage) { m.Status = "unconfirmed" })
				s.hub.broadcast("offline.queue", s.store.listOffline(deviceID))
			}
			return SendResult{OK: true, Receipt: r}, nil
		}
		var tinfo struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(created.Thread, &tinfo)
		if tinfo.ID == "" {
			r := markReceipt("failed", "", "", "", "新会话响应缺少 ID")
			return SendResult{OK: false, Receipt: r}, errors.New(r.Error)
		}
		threadID = tinfo.ID
		// Persist remembered model/effort per device after thread creation.
		s.store.updateDevice(deviceID, func(p *PairedDevice) {
			if req.Model != "" {
				p.Model, p.LastModelSent = req.Model, req.Model
			}
			if req.Effort != "" {
				p.Effort, p.LastEffortSent = req.Effort, req.Effort
			}
		})
	}

	// Step 2: turn/steer, codexrm/queue/add, or turn/start.
	createdNewThread := req.ThreadID == "" && threadID != ""
	method := "turn/start"
	var params map[string]any
	if req.Steer {
		method = "turn/steer"
		params = trackedID(map[string]any{
			"threadId": threadID, "expectedTurnId": req.ExpectedTurnID, "input": input,
		})
	} else {
		params = trackedID(map[string]any{
			"threadId": threadID, "approvalPolicy": req.ApprovalPolicy,
			"sandboxPolicy": sandboxPolicyMap(req.Sandbox), "input": input,
		})
		if req.Model != "" {
			params["model"] = req.Model
		}
		if req.Effort != "" {
			params["effort"] = req.Effort
		}
		if req.Mode == "plan" {
			if req.Model == "" {
				r := markReceipt("failed", "", threadID, "", "找不到计划模式所需的模型，请选择模型后重试")
				return SendResult{OK: false, Receipt: r}, errors.New(r.Error)
			}
			effAny := any(nil)
			if req.Effort != "" {
				effAny = req.Effort
			}
			params["collaborationMode"] = map[string]any{
				"mode": "plan",
				"settings": map[string]any{
					"model": req.Model, "reasoning_effort": effAny, "developer_instructions": nil,
				},
			}
		}
		if req.Queue {
			method = "codexrm/queue/add"
		}
	}

	raw, err := dev.callRPC(ctx, method, params, rpcOptions{timeout: 90 * time.Second})
	if err != nil && method == "turn/start" && threadNeedsResume(err) {
		// Android ThreadSendRecovery: unloaded thread -> resume once with same delivery ID,
		// then retry turn/start once (agent removed its reservation on definitive rejection).
		_, rerr := dev.callRPC(ctx, "thread/resume", map[string]any{"threadId": threadID, "excludeTurns": true}, rpcOptions{timeout: 60 * time.Second})
		if rerr == nil {
			raw, err = dev.callRPC(ctx, method, params, rpcOptions{timeout: 90 * time.Second})
		}
	}

	if err != nil {
		if isOutcomeUnknown(err) {
			r := markReceipt("pending", "unknown", threadID, "", "投递结果未确认，正在核实回执")
			if offlineItemID != "" {
				s.store.updateOffline(offlineItemID, func(m *OfflineMessage) { m.Status = "unconfirmed" })
				s.hub.broadcast("offline.queue", s.store.listOffline(deviceID))
			}
			s.scheduleReceiptChecks(dev, receipt.DeliveryID, threadID)
			return SendResult{OK: true, Receipt: r, ThreadID: threadID}, nil
		}
		r := markReceipt("failed", "", threadID, "", compactThreadError(err.Error()))
		if offlineItemID != "" {
			s.store.updateOffline(offlineItemID, func(m *OfflineMessage) {
				m.Status = "failed"
				m.Error = r.Error
			})
			s.hub.broadcast("offline.queue", s.store.listOffline(deviceID))
		}
		return SendResult{OK: false, Receipt: r, ThreadID: threadID}, errors.New(r.Error)
	}

	if offlineItemID != "" {
		s.store.updateOffline(offlineItemID, func(m *OfflineMessage) { m.Status = "sent" })
		s.hub.broadcast("offline.queue", s.store.listOffline(deviceID))
	}

	status, remoteStatus := "confirmed", "accepted"
	if method == "codexrm/queue/add" {
		status, remoteStatus = "queued", "queued"
	}
	turnID := parseTurnID(raw)
	r := markReceipt(status, remoteStatus, threadID, turnID, "")
	if createdNewThread {
		name := strings.TrimSpace(strings.Split(req.Text, "\n")[0])
		if name == "" && len(req.Attachments) > 0 {
			name = req.Attachments[0].Name
		}
		runes := []rune(name)
		if len(runes) > 40 {
			name = string(runes[:40])
		}
		if name != "" {
			go func() {
				nctx, ncancel := context.WithTimeout(dev.ctx, 15*time.Second)
				defer ncancel()
				_, _ = dev.callRPC(nctx, "thread/name/set", map[string]any{"threadId": threadID, "name": name}, rpcOptions{timeout: 15 * time.Second})
			}()
		}
	}

	if req.Model != "" || req.Effort != "" {
		s.store.updateDevice(deviceID, func(p *PairedDevice) {
			if req.Model != "" {
				p.Model, p.LastModelSent = req.Model, req.Model
			}
			if req.Effort != "" {
				p.Effort, p.LastEffortSent = req.Effort, req.Effort
			}
		})
	}
	return SendResult{OK: true, Receipt: r, ThreadID: threadID, TurnID: turnID, Raw: raw}, nil
}

func parseTurnID(raw json.RawMessage) string {
	var res struct {
		TurnID string `json:"turnId"`
		Turn   struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(raw, &res)
	if res.Turn.ID != "" {
		return res.Turn.ID
	}
	return res.TurnID
}

// reconcileDelivery queries codexrm/delivery/status and updates the local receipt.
// It never re-sends user content.
func (s *Server) reconcileDelivery(ctx context.Context, dev *deviceSession, deliveryID, threadID string) DeliveryReceipt {
	cur, ok := s.store.getReceiptByDelivery(deliveryID)
	if !ok {
		return DeliveryReceipt{}
	}
	if cur.Status != "pending" {
		return cur
	}
	if cur.ThreadID != "" && threadID == "" {
		threadID = cur.ThreadID
	}
	raw, err := dev.callRPC(ctx, "codexrm/delivery/status", map[string]any{"id": deliveryID, "threadId": threadID}, rpcOptions{timeout: 10 * time.Second})
	if err != nil {
		return cur
	}
	var remote struct {
		Status   string `json:"status"`
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
	}
	if json.Unmarshal(raw, &remote) != nil {
		return cur
	}
	cur.RemoteStatus = remote.Status
	if remote.ThreadID != "" && cur.ThreadID != "" && remote.ThreadID != cur.ThreadID {
		cur.Error = "回执会话与投递会话不一致，保持未确认"
		cur.UpdatedAt = nowMS()
		saved := s.store.upsertReceipt(cur)
		s.hub.broadcast("receipt", saved)
		return saved
	}
	if remote.ThreadID != "" {
		cur.ThreadID = remote.ThreadID
	}
	if remote.TurnID != "" {
		cur.TurnID = remote.TurnID
	}
	switch remote.Status {
	case "accepted":
		cur.Status = "confirmed"
		cur.Error = ""
	case "created":
		if cur.Kind == "thread-start" {
			cur.Status = "confirmed"
			cur.Error = ""
		}
	case "queued":
		cur.Status = "queued"
		cur.Error = ""
	}
	updated := s.store.upsertReceipt(cur)
	s.hub.broadcast("receipt", updated)
	return updated
}

func (s *Server) scheduleReceiptChecks(dev *deviceSession, deliveryID, threadID string) {
	go func() {
		for attempt := 0; attempt < 4; attempt++ {
			if attempt > 0 {
				delay := 2 * time.Second << (attempt - 1) // 2s, 4s, 8s
				timer := time.NewTimer(delay)
				select {
				case <-dev.ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			cur, ok := s.store.getReceiptByDelivery(deliveryID)
			if !ok || cur.Status != "pending" {
				return
			}
			ctx, cancel := context.WithTimeout(dev.ctx, 12*time.Second)
			s.reconcileDelivery(ctx, dev, deliveryID, threadID)
			cancel()
		}
	}()
}

func (dev *deviceSession) reconcilePendingReceipts() {
	pending := dev.store.listReceipts(dev.id, 0)
	checked := 0
	for _, r := range pending {
		if r.Status != "pending" || r.OfflineID != "" || dev.ctx.Err() != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(dev.ctx, 10*time.Second)
		dev.srv.reconcileDelivery(ctx, dev, r.DeliveryID, r.ThreadID)
		cancel()
		checked++
		if checked >= 30 {
			break
		}
	}
}

func (dev *deviceSession) targetBlocked(threadID, workspace, excludeOfflineID string) bool {
	for _, r := range dev.store.listReceipts(dev.id, 0) {
		if r.Status != "pending" || r.OfflineID != "" {
			continue
		}
		if excludeOfflineID != "" && r.DeliveryID == "" {
			continue
		}
		if sameSendTarget(r.ThreadID, r.Workspace, threadID, workspace) {
			return true
		}
	}
	for _, m := range dev.store.listOffline(dev.id) {
		if m.ID == excludeOfflineID {
			continue
		}
		if (m.Status == "sending") && sameSendTarget(m.ThreadID, m.Workspace, threadID, workspace) {
			return true
		}
	}
	return false
}

func sameSendTarget(aThread, aWS, bThread, bWS string) bool {
	if aThread == bThread {
		if aThread != "" {
			return true
		}
		return strings.EqualFold(strings.TrimRight(aWS, `\/`), strings.TrimRight(bWS, `\/`))
	}
	return false
}

func (dev *deviceSession) flushOfflineQueue() {
	if !dev.offlineFlushMu.TryLock() {
		return
	}
	defer dev.offlineFlushMu.Unlock()
	if !dev.currentState().Online {
		return
	}
	for dev.ctx.Err() == nil {
		queued := dev.store.listOffline(dev.id)
		var next *OfflineMessage
		for i := range queued {
			m := &queued[i]
			if m.Status != "queued" {
				continue
			}
			if dev.targetBlocked(m.ThreadID, m.Workspace, m.ID) {
				continue // block only this destination; nextOther semantics
			}
			next = m
			break
		}
		if next == nil {
			return
		}
		// Re-check state right before sending.
		if !dev.currentState().Online {
			return
		}
		updated, ok := dev.store.updateOffline(next.ID, func(m *OfflineMessage) { m.Status = "sending" })
		if !ok {
			continue
		}
		dev.srv.hub.broadcast("offline.queue", dev.store.listOffline(dev.id))

		tracked := false
		if info := dev.cachedInfoMap(); info != nil {
			tracked, _ = info["deliveryReceipts"].(bool)
		}
		req := SendRequest{
			ThreadID: updated.ThreadID, Cwd: updated.Workspace, Text: updated.Text,
			Model: updated.Model, Effort: updated.Effort, Sandbox: updated.Sandbox,
			ApprovalPolicy: updated.ApprovalPolicy, ProviderID: updated.ProviderID,
			ClientMsgID: "offline-" + updated.ID, DeliveryID: updated.DeliveryID,
		}
		r, _ := dev.store.getReceiptByDelivery(updated.DeliveryID)
		r.OfflineID = "" // once dispatched to transport, cancel no longer applies
		r.Status = "pending"
		r.Kind = "offline-flush"
		r = dev.store.upsertReceipt(r)
		dev.srv.hub.broadcast("receipt", r)

		_, err := dev.srv.deliverOnline(dev.ctx, dev, req, r, tracked, updated.ID)
		curOff, _ := dev.store.getOffline(updated.ID)
		if curOff.Status == "sending" {
			msg := "发送未完成"
			if err != nil {
				msg = compactThreadError(err.Error())
			}
			dev.store.updateOffline(updated.ID, func(m *OfflineMessage) {
				m.Status = "failed"
				m.Error = msg
			})
			dev.srv.hub.broadcast("offline.queue", dev.store.listOffline(dev.id))
		}
	}
}

func (s *Server) cancelOffline(id string) (OfflineMessage, error) {
	cur, ok := s.store.getOffline(id)
	if !ok {
		return OfflineMessage{}, errors.New("待发消息不存在")
	}
	if cur.Status != "queued" && cur.Status != "failed" {
		return OfflineMessage{}, errors.New("消息已发送或正在发送，无法取消")
	}
	updated, _ := s.store.updateOffline(id, func(m *OfflineMessage) { m.Status = "cancelled" })
	if r, found := s.store.getReceiptByDelivery(cur.DeliveryID); found && (r.Status == "queued" || r.Status == "pending") {
		r.Status = "cancelled"
		r.Error = "已取消"
		r.OfflineID = ""
		updatedR := s.store.upsertReceipt(r)
		s.hub.broadcast("receipt", updatedR)
	}
	s.hub.broadcast("offline.queue", s.store.listOffline(cur.DeviceID))
	return updated, nil
}
