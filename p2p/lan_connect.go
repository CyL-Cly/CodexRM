package p2p

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/quic-go/quic-go"
)

// LANPort is shared by equal-size discovery probes and authenticated QUIC.
const LANPort = 37340
const lanALPN = "codexrm-lan/1"
const lanNonceSize = 16
const lanAuthTimeout = 2 * time.Second

// The first byte has the QUIC fixed bit clear so the transport delivers these
// packets to ReadNonQUICPacket, never to the QUIC handshake parser.
var lanProbe = []byte("\x00CodexRM-LAN-1?")
var lanReply = []byte("\x00CodexRM-LAN-1!")

// LANListener accepts only on-link IPv4 peers. Discovery responses contain no
// device names or credentials; the source address is just an untrusted hint.
type LANListener struct {
	udp       *net.UDPConn
	transport *quic.Transport
	listener  *quic.Listener
	onLink    func(netip.Addr) bool
}

type lanPacketConn struct {
	// Do not expose the UDP OOB fast path, which would bypass ReadFrom's ACL.
	net.PacketConn
	onLink func(netip.Addr) bool
}

func (c lanPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.PacketConn.ReadFrom(b)
		if err != nil || c.onLink(addr.(*net.UDPAddr).AddrPort().Addr().Unmap()) {
			return n, addr, err
		}
	}
}

// Delegate buffer sizing without exposing SyscallConn or ReadMsgUDP/WriteMsgUDP:
// quic-go sizes buffers via these methods, then falls back to basicConn so all
// inbound packets still pass through ReadFrom's on-link ACL.
func (c lanPacketConn) SetReadBuffer(size int) error {
	if u, ok := c.PacketConn.(interface{ SetReadBuffer(int) error }); ok {
		return u.SetReadBuffer(size)
	}
	return errors.New("packet conn does not support SetReadBuffer")
}

func (c lanPacketConn) SetWriteBuffer(size int) error {
	if u, ok := c.PacketConn.(interface{ SetWriteBuffer(int) error }); ok {
		return u.SetWriteBuffer(size)
	}
	return errors.New("packet conn does not support SetWriteBuffer")
}

func ListenLAN(ctx context.Context) (*LANListener, error) {
	var prefixes atomic.Pointer[[]netip.Prefix]
	refresh := func() {
		var local []netip.Prefix
		for _, src := range sourceInterfaces() {
			p := src.Prefix
			if src.LAN && IsLANIPv4(p.Addr()) && p.Bits() > 0 && p.Bits() < 32 {
				local = append(local, p)
			}
		}
		prefixes.Store(&local)
	}
	refresh()
	listener, err := listenLAN(netip.AddrPortFrom(netip.IPv4Unspecified(), LANPort), func(ip netip.Addr) bool {
		return onLinkIPv4(ip, *prefixes.Load())
	})
	if err != nil {
		return nil, err
	}
	go func() {
		defer listener.Close()
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				refresh()
			}
		}
	}()
	return listener, nil
}

func listenLAN(addr netip.AddrPort, onLink func(netip.Addr) bool) (*LANListener, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	cert := &x509.Certificate{NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, public, private)
	if err != nil {
		return nil, err
	}
	udp, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(addr))
	if err != nil {
		return nil, err
	}
	transport := &quic.Transport{Conn: lanPacketConn{PacketConn: udp, onLink: onLink}}
	listener, err := transport.Listen(&tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{lanALPN},
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: private}}}, lanQUICConfig(agentIncomingStreams))
	if err != nil {
		_ = transport.Close()
		_ = udp.Close()
		return nil, err
	}
	return &LANListener{udp: udp, transport: transport, listener: listener, onLink: onLink}, nil
}

func lanQUICConfig(streams int64) *quic.Config {
	return &quic.Config{HandshakeIdleTimeout: lanAuthTimeout, MaxIdleTimeout: 8 * time.Second,
		KeepAlivePeriod: 2 * time.Second, MaxIncomingStreams: streams, MaxIncomingUniStreams: -1}
}

func (l *LANListener) Close() {
	_ = l.listener.Close()
	_ = l.transport.Close()
	_ = l.udp.Close()
}

// Serve transfers ownership only after mutual authentication. onLink owns the
// link until it returns. The lookup must check both pairing and authorization.
func (l *LANListener) Serve(ctx context.Context, lookup func(string) (securechannel.Key, bool), onLink func(string, *Link)) error {
	go l.respond(ctx)
	slots := make(chan struct{}, 16)
	for {
		conn, err := l.listener.Accept(ctx)
		if err != nil {
			return err
		}
		select {
		case slots <- struct{}{}:
			go func() {
				client, link, err := l.authenticate(ctx, conn, lookup)
				<-slots
				if err != nil {
					_ = conn.CloseWithError(0, "")
					return
				}
				defer link.Close()
				onLink(client, link)
			}()
		default:
			_ = conn.CloseWithError(0, "")
		}
	}
}

func (l *LANListener) respond(ctx context.Context) {
	buf := make([]byte, len(lanProbe)+lanNonceSize+1)
	var window time.Time
	count := 0
	for {
		n, peer, err := l.transport.ReadNonQUICPacket(ctx, buf)
		if err != nil {
			return
		}
		if n != len(lanProbe)+lanNonceSize || !bytes.Equal(buf[:len(lanProbe)], lanProbe) {
			continue
		}
		now := time.Now()
		if now.Sub(window) >= time.Second {
			window, count = now, 0
		}
		if count >= 64 {
			continue
		}
		count++
		copy(buf, lanReply)
		_, _ = l.transport.WriteTo(buf[:n], peer)
	}
}

func lanProof(state tls.ConnectionState, key securechannel.Key, client, role string) ([]byte, error) {
	// The exporter binds the proof to this exact TLS session. A forged
	// discovery reply or a TLS-terminating forwarder cannot prove possession.
	binding, err := state.ExportKeyingMaterial("EXPORTER-CodexRM-LAN-v1", nil, sha256.Size)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte(role + "\x00" + client + "\x00"))
	mac.Write(binding)
	return mac.Sum(nil), nil
}

func (l *LANListener) authenticate(ctx context.Context, conn *quic.Conn, lookup func(string) (securechannel.Key, bool)) (string, *Link, error) {
	ctx, cancel := context.WithTimeout(ctx, lanAuthTimeout)
	defer cancel()
	ip := conn.RemoteAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()
	if !l.onLink(ip) {
		return "", nil, errors.New("LAN peer not on-link")
	}
	stream, err := conn.AcceptStream(ctx)
	if err != nil {
		return "", nil, err
	}
	deadline, _ := ctx.Deadline()
	_ = stream.SetDeadline(deadline)
	var hello [1 + 40 + sha256.Size]byte // cli_ + UUID + proof
	if _, err := io.ReadFull(stream, hello[:]); err != nil {
		return "", nil, err
	}
	client := string(hello[1:41])
	if hello[0] != 1 || !securechannel.ValidClient(client) {
		return "", nil, errors.New("invalid LAN client")
	}
	key, allowed := lookup(client)
	if !allowed {
		return "", nil, errors.New("LAN client not authorized")
	}
	expected, err := lanProof(conn.ConnectionState().TLS, key, client, "client")
	if err != nil || !hmac.Equal(expected, hello[41:]) {
		return "", nil, errors.New("invalid LAN client proof")
	}
	reply, err := lanProof(conn.ConnectionState().TLS, key, client, "agent")
	if err != nil {
		return "", nil, err
	}
	if _, err = stream.Write(reply); err != nil {
		return "", nil, err
	}
	_ = stream.SetDeadline(time.Time{})
	return client, &Link{lan: true, conn: conn, stream: stream, udp: l.udp, sharedSocket: true}, nil
}

// DialLAN tries a previously authenticated address and subnet discovery in
// parallel. The caller owns the returned link and supplies the race deadline.
func DialLAN(ctx context.Context, sources []Source, cached netip.Addr, client string, key securechannel.Key) (*Link, error) {
	if !securechannel.ValidClient(client) {
		return nil, errors.New("invalid LAN client")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	winner := make(chan *Link)
	count := 0
	for _, src := range orderSources(sources, false) {
		if !src.LAN || !IsLANIPv4(src.Prefix.Addr()) || src.Prefix.Bits() < 1 || src.Prefix.Bits() > 31 {
			continue
		}
		count++
		if count > 4 {
			break
		}
		go func() {
			seen := make(map[netip.Addr]bool)
			offer := func(ip netip.Addr) {
				if len(seen) >= 6 || seen[ip] || !onLinkIPv4(ip, []netip.Prefix{src.Prefix}) {
					return
				}
				seen[ip] = true
				go func() {
					link, err := dialLANPeer(ctx, src, netip.AddrPortFrom(ip, LANPort), client, key)
					if err != nil {
						return
					}
					select {
					case winner <- link:
					case <-ctx.Done():
						link.Close()
					}
				}()
			}
			offer(cached)
			discoverLAN(ctx, src, offer)
		}()
	}
	if count == 0 {
		return nil, errors.New("no local network candidate")
	}
	select {
	case link := <-winner:
		return link, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func dialLANPeer(ctx context.Context, source Source, addr netip.AddrPort, client string, key securechannel.Key) (*Link, error) {
	udp, err := listenSource(ctx, source)
	if err != nil {
		return nil, err
	}
	tr := &quic.Transport{Conn: udp}
	link := &Link{lan: true, trans: tr, udp: udp, path: PathInfo{Network: source.Network, Adapter: source.Adapter, Channel: channelPhysical}}
	ok := false
	defer func() {
		if !ok {
			if link.conn != nil {
				link.Close()
			} else {
				_ = tr.Close()
				_ = udp.Close()
			}
		}
	}()
	// A discovery address isn't trusted. Self-signed TLS has no PKI identity;
	// no business data is sent until the TLS-bound pairing proof succeeds.
	link.conn, err = tr.Dial(ctx, net.UDPAddrFromAddrPort(addr), &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{lanALPN}, InsecureSkipVerify: true}, lanQUICConfig(clientIncomingStreams))
	if err != nil {
		return nil, err
	}
	link.stream, err = link.conn.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	if deadline, set := ctx.Deadline(); set {
		_ = link.stream.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = link.stream.SetDeadline(time.Now()) })
	defer stop()
	proof, err := lanProof(link.conn.ConnectionState().TLS, key, client, "client")
	if err != nil {
		return nil, err
	}
	if _, err = link.stream.Write(append(append([]byte{1}, client...), proof...)); err != nil {
		return nil, err
	}
	var reply [sha256.Size]byte
	if _, err = io.ReadFull(link.stream, reply[:]); err != nil {
		return nil, err
	}
	expected, err := lanProof(link.conn.ConnectionState().TLS, key, client, "agent")
	if err != nil || !hmac.Equal(expected, reply[:]) {
		return nil, errors.New("invalid LAN agent proof")
	}
	if !stop() || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	_ = link.stream.SetDeadline(time.Time{})
	ok = true
	return link, nil
}

func discoverLAN(ctx context.Context, src Source, found func(netip.Addr)) {
	if src.Prefix.Bits() > 30 {
		return
	}
	address := src.Prefix.Addr().As4()
	mask := uint32(1)<<(32-src.Prefix.Bits()) - 1
	binary.BigEndian.PutUint32(address[:], binary.BigEndian.Uint32(address[:])|mask)
	broadcast := netip.AddrFrom4(address)
	if !broadcast.IsPrivate() {
		return
	}
	udp, err := listenSource(ctx, src)
	if err != nil {
		return
	}
	defer udp.Close()
	stop := context.AfterFunc(ctx, func() { _ = udp.Close() })
	defer stop()
	probe := append(append([]byte(nil), lanProbe...), make([]byte, lanNonceSize)...)
	if _, err = rand.Read(probe[len(lanProbe):]); err != nil {
		return
	}
	dst := netip.AddrPortFrom(broadcast, LANPort)
	buf := make([]byte, len(probe)+1)
	for ctx.Err() == nil {
		if _, err = udp.WriteToUDPAddrPort(probe, dst); err != nil {
			return
		}
		_ = udp.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		for {
			n, peer, err := udp.ReadFromUDPAddrPort(buf)
			if err != nil {
				break
			}
			if peer.Port() == LANPort && n == len(probe) && bytes.Equal(buf[:len(lanReply)], lanReply) &&
				bytes.Equal(buf[len(lanReply):n], probe[len(lanProbe):]) {
				found(peer.Addr())
			}
		}
	}
}
