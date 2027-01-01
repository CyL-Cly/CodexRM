//go:build android && cgo

package main

/*
#cgo LDFLAGS: -landroid -llog
#include <android/log.h>
#include <android/multinetwork.h>
#include <stdint.h>
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/CyL-Cly/CodexRM/p2p"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
)

type mobileSession struct {
	ctx           context.Context
	cancel        context.CancelFunc
	id            string
	offer         chan protocol.P2PSignal
	ready, active chan struct{}
	out, incoming chan []byte
	link          atomic.Pointer[p2p.Link]
	shareProgress atomic.Int32
	downloads     sync.Map   // read ID -> context.CancelFunc
	probeMu       sync.Mutex // one button measurement at a time
	probeSequence uint64
	probe         atomic.Pointer[latencyProbe]
	stopReason    atomic.Pointer[string] // first incoming stop reason, sanitized
}

const nativeReasonMaxLen = 40

func sanitizeNativeReason(reason string) string {
	if reason == "" {
		return ""
	}
	if len(reason) > nativeReasonMaxLen {
		reason = reason[:nativeReasonMaxLen]
	}
	for i := 0; i < len(reason); i++ {
		c := reason[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return ""
	}
	return reason
}

func (s *mobileSession) noteStopReason(reason string) {
	clean := sanitizeNativeReason(reason)
	s.stopReason.CompareAndSwap(nil, &clean)
}

func (s *mobileSession) getStopReason() string {
	if p := s.stopReason.Load(); p != nil {
		return *p
	}
	return ""
}

func safeNativeCause(err error) string {
	return safeNativeCauseDepth(err, 0)
}

func safeNativeCauseDepth(err error, depth int) string {
	if err == nil || depth > 8 {
		return ""
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "context canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline exceeded"
	case errors.Is(err, p2p.ErrForceRelay):
		return "force relay"
	case errors.Is(err, p2p.ErrDualUnpredictableNAT):
		return "dual_unpredictable_nat"
	case errors.Is(err, p2p.ErrNoPeerCandidate):
		return "no_peer_candidate"
	case errors.Is(err, net.ErrClosed):
		return "net closed"
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		if s := safeNativeCauseText(errno.Error()); s != "" {
			return s
		}
		return "socket errno"
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range u.Unwrap() {
			if s := safeNativeCauseDepth(child, depth+1); s != "" {
				return s
			}
		}
	}
	if u, ok := err.(interface{ Unwrap() error }); ok {
		if s := safeNativeCauseDepth(u.Unwrap(), depth+1); s != "" {
			return s
		}
	}
	if s := safeNativeCauseText(err.Error()); s != "" {
		return s
	}
	return "error"
}

func safeNativeCauseText(s string) string {
	if s == "" || len(s) > 64 {
		return ""
	}
	hexOnly := len(s) >= 16
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e || c == '.' || c == ':' || c == '/' || c == '\\' || c == '[' || c == ']' || (c >= '0' && c <= '9') {
			return ""
		}
		if !((c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			hexOnly = false
		}
	}
	if hexOnly {
		return ""
	}
	return s
}

func nativeConnectFailureReason(err error, report p2p.AttemptReport, canceled bool) string {
	if canceled || errors.Is(err, context.Canceled) {
		switch report.Stage {
		case p2p.ConnPreparing, p2p.ConnOffering, p2p.ConnExchanging:
			return "negotiate_canceled"
		default:
			return "punch_canceled"
		}
	}
	if errors.Is(err, p2p.ErrDualUnpredictableNAT) {
		return protocol.P2PReasonDualUnpredictableNAT
	}
	if errors.Is(err, p2p.ErrNoPeerCandidate) {
		return "no_peer_candidate"
	}
	if report.Passive && report.Stage == p2p.ConnPunching && (errors.Is(err, context.DeadlineExceeded) || report.Cause == "context deadline exceeded" || report.FailureCode() == "punch_no_udp") {
		return "passive_timeout"
	}
	if code := sanitizeNativeReason(report.FailureCode()); code != "" {
		return code
	}
	return "handshake"
}

func formatNativeAttemptLog(reason string, report p2p.AttemptReport, elapsedMs int64, stopReason string) string {
	if clean := sanitizeNativeReason(reason); clean != "" {
		reason = clean
	} else {
		reason = "handshake"
	}
	stopReason = sanitizeNativeReason(stopReason)
	if elapsedMs < 0 {
		elapsedMs = 0
	}
	if report.Stage == "" {
		report.Stage = p2p.ConnExchanging
	}
	return fmt.Sprintf("reason=%s detail=%s stage=%s punch_tx=%d punch_rx=%d punch_rejected=%d elapsed_ms=%d stop_reason=%s",
		reason, report.Detail(), report.Stage, report.Punch.Sent, report.Punch.Received, report.Punch.Rejected, elapsedMs, stopReason)
}

var registry = struct {
	sync.Mutex
	next C.int64_t
	m    map[C.int64_t]*mobileSession
}{m: make(map[C.int64_t]*mobileSession)}

func lookup(h C.int64_t) *mobileSession {
	registry.Lock()
	defer registry.Unlock()
	return registry.m[h]
}

func (s *mobileSession) emit(ctx context.Context, sig *protocol.P2PSignal) bool {
	b, _ := json.Marshal(protocol.Envelope{Type: protocol.TypeP2P, P2P: sig})
	return s.emitBytes(ctx, b)
}

func (s *mobileSession) emitBytes(ctx context.Context, b []byte) bool {
	select {
	case s.incoming <- b:
		return true
	case <-ctx.Done():
		return false
	}
}

func logDirectAttempt(reason string, report p2p.AttemptReport, startedAt time.Time, stopReason string) {
	// Go's stderr is not necessarily routed to logcat in a JNI library. Log
	// here even if Kotlin has already closed the session on a peer timeout.
	ms := time.Since(startedAt).Milliseconds()
	tag := C.CString("CodexRM-P2P")
	message := C.CString("attempt " + formatNativeAttemptLog(reason, report, ms, stopReason))
	C.__android_log_write(C.ANDROID_LOG_INFO, tag, message)
	C.free(unsafe.Pointer(message))
	C.free(unsafe.Pointer(tag))
}

func (s *mobileSession) run(start protocol.P2PSignal, local []p2p.Source) {
	defer s.cancel()
	defer close(s.incoming)
	startedAt := time.Now()
	failure := "transport_closed"
	defer func() {
		if s.ctx.Err() == nil {
			b, _ := json.Marshal(map[string]string{"type": "native_direct_failure", "reason": failure})
			select {
			case s.incoming <- b:
			default:
			}
		}
	}()
	attempt, cancel := context.WithTimeout(s.ctx, protocol.P2PAttempt)
	defer cancel()
	prepared, offer, err := p2p.PrepareWithSources(attempt, false, start, local)
	if err != nil {
		logReason := "prepare_failed"
		if errors.Is(err, p2p.ErrForceRelay) {
			failure = "force_relay"
			logReason = "force_relay"
		} else {
			failure = "prepare"
			switch {
			case directAttemptCanceledMobile(attempt, s.ctx, err):
				logReason = "negotiate_canceled"
			case errors.Is(err, context.DeadlineExceeded) || errors.Is(attempt.Err(), context.DeadlineExceeded):
				logReason = "prepare_timeout"
			}
		}
		causeErr := err
		if attempt.Err() != nil {
			causeErr = attempt.Err()
		}
		if s.ctx.Err() != nil {
			causeErr = s.ctx.Err()
		}
		report := p2p.AttemptReport{Stage: p2p.ConnPreparing, Cause: safeNativeCause(causeErr)}
		log.Printf("CodexRM P2P prepare: reason=%s cause=%q elapsed_ms=%d", logReason, report.Cause, time.Since(startedAt).Milliseconds())
		logDirectAttempt(logReason, report, startedAt, s.getStopReason())
		return
	}
	defer prepared.Close()
	log.Printf("CodexRM P2P prepare state=%s candidates=%d", prepared.State(), len(offer.Candidates))
	if !s.emit(attempt, offer) {
		report := prepared.AttemptReport()
		report.Cause = safeNativeCause(attempt.Err())
		logReason := nativeConnectFailureReason(attempt.Err(), report, true)
		if s.ctx.Err() == nil {
			failure = "offer_send_timeout"
		}
		logDirectAttempt(logReason, report, startedAt, s.getStopReason())
		return
	}
	var remote protocol.P2PSignal
	select {
	case <-attempt.Done():
		err := attempt.Err()
		report := prepared.AttemptReport()
		report.Stage = p2p.ConnOffering
		report.Cause = safeNativeCause(err)
		logReason := "peer_offer_timeout"
		if directAttemptCanceledMobile(attempt, s.ctx, err) {
			logReason = "negotiate_canceled"
		} else {
			failure = "peer_offer_timeout"
		}
		logDirectAttempt(logReason, report, startedAt, s.getStopReason())
		return
	case remote = <-s.offer:
	}
	if attempt.Err() != nil {
		err := attempt.Err()
		report := prepared.AttemptReport()
		report.Stage = p2p.ConnOffering
		report.Cause = safeNativeCause(err)
		logReason := "peer_offer_timeout"
		if directAttemptCanceledMobile(attempt, s.ctx, err) {
			logReason = "negotiate_canceled"
		} else {
			failure = "peer_offer_timeout"
		}
		logDirectAttempt(logReason, report, startedAt, s.getStopReason())
		return
	}
	link, err := prepared.Connect(attempt, remote, s.ready, func() error {
		if s.emit(attempt, protocol.P2P(protocol.P2PKindReady, s.id)) {
			return nil
		}
		return attempt.Err()
	})
	if err != nil {
		report := prepared.AttemptReport()
		canceled := directAttemptCanceledMobile(attempt, s.ctx, err)
		logReason := nativeConnectFailureReason(err, report, canceled)
		switch {
		case canceled:
			// Normally s.ctx.Err() != nil suppresses native_direct_failure because
			// Kotlin is already tearing down the session for a peer/RM stop.
			failure = logReason
		case errors.Is(err, p2p.ErrNoPeerCandidate):
			failure = "no_peer_candidate"
		case errors.Is(err, p2p.ErrDualUnpredictableNAT):
			failure = protocol.P2PReasonDualUnpredictableNAT
		default:
			failure = report.FailureCode()
		}
		logDirectAttempt(logReason, report, startedAt, s.getStopReason())
		return
	}
	if !p2p.DirectReady(prepared.State()) {
		failure = "handshake"
		log.Printf("CodexRM P2P negotiate: control stream not ready, state=%s", prepared.State())
		report := prepared.AttemptReport()
		if report.Cause == "" {
			report.Cause = "control stream not ready"
		}
		logDirectAttempt("handshake", report, startedAt, s.getStopReason())
		return
	}
	defer link.Close()
	path := link.Path()
	logDirectAttempt("connected", prepared.AttemptReport(), startedAt, s.getStopReason())
	log.Printf("CodexRM P2P: QUIC established state=%s lan=%t ipv6=%t bound=%t channel=%s network=%s adapter=%s", prepared.State(), link.IsLAN(), link.IsIPv6(), link.UsesBoundSource(), path.Channel, path.Network, path.Adapter)
	// Report the winning QUIC path before asking RM to activate the link.
	frame, _ := json.Marshal(map[string]any{
		"type": "native_direct_path", "network": path.Network,
		"lan": link.IsLAN(), "ipVersion": directIPVersion(link.RemoteAddr()),
	})
	if !s.emitBytes(attempt, frame) {
		return
	}
	s.link.Store(link)
	if !s.emit(attempt, protocol.P2P(protocol.P2PKindActivate, s.id)) {
		return
	}
	select {
	case <-attempt.Done():
		err := attempt.Err()
		report := prepared.AttemptReport()
		report.Cause = safeNativeCause(err)
		logReason := "activation_timeout"
		if directAttemptCanceledMobile(attempt, s.ctx, err) {
			logReason = "negotiate_canceled"
		} else {
			failure = "activation_timeout"
		}
		logDirectAttempt(logReason, report, startedAt, s.getStopReason())
		return
	case <-s.active:
	}
	cancel()
	s.runLink(link)
	if fb := link.Fallback(); fb.LastReason != "" {
		failure = fb.LastReason
		prepared.MarkRelay()
		log.Printf("CodexRM P2P: fallback to RM relay reason=%s auto=%d manual=%d state=%s", fb.LastReason, fb.AutoRelaySwitches, fb.ManualRelaySwitches, prepared.State())
	}
}

func directAttemptCanceledMobile(attempt, session context.Context, err error) bool {
	return errors.Is(err, context.Canceled) ||
		(attempt != nil && errors.Is(attempt.Err(), context.Canceled)) ||
		(session != nil && errors.Is(session.Err(), context.Canceled))
}

func (s *mobileSession) runIndependentLAN(local []p2p.Source, cached netip.Addr, client string, key securechannel.Key) {
	defer s.cancel()
	defer close(s.incoming)
	attempt, cancel := context.WithTimeout(s.ctx, 1700*time.Millisecond)
	link, err := p2p.DialLAN(attempt, local, cached, client, key)
	cancel()
	if err != nil {
		return
	}
	defer link.Close()
	s.link.Store(link)
	peer := link.RemoteAddr()
	host, _, _ := net.SplitHostPort(peer.String())
	frame, _ := json.Marshal(map[string]any{
		"type": "native_lan_active", "host": host, "network": link.Path().Network,
		"ipVersion": directIPVersion(peer),
	})
	if s.emitBytes(s.ctx, frame) {
		s.runLink(link)
	}
}

func directIPVersion(peer net.Addr) int {
	if addr, ok := peer.(*net.UDPAddr); ok {
		ip := addr.AddrPort().Addr().Unmap()
		if ip.Is4() {
			return 4
		}
		if ip.Is6() {
			return 6
		}
	}
	return 0
}

func (s *mobileSession) runLink(link *p2p.Link) {
	go link.WatchQuality(s.ctx)
	go func() { <-s.ctx.Done(); link.Close() }()
	go func() {
		defer s.cancel()
		for {
			select {
			case <-s.ctx.Done():
				return
			case b := <-s.out:
				if link.Write(b) != nil {
					return
				}
			}
		}
	}()
	for {
		b, err := link.Read()
		if err == nil && s.consumeLatencyReply(b) {
			continue
		}
		if err != nil || !s.emitBytes(s.ctx, b) {
			return
		}
	}
}

//export CRMOpen
func CRMOpen(ptr unsafe.Pointer, n C.int) C.int64_t {
	if n <= 0 || n > 4096 {
		return 0
	}
	var start struct {
		protocol.P2PSignal
		ClientID      string   `json:"clientId"`
		PairKey       string   `json:"pairKey"`
		CachedHost    string   `json:"cachedHost"`
		LocalPrefixes []string `json:"localPrefixes"`
		LocalSources  []struct {
			Network string `json:"network"`
			Prefix  string `json:"prefix"`
			LAN     bool   `json:"lan"`
		} `json:"localSources"`
	}
	if json.Unmarshal(C.GoBytes(ptr, n), &start) != nil || (start.Kind != protocol.P2PKindStart && start.Kind != "local_lan") || start.Version != protocol.P2PVersion || len(start.LocalPrefixes) > protocol.P2PMaxCandidates || len(start.LocalSources) > 12 {
		return 0
	}
	var local []p2p.Source
	for _, raw := range start.LocalPrefixes {
		if p, err := netip.ParsePrefix(raw); err == nil {
			local = append(local, p2p.Source{Prefix: p, LAN: true})
		}
	}
	for _, source := range start.LocalSources {
		prefix, perr := netip.ParsePrefix(source.Prefix)
		handle, herr := strconv.ParseInt(source.Network, 10, 64)
		if perr != nil || herr != nil || handle == 0 {
			continue
		}
		local = append(local, p2p.Source{Prefix: prefix, Network: source.Network, LAN: source.LAN, Bind: func(fd uintptr) error {
			if result, err := C.android_setsocknetwork(C.net_handle_t(uint64(handle)), C.int(fd)); result != 0 {
				if err == nil {
					err = errors.New("android_setsocknetwork failed")
				}
				return err
			}
			return nil
		}})
	}
	var key securechannel.Key
	var cached netip.Addr
	if start.Kind == "local_lan" {
		decoded, err := base64.StdEncoding.DecodeString(start.PairKey)
		if err != nil || len(decoded) != len(key) || !securechannel.ValidClient(start.ClientID) || len(local) == 0 {
			return 0
		}
		copy(key[:], decoded)
		cached, _ = netip.ParseAddr(start.CachedHost)
	}
	registry.Lock()
	defer registry.Unlock()
	// Keep one additional connection for sharing to a non-selected desktop.
	if len(registry.m) >= 2 {
		return 0
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &mobileSession{ctx: ctx, cancel: cancel, id: start.ID, offer: make(chan protocol.P2PSignal, 1), ready: make(chan struct{}, 1), active: make(chan struct{}, 1), out: make(chan []byte, 8), incoming: make(chan []byte, 2)}
	registry.next++
	registry.m[registry.next] = s
	if start.Kind == "local_lan" {
		go s.runIndependentLAN(local, cached, start.ClientID, key)
	} else {
		go s.run(start.P2PSignal, local)
	}
	return registry.next
}

//export CRMPoll
func CRMPoll(h C.int64_t, n *C.int) unsafe.Pointer {
	s := lookup(h)
	if s == nil {
		return nil
	}
	b, ok := <-s.incoming
	if !ok {
		return nil
	}
	*n = C.int(len(b))
	return C.CBytes(b)
}

//export CRMSignal
func CRMSignal(h C.int64_t, ptr unsafe.Pointer, n C.int) {
	s := lookup(h)
	if s == nil || s.ctx.Err() != nil || n <= 0 || n > 4096 {
		return
	}
	var sig protocol.P2PSignal
	if json.Unmarshal(C.GoBytes(ptr, n), &sig) != nil || sig.ID != s.id || sig.Version != protocol.P2PVersion {
		return
	}
	switch sig.Kind {
	case protocol.P2PKindOffer:
		select {
		case s.offer <- sig:
		default:
		}
	case protocol.P2PKindReady:
		select {
		case s.ready <- struct{}{}:
		default:
		}
	case protocol.P2PKindActive:
		select {
		case s.active <- struct{}{}:
		default:
		}
	case protocol.P2PKindStop:
		s.noteStopReason(sig.Reason)
		s.cancel()
	}
}

//export CRMSend
func CRMSend(h C.int64_t, ptr unsafe.Pointer, n C.int) C.int {
	s := lookup(h)
	if s == nil || s.ctx.Err() != nil || n <= 0 || n > protocol.MaxEnvelopeSize {
		return 0
	}
	// Fail fast instead of blocking Android's main thread on a congested link.
	if len(s.out) >= cap(s.out) {
		s.cancel()
		return 0
	}
	select {
	case s.out <- C.GoBytes(ptr, n):
		return 1
	case <-s.ctx.Done():
		return 0
	default:
		s.cancel()
		return 0
	}
}

//export CRMClose
func CRMClose(h C.int64_t) {
	registry.Lock()
	s := registry.m[h]
	delete(registry.m, h)
	registry.Unlock()
	if s != nil {
		s.cancel()
	}
}

func main() {}
