package remoteclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/release"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/gorilla/websocket"
)

func versionString() string { return release.VersionName }

func jsonMarshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

type relayClient struct {
	dev *deviceSession

	mu          sync.RWMutex
	conn        *websocket.Conn
	ch          *securechannel.Channel
	secureReady bool
	connected   bool
	agentOnline bool
	parked      bool
	closed      bool
	cancel      context.CancelFunc
	wake        chan struct{}

	writeMu sync.Mutex
}

func newRelayClient(dev *deviceSession) *relayClient {
	return &relayClient{dev: dev, wake: make(chan struct{}, 1)}
}

func (r *relayClient) start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	r.mu.Lock()
	r.cancel = cancel
	r.mu.Unlock()
	go r.loop(ctx)
}

func (r *relayClient) kick() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *relayClient) setParkedState(parked bool) (bool, *websocket.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.parked == parked {
		return false, nil
	}
	r.parked = parked
	conn := r.conn
	if parked {
		r.connected = false
		r.secureReady = false
		r.ch = nil
	}
	return true, conn
}

func (r *relayClient) setParked(parked bool) {
	changed, conn := r.setParkedState(parked)
	if !changed {
		return
	}
	if parked && conn != nil {
		_ = conn.Close()
	}
	r.kick()
	r.dev.recomputeState()
}

func (r *relayClient) isParked() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.parked
}

func (r *relayClient) stop() {
	r.mu.Lock()
	r.closed = true
	cancel := r.cancel
	conn := r.conn
	r.connected = false
	r.secureReady = false
	r.ch = nil
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
}

func (r *relayClient) status() (connected, secureReady, agentOnline bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.connected, r.secureReady, r.agentOnline
}

func (r *relayClient) loop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		r.mu.RLock()
		parked, closed := r.parked, r.closed
		r.mu.RUnlock()
		if parked || closed {
			select {
			case <-ctx.Done():
				return
			case <-r.wake:
			}
			backoff = time.Second
			continue
		}
		err := r.session(ctx)
		if ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		wasParked := r.parked
		r.mu.Unlock()
		if wasParked {
			continue
		}
		r.dev.setLastError(safeClientError(err))
		r.dev.recomputeState()
		// Backoff with +/-20% jitter, interruptible by unpark/kick.
		jitter := time.Duration(float64(backoff) * (0.8 + 0.4*rand.Float64()))
		timer := time.NewTimer(jitter)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-r.wake:
			timer.Stop()
			backoff = time.Second
		case <-timer.C:
			backoff *= 2
			if backoff > 15*time.Second {
				backoff = 15 * time.Second
			}
		}
	}
}

func safeClientError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	// Never surface peer IP addresses or local socket endpoints in user-facing status.
	for _, bad := range []string{"dial tcp ", "dial udp ", "read tcp ", "write tcp "} {
		if i := indexFold(msg, bad); i >= 0 {
			return "网络连接失败"
		}
	}
	if len(msg) > 160 {
		msg = msg[:160]
	}
	return msg
}

func indexFold(s, sub string) int {
	return bytes.Index([]byte(lowerASCII(s)), []byte(sub))
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func (r *relayClient) setAgentOnline(online bool) bool {
	r.mu.Lock()
	wasOnline := r.agentOnline
	r.agentOnline = online
	transitionedOnline := online && !wasOnline
	if !online || transitionedOnline {
		r.secureReady = false
		r.ch = nil
	}
	r.mu.Unlock()
	if !online {
		r.dev.failAllPending(errOffline)
	}
	r.dev.recomputeState()
	return transitionedOnline
}

func (r *relayClient) renegotiateNoise(ctx context.Context, conn *websocket.Conn, d PairedDevice, sec deviceSecrets) (*securechannel.Channel, error) {
	key, ok := secureKeyOf(sec.Key)
	if !ok {
		return nil, errors.New("device credentials missing")
	}
	h, err := securechannel.Handshake(true, d.ClientID, "", key)
	if err != nil {
		return nil, err
	}
	hello, _, _, err := h.WriteMessage(nil, nil)
	if err != nil {
		return nil, err
	}
	if err := r.writeEnvelope(protocol.Envelope{Type: protocol.TypeSecure, Secure: &protocol.SecureFrame{Step: protocol.SecureHello, Data: hello}}); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(15 * time.Second)
	_ = conn.SetReadDeadline(deadline)
	defer conn.SetReadDeadline(time.Time{})
	var ch *securechannel.Channel
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var env protocol.Envelope
		if err := conn.ReadJSON(&env); err != nil {
			return nil, errors.New("secure channel renegotiation interrupted")
		}
		switch env.Type {
		case protocol.TypePing:
			if err := r.writeEnvelope(protocol.Envelope{Type: protocol.TypePong, PingID: env.PingID}); err != nil {
				return nil, err
			}
		case protocol.TypeWelcome, protocol.TypeAgentStatus:
			if env.Status != "connected" {
				r.setAgentOnline(false)
				return nil, errOffline
			}
		case protocol.TypeSecure:
			f := env.Secure
			if f == nil {
				continue
			}
			switch f.Step {
			case protocol.SecureReply:
				if ch != nil {
					continue
				}
				_, up, down, rerr := h.ReadMessage(nil, f.Data)
				if rerr != nil {
					return nil, errors.New("secure channel authentication failed")
				}
				ch = securechannel.InitiatorChannel(up, down)
				sealed, serr := ch.Seal([]byte("ready"))
				if serr != nil {
					return nil, serr
				}
				if serr = r.writeEnvelope(protocol.Envelope{Type: protocol.TypeSecure, Secure: &protocol.SecureFrame{Step: protocol.SecureConfirm, Data: sealed}}); serr != nil {
					return nil, serr
				}
			case protocol.SecureConfirm:
				if ch == nil {
					continue
				}
				plain, oerr := ch.Open(f.Data)
				if oerr != nil || string(plain) != "ready" {
					return nil, errors.New("secure channel confirmation failed")
				}
				return ch, nil
			}
		}
	}
}

func (r *relayClient) session(ctx context.Context) error {
	dev := r.dev
	d, sec, ok := dev.infoAndSecrets()
	if !ok {
		return errors.New("device credentials missing")
	}
	conn, _, err := dialRelayWS(ctx, d.Server, sec.Token)
	if err != nil {
		return errors.New("无法连接中继服务器")
	}
	defer conn.Close()
	conn.SetReadLimit(protocol.MaxEnvelopeSize)

	sessCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { <-sessCtx.Done(); _ = conn.Close() }()

	r.mu.Lock()
	r.conn = conn
	r.connected = true
	r.secureReady = false
	r.ch = nil
	r.agentOnline = false
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		if r.conn == conn {
			r.conn = nil
			r.connected = false
			r.secureReady = false
			r.ch = nil
			r.agentOnline = false
		}
		r.mu.Unlock()
		dev.recomputeState()
	}()
	dev.recomputeState()

	var ch *securechannel.Channel
	if d.Secure {
		key, ok := secureKeyOf(sec.Key)
		if !ok {
			return errors.New("设备安全密钥无效")
		}
		h, err := securechannel.Handshake(true, d.ClientID, "", key)
		if err != nil {
			return err
		}
		hello, _, _, err := h.WriteMessage(nil, nil)
		if err != nil {
			return err
		}
		// Handshake phase (bounded 15s), single reader goroutine.
		// Starts SecureHello on welcome/agent_status with status == "connected"
		// (matching web/secure-relay.js so relay routes hello to online agent).
		hsDeadline := time.Now().Add(15 * time.Second)
		helloSent := false
		sendHello := func() error {
			if helloSent {
				return nil
			}
			helloSent = true
			return r.writeEnvelope(protocol.Envelope{Type: protocol.TypeSecure, Secure: &protocol.SecureFrame{Step: protocol.SecureHello, Data: hello}})
		}
		_ = conn.SetReadDeadline(hsDeadline)
		established := false
		for !established {
			if err := sessCtx.Err(); err != nil {
				return err
			}
			if time.Now().After(hsDeadline) {
				return errors.New("安全通道握手超时")
			}
			var env protocol.Envelope
			if err := conn.ReadJSON(&env); err != nil {
				return errors.New("安全通道握手中断")
			}
			switch env.Type {
			case protocol.TypePing:
				_ = r.writeEnvelope(protocol.Envelope{Type: protocol.TypePong, PingID: env.PingID})
			case protocol.TypeWelcome, protocol.TypeAgentStatus:
				online := env.Status == "connected"
				r.setAgentOnline(online)
				if online {
					if err := sendHello(); err != nil {
						return err
					}
				} else if helloSent {
					// Agent offline after handshake started: reconnect cleanly.
					return errors.New("电脑 Agent 已离线")
				}
			case protocol.TypeSecure:
				f := env.Secure
				if f == nil {
					continue
				}
				switch f.Step {
				case protocol.SecureReply:
					if ch != nil {
						continue
					}
					_, up, down, err := h.ReadMessage(nil, f.Data)
					if err != nil {
						return errors.New("安全通道身份验证失败")
					}
					ch = securechannel.InitiatorChannel(up, down)
					sealed, err := ch.Seal([]byte("ready"))
					if err != nil {
						return err
					}
					if err := r.writeEnvelope(protocol.Envelope{Type: protocol.TypeSecure, Secure: &protocol.SecureFrame{Step: protocol.SecureConfirm, Data: sealed}}); err != nil {
						return err
					}
				case protocol.SecureConfirm:
					if ch == nil {
						continue
					}
					plain, err := ch.Open(f.Data)
					if err != nil || string(plain) != "ready" {
						return errors.New("安全通道确认失败")
					}
					established = true
				}
			}
		}
		_ = conn.SetReadDeadline(time.Time{})
		r.mu.Lock()
		r.ch = ch
		r.secureReady = true
		r.agentOnline = true
		r.mu.Unlock()
	} else {
		r.mu.Lock()
		r.secureReady = true
		r.agentOnline = true
		r.mu.Unlock()
	}

	dev.onRelayAuthenticated()
	dev.recomputeState()

	// Keepalive ping ticker (server also sends WS pings every 30s; our read loop
	// responds via gorilla ping handler, and we extend deadlines on activity).
	donePing := make(chan struct{})
	defer close(donePing)
	go func() {
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-donePing:
				return
			case <-t.C:
				r.writeMu.Lock()
				_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
				r.writeMu.Unlock()
			}
		}
	}()

	for {
		_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		var env protocol.Envelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		switch env.Type {
		case protocol.TypePing:
			_ = r.writeEnvelope(protocol.Envelope{Type: protocol.TypePong, PingID: env.PingID})
		case protocol.TypePong:
			continue
		case protocol.TypeWelcome, protocol.TypeAgentStatus:
			online := env.Status == "connected"
			transitionedOnline := r.setAgentOnline(online)
			if online && transitionedOnline && d.Secure {
				fresh, herr := r.renegotiateNoise(sessCtx, conn, d, sec)
				if herr != nil {
					return herr
				}
				r.mu.Lock()
				r.ch = fresh
				r.secureReady = true
				r.agentOnline = true
				r.mu.Unlock()
				dev.onRelayAuthenticated()
			}
			dev.recomputeState()
		case protocol.TypeP2P:
			if env.P2P != nil {
				dev.onP2PSignal(env.P2P)
			}
		case protocol.TypeSecure:
			f := env.Secure
			r.mu.RLock()
			activeCh := r.ch
			r.mu.RUnlock()
			if f == nil || f.Step != protocol.SecureData || activeCh == nil {
				continue
			}
			plain, err := activeCh.Open(f.Data)
			if err != nil {
				return errors.New("安全通道解密失败")
			}
			var inner protocol.Envelope
			if json.Unmarshal(plain, &inner) == nil {
				dev.onInnerEnvelope(inner)
			}
		case protocol.TypeServerMessage:
			if !d.Secure {
				dev.onInnerEnvelope(env)
			}
		case protocol.TypeError:
			dev.onRelayError(env)
		}
	}
}

func (r *relayClient) writeEnvelope(env protocol.Envelope) error {
	r.mu.RLock()
	conn := r.conn
	r.mu.RUnlock()
	if conn == nil {
		return errOffline
	}
	b, err := jsonMarshalNoEscape(env)
	if err != nil {
		return err
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return conn.WriteMessage(websocket.TextMessage, b)
}

func (r *relayClient) sendInner(inner protocol.Envelope) error {
	r.mu.RLock()
	ch, ready, parked := r.ch, r.secureReady, r.parked
	r.mu.RUnlock()
	if !ready || parked {
		return errOffline
	}
	inner.Type = protocol.TypeClientMessage
	if r.dev.device().Secure {
		if ch == nil {
			return errOffline
		}
		b, err := jsonMarshalNoEscape(inner)
		if err != nil {
			return err
		}
		r.writeMu.Lock()
		defer r.writeMu.Unlock()
		r.mu.RLock()
		stillCh := r.ch
		stillReady := r.secureReady
		conn := r.conn
		r.mu.RUnlock()
		if !stillReady || stillCh != ch || conn == nil {
			return errOffline
		}
		sealed, err := ch.Seal(b)
		if err != nil {
			return err
		}
		frame, err := jsonMarshalNoEscape(protocol.Envelope{Type: protocol.TypeSecure, Secure: &protocol.SecureFrame{Step: protocol.SecureData, Data: sealed}})
		if err != nil {
			return err
		}
		_ = conn.SetWriteDeadline(time.Now().Add(20 * time.Second))
		if err := conn.WriteMessage(websocket.TextMessage, frame); err != nil {
			return &rpcError{Code: RPCOutcomeUnknownCode, Message: "发送过程中连接断开，投递结果无法确认"}
		}
		return nil
	}
	b, err := jsonMarshalNoEscape(inner)
	if err != nil {
		return err
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.mu.RLock()
	conn := r.conn
	r.mu.RUnlock()
	if conn == nil {
		return errOffline
	}
	_ = conn.SetWriteDeadline(time.Now().Add(20 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
		return &rpcError{Code: RPCOutcomeUnknownCode, Message: "发送过程中连接断开，投递结果无法确认"}
	}
	return nil
}
