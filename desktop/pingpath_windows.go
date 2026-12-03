package main

import (
	"strings"
	"sync/atomic"

	"golang.org/x/sys/windows"

	"phantom/internal/chain"
	"phantom/internal/config"
	"phantom/internal/pingcheck"
	"phantom/internal/relaypath"
	"phantom/internal/transport"
)

// entryRef is the running tunnel's entry when entry and exit are split.
type entryRef struct {
	pool   *transport.ConnPool
	domain string
}

// currentEntry is set while a split tunnel is up (tunnel_windows.go).
var currentEntry atomic.Pointer[entryRef]

// orViaEntry runs check directly and, while a split tunnel is up, also
// through its entry, at the same time - either answer counts. The
// auto-selector and "Поддерживать соединение" ask whether a config would
// carry traffic, and with entry and exit split it carries it as an exit,
// through the entry: a server whose address is blocked from here fails the
// direct check yet works fine that way. (A blocked address usually times out
// rather than refuses, so waiting for the direct check first would eat the
// whole check's time.)
func orViaEntry(configYAML string, direct func() (pingcheck.Result, error), via func(pingcheck.Options) (pingcheck.Result, error)) (pingcheck.Result, error) {
	e := currentEntry.Load()
	if e == nil {
		return direct()
	}
	if cfg, err := config.ParseClientConfig([]byte(configYAML)); err != nil || strings.EqualFold(cfg.Domain, e.domain) {
		return direct()
	}
	return pingcheck.FirstOK(direct, func() (pingcheck.Result, error) {
		return via(pingcheck.Options{DialVia: chain.Via(e.pool)})
	})
}

// probeConfig is the auto-selector's probe: pingConfig, or through the
// running tunnel's entry - see orViaEntry.
func probeConfig(configYAML string) (pingcheck.Result, error) {
	return orViaEntry(configYAML, func() (pingcheck.Result, error) { return pingConfig(configYAML) },
		func(o pingcheck.Options) (pingcheck.Result, error) { return pingcheck.PingWith(configYAML, o) })
}

// The physical interface config pings and auto-select probes are pinned to
// while a tunnel is up, 0 while none is. Set by StartWindows from the same
// index split tunneling already captures (before the tunnel's 0.0.0.0/0
// route exists, so it names the real adapter), cleared by Stop.
//
// Without it these pings followed the tunnel's default route like everything
// else: only the *current* server's IPs get /32 bypass routes, so a ping to
// any other config went device -> current server -> that server. A dead config
// could look alive through a live one, and every latency carried the current
// server's round trip on top.
var pingIfIndex atomic.Uint32

func setPingInterface(ifIndex uint32) { pingIfIndex.Store(ifIndex) }

// pingOptions is what every ping on this platform goes out with - read fresh
// per ping, so one that starts after the tunnel comes up is pinned to the
// physical interface, and one after it goes down uses the plain default route.
func pingOptions() pingcheck.Options {
	ifIndex := pingIfIndex.Load()
	if ifIndex == 0 {
		return pingcheck.Options{}
	}
	return pingcheck.Options{ProtectFD: func(fd int) bool {
		return bindSocketToInterface(windows.Handle(uintptr(fd)), ifIndex) == nil
	}}
}

// bindSocketToInterface forces a socket out through ifIndex regardless of the
// routing table - the same IP_UNICAST_IF mechanism dialDirect uses for
// excluded apps (see splittunnel.go). Pings only ever dial IPv4 (pingcheck
// resolves "ip4"), but the IPv6 option is tried as a fallback so a socket Go
// happened to open dual-stack still gets pinned rather than silently tunneled.
func bindSocketToInterface(s windows.Handle, ifIndex uint32) error {
	v := int(hostToNetworkIfIndex(ifIndex))
	err := windows.SetsockoptInt(s, windows.IPPROTO_IP, ipUnicastIF, v)
	if err == nil {
		return nil
	}
	if err6 := windows.SetsockoptInt(s, windows.IPPROTO_IPV6, ipv6UnicastIF, int(ifIndex)); err6 == nil {
		return nil
	}
	return err
}

// pingConfig pings a config's server around the tunnel - see pingOptions.
func pingConfig(configYAML string) (pingcheck.Result, error) {
	// Through the relay or directly, whichever answers - see internal/relaypath.
	return relaypath.Ping(configYAML, withRelaySetting(configYAML), func(y string) (pingcheck.Result, error) {
		return pingcheck.PingWith(y, pingOptions())
	})
}

// checkDirect: is there internet around the tunnel - see pingcheck.Direct.
func checkDirect() error { return pingcheck.Direct(pingOptions()) }

// checkConfigInternet: does a config's server, dialed on its own around the
// tunnel and through the relay when one is in use, carry internet.
// While a split tunnel is up it is also checked through the entry - see
// orViaEntry.
func checkConfigInternet(configYAML string) (int64, error) {
	r, err := orViaEntry(configYAML, func() (pingcheck.Result, error) {
		return relaypath.Ping(configYAML, withRelaySetting(configYAML), func(y string) (pingcheck.Result, error) {
			return pingcheck.Internet(y, pingOptions())
		})
	}, func(o pingcheck.Options) (pingcheck.Result, error) { return pingcheck.Internet(configYAML, o) })
	return r.LatencyMs, err
}

// pingRelay times a relay's TCP port around the tunnel - see pingOptions.
func pingRelay(address string) (pingcheck.Result, error) {
	return pingcheck.PingRelay(address, pingOptions())
}

// provisionProtect is the hook server setup dials with - the same physical
// interface binding as pings, nil while no tunnel is up.
func provisionProtect() func(fd int) bool { return pingOptions().ProtectFD }
