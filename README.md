# sbx

sbx is a utility for running sandbox agents and coding environments in
firecracker VMs.

## Getting Started

1. Check the [host requirements](#host-requirements).
1. Install the official Firecracker release with `wails3 task install:firecracker`. Distro packages such as Arch's
   are dynamically linked and can't run inside the jailer's chroot.
1. Install and start the daemon (see [Architecture](#architecture)).
1. Build a kernel and an environment with `wails3 task images:import` (see [Guest images](#guest-images)).
1. Run the desktop app with `wails3 dev` while developing, or build it with `wails3 build`. Everything it does is also
   available from the command line through `sbxctl`.

## Host requirements

sbx runs on x86_64 Linux. sbxd runs as root and checks the networking requirements when it starts: if they aren't
met it logs why and keeps running, and only sandboxes with network access fail to launch.

**Always needed**

- KVM: `/dev/kvm`, with virtualization enabled in the firmware.
- The official, statically linked `firecracker` and `jailer` in `/usr/local/bin` (`wails3 task install:firecracker`).
- cgroup v2, which current systemd distributions use by default.
- Docker with BuildKit, for building kernels and environments.

**For sandbox networking**

| Requirement | Why | Check |
| --- | --- | --- |
| `/dev/net/tun` (the `tun` module) | Each sandbox gets a tap device | `ls /dev/net/tun` |
| nftables: the `nft` command, kernel with `nf_tables`, `nf_nat` and `nf_conntrack` | sbxd's firewall and NAT | `sudo nft list tables` |
| iproute2: the `ip` command | Creating tap devices | `ip -V` |
| IPv4 forwarding | Routing sandbox traffic out | `sysctl net.ipv4.ip_forward` |
| A free IPv4 range, `10.234.0.0/16` by default | Sandbox addresses, a /30 each | `ip route` shows nothing in it |
| A working resolver in `/etc/resolv.conf` | Sandboxes' DNS is forwarded to it | `resolvectl status` or `cat /etc/resolv.conf` |

What sbxd changes on the host, and how to adjust it:

- **IP forwarding.** sbxd turns on `net.ipv4.ip_forward` if it is off. Docker and most VPNs already do. To keep it on
  across reboots regardless, add `net.ipv4.ip_forward = 1` to a file in `/etc/sysctl.d/`.
- **nftables.** sbxd owns the table `inet sbx`, which it recreates when it starts. Its chains run at priority
  `filter - 10`, before the default filter chains, so other rules can't let sandbox traffic past it. It doesn't touch
  other tables.
- **Docker.** Docker's `FORWARD` chain drops forwarded traffic it doesn't manage, and a drop in any table is final.
  When Docker is installed, sbxd adds two rules to the `DOCKER-USER` chain, which Docker leaves for rules like these:
  `iptables -I DOCKER-USER -i sbx+ -j ACCEPT` and the same with `-o`. sbx's own table still filters that traffic.
  sbxd adds them again before every launch, in case Docker was restarted.
- **Other firewalls.** firewalld, ufw and similar may drop forwarded traffic, or DNS queries to the host, too. Allow
  forwarding from and to interfaces whose names start with `sbx`, and incoming UDP and TCP port 53 on them; see your
  firewall's documentation for how. sbx's own table still decides what sandboxes may reach.
- **Address range and DNS.** If `10.234.0.0/16` is in use on your network, start sbxd with `-subnet` set to another
  range of at least /29. Sandbox resolvers forward to the servers in `/etc/resolv.conf`; set others with
  `-dns 1.1.1.1:53,9.9.9.9:53`, for example when that file points at a server sbxd can't reach. Add the flags to
  `ExecStart` in `/etc/systemd/system/sbxd.service`.
- **Tap devices.** Sandboxes' devices are named `sbx` followed by 12 characters of their ID. sbxd deletes ones left
  behind by sandboxes that stopped while it wasn't running.

`wails3 task test:network` checks the networking code against real nftables rules and DNS, as root in a throwaway
Docker container, without changing the host.

## Architecture

sbx is split into a privileged daemon and unprivileged clients:

- `sbxd` (`cmd/sbxd`) runs as root under systemd. It owns the image registry in `/var/lib/sbx` and launches
  Firecracker VMs through the jailer. It serves a JSON API on `/run/sbx/sbx.sock`, which only root and members of
  the `sbx` group can use. Sandboxes keep running when sbxd restarts and are re-attached on start.
- The desktop app (this Wails project) and `sbxctl` (`cmd/sbxctl`) run as your user and only talk to the socket.

Set up the daemon once:

```
task install:daemon
sudo usermod -aG sbx $USER        # then log out and in again
sudo systemctl enable --now sbxd
```

`install:daemon` also installs zsh and bash completion for `sbxctl`, which suggests commands, image names and
running sandboxes. Open a new shell to pick it up (oh-my-zsh users may need `rm ~/.zcompdump*` first). To load it by
hand instead, add `source <(sbxctl completion zsh)` to your `.zshrc` after `compinit`.

For development, run the daemon from the tree instead (`go run ./cmd/sbxd` as root) and point clients at another
socket with `SBX_SOCKET` if needed.

## Guest images

Sandboxes boot from a kernel and a root filesystem. The kernel is built in Docker; environments are ordinary
Dockerfiles that sbx turns into root filesystems:

```
wails3 task images:import   # build the kernel and the default rootfs, import them as sbx-kernel and sbx-rootfs
wails3 task example:go      # build examples/go into a rootfs named go-dev
```

- `images/kernel` builds an uncompressed x86_64 `vmlinux` from the Firecracker 6.1 guest config, which is vendored
  from the Firecracker v1.17.0 release. Set `KERNEL_VERSION=6.1.x` to pick another patch release, and edit
  `microvm-x86_64-6.1.config` to change kernel options. Built-in (`=y`) options are needed, since the guest can't
  load modules.
- `images/rootfs` is the default environment, a small Debian system.
- `examples/go` is an environment for developing Go services, with gopls, delve, golangci-lint and Neovim
  configured for Go. See its Dockerfile for how to try it.

## Environments from Dockerfiles

Any Dockerfile can define a sandbox environment:

```
sbxctl build [-f Dockerfile] <name> <dir> [-- docker build flags]
sbxctl launch sbx-kernel <name>
sbxctl shell <sandbox>
```

`sbxctl build` runs `docker build` with your Docker, then streams the container's filesystem to sbxd, which packs it
into an ext4 image with 2 GiB of free space. sbxd adds `sbx-init`, a small static init program, as the guest's PID 1.
It mounts the kernel filesystems, reaps processes and serves shells over vsock, so images need neither systemd nor
anything else from sbx.

`sbxctl shell` opens a shell as the image's `USER`, in its `WORKDIR` and with its `ENV`, like `docker run -it`. The
image's `CMD` and `ENTRYPOINT` are not run.

An environment sets the network access its sandboxes get by default with a label (see [Networking](#networking)):

```dockerfile
LABEL sbx.network.allow="proxy.golang.org, sum.golang.org, github.com, github.com:22"
```

## Networking

Sandboxes get no network unless their launch, or their environment's `sbx.network.allow` label, allows some.
Without any, a sandbox has no network device at all. With some, it gets:

- an IPv4 address on its own tap device, configured by the kernel at boot, with the host's side of the tap as its
  gateway and DNS server;
- NAT through the host;
- a firewall that drops everything its allowlist doesn't permit;
- a DNS resolver, run by sbxd, that only answers for allowed names.

Allowlist entries:

| Entry | Allows |
| --- | --- |
| `github.com` | that name, on ports 80 and 443 |
| `*.github.com` | its subdomains (not `github.com` itself) |
| `github.com:22` | that name on port 22 only |
| `203.0.113.7`, `203.0.113.0/24`, with an optional `:port` | those addresses |
| `*` | every public address, on every port |

Ports apply to TCP and UDP. Set the list per launch with `sbxctl launch -allow "github.com,*.golang.org" ...`, turn
networking off with `sbxctl launch -no-network ...`, or edit it in the app's launch form.

How names are enforced: the firewall only knows addresses, so the sandbox's resolver opens it. When it answers a
query for an allowed name, it first adds the addresses in the answer to that sandbox's nftables set, on the ports
the name allows, and only then replies. Sandboxes can't use any other DNS server, so connecting to an address the
resolver didn't hand out is dropped, as is anything its rules don't cover. Names outside the allowlist get a
`REFUSED` answer. Sandboxes get no IPv6, and AAAA lookups return nothing.

Some limits of this design, which are common to DNS-based allowlists:

- Allowing a name allows its addresses, so other sites served from the same addresses, as is common behind CDNs,
  are reachable too.
- Addresses stay allowed for the sandbox's lifetime once looked up. When sbxd restarts, running sandboxes keep their
  open connections, but have to look names up again before making new ones.

Never reachable, whatever the allowlist: the host itself (except its DNS resolver), other sandboxes, loopback,
link-local addresses such as the cloud metadata service `169.254.169.254`, and multicast. Private ranges
(`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` and the `100.64.0.0/10` range VPNs such as Tailscale use) are only
reachable through entries that name them: an address, a range, or a name that resolves into one. `*` doesn't
include them.

`sbxctl logs -network <sandbox>`, and the Network tab in the app's logs panel, show which names a sandbox looked up
and what was allowed or refused.

## Project Structure

- `main.go`, `services.go`: the desktop app and the services its frontend calls.
- `frontend/`: the desktop app's Svelte UI. `frontend/bindings` is generated by `wails3 generate bindings`.
- `cmd/sbxd`: the privileged daemon. `cmd/sbxctl`: the command-line client. `cmd/sbx-init`: the guest init program.
- `internal/`: the daemon's API (`api`), image registry (`registry`), VM management (`sandbox`), sandbox
  networking (`network`), HTTP server (`daemon`), and Dockerfile builds (`dockerenv`).
- `images/`: the guest kernel and default environment. `examples/`: example environments.
