package agent

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/protocol"
)

// Keep only routing metadata, never message content or the full RPC response.
// A separate slot for thread/start prevents an empty thread from counting as delivery.
type deliveryReceipt struct {
	Status   string `json:"status"`
	ThreadID string `json:"threadId,omitempty"`
	TurnID   string `json:"turnId,omitempty"`
}

type deliveryClaim struct {
	path, method, threadID string
}

var receiptCleanup struct {
	sync.Mutex
	next time.Time
}

func pruneReceipts(dir string) {
	receiptCleanup.Lock()
	defer receiptCleanup.Unlock()
	now := time.Now()
	if now.Before(receiptCleanup.next) {
		return
	}
	receiptCleanup.next = now.Add(24 * time.Hour)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".receipt") {
			continue
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) > 30*24*time.Hour {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func (a *Agent) deliveryPath(owner string, value any, create bool) (string, error) {
	id, _ := value.(string)
	if a.cfg.DataDir == "" || owner == "" || len(id) < 1 || len(id) > 128 {
		return "", errors.New("无效的消息回执标识")
	}
	key := sha256.Sum256(mustJSON([]any{owner, id, create}))
	return filepath.Join(a.cfg.DataDir, "delivery", fmt.Sprintf("%x.receipt", key)), nil
}

func (a *Agent) claimDelivery(owner, method string, params map[string]any, hasID bool) (*deliveryClaim, error) {
	if !hasID || (method != "turn/start" && method != "turn/steer" && method != "codexrm/queue/add" && method != "thread/start") {
		return nil, errors.New("此操作不支持消息回执")
	}
	path, err := a.deliveryPath(owner, params["codexrmDeliveryId"], method == "thread/start")
	delete(params, "codexrmDeliveryId")
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, errors.New("电脑无法保存消息回执，未发送")
	}
	pruneReceipts(dir)
	// Reserve before dispatch. An empty or incomplete file after a crash is
	// deliberately ambiguous: never start another turn for that ID.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil, &appserver.OutcomeUnknown{Cause: errors.New("该消息已提交，请查询回执")}
	}
	if err != nil {
		return nil, errors.New("电脑无法保存消息回执，未发送")
	}
	syncErr := file.Sync()
	if err := file.Close(); err != nil || syncErr != nil {
		_ = os.Remove(path)
		return nil, errors.New("电脑无法保存消息回执，未发送")
	}
	thread, _ := params["threadId"].(string)
	return &deliveryClaim{path, method, thread}, nil
}

func (d *deliveryClaim) finish(raw json.RawMessage, err error) {
	if err != nil {
		var unknown *appserver.OutcomeUnknown
		var rpcErr *appserver.RPCError
		if !errors.As(err, &unknown) && !(errors.As(err, &rpcErr) && rpcErr.Code == protocol.RPCOutcomeUnknownCode) {
			_ = os.Remove(d.path)
		}
		return
	}
	var result struct {
		Thread, Turn struct{ ID string }
		TurnID       string
	}
	if json.Unmarshal(raw, &result) != nil {
		return
	}
	receipt := deliveryReceipt{ThreadID: d.threadID, Status: "accepted", TurnID: result.TurnID}
	switch d.method {
	case "thread/start":
		receipt.Status, receipt.ThreadID = "created", result.Thread.ID
	case "codexrm/queue/add":
		receipt.Status = "queued"
	case "turn/start":
		receipt.TurnID = result.Turn.ID
	}
	if receipt.ThreadID == "" {
		return
	}
	// Failure here must not turn a successful submission into a retryable
	// error. The reservation remains even if the receipt cannot be updated.
	file, err := os.OpenFile(d.path, os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer file.Close()
	if _, err = file.Write(mustJSON(receipt)); err == nil {
		_ = file.Sync()
	}
}

func (a *Agent) deliveryStatus(owner string, params map[string]any) (deliveryReceipt, error) {
	unknown := deliveryReceipt{Status: "unknown"}
	for _, create := range []bool{false, true} {
		path, err := a.deliveryPath(owner, params["id"], create)
		if err != nil {
			return unknown, err
		}
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var receipt deliveryReceipt
		if err != nil || json.Unmarshal(raw, &receipt) != nil {
			return deliveryReceipt{Status: "pending"}, nil
		}
		if thread, _ := params["threadId"].(string); thread != "" && thread != receipt.ThreadID {
			return unknown, nil
		}
		return receipt, nil
	}
	return unknown, nil
}
