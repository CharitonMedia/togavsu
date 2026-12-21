#!/usr/bin/env bash
# Shared release plumbing. Source from bash with set -euo pipefail.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail

release_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
GH=${GH:-gh}
ORG=${ORG:-CharitonMedia}
REGISTRY=${REGISTRY:-${TOGAVSU_RELEASE_REGISTRY:-ghcr.io/charitonmedia}}
COSIGN_BIN=${COSIGN_BIN:-cosign}
TOGAVSU_MODULE_BIN=${TOGAVSU_MODULE_BIN:-togavsu-module}
RELEASE_PUBLIC_KEY=${RELEASE_PUBLIC_KEY:-$release_root/deploy/release/cosign.pub}
MODULE_PUBLIC_KEY=${MODULE_PUBLIC_KEY:-$release_root/deploy/release/module-key.pub}
read -r -a release_registry_flags <<< "${COSIGN_REGISTRY_FLAGS:-}"

release_fail() { echo "release refused: $*" >&2; exit 1; }
# All GitHub access, including the verifier, goes through this one seam.
release_gh() { "$GH" "$@"; }
release_require() {
  local tool
  for tool in "$@"; do command -v "$tool" >/dev/null || release_fail "required tool: $tool"; done
}
release_tag() { [[ $1 =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; }
release_work() {
  if [[ -n ${WORKDIR:-} ]]; then
    # Never remove a directory the caller already owns.
    [[ ! -e $WORKDIR ]] || release_fail "WORKDIR must be a new temporary directory"
    mkdir -m 700 -- "$WORKDIR"
    work=$(cd -- "$WORKDIR" && pwd)
  else
    work=$(mktemp -d)
  fi
}
release_download() { # repo, tag, asset, destination directory
  local repo=$1
  if [[ ${TOGAVSU_RELEASE_ACCEPTANCE:-0} == 1 ]]; then repo=github.com/$repo; fi
  mkdir -p -- "$4"
  release_gh release download "$2" --repo "$repo" --pattern "$3" --dir "$4"
  [[ -s $4/$3 ]] || release_fail "missing $1 $2 asset $3"
}
release_upload() { # repo, tag, file: never clobber a recorded release asset
  local repo=$1 tag=$2 file=$3 assets name existing
  name=$(basename -- "$file")
  assets=$(release_gh release view "$tag" --repo "$repo" --json assets)
  if jq -e --arg name "$name" '.assets | any(.name == $name)' <<< "$assets" >/dev/null; then
    existing=$(mktemp -d "$work/existing.XXXXXX")
    release_download "$repo" "$tag" "$name" "$existing"
    cmp -s "$file" "$existing/$name" || release_fail "$repo $tag $name already exists with different bytes"
    echo "unchanged $repo $tag $name"
  else
    # A malformed assets response must not be treated as an absent asset.
    jq -e '.assets | type == "array"' <<< "$assets" >/dev/null
    release_gh release upload "$tag" "$file" --repo "$repo"
  fi
}
release_verify_image() {
  "$COSIGN_BIN" verify --key "$RELEASE_PUBLIC_KEY" --insecure-ignore-tlog=true \
    "${release_registry_flags[@]}" "$1" >/dev/null
}

# Python's standard library handles JSON and the signed tar without adding a YAML
# dependency. Only the release manifest's simple scalar keys are read/edited here;
# togavsu-module performs the full manifest validation when packaging/verifying.
release_data() {
  python3 - "$@" <<'PY'
import base64
import hashlib
import io
import json
import pathlib
import re
import sys
import tarfile

IDS = 'documents email client-portal quickbooks lawpay-docuseal intake discovery phone phone-zoom phone-google workflows matter-wiki quick-notes todays-docket mileage-log'.split()
# The core release's images: core, supervisor and Laya, the category model (REL-01).
CORE_IMAGES = ['togavsu-core', 'togavsu-supervisor', 'togavsu-laya']
# The only Laya model files the image may ship, as paths under deploy/laya/model/:
# the weights, the encoder and tokenizer settings and the two model settings files,
# plus the optional question file. Training data and the training checkpoint never ship.
LAYA_REQUIRED = 'model.safetensors rl_agent_config.json checkpoint_meta.json encoder/config.json tokenizer/tokenizer.json tokenizer/tokenizer_config.json'.split()
LAYA_OPTIONAL = ['question.json']
SEMVER = r'[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.]+)?'
DIGEST = r'sha256:[0-9a-f]{64}'

def need(ok, message):
    if not ok:
        raise ValueError(message)

def load(path):
    return json.loads(pathlib.Path(path).read_bytes())

def scalar(value):
    value = re.split(r'\s+#', value, maxsplit=1)[0].strip()
    if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
        value = value[1:-1]
    need(value and not any(c.isspace() for c in value), 'expected a simple manifest scalar')
    return value

def field(text, key):
    matches = re.findall(r'^' + re.escape(key) + r':[ \t]*(.*)$', text, re.M)
    need(len(matches) == 1, 'expected exactly one manifest ' + key)
    return scalar(matches[0])

def container(text):
    lines = text.splitlines(keepends=True)
    starts = [i for i, line in enumerate(lines) if re.fullmatch(r'container:[ \t]*(?:#.*)?\r?\n?', line)]
    need(len(starts) == 1, 'expected exactly one block container:')
    start = starts[0] + 1
    end = next((i for i in range(start, len(lines)) if re.match(r'[^\s#]', lines[i])), len(lines))
    content = [(i, len(line) - len(line.lstrip(' '))) for i, line in enumerate(lines[start:end], start)
               if line.strip() and not line.lstrip().startswith('#')]
    need(content, 'empty container')
    indent = min(n for _, n in content)
    need(indent > 0, 'container children must be indented')
    found = {}
    for key in ('image', 'digest'):
        matches = [(i, re.fullmatch(r'( {' + str(indent) + r'}' + key + r':[ \t]*)([^\r\n]*?)([ \t]+#.*)?(\r?\n)?', lines[i]))
                   for i, n in content if n == indent and re.match(r' *' + key + r':', lines[i])]
        need(len(matches) == 1 and matches[0][1], 'expected exactly one container.' + key)
        found[key] = matches[0]
    return lines, found

def check_tag(tag, version):
    need(re.fullmatch(SEMVER, version), 'invalid module version: ' + version)
    need(tag == 'v' + version or re.fullmatch(re.escape('v' + version) + r'-rc\.[1-9][0-9]*', tag),
         'tag/version mismatch: ' + tag + ' versus ' + version)

def manifest(text, ident, version, image, digest):
    need(field(text, 'id') == ident and field(text, 'version') == version, 'package id/version mismatch')
    _, found = container(text)
    need(scalar(found['image'][1][2]) == image, 'package container.image mismatch')
    need(scalar(found['digest'][1][2]) == digest, 'package container.digest mismatch')

def main(args):
    mode, *a = args
    if mode == 'ids':
        print('\n'.join(IDS))
    elif mode == 'tags':
        rows = [line.split() for line in pathlib.Path(a[0]).read_text().splitlines() if line.strip() and not line.lstrip().startswith('#')]
        need(all(len(row) == 2 for row in rows), 'module tags file must contain <id> <tag> lines')
        need(len(rows) == len(IDS) and {r[0] for r in rows} == set(IDS), 'module tags must name each of the 15 alpha modules exactly once')
        tags = dict(rows)
        for ident in IDS:
            need(re.fullmatch('v' + SEMVER, tags[ident]), 'invalid module tag: ' + tags[ident])
            print(ident, tags[ident])
    elif mode == 'version':
        print(field(pathlib.Path(a[0]).read_bytes().decode('utf-8'), 'version'))
    elif mode in ('info', 'patch'):
        path, ident, tag = a[:3]
        text = pathlib.Path(path).read_bytes().decode('utf-8')
        need(field(text, 'id') == ident, 'manifest id mismatch: ' + ident)
        version = field(text, 'version')
        check_tag(tag, version)
        if mode == 'patch':
            image, digest = a[3:]
            need(re.fullmatch(DIGEST, digest), 'invalid patch digest')
            lines, found = container(text)
            for key, value in [('image', image), ('digest', digest)]:
                i, match = found[key]
                # Preserve every other byte, including comments and line endings.
                lines[i] = match[1] + value + (match[3] or '') + (match[4] or '')
            patched = ''.join(lines)
            manifest(patched, ident, version, image, digest)
            pathlib.Path(path).write_bytes(patched.encode('utf-8'))
            manifest(pathlib.Path(path).read_bytes().decode('utf-8'), ident, version, image, digest)
        print(version)
    elif mode == 'digests':
        path, tag, registry, ident = a
        doc = load(path)
        need(doc['tag'] == tag and doc['signed'] is False and doc['transparency_log'] is False, 'invalid digests.json release metadata')
        need(isinstance(doc['revision'], str) and doc['revision'], 'missing release revision')
        names = ['togavsu-' + ident] if ident else CORE_IMAGES
        images = doc['images']
        need(len(images) == len(names) and {i['name'] for i in images} == set(names), 'unexpected release images')
        if ident:
            need(doc['module'] == ident, 'digests.json module mismatch')
            check_tag(tag, doc['version'])
        for row in images:
            need(re.fullmatch(DIGEST, row['digest']), 'invalid release image digest')
            need(row['ref'] == registry + '/' + row['name'] + '@' + row['digest'], 'release image ref/digest mismatch')
            print(row['name'], row['ref'], row['digest'])
    elif mode == 'index':
        path, tag, org, registry = a
        doc = load(path)
        need(set(doc) == {'tag', 'modules'} and doc['tag'] == tag, 'modules.json core tag mismatch')
        rows = doc['modules']
        need(len(rows) == len(IDS) and {r['id'] for r in rows} == set(IDS), 'modules.json must name all 15 alpha modules exactly once')
        keys = set('id repo tag version image digest package package_url package_sha256'.split())
        for row in rows:
            need(set(row) == keys, 'invalid modules.json record shape')
            ident, version = row['id'], row['version']
            check_tag(row['tag'], version)
            repo = org + '/togavsu-' + ident
            package = ident + '.signed.json'
            image = registry + '/togavsu-' + ident + '@' + row['digest']
            need(re.fullmatch(DIGEST, row['digest']), 'invalid module digest')
            need(row['repo'] == repo and row['package'] == package and row['image'] == image, 'inconsistent modules.json record')
            need(row['package_url'] == 'https://github.com/' + repo + '/releases/download/' + row['tag'] + '/' + package, 'invalid package_url')
            need(re.fullmatch(r'[0-9a-f]{64}', row['package_sha256']), 'invalid package SHA-256')
    elif mode == 'package':
        path, ident, version, image, digest = a
        doc = load(path)
        need(doc['listing_id'] == ident and doc['version'] == version, 'signed envelope id/version mismatch')
        raw = base64.b64decode(doc['package_base64'], validate=True)
        with tarfile.open(fileobj=io.BytesIO(raw), mode='r:*') as archive:
            members = [m for m in archive.getmembers() if m.name == 'togavsu-module.yaml']
            need(len(members) == 1 and members[0].isfile(), 'expected one packaged manifest')
            text = archive.extractfile(members[0]).read().decode('utf-8')
        manifest(text, ident, version, image, digest)
    elif mode == 'laya':
        # sha256sum lines, paths relative to the model folder: <sha256>  ./<path>.
        # Prints each path and its laya-model release asset name (/ written as __).
        text = pathlib.Path(a[0]).read_bytes().decode('utf-8')
        need('\r' not in text, 'laya-model.sha256 must use plain newlines')
        paths = []
        for line in text.splitlines():
            match = re.fullmatch(r'[0-9a-f]{64} [ *]\./(\S+)', line)
            need(match, 'laya-model.sha256 lines must read <sha256>  ./<path>: ' + line)
            path = match[1]
            need(path in LAYA_REQUIRED + LAYA_OPTIONAL, 'laya-model.sha256 names a file the Laya image may not ship: ' + path)
            need(path not in paths, 'laya-model.sha256 names ' + path + ' twice')
            paths.append(path)
        missing = [path for path in LAYA_REQUIRED if path not in paths]
        need(not missing, 'laya-model.sha256 is missing ' + ', '.join(missing))
        for path in paths:
            print(path, path.replace('/', '__'))
    elif mode == 'sha256':
        print(hashlib.sha256(pathlib.Path(a[0]).read_bytes()).hexdigest())
    else:
        raise ValueError('unknown release helper: ' + mode)

try:
    main(sys.argv[1:])
except (ValueError, KeyError, TypeError, OSError, tarfile.TarError) as error:
    sys.exit('release refused: ' + str(error))
PY
}

# Filesystem-only gh adapter used by the dry run and tests. It cannot reach GitHub.
# Layout: $LOCAL_RELEASES_DIR/assets/<repo>/<tag>/<asset> and
#         $LOCAL_RELEASES_DIR/sources/<repo>/<tag>.tar.gz.
release_write_local_gh() {
  cat > "$1" <<'PY'
#!/usr/bin/env python3
import json
import os
import pathlib
import shutil
import subprocess
import sys

args = sys.argv[1:]
root = pathlib.Path(os.environ['LOCAL_RELEASES_DIR'])
log = os.environ.get('LOCAL_RELEASE_LOG')
if log:
    with open(log, 'a') as stream:
        stream.write(json.dumps(args) + '\n')

def option(name):
    return args[args.index(name) + 1]

try:
    if args[:1] == ['api']:
        parts = args[1].split('/', 4)
        if len(parts) != 5 or parts[0] != 'repos':
            raise ValueError('unexpected API route')
        repo = root / 'sources' / parts[1] / parts[2]
        if parts[3] == 'tarball':
            sys.stdout.buffer.write((repo / (parts[4] + '.tar.gz')).read_bytes())
        elif parts[3] == 'commits':
            print((repo / (parts[4] + '.commit.json')).read_text())
        elif parts[3] == 'contents' and parts[4].startswith('deploy/release?ref='):
            revision = parts[4].split('=', 1)[1]
            if len(revision) != 40 or any(x not in '0123456789abcdef' for x in revision):
                raise ValueError('unexpected release tree revision')
            print((repo / (revision + '.release-tree.json')).read_text())
        else:
            raise ValueError('unexpected API route')
    elif args[0] == 'release':
        operation, tag = args[1:3]
        directory = root / 'assets' / option('--repo') / tag
        if not directory.is_dir():
            raise ValueError('release not found: ' + str(directory))
        if operation == 'view':
            print(json.dumps({'assets': [{'name': p.name} for p in sorted(directory.iterdir())]}))
        elif operation == 'download':
            destination = pathlib.Path(option('--dir'))
            destination.mkdir(parents=True, exist_ok=True)
            name = option('--pattern')
            shutil.copyfile(directory / name, destination / name)
        elif operation == 'upload':
            source = pathlib.Path(args[3])
            target = directory / source.name
            if target.exists():
                raise ValueError('asset already exists; clobber is forbidden')
            if source.name != 'modules.json' and not source.name.endswith('.signed.json'):
                raise ValueError('unexpected upload')
            shutil.copyfile(source, target)
        else:
            raise ValueError('unexpected release operation')
    elif args[:2] == ['run', 'list']:
        path = root / 'runs' / option('--repo') / (option('--branch') + '.json')
        print(path.read_text() if path.exists() else '[]')
    elif args[:2] == ['workflow', 'run']:
        if args[2] != 'release.yml':
            raise ValueError('unexpected workflow')
        inputs = dict(args[i + 1].split('=', 1) for i, arg in enumerate(args) if arg == '-f')
        if inputs['operation'] != 'attach-signature' or option('--ref') != inputs['tag']:
            raise ValueError('unexpected dispatch')
        repo, tag = option('--repo'), inputs['tag']
        env = os.environ.copy()
        name = repo.split('/')[-1]
        env.update(TAG=tag, DIGEST=inputs['digest'], SIGNATURE=inputs['signature'], PAYLOAD=inputs['payload'],
                   DIGESTS_FILE=str(root / 'assets' / repo / tag / 'digests.json'),
                   RELEASE_KEY=env['RELEASE_PUBLIC_KEY'],
                   ALLOWED_IMAGES='togavsu-core togavsu-supervisor togavsu-laya' if name == 'togavsu' else name)
        subprocess.run(['bash', env['LOCAL_RELEASE_ATTACH_SCRIPT']], env=env, check=True)
        path = root / 'runs' / repo / (tag + '.json')
        runs = json.loads(path.read_text()) if path.exists() else []
        runs.append({'databaseId': len(runs) + 1})
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(runs))
    elif args[:2] == ['run', 'watch']:
        if '--exit-status' not in args:
            raise ValueError('watch must check exit status')
        # Dispatch ran synchronously and failed if attachment failed.
    else:
        raise ValueError('unsupported local gh call: ' + repr(args))
except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
    sys.exit('local gh: ' + str(error))
PY
  chmod 755 "$1"
}
