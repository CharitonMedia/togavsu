package pdffont

import (
	"bytes"
	"compress/zlib"
	"io"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Every embedded font parses and covers its scripts.
func TestFontsCoverScripts(t *testing.T) {
	for _, tc := range []struct {
		r    rune
		bold bool
		font string
		fake bool
	}{
		{'Ł', false, "NotoSans-Regular", false},
		{'α', false, "NotoSans-Regular", false},
		{'Ж', true, "NotoSans-Bold", false},
		{'€', false, "NotoSans-Regular", false},
		{'王', false, "NotoSansSC-Regular", false},
		{'王', true, "NotoSansSC-Regular", true},
		{'の', false, "NotoSansSC-Regular", false},
		{'\U00020BB7', false, "NotoSansJP-Regular", false}, // 𠮷, as in the surname 𠮷田
		{'\U00020BB7', true, "NotoSansJP-Regular", true},
		{'田', false, "NotoSansSC-Regular", false},
		{'김', false, "NotoSansKR-Regular", false},
		{'김', true, "NotoSansKR-Regular", true},
	} {
		f, g, fake, ok := Lookup(tc.r, tc.bold)
		if !ok || f.Name != tc.font || fake != tc.fake || g == 0 || f.Width(g) <= 0 {
			t.Fatalf("%q bold=%v: font %v glyph %d fake %v ok %v", tc.r, tc.bold, f, g, fake, ok)
		}
	}
	if _, _, _, ok := Lookup('\U0001F600', false); ok {
		t.Fatal("an emoji should have no glyph")
	}
}

// Split keeps Latin-1 in the standard font, groups each embedded font's glyphs, and turns a
// character no font has into "?".
func TestSplit(t *testing.T) {
	runs := Split("José Παπα王小\U0001F600!", false)
	if len(runs) != 4 || runs[0].Text != "José " || runs[1].Font.Name != "NotoSans-Regular" || len(runs[1].Glyphs) != 4 ||
		runs[2].Font.Name != "NotoSansSC-Regular" || string(runs[2].Runes) != "王小" || runs[3].Text != "?!" {
		t.Fatalf("runs: %+v", runs)
	}
}

// A subset keeps glyph ids, keeps the outlines it uses and empties the rest, and parses
// as a TrueType font again.
func TestSubset(t *testing.T) {
	f := chinese()
	g, _ := f.Glyph('王')
	other, _ := f.Glyph('明')
	sub := f.Subset(map[uint16]bool{g: true})
	if len(sub) > len(f.tables["glyf"])/10 {
		t.Fatalf("subset is %d bytes; the outlines alone are %d", len(sub), len(f.tables["glyf"]))
	}
	back, err := parseNoCmap(sub)
	if err != nil {
		t.Fatal(err)
	}
	if back.numGlyphs != f.numGlyphs || !bytes.Equal(back.glyph(g), f.glyph(g)) || len(back.glyph(other)) != 0 || len(back.glyph(0)) == 0 {
		t.Fatal("subset lost the used glyph, kept an unused one, or dropped .notdef")
	}
	if checksum(sub) != 0xB1B0AFBA {
		t.Fatalf("whole-file checksum %#x", checksum(sub))
	}
}

// parseNoCmap reads a subset, which has no cmap table.
func parseNoCmap(b []byte) (*Font, error) {
	f := &Font{tables: map[string][]byte{}}
	n, _ := u16(b, 4)
	for i := 0; i < n; i++ {
		rec := 12 + 16*i
		off, _ := u32(b, rec+8)
		l, _ := u32(b, rec+12)
		f.tables[string(b[rec:rec+4])] = b[off : off+l]
	}
	f.numGlyphs, _ = u16(f.tables["maxp"], 4)
	long, _ := i16(f.tables["head"], 50)
	return f, f.readLoca(long == 1)
}

// Objects writes a Type 0 font per embedded font with its widths, descriptor, font file, a
// ToUnicode map that reads each code back as its character, including characters outside
// the Basic Multilingual Plane, and a CIDToGIDMap from codes to glyphs.
func TestObjects(t *testing.T) {
	var s Set
	if res, codes := singleUse(t, &s, Split("Ωμέγα", false)[0]); res != "E1" || codes != "<00010002000300040005>" {
		t.Fatalf("first font is %s %s", res, codes)
	}
	if res, codes := singleUse(t, &s, Split("王", true)[0]); res != "E2" || codes != "<0001>" {
		t.Fatalf("second font is %s %s", res, codes)
	}
	if res, codes := singleUse(t, &s, Split("αΩ", false)[0]); res != "E1" || codes != "<00050001>" {
		t.Fatalf("same font again is %s %s", res, codes)
	}
	objs, res, err := s.Objects(20)
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2*ObjectsPerFont || res != "/E1 20 0 R /E2 26 0 R" {
		t.Fatalf("%d objects, resources %q", len(objs), res)
	}
	if !strings.Contains(objs[0].Dict, "/DescendantFonts [21 0 R] /ToUnicode 24 0 R") || !strings.Contains(objs[2].Dict, "/FontFile2 23 0 R") ||
		!strings.Contains(objs[1].Dict, "/CIDToGIDMap 25 0 R") || !strings.Contains(objs[1].Dict, "/W [1 [") ||
		objs[3].Stream == nil || !strings.Contains(objs[3].Dict, "/FlateDecode") {
		t.Fatalf("font objects: %+v", objs[:3])
	}
	if want := "<0001> <03A9>"; !strings.Contains(string(objs[4].Stream), want) {
		t.Fatalf("ToUnicode lacks %s:\n%s", want, objs[4].Stream)
	}
	g, _ := sansRegular().Glyph('Ω')
	if m := inflate(t, objs[5].Stream); len(m) != 2*6 || m[0] != 0 || m[1] != 0 || uint16(m[2])<<8|uint16(m[3]) != g {
		t.Fatalf("CIDToGIDMap % X; Ω is glyph %d", m, g)
	}
	if !strings.HasPrefix(objs[6].Dict, "<< /Type /Font /Subtype /Type0 /BaseFont /") || !strings.Contains(objs[6].Dict, "+NotoSansSC-Regular") {
		t.Fatalf("second font: %s", objs[6].Dict)
	}
	tu := toUnicode([]string{"\U00020000"})
	if !bytes.Contains(tu, []byte("<0001> <D840DC00>")) {
		t.Fatalf("surrogate pair: %s", tu)
	}
}

// Two characters that share a glyph keep separate codes, so each reads back as written.
func TestSharedGlyphKeepsBothCharacters(t *testing.T) {
	a, _ := chinese().Glyph('\u96F7')
	b, _ := chinese().Glyph('\uF949')
	if a == 0 || a != b {
		t.Skipf("the font gives U+96F7 glyph %d and U+F949 glyph %d", a, b)
	}
	var s Set
	if _, codes := singleUse(t, &s, Split("\u96F7\uF949\u96F7", false)[0]); codes != "<000100020001>" {
		t.Fatalf("codes %s", codes)
	}
	objs, _, err := s.Objects(1)
	if err != nil {
		t.Fatal(err)
	}
	if tu := string(objs[4].Stream); !strings.Contains(tu, "<0001> <96F7>") || !strings.Contains(tu, "<0002> <F949>") {
		t.Fatalf("ToUnicode:\n%s", tu)
	}
	if m := inflate(t, objs[5].Stream); len(m) != 6 || m[2] != m[4] || m[3] != m[5] {
		t.Fatalf("CIDToGIDMap % X", m)
	}
}

func inflate(t *testing.T, z []byte) []byte {
	t.Helper()
	r, err := zlib.NewReader(bytes.NewReader(z))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A letter and its combining accents that compose into one character print as that
// character's glyph, the same glyph the precomposed form prints, so the accents sit where
// they belong. Copying the PDF gives back each form as it was written.
func TestComposedAccents(t *testing.T) {
	const pre, dec = "ằ", "ằ" // ằ, and a with breve and grave
	want, ok := sansRegular().Glyph('ằ')
	if !ok {
		t.Fatal("Noto Sans lacks ằ")
	}
	for _, s := range []string{pre, dec} {
		runs := Split(s, false)
		if len(runs) != 1 || runs[0].Font == nil || len(runs[0].Glyphs) != 1 || runs[0].Glyphs[0] != want || runs[0].Source[0] != s {
			t.Fatalf("%+q: runs %+v; want one glyph %d", s, runs, want)
		}
	}
	// e plus an acute accent composes to é, which the embedded font prints so the copied
	// text keeps the two characters; a mark that composes with nothing stays as it was.
	runs := Split("Née x́", false)
	if len(runs) != 4 || runs[0].Text != "N" || runs[1].Font == nil || runs[1].Source[0] != "é" ||
		runs[2].Text != "e x" || runs[3].Font == nil || runs[3].Runes[0] != '́' {
		t.Fatalf("runs %+v", runs)
	}
	var s Set
	for _, r := range Split(pre+dec, false) {
		if r.Font != nil {
			if _, codes := singleUse(t, &s, r); codes != "<00010002>" {
				t.Fatalf("codes %s", codes)
			}
		}
	}
	objs, _, err := s.Objects(1)
	if err != nil {
		t.Fatal(err)
	}
	if tu := string(objs[4].Stream); !strings.Contains(tu, "<0001> <1EB1>") || !strings.Contains(tu, "<0002> <006103060300>") {
		t.Fatalf("ToUnicode:\n%s", tu)
	}
}

// Splitting a long Latin-1 string builds each run once, so its allocations do not grow with
// the length of the text.
func TestSplitLatin1Linear(t *testing.T) {
	s := strings.Repeat("Conference with client. ", 2000)
	allocs := testing.AllocsPerRun(5, func() {
		runs := Split(s, false)
		if len(runs) != 1 || runs[0].Text != s {
			t.Fatalf("got %d runs", len(runs))
		}
	})
	if allocs > 40 {
		t.Fatalf("Split made %.0f allocations for one %d-byte run", allocs, len(s))
	}
}

// A letter followed by a long run of accents that don't compose into one character is split
// in one pass over the run. Normalizing the rest of the run again from each accent would
// copy it once per accent, so the bytes allocated would grow with the square of its length.
func TestSplitAccentRunLinear(t *testing.T) {
	const n = 4000
	s := "e" + strings.Repeat("́", n)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	runs := Split(s, false)
	runtime.ReadMemStats(&after)
	var got strings.Builder
	for _, r := range runs {
		if r.Font == nil {
			got.WriteString(r.Text)
			continue
		}
		for _, src := range r.Source {
			got.WriteString(src)
		}
	}
	if got.String() != s {
		t.Fatalf("split lost text: %d bytes back of %d", got.Len(), len(s))
	}
	if bytes := after.TotalAlloc - before.TotalAlloc; bytes > 4<<20 {
		t.Fatalf("Split allocated %d bytes for a %d-byte accent run", bytes, len(s))
	}
}

// Conjoining Hangul jamo print as the syllable they spell, one glyph, the same glyph the
// precomposed syllable prints, in regular and bold. Copying the PDF gives back the jamo as
// written.
func TestHangulJamoCompose(t *testing.T) {
	for _, tc := range []struct{ jamo, syllable string }{
		{"가", "가"},  // ᄀ ᅡ
		{"각", "각"}, // ᄀ ᅡ ᆨ
		{"각", "각"},  // 가 ᆨ
	} {
		for _, bold := range []bool{false, true} {
			want, g, fake, ok := Lookup([]rune(tc.syllable)[0], bold)
			if !ok {
				t.Fatalf("no font has %s", tc.syllable)
			}
			runs := Split("Kim "+tc.jamo+"!", bold)
			if len(runs) != 3 || runs[0].Text != "Kim " || runs[2].Text != "!" {
				t.Fatalf("%+q bold=%v: runs %+v", tc.jamo, bold, runs)
			}
			r := runs[1]
			if r.Font != want || r.FakeBold != fake || len(r.Glyphs) != 1 || r.Glyphs[0] != g ||
				string(r.Runes) != tc.syllable || len(r.Source) != 1 || r.Source[0] != tc.jamo {
				t.Fatalf("%+q bold=%v: run %+v; want one glyph %d for %s", tc.jamo, bold, r, g, tc.syllable)
			}
			if pre := Split(tc.syllable, bold); len(pre) != 1 || pre[0].Width() != r.Width() {
				t.Fatalf("%+q bold=%v: width %d, precomposed %+v", tc.jamo, bold, r.Width(), pre)
			}
		}
	}
	var s Set
	if _, codes := singleUse(t, &s, Split("가", false)[0]); codes != "<0001>" {
		t.Fatalf("codes %s", codes)
	}
	objs, _, err := s.Objects(1)
	if err != nil {
		t.Fatal(err)
	}
	if tu := string(objs[4].Stream); !strings.Contains(tu, "<0001> <11001161>") {
		t.Fatalf("ToUnicode:\n%s", tu)
	}
}

// ClusterEnd keeps a letter with its accents and conjoining jamo together, and takes
// anything else one character at a time.
func TestClusterEnd(t *testing.T) {
	s := "ab" + "é" + "각" + "가" + "王" + "\xff" + "x"
	var got []string
	for i := 0; i < len(s); {
		j := ClusterEnd(s, i)
		got = append(got, s[i:j])
		i = j
	}
	want := []string{"a", "b", "é", "각", "가", "王", "\xff", "x"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("clusters %+q, want %+q", got, want)
	}
	if ClusterEnd(s, len(s)) != len(s) {
		t.Fatal("ClusterEnd past the end")
	}
}

// A subset of Standard Latin glyphs is Nonsymbolic; any other subset is Symbolic.
func TestDescriptorFlags(t *testing.T) {
	for _, c := range []struct {
		texts []string
		want  bool
	}{
		{[]string{"Ł", "é", "€", "—"}, true},
		{[]string{"Ł", "Ω"}, false},
		{[]string{"李"}, false},
		{[]string{"Ж"}, false},
	} {
		if got := standardLatin(c.texts); got != c.want {
			t.Errorf("standardLatin(%q) = %v, want %v", c.texts, got, c.want)
		}
	}
}

// A variation selector stays with the character before it: the character prints in its
// usual form, copied text keeps the selector, and nothing prints as "?".
func TestSplitKeepsVariationSelectors(t *testing.T) {
	for _, s := range []string{"葛\U000E0100田", "葛︀", "︀葛", "©︎", "é\U000E0100"} {
		var src string
		for _, r := range Split(s, false) {
			if strings.Contains(r.Text, "?") {
				t.Errorf("%q prints a ? in %q", s, r.Text)
			}
			src += r.Text + strings.Join(r.Source, "")
		}
		if want := strings.TrimLeft(s, "︀"); !strings.HasPrefix(s, "©") && src != want {
			t.Errorf("%q reads back as %q; want %q", s, src, want)
		}
	}
	if ClusterEnd("葛\U000E0100田", 0) != len("葛\U000E0100") {
		t.Error("the selector is not in the cluster of the character before it")
	}
}

func singleUse(t *testing.T, s *Set, r Run) (string, string) {
	t.Helper()
	runs := s.Use(r)
	if len(runs) != 1 {
		t.Fatalf("expected one font resource, got %d", len(runs))
	}
	return runs[0].Resource, runs[0].Codes
}

func TestIdentityHCodeSpaceOverflow(t *testing.T) {
	f := chinese()
	g, ok := f.Glyph('王')
	if !ok {
		t.Fatal("missing glyph")
	}
	// Different source sequences sharing a glyph still need distinct codes.
	var r Run
	r.Font = f
	selector := func(i int) rune {
		if i < 16 {
			return rune(0xFE00 + i)
		}
		return rune(0xE0100 + i - 16)
	}
	for i := 0; i < 65536; i++ {
		r.Glyphs = append(r.Glyphs, g)
		r.Runes = append(r.Runes, '王')
		r.Source = append(r.Source, "王"+string(selector(i/256))+string(selector(i%256)))
	}
	var s Set
	out := s.Use(r)
	if len(out) != 2 || out[0].Resource != "E1" || out[1] != (EncodedRun{"E2", "<0001>"}) || len(out[0].Codes) != 65535*4+2 || !strings.HasSuffix(out[0].Codes, "FFFEFFFF>") {
		t.Fatalf("bad code-space split: %d runs", len(out))
	}
	if len(s.uses[0].texts) != 65535 || len(s.uses[1].texts) != 1 {
		t.Fatal("overflowed mapping")
	}
	again := s.Use(Run{Font: f, Glyphs: []uint16{g, g, g}, Runes: []rune{'王', '王', '王'}, Source: []string{r.Source[0], r.Source[65535], r.Source[1]}})
	want := []EncodedRun{{"E1", "<0001>"}, {"E2", "<0001>"}, {"E1", "<0002>"}}
	if !slices.Equal(again, want) {
		t.Fatalf("reused mappings: %v", again)
	}
	objs, res, err := s.Objects(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 12 || res != "/E1 1 0 R /E2 7 0 R" {
		t.Fatalf("resource objects %d %s", len(objs), res)
	}
	if strings.Contains(string(objs[4].Stream), "<10000>") || !strings.Contains(string(objs[4].Stream), "<FFFF> ") || !strings.Contains(string(objs[10].Stream), "<0001> ") {
		t.Fatal("invalid ToUnicode codespace")
	}
	if len(inflate(t, objs[5].Stream)) != 2*65536 || len(inflate(t, objs[11].Stream)) != 4 {
		t.Fatal("invalid CIDToGIDMap size")
	}
}
