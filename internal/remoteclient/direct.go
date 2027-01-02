package remoteclient

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/CyL-Cly/CodexRM/p2p"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/google/uuid"
)

// directRelayParkDelay mirrors DirectRelayLifetime.kt (10s after LAN activation).
const directRelayParkDelay = 10 * time.Second

// directRelaySurvivesAndParks mirrors DirectRelayLifetime.survivesRelayLoss and parkAtMs.
func directRelaySurvivesAndParks(independentLan, persistent, lanPath bool) (survives bool, parkAfter time.Duration) {
	survives = independentLan || persistent
	if survives && lanPath {
		return survives, directRelayParkDelay
	}
	return survives, 0
}

type activeLink struct {
	link           *p2p.Link
	sessionID      string
	persistent     bool
	isLAN          bool
	independentLAN bool
	writeMu        sync.Mutex
	ctx            context.Context
	cancel         context.CancelFunc
	closed         chan struct{}
	closeOnce      sync.Once
}

func (a *activeLink) write(b []byte) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	return a.link.Write(b)
}

func (a *activeLink) close() {
	a.closeOnce.Do(func() {
		close(a.closed)
		a.cancel()
		a.link.Close()
	})
}

type negotiation struct {
	mu         sync.Mutex
	id         string
	early      []protocol.P2PSignal // assigned by server in start.ID
	startCh    chan protocol.P2PSignal
	offerCh    chan protocol.P2PSignal
	readyCh    chan struct{}
	activeCh   chan struct{}
	ctx        context.Context
	cancel     context.CancelFunc
	stopReason atomic.Pointer[string]
}

func (n *negotiation) setID(id string) []protocol.P2PSignal {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.id = id
	queued := n.early
	n.early = nil
	return queued
}

func (n *negotiation) routeSignal(sig protocol.P2PSignal) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.id == "" {
		if len(n.early) < 16 {
			n.early = append(n.early, sig)
		}
		return false
	}
	return sig.ID == n.id
}

func (n *negotiation) matches(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.id != "" && n.id == id
}

func (n *negotiation) fail(reason string) {
	if reason != "" {
		n.stopReason.CompareAndSwap(nil, &reason)
	}
	n.cancel()
}

func (n *negotiation) reason(fallback string) string {
	if p := n.stopReason.Load(); p != nil && *p != "" {
		return *p
	}
	return fallback
}

type directManager struct {
	dev *deviceSession

	ctx    context.Context
	cancel context.CancelFunc

	mu               sync.Mutex
	current          *activeLink
	neg              *negotiation
	mode             string // auto, relay
	attempts         int
	directSuccesses  int
	lastDirectReason string
	lastBeginAt      time.Time
	detachAt         *int64
	detachTimer      *time.Timer
	lanAttempting    bool
	lastLANAttempt   time.Time
	linkGeneration   uint64
	natMu            sync.Mutex
	natSignals       chan protocol.P2PSignal

	negWake chan struct{}
}

func newDirectManager(parent *deviceSession) *directManager {
	return &directManager{
		dev:        parent,
		mode:       "auto",
		natSignals: make(chan protocol.P2PSignal, 16),
		negWake:    make(chan struct{}, 4),
	}
}

func (d *directManager) start(ctx context.Context) {
	d.ctx, d.cancel = context.WithCancel(ctx)
	go d.loop(d.ctx)
}

func (d *directManager) stop() {
	if d.cancel != nil {
		d.cancel()
	}
	d.mu.Lock()
	if d.neg != nil {
		d.neg.fail("closed")
		d.neg = nil
	}
	if d.detachTimer != nil {
		d.detachTimer.Stop()
		d.detachTimer = nil
	}
	cur := d.current
	d.current = nil
	d.detachAt = nil
	d.mu.Unlock()
	if cur != nil {
		cur.close()
	}
}

func (d *directManager) setMode(mode string) {
	if mode != "relay" {
		mode = "auto"
	}
	d.mu.Lock()
	changed := d.mode != mode
	d.mode = mode
	var toClose *activeLink
	if mode == "relay" {
		if d.neg != nil {
			d.neg.fail("force_relay")
			d.neg = nil
		}
		toClose = d.current
		d.current = nil
		d.detachAt = nil
		if d.detachTimer != nil {
			d.detachTimer.Stop()
			d.detachTimer = nil
		}
	}
	d.mu.Unlock()

	d.dev.relay.setParked(false)
	if toClose != nil {
		toClose.close()
	}
	if changed && mode == "auto" {
		d.kick()
	}
	d.dev.recomputeState()
}

func (d *directManager) retry() {
	d.mu.Lock()
	d.lastBeginAt = time.Time{}
	d.lastLANAttempt = time.Time{}
	d.lanAttempting = false
	d.mu.Unlock()
	d.kick()
}

func (d *directManager) kick() {
	select {
	case d.negWake <- struct{}{}:
	default:
	}
}

func (d *directManager) active() *activeLink {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.current
}

func (d *directManager) stats() (mode string, attempts, successes int, reason string, detachAt *int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var da *int64
	if d.detachAt != nil {
		v := *d.detachAt
		da = &v
	}
	return d.mode, d.attempts, d.directSuccesses, d.lastDirectReason, da
}

func (d *directManager) loop(ctx context.Context) {
	tick := time.NewTicker(1500 * time.Millisecond)
	defer tick.Stop()
	d.tryIndependentLAN(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			d.tryIndependentLAN(ctx)
			d.maybeBeginP2P()
		case <-d.negWake:
			d.tryIndependentLAN(ctx)
			d.maybeBeginP2P()
		}
	}
}

func localSources() []p2p.Source {
	var out []p2p.Source
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			p, err := netip.ParsePrefix(a.String())
			if err != nil {
				continue
			}
			ip := p.Addr()
			if !(ip.Is4() && ip.IsGlobalUnicast()) && !p2p.IsPublicIPv6(ip) {
				continue
			}
			out = append(out, p2p.Source{Prefix: p, Network: iface.Name, LAN: true})
		}
	}
	return out
}

func linkIsLAN(link *p2p.Link, startLAN bool) bool {
	if link.IsLAN() {
		return true
	}
	if !startLAN {
		return false
	}
	if ua, ok := link.RemoteAddr().(*net.UDPAddr); ok {
		ip := ua.AddrPort().Addr().Unmap()
		return ip.IsLoopback() || p2p.IsLANIPv4(ip)
	}
	return false
}

// tryIndependentLAN races cached LAN address + subnet discovery using
// p2p.DialLAN (same pure-Go path used by Android's local_lan session).
func (d *directManager) tryIndependentLAN(parentCtx context.Context) {
	d.mu.Lock()
	if d.mode == "relay" || d.current != nil || d.lanAttempting {
		d.mu.Unlock()
		return
	}
	if !d.lastLANAttempt.IsZero() && time.Since(d.lastLANAttempt) < 10*time.Second {
		d.mu.Unlock()
		return
	}
	d.lanAttempting = true
	d.lastLANAttempt = time.Now()
	d.attempts++
	d.mu.Unlock()

	go func() {
		defer func() {
			d.mu.Lock()
			d.lanAttempting = false
			d.mu.Unlock()
		}()
		devInfo := d.dev.device()
		if !devInfo.Secure || devInfo.ClientID == "" {
			return
		}
		sec, ok := d.dev.infoAndSecretsKey()
		if !ok {
			return
		}
		key, ok := secureKeyOf(sec.Key)
		if !ok || !securechannel.ValidClient(devInfo.ClientID) {
			return
		}
		var cached netip.Addr
		if devInfo.LastLANHost != "" {
			cached, _ = netip.ParseAddr(devInfo.LastLANHost)
		}
		attempt, cancel := context.WithTimeout(parentCtx, 1700*time.Millisecond)
		defer cancel()
		link, err := p2p.DialLAN(attempt, localSources(), cached, devInfo.ClientID, key)
		if err != nil {
			return
		}
		d.adoptLink(link, uuid.NewString(), true, true, true, nil)
	}()
}

func (d *directManager) maybeBeginP2P() {
	d.mu.Lock()
	if d.mode == "relay" || d.current != nil || d.neg != nil {
		d.mu.Unlock()
		return
	}
	if time.Since(d.lastBeginAt) < protocol.P2PAttempt {
		d.mu.Unlock()
		return
	}
	connOK, secureReady, _ := d.dev.relay.status()
	dev := d.dev.device()
	readyForSignal := (dev.Secure && secureReady) || (!dev.Secure && connOK)
	if !readyForSignal {
		d.mu.Unlock()
		return
	}

	ctx, cancel := context.WithCancel(d.ctx)
	neg := &negotiation{
		startCh:  make(chan protocol.P2PSignal, 1),
		offerCh:  make(chan protocol.P2PSignal, 2),
		readyCh:  make(chan struct{}, 1),
		activeCh: make(chan struct{}, 1),
		ctx:      ctx,
		cancel:   cancel,
	}
	d.neg = neg
	d.lastBeginAt = time.Now()
	d.attempts++
	d.mu.Unlock()

	d.dev.recomputeState()
	go d.runP2PNegotiation(neg)
}

func (d *directManager) runP2PNegotiation(neg *negotiation) {
	finish := func(reason string) {
		d.mu.Lock()
		if d.neg == neg {
			d.neg = nil
			r := neg.reason(reason)
			if r != "" && r != "context_canceled" && r != "superseded" {
				d.lastDirectReason = r
			}
		}
		d.mu.Unlock()
		neg.cancel()
		d.dev.recomputeState()
	}

	begin := protocol.P2P(protocol.P2PKindBegin, "")
	begin.LAN = true
	begin.IPv6 = true
	begin.DualNATPunch = true
	begin.ClientInitiated = true
	begin.Persistent = d.dev.device().Secure
	d.mu.Lock()
	begin.ForceRelay = d.mode == "relay"
	d.mu.Unlock()
	if err := d.dev.relay.writeEnvelope(protocol.Envelope{Type: protocol.TypeP2P, P2P: begin}); err != nil {
		finish("signal_send_failed")
		return
	}

	attemptCtx, cancelAttempt := context.WithTimeout(neg.ctx, protocol.P2PAttempt)
	defer cancelAttempt()

	var start protocol.P2PSignal
	startTimer := time.NewTimer(8 * time.Second)
	defer startTimer.Stop()
	select {
	case <-neg.ctx.Done():
		finish("context_canceled")
		return
	case start = <-neg.startCh:
	case <-startTimer.C:
		finish("start_timeout")
		return
	case <-attemptCtx.Done():
		finish("start_timeout")
		return
	}

	queuedSignals := neg.setID(start.ID)
	for _, sig := range queuedSignals {
		switch sig.Kind {
		case protocol.P2PKindOffer:
			select {
			case neg.offerCh <- sig:
			default:
			}
		case protocol.P2PKindReady:
			select {
			case neg.readyCh <- struct{}{}:
			default:
			}
		case protocol.P2PKindActive:
			select {
			case neg.activeCh <- struct{}{}:
			default:
			}
		}
	}
	if start.ForceRelay {
		finish("force_relay")
		return
	}
	prepared, offer, err := p2p.Prepare(attemptCtx, false, start)
	if err != nil {
		if errors.Is(err, p2p.ErrForceRelay) {
			finish("force_relay")
		} else {
			finish("prepare_failed")
		}
		return
	}
	// Prepared sockets stay open for the entire lifetime of the QUIC link.
	linkAdopted := false
	defer func() {
		if !linkAdopted {
			prepared.Close()
		}
	}()

	devInfo := d.dev.device()
	var pairKey securechannel.Key
	hasKey := false
	if devInfo.Secure {
		if sec, ok := d.dev.infoAndSecretsKey(); ok {
			pairKey, hasKey = secureKeyOf(sec.Key)
		}
		if !hasKey {
			finish("pin_key_missing")
			return
		}
		offer.PinMAC = securechannel.SignDirectPin(pairKey, devInfo.ClientID, start.ID, "client", offer.Pin)
	}
	if err := d.dev.relay.writeEnvelope(protocol.Envelope{Type: protocol.TypeP2P, P2P: offer}); err != nil {
		finish("offer_send_failed")
		return
	}

	var remote protocol.P2PSignal
	for remote.Kind == "" {
		select {
		case <-neg.ctx.Done():
			finish(neg.reason("negotiate_canceled"))
			return
		case <-attemptCtx.Done():
			finish("peer_offer_timeout")
			return
		case remote = <-neg.offerCh:
		}
	}
	if remote.ID != start.ID || remote.Version != protocol.P2PVersion {
		finish("invalid_offer")
		return
	}
	if hasKey {
		if remote.Pin == "" || !securechannel.VerifyDirectPin(pairKey, devInfo.ClientID, start.ID, "agent", remote.Pin, remote.PinMAC) {
			stopSig := protocol.P2P(protocol.P2PKindStop, start.ID)
			_ = d.dev.relay.writeEnvelope(protocol.Envelope{Type: protocol.TypeP2P, P2P: stopSig})
			finish("pin_verify_failed")
			return
		}
	}

	link, err := prepared.Connect(attemptCtx, remote, neg.readyCh, func() error {
		return d.dev.relay.writeEnvelope(protocol.Envelope{Type: protocol.TypeP2P, P2P: protocol.P2P(protocol.P2PKindReady, start.ID)})
	})
	if err != nil {
		if neg.ctx.Err() != nil {
			finish(neg.reason("negotiate_canceled"))
			return
		}
		if errors.Is(err, p2p.ErrDualUnpredictableNAT) {
			finish(protocol.P2PReasonDualUnpredictableNAT)
		} else {
			finish("punch_or_connect_failed")
		}
		_ = d.dev.relay.writeEnvelope(protocol.Envelope{Type: protocol.TypeP2P, P2P: protocol.P2P(protocol.P2PKindStop, start.ID)})
		return
	}
	if !p2p.DirectReady(prepared.State()) {
		link.Close()
		finish("handshake")
		return
	}

	if err := d.dev.relay.writeEnvelope(protocol.Envelope{Type: protocol.TypeP2P, P2P: protocol.P2P(protocol.P2PKindActivate, start.ID)}); err != nil {
		link.Close()
		finish("activation_send_failed")
		return
	}
	select {
	case <-neg.ctx.Done():
		link.Close()
		finish(neg.reason("activation_canceled"))
		return
	case <-neg.activeCh:
	case <-attemptCtx.Done():
		link.Close()
		finish("activation_timeout")
		return
	}

	cancelAttempt() // direct lifetime is now independent of signaling attempt
	isLAN := linkIsLAN(link, start.LAN)
	linkAdopted = true
	d.adoptLink(link, start.ID, start.Persistent, isLAN, false, prepared.Close)
}

func (d *directManager) adoptLink(link *p2p.Link, sessionID string, persistent, isLAN, independentLAN bool, cleanup func()) {
	ctx, cancel := context.WithCancel(d.ctx)
	al := &activeLink{
		link:           link,
		sessionID:      sessionID,
		persistent:     persistent,
		isLAN:          isLAN,
		independentLAN: independentLAN,
		ctx:            ctx,
		cancel:         cancel,
		closed:         make(chan struct{}),
	}
	d.mu.Lock()
	if d.mode == "relay" || d.ctx == nil || d.ctx.Err() != nil {
		d.mu.Unlock()
		cancel()
		link.Close()
		if cleanup != nil {
			cleanup()
		}
		return
	}
	old := d.current
	d.current = al
	d.linkGeneration++
	generation := d.linkGeneration
	d.directSuccesses++
	d.lastDirectReason = ""
	if d.neg != nil {
		d.neg.fail("superseded")
		d.neg = nil
	}
	_, parkDelay := directRelaySurvivesAndParks(independentLAN, persistent, isLAN)
	if d.detachTimer != nil {
		d.detachTimer.Stop()
		d.detachTimer = nil
	}
	if parkDelay > 0 {
		ms := time.Now().Add(parkDelay).UnixMilli()
		d.detachAt = &ms
		d.detachTimer = time.AfterFunc(parkDelay, func() {
			parked, conn := d.parkIfCurrent(al, generation, true)
			if parked {
				if conn != nil {
					_ = conn.Close()
				}
				d.dev.relay.kick()
				d.dev.recomputeState()
			}
		})
	} else {
		d.detachAt = nil
	}
	d.mu.Unlock()

	if old != nil {
		old.close()
	}
	if isLAN {
		if host, _, err := net.SplitHostPort(link.RemoteAddr().String()); err == nil {
			if ip, perr := netip.ParseAddr(host); perr == nil && !ip.IsUnspecified() {
				d.dev.store.updateDevice(d.dev.id, func(pd *PairedDevice) { pd.LastLANHost = ip.String() })
			}
		}
	}

	d.dev.onDirectEstablished()
	d.dev.recomputeState()

	go func() {
		if cleanup != nil {
			defer cleanup()
		}
		d.runLinkLoop(al)
	}()
}

func (d *directManager) runLinkLoop(al *activeLink) {
	go al.link.WatchQuality(al.ctx)
	go func() {
		<-al.ctx.Done()
		al.link.Close()
	}()
	if !al.persistent {
		go d.leaseRenewer(al)
	}
	defer al.close()

	reason := "transport_closed"
	for {
		b, err := al.link.Read()
		if err != nil {
			if fb := al.link.Fallback(); fb.LastReason != "" {
				reason = fb.LastReason
			}
			break
		}
		var env protocol.Envelope
		if json.Unmarshal(b, &env) != nil || env.Type != protocol.TypeServerMessage {
			continue
		}
		d.dev.onInnerEnvelope(env)
	}
	d.clearLink(al, reason)
}

func (d *directManager) leaseRenewer(al *activeLink) {
	t := time.NewTicker(4 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-al.closed:
			return
		case <-d.ctx.Done():
			return
		case <-t.C:
			_ = d.dev.relay.writeEnvelope(protocol.Envelope{Type: protocol.TypeP2P, P2P: protocol.P2P(protocol.P2PKindRenew, al.sessionID)})
		}
	}
}

func (d *directManager) parkIfCurrent(al *activeLink, generation uint64, clearTimer bool) (bool, *websocket.Conn) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.current != al || d.linkGeneration != generation || d.mode != "auto" {
		return false, nil
	}
	if clearTimer {
		d.detachAt = nil
		d.detachTimer = nil
	}
	return d.dev.relay.setParkedState(true)
}

func (d *directManager) rescheduleLANDetach(delay time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	al := d.current
	if al == nil || d.mode != "auto" {
		return
	}
	if d.detachTimer != nil {
		d.detachTimer.Stop()
	}
	generation := d.linkGeneration
	when := time.Now().Add(delay).UnixMilli()
	d.detachAt = &when
	d.detachTimer = time.AfterFunc(delay, func() {
		parked, conn := d.parkIfCurrent(al, generation, true)
		if parked {
			if conn != nil {
				_ = conn.Close()
			}
			d.dev.relay.kick()
			d.dev.recomputeState()
		}
	})
}

func (d *directManager) clearLink(al *activeLink, reason string) {
	d.mu.Lock()
	if d.current != al {
		d.mu.Unlock()
		return
	}
	d.current = nil
	d.linkGeneration++
	if reason != "" {
		d.lastDirectReason = reason
	}
	if d.detachTimer != nil {
		d.detachTimer.Stop()
		d.detachTimer = nil
	}
	d.detachAt = nil
	wasParked := d.dev.relay.isParked()
	d.mu.Unlock()

	al.close()
	if wasParked {
		d.dev.relay.setParked(false)
	}
	d.dev.recomputeState()
	// Reconnect relay (if it was parked) and renegotiate a new direct session.
	d.dev.relay.kick()
	go func() {
		select {
		case <-d.ctx.Done():
		case <-time.After(2 * time.Second):
			d.kick()
		}
	}()
}

func (d *directManager) onSignal(sig *protocol.P2PSignal) {
	switch sig.Kind {
	case protocol.P2PKindDiagnoseStart, protocol.P2PKindDiagnoseResult, protocol.P2PKindDiagnoseError:
		select {
		case d.natSignals <- *sig:
		default:
		}
		return
	}

	switch sig.Kind {
	case protocol.P2PKindAvailable:
		d.mu.Lock()
		hasLink, hasNeg := d.current != nil, d.neg != nil
		d.mu.Unlock()
		if !hasLink && !hasNeg {
			d.kick()
		}
	case protocol.P2PKindStart:
		d.mu.Lock()
		neg := d.neg
		d.mu.Unlock()
		if neg != nil {
			select {
			case neg.startCh <- *sig:
			default:
			}
		}
	case protocol.P2PKindOffer:
		d.mu.Lock()
		neg := d.neg
		d.mu.Unlock()
		if neg != nil && neg.routeSignal(*sig) {
			select {
			case neg.offerCh <- *sig:
			default:
			}
		}
	case protocol.P2PKindReady:
		d.mu.Lock()
		neg := d.neg
		d.mu.Unlock()
		if neg != nil && neg.routeSignal(*sig) {
			select {
			case neg.readyCh <- struct{}{}:
			default:
			}
		}
	case protocol.P2PKindActive:
		d.mu.Lock()
		neg := d.neg
		d.mu.Unlock()
		if neg != nil && neg.routeSignal(*sig) {
			select {
			case neg.activeCh <- struct{}{}:
			default:
			}
		}
	case protocol.P2PKindStop:
		d.mu.Lock()
		cur, neg := d.current, d.neg
		d.mu.Unlock()
		if cur != nil && sig.ID == cur.sessionID {
			d.clearLink(cur, "peer_stop")
		}
		if neg != nil && neg.matches(sig.ID) {
			neg.fail("peer_stop")
		}
	case protocol.P2PKindBusy:
		d.mu.Lock()
		d.lastDirectReason = "busy"
		if neg := d.neg; neg != nil {
			neg.fail("busy")
			d.neg = nil
		}
		d.mu.Unlock()
		d.dev.recomputeState()
	}
}
