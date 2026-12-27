package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
)

func enrollTestAgent(t *testing.T, s *Store, name string) *AgentRecord {
	t.Helper()
	a, err := s.EnrollAgent(protocol.EnrollRequest{Name: name, InstallationID: "inst-" + name, AppVersion: "0.6.40"})
	if err != nil {
		t.Fatalf("enroll %s: %v", name, err)
	}
	return a
}

func pairAgent(t *testing.T, s *Store, agentID string) *PairingRecord {
	t.Helper()
	p, err := s.StartPairing(agentID, true)
	if err != nil {
		t.Fatalf("start pairing: %v", err)
	}
	return p
}

func TestPruneExpiredAgentsRemovesOnlyUnreferencedPastGrace(t *testing.T) {
	grace := DefaultAgentPruneGrace
	if grace != 7*24*time.Hour {
		t.Fatalf("default grace = %v, want 7 days", grace)
	}
	now := time.Now().UTC()
	s, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	enroll := func(name string) *AgentRecord {
		return enrollTestAgent(t, s, name)
	}

	// 1. Eligible: offline, expired 8 days ago, only an expired leftover pairing.
	eligible := enroll("eligible")
	s.agents[eligible.AgentID].ExpiresAt = now.Add(-8 * 24 * time.Hour)
	leftover := pairAgent(t, s, eligible.AgentID)
	s.pairings[leftover.PairingCode].ExpiresAt = now.Add(-time.Hour)

	// 2. Online, even long past expiry and grace.
	online := enroll("online")
	s.agents[online.AgentID].ExpiresAt = now.Add(-30 * 24 * time.Hour)
	s.SetAgentOnline(online.AgentID, true)

	// 3. Within grace and exact grace boundary (now == ExpiresAt+grace is not past).
	boundary := enroll("boundary")
	s.agents[boundary.AgentID].ExpiresAt = now.Add(-grace)
	within := enroll("within")
	s.agents[within.AgentID].ExpiresAt = now.Add(-grace + time.Minute)

	// 4. Paired clients (active or inactive) always protect the agent.
	withClient := enroll("withClient")
	s.agents[withClient.AgentID].ExpiresAt = now.Add(-60 * 24 * time.Hour)
	cp := pairAgent(t, s, withClient.AgentID)
	if _, _, err := s.ClaimPairing(cp.PairingCode, "phone", "mobile"); err != nil {
		t.Fatal(err)
	}
	inactiveClient := enroll("inactiveClient")
	s.agents[inactiveClient.AgentID].ExpiresAt = now.Add(-60 * 24 * time.Hour)
	icp := pairAgent(t, s, inactiveClient.AgentID)
	ic, _, err := s.ClaimPairing(icp.PairingCode, "old", "browser")
	if err != nil {
		t.Fatal(err)
	}
	s.clients[ic.ClientID].LastConnectedAt = now.Add(-90 * 24 * time.Hour)

	// 5. Active unclaimed pairings protect the agent; exact expiry is still claimable.
	activePair := enroll("activePair")
	s.agents[activePair.AgentID].ExpiresAt = now.Add(-60 * 24 * time.Hour)
	ap := pairAgent(t, s, activePair.AgentID)
	s.pairings[ap.PairingCode].ExpiresAt = now.Add(time.Hour)

	exactPair := enroll("exactPairExpiry")
	s.agents[exactPair.AgentID].ExpiresAt = now.Add(-60 * 24 * time.Hour)
	ep := pairAgent(t, s, exactPair.AgentID)
	s.pairings[ep.PairingCode].ExpiresAt = now

	// 6. Zero ExpiresAt never pruned.
	zeroExp := enroll("zeroExpiry")
	s.agents[zeroExp.AgentID].ExpiresAt = time.Time{}

	// 7. Previous-token recovery window protects a freshly expired agent.
	recWindow := enroll("recoveryWindow")
	s.agents[recWindow.AgentID].ExpiresAt = now.Add(-30 * 24 * time.Hour)
	s.agents[recWindow.AgentID].PreviousToken = "prev-token"
	s.agents[recWindow.AgentID].PreviousTokenExpiresAt = now.Add(5 * time.Minute)

	removed, err := s.PruneExpiredAgents(now, grace)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	if _, err := s.GetAgent(eligible.AgentID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("eligible agent still present: %v", err)
	}
	if _, ok := s.pairings[leftover.PairingCode]; ok {
		t.Fatal("leftover pairing of removed agent was not cleaned up")
	}
	protected := []*AgentRecord{online, boundary, within, withClient, inactiveClient, activePair, exactPair, zeroExp, recWindow}
	for _, a := range protected {
		if _, err := s.GetAgent(a.AgentID); err != nil {
			t.Fatalf("protected agent %s was removed: %v", a.ServerName, err)
		}
	}
	if rec, _ := s.GetAgent(online.AgentID); !rec.Online {
		t.Fatal("online flag changed")
	}

	// Advance conditions past grace, expiry and recovery windows to make four more eligible.
	s.agents[boundary.AgentID].ExpiresAt = now.Add(-grace - time.Second)
	s.agents[within.AgentID].ExpiresAt = now.Add(-grace - time.Second)
	delete(s.pairings, ap.PairingCode)
	delete(s.pairings, ep.PairingCode)
	s.agents[recWindow.AgentID].PreviousTokenExpiresAt = now.Add(-time.Minute)

	removed, err = s.PruneExpiredAgents(now, grace)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 5 {
		t.Fatalf("second pass removed = %d, want 5", removed)
	}
	if _, err := s.GetAgent(inactiveClient.AgentID); err != nil {
		t.Fatal("agent with inactive client row should still be protected")
	}
	if err := s.RevokeClient(ic.Token); err != nil {
		t.Fatal(err)
	}
	if removed, err = s.PruneExpiredAgents(now, grace); err != nil || removed != 1 {
		t.Fatalf("after revoking last client: removed=%d err=%v", removed, err)
	}
	if _, err := s.GetAgent(inactiveClient.AgentID); !errors.Is(err, ErrNotFound) {
		t.Fatal("agent should be removed after its last client is revoked")
	}
	// Online, zero-ExpiresAt, and still-client-backed agents remain.
	for _, a := range []*AgentRecord{online, withClient, zeroExp} {
		if _, err := s.GetAgent(a.AgentID); err != nil {
			t.Fatalf("agent %s should remain: %v", a.ServerName, err)
		}
	}
}

func TestPruneExpiredAgentsGraceAndClaimedPairingSemantics(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	s, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Negative grace is clamped to zero: never prune an agent not yet past expiry.
	notExpired := enrollTestAgent(t, s, "not-expired")
	s.agents[notExpired.AgentID].ExpiresAt = now.Add(time.Minute)
	if removed, err := s.PruneExpiredAgents(now, -time.Minute); err != nil || removed != 0 {
		t.Fatalf("negative grace pruned non-expired agent: removed=%d err=%v", removed, err)
	}
	if _, err := s.GetAgent(notExpired.AgentID); err != nil {
		t.Fatal("not-expired agent was removed under negative grace")
	}

	// Custom 48h grace and negative grace clamping to zero for expired agent.
	freshExpired := enrollTestAgent(t, s, "fresh-expired")
	s.agents[freshExpired.AgentID].ExpiresAt = now.Add(-30 * time.Minute)
	removed, err := s.PruneExpiredAgents(now, -time.Hour)
	if err != nil || removed != 1 {
		t.Fatalf("expired agent with negative grace should prune at grace=0: removed=%d err=%v", removed, err)
	}

	// Keep notExpired untouched and check 48h window boundary with two new agents.
	within48 := enrollTestAgent(t, s, "within-48")
	s.agents[within48.AgentID].ExpiresAt = now.Add(-47 * time.Hour)
	past48 := enrollTestAgent(t, s, "past-48")
	s.agents[past48.AgentID].ExpiresAt = now.Add(-50 * time.Hour)
	// Claimed pairing (leftover after client revoke) neither counts as active nor survives its agent.
	cp := pairAgent(t, s, past48.AgentID)
	claimed, _, err := s.ClaimPairing(cp.PairingCode, "web", "browser")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeClient(claimed.Token); err != nil {
		t.Fatal(err)
	}
	removed, err = s.PruneExpiredAgents(now, 48*time.Hour)
	if err != nil || removed != 1 {
		t.Fatalf("48h grace prune: removed=%d err=%v", removed, err)
	}
	if _, err := s.GetAgent(past48.AgentID); !errors.Is(err, ErrNotFound) {
		t.Fatal("50h-expired agent should be pruned at 48h grace")
	}
	if _, ok := s.pairings[cp.PairingCode]; ok {
		t.Fatal("claimed leftover pairing of removed agent should be deleted")
	}
	for _, a := range []*AgentRecord{within48, notExpired} {
		if _, err := s.GetAgent(a.AgentID); err != nil {
			t.Fatalf("agent should be kept: %v", err)
		}
	}
}

func TestPruneExpiredAgentsPersistsAtomicallyAndHonorsWriteErrors(t *testing.T) {
	now := time.Now().UTC()
	grace := 48 * time.Hour
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	stale := enrollTestAgent(t, s, "stale")
	keep := enrollTestAgent(t, s, "keep")
	s.agents[stale.AgentID].ExpiresAt = now.Add(-10 * 24 * time.Hour)
	s.agents[keep.AgentID].ExpiresAt = now.Add(-10 * 24 * time.Hour)
	keepPair := pairAgent(t, s, keep.AgentID) // active pairing protects keep
	if err := s.persistShapeLocked(persistShape{Agents: s.agents, Clients: s.clients, Pairings: s.pairings}); err != nil {
		t.Fatal(err)
	}

	realPath := s.path
	s.path = filepath.Join(t.TempDir(), "nonexistent-subdir", "state.json")
	removed, err := s.PruneExpiredAgents(now, grace)
	if err == nil || removed != 0 {
		t.Fatalf("expected persistence failure, got removed=%d err=%v", removed, err)
	}
	if _, err := s.GetAgent(stale.AgentID); err != nil {
		t.Fatal("failed persistence removed stale agent from memory")
	}
	s.path = realPath

	removed, err = s.PruneExpiredAgents(now, grace)
	if err != nil || removed != 1 {
		t.Fatalf("prune: removed=%d err=%v", removed, err)
	}
	// No-op prune performs no write and succeeds even if the path became unwritable.
	s.path = filepath.Join(t.TempDir(), "missing", "state.json")
	if removed, err = s.PruneExpiredAgents(now, grace); err != nil || removed != 0 {
		t.Fatalf("no-op prune should not touch disk: removed=%d err=%v", removed, err)
	}

	reopened, err := Open(realPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.GetAgent(stale.AgentID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale agent survived reload: %v", err)
	}
	if _, err := reopened.GetAgent(keep.AgentID); err != nil {
		t.Fatalf("kept agent missing after reload: %v", err)
	}
	if _, err := reopened.PairingStatus(keep.AgentID, keepPair.PairingCode); err != nil {
		t.Fatalf("kept agent pairing lost after reload: %v", err)
	}
}

func TestStoreClientListAndRevokeContracts(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	a := enrollTestAgent(t, s, "clients")
	b := enrollTestAgent(t, s, "other")
	if err := s.RevokeClient(""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("empty token revoke: %v", err)
	}

	var ids []string
	var tokens []string
	for i := 0; i < 4; i++ {
		p := pairAgent(t, s, a.AgentID)
		// Documented contract: offline agents' unexpired pairings (even past agent token ExpiresAt) are claimable.
		s.SetAgentOnline(a.AgentID, false)
		s.agents[a.AgentID].ExpiresAt = time.Now().Add(-time.Hour)
		c, _, err := s.ClaimPairing(strings.ReplaceAll(strings.ToLower(p.ManualPairingCode), "-", ""), "web", "browser")
		if err != nil {
			t.Fatalf("claim by normalized manual code on offline/expired-token agent: %v", err)
		}
		ids = append(ids, c.ClientID)
		tokens = append(tokens, c.Token)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.clients[ids[0]].CreatedAt = base.Add(time.Second)
	s.clients[ids[1]].CreatedAt = base
	s.clients[ids[2]].CreatedAt = base
	s.clients[ids[3]].CreatedAt = base.Add(-time.Second)

	wantTie := []string{ids[1], ids[2]}
	if wantTie[0] > wantTie[1] {
		wantTie[0], wantTie[1] = wantTie[1], wantTie[0]
	}
	for range 20 {
		got := s.ListClients(a.AgentID)
		if len(got) != 4 {
			t.Fatalf("ListClients len = %d", len(got))
		}
		if got[0].ClientID != ids[3] || got[1].ClientID != wantTie[0] || got[2].ClientID != wantTie[1] || got[3].ClientID != ids[0] {
			t.Fatalf("ListClients order = [%s %s %s %s]", got[0].ClientID, got[1].ClientID, got[2].ClientID, got[3].ClientID)
		}
		for _, row := range got {
			if row.Token != "" {
				t.Fatal("ListClients leaked token")
			}
		}
	}

	pb := pairAgent(t, s, b.AgentID)
	cb, _, err := s.ClaimPairing(pb.PairingCode, "other", "browser")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeClient(tokens[0]); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeClient(tokens[0]); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("second revoke of same token: %v", err)
	}
	if _, err := s.AuthenticateClient(tokens[0]); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked token still authenticates: %v", err)
	}
	if _, err := s.AuthenticateClient(cb.Token); err != nil {
		t.Fatal("revoking one client affected another agent's client")
	}
	if len(s.ListClients(a.AgentID)) != 3 {
		t.Fatal("revoked client still listed")
	}
	if _, err := s.GetAgent(a.AgentID); err != nil {
		t.Fatal("RevokeClient must not delete the owning agent")
	}
}
