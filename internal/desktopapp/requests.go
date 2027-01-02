package desktopapp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
)

type pendingRequest struct {
	id, threadID, turnID, method string
	rawID                        json.RawMessage
	payload                      object
	input, responding            bool
}

func requestID(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw)
}

func (c *session) requested(n notification, raw json.RawMessage, l *liveThread) {
	// Keep the full permission tree for both the card and the eventual grant.
	// Decoding arbitrary permission values through float64 can change them.
	var body struct{ Params object }
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&body) != nil || body.Params == nil {
		return
	}
	id := requestID(n.ID)
	if id == "" {
		return
	}
	p := &pendingRequest{id: id, rawID: n.ID, threadID: l.summary.ID, turnID: n.Params.TurnID, method: n.Method, payload: body.Params, input: n.Method == "item/tool/requestUserInput"}
	p.payload["id"], p.payload["method"], p.payload["threadId"] = id, n.Method, p.threadID
	c.pending[id] = p
	if p.input {
		l.summary.HasUserInput = true
		c.events.send("userInput.requested", object{"threadId": p.threadID, "request": p.payload})
	} else {
		l.summary.HasApproval = true
		c.events.send("approval.requested", object{"threadId": p.threadID, "approval": p.payload})
	}
}

func (c *session) resolved(p *pendingRequest) {
	if c.pending[p.id] != p {
		return
	}
	delete(c.pending, p.id)
	l := c.state(p.threadID)
	l.summary.HasApproval, l.summary.HasUserInput = false, false
	for _, other := range c.pending {
		if other.threadID != p.threadID {
			continue
		}
		if other.input {
			l.summary.HasUserInput = true
		} else {
			l.summary.HasApproval = true
		}
	}
	if p.input {
		c.events.send("userInput.resolved", object{"threadId": p.threadID, "request": p.payload})
	} else {
		c.events.send("approval.resolved", object{"threadId": p.threadID, "approval": p.payload})
	}
}

func (c *session) resolve(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Decision string
		Answers  map[string]json.RawMessage
	}
	if !decode(w, r, &in, 1<<20) {
		return
	}
	input := strings.HasPrefix(r.URL.Path, prefix+"user-input/")
	result := object{}
	if input {
		if in.Answers == nil {
			fail(w, 400, "answers required")
			return
		}
		answers := map[string]object{}
		for id, v := range in.Answers {
			var single string
			var list []string
			var nested struct{ Answers []string }
			switch {
			case json.Unmarshal(v, &single) == nil:
				list = []string{single}
			case json.Unmarshal(v, &list) == nil:
			case json.Unmarshal(v, &nested) == nil && nested.Answers != nil:
				list = nested.Answers
			default:
				fail(w, 400, "invalid answers")
				return
			}
			answers[id] = object{"answers": list}
		}
		result["answers"] = answers
	} else {
		switch in.Decision {
		case "accept", "acceptForSession", "decline", "cancel":
			result["decision"] = in.Decision
		default:
			fail(w, 400, "invalid decision")
			return
		}
	}
	c.mu.Lock()
	p := c.pending[r.PathValue("id")]
	if p == nil || p.input != input || p.responding {
		c.mu.Unlock()
		fail(w, 404, "no such pending request")
		return
	}
	p.responding = true
	c.mu.Unlock()
	if p.method == "item/permissions/requestApproval" {
		result = object{"permissions": object{}, "scope": "turn"}
		if in.Decision == "accept" || in.Decision == "acceptForSession" {
			result["permissions"] = p.payload["permissions"]
			if in.Decision == "acceptForSession" {
				result["scope"] = "session"
			}
		}
	}
	data, _ := json.Marshal(object{"id": p.rawID, "result": result})
	err := c.client.WriteRaw(data)
	c.mu.Lock()
	if err == nil && c.pending[p.id] == p {
		c.resolved(p)
		c.updated(c.state(p.threadID))
	}
	p.responding = false
	c.mu.Unlock()
	if err != nil {
		rpcError(w, err)
		return
	}
	ok(w)
}
