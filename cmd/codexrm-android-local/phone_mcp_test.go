package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const testPhoneSocket = "codexrm-phone-01234567-0123-0123-0123-0123456789ab"

func TestPhoneCodexArgsArePerSession(t *testing.T) {
	original := []string{"-c", "thread_unload_delay_secs=0", "app-server", "--listen", "stdio://"}
	got := phoneCodexArgs(original, "/data/app/native/libcodexrm_local_agent.so", testPhoneSocket)
	if len(got) != 6+len(original) || !reflect.DeepEqual(got[6:], original) ||
		!strings.Contains(got[1], `mcp_servers.codexrm_phone.command="/data/app/native/libcodexrm_local_agent.so"`) ||
		!strings.Contains(got[3], testPhoneSocket) {
		t.Fatalf("unexpected Codex override: %q", got)
	}
	for _, tt := range []struct {
		args   []string
		socket string
	}{
		{original, ""}, {original, "foreign-socket"}, {[]string{"--version"}, testPhoneSocket},
		{append([]string{"-c", "mcp_servers={}"}, original...), testPhoneSocket},
	} {
		if got := phoneCodexArgs(tt.args, "/binary", tt.socket); !reflect.DeepEqual(tt.args, got) {
			t.Errorf("changed unrelated launch: %q -> %q", tt.args, got)
		}
	}
}

func TestScreenActionValidation(t *testing.T) {
	for _, tt := range []struct {
		input string
		valid bool
	}{
		{`{"action":"state"}`, true}, {`{"action":"launch","package":"com.android.settings"}`, true},
		{`{"action":"set_text","nodeId":"latest:7","text":"\u4f60\u597d\n"}`, true},
		{`{"action":"set_text","nodeId":"latest:7","text":""}`, true},
		{`{"action":"click","nodeId":"latest:7"}`, true}, {`{"action":"back"}`, true},
		{`{"action":"screenshot"}`, false}, {`{"action":"shell","text":"id"}`, false},
		{`{"action":"launch","package":"com.android.settings;id"}`, false},
		{`{"action":"back","displayId":0}`, false}, {`{"action":"click","x":15,"y":16}`, false},
		{`{"action":"click","nodeId":""}`, false}, {`{"action":"set_text","nodeId":"n"}`, false},
		{`{"action":"state","text":"x"}`, false}, {`null`, false},
	} {
		_, err := parsePhoneAction(json.RawMessage(tt.input))
		if (err == nil) != tt.valid {
			t.Errorf("parse %s, err = %v, want valid %v", tt.input, err, tt.valid)
		}
	}
}

func TestPhoneMCPToolExchange(t *testing.T) {
	input := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"screen","arguments":{"action":"state"}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"screen","arguments":{"action":"click","nodeId":"stale"}}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"screen","arguments":{"action":"screenshot"}}}
{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"screen","arguments":{"action":"back"}}}
`)
	const snapshot = `{"ok":true,"displayId":5,"nodes":[{"nodeId":"fresh","text":"Hello"}]}`
	const stale = `{"ok":false,"error":"stale","displayId":5,"nodes":[{"nodeId":"fresh"}]}`
	var out bytes.Buffer
	var calls []string
	err := servePhoneMCP(input, &out, func(a phoneAction) (json.RawMessage, error) {
		calls = append(calls, a.Action)
		switch a.Action {
		case "state":
			return json.RawMessage(snapshot), nil
		case "click":
			return json.RawMessage(stale), nil
		default:
			return nil, errors.New("no response")
		}
	})
	if err != nil || !reflect.DeepEqual(calls, []string{"state", "click", "back"}) {
		t.Fatalf("calls=%v err=%v", calls, err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 6 || !strings.Contains(lines[0], `"protocolVersion":"2025-03-26"`) || !strings.Contains(lines[1], `"name":"screen"`) {
		t.Fatalf("unexpected MCP handshake: %s", out.String())
	}
	for i, tt := range []struct {
		isError bool
		text    string
	}{{false, snapshot}, {true, stale}, {true, "Invalid screen action or missing/extra arguments"}, {true, "no response"}} {
		var res struct {
			ID     int `json:"id"`
			Result struct {
				IsError bool `json:"isError"`
				Content []struct{ Type, Text string }
			}
		}
		err := json.Unmarshal([]byte(lines[i+2]), &res)
		if err != nil || res.ID != i+3 || res.Result.IsError != tt.isError || len(res.Result.Content) != 1 ||
			res.Result.Content[0].Type != "text" || res.Result.Content[0].Text != tt.text {
			t.Fatalf("bad tool result for %d: %s (%v)", i+3, lines[i+2], err)
		}
	}
}
