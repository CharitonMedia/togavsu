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
# The image is Ubuntu 26.04 and ships LawCraft (core.WordcraftCLI, core.EditorDist),
# its own builds of Tesseract and of LGPL ffmpeg and ffprobe, and exact-image SBOM,
# notices, and corresponding-source provenance.
"$docker" run --rm --user 65532:65532 --entrypoint /bin/sh togavsu-core:local -c '
  set -eu
  /usr/local/bin/wordcraft-cli --help >/dev/null
  test -f /usr/share/togavsu/editor/index.html
  ls /usr/share/togavsu/editor/*.wasm >/dev/null
  . /etc/os-release
  test "$ID" = ubuntu && test "$VERSION_ID" = 26.04
  test ! -e /usr/bin/pebble
  # Time zone data, which core reads to check the time zone given at setup.
  test -s /usr/share/zoneinfo/America/Chicago || { echo "core image has no time zone data" >&2; exit 1; }
  tesseract --version 2>&1 | head -1 | grep -qx "tesseract 5.5.6" || { echo "tesseract is not 5.5.6" >&2; tesseract --version >&2; exit 1; }
  tesseract --version 2>&1 | grep -q "leptonica-1.87.0" || { echo "tesseract was not built with Leptonica 1.87.0" >&2; exit 1; }
  for lib in "libpng 1.6.59" "libtiff 4.7.2" "libjpeg-turbo 3.2.2" "zlib 1.4"; do
    tesseract --version 2>&1 | grep -Fq "$lib" || { echo "tesseract was not built with $lib" >&2; tesseract --version >&2; exit 1; }
  done
  tesseract --list-langs | grep -qx eng || { echo "tesseract has no English data" >&2; exit 1; }
  # Tesseract and its image libraries are built by the image: none is an Ubuntu package,
  # and the program loads only the C and C++ runtimes.
  if dpkg-query -W -f "\${binary:Package}\n" | grep -E "^(tesseract|libtesseract|libleptonica|libpng|libtiff|libjpeg)"; then
    echo "an Ubuntu OCR package is installed" >&2; exit 1
  fi
  if ldd /usr/local/bin/tesseract | grep -Ev "linux-vdso|libstdc\+\+\.so\.6|libm\.so\.6|libgcc_s\.so\.1|libc\.so\.6|ld-linux"; then
    echo "tesseract loads a library other than the C and C++ runtimes" >&2; exit 1
  fi
  echo "7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2  /usr/local/share/tessdata/eng.traineddata" | sha256sum -c - >/dev/null
  for f in \
    /usr/share/licenses/togavsu/LICENSE \
    /usr/share/licenses/togavsu/NOTICE \
    /usr/share/licenses/togavsu/LICENSE-SUMMARY.md \
    /usr/share/licenses/togavsu/sbom-go.txt \
    /usr/share/licenses/togavsu/sbom-packages.txt \
    /usr/share/licenses/togavsu/source-built.txt \
    /usr/share/licenses/togavsu/go/LICENSE \
    /usr/share/licenses/togavsu/go/PATENTS \
    /usr/share/licenses/togavsu/noto-fonts/OFL.txt \
    /usr/share/licenses/togavsu/third-party/SOURCE-OFFER.md \
    /usr/share/licenses/togavsu/third-party/ffmpeg/README.md \
    /usr/share/licenses/togavsu/third-party/ffmpeg/BUILD.txt \
    /usr/share/licenses/togavsu/third-party/ffmpeg/COPYING.LGPLv2.1 \
    /usr/share/licenses/togavsu/third-party/ffmpeg/LICENSE.md \
    /usr/share/licenses/togavsu/third-party/ocr/README.md \
    /usr/share/licenses/togavsu/third-party/ocr/tesseract/LICENSE \
    /usr/share/licenses/togavsu/third-party/ocr/leptonica/leptonica-license.txt \
    /usr/share/licenses/togavsu/third-party/ocr/libpng/LICENSE \
    /usr/share/licenses/togavsu/third-party/ocr/libtiff/LICENSE.md \
    /usr/share/licenses/togavsu/third-party/ocr/libjpeg-turbo/LICENSE.md \
    /usr/share/licenses/togavsu/third-party/ocr/libjpeg-turbo/README.ijg \
    /usr/share/licenses/togavsu/third-party/ocr/zlib/LICENSE \
    /usr/share/licenses/togavsu/third-party/ocr/tessdata/LICENSE \
    /usr/share/licenses/togavsu/third-party/lawcraft/Cargo.lock \
    /usr/share/licenses/togavsu/third-party/lawcraft/sbom-wordcraft-cli.txt \
    /usr/share/licenses/togavsu/third-party/lawcraft/sbom-togavsu-editor.txt \
    /usr/share/licenses/togavsu/third-party/lawcraft/wordcraft-cli-static-libs.txt \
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
  grep -Fq "libstdc++6" /usr/share/licenses/togavsu/sbom-packages.txt
  grep -Fq "libdav1d" /usr/share/licenses/togavsu/sbom-packages.txt
  # ffmpeg is built by the image, not installed as a package: LGPL, with the decoders and
  # demuxers the media reader in Doc Tender needs, and five fields a line in source-built.txt.
  if dpkg-query -W ffmpeg >/dev/null 2>&1; then echo "ffmpeg is installed as a package" >&2; exit 1; fi
  ffmpeg -hide_banner -version | head -1 | grep -q "^ffmpeg version 9\." || { echo "ffmpeg is not version 9" >&2; exit 1; }
  ffprobe -hide_banner -version | head -1 | grep -q "^ffprobe version 9\." || { echo "ffprobe is not version 9" >&2; exit 1; }
  ffmpeg -hide_banner -L >/tmp/license 2>&1
  grep -Fq "GNU Lesser General Public" /tmp/license && grep -Fq "version 2.1 of the License" /tmp/license \
    || { echo "ffmpeg does not report the LGPL, version 2.1 or later" >&2; cat /tmp/license >&2; exit 1; }
  ffmpeg -hide_banner -buildconf >/tmp/buildconf
  if grep -E -- "--enable-(gpl|nonfree|version3)|--disable-everything" /tmp/buildconf; then exit 1; fi
  for flag in --disable-network --disable-autodetect --enable-zlib --enable-libdav1d; do
    grep -Fq -- "$flag" /tmp/buildconf || { echo "ffmpeg was not configured with $flag" >&2; exit 1; }
  done
  ffmpeg -hide_banner -decoders >/tmp/decoders
  for d in h264 hevc vp8 vp9 libdav1d mp3 aac vorbis opus pcm_s16le; do
    grep -Eq "^ [A-Z.]{6} $d " /tmp/decoders || { echo "ffmpeg has no $d decoder" >&2; exit 1; }
  done
  ffmpeg -hide_banner -demuxers >/tmp/demuxers
  for d in mov matroska mp3 wav ogg; do
    grep -Eq "^ *D[^ ]* +([a-z0-9_,]*,)?$d(,| )" /tmp/demuxers || { echo "ffmpeg has no $d demuxer" >&2; exit 1; }
  done
  # source-built.txt: every line is five tab-separated fields, name, version, source
  # address, checksum and the day it was checked, and each build has its line. The
  # lines are matched as fixed text with a real tab between the fields.
  built=/usr/share/licenses/togavsu/source-built.txt
  awk -F "\t" "NF != 5 || \$3 !~ /^https:\/\// || \$5 !~ /^20[0-9][0-9]-[0-9][0-9]-[0-9][0-9]\$/ { bad = 1 }
    !((substr(\$4, 1, 7) == \"sha256:\" && length(\$4) == 71) || (substr(\$4, 1, 11) == \"git-commit:\" && length(\$4) == 51)) { bad = 1 }
    END { exit bad }" "$built" \
    || { echo "a line of source-built.txt is not name, version, address, checksum and date" >&2; cat "$built" >&2; exit 1; }
  tab=$(printf "\t")
  for line in \
    "ffmpeg${tab}9.1${tab}https://ffmpeg.org/releases/ffmpeg-9.1.tar.xz${tab}sha256:" \
    "zlib${tab}1.4${tab}https://" \
    "libjpeg-turbo${tab}3.2.2${tab}https://" \
    "libpng${tab}1.6.59${tab}https://" \
    "libtiff${tab}4.7.2${tab}https://" \
    "Leptonica${tab}1.87.0${tab}https://" \
    "Tesseract${tab}5.5.6${tab}https://" \
    "Tesseract English data (tessdata_fast eng.traineddata)${tab}4.1.0${tab}https://raw.githubusercontent.com/tesseract-ocr/tessdata_fast/4.1.0/eng.traineddata${tab}sha256:7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2${tab}" \
    "LawCraft (wordcraft-cli and the browser editor)${tab}" \
    "${tab}https://github.com/CharitonMedia/LawCraft${tab}git-commit:"
  do
    grep -Fq "$line" "$built" || { echo "source-built.txt has no line with: $line" >&2; cat "$built" >&2; exit 1; }
  done
  test "$(wc -l < "$built")" -eq 9 || { echo "source-built.txt does not have nine lines" >&2; cat "$built" >&2; exit 1; }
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
