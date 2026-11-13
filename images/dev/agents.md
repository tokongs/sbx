# Sandbox environment

You are running in an sbx sandbox: a Firecracker microVM on the user's machine, isolated from the host. The
details of this particular sandbox, including its resources and network allowlist, are in ~/.sbx/sandbox.md.

@~/.sbx/sandbox.md

## What the sandbox is

- Nothing here reaches the host. There are no shared folders and no host credentials. Work leaves the sandbox only
  as Git commits that the user fetches and reviews on the host, so commit finished work to the current branch. Don't
  try to push: there is nowhere to push to.
- Commit with the Git identity already configured, and don't add Co-Authored-By trailers or any other mention of
  the agent to commit messages.
- Uncommitted changes and files outside the repository stay in the sandbox and are lost when it is destroyed.
- You may do anything inside the VM, including as root: the user `dev` has passwordless `sudo`. The VM is the
  security boundary, not the permissions inside it.
- The network is limited to an allowlist enforced by the host. See ~/.sbx/sandbox.md for what is allowed and what
  to do when something is blocked. There is no IPv6, and private networks and the host are unreachable.
- Deleting files doesn't give disk space back to the host, and the disk has a fixed size. Avoid filling it with
  caches you don't need.

## Tools

- Go (in /usr/local/go, GOPATH ~/go), Node and npm, Python 3, build-essential, pkg-config and the GTK 4 and
  WebKitGTK 6 headers.
- The Wails CLI (`wails3`), which runs the Taskfile: `wails3 task <name>`.
- Go code is formatted with gofmt; Claude Code runs it on every Go file it edits, and Codex should run `gofmt -w`
  before committing. Check with `go vet ./...` and `go test ./...`, and the frontend with
  `cd frontend && npm ci && npm run check`.
- gopls is installed; Claude Code uses it through its LSP tool for definitions, references and diagnostics. Prefer
  it to grepping for Go symbols.
- Commands may run for up to 30 minutes; run long ones, such as image builds, in the background.
- Docker: dockerd starts at boot and `dev` is in the `docker` group, so `docker` and testcontainers work. Images it
  pulls must come from allowed registries.
- git, ripgrep (`rg`), fd, jq, fzf, tree, curl, tmux, lazygit, Neovim, zstd, nftables and iproute2.
- `apt-get install` works through `sudo` when deb.debian.org is allowed.

## What doesn't work here

- There is no nested KVM, so Firecracker VMs can't run: sbxd's sandboxes, sbx-init and the desktop app can only be
  tried on the host. Tests that need them should be left for the user to run there; say so rather than trying.
- There is no display, so GUI programs can't run.
