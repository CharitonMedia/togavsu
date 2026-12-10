package pdffont

import (
	"bytes"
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
	if h := runs[2].Hex(); len(h) != 2+8 || h[0] != '<' {
		t.Fatalf("hex %q", h)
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

// Objects writes a Type 0 font per embedded font with its widths, descriptor, font file and
// a ToUnicode map that reads each glyph back as its character, including characters outside
// the Basic Multilingual Plane.
func TestObjects(t *testing.T) {
	var s Set
	if res := s.Use(Split("Ωμέγα", false)[0]); res != "E1" {
		t.Fatalf("first font is %s", res)
	}
	if res := s.Use(Split("王", true)[0]); res != "E2" {
		t.Fatalf("second font is %s", res)
	}
	if res := s.Use(Split("α", false)[0]); res != "E1" {
		t.Fatalf("same font again is %s", res)
	}
	objs, res, err := s.Objects(20)
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2*ObjectsPerFont || res != "/E1 20 0 R /E2 25 0 R" {
		t.Fatalf("%d objects, resources %q", len(objs), res)
	}
	if !strings.Contains(objs[0].Dict, "/DescendantFonts [21 0 R] /ToUnicode 24 0 R") || !strings.Contains(objs[2].Dict, "/FontFile2 23 0 R") ||
		!strings.Contains(objs[1].Dict, "/W [") || objs[3].Stream == nil || !strings.Contains(objs[3].Dict, "/FlateDecode") {
		t.Fatalf("font objects: %+v", objs[:3])
	}
	g, _ := sansRegular().Glyph('Ω')
	if want := "<" + hex4(g) + "> <03A9>"; !strings.Contains(string(objs[4].Stream), want) {
		t.Fatalf("ToUnicode lacks %s:\n%s", want, objs[4].Stream)
	}
	if !strings.HasPrefix(objs[5].Dict, "<< /Type /Font /Subtype /Type0 /BaseFont /") || !strings.Contains(objs[5].Dict, "+NotoSansSC-Regular") {
		t.Fatalf("second font: %s", objs[5].Dict)
	}
	tu := toUnicode([]uint16{7}, map[uint16]rune{7: '\U00020000'})
	if !bytes.Contains(tu, []byte("<0007> <D840DC00>")) {
		t.Fatalf("surrogate pair: %s", tu)
	}
}

func hex4(g uint16) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{digits[g>>12], digits[g>>8&15], digits[g>>4&15], digits[g&15]})
}
