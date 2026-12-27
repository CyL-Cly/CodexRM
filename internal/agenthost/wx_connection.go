package agenthost

import (
	"context"
	"errors"
	"time"

	"github.com/CyL-Cly/CodexRM/agent"
	"github.com/CyL-Cly/CodexRM/internal/clientconfig"
)

// SetWXLocalRelay configures a same-host relay before Run. It can keep existing
// robot authorizations usable while the main connection uses a different relay.
func (h *Host) SetWXLocalRelay(raw string) error {
	relay, err := clientconfig.ServerURL(raw)
	if err != nil {
		return err
	}
	if !wxLocalRelay(relay) {
		return errors.New("微信机器人中继必须是本机的私有 IP 地址")
	}
	h.wxLocalServer = relay
	return nil
}

func (h *Host) runWXConnection(ctx context.Context, version uint64, relay, key string) {
	cfg := h.base
	h.mu.Lock()
	selected := h.config
	h.mu.Unlock()
	cfg = withLocalSettings(cfg, selected)
	cfg.ServerURL, cfg.EnrollmentKey = relay, key
	cfg.CheckForUpdate = nil
	cfg.NoAutoPair = true
	cfg.SecureRelay = false // Compatibility with the separate same-host robot relay.

	var a *agent.Agent
	loop := &connectionRetryLoop{
		label: "WeChat relay",
		now:   h.retryNow,
		sleep: h.retrySleep,
		logf:  h.retryLogf,
		onRetry: func(error, time.Time) {
			h.mu.Lock()
			defer h.mu.Unlock()
			// WX retries never touch main-connection status fields.
			if a != nil && h.wxActive == a && h.wxActiveVersion == version {
				h.wxActive, h.wxActiveCtx, h.wxActiveVersion = nil, nil, 0
			}
		},
	}
	prevReady := cfg.OnReady
	cfg.OnReady = func() {
		loop.healthy()
		if prevReady != nil {
			prevReady()
		}
	}
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if a != nil && h.wxActive == a {
			h.wxActive, h.wxActiveCtx, h.wxActiveVersion = nil, nil, 0
		}
	}()
	loop.run(ctx, func(runCtx context.Context) error {
		if a == nil {
			created, err := agent.NewForServer(cfg)
			if err != nil {
				return err
			}
			a = created
		}
		h.mu.Lock()
		if runCtx.Err() != nil || h.version != version {
			h.mu.Unlock()
			return errRetryLoopStop
		}
		h.wxActive, h.wxActiveCtx, h.wxActiveVersion = a, runCtx, version
		h.mu.Unlock()
		return a.Run(runCtx)
	})
}

func (h *Host) currentWX(ctx context.Context) (*agent.Agent, context.Context, func(), error) {
	h.mu.Lock()
	if h.wxLocalServer == "" || h.wxLocalServer == h.config.Server {
		h.mu.Unlock()
		return h.current(ctx)
	}
	defer h.mu.Unlock()
	if h.wxActive == nil || h.wxActiveVersion != h.version || h.wxActiveCtx.Err() != nil {
		return nil, nil, nil, errors.New("微信机器人尚未连接到本机中继，请稍后重试")
	}
	requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	stop := context.AfterFunc(h.wxActiveCtx, cancel)
	return h.wxActive, requestCtx, func() { stop(); cancel() }, nil
}

func (h *Host) waitWXAgent(ctx context.Context) (*agent.Agent, context.Context, func(), error) {
	for {
		a, requestCtx, done, err := h.currentWX(ctx)
		if err == nil {
			return a, requestCtx, done, nil
		}
		select {
		case <-ctx.Done():
			return nil, nil, nil, err
		case <-time.After(300 * time.Millisecond):
		}
	}
}
