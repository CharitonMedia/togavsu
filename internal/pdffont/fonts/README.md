# PDF fonts

Invoices and billing reports print Latin-1 in the standard Helvetica fonts. Every other character comes from these fonts, embedded as subsets in the PDF:

- `NotoSans-Regular.ttf.gz`, `NotoSans-Bold.ttf.gz`: Latin Extended, Greek, Cyrillic and Vietnamese.
- `NotoSansSC-Regular.ttf.gz`: Chinese, plus Japanese kana and kanji. No bold cut; bold text gets a thin outline.
- `NotoSansKR-Hangul.ttf.gz`: Korean Hangul. No bold cut.

Scripts that need shaping or right-to-left layout (Arabic, Hebrew, Devanagari and the like) aren't covered; their characters print as "?".

`python3 scripts/fonts/build_pdf_fonts.py` rebuilds these files from the Noto sources. All four are under the SIL Open Font License 1.1 in `OFL.txt`.
