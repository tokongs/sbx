# syntax=docker/dockerfile:1

# Builds an uncompressed x86_64 vmlinux for Firecracker guests.
#
#   docker build --target export --output type=local,dest=out images/kernel

ARG DEBIAN_VERSION=bookworm-slim

FROM debian:${DEBIAN_VERSION} AS build

ARG KERNEL_VERSION=6.1.192

RUN apt-get update && apt-get install -y --no-install-recommends \
      bc bison build-essential ca-certificates cpio curl dwarves flex \
      libelf-dev libssl-dev perl python3 xz-utils \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src

RUN curl -fsSL "https://cdn.kernel.org/pub/linux/kernel/v${KERNEL_VERSION%%.*}.x/linux-${KERNEL_VERSION}.tar.xz" \
      | tar -xJ --strip-components=1

# The guest config for this kernel series. microvm-x86_64-6.1.config is taken from firecracker v1.17.0
# resources/guest_configs/microvm-kernel-ci-x86_64-6.1.config; configs for newer series are derived from it.
ARG KERNEL_CONFIG=microvm-x86_64-6.1.config
COPY ${KERNEL_CONFIG} .config

RUN make olddefconfig && make -j"$(nproc)" vmlinux

FROM scratch AS export

COPY --from=build /src/vmlinux /vmlinux
# The resolved config, to check which options a newer kernel kept.
COPY --from=build /src/.config /config
