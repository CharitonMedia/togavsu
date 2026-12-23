# Product core image. The binary migrates, seeds reference rows and serves HTTP on
# :8080; templates and the API contract are embedded. "core check" only validates
# the four bootstrap values. The go.mod and cmd/core checks still fail the build if
# those files are removed.
ARG TOGAVSU_BUILD_TAGS=
FROM golang:1.27-bookworm AS distribution-check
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

# The LawCraft pin alone. defaults.go changes often for other reasons; the editor stage
# copies only this one-line file, and BuildKit caches a copy by its content, so LawCraft
# rebuilds only when the pin itself moves.
FROM debian:bookworm-slim AS lawcraft-pin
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
FROM rust:1.99.1-bookworm AS editor
ARG LAWCRAFT_REPO=https://github.com/CharitonMedia/LawCraft
ARG TRUNK_VERSION=0.21.14
RUN apt-get update \
    && apt-get install -y --no-install-recommends patch \
    && rm -rf /var/lib/apt/lists/* \
    && rustup target add wasm32-unknown-unknown \
    && cargo install trunk --version "$TRUNK_VERSION" --locked
COPY --from=lawcraft-pin /pin/defaults.go /src/internal/domain/defaults.go
RUN pin=$(sed -n 's/^[[:space:]]*LawCraftCommit[[:space:]]*=[[:space:]]*"\([0-9a-f]\{40\}\)".*/\1/p' /src/internal/domain/defaults.go) \
    && test -n "$pin" \
    && git clone --filter=blob:none "$LAWCRAFT_REPO" /lawcraft \
    && git -C /lawcraft checkout --detach "$pin"
COPY web/editor /src/web/editor
RUN sh /src/web/editor/build.sh /lawcraft /out \
    && /out/wordcraft-cli --help >/dev/null \
    && test -f /out/editor/index.html

FROM debian:bookworm-slim AS core-runtime
# Tesseract is Doc Tender's second reader of scanned pages and photos, and ffmpeg reads
# audio and video the native readers can't (PRD 8.21). The engine and its English data
# are pinned: the data decides how a page reads (Alpine's eng.traineddata, not the
# engine version, left the synthetic scan's page 1 at agreement 0.692), so a changed
# file fails the build here instead of silently moving real pages to review.
ARG TESSERACT_VERSION=5.3.0-2
ARG TESSERACT_ENG_VERSION=1:4.1.0-2
ARG TESSERACT_ENG_SHA256=7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates ffmpeg \
       "tesseract-ocr=$TESSERACT_VERSION" "libtesseract5=$TESSERACT_VERSION" "tesseract-ocr-eng=$TESSERACT_ENG_VERSION" \
    && rm -rf /var/lib/apt/lists/* \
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
COPY --from=editor /lawcraft/LICENSE-MIT /lawcraft/LICENSE-APACHE /lawcraft/NOTICE /lawcraft/ATTRIBUTION.md /out/Cargo.lock /out/sbom-wordcraft-cli.txt /out/sbom-togavsu-editor.txt /usr/share/licenses/togavsu/third-party/lawcraft/
COPY --from=editor /lawcraft/assets/fonts/OFL-SourceSans3.txt /lawcraft/assets/fonts/OFL-SourceSerif4.txt /lawcraft/assets/fonts/OFL-Inter.txt /lawcraft/assets/fonts/OFL-JetBrainsMono.txt /usr/share/licenses/togavsu/third-party/lawcraft/assets/fonts/
RUN dpkg-query -W -f='${binary:Package}\t${Version}\t${Architecture}\t${source:Package}\t${source:Version}\n' > /usr/share/licenses/togavsu/sbom-debian.txt
# The core binary embeds the Noto fonts invoice and report PDFs print with
# (internal/pdffont). The SIL Open Font License asks every copy to carry its terms and
# the fonts' copyright notice, so the image ships the full text beside the binary.
COPY internal/pdffont/fonts/OFL.txt /usr/share/licenses/togavsu/noto-fonts/OFL.txt
# core.WordcraftCLI and core.EditorDist.
COPY --from=editor /out/wordcraft-cli /usr/local/bin/wordcraft-cli
COPY --from=editor /out/editor /usr/share/togavsu/editor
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
