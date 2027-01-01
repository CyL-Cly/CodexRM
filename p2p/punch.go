package p2p

import (
	"context"
	"crypto/hmac"
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CyL-Cly/CodexRM/protocol"
)

const (
	punchPing           byte = 1
	punchSelected       byte = 2
	punchConfirm        byte = 3
	punchTick                = 5 * time.Millisecond
	candidateRetry           = 40 * time.Millisecond
	maxReplySources          = 128
	lanHeadStart             = 600 * time.Millisecond
	maxPunchSockets          = 256
	maxProbeTargets          = 2048
	dualNATPunchTimeout      = 8 * time.Second
	dualNATProbeTargets      = 100
	dualNATPunchSockets      = 32
)

// shouldGrowLocal reports whether this egress should open extra source ports.
// The primary rule is punchStrategy.GrowLocal (local random-symmetric). A
// client offer with no mapping hint still grows when some remote IPv4 path
// is not linear; that fallback is compatibility, not a confirmed NAT type.
func shouldGrowLocal(localMapping string, full, agent, dualNATPunch, allRemoteLinear bool) bool {
	if !full || (agent && !dualNATPunch) {
		return false
	}
	if punchStrategyFor(localMapping, protocol.P2PMappingStable, true, true).GrowLocal {
		return true
	}
	return !agent && localMapping == "" && !allRemoteLinear
}

func exactWindow(local, remote string) time.Duration {
	switch {
	case local == protocol.P2PMappingVaries || remote == protocol.P2PMappingVaries:
		return 120 * time.Millisecond
	case local == protocol.P2PMappingStable && remote == protocol.P2PMappingStable:
		return 800 * time.Millisecond
	case remote == protocol.P2PMappingLinear:
		return 200 * time.Millisecond
	default:
		return 250 * time.Millisecond
	}
}

var sharedIPv4 = netip.MustParsePrefix("100.64.0.0/10")

func canExpand(ip netip.Addr) bool {
	return ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !sharedIPv4.Contains(ip)
}

// predictedTargets lists a few ports at a repeated interval around candidates the
// peer already published. It does not claim to know the NAT's next allocation.
func predictedTargets(exact []netip.AddrPort, step int) []netip.AddrPort {
	if step < 1 || step > 32 {
		return nil
	}
	seen := make(map[netip.AddrPort]bool, len(exact))
	for _, a := range exact {
		seen[a] = true
	}
	var out []netip.AddrPort
	add := func(ip netip.Addr, port int) {
		if port < 1024 || port > 65535 || !canExpand(ip) {
			return
		}
		a := netip.AddrPortFrom(ip, uint16(port))
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	for n := 1; n <= 8; n++ {
		for _, a := range exact {
			add(a.Addr(), int(a.Port())+n*step)
			add(a.Addr(), int(a.Port())-n*step)
		}
	}
	return out
}

// Keep the existing distinct-port budget. Hints reorder guesses on a
// published candidate IP; they do not extend the budget or authorize a new IP.
func expandedTargets(exact []netip.AddrPort, step, budget int, hints map[netip.AddrPort]protocol.P2PMappingHint) []netip.AddrPort {
	seen := make(map[netip.AddrPort]bool, budget)
	var out []netip.AddrPort
	var ips []netip.Addr
	for _, a := range exact {
		seen[a] = true
		if canExpand(a.Addr()) && !slices.Contains(ips, a.Addr()) {
			ips = append(ips, a.Addr())
		}
	}
	if len(ips) == 0 {
		return nil
	}
	add := func(a netip.AddrPort) {
		if !seen[a] && len(seen) < budget {
			seen[a] = true
			out = append(out, a)
		}
	}
	const minPort = 1024
	for _, a := range predictedTargets(exact, step) {
		add(a)
	}
	// Search compact pools first, round-robin by distance across candidates.
	// Use the same slice of the budget as the generic neighborhood search.
	nearLimit := budget - budget/4
	for d := 1; d <= protocol.P2PMaxPortPoolSpan && len(seen) < nearLimit && len(hints) > 0; d++ {
		for _, a := range exact {
			h := hints[a]
			if h.PoolLow == 0 || !canExpand(a.Addr()) {
				continue
			}
			for _, port := range [...]int{int(a.Port()) + d, int(a.Port()) - d} {
				if port >= int(h.PoolLow) && port <= int(h.PoolHigh) && len(seen) < nearLimit {
					add(netip.AddrPortFrom(a.Addr(), uint16(port)))
				}
			}
		}
	}
	// Keep the short head start for small drifts. Interleave the remaining
	// neighborhood with random draws so offsets 17..64 still get a turn.
	headLimit := min(nearLimit, len(seen)+min(64*len(ips), 128))
	tail := len(out)
	for d := 1; d <= 64 && len(seen) < nearLimit; d++ {
		for _, a := range exact {
			if !canExpand(a.Addr()) {
				continue
			}
			for _, port := range [...]int{int(a.Port()) + d, int(a.Port()) - d} {
				if port >= minPort && port <= 65535 && len(seen) < nearLimit {
					add(netip.AddrPortFrom(a.Addr(), uint16(port)))
					if d <= 16 && len(seen) <= headLimit {
						tail = len(out)
					}
				}
			}
		}
	}
	// Reserve the neighbors in seen so random draws cannot duplicate them.
	neighbors := slices.Clone(out[tail:])
	out = out[:tail]
	for len(seen) < budget {
		p := uint16(minPort + rand.IntN(65536-minPort))
		before := len(out)
		for _, ip := range ips {
			add(netip.AddrPortFrom(ip, p))
		}
		n := min(len(out)-before, len(neighbors))
		out = append(out, neighbors[:n]...)
		neighbors = neighbors[n:]
	}
	return append(out, neighbors...)
}

type probe struct {
	socket int
	addr   netip.AddrPort
	kind   byte
}

type pingReplies map[netip.AddrPort]time.Time

// Exact-only and known non-spraying pairs keep the shared cooldown.
// An unknown peer can still be using a different mapping for each socket.
func (s *Session) perSourceReplies(hints map[netip.AddrPort]protocol.P2PMappingHint) bool {
	if s.disableFullPunch {
		return false
	}
	for _, h := range hints {
		if h.Mapping == "" || punchStrategyFor(s.mapping, h.Mapping, true, true).Spray {
			return true
		}
	}
	return len(hints) == 0
}

func (replied pingReplies) allow(addr netip.AddrPort, now time.Time) bool {
	if now.Before(replied[addr]) {
		return false
	}
	if len(replied) >= maxReplySources {
		maps.DeleteFunc(replied, func(_ netip.AddrPort, until time.Time) bool { return !now.Before(until) })
		if len(replied) >= maxReplySources {
			return false
		}
	}
	replied[addr] = now.Add(candidateRetry)
	return true
}

type punchPlan struct {
	socket  int
	targets []netip.AddrPort
	after   time.Time
	index   int
	spray   bool
}

// The first slot rotates through all ready plans. The extra slot rotates
// independently through sprays so it cannot skip or accelerate linear plans.
func probePlans(plans []punchPlan, next *[2]int, now time.Time, send func(int, byte, netip.AddrPort)) {
	var first *punchPlan
	for slot := range next {
		for range plans {
			plan := &plans[next[slot]]
			next[slot] = (next[slot] + 1) % len(plans)
			if now.Before(plan.after) || (slot == 1 && !plan.spray) {
				continue
			}
			if plan == first && len(plan.targets) == 1 {
				continue
			}
			send(plan.socket, punchPing, plan.targets[plan.index])
			plan.index = (plan.index + 1) % len(plan.targets)
			first = plan
			break
		}
	}
}

func (s *Session) localHint(socket int) string {
	if socket < len(s.paths) {
		return s.paths[socket].hint.Mapping
	}
	return s.mapping
}

func (s *Session) plans(order []int, targets []netip.AddrPort, hints map[netip.AddrPort]protocol.P2PMappingHint, publicAfter time.Time, override time.Duration, budget int) []punchPlan {
	type group struct {
		ip      netip.Addr
		mapping string
		step    int
	}
	grouped := make(map[group][]netip.AddrPort)
	var groups []group
	for _, addr := range targets {
		if !canExpand(addr.Addr()) {
			continue
		}
		hint := hints[addr]
		g := group{addr.Addr(), hint.Mapping, hint.Step}
		if len(grouped[g]) == 0 {
			groups = append(groups, g)
		}
		grouped[g] = append(grouped[g], addr)
	}
	var plans []punchPlan
	for _, socket := range order {
		if !supportsFamily(s.sockets[socket], false) {
			continue
		}
		for _, g := range groups {
			addrs := grouped[g]
			st := punchStrategyFor(s.localHint(socket), g.mapping, !s.disableFullPunch, s.agent || s.dualNATPunch)
			var expanded []netip.AddrPort
			if st.Predict {
				expanded = predictedTargets(addrs, g.step)
				// Preserve the linear strategy's set of ports, trying those in
				// an observed pool ahead of extrapolations outside the pools.
				var pools []protocol.P2PMappingHint
				for _, a := range addrs {
					if h := hints[a]; h.PoolLow != 0 && !slices.Contains(pools, h) {
						pools = append(pools, h)
					}
				}
				if len(pools) > 0 {
					inPool := func(a netip.AddrPort) bool {
						return slices.ContainsFunc(pools, func(h protocol.P2PMappingHint) bool {
							return h.PoolLow <= a.Port() && a.Port() <= h.PoolHigh
						})
					}
					slices.SortStableFunc(expanded, func(a, b netip.AddrPort) int {
						if inPool(a) == inPool(b) {
							return 0
						}
						if inPool(a) {
							return -1
						}
						return 1
					})
				}
			}
			if st.Spray {
				// Share the probing budget across source sockets and remote paths.
				expanded = append(expanded, expandedTargets(addrs, 0, len(addrs)+max(1, budget/(len(groups)*len(order))), hints)...)
			}
			if len(expanded) == 0 {
				continue
			}
			wait := exactWindow(s.localHint(socket), g.mapping)
			if override > 0 {
				wait = override
			}
			plans = append(plans, punchPlan{socket: socket, targets: expanded, after: publicAfter.Add(wait), spray: st.Spray})
		}
	}
	return plans
}

func (s *Session) punchPaths(ctx context.Context, targets, local []netip.AddrPort, hints map[netip.AddrPort]protocol.P2PMappingHint, exactFor time.Duration, dualNAT bool) (int, netip.AddrPort, error) {
	role, other := byte(1), byte(2)
	if s.agent {
		role, other = other, role
	}
	packet, expected := [4][]byte{}, [4][]byte{}
	for _, kind := range [...]byte{punchPing, punchSelected, punchConfirm} {
		packet[kind], expected[kind] = s.packet(role, kind), s.packet(other, kind)
	}
	var wg sync.WaitGroup
	var received, rejected atomic.Uint64
	var sent, writeErrs uint64 // Only the punch loop writes to the socket.
	var writeCause string
	stop := make(chan struct{})
	defer func() {
		close(stop)
		for _, c := range s.sockets {
			if c != nil {
				_ = c.SetReadDeadline(time.Now())
			}
		}
		wg.Wait()
		s.stateMu.Lock()
		s.report.Punch = PunchCounts{Sent: sent, Received: received.Load(), Rejected: rejected.Load()}
		s.report.WriteErrors = writeErrs
		s.report.WriteCause = writeCause
		s.report.Sockets = len(s.sockets)
		s.stateMu.Unlock()
		for _, c := range s.sockets {
			if c != nil {
				_ = c.SetReadDeadline(time.Time{})
			}
		}
	}()
	events := make(chan probe, 1024)
	localIPs := make(map[netip.Addr]bool)
	var ipv4, ipv6 []netip.AddrPort
	for _, a := range targets {
		if a.Addr().Is4() {
			ipv4 = append(ipv4, a)
		} else {
			ipv6 = append(ipv6, a)
		}
	}
	for _, a := range local {
		localIPs[a.Addr()] = true
	}
	passive := s.agent && len(targets) == 0 && len(local) == 0
	s.stateMu.Lock()
	s.report.Sockets = len(s.sockets)
	s.report.Targets = len(targets)
	s.report.Local = len(local)
	s.report.IPv4 = len(ipv4)
	s.report.IPv6 = len(ipv6)
	s.report.Passive = passive
	s.report.DualNAT = dualNAT
	s.stateMu.Unlock()
	listen := func(i int, c *net.UDPConn) {
		if c == nil {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			var buf [64]byte
			for {
				n, from, err := c.ReadFromUDPAddrPort(buf[:])
				if err != nil {
					return
				}
				received.Add(1) // Count before filtering so silence is distinguishable from rejection.
				from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
				if n != 38 || (!from.Addr().IsGlobalUnicast() && !from.Addr().IsLoopback()) {
					rejected.Add(1)
					continue
				}
				kind := buf[5]
				if kind == 0 || kind > punchConfirm || !hmac.Equal(expected[kind], buf[:n]) {
					rejected.Add(1)
					continue
				}
				// The session MAC authenticates an otherwise unknown source. Its observed
				// address may be the only usable mapping when NAT egress varies by destination.
				select {
				case <-stop:
					return
				case events <- probe{i, from, kind}:
				default:
				}
			}
		}()
	}
	// Drain early peer probes while building the plans.
	order := s.rankedPaths()
	pathSockets := len(order)
	for _, i := range order {
		if i >= 0 && i < len(s.sockets) {
			listen(i, s.sockets[i])
		}
	}
	send := func(socket int, kind byte, dst netip.AddrPort) {
		if socket < 0 || socket >= len(s.sockets) || s.sockets[socket] == nil {
			writeErrs++
			if writeCause == "" {
				writeCause = "socket unavailable"
			}
			return
		}
		if _, err := s.sockets[socket].WriteToUDPAddrPort(packet[kind], dst); err == nil {
			sent++
		} else {
			writeErrs++
			if writeCause == "" {
				writeCause = causeString(err)
			}
		}
	}
	pingAll := func(socket int, addrs []netip.AddrPort) {
		for _, a := range addrs {
			send(socket, punchPing, a)
		}
	}
	tick := time.NewTicker(punchTick)
	defer tick.Stop()
	publicAfter := time.Now()
	if len(local) > 0 {
		headStart := lanHeadStart
		// Never let the LAN head start consume most of a nearly expired attempt budget.
		if deadline, ok := ctx.Deadline(); ok {
			if rem := time.Until(deadline); rem > 0 && headStart > rem/2 {
				headStart = rem / 2
			}
		}
		publicAfter = publicAfter.Add(headStart)
	}
	var nextPrimary, nextLocal, nextSelect, nextRepeat time.Time
	replied := make(pingReplies)
	perSourceReplies := s.perSourceReplies(hints)
	var lastSelected probe
	extraIndex := pathSockets
	probeBudget, socketLimit := maxProbeTargets, maxPunchSockets
	if dualNAT {
		probeBudget, socketLimit = dualNATProbeTargets, dualNATPunchSockets
	}
	publicRetry := candidateRetry
	if pathSockets*len(targets) > 1 {
		publicRetry = 100 * time.Millisecond
	}
	plans := s.plans(order, ipv4, hints, publicAfter, exactFor, probeBudget)
	nextPlan := [2]int{0, len(plans) / 2}
	var growPaths []int
	var growTargets []netip.AddrPort
	allLinear := true
	for _, addr := range ipv4 {
		if canExpand(addr.Addr()) {
			growTargets = append(growTargets, addr)
			allLinear = allLinear && hints[addr].Mapping == protocol.P2PMappingLinear
		}
	}
	for _, i := range order {
		if !supportsFamily(s.sockets[i], false) {
			continue
		}
		// Grow extra local ports when the NAT-pair strategy says so.
		// Linear and cone mappings stay on the sockets already bound.
		if shouldGrowLocal(s.localHint(i), !s.disableFullPunch, s.agent, s.dualNATPunch, allLinear) {
			growPaths = append(growPaths, i)
		}
	}
	if s.agent {
		// Keep unsolicited Agent traffic bounded. Old clients do not reply
		// to a ping from a new source socket.
		socketLimit = min(socketLimit, dualNATPunchSockets)
	}
	growAfter := publicAfter.Add(exactWindow(s.mapping, ""))
	if exactFor > 0 {
		growAfter = publicAfter.Add(exactFor)
	}
	// Preflight gates only speculative probes and additional source ports.
	// Never hold up exact, LAN or authenticated inbound traffic on TCP DNS.
	var preflight <-chan bool
	if s.preflight != nil && (len(plans) > 0 || (len(growPaths) > 0 && len(growTargets) > 0)) {
		checkCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		result := make(chan bool, 1)
		preflight = result
		go func() { result <- s.preflight(checkCtx) }()
	}
	nextGrow := 0
	// A candidate is only nominated after a confirm from that endpoint. Keep
	// probing meanwhile so a half-open pair cannot starve the other candidates.
	pending := make(map[probe]time.Time)
	const nominationLifetime = 2 * time.Second
	for {
		select {
		case <-ctx.Done():
			return -1, netip.AddrPort{}, fmt.Errorf("%w (sockets=%d): %w", ErrUDPPunch, len(s.sockets), ctx.Err())
		case blocked := <-preflight:
			preflight = nil
			if blocked {
				plans, growPaths = nil, nil
				perSourceReplies = false
				s.stateMu.Lock()
				s.report.OutboundBlocked = true
				s.stateMu.Unlock()
			}
		case e := <-events:
			now := time.Now()
			// LAN head start delays new public pings only; never drop an
			// authenticated nomination or confirmation from a public path.
			if now.Before(publicAfter) && !localIPs[e.addr.Addr()] && e.kind != punchSelected && e.kind != punchConfirm {
				continue
			}
			if !s.agent {
				if e.kind == punchSelected {
					send(e.socket, punchConfirm, e.addr)
					return e.socket, e.addr, nil
				}
				if s.dualNATPunch && e.kind == punchPing {
					// An authenticated ping may arrive from a different mapping
					// than the address the Agent observed during STUN.
					source := e.addr
					if !perSourceReplies {
						source = netip.AddrPort{}
					}
					if replied.allow(source, now) {
						send(e.socket, punchPing, e.addr)
					}
				}
				continue
			}
			nominee := probe{socket: e.socket, addr: e.addr}
			last := pending[nominee]
			if e.kind == punchConfirm && !last.IsZero() && now.Sub(last) < nominationLifetime {
				return e.socket, e.addr, nil
			}
			if e.kind != punchPing || now.Before(nextSelect) || now.Sub(last) < 100*time.Millisecond {
				continue
			}
			for a, sent := range pending {
				if now.Sub(sent) >= nominationLifetime {
					delete(pending, a)
				}
			}
			send(e.socket, punchSelected, e.addr)
			pending[nominee] = now
			// When there are no verified targets, only reply to incoming pings.
			if !passive {
				lastSelected = nominee
				nextRepeat = now.Add(100 * time.Millisecond)
			}
			nextSelect = now.Add(20 * time.Millisecond)
		case <-tick.C:
			now := time.Now()
			if lastSelected.addr.IsValid() && !now.Before(nextRepeat) && now.Sub(pending[lastSelected]) < nominationLifetime {
				send(lastSelected.socket, punchSelected, lastSelected.addr)
				nextRepeat = now.Add(100 * time.Millisecond)
			}
			if len(local) > 0 && !now.Before(nextLocal) {
				for _, i := range order {
					for _, a := range local {
						if i == 0 || (i < len(s.paths) && s.paths[i].source.LAN && onLinkIPv4(a.Addr(), []netip.Prefix{s.paths[i].source.Prefix})) {
							send(i, punchPing, a)
						}
					}
				}
				nextLocal = now.Add(candidateRetry)
			}
			if now.Before(publicAfter) {
				continue
			}
			if !now.Before(nextPrimary) {
				for _, i := range order {
					if supportsFamily(s.sockets[i], false) {
						pingAll(i, ipv4)
					}
					if supportsFamily(s.sockets[i], true) {
						pingAll(i, ipv6)
					}
				}
				nextPrimary = now.Add(publicRetry)
			}
			if preflight != nil {
				continue
			}
			probePlans(plans, &nextPlan, now, send)
			if len(growTargets) == 0 || now.Before(growAfter) {
				continue
			}
			// Vary the local UDP port on the same pinned source network. A stable
			// local mapping uses the original socket and needs no extra source ports.
			if len(growPaths) > 0 && len(s.sockets) < socketLimit {
				n := nextGrow % len(growPaths)
				i := growPaths[n]
				var c *net.UDPConn
				var err error
				if i != 0 && i < len(s.paths) {
					c, err = listenSource(ctx, s.paths[i].source)
					if err == nil {
						s.sockets = append(s.sockets, c)
					}
				} else {
					c, err = s.openSocket()
				}
				if err == nil {
					nextGrow++
					i = len(s.sockets) - 1
					listen(i, c)
					pingAll(i, growTargets)
					continue
				}
				growPaths = slices.Delete(growPaths, n, n+1)
			}
			if len(s.sockets) > pathSockets {
				pingAll(extraIndex, growTargets)
				extraIndex = pathSockets + (extraIndex-pathSockets+1)%(len(s.sockets)-pathSockets)
			}
		}
	}
}
