# Marketplace service image (PRD 10.6). Deployed separately from the firm's Compose
# stack: docker build -f marketplace/Dockerfile -t togavsu-marketplace .
# Mount a config file at /etc/togavsu-marketplace/config.json (see config.example.json),
# the operator token as the Docker secret marketplace_operator_token, and a volume at
# /var/lib/togavsu-marketplace for listings and packages.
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
      *) echo "unsupported marketplace architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl; \
    curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz" -o /tmp/go.tar.gz; \
    printf '%s  /tmp/go.tar.gz\n' "${go_sha}" | sha256sum -c -; \
    tar -C /usr/local -xzf /tmp/go.tar.gz; \
    rm /tmp/go.tar.gz
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/marketplace ./marketplace/cmd/marketplace

FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c
# Nothing in Togavsu uses pebble, so the copy the base image ships is removed.
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get upgrade -y \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && rm -f /usr/bin/pebble \
    && install -d -o 65532 -g 65532 -m 700 /var/lib/togavsu-marketplace
COPY --from=build /out/marketplace /usr/local/bin/marketplace
COPY marketplace/config.example.json /etc/togavsu-marketplace/config.json
COPY LICENSE NOTICE LICENSE-SUMMARY.md /usr/share/licenses/togavsu/
COPY third-party/go/ /usr/share/licenses/togavsu/third-party/go/
COPY --from=build /usr/local/go/LICENSE /usr/local/go/PATENTS /usr/share/licenses/togavsu/go/
LABEL togavsu.role=marketplace
USER 65532:65532
EXPOSE 8090
VOLUME ["/var/lib/togavsu-marketplace"]
ENTRYPOINT ["/usr/local/bin/marketplace"]
CMD ["-config", "/etc/togavsu-marketplace/config.json"]
