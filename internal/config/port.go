package config

import (
	"bytes"
	"errors"
	"net"

	"gopkg.in/yaml.v3"
)

// Port 8443 to 443.
//
// Servers used to listen on 8443; a TLS server there is one more cheap sign
// for a classifier, while an ordinary site is on 443. New servers listen on
// 443, and old ones answer on 443 as well (forwarded to 8443). Saved configs
// still say 8443, so the apps move them over - but only once the server has
// actually answered on 443 (see the callers), because a server someone set up
// themselves may well listen on 8443 alone.

const (
	LegacyPort    = "8443"
	PreferredPort = "443"
)

// WithPreferredPort returns configYAML with every server endpoint on 8443
// (server, and each entry of servers) moved to 443, and whether anything
// changed. Anything else in the config is left as it is.
func WithPreferredPort(configYAML string) (string, bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(configYAML), &doc); err != nil {
		return "", false, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return "", false, errors.New("config is not a mapping")
	}
	changed := false
	move := func(n *yaml.Node) {
		if n.Kind != yaml.ScalarNode {
			return
		}
		host, port, err := net.SplitHostPort(n.Value)
		if err != nil || port != LegacyPort {
			return
		}
		n.Value = net.JoinHostPort(host, PreferredPort)
		changed = true
	}
	m := doc.Content[0]
	for i := 0; i+1 < len(m.Content); i += 2 {
		switch v := m.Content[i+1]; m.Content[i].Value {
		case "server":
			move(v)
		case "servers":
			if v.Kind == yaml.SequenceNode {
				for _, item := range v.Content {
					move(item)
				}
			}
		}
	}
	if !changed {
		return configYAML, false, nil
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return "", false, err
	}
	if err := enc.Close(); err != nil {
		return "", false, err
	}
	return out.String(), true, nil
}
