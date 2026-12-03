package routing

import (
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Domestic bypass ("Российские сайты мимо VPN"): Russian sites and services
// connect directly, the way they would with the VPN off, even in the mode
// that carries everything else through the tunnel.
//
// Why: a bank, Госуслуги, a marketplace or VK seeing a foreign data-centre
// address is what gets a session flagged, a payment declined or an account
// asked to verify - and every such connection through our server is one more
// reason for that server's address to stand out. They aren't blocked here, so
// nothing is lost by sending them around the tunnel.
//
// How a flow is matched: netstack hands the engine a bare IP, so the names
// are tied to addresses by the DNS answers passing through the tunnel (see
// Engine.SniffDNS). An address goes direct only while the most recent answers
// tied it to a domestic name and no other - one a foreign CDN also answered
// for a different, possibly blocked, site keeps going through the tunnel.

// domesticSuffixes are the names treated as domestic: Russian TLDs, and the
// big Russian services that live on other ones (with their CDNs).
var domesticSuffixes = []string{
	// Country and city TLDs: .ru .su .рф .москва .moscow .tatar .дети
	"ru", "su", "xn--p1ai", "xn--80adxhks", "moscow", "tatar", "xn--d1acj3b",
	// VK, Одноклассники, Mail.ru, MAX
	"vk.com", "vk.me", "vk.link", "vkuser.net", "userapi.com", "vk-cdn.net",
	"vk-portal.net", "vkuseraudio.net", "vkuservideo.net", "mvk.com",
	"mycdn.me", "okcdn.ru", "ok.me", "mradx.net", "imgsmail.ru",
	// Яндекс
	"yandex.net", "yandex.com", "yastatic.net", "yandex.cloud", "yango.com",
	"kinopoisk.ru",
	// Маркетплейсы, банки, сервисы
	"ozonusercontent.com", "avito.st", "sberbank.com", "sber.com", "2gis.com",
	"wbstatic.net", "ngenix.net",
}

// domesticExceptions are names under the suffixes above that are blocked in
// Russia, or belong to foreign services whose addresses blocked sites share:
// they keep going through the tunnel.
var domesticExceptions = []string{
	"google.ru", "youtube.ru", "googleapis.ru",
	"tvrain.ru", "kasparov.ru", "grani.ru", "ej.ru", "newtimes.ru",
	"rutracker.ru", "rutor.ru", "linkedin.ru", "nnmclub.ru",
}

// domesticTTL is how long an answer ties an address to its name - the same
// lifetime the user's list gives learned addresses.
const domesticTTL = learnedTTL

// maxDomesticIPs bounds the table: every DNS answer passes through it, not
// only listed names'.
const maxDomesticIPs = 16384

type domesticAddr struct {
	domestic time.Time // last answer tying it to a domestic name
	other    time.Time // last answer tying it to any other name
}

// domesticTable ties addresses to names for the domestic bypass. One per
// process, shared by every engine: on Android each connect builds a new
// engine, and apps keep using the addresses they resolved before it - with a
// fresh table those would all ride the tunnel until their DNS cache expired.
type domesticTable struct {
	mu    sync.RWMutex
	addrs map[string]domesticAddr
}

var sharedDomestic = &domesticTable{addrs: map[string]domesticAddr{}}

// domesticSet is one engine's view: the shared table and its own switch.
type domesticSet struct {
	*domesticTable
	on atomic.Bool
}

func newDomesticSet() *domesticSet {
	d := &domesticSet{domesticTable: sharedDomestic}
	d.on.Store(true)
	return d
}

// isDomesticName reports whether name is one of domesticSuffixes and not an
// exception.
func isDomesticName(name string) bool {
	n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	if n == "" {
		return false
	}
	return matchesAnySuffix(n, domesticSuffixes) && !matchesAnySuffix(n, domesticExceptions)
}

// observe records one DNS answer: name resolved to ips.
func (d *domesticTable) observe(name string, ips []net.IP) {
	if len(ips) == 0 {
		return
	}
	domestic := isDomesticName(name)
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.addrs) >= maxDomesticIPs {
		for ip, a := range d.addrs {
			if now.Sub(a.domestic) > domesticTTL && now.Sub(a.other) > domesticTTL {
				delete(d.addrs, ip)
			}
		}
		if len(d.addrs) >= maxDomesticIPs {
			d.addrs = map[string]domesticAddr{}
		}
	}
	for _, ip := range ips {
		key := ip.String()
		a := d.addrs[key]
		if domestic {
			a.domestic = now
		} else {
			a.other = now
		}
		d.addrs[key] = a
	}
}

// match reports whether a flow to host (a bare IP) goes direct: recently
// answered for a domestic name, and not for any other.
func (d *domesticTable) match(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return isDomesticName(host)
	}
	d.mu.RLock()
	a, ok := d.addrs[ip.String()]
	d.mu.RUnlock()
	if !ok {
		return false
	}
	now := time.Now()
	return now.Sub(a.domestic) <= domesticTTL && now.Sub(a.other) > domesticTTL
}

func (d *domesticTable) count() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return len(d.addrs)
}

// SetDomesticBypass turns "Российские сайты мимо VPN" on or off. On by
// default.
func (e *Engine) SetDomesticBypass(on bool) { e.domestic.on.Store(on) }

// DomesticBypass reports whether the domestic bypass is on.
func (e *Engine) DomesticBypass() bool { return e.domestic.on.Load() }

// bypassDomestic reports whether a flow to host goes direct as domestic.
func (e *Engine) bypassDomestic(host string) bool {
	return e.domestic.on.Load() && e.domestic.match(host)
}
