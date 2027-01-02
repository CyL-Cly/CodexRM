package remoteclient

import (
	"context"
	"encoding/json"
	"errors"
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

func (s *Server) readRevocations() ([]pendingRevocation, error) {
	raw, err := os.ReadFile(s.revocationsPath())
	if errors.Is(err, os.ErrNotExist) {
		return []pendingRevocation{}, nil
	}
	if err != nil {
		return nil, err
	}
	plain, err := unprotectSecret(raw)
	if err != nil {
		return nil, err
	}
	var list []pendingRevocation
	if err := json.Unmarshal(plain, &list); err != nil {
		return nil, err
	}
	if list == nil {
		list = []pendingRevocation{}
	}
	return list, nil
}

func (s *Server) loadRevocations() []pendingRevocation {
	list, _ := s.readRevocations()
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

func (s *Server) enqueueRevocation(server, secret string) error {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	secret = strings.TrimSpace(secret)
	if server == "" || secret == "" {
		err := errors.New("invalid revocation target")
		s.revMu.Lock()
		s.revocationFailed = true
		s.revMu.Unlock()
		return err
	}
	s.revMu.Lock()
	defer s.revMu.Unlock()
	list, err := s.readRevocations()
	if err != nil {
		s.revocationFailed = true
		return err
	}
	for _, item := range list {
		if item.Server == server && item.Token == secret {
			return nil
		}
	}
	list = append(list, pendingRevocation{Server: server, Token: secret, AddedAt: nowMS()})
	if err := s.saveRevocations(list); err != nil {
		s.revocationFailed = true
		return err
	}
	select {
	case s.revWake <- struct{}{}:
	default:
	}
	return nil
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
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return revokeResult{Outcome: "wait_for_network", Status: resp.StatusCode}
	}
	return revokeResult{Outcome: "failed", Status: resp.StatusCode}
}

func (s *Server) processRevocations(ctx context.Context) {
	s.revMu.Lock()
	snapshot, readErr := s.readRevocations()
	if readErr != nil {
		s.revocationFailed = true
		s.revMu.Unlock()
		return
	}
	snapshot = append([]pendingRevocation(nil), snapshot...)
	s.revMu.Unlock()
	if len(snapshot) == 0 {
		return
	}
	now := nowMS()
	type processed struct {
		item   pendingRevocation
		result revokeResult
	}
	results := map[string]processed{}
	for _, item := range snapshot {
		if item.NextTryAt > now {
			continue
		}
		res := executeRevoke(ctx, item.Server, item.Token)
		if res.Outcome == "wait_for_network" {
			item.Attempts++
			delay := 30 << min(item.Attempts-1, 3)
			if delay > 300 {
				delay = 300
			}
			item.NextTryAt = nowMS() + int64(delay)*1000
		}
		results[item.Server+"\x00"+item.Token] = processed{item: item, result: res}
	}
	if len(results) == 0 {
		return
	}
	s.revMu.Lock()
	latest, readErr := s.readRevocations()
	if readErr != nil {
		s.revocationFailed = true
		s.revMu.Unlock()
		return
	}
	merged := make([]pendingRevocation, 0, len(latest)+len(results))
	seen := map[string]bool{}
	for _, item := range latest {
		key := item.Server + "\x00" + item.Token
		if done, ok := results[key]; ok {
			seen[key] = true
			if done.result.Outcome == "done" {
				continue
			}
			if done.result.Outcome == "failed" {
				s.revocationFailed = true
				continue
			}
			item = done.item
		}
		merged = append(merged, item)
	}
	for key, done := range results {
		if seen[key] {
			continue
		}
		if done.result.Outcome == "done" {
			continue
		}
		if done.result.Outcome == "failed" {
			s.revocationFailed = true
			continue
		}
		merged = append(merged, done.item)
	}
	if err := s.saveRevocations(merged); err != nil {
		s.revocationFailed = true
	}
	s.revMu.Unlock()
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
