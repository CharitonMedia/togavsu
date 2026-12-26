# The togavsu-postgres image: PostgreSQL 17 on Ubuntu 26.04. compose.yaml runs it as the
# database (postgres) and as the two one-shots that need its tools (bootstrap, dbinit).
# Build from the repository root: docker build -f deploy/postgres/Dockerfile .
#
# PostgreSQL comes from the PostgreSQL project's apt repository for Ubuntu 26.04
# (resolute-pgdg). The repository's signing key is fetched in a throwaway stage and
# accepted only if its fingerprint matches the one pinned here, so gnupg and curl never
# reach the shipped image.

FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS pgdg-key
# PostgreSQL Debian Repository signing key, https://www.postgresql.org/media/keys/ACCC4CF8.asc
ARG PGDG_KEY_FINGERPRINT=B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8
RUN set -eu; \
    for i in 1 2 3 4 5; do apt-get update && break; [ "$i" -lt 5 ] || exit 1; sleep $((i * 10)); done; \
    apt-get install -y --no-install-recommends ca-certificates curl gnupg; \
    curl -fsSL -o /tmp/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc; \
    found=$(gpg --batch --show-keys --with-colons --fingerprint /tmp/pgdg.asc \
      | awk -F: '$1 == "pub" { primary = 1 } primary && $1 == "fpr" { print $10; primary = 0 }'); \
    if [ "$found" != "$PGDG_KEY_FINGERPRINT" ]; then \
      echo "PostgreSQL apt key fingerprint is '$found', expected $PGDG_KEY_FINGERPRINT" >&2; exit 1; \
    fi; \
    mkdir /out; \
    gpg --batch --dearmor -o /out/pgdg.gpg /tmp/pgdg.asc; \
    chmod 644 /out/pgdg.gpg

FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c
ENV LANG=en_US.utf8 \
    PG_MAJOR=17 \
    PATH=/usr/lib/postgresql/17/bin:$PATH \
    PGDATA=/var/lib/postgresql/data
COPY --from=pgdg-key /out/pgdg.gpg /usr/share/keyrings/pgdg.gpg
# The postgres user and group are 999:999 before the package can pick other numbers:
# deploy/bootstrap/bootstrap-secrets.sh gives group 999 read access to the database
# password files.
RUN set -eu; \
    groupadd -r -g 999 postgres; \
    useradd -r -u 999 -g postgres -d /var/lib/postgresql -s /bin/bash postgres; \
    install -d -o postgres -g postgres -m 1777 /var/lib/postgresql; \
    export DEBIAN_FRONTEND=noninteractive; \
    for i in 1 2 3 4 5; do apt-get update && break; [ "$i" -lt 5 ] || exit 1; sleep $((i * 10)); done; \
    apt-get upgrade -y; \
    apt-get install -y --no-install-recommends ca-certificates locales tzdata; \
    localedef -i en_US -c -f UTF-8 en_US.UTF-8; \
    locale -a | grep -qix 'en_US.utf8'; \
    printf '%s\n' 'Types: deb' 'URIs: https://apt.postgresql.org/pub/repos/apt' 'Suites: resolute-pgdg' \
      'Components: main' 'Signed-By: /usr/share/keyrings/pgdg.gpg' > /etc/apt/sources.list.d/pgdg.sources; \
    for i in 1 2 3 4 5; do apt-get update && break; [ "$i" -lt 5 ] || exit 1; sleep $((i * 10)); done; \
    # No default cluster: the entrypoint runs initdb in PGDATA on a first start.
    apt-get install -y --no-install-recommends postgresql-common; \
    sed -ri 's/#(create_main_cluster) .*$/\1 = false/' /etc/postgresql-common/createcluster.conf; \
    grep -qx 'create_main_cluster = false' /etc/postgresql-common/createcluster.conf; \
    apt-get install -y --no-install-recommends postgresql-17; \
    dpkg-query -W -f='${Version}\n' postgresql-17 | grep -q pgdg; \
    postgres --version | grep -Eq '^postgres \(PostgreSQL\) 17\.'; \
    # Listen on every address inside the container; compose.yaml publishes no port.
    sed -ri "s!^#?(listen_addresses)\s*=\s*\S+.*!\1 = '*'!" /usr/share/postgresql/17/postgresql.conf.sample; \
    grep -q "^listen_addresses = '\*'" /usr/share/postgresql/17/postgresql.conf.sample; \
    install -d -o postgres -g postgres -m 3777 /var/run/postgresql; \
    install -d -o postgres -g postgres -m 1777 "$PGDATA"; \
    install -d -m 755 /docker-entrypoint-initdb.d; \
    # Nothing in Togavsu uses pebble.
    rm -f /usr/bin/pebble; \
    rm -rf /var/lib/apt/lists/*; \
    test "$(id -u postgres):$(id -g postgres)" = 999:999; \
    command -v setpriv pg_isready psql initdb pg_ctl > /dev/null
COPY --chmod=755 deploy/postgres/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
COPY LICENSE NOTICE LICENSE-SUMMARY.md /usr/share/licenses/togavsu/
COPY third-party/SOURCE-OFFER.md /usr/share/licenses/togavsu/third-party/SOURCE-OFFER.md
# The entrypoint is adapted from the Docker Official Image for PostgreSQL (MIT).
COPY deploy/postgres/LICENSE.docker-entrypoint /usr/share/licenses/togavsu/third-party/docker-postgres/LICENSE
COPY deploy/postgres/AUTHORS.docker-entrypoint /usr/share/licenses/togavsu/third-party/docker-postgres/AUTHORS
RUN dpkg-query -W -f='${binary:Package}\t${Version}\t${Architecture}\t${source:Package}\t${source:Version}\n' > /usr/share/licenses/togavsu/sbom-packages.txt
VOLUME /var/lib/postgresql/data
# A fast shutdown: PostgreSQL ends its sessions and stops cleanly.
STOPSIGNAL SIGINT
EXPOSE 5432
ENTRYPOINT ["docker-entrypoint.sh"]
CMD ["postgres"]
