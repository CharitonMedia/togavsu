#!/usr/bin/env bash
# Usage: scan-image.sh <image@sha256:digest>
#
# The release scan check. It runs on a built image digest before that image can be
# signed: release.yml and module-release.yml run it before they record the digest, and
# sign-release.sh runs it again and refuses to sign when it fails. The image may carry a
# tag before the digest (caddy:2.11.9-alpine@sha256:...); only the digest is used.
#
# It fails when:
#   - Trivy reports any HIGH or CRITICAL finding, fixed or not;
#   - /etc/os-release says Debian, in the image or in any of its layers, or a layer
#     comes from a distroless Debian base (it keeps its packages in var/lib/dpkg/status.d);
#   - Trivy recognizes no operating system, unless the image holds exactly one compiled
#     program and Trivy reads it as a Go binary (a module image built FROM scratch);
#   - the Trivy database was built more than 24 hours ago, or its date can't be read.
#
# Nothing may hide a finding. The scan runs from an empty folder, so no .trivyignore or
# trivy.yaml is read, and it refuses to run with a TRIVY_* setting other than the
# registry, cache and database-source ones listed below.
#
# Needs: trivy, docker, python3. Env: TRIVY_BIN (default trivy), DOCKER (default docker),
# SCAN_PLATFORM (default linux/amd64).
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
fail() {
  echo "scan-image: FAIL ${ref:-}: $*" >&2
  exit 1
}
[ "$#" -eq 1 ] || { echo "usage: $0 <image@sha256:digest>" >&2; exit 2; }
ref=$1
printf '%s' "$ref" | grep -Eq '^[a-z0-9][A-Za-z0-9._/:-]*@sha256:[0-9a-f]{64}$' \
  || { ref=''; fail "expected <image@sha256:digest>, got: $1"; }
# name:tag@digest and name@digest are the same image; keep a registry port (host:5000/name).
digest=${ref##*@}
name=${ref%@*}
case ${name##*/} in *:*) name=${name%:*} ;; esac
ref=$name@$digest
trivy=${TRIVY_BIN:-trivy}
docker=${DOCKER:-docker}
platform=${SCAN_PLATFORM:-linux/amd64}
for tool in "$trivy" "$docker" python3; do
  command -v "$tool" >/dev/null 2>&1 || fail "required tool: $tool"
done
# Only settings that say where to pull from or where the database lives. Anything else
# (an ignore file, a severity or status filter, a policy, a VEX file) could hide a finding.
while IFS='=' read -r setting _; do
  case $setting in
    TRIVY_BIN|TRIVY_CACHE_DIR|TRIVY_DB_REPOSITORY|TRIVY_JAVA_DB_REPOSITORY|TRIVY_SKIP_DB_UPDATE) ;;
    TRIVY_USERNAME|TRIVY_PASSWORD|TRIVY_REGISTRY_TOKEN|TRIVY_INSECURE|TRIVY_NON_SSL) ;;
    TRIVY_TIMEOUT|TRIVY_DEBUG|TRIVY_QUIET|TRIVY_NO_PROGRESS) ;;
    TRIVY_*) fail "$setting is set; the release scan takes no Trivy setting that could change its result" ;;
  esac
done < <(env)

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$work"

# The database first: a stale one fails in seconds, before any image is pulled.
case ${TRIVY_SKIP_DB_UPDATE:-} in
  1|true|TRUE|True) ;;
  *) "$trivy" image --download-db-only --quiet >&2 || fail "could not update the Trivy database" ;;
esac
"$trivy" version --format json > "$work/version.json" 2>/dev/null || fail "could not read the Trivy version and database date"
python3 - "$work/version.json" > "$work/database" <<'PY' || fail "$(cat "$work/database")"
from datetime import datetime, timedelta, timezone
import json
import re
import sys

try:
    info = json.load(open(sys.argv[1], encoding="utf-8"))
    version = info["Version"]
    stamp = info["VulnerabilityDB"]["UpdatedAt"]
    # Trivy writes nanoseconds; keep the seconds.
    found = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.\d+)?Z", stamp)
    built = datetime.strptime(found[1], "%Y-%m-%dT%H:%M:%S").replace(tzinfo=timezone.utc)
except (OSError, ValueError, KeyError, TypeError):
    print("the Trivy database has no readable build date; update it and scan again")
    sys.exit(1)
age = datetime.now(timezone.utc) - built
if age > timedelta(hours=24):
    print("the Trivy database was built %s, more than 24 hours ago; update it and scan again" % stamp)
    sys.exit(1)
if age < timedelta(hours=-1):
    print("the Trivy database build date %s is in the future" % stamp)
    sys.exit(1)
print("Trivy %s, database built %s" % (version, found[1] + "Z"))
PY
database=$(cat "$work/database")

"$docker" pull --quiet --platform "$platform" "$ref" >/dev/null || fail "could not pull the image"
"$docker" save --output "$work/image.tar" "$ref" || fail "could not save the image"
set +e
"$trivy" image --input "$work/image.tar" --scanners vuln --severity HIGH,CRITICAL --exit-code 1 \
  --skip-db-update --list-all-pkgs --format json --output "$work/report.json" --quiet >&2
status=$?
set -e
case $status in
  0|1) ;;
  *) fail "Trivy stopped with exit code $status" ;;
esac
[ -s "$work/report.json" ] || fail "Trivy wrote no report"

python3 - "$ref" "$status" "$work/report.json" "$work/image.tar" "$database" <<'PY'
from datetime import datetime, timezone
import json
import re
import sys
import tarfile

ref, status, report_path, image_path, database = sys.argv[1:]
problems = []

report = json.load(open(report_path, encoding="utf-8"))
results = report.get("Results") or []
findings = []
for result in results:
    for item in result.get("Vulnerabilities") or []:
        if item.get("Severity") in ("HIGH", "CRITICAL"):
            findings.append((item["Severity"], item.get("VulnerabilityID", "?"), item.get("PkgName", "?"),
                             item.get("InstalledVersion", "?"), item.get("FixedVersion") or "no fix yet",
                             result.get("Target", "?")))
for severity, ident, package, installed, fixed, target in sorted(set(findings)):
    print("  %-8s %-20s %s %s (fixed in: %s) in %s" % (severity, ident, package, installed, fixed, target),
          file=sys.stderr)
if findings:
    problems.append("%d HIGH or CRITICAL finding(s)" % len(set(findings)))
elif status != "0":
    problems.append("Trivy reported findings (exit code %s)" % status)

system = (report.get("Metadata") or {}).get("OS") or {}
family = (system.get("Family") or "").lower()
if family == "none":
    family = ""
if family == "debian" or any((result.get("Type") or "").lower() == "debian" for result in results):
    problems.append("Trivy reads the image as Debian")


def layers(archive):
    """The layer archives of the one image in a `docker save` file, lowest first."""
    manifest = json.load(archive.extractfile("manifest.json"))
    if len(manifest) != 1:
        raise ValueError("expected one image in the saved archive")
    for path in manifest[0]["Layers"]:
        yield tarfile.open(fileobj=archive.extractfile(path), mode="r|*")


programs = set()
debian_release = set()
distroless = False
try:
    with tarfile.open(image_path) as archive:
        for layer in layers(archive):
            for member in layer:
                path = re.sub(r"^(?:\./|/)+", "", member.name)
                if path.startswith("var/lib/dpkg/status.d/"):
                    distroless = True
                if not member.isfile():
                    continue
                if path in ("etc/os-release", "usr/lib/os-release"):
                    text = layer.extractfile(member).read(65536).decode("utf-8", "replace")
                    for value in re.findall(r"^ID=(.*)$", text, re.M):
                        if value.strip().strip("\"'").lower() == "debian":
                            debian_release.add(path)
                elif member.size >= 4 and layer.extractfile(member).read(4) == b"\x7fELF":
                    programs.add(path)
except (OSError, ValueError, KeyError, tarfile.TarError) as error:
    problems.append("could not read the image layers: %s" % error)
if debian_release:
    problems.append("/" + ", /".join(sorted(debian_release)) + " says Debian in a layer")
if distroless:
    problems.append("a layer comes from a distroless Debian base (var/lib/dpkg/status.d)")

if family:
    described = "os %s %s" % (family, system.get("Name") or "")
else:
    go = [result for result in results if (result.get("Type") or "") == "gobinary"]
    others = sorted({(result.get("Type") or result.get("Class") or "?") for result in results if result not in go})
    if len(go) == 1 and not others and len(programs) == 1 and go[0].get("Target", "").lstrip("/") in programs:
        described = "no operating system, one Go binary (/%s)" % sorted(programs)[0]
    else:
        problems.append(
            "Trivy recognizes no operating system, and the image is not one Go binary on scratch "
            "(%d compiled program(s), %d Go binary result(s)%s)"
            % (len(programs), len(go), ", also " + ", ".join(others) if others else ""))

if problems:
    print("scan-image: FAIL %s: %s" % (ref, "; ".join(problems)), file=sys.stderr)
    sys.exit(1)
print("scan-image: PASS %s: no HIGH or CRITICAL findings; %s; %s; scanned %s"
      % (ref, described.strip(), database, datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")))
PY
