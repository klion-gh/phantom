package chain

import (
	"strings"
	"testing"
)

func cfg(domain, server string) string {
	return "server: \"" + server + "\"\ndomain: \"" + domain + "\"\npsk: \"" + strings.Repeat("ab", 32) +
		"\"\nserver_public_key: \"" + strings.Repeat("cd", 32) + "\"\n"
}

func TestOrderSkipsTheExitAndRanksByPing(t *testing.T) {
	exit := cfg("exit.example", "exit.example:443")
	sameByHost := cfg("other-name.example", "exit.example:443")
	fast := cfg("fast.example", "fast.example:443")
	slow := cfg("slow.example", "slow.example:443")
	dead := cfg("dead.example", "dead.example:443")
	unknown := cfg("unknown.example", "unknown.example:443")
	NotePing(fast, true, 40)
	NotePing(slow, true, 200)
	NotePing(dead, false, 0)

	got := Order(exit, []string{dead, exit, slow, sameByHost, unknown, fast})
	want := []string{fast, slow, unknown}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("order:\n%v\nwant\n%v", got, want)
	}

	// The entry that carried this exit last time goes first.
	Remember(exit, unknown)
	if got := Order(exit, []string{fast, unknown}); len(got) != 2 || got[0] != unknown {
		t.Fatalf("remembered entry not first: %v", got)
	}
}

func TestOrderWithOnlyTheExit(t *testing.T) {
	exit := cfg("solo.example", "solo.example:443")
	if got := Order(exit, []string{exit}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSplitConfigs(t *testing.T) {
	a, b := cfg("a.example", "a.example:443"), cfg("b.example", "b.example:443")
	got := SplitConfigs(a + "---\n" + b + "\n---\n")
	if len(got) != 2 || !strings.Contains(got[0], "a.example") || !strings.Contains(got[1], "b.example") {
		t.Fatalf("got %q", got)
	}
	if SplitConfigs("") != nil {
		t.Fatal("empty input should give nothing")
	}
}
