#!/bin/sh
# Builds Tesseract for the core image from pinned source archives, with the image
# libraries it reads pages through: zlib, libjpeg-turbo, libpng, libtiff and Leptonica.
# Every one of them is built here as a static library and linked into the one tesseract
# program, so no distribution copy of them is loaded when a page is read. The pins are the
# ones the PDF module builds its own Tesseract from (raio/installer/PINS.linux-x64.env in
# CharitonMedia/togavsu-pdf), and the steps follow that module's build.
#
# deploy/core.Dockerfile's tesseract stage runs this with each NAME_VERSION, NAME_URL and
# NAME_SHA256 in the environment. It leaves:
#   /out/tesseract/bin/tesseract        the program, for /usr/local/bin
#   /out/tesseract/share/tessdata/      Tesseract's own configs and eng.traineddata
#   /out/licenses/<name>/               each source archive's license files
#   /out/source-built.txt               one line per archive for the image's list
set -eu

work=/build
prefix=/build/prefix
jobs=$(nproc)
cflags="-O2 -fPIC"
mkdir -p "$work" /out/licenses
: > /out/source-built.txt

# fetch NAME FILE LABEL: downloads $NAME_URL, checks it against $NAME_SHA256, unpacks it
# into $work/NAME/src and records it under LABEL.
fetch() {
	eval "url=\$${1}_URL sum=\$${1}_SHA256 version=\$${1}_VERSION"
	curl -fsSLo "$work/$2" "$url"
	echo "$sum  $work/$2" | sha256sum -c - >&2
	mkdir -p "$work/$1/src"
	tar -C "$work/$1/src" --strip-components=1 -xf "$work/$2"
	printf '%s\t%s\t%s\tsha256:%s\t%s\n' "$3" "$version" "$url" "$sum" "$CHECKED" >> /out/source-built.txt
}

# licenses NAME DIR FILE...: copies the named license files out of the source.
licenses() {
	name=$1
	dir=$2
	shift 2
	mkdir -p "/out/licenses/$dir"
	for f in "$@"; do
		cp "$work/$name/src/$f" "/out/licenses/$dir/"
	done
}

# Only what is built here is ever found by pkg-config or the linker's search path.
export PKG_CONFIG_PATH=""
export PKG_CONFIG_LIBDIR="$prefix/lib/pkgconfig"

fetch ZLIB zlib.tar.gz zlib
licenses ZLIB zlib LICENSE
(cd "$work/ZLIB/src" && CFLAGS="$cflags" ./configure --prefix="$prefix" --static && make -j"$jobs" && make install)

fetch LIBJPEG_TURBO libjpeg-turbo.tar.gz libjpeg-turbo
licenses LIBJPEG_TURBO libjpeg-turbo LICENSE.md README.ijg
# REQUIRE_SIMD makes a missing assembler a build error, not a much slower library.
cmake -S "$work/LIBJPEG_TURBO/src" -B "$work/LIBJPEG_TURBO/build" \
	-DCMAKE_BUILD_TYPE=Release -DENABLE_SHARED=0 -DENABLE_STATIC=1 -DREQUIRE_SIMD=1 \
	-DCMAKE_POSITION_INDEPENDENT_CODE=ON -DCMAKE_INSTALL_LIBDIR=lib -DCMAKE_INSTALL_PREFIX="$prefix"
cmake --build "$work/LIBJPEG_TURBO/build" -j"$jobs"
cmake --install "$work/LIBJPEG_TURBO/build"

fetch LIBPNG libpng.tar.xz libpng
licenses LIBPNG libpng LICENSE
(cd "$work/LIBPNG/src" \
	&& ./configure --prefix="$prefix" --disable-shared --enable-static --with-pic \
		CFLAGS="$cflags" CPPFLAGS="-I$prefix/include" LDFLAGS="-L$prefix/lib" \
	&& make -j"$jobs" && make install)

fetch LIBTIFF tiff.tar.gz libtiff
licenses LIBTIFF libtiff LICENSE.md
# Every optional codec is named and turned off, so configure links nothing it happens
# to find on the build host.
(cd "$work/LIBTIFF/src" \
	&& ./configure --prefix="$prefix" --disable-shared --enable-static --with-pic \
		--disable-lzma --disable-zstd --disable-webp --disable-jbig \
		--disable-libdeflate --disable-lerc --disable-cxx \
		--with-zlib-include-dir="$prefix/include" --with-zlib-lib-dir="$prefix/lib" \
		--with-jpeg-include-dir="$prefix/include" --with-jpeg-lib-dir="$prefix/lib" \
		CFLAGS="$cflags" CPPFLAGS="-I$prefix/include" LDFLAGS="-L$prefix/lib" \
	&& make -j"$jobs" && make install)

fetch LEPTONICA leptonica.tar.gz Leptonica
licenses LEPTONICA leptonica leptonica-license.txt
# LIBS names the static libraries' own needs, so configure's link tests for libpng and
# libtiff pass against the static builds.
(cd "$work/LEPTONICA/src" \
	&& PKG_CONFIG="pkg-config --static" ./configure --prefix="$prefix" --disable-shared --enable-static --with-pic \
		--without-giflib --without-libwebp --without-libwebpmux --without-libopenjpeg \
		CFLAGS="$cflags" CPPFLAGS="-I$prefix/include" LDFLAGS="-L$prefix/lib" LIBS="-ljpeg -lz -lm" \
	&& make -j"$jobs" && make install)

fetch TESSERACT tesseract.tar.gz Tesseract
licenses TESSERACT tesseract LICENSE
# The C++ and GCC runtimes stay shared: they are Ubuntu packages the image already
# holds, listed with every other package.
(cd "$work/TESSERACT/src" \
	&& ./autogen.sh \
	&& PKG_CONFIG="pkg-config --static" ./configure --prefix=/usr/local --disable-shared --enable-static \
		--without-curl --without-archive --without-tensorflow --disable-openmp --disable-doc \
		CFLAGS="$cflags" CXXFLAGS="$cflags" \
		CPPFLAGS="-I$prefix/include/leptonica -I$prefix/include" LDFLAGS="-L$prefix/lib" \
		LIBS="-ltiff -lpng16 -ljpeg -lz -lm" \
	&& make -j"$jobs" \
	&& make install DESTDIR=/build/dest)

mkdir -p /out/tesseract/bin /out/tesseract/share
cp /build/dest/usr/local/bin/tesseract /out/tesseract/bin/tesseract
strip /out/tesseract/bin/tesseract
cp -R /build/dest/usr/local/share/tessdata /out/tesseract/share/tessdata

# The English data: the tessdata_fast file, the same bytes the image has always carried.
curl -fsSLo /out/tesseract/share/tessdata/eng.traineddata "$TESSDATA_ENG_URL"
echo "$TESSDATA_ENG_SHA256  /out/tesseract/share/tessdata/eng.traineddata" | sha256sum -c - >&2
printf 'Tesseract English data (tessdata_fast eng.traineddata)\t%s\t%s\tsha256:%s\t%s\n' \
	"$TESSDATA_ENG_VERSION" "$TESSDATA_ENG_URL" "$TESSDATA_ENG_SHA256" "$CHECKED" >> /out/source-built.txt
mkdir -p /out/licenses/tessdata
curl -fsSLo /out/licenses/tessdata/LICENSE "$TESSDATA_LICENSE_URL"
echo "$TESSDATA_LICENSE_SHA256  /out/licenses/tessdata/LICENSE" | sha256sum -c - >&2

# The program may load only the C and C++ runtimes. Anything else, a distribution image
# library above all, fails the build.
needed=$(readelf -d /out/tesseract/bin/tesseract | sed -n 's/.*(NEEDED).*\[\(.*\)\]/\1/p')
for lib in $needed; do
	case "$lib" in
		libc.so.6 | libm.so.6 | libstdc++.so.6 | libgcc_s.so.1 | ld-linux-x86-64.so.2 | ld-linux-aarch64.so.1) ;;
		*) echo "tesseract links $lib, which this build did not make" >&2; exit 1 ;;
	esac
done
echo "tesseract needs:" $needed
TESSDATA_PREFIX=/out/tesseract/share/tessdata /out/tesseract/bin/tesseract --version
TESSDATA_PREFIX=/out/tesseract/share/tessdata /out/tesseract/bin/tesseract --list-langs
