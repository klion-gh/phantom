package routing

import (
	"io"
	"net"

	"golang.org/x/net/dns/dnsmessage"
)

// SniffDNS wraps a UDP flow that carries DNS (destination port 53) so every
// response passing back through it teaches set which IPs belong to which name.
//
// Why this is needed at all: by the time an app opens a TCP connection, it has
// already resolved the name and is dialing a bare IP - the domain the user
// actually listed is long gone. The DNS answer that produced that IP, however,
// crosses the same tunnel moments earlier, so watching it is what makes
// "route youtube.com through the VPN" expressible at the IP level.
//
// This reads the bytes as they stream past rather than intercepting anything:
// the message is parsed on its way to the app, unchanged either way, so a
// malformed or unparseable response is simply not learned from.
//
// Limits worth knowing: an app doing its own DNS-over-HTTPS/TLS resolves
// nothing through here, so its flows can only be matched by a literal IP/CIDR
// entry. That is inherent to any client that isn't a full resolver, not
// specific to this implementation.
func SniffDNS(inner io.ReadWriteCloser, set *DomainSet) io.ReadWriteCloser {
	return &dnsSniffer{inner: inner, learn: set.Learn}
}

// SniffDNS is the engine's sniffer: answers teach both the user's list (see
// the function above) and the domestic bypass, which needs every answer -
// domestic or not - to know who an address belongs to (see domestic.go).
func (e *Engine) SniffDNS(inner io.ReadWriteCloser) io.ReadWriteCloser {
	return &dnsSniffer{inner: inner, learn: func(name string, ips []net.IP) {
		e.domains.Learn(name, ips)
		e.domestic.observe(name, ips)
	}}
}

type dnsSniffer struct {
	inner io.ReadWriteCloser
	learn func(name string, ips []net.IP)
}

func (d *dnsSniffer) Read(p []byte) (int, error) {
	n, err := d.inner.Read(p)
	if n > 0 {
		// One Read is one datagram here (see netstack's spliceUDP), so the
		// buffer holds exactly one complete DNS message - no framing needed.
		if name, ips := parseAnswer(p[:n]); len(ips) > 0 {
			d.learn(name, ips)
		}
	}
	return n, err
}

func (d *dnsSniffer) Write(p []byte) (int, error) { return d.inner.Write(p) }
func (d *dnsSniffer) Close() error                { return d.inner.Close() }

// learnFromResponse pulls the A/AAAA records out of one DNS response and hands
// them to the set, keyed by the name that was actually asked about.
//
// CNAME chains are handled by keying everything on the *question* name: if the
// user listed "youtube.com" and the answer is a CNAME to some CDN host with
// the addresses attached to that alias, those addresses are still learned for
// youtube.com, which is what the user meant.
func learnFromResponse(msg []byte, set *DomainSet) {
	if name, ips := parseAnswer(msg); len(ips) > 0 {
		set.Learn(name, ips)
	}
}

// parseAnswer returns the question name of one DNS response and the A/AAAA
// addresses in its answer section (nil when it isn't a usable response).
func parseAnswer(msg []byte) (string, []net.IP) {
	var parser dnsmessage.Parser
	header, err := parser.Start(msg)
	if err != nil || !header.Response {
		return "", nil
	}
	question, err := parser.Question()
	if err != nil {
		return "", nil
	}
	name := question.Name.String()
	if err := parser.SkipAllQuestions(); err != nil {
		return "", nil
	}

	var ips []net.IP
	for {
		answer, err := parser.AnswerHeader()
		if err != nil {
			break
		}
		switch answer.Type {
		case dnsmessage.TypeA:
			r, err := parser.AResource()
			if err != nil {
				return "", nil
			}
			ip := make(net.IP, len(r.A))
			copy(ip, r.A[:])
			ips = append(ips, ip)
		case dnsmessage.TypeAAAA:
			r, err := parser.AAAAResource()
			if err != nil {
				return "", nil
			}
			ip := make(net.IP, len(r.AAAA))
			copy(ip, r.AAAA[:])
			ips = append(ips, ip)
		default:
			if err := parser.SkipAnswer(); err != nil {
				return "", nil
			}
		}
	}
	return name, ips
}
