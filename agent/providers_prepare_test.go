package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/internal/providers"
)

func pollutedCopilotConfig() map[string]any {
	return map[string]any{
		"model_provider":         "codex_vscode_copilot",
		"modelProvider":          "codex_vscode_copilot",
		"model_reasoning_effort": "high",
		"other":                  "keep",
		"model_providers.codex_vscode_copilot": map[string]any{
			"name": "Copilot", "wire_api": "responses",
		},
		"model_providers.codex_vscode_copilot.base_url": "https://api.openai.com/v1",
		"model_providers.codex_vscode_copilot.wire_api": "responses",
		"model_providers.codex_vscode_copilot_extra":    map[string]any{"name": "unrelated"},
	}
}

func assertCopilotConfigClean(t *testing.T, params map[string]any, keepReasoning bool) {
	t.Helper()
	config, ok := params["config"].(map[string]any)
	if !ok {
		t.Fatalf("expected config map, got %#v", params["config"])
	}
	for _, key := range []string{
		"model_provider", "modelProvider",
		"model_providers.codex_vscode_copilot",
		"model_providers.codex_vscode_copilot.base_url",
		"model_providers.codex_vscode_copilot.wire_api",
	} {
		if _, exists := config[key]; exists {
			t.Fatalf("polluted config key %q was not removed: %#v", key, config)
		}
	}
	if config["other"] != "keep" {
		t.Fatalf("unrelated config value lost: %#v", config)
	}
	if _, exists := config["model_providers.codex_vscode_copilot_extra"]; !exists {
		t.Fatalf("non-copilot sibling prefix key was wrongly removed: %#v", config)
	}
	if keepReasoning && config["model_reasoning_effort"] != "high" {
		t.Fatalf("model_reasoning_effort lost: %#v", config)
	}
}

func TestPrepareProviderStripsCopilotWhenNoProviderSelected(t *testing.T) {
	ctx := context.Background()
	for _, cfg := range []Config{
		{Mock: true},
		{DataDir: t.TempDir(), CCSwitchDB: filepath.Join(t.TempDir(), "absent.db")},
	} {
		a := &Agent{cfg: cfg}
		params := map[string]any{
			"modelProvider": "codex_vscode_copilot",
			"config":        pollutedCopilotConfig(),
		}
		if err := a.prepareProvider(ctx, nil, "thread/start", params); err != nil {
			t.Fatal(err)
		}
		if _, exists := params["modelProvider"]; exists {
			t.Fatalf("top-level modelProvider was not removed: %#v", params)
		}
		assertCopilotConfigClean(t, params, true)

		// thread/resume with explicit empty codexrmProvider must clean identically.
		resume := map[string]any{
			"threadId":        "thread_resume_empty",
			"codexrmProvider": "",
			"modelProvider":   "codex_vscode_copilot",
			"config":          pollutedCopilotConfig(),
		}
		if err := a.prepareProvider(ctx, nil, "thread/resume", resume); err != nil {
			t.Fatal(err)
		}
		if _, exists := resume["modelProvider"]; exists {
			t.Fatalf("resume top-level modelProvider was not removed: %#v", resume)
		}
		assertCopilotConfigClean(t, resume, true)
	}

	// Unsupplied codexrmProvider on thread/resume discovers thread via thread/read.
	qa, app, _ := queueTestAgent(t)
	qa.cfg.DataDir = t.TempDir()
	qa.cfg.CCSwitchDB = filepath.Join(t.TempDir(), "absent.db")
	started := queueCall(t, app, "thread/start", map[string]any{
		"cwd": t.TempDir(), "modelProvider": "codex_vscode_copilot",
	})["thread"].(map[string]any)["id"].(string)
	resume := map[string]any{
		"threadId":      started,
		"modelProvider": "codex_vscode_copilot",
		"config":        pollutedCopilotConfig(),
	}
	if err := qa.prepareProvider(ctx, app, "thread/resume", resume); err != nil {
		t.Fatal(err)
	}
	if _, exists := resume["modelProvider"]; exists {
		t.Fatalf("resume without codexrmProvider kept polluted modelProvider: %#v", resume)
	}
	assertCopilotConfigClean(t, resume, true)
}

func TestPrepareProviderWithExplicitProviderCleansCopilotAndMergesOverrides(t *testing.T) {
	ctx := context.Background()
	path := providerFixture(t)
	items, err := providers.Load(ctx, path)
	if err != nil || len(items) == 0 {
		t.Fatalf("load providers: %v", err)
	}
	p := items[0]
	runtimeID := p.RuntimeID()
	a := &Agent{cfg: Config{CCSwitchDB: path, DataDir: t.TempDir()}}

	for _, method := range []string{"thread/start", "thread/resume"} {
		config := pollutedCopilotConfig()
		config["model_provider"] = "codex_vscode_copilot"
		config["modelProvider"] = "custom"
		params := map[string]any{
			"threadId":        "thread_for_resume",
			"codexrmProvider": p.ID,
			"modelProvider":   "codex_vscode_copilot",
			"config":          config,
		}
		if err := a.prepareProvider(ctx, nil, method, params); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		if params["modelProvider"] != runtimeID {
			t.Fatalf("%s modelProvider=%v, want %q", method, params["modelProvider"], runtimeID)
		}
		assertCopilotConfigClean(t, params, true)
		overrides, ok := params["config"].(map[string]any)["model_providers."+runtimeID].(map[string]any)
		if !ok || overrides["experimental_bearer_token"] != "secret-1" {
			t.Fatalf("%s provider override missing or wrong: %#v", method, params["config"])
		}
	}
}

func TestPrepareProviderPreservesNonCopilotModelProvider(t *testing.T) {
	ctx := context.Background()
	for _, method := range []string{"thread/start", "thread/resume"} {
		a := &Agent{cfg: Config{Mock: true}}
		params := map[string]any{
			"threadId":      "t-normal",
			"modelProvider": "custom",
			"config": map[string]any{
				"model_provider":                        "custom",
				"modelProvider":                         "other_provider",
				"model_providers.custom.base_url":       "https://custom.example.test/v1",
				"model_providers.codex_vscode_copilot2": "keep-non-dot-prefix",
			},
		}
		if err := a.prepareProvider(ctx, nil, method, params); err != nil {
			t.Fatal(err)
		}
		if params["modelProvider"] != "custom" {
			t.Fatalf("normal modelProvider changed: %#v", params)
		}
		cfg := params["config"].(map[string]any)
		if cfg["model_provider"] != "custom" || cfg["modelProvider"] != "other_provider" ||
			cfg["model_providers.custom.base_url"] != "https://custom.example.test/v1" ||
			cfg["model_providers.codex_vscode_copilot2"] != "keep-non-dot-prefix" {
			t.Fatalf("normal provider config was altered: %#v", cfg)
		}
	}
}

// Verifies against a real local codex.exe that stripped Copilot params fall back
// to CODEX_HOME config.toml model_provider instead of OpenAI's default endpoint.
func TestPrepareProviderCopilotFallbackWithLocalCodex(t *testing.T) {
	executable := os.Getenv("CODEXRM_TEST_CODEX")
	if executable == "" {
		t.Skip("set CODEXRM_TEST_CODEX to test the local Codex app-server")
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("RUST_LOG", "error")

	type requestInfo struct{ Path string }
	requests := make(chan requestInfo, 16)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		requests <- requestInfo{Path: r.URL.Path}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp-test\"}}\n\n"+
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-test\",\"usage\":{\"input_tokens\":0,\"output_tokens\":0,\"total_tokens\":0}}}\n\n")
	}))
	defer upstream.Close()

	config := fmt.Sprintf("model = 'test-model'\nmodel_provider = 'custom'\n[model_providers.custom]\nname = 'LocalMock'\nbase_url = %q\nwire_api = 'responses'\nrequires_openai_auth = false\n", upstream.URL+"/custom")
	if err := os.WriteFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cwd := t.TempDir()
	app, err := appserver.Launch(ctx, executable, cwd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	completed := make(chan string, 16)
	a := &Agent{
		cfg:       Config{DataDir: t.TempDir(), CCSwitchDB: filepath.Join(t.TempDir(), "absent.db")},
		owners:    map[string]string{},
		approvals: map[string]approval{},
		queueCtx:  ctx,
	}
	app.OnNotification(func(raw json.RawMessage) {
		a.queueNotification(ctx, app, raw)
		var event struct {
			Method string `json:"method"`
			Params struct {
				ThreadID string `json:"threadId"`
				Turn     struct {
					Status string `json:"status"`
				} `json:"turn"`
			} `json:"params"`
		}
		if json.Unmarshal(raw, &event) == nil && event.Method == "turn/completed" {
			completed <- event.Params.ThreadID + ":" + event.Params.Turn.Status
		}
	})
	if _, err := app.Initialize(ctx, "codexrm-provider-test", "0.0.0"); err != nil {
		t.Fatal(err)
	}

	startParams := map[string]any{
		"cwd":           cwd,
		"modelProvider": "codex_vscode_copilot",
		"config": map[string]any{
			"model_provider":                       "codex_vscode_copilot",
			"model_providers.codex_vscode_copilot": map[string]any{"name": "Copilot", "wire_api": "responses"},
		},
		"approvalPolicy": "never",
		"sandbox":        "read-only",
	}
	raw, err := a.callThread(ctx, app, "owner", "thread/start", startParams)
	if err != nil {
		t.Fatalf("thread/start failed: %v", err)
	}
	var started struct {
		Thread struct {
			ID            string `json:"id"`
			ModelProvider string `json:"modelProvider"`
		} `json:"thread"`
		ModelProvider string `json:"modelProvider"`
	}
	if err := json.Unmarshal(raw, &started); err != nil {
		t.Fatal(err)
	}
	provider := started.Thread.ModelProvider
	if provider == "" {
		provider = started.ModelProvider
	}
	if provider != "custom" {
		t.Fatalf("expected thread modelProvider custom from config.toml, got %q", provider)
	}
	threadID := started.Thread.ID
	if threadID == "" {
		t.Fatal("missing thread id")
	}

	turnParams := queueInput(threadID, "Return immediately. Do not use tools.")
	turnParams["approvalPolicy"] = "never"
	turnParams["sandboxPolicy"] = map[string]any{"type": "readOnly"}
	if _, err := a.callThread(ctx, app, "owner", "turn/start", turnParams); err != nil {
		t.Fatalf("turn/start failed: %v", err)
	}

	select {
	case req := <-requests:
		if !strings.Contains(req.Path, "/custom") {
			t.Fatalf("unexpected upstream path: %q", req.Path)
		}
	case <-ctx.Done():
		t.Fatal("request never reached local custom upstream (likely still routed to copilot)")
	}

	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case status := <-completed:
			if status == threadID+":completed" {
				return
			}
		case <-timeout.C:
			t.Fatal("turn did not complete")
		}
	}
}
