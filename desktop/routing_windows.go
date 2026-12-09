package main

import (
	"io"
	"log"
	"net"

	"phantom/internal/netstack"
	"phantom/internal/routing"
)

// engine is the live routing state the running tunnel consults. Shared rather
// than per-tunnel so the UI can edit it while disconnected and have it apply
// to whatever connects next.
var engine = routing.NewEngine()

// applyAdBlockPlatform turns ad blocking on or off in the engine the tunnel
// consults (internal/routing/adblock.go).
func applyAdBlockPlatform(on bool) { engine.SetAdBlock(on) }

const adBlockSupported = true

// applyDomesticBypassPlatform turns "Российские сайты мимо VPN" on or off in
// the engine the tunnel consults (internal/routing/domestic.go).
func applyDomesticBypassPlatform(on bool) { engine.SetDomesticBypass(on) }

func applySmartExcludePlatform(on bool) { engine.SetSmartExclude(on) }

const smartExcludeSupported = true

const domesticBypassSupported = true

// applyRoutingPlatform puts the smart-VPN settings into this process's own
// engine, which the in-process tunnel consults per flow.
func applyRoutingPlatform(sites []string, smart bool) <-chan struct{} {
	seeded := engine.SetSites(sites)
	if smart {
		engine.SetMode(routing.ModeSmart)
	} else {
		engine.SetMode(routing.ModeAll)
	}
	return seeded
}

// installRouting hooks the shared engine into a freshly built tunnel.
// physicalIfIndex is the real interface captured before the tunnel's default
// route existed - the only way a direct dial escapes the tunnel we just
// created (see directdial.go).
func installRouting(inner *netstack.Tunnel, physicalIfIndex uint32, haveIfIndex bool) {
	// No SetDNSUpstream call here, unlike mobile.go's Android setup - Windows
	// hands out real DNS servers (see wintun.go's configureInterface), so
	// there is no placeholder address for it to rewrite. See wintun.go for
	// why Windows deliberately doesn't use the same placeholder+rewrite trick.
	if !haveIfIndex {
		// Without a physical interface to bind to there is no way to send a
		// flow around the tunnel, so smart mode can't be honoured. Leaving the
		// hooks off means everything is tunnelled, which is the safe reading.
		log.Printf("[routing] no physical interface index - smart routing unavailable this session")
		return
	}
	inner.SetRouting(
		func(network, target string) netstack.RouteDecision {
			// DoH to the adapter's own resolver is refused for the domestic
			// bypass as well as for ad blocking: the browser falls back to
			// ordinary DNS, which the bypass sees - see dohResolvers.
			if engine.BlockFlow(network, target) || engine.DomesticBypass() && routing.IsPublicDoH(network, target) {
				return netstack.RouteBlock
			}
			if engine.ShouldTunnel(network, target) {
				return netstack.RouteTunnel
			}
			return netstack.RouteDirect
		},
		func(network, target string) (io.ReadWriteCloser, error) {
			return dialDirect(network, target, physicalIfIndex)
		},
	)
	// "Приложения под обход": a flow the site rules sent direct still goes
	// through the tunnel when a listed program opened it (apps_windows.go).
	inner.SetAppRouter(engine.TunnelApp)
	// "Приложения мимо VPN": a flow the rules tunnel goes direct when a listed
	// program opened it, its UDP through a cone bound to the physical
	// interface (internal/netstack/bypass.go).
	inner.SetAppBypass(engine.BypassApp, func() (net.PacketConn, error) {
		return listenDirectUDP4(physicalIfIndex)
	})
	inner.SetDNSObserver(func(stream io.ReadWriteCloser) io.ReadWriteCloser {
		return engine.SniffDNS(stream)
	})
	// The engine's own counters ride along on netstack's periodic summary, so
	// one line says both what flowed and why it went where it did.
	inner.SetDiagExtra(engine.DiagFields)
	// Split DNS - see internal/netstack/splitdns.go: listed names ride the
	// tunnel only; the rest ride it too, and go out the physical interface to
	// the public resolver Windows asked (Cloudflare's two addresses, set on the
	// tunnel adapter) only if the tunnel doesn't answer. The network's own resolver
	// is never asked.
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
}
