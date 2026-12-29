# The core image plus the Go toolchain, Chrome, puppeteer-core and playwright-core, so the phase 4
# cases run against the image's own wordcraft-cli, browser editor build and pinned
# Tesseract (scripts/ci/test-core-image-cases.sh). A CI image only: nothing ships it.
#
# Go is the official tarball on Ubuntu 26.04, as in deploy/core.Dockerfile. The browser
# is Chrome for Testing, checksum pinned and installed at /usr/bin/chromium, the path
# the cases use: Ubuntu's own chromium package is a snap, which does not run in a
# container build. Chrome for Testing publishes Linux builds for amd64 only.
ARG CORE_IMAGE=togavsu-core:local
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS go
ARG TARGETARCH
ARG GO_VERSION=1.27.5
ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb
ARG CHROME_VERSION=159.0.8154.112
ARG CHROME_SHA256=6b10f4a9d82f26bff4c2ad4884f3ff955245de7cd8c9ec0745eee485fdd2f4eb
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl unzip \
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
    && rm /tmp/go.tar.gz \
    && test "$arch" = amd64 || { echo "Chrome for Testing has no Linux build for $arch" >&2; exit 1; } \
    && curl -fsSLo /tmp/chrome.zip "https://storage.googleapis.com/chrome-for-testing-public/${CHROME_VERSION}/linux64/chrome-linux64.zip" \
    && echo "$CHROME_SHA256  /tmp/chrome.zip" | sha256sum -c - \
    && unzip -q /tmp/chrome.zip -d /opt \
    && rm /tmp/chrome.zip \
    && test -x /opt/chrome-linux64/chrome

FROM ${CORE_IMAGE}
USER root
ARG PUPPETEER_CORE_VERSION=23.11.1
ARG PLAYWRIGHT_CORE_VERSION=1.66.1
COPY --from=go /opt/chrome-linux64 /opt/chrome-linux64
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends nodejs npm fonts-dejavu-core \
       libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libcairo2 libcups2t64 libdbus-1-3 libexpat1 \
       libfontconfig1 libgbm1 libglib2.0-0t64 libnspr4 libnss3 libpango-1.0-0 libx11-6 libxcb1 \
       libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxrandr2 \
    && rm -rf /var/lib/apt/lists/* \
    && ln -s /opt/chrome-linux64/chrome /usr/bin/chromium \
    && if ldd /opt/chrome-linux64/chrome | grep -F "not found"; then exit 1; fi \
    && chromium --version \
    && npm install --prefix /opt/e2e --no-audit --no-fund "puppeteer-core@$PUPPETEER_CORE_VERSION" \
       "playwright-core@$PLAYWRIGHT_CORE_VERSION"
COPY --from=go /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    GOTOOLCHAIN=local GOFLAGS=-buildvcs=false CGO_ENABLED=0 HOME=/tmp \
    GOPATH=/tmp/go GOCACHE=/tmp/gocache
ENTRYPOINT []
