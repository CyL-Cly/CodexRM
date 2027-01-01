//go:build android && cgo

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/CyL-Cly/CodexRM/p2p"
	"github.com/CyL-Cly/CodexRM/protocol"
)

func TestAndroidP2PFailureReasonDistinguishesCanceled(t *testing.T) {
	punch := p2p.AttemptReport{Stage: p2p.ConnPunching, Cause: "context canceled"}
	cases := []struct {
		name     string
		err      error
		report   p2p.AttemptReport
		canceled bool
		want     string
	}{
		{"punch canceled", context.Canceled, punch, false, "punch_canceled"},
		{"wrapped punch canceled", fmt.Errorf("udp: %w", context.Canceled), punch, false, "punch_canceled"},
		{"ctx canceled flag", errors.New("net closed"), punch, true, "punch_canceled"},
		{"before punching canceled", context.Canceled, p2p.AttemptReport{Stage: p2p.ConnExchanging}, false, "negotiate_canceled"},
		{"deadline no udp", context.DeadlineExceeded, p2p.AttemptReport{Stage: p2p.ConnPunching, Cause: "context deadline exceeded"}, false, "punch_no_udp"},
		{"passive deadline", context.DeadlineExceeded, p2p.AttemptReport{Stage: p2p.ConnPunching, Passive: true, Cause: "context deadline exceeded"}, false, "passive_timeout"},
		{"passive after punch", context.DeadlineExceeded, p2p.AttemptReport{Stage: p2p.ConnTransport, Passive: true}, false, "quic_handshake"},
		{"dual nat", p2p.ErrDualUnpredictableNAT, p2p.AttemptReport{Stage: p2p.ConnPunching}, false, protocol.P2PReasonDualUnpredictableNAT},
		{"no peer candidate", p2p.ErrNoPeerCandidate, p2p.AttemptReport{Stage: p2p.ConnExchanging}, false, "no_peer_candidate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := nativeConnectFailureReason(tc.err, tc.report, tc.canceled)
			if got != tc.want {
				t.Fatalf("nativeConnectFailureReason = %q, want %q", got, tc.want)
			}
			if sanitizeNativeReason(got) != got || len(got) > nativeReasonMaxLen {
				t.Fatalf("reason %q is not wire/log safe", got)
			}
		})
	}
}

func TestAndroidP2PAttemptLogUsesDetailOnceAndPrivacySafe(t *testing.T) {
	report := p2p.AttemptReport{
		Stage:       p2p.ConnPunching,
		Punch:       p2p.PunchCounts{Sent: 7, Received: 0, Rejected: 0},
		Cause:       "context deadline exceeded",
		Sockets:     2,
		Targets:     3,
		IPv4:        3,
		WriteErrors: 2,
	}
	msg := formatNativeAttemptLog("punch_no_udp", report, 321, "")
	for _, want := range []string{
		"reason=punch_no_udp ",
		"detail=" + report.Detail(),
		"stage=punching punch_tx=7 punch_rx=0 punch_rejected=0",
		"elapsed_ms=321",
		"stop_reason=",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("log missing %q:\n%s", want, msg)
		}
	}
	if strings.Count(msg, "punch_no_udp") != 1 || strings.Contains(msg, "detail=punch_no_udp") {
		t.Fatalf("failure code duplicated in detail:\n%s", msg)
	}

	dirty := formatNativeAttemptLog("bad\nreason=x", report, -1, "stop 203.0.113.5:1234\n")
	if strings.Contains(dirty, "\n") || strings.Contains(dirty, "203.0.113.5") || !strings.Contains(dirty, "elapsed_ms=0") {
		t.Fatalf("formatNativeAttemptLog did not sanitize unsafe fields: %q", dirty)
	}

	rawCause := safeNativeCause(errors.New("listen udp4 0.0.0.0:51823: bind: pin=0123456789abcdef failed"))
	for _, leak := range []string{"0.0.0.0", "51823", "0123456789abcdef"} {
		if strings.Contains(rawCause, leak) {
			t.Fatalf("safeNativeCause leaked %q in %q", leak, rawCause)
		}
	}
}

func TestAndroidP2PSanitizeReason(t *testing.T) {
	if got := sanitizeNativeReason("agent_candidate_unverified"); got != "agent_candidate_unverified" {
		t.Fatalf("valid reason rejected: %q", got)
	}
	if got := sanitizeNativeReason("bad\nreason=1"); got != "" {
		t.Fatalf("injection reason accepted: %q", got)
	}
	if got := sanitizeNativeReason(strings.Repeat("a", 45)); len(got) != 40 {
		t.Fatalf("long reason not truncated to 40: len=%d", len(got))
	}
}

func TestAndroidP2PStopReasonRaceSafeAndCRMSignalStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &mobileSession{id: "01234567-89ab-cdef-0123-456789abcdef", ctx: ctx, cancel: cancel}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for n := 0; n < 50; n++ {
				s.noteStopReason(fmt.Sprintf("reason_%d", i))
				_ = s.getStopReason()
			}
		}(i)
	}
	wg.Wait()
	if got := s.getStopReason(); got == "" || sanitizeNativeReason(got) != got {
		t.Fatalf("concurrent stopReason got %q", got)
	}

	// Fresh session driven through exported CRMSignal with P2PKindStop.
	life, stopLife := context.WithCancel(context.Background())
	s2 := &mobileSession{
		id:     "11234567-89ab-cdef-0123-456789abcdef",
		ctx:    life,
		cancel: stopLife,
		offer:  make(chan protocol.P2PSignal, 1),
		ready:  make(chan struct{}, 1),
		active: make(chan struct{}, 1),
	}
	registry.Lock()
	registry.next++
	handle := registry.next
	registry.m[handle] = s2
	registry.Unlock()
	t.Cleanup(func() {
		registry.Lock()
		delete(registry.m, handle)
		registry.Unlock()
		stopLife()
	})

	sig := protocol.P2P(protocol.P2PKindStop, s2.id)
	sig.Reason = "invalid_offer"
	b, err := json.Marshal(sig)
	if err != nil {
		t.Fatal(err)
	}
	fn := reflect.ValueOf(CRMSignal)
	fn.Call([]reflect.Value{
		reflect.ValueOf(handle),
		reflect.ValueOf(unsafe.Pointer(&b[0])),
		reflect.ValueOf(len(b)).Convert(fn.Type().In(2)),
	})
	if life.Err() == nil || s2.getStopReason() != "invalid_offer" {
		t.Fatalf("CRMSignal stop did not cancel/record reason: err=%v reason=%q", life.Err(), s2.getStopReason())
	}
}
