#!/bin/sh
# Sourced by the edge entrypoint; public mode leaves Caddy's default issuers alone.
case "${TOGAVSU_TLS:-auto}" in
  internal|public) ;;
  auto)
    tls_host=$(printf '%s' "${TOGAVSU_DOMAIN:-localhost}" | tr '[:upper:]' '[:lower:]')
    tls_host=${tls_host%.}
    case "$tls_host" in
      *:*|localhost|*.localhost|*.local|*.lan|*.home|*.internal|*.test|*.invalid|*.example|*.onion|*.alt|*.arpa|*.localdomain|*.corp|*.private|*.intranet)
        TOGAVSU_TLS=internal ;;
      *.*)
        case "$(printf '%s' "$tls_host" | tr -d '0-9.')" in
          '') TOGAVSU_TLS=internal ;;
          *) TOGAVSU_TLS=public ;;
        esac ;;
      *) TOGAVSU_TLS=internal ;;
    esac ;;
  *) echo 'TOGAVSU_TLS must be auto, internal or public' >&2; exit 2 ;;
esac
export TOGAVSU_TLS
