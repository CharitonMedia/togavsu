#!/usr/bin/env bash
# Verify an image and update a local channel file. Git operations belong to the workflow.
# Usage: publish-index.sh <tag> <public|candidate> <digests.json> <index-directory>
# Optional COSIGN_BIN and RELEASE_KEY have the same meaning as in attach-signature.sh.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
if [ "$#" -ne 4 ]; then
  echo "usage: $0 <tag> <public|candidate> <digests.json> <index-directory>" >&2
  exit 1
fi
python3 - "$@" "${COSIGN_BIN:-cosign}" "${RELEASE_KEY:-$root/deploy/release/cosign.pub}" <<'PY'
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


def refuse(message):
    sys.exit("publish-index refused: " + message)


def semver(version):
    # Numeric prerelease identifiers compare numerically, text identifiers lexically;
    # a stable release sorts after every prerelease of the same major.minor.patch.
    number = r"(?:0|[1-9][0-9]*)"
    match = re.fullmatch(rf"({number})\.({number})\.({number})(?:-([0-9A-Za-z.-]+))?", version)
    if not match:
        refuse("invalid semver: " + version)
    prerelease = match[4]
    identifiers = []
    if prerelease is not None:
        for part in prerelease.split("."):
            if not part or (part.isdigit() and len(part) > 1 and part.startswith("0")):
                refuse("invalid semver: " + version)
            identifiers.append((0, int(part)) if part.isdigit() else (1, part))
    return tuple(map(int, match.group(1, 2, 3))), prerelease is None, tuple(identifiers)


def candidate_rank(version):
    # X.Y.Z-alpha.N.rc.M ranks as (X.Y.Z-alpha.N, before final, M); a final ranks after its rcs.
    match = re.fullmatch(r"(.+)\.rc\.([1-9][0-9]*)", version)
    if match:
        return semver(match[1]), 0, int(match[2])
    return semver(version), 1, 0


def read_json(path):
    try:
        return json.loads(path.read_text())
    except (OSError, ValueError) as error:
        refuse(f"cannot read {path}: {error}")


tag, channel, digests_path, output_dir, cosign, key = sys.argv[1:]
if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.]+)?", tag):
    refuse("not a release tag: " + tag)
version = tag[1:]
new_version = semver(version)
if channel not in ("public", "candidate"):
    refuse("channel must be public or candidate")
if channel == "public" and re.search(r"\.rc\.[0-9]+$", version):
    refuse(f"{tag} is a release candidate; candidates publish only to the candidate channel")
record = read_json(Path(digests_path))
if not isinstance(record, dict) or record.get("tag") != tag or not isinstance(record.get("images"), list):
    refuse("digests.json does not record this tag")
images = [image for image in record["images"] if isinstance(image, dict) and image.get("name") == "togavsu-core"]
if len(images) != 1:
    refuse("digests.json must record exactly one core image")
image = images[0]
digest = image.get("digest")
if not isinstance(digest, str) or not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
    refuse("invalid core digest")
ref = "ghcr.io/charitonmedia/togavsu-core@" + digest
if image.get("ref") != ref:
    refuse("core ref does not match its digest and release registry")
try:
    subprocess.run([cosign, "verify", "--key", key, "--insecure-ignore-tlog=true", ref], check=True)
except (OSError, subprocess.CalledProcessError) as error:
    refuse(f"core signature did not verify: {error}")

directory = Path(output_dir)
target = directory / ("release-index.json" if channel == "public" else "candidate-index.json")
if target.exists():
    current = read_json(target)
    if (not isinstance(current, dict) or set(current) != {"image", "version"}
            or not isinstance(current["version"], str)
            or not isinstance(current["image"], str)
            or not re.fullmatch(r"ghcr.io/charitonmedia/togavsu-core@sha256:[0-9a-f]{64}", current["image"])):
        refuse("invalid current channel file")
    old_version = semver(current["version"])
    if current["image"] == ref:
        print(f"{target}: same digest, already published")
        sys.exit(0)
    # Both channels only move forward. The public channel uses semver order. Release
    # candidates are tagged X.Y.Z-alpha.N.rc.M, which semver sorts after X.Y.Z-alpha.N,
    # so the candidate channel orders each rc before its own final: rc.1, rc.2, then the
    # final, then the next line's rc.1. Testers can move from rc builds to the final,
    # never back to an older build whose migrations their database has passed.
    if channel == "public" and new_version <= old_version:
        refuse(f"{version} is not newer than {current['version']}")
    if channel == "candidate" and candidate_rank(version) <= candidate_rank(current["version"]):
        refuse(f"{version} is not newer than {current['version']} on the candidate channel")

directory.mkdir(parents=True, exist_ok=True)
temporary = None
try:
    with tempfile.NamedTemporaryFile(mode="w", dir=directory, delete=False) as output:
        temporary = output.name
        json.dump({"image": ref, "version": version}, output, separators=(",", ":"))
        output.write("\n")
    os.replace(temporary, target)
finally:
    if temporary and os.path.exists(temporary):
        os.unlink(temporary)
print(f"{target}: published {version}")
PY
