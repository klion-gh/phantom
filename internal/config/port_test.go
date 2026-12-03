package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestWithPreferredPortMovesServerAndServers(t *testing.T) {
	in := `server: "example.org:8443"
servers:
  - "example.org:8443"
  - "203.0.113.10:8443"
  - "[2001:db8::1]:8443"
  - "backup.example.org:9443"
domain: "example.org"
psk: "aa"
listen: "127.0.0.1:1080"
`
	out, changed, err := WithPreferredPort(in)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	var cfg ClientConfig
	if err := yaml.Unmarshal([]byte(out), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "example.org:443" {
		t.Errorf("server = %q", cfg.Server)
	}
	want := []string{"example.org:443", "203.0.113.10:443", "[2001:db8::1]:443", "backup.example.org:9443"}
	if strings.Join(cfg.Servers, ",") != strings.Join(want, ",") {
		t.Errorf("servers = %v", cfg.Servers)
	}
	// Only the server endpoints are moved: a local listen address on 8443
	// is the user's business.
	if cfg.Listen != "127.0.0.1:1080" || cfg.Domain != "example.org" {
		t.Errorf("other fields changed: %+v", cfg)
	}
}

func TestWithPreferredPortLeavesOthersAlone(t *testing.T) {
	for _, in := range []string{
		"server: \"example.org:443\"\ndomain: \"example.org\"\n",
		"server: \"example.org:9443\"\ndomain: \"example.org\"\n",
		"listen: \"127.0.0.1:8443\"\nserver: \"example.org:443\"\n",
	} {
		out, changed, err := WithPreferredPort(in)
		if err != nil || changed || out != in {
			t.Errorf("%q: changed=%v err=%v out=%q", in, changed, err, out)
		}
	}
}
