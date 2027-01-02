package desktopapp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyL-Cly/CodexRM/internal/agenthost"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/updater"
	"github.com/gorilla/websocket"
)

func TestDesktopSavedSandbox(t *testing.T) {
	d := startDesktop(t, t.TempDir())
	dir := t.TempDir()
	var created struct{ Thread thread }
	d.call("POST", "threads", object{"cwd": dir, "sandbox": "read-only"}, &created)
	if created.Thread.Sandbox != "read-only" {
		t.Fatal("create lost the sandbox")
	}
	route := "threads/" + created.Thread.ID
	d.call("PUT", "preferences", object{"defaultSandbox": "danger-full-access"}, nil)
	d.request("PATCH", route, object{"sandbox": "invalid"}, "bearer", 400, nil)
	for _, step := range []struct {
		method string
		body   object
		want   string
	}{
		{"GET", nil, "read-only"},
		{"PATCH", object{"pinned": true}, "read-only"},
		{"PATCH", object{"sandbox": "workspace-write"}, "workspace-write"},
		{"PATCH", object{"sandbox": "read-only"}, "read-only"},
		{"GET", nil, "read-only"},
	} {
		var detail struct{ Thread thread }
		d.call(step.method, route, step.body, &detail)
		if detail.Thread.Sandbox != step.want {
			t.Fatalf("%s returned sandbox %q", step.method, detail.Thread.Sandbox)
		}
	}
	ws := d.socket()
	d.call("POST", route+"/messages", object{"text": "hello"}, nil)
	waitEvent(t, ws, "turn.completed")
	var list struct{ Threads []thread }
	d.call("GET", "threads?cwd="+url.QueryEscape(dir), nil, &list)
	if len(list.Threads) != 1 || list.Threads[0].Sandbox != "read-only" || !list.Threads[0].Pinned {
		t.Fatal("send or list lost the saved sandbox or pin")
	}
}

func TestDesktopThreadMetadata(t *testing.T) {
	dir := t.TempDir()
	st := openStore(dir, false)
	if err := st.setMeta("t", threadMeta{threadOptions: threadOptions{Sandbox: "read-only"}}); err != nil {
		t.Fatal(err)
	}
	c := &session{store: openStore(dir, false)}
	result := threadResult{Thread: rpcThread{ID: "t", ReasoningEffort: "high"}}
	if got := c.summary(result.thread(), false); got.Sandbox != "read-only" || got.Effort != "high" {
		t.Fatal("reopening lost saved sandbox or nested reasoning effort")
	}
	result.ReasoningEffort = "low"
	if got := c.summary(result.thread(), false); got.Effort != "low" {
		t.Fatal("outer reasoning effort must take precedence when supplied")
	}
}

// Capture the exact event envelopes without running a network listener.
func eventSession(t *testing.T) (*session, func(string) object) {
	t.Helper()
	q := make(chan []byte, 64)
	s := &server{ctx: t.Context(), store: openStore(t.TempDir(), true)}
	s.events.clients = map[*websocket.Conn]chan []byte{nil: q}
	c := newSession(s)
	t.Cleanup(c.close)
	return c, func(kind string) object {
		t.Helper()
		for len(q) > 0 {
			var e struct {
				Type    string
				Payload object
			}
			if err := json.Unmarshal(<-q, &e); err != nil {
				t.Fatal(err)
			}
			if e.Type == kind {
				return e.Payload
			}
		}
		t.Fatalf("missing %s event", kind)
		return nil
	}
}

func TestDesktopPermissionPayload(t *testing.T) {
	c, next := eventSession(t)
	c.notification([]byte(`{"id":17,"method":"item/permissions/requestApproval","params":{"threadId":"t","turnId":"a","method":"ignored","permissions":{"fileSystem":{"write":["demo"]},"network":{"enabled":true},"limit":9007199254740993}}}`))
	approval := next("approval.requested")["approval"].(object)
	for _, payload := range []object{approval, c.pending["17"].payload} {
		if payload["method"] != "item/permissions/requestApproval" || payload["id"] != "17" || payload["threadId"] != "t" {
			t.Fatal("missing approval identity")
		}
		permissions := payload["permissions"].(object)
		if permissions["network"].(object)["enabled"] != true || permissions["fileSystem"].(object)["write"].([]any)[0] != "demo" {
			t.Fatal("missing permission details")
		}
	}
	if c.pending["17"].payload["permissions"].(object)["limit"] != json.Number("9007199254740993") {
		t.Fatal("permission value changed before the grant")
	}
}

func TestDesktopHistoryAndStreaming(t *testing.T) {
	c, next := eventSession(t)
	c.notification([]byte(`{"method":"turn/started","params":{"threadId":"t","turnId":"a"}}`))
	turn := rpcTurn{ID: "a", Status: "inProgress", Items: []rpcItem{{ID: "u", Type: "userMessage"}}}
	if messages := history([]rpcTurn{turn}, thread{}); len(messages) != 1 || messages[0].ID != "u" {
		t.Fatal("active history inserted a blank assistant row")
	}
	turn.Items = append(turn.Items, rpcItem{ID: "r", Type: "reasoning", Summary: []string{"once"}})
	messages := history([]rpcTurn{turn}, thread{})
	if len(messages) != 2 || messages[1].ID != "item-r" {
		t.Fatal("temporary activity row cannot be reconciled")
	}
	turn.Items = append(turn.Items, rpcItem{ID: "m", Type: "agentMessage", Text: "partial"})
	messages = history([]rpcTurn{turn}, thread{})
	data, _ := json.Marshal(messages)
	if len(messages) != 2 || messages[1].ID != "m" || strings.Count(string(data), "once") != 1 || strings.Contains(string(data), `"reasoning":`) {
		t.Fatal("history duplicated reasoning or used the wrong message ID")
	}
	c.state("t").rememberHistory(turn, messages)
	c.notification([]byte(`{"method":"item/completed","params":{"threadId":"t","item":{"id":"r","type":"reasoning","summary":["final"]}}}`))
	c.notification([]byte(`{"method":"item/completed","params":{"threadId":"t","item":{"id":"f","type":"fileChange","changes":[{"path":"a","diff":"@@ -1 +1 @@\n-x\n+y\n"},{"path":"b","diff":"@@ -0,0 +1 @@\n+z\n"}]}}}`))
	summary := next("diff.updated")["summary"].(object)
	if summary["files"] != float64(2) || summary["additions"] != float64(2) || summary["deletions"] != float64(1) {
		t.Fatal("incorrect streamed file totals", summary)
	}
	c.notification([]byte(`{"method":"item/agentMessage/delta","params":{"threadId":"t","itemId":"m","delta":"!"}}`))
	c.notification([]byte(`{"method":"item/completed","params":{"threadId":"t","item":{"id":"m","type":"agentMessage","text":"done"}}}`))
	m := next("message.completed")["message"].(object)
	items := m["items"].([]any)
	if m["id"] != "m" || len(items) != 3 || items[0].(object)["output"] != "final" || items[1].(object)["path"] != "a" || items[2].(object)["path"] != "b" || items[1].(object)["id"] == items[2].(object)["id"] {
		t.Fatal("completion did not reconcile streamed and historical items")
	}
	if messages[1].Items[0].Output != "once" {
		t.Fatal("completion mutated the HTTP snapshot")
	}
	c.notification([]byte(`{"method":"item/completed","params":{"threadId":"t","item":{"id":"m2","type":"agentMessage","text":"next"}}}`))
	if len(next("message.completed")["message"].(object)["items"].([]any)) != 0 {
		t.Fatal("activities duplicated across replies")
	}
}

func TestDesktopHistoryOnlyItems(t *testing.T) {
	var turn rpcTurn
	if err := json.Unmarshal([]byte(`{"id":"a","status":"inProgress","items":[{"type":"fileChange","id":"f","changes":[{"path":"a","diff":"@@ -0,0 +1 @@\n+x"},{"path":"b","diff":"@@ -1 +0,0 @@\n-y"}]},{"type":"agentMessage","id":"m","text":"reply"}]}`), &turn); err != nil {
		t.Fatal(err)
	}
	messages := history([]rpcTurn{turn}, thread{})
	summary := changesSummary(messages)
	if summary["files"] != 2 || summary["additions"] != 1 || summary["deletions"] != 1 {
		t.Fatal("history missed a path", summary)
	}
	for _, completion := range []string{
		`{"method":"item/completed","params":{"threadId":"t","item":{"id":"m","type":"agentMessage","text":"done"}}}`,
		`{"method":"turn/completed","params":{"threadId":"t","turnId":"a"}}`,
	} {
		c, next := eventSession(t)
		c.state("t").rememberHistory(turn, messages)
		c.notification([]byte(completion))
		if m := next("message.completed")["message"].(object); m["id"] != "m" || len(m["items"].([]any)) != 2 {
			t.Fatal("completion discarded history-only activities")
		}
	}
}

func TestDesktopUnreadAcknowledgment(t *testing.T) {
	d := startDesktop(t, t.TempDir())
	ws := d.socket()
	var b bootstrap
	d.call("GET", "bootstrap", nil, &b)
	id := b.Threads[0].ID
	route := "threads/" + id
	check := func(unread bool) {
		t.Helper()
		var list struct{ Threads []thread }
		d.call("GET", "threads", nil, &list)
		for _, th := range list.Threads {
			if th.ID == id && th.Unread == unread {
				return
			}
		}
		t.Fatalf("expected unread=%t after listing threads", unread)
	}
	for _, background := range []bool{false, true} {
		d.call("GET", route, nil, nil)
		if background {
			d.call("POST", "threads", object{"cwd": t.TempDir()}, nil)
		}
		d.call("POST", route+"/messages", object{"text": "hello"}, nil)
		event := waitEvent(t, ws, "turn.completed")
		if event["threadId"] != id || event["unread"] != background {
			t.Fatal("turn.completed failed to identify read state")
		}
		check(background)
		d.call("GET", route, nil, nil)
		check(false)
	}
}

type testBridge struct {
	desktopHost
	connected                 bool
	checks, applies, catalogs int
	pending                   bool
	applyErr                  error
	action, bucket, id        string
}

func (h *testBridge) DesktopRelay() (string, bool) {
	if h.connected {
		return "test", true
	}
	return "", false
}
func (h *testBridge) Configured() bool         { return h.connected }
func (h *testBridge) Status() agenthost.Status { return agenthost.Status{State: "connected"} }
func (h *testBridge) DesktopDevices(context.Context) ([]protocol.ClientInfo, error) {
	return []protocol.ClientInfo{{ClientID: "phone-1", ClientName: "Phone"}}, nil
}
func (h *testBridge) DesktopUpdate() updater.Snapshot {
	if h.pending {
		return updater.Snapshot{Phase: "ready", TargetVersion: "test"}
	}
	return updater.Snapshot{Phase: "idle"}
}
func (h *testBridge) DesktopCheckUpdate() (bool, error) {
	h.checks++
	h.pending = true
	return true, nil
}
func (h *testBridge) DesktopApplyUpdate() error {
	h.applies++
	if h.applyErr == nil {
		h.pending = false
	}
	return h.applyErr
}
func (h *testBridge) DesktopCatalog(context.Context) (object, error) {
	h.catalogs++
	return object{"providers": []object{{"source": "Codex", "models": []string{"demo"}}}, "warnings": []string{"example"}}, nil
}
func (h *testBridge) DesktopAction(w http.ResponseWriter, r *http.Request, action string) {
	h.action, h.bucket, h.id = action, r.PathValue("bucket"), r.PathValue("id")
	if action == "list" {
		respond(w, object{"inbox": []object{{"id": "received"}}, "outbox": []object{{"id": testTransferID, "bucket": testBucket}}})
		return
	}
	ok(w)
}

func bridgeRequest(t *testing.T, s *server, method, path string, body object, code int) object {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, prefix+path, strings.NewReader(string(data)))
	s.routes(guard{}).ServeHTTP(w, r)
	var out object
	if w.Code != code || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("%s %s status %d, expected JSON and %d", method, path, w.Code, code)
	}
	return out
}

func TestDesktopUpdateConfirmation(t *testing.T) {
	h := &testBridge{}
	s := &server{ctx: t.Context(), host: h}
	s.session = newSession(s)
	t.Cleanup(s.session.close)
	update := func(action string, code int) object {
		t.Helper()
		return bridgeRequest(t, s, "POST", "update", object{"action": action}, code)
	}
	update("", 400)
	update("unknown", 400)
	if out := update("apply", 409); out["status"] != "idle" || out["available"] != false || out["error"] != agenthost.ErrDesktopNoUpdate.Error() {
		t.Fatal("empty update queue must return a clear status")
	}
	if h.checks != 0 || h.applies != 0 {
		t.Fatal("invalid action or apply without a pending update ran the updater")
	}
	for i := 0; i < 2; i++ {
		out := update("check", 200)
		if out["status"] != "ready" || out["available"] != true || out["versionName"] != "test" || h.applies != 0 || !h.pending || s.session.ctx.Err() != nil {
			t.Fatal("check must only prepare the update")
		}
	}
	l := s.session.state("t")
	l.summary.Running = true
	if out := update("apply", 409); out["status"] != "ready" || out["available"] != true || out["error"] != errDesktopBusy.Error() {
		t.Fatal("busy desktop must retain the pending plan")
	}
	l.summary.Running = false
	l.turn = "turn"
	update("apply", 409)
	l.turn, l.mutating = "", true
	update("apply", 409)
	l.mutating = false
	if h.applies != 0 || !h.pending {
		t.Fatal("desktop activity did not block apply")
	}
	h.applyErr = agenthost.ErrDesktopUpdateBusy
	update("apply", 409)
	if !h.pending || s.session.applying {
		t.Fatal("busy relay must allow a later explicit retry")
	}
	h.applyErr = nil
	if out := update("apply", 200); out["status"] != "applying" || out["available"] != false || h.pending || h.checks != 2 || h.applies != 2 {
		t.Fatal("apply should hand off the existing package without another check")
	}
	bridgeRequest(t, s, "POST", "threads/t/messages", object{"text": "too late"}, 409)
	// The real bridge must reject an empty queue before attempting any launch.
	host := &agenthost.Host{}
	host.DesktopRequireUpdateConfirmation()
	if host.DesktopApplyUpdate() != agenthost.ErrDesktopNoUpdate || host.DesktopUpdate().Phase != "idle" {
		t.Fatal("unprepared desktop host accepted apply")
	}
}

const testTransferID = "12345678-1234-1234-1234-123456789abc"
const testBucket = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestDesktopRelayAndTransfers(t *testing.T) {
	h := &testBridge{}
	s := &server{host: h}
	offline := bridgeRequest(t, s, "GET", "transfers", nil, 200)
	if len(offline) != 2 || len(offline["inbox"].([]any)) != 0 || len(offline["outbox"].([]any)) != 0 {
		t.Fatal("disconnected transfer list changed shape")
	}
	h.connected = true
	device := bridgeRequest(t, s, "GET", "relay/devices", nil, 200)["devices"].([]any)[0].(object)
	if device["clientId"] != "phone-1" || device["clientName"] != "Phone" || s.relay().DevicesCount != 1 {
		t.Fatal("missing clientId or clientName")
	}
	bridgeRequest(t, s, "DELETE", "relay/devices/"+device["clientId"].(string), nil, 200)
	if h.action != "removeDevice" || h.id != "phone-1" {
		t.Fatal("revocation lost clientId")
	}
	list := bridgeRequest(t, s, "GET", "transfers", nil, 200)
	if len(list) != 2 || len(list["inbox"].([]any)) != 1 {
		t.Fatal("missing inbox")
	}
	out := list["outbox"].([]any)[0].(object)
	for _, invalid := range []object{{}, {"id": testTransferID}, {"bucket": testBucket}, {"bucket": "bad", "id": testTransferID}, {"bucket": testBucket, "id": "bad"}} {
		response := bridgeRequest(t, s, "POST", "transfers/cancel", invalid, 400)
		if msg, ok := response["error"].(string); !ok || msg == "" || h.action != "list" {
			t.Fatal("invalid cancellation reached the host")
		}
	}
	bridgeRequest(t, s, "POST", "transfers/cancel", out, 200)
	if h.action != "cancel" || h.id != testTransferID || h.bucket != testBucket {
		t.Fatal("cancellation lost bucket or id")
	}
	bridgeRequest(t, s, "POST", "transfers/open", object{}, 400)
	bridgeRequest(t, s, "POST", "transfers/open", object{"id": testTransferID}, 200)
	if h.action != "open" || h.id != testTransferID || h.bucket != "" {
		t.Fatal("open must use only the inbox id")
	}
}

func TestDesktopRefreshCatalog(t *testing.T) {
	s := &server{}
	if out := bridgeRequest(t, s, "POST", "providers/refresh", nil, 200); out["ok"] != true || out["providers"] == nil || out["warnings"] == nil {
		t.Fatal("mock refresh did not return an empty catalog")
	}
	h := &testBridge{}
	s.host = h
	for _, connected := range []bool{false, true} {
		h.connected = connected
		for _, request := range [][2]string{{"GET", "providers"}, {"POST", "providers/refresh"}} {
			out := bridgeRequest(t, s, request[0], request[1], object{"action": "save"}, 200)
			if out["ok"] != true || out["providers"].([]any)[0].(object)["source"] != "Codex" || out["warnings"].([]any)[0] != "example" || h.action != "" {
				t.Fatal("catalog reload must preserve data and avoid write operations")
			}
		}
	}
	if h.catalogs != 4 {
		t.Fatal("refresh did not reload the catalog")
	}
}

func TestDesktopManagedInstall(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "bin", "codexrm-agent.exe")
	if desktopInstallDir("", exe) != "" || desktopInstallDir(root, "other.exe") != root {
		t.Fatal("explicit update directory or unmanaged install not respected")
	}
	if err := os.Mkdir(filepath.Join(root, ".state"), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, ".state", "installation.json")
	for _, installer := range []string{"other", "inno"} {
		if err := os.WriteFile(marker, []byte(`{"installer":"`+installer+`"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if (desktopInstallDir("", exe) == root) != (installer == "inno") || desktopInstallDir("", filepath.Join(root, "other.exe")) != "" {
			t.Fatal("incorrect setup marker or executable detection")
		}
	}
}

func TestDesktopMethodAndFolderNavigation(t *testing.T) {
	d := startDesktop(t, t.TempDir())
	for _, test := range [][3]string{{"POST", "bootstrap", "GET, HEAD"}, {"PUT", "threads/demo", "GET, HEAD, PATCH, DELETE"}, {"GET", "auth", "POST"}} {
		var reply object
		r := d.request(test[0], test[1], nil, "bearer", 405, &reply)
		if r.Header.Get("Allow") != test[2] || reply["error"] == "" {
			t.Fatal("missing allowed methods")
		}
	}
	d.request("POST", "unknown", nil, "bearer", 404, nil)
	var list object
	d.call("GET", "fs/list", nil, &list)
	if list["path"] != "" || list["parent"] != "" || list["canGoUp"] != false {
		t.Fatal("drive picker must have no parent")
	}
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	d.call("GET", "fs/list?path="+url.QueryEscape(root), nil, &list)
	if list["path"] != root || list["parent"] != "" || list["canGoUp"] != true {
		t.Fatal("drive root must navigate to the drive picker")
	}
}

func TestDesktopUnbornDiff(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--initial-branch=desktop")
	write("tracked.txt", "original\n")
	git("add", "--", "tracked.txt")
	write("tracked.txt", "one\ntwo\n")
	write("new.txt", "untracked contents\n")
	diff, err := gitDiff(t.Context(), dir)
	if err != nil || len(diff.Files) != 2 {
		t.Fatal("missing working tree changes", err)
	}
	for _, file := range diff.Files {
		switch file.Path {
		case "tracked.txt":
			if file.Additions != 2 || file.Deletions != 0 || strings.Contains(file.Patch, "original") || !strings.Contains(file.Patch, "+two") {
				t.Fatal("counted intermediate index changes")
			}
		case "new.txt":
			if file.Status != "??" || file.Patch == "" || strings.Contains(file.Patch, "untracked contents") {
				t.Fatal("missing safe untracked preview notice")
			}
		default:
			t.Fatal("unexpected path")
		}
	}
}
