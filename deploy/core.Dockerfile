# Product core image. The binary migrates, seeds reference rows and serves HTTP on
# :8080; templates and the API contract are embedded. "core check" only validates
# the four bootstrap values. The go.mod and cmd/core checks still fail the build if
# those files are removed.
#
# Every stage is Ubuntu 26.04 at one pinned digest. Go is the official tarball from
# go.dev/dl, checksum pinned, with GOTOOLCHAIN=local so the build never fetches another.
ARG TOGAVSU_BUILD_TAGS=
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS distribution-check
ARG TARGETARCH
ARG GO_VERSION=1.27.5
ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && arch="${TARGETARCH:-$(dpkg --print-architecture)}" \
    && case "$arch" in \
         amd64) sum="$GO_SHA256_AMD64" ;; \
         arm64) sum="$GO_SHA256_ARM64" ;; \
         *) echo "no Go checksum for architecture $arch" >&2; exit 1 ;; \
       esac \
    && curl -fsSLo /tmp/go.tar.gz "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz" \
    && echo "$sum  /tmp/go.tar.gz" | sha256sum -c - \
    && tar -C /usr/local -xzf /tmp/go.tar.gz \
    && rm /tmp/go.tar.gz
ENV PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    GOTOOLCHAIN=local
ARG TOGAVSU_VERSION=dev
RUN --mount=type=bind,source=deploy/release,target=/release \
    if [ "$TOGAVSU_VERSION" != dev ]; then sh /release/check-distribution-hold.sh; fi

FROM distribution-check AS build
ARG TOGAVSU_BUILD_TAGS=
WORKDIR /src
COPY . .
# TOGAVSU_VERSION is the release version /api/v1/health reports (internal/core.Version).
ARG TOGAVSU_LOCAL_TEST_VERSION=
RUN test -f go.mod \
    && test -d cmd/core \
    && CGO_ENABLED=0 go build -tags "$TOGAVSU_BUILD_TAGS" -trimpath -ldflags="-s -w -X github.com/CharitonMedia/togavsu/internal/core.Version=${TOGAVSU_LOCAL_TEST_VERSION:-$TOGAVSU_VERSION}" -o /out/core ./cmd/core \
    && go version -m /out/core > /out/sbom-go.txt

# ffmpeg and ffprobe, compiled from the release tarball: Doc Tender's reader for the
# audio and video the native readers can't read (PRD 8.21, internal/doctender/media.go).
# Every built-in decoder and demuxer stays in. The build is LGPL: no GPL, version 3 or
# nonfree part is enabled, and the build fails if configure reports any other license.
# The two programs link Ubuntu's own libdav1d and zlib, which the final stage installs
# as packages, and nothing else outside libc. FFMPEG_CHECKED is the day
# https://ffmpeg.org/security.html was last read against FFMPEG_VERSION; move the
# three values together.
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS ffmpeg
ARG FFMPEG_VERSION=9.1
ARG FFMPEG_SHA256=1a4d394ae63d190a526cd052eb4415c156b5c5e2df37efab41a7de0b8fde2433
ARG FFMPEG_CHECKED=2026-12-25
ARG FFMPEG_CONFIGURE="--disable-network --disable-doc --disable-ffplay --disable-avdevice --disable-autodetect --enable-zlib --enable-libdav1d"
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
       build-essential ca-certificates curl libdav1d-dev nasm pkg-config xz-utils zlib1g-dev \
    && rm -rf /var/lib/apt/lists/*
RUN url="https://ffmpeg.org/releases/ffmpeg-${FFMPEG_VERSION}.tar.xz" \
    && curl -fsSLo /tmp/ffmpeg.tar.xz "$url" \
    && echo "$FFMPEG_SHA256  /tmp/ffmpeg.tar.xz" | sha256sum -c - \
    && mkdir /ffmpeg \
    && tar -C /ffmpeg --strip-components=1 -xJf /tmp/ffmpeg.tar.xz \
    && rm /tmp/ffmpeg.tar.xz \
    && cd /ffmpeg \
    && ./configure --prefix=/opt/ffmpeg $FFMPEG_CONFIGURE \
    && grep -Fxq '#define FFMPEG_LICENSE "LGPL version 2.1 or later"' config.h \
    && make -j"$(nproc)" \
    && make install \
    && /opt/ffmpeg/bin/ffmpeg -hide_banner -version \
    && /opt/ffmpeg/bin/ffprobe -hide_banner -version >/dev/null \
    && mkdir -p /out/licenses \
    && cp COPYING.LGPLv2.1 LICENSE.md /out/licenses/ \
    && printf 'ffmpeg and ffprobe %s\nSource: %s\nSHA-256: %s\nConfigure: --prefix=/opt/ffmpeg %s\nLicense: LGPL version 2.1 or later (COPYING.LGPLv2.1, LICENSE.md)\nThe source is built as released, with no changes.\n' \
       "$FFMPEG_VERSION" "$url" "$FFMPEG_SHA256" "$FFMPEG_CONFIGURE" > /out/licenses/BUILD.txt \
    && printf 'ffmpeg\t%s\t%s\tsha256:%s\t%s\n' "$FFMPEG_VERSION" "$url" "$FFMPEG_SHA256" "$FFMPEG_CHECKED" > /out/source-built.txt

# The LawCraft pin alone. defaults.go changes often for other reasons; the editor stage
# copies only this one-line file, and BuildKit caches a copy by its content, so LawCraft
# rebuilds only when the pin itself moves.
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS lawcraft-pin
COPY internal/domain/defaults.go /in/defaults.go
RUN pin=$(sed -n 's/^[[:space:]]*LawCraftCommit[[:space:]]*=[[:space:]]*"\([0-9a-f]\{40\}\)".*/\1/p' /in/defaults.go) \
    && test -n "$pin" \
    && mkdir -p /pin \
    && printf '\tLawCraftCommit = "%s"\n' "$pin" > /pin/defaults.go

# LawCraft (PRD 8.20) at the pinned commit, built by web/editor/build.sh: wordcraft-cli,
# which the core runs for editor runs, merge fields, conversions and Doc Tender's Word
# reads, and the browser editor the edit page serves at /editor/. build.sh refuses a
# checkout that is not exactly internal/domain.LawCraftCommit. Only the files build.sh
# reads are copied, so a Go change does not rebuild LawCraft.
FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS editor
ARG TARGETARCH
ARG LAWCRAFT_REPO=https://github.com/CharitonMedia/LawCraft
ARG TRUNK_VERSION=0.21.14
ARG RUST_VERSION=1.99.1
ARG RUSTUP_VERSION=1.29.4
ARG RUSTUP_SHA256_AMD64=dd881cd289f588cae10e098b675fe77e2dc66cba7246a2ef2381f33a0f363c13
ARG RUSTUP_SHA256_ARM64=62688ed6e38d7331725d3d7d6029811188350be85d74f07f6edf22929a8a9125
# The day LawCraft's locked crates were last scanned at the pin; move it with the pin.
ARG LAWCRAFT_CHECKED=2026-12-25
ENV RUSTUP_HOME=/usr/local/rustup CARGO_HOME=/usr/local/cargo \
    PATH=/usr/local/cargo/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get upgrade -y \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
       build-essential ca-certificates curl git libssl-dev patch pkg-config \
    && rm -rf /var/lib/apt/lists/* \
    && arch="${TARGETARCH:-$(dpkg --print-architecture)}" \
    && case "$arch" in \
         amd64) triple=x86_64-unknown-linux-gnu; sum="$RUSTUP_SHA256_AMD64" ;; \
         arm64) triple=aarch64-unknown-linux-gnu; sum="$RUSTUP_SHA256_ARM64" ;; \
         *) echo "no rustup checksum for architecture $arch" >&2; exit 1 ;; \
       esac \
    && curl -fsSLo /tmp/rustup-init "https://static.rust-lang.org/rustup/archive/${RUSTUP_VERSION}/${triple}/rustup-init" \
    && echo "$sum  /tmp/rustup-init" | sha256sum -c - \
    && chmod 755 /tmp/rustup-init \
    && /tmp/rustup-init -y --no-modify-path --profile minimal --default-toolchain "$RUST_VERSION" \
    && rm /tmp/rustup-init \
    && rustup target add wasm32-unknown-unknown \
    && cargo install trunk --version "$TRUNK_VERSION" --locked
# wordcraft-cli links the C library statically. CI's test shards run this same file on
# the runner, outside the image, and a runner older than Ubuntu 26.04 has an older C
# library than a dynamic build made here asks for. The stage is brought up to date
# above so the library linked in is the current one, and the packages it came from are
# recorded in wordcraft-cli-static-libs.txt beside LawCraft's other notices. The flag is
# set for the target only, and build.sh names that target, so proc macros build as usual.
ENV CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_RUSTFLAGS="-C target-feature=+crt-static" \
    CARGO_TARGET_AARCH64_UNKNOWN_LINUX_GNU_RUSTFLAGS="-C target-feature=+crt-static"
COPY --from=lawcraft-pin /pin/defaults.go /src/internal/domain/defaults.go
RUN pin=$(sed -n 's/^[[:space:]]*LawCraftCommit[[:space:]]*=[[:space:]]*"\([0-9a-f]\{40\}\)".*/\1/p' /src/internal/domain/defaults.go) \
    && test -n "$pin" \
    && git clone --filter=blob:none "$LAWCRAFT_REPO" /lawcraft \
    && git -C /lawcraft checkout --detach "$pin" \
    && printf 'LawCraft (wordcraft-cli and the browser editor)\t%s\t%s\tgit-commit:%s\t%s\n' "$pin" "$LAWCRAFT_REPO" "$pin" "$LAWCRAFT_CHECKED" > /source-built.txt
COPY web/editor /src/web/editor
RUN WORDCRAFT_CLI_TARGET="$(rustc -vV | sed -n 's/^host: //p')" sh /src/web/editor/build.sh /lawcraft /out \
    && /out/wordcraft-cli --help >/dev/null \
    && test -f /out/editor/index.html \
    && dpkg-query -W -f='${binary:Package}\t${Version}\t${Architecture}\t${source:Package}\t${source:Version}\n' libc6-dev 'libgcc-*-dev' > /out/wordcraft-cli-static-libs.txt \
    && test -s /out/wordcraft-cli-static-libs.txt

FROM ubuntu:26.04@sha256:6a06111c3b0a8600feadb270aec771dc239bf407b25625f93f44ab00e11f4d3c AS core-runtime
# Tesseract is Doc Tender's second reader of scanned pages and photos (PRD 8.21). The
# engine and its English data are Ubuntu's packages, pinned: the data decides how a page
# reads (Alpine's eng.traineddata, not the engine version, left the synthetic scan's
# page 1 at agreement 0.692), so a changed file fails the build here instead of silently
# moving real pages to review. libdav1d and zlib are what the image's own ffmpeg links.
# Every package is brought up to date, and pebble, which nothing in Togavsu runs, is
# taken out of the base.
ARG TESSERACT_VERSION=5.5.0-1build1
ARG TESSERACT_ENG_VERSION=1:4.1.0-2build1
ARG TESSERACT_ENG_SHA256=7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get upgrade -y \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates libdav1d7 zlib1g \
       "tesseract-ocr=$TESSERACT_VERSION" "tesseract-ocr-eng=$TESSERACT_ENG_VERSION" \
    && rm -rf /var/lib/apt/lists/* \
    && rm -f /usr/bin/pebble \
    && echo "$TESSERACT_ENG_SHA256  /usr/share/tesseract-ocr/5/tessdata/eng.traineddata" | sha256sum -c -
# The core's data volume (core.DataDir): a new named volume takes this directory's
# owner, so the non-root core can write upload staging and the local-disk file store.
RUN install -d -o 65532 -g 65532 -m 0700 /var/lib/togavsu-core
COPY --from=build /out/core /usr/local/bin/core
COPY --from=build /out/sbom-go.txt /usr/share/licenses/togavsu/sbom-go.txt
COPY LICENSE NOTICE LICENSE-SUMMARY.md /usr/share/licenses/togavsu/
COPY third-party/ /usr/share/licenses/togavsu/third-party/
COPY --from=build /usr/local/go/LICENSE /usr/local/go/PATENTS /usr/share/licenses/togavsu/go/
COPY web/static/thirdparty/*-LICENSE.txt /usr/share/licenses/togavsu/web/
COPY --from=editor /lawcraft/LICENSE-MIT /lawcraft/LICENSE-APACHE /lawcraft/NOTICE /lawcraft/ATTRIBUTION.md /out/Cargo.lock /out/sbom-wordcraft-cli.txt /out/sbom-togavsu-editor.txt /out/wordcraft-cli-static-libs.txt /usr/share/licenses/togavsu/third-party/lawcraft/
COPY --from=editor /lawcraft/assets/fonts/OFL-SourceSans3.txt /lawcraft/assets/fonts/OFL-SourceSerif4.txt /lawcraft/assets/fonts/OFL-Inter.txt /lawcraft/assets/fonts/OFL-JetBrainsMono.txt /usr/share/licenses/togavsu/third-party/lawcraft/assets/fonts/
RUN dpkg-query -W -f='${binary:Package}\t${Version}\t${Architecture}\t${source:Package}\t${source:Version}\n' > /usr/share/licenses/togavsu/sbom-packages.txt
# The programs this build compiles from source, which a package scanner does not see: one
# line each, tab-separated: name, version, source URL, checksum, and the day the project's
# security notices were last checked against that version. The core binary's Go modules
# are in sbom-go.txt and LawCraft's crates in third-party/lawcraft/.
COPY --from=ffmpeg /out/licenses/ /usr/share/licenses/togavsu/third-party/ffmpeg/
RUN --mount=type=bind,from=ffmpeg,source=/out/source-built.txt,target=/in/ffmpeg.txt \
    --mount=type=bind,from=editor,source=/source-built.txt,target=/in/lawcraft.txt \
    cat /in/ffmpeg.txt /in/lawcraft.txt > /usr/share/licenses/togavsu/source-built.txt
# The core binary embeds the Noto fonts invoice and report PDFs print with
# (internal/pdffont). The SIL Open Font License asks every copy to carry its terms and
# the fonts' copyright notice, so the image ships the full text beside the binary.
COPY internal/pdffont/fonts/OFL.txt /usr/share/licenses/togavsu/noto-fonts/OFL.txt
# core.WordcraftCLI and core.EditorDist.
COPY --from=editor /out/wordcraft-cli /usr/local/bin/wordcraft-cli
COPY --from=editor /out/editor /usr/share/togavsu/editor
# Only the two programs come out of the ffmpeg stage. They must find every library
# they link, and wordcraft-cli must start.
COPY --from=ffmpeg /opt/ffmpeg/bin/ffmpeg /opt/ffmpeg/bin/ffprobe /usr/local/bin/
RUN ffmpeg -hide_banner -version >/dev/null \
    && ffprobe -hide_banner -version >/dev/null \
    && wordcraft-cli --help >/dev/null \
    && if ldd /usr/local/bin/ffmpeg /usr/local/bin/ffprobe | grep -F "not found"; then exit 1; fi
COPY deploy/core/entrypoint.sh /usr/local/bin/core-entrypoint
RUN chmod 755 /usr/local/bin/core-entrypoint
# The supervisor compares the togavsu.version label of the running and the advertised
# core; the same build argument is the version compiled into the binary above.
ARG TOGAVSU_VERSION=dev
ARG TOGAVSU_LOCAL_TEST_VERSION=
LABEL togavsu.role=core togavsu.version=${TOGAVSU_LOCAL_TEST_VERSION:-$TOGAVSU_VERSION}
USER 65532:65532
EXPOSE 8080
# The supervisor swaps in a core only after Docker reports this check healthy, and waits
# for it after it restarts the core for a restore (PRD 6). --start-interval needs Docker 25+.
HEALTHCHECK --interval=10s --timeout=4s --start-period=120s --start-interval=1s --retries=3 \
    CMD ["/usr/local/bin/core", "healthcheck"]
ENTRYPOINT ["/bin/sh", "/usr/local/bin/core-entrypoint"]

# Docker cannot compute a LABEL using a RUN result. Select the labeled final
# stage using the same build argument that selects the Go build. Supported image
# variants are the release default (empty) and demo; other values fail closed.
FROM core-runtime AS core
LABEL togavsu.demo=false
FROM core-runtime AS coredemo
LABEL togavsu.demo=true
FROM core${TOGAVSU_BUILD_TAGS} AS final
