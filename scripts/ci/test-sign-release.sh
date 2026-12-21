#!/usr/bin/env bash
# Offline signer/verifier and Laya model fetch coverage, then a real modulekit round trip.
# No Docker.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(cd -- "$(dirname -- "$0")/../.." && pwd)
source "$root/scripts/release/lib-release.sh"
modules_dir=${MODULES_DIR:-$root/scripts/ci/testdata/release-modules}
release_require python3 jq tar go
test_work=$(mktemp -d)
trap 'rm -rf -- "$test_work"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
fail() { echo "FAIL sign-release: $*" >&2; exit 1; }
expect_refusal() { # expected message, command...
  local message=$1
  shift
  if "$@" > "$test_work/refusal.log" 2>&1; then fail "accepted: $message"; fi
  grep -Fq "$message" "$test_work/refusal.log" || { cat "$test_work/refusal.log" >&2; fail "missing refusal: $message"; }
}
mkdir "$test_work/bin"
cat > "$test_work/bin/fake" <<'PY'
#!/usr/bin/env python3
import base64
import hashlib
import io
import json
import os
import pathlib
import re
import sys
import tarfile

args = sys.argv[1:]
tool = pathlib.Path(sys.argv[0]).name
state = pathlib.Path(os.environ['FAKE_STATE'])
with (state / (tool + '.log')).open('a') as log:
    log.write(json.dumps(args) + '\n')
def option(name):
    return args[args.index(name) + 1]
def scalar(text, key):
    return re.search('^' + key + r':\s*(.*?)\s*$', text, re.M)[1].strip('"\'')
if tool == 'cosign':
    operation = args[0]
    ref = args[-1]
    marker = state / ('verified-' + hashlib.sha256(ref.encode()).hexdigest())
    if operation == 'verify':
        if '--insecure-ignore-tlog=true' not in args or '--key' not in args:
            sys.exit('missing signature verification flags')
        if ref == os.environ.get('FAKE_FAIL_REF'):
            sys.exit('unsigned image: ' + ref)
        sys.exit(0 if marker.exists() or '@' not in ref else 1)
    elif operation == 'generate':
        print(json.dumps({'critical': {'image': {'docker-manifest-digest': ref.split('@')[1]}}}))
    elif operation == 'sign-blob':
        if '--tlog-upload=false' not in args:
            sys.exit('transparency log upload forbidden')
        pathlib.Path(option('--output-signature')).write_text('c2lnbmF0dXJl')
    elif operation == 'attach':
        marker.touch()
    else:
        sys.exit('unexpected cosign call')
elif tool == 'togavsu-module':
    if args[0] == 'key':
        print('test-module-public')
    elif args[0] == 'package':
        if '-installable' not in args:
            sys.exit('must package installable form')
        directory = pathlib.Path(option('-dir'))
        text = (directory / 'togavsu-module.yaml').read_text()
        output = io.BytesIO()
        with tarfile.open(fileobj=output, mode='w') as archive:
            for path in sorted(directory.rglob('*')):
                if path.is_file():
                    body = path.read_bytes()
                    member = tarfile.TarInfo(path.relative_to(directory).as_posix())
                    member.size = len(body)
                    archive.addfile(member, io.BytesIO(body))
        package = {'listing_id': scalar(text, 'id'), 'version': scalar(text, 'version'),
                   'package_base64': base64.b64encode(output.getvalue()).decode(), 'fake_signature': 'valid'}
        pathlib.Path(option('-out')).write_text(json.dumps(package, sort_keys=True))
    elif args[0] == 'verify':
        package = json.loads(pathlib.Path(option('-file')).read_text())
        if package.get('fake_signature') != 'valid':
            sys.exit('bad module signature')
    else:
        sys.exit('unexpected module command')
elif tool == 'docker':
    if args[:4] != ['run', '--rm', '--entrypoint', 'cat']:
        sys.exit('unexpected docker call')
    sys.stdout.buffer.write(pathlib.Path(os.environ.get('FAKE_SHIPPED_KEY', os.environ['RELEASE_PUBLIC_KEY'])).read_bytes())
PY
chmod 755 "$test_work/bin/fake"
for name in cosign togavsu-module docker; do ln -s fake "$test_work/bin/$name"; done
release_write_local_gh "$test_work/bin/gh"
cat > "$test_work/attach.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
ref=$(jq -r --arg digest "$DIGEST" '.images[] | select(.digest == $digest) | .ref' "$DIGESTS_FILE")
name=${ref%@*}
name=${name##*/}
[[ " $ALLOWED_IMAGES " == *" $name "* ]] || exit 1
"$COSIGN_BIN" attach signature "$ref"
SH
export GH=$test_work/bin/gh COSIGN_BIN=$test_work/bin/cosign
export TOGAVSU_MODULE_BIN=$test_work/bin/togavsu-module DOCKER=$test_work/bin/docker
export LOCAL_RELEASES_DIR=$test_work/releases LOCAL_RELEASE_LOG=$test_work/gh.log
export LOCAL_RELEASE_ATTACH_SCRIPT=$test_work/attach.sh FAKE_STATE=$test_work/state
export RELEASE_KEY=$test_work/cosign.key MODULE_KEY=$test_work/module.seed
export RELEASE_PUBLIC_KEY=$test_work/cosign.pub MODULE_PUBLIC_KEY=$test_work/module.pub
export REGISTRY=ghcr.io/charitonmedia ORG=CharitonMedia
unset WORKDIR TOGAVSU_RELEASE_REGISTRY COSIGN_REGISTRY_FLAGS TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK
mkdir "$FAKE_STATE"
printf 'test-release-public\n' > "$RELEASE_PUBLIC_KEY"
printf 'test-module-public\n' > "$MODULE_PUBLIC_KEY"
# Deliberately non-key sentinel files; no release secrets are involved in fakes.
printf 'fake\n' > "$RELEASE_KEY"
printf 'fake\n' > "$MODULE_KEY"
tag=v1.0.0-alpha.1.rc.1
release_data ids > "$test_work/ids"
signer=$root/scripts/release/sign-release.sh
verifier=$root/scripts/release/verify-release.sh
expect_refusal 'usage:' bash "$signer"
expect_refusal 'not a release tag' bash "$signer" bogus "$test_work/tags"
expect_refusal 'module tags file is missing' bash "$signer" "$tag" "$test_work/missing"
printf 'documents v1.1.0\n' > "$test_work/incomplete"
expect_refusal '15 alpha modules' bash "$signer" "$tag" "$test_work/incomplete"

# Generate workflow-shaped assets and GitHub-shaped source tarballs for all 15
# unmodified reference packages. Patch tests compare every byte outside two lines.
python3 - "$modules_dir" "$test_work" "$tag" "$(git -C "$root" rev-parse HEAD)" <<'PY'
import hashlib, json, pathlib, re, sys, tarfile, zipfile
sources, work, tag = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2]), sys.argv[3]
revision = sys.argv[4]
ids = (work / 'ids').read_text().splitlines()
registry, org = 'ghcr.io/charitonmedia', 'CharitonMedia'
def image(name):
    digest = 'sha256:' + hashlib.sha256(name.encode()).hexdigest()
    return {'name': name, 'ref': registry + '/' + name + '@' + digest, 'digest': digest}
def write(repo, tag, images, extra):
    directory = work / 'releases/assets' / repo / tag
    directory.mkdir(parents=True)
    record = dict(tag=tag, revision=revision, signed=False, transparency_log=False, images=images, **extra)
    (directory / 'digests.json').write_text(json.dumps(record))
write(org + '/togavsu', tag, [image('togavsu-core'), image('togavsu-supervisor'), image('togavsu-laya')], {})
core_tree = work / 'releases/sources' / org / 'togavsu'
core_tree.mkdir(parents=True)
(core_tree / (tag + '.commit.json')).write_text(json.dumps({'sha': revision}))
(core_tree / (revision + '.release-tree.json')).write_text('[{"name":"cosign.pub"}]')
with zipfile.ZipFile(work / 'releases/assets' / org / 'togavsu' / tag / 'togavsu-setup-skill.zip', 'w') as archive:
    archive.writestr('togavsu-setup/SKILL.md', '# Setup fixture\n')
install_compose = 'services:\n  caddy:\n    volumes:\n      - ./deploy/caddy/Caddyfile:/etc/caddy/Caddyfile:ro\n      - caddy-data:/data\n'
with zipfile.ZipFile(work / 'releases/assets' / org / 'togavsu' / tag / ('togavsu-install-' + tag + '.zip'), 'w') as archive:
    archive.writestr('togavsu/compose.yaml', install_compose)
    for path in ('deploy/caddy/Caddyfile', 'deploy/release/cosign.pub', 'deploy/release/module-key.pub'):
        archive.writestr('togavsu/' + path, 'fixture\n')
with (work / 'tags').open('w') as tags:
    for ident in ids:
        source = sources / ident / 'package'
        text = (source / 'togavsu-module.yaml').read_text()
        version = re.search(r'^version:\s*(.*?)\s*$', text, re.M)[1].strip('"\'')
        module_tag = 'v' + version + '-rc.1'
        tags.write(ident + ' ' + module_tag + '\n')
        repo = org + '/togavsu-' + ident
        write(repo, module_tag, [image('togavsu-' + ident)], dict(module=ident, version=version))
        archive = work / 'releases/sources' / repo / (module_tag + '.tar.gz')
        archive.parent.mkdir(parents=True)
        with tarfile.open(archive, 'w:gz') as tar:
            tar.add(source, arcname=ident + '/package')
PY
while read -r id module_tag; do
  source_manifest=$modules_dir/$id/package/togavsu-module.yaml
  cp "$source_manifest" "$test_work/manifest.yaml"
  digest=sha256:$(printf '%064d' 1)
  release_data patch "$test_work/manifest.yaml" "$id" "$module_tag" "example.test/togavsu-$id" "$digest" >/dev/null
  python3 - "$source_manifest" "$test_work/manifest.yaml" "$id" "$digest" <<'PY'
import pathlib, re, sys
old, new = [pathlib.Path(p).read_bytes() for p in sys.argv[1:3]]
expected = re.sub(rb'(?m)^(  image: )[^\r\n]*', lambda m: m[1] + ('example.test/togavsu-' + sys.argv[3]).encode(), old)
expected = re.sub(rb'(?m)^(  digest: )[^\r\n]*', lambda m: m[1] + sys.argv[4].encode(), expected)
if new != expected:
    sys.exit('patch changed bytes outside container.image/container.digest')
PY
done < "$test_work/tags"
echo "PASS argument checks and minimal manifest patches for 15 reference modules"
cat > "$test_work/edge.yaml" <<'YAML'
id: documents
version: '1.1.0'
container: # keep this comment
  image: "old.example/documents" # keep image comment
  digest: 'sha256:old' # keep digest comment
  port: 8080
other:
  image: keep-this-image
  digest: keep-this-digest
YAML
cp "$test_work/edge.yaml" "$test_work/edge.good"
release_data patch "$test_work/edge.yaml" documents v1.1.0-rc.1 example.test/documents "$digest" >/dev/null
grep -qx '  image: example.test/documents # keep image comment' "$test_work/edge.yaml"
grep -qx "  digest: $digest # keep digest comment" "$test_work/edge.yaml"
grep -qx '  image: keep-this-image' "$test_work/edge.yaml"
grep -qx '  digest: keep-this-digest' "$test_work/edge.yaml"
sed '/  port:/i\  digest: duplicate' "$test_work/edge.good" > "$test_work/duplicate.yaml"
expect_refusal 'exactly one container.digest' release_data patch "$test_work/duplicate.yaml" documents v1.1.0 example.test/documents "$digest"
sed '/^  digest:/d' "$test_work/edge.good" > "$test_work/missing.yaml"
expect_refusal 'exactly one container.digest' release_data patch "$test_work/missing.yaml" documents v1.1.0 example.test/documents "$digest"
expect_refusal 'tag/version mismatch' release_data info "$test_work/edge.good" documents v1.1.00-rc.1
echo "PASS manifest comments, sibling keys, duplicate/missing keys and exact version boundary"

# Reject mismatched tags before any signing side effects.
cp "$test_work/tags" "$test_work/bad-tags"
sed -i '1s/ v.*/ v999.0.0/' "$test_work/bad-tags"
python3 - "$LOCAL_RELEASES_DIR" <<'PY'
import json, pathlib, shutil, sys
root = pathlib.Path(sys.argv[1])
directory = root / 'assets/CharitonMedia/togavsu-documents'
old = next(directory.iterdir())
new = directory / 'v999.0.0'
shutil.copytree(old, new)
record = json.loads((new / 'digests.json').read_text())
record.update(tag='v999.0.0', version='999.0.0')
(new / 'digests.json').write_text(json.dumps(record))
source = root / 'sources/CharitonMedia/togavsu-documents'
shutil.copyfile(next(source.iterdir()), source / 'v999.0.0.tar.gz')
PY
expect_refusal 'tag/version mismatch' bash "$signer" "$tag" "$test_work/bad-tags"
[[ ! -f $FAKE_STATE/cosign.log ]] || fail 'signed before validating all tags'
# The core release must record exactly core, supervisor and togavsu-laya (REL-01, REL-02).
core_digests=$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/$tag/digests.json
cp "$core_digests" "$test_work/core-digests.good"
jq '.images |= map(select(.name != "togavsu-laya"))' "$test_work/core-digests.good" > "$core_digests"
expect_refusal 'unexpected release images' bash "$signer" "$tag" "$test_work/tags"
jq '.images += [.images[0] | .name = "togavsu-extra" | .ref = ("ghcr.io/charitonmedia/togavsu-extra@" + .digest)]' \
  "$test_work/core-digests.good" > "$core_digests"
expect_refusal 'unexpected release images' bash "$signer" "$tag" "$test_work/tags"
cp "$test_work/core-digests.good" "$core_digests"
[[ ! -f $FAKE_STATE/cosign.log ]] || fail 'signed before validating the core image record'
echo "PASS core digest record must name togavsu-core, togavsu-supervisor and togavsu-laya, refused before signing"

# These markers model an already verified core, so the signer may not rely
# on a later attach-signature job to enforce the selected revision's hold.
while read -r ref; do
  sum=$(printf '%s' "$ref" | sha256sum)
  touch "$FAKE_STATE/verified-${sum%% *}"
done < <(jq -r '.images[].ref' "$core_digests")
core_tree="$LOCAL_RELEASES_DIR/sources/$ORG/togavsu/$(jq -r .revision "$core_digests").release-tree.json"
cp "$core_tree" "$test_work/release-tree.good"
printf '[{"name":"LICENSE-DISTRIBUTION-HOLD"}]\n' > "$core_tree"
rm -f "$FAKE_STATE/togavsu-module.log"
: > "$LOCAL_RELEASE_LOG"
expect_refusal 'distribution hold' bash "$signer" "$tag" "$test_work/tags"
[[ ! -f $FAKE_STATE/cosign.log && ! -f $FAKE_STATE/togavsu-module.log ]] || fail 'used signing tools for a held tag'
! grep -Eq '"upload"|"workflow"' "$LOCAL_RELEASE_LOG" || fail 'dispatched or uploaded for a held tag'
rm -f "$FAKE_STATE"/verified-*
cp "$test_work/release-tree.good" "$core_tree"
jq '.revision = "0000000000000000000000000000000000000000"' "$test_work/core-digests.good" > "$core_digests"
expect_refusal 'core digest record does not match' bash "$signer" "$tag" "$test_work/tags"
printf '\n' >> "$core_digests"
cat "$test_work/core-digests.good" >> "$core_digests"
expect_refusal 'core digest record does not match' bash "$signer" "$tag" "$test_work/tags"
cp "$test_work/core-digests.good" "$core_digests"
echo "PASS held tag with verified images and wrong/concatenated revision records refused before signing"

# REL-01: the release workflow fetches the Laya model files from the laya-model-v4 draft
# release (asset names are model-folder paths with / written as __) and checks each
# against deploy/release/laya-model.sha256 before any image is built or pushed.
fetcher=$root/scripts/release/fetch-laya-model.sh
laya_assets=$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/laya-model-v4
laya_files='model.safetensors rl_agent_config.json checkpoint_meta.json encoder/config.json tokenizer/tokenizer.json tokenizer/tokenizer_config.json question.json'
mkdir -p "$laya_assets" "$test_work/laya-source/encoder" "$test_work/laya-source/tokenizer"
for path in $laya_files; do
  printf 'laya fixture %s\n' "$path" > "$test_work/laya-source/$path"
  cp "$test_work/laya-source/$path" "$laya_assets/${path//\//__}"
done
# shellcheck disable=SC2086 # one path per word
(cd "$test_work/laya-source" && for path in $laya_files; do sha256sum "./$path"; done) > "$test_work/laya.sha256"
grep -v '  ./question.json$' "$test_work/laya.sha256" > "$test_work/laya-required.sha256"
export LAYA_MODEL_SHA256=$test_work/laya.sha256
laya_fetch() { # build context directory
  bash "$fetcher" "$1" > "$test_work/laya-fetch.log" 2>&1 || { cat "$test_work/laya-fetch.log" >&2; return 1; }
}
laya_listed() { # build context directory, hashes file: the model folder holds exactly the listed files
  diff <(cd "$1/model" && find . -type f | sort) <(sed 's/^[0-9a-f]*  //' "$2" | sort) >/dev/null
}
mkdir "$test_work/laya-ok"
laya_fetch "$test_work/laya-ok" || fail 'Laya model fetch'
laya_listed "$test_work/laya-ok" "$LAYA_MODEL_SHA256" || fail 'Laya model folder does not hold exactly the listed files'
cmp -s "$test_work/laya-ok/model.sha256" "$LAYA_MODEL_SHA256" || fail 'model.sha256 is not the committed hashes'
cmp -s "$test_work/laya-ok/model/encoder/config.json" "$test_work/laya-source/encoder/config.json" || fail 'encoder__config.json not placed at encoder/config.json'
(cd "$test_work/laya-ok/model" && sha256sum --strict --quiet -c ../model.sha256) || fail 'Dockerfile check of model.sha256'
mkdir -p "$test_work/laya-rerun/model"
cp "$LAYA_MODEL_SHA256" "$test_work/laya-rerun/model.sha256"
laya_fetch "$test_work/laya-rerun" || fail 'Laya fetch into an empty model folder with the same model.sha256'
mkdir -p "$test_work/laya-readme/model"
printf 'The category model files go here.\n' > "$test_work/laya-readme/model/README.md"
laya_fetch "$test_work/laya-readme" || fail 'Laya fetch into a model folder holding only the committed README.md'
cmp -s "$test_work/laya-readme/model/model.safetensors" "$test_work/laya-source/model.safetensors" || fail 'Laya fetch beside README.md'
[[ $(find "$test_work/laya-readme/model" -type f ! -perm -o=r | wc -l) == 0 ]] || fail 'a fetched Laya model file is not readable by the service user'
mkdir "$test_work/laya-required"
LAYA_MODEL_SHA256=$test_work/laya-required.sha256 laya_fetch "$test_work/laya-required" || fail 'Laya fetch without question.json'
laya_listed "$test_work/laya-required" "$test_work/laya-required.sha256" || fail 'unlisted question.json was fetched'
laya_refusal() { # expected message, hashes file
  rm -rf -- "$test_work/laya-refused"
  mkdir "$test_work/laya-refused"
  expect_refusal "$1" env LAYA_MODEL_SHA256="$2" bash "$fetcher" "$test_work/laya-refused"
  [[ ! -e $test_work/laya-refused/model && ! -e $test_work/laya-refused/model.sha256 ]] || fail "refused Laya fetch left model files: $1"
}
mv "$laya_assets/tokenizer__tokenizer.json" "$test_work/tokenizer.good"
laya_refusal 'local gh:' "$LAYA_MODEL_SHA256"
mv "$test_work/tokenizer.good" "$laya_assets/tokenizer__tokenizer.json"
cp "$laya_assets/model.safetensors" "$test_work/weights.good"
printf 'changed weights\n' > "$laya_assets/model.safetensors"
laya_refusal 'does not match' "$LAYA_MODEL_SHA256"
mv "$test_work/weights.good" "$laya_assets/model.safetensors"
laya_refusal 'Laya model hashes are missing' "$test_work/no-such.sha256"
grep -v 'encoder/config.json$' "$LAYA_MODEL_SHA256" > "$test_work/laya-case.sha256"
laya_refusal 'laya-model.sha256 is missing encoder/config.json' "$test_work/laya-case.sha256"
{ cat "$LAYA_MODEL_SHA256"; printf '%064d  ./training/train.jsonl\n' 0; } > "$test_work/laya-case.sha256"
laya_refusal 'may not ship: training/train.jsonl' "$test_work/laya-case.sha256"
{ cat "$LAYA_MODEL_SHA256"; printf '%064d  ./checkpoint.pt\n' 0; } > "$test_work/laya-case.sha256"
laya_refusal 'may not ship: checkpoint.pt' "$test_work/laya-case.sha256"
{ cat "$LAYA_MODEL_SHA256"; head -n 1 "$LAYA_MODEL_SHA256"; } > "$test_work/laya-case.sha256"
laya_refusal 'twice' "$test_work/laya-case.sha256"
sed '1s|  ./|  |' "$LAYA_MODEL_SHA256" > "$test_work/laya-case.sha256"
laya_refusal 'lines must read' "$test_work/laya-case.sha256"
sed 's/$/\r/' "$LAYA_MODEL_SHA256" > "$test_work/laya-case.sha256"
laya_refusal 'plain newlines' "$test_work/laya-case.sha256"
mkdir -p "$test_work/laya-stale/model"
printf 'stale\n' > "$test_work/laya-stale/model/extra.bin"
expect_refusal 'already holds files' bash "$fetcher" "$test_work/laya-stale"
mkdir "$test_work/laya-other-hashes"
cp "$test_work/laya-required.sha256" "$test_work/laya-other-hashes/model.sha256"
expect_refusal 'model.sha256 differs from' bash "$fetcher" "$test_work/laya-other-hashes"
expect_refusal 'Laya build context is missing' bash "$fetcher" "$test_work/no-such-context"
[[ ! -e $test_work/laya-other-hashes/model ]] || fail 'refused Laya fetch created a model folder'
unset LAYA_MODEL_SHA256
echo "PASS Laya model fetch: asset mapping, exact file set, model.sha256 copy, optional question.json, committed README.md, readable files, missing/changed file, hashes-file and stale-folder refusals"

# Full offline signing run: 18 dispatches (core, supervisor, togavsu-laya and 15 modules), 15 packages on
# module releases, the same 15 and one index on the core release.
WORKDIR=$test_work/requested-work bash "$signer" "$tag" "$test_work/tags" > "$test_work/sign.log" 2>&1 || { cat "$test_work/sign.log" >&2; fail 'full signing run'; }
[[ ! -e $test_work/requested-work ]] || fail 'WORKDIR was not removed'
index=$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/$tag/modules.json
release_data index "$index" "$tag" "$ORG" "$REGISTRY"
python3 - "$test_work" "$index" <<'PY'
import hashlib, json, pathlib, sys
root, index = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
calls = [json.loads(line) for line in (root / 'gh.log').read_text().splitlines()]
dispatches = [row for row in calls if row[:2] == ['workflow', 'run']]
uploads = [row for row in calls if row[:2] == ['release', 'upload']]
if len(dispatches) != 18 or len(uploads) != 31:
    sys.exit('expected exactly 18 image dispatches and 31 asset uploads')
core = json.loads((index.parent / 'digests.json').read_text())
signed = {arg for row in dispatches if row[row.index('--repo') + 1] == 'CharitonMedia/togavsu' for arg in row if arg.startswith('digest=')}
if signed != {'digest=' + image['digest'] for image in core['images']} or len(core['images']) != 3:
    sys.exit('core release dispatches must sign togavsu-core, togavsu-supervisor and togavsu-laya')
for row in calls:
    if row[0] not in ['api', 'release', 'workflow', 'run'] or '--clobber' in row:
        sys.exit('unexpected GitHub mutation')
for row in json.loads(index.read_text())['modules']:
    assert row['package'] == row['id'] + '.signed.json', row
    assert row['package_url'] == ('https://github.com/' + row['repo'] + '/releases/download/'
                                  + row['tag'] + '/' + row['id'] + '.signed.json'), row
    package = root / 'releases/assets' / row['repo'] / row['tag'] / row['package']
    if hashlib.sha256(package.read_bytes()).hexdigest() != row['package_sha256']:
        sys.exit('modules.json package hash mismatch')
    core_copy = index.parent / row['package']
    if core_copy.read_bytes() != package.read_bytes():
        sys.exit('core release package differs from module release package')
PY
echo "PASS full flow and C5 modules.json shape, package names, URLs and hashes"
cp "$LOCAL_RELEASE_LOG" "$test_work/first-gh.log"
cp "$FAKE_STATE/cosign.log" "$test_work/first-cosign.log"
bash "$signer" "$tag" "$test_work/tags" > "$test_work/rerun.log" 2>&1 || { cat "$test_work/rerun.log" >&2; fail 'idempotent rerun'; }
python3 - "$test_work" <<'PY'
import json, pathlib, sys
root = pathlib.Path(sys.argv[1])
for path, prefix, forbidden in [('gh.log', 'first-gh.log', [('workflow', 'run'), ('release', 'upload')]),
                               ('state/cosign.log', 'first-cosign.log', [('sign-blob',), ('generate',)])]:
    before = (root / prefix).read_text().splitlines()
    after = (root / path).read_text().splitlines()[len(before):]
    if any(any(tuple(json.loads(line)[:len(pattern)]) == pattern for pattern in forbidden) for line in after):
        sys.exit('rerun signed, dispatched or uploaded unchanged content')
PY
echo "PASS skip-if-verified and byte-identical package/index rerun"
env TOGAVSU_RELEASE_TAG="$tag" sh "$verifier" > "$test_work/verify.log"
grep -q '^verified togavsu-setup-skill.zip contains togavsu-setup/SKILL.md' "$test_work/verify.log" || fail 'skill was not verified'
skill=$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/$tag/togavsu-setup-skill.zip
mv "$skill" "$test_work/skill.good.zip"
expect_refusal 'togavsu-setup-skill.zip' env TOGAVSU_RELEASE_TAG="$tag" sh "$verifier"
env TOGAVSU_RELEASE_TAG="$tag" TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK=1 sh "$verifier" > "$test_work/skip-skill.log"
grep -q '^SKIP setup skill check: local dry run' "$test_work/skip-skill.log" || fail 'dry-run flag did not skip explicitly'
expect_refusal 'skill check may only be skipped for a local dry run' env -u LOCAL_RELEASES_DIR \
  TOGAVSU_RELEASE_TAG="$tag" TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK=1 sh "$verifier"
python3 - "$skill" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], 'w') as archive:
    archive.writestr('wrong-prefix/SKILL.md', '# Wrong path\n')
PY
expect_refusal 'must contain readable togavsu-setup/SKILL.md' env TOGAVSU_RELEASE_TAG="$tag" sh "$verifier"
printf 'not a zip\n' > "$skill"
expect_refusal 'must contain readable togavsu-setup/SKILL.md' env TOGAVSU_RELEASE_TAG="$tag" sh "$verifier"
mv "$test_work/skill.good.zip" "$skill"
echo "PASS setup skill required by default, missing/invalid/wrong-content ZIP refusals and explicit local dry-run skip"
grep -q "^verified togavsu-install-$tag.zip holds compose.yaml and its 1 mounted deploy files and both release keys" "$test_work/verify.log" || fail 'install zip was not verified'
install=$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/$tag/togavsu-install-$tag.zip
mv "$install" "$test_work/install.good.zip"
expect_refusal "togavsu-install-$tag.zip" env TOGAVSU_RELEASE_TAG="$tag" sh "$verifier"
install_case() { # refusal, then lines of "path<TAB>content" to write
  local message=$1
  shift
  python3 - "$install" "$@" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], 'w') as archive:
    for entry in sys.argv[2:]:
        path, content = entry.split('\t', 1)
        archive.writestr(path, content.replace('\\n', '\n'))
PY
  expect_refusal "$message" env TOGAVSU_RELEASE_TAG="$tag" TOGAVSU_DRY_RUN_SKIP_SKILL_CHECK=1 sh "$verifier"
}
mount='services:\n  caddy:\n    volumes:\n      - ./deploy/caddy/Caddyfile:/etc/caddy/Caddyfile:ro\n'
keys=("togavsu/deploy/release/cosign.pub"$'\t'"k" "togavsu/deploy/release/module-key.pub"$'\t'"k")
install_case 'is missing togavsu/compose.yaml' "togavsu/deploy/caddy/Caddyfile"$'\t'"x" "${keys[@]}"
install_case 'is missing togavsu/deploy/caddy/Caddyfile' "togavsu/compose.yaml"$'\t'"$mount" "${keys[@]}"
install_case 'is missing togavsu/deploy/release/module-key.pub' "togavsu/compose.yaml"$'\t'"$mount" \
  "togavsu/deploy/caddy/Caddyfile"$'\t'"x" "togavsu/deploy/release/cosign.pub"$'\t'"k"
install_case 'no ./deploy mounts' "togavsu/compose.yaml"$'\t'"services: {}\n" "${keys[@]}"
install_case 'still builds images' "togavsu/compose.yaml"$'\t'"services:\n  core:\n    build:\n      context: .\n    volumes:\n      - ./deploy/caddy/Caddyfile:/x\n" \
  "togavsu/deploy/caddy/Caddyfile"$'\t'"x" "${keys[@]}"
install_case 'from outside deploy/' "togavsu/compose.yaml"$'\t'"services:\n  core:\n    volumes:\n      - ./deploy/../.env:/x\n" "${keys[@]}"
printf 'not a zip\n' > "$install"
expect_refusal 'is not a readable zip' env TOGAVSU_RELEASE_TAG="$tag" sh "$verifier"
mv "$test_work/install.good.zip" "$install"
echo "PASS install zip required, missing compose/mount/key, builds, outside-deploy and bad ZIP refusals"
for name in togavsu-core togavsu-supervisor togavsu-laya; do
  ref=$(jq -r --arg name "$name" '.images[] | select(.name == $name) | .ref' "$core_digests")
  expect_refusal 'unsigned image:' env TOGAVSU_RELEASE_TAG="$tag" FAKE_FAIL_REF="$ref" sh "$verifier"
done
expect_refusal 'supervisor image ships a different cosign.pub' env TOGAVSU_RELEASE_TAG="$tag" FAKE_SHIPPED_KEY="$MODULE_PUBLIC_KEY" sh "$verifier"
first_ref=$(jq -r '.modules[0].image' "$index")
expect_refusal 'unsigned image:' env TOGAVSU_RELEASE_TAG="$tag" FAKE_FAIL_REF="$first_ref" sh "$verifier"
echo "PASS sh entrypoint, unsigned core/supervisor/laya/module and shipped-key refusals"
pending=$(env GH=gh GITHUB_ACTIONS=true GH_TOKEN= GITHUB_TOKEN= TOGAVSU_RELEASE_TAG="$tag" sh "$verifier" 2>&1) && status=0 || status=$?
[[ $status == 3 && $pending == *'PENDING signed release: this job has no GitHub token'* ]] || fail "tokenless Actions job must stay pending, got $status: $pending"
echo "PASS tokenless Actions job stays pending"

first_id=$(jq -r '.modules[0].id' "$index")
first_tag=$(jq -r '.modules[0].tag' "$index")
first_name=$(jq -r '.modules[0].package' "$index")
package=$LOCAL_RELEASES_DIR/assets/$ORG/togavsu-$first_id/$first_tag/$first_name
cp "$package" "$test_work/package.good"
cp "$index" "$test_work/index.good"
printf '\n' >> "$package"
expect_refusal 'already exists with different bytes' bash "$signer" "$tag" "$test_work/tags"
expect_refusal 'SHA-256 mismatch' env TOGAVSU_RELEASE_TAG="$tag" sh "$verifier"
cp "$test_work/package.good" "$package"
printf '\n' >> "$index"
expect_refusal 'modules.json already exists with different bytes' bash "$signer" "$tag" "$test_work/tags"
cp "$test_work/index.good" "$index"
core_package=$LOCAL_RELEASES_DIR/assets/$ORG/togavsu/$tag/$first_name
cp "$core_package" "$test_work/core-package.good"
printf '\n' >> "$core_package"
expect_refusal "$first_name differs from the $ORG/togavsu-$first_id release asset" env TOGAVSU_RELEASE_TAG="$tag" sh "$verifier"
cp "$test_work/core-package.good" "$core_package"
echo "PASS immutable asset refusals, downloaded package SHA-256 check and core release package copy"

# These packages have matching file hashes, so the verifier must independently
# check the package signature and the manifest inside the signed archive.
jq '.fake_signature = "invalid"' "$test_work/package.good" > "$package"
jq --arg sha "$(release_data sha256 "$package")" '.modules[0].package_sha256=$sha' "$test_work/index.good" > "$index"
expect_refusal 'bad module signature' env TOGAVSU_RELEASE_TAG="$tag" bash "$verifier"
cp "$test_work/package.good" "$package"
cp "$test_work/index.good" "$index"
python3 - "$package" <<'PY'
import base64, io, json, pathlib, re, sys, tarfile
path = pathlib.Path(sys.argv[1])
record = json.loads(path.read_bytes())
source = tarfile.open(fileobj=io.BytesIO(base64.b64decode(record['package_base64'])))
out = io.BytesIO()
with source, tarfile.open(fileobj=out, mode='w') as dest:
    for member in source:
        body = source.extractfile(member).read()
        if member.name == 'togavsu-module.yaml':
            body = re.sub(rb'(?m)^(  digest: ).*$', lambda m: m[1] + b'sha256:' + b'f' * 64, body)
        member.size = len(body)
        dest.addfile(member, io.BytesIO(body))
record['package_base64'] = base64.b64encode(out.getvalue()).decode()
path.write_text(json.dumps(record))
PY
jq --arg sha "$(release_data sha256 "$package")" '.modules[0].package_sha256=$sha' "$test_work/index.good" > "$index"
expect_refusal 'package container.digest mismatch' env TOGAVSU_RELEASE_TAG="$tag" bash "$verifier"
cp "$test_work/package.good" "$package"
cp "$test_work/index.good" "$index"
jq '.modules[1]=.modules[0]' "$test_work/index.good" > "$index"
expect_refusal '15 alpha modules' env TOGAVSU_RELEASE_TAG="$tag" bash "$verifier"
cp "$test_work/index.good" "$index"
echo "PASS package signature, archived container.digest and complete-module-set checks"

# Check the real CLI, deterministic signing and archive inspection on a reference
# package with a fresh Ed25519 seed generated only inside this temporary directory.
(cd "$root" && GOPROXY=off GOSUMDB=off go build -o "$test_work/real-module" ./cmd/togavsu-module)
python3 - "$test_work/real.seed" <<'PY'
import base64, os, pathlib, sys
pathlib.Path(sys.argv[1]).write_bytes(base64.b64encode(os.urandom(32)))
os.chmod(sys.argv[1], 0o600)
PY
"$test_work/real-module" key -key "$test_work/real.seed" > "$test_work/real.pub"
cp -R "$modules_dir/documents/package" "$test_work/real-package"
version=$(release_data version "$test_work/real-package/togavsu-module.yaml")
digest=sha256:$(printf '%064d' 2)
release_data patch "$test_work/real-package/togavsu-module.yaml" documents "v$version-rc.1" \
  "$REGISTRY/togavsu-documents" "$digest" >/dev/null
for output in real.signed.json again.signed.json; do
  "$test_work/real-module" package -installable -dir "$test_work/real-package" \
    -key "$test_work/real.seed" -out "$test_work/$output" > "$test_work/real-package.log" 2>&1 || { cat "$test_work/real-package.log" >&2; fail 'real module package'; }
done
cmp -s "$test_work/real.signed.json" "$test_work/again.signed.json" || fail 'real packages are not byte-deterministic'
"$test_work/real-module" verify -pub "$test_work/real.pub" -file "$test_work/real.signed.json"
release_data package "$test_work/real.signed.json" documents "$version" "$REGISTRY/togavsu-documents" "$digest"
expect_refusal 'tag/version mismatch' release_data info "$test_work/real-package/togavsu-module.yaml" documents "v${version}0-rc.1"
echo "PASS real togavsu-module package/verify and deterministic bytes"
DOCKER=zz-alpha-dry-missing-docker bash "$root/scripts/release/local-dry-run.sh" > "$test_work/skip.log"
grep -q '^SKIP .*Docker is unavailable' "$test_work/skip.log" || fail 'Docker-free dry run did not skip clearly'
echo "PASS sign-release offline suite (Docker dry run skips cleanly without Docker)"
