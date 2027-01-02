package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/protocol"
)

func callProjectCreatePaths(t *testing.T, a *Agent, params map[string]any) (map[string]any, *appserver.RPCError) {
	t.Helper()
	var resp struct {
		Result json.RawMessage     `json:"result"`
		Error  *appserver.RPCError `json:"error"`
	}
	a.handle(t.Context(), nil, func(env protocol.Envelope) error {
		return json.Unmarshal(env.Message, &resp)
	}, protocol.Envelope{ClientID: "client", Message: mustJSON(map[string]any{
		"id": 1, "method": "codexrm/projects/create-paths", "params": params,
	})}, nil)
	if resp.Error != nil {
		return nil, resp.Error
	}
	var out map[string]any
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		t.Fatalf("invalid result JSON %s: %v", resp.Result, err)
	}
	return out, nil
}

func TestProjectCreatePathsValid(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	a := &Agent{cfg: Config{Cwd: root, DataDir: dataDir, AllowFileManagement: false}}

	out, rpcErr := callProjectCreatePaths(t, a, map[string]any{
		"path": root, "directoryName": "demo-chat", "hostId": "local",
	})
	if rpcErr != nil {
		t.Fatalf("create-paths failed with file management off: %v", rpcErr)
	}
	wantCwd := filepath.Join(root, "demo-chat")
	if len(out) != 3 || out["cwd"] != wantCwd || out["outputDirectory"] != wantCwd || out["workspaceRoot"] != root {
		t.Fatalf("unexpected paths payload: %#v", out)
	}
	if st, err := os.Stat(wantCwd); err != nil || !st.IsDir() {
		t.Fatalf("expected existing cwd directory: %v", err)
	}

	// path and directoryName omitted defaults to the agent workspace root.
	out, rpcErr = callProjectCreatePaths(t, a, map[string]any{})
	if rpcErr != nil {
		t.Fatalf("default create-paths failed: %v", rpcErr)
	}
	if _, ok := out["cwd"].(string); !ok || out["workspaceRoot"] != root {
		t.Fatalf("default paths not rooted at workspace: %#v", out)
	}

	// Direct workspaceRPC entry point and non-ASCII names also work.
	res, err := a.workspaceRPC("codexrm/projects/create-paths", map[string]any{"directoryName": "项目乙"})
	if err != nil {
		t.Fatal(err)
	}
	paths, ok := res.(*projectPathsResult)
	if !ok || paths.Cwd != filepath.Join(root, "项目乙") || paths.OutputDirectory != paths.Cwd || paths.WorkspaceRoot != root {
		t.Fatalf("unexpected workspaceRPC result: %#v", res)
	}

	// It creates a chat's own directory, not directory browsing or pinned workspaces.
	if _, err := a.workspaceRPC("codexrm/fs/list", map[string]any{}); !errors.Is(err, errFileManagementDisabled) {
		t.Fatalf("fs/list must still require file management, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "workspaces.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("create-paths must not pin workspaces.json: %v", err)
	}
}

func TestProjectCreatePathsEmptyDirectoryName(t *testing.T) {
	root := t.TempDir()
	a := &Agent{cfg: Config{Cwd: root, DataDir: t.TempDir()}}

	seen := map[string]bool{}
	for _, name := range []string{"", "   ", "\t"} {
		out, rpcErr := callProjectCreatePaths(t, a, map[string]any{"directoryName": name})
		if rpcErr != nil {
			t.Fatalf("empty directoryName %q failed: %v", name, rpcErr)
		}
		cwd, _ := out["cwd"].(string)
		checkGeneratedProjectDir(t, root, cwd, out)
		if seen[cwd] {
			t.Fatalf("duplicate generated directory %q", cwd)
		}
		seen[cwd] = true
	}

	// Concurrent generation must allocate distinct safe directories.
	const workers = 16
	results := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := a.workspaceRPC("codexrm/projects/create-paths", map[string]any{"directoryName": ""})
			if err != nil {
				errs[i] = err
				return
			}
			results[i] = res.(*projectPathsResult).Cwd
		}(i)
	}
	wg.Wait()
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("concurrent create %d failed: %v", i, errs[i])
		}
		if seen[results[i]] {
			t.Fatalf("reused directory %q", results[i])
		}
		seen[results[i]] = true
		checkGeneratedProjectDir(t, root, results[i], map[string]any{
			"cwd": results[i], "outputDirectory": results[i], "workspaceRoot": root,
		})
	}
}

func checkGeneratedProjectDir(t *testing.T, root, cwd string, out map[string]any) {
	t.Helper()
	if cwd == "" || filepath.Dir(cwd) != root || !pathInside(root, cwd) {
		t.Fatalf("generated cwd escapes root: root=%q cwd=%q", root, cwd)
	}
	if out["workspaceRoot"] != root || out["outputDirectory"] != cwd {
		t.Fatalf("unexpected generated payload: %#v", out)
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		t.Fatalf("generated directory missing: %v", err)
	}
	base := filepath.Base(cwd)
	if safe, err := sanitizeProjectDirectoryName(base); err != nil || safe != base {
		t.Fatalf("generated unsafe folder name %q: %v", base, err)
	}
}

func TestProjectCreatePathsRejectsUnsafeInput(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	dataDir := filepath.Join(root, "agent-state")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "settings.json"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	a := &Agent{cfg: Config{Cwd: root, DataDir: dataDir, AllowFileManagement: true}}

	badNames := []string{
		"..", ".", "../evil", `..\evil`, "a/b", `a\b`, `C:\Windows`, "C:evil", "/abs", `\abs`,
		`\\server\share`, "//server/share", "CON", "con", "Con.txt", "PRN", "AUX", "NUL",
		"CLOCK$", "COM1", "com9.txt", "LPT1", "lpt9", ".git", ".hidden", "trailing.", "trailing ",
		"bad\x00name", "bad\tname", "bad\x7fname", "a|b", "a<b", "a>b", "a?b", `a"b`, "a*b", "a:b",
	}
	before, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range badNames {
		res, err := a.workspaceRPC("codexrm/projects/create-paths", map[string]any{"directoryName": name})
		if err == nil || res != nil {
			t.Fatalf("accepted unsafe directoryName %q -> %#v (%v)", name, res, err)
		}
		after, readErr := os.ReadDir(root)
		if readErr != nil || len(after) != len(before) {
			t.Fatalf("rejected name %q still mutated root entries", name)
		}
		if _, statErr := os.Stat(outside + "/evil"); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("escape created directory outside workspace: %v", statErr)
		}
	}
	for _, params := range []map[string]any{
		{"directoryName": 123},
		{"path": 123, "directoryName": "ok"},
		{"hostId": true, "directoryName": "ok"},
	} {
		if _, err := a.workspaceRPC("codexrm/projects/create-paths", params); err == nil {
			t.Fatalf("accepted wrong param types: %#v", params)
		}
	}

	for _, badPath := range []string{
		outside, "relative/path", `C:\Windows`, "//127.0.0.1/share", dataDir, filepath.Join(dataDir, "sub"),
	} {
		out, rpcErr := callProjectCreatePaths(t, a, map[string]any{"path": badPath, "directoryName": "sub"})
		if rpcErr == nil || out != nil {
			t.Fatalf("accepted unsafe path %q -> %#v (%v)", badPath, out, rpcErr)
		}
	}
	// Chat directory name must not overlap Agent's private data directory either.
	if _, err := a.workspaceRPC("codexrm/projects/create-paths", map[string]any{"path": root, "directoryName": "agent-state"}); err == nil {
		t.Fatal("allowed chat directory overlapping Agent DataDir")
	}
	entries, _ := os.ReadDir(dataDir)
	if len(entries) != 1 || entries[0].Name() != "settings.json" {
		t.Fatalf("Agent DataDir contents were modified: %+v", entries)
	}

	// Symlinked subdirectory inside an allowed root must not redirect creation outside.
	linkSub := filepath.Join(root, "escape-link")
	if err := os.Symlink(outside, linkSub); err != nil {
		t.Logf("symlink creation unavailable, skipping symlink path case: %v", err)
	} else {
		if _, err := a.workspaceRPC("codexrm/projects/create-paths", map[string]any{
			"path": linkSub, "directoryName": "pwn",
		}); err == nil {
			t.Fatal("followed symlinked workspace path outside allowed root")
		}
		if _, err := os.Stat(filepath.Join(outside, "pwn")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("symlink escape created directory in outside target")
		}
	}
}

func TestProjectCreatePathsIdempotency(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	a := &Agent{cfg: Config{Cwd: root, DataDir: t.TempDir()}}

	first, rpcErr := callProjectCreatePaths(t, a, map[string]any{"path": root, "directoryName": "repeat-me"})
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	marker := filepath.Join(first["cwd"].(string), "keep.txt")
	if err := os.WriteFile(marker, []byte("existing work"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		again, rpcErr := callProjectCreatePaths(t, a, map[string]any{"directoryName": "repeat-me"})
		if rpcErr != nil {
			t.Fatalf("repeat call %d failed: %v", i, rpcErr)
		}
		if again["cwd"] != first["cwd"] || again["workspaceRoot"] != first["workspaceRoot"] || again["outputDirectory"] != first["outputDirectory"] {
			t.Fatalf("non-idempotent result: %#v vs %#v", again, first)
		}
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "existing work" {
		t.Fatalf("repeated call clobbered existing directory contents: %q %v", b, err)
	}

	// Existing regular file or symlink at target name must be rejected safely.
	if err := os.WriteFile(filepath.Join(root, "file-chat"), []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.workspaceRPC("codexrm/projects/create-paths", map[string]any{"directoryName": "file-chat"}); err == nil {
		t.Fatal("reused a regular file as chat directory")
	}
	linkPath := filepath.Join(root, "link-chat")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Logf("symlink creation unavailable, skipping target symlink case: %v", err)
	} else {
		if _, err := a.workspaceRPC("codexrm/projects/create-paths", map[string]any{"directoryName": "link-chat"}); err == nil {
			t.Fatal("accepted symlink as chat directory")
		}
		entries, _ := os.ReadDir(outside)
		if len(entries) != 0 {
			t.Fatalf("wrote into symlink target: %+v", entries)
		}
	}

	// A pinned saved workspace is a valid parent root even with file management off.
	savedRoot := t.TempDir()
	noBrowse := &Agent{cfg: Config{Cwd: root, DataDir: t.TempDir(), AllowFileManagement: false}}
	if _, err := noBrowse.workspaceRPC("codexrm/workspace/add", map[string]any{"path": savedRoot}); err != nil {
		t.Fatal(err)
	}
	out, rpcErr := callProjectCreatePaths(t, noBrowse, map[string]any{"path": savedRoot, "directoryName": "from-saved-ws"})
	if rpcErr != nil || out["cwd"] != filepath.Join(savedRoot, "from-saved-ws") || out["workspaceRoot"] != savedRoot {
		t.Fatalf("saved workspace root not accepted: %#v, %v", out, rpcErr)
	}
}
