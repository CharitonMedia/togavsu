#!/bin/sh
# The supervisor image's own cosign, called the way the supervisor calls it before an
# update (CLIVerifier in internal/supervisor/update.go: "verify --key <file>", then
# COSIGN_VERIFY_FLAGS, then the image): a key file, no public transparency log, and no
# network beyond the registry. Every cosign call here runs in a container of the supervisor
# image on a Docker network with no route out, next to a local registry:2. The keys are
# throwaway pairs made here; they live in a Docker volume that is removed at the end.
#
# The good image is signed the way a release is: cosign generate, sign-blob with the key,
# attach signature. It must verify. Each of these must be refused:
#   - a wrong key: the good image against another public key, and an image signed with
#     another key against the right one;
#   - a changed image: other content carrying the good image's signature, both with the
#     good image's signed claim and with a claim rewritten to name the changed image;
#   - a missing signature.
# An image signed with "cosign sign" (the version 3 layout) is held to the same key.
set -eu
docker=${DOCKER:-docker}
image=${TOGAVSU_SUPERVISOR_IMAGE:-togavsu-supervisor:local}
fail() {
  echo "FAIL supervisor signatures: $*" >&2
  exit 1
}
"$docker" image inspect "$image" >/dev/null 2>&1 || fail "$image is not built"

id=$$
registry=togavsu-sigtest-registry-$id
net=togavsu-sigtest-net-$id
vol=togavsu-sigtest-vol-$id
work=$(mktemp -d)
images=
cleanup() {
  status=$?
  "$docker" rm -f "$registry" >/dev/null 2>&1 || true
  "$docker" network rm "$net" >/dev/null 2>&1 || true
  "$docker" volume rm -f "$vol" >/dev/null 2>&1 || true
  for img in $images; do "$docker" image rm -f "$img" >/dev/null 2>&1 || true; done
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# The registry publishes a loopback port for docker push and joins the closed network,
# where the supervisor image reaches it as registry:5000.
"$docker" network create --internal "$net" >/dev/null
[ "$("$docker" network inspect -f '{{.Internal}}' "$net")" = true ] || fail "the test network is not closed"
"$docker" volume create "$vol" >/dev/null
"$docker" run -d --name "$registry" -p 127.0.0.1::5000 registry:2 >/dev/null
"$docker" network connect --alias registry "$net" "$registry"
port=$("$docker" port "$registry" 5000/tcp | sed -n 's/^127\.0\.0\.1://p' | head -n 1)
[ -n "$port" ] || fail "the registry published no loopback port"

COSIGN_PASSWORD=$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')
export COSIGN_PASSWORD
# Run a shell script in the supervisor image on the closed network, in the key volume.
in_image() {
  "$docker" run --rm --network "$net" -v "$vol:/w" -w /w -e COSIGN_PASSWORD \
    --entrypoint /bin/sh "$image" -euc "$1"
}
i=0
until in_image 'bash -c "exec 3<>/dev/tcp/registry/5000"' >/dev/null 2>&1; do
  i=$((i + 1)); [ "$i" -le 30 ] || fail "the registry did not start"; sleep 1
done
if in_image 'timeout 5 bash -c "exec 3<>/dev/tcp/1.1.1.1/443"' >/dev/null 2>&1; then
  fail "the test network reaches the internet, so this would not prove offline verification"
fi

push() { # name, content -> prints the pushed digest
  mkdir -p "$work/$1"
  printf '%s\n' "$2" > "$work/$1/content"
  printf 'FROM scratch\nCOPY content /content\n' > "$work/$1/Dockerfile"
  "$docker" build -q -t "127.0.0.1:$port/sigtest/$1:test" "$work/$1" >/dev/null
  "$docker" push "127.0.0.1:$port/sigtest/$1:test" | sed -n 's/.*digest: \(sha256:[0-9a-f]\{64\}\).*/\1/p' | tail -n 1
}
ref() { echo "registry:5000/sigtest/$1@$2"; }
# push runs in a command substitution, so the images to remove are listed here.
for name in good changed reclaimed otherkey unsigned bundle; do
  images="$images 127.0.0.1:$port/sigtest/$name:test"
done
good=$(push good "synthetic release $id")
changed=$(push changed "synthetic release $id, changed after signing")
reclaimed=$(push reclaimed "synthetic release $id, changed and claimed again")
otherkey=$(push otherkey "synthetic release $id, signed by someone else")
unsigned=$(push unsigned "synthetic release $id, never signed")
bundle=$(push bundle "synthetic release $id, signed with cosign sign")
for digest in "$good" "$changed" "$reclaimed" "$otherkey" "$unsigned" "$bundle"; do
  [ -n "$digest" ] || fail "a push printed no digest"
done
[ "$good" != "$changed" ] || fail "the changed image has the good image's digest"

in_image "
  cosign generate-key-pair --output-key-prefix release >/dev/null 2>&1
  cosign generate-key-pair --output-key-prefix other >/dev/null 2>&1
  claim() { cosign generate --allow-http-registry=true \"\$1\" > \"\$2\" 2>/dev/null; test -s \"\$2\"; }
  sign() { # key, claim file -> signature file
    cosign sign-blob --yes --key \"\$1\" --tlog-upload=false --use-signing-config=false \
      --new-bundle-format=false --output-signature \"\$2.sig\" \"\$2\" >/dev/null 2>&1
    test -s \"\$2.sig\"
  }
  attach() { # claim file, signature file, image
    cosign attach signature --allow-http-registry=true --payload \"\$1\" --signature \"\$2\" \"\$3\" >/dev/null 2>&1
  }
  claim $(ref good "$good") good.claim
  sign release.key good.claim
  attach good.claim good.claim.sig $(ref good "$good")
  # Other content under the good image's signed claim.
  attach good.claim good.claim.sig $(ref changed "$changed")
  # Other content under its own claim, with the good image's signature.
  claim $(ref reclaimed "$reclaimed") reclaimed.claim
  attach reclaimed.claim good.claim.sig $(ref reclaimed "$reclaimed")
  claim $(ref otherkey "$otherkey") otherkey.claim
  sign other.key otherkey.claim
  attach otherkey.claim otherkey.claim.sig $(ref otherkey "$otherkey")
  cosign sign --yes --key release.key --tlog-upload=false --use-signing-config=false \
    --allow-http-registry=true $(ref bundle "$bundle") >/dev/null 2>&1
" || fail "could not make the keys and signatures with the image's cosign"

# The supervisor's call. --insecure-ignore-tlog=true is compose.yaml's default
# COSIGN_VERIFY_FLAGS; --allow-http-registry=true is the allowed flag a plain-HTTP test
# registry needs.
verify() { # public key, image
  in_image "cosign verify --key $1 --insecure-ignore-tlog=true --allow-http-registry=true $2" > "$work/verify.log" 2>&1
}
accepted() { # label, public key, image
  verify "$2" "$3" || { cat "$work/verify.log" >&2; fail "$1: refused"; }
  echo "PASS accepted: $1"
}
refused() { # label, public key, image, the reason cosign must give
  if verify "$2" "$3"; then
    cat "$work/verify.log" >&2
    fail "$1: accepted"
  fi
  grep -Fq "$4" "$work/verify.log" || { cat "$work/verify.log" >&2; fail "$1: refused, but not for \"$4\""; }
  echo "PASS refused: $1"
}
accepted "a release-style signature, with no network" release.pub "$(ref good "$good")"
refused "wrong key: the signed image against another key" other.pub "$(ref good "$good")" "invalid signature"
refused "wrong key: an image signed with another key" release.pub "$(ref otherkey "$otherkey")" "invalid signature"
refused "changed image: another image under the signed claim" release.pub "$(ref changed "$changed")" "invalid or missing digest in claim"
refused "changed image: a rewritten claim under the old signature" release.pub "$(ref reclaimed "$reclaimed")" "invalid signature"
refused "missing signature" release.pub "$(ref unsigned "$unsigned")" "no signatures found"
accepted "a cosign sign signature, with no network" release.pub "$(ref bundle "$bundle")"
refused "wrong key: a cosign sign signature against another key" other.pub "$(ref bundle "$bundle")" "failed to verify signature"
echo "supervisor signatures: a wrong key, a changed image and a missing signature are each refused"
