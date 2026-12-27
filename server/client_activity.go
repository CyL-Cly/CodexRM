package server

import (
	"log"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/store"
	"github.com/CyL-Cly/CodexRM/protocol"
)

func (s *Server) recordClientHeartbeat(p *peer) error {
	if p.role != protocol.RoleClient {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.clients[p.clientID] != p {
		return store.ErrUnauthorized
	}
	return s.store.RecordClientConnection(p.clientID, p.ip, time.Now(), true)
}

func (s *Server) pruneInactiveClients(now time.Time) error {
	// Use the same lock order (s.mu then store.mu) as WebSocket registration so
	// cleanup cannot remove a client between the final authorization check and
	// registration.
	s.mu.Lock()
	active := make(map[string]bool, len(s.clients))
	for id, p := range s.clients {
		select {
		case <-p.closed:
		default:
			active[id] = true
		}
	}
	removed, err := s.store.PruneInactiveClients(now, active)
	var onlineAgentIDs []string
	if err == nil && removed > 0 {
		onlineAgentIDs = make([]string, 0, len(s.agents))
		for agentID, p := range s.agents {
			select {
			case <-p.closed:
				continue
			default:
				onlineAgentIDs = append(onlineAgentIDs, agentID)
			}
		}
	}
	s.mu.Unlock()

	// Store pruning returns only a count, so hint online agents after releasing
	// s.mu (notifyClientsChanged acquires s.mu.RLock and enqueues non-blockingly).
	for _, agentID := range onlineAgentIDs {
		s.notifyClientsChanged(agentID)
	}
	return err
}

func (s *Server) pruneExpiredAgents(now time.Time) (int, error) {
	// Hold s.mu around PruneExpiredAgents so SetAgentOnline cannot race with the
	// offline check. Lock order is s.mu then store.mu, as in upgrade/readPump.
	s.mu.Lock()
	count, err := s.store.PruneExpiredAgents(now, store.DefaultAgentPruneGrace)
	s.mu.Unlock()
	if err != nil {
		return 0, err
	}
	if count > 0 {
		log.Printf("pruned expired agents: count=%d", count)
	}
	return count, nil
}

func (s *Server) maintainClients() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-s.maintenanceDone:
			return
		case now := <-ticker.C:
			if err := s.pruneInactiveClients(now); err != nil {
				log.Printf("prune inactive clients: %v", err)
			}
			if _, err := s.pruneExpiredAgents(now); err != nil {
				log.Printf("prune expired agents: %v", err)
			}
		}
	}
}
