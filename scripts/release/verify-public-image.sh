#!/bin/sh
# Verify that an immutable release manifest is available with an anonymous pull token.
set -eu
ref=${1:?immutable GHCR image reference required}
case "$ref" in
  ghcr.io/charitonmedia/*@sha256:*) ;;
  *) echo "Expected an immutable Togavsu GHCR image reference" >&2; exit 1;;
esac
image=${ref#ghcr.io/}
image=${image%@*}
digest=${ref##*@}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
token_json=$(curl --disable --fail --silent --show-error --proto '=https' --max-time 30 \
  --get --data-urlencode service=ghcr.io --data-urlencode "scope=repository:$image:pull" https://ghcr.io/token)
token=$(printf '%s\n' "$token_json" | python3 -c '
import json, sys
token = json.load(sys.stdin).get("token")
if not isinstance(token, str) or not token.strip() or "\n" in token or "\r" in token:
    sys.exit("GHCR returned no anonymous pull token")
print(token)
')
curl --disable --fail --silent --show-error --proto '=https' --max-time 60 \
  --header "Authorization: Bearer $token" \
  --header 'Accept: application/vnd.oci.image.manifest.v1+json, application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json' \
  --output "$work/manifest" "https://ghcr.io/v2/$image/manifests/$digest"
python3 - "$work/manifest" "$digest" <<'PY'
import hashlib
import sys

with open(sys.argv[1], "rb") as manifest:
    actual = "sha256:" + hashlib.file_digest(manifest, "sha256").hexdigest()
if actual != sys.argv[2]:
    sys.exit("public image manifest digest mismatch")
PY
