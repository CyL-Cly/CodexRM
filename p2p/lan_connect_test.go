package p2p

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/securechannel"
)

func TestLANDiscoveryAndBoundAuthentication(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	listener, err := listenLAN(netip.MustParseAddrPort("127.0.0.1:0"), func(ip netip.Addr) bool { return ip.IsLoopback() })
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	addr := listener.udp.LocalAddr().(*net.UDPAddr).AddrPort()
	key, err := securechannel.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	const client = "cli_00000000-0000-4000-8000-000000000001"
	go listener.Serve(ctx, func(id string) (securechannel.Key, bool) { return key, id == client }, func(_ string, link *Link) {
		if frame, err := link.Read(); err == nil {
			_ = link.Write(frame)
		}
		// Keep QUIC alive until the client reads the reply and closes it.
		_, _ = link.Read()
	})
	probe, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(addr))
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	packet := append(append([]byte(nil), lanProbe...), make([]byte, lanNonceSize)...)
	packet[len(packet)-1] = 77
	reply := make([]byte, len(packet)+1)
	for i := 0; i < 3; i++ {
		_ = probe.SetDeadline(time.Now().Add(200 * time.Millisecond))
		if _, err = probe.Write(packet); err != nil {
			t.Fatal(err)
		}
		var n int
		n, err = probe.Read(reply)
		if err == nil {
			if n != len(packet) || !bytes.Equal(reply[:len(lanReply)], lanReply) || !bytes.Equal(reply[len(lanReply):n], packet[len(lanProbe):]) {
				t.Fatalf("unexpected discovery response: %x", reply[:n])
			}
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	src := Source{Prefix: netip.MustParsePrefix("127.0.0.1/8"), LAN: true}
	wrong := key
	wrong[0] ^= 1
	if link, err := dialLANPeer(ctx, src, addr, client, wrong); err == nil {
		link.Close()
		t.Fatal("wrong key accepted")
	}
	if link, err := dialLANPeer(ctx, src, addr, "cli_00000000-0000-4000-8000-000000000002", key); err == nil {
		link.Close()
		t.Fatal("unlisted client accepted")
	}
	for range 2 {
		link, err := dialLANPeer(ctx, src, addr, client, key)
		if err != nil {
			t.Fatal(err)
		}
		if !link.IsLAN() {
			t.Fatal("not marked LAN")
		}
		if err := link.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		data, err := link.Read()
		if err != nil || string(data) != "hello" {
			t.Fatalf("link round-trip: %q %v", data, err)
		}
		link.Close()
	}
}
