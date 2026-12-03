// Package chain splits where a client enters from where its traffic leaves.
//
// The config the user picks is the exit: its server is the address sites
// see. Another of the user's configs is the entry: the client connects to it
// - the only address the network in between ever sees - and through it opens
// a plain TCP connection to the exit server, over which it runs an ordinary
// Phantom session. Every flow rides that inner session, so it leaves from the
// exit.
//
// Why: an exit address gets reported - an app sees a VPN, an IP-reputation
// database files a data-centre address with live users behind it - and ends
// up on a block list. With the two split, what gets reported is an address
// clients never connect to from inside, so blocking it costs them nothing;
// the entry, which they do connect to, is never visible to a site. A server
// already blocked from inside (by its IPv4 address) still makes a fine exit.
//
// Nothing changes on the servers: the entry just sees one more TCP connection
// to some host on 443, the exit one more client.
package chain

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"phantom/internal/config"
	"phantom/internal/transport"
	"phantom/internal/tunnel"
)

// MaxEntries is how many entry configs one connect tries before giving up on
// the chain and connecting to the exit directly.
const MaxEntries = 3

// EntryTimeout bounds connecting to one entry; ExitTimeout the inner session
// to the exit through it.
const (
	EntryTimeout = 7 * time.Second
	ExitTimeout  = 10 * time.Second
)

// Budget bounds the whole split attempt - every entry, through the relay and
// directly - before the connect falls back to the exit directly. Without it
// three entries on two paths each could take most of a minute, longer than
// "Поддерживать соединение" waits for a connect it asked for (and longer
// than anyone waits looking at a spinner).
const Budget = 18 * time.Second

// Deadline tracks Budget for one connect.
type Deadline struct{ end time.Time }

// NewDeadline starts the budget for one connect.
func NewDeadline() Deadline { return Deadline{end: time.Now().Add(Budget)} }

// Next returns how long the next step may take - at most max, at most what
// is left - and false once too little is left for a step to be worth it.
func (d Deadline) Next(max time.Duration) (time.Duration, bool) {
	left := time.Until(d.end)
	if left < 2*time.Second {
		return 0, false
	}
	if left < max {
		return left, true
	}
	return max, true
}

// Via returns a dial function for transport.TLSClientConfig.DialVia: every
// connection to the exit is a stream through the entry's pool, opened by the
// entry server to the exit's address.
func Via(entry *transport.ConnPool) func(ctx context.Context, addr string) (net.Conn, error) {
	return func(ctx context.Context, addr string) (net.Conn, error) {
		mux, err := entry.Get(ctx)
		if err != nil {
			return nil, fmt.Errorf("entry: %w", err)
		}
		s, err := mux.Open(addr)
		if err != nil {
			return nil, fmt.Errorf("entry stream: %w", err)
		}
		return newStreamConn(s, addr), nil
	}
}

// ErrSameServer is a candidate entry that is the exit itself.
var ErrSameServer = errors.New("entry is the exit's server")

// SameServer reports whether two configs point at the same server: same
// domain, or an endpoint host in common.
func SameServer(a, b *config.ClientConfig) bool {
	if a.Domain != "" && strings.EqualFold(a.Domain, b.Domain) {
		return true
	}
	hosts := map[string]bool{}
	for _, ep := range a.ServerList() {
		if h, _, err := net.SplitHostPort(ep); err == nil {
			hosts[strings.ToLower(h)] = true
		}
	}
	for _, ep := range b.ServerList() {
		if h, _, err := net.SplitHostPort(ep); err == nil && hosts[strings.ToLower(h)] {
			return true
		}
	}
	return false
}

// What the client knows about each config as an entry: its last ping from
// here, and which entry last worked for which exit.
var (
	mu        sync.Mutex
	pings     = map[string]pingNote{} // by key(yaml)
	lastEntry = map[string]string{}   // key(exit yaml) -> key(entry yaml)
)

type pingNote struct {
	ok bool
	ms int64
}

// key identifies a config by its server, not its exact text: the same config
// moved to port 443, or re-saved, is still the same entry.
func key(yaml string) string {
	cfg, err := config.ParseClientConfig([]byte(yaml))
	if err != nil {
		return yaml
	}
	return strings.ToLower(cfg.Domain) + "|" + strings.Join(cfg.ServerList(), ",")
}

// NotePing records a ping of a config made directly from this device - how
// reachable it is as an entry.
func NotePing(yaml string, ok bool, ms int64) {
	k := key(yaml)
	mu.Lock()
	pings[k] = pingNote{ok: ok, ms: ms}
	mu.Unlock()
}

// Remember records that entry carried exit, so it's tried first next time.
func Remember(exitYAML, entryYAML string) {
	mu.Lock()
	lastEntry[key(exitYAML)] = key(entryYAML)
	mu.Unlock()
}

// Order picks the entries to try for exit out of candidates (the user's
// other configs): never the exit's own server, the one that worked last time
// first, then by ping from here - answering ones fastest first, unpinged
// ones next, ones that didn't answer last. At most MaxEntries.
func Order(exitYAML string, candidates []string) []string {
	exit, err := config.ParseClientConfig([]byte(exitYAML))
	if err != nil {
		return nil
	}
	type cand struct {
		yaml  string
		rank  int
		ms    int64
		index int
	}
	mu.Lock()
	last := lastEntry[key(exitYAML)]
	var list []cand
	seen := map[string]bool{}
	for i, y := range candidates {
		cfg, err := config.ParseClientConfig([]byte(y))
		if err != nil || SameServer(exit, cfg) {
			continue
		}
		k := key(y)
		if seen[k] {
			continue
		}
		seen[k] = true
		c := cand{yaml: y, index: i, rank: 2}
		if p, ok := pings[k]; ok {
			if p.ok {
				c.rank, c.ms = 1, p.ms
			} else {
				c.rank = 3
			}
		}
		if k == last {
			c.rank = 0
		}
		list = append(list, c)
	}
	mu.Unlock()
	// Insertion sort: a handful of configs.
	for i := 1; i < len(list); i++ {
		for j := i; j > 0; j-- {
			a, b := list[j-1], list[j]
			if a.rank < b.rank || a.rank == b.rank && (a.ms < b.ms || a.ms == b.ms && a.index <= b.index) {
				break
			}
			list[j-1], list[j] = b, a
		}
	}
	if len(list) > MaxEntries {
		list = list[:MaxEntries]
	}
	out := make([]string, len(list))
	for i, c := range list {
		out[i] = c.yaml
	}
	return out
}

// SplitConfigs splits the "---"-separated list the apps hand over (one YAML
// document per config) into the configs.
func SplitConfigs(joined string) []string {
	var out []string
	for _, part := range strings.Split(strings.ReplaceAll(joined, "\r\n", "\n"), "\n---\n") {
		if p := strings.TrimSpace(part); p != "" && p != "---" {
			out = append(out, p)
		}
	}
	return out
}

// streamConn is a tunnel stream as a net.Conn, for TLS to run over. Only
// what the client's handshake needs: a deadline closes the stream.
type streamConn struct {
	s      *tunnel.Stream
	remote chainAddr

	mu    sync.Mutex
	timer *time.Timer
}

func newStreamConn(s *tunnel.Stream, target string) *streamConn {
	return &streamConn{s: s, remote: chainAddr(target)}
}

func (c *streamConn) Read(p []byte) (int, error)  { return c.s.Read(p) }
func (c *streamConn) Write(p []byte) (int, error) { return c.s.Write(p) }

func (c *streamConn) Close() error {
	c.SetDeadline(time.Time{})
	return c.s.Close()
}

func (c *streamConn) LocalAddr() net.Addr  { return chainAddr("entry") }
func (c *streamConn) RemoteAddr() net.Addr { return c.remote }

func (c *streamConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	if t.IsZero() {
		return nil
	}
	c.timer = time.AfterFunc(time.Until(t), func() { c.s.Close() })
	return nil
}

func (c *streamConn) SetReadDeadline(t time.Time) error  { return c.SetDeadline(t) }
func (c *streamConn) SetWriteDeadline(t time.Time) error { return c.SetDeadline(t) }

// chainAddr names the exit as seen through the entry.
type chainAddr string

func (a chainAddr) Network() string { return "chain" }
func (a chainAddr) String() string  { return "via-entry:" + string(a) }
