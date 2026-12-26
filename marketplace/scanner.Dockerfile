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
    apt-get install -y --no-install-recommends ca-certificates curl \
       ./clamav_*.deb ./clamav-freshclam_*.deb; \
    rm /tmp/clamav_*.deb /tmp/clamav-freshclam_*.deb; \
    rm -rf /var/lib/apt/lists/*; \
    rm -f /usr/bin/pebble

# Published release checksum lists, fetched and checked when updating these pins:
# https://github.com/aquasecurity/trivy/releases/download/v0.77.0/trivy_0.77.0_checksums.txt
# https://github.com/google/go-containerregistry/releases/download/v0.22.1/checksums.txt
RUN set -eu; \
    TARGETARCH="${TARGETARCH:-amd64}"; \
    case "${TARGETARCH}" in \
      amd64) trivy_arch=64bit; crane_arch=x86_64; \
        trivy_sha=c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6; \
        crane_sha=0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0 ;; \
      arm64) trivy_arch=ARM64; crane_arch=arm64; \
        trivy_sha=fd74c0251b136a68532f1cdbe38c3a52c2da1b4f11b0b81f643babfbc36ca595; \
        crane_sha=898c0cff975f898a33e8c4580bdafb0e7c02c7faa33374e946762f97c4ab7110 ;; \
      *) echo "unsupported scanner architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://github.com/aquasecurity/trivy/releases/download/v0.77.0/trivy_0.77.0_Linux-${trivy_arch}.tar.gz" -o /tmp/trivy.tar.gz; \
    printf '%s  /tmp/trivy.tar.gz\n' "${trivy_sha}" | sha256sum -c -; \
    tar -xzf /tmp/trivy.tar.gz -C /usr/local/bin trivy; \
    curl -fsSL "https://github.com/google/go-containerregistry/releases/download/v0.22.1/go-containerregistry_Linux_${crane_arch}.tar.gz" -o /tmp/crane.tar.gz; \
    printf '%s  /tmp/crane.tar.gz\n' "${crane_sha}" | sha256sum -c -; \
    tar -xzf /tmp/crane.tar.gz -C /usr/local/bin crane; \
    rm /tmp/trivy.tar.gz /tmp/crane.tar.gz; \
    apt-get purge -y --auto-remove curl

RUN groupadd --gid 65532 scanner \
    && useradd --uid 65532 --gid 65532 --no-log-init --home-dir /var/lib/clamav --shell /usr/sbin/nologin scanner \
    && install -d -o 65532 -g 65532 -m 700 /var/lib/clamav /var/cache/trivy /tmp/togavsu-scanner \
    && chown -R 65532:65532 /var/lib/clamav \
    && printf '%s\n' 'DatabaseOwner scanner' 'DatabaseDirectory /var/lib/clamav' \
       'DatabaseMirror database.clamav.net' 'Foreground yes' > /etc/clamav/freshclam.conf \
    && chmod 755 /etc/clamav \
    && chmod 644 /etc/clamav/freshclam.conf
COPY --from=build /out/marketplace-scanner /usr/local/bin/marketplace-scanner
COPY LICENSE NOTICE LICENSE-SUMMARY.md /usr/share/licenses/togavsu/
COPY third-party/go/ /usr/share/licenses/togavsu/third-party/go/
COPY --from=build /usr/local/go/LICENSE /usr/local/go/PATENTS /usr/share/licenses/togavsu/go/
LABEL togavsu.role=marketplace-scanner
USER 65532:65532
EXPOSE 8091
VOLUME ["/var/lib/clamav", "/var/cache/trivy"]
ENTRYPOINT ["/usr/local/bin/marketplace-scanner"]
