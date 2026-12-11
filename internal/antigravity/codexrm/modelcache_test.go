package codexrm

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
)

func fakeModelCatalog(context.Context) (acp.ModelState, error) {
	return (&fakeSession{}).Models(), nil
}

func TestModelCacheUsesOneProbeAndSurvivesRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	workspace := t.TempDir()
	var reads atomic.Int32
	release := make(chan struct{})
	c := newModelCache(ctx, workspace, func(context.Context) (acp.ModelState, error) {
		reads.Add(1)
		<-release
		return fakeModelCatalog(ctx)
	})
	var wg sync.WaitGroup
	for i := 0; i < 15; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			state, err := c.get(ctx)
			if err != nil || state.CurrentModel != "neon" || len(state.Choices) != 2 {
				t.Errorf("catalog=%v error=%v", state, err)
			}
		}()
	}
	close(release)
	wg.Wait()
	<-c.first // The persist operation must be complete before simulating restart.
	second := newModelCache(ctx, workspace, func(context.Context) (acp.ModelState, error) {
		reads.Add(1)
		return fakeModelCatalog(ctx)
	})
	<-second.first
	state, err := second.get(ctx)
	if err != nil || state.CurrentModel != "neon" || reads.Load() != 1 {
		t.Fatalf("restart: catalog=%v error=%v probes=%d", state, err, reads.Load())
	}
}

func TestModelCacheKeepsStaleSnapshotUntilBackgroundRefreshSucceeds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	workspace := t.TempDir()
	path := filepath.Join(workspace, ".codexrm-model-catalog.json")
	state, _ := fakeModelCatalog(ctx)
	state.CurrentModel = "carbon"
	stamp := time.Now().Add(-12*time.Hour - time.Second).UTC()
	if err := writeModelSnapshot(path, modelSnapshot{FetchedAt: stamp, State: state}); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	c := newModelCache(ctx, workspace, func(ctx context.Context) (acp.ModelState, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return acp.ModelState{}, ctx.Err()
		}
		return acp.ModelState{}, errors.New("offline")
	})
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("an expired cache did not refresh without a client request")
	}
	if got, err := c.get(ctx); err != nil || got.CurrentModel != "carbon" {
		t.Fatalf("could not read stale catalog during refresh: %v %v", got, err)
	}
	close(release)
	select {
	case <-c.first:
	case <-ctx.Done():
		t.Fatal("failed refresh never finished")
	}
	if got := loadModelSnapshot(path, time.Now()); !got.FetchedAt.Equal(stamp) || got.State.CurrentModel != "carbon" {
		t.Fatalf("failed refresh overwrote the cache: %v", got)
	}
	if delay := c.refresh(ctx, fakeModelCatalog); delay > 12*time.Hour || delay < 12*time.Hour-time.Second {
		t.Fatalf("wrong success refresh interval: %v", delay)
	}
	if got, err := c.get(ctx); err != nil || got.CurrentModel != "neon" {
		t.Fatalf("successful refresh did not replace the stale catalog: %v %v", got, err)
	}
}
