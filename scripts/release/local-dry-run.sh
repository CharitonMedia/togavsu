#!/usr/bin/env bash
# Real images and signatures; all release/dispatch operations stay on local disk.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
source "$(dirname -- "$0")/lib-release.sh"
[[ $# -le 1 ]] || release_fail "usage: LAYA_MODEL_DIR=<Laya model folder> local-dry-run.sh [module sources directory] (or MODULES_DIR)"
docker=${DOCKER:-docker}
if ! command -v "$docker" >/dev/null || ! "$docker" info >/dev/null 2>&1; then
  echo "SKIP local release dry run: Docker is unavailable; run on a Docker machine"
  exit 0
fi
modules_dir=${1:-${MODULES_DIR:-}}
[[ -n $modules_dir && -d $modules_dir ]] || release_fail "supply a module sources directory or MODULES_DIR"
modules_dir=$(cd -- "$modules_dir" && pwd)
# The Laya model files, laid out as deploy/release/laya-model.sha256 lists them. The dry
# run serves them as the laya-model-v4 release assets the release workflow downloads.
laya_model=${LAYA_MODEL_DIR:-}
[[ -n $laya_model && -d $laya_model ]] || release_fail "set LAYA_MODEL_DIR to the folder holding the Laya model files"
laya_model=$(cd -- "$laya_model" && pwd)
release_require "$COSIGN_BIN" python3 jq tar curl go
release_work
regname=zz-alpha-dry-registry-$$
cleanup() {
  status=$?
  "$docker" rm -f "$regname" >/dev/null 2>&1 || true
  rm -rf -- "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
release_data ids > "$work/ids"
while read -r id; do
  [[ -f $modules_dir/$id/Dockerfile && -d $modules_dir/$id/package ]] || release_fail "missing $id module sources"
done < "$work/ids"

# Generate both throwaway keys before copying the supervisor build context. No
# private key enters that context or the repository.
export COSIGN_PASSWORD=''
"$COSIGN_BIN" generate-key-pair --output-key-prefix "$work/cosign"
python3 - "$work/module.seed" <<'PY'
import base64, os, pathlib, sys
pathlib.Path(sys.argv[1]).write_bytes(base64.b64encode(os.urandom(32)))
os.chmod(sys.argv[1], 0o600)
PY
(cd "$release_root" && go build -o "$work/togavsu-module" ./cmd/togavsu-module)
export TOGAVSU_MODULE_BIN=$work/togavsu-module
"$TOGAVSU_MODULE_BIN" key -key "$work/module.seed" > "$work/module.pub"
mkdir "$work/core-source"
# tar honours the current worktree (including lane changes), without .git or .env.
tar -C "$release_root" --exclude=.git --exclude='.env' --exclude='.env.*' -cf "$work/core.tar" .
tar -C "$work/core-source" -xf "$work/core.tar"
cp "$work/cosign.pub" "$work/core-source/deploy/release/cosign.pub"
cp "$work/module.pub" "$work/core-source/deploy/release/module-key.pub"

# Docker chooses a free loopback port; no port-selection race with another dry run.
"$docker" run -d --name "$regname" -p 127.0.0.1::5000 registry:2 >/dev/null
port=$("$docker" port "$regname" 5000/tcp | sed -n 's/^127\.0\.0\.1://p')
[[ $port =~ ^[0-9]+$ ]] || release_fail "registry has no loopback port"
export REGISTRY=127.0.0.1:$port
# No deadline: registry readiness and workflow watches have no imposed time limit.
until curl -fsS "http://$REGISTRY/v2/" >/dev/null 2>&1; do
  [[ $("$docker" inspect --format '{{.State.Running}}' "$regname") == true ]] || release_fail "registry stopped"
  sleep 1
done
export COSIGN_REGISTRY_FLAGS=--allow-http-registry=true
export RELEASE_CONTAINER_PREFIX=zz-alpha-dry
export LOCAL_RELEASES_DIR=$work/releases LOCAL_RELEASE_LOG=$work/gh.log
export LOCAL_RELEASE_ATTACH_SCRIPT=$release_root/scripts/release/attach-signature.sh
export RELEASE_PUBLIC_KEY=$work/cosign.pub MODULE_PUBLIC_KEY=$work/module.pub
export RELEASE_KEY=$work/cosign.key MODULE_KEY=$work/module.seed
export ORG=CharitonMedia COSIGN_BIN
export GH=$work/gh
release_write_local_gh "$GH"
tag=v0.0.0-alpha.1.rc.1
revision=$(git -C "$release_root" rev-parse HEAD)
mkdir -p "$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/$tag"
# Offline fixtures for the loopback-only mock GitHub service.
mkdir -p "$LOCAL_RELEASES_DIR/sources/$ORG/togavsu"
jq -n --arg sha "$revision" '{sha:$sha}' > "$LOCAL_RELEASES_DIR/sources/$ORG/togavsu/$tag.commit.json"
printf '[{"name":"cosign.pub"}]\n' > "$LOCAL_RELEASES_DIR/sources/$ORG/togavsu/$revision.release-tree.json"
unset TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK
if [[ -d $release_root/skills/togavsu-setup ]]; then
  # This isolated rehearsal uses throwaway keys, a loopback registry and
  # local release assets; it is not a publication path.
  git -C "$release_root" archive --format=zip --prefix=togavsu-setup/ \
    "$revision:skills/togavsu-setup" > "$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/$tag/togavsu-setup-skill.zip"
else
  export TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK=1
  echo "SKIP packaging setup skill: local worktree has no skills/togavsu-setup tree"
fi
printf '[]\n' > "$work/core-images.json"
build_push() { # image, tag, context, dockerfile
  local name=$1 image_tag=$2 context=$3 dockerfile=$4 digest
  "$docker" build --platform linux/amd64 --build-arg "TOGAVSU_LOCAL_TEST_VERSION=${image_tag#v}" \
    -f "$context/$dockerfile" -t "$REGISTRY/$name:$image_tag" "$context" >&2
  "$docker" push "$REGISTRY/$name:$image_tag" >&2
  # Read the registry's manifest digest, never the Docker config/image ID.
  digest=$(curl -fsSI -H 'Accept: application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json' \
    "http://$REGISTRY/v2/$name/manifests/$image_tag" | tr -d '\r' | awk 'tolower($1)=="docker-content-digest:" {print $2}')
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || release_fail "no pushed digest for $name"
  jq -n --arg name "$name" --arg digest "$digest" --arg reg "$REGISTRY" \
    '{name:$name,ref:($reg+"/"+$name+"@"+$digest),digest:$digest}'
}
# Fetch and check the Laya model the way release.yml does, from local release assets.
laya_assets=$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/laya-model-v4
mkdir -p "$laya_assets"
release_data laya "$release_root/deploy/release/laya-model.sha256" > "$work/laya-files"
while read -r path asset; do
  cp -- "$laya_model/$path" "$laya_assets/$asset"
done < "$work/laya-files"
# The worktree copy may hold a developer's model folder; the release always fetches fresh.
rm -rf -- "$work/core-source/deploy/laya/model" "$work/core-source/deploy/laya/model.sha256"
env -u WORKDIR bash "$release_root/scripts/release/fetch-laya-model.sh" "$work/core-source/deploy/laya"
for spec in 'togavsu-core deploy/core.Dockerfile .' 'togavsu-supervisor Dockerfile .' 'togavsu-laya Dockerfile deploy/laya'; do
  read -r name dockerfile context <<< "$spec"
  build_push "$name" "$tag" "$work/core-source/$context" "$dockerfile" > "$work/image.json"
  jq --slurpfile image "$work/image.json" '. + $image' "$work/core-images.json" > "$work/next.json"
  mv "$work/next.json" "$work/core-images.json"
done
jq --arg tag "$tag" --arg revision "$revision" \
  '{tag:$tag, revision:$revision, signed:false, transparency_log:false, images:.}' \
  "$work/core-images.json" > "$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/$tag/digests.json"
# Package the install zip the way release.yml does. render-compose.sh only accepts
# ghcr.io refs, so render from a copy that names the same digests on ghcr.io; the dry
# run never installs from this zip, verify-release.sh only checks what it holds.
jq '.images |= map(.ref = ("ghcr.io/charitonmedia/" + .name + "@" + .digest))' \
  "$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/$tag/digests.json" > "$work/render-digests.json"
(cd "$release_root" && bash scripts/release/render-compose.sh "$work/render-digests.json" "$work/core-source/compose.yaml" > "$work/release-compose.yaml" &&
  bash scripts/release/package-install.sh "$revision" "$work/release-compose.yaml" \
    "$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/$tag/togavsu-install-$tag.zip")
while read -r id; do
  src=$modules_dir/$id
  # Obtain the actual manifest version, then use a virtual candidate tag locally.
  version=$(release_data version "$src/package/togavsu-module.yaml")
  module_tag=v$version-rc.1
  release_data info "$src/package/togavsu-module.yaml" "$id" "$module_tag" >/dev/null
  repo=$ORG/togavsu-$id
  asset_dir=$LOCAL_RELEASES_DIR/assets/$repo/$module_tag
  mkdir -p "$asset_dir" "$LOCAL_RELEASES_DIR/sources/$repo"
  build_push "togavsu-$id" "$module_tag" "$src" Dockerfile > "$work/image.json"
  jq -n --arg tag "$module_tag" --arg revision "$(git -C "$src" rev-parse HEAD)" \
    --arg id "$id" --arg version "$version" --slurpfile images "$work/image.json" \
    '{tag:$tag,revision:$revision,signed:false,transparency_log:false,module:$id,version:$version,images:$images}' \
    > "$asset_dir/digests.json"
  # The local source tarball has the same leading directory as GitHub's tarball.
  mkdir -p "$work/archive/$id"
  cp -R "$src/package" "$work/archive/$id/package"
  tar -C "$work/archive" -czf "$LOCAL_RELEASES_DIR/sources/$repo/$module_tag.tar.gz" "$id"
  printf '%s %s\n' "$id" "$module_tag" >> "$work/module-tags"
done < "$work/ids"
env -u WORKDIR bash "$release_root/scripts/release/sign-release.sh" "$tag" "$work/module-tags"
# A second pass exercises skip-if-verified and immutable, byte-identical assets.
env -u WORKDIR bash "$release_root/scripts/release/sign-release.sh" "$tag" "$work/module-tags"
echo "PASS local release dry run: 18 images, 15 signed packages, verification and rerun"
