package remoteclient

import (
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type hubClient struct {
	conn *websocket.Conn
	ch   chan []byte
	done chan struct{}
	once sync.Once
}

func (c *hubClient) close() {
	c.once.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

type hub struct {
	mu      sync.RWMutex
	clients map[*hubClient]struct{}
}

func newHub() *hub {
	return &hub{clients: map[*hubClient]struct{}{}}
}

func (h *hub) broadcast(evType string, payload any) {
	b, err := jsonMarshalNoEscape(event{Type: evType, Payload: payload, Ts: nowMS()})
	if err != nil {
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.clients {
		select {
		case c.ch <- b:
		default:
			// Slow local UI client: drop to avoid unbounded memory growth.
		}
	}
}

func (h *hub) closeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		c.close()
		delete(h.clients, c)
	}
}

func (h *hub) clientCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

func (h *hub) serveWS(g guardConfig) http.Handler {
	up := websocket.Upgrader{
		CheckOrigin:  func(r *http.Request) bool { return g.allowed(r) },
		Subprotocols: []string{"codexrm-client"},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		c := &hubClient{conn: conn, ch: make(chan []byte, 256), done: make(chan struct{})}
		h.mu.Lock()
		h.clients[c] = struct{}{}
		h.mu.Unlock()
		defer func() {
			c.close()
			h.mu.Lock()
			delete(h.clients, c)
			h.mu.Unlock()
		}()
		conn.SetReadLimit(64 << 10)
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		conn.SetPongHandler(func(string) error {
			return conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		})
		go func() {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					c.close()
					return
				}
				_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
			}
		}()
		pingTicker := time.NewTicker(25 * time.Second)
		defer pingTicker.Stop()
		for {
			select {
			case <-c.done:
				return
			case <-pingTicker.C:
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
					c.close()
					return
				}
			case b := <-c.ch:
				_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
					c.close()
					return
				}
			}
		}
	})
}
