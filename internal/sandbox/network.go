package sandbox

import (
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/firecracker-microvm/firecracker-go-sdk"
	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/network"
)

// networkLog is the file in a sandbox's directory that records the names its resolver answered and refused.
const networkLog = "network.log"

// resolveNetwork picks a sandbox's network access: the launch's if it sets one, else the rootfs image's default.
func resolveNetwork(requested *api.Network, rootfs api.Image) (api.Network, network.Policy, error) {
	n := api.Network{Allow: rootfs.NetworkAllow}
	if requested != nil {
		n = *requested
	}

	// Keep "allows nothing" as an empty list rather than null in records and responses.
	if n.Allow == nil {
		n.Allow = []string{}
	}

	policy, err := network.ParsePolicy(n.Allow)
	if err != nil {
		return api.Network{}, network.Policy{}, api.Invalidf("%v", err)
	}

	return n, policy, nil
}

// attachNetwork connects a sandbox to the network. existing is the interface of a sandbox that kept running while
// sbxd restarted, and nil for a new one.
func (s *Manager) attachNetwork(id string, existing *api.NetworkInterface, policy network.Policy) (
	api.NetworkInterface, error,
) {
	if s.network == nil {
		return api.NetworkInterface{}, api.Invalidf("sandbox networking is unavailable on this host: %v", s.networkErr)
	}

	logFile, err := os.OpenFile(filepath.Join(s.sandboxDir(id), networkLog), os.O_CREATE|os.O_WRONLY|os.O_APPEND,
		0o640)
	if err != nil {
		return api.NetworkInterface{}, err
	}

	iface, err := s.network.Attach(id, existing, policy, logFile)
	if err != nil {
		return api.NetworkInterface{}, fmt.Errorf("attach network: %w", err)
	}

	return iface, nil
}

// reattachNetwork restores the network of a sandbox that kept running while sbxd restarted. Its tap device survived,
// but the firewall rules were reset, so it has to look names up again before it can reach new addresses.
func (s *Manager) reattachNetwork(sb *api.Sandbox) error {
	_, policy, err := resolveNetwork(&sb.Network, api.Image{})
	if err != nil {
		return err
	}

	_, err = s.attachNetwork(sb.ID, sb.Interface, policy)

	return err
}

func (s *Manager) detachNetwork(sb *api.Sandbox) {
	if s.network != nil && sb.Interface != nil {
		s.network.Detach(sb.ID)
	}
}

// firecrackerInterfaces describes a sandbox's network device to Firecracker. The SDK turns the IP configuration into
// the kernel's ip= argument, so the guest comes up configured, with the host's side as gateway and DNS server.
func firecrackerInterfaces(iface *api.NetworkInterface) firecracker.NetworkInterfaces {
	if iface == nil {
		return nil
	}

	return firecracker.NetworkInterfaces{{
		StaticConfiguration: &firecracker.StaticNetworkConfiguration{
			HostDevName: iface.Tap,
			MacAddress:  network.MAC(iface.GuestIP),
			IPConfiguration: &firecracker.IPConfiguration{
				IPAddr:      net.IPNet{IP: net.ParseIP(iface.GuestIP).To4(), Mask: net.CIDRMask(30, 32)},
				Gateway:     net.ParseIP(iface.HostIP).To4(),
				Nameservers: []string{iface.HostIP},
				IfName:      "eth0",
			},
		},
	}}
}
