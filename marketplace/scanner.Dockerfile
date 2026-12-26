# Isolated marketplace scanner. Build from the repository root.
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS build
ARG TARGETARCH
# The official Go tarball from go.dev/dl, checked against the checksum go.dev publishes.
# BuildKit supplies TARGETARCH. The legacy amd64 builder leaves it empty.
ARG GO_VERSION=1.27.5
ENV GOTOOLCHAIN=local PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
RUN set -eu; \
    TARGETARCH="${TARGETARCH:-amd64}"; \
    case "${TARGETARCH}" in \
      amd64) go_sha=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91 ;; \
      arm64) go_sha=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb ;; \
      *) echo "unsupported scanner architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl; \
    curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz" -o /tmp/go.tar.gz; \
    printf '%s  /tmp/go.tar.gz\n' "${go_sha}" | sha256sum -c -; \
    tar -C /usr/local -xzf /tmp/go.tar.gz; \
    rm /tmp/go.tar.gz
# Trivy and crane are compiled here from their release source archives with the Go
# toolchain above. Each archive is checked against the checksum pinned below, taken from
# the tag's source archive on GitHub. One dependency of each is raised past the version
# the release pinned. To upgrade a tool, change its version and checksum together, check
# the project's security advisories, and set SOURCE_CHECKED to that day.
# https://github.com/aquasecurity/trivy/security/advisories
# https://github.com/google/go-containerregistry/security/advisories
ARG TRIVY_VERSION=0.77.0
ARG TRIVY_SOURCE_SHA256=88eea432e845c9737c1954e2169c28bf70a3d30743d3c99e4d7b13677b37612f
ARG TRIVY_X_NET_VERSION=v0.65.0
ARG CRANE_VERSION=0.22.1
ARG CRANE_SOURCE_SHA256=a52cc7d61f8b2f043b7f0be1febecead5fceb791543c4790d699440f12d6b370
ARG CRANE_COMPRESS_VERSION=v1.21.0
ARG SOURCE_CHECKED=2026-12-26
RUN set -eu; \
    trivy_url="https://github.com/aquasecurity/trivy/archive/refs/tags/v${TRIVY_VERSION}.tar.gz"; \
    crane_url="https://github.com/google/go-containerregistry/archive/refs/tags/v${CRANE_VERSION}.tar.gz"; \
    curl -fsSL "${trivy_url}" -o /tmp/trivy-src.tar.gz; \
    curl -fsSL "${crane_url}" -o /tmp/crane-src.tar.gz; \
    printf '%s  %s\n' "${TRIVY_SOURCE_SHA256}" /tmp/trivy-src.tar.gz \
       "${CRANE_SOURCE_SHA256}" /tmp/crane-src.tar.gz | sha256sum -c -; \
    mkdir -p /build/trivy /build/crane /out/licenses/trivy /out/licenses/crane; \
    tar -xzf /tmp/trivy-src.tar.gz -C /build/trivy --strip-components=1; \
    tar -xzf /tmp/crane-src.tar.gz -C /build/crane --strip-components=1; \
    export CGO_ENABLED=0 GOFLAGS=-mod=mod; \
    cd /build/crane; \
    go get "github.com/klauspost/compress@${CRANE_COMPRESS_VERSION}"; \
    go build -trimpath -buildvcs=false -ldflags="-s -w \
       -X github.com/google/go-containerregistry/cmd/crane/cmd.Version=${CRANE_VERSION} \
       -X github.com/google/go-containerregistry/pkg/v1/remote/transport.Version=${CRANE_VERSION}" \
       -o /out/crane ./cmd/crane; \
    cp LICENSE /out/licenses/crane/; \
    cd /build/trivy; \
    go get "golang.org/x/net@${TRIVY_X_NET_VERSION}"; \
    go build -trimpath -buildvcs=false \
       -ldflags="-s -w -X github.com/aquasecurity/trivy/pkg/version/app.ver=${TRIVY_VERSION}" \
       -o /out/trivy ./cmd/trivy; \
    cp LICENSE NOTICE /out/licenses/trivy/; \
    printf '%s\n' \
       'Programs in this image that Togavsu compiles from source.' \
       'Fields: name | version | source URL | source SHA-256 | build | security page | date checked' \
       "trivy | ${TRIVY_VERSION} | ${trivy_url} | ${TRIVY_SOURCE_SHA256} | Go ${GO_VERSION}, golang.org/x/net ${TRIVY_X_NET_VERSION} | https://github.com/aquasecurity/trivy/security/advisories | ${SOURCE_CHECKED}" \
       "crane | ${CRANE_VERSION} | ${crane_url} | ${CRANE_SOURCE_SHA256} | Go ${GO_VERSION}, github.com/klauspost/compress ${CRANE_COMPRESS_VERSION} | https://github.com/google/go-containerregistry/security/advisories | ${SOURCE_CHECKED}" \
       > /out/source-built.txt; \
    cd /; \
    rm -rf /build /tmp/trivy-src.tar.gz /tmp/crane-src.tar.gz
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/marketplace-scanner ./marketplace/cmd/marketplace-scanner

FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c
ARG TARGETARCH
# ClamAV comes from Ubuntu's security updates. The two packages are pinned and checked
# against the published resolute-security binary-{amd64,arm64}/Packages.xz indexes as
# well as APT's signed indexes. Nothing in Togavsu uses pebble, so the copy the base
# image ships is removed.
ARG CLAMAV_VERSION=1.5.5+dfsg-0ubuntu0.26.04.1
RUN set -eu; \
    TARGETARCH="${TARGETARCH:-amd64}"; \
    case "${TARGETARCH}" in \
      amd64) clam_sha=c44a838ec8724e7842a4af469d63c989d38fc45a9742ce70c47ad72bf68fe207; \
        fresh_sha=59d4acd183ef501b315936347b5a34649170768f70ba328b40763983568d1762 ;; \
      arm64) clam_sha=f656c065639b20756aa12caf7bd0aa1cbe5333ad80d76d2bd4078a6daf11c087; \
        fresh_sha=1c2f27548f086a9402034897bdd0fc9a13559fc191a9764b2228eceb4dd4cd9f ;; \
      *) echo "unsupported scanner architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    export DEBIAN_FRONTEND=noninteractive; \
    apt-get update; \
    apt-get upgrade -y; \
    cd /tmp; \
    apt-get download clamav="${CLAMAV_VERSION}" clamav-freshclam="${CLAMAV_VERSION}"; \
    printf '%s  %s\n' "${clam_sha}" "clamav_${CLAMAV_VERSION}_${TARGETARCH}.deb" \
       "${fresh_sha}" "clamav-freshclam_${CLAMAV_VERSION}_${TARGETARCH}.deb" | sha256sum -c -; \
    apt-get install -y --no-install-recommends ca-certificates \
       ./clamav_*.deb ./clamav-freshclam_*.deb; \
    rm /tmp/clamav_*.deb /tmp/clamav-freshclam_*.deb; \
    rm -rf /var/lib/apt/lists/*; \
    rm -f /usr/bin/pebble

RUN groupadd --gid 65532 scanner \
    && useradd --uid 65532 --gid 65532 --no-log-init --home-dir /var/lib/clamav --shell /usr/sbin/nologin scanner \
    && install -d -o 65532 -g 65532 -m 700 /var/lib/clamav /var/cache/trivy /tmp/togavsu-scanner \
    && chown -R 65532:65532 /var/lib/clamav \
    && printf '%s\n' 'DatabaseOwner scanner' 'DatabaseDirectory /var/lib/clamav' \
       'DatabaseMirror database.clamav.net' 'Foreground yes' > /etc/clamav/freshclam.conf \
    && chmod 755 /etc/clamav \
    && chmod 644 /etc/clamav/freshclam.conf
COPY --from=build /out/marketplace-scanner /out/trivy /out/crane /usr/local/bin/
COPY LICENSE NOTICE LICENSE-SUMMARY.md /usr/share/licenses/togavsu/
COPY third-party/go/ /usr/share/licenses/togavsu/third-party/go/
COPY --from=build /usr/local/go/LICENSE /usr/local/go/PATENTS /usr/share/licenses/togavsu/go/
COPY --from=build /out/licenses/ /usr/share/licenses/togavsu/
COPY --from=build /out/source-built.txt /usr/share/licenses/togavsu/source-built.txt
LABEL togavsu.role=marketplace-scanner
USER 65532:65532
EXPOSE 8091
VOLUME ["/var/lib/clamav", "/var/cache/trivy"]
ENTRYPOINT ["/usr/local/bin/marketplace-scanner"]
