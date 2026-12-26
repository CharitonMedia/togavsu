# Supervisor image. The product core image is deploy/core.Dockerfile. cmd/core
# accepts bootstrap configuration and does not start HTTP or migrations.
#
# Every stage is Ubuntu 26.04 at one pinned digest.

FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS distribution-check
ARG TOGAVSU_VERSION=dev
RUN --mount=type=bind,source=deploy/release,target=/release \
    if [ "$TOGAVSU_VERSION" != dev ]; then sh /release/check-distribution-hold.sh; fi

# The official Go release from go.dev/dl, pinned by version and SHA-256 per architecture.
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS go-toolchain
ARG TARGETARCH
ARG GO_VERSION=1.27.5
ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb
RUN arch="${TARGETARCH:-$(dpkg --print-architecture)}" \
    && case "$arch" in \
         amd64) sum="$GO_SHA256_AMD64" ;; \
         arm64) sum="$GO_SHA256_ARM64" ;; \
         *) echo "no pinned Go for $arch" >&2; exit 1 ;; \
       esac \
    && for i in 1 2 3 4 5; do apt-get update && break; [ "$i" -lt 5 ] || exit 1; sleep $((i * 10)); done \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl gnupg \
    && rm -rf /var/lib/apt/lists/* \
    && curl -fsSL --retry 5 --retry-all-errors -o /tmp/go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz" \
    && echo "$sum  /tmp/go.tgz" | sha256sum -c - \
    && tar -C /usr/local -xzf /tmp/go.tgz \
    && rm /tmp/go.tgz
ENV PATH=/usr/local/go/bin:$PATH GOTOOLCHAIN=local

FROM distribution-check AS supervisor-build
COPY --from=go-toolchain /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH GOTOOLCHAIN=local
WORKDIR /src
COPY cmd/supervisor ./cmd/supervisor
COPY internal/supervisor ./internal/supervisor
COPY internal/ledgerseal ./internal/ledgerseal
COPY internal/demo ./internal/demo
COPY internal/bootstrap ./internal/bootstrap
COPY internal/moduleproxy ./internal/moduleproxy
COPY internal/fieldkey ./internal/fieldkey
COPY internal/domain ./internal/domain
RUN printf 'module github.com/CharitonMedia/togavsu\n\ngo 1.27\n' > go.mod \
    && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/supervisor ./cmd/supervisor \
    && go version -m /out/supervisor > /out/sbom-go.txt

# cosign verifies the release signature before an update (PRD 6, AC-016). It is compiled
# here from the upstream release's source, pinned by version and SHA-256, with the Go
# release above; the source's own go.sum pins every dependency. The same source builds
# amd64 and arm64. third-party/cosign/README.md records the same pin.
FROM go-toolchain AS cosign-build
ARG COSIGN_VERSION=v3.1.7
ARG COSIGN_COMMIT=b885999ed48e497e2d8992e9bb89a3b69eedf687
ARG COSIGN_SOURCE_SHA256=e938433179f2aef9ae8a24cb26bdb06e75714d407795630e26122b9f97151b88
# The day the upstream security advisories were last read for this version.
ARG COSIGN_CHECKED=2026-12-25
RUN url="https://github.com/sigstore/cosign/archive/refs/tags/${COSIGN_VERSION}.tar.gz" \
    && curl -fsSL --retry 5 --retry-all-errors -o /tmp/cosign.tgz "$url" \
    && echo "$COSIGN_SOURCE_SHA256  /tmp/cosign.tgz" | sha256sum -c - \
    && mkdir -p /src/cosign /out \
    && tar -C /src/cosign --strip-components=1 -xzf /tmp/cosign.tgz \
    && rm /tmp/cosign.tgz \
    && cd /src/cosign \
    && CGO_ENABLED=0 GOFLAGS=-mod=readonly go build -trimpath \
         -ldflags "-buildid= -X sigs.k8s.io/release-utils/version.gitVersion=${COSIGN_VERSION} -X sigs.k8s.io/release-utils/version.gitCommit=${COSIGN_COMMIT} -X sigs.k8s.io/release-utils/version.gitTreeState=clean" \
         -o /out/cosign ./cmd/cosign \
    && /out/cosign version 2>&1 | grep -Eq "^GitVersion:[[:space:]]+${COSIGN_VERSION}\$" \
    && go version -m /out/cosign > /out/sbom-cosign.txt \
    && test "$(sed -n '1s/^.*: //p' /out/sbom-cosign.txt)" = "$(go env GOVERSION)" \
    && printf '%s\n' \
         '# Programs in this image that Togavsu compiles from source.' \
         '# name, version, source URL, source SHA-256, date the upstream security advisories were checked' \
         "cosign, ${COSIGN_VERSION}, ${url}, ${COSIGN_SOURCE_SHA256}, ${COSIGN_CHECKED}" > /out/source-built.txt \
    && rm -rf /src/cosign /root/go /root/.cache
# The PostgreSQL apt repository's signing key, accepted only when it is the one key with
# this fingerprint. gnupg stays in this stage.
ARG PGDG_KEY_FINGERPRINT=B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8
RUN curl -fsSL --retry 5 --retry-all-errors -o /tmp/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc \
    && found="$(gpg --show-keys --with-colons /tmp/pgdg.asc | awk -F: '$1 == "pub" { want = 1; next } want && $1 == "fpr" { print $10; want = 0 }')" \
    && test "$found" = "$PGDG_KEY_FINGERPRINT" \
    && gpg --dearmor -o /out/pgdg.gpg /tmp/pgdg.asc \
    && chmod 644 /out/pgdg.gpg

# ponytail: the supervisor image runs as root so it can use the Docker socket,
# ceiling: one root container, upgrade: a socket proxy that exposes only the
# engine calls this process makes, trigger: phase 7 release hardening.
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c
USER root
COPY --from=cosign-build /out/pgdg.gpg /usr/share/keyrings/pgdg.gpg
# The supervisor runs psql and pg_dump (postgresql-client-17, from the PostgreSQL apt
# repository for Ubuntu 26.04) and sftp (openssh-client), and reads the firm's time zone
# (tzdata). Mirrors sometimes serve an index mid-sync; each apt-get update retries the
# index fetch before giving up. /usr/bin/pebble comes with the base image and nothing
# here uses it.
RUN export DEBIAN_FRONTEND=noninteractive \
    && for i in 1 2 3 4 5; do apt-get update && break; [ "$i" -lt 5 ] || exit 1; sleep $((i * 10)); done \
    && apt-get upgrade -y \
    && apt-get install -y --no-install-recommends ca-certificates openssh-client tzdata \
    && printf '%s\n' 'Types: deb' 'URIs: https://apt.postgresql.org/pub/repos/apt' \
        'Suites: resolute-pgdg' 'Components: main' \
        'Signed-By: /usr/share/keyrings/pgdg.gpg' > /etc/apt/sources.list.d/pgdg.sources \
    && for i in 1 2 3 4 5; do apt-get update && break; [ "$i" -lt 5 ] || exit 1; sleep $((i * 10)); done \
    && apt-get install -y --no-install-recommends postgresql-client-17 \
    && rm -rf /var/lib/apt/lists/* \
    && rm -f /usr/bin/pebble \
    && command -v sftp \
    && psql --version | grep -q '^psql (PostgreSQL) 17\.' \
    && pg_dump --version | grep -q '^pg_dump (PostgreSQL) 17\.'
COPY --from=cosign-build /out/cosign /usr/local/bin/cosign
RUN cosign version >/dev/null
# The release public key (compose.yaml COSIGN_KEY). The private key is kept off GitHub;
# release signatures are made there and are not in the public transparency log.
COPY deploy/release/cosign.pub /usr/share/togavsu/cosign.pub
RUN chmod 644 /usr/share/togavsu/cosign.pub
# Shared mail outbox (CORE-05): compose.yaml core runs as CoreUID/CoreGID (65532).
# A fresh named volume inherits this directory's owner/mode so the core can Take
# notices the root supervisor writes; runtime Chown in wire() covers existing volumes.
RUN install -d -o 65532 -g 65532 -m 0770 /var/lib/togavsu-mail \
    && test "$(stat -c '%u:%g %a' /var/lib/togavsu-mail)" = "65532:65532 770"
COPY --from=supervisor-build /out/supervisor /usr/local/bin/supervisor
COPY --from=supervisor-build /out/sbom-go.txt /usr/share/licenses/togavsu/sbom-go.txt
COPY LICENSE NOTICE LICENSE-SUMMARY.md /usr/share/licenses/togavsu/
COPY third-party/cosign/ /usr/share/licenses/togavsu/third-party/cosign/
COPY --from=cosign-build /out/sbom-cosign.txt /usr/share/licenses/togavsu/third-party/cosign/sbom-go.txt
COPY --from=cosign-build /out/source-built.txt /usr/share/licenses/togavsu/source-built.txt
COPY third-party/SOURCE-OFFER.md /usr/share/licenses/togavsu/third-party/SOURCE-OFFER.md
COPY --from=supervisor-build /usr/local/go/LICENSE /usr/local/go/PATENTS /usr/share/licenses/togavsu/go/
RUN dpkg-query -W -f='${binary:Package}\t${Version}\t${Architecture}\t${source:Package}\t${source:Version}\n' > /usr/share/licenses/togavsu/sbom-packages.txt
ENTRYPOINT ["/usr/local/bin/supervisor"]
CMD ["serve"]
