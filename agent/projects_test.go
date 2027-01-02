package agent

import (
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
		},
		"projectless-thread-ids": []string{"t-free", "t-1", "t-free"},
		"sidebar-project-thread-orders": map[string]any{
			"p-rm":         map[string]any{"threadIds": []string{"t-1", "t-1"}, "sortKey": "updated_at"},
			"linked:abc":   map[string]any{"threadIds": []string{"t-1"}},
			"p-bad-sort":   map[string]any{"threadIds": []string{"t-1"}, "sortKey": "manual"},
		},
		// Unrelated sensitive-looking keys that must never appear in exported output.
		"electron-owner-atoms:acc-1": map[string]any{"token": "should-never-leak"},
		"codex-managed-remote-connections": []map[string]any{
			{"host": "secret.example.com"},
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
	if len(snap.ThreadProjectAssignments) != 1 || snap.ThreadProjectAssignments["t-1"].ProjectID != "p-rm" {
		t.Fatalf("unexpected assignments: %#v", snap.ThreadProjectAssignments)
	}
	if len(snap.ProjectlessThreadIDs) != 1 || snap.ProjectlessThreadIDs[0] != "t-free" {
		t.Fatalf("expected mutually exclusive projectless IDs [t-free], got %#v", snap.ProjectlessThreadIDs)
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
	for _, forbidden := range []string{"should-never-leak", "secret-acc", "secret-user", "secret.example.com", "chatGptBacking", "projectOrigin"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("exported snapshot leaked forbidden field %q: %s", forbidden, string(encoded))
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
