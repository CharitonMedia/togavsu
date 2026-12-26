#!/usr/bin/env bash
# scripts/release/attach-signature.sh, the attach-signature job of the proposed release
# workflow, against a local registry:2 with throwaway cosign keys made here (never the
# release key, which is kept off GitHub). It must refuse a digest the tag did not record,
# a payload naming another digest, and a signature the release key did not make, attach
# nothing when it refuses, and attach a good signature that cosign verify --key then
# accepts, for core and for the optional Laya runtime (togavsu-laya), which the default
# allowlist names. Synthetic images only; everything is removed on exit.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
docker=${DOCKER:-docker}
fail() {
  echo "FAIL release attach: $*" >&2
  exit 1
}
if ! command -v "$docker" >/dev/null 2>&1 || ! "$docker" info >/dev/null 2>&1; then
  echo "SKIP release attach: Docker engine unavailable (requires a local registry:2 container)"
  exit 0
fi
for tool in jq curl sha256sum python3; do
  command -v "$tool" >/dev/null 2>&1 || fail "prerequisite missing: $tool"
done
work=$(mktemp -d)
regname=togavsu-attach-registry-$$
images=
cleanup() {
  status=$?
  "$docker" rm -f "$regname" >/dev/null 2>&1 || true
  for img in $images; do "$docker" image rm -f "$img" >/dev/null 2>&1 || true; done
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

cosign_version=v3.1.7
if command -v cosign >/dev/null 2>&1; then
  cosign=$(command -v cosign)
else
  case $(uname -m) in
    x86_64|amd64) arch=amd64 sum=51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe ;;
    aarch64|arm64) arch=arm64 sum=c84ae4e7cf6e53144927a255cc74f160d737d916332d2e78eec681ec33b90977 ;;
    *) fail "no pinned cosign for $(uname -m)" ;;
  esac
  curl -fsSL -o "$work/cosign" "https://github.com/sigstore/cosign/releases/download/$cosign_version/cosign-linux-$arch" || fail "cosign download"
  echo "$sum  $work/cosign" | sha256sum -c - >/dev/null || fail "cosign download failed its SHA-256 check"
  chmod 755 "$work/cosign"
  cosign=$work/cosign
fi

port=$(python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
"$docker" run -d --name "$regname" -p "127.0.0.1:$port:5000" registry:2 >/dev/null
reg=127.0.0.1:$port
i=0
until curl -sf "http://$reg/v2/" >/dev/null; do
  i=$((i + 1)); [ "$i" -le 30 ] || fail "registry did not start"; sleep 1
done
tag=v0.0.1-attachtest
push() { # image name, content -> prints the pushed digest
  mkdir -p "$work/ctx-$1"
  printf '%s\n' "$2" > "$work/ctx-$1/content"
  printf 'FROM scratch\nCOPY content /content\n' > "$work/ctx-$1/Dockerfile"
  "$docker" build -q -t "$reg/$1:$tag" "$work/ctx-$1" >/dev/null
  images="$images $reg/$1:$tag"
  "$docker" push "$reg/$1:$tag" | sed -n 's/.*digest: \(sha256:[0-9a-f]\{64\}\).*/\1/p' | tail -n 1
}
core=$(push togavsu-core "synthetic core $$")
sup=$(push togavsu-supervisor "synthetic supervisor $$")
laya=$(push togavsu-laya "synthetic laya $$")
pg=$(push togavsu-postgres "synthetic postgres $$")
caddy=$(push togavsu-caddy "synthetic caddy $$")
stray=$(push togavsu-core-stray "not a recorded image $$")
module=$(push togavsu-documents "synthetic module $$")
# push runs in command substitutions, so collect cleanup names in this shell too.
images="$reg/togavsu-core:$tag $reg/togavsu-supervisor:$tag $reg/togavsu-laya:$tag $reg/togavsu-postgres:$tag $reg/togavsu-caddy:$tag $reg/togavsu-core-stray:$tag $reg/togavsu-documents:$tag"
for d in "$core" "$sup" "$laya" "$pg" "$caddy" "$stray" "$module"; do printf '%s' "$d" | grep -Eq '^sha256:[0-9a-f]{64}$' || fail "push printed no digest"; done
jq -n --arg tag "$tag" --arg reg "$reg" --arg core "$core" --arg sup "$sup" --arg laya "$laya" --arg pg "$pg" --arg caddy "$caddy" \
  '{tag: $tag, signed: false, transparency_log: false,
    images: [{name: "togavsu-core", ref: ($reg + "/togavsu-core@" + $core), digest: $core},
             {name: "togavsu-supervisor", ref: ($reg + "/togavsu-supervisor@" + $sup), digest: $sup},
             {name: "togavsu-postgres", ref: ($reg + "/togavsu-postgres@" + $pg), digest: $pg},
             {name: "togavsu-caddy", ref: ($reg + "/togavsu-caddy@" + $caddy), digest: $caddy},
             {name: "togavsu-laya", ref: ($reg + "/togavsu-laya@" + $laya), digest: $laya}]}' > "$work/digests.json"
jq -n --arg tag "$tag" --arg reg "$reg" --arg digest "$module" \
  '{tag: $tag, module: "documents", version: "0.0.1", signed: false, transparency_log: false,
    images: [{name: "togavsu-documents", ref: ($reg + "/togavsu-documents@" + $digest), digest: $digest}]}' > "$work/module.json"
jq -n --arg tag "$tag" --arg reg "$reg" --arg digest "$stray" \
  '{tag: $tag, images: [{name: "togavsu-core-stray", ref: ($reg + "/togavsu-core-stray@" + $digest), digest: $digest}]}' > "$work/refused-name.json"

# Throwaway keys: "release" stands in for the release key, "other" is any other key.
pass=$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')
(cd "$work" && COSIGN_PASSWORD=$pass "$cosign" generate-key-pair --output-key-prefix release >/dev/null 2>&1) || fail "generate-key-pair"
(cd "$work" && COSIGN_PASSWORD=$pass "$cosign" generate-key-pair --output-key-prefix other >/dev/null 2>&1) || fail "generate-key-pair"
payload_for() { "$cosign" generate --allow-http-registry=true "$1" 2>/dev/null; }
sign_blob() { # key, payload file -> base64 signature, made the way sign-release.sh uses the release key off GitHub
  rm -f "$work/sign-blob.sig"
  COSIGN_PASSWORD=$pass "$cosign" sign-blob --yes --key "$1" --use-signing-config=false --new-bundle-format=false \
    --tlog-upload=false --output-signature "$work/sign-blob.sig" "$2" >/dev/null 2>&1 || return 1
  tr -d '\r\n' < "$work/sign-blob.sig"
}
payload_for "$reg/togavsu-core@$core" > "$work/core.payload"
payload_for "$reg/togavsu-laya@$laya" > "$work/laya.payload"
payload_for "$reg/togavsu-core@$stray" > "$work/stray.payload"
payload_for "$reg/togavsu-documents@$module" > "$work/module.payload"
payload_for "$reg/togavsu-core-stray@$stray" > "$work/refused-name.payload"
good_sig=$(sign_blob "$work/release.key" "$work/core.payload")
laya_sig=$(sign_blob "$work/release.key" "$work/laya.payload")
other_sig=$(sign_blob "$work/other.key" "$work/core.payload")
stray_sig=$(sign_blob "$work/release.key" "$work/stray.payload")
module_sig=$(sign_blob "$work/release.key" "$work/module.payload")
refused_name_sig=$(sign_blob "$work/release.key" "$work/refused-name.payload")
[ -n "$good_sig" ] && [ -n "$other_sig" ] || fail "sign-blob printed no signature"

attach() { # digest, base64 signature, payload file -> exit code
  set +e
  TAG=$tag DIGEST=$1 SIGNATURE=$2 PAYLOAD=$(base64 -w 0 < "$3") DIGESTS_FILE=${TEST_DIGESTS_FILE:-$work/digests.json} REGISTRY=$reg \
    COSIGN_BIN=$cosign RELEASE_KEY=$work/release.pub COSIGN_REGISTRY_FLAGS=--allow-http-registry=true \
    bash "$root/scripts/release/attach-signature.sh" > "$work/attach.log" 2>&1
  code=$?
  set -e
  echo "$code"
}
verified() { "$cosign" verify --key "$2" --insecure-ignore-tlog=true --allow-http-registry=true "$1" >/dev/null 2>&1; }

[ "$(attach "$stray" "$stray_sig" "$work/stray.payload")" != 0 ] || fail "attached to a digest the tag did not record"
grep -q "not one of release" "$work/attach.log" || fail "unrecorded digest: $(cat "$work/attach.log")"
[ "$(attach "$core" "$stray_sig" "$work/stray.payload")" != 0 ] || fail "attached a payload that names another digest"
grep -q "the payload signs" "$work/attach.log" || fail "foreign payload: $(cat "$work/attach.log")"
[ "$(attach "$core" "$other_sig" "$work/core.payload")" != 0 ] || fail "attached a signature the release key did not make"
grep -q "does not verify" "$work/attach.log" || fail "wrong key: $(cat "$work/attach.log")"
[ "$(attach "$core" "not base64 !" "$work/core.payload")" != 0 ] || fail "attached a signature that is not base64"
if verified "$reg/togavsu-core@$core" "$work/release.pub" || verified "$reg/togavsu-core@$stray" "$work/release.pub"; then
  fail "a refused attach left a signature behind"
fi
echo "refused: an unrecorded digest, a foreign payload, a wrong-key signature, a non-base64 signature"

[ "$(TEST_DIGESTS_FILE=$work/refused-name.json ALLOWED_IMAGES=togavsu-documents attach "$stray" "$refused_name_sig" "$work/refused-name.payload")" != 0 ] \
  || fail "attached to a recorded but disallowed image name"
grep -q "not a release image" "$work/attach.log" || fail "refused name: $(cat "$work/attach.log")"
[ "$(TEST_DIGESTS_FILE=$work/module.json attach "$module" "$module_sig" "$work/module.payload")" != 0 ] \
  || fail "default allowed images included a module"
if verified "$reg/togavsu-core-stray@$stray" "$work/release.pub" || verified "$reg/togavsu-documents@$module" "$work/release.pub"; then
  fail "a refused image name left a signature behind"
fi
[ "$(TEST_DIGESTS_FILE=$work/module.json ALLOWED_IMAGES=togavsu-documents attach "$module" "$module_sig" "$work/module.payload")" = 0 ] \
  || fail "allowed module signature refused: $(cat "$work/attach.log")"
verified "$reg/togavsu-documents@$module" "$work/release.pub" || fail "module signature did not verify"
echo "module allowed explicitly; recorded disallowed image names refused"

[ "$(attach "$core" "$good_sig" "$work/core.payload")" = 0 ] || fail "good signature refused: $(cat "$work/attach.log")"
verified "$reg/togavsu-core@$core" "$work/release.pub" || fail "cosign verify --key rejects the attached signature"
if verified "$reg/togavsu-core@$core" "$work/other.pub"; then fail "another key verifies the release image"; fi
if verified "$reg/togavsu-supervisor@$sup" "$work/release.pub"; then fail "the unsigned supervisor image verifies"; fi
if verified "$reg/togavsu-laya@$laya" "$work/release.pub"; then fail "the unsigned togavsu-laya image verifies"; fi
[ "$(attach "$laya" "$laya_sig" "$work/laya.payload")" = 0 ] || fail "good togavsu-laya signature refused: $(cat "$work/attach.log")"
verified "$reg/togavsu-laya@$laya" "$work/release.pub" || fail "cosign verify --key rejects the attached togavsu-laya signature"
if verified "$reg/togavsu-laya@$laya" "$work/other.pub"; then fail "another key verifies the togavsu-laya image"; fi
# The database and edge proxy images are core release images too: the default image list accepts them.
for pair in "togavsu-postgres $pg" "togavsu-caddy $caddy"; do
  read -r name digest <<< "$pair"
  payload_for "$reg/$name@$digest" > "$work/$name.payload"
  sig=$(sign_blob "$work/release.key" "$work/$name.payload")
  if verified "$reg/$name@$digest" "$work/release.pub"; then fail "the unsigned $name image verifies"; fi
  [ "$(attach "$digest" "$sig" "$work/$name.payload")" = 0 ] || fail "good $name signature refused: $(cat "$work/attach.log")"
  verified "$reg/$name@$digest" "$work/release.pub" || fail "cosign verify --key rejects the attached $name signature"
  if verified "$reg/$name@$digest" "$work/other.pub"; then fail "another key verifies the $name image"; fi
done
# The committed release key did not make the throwaway signature.
if verified "$reg/togavsu-core@$core" "$root/deploy/release/cosign.pub"; then fail "the release key verifies a throwaway signature"; fi
echo "release attach test passed: the attached core, togavsu-laya, togavsu-postgres and togavsu-caddy signatures verify with the key that made them, and only that key"
