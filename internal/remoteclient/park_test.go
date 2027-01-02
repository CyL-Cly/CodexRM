package remoteclient

import (
	"context"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/server"
	"net/http/httptest"
)

func TestDirectRelaySurvivesAndParksRules(t *testing.T) {
	survives, parkAfter := directRelaySurvivesAndParks(true, false, true)
	if !survives || parkAfter != 10*time.Second {
		t.Fatalf("independent LAN should park relay after 10s, got survives=%v after=%s", survives, parkAfter)
	}
	// Persistent P2P direct survives relay loss independently, but relay itself is NOT parked on non-LAN paths.
	survives, parkAfter = directRelaySurvivesAndParks(false, true, false)
	if !survives || parkAfter != 0 {
		t.Fatalf("non-LAN persistent direct survives without parking relay, got survives=%v after=%s", survives, parkAfter)
	}
	// Non-independent non-persistent direct does not survive relay loss.
	survives, parkAfter = directRelaySurvivesAndParks(false, false, true)
	if survives || parkAfter != 0 {
		t.Fatalf("non-persistent non-independent link must not survive relay loss: survives=%v after=%s", survives, parkAfter)
	}
}

func TestRelayParkedClosesAndUnparkReconnects(t *testing.T) {
	s, err := server.New(server.Config{DataDir: t.TempDir(), RequireSecureClients: true})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(s.Handler())
	t.Cleanup(func() { s.Close(); h.Close() })

	_, code, _ := startMockAgent(t, h.URL, "", true, "Park-Test-PC")
	cs := startTestServer(t, Options{})

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	pd, _, err := cs.PairDevice(ctx, code, h.URL, "park-pc")
	if err != nil {
		t.Fatal(err)
	}
	dev, ok := cs.getSession(pd.ID)
	if !ok {
		t.Fatal("session missing after PairDevice")
	}
	waitUntil(t, 20*time.Second, "relay connected & secure", func() bool {
		c, sec, _ := dev.relay.status()
		return c && sec
	})

	// Park relay (simulates 10s LAN detach): closes WS and stops loop until unparked.
	dev.relay.setParked(true)
	waitUntil(t, 5*time.Second, "relay disconnected after parking", func() bool {
		c, _, _ := dev.relay.status()
		return !c && dev.relay.isParked()
	})
	// Remain parked for 1.5s without auto-reconnecting.
	time.Sleep(1500 * time.Millisecond)
	if c, _, _ := dev.relay.status(); c {
		t.Fatal("parked relay must stay disconnected while parked")
	}

	// Unpark -> reconnects cleanly to relay with fresh Noise session.
	dev.relay.setParked(false)
	waitUntil(t, 15*time.Second, "relay reconnected after unpark", func() bool {
		c, sec, _ := dev.relay.status()
		return c && sec
	})
	t.Log("Relay park (WS closed, loop halted) and unpark (fresh reconnect + Noise handshake) verified!")
}
