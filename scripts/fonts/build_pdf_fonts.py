#!/usr/bin/env python3
"""Rebuild the fonts in internal/pdffont/fonts from the Noto sources.

Invoices and reports print Latin-1 text in the standard Helvetica fonts. Every other
character comes from these embedded fonts: Noto Sans Regular and Bold (Latin Extended,
Greek, Cyrillic and Vietnamese), Noto Sans SC (Chinese and Japanese kana and kanji) and the
Hangul of Noto Sans KR. The CJK sources are variable fonts; this script pins them at weight
400, keeps only the outline tables a PDF needs, drops hinting and layout tables, and gzips
each result with a fixed timestamp. Every source must match the sha256 pinned below and every
built font must match its pinned sha256, so a rebuild gives the same bytes or stops.

Needs fontTools 4.69.1 (`python3 -m pip install fonttools==4.69.1`). Run from the repository root:

    python3 scripts/fonts/build_pdf_fonts.py

All four fonts are under the SIL Open Font License 1.1 (internal/pdffont/fonts/OFL.txt).
"""
import gzip
import hashlib
import io
import os
import sys
import urllib.request

from fontTools import subset
from fontTools.ttLib import TTFont
from fontTools.varLib import instancer

# Each source is read from a fixed commit and must match its sha256 before it is used, so a
# rebuild reads the same bytes every time.
NOTO = "https://raw.githubusercontent.com/notofonts/notofonts.github.io/e454dbec6cefaa8ecabfbab59881a68a1af43cb9/fonts/NotoSans/unhinted/ttf/"
GOOGLE = "https://raw.githubusercontent.com/google/fonts/0971bed9ebd93c249db44ee5a31ec097da47fe24/ofl/"

HANGUL = [(0x1100, 0x11FF), (0x3130, 0x318F), (0xA960, 0xA97F), (0xAC00, 0xD7FF)]

# (output file, source URL, source sha256, sha256 of the built font before gzip, Unicode
# ranges to keep or None for all). The built hashes hold for fontTools 4.69.1.
FONTS = [
    ("NotoSans-Regular.ttf.gz", NOTO + "NotoSans-Regular.ttf",
     "f3961a9cde016d41a4879aecda1474d3a36d6bf54fa0e4643de029cc2248b0e8",
     "0772fac0c8ca429d7665c7ba81a6227ebb7f446fa11d0db552c00d4e9424211d", None),
    ("NotoSans-Bold.ttf.gz", NOTO + "NotoSans-Bold.ttf",
     "87cb2d84472a7d66da659ee47b6cdb9552326e8c128245231f191b6ac72529d9",
     "cba7c9d93fa3bc9209e0c9be582bb2d9782f71d9d0480f7db32d4bb19717d028", None),
    ("NotoSansSC-Regular.ttf.gz", GOOGLE + "notosanssc/NotoSansSC%5Bwght%5D.ttf",
     "a3041811a78c361b1de50f953c805e0244951c21c5bd412f7232ef0d899af0da",
     "bda38b024957eb6ee559d11c4724cc8e11e5cb9c07f5a19fb6e69cd0d0d1f5d7", None),
    ("NotoSansKR-Hangul.ttf.gz", GOOGLE + "notosanskr/NotoSansKR%5Bwght%5D.ttf",
     "194018e6b2b293a7964f037b25c0249ce1418bc9ab3c971060a03aa57861e252",
     "aa9086c4fee8ce29eafd69531a1e4dd3e7c2c36f21840ed6950348355961527e", HANGUL),
]


def fetch(url, want):
    with urllib.request.urlopen(url) as r:
        data = r.read()
    got = hashlib.sha256(data).hexdigest()
    if got != want:
        sys.exit("%s: sha256 %s, expected %s" % (url, got, want))
    return data


def build(src, ranges):
    font = TTFont(io.BytesIO(src), recalcTimestamp=False)
    if "fvar" in font:
        font = instancer.instantiateVariableFont(font, {"wght": 400})
    cmap = font.getBestCmap()
    unicodes = [c for c in cmap if ranges is None or any(lo <= c <= hi for lo, hi in ranges)]
    opts = subset.Options()
    opts.layout_features = []
    opts.drop_tables += ["GSUB", "GPOS", "GDEF", "BASE", "STAT", "vhea", "vmtx", "gasp", "DSIG"]
    opts.hinting = False
    opts.name_IDs = ["*"]
    opts.notdef_outline = True
    opts.glyph_names = False
    sub = subset.Subsetter(opts)
    sub.populate(unicodes=unicodes)
    sub.subset(font)
    out = io.BytesIO()
    font.save(out)
    return out.getvalue()


def main():
    root = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..")
    dest = os.path.join(root, "internal", "pdffont", "fonts")
    for name, url, want, built, ranges in FONTS:
        ttf = build(fetch(url, want), ranges)
        got = hashlib.sha256(ttf).hexdigest()
        if got != built:
            sys.exit("%s: built sha256 %s, expected %s (check the fontTools version)" % (name, got, built))
        buf = io.BytesIO()
        with gzip.GzipFile(filename="", mode="wb", fileobj=buf, mtime=0, compresslevel=9) as gz:
            gz.write(ttf)
        with open(os.path.join(dest, name), "wb") as f:
            f.write(buf.getvalue())
        print(name, len(ttf), hashlib.sha256(ttf).hexdigest())


if __name__ == "__main__":
    sys.exit(main())
