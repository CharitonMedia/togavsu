# Third-party material and distribution provenance

The Apache-2.0 grant covers Chariton Media's original core, supervisor, SDK, setup skill, and Laya runtime wrapper code only. Dependencies and vendored material are not relicensed.

- **Go (`third-party/go/`):** Exact `go.mod` versions and license texts for all 17 Go dependencies, plus Go standard library `LICENSE` and `PATENTS` embedded in `togavsu-core` and `togavsu-supervisor`, accompanied by build-time `go version -m` manifests (`/usr/share/licenses/togavsu/sbom-go.txt`).
- **LawCraft (`third-party/lawcraft/`):** Pinned upstream dual MIT/Apache-2.0 license, `NOTICE`, and exact `Cargo.lock` copied from pinned commit `3b0d76e06eb780ea6c1b70fe42f8a818380a6f94` into `/usr/share/licenses/togavsu/third-party/lawcraft/` in `togavsu-core`.
- **Cosign (`third-party/cosign/`):** Pinned Sigstore `cosign v2.4.1` Apache-2.0 license and digest provenance copied into `/usr/share/licenses/togavsu/third-party/cosign/` in `togavsu-supervisor`.
- **Web assets (`web/static/thirdparty/`):** HTMX 2.0.11 (0BSD) and Gridstack 12.3.3 (MIT) original notices copied into `/usr/share/licenses/togavsu/web/` in `togavsu-core`.
- **Noto fonts (`internal/pdffont/fonts/OFL.txt`):** SIL OFL-1.1 notice copied into `/usr/share/licenses/togavsu/noto-fonts/OFL.txt` in `togavsu-core`.
- **OS runtime packages and corresponding source (`third-party/SOURCE-OFFER.md`):** `togavsu-core`, `togavsu-supervisor`, and `togavsu-laya` retain Debian `/usr/share/doc/*/copyright` notices, embed exact build-time `dpkg-query` package/source-package inventories (`/usr/share/licenses/togavsu/sbom-debian.txt`), and include the written corresponding-source offer (`SOURCE-OFFER.md`) covering Debian/Postgres/FFmpeg/Tesseract packages.
- **Laya runtime (`deploy/laya/THIRD-PARTY-NOTICES.md`):** `togavsu-laya` embeds exact Python wheel metadata (`/usr/share/licenses/togavsu/sbom-python.json`), Debian package inventory (`sbom-debian.txt`), and third-party notices. **Zero trained model weights or tokenizers are distributed** in `togavsu-laya` or any other release artifact; `deploy/laya/.dockerignore` excludes all model files and CI verifies `/opt/laya/model` is empty at build time. Operators supply authorized models separately at runtime via bind mount.

Exact-image SBOM and notice presence are verified automatically in CI across `togavsu-core`, `togavsu-supervisor`, and `togavsu-laya`. Existing tags and independent module licenses (including GPLv3 `togavsu-pdf`) are not altered.
