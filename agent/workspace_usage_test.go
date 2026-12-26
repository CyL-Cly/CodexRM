package agent

import (
	"database/sql"
	"encoding/json"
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
	var reply struct{ Result map[string]workspaceUsage }
	a.handle(t.Context(), nil, func(env protocol.Envelope) error {
		return json.Unmarshal(env.Message, &reply)
	}, protocol.Envelope{ClientID: "client", Message: req}, nil)
	if len(reply.Result) != 3 || reply.Result[project] != (workspaceUsage{3_000_000_070, 50}) ||
		reply.Result[other] != (workspaceUsage{99, 0}) {
		t.Fatalf("unexpected totals: %+v", reply.Result)
	}
	if empty, ok := reply.Result["/empty"]; !ok || empty != (workspaceUsage{}) {
		t.Fatalf("missing empty project: %+v", reply.Result)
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
