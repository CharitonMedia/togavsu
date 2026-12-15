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

require_disposable_matter_clock() {
  installed=$("$1" ps -aq --filter label=togavsu.module=matter-clock) || return 1
  if [ -n "$installed" ] || "$1" container inspect togavsu-mod-matter-clock >/dev/null 2>&1; then
    echo "Release acceptance requires an engine without an existing Matter Clock container" >&2
    return 1
  fi
}
