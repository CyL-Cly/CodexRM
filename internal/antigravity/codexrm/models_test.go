package codexrm

import (
	"context"
	"testing"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
)

func TestModelSelectionRestoresAfterAdapterRestart(t *testing.T) {
	workspace := t.TempDir()
	const id = "existing-session"
	backend := Backend{
		List:   func(context.Context) ([]acp.SessionInfo, error) { return []acp.SessionInfo{{ID: id}}, nil },
		Resume: func(context.Context, string) (Session, error) { return &fakeSession{id: id}, nil },
	}
	open := func() *appServer {
		s, err := newAppServer(workspace, "", backend)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	req := request{Method: "thread/resume"}
	req.Params.ThreadID, req.Params.Model, req.Params.ReasoningEffort = historyID(id), "carbon", "max"
	s := open()
	_, _, err := s.call(req)
	s.close()
	if err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.close()
	// Reading the saved preference does not start a process.
	req.Params.Model, req.Params.ReasoningEffort = "", ""
	result, _, err := s.call(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.(map[string]any); got["model"] != "carbon" || got["reasoningEffort"] != "max" || s.threads[req.Params.ThreadID].agent != nil {
		t.Fatalf("thread metadata did not survive restart: %+v", got)
	}
	req.Method = "turn/start"
	req.Params.Input = []input{{Type: "text", Text: "continue"}}
	if _, _, err := s.call(req); err != nil {
		t.Fatal(err)
	}
	state := s.threads[req.Params.ThreadID].agent.Models()
	if state.CurrentModel != "carbon" || state.CurrentEffort != 'x' {
		t.Fatalf("ACP did not receive saved settings: %+v", state)
	}
}
