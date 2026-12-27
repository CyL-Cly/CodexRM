package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/gorilla/websocket"
)

const testSecureRelayClient = "cli_01234567-89ab-cdef-0123-456789abcdef"

func testWebsocketPair(t *testing.T) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	upgraded := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade test websocket: %v", err)
			return
		}
		upgraded <- conn
	}))
	t.Cleanup(server.Close)
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var agentConn *websocket.Conn
	select {
	case agentConn = <-upgraded:
	case <-time.After(5 * time.Second):
		_ = client.Close()
		t.Fatal("test websocket was not upgraded")
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = agentConn.Close()
	})
	return client, agentConn
}

func testEncryptedRelay(t *testing.T) (*encryptedRelay, *securechannel.Channel, *websocket.Conn) {
	t.Helper()
	clientConn, agentConn := testWebsocketPair(t)
	a := &Agent{cfg: Config{DataDir: t.TempDir()}}
	key, err := securechannel.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	initiator, err := securechannel.Handshake(true, testSecureRelayClient, "", key)
	if err != nil {
		t.Fatal(err)
	}
	responder, err := securechannel.Handshake(false, testSecureRelayClient, "", key)
	if err != nil {
		t.Fatal(err)
	}
	hello, _, _, err := initiator.WriteMessage(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = responder.ReadMessage(nil, hello); err != nil {
		t.Fatal(err)
	}
	reply, r1, r2, err := responder.WriteMessage(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, i1, i2, err := initiator.ReadMessage(nil, reply)
	if err != nil {
		t.Fatal(err)
	}
	statePath := a.secureStatePath(testSecureRelayClient)
	if err := os.MkdirAll(filepath.Dir(statePath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, key[:], 0600); err != nil {
		t.Fatal(err)
	}
	relay := newEncryptedRelay(a, agentConn)
	relay.active[testSecureRelayClient] = &securePeer{channel: securechannel.ResponderChannel(r1, r2)}
	return relay, securechannel.InitiatorChannel(i1, i2), clientConn
}

func paddedRelayFrame(t *testing.T, method string, size int) []byte {
	t.Helper()
	makeFrame := func(padding string) []byte {
		message, err := json.Marshal(struct {
			Method string            `json:"method"`
			Params map[string]string `json:"params"`
		}{Method: method, Params: map[string]string{"padding": padding}})
		if err != nil {
			t.Fatal(err)
		}
		frame, err := json.Marshal(protocol.Envelope{Type: protocol.TypeServerMessage, ClientID: testSecureRelayClient, Message: message})
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	frame := makeFrame("")
	padding := size - len(frame)
	if padding < 0 {
		t.Fatalf("test frame overhead exceeds target size %d", size)
	}
	frame = makeFrame(strings.Repeat("x", padding))
	if len(frame) != size {
		t.Fatalf("test frame size = %d, want %d", len(frame), size)
	}
	return frame
}

func TestEncryptedRelayPublishEnforcesPlaintextLimit(t *testing.T) {
	for _, method := range []string{"item/completed", "turn/completed"} {
		t.Run(method+"/below", func(t *testing.T) {
			relay, clientChannel, clientConn := testEncryptedRelay(t)
			frame := paddedRelayFrame(t, method, securechannel.MaxPlaintext-1024)
			pubErr := make(chan error, 1)
			go func() {
				pubErr <- relay.publish(frame)
			}()
			if err := clientConn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			var env protocol.Envelope
			if err := clientConn.ReadJSON(&env); err != nil {
				t.Fatal(err)
			}
			if err := <-pubErr; err != nil {
				t.Fatalf("publish below the secure limit: %v", err)
			}
			if env.Secure == nil {
				t.Fatalf("expected a secure frame, got %+v", env)
			}
			plain, err := clientChannel.Open(env.Secure.Data)
			if err != nil || !bytes.Equal(plain, frame) {
				t.Fatalf("secure notification did not round trip: %v", err)
			}
		})
		t.Run(method+"/secure-overflow", func(t *testing.T) {
			relay, _, _ := testEncryptedRelay(t)
			frame := paddedRelayFrame(t, method, securechannel.MaxPlaintext+1024)
			if len(frame) >= protocol.MaxEnvelopeSize {
				t.Fatal("test must remain below the ordinary wire limit")
			}
			if err := relay.publish(frame); err == nil {
				t.Fatal("oversized critical notification was accepted")
			}
		})
	}
}

func TestEncryptedRelayWriterClosesAfterPublishFailure(t *testing.T) {
	relay, _, clientConn := testEncryptedRelay(t)
	queue := newRelayEventQueue(relay.conn)
	frame := paddedRelayFrame(t, "turn/completed", securechannel.MaxPlaintext+1024)
	queue.frames <- frame
	queue.bytes.Store(int64(len(frame)))
	done := make(chan struct{})
	go func() {
		relay.agent.writeEncryptedRelayEvents(context.Background(), queue, relay)
		close(done)
	}()
	if err := clientConn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var env protocol.Envelope
	if err := clientConn.ReadJSON(&env); err == nil {
		t.Fatal("RM connection stayed open after an unsendable critical notification")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("encrypted event writer did not propagate the publish failure")
	}
	if got := queue.bytes.Load(); got != 0 {
		t.Fatalf("queue byte accounting after failure = %d", got)
	}
}

func TestRelayOversizeCriticalEventReconnects(t *testing.T) {
	for _, method := range []string{"item/completed", "turn/completed"} {
		t.Run(method, func(t *testing.T) {
			clientConn, agentConn := testWebsocketPair(t)
			queue := newRelayEventQueue(agentConn)
			var env protocol.Envelope
			frame := paddedRelayFrame(t, method, protocol.MaxEnvelopeSize+1024)
			if err := json.Unmarshal(frame, &env); err != nil {
				t.Fatal(err)
			}
			queue.enqueue(env)
			if !queue.overflowed {
				t.Fatal("oversized critical event did not mark the queue overflowed")
			}
			if err := clientConn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if err := clientConn.ReadJSON(&env); err == nil {
				t.Fatal("oversized critical event was dropped without reconnecting")
			}
		})
	}
}
