#!/usr/bin/env bash
# The install zip: a synthetic repository for refusals and tag isolation, then this
# repository's own rendered release compose, whose every bind mount must be in the zip.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(cd -- "$(dirname -- "$0")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "FAIL package-install: $*" >&2; exit 1; }
script=$root/scripts/release/package-install.sh
commit() { git -c user.name=Codex -c user.email=codex@agents.nemolegal.internal commit -qm "$1"; }

mkdir "$work/repo"
cd "$work/repo"
git init -q
mkdir -p deploy/bootstrap deploy/caddy deploy/release deploy/controller
printf '#!/bin/sh\necho boot\n' > deploy/bootstrap/boot.sh
chmod 755 deploy/bootstrap/boot.sh
printf ':80\n' > deploy/caddy/Caddyfile
printf 'release key\n' > deploy/release/cosign.pub
printf 'module key\n' > deploy/release/module-key.pub
printf 'not for firms\n' > deploy/controller/run.py
git add deploy
commit 'Install fixture'
git tag v1.0.0-alpha.0
mkdir deploy/trust
printf 'Write-Host trust\n' > deploy/trust/trust-local-certificate.ps1
printf '#!/bin/sh\necho trust\n' > deploy/trust/trust-local-certificate.sh
chmod 755 deploy/trust/trust-local-certificate.sh
git add deploy
commit 'Trust scripts'
git tag v1.0.0-alpha.1
revision=$(git rev-parse HEAD)
cat > "$work/compose.yaml" <<'YAML'
services:
  bootstrap:
    image: ghcr.io/charitonmedia/togavsu-postgres:v1.0.0-alpha.1
    volumes:
      - ./deploy/bootstrap/boot.sh:/boot.sh:ro
      - appsecrets:/appsecrets
  caddy:
    image: caddy:2-alpine
    volumes:
      - ./deploy/caddy/Caddyfile:/etc/caddy/Caddyfile:ro
volumes:
  appsecrets:
YAML
# Apache revisions include the tagged grant and notices; historic tags are unchanged.
printf 'Apache License fixture\n' > LICENSE
printf 'Notice fixture\n' > NOTICE
printf 'Summary fixture\n' > LICENSE-SUMMARY.md
git add LICENSE NOTICE LICENSE-SUMMARY.md
commit 'Apache fixture'
sh "$script" HEAD "$work/compose.yaml" "$work/install-apache.zip" > /dev/null
python3 - "$work/install-apache.zip" <<'PYZIP'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as z:
    for name, content in [('LICENSE', b'Apache License fixture\n'), ('NOTICE', b'Notice fixture\n'), ('LICENSE-SUMMARY.md', b'Summary fixture\n')]:
        assert z.read('togavsu/' + name) == content
PYZIP
git rm -q NOTICE
commit 'Apache missing notice'
if sh "$script" HEAD "$work/compose.yaml" "$work/missing-notice.zip" > "$work/missing-notice.log" 2>&1; then fail 'accepted Apache without NOTICE'; fi
grep -Fq 'NOTICE is missing at HEAD' "$work/missing-notice.log" || fail 'missing Apache notice refusal'
test ! -e "$work/missing-notice.zip"
git -c user.name=Codex -c user.email=codex@agents.nemolegal.internal revert --no-edit HEAD >/dev/null
# Local edits must not leak into the tagged archive.
printf ':8080\n' > deploy/caddy/Caddyfile
for ref in v1.0.0-alpha.1 "$revision"; do
  sh "$script" "$ref" "$work/compose.yaml" "$work/install-$ref.zip" > /dev/null
  python3 - "$work/install-$ref.zip" "$work/compose.yaml" <<'PY'
import sys
import zipfile

with zipfile.ZipFile(sys.argv[1]) as archive:
    names = {entry.filename for entry in archive.infolist()}
    assert names == {'togavsu/compose.yaml', 'togavsu/deploy/bootstrap/boot.sh', 'togavsu/deploy/caddy/Caddyfile',
                     'togavsu/deploy/release/cosign.pub', 'togavsu/deploy/release/module-key.pub',
                     'togavsu/deploy/trust/trust-local-certificate.ps1',
                     'togavsu/deploy/trust/trust-local-certificate.sh'}, names
    assert archive.read('togavsu/deploy/caddy/Caddyfile') == b':80\n'
    assert archive.read('togavsu/compose.yaml') == open(sys.argv[2], 'rb').read()
    assert (archive.getinfo('togavsu/deploy/bootstrap/boot.sh').external_attr >> 16) & 0o777 == 0o755
    assert (archive.getinfo('togavsu/deploy/trust/trust-local-certificate.sh').external_attr >> 16) & 0o777 == 0o755
    assert (archive.getinfo('togavsu/deploy/caddy/Caddyfile').external_attr >> 16) & 0o777 == 0o644
    assert archive.testzip() is None
PY
done
cmp -s "$work/install-v1.0.0-alpha.1.zip" "$work/install-$revision.zip" || fail 'same tree gave different bytes'
# A tag from before the trust scripts still packages, so its published zip still verifies.
sh "$script" v1.0.0-alpha.0 "$work/compose.yaml" "$work/install-old.zip" > /dev/null
python3 - "$work/install-old.zip" <<'PY'
import sys
import zipfile

with zipfile.ZipFile(sys.argv[1]) as archive:
    names = {entry.filename for entry in archive.infolist()}
assert not any('/trust/' in n for n in names), names
assert 'togavsu/deploy/release/module-key.pub' in names, names
assert 'togavsu/NOTICE' not in names, names
PY
echo "PASS package-install: tag and commit zips hold compose.yaml, its mounted deploy files, the release keys and the trust scripts, from the tag only; older tags package without them"

refuse() { # expected message, ref, compose
  if sh "$script" "$2" "$3" "$work/refused.zip" > "$work/refusal.log" 2>&1; then fail "accepted: $1"; fi
  grep -Fq "$1" "$work/refusal.log" || fail "missing refusal: $1 ($(cat "$work/refusal.log"))"
  [[ ! -e $work/refused.zip ]] || fail "refusal left an archive: $1"
  ! ls "$work"/refused.zip.tmp.* > /dev/null 2>&1 || fail "refusal left a temporary file: $1"
}
sed 's#boot.sh:/boot#missing.sh:/boot#' "$work/compose.yaml" > "$work/missing.yaml"
refuse 'deploy/bootstrap/missing.sh is missing at v1.0.0-alpha.1' v1.0.0-alpha.1 "$work/missing.yaml"
refuse 'is missing at nonexistent-ref' nonexistent-ref "$work/compose.yaml"
sed 's#\./deploy/caddy/Caddyfile#./secrets/Caddyfile#' "$work/compose.yaml" > "$work/outside.yaml"
refuse 'mounts files outside deploy/: ./secrets/Caddyfile' v1.0.0-alpha.1 "$work/outside.yaml"
sed 's#\./deploy/caddy/Caddyfile#./deploy/../x#' "$work/compose.yaml" > "$work/dotdot.yaml"
refuse 'mounts files outside deploy/' v1.0.0-alpha.1 "$work/dotdot.yaml"
printf 'services:\n  core:\n    build:\n      context: .\n    volumes:\n      - ./deploy/caddy/Caddyfile:/x:ro\n' > "$work/build.yaml"
refuse 'still builds images' v1.0.0-alpha.1 "$work/build.yaml"
printf 'services:\n  core:\n    image: x\n' > "$work/none.yaml"
refuse 'bind-mounts no deploy files' v1.0.0-alpha.1 "$work/none.yaml"
git rm -qf deploy/release/module-key.pub
commit 'Missing key fixture'
refuse 'deploy/release/module-key.pub is missing at HEAD' HEAD "$work/compose.yaml"
if sh "$script" --help > "$work/usage.log" 2>&1; then fail 'accepted wrong argument count'; fi
grep -q '^usage:' "$work/usage.log" || fail 'missing usage'
echo "PASS package-install: missing file, unknown ref, mounts outside deploy/, unrendered compose and argument refusals"

# This repository: the rendered release compose must be fully covered at HEAD.
cd "$root"
python3 - "$work/digests.json" <<'PY'
import json
import sys

images = []
for name, digit in (('togavsu-core', 'a'), ('togavsu-supervisor', 'b'), ('togavsu-laya', 'c'), ('togavsu-postgres', 'd')):
    digest = 'sha256:' + digit * 64
    images.append({'name': name, 'digest': digest, 'ref': 'ghcr.io/charitonmedia/' + name + '@' + digest})
# The edge proxy image is recorded like the others.
images.append({'name': 'togavsu-caddy', 'digest': 'sha256:' + 'e' * 64,
               'ref': 'ghcr.io/charitonmedia/togavsu-caddy@sha256:' + 'e' * 64})
json.dump({'tag': 'v1.0.0-alpha.1', 'images': images}, open(sys.argv[1], 'w'))
PY
bash scripts/release/render-compose.sh "$work/digests.json" > "$work/release.yaml"
sh "$script" HEAD "$work/release.yaml" "$work/release.zip" > /dev/null
python3 - "$work/release.zip" "$work/release.yaml" <<'PY'
import re
import sys
import zipfile

text = open(sys.argv[2]).read()
mounts = {'togavsu/' + m for m in re.findall(r'^\s*-\s*\./(deploy/[^:\s]+):', text, re.M)}
assert mounts, 'release compose mounts nothing'
with zipfile.ZipFile(sys.argv[1]) as archive:
    names = {entry.filename for entry in archive.infolist()}
missing = mounts - names
assert not missing, missing
assert {'togavsu/compose.yaml', 'togavsu/deploy/release/cosign.pub', 'togavsu/deploy/release/module-key.pub',
        'togavsu/deploy/trust/trust-local-certificate.ps1', 'togavsu/deploy/trust/trust-local-certificate.sh',
        'togavsu/deploy/upgrade/recompose-core.sh'} <= names
assert not any('/controller/' in n or n.endswith('Dockerfile') for n in names), names
assert not any('/laya/' in n or '/laya-models/' in n or n.endswith('.safetensors') for n in names), names
PY
echo "PASS package-install: this repository's release compose has every mounted deploy file and both trust scripts in the zip"
