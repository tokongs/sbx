# sbx

sbx runs coding environments and untrusted coding agents in Firecracker microVMs. A sandbox gets a copy of a Git
repository, a network allowlist and nothing else from the host: no shared files, no credentials and no access to the
host or your networks. You review what it produced by fetching its commits with Git.

See [What a sandbox can access](#what-a-sandbox-can-access) for the exact boundaries, and
[Known limitations](#known-limitations) before relying on it.

## Getting Started

1. Check the [host requirements](#host-requirements).
1. Install the official Firecracker release with `wails3 task install:firecracker`. Distro packages such as Arch's
   are dynamically linked and can't run inside the jailer's chroot.
1. Install and start the daemon, and add yourself to the `sbx` group (see [Architecture](#architecture)).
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
- `e2fsck` and `resize2fs` (e2fsprogs), which sbxd uses to grow sandbox disks.
- `git` on the host, for copying repositories into sandboxes and fetching from them.
- Disk space under `/var/lib/sbx`; see [Disk space](#disk-space).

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
- **firewalld.** Its zones reject traffic they don't expect, such as sandboxes' DNS queries to the host. While
  firewalld runs, sbxd puts each sandbox's tap device in its `trusted` zone (a runtime change, undone when the tap
  is removed). sbx's own table still filters that traffic first. `firewall-cmd --reload` drops the change for
  running sandboxes; restart sbxd to restore it.
- **Other firewalls.** ufw and similar may drop forwarded traffic, or DNS queries to the host, too. Allow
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

### Disk space

Sandboxes and images live in `/var/lib/sbx`, on the host's filesystem. Plan for:

- **Each image**: its size as `sbxctl images` shows it, plus Docker's own copy and build cache while it's built.
- **Each sandbox**: a full copy of its image as soon as it is created, plus whatever the guest writes beyond the
  image's own free space, up to its `disk` size.
- **Nothing is given back while a sandbox exists.** The guest's disk doesn't support discard, so deleting files inside
  a sandbox frees no space on the host. Only `sbxctl destroy` does.

Bazel, Docker images and language toolchains grow quickly: building part of a large Bazel monorepo can write well
over 10 GiB. A sandbox's `disk` size bounds its growth, but sbx doesn't check that the host has that much free, so a
busy sandbox can fill the host's filesystem. Keep `disk` below the host's free space.

## Architecture

sbx is split into a privileged daemon and unprivileged clients:

- `sbxd` (`cmd/sbxd`) runs as root under systemd. It owns the image registry in `/var/lib/sbx` and launches
  Firecracker VMs through the jailer. It serves a JSON API on `/run/sbx/sbx.sock`, which only root and members of
  the `sbx` group can use. Sandboxes keep running when sbxd restarts and are re-attached on start.
- The desktop app (this Wails project) and `sbxctl` (`cmd/sbxctl`) run as your user and only talk to the socket.

Set up the daemon once:

```
wails3 task install:daemon
sudo usermod -aG sbx $USER        # then log out and in again
sudo systemctl enable --now sbxd
```

Members of the `sbx` group control every sandbox and image, so treat the group like `docker`'s. `install:daemon`
installs `sbxd`, `sbxctl`, `git-remote-sbx` (a link to `sbxctl` that Git runs for `sbx://` remotes) and `sbx-init`,
which images get a copy of when they are built.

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

- `images/kernel` builds an uncompressed x86_64 `vmlinux`. The default is Linux 7.3.3 with
  `microvm-x86_64-7.3.config`, derived from Firecracker v1.17.0's 6.1 guest config (`microvm-x86_64-6.1.config`,
  also vendored) with `make olddefconfig`. Pick another release with `KERNEL_VERSION` and the config for its series
  with `KERNEL_CONFIG`, e.g. `wails3 task images:import KERNEL_VERSION=6.1.192 KERNEL_CONFIG=microvm-x86_64-6.1.config`.
  Edit the config to change kernel options. Built-in (`=y`) options are needed, since the guest can't load modules.

  Why 7.3: under heavy disk writes, 6.1.192 guests can hit an ext4 NULL pointer dereference in
  `ext4_mb_load_buddy_gfp`, a regression in the 6.1 stable series, which wedges the sandbox. 7.3 is a stable but not
  long-term branch, so move to the next stable release when it reaches end of life, and Firecracker officially tests
  only 5.10 and 6.1 guests. A 7.3 guest logs one harmless warning at boot from the Indirect Target Selection
  mitigation (`its_allocate_thunk` in `__change_page_attr`). To go back, launch with a 6.1 kernel image, such as
  `sbxctl launch sbx-kernel-6.1 <rootfs>`.
- `images/rootfs` is the default environment, a small Debian system.
- `examples/go` is an environment for developing Go services, with gopls, delve, golangci-lint and Neovim
  configured for Go. See its Dockerfile for how to try it.

## Developing in a sandbox

A sandbox can hold a copy of a local Git repository for you, or a coding agent, to work on. The sandbox has no
access to the host's files or credentials: work moves between it and the host only through Git, and only when you
fetch it.

Describe the sandbox in an `sbx.toml` at the root of the repository:

```toml
image = "go-dev"
cpus = 4
memory = 8192
disk = 32
allow = ["proxy.golang.org", "sum.golang.org", "api.anthropic.com"]
```

```
sbxctl build go-dev examples/go     # or set build in sbx.toml, and launch builds it
cd ~/src/myproj
sbxctl launch                       # creates "myproj" with a copy of the repository
sbxctl shell                        # then: cd ~/myproj && nvim
```

sbxctl uses the nearest `sbx.toml` in the current directory or its parents, as Git finds `.git`. Its settings:

| Setting | Default | Meaning |
| --- | --- | --- |
| `image` | none; required | The rootfs image to launch. |
| `build` | none | Docker build context for `image`, relative to `sbx.toml`. With it, `launch` builds the image when it doesn't exist, and `sbxctl build` with no arguments rebuilds it. |
| `dockerfile` | `<build>/Dockerfile` | The Dockerfile to build, relative to `sbx.toml`. |
| `kernel` | `sbx-kernel` | The kernel image. |
| `name` | the directory's name, lowercased | The sandbox's name. It must be unique, so a second `launch` fails until the first sandbox is destroyed. |
| `cpus` | 2 | vCPUs. |
| `memory` | 2048 | Memory in MiB. The guest only takes what it uses. |
| `disk` | 16 | Root filesystem size in GiB. Smaller images grow to it; larger ones keep their size. See [Disk space](#disk-space). |
| `dir` | `~/<repository name>` | Where the repository goes in the sandbox. |
| `remotes` | none | Git remotes to add to the sandbox's copy, e.g. `{ origin = "https://github.com/me/proj.git" }`, so it can fetch upstream itself. Give it a read-only token, never one that can push. |
| `allow` | the image's `sbx.network.allow` label | The network allowlist (see [Networking](#networking)). `[]` means no network at all. |
| `mcp` | none | MCP servers from your own config that the sandbox may use (see [MCP servers](#mcp-servers)). |

Unknown settings are reported as warnings and ignored, so a file written for a newer sbxctl still works. Flags override
settings (`sbxctl launch -memory 16384`), and `-config` reads another file. `shell`, `exec`, `start`, `stop`, `destroy`,
`logs`, `dotfiles` and `allow` act on the project's sandbox when given none. Without a file, everything can be given as flags:
`sbxctl launch -name myproj -repo ~/src/myproj -cpus 4 -allow ... go-dev`. A sandbox's name and resources are fixed
when it is created; to change them, destroy it and launch again. Its network access can change while it runs, with
`sbxctl allow` (see [Networking](#networking)).

**Your own settings.** `~/.config/sbx/config.toml` holds settings that apply to every sandbox you launch, as opposed
to a project's:

```toml
dotfiles = ["~/.config/nvim", "~/.zshrc", "~/.oh-my-zsh"]
allow = ["api.mason-registry.dev"]
shell = "zsh"
```

`allow` adds hosts to every sandbox's network allowlist, for what your dotfiles download, such as editor plugins.
They are only added to sandboxes that already have network access, so a sandbox meant to be offline stays offline.

`shell` is the shell `sbxctl shell` starts, by name or path, when the sandbox has it installed. Otherwise, and by
default, it's the image user's login shell, so put the shell in your images and its config in `dotfiles`.

`dotfiles` are files and directories under your home directory that `launch` copies into every new sandbox, to the
same place under the sandbox user's home, or elsewhere with `host:sandbox`: `"~/.config/sbx/gh:~/.config/gh"` gives
sandboxes their own GitHub CLI config, for example one holding a read-only token, instead of your own. Entries that
don't exist are skipped with a warning. Symbolic links are followed, so dotfiles linked into place by tools such as
GNU Stow work. After changing them, `sbxctl dotfiles` copies them into a sandbox again; files removed on the host stay
in the sandbox. Everything you list is readable by whatever runs in the sandbox, so don't list credentials, such as
`~/.config/github-copilot`, `~/.aws` or `~/.ssh`. Your config also needs the right tools in the image: a Neovim config
using `vim.pack` needs Neovim 0.12, and plugins and language servers download from the network on first use, so their
hosts must be in `allow`.

`launch` pushes the repository's current branch into `~/<name>` in the sandbox (set another place with `-dir`),
checked out and with your Git identity configured, and adds a remote named `sbx-myproj` to the host repository.
Uncommitted changes stay on the host. Inside the sandbox, anything can build, test and commit. To bring commits
back:

```
git fetch sbx-myproj                      # only updates refs/remotes/sbx-myproj/*
git log -p main..sbx-myproj/main          # review
git merge sbx-myproj/main && git push     # with your usual credentials, on the host
```

Fetching runs `git-upload-pack` in the sandbox through `git-remote-sbx`, which `wails3 task install:daemon`
installs. It never changes the host's branches or work tree. To hand the sandbox more of your work, `git push
sbx-myproj <branch>`.

`sbxctl exec -- go test ./...` runs a command without a terminal and exits with its status.

**Telling coding agents where they are.** sbxctl writes `~/.sbx/sandbox.md` in the sandbox, as Markdown for coding
agents: its name, resources and network allowlist, and that blocked destinations are for the user to allow with
`sbxctl allow`. It writes it again on `start` and whenever `sbxctl allow` changes the list. (Sandboxes launched from
the desktop app don't get it yet.) What is the same for every sandbox from an image, such as the tools it has and
what can't run in it, belongs in the image, in the files the agents read for global instructions:

```dockerfile
COPY agents.md /etc/claude-code/CLAUDE.md              # Claude Code; it can import @~/.sbx/sandbox.md
COPY --chown=dev:dev agents.md /home/dev/.codex/AGENTS.md  # Codex
```

`images/dev/agents.md` is an example. Dotfiles are copied over the image's home directory, so listing `~/.codex`
replaces Codex's file; Claude Code's is outside it.

**Lifecycle.** A sandbox keeps its disk until it is destroyed:

| Command | Effect |
| --- | --- |
| `sbxctl stop` | Asks the guest to shut down cleanly (killed if it takes over 30 seconds) and keeps its disk |
| `sbxctl start` | Boots it again from its disk, with the same name, resources and network access |
| `sbxctl destroy` | Stops it if needed and removes its VM, tap device, firewall rules, jail, cgroup, disk and logs |

A guest that reboots or powers off stops the same way. When the host shuts down, sbxd shuts every sandbox down
cleanly first; start them again afterwards. When sbxd starts, it removes jails, cgroups and directories that
sandboxes no longer need, such as those of a destroy that was cut short.

## What a sandbox can access

| | Inside the sandbox |
| --- | --- |
| Host files | None. There are no shared folders: only what sbx copies in at launch. |
| Copied in at launch | The repository's history up to your current branch (not uncommitted changes, other branches or ignored files), your Git name and email in the repository's config, and the dotfiles you list. |
| Credentials | None, unless you list them as dotfiles. Git credentials, SSH keys, cloud and registry logins stay on the host; the sandbox can't push anywhere you haven't allowed it to reach. |
| Network | Only what its allowlist permits. Never the host (except its DNS resolver), other sandboxes, link-local addresses such as cloud metadata, or private ranges a name resolves to. |
| The host repository | Nothing. Its commits reach the host only when you `git fetch`, into `refs/remotes/sbx-<name>/*`. |
| Root in the guest | Allowed, if the image grants it (the examples give `dev` passwordless sudo). The VM is the boundary, so root in the guest changes nothing above. |
| Host services | Only the MCP servers you offer it, which run on the host as you (see [MCP servers](#mcp-servers)). It can use what their tools do, but not the credentials they hold. |

Things that do cross the boundary, by design: what the guest writes to its console and network logs, the commits you
fetch, the output of `sbxctl exec`, and requests to the MCP servers you offer it. Review fetched commits as you would a pull request from someone you don't
know, including changes to build scripts, CI configuration and Git hooks you might run on the host.

## Environments from Dockerfiles

Any Dockerfile can define a sandbox environment:

```
sbxctl build [-f Dockerfile] <name> <dir> [-- docker build flags]
sbxctl launch <name>              # uses the sbx-kernel kernel; name another before <name> if you like
sbxctl shell <sandbox>
```

`sbxctl build` runs `docker build` with your Docker, then streams the container's filesystem to sbxd, which packs it
into an ext4 image with 2 GiB of free space. sbxd adds `sbx-init`, a small static init program, as the guest's PID 1.
It mounts the kernel filesystems, creates the `/dev/fd` and `/dev/std{in,out,err}` links that systemd or a container
runtime would, reaps processes, runs start scripts and serves shells and commands over vsock, so images need neither
systemd nor anything else from sbx.

What an image needs depends on what you use it for:

| To use | The image needs |
| --- | --- |
| Booting at all | An x86_64 Linux userland. sbx-init replaces any init system, so systemd and `CMD`/`ENTRYPOINT` are not run. |
| `sbxctl shell` and `exec` | A `USER` that exists in `/etc/passwd` (or a numeric UID, or none for root), with a home directory. The user's login shell from `/etc/passwd` is used if it exists, otherwise `/bin/bash` or `/bin/sh`. |
| Copying a repository (`-repo`, `sbx.toml`) and `git fetch` | `git`, including `git-upload-pack` and `git-receive-pack` on the `PATH`, and `sh`. Git 2.28 or later, for `git init -b`. |
| Dotfiles | `sh` and `tar`. |
| Network access | Nothing in the image. The kernel configures the interface at boot, and sbx-init points `/etc/resolv.conf` at the sandbox's resolver. Images get no IPv6. |
| Services at boot | Executables in `/etc/sbx/start.d/`; see below. |
| MCP servers from the host | An sbx-init from a version of sbx with MCP support; rebuild older images. |
| Docker inside the sandbox | Docker's daemon and client, a start script for `dockerd`, and the user in the `docker` group; see below. |

Images contain the `sbx-init` that was installed when they were built. After upgrading sbx, rebuild them to get
sbx-init's new features; see [Upgrading](#upgrading).

`sbxctl shell` opens a shell as the image's `USER`, in its `WORKDIR` and with its `ENV`, like `docker run -it`. The
image's `CMD` and `ENTRYPOINT` are not run.

To start services at boot, put executables in `/etc/sbx/start.d/`. sbx-init runs them as root in name order without
waiting for them, with their output on the console (`sbxctl logs`). A script that starts a daemon should `exec` it in
the foreground, so it stays a child of sbx-init and is stopped cleanly with the sandbox. sbx-init also mounts the
unified cgroup hierarchy on `/sys/fs/cgroup`, so a Docker daemon can run inside a sandbox, for example for
testcontainers. Start scripts aren't supervised: a service that exits stays stopped until the sandbox restarts, and
the exit is logged to the console. Docker's images and containers count against the sandbox's `disk`.

```dockerfile
RUN apt-get update && apt-get install -y --no-install-recommends docker.io docker-cli
COPY --chmod=0755 start-docker /etc/sbx/start.d/10-docker   # exec dockerd >>/var/log/dockerd.log 2>&1
RUN usermod -aG docker dev
LABEL sbx.network.allow="docker.io, *.docker.io, production.cloudfront.docker.com"
```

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

Change a sandbox's list without restarting it with `sbxctl allow`:

```
sbxctl allow                       # list the project's sandbox's entries
sbxctl allow nodejs.org            # add entries; they resolve at once
sbxctl allow -rm nodejs.org        # remove entries
sbxctl allow -sandbox other ...    # another sandbox than the nearest sbx.toml's
```

Removing an entry doesn't cut connections that are already open, but new ones need the name looked up again, which
fails for removed names. A stopped sandbox gets its new list when it starts. A sandbox started with no network
access has no network device, which only booting adds: stop it, add entries and start it again. `allow` changes only
the sandbox, not `sbx.toml`; add entries there too to keep them for new sandboxes.

How names are enforced: the firewall only knows addresses, so the sandbox's resolver opens it. When it answers a
query for an allowed name, it first adds the addresses in the answer to that sandbox's nftables set, on the ports
the name allows, and only then replies. Sandboxes can't use any other DNS server, so connecting to an address the
resolver didn't hand out is dropped, as is anything its rules don't cover. Names outside the allowlist get a
`REFUSED` answer. Sandboxes get no IPv6, and AAAA lookups return nothing.

Some limits of this design, which are common to DNS-based allowlists:

- Allowing a name allows its addresses, so other sites served from the same addresses, as is common behind CDNs,
  are reachable too.
- Addresses stay allowed for the sandbox's lifetime once looked up, unless `sbxctl allow -rm` removes an entry,
  which closes every address looked up so far. When sbxd restarts, running sandboxes keep their
  open connections, but have to look names up again before making new ones.

Never reachable, whatever the allowlist: the host itself (except its DNS resolver), other sandboxes (the whole
sandbox range, even if an entry includes it), loopback, link-local addresses such as the cloud metadata service
`169.254.169.254`, and multicast. Private ranges (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` and the
`100.64.0.0/10` range VPNs such as Tailscale use) are only reachable through address or range entries that include
them. Names never open them, since whoever controls a name's DNS could point it at the host's networks: the resolver
removes private addresses from answers unless such an entry covers them. `*` doesn't include them either.

`sbxctl logs -network <sandbox>`, and the Network tab in the app's logs panel, show which names a sandbox looked up
and what was allowed or refused.

## MCP servers

A sandbox can use MCP servers that run on the host, such as GitHub's, so coding agents in it get their tools without
the credentials behind them entering the sandbox. The servers run as you, through `sbxctl mcp serve`; sbxd only
connects the sandbox to them over vsock, so they work without network access too.

Define servers in your own `~/.config/sbx/config.toml`. Only your config says what runs on your host; a project's
`sbx.toml` can only choose among the servers you defined:

```toml
# GitHub's MCP server with only its read-only tools, logged in as you through the GitHub CLI. Commands run with the
# service's environment, which is small: use absolute paths.
[mcp.github]
command = ["sh", "-c", "GITHUB_PERSONAL_ACCESS_TOKEN=$(/usr/bin/gh auth token) exec /usr/local/bin/github-mcp-server stdio --read-only --toolsets repos,issues,pull_requests,actions"]
```

Start the service, which `install:daemon` installs as a systemd user unit, once:

```
systemctl --user enable --now sbx-mcp
journalctl --user -u sbx-mcp -f     # which sandbox started which server, and the servers' own logs
```

Then offer servers to a sandbox when launching it, with `mcp = ["github"]` in `sbx.toml` or `sbxctl launch -mcp
github`. `launch` registers them with Claude Code and Codex in the sandbox, if they are installed, as stdio servers
that run `/sbin/sbx-init mcp <name>`, and lists them in `~/.sbx/sandbox.md`. Each agent session gets its own server
process on the host, which is stopped when the session ends.

What this does and doesn't protect:

- The credentials stay on the host, and the sandbox can only use the tools a server offers. How far that limits it
  is up to the server: `--read-only` above leaves out GitHub's write tools, but the token behind them can write, so
  check what a server offers before you rely on it, and pin its version.
- A sandbox can only reach the servers it was offered when launched, and only yours: sbxd checks that the service it
  connects to runs as the user who launched the sandbox.
- What the tools return, such as issue and pull request text, is untrusted input to the agent, and anything it
  reads through them can leave the sandbox the same ways as anything else it reads.

## Upgrading

After pulling a new version of sbx:

```
wails3 task install:daemon        # sbxd, sbxctl, git-remote-sbx and sbx-init
sudo systemctl restart sbxd       # running sandboxes keep running and are re-attached
```

Then rebuild images (`sbxctl build` in a project with `build` set, or `wails3 task images:import` and
`sbxctl build <name> <dir>`) so new sandboxes get the new sbx-init. Existing sandboxes keep the sbx-init they were
created with; destroy and launch them again to update it. Their repository work survives only in commits you have
fetched, so fetch first.

## Known limitations

- **Stopping a guest without sbx-init takes 30 seconds.** sbxd asks sbx-init to shut down over vsock. Other guests,
  such as images that boot systemd, would need Ctrl-Alt-Del, which the guest kernel has no keyboard driver to
  receive, so they are killed after 30 seconds, which can lose recent writes.
- **Name, resources and MCP servers are fixed at creation.** Destroy and launch again to change them. Network access can change
  while a sandbox runs (`sbxctl allow`), except that one started without any has to be stopped first.
- **Space is only reclaimed by destroying.** See [Disk space](#disk-space).
- **DNS allowlists are coarse.** Allowing a name allows its addresses, which CDNs share with other sites.
- **Images are x86_64 only**, and every image is converted to ext4 with 2 GiB of free space before a sandbox grows it.
- **The desktop app** can launch, start, stop and destroy sandboxes, but can't copy repositories or dotfiles into
  them, or offer them MCP servers, yet; use `sbxctl` for those.

## Project Structure

- `main.go`, `services.go`: the desktop app and the services its frontend calls.
- `frontend/`: the desktop app's Svelte UI. `frontend/bindings` is generated by `wails3 generate bindings`.
- `cmd/sbxd`: the privileged daemon. `cmd/sbxctl`: the command-line client. `cmd/sbx-init`: the guest init program.
- `internal/`: the daemon's API (`api`), image registry (`registry`), VM management (`sandbox`), sandbox
  networking (`network`), HTTP server (`daemon`), and Dockerfile builds (`dockerenv`).
- `images/`: the guest kernel and default environment. `examples/`: example environments.
