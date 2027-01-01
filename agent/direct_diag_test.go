package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/p2p"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/google/uuid"
)

type directDiagLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *directDiagLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *directDiagLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureDirectDiagLogs(t *testing.T) *directDiagLogBuffer {
	t.Helper()
	buf := &directDiagLogBuffer{}
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(buf)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return buf
}

func newDirectDiagAgent(t *testing.T) *Agent {
	t.Helper()
	a, err := New(Config{DataDir: t.TempDir(), Cwd: t.TempDir(), ServerURL: "http://127.0.0.1:1", Mock: true})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func newDirectDiagSession(a *Agent, client string, start *protocol.P2PSignal) *directSession {
	ctx, cancel := context.WithCancel(context.Background())
	d := &directSession{
		id:       start.ID,
		client:   client,
		ctx:      ctx,
		cancel:   cancel,
		offer:    make(chan protocol.P2PSignal, 1),
		ready:    make(chan struct{}, 1),
		activate: make(chan struct{}, 1),
		out:      make(chan []byte, 8),
		created:  time.Now(),
	}
	a.eventMu.Lock()
	if a.direct == nil {
		a.direct = make(map[string]*directSession)
	}
	a.direct[client] = d
	a.eventMu.Unlock()
	return d
}

func validDirectDiagStart() (protocol.P2PSignal, string) {
	start := protocol.P2P(protocol.P2PKindStart, uuid.NewString())
	start.Secret = strings.Repeat("ab", 32)
	return *start, "diag_" + uuid.NewString()[:8]
}

func readDirectDiagSignal(t *testing.T, ch <-chan protocol.Envelope, kind string, timeout time.Duration) *protocol.P2PSignal {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case env, ok := <-ch:
			if !ok {
				t.Fatalf("envelope channel closed while waiting for %s", kind)
			}
			if env.P2P != nil && env.P2P.Kind == kind {
				return env.P2P
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for P2P signal %q", kind)
		}
	}
}

func waitDirectDone(t *testing.T, done <-chan struct{}, timeout time.Duration) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatal("timed out waiting for runDirectAttempt to return")
	}
}

func TestDirectFailureReasonClassification(t *testing.T) {
	punchReport := p2p.AttemptReport{Stage: p2p.ConnPunching, Cause: "context canceled"}
	cases := []struct {
		name   string
		stage  directFailureStage
		err    error
		report p2p.AttemptReport
		cancel bool
		want   string
	}{
		{"punch canceled", directFailureConnect, context.Canceled, punchReport, false, "punch_canceled"},
		{"wrapped punch canceled", directFailureConnect, fmt.Errorf("punch: %w", context.Canceled), punchReport, false, "punch_canceled"},
		{"canceled flag in punching", directFailureConnect, errors.New("socket closed"), punchReport, true, "punch_canceled"},
		{"canceled zero report in connect", directFailureConnect, context.Canceled, p2p.AttemptReport{}, false, "punch_canceled"},
		{"canceled before punching stage", directFailureConnect, context.Canceled, p2p.AttemptReport{Stage: p2p.ConnExchanging}, false, "negotiate_canceled"},
		{"offer wait canceled", directFailureOfferWait, context.Canceled, p2p.AttemptReport{}, false, "negotiate_canceled"},
		{"prepare canceled", directFailurePrepare, context.Canceled, p2p.AttemptReport{}, true, "negotiate_canceled"},
		{"prepare failure", directFailurePrepare, errors.New("no UDP candidates"), p2p.AttemptReport{}, false, "prepare_failed"},
		{"offer timeout", directFailureOfferWait, context.DeadlineExceeded, p2p.AttemptReport{Stage: p2p.ConnOffering}, false, "offer_timeout"},
		{"punch no udp deadline", directFailureConnect, context.DeadlineExceeded, p2p.AttemptReport{Stage: p2p.ConnPunching, OfferedCands: 1, Targets: 1, Punch: p2p.PunchCounts{Sent: 1}}, false, "punch_no_udp"},
		{"local candidate only", directFailureConnect, context.DeadlineExceeded, p2p.AttemptReport{Stage: p2p.ConnPunching, OfferedLocal: 1, Local: 1}, false, "punch_no_udp"},
		{"passive timeout", directFailureConnect, context.DeadlineExceeded, p2p.AttemptReport{Stage: p2p.ConnPunching, Passive: true, Cause: "context deadline exceeded"}, false, "passive_timeout"},
		{"passive short budget timeout", directFailureConnect, context.DeadlineExceeded, p2p.AttemptReport{Stage: p2p.ConnPunching, Passive: true}, false, "passive_timeout"},
		{"passive after punch", directFailureConnect, context.DeadlineExceeded, p2p.AttemptReport{Stage: p2p.ConnTransport, Passive: true}, false, "quic_handshake"},
		{"dual nat", directFailureConnect, p2p.ErrDualUnpredictableNAT, p2p.AttemptReport{Stage: p2p.ConnPunching}, false, protocol.P2PReasonDualUnpredictableNAT},
		{"no peer candidate", directFailureConnect, p2p.ErrNoPeerCandidate, p2p.AttemptReport{Stage: p2p.ConnExchanging}, false, "no_peer_candidate"},
		{"activation timeout", directFailureActivate, context.DeadlineExceeded, p2p.AttemptReport{Stage: p2p.ConnConnected}, false, "activation_timeout"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := directFailureReason(tc.stage, tc.err, tc.report, tc.cancel); got != tc.want {
				t.Fatalf("directFailureReason() = %q, want %q", got, tc.want)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	attempt, acancel := context.WithCancel(ctx)
	cancel()
	acancel()
	if !directAttemptCanceled(attempt, ctx, nil) {
		t.Fatal("directAttemptCanceled missed canceled session context")
	}
	dctx, dcancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer dcancel()
	time.Sleep(5 * time.Millisecond)
	if directAttemptCanceled(dctx, context.Background(), nil) {
		t.Fatal("deadline exceeded must not be treated as context canceled")
	}
}

func TestDirectZeroCandidateFailureLog(t *testing.T) {
	for _, tc := range []struct {
		passive bool
		err     error
		want    string
	}{
		{false, context.DeadlineExceeded, "no_peer_candidate"},
		{true, context.DeadlineExceeded, "passive_timeout"},
		{true, context.Canceled, "punch_canceled"},
	} {
		report := p2p.AttemptReport{Stage: p2p.ConnPunching, Passive: tc.passive, Cause: "punch_no_udp"}
		reason := directFailureReason(directFailureConnect, tc.err, report, false)
		line := formatDirectFailureLog(reason, report, 9440, false, "")
		if !strings.HasPrefix(line, "reason="+tc.want+" detail=") || strings.Contains(line, "punch_no_udp") ||
			!strings.Contains(line, "offered_cands=0 offered_local=0") || !strings.Contains(line, "punch_tx=0") {
			t.Errorf("expected %s with zero candidates: %s", tc.want, line)
		}
	}
}

func TestDirectStopReasonSanitization(t *testing.T) {
	cases := map[string]string{
		"":                              "",
		"agent_candidate_unverified":    "agent_candidate_unverified",
		"client_candidate_unverified":   "client_candidate_unverified",
		"invalid_offer":                 "invalid_offer",
		"reason_42":                     "reason_42",
		"bad reason":                    "",
		"bad\nreason=forged":            "",
		"ip=203.0.113.1":                "",
		"reason:1234":                   "",
		"原因":                            "",
		strings.Repeat("a", 41):         strings.Repeat("a", 40),
		"ok_" + strings.Repeat("b", 90): "ok_" + strings.Repeat("b", 37),
	}
	for raw, want := range cases {
		if got := sanitizeDirectReason(raw); got != want {
			t.Fatalf("sanitizeDirectReason(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestDirectSafeCauseDoesNotLeakAddressPortOrSecret(t *testing.T) {
	inputs := []string{
		`listen udp4 0.0.0.0:54321: bind: address already in use`,
		`dial udp 203.0.113.99:3478: network unreachable`,
		`[2001:db8::dead:beef]:51820 handshake failed`,
		`pin=0123456789abcdef0123456789abcdef ticket=tok123456 secret=abcdef0123456789`,
	}
	leaks := []string{"0.0.0.0", "54321", "203.0.113.99", "3478", "2001:db8", "51820", "0123456789abcdef", "tok123456"}
	for _, raw := range inputs {
		got := safeDirectCause(errors.New(raw))
		for _, leak := range leaks {
			if strings.Contains(got, leak) {
				t.Fatalf("safeDirectCause(%q) = %q leaked %q", raw, got, leak)
			}
		}
	}
	if got := safeDirectCause(context.Canceled); got != "context canceled" {
		t.Fatalf("context canceled cause = %q", got)
	}
	if got := safeDirectCause(fmt.Errorf("wrap: %w", context.DeadlineExceeded)); got != "context deadline exceeded" {
		t.Fatalf("deadline cause = %q", got)
	}
}

func TestDirectFailureLogFormatIncludesReportDetailOnce(t *testing.T) {
	report := p2p.AttemptReport{
		Stage:           p2p.ConnPunching,
		Punch:           p2p.PunchCounts{Sent: 12, Received: 3, Rejected: 3},
		Cause:           "context deadline exceeded",
		WriteCause:      "connection refused",
		Sockets:         2,
		Targets:         4,
		Local:           1,
		IPv4:            4,
		OfferedCands:    5,
		OfferedLocal:    2,
		WriteErrors:     2,
		DualNAT:         true,
		OutboundBlocked: true,
		Passive:         false,
	}
	line := formatDirectFailureLog("punch_no_udp", report, 1234, true, "agent_candidate_unverified")
	for _, want := range []string{
		"reason=punch_no_udp ",
		"detail=" + report.Detail(),
		"stage=punching punch_tx=12 punch_rx=3 punch_rejected=3",
		"elapsed_ms=1234",
		"stop_received=true",
		"stop_reason=agent_candidate_unverified",
		`sockets=2`, `targets=4`, `passive=false`, `outbound_blocked=true`, `write_errs=2`, `cause="context deadline exceeded"`,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("failure log missing %q:\n%s", want, line)
		}
	}
	if strings.Contains(line, "detail=punch_no_udp") || !strings.HasPrefix(line, "reason=punch_no_udp ") || strings.Count(line, "reason=") != 2 || strings.Count(line, "cause=") != 2 {
		t.Fatalf("failure log duplicated reason or detail fields:\n%s", line)
	}

	dirty := formatDirectFailureLog("bad\nreason=1", report, -5, true, "bad stop\nreason=x")
	if strings.Contains(dirty, "\n") || strings.Contains(dirty, "stop_reason=bad") || !strings.Contains(dirty, "elapsed_ms=0") || !strings.Contains(dirty, "reason=negotiate_failed ") {
		t.Fatalf("formatDirectFailureLog failed to sanitize inputs: %q", dirty)
	}
}

func TestDirectStopReasonRecordedRaceSafe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &directSession{id: uuid.NewString(), client: "cli_test", ctx: ctx, cancel: cancel}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(2)
		go func(g int) {
			defer wg.Done()
			reasons := []string{"agent_candidate_unverified", "invalid_offer", "", "bad reason\nleak", strings.Repeat("c", 60)}
			for i := 0; i < 50; i++ {
				d.noteStop(reasons[(g+i)%len(reasons)])
			}
		}(g)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				reason, ok := d.peerStop()
				if ok && reason != "" {
					if sanitizeDirectReason(reason) != reason || len(reason) > 40 {
						t.Errorf("peerStop returned unsanitized reason %q", reason)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	if reason, ok := d.peerStop(); !ok || sanitizeDirectReason(reason) != reason {
		t.Fatalf("final recorded stop reason = %q ok=%t", reason, ok)
	}

	// First stop reason wins and a later bare stop must not erase it.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	d2 := &directSession{id: uuid.NewString(), client: "cli_test2", ctx: ctx2, cancel: cancel2}
	d2.noteStop("invalid_offer")
	d2.noteStop("expired")
	d2.noteStop("")
	if got, _ := d2.peerStop(); got != "invalid_offer" {
		t.Fatalf("first stop reason was overwritten: %q", got)
	}

	// Exercise the real ingress path under eventMu.
	a := newDirectDiagAgent(t)
	start, client := validDirectDiagStart()
	d3 := newDirectDiagSession(a, client, &start)
	sig := protocol.P2P(protocol.P2PKindStop, d3.id)
	sig.Reason = "agent_candidate_unverified"
	a.directSignalWithKey(context.Background(), context.Background(), nil, nil, make(chan struct{}, 1),
		protocol.Envelope{Type: protocol.TypeP2P, ClientID: client, P2P: sig}, nil)
	if got, ok := d3.peerStop(); !ok || got != "agent_candidate_unverified" {
		t.Fatalf("directSignalWithKey stop reason = %q ok=%t", got, ok)
	}
	if d3.ctx.Err() == nil {
		t.Fatal("incoming stop did not cancel non-persistent session context")
	}

	// Ignored stop on an active persistent link must not poison stop diagnostics.
	ctx4, cancel4 := context.WithCancel(context.Background())
	defer cancel4()
	d4 := &directSession{id: uuid.NewString(), client: client, ctx: ctx4, cancel: cancel4, persistent: true, active: true}
	a.eventMu.Lock()
	a.direct[client] = d4
	a.eventMu.Unlock()
	a.directSignalWithKey(context.Background(), context.Background(), nil, nil, make(chan struct{}, 1),
		protocol.Envelope{Type: protocol.TypeP2P, ClientID: client, P2P: protocol.P2P(protocol.P2PKindStop, d4.id)}, nil)
	if _, ok := d4.peerStop(); ok || d4.ctx.Err() != nil {
		t.Fatal("ignored persistent stop should not be recorded as aborting session")
	}
}

func TestDirectPrepareFailureLogsSafeCauseAndSendsStopReason(t *testing.T) {
	a := newDirectDiagAgent(t)
	conn, received := testWebSocketPair(t)
	start, client := validDirectDiagStart()
	start.Secret = "not-hex-secret"
	d := newDirectDiagSession(a, client, &start)
	buf := captureDirectDiagLogs(t)

	a.runDirectAttempt(context.Background(), nil, conn, make(chan struct{}, 1), d, start, time.Second, time.Second)

	stop := readDirectDiagSignal(t, received, protocol.P2PKindStop, time.Second)
	if stop.ID != d.id || stop.Reason != "prepare_failed" {
		t.Fatalf("outgoing stop = %+v, want id=%s reason=prepare_failed", stop, d.id)
	}
	out := buf.String()
	if !strings.Contains(out, "p2p negotiate failed: reason=prepare_failed ") ||
		!strings.Contains(out, "detail=") || !strings.Contains(out, "stage=preparing") ||
		!strings.Contains(out, "elapsed_ms=") || !strings.Contains(out, `cause="invalid direct session"`) {
		t.Fatalf("unexpected prepare failure log:\n%s", out)
	}
	if strings.Contains(out, start.Secret) {
		t.Fatal("prepare failure log leaked session secret")
	}
}

func TestDirectOfferTimeoutLogsAndSendsStopReasonWithoutCandidateLeak(t *testing.T) {
	a := newDirectDiagAgent(t)
	conn, received := testWebSocketPair(t)
	start, client := validDirectDiagStart()
	d := newDirectDiagSession(a, client, &start)
	buf := captureDirectDiagLogs(t)

	a.runDirectAttempt(context.Background(), nil, conn, make(chan struct{}, 1), d, start, 300*time.Millisecond, time.Second)

	offer := readDirectDiagSignal(t, received, protocol.P2PKindOffer, time.Second)
	stop := readDirectDiagSignal(t, received, protocol.P2PKindStop, time.Second)
	if offer.ID != d.id || stop.ID != d.id || stop.Reason != "offer_timeout" {
		t.Fatalf("offer/stop mismatch: offer=%+v stop=%+v", offer, stop)
	}
	out := buf.String()
	if !strings.Contains(out, "p2p negotiate failed: reason=offer_timeout ") ||
		!strings.Contains(out, "stage=offering") ||
		!strings.Contains(out, `cause="context deadline exceeded"`) ||
		!strings.Contains(out, "elapsed_ms=") {
		t.Fatalf("unexpected offer timeout log:\n%s", out)
	}
	for _, c := range offer.Candidates {
		if strings.Contains(out, c) {
			t.Fatalf("failure log leaked candidate address %q", c)
		}
	}
}

func TestDirectPunchCanceledNotPunchNoUDPAndStopReasonOnWire(t *testing.T) {
	peerSocket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer peerSocket.Close()

	a := newDirectDiagAgent(t)
	conn, received := testWebSocketPair(t)
	start, client := validDirectDiagStart()
	d := newDirectDiagSession(a, client, &start)
	buf := captureDirectDiagLogs(t)

	remote := protocol.P2P(protocol.P2PKindOffer, d.id)
	remote.Pin = strings.Repeat("cd", 32)
	remote.Candidates = []string{peerSocket.LocalAddr().String()}
	remote.Mapping = protocol.P2PMappingStable
	a.directSignalWithKey(context.Background(), context.Background(), nil, nil, make(chan struct{}, 1),
		protocol.Envelope{Type: protocol.TypeP2P, ClientID: client, P2P: remote}, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.runDirectAttempt(context.Background(), nil, conn, make(chan struct{}, 1), d, start, 5*time.Second, time.Second)
	}()
	t.Cleanup(func() {
		d.cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})

	// Wait until Agent's punch actually writes UDP to our local peer socket.
	_ = peerSocket.SetReadDeadline(time.Now().Add(3 * time.Second))
	var one [64]byte
	if _, _, err := peerSocket.ReadFromUDP(one[:]); err != nil {
		t.Fatalf("did not observe Agent punch datagram: %v", err)
	}
	_ = peerSocket.SetReadDeadline(time.Time{})

	stopSig := protocol.P2P(protocol.P2PKindStop, d.id)
	stopSig.Reason = "agent_candidate_unverified"
	a.directSignalWithKey(context.Background(), context.Background(), nil, nil, make(chan struct{}, 1),
		protocol.Envelope{Type: protocol.TypeP2P, ClientID: client, P2P: stopSig}, nil)
	waitDirectDone(t, done, 2*time.Second)

	stop := readDirectDiagSignal(t, received, protocol.P2PKindStop, time.Second)
	if stop.Reason != "punch_canceled" {
		t.Fatalf("outgoing stop reason = %q, want punch_canceled", stop.Reason)
	}
	out := buf.String()
	for _, want := range []string{
		"p2p negotiate failed: reason=punch_canceled ",
		`cause="context canceled"`,
		"stage=punching",
		"stop_received=true",
		"stop_reason=agent_candidate_unverified",
		"elapsed_ms=",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("punch canceled log missing %q:\n%s", want, out)
		}
	}
	peerPort := strconv.Itoa(peerSocket.LocalAddr().(*net.UDPAddr).Port)
	for _, leak := range []string{"reason=punch_no_udp", "127.0.0.1", ":" + peerPort, remote.Pin} {
		if strings.Contains(out, leak) {
			t.Fatalf("failure log leaked %q:\n%s", leak, out)
		}
	}
}

func TestDirectIncomingUnsafeStopReasonNotLeakedOrPlacedOnWire(t *testing.T) {
	a := newDirectDiagAgent(t)
	conn, received := testWebSocketPair(t)
	start, client := validDirectDiagStart()
	d := newDirectDiagSession(a, client, &start)
	buf := captureDirectDiagLogs(t)

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.runDirectAttempt(context.Background(), nil, conn, make(chan struct{}, 1), d, start, 5*time.Second, time.Second)
	}()
	t.Cleanup(func() {
		d.cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})

	readDirectDiagSignal(t, received, protocol.P2PKindOffer, 2*time.Second)

	stopSig := protocol.P2P(protocol.P2PKindStop, d.id)
	stopSig.Reason = "bad reason\np2p end id=forged reason=active ip=203.0.113.7:9999 pin=0123456789abcdef"
	a.directSignalWithKey(context.Background(), context.Background(), nil, nil, make(chan struct{}, 1),
		protocol.Envelope{Type: protocol.TypeP2P, ClientID: client, P2P: stopSig}, nil)
	waitDirectDone(t, done, 2*time.Second)

	stop := readDirectDiagSignal(t, received, protocol.P2PKindStop, time.Second)
	if sanitizeDirectReason(stop.Reason) != stop.Reason || stop.Reason == "" {
		t.Fatalf("outgoing stop reason not a safe non-empty failure code: %q", stop.Reason)
	}
	out := buf.String()
	if strings.Count(out, "p2p negotiate failed:") != 1 ||
		!strings.Contains(out, "reason=negotiate_canceled ") ||
		!strings.Contains(out, "stop_received=true stop_reason=") {
		t.Fatalf("unexpected canceled offer-wait log:\n%s", out)
	}
	for _, leak := range []string{"203.0.113.7", ":9999", "0123456789abcdef", "id=forged", "pin="} {
		if strings.Contains(out, leak) {
			t.Fatalf("unsafe incoming stop reason leaked %q:\n%s", leak, out)
		}
	}
}

func TestDirectPassivePinOnlyTimeoutReportsPassiveTimeout(t *testing.T) {
	a := newDirectDiagAgent(t)
	conn, received := testWebSocketPair(t)
	start, client := validDirectDiagStart()
	start.ClientInitiated = true
	d := newDirectDiagSession(a, client, &start)
	buf := captureDirectDiagLogs(t)

	remote := protocol.P2P(protocol.P2PKindOffer, d.id)
	remote.Pin = strings.Repeat("ef", 32) // pin-only offer with zero candidates
	a.directSignalWithKey(context.Background(), context.Background(), nil, nil, make(chan struct{}, 1),
		protocol.Envelope{Type: protocol.TypeP2P, ClientID: client, P2P: remote}, nil)

	a.runDirectAttempt(context.Background(), nil, conn, make(chan struct{}, 1), d, start, 3*time.Second, 80*time.Millisecond)

	readDirectDiagSignal(t, received, protocol.P2PKindOffer, time.Second)
	stop := readDirectDiagSignal(t, received, protocol.P2PKindStop, time.Second)
	if stop.Reason != "passive_timeout" {
		t.Fatalf("passive pin-only outgoing stop reason = %q, want passive_timeout", stop.Reason)
	}
	out := buf.String()
	for _, want := range []string{
		"p2p negotiate failed: reason=passive_timeout ",
		"passive=true", "targets=0", "punch_tx=0", `cause="context deadline exceeded"`, "elapsed_ms=",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("passive timeout log missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "punch_no_udp") {
		t.Fatalf("passive pin-only timeout mislabeled punch_no_udp:\n%s", out)
	}
}

func TestDirectPinVerifyFailureSendsSafeStopReason(t *testing.T) {
	key, err := securechannel.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	a := newDirectDiagAgent(t)
	conn, received := testWebSocketPair(t)
	start, client := validDirectDiagStart()
	d := newDirectDiagSession(a, client, &start)
	d.secureKey = &key
	buf := captureDirectDiagLogs(t)

	done := make(chan struct{})
	go func() {
		defer close(done)
		a.runDirectAttempt(context.Background(), nil, conn, make(chan struct{}, 1), d, start, 5*time.Second, time.Second)
	}()
	t.Cleanup(func() {
		d.cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})

	readDirectDiagSignal(t, received, protocol.P2PKindOffer, 2*time.Second)

	remote := protocol.P2P(protocol.P2PKindOffer, d.id)
	remote.Pin = strings.Repeat("cd", 32)
	remote.PinMAC = "invalid-pin-mac"
	remote.Candidates = []string{"192.0.2.10:40000"}
	a.directSignalWithKey(context.Background(), context.Background(), nil, nil, make(chan struct{}, 1),
		protocol.Envelope{Type: protocol.TypeP2P, ClientID: client, P2P: remote}, nil)
	waitDirectDone(t, done, 2*time.Second)

	stop := readDirectDiagSignal(t, received, protocol.P2PKindStop, time.Second)
	if stop.Reason != "pin_verify_failed" {
		t.Fatalf("pin verify failure stop reason = %q, want pin_verify_failed", stop.Reason)
	}
	out := buf.String()
	if !strings.Contains(out, "reason=pin_verify_failed") || strings.Contains(out, "192.0.2.10") || strings.Contains(out, "invalid-pin-mac") {
		t.Fatalf("pin verify failure log wrong or leaking:\n%s", out)
	}
}

func TestDirectForceRelayKeepsWireCompatibleEmptyStopReason(t *testing.T) {
	a := newDirectDiagAgent(t)
	conn, received := testWebSocketPair(t)
	start, client := validDirectDiagStart()
	start.ForceRelay = true
	d := newDirectDiagSession(a, client, &start)
	buf := captureDirectDiagLogs(t)

	a.runDirectAttempt(context.Background(), nil, conn, make(chan struct{}, 1), d, start, time.Second, time.Second)

	stop := readDirectDiagSignal(t, received, protocol.P2PKindStop, time.Second)
	if stop.ID != d.id || stop.Reason != "" {
		t.Fatalf("force relay stop = %+v, want empty reason", stop)
	}
	if out := buf.String(); !strings.Contains(out, "staying on RM relay (forceRelay)") || strings.Contains(out, "p2p negotiate failed:") {
		t.Fatalf("unexpected force relay log:\n%s", out)
	}
}
