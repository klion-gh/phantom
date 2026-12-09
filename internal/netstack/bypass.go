package netstack

import (
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"

	"phantom/internal/diag"
)

// "Приложения мимо VPN": programs whose traffic never rides the tunnel,
// whatever the site rules say - remote desktops, game streaming and the like.
//
// Sending such a flow direct isn't enough for them. They connect peer to peer
// over UDP: each side learns its public address and port from a STUN server,
// the two swap them, and each sends to the other's. A direct flow here is one
// socket per destination, so the port the STUN server saw is not the port the
// peer's packets have to reach, and the peer's packets - from an address the
// app never sent to - have no socket to arrive at. To the app that is a
// symmetric NAT, and hole punching through one fails ("something is
// preventing Parsec from connecting").
//
// So a bypassed app's UDP gets a cone instead: one outside socket per app
// socket, sending to any destination and taking packets from any - the
// mapping an ordinary home router gives it. Packets from a peer the app
// hasn't sent to yet are written to the device as if they had arrived on the
// TUN interface; the app's reply opens a flow on the same outside socket.

// AppBypassFunc reports whether a flow the router would tunnel belongs to an
// app listed under "Приложения мимо VPN", which sends it direct. source is the
// flow's own "ip:port" as the device sent it. Consulted once per new flow.
type AppBypassFunc func(network, source, target string) bool

// ConeListener opens an unconnected IPv4 UDP socket outside the tunnel (bound
// to the physical interface, like DirectDialer's sockets).
type ConeListener func() (net.PacketConn, error)

// coneLinger is how long an outside socket outlives its last flow: a peer
// may answer a STUN exchange that has finished, and its packets need the
// socket the STUN server saw.
const coneLinger = 2 * time.Minute

// SetAppBypass installs the "Приложения мимо VPN" check and the way to open
// the outside sockets for their UDP. nil fn removes it.
func (t *Tunnel) SetAppBypass(fn AppBypassFunc, listen ConeListener) {
	t.sessionMu.Lock()
	t.appBypass, t.coneListen = fn, listen
	t.sessionMu.Unlock()
}

func (t *Tunnel) currentAppBypass() (AppBypassFunc, ConeListener) {
	t.sessionMu.Lock()
	defer t.sessionMu.Unlock()
	return t.appBypass, t.coneListen
}

// coneSock is the outside socket for one app socket (source).
type coneSock struct {
	t      *Tunnel
	source netip.AddrPort
	pc     net.PacketConn

	mu     sync.Mutex
	flows  map[netip.AddrPort]*coneFlow
	linger *time.Timer
	closed bool
}

// coneFlow is one destination of a coneSock, as the io.ReadWriteCloser a
// flow is spliced with.
type coneFlow struct {
	s    *coneSock
	peer netip.AddrPort
	in   chan []byte
	done chan struct{}
	once sync.Once
}

func (f *coneFlow) Read(p []byte) (int, error) {
	select {
	case b := <-f.in:
		return copy(p, b), nil
	case <-f.done:
		return 0, net.ErrClosed
	}
}

func (f *coneFlow) Write(p []byte) (int, error) {
	select {
	case <-f.done:
		return 0, net.ErrClosed
	default:
	}
	return f.s.pc.WriteTo(p, net.UDPAddrFromAddrPort(f.peer))
}

func (f *coneFlow) Close() error {
	f.once.Do(func() {
		close(f.done)
		f.s.release(f)
	})
	return nil
}

// openCone returns the flow from source to target over source's outside
// socket, opening the socket if this is its first flow. Only for IPv4 - the
// injected packets are IPv4 - and nil, false otherwise or when the socket
// can't be opened, so the caller falls back to an ordinary direct flow.
func (t *Tunnel) openCone(source, target string, listen ConeListener) (*coneFlow, bool) {
	src, err1 := netip.ParseAddrPort(source)
	dst, err2 := netip.ParseAddrPort(target)
	if err1 != nil || err2 != nil {
		return nil, false
	}
	src = netip.AddrPortFrom(src.Addr().Unmap(), src.Port())
	dst = netip.AddrPortFrom(dst.Addr().Unmap(), dst.Port())
	if !src.Addr().Is4() || !dst.Addr().Is4() {
		return nil, false
	}

	t.coneMu.Lock()
	defer t.coneMu.Unlock()
	if t.cones == nil {
		t.cones = map[netip.AddrPort]*coneSock{}
	}
	s := t.cones[src]
	if s == nil {
		pc, err := listen()
		if err != nil {
			diag.Event(diag.CatNet, "coneListenFail", "err", err.Error())
			return nil, false
		}
		s = &coneSock{t: t, source: src, pc: pc, flows: map[netip.AddrPort]*coneFlow{}}
		t.cones[src] = s
		go s.readLoop()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.linger != nil {
		s.linger.Stop()
		s.linger = nil
	}
	if old := s.flows[dst]; old != nil {
		// The app opened the same pair again (its last flow idled out on
		// one side only): the new one takes over the replies.
		delete(s.flows, dst)
	}
	f := &coneFlow{s: s, peer: dst, in: make(chan []byte, 64), done: make(chan struct{})}
	s.flows[dst] = f
	return f, true
}

func (s *coneSock) release(f *coneFlow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flows[f.peer] == f {
		delete(s.flows, f.peer)
	}
	if len(s.flows) == 0 && !s.closed && s.linger == nil {
		s.linger = time.AfterFunc(coneLinger, s.closeIfIdle)
	}
}

func (s *coneSock) closeIfIdle() {
	s.mu.Lock()
	idle := len(s.flows) == 0 && !s.closed
	s.linger = nil
	s.mu.Unlock()
	if idle {
		s.close()
	}
}

func (s *coneSock) close() {
	s.t.coneMu.Lock()
	if s.t.cones[s.source] == s {
		delete(s.t.cones, s.source)
	}
	s.t.coneMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	flows := s.flows
	s.flows = map[netip.AddrPort]*coneFlow{}
	if s.linger != nil {
		s.linger.Stop()
	}
	s.mu.Unlock()
	s.pc.Close()
	for _, f := range flows {
		f.once.Do(func() { close(f.done) })
	}
}

// readLoop hands each packet to the flow for its sender or, from a sender
// the app hasn't sent to, writes it to the device directly.
func (s *coneSock) readLoop() {
	defer s.close()
	buf := make([]byte, 65535)
	for {
		n, addr, err := s.pc.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			// Windows reports an ICMP port unreachable for an earlier send
			// as an error on the next read; the socket is still fine.
			if isConnReset(err) {
				continue
			}
			return
		}
		ua, ok := addr.(*net.UDPAddr)
		if !ok {
			continue
		}
		peer := ua.AddrPort()
		peer = netip.AddrPortFrom(peer.Addr().Unmap(), peer.Port())
		s.mu.Lock()
		f := s.flows[peer]
		if f == nil && s.linger != nil {
			// Someone still talking to an idle socket keeps it.
			s.linger.Reset(coneLinger)
		}
		s.mu.Unlock()
		if f != nil {
			b := append([]byte(nil), buf[:n]...)
			select {
			case f.in <- b:
			default: // the app isn't reading: drop, as a full queue would
			}
			continue
		}
		if peer.Addr().Is4() {
			s.t.injectUDP4(peer, s.source, buf[:n])
		}
	}
}

// injectUDP4 writes a UDP datagram from src to dst out of the TUN device, as
// if it had arrived from the network.
func (t *Tunnel) injectUDP4(src, dst netip.AddrPort, payload []byte) {
	const ipLen = header.IPv4MinimumSize
	udpLen := header.UDPMinimumSize + len(payload)
	if ipLen+udpLen > 0xffff {
		return
	}
	buf := make([]byte, ipLen+udpLen)
	srcAddr := tcpip.AddrFrom4(src.Addr().As4())
	dstAddr := tcpip.AddrFrom4(dst.Addr().As4())
	ip := header.IPv4(buf)
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(len(buf)),
		TTL:         64,
		Protocol:    uint8(header.UDPProtocolNumber),
		SrcAddr:     srcAddr,
		DstAddr:     dstAddr,
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	u := header.UDP(buf[ipLen:])
	u.Encode(&header.UDPFields{SrcPort: src.Port(), DstPort: dst.Port(), Length: uint16(udpLen)})
	copy(u.Payload(), payload)
	xsum := header.PseudoHeaderChecksum(header.UDPProtocolNumber, srcAddr, dstAddr, uint16(udpLen))
	xsum = checksum.Checksum(payload, xsum)
	u.SetChecksum(^u.CalculateChecksum(xsum))

	if t.netstack == nil {
		return
	}
	if err := t.netstack.WriteRawPacket(tunNICID, ipv4.ProtocolNumber, buffer.MakeWithData(buf)); err != nil {
		t.stats.coneInjectFail.Add(1)
		return
	}
	t.stats.coneInjected.Add(1)
}

// closeCones closes every outside socket - on Stop.
func (t *Tunnel) closeCones() {
	t.coneMu.Lock()
	socks := make([]*coneSock, 0, len(t.cones))
	for _, s := range t.cones {
		socks = append(socks, s)
	}
	t.coneMu.Unlock()
	for _, s := range socks {
		s.close()
	}
}
