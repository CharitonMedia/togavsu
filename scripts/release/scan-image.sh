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
#   - the Trivy database's build date can't be read.
#
# One scan must use a database built in the last 24 hours. Trivy's makers can stop
# publishing theirs, as they did on December 31, 2026. So when Trivy's is older, Grype,
# a second scanner with its makers' own database, has to pass in its place. Trivy still
# runs with what it has, and a HIGH or CRITICAL finding of either one fails the image. It
# fails too when Grype isn't installed or can't run, when Grype's database is older than
# 24 hours as well, or when Grype doesn't see the system and programs that Trivy sees.
#
# Nothing may hide a finding. The scan runs from an empty folder, so no .trivyignore,
# trivy.yaml or .grype.yaml is read, and it refuses to run with a TRIVY_* or GRYPE_*
# setting other than the registry, cache and database-source ones listed below.
#
# Needs: trivy, docker, python3, and grype when Trivy's database is old. Env: TRIVY_BIN
# (default trivy), GRYPE_BIN (default grype), DOCKER (default docker), SCAN_PLATFORM
# (default linux/amd64).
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
grype=${GRYPE_BIN:-grype}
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
    GRYPE_BIN|GRYPE_DB_CACHE_DIR) ;;
    GRYPE_*) fail "$setting is set; the release scan takes no Grype setting that could change its result" ;;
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

# database_date <scanner> <version> <build date>: prints the version and date, and says
# with its exit code whether the database is from the last 24 hours (0), older (3) or
# has no usable date (1).
database_date() {
  python3 - "$@" <<'PY'
from datetime import datetime, timedelta, timezone
import re
import sys

scanner, version, stamp = sys.argv[1:]
# Trivy writes nanoseconds; keep the seconds.
found = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.\d+)?Z", stamp)
try:
    built = datetime.strptime(found[1], "%Y-%m-%dT%H:%M:%S").replace(tzinfo=timezone.utc)
except (ValueError, TypeError):
    print("the %s database has no readable build date; update it and scan again" % scanner)
    sys.exit(1)
age = datetime.now(timezone.utc) - built
if age < timedelta(hours=-1):
    print("the %s database build date %s is in the future" % (scanner, stamp))
    sys.exit(1)
print("%s %s, database built %s" % (scanner, version, found[1] + "Z"))
sys.exit(3 if age > timedelta(hours=24) else 0)
PY
}
# field <file> <name> [<name>]: one text value of a JSON file, or nothing.
field() {
  python3 - "$@" <<'PY'
import json
import sys

try:
    value = json.load(open(sys.argv[1], encoding="utf-8"))
    for name in sys.argv[2:]:
        value = value[name]
except (OSError, ValueError, KeyError, TypeError):
    value = ""
print(value if isinstance(value, str) else "")
PY
}

second=
status=0
version=$(field "$work/version.json" Version)
[ -n "$version" ] || fail "could not read the Trivy version and database date"
database_date Trivy "$version" "$(field "$work/version.json" VulnerabilityDB UpdatedAt)" > "$work/database" || status=$?
database=$(cat "$work/database")
case $status in
  0) ;;
  3)
    echo "scan-image: $database, is more than 24 hours old; Grype has to pass too" >&2
    command -v "$grype" >/dev/null 2>&1 || fail "the Trivy database was built more than 24 hours ago, and the second scanner isn't here: required tool: $grype"
    # Grype's own settings file, empty but for what must not be left to a default, and a
    # home folder of its own, so that no other settings file is found.
    second=$work/second
    mkdir "$second" "$second/home"
    GRYPE_DB_CACHE_DIR=${GRYPE_DB_CACHE_DIR:-${XDG_CACHE_HOME:-${HOME:-/tmp}/.cache}/grype/db}
    export GRYPE_DB_CACHE_DIR
    cat > "$second/settings.yaml" <<'YAML'
check-for-app-update: false
only-fixed: false
only-notfixed: false
ignore-wontfix: ""
ignore: []
exclude: []
vex-documents: []
# Kernel header packages are reported like any other, not set aside.
match-upstream-kernel-headers: true
db:
  auto-update: false
  validate-by-hash-on-start: true
YAML
    second_scanner() { env -u GRYPE_BIN -u XDG_CONFIG_HOME -u XDG_CONFIG_DIRS HOME="$second/home" "$grype" --config "$second/settings.yaml" "$@"; }
    second_scanner db update --quiet >&2 || fail "the Trivy database was built more than 24 hours ago, and the Grype database could not be updated"
    second_scanner version --output json > "$second/version.json" 2>/dev/null \
      && second_scanner db status --output json > "$second/status.json" 2>/dev/null \
      || fail "could not read the Grype version and database date"
    version=$(field "$second/version.json" version)
    [ -n "$version" ] || fail "could not read the Grype version and database date"
    status=0
    database_date Grype "$version" "$(field "$second/status.json" built)" > "$second/database" || status=$?
    case $status in
      0) database="$database (more than 24 hours old); $(cat "$second/database")" ;;
      3) fail "no scanner has a database from the last 24 hours ($database; $(cat "$second/database")); scan again when one is out" ;;
      *) fail "$(cat "$second/database")" ;;
    esac
    ;;
  *) fail "$database" ;;
esac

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
if [ -n "$second" ]; then
  # The second output lists every package Grype found, so that a pass can't come from an
  # image it couldn't read.
  second_scanner "docker-archive:$work/image.tar" --quiet \
    --output "json=$second/report.json" --output "cyclonedx-json=$second/packages.json" >&2 \
    || fail "Grype stopped with exit code $?"
  [ -s "$second/report.json" ] && [ -s "$second/packages.json" ] || fail "Grype wrote no report"
fi

python3 - "$ref" "$status" "$work/report.json" "$work/image.tar" "$database" "$second" <<'PY'
from datetime import datetime, timezone
import json
import re
import sys
import tarfile

ref, status, report_path, image_path, database, second = sys.argv[1:]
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
listed = bool(findings)
second_system, packages = "", []
if second:
    try:
        other = json.load(open(second + "/report.json", encoding="utf-8"))
        # A rule that set a match aside would hide it, so those count as well.
        for item in other["matches"] + (other.get("ignoredMatches") or []):
            flaw, part = item["vulnerability"], item["artifact"]
            if (flaw.get("severity") or "").upper() in ("HIGH", "CRITICAL"):
                places = [place.get("path", "?") for place in part.get("locations") or []]
                findings.append((flaw["severity"].upper(), flaw.get("id", "?"), part.get("name", "?"),
                                 part.get("version", "?"),
                                 ", ".join((flaw.get("fix") or {}).get("versions") or []) or "no fix yet",
                                 "%s, by Grype" % (places[0] if places else "?")))
        second_system = ((other.get("distro") or {}).get("name") or "").lower()
        packages = [part.get("purl") or ""
                    for part in json.load(open(second + "/packages.json", encoding="utf-8")).get("components") or []]
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        problems.append("could not read Grype's report: %r" % error)
for severity, ident, package, installed, fixed, target in sorted(set(findings)):
    print("  %-8s %-20s %s %s (fixed in: %s) in %s" % (severity, ident, package, installed, fixed, target),
          file=sys.stderr)
if findings:
    problems.append("%d HIGH or CRITICAL finding(s)" % len(set(findings)))
if status != "0" and not listed:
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

if second:
    if second_system != family:
        problems.append("Grype reads the operating system as %s, not %s" % (second_system or "none", family or "none"))
    if family and not any(re.match(r"pkg:(?:deb|apk|rpm)/", package) for package in packages):
        problems.append("Grype lists no package of the operating system")
    if any((result.get("Type") or "") == "gobinary" for result in results) \
            and not any(package.startswith("pkg:golang/") for package in packages):
        problems.append("Grype reads no Go program, and Trivy does")

if problems:
    print("scan-image: FAIL %s: %s" % (ref, "; ".join(problems)), file=sys.stderr)
    sys.exit(1)
print("scan-image: PASS %s: no HIGH or CRITICAL findings; %s; %s; scanned %s"
      % (ref, described.strip(), database, datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")))
PY
