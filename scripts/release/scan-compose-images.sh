#!/usr/bin/env bash
# Usage: scan-compose-images.sh <digests.json> <release-compose.yaml>
#
# Run the release scan check on every image the release compose.yaml names that Togavsu
# doesn't build (none today; a later one is caught here). Each one must be pinned by digest. The images
# digests.json records are skipped here; the release workflow scans those as it builds
# them. It scans every image before it fails, so one run shows every problem.
# Env: TOGAVSU_SCAN_IMAGE (tests: a stand-in for scan-image.sh).
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
if [ "$#" -ne 2 ]; then
  echo "usage: $0 <digests.json> <release-compose.yaml>" >&2
  exit 2
fi
scan=${TOGAVSU_SCAN_IMAGE:-$root/scripts/release/scan-image.sh}
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
python3 - "$1" "$2" > "$work/images" <<'PY'
import json
from pathlib import Path
import re
import sys

built = set()
for image in json.loads(Path(sys.argv[1]).read_text())["images"]:
    built.add(image["ref"])
others = []
for found in re.findall(r"^\s+image:\s*(\S+)\s*(?:#.*)?$", Path(sys.argv[2]).read_text(), re.M):
    image = found.strip("\"'")
    # name:tag@digest and name@digest are the same image; a registry port stays in the name.
    name, _, digest = image.partition("@")
    if ":" in name.rsplit("/", 1)[-1]:
        name = name.rsplit(":", 1)[0]
    if re.fullmatch(r"sha256:[0-9a-f]{64}", digest) and name + "@" + digest in built:
        continue
    if image not in others:
        others.append(image)
print("\n".join(others))
PY
failed=0
count=0
while read -r image; do
  image=${image%$'\r'}
  [ -n "$image" ] || continue
  count=$((count + 1))
  case $image in
    *@sha256:*) bash "$scan" "$image" || failed=1 ;;
    *) echo "scan-image: FAIL $image: the release compose.yaml must pin it by digest (name:tag@sha256:...)" >&2; failed=1 ;;
  esac
done < "$work/images"
[ "$failed" -eq 0 ] || exit 1
echo "scanned $count image(s) the release installs but Togavsu doesn't build"
