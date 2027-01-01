package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
)

type diagLogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *diagLogCapture) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *diagLogCapture) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureDiagLogs(t *testing.T) *diagLogCapture {
	t.Helper()
	buf := &diagLogCapture{}
	origOut, origFlags := log.Writer(), log.Flags()
	log.SetOutput(buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(origOut)
		log.SetFlags(origFlags)
	})
	return buf
}

func diagPairFixture(t *testing.T) (*Server, *peer, *peer) {
	t.Helper()
	agentIP := netip.MustParseAddr("203.0.113.11")
	clientIP := netip.MustParseAddr("203.0.113.22")
	agent := &peer{
		id: "agent-peer-id", role: protocol.RoleAgent, agentID: "agent-diag", token: "agent-secret-token-999",
		directIP: agentIP, directCapable: true, dualNATPunchCapable: true, clientInitiatedCapable: true,
		ipv6Capable: true, lanCapable: true,
		send: make(chan []byte, 256), closed: make(chan struct{}),
	}
	client := &peer{
		id: "client-peer-id", role: protocol.RoleClient, agentID: agent.agentID, clientID: "client-diag", token: "client-secret-token-888",
		directIP: clientIP,
		send:     make(chan []byte, 256), closed: make(chan struct{}),
	}
	s := &Server{
		cfg:     Config{P2PLAN: true, P2PLocalTest: false},
		stun:    []string{"192.0.2.1:3478"},
		agents:  map[string]*peer{agent.agentID: agent},
		clients: map[string]*peer{client.clientID: client},
		byAgent: map[string]map[string]*peer{agent.agentID: {client.clientID: client}},
	}
	return s, agent, client
}

func diagSend(s *Server, from *peer, clientID string, sig *protocol.P2PSignal) {
	env := protocol.Envelope{Type: protocol.TypeP2P, P2P: sig}
	if from.role == protocol.RoleAgent {
		env.ClientID = clientID
	}
	s.handleDirect(from, env)
}

func diagDrain(p *peer) []*protocol.P2PSignal {
	var out []*protocol.P2PSignal
	for {
		select {
		case frame := <-p.send:
			var env protocol.Envelope
			if err := json.Unmarshal(frame, &env); err == nil && env.P2P != nil {
				out = append(out, env.P2P)
			}
		default:
			return out
		}
	}
}

func diagFindSignal(t *testing.T, sigs []*protocol.P2PSignal, kind string) *protocol.P2PSignal {
	t.Helper()
	for _, sig := range sigs {
		if sig.Kind == kind {
			return sig
		}
	}
	t.Fatalf("signal kind %s not found in %+v", kind, sigs)
	return nil
}

func diagValidOffer(from *peer, id, mapping string, cands ...string) *protocol.P2PSignal {
	sig := protocol.P2P(protocol.P2PKindOffer, id)
	sig.Pin = strings.Repeat("ab", 32)
	if from.secure {
		sig.PinMAC = strings.Repeat("c", 44)
	}
	sig.Mapping = mapping
	if len(cands) == 0 {
		sig.Candidates = []string{netip.AddrPortFrom(from.directIP, 40000).String()}
	} else {
		sig.Candidates = cands
	}
	return sig
}

func diagBeginPair(t *testing.T, s *Server, agent, client *peer) *directPair {
	t.Helper()
	diagDrain(agent)
	diagDrain(client)
	client.lastDirect = time.Time{}
	begin := protocol.P2P(protocol.P2PKindBegin, "")
	begin.DualNATPunch = true
	begin.IPv6 = true
	begin.ClientInitiated = true
	diagSend(s, client, "", begin)
	pair := client.direct
	if pair == nil {
		t.Fatal("expected pair after begin")
	}
	diagFindSignal(t, diagDrain(agent), protocol.P2PKindStart)
	clientStart := diagFindSignal(t, diagDrain(client), protocol.P2PKindStart)
	if pair.agentTicket != "" && clientStart.Ticket != pair.clientTicket {
		t.Fatal("expected client ticket on client start")
	}
	return pair
}

func diagAdvanceToExchanging(t *testing.T, s *Server, agent, client *peer, pair *directPair) {
	t.Helper()
	diagSend(s, agent, client.clientID, diagValidOffer(agent, pair.id, protocol.P2PMappingStable,
		netip.AddrPortFrom(agent.directIP, 41001).String(), netip.AddrPortFrom(agent.directIP, 41002).String()))
	diagSend(s, client, "", diagValidOffer(client, pair.id, protocol.P2PMappingVaries,
		netip.AddrPortFrom(client.directIP, 52001).String()))
	if string(pair.phase()) != "exchanging" {
		t.Fatalf("expected exchanging phase, got %s", pair.phase())
	}
	diagDrain(agent)
	diagDrain(client)
}

func diagAdvanceToActive(t *testing.T, s *Server, agent, client *peer, pair *directPair) {
	t.Helper()
	diagAdvanceToExchanging(t, s, agent, client, pair)
	diagSend(s, agent, client.clientID, protocol.P2P(protocol.P2PKindReady, pair.id))
	diagSend(s, client, "", protocol.P2P(protocol.P2PKindReady, pair.id))
	diagSend(s, client, "", protocol.P2P(protocol.P2PKindActivate, pair.id))
	diagSend(s, agent, client.clientID, protocol.P2P(protocol.P2PKindActive, pair.id))
	if !pair.active {
		t.Fatal("expected active pair")
	}
	diagDrain(agent)
	diagDrain(client)
}

func diagEndLines(logs, id string) []string {
	var out []string
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "p2p end ") && (id == "" || strings.Contains(line, "id="+id+" ")) {
			out = append(out, line)
		}
	}
	return out
}

func diagRequireFields(t *testing.T, line string, fields ...string) {
	t.Helper()
	for _, f := range fields {
		if !strings.Contains(line, f+" ") && !strings.HasSuffix(line, f) {
			t.Fatalf("log line %q missing field %q", line, f)
		}
	}
}

func diagFieldValue(t *testing.T, line, key string) string {
	t.Helper()
	for _, tok := range strings.Fields(line) {
		if strings.HasPrefix(tok, key+"=") {
			return strings.TrimPrefix(tok, key+"=")
		}
	}
	t.Fatalf("log line %q missing key %s=", line, key)
	return ""
}

func assertNoLeak(t *testing.T, logs string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(logs, s) {
			t.Fatalf("logs leaked sensitive value %q:\n%s", s, logs)
		}
	}
}

func TestDirectDiagStopLogFieldsAndPrivacy(t *testing.T) {
	buf := captureDiagLogs(t)
	s, agent, client := diagPairFixture(t)
	pair := diagBeginPair(t, s, agent, client)
	pairID := pair.id

	agent.ip = "198.51.100.101"
	client.ip = "198.51.100.102"
	agentSecretCandidate := netip.AddrPortFrom(agent.directIP, 45678).String()
	clientSecretCandidate := netip.AddrPortFrom(client.directIP, 56999).String()
	secretPin := strings.Repeat("cd", 32)

	agentOffer := diagValidOffer(agent, pairID, protocol.P2PMappingStable, agentSecretCandidate)
	agentOffer.Pin = secretPin
	diagSend(s, agent, client.clientID, agentOffer)
	clientOffer := diagValidOffer(client, pairID, protocol.P2PMappingVaries, clientSecretCandidate)
	clientOffer.Pin = secretPin
	clientOffer.Local = []string{"192.168.77.66:40001"}
	diagSend(s, client, "", clientOffer)

	if pair.agentCands != 1 || pair.clientCands != 1 || pair.clientLocal != 1 {
		t.Fatalf("unexpected candidate counts: %+v", pair)
	}
	if pair.agentMapping != protocol.P2PMappingStable || pair.clientMapping != protocol.P2PMappingVaries {
		t.Fatalf("unexpected mappings: %+v", pair)
	}
	diagDrain(agent)
	diagDrain(client)

	beginLineFound := false
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, "p2p begin id="+pairID+" ") {
			diagRequireFields(t, line, "lan=false", "ipv6=true", "persistent=false", "clientInit=true")
			beginLineFound = true
		}
	}
	if !beginLineFound {
		t.Fatal("missing p2p begin log line")
	}

	stopSig := protocol.P2P(protocol.P2PKindStop, pairID)
	stopSig.Reason = "user_cancelled"
	diagSend(s, client, "", stopSig)

	lines := diagEndLines(buf.String(), pairID)
	if len(lines) != 1 {
		t.Fatalf("expected exactly 1 p2p end line, got %d: %v", len(lines), lines)
	}
	diagRequireFields(t, lines[0],
		"outcome=stopped", "phase=exchanging", "by=client", "reason=user_cancelled",
		"lan=false", "ipv6=true", "dualNAT=true",
		"agent_cands=1", "client_cands=1", "agent_map=stable", "client_map=varies",
		"agent_forwarded=1", "client_forwarded=1", "passive=false")
	durStr := diagFieldValue(t, lines[0], "dur_ms")
	dur, err := strconv.ParseInt(durStr, 10, 64)
	if err != nil || dur < 0 {
		t.Fatalf("invalid dur_ms %q in %q", durStr, lines[0])
	}

	assertNoLeak(t, buf.String(),
		agent.directIP.String(), client.directIP.String(), agent.ip, client.ip,
		agent.token, client.token, secretPin, pair.agentTicket, pair.clientTicket,
		agentSecretCandidate, clientSecretCandidate, "45678", "56999", "192.168.77.66")

	// Active pairs report outcome=active when later stopped by the agent.
	pair2 := diagBeginPair(t, s, agent, client)
	diagAdvanceToActive(t, s, agent, client, pair2)
	bufAfter := len(buf.String())
	agentStop := protocol.P2P(protocol.P2PKindStop, pair2.id)
	agentStop.Reason = "agent_done"
	diagSend(s, agent, client.clientID, agentStop)
	lines2 := diagEndLines(buf.String()[bufAfter:], pair2.id)
	if len(lines2) != 1 {
		t.Fatalf("expected 1 end line for active pair, got %v", lines2)
	}
	diagRequireFields(t, lines2[0], "outcome=active", "phase=active", "by=agent", "reason=agent_done")
}

func TestDirectDiagStartSecretNotLogged(t *testing.T) {
	buf := captureDiagLogs(t)
	s, agent, client := diagPairFixture(t)
	diagSend(s, client, "", protocol.P2P(protocol.P2PKindBegin, ""))
	agentStart := diagFindSignal(t, diagDrain(agent), protocol.P2PKindStart)
	clientStart := diagFindSignal(t, diagDrain(client), protocol.P2PKindStart)
	pairID := client.direct.id
	s.stopDirect(client)
	logs := buf.String()
	if agentStart.Secret == "" || clientStart.Secret != agentStart.Secret {
		t.Fatal("expected session secret in start messages")
	}
	assertNoLeak(t, logs, agentStart.Secret)
	for _, line := range diagEndLines(logs, pairID) {
		diagRequireFields(t, line, "outcome=stopped", "phase=starting", "by=server")
	}
}

func TestDirectDiagWireStopReasonPolicy(t *testing.T) {
	cases := []struct {
		name           string
		fromAgent      bool
		stage          string // starting, offering, exchanging, active
		sigReason      string
		wantWireReason string
		wantLogReason  string
		wantBy         string
		wantOutcome    string
	}{
		{
			name: "agent dual nat in exchanging echoed on wire", fromAgent: true, stage: "exchanging",
			sigReason: protocol.P2PReasonDualUnpredictableNAT, wantWireReason: protocol.P2PReasonDualUnpredictableNAT,
			wantLogReason: protocol.P2PReasonDualUnpredictableNAT, wantBy: "agent", wantOutcome: "stopped",
		},
		{
			name: "client dual nat not echoed on wire", fromAgent: false, stage: "exchanging",
			sigReason: protocol.P2PReasonDualUnpredictableNAT, wantWireReason: "",
			wantLogReason: protocol.P2PReasonDualUnpredictableNAT, wantBy: "client", wantOutcome: "stopped",
		},
		{
			name: "agent dual nat when active not echoed", fromAgent: true, stage: "active",
			sigReason: protocol.P2PReasonDualUnpredictableNAT, wantWireReason: "",
			wantLogReason: protocol.P2PReasonDualUnpredictableNAT, wantBy: "agent", wantOutcome: "active",
		},
		{
			name: "agent dual nat missing client offer not echoed", fromAgent: true, stage: "offering",
			sigReason: protocol.P2PReasonDualUnpredictableNAT, wantWireReason: "",
			wantLogReason: protocol.P2PReasonDualUnpredictableNAT, wantBy: "agent", wantOutcome: "stopped",
		},
		{
			name: "agent custom reason log only", fromAgent: true, stage: "exchanging",
			sigReason: "agent_holepunch_timeout", wantWireReason: "",
			wantLogReason: "agent_holepunch_timeout", wantBy: "agent", wantOutcome: "stopped",
		},
		{
			name: "client custom reason log only", fromAgent: false, stage: "starting",
			sigReason: "relay_preferred", wantWireReason: "",
			wantLogReason: "relay_preferred", wantBy: "client", wantOutcome: "stopped",
		},
		{
			name: "agent empty reason fallback", fromAgent: true, stage: "starting",
			sigReason: "", wantWireReason: "",
			wantLogReason: "agent_stop", wantBy: "agent", wantOutcome: "stopped",
		},
		{
			name: "client empty reason fallback", fromAgent: false, stage: "exchanging",
			sigReason: "", wantWireReason: "",
			wantLogReason: "client_stop", wantBy: "client", wantOutcome: "stopped",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureDiagLogs(t)
			s, agent, client := diagPairFixture(t)
			pair := diagBeginPair(t, s, agent, client)
			switch tc.stage {
			case "offering":
				diagSend(s, agent, client.clientID, diagValidOffer(agent, pair.id, protocol.P2PMappingStable))
				diagDrain(agent)
				diagDrain(client)
			case "exchanging":
				diagAdvanceToExchanging(t, s, agent, client, pair)
			case "active":
				diagAdvanceToActive(t, s, agent, client, pair)
			}

			sig := protocol.P2P(protocol.P2PKindStop, pair.id)
			sig.Reason = tc.sigReason
			if tc.fromAgent {
				diagSend(s, agent, client.clientID, sig)
			} else {
				diagSend(s, client, "", sig)
			}

			if client.direct != nil {
				t.Fatal("pair not cleared after stop")
			}
			agentStops := diagFilterKind(diagDrain(agent), protocol.P2PKindStop)
			clientStops := diagFilterKind(diagDrain(client), protocol.P2PKindStop)
			if len(agentStops) != 1 || len(clientStops) != 1 {
				t.Fatalf("expected 1 stop on each side, got agent=%d client=%d", len(agentStops), len(clientStops))
			}
			if agentStops[0].Reason != tc.wantWireReason || clientStops[0].Reason != tc.wantWireReason {
				t.Fatalf("wire stop reason changed: agent=%q client=%q want=%q",
					agentStops[0].Reason, clientStops[0].Reason, tc.wantWireReason)
			}
			lines := diagEndLines(buf.String(), pair.id)
			if len(lines) != 1 {
				t.Fatalf("expected 1 end line, got %v", lines)
			}
			diagRequireFields(t, lines[0], "outcome="+tc.wantOutcome, "by="+tc.wantBy, "reason="+tc.wantLogReason)
		})
	}
}

func diagFilterKind(sigs []*protocol.P2PSignal, kind string) []*protocol.P2PSignal {
	var out []*protocol.P2PSignal
	for _, s := range sigs {
		if s.Kind == kind {
			out = append(out, s)
		}
	}
	return out
}

func TestDirectDiagReasonSanitization(t *testing.T) {
	fallback := "client_stop"
	for _, raw := range []string{
		"", "bad\nreason", "bad\r\nid=fake", "reason with spaces", "1.2.3.4", "pin=123456",
		"token:abcdef", "evil;rm", "slash/arg", "quote\"x", "tab\there", "utf8_é", "123.45.67.89:9000",
	} {
		if got := sanitizeP2PReason(raw, fallback); got != fallback {
			t.Fatalf("sanitizeP2PReason(%q) = %q, want fallback %q", raw, got, fallback)
		}
	}
	if got := sanitizeP2PReason("valid_reason_42", fallback); got != "valid_reason_42" {
		t.Fatalf("expected valid reason preserved, got %q", got)
	}
	longToken := strings.Repeat("a", 60)
	if got := sanitizeP2PReason(longToken, fallback); len(got) != 40 || got != strings.Repeat("a", 40) {
		t.Fatalf("expected 40-char truncation, got len=%d %q", len(got), got)
	}

	buf := captureDiagLogs(t)
	s, agent, client := diagPairFixture(t)
	pair := diagBeginPair(t, s, agent, client)
	injection := "timeout\np2p end id=forged outcome=active by=agent reason=leak ip=203.0.113.99 secret=deadbeefcafe pin=123456"
	sig := protocol.P2P(protocol.P2PKindStop, pair.id)
	sig.Reason = injection
	diagSend(s, client, "", sig)

	logs := buf.String()
	assertNoLeak(t, logs, "forged", "deadbeefcafe", "123456", "203.0.113.99", injection)
	lines := diagEndLines(logs, pair.id)
	if len(lines) != 1 || len(diagEndLines(logs, "")) != 1 {
		t.Fatalf("log injection created extra end lines: %v (all=%v)", lines, diagEndLines(logs, ""))
	}
	diagRequireFields(t, lines[0], "reason=client_stop", "by=client")
	for _, st := range append(diagFilterKind(diagDrain(agent), protocol.P2PKindStop), diagFilterKind(diagDrain(client), protocol.P2PKindStop)...) {
		if st.Reason != "" {
			t.Fatalf("unsanitized peer reason leaked to wire: %q", st.Reason)
		}
	}
}

func TestDirectDiagExpiredPairLogging(t *testing.T) {
	t.Run("stopDirect expired", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		pair := diagBeginPair(t, s, agent, client)
		pair.deadline = time.Now().Add(-time.Second)
		s.stopDirect(client)
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "outcome=expired", "by=server", "reason=expired")
		for _, st := range diagFilterKind(diagDrain(agent), protocol.P2PKindStop) {
			if st.Reason != "" {
				t.Fatalf("expired stop wire reason = %q, want empty", st.Reason)
			}
		}
	})

	t.Run("detachDirect expired", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		pair := diagBeginPair(t, s, agent, client)
		pair.deadline = time.Now().Add(-time.Second)
		s.detachDirect(client)
		if client.direct != nil {
			t.Fatal("expired pair still attached")
		}
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "outcome=expired", "by=server", "reason=expired")
	})

	t.Run("handleDirect signal on expired pair", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		pair := diagBeginPair(t, s, agent, client)
		pair.deadline = time.Now().Add(-time.Second)
		diagSend(s, client, "", protocol.P2P(protocol.P2PKindOffer, pair.id))
		if client.direct != nil {
			t.Fatal("expired pair retained")
		}
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "outcome=expired", "by=server", "reason=expired")
	})

	t.Run("begin on other client replaces expired pair", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client1 := diagPairFixture(t)
		pair1 := diagBeginPair(t, s, agent, client1)
		pair1.deadline = time.Now().Add(-time.Second)

		ip2 := netip.MustParseAddr("203.0.113.33")
		client2 := &peer{role: protocol.RoleClient, agentID: agent.agentID, clientID: "client-2", directIP: ip2,
			send: make(chan []byte, 64), closed: make(chan struct{})}
		s.clients[client2.clientID] = client2
		s.byAgent[agent.agentID][client2.clientID] = client2
		diagSend(s, client2, "", protocol.P2P(protocol.P2PKindBegin, ""))
		if client2.direct == nil || client1.direct != nil {
			t.Fatal("expected client2 pair created and client1 expired pair cleaned")
		}
		lines := diagEndLines(buf.String(), pair1.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line for replaced expired pair, got %v", lines)
		}
		diagRequireFields(t, lines[0], "outcome=expired", "reason=expired")
	})

	t.Run("expired active lease keeps phase active", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		pair := diagBeginPair(t, s, agent, client)
		diagAdvanceToActive(t, s, agent, client, pair)
		pair.deadline = time.Now().Add(-time.Millisecond)
		s.detachDirect(client)
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "outcome=expired", "phase=active")
	})
}

func TestDirectDiagInvalidOfferAndUnverifiedReasons(t *testing.T) {
	t.Run("invalid pin from agent", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		pair := diagBeginPair(t, s, agent, client)
		offer := diagValidOffer(agent, pair.id, protocol.P2PMappingStable)
		offer.Pin = "not-hex-pin"
		diagSend(s, agent, client.clientID, offer)
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "outcome=stopped", "by=server", "reason=invalid_offer")
		assertNoLeak(t, buf.String(), offer.Pin)
		for _, p := range []*peer{agent, client} {
			stops := diagFilterKind(diagDrain(p), protocol.P2PKindStop)
			if len(stops) != 1 || stops[0].Reason != "invalid_offer" {
				t.Fatalf("expected wire invalid_offer, got %+v", stops)
			}
		}
	})

	t.Run("invalid pin mac from secure client", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		client.secure = true
		pair := diagBeginPair(t, s, agent, client)
		offer := diagValidOffer(agent, pair.id, protocol.P2PMappingStable)
		diagSend(s, agent, client.clientID, offer)
		coffer := diagValidOffer(client, pair.id, protocol.P2PMappingStable)
		coffer.PinMAC = "short"
		diagSend(s, client, "", coffer)
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "outcome=stopped", "by=server", "reason=invalid_offer")
	})

	t.Run("too many candidates reports count", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		pair := diagBeginPair(t, s, agent, client)
		cands := make([]string, protocol.P2PMaxCandidates+2)
		for i := range cands {
			cands[i] = netip.AddrPortFrom(agent.directIP, uint16(40000+i)).String()
		}
		offer := diagValidOffer(agent, pair.id, protocol.P2PMappingVaries, cands...)
		diagSend(s, agent, client.clientID, offer)
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "reason=invalid_offer", fmt.Sprintf("agent_cands=%d", len(cands)))
	})

	t.Run("agent candidate unverified", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		pair := diagBeginPair(t, s, agent, client)
		offer := diagValidOffer(agent, pair.id, protocol.P2PMappingVaries, "198.51.100.200:40000")
		diagSend(s, agent, client.clientID, offer)
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "outcome=stopped", "by=server", "reason=agent_candidate_unverified",
			"agent_cands=1", "agent_map=varies")
		assertNoLeak(t, buf.String(), "198.51.100.200")
	})

	t.Run("client candidate unverified", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		pair := diagBeginPair(t, s, agent, client)
		pair.clientInitiated = false
		offer := diagValidOffer(client, pair.id, protocol.P2PMappingLinear, "198.51.100.201:40000")
		offer.Step = 4
		diagSend(s, client, "", offer)
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "outcome=stopped", "by=server", "reason=client_candidate_unverified",
			"client_cands=1", "client_map=linear")
		assertNoLeak(t, buf.String(), "198.51.100.201")
	})
}

func TestDirectDiagDisconnectBusyAndStats(t *testing.T) {
	t.Run("agent disconnect reason", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		pair := diagBeginPair(t, s, agent, client)
		close(agent.closed)
		s.detachDirect(client)
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "by=agent", "reason=agent_disconnect")
	})

	t.Run("client disconnect reason", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		pair := diagBeginPair(t, s, agent, client)
		close(client.closed)
		s.detachDirect(client)
		lines := diagEndLines(buf.String(), pair.id)
		if len(lines) != 1 {
			t.Fatalf("expected 1 end line, got %v", lines)
		}
		diagRequireFields(t, lines[0], "by=client", "reason=client_disconnect")
	})

	t.Run("busy logs and expired session not counted", func(t *testing.T) {
		buf := captureDiagLogs(t)
		s, agent, client := diagPairFixture(t)
		// Fill byAgent with P2PMaxSessions non-expired pairs, one of them expired then replaced.
		s.byAgent[agent.agentID] = map[string]*peer{}
		for i := 0; i < protocol.P2PMaxSessions; i++ {
			ip := netip.MustParseAddr(fmt.Sprintf("203.0.113.%d", 50+i))
			c := &peer{role: protocol.RoleClient, agentID: agent.agentID, clientID: fmt.Sprintf("c-%d", i),
				directIP: ip, send: make(chan []byte, 64), closed: make(chan struct{})}
			c.direct = &directPair{id: fmt.Sprintf("existing-%d", i), agent: agent, startedAt: time.Now(),
				deadline: time.Now().Add(time.Minute), agentMapping: "none", clientMapping: "none"}
			if i == 0 {
				c.direct.deadline = time.Now().Add(-time.Second)
			}
			s.byAgent[agent.agentID][c.clientID] = c
		}
		// With one expired, count is P2PMaxSessions-1 so begin succeeds.
		diagSend(s, client, "", protocol.P2P(protocol.P2PKindBegin, ""))
		if client.direct == nil {
			t.Fatal("begin should succeed when an expired session is cleaned up")
		}
		if len(diagEndLines(buf.String(), "existing-0")) != 1 {
			t.Fatal("expired existing session should log p2p end")
		}
		s.stopDirect(client)

		// Now add one more so count reaches P2PMaxSessions.
		ip := netip.MustParseAddr("203.0.113.99")
		cExtra := &peer{role: protocol.RoleClient, agentID: agent.agentID, clientID: "c-extra",
			directIP: ip, send: make(chan []byte, 64), closed: make(chan struct{})}
		cExtra.direct = &directPair{id: "existing-extra", agent: agent, startedAt: time.Now(),
			deadline: time.Now().Add(time.Minute), agentMapping: "none", clientMapping: "none"}
		s.byAgent[agent.agentID][cExtra.clientID] = cExtra

		client.lastDirect = time.Time{}
		diagSend(s, client, "", protocol.P2P(protocol.P2PKindBegin, ""))
		if client.direct != nil {
			t.Fatal("begin must not create pair when P2PMaxSessions reached")
		}
		busyFound := false
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.Contains(line, "p2p busy ") {
				diagRequireFields(t, line, "sessions="+strconv.Itoa(protocol.P2PMaxSessions), "max="+strconv.Itoa(protocol.P2PMaxSessions))
				busyFound = true
			}
		}
		if !busyFound {
			t.Fatalf("missing p2p busy log line:\n%s", buf.String())
		}
		diagFindSignal(t, diagDrain(client), protocol.P2PKindBusy)
	})

	t.Run("stats summary cadence isolated", func(t *testing.T) {
		st := newP2PStats()
		st.recordBegin()
		st.recordBusy()
		summary, emit := st.recordEnd("stopped", "agent_stop", "", "")
		if !emit {
			t.Fatal("expected summary on first failure")
		}
		diagRequireFields(t, summary, "begun=1", "ended=1", "active=0", "stopped=1", "expired=0", "busy=1", "top=agent_stop:1")
		for i := 2; i < 50; i++ {
			if _, emit := st.recordEnd("expired", "expired", "", ""); emit {
				t.Fatalf("unexpected summary at %d", i)
			}
		}
		summary, emit = st.recordEnd("expired", "expired", "", "")
		if !emit || !strings.Contains(summary, "ended=50 ") || !strings.Contains(summary, "expired=49 ") {
			t.Fatalf("expected 50th summary, got emit=%v %q", emit, summary)
		}

		st2 := newP2PStats()
		for i := 1; i < 50; i++ {
			if _, emit := st2.recordEnd("active", "client_stop", "", ""); emit {
				t.Fatalf("unexpected summary for active end at %d", i)
			}
		}
		if summary, emit := st2.recordEnd("active", "client_stop", "", ""); !emit || !strings.Contains(summary, "active=50") {
			t.Fatalf("expected summary on 50th active end, got %v %q", emit, summary)
		}
	})
}

func TestDirectDiagNATPairSummary(t *testing.T) {
	st := newP2PStats()
	var summary string
	for _, row := range []struct {
		agent, client string
		active, total int
	}{
		{"stable", "stable", 16, 17},
		{"varies", "stable", 3, 12},
		{"stable", "varies", 2, 10},
		{"stable", "203.0.113.5:9000", 0, 5},
		{"stable", "private_peer_123", 0, 5},
		{"linear", "unknown", 1, 1},
	} {
		for i := range row.total {
			st.recordBegin()
			outcome, reason := "expired", "expired"
			if i < row.active {
				outcome, reason = "active", "client_stop"
			}
			summary, _ = st.recordEnd(outcome, reason, row.agent, row.client)
		}
	}
	diagRequireFields(t, summary, "begun=50", "ended=50", "active=22", "expired=28", "top=expired:28,client_stop:22",
		"nat_pairs=stable_stable:16/17,varies_stable:3/12,stable_none:0/10,stable_varies:2/10")
	assertNoLeak(t, summary, "203.0.113.5", "private_peer_123", "linear_unknown")

	summary, _ = newP2PStats().recordEnd("stopped", "private_peer_123", "private_peer_456", "192.0.2.1")
	diagRequireFields(t, summary, "top=other:1", "nat_pairs=none_none:0/1")
	assertNoLeak(t, summary, "private_peer", "192.0.2.1")
}

func TestCloseSocketsKeepsStoreOpen(t *testing.T) {
	s, h, a := newR3Server(t)
	conn := dialR3AgentWS(t, h, a.Token)
	r7WaitAgentRegistered(t, s, a.AgentID)
	s.CloseSockets()
	s.CloseSockets()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err == nil || os.IsTimeout(err) {
		t.Fatalf("expected the server to close the WebSocket, got %v", err)
	}
	if _, err := s.store.EnrollAgent(protocol.EnrollRequest{InstallationID: "during-drain"}); err != nil {
		t.Fatalf("store unavailable during HTTP drain: %v", err)
	}
	s.Close()
	s.Close()
}

func TestPersistentDetachRecordsSuccessOnce(t *testing.T) {
	buf := captureDiagLogs(t)
	s, agent, client := diagPairFixture(t)
	pair := diagBeginPair(t, s, agent, client)
	pair.persistent = true
	diagAdvanceToActive(t, s, agent, client, pair)
	s.detachDirect(client)
	s.detachDirect(client)
	lines := diagEndLines(buf.String(), pair.id)
	if len(lines) != 1 || len(agent.send)+len(client.send) != 0 {
		t.Fatalf("expected one local completion and no stops: %v", lines)
	}
	diagRequireFields(t, lines[0], "outcome=active", "reason=relay_detached")
}

func TestDirectPassiveOfferDeadline(t *testing.T) {
	for _, name := range []string{"empty", "filtered", "earlier", "public", "local", "agent-first"} {
		t.Run(name, func(t *testing.T) {
			s, agent, client := diagPairFixture(t)
			pair := diagBeginPair(t, s, agent, client)
			offer := diagValidOffer(client, pair.id, "")
			switch name {
			case "filtered":
				offer.Candidates = []string{"198.51.100.8:40000"}
			case "local":
				pair.lan = true
				offer.Local = []string{"192.168.1.2:40000"}
				offer.Candidates = nil
			case "earlier":
				pair.deadline = time.Now().Add(3 * time.Second)
				offer.Candidates = nil
			case "empty", "agent-first":
				offer.Candidates = nil
			}
			original := pair.deadline
			agentOffer := diagValidOffer(agent, pair.id, protocol.P2PMappingStable)
			if name == "agent-first" {
				diagSend(s, agent, client.clientID, agentOffer)
			}
			before := time.Now()
			diagSend(s, client, "", offer)
			if name != "agent-first" {
				if !pair.deadline.Equal(original) {
					t.Fatal("passive timer started before Agent supplied a probe target")
				}
				diagSend(s, agent, client.clientID, agentOffer)
			}
			after := time.Now()
			diagFindSignal(t, diagDrain(agent), protocol.P2PKindOffer)
			if name == "empty" || name == "filtered" || name == "agent-first" {
				if pair.deadline.Before(before.Add(12*time.Second)) || pair.deadline.After(after.Add(12*time.Second)) {
					t.Fatalf("passive window = %v, want 12s", pair.deadline.Sub(before))
				}
				short := pair.deadline
				diagSend(s, client, "", protocol.P2P(protocol.P2PKindReady, pair.id))
				if !pair.deadline.Equal(short) {
					t.Fatal("client alone released passive limit")
				}
			} else if !pair.deadline.Equal(original) {
				t.Fatalf("deadline changed by %v", pair.deadline.Sub(original))
			}
			diagSend(s, agent, client.clientID, protocol.P2P(protocol.P2PKindReady, pair.id))
			if !pair.deadline.Equal(original) {
				t.Fatal("confirmed path did not retain the original attempt deadline")
			}
			if name == "filtered" && (pair.clientCands != 1 || pair.clientForwarded != 0 || !pair.passive) {
				t.Fatal("filtered peer was not recorded as passive")
			}
		})
	}
}
