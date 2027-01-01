package server

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/CyL-Cly/CodexRM/p2p"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/google/uuid"
)

// directPair is one RM-side negotiation between a paired Agent and client.
// The boolean flags are the signal phase: starting -> offering -> exchanging
// -> ready -> activating -> active (see p2p.SignalPhaseFromFlags). One pair
// has a single id (the session handle). An Agent may have up to
// protocol.P2PMaxSessions concurrent pairs.
// Candidate counters record how many candidates/local addresses each peer
// offered; mapping labels are normalized allowlisted hints only.
type directPair struct {
	id                                                                  string
	agent                                                               *peer
	startedAt, deadline                                                 time.Time
	attemptDeadline                                                     time.Time // saved only while the passive probe cap applies
	agentTicket, clientTicket                                           string
	lan, ipv6, clientInitiated, persistent, dualNATPunch                bool
	agentOffer, clientOffer, agentReady, clientReady, requested, active bool
	agentCands, clientCands, agentLocal, clientLocal                    int
	agentForwarded, clientForwarded                                     int
	passive                                                             bool
	agentMapping, clientMapping                                         string
}

func (p *directPair) independent() bool { return p.persistent && p.active }

func (p *directPair) expired(now time.Time) bool {
	return !p.independent() && !now.Before(p.deadline)
}

func (p *directPair) phase() p2p.SignalPhase {
	if p == nil {
		return p2p.SignalStarting
	}
	return p2p.SignalPhaseFromFlags(p.agentOffer, p.clientOffer, p.agentReady, p.clientReady, p.requested, p.active)
}

// sanitizeP2PReason accepts only non-empty ASCII alphanumeric/underscore tokens
// (at most 40 bytes). Anything else (spaces, punctuation, newlines, addresses,
// pins, tokens) is rejected in favor of fallback so peer input cannot forge log
// lines or leak arbitrary payloads.
func sanitizeP2PReason(reason, fallback string) string {
	if reason == "" {
		return fallback
	}
	if len(reason) > 40 {
		reason = reason[:40]
	}
	for i := 0; i < len(reason); i++ {
		c := reason[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return fallback
	}
	return reason
}

// p2pStats aggregates process-wide P2P outcomes without touching Server fields.
type p2pStats struct {
	mu          sync.Mutex
	begun       int
	busy        int
	ended       int
	active      int
	stopped     int
	expired     int
	failSummary bool
	reasons     map[string]int
	natPairs    map[string]natPairCounts
}

type natPairCounts struct{ active, total int }

func newP2PStats() *p2pStats {
	return &p2pStats{reasons: make(map[string]int), natPairs: make(map[string]natPairCounts)}
}

var directStats = newP2PStats()

func (st *p2pStats) recordBegin() {
	st.mu.Lock()
	st.begun++
	st.mu.Unlock()
}

func (st *p2pStats) recordBusy() {
	st.mu.Lock()
	st.busy++
	st.mu.Unlock()
}

// Keep the label space bounded even for identifier-like strings that pass
// reason sanitization. "unknown" is an offer without a recognized mapping.
func p2pMappingLabel(mapping string) string {
	switch label := sanitizeP2PReason(mapping, "none"); label {
	case protocol.P2PMappingStable, protocol.P2PMappingLinear, protocol.P2PMappingVaries, "unknown":
		return label
	default:
		return "none"
	}
}

// Peer stop reasons also appear in top=. Only aggregate known diagnostic
// codes, since arbitrary alphanumeric identifiers pass sanitizeP2PReason.
func p2pStatsReason(reason string) string {
	switch reason {
	case "agent_stop", "client_stop", "server_stop", "agent_disconnect", "client_disconnect", "expired", "relay_detached",
		"invalid_offer", "agent_candidate_unverified", "client_candidate_unverified", "no_peer_candidate",
		"prepare", "prepare_failed", "offer_send_failed", "offer_send_timeout", "offer_timeout", "peer_offer_timeout",
		"negotiate_failed", "negotiate_canceled", "superseded_by_start", "pin_verify_failed", "signal_send_failed",
		protocol.P2PReasonDualUnpredictableNAT, "passive_timeout", "punch_canceled", "punch_no_udp", "punch_no_valid_udp",
		"punch_unconfirmed", "peer_ready", "handshake", "quic_handshake", "control_stream",
		"activation_timeout", "activation_failed", "transport_closed", "quic_send_failed", "lease_timeout",
		"lease_renew_failed", "force_relay", "manual_switch", "auto_loss":
		return reason
	default:
		return "other"
	}
}

func (st *p2pStats) recordEnd(outcome, reason, agentMapping, clientMapping string) (string, bool) {
	label := p2pMappingLabel(agentMapping) + "_" + p2pMappingLabel(clientMapping)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.reasons == nil {
		st.reasons = make(map[string]int)
	}
	if st.natPairs == nil {
		st.natPairs = make(map[string]natPairCounts)
	}
	counts := st.natPairs[label]
	counts.total++
	st.ended++
	switch outcome {
	case "active":
		st.active++
		counts.active++
	case "expired":
		st.expired++
	default:
		st.stopped++
	}
	st.natPairs[label] = counts
	st.reasons[p2pStatsReason(reason)]++
	emit := st.ended%50 == 0
	if outcome != "active" && !st.failSummary {
		st.failSummary = true
		emit = true
	}
	if !emit {
		return "", false
	}
	return st.summaryLocked(), true
}

func topP2PLabels[T any](counts map[string]T, limit int, total func(T) int) []string {
	labels := slices.Collect(maps.Keys(counts))
	sort.Slice(labels, func(i, j int) bool {
		a, b := total(counts[labels[i]]), total(counts[labels[j]])
		if a != b {
			return a > b
		}
		return labels[i] < labels[j]
	})
	return labels[:min(limit, len(labels))]
}

func (st *p2pStats) summaryLocked() string {
	top := topP2PLabels(st.reasons, 3, func(n int) int { return n })
	for i, reason := range top {
		top[i] = fmt.Sprintf("%s:%d", reason, st.reasons[reason])
	}
	pairs := topP2PLabels(st.natPairs, 4, func(c natPairCounts) int { return c.total })
	for i, label := range pairs {
		c := st.natPairs[label]
		pairs[i] = fmt.Sprintf("%s:%d/%d", label, c.active, c.total)
	}
	return fmt.Sprintf("p2p stats begun=%d ended=%d active=%d stopped=%d expired=%d busy=%d top=%s nat_pairs=%s",
		st.begun, st.ended, st.active, st.stopped, st.expired, st.busy, strings.Join(top, ","), strings.Join(pairs, ","))
}

func publicVerifierIP(ip netip.Addr) bool {
	return p2p.IsPublicIPv6(ip) || (ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate())
}

func (s *Server) startVerifier() error {
	if s.cfg.P2PVerifyListen == "" && s.cfg.P2PVerifyPublic == "" && s.cfg.P2PVerifyMore == "" && s.cfg.P2PVerifyKeyFile == "" {
		return nil
	}
	local, le := netip.ParseAddrPort(s.cfg.P2PVerifyListen)
	public, pe := netip.ParseAddrPort(s.cfg.P2PVerifyPublic)
	if len(s.stun) == 0 || le != nil || pe != nil || local.Addr().Zone() != "" || public.Addr().Zone() != "" ||
		local.Addr().Is4In6() || public.Addr().Is4In6() || local.Addr().Is4() != public.Addr().Is4() ||
		(!s.cfg.P2PLocalTest && (local.Port() == 0 || public.Port() == 0 || !publicVerifierIP(public.Addr()))) {
		return fmt.Errorf("P2P verification requires STUN plus local and advertised UDP endpoints of the same IP family")
	}
	if s.cfg.P2PVerifyMore != "" && s.cfg.P2PVerifyKeyFile == "" {
		return fmt.Errorf("additional P2P verifiers require a shared key file")
	}
	for _, value := range strings.Split(s.cfg.P2PVerifyMore, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		addr, err := netip.ParseAddrPort(value)
		if err != nil || addr.Addr().Zone() != "" || addr.Addr().Is4In6() || addr.Port() == 0 ||
			addr == public || slices.Contains(s.verifyMore, addr.String()) || len(s.verifyMore) >= protocol.P2PMaxVerifiers-1 ||
			(!s.cfg.P2PLocalTest && !publicVerifierIP(addr.Addr())) {
			return fmt.Errorf("P2P verification requires up to %d distinct additional public UDP endpoints", protocol.P2PMaxVerifiers-1)
		}
		s.verifyMore = append(s.verifyMore, addr.String())
	}
	v, err := p2p.ListenVerifier(local, s.cfg.P2PVerifyKeyFile)
	if err != nil {
		return fmt.Errorf("P2P UDP verifier: %w", err)
	}
	if public.Port() == 0 {
		public = netip.AddrPortFrom(public.Addr(), v.Addr().Port())
	}
	s.verifier, s.verifyPublic = v, public.String()
	return nil
}

func stunEndpoints(raw string) ([]string, error) {
	var endpoints []string
	for _, s := range strings.Split(raw, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		a, err := netip.ParseAddrPort(s)
		if err != nil || a.Addr().Zone() != "" || a.Port() == 0 || len(endpoints) >= 4 {
			return nil, fmt.Errorf("P2P STUN requires up to four IPv4:port or [IPv6]:port endpoints")
		}
		endpoints = append(endpoints, netip.AddrPortFrom(a.Addr().Unmap(), a.Port()).String())
	}
	return endpoints, nil
}

func (s *Server) directIP(r *http.Request) netip.Addr {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip, _ := netip.ParseAddr(host)
	ip = ip.Unmap()
	if ip.IsLoopback() {
		if s.cfg.P2PTrustProxy && r.Header.Get("X-Forwarded-Proto") == "https" {
			ip, _ = netip.ParseAddr(r.Header.Get("X-Real-IP"))
			ip = ip.Unmap()
		} else if s.cfg.P2PLocalTest && r.TLS == nil {
			return ip
		}
	}
	if r.TLS == nil && !(s.cfg.P2PTrustProxy && net.ParseIP(host).IsLoopback() && r.Header.Get("X-Forwarded-Proto") == "https") {
		return netip.Addr{}
	}
	if (ip.Is4() && ip.IsGlobalUnicast()) || p2p.IsPublicIPv6(ip) || (s.cfg.P2PLocalTest && ip.IsLoopback()) {
		return ip
	}
	return netip.Addr{}
}

func stunForPair(endpoints []string, ipv6 bool) []string {
	if ipv6 {
		return endpoints
	}
	return slices.DeleteFunc(slices.Clone(endpoints), func(raw string) bool {
		return netip.MustParseAddrPort(raw).Addr().Is6()
	})
}

func (s *Server) sendDirect(to, client *peer, sig *protocol.P2PSignal) {
	env := protocol.Envelope{Type: protocol.TypeP2P, P2P: sig}
	if to.role == protocol.RoleAgent {
		env.ClientID = client.clientID
	}
	s.send(to, env)
}

// Caller holds s.mu. Forget signaling state when either RM socket goes away.
// An established persistent QUIC link has a separate lifetime at its endpoints.
func (s *Server) detachDirect(client *peer) {
	pair := client.direct
	if pair == nil {
		return
	}
	if pair.independent() {
		client.direct = nil
		// A persistent link outlives RM. Count the successful negotiation
		// without sending either endpoint a stop.
		pair.recordEnd(time.Now(), "active", "server", "relay_detached")
		return
	}
	now := time.Now()
	switch {
	case pair.expired(now):
		s.stopDirectFrom(client, "server", "expired")
	case !diagnosticPeerAlive(pair.agent, now):
		s.stopDirectFrom(client, "agent", "agent_disconnect")
	default:
		// Replaced client sockets are closed before detachDirect; a live agent
		// with a departing client means the client side is going away.
		s.stopDirectFrom(client, "client", "client_disconnect")
	}
}

// Caller holds s.mu. End expired non-independent pairs even when no peer signal
// or disconnect arrives. Independent persistent links have their own lifetime.
func (s *Server) sweepExpiredDirect(now time.Time) {
	seen := make(map[*peer]struct{}, len(s.clients))
	sweep := func(client *peer) {
		if client == nil {
			return
		}
		if _, ok := seen[client]; ok {
			return
		}
		seen[client] = struct{}{}
		if client.direct != nil && client.direct.expired(now) {
			s.stopDirectFrom(client, "server", "expired")
		}
	}
	for _, client := range s.clients {
		sweep(client)
	}
	for _, clients := range s.byAgent {
		for _, client := range clients {
			sweep(client)
		}
	}
}

// Caller holds s.mu. Pair state belongs to the specific upgraded sockets.
func (s *Server) stopDirect(client *peer) {
	s.stopDirectWithReason(client, "")
}

// stopDirectWithReason stops a pair for an RM-originated reason, which is also
// carried on the wire stop signal (empty stays empty on the wire).
func (s *Server) stopDirectWithReason(client *peer, reason string) {
	s.endDirect(client, "server", reason, reason)
}

// stopDirectFrom stops a pair initiated by by (agent, client, or server) with a
// local diagnostic reason. Peer-supplied text is sanitized for logs only and is
// never put on the wire stop signal.
func (s *Server) stopDirectFrom(client *peer, by, reason string) {
	s.endDirect(client, by, reason, "")
}

func (s *Server) endDirect(client *peer, by, reason, wireReason string) {
	pair := client.direct
	if pair == nil {
		return
	}
	now := time.Now()
	isExpired := pair.expired(now) || reason == "expired"
	client.direct = nil

	logBy := by
	switch logBy {
	case "agent", "client", "server":
	default:
		logBy = "server"
	}
	logReason := sanitizeP2PReason(reason, "")
	outcome := "stopped"
	switch {
	case isExpired:
		outcome = "expired"
		logBy = "server"
		logReason = "expired"
	case pair.active:
		outcome = "active"
	}
	if logReason == "" {
		switch logBy {
		case "agent":
			logReason = "agent_stop"
		case "client":
			logReason = "client_stop"
		default:
			logReason = "server_stop"
		}
	}

	pair.recordEnd(now, outcome, logBy, logReason)

	stop := protocol.P2P(protocol.P2PKindStop, pair.id)
	stop.Reason = wireReason
	s.sendDirect(pair.agent, client, stop)
	s.sendDirect(client, client, stop)
}

func (pair *directPair) recordEnd(now time.Time, outcome, logBy, logReason string) {
	durMs := int64(0)
	if !pair.startedAt.IsZero() && now.After(pair.startedAt) {
		durMs = now.Sub(pair.startedAt).Milliseconds()
	}
	log.Printf("p2p end id=%s outcome=%s phase=%s by=%s reason=%s dur_ms=%d lan=%t ipv6=%t dualNAT=%t agent_cands=%d client_cands=%d agent_map=%s client_map=%s agent_forwarded=%d client_forwarded=%d passive=%t",
		pair.id, outcome, pair.phase(), logBy, logReason, durMs, pair.lan, pair.ipv6, pair.dualNATPunch,
		pair.agentCands, pair.clientCands, p2pMappingLabel(pair.agentMapping), p2pMappingLabel(pair.clientMapping),
		pair.agentForwarded, pair.clientForwarded, pair.passive)
	if summary, ok := directStats.recordEnd(outcome, logReason, pair.agentMapping, pair.clientMapping); ok {
		log.Print(summary)
	}
}

func directAlive(p *peer, now time.Time) bool {
	return diagnosticPeerAlive(p, now) && p.directIP.IsValid()
}

func (s *Server) lanEligible(agent, client *peer) bool {
	if !s.cfg.P2PLAN || !agent.lanCapable || !agent.directIP.Is4() || !client.directIP.Is4() {
		return false
	}
	a, c := agent.directIP, client.directIP
	if !a.IsGlobalUnicast() || !c.IsGlobalUnicast() {
		return false
	}
	if a.IsPrivate() || c.IsPrivate() {
		return a.IsPrivate() && c.IsPrivate() && netip.PrefixFrom(a, 24).Contains(c)
	}
	return a == c
}

func (s *Server) directAvailable(agent, client *peer) bool {
	return agent.directIP.IsValid() && client.directIP.IsValid() && (len(s.stun) > 0 || s.lanEligible(agent, client))
}

func (s *Server) handleDirect(p *peer, env protocol.Envelope) {
	select {
	case <-s.maintenanceDone:
		return
	default:
	}
	sig := env.P2P
	if sig == nil || sig.Version != protocol.P2PVersion {
		return
	}
	if sig.Kind == protocol.P2PKindDiagnose || sig.Kind == protocol.P2PKindDiagnoseResult {
		s.handleNATDiagnostic(p, env)
		return
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.role == protocol.RoleAgent && sig.Kind == protocol.P2PKindHello && s.agents[p.agentID] == p {
		p.natDiagnosticCapable = sig.NATDiagnostic
	}
	if (len(s.stun) == 0 && !s.cfg.P2PLAN) || !directAlive(p, now) {
		return
	}
	var agent, client *peer
	if p.role == protocol.RoleAgent {
		if s.agents[p.agentID] != p {
			return
		}
		if sig.Kind == protocol.P2PKindHello {
			if p.directCapable {
				return
			}
			p.directCapable = true
			p.dualNATPunchCapable = sig.DualNATPunch
			p.clientInitiatedCapable = sig.ClientInitiated
			p.ipv6Capable = sig.IPv6
			p.lanCapable = sig.LAN
			p.persistentDirectCapable = sig.Persistent
			routing := protocol.P2P(protocol.P2PKindRouting, "")
			for id := range s.byAgent[p.agentID] {
				routing.Clients = append(routing.Clients, id)
			}
			s.send(p, protocol.Envelope{Type: protocol.TypeP2P, P2P: routing})
			for _, c := range s.byAgent[p.agentID] {
				if directAlive(c, now) && s.directAvailable(p, c) {
					s.sendDirect(c, c, protocol.P2P(protocol.P2PKindAvailable, ""))
				}
			}
			return
		}
		agent, client = p, s.byAgent[p.agentID][env.ClientID]
	} else {
		if s.clients[p.clientID] != p {
			return
		}
		agent, client = s.agents[p.agentID], p
	}
	if !directAlive(agent, now) || !directAlive(client, now) || !agent.directCapable {
		return
	}
	if client.direct != nil && (client.direct.expired(now) || client.direct.agent != agent) {
		if client.direct.expired(now) {
			s.stopDirectFrom(client, "server", "expired")
		} else {
			s.detachDirect(client)
		}
	}
	pair := client.direct
	if sig.Kind == protocol.P2PKindBegin && p == client {
		lan := sig.LAN && s.lanEligible(agent, client)
		ipv6 := agent.ipv6Capable && sig.IPv6 && len(s.stun) > 0
		stun := stunForPair(s.stun, ipv6)
		if !lan && len(stun) == 0 {
			return
		}
		if pair != nil || now.Sub(client.lastDirect) < protocol.P2PAttempt {
			phase := pair.phase()
			if pair != nil {
				remaining := pair.deadline.Sub(now).Milliseconds()
				if remaining < 0 {
					remaining = 0
				}
				log.Printf("p2p begin_ignored reason=pair_active phase=%s remaining_ms=%d id=%s", phase, remaining, pair.id)
			} else {
				remaining := (protocol.P2PAttempt - now.Sub(client.lastDirect)).Milliseconds()
				if remaining < 0 {
					remaining = 0
				}
				log.Printf("p2p begin_ignored reason=cooldown phase=%s remaining_ms=%d", phase, remaining)
			}
			return
		}
		client.lastDirect = now
		count := 0
		for _, c := range s.byAgent[p.agentID] {
			if c.direct != nil && c.direct.expired(now) {
				s.stopDirect(c)
			}
			if c.direct != nil {
				count++
			}
		}
		if count >= protocol.P2PMaxSessions {
			log.Printf("p2p busy sessions=%d max=%d lan=%t ipv6=%t", count, protocol.P2PMaxSessions, lan, ipv6)
			directStats.recordBusy()
			s.sendDirect(client, client, protocol.P2P(protocol.P2PKindBusy, ""))
			return
		}
		var key [32]byte
		if _, err := rand.Read(key[:]); err != nil {
			return
		}
		pair = &directPair{
			id: uuid.NewString(), agent: agent, startedAt: now, deadline: now.Add(protocol.P2PAttempt),
			lan: lan, ipv6: ipv6, agentMapping: "none", clientMapping: "none",
		}
		start := protocol.P2P(protocol.P2PKindStart, pair.id)
		start.Secret, start.STUN = hex.EncodeToString(key[:]), stun
		start.LAN, start.IPv6, start.MultiPath = lan, ipv6, lan || len(stun) > 0
		pair.clientInitiated = agent.clientInitiatedCapable && sig.ClientInitiated
		start.ClientInitiated = pair.clientInitiated
		pair.persistent = client.secure && agent.persistentDirectCapable && sig.Persistent
		start.Persistent = pair.persistent
		start.DualNATPunch = len(stun) > 0 && agent.dualNATPunchCapable && sig.DualNATPunch
		pair.dualNATPunch = start.DualNATPunch
		start.ForceRelay = sig.ForceRelay
		start.DisableFullPunch = sig.DisableFullPunch
		if s.verifier != nil {
			var err error
			if pair.agentTicket, err = s.verifier.Ticket(now); err != nil {
				return
			}
			if pair.clientTicket, err = s.verifier.Ticket(now); err != nil {
				return
			}
			start.VerifyUDP, start.Ticket = s.verifyPublic, pair.agentTicket
			start.VerifyMore = s.verifyMore
		}
		client.direct = pair
		directStats.recordBegin()
		clientStart := *start
		clientStart.Ticket = pair.clientTicket
		log.Printf("p2p begin id=%s phase=%s lan=%t ipv6=%t persistent=%t clientInit=%t forceRelay=%t disableFullPunch=%t",
			pair.id, pair.phase(), pair.lan, pair.ipv6, pair.persistent, pair.clientInitiated, start.ForceRelay, start.DisableFullPunch)
		s.sendDirect(agent, client, start)
		s.sendDirect(client, client, &clientStart)
		return
	}
	if pair == nil || sig.ID != pair.id {
		return
	}
	other := agent
	if p == agent {
		other = client
	}
	prevPhase := pair.phase()
	forward := protocol.P2P(sig.Kind, pair.id)
	switch sig.Kind {
	case protocol.P2PKindStop:
		by := "client"
		if p == agent {
			by = "agent"
		}
		if p == agent && !pair.active && pair.agentOffer && pair.clientOffer && sig.Reason == protocol.P2PReasonDualUnpredictableNAT {
			// Wire compatibility: only this negotiated NAT reason is echoed on the wire.
			s.endDirect(client, by, sig.Reason, sig.Reason)
		} else {
			// Wire stop reason stays empty; peer reason is sanitized for local logs only.
			s.stopDirectFrom(client, by, sig.Reason)
		}
		return
	case protocol.P2PKindOffer:
		if (p == agent && pair.agentOffer) || (p == client && pair.clientOffer) {
			return
		}
		mapping, _ := protocol.NormalizeMapping(sig.Mapping, sig.Step)
		if mapping == "" {
			mapping = "unknown"
		}
		if p == agent {
			pair.agentCands, pair.agentLocal, pair.agentMapping = len(sig.Candidates), len(sig.Local), mapping
		} else {
			pair.clientCands, pair.clientLocal, pair.clientMapping = len(sig.Candidates), len(sig.Local), mapping
		}
		pin, err := hex.DecodeString(sig.Pin)
		if err != nil || len(pin) != 32 || len(sig.Candidates) > protocol.P2PMaxCandidates || len(sig.Local) > protocol.P2PMaxCandidates || len(sig.Proofs) > protocol.P2PMaxCandidates || len(sig.PathMappings) > protocol.P2PMaxCandidates {
			s.stopDirectWithReason(client, "invalid_offer")
			return
		}
		forward.Pin = sig.Pin
		if client.secure {
			if len(sig.PinMAC) != 44 {
				s.stopDirectWithReason(client, "invalid_offer")
				return
			}
			forward.PinMAC = sig.PinMAC
		}
		forward.Mapping, forward.Step = protocol.NormalizeMapping(sig.Mapping, sig.Step)
		ticket := pair.clientTicket
		if p == agent {
			ticket = pair.agentTicket
		}
		// Receipts are never sent to the other peer. The scalar receipt is for
		// the first candidate, for clients using a single verifier.
		for i, value := range sig.Candidates {
			if len(s.stun) == 0 {
				break
			}
			a, err := netip.ParseAddrPort(value)
			if err != nil || a.Port() == 0 {
				continue
			}
			if a.Addr().Is6() && (!pair.ipv6 || (!p2p.IsPublicIPv6(a.Addr()) && !(s.cfg.P2PLocalTest && a.Addr().IsLoopback()))) {
				continue
			}
			verified := false
			if s.verifier != nil && (publicVerifierIP(a.Addr()) || (s.cfg.P2PLocalTest && a.Addr().IsLoopback())) {
				verified = (i == 0 && s.verifier.Check(ticket, sig.Proof, a, now)) ||
					s.verifier.Check(ticket, sig.Proofs[a.String()], a, now)
			}
			if a.Addr() == p.directIP || verified {
				forward.Candidates = append(forward.Candidates, a.String())
				if a.Addr().Is4() {
					hint := protocol.NormalizeMappingHint(sig.PathMappings[a.String()], a.Port())
					if hint.Mapping != "" {
						if forward.PathMappings == nil {
							forward.PathMappings = make(map[string]protocol.P2PMappingHint)
						}
						forward.PathMappings[a.String()] = hint
					}
				}
			}
		}
		if pair.lan {
			for _, value := range sig.Local {
				a, err := netip.ParseAddrPort(value)
				if err == nil && a.Port() != 0 && p2p.IsLANIPv4(a.Addr()) &&
					(!p.directIP.IsPrivate() || a.Addr() == p.directIP) {
					forward.Local = append(forward.Local, a.String())
				}
			}
		}
		// With a pin-only client offer, the Agent learns the address from a
		// session-authenticated UDP probe. The client still needs an Agent candidate.
		if len(forward.Candidates) == 0 && len(forward.Local) == 0 {
			if p == agent || !pair.clientInitiated {
				reason := "client_candidate_unverified"
				if p == agent {
					reason = "agent_candidate_unverified"
				}
				s.stopDirectWithReason(client, reason)
				return
			}
			pair.passive = true
		}
		if p == agent {
			pair.agentOffer = true
			pair.agentForwarded = len(forward.Candidates)
		} else {
			pair.clientOffer = true
			pair.clientForwarded = len(forward.Candidates)
		}
		// The client can only probe after receiving the Agent's offer.
		if pair.passive && pair.agentOffer && pair.clientOffer {
			if limit := now.Add(12 * time.Second); pair.deadline.After(limit) {
				pair.attemptDeadline = pair.deadline
				pair.deadline = limit
			}
		}
	case protocol.P2PKindReady:
		if !pair.agentOffer || !pair.clientOffer {
			return
		}
		if p == agent {
			if pair.agentReady {
				return
			}
			pair.agentReady = true
			// The Agent confirmed a UDP path. Give QUIC and activation
			// the remainder of the original attempt, never a new window.
			if !pair.attemptDeadline.IsZero() {
				pair.deadline = pair.attemptDeadline
				pair.attemptDeadline = time.Time{}
			}
		} else {
			if pair.clientReady {
				return
			}
			pair.clientReady = true
		}
	case protocol.P2PKindActivate:
		if p != client || !pair.agentReady || !pair.clientReady || pair.requested {
			return
		}
		pair.requested = true
	case protocol.P2PKindActive:
		if p != agent || !pair.requested || pair.active {
			return
		}
		pair.active = true
		if !pair.persistent {
			pair.deadline = now.Add(protocol.P2PLease)
			s.sendDirect(agent, client, protocol.P2P(protocol.P2PKindLease, pair.id))
		}
	case protocol.P2PKindRenew:
		if p != client || !pair.active || pair.persistent {
			return
		}
		pair.deadline = now.Add(protocol.P2PLease)
		lease := protocol.P2P(protocol.P2PKindLease, pair.id)
		s.sendDirect(agent, client, lease)
		s.sendDirect(client, client, lease)
		return
	default:
		return
	}
	if next := pair.phase(); next != prevPhase {
		log.Printf("p2p %s id=%s phase %s -> %s", sig.Kind, pair.id, prevPhase, next)
	}
	s.sendDirect(other, client, forward)
}
