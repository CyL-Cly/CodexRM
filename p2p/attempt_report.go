package p2p

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
)

// AttemptReport describes this endpoint's most recent signaled direct attempt.
// Only phase, counts, flags, and sanitized causes: no peer IPs, ports, credentials or packet payloads.
// It is local diagnostic data, never part of the relay protocol.
type AttemptReport struct {
	Stage ConnState
	Punch PunchCounts

	// Cause is the sanitized terminal error cause (e.g. "context deadline exceeded").
	Cause string
	// WriteCause is the sanitized first UDP write error observed while probing.
	WriteCause string

	// Sockets is the number of local UDP sockets involved in probing.
	Sockets int
	// Targets and Local count peer candidates passed to probing after filtering
	// and any dual-NAT narrowing. IPv4 and IPv6 split Targets by family.
	Targets, Local, IPv4, IPv6 int
	// OfferedCands and OfferedLocal count candidates in the peer offer before
	// local family/on-link filtering.
	OfferedCands, OfferedLocal int
	// WriteErrors counts failed UDP writes during probing.
	WriteErrors uint64

	DualNAT         bool
	OutboundBlocked bool
	Passive         bool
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

// Detail returns privacy-safe diagnostic fields explaining why the attempt
// failed (or stopped), including why punch_tx might be zero.
func (r AttemptReport) Detail() string {
	return fmt.Sprintf("cause=%q write_cause=%q sockets=%d targets=%d local=%d ipv4=%d ipv6=%d offered_cands=%d offered_local=%d dual_nat=%t outbound_blocked=%t passive=%t write_errs=%d",
		r.Cause, r.WriteCause, r.Sockets, r.Targets, r.Local, r.IPv4, r.IPv6,
		r.OfferedCands, r.OfferedLocal, r.DualNAT, r.OutboundBlocked, r.Passive, r.WriteErrors)
}

func (r AttemptReport) String() string {
	return fmt.Sprintf("stage=%s punch_tx=%d punch_rx=%d punch_rejected=%d %s", r.Stage, r.Punch.Sent, r.Punch.Received, r.Punch.Rejected, r.Detail())
}

// causeString classifies an error without exposing addresses, ports, secrets,
// or packet data carried in net error strings. OS errno strings come from a
// fixed message catalog and do not contain addresses.
func causeString(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "context canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline exceeded"
	case errors.Is(err, ErrDualUnpredictableNAT):
		return "dual_unpredictable_nat"
	case errors.Is(err, ErrNoPeerCandidate):
		return "no_peer_candidate"
	case errors.Is(err, net.ErrClosed):
		return "net closed"
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno.Error()
	}
	e := err
	for e != nil {
		switch v := e.(type) {
		case *net.AddrError:
			return "*net.AddrError"
		case *net.OpError:
			e = v.Err
			continue
		case *os.SyscallError:
			e = v.Err
			continue
		case interface{ Unwrap() error }:
			e = v.Unwrap()
			continue
		}
		if s := safeCauseText(e.Error()); s != "" {
			return s
		}
		return fmt.Sprintf("%T", e)
	}
	return fmt.Sprintf("%T", err)
}

// safeCauseText rejects strings that could embed an address, port, hex key, or UUID.
func safeCauseText(s string) string {
	if s == "" || len(s) > 96 {
		return ""
	}
	for _, r := range s {
		if (r >= '0' && r <= '9') || r == '.' || r == ':' || r == '/' || r == '[' {
			return ""
		}
	}
	return s
}
