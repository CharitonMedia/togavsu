# Matter Clock sample module image. Test scaffolding; not part of the release.
# Build from the repository root: docker build -f examples/matter-clock/Dockerfile .
#
# The build stage is Ubuntu 26.04 with the official Go tarball, checksum pinned. The
# final image starts from nothing and holds only the CA certificates, the time zone
# data, an empty /tmp and the module binary.
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS build
ARG TARGETARCH
ARG GO_VERSION=1.27.5
ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && arch="${TARGETARCH:-$(dpkg --print-architecture)}" \
    && case "$arch" in \
         amd64) sum="$GO_SHA256_AMD64" ;; \
         arm64) sum="$GO_SHA256_ARM64" ;; \
         *) echo "no Go checksum for architecture $arch" >&2; exit 1 ;; \
       esac \
    && curl -fsSLo /tmp/go.tar.gz "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz" \
    && echo "$sum  /tmp/go.tar.gz" | sha256sum -c - \
    && tar -C /usr/local -xzf /tmp/go.tar.gz \
    && rm /tmp/go.tar.gz
ENV PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/matter-clock ./examples/matter-clock/cmd/matter-clock \
    && mkdir -p /out/root \
    && mkdir -m 1777 /out/root/tmp

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /usr/share/zoneinfo /usr/share/zoneinfo
# /tmp arrives as a folder inside the copied tree, which keeps its mode, sticky bit included.
COPY --from=build /out/root/ /
COPY --from=build /out/matter-clock /matter-clock
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/matter-clock", "serve"]
