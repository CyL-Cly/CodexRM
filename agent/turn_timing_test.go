package agent

import (
	"encoding/json"
	"testing"
	"time"
)

func TestTimingUnionAndHistory(t *testing.T) {
	a := new(Agent)
	key := timedTurn{"chat", "turn"}
	a.startTiming(key)
	start := time.Unix(100, 0)
	clock := a.timings[key]
	clock.change(1, start)
	clock.change(1, start.Add(time.Second))
	clock.change(-1, start.Add(2*time.Second))
	clock.change(-1, start.Add(3*time.Second))
	clock.change(1, start.Add(4*time.Second))
	clock.change(-1, start.Add(6*time.Second))
	if clock.duration(start.Add(time.Minute)) != 5000 {
		t.Fatal(clock)
	}
	for _, method := range []string{"thread/resume", "thread/turns/list", "codexrm/thread/snapshot"} {
		raw := json.RawMessage(`{"thread":{"id":"chat","turns":[{"id":"turn"},{"id":"other"}]},"nextCursor":"more"}`)
		if method == "thread/turns/list" {
			raw = json.RawMessage(`{"data":[{"id":"turn"},{"id":"other"}],"nextCursor":"more"}`)
		}
		if string(a.timedHistory(method, "other", raw)) != string(raw) {
			t.Fatal("leaked timing")
		}
		var response struct {
			NextCursor string
			Thread     struct {
				Turns      []map[string]any
				NextCursor string
			}
			Data []map[string]any
		}
		got := a.timedHistory(method, "chat", raw)
		if err := json.Unmarshal(got, &response); err != nil {
			t.Fatal(err)
		}
		turns := response.Thread.Turns
		if method == "thread/turns/list" {
			turns = response.Data
		}
		if response.NextCursor != "more" || response.Thread.NextCursor != "" || len(turns) != 2 || turns[0]["codexrmApprovalWaitMs"] != float64(5000) || turns[1]["codexrmApprovalWaitMs"] != nil {
			t.Fatalf("%s: %s", method, got)
		}
	}
}

func TestApprovalTimingEvents(t *testing.T) {
	a := &Agent{approvals: map[string]approval{}}
	forward := func(raw string) { a.forward(json.RawMessage(raw)) }
	forward(`{"method":"turn/started","params":{"threadId":"chat","turn":{"id":"turn"}}}`)
	forward(`{"id":1,"method":"item/tool/requestUserInput","params":{"threadId":"chat","turnId":"turn","isBlocking":false}}`)
	forward(`{"id":2,"method":"item/fileChange/requestApproval","params":{"threadId":"chat","turnId":"turn"}}`)
	clock := a.timings[timedTurn{"chat", "turn"}]
	if clock.pending != 1 {
		t.Fatal(clock)
	}
	forward(`{"method":"serverRequest/resolved","params":{"threadId":"chat","requestId":2}}`)
	if clock.pending != 0 {
		t.Fatal(clock)
	}
	forward(`{"id":3,"method":"mcpServer/elicitation/request","params":{"threadId":"chat","turnId":"turn","serverName":"cua_repl"}}`)
	if clock.pending != 1 {
		t.Fatal(clock)
	}
	raw := `{"method":"turn/completed","params":{"threadId":"chat","turn":{"id":"turn","status":"completed"}}}`
	forward(raw)
	if !clock.complete || clock.pending != 0 {
		t.Fatal(clock)
	}
	var event struct{ Params struct{ Turn map[string]any } }
	if json.Unmarshal(withApprovalTime(json.RawMessage(raw), 5000), &event) != nil || event.Params.Turn["codexrmApprovalWaitMs"] != float64(5000) || event.Params.Turn["status"] != "completed" {
		t.Fatal(event)
	}
}
