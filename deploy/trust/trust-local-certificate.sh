#!/bin/sh
# Trusts this Togavsu install's local certificate on a Mac or a Linux computer, so the
# browser stops warning. Only needed when Togavsu runs on localhost, an IP address or a private
# name such as "desk" or "togavsu.lan", or when .env sets TOGAVSU_TLS=internal. A public
# domain otherwise gets a public certificate and needs none of this.
#
#   On the computer that runs Togavsu, in the Togavsu folder (the one with compose.yaml),
#   run it the way you run docker compose there: without sudo if you start Togavsu
#   without it. It asks Docker as that user, so it reaches the same Togavsu, and uses
#   sudo itself only to add the certificate, which can ask for your password:
#     sh deploy/trust/trust-local-certificate.sh
#   On a staff computer, as root, with the address staff type and the SHA-256
#   fingerprint the first run printed:
#     sudo sh trust-local-certificate.sh desk AB:CD:...
#
# A staff computer downloads the certificate over plain HTTP, which anyone on the
# network could tamper with, so it trusts nothing until the fingerprint matches. Run
# without the fingerprint, it only prints what it downloaded.
#
# This adds the certificate to the system's list: the System keychain on a Mac, or the
# system certificates on Debian, Ubuntu, Fedora, RHEL and the like. On a Mac, macOS can
# ask for an administrator password in a window; allow it. Firefox, and Chrome on Linux,
# can keep a list of their own; see the help topic trust-local-certificate if they
# still warn.
set -eu
fail() { echo "$*" >&2; exit 1; }
# Adding a certificate for every user needs root. On the computer that runs Togavsu,
# only that step runs as root: docker compose run as root could reach another Docker
# context or project than the one that started Togavsu.
if [ "$(id -u)" = 0 ]; then
  as_root() { "$@"; }
elif [ $# -eq 0 ] && command -v sudo >/dev/null 2>&1; then
  as_root() { sudo "$@"; }
elif [ $# -eq 0 ]; then
  fail "Adding the certificate needs root, and this computer has no sudo. Run this as root, from the account that starts Togavsu."
else
  fail "Run this as root (sudo). Trusting a certificate for every user on this computer needs it."
fi
command -v openssl >/dev/null 2>&1 || fail "This needs openssl. Install it and run this again."
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
file=$work/togavsu-local-root.crt
if [ $# -eq 0 ]; then
  [ -f compose.yaml ] || fail "Run this in the Togavsu folder (the one with compose.yaml), or give the address staff type: sh $0 desk"
  # Ask the running Caddy which certificate it uses, with the same script its
  # entrypoint ran. An install switched to public mode keeps its old root in the data
  # volume; never trust that one. The same command stages the root in that
  # container's own /tmp only when it answers internal, and the copy takes it from
  # there: a Caddy replaced in between has no staged file, so the copy fails rather
  # than reading a container that was never asked.
  ask='rm -f /tmp/togavsu-local-root.crt && . /etc/caddy/tls-mode.sh && printf %s $TOGAVSU_TLS && test $TOGAVSU_TLS = internal && cp /data/caddy/pki/authorities/local/root.crt /tmp/togavsu-local-root.crt'
  asked=0
  mode=$(docker compose exec -T caddy sh -c "$ask" 2>/dev/null) || asked=$?
  case "$mode" in
    internal) [ "$asked" = 0 ] || fail "Could not copy the certificate out of Togavsu. Nothing was trusted." ;;
    public) fail "Togavsu uses a public certificate, which browsers already trust. Nothing was trusted." ;;
    '') fail "Could not ask Togavsu which certificate it uses. Check that it is running (docker compose ps)." ;;
    *) fail "Could not tell which certificate Togavsu uses (got: $mode). Nothing was trusted." ;;
  esac
  docker compose cp caddy:/tmp/togavsu-local-root.crt "$file" >/dev/null 2>&1 \
    || fail "Could not copy the certificate out of Togavsu. Check that it is running (docker compose ps), then run this again. Nothing was trusted."
else
  host=$(printf '%s' "$1" | sed -e 's#^https\{0,1\}://##' -e 's#/.*$##')
  expected=$(printf '%s' "${2:-}" | tr -d ': ' | tr 'a-f' 'A-F')
  # Plain HTTP: this computer doesn't trust the HTTPS certificate yet. The fingerprint
  # check below is what proves it's the right one. A root is about 1 KB: stop after
  # 30 seconds, and keep at most 64 KB plus one byte, so an oversized answer is
  # refused instead of filling the disk.
  url="http://$host/togavsu-local-root.crt"
  # wget's -T limits each wait, not the whole download, so wget needs timeout too.
  if command -v curl >/dev/null 2>&1; then
    get() { curl -fs --max-time 30 "$url"; }
  elif command -v wget >/dev/null 2>&1 && command -v timeout >/dev/null 2>&1; then
    get() { timeout 30 wget -q -T 30 -O - "$url"; }
  else
    fail "This needs curl, or wget and timeout, to download the certificate. Install curl and run this again."
  fi
  { get || echo failed > "$work/download-failed"; } | head -c 65537 > "$file"
  # macOS's wc pads the count with spaces.
  [ "$(wc -c < "$file" | tr -d ' ')" -le 65536 ] || fail "What came back from $url is far too big for a certificate. Nothing was trusted."
  [ ! -e "$work/download-failed" ] || fail "Could not download $url"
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
# macOS's LibreSSL can put a space after "subject="; drop the label either way.
subject=$(openssl x509 -in "$file" -noout -subject -nameopt RFC2253 | sed 's/^subject= *//')
issuer=$(openssl x509 -in "$file" -noout -issuer -nameopt RFC2253 | sed 's/^issuer= *//')
case "$subject" in
  "CN=Caddy Local Authority"*) ;;
  *) fail "That is not a Togavsu local root certificate: $subject" ;;
esac
[ "$subject" = "$issuer" ] || fail "That is not a root certificate: $subject"
fingerprint=$(openssl x509 -in "$file" -noout -fingerprint -sha256 | sed 's/^.*=//')
thumbprint=$(openssl x509 -in "$file" -noout -fingerprint -sha1 | sed -e 's/^.*=//' -e 's/://g')
until=$(openssl x509 -in "$file" -noout -enddate | sed 's/^notAfter=//')
# Named by fingerprint: a computer that uses two Togavsu installs keeps both roots.
name=togavsu-local-root-$(printf '%s' "$fingerprint" | tr -d ':' | cut -c1-16 | tr 'A-F' 'a-f').crt
if [ $# -gt 0 ]; then
  if [ -z "$expected" ]; then
    echo "Downloaded: $subject, SHA-256 fingerprint $fingerprint"
    fail "Nothing trusted yet. Run this again with the fingerprint printed on the computer that runs Togavsu: sudo sh $0 $1 <fingerprint>"
  fi
  [ "$(printf '%s' "$fingerprint" | tr -d ':')" = "$expected" ] \
    || fail "The certificate from $host has fingerprint $fingerprint, not the one you gave. Nothing was trusted. Check the address and the fingerprint."
fi
# Linux: put the certificate in the system folder, then rebuild the list. If the rebuild
# fails, take a certificate this run added back out, so a later routine rebuild can't
# trust it after this run said nothing was trusted.
trust_linux() {
  dest=$1/$name
  shift
  added=1
  [ ! -e "$dest" ] || added=0
  as_root install -m 0644 "$file" "$dest" \
    || fail "Could not add the certificate to this computer's list. Nothing was trusted."
  as_root "$@" >/dev/null && return 0
  if [ "$added" = 0 ]; then
    fail "Could not rebuild this computer's certificate list ($*). The certificate was already in $dest from an earlier run and is still there. Fix the error above and run this again."
  fi
  as_root rm -f "$dest" \
    || fail "Could not rebuild this computer's certificate list ($*), and could not take the certificate back out. Delete $dest by hand, as root."
  as_root "$@" >/dev/null 2>&1 || true
  fail "Could not rebuild this computer's certificate list ($*). The certificate was taken back out. Nothing was trusted."
}
if [ "$(uname -s)" = Darwin ]; then
  # -d: the admin trust settings, for every user on this Mac.
  as_root security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain "$file" \
    || fail "macOS didn't add the certificate. If it asked for a password in a window, run this again and allow it. Nothing was trusted."
elif [ -d /usr/local/share/ca-certificates ] && command -v update-ca-certificates >/dev/null 2>&1; then
  trust_linux /usr/local/share/ca-certificates update-ca-certificates
elif [ -d /etc/pki/ca-trust/source/anchors ] && command -v update-ca-trust >/dev/null 2>&1; then
  trust_linux /etc/pki/ca-trust/source/anchors update-ca-trust extract
else
  # Keep the certificate already checked above: downloading it again would skip the
  # fingerprint check. It goes in a new folder of its own, never a fixed name in the
  # current folder, which someone else could have planted a link at.
  # Once the file is in place, open the folder for reading so the staff member's
  # browser can import it. Only the account that ran this (root, on a staff computer)
  # can change either. /tmp, not $TMPDIR: every user can reach /tmp, and root's TMPDIR
  # may not be.
  keep=$(mktemp -d /tmp/togavsu-trust.XXXXXX) && cp "$file" "$keep/$name" \
    && chmod 0644 "$keep/$name" && chmod 0755 "$keep" \
    || fail "This computer has neither update-ca-certificates nor update-ca-trust, and the checked certificate could not be saved. Nothing was trusted."
  fail "This computer has neither update-ca-certificates nor update-ca-trust. The checked certificate is saved as $keep/$name, with SHA-256 fingerprint $fingerprint and SHA-1 thumbprint (shown by the Windows certificate window) $thumbprint. Add that file to this computer's certificate list by hand; don't download it again."
fi
echo "This computer now trusts the Togavsu certificate. Close and reopen the browser."
echo "Certificate: $subject, good until $until"
echo "SHA-256 fingerprint: $fingerprint"
echo "SHA-1 thumbprint (shown by the Windows certificate window): $thumbprint"
