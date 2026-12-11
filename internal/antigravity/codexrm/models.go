package codexrm

import (
	"context"
	"errors"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
)

func (s *appServer) listModels() (map[string]any, error) {
	state, err := s.models.get(s.ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(state.Choices))
	for _, m := range state.Choices {
		effort := []map[string]string{}
		for i := 0; i < len(m.Efforts); i++ {
			if name := acp.EffortName(m.Efforts[i]); name != "" {
				effort = append(effort, map[string]string{"reasoningEffort": name, "description": ""})
			}
		}
		row := map[string]any{"id": m.ID, "model": m.ID, "displayName": m.Name, "isDefault": m.ID == state.CurrentModel, "supportedReasoningEfforts": effort}
		if m.ID == state.CurrentModel {
			row["defaultReasoningEffort"] = acp.EffortName(state.CurrentEffort)
		}
		rows = append(rows, row)
	}
	return map[string]any{"data": rows, "nextCursor": nil}, nil
}

func (req request) selection() (model, effort string) {
	p := req.Params
	model, effort = p.Model, p.Effort
	if effort == "" {
		effort = p.ReasoningEffort
	}
	if model == "" {
		model = p.CollaborationMode.Settings.Model
	}
	if effort == "" {
		effort = p.CollaborationMode.Settings.Effort
	}
	if model == defaultModel {
		model = ""
	} // Clients may have cached the old placeholder.
	return
}

func (req request) hasSelection() bool {
	m, e := req.selection()
	return m != "" || e != "" || req.Params.ModelProvider != ""
}

func applySelection(ctx context.Context, a Session, req request, savedModel, savedEffort string) (string, string, error) {
	if id := req.Params.ModelProvider; id != "" && id != defaultModel {
		return "", "", errors.New("unsupported Antigravity model provider")
	}
	state := a.Models()
	model, effort := req.selection()
	if model == "" {
		model = savedModel
	}
	if model == "" {
		model = state.CurrentModel
	}
	if effort == "" && model == savedModel {
		effort = savedEffort
	}
	code := acp.EffortCode(effort)
	if effort != "" && code == 0 {
		return "", "", acp.ErrEffortUnavailable
	}
	if model != state.CurrentModel || (code != 0 && code != state.CurrentEffort) {
		if err := a.SelectModel(ctx, model, code); err != nil {
			return "", "", err
		}
		state = a.Models()
	}
	return state.CurrentModel, acp.EffortName(state.CurrentEffort), nil
}

func (s *appServer) selectThreadModel(t *thread, req request) error {
	s.mu.Lock()
	if t.cancel != nil {
		s.mu.Unlock()
		return errors.New("an Antigravity turn is already running")
	}
	a, model, effort := t.agent, t.model, t.effort
	s.mu.Unlock()
	if a == nil || a.Closed() {
		return errors.New("Antigravity session is not active")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 12*time.Second)
	defer cancel()
	model, effort, err := applySelection(ctx, a, req, model, effort)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveSelection(t, model, effort)
}

// The caller holds s.mu. Persist only the confirmed ACP settings.
func (s *appServer) saveSelection(t *thread, model, effort string) error {
	if a := s.annotations[t.id]; a.Model != model || a.Effort != effort {
		if err := s.annotate(t.id, func(a *annotation) { a.Model, a.Effort = model, effort }); err != nil {
			return err
		}
	}
	t.model, t.effort = model, effort
	return nil
}
