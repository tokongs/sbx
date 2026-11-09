package network

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// defaultPorts are the ports an allowlist entry without a port opens.
var defaultPorts = []uint16{80, 443}

// Policy is a parsed network allowlist, as described for api.Network.Allow. Its zero value allows nothing.
type Policy struct {
	names    []nameRule
	prefixes []PrefixRule
	all      bool
}

type nameRule struct {
	// domain is a host name, or a domain whose subdomains match if wildcard is set.
	domain   string
	wildcard bool
	ports    []uint16
}

// PrefixRule allows an IPv4 address range on some ports.
type PrefixRule struct {
	Prefix netip.Prefix
	Ports  []uint16
}

// ParsePolicy parses allowlist entries.
func ParsePolicy(allow []string) (Policy, error) {
	var p Policy

	for _, entry := range allow {
		entry = strings.ToLower(strings.TrimSpace(entry))

		switch entry {
		case "":
			continue
		case "*":
			p.all = true
			continue
		}

		if err := p.add(entry); err != nil {
			return Policy{}, fmt.Errorf("network allow entry %q: %w", entry, err)
		}
	}

	return p, nil
}

func (p *Policy) add(entry string) error {
	host, ports := entry, defaultPorts

	if h, portStr, err := net.SplitHostPort(entry); err == nil {
		port, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || port == 0 {
			return fmt.Errorf("invalid port %q", portStr)
		}

		host, ports = h, []uint16{uint16(port)}
	}

	if prefix, ok := parsePrefix(host); ok {
		if !prefix.Addr().Is4() {
			return fmt.Errorf("only IPv4 addresses are supported")
		}

		p.prefixes = append(p.prefixes, PrefixRule{Prefix: prefix.Masked(), Ports: ports})

		return nil
	}

	r := nameRule{domain: host, ports: ports}
	if rest, ok := strings.CutPrefix(host, "*."); ok {
		r.domain, r.wildcard = rest, true
	}

	if !validHostname(r.domain) {
		return fmt.Errorf("invalid host %q", r.domain)
	}

	p.names = append(p.names, r)

	return nil
}

func parsePrefix(s string) (netip.Prefix, bool) {
	if prefix, err := netip.ParsePrefix(s); err == nil {
		return prefix, true
	}

	if addr, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(addr, addr.BitLen()), true
	}

	return netip.Prefix{}, false
}

func validHostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}

	for label := range strings.SplitSeq(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}

		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}

	// A name of only digits and dots is a malformed address, not a host.
	return strings.Trim(h, "0123456789.") != ""
}

// NamePorts returns the ports a host name may be reached on through rules that name it, or nil if none do.
func (p Policy) NamePorts(name string) []uint16 {
	name = strings.TrimSuffix(strings.ToLower(name), ".")

	var ports []uint16

	for _, r := range p.names {
		if name == r.domain && !r.wildcard || r.wildcard && strings.HasSuffix(name, "."+r.domain) {
			for _, port := range r.ports {
				if !slices.Contains(ports, port) {
					ports = append(ports, port)
				}
			}
		}
	}

	slices.Sort(ports)

	return ports
}

// Prefixes returns the rules for addresses and ranges.
func (p Policy) Prefixes() []PrefixRule {
	return p.prefixes
}

// CoversAddr reports whether an address or range entry includes addr.
func (p Policy) CoversAddr(addr netip.Addr) bool {
	return slices.ContainsFunc(p.prefixes, func(r PrefixRule) bool { return r.Prefix.Contains(addr) })
}

// All reports whether the policy contains "*", which allows every public address on every port.
func (p Policy) All() bool {
	return p.all
}

// Empty reports whether the policy allows nothing.
func (p Policy) Empty() bool {
	return !p.all && len(p.names) == 0 && len(p.prefixes) == 0
}
