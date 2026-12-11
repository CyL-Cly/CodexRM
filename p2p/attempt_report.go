package p2p

import "fmt"

// AttemptReport describes this endpoint's most recent signaled direct attempt.
// Only phase and counts, no peer IPs, ports, credentials or packet payloads.
// It is local diagnostic data, never part of the relay protocol.
type AttemptReport struct {
	Stage ConnState
	Punch PunchCounts
}

type PunchCounts struct {
	// Sent counts successful UDP writes during probing (not QUIC or the
	// subsequent confirm retries while waiting for RM's ready signal).
	Sent, Received, Rejected uint64
}

// FailureCode separates failures by the last phase reached. Rejected includes
// unrelated UDP datagrams (e.g. late STUN replies), not necessarily peer traffic.
func (r AttemptReport) FailureCode() string {
	switch r.Stage {
	case ConnPunching:
		if r.Punch.Received == 0 {
			return "punch_no_udp"
		}
		if r.Punch.Received == r.Punch.Rejected {
			return "punch_no_valid_udp"
		}
		return "punch_unconfirmed"
	case ConnPeerReady:
		return "peer_ready"
	case ConnTransport:
		return "quic_handshake"
	case ConnControl:
		return "control_stream"
	default:
		return "handshake"
	}
}

func (r AttemptReport) String() string {
	return fmt.Sprintf("stage=%s punch_tx=%d punch_rx=%d punch_rejected=%d", r.Stage, r.Punch.Sent, r.Punch.Received, r.Punch.Rejected)
}
