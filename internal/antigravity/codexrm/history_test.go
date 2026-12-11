package codexrm

import (
	"context"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
)

func TestHistoryCatalogLoadsLazilyAndPersistsMetadata(t *testing.T) {
	workspace := t.TempDir()
	entries := []acp.SessionInfo{{ID: "old", Title: "Earlier session", UpdatedAt: time.Unix(10, 0)}, {ID: "recent", Title: "Recent session", UpdatedAt: time.Unix(20, 0)}}
	var opened, resumed []string
	backend := Backend{Start: func(context.Context) (Session, error) {
		t.Fatal("cannot create a new session to restore history")
		return nil, nil
	},
		List: func(context.Context) ([]acp.SessionInfo, error) { return entries, nil },
		Read: func(_ context.Context, id string) ([]acp.HistoryTurn, error) {
			opened = append(opened, id)
			return []acp.HistoryTurn{{User: "old question", Assistant: "saved answer"}}, nil
		},
		Resume: func(_ context.Context, id string) (Session, error) {
			resumed = append(resumed, id)
			return &fakeSession{id: id}, nil
		},
	}
	open := func() *appServer {
		s, e := newAppServer(workspace, "", backend)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(s.close)
		return s
	}
	s := open()
	call := func(req request) map[string]any {
		t.Helper()
		data, after, err := s.call(req)
		if err != nil {
			t.Fatal(err)
		}
		if after != nil {
			after()
		}
		return data.(map[string]any)
	}
	req := request{Method: "thread/list"}
	req.Params.Limit = 1
	first := call(req)
	if first["data"].([]map[string]any)[0]["id"] != historyID("recent") || first["nextCursor"] != "1" || len(opened) != 0 {
		t.Fatal("history catalog not sorted, paginated or lazy")
	}
	req.Params.Cursor = "1"
	if call(req)["data"].([]map[string]any)[0]["id"] != historyID("old") {
		t.Fatal("wrong later history page")
	}
	req = request{Method: "thread/turns/list"}
	req.Params.ThreadID = historyID("recent")
	turns := call(req)["data"].([]turn)
	if len(turns) != 1 || turns[0].Items[1].Text != "saved answer" || s.threads[req.Params.ThreadID].agent != nil {
		t.Fatal("Stored history was not a read-only replay")
	}
	req.Method = "turn/start"
	req.Params.Input = []input{{Type: "text", Text: "continue"}}
	req.Method = "thread/resume"
	call(req)
	if len(opened) != 1 || opened[0] != "recent" || len(resumed) != 0 || s.threads[req.Params.ThreadID].agent != nil {
		t.Fatal("opening history started ACP")
	}
	req.Method = "turn/start"
	_, _, err := s.call(req)
	if err != nil || len(resumed) != 1 || resumed[0] != "recent" || s.threads[req.Params.ThreadID].agent.SessionID() != "recent" {
		t.Fatal("writing did not resume the original ACP identity", err)
	}
	req.Params.ThreadID = historyID("old")
	req.Method = "thread/name/set"
	req.Params.Name = "My archived conversation"
	call(req)
	req.Method = "thread/archive"
	call(req)
	s.close()
	s = open()
	req = request{Method: "thread/list"}
	req.Params.Archived = true
	items := call(req)["data"].([]map[string]any)
	if len(items) != 1 || items[0]["id"] != historyID("old") || items[0]["name"] != "My archived conversation" {
		t.Fatal("archive metadata not restored after adapter restart")
	}
	req = request{Method: "thread/turns/list"}
	req.Params.ThreadID = historyID("old")
	if len(call(req)["data"].([]turn)) != 1 || opened[len(opened)-1] != "old" {
		t.Fatal("archived history not readable after adapter restart")
	}
}
