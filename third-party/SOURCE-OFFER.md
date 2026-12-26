# Third-Party Corresponding Source Offer and Distribution Provenance

Chariton Media's Apache-2.0 grant applies to Chariton Media's original Togavsu core, supervisor, SDK, setup skill, and Laya runtime wrapper code only. Every third-party component packaged inside Togavsu container images retains its own license and notices.

## Written Offer for Corresponding Source (GPL / LGPL Packages)

Certain OS runtime libraries packaged in the Debian base images (`debian:bookworm-slim` and `python:3.12-slim`) and in the Ubuntu 26.04 base of `togavsu-postgres`—including FFmpeg (`ffmpeg` and its LGPL/GPL codec/runtime libraries) and GNU/Debian system packages—are licensed under the GNU General Public License (GPL) or GNU Lesser General Public License (LGPL).

In accordance with those licenses, Chariton Media offers to provide any third party, for a charge no more than the cost of physically performing source distribution, a complete machine-readable copy of the corresponding source code for all GPL/LGPL components distributed in any Togavsu container image. This offer is valid for at least three (3) years from the date of binary distribution and for as long as Chariton Media offers support or updates for the corresponding release.

To request corresponding source, contact Chariton Media via the Togavsu repository (`https://github.com/CharitonMedia/togavsu`) referencing the exact release tag and image digest (`sha256:...`).

Each released image embeds its exact installed package inventory at build time under `/usr/share/licenses/togavsu/`:

- **`togavsu-core`**:
  - `sbom-go.txt`: exact `go version -m` Go toolchain and module dependency build manifest for `/usr/local/bin/core`
  - `sbom-debian.txt`: exact `dpkg-query` Debian package, binary version, architecture, and source-package version inventory (including `ffmpeg`, `tesseract-ocr=5.3.0-2`, `libtesseract5=5.3.0-2`, `tesseract-ocr-eng=1:4.1.0-2`, and all transitive OS packages; per-package copyright notices remain in `/usr/share/doc/*/copyright`)
  - `third-party/lawcraft/Cargo.lock`, `sbom-wordcraft-cli.txt`, `sbom-togavsu-editor.txt`, `LICENSE-MIT`, `LICENSE-APACHE`, `NOTICE`, `ATTRIBUTION.md`, and `assets/fonts/OFL-{SourceSans3,SourceSerif4,Inter,JetBrainsMono}.txt`: exact post-wrapper Rust lockfile, per-build `cargo tree` dependency/license inventories for `wordcraft-cli` and the `wasm32-unknown-unknown` `togavsu-editor` browser wrapper, and upstream attribution/font notices from pinned LawCraft commit `3b0d76e06eb780ea6c1b70fe42f8a818380a6f94` (`https://github.com/CharitonMedia/LawCraft`)
  - `third-party/go/`: exact license texts for all 17 `go.mod` dependencies
  - `go/LICENSE`, `go/PATENTS`: Go standard library license and patent grant
  - `web/`: HTMX 2.0.11 (0BSD) and Gridstack 12.3.3 (MIT) notices
  - `noto-fonts/OFL.txt`: SIL Open Font License 1.1 text for embedded Noto fonts
  - Tesseract English trained data (`eng.traineddata`, Apache-2.0) verified against SHA-256 `7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2`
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
- **`togavsu-laya`** (optional runtime container):
  - `sbom-python.json`: exact CPython interpreter runtime version (`python:3.12-slim`, PSF-2.0) plus all installed Python package names, versions, licenses, and homepages (including `torch==2.5.1`, `laya==0.3.26`, `transformers==4.57.6`, `tokenizers==0.22.2`, `safetensors==0.8.0`, and all transitive wheels)
  - `sbom-debian.txt`: exact `dpkg-query` Debian package and source-package version inventory
  - `THIRD-PARTY-NOTICES.md`: Python dependency notices, corresponding-source reference, and zero-weights provenance statement

## Upstream Source Coordinates

- Debian bookworm corresponding source packages: `https://snapshot.debian.org/` and `https://deb.debian.org/debian/pool/` matched by exact `source:Package` and `source:Version` in `sbom-debian.txt`
- PostgreSQL 17 packages: `https://apt.postgresql.org/pub/repos/apt/` (`resolute-pgdg`) matched by exact version in `sbom-packages.txt`
- Ubuntu 26.04 corresponding source packages for `togavsu-postgres`: `https://launchpad.net/ubuntu/+source/` and `http://archive.ubuntu.com/ubuntu/pool/` matched by exact `source:Package` and `source:Version` in `sbom-packages.txt`
- LawCraft: `https://github.com/CharitonMedia/LawCraft` at commit `3b0d76e06eb780ea6c1b70fe42f8a818380a6f94`
- Sigstore cosign: `https://github.com/sigstore/cosign/releases/tag/v3.1.7`
- Go toolchain and modules: `https://go.dev/dl/` and `go.mod` / `sbom-go.txt`

## Model Weight Provenance

No Laya, LLM, or neural decision model weights, tokenizers, or training datasets are included in `togavsu-core`, `togavsu-supervisor`, `togavsu-laya`, the setup skill zip, or the install zip (separately from `togavsu-core`'s pinned Apache-2.0 Tesseract English OCR data `eng.traineddata` listed above). `deploy/laya/.dockerignore` excludes all model files from the Docker build context, and `scripts/ci/test-laya-runtime.sh` verifies that even a staged sentinel weight file never enters `togavsu-laya`. Operators supply authorized Laya models separately at runtime via a read-only bind mount at `/opt/laya/model`.

## Independent Modules

Public and private Togavsu module repositories (including GPLv3 `togavsu-pdf`) are independently licensed and distributed through their own repositories and release pipelines, not relicensed by this core grant.
