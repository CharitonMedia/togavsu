# Togavsu Laya Runtime Third-Party Notices and Model Provenance

The Apache-2.0 grant in `LICENSE` covers Chariton Media's original wrapper scripts (`server.py`, `train.py`, `question.json`) only. Third-party Python and OS packages retain their own licenses.

## Embedded Exact-Image SBOM

This image embeds exact build-time dependency manifests in `/usr/share/licenses/togavsu/`:

- `sbom-python.json`: exact CPython interpreter version (PSF-2.0, installed from `python:3.12-slim` outside Debian's `dpkg` database) plus all installed Python distributions, versions, licenses, and homepages (including `torch==2.5.1`, `laya==0.3.26`, `transformers==4.57.6`, `tokenizers==0.22.2`, `safetensors==0.8.0`, and all transitive dependencies).
- `sbom-debian.txt`: exact installed Debian `python:3.12-slim` binary and source-package versions. Per-package Debian copyright notices are retained in `/usr/share/doc/*/copyright`.

## Corresponding Source Offer (GPL / LGPL OS Packages)

For any GPL/LGPL system packages included from `python:3.12-slim`, Chariton Media offers to provide complete corresponding source code for at least three (3) years from distribution in accordance with the applicable licenses (contact Chariton Media via `https://github.com/CharitonMedia/togavsu` citing the exact release tag and image digest; exact Debian source package versions are recorded in `sbom-debian.txt` and correspond to `https://snapshot.debian.org/`).

## Zero Distributed Model Weights

This image contains **no trained model weights, tokenizers, or training data**. `/opt/laya/model` is created empty at build time and `deploy/laya/.dockerignore` excludes all model files from the build context. Operators supply an authorized model separately at runtime via a read-only bind mount.
