#!/usr/bin/env bash
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
python3 - "$work" <<'PY'
import json
from pathlib import Path
import sys

work = Path(sys.argv[1])
for tag, channel in (("v1.0.0-alpha.1", "public"), ("v1.0.0-alpha.1.rc.2", "candidate")):
    images = []
    for name, hex_digit in (("togavsu-core", "a"), ("togavsu-supervisor", "b"), ("togavsu-postgres", "d")):
        digest = "sha256:" + hex_digit * 64
        images.append({"name": name, "digest": digest, "ref": "ghcr.io/charitonmedia/" + name + "@" + digest})
    # Every release lists the category model image; a record without it is refused.
    digest = "sha256:" + "c" * 64
    images.append({"name": "togavsu-laya", "digest": digest, "ref": "ghcr.io/charitonmedia/togavsu-laya@" + digest})
    # The edge proxy is a release image too. It goes before laya: the laya faults below edit the last image.
    digest = "sha256:" + "e" * 64
    images.insert(-1, {"name": "togavsu-caddy", "digest": digest, "ref": "ghcr.io/charitonmedia/togavsu-caddy@" + digest})
    (work / (channel + ".json")).write_text(json.dumps({"tag": tag, "images": images}))
PY
for channel in public candidate; do
  bash "$root/scripts/release/render-compose.sh" "$work/$channel.json" > "$work/$channel.yaml"
done
python3 - "$root" "$work" <<'PY'
import json
from pathlib import Path
import re
import subprocess
import sys

root, work = map(Path, sys.argv[1:])
source = (root / "compose.yaml").read_text()
scanner = re.search(r"^  togavsu-marketplace-scanner:\n(?:(?!^  \S|^\S)[^\n]*\n)*", source, re.M)[0]
assert "scannersecrets:/scannersecrets:ro" in scanner
assert "marketsecrets" not in scanner
assert "TOKEN_FILE: /scannersecrets/scanner_token" in scanner
assert "networks: [marketplace_scanner]" in scanner
assert "  marketplace_scanner: {}" in source
for channel in ("public", "candidate"):
    rendered = (work / (channel + ".yaml")).read_text()
    expected = source
    for name, dockerfile, count in (("togavsu-core", "deploy/core.Dockerfile", 2), ("togavsu-supervisor", "Dockerfile", 1),
                                    ("togavsu-postgres", "deploy/postgres/Dockerfile", 3)):
        record = json.loads((work / (channel + ".json")).read_text())
        ref = next(image["ref"] for image in record["images"] if image["name"] == name)
        ref = ref.replace("@", ":" + record["tag"] + "@", 1)
        old = f"    build:\n      context: .\n      dockerfile: {dockerfile}\n    image: {name}:local\n"
        assert expected.count(old) == count
        expected = expected.replace(old, f"    image: {ref}\n")
        assert rendered.count(f"    image: {ref}\n") == count
    filename = "release-index.json" if channel == "public" else "candidate-index.json"
    index_line = "      TOGAVSU_RELEASE_INDEX: ${TOGAVSU_RELEASE_INDEX:-https://raw.githubusercontent.com/CharitonMedia/togavsu/release-index/" + filename + "}\n"
    # Independent expected edit at the supervisor's first environment key.
    expected = expected.replace("      SUPERVISOR_TOKEN_FILE:", index_line + "      SUPERVISOR_TOKEN_FILE:", 1)
    start = expected.index("  # Optional marketplace beside the firm stack")
    end = expected.index("\nvolumes:\n") + 1
    assert "  togavsu-marketplace:\n" in expected[start:end]
    expected = expected[:start] + expected[end:]
    ref = next(image["ref"] for image in record["images"] if image["name"] == "togavsu-caddy")
    ref = ref.replace("@", ":" + record["tag"] + "@", 1)
    old = "    build:\n      context: ./deploy/caddy\n    image: togavsu-caddy:local\n"
    assert expected.count(old) == 1
    expected = expected.replace(old, f"    image: {ref}\n")
    assert rendered.count(f"    image: {ref}\n") == 1
    block = re.search(r"^  caddy:\n(?:(?!^  \S|^\S)[^\n]*\n)*", rendered, re.M)[0]
    assert ":local" not in block and "    build:" not in block and f"    image: {ref}\n" in block
    laya = [image for image in record["images"] if image["name"] == "togavsu-laya"]
    assert len(laya) == 1
    ref = laya[0]["ref"].replace("@", ":" + record["tag"] + "@", 1)
    old = "    build:\n      context: ./deploy/laya\n      dockerfile: Dockerfile\n"
    assert expected.count(old) == 1
    expected = expected.replace(old, "")
    assert expected.count("image: ${TOGAVSU_LAYA_IMAGE:-togavsu-laya:local}\n") == 2
    expected = expected.replace("image: ${TOGAVSU_LAYA_IMAGE:-togavsu-laya:local}\n", "image: " + ref + "\n")
    assert rendered.count("    image: " + ref + "\n") == 2
    assert "TOGAVSU_LAYA_IMAGE" not in rendered
    for service in ("laya", "laya-train"):
        block = re.search(r"^  " + service + r":\n(?:(?!^  \S|^\S)[^\n]*\n)*", rendered, re.M)[0]
        assert ":local" not in block and "    build:" not in block, service
    (work / (channel + ".expected.yaml")).write_text(expected)
    for service in ("core", "migrate", "supervisor", "bootstrap", "postgres", "dbinit"):
        block = re.search(r"^  " + service + r":\n(?:(?!^  \S|^\S)[^\n]*\n)*", rendered, re.M)[0]
        assert ":local" not in block and "    build:" not in block, service
        assert ":" + record["tag"] + "@sha256:" in block, service
    # The database and the two one-shots that use its tools run the published Postgres image.
    postgres_ref = "ghcr.io/charitonmedia/togavsu-postgres:" + record["tag"] + "@sha256:" + "d" * 64
    for service in ("bootstrap", "postgres", "dbinit"):
        block = re.search(r"^  " + service + r":\n(?:(?!^  \S|^\S)[^\n]*\n)*", rendered, re.M)[0]
        assert "    image: " + postgres_ref + "\n" in block, service
    assert not re.search(r"^\s*image:\s*postgres:", rendered, re.M)
    assert index_line in rendered
    assert "TOGAVSU_MODULE_NETWORK: ${COMPOSE_PROJECT_NAME:-togavsu}_modules" in rendered
    assert "TOGAVSU_CATEGORY_MODEL_NETWORK: ${COMPOSE_PROJECT_NAME:-togavsu}_decision_private" in rendered
    assert "name: ${COMPOSE_PROJECT_NAME:-togavsu}_decision_private" in rendered
    assert 'com.docker.network.bridge.inhibit_ipv4: "true"' in rendered
    assert "networks:\n  modules:\n    internal: true" in rendered
    for service in ("core", "postgres"):
        block = re.search(r"^  " + service + r":\n(?:(?!^  \S|^\S)[^\n]*\n)*", rendered, re.M)[0]
        expected_networks = "networks: [default, modules]" if service == "postgres" else "networks:\n      default: {}\n      modules:\n        aliases: [togavsu-core-modules]"
        assert expected_networks in block, service
    # The source-built marketplace service and its comment block are left out of a release.
    assert "togavsu-marketplace:\n" not in rendered
    assert "togavsu-marketplace-scanner:\n" not in rendered
    assert not re.search(r"^\s+build:", rendered, re.M) and ":local" not in rendered

def postgres_image(record):
    return next(image for image in record["images"] if image["name"] == "togavsu-postgres")


for fault in ("missing", "duplicate", "invalid-digest", "foreign-registry", "wrong-tag", "laya-twice", "laya-foreign", "laya-missing", "laya-invalid-digest",
              "postgres-missing", "postgres-twice", "postgres-foreign", "postgres-invalid-digest"):
    record = json.loads((work / ("candidate.json" if fault.startswith("laya") else "public.json")).read_text())
    if fault == "laya-missing":
        record["images"] = [image for image in record["images"] if image["name"] != "togavsu-laya"]
    elif fault == "laya-invalid-digest":
        record["images"][-1]["digest"] = "sha256:bad"
    elif fault == "laya-twice":
        record["images"].append(dict(record["images"][-1]))
    elif fault == "laya-foreign":
        record["images"][-1]["ref"] = record["images"][-1]["ref"].replace("charitonmedia", "foreign")
    elif fault == "postgres-missing":
        record["images"] = [image for image in record["images"] if image["name"] != "togavsu-postgres"]
    elif fault == "postgres-twice":
        record["images"].append(dict(postgres_image(record)))
    elif fault == "postgres-foreign":
        postgres_image(record)["ref"] = postgres_image(record)["ref"].replace("charitonmedia", "foreign")
    elif fault == "postgres-invalid-digest":
        postgres_image(record)["digest"] = "sha256:bad"
    elif fault == "missing":
        record["images"].pop(0)
    elif fault == "duplicate":
        record["images"].append(dict(record["images"][0]))
    elif fault == "invalid-digest":
        record["images"][0]["digest"] = "sha256:bad"
    elif fault == "foreign-registry":
        record["images"][0]["ref"] = record["images"][0]["ref"].replace("charitonmedia", "foreign")
    else:
        record["tag"] = "not-a-release"
    bad = work / "invalid.json"
    bad.write_text(json.dumps(record))
    result = subprocess.run(["bash", str(root / "scripts/release/render-compose.sh"), str(bad)],
                            text=True, capture_output=True)
    assert result.returncode != 0 and not result.stdout, fault

# The edge proxy image: a record that lacks it, repeats it, or names it wrongly is refused.
for fault in ("caddy-missing", "caddy-twice", "caddy-foreign", "caddy-invalid-digest"):
    record = json.loads((work / "public.json").read_text())
    caddy = next(image for image in record["images"] if image["name"] == "togavsu-caddy")
    if fault == "caddy-missing":
        record["images"].remove(caddy)
    elif fault == "caddy-twice":
        record["images"].append(dict(caddy))
    elif fault == "caddy-foreign":
        caddy["ref"] = caddy["ref"].replace("charitonmedia", "foreign")
    else:
        caddy["digest"] = "sha256:bad"
    bad = work / "invalid.json"
    bad.write_text(json.dumps(record))
    result = subprocess.run(["bash", str(root / "scripts/release/render-compose.sh"), str(bad)],
                            text=True, capture_output=True)
    assert result.returncode != 0 and not result.stdout and "togavsu-caddy" in result.stderr, (fault, result.stderr)
PY
# This diff proves every other byte, including comments, is preserved.
for channel in public candidate; do
  diff -u "$work/$channel.expected.yaml" "$work/$channel.yaml"
done
python3 "$root/scripts/ci/check-compose.py"
# The source checker requires the development build sections. The full-file diff
# above checks that the renderer preserves its other invariants unchanged.
if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
  for channel in public candidate; do
    docker compose --project-directory "$root" -f "$work/$channel.yaml" config --quiet
    # Ignore host profile selection; compare the default and opt-in service graph separately.
    COMPOSE_PROFILES= docker compose --project-directory "$root" -f "$work/$channel.yaml" config --images > "$work/$channel.images"
    COMPOSE_PROFILES= docker compose --project-directory "$root" -f "$work/$channel.yaml" --profile laya --profile laya-train config --images > "$work/$channel.opt-in-images"
    COMPOSE_PROFILES= docker compose --project-directory "$root" -f "$work/$channel.yaml" config --services > "$work/$channel.services"
    COMPOSE_PROFILES= docker compose --project-directory "$root" -f "$work/$channel.yaml" --profile laya --profile laya-train config --services > "$work/$channel.opt-in-services"
    python3 - "$work/$channel" <<'PY'
import json
from pathlib import Path
import sys

prefix = Path(sys.argv[1])
record = json.loads(prefix.with_suffix(".json").read_text())
images = set(prefix.with_suffix(".images").read_text().splitlines())
opt_in_images = set(prefix.with_suffix(".opt-in-images").read_text().splitlines())
services = set(prefix.with_suffix(".services").read_text().splitlines())
opt_in_services = set(prefix.with_suffix(".opt-in-services").read_text().splitlines())
assert opt_in_services - services == {"laya", "laya-train"}
assert {"core", "migrate", "supervisor", "bootstrap", "postgres", "dbinit"} <= services
for image in record["images"]:
    ref = image["ref"].replace("@", ":" + record["tag"] + "@", 1)
    assert ref in opt_in_images, (ref, opt_in_images)
    assert (ref in images) == (image["name"] != "togavsu-laya"), (ref, images)
PY
  done
else
  echo "SKIP compose config --images: Docker engine unavailable; Python text assertions verify tag and digest, and full-file diffs passed"
fi
echo "release compose tests passed (public and candidate)"
