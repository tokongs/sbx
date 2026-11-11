// Package network gives sandboxes restricted IPv4 networking: a tap device per sandbox, NAT through the host, an
// nftables firewall that drops everything a sandbox's allowlist doesn't permit, and a DNS resolver per sandbox that
// only answers for allowed names and opens the firewall for the addresses it returns.
//
// See the "Host requirements" section of the README for what this needs from the host.
package network

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/miekg/dns"
	"github.com/tokongs/sbx/internal/api"
)

// DefaultSubnet is the range sandbox addresses come from. Each sandbox gets a /30 of it.
var DefaultSubnet = netip.MustParsePrefix("10.234.0.0/16")

// Config configures sandbox networking.
type Config struct {
	// Subnet is the IPv4 range sandbox addresses come from. It must not overlap networks the host uses.
	Subnet netip.Prefix
	// Upstream are the DNS servers ("host:port") sandbox resolvers forward allowed queries to. Empty means the
	// servers in /etc/resolv.conf.
	Upstream []string
	// TapUID and TapGID own the tap devices, so the unprivileged Firecracker process can open them.
	TapUID, TapGID int
}

// Manager sets up the host and attaches sandboxes to the network.
type Manager struct {
	cfg Config

	mu  sync.Mutex
	vms map[string]*attachment
}

type attachment struct {
	iface   api.NetworkInterface
	hostIP  netip.Addr
	dns     *resolver
	logFile io.Closer
}

// New checks that the host can network sandboxes and installs sbx's firewall table, replacing any left by an
// earlier sbxd. Sandboxes that were running must be attached again.
func New(cfg Config) (*Manager, error) {
	if !cfg.Subnet.IsValid() {
		cfg.Subnet = DefaultSubnet
	}

	if !cfg.Subnet.Addr().Is4() || cfg.Subnet.Bits() > 29 {
		return nil, fmt.Errorf("sandbox subnet %s must be an IPv4 range of /29 or larger", cfg.Subnet)
	}

	cfg.Subnet = cfg.Subnet.Masked()

	if len(cfg.Upstream) == 0 {
		conf, err := dns.ClientConfigFromFile("/etc/resolv.conf")
		if err != nil {
			return nil, fmt.Errorf("read host DNS servers: %w", err)
		}

		for _, s := range conf.Servers {
			cfg.Upstream = append(cfg.Upstream, net.JoinHostPort(s, conf.Port))
		}
	}

	if err := checkHost(); err != nil {
		return nil, err
	}

	if err := enableForwarding(); err != nil {
		return nil, err
	}

	if err := installBase(cfg.Subnet); err != nil {
		return nil, fmt.Errorf("install firewall rules: %w", err)
	}

	if err := allowDockerForwarding(); err != nil {
		log.Printf("network: %v", err)
	}

	return &Manager{cfg: cfg, vms: map[string]*attachment{}}, nil
}

// checkHost reports what the host is missing to network sandboxes.
func checkHost() error {
	var missing []string

	for _, bin := range []string{"ip", "nft"} {
		if _, err := exec.LookPath(bin); err != nil {
			missing = append(missing, fmt.Sprintf("the %s command", bin))
		}
	}

	if _, err := os.Stat("/dev/net/tun"); err != nil {
		missing = append(missing, "/dev/net/tun (load the tun module)")
	}

	if os.Geteuid() != 0 {
		missing = append(missing, "root privileges")
	}

	if len(missing) > 0 {
		return fmt.Errorf("sandbox networking needs %s", strings.Join(missing, ", "))
	}

	return nil
}

// enableForwarding turns on IPv4 forwarding, which NAT for sandboxes needs.
func enableForwarding() error {
	const path = "/proc/sys/net/ipv4/ip_forward"

	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	if strings.TrimSpace(string(data)) == "1" {
		return nil
	}

	log.Printf("network: enabling IPv4 forwarding (net.ipv4.ip_forward=1)")

	return os.WriteFile(path, []byte("1\n"), 0o644)
}

// allowDockerForwarding lets sandbox traffic past Docker's firewall. Docker drops forwarded traffic it doesn't
// manage, and a drop in any firewall table is final, so sbx's own rules can't override it. Docker reserves the
// DOCKER-USER chain for rules like these.
func allowDockerForwarding() error {
	if _, err := exec.LookPath("iptables"); err != nil {
		return nil
	}

	if exec.Command("iptables", "-n", "-L", "DOCKER-USER").Run() != nil {
		return nil
	}

	for _, dir := range []string{"-i", "-o"} {
		rule := []string{"DOCKER-USER", dir, tapPrefix + "+", "-j", "ACCEPT"}

		if exec.Command("iptables", append([]string{"-C"}, rule...)...).Run() == nil {
			continue
		}

		if out, err := exec.Command("iptables", append([]string{"-I"}, rule...)...).CombinedOutput(); err != nil {
			return fmt.Errorf("allow sandbox traffic in Docker's DOCKER-USER chain: %w: %s", err, out)
		}
	}

	return nil
}

// Attach connects a sandbox to the network with the given policy, logging DNS decisions to logFile. The manager owns
// logFile from then on and closes it when the sandbox is detached or attaching fails. iface is nil for a new
// sandbox, which gets fresh addresses, and the existing interface for one that was running before sbxd restarted.
func (m *Manager) Attach(
	id string, iface *api.NetworkInterface, policy Policy, logFile io.WriteCloser,
) (api.NetworkInterface, error) {
	// Docker may have started, and reset its chain, since sbxd did.
	if err := allowDockerForwarding(); err != nil {
		log.Printf("network: %v", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.vms[id]; ok {
		return api.NetworkInterface{}, fmt.Errorf("sandbox %s is already attached", id)
	}

	var (
		hostIP, guestIP netip.Addr
		err             error
	)

	if iface != nil {
		hostIP, err = netip.ParseAddr(iface.HostIP)
		if err == nil {
			guestIP, err = netip.ParseAddr(iface.GuestIP)
		}
	} else {
		hostIP, guestIP, err = m.allocate()
	}

	if err != nil {
		return api.NetworkInterface{}, err
	}

	a := &attachment{
		iface:   api.NetworkInterface{Tap: TapName(id), HostIP: hostIP.String(), GuestIP: guestIP.String()},
		hostIP:  hostIP,
		logFile: logFile,
	}

	if err := m.setUp(a, policy, logFile); err != nil {
		m.tearDown(a)
		return api.NetworkInterface{}, err
	}

	m.vms[id] = a

	return a.iface, nil
}

func (m *Manager) setUp(a *attachment, policy Policy, logFile io.Writer) error {
	tap := a.iface.Tap

	if err := createTap(tap, a.hostIP, m.cfg.TapUID, m.cfg.TapGID); err != nil {
		return err
	}

	if err := trustInFirewalld(tap); err != nil {
		return err
	}

	if err := nft(vmRules(tap, a.hostIP, policy)); err != nil {
		return fmt.Errorf("add firewall rules: %w", err)
	}

	a.dns = &resolver{
		policy:    policy,
		guestIP:   netip.MustParseAddr(a.iface.GuestIP),
		sandboxes: m.cfg.Subnet,
		upstream:  m.cfg.Upstream,
		allow:     func(addrs []netip.Addr, ports []uint16) error { return allowAddrs(tap, addrs, ports) },
		log:       logFile,
	}

	return a.dns.serve(a.hostIP)
}

// SetPolicy changes an attached sandbox's policy without interrupting it: its resolver answers with the new one, and
// its firewall chain is rebuilt for it. Addresses its resolver already handed out stay reachable, unless revoke is
// set because the new policy allows less: then the sandbox has to look names up again before opening new
// connections. Connections that are already open are never cut.
func (m *Manager) SetPolicy(id string, policy Policy, revoke bool) error {
	m.mu.Lock()
	a := m.vms[id]
	m.mu.Unlock()

	if a == nil {
		return fmt.Errorf("sandbox %s is not attached to the network", id)
	}

	return a.dns.setPolicy(policy, func() error {
		if err := nft(replaceRules(a.iface.Tap, policy, revoke)); err != nil {
			return fmt.Errorf("update firewall rules: %w", err)
		}

		return nil
	})
}

// Detach disconnects a sandbox and removes its tap device and firewall rules.
func (m *Manager) Detach(id string) {
	m.mu.Lock()
	a := m.vms[id]
	delete(m.vms, id)
	m.mu.Unlock()

	if a != nil {
		m.tearDown(a)
	}
}

func (m *Manager) tearDown(a *attachment) {
	if a.dns != nil {
		a.dns.close()
	}

	if err := removeVMRules(a.iface.Tap, a.hostIP); err != nil {
		log.Printf("network: remove firewall rules for %s: %v", a.iface.Tap, err)
	}

	untrustInFirewalld(a.iface.Tap)

	if err := deleteLink(a.iface.Tap); err != nil {
		log.Printf("network: %v", err)
	}

	if a.logFile != nil {
		a.logFile.Close()
	}
}

// Prune deletes tap devices sbx created for sandboxes that are no longer attached, such as ones that stopped while
// sbxd wasn't running.
func (m *Manager) Prune() {
	links, err := tapLinks()
	if err != nil {
		log.Printf("network: list tap devices: %v", err)
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, name := range links {
		attached := false

		for _, a := range m.vms {
			attached = attached || a.iface.Tap == name
		}

		if !attached {
			if err := deleteLink(name); err != nil {
				log.Printf("network: %v", err)
			}
		}
	}
}

// allocate picks the first free /30 in the subnet: its first address is the host's side, its second the guest's.
// Callers hold m.mu.
func (m *Manager) allocate() (host, guest netip.Addr, err error) {
	used := map[netip.Addr]bool{}
	for _, a := range m.vms {
		used[a.hostIP] = true
	}

	base := m.cfg.Subnet.Addr()

	for {
		network := base
		host, guest = network.Next(), network.Next().Next()

		if !m.cfg.Subnet.Contains(guest.Next()) {
			return netip.Addr{}, netip.Addr{}, errors.New("no free sandbox addresses left in the subnet")
		}

		if !used[host] {
			return host, guest, nil
		}

		base = guest.Next().Next()
	}
}

// TapName is the tap device for a sandbox. Interface names have at most 15 characters.
func TapName(id string) string {
	name := tapPrefix + strings.TrimPrefix(id, "vm-")

	return name[:min(len(name), 15)]
}

// MAC is the guest's MAC address: locally administered, with its IPv4 address in the last four bytes.
func MAC(guestIP string) string {
	a, err := netip.ParseAddr(guestIP)
	if err != nil || !a.Is4() {
		return ""
	}

	b := a.As4()

	return fmt.Sprintf("06:00:%02x:%02x:%02x:%02x", b[0], b[1], b[2], b[3])
}

// createTap creates a tap device owned by uid and gid with the host's address on it. It leaves a device that already
// exists alone, which is the case for sandboxes that kept running while sbxd restarted.
func createTap(name string, hostIP netip.Addr, uid, gid int) error {
	if exec.Command("ip", "link", "show", "dev", name).Run() == nil {
		return nil
	}

	cmds := [][]string{
		{"tuntap", "add", "dev", name, "mode", "tap", "user", strconv.Itoa(uid), "group", strconv.Itoa(gid)},
		{"addr", "add", netip.PrefixFrom(hostIP, 30).String(), "dev", name},
		{"link", "set", "dev", name, "up"},
	}

	for _, args := range cmds {
		if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("ip %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}

	return nil
}

func deleteLink(name string) error {
	if exec.Command("ip", "link", "show", "dev", name).Run() != nil {
		return nil
	}

	if out, err := exec.Command("ip", "link", "delete", "dev", name).CombinedOutput(); err != nil {
		return fmt.Errorf("delete %s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}

	return nil
}

// tapLinks lists the network devices sbx created.
func tapLinks() ([]string, error) {
	out, err := exec.Command("ip", "-json", "link", "show").Output()
	if err != nil {
		return nil, err
	}

	var links []struct {
		Name string `json:"ifname"`
	}

	if err := json.Unmarshal(out, &links); err != nil {
		return nil, err
	}

	var names []string

	for _, l := range links {
		if strings.HasPrefix(l.Name, tapPrefix) && len(l.Name) == 15 {
			names = append(names, l.Name)
		}
	}

	slices.Sort(names)

	return names, nil
}
