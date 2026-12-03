package pingcheck

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

// With DialVia the server is reached through another one: nothing resolved
// or dialed from here, the server's own endpoint handed to the entry - a
// name that doesn't resolve here at all still gets there.
func TestPingWithDialsThroughTheEntry(t *testing.T) {
	var got []string
	_, err := PingWith(fixtureYAML("blocked.invalid:443"), Options{
		DialVia: func(ctx context.Context, addr string) (net.Conn, error) {
			got = append(got, addr)
			return nil, errors.New("entry says no")
		},
	})
	if err == nil {
		t.Fatal("a failed dial through the entry should fail the ping")
	}
	if len(got) != 1 || got[0] != "blocked.invalid:443" {
		t.Fatalf("dialed through the entry: %v", got)
	}
}

func TestFirstOKTakesWhicheverAnswers(t *testing.T) {
	slowFail := func() (Result, error) { time.Sleep(50 * time.Millisecond); return Result{}, errors.New("direct") }
	ok := func() (Result, error) { return Result{LatencyMs: 7}, nil }
	if r, err := FirstOK(slowFail, ok); err != nil || r.LatencyMs != 7 {
		t.Fatalf("got %v, %v", r, err)
	}
	fail2 := func() (Result, error) { return Result{}, errors.New("via") }
	if _, err := FirstOK(slowFail, fail2); err == nil || err.Error() != "direct" {
		t.Fatalf("both failing should report the direct error, got %v", err)
	}
}
