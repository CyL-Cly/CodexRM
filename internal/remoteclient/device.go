package remoteclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
)

var (
	errOffline        = errors.New("设备当前离线，操作未发送")
	errDirectRequired = errors.New("文件传输仅支持 P2P 直连")
)

type rpcResult struct {
	result json.RawMessage
	err    error
}

type rpcOptions struct {
	requireDirect bool
	avoidDirect   bool
	timeout       time.Duration
}

type deviceSession struct {
	srv   *Server
	id    string
	store *store

	ctx    context.Context
	cancel context.CancelFunc

	relay  *relayClient
	direct *directManager

	pendingMu sync.Mutex
	pending   map[string]chan rpcResult
	nextID    atomic.Int64

	offlineFlushMu sync.Mutex

	mu           sync.RWMutex
	state        TransportState
	lastError    string
	cachedInfo   map[string]any
	infoAt       time.Time
	infoFetching bool
	closed       bool
	started      bool
}

func newDeviceSession(srv *Server, deviceID string) *deviceSession {
	d := &deviceSession{
		srv:     srv,
		id:      deviceID,
		store:   srv.store,
		pending: map[string]chan rpcResult{},
		state:   TransportState{DeviceID: deviceID, Transport: TransportOffline, Mode: "auto", UpdatedAt: nowMS()},
	}
	d.nextID.Store(time.Now().UnixMilli() % 100000000 * 1000)
	d.relay = newRelayClient(d)
	d.direct = newDirectManager(d)
	return d
}

func (d *deviceSession) device() PairedDevice {
	dev, _ := d.store.getDevice(d.id)
	return dev
}

func (d *deviceSession) infoAndSecrets() (PairedDevice, deviceSecrets, bool) {
	dev, ok := d.store.getDevice(d.id)
	if !ok {
		return PairedDevice{}, deviceSecrets{}, false
	}
	sec, ok := d.store.getSecrets(d.id)
	return dev, sec, ok
}

func (d *deviceSession) infoAndSecretsKey() (deviceSecrets, bool) {
	sec, ok := d.store.getSecrets(d.id)
	return sec, ok
}

func (d *deviceSession) onP2PSignal(sig *protocol.P2PSignal) {
	d.direct.onSignal(sig)
}

func (d *deviceSession) start() {
	d.mu.Lock()
	if d.started || d.closed {
		d.mu.Unlock()
		return
	}
	d.started = true
	ctx, cancel := context.WithCancel(d.srv.ctx)
	d.ctx, d.cancel = ctx, cancel
	d.mu.Unlock()

	d.relay.start(ctx)
	d.direct.start(ctx)
	go d.backgroundTasks(ctx)
	d.recomputeState()
}

func (d *deviceSession) stop() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	cancel := d.cancel
	d.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	d.relay.stop()
	d.direct.stop()
	d.failAllPending(errOffline)
	d.mu.Lock()
	d.state.Transport = TransportOffline
	d.state.Online = false
	d.state.RelayConnected = false
	d.state.SecureReady = false
	d.state.RelayParked = false
	d.state.UpdatedAt = nowMS()
	st := d.state
	d.mu.Unlock()
	d.srv.hub.broadcast("device.status", st)
}

func (d *deviceSession) failAllPending(err error) {
	d.pendingMu.Lock()
	defer d.pendingMu.Unlock()
	for k, ch := range d.pending {
		select {
		case ch <- rpcResult{err: err}:
		default:
		}
		delete(d.pending, k)
	}
}

func (d *deviceSession) currentState() TransportState {
	d.recomputeState()
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.state
}

func (d *deviceSession) setLastError(msg string) {
	d.mu.Lock()
	d.lastError = msg
	d.mu.Unlock()
}

func (d *deviceSession) setRTT(ms int64) {
	d.mu.Lock()
	d.state.RTTMs = ms
	d.mu.Unlock()
}

func (d *deviceSession) recomputeState() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	relayConn, secureReady, agentOnline := d.relay.status()
	parked := d.relay.isParked()
	al := d.direct.active()
	mode, attempts, successes, directReason, detachAt := d.direct.stats()

	prev := d.state
	st := TransportState{
		DeviceID:         d.id,
		RelayConnected:   relayConn,
		SecureReady:      secureReady,
		RelayParked:      parked,
		AgentOnline:      agentOnline || secureReady || (al != nil),
		Mode:             mode,
		Attempts:         attempts,
		DirectSuccesses:  successes,
		LastDirectReason: directReason,
		DetachAt:         detachAt,
		RTTMs:            prev.RTTMs,
		Info:             d.cachedInfo,
	}
	if d.lastError != "" {
		st.LastError = d.lastError
	}
	switch {
	case al != nil:
		if al.isLAN {
			st.Transport = TransportLANDirect
		} else {
			st.Transport = TransportP2PDirect
		}
		st.Online = true
	case secureReady:
		st.Transport = TransportRelay
		st.Online = true
	case relayConn && !parked:
		st.Transport = TransportConnecting
	case !parked:
		// Check if relay is actively trying (started and not closed).
		d.relay.mu.RLock()
		running := !d.relay.closed
		d.relay.mu.RUnlock()
		if running {
			st.Transport = TransportConnecting
		} else {
			st.Transport = TransportOffline
		}
	default:
		st.Transport = TransportOffline
	}
	st.UpdatedAt = nowMS()

	cmpA, cmpB := st, prev
	cmpA.UpdatedAt, cmpB.UpdatedAt = 0, 0
	d.state = st
	d.mu.Unlock()

	if !stateEqual(cmpA, cmpB) {
		d.srv.hub.broadcast("device.status", st)
	}
}

func stateEqual(a, b TransportState) bool {
	// Compare via JSON to include Info map cleanly.
	ba, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return bytes.Equal(ba, bb)
}

func (d *deviceSession) onRelayAuthenticated() {
	d.store.updateDevice(d.id, func(p *PairedDevice) { p.LastConnectedAt = nowMS() })
	d.setLastError("")
	d.recomputeState()
	d.kickInfoRefresh()
	d.direct.kick()
	go d.flushOfflineQueue()
	go d.reconcilePendingReceipts()
}

func (d *deviceSession) onDirectEstablished() {
	d.store.updateDevice(d.id, func(p *PairedDevice) { p.LastConnectedAt = nowMS() })
	d.setLastError("")
	d.recomputeState()
	d.kickInfoRefresh()
	go d.flushOfflineQueue()
	go d.reconcilePendingReceipts()
}

func (d *deviceSession) backgroundTasks(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			d.recomputeState()
			d.probeRTT(ctx)
			d.refreshInfoIfNeeded(ctx)
			st := d.currentState()
			if st.Online {
				d.srv.transfers.watchAndSyncInbox(d)
			}
		}
	}
}

func (d *deviceSession) probeRTT(ctx context.Context) {
	al := d.direct.active()
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	start := time.Now()
	if al != nil {
		_, err := d.callRPC(probeCtx, "codexrm/info", map[string]any{"latencyProbe": true}, rpcOptions{requireDirect: true, timeout: 4 * time.Second})
		if err == nil {
			d.setRTT(time.Since(start).Milliseconds())
		}
		return
	}
	// Measure relay RPC round trip when on relay.
	_, err := d.callRPC(probeCtx, "codexrm/info", nil, rpcOptions{avoidDirect: true, timeout: 4 * time.Second})
	if err == nil {
		d.setRTT(time.Since(start).Milliseconds())
	}
}

func (d *deviceSession) kickInfoRefresh() {
	d.mu.Lock()
	if d.infoFetching {
		d.mu.Unlock()
		return
	}
	d.infoFetching = true
	d.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(d.ctx, 20*time.Second)
		defer cancel()
		d.refreshInfo(ctx)
		d.mu.Lock()
		d.infoFetching = false
		d.mu.Unlock()
	}()
}

func (d *deviceSession) refreshInfoIfNeeded(ctx context.Context) {
	d.mu.RLock()
	need := d.cachedInfo == nil || time.Since(d.infoAt) > 45*time.Second
	d.mu.RUnlock()
	if !need {
		return
	}
	d.kickInfoRefresh()
}

func (d *deviceSession) refreshInfo(ctx context.Context) {
	raw, err := d.callRPC(ctx, "codexrm/info", nil, rpcOptions{timeout: 15 * time.Second})
	if err != nil {
		return
	}
	var info map[string]any
	if json.Unmarshal(raw, &info) != nil || info == nil {
		return
	}
	d.mu.Lock()
	d.cachedInfo = info
	d.infoAt = time.Now()
	d.mu.Unlock()
	d.recomputeState()
}

func (d *deviceSession) cachedInfoMap() map[string]any {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.cachedInfo
}

func isSideEffectingMethod(method string) bool {
	switch method {
	case "turn/start", "turn/steer", "thread/start", "thread/fork", "codexrm/queue/add", "thread/archive", "thread/unarchive", "thread/delete",
		"codexrm/projects/create-paths", "codexrm/projectless/create-paths":
		return true
	}
	return strings.HasPrefix(method, "config/") || strings.HasPrefix(method, "codexrm/provider/save") || strings.HasPrefix(method, "codexrm/provider/delete")
}

func (d *deviceSession) callRPC(ctx context.Context, method string, params any, opts rpcOptions) (json.RawMessage, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	timeout := opts.timeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	idNum := d.nextID.Add(1)
	idBytes := strconv.FormatInt(idNum, 10)
	key := idBytes
	streamID := fmt.Sprintf("s-%d", idNum)

	msg := map[string]any{"id": idNum}
	if method != "" {
		msg["method"] = method
	}
	if params != nil {
		msg["params"] = params
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}

	ch := make(chan rpcResult, 1)
	d.pendingMu.Lock()
	d.pending[key] = ch
	d.pendingMu.Unlock()
	defer func() {
		d.pendingMu.Lock()
		delete(d.pending, key)
		d.pendingMu.Unlock()
	}()

	inner := protocol.Envelope{Type: protocol.TypeClientMessage, StreamID: streamID, Message: payload}
	sent, sendErr := d.writePayload(method, inner, opts)
	if !sent {
		if sendErr != nil {
			return nil, sendErr
		}
		return nil, errOffline
	}

	select {
	case res := <-ch:
		return res.result, res.err
	case <-callCtx.Done():
		// Timed out after writing to transport: outcome is ambiguous for side effects.
		if isSideEffectingMethod(method) {
			return nil, &rpcError{Code: RPCOutcomeUnknownCode, Message: "请求超时，投递结果无法确认"}
		}
		return nil, callCtx.Err()
	case <-d.ctx.Done():
		if isSideEffectingMethod(method) {
			return nil, &rpcError{Code: RPCOutcomeUnknownCode, Message: "连接关闭，投递结果无法确认"}
		}
		return nil, errOffline
	}
}

// writePayload returns sent=true only when the frame was accepted by a transport writer.
func (d *deviceSession) writePayload(method string, inner protocol.Envelope, opts rpcOptions) (bool, error) {
	al := d.direct.active()
	useDirect := al != nil && !opts.avoidDirect
	if opts.requireDirect {
		if al == nil {
			return false, errDirectRequired
		}
		b, _ := jsonMarshalNoEscape(inner)
		if err := al.write(b); err != nil {
			d.direct.clearLink(al, "write_failed")
			return false, errDirectRequired
		}
		return true, nil
	}

	if useDirect && al != nil {
		b, _ := jsonMarshalNoEscape(inner)
		if err := al.write(b); err == nil {
			return true, nil
		} else {
			d.direct.clearLink(al, "write_failed")
			// Never fall back and auto-resend side-effecting calls after a write failure.
			if isSideEffectingMethod(method) {
				return false, &rpcError{Code: RPCOutcomeUnknownCode, Message: "直连发送中断，投递结果无法确认"}
			}
		}
	}

	err := d.relay.sendInner(inner)
	if err != nil {
		return false, err
	}
	return true, nil
}

func (d *deviceSession) respond(id json.RawMessage, result any, rpcErr *rpcError) error {
	msg := map[string]json.RawMessage{"id": id}
	if rpcErr != nil {
		msg["error"] = rawJSON(rpcErr)
	} else if result != nil {
		msg["result"] = rawJSON(result)
	} else {
		msg["result"] = json.RawMessage("null")
	}
	payload := rawJSON(msg)
	inner := protocol.Envelope{Type: protocol.TypeClientMessage, StreamID: "r-" + newLocalID()[:8], Message: payload}
	if al := d.direct.active(); al != nil {
		b, _ := jsonMarshalNoEscape(inner)
		if err := al.write(b); err == nil {
			return nil
		}
		d.direct.clearLink(al, "write_failed")
	}
	return d.relay.sendInner(inner)
}

func (d *deviceSession) onInnerEnvelope(env protocol.Envelope) {
	var head struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(env.Message, &head) != nil {
		return
	}
	if head.Method != "" {
		d.srv.handleAgentNotification(d, env.Message, head.ID, head.Method, head.Params)
		return
	}
	if len(head.ID) == 0 {
		return
	}
	key := string(bytes.TrimSpace(head.ID))
	d.pendingMu.Lock()
	ch := d.pending[key]
	d.pendingMu.Unlock()
	if ch == nil {
		return
	}
	if len(head.Error) > 0 {
		var re rpcError
		if json.Unmarshal(head.Error, &re) != nil {
			re = rpcError{Code: -32000, Message: string(head.Error)}
		}
		ch <- rpcResult{err: &re}
	} else {
		ch <- rpcResult{result: head.Result}
	}
}

func (d *deviceSession) onRelayError(env protocol.Envelope) {
	// Relay-level error envelope (e.g. oversized response). Correlate via StreamID
	// only if a pending request used it; otherwise surface status event.
	if env.StreamID != "" && strings.HasPrefix(env.StreamID, "s-") {
		idPart := strings.TrimPrefix(env.StreamID, "s-")
		d.pendingMu.Lock()
		ch := d.pending[idPart]
		d.pendingMu.Unlock()
		if ch != nil {
			ch <- rpcResult{err: &rpcError{Code: -32000, Message: env.Error}}
		}
	}
}
