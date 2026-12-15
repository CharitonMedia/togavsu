#!/bin/sh
# Print the test image reference after building the editor and Word test environment.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
docker=${DOCKER:-docker}
core_image=togavsu-core:local
test_image=togavsu-core-test:local
if [ -n "${TOGAVSU_EDITOR_BASE_IMAGE:-}" ]; then
  core_image=$TOGAVSU_EDITOR_BASE_IMAGE
  expected_id=${TOGAVSU_EDITOR_BASE_IMAGE_ID:?missing tagged editor base image ID}
  actual_id=$("$docker" image inspect --format '{{.Id}}' "$core_image")
  if [ "$actual_id" != "$expected_id" ]; then
    echo "the editor test base does not match the tagged acceptance build" >&2
    exit 1
  fi
  test_image=togavsu-core-test:${core_image#*:}
elif ! "$docker" image inspect "$core_image" >/dev/null 2>&1; then
  sh "$root/scripts/ci/build-core-image.sh" >&2
fi
"$docker" build -q -f "$root/deploy/core-test.Dockerfile" --build-arg "CORE_IMAGE=$core_image" \
  -t "$test_image" "$root" >/dev/null
printf '%s\n' "$test_image"
