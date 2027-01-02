package desktopapp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func sandboxPolicy(sandbox string) object {
	switch sandbox {
	case "danger-full-access":
		return object{"type": "dangerFullAccess"}
	case "workspace-write":
		return object{"type": "workspaceWrite", "writableRoots": []string{}, "networkAccess": false, "excludeTmpdirEnvVar": false, "excludeSlashTmp": false}
	default:
		return object{"type": "readOnly", "networkAccess": false}
	}
}

func textInput(text string) object {
	return object{"type": "text", "text": text, "text_elements": []any{}}
}

func (c *session) inputs(in sendRequest) ([]object, error) {
	var inputs []object
	if strings.TrimSpace(in.Text) != "" {
		inputs = append(inputs, textInput(in.Text))
	}
	if len(in.Attachments) > 16 {
		return nil, errors.New("too many attachments")
	}
	for _, a := range in.Attachments {
		raw, err := base64.StdEncoding.DecodeString(a.DataBase64)
		if err != nil || len(raw) == 0 || !filepath.IsLocal(a.Name) || strings.ContainsAny(a.Name, "\\/:") {
			return nil, errors.New("invalid attachment")
		}
		switch a.MimeType {
		case "image/png", "image/jpeg", "image/webp", "image/gif":
			inputs = append(inputs, object{"type": "image", "url": "data:" + a.MimeType + ";base64," + a.DataBase64})
		default:
			// Preserve the file for future turns. Never use the supplied name as a path.
			dir := filepath.Join(c.store.dir, "desktop-attachments")
			if err := os.MkdirAll(dir, 0700); err != nil {
				return nil, errors.New("cannot prepare attachments")
			}
			f, err := os.CreateTemp(dir, "file-*")
			if err != nil {
				return nil, errors.New("cannot stage attachment")
			}
			_, err = f.Write(raw)
			if closeErr := f.Close(); err != nil || closeErr != nil {
				_ = os.Remove(f.Name())
				return nil, errors.New("cannot save attachment")
			}
			meta, _ := json.Marshal(object{"name": a.Name, "mimeType": a.MimeType, "path": f.Name(), "size": len(raw)})
			inputs = append(inputs, textInput(attachmentMarker+string(meta)))
		}
	}
	if len(inputs) == 0 {
		return nil, errors.New("message or attachment required")
	}
	return inputs, nil
}

func (c *session) send(w http.ResponseWriter, r *http.Request) {
	var in sendRequest
	if !decode(w, r, &in, 32<<20) {
		return
	}
	id := r.PathValue("id")
	meta := c.store.metadata(id)
	defaults := c.store.preferences()
	in.Model = first(in.Model, meta.Model, defaults.DefaultModel)
	in.Sandbox = first(in.Sandbox, meta.Sandbox)
	if in.Sandbox != "" && !validSandbox(in.Sandbox) {
		fail(w, 400, "invalid sandbox")
		return
	}
	c.mu.Lock()
	l := c.state(id)
	loaded, current := l.loaded, l.summary
	c.mu.Unlock()
	if current.Running {
		fail(w, 409, "turn already active")
		return
	}
	if !loaded {
		var result threadResult
		if err := c.call(r.Context(), "thread/resume", object{"threadId": id, "excludeTurns": true}, &result); err != nil {
			rpcError(w, err)
			return
		}
		c.mu.Lock()
		l.loaded = true
		l.summary = c.summary(result.thread(), false)
		current = l.summary
		c.mu.Unlock()
	}
	in.Effort = first(in.Effort, meta.Effort, current.Effort, defaults.DefaultEffort)
	in.Sandbox = first(in.Sandbox, current.Sandbox, defaults.DefaultSandbox)
	inputs, err := c.inputs(in)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	params := object{"threadId": id, "input": inputs, "sandboxPolicy": sandboxPolicy(in.Sandbox), "approvalPolicy": "on-request"}
	if in.Model != "" {
		params["model"] = in.Model
	}
	if in.Effort != "" {
		params["effort"] = in.Effort
	}
	var result struct{ Turn rpcTurn }
	if err := c.call(r.Context(), "turn/start", params, &result); err != nil {
		rpcError(w, err)
		return
	}
	meta.threadOptions = in.threadOptions
	_ = c.store.setMeta(id, meta)
	c.mu.Lock()
	l.summary.Model = first(in.Model, l.summary.Model)
	l.summary.Effort = in.Effort
	l.summary.Sandbox = in.Sandbox
	if l.lastDone != result.Turn.ID {
		l.turn = result.Turn.ID
		l.summary.Status, l.summary.Running = "active", true
	}
	c.updated(l)
	c.mu.Unlock()
	respond(w, object{"ok": true, "turnId": result.Turn.ID})
}

func (c *session) interrupt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.mu.Lock()
	var turnID string
	if l := c.live[id]; l != nil {
		turnID = l.turn
	}
	c.mu.Unlock()
	if turnID == "" {
		_, turns, err := c.read(r.Context(), id, true)
		if err != nil {
			rpcError(w, err)
			return
		}
		for _, turn := range turns {
			if turn.Status == "inProgress" {
				turnID = turn.ID
			}
		}
	}
	if turnID == "" {
		fail(w, 409, "no active turn")
		return
	}
	if err := c.call(r.Context(), "turn/interrupt", object{"threadId": id, "turnId": turnID}, nil); err != nil {
		rpcError(w, err)
		return
	}
	ok(w)
}
