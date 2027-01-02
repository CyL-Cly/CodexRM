package remoteclient

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// pendingRevocation mirrors Android RevokeJob/RevocationQueueItem semantics:
// network error -> wait for network (retry later); 2xx or 401 -> done; other -> failed once.
type pendingRevocation struct {
	Server    string `json:"server"`
	Token     string `json:"token"`
	AddedAt   int64  `json:"addedAt"`
	Attempts  int    `json:"attempts"`
	NextTryAt int64  `json:"nextTryAt,omitempty"`
}

type revokeResult struct {
	Outcome string `json:"outcome"` // done, wait_for_network, failed
	Status  int    `json:"status,omitempty"`
}

func (s *Server) revocationsPath() string {
	return filepath.Join(s.stateDir, "pending-revocations.dat")
}

func (s *Server) loadRevocations() []pendingRevocation {
	raw, err := os.ReadFile(s.revocationsPath())
	if err != nil {
		return nil
	}
	plain, err := unprotectSecret(raw)
	if err != nil {
		return nil
	}
	var list []pendingRevocation
	if json.Unmarshal(plain, &list) != nil {
		return nil
	}
	return list
}

func (s *Server) saveRevocations(list []pendingRevocation) error {
	if list == nil {
		list = []pendingRevocation{}
	}
	plain, err := json.Marshal(list)
	if err != nil {
		return err
	}
	enc, err := protectSecret(plain)
	if err != nil {
		return err
	}
	return writeAtomic(s.revocationsPath(), enc, 0600)
}

func (s *Server) enqueueRevocation(server, token string) {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	token = strings.TrimSpace(token)
	if server == "" || token == "" {
		return
	}
	s.revMu.Lock()
	list := s.loadRevocations()
	found := false
	for _, item := range list {
		if item.Server == server && item.Token == token {
			found = true
			break
		}
	}
	if !found {
		list = append(list, pendingRevocation{Server: server, Token: token, AddedAt: nowMS()})
		_ = s.saveRevocations(list)
	}
	s.revMu.Unlock()
	s.kickRevocations()
}

func (s *Server) kickRevocations() {
	s.revMu.Lock()
	defer s.revMu.Unlock()
	select {
	case s.revWake <- struct{}{}:
	default:
	}
}

// executeRevoke performs POST /api/v1/client/revoke with Bearer token.
func executeRevoke(ctx context.Context, server, token string) revokeResult {
	cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, strings.TrimRight(server, "/")+"/api/v1/client/revoke", strings.NewReader("{}"))
	if err != nil {
		return revokeResult{Outcome: "failed"}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return revokeResult{Outcome: "wait_for_network"}
	}
	defer resp.Body.Close()
	if (resp.StatusCode >= 200 && resp.StatusCode < 300) || resp.StatusCode == http.StatusUnauthorized {
		return revokeResult{Outcome: "done", Status: resp.StatusCode}
	}
	return revokeResult{Outcome: "failed", Status: resp.StatusCode}
}

func (s *Server) processRevocations(ctx context.Context) {
	s.revMu.Lock()
	list := s.loadRevocations()
	s.revMu.Unlock()
	if len(list) == 0 {
		return
	}
	now := nowMS()
	var remaining []pendingRevocation
	changed := false
	for _, item := range list {
		if item.NextTryAt > now {
			remaining = append(remaining, item)
			continue
		}
		res := executeRevoke(ctx, item.Server, item.Token)
		changed = true
		switch res.Outcome {
		case "done":
			continue
		case "wait_for_network":
			item.Attempts++
			delaySec := 30 << min(item.Attempts-1, 3) // 30s, 60s, 120s, 240s cap
			if delaySec > 300 {
				delaySec = 300
			}
			item.NextTryAt = nowMS() + int64(delaySec)*1000
			remaining = append(remaining, item)
		default: // failed
			s.revMu.Lock()
			s.revocationFailed = true
			s.revMu.Unlock()
		}
	}
	if changed {
		s.revMu.Lock()
		_ = s.saveRevocations(remaining)
		s.revMu.Unlock()
	}
}

func (s *Server) revocationLoop(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.revWake:
			s.processRevocations(ctx)
		case <-t.C:
			s.processRevocations(ctx)
		}
	}
}

func (s *Server) consumeRevocationFailure() bool {
	s.revMu.Lock()
	defer s.revMu.Unlock()
	v := s.revocationFailed
	s.revocationFailed = false
	return v
}
