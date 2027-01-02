package desktopapp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type testDesktop struct {
	ready
	t      *testing.T
	stop   context.CancelFunc
	client http.Client
}

func startDesktop(t *testing.T, dir string) *testDesktop {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	reader, writer := io.Pipe()
	stdout := bufio.NewWriter(writer)
	result := make(chan error, 1)
	web := t.TempDir()
	if err := os.WriteFile(filepath.Join(web, "index.html"), []byte("desktop page"), 0600); err != nil {
		t.Fatal(err)
	}
	go func() {
		result <- Run(ctx, Options{Mock: true, StateDir: dir, Stdout: stdout, WebDir: web})
		_ = writer.Close()
	}()
	timeout := time.AfterFunc(12*time.Second, func() { cancel(); _ = reader.Close() })
	input := bufio.NewReader(reader)
	line, err := input.ReadBytes('\n')
	timeout.Stop()
	d := &testDesktop{t: t, stop: cancel, client: http.Client{Timeout: 8 * time.Second}}
	t.Cleanup(func() {
		cancel()
		d.client.CloseIdleConnections()
		defer reader.Close()
		select {
		case err := <-result:
			if err != nil {
				t.Errorf("desktop shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("shutdown timeout")
			return
		}
		if tail, _ := io.ReadAll(input); len(tail) != 0 || stdout.Buffered() != 0 {
			t.Error("extra stdout after handshake")
		}
	})
	if err != nil || json.Unmarshal(line, &d.ready) != nil || d.Type != "ready" || !d.Mock || !d.CodexFound || d.VersionCode <= 0 || d.VersionName == "" || !strings.HasPrefix(d.URL, "http://127.0.0.1:") {
		t.Fatal("invalid handshake")
	}
	if b, err := hex.DecodeString(d.Token); err != nil || len(b) != 32 {
		t.Fatal("incorrect session token format")
	}
	return d
}

func (d *testDesktop) request(method, path string, in any, auth string, code int, out any) *http.Response {
	d.t.Helper()
	data, _ := json.Marshal(in)
	req, err := http.NewRequest(method, d.URL+"api/desktop/"+path, bytes.NewReader(data))
	if err != nil {
		d.t.Fatal("bad request")
	}
	switch auth {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+d.Token)
	case "cookie":
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: d.Token})
	case "query":
		req.URL.RawQuery = "token=" + d.Token
	case "origin":
		req.Header.Set("Origin", "http://example.invalid")
	case "host":
		req.Host = "example.invalid"
	case "invalid":
		req.Header.Set("Authorization", "Bearer invalid")
	}
	resp, err := d.client.Do(req)
	if err != nil {
		d.t.Fatal("desktop HTTP request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != code {
		d.t.Fatalf("%s %s: HTTP %d, expected %d", method, path, resp.StatusCode, code)
	}
	if out != nil && json.NewDecoder(resp.Body).Decode(out) != nil {
		d.t.Fatalf("%s: invalid response", path)
	}
	return resp
}
func (d *testDesktop) call(method, path string, in, out any) {
	d.t.Helper()
	d.request(method, path, in, "bearer", 200, out)
}
func (d *testDesktop) socket() *websocket.Conn {
	d.t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(d.URL, "http")+"api/desktop/ws?token="+d.Token, http.Header{"Origin": {strings.TrimSuffix(d.URL, "/")}})
	if err != nil {
		d.t.Fatal("WebSocket upgrade failed")
	}
	d.t.Cleanup(func() { _ = ws.Close() })
	waitEvent(d.t, ws, "connected")
	return ws
}
func waitEvent(t *testing.T, ws *websocket.Conn, kind string) object {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(6 * time.Second))
	for {
		var e struct {
			Type    string
			Payload object
			Ts      int64
		}
		if err := ws.ReadJSON(&e); err != nil {
			t.Fatalf("waiting for %s: %v", kind, err)
		}
		if e.Ts < 1e12 || e.Payload == nil {
			t.Fatal("invalid event envelope")
		}
		if e.Type == kind {
			return e.Payload
		}
	}
}

func TestHandshakeAuthAndShutdown(t *testing.T) {
	d := startDesktop(t, t.TempDir())
	for _, tc := range []struct {
		how  string
		code int
	}{{"", 401}, {"invalid", 401}, {"host", 403}, {"origin", 403}, {"query", 200}, {"bearer", 200}} {
		d.request("GET", "preferences", nil, tc.how, tc.code, nil)
	}
	d.request("POST", "auth", object{"token": "wrong"}, "", 401, nil)
	resp := d.request("POST", "auth", object{"token": d.Token}, "", 200, nil)
	cookies := resp.Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Name != sessionCookie || cookies[0].Value != d.Token {
		t.Fatal("invalid cookie")
	}
	var b bootstrap
	d.request("GET", "bootstrap", nil, "cookie", 200, &b)
	if !b.App.Mock || len(b.Threads) != 1 || len(b.Models) == 0 || len(b.Workspaces) != 1 || b.Relay.Configured || b.Relay.State != "unconfigured" {
		t.Fatal("invalid bootstrap")
	}
	for _, path := range []string{"models", "relay/status", "relay/devices", "providers", "transfers", "update"} {
		var out object
		d.call("GET", path, nil, &out)
	}
	d.request("POST", "relay/pair", nil, "bearer", 503, nil)
	spa, err := d.client.Get(d.URL + "thread/123")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(spa.Body)
	spa.Body.Close()
	if string(body) != "desktop page" {
		t.Fatal("SPA fallback failed")
	}
	ws := d.socket()
	d.call("POST", "codex/restart", nil, nil)
	for waitEvent(t, ws, "codex.status")["status"] != "ready" {
	}
	d.stop()
	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		if _, _, err := ws.ReadMessage(); err != nil {
			if e, ok := err.(interface{ Timeout() bool }); ok && e.Timeout() {
				t.Fatal("socket not closed")
			}
			break
		}
	}
}
func TestStartupError(t *testing.T) {
	var buf bytes.Buffer
	err := Run(t.Context(), Options{Mock: true, Port: 65536, StateDir: t.TempDir(), Stdout: &buf})
	var line struct{ Type, Message string }
	if err == nil || json.Unmarshal(buf.Bytes(), &line) != nil || line.Type != "error" || line.Message == "" || bytes.Count(buf.Bytes(), []byte("\n")) != 1 {
		t.Fatal("invalid failure handshake")
	}
}

func TestPreferencesAndWorkspaces(t *testing.T) {
	dir := t.TempDir()
	d := startDesktop(t, dir)
	var p preferences
	d.call("PUT", "preferences", object{"theme": "light", "sidebarWidth": 320, "language": "en-US"}, &p)
	d.request("PUT", "preferences", object{"defaultSandbox": "unrestricted"}, "bearer", 400, nil)
	if p.Theme != "light" || p.DefaultSandbox != "workspace-write" || openStore(dir, true).preferences() != p {
		t.Fatal("preferences not persisted")
	}
	path := t.TempDir()
	if err := os.WriteFile(filepath.Join(path, "hello.txt"), []byte("demo"), 0600); err != nil {
		t.Fatal(err)
	}
	d.call("POST", "workspaces", object{"path": path, "pin": true}, nil)
	d.call("POST", "workspaces", object{"path": path}, nil)
	var out struct{ Workspaces []workspace }
	d.call("GET", "workspaces", nil, &out)
	if len(out.Workspaces) != 2 || !out.Workspaces[0].Pinned || out.Workspaces[0].Path != path || len(openStore(dir, true).recent) != 2 {
		t.Fatal("workspace pin or deduplication")
	}
	var files struct {
		Parent, Path string
		Entries      []entry
	}
	d.call("GET", "fs/list", nil, &files)
	if len(files.Entries) == 0 || !files.Entries[0].IsDir {
		t.Fatal("no drive roots")
	}
	d.call("GET", "fs/list?path="+url.QueryEscape(path), nil, &files)
	if files.Parent != filepath.Dir(path) || len(files.Entries) != 1 || files.Entries[0].Name != "hello.txt" || files.Entries[0].Size != 4 {
		t.Fatal("directory contents")
	}
	d.request("GET", "fs/list?path=..", nil, "bearer", 400, nil)
	d.call("DELETE", "workspaces?path="+url.QueryEscape(path), nil, nil)
	d.call("GET", "workspaces", nil, &out)
	if len(out.Workspaces) != 1 {
		t.Fatal("workspace not removed")
	}
	if _, err := os.Stat(filepath.Join(path, "hello.txt")); err != nil {
		t.Fatal("removing a workspace deleted a file")
	}
}
