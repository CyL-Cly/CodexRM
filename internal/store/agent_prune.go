package store

import (
	"maps"
	"time"
)

// DefaultAgentPruneGrace is a conservative delay after agent token expiry before
// an unreferenced offline agent becomes eligible for PruneExpiredAgents.
const DefaultAgentPruneGrace = 7 * 24 * time.Hour

// PruneExpiredAgents removes only stale, fully unreferenced agent registrations:
//   - offline (Online == false),
//   - non-zero ExpiresAt with now strictly after ExpiresAt+grace (negative grace is
//     clamped to 0), and outside the previous-token enrollment recovery window,
//   - referenced by zero client records (even inactive ones awaiting
//     PruneInactiveClients protect their agent), and
//   - with zero active (unclaimed and unexpired, per claimPairing) pairings.
//
// Leftover expired or already-claimed pairing records belonging to a removed agent
// are deleted in the same atomic commit. If persistence fails, live state is left
// untouched. Nothing in Store calls this automatically. When wiring periodic
// cleanup in the relay, call it with DefaultAgentPruneGrace while holding the peer
// registration lock (as pruneInactiveClients does) so SetAgentOnline cannot race.
func (s *Store) PruneExpiredAgents(now time.Time, grace time.Duration) (int, error) {
	if grace < 0 {
		grace = 0
	}
	now = now.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()

	hasClients := make(map[string]bool, len(s.clients))
	for _, c := range s.clients {
		if c != nil {
			hasClients[c.AgentID] = true
		}
	}
	hasActivePairings := make(map[string]bool, len(s.pairings))
	for _, p := range s.pairings {
		if p != nil && !p.Claimed && !now.After(p.ExpiresAt) {
			hasActivePairings[p.AgentID] = true
		}
	}

	agents := maps.Clone(s.agents)
	removedIDs := make(map[string]bool)
	for id, a := range s.agents {
		if a == nil || a.Online || a.ExpiresAt.IsZero() {
			continue
		}
		if !now.After(a.ExpiresAt.Add(grace)) || now.Before(a.PreviousTokenExpiresAt) {
			continue
		}
		if hasClients[id] || hasActivePairings[id] {
			continue
		}
		delete(agents, id)
		removedIDs[id] = true
	}
	if len(removedIDs) == 0 {
		return 0, nil
	}

	pairings := maps.Clone(s.pairings)
	for code, p := range pairings {
		if p != nil && removedIDs[p.AgentID] {
			delete(pairings, code)
		}
	}
	if err := s.persistShapeLocked(persistShape{Agents: agents, Clients: s.clients, Pairings: pairings}); err != nil {
		return 0, err
	}
	s.agents, s.pairings = agents, pairings
	return len(removedIDs), nil
}
