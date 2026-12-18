package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const maxBuffer = 32 << 10

var errClosed = errors.New("ACP connection closed")

type Config struct {
	Socket, Binary, Workspace string
	SkipPermissions           bool
	Sandbox                   bool
}

type Result struct {
	Text, Summary, StopReason string
	Truncated                 bool
}

type transport struct {
	io.Reader
	io.Writer
	close func() error
}

func (t *transport) Close() error { return t.close() }

func (cfg Config) connect(ctx context.Context) (*Client, error) {
	var stream io.ReadWriteCloser
	var wait func()
	if cfg.Socket != "" {
		socket, err := (&net.Dialer{}).DialContext(ctx, "unix", cfg.Socket)
		if err != nil {
			return nil, fmt.Errorf("connect to local agy socket: %w", err)
		}
		stream = socket
	} else {
		args := []string{"acp", "--disable-telemetry"}
		if cfg.Sandbox {
			args = append(args, "--sandbox")
		}
		if cfg.SkipPermissions {
			args = append(args, "--dangerously-skip-permissions")
		}
		cmd := exec.Command(cfg.Binary, args...)
		cmd.Dir = cfg.Workspace
		// The Linux deployment uses a second account. Keep CodexRM settings out of the direct-mode child, too.
		for _, v := range os.Environ() {
			if upper := strings.ToUpper(v); !strings.HasPrefix(upper, "CODEXRM_") {
				cmd.Env = append(cmd.Env, v)
			}
		}
		in, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			_ = in.Close()
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			_ = in.Close()
			_ = out.Close()
			return nil, fmt.Errorf("start agy: %w", err)
		}
		stream = &transport{Reader: out, Writer: in, close: func() error {
			_ = cmd.Process.Kill()
			_ = in.Close()
			return out.Close()
		}}
		wait = func() { _ = cmd.Wait() }
	}
	c := newClient(stream, cfg.SkipPermissions, wait)
	var initialized struct {
		AgentInfo         struct{ Name string }
		ProtocolVersion   int `json:"protocolVersion"`
		AgentCapabilities struct {
			LoadSession         bool
			Meta                forkMeta `json:"_meta"`
			SessionCapabilities struct {
				Close  *struct{}
				Fork   *struct{}
				Resume *struct{} `json:"resume"`
			} `json:"sessionCapabilities"`
			PromptCapabilities struct {
				Image bool `json:"image"`
			} `json:"promptCapabilities"`
		} `json:"agentCapabilities"`
	}
	if err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1, "clientCapabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "codexrm-agy-agent", "version": "0.1.0"},
	}, &initialized); err != nil {
		c.Close()
		return nil, err
	}
	if initialized.ProtocolVersion != 1 {
		c.Close()
		return nil, errors.New("agy did not negotiate ACP v1")
	}
	c.imagePrompts = initialized.AgentCapabilities.PromptCapabilities.Image
	caps := initialized.AgentCapabilities
	c.canFork = caps.SessionCapabilities.Fork != nil
	c.canLoad = caps.LoadSession
	fork := caps.Meta.JetBrains.Air.Fork
	// AGY 1.6 accepts JetBrains message points without advertising
	// the optional _meta capability. Verify the native child before returning it.
	c.canForkMessage = fork.Version == 1 && fork.Inclusive || initialized.AgentInfo.Name == "Antigravity ACP Server"
	c.canClose = caps.SessionCapabilities.Close != nil
	c.canResume = initialized.AgentCapabilities.SessionCapabilities.Resume != nil
	return c, nil
}

func (cfg Config) Start(ctx context.Context) (*Client, error) {
	c, err := cfg.connect(ctx)
	if err != nil {
		return nil, err
	}
	var created struct {
		ID string `json:"sessionId"`
	}
	if err := c.call(ctx, "session/new", map[string]any{"cwd": cfg.Workspace, "mcpServers": []any{}}, &created); err != nil {
		c.Close()
		return nil, err
	}
	if created.ID == "" {
		c.Close()
		return nil, errors.New("agy did not return a session ID")
	}
	c.mu.Lock()
	c.sessionID = created.ID
	c.mu.Unlock()
	return c, nil
}

type rpcMessage struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	if strings.Contains(strings.ToLower(e.Message), "authentication required") {
		return "agy authentication required; sign in under the agent service account"
	}
	return fmt.Sprintf("agy ACP error %d", e.Code)
}

type turn struct {
	rpcID         string
	updates       chan struct{}
	text, summary strings.Builder
	truncated     bool
}

type Client struct {
	stream         io.ReadWriteCloser
	autoApprove    bool
	canResume      bool
	canLoad        bool
	canFork        bool
	canForkMessage bool
	canClose       bool
	replay         *forkReplay
	imagePrompts   bool

	done          chan struct{}
	stopped       chan struct{}
	closeOnce     sync.Once
	sendMu        sync.Mutex
	mu            sync.Mutex
	id            uint64
	sessionID     string
	pending       map[string]chan rpcMessage
	active        *turn
	configOptions []configOption
	modelVariants []modelVariant
}

func newClient(s io.ReadWriteCloser, autoApprove bool, wait func()) *Client {
	c := &Client{stream: s, autoApprove: autoApprove, done: make(chan struct{}), stopped: make(chan struct{}), pending: make(map[string]chan rpcMessage)}
	go func() {
		defer close(c.stopped)
		c.read()
		c.Close()
		if wait != nil {
			wait()
		}
	}()
	return c
}

func (c *Client) Close() {
	c.closeOnce.Do(func() { close(c.done); _ = c.stream.Close() })
}

// WaitClosed waits for the transport reader and any locally spawned process.
func (c *Client) WaitClosed(ctx context.Context) error {
	select {
	case <-c.stopped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) send(msg any) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if s, ok := c.stream.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = s.SetWriteDeadline(time.Now().Add(8 * time.Second))
	}
	if err := json.NewEncoder(c.stream).Encode(msg); err != nil {
		c.Close()
		return errClosed
	}
	return nil
}

func (c *Client) request(method string, params any) (<-chan rpcMessage, func(), error) {
	c.mu.Lock()
	c.id++
	id := c.id
	key := fmt.Sprint(id)
	ch := make(chan rpcMessage, 1)
	c.pending[key] = ch
	if method == "session/prompt" && c.active != nil {
		c.active.rpcID = key
	}
	c.mu.Unlock()
	cleanup := func() { c.mu.Lock(); delete(c.pending, key); c.mu.Unlock() }
	err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return ch, cleanup, nil
}

func rpcResult(msg rpcMessage, result any) error {
	if msg.Error != nil {
		return msg.Error
	}
	if result != nil && json.Unmarshal(msg.Result, result) != nil {
		return errors.New("invalid agy ACP result")
	}
	return nil
}

func (c *Client) call(ctx context.Context, method string, params, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ch, cleanup, err := c.request(method, params)
	if err != nil {
		return err
	}
	defer cleanup()
	select {
	case msg := <-ch:
		return rpcResult(msg, result)
	case <-c.done:
		return errClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) read() {
	scanner := bufio.NewScanner(c.stream)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for scanner.Scan() {
		var msg rpcMessage
		if json.Unmarshal(scanner.Bytes(), &msg) != nil || msg.Version != "2.0" {
			return
		}
		switch {
		case msg.Method != "" && len(msg.ID) > 0 && string(msg.ID) != "null":
			c.handleRequest(msg)
		case msg.Method == "session/update":
			c.update(msg.Params)
		case msg.Method == "" && len(msg.ID) > 0:
			c.mu.Lock()
			key := string(msg.ID)
			ch := c.pending[key]
			if c.active != nil && c.active.rpcID == key {
				c.active = nil
			}
			c.mu.Unlock()
			if ch != nil {
				if msg.Error == nil {
					c.receiveConfig(msg.Result)
				}
				select {
				case ch <- msg:
				default:
				}
			}
		}
	}
}

func (c *Client) handleRequest(msg rpcMessage) {
	if msg.Method != "session/request_permission" {
		_ = c.send(rpcMessage{Version: "2.0", ID: msg.ID, Error: &rpcError{Code: -32601, Message: "Client method not supported"}})
		return
	}
	var p struct {
		SessionID string `json:"sessionId"`
		Options   []struct {
			ID   string `json:"optionId"`
			Kind string `json:"kind"`
		} `json:"options"`
	}
	outcome := map[string]string{"outcome": "cancelled"}
	if json.Unmarshal(msg.Params, &p) == nil && c.autoApprove {
		c.mu.Lock()
		allowed := c.active != nil && c.sessionID == p.SessionID
		c.mu.Unlock()
		if allowed {
			for _, kind := range []string{"allow_once", "allow_always"} {
				for _, option := range p.Options {
					if option.Kind == kind && option.ID != "" {
						outcome = map[string]string{"outcome": "selected", "optionId": option.ID}
						break
					}
				}
				if outcome["outcome"] == "selected" {
					break
				}
			}
		}
	}
	_ = c.send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"outcome": outcome}})
}

func appendBounded(b *strings.Builder, s string, truncated *bool) {
	left := maxBuffer - b.Len()
	if len(s) > left {
		for left > 0 && s[left]&0xc0 == 0x80 {
			left--
		}
		s = s[:left]
		*truncated = true
	}
	b.WriteString(s)
}

func (c *Client) update(raw json.RawMessage) {
	var p struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			Kind          string         `json:"sessionUpdate"`
			MessageID     string         `json:"messageId"`
			ConfigOptions []configOption `json:"configOptions"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	if p.Update.Kind == "config_option_update" {
		c.mu.Lock()
		if p.SessionID == c.sessionID && c.sessionID != "" && p.Update.ConfigOptions != nil {
			c.configOptions = p.Update.ConfigOptions
		}
		c.mu.Unlock()
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionID != p.SessionID {
		return
	}
	if c.replay != nil {
		c.replay.record(p.Update.Kind, p.Update.MessageID, p.Update.Content.Type, p.Update.Content.Text)
		return
	}
	if c.active == nil || p.Update.Content.Type != "text" {
		return
	}
	switch p.Update.Kind {
	case "agent_message_chunk":
		appendBounded(&c.active.text, p.Update.Content.Text, &c.active.truncated)
		// Coalesce updates. Never block the ACP reader on the bridge or the QQ API.
		select {
		case c.active.updates <- struct{}{}:
		default:
		}
	case "agent_thought_chunk":
		// Only accept the agent's public UI event. Never extract hidden traces or tool results.
		var ignored bool
		appendBounded(&c.active.summary, p.Update.Content.Text, &ignored)
	}
}

func (c *Client) Prompt(ctx context.Context, text string) (Result, error) {
	return c.PromptStream(ctx, text, nil)
}

// PromptStream optionally reports cumulative public output on the caller's
// goroutine. Updates may be coalesced; the returned result is authoritative.
func (c *Client) PromptStream(ctx context.Context, text string, progress func(Result)) (Result, error) {
	return c.PromptContent(ctx, []ContentBlock{{Type: "text", Text: &text}}, progress)
}

// ContentBlock is the ACP wire format for text, images and resource links.
// encoding/json serializes image Data ([]byte) as base64.
type ContentBlock struct {
	Type     string  `json:"type"`
	Text     *string `json:"text,omitempty"`
	MimeType string  `json:"mimeType,omitempty"`
	Data     []byte  `json:"data,omitempty"`
	URI      string  `json:"uri,omitempty"`
	Name     string  `json:"name,omitempty"`
	Size     int     `json:"size,omitempty"`
}

// SupportsImages reports the capability negotiated when the ACP client connected.
func (c *Client) SupportsImages() bool { return c.imagePrompts }

var ErrImageUnsupported = errors.New("Agent does not accept image prompts")

// PromptContent streams a turn consisting of text and one or more ACP content blocks.
func (c *Client) PromptContent(ctx context.Context, content []ContentBlock, progress func(Result)) (Result, error) {
	for _, block := range content {
		if block.Type == "image" && !c.imagePrompts {
			return Result{}, ErrImageUnsupported
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	t := &turn{}
	if progress != nil {
		t.updates = make(chan struct{}, 1)
	}
	c.mu.Lock()
	if c.active != nil {
		c.mu.Unlock()
		return Result{}, errors.New("agy prompt already active")
	}
	session := c.sessionID
	c.active = t
	c.mu.Unlock()
	finish := func() {
		c.mu.Lock()
		if c.active == t {
			c.active = nil
		}
		c.mu.Unlock()
	}
	defer finish()
	ch, cleanup, err := c.request("session/prompt", map[string]any{
		"sessionId": session, "prompt": content,
	})
	if err != nil {
		return Result{}, err
	}
	defer cleanup()
	snapshot := func() Result {
		c.mu.Lock()
		defer c.mu.Unlock()
		return Result{Text: t.text.String(), Summary: t.summary.String(), Truncated: t.truncated}
	}
	for {
		if ctx.Err() != nil {
			break
		}
		select {
		case <-t.updates:
			if ctx.Err() == nil {
				progress(snapshot())
			}
		case msg := <-ch:
			var response struct {
				StopReason string `json:"stopReason"`
			}
			if err := rpcResult(msg, &response); err != nil {
				return Result{}, err
			}
			// The read loop applies all preceding notifications before the response.
			result := snapshot()
			result.StopReason = response.StopReason
			return result, nil
		case <-c.done:
			return Result{}, errClosed
		case <-ctx.Done():
		}
	}
	finish() // never grant a permission request after cancellation begins
	_ = c.send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]string{"sessionId": session}})
	select {
	case msg := <-ch:
		var stopped struct {
			StopReason string `json:"stopReason"`
		}
		if rpcResult(msg, &stopped) != nil || stopped.StopReason != "cancelled" {
			c.Close()
		}
	case <-c.done:
	case <-time.After(5 * time.Second):
		c.Close()
	}
	return Result{}, ctx.Err()
}

func (c *Client) Closed() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}
