package remoteclient

import (
	"context"
	"errors"
	"time"

	"github.com/CyL-Cly/CodexRM/p2p"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/google/uuid"
)

// NATDiagnosticResult mirrors Android NatDiagnosticResult (both peers' reports).
type NATDiagnosticResult struct {
	Local       *protocol.NATReport `json:"local,omitempty"`
	Agent       *protocol.NATReport `json:"agent,omitempty"`
	Reason      string              `json:"reason,omitempty"`
	UsesP2PStun bool                `json:"usesP2PStun"`
	RetryAtMs   int64               `json:"retryAtMs,omitempty"`
}

func (dev *deviceSession) diagnoseNAT(ctx context.Context) (NATDiagnosticResult, error) {
	dev.direct.natMu.Lock()
	defer dev.direct.natMu.Unlock()
	wasParked := dev.relay.isParked()
	defer func() {
		if wasParked {
			dev.direct.rescheduleLANDetach(10 * time.Second)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, protocol.NATDiagnosticWindow+3*time.Second)
	defer cancel()

	connOK, _, _ := dev.relay.status()
	if !connOK {
		// If relay was parked on LAN direct, wake it for this check.
		dev.relay.setParked(false)
		dev.relay.kick()
		deadline := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) {
			if c, _, _ := dev.relay.status(); c {
				connOK = true
				break
			}
			select {
			case <-ctx.Done():
				return NATDiagnosticResult{}, errors.New("中继未连接，无法执行 NAT 诊断")
			case <-time.After(200 * time.Millisecond):
			}
		}
		if !connOK {
			return NATDiagnosticResult{}, errors.New("中继未连接，无法执行 NAT 诊断")
		}
	}

	id := uuid.NewString()
	direct := dev.direct
	// Drain stale signals for other diagnostic IDs so channels don't clog.
	for {
		select {
		case <-direct.natSignals:
		default:
			goto drained
		}
	}
drained:

	sig := protocol.P2P(protocol.P2PKindDiagnose, id)
	if err := dev.relay.writeEnvelope(protocol.Envelope{Type: protocol.TypeP2P, P2P: sig}); err != nil {
		return NATDiagnosticResult{}, errors.New("无法发送 NAT 诊断请求")
	}

	var res NATDiagnosticResult
	localCh := make(chan protocol.NATReport, 1)
	startedLocal := false

	for res.Local == nil || res.Agent == nil {
		select {
		case <-ctx.Done():
			if res.Local == nil && res.Agent == nil {
				if res.Reason == "" {
					res.Reason = "NAT 诊断超时"
				}
				return res, nil
			}
			return res, nil
		case s := <-direct.natSignals:
			if s.ID != id {
				continue
			}
			switch s.Kind {
			case protocol.P2PKindDiagnoseError:
				res.Reason = s.Reason
				if s.NATRetryAfterMs > 0 {
					res.RetryAtMs = time.Now().Add(time.Duration(s.NATRetryAfterMs) * time.Millisecond).UnixMilli()
				}
				return res, nil
			case protocol.P2PKindDiagnoseStart:
				if !startedLocal {
					startedLocal = true
					res.UsesP2PStun = s.NATUsesP2PSTUN
					endpoints := append([]string(nil), s.STUN...)
					go func() {
						r := p2p.DiagnoseNAT(ctx, endpoints)
						localCh <- r
					}()
				}
			case protocol.P2PKindDiagnoseResult:
				if s.NATResult != nil && s.NATResult.Valid() {
					r := *s.NATResult
					res.Agent = &r
				}
			}
		case r := <-localCh:
			rr := r
			res.Local = &rr
		}
	}
	return res, nil
}
