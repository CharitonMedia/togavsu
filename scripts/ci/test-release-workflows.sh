#!/usr/bin/env bash
# No GitHub or Docker needed: exercise the scripts and the workflow's manifest parser.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
actionlint "$root/.github/workflows/release.yml" "$root/.github/workflows/module-release.yml" \
  "$root/deploy/release/module-release-caller.yml"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# The same release guard protects historic versioned builds and the current workflow.
guard="$root/deploy/release/check-distribution-hold.sh"
if [ -f "$root/deploy/release/LICENSE-DISTRIBUTION-HOLD" ]; then
  ! sh "$guard" >"$work/build-hold.log" 2>&1 || exit 1
  grep -Fq 'HOLD:' "$work/build-hold.log"
else
  sh "$guard"
fi
cp "$guard" "$work/check-distribution-hold.sh"
sh "$work/check-distribution-hold.sh"
printf 'HOLD: synthetic test\n' > "$work/LICENSE-DISTRIBUTION-HOLD"
! sh "$work/check-distribution-hold.sh" >"$work/synthetic-hold.log" 2>&1 || exit 1
grep -Fq 'HOLD:' "$work/synthetic-hold.log"
rm -f "$work/LICENSE-DISTRIBUTION-HOLD"
# The core image: the distribution hold check runs in an Ubuntu 26.04 stage the Go build
# starts from, and the package inventory is sbom-packages.txt.
grep -Fxq 'FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS distribution-check' "$root/deploy/core.Dockerfile"
grep -Fq 'if [ "$TOGAVSU_VERSION" != dev ]; then sh /release/check-distribution-hold.sh; fi' "$root/deploy/core.Dockerfile"
grep -Fxq 'FROM distribution-check AS build' "$root/deploy/core.Dockerfile"
grep -Fq '/usr/share/licenses/togavsu/sbom-go.txt' "$root/deploy/core.Dockerfile"
grep -Fq '/usr/share/licenses/togavsu/sbom-packages.txt' "$root/deploy/core.Dockerfile"
! grep -Fq 'sbom-debian' "$root/deploy/core.Dockerfile" || exit 1
# No Debian stage, the pinned Go tarball, and ffmpeg built from source.
! grep -Eiq '^FROM .*(debian|bookworm|trixie|slim|golang:|rust:|distroless)' "$root/deploy/core.Dockerfile" "$root/deploy/core-test.Dockerfile" "$root/examples/matter-clock/Dockerfile" || exit 1
for file in deploy/core.Dockerfile deploy/core-test.Dockerfile examples/matter-clock/Dockerfile; do
  grep -Fq 'ARG GO_VERSION=1.27.5' "$root/$file"
  grep -Fq 'ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91' "$root/$file"
  grep -Fq 'ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb' "$root/$file"
  grep -Fq 'GOTOOLCHAIN=local' "$root/$file"
done
grep -Fq 'apt-get upgrade -y' "$root/deploy/core.Dockerfile"
grep -Fq 'rm -f /usr/bin/pebble' "$root/deploy/core.Dockerfile"
grep -Fq '/usr/share/licenses/togavsu/source-built.txt' "$root/deploy/core.Dockerfile"
grep -Fq '/out/wordcraft-cli-static-libs.txt' "$root/deploy/core.Dockerfile"
grep -Fq 'COPY --from=ffmpeg /out/licenses/ /usr/share/licenses/togavsu/third-party/ffmpeg/' "$root/deploy/core.Dockerfile"
grep -Fq -- '--disable-network --disable-doc --disable-ffplay --disable-avdevice --disable-autodetect --enable-zlib --enable-libdav1d' "$root/deploy/core.Dockerfile"
! grep -Eq -- '--enable-(gpl|nonfree|version3)|--disable-everything' "$root/deploy/core.Dockerfile" || exit 1
test -s "$root/third-party/ffmpeg/README.md"
# Tesseract and its image libraries are built from the PDF module's pins, not installed.
for pin in 'TESSERACT_VERSION=5.5.6' 'LEPTONICA_VERSION=1.87.0' 'LIBPNG_VERSION=1.6.59' 'LIBTIFF_VERSION=4.7.2' \
  'LIBJPEG_TURBO_VERSION=3.2.2' 'ZLIB_VERSION=1.4' \
  'TESSDATA_ENG_SHA256=7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2'; do
  grep -Fxq "ARG $pin" "$root/deploy/core.Dockerfile"
done
! grep -Eq 'tesseract-ocr=|tesseract-ocr-eng|libtesseract5|libleptonica[0-9]|lib(png|tiff|jpeg)[0-9a-z.-]*-dev' "$root/deploy/core.Dockerfile" || exit 1
grep -Fq 'COPY --from=tesseract /out/licenses/ /usr/share/licenses/togavsu/third-party/ocr/' "$root/deploy/core.Dockerfile"
test -s "$root/deploy/core/build-tesseract.sh"
test -s "$root/third-party/ocr/README.md"
grep -Fxq 'FROM scratch' "$root/examples/matter-clock/Dockerfile"
grep -Fxq 'USER 65532:65532' "$root/examples/matter-clock/Dockerfile"
# The supervisor image: every stage is the pinned Ubuntu 26.04, Go is the pinned go.dev
# release, and the package inventory is sbom-packages.txt.
ubuntu='ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c'
grep -Fxq "FROM $ubuntu AS distribution-check" "$root/Dockerfile"
grep -Fq 'if [ "$TOGAVSU_VERSION" != dev ]; then sh /release/check-distribution-hold.sh; fi' "$root/Dockerfile"
grep -Fxq 'FROM distribution-check AS supervisor-build' "$root/Dockerfile"
grep -Fxq "FROM $ubuntu AS go-toolchain" "$root/Dockerfile"
grep -Fxq 'FROM go-toolchain AS cosign-build' "$root/Dockerfile"
grep -Fxq "FROM $ubuntu" "$root/Dockerfile"
test "$(grep -c '^FROM ' "$root/Dockerfile")" = 5
grep -Fxq 'ARG GO_VERSION=1.27.5' "$root/Dockerfile"
grep -Fq 'GOTOOLCHAIN=local' "$root/Dockerfile"
# cosign is compiled from the pinned source; the notice names the same version and checksum.
grep -Fxq 'ARG COSIGN_VERSION=v3.1.7' "$root/Dockerfile"
cosign_source=$(sed -n 's/^ARG COSIGN_SOURCE_SHA256=//p' "$root/Dockerfile")
[[ $cosign_source =~ ^[0-9a-f]{64}$ ]]
grep -Fq "$cosign_source" "$root/third-party/cosign/README.md"
grep -Fq 'v3.1.7' "$root/third-party/cosign/README.md"
grep -Fq '/usr/share/licenses/togavsu/source-built.txt' "$root/Dockerfile"
grep -Fxq 'ARG PGDG_KEY_FINGERPRINT=B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8' "$root/Dockerfile"
grep -Fq "'Suites: resolute-pgdg'" "$root/Dockerfile"
grep -Fq 'rm -f /usr/bin/pebble' "$root/Dockerfile"
grep -Fq '/usr/share/licenses/togavsu/sbom-go.txt' "$root/Dockerfile"
grep -Fq '/usr/share/licenses/togavsu/sbom-packages.txt' "$root/Dockerfile"
! grep -Fq 'sbom-debian' "$root/Dockerfile" || exit 1
grep -Fq 'SOURCE-OFFER.md' "$root/Dockerfile"
grep -Fq '/usr/share/licenses/togavsu/third-party/cosign/' "$root/Dockerfile"
grep -Fq 'COPY third-party/ /usr/share/licenses/togavsu/third-party/' "$root/deploy/core.Dockerfile"
test -s "$root/third-party/SOURCE-OFFER.md"
test -s "$root/third-party/cosign/LICENSE"
test -s "$root/third-party/cosign/README.md"
grep -Fq '/out/Cargo.lock' "$root/deploy/core.Dockerfile"
grep -Fq '/out/sbom-wordcraft-cli.txt' "$root/deploy/core.Dockerfile"
grep -Fq '/out/sbom-togavsu-editor.txt' "$root/deploy/core.Dockerfile"
grep -Fq '/lawcraft/ATTRIBUTION.md' "$root/deploy/core.Dockerfile"
grep -Fq '/lawcraft/assets/fonts/OFL-SourceSans3.txt' "$root/deploy/core.Dockerfile"
grep -Fq '/lawcraft/assets/fonts/OFL-SourceSerif4.txt' "$root/deploy/core.Dockerfile"
grep -Fq '/lawcraft/assets/fonts/OFL-Inter.txt' "$root/deploy/core.Dockerfile"
grep -Fq '/lawcraft/assets/fonts/OFL-JetBrainsMono.txt' "$root/deploy/core.Dockerfile"
grep -Fq '/usr/share/licenses/togavsu/sbom-python.json' "$root/deploy/laya/Dockerfile"
grep -Fq 'platform.python_version()' "$root/deploy/laya/Dockerfile"
grep -Fq '/usr/share/licenses/togavsu/sbom-packages.txt' "$root/deploy/laya/Dockerfile"
grep -Fq 'THIRD-PARTY-NOTICES.md' "$root/deploy/laya/Dockerfile"
test -s "$root/deploy/laya/THIRD-PARTY-NOTICES.md"
# The Postgres image lists its packages too.
grep -Fq '/usr/share/licenses/togavsu/sbom-packages.txt' "$root/deploy/postgres/Dockerfile"
# The edge proxy image lists its packages, its Go modules and the source it was built from,
# and every module version it raises is the one modules.txt expects in the shipped program.
for item in sbom-packages.txt sbom-go.txt source-built.txt caddy-LICENSE; do
  grep -Fq "$item" "$root/deploy/caddy/Dockerfile"
done
grep -Fq 'diff -u /expected-modules.txt /out/modules.txt' "$root/deploy/caddy/Dockerfile"
grep -Eo '[A-Za-z0-9./_-]+@v[0-9][A-Za-z0-9.+-]*' "$root/deploy/caddy/Dockerfile" | tr '@' '\t' > "$work/caddy-pins"
[ -s "$work/caddy-pins" ]
while IFS= read -r pin; do
  grep -Fxq "$pin" "$root/deploy/caddy/modules.txt" || { echo "deploy/caddy/modules.txt lacks $pin" >&2; exit 1; }
done < "$work/caddy-pins"
grep -Fq 'three (3) years' "$root/deploy/laya/THIRD-PARTY-NOTICES.md"
python3 - "$root" "$work" "${MODULES_DIR:-$root/scripts/ci/testdata/release-modules}" <<'PY'
import base64
import json
import os
from pathlib import Path
import subprocess
import re
import sys
import textwrap

root, work, modules_dir = map(Path, sys.argv[1:])
core_workflow = (root / ".github/workflows/release.yml").read_text()
publish_job = core_workflow[core_workflow.index("  publish:\n"):core_workflow.index("  attach-signature:\n")]
package_command = 'bash scripts/release/package-skill.sh "$TAG" "$RUNNER_TEMP/togavsu-setup-skill.zip"'
assert package_command in core_workflow
assert core_workflow.index(package_command) < core_workflow.index('      - name: Build and push\n')
upload = next(line for line in core_workflow.splitlines() if 'gh release upload ' in line)
for asset in ('digests.json', 'compose.yaml', 'togavsu-setup-skill.zip', 'togavsu-install-$TAG.zip'):
    assert '"$RUNNER_TEMP/' + asset + '"' in upload, upload
assert '--clobber' not in upload
install_command = 'bash scripts/release/package-install.sh "$TAG" "$RUNNER_TEMP/compose.yaml" "$RUNNER_TEMP/togavsu-install-$TAG.zip"'
assert install_command in core_workflow
assert core_workflow.index('      - name: Render release compose\n') < core_workflow.index(install_command) < core_workflow.index(upload)
notes = next(line for line in core_workflow.splitlines() if 'alpha-notice.md' in line)
assert 'unsigned' not in notes and 'togavsu-install-$TAG.zip' in notes, notes
assert 'module packages are signed with the Togavsu release key' not in notes and 'every module package is signed with the Chariton Media module key (deploy/release/module-key.pub)' in notes and 'images are signed with the Togavsu release key (deploy/release/cosign.pub)' in notes, notes
assert '/blob/$TAG/docs/release/INSTALL.md' in notes, notes
assert 'core, supervisor, Postgres (togavsu-postgres), Caddy (togavsu-caddy) and optional Laya runtime (togavsu-laya) images are signed' in notes, notes
assert 'the five cosign verify commands' in notes, notes
assert '--draft --prerelease="$(case "$TAG" in (*-alpha*) echo true ;; (*) echo false ;; esac)"' in core_workflow  # An alpha tag's draft is a prerelease.
print("core publish: skill and install zip packaged from the tag and uploaded with digests/compose; notes name the zip")

# REL-01: no legacy model fetch and no trained files from this worktree in the runtime build.
assert "fetch-laya-model" not in core_workflow and "laya-model-v4" not in core_workflow
dockerfile = (root / "deploy/laya/Dockerfile").read_text()
dockerignore = (root / "deploy/laya/.dockerignore").read_text()
assert [line for line in dockerignore.splitlines() if line and not line.startswith("#")] == [
    "*", "!server.py", "!train.py", "!question.json", "!requirements.txt", "!LICENSE", "!NOTICE", "!THIRD-PARTY-NOTICES.md"]
assert [line for line in dockerfile.splitlines() if line.startswith(("COPY ", "ADD "))] == [
    "COPY requirements.txt /tmp/requirements.txt",
    "COPY --from=python-env /opt/venv /opt/venv",
    "COPY server.py train.py question.json /opt/laya/",
    "COPY LICENSE NOTICE THIRD-PARTY-NOTICES.md /usr/share/licenses/togavsu/"]
print("core publish: no Laya model fetch; runtime build only copies runtime source files and notices")

# The release scan check runs on every built digest, and on the other images the release
# compose names, before the digests reach the release, which is what signing reads.
steps = [publish_job.index("      - name: " + name + "\n") for name in (
    "Check that no Dockerfile builds from Debian", "Install Trivy", "Install Grype", "Log in to ghcr.io", "Build and push",
    "Scan the built images", "Render release compose", "Scan the other images the release compose names",
    "Package the install zip from the tag", "Record the digests")]
assert steps == sorted(steps), steps
assert publish_job.count("gh release upload ") == 1
assert publish_job.index('bash scripts/release/scan-image.sh "$ref"') < publish_job.index("gh release upload ")
assert publish_job.index("bash scripts/release/scan-compose-images.sh") < publish_job.index("gh release upload ")
assert "python3 scripts/release/check-dockerfile-from.py --all" in publish_job
module_workflow = (root / ".github/workflows/module-release.yml").read_text()
module_publish = module_workflow[module_workflow.index("  publish:\n"):module_workflow.index("  attach-signature:\n")]
steps = [module_publish.index("      - name: " + name + "\n") for name in (
    "Move the core release scripts out of the build context", "Check that no Dockerfile builds from Debian",
    "Install Trivy", "Install Grype", "Log in to ghcr.io", "Build and push", "Scan the built image", "Record the digest")]
assert steps == sorted(steps), steps
assert module_publish.count("gh release upload ") == 1
assert module_publish.index('scripts/release/scan-image.sh" "$ref"') < module_publish.index("gh release upload ")
# The core checkout must leave the workspace before the build: the module's Dockerfile copies its whole context.
assert 'mv release-core "$RUNNER_TEMP/release-core"' in module_publish
# Module repositories pin this workflow by commit; its inputs are its interface.
inputs = module_workflow[module_workflow.index("    inputs:\n"):module_workflow.index("permissions:\n")]
assert re.findall(r"^      (\w+):$", inputs, re.M) == ["operation", "tag", "digest", "signature", "payload", "core_ref"], inputs
# One cosign, one Trivy and one Grype, pinned by checksum, everywhere a release tool is installed.
pins = {}
for path in sorted((root / ".github/workflows").glob("*.yml")):
    for name, value in re.findall(r"\b((?:COSIGN|(?:SECOND_)?SCAN_TOOL)_(?:VERSION|SHA256(?:_AMD64)?)): (\S+)", path.read_text()):
        pins.setdefault(name.replace("_AMD64", ""), set()).add(value)
assert pins == {"COSIGN_VERSION": {"v3.1.7"},
                "COSIGN_SHA256": {"51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe"},
                "SCAN_TOOL_VERSION": {"v0.77.0"},
                "SCAN_TOOL_SHA256": {"c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6"},
                "SECOND_SCAN_TOOL_VERSION": {"v0.124.0"},
                "SECOND_SCAN_TOOL_SHA256": {"eac3d7bfde660dcf286c32da3e470e1dd957fe5fe31bf4b32967587b35fb28fe"}}, pins
# Every step that is given Trivy is given Grype, so an old Trivy list never stops for want of it.
for path in sorted((root / ".github/workflows").glob("*.yml")):
    text = path.read_text()
    assert text.count("TRIVY_BIN: ${{ runner.temp }}/trivy-bin/trivy\n") == text.count("GRYPE_BIN: ${{ runner.temp }}/grype-bin/grype\n"), path
assert "51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe" in (root / "scripts/release/pinned_cosign.py").read_text()
print("release scan: built and installed images are scanned before the digests are recorded; cosign, Trivy and Grype pins agree")

# scan-compose-images.sh: built images are skipped, every other image must be pinned by digest and pass.
scan_log = work / "scan.log"
scan_shim = work / "scan-shim.sh"
scan_shim.write_text('printf "%s\\n" "$1" >> "$SCAN_LOG"\n[ "$1" != "${SCAN_FAIL:-}" ]\n')
built = "ghcr.io/charitonmedia/togavsu-core@sha256:" + "a" * 64
caddy = "caddy:2.11.9-alpine@sha256:" + "c" * 64
(work / "scan-digests.json").write_text(json.dumps({"images": [{"name": "togavsu-core", "ref": built}]}))


def scan_compose(images, success, fail=""):
    (work / "scan-compose.yaml").write_text("services:\n" + "".join(
        "  s%d:\n    image: %s\n" % (number, image) for number, image in enumerate(images)))
    scan_log.write_text("")
    result = subprocess.run(["bash", str(root / "scripts/release/scan-compose-images.sh"),
                             str(work / "scan-digests.json"), str(work / "scan-compose.yaml")],
                            env=dict(os.environ, TOGAVSU_SCAN_IMAGE=str(scan_shim), SCAN_LOG=str(scan_log), SCAN_FAIL=fail),
                            text=True, capture_output=True)
    assert (result.returncode == 0) == success, (images, result.stdout, result.stderr)
    return scan_log.read_text().splitlines(), result


tagged = built.replace("@", ":v1.0.0@")
assert scan_compose([tagged, tagged, caddy, caddy], True)[0] == [caddy]
assert scan_compose([tagged], True)[0] == []
other = "example.test/tool@sha256:" + "d" * 64
assert scan_compose([caddy, other], False, fail=caddy)[0] == [caddy, other]  # Every image is scanned before it fails.
scanned, result = scan_compose([caddy, "postgres:17"], False)
assert scanned == [caddy] and "must pin it by digest" in result.stderr, result.stderr
# A built image under another digest is not the built image.
assert scan_compose([built.replace("a" * 64, "b" * 64)], True)[0] == [built.replace("a" * 64, "b" * 64)]
print("scan-compose-images: skips built digests, scans the rest, refuses an unpinned image")
index_job = core_workflow[core_workflow.index("  publish-index:\n"):]
attach_job = core_workflow[core_workflow.index("  attach-signature:\n"):core_workflow.index("  publish-index:\n")]
hold = "run: sh deploy/release/check-distribution-hold.sh"
for job in (publish_job, attach_job, index_job):
    assert job.count(hold) == 1
    assert job.index("actions/checkout@") < job.index(hold)
    assert job.index(hold) < job.index("docker login")
for job in (attach_job, index_job):
    assert job.index(hold) < job.index("Download the tag's recorded digests")
    assert job.index("Download the tag's recorded digests") < job.index("Match recorded digests to the checked-out release revision") < job.index("Install cosign")
    assert 'jq -es --arg revision' in job and 'length == 1' in job and '.revision == $revision' in job
guard = 'if [ "$REF" != "refs/tags/$TAG" ]; then'
assert guard in index_job and "REF: ${{ github.ref }}" in index_job
assert index_job.index(guard) < index_job.index("actions/checkout@"), "tag guard must run before checkout"
print("publish-index: refuses a dispatch from anything but the release tag")
cosign = work / "cosign"
cosign.write_text('''#!/usr/bin/env python3
import json, os, sys
with open(os.environ["COSIGN_LOG"], "a") as log:
    log.write(json.dumps(sys.argv[1:]) + "\\n")
sys.exit(int(os.environ.get("COSIGN_FAIL", "0")))
''')
cosign.chmod(0o755)
log = work / "cosign.log"
env = dict(os.environ, COSIGN_BIN=str(cosign), COSIGN_LOG=str(log),
           RELEASE_KEY=str(root / "deploy/release/cosign.pub"))
script = root / "scripts/release/publish-index.sh"
record_path = work / "digests.json"
index_dir = work / "index"


def record(tag, digit="a"):
    digest = "sha256:" + digit * 64
    return {"tag": tag, "revision": "0" * 40, "signed": False, "transparency_log": False,
            "images": [{"name": "togavsu-core", "digest": digest,
                        "ref": "ghcr.io/charitonmedia/togavsu-core@" + digest}]}


def run(tag, digit="a", channel="candidate", success=True, data=None, fail_cosign=False):
    record_path.write_text(json.dumps(record(tag, digit) if data is None else data))
    before = {path.name: path.read_bytes() for path in index_dir.glob("*")}
    result = subprocess.run(["bash", str(script), tag, channel, str(record_path), str(index_dir)],
                            env=dict(env, COSIGN_FAIL="1" if fail_cosign else "0"),
                            text=True, capture_output=True)
    assert (result.returncode == 0) == success, (tag, result.stdout, result.stderr)
    if not success:
        assert before == {path.name: path.read_bytes() for path in index_dir.glob("*")}, result.stderr
    return result


def current(channel="candidate"):
    name = "candidate-index.json" if channel == "candidate" else "release-index.json"
    value = json.loads((index_dir / name).read_text())
    assert set(value) == {"image", "version"}
    return value


# Every write and idempotent invocation must first pass the exact cosign verification.
run("v1.0.0-alpha.1.rc.1", fail_cosign=True, success=False)
assert not index_dir.exists()
run("v1.0.0-alpha.1.rc.1")
assert json.loads(log.read_text().splitlines()[-1]) == [
    "verify", "--key", str(root / "deploy/release/cosign.pub"), "--insecure-ignore-tlog=true",
    "ghcr.io/charitonmedia/togavsu-core@sha256:" + "a" * 64]
assert current()["version"] == "1.0.0-alpha.1.rc.1"
first = (index_dir / "candidate-index.json").stat().st_mtime_ns
run("v1.0.0-alpha.1.rc.1")
assert (index_dir / "candidate-index.json").stat().st_mtime_ns == first
run("v1.0.0-alpha.1.rc.1", "b", success=False)  # Same version, conflicting digest.
# The candidate channel moves forward only: each rc comes before its own final.
run("v1.0.0-alpha.1.rc.2", "b")
run("v1.0.0-alpha.1", "e")  # Testers on candidates move to the final alpha.
assert current()["version"] == "1.0.0-alpha.1"
run("v1.0.0-alpha.1", "e")  # Idempotent.
run("v1.0.0-alpha.1", "f", success=False)  # Same version, conflicting digest.
run("v1.0.0-alpha.2.rc.1", "c")
assert current()["version"] == "1.0.0-alpha.2.rc.1"
run("v1.0.0-alpha.1.rc.3", "d", success=False)  # Never back to an older line.
run("v1.0.0-alpha.1", "d", success=False)  # Nor to the previous final.
assert current()["version"] == "1.0.0-alpha.2.rc.1"
run("v1.0.0-alpha.2.rc.1", "c", fail_cosign=True, success=False)
# The public channel takes no release candidates and only moves forward under semver ordering.
run("v1.0.0-alpha.1.rc.1", "a", channel="public", success=False)
assert not (index_dir / "release-index.json").exists()
run("v1.0.0-alpha.2", "a", channel="public")
run("v1.0.0-alpha.10", "c", channel="public")  # Numeric, not lexical: alpha.10 > alpha.2.
run("v1.0.0-alpha.3", "d", channel="public", success=False)
run("v1.0.0", "d", channel="public")  # Final follows all prereleases.
run("v1.0.0-alpha.11", "e", channel="public", success=False)
assert current("public")["version"] == "1.0.0"
run("v0.9.0", "d", channel="public")  # Same digest is idempotent and never rewinds the file.
assert current("public")["version"] == "1.0.0"
run("v1.0.1", "e", channel="public")
run("v1.0.0", "f", channel="public", success=False)
run("v1.0.2", "f", channel="public")
run("v1.1.0-alpha.1", "a", channel="public")  # The next alpha line follows the 1.0.2 final.
run("v1.0.2", "b", channel="public", success=False)
assert current("public")["version"] == "1.1.0-alpha.1"
assert current()["version"] == "1.0.0-alpha.2.rc.1"
run("v1.0.2", "f", channel="other", success=False)
for tag in ("1.0.0", "v01.0.0", "v1.0.0-rc.01", "v1.0.0-alpha..1", "v1.0.0-", "v1.0.0\n"):
    run(tag, "e", success=False)
for change in ("wrong-tag", "bad-digest", "foreign-ref", "ref-digest-mismatch", "duplicate", "no-core"):
    data = record("v2.0.0", "e")
    image = data["images"][0]
    if change == "wrong-tag":
        data["tag"] = "v9.0.0"
    elif change == "bad-digest":
        image["digest"] = "sha256:bad"
    elif change == "foreign-ref":
        image["ref"] = image["ref"].replace("charitonmedia", "foreign")
    elif change == "ref-digest-mismatch":
        image["digest"] = "sha256:" + "f" * 64
    elif change == "duplicate":
        data["images"].append(dict(image))
    else:
        data["images"] = []
    calls_before = log.read_bytes()
    run("v2.0.0", data=data, success=False)
    assert log.read_bytes() == calls_before, change
# Existing malformed channel state fails closed rather than being replaced.
(index_dir / "candidate-index.json").write_text('{"image":"bad","version":"1.0.0"}')
run("v2.0.0", "f", success=False)
(index_dir / "candidate-index.json").write_text("invalid json")
run("v2.0.0", "f", success=False)
print("publish-index: verification, channels, semver ordering, idempotence and refusals passed")

# Execute the actual heredoc from the reusable workflow, so parser tests cannot drift.
workflow = (root / ".github/workflows/module-release.yml").read_text()
parser = textwrap.dedent(workflow.split("          python3 - <<'PY'\n", 1)[1].split("          PY\n", 1)[0])
module_root = work / "module"
(module_root / "package").mkdir(parents=True)
manifest = module_root / "package/togavsu-module.yaml"
output = work / "manifest-output"


def parse(source, tag, expected=None):
    manifest.write_text(source)
    output.write_text("")
    result = subprocess.run([sys.executable, "-c", parser], cwd=module_root,
                            env=dict(os.environ, TAG=tag, GITHUB_OUTPUT=str(output)),
                            text=True, capture_output=True)
    assert (result.returncode == 0) == (expected is not None), (tag, result.stderr)
    if expected is not None:
        assert dict(line.split("=", 1) for line in output.read_text().splitlines()) == expected


ids = (root / "deploy/release/modules.txt").read_text().splitlines()
assert ids == ["documents", "email", "client-portal", "quickbooks", "lawpay-docuseal", "intake",
               "discovery", "phone", "phone-zoom", "phone-google", "workflows", "matter-wiki",
               "quick-notes", "todays-docket", "mileage-log", "pdf", "texting", "texting-telnyx"]
for module_id in ids:
    source = (modules_dir / module_id / "package/togavsu-module.yaml").read_text()
    # Read the version from the manifest so MODULES_DIR can point at real module sources.
    found = re.search(r"^version:[ \t]*[\"']?([0-9]+)\.([0-9]+)\.([0-9]+)[\"']?[ \t]*(?:#.*)?$", source, re.M)
    assert found, module_id + ": no top-level version in togavsu-module.yaml"
    version = ".".join(found.groups())
    expected = {"id": module_id, "version": version}
    parse(source, "v" + version, expected)
    parse(source, "v" + version + "-rc.2", expected)
    parse(source, "v" + str(int(found[1]) + 1) + ".0.0-rc.1")
print("module manifest parser: all 18 module manifests and candidate tags passed")
for source in ("id: documents\nversion: 1.1.0\n", "id: 'documents' # comment\nversion: \"1.1.0\" # comment\n",
               "id: \"documents\"\nversion: '1.1.0'\ncontainer:\n  id: ignored\n  version: ignored\n"):
    expected = {"id": "documents", "version": "1.1.0"}
    parse(source, "v1.1.0", expected)
    parse(source, "v1.1.0-rc.1", expected)
    for tag in ("v1.1.01", "v1.1.0-rc.1.extra", "v1.1.0-alpha.1", "v1.1.0-rc.01", "v1.1.0\n"):
        parse(source, tag)
for source in ("version: 1.1.0\n", "id: documents\n", "id: documents\nid: phone\nversion: 1.1.0\n",
               "id: ../documents\nversion: 1.1.0\n", "id: documents\nversion: [1.1.0]\n",
               "container:\n  id: documents\n  version: 1.1.0\n", "id: documents\nversion: \"1.1.0\n"):
    parse(source, "v1.1.0")
parse("id: documents\nversion: 1.1.0#part-of-scalar\n", "v1.1.0")
for version in ("1.1.0-alpha..1", "1.1.0-alpha.01"):
    parse("id: documents\nversion: " + version + "\n", "v" + version)
print("module manifest parser: quotes, comments, nested keys, duplicate/missing keys and tag refusals passed")

# Exercise the actual module build step with local docker/git shims. No image is built
# or pushed, but the real jq expression must emit exactly the C2 release record.
build = textwrap.dedent(workflow.split("      - name: Build and push\n", 1)[1]
                       .split("        run: |\n", 1)[1].split("      - name: Scan the built image\n", 1)[0])
bin_dir = work / "bin"
bin_dir.mkdir()
docker = bin_dir / "docker"
docker.write_text('''#!/usr/bin/env python3
import json, os, pathlib, sys
args = sys.argv[1:]
if args[:2] == ["buildx", "create"]:
    sys.exit(0)
assert args[:2] == ["buildx", "build"], args
assert args[args.index("--platform") + 1] == "linux/amd64", args
assert args[args.index("-f") + 1] == "Dockerfile", args
assert args[args.index("-t") + 1] == "ghcr.io/charitonmedia/togavsu-documents:v1.1.0-rc.2", args
assert "--push" in args and "--provenance=false" in args, args
pathlib.Path(args[args.index("--metadata-file") + 1]).write_text(
    json.dumps({"containerimage.digest": os.environ["BUILD_DIGEST"]}))
''')
git = bin_dir / "git"
git.write_text('#!/usr/bin/env bash\nset -euo pipefail\n[[ "$*" == "rev-parse HEAD" ]]\nprintf "%040d\\n" 1\n')
docker.chmod(0o755)
git.chmod(0o755)
build_env = dict(os.environ, PATH=str(bin_dir) + os.pathsep + os.environ["PATH"],
                 TAG="v1.1.0-rc.2", MODULE_ID="documents", VERSION="1.1.0",
                 REGISTRY="ghcr.io/charitonmedia", GITHUB_REPOSITORY="CharitonMedia/togavsu-documents",
                 RUNNER_TEMP=str(work), BUILD_DIGEST="sha256:" + "a" * 64)
result = subprocess.run(["bash", "-euo", "pipefail", "-c", build], cwd=module_root,
                        env=build_env, text=True, capture_output=True)
assert result.returncode == 0, result.stderr
module_record = json.loads(record_path.read_text())
assert module_record == {"tag": "v1.1.0-rc.2", "revision": "0" * 39 + "1", "signed": False,
                         "transparency_log": False, "module": "documents", "version": "1.1.0",
                         "images": [{"name": "togavsu-documents", "digest": "sha256:" + "a" * 64,
                                     "ref": "ghcr.io/charitonmedia/togavsu-documents@sha256:" + "a" * 64}]}
result = subprocess.run(["bash", "-euo", "pipefail", "-c", build], cwd=module_root,
                        env=dict(build_env, BUILD_DIGEST="not-a-digest"), text=True, capture_output=True)
assert result.returncode != 0
print("module build step: C2 digests.json shape, manifest version, image/platform and invalid digest refusal passed")

# Run the core publish build step with docker/git shims: core, supervisor, togavsu-postgres, togavsu-caddy and
# togavsu-laya (deploy/laya, the processor build with no TORCH_INDEX) are built, pushed and recorded.
core_build = textwrap.dedent(core_workflow.split("      - name: Build and push\n", 1)[1]
                            .split("        run: |\n", 1)[1].split("      - name: Scan the built images\n", 1)[0])
core_bin = work / "core-bin"
core_bin.mkdir()
(core_bin / "docker").write_text('''#!/usr/bin/env python3
import hashlib, json, os, pathlib, sys
args = sys.argv[1:]
if args[:2] == ["buildx", "create"]:
    sys.exit(0)
assert args[:2] == ["buildx", "build"], args
with open(os.environ["BUILD_LOG"], "a") as log:
    log.write(json.dumps(args) + "\\n")
tag = args[args.index("-t") + 1]
digest = os.environ.get("BUILD_DIGEST") or "sha256:" + hashlib.sha256(tag.encode()).hexdigest()
pathlib.Path(args[args.index("--metadata-file") + 1]).write_text(json.dumps({"containerimage.digest": digest}))
''')
(core_bin / "git").write_text(git.read_text())
for shim in core_bin.iterdir():
    shim.chmod(0o755)
build_log = work / "core-build.log"
core_env = dict(os.environ, PATH=str(core_bin) + os.pathsep + os.environ["PATH"], TAG="v1.0.0-alpha.1.rc.1",
                REGISTRY="ghcr.io/charitonmedia", GITHUB_REPOSITORY="CharitonMedia/togavsu",
                RUNNER_TEMP=str(work), BUILD_LOG=str(build_log))
record_path.unlink()
result = subprocess.run(["bash", "-euo", "pipefail", "-c", core_build], cwd=root,
                        env=core_env, text=True, capture_output=True)
assert result.returncode == 0, result.stderr
builds = [json.loads(line) for line in build_log.read_text().splitlines()]
expected_builds = [("togavsu-core", "deploy/core.Dockerfile", "."), ("togavsu-supervisor", "Dockerfile", "."),
                   ("togavsu-postgres", "deploy/postgres/Dockerfile", "."),
                   ("togavsu-caddy", "deploy/caddy/Dockerfile", "deploy/caddy"),
                   ("togavsu-laya", "deploy/laya/Dockerfile", "deploy/laya")]
assert [(a[a.index("-t") + 1].split("/")[-1].split(":")[0], a[a.index("-f") + 1], a[-1]) for a in builds] == expected_builds, builds
for args in builds:
    assert args[args.index("--platform") + 1] == "linux/amd64" and "--push" in args and "--provenance=false" in args, args
    assert args[args.index("-t") + 1].endswith(":v1.0.0-alpha.1.rc.1"), args
    assert not any(arg.startswith("TORCH_INDEX") for arg in args), args
core_record = json.loads(record_path.read_text())
assert core_record["tag"] == "v1.0.0-alpha.1.rc.1" and core_record["signed"] is False and core_record["transparency_log"] is False
assert [image["name"] for image in core_record["images"]] == ["togavsu-core", "togavsu-supervisor", "togavsu-postgres", "togavsu-caddy", "togavsu-laya"], core_record
for image in core_record["images"]:
    assert image["ref"] == "ghcr.io/charitonmedia/" + image["name"] + "@" + image["digest"], image
    assert re.fullmatch(r"sha256:[0-9a-f]{64}", image["digest"]), image
assert len({image["digest"] for image in core_record["images"]}) == 5
build_log.unlink()
result = subprocess.run(["bash", "-euo", "pipefail", "-c", core_build], cwd=root,
                        env=dict(core_env, BUILD_DIGEST="not-a-digest"), text=True, capture_output=True)
assert result.returncode != 0 and "no digest for togavsu-core" in result.stderr, result.stderr
print("core build step: core, supervisor, togavsu-postgres, togavsu-caddy and togavsu-laya (deploy/laya, processor) built, pushed and recorded in digests.json")

# The Docker test covers real cryptography and registry attachment. These local shim
# cases separately exercise the new allowlist on machines without a Docker engine.
attach_script = root / "scripts/release/attach-signature.sh"
digest = "sha256:" + "b" * 64
payload = base64.b64encode(json.dumps({"critical": {"image": {"docker-manifest-digest": digest}}}).encode()).decode()


def attach(name, allowed=None, success=False, command="bash"):
    data = {"tag": "v1.0.0", "images": [{"name": name, "digest": digest,
             "ref": "ghcr.io/charitonmedia/" + name + "@" + digest}]}
    record_path.write_text(json.dumps(data))
    attach_env = dict(env, TAG="v1.0.0", DIGEST=digest, SIGNATURE="c2lnbmF0dXJl", PAYLOAD=payload,
                      DIGESTS_FILE=str(record_path), REGISTRY="ghcr.io/charitonmedia")
    attach_env.pop("ALLOWED_IMAGES", None)
    if allowed is not None:
        attach_env["ALLOWED_IMAGES"] = allowed
    previous = len(log.read_text().splitlines())
    result = subprocess.run([command, str(attach_script)], env=attach_env, text=True, capture_output=True)
    assert (result.returncode == 0) == success, (name, allowed, result.stderr)
    calls = [json.loads(line) for line in log.read_text().splitlines()[previous:]]
    if success:
        assert [call[0] for call in calls] == ["verify-blob", "attach", "verify"], calls
        assert calls[1][-1] == data["images"][0]["ref"]
    else:
        assert not calls, calls
        assert "not a release image" in result.stderr, result.stderr


attach("togavsu-core", success=True)
attach("togavsu-supervisor", success=True, command="sh")  # Existing explicit sh callers.
attach("togavsu-postgres", success=True)  # The database image is a core release image.
attach("togavsu-caddy", success=True)  # So is the edge proxy.
attach("togavsu-laya", success=True)  # The category model is a core release image (REL-02).
attach("togavsu-laya", "togavsu-documents")
attach("togavsu-documents")
attach("togavsu-documents", "togavsu-documents", success=True)
attach("togavsu-phone", "togavsu-documents togavsu-phone", success=True)
attach("togavsu-documents-stray", "togavsu-documents")
attach("togavsu-core", "togavsu-documents")
attach("togavsu-core", "")  # An explicitly empty allowlist authorizes no images.
attach("togavsu-core", "togavsu-*")  # Names are literal, never shell globs.
print("attach allowlist (cosign shim): defaults, module names, multiple names and refusals passed")
PY
echo "release workflow tests passed (three actionlint checks included)"
