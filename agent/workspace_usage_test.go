package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/CyL-Cly/CodexRM/protocol"
)

func TestWorkspaceUsageRPC(t *testing.T) {
	t.Setenv("CODEX_SQLITE_HOME", "")
	t.Setenv("CODEX_HOME", t.TempDir())
	a := &Agent{}
	db, err := sql.Open("sqlite", a.usageDatabase())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE threads(cwd TEXT, tokens_used INTEGER, archived INTEGER)"); err != nil {
		t.Fatal(err)
	}
	project, alias, other := "/one/app", "/one/app/", "/two/app"
	if runtime.GOOS == "windows" {
		project, alias, other = "C:/one/app", "\\\\?\\C:\\ONE\\App", "C:/two/app"
	}
	for _, row := range [][]any{
		{project, 3_000_000_000, 0}, {alias, 50, 1}, {project, 20, 0},
		{project + "/child", 4, 0}, {other, 99, 0}, {other, -1, 0},
		{"/unrequested", 77, 0},
	} {
		if _, err := db.Exec("INSERT INTO threads VALUES(?, ?, ?)", row...); err != nil {
			t.Fatal(err)
		}
	}
	req := mustJSON(map[string]any{"id": 1, "method": "codexrm/workspace/tokenUsage",
		"params": map[string]any{"paths": []string{project, other, "/empty"}}})
	var reply struct{ Result map[string]WorkspaceUsage }
	a.handle(t.Context(), nil, func(env protocol.Envelope) error {
		return json.Unmarshal(env.Message, &reply)
	}, protocol.Envelope{ClientID: "client", Message: req}, nil)
	if len(reply.Result) != 3 || reply.Result[project] != (WorkspaceUsage{3_000_000_070, 50}) ||
		reply.Result[other] != (WorkspaceUsage{99, 0}) {
		t.Fatalf("unexpected totals: %+v", reply.Result)
	}
	if empty, ok := reply.Result["/empty"]; !ok || empty != (WorkspaceUsage{}) {
		t.Fatalf("missing empty project: %+v", reply.Result)
	}
}

func TestWorkspaceUsageCallback(t *testing.T) {
	a := &Agent{cfg: Config{AppServerURL: "ws://local-adapter"}}
	if a.supportsWorkspaceTokenUsage() {
		t.Fatal("app-server agent without callback must not advertise usage")
	}
	var called []string
	var failErr error
	a.cfg.WorkspaceTokenUsage = func(_ context.Context, paths []string) (map[string]WorkspaceUsage, error) {
		called = paths
		if failErr != nil {
			return nil, failErr
		}
		return map[string]WorkspaceUsage{
			"/ws":    {Total: 1234, Archived: 56},
			"/extra": {Total: 9999},
		}, nil
	}
	if !a.supportsWorkspaceTokenUsage() {
		t.Fatal("callback must enable workspaceTokenUsage")
	}
	var info struct {
		Result struct {
			WorkspaceTokenUsage bool `json:"workspaceTokenUsage"`
		} `json:"result"`
	}
	a.handle(t.Context(), nil, func(env protocol.Envelope) error {
		return json.Unmarshal(env.Message, &info)
	}, protocol.Envelope{ClientID: "client", Message: mustJSON(map[string]any{"id": 1, "method": "codexrm/info"})}, nil)
	if !info.Result.WorkspaceTokenUsage {
		t.Fatal("codexrm/info did not advertise workspaceTokenUsage")
	}
	var reply struct{ Result map[string]WorkspaceUsage }
	a.handle(t.Context(), nil, func(env protocol.Envelope) error {
		return json.Unmarshal(env.Message, &reply)
	}, protocol.Envelope{ClientID: "client", Message: mustJSON(map[string]any{"id": 2, "method": "codexrm/workspace/tokenUsage", "params": map[string]any{"paths": []string{"/ws", "/empty"}}})}, nil)
	if len(called) != 2 || len(reply.Result) != 2 || reply.Result["/ws"] != (WorkspaceUsage{1234, 56}) {
		t.Fatalf("unexpected callback result: called=%v result=%+v", called, reply.Result)
	}
	if _, leaked := reply.Result["/extra"]; leaked {
		t.Fatalf("unexpected leaked path: %+v", reply.Result)
	}
	if empty, ok := reply.Result["/empty"]; !ok || empty != (WorkspaceUsage{}) {
		t.Fatalf("missing empty path: %+v", reply.Result)
	}
	failErr = errors.New("boom")
	if _, err := a.workspaceTokenUsage(t.Context(), map[string]any{"paths": []any{"/ws"}}); err == nil {
		t.Fatal("callback error must propagate")
	}
}

func TestWorkspaceUsageUnavailable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_SQLITE_HOME", home)
	a := &Agent{}
	params := map[string]any{"paths": []any{"/project"}}
	if _, err := a.workspaceTokenUsage(t.Context(), params); err == nil {
		t.Fatal("missing index must not be reported as zero usage")
	}
	if _, err := os.Stat(filepath.Join(home, "state_5.sqlite")); !os.IsNotExist(err) {
		t.Fatal("read-only query created a database")
	}
	a.cfg.AppServerURL = "ws://remote"
	if a.usageDatabase() != "" {
		t.Fatal("remote app server must not expose local statistics")
	}
}
