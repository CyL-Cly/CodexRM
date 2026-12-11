package server

import (
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
)

func TestPersistentDirectNegotiationAndRMDetach(t *testing.T) {
	for _, tc := range []struct {
		name                                              string
		secure, agentSupports, clientSupports, persistent bool
	}{
		{"persistent", true, true, true, true},
		{"older client", true, true, false, false},
		{"older agent", true, false, true, false},
		{"not securely paired", false, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ip := netip.MustParseAddr("127.0.0.1")
			agent := &peer{role: protocol.RoleAgent, agentID: "agent", directIP: ip, directCapable: true,
				persistentDirectCapable: tc.agentSupports, send: make(chan []byte, 8), closed: make(chan struct{})}
			client := &peer{role: protocol.RoleClient, agentID: agent.agentID, clientID: "client", directIP: ip,
				secure: tc.secure, send: make(chan []byte, 8), closed: make(chan struct{})}
			s := &Server{stun: []string{"127.0.0.1:9"}, agents: map[string]*peer{agent.agentID: agent},
				clients: map[string]*peer{client.clientID: client}, byAgent: map[string]map[string]*peer{agent.agentID: {client.clientID: client}}}
			read := func(p *peer, want string) *protocol.P2PSignal {
				t.Helper()
				select {
				case frame := <-p.send:
					var env protocol.Envelope
					if json.Unmarshal(frame, &env) != nil || env.P2P == nil || env.P2P.Kind != want {
						t.Fatalf("expected %s, got %s", want, frame)
					}
					return env.P2P
				default:
					t.Fatalf("missing %s", want)
					return nil
				}
			}
			begin := protocol.P2P(protocol.P2PKindBegin, "")
			begin.Persistent = tc.clientSupports
			s.handleDirect(client, protocol.Envelope{Type: protocol.TypeP2P, P2P: begin})
			for _, peer := range []*peer{agent, client} {
				if read(peer, protocol.P2PKindStart).Persistent != tc.persistent {
					t.Fatal("wrong persistent capability")
				}
			}
			pair := client.direct
			pair.requested = true
			s.handleDirect(agent, protocol.Envelope{Type: protocol.TypeP2P, ClientID: client.clientID, P2P: protocol.P2P(protocol.P2PKindActive, pair.id)})
			read(client, protocol.P2PKindActive)
			if !tc.persistent {
				read(agent, protocol.P2PKindLease)
			}
			if pair.expired(time.Now().Add(time.Minute)) == tc.persistent {
				t.Fatal("incorrect active session lifetime")
			}
			s.detachDirect(client)
			if client.direct != nil {
				t.Fatal("RM retained signaling state after disconnect")
			}
			if tc.persistent {
				if len(agent.send) != 0 || len(client.send) != 0 {
					t.Fatal("RM sent a stop to an established persistent session")
				}
			} else {
				read(agent, protocol.P2PKindStop)
				read(client, protocol.P2PKindStop)
			}
		})
	}
}

func TestDirectOfferForwardsPoolsOnlyForAcceptedCandidates(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.10")
	agent := &peer{role: protocol.RoleAgent, agentID: "agent", directIP: ip, directCapable: true,
		send: make(chan []byte, 8), closed: make(chan struct{})}
	client := &peer{role: protocol.RoleClient, agentID: agent.agentID, clientID: "client", directIP: ip,
		send: make(chan []byte, 8), closed: make(chan struct{})}
	s := &Server{stun: []string{"192.0.2.1:3478"}, agents: map[string]*peer{agent.agentID: agent},
		clients: map[string]*peer{client.clientID: client}, byAgent: map[string]map[string]*peer{agent.agentID: {client.clientID: client}}}
	s.handleDirect(client, protocol.Envelope{Type: protocol.TypeP2P, P2P: protocol.P2P(protocol.P2PKindBegin, "")})
	select {
	case <-client.send: // start
	default:
		t.Fatal("missing start")
	}
	good, bad, unrelated := "203.0.113.10:40000", "203.0.113.10:50000", "203.0.113.11:40000"
	offer := protocol.P2P(protocol.P2PKindOffer, client.direct.id)
	offer.Pin = "ab00000000000000000000000000000000000000000000000000000000000000"
	offer.Candidates = []string{good, bad, unrelated}
	pool := protocol.P2PMappingHint{Mapping: protocol.P2PMappingVaries, PoolLow: 40000, PoolHigh: 40010}
	offer.PathMappings = map[string]protocol.P2PMappingHint{good: pool, bad: pool, unrelated: pool}
	s.handleDirect(agent, protocol.Envelope{Type: protocol.TypeP2P, ClientID: client.clientID, P2P: offer})
	select {
	case frame := <-client.send:
		var env protocol.Envelope
		if err := json.Unmarshal(frame, &env); err != nil || env.P2P == nil || env.P2P.Kind != protocol.P2PKindOffer {
			t.Fatalf("invalid forwarded offer: %s", frame)
		}
		got := env.P2P
		if len(got.Candidates) != 2 || len(got.PathMappings) != 2 || got.PathMappings[good] != pool || got.PathMappings[bad] != (protocol.P2PMappingHint{Mapping: protocol.P2PMappingVaries}) {
			t.Fatalf("incorrect candidate filtering: %+v", got)
		}
	default:
		t.Fatal("missing forwarded offer")
	}
}
