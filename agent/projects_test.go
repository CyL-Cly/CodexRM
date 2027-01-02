package agent

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadOfficialProjectsSnapshotAllowlistAndSanitization(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".codex-global-state.json")
	raw := map[string]any{
		"local-projects": map[string]any{
			"p-rm": map[string]any{
				"id":             "p-rm",
				"name":           "CodexRM",
				"rootPaths":      []string{`E:\code\multi-platform\CodexRM`, "", "bad\x00path"},
				"createdAt":      1798800000000,
				"updatedAt":      1798803600000,
				"chatGptBacking": map[string]any{"accountId": "secret-acc", "userId": "secret-user", "projectId": "g-p-1"},
			},
			"p-cn": map[string]any{
				"id":        "p-cn",
				"name":      "数据结构",
				"rootPaths": []string{`D:\课程\数据结构`},
				"createdAt": 1798800001000,
				"updatedAt": 1798803601000,
			},
		},
		"project-order":      []string{"p-rm", "p-cn", "p-rm", ""},
		"pinned-project-ids": []string{"p-cn", "p-cn"},
		"project-appearances": map[string]any{
			"p-rm":  map[string]any{"color": "blue", "marker": map[string]any{"kind": "icon", "icon": "code"}},
			"p-cn":  map[string]any{"color": "green", "marker": map[string]any{"kind": "emoji", "emoji": "🌲"}},
			"p-bad": map[string]any{"color": "magenta", "marker": map[string]any{"kind": "icon", "icon": "folder"}},
		},
		"thread-project-assignments": map[string]any{
			"t-1": map[string]any{"projectKind": "local", "projectId": "p-rm", "projectOrigin": "chatgpt"},
			"t-2": map[string]any{"projectKind": "remote", "projectId": "r-1", "hostId": "ssh-1"},
			"t-3": map[string]any{"projectKind": "local", "projectId": "missing"},
			"t-4": map[string]any{"projectKind": "local", "projectId": "p-rm"},
		},
		"projectless-thread-ids": []string{"t-free", "t-1", "t-free"},
		"sidebar-project-thread-orders": map[string]any{
			"p-rm":       map[string]any{"threadIds": []string{"t-1", "t-1"}, "sortKey": "updated_at"},
			"linked:abc": map[string]any{"threadIds": []string{"t-1"}},
			"p-bad-sort": map[string]any{"threadIds": []string{"t-1"}, "sortKey": "manual"},
		},
		// Unrelated sensitive-looking keys that must never appear in exported output.
		"electron-owner-atoms:acc-1": map[string]any{"token": "should-never-leak"},
		"codex-managed-remote-connections": []map[string]any{
			{"host": "secret.example.com"},
		},
		"selected-project": map[string]any{"projectId": "p-cn", "note": "selected-project-secret-value"},
		"thread-workspace-root-hints": map[string]any{
			"t-json-hint": "E:\\hints\\from-json",
			"":            "E:\\ignored\\empty-key",
			"t-empty":     "",
		},
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}

	var a Agent
	snap := a.readOfficialProjectsSnapshot(path)
	if !snap.Available {
		t.Fatalf("expected available=true")
	}
	if len(snap.LocalProjects) != 2 {
		t.Fatalf("expected 2 projects, got %d", len(snap.LocalProjects))
	}
	if len(snap.LocalProjects["p-rm"].RootPaths) != 1 || snap.LocalProjects["p-rm"].RootPaths[0] != `E:\code\multi-platform\CodexRM` {
		t.Fatalf("unexpected rootPaths: %#v", snap.LocalProjects["p-rm"].RootPaths)
	}
	if snap.ProjectAppearances["p-rm"].Marker.Icon != "function" {
		t.Fatalf("expected legacy icon 'code' mapped to 'function', got %q", snap.ProjectAppearances["p-rm"].Marker.Icon)
	}
	if _, bad := snap.ProjectAppearances["p-bad"]; bad {
		t.Fatalf("invalid color appearance should be dropped")
	}
	if len(snap.ThreadProjectAssignments) != 1 || snap.ThreadProjectAssignments["t-4"].ProjectID != "p-rm" {
		t.Fatalf("unexpected assignments: %#v", snap.ThreadProjectAssignments)
	}
	if len(snap.ProjectlessThreadIDs) != 2 || snap.ProjectlessThreadIDs[0] != "t-free" || snap.ProjectlessThreadIDs[1] != "t-1" {
		t.Fatalf("expected projectless IDs [t-free t-1] kept over assignments, got %#v", snap.ProjectlessThreadIDs)
	}
	for _, tid := range snap.ProjectlessThreadIDs {
		if _, ok := snap.ThreadProjectAssignments[tid]; ok {
			t.Fatalf("projectless thread %s also appears in assignments", tid)
		}
	}
	if len(snap.ThreadWorkspaceRootHints) != 1 || snap.ThreadWorkspaceRootHints["t-json-hint"] != `E:\hints\from-json` {
		t.Fatalf("unexpected JSON fallback hints: %#v", snap.ThreadWorkspaceRootHints)
	}
	if snap.ThreadProjectlessOutputDirectories == nil || len(snap.ThreadProjectlessOutputDirectories) != 0 {
		t.Fatalf("expected non-nil empty output directory hints: %#v", snap.ThreadProjectlessOutputDirectories)
	}
	if len(snap.SidebarProjectThreadOrders) != 1 || snap.SidebarProjectThreadOrders["p-rm"].SortKey != "updated_at" {
		t.Fatalf("unexpected thread orders: %#v", snap.SidebarProjectThreadOrders)
	}
	if len(snap.ProjectOrder) != 2 || len(snap.PinnedProjectIDs) != 1 {
		t.Fatalf("expected deduped order/pins, got order=%#v pins=%#v", snap.ProjectOrder, snap.PinnedProjectIDs)
	}

	encoded, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"should-never-leak", "secret-acc", "secret-user", "secret.example.com", "chatGptBacking", "projectOrigin", "selected-project-secret-value", "selected-project"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("exported snapshot leaked forbidden field %q: %s", forbidden, string(encoded))
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"threadWorkspaceRootHints", "threadProjectlessOutputDirectories"} {
		raw, ok := fields[key]
		if !ok || string(raw) == "null" {
			t.Fatalf("expected non-omitempty non-null %s in %s", key, encoded)
		}
	}
}

func TestReadOfficialProjectsSnapshotMissingOrCorrupt(t *testing.T) {
	var a Agent
	missing := a.readOfficialProjectsSnapshot(filepath.Join(t.TempDir(), "missing.json"))
	if missing.Available || len(missing.LocalProjects) != 0 {
		t.Fatalf("expected unavailable empty snapshot, got %#v", missing)
	}
	corruptPath := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{bad json"), 0600); err != nil {
		t.Fatal(err)
	}
	corrupt := a.readOfficialProjectsSnapshot(corruptPath)
	if corrupt.Available || len(corrupt.LocalProjects) != 0 {
		t.Fatalf("expected unavailable empty snapshot on corrupt JSON, got %#v", corrupt)
	}
}

func TestReadOfficialProjectsSnapshotSQLitePrecedenceAndReadOnly(t *testing.T) {
	dir := t.TempDir()
	jsonPath := filepath.Join(dir, ".codex-global-state.json")
	dbPath := filepath.Join(dir, ".codex-global-state.sqlite")

	staleJSON := map[string]any{
		"local-projects": map[string]any{
			"p-json-stale": map[string]any{"id": "p-json-stale", "name": "stale-project-sentinel", "rootPaths": []string{`E:\stale`}},
		},
		"project-order":          []string{"p-json-stale"},
		"pinned-project-ids":     []string{"p-json-fallback-pin"},
		"projectless-thread-ids": []string{"json-pl-only"},
		"thread-project-assignments": map[string]any{
			"t-json-assigned": map[string]any{"projectKind": "local", "projectId": "p-json-stale"},
		},
		"thread-workspace-root-hints": map[string]any{
			"from-json": "E:\\json-hint",
			"t-overlap": "E:\\from-json-old",
		},
		"thread-projectless-output-directories": map[string]any{
			"from-json-out": "E:\\json-out",
		},
		"selected-project": map[string]any{"projectId": "p-json-stale"},
	}
	jsonBytes, err := json.Marshal(staleJSON)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonPath, jsonBytes, 0600); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE settings (
		scope TEXT NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL,
		PRIMARY KEY (scope, key)
	) WITHOUT ROWID`); err != nil {
		t.Fatal(err)
	}
	type row struct{ scope, key, value string }
	rows := []row{
		{"global", "local-projects", `{"p-sqlite":{"id":"p-sqlite","name":"SQLite Project","rootPaths":["E:\\sqlite-proj"],"createdAt":1000,"updatedAt":2000}}`},
		{"global", "project-order", `["p-sqlite"]`},
		{"global", "project-appearances", `{}`},
		{"global", "sidebar-project-thread-orders", `{}`},
		{"global", "thread-project-assignments", `{"t-conflict":{"projectKind":"local","projectId":"p-sqlite"},"t-assigned":{"projectKind":"local","projectId":"p-sqlite"}}`},
		{"global", "projectless-thread-ids", `["t-pl","t-conflict"]`},
		{"global", "remote-projects", `[{"id":"r-1","secret":"remote-secret-from-sqlite"}]`},
		{"global", "selected-project", `{"projectId":"p-sqlite","secret":"selected-secret-from-sqlite"}`},
		{"other", "projectless-thread-ids", `["wrong-scope-sentinel"]`},
		{"global", ownerWorkspaceRootHintsPrefix + "ownerhashA", `{"t-h1":"E:\\hint1","t-overlap":"E:\\from-sqlite-new","t-dup-empty":""}`},
		{"global", ownerWorkspaceRootHintsPrefix + "signed-out", `{"t-h2":"E:\\hint2","t-dup-empty":"E:\\non-empty-wins","t-overlap":""}`},
		{"global", ownerProjectlessOutputDirectoriesPrefix + "ownerhashA", `{"t-h1":"E:\\hint1\\out","t-out-only":"E:\\out-only"}`},
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO settings (scope, key, value) VALUES (?, ?, ?)`, r.scope, r.key, r.value); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	beforeJSON, _ := os.ReadFile(jsonPath)
	beforeDB, _ := os.ReadFile(dbPath)
	statJSONBefore, _ := os.Stat(jsonPath)
	statDBBefore, _ := os.Stat(dbPath)
	entriesBefore, _ := os.ReadDir(dir)

	t.Setenv("CODEX_HOME", dir)
	var a Agent
	res, err := a.projectsRPC("codexrm/projects/list")
	if err != nil {
		t.Fatal(err)
	}
	snap, ok := res.(exportedProjectsSnapshot)
	if !ok {
		t.Fatalf("unexpected projectsRPC result type %T", res)
	}
	if !snap.Available || len(snap.LocalProjects) != 1 || snap.LocalProjects["p-sqlite"].Name != "SQLite Project" {
		t.Fatalf("SQLite local-projects did not win over stale JSON: %#v", snap.LocalProjects)
	}
	if len(snap.ProjectOrder) != 1 || snap.ProjectOrder[0] != "p-sqlite" {
		t.Fatalf("unexpected project order: %#v", snap.ProjectOrder)
	}
	// pinned-project-ids absent from SQLite fixture -> fallback to .json value.
	if len(snap.PinnedProjectIDs) != 1 || snap.PinnedProjectIDs[0] != "p-json-fallback-pin" {
		t.Fatalf("missing SQLite key did not fall back to JSON: %#v", snap.PinnedProjectIDs)
	}
	if len(snap.ThreadProjectAssignments) != 1 || snap.ThreadProjectAssignments["t-assigned"].ProjectID != "p-sqlite" {
		t.Fatalf("unexpected filtered assignments: %#v", snap.ThreadProjectAssignments)
	}
	if len(snap.ProjectlessThreadIDs) != 2 || snap.ProjectlessThreadIDs[0] != "t-pl" || snap.ProjectlessThreadIDs[1] != "t-conflict" {
		t.Fatalf("unexpected projectless IDs: %#v", snap.ProjectlessThreadIDs)
	}
	for _, tid := range snap.ProjectlessThreadIDs {
		if _, assigned := snap.ThreadProjectAssignments[tid]; assigned {
			t.Fatalf("projectless thread %s leaked into assignments", tid)
		}
	}
	wantRootHints := map[string]string{
		"t-h1":        `E:\hint1`,
		"t-h2":        `E:\hint2`,
		"t-overlap":   `E:\from-sqlite-new`,
		"t-dup-empty": `E:\non-empty-wins`,
		"from-json":   `E:\json-hint`,
	}
	if len(snap.ThreadWorkspaceRootHints) != len(wantRootHints) {
		t.Fatalf("unexpected root hint count: %#v", snap.ThreadWorkspaceRootHints)
	}
	for k, v := range wantRootHints {
		if snap.ThreadWorkspaceRootHints[k] != v {
			t.Fatalf("root hint %q = %q, want %q (all=%#v)", k, snap.ThreadWorkspaceRootHints[k], v, snap.ThreadWorkspaceRootHints)
		}
	}
	if snap.ThreadProjectlessOutputDirectories["t-h1"] != `E:\hint1\out` ||
		snap.ThreadProjectlessOutputDirectories["t-out-only"] != `E:\out-only` ||
		snap.ThreadProjectlessOutputDirectories["from-json-out"] != `E:\json-out` ||
		snap.ThreadWorkspaceRootHints["t-h1"] != `E:\hint1` {
		t.Fatalf("output directory hints were mixed or missing: %#v", snap.ThreadProjectlessOutputDirectories)
	}

	encoded, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		"stale-project-sentinel", "remote-secret-from-sqlite", "selected-secret-from-sqlite",
		"selected-project", "ownerhashA", "wrong-scope-sentinel",
	} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("snapshot leaked %q: %s", forbidden, encoded)
		}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &top); err != nil {
		t.Fatal(err)
	}
	if _, ok := top["threadWorkspaceRootHints"]; !ok {
		t.Fatal("missing threadWorkspaceRootHints in JSON")
	}
	if _, ok := top["threadProjectlessOutputDirectories"]; !ok {
		t.Fatal("missing threadProjectlessOutputDirectories in JSON")
	}

	afterJSON, _ := os.ReadFile(jsonPath)
	afterDB, _ := os.ReadFile(dbPath)
	statJSONAfter, _ := os.Stat(jsonPath)
	statDBAfter, _ := os.Stat(dbPath)
	entriesAfter, _ := os.ReadDir(dir)
	if !bytes.Equal(beforeJSON, afterJSON) || !bytes.Equal(beforeDB, afterDB) {
		t.Fatal("fixture bytes changed after read")
	}
	if !statJSONBefore.ModTime().Equal(statJSONAfter.ModTime()) || !statDBBefore.ModTime().Equal(statDBAfter.ModTime()) {
		t.Fatal("fixture mtime changed after read")
	}
	if len(entriesBefore) != len(entriesAfter) {
		t.Fatalf("directory entries changed (journal/wal files created?): %v -> %v", entriesBefore, entriesAfter)
	}
}

func TestReadOfficialProjectsSnapshotSQLiteFallbacks(t *testing.T) {
	dir := t.TempDir()
	jsonPath := filepath.Join(dir, ".codex-global-state.json")
	dbPath := filepath.Join(dir, ".codex-global-state.sqlite")
	payload := `{"local-projects":{"p-json":{"id":"p-json","name":"JSON Only","rootPaths":["E:\\json"]}},"projectless-thread-ids":["t-json"]}`
	if err := os.WriteFile(jsonPath, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, []byte("not a sqlite database"), 0600); err != nil {
		t.Fatal(err)
	}
	var a Agent
	snap := a.readOfficialProjectsSnapshot(jsonPath)
	if !snap.Available || snap.LocalProjects["p-json"].ID != "p-json" || len(snap.ProjectlessThreadIDs) != 1 {
		t.Fatalf("corrupt SQLite did not fall back to JSON: %#v", snap)
	}
	afterDB, _ := os.ReadFile(dbPath)
	if string(afterDB) != "not a sqlite database" {
		t.Fatal("corrupt SQLite file was modified")
	}

	// Valid SQLite with no .json should still yield an available snapshot.
	dir2 := t.TempDir()
	db2, err := sql.Open("sqlite", filepath.Join(dir2, ".codex-global-state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db2.Exec(`CREATE TABLE settings (scope TEXT, key TEXT, value TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db2.Exec(`INSERT INTO settings VALUES ('global', 'projectless-thread-ids', '["t-only-sqlite"]')`); err != nil {
		t.Fatal(err)
	}
	if err := db2.Close(); err != nil {
		t.Fatal(err)
	}
	snap2 := a.readOfficialProjectsSnapshot(filepath.Join(dir2, ".codex-global-state.json"))
	if !snap2.Available || len(snap2.ProjectlessThreadIDs) != 1 || snap2.ProjectlessThreadIDs[0] != "t-only-sqlite" {
		t.Fatalf("expected SQLite-only snapshot, got %#v", snap2)
	}
}
