package routing

import (
	"bytes"
	"io"
	"net"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// answer builds one DNS response for name with the given IPv4 addresses.
func answer(t *testing.T, name string, ips ...string) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true})
	q := dnsmessage.MustNewName(name + ".")
	b.StartQuestions()
	b.Question(dnsmessage.Question{Name: q, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	b.StartAnswers()
	for _, s := range ips {
		var a [4]byte
		copy(a[:], net.ParseIP(s).To4())
		b.AResource(dnsmessage.ResourceHeader{Name: q, Class: dnsmessage.ClassINET, TTL: 60}, dnsmessage.AResource{A: a})
	}
	msg, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

// feed passes DNS responses through the engine's sniffer, the way tunnelled
// DNS reaches it.
func feed(t *testing.T, e *Engine, msgs ...[]byte) {
	t.Helper()
	for _, m := range msgs {
		s := e.SniffDNS(nopRW{bytes.NewReader(m)})
		buf := make([]byte, 1500)
		if _, err := s.Read(buf); err != nil {
			t.Fatal(err)
		}
	}
}

type nopRW struct{ io.Reader }

func (nopRW) Write(p []byte) (int, error) { return len(p), nil }
func (nopRW) Close() error                { return nil }

func TestDomesticNames(t *testing.T) {
	for name, want := range map[string]bool{
		"yandex.ru": true, "www.gosuslugi.ru.": true, "online.sberbank.ru": true,
		"vk.com": true, "sun9-1.userapi.com": true, "xn--80aswg.xn--p1ai": true,
		"yastatic.net": true, "WILDBERRIES.RU": true,
		"youtube.com": false, "google.ru": false, "www.google.ru": false,
		"tvrain.ru": false, "notvk.com": false, "ru.wikipedia.org": false,
	} {
		if got := isDomesticName(name); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

func TestDomesticBypassInAllMode(t *testing.T) {
	e := NewEngine()
	if !e.DomesticBypass() {
		t.Fatal("bypass must be on by default")
	}
	feed(t, e, answer(t, "yandex.ru", "77.88.55.88"), answer(t, "youtube.com", "142.250.1.1"))

	if e.ShouldTunnel("tcp", "77.88.55.88:443") {
		t.Error("a Russian site should go direct in all mode")
	}
	if !e.ShouldTunnel("tcp", "142.250.1.1:443") {
		t.Error("a foreign site should ride the tunnel")
	}
	if !e.ShouldTunnel("tcp", "203.0.113.9:443") {
		t.Error("an address no answer explained should ride the tunnel")
	}
	if !e.ShouldTunnel("udp", "77.88.55.88:53") {
		t.Error("DNS should stay in the tunnel")
	}

	e.SetDomesticBypass(false)
	if !e.ShouldTunnel("tcp", "77.88.55.88:443") {
		t.Error("with the bypass off everything rides the tunnel")
	}
}

// A CDN address answered for a Russian site and for some other one keeps
// riding the tunnel: the other might be blocked.
func TestDomesticBypassSkipsSharedAddresses(t *testing.T) {
	e := NewEngine()
	feed(t, e, answer(t, "shop.ru", "104.21.0.1"), answer(t, "blocked.example", "104.21.0.1"))
	if !e.ShouldTunnel("tcp", "104.21.0.1:443") {
		t.Error("a shared address should ride the tunnel")
	}
	feed(t, e, answer(t, "blocked.example", "104.21.0.2"), answer(t, "shop.ru", "104.21.0.2"))
	if !e.ShouldTunnel("tcp", "104.21.0.2:443") {
		t.Error("a shared address should ride the tunnel whichever answer came last")
	}
}

// What the user listed rides the tunnel, Russian or not.
func TestDomesticBypassYieldsToTheList(t *testing.T) {
	e := NewEngine()
	<-e.SetSites([]string{"kinopoisk.ru"})
	feed(t, e, answer(t, "www.kinopoisk.ru", "213.180.199.1"), answer(t, "vk.com", "87.240.132.1"))
	if !e.ShouldTunnel("tcp", "213.180.199.1:443") {
		t.Error("a listed Russian site should ride the tunnel")
	}
	if e.ShouldTunnel("tcp", "87.240.132.1:443") {
		t.Error("an unlisted Russian site should go direct")
	}
}

func TestDomesticBypassInSmartModeWithEmptyList(t *testing.T) {
	e := NewEngine()
	e.SetMode(ModeSmart)
	feed(t, e, answer(t, "vk.com", "87.240.132.1"))
	if e.ShouldTunnel("tcp", "87.240.132.1:443") {
		t.Error("smart mode with nothing listed tunnels all but Russian sites")
	}
	if !e.ShouldTunnel("tcp", "93.184.216.34:443") {
		t.Error("smart mode with nothing listed still tunnels the rest")
	}
}

// What one tunnel learned still holds in the next: apps keep the addresses
// they resolved before a reconnect.
func TestDomesticAddressesOutliveTheEngine(t *testing.T) {
	first := NewEngine()
	feed(t, first, answer(t, "ozon.ru", "185.73.192.10"))
	next := NewEngine()
	if next.ShouldTunnel("tcp", "185.73.192.10:443") {
		t.Error("an address learned before the reconnect should still go direct")
	}
	next.SetDomesticBypass(false)
	if first.ShouldTunnel("tcp", "185.73.192.10:443") {
		t.Error("one engine's switch must not turn off another's")
	}
}

// Only the resolver the Windows adapter is given counts as public DoH:
// Google's is what a browser set to Google explicitly talks DoH to.
func TestPublicDoHIsTheAdapterResolverOnly(t *testing.T) {
	for target, want := range map[string]bool{
		"1.1.1.1:443": true, "1.0.0.1:853": true, "[2606:4700:4700::1111]:443": true,
		"8.8.8.8:443": false, "8.8.4.4:443": false, "162.159.61.3:443": false,
		"1.1.1.1:53": false,
	} {
		if got := IsPublicDoH("tcp", target); got != want {
			t.Errorf("%s: %v, want %v", target, got, want)
		}
	}
}
