# Resolve the Unix socket selected by the Docker CLI. A named context takes
# precedence over DOCKER_HOST.
local_docker_socket() {
  if [ -n "${DOCKER_CONTEXT:-}" ]; then
    endpoint=$("$1" context inspect --format '{{.Endpoints.docker.Host}}' "$DOCKER_CONTEXT") || return 1
  elif [ -n "${DOCKER_HOST:-}" ]; then
    endpoint=$DOCKER_HOST
  else
    endpoint=$("$1" context inspect --format '{{.Endpoints.docker.Host}}') || return 1
  fi
  case "$endpoint" in
    unix:///*)
      path=${endpoint#unix://}
      if [ -S "$path" ]; then
        printf '%s\n' "$path"
        return 0
      fi
      ;;
  esac
  echo "Release acceptance requires a reachable local Docker Unix socket" >&2
  return 1
}

verify_mounted_docker_socket() {
  expected_engine=$("$1" info --format '{{.ID}}') || return 1
  mounted_engine=$("$1" run --rm --network none --entrypoint docker \
    --mount "type=bind,source=$2,target=/var/run/docker.sock,readonly" docker:27.5.1-cli \
    --host unix:///var/run/docker.sock info --format '{{.ID}}') || return 1
  if [ -z "$expected_engine" ] || [ "$expected_engine" != "$mounted_engine" ]; then
    echo "The mounted Docker socket does not reach the selected engine" >&2
    return 1
  fi
}

require_disposable_matter_clock() {
  installed=$("$1" ps -aq --filter label=togavsu.module=matter-clock) || return 1
  if [ -n "$installed" ] || "$1" container inspect togavsu-mod-matter-clock >/dev/null 2>&1; then
    echo "Release acceptance requires an engine without an existing Matter Clock container" >&2
    return 1
  fi
}

# Docker reserves container names atomically on the selected daemon. The lock
# container stays stopped, and its returned ID identifies the fixture to remove.
reserve_matter_clock() {
  require_disposable_matter_clock "$1" || return 1
  if ! reservation=$("$1" create --name togavsu-release-matter-clock-lock --network none busybox:1.36 true); then
    echo "Could not reserve the Docker engine for a Matter Clock acceptance check" >&2
    return 1
  fi
  if ! require_disposable_matter_clock "$1"; then
    "$1" rm "$reservation" >/dev/null
    return 1
  fi
  printf '%s\n' "$reservation"
}
