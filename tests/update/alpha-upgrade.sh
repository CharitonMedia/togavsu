#!/bin/sh
# Rehearses the upgrade of a real v1.0.0-alpha.1 install, with published files and images
# only: the release's install zip and compose.yaml, its core, supervisor and Laya images,
# the newest release's signed core image, and the modules' signed packages.
#
#  1. installs v1.0.0-alpha.1 from its install zip, which runs Laya by default, completes
#     first-run setup, and installs the Quick Notes module from that release's package;
#  2. clicks Update now, so the supervisor swaps in the newest released core, the way the
#     nightly update does, and the serving core is no longer a Compose service. The
#     supervisor reads a release index this script serves, naming that release's core
#     image, so the run doesn't depend on what the public index offers that day
#     (TOGAVSU_UPG_TO picks another release than the newest);
#  3. copies the newest release's install files over the old ones and runs that release's
#     own deploy/upgrade/recompose-core.sh, which may stop partway (it did in v1.0.1);
#  4. runs this checkout's deploy/upgrade/recompose-core.sh, a rerun when step 3 failed;
#  5. checks one core is running and it is the Compose core, the matter, the session and
#     the module are intact, no volume or model file went away, no database still has
#     indexes built under the old image's sort order, and the module updates from the new
#     release's package.
#
# It uses the project name togavsu and ports 80 and 443, as a real install does, so it
# refuses to start on an engine that already has a togavsu project. Run it on a throwaway
# host. Not part of Product CI: it pulls several GB of release images. Synthetic data only.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
docker=${DOCKER:-docker}
old_tag=v1.0.0-alpha.1
releases=https://github.com/CharitonMedia/togavsu/releases/download
project=togavsu
base=https://localhost
module=quick-notes
fail() {
  echo "FAIL alpha upgrade: $*" >&2
  exit 1
}

for tool in "$docker" python3 curl unzip; do
  command -v "$tool" >/dev/null 2>&1 || fail "prerequisite missing: $tool"
done
"$docker" compose version >/dev/null 2>&1 || fail "prerequisite missing: docker compose"
[ -z "$("$docker" ps --all --quiet --filter "label=com.docker.compose.project=$project")" ] \
  || fail "this engine already has a $project project; run on a throwaway host"
[ -z "$("$docker" volume ls --quiet --filter "label=com.docker.compose.project=$project")" ] \
  || fail "this engine already has $project volumes; run on a throwaway host"

work=$(mktemp -d)
install=$work/togavsu
index=$project-upgrade-index
started=
compose() { (cd "$install" && "$docker" compose "$@"); }
cores() { "$docker" ps --quiet --no-trunc --filter "network=${project}_default" --filter label=togavsu.role=core; }
cleanup() {
  status=$?
  trap - EXIT INT TERM
  if [ -n "$started" ]; then
    if [ "$status" -ne 0 ]; then
      "$docker" ps --all --filter "label=com.docker.compose.project=$project" || true
      "$docker" network ls --filter "label=com.docker.compose.project=$project" || true
      compose logs --no-color --tail 80 supervisor core caddy || true
    fi
    # Cores and modules the supervisor started are not Compose services.
    for net in default modules; do
      for id in $("$docker" ps --all --quiet --filter "network=${project}_$net" 2>/dev/null); do
        "$docker" rm -f "$id" >/dev/null 2>&1 || true
      done
    done
    "$docker" rm -f "$index" >/dev/null 2>&1 || true
    compose --profile laya down -v --remove-orphans >/dev/null 2>&1 || true
    "$docker" network rm "${project}_category_model" >/dev/null 2>&1 || true
  fi
  rm -rf "$work" 2>/dev/null || true
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

fetch() { curl -fsSL --retry 3 -o "$2" "$1" || fail "download $1"; }
version() { curl -skf --max-time 10 "$base/api/v1/health" 2>/dev/null | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["version"])' 2>/dev/null || echo unreachable; }
api() { (cd "$root" && python3 - "$base" "$work/state.json" "$@" <<'EOF'
import json, sys, time
from tests.e2e.first_run import Client
from tests.e2e.module_stack import upload

base, state_file, action = sys.argv[1:4]
with open(state_file) as f:
    state = json.load(f)
c = Client(base, state["cookies"])
c.csrf = state["csrf"]

def module(mod):
    return c.must(200, "GET", "/api/v1/modules/" + mod)

if action in ("install", "update"):  # package, module id, version: from a file
    pkg, mod, want = sys.argv[4:7]
    status, doc = upload(c, "/api/v1/modules" if action == "install" else "/api/v1/modules/%s/update" % mod, pkg)
    if status not in (200, 201, 202):
        raise SystemExit("%s module %s %s from a file: %d %s" % (action, mod, want, status, doc))
    end = time.time() + 600
    while True:
        got = module(mod)
        pending = [p["scope"] for p in got.get("permissions", []) if not p.get("approved") and not p.get("declined")]
        if got.get("status") == "installed" and got.get("version") == want:
            break
        if pending:
            c.must(200, "POST", "/api/v1/modules/%s/permissions" % mod,
                   {"decisions": [{"scope": s, "decision": "approve"} for s in pending]})
        if time.time() > end:
            raise SystemExit("module %s did not reach %s installed: %s" % (mod, want, json.dumps(got)[:600]))
        time.sleep(3)
    print("module %s is installed at %s" % (mod, want))
elif action == "module":  # module id, version: still installed at that version
    mod, want = sys.argv[4:6]
    got = module(mod)
    if got.get("status") != "installed" or got.get("version") != want:
        raise SystemExit("module %s is not installed at %s: %s" % (mod, want, json.dumps(got)[:600]))
    print("module %s is still installed at %s" % (mod, want))
elif action == "update-now":
    end = time.time() + 300
    while True:
        status, doc, raw, _ = c.call("POST", "/api/v1/updates", {})
        if status in (200, 201, 202):
            break
        # The scheduler's first backup can hold the supervisor's gate for a moment.
        if status != 409 or time.time() > end:
            raise SystemExit("Update now: %d %s" % (status, raw[:400]))
        time.sleep(5)
    print("Update now: %d %s" % (status, raw[:300]))
elif action == "history":
    print(json.dumps(c.call("GET", "/api/v1/updates")[1])[:1500])
EOF
) }

# --- the release to update to, and an index that offers its core image.
new_tag=${TOGAVSU_UPG_TO:-$(curl -fsSL --retry 3 https://api.github.com/repos/CharitonMedia/togavsu/releases/latest \
  | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["tag_name"])')} || fail "cannot read the newest release"
case "$new_tag" in v[0-9]*) ;; *) fail "unexpected release tag '$new_tag'" ;; esac
fetch "$releases/$new_tag/togavsu-install-$new_tag.zip" "$work/new.zip"
fetch "$releases/$new_tag/$module.signed.json" "$work/new-$module.signed.json"
mkdir "$work/new" "$work/index"
(cd "$work/new" && unzip -q ../new.zip)
new_image=$(sed -n '/^  core:/,/^  [a-z-]*:$/s/^    image: \(.*togavsu-core[^ ]*@sha256:[0-9a-f]\{64\}\)$/\1/p' "$work/new/togavsu/compose.yaml")
[ -n "$new_image" ] || fail "the $new_tag compose.yaml names no pinned core image"
# The public index names the image by digest alone.
new_image=$(printf '%s\n' "$new_image" | sed 's|:[^:@/]*@sha256:|@sha256:|')
printf '{"image":"%s","version":"%s"}\n' "$new_image" "${new_tag#v}" > "$work/index/index.json"
chmod -R a+rX "$work/index"

# --- 1. the real v1.0.0-alpha.1 install.
fetch "$releases/$old_tag/togavsu-install-$old_tag.zip" "$work/old.zip"
fetch "$releases/$old_tag/$module.signed.json" "$work/old-$module.signed.json"
(cd "$work" && unzip -q old.zip)
[ -f "$install/compose.yaml" ] || fail "the $old_tag install zip has no togavsu/compose.yaml"
grep -q '^  laya:' "$install/compose.yaml" || fail "the $old_tag compose.yaml has no laya service"
if sed -n '/^  laya:/,/^  [a-z]/p' "$install/compose.yaml" | grep -q 'profiles:'; then
  fail "the $old_tag compose.yaml already puts laya behind a profile"
fi
cp "$install/compose.yaml" "$work/old-compose.yaml"
# A firm's model folder. It must still be here, unchanged, after the upgrade.
mkdir -p "$install/laya-models/firm-model"
echo "synthetic model marker" > "$install/laya-models/firm-model/marker"
chmod -R a+rX "$install/laya-models"
grep -q 'TOGAVSU_RELEASE_INDEX: \${TOGAVSU_RELEASE_INDEX:-' "$install/compose.yaml" || fail "the $old_tag compose.yaml does not take TOGAVSU_RELEASE_INDEX"
echo "TOGAVSU_RELEASE_INDEX=http://$index:8080/index.json" > "$install/.env"
started=1
echo "starting $old_tag from its install zip"
compose up -d --wait --wait-timeout 1200
"$docker" run -d --name "$index" --network "${project}_default" -v "$work/index:/srv:ro" caddy:2-alpine \
  caddy file-server --listen :8080 --root /srv >/dev/null
laya=$(compose ps --quiet laya)
[ -n "$laya" ] || fail "$old_tag did not start a laya container"
"$docker" inspect --format '{{range $name, $_ := .NetworkSettings.Networks}}{{println $name}}{{end}}' "$laya" | grep -qx "${project}_category_model" \
  || fail "the $old_tag laya container is not on ${project}_category_model"
[ "$("$docker" inspect --format '{{.State.Running}}' "$laya")" = "true" ] || fail "the $old_tag laya container is not running"
i=0
until curl -skf "$base/api/v1/health" >/dev/null; do
  i=$((i + 1))
  [ "$i" -le 120 ] || fail "core did not answer $base/api/v1/health"
  sleep 1
done
v_old=$(version)
echo "$old_tag serves version $v_old with laya running on ${project}_category_model"
compose exec -T core /usr/local/bin/core setup-code | (cd "$root" && python3 -m tests.e2e.first_run setup "$base" "$work/state.json")
old_module=$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$work/old-$module.signed.json")
api install "$work/old-$module.signed.json" "$module" "$old_module"

# --- 2. the nightly update: the supervisor swaps in the newest released core.
compose_core=$(compose ps --quiet core)
api update-now
i=0
until v_new=$(version) && [ "$v_new" != unreachable ] && [ "$v_new" != "$v_old" ]; do
  i=$((i + 1))
  if [ "$i" -gt 180 ]; then
    api history || true
    fail "the core still reports $v_new 15 minutes after Update now"
  fi
  sleep 5
done
i=0
until serving=$(cores) && [ "$(printf '%s\n' "$serving" | grep -c .)" = 1 ]; do
  i=$((i + 1))
  [ "$i" -le 60 ] || fail "after the update, running cores: $(cores | tr '\n' ' ')"
  sleep 2
done
[ "$serving" != "$compose_core" ] || fail "the update did not replace the Compose core"
echo "the update swapped $v_old for $v_new; the serving core $serving is not a Compose service"
[ "$v_new" = "${new_tag#v}" ] || fail "the update went to $v_new, want ${new_tag#v}"
# The index was only for the update. The firm's folder goes back to the release's files.
"$docker" rm -f "$index" >/dev/null
rm "$install/.env"
volumes_before=$("$docker" volume ls --quiet --filter "label=com.docker.compose.project=$project" | sort)

# --- 3. the new release's files, and that release's own maintenance script.
new_module=$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$work/new-$module.signed.json")
[ "$new_module" != "$old_module" ] || fail "$new_tag carries $module $new_module, the version already installed"
(cd "$work" && unzip -q -o new.zip)
sed -n '/^  laya:/,/^  [a-z]/p' "$install/compose.yaml" | grep -q 'profiles:' || fail "the $new_tag compose.yaml runs laya by default"
compose pull --quiet
released=0
echo "running the $new_tag release's own deploy/upgrade/recompose-core.sh"
(cd "$install" && DOCKER="$docker" sh deploy/upgrade/recompose-core.sh) > "$work/released.log" 2>&1 || released=$?
sed 's/^/  released script: /' "$work/released.log"
echo "the $new_tag release's script exited $released; running cores now: $(cores | grep -c . || true)"

# --- 4. this checkout's script, on the install as the release's script left it.
cp "$root/deploy/upgrade/recompose-core.sh" "$install/deploy/upgrade/recompose-core.sh"
(cd "$install" && DOCKER="$docker" sh deploy/upgrade/recompose-core.sh) || fail "this checkout's recompose-core.sh failed"
if [ "$released" -eq 0 ]; then
  # Nothing was left to fix, so stop it partway by hand and run it once more.
  compose stop supervisor caddy core
  (cd "$install" && DOCKER="$docker" sh deploy/upgrade/recompose-core.sh) || fail "recompose-core.sh failed on a rerun"
fi

# --- 5. one Compose core, intact data, and a module that updates.
now=$(cores)
[ "$(printf '%s\n' "$now" | grep -c .)" = 1 ] || fail "running cores after the upgrade: $(printf '%s' "$now" | tr '\n' ' ')"
[ "$now" = "$(compose ps --quiet core)" ] || fail "the running core is not the Compose core"
[ "$("$docker" inspect --format '{{.State.Running}}' "$serving")" = "false" ] || fail "the core the update started is still running"
i=0
until [ "$(version)" = "$v_new" ]; do
  i=$((i + 1))
  [ "$i" -le 60 ] || fail "Caddy serves $(version) after the upgrade, want $v_new"
  sleep 2
done
if "$docker" inspect "$laya" >/dev/null 2>&1; then fail "the old laya container is still there"; fi
[ "$(cat "$install/laya-models/firm-model/marker")" = "synthetic model marker" ] || fail "the model folder changed"
volumes_after=$("$docker" volume ls --quiet --filter "label=com.docker.compose.project=$project" | sort)
for volume in $volumes_before; do
  printf '%s\n' "$volumes_after" | grep -qx "$volume" || fail "volume $volume is gone"
done
[ "$(compose exec -T postgres psql -U togavsu -d togavsu -Atc 'SHOW max_prepared_transactions')" = 100 ] \
  || fail "Postgres does not run with the new compose.yaml's max_prepared_transactions"
# v1.0.0-alpha.1 ran PostgreSQL on Debian, so every database it made recorded the older
# sort order version. The maintenance script has to have rebuilt and refreshed each one.
mismatched=$(compose exec -T postgres psql -U togavsu -d togavsu --set ON_ERROR_STOP=1 -At -c \
  'SELECT datname FROM pg_database WHERE datallowconn AND datcollversion <> pg_database_collation_actual_version(oid) ORDER BY datname') \
  || fail "cannot compare the databases' sort order versions"
[ -z "$mismatched" ] || fail "databases with a collation version mismatch after the upgrade: $(printf '%s' "$mismatched" | tr '\n' ' ')"
(cd "$root" && python3 -m tests.e2e.first_run verify "$base" "$work/state.json")
api module "$module" "$old_module"
api update "$work/new-$module.signed.json" "$module" "$new_module"
echo "PASS alpha upgrade: $old_tag with laya running, updated to $v_new, upgraded to the $new_tag files"
echo "PASS alpha upgrade: one Compose core, matter and session intact, volumes and model folder kept, no collation version mismatch, $module $old_module -> $new_module"
