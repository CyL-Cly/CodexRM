package remoteclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/clientconfig"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// PairingData mirrors Android PairingLink.PairingData.
type PairingData struct {
	Server            string `json:"server"`
	Code              string `json:"code"`
	RequiresCleartext bool   `json:"requiresCleartextWarning"`
	Kind              string `json:"kind"` // secure, manual
}

func normalizeServerURL(raw string) (string, error) {
	input := strings.TrimSpace(raw)
	if input == "" {
		return "", errors.New("请输入服务器地址")
	}
	if !strings.Contains(input, "://") {
		input = "https://" + input
	}
	u, err := url.Parse(input)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("服务器地址无效：仅支持 http 或 https，且不能包含凭据、查询或锚点")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}

func queryParam(raw, name string) (string, error) {
	if raw == "" {
		return "", nil
	}
	for _, part := range strings.Split(raw, "&") {
		i := strings.IndexByte(part, '=')
		if i < 0 || part[:i] != name {
			continue
		}
		v, err := url.QueryUnescape(strings.ReplaceAll(part[i+1:], "+", "%20"))
		if err != nil {
			return "", errors.New("配对参数编码无效")
		}
		v = strings.TrimSpace(v)
		if v == "" || len(v) > 512 {
			return "", errors.New("配对码无效")
		}
		return v, nil
	}
	return "", nil
}

// ParsePairingInput matches Android PairingLink.kt for links, codexrm:// deep links,
// rm2 secure codes, and manual short codes (+ fallback relay server URL).
func ParsePairingInput(raw, fallbackServer string) (PairingData, error) {
	input := strings.TrimSpace(raw)
	if input == "" || len(input) > 4096 {
		return PairingData{}, errors.New("配对码为空或过长")
	}
	kindOf := func(code string) string {
		if strings.HasPrefix(code, securechannel.CodePrefix+".") {
			return "secure"
		}
		return "manual"
	}
	if !strings.Contains(input, "://") {
		if strings.ContainsAny(input, " \t\r\n\v\f") {
			return PairingData{}, errors.New("配对码不能包含空白字符")
		}
		server := clientconfig.DefaultRelayServer
		var err error
		if strings.TrimSpace(fallbackServer) != "" {
			server, err = normalizeServerURL(fallbackServer)
			if err != nil {
				return PairingData{}, err
			}
		}
		return PairingData{Server: server, Code: input, Kind: kindOf(input), RequiresCleartext: strings.HasPrefix(strings.ToLower(server), "http://")}, nil
	}
	u, err := url.Parse(input)
	if err != nil {
		return PairingData{}, errors.New("配对链接格式无效")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.User != nil {
			return PairingData{}, errors.New("配对链接不能包含用户名或密码")
		}
		code, err := queryParam(u.Fragment, "pair")
		if err != nil {
			return PairingData{}, err
		}
		if code == "" {
			code, err = queryParam(u.RawQuery, "pair")
			if err != nil {
				return PairingData{}, err
			}
		}
		if code == "" {
			return PairingData{}, errors.New("链接中没有 pair 配对码")
		}
		clean := &url.URL{Scheme: strings.ToLower(u.Scheme), Host: u.Host, Path: strings.TrimRight(u.EscapedPath(), "/")}
		server, err := normalizeServerURL(clean.String())
		if err != nil {
			return PairingData{}, err
		}
		return PairingData{Server: server, Code: code, Kind: kindOf(code), RequiresCleartext: u.Scheme == "http"}, nil
	case "codexrm":
		code, err := queryParam(u.RawQuery, "code")
		if err != nil {
			return PairingData{}, err
		}
		if code == "" {
			code, err = queryParam(u.RawQuery, "pair")
			if err != nil {
				return PairingData{}, err
			}
		}
		if code == "" {
			return PairingData{}, errors.New("链接中没有配对码")
		}
		serverRaw, err := queryParam(u.RawQuery, "server")
		if err != nil {
			return PairingData{}, err
		}
		if serverRaw == "" {
			serverRaw = fallbackServer
		}
		if strings.TrimSpace(serverRaw) == "" {
			serverRaw = clientconfig.DefaultRelayServer
		}
		server, err := normalizeServerURL(serverRaw)
		if err != nil {
			return PairingData{}, err
		}
		return PairingData{Server: server, Code: code, Kind: kindOf(code), RequiresCleartext: strings.HasPrefix(strings.ToLower(server), "http://")}, nil
	default:
		return PairingData{}, errors.New("仅支持 http(s) 或 codexrm 配对链接")
	}
}

type pairOutcome struct {
	Server    string
	Claim     protocol.PairClaimResponse
	Secure    bool
	DeviceKey []byte
}

// claimPairing performs the HTTP claim/route exchange and, for secure rm2
// invitations, the Noise NNpsk0 pairing handshake against the real agent.
func claimPairing(ctx context.Context, data PairingData, clientName string) (*pairOutcome, error) {
	if data.Server == "" {
		return nil, errors.New("请输入中继服务器地址，或使用包含服务器地址的完整配对链接")
	}
	server, err := normalizeServerURL(data.Server)
	if err != nil {
		return nil, err
	}
	data.Server = server
	if clientName == "" {
		clientName = "CodexRM Windows"
	}
	httpc := &http.Client{Timeout: 20 * time.Second}

	if data.Kind == "secure" {
		route, inviteKey, err := securechannel.ParsePairingCode(data.Code)
		if err != nil {
			return nil, errors.New("安全配对码格式无效，请在电脑 Agent 上重新生成")
		}
		body, _ := json.Marshal(protocol.SecurePairClaimRequest{Route: route, ClientName: clientName, DeviceType: "desktop"})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server+"/api/v2/client/route", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpc.Do(req)
		if err != nil {
			return nil, fmt.Errorf("无法连接中继服务器: %w", err)
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("配对失败 (%d): %s", resp.StatusCode, claimErrorMessage(b))
		}
		var claim protocol.PairClaimResponse
		if json.Unmarshal(b, &claim) != nil || !securechannel.ValidClient(claim.ClientID) || claim.Token == "" {
			return nil, errors.New("中继返回的配对凭据无效")
		}
		sessionKey, err := securePairHandshake(ctx, server, claim.ClientID, claim.Token, route, inviteKey)
		if err != nil {
			// Revoke the half-claimed token best-effort so it cannot linger on the relay.
			revokeTokenBestEffort(server, claim.Token)
			return nil, err
		}
		return &pairOutcome{Server: server, Claim: claim, Secure: true, DeviceKey: sessionKey}, nil
	}

	body, _ := json.Marshal(protocol.PairClaimRequest{Code: data.Code, ClientName: clientName, DeviceType: "desktop"})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server+"/api/v1/client/claim", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接中继服务器: %w", err)
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("配对失败 (%d): %s", resp.StatusCode, claimErrorMessage(b))
	}
	var claim protocol.PairClaimResponse
	if json.Unmarshal(b, &claim) != nil || claim.ClientID == "" || claim.Token == "" {
		return nil, errors.New("中继返回的配对凭据无效")
	}
	return &pairOutcome{Server: server, Claim: claim, Secure: false}, nil
}

func claimErrorMessage(b []byte) string {
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &e) == nil {
		if e.Message != "" {
			return e.Message
		}
		if e.Error != "" {
			return e.Error
		}
	}
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func revokeTokenBestEffort(server, token string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server+"/api/v1/client/revoke", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func dialRelayWS(ctx context.Context, server, token string) (*websocket.Conn, *http.Response, error) {
	wsBase := "ws" + strings.TrimPrefix(server, "http")
	dialer := &websocket.Dialer{HandshakeTimeout: 15 * time.Second, Subprotocols: []string{"codexrm", "codexrm.token." + token}, EnableCompression: true}
	return dialer.DialContext(ctx, wsBase+"/api/v1/client/ws", http.Header{protocol.AppVersionHeader: []string{versionString()}})
}

// securePairHandshake performs initiator Noise NNpsk0 over TypeSecure frames.
// On a fresh invitation (route != "") the agent returns the long-lived 32-byte
// per-device key encrypted in the reply payload.
func securePairHandshake(ctx context.Context, server, clientID, token, route string, key securechannel.Key) ([]byte, error) {
	conn, _, err := dialRelayWS(ctx, server, token)
	if err != nil {
		return nil, fmt.Errorf("无法打开配对 WebSocket: %w", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	go func() { <-ctx.Done(); _ = conn.Close() }()

	h, err := securechannel.Handshake(true, clientID, route, key)
	if err != nil {
		return nil, err
	}
	writeMu := make(chan struct{}, 1)
	writeMu <- struct{}{}
	writeEnv := func(env protocol.Envelope) error {
		<-writeMu
		defer func() { writeMu <- struct{}{} }()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(env)
	}
	sendSecure := func(step string, data []byte, r string) error {
		return writeEnv(protocol.Envelope{Type: protocol.TypeSecure, Secure: &protocol.SecureFrame{Step: step, Route: r, Data: data}})
	}
	var hello []byte
	helloSent := false
	sendHello := func() error {
		if helloSent {
			return nil
		}
		if hello == nil {
			b, _, _, werr := h.WriteMessage(nil, nil)
			if werr != nil {
				return werr
			}
			hello = b
		}
		helloSent = true
		return sendSecure(protocol.SecureHello, hello, route)
	}

	readyBytes := []byte("ready")
	deadline := time.Now().Add(15 * time.Second)
	var ch *securechannel.Channel
	sessionKey := append([]byte(nil), key[:]...)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		var env protocol.Envelope
		if err := conn.ReadJSON(&env); err != nil {
			if ctx.Err() != nil {
				return nil, errors.New("配对验证超时或已取消")
			}
			return nil, errors.New("配对连接已断开，请确认电脑 Agent 在线")
		}
		switch env.Type {
		case protocol.TypePing:
			_ = writeEnv(protocol.Envelope{Type: protocol.TypePong, PingID: env.PingID})
		case protocol.TypeWelcome, protocol.TypeAgentStatus:
			if env.Status == "connected" {
				if err := sendHello(); err != nil {
					return nil, err
				}
			} else if env.Status != "" && helloSent && ch == nil {
				return nil, errors.New("电脑 Agent 当前不在线，配对未完成")
			} else {
				continue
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
				plain, up, down, err := h.ReadMessage(nil, f.Data)
				if err != nil {
					return nil, errors.New("电脑 Agent 的身份验证失败")
				}
				ch = securechannel.InitiatorChannel(up, down)
				if route != "" {
					if len(plain) != securechannel.KeySize {
						return nil, errors.New("配对响应缺少会话密钥")
					}
					sessionKey = append([]byte(nil), plain...)
				}
				sealed, err := ch.Seal(readyBytes)
				if err != nil {
					return nil, err
				}
				if err := sendSecure(protocol.SecureConfirm, sealed, ""); err != nil {
					return nil, err
				}
			case protocol.SecureConfirm:
				if ch == nil {
					continue
				}
				plain, err := ch.Open(f.Data)
				if err != nil || string(plain) != string(readyBytes) {
					return nil, errors.New("电脑 Agent 的身份确认失败")
				}
				return sessionKey, nil
			}
		}
	}
	return nil, errors.New("配对验证超时")
}

func newLocalID() string { return uuid.NewString() }
