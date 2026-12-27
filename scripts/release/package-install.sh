#!/usr/bin/env bash
# Builds the install zip a firm downloads from the release page: the rendered release
# compose.yaml plus every deploy file it bind-mounts, the two release public keys and
# the scripts that trust a local certificate on staff computers (deploy/trust, when the
# tag has them; older tags predate them), all read from the tag (never the working tree).
# Run from the repository being packaged.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
if [[ $# != 3 ]]; then
  echo "usage: $0 <tag-or-commit> <release compose.yaml> <out.zip>" >&2
  exit 1
fi
python3 - "$@" <<'PY'
import os
import re
import subprocess
import sys
import tempfile
import zipfile

ref, compose, output = sys.argv[1:]

def refuse(message):
    sys.exit('package-install refused: ' + message)

try:
    text = open(compose, encoding='utf-8').read()
except OSError as error:
    refuse('cannot read compose file: ' + str(error))
sources = re.findall(r'^\s*-\s*(\./[^:\s]+):', text, re.M)
if not sources:
    refuse('compose.yaml bind-mounts no deploy files')
outside = sorted({s for s in sources if not s.startswith('./deploy/') or '..' in s})
if outside:
    refuse('compose.yaml mounts files outside deploy/: ' + ', '.join(outside))
if re.search(r'^\s*build:', text, re.M):
    refuse('compose.yaml still builds images; package the rendered release compose')
paths = sorted({s[2:] for s in sources} | {'deploy/release/cosign.pub', 'deploy/release/module-key.pub'})
optional = ['deploy/trust/trust-local-certificate.ps1', 'deploy/trust/trust-local-certificate.sh', 'deploy/upgrade/recompose-core.sh', 'deploy/install/preflight.py', 'deploy/install/preflight.sh', 'deploy/install/preflight.ps1']

def git(*args):
    return subprocess.run(['git', *args], check=True, capture_output=True).stdout

# Distinguish historical source-available tags from incomplete Apache metadata.
# Git lookup errors are fatal; never silently omit notices on a new revision.
try:
    root_license = git('ls-tree', ref, '--', 'LICENSE').decode().split()
    notice = git('ls-tree', ref, '--', 'NOTICE').decode().split()
    hold = git('ls-tree', ref, '--', 'deploy/release/LICENSE-DISTRIBUTION-HOLD').decode().split()
    license_bytes = git('cat-file', 'blob', root_license[2]) if len(root_license) >= 4 and root_license[1] == 'blob' else b''
except (subprocess.CalledProcessError, IndexError):
    refuse('LICENSE is missing at ' + ref)
apache = b'Apache License' in license_bytes or bool(notice) or bool(hold)
if apache:
    if b'Apache License' not in license_bytes:
        refuse('Apache LICENSE is missing or invalid at ' + ref)
    paths += ['LICENSE', 'NOTICE', 'LICENSE-SUMMARY.md']
files = []
for path in paths + optional:
    try:
        listing = git('ls-tree', ref, '--', path).decode().split()
    except subprocess.CalledProcessError:
        refuse(path + ' is missing at ' + ref)
    if path in optional and not listing:
        continue
    if len(listing) < 4 or listing[1] != 'blob':
        refuse(path + ' is missing at ' + ref)
    mode = 0o755 if listing[0] == '100755' else 0o644
    files.append((path, mode, git('cat-file', 'blob', listing[2])))
with open(compose, 'rb') as stream:
    files.append(('compose.yaml', 0o644, stream.read()))

directory = os.path.dirname(os.path.abspath(output))
handle, temporary = tempfile.mkstemp(prefix=os.path.basename(output) + '.tmp.', dir=directory)
os.close(handle)
try:
    with zipfile.ZipFile(temporary, 'w', zipfile.ZIP_DEFLATED) as archive:
        for path, mode, data in sorted(files):
            # Fixed timestamp so the same tag always yields the same bytes.
            entry = zipfile.ZipInfo('togavsu/' + path, date_time=(1980, 1, 1, 0, 0, 0))
            entry.external_attr = (0o100000 | mode) << 16
            entry.compress_type = zipfile.ZIP_DEFLATED
            archive.writestr(entry, data)
    os.replace(temporary, output)
except BaseException:
    os.unlink(temporary)
    raise
print('packaged ' + output + ' with ' + str(len(files)) + ' files')
PY
