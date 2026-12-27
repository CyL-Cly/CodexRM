package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/protocol"
)

const (
	threadConflictMessage    = "该会话正被电脑端 Codex 桌面应用占用（存在活跃写入者）。请先在桌面端关闭或切换该会话后重试，或新建会话继续。"
	threadConflictRetryDelay = 250 * time.Millisecond
	threadConflictMaxDetail  = 180
)

// isThreadStoreConflict reports explicit writer-lock rejections from Codex.
// OutcomeUnknown is never a conflict: the request may already have been applied.
func isThreadStoreConflict(err error) bool {
	if err == nil {
		return false
	}
	var unknown *appserver.OutcomeUnknown
	if errors.As(err, &unknown) {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "thread-store conflict") || strings.Contains(msg, "active writer")
}

// Only attach and read-only RPCs may be retried after an explicit conflict reply.
// Side-effecting calls such as turn/start and turn/steer are never replayed here.
func canRetryThreadConflict(method string) bool {
	switch method {
	case "thread/resume", "thread/read", "thread/turns/list", "thread/list", "thread/loaded/list":
		return true
	default:
		return false
	}
}

// Keep returning an *appserver.RPCError (not OutcomeUnknown) so clients keep the
// JSON-RPC {code, message, data} shape and know the request was not executed.
// The underlying detail retains "active writer" for Web/Android read-only fallback
// and the close-desktop recovery flow.
func threadConflictRPCError(err error) *appserver.RPCError {
	code := -32000
	var data json.RawMessage
	var original *appserver.RPCError
	if errors.As(err, &original) {
		if original.Code != 0 && original.Code != protocol.RPCOutcomeUnknownCode {
			code = original.Code
		}
		if len(original.Data) > 0 && json.Valid(original.Data) {
			data = original.Data
		}
	}
	detail := strings.Join(strings.Fields(err.Error()), " ")
	if runes := []rune(detail); len(runes) > threadConflictMaxDetail {
		detail = string(runes[:threadConflictMaxDetail]) + "…"
	}
	message := threadConflictMessage
	if detail != "" {
		message += "（原始错误：" + detail + "）"
	}
	return &appserver.RPCError{Code: code, Message: message, Data: data}
}

func asThreadConflictError(err error) error {
	if !isThreadStoreConflict(err) {
		return err
	}
	var rpcErr *appserver.RPCError
	if errors.As(err, &rpcErr) && strings.HasPrefix(rpcErr.Message, threadConflictMessage) {
		return err
	}
	log.Printf("thread-store conflict: %v", err)
	return threadConflictRPCError(err)
}

func callWithThreadConflictRetry(ctx context.Context, method string, call func(context.Context) (json.RawMessage, error)) (json.RawMessage, error) {
	raw, err := call(ctx)
	if err == nil {
		return raw, nil
	}
	if isThreadStoreConflict(err) && canRetryThreadConflict(method) {
		log.Printf("thread-store conflict on %s, retrying once after %s", method, threadConflictRetryDelay)
		timer := time.NewTimer(threadConflictRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		raw, err = call(ctx)
	}
	return raw, asThreadConflictError(err)
}
