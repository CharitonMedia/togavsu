#!/usr/bin/env bash
# Usage: fetch-laya-model.sh <laya build context, deploy/laya>
# REL-01: before the togavsu-laya image is built, fetch the shipped Laya model files
# from the laya-model-v4 draft release on CharitonMedia/togavsu into <context>/model/
# and check each against the SHA-256 hashes committed in deploy/release/laya-model.sha256.
# A missing or changed file stops the release before any image is pushed.
#
# deploy/release/laya-model.sha256 is sha256sum output with paths relative to the model
# folder, one "<sha256>  ./<path>" line per file. Each release asset is named for that
# path with / written as __ (./encoder/config.json is the asset encoder__config.json).
# Only the files the service needs to answer may be listed (lib-release.sh, mode laya);
# training data, the training checkpoint and client documents never go in the image.
# It also writes <context>/model.sha256, the same hashes, for the Dockerfile's own check.
# Env: GH, ORG; LAYA_MODEL_SHA256 overrides the hashes file for tests.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
source "$(dirname -- "$0")/lib-release.sh"
[[ $# == 1 ]] || release_fail "usage: fetch-laya-model.sh <laya build context>"
context=$1
# The tag supplies this script even if publication is dispatched from an older
# workflow. Do not fetch, build or publish a held distribution.
[[ ! -f $release_root/deploy/release/LICENSE-DISTRIBUTION-HOLD ]] || \
  release_fail "binary distribution license hold: see third-party/README.md"
hashes=${LAYA_MODEL_SHA256:-$release_root/deploy/release/laya-model.sha256}
model_release=laya-model-v4
release_require "$GH" python3 sha256sum
[[ -d $context ]] || release_fail "the Laya build context is missing: $context"
[[ -s $hashes ]] || release_fail "the Laya model hashes are missing: $hashes"
# Fetch into a folder holding nothing but the committed README.md, so no stray file can
# ride into the image.
if [[ -e $context/model ]]; then
  [[ -d $context/model && -z $(ls -A -- "$context/model" | grep -vx README.md) ]] \
    || release_fail "$context/model already holds files; the release fetches the Laya model fresh"
fi
if [[ -e $context/model.sha256 ]]; then
  cmp -s -- "$hashes" "$context/model.sha256" || release_fail "$context/model.sha256 differs from $hashes"
fi
release_work
trap 'rm -rf -- "$work"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
release_data laya "$hashes" > "$work/files"
mkdir "$work/model"
while read -r path asset; do
  release_download "$ORG/togavsu" "$model_release" "$asset" "$work/assets"
  mkdir -p -- "$work/model/$(dirname -- "$path")"
  mv -- "$work/assets/$asset" "$work/model/$path"
done < "$work/files"
(cd "$work/model" && sha256sum --strict --quiet -c -) < "$hashes" \
  || release_fail "a Laya model file from $ORG/togavsu $model_release does not match $hashes"
mkdir -p -- "$context/model"
# The service runs as its own user, so every file must be readable by others.
chmod -R a+rX -- "$work/model"
cp -R -- "$work/model/." "$context/model/"
cp -- "$hashes" "$context/model.sha256"
(cd "$context/model" && sha256sum --strict --quiet -c ../model.sha256) \
  || release_fail "the Laya model files in $context/model do not match $hashes"
echo "fetched and checked $(wc -l < "$work/files") Laya model files from $ORG/togavsu $model_release into $context/model"
