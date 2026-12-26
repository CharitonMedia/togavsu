# FFmpeg in togavsu-core

`togavsu-core` ships two programs from FFmpeg, `ffmpeg` and `ffprobe`, at `/usr/local/bin/`. Doc Tender runs them to read audio and video (`internal/doctender/media.go`). The image build compiles them from the release tarball as FFmpeg published it, with no changes (`deploy/core.Dockerfile`, stage `ffmpeg`).

- Version: FFmpeg 9.1
- Source: `https://ffmpeg.org/releases/ffmpeg-9.1.tar.xz`
- SHA-256: `1a4d394ae63d190a526cd052eb4415c156b5c5e2df37efab41a7de0b8fde2433`
- Configure: `--prefix=/opt/ffmpeg --disable-network --disable-doc --disable-ffplay --disable-avdevice --disable-autodetect --enable-zlib --enable-libdav1d`
- License: GNU Lesser General Public License, version 2.1 or later. No GPL, version 3, or nonfree part is enabled; the build stops if FFmpeg's configure reports any other license.

The image carries, in `/usr/share/licenses/togavsu/third-party/ffmpeg/`:

- `COPYING.LGPLv2.1` and `LICENSE.md`, copied from the same tarball;
- `BUILD.txt`, written by the build, with the version, source address, checksum and configure line that build used;
- this file.

`/usr/share/licenses/togavsu/source-built.txt` records the same version, source address and checksum, and the day FFmpeg's security page (`https://ffmpeg.org/security.html`) was last read against that version.

The two programs link FFmpeg's own libraries statically. They load `libdav1d` (BSD-2-Clause, for AV1) and `zlib` from Ubuntu's packages, which are listed with every other package in `/usr/share/licenses/togavsu/sbom-packages.txt`.

To rebuild the programs from another copy of the FFmpeg source, run the `ffmpeg` stage of `deploy/core.Dockerfile` with that source in place of the tarball, and copy the two programs it makes over `/usr/local/bin/ffmpeg` and `/usr/local/bin/ffprobe`. The written offer in `third-party/SOURCE-OFFER.md` covers this source too.
