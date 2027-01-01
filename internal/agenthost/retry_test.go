package agenthost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/agent"
	"github.com/CyL-Cly/CodexRM/internal/clientconfig"
	"github.com/CyL-Cly/CodexRM/server"
)

func TestConnectionRetryTrackerScheduleDedupReminderAndRecovery(t *testing.T) {
	base := time.Date(2026, 11, 26, 20, 45, 0, 0, time.UTC)
	var tr connectionRetryTracker
	key := "Post \"https://relay.invalid/api/v1/agent/enroll\": dial tcp: lookup relay.invalid: no such host"

	wantDelays := []time.Duration{3, 3, 6, 12, 20, 30, 30, 30, 30, 30, 30, 30}
	now := base
	type emitRecord struct {
		attempt        int
		emit, reminder bool
	}
	var records []emitRecord
	for i := 1; i <= len(wantDelays); i++ {
		delay, emit, reminder := tr.recordFailure(key, now)
		if delay != wantDelays[i-1]*time.Second {
			t.Fatalf("failure %d delay = %v, want %v", i, delay, wantDelays[i-1]*time.Second)
		}
		records = append(records, emitRecord{i, emit, reminder})
		now = now.Add(delay)
	}
	// With backoff advancing 3,3,6,12,20,30...s from base:
	// f1 t=0 logged; f2..f5 suppressed (t=3,6,12,24); f6 at t=44 reaches sinceLog=5 -> reminder.
	// f6 sleeps 30 -> t=74 (f7 sinceLog=1, 30s <60 -> suppress); f8 at t=104 (60s since lastLog) -> time reminder.
	// After f8, every two 30s sleeps reaches 60s -> reminders at f10 (t=164) and f12 (t=224).
	expected := map[int][2]bool{1: {true, false}, 6: {true, true}, 8: {true, true}, 10: {true, true}, 12: {true, true}}
	for _, r := range records {
		want := expected[r.attempt] // zero value {false, false} for suppressed attempts
		if r.emit != want[0] || r.reminder != want[1] {
			t.Fatalf("attempt %d emit=%v reminder=%v, want emit=%v reminder=%v", r.attempt, r.emit, r.reminder, want[0], want[1])
		}
	}

	line, ok := tr.recovered()
	if !ok || line != "recovered after 12 failed attempts (7 duplicate errors suppressed)" {
		t.Fatalf("unexpected recovery message: %q ok=%v", line, ok)
	}
	if _, ok := tr.recovered(); ok {
		t.Fatal("second recovered() call must not repeat recovery")
	}
	// After recovery both backoff and dedup state reset.
	delay, emit, reminder := tr.recordFailure(key, now.Add(time.Hour))
	if delay != 3*time.Second || !emit || reminder {
		t.Fatalf("after recovery failure: delay=%v emit=%v reminder=%v", delay, emit, reminder)
	}
}

func TestConnectionRetryTrackerErrorChangeAndSingleRecovery(t *testing.T) {
	now := time.Unix(1000, 0)
	var tr connectionRetryTracker

	if _, emit, _ := tr.recordFailure("err A", now); !emit {
		t.Fatal("first error not emitted")
	}
	if _, emit, _ := tr.recordFailure("err A", now.Add(time.Second)); emit {
		t.Fatal("immediate identical repeat emitted")
	}
	if _, emit, reminder := tr.recordFailure("err B", now.Add(2*time.Second)); !emit || reminder {
		t.Fatalf("changed error must log immediately as non-reminder: emit=%v reminder=%v", emit, reminder)
	}
	if _, emit, _ := tr.recordFailure("err B", now.Add(3*time.Second)); emit {
		t.Fatal("identical repeat of new key emitted")
	}
	// 60s elapsed since last log (logged at t=2s, now t=62s) triggers time-based reminder.
	delay, emit, reminder := tr.recordFailure("err B", now.Add(62*time.Second))
	if !emit || !reminder {
		t.Fatalf("60s reminder not emitted: emit=%v reminder=%v", emit, reminder)
	}
	// Five recordFailure calls so far: delays 3, 3, 6, 12, then 20s on failure 5.
	if delay != 20*time.Second {
		t.Fatalf("failure 5 delay = %v, want 20s", delay)
	}

	tr.reset()
	if _, emit, _ := tr.recordFailure("solo", now); !emit {
		t.Fatal("solo failure not logged")
	}
	line, ok := tr.recovered()
	if !ok || !strings.Contains(line, "recovered after 1 failed attempt") || strings.Contains(line, "attempts") || strings.Contains(line, "suppressed") {
		t.Fatalf("singular recovery message = %q ok=%v", line, ok)
	}
}

func TestConnectionRetryLoopPureWithFakeClock(t *testing.T) {
	t.Run("fake clock progression onRetry UTC and dedup logs", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		base := time.Date(2026, 11, 26, 20, 45, 48, 0, time.UTC)
		current := base
		var sleeps []time.Duration
		var retryAts, onRetryNow []time.Time
		var logs []string

		loop := &connectionRetryLoop{
			label: "agent connection",
			now:   func() time.Time { return current },
			onRetry: func(_ error, nextRetryAt time.Time) {
				if nextRetryAt.Location() != time.UTC {
					t.Errorf("NextRetryAt location = %v, want UTC", nextRetryAt.Location())
				}
				onRetryNow = append(onRetryNow, current)
				retryAts = append(retryAts, nextRetryAt)
			},
			sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				current = current.Add(time.Second) // advance 1s per sleep so 5-attempt rule triggers well before 60s
				if len(sleeps) == 11 {
					cancel()
					return context.Canceled
				}
				return nil
			},
			logf: func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			},
		}
		loop.run(ctx, func(context.Context) error { return errors.New("enroll failed: HTTP 503") })

		wantSleeps := []time.Duration{3, 3, 6, 12, 20, 30, 30, 30, 30, 30, 30}
		for i, want := range wantSleeps {
			if sleeps[i] != want*time.Second {
				t.Fatalf("sleeps[%d] = %v, want %v", i, sleeps[i], want*time.Second)
			}
			if wantAt := onRetryNow[i].Add(sleeps[i]); !retryAts[i].Equal(wantAt) {
				t.Fatalf("retryAts[%d] = %v, want %v", i, retryAts[i], wantAt)
			}
		}
		if !onRetryNow[0].Equal(base) {
			t.Fatalf("first onRetry clock = %v, want %v", onRetryNow[0], base)
		}
		if len(logs) != 3 {
			t.Fatalf("expected 3 logs (initial + reminders at attempts 6 and 11), got %d: %v", len(logs), logs)
		}
		if strings.Contains(logs[0], "still failing") || !strings.Contains(logs[0], "agent connection: enroll failed: HTTP 503") {
			t.Fatalf("unexpected first log: %q", logs[0])
		}
		if !strings.Contains(logs[1], "still failing after 6 attempts") || !strings.Contains(logs[2], "still failing after 11 attempts") {
			t.Fatalf("unexpected reminder logs: %v", logs)
		}
	})

	t.Run("healthy resets backoff and emits recovery", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		current := time.Unix(5000, 0)
		var sleeps []time.Duration
		var logs []string
		attempts := 0

		loop := &connectionRetryLoop{
			label: "WeChat relay",
			now:   func() time.Time { current = current.Add(time.Second); return current },
			sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
			logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		}
		loop.run(ctx, func(context.Context) error {
			attempts++
			if attempts == 4 {
				loop.healthy() // simulated Config.OnReady reconnect
			}
			if attempts == 5 {
				cancel()
				return context.Canceled
			}
			return errors.New("dial relay: connection refused")
		})
		// Failures 1..3 sleep 3,3,6s. Attempt 4 recovers then fails again -> reset to 3s sleep.
		want := []time.Duration{3 * time.Second, 3 * time.Second, 6 * time.Second, 3 * time.Second}
		if fmt.Sprint(sleeps) != fmt.Sprint(want) {
			t.Fatalf("sleeps = %v, want %v", sleeps, want)
		}
		// Logs: attempt 1 plain, attempt 4 recovery + new failure plain = 3 lines total.
		if len(logs) != 3 {
			t.Fatalf("logs = %v, want 3 entries", logs)
		}
		if !strings.Contains(logs[1], "WeChat relay: recovered after 3 failed attempts (2 duplicate errors suppressed)") {
			t.Fatalf("unexpected recovery log: %q", logs[1])
		}
		if !strings.Contains(logs[2], "WeChat relay: dial relay: connection refused") {
			t.Fatalf("first failure after recovery should log immediately: %q", logs[2])
		}
	})

	t.Run("unexpected nil return backs off instead of spinning", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		count := 0
		loop := &connectionRetryLoop{
			label: "agent connection",
			sleep: func(_ context.Context, _ time.Duration) error {
				count++
				cancel()
				return context.Canceled
			},
			logf: func(string, ...any) {},
		}
		loop.run(ctx, func(context.Context) error { return nil })
		if count != 1 {
			t.Fatalf("sleep calls = %d, want 1", count)
		}
	})

	t.Run("real timer sleep wakes immediately on context cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		notified := make(chan struct{}, 1)
		done := make(chan struct{})
		loop := &connectionRetryLoop{
			label: "agent connection",
			onRetry: func(error, time.Time) {
				select {
				case notified <- struct{}{}:
				default:
				}
			},
			logf: func(string, ...any) {},
		}
		go func() {
			defer close(done)
			loop.run(ctx, func(context.Context) error { return errors.New("dns failure") })
		}()
		select {
		case <-notified:
		case <-time.After(2 * time.Second):
			t.Fatal("loop did not reach first retry")
		}
		start := time.Now()
		cancel()
		select {
		case <-done:
		case <-time.After(1 * time.Second):
			t.Fatal("run loop did not wake promptly on ctx cancellation")
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("cancellation took %v, want <500ms", elapsed)
		}
	})
}

func newFailingOrRelayServer(t *testing.T, healthy *atomic.Bool) *httptest.Server {
	t.Helper()
	s, err := server.New(server.Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	h := s.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			// Agent.Run retries 5xx internally. A rejected request reaches
			// the host retry loop and its injected clock.
			http.Error(w, "enrollment rejected for test", http.StatusBadRequest)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestRunConnectionBackoffNextRetryAtDedupRecoveryAndReconfigure(t *testing.T) {
	var healthy atomic.Bool
	ts := newFailingOrRelayServer(t, &healthy)

	base := agent.Config{Mock: true, Cwd: t.TempDir(), DataDir: t.TempDir()}
	var recoveryViaOnReady []string
	h, err := New(filepath.Join(t.TempDir(), "connection.json"), "", clientconfig.Connection{Server: ts.URL}, base)
	if err != nil {
		t.Fatal(err)
	}

	var state struct {
		sync.Mutex
		current   time.Time
		delays    []time.Duration
		nextRetry []*time.Time
		states    []agent.ConnectionState
		errors    []string
		logs      []string
	}
	state.current = time.Date(2026, 11, 26, 20, 45, 48, 0, time.UTC)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h.retryNow = func() time.Time {
		state.Lock()
		defer state.Unlock()
		return state.current
	}
	h.retryLogf = func(format string, args ...any) {
		state.Lock()
		state.logs = append(state.logs, fmt.Sprintf(format, args...))
		state.Unlock()
	}
	h.retrySleep = func(_ context.Context, d time.Duration) error {
		state.Lock()
		defer state.Unlock()
		// Verify Status() reflects this host-level backoff accurately, not the exited agent's Connecting snapshot.
		st := h.Status()
		state.states = append(state.states, st.State)
		state.errors = append(state.errors, st.Error)
		state.delays = append(state.delays, d)
		if st.NextRetryAt == nil {
			state.nextRetry = append(state.nextRetry, nil)
		} else {
			cp := *st.NextRetryAt
			state.nextRetry = append(state.nextRetry, &cp)
		}
		if len(state.delays) == 6 {
			// Relay recovers after 6 failed attempts (3s,3s,6s,12s,20s,30s backoff).
			healthy.Store(true)
		}
		state.current = state.current.Add(time.Second)
		return nil
	}
	h.base.OnReady = func() {
		// On healthy reconnect cancel host run so test terminates cleanly.
		recoveryViaOnReady = append(recoveryViaOnReady, "fired")
		cancel()
	}

	h.runConnection(ctx, h.config, h.version)

	state.Lock()
	defer state.Unlock()
	wantDelays := []time.Duration{3, 3, 6, 12, 20, 30}
	if len(state.delays) != len(wantDelays) {
		t.Fatalf("delays = %v, want %v (no retry sleep should occur after recovery)", state.delays, wantDelays)
	}
	for i, d := range state.delays {
		if d != wantDelays[i]*time.Second {
			t.Fatalf("delays[%d] = %v, want %v", i, d, wantDelays[i]*time.Second)
		}
		if state.states[i] != agent.Retrying {
			t.Fatalf("status[%d] state = %q, want Retrying", i, state.states[i])
		}
		if state.errors[i] == "" {
			t.Fatalf("status[%d] error is empty", i)
		}
		if state.nextRetry[i] == nil {
			t.Fatalf("status[%d] NextRetryAt is nil during backoff", i)
		}
	}
	// Verify NextRetryAt matches exact expected retryAt per attempt (base + cumulative 1s fake-clock advances + d).
	acc := time.Duration(0)
	for i, d := range state.delays {
		wantAt := time.Date(2026, 11, 26, 20, 45, 48, 0, time.UTC).Add(acc).Add(d)
		if !state.nextRetry[i].Equal(wantAt) {
			t.Fatalf("NextRetryAt[%d] = %v, want %v", i, *state.nextRetry[i], wantAt)
		}
		acc += time.Second
	}
	if len(recoveryViaOnReady) == 0 {
		t.Fatal("OnReady hook was not called on recovery")
	}

	plainLogs, reminders, recoveries := 0, 0, 0
	for _, l := range state.logs {
		switch {
		case strings.Contains(l, "recovered after 6 failed attempts"):
			recoveries++
		case strings.Contains(l, "still failing after 6 attempts"):
			reminders++
		case strings.Contains(l, "agent connection: ") && strings.Contains(l, "400"):
			plainLogs++
		default:
			t.Errorf("unexpected log line: %q", l)
		}
	}
	if plainLogs != 1 || reminders != 1 || recoveries != 1 {
		t.Fatalf("plain=%d reminders=%d recoveries=%d; logs=%v", plainLogs, reminders, recoveries, state.logs)
	}
}

func TestRunConnectionRealTimerCancelAndReconfigureResets(t *testing.T) {
	t.Run("real 3s timer cancelled immediately", func(t *testing.T) {
		var healthy atomic.Bool // stays false: enrollment is always rejected
		ts := newFailingOrRelayServer(t, &healthy)
		base := agent.Config{Mock: true, Cwd: t.TempDir(), DataDir: t.TempDir()}
		h, err := New(filepath.Join(t.TempDir(), "connection.json"), "", clientconfig.Connection{Server: ts.URL}, base)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		firstLog := make(chan struct{}, 1)
		var mu sync.Mutex
		logCount := 0
		h.retryLogf = func(string, ...any) {
			mu.Lock()
			logCount++
			mu.Unlock()
			select {
			case firstLog <- struct{}{}:
			default:
			}
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.runConnection(ctx, h.config, h.version)
		}()
		select {
		case <-firstLog:
		case <-time.After(5 * time.Second):
			t.Fatal("runConnection did not log first enrollment failure")
		}
		// Give a brief window to confirm it does NOT log repeatedly within 3s window (dedup) — short 50ms sanity check.
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		beforeCancelCount := logCount
		mu.Unlock()
		if beforeCancelCount != 1 {
			t.Fatalf("expected 1 deduplicated log before first retry, got %d", beforeCancelCount)
		}
		start := time.Now()
		cancel()
		select {
		case <-done:
		case <-time.After(1 * time.Second):
			t.Fatal("runConnection did not stop promptly on cancel")
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("stop took %v, want <500ms", elapsed)
		}
	})

	t.Run("user reconfiguration bumps version and resets backoff and dedup", func(t *testing.T) {
		var healthy atomic.Bool
		ts := newFailingOrRelayServer(t, &healthy)
		base := agent.Config{Mock: true, Cwd: t.TempDir(), DataDir: t.TempDir()}
		h, err := New(filepath.Join(t.TempDir(), "connection.json"), "", clientconfig.Connection{Server: ts.URL}, base)
		if err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		h.version = 7 // simulate setEndpoint increment from earlier generations
		h.mu.Unlock()
		// Stale generation 6 must stop immediately without logging or sleeping.
		h.retryLogf = func(string, ...any) { t.Error("stale generation logged an error") }
		staleSlept := false
		h.retrySleep = func(context.Context, time.Duration) error { staleSlept = true; return nil }
		h.runConnection(context.Background(), h.config, 6)
		if staleSlept {
			t.Fatal("stale generation entered retry backoff")
		}
		h.mu.Lock()
		if h.lastError != "" {
			t.Fatalf("stale generation modified lastError: %q", h.lastError)
		}
		h.mu.Unlock()

		runGeneration := func(ctx context.Context, version uint64, stopAfter int) ([]time.Duration, []string) {
			var delays []time.Duration
			var logs []string
			h.retrySleep = func(_ context.Context, d time.Duration) error {
				delays = append(delays, d)
				if len(delays) >= stopAfter {
					return context.Canceled
				}
				return nil
			}
			h.retryLogf = func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			}
			h.runConnection(ctx, h.config, version)
			return delays, logs
		}

		ctx1, cancel1 := context.WithTimeout(context.Background(), 10*time.Second)
		d1, l1 := runGeneration(ctx1, 7, 3)
		cancel1()
		if fmt.Sprint(d1) != fmt.Sprint([]time.Duration{3 * time.Second, 3 * time.Second, 6 * time.Second}) {
			t.Fatalf("gen7 delays = %v", d1)
		}
		if len(l1) != 1 {
			t.Fatalf("gen7 should dedup identical errors to 1 log, got %v", l1)
		}
		// Simulate setEndpoint's status reset + version bump + fresh generation.
		h.mu.Lock()
		h.version++
		h.lastError = ""
		h.connectionState = agent.Connecting
		h.nextRetryAt = nil
		h.generationCancel = nil
		h.mu.Unlock()

		ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel2()
		d2, l2 := runGeneration(ctx2, 8, 1)
		cancel2()
		if fmt.Sprint(d2) != fmt.Sprint([]time.Duration{3 * time.Second}) {
			t.Fatalf("gen8 backoff did not reset to 3s: %v", d2)
		}
		if len(l2) != 1 {
			t.Fatalf("gen8 dedup did not reset (expected 1 fresh log): %v", l2)
		}
	})
}

func TestRunWXConnectionBackoffDedupRecoveryAndIsolation(t *testing.T) {
	t.Run("wx backoff dedup recovery without touching main status", func(t *testing.T) {
		var healthy atomic.Bool
		ts := newFailingOrRelayServer(t, &healthy)
		base := agent.Config{Mock: true, Cwd: t.TempDir(), DataDir: t.TempDir()}
		h, err := New(filepath.Join(t.TempDir(), "connection.json"), "", clientconfig.Connection{Server: ts.URL}, base)
		if err != nil {
			t.Fatal(err)
		}
		// Seed main connection status markers that WX retries must never overwrite.
		h.mu.Lock()
		mainRetry := time.Date(2026, 11, 26, 22, 0, 0, 0, time.UTC)
		h.connectionState = agent.Connected
		h.lastError = ""
		h.nextRetryAt = &mainRetry
		h.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var delays []time.Duration
		var logs []string
		current := time.Unix(10_000, 0)
		h.retryNow = func() time.Time { return current }
		h.retryLogf = func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		}
		h.retrySleep = func(_ context.Context, d time.Duration) error {
			delays = append(delays, d)
			if len(delays) == 4 {
				healthy.Store(true)
			}
			current = current.Add(time.Second)
			return nil
		}
		h.base.OnReady = func() { cancel() }

		h.runWXConnection(ctx, h.version, ts.URL, "wx-enroll-key")

		want := []time.Duration{3 * time.Second, 3 * time.Second, 6 * time.Second, 12 * time.Second}
		if fmt.Sprint(delays) != fmt.Sprint(want) {
			t.Fatalf("wx delays = %v, want %v", delays, want)
		}
		if len(logs) != 2 {
			t.Fatalf("wx logs = %v, want 2 (first failure + recovery)", logs)
		}
		if !strings.HasPrefix(logs[0], "WeChat relay: ") || strings.Contains(logs[0], "still failing") {
			t.Fatalf("unexpected first wx log: %q", logs[0])
		}
		if !strings.Contains(logs[1], "WeChat relay: recovered after 4 failed attempts") {
			t.Fatalf("unexpected wx recovery log: %q", logs[1])
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.connectionState != agent.Connected || h.lastError != "" || h.nextRetryAt == nil || !h.nextRetryAt.Equal(mainRetry) {
			t.Fatalf("main status fields touched by wx retry: state=%v err=%q next=%v", h.connectionState, h.lastError, h.nextRetryAt)
		}
		if h.wxActive != nil {
			t.Fatal("wxActive not cleaned after runWXConnection exit")
		}
	})

	t.Run("wx real timer cancel wakes immediately", func(t *testing.T) {
		var healthy atomic.Bool
		ts := newFailingOrRelayServer(t, &healthy)
		base := agent.Config{Mock: true, Cwd: t.TempDir(), DataDir: t.TempDir()}
		h, err := New(filepath.Join(t.TempDir(), "connection.json"), "", clientconfig.Connection{Server: ts.URL}, base)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		logged := make(chan struct{}, 1)
		h.retryLogf = func(string, ...any) {
			select {
			case logged <- struct{}{}:
			default:
			}
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.runWXConnection(ctx, h.version, ts.URL, "wx-key")
		}()
		select {
		case <-logged:
		case <-time.After(5 * time.Second):
			t.Fatal("wx connection did not log first failure")
		}
		start := time.Now()
		cancel()
		select {
		case <-done:
		case <-time.After(1 * time.Second):
			t.Fatal("wx connection did not wake immediately on cancel")
		}
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("wx cancel wake took too long: %v", time.Since(start))
		}
	})
}
