package p2p

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
)

func TestConnectWithUnpredictableMappings(t *testing.T) {
	for _, tc := range []struct {
		name, mapping string
		step          int
		lan, dual     bool
		want          error
	}{
		{"both unpredictable without LAN", protocol.P2PMappingVaries, 0, false, false, ErrDualUnpredictableNAT},
		{"negotiated dual punch without LAN", protocol.P2PMappingVaries, 0, false, true, context.Canceled},
		{"both unpredictable with LAN", protocol.P2PMappingVaries, 0, true, false, context.Canceled},
		{"one stable", protocol.P2PMappingStable, 0, false, false, context.Canceled},
		{"one linear", protocol.P2PMappingLinear, 4, false, false, context.Canceled},
		{"one unknown", "", 0, false, false, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket, _ := loopbackUDP(t)
			s := &Session{id: "test", sockets: []*net.UDPConn{socket}, mapping: protocol.P2PMappingVaries, dualNATPunch: tc.dual}
			offer := protocol.P2PSignal{ID: s.id, Pin: strings.Repeat("ab", 32), Mapping: tc.mapping, Step: tc.step,
				Candidates: []string{"127.0.0.1:9"}, Local: []string{"192.168.7.3:9"}}
			if tc.lan {
				s.lan = []netip.Prefix{netip.MustParsePrefix("192.168.7.2/24")}
			}
			// Cancellation lets us distinguish reaching the probe loop from stopping before it.
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := s.Connect(ctx, offer, nil, nil); !errors.Is(err, tc.want) {
				t.Fatalf("Connect returned %v, want %v", err, tc.want)
			}
			if s.State() != ConnFailed {
				t.Fatalf("state %s, want failed", s.State())
			}
		})
	}
}

func TestPrepareWithoutLocalUDPCandidates(t *testing.T) {
	start := protocol.P2P("start", "test-session-without-peer-candidates")
	start.LAN = true // LAN-only, and the client has no usable local prefix.
	start.Secret = strings.Repeat("ab", 32)
	if session, _, err := PrepareWithLocalPrefixes(t.Context(), false, *start, nil); err == nil {
		session.Close()
		t.Fatal("accepted a pin-only offer without negotiation")
	}
	start.ClientInitiated = true
	session, offer, err := PrepareWithLocalPrefixes(t.Context(), false, *start, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if session.State() != ConnOffering {
		t.Fatalf("pin-only client state %s, want offering", session.State())
	}
	if len(offer.Pin) != 64 || len(offer.Candidates) != 0 || len(offer.Local) != 0 {
		t.Fatalf("expected a pin-only offer, got %+v", offer)
	}
	if agent, _, err := PrepareWithLocalPrefixes(t.Context(), true, *start, nil); err == nil {
		agent.Close()
		t.Fatal("allowed the Agent to offer no candidates")
	}
}

func TestDirectRacesCandidatesAndUsesAlternateSocketForQUIC(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	const fileID = "12345678-1234-1234-1234-123456789abc"
	const fileContents = "QUIC stream payload"
	start := protocol.P2P("start", "test-session-without-peer-candidates")
	start.Secret, start.ClientInitiated = strings.Repeat("ab", 32), true
	agent, offerAgent, err := PrepareWithLocalPrefixes(ctx, true, *start, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	client, offerClient, err := PrepareWithLocalPrefixes(ctx, false, *start, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	alt, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2)})
	if err != nil {
		t.Skipf("alternate loopback unavailable: %v", err)
	}
	agent.sockets, agent.pathSockets = append(agent.sockets, alt), 2
	_, dead := loopbackUDP(t) // No reply; the second address must be tried anyway.
	offerAgent.Candidates = []string{dead.String(), alt.LocalAddr().String()}
	// The client initiates because its advertised mapping is unreachable.
	offerClient.Candidates = nil
	// Neither side needs speculative public probes. Even a stalled preflight
	// must not interfere with the exact and passive paths.
	for _, side := range []*Session{agent, client} {
		side.preflight = func(context.Context) bool {
			t.Error("unexpected preflight on exact or passive path")
			return true
		}
	}
	ready := make(chan struct{})
	clientReady := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		const passiveTimeout = 300 * time.Millisecond
		link, err := agent.ConnectWithPassiveTimeout(ctx, *offerClient, clientReady, func() error {
			// Simulate a delayed RM ready frame after the UDP path is confirmed.
			time.Sleep(passiveTimeout + 20*time.Millisecond)
			close(ready)
			return nil
		}, passiveTimeout)
		if err == nil {
			defer link.Close()
			if !link.UsesBoundSource() {
				err = errors.New("QUIC did not use the alternate bound socket")
			} else {
				err = link.Write([]byte("alternate path"))
			}
			if err == nil {
				err = sendDownloadTestFile(ctx, link, string(protocol.PhoneFileDownload)+fileID, fileContents)
			}
			if err == nil {
				_, err = link.Read()
			}
		}
		done <- err
	}()
	link, err := client.Connect(ctx, *offerAgent, ready, func() error { close(clientReady); return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer link.Close()
	message, err := link.Read()
	if err != nil || string(message) != "alternate path" {
		t.Fatalf("read = %q, %v", message, err)
	}
	var file strings.Builder
	if err := link.DownloadFile(ctx, protocol.PhoneFileDownload, fileID, int64(len(fileContents)), &file); err != nil || file.String() != fileContents {
		t.Fatalf("download = %q, %v", file.String(), err)
	}
	if err := link.Write([]byte("received")); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, side := range []*Session{agent, client} {
		if report := side.AttemptReport(); report.Stage != ConnConnected || report.Punch.Received <= report.Punch.Rejected || report.Punch.Sent == 0 {
			t.Fatalf("unexpected successful attempt report: %s", report)
		}
	}
	if !DirectReady(agent.State()) || !DirectReady(client.State()) {
		t.Fatalf("agent %s client %s, want connected", agent.State(), client.State())
	}
}

func sendDownloadTestFile(ctx context.Context, link *Link, header, payload string) error {
	stream, err := link.AcceptStream(ctx)
	if err != nil {
		return err
	}
	deadline, _ := ctx.Deadline()
	_ = stream.SetDeadline(deadline)
	got, err := io.ReadAll(io.LimitReader(stream, int64(len(header)+1)))
	if err != nil || string(got) != header {
		stream.CancelRead(1)
		stream.CancelWrite(1)
		return errors.New("unexpected direct download request")
	}
	if _, err := io.WriteString(stream, payload); err != nil {
		return err
	}
	return stream.Close()
}

func TestPrepareForceRelay(t *testing.T) {
	start := protocol.P2P("start", "test-session-without-peer-candidates")
	start.Secret = strings.Repeat("ab", 32)
	start.ForceRelay = true
	if _, _, err := PrepareWithSources(t.Context(), true, *start, nil); !errors.Is(err, ErrForceRelay) {
		t.Fatalf("got %v, want ErrForceRelay", err)
	}
}

func TestSwitchEgressRequiresLiveConnection(t *testing.T) {
	l := &Link{}
	if err := l.SwitchEgress("eth0"); !errors.Is(err, ErrSwitchUnavailable) {
		t.Fatalf("got %v", err)
	}
}

func TestDisableFullPunchOmitsPredictedTargets(t *testing.T) {
	a, _ := loopbackUDP(t)
	s := &Session{agent: true, sockets: []*net.UDPConn{a}, pathSockets: 1, disableFullPunch: true}
	linear := netip.MustParseAddrPort("192.0.2.2:40500")
	hints := map[netip.AddrPort]protocol.P2PMappingHint{linear: {Mapping: protocol.P2PMappingLinear, Step: 7}}
	plans := s.plans(s.rankedPaths(), []netip.AddrPort{linear}, hints, time.Now(), 0, dualNATProbeTargets)
	if len(plans) != 0 {
		t.Fatalf("expected no expansion plans, got %+v", plans)
	}
}

func TestAttemptReportSeparatesSilenceRejectionAndUnconfirmedPath(t *testing.T) {
	for _, tc := range []struct{ packet, want string }{
		{"none", "punch_no_udp"},
		{"invalid_mac", "punch_no_valid_udp"},
		{"valid_ping", "punch_unconfirmed"},
	} {
		t.Run(tc.packet, func(t *testing.T) {
			socket, addr := loopbackUDP(t)
			peer, _ := loopbackUDP(t)
			s := &Session{id: "test", agent: true, clientInitiated: true, sockets: []*net.UDPConn{socket}}
			if tc.packet != "none" {
				b := s.packet(1, punchPing)
				if tc.packet == "invalid_mac" {
					b[len(b)-1] ^= 1
				}
				if _, err := peer.WriteToUDPAddrPort(b, addr); err != nil {
					t.Fatal(err)
				}
			}
			offer := protocol.P2PSignal{ID: s.id, Pin: strings.Repeat("ab", 32)}
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()
			if _, err := s.Connect(ctx, offer, nil, nil); !errors.Is(err, ErrUDPPunch) {
				t.Fatalf("Connect = %v", err)
			}
			report := s.AttemptReport()
			if report.FailureCode() != tc.want || s.State() != ConnFailed {
				t.Fatalf("report = %s (%s), state %s", report, report.FailureCode(), s.State())
			}
			if tc.packet == "valid_ping" && report.Punch.Sent != 1 {
				t.Fatalf("did not count the selection response: %s", report)
			}
			if strings.Contains(report.String(), addr.String()) {
				t.Fatal("report exposed an address")
			}
		})
	}
}

func TestAttemptReportSeparatesTransportStages(t *testing.T) {
	for stage, want := range map[ConnState]string{
		ConnPeerReady: "peer_ready", ConnTransport: "quic_handshake", ConnControl: "control_stream",
	} {
		s := &Session{}
		s.setState(stage)
		_ = s.fail(context.DeadlineExceeded)
		s.MarkRelay()
		if got := s.AttemptReport().FailureCode(); got != want {
			t.Fatalf("stage %s reported %s, want %s", stage, got, want)
		}
	}
}

func TestAttemptReportCountsSurvivePunchTimeoutAndRejection(t *testing.T) {
	socket, socketAddr := loopbackUDP(t)
	peer, peerAddr := loopbackUDP(t)
	s := &Session{id: "timeout-counts", key: []byte("0123456789abcdef0123456789abcdef"), sockets: []*net.UDPConn{socket}}
	offer := protocol.P2PSignal{ID: s.id, Pin: strings.Repeat("ab", 32), Candidates: []string{peerAddr.String()}}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		bad := s.packet(2, punchPing)
		bad[len(bad)-1] ^= 0xff
		for {
			select {
			case <-stop:
				return
			case <-time.After(15 * time.Millisecond):
				_, _ = peer.WriteToUDPAddrPort(bad, socketAddr)
			}
		}
	}()
	_, err := s.Connect(ctx, offer, nil, nil)
	if !errors.Is(err, ErrUDPPunch) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Connect = %v, want wrapped ErrUDPPunch and deadline exceeded", err)
	}
	report := s.AttemptReport()
	if report.Punch.Sent == 0 || report.Punch.Received == 0 || report.Punch.Rejected != report.Punch.Received {
		t.Fatalf("punch counts not populated on timeout: %s", report)
	}
	if report.FailureCode() != "punch_no_valid_udp" || report.Stage != ConnPunching || s.State() != ConnFailed {
		t.Fatalf("unexpected stage/failure code: %s code=%s state=%s", report, report.FailureCode(), s.State())
	}
	if report.Cause != "context deadline exceeded" || report.Sockets != 1 || report.Targets != 1 || report.IPv4 != 1 || report.OfferedCands != 1 {
		t.Fatalf("missing failure context: %s", report)
	}
	text := report.String()
	for _, leak := range []string{peerAddr.Addr().String(), socketAddr.Addr().String(), strconv.Itoa(int(peerAddr.Port())), strconv.Itoa(int(socketAddr.Port()))} {
		if strings.Contains(text, leak) {
			t.Fatalf("report leaked address or port %q: %s", leak, text)
		}
	}
}

func TestAttemptReportPassiveCauseDistinguishesCancelAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cancelled bool
		wantCause string
	}{
		{"peer cancelled", true, "context canceled"},
		{"deadline exceeded", false, "context deadline exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket, _ := loopbackUDP(t)
			s := &Session{id: "passive", key: make([]byte, 32), agent: true, clientInitiated: true, sockets: []*net.UDPConn{socket}}
			offer := protocol.P2PSignal{ID: s.id, Pin: strings.Repeat("ab", 32)}
			var ctx context.Context
			var cancel context.CancelFunc
			if tc.cancelled {
				ctx, cancel = context.WithCancel(t.Context())
				time.AfterFunc(40*time.Millisecond, cancel)
			} else {
				ctx, cancel = context.WithTimeout(t.Context(), 40*time.Millisecond)
			}
			defer cancel()
			if _, err := s.Connect(ctx, offer, nil, nil); err == nil {
				t.Fatal("expected punch failure")
			}
			report := s.AttemptReport()
			if report.Cause != tc.wantCause || !report.Passive || report.Targets != 0 || report.Punch.Sent != 0 {
				t.Fatalf("report = %s, want cause %q passive pin-only", report, tc.wantCause)
			}
		})
	}
}

func TestAttemptReportRecordsWriteFailures(t *testing.T) {
	closedConn, _ := loopbackUDP(t)
	_ = closedConn.Close()
	_, peerAddr := loopbackUDP(t)
	s := &Session{id: "closed-write", key: make([]byte, 32), sockets: []*net.UDPConn{closedConn}}
	offer := protocol.P2PSignal{ID: s.id, Pin: strings.Repeat("ab", 32), Candidates: []string{peerAddr.String()}}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if _, err := s.Connect(ctx, offer, nil, nil); err == nil {
		t.Fatal("expected punch failure on closed socket")
	}
	report := s.AttemptReport()
	if report.Punch.Sent != 0 || report.WriteErrors == 0 || report.WriteCause == "" {
		t.Fatalf("write errors not reported: %s", report)
	}
	if report.Cause != "context deadline exceeded" || s.State() != ConnFailed {
		t.Fatalf("unexpected cause/state: %s state=%s", report, s.State())
	}
	if strings.Contains(report.String(), peerAddr.String()) {
		t.Fatalf("report exposed target address: %s", report)
	}
}

func TestAttemptReportRecordsOfferedVsUsableTargets(t *testing.T) {
	socket, _ := loopbackUDP(t)
	s := &Session{id: "filtered", key: make([]byte, 32), agent: true, sockets: []*net.UDPConn{socket},
		lan: []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")}}
	offer := protocol.P2PSignal{ID: s.id, Pin: strings.Repeat("ab", 32),
		Candidates: []string{"[2001:db8::1]:12345"}, Local: []string{"10.99.0.5:12345"}}
	if _, err := s.Connect(t.Context(), offer, nil, nil); !errors.Is(err, ErrNoPeerCandidate) {
		t.Fatalf("Connect = %v, want ErrNoPeerCandidate", err)
	}
	report := s.AttemptReport()
	if report.OfferedCands != 1 || report.OfferedLocal != 1 || report.Targets != 0 || report.Local != 0 || report.Cause != "no_peer_candidate" {
		t.Fatalf("unexpected report: %s", report)
	}
}
