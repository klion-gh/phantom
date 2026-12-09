package netstack

import (
	"context"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
)

// What makes peer-to-peer apps (Parsec) work while they bypass the VPN: one
// app socket talks to every peer from one outside port, and a packet from a
// peer the app never sent to still reaches it, written to the device.
func TestBypassedAppUDPIsACone(t *testing.T) {
	ep := channel.New(64, 1500, "")
	tun, err := New(nil, ep, 1500)
	if err != nil {
		t.Fatal(err)
	}
	defer tun.Stop()

	tun.SetRouting(
		func(network, target string) RouteDecision { return RouteTunnel },
		func(network, target string) (io.ReadWriteCloser, error) {
			t.Error("a bypassed UDP flow should use the cone, not a per-destination socket")
			return nil, net.ErrClosed
		},
	)
	const app = "10.255.0.2:40000"
	tun.SetAppBypass(
		func(network, source, target string) bool { return source == app },
		func() (net.PacketConn, error) { return net.ListenPacket("udp4", "127.0.0.1:0") },
	)

	stun, _ := net.ListenPacket("udp4", "127.0.0.1:0")
	peer, _ := net.ListenPacket("udp4", "127.0.0.1:0")
	stranger, _ := net.ListenPacket("udp4", "127.0.0.1:0")
	defer stun.Close()
	defer peer.Close()
	defer stranger.Close()

	toStun := tun.openRemote("udp", app, stun.LocalAddr().String())
	toPeer := tun.openRemote("udp", app, peer.LocalAddr().String())
	if toStun == nil || toPeer == nil {
		t.Fatal("bypassed flows did not open")
	}
	toStun.Write([]byte("binding request"))
	toPeer.Write([]byte("hello"))

	buf := make([]byte, 100)
	stun.SetReadDeadline(time.Now().Add(time.Second))
	_, fromApp1, err := stun.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	peer.SetReadDeadline(time.Now().Add(time.Second))
	_, fromApp2, err := peer.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	if fromApp1.String() != fromApp2.String() {
		t.Fatalf("one app socket showed two outside ports: %s and %s", fromApp1, fromApp2)
	}

	// A reply from a destination comes back on its flow.
	peer.WriteTo([]byte("hi back"), fromApp2)
	got := make([]byte, 100)
	n, err := readWithin(toPeer, got, time.Second)
	if err != nil || string(got[:n]) != "hi back" {
		t.Fatalf("reply on the flow: %q, %v", got[:n], err)
	}

	// A packet from someone the app never sent to is written to the device,
	// from that someone to the app's own socket.
	stranger.WriteTo([]byte("punch"), fromApp1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	pkt := ep.ReadContext(ctx)
	if pkt == nil {
		t.Fatal("nothing was written to the device")
	}
	defer pkt.DecRef()
	raw := pkt.ToView().AsSlice()
	ip := header.IPv4(raw)
	if !ip.IsValid(len(raw)) || ip.Protocol() != uint8(header.UDPProtocolNumber) {
		t.Fatalf("not an IPv4 UDP packet: %x", raw)
	}
	u := header.UDP(ip.Payload())
	src := netip.AddrPortFrom(netip.AddrFrom4(ip.SourceAddress().As4()), u.SourcePort())
	dst := netip.AddrPortFrom(netip.AddrFrom4(ip.DestinationAddress().As4()), u.DestinationPort())
	if src.String() != stranger.LocalAddr().String() || dst.String() != app || string(u.Payload()) != "punch" {
		t.Fatalf("written %s -> %s %q", src, dst, u.Payload())
	}
	if !ip.IsChecksumValid() {
		t.Error("bad IPv4 checksum")
	}
}

func readWithin(r io.Reader, p []byte, d time.Duration) (int, error) {
	type res struct {
		n   int
		err error
	}
	ch := make(chan res, 1)
	go func() { n, err := r.Read(p); ch <- res{n, err} }()
	select {
	case r := <-ch:
		return r.n, r.err
	case <-time.After(d):
		return 0, context.DeadlineExceeded
	}
}
