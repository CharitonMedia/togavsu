#!/usr/bin/env bash
# Usage: render-compose.sh <digests.json> [source-compose.yaml] > release-compose.yaml
# Keep the source byte-for-byte except the core/supervisor/Postgres image, build and index lines,
# and drop the optional source-built marketplace and scanner services. The category model
# (laya, laya-train) is pinned to the published togavsu-laya image by tag and digest; a
# record without togavsu-laya is refused (REL-08). The edge proxy (caddy) is pinned to the
# published togavsu-caddy image the same way.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
  echo "usage: $0 <digests.json> [source-compose.yaml]" >&2
  exit 1
fi
python3 - "$1" "${2:-$root/compose.yaml}" <<'PY'
import json
from pathlib import Path
import re
import sys


def refuse(message):
    sys.exit("render-compose refused: " + message)


record = json.loads(Path(sys.argv[1]).read_text())
tag = record.get("tag", "")
if not isinstance(tag, str) or not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.]+)?", tag):
    refuse("not a release tag")
refs = {}
for name in ("togavsu-core", "togavsu-supervisor", "togavsu-postgres"):
    images = [image for image in record["images"] if image.get("name") == name]
    if len(images) != 1:
        refuse("expected exactly one " + name)
    digest = images[0].get("digest", "")
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
        refuse("invalid digest for " + name)
    ref = "ghcr.io/charitonmedia/" + name + "@" + digest
    if images[0].get("ref") != ref:
        refuse("ref does not match digest for " + name)
    refs[name] = "ghcr.io/charitonmedia/" + name + ":" + tag + "@" + digest

channel = "candidate-index.json" if ".rc." in tag else "release-index.json"
url = "https://raw.githubusercontent.com/CharitonMedia/togavsu/release-index/" + channel
text = Path(sys.argv[2]).read_text()
seen = set()


def render(match):
    service, block = match.group(1), match.group(0)
    if service in seen:
        refuse("duplicate service " + service)
    seen.add(service)
    image = "togavsu-supervisor" if service == "supervisor" else "togavsu-core"
    if service in ("bootstrap", "postgres", "dbinit"):
        image = "togavsu-postgres"
    block, builds = re.subn(r"^    build:\n(?:^      [^\n]*\n)+", "", block, flags=re.M)
    block, images = re.subn(r"^    image: " + image + r":local$", "    image: " + refs[image], block, flags=re.M)
    if builds != 1 or images != 1:
        refuse("expected one local image and build section for " + service)
    if service == "supervisor":
        if "TOGAVSU_RELEASE_INDEX:" in block:
            refuse("source already sets TOGAVSU_RELEASE_INDEX")
        block, environments = re.subn(
            r"^    environment:\n",
            "    environment:\n      TOGAVSU_RELEASE_INDEX: ${TOGAVSU_RELEASE_INDEX:-" + url + "}\n",
            block, flags=re.M)
        if environments != 1:
            refuse("expected supervisor environment section")
    return block


text = re.sub(r"^  (core|migrate|supervisor|bootstrap|postgres|dbinit):\n(?:(?!^  \S|^\S)[^\n]*\n)*", render, text, flags=re.M)
if seen != {"core", "migrate", "supervisor", "bootstrap", "postgres", "dbinit"}:
    refuse("expected core, migrate, supervisor, bootstrap, postgres and dbinit services")
# The optional local marketplace builds from source, and no marketplace image is published,
# so the release compose leaves it out (with its comment block). Firms on a release use the
# marketplace address set in the admin page.
text, markets = re.subn(r"^(?:  #[^\n]*\n)*  togavsu-marketplace(?:-scanner)?:\n(?:(?!^  \S|^\S)[^\n]*\n)*", "", text, flags=re.M)
if markets != 2:
    refuse("expected marketplace and scanner services")
# The edge proxy is built from source for a source install; a release runs the published
# togavsu-caddy image, pinned by tag and digest like the core.
caddy = [image for image in record["images"] if image.get("name") == "togavsu-caddy"]
if len(caddy) != 1:
    refuse("expected exactly one togavsu-caddy")
digest = caddy[0].get("digest", "")
if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
    refuse("invalid digest for togavsu-caddy")
if caddy[0].get("ref") != "ghcr.io/charitonmedia/togavsu-caddy@" + digest:
    refuse("ref does not match digest for togavsu-caddy")
caddy_ref = "ghcr.io/charitonmedia/togavsu-caddy:" + tag + "@" + digest


def render_caddy(match):
    block = match.group(0)
    block, builds = re.subn(r"^    build:\n(?:^      [^\n]*\n)+", "", block, flags=re.M)
    block, images = re.subn(r"^    image: togavsu-caddy:local$", "    image: " + caddy_ref, block, flags=re.M)
    if builds != 1 or images != 1:
        refuse("expected one local image and build section for caddy")
    return block


text, caddies = re.subn(r"^  caddy:\n(?:(?!^  \S|^\S)[^\n]*\n)*", render_caddy, text, flags=re.M)
if caddies != 1:
    refuse("expected the caddy service")
laya = [image for image in record["images"] if image.get("name") == "togavsu-laya"]
if len(laya) != 1:
    refuse("expected exactly one togavsu-laya")
digest = laya[0].get("digest", "")
if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
    refuse("invalid digest for togavsu-laya")
if laya[0].get("ref") != "ghcr.io/charitonmedia/togavsu-laya@" + digest:
    refuse("ref does not match digest for togavsu-laya")
laya_ref = "ghcr.io/charitonmedia/togavsu-laya:" + tag + "@" + digest


def render_laya(match):
    block = match.group(0)
    block, builds = re.subn(r"^    build:\n(?:^      [^\n]*\n)+", "", block, flags=re.M)
    # Pinned like the core: no TOGAVSU_LAYA_IMAGE override in a release.
    block, images = re.subn(r"^    image: \$\{TOGAVSU_LAYA_IMAGE:-togavsu-laya:local\}$",
                            "    image: " + laya_ref, block, flags=re.M)
    if builds > 1 or images != 1:
        refuse("expected one local laya image")
    return block


text, layas = re.subn(r"^(?:  #[^\n]*\n)*  laya(?:-train)?:\n(?:(?!^  \S|^\S)[^\n]*\n)*", render_laya, text, flags=re.M)
if layas != 2:
    refuse("expected optional laya and laya-train services")
if re.search(r"^\s+build:", text, re.M) or ":local" in text:
    refuse("a build section or local image tag is left")
sys.stdout.write(text)
PY
