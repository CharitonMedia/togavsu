#!/bin/sh
# AC-016 (PRD 6 "Updates without restarts", PRD 12): an update swaps the core with no
# failed requests during a load test, and a bad image (failed signature or failed health
# check) is refused while the old version keeps serving.
#
# On this Docker host, with synthetic data only:
#  1. builds core 1.0.0 and 2.0.0 from deploy/core.Dockerfile, the supervisor image, and
#     three bad 3.0.x images (unsigned, signed with the wrong key, failing health check);
#  2. brings up the real compose.yaml stack (own project name, Caddy on 127.0.0.1 high
#     ports) plus a local registry:2 and a release-index file server that share the
#     supervisor's network namespace, and completes first-run setup over HTTPS;
#  3. pushes and signs the images with a throwaway cosign key pair (no transparency log,
#     as release signing is), mounted read-only in place of the release key the image
#     ships (COSIGN_KEY), and checks the image does ship deploy/release/cosign.pub;
#  4. runs tests/update/loadgen through Caddy while asking the supervisor API for an
#     update to 2.0.0, then to each bad image, and checks zero failed requests, the
#     served version, the refusals and the update history.
# Everything it creates is removed on exit. Exit 0 only when every check passed.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
docker=${DOCKER:-docker}
project=${TOGAVSU_UPD_PROJECT:-upd-load-$$}
core_repo=$project-core
supervisor_image=$project-supervisor:local
fail() {
  echo "FAIL AC-016: $*" >&2
  exit 1
}

for tool in "$docker" go python3 curl sha256sum; do
  command -v "$tool" >/dev/null 2>&1 || fail "prerequisite missing: $tool"
done
# Host ports are free 127.0.0.1 ports unless set; the engine is shared with other stacks.
free_port() { python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }
http_port=${TOGAVSU_UPD_HTTP_PORT:-$(free_port)}
https_port=${TOGAVSU_UPD_HTTPS_PORT:-$(free_port)}
export TOGAVSU_HTTPS_PORT=$https_port
sup_port=${TOGAVSU_UPD_SUPERVISOR_PORT:-$(free_port)}
reg_port=${TOGAVSU_UPD_REGISTRY_PORT:-$(free_port)}
idx_port=${TOGAVSU_UPD_INDEX_PORT:-15001}
base="https://localhost:$https_port"
sup="http://127.0.0.1:$sup_port"
reg="127.0.0.1:$reg_port"
registry_repo=$reg/$core_repo
cosign_version=v3.1.7
cosign_sha256_amd64=51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe
cosign_sha256_arm64=c84ae4e7cf6e53144927a255cc74f160d737d916332d2e78eec681ec33b90977
COMPOSE_PROJECT_NAME=$project
export COMPOSE_PROJECT_NAME

"$docker" info >/dev/null 2>&1 || fail "prerequisite missing: a reachable Docker engine"
"$docker" compose version >/dev/null 2>&1 || fail "prerequisite missing: docker compose"

work=$(mktemp -d)
mkdir -p "$work/bin" "$work/keys" "$work/index" "$work/dl"
chmod 755 "$work" "$work/index"
loadpid=
images=
legacy_category=
compose() { "$docker" compose -p "$project" -f "$root/compose.yaml" -f "$work/override.yaml" "$@"; }
cleanup() {
  status=$?
  trap - EXIT INT TERM
  if [ -n "$loadpid" ]; then
    kill -TERM "$loadpid" 2>/dev/null || true
    wait "$loadpid" 2>/dev/null || true
  fi
  if [ "$status" -ne 0 ] && [ -f "$work/override.yaml" ]; then
    compose ps -a || true
    compose logs --no-color --tail 60 supervisor core caddy || true
  fi
  # Cores the supervisor started are not Compose services; remove them by network.
  for id in $("$docker" ps -aq --filter "network=${project}_default" --filter label=togavsu.role=core 2>/dev/null); do
    "$docker" rm -f "$id" >/dev/null 2>&1 || true
  done
  if [ -f "$work/override.yaml" ]; then
    compose down -v --remove-orphans >/dev/null 2>&1 || true
  fi
  if [ -n "$legacy_category" ]; then
    "$docker" network rm "$legacy_category" >/dev/null 2>&1 || true
  fi
  if [ "${TOGAVSU_UPD_KEEP_IMAGES:-0}" != "1" ]; then
    for img in $images; do
      "$docker" image rm -f "$img" >/dev/null 2>&1 || true
    done
  fi
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

json() { python3 -I -c "import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1], {'d': d}))" "$1"; }

# --- cosign: the installed binary, or the pinned release checked against its SHA-256.
if command -v cosign >/dev/null 2>&1; then
  cosign=$(command -v cosign)
else
  case $(uname -m) in
    x86_64|amd64) arch=amd64 sum=$cosign_sha256_amd64 ;;
    aarch64|arm64) arch=arm64 sum=$cosign_sha256_arm64 ;;
    *) fail "prerequisite missing: no pinned cosign for $(uname -m)" ;;
  esac
  curl -fsSL -o "$work/dl/cosign" "https://github.com/sigstore/cosign/releases/download/$cosign_version/cosign-linux-$arch" \
    || fail "prerequisite missing: cosign $cosign_version download"
  echo "$sum  $work/dl/cosign" | sha256sum -c - >/dev/null || fail "cosign download failed its SHA-256 check"
  mv "$work/dl/cosign" "$work/bin/cosign"
  chmod 755 "$work/bin/cosign"
  cosign=$work/bin/cosign
fi
echo "cosign: $("$cosign" version 2>/dev/null | sed -n 's/^GitVersion:[[:space:]]*//p')"

# --- images. 1.0.0 and 2.0.0 are real builds of deploy/core.Dockerfile.
echo "building core 1.0.0, core 2.0.0 and the supervisor image"
# The stack starts with --no-build, so the edge proxy image compose.yaml names is built here.
"$docker" build -q -t togavsu-caddy:local "$root/deploy/caddy" >/dev/null
"$docker" build -q -f "$root/deploy/core.Dockerfile" --build-arg TOGAVSU_LOCAL_TEST_VERSION=1.0.0 -t "$core_repo:1.0.0" "$root" >/dev/null
images="$images $core_repo:1.0.0"
"$docker" build -q -f "$root/deploy/core.Dockerfile" --build-arg TOGAVSU_LOCAL_TEST_VERSION=2.0.0 -t "$core_repo:2.0.0" "$root" >/dev/null
images="$images $core_repo:2.0.0"
"$docker" build -q -f "$root/Dockerfile" -t "$supervisor_image" "$root" >/dev/null
images="$images $supervisor_image"
# compose.yaml runs this image for bootstrap, postgres and dbinit; the stack starts with --no-build.
"$docker" build -q -f "$root/deploy/postgres/Dockerfile" -t togavsu-postgres:local "$root" >/dev/null
# The image carries the release public key at compose.yaml's default COSIGN_KEY.
"$docker" run --rm --entrypoint cat "$supervisor_image" /usr/share/togavsu/cosign.pub > "$work/image-cosign.pub" \
  || fail "the supervisor image has no /usr/share/togavsu/cosign.pub"
cmp -s "$work/image-cosign.pub" "$root/deploy/release/cosign.pub" \
  || fail "the supervisor image's cosign.pub is not deploy/release/cosign.pub"
# CORE-05: image pre-creates /var/lib/togavsu-mail as CoreUID so a fresh named volume is drainable.
mail_stat=$("$docker" run --rm --entrypoint /bin/sh "$supervisor_image" -c "stat -c '%u:%g %a' /var/lib/togavsu-mail") \
  || fail "supervisor image missing /var/lib/togavsu-mail"
[ "$mail_stat" = "65532:65532 770" ] || fail "supervisor mail dir in image is '$mail_stat', want 65532:65532 770"
echo "CORE-05 supervisor image mail dir: $mail_stat"
thin() { # tag, then Dockerfile lines after FROM the test's core image
  tag=$1
  shift
  printf 'FROM %s\n%s\n' "$core_repo:2.0.0" "$*" | "$docker" build -q -t "$tag" - >/dev/null
  images="$images $tag"
}
thin "$core_repo:3.0.0-unsigned" 'LABEL togavsu.version=3.0.0'
thin "$core_repo:3.0.1-wrongkey" 'LABEL togavsu.version=3.0.1'
thin "$core_repo:3.0.2-badhealth" 'LABEL togavsu.version=3.0.2
HEALTHCHECK --interval=1s --timeout=2s --start-period=0s --retries=2 CMD ["/bin/sh", "-c", "exit 1"]'

# --- throwaway keys. They live only in $work; the supervisor mounts the public half in
# place of the release key for this test.
pass=$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')
(cd "$work/keys" && COSIGN_PASSWORD=$pass "$cosign" generate-key-pair >/dev/null 2>&1) || fail "cosign generate-key-pair"
(cd "$work/keys" && COSIGN_PASSWORD=$pass "$cosign" generate-key-pair --output-key-prefix wrong >/dev/null 2>&1) || fail "cosign generate-key-pair (wrong key)"
chmod 644 "$work/keys/cosign.pub"

# --- stack. The registry and the release index join the supervisor's network namespace,
# so the supervisor (cosign) and the host engine (docker pull) both reach 127.0.0.1:$reg_port.
printf '{"image":"","version":""}\n' > "$work/index/index.json"
cat > "$work/override.yaml" <<EOF
services:
  caddy:
    ports: !override
      - "127.0.0.1:$http_port:80"
      - "127.0.0.1:$https_port:443"
  core:
    image: $core_repo:1.0.0
  migrate:
    image: $core_repo:1.0.0
  supervisor:
    image: $supervisor_image
    ports:
      - "127.0.0.1:$sup_port:8081"
      - "127.0.0.1:$reg_port:$reg_port"
    environment:
      TOGAVSU_RELEASE_INDEX: http://127.0.0.1:$idx_port/index.json
      COSIGN_KEY: /run/test-release/cosign.pub
      COSIGN_VERIFY_FLAGS: "--insecure-ignore-tlog=true --allow-http-registry=true"
    volumes:
      - $work/keys/cosign.pub:/run/test-release/cosign.pub:ro
  registry:
    image: registry:2
    network_mode: "service:supervisor"
    environment:
      REGISTRY_HTTP_ADDR: ":$reg_port"
    depends_on:
      supervisor:
        condition: service_healthy
  # A lightweight synthetic endpoint on the same private network as optional Laya.
  # No model image or files are needed to test connectivity during a core swap.
  category-probe:
    image: caddy:2-alpine
    command: ["caddy", "file-server", "--listen", ":8000", "--root", "/srv"]
    networks:
      category_model:
        aliases: [laya]
  releaseindex:
    image: caddy:2-alpine
    network_mode: "service:supervisor"
    command: ["caddy", "file-server", "--listen", ":$idx_port", "--root", "/srv"]
    volumes:
      - $work/index:/srv:ro
    depends_on:
      supervisor:
        condition: service_healthy
EOF
compose down -v --remove-orphans >/dev/null 2>&1 || true
# The new Compose network must not reuse an existing bridge from a prior install.
legacy_category=$("$docker" network create --internal "${project}_category_model")
echo "starting compose project $project"
compose up -d --no-build --wait --wait-timeout 300
[ "$("$docker" network inspect --format '{{index .Options "com.docker.network.bridge.inhibit_ipv4"}}/{{.EnableIPv6}}' "${project}_decision_private")" = "true/false" ] \
  || fail "the marked decision bridge can assign an address to the host"

i=0
until curl -skf "$base/api/v1/health" >/dev/null; do
  i=$((i + 1))
  [ "$i" -le 90 ] || fail "core did not answer $base/api/v1/health"
  sleep 1
done
# CORE-05: with both containers up, CoreUID can rename on the shared mail outbox
# (supervisor writes as root; Take uses rename). Proves the volume is not root:root 0755.
compose exec -T -u 65532 core sh -c \
  'touch /var/lib/togavsu-mail/zz && mv /var/lib/togavsu-mail/zz /var/lib/togavsu-mail/zz2 && rm /var/lib/togavsu-mail/zz2' \
  || fail "core user cannot rename on mail outbox volume (CORE-05)"
echo "CORE-05 core uid 65532 can rename on mail outbox volume"
compose exec -T core /usr/local/bin/core setup-code | (cd "$root" && python3 -m tests.e2e.first_run setup "$base" "$work/state.json")

version() { curl -skf --max-time 10 "$base/api/v1/health" 2>/dev/null | json 'd["version"]' 2>/dev/null || echo unreachable; }
v_before=$(version)
[ "$v_before" = "1.0.0" ] || fail "compose core reports version '$v_before', want 1.0.0"
probe_category_network() {
  core_id=$1
  [ -n "$core_id" ] || fail "category network probe could not find the core"
  "$docker" exec "$core_id" sh -c 'set -- /sys/class/net/tgvdec*; [ "$#" -eq 1 ] && [ -d "$1" ]' \
    || fail "core $core_id does not have exactly one marked decision-network link"
  "$docker" exec "$core_id" getent hosts laya >/dev/null \
    || fail "core $core_id cannot resolve the decision service on the private network"
  echo "core $core_id has the marked decision-network link and resolves the synthetic service"
}
core_before=$(compose ps -q core)
probe_category_network "$core_before"

# --- push, sign.

push() { # local tag, repository tag -> prints name@digest
  "$docker" tag "$1" "$registry_repo:$2"
  digest=$("$docker" push "$registry_repo:$2" | sed -n 's/.*digest: \(sha256:[0-9a-f]\{64\}\).*/\1/p' | tail -n 1)
  [ -n "$digest" ] || fail "push of $2 printed no digest"
  echo "$registry_repo@$digest"
}
sign() { # key file, image
  # cosign 3 signs with a signing config and the new bundle format unless told not to. The
  # release key signs the way it always has: a key file, no transparency log, and the
  # signature stored next to the image, where the supervisor's cosign verify --key finds it.
  COSIGN_PASSWORD=$pass "$cosign" sign --yes --key "$1" --use-signing-config=false --new-bundle-format=false \
    --tlog-upload=false --allow-http-registry=true "$2" >/dev/null 2>&1 \
    || fail "cosign sign $2"
}
images="$images $registry_repo:2.0.0 $registry_repo:3.0.0 $registry_repo:3.0.1 $registry_repo:3.0.2"
img_v2=$(push "$core_repo:2.0.0" 2.0.0)
img_unsigned=$(push "$core_repo:3.0.0-unsigned" 3.0.0)
img_wrongkey=$(push "$core_repo:3.0.1-wrongkey" 3.0.1)
img_badhealth=$(push "$core_repo:3.0.2-badhealth" 3.0.2)
sign "$work/keys/cosign.key" "$img_v2"
sign "$work/keys/wrong.key" "$img_wrongkey"
sign "$work/keys/cosign.key" "$img_badhealth"
"$cosign" verify --key "$work/keys/cosign.pub" --insecure-ignore-tlog=true --allow-http-registry=true "$img_v2" >/dev/null 2>&1 \
  || fail "the signed 2.0.0 image does not verify on the host"
images="$images $img_v2 $img_unsigned $img_wrongkey $img_badhealth"
echo "pushed and signed: $img_v2"

token=$(compose exec -T supervisor cat /appsecrets/supervisor_token)
[ -n "$token" ] || fail "supervisor token is empty"

release() { # image version
  printf '{"image":"%s","version":"%s"}\n' "$1" "$2" > "$work/index/index.json.tmp"
  mv "$work/index/index.json.tmp" "$work/index/index.json"
}
update_now() { # -> writes $work/update.json, prints the HTTP status
  # 409 operation_in_progress is the supervisor's gate held by another job (the
  # scheduler's catch-up backup after first-run); the attempt is retried, not counted.
  tries=0
  while :; do
    code=$(curl -s -o "$work/update.json" -w '%{http_code}' --max-time 600 -X POST \
      -H "Authorization: Bearer $token" -H 'Content-Type: application/json' -d '{"force":true}' "$sup/v1/updates" || true)
    tries=$((tries + 1))
    if [ "$code" = "409" ] && grep -q '"operation_in_progress"' "$work/update.json" && [ "$tries" -lt 60 ]; then
      sleep 2
      continue
    fi
    echo "$code"
    return 0
  done
}
start_load() { # summary file
  "$work/bin/loadgen" -base "$base" -state "$work/state.json" -workers 8 > "$1" 2> "$1.err" &
  loadpid=$!
  sleep 5
  kill -0 "$loadpid" 2>/dev/null || fail "load generator exited early: $(cat "$1" "$1.err")"
}
stop_load() { # summary file -> checks zero failures
  kill -TERM "$loadpid"
  rc=0
  wait "$loadpid" || rc=$?
  loadpid=
  echo "load: $(cat "$1")"
  [ "$rc" -eq 0 ] || fail "load generator saw failures (exit $rc): $(cat "$1" "$1.err")"
  [ "$(json 'd["failed"]' < "$1")" = "0" ] || fail "failed requests: $(cat "$1")"
}
(cd "$root" && go build -o "$work/bin/loadgen" ./tests/update/loadgen)

# --- 1.0.0 -> 2.0.0 under load.
release "$img_v2" 2.0.0
start_load "$work/load-swap.json"
code=$(update_now)
echo "update to 2.0.0: HTTP $code $(cat "$work/update.json")"
sleep 5
stop_load "$work/load-swap.json"
[ "$code" = "200" ] || fail "update to 2.0.0 answered $code"
[ "$(json 'd["status"]' < "$work/update.json")" = "applied" ] || fail "update to 2.0.0 was not applied"
v_after=$(version)
[ "$v_after" = "2.0.0" ] || fail "after the update the core reports '$v_after', want 2.0.0"
core_after=$("$docker" ps -q --no-trunc --filter "network=${project}_default" --filter label=togavsu.role=core)
[ "$core_before" != "$core_after" ] || fail "expected a replacement core"
probe_category_network "$core_after"
echo "private category service resolves from the replacement core"
seen=$(json '",".join(sorted(d["versions"]))' < "$work/load-swap.json")
[ "$seen" = "1.0.0,2.0.0" ] || fail "load saw versions '$seen', want 1.0.0 and 2.0.0"
echo "swap passed: $v_before -> $v_after with zero failed requests (versions seen under load: $seen)"

# --- bad images under load: each is refused and 2.0.0 keeps serving.
start_load "$work/load-bad.json"
refuse() { # image version reason label
  release "$1" "$2"
  code=$(update_now)
  echo "update to $2 ($4): HTTP $code $(cat "$work/update.json")"
  [ "$code" != "200" ] || fail "update to $4 image answered 200"
  got=$(json 'd.get("result", {}).get("reason", "")' < "$work/update.json")
  [ "$got" = "$3" ] || fail "update to $4 image refused with reason '$got', want $3"
  now=$(version)
  [ "$now" = "2.0.0" ] || fail "after the $4 image the core reports '$now', want 2.0.0"
}
refuse "$img_unsigned" 3.0.0 signature unsigned
refuse "$img_wrongkey" 3.0.1 signature wrong-key
refuse "$img_badhealth" 3.0.2 health failing-health-check
sleep 3
stop_load "$work/load-bad.json"
seen=$(json '",".join(sorted(d["versions"]))' < "$work/load-bad.json")
[ "$seen" = "2.0.0" ] || fail "during refusals the load saw versions '$seen', want only 2.0.0"
cores=$("$docker" ps -aq --filter "network=${project}_default" --filter label=togavsu.role=core | wc -l | tr -d ' ')
[ "$cores" = "1" ] || fail "$cores core containers on the network after the refusals, want 1"

# --- update history (GET /v1/updates).
curl -sf -H "Authorization: Bearer $token" "$sup/v1/updates" > "$work/history.json" || fail "GET /v1/updates"
python3 -I - "$work/history.json" "$img_v2" "$img_unsigned" "$img_wrongkey" "$img_badhealth" <<'EOF' || fail "update history is missing an entry"
import json, sys
events = json.load(open(sys.argv[1]))["updates"]
fields = [e.get("fields", e.get("Fields", {})) for e in events]
v2, unsigned, wrong, bad = sys.argv[2:]
want = [("applied", None, v2, "to"), ("refused", "signature", unsigned, "image"),
        ("refused", "signature", wrong, "image"), ("refused", "health", bad, "image")]
for status, reason, image, key in want:
    hit = [f for f in fields if f.get("status") == status and f.get(key) == image and (reason is None or f.get("reason") == reason)]
    if not hit:
        sys.exit("no %s %s entry for %s in %s" % (status, reason or "", image, fields))
print("update history: %d entries; applied 2.0.0, refused unsigned, wrong-key (signature) and failing health check" % len(fields))
EOF
# Rehearse the documented full-Compose maintenance handoff after the live
# core has become a supervisor-owned container rather than a Compose service.
# Use 2.0.0 for the Compose replacement too, never roll the running firm back.
sed "s|image: $core_repo:1.0.0|image: $core_repo:2.0.0|" "$work/override.yaml" > "$work/recompose.yaml"
DOCKER="$docker" sh "$root/deploy/upgrade/recompose-core.sh" -p "$project" \
  -f "$root/compose.yaml" -f "$work/recompose.yaml" || fail "full-Compose upgrade after automatic update"
maintenance_core=$(compose ps -q core)
[ -n "$maintenance_core" ] && [ "$maintenance_core" != "$core_after" ] || fail "maintenance did not adopt a Compose core"
[ "$("$docker" inspect --format '{{.State.Running}}' "$core_after")" = "false" ] || fail "previous serving core was not retained and stopped"
for i in $(seq 1 30); do
  [ "$(version)" = "2.0.0" ] && break
  [ "$i" -lt 30 ] || fail "Caddy is not serving the recomposed 2.0.0 core"
  sleep 1
done
probe_category_network "$maintenance_core"
echo "PASS AC-016: zero failed requests across the 1.0.0 -> 2.0.0 swap and three refused bad images; 2.0.0 kept serving"
echo "PASS planned Compose maintenance: Caddy serves one Compose core on the marked decision network after an automatic swap"
