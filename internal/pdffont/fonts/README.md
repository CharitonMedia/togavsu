# PDF fonts

Invoices and billing reports print Latin-1 in the standard Helvetica fonts. Every other character comes from these fonts, embedded as subsets in the PDF:

- `NotoSans-Regular.ttf.gz`, `NotoSans-Bold.ttf.gz`: Latin Extended, Greek, Cyrillic and Vietnamese.
- `NotoSansSC-Regular.ttf.gz`: Chinese, plus Japanese kana and kanji. No bold cut; bold text gets a thin outline.
- `NotoSansJP-Supplement.ttf.gz`: the characters Noto Sans JP has that the built Noto Sans SC lacks: Japanese kanji outside SC's set (the 𠮷 of the surname 𠮷田, for one) and CJK compatibility ideographs SC doesn't map. No bold cut.
- `NotoSansKR-Hangul.ttf.gz`: Korean Hangul. No bold cut.

Scripts that need shaping or right-to-left layout (Arabic, Hebrew, Devanagari and the like) aren't covered; their characters print as "?".

`python3 scripts/fonts/build_pdf_fonts.py` rebuilds these files from the Noto sources: Noto Sans from notofonts/notofonts.github.io at commit e454dbec6cefaa8ecabfbab59881a68a1af43cb9, Noto Sans SC, JP and KR from google/fonts at commit 0971bed9ebd93c249db44ee5a31ec097da47fe24. The script checks the sha256 of each source and of each built font, so a rebuild gives the same files or stops. All five are under the SIL Open Font License 1.1 in `OFL.txt`; the core image copies that file to `/usr/share/licenses/togavsu/noto-fonts/OFL.txt`.
