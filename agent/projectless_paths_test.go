package agent

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/google/uuid"
)

const projectlessTestDate = "2026-02-03"

func freezeProjectlessClock() func() {
	original := projectlessClockNow
	projectlessClockNow = func() time.Time {
		return time.Date(2026, time.February, 3, 23, 45, 0, 0, time.Local)
	}
	return func() { projectlessClockNow = original }
}

func newProjectlessTestAgent(t *testing.T) *Agent {
	t.Helper()
	return &Agent{cfg: Config{Cwd: t.TempDir(), DataDir: t.TempDir(), AllowFileManagement: false}}
}

func projectlessTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	return home
}

func callProjectlessPaths(t *testing.T, agent *Agent, params map[string]any) *projectPathsResult {
	t.Helper()
	result, err := agent.workspaceRPC("codexrm/projectless/create-paths", params)
	if err != nil {
		t.Fatalf("create projectless paths for %#v: %v", params, err)
	}
	paths, ok := result.(*projectPathsResult)
	if !ok || paths == nil {
		t.Fatalf("unexpected paths result: %#v", result)
	}
	return paths
}

func checkProjectlessDirs(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != len(names) {
		t.Fatalf("entries in %q: got %v, %v; want directories %v", dir, entries, err, names)
	}
	for index, name := range names {
		if entries[index].Name() != name || !entries[index].IsDir() {
			t.Fatalf("entries in %q: got %v; want directories %v", dir, entries, names)
		}
	}
}

func checkProjectlessLayout(t *testing.T, paths *projectPathsResult, root, name string, split bool) {
	t.Helper()
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	resolvedRoot = cleanLocalDirPath(resolvedRoot)
	cwd := filepath.Join(resolvedRoot, projectlessTestDate, name)
	want := projectPathsResult{Cwd: cwd, OutputDirectory: cwd, WorkspaceRoot: resolvedRoot}
	var subdirs []string
	if split {
		want.OutputDirectory = filepath.Join(cwd, "outputs")
		subdirs = []string{"outputs", "work"}
	}
	if *paths != want {
		t.Fatalf("got paths %+v, want %+v", paths, want)
	}
	checkProjectlessDirs(t, cwd, subdirs...)
}

func TestProjectlessDefaultRootOnlyComputesPath(t *testing.T) {
	agent := newProjectlessTestAgent(t)
	home := projectlessTestHome(t)
	want := filepath.Join(home, "Documents", "Codex")
	if got := defaultProjectlessRootFromHome(home); got != want {
		t.Fatalf("default root = %q, want %q", got, want)
	}
	result, err := agent.workspaceRPC("codexrm/projectless/default-root", nil)
	if err != nil {
		t.Fatal(err)
	}
	data, ok := result.(map[string]any)
	if !ok || len(data) != 1 || data["workspaceRoot"] != want {
		t.Fatalf("unexpected default root: %#v", result)
	}
	checkProjectlessDirs(t, home)
	checkProjectlessDirs(t, agent.cfg.DataDir)
	checkProjectlessDirs(t, agent.cfg.Cwd)

	for _, invalidHome := range []string{"", "relative-home"} {
		t.Setenv("USERPROFILE", invalidHome)
		t.Setenv("HOME", invalidHome)
		if result, err := agent.workspaceRPC("codexrm/projectless/default-root", nil); err == nil || result != nil {
			t.Fatalf("accepted invalid home %q: %#v, %v", invalidHome, result, err)
		}
	}
}

func TestProjectlessSlugRules(t *testing.T) {
	const words = "One two THREE four five six Seven eight"
	for _, test := range []struct {
		name, directoryName string
		explicit            bool
		prompt, want        string
	}{
		{"prompt limit", "unused", false, words, "one-two-three-four-five-six"},
		{"explicit unlimited", words, true, "ignored", "one-two-three-four-five-six-seven-eight"},
		{"exactly six", "", false, "one two three four five 6", "one-two-three-four-five-6"},
		{"explicit empty", "", true, "do not use", "new-chat"},
		{"empty prompt", "", false, "", "new-chat"},
		{"Chinese", "", false, "写个聊天程序", "new-chat"},
		{"symbols", "...///?!", true, "ignored", "new-chat"},
		{"path fragments", "../My Chat: v2", true, "ignored", "my-chat-v2"},
		{"mixed separators", "", false, `A_中文/B\C.12!`, "a-b-c-12"},
		{"long", strings.Repeat("A", 81), true, "", strings.Repeat("a", 80)},
		{"exactly 80", "", false, strings.Repeat("B", 80), strings.Repeat("b", 80)},
		{"keep last hyphen", "", false, strings.Repeat("Z", 79) + " next", strings.Repeat("z", 79) + "-"},
		{"COM0 allowed", "COM0", true, "", "com0"},
		{"LPT10 allowed", "", false, "LPT10", "lpt10"},
		{"device prefix allowed", "con-text", true, "", "con-text"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := projectlessDirectorySlug(test.directoryName, test.explicit, test.prompt)
			if got != test.want {
				t.Fatalf("slug = %q (%d bytes), want %q", got, len(got), test.want)
			}
		})
	}
	devices := []string{"con", "PrN", "AUX", "nul"}
	for number := 1; number <= 9; number++ {
		devices = append(devices, fmt.Sprintf("COM%d", number), fmt.Sprintf("lpt%d", number))
	}
	for _, device := range devices {
		if got := projectlessDirectorySlug(device, true, "ignored"); got != "new-chat" {
			t.Errorf("reserved directoryName %q produced %q", device, got)
		}
		if got := projectlessDirectorySlug("", false, device); got != "new-chat" {
			t.Errorf("reserved prompt %q produced %q", device, got)
		}
	}
}

func TestProjectlessPathsLayoutAndSplit(t *testing.T) {
	defer freezeProjectlessClock()()
	agent := newProjectlessTestAgent(t)
	root := filepath.Join(t.TempDir(), "missing", "nested", "Chat Root")
	params := map[string]any{
		"path": " \t" + root + " ", "directoryName": "../My Chat: v2", "prompt": "ignored", "hostId": "../../remote",
	}
	before := maps.Clone(params)
	paths := callProjectlessPaths(t, agent, params)
	if !maps.Equal(params, before) {
		t.Fatalf("params mutated: %#v, want %#v", params, before)
	}
	checkProjectlessLayout(t, paths, root, "my-chat-v2", true)
	checkProjectlessDirs(t, root, projectlessTestDate)
	checkProjectlessDirs(t, filepath.Join(root, projectlessTestDate), "my-chat-v2")
	checkProjectlessDirs(t, agent.cfg.Cwd)
	if _, err := os.Lstat(filepath.Join(agent.cfg.DataDir, "workspaces.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected workspace registration: %v", err)
	}

	for _, blocked := range []string{"outputs", "work"} {
		t.Run("split failure in "+blocked, func(t *testing.T) {
			cwd := t.TempDir()
			file := filepath.Join(cwd, blocked)
			if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if output := createProjectlessSplitDirectories(cwd); output != cwd {
				t.Fatalf("split failure returned %q instead of %q", output, cwd)
			}
			other := "outputs"
			if blocked == "outputs" {
				other = "work"
			}
			checkProjectlessDirs(t, filepath.Join(cwd, other))
			if content, err := os.ReadFile(file); err != nil || string(content) != "keep" {
				t.Fatalf("overwrote occupied path: %q, %v", content, err)
			}
		})
	}
}

func TestProjectlessPathsNoSplitAndAllEntries(t *testing.T) {
	defer freezeProjectlessClock()()
	agent := newProjectlessTestAgent(t)
	root := t.TempDir()
	params := map[string]any{"path": root, "prompt": "One two three four five six seven", "createSplitDirectories": false}
	const slug = "one-two-three-four-five-six"
	first := callProjectlessPaths(t, agent, params)
	checkProjectlessLayout(t, first, root, slug, false)

	params["projectless"] = true
	second, err := agent.workspaceRPC("codexrm/projects/create-paths", params)
	if err != nil {
		t.Fatal(err)
	}
	checkProjectlessLayout(t, second.(*projectPathsResult), root, slug+"-2", false)
	third, err := agent.projectCreatePaths(params)
	if err != nil {
		t.Fatal(err)
	}
	checkProjectlessLayout(t, third.(*projectPathsResult), root, slug+"-3", false)
	out, rpcErr := callProjectCreatePaths(t, agent, params)
	cwd := filepath.Join(first.WorkspaceRoot, projectlessTestDate, slug+"-4")
	if rpcErr != nil || len(out) != 3 || out["cwd"] != cwd || out["outputDirectory"] != cwd || out["workspaceRoot"] != first.WorkspaceRoot {
		t.Fatalf("unexpected compatibility RPC result: %#v, %v", out, rpcErr)
	}
	checkProjectlessDirs(t, cwd)
	for _, flag := range []any{false, nil} {
		params["projectless"] = flag
		if _, err := agent.projectCreatePaths(params); err == nil {
			t.Fatalf("projectless=%v bypassed the legacy workspace check", flag)
		}
	}
	checkProjectlessDirs(t, agent.cfg.DataDir)
}

func TestProjectlessPathsCollisionAndOccupant(t *testing.T) {
	defer freezeProjectlessClock()()
	agent := newProjectlessTestAgent(t)
	root := t.TempDir()
	dateDir := filepath.Join(root, projectlessTestDate)
	params := map[string]any{"path": root, "directoryName": "Same Chat"}
	for _, name := range []string{"same-chat", "same-chat-2", "same-chat-3"} {
		checkProjectlessLayout(t, callProjectlessPaths(t, agent, params), root, name, true)
	}
	file := filepath.Join(dateDir, "same-chat-4")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	checkProjectlessLayout(t, callProjectlessPaths(t, agent, params), root, "same-chat-5", true)
	if content, err := os.ReadFile(file); err != nil || string(content) != "keep" {
		t.Fatalf("changed occupied file: %q, %v", content, err)
	}
	occupied := filepath.Join(dateDir, "same-chat-6")
	if err := os.Mkdir(occupied, 0700); err != nil {
		t.Fatal(err)
	}
	checkProjectlessLayout(t, callProjectlessPaths(t, agent, params), root, "same-chat-7", true)
	checkProjectlessDirs(t, occupied)

	t.Run("symlink occupant", func(t *testing.T) {
		target := t.TempDir()
		if err := os.Symlink(target, filepath.Join(dateDir, "same-chat-8")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		checkProjectlessLayout(t, callProjectlessPaths(t, agent, params), root, "same-chat-9", true)
		checkProjectlessDirs(t, target)
	})

	t.Run("numbered limit and UUID", func(t *testing.T) {
		for number := 1; number < 100; number++ {
			name := "busy"
			if number > 1 {
				name = fmt.Sprintf("busy-%d", number)
			}
			if err := os.Mkdir(filepath.Join(dateDir, name), 0700); err != nil {
				t.Fatal(err)
			}
		}
		params := map[string]any{"path": root, "prompt": "Busy"}
		checkProjectlessLayout(t, callProjectlessPaths(t, agent, params), root, "busy-100", true)
		paths := callProjectlessPaths(t, agent, params)
		name := filepath.Base(paths.Cwd)
		suffix, ok := strings.CutPrefix(name, "busy-")
		if parsed, err := uuid.Parse(suffix); !ok || err != nil || parsed.String() != suffix {
			t.Fatalf("expected UUID suffix after 100 collisions, got %q", name)
		}
		checkProjectlessLayout(t, paths, root, name, true)
	})
}

func TestProjectlessPathsConcurrent(t *testing.T) {
	defer freezeProjectlessClock()()
	agent := newProjectlessTestAgent(t)
	root := filepath.Join(t.TempDir(), "shared", "chats")
	params := map[string]any{"path": root, "prompt": "Concurrent chat"}
	const workers = 32
	results := make([]struct {
		value any
		err   error
	}, workers)
	start := make(chan struct{})
	var group sync.WaitGroup
	for index := range results {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			results[index].value, results[index].err = agent.workspaceRPC("codexrm/projectless/create-paths", params)
		}()
	}
	close(start)
	group.Wait()
	seen := make(map[string]bool)
	for index, result := range results {
		if result.err != nil {
			t.Fatalf("worker %d: %v", index, result.err)
		}
		paths := result.value.(*projectPathsResult)
		if seen[paths.Cwd] {
			t.Fatalf("worker %d reused %q", index, paths.Cwd)
		}
		seen[paths.Cwd] = true
		checkProjectlessLayout(t, paths, root, filepath.Base(paths.Cwd), true)
	}
	for number := 1; number <= workers; number++ {
		name := "concurrent-chat"
		if number > 1 {
			name = fmt.Sprintf("concurrent-chat-%d", number)
		}
		if _, err := os.Stat(filepath.Join(root, projectlessTestDate, name)); err != nil {
			t.Fatalf("missing concurrent allocation %q: %v", name, err)
		}
	}
}

func TestProjectlessPathsRejectInvalidInput(t *testing.T) {
	agent := newProjectlessTestAgent(t)
	home := projectlessTestHome(t)
	parent := t.TempDir()
	root := filepath.Join(parent, "must-not-exist")
	requireInvalid := func(method string, params map[string]any, message string) {
		t.Helper()
		result, err := agent.workspaceRPC(method, params)
		rpcErr, ok := err.(*appserver.RPCError)
		if result != nil || !ok || rpcErr.Code != -32602 || rpcErr.Message != message {
			t.Fatalf("%s %#v: got %#v, %v; want -32602 %q", method, params, result, err, message)
		}
	}
	const method = "codexrm/projectless/create-paths"
	for _, path := range []string{"~", " ~/a ", `~\a`} {
		requireInvalid(method, map[string]any{"path": path}, "项目外目录必须是绝对路径，不支持波浪号前缀")
	}
	for _, path := range []string{"relative/path", `\\server\share`, "//server/share", root + "\x00invalid"} {
		requireInvalid(method, map[string]any{"path": path}, "请输入本机绝对工作区路径")
	}
	for _, test := range []struct {
		field string
		value any
		want  string
	}{
		{"createSplitDirectories", "yes", "createSplitDirectories 必须是布尔值"},
		{"prompt", 123, "prompt 必须是字符串"},
		{"directoryName", 456, "directoryName 必须是字符串"},
		{"hostId", 789, "hostId 必须是字符串"},
		{"path", 999, "path 必须是字符串"},
	} {
		params := map[string]any{"path": root, "directoryName": "explicit"}
		params[test.field] = test.value
		requireInvalid(method, params, test.want)
	}
	requireInvalid("codexrm/projects/create-paths", map[string]any{"projectless": "true"}, "projectless 必须是布尔值")
	checkProjectlessDirs(t, parent)
	checkProjectlessDirs(t, home)
	checkProjectlessDirs(t, agent.cfg.Cwd)

	defer freezeProjectlessClock()()
	for _, file := range []string{root, filepath.Join(parent, projectlessTestDate)} {
		if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		path := file
		if file != root {
			path = parent
		}
		result, err := agent.workspaceRPC(method, map[string]any{"path": path})
		var rpcErr *appserver.RPCError
		if result != nil || err == nil || errors.As(err, &rpcErr) {
			t.Fatalf("expected IO error for occupied %q, got %#v, %v", file, result, err)
		}
		if content, err := os.ReadFile(file); err != nil || string(content) != "keep" {
			t.Fatalf("changed file %q: %q, %v", file, content, err)
		}
	}
}

func TestProjectlessPathsRejectPrivateDataDir(t *testing.T) {
	agent := newProjectlessTestAgent(t)
	parent := t.TempDir()
	private := filepath.Join(parent, "state")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	agent.cfg.DataDir = private
	for _, root := range []string{private, filepath.Join(private, "missing", "child"), parent} {
		result, err := agent.workspaceRPC("codexrm/projectless/create-paths", map[string]any{"path": root})
		if result != nil || !errors.Is(err, errDirectFilePrivate) {
			t.Fatalf("private overlap %q: got %#v, %v", root, result, err)
		}
		checkProjectlessDirs(t, private)
		checkProjectlessDirs(t, parent, "state")
	}
	t.Run("private parent alias", func(t *testing.T) {
		alias := filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(private, alias); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		root := filepath.Join(alias, "missing", "child")
		result, err := agent.workspaceRPC("codexrm/projectless/create-paths", map[string]any{"path": root})
		if result != nil || !errors.Is(err, errDirectFilePrivate) {
			t.Fatalf("private path through alias: got %#v, %v", result, err)
		}
		checkProjectlessDirs(t, private)
	})
}

func TestProjectlessPathsRejectSymlinkRoot(t *testing.T) {
	defer freezeProjectlessClock()()
	agent := newProjectlessTestAgent(t)
	target := t.TempDir()
	parent := t.TempDir()
	link := filepath.Join(parent, "linked-root")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(parent, projectlessTestDate)); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{link, parent} {
		result, err := agent.workspaceRPC("codexrm/projectless/create-paths", map[string]any{"path": root})
		if err == nil || result != nil {
			t.Fatalf("followed a symlink at root or date under %q: %#v, %v", root, result, err)
		}
		checkProjectlessDirs(t, target)
	}
	paths := callProjectlessPaths(t, agent, map[string]any{"path": filepath.Join(link, "nested")})
	checkProjectlessLayout(t, paths, filepath.Join(target, "nested"), "new-chat", true)
}

func TestProjectlessPathsExtendedAndNormalizedWindowsPath(t *testing.T) {
	defer freezeProjectlessClock()()
	agent := newProjectlessTestAgent(t)
	parent := t.TempDir()
	root := filepath.Join(parent, "nested", "chats")
	inputs := []string{root, filepath.ToSlash(root), filepath.ToSlash(parent) + "//nested///./chats/"}
	if runtime.GOOS == "windows" {
		volume := filepath.VolumeName(root)
		inputs = append(inputs, parent+`\\nested\\chats\`, `\\?\`+root,
			strings.ToLower(volume)+root[len(volume):], strings.ToUpper(volume)+root[len(volume):])
	}
	for index, input := range inputs {
		name := fmt.Sprintf("normalized-%d", index)
		paths := callProjectlessPaths(t, agent, map[string]any{"path": input, "directoryName": name})
		if strings.HasPrefix(paths.WorkspaceRoot, `\\?\`) || paths.WorkspaceRoot != filepath.Clean(paths.WorkspaceRoot) {
			t.Fatalf("input %q produced unnormalized root %q", input, paths.WorkspaceRoot)
		}
		checkProjectlessLayout(t, paths, root, name, true)
	}
}

func TestProjectlessPathsNilAndEmptyParams(t *testing.T) {
	defer freezeProjectlessClock()()
	agent := newProjectlessTestAgent(t)
	home := projectlessTestHome(t)
	root := filepath.Join(home, "Documents", "Codex")
	for _, test := range []struct {
		params map[string]any
		name   string
	}{
		{nil, "new-chat"},
		{map[string]any{}, "new-chat-2"},
		{map[string]any{"path": nil, "directoryName": nil, "prompt": nil, "hostId": nil, "createSplitDirectories": nil}, "new-chat-3"},
		{map[string]any{"path": " \t", "directoryName": nil, "prompt": "Use this prompt", "hostId": "../../remote"}, "use-this-prompt"},
		{map[string]any{"directoryName": "", "prompt": "ignored"}, "new-chat-4"},
		{map[string]any{"prompt": "Host test", "hostId": agent.cfg.DataDir}, "host-test"},
	} {
		before := maps.Clone(test.params)
		paths := callProjectlessPaths(t, agent, test.params)
		checkProjectlessLayout(t, paths, root, test.name, true)
		if !maps.Equal(test.params, before) {
			t.Fatalf("params mutated: got %#v, want %#v", test.params, before)
		}
	}
	checkProjectlessDirs(t, agent.cfg.Cwd)
	checkProjectlessDirs(t, agent.cfg.DataDir)
}

func TestLegacyProjectCreatePathsStillWorks(t *testing.T) {
	agent := newProjectlessTestAgent(t)
	root := agent.cfg.Cwd
	const name = "Keep_My-Case"
	cwd := filepath.Join(root, name)
	for _, params := range []map[string]any{
		{"directoryName": name},
		{"directoryName": name, "projectless": false, "prompt": "ignored", "createSplitDirectories": true},
		{"directoryName": name, "projectless": nil},
	} {
		out, rpcErr := callProjectCreatePaths(t, agent, params)
		if rpcErr != nil || len(out) != 3 || out["cwd"] != cwd || out["outputDirectory"] != cwd || out["workspaceRoot"] != root {
			t.Fatalf("legacy create-paths %#v: %#v, %v", params, out, rpcErr)
		}
	}
	for _, params := range []map[string]any{
		{"directoryName": "My Chat: v2"},
		{"directoryName": "My Chat: v2", "projectless": false},
		{"directoryName": "outside", "projectless": false, "path": t.TempDir()},
	} {
		if out, rpcErr := callProjectCreatePaths(t, agent, params); rpcErr == nil || rpcErr.Code != -32602 || out != nil {
			t.Fatalf("legacy validation bypassed for %#v: %#v, %v", params, out, rpcErr)
		}
	}
	checkProjectlessDirs(t, root, name)
	checkProjectlessDirs(t, cwd)
	checkProjectlessDirs(t, agent.cfg.DataDir)
}
