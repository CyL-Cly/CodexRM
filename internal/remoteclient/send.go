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

func filterWritableRootsWithoutTilde(v any) []any {
	out := []any{}
	switch list := v.(type) {
	case []string:
		for _, s := range list {
			if s != "~" {
				out = append(out, s)
			}
		}
	case []any:
		for _, item := range list {
			if s, ok := item.(string); ok && s != "~" {
				out = append(out, s)
			}
		}
	}
	return out
}

func (req SendRequest) turnSandboxPolicy() map[string]any {
	if len(req.SandboxPolicy) > 0 {
		policy := make(map[string]any, len(req.SandboxPolicy))
		for k, v := range req.SandboxPolicy {
			policy[k] = v
		}
		if mode, ok := policy["type"].(string); ok {
			switch mode {
			case "workspace-write":
				policy["type"] = "workspaceWrite"
			case "read-only":
				policy["type"] = "readOnly"
			case "danger-full-access":
				policy["type"] = "dangerFullAccess"
			}
		}
		if roots, exists := policy["writableRoots"]; exists {
			policy["writableRoots"] = filterWritableRootsWithoutTilde(roots)
		}
		return policy
	}
	policy := sandboxPolicyMap(req.Sandbox)
	if policy["type"] == "workspaceWrite" && len(req.RuntimeWorkspaceRoots) > 0 {
		roots := filterWritableRootsWithoutTilde(req.RuntimeWorkspaceRoots)
		if len(roots) > 0 {
			policy["writableRoots"] = roots
		}
	}
	return policy
}

func (req SendRequest) applyTurnStartFields(params map[string]any) {
	if req.Cwd != "" {
		params["cwd"] = req.Cwd
	}
	if len(req.RuntimeWorkspaceRoots) > 0 {
		params["runtimeWorkspaceRoots"] = req.RuntimeWorkspaceRoots
	}
	if len(req.ResponsesapiClientMetadata) > 0 {
		params["responsesapiClientMetadata"] = req.ResponsesapiClientMetadata
	}
	if len(req.ResponsesapiClientMetadataSnake) > 0 {
		params["responsesapi_client_metadata"] = req.ResponsesapiClientMetadataSnake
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
	CollaborationMode any         `json:"collaborationMode,omitempty"`
	QueueMode         any         `json:"queueMode,omitempty"`
	Raw               any         `json:"raw,omitempty"`
	Steer             bool        `json:"steer"`
	ExpectedTurnID    string      `json:"expectedTurnId"`
	Queue             bool        `json:"queue"` // codexrm/queue/add
	ClientMsgID       string      `json:"clientMsgId"`
	DeliveryID        string      `json:"deliveryId"`
	AllowOfflineQueue bool        `json:"allowOfflineQueue"`

	SandboxPolicy                   map[string]any `json:"sandboxPolicy,omitempty"`
	RuntimeWorkspaceRoots           []string       `json:"runtimeWorkspaceRoots,omitempty"`
	ResponsesapiClientMetadata      map[string]any `json:"responsesapiClientMetadata,omitempty"`
	ResponsesapiClientMetadataSnake map[string]any `json:"responsesapi_client_metadata,omitempty"`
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

func deliveryReceiptsSupported(info map[string]any) bool {
	if info == nil {
		return false
	}
	v, _ := info["deliveryReceipts"].(bool)
	return v
}

func (s *Server) SendMessage(ctx context.Context, deviceID string, req SendRequest) (SendResult, error) {
	dev, err := s.ensureSession(deviceID)
	if err != nil {
		return SendResult{}, err
	}
	device := dev.device()
	req.normalize(device, dev.cachedInfoMap())
	if req.Steer && strings.TrimSpace(req.ExpectedTurnID) == "" {
		return SendResult{}, errors.New("expected turn id is required")
	}
	hasUnuploadedFiles := false
	totalBytes := int64(0)
	for _, f := range req.Attachments {
		if f.RemotePath == "" {
			hasUnuploadedFiles = true
		}
		totalBytes += f.Size
		if f.Size > AttachmentMaxSize {
			return SendResult{}, errors.New("attachment is too large")
		}
	}
	if len(req.Attachments) > AttachmentMaxCount || totalBytes > AttachmentMaxTotal {
		return SendResult{}, errors.New("attachments exceed limits")
	}
	preview := previewText(req.Text, req.Attachments)
	receipt := DeliveryReceipt{DeliveryID: req.DeliveryID, ClientMsgID: req.ClientMsgID, DeviceID: deviceID, ThreadID: req.ThreadID, Workspace: req.Cwd, Kind: "turn", Status: "pending", Preview: preview, CreatedAt: nowMS()}
	if req.ThreadID == "" {
		receipt.Kind = "thread-start"
	} else if req.Steer {
		receipt.Kind = "steer"
	} else if req.Queue {
		receipt.Kind = "queue"
	}
	reserved, deduped, err := s.store.reserveReceipt(receipt)
	if err != nil {
		return SendResult{}, err
	}
	if deduped {
		return SendResult{OK: reserved.Status != "failed", Deduped: true, Receipt: reserved, ThreadID: reserved.ThreadID, TurnID: reserved.TurnID}, nil
	}
	receipt = reserved
	st := dev.currentState()
	if !st.Online {
		if hasUnuploadedFiles || len(req.Attachments) > 0 || req.Steer || !req.AllowOfflineQueue || strings.TrimSpace(req.Text) == "" {
			receipt.Status = "failed"
			receipt.Error = "device is offline"
			if _, perr := s.store.upsertReceiptDurable(receipt); perr != nil {
				return SendResult{}, perr
			}
			return SendResult{OK: false, Receipt: receipt}, errors.New(receipt.Error)
		}
		om, err := s.store.addOffline(OfflineMessage{ID: uuid.NewString(), DeliveryID: req.DeliveryID, ClientMsgID: req.ClientMsgID, DeviceID: deviceID, ThreadID: req.ThreadID, Workspace: req.Cwd, Text: req.Text, Model: req.Model, Effort: req.Effort, Sandbox: req.Sandbox, ApprovalPolicy: req.ApprovalPolicy, ProviderID: req.ProviderID, Mode: req.Mode, CollaborationMode: req.CollaborationMode, QueueMode: req.QueueMode, Raw: req.Raw, Steer: req.Steer, ExpectedTurnID: req.ExpectedTurnID, Queue: req.Queue, Attachments: append([]DraftFile(nil), req.Attachments...), Status: "queued"})
		if err != nil {
			return SendResult{}, err
		}
		receipt.Status, receipt.RemoteStatus, receipt.OfflineID = "queued", "queued", om.ID
		receipt, err = s.store.upsertReceiptDurable(receipt)
		if err != nil {
			return SendResult{}, err
		}
		s.hub.broadcast("offline", s.store.listOffline(deviceID))
		s.hub.broadcast("delivery", receipt)
		return SendResult{OK: true, Offline: true, Receipt: receipt, ThreadID: req.ThreadID}, nil
	}
	tracked := deliveryReceiptsSupported(dev.cachedInfoMap())
	s.hub.broadcast("delivery", receipt)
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

func remoteDeliveryStatus(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	var walk func(any) string
	walk = func(x any) string {
		switch n := x.(type) {
		case map[string]any:
			if st, ok := n["status"].(string); ok {
				if st == "accepted" || st == "queued" || st == "created" {
					return st
				}
			}
			for _, child := range n {
				if st := walk(child); st != "" {
					return st
				}
			}
		case []any:
			for _, child := range n {
				if st := walk(child); st != "" {
					return st
				}
			}
		}
		return ""
	}
	return walk(v)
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
			"sandboxPolicy": req.turnSandboxPolicy(), "input": input,
		})
		req.applyTurnStartFields(params)
		if req.Model != "" {
			params["model"] = req.Model
		}
		if req.Effort != "" {
			params["effort"] = req.Effort
		}
		if req.CollaborationMode != nil {
			params["collaborationMode"] = req.CollaborationMode
		}
		if req.QueueMode != nil {
			params["queueMode"] = req.QueueMode
		}
		if req.Raw != nil {
			params["raw"] = req.Raw
		}
		if req.Mode == "plan" && req.CollaborationMode == nil {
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

func applyRemoteDeliveryStatus(cur DeliveryReceipt, remoteStatus, threadID, turnID string) DeliveryReceipt {
	cur.RemoteStatus = remoteStatus
	if threadID != "" {
		cur.ThreadID = threadID
	}
	if turnID != "" {
		cur.TurnID = turnID
	}
	switch remoteStatus {
	case "accepted":
		cur.Status = "confirmed"
		cur.Error = ""
	case "created":
		if cur.Kind == "thread-start" {
			cur.Status = "pending"
			cur.RemoteStatus = "created"
			cur.Error = ""
		}
	case "queued":
		cur.Status = "queued"
		cur.Error = ""
	}
	return cur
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
	if remote.ThreadID != "" && cur.ThreadID != "" && remote.ThreadID != cur.ThreadID {
		cur.Error = "回执会话与投递会话不一致，保持未确认"
		cur.UpdatedAt = nowMS()
		saved := s.store.upsertReceipt(cur)
		s.hub.broadcast("receipt", saved)
		return saved
	}
	cur = applyRemoteDeliveryStatus(cur, remote.Status, remote.ThreadID, remote.TurnID)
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

func (s *Server) prepareOfflineDispatch(dev *deviceSession, updated OfflineMessage) (SendRequest, DeliveryReceipt, error) {
	clientMsgID := updated.ClientMsgID
	if clientMsgID == "" {
		clientMsgID = "offline-" + updated.ID
	}
	req := SendRequest{
		ThreadID: updated.ThreadID, Cwd: updated.Workspace, Text: updated.Text,
		Model: updated.Model, Effort: updated.Effort, Sandbox: updated.Sandbox,
		ApprovalPolicy: updated.ApprovalPolicy, ProviderID: updated.ProviderID,
		Mode: updated.Mode, CollaborationMode: updated.CollaborationMode, QueueMode: updated.QueueMode, Raw: updated.Raw,
		Steer: updated.Steer, ExpectedTurnID: updated.ExpectedTurnID, Queue: updated.Queue, Attachments: append([]DraftFile(nil), updated.Attachments...),
		ClientMsgID: clientMsgID, DeliveryID: updated.DeliveryID,
	}
	r, found := dev.store.getReceiptByDelivery(updated.DeliveryID)
	if !found || r.DeliveryID == "" {
		return SendRequest{}, DeliveryReceipt{}, errors.New("offline receipt is missing")
	}
	r.OfflineID = ""
	r.Status = "pending"
	r.Kind = "offline-flush"
	persisted, err := dev.store.upsertReceiptDurable(r)
	if err != nil {
		return SendRequest{}, DeliveryReceipt{}, err
	}
	return req, persisted, nil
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
		updated, ok, claimErr := dev.store.claimOffline(next.ID)
		if claimErr != nil {
			dev.srv.setServerErr(claimErr)
			return
		}
		if !ok {
			continue
		}
		dev.srv.hub.broadcast("offline.queue", dev.store.listOffline(dev.id))

		tracked := deliveryReceiptsSupported(dev.cachedInfoMap())
		req, r, prepErr := dev.srv.prepareOfflineDispatch(dev, updated)
		if prepErr != nil {
			dev.srv.setServerErr(prepErr)
			if failed, ok, ferr := dev.store.updateOfflineDurable(updated.ID, func(m *OfflineMessage) { m.Status = "failed"; m.Error = prepErr.Error() }); ferr == nil && ok && failed.Status == "failed" {
				dev.srv.hub.broadcast("offline.queue", dev.store.listOffline(dev.id))
			}
			return
		}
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
		return OfflineMessage{}, errors.New("offline item not found")
	}
	if cur.Status != "queued" {
		return OfflineMessage{}, errors.New("offline item is already being sent")
	}
	updated, ok, err := s.store.updateOfflineDurable(id, func(m *OfflineMessage) {
		if m.Status == "queued" {
			m.Status = "cancelled"
		}
	})
	if err != nil {
		return OfflineMessage{}, err
	}
	if !ok || updated.Status != "cancelled" {
		return OfflineMessage{}, errors.New("offline item is already being sent")
	}
	if r, found := s.store.getReceiptByDelivery(cur.DeliveryID); found && (r.Status == "queued" || r.Status == "pending") {
		r.Status, r.RemoteStatus, r.Error, r.OfflineID = "cancelled", "", "cancelled", ""
		updatedR, err := s.store.upsertReceiptDurable(r)
		if err != nil {
			return OfflineMessage{}, err
		}
		s.hub.broadcast("delivery", updatedR)
	}
	s.hub.broadcast("offline", s.store.listOffline(cur.DeviceID))
	return updated, nil
}
