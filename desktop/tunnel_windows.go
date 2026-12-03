package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"phantom/internal/chain"
	"phantom/internal/config"
	"phantom/internal/netstack"
	"phantom/internal/relaypath"
	"phantom/internal/transport"
	"phantom/internal/tunnel"

	"golang.zx2c4.com/wireguard/tun"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

// runNetCmd runs a netsh/route helper command with its console window
// hidden (exec.Command otherwise flashes a visible console since this is a
// GUI app with no console of its own) and logs the command and its output
// either way, so phantom.log shows exactly what each routing step did
// without needing to race a manual check against the session's lifetime.
func runNetCmd(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	// Decode from the console OEM code page for the log line only (see
	// oemToUTF8) - route/netsh emit localized text in CP866/CP850/etc., which
	// logged verbatim was mojibake. The returned raw bytes are unchanged, since
	// callers parse them on ASCII-only patterns.
	if err != nil {
		log.Printf("net cmd FAILED: %s %s -> %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(oemToUTF8(out)))
	} else {
		log.Printf("net cmd ok: %s %s -> %s", name, strings.Join(args, " "), strings.TrimSpace(oemToUTF8(out)))
	}
	return string(out), err
}

const (
	tunMTU        = 1500
	tunIfaceName  = "Phantom"
	tunLocalIP    = "10.10.0.2"
	tunLocalCIDR  = "10.10.0.2/24"
	channelQueueN = 512
)

// directDNSResolver looks up hostnames at public resolvers first, rather
// than net.DefaultResolver's OS-ambient behaviour - see its one call site in
// StartWindows for why that distinction matters here. The system resolver is
// only its fallback (see transport.NewProtectedResolver); no protect hook is
// needed, since nothing is tunnelled yet when it runs.
var directDNSResolver = transport.NewProtectedResolver(nil)

// WinTunnel is a running full-tunnel Windows VPN connection: a Wintun device
// bridged into internal/netstack the same way mobile/mobile.go bridges a raw
// Android TUN fd, plus the Windows-specific routing table bookkeeping needed
// to (a) route all system traffic through the tunnel and (b) keep this
// process's own connection to the Phantom server from looping back into the
// tunnel it is establishing - see StartWindows for why the ordering matters.
type WinTunnel struct {
	pool *transport.ConnPool
	// Entry and exit split (internal/chain): the pool to the entry server
	// pool's connections run through, and its domain. Nil and "" when pool
	// dials its server directly.
	entryPool   *transport.ConnPool
	entryDomain string
	cancel      context.CancelFunc
	inner       *netstack.Tunnel
	tunDevice   tun.Device
	linkEP      *channel.Endpoint

	bypassServerIPs []string // /32 host routes added via the original gateway (one per endpoint IP); empty if none
}

// StartWindows parses configYAML, establishes the Phantom session, and routes
// all system IP traffic through it via a Wintun adapter.
//
// Order of operations matters: once a 0.0.0.0/0 route exists through the TUN
// interface, this process's own connection to the Phantom server would loop
// back into the tunnel it's building (the same class of bug fixed on Android
// via VpnService.protect() - Windows has no per-socket exemption API, so the
// fix here is routing-table specificity instead):
//  1. Resolve the server's IP and find the current default gateway.
//  2. Add a /32 host route for the server IP via the *original* gateway - more
//     specific than the /0 route added later, so Windows' longest-prefix-match
//     always prefers it regardless of route metric.
//  3. Only now dial and establish the Phantom session.
//  4. Create the TUN device, assign it an address, set DNS.
//  5. Add the 0.0.0.0/0 route through the TUN interface.
//  6. Start the netstack forwarders.
//
// onNetworkChanged, if non-nil, is called (already debounced - see
// startWatchingRouteChanges) if the physical network this tunnel dialed out
// through changes after connecting (switching Wi-Fi networks, Ethernet <->
// Wi-Fi, etc.) - the caller's job is to reconnect from scratch, mirroring the
// Android app's ConnectivityManager-triggered reconnect.
func StartWindows(configYAML string, onNetworkChanged func()) (*WinTunnel, error) {
	return startWindows(configYAML, "", onNetworkChanged)
}

// StartWindowsChained is StartWindows with entry and exit split (see
// internal/chain): entryYAML's server is the one this machine connects to -
// and the only one it needs a bypass route for - and exitYAML's, reached
// through it, the one traffic leaves from.
func StartWindowsChained(entryYAML, exitYAML string, onNetworkChanged func()) (*WinTunnel, error) {
	return startWindows(entryYAML, exitYAML, onNetworkChanged)
}

func startWindows(configYAML, exitYAML string, onNetworkChanged func()) (*WinTunnel, error) {
	cfg, err := config.ParseClientConfig([]byte(configYAML))
	if err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	psk, err := cfg.GetPSK()
	if err != nil {
		return nil, fmt.Errorf("psk: %w", err)
	}
	serverPub, err := cfg.GetServerPublicKey()
	if err != nil {
		return nil, fmt.Errorf("server_public_key: %w", err)
	}

	// Resolve every configured endpoint (cfg.ServerList - one primary or a
	// failover list, all serving the same domain/cert), IPv4 and IPv6 alike -
	// a server blocked by its IPv4 address may still be reachable over IPv6.
	//
	// Each distinct IPv4 address needs its own /32 bypass route below, since
	// the dialer may connect to any of them and whichever it picks must escape
	// the tunnel it's building. IPv6 needs none: this tunnel only takes over
	// IPv4 (see halfDefaultRoutes), so an IPv6 connection to the server goes
	// out the physical network as it is.
	//
	// The dialer is handed the hostnames, resolved through a StaticResolver of
	// exactly these addresses: a fresh lookup at dial time (DNS round-robin,
	// TTL) could otherwise land on an IPv4 address with no bypass route and be
	// captured by the tunnel. SNI stays cfg.Domain either way.
	//
	// directDNSResolver, not net.DefaultResolver alone: this runs on every
	// connect/reconnect, and net.DefaultResolver on Windows defers to whichever
	// adapter's DNS server the OS currently prefers - right after a previous
	// Phantom session's Wintun adapter goes away, Windows can keep preferring a
	// now-gone adapter's DNS setting for a stretch, and a lookup landing on a
	// dead adapter stalls instead of failing fast. LookupDual bounds how long a
	// slow AAAA answer may add to the connect.
	endpoints := cfg.ServerList()
	var serverIPs []string // distinct IPv4 addresses to add /32 bypass routes for
	var dialAddrs []string // host:port per endpoint, resolved through resolved
	resolved := transport.StaticResolver{}
	seen := map[string]bool{}
	for _, ep := range endpoints {
		host, _, splitErr := net.SplitHostPort(ep)
		if splitErr != nil {
			return nil, fmt.Errorf("invalid server address %q: %w", ep, splitErr)
		}
		resolveCtx, resolveCancel := context.WithTimeout(context.Background(), 5*time.Second)
		ips, resolveErr := transport.LookupDual(resolveCtx, directDNSResolver, host)
		resolveCancel()
		if resolveErr != nil {
			log.Printf("resolve endpoint %q failed (skipping): %v", ep, resolveErr)
			continue
		}
		resolved[host] = append(resolved[host], ips...)
		dialAddrs = append(dialAddrs, ep)
		for _, ip := range ips {
			if s := ip.String(); ip.To4() != nil && !seen[s] {
				seen[s] = true
				serverIPs = append(serverIPs, s)
			}
		}
	}
	if len(dialAddrs) == 0 {
		return nil, fmt.Errorf("resolve server address: no endpoint resolved")
	}

	gateway, err := findDefaultGateway()
	if err != nil {
		return nil, fmt.Errorf("find default gateway: %w", err)
	}

	// Must be captured now, before any routing changes below - once the
	// tunnel's 0.0.0.0/0 route exists, this would just return the tunnel's
	// own interface instead of the real one smart mode's direct flows and
	// config pings need to go out through (see directdial.go). A failure here
	// isn't fatal to the tunnel itself: those just fall back to riding the
	// tunnel. The physical interface is the same for every endpoint, so the
	// first resolved IP is enough.
	physicalIfIndex, physicalIfErr := uint32(0), fmt.Errorf("the server has no IPv4 address")
	if len(serverIPs) > 0 {
		physicalIfIndex, physicalIfErr = bestInterfaceIndex(serverIPs[0])
	}
	if physicalIfErr != nil {
		log.Printf("physical interface unknown - smart routing and direct pings unavailable: %v", physicalIfErr)
	}

	w := &WinTunnel{}
	for _, ip := range serverIPs {
		if err := addHostRoute(ip, gateway); err != nil {
			w.removeBypassRoutes() // undo the ones we did add before failing
			return nil, fmt.Errorf("add bypass route for %s via %s: %w", ip, gateway, err)
		}
		w.bypassServerIPs = append(w.bypassServerIPs, ip)
	}

	tlsCfg := &transport.TLSClientConfig{
		Domain:      cfg.Domain,
		Fingerprint: cfg.Fingerprint,
		ServerAddr:  cfg.Server,
		ServerAddrs: dialAddrs,
		Resolver:    resolved,
		RelayDomain: cfg.RelayDomain(),
		PSK:         psk,
		ServerPub:   serverPub,
	}

	poolSize := cfg.PoolSize
	if poolSize <= 0 {
		poolSize = 4
	}

	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel

	pool := transport.NewConnPool(poolSize, transport.NewFailoverDialer(tlsCfg))
	w.pool = pool

	dialTimeout := 15 * time.Second
	if exitYAML != "" {
		dialTimeout = chain.EntryTimeout
	}
	dialCtx, dialCancel := context.WithTimeout(ctx, dialTimeout)
	mux, err := pool.Get(dialCtx)
	dialCancel()
	if err != nil {
		w.Stop()
		return nil, fmt.Errorf("connect: %w", err)
	}
	if exitYAML != "" {
		// What connected is the entry; the tunnel runs on a pool to the
		// exit through it.
		exitPool, exitMux, exitDomain, err := dialExitVia(ctx, exitYAML, pool)
		if err != nil {
			w.Stop()
			return nil, &chainExitError{fmt.Errorf("exit through %s: %w", cfg.Domain, err)}
		}
		w.entryPool, w.entryDomain = pool, cfg.Domain
		currentEntry.Store(&entryRef{pool: pool, domain: cfg.Domain})
		w.pool, pool, mux = exitPool, exitPool, exitMux
		log.Printf("chain: entering via %s, leaving via %s", cfg.Domain, exitDomain)
	}

	tunDev, err := tun.CreateTUN(tunIfaceName, tunMTU)
	if err != nil {
		w.Stop()
		return nil, fmt.Errorf("create TUN device (are you running as Administrator?): %w", err)
	}
	w.tunDevice = tunDev

	ifaceName, err := tunDev.Name()
	if err != nil {
		ifaceName = tunIfaceName
	}

	if err := configureInterface(ifaceName); err != nil {
		w.Stop()
		return nil, fmt.Errorf("configure TUN interface: %w", err)
	}

	if err := addDefaultRoute(ifaceName); err != nil {
		w.Stop()
		return nil, fmt.Errorf("add default route: %w", err)
	}

	// No destination filter here (unlike findDefaultGateway's "route print -4
	// 0.0.0.0" below): that filter matches only the 0.0.0.0 destination
	// network, so it would silently drop the 128.0.0.0/1 half of our route
	// pair from the output and this check could never see it - which is
	// exactly what happened when this used to pass "0.0.0.0" here too. The
	// unfiltered table costs nothing extra; it's a handful of rows.
	routeTable, _ := runNetCmd("route", "print", "-4")
	log.Printf("route table right after tunnel setup:\n%s", routeTable)
	// netsh's "add route" can print a syntax/usage error to stdout while
	// still exiting 0 (seen with the wrong parameter name during development -
	// see addDefaultRoute), so a clean err == nil above doesn't guarantee the
	// routes actually landed. Verify directly: addDefaultRoute installs
	// 0.0.0.0/1 and 128.0.0.0/1 rather than a single 0.0.0.0/0 (see
	// halfDefaultRoutes for why), so route print lists two rows -
	// "0.0.0.0  128.0.0.0  On-link  ..." and "128.0.0.0  128.0.0.0  On-link
	// ...". Neither nexthop has an explicit gateway, so Windows prints the
	// literal "On-link" keyword there - unlocalized regardless of Windows
	// display language (unlike the rest of route print's output) - and no
	// other route on this machine can have that exact 128.0.0.0 netmask, so
	// two matches means both halves are in and the interface really is
	// covering the full address space.
	halfRouteRe := regexp.MustCompile(`(?m)^\s*(?:0\.0\.0\.0|128\.0\.0\.0)\s+128\.0\.0\.0\s+On-link\s`)
	if matches := halfRouteRe.FindAllString(routeTable, -1); len(matches) < len(halfDefaultRoutes) {
		w.Stop()
		return nil, fmt.Errorf("default route via %s was not found in the route table after setup - traffic would not be tunneled", ifaceName)
	}

	linkEP := channel.New(channelQueueN, tunMTU, "")
	w.linkEP = linkEP
	go pumpTunToChannel(tunDev, linkEP)
	go pumpChannelToTun(linkEP, tunDev)

	session := tunnel.NewSessionFromPool(mux, pool.Pick)
	inner, err := netstack.New(session, linkEP, tunMTU)
	if err != nil {
		session.Close()
		w.Stop()
		return nil, err
	}
	w.inner = inner
	// Lets the tunnel recover on its own from the one connection to the
	// Phantom server dying (a brief interruption, a server-side hiccup) by
	// pulling a fresh one out of the pool - which, thanks to ConnPool's own
	// self-healing (see connpool.go's monitorConn), is often *already*
	// sitting there healthy by the time this is called. See
	// netstack.Tunnel.SetSessionRefresher for why this matters: without it, a
	// transient drop left the tile stuck red until a manual reconnect.
	inner.SetSessionRefresher(func() (*tunnel.Session, error) {
		refreshCtx, refreshCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer refreshCancel()
		freshMux, err := pool.Get(refreshCtx)
		if err != nil {
			return nil, err
		}
		return tunnel.NewSessionFromPool(freshMux, pool.Pick), nil
	})
	applyRoutingToEngine()
	installRouting(inner, physicalIfIndex, physicalIfErr == nil)
	// Config pings/probes go around this tunnel, not through it - see
	// pingpath.go. Without a known physical interface they fall back to the
	// default route (i.e. through the tunnel), same as smart mode's direct
	// flows do.
	if physicalIfErr == nil {
		setPingInterface(physicalIfIndex)
	}

	if onNetworkChanged != nil {
		if err := startWatchingRouteChanges(gateway, onNetworkChanged); err != nil {
			// Not fatal to the tunnel itself, just to auto-reconnect-on-network-
			// change - the tunnel still works fine until the network actually
			// changes, it just won't notice on its own if/when it does.
			log.Printf("network-change watch unavailable: %v", err)
		}
	}

	return w, nil
}

// Stop tears down everything StartWindows set up, in reverse order. Safe to
// call on a partially-initialized WinTunnel (every field is nil-checked)
// since StartWindows calls it on its own error paths.
func (w *WinTunnel) Stop() {
	// Stops watching (and cancels any debounced check still pending) before
	// anything else - once this tunnel is on its way down, a network-change
	// callback firing mid-teardown must not try to reconnect out from under it.
	stopWatchingRouteChanges()
	// Before anything else goes down: a ping pinned to the physical interface
	// is harmless either way, but one started after this returns should see
	// the plain default route again.
	setPingInterface(0)
	if w.cancel != nil {
		w.cancel()
	}
	// The pool before the session: closed the other way round, the pool
	// took the session's closed connection for a dead one and dialed the
	// server again mid-teardown.
	if w.pool != nil {
		w.pool.Close()
	}
	if w.entryPool != nil {
		if e := currentEntry.Load(); e != nil && e.pool == w.entryPool {
			currentEntry.CompareAndSwap(e, nil)
		}
		w.entryPool.Close()
	}
	if w.inner != nil {
		w.inner.Stop()
	}
	if w.linkEP != nil {
		w.linkEP.Close()
	}
	if w.tunDevice != nil {
		w.tunDevice.Close()
		// Windows drops routes bound to this interface's LUID automatically
		// once the adapter disappears, so the 0.0.0.0/0 route needs no
		// explicit cleanup here.
	}
	// The bypass /32 routes are via the *physical* gateway, not tied to the
	// tunnel interface's lifetime the way the 0.0.0.0/0 route is, so Windows
	// doesn't drop them automatically - remove each explicitly.
	w.removeBypassRoutes()
}

func (w *WinTunnel) removeBypassRoutes() {
	for _, ip := range w.bypassServerIPs {
		removeHostRoute(ip)
	}
	w.bypassServerIPs = nil
}

// startTunnel is the platform entry point App.Connect calls - see platform.go.
func startTunnel(configID, configYAML string, onNetworkChanged func()) (activeTunnel, error) {
	w, err := StartWindows(configYAML, onNetworkChanged)
	if err != nil {
		return nil, err // never a typed nil inside the interface
	}
	return w, nil
}

// adoptRunningTunnel: a Windows tunnel lives and dies with this process, so
// there is never one left over to pick up.
func adoptRunningTunnel() (activeTunnel, string) { return nil, "" }

func (w *WinTunnel) ResetMisroutedFlows() {
	if w.inner != nil {
		w.inner.ResetMisroutedFlows()
	}
}

func (w *WinTunnel) Stats() string {
	if w.inner == nil {
		return "{}"
	}
	return w.inner.Stats()
}

func (w *WinTunnel) CheckInternet(ctx context.Context) error {
	if w.inner == nil {
		return errors.New("no tunnel")
	}
	_, err := w.inner.CheckInternet(ctx)
	return err
}

func (w *WinTunnel) IsAlive() bool {
	return w.inner != nil && w.inner.IsAlive()
}

// pumpTunToChannel reads raw IP packets coming from the OS (i.e. from every
// app on the machine, now that the default route points here) and injects
// them into the netstack.
func pumpTunToChannel(dev tun.Device, ep *channel.Endpoint) {
	batchSize := dev.BatchSize()
	bufs := make([][]byte, batchSize)
	sizes := make([]int, batchSize)
	for i := range bufs {
		bufs[i] = make([]byte, tunMTU+32)
	}

	for {
		n, err := dev.Read(bufs, sizes, 0)
		if err != nil {
			return
		}
		for i := 0; i < n; i++ {
			packet := make([]byte, sizes[i])
			copy(packet, bufs[i][:sizes[i]])
			proto := protocolNumberFor(packet)
			if proto == 0 {
				continue
			}
			pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{
				Payload: buffer.MakeWithData(packet),
			})
			ep.InjectInbound(proto, pkt)
			pkt.DecRef()
		}
	}
}

// pumpChannelToTun does the reverse: packets the netstack wants delivered
// back to local apps (e.g. a TCP ACK, a DNS response) get written out to the
// TUN device so Windows' own IP stack hands them to the right process.
func pumpChannelToTun(ep *channel.Endpoint, dev tun.Device) {
	bufs := make([][]byte, 1)
	for {
		pkt := ep.ReadContext(context.Background())
		if pkt == nil {
			return
		}
		view := pkt.ToView()
		data := view.AsSlice()
		bufs[0] = data
		dev.Write(bufs, 0)
		pkt.DecRef()
	}
}

// protocolNumberFor peeks at the IP version nibble to tell gVisor which
// network protocol is parsing the packet - the TUN device hands us raw IP
// packets with no framing of its own.
func protocolNumberFor(packet []byte) tcpip.NetworkProtocolNumber {
	if len(packet) == 0 {
		return 0
	}
	switch packet[0] >> 4 {
	case 4:
		return header.IPv4ProtocolNumber
	case 6:
		return header.IPv6ProtocolNumber
	default:
		return 0
	}
}

// --- Windows routing/interface configuration (netsh/route - see PROTOCOL.md
// for why this is v1's approach rather than the raw IP Helper API) ---

func findDefaultGateway() (string, error) {
	out, err := runNetCmd("route", "print", "-4", "0.0.0.0")
	if err != nil {
		return "", fmt.Errorf("route print: %w", err)
	}
	re := regexp.MustCompile(`(?m)^\s*0\.0\.0\.0\s+0\.0\.0\.0\s+(\d+\.\d+\.\d+\.\d+)\s+(\d+\.\d+\.\d+\.\d+)\s+(\d+)\s*$`)
	matches := re.FindAllStringSubmatch(out, -1)
	if len(matches) == 0 {
		return "", fmt.Errorf("no default route found in:\n%s", out)
	}

	best := matches[0]
	bestMetric, _ := strconv.Atoi(best[3])
	for _, m := range matches[1:] {
		metric, _ := strconv.Atoi(m[3])
		if metric < bestMetric {
			best, bestMetric = m, metric
		}
	}
	return best[1], nil
}

func addHostRoute(ip, gateway string) error {
	_, err := runNetCmd("route", "add", ip, "mask", "255.255.255.255", gateway)
	return err
}

func removeHostRoute(ip string) error {
	_, err := runNetCmd("route", "delete", ip)
	return err
}

func configureInterface(ifaceName string) error {
	steps := [][]string{
		{"netsh", "interface", "ip", "set", "address", "name=" + ifaceName, "static", tunLocalIP, "255.255.255.0"},
		// validate=no skips netsh's default behavior of probing the DNS
		// server for reachability before committing - on a freshly-created
		// adapter (routing not fully up yet) that probe can stall for
		// several seconds per server, which was the single biggest chunk of
		// connect time.
		//
		// Real public resolvers, not the unreachable placeholder+rewrite trick
		// used on Android (see mobile.go's fakeDNSServer) - that exists there
		// specifically to defeat Android's "Private DNS: Automatic", which
		// opportunistically upgrades a well-known DoT provider address to
		// encrypted DNS the moment it's advertised. Windows has no equivalent
		// automatic-upgrade behaviour by default, so the placeholder bought no
		// real protection here - it only added a real, measurable cost: right
		// after a previous Phantom session's adapter disappears, Windows can
		// keep preferring that now-gone adapter's DNS server for a stretch,
		// and a query landing on an address nothing ever answers on stalls for
		// a full timeout instead of failing fast or just working. That showed
		// up as both slower connects and, worse, ~20s of a still-broken
		// browser tab after the tunnel itself already reported connected -
		// this is the fix for that.
		{"netsh", "interface", "ip", "set", "dns", "name=" + ifaceName, "static", "1.1.1.1", "validate=no"},
		//
		// Both from one provider, Cloudflare: their DoH is refused while ad
		// blocking or the domestic bypass is on so the browser falls back
		// to plain DNS (see routing.dohResolvers), and Google's 8.8.8.8 is
		// also what a browser set to Google explicitly talks DoH to.
		{"netsh", "interface", "ip", "add", "dns", "name=" + ifaceName, "1.0.0.1", "index=2", "validate=no"},
		// Windows' actual route preference is (route metric + interface metric),
		// not the route metric alone. A fresh Wintun adapter's automatic interface
		// metric can outrank a fast physical NIC, so the 0.0.0.0/0 route added
		// below (metric=1) can silently lose the routing race unless the
		// interface's own metric is also pinned low.
		{"netsh", "interface", "ipv4", "set", "interface", ifaceName, "metric=1"},
	}
	for _, args := range steps {
		if _, err := runNetCmd(args[0], args[1:]...); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(args, " "), err)
		}
	}
	return nil
}

// halfDefaultRoutes together cover the whole IPv4 space exactly as 0.0.0.0/0
// does, but each is strictly more specific than any /0 - so Windows'
// longest-prefix-match picks them before it ever compares metrics.
//
// A plain 0.0.0.0/0 has to win a metric race instead, and it loses that race
// outright to the virtual adapters Hyper-V, WSL and Docker install, which
// publish their own default route at metric 0. The failure is silent and badly
// misleading: the tunnel connects, reports healthy, and every packet still
// leaves through the other adapter - so the user's IP never changes and it
// looks as though the VPN (or whichever routing mode is on) does nothing.
//
// Same reasoning the server's own /32 host route already relies on (see the
// ordering notes at the top of this file); it just has to apply to the default
// route as well.
var halfDefaultRoutes = []string{"0.0.0.0/1", "128.0.0.0/1"}

func addDefaultRoute(ifaceName string) error {
	// Unlike the legacy "netsh interface ip" family used in configureInterface
	// (which takes name=), "netsh interface ipv4 add route" takes interface=.
	// Passing name= here doesn't just fail - netsh prints a usage/syntax error
	// to stdout but still exits 0, so the route silently never gets added
	// while the Go error check (err != nil) sees nothing wrong.
	for _, prefix := range halfDefaultRoutes {
		if _, err := runNetCmd("netsh", "interface", "ipv4", "add", "route", prefix, "interface="+ifaceName, "metric=1"); err != nil {
			return fmt.Errorf("add route %s: %w", prefix, err)
		}
	}
	return nil
}

// chainExitError is a split connect whose entry worked but whose exit didn't
// answer through it: another entry won't help.
type chainExitError struct{ err error }

func (e *chainExitError) Error() string { return e.err.Error() }
func (e *chainExitError) Unwrap() error { return e.err }

// dialExitVia connects to exitYAML's server through entry (internal/chain).
// Nothing about the exit is resolved or routed on this machine: the entry
// server opens the connection.
func dialExitVia(ctx context.Context, exitYAML string, entry *transport.ConnPool) (*transport.ConnPool, *tunnel.Multiplexer, string, error) {
	cfg, err := config.ParseClientConfig([]byte(exitYAML))
	if err != nil {
		return nil, nil, "", fmt.Errorf("parse config: %w", err)
	}
	psk, err := cfg.GetPSK()
	if err != nil {
		return nil, nil, "", fmt.Errorf("psk: %w", err)
	}
	serverPub, err := cfg.GetServerPublicKey()
	if err != nil {
		return nil, nil, "", fmt.Errorf("server_public_key: %w", err)
	}
	poolSize := cfg.PoolSize
	if poolSize <= 0 {
		poolSize = 4
	}
	pool := transport.NewConnPool(poolSize, transport.NewFailoverDialer(&transport.TLSClientConfig{
		Domain:      cfg.Domain,
		Fingerprint: cfg.Fingerprint,
		ServerAddr:  cfg.Server,
		ServerAddrs: cfg.ServerList(),
		PSK:         psk,
		ServerPub:   serverPub,
		DialVia:     chain.Via(entry),
	}))
	dialCtx, cancel := context.WithTimeout(ctx, chain.ExitTimeout)
	mux, err := pool.Get(dialCtx)
	cancel()
	if err != nil {
		pool.Close()
		return nil, nil, "", err
	}
	return pool, mux, cfg.Domain, nil
}

// startChainedTunnel connects to exitYAML through the first of entries that
// carries it. A failure is returned for the caller to connect directly.
func startChainedTunnel(exitYAML string, entries []string, onNetworkChanged func()) (activeTunnel, string, error) {
	var lastErr error
	budget := chain.NewDeadline()
	for _, entry := range entries {
		for _, path := range relaypath.Order(entry, withRelaySetting(entry)) {
			if _, ok := budget.Next(chain.EntryTimeout); !ok {
				return nil, "", fmt.Errorf("entries took too long: %w", lastErr)
			}
			w, err := StartWindowsChained(path, exitYAML, onNetworkChanged)
			if err == nil {
				relaypath.Report(entry, path)
				chain.Remember(exitYAML, entry)
				return w, w.entryDomain, nil
			}
			lastErr = err
			log.Printf("chain: entry failed: %v", err)
			var ce *chainExitError
			if errors.As(err, &ce) {
				break
			}
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no entry")
	}
	return nil, "", lastErr
}

const chainSupported = true
