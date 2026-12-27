#!/usr/bin/env bash
# Release gate (PRD 2, 3, 12): the release tag's core, supervisor, Postgres, Caddy and optional
# Laya runtime (togavsu-laya) images on ghcr.io/charitonmedia verify with cosign against the Togavsu
# release public key, deploy/release/cosign.pub, which the supervisor image also ships at
# /usr/share/togavsu/cosign.pub (compose.yaml COSIGN_KEY) and checks every update
# against.
#
# Signing, as decided on 2026-11-12: the release private key is kept off GitHub, on the
# integration lead's machine. No repository secret holds it; the release workflow
# (.github/workflows/release.yml) only builds, pushes and records digests, and
# attaches signatures made elsewhere. Release signatures are not written to the public
# transparency log, so verification passes --insecure-ignore-tlog=true; that skips only
# the log lookup, never the signature check against the release key.
#
# It fails, never passes, when the key is missing, the revision carries no release tag,
# an image is missing or unsigned, the supervisor image ships a different key, or the
# install zip lacks compose.yaml, a file that compose.yaml mounts, or a release key.
# Nothing here can sign.
#
# Access split: signing (sign-release.sh) authenticates to GitHub with `gh` and reads
# private key files from $HOME/.local/share/togavsu-release/ on the signing machine.
# Public verification here fetches each module package URL with unauthenticated curl,
# so it can only download assets from public module repositories. If a module
# repository stays private (the module key and repo visibility decision rests with
# Patrick), its package URL cannot be reached by this unauthenticated public fetch and
# public package verification stays pending until Patrick's decision changes access.
# No visibility change, credential upload or publication is made here.
# The acceptance map historically invokes this through sh.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
source "$(dirname -- "$0")/lib-release.sh"
export GIT_NO_REPLACE_OBJECTS=1
[[ $# == 0 ]] || release_fail "usage: TOGAVSU_RELEASE_TAG=<tag> verify-release.sh"
tag=${TOGAVSU_RELEASE_TAG:-$(git -C "$release_root" describe --tags --exact-match HEAD 2>/dev/null || true)}
if [[ -z $tag ]]; then
  echo "PENDING signed release: $(git -C "$release_root" rev-parse HEAD) carries no release tag; the integration lead publishes and signs it off GitHub"
  exit 3
fi
release_tag "$tag" || release_fail "not a release tag: $tag"
if [[ ${TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK:-0} == 1 && -z ${LOCAL_RELEASES_DIR:-} ]]; then
  release_fail "skill check may only be skipped for a local dry run"
fi
tested_revision=$(git -C "$release_root" rev-parse --verify HEAD) || release_fail "cannot identify tested revision"
if [[ ${TOGAVSU_RELEASE_ACCEPTANCE:-0} == 1 || -z ${LOCAL_RELEASES_DIR:-} ]]; then
  tagged_revision=$(git -C "$release_root" rev-parse --verify "refs/tags/$tag^{commit}" 2>/dev/null) \
    || release_fail "release tag does not match tested revision"
  [[ $tagged_revision == "$tested_revision" ]] || release_fail "release tag does not match tested revision"
  published_revision=$(sh "$release_root/scripts/release/published-tag-revision.sh" "$tag") \
    || release_fail "could not resolve the public GitHub tag $tag"
  [[ $published_revision == "$tested_revision" ]] || release_fail "the public GitHub tag does not match the tested revision"
fi
if [[ ${TOGAVSU_RELEASE_ACCEPTANCE:-0} == 1 ]]; then
  ORG=CharitonMedia
  REGISTRY=ghcr.io/charitonmedia
  export GH_HOST=github.com
  unset COSIGN_REPOSITORY
  [[ ${TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK:-0} != 1 && -z ${LOCAL_RELEASES_DIR:-} ]] \
    || release_fail "release acceptance does not allow local dry-run settings"
  [[ -z ${COSIGN_REGISTRY_FLAGS:-} ]] || release_fail "release acceptance does not allow Cosign flag overrides"
  (cd "$release_root" && python3 scripts/release/integrated_release.py "$tested_revision") \
    || release_fail "release acceptance requires the integrated release on public main"
  COSIGN_BIN=$(python3 -I "$release_root/scripts/release/pinned_cosign.py" "$COSIGN_BIN") \
    || release_fail "release acceptance requires the checksum-pinned Cosign binary"
  release_require curl
fi
# Draft release assets need a signed-in gh with access to the release. A job without
# a token cannot read them, so the gate stays pending there.
if [[ $GH == gh && ${GITHUB_ACTIONS:-} == true && -z ${GH_TOKEN:-} && -z ${GITHUB_TOKEN:-} ]]; then
  echo "PENDING signed release: this job has no GitHub token to read the $tag release assets; the integration lead verifies on the signing machine"
  exit 3
fi
docker=${DOCKER:-docker}
release_require "$COSIGN_BIN" "$docker" "$GH" python3 jq
release_work
trap 'rm -rf -- "$work"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
if [[ -z ${LOCAL_RELEASES_DIR:-} ]]; then
  RELEASE_PUBLIC_KEY=$work/cosign.pub
  MODULE_PUBLIC_KEY=$work/module-key.pub
  git -C "$release_root" show "$tested_revision:deploy/release/cosign.pub" > "$RELEASE_PUBLIC_KEY" \
    || release_fail "the release tag is missing deploy/release/cosign.pub"
  git -C "$release_root" show "$tested_revision:deploy/release/module-key.pub" > "$MODULE_PUBLIC_KEY" \
    || release_fail "the release tag is missing deploy/release/module-key.pub"
fi
if [[ ${TOGAVSU_RELEASE_ACCEPTANCE:-0} == 1 ]]; then
  release_gh release view "$tag" --repo "github.com/$ORG/togavsu" --json tagName,isDraft,publishedAt > "$work/release.json"
  jq -e --arg tag "$tag" '.tagName == $tag and .isDraft == false and (.publishedAt | strings | length > 0)' \
    "$work/release.json" >/dev/null || release_fail "the $tag release must be published"
fi
release_download "$ORG/togavsu" "$tag" digests.json "$work/core"
jq -e --arg revision "$tested_revision" '.revision == $revision' "$work/core/digests.json" >/dev/null \
  || release_fail "published digests record a different source revision"
release_data digests "$work/core/digests.json" "$tag" "$REGISTRY" '' > "$work/core/images"
[[ -s $RELEASE_PUBLIC_KEY ]] || release_fail "deploy/release/cosign.pub (the Togavsu release public key) is missing"
[[ -s $MODULE_PUBLIC_KEY ]] || release_fail "deploy/release/module-key.pub is missing"
# Use the verifier built from the same committed tree as the release keys.
if [[ -z ${LOCAL_RELEASES_DIR:-} ]]; then
  release_require go tar
  mkdir -- "$work/tagged-source" "$work/bin"
  git -C "$release_root" archive "$tested_revision" | tar -x -C "$work/tagged-source"
  TOGAVSU_MODULE_BIN=$work/bin/togavsu-module
  (cd "$work/tagged-source" && GOFLAGS= GOENV=off GOWORK=off GOTOOLCHAIN=local \
    go build -o "$TOGAVSU_MODULE_BIN" ./cmd/togavsu-module) || release_fail "cannot build the tagged togavsu-module verifier"
elif ! command -v "$TOGAVSU_MODULE_BIN" >/dev/null; then
  release_require go
  (cd "$release_root" && go build -o "$work/bin/togavsu-module" ./cmd/togavsu-module) || release_fail "cannot build togavsu-module"
  TOGAVSU_MODULE_BIN=$work/bin/togavsu-module
fi
# Only the local dry run may omit the skill before its source PR is merged.
if [[ ${TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK:-0} == 1 ]]; then
  echo "SKIP setup skill check: local dry run has no skills/togavsu-setup tree"
else
  release_download "$ORG/togavsu" "$tag" togavsu-setup-skill.zip "$work/core"
  skill_args=()
  if [[ ${TOGAVSU_RELEASE_ACCEPTANCE:-0} == 1 ]]; then
    (cd "$release_root" && bash "$release_root/scripts/release/package-skill.sh" "$tested_revision" "$work/tagged-skill.zip")
    skill_args=("$work/tagged-skill.zip")
  fi
  python3 - "$work/core/togavsu-setup-skill.zip" "${skill_args[@]}" <<'PY'
import sys
import zipfile

try:
    with zipfile.ZipFile(sys.argv[1]) as archive:
        skill = archive.getinfo('togavsu-setup/SKILL.md')
        if skill.is_dir():
            raise ValueError('SKILL.md must be a file')
        archive.read(skill)
        if len(sys.argv) > 2:
            with zipfile.ZipFile(sys.argv[2]) as expected:
                if sorted(archive.namelist()) != sorted(expected.namelist()) or any(
                    archive.getinfo(name).file_size != expected.getinfo(name).file_size
                    or archive.getinfo(name).external_attr != expected.getinfo(name).external_attr
                    or archive.read(name) != expected.read(name)
                    for name in expected.namelist()
                ):
                    raise ValueError('the published setup skill differs from the tagged source')
except (OSError, KeyError, ValueError, zipfile.BadZipFile) as error:
    sys.exit('release refused: togavsu-setup-skill.zip must contain readable togavsu-setup/SKILL.md: ' + str(error))
print('verified togavsu-setup-skill.zip contains togavsu-setup/SKILL.md')
PY
fi
# INSTALL.md step 1 installs from this zip, so it must hold the release compose.yaml and
# every ./deploy file that compose.yaml mounts, plus both release public keys.
install_zip=togavsu-install-$tag.zip
release_download "$ORG/togavsu" "$tag" "$install_zip" "$work/core"
if [[ -z ${LOCAL_RELEASES_DIR:-} ]]; then
  release_download "$ORG/togavsu" "$tag" compose.yaml "$work/core"
  python3 "$release_root/scripts/release/verify_install_package.py" \
    "$release_root" "$tested_revision" "$work/core" "$work/core/$install_zip" "$work/core/compose.yaml"
fi
python3 - "$work/core/$install_zip" "$install_zip" <<'PY'
import re
import sys
import zipfile

name = sys.argv[2]


def refuse(message):
    sys.exit('release refused: ' + name + ' ' + message)


def read(archive, path):
    try:
        info = archive.getinfo(path)
    except KeyError:
        refuse('is missing ' + path)
    if info.is_dir():
        refuse('holds ' + path + ' as a folder, not a file')
    return archive.read(info)


try:
    with zipfile.ZipFile(sys.argv[1]) as archive:
        compose = read(archive, 'togavsu/compose.yaml').decode()
        if re.search(r'^\s+build:', compose, re.M) or ':local' in compose:
            refuse('holds a compose.yaml that still builds images')
        mounts = sorted(set(re.findall(r'^\s*-\s*(\./[^:\s]+):', compose, re.M)))
        if not mounts:
            refuse('holds a compose.yaml with no ./deploy mounts')
        for mount in mounts:
            if not mount.startswith('./deploy/') or '..' in mount.split('/'):
                refuse('holds a compose.yaml that mounts ' + mount + ' from outside deploy/')
        wanted = [mount[2:] for mount in mounts] + ['deploy/release/cosign.pub', 'deploy/release/module-key.pub']
        for path in wanted:
            read(archive, 'togavsu/' + path)
except (OSError, UnicodeDecodeError, zipfile.BadZipFile) as error:
    refuse('is not a readable zip: ' + str(error))
print('verified ' + name + ' holds compose.yaml and its ' + str(len(mounts)) + ' mounted deploy files and both release keys')
PY
platform=()
if [[ -z ${LOCAL_RELEASES_DIR:-} ]]; then
  platform=(--platform linux/amd64)
fi
while read -r image ref _; do
  if [[ ${TOGAVSU_RELEASE_ACCEPTANCE:-0} == 1 ]]; then
    sh "$release_root/scripts/release/verify-public-image.sh" "$ref" \
      || release_fail "core release image is not publicly pullable at its recorded digest: $ref"
  fi
  release_verify_image "$ref"
  if [[ -z ${LOCAL_RELEASES_DIR:-} ]]; then
    "$docker" pull --platform linux/amd64 "$ref" >/dev/null
    image_revision=$("$docker" image inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$ref")
    [[ $image_revision == "$tested_revision" ]] || release_fail "signed image $image does not record the tested revision"
  fi
  if [[ $image == togavsu-supervisor ]]; then supervisor_ref=$ref; fi
  echo "verified $ref"
done < "$work/core/images"
"$docker" run --rm "${platform[@]}" --entrypoint cat --name "${RELEASE_CONTAINER_PREFIX:-togavsu-release}-verify-$$" \
  "$supervisor_ref" /usr/share/togavsu/cosign.pub > "$work/shipped.pub"
cmp -s "$work/shipped.pub" "$RELEASE_PUBLIC_KEY" || release_fail "the $tag supervisor image ships a different cosign.pub"
release_download "$ORG/togavsu" "$tag" modules.json "$work/core"
release_data index "$work/core/modules.json" "$tag" "$ORG" "$REGISTRY"
jq -r '.modules[] | [.id,.repo,.tag,.version,.image,.digest,.package,.package_sha256,.package_url] | @tsv' \
  "$work/core/modules.json" > "$work/modules"
verify_public_module() {
  local ref=$1 url=$2 sha=$3
  curl --disable --fail --silent --show-error --location --proto '=https' --proto-redir '=https' --max-time 90 \
    --output "$work/public-package" "$url" || release_fail "module package is not publicly downloadable: $url"
  [[ $(release_data sha256 "$work/public-package") == "$sha" ]] \
    || release_fail "public module package SHA-256 mismatch: $url"
  sh "$release_root/scripts/release/verify-public-image.sh" "$ref" \
    || release_fail "module image is not publicly pullable at its recorded digest: $ref"
}
while IFS=$'\t' read -r id repo module_tag version ref digest package sha package_url; do
  if [[ ${TOGAVSU_RELEASE_ACCEPTANCE:-0} == 1 ]]; then
    verify_public_module "$ref" "$package_url" "$sha"
  fi
  release_verify_image "$ref"
  release_download "$repo" "$module_tag" "$package" "$work/$id"
  file=$work/$id/$package
  [[ $(release_data sha256 "$file") == "$sha" ]] || release_fail "$repo $package SHA-256 mismatch"
  "$TOGAVSU_MODULE_BIN" verify -pub "$MODULE_PUBLIC_KEY" -file "$file"
  release_data package "$file" "$id" "$version" "${ref%@*}" "$digest"
  release_download "$ORG/togavsu" "$tag" "$package" "$work/core-packages"
  cmp -s "$work/core-packages/$package" "$file" || release_fail "$ORG/togavsu $tag $package differs from the $repo release asset"
  echo "verified $ref and $package"
done < "$work/modules"
if [[ ${TOGAVSU_RELEASE_ACCEPTANCE:-0} == 1 && -n ${TOGAVSU_RELEASE_VERIFICATION_RESULT:-} ]]; then
  jq -n --arg tag "$tag" --arg revision "$tested_revision" \
    --arg archive "$(release_data sha256 "$work/core/$install_zip")" \
    --arg skill "$(release_data sha256 "$work/core/togavsu-setup-skill.zip")" \
    --arg modules "$(release_data sha256 "$work/core/modules.json")" \
    --slurpfile release "$work/release.json" --slurpfile digests "$work/core/digests.json" \
    '{release_tag: $tag, tested_revision: $revision, install_zip_sha256: $archive,
      setup_skill_sha256: $skill, module_index_sha256: $modules,
      published_release: $release[0], verified_image_digests: ($digests[0].images | map({key: .name, value: .digest}) | from_entries)}' \
    > "$TOGAVSU_RELEASE_VERIFICATION_RESULT"
fi
image_count=$(wc -l < "$work/core/images")
module_count=$(wc -l < "$work/modules")
echo "release $tag: all $((image_count + module_count)) images and $module_count packages verify on the core and module releases; the supervisor ships the release key; the install zip is complete"
