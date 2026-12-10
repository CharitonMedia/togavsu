#!/usr/bin/env python3
"""Rebuild the fonts in internal/pdffont/fonts from the Noto sources.

Invoices and reports print Latin-1 text in the standard Helvetica fonts. Every other
character comes from these embedded fonts: Noto Sans Regular and Bold (Latin Extended,
Greek, Cyrillic and Vietnamese), Noto Sans SC (Chinese and Japanese kana and kanji) and the
Hangul of Noto Sans KR. The CJK sources are variable fonts; this script pins them at weight
400, keeps only the outline tables a PDF needs, drops hinting and layout tables, and gzips
each result with a fixed timestamp so a rebuild gives the same bytes.

Needs fontTools (`python3 -m pip install fonttools`). Run from the repository root:

    python3 scripts/fonts/build_pdf_fonts.py

All four fonts are under the SIL Open Font License 1.1 (internal/pdffont/fonts/OFL.txt).
"""
import gzip
import hashlib
import io
import os
import sys
import tempfile
import urllib.request

from fontTools import subset
from fontTools.ttLib import TTFont
from fontTools.varLib import instancer

NOTO = "https://raw.githubusercontent.com/notofonts/notofonts.github.io/main/fonts/NotoSans/unhinted/ttf/"
GOOGLE = "https://raw.githubusercontent.com/google/fonts/main/ofl/"

HANGUL = [(0x1100, 0x11FF), (0x3130, 0x318F), (0xA960, 0xA97F), (0xAC00, 0xD7FF)]

FONTS = [
    ("NotoSans-Regular.ttf.gz", NOTO + "NotoSans-Regular.ttf", None),
    ("NotoSans-Bold.ttf.gz", NOTO + "NotoSans-Bold.ttf", None),
    ("NotoSansSC-Regular.ttf.gz", GOOGLE + "notosanssc/NotoSansSC%5Bwght%5D.ttf", None),
    ("NotoSansKR-Hangul.ttf.gz", GOOGLE + "notosanskr/NotoSansKR%5Bwght%5D.ttf", HANGUL),
]


def fetch(url):
    with urllib.request.urlopen(url) as r:
        return r.read()


def build(src, ranges):
    font = TTFont(io.BytesIO(src))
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
    for name, url, ranges in FONTS:
        ttf = build(fetch(url), ranges)
        buf = io.BytesIO()
        with gzip.GzipFile(filename="", mode="wb", fileobj=buf, mtime=0, compresslevel=9) as gz:
            gz.write(ttf)
        with open(os.path.join(dest, name), "wb") as f:
            f.write(buf.getvalue())
        print(name, len(ttf), hashlib.sha256(ttf).hexdigest())


if __name__ == "__main__":
    sys.exit(main())
