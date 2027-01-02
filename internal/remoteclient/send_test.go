package remoteclient

import (
	"encoding/json"
	"reflect"
	"testing"
)

func buildTurnStartParamsForTest(req SendRequest) map[string]any {
	input := buildInput("hello", nil)
	params := map[string]any{
		"threadId": "t-1", "approvalPolicy": req.ApprovalPolicy,
		"sandboxPolicy": req.turnSandboxPolicy(), "input": input,
	}
	req.applyTurnStartFields(params)
	return params
}

func TestSendRequestDecodesStructuredFields(t *testing.T) {
	body := `{
		"threadId": "t-1",
		"text": "hi",
		"cwd": "E:\\work",
		"sandboxPolicy": {"type": "workspaceWrite", "writableRoots": ["E:\\work", "~"]},
		"runtimeWorkspaceRoots": ["E:\\work"],
		"responsesapiClientMetadata": {"workspace_kind": "projectless"}
	}`
	var req SendRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	if req.SandboxPolicy == nil || req.SandboxPolicy["type"] != "workspaceWrite" {
		t.Fatalf("sandboxPolicy not decoded: %#v", req.SandboxPolicy)
	}
	if !reflect.DeepEqual(req.RuntimeWorkspaceRoots, []string{`E:\work`}) {
		t.Fatalf("runtimeWorkspaceRoots not decoded: %#v", req.RuntimeWorkspaceRoots)
	}
	if req.ResponsesapiClientMetadata["workspace_kind"] != "projectless" {
		t.Fatalf("camel metadata not decoded: %#v", req.ResponsesapiClientMetadata)
	}

	var snake SendRequest
	if err := json.Unmarshal([]byte(`{"responsesapi_client_metadata":{"thread_workspace_kind":"projectless"}}`), &snake); err != nil {
		t.Fatal(err)
	}
	if snake.ResponsesapiClientMetadataSnake["thread_workspace_kind"] != "projectless" {
		t.Fatalf("snake metadata not decoded: %#v", snake.ResponsesapiClientMetadataSnake)
	}
}

func TestTurnStartParamsBackwardCompatibilityWithoutNewFields(t *testing.T) {
	req := SendRequest{
		ThreadID: "t-1", Cwd: `E:\work`, Sandbox: "workspace-write", ApprovalPolicy: "on-request", Model: "gpt-test",
	}
	params := buildTurnStartParamsForTest(req)
	if params["cwd"] != `E:\work` || params["approvalPolicy"] != "on-request" || params["threadId"] != "t-1" {
		t.Fatalf("base params wrong: %#v", params)
	}
	policy := params["sandboxPolicy"].(map[string]any)
	if policy["type"] != "workspaceWrite" {
		t.Fatalf("default sandbox policy changed: %#v", policy)
	}
	if !reflect.DeepEqual(policy["writableRoots"], []any{}) {
		t.Fatalf("default writableRoots changed: %#v", policy["writableRoots"])
	}
	for _, key := range []string{"runtimeWorkspaceRoots", "responsesapiClientMetadata", "responsesapi_client_metadata"} {
		if _, ok := params[key]; ok {
			t.Fatalf("unexpected new key %q on legacy request: %#v", key, params)
		}
	}

	emptyCwd := buildTurnStartParamsForTest(SendRequest{ThreadID: "t-1", Sandbox: "read-only", ApprovalPolicy: "never"})
	if _, ok := emptyCwd["cwd"]; ok {
		t.Fatalf("empty req.Cwd must not be set: %#v", emptyCwd)
	}
}

func TestTurnStartParamsRuntimeWorkspaceRootsAndWritableRoots(t *testing.T) {
	req := SendRequest{
		Cwd:                   `E:\root\2027-01-02\chat`,
		Sandbox:               "workspace-write",
		ApprovalPolicy:        "never",
		RuntimeWorkspaceRoots: []string{`E:\root`, "~"},
	}
	params := buildTurnStartParamsForTest(req)
	if params["cwd"] != req.Cwd {
		t.Fatalf("cwd not passed: %#v", params)
	}
	if !reflect.DeepEqual(params["runtimeWorkspaceRoots"], []string{`E:\root`, "~"}) {
		t.Fatalf("runtimeWorkspaceRoots not passed verbatim: %#v", params["runtimeWorkspaceRoots"])
	}
	policy := params["sandboxPolicy"].(map[string]any)
	if policy["type"] != "workspaceWrite" || !reflect.DeepEqual(policy["writableRoots"], []any{`E:\root`}) {
		t.Fatalf("writableRoots should backfill non-~ RuntimeWorkspaceRoots: %#v", policy)
	}

	readOnly := buildTurnStartParamsForTest(SendRequest{
		Sandbox:               "read-only",
		RuntimeWorkspaceRoots: []string{`E:\root`},
	})
	roPolicy := readOnly["sandboxPolicy"].(map[string]any)
	if roPolicy["type"] != "readOnly" {
		t.Fatalf("unexpected readOnly policy: %#v", roPolicy)
	}
	if _, exists := roPolicy["writableRoots"]; exists {
		t.Fatalf("readOnly policy must not gain writableRoots: %#v", roPolicy)
	}
}

func TestTurnStartParamsExplicitSandboxPolicyFiltersTildeAndMetadata(t *testing.T) {
	origRoots := []any{`E:\out`, "~"}
	req := SendRequest{
		Cwd:                   `E:\out`,
		Sandbox:               "workspace-write",
		ApprovalPolicy:        "never",
		RuntimeWorkspaceRoots: []string{`E:\root`},
		SandboxPolicy: map[string]any{
			"type":          "workspace-write",
			"writableRoots": origRoots,
			"networkAccess": false,
		},
		ResponsesapiClientMetadata:      map[string]any{"kind": "projectless"},
		ResponsesapiClientMetadataSnake: map[string]any{"kind_snake": "projectless"},
	}
	params := buildTurnStartParamsForTest(req)
	policy := params["sandboxPolicy"].(map[string]any)
	if policy["type"] != "workspaceWrite" {
		t.Fatalf("sandbox policy type not normalized: %#v", policy)
	}
	if !reflect.DeepEqual(policy["writableRoots"], []any{`E:\out`}) {
		t.Fatalf("explicit writableRoots not filtered of ~: %#v", policy["writableRoots"])
	}
	if policy["networkAccess"] != false {
		t.Fatalf("explicit policy extra field lost: %#v", policy)
	}
	if !reflect.DeepEqual(origRoots, []any{`E:\out`, "~"}) {
		t.Fatalf("caller SandboxPolicy map was mutated: %#v", origRoots)
	}
	if params["cwd"] != `E:\out` || !reflect.DeepEqual(params["runtimeWorkspaceRoots"], []string{`E:\root`}) {
		t.Fatalf("cwd/roots wrong: %#v", params)
	}
	meta, ok := params["responsesapiClientMetadata"].(map[string]any)
	if !ok || meta["kind"] != "projectless" {
		t.Fatalf("camel metadata missing: %#v", params)
	}
	snakeMeta, ok := params["responsesapi_client_metadata"].(map[string]any)
	if !ok || snakeMeta["kind_snake"] != "projectless" {
		t.Fatalf("snake metadata missing: %#v", params)
	}

	// Empty metadata maps are omitted.
	emptyMeta := buildTurnStartParamsForTest(SendRequest{
		ResponsesapiClientMetadata:      map[string]any{},
		ResponsesapiClientMetadataSnake: map[string]any{},
	})
	if _, ok := emptyMeta["responsesapiClientMetadata"]; ok {
		t.Fatal("empty camel metadata should be omitted")
	}
	if _, ok := emptyMeta["responsesapi_client_metadata"]; ok {
		t.Fatal("empty snake metadata should be omitted")
	}
}
