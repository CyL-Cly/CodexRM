// Loopback-only encrypted relay fixture for TelegramChatCheck. Run: go run ./tools/chat-qa-relay.go
package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/gorilla/websocket"
)

const client = "cli_00000000-0000-4000-8000-000000000001"
const id = "chat-qa-existing"
const otherID = "chat-qa-other"
const cwd = "/qa"

type object = map[string]any

type frame struct {
	Step string `json:"step"`
	Data []byte `json:"data"`
}
type peer struct {
	*websocket.Conn
	channel *securechannel.Channel
}
type request struct {
	ID     int    `json:"id"`
	Method string `json:"method"`
	Params struct {
		DeliveryID        string   `json:"codexrmDeliveryId"`
		ReceiptID         string   `json:"id"`
		ThreadID          string   `json:"threadId"`
		TurnID            string   `json:"turnId"`
		Input             []object `json:"input"`
		CollaborationMode object   `json:"collaborationMode"`
		Path              string   `json:"path"`
		Enabled           bool     `json:"enabled"`
	} `json:"params"`
}
type approval struct {
	peer   *peer
	id     int
	turn   object
	thread string
}
type fixture struct {
	sync.Mutex
	online               bool
	receiptID            string
	acknowledged         bool
	checks               int
	peers                map[*peer]bool
	turns                map[string][]object
	waiting              []approval
	sent                 []string
	sends                []object
	desktopWriter        bool
	desktopCloseCalls    int
	replyButtonsDisabled bool
	deleteUnsupported    bool
	deleteCalls          int
}

func (f *fixture) thread(thread string) object {
	name := "聊天缓存验收"
	if thread == otherID {
		name = "独立 QA 聊天"
	}
	return object{"id": thread, "name": name, "cwd": cwd, "createdAt": 1796406600, "turns": f.turns[thread]}
}

func (p *peer) secure(step string, data []byte) error {
	return p.WriteJSON(object{"type": "secure", "secure": frame{step, data}})
}

func (p *peer) status(kind string, online bool) {
	status := "disconnected"
	if online {
		status = "connected"
	}
	_ = p.WriteJSON(object{"type": kind, "status": status})
}

func (p *peer) reply(id int, value object) {
	p.rpcMessage(object{"id": id, "result": value})
}

func (p *peer) event(method string, params object) {
	p.rpcMessage(object{"method": method, "params": params})
}

func (p *peer) rpcMessage(message object) {
	data, err := json.Marshal(object{"type": "server_message", "message": message})
	if err != nil {
		panic(err)
	}
	encrypted, err := p.channel.Seal(data)
	if err == nil {
		_ = p.secure("data", encrypted)
	}
}

func (f *fixture) control(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	switch r.URL.Path {
	case "/qa/reset":
		f.receiptID, f.checks, f.acknowledged = "", 0, false
		for p := range f.peers {
			_ = p.Close()
		}
		f.online, f.waiting, f.sent = false, nil, []string{}
		f.sends = []object{}
		f.desktopWriter, f.desktopCloseCalls = false, 0
		f.replyButtonsDisabled = false
		f.deleteUnsupported, f.deleteCalls = false, 0
		f.turns = map[string][]object{id: {{"id": "cached-turn", "status": "completed", "startedAt": 1796406600, "completedAt": 1796406600,
			"items": []object{
				{"id": "cached-user", "type": "userMessage", "content": []object{{"type": "text", "text": "请给出下一步选项。"}}},
				{"id": "progress", "type": "agentMessage", "phase": "commentary", "text": "进度而不是最终回复。\n\n" +
					"```codexrm-actions\n[[{\"label\":\"错误的进度按钮\",\"prompt\":\"Should not be a button\"}]]\n```"},
				{"id": "cached-reply", "type": "agentMessage", "phase": "final_answer", "text": "离线也能读到这条回复。\n\n可点击下面的建议继续。\n\n" +
					"```codexrm-actions\n[[{\"label\":\"列出改动\",\"prompt\":\"请列出改动。\"},{\"label\":\"查看文档\",\"url\":\"https://example.org/docs\"}]]\n```"},
			}}}, otherID: {}}
	case "/qa/delete-unsupported", "/qa/delete-supported":
		f.deleteUnsupported = r.URL.Path == "/qa/delete-unsupported"
	case "/qa/desktop-writer":
		f.desktopWriter = true
	case "/qa/desktop-gone":
		f.desktopWriter = false
	case "/qa/online", "/qa/offline":
		f.online = r.URL.Path == "/qa/online"
		if !f.online {
			f.waiting = nil
		}
		for p := range f.peers {
			p.status("agent_status", f.online)
		}
	case "/qa/lose-reply":
		if len(f.waiting) > 0 && f.receiptID != "" {
			a := f.waiting[0]
			f.waiting = f.waiting[1:]
			f.acknowledged = true
			f.turns[a.thread] = append(f.turns[a.thread], a.turn)
			f.online = false
			a.peer.status("agent_status", false)
		}
	case "/qa/complete-silently", "/qa/fail":
		turns := f.turns[id]
		last := turns[len(turns)-1]
		last["status"] = "completed"
		if r.URL.Path == "/qa/fail" {
			last["status"] = "failed"
			for p := range f.peers {
				p.event("turn/completed", object{"threadId": id, "turn": last})
			}
		}
	case "/qa/early-echo":
		if len(f.waiting) > 0 {
			a := f.waiting[0]
			a.peer.event("turn/started", object{"threadId": a.thread, "turn": object{"id": a.turn["id"], "status": "inProgress"}})
			for _, item := range a.turn["items"].([]object) {
				a.peer.event("item/started", object{"threadId": a.thread, "turnId": a.turn["id"], "item": item})
			}
		}
	case "/qa/ack", "/qa/ack-running", "/qa/ack-streamed", "/qa/ack-background-streamed":
		if len(f.waiting) > 0 {
			a := f.waiting[0]
			f.waiting = f.waiting[1:]
			f.turns[a.thread] = append(f.turns[a.thread], a.turn)
			if r.URL.Path == "/qa/ack-running" {
				a.turn["status"] = "inProgress"
				a.peer.reply(a.id, object{"turn": a.turn})
			} else if r.URL.Path == "/qa/ack-streamed" {
				turnID := a.turn["id"]
				started := object{"id": turnID, "status": "inProgress", "items": a.turn["items"]}
				a.peer.event("turn/started", object{"threadId": a.thread, "turn": started})
				a.peer.reply(a.id, object{"turn": started})
				for _, delta := range []string{"A streamed answer", " survives offline."} {
					a.peer.event("item/agentMessage/delta", object{
						"threadId": a.thread, "turnId": turnID, "itemId": "qa-streamed-reply", "delta": delta,
					})
				}
				// Deliberately omit the assistant item from both completion and the snapshot.
				a.peer.event("turn/completed", object{"threadId": a.thread, "turn": a.turn})
			} else if r.URL.Path == "/qa/ack-background-streamed" {
				turnID := a.turn["id"]
				started := object{"id": turnID, "status": "inProgress", "items": a.turn["items"]}
				a.peer.event("turn/started", object{"threadId": a.thread, "turn": started})
				a.peer.event("item/agentMessage/delta", object{
					"threadId": a.thread, "turnId": turnID, "itemId": "qa-background-reply", "delta": "Background reply survives sparse completion.",
				})
				a.peer.event("item/completed", object{
					"threadId": a.thread, "turnId": turnID,
					"item": object{"id": "qa-background-note", "type": "agentMessage", "text": "Background item was retained."},
				})
				// Both kinds of reply are deliberately excluded from completion and the snapshot; the receipt arrives last.
				a.peer.event("turn/completed", object{"threadId": a.thread, "turn": a.turn})
				a.peer.reply(a.id, object{"turn": started})
			} else {
				a.peer.reply(a.id, object{"turn": a.turn})
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	value := object{"checks": f.checks, "sent": f.sent, "submissions": f.sends, "desktopCloseCalls": f.desktopCloseCalls, "deleteCalls": f.deleteCalls}
	if r.URL.Path == "/qa/snapshot" {
		thread := r.URL.Query().Get("thread")
		if thread == "" {
			thread = id
		}
		value = object{"thread": f.thread(thread)}
	}
	_ = json.NewEncoder(w).Encode(value)
}

func (f *fixture) rpc(p *peer, req request) {
	r := object{}
	if f.desktopWriter && req.Params.ThreadID == id && (req.Method == "thread/resume" || req.Method == "turn/start") {
		p.rpcMessage(object{"id": req.ID, "error": object{"code": -32000, "message": "thread has an active writer"}})
		return
	}
	switch req.Method {
	case "codexrm/info":
		r["cwd"] = cwd
		r["threadSnapshots"] = true
		r["messageQueue"] = true
		r["closeCodexDesktop"], r["forceCloseCodexDesktop"] = true, true
		r["deliveryReceipts"] = true
	case "codexrm/delivery/status":
		if req.Params.ReceiptID != "" && req.Params.ReceiptID == f.receiptID && f.acknowledged {
			r = object{"threadId": id, "status": "accepted"}
		}
	case "thread/read":
		f.checks++
		turns := f.turns[req.Params.ThreadID]
		status := "idle"
		if len(turns) > 0 && turns[len(turns)-1]["status"] == "inProgress" {
			status = "active"
		}
		r["thread"] = object{"id": req.Params.ThreadID, "status": object{"type": status}}
	case "thread/turns/list":
		turns := f.turns[req.Params.ThreadID]
		if len(turns) > 0 {
			r["data"] = []object{turns[len(turns)-1]}
		}
	case "codexrm/desktop/close":
		f.desktopCloseCalls++
		r["closed"], f.desktopWriter = f.desktopWriter, false
	case "codexrm/thread/snapshot":
		r["thread"] = f.thread(req.Params.ThreadID)
	case "codexrm/workspace/list":
		r["workspaceReplyButtons"] = true
		r["workspaces"] = []object{{"name": "QA", "path": cwd, "replyButtonsDisabled": f.replyButtonsDisabled}, {"name": "Other", "path": "/qa-other"}}
	case "codexrm/workspace/replyButtons":
		if req.Params.Path == cwd {
			f.replyButtonsDisabled = !req.Params.Enabled
			r = object{"name": "QA", "path": cwd, "replyButtonsDisabled": f.replyButtonsDisabled}
		}
	case "model/list":
		r["data"] = []object{{"id": "qa-model", "model": "qa-model", "isDefault": true, "defaultReasoningEffort": "medium"}}
	case "thread/list":
		rows := []object{}
		for _, thread := range []string{id, otherID} {
			if _, exists := f.turns[thread]; exists {
				rows = append(rows, f.thread(thread))
			}
		}
		r["data"] = rows
	case "thread/delete":
		f.deleteCalls++
		if f.deleteUnsupported {
			p.rpcMessage(object{"id": req.ID, "error": object{"code": -32601, "message": "unknown method"}})
			return
		}
		delete(f.turns, req.Params.ThreadID)
		p.event("thread/deleted", object{"threadId": req.Params.ThreadID})
	case "thread/resume":
		r["thread"] = f.thread(req.Params.ThreadID)
		r["model"], r["reasoningEffort"] = "qa-model", "medium"
	case "turn/interrupt":
		for _, turn := range f.turns[req.Params.ThreadID] {
			if turn["id"] == req.Params.TurnID && turn["status"] == "inProgress" {
				turn["status"] = "interrupted"
				p.event("turn/completed", object{"threadId": req.Params.ThreadID, "turn": turn})
				break
			}
		}
	case "turn/start":
		if req.Params.ThreadID != id && req.Params.ThreadID != otherID {
			log.Printf("unexpected thread: %s", req.Params.ThreadID)
			return
		}
		if len(req.Params.Input) == 0 {
			return
		}
		text, _ := req.Params.Input[0]["text"].(string)
		key := time.Now().Format("150405.000000000")
		if text == "receipt-lost" {
			f.receiptID = req.Params.DeliveryID
		}
		f.sent = append(f.sent, text)
		f.sends = append(f.sends, object{"threadId": req.Params.ThreadID, "text": text, "mode": req.Params.CollaborationMode, "input": req.Params.Input})
		f.waiting = append(f.waiting, approval{p, req.ID, object{"id": "turn-" + key, "status": "completed", "startedAt": time.Now().Unix(),
			"items": []object{{"id": "item-" + key, "type": "userMessage", "content": req.Params.Input}}}, req.Params.ThreadID})
		return
	}
	p.reply(req.ID, r)
}

func (f *fixture) handle(p *peer, fr frame) error {
	switch fr.Step {
	case "hello":
		h, err := securechannel.Handshake(false, client, "", securechannel.Key{})
		if err != nil {
			return err
		}
		if _, _, _, err := h.ReadMessage(nil, fr.Data); err != nil {
			return err
		}
		wire, up, down, err := h.WriteMessage(nil, nil)
		if err != nil {
			return err
		}
		p.channel = securechannel.ResponderChannel(up, down)
		return p.secure("reply", wire)
	case "confirm", "data":
		if p.channel == nil {
			return errors.New("missing test handshake")
		}
		plain, err := p.channel.Open(fr.Data)
		if err != nil {
			return err
		}
		if fr.Step == "confirm" {
			if string(plain) != "ready" {
				return errors.New("unexpected confirm")
			}
			wire, err := p.channel.Seal([]byte("ready"))
			if err != nil {
				return err
			}
			return p.secure("confirm", wire)
		}
		var packet struct {
			Message request `json:"message"`
		}
		if err := json.Unmarshal(plain, &packet); err != nil {
			return err
		}
		f.rpc(p, packet.Message)
	}
	return nil
}

func (f *fixture) relay(w http.ResponseWriter, r *http.Request) {
	u := websocket.Upgrader{Subprotocols: []string{"codexrm"}}
	conn, err := u.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	p := &peer{Conn: conn}
	defer p.Close()
	f.Lock()
	f.peers[p] = true
	p.status("welcome", f.online)
	f.Unlock()
	defer func() { f.Lock(); delete(f.peers, p); f.Unlock() }()
	for {
		var packet struct {
			Secure *frame `json:"secure"`
		}
		if err := conn.ReadJSON(&packet); err != nil {
			return
		}
		if packet.Secure == nil {
			continue
		}
		f.Lock()
		err := f.handle(p, *packet.Secure)
		f.Unlock()
		if err != nil {
			log.Print(err)
			return
		}
	}
}

func main() {
	f := &fixture{peers: make(map[*peer]bool), sent: []string{}}
	http.HandleFunc("/qa/", f.control)
	http.HandleFunc("/api/v1/client/ws", f.relay)
	port := os.Getenv("CODEXRM_CHAT_QA_PORT")
	if port == "" {
		port = "18744"
	}
	log.Fatal(http.ListenAndServe("127.0.0.1:"+port, nil))
}
