package main

import "phantom/internal/daemonapi"

// Ad blocking lives in the tunnel's own engine, which on Linux is phantomd's;
// not wired through the daemon yet, so the switch is hidden there.
const adBlockSupported = false

func applyAdBlockPlatform(bool) {}

// The same goes for "Российские сайты мимо VPN": phantomd's engine has it on
// by default, and the switch is hidden.
const domesticBypassSupported = false

func applyDomesticBypassPlatform(bool) {}

// "Всё, кроме исключений" isn't in phantomd yet: Linux keeps "only these".
func applySmartExcludePlatform(bool) {}

const smartExcludeSupported = false

// applyRoutingPlatform hands the smart-VPN settings to phantomd, whose engine
// the tunnel consults per flow. The returned channel closes once the service
// has resolved the new list (or wasn't running - then there is no tunnel to
// update, and the next Connect carries the settings anyway).
func applyRoutingPlatform(sites []string, smart bool) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		withDaemon(false, func(c *daemonapi.Client) error {
			return c.SetRouting(daemonapi.RoutingArgs{Smart: smart, Sites: sites})
		})
	}()
	return done
}
