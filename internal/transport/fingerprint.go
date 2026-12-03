package transport

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	utls "github.com/refraction-networking/utls"

	"phantom/internal/diag"
)

// Why the ClientHello and the pacing of handshakes matter as much as they do:
// as reverse-engineered in June 2026 ("О схеме ограничений РКН в июне 2026-го",
// Habr), TSPU freezes every connection to a server for ~120s when *all three*
// of these hold for one TLS connection attempt:
//
//  1. the server's IP is in a "suspicious" subnet (foreign and, since June,
//     several Russian datacenters);
//  2. the ClientHello fingerprint is on its list - Chrome, Safari, iOS - while
//     Firefox, Android OkHttp, Edge, 360 and QQ pass on most operators;
//  3. more than 3 attempts to the same SNI arrived less than ~350-400ms apart
//     within the last 60s.
//
// Breaking any one of them is enough. Condition 1 is the operator's choice of
// server, not this code's; the other two are handled here: a non-listed
// fingerprint by default (AutoFingerprint), and a floor on the spacing between
// handshakes to one SNI (waitHandshakeTurn). The source is one author's
// black-box reconstruction and varies by region/operator - which is also why
// the fingerprint stays user-selectable rather than hard-coded.

// AutoFingerprint is what "auto" (and a config with no fingerprint at all)
// resolves to: Firefox, the passing profile with the most reports of actually
// working in June 2026. A var rather than a constant so it can move without
// every config having to be edited, if that stops being true.
//
// Not OkHttp, despite "Android OkHttp" being on the passing list and looking
// like any other Android app: uTLS's only OkHttp profile (Android 11) offers
// TLS 1.2 at most, and the server only speaks TLS 1.3 - it can't connect at
// all (TestEveryFingerprintCompletesTheFullHandshake caught exactly that).
var AutoFingerprint = "firefox"

// getFingerprint maps a config's fingerprint name to a uTLS ClientHelloID.
//
// Deliberately not auto-rotated on failure: a fingerprint change while a
// freeze is in effect was reported to extend it from 120s to 600s. Pick one
// that passes and keep it.
//
// Chrome/Safari stay available for explicit opt-in; their ClientHellos (Chrome
// with its X25519MLKEM768 share especially, ~1.8KB - two TCP segments) are the
// ones currently targeted, and on some operators only the first segment of a
// large ClientHello was seen to arrive at all.
func getFingerprint(name string) (utls.ClientHelloID, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" || n == "auto" {
		n = AutoFingerprint
	}
	switch n {
	case "firefox", "firefox120", "firefox130":
		return utls.HelloFirefox_120, nil
	case "edge":
		return utls.HelloEdge_106, nil
	case "360":
		return utls.Hello360_11_0, nil
	case "qq":
		return utls.HelloQQ_11_1, nil
	case "chrome133", "chrome":
		return utls.HelloChrome_133, nil
	case "chrome131":
		return utls.HelloChrome_131, nil
	case "chrome120":
		return utls.HelloChrome_120, nil
	case "safari16", "safari18", "safari":
		return utls.HelloSafari_16_0, nil
	default:
		return utls.HelloFirefox_120, fmt.Errorf("unknown fingerprint %q", name)
	}
}

// handshakeSpacing is the minimum gap between two TLS handshakes to the same
// SNI from this process - comfortably above the ~350-400ms that makes
// consecutive attempts count as "parallel" (condition 3 above). With it, this
// process alone can never produce the burst, however many things want a
// connection at once: the tunnel redialing, a ping per config, an auto-select
// probe round, all right after a network change.
const handshakeSpacing = 500 * time.Millisecond

// handshakeBudget is the most TLS handshakes to one SNI this process starts in
// handshakeWindow. The reverse-engineered rule (Teplitsa #52, Osetrov): a TLS
// connection is frozen for 120 s when a suspicious subnet and fingerprint
// come together with more than three attempts to one SNI within 60 seconds.
// Spacing alone doesn't keep under that: connecting can take one handshake
// through the relay, one direct, the pool's second connection, plus pings,
// probe rounds and retries - all spaced, and still five or six in a minute.
// So past three, the next one waits for the oldest to leave the window.
const (
	handshakeBudget = 3
	handshakeWindow = 60 * time.Second
)

var handshakeGate = newGate(handshakeBudget, handshakeWindow)

// The budget holds back what can wait: a second pool connection, rotation,
// pings, probe rounds. A handshake made because the tunnel has no connection
// at all - the user pressed connect, or the network came back - goes ahead
// after the spacing alone (it still counts against the budget, pushing the
// background ones further out): making someone wait a minute for the VPN to
// come up would cost more than it hides.
type foregroundKey struct{}

// WithForegroundHandshake marks ctx's handshakes as ones the tunnel is down
// for - see above.
func WithForegroundHandshake(ctx context.Context) context.Context {
	return context.WithValue(ctx, foregroundKey{}, true)
}

func isForegroundHandshake(ctx context.Context) bool {
	v, _ := ctx.Value(foregroundKey{}).(bool)
	return v
}

var spacedLog = diag.NewLimiter(5, time.Minute)

type gate struct {
	mu   sync.Mutex
	next map[string]time.Time

	// budget handshakes per window to one key; 0 means no such limit.
	budget int
	window time.Duration
	starts map[string][]time.Time // reserved start times still in the window
}

func newGate(budget int, window time.Duration) *gate {
	return &gate{next: map[string]time.Time{}, budget: budget, window: window, starts: map[string][]time.Time{}}
}

// waitHandshakeTurn blocks until a handshake to sni may start, reserving the
// slot after it for whoever asks next. A small random jitter is added on top
// so queued handshakes don't go out on an exact metronome either.
func waitHandshakeTurn(ctx context.Context, sni string) error {
	return handshakeGate.wait(ctx, sni, handshakeSpacing+time.Duration(rand.IntN(150))*time.Millisecond)
}

func (g *gate) wait(ctx context.Context, key string, spacing time.Duration) error {
	g.mu.Lock()
	now := time.Now()
	at := g.next[key]
	if at.Before(now) {
		at = now
	}
	if g.budget > 0 {
		if g.starts == nil {
			g.starts = map[string][]time.Time{}
		}
		// Reservations are in time order: the one budget places back is
		// the one this slot has to wait out.
		kept := g.starts[key][:0]
		for _, t := range g.starts[key] {
			if t.After(now.Add(-g.window)) {
				kept = append(kept, t)
			}
		}
		if n := len(kept); n >= g.budget && !isForegroundHandshake(ctx) {
			if free := kept[n-g.budget].Add(g.window); free.After(at) {
				at = free.Add(time.Duration(rand.IntN(2000)) * time.Millisecond)
			}
		}
		g.starts[key] = append(kept, at)
	}
	g.next[key] = at.Add(spacing)
	// Entries only matter within one spacing window; drop stale ones so the
	// map can't grow with every server ever dialed.
	for k, t := range g.next {
		if t.Before(now) {
			delete(g.next, k)
		}
	}
	for k, ts := range g.starts {
		if len(ts) == 0 || ts[len(ts)-1].Before(now.Add(-g.window)) {
			delete(g.starts, k)
		}
	}
	g.mu.Unlock()

	delay := time.Until(at)
	if delay <= 0 {
		return nil
	}
	if ok, _ := spacedLog.Allow(key); ok {
		diag.Event(diag.CatTunnel, "handshakeSpaced", "sni", key, "waitMs", delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		// A caller that gave up hands its slot back, so a ping that
		// timed out in the queue doesn't use up the minute's budget.
		g.release(key, at)
		return ctx.Err()
	}
}

func (g *gate) release(key string, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ts := g.starts[key]
	for i, t := range ts {
		if t.Equal(at) {
			g.starts[key] = append(ts[:i:i], ts[i+1:]...)
			return
		}
	}
}
