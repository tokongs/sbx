package network

import (
	"bytes"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"
)

// table is the nftables table that holds all of sbx's rules. sbxd owns it and recreates it when it starts.
const table = "inet sbx"

// tapPrefix starts the name of every tap device sbx creates. nftables and iptables rules match it as a wildcard.
const tapPrefix = "sbx"

// baseRuleset returns the rules shared by all sandboxes:
//
//   - Traffic from sandboxes is dropped unless the sandbox's own chain, reached through the vms verdict map, accepts
//     it. Replies to accepted connections pass.
//   - Nothing may open a connection into a sandbox, and sandboxes have no IPv6.
//   - Addresses on the host or its links (loopback, link-local such as cloud metadata services, multicast) and other
//     sandboxes are never reachable. Private ranges are only reachable through rules that name them.
//   - Sandboxes may only reach the host for DNS, and only their own resolver.
//   - Allowed traffic leaving the host is masqueraded.
//
// The chains run just before the default filter priority so their drops apply even when other firewalls accept.
func baseRuleset(subnet netip.Prefix) string {
	return fmt.Sprintf(`
table %[1]s {
	set never4 {
		type ipv4_addr
		flags interval
		elements = { 0.0.0.0/8, 127.0.0.0/8, 169.254.0.0/16, 224.0.0.0/4, 240.0.0.0/4 }
	}

	set private4 {
		type ipv4_addr
		flags interval
		elements = { 10.0.0.0/8, 100.64.0.0/10, 172.16.0.0/12, 192.168.0.0/16 }
	}

	map vms {
		type ifname : verdict
	}

	set resolvers {
		type ifname . ipv4_addr
	}

	chain forward {
		type filter hook forward priority filter - 10; policy accept;
		oifname "%[2]s*" ct state established,related accept
		oifname "%[2]s*" counter drop
		iifname "%[2]s*" ct state established,related accept
		iifname "%[2]s*" meta nfproto ipv6 counter drop
		iifname "%[2]s*" ip daddr @never4 counter drop
		iifname "%[2]s*" ip daddr %[3]s counter drop
		iifname "%[2]s*" iifname vmap @vms
		iifname "%[2]s*" counter drop
	}

	chain input {
		type filter hook input priority filter - 10; policy accept;
		iifname "%[2]s*" ct state established,related accept
		iifname "%[2]s*" iifname . ip daddr @resolvers meta l4proto { tcp, udp } th dport 53 accept
		iifname "%[2]s*" counter drop
	}

	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		ip saddr %[3]s oifname != "%[2]s*" masquerade
	}
}
`, table, tapPrefix, subnet)
}

// installBase replaces sbx's table with a fresh one. Declaring the table first makes deleting it work whether or not
// it exists, and nft applies the whole script as one transaction.
func installBase(subnet netip.Prefix) error {
	return nft(fmt.Sprintf("table %s\ndelete table %s\n%s", table, table, baseRuleset(subnet)))
}

func vmChain(tap string) string { return "vm-" + tap }

func vmSet(tap string) string { return "vm-" + tap + "-dns" }

// vmRules returns the script that adds a sandbox's chain. The chain accepts addresses its resolver handed out, on
// the ports their names allow, addresses its rules name, and with "*" every public address.
func vmRules(tap string, hostIP netip.Addr, p Policy) string {
	var b strings.Builder

	chain, set := vmChain(tap), vmSet(tap)

	fmt.Fprintf(&b, "add chain %s %s\n", table, chain)
	fmt.Fprintf(&b, "add set %s %s { type ipv4_addr . inet_proto . inet_service; }\n", table, set)
	writeChainRules(&b, tap, p)
	fmt.Fprintf(&b, "add element %s vms { \"%s\" : jump %s }\n", table, tap, chain)
	fmt.Fprintf(&b, "add element %s resolvers { \"%s\" . %s }\n", table, tap, hostIP)

	return b.String()
}

// replaceRules returns the script that replaces the rules in a sandbox's chain with ones for a new policy, as one
// transaction. With revoke, it also empties the set of addresses the resolver handed out, so names the new policy
// no longer allows stop working once their open connections end; the sandbox has to look names up again first.
func replaceRules(tap string, p Policy, revoke bool) string {
	var b strings.Builder

	fmt.Fprintf(&b, "flush chain %s %s\n", table, vmChain(tap))

	if revoke {
		fmt.Fprintf(&b, "flush set %s %s\n", table, vmSet(tap))
	}

	writeChainRules(&b, tap, p)

	return b.String()
}

// writeChainRules writes the rules of a sandbox's chain, ending with a drop after every accept.
func writeChainRules(b *strings.Builder, tap string, p Policy) {
	chain := vmChain(tap)

	fmt.Fprintf(b, "add rule %s %s ip daddr . meta l4proto . th dport @%s accept\n", table, chain, vmSet(tap))

	for _, r := range p.Prefixes() {
		fmt.Fprintf(b, "add rule %s %s ip daddr %s meta l4proto { tcp, udp } th dport { %s } accept\n",
			table, chain, r.Prefix, joinPorts(r.Ports))
	}

	if p.All() {
		fmt.Fprintf(b, "add rule %s %s ip daddr != @private4 accept\n", table, chain)
	}

	fmt.Fprintf(b, "add rule %s %s counter drop\n", table, chain)
}

// removeVMRules removes a sandbox's chain and everything pointing at it.
func removeVMRules(tap string, hostIP netip.Addr) error {
	steps := []string{
		fmt.Sprintf("delete element %s vms { \"%s\" }", table, tap),
		fmt.Sprintf("delete element %s resolvers { \"%s\" . %s }", table, tap, hostIP),
		fmt.Sprintf("flush chain %s %s", table, vmChain(tap)),
		fmt.Sprintf("delete chain %s %s", table, vmChain(tap)),
		fmt.Sprintf("delete set %s %s", table, vmSet(tap)),
	}

	if err := nft(strings.Join(steps, "\n")); err == nil {
		return nil
	}

	// Some of it may already be gone, which fails the whole transaction. Remove what is left one step at a time.
	var firstErr error

	for _, s := range steps {
		if err := nft(s); err != nil && firstErr == nil && !strings.Contains(err.Error(), "No such file") {
			firstErr = err
		}
	}

	return firstErr
}

// allowAddrs adds addresses to a sandbox's set on the given ports, for TCP and UDP.
func allowAddrs(tap string, addrs []netip.Addr, ports []uint16) error {
	var elems []string

	for _, a := range addrs {
		for _, port := range ports {
			elems = append(elems, fmt.Sprintf("%s . tcp . %d", a, port), fmt.Sprintf("%s . udp . %d", a, port))
		}
	}

	if len(elems) == 0 {
		return nil
	}

	return nft(fmt.Sprintf("add element %s %s { %s }", table, vmSet(tap), strings.Join(elems, ", ")))
}

func joinPorts(ports []uint16) string {
	s := make([]string, len(ports))
	for i, p := range ports {
		s[i] = fmt.Sprint(p)
	}

	return strings.Join(s, ", ")
}

// nft runs an nftables script as one transaction.
func nft(script string) error {
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)

	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft: %w: %s", err, bytes.TrimSpace(out))
	}

	return nil
}
