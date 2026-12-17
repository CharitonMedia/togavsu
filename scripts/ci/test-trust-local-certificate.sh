#!/bin/sh
# Server mode of deploy/trust/trust-local-certificate.sh against a real Compose stack.
# The caller has Caddy running in internal mode and passes the Compose project through
# COMPOSE_PROJECT_NAME and COMPOSE_FILE, which the script's own plain `docker compose`
# calls pick up. Everything up to the trust-store write is the real script against the
# real container. Only that last step is redirected: the system folder becomes a temp
# folder, and sudo and update-ca-certificates are stand-ins, so the computer running
# this test never changes its own certificate list.
#
# 1. Internal mode: the script exits 0, and the one file it stores is the root the
#    running Caddy signs with (HTTPS to Caddy verifies against that file alone).
# 2. The same install switched to public mode, old root still in the volume: the
#    script exits 1, says so, and stores nothing.
# Caddy is left in the mode the caller started it in.
set -eu
# Linux only: on a Mac the trust script would add to the real System keychain.
[ "$(uname -s)" = Linux ] || { echo "this test runs on Linux only" >&2; exit 1; }
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
base=${1:-https://localhost}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin" "$work/store"
sed -e "s#/usr/local/share/ca-certificates#$work/store#g" "$root/deploy/trust/trust-local-certificate.sh" > "$work/trust.sh"
grep -q "$work/store" "$work/trust.sh" || { echo "the trust script no longer names the folder this test redirects" >&2; exit 1; }
printf '#!/bin/sh\nexec "$@"\n' > "$work/bin/sudo"
printf '#!/bin/sh\nexit 0\n' > "$work/bin/update-ca-certificates"
chmod +x "$work/bin/sudo" "$work/bin/update-ca-certificates"
cd "$root"
trust() { PATH="$work/bin:$PATH" sh "$work/trust.sh"; }
caddy_ready() {
  i=0
  until docker compose exec -T caddy true >/dev/null 2>&1; do
    i=$((i + 1))
    if [ "$i" -gt 60 ]; then
      echo "caddy did not come back" >&2
      return 1
    fi
    sleep 1
  done
}

caddy_ready
if ! out=$(trust 2>&1); then
  echo "internal mode: the trust script failed: $out" >&2
  exit 1
fi
count=$(find "$work/store" -type f | wc -l | tr -d ' ')
if [ "$count" != 1 ]; then
  echo "internal mode: the trust script stored $count files, want 1: $out" >&2
  exit 1
fi
stored=$(find "$work/store" -type f)
fingerprint=$(openssl x509 -in "$stored" -noout -fingerprint -sha256 | sed 's/^.*=//')
case "$out" in
  *"SHA-256 fingerprint: $fingerprint"*) ;;
  *) echo "internal mode: the script did not print the stored root's fingerprint $fingerprint: $out" >&2; exit 1 ;;
esac
# No -f: only the TLS handshake matters here, not what the core answers.
if ! curl -sS -o /dev/null --max-time 20 --cacert "$stored" --capath /dev/null "$base/"; then
  echo "internal mode: HTTPS to $base does not verify against the root the script stored" >&2
  exit 1
fi
# The same request must fail against some other root, or the check above proves nothing.
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$work/other.key" -out "$work/other.crt" -days 1 -subj "/CN=Caddy Local Authority - other" >/dev/null 2>&1
if curl -sS -o /dev/null --max-time 20 --cacert "$work/other.crt" --capath /dev/null "$base/" 2>/dev/null; then
  echo "internal mode: HTTPS to $base verified against an unrelated root" >&2
  exit 1
fi
echo "trust script, internal mode: stored the root the running Caddy signs with ($fingerprint)"

rm -f "$work/store"/*
TOGAVSU_TLS=public docker compose up -d --no-deps caddy >/dev/null 2>&1
caddy_ready
mode=$(docker compose exec -T caddy sh -c '. /etc/caddy/tls-mode.sh && printf %s "$TOGAVSU_TLS"')
if [ "$mode" != public ]; then
  echo "public mode: caddy reports mode '$mode'" >&2
  exit 1
fi
docker compose exec -T caddy test -s /data/caddy/pki/authorities/local/root.crt \
  || { echo "public mode: the old root is not in the volume, so this case tests nothing" >&2; exit 1; }
status=0
out=$(trust 2>&1) || status=$?
left=$(find "$work/store" -type f | wc -l | tr -d ' ')
docker compose up -d --no-deps caddy >/dev/null 2>&1
caddy_ready
if [ "$status" -eq 0 ] || [ "$left" != 0 ]; then
  echo "public mode: the trust script exited $status and stored $left files: $out" >&2
  exit 1
fi
case "$out" in
  *"uses a public certificate"*"Nothing was trusted."*) ;;
  *) echo "public mode: unexpected message: $out" >&2; exit 1 ;;
esac
echo "trust script, public mode with the old root still in the volume: refused, stored nothing"
