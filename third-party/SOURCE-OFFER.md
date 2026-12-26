# Third-Party Corresponding Source Offer and Distribution Provenance

Chariton Media's Apache-2.0 grant applies to Chariton Media's original Togavsu core, supervisor, SDK, setup skill, and Laya runtime wrapper code only. Every third-party component packaged inside Togavsu container images retains its own license and notices.

## Written Offer for Corresponding Source (GPL / LGPL Packages)

Certain OS runtime libraries packaged in the Ubuntu 26.04 base image (`ubuntu:26.04`) that `togavsu-core`, `togavsu-supervisor`, `togavsu-postgres`, `togavsu-caddy`, and `togavsu-laya` are all built on, GNU system packages among them, are licensed under the GNU General Public License (GPL) or GNU Lesser General Public License (LGPL). `togavsu-core` also carries `ffmpeg` and `ffprobe`, which its build compiles from FFmpeg's release source under the LGPL, version 2.1 or later, with no GPL or nonfree part enabled (`third-party/ffmpeg/README.md`).

In accordance with those licenses, Chariton Media offers to provide any third party, for a charge no more than the cost of physically performing source distribution, a complete machine-readable copy of the corresponding source code for all GPL/LGPL components distributed in any Togavsu container image. This offer is valid for at least three (3) years from the date of binary distribution and for as long as Chariton Media offers support or updates for the corresponding release.

To request corresponding source, contact Chariton Media via the Togavsu repository (`https://github.com/CharitonMedia/togavsu`) referencing the exact release tag and image digest (`sha256:...`).

Each released image embeds its exact installed package inventory at build time under `/usr/share/licenses/togavsu/`:

- **`togavsu-core`**:
  - `sbom-go.txt`: exact `go version -m` Go toolchain and module dependency build manifest for `/usr/local/bin/core`
  - `sbom-packages.txt`: exact `dpkg-query` Ubuntu 26.04 package, binary version, architecture, and source-package version inventory (including `libdav1d7`, `libstdc++6`, and all transitive OS packages; per-package copyright notices remain in `/usr/share/doc/*/copyright`)
  - `source-built.txt`: the programs the image build compiles from source, one line each: name, version, source address, checksum, and the day the project's security notices were last checked against that version
  - `third-party/ocr/`: the source notice `README.md` and each source archive's license files for the image's own build of Tesseract 5.5.6 with Leptonica 1.87.0, libpng 1.6.59, libtiff 4.7.2, libjpeg-turbo 3.2.2 and zlib 1.4, and for the English data
  - `third-party/ffmpeg/`: `COPYING.LGPLv2.1`, `LICENSE.md`, the build record `BUILD.txt` (version, source address, SHA-256, configure line) and the source notice `README.md` for the image's own LGPL build of `ffmpeg` and `ffprobe`
  - `third-party/lawcraft/Cargo.lock`, `sbom-wordcraft-cli.txt`, `sbom-togavsu-editor.txt`, `wordcraft-cli-static-libs.txt` (the Ubuntu C library packages `wordcraft-cli` links statically), `LICENSE-MIT`, `LICENSE-APACHE`, `NOTICE`, `ATTRIBUTION.md`, and `assets/fonts/OFL-{SourceSans3,SourceSerif4,Inter,JetBrainsMono}.txt`: exact post-wrapper Rust lockfile, per-build `cargo tree` dependency/license inventories for `wordcraft-cli` and the `wasm32-unknown-unknown` `togavsu-editor` browser wrapper, and upstream attribution/font notices from pinned LawCraft commit `6cf372f75e1fcd95bf190b72827eb41bd2ab4f90` (`https://github.com/CharitonMedia/LawCraft`)
  - `third-party/go/`: exact license texts for all 17 `go.mod` dependencies
  - `go/LICENSE`, `go/PATENTS`: Go standard library license and patent grant
  - `web/`: HTMX 2.0.11 (0BSD) and Gridstack 12.3.3 (MIT) notices
  - `noto-fonts/OFL.txt`: SIL Open Font License 1.1 text for embedded Noto fonts
  - Tesseract English trained data (`eng.traineddata` from tessdata_fast 4.1.0, Apache-2.0) verified against SHA-256 `7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2`
- **`togavsu-supervisor`**:
  - `sbom-go.txt`: exact `go version -m` Go toolchain and module manifest for `/usr/local/bin/supervisor`
  - `sbom-packages.txt`: exact `dpkg-query` package and source-package version inventory of the Ubuntu 26.04 base, the PostgreSQL 17 client (`postgresql-client-17`), and `openssh-client` (per-package copyright notices remain in `/usr/share/doc/*/copyright`). Ubuntu source packages: `https://launchpad.net/ubuntu/+source/` matched by exact `source:Package` and `source:Version`
  - `third-party/cosign/`: Apache-2.0 license, pinned source provenance, and the `go version -m` manifest (`sbom-go.txt`) for Sigstore `cosign v3.1.7`, compiled from `https://github.com/sigstore/cosign/archive/refs/tags/v3.1.7.tar.gz`
  - `source-built.txt`: name, version, source URL, source checksum, and date checked for each program compiled from source (`cosign`)
  - `go/LICENSE`, `go/PATENTS`: Go standard library license and patent grant
- **`togavsu-postgres`**:
  - `sbom-packages.txt`: exact `dpkg-query` Ubuntu 26.04 and PostgreSQL 17 package, binary version, architecture, and source-package version inventory (per-package copyright notices remain in `/usr/share/doc/*/copyright`)
  - `third-party/docker-postgres/LICENSE`, `third-party/docker-postgres/AUTHORS`: MIT license and authors list of the Docker Official Image entrypoint for PostgreSQL (`https://github.com/docker-library/postgres`), which `deploy/postgres/docker-entrypoint.sh` adapts
  - `third-party/SOURCE-OFFER.md`: this written offer
- **`togavsu-caddy`**:
  - `sbom-packages.txt`: exact `dpkg-query` Ubuntu 26.04 package inventory (per-package copyright notices remain in `/usr/share/doc/*/copyright`)
  - `sbom-go.txt`: exact `go version -m` Go toolchain and module manifest for `/usr/bin/caddy`
  - `source-built.txt`: name, version, source URL, source checksum, and date checked for Caddy, which is compiled from its source release
  - `caddy-LICENSE`: Caddy's Apache-2.0 license
- **`togavsu-laya`** (optional runtime container):
  - `sbom-python.json`: exact CPython interpreter version (Ubuntu 26.04's `python3.14` package, PSF-2.0) plus all installed Python package names, versions, licenses, and homepages (including `torch==2.16.0`, `laya==0.3.26`, `transformers==5.27.1`, `tokenizers==0.23.3`, `safetensors==0.8.0`, and all transitive dependencies)
  - `sbom-packages.txt`: exact `dpkg-query` Ubuntu 26.04 package and source-package version inventory
  - `THIRD-PARTY-NOTICES.md`: Python dependency notices, corresponding-source reference, and zero-weights provenance statement

## Upstream Source Coordinates

- Ubuntu 26.04 corresponding source packages: `https://launchpad.net/ubuntu/+source/` and `http://archive.ubuntu.com/ubuntu/pool/` matched by exact `source:Package` and `source:Version` in `sbom-packages.txt`
- Tesseract, Leptonica, libpng, libtiff, libjpeg-turbo, zlib and the English data (`togavsu-core`): the release archives named in `third-party/ocr/README.md` and `source-built.txt`, built as released
- FFmpeg (`togavsu-core`): `https://ffmpeg.org/releases/ffmpeg-9.1.tar.xz`, SHA-256 `1a4d394ae63d190a526cd052eb4415c156b5c5e2df37efab41a7de0b8fde2433`, built as released
- PostgreSQL 17 packages: `https://apt.postgresql.org/pub/repos/apt/` (`resolute-pgdg`) matched by exact version in `sbom-packages.txt`
- LawCraft: `https://github.com/CharitonMedia/LawCraft` at commit `6cf372f75e1fcd95bf190b72827eb41bd2ab4f90`
- Sigstore cosign: `https://github.com/sigstore/cosign/releases/tag/v3.1.7`
- Go toolchain and modules: `https://go.dev/dl/` and `go.mod` / `sbom-go.txt`

## Model Weight Provenance

No Laya, LLM, or neural decision model weights, tokenizers, or training datasets are included in `togavsu-core`, `togavsu-supervisor`, `togavsu-laya`, the setup skill zip, or the install zip (separately from `togavsu-core`'s pinned Apache-2.0 Tesseract English OCR data `eng.traineddata` listed above). `deploy/laya/.dockerignore` excludes all model files from the Docker build context, and `scripts/ci/test-laya-runtime.sh` verifies that even a staged sentinel weight file never enters `togavsu-laya`. Operators supply authorized Laya models separately at runtime via a read-only bind mount at `/opt/laya/model`.

## Independent Modules

Public and private Togavsu module repositories (including GPLv3 `togavsu-pdf`) are independently licensed and distributed through their own repositories and release pipelines, not relicensed by this core grant.
