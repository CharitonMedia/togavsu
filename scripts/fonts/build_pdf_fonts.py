#!/usr/bin/env python3
"""Rebuild the fonts in internal/pdffont/fonts from the Noto sources.

Invoices and reports print Latin-1 text in the standard Helvetica fonts. Every other
character comes from these embedded fonts: Noto Sans Regular and Bold (Latin Extended,
Greek, Cyrillic and Vietnamese), Noto Sans SC (Chinese and Japanese kana and kanji), a
supplement from Noto Sans JP with the characters it has that the built Noto Sans SC lacks
(Japanese kanji outside SC's set, such as the 𠮷 of the surname 𠮷田, and CJK compatibility
ideographs SC doesn't map), and the Hangul of Noto Sans KR. The CJK sources are variable
fonts; this script pins them at weight 400, keeps only the outline tables a PDF needs, drops
hinting and layout tables, and gzips each result with a fixed timestamp. Every source must
match the sha256 pinned below and every built font must match its pinned sha256, so a
rebuild gives the same bytes or stops.

Needs fontTools 4.69.1 (`python3 -m pip install fonttools==4.69.1`). Run from the repository root:

    python3 scripts/fonts/build_pdf_fonts.py

All five fonts are under the SIL Open Font License 1.1 (internal/pdffont/fonts/OFL.txt).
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

# (output file, source URL, source sha256, sha256 of the built font before gzip, which
# characters to keep). Keep is None for all, a list of Unicode ranges, or the output file
# of a font built earlier in this list: the characters that font doesn't map. The built
# hashes hold for fontTools 4.69.1.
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
    ("NotoSansJP-Supplement.ttf.gz", GOOGLE + "notosansjp/NotoSansJP%5Bwght%5D.ttf",
     "c2f3b4d463500a2ddcd3849cded1fceeb9fd6d1c32e6cbecd568453ba50fc68f",
     "fd1593a943b4e5f65dd941ccdbd7a3d7170c9744abfcbbb8688cc24f534972fb", "NotoSansSC-Regular.ttf.gz"),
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


def mapped(ttf):
    return set(TTFont(io.BytesIO(ttf)).getBestCmap())


def build(src, keep, built):
    font = TTFont(io.BytesIO(src), recalcTimestamp=False)
    if "fvar" in font:
        font = instancer.instantiateVariableFont(font, {"wght": 400})
    cmap = font.getBestCmap()
    if keep is None:
        unicodes = list(cmap)
    elif isinstance(keep, str):
        have = mapped(built[keep])
        unicodes = [c for c in cmap if c not in have]
    else:
        unicodes = [c for c in cmap if any(lo <= c <= hi for lo, hi in keep)]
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
    done = {}
    for name, url, want, built, keep in FONTS:
        ttf = build(fetch(url, want), keep, done)
        done[name] = ttf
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
