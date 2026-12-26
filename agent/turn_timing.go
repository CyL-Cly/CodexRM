package agent

import (
	"encoding/json"
	"time"
)

type timedTurn struct{ thread, turn string }

// Protected by Agent.mu along with the corresponding pending requests.
// Only turns observed from their start can have a known approval duration.
type turnTiming struct {
	pending  int
	since    time.Time
	waited   time.Duration
	complete bool
}

func (t *turnTiming) change(delta int, now time.Time) {
	if t == nil || t.complete {
		return
	}
	if t.pending == 0 && delta > 0 {
		t.since = now
	}
	t.pending += delta
	if t.pending == 0 {
		t.waited += now.Sub(t.since)
	}
}

func (t *turnTiming) duration(now time.Time) int64 {
	wait := t.waited
	if t.pending > 0 {
		wait += now.Sub(t.since)
	}
	return wait.Milliseconds()
}

func (a *Agent) startTiming(key timedTurn) {
	if key.thread == "" || key.turn == "" || a.timings[key] != nil {
		return
	}
	if a.timings == nil {
		a.timings = make(map[timedTurn]*turnTiming)
	}
	if len(a.timedTurns) >= 1024 {
		delete(a.timings, a.timedTurns[0])
		a.timedTurns = a.timedTurns[1:]
	}
	a.timedTurns = append(a.timedTurns, key)
	a.timings[key] = &turnTiming{}
}

func (a *Agent) resolveApproval(key string, p approval) {
	if p.Timed {
		a.timings[timedTurn{p.ThreadID, p.TurnID}].change(-1, time.Now())
	}
	delete(a.approvals, key)
}

func timedApproval(method string, params json.RawMessage) bool {
	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval":
		return true
	case "mcpServer/elicitation/request":
		var p struct {
			ServerName string
			Meta       struct {
				Kind string `json:"codex_approval_kind"`
			} `json:"_meta"`
			RequestedSchema struct{ Properties map[string]json.RawMessage }
		}
		if json.Unmarshal(params, &p) != nil {
			return false
		}
		return p.Meta.Kind != "" || len(p.RequestedSchema.Properties) == 0 && (p.ServerName == "cua_repl" || p.ServerName == "node_repl")
	}
	return false
}

func withApprovalTime(raw json.RawMessage, ms int64) json.RawMessage {
	var root, params, turn map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil || json.Unmarshal(root["params"], &params) != nil || json.Unmarshal(params["turn"], &turn) != nil || turn == nil {
		return raw
	}
	turn["codexrmApprovalWaitMs"] = mustJSON(ms)
	params["turn"] = mustJSON(turn)
	root["params"] = mustJSON(params)
	return mustJSON(root)
}

// Never hold the approval lock while decoding large transcripts.
func (a *Agent) timedHistory(method, thread string, raw json.RawMessage) json.RawMessage {
	if thread == "" || (method != "thread/turns/list" && method != "thread/resume" && method != "thread/read" && method != "codexrm/thread/snapshot") {
		return raw
	}
	a.mu.Lock()
	times := make(map[string]int64)
	now := time.Now()
	for key, t := range a.timings {
		if key.thread == thread {
			times[key.turn] = t.duration(now)
		}
	}
	a.mu.Unlock()
	if len(times) == 0 {
		return raw
	}
	var root, container map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil {
		return raw
	}
	field := "data"
	if method == "thread/turns/list" {
		container = root
	} else {
		if json.Unmarshal(root["thread"], &container) != nil {
			return raw
		}
		field = "turns"
	}
	var turns []json.RawMessage
	if json.Unmarshal(container[field], &turns) != nil {
		return raw
	}
	changed := false
	for i, value := range turns {
		var meta struct{ ID string }
		if json.Unmarshal(value, &meta) != nil {
			continue
		}
		if ms, ok := times[meta.ID]; ok {
			var turn map[string]json.RawMessage
			if json.Unmarshal(value, &turn) != nil || turn == nil {
				continue
			}
			turn["codexrmApprovalWaitMs"] = mustJSON(ms)
			turns[i] = mustJSON(turn)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	container[field] = mustJSON(turns)
	if field == "turns" {
		root["thread"] = mustJSON(container)
	}
	return mustJSON(root)
}
