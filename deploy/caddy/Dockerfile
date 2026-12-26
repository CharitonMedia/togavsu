# syntax=docker/dockerfile:1
# The Togavsu edge proxy: Caddy built from its source release on Ubuntu 26.04 with the
# pinned Go toolchain. Build context: deploy/caddy. Published as togavsu-caddy.
ARG UBUNTU_IMAGE=ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c

FROM ${UBUNTU_IMAGE} AS build
ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get upgrade -y \
 && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*
ARG TARGETARCH
ARG GO_VERSION=1.27.5
ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb
RUN case "$TARGETARCH" in \
      amd64) sum=$GO_SHA256_AMD64 ;; \
      arm64) sum=$GO_SHA256_ARM64 ;; \
      *) echo "no pinned Go for $TARGETARCH" >&2; exit 1 ;; \
    esac \
 && curl -fsSL -o /tmp/go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz" \
 && echo "$sum  /tmp/go.tgz" | sha256sum -c - \
 && tar -C /usr/local -xzf /tmp/go.tgz \
 && rm /tmp/go.tgz
ENV PATH=/usr/local/go/bin:$PATH GOTOOLCHAIN=local CGO_ENABLED=0 GOFLAGS=-mod=mod
ARG CADDY_VERSION=2.11.9
ARG CADDY_SHA256=fefbe1f72b7a7e244f348c20eba377bb1e6964f51594229d2f38c49eaa2aa9a4
# The day Caddy's releases and security advisories were last checked for this version.
ARG CADDY_CHECKED=2026-12-26
RUN curl -fsSL -o /tmp/caddy.tgz "https://github.com/caddyserver/caddy/archive/refs/tags/v${CADDY_VERSION}.tar.gz" \
 && echo "$CADDY_SHA256  /tmp/caddy.tgz" | sha256sum -c - \
 && mkdir /src \
 && tar -C /src --strip-components=1 -xzf /tmp/caddy.tgz \
 && rm /tmp/caddy.tgz
WORKDIR /src
# Go modules this build takes at a newer release than the Caddy release names. Each is
# an exact version, and the Go checksum database vouches for every download.
ARG CADDY_MODULE_UPDATES="\
 github.com/go-jose/go-jose/v4@v4.1.9 \
 github.com/klauspost/compress@v1.21.0 \
 github.com/smallstep/certificates@v0.31.0 \
 github.com/smallstep/nosql@v0.8.0 \
 github.com/smallstep/truststore@v0.13.0 \
 go.step.sm/crypto@v0.96.1 \
 golang.org/x/crypto@v0.62.0 \
 golang.org/x/net@v0.65.0"
# modules.txt lists every Go module in the shipped program with its version. The build
# stops if the program it made differs, so a changed pin shows up in review.
COPY modules.txt /expected-modules.txt
RUN go get $CADDY_MODULE_UPDATES \
 && go mod tidy \
 && go build -trimpath -ldflags "-s -w -X github.com/caddyserver/caddy/v2.CustomVersion=v${CADDY_VERSION}" -o /out/caddy ./cmd/caddy \
 && [ "$(/out/caddy version)" = "v${CADDY_VERSION}" ] \
 && go version -m /out/caddy > /out/sbom-go.txt \
 && awk -F'\t' '$2 == "dep" { print $3 "\t" $4 }' /out/sbom-go.txt > /out/modules.txt \
 && diff -u /expected-modules.txt /out/modules.txt \
 && printf '%s\n' \
      "name: caddy" \
      "version: ${CADDY_VERSION}" \
      "source: https://github.com/caddyserver/caddy/archive/refs/tags/v${CADDY_VERSION}.tar.gz" \
      "sha256: ${CADDY_SHA256}" \
      "checked: ${CADDY_CHECKED}" \
      "built with: Go ${GO_VERSION} (https://go.dev/dl/), Go modules as listed in sbom-go.txt" \
      > /out/source-built.txt

FROM ${UBUNTU_IMAGE}
ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get upgrade -y \
 && apt-get install -y --no-install-recommends ca-certificates \
 && rm -f /usr/bin/pebble \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /config/caddy /data/caddy /etc/caddy /srv /usr/share/licenses/togavsu \
 && dpkg-query -W -f='${Package} ${Version} ${Architecture}\n' > /usr/share/licenses/togavsu/sbom-packages.txt
COPY --from=build /out/caddy /usr/bin/caddy
COPY --from=build /out/sbom-go.txt /out/source-built.txt /usr/share/licenses/togavsu/
COPY --from=build /src/LICENSE /usr/share/licenses/togavsu/caddy-LICENSE
ENV XDG_CONFIG_HOME=/config XDG_DATA_HOME=/data
EXPOSE 80 443 443/udp
WORKDIR /srv
CMD ["caddy", "run", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile"]
