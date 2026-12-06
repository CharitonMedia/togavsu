#!/usr/bin/env bash
# No GitHub or Docker needed: exercise the scripts and the workflow's manifest parser.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
actionlint "$root/.github/workflows/release.yml" "$root/.github/workflows/module-release.yml" \
  "$root/deploy/release/module-release-caller.yml"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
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
print("core publish: skill and install zip packaged from the tag and uploaded with digests/compose; notes name the zip")
index_job = core_workflow[core_workflow.index("  publish-index:\n"):]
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
               "discovery", "phone", "phone-zoom", "phone-google", "workflows", "matter-wiki"]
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
print("module manifest parser: all 12 module manifests and candidate tags passed")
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
                       .split("        run: |\n", 1)[1].split("      - name: Record the digest\n", 1)[0])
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
