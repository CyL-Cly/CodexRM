package codexrm

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/agyquota"
	"github.com/CyL-Cly/CodexRM/server"
)

// Opt-in fixture for the isolated Android QA app, reachable via adb reverse.
// The ready file is private and contains a temporary invitation to a loopback relay.
func TestAndroidQuotaFixture(t *testing.T) {
	ready := os.Getenv("CODEXRM_TEST_ANDROID_READY")
	if ready == "" {
		t.Skip("set CODEXRM_TEST_ANDROID_READY to a private ready file")
	}
	relay, err := server.New(server.Config{DataDir: t.TempDir(), RequireSecureClients: true})
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(relay.Handler())
	defer func() { relay.Close(); h.Close() }()
	var refreshes atomic.Int32
	rm, err := newRuntime(t.TempDir(), h.URL, Backend{Start: fakeStart, ModelCatalog: fakeModelCatalog, Quota: func(ctx context.Context) (agyquota.Snapshot, error) {
		n := refreshes.Add(1)
		select {
		case <-ctx.Done():
			return agyquota.Snapshot{}, ctx.Err()
		case <-time.After(2500 * time.Millisecond):
		}
		remaining := float64(50+int(n)*5) / 100
		return agyquota.Snapshot{FetchedAt: time.Now().UTC(), Groups: []agyquota.Group{{Name: "Gemini", Buckets: []agyquota.Bucket{{Name: "Weekly", Window: "weekly", Remaining: &remaining}}}}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	stopped := make(chan struct{})
	go func() { defer close(stopped); rm.Run(ctx) }()
	defer func() { cancel(); <-stopped }()
	wait := time.NewTicker(30 * time.Millisecond)
	defer wait.Stop()
	for !rm.agent.Connected() {
		select {
		case <-wait.C:
		case <-ctx.Done():
			t.Fatal("fixture did not connect")
		}
	}
	instructions, err := PairingInstructions(ctx, rm.agent.StateDir(), h.URL)
	if err != nil {
		t.Fatal(err)
	}
	pair, _, _ := strings.Cut(strings.TrimPrefix(instructions, "Pairing code: "), "\n")
	data, err := json.Marshal(map[string]string{"url": h.URL, "pair": pair})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ready, data, 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(ready)
	for {
		select {
		case <-wait.C:
			if _, err := os.Stat(ready + ".done"); err == nil {
				if refreshes.Load() < 3 {
					t.Fatalf("only %d AGY quota refreshes", refreshes.Load())
				}
				return
			}
		case <-ctx.Done():
			t.Fatal("Android fixture timed out")
		}
	}
}
