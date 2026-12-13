#!/bin/sh
# Guard the superuser URL; core loads installed application secrets itself.
set -eu
secrets=${TOGAVSU_SECRETS_DIR:-/appsecrets}
bin=${CORE_BIN:-/usr/local/bin/core}

# Bootstrap reads the installed files in Go, including docker compose exec calls.
read_trim() {
  tr -d ' \t\n\r' < "$1"
}

# "core migrate" and "core migrate-down" seal the append-only tables with the superuser
# (core.MigrateSealed, core.RevertSealed) and fail without it. Only their one-shots
# mount the admin volume; a serving core that can read the superuser URL anywhere
# refuses to start (PRD section 6).
admin=${TOGAVSU_ADMIN_SECRETS_DIR:-/adminsecrets}
unset TOGAVSU_ADMIN_DATABASE_URL
case "${1:-}" in
  migrate | migrate-down)
    if [ ! -r "$admin/admin_database_url" ]; then
      echo "core entrypoint: $1 needs $admin/admin_database_url to seal the ledgers" >&2
      exit 2
    fi
    TOGAVSU_ADMIN_DATABASE_URL=$(read_trim "$admin/admin_database_url")
    export TOGAVSU_ADMIN_DATABASE_URL
    ;;
  check | healthcheck) ;;
  *)
    for f in "$admin/admin_database_url" "$secrets/admin_database_url"; do
      if [ -e "$f" ]; then
        echo "core entrypoint: refusing to serve: the superuser url $f is visible to the serving core" >&2
        exit 2
      fi
    done
    ;;
esac
exec "$bin" "$@"
