package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func newWorkspaceDiffRepo(t *testing.T) (string, func(...string) string, func(string, string)) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git is required for this test")
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	path := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = path
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s: %v", args, output, err)
		}
		return strings.TrimSpace(string(output))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(path, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "--quiet")
	return path, run, write
}

func TestWorkspaceDiffReadsScopedGitChanges(t *testing.T) {
	repo, run, write := newWorkspaceDiffRepo(t)
	path := filepath.Join(repo, "scope")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	write("outside.txt", "ignore\n")
	write("scope/example.txt", "before\n")
	write("scope/data.bin", "\x00before")
	write("scope/old.txt", "move me\n")
	run("add", ".")
	tree := run("write-tree")
	head := run("-c", "user.email=qa@example.invalid", "-c", "user.name=CodexRM QA", "commit-tree", tree, "-m", "fixture")
	run("update-ref", "HEAD", head)
	write("outside.txt", "unrelated\n")
	write("outside-new.txt", "untracked\n")
	write("scope/example.txt", "after\nextra\n")
	write("scope/data.bin", "\x00after")
	run("mv", "scope/old.txt", "scope/renamed file.txt")
	write("scope/new.txt", "untracked\n")
	a := &Agent{cfg: Config{Cwd: path, DataDir: t.TempDir()}}
	ctx := context.Background()
	result, err := a.workspaceDiff(ctx, nil, map[string]any{"workspace": path})
	if err != nil {
		t.Fatal(err)
	}
	if patch := result["diff"].(string); !strings.Contains(patch, "+after") || !strings.Contains(patch, "-before") || strings.Contains(patch, "outside.txt") {
		t.Fatalf("unexpected patch: %q", patch)
	}
	if files := result["untracked"].([]string); len(files) != 1 || files[0] != "new.txt" {
		t.Fatalf("unexpected untracked files: %v", files)
	}
	want := []workspaceDiffFile{
		{Path: "data.bin", Binary: true},
		{Path: "example.txt", Added: 2, Deleted: 1},
		{Path: "renamed file.txt"},
	}
	if got := result["files"].([]workspaceDiffFile); !slices.Equal(got, want) {
		t.Fatalf("files = %+v, want %+v", got, want)
	}
	if result["summary"] != (workspaceDiffSummary{Files: 3, Added: 2, Deleted: 1, Untracked: 1}) {
		t.Fatalf("summary = %+v", result["summary"])
	}
	for _, params := range []map[string]any{
		{"workspace": repo}, {"workspace": repo, "summaryOnly": true}, {"workspace": repo, "allowTruncated": true},
	} {
		if _, err := a.workspaceDiff(ctx, nil, params); err == nil {
			t.Fatal("accepted a path outside configured workspaces")
		}
	}
}

func TestWorkspaceDiffLargePatchBeforeFirstCommit(t *testing.T) {
	path, run, write := newWorkspaceDiffRepo(t)
	const lines = workspaceDiffLimit / 8
	write("large.txt", strings.Repeat("甲乙丙\n", lines))
	write("z.txt", "last\n")
	run("add", "large.txt", "z.txt")
	write("new.txt", "untracked\n")
	a := &Agent{cfg: Config{Cwd: path, DataDir: t.TempDir()}}
	ctx := t.Context()
	if _, err := a.workspaceDiff(ctx, nil, map[string]any{"workspace": path}); err == nil || err.Error() != "改动内容超过 512 KiB，请在电脑端查看" {
		t.Fatalf("expected original size limit error, got %v", err)
	}
	for _, option := range []string{"summaryOnly", "allowTruncated"} {
		t.Run(option, func(t *testing.T) {
			result, err := a.workspaceDiff(ctx, nil, map[string]any{"workspace": path, option: true})
			if err != nil {
				t.Fatal(err)
			}
			want := []workspaceDiffFile{{Path: "large.txt", Added: lines}, {Path: "z.txt", Added: 1}}
			if !slices.Equal(result["files"].([]workspaceDiffFile), want) ||
				result["summary"] != (workspaceDiffSummary{Files: 2, Added: lines + 1, Untracked: 1}) ||
				!slices.Equal(result["untracked"].([]string), []string{"new.txt"}) {
				t.Fatalf("incomplete stats: %+v %+v %v", result["summary"], result["files"], result["untracked"])
			}
			if option == "summaryOnly" {
				if _, ok := result["diff"]; ok || result["truncated"] != nil {
					t.Fatal("summary-only response included a patch or truncation flag")
				}
				return
			}
			patch := result["diff"].(string)
			if result["truncated"] != true || len(patch) > workspaceDiffLimit || len(patch) <= workspaceDiffLimit-len("+甲乙丙\n") ||
				!utf8.ValidString(patch) || !strings.HasSuffix(patch, "+甲乙丙\n") {
				t.Fatalf("invalid truncated patch: truncated=%v bytes=%d", result["truncated"], len(patch))
			}
		})
	}
}

func TestWorkspaceDiffCleanSummaryJSON(t *testing.T) {
	path, _, _ := newWorkspaceDiffRepo(t)
	a := &Agent{cfg: Config{Cwd: path, DataDir: t.TempDir()}}
	result, err := a.workspaceDiff(t.Context(), nil, map[string]any{"workspace": path, "allowTruncated": true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"diff":"","files":[],"summary":{"files":0,"added":0,"deleted":0,"untracked":0},"untracked":null}` {
		t.Fatalf("unexpected clean response: %s", data)
	}
}

func TestWorkspaceDiffNumstatPaths(t *testing.T) {
	files, err := parseWorkspaceNumstat("12\t7\twith\ttab\n.txt\x00-\t-\t\x00old\x00新\n名字\x000\t4\tlast\x00")
	want := []workspaceDiffFile{
		{Path: "with\ttab\n.txt", Added: 12, Deleted: 7},
		{Path: "新\n名字", Binary: true},
		{Path: "last", Deleted: 4},
	}
	if err != nil || !slices.Equal(files, want) {
		t.Fatalf("parsed files = %+v, err = %v", files, err)
	}
	for _, raw := range []string{"1\t2\tmissing-nul", "1\t2\x00", "0\t0\t\x00old\x00", "-\t1\tfile\x00", "1\t-1\tfile\x00"} {
		if _, err := parseWorkspaceNumstat(raw); err == nil {
			t.Errorf("accepted malformed numstat %q", raw)
		}
	}
}
