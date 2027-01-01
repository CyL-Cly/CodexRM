package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/internal/desktop"
	"github.com/CyL-Cly/CodexRM/p2p"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/gorilla/websocket"
)

type sendEnvelope func(protocol.Envelope) error

func (send sendEnvelope) write(env protocol.Envelope) error {
	if send == nil {
		return errors.New("transport closed")
	}
	return send(env)
}

type directSession struct {
	id, client      string
	ctx             context.Context
	cancel          context.CancelFunc
	offer           chan protocol.P2PSignal
	ready, activate chan struct{}
	secureKey       *securechannel.Key
	persistent      bool
	created         time.Time
	out             chan []byte
	files           directFiles
	phoneFiles      directFiles
	phoneWatch      sync.Once
	// Protected by Agent.eventMu, which also serializes publications with switching.
	active  bool
	lease   time.Time
	lanAuth *lanAuthorization // independent LAN, not dependent on the RM socket

	// stopReason holds the first incoming P2PKindStop reason (sanitized; "" for a bare stop).
	// failReason holds a local pre-Connect abort cause (e.g. pin_verify_failed or superseded_by_start).
	stopReason atomic.Pointer[string]
	failReason atomic.Pointer[string]
}

const (
	directReasonMaxLen  = 40
	passivePunchTimeout = 8 * time.Second
)

// sanitizeDirectReason mirrors RM's stop-reason policy: ASCII [A-Za-z0-9_] only,
// at most 40 bytes, and reject the whole token if any byte is outside the allowlist.
func sanitizeDirectReason(reason string) string {
	if reason == "" {
		return ""
	}
	if len(reason) > directReasonMaxLen {
		reason = reason[:directReasonMaxLen]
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

func (d *directSession) noteStop(reason string) {
	clean := sanitizeDirectReason(reason)
	d.stopReason.CompareAndSwap(nil, &clean)
}

func (d *directSession) peerStop() (string, bool) {
	p := d.stopReason.Load()
	if p == nil {
		return "", false
	}
	return *p, true
}

func (d *directSession) setFailReason(reason string) {
	clean := sanitizeDirectReason(reason)
	if clean == "" {
		return
	}
	d.failReason.CompareAndSwap(nil, &clean)
}

func (d *directSession) getFailReason() string {
	if p := d.failReason.Load(); p != nil {
		return *p
	}
	return ""
}

func safeDirectCause(err error) string {
	return safeDirectCauseDepth(err, 0)
}

func safeDirectCauseDepth(err error, depth int) string {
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
		if s := safeDirectCauseText(errno.Error()); s != "" {
			return s
		}
		return "socket errno"
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range u.Unwrap() {
			if s := safeDirectCauseDepth(child, depth+1); s != "" {
				return s
			}
		}
	}
	if u, ok := err.(interface{ Unwrap() error }); ok {
		if s := safeDirectCauseDepth(u.Unwrap(), depth+1); s != "" {
			return s
		}
	}
	if s := safeDirectCauseText(err.Error()); s != "" {
		return s
	}
	return "error"
}

// safeDirectCauseText rejects anything that could carry digits (ports, IPv4, hex
// keys), address delimiters, control characters, or a long hex token.
func safeDirectCauseText(s string) string {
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

type directFailureStage int

const (
	directFailurePrepare directFailureStage = iota
	directFailureOfferSend
	directFailureOfferWait
	directFailureConnect
	directFailureActivate
)

func directAttemptCanceled(attempt, session context.Context, err error) bool {
	return errors.Is(err, context.Canceled) ||
		(attempt != nil && errors.Is(attempt.Err(), context.Canceled)) ||
		(session != nil && errors.Is(session.Err(), context.Canceled))
}

// directFailureReason separates peer/RM cancellation, timeouts, passive pin-only
// stalls, and punch/transport failures. Canceled contexts must never be reported
// as punch_no_udp just because zero UDP datagrams arrived before cancellation.
func directFailureReason(stage directFailureStage, err error, report p2p.AttemptReport, canceled bool) string {
	if canceled || errors.Is(err, context.Canceled) || report.Cause == "context canceled" {
		if stage == directFailureConnect {
			switch report.Stage {
			case p2p.ConnPreparing, p2p.ConnOffering, p2p.ConnExchanging:
				return "negotiate_canceled"
			default:
				return "punch_canceled"
			}
		}
		return "negotiate_canceled"
	}
	switch stage {
	case directFailurePrepare:
		return "prepare_failed"
	case directFailureOfferSend:
		return "offer_send_failed"
	case directFailureOfferWait:
		return "offer_timeout"
	case directFailureActivate:
		if errors.Is(err, context.DeadlineExceeded) || report.Cause == "context deadline exceeded" {
			return "activation_timeout"
		}
		return "activation_failed"
	}
	if errors.Is(err, p2p.ErrDualUnpredictableNAT) {
		return protocol.P2PReasonDualUnpredictableNAT
	}
	if errors.Is(err, p2p.ErrNoPeerCandidate) || report.Cause == "no_peer_candidate" {
		return "no_peer_candidate"
	}
	code := report.FailureCode()
	if report.Passive && (errors.Is(err, context.DeadlineExceeded) || report.Cause == "context deadline exceeded" || code == "punch_no_udp") {
		return "passive_timeout"
	}
	// With no peer endpoint and no probes sent, silence is not packet loss.
	if code == "punch_no_udp" && report.Punch.Sent == 0 && report.OfferedCands == 0 &&
		report.OfferedLocal == 0 && report.Targets == 0 && report.Local == 0 {
		return "no_peer_candidate"
	}
	if clean := sanitizeDirectReason(code); clean != "" {
		return clean
	}
	return "negotiate_failed"
}

func formatDirectFailureLog(reason string, report p2p.AttemptReport, elapsedMs int64, stopReceived bool, stopReason string) string {
	if clean := sanitizeDirectReason(reason); clean != "" {
		reason = clean
	} else {
		reason = "negotiate_failed"
	}
	stopReason = sanitizeDirectReason(stopReason)
	if elapsedMs < 0 {
		elapsedMs = 0
	}
	if report.Stage == "" {
		report.Stage = p2p.ConnExchanging
	}
	if report.Cause == "" || report.Cause == "punch_no_udp" {
		switch reason {
		case "passive_timeout", "no_peer_candidate", "punch_canceled":
			report.Cause = reason
		}
	}
	return fmt.Sprintf("reason=%s detail=%s stage=%s punch_tx=%d punch_rx=%d punch_rejected=%d elapsed_ms=%d stop_received=%t stop_reason=%s",
		reason, report.Detail(), report.Stage, report.Punch.Sent, report.Punch.Received, report.Punch.Rejected, elapsedMs, stopReceived, stopReason)
}

// Caller holds eventMu.
func (d *directSession) live(now time.Time) bool {
	if !d.active || (d.ctx != nil && d.ctx.Err() != nil) {
		return false
	}
	return d.persistent || now.Before(d.lease)
}

func (d *directSession) send(env protocol.Envelope) error {
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	if len(b) > protocol.MaxEnvelopeSize {
		d.cancel()
		return errors.New("direct frame too large")
	}
	if d.ctx.Err() != nil {
		return d.ctx.Err()
	}
	select {
	case d.out <- b:
		return nil
	default:
		d.cancel()
		return errors.New("direct send queue full")
	}
}

const (
	relayEventQueueSlots = 256
	relayEventQueueBytes = 2 * protocol.MaxEnvelopeSize
	// Leave room for authoritative item/turn events and approval requests
	// even when the live stream gets ahead of the WebSocket writer.
	relayStreamingSlots   = relayEventQueueSlots - 64
	relayStreamingBytes   = relayEventQueueBytes - (8 << 20)
	relayMaxPendingDeltas = 16
	relayMaxDeltaBytes    = 64 << 10
)

// A run follows exactly 'after' ordinary frames. Separate runs preserve order
// across other streams, approvals, completions and recovery from backpressure.
type relayPendingDelta struct {
	after    uint64
	template []byte
	text     []byte
}

type relayEventQueue struct {
	conn          *websocket.Conn
	frames        chan []byte
	bytes         atomic.Int64
	mu            sync.Mutex // orders frames and pending deltas with the writer
	ready         chan struct{}
	dequeued      uint64
	pendingDeltas []relayPendingDelta
	droppedStream bool
	overflowed    bool
}

func newRelayEventQueue(conn *websocket.Conn) *relayEventQueue {
	return &relayEventQueue{
		conn:   conn,
		frames: make(chan []byte, relayEventQueueSlots),
		ready:  make(chan struct{}, 1),
	}
}

// These are incremental previews; item/completed contains the authoritative
// item. Never classify JSON-RPC requests or other lifecycle events as previews.
func relayStreamingPreview(env protocol.Envelope) bool {
	if env.Type != protocol.TypeServerMessage {
		return false
	}
	var note struct {
		Method string
		ID     json.RawMessage
	}
	if json.Unmarshal(env.Message, &note) != nil || len(note.ID) != 0 {
		return false
	}
	switch note.Method {
	case "item/agentMessage/delta", "item/plan/delta", "item/reasoning/textDelta",
		"item/reasoning/summaryTextDelta", "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
		return true
	default:
		return false
	}
}

// Compare the complete envelope with only delta blanked. This includes the
// client, method, thread, item and turn as well as reasoning indexes and
// SkipDirect routing. RawMessage keeps unknown fields and integer precision.
func replaceRelayDelta(env protocol.Envelope, text string) ([]byte, string) {
	var message, params map[string]json.RawMessage
	var delta *string
	if json.Unmarshal(env.Message, &message) != nil || json.Unmarshal(message["params"], &params) != nil ||
		json.Unmarshal(params["delta"], &delta) != nil || delta == nil {
		return nil, ""
	}
	// Both inputs are already valid JSON, and only a string is replaced.
	params["delta"], _ = json.Marshal(text)
	message["params"], _ = json.Marshal(params)
	env.Message, _ = json.Marshal(message)
	frame, _ := json.Marshal(env)
	return frame, *delta
}

// Called with mu held. Bound both the number of runs and the total text for
// a stream, even if intervening events split it into several ordered runs.
func (q *relayEventQueue) coalesce(template []byte, delta string) {
	after := q.dequeued + uint64(len(q.frames))
	remaining := relayMaxDeltaBytes
	var tail *relayPendingDelta
	for i := range q.pendingDeltas {
		p := &q.pendingDeltas[i]
		if bytes.Equal(p.template, template) {
			remaining -= len(p.text)
			if i == len(q.pendingDeltas)-1 && p.after == after {
				tail = p
			}
		}
	}
	if len(template) > relayMaxDeltaBytes || len(delta) > remaining || (tail == nil && len(q.pendingDeltas) >= relayMaxPendingDeltas) {
		if !q.droppedStream {
			q.droppedStream = true
			log.Print("relay streaming buffer full: dropping excess previews; preserving the connection")
		}
		return
	}
	if tail == nil {
		q.pendingDeltas = append(q.pendingDeltas, relayPendingDelta{after: after, template: template})
		tail = &q.pendingDeltas[len(q.pendingDeltas)-1]
	}
	tail.text = append(tail.text, delta...)
}

func (q *relayEventQueue) streamingPressure(size int64) bool {
	return len(q.frames) >= relayStreamingSlots || q.bytes.Load()+size > relayStreamingBytes
}

// Called under Agent.eventMu so producers cannot consume each other's reserve.
func (q *relayEventQueue) enqueue(env protocol.Envelope) {
	if q.overflowed {
		return
	}
	if len(env.Message) > protocol.MaxEnvelopeSize {
		if relayStreamingPreview(env) {
			log.Print("discarded streaming preview exceeding the wire limit")
			return
		}
		q.overflowed = true
		log.Print("critical relay event exceeds the wire limit: reconnecting to resync")
		if q.conn != nil {
			_ = q.conn.Close()
		}
		return
	}
	env.Message, _ = protocol.WithoutInlineFiles(env.Message)
	frame, err := json.Marshal(env)
	if err != nil {
		log.Printf("discarded invalid relay event: %v", err)
		return
	}
	if len(frame) > protocol.MaxEnvelopeSize {
		if relayStreamingPreview(env) {
			log.Print("discarded streaming preview exceeding the wire limit")
			return
		}
		q.overflowed = true
		log.Print("critical relay event exceeds the wire limit: reconnecting to resync")
		if q.conn != nil {
			_ = q.conn.Close()
		}
		return
	}
	size := int64(len(frame))
	// Do the extra JSON work only under pressure and outside the writer lock.
	// Agent.eventMu serializes producers, so pressure can only ease meanwhile.
	var template []byte
	var delta string
	if q.streamingPressure(size) && relayStreamingPreview(env) {
		// The skip list comes from map iteration. Its order isn't significant.
		if len(env.SkipDirect) > 1 {
			env.SkipDirect = slices.Clone(env.SkipDirect)
			slices.Sort(env.SkipDirect)
		}
		template, delta = replaceRelayDelta(env, "")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.frames) == 0 && len(q.pendingDeltas) == 0 {
		// The writer checks both queues under mu before waiting.
		select {
		case q.ready <- struct{}{}:
		default:
		}
	}
	if template != nil && q.streamingPressure(size) {
		q.coalesce(template, delta)
		return
	}
	if q.bytes.Add(size) <= relayEventQueueBytes {
		select {
		case q.frames <- frame:
			return
		default:
		}
	}
	q.bytes.Add(-size)
	// If a critical event cannot be queued, reconnect so clients refresh
	// their state rather than silently miss the event.
	q.overflowed = true
	log.Print("relay event queue full: reconnecting to resync critical events")
	if q.conn != nil {
		_ = q.conn.Close()
	}
}

// Pending runs have their own bounded storage and never debit the reserve.
// The second result is the number of ordinary queue bytes to release after I/O.
func (q *relayEventQueue) nextFrame() ([]byte, int64) {
	q.mu.Lock()
	if len(q.pendingDeltas) > 0 && q.pendingDeltas[0].after == q.dequeued {
		p := q.pendingDeltas[0]
		q.pendingDeltas[0] = relayPendingDelta{}
		q.pendingDeltas = q.pendingDeltas[1:]
		q.mu.Unlock()
		var env protocol.Envelope
		_ = json.Unmarshal(p.template, &env)
		frame, _ := replaceRelayDelta(env, string(p.text))
		return frame, 0
	}
	defer q.mu.Unlock()
	select {
	case frame := <-q.frames:
		q.dequeued++
		return frame, int64(len(frame))
	default:
		return nil, 0
	}
}

func (a *Agent) writeRelayEvents(ctx context.Context, queue *relayEventQueue) {
	a.writeEncryptedRelayEvents(ctx, queue, nil)
}

func (a *Agent) writeEncryptedRelayEvents(ctx context.Context, queue *relayEventQueue, secured *encryptedRelay) {
	for ctx.Err() == nil {
		frame, size := queue.nextFrame()
		if frame == nil {
			select {
			case <-ctx.Done():
				return
			case <-queue.ready:
				continue
			}
		}
		var err error
		if secured != nil {
			err = secured.publish(frame)
		} else {
			err = a.writeRelayFrame(queue.conn, frame)
		}
		queue.bytes.Add(-size)
		if err != nil {
			// A critical event may not fit the secure channel. Force the RM
			// session to reconnect so clients recover from a fresh snapshot.
			if queue.conn != nil {
				_ = queue.conn.Close()
			}
			return
		}
	}
}

func (a *Agent) publishEvent(env protocol.Envelope) {
	a.eventMu.Lock()
	defer a.eventMu.Unlock()
	queue := a.relayEvents
	delivered := 0
	for id, d := range a.direct {
		if d.live(time.Now()) && (env.ClientID == "" || env.ClientID == id) {
			if d.send(env) == nil {
				if env.ClientID != "" {
					return
				}
				env.SkipDirect = append(env.SkipDirect, d.id)
				if a.eventClients[id] {
					delivered++
				}
			}
		}
	}
	if env.ClientID == "" && a.eventClients != nil && delivered == len(a.eventClients) {
		return
	}
	if queue != nil {
		queue.enqueue(env)
	}
}

func (a *Agent) directSignalWithKey(ctx, appCtx context.Context, app *appserver.Client, conn *websocket.Conn, slots chan struct{}, env protocol.Envelope, key *securechannel.Key) {
	sig := env.P2P
	if sig == nil || sig.Version != protocol.P2PVersion {
		return
	}
	if sig.Kind == protocol.P2PKindDiagnoseStart {
		if env.ClientID == "" || len(sig.ID) != 36 || len(sig.STUN) == 0 || len(sig.STUN) > 4 {
			return
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				report := p2p.DiagnoseNAT(ctx, sig.STUN)
				if ctx.Err() != nil {
					return
				}
				result := protocol.P2P(protocol.P2PKindDiagnoseResult, sig.ID)
				result.NATResult = &report
				_ = a.write(conn, protocol.Envelope{Type: protocol.TypeP2P, ClientID: env.ClientID, P2P: result})
			}()
		default:
			// Do not block the WebSocket reader when the Agent is busy.
			return
		}
		return
	}
	a.eventMu.Lock()
	defer a.eventMu.Unlock()
	switch sig.Kind {
	case protocol.P2PKindRouting:
		a.eventClients = make(map[string]bool, len(sig.Clients))
		for _, id := range sig.Clients {
			a.eventClients[id] = true
		}
		return
	case protocol.P2PKindJoin:
		if a.eventClients != nil {
			a.eventClients[env.ClientID] = true
		}
		return
	case protocol.P2PKindLeave:
		delete(a.eventClients, env.ClientID)
		return
	}
	if env.ClientID == "" {
		return
	}
	d := a.direct[env.ClientID]
	if sig.Kind == protocol.P2PKindStart {
		livePersistent := d != nil && d.persistent && d.live(time.Now())
		if (livePersistent && !sig.Persistent) ||
			(sig.Persistent && (key == nil || !a.pairedKeyMatches(env.ClientID, *key))) {
			_ = a.write(conn, protocol.Envelope{Type: protocol.TypeP2P, ClientID: env.ClientID, P2P: protocol.P2P(protocol.P2PKindStop, sig.ID)})
			return
		}
		if livePersistent {
			if pending := a.pendingDirect[env.ClientID]; pending != nil {
				pending.setFailReason("superseded_by_start")
				pending.cancel()
				delete(a.pendingDirect, env.ClientID)
			}
		} else {
			if d != nil {
				d.setFailReason("superseded_by_start")
				d.cancel()
				delete(a.direct, env.ClientID)
			}
			if pending := a.pendingDirect[env.ClientID]; pending != nil {
				pending.setFailReason("superseded_by_start")
				pending.cancel()
				delete(a.pendingDirect, env.ClientID)
			}
			if len(a.direct) >= protocol.P2PMaxSessions {
				_ = a.write(conn, protocol.Envelope{Type: protocol.TypeP2P, ClientID: env.ClientID, P2P: protocol.P2P(protocol.P2PKindStop, sig.ID)})
				return
			}
		}
		parent := ctx
		if sig.Persistent {
			parent = appCtx
		}
		life, cancel := context.WithCancel(parent)
		d = &directSession{id: sig.ID, client: env.ClientID, secureKey: key, persistent: sig.Persistent, created: time.Now(),
			ctx: life, cancel: cancel, offer: make(chan protocol.P2PSignal, 1), ready: make(chan struct{}, 1), activate: make(chan struct{}, 1), out: make(chan []byte, 8)}
		if livePersistent {
			if a.pendingDirect == nil {
				a.pendingDirect = map[string]*directSession{}
			}
			a.pendingDirect[env.ClientID] = d
		} else {
			if a.direct == nil {
				a.direct = map[string]*directSession{}
			}
			a.direct[env.ClientID] = d
		}
		go a.runDirect(ctx, app, conn, slots, d, *sig)
		return
	}
	isPending := false
	if pending := a.pendingDirect[env.ClientID]; pending != nil && pending.lanAuth == nil && pending.id == sig.ID {
		d = pending
		isPending = true
	} else if d == nil || d.lanAuth != nil || d.id != sig.ID {
		return
	}
	switch sig.Kind {
	case protocol.P2PKindOffer:
		if d.secureKey != nil && !securechannel.VerifyDirectPin(*d.secureKey, d.client, d.id, "client", sig.Pin, sig.PinMAC) {
			d.setFailReason("pin_verify_failed")
			d.cancel()
			return
		}
		if d.ctx.Err() != nil {
			return
		}
		select {
		case d.offer <- *sig:
		default:
		}
	case protocol.P2PKindReady:
		if d.ctx.Err() != nil {
			return
		}
		select {
		case d.ready <- struct{}{}:
		default:
		}
	case protocol.P2PKindActivate:
		if d.ctx.Err() != nil {
			return
		}
		select {
		case d.activate <- struct{}{}:
		default:
		}
	case protocol.P2PKindLease:
		if !d.persistent && d.live(time.Now()) {
			d.lease = time.Now().Add(protocol.P2PLease)
		}
	case protocol.P2PKindStop:
		if isPending {
			delete(a.pendingDirect, d.client)
			d.noteStop(sig.Reason)
			d.cancel()
			return
		}
		if d.persistent && d.active {
			return
		}
		delete(a.direct, d.client)
		d.noteStop(sig.Reason)
		d.cancel()
	}
}

func (a *Agent) runDirect(relayCtx context.Context, app *appserver.Client, conn *websocket.Conn, slots chan struct{}, d *directSession, start protocol.P2PSignal) {
	a.runDirectAttempt(relayCtx, app, conn, slots, d, start, protocol.P2PAttempt, passivePunchTimeout)
}

func (a *Agent) runDirectAttempt(relayCtx context.Context, app *appserver.Client, conn *websocket.Conn, slots chan struct{}, d *directSession, start protocol.P2PSignal, attemptTimeout, passiveTimeout time.Duration) {
	signal := func(sig *protocol.P2PSignal) error {
		return a.write(conn, protocol.Envelope{Type: protocol.TypeP2P, ClientID: d.client, P2P: sig})
	}
	stop := protocol.P2P(protocol.P2PKindStop, d.id)
	startedAt := d.created
	if startedAt.IsZero() {
		startedAt = time.Now()
	}
	defer func() {
		a.cleanupDirect(d)
		_ = signal(stop)
	}()
	attempt, cancel := context.WithTimeout(d.ctx, attemptTimeout)
	defer cancel()
	stopRelayWatch := context.AfterFunc(relayCtx, cancel)
	defer stopRelayWatch()

	fail := func(stage directFailureStage, err error, report p2p.AttemptReport) {
		reason := d.getFailReason()
		if reason == "" {
			reason = directFailureReason(stage, err, report, directAttemptCanceled(attempt, d.ctx, err))
		}
		reason = sanitizeDirectReason(reason)
		if reason == "" {
			reason = "negotiate_failed"
		}
		stop.Reason = reason
		if report.Cause == "" && err != nil {
			report.Cause = safeDirectCause(err)
		}
		if report.Stage == "" {
			switch stage {
			case directFailurePrepare:
				report.Stage = p2p.ConnPreparing
			case directFailureOfferSend, directFailureOfferWait:
				report.Stage = p2p.ConnOffering
			}
		}
		stopReason, stopReceived := d.peerStop()
		ms := time.Since(startedAt).Milliseconds()
		if ms < 0 {
			ms = 0
		}
		log.Printf("p2p negotiate failed: %s", formatDirectFailureLog(reason, report, ms, stopReceived, stopReason))
	}

	prepared, offer, err := p2p.Prepare(attempt, true, start)
	if err != nil {
		if errors.Is(err, p2p.ErrForceRelay) {
			log.Printf("p2p negotiate: staying on RM relay (forceRelay)")
			return
		}
		causeErr := err
		if attempt.Err() != nil {
			causeErr = attempt.Err()
		}
		if d.ctx.Err() != nil {
			causeErr = d.ctx.Err()
		}
		report := p2p.AttemptReport{Stage: p2p.ConnPreparing, Cause: safeDirectCause(causeErr)}
		fail(directFailurePrepare, err, report)
		return
	}
	defer prepared.Close()
	log.Printf("p2p prepare state=%s candidates=%d", prepared.State(), len(offer.Candidates))
	if d.secureKey != nil {
		offer.PinMAC = securechannel.SignDirectPin(*d.secureKey, d.client, d.id, "agent", offer.Pin)
	}
	if err := signal(offer); err != nil {
		report := prepared.AttemptReport()
		fail(directFailureOfferSend, err, report)
		return
	}
	var remote protocol.P2PSignal
	select {
	case <-attempt.Done():
		report := prepared.AttemptReport()
		err := attempt.Err()
		report.Cause = safeDirectCause(err)
		fail(directFailureOfferWait, err, report)
		return
	case remote = <-d.offer:
	}
	// Do not enter UDP punching when an offer and a stop/cancel raced in the same turn.
	if err := attempt.Err(); err != nil {
		report := prepared.AttemptReport()
		report.Cause = safeDirectCause(err)
		fail(directFailureOfferWait, err, report)
		return
	}
	connectCtx := attempt
	connectCancel := func() {}
	if start.ClientInitiated && passiveTimeout > 0 && len(remote.Candidates) == 0 && len(remote.Local) == 0 {
		// Pin-only mode waits for peer probes without sending its own. Once the
		// peer has already sent its offer it should be probing immediately, so
		// bound a silent peer stall instead of holding the pair for P2PAttempt.
		connectCtx, connectCancel = context.WithTimeout(attempt, passiveTimeout)
	}
	link, err := prepared.Connect(connectCtx, remote, d.ready, func() error { return signal(protocol.P2P(protocol.P2PKindReady, d.id)) })
	connectCancel()
	if err != nil {
		report := prepared.AttemptReport()
		fail(directFailureConnect, err, report)
		return
	}
	if !p2p.DirectReady(prepared.State()) {
		report := prepared.AttemptReport()
		if report.Cause == "" {
			report.Cause = "control stream not ready"
		}
		fail(directFailureConnect, errors.New("control stream not ready"), report)
		return
	}
	log.Printf("p2p attempt: %s", prepared.AttemptReport())
	defer link.Close()
	select {
	case <-attempt.Done():
		report := prepared.AttemptReport()
		err := attempt.Err()
		report.Cause = safeDirectCause(err)
		fail(directFailureActivate, err, report)
		return
	case <-d.activate:
	}
	a.eventMu.Lock()
	if !a.activateDirectLocked(d, attempt.Err() != nil || relayCtx.Err() != nil, func() error {
		return signal(protocol.P2P(protocol.P2PKindActive, d.id))
	}) {
		a.eventMu.Unlock()
		report := prepared.AttemptReport()
		err := attempt.Err()
		if err == nil {
			err = errors.New("activation rejected")
		}
		if report.Cause == "" {
			report.Cause = safeDirectCause(err)
		}
		fail(directFailureActivate, err, report)
		return
	}
	a.eventMu.Unlock()
	stopRelayWatch()
	cancel()
	path := link.Path()
	log.Printf("p2p direct active state=%s lan=%t ipv6=%t bound=%t channel=%s network=%s adapter=%s", prepared.State(), link.IsLAN(), link.IsIPv6(), link.UsesBoundSource(), path.Channel, path.Network, path.Adapter)
	a.serveDirectLink(app, slots, d, link, prepared.MarkRelay)
}

// Caller holds a.eventMu.
func (a *Agent) activateDirectLocked(d *directSession, canceled bool, sendActive func() error) bool {
	inDirect := a.direct[d.client] == d
	inPending := a.pendingDirect[d.client] == d
	if (!inDirect && !inPending) || canceled || (d.persistent && (d.secureKey == nil || !a.pairedKeyMatches(d.client, *d.secureKey))) || sendActive() != nil {
		return false
	}
	if inPending {
		delete(a.pendingDirect, d.client)
		if old := a.direct[d.client]; old != nil && old != d {
			old.cancel()
		}
		if a.direct == nil {
			a.direct = map[string]*directSession{}
		}
		a.direct[d.client] = d
	}
	d.active = true
	if !d.persistent {
		d.lease = time.Now().Add(protocol.P2PLease)
	}
	return true
}

func (a *Agent) cleanupDirect(d *directSession) {
	d.cancel()
	d.files.close()
	a.closePhoneReader(d)
	a.clearDirectShares(d)
	a.eventMu.Lock()
	defer a.eventMu.Unlock()
	if a.direct[d.client] == d {
		delete(a.direct, d.client)
	}
	if a.pendingDirect[d.client] == d {
		delete(a.pendingDirect, d.client)
	}
}

func (a *Agent) directLive(d *directSession) bool {
	a.eventMu.Lock()
	defer a.eventMu.Unlock()
	return a.direct[d.client] == d && d.live(time.Now())
}

func (a *Agent) serveDirectLink(app *appserver.Client, slots chan struct{}, d *directSession, link *p2p.Link, markRelay func()) {
	stopTracking := desktop.TrackDirectPeer(d.ctx, a.cfg.DataDir, d.client)
	defer stopTracking()
	go link.WatchQuality(d.ctx)
	go a.serveDirectShares(d, link)
	go func() {
		<-d.ctx.Done()
		link.Close()
	}()
	go func() {
		defer d.cancel()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-d.ctx.Done():
				return
			case b := <-d.out:
				if !a.directLive(d) || link.Write(b) != nil {
					return
				}
			case <-tick.C:
				// A separate local CLI instance can also revoke the pairing key.
				if !a.directLive(d) || (d.persistent && (d.secureKey == nil || !a.pairedKeyMatches(d.client, *d.secureKey))) {
					return
				}
			}
		}
	}()
	for {
		b, err := link.Read()
		if err != nil {
			if fb := link.Fallback(); fb.LastReason != "" {
				if markRelay != nil {
					markRelay()
				}
				log.Printf("p2p direct: fallback to RM relay reason=%s auto=%d manual=%d", fb.LastReason, fb.AutoRelaySwitches, fb.ManualRelaySwitches)
			}
			return
		}
		var env protocol.Envelope
		if json.Unmarshal(b, &env) != nil || env.Type != protocol.TypeClientMessage || !json.Valid(env.Message) {
			return
		}
		if !a.directLive(d) {
			return
		}
		// The direct transport authenticates the socket, never the caller-supplied envelope.
		a.dispatch(d.ctx, app, d.send, slots, protocol.Envelope{Type: protocol.TypeClientMessage, ClientID: d.client, StreamID: env.StreamID, Message: env.Message}, d)
	}
}
