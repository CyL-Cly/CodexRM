package codexrm

import (
	"context"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/agyquota"
)

type quotaFlight struct {
	done     chan struct{}
	snapshot agyquota.Snapshot
	err      error
}

func (s *appServer) readQuota() (agyquota.Snapshot, error) {
	if s.backend.Quota == nil {
		return agyquota.Snapshot{}, agyquota.ErrUnavailable
	}
	s.quotaMu.Lock()
	if active := s.quotaFlight; active != nil {
		s.quotaMu.Unlock()
		// A reconnect or another client can reuse the refresh already in flight.
		<-active.done
		return active.snapshot, active.err
	}
	active := &quotaFlight{done: make(chan struct{})}
	s.quotaFlight = active
	s.quotaMu.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, agyquota.QueryTimeout+4*time.Second)
	defer cancel()
	active.snapshot, active.err = s.backend.Quota(ctx)
	s.quotaMu.Lock()
	s.quotaFlight = nil
	close(active.done)
	s.quotaMu.Unlock()
	return active.snapshot, active.err
}
