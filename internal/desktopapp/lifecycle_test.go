package desktopapp

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMockThreadLifecycle(t *testing.T) {
	d := startDesktop(t, t.TempDir())
	ws := d.socket()
	path := t.TempDir()
	var created struct{ Thread thread }
	d.call("POST", "threads", object{"cwd": path, "title": "Test", "sandbox": "read-only", "model": "mock-codex", "effort": "medium"}, &created)
	id := created.Thread.ID
	if id == "" || created.Thread.Title != "Test" || created.Thread.Model != "mock-codex" {
		t.Fatal("thread creation")
	}
	route := "threads/" + id
	var list struct {
		Threads []thread
		Total   int
		HasMore bool
	}
	d.call("GET", "threads?cwd="+url.QueryEscape(path)+"&query=test&limit=1", nil, &list)
	if list.Total != 1 || len(list.Threads) != 1 || list.Threads[0].ID != id || list.HasMore {
		t.Fatal("thread list")
	}
	var reply struct {
		OK     bool
		TurnID string
	}
	d.call("POST", route+"/messages", object{"text": "hello", "attachments": []attachment{{Name: "notes.txt", MimeType: "text/plain", DataBase64: "ZGVtbw=="}}}, &reply)
	if !reply.OK || reply.TurnID == "" {
		t.Fatal("turn not started")
	}
	if waitEvent(t, ws, "turn.started")["turnId"] != reply.TurnID {
		t.Fatal("incorrect turn ID")
	}
	waitEvent(t, ws, "message.user")
	if waitEvent(t, ws, "message.delta")["delta"] == "" {
		t.Fatal("empty delta")
	}
	done := waitEvent(t, ws, "message.completed")
	msg := done["message"].(map[string]any)
	if msg["role"] != "assistant" || !strings.Contains(msg["text"].(string), "hello") {
		t.Fatal("missing assistant message")
	}
	if waitEvent(t, ws, "turn.completed")["status"] != "completed" {
		t.Fatal("turn failed")
	}
	var detail struct {
		Thread                          thread
		Messages                        []message
		PendingApprovals, PendingInputs []object
	}
	d.call("GET", route, nil, &detail)
	if len(detail.Messages) != 2 || detail.Messages[0].Text != "hello" || len(detail.Messages[0].Attachments) != 1 || detail.Messages[1].Text != msg["text"] {
		t.Fatal("history differs from streamed response")
	}
	d.call("POST", route+"/messages", object{"text": "approval question"}, nil)
	req := waitEvent(t, ws, "approval.requested")["approval"].(map[string]any)
	d.call("GET", route, nil, &detail)
	if !detail.Thread.HasApproval || len(detail.PendingApprovals) != 1 {
		t.Fatal("pending approval missing")
	}
	approval := "approvals/" + req["id"].(string)
	d.request("POST", approval, object{"decision": "invalid"}, "bearer", 400, nil)
	d.call("POST", approval, object{"decision": "accept"}, nil)
	waitEvent(t, ws, "approval.resolved")
	question := waitEvent(t, ws, "userInput.requested")["request"].(map[string]any)
	d.call("GET", route, nil, &detail)
	if !detail.Thread.HasUserInput || len(detail.PendingInputs) != 1 {
		t.Fatal("pending questions missing")
	}
	d.call("POST", "user-input/"+question["id"].(string), object{"answers": object{"approach": "go", "details": []string{"ok"}}}, nil)
	waitEvent(t, ws, "userInput.resolved")
	waitEvent(t, ws, "turn.completed")
	d.call("POST", route+"/messages", object{"text": "interrupt me"}, nil)
	waitEvent(t, ws, "message.delta")
	d.call("POST", route+"/interrupt", nil, nil)
	if waitEvent(t, ws, "turn.completed")["status"] != "interrupted" {
		t.Fatal("interrupt failed")
	}
	d.call("PATCH", route, object{"title": "Renamed", "pinned": true}, nil)
	d.call("GET", route, nil, &detail)
	if !detail.Thread.Pinned || detail.Thread.Title != "Renamed" {
		t.Fatal("patch not reflected in read")
	}
	d.call("POST", route+"/archive", object{"archived": true}, nil)
	d.call("GET", "threads?archived=true", nil, &list)
	if list.Total != 1 || !list.Threads[0].Archived || list.Threads[0].ID != id {
		t.Fatal("archive failed")
	}
	d.call("POST", route+"/archive", object{"archived": false}, nil)
	d.call("DELETE", route, nil, nil)
	if waitEvent(t, ws, "thread.deleted")["threadId"] != id {
		t.Fatal("thread deletion missing")
	}
	d.request("GET", route, nil, "bearer", 404, nil)
	for _, flag := range []string{"true", "false"} {
		d.call("GET", "threads?archived="+flag+"&cwd="+url.QueryEscape(path), nil, &list)
		if list.Total != 0 {
			t.Fatal("deleted thread reappeared")
		}
	}
}

func TestDiff(t *testing.T) {
	d := startDesktop(t, t.TempDir())
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	if actual, err := gitDiff(t.Context(), dir); err != nil || actual.IsGitRepo {
		t.Fatal("non-repository detection", err)
	}
	var diff diffResult
	route := "diff?cwd=" + url.QueryEscape(dir)
	d.call("GET", route, nil, &diff)
	if len(diff.Files) < 2 || diff.Files[0].Additions == 0 || diff.Files[0].Deletions == 0 {
		t.Fatal("missing sample patch")
	}
	git := func(args ...string) {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--initial-branch=desktop")
	name := "example file.txt"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("one\ntwo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "--", name)
	d.call("GET", route, nil, &diff)
	if !diff.IsGitRepo || diff.Branch != "desktop" || len(diff.Files) != 1 || diff.Files[0].Path != name || diff.Files[0].Additions != 2 || !strings.Contains(diff.Files[0].Patch, "+two") {
		t.Fatalf("staged changes: %+v", diff)
	}
}
