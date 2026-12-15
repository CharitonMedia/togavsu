#!/bin/sh
# Refuse a public-demo image in fresh-install/release acceptance. Both checks
# are mandatory: the running binary and the exact image that launched it.
# Usage: sh scripts/release/check-non-demo.sh https://localhost IMAGE_ID
set -eu
base=${1:?installation URL required}
image=${2:?shipped core image id required}
docker=${DOCKER:-docker}
curl -skf "$base/api/v1/health" | python3 -c '
import json
import sys
if json.load(sys.stdin).get("demo") is not False:
    sys.exit("release health must report demo false")
'
label=$("$docker" image inspect --format '{{index .Config.Labels "togavsu.demo"}}' "$image")
if [ "$label" != false ]; then
  echo "release image togavsu.demo label must be false (was $label)" >&2
  exit 1
fi
echo "release core health and image label both report demo false"
