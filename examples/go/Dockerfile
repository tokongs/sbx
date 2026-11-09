# A sandbox for developing Go services: Go, gopls, delve, golangci-lint and Neovim set up for Go.
#
#   sbxctl build go-dev examples/go
#   sbxctl launch sbx-kernel go-dev
#   sbxctl shell <sandbox>
#
# Everything is installed at build time. Sandboxes from this image may reach the Go module proxy and checksum
# database, GitHub (including git over ssh) and Debian's mirrors by default; override that with
# sbxctl launch -allow ... or in the app.

FROM golang:1.27-trixie

RUN apt-get update && apt-get install -y --no-install-recommends \
      bash-completion fd-find jq less neovim procps ripgrep sudo tmux tree unzip \
    && ln -s /usr/bin/fdfind /usr/local/bin/fd \
    && rm -rf /var/lib/apt/lists/*

# Install the tools for every user, outside GOPATH.
RUN GOBIN=/usr/local/bin go install golang.org/x/tools/gopls@v0.24.0 \
    && GOBIN=/usr/local/bin go install golang.org/x/tools/cmd/goimports@v0.52.0 \
    && GOBIN=/usr/local/bin go install github.com/go-delve/delve/cmd/dlv@v1.27.2 \
    && GOBIN=/usr/local/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 \
    && GOBIN=/usr/local/bin go install github.com/air-verse/air@v1.67.4 \
    && go clean -cache -modcache

# sbxctl shell logs in as USER, in WORKDIR, with the image's ENV.
RUN useradd --create-home --shell /bin/bash dev \
    && echo "dev ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/dev \
    && chmod 0440 /etc/sudoers.d/dev

COPY --chown=dev:dev nvim /home/dev/.config/nvim
COPY --chown=dev:dev hello /home/dev/src/hello

USER dev
WORKDIR /home/dev/src/hello

# The base image's GOPATH, /go, belongs to root, so dev couldn't download modules or install tools into it.
ENV GOPATH=/home/dev/go
ENV PATH=/home/dev/go/bin:$PATH

# Warm the build cache so the first build and gopls start quickly.
RUN go build ./... && go vet ./...

ENV EDITOR=nvim

LABEL sbx.network.allow="proxy.golang.org, sum.golang.org, storage.googleapis.com, github.com, github.com:22, \
*.github.com, *.githubusercontent.com, deb.debian.org"
