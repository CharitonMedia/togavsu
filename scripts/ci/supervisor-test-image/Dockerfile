# Supervisor test image: everything internal/supervisor and cmd/supervisor need to run for real.
# The SFTP tests start a real sshd through sudo and add a throwaway account; the path-permission
# tests need a user that is not root; the compose test drives Docker through sudo. So this image
# has sudo, openssh-server with host keys, a non-root "tester" with passwordless sudo, the Go
# toolchain with a C compiler for -race, python3 for the scripted SFTP doubles, the Docker CLI with
# compose (the engine is the host's, through its mounted socket) and the pinned Caddy the edge
# tests otherwise download. It is Ubuntu 26.04 from the QA image's pin and mirror list, the release
# of GitHub's ubuntu-latest runner. The build context is scripts/ci;
# scripts/ci/test-supervisor-container.sh builds and runs it. A CI image only: nothing ships it.
FROM golang:1.27-bookworm AS go
FROM docker:27.5.1-cli AS dockercli
FROM caddy:2.10.2-alpine AS caddy

FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c
COPY qa-image/mirrors.txt /etc/apt/togavsu-mirrors.txt
RUN printf '%s\n' 'Types: deb' 'URIs: mirror+file:/etc/apt/togavsu-mirrors.txt' \
        'Suites: resolute resolute-updates resolute-backports resolute-security' \
        'Components: main universe restricted multiverse' \
        'Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg' > /etc/apt/sources.list.d/ubuntu.sources \
    && apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        sudo openssh-server openssh-client gcc libc6-dev python3 git ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /run/sshd && chmod 0755 /run/sshd \
    && ssh-keygen -A \
    && useradd -m -s /bin/sh tester \
    && printf 'tester ALL=(ALL) NOPASSWD: ALL\n' > /etc/sudoers.d/tester \
    && chmod 0440 /etc/sudoers.d/tester \
    && runuser -u tester -- sudo -n true \
    && test -x /usr/sbin/sshd
COPY --from=go /usr/local/go /usr/local/go
COPY --from=dockercli /usr/local/bin/docker /usr/local/bin/docker
COPY --from=dockercli /usr/local/libexec/docker/cli-plugins/docker-compose /usr/local/libexec/docker/cli-plugins/docker-buildx /usr/local/libexec/docker/cli-plugins/
COPY --from=caddy /usr/bin/caddy /usr/local/bin/caddy
COPY supervisor-test-image/entrypoint.sh /usr/local/bin/supervisor-test-entrypoint
ENV PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    GOTOOLCHAIN=local GOFLAGS=-buildvcs=false GOPATH=/home/tester/go GOCACHE=/home/tester/.cache/go-build
ENTRYPOINT ["/usr/local/bin/supervisor-test-entrypoint"]
CMD ["sh", "scripts/ci/test-supervisor.sh"]
