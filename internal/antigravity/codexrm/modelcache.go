package codexrm

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agymodels"
)

const (
	modelRefreshInterval = 12 * time.Hour
	modelRetryInterval   = 5 * time.Minute
)

type modelSnapshot struct {
	FetchedAt time.Time      `json:"fetchedAt"`
	State     acp.ModelState `json:"state"`
}

type modelCache struct {
	mu       sync.RWMutex
	snapshot modelSnapshot
	first    chan struct{}
	path     string
}

func newModelCache(ctx context.Context, workspace string, read agymodels.Reader) *modelCache {
	c := &modelCache{first: make(chan struct{}), path: filepath.Join(workspace, ".codexrm-model-catalog.json")}
	c.snapshot = loadModelSnapshot(c.path, time.Now())
	if read == nil {
		close(c.first)
	} else {
		go c.run(ctx, read)
	}
	return c
}

func loadModelSnapshot(path string, now time.Time) modelSnapshot {
	f, err := os.Open(path)
	if err != nil {
		return modelSnapshot{}
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, agymodels.MaxOutput+1))
	var snapshot modelSnapshot
	if err != nil || len(raw) > agymodels.MaxOutput || json.Unmarshal(raw, &snapshot) != nil || snapshot.FetchedAt.IsZero() || len(snapshot.State.Choices) == 0 {
		return modelSnapshot{}
	}
	if snapshot.FetchedAt.After(now) {
		// A clock change must not indefinitely suppress the next refresh.
		snapshot.FetchedAt = time.Time{}
	}
	return snapshot
}

func (c *modelCache) get(ctx context.Context) (acp.ModelState, error) {
	c.mu.RLock()
	state := c.snapshot.State
	c.mu.RUnlock()
	if len(state.Choices) != 0 {
		return state, nil
	}
	select {
	case <-ctx.Done():
		return acp.ModelState{}, ctx.Err()
	case <-c.first:
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.snapshot.State.Choices) == 0 {
		return acp.ModelState{}, agymodels.ErrUnavailable
	}
	return c.snapshot.State, nil
}

func (c *modelCache) run(ctx context.Context, read agymodels.Reader) {
	delay := time.Until(c.snapshot.FetchedAt.Add(modelRefreshInterval))
	first := true
	if delay > 0 {
		close(c.first)
		first = false
	}
	for ctx.Err() == nil {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = c.refresh(ctx, read)
		if first {
			close(c.first)
			first = false
		}
	}
}

func (c *modelCache) refresh(ctx context.Context, read agymodels.Reader) time.Duration {
	query, cancel := context.WithTimeout(ctx, agymodels.Timeout)
	defer cancel()
	state, err := read(query)
	if err != nil || len(state.Choices) == 0 {
		if ctx.Err() == nil {
			log.Print("Antigravity model refresh failed; retaining last successful catalog")
		}
		return modelRetryInterval
	}
	snapshot := modelSnapshot{FetchedAt: time.Now().UTC(), State: state}
	c.mu.Lock()
	c.snapshot = snapshot
	c.mu.Unlock()
	if err := writeModelSnapshot(c.path, snapshot); err != nil {
		log.Print("Antigravity model cache could not be persisted")
	}
	return time.Until(snapshot.FetchedAt.Add(modelRefreshInterval))
}

func writeModelSnapshot(path string, snapshot modelSnapshot) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".codexrm-model-catalog-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(snapshot)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
