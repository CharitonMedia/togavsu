# Isolated marketplace scanner. Build from the repository root.
FROM golang:1.27-bookworm AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/marketplace-scanner ./marketplace/cmd/marketplace-scanner

FROM debian:bookworm-slim
ARG TARGETARCH
# BuildKit supplies TARGETARCH. The legacy amd64 builder leaves it empty.
# Debian packages are pinned and checked against the published bookworm-security
# binary-{amd64,arm64}/Packages.xz indexes as well as APT's signed indexes.
ARG CLAMAV_VERSION=1.4.6+dfsg-0+deb12u1
RUN set -eu; \
    TARGETARCH="${TARGETARCH:-amd64}"; \
    case "${TARGETARCH}" in \
      amd64) clam_sha=4991ede8159aee7947b66b0ba300c8198f6069e6609fbd7c5c220afb19a39974; \
        fresh_sha=f31fa7d57ed3c23c7c2d86295f58268d9a4df8566466178dfa3640fc16b3b808 ;; \
      arm64) clam_sha=c7651f73ea31bee753e9f944ac914e3db8d40dfa7581e79b89002e38c2fc703a; \
        fresh_sha=fd21a9ecf09c493e540722fd09c31eb06bfb593df747b1011d5c8314cf7183d9 ;; \
      *) echo "unsupported scanner architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    apt-get update; \
    cd /tmp; \
    apt-get download clamav="${CLAMAV_VERSION}" clamav-freshclam="${CLAMAV_VERSION}"; \
    printf '%s  %s\n' "${clam_sha}" "clamav_${CLAMAV_VERSION}_${TARGETARCH}.deb" \
       "${fresh_sha}" "clamav-freshclam_${CLAMAV_VERSION}_${TARGETARCH}.deb" | sha256sum -c -; \
    apt-get install -y --no-install-recommends ca-certificates curl \
       ./clamav_*.deb ./clamav-freshclam_*.deb; \
    rm /tmp/clamav_*.deb /tmp/clamav-freshclam_*.deb; \
    rm -rf /var/lib/apt/lists/*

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
