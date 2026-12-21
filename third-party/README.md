# Third-party material and distribution limits

The Apache grant covers Chariton Media's original core and SDK code only. Dependencies and vendored material are not relicensed.

- Go: exact go.mod versions and license texts under go/.
- LawCraft: pinned upstream dual MIT/Apache-2.0 license and NOTICE under lawcraft/. The wrapper carries its existing dual-license declaration; the patched upstream web source is built from the pinned checkout, not regranted by Togavsu.
- HTMX 2.0.11 (0BSD), Gridstack 12.3.3 (MIT): original notices under web/static/thirdparty/.
- Noto fonts: OFL-1.1, notices under internal/pdffont/fonts/OFL.txt.
- Runtime Debian/Postgres packages, FFmpeg, Tesseract and English trained data, cosign, and LawCraft Rust dependencies have separate obligations. The image must retain required notices and satisfy any corresponding-source obligations, including exact package versions and build configurations.
- Laya sidecar Python dependencies and staged ModernBERT-family model/tokenizer files have separate licenses. The staged model's upstream identity, weight and training-data redistribution authority have not been proven by the hash manifest or encoder config. No grant for those weights is made here.

This source inventory does not certify redistribution of a particular container or model. New binary releases after the Apache transition are held until exact-image SBOM, notices, source-delivery obligations and model provenance are verified and the hold is removed by a separately reviewed change. Existing tags and independent module licenses are not altered.
