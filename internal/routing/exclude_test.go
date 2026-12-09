package routing

import "testing"

// "Всё, кроме исключений": the same list, the other way round - listed sites
// and apps go direct, everything else rides the tunnel.
func TestSmartExclude(t *testing.T) {
	e := NewEngine()
	e.SetMode(ModeSmart)
	e.SetSmartExclude(true)
	e.SetDomesticBypass(false)
	<-e.SetSites([]string{"game.example"})
	feed(t, e, answer(t, "game.example", "198.51.100.5"))

	if e.ShouldTunnel("tcp", "198.51.100.5:443") {
		t.Error("an excluded site should go direct")
	}
	if !e.ShouldTunnel("tcp", "203.0.113.9:443") {
		t.Error("everything not excluded should ride the tunnel")
	}
	if !e.ShouldTunnel("udp", "198.51.100.5:53") {
		t.Error("DNS should stay in the tunnel")
	}
	if !e.TunnelDNSQuery("game.example") || !e.TunnelDNSQuery("other.example") {
		t.Error("excluding, DNS goes as in the all mode")
	}

	e.SetApps(1, func(network, source, target string) bool { return source == "10.0.0.2:5000" })
	if !e.BypassApp("udp", "10.0.0.2:5000", "203.0.113.9:8000") {
		t.Error("an excluded app's flow should bypass the tunnel")
	}
	if e.BypassApp("udp", "10.0.0.2:6000", "203.0.113.9:8000") {
		t.Error("another app's flow should not")
	}
	if e.TunnelApp("udp", "10.0.0.2:5000", "198.51.100.5:443") {
		t.Error("excluding, the list never pulls a flow into the tunnel")
	}

	// Back to "only the listed": the same calls mean the opposite.
	e.SetSmartExclude(false)
	if !e.ShouldTunnel("tcp", "198.51.100.5:443") || e.ShouldTunnel("tcp", "203.0.113.9:443") {
		t.Error("including, only the listed site should ride the tunnel")
	}
	if e.BypassApp("udp", "10.0.0.2:5000", "203.0.113.9:8000") {
		t.Error("including, no app bypasses")
	}
	if !e.TunnelApp("udp", "10.0.0.2:5000", "203.0.113.9:8000") {
		t.Error("including, a listed app rides the tunnel")
	}
}
