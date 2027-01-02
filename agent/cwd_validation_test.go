package agent

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/protocol"
)

func TestCwdValidationOnThreadStart(t *testing.T) {
	a, app, _ := queueTestAgent(t)
	defaultCwd := t.TempDir()
	absCwd := t.TempDir()
	a.cfg.Cwd = defaultCwd
	a.cfg.Mock = true

	loadedCount := func() int {
		t.Helper()
		res := queueCall(t, app, "thread/loaded/list", nil)
		return len(res["data"].([]any))
	}
	before := loadedCount()

	cases := []struct {
		name        string
		params      map[string]any
		wantErrCode int
		wantCwd     string
	}{
		{name: "missing key fills default", params: map[string]any{}, wantCwd: defaultCwd},
		{name: "explicit null preserved for app-server", params: map[string]any{"cwd": nil}, wantCwd: "mock-workspace"},
		{name: "empty string fills default", params: map[string]any{"cwd": ""}, wantCwd: defaultCwd},
		{name: "absolute path preserved", params: map[string]any{"cwd": absCwd}, wantCwd: absCwd},
		{name: "relative path rejected", params: map[string]any{"cwd": filepath.Join("relative", "dir")}, wantErrCode: -32602},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var respEnvelope *protocol.Envelope
			send := func(env protocol.Envelope) error {
				copy := env
				respEnvelope = &copy
				return nil
			}
			a.handle(a.queueCtx, app, send, protocol.Envelope{
				Type:     protocol.TypeClientMessage,
				ClientID: "owner",
				StreamID: "cwd-test",
				Message: mustJSON(map[string]any{
					"id":     "cwd-test-1",
					"method": "thread/start",
					"params": tc.params,
				}),
			}, nil)

			if respEnvelope == nil {
				t.Fatal("handle did not respond")
			}
			var reply struct {
				Result map[string]any      `json:"result"`
				Error  *appserver.RPCError `json:"error"`
			}
			if err := json.Unmarshal(respEnvelope.Message, &reply); err != nil {
				t.Fatal(err)
			}
			if tc.wantErrCode != 0 {
				if reply.Error == nil || reply.Error.Code != tc.wantErrCode {
					t.Fatalf("expected RPC error %d, got error=%v result=%v", tc.wantErrCode, reply.Error, reply.Result)
				}
				return
			}
			if reply.Error != nil {
				t.Fatalf("unexpected error: %v", reply.Error)
			}
			if got, _ := reply.Result["cwd"].(string); got != tc.wantCwd {
				t.Fatalf("app-server received cwd result %q, want %q", got, tc.wantCwd)
			}
			if thread, ok := reply.Result["thread"].(map[string]any); ok {
				if got, _ := thread["cwd"].(string); got != tc.wantCwd {
					t.Fatalf("thread.cwd=%q, want %q", got, tc.wantCwd)
				}
			}
		})
	}

	// Only the 4 valid requests reached app-server thread/start; the relative one did not.
	if after := loadedCount(); after-before != 4 {
		t.Fatalf("loaded threads delta=%d, want 4 (rejected relative cwd must not reach app-server)", after-before)
	}
}
