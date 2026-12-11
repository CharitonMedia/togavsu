package pdffont

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"crypto/sha256"
	"embed"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// The fonts come from scripts/fonts/build_pdf_fonts.py, which pins the Noto sources and
// strips them to the tables a PDF needs. All are under the SIL Open Font License 1.1
// (fonts/OFL.txt).
//
//go:embed fonts/*.ttf.gz
var fontFiles embed.FS

func load(file, name string, bold bool) func() *Font {
	return sync.OnceValue(func() *Font {
		zf, err := fontFiles.Open("fonts/" + file)
		if err != nil {
			panic(fmt.Sprintf("pdffont: %s: %v", file, err))
		}
		defer zf.Close()
		zr, err := gzip.NewReader(zf)
		if err != nil {
			panic(fmt.Sprintf("pdffont: %s: %v", file, err))
		}
		data, err := io.ReadAll(zr)
		if err != nil {
			panic(fmt.Sprintf("pdffont: %s: %v", file, err))
		}
		f, err := parse(name, data, bold)
		if err != nil {
			panic(fmt.Sprintf("pdffont: %s: %v", file, err))
		}
		return f
	})
}

var (
	sansRegular = load("NotoSans-Regular.ttf.gz", "NotoSans-Regular", false)
	sansBold    = load("NotoSans-Bold.ttf.gz", "NotoSans-Bold", true)
	chinese     = load("NotoSansSC-Regular.ttf.gz", "NotoSansSC-Regular", false)
	japanese    = load("NotoSansJP-Supplement.ttf.gz", "NotoSansJP-Regular", false)
	hangul      = load("NotoSansKR-Hangul.ttf.gz", "NotoSansKR-Regular", false)
)

// face is one font in the fallback order. The CJK fonts have no bold cut, so bold text in
// them is drawn with a thin outline stroke.
type face struct {
	font     func() *Font
	fakeBold bool
}

var (
	regularFaces = []face{{sansRegular, false}, {chinese, false}, {japanese, false}, {hangul, false}}
	boldFaces    = []face{{sansBold, false}, {chinese, true}, {japanese, true}, {hangul, true}}
)

// Standard reports whether r prints in the standard Helvetica fonts, which cover Latin-1.
func Standard(r rune) bool { return r <= unicode.MaxLatin1 }

// Lookup is the embedded font and glyph that draw r, in the first font of the fallback order
// that has it: Noto Sans (Latin Extended, Greek, Cyrillic), then Noto Sans SC (Chinese and
// Japanese), then the Noto Sans JP supplement (Japanese kanji Noto Sans SC lacks, such as the
// 𠮷 of the surname 𠮷田), then Noto Sans KR (Hangul). ok is false when none has r. A later
// font is only loaded when an earlier one lacks the character.
func Lookup(r rune, bold bool) (f *Font, g uint16, fakeBold, ok bool) {
	faces := regularFaces
	if bold {
		faces = boldFaces
	}
	for _, fc := range faces {
		font := fc.font()
		if g, ok := font.Glyph(r); ok {
			return font, g, fc.fakeBold, true
		}
	}
	return nil, 0, false, false
}

// Run is a stretch of text drawn in one font. Font is nil for text in the standard font;
// Text then holds it. Otherwise Glyphs holds the glyph ids, Runes the character each glyph
// draws, and Source the text each glyph stands for. Source[i] is string(Runes[i]) except
// where a letter and its combining accents were composed into one character: Source then
// keeps the letter and accents as written, so copied or searched text reads as written.
type Run struct {
	Font     *Font
	FakeBold bool
	Text     string
	Glyphs   []uint16
	Runes    []rune
	Source   []string
}

// Split breaks s into runs: Latin-1 text stays in the standard font, every other character
// comes from Lookup, and a character no font has becomes "?" in the standard font. Text is
// taken one cluster at a time (see ClusterEnd). A cluster that composes into one character
// prints as that character from the embedded fonts: a letter and its combining accents
// (decomposed Vietnamese ằ, or e plus an acute accent), so the accents sit where they
// belong, and conjoining Hangul jamo (ᄀ plus ᅡ), which print as the one syllable 가.
// ponytail: ceiling: one glyph per character, left to right, with no shaping, bidi or mark
// positioning, so Arabic, Hebrew, Devanagari and other scripts that need them print as "?",
// and combining accents that compose into no single character sit at their default offset.
// Upgrade path: a shaping and bidi pass with fonts for those scripts. Trigger: a firm or
// client name in one of those scripts.
func Split(s string, bold bool) []Run {
	var runs []Run
	// The standard-font run being built is kept in a builder and added once it ends, so
	// splitting stays linear in the length of s.
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			runs = append(runs, Run{Text: text.String()})
			text.Reset()
		}
	}
	glyph := func(f *Font, g uint16, fake bool, r rune, src string) {
		flush()
		if n := len(runs); n > 0 && runs[n-1].Font == f && runs[n-1].FakeBold == fake {
			runs[n-1].Glyphs = append(runs[n-1].Glyphs, g)
			runs[n-1].Runes = append(runs[n-1].Runes, r)
			runs[n-1].Source = append(runs[n-1].Source, src)
			return
		}
		runs = append(runs, Run{Font: f, FakeBold: fake, Glyphs: []uint16{g}, Runes: []rune{r}, Source: []string{src}})
	}
	add := func(r rune) {
		if Standard(r) {
			text.WriteRune(r)
			return
		}
		f, g, fake, ok := Lookup(r, bold)
		if !ok {
			text.WriteByte('?')
			return
		}
		glyph(f, g, fake, r, string(r))
	}
	for i := 0; i < len(s); {
		j := ClusterEnd(s, i)
		src := s[i:j]
		i = j
		// A variation selector asks for a glyph variant, such as a Japanese name's form of
		// 葛, that the shipped fonts don't have, so the character prints in its usual form
		// while copied or searched text keeps the selector as written. A selector with no
		// character before it prints nothing.
		base := strings.TrimRightFunc(src, selector)
		if base == "" {
			continue
		}
		if r, n := utf8.DecodeRuneInString(base); n == len(base) {
			if base != src && !Standard(r) {
				if f, g, fake, ok := Lookup(r, bold); ok {
					glyph(f, g, fake, r, src)
					continue
				}
			}
			add(r)
			continue
		}
		if c := []rune(norm.NFC.String(base)); len(c) == 1 {
			if f, g, fake, ok := Lookup(c[0], bold); ok {
				glyph(f, g, fake, c[0], src)
				continue
			}
		}
		// A cluster that doesn't compose prints one character at a time. The whole cluster
		// is done here, so each run of accents is scanned and normalized once, not again
		// from each accent in it.
		for _, r := range base {
			add(r)
		}
	}
	flush()
	return runs
}

// ClusterEnd is the byte offset just past the cluster that starts at byte i of s: the text
// Split draws as one character when it composes into one. A cluster is one character and
// everything after it that Unicode normalization can combine with it: combining accents
// and other marks, and the vowel and final jamo that follow a leading Hangul jamo or
// syllable. Measuring and wrapping go by the same clusters, so a line never breaks inside
// one. Variation selectors after it belong to it too. A byte that isn't valid UTF-8 is a
// cluster by itself.
func ClusterEnd(s string, i int) int {
	j := i + norm.NFC.NextBoundaryInString(s[i:], true)
	for j < len(s) {
		r, n := utf8.DecodeRuneInString(s[j:])
		if !selector(r) {
			break
		}
		j += n
	}
	return j
}

// selector reports whether r is a variation selector, which picks a variant of the
// character before it and belongs to that character's cluster.
func selector(r rune) bool {
	return unicode.Is(unicode.Variation_Selector, r)
}

// Width is the printed width of a run's glyphs in 1/1000 em. Standard-font runs measure 0;
// the caller measures them with its own metrics.
func (r Run) Width() int {
	var w int
	for _, g := range r.Glyphs {
		w += r.Font.Width(g)
	}
	return w
}

// Set records the embedded fonts and characters one PDF draws, and writes their PDF objects.
// Each character gets its own code in its font, numbered from 1 in the order the document
// first draws it, and the font's CIDToGIDMap points each code at its glyph. Two characters
// that share a glyph (a CJK compatibility ideograph and its unified twin) so keep separate
// codes, and copying or searching the PDF gives back the character that was written.
type Set struct {
	uses []*use
}

type use struct {
	font  *Font
	codes map[string]uint16
	texts []string // texts[c-1] is the text code c stands for
	gids  []uint16 // gids[c-1] is the glyph of code c
}

// EncodedRun is a contiguous run of two-byte codes in one PDF font resource.
type EncodedRun struct{ Resource, Codes string }

// Use records characters, splitting the run whenever the resource changes.
// Identity-H has a two-byte code space; reserve zero for .notdef and never
// assign a code outside 1..65535. Reuse existing codes even in full resources.
func (s *Set) Use(r Run) []EncodedRun {
	const maxCodes = 65535
	var out []EncodedRun
	var b strings.Builder
	current := -1
	flush := func() {
		if current < 0 {
			return
		}
		b.WriteByte('>')
		out = append(out, EncodedRun{fmt.Sprintf("E%d", current+1), b.String()})
		b.Reset()
	}
	for j, g := range r.Glyphs {
		src := string(r.Runes[j])
		if j < len(r.Source) {
			src = r.Source[j]
		}
		index, available := -1, -1
		var code uint16
		for i, u := range s.uses {
			if u.font != r.Font {
				continue
			}
			if c, ok := u.codes[src]; ok {
				index, code = i, c
				break
			}
			if len(u.texts) < maxCodes {
				available = i
			}
		}
		if index < 0 {
			index = available
			if index < 0 {
				index = len(s.uses)
				s.uses = append(s.uses, &use{font: r.Font, codes: map[string]uint16{}})
			}
			u := s.uses[index]
			u.texts = append(u.texts, src)
			u.gids = append(u.gids, g)
			code = uint16(len(u.texts))
			u.codes[src] = code
		}
		if index != current {
			flush()
			current = index
			b.WriteByte('<')
		}
		fmt.Fprintf(&b, "%04X", code)
	}
	flush()
	return out
}

// Object is one PDF object: a dictionary or other value, or a stream when Stream is set (Dict
// then holds the stream dictionary's entries without /Length).
type Object struct {
	Dict   string
	Stream []byte
}

// objectKinds are the objects Objects writes for each font, in order.
var objectKinds = [...]string{"Type0", "CIDFontType2", "FontDescriptor", "FontFile2", "ToUnicode", "CIDToGIDMap"}

// ObjectsPerFont is how many objects Objects writes for each font.
const ObjectsPerFont = len(objectKinds)

// Objects returns the PDF objects of every font the set used, numbered from first, and the
// font resource entries that name them (e.g. "/E1 12 0 R"). Each font is a Type 0 font, its
// CIDFontType2 descendant with widths, a font descriptor, the subset font file, a
// ToUnicode map and the CIDToGIDMap, in that order.
func (s *Set) Objects(first int) ([]Object, string, error) {
	var objs []Object
	var res []string
	for i, u := range s.uses {
		n := first + ObjectsPerFont*i
		f := u.font
		used := map[uint16]bool{}
		gids := make([]uint16, 0, len(u.gids))
		for _, g := range u.gids {
			if !used[g] {
				used[g] = true
				gids = append(gids, g)
			}
		}
		sort.Slice(gids, func(a, b int) bool { return gids[a] < gids[b] })
		name := tag(f.Name, gids) + "+" + f.Name
		var w strings.Builder
		w.WriteString("1 [")
		// cidMap is the CIDToGIDMap: two bytes per code, code 0 to .notdef.
		cidMap := make([]byte, 2, 2+2*len(u.gids))
		for c, g := range u.gids {
			if c > 0 {
				w.WriteByte(' ')
			}
			fmt.Fprintf(&w, "%d", f.Width(g))
			cidMap = append(cidMap, byte(g>>8), byte(g))
		}
		w.WriteString("]")
		sub := f.Subset(used)
		file, err := deflate(sub)
		if err != nil {
			return nil, "", err
		}
		cidMapZ, err := deflate(cidMap)
		if err != nil {
			return nil, "", err
		}
		flags, stem := flagNonsymbolic, 80
		if !standardLatin(u.texts) {
			flags = flagSymbolic
		}
		if f.bold {
			flags, stem = flags|flagForceBold, 140
		}
		objs = append(objs,
			Object{Dict: fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /%s /Encoding /Identity-H /DescendantFonts [%d 0 R] /ToUnicode %d 0 R >>",
				name, n+1, n+4)},
			Object{Dict: fmt.Sprintf("<< /Type /Font /Subtype /CIDFontType2 /BaseFont /%s /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /FontDescriptor %d 0 R /CIDToGIDMap %d 0 R /DW 1000 /W [%s] >>",
				name, n+2, n+5, w.String())},
			Object{Dict: fmt.Sprintf("<< /Type /FontDescriptor /FontName /%s /Flags %d /FontBBox [%d %d %d %d] /ItalicAngle 0 /Ascent %d /Descent %d /CapHeight %d /StemV %d /FontFile2 %d 0 R >>",
				name, flags, f.bbox[0], f.bbox[1], f.bbox[2], f.bbox[3], f.ascent, f.descent, f.capHeight, stem, n+3)},
			Object{Dict: fmt.Sprintf("/Filter /FlateDecode /Length1 %d", len(sub)), Stream: file},
			Object{Dict: "", Stream: toUnicode(u.texts)},
			Object{Dict: "/Filter /FlateDecode", Stream: cidMapZ},
		)
		res = append(res, fmt.Sprintf("/E%d %d 0 R", i+1, n))
	}
	return objs, strings.Join(res, " "), nil
}

// Font descriptor flags (PDF 32000-1, table 123).
const (
	flagSymbolic    = 1 << 2
	flagNonsymbolic = 1 << 5
	flagForceBold   = 1 << 18
)

// standardExtras are the characters of the Adobe Standard Latin character set beyond
// Latin-1.
const standardExtras = "ŒœŠšŽžŸƒıŁłˆˇ˘˙˚˛˜˝–—‘’‚“”„†‡•…‰‹›⁄€™ﬁﬂ−"

// standardLatin reports whether every character of texts is in the Adobe Standard Latin
// character set, which a font descriptor marks Nonsymbolic. Any other subset, such as one
// with Greek, Cyrillic or CJK glyphs, is Symbolic.
func standardLatin(texts []string) bool {
	for _, t := range texts {
		for _, r := range t {
			latin1 := r >= ' ' && r <= 'ÿ' && !unicode.IsControl(r)
			if !latin1 && !strings.ContainsRune(standardExtras, r) {
				return false
			}
		}
	}
	return true
}

// tag is the six capital letters that mark a subset font's name, taken from a hash of the
// font and its glyphs so the same subset always gets the same tag.
func tag(name string, gids []uint16) string {
	h := sha256.New()
	h.Write([]byte(name))
	for _, g := range gids {
		h.Write([]byte{byte(g >> 8), byte(g)})
	}
	sum := h.Sum(nil)
	b := make([]byte, 6)
	for i := range b {
		b[i] = 'A' + sum[i]%26
	}
	return string(b)
}

// deflate is data compressed for a /FlateDecode stream.
func deflate(data []byte) ([]byte, error) {
	var b bytes.Buffer
	zw := zlib.NewWriter(&b)
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// toUnicode is the CMap that maps each code back to its text, so text copied or searched
// in the PDF reads as written. texts[c-1] is the text of code c: one character, or a
// letter and its accents as written when they were composed into one glyph.
func toUnicode(texts []string) []byte {
	var b bytes.Buffer
	b.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n" +
		"/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n" +
		"/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n" +
		"1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	for start := 0; start < len(texts); start += 100 {
		end := min(start+100, len(texts))
		fmt.Fprintf(&b, "%d beginbfchar\n", end-start)
		for c := start; c < end; c++ {
			fmt.Fprintf(&b, "<%04X> <", c+1)
			for _, u := range utf16.Encode([]rune(texts[c])) {
				fmt.Fprintf(&b, "%04X", u)
			}
			b.WriteString(">\n")
		}
		b.WriteString("endbfchar\n")
	}
	b.WriteString("endcmap\nCMapName currentdict /CIDResource defineresource pop\nend\nend\n")
	return b.Bytes()
}
