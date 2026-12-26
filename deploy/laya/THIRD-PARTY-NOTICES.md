# Togavsu Laya Runtime Third-Party Notices and Model Provenance

The Apache-2.0 grant in `LICENSE` covers Chariton Media's original wrapper scripts (`server.py`, `train.py`, `question.json`) only. Third-party Python and OS packages retain their own licenses.

## Embedded Exact-Image SBOM

This image embeds exact build-time dependency manifests in `/usr/share/licenses/togavsu/`:

- `sbom-python.json`: exact CPython interpreter version (PSF-2.0, Ubuntu 26.04's `python3.14` package, run from the virtual environment in `/opt/venv`) plus all installed Python distributions, versions, licenses, and homepages (including `torch==2.16.0`, `laya==0.3.26`, `transformers==5.27.1`, `tokenizers==0.23.3`, `safetensors==0.8.0`, and all transitive dependencies; every one is pinned in the Dockerfile or `requirements.txt`).
- `sbom-packages.txt`: exact installed Ubuntu 26.04 binary and source-package versions from `dpkg-query`. Per-package Ubuntu copyright notices are retained in `/usr/share/doc/*/copyright`.

The image holds no pip, setuptools, compiler, or other build tool.

## Corresponding Source Offer (GPL / LGPL OS Packages)

For any GPL/LGPL system packages included from Ubuntu 26.04, Chariton Media offers to provide complete corresponding source code for at least three (3) years from distribution in accordance with the applicable licenses (contact Chariton Media via `https://github.com/CharitonMedia/togavsu` citing the exact release tag and image digest; exact Ubuntu source package versions are recorded in `sbom-packages.txt` and correspond to `https://launchpad.net/ubuntu/+source/<source package>/<source version>`).

## Zero Distributed Model Weights

This image contains **no trained model weights, tokenizers, or training data**. `/opt/laya/model` is created empty at build time and `deploy/laya/.dockerignore` excludes all model files from the build context. Operators supply an authorized model separately at runtime via a read-only bind mount.
