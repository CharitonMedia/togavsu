# Sigstore cosign

`togavsu-supervisor` ships `cosign`, compiled in `Dockerfile` from the upstream release's source with the pinned Go release (Go 1.27.5). The source's own `go.sum` pins every dependency.

- Project: Sigstore `cosign`
- Version: `v3.1.7`
- License: Apache-2.0 (see `LICENSE` in this directory)
- Upstream release: `https://github.com/sigstore/cosign/releases/tag/v3.1.7`
- Source: `https://github.com/sigstore/cosign/archive/refs/tags/v3.1.7.tar.gz`
- Source SHA-256: `e938433179f2aef9ae8a24cb26bdb06e75714d407795630e26122b9f97151b88`
- Source commit: `b885999ed48e497e2d8992e9bb89a3b69eedf687`
- The same source builds `linux/amd64` and `linux/arm64`.

In the image, `/usr/share/licenses/togavsu/source-built.txt` records this version, source, checksum, and the date the upstream security advisories were last checked, and `/usr/share/licenses/togavsu/third-party/cosign/sbom-go.txt` is the `go version -m` manifest of the compiled binary.
