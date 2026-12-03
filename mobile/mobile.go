//go:build !windows

// Package mobile is the shared entry point for mobile VPN clients (Android now,
// iOS later via the same gomobile-bound source). It owns nothing platform
// specific except the raw TUN file descriptor handed to it by the OS - the
// actual packet routing lives in internal/netstack, shared with the Windows
// client (desktop/tunnel_windows.go), which feeds the same netstack.Tunnel from a
// Wintun device instead of a raw fd.
//
// The exported API only uses gomobile-safe types (string, int, error) so it
// can be bound with `gomobile bind` for both Android (.aar) and iOS
// (.xcframework).
//
// Excluded from GOOS=windows: gvisor's fdbased link endpoint (pkg/rawfile)
// is linux-only and was never meant to build there anyway (the Windows
// client feeds netstack from a Wintun device via channel.Endpoint instead -
// see desktop/tunnel_windows.go) - but with no build constraint of its own, this
// package still got *type-checked* whenever a Windows-side tool loaded the
// whole module (`go list ./...`/`go build ./...`), tripping over that
// unrelated failure. That's harmless for a plain `go build ./desktop/...`
// (which only resolves desktop/'s own dependency graph), but Wails' binding
// generator loads the full module graph to analyze the bound App struct -
// and silently produced no bindings at all once that hit this error.
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"time"

	"phantom/internal/chain"
	"phantom/internal/config"
	"phantom/internal/diag"
	"phantom/internal/geoip"
	"phantom/internal/netstack"
	"phantom/internal/pingcheck"
	"phantom/internal/relaypath"
	"phantom/internal/routing"
	"phantom/internal/transport"
	"phantom/internal/tunnel"

	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
)

// fakeDNSServer is advertised to Android as the VPN's DNS server (see
// PhantomVpnService.kt's VpnService.Builder) instead of a real public
// resolver - see netstack.Tunnel.SetDNSUpstream for why. upstreamDNSAddr is
// where queries to it actually get answered.
const (
	fakeDNSServer   = "10.10.0.1"
	upstreamDNSAddr = "1.1.1.1:53"
)

// Protector exempts a raw socket fd from the platform's VPN routing, e.g.
// Android's VpnService.protect(). Implemented on the Kotlin/Swift side and
// passed into Start.
type Protector interface {
	Protect(fd int) bool
}

// Tunnel is a running Phantom VPN tunnel. Obtain one via Start.
type Tunnel struct {
	pool   *transport.ConnPool
	cancel context.CancelFunc
	inner  *netstack.Tunnel
	engine *routing.Engine

	// Entry and exit split (internal/chain): the pool to the entry server
	// that pool's connections run through, and the entry's domain. Nil and
	// "" when connected to the server directly.
	entryPool   *transport.ConnPool
	entryDomain string
}

// directDialer dials outside the tunnel, protecting the socket first so
// Android doesn't route it back into the VPN we're trying to bypass. This is
// what makes smart-VPN mode possible: unlisted traffic has to leave by the
// normal interface, and on Android VpnService.protect() is the only way to
// say that about a socket this process opens.
func directDialer(protect func(fd int) bool) netstack.DirectDialer {
	return func(network, target string) (io.ReadWriteCloser, error) {
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		if protect != nil {
			dialer.Control = func(_, _ string, c syscall.RawConn) error {
				var ctrlErr error
				if err := c.Control(func(fd uintptr) {
					if !protect(int(fd)) {
						ctrlErr = fmt.Errorf("protect fd %d failed", fd)
					}
				}); err != nil {
					return err
				}
				return ctrlErr
			}
		}
		return dialer.Dial(network, target)
	}
}

// SetSmartRouting reconfigures which traffic belongs in the tunnel, live -
// no reconnect needed, so flipping the toggle or editing the list in the UI
// takes effect on the next connection an app opens.
//
// sites is one entry per line; each may be a domain ("youtube.com", matching
// subdomains too), a literal IP, or a CIDR block. When enabled is false the
// tunnel goes back to carrying everything.
//
// A domain is matched via the DNS answers that cross the tunnel (see
// internal/routing), which is why DNS itself keeps being tunnelled in this
// mode regardless of the list.
func (t *Tunnel) SetSmartRouting(enabled bool, sites string) {
	t.setSmartRouting(enabled, sites)
}

// SetSmartRoutingWait is SetSmartRouting that also waits - at most timeoutMs -
// for the new list's addresses to be resolved, so a ResetMisroutedFlows right
// after it acts on the whole list rather than on whatever resolved first.
func (t *Tunnel) SetSmartRoutingWait(enabled bool, sites string, timeoutMs int) {
	seeded := t.setSmartRouting(enabled, sites)
	if seeded == nil {
		return
	}
	select {
	case <-seeded:
	case <-time.After(time.Duration(timeoutMs) * time.Millisecond):
	}
}

func (t *Tunnel) setSmartRouting(enabled bool, sites string) <-chan struct{} {
	if t.engine == nil {
		return nil
	}
	seeded := t.engine.SetSites(splitLines(sites))
	if enabled {
		t.engine.SetMode(routing.ModeSmart)
	} else {
		t.engine.SetMode(routing.ModeAll)
	}
	return seeded
}

// ResetMisroutedFlows closes the direct connections the current site list
// would now tunnel, so apps reopen them through it - see
// netstack.Tunnel.ResetMisroutedFlows.
func (t *Tunnel) ResetMisroutedFlows() {
	if t.inner != nil {
		t.inner.ResetMisroutedFlows()
	}
}

func splitLines(s string) []string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// Start parses configYAML (the raw contents of a client.yaml file - the
// mobile app just imports/pastes it as text, no separate YAML parser needed
// on the Kotlin/Swift side), connects to the Phantom server, and begins
// routing all IP traffic arriving on tunFD (an already-established OS TUN
// device, e.g. the fd from Android's VpnService.Builder.establish()) through
// the tunnel. mtu should match the MTU the TUN device was configured with
// (1500 if unsure). protector must be able to exempt a raw socket fd from
// the VPN's own routing (VpnService.protect on Android) - without it, this
// process's own connection to the Phantom server gets captured by the
// tunnel it is trying to establish and never completes.
func Start(configYAML string, tunFD int, mtu int, protector Protector) (*Tunnel, error) {
	if mtu <= 0 {
		mtu = 1500
	}
	// Entry and exit split: configYAML is the exit, reached through one of
	// the other configs. Failing that, the exit directly, as always - the
	// address sites see stays the one the user picked either way.
	if entries := chain.Order(configYAML, chainEntries()); len(entries) > 0 {
		t, err := startChained(configYAML, entries, tunFD, mtu, protector)
		if err == nil {
			setActiveTunnel(t, configYAML)
			return t, nil
		}
		var ce *connectError
		if !errors.As(err, &ce) {
			return nil, err
		}
		diag.Event(diag.CatVPN, "chainFallback", "entries", len(entries), "err", err.Error())
	}
	// Through the relay and directly, preferred path first - see
	// internal/relaypath: a server the relay can't reach (blocked by its IPv4
	// address) may still answer directly, over IPv6.
	paths := relaypath.Order(configYAML, withRelay(configYAML))
	var lastErr error
	for i, y := range paths {
		t, err := startConfig(y, tunFD, mtu, protector)
		if err == nil {
			relaypath.Report(configYAML, y)
			setActiveTunnel(t, configYAML)
			return t, nil
		}
		lastErr = err
		var ce *connectError
		if !errors.As(err, &ce) {
			return nil, err
		}
		if i+1 < len(paths) {
			diag.Event(diag.CatVPN, "pathFallback", "relayFirst", y != configYAML, "err", err.Error())
		}
	}
	return nil, lastErr
}

// connectError is Start failing to reach the server at all - the one failure
// another path (relay or direct) might not have.
type connectError struct{ err error }

func (e *connectError) Error() string { return "connect: " + e.err.Error() }
func (e *connectError) Unwrap() error { return e.err }

func startConfig(configYAML string, tunFD int, mtu int, protector Protector) (*Tunnel, error) {
	cfg, tlsCfg, poolSize, err := clientTLS(configYAML, protector)
	if err != nil {
		return nil, err
	}
	pool := transport.NewConnPool(poolSize, transport.NewFailoverDialer(tlsCfg))
	return startOnPool(cfg, pool, nil, 15*time.Second, tunFD, mtu, protector)
}

// clientTLS reads one config into what the transport dials it with.
func clientTLS(configYAML string, protector Protector) (*config.ClientConfig, *transport.TLSClientConfig, int, error) {
	cfg, err := config.ParseClientConfig([]byte(configYAML))
	if err != nil {
		return nil, nil, 0, fmt.Errorf("parse config: %w", err)
	}

	psk, err := cfg.GetPSK()
	if err != nil {
		return nil, nil, 0, fmt.Errorf("psk: %w", err)
	}
	serverPub, err := cfg.GetServerPublicKey()
	if err != nil {
		return nil, nil, 0, fmt.Errorf("server_public_key: %w", err)
	}

	tlsCfg := &transport.TLSClientConfig{
		Domain:      cfg.Domain,
		Fingerprint: cfg.Fingerprint,
		ServerAddr:  cfg.Server,
		ServerAddrs: cfg.ServerList(),
		RelayDomain: cfg.RelayDomain(),
		PSK:         psk,
		ServerPub:   serverPub,
	}
	if protector != nil {
		tlsCfg.ProtectFD = protector.Protect
		// The system resolver points into this very VPN once it's up - and
		// at nothing while it's being replaced - so the server's own name is
		// resolved around it. See transport/resolve.go.
		tlsCfg.Resolver = transport.NewProtectedResolver(protector.Protect)
	}

	poolSize := cfg.PoolSize
	if poolSize <= 0 {
		poolSize = 4
	}
	return cfg, tlsCfg, poolSize, nil
}

// startChained connects to exitYAML's server through the first of entries
// that carries it (see internal/chain), each entry through the relay or
// directly the way a direct connect would go.
func startChained(exitYAML string, entries []string, tunFD int, mtu int, protector Protector) (*Tunnel, error) {
	exitCfg, exitTLS, poolSize, err := clientTLS(exitYAML, protector)
	if err != nil {
		return nil, err
	}
	// The exit is reached from the entry server, not from here: no relay
	// name, no protected sockets, no lookups on this side.
	exitTLS.RelayDomain, exitTLS.ProtectFD, exitTLS.Resolver = "", nil, nil
	var lastErr error = &connectError{errors.New("no entry")}
	budget := chain.NewDeadline()
	for _, entry := range entries {
		for _, path := range relaypath.Order(entry, withRelay(entry)) {
			entryWait, ok := budget.Next(chain.EntryTimeout)
			if !ok {
				return nil, lastErr
			}
			entryCfg, entryTLS, entrySize, err := clientTLS(path, protector)
			if err != nil {
				break
			}
			entryPool := transport.NewConnPool(entrySize, transport.NewFailoverDialer(entryTLS))
			ctx, cancel := context.WithTimeout(context.Background(), entryWait)
			_, err = entryPool.Get(ctx)
			cancel()
			if err != nil {
				entryPool.Close()
				diag.Event(diag.CatVPN, "chainEntryFail", "entry", entryCfg.Domain, "err", err.Error())
				lastErr = &connectError{err}
				continue
			}
			relaypath.Report(entry, path)
			exit := *exitTLS
			exit.DialVia = chain.Via(entryPool)
			pool := transport.NewConnPool(poolSize, transport.NewFailoverDialer(&exit))
			// The exit gets its full time even when the budget is nearly
			// spent: the entry is up, and this is the step that pays off.
			t, err := startOnPool(exitCfg, pool, entryPool, chain.ExitTimeout, tunFD, mtu, protector)
			if err != nil {
				diag.Event(diag.CatVPN, "chainExitFail", "entry", entryCfg.Domain, "exit", exitCfg.Domain, "err", err.Error())
				var ce *connectError
				if !errors.As(err, &ce) {
					return nil, err
				}
				lastErr = err
				break // the entry works; another path to it won't help
			}
			chain.Remember(exitYAML, entry)
			t.entryDomain = entryCfg.Domain
			diag.Event(diag.CatVPN, "chainUp", "entry", entryCfg.Domain, "exit", exitCfg.Domain, "relay", path != entry)
			return t, nil
		}
	}
	return nil, lastErr
}

// startOnPool brings the tunnel up on pool (whose dial goes through
// entryPool when entry and exit are split - closed with the tunnel), giving
// the first connection dialTimeout.
func startOnPool(cfg *config.ClientConfig, pool *transport.ConnPool, entryPool *transport.ConnPool, dialTimeout time.Duration, tunFD int, mtu int, protector Protector) (*Tunnel, error) {
	ctx, cancel := context.WithCancel(context.Background())
	closeAll := func() {
		pool.Close()
		if entryPool != nil {
			entryPool.Close()
		}
		cancel()
	}

	dialCtx, dialCancel := context.WithTimeout(ctx, dialTimeout)
	mux, err := pool.Get(dialCtx)
	dialCancel()
	if err != nil {
		closeAll()
		return nil, &connectError{err}
	}

	linkEP, err := fdbased.New(&fdbased.Options{
		FDs: []int{tunFD},
		MTU: uint32(mtu),
	})
	if err != nil {
		closeAll()
		return nil, fmt.Errorf("link endpoint: %w", err)
	}

	session := tunnel.NewSessionFromPool(mux, pool.Pick)
	inner, err := netstack.New(session, linkEP, mtu)
	if err != nil {
		session.Close()
		closeAll()
		return nil, err
	}
	// Lets the tunnel recover on its own from the one connection to the
	// Phantom server dying (a brief Wi-Fi blip, a server-side hiccup) by
	// pulling a fresh one out of the pool - which, thanks to ConnPool's own
	// self-healing (see connpool.go's monitorConn), is often *already*
	// sitting there healthy by the time this is called. See
	// netstack.Tunnel.SetSessionRefresher for why this matters.
	inner.SetSessionRefresher(func() (*tunnel.Session, error) {
		refreshCtx, refreshCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer refreshCancel()
		freshMux, err := pool.Get(refreshCtx)
		if err != nil {
			return nil, err
		}
		return tunnel.NewSessionFromPool(freshMux, pool.Pick), nil
	})

	// Routing starts in "carry everything" mode - the tunnel behaves exactly
	// as it always has until the app calls SetSmartRouting. Both hooks are
	// installed up front so that call never has to rebuild anything.
	engine := routing.NewEngine()
	var protect func(fd int) bool
	if protector != nil {
		protect = protector.Protect
	}
	inner.SetRouting(
		func(network, target string) netstack.RouteDecision {
			if engine.BlockFlow(network, target) {
				return netstack.RouteBlock
			}
			if engine.ShouldTunnel(network, target) {
				return netstack.RouteTunnel
			}
			return netstack.RouteDirect
		},
		directDialer(protect),
	)
	inner.SetDNSObserver(func(stream io.ReadWriteCloser) io.ReadWriteCloser {
		return engine.SniffDNS(stream)
	})
	// "Приложения под обход": see SetAppRouting.
	inner.SetAppRouter(engine.TunnelApp)
	// Split DNS - see internal/netstack/splitdns.go: in smart mode only
	// queries for listed names ride the tunnel.
	inner.SetDNSRouter(func(qname string) netstack.RouteDecision {
		if engine.BlockDNSQuery(qname) {
			return netstack.RouteBlock
		}
		if engine.TunnelDNSQuery(qname) {
			return netstack.RouteTunnel
		}
		return netstack.RouteTunnelFirst
	})
	// Listed sites' addresses are learned up front through this tunnel - the
	// network's own resolver answers blocked names with nothing.
	engine.SetResolver(inner.LookupIP)
	// See netstack.Tunnel.SetDNSUpstream: fakeDNSServer must match whatever
	// address the platform layer (PhantomVpnService.kt's VpnService.Builder)
	// hands the OS as the VPN's DNS server.
	inner.SetDNSUpstream(fakeDNSServer, upstreamDNSAddr)
	// The routing engine's own counters ride along on netstack's periodic
	// summary, so one line says both what flowed and why it went where it did.
	inner.SetDiagExtra(engine.DiagFields)
	diag.Event(diag.CatVPN, "tunnelUp",
		"endpoints", len(cfg.ServerList()),
		"fingerprint", cfg.Fingerprint,
		"mtu", mtu,
		"dnsFake", fakeDNSServer,
		"dnsUpstream", upstreamDNSAddr)

	return &Tunnel{pool: pool, cancel: cancel, inner: inner, engine: engine, entryPool: entryPool}, nil
}

// NetworkChanged moves a running tunnel onto a new physical network without
// rebuilding it: the TUN device and the netstack stay exactly as they are,
// only the connection to the server is dropped (the next flow, or the UI's
// liveness poll, redials it on the new network - see netstack's session
// refresh) and split DNS is pointed at the new network's resolver.
//
// This replaces tearing the whole VPN down and establishing a new one on
// every network change. Besides killing every connection on the device each
// time, that was self-perpetuating on some phones: each new VPN interface made
// the system briefly bring up a mobile-data network, whose disappearance
// seconds later read as another network change - a reconnect every ~7s, with
// the internet effectively down for as long as it lasted.
func (t *Tunnel) NetworkChanged(dnsServers string) {
	// The entry first: the exit's connections ride it, and must be redialed
	// over the new network's entry connections, not the dying ones.
	if t.entryPool != nil {
		t.entryPool.Recycle()
	}
	if t.pool != nil {
		t.pool.Recycle()
	}
	t.SetDirectDNS(dnsServers)
	diag.Event(diag.CatVPN, "networkChanged")
}

// SetDirectDNS tells the tunnel which resolver answers directly-resolved
// (non-listed) names in smart mode: servers is the physical network's DNS
// servers, comma-separated, as Android reports them - its ISP's or router's,
// i.e. exactly where the query would have gone with the VPN off. The first
// usable IPv4 address wins (then IPv6, skipping link-local, which needs an
// interface scope a protected socket can't be relied on to carry). Without it
// direct queries go to the placeholder's real upstream (1.1.1.1), which some
// networks block - the split-DNS fallback covers that, but slower.
//
// No longer used: the network's resolver - in Russia, the operator's - answers
// blocked names with nothing or a wrong address and is part of how blocking
// works. Direct queries (only ever a fallback now, when the tunnel doesn't
// answer) go to the public resolver the query was addressed to. Kept so the
// app's calls still bind; it only records what the network offered.
func (t *Tunnel) SetDirectDNS(servers string) {
	diag.Event(diag.CatVPN, "directDNS", "server", "public", "networkOffered", servers)
}

// Stop tears down the tunnel: the netstack, the Phantom session/pool, and
// any in-flight splices.
//
// The pool is closed first. Closing the session first used to look to the
// pool like its connection had died, so it dialed the server again - a
// fresh TLS handshake in the middle of a disconnect, for a tunnel that was
// going away.
func (t *Tunnel) Stop() {
	clearActiveTunnel(t)
	if t.cancel != nil {
		t.cancel()
	}
	if t.pool != nil {
		t.pool.Close()
	}
	if t.entryPool != nil {
		t.entryPool.Close()
	}
	if t.inner != nil {
		t.inner.Stop()
	}
}

// EntryDomain is the domain of the server this tunnel enters through when
// entry and exit are split - "" when connected to its own server directly.
func (t *Tunnel) EntryDomain() string { return t.entryDomain }

// Stats returns a small JSON blob {"uptime_seconds":N,"bytes_up":N,"bytes_down":N}
// for the UI to poll. A plain string keeps this gomobile-safe.
func (t *Tunnel) Stats() string {
	if t.inner == nil {
		return "{}"
	}
	return t.inner.Stats()
}

// IsAlive reports whether the underlying Phantom session is still connected.
func (t *Tunnel) IsAlive() bool {
	return t.inner != nil && t.inner.IsAlive()
}

// Ping resolves configYAML's server address and performs one full disguised
// handshake (TCP connect + uTLS ClientHello + the WS-upgrade auth exchange -
// the same cost a real Start incurs), timing it, then closes the connection
// without building a tunnel. Meant for a UI to show "IP/latency" for a saved
// config without actually connecting - safe to call repeatedly/periodically.
// Returns a JSON blob {"ip":"1.2.3.4","latency_ms":42} (a plain string keeps
// this gomobile-safe, same pattern as Stats). The actual work lives in
// internal/pingcheck, shared with the Windows app.
func Ping(configYAML string) (string, error) {
	result, err := pingVia(configYAML, pingcheck.PingWith)
	// How it answers from here is how good an entry it makes (chain.Order).
	chain.NotePing(configYAML, err == nil, result.LatencyMs)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(struct {
		IP        string `json:"ip"`
		LatencyMs int64  `json:"latency_ms"`
	}{IP: result.IP, LatencyMs: result.LatencyMs})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// LookupCountry resolves which country a server IP sits in, for the location
// label on a saved-config tile. Returns a JSON blob
// {"country":"Netherlands","country_code":"NL"} - a plain string keeps this
// gomobile-safe, same pattern as Ping and Stats.
//
// This asks a third-party geolocation service and therefore tells it the address
// of the user's server. See internal/geoip for the trade-off and the constraints
// it is made under: callers resolve once per saved config and pin the result,
// they do not poll it.
func LookupCountry(ip string) (string, error) {
	place, err := geoip.LookupPlace(context.Background(), ip)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(place)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// CheckInternet fetches a connectivity-check page through this tunnel (see
// internal/netcheck) and returns nil when the answer came back within
// timeoutMs. A tunnel can look alive - its connection to the server open -
// while nothing gets through it; this is the check that tells the two apart.
func (t *Tunnel) CheckInternet(timeoutMs int) error {
	if t.inner == nil {
		return errors.New("no tunnel")
	}
	if timeoutMs <= 0 {
		timeoutMs = 8000
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	_, err := t.inner.CheckInternet(ctx)
	return err
}
