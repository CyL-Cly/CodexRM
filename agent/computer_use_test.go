package agent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"
)

const computerUsePNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aA3sAAAAASUVORK5CYII="

func computerUseNotification(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"method": "item/completed",
		"params": map[string]any{
			"threadId": "thread",
			"turnId":   "turn",
			"item": map[string]any{
				"type":   "mcpToolCall",
				"id":     "call_1",
				"server": "cua_repl",
				"tool":   "js",
				"result": map[string]any{
					"content": []any{
						map[string]any{"type": "text", "text": "screenshot"},
						map[string]any{"type": "image", "mimeType": "image/png", "data": computerUsePNG},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCaptureComputerUseImagesRewritesInlineScreenshots(t *testing.T) {
	a := &Agent{}
	captured := a.captureComputerUseImages(computerUseNotification(t))
	if bytes.Contains(captured, []byte(computerUsePNG)) {
		t.Fatal("inline screenshot survived the capture")
	}
	var message struct {
		Params struct {
			Item struct {
				Result struct {
					Content []struct {
						Type         string `json:"type"`
						MimeType     string `json:"mimeType"`
						CodexrmImage *struct {
							ID       string `json:"id"`
							Size     int    `json:"size"`
							MimeType string `json:"mimeType"`
						} `json:"codexrmImage"`
					} `json:"content"`
				} `json:"result"`
			} `json:"item"`
		} `json:"params"`
	}
	if err := json.Unmarshal(captured, &message); err != nil {
		t.Fatal(err)
	}
	image := message.Params.Item.Result.Content[1]
	if image.Type != "image" || image.CodexrmImage == nil || image.CodexrmImage.ID == "" || image.CodexrmImage.MimeType != "image/png" {
		t.Fatalf("unexpected image entry: %+v", image)
	}
	if message.Params.Item.Result.Content[0].Type != "text" {
		t.Fatal("text output must stay untouched")
	}

	result, err := a.computerUseImageRPC(map[string]any{"imageId": image.CodexrmImage.ID, "offset": float64(0)})
	if err != nil {
		t.Fatal(err)
	}
	value := result.(map[string]any)
	file := value["file"].(map[string]any)
	if file["mimeType"] != "image/png" || file["size"] != int64(len(mustDecode(t, computerUsePNG))) {
		t.Fatalf("unexpected file metadata: %+v", file)
	}
	if chunk, err := base64.StdEncoding.DecodeString(value["data"].(string)); err != nil || !bytes.Equal(chunk, mustDecode(t, computerUsePNG)) {
		t.Fatal("screenshot bytes changed in transit")
	}
	if _, err := a.computerUseImageRPC(map[string]any{"imageId": image.CodexrmImage.ID, "version": "stale"}); err == nil {
		t.Fatal("accepted a stale screenshot version")
	}
	if _, err := a.computerUseImageRPC(map[string]any{"imageId": "missing"}); err == nil {
		t.Fatal("accepted an unknown screenshot")
	}
	if _, err := a.computerUseImageRPC(map[string]any{}); err == nil {
		t.Fatal("accepted a request without an id")
	}
}

func TestCaptureComputerUseImagesLeavesOtherItemsAlone(t *testing.T) {
	a := &Agent{}
	raw := json.RawMessage(`{"method":"item/completed","params":{"item":{"type":"userMessage","content":[{"type":"image","mimeType":"image/png","data":"` + computerUsePNG + `"}]}}}`)
	if captured := a.captureComputerUseImages(raw); !bytes.Equal(captured, raw) {
		t.Fatal("user messages must keep their inline images")
	}
}

func TestComputerUseElicitationKeepsPersistentGrants(t *testing.T) {
	request := json.RawMessage(`{"method":"mcpServer/elicitation/request","params":{"serverName":"cua_repl","threadId":"thread"}}`)
	if retainsSessionApproval(request, json.RawMessage(`{"action":"accept"}`)) {
		t.Fatal("a one-off approval must not pin the thread")
	}
	if !retainsSessionApproval(request, json.RawMessage(`{"action":"accept","_meta":{"persist":"always"}}`)) {
		t.Fatal("a persistent approval must survive an idle release")
	}
	if !retainsSessionApproval(request, json.RawMessage(`{"action":"accept","_meta":{"persist":"session"}}`)) {
		t.Fatal("a session approval must survive an idle release")
	}
	if retainsSessionApproval(request, json.RawMessage(`{"action":"decline"}`)) {
		t.Fatal("a decline is not a grant")
	}
}

func mustDecode(t *testing.T, encoded string) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
