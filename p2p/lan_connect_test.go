package p2p

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/quic-go/quic-go"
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

type bufferRecordingPacketConn struct {
	*net.UDPConn
	readSize, writeSize int
	readErr, writeErr   error
}

func (b *bufferRecordingPacketConn) SetReadBuffer(size int) error {
	b.readSize = size
	if b.readErr != nil {
		return b.readErr
	}
	return b.UDPConn.SetReadBuffer(size)
}

func (b *bufferRecordingPacketConn) SetWriteBuffer(size int) error {
	b.writeSize = size
	if b.writeErr != nil {
		return b.writeErr
	}
	return b.UDPConn.SetWriteBuffer(size)
}

func TestLANPacketConnDelegatesBuffersAndEnforcesACL(t *testing.T) {
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	mock := &bufferRecordingPacketConn{UDPConn: udp}
	onLink := func(ip netip.Addr) bool {
		a := ip.As4()
		return ip.Is4() && !(a[0] == 127 && a[3] == 2)
	}
	pc := lanPacketConn{PacketConn: mock, onLink: onLink}

	// Value type must satisfy quic-go's buffer interfaces and must NOT satisfy
	// the OOB or SyscallConn fast paths that would bypass ReadFrom's ACL.
	var _ interface{ SetReadBuffer(int) error } = pc
	var _ interface{ SetWriteBuffer(int) error } = pc
	if _, ok := any(pc).(quic.OOBCapablePacketConn); ok {
		t.Fatal("lanPacketConn must not implement OOBCapablePacketConn")
	}
	if _, ok := any(pc).(interface {
		SyscallConn() (syscall.RawConn, error)
	}); ok {
		t.Fatal("lanPacketConn must not expose SyscallConn")
	}

	if err := pc.SetReadBuffer(256 * 1024); err != nil || mock.readSize != 256*1024 {
		t.Fatalf("SetReadBuffer delegation = %d, %v", mock.readSize, err)
	}
	if err := pc.SetWriteBuffer(192 * 1024); err != nil || mock.writeSize != 192*1024 {
		t.Fatalf("SetWriteBuffer delegation = %d, %v", mock.writeSize, err)
	}
	sentinel := errors.New("buffer error")
	mock.readErr, mock.writeErr = sentinel, sentinel
	if err := pc.SetReadBuffer(1024); !errors.Is(err, sentinel) {
		t.Fatalf("SetReadBuffer error = %v, want %v", err, sentinel)
	}
	if err := pc.SetWriteBuffer(1024); !errors.Is(err, sentinel) {
		t.Fatalf("SetWriteBuffer error = %v, want %v", err, sentinel)
	}

	// Real UDP socket delegation returns nil and allows quic-go buffer sizing.
	real := lanPacketConn{PacketConn: udp, onLink: onLink}
	if err := real.SetReadBuffer(128 * 1024); err != nil {
		t.Fatalf("real SetReadBuffer failed: %v", err)
	}
	if err := real.SetWriteBuffer(128 * 1024); err != nil {
		t.Fatalf("real SetWriteBuffer failed: %v", err)
	}

	// ACL: off-link 127.0.0.2 must be skipped even when its datagram arrives first.
	denied, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2), Port: 0})
	if err != nil {
		t.Skipf("secondary loopback IP unavailable: %v", err)
	}
	defer denied.Close()
	allowed, _ := loopbackUDP(t)
	dst := net.UDPAddrFromAddrPort(udp.LocalAddr().(*net.UDPAddr).AddrPort())
	if _, err := denied.WriteTo([]byte("off-link"), dst); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if _, err := allowed.WriteTo([]byte("on-link"), dst); err != nil {
		t.Fatal(err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	n, from, err := pc.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "on-link" || from.(*net.UDPAddr).IP.String() != "127.0.0.1" {
		t.Fatalf("ReadFrom returned %q from %v (%v), want on-link datagram", buf[:n], from, err)
	}
	// The off-link packet must have been drained and discarded, not left queued.
	_ = udp.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, _, err := udp.ReadFrom(buf); err == nil {
		t.Fatal("off-link datagram remained queued on socket")
	}
}

func TestLANListenerNoQuicBufferWarning(t *testing.T) {
	if os.Getenv("CODEXRM_LAN_BUF_HELPER") == "1" {
		l, err := listenLAN(netip.MustParseAddrPort("127.0.0.1:0"), func(ip netip.Addr) bool { return ip.IsLoopback() })
		if err != nil {
			t.Fatal(err)
		}
		l.Close()
		return
	}
	// Write child output to a file rather than a pipe so restricted environments work too.
	out, err := os.CreateTemp(t.TempDir(), "lan-buf-*.log")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLANListenerNoQuicBufferWarning$", "-test.v")
	cmd.Env = append(os.Environ(), "CODEXRM_LAN_BUF_HELPER=1", "QUIC_GO_LOG_LEVEL=off")
	cmd.Stdout, cmd.Stderr = out, out
	runErr := cmd.Run()
	data, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if runErr != nil || !strings.Contains(text, "PASS") {
		t.Fatalf("helper failed (%v):\n%s", runErr, text)
	}
	for _, warn := range []string{"UDP-Buffer-Sizes", "receive buffer size", "send buffer size"} {
		if strings.Contains(text, warn) {
			t.Fatalf("quic-go still logged buffer warning %q:\n%s", warn, text)
		}
	}
}
