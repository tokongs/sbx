# The default sandbox environment: a small Debian system. sbx turns any image into a bootable rootfs, so this is
# just an ordinary Dockerfile; see examples/ for richer environments.
#
#   sbxctl build sbx-rootfs images/rootfs

FROM debian:trixie

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl git iproute2 iputils-ping less procps vim-tiny \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /root

# Sandboxes from this image get no network unless their launch allows some, e.g. sbxctl launch -allow '*'.
LABEL sbx.network.allow=""
