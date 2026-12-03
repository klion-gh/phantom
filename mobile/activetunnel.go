//go:build !windows

package mobile

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"phantom/internal/chain"
	"phantom/internal/config"
	"phantom/internal/pingcheck"
	"phantom/internal/routing"
	"phantom/internal/transport"
)

// The tunnel up right now and the server it goes to, so the auto-selector can
// check the config carrying traffic through it instead of opening a fresh
// handshake to the same server every round - see routing.SetCurrentCheck.
var (
	activeMu     sync.Mutex
	activeTun    *Tunnel
	activeDomain string
)

func setActiveTunnel(t *Tunnel, configYAML string) {
	activeMu.Lock()
	activeTun, activeDomain = t, configDomain(configYAML)
	activeMu.Unlock()
}

func clearActiveTunnel(t *Tunnel) {
	activeMu.Lock()
	if activeTun == t {
		activeTun, activeDomain = nil, ""
	}
	activeMu.Unlock()
}

func configDomain(configYAML string) string {
	cfg, err := config.ParseClientConfig([]byte(configYAML))
	if err != nil {
		return ""
	}
	return cfg.Domain
}

// inTunnelTimeout bounds one check through the tunnel.
const inTunnelTimeout = 8 * time.Second

// checkCurrentInTunnel is the selector's CurrentCheckFunc: a request through
// the tunnel up to c's server, if that is the server the tunnel goes to.
func checkCurrentInTunnel(c routing.Candidate) (bool, error) {
	domain := configDomain(c.YAML)
	activeMu.Lock()
	t, d := activeTun, activeDomain
	activeMu.Unlock()
	if t == nil || t.inner == nil || domain == "" || d != domain {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), inTunnelTimeout)
	defer cancel()
	if _, err := t.inner.CheckInternet(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			return false, nil
		}
		return true, err
	}
	return true, nil
}

// activeEntry is the running tunnel's entry pool and the entry's domain, when
// entry and exit are split; nil otherwise.
func activeEntry() (*transport.ConnPool, string) {
	activeMu.Lock()
	defer activeMu.Unlock()
	if activeTun == nil || activeTun.entryPool == nil {
		return nil, ""
	}
	return activeTun.entryPool, activeTun.entryDomain
}

// checkVia is pingVia for the auto-selector and keep-alive. What they ask is
// whether a config would carry traffic - and with entry and exit split it
// carries it as an exit, through the entry. A server whose address is
// blocked from here fails a direct check yet works fine that way, so while a
// split tunnel is up the config is also checked through its entry, at the
// same time (a blocked address usually times out rather than refuses, and
// waiting for that first would eat the whole check's time), and either
// answer counts.
func checkVia(configYAML string, fn func(string, pingcheck.Options) (pingcheck.Result, error)) (pingcheck.Result, error) {
	entry, entryDomain := activeEntry()
	if entry == nil || strings.EqualFold(configDomain(configYAML), entryDomain) {
		return pingVia(configYAML, fn)
	}
	return pingcheck.FirstOK(
		func() (pingcheck.Result, error) { return pingVia(configYAML, fn) },
		func() (pingcheck.Result, error) {
			return fn(configYAML, pingcheck.Options{DialVia: chain.Via(entry)})
		},
	)
}
