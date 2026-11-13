# Development sandbox for sbx itself, used by sbx.toml at the repository root. `sbxctl launch` builds it the first
# time; run `sbxctl build` from the repository after changing it.
#
# It has what building and testing sbx needs: Go, the Wails CLI and the GTK and WebKitGTK headers the desktop app
# compiles against, Node for the frontend, and Docker for `wails3 task test:network` and image builds. Sandboxes
# can't run sbxd's VMs (there is no nested KVM) or show the desktop app, so test those on the host. Also an editor
# setup (Neovim 0.12, tree-sitter, zsh, lazygit) and the Claude Code and Codex coding agents.

FROM debian:trixie

RUN apt-get update && apt-get install -y --no-install-recommends \
      bash-completion build-essential ca-certificates curl docker-cli docker.io e2fsprogs fd-find file fzf git \
      iproute2 jq less libgtk-4-dev libsoup-3.0-dev libwebkitgtk-6.0-dev nftables nodejs npm pkg-config procps \
      python3 ripgrep sudo tmux tree unzip xz-utils zip zsh zstd \
    && ln -s /usr/bin/fdfind /usr/local/bin/fd \
    && rm -rf /var/lib/apt/lists/*

# Go. go.mod's go line is the minimum; this is the version sbx is developed with.
ARG GO_VERSION=1.27.1
ARG GO_SHA256=63d339f0da5ab53635a56f2490a7984dfe12dfcff22ad749f63edaf590168445
RUN curl -fsSL -o /tmp/go.tar.gz "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" \
    && echo "${GO_SHA256}  /tmp/go.tar.gz" | sha256sum -c - \
    && tar -xzf /tmp/go.tar.gz -C /usr/local \
    && rm /tmp/go.tar.gz
ENV PATH=/usr/local/go/bin:$PATH

# Neovim from its release: configs using vim.pack need 0.12, and Debian has 0.10.
ARG NVIM_VERSION=v0.12.6
ARG NVIM_SHA256=474430d53e6264f6d6dd18db42d6dc9df3a1b56ca9e88a325bbf860e1a811d87
RUN curl -fsSL -o /tmp/nvim.tar.gz \
      "https://github.com/neovim/neovim/releases/download/${NVIM_VERSION}/nvim-linux-x86_64.tar.gz" \
    && echo "${NVIM_SHA256}  /tmp/nvim.tar.gz" | sha256sum -c - \
    && tar -xzf /tmp/nvim.tar.gz -C /opt \
    && ln -s /opt/nvim-linux-x86_64/bin/nvim /usr/local/bin/nvim \
    && rm /tmp/nvim.tar.gz

# The tree-sitter CLI, which nvim-treesitter uses to build parsers.
ARG TREE_SITTER_VERSION=v0.26.3
ARG TREE_SITTER_SHA256=4f65c8d9ba32a3e37198302569b3306f037f12d8313e3f28cdf1b80c9f2b3a3a
RUN curl -fsSL -o /tmp/tree-sitter.gz \
      "https://github.com/tree-sitter/tree-sitter/releases/download/${TREE_SITTER_VERSION}/tree-sitter-linux-x64.gz" \
    && echo "${TREE_SITTER_SHA256}  /tmp/tree-sitter.gz" | sha256sum -c - \
    && gunzip -c /tmp/tree-sitter.gz > /usr/local/bin/tree-sitter \
    && chmod 0755 /usr/local/bin/tree-sitter \
    && rm /tmp/tree-sitter.gz

# lazygit.
ARG LAZYGIT_VERSION=0.66.2
ARG LAZYGIT_SHA256=158efc9ddfa1241fab5fb3526bb442c8dc6c4b1904d73213b9e4e93e03c52034
ARG LAZYGIT_URL=https://github.com/jesseduffield/lazygit/releases/download
RUN curl -fsSL -o /tmp/lazygit.tar.gz \
      "${LAZYGIT_URL}/v${LAZYGIT_VERSION}/lazygit_${LAZYGIT_VERSION}_linux_x86_64.tar.gz" \
    && echo "${LAZYGIT_SHA256}  /tmp/lazygit.tar.gz" | sha256sum -c - \
    && tar -xzf /tmp/lazygit.tar.gz -C /usr/local/bin lazygit \
    && rm /tmp/lazygit.tar.gz

# Coding agents, as their standalone builds, so they need no Node: Claude Code from its stable channel, and Codex.
# Rebuilding the image updates them. Neither is logged in, unless the user's dotfiles copy in a Claude Code token;
# see sbx.toml and claude-token.sh.
ARG CLAUDE_VERSION=2.1.311
ARG CLAUDE_SHA256=86dc1fcc69498159eaf15f446613e847010f9036bfbbdffd4c49350be8489ada
RUN curl -fsSL -o /usr/local/bin/claude \
      "https://downloads.claude.ai/claude-code-releases/${CLAUDE_VERSION}/linux-x64/claude" \
    && echo "${CLAUDE_SHA256}  /usr/local/bin/claude" | sha256sum -c - \
    && chmod 0755 /usr/local/bin/claude

ARG CODEX_VERSION=0.167.0
ARG CODEX_SHA256=9d64836106d5b374e90ee4454c7ebcde7ca7106558bd7e41a34b9f26ebda251a
ARG CODEX_URL=https://github.com/openai/codex/releases/download
RUN curl -fsSL -o /tmp/codex.tar.gz \
      "${CODEX_URL}/rust-v${CODEX_VERSION}/codex-x86_64-unknown-linux-musl.tar.gz" \
    && echo "${CODEX_SHA256}  /tmp/codex.tar.gz" | sha256sum -c - \
    && tar -xzf /tmp/codex.tar.gz -C /tmp \
    && install -m 0755 /tmp/codex-x86_64-unknown-linux-musl /usr/local/bin/codex \
    && rm /tmp/codex.tar.gz /tmp/codex-x86_64-unknown-linux-musl

# Claude Code: no updater, telemetry or error reporting, whose hosts the sandbox doesn't allow anyway.
ENV CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1

# What the agents are told about the sandbox: its managed CLAUDE.md, which dotfiles can't replace, for Claude Code,
# and the global AGENTS.md for Codex (below). It imports ~/.sbx/sandbox.md, which sbxctl writes for each sandbox.
COPY agents.md /etc/claude-code/CLAUDE.md

# Claude Code's managed settings: no permission prompts, since the VM is the boundary; no Claude attribution in
# commits or PRs; command timeouts long enough for Docker-based tests; and gofmt on every Go file Claude edits.
COPY claude-settings.json /etc/claude-code/managed-settings.json

# Logs Claude Code in with the token in ~/.config/claude-token, when the user's sbx dotfiles copy one in, in zsh and
# in interactive bash.
COPY claude-token.sh /tmp/claude-token.sh
RUN cat /tmp/claude-token.sh >> /etc/zsh/zshenv && cat /tmp/claude-token.sh >> /etc/bash.bashrc \
    && rm /tmp/claude-token.sh

# Docker, which sbx-init starts at boot through /etc/sbx/start.d.
COPY --chmod=0755 start-docker /etc/sbx/start.d/10-docker

RUN useradd --create-home --shell /bin/bash --groups docker dev \
    && echo "dev ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/dev \
    && chmod 0440 /etc/sudoers.d/dev

USER dev
WORKDIR /home/dev/sbx

# Codex has no system-wide instructions file. Listing ~/.codex in dotfiles would replace these.
COPY --chown=dev:dev agents.md /home/dev/.codex/AGENTS.md
COPY --chown=dev:dev codex-config.toml /home/dev/.codex/config.toml

ENV GOPATH=/home/dev/go
ENV PATH=/home/dev/go/bin:$PATH
ENV EDITOR=nvim

# The Wails CLI, at the version go.mod uses. `wails3 task ...` runs the Taskfile.
ARG WAILS_VERSION=v3.0.0
RUN go install "github.com/wailsapp/wails/v3/cmd/wails3@${WAILS_VERSION}" && go clean -cache

# gopls, for Neovim and for Claude Code's gopls plugin, which gives it go-to-definition, references and diagnostics.
# The plugin comes from the official marketplace as it is when the image is built.
ARG GOPLS_VERSION=v0.23.0
RUN go install "golang.org/x/tools/gopls@${GOPLS_VERSION}" && go clean -cache \
    && claude plugin marketplace add anthropics/claude-plugins-official \
    && claude plugin install gopls-lsp@claude-plugins-official --scope user

# Skip Claude Code's prompts: the first-run screens, which a token login doesn't, trusting the repository's folder,
# and confirming bypassPermissions (a user setting, which managed settings can't give). Ring the terminal bell when
# Claude needs attention or finishes, which reaches the host through sbxctl shell. Writing ~/.claude.json afresh
# also drops the IDs the plugin install created, so every sandbox gets its own.
RUN jq -n '{hasCompletedOnboarding: true, preferredNotifChannel: "terminal_bell", \
      projects: {"/home/dev/sbx": {hasTrustDialogAccepted: true}}}' > /home/dev/.claude.json \
    && jq '.skipDangerousModePermissionPrompt = true' /home/dev/.claude/settings.json > /tmp/settings.json \
    && mv /tmp/settings.json /home/dev/.claude/settings.json
