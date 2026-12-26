#!/bin/sh
# Run the core image entrypoint against synthetic secrets. "core check" accepts the
# bootstrap configuration without touching the database; plain "core" must fail fast,
# not hang, when the database is unreachable. scripts/ci/test-compose-first-run.sh
# covers the served first-run on a real stack.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
docker=${DOCKER:-docker}
if ! "$docker" image inspect togavsu-core:local >/dev/null 2>&1; then
  echo "core image is not built" >&2
  exit 1
fi
# The image ships LawCraft (core.WordcraftCLI, core.EditorDist), pinned Tesseract,
# and exact-image SBOM, notices, and corresponding-source provenance.
"$docker" run --rm --user 65532:65532 --entrypoint /bin/sh togavsu-core:local -c '
  set -eu
  /usr/local/bin/wordcraft-cli --help >/dev/null
  test -f /usr/share/togavsu/editor/index.html
  ls /usr/share/togavsu/editor/*.wasm >/dev/null
  tesseract --version 2>&1 | head -1 | grep -qx "tesseract 5.3.0"
  echo "7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2  /usr/share/tesseract-ocr/5/tessdata/eng.traineddata" | sha256sum -c - >/dev/null
  for f in \
    /usr/share/licenses/togavsu/LICENSE \
    /usr/share/licenses/togavsu/NOTICE \
    /usr/share/licenses/togavsu/LICENSE-SUMMARY.md \
    /usr/share/licenses/togavsu/sbom-go.txt \
    /usr/share/licenses/togavsu/sbom-debian.txt \
    /usr/share/licenses/togavsu/go/LICENSE \
    /usr/share/licenses/togavsu/go/PATENTS \
    /usr/share/licenses/togavsu/noto-fonts/OFL.txt \
    /usr/share/licenses/togavsu/third-party/SOURCE-OFFER.md \
    /usr/share/licenses/togavsu/third-party/lawcraft/Cargo.lock \
    /usr/share/licenses/togavsu/third-party/lawcraft/sbom-wordcraft-cli.txt \
    /usr/share/licenses/togavsu/third-party/lawcraft/sbom-togavsu-editor.txt \
    /usr/share/licenses/togavsu/third-party/lawcraft/LICENSE-MIT \
    /usr/share/licenses/togavsu/third-party/lawcraft/LICENSE-APACHE \
    /usr/share/licenses/togavsu/third-party/lawcraft/NOTICE \
    /usr/share/licenses/togavsu/third-party/lawcraft/ATTRIBUTION.md \
    /usr/share/licenses/togavsu/third-party/lawcraft/assets/fonts/OFL-SourceSans3.txt \
    /usr/share/licenses/togavsu/third-party/lawcraft/assets/fonts/OFL-SourceSerif4.txt \
    /usr/share/licenses/togavsu/third-party/lawcraft/assets/fonts/OFL-Inter.txt \
    /usr/share/licenses/togavsu/third-party/lawcraft/assets/fonts/OFL-JetBrainsMono.txt
  do
    test -s "$f" || { echo "missing core license/SBOM file: $f" >&2; exit 1; }
  done
  ls /usr/share/licenses/togavsu/web/*-LICENSE.txt >/dev/null
  grep -Fq "github.com/CharitonMedia/togavsu" /usr/share/licenses/togavsu/sbom-go.txt
  grep -Fq "ffmpeg" /usr/share/licenses/togavsu/sbom-debian.txt
  grep -Fq "tesseract-ocr" /usr/share/licenses/togavsu/sbom-debian.txt
  grep -Fq "wordcraft-cli" /usr/share/licenses/togavsu/third-party/lawcraft/sbom-wordcraft-cli.txt
  grep -Fq "togavsu-editor" /usr/share/licenses/togavsu/third-party/lawcraft/sbom-togavsu-editor.txt
  grep -Fq "name = \"togavsu-editor\"" /usr/share/licenses/togavsu/third-party/lawcraft/Cargo.lock
  grep -Fq "three (3) years" /usr/share/licenses/togavsu/third-party/SOURCE-OFFER.md
  grep -Fq "GPL" /usr/share/licenses/togavsu/third-party/SOURCE-OFFER.md
'
if "$docker" image inspect togavsu-supervisor:local >/dev/null 2>&1; then
  "$docker" run --rm --entrypoint /bin/sh togavsu-supervisor:local -c '
    set -eu
    for f in \
      /usr/share/licenses/togavsu/LICENSE \
      /usr/share/licenses/togavsu/NOTICE \
      /usr/share/licenses/togavsu/LICENSE-SUMMARY.md \
      /usr/share/licenses/togavsu/sbom-go.txt \
      /usr/share/licenses/togavsu/sbom-packages.txt \
      /usr/share/licenses/togavsu/go/LICENSE \
      /usr/share/licenses/togavsu/go/PATENTS \
      /usr/share/licenses/togavsu/third-party/cosign/LICENSE \
      /usr/share/licenses/togavsu/third-party/cosign/README.md \
      /usr/share/licenses/togavsu/third-party/cosign/sbom-go.txt \
      /usr/share/licenses/togavsu/source-built.txt \
      /usr/share/licenses/togavsu/third-party/SOURCE-OFFER.md
    do
      test -s "$f" || { echo "missing supervisor license/SBOM file: $f" >&2; exit 1; }
    done
    grep -Fq "github.com/CharitonMedia/togavsu" /usr/share/licenses/togavsu/sbom-go.txt
    grep -Eq "^postgresql-client-17[[:space:]]+17\." /usr/share/licenses/togavsu/sbom-packages.txt
    if grep -Eq "^(postgresql-17|gosu|gnupg|gpg|curl)[[:space:]:]" /usr/share/licenses/togavsu/sbom-packages.txt; then
      echo "supervisor image still installs a package from the old base" >&2; exit 1
    fi
    grep -Fq "openssh-client" /usr/share/licenses/togavsu/sbom-packages.txt
    grep -Fq "three (3) years" /usr/share/licenses/togavsu/third-party/SOURCE-OFFER.md
    grep -Fq "GPL" /usr/share/licenses/togavsu/third-party/SOURCE-OFFER.md
    # Ubuntu 26.04, with the programs the supervisor runs and nothing from the old base.
    . /etc/os-release
    test "$ID" = ubuntu && test "$VERSION_ID" = 26.04
    psql --version | grep -q "^psql (PostgreSQL) 17\."
    pg_dump --version | grep -q "^pg_dump (PostgreSQL) 17\."
    command -v sftp ssh >/dev/null
    test -s /etc/ssl/certs/ca-certificates.crt
    test -s /usr/share/zoneinfo/America/Chicago
    # cosign v3.1.7, compiled with the same Go release as the supervisor and recorded.
    cosign version 2>&1 | grep -Eq "^GitVersion:[[:space:]]+v3\.1\.7$"
    cosign version 2>&1 | grep -Eq "^GoVersion:[[:space:]]+go1\.27\.5$"
    grep -Fq "v3.1.7" /usr/share/licenses/togavsu/third-party/cosign/README.md
    grep -Eq "^cosign, v3\.1\.7, https://github\.com/sigstore/cosign/archive/refs/tags/v3\.1\.7\.tar\.gz, [0-9a-f]{64}, 20[0-9]{2}-[0-9]{2}-[0-9]{2}$" /usr/share/licenses/togavsu/source-built.txt
    grep -Fq "github.com/sigstore/cosign/v3" /usr/share/licenses/togavsu/third-party/cosign/sbom-go.txt
    head -1 /usr/share/licenses/togavsu/sbom-go.txt | grep -Eq ": go1\.27\.5$"
    test ! -e /usr/bin/pebble
    for gone in gosu gpg postgres initdb pg_ctl curl; do
      if command -v "$gone" >/dev/null 2>&1; then echo "supervisor image still ships $gone" >&2; exit 1; fi
    done
  '
  # A wrong key, a changed image and a missing signature are each refused, offline.
  DOCKER="$docker" sh "$root/scripts/ci/test-supervisor-signatures.sh"
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/appsecrets"
head -c 32 /dev/urandom | base64 -w 0 > "$work/appsecrets/field_key"
printf '\n' >> "$work/appsecrets/field_key"
printf 'postgres://togavsu:synthetic@postgres:5432/togavsu?sslmode=disable\n' > "$work/appsecrets/database_url"
printf 'synthetic-supervisor-secret\n' > "$work/appsecrets/supervisor_token"
printf 'firm.example\n' > "$work/appsecrets/domain"
chmod 755 "$work" "$work/appsecrets"
chmod 644 "$work/appsecrets/"*
out=$("$docker" run --rm --user 65532:65532 \
  -e TOGAVSU_DOMAIN=firm.example \
  -v "$work/appsecrets:/appsecrets:ro" \
  togavsu-core:local check)
printf '%s\n' "$out"
printf '%s\n' "$out" | grep -q "bootstrap configuration accepted"
printf '%s\n' "$out" | grep -q "HTTP service and migrations are not started"

# An existing hex key must export the same 32 bytes and must not be rewritten.
python3 -c 'import sys; open(sys.argv[1], "w").write(("abcdef"*10 + "abcd") + "\n")' "$work/appsecrets/field_key"
before=$(python3 -c 'import sys; print(open(sys.argv[1],"rb").read().hex())' "$work/appsecrets/field_key")
out=$("$docker" run --rm --user 65532:65532 \
  -e TOGAVSU_DOMAIN=firm.example \
  -v "$work/appsecrets:/appsecrets:ro" \
  togavsu-core:local check)
printf '%s\n' "$out" | grep -q "bootstrap configuration accepted"
after=$(python3 -c 'import sys; print(open(sys.argv[1],"rb").read().hex())' "$work/appsecrets/field_key")
test "$before" = "$after"
# Serving without a reachable database exits non-zero instead of serving or hanging: the
# seal check (core.Config.RequireSealed) is the first thing that needs the database.
if timeout 60 "$docker" run --rm --user 65532:65532 --network none \
  -e TOGAVSU_DOMAIN=firm.example \
  -v "$work/appsecrets:/appsecrets:ro" \
  togavsu-core:local >"$work/serve.log" 2>&1; then
  echo "core served without a database" >&2
  exit 1
fi
grep -q "core: refusing to serve" "$work/serve.log"
echo "core image smoke passed"
