#!/usr/bin/env bash
# Sign locally; GitHub receives only attach-signature dispatches and release assets.
# Every image that still needs a signature must pass the release scan check
# (scan-image.sh) first. One failure stops the run before anything is signed.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
source "$(dirname -- "$0")/lib-release.sh"
[[ $# == 2 ]] || release_fail "usage: sign-release.sh <core tag> <module tags file>"
tag=$1
release_tag "$tag" || release_fail "not a release tag: $tag"
[[ -f $2 ]] || release_fail "module tags file is missing: $2"
release_require "$GH" "$COSIGN_BIN" "$TOGAVSU_MODULE_BIN" python3 jq tar
release_work
trap 'rm -rf -- "$work"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
release_data tags "$2" > "$work/tags"
# Resolve the selected tag independently of release assets. Check its source
# tree before opening signing keys, including when all images already verify.
core_repo=$ORG/togavsu
revision=$(release_gh api "repos/$core_repo/commits/$tag" |
  jq -ers 'select(length == 1) | .[0].sha | select(type == "string" and test("^[a-f0-9]{40}$"))') ||
  release_fail "could not resolve the source commit for $core_repo $tag"
release_gh api "repos/$core_repo/contents/deploy/release?ref=$revision" > "$work/release-tree.json" ||
  release_fail "could not read the release directory at $revision"
jq -es 'length == 1 and (.[0] | type == "array" and all(.[]; type == "object" and (.name | type == "string")) and all(.[]; .name != "LICENSE-DISTRIBUTION-HOLD"))' \
  "$work/release-tree.json" >/dev/null || release_fail "distribution hold or invalid release directory at $revision"
release_download "$core_repo" "$tag" digests.json "$work/core"
jq -es --arg revision "$revision" 'length == 1 and (.[0] | type == "object" and .revision == $revision)' \
  "$work/core/digests.json" >/dev/null || release_fail "core digest record does not match $revision"
RELEASE_KEY=${RELEASE_KEY:-$HOME/.local/share/togavsu-release/cosign.key}
MODULE_KEY=${MODULE_KEY:-$HOME/.local/share/togavsu-release/module.seed}
[[ -s $RELEASE_KEY && -s $MODULE_KEY ]] || release_fail "release and module private key files are required"
[[ -s $RELEASE_PUBLIC_KEY && -s $MODULE_PUBLIC_KEY ]] || release_fail "release public keys are missing"
"$TOGAVSU_MODULE_BIN" key -key "$MODULE_KEY" > "$work/module.pub"
cmp -s "$work/module.pub" "$MODULE_PUBLIC_KEY" || release_fail "MODULE_KEY does not match the release module public key"

# Fetch and validate every source and record before any signature or upload.
release_data digests "$work/core/digests.json" "$tag" "$REGISTRY" '' > "$work/core/images"
while read -r id module_tag; do
  dir=$work/$id
  repo=$ORG/togavsu-$id
  release_download "$repo" "$module_tag" digests.json "$dir"
  release_data digests "$dir/digests.json" "$module_tag" "$REGISTRY" "$id" > "$dir/images"
  release_gh api "repos/$repo/tarball/$module_tag" > "$dir/source.tar.gz"
  mkdir "$dir/source"
  tar -xzf "$dir/source.tar.gz" -C "$dir/source" --strip-components=1
  [[ -d $dir/source/package ]] || release_fail "$repo $module_tag has no package/"
  cp -R "$dir/source/package" "$dir/package"
  version=$(release_data info "$dir/package/togavsu-module.yaml" "$id" "$module_tag")
  [[ $version == "$(jq -r .version "$dir/digests.json")" ]] || release_fail "$repo manifest/digests version mismatch"
done < "$work/tags"

# Scan before any signature. The release workflows scanned these digests when they built
# them; the vulnerability database has moved on since, so scan again. An image that
# already carries a verified release signature needs no new signature and is not scanned.
scan_failed=0
scan_rows() { # validated image rows
  local name ref digest
  while read -r name ref digest; do
    if release_verify_image "$ref" 2>/dev/null; then continue; fi
    release_scan_image "$ref" || { echo "release scan failed: $ref" >&2; scan_failed=1; }
  done < "$1"
}
scan_rows "$work/core/images"
while read -r id module_tag; do scan_rows "$work/$id/images"; done < "$work/tags"
[[ $scan_failed == 0 ]] || release_fail "an image failed the release scan; nothing was signed"

sign_images() { # repo, tag, validated image rows
  local repo=$1 image_tag=$2 rows=$3 name ref digest before after run_id
  while read -r name ref digest; do
    if release_verify_image "$ref" 2>/dev/null; then
      echo "already verified $ref"
      continue
    fi
    "$COSIGN_BIN" generate "${release_registry_flags[@]}" "$ref" > "$work/payload.json"
    # cosign 3 signs with a signing config and the new bundle format unless told not to.
    # The release key signs as before: a key file, no transparency log, a plain signature.
    "$COSIGN_BIN" sign-blob --key "$RELEASE_KEY" --use-signing-config=false --new-bundle-format=false \
      --tlog-upload=false --output-signature "$work/signature.b64" "$work/payload.json"
    # Snapshot IDs so a rerun cannot watch a previous attach job. Multiple new
    # dispatches are ambiguous: refuse instead of claiming another job succeeded.
    before=$(release_gh run list --repo "$repo" --workflow release.yml --event workflow_dispatch \
      --branch "$image_tag" --limit 100 --json databaseId)
    release_gh workflow run release.yml --repo "$repo" --ref "$image_tag" \
      -f operation=attach-signature -f "tag=$image_tag" -f "digest=$digest" \
      -f "signature=$(tr -d '\r\n' < "$work/signature.b64")" \
      -f "payload=$(base64 < "$work/payload.json" | tr -d '\r\n')"
    while :; do
      after=$(release_gh run list --repo "$repo" --workflow release.yml --event workflow_dispatch \
        --branch "$image_tag" --limit 100 --json databaseId)
      run_id=$(jq -r --argjson before "$before" '[.[].databaseId] - [$before[].databaseId] | .[]' <<< "$after")
      [[ -n $run_id ]] && break
      sleep 1
    done
    [[ $run_id =~ ^[0-9]+$ ]] || release_fail "concurrent attach-signature dispatches for $repo $image_tag; cannot identify our run"
    release_gh run watch "$run_id" --repo "$repo" --exit-status
    release_verify_image "$ref"
  done < "$rows"
}

sign_images "$ORG/togavsu" "$tag" "$work/core/images"
printf '[]\n' > "$work/modules.rows.json"
while read -r id module_tag; do
  dir=$work/$id
  repo=$ORG/togavsu-$id
  sign_images "$repo" "$module_tag" "$dir/images"
  read -r name ref digest < "$dir/images"
  image=$REGISTRY/$name
  version=$(release_data patch "$dir/package/togavsu-module.yaml" "$id" "$module_tag" "$image" "$digest")
  package=$id.signed.json
  "$TOGAVSU_MODULE_BIN" package -installable -dir "$dir/package" -key "$MODULE_KEY" -out "$dir/$package"
  "$TOGAVSU_MODULE_BIN" verify -pub "$work/module.pub" -file "$dir/$package"
  release_data package "$dir/$package" "$id" "$version" "$image" "$digest"
  release_upload "$repo" "$module_tag" "$dir/$package"
  release_upload "$ORG/togavsu" "$tag" "$dir/$package"
  jq --arg id "$id" --arg repo "$repo" --arg tag "$module_tag" --arg version "$version" \
    --arg image "$ref" --arg digest "$digest" --arg package "$package" \
    --arg url "https://github.com/$repo/releases/download/$module_tag/$package" \
    --arg sha "$(release_data sha256 "$dir/$package")" \
    '. + [{id:$id, repo:$repo, tag:$tag, version:$version, image:$image, digest:$digest,
      package:$package, package_url:$url, package_sha256:$sha}]' "$work/modules.rows.json" > "$work/rows.next"
  mv "$work/rows.next" "$work/modules.rows.json"
done < "$work/tags"
jq --arg tag "$tag" '{tag:$tag, modules:.}' "$work/modules.rows.json" > "$work/modules.json"
release_data index "$work/modules.json" "$tag" "$ORG" "$REGISTRY"
release_upload "$ORG/togavsu" "$tag" "$work/modules.json"
# WORKDIR is owned by this process; the verifier gets its own temporary directory.
env -u WORKDIR GH="$GH" ORG="$ORG" REGISTRY="$REGISTRY" COSIGN_BIN="$COSIGN_BIN" \
  TOGAVSU_MODULE_BIN="$TOGAVSU_MODULE_BIN" RELEASE_PUBLIC_KEY="$RELEASE_PUBLIC_KEY" \
  MODULE_PUBLIC_KEY="$MODULE_PUBLIC_KEY" TOGAVSU_RELEASE_TAG="$tag" \
  bash "$release_root/scripts/release/verify-release.sh"
