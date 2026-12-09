package routing

import (
	"context"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"phantom/internal/diag"
)

// Mode is how the client decides what belongs in the tunnel.
type Mode string

const (
	// ModeAll is the classic full tunnel: every flow goes through Phantom.
	// The default, and what the client does when routing is untouched.
	ModeAll Mode = "all"

	// ModeSmart tunnels only flows whose destination matches the user's list
	// of sites, and sends everything else straight out. This is the
	// "unblock these specific services, leave the rest of my traffic alone"
	// mode - local services, banking, games and anything latency-sensitive
	// keep their normal path.
	//
	// With SetSmartExclude it is the other way round: everything rides the
	// tunnel except the listed sites and apps ("Всё, кроме исключений").
	ModeSmart Mode = "smart"
)

// Engine is the live routing state a running tunnel consults. One per tunnel;
// safe to reconfigure while flows are being routed, so toggling smart mode or
// editing the site list takes effect without reconnecting.
type Engine struct {
	mu      sync.RWMutex
	mode    Mode
	domains *DomainSet

	// Why each flow went where it went, since the last DiagFields. The
	// "internet went down in smart mode" question is mostly answered by
	// these: listed sites should be a small share, and anything counted
	// under emptyList means smart mode was tunnelling everything.
	whyListed, whyDNS, whyEmptyList, whyAllMode, whyBadTarget, whyDirect, whyApp, whyDomestic atomic.Int64
	whyExcluded, whyExcludedApp                                                               atomic.Int64

	// Smart mode's list is what stays out of the tunnel, not what goes in -
	// see SetSmartExclude.
	exclude atomic.Bool
	// Split DNS: queries for listed names (tunnel) vs everything else (direct).
	dnsListed, dnsUnlisted atomic.Int64
	sites                  atomic.Int64
	// How many apps are listed under "Приложения под обход", and how the
	// platform tells whether a flow came from one of them (SetApps).
	apps    atomic.Int64
	ownerFn OwnerFunc

	// Ad blocking - see adblock.go.
	adBlock    atomic.Bool
	adsBlocked atomic.Int64
	ads        *DomainSet

	// "Российские сайты мимо VPN" - see domestic.go.
	domestic *domesticSet

	// The list as last set, and how to look its names up (SetResolver).
	entries []string
	resolve Resolver
}

// seedLookupTimeout bounds one up-front lookup through the tunnel.
const seedLookupTimeout = 8 * time.Second

func NewEngine() *Engine {
	ads := NewDomainSet()
	ads.Set(adDomains)
	return &Engine{mode: ModeAll, domains: NewDomainSet(), ads: ads, domestic: newDomesticSet()}
}

// Domains exposes the underlying set so the DNS sniffer can learn into it.
func (e *Engine) Domains() *DomainSet { return e.domains }

// SetMode switches routing strategy.
func (e *Engine) SetMode(m Mode) {
	e.mu.Lock()
	changed := e.mode != m
	e.mode = m
	e.mu.Unlock()
	if changed {
		diag.Event(diag.CatRoute, "mode", "mode", m, "sites", e.sites.Load())
	}
}

// Mode returns the current strategy.
func (e *Engine) Mode() Mode {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.mode
}

// SetSites replaces the list of destinations that smart mode tunnels, and
// kicks off a background DNS resolution for every domain in the new list.
//
// Sniffing DNS as it crosses the tunnel (see SniffDNS) can't be the only
// source of IP<->domain knowledge: plenty of lookups never cross it. The OS
// resolver may already hold the answer from before the VPN came up, and a
// growing share of traffic uses DNS-over-HTTPS, which never reaches whatever
// resolver the tunnel is watching. Either way the flow reaches ShouldTunnel
// as a bare IP that matches nothing, and a listed site quietly behaves as
// though it isn't listed - this is what makes "add a site, it works right
// away" actually true instead of "works once something happens to trigger a
// fresh lookup through the tunnel". SniffDNS remains the live top-up for
// names not in the list yet, or CDN addresses picked up after this resolves.
//
// The returned channel closes once every lookup has finished (answered or
// not) - for a caller that wants to act on the new list's addresses, such as
// moving already-open connections to a newly listed site into the tunnel.
func (e *Engine) SetSites(entries []string) <-chan struct{} {
	e.domains.Set(entries)
	e.sites.Store(int64(len(entries)))
	e.mu.Lock()
	e.entries = append([]string(nil), entries...)
	resolve := e.resolve
	e.mu.Unlock()
	diag.Event(diag.CatRoute, "sites", "count", len(entries), "mode", e.Mode(), "empty", e.domains.Empty())
	return seedDomainIPs(e.domains, entries, resolve)
}

// OwnerFunc reports whether the flow from source ("ip:port", as the device
// sent it) to target belongs to one of the listed apps. Platform glue: the
// process table on Windows, the connection owner's uid on Android.
type OwnerFunc func(network, source, target string) bool

// SetApps installs the listed-apps check. count is how many apps are listed;
// with none, no flow is ever attributed (and owner is never called).
func (e *Engine) SetApps(count int, owner OwnerFunc) {
	e.mu.Lock()
	e.ownerFn = owner
	e.mu.Unlock()
	if owner == nil {
		count = 0
	}
	if e.apps.Swap(int64(count)) != int64(count) {
		diag.Event(diag.CatRoute, "apps", "count", count, "mode", e.Mode())
	}
}

// SetSmartExclude picks what smart mode's list means: false (the default) -
// only the listed sites and apps ride the tunnel; true - everything does
// except them. The platform hands the engine the list for the chosen meaning.
func (e *Engine) SetSmartExclude(on bool) {
	if e.exclude.Swap(on) != on {
		diag.Event(diag.CatRoute, "smartExclude", "on", on, "mode", e.Mode())
	}
}

// SmartExclude reports what SetSmartExclude last set.
func (e *Engine) SmartExclude() bool { return e.exclude.Load() }

// excluding reports whether the list is what stays out of the tunnel now.
func (e *Engine) excluding() bool { return e.exclude.Load() && e.Mode() == ModeSmart }

// BypassApp decides a flow ShouldTunnel sent into the tunnel: true when it
// belongs to an app listed under "Приложения мимо VPN", which sends it direct
// after all. Only in smart mode excluding.
func (e *Engine) BypassApp(network, source, target string) bool {
	if e.apps.Load() == 0 || !e.excluding() {
		return false
	}
	e.mu.RLock()
	owner := e.ownerFn
	e.mu.RUnlock()
	if owner == nil || !owner(network, source, target) {
		return false
	}
	e.whyExcludedApp.Add(1)
	return true
}

// TunnelApp decides a flow ShouldTunnel sent direct: true when it belongs to
// a listed app, which sends it through the tunnel after all. Only in smart
// mode, and not excluding - everything is tunnelled otherwise anyway.
func (e *Engine) TunnelApp(network, source, target string) bool {
	if e.apps.Load() == 0 || e.Mode() != ModeSmart || e.exclude.Load() {
		return false
	}
	e.mu.RLock()
	owner := e.ownerFn
	e.mu.RUnlock()
	if owner == nil || !owner(network, source, target) {
		return false
	}
	e.whyApp.Add(1)
	e.whyDirect.Add(-1)
	return true
}

// DiagFields returns (and resets) the per-flow decision counts, plus the
// engine's current state, as key/value pairs for a periodic summary line.
func (e *Engine) DiagFields() []any {
	return []any{
		"mode", e.Mode(),
		"sites", e.sites.Load(),
		"learnedIPs", e.domains.LearnedCount(),
		"whyListed", e.whyListed.Swap(0),
		"whyDNS", e.whyDNS.Swap(0),
		"whyEmptyList", e.whyEmptyList.Swap(0),
		"whyAllMode", e.whyAllMode.Swap(0),
		"whyBadTarget", e.whyBadTarget.Swap(0),
		"whyDirect", e.whyDirect.Swap(0),
		"whyApp", e.whyApp.Swap(0),
		"whyDomestic", e.whyDomestic.Swap(0),
		"whyExcluded", e.whyExcluded.Swap(0),
		"whyExcludedApp", e.whyExcludedApp.Swap(0),
		"smartExclude", e.exclude.Load(),
		"domestic", e.DomesticBypass(),
		"domesticIPs", e.domestic.count(),
		"adBlock", e.adBlock.Load(),
		"adsBlocked", e.adsBlocked.Swap(0),
		"apps", e.apps.Load(),
		"dnsListed", e.dnsListed.Swap(0),
		"dnsUnlisted", e.dnsUnlisted.Swap(0),
	}
}

// TunnelDNSQuery decides where one DNS query goes under split DNS (see
// internal/netstack/splitdns.go): through the tunnel for a listed name - its
// answer is what teaches the engine the site's addresses, and resolving it
// locally is how it comes back poisoned - and directly for anything else, the
// way it would resolve with the VPN off.
//
// Outside smart mode, or with an empty list (where smart mode tunnels
// everything - see ShouldTunnel), every query rides the tunnel as before.
//
// false no longer means "ask the network's resolver": the platforms map it to
// netstack.RouteTunnelFirst - through the tunnel too, falling back to a public
// resolver directly only when the tunnel doesn't answer. The network's own
// resolver - in Russia, the operator's - answers blocked names with nothing
// or a wrong address, and is part of how the blocking works, so it is never
// asked. true is tunnel only, with no fallback.
func (e *Engine) TunnelDNSQuery(qname string) bool {
	if e.Mode() != ModeSmart || e.domains.Empty() || e.exclude.Load() {
		return true
	}
	if e.domains.MatchesName(qname) {
		e.dnsListed.Add(1)
		return true
	}
	e.dnsUnlisted.Add(1)
	return false
}

// Resolver looks a name up for the engine. The platforms hand it one that
// asks through the tunnel (netstack.Tunnel.LookupIP).
type Resolver func(ctx context.Context, host string) ([]net.IP, error)

// SetResolver gives the engine its way to learn listed sites' addresses up
// front, and learns the current list's straight away. nil - no tunnel up -
// means no up-front lookups at all: the device's own resolver is never asked,
// since in Russia it answers blocked names with nothing. The DNS sniffer still
// learns from answers as they pass.
func (e *Engine) SetResolver(r Resolver) {
	e.mu.Lock()
	e.resolve = r
	entries := e.entries
	e.mu.Unlock()
	if r != nil && len(entries) > 0 {
		seedDomainIPs(e.domains, entries, r)
	}
}

// seedDomainIPs resolves each name-based entry once, immediately, through
// resolve, and feeds the answers into set. Literal IPs and CIDRs already
// match without any DNS involved, so only names need this. With no resolver
// nothing is looked up. The channel closes when all lookups are done.
func seedDomainIPs(set *DomainSet, entries []string, resolve Resolver) <-chan struct{} {
	if resolve == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	var wg sync.WaitGroup
	for _, raw := range entries {
		name := strings.ToLower(strings.TrimSpace(raw))
		name = strings.TrimPrefix(name, "https://")
		name = strings.TrimPrefix(name, "http://")
		if slash := strings.IndexByte(name, '/'); slash >= 0 {
			name = name[:slash]
		}
		name = strings.TrimSuffix(name, ".")
		name = strings.TrimPrefix(name, "*.")
		if name == "" || net.ParseIP(name) != nil {
			continue
		}
		wg.Add(1)
		go func(host string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), seedLookupTimeout)
			ips, err := resolve(ctx, host)
			cancel()
			if err != nil || len(ips) == 0 {
				// A listed site's own name - the user typed it, so logging it
				// reveals nothing they didn't choose to put in the list.
				diag.Event(diag.CatRoute, "seedResolveFail", "site", host, "err", err)
				return
			}
			set.Learn(host, ips)
		}(name)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	return done
}

// ShouldTunnel decides one flow. target is "ip:port" as seen by netstack.
func (e *Engine) ShouldTunnel(network, target string) bool {
	e.mu.RLock()
	mode := e.mode
	e.mu.RUnlock()

	host, port, err := net.SplitHostPort(target)
	excluding := mode == ModeSmart && e.exclude.Load()

	// Where everything else rides the tunnel, Russian sites still go direct
	// (domestic.go) - unless the user listed them, which says "through the
	// VPN" whatever the mode. (Excluding, a listed site goes direct anyway.)
	if mode != ModeSmart || excluding || e.domains.Empty() && e.apps.Load() == 0 {
		if err == nil && port != "53" && e.bypassDomestic(host) && !e.domains.Match(host) {
			e.whyDomestic.Add(1)
			return false
		}
	}

	if mode != ModeSmart {
		e.whyAllMode.Add(1)
		return true
	}
	if excluding {
		// Everything but the listed sites; DNS and unparseable targets
		// ride the tunnel as in the other mode.
		if err == nil && port != "53" && e.domains.Match(host) {
			e.whyExcluded.Add(1)
			return false
		}
		e.whyAllMode.Add(1)
		return true
	}
	// An empty list in smart mode would send *everything* direct - i.e.
	// silently behave as if the VPN were off. Tunnelling instead is the safer
	// reading of "I turned a VPN on": the UI is what stops the user getting
	// here with nothing listed, and this is the backstop if they do.
	if e.domains.Empty() && e.apps.Load() == 0 {
		e.whyEmptyList.Add(1)
		return true
	}

	if err != nil {
		e.whyBadTarget.Add(1)
		return true
	}
	// DNS that reaches this rule rides the tunnel. UDP DNS normally doesn't
	// get here at all: split DNS decides it per queried name instead (see
	// TunnelDNSQuery). What's left - DNS over TCP, or a platform without a
	// direct path - keeps the old rule: resolving a blocked domain locally is
	// how it comes back poisoned, and the tunnel is where the sniffer learns.
	if port == "53" {
		e.whyDNS.Add(1)
		return true
	}
	if e.domains.Match(host) {
		e.whyListed.Add(1)
		return true
	}
	e.whyDirect.Add(1)
	return false
}
