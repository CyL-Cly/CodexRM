package codexrm

import (
	"context"
	"errors"
	"testing"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
)

func TestForkAfterLiveHistoryRefresh(t *testing.T) {
	s := &appServer{}
	source := &thread{turns: []turn{{ID: "turn_live", Items: []item{{Content: []input{{Type: "text", Text: "question"}}}, {Text: "answer"}}}}}
	h := []acp.HistoryTurn{{StepID: "42", User: "question", Assistant: "answer"}}
	s.setHistory(source, h)
	s.setHistory(source, h)
	req := request{Method: "thread/fork"}
	req.Params.LastTurnID = "turn_live"
	if p, err := branchPoint(source.turns, req); err != nil || p.Keep != 1 {
		t.Fatal("lost live turn ID", err)
	}
}

func TestBranchDraftRestartAndDelete(t *testing.T) {
	root := t.TempDir()
	entries := []acp.SessionInfo{{ID: "parent", Title: "original"}}
	var fail bool
	b := Backend{
		List: func(context.Context) ([]acp.SessionInfo, error) { return entries, nil },
		Fork: func(_ context.Context, id string, p *acp.ForkPoint) (Session, error) {
			if id != "parent" || p == nil || p.Keep != 0 || len(p.Users) != 1 || p.Users[0] != "first" {
				t.Fatal("wrong first-turn fork")
			}
			entries = append(entries, acp.SessionInfo{ID: "draft", Empty: true}, acp.SessionInfo{ID: "probe", Empty: true})
			return &fakeSession{id: "draft"}, nil
		},
		Delete: func(_ context.Context, id string) error {
			if id != "draft" {
				t.Fatal("wrong deletion")
			}
			if fail {
				return errors.New("busy")
			}
			entries = entries[:1]
			return nil
		},
	}
	s, err := newAppServer(root, "", b)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if err := s.refreshCatalog(); err != nil {
		t.Fatal(err)
	}
	parent := s.threads[historyID("parent")]
	s.setHistory(parent, []acp.HistoryTurn{{StepID: "1", User: "first", Assistant: "reply"}})
	parent.model, parent.effort = "carbon", "max"
	req := request{Method: "thread/fork"}
	req.Params.ThreadID = parent.id
	req.Params.BeforeTurnID = "invalid"
	if _, _, err := s.call(req); err == nil {
		t.Fatal("accepted stale turn")
	}
	req.Params.BeforeTurnID = parent.turns[0].ID
	req.Params.LastTurnID = parent.turns[0].ID
	if _, _, err := s.call(req); err == nil {
		t.Fatal("ambiguous fork")
	}
	req.Params.BeforeTurnID = ""
	if point, err := branchPoint(parent.turns, req); err != nil || point.Keep != 1 {
		t.Fatal("inclusive fork miscounted")
	}
	req.Params.BeforeTurnID = req.Params.LastTurnID
	req.Params.LastTurnID = ""
	if _, _, err := s.call(req); err != nil {
		t.Fatal(err)
	}
	s.close()
	s, err = newAppServer(root, "", b)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if err := s.refreshCatalog(); err != nil {
		t.Fatal(err)
	}
	id := historyID("draft")
	draft := s.threads[id]
	if len(s.threads) != 2 || draft == nil || draft.parent != parent.id || draft.model != "carbon" || draft.effort != "max" || draft.archived {
		t.Fatal("draft not restored", draft)
	}
	req = request{Method: "thread/delete"}
	req.Params.ThreadID = id
	fail = true
	if _, _, err := s.call(req); err == nil || s.threads[id] == nil || s.annotations[id].Parent == "" {
		t.Fatal("failed deletion hid branch")
	}
	fail = false
	if _, _, err := s.call(req); err != nil || s.threads[id] != nil || s.annotations[id].Parent != "" || s.threads[parent.id] == nil {
		t.Fatal("delete failed", err)
	}
}
