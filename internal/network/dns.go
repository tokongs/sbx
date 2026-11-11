package network

import (
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

// resolver is a sandbox's DNS server. It answers only for names the sandbox's policy allows, and before answering it
// lets the sandbox connect to the addresses it hands out. Sandboxes can't use other DNS servers, so these are the
// only names they can reach.
type resolver struct {
	// policyMu guards policy. Answering a query holds it for reading, so changing the policy waits for answers in
	// flight, and no answer under the old policy opens the firewall after the change.
	policyMu sync.RWMutex
	policy   Policy

	guestIP netip.Addr
	// sandboxes is the range sandbox addresses come from, which no answer may open.
	sandboxes netip.Prefix
	upstream  []string
	// allow lets the sandbox connect to addrs on ports.
	allow func(addrs []netip.Addr, ports []uint16) error

	logMu sync.Mutex
	log   io.Writer

	servers []*dns.Server
}

// serve starts answering queries on addr's port 53, over UDP and TCP.
func (r *resolver) serve(addr netip.Addr) error {
	hostPort := net.JoinHostPort(addr.String(), "53")

	pc, err := net.ListenPacket("udp4", hostPort)
	if err != nil {
		return fmt.Errorf("listen for DNS on %s: %w", hostPort, err)
	}

	ln, err := net.Listen("tcp4", hostPort)
	if err != nil {
		pc.Close()
		return fmt.Errorf("listen for DNS on %s: %w", hostPort, err)
	}

	r.servers = []*dns.Server{
		{PacketConn: pc, Handler: r},
		{Listener: ln, Handler: r},
	}

	for _, s := range r.servers {
		go s.ActivateAndServe()
	}

	return nil
}

// setPolicy changes the policy once answers in flight are done, after running apply, which updates the firewall to
// match. If apply fails, the policy is unchanged.
func (r *resolver) setPolicy(p Policy, apply func() error) error {
	r.policyMu.Lock()
	defer r.policyMu.Unlock()

	if err := apply(); err != nil {
		return err
	}

	r.policy = p

	return nil
}

func (r *resolver) close() {
	for _, s := range r.servers {
		s.Shutdown()
	}
}

func (r *resolver) ServeDNS(w dns.ResponseWriter, q *dns.Msg) {
	w.WriteMsg(r.answer(w.RemoteAddr(), q))
}

func (r *resolver) answer(from net.Addr, q *dns.Msg) *dns.Msg {
	if len(q.Question) != 1 {
		return rcode(q, dns.RcodeFormatError)
	}

	// Only the sandbox this resolver belongs to may use it, as its answers open that sandbox's firewall.
	if src, ok := addrOf(from); !ok || src != r.guestIP {
		return rcode(q, dns.RcodeRefused)
	}

	r.policyMu.RLock()
	defer r.policyMu.RUnlock()

	question := q.Question[0]
	name := strings.TrimSuffix(strings.ToLower(question.Name), ".")
	ports := r.policy.NamePorts(name)

	if ports == nil && !r.policy.All() {
		r.logf("DENY  %s (not in allowlist)", name)
		return rcode(q, dns.RcodeRefused)
	}

	switch question.Qtype {
	case dns.TypeAAAA, dns.TypeHTTPS, dns.TypeSVCB:
		// Sandboxes have no IPv6, and HTTPS and SVCB records can carry address hints that would skip the A lookup
		// that opens the firewall. An empty answer makes clients fall back to A records.
		return rcode(q, dns.RcodeSuccess)
	}

	resp, err := r.exchange(q)
	if err != nil {
		r.logf("ERROR %s: %v", name, err)
		return rcode(q, dns.RcodeServerFailure)
	}

	// Names allowed only through "*" need nothing opened: the firewall already accepts every public address.
	if ports == nil || question.Qtype != dns.TypeA {
		return resp
	}

	var addrs, denied []netip.Addr

	answers := resp.Answer[:0]

	for _, rr := range resp.Answer {
		if a, ok := rr.(*dns.A); ok {
			addr, ok := netip.AddrFromSlice(a.A.To4())

			switch {
			case !ok || neverReachable(addr) || r.sandboxes.Contains(addr):
				denied = append(denied, addr)
				continue
			case isPrivate(addr):
				// A name can't open a private address: whoever controls its DNS could point it anywhere on the
				// host's networks. Only entries that name the address or its range can, and then they already have.
				if !r.policy.CoversAddr(addr) {
					denied = append(denied, addr)
					continue
				}
			default:
				addrs = append(addrs, addr)
			}
		}

		answers = append(answers, rr)
	}

	resp.Answer = answers

	if len(denied) > 0 {
		r.logf("DENY  %s -> %s (private or host addresses need an address or range entry)", name,
			joinAddrs(denied))
	}

	// Open the firewall before answering, so the sandbox's first connection already gets through.
	if err := r.allow(addrs, ports); err != nil {
		r.logf("ERROR %s: allow %v: %v", name, addrs, err)
		return rcode(q, dns.RcodeServerFailure)
	}

	r.logf("ALLOW %s -> %s (ports %s)", name, joinAddrs(addrs), joinPorts(ports))

	return resp
}

// exchange forwards a query to the host's DNS servers, over TCP if the UDP answer was truncated.
func (r *resolver) exchange(q *dns.Msg) (*dns.Msg, error) {
	var lastErr error = fmt.Errorf("no upstream DNS servers")

	for _, server := range r.upstream {
		c := &dns.Client{Timeout: 5 * time.Second}

		resp, _, err := c.Exchange(q, server)
		if err == nil && resp.Truncated {
			c.Net = "tcp"
			resp, _, err = c.Exchange(q, server)
		}

		if err == nil {
			return resp, nil
		}

		lastErr = err
	}

	return nil, lastErr
}

func (r *resolver) logf(format string, args ...any) {
	if r.log == nil {
		return
	}

	r.logMu.Lock()
	defer r.logMu.Unlock()

	fmt.Fprintf(r.log, "%s %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

// rcode returns an answer to q with no records.
func rcode(q *dns.Msg, code int) *dns.Msg {
	m := new(dns.Msg).SetRcode(q, code)
	m.RecursionAvailable = true

	return m
}

func addrOf(a net.Addr) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return netip.Addr{}, false
	}

	return ap.Addr().Unmap(), true
}

// neverReachable reports whether an address is on the host or its links, which no rule can open. It matches the
// never4 set in the base ruleset.
func neverReachable(a netip.Addr) bool {
	return !a.Is4() || a.IsLoopback() || a.IsUnspecified() || a.IsLinkLocalUnicast() || a.IsMulticast() ||
		a.As4()[0] == 0 || a.As4()[0] >= 240
}

// cgnat is the shared address space VPNs such as Tailscale use. It matches the private4 set with the ranges
// netip.Addr.IsPrivate covers.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// isPrivate reports whether an address is in a private range, which only rules naming it can open.
func isPrivate(a netip.Addr) bool {
	return a.IsPrivate() || cgnat.Contains(a)
}

func joinAddrs(addrs []netip.Addr) string {
	if len(addrs) == 0 {
		return "no addresses"
	}

	s := make([]string, len(addrs))
	for i, a := range addrs {
		s[i] = a.String()
	}

	return strings.Join(s, ", ")
}
