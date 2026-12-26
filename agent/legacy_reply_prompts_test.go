package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const oldManagedPrompt = replyButtonsStart + "\n" + replyButtonsBody + "\n" + replyButtonsEnd

func writePromptFixture(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func checkPromptFixture(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("%s: got %q, %v, want %q", path, got, err, want)
	}
}

func TestMigrateReplyPrompts(t *testing.T) {
	a := &Agent{cfg: Config{Cwd: t.TempDir(), DataDir: t.TempDir()}}
	project, empty, outside := t.TempDir(), t.TempDir(), t.TempDir()
	if err := saveWorkspaceList(filepath.Join(a.cfg.DataDir, "workspaces.json"), []workspace{{Path: project}, {Path: empty}}); err != nil {
		t.Fatal(err)
	}
	rules := filepath.Join(a.cfg.Cwd, "AGENTS.md")
	normal, override := filepath.Join(project, "AGENTS.md"), filepath.Join(project, "AGENTS.override.md")
	other := filepath.Join(outside, "AGENTS.md")
	base := "\ufeff# Rules\r\nKeep this."
	suffix := "\n## Added later\n"
	writePromptFixture(t, rules, base+"\r\n\r\n"+strings.ReplaceAll(oldManagedPrompt, "\n", "\r\n")+"\r\n"+suffix)
	writePromptFixture(t, normal, "\n\n"+oldManagedPrompt+"\n")
	writePromptFixture(t, override, base+"\n\n"+androidReplyPrompt+"\n\n\n"+oldManagedPrompt)
	writePromptFixture(t, other, oldManagedPrompt)
	if err := a.migrateReplyPrompts(); err != nil {
		t.Fatal(err)
	}
	checkPromptFixture(t, rules, base+suffix)
	checkPromptFixture(t, normal, "")
	checkPromptFixture(t, override, base)
	checkPromptFixture(t, other, oldManagedPrompt)
	if _, err := os.Stat(filepath.Join(empty, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatal("created an instruction file")
	}

	// A later start must not rewrite files the user adds after the migration.
	writePromptFixture(t, normal, androidReplyPrompt)
	if err := a.migrateReplyPrompts(); err != nil {
		t.Fatal(err)
	}
	checkPromptFixture(t, normal, androidReplyPrompt)
	if _, err := a.workspaceRPC("codexrm/workspace/replyButtons", map[string]any{"path": project, "enabled": true}); err == nil {
		t.Fatal("retired method is still accepted")
	}
	checkPromptFixture(t, normal, androidReplyPrompt)
}

func TestMigrateReplyPromptsRetriesOfflineProject(t *testing.T) {
	a := &Agent{cfg: Config{Cwd: t.TempDir(), DataDir: t.TempDir()}}
	offline := filepath.Join(t.TempDir(), "offline")
	if err := saveWorkspaceList(filepath.Join(a.cfg.DataDir, "workspaces.json"), []workspace{{Path: offline}}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.cfg.Cwd, "AGENTS.md")
	writePromptFixture(t, path, androidReplyPrompt)
	if err := a.migrateReplyPrompts(); err == nil {
		t.Fatal("missed offline project")
	}
	checkPromptFixture(t, path, "")
	if err := os.Mkdir(offline, 0700); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(offline, "AGENTS.md")
	writePromptFixture(t, path, oldManagedPrompt)
	if err := a.migrateReplyPrompts(); err != nil {
		t.Fatal(err)
	}
	checkPromptFixture(t, path, "")
}

func TestMigrateReplyPromptsPreservesUserRules(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "AGENTS.md")
	for _, text := range []string{
		"My codexrm-actions instructions\n",
		replyButtonsStart + "\nuser content\n" + replyButtonsEnd,
		replyButtonsStart + "\n" + replyButtonsBody,
		strings.Replace(androidReplyPrompt, "CodexRM", "Custom", 1),
		"## CodexRM Android 回复按钮（可选）\nMy own rule",
	} {
		writePromptFixture(t, path, text)
		if err := cleanReplyPromptFile(path); err != nil {
			t.Fatal(err)
		}
		checkPromptFixture(t, path, text)
	}
	a := &Agent{cfg: Config{Cwd: dir, DataDir: t.TempDir(), AppServerURL: "ws://remote"}}
	writePromptFixture(t, path, oldManagedPrompt)
	if err := a.migrateReplyPrompts(); err != nil {
		t.Fatal(err)
	}
	checkPromptFixture(t, path, oldManagedPrompt)
	a.cfg.AppServerURL = ""
	if err := a.migrateReplyPrompts(); err != nil {
		t.Fatal(err)
	}
	checkPromptFixture(t, path, "")
}

func TestMigrateReplyPromptsDoesNotFollowInstructionSymlink(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	outside := filepath.Join(second, "AGENTS.md")
	const original = "separate folder rules"
	if err := os.WriteFile(outside, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(first, "AGENTS.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := cleanReplyPromptFile(filepath.Join(first, "AGENTS.md")); err == nil {
		t.Fatal("modified a symlink")
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != original {
		t.Fatalf("outside file modified: %s, %v", got, err)
	}
}
