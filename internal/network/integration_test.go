//go:build integration

package network

// This test changes the host's firewall and network devices, so it only runs when built with the integration tag,
// as root, in a throwaway network namespace such as a container. task test:network runs it in Docker.

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/tokongs/sbx/internal/api"
)

const guestNS = "sbxguest"

func run(t *testing.T, args ...string) string {
	t.Helper()

	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(args, " "), err, out)
	}

	return string(out)
}

// guestCurl fetches url from inside the guest namespace and reports whether it got an HTTP response.
func guestCurl(url string, extra ...string) (string, bool) {
	args := append([]string{"netns", "exec", guestNS, "curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}",
		"--max-time", "8"}, extra...)
	out, err := exec.Command("ip", append(args, url)...).CombinedOutput()

	return strings.TrimSpace(string(out)), err == nil
}

func TestIntegration(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root in a throwaway network namespace")
	}

	var upstream []string
	if s := os.Getenv("SBX_TEST_DNS"); s != "" {
		upstream = []string{s}
	}

	m, err := New(Config{Upstream: upstream})
	if err != nil {
		t.Fatal(err)
	}

	id := "vm-0123456789ab"
	iface := &api.NetworkInterface{Tap: TapName(id), HostIP: "10.234.0.1", GuestIP: "10.234.0.2"}

	// A network namespace behind a veth pair stands in for the VM. The host side has the tap's name, so Attach
	// treats it like the tap of a sandbox that kept running across an sbxd restart and leaves it alone.
	run(t, "ip", "netns", "add", guestNS)
	t.Cleanup(func() { exec.Command("ip", "netns", "delete", guestNS).Run() })

	// ip netns exec uses this as the namespace's resolv.conf.
	if err := os.MkdirAll("/etc/netns/"+guestNS, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile("/etc/netns/"+guestNS+"/resolv.conf", []byte("nameserver 10.234.0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A service on the host that sandboxes must not reach.
	hostLn, err := net.Listen("tcp", "0.0.0.0:8080")
	if err != nil {
		t.Fatal(err)
	}
	defer hostLn.Close()

	go http.Serve(hostLn, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	attach := func(allow ...string) {
		t.Helper()

		run(t, "ip", "link", "add", iface.Tap, "type", "veth", "peer", "name", "eth0", "netns", guestNS)
		run(t, "ip", "addr", "add", "10.234.0.1/30", "dev", iface.Tap)
		run(t, "ip", "link", "set", iface.Tap, "up")

		for _, args := range [][]string{
			{"ip", "link", "set", "lo", "up"},
			{"ip", "addr", "add", "10.234.0.2/30", "dev", "eth0"},
			{"ip", "link", "set", "eth0", "up"},
			{"ip", "route", "add", "default", "via", "10.234.0.1"},
		} {
			run(t, append([]string{"ip", "netns", "exec", guestNS}, args...)...)
		}

		policy, err := ParsePolicy(allow)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := m.Attach(id, iface, policy, nopCloser{os.Stderr}); err != nil {
			t.Fatal(err)
		}
	}

	exampleOrg := run(t, "getent", "ahostsv4", "example.org")
	exampleOrgIP := strings.Fields(exampleOrg)[0]

	t.Run("allowlist", func(t *testing.T) {
		attach("example.com")
		defer m.Detach(id)

		if code, ok := guestCurl("https://example.com"); !ok {
			t.Errorf("allowed name: %s", code)
		}

		if out, ok := guestCurl("https://example.org"); ok || !strings.Contains(out, "resolve") {
			t.Errorf("name outside the allowlist resolved: %s", out)
		}

		// Connecting to an address the resolver never handed out fails even with the right name.
		if out, ok := guestCurl("https://example.org", "--resolve", "example.org:443:"+exampleOrgIP); ok {
			t.Errorf("address outside the allowlist was reachable: %s", out)
		}

		if out, ok := guestCurl("http://10.234.0.1:8080"); ok {
			t.Errorf("host service was reachable: %s", out)
		}

		if out, ok := guestCurl("http://example.com:8080", "--max-time", "4"); ok {
			t.Errorf("allowed name on a port outside the allowlist was reachable: %s", out)
		}
	})

	t.Run("change policy", func(t *testing.T) {
		attach("example.com")
		defer m.Detach(id)

		if code, ok := guestCurl("https://example.com"); !ok {
			t.Fatalf("allowed name: %s", code)
		}

		exampleComIP := strings.Fields(run(t, "getent", "ahostsv4", "example.com"))[0]

		// Adding a name makes it resolvable and reachable at once, and keeps what was allowed before.
		wider, _ := ParsePolicy([]string{"example.com", "example.org"})
		if err := m.SetPolicy(id, wider, false); err != nil {
			t.Fatal(err)
		}

		if out, ok := guestCurl("https://example.org"); !ok {
			t.Errorf("added name: %s", out)
		}

		if out, ok := guestCurl("https://example.com", "--resolve", "example.com:443:"+exampleComIP); !ok {
			t.Errorf("address handed out before the change: %s", out)
		}

		// Removing a name stops it resolving, and closes the addresses it opened.
		narrower, _ := ParsePolicy([]string{"example.org"})
		if err := m.SetPolicy(id, narrower, true); err != nil {
			t.Fatal(err)
		}

		if out, ok := guestCurl("https://example.com"); ok || !strings.Contains(out, "resolve") {
			t.Errorf("removed name resolved: %s", out)
		}

		if out, ok := guestCurl("https://example.com", "--resolve", "example.com:443:"+exampleComIP,
			"--max-time", "4"); ok {
			t.Errorf("address of a removed name was reachable: %s", out)
		}

		if out, ok := guestCurl("https://example.org"); !ok {
			t.Errorf("name kept in the policy: %s", out)
		}
	})

	t.Run("everything", func(t *testing.T) {
		attach("*")
		defer m.Detach(id)

		if code, ok := guestCurl("https://example.org"); !ok {
			t.Errorf("public site with *: %s", code)
		}

		if out, ok := guestCurl("http://10.234.0.1:8080"); ok {
			t.Errorf("host service was reachable with *: %s", out)
		}
	})

	// Detaching removes the sandbox's chain and device. The veth's guest end goes with it.
	out, _ := exec.Command("nft", "list", "chain", "inet", "sbx", vmChain(iface.Tap)).CombinedOutput()
	if !strings.Contains(string(out), "No such file") {
		t.Errorf("chain still exists after Detach:\n%s", out)
	}

	if exec.Command("ip", "link", "show", iface.Tap).Run() == nil {
		t.Error("tap device still exists after Detach")
	}
}

type nopCloser struct{ *os.File }

func (nopCloser) Close() error { return nil }
