package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/gorilla/websocket"
)

func TestRelayStreamingBurstKeepsSocketAndCriticalEvents(t *testing.T) {
	var want strings.Builder
	pieces := make([]string, 512)
	for i := range pieces {
		pieces[i] = "第" + strconv.Itoa(i) + "段\"\n"
		want.WriteString(pieces[i])
	}
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		queue := newRelayEventQueue(conn)
		a := &Agent{relayEvents: queue}
		// Simulate an event writer temporarily held up by a large relay response.
		for _, piece := range pieces {
			delta := json.RawMessage(`{"method":"item/agentMessage/delta","params":{"threadId":"thread","delta":` + string(mustJSON(piece)) + `}}`)
			a.publishEvent(protocol.Envelope{Type: protocol.TypeServerMessage, Message: delta})
		}
		if len(queue.frames) != relayStreamingSlots || len(queue.pendingDeltas) != 1 || queue.droppedStream {
			t.Error("burst consumed critical slots or lost text instead of coalescing")
		}
		for _, message := range []json.RawMessage{
			json.RawMessage(`{"id":"approval_1","method":"item/commandExecution/requestApproval"}`),
			json.RawMessage(`{"method":"item/completed"}`),
			json.RawMessage(`{"method":"turn/completed"}`),
		} {
			a.publishEvent(protocol.Envelope{Type: protocol.TypeServerMessage, Message: message})
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go a.writeRelayEvents(ctx, queue)
		// A new request can still receive its reply over the exact same socket.
		var ping protocol.Envelope
		if err := conn.ReadJSON(&ping); err != nil {
			return
		}
		_ = a.write(conn, protocol.Envelope{Type: protocol.TypePong, PingID: ping.PingID})
	}))
	defer server.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var critical []string
	var got strings.Builder
	deltas := 0
	for {
		var env protocol.Envelope
		if err := conn.ReadJSON(&env); err != nil {
			t.Fatalf("relay socket dropped during streaming burst: %v", err)
		}
		if env.Type == protocol.TypePong {
			if env.PingID != "after-burst" {
				t.Fatalf("unexpected pong: %+v", env)
			}
			break
		}
		var note struct {
			Method string
			Params struct{ Delta string }
		}
		if err := json.Unmarshal(env.Message, &note); err != nil {
			t.Fatal(err)
		}
		if note.Method == "item/agentMessage/delta" {
			if len(critical) > 0 {
				t.Fatal("streaming text overtook an approval or completion")
			}
			got.WriteString(note.Params.Delta)
			deltas++
		} else {
			critical = append(critical, note.Method)
			if note.Method == "turn/completed" {
				if err := conn.WriteJSON(protocol.Envelope{Type: protocol.TypePing, PingID: "after-burst"}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if deltas <= 64 || deltas >= 512 {
		t.Fatalf("expected a bounded burst, got %d deltas", deltas)
	}
	if got.String() != want.String() {
		t.Fatalf("burst text lost or reordered: got %d bytes, want %d", got.Len(), want.Len())
	}
	if got := strings.Join(critical, ","); got != "item/commandExecution/requestApproval,item/completed,turn/completed" {
		t.Fatalf("critical events changed or missing: %v", critical)
	}
}

func TestRelayStreamingByteBudgetStillAllowsRequests(t *testing.T) {
	queue := newRelayEventQueue(nil)
	// Byte pressure can occur well before the frame-count watermark.
	queue.bytes.Store(relayStreamingBytes)
	queue.enqueue(protocol.Envelope{Type: protocol.TypeServerMessage,
		Message: json.RawMessage(`{"method":"item/commandExecution/outputDelta","params":{"delta":"out"}}`)})
	if len(queue.frames) != 0 || queue.bytes.Load() != relayStreamingBytes {
		t.Fatal("streaming preview consumed the reserved byte budget")
	}
	queue.enqueue(protocol.Envelope{Type: protocol.TypeServerMessage,
		Message: json.RawMessage(`{"id":7,"method":"item/commandExecution/outputDelta"}`)})
	if len(queue.frames) != 1 || queue.bytes.Load() <= relayStreamingBytes {
		t.Fatal("request with an ID must not be dropped as a preview")
	}
	frame, size := queue.nextFrame()
	if size != 0 || !strings.Contains(string(frame), `"delta":"out"`) {
		t.Fatalf("pending output must precede the request without debiting the reserve: %s", frame)
	}
	frame, size = queue.nextFrame()
	if size != int64(len(frame)) || !strings.Contains(string(frame), `"id":7`) || queue.bytes.Add(-size) != relayStreamingBytes {
		t.Fatal("request reordered or incorrectly charged")
	}
}

func TestRelayStreamingDrainAndOrdering(t *testing.T) {
	for _, method := range []string{
		"item/agentMessage/delta", "item/plan/delta", "item/reasoning/textDelta",
		"item/reasoning/summaryTextDelta", "item/commandExecution/outputDelta", "item/fileChange/outputDelta",
	} {
		t.Run(method, func(t *testing.T) {
			q := newRelayEventQueue(nil)
			q.bytes.Store(relayStreamingBytes)
			send := func(client, item, turn, thread, text string, index int) {
				q.enqueue(protocol.Envelope{Type: protocol.TypeServerMessage, ClientID: client,
					Message: mustJSON(map[string]any{"method": method, "params": map[string]any{
						"itemId": item, "turnId": turn, "threadId": thread, "delta": text, "summaryIndex": index,
					}})})
			}
			send("a", "i", "t", "h", "one", 0)
			send("a", "i", "t", "h", " + two", 0)
			send("b", "i", "t", "h", "client", 0)
			send("b", "j", "t", "h", "item", 0)
			send("b", "j", "u", "h", "turn", 0)
			send("b", "j", "u", "k", "thread", 0)
			send("b", "j", "u", "k", "index", 1)
			send("a", "i", "t", "h", "last", 0)
			if len(q.frames) != 0 || q.bytes.Load() != relayStreamingBytes {
				t.Fatal("pending text consumed the ordinary frame or byte reserve")
			}
			for _, want := range []string{"one + two", "client", "item", "turn", "thread", "index", "last"} {
				frame, size := q.nextFrame()
				var env protocol.Envelope
				var note struct {
					Method string
					Params struct {
						Delta        string
						SummaryIndex int
					}
				}
				if size != 0 || json.Unmarshal(frame, &env) != nil || json.Unmarshal(env.Message, &note) != nil ||
					note.Method != method || note.Params.Delta != want ||
					(want == "index" && (env.ClientID != "b" || note.Params.SummaryIndex != 1)) {
					t.Fatalf("want %q without waiting for a completion, got %s", want, frame)
				}
			}
			if frame, _ := q.nextFrame(); frame != nil || len(q.pendingDeltas) != 0 {
				t.Fatal("drained stream left extra frames")
			}
		})
	}
}

func TestRelayStreamingBoundedRunsAndRecovery(t *testing.T) {
	q := newRelayEventQueue(nil)
	q.bytes.Store(relayStreamingBytes)
	send := func(client, text string) {
		q.enqueue(protocol.Envelope{Type: protocol.TypeServerMessage, ClientID: client,
			Message: mustJSON(map[string]any{"method": "item/plan/delta", "params": map[string]string{"delta": text}})})
	}
	send("a", strings.Repeat("x", relayMaxDeltaBytes-1))
	q.enqueue(protocol.Envelope{Type: protocol.TypeServerMessage, Message: json.RawMessage(`{"method":"item/completed"}`)})
	send("a", "y")
	if len(q.pendingDeltas) != 2 || q.droppedStream {
		t.Fatal("completion must separate runs without losing text at the byte limit")
	}
	send("a", "z")
	if !q.droppedStream || string(q.pendingDeltas[1].text) != "y" {
		t.Fatal("stream exceeded its byte cap across a completion")
	}
	for i := 0; i < relayMaxPendingDeltas; i++ {
		send(strconv.Itoa(i), "new stream")
	}
	if len(q.pendingDeltas) != relayMaxPendingDeltas || len(q.frames) != 1 || q.overflowed {
		t.Fatal("run limit consumed critical slots or closed the connection")
	}
	// The writer catches up. Newly admitted frames must follow older runs.
	q.bytes.Add(-relayStreamingBytes)
	send("a", "recovered")
	for i := 0; i < relayMaxPendingDeltas+2; i++ {
		frame, size := q.nextFrame()
		q.bytes.Add(-size)
		if frame == nil || (i == 1 && !strings.Contains(string(frame), "item/completed")) ||
			(i == 2 && !strings.Contains(string(frame), `"delta":"y"`)) ||
			(i == relayMaxPendingDeltas+1 && !strings.Contains(string(frame), "recovered")) {
			t.Fatalf("wrong frame at position %d", i)
		}
	}
	if q.bytes.Load() != 0 || len(q.frames) != 0 || len(q.pendingDeltas) != 0 {
		t.Fatal("outstanding relay bytes or frames after recovery")
	}
}

func TestRelayStreamingRoutingAndNonTextBoundaries(t *testing.T) {
	q := newRelayEventQueue(nil)
	q.bytes.Store(relayStreamingBytes)
	send := func(raw string, skip ...string) {
		q.enqueue(protocol.Envelope{Type: protocol.TypeServerMessage, SkipDirect: skip, Message: json.RawMessage(raw)})
	}
	const first = `{"method":"item/agentMessage/delta","params":{"delta":"a"}}`
	send(first, "x", "y")
	send(first, "y", "x")
	send(first, "x")
	send(`{"id":0,"method":"item/agentMessage/delta","params":{"delta":"request"}}`)
	send(`{"method":"item/agentMessage/delta","params":{"delta":null}}`)
	send(first, "x")
	if len(q.pendingDeltas) != 3 || len(q.frames) != 2 {
		t.Fatal("routing boundary, RPC id or non-string delta misclassified")
	}
	for i, want := range []string{`"delta":"aa"`, `"delta":"a"`, `"id":0`, `"delta":null`, `"delta":"a"`} {
		frame, size := q.nextFrame()
		q.bytes.Add(-size)
		if !strings.Contains(string(frame), want) {
			t.Fatalf("frame %d: want %s, got %s", i, want, frame)
		}
	}
	if q.bytes.Load() != relayStreamingBytes {
		t.Fatal("non-text frame accounting did not balance")
	}
}
