package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/gorilla/websocket"
)

func TestDeliveryLostReplyAndRestart(t *testing.T) {
	var calls atomic.Int32
	ws := websocket.Upgrader{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := ws.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			var request struct {
				ID     json.RawMessage
				Params map[string]any
			}
			if c.ReadJSON(&request) != nil {
				return
			}
			calls.Add(1)
			if _, ok := request.Params["codexrmDeliveryId"]; ok {
				t.Error("leaked delivery metadata to Codex")
			}
			_ = c.WriteJSON(map[string]any{"id": request.ID, "result": map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}})
		}
	}))
	defer upstream.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	app, err := appserver.Dial(ctx, "ws"+strings.TrimPrefix(upstream.URL, "http"))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	cfg := Config{DataDir: t.TempDir()}
	a := &Agent{cfg: cfg, owners: map[string]string{}}
	env := protocol.Envelope{ClientID: "phone", Message: json.RawMessage(`{"id":1,"method":"turn/start","params":{"threadId":"thread","codexrmDeliveryId":"delivery-1","input":[{"type":"text","text":"sample private text"}]}}`)}
	a.handle(ctx, app, func(protocol.Envelope) error { return errors.New("lost reply") }, env, nil)
	a = &Agent{cfg: cfg, owners: map[string]string{}}
	var response struct {
		Result deliveryReceipt
		Error  *appserver.RPCError
	}
	receive := func(reply protocol.Envelope) error { return json.Unmarshal(reply.Message, &response) }
	a.handle(ctx, app, receive, env, nil)
	if calls.Load() != 1 || response.Error == nil || response.Error.Code != protocol.RPCOutcomeUnknownCode {
		t.Fatalf("duplicate: %d %+v", calls.Load(), response)
	}
	env.Message = json.RawMessage(`{"id":2,"method":"codexrm/delivery/status","params":{"threadId":"thread","id":"delivery-1"}}`)
	a.handle(ctx, app, receive, env, nil)
	if response.Result != (deliveryReceipt{"accepted", "thread", "turn-1"}) {
		t.Fatal(response.Result)
	}
	path, _ := a.deliveryPath("phone", "delivery-1", false)
	if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), "private") {
		t.Fatalf("receipt content: %s %v", b, err)
	}
	for _, query := range [][2]string{{"other", "thread"}, {"phone", "other"}} {
		got, err := a.deliveryStatus(query[0], map[string]any{"id": "delivery-1", "threadId": query[1]})
		if err != nil || got.Status != "unknown" {
			t.Fatal(got, err)
		}
	}
}

func TestDeliveryConcurrentCreationRejectionAndUnknown(t *testing.T) {
	a := &Agent{cfg: Config{DataDir: t.TempDir()}}
	claim := func(method string) (*deliveryClaim, error) {
		return a.claimDelivery("phone", method, map[string]any{"codexrmDeliveryId": "one", "threadId": "t"}, true)
	}
	status := func(want string) {
		t.Helper()
		got, err := a.deliveryStatus("phone", map[string]any{"id": "one"})
		if err != nil || got.Status != want {
			t.Fatal(got, err)
		}
	}
	start, err := claim("thread/start")
	if err != nil {
		t.Fatal(err)
	}
	start.finish(json.RawMessage(`{"thread":{"id":"t"}}`), nil)
	status("created")
	rejected, err := claim("turn/start")
	if err != nil {
		t.Fatal(err)
	}
	rejected.finish(nil, errors.New("not sent"))
	status("created")
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			delivery, err := claim("turn/start")
			if err == nil {
				wins.Add(1)
				delivery.finish(nil, &appserver.OutcomeUnknown{Cause: errors.New("lost")})
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal(wins.Load())
	}
	status("pending")
	if _, err := claim("codexrm/queue/add"); err == nil {
		t.Fatal("unknown outcome resubmitted")
	}
}
