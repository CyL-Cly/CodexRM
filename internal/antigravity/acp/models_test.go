package acp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func modelConfig(model, effort string, levels ...string) map[string]any {
	choices := []map[string]string{{"value": "neon", "name": "Neon"}, {"value": "carbon", "name": "Carbon"}, {"value": "orch", "name": "Orchestrator"}}
	options := []map[string]any{{"id": "model", "category": "model", "type": "select", "options": choices, "currentValue": model},
		{"id": "speed", "category": "speed", "type": "boolean", "currentValue": true}}
	if levels != nil {
		variants := []map[string]string{}
		for _, level := range levels {
			variants = append(variants, map[string]string{"value": level, "name": level})
		}
		options = append(options, map[string]any{"id": "thought_level", "category": "thought_level", "type": "select", "options": variants, "currentValue": effort})
	}
	return map[string]any{"configOptions": options}
}

func TestModelCatalogAndSet(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	_ = right.SetDeadline(time.Now().Add(3 * time.Second))
	c := newClient(left, false, nil)
	defer c.Close()
	initial := modelConfig("neon", "high", "high", "low", "xhigh", "medium", "max")
	initial["models"] = map[string]any{"availableModels": []map[string]string{
		{"modelId": "neon-high"}, {"modelId": "carbon-low"}, {"modelId": "carbon-medium"}, {"modelId": "orch"},
	}}
	raw, _ := json.Marshal(initial)
	c.receiveConfig(raw)
	c.mu.Lock()
	c.sessionID = "s"
	c.mu.Unlock()
	state := c.Models()
	if state.CurrentModel != "neon" || state.CurrentEffort != 'h' || len(state.Choices) != 3 || state.Choices[0].Efforts != "lmhex" || state.Choices[1].Efforts != "lm" || !state.Choices[2].EffortsKnown || state.Choices[2].Efforts != "" {
		t.Fatalf("incorrect catalog: %+v", state)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.SelectModel(ctx, "orch", 'h'); !errors.Is(err, ErrEffortUnavailable) {
		t.Fatalf("should reject effortless model: %v", err)
	}
	ended := make(chan error, 1)
	go func() { ended <- c.SelectModel(ctx, "carbon", 'm') }()
	dec, enc := json.NewDecoder(right), json.NewEncoder(right)
	for _, step := range []struct {
		id, value string
		result    map[string]any
	}{
		{"model", "carbon", modelConfig("carbon", "low", "low", "medium")},
		{"thought_level", "medium", modelConfig("carbon", "medium", "low", "medium")},
	} {
		var req rpcMessage
		if err := dec.Decode(&req); err != nil {
			t.Fatal(err)
		}
		var params map[string]string
		_ = json.Unmarshal(req.Params, &params)
		if req.Method != "session/set_config_option" || params["sessionId"] != "s" || params["configId"] != step.id || params["value"] != step.value {
			t.Fatalf("wrong ACP request: %+v / %+v", req, params)
		}
		if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": step.result}); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if state = c.Models(); state.CurrentModel != "carbon" || state.CurrentEffort != 'm' {
		t.Fatalf("not switched: %+v", state)
	}
}

func TestModelRollbackWhenLiveSelectorLacksEffort(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	_ = right.SetDeadline(time.Now().Add(3 * time.Second))
	c := newClient(left, false, nil)
	defer c.Close()
	raw, _ := json.Marshal(modelConfig("neon", "high", "low", "high", "xhigh"))
	c.receiveConfig(raw)
	c.mu.Lock()
	c.sessionID = "s"
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- c.SelectModel(ctx, "carbon", 'e') }()
	dec, enc := json.NewDecoder(right), json.NewEncoder(right)
	for _, step := range []struct {
		id, value string
		result    map[string]any
	}{
		{"model", "carbon", modelConfig("carbon", "low", "low")},
		{"model", "neon", modelConfig("neon", "low", "low", "high", "xhigh")},
		{"thought_level", "high", modelConfig("neon", "high", "low", "high", "xhigh")},
	} {
		var req rpcMessage
		if err := dec.Decode(&req); err != nil {
			t.Fatal(err)
		}
		var params map[string]string
		_ = json.Unmarshal(req.Params, &params)
		if params["configId"] != step.id || params["value"] != step.value {
			t.Fatalf("wrong ACP rollback: %+v", params)
		}
		if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": step.result}); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-ended; !errors.Is(err, ErrEffortUnavailable) {
		t.Fatalf("wrong error: %v", err)
	}
	if state := c.Models(); state.CurrentModel != "neon" || state.CurrentEffort != 'h' {
		t.Fatalf("not restored: %+v", state)
	}
}

// Optional integration check: uses an independently opened ACP session over
// the deployed Unix socket, never the running bot's existing session.
func TestAgyLiveModelPicker(t *testing.T) {
	socket := os.Getenv("TEST_AGY_SOCKET")
	if socket == "" {
		t.Skip("set TEST_AGY_SOCKET and TEST_AGY_WORKSPACE to test an installed agent")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c, err := (Config{Socket: socket, Workspace: os.Getenv("TEST_AGY_WORKSPACE")}).Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	state := c.Models()
	if len(state.Choices) < 2 {
		t.Fatal("expected two selectable models")
	}
	t.Logf("agent returned %d model families", len(state.Choices))
	chosen := 0
	for _, m := range state.Choices {
		if m.ID == state.CurrentModel || !strings.ContainsRune(m.Efforts, 'm') {
			continue
		}
		if err := c.SelectModel(ctx, m.ID, 'm'); err != nil {
			t.Fatal(err)
		}
		if after := c.Models(); after.CurrentModel != m.ID || after.CurrentEffort != 'm' {
			t.Fatalf("switch not confirmed: %+v", after)
		}
		t.Logf("switched independent ACP conversation to %s (Medium)", m.Name)
		chosen++
		if chosen == 2 {
			break
		}
	}
	if chosen == 0 {
		t.Fatal("no alternative model with Medium effort could be exercised")
	}
	result, err := c.Prompt(ctx, "Without using tools, reply only with the word OK.")
	if err != nil || strings.TrimSpace(result.Text) == "" {
		t.Fatalf("inference after model switch failed: %v", err)
	}
}
