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
#   On a staff computer, as root, with the address staff type, the SHA-256
#   fingerprint that run printed, and the HTTP host port when it is not 80:
#     sudo sh trust-local-certificate.sh desk AB:CD:...
#     sudo sh trust-local-certificate.sh desk AB:CD:... 18080
#
# A staff computer downloads the certificate over plain HTTP, which anyone on the
# network could tamper with, so it trusts nothing until the fingerprint matches. Run
# without the fingerprint, it only prints what it downloaded.
#
# This adds the certificate to the system's list: the System keychain on a Mac, or the
# system certificates on Debian, Ubuntu, Fedora, RHEL and the like. On a Mac, macOS can
# ask for an administrator password in a window; allow it. Firefox, and Chrome on Linux,
# can keep a list of their own; see Certificates in the install guide if they still
# warn.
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
  http_port=${3:-${TOGAVSU_HTTP_PORT:-80}}
  [ -n "$host" ] || fail "Give the address staff type, then the fingerprint: sudo sh $0 desk <fingerprint>. Nothing was trusted."
  case "$http_port" in
    [1-9]|[1-9][0-9]|[1-9][0-9][0-9]|[1-9][0-9][0-9][0-9]|[1-9][0-9][0-9][0-9][0-9]) ;;
    *) fail "Give the HTTP host port as a whole number from 1 to 65535, with no leading zeros. Nothing was trusted." ;;
  esac
  [ "$http_port" -le 65535 ] || fail "Give the HTTP host port as a whole number from 1 to 65535, with no leading zeros. Nothing was trusted."
  case "$host" in
    *:*) ;;
    *) [ "$http_port" = 80 ] || host=$host:$http_port ;;
  esac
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
# The name alone proves nothing: it must be marked as a certificate authority and
# carry a signature made with its own key.
# Read the Basic Constraints extension from the certificate's own bytes. openssl's
# printed text can't be relied on for this: it can carry words from a name or a comment,
# and its purpose check says yes to some certificates that lack the extension. This
# walks the DER structure to the extensions list and accepts only a Basic Constraints
# extension (2.5.29.19) whose value is CA true, with or without a path length.
openssl x509 -in "$file" -outform DER -out "$work/root.der" 2>/dev/null \
  || fail "That certificate can't be read, so it can't be Togavsu's root: $subject. Nothing was trusted."
parts=$(od -An -v -tx1 <"$work/root.der" | tr -d ' \n' | awk '
  function hx(s,  i, n) { n = 0; for (i = 1; i <= length(s); i++) n = n * 16 + index("0123456789abcdef", substr(s, i, 1)) - 1; return n }
  # Reads the element at character p of h: sets T (tag), C (start of content), L (content
  # length in bytes) and N (start of the next element). Returns 0 if it does not fit.
  function tlv(p,  b, k) {
    if (p + 3 > length(h)) return 0
    T = substr(h, p, 2); b = hx(substr(h, p + 2, 2)); C = p + 4
    if (b >= 128) {
      k = b - 128
      if (k < 1 || k > 3 || C + 2 * k - 1 > length(h)) return 0
      b = hx(substr(h, C, 2 * k)); C += 2 * k
    }
    L = b; N = C + 2 * L
    return N - 1 <= length(h)
  }
  { h = h $0 }
  END {
    if (!tlv(1) || T != "30" || N != length(h) + 1) exit 1
    tbs = C
    if (!tlv(C) || T != "30") exit 1
    end = N; p = C
    if (!tlv(p)) exit 1
    if (T == "a0") p = N
    n = split("02 30 30 30 30 30", want, " ")
    for (i = 1; i <= n; i++) {
      if (!tlv(p) || T != want[i]) exit 1
      # The second field names the signature algorithm, inside the signed part.
      if (i == 2) inner = substr(h, p, N - p)
      p = N
    }
    found = 0; ca = 0
    while (p < end) {
      if (!tlv(p)) exit 1
      next_field = N
      if (T == "a3") {
        if (!tlv(C) || T != "30") exit 1
        list_end = N; q = C
        while (q < list_end) {
          if (!tlv(q) || T != "30") exit 1
          next_ext = N
          if (!tlv(C) || T != "06") exit 1
          oid = substr(h, C, 2 * L); r = N
          if (!tlv(r)) exit 1
          if (T == "01") { r = N; if (!tlv(r)) exit 1 }
          if (T != "04") exit 1
          if (oid == "551d13") {
            found++
            v = substr(h, C, 2 * L)
            # CA true alone, or CA true and a path length: a whole number of one to
            # four bytes that is not negative (its first hex digit is 0 to 7).
            if (v == "30030101ff") ca = 1
            else if (substr(v, 1, 2) == "30" && substr(v, 5, 8) == "0101ff02") {
              k = hx(substr(v, 13, 2))
              if (k >= 1 && k <= 4 && hx(substr(v, 3, 2)) == k + 5 && length(v) == 14 + 2 * k && index("01234567", substr(v, 15, 1)) > 0) ca = 1
            }
          }
          q = next_ext
        }
      }
      p = next_field
    }
    if (!(found == 1 && ca == 1)) exit 1
    # After the signed part come the signature algorithm and the signature itself,
    # and nothing else. The algorithm must be named the same way inside the signed
    # part and outside it, and be one this script knows the digest for.
    if (!tlv(end) || T != "30") exit 1
    after = N
    if (substr(h, end, N - end) != inner) exit 2
    if (!tlv(C) || T != "06") exit 2
    oid = substr(h, C, 2 * L); digest = ""
    if (oid == "2a8648ce3d040302" || oid == "2a864886f70d01010b") digest = "sha256"
    if (oid == "2a8648ce3d040303" || oid == "2a864886f70d01010c") digest = "sha384"
    if (oid == "2a8648ce3d040304" || oid == "2a864886f70d01010d") digest = "sha512"
    if (digest == "") exit 2
    if (!tlv(after) || T != "03" || N != length(h) + 1 || L < 2 || substr(h, C, 2) != "00") exit 2
    # Print where the signed part and the signature sit, in bytes, and the digest.
    print (tbs - 1) / 2, (end - tbs) / 2, (C + 1) / 2, L - 1, digest
  }') && checked=0 || checked=$?
case $checked in
  0) ;;
  2) fail "That certificate's signature isn't one this script can check (ECDSA or RSA with SHA-256, SHA-384 or SHA-512, named the same inside and out), so it can't be Togavsu's root: $subject. Nothing was trusted." ;;
  *) fail "That certificate is not a certificate authority, so it can't be Togavsu's root: $subject. Nothing was trusted." ;;
esac
# Check the signature against the certificate's own key directly: cut out the signed
# part and the signature, and ask openssl whether that key made that signature. This
# builds no chain, so no other authority this computer knows about, whatever its name,
# can stand in for the certificate's own key. The digest is the one the certificate
# names, and no other is tried.
read -r tbs_at tbs_len sig_at sig_len digest <<EOF
$parts
EOF
tail -c "+$((tbs_at + 1))" "$work/root.der" | head -c "$tbs_len" >"$work/signed.der"
tail -c "+$((sig_at + 1))" "$work/root.der" | head -c "$sig_len" >"$work/signature.bin"
self_signed=no
if openssl x509 -in "$file" -noout -pubkey >"$work/key.pem" 2>/dev/null \
  && openssl dgst "-$digest" -verify "$work/key.pem" -signature "$work/signature.bin" "$work/signed.der" >/dev/null 2>&1; then
  self_signed=yes
fi
[ "$self_signed" = yes ] \
  || fail "That certificate's own signature doesn't check out, so it can't be Togavsu's root: $subject. Nothing was trusted."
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
# Linux: put the checked certificate in the system folder, then rebuild the list. If
# the rebuild fails, say exactly where things stand instead of guessing: the file is in
# place, and the list may or may not include it yet.
trust_linux() {
  dest=$1/$name
  shift
  # An earlier run may have put this same certificate there already. Then a failed
  # rebuild must not send anyone off to delete a file that was working before.
  was_there=no
  if [ -e "$dest" ]; then was_there=yes; fi
  as_root install -m 0644 "$file" "$dest" \
    || fail "Could not save the certificate as $dest. This run changed nothing."
  if ! as_root "$@" >/dev/null; then
    if [ "$was_there" = yes ]; then
      fail "The certificate was already in place as $dest before this run, and still is, but rebuilding this computer's certificate list failed ($*). Whether it is trusted is the same as before this run. Fix the error above, then run this again."
    fi
    fail "The certificate is in place as $dest, but rebuilding this computer's certificate list failed ($*), so it may or may not be trusted yet. Fix the error above, then run this again. To undo instead, delete that file and run $* as root."
  fi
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
  fail "This computer has neither update-ca-certificates nor update-ca-trust, so this script can't add the certificate. Nothing was trusted. See By hand under Certificates in the install guide."
fi
echo "This computer now trusts the Togavsu certificate. Close and reopen the browser."
echo "Certificate: $subject, good until $until"
echo "SHA-256 fingerprint: $fingerprint"
echo "SHA-1 thumbprint (shown by the Windows certificate window): $thumbprint"
