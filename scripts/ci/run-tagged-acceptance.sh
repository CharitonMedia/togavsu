#!/bin/sh
# Build from the tested Git tree and give its acceptance runner the exact image's tools.
set -eu

tag=${TOGAVSU_RELEASE_TAG:?set TOGAVSU_RELEASE_TAG to the checked-out release tag}
revision=$(git rev-parse --verify HEAD)
tagged=$(git rev-parse --verify "refs/tags/$tag^{commit}")
if ! status=$(git status --porcelain); then
  echo "Cannot establish a clean checkout of $tag" >&2
  exit 1
fi
if [ "$revision" != "$tagged" ] || [ -n "$status" ]; then
  echo "Tagged acceptance requires a clean checkout of $tag" >&2
  exit 1
fi
if ! git cat-file -e "$revision:scripts/ci/run-tagged-acceptance.sh" 2>/dev/null; then
  echo "Select a release tag that contains the certification tooling" >&2
  exit 1
fi

if ! python3 -c 'import sys; sys.exit(sys.version_info < (3, 11))'; then
  echo "Tagged acceptance requires Python 3.11 or later" >&2
  exit 1
fi

# Clear inherited paths before building and extracting editor tools.
unset TOGAVSU_ROOT TOGAVSU_WORDCRAFT_CLI TOGAVSU_CORE_TOOLS TOGAVSU_EDITOR_DIST TOGAVSU_REQUIRE_WORDCRAFT_CLI
unset TOGAVSU_TAGGED_IMAGE_RECEIPT TOGAVSU_CORE_IMAGE TOGAVSU_BACKUP_CORE_IMAGE TOGAVSU_BACKUP_CORE_IMAGE_ID
unset TOGAVSU_EDITOR_BASE_IMAGE TOGAVSU_EDITOR_BASE_IMAGE_ID
docker=${DOCKER:-docker}
export DOCKER_DEFAULT_PLATFORM=linux/amd64
work=$(mktemp -d "${TMPDIR:-/tmp}/togavsu-acceptance.XXXXXXXX")
backup_image=togavsu-core:acceptance-${work##*.}
container=
cleanup() {
  if [ -n "$container" ]; then
    "$docker" rm "$container" >/dev/null || true
  fi
  "$docker" image rm "togavsu-core-test:${backup_image#*:}" "$backup_image" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

checkout=$work/checkout
git clone --quiet --shared --no-checkout -- "$(pwd)" "$checkout"
git -C "$checkout" checkout --quiet --detach "$revision"

# Preserve a caller's relative output path before entering the fresh checkout.
case "${TOGAVSU_ACCEPTANCE_OUT:-}" in
  ""|/*) ;;
  *) export TOGAVSU_ACCEPTANCE_OUT="$(pwd)/$TOGAVSU_ACCEPTANCE_OUT" ;;
esac
cd "$checkout"
git archive --format=tar "$revision" > "$work/source.tar"
"$docker" build --platform linux/amd64 -f deploy/core.Dockerfile -t togavsu-core:local -t "$backup_image" \
  --label "org.opencontainers.image.revision=$revision" --iidfile "$work/core-image.id" - < "$work/source.tar"
mkdir "$work/tools"
image_id=$(cat "$work/core-image.id")
container=$("$docker" create "$image_id")
"$docker" cp "$container:/usr/local/bin/wordcraft-cli" "$work/tools/wordcraft-cli"
"$docker" cp "$container:/usr/share/togavsu/editor" "$work/tools/editor"
"$docker" rm "$container" >/dev/null
container=
test -x "$work/tools/wordcraft-cli"
test -f "$work/tools/editor/index.html"

export TOGAVSU_TAGGED_IMAGE_RECEIPT="$work/tagged-image"
printf '%s\n' "$tag" "$revision" "$image_id" > "$TOGAVSU_TAGGED_IMAGE_RECEIPT"
export TOGAVSU_BACKUP_CORE_IMAGE="$backup_image" TOGAVSU_BACKUP_CORE_IMAGE_ID="$image_id"
export TOGAVSU_EDITOR_BASE_IMAGE="$backup_image" TOGAVSU_EDITOR_BASE_IMAGE_ID="$image_id"
export TOGAVSU_CORE_TOOLS="$work/tools"
export TOGAVSU_WORDCRAFT_CLI="$work/tools/wordcraft-cli" TOGAVSU_EDITOR_DIST="$work/tools/editor"
export TOGAVSU_REQUIRE_WORDCRAFT_CLI=1
sh scripts/ci/full-acceptance.sh "$@"
