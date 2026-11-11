package network

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/miekg/dns"
)

func TestPolicy(t *testing.T) {
	p, err := ParsePolicy([]string{
		"github.com", "*.githubusercontent.com", "github.com:22", "db.internal:5432", " ", "203.0.113.0/24",
		"10.0.0.7:8080",
	})
	if err != nil {
		t.Fatal(err)
	}

	names := []struct {
		name string
		want []uint16
	}{
		{"github.com", []uint16{22, 80, 443}},
		{"GitHub.com.", []uint16{22, 80, 443}},
		{"api.github.com", nil},
		{"raw.githubusercontent.com", []uint16{80, 443}},
		{"githubusercontent.com", nil},
		{"db.internal", []uint16{5432}},
		{"example.com", nil},
	}

	for _, tt := range names {
		if got := p.NamePorts(tt.name); !slices.Equal(got, tt.want) {
			t.Errorf("NamePorts(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}

	want := []PrefixRule{
		{netip.MustParsePrefix("203.0.113.0/24"), []uint16{80, 443}},
		{netip.MustParsePrefix("10.0.0.7/32"), []uint16{8080}},
	}
	if got := p.Prefixes(); !slices.EqualFunc(got, want, func(a, b PrefixRule) bool {
		return a.Prefix == b.Prefix && slices.Equal(a.Ports, b.Ports)
	}) {
		t.Errorf("Prefixes() = %v, want %v", got, want)
	}

	if p.All() || p.Empty() {
		t.Errorf("All() = %v, Empty() = %v; want false, false", p.All(), p.Empty())
	}

	all, _ := ParsePolicy([]string{"*"})
	if !all.All() || all.Empty() {
		t.Errorf("* policy: All() = %v, Empty() = %v; want true, false", all.All(), all.Empty())
	}

	if none, _ := ParsePolicy(nil); !none.Empty() {
		t.Error("empty policy isn't Empty()")
	}

	for _, bad := range []string{"github.com:0", "github.com:http", "*.10.0.0.1", "bad host", "-x.com", "a..b",
		"::1", "fd00::/8", "999.1.1.1"} {
		if _, err := ParsePolicy([]string{bad}); err == nil {
			t.Errorf("ParsePolicy(%q) succeeded, want an error", bad)
		}
	}
}

func TestVMRules(t *testing.T) {
	p, _ := ParsePolicy([]string{"github.com", "203.0.113.0/24:5432", "*"})
	script := vmRules("sbx0123456789ab", netip.MustParseAddr("10.234.0.1"), p)

	for _, want := range []string{
		"add chain inet sbx vm-sbx0123456789ab\n",
		"add set inet sbx vm-sbx0123456789ab-dns { type ipv4_addr . inet_proto . inet_service; }",
		"ip daddr . meta l4proto . th dport @vm-sbx0123456789ab-dns accept",
		"ip daddr 203.0.113.0/24 meta l4proto { tcp, udp } th dport { 5432 } accept",
		"ip daddr != @private4 accept",
		"add element inet sbx vms { \"sbx0123456789ab\" : jump vm-sbx0123456789ab }",
		"add element inet sbx resolvers { \"sbx0123456789ab\" . 10.234.0.1 }",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("vmRules() is missing %q:\n%s", want, script)
		}
	}

	// The chain ends with a drop, after every accept.
	var rules []string

	for line := range strings.SplitSeq(script, "\n") {
		if strings.HasPrefix(line, "add rule") {
			rules = append(rules, line)
		}
	}

	if last := rules[len(rules)-1]; !strings.HasSuffix(last, "counter drop") {
		t.Errorf("last rule = %q, want a drop", last)
	}
}

func TestReplaceRules(t *testing.T) {
	p, _ := ParsePolicy([]string{"github.com", "203.0.113.0/24:5432"})

	script := replaceRules("sbx0123456789ab", p, false)

	lines := strings.Split(strings.TrimSpace(script), "\n")
	want := []string{
		"flush chain inet sbx vm-sbx0123456789ab",
		"add rule inet sbx vm-sbx0123456789ab ip daddr . meta l4proto . th dport @vm-sbx0123456789ab-dns accept",
		"add rule inet sbx vm-sbx0123456789ab ip daddr 203.0.113.0/24 meta l4proto { tcp, udp } th dport { 5432 } " +
			"accept",
		"add rule inet sbx vm-sbx0123456789ab counter drop",
	}

	if !slices.Equal(lines, want) {
		t.Errorf("replaceRules() =\n%s\nwant\n%s", script, strings.Join(want, "\n"))
	}

	// Adding to a policy keeps the addresses the resolver handed out; revoking empties the set.
	if strings.Contains(script, "flush set") {
		t.Errorf("replaceRules() without revoke empties the set:\n%s", script)
	}

	if revoked := replaceRules("sbx0123456789ab", p, true); !strings.Contains(revoked,
		"flush set inet sbx vm-sbx0123456789ab-dns\n") {
		t.Errorf("replaceRules() with revoke doesn't empty the set:\n%s", revoked)
	}
}

func TestAllocate(t *testing.T) {
	m := &Manager{cfg: Config{Subnet: netip.MustParsePrefix("10.234.0.0/29")}, vms: map[string]*attachment{}}

	host, guest, err := m.allocate()
	if err != nil || host.String() != "10.234.0.1" || guest.String() != "10.234.0.2" {
		t.Fatalf("first allocate() = %v, %v, %v", host, guest, err)
	}

	m.vms["a"] = &attachment{hostIP: host}

	host, guest, err = m.allocate()
	if err != nil || host.String() != "10.234.0.5" || guest.String() != "10.234.0.6" {
		t.Fatalf("second allocate() = %v, %v, %v", host, guest, err)
	}

	m.vms["b"] = &attachment{hostIP: host}

	if _, _, err := m.allocate(); err == nil {
		t.Error("allocate() in a full subnet succeeded")
	}
}

func TestNames(t *testing.T) {
	if got := TapName("vm-0123456789ab"); got != "sbx0123456789ab" || len(got) > 15 {
		t.Errorf("TapName() = %q", got)
	}

	if got := MAC("10.234.0.2"); got != "06:00:0a:ea:00:02" {
		t.Errorf("MAC() = %q", got)
	}
}

// fakeUpstream serves A records for a few names on a local UDP port.
func fakeUpstream(t *testing.T, records map[string][]string) string {
	t.Helper()

	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	srv := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		m := new(dns.Msg).SetReply(q)

		name := q.Question[0].Name
		for _, ip := range records[strings.TrimSuffix(name, ".")] {
			m.Answer = append(m.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.ParseIP(ip),
			})
		}

		w.WriteMsg(m)
	})}

	go srv.ActivateAndServe()
	t.Cleanup(func() { srv.Shutdown() })

	return pc.LocalAddr().String()
}

func TestResolver(t *testing.T) {
	upstream := fakeUpstream(t, map[string][]string{
		"github.com":      {"140.82.121.4"},
		"evil.github.com": {"127.0.0.1", "140.82.121.5"},
		"internal.github.com": {
			"10.1.2.3", "192.168.1.10", "100.100.1.1", "172.16.0.1", "10.234.0.6", "140.82.121.6",
		},
		"example.com": {"93.184.215.14"},
	})

	type allowed struct {
		addrs []netip.Addr
		ports []uint16
	}

	var got []allowed

	policy, _ := ParsePolicy([]string{"github.com", "*.github.com:22"})
	guest := netip.MustParseAddr("10.234.0.2")
	r := &resolver{
		policy:    policy,
		guestIP:   guest,
		sandboxes: DefaultSubnet,
		upstream:  []string{upstream},
		allow: func(addrs []netip.Addr, ports []uint16) error {
			got = append(got, allowed{addrs, ports})
			return nil
		},
	}

	from := &net.UDPAddr{IP: guest.AsSlice(), Port: 40000}
	query := func(name string, qtype uint16) *dns.Msg {
		q := new(dns.Msg).SetQuestion(dns.Fqdn(name), qtype)
		resp := r.answer(from, q)

		if resp.Id != q.Id || !resp.Response {
			t.Errorf("answer for %s isn't a reply to the query", name)
		}

		return resp
	}

	if resp := query("github.com", dns.TypeA); resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Errorf("allowed name: %v", resp)
	}

	if len(got) != 1 || got[0].addrs[0].String() != "140.82.121.4" || !slices.Equal(got[0].ports, []uint16{80, 443}) {
		t.Errorf("firewall opened for %v, want 140.82.121.4 on 80 and 443", got)
	}

	// Loopback answers are dropped and never opened.
	got = nil
	if resp := query("evil.github.com", dns.TypeA); len(resp.Answer) != 1 {
		t.Errorf("answer with a loopback address = %v, want it removed", resp.Answer)
	}

	if len(got) != 1 || len(got[0].addrs) != 1 || got[0].addrs[0].String() != "140.82.121.5" ||
		!slices.Equal(got[0].ports, []uint16{22}) {
		t.Errorf("firewall opened for %v, want only 140.82.121.5 on 22", got)
	}

	if resp := query("example.com", dns.TypeA); resp.Rcode != dns.RcodeRefused {
		t.Errorf("name outside the allowlist: rcode %d, want REFUSED", resp.Rcode)
	}

	if resp := query("github.com", dns.TypeAAAA); resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 0 {
		t.Errorf("AAAA for an allowed name = %v, want an empty answer", resp)
	}

	// Names can't open private addresses or other sandboxes, whoever controls their DNS.
	got = nil
	if resp := query("internal.github.com", dns.TypeA); len(resp.Answer) != 1 {
		t.Errorf("answer with private addresses = %v, want only the public one", resp.Answer)
	}

	if len(got) != 1 || len(got[0].addrs) != 1 || got[0].addrs[0].String() != "140.82.121.6" {
		t.Errorf("firewall opened for %v, want only 140.82.121.6", got)
	}

	// An address entry makes its private addresses resolvable, but the entry's own rule opens them.
	r.policy, _ = ParsePolicy([]string{"*.github.com:22", "192.168.1.0/24:22"})
	got = nil

	resp := query("internal.github.com", dns.TypeA)
	if len(resp.Answer) != 2 {
		t.Errorf("answer = %v, want the public and the 192.168.1.10 addresses", resp.Answer)
	}

	if len(got) != 1 || len(got[0].addrs) != 1 || got[0].addrs[0].String() != "140.82.121.6" {
		t.Errorf("firewall opened for %v, want only 140.82.121.6", got)
	}

	// Another sandbox mustn't be able to open this one's firewall.
	other := &net.UDPAddr{IP: net.ParseIP("10.234.0.6"), Port: 40000}
	if resp := r.answer(other, new(dns.Msg).SetQuestion("github.com.", dns.TypeA)); resp.Rcode != dns.RcodeRefused {
		t.Errorf("query from another address: rcode %d, want REFUSED", resp.Rcode)
	}

	// A policy change that the firewall couldn't apply leaves the resolver answering under the old one.
	wider, _ := ParsePolicy([]string{"example.com"})
	if err := r.setPolicy(wider, func() error { return errors.New("nft failed") }); err == nil {
		t.Error("setPolicy() succeeded although applying it failed")
	}

	if resp := query("example.com", dns.TypeA); resp.Rcode != dns.RcodeRefused {
		t.Errorf("name of a policy that failed to apply: rcode %d, want REFUSED", resp.Rcode)
	}

	if err := r.setPolicy(wider, func() error { return nil }); err != nil {
		t.Fatal(err)
	}

	if resp := query("example.com", dns.TypeA); resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 {
		t.Errorf("name added to the policy: %v", resp)
	}
}

func TestBaseRulesetIsolatesSandboxes(t *testing.T) {
	script := baseRuleset(DefaultSubnet)

	drop := `iifname "sbx*" ip daddr 10.234.0.0/16 counter drop`
	vmap := `iifname "sbx*" iifname vmap @vms`

	// Traffic to other sandboxes is dropped before any sandbox's own rules, which could otherwise accept it.
	if i, j := strings.Index(script, drop), strings.Index(script, vmap); i < 0 || j < 0 || i > j {
		t.Errorf("ruleset doesn't drop the sandbox subnet before the per-sandbox rules:\n%s", script)
	}
}
