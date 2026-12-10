# syntax=docker/dockerfile:1

# The build stage runs on the build machine and cross-compiles, so
# multi-arch images (linux/amd64, linux/arm64, linux/arm/v7 for a
# Raspberry Pi) build quickly without emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG GIT_COMMIT=unknown
ARG BUILD_TIME=unknown
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
RUN GOOS=${TARGETOS:-$(go env GOOS)} GOARCH=${TARGETARCH:-$(go env GOARCH)} GOARM=${TARGETVARIANT#v} \
    CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X main.Version=${VERSION} -X main.GitCommit=${GIT_COMMIT} -X main.BuildTime=${BUILD_TIME}" \
    -o /out/airmixer ./cmd/airmixer

# librespot, for the Spotify Connect input in the "full" image. Rust
# cross-compiles, like the Go build above.
FROM --platform=$BUILDPLATFORM tonistiigi/xx:1.10.0 AS xx
FROM --platform=$BUILDPLATFORM rust:1-alpine3.22 AS librespot
COPY --from=xx / /
RUN apk add --no-cache clang lld
ARG TARGETPLATFORM
RUN xx-apk add --no-cache musl-dev gcc
ARG LIBRESPOT_VERSION=0.8.0
# Only the pipe backend is used, so no audio libraries; rustls instead of
# OpenSSL and librespot's own mDNS keep it one static binary.
RUN xx-cargo install librespot --version "$LIBRESPOT_VERSION" --locked \
    --no-default-features --features rustls-tls-webpki-roots,with-libmdns \
    --root /out \
    && xx-verify /out/bin/librespot

# shairport-sync with AirPlay 2 and nqptp, its clock, for the AirPlay 2
# input in the "full" image. Built for the target platform under emulation.
FROM alpine:3.22 AS shairport
RUN apk add --no-cache build-base autoconf automake libtool git pkgconf linux-headers xxd \
    popt-dev libconfig-dev openssl-dev avahi-dev soxr-dev \
    libplist-dev libsodium-dev libgcrypt-dev ffmpeg-dev util-linux-dev
ARG NQPTP_VERSION=1.2.4
RUN git clone --depth=1 -b "$NQPTP_VERSION" https://github.com/mikebrady/nqptp /nqptp \
    && cd /nqptp && autoreconf -fi && ./configure && make
ARG SHAIRPORT_SYNC_VERSION=4.3.7
RUN git clone --depth=1 -b "$SHAIRPORT_SYNC_VERSION" https://github.com/mikebrady/shairport-sync /shairport-sync \
    && cd /shairport-sync && autoreconf -fi \
    && ./configure --sysconfdir=/etc --with-stdout --with-avahi --with-ssl=openssl --with-soxr --with-airplay-2 \
    && make

FROM alpine:3.22 AS base
# ffmpeg decodes AAC, Ogg, Opus, FLAC and HLS for radio inputs and playback.
RUN apk add --no-cache ca-certificates tzdata ffmpeg \
    && adduser -D -u 1000 airmixer \
    && mkdir -p /data && chown airmixer:airmixer /data
COPY --from=build /out/airmixer /usr/local/bin/airmixer
ENV AIRMIXER_SERVER_DATA_DIR=/data
VOLUME /data
EXPOSE 9001 49152
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q --spider http://127.0.0.1:9001/health || exit 1

# The "full" image (docker build --target full, published with a -full
# tag) adds the programs behind the Spotify Connect and AirPlay 2 inputs.
# It starts as root so its entrypoint can run what AirPlay 2 needs beside
# shairport-sync (D-Bus, Avahi and nqptp, which listens on ports 319 and
# 320), then runs Air-Mixer as the airmixer user. Started as another user
# it skips those, and only the AirPlay 2 input is lost.
FROM base AS full
# dbus-libs is already in the base stage, as something ffmpeg needs. Take
# it again here with the daemon: a base layer built before a D-Bus update
# otherwise leaves a daemon newer than its library, which won't start.
RUN apk add --no-cache --upgrade dbus dbus-libs \
    && apk add --no-cache avahi su-exec popt libconfig soxr libplist libsodium libgcrypt libuuid \
    && rm -f /etc/avahi/services/*.service \
    && mkdir -p /run/dbus
COPY --from=librespot /out/bin/librespot /usr/local/bin/librespot
COPY --from=shairport /nqptp/nqptp /shairport-sync/shairport-sync /usr/local/bin/
COPY --chmod=755 deploy/docker/full-entrypoint.sh /usr/local/bin/airmixer-full
ENTRYPOINT ["airmixer-full"]
CMD ["server"]

# The default image.
FROM base
USER airmixer
# 9001: web UI and API. 49152: default AirPlay receiver (RTSP); audio uses
# dynamic UDP ports, so run with host networking.
# The spotify and airplay2 inputs need librespot and shairport-sync, which
# are in the "full" image above; the web UI greys them out without them.
# pulse outputs need no extra packages: mount the host's PulseAudio or
# PipeWire socket and set PULSE_SERVER, as docs/KUBERNETES.md shows.
ENTRYPOINT ["airmixer"]
CMD ["server"]
