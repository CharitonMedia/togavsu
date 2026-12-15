#!/bin/sh
# Trusts this Togavsu install's local certificate on a Linux computer, so the browser
# stops warning. Only needed when Togavsu runs on localhost, an IP address or a private
# name such as "desk" or "togavsu.lan", or when .env sets TOGAVSU_TLS=internal. A public
# domain otherwise gets a public certificate and needs none of this.
#
# Run it as root:
#   On the computer that runs Togavsu, in the Togavsu folder (the one with compose.yaml):
#     sudo sh deploy/trust/trust-local-certificate.sh
#   On a staff computer, with the address staff type and the SHA-256 fingerprint the
#   first run printed:
#     sudo sh trust-local-certificate.sh desk AB:CD:...
#
# A staff computer downloads the certificate over plain HTTP, which anyone on the
# network could tamper with, so it trusts nothing until the fingerprint matches. Run
# without the fingerprint, it only prints what it downloaded.
#
# This adds the certificate to the system's list (Debian, Ubuntu, Fedora, RHEL and the
# like). Chrome and Firefox on Linux can keep a list of their own; see the help topic
# trust-local-certificate if they still warn.
set -eu
fail() { echo "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || fail "Run this as root (sudo). Trusting a certificate for every user on this computer needs it."
command -v openssl >/dev/null 2>&1 || fail "This needs openssl. Install it and run this again."
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
file=$work/togavsu-local-root.crt
if [ $# -eq 0 ]; then
  [ -f compose.yaml ] || fail "Run this in the Togavsu folder (the one with compose.yaml), or give the address staff type: sh $0 desk"
  # Ask the running Caddy which certificate it uses, with the same script its
  # entrypoint ran. An install switched to public mode keeps its old root in the data
  # volume; never trust that one.
  mode=$(docker compose exec -T caddy sh -c '. /etc/caddy/tls-mode.sh && printf %s $TOGAVSU_TLS' 2>/dev/null) \
    || fail "Could not ask Togavsu which certificate it uses. Check that it is running (docker compose ps)."
  case "$mode" in
    internal) ;;
    public) fail "Togavsu uses a public certificate, which browsers already trust. Nothing was trusted." ;;
    *) fail "Could not tell which certificate Togavsu uses (got: $mode). Nothing was trusted." ;;
  esac
  docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$file" >/dev/null 2>&1 \
    || fail "Could not copy the certificate out of Togavsu. Check that it is running (docker compose ps) and that it uses a local certificate."
else
  host=$(printf '%s' "$1" | sed -e 's#^https\{0,1\}://##' -e 's#/.*$##')
  expected=$(printf '%s' "${2:-}" | tr -d ': ' | tr 'a-f' 'A-F')
  # Plain HTTP: this computer doesn't trust the HTTPS certificate yet. The fingerprint
  # check below is what proves it's the right one.
  if command -v curl >/dev/null 2>&1; then
    curl -fsS -o "$file" "http://$host/togavsu-local-root.crt" || fail "Could not download http://$host/togavsu-local-root.crt"
  else
    wget -q -O "$file" "http://$host/togavsu-local-root.crt" || fail "Could not download http://$host/togavsu-local-root.crt"
  fi
fi
# One plain PEM certificate block and nothing else that openssl could read, such as
# a TRUSTED CERTIFICATE block.
[ "$(grep -c -e '-----BEGIN' "$file")" = 1 ] \
  && [ "$(tr -d '\r' < "$file" | grep -c -x -e '-----BEGIN CERTIFICATE-----')" = 1 ] \
  || fail "What came back is not exactly one certificate. Togavsu may be using a public certificate, which needs no trust step. Nothing was trusted."
# Re-encode the one certificate and trust only that, never the file as it came:
# update-ca-certificates copies the whole file, including anything else in it.
checked=$work/checked.crt
openssl x509 -inform PEM -in "$file" -out "$checked" 2>/dev/null \
  || fail "What came back is not a certificate. Togavsu may be using a public certificate, which needs no trust step."
file=$checked
subject=$(openssl x509 -in "$file" -noout -subject -nameopt RFC2253)
issuer=$(openssl x509 -in "$file" -noout -issuer -nameopt RFC2253)
case "$subject" in
  "subject=CN=Caddy Local Authority"*) ;;
  *) fail "That is not a Togavsu local root certificate: $subject" ;;
esac
[ "${subject#subject=}" = "${issuer#issuer=}" ] || fail "That is not a root certificate: $subject"
fingerprint=$(openssl x509 -in "$file" -noout -fingerprint -sha256 | sed 's/^.*=//')
thumbprint=$(openssl x509 -in "$file" -noout -fingerprint -sha1 | sed -e 's/^.*=//' -e 's/://g')
until=$(openssl x509 -in "$file" -noout -enddate | sed 's/^notAfter=//')
# Named by fingerprint: a computer that uses two Togavsu installs keeps both roots.
name=togavsu-local-root-$(printf '%s' "$fingerprint" | tr -d ':' | cut -c1-16 | tr 'A-F' 'a-f').crt
if [ $# -gt 0 ]; then
  if [ -z "$expected" ]; then
    echo "Downloaded: ${subject#subject=}, SHA-256 fingerprint $fingerprint"
    fail "Nothing trusted yet. Run this again with the fingerprint printed on the computer that runs Togavsu: sudo sh $0 $1 <fingerprint>"
  fi
  [ "$(printf '%s' "$fingerprint" | tr -d ':')" = "$expected" ] \
    || fail "The certificate from $host has fingerprint $fingerprint, not the one you gave. Nothing was trusted. Check the address and the fingerprint."
fi
if [ -d /usr/local/share/ca-certificates ] && command -v update-ca-certificates >/dev/null 2>&1; then
  install -m 0644 "$file" /usr/local/share/ca-certificates/$name
  update-ca-certificates >/dev/null
elif [ -d /etc/pki/ca-trust/source/anchors ] && command -v update-ca-trust >/dev/null 2>&1; then
  install -m 0644 "$file" /etc/pki/ca-trust/source/anchors/$name
  update-ca-trust extract
else
  # Keep the certificate already checked above: downloading it again would skip the
  # fingerprint check. It goes in a new folder of its own, never a fixed name in the
  # current folder, which someone else could have planted a link at.
  # Once the file is in place, open the folder for reading so the staff member's
  # browser, which doesn't run as root, can import it. Only root can change either.
  # /tmp, not $TMPDIR: every user can reach /tmp, and root's TMPDIR may not be.
  keep=$(mktemp -d /tmp/togavsu-trust.XXXXXX) && cp "$file" "$keep/$name" \
    && chmod 0644 "$keep/$name" && chmod 0755 "$keep" \
    || fail "This computer has neither update-ca-certificates nor update-ca-trust, and the checked certificate could not be saved. Nothing was trusted."
  fail "This computer has neither update-ca-certificates nor update-ca-trust. The checked certificate is saved as $keep/$name, with SHA-256 fingerprint $fingerprint and SHA-1 thumbprint (shown by the Windows certificate window) $thumbprint. Add that file to this computer's certificate list by hand; don't download it again."
fi
echo "This computer now trusts the Togavsu certificate. Close and reopen the browser."
echo "Certificate: ${subject#subject=}, good until $until"
echo "SHA-256 fingerprint: $fingerprint"
echo "SHA-1 thumbprint (shown by the Windows certificate window): $thumbprint"
