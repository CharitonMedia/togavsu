# Tesseract and its image libraries in togavsu-core

`togavsu-core` ships one OCR program, `tesseract`, at `/usr/local/bin/tesseract`. Doc Tender runs it as the second reader of scanned pages and photos (`internal/doctender/media.go`). The image build compiles it from pinned source archives, as their projects published them, with no changes (`deploy/core.Dockerfile`, stage `tesseract`, and `deploy/core/build-tesseract.sh`). The image libraries it reads pages through are built the same way and linked statically into that one program. None of them is an Ubuntu package in the image.

| Component | Version | License | Source |
| --- | --- | --- | --- |
| Tesseract | 5.5.6 | Apache-2.0 | `https://github.com/tesseract-ocr/tesseract/archive/refs/tags/5.5.6.tar.gz` |
| Leptonica | 1.87.0 | BSD-2-Clause | `https://github.com/DanBloomberg/leptonica/releases/download/1.87.0/leptonica-1.87.0.tar.gz` |
| libpng | 1.6.59 | libpng-2.0 | `https://download.sourceforge.net/libpng/libpng-1.6.59.tar.xz` |
| libtiff | 4.7.2 | libtiff | `https://download.osgeo.org/libtiff/tiff-4.7.2.tar.gz` |
| libjpeg-turbo | 3.2.2 | IJG, BSD-3-Clause and zlib | `https://github.com/libjpeg-turbo/libjpeg-turbo/releases/download/3.2.2/libjpeg-turbo-3.2.2.tar.gz` |
| zlib | 1.4 | Zlib | `https://github.com/madler/zlib/releases/download/v1.4/zlib-1.4.tar.gz` |
| English data, `eng.traineddata` (tessdata_fast) | 4.1.0 | Apache-2.0 | `https://raw.githubusercontent.com/tesseract-ocr/tessdata_fast/4.1.0/eng.traineddata` |

The versions, addresses and SHA-256 checksums are the ones the PDF module builds its own Tesseract from (`raio/installer/PINS.linux-x64.env` in `CharitonMedia/togavsu-pdf`). The build checks every download against its checksum; the checksums are the `ARG` lines of the `tesseract` stage.

The image carries each archive's license files in `/usr/share/licenses/togavsu/third-party/ocr/`, in a folder for each component, with this file. `/usr/share/licenses/togavsu/source-built.txt` has one line for each: name, version, source address, checksum, and the day the pin was last checked against the project's releases and security notices.

The program loads only the C and C++ runtimes (`libc`, `libm`, `libstdc++`, `libgcc_s`), which are Ubuntu packages listed in `/usr/share/licenses/togavsu/sbom-packages.txt`. The build stops if it would load anything else. Tesseract's own configuration files and the English data are in `/usr/local/share/tessdata/`; the English data is checked against SHA-256 `7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2` again in the final image.
