// Package pdffont embeds Unicode TrueType fonts in generated PDFs. Togavsu's PDF writers
// print Latin-1 text in the standard Helvetica fonts, which every reader has. Text outside
// Latin-1 (Greek, Cyrillic, Latin Extended, Chinese, Japanese, Korean and the like) comes
// from the Noto fonts in fonts/, embedded as subset Type 0 fonts with Identity-H encoding
// and a ToUnicode map, so the PDF prints the right letters and copies and searches as text.
package pdffont

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
)

// Font is a parsed TrueType font: the tables a PDF needs, the character map and the
// advance width of every glyph.
type Font struct {
	Name       string // PostScript name, used as the PDF BaseFont after the subset tag
	unitsPerEm int
	numGlyphs  int
	tables     map[string][]byte
	loca       []uint32
	cmap       map[rune]uint16
	advance    []uint16
	bbox       [4]int
	ascent     int
	descent    int
	capHeight  int
	bold       bool
}

var errFont = errors.New("pdffont: malformed font")

func u16(b []byte, off int) (int, error) {
	if off < 0 || off+2 > len(b) {
		return 0, errFont
	}
	return int(binary.BigEndian.Uint16(b[off:])), nil
}

func i16(b []byte, off int) (int, error) {
	v, err := u16(b, off)
	return int(int16(v)), err
}

func u32(b []byte, off int) (uint32, error) {
	if off < 0 || off+4 > len(b) {
		return 0, errFont
	}
	return binary.BigEndian.Uint32(b[off:]), nil
}

// parse reads a TrueType (glyf outline) font.
func parse(name string, data []byte, bold bool) (*Font, error) {
	f := &Font{Name: name, tables: map[string][]byte{}, bold: bold}
	if v, err := u32(data, 0); err != nil || (v != 0x00010000 && v != 0x74727565) {
		return nil, fmt.Errorf("pdffont: %s is not a TrueType font", name)
	}
	n, err := u16(data, 4)
	if err != nil {
		return nil, err
	}
	for i := 0; i < n; i++ {
		rec := 12 + 16*i
		if rec+16 > len(data) {
			return nil, errFont
		}
		tag := string(data[rec : rec+4])
		off, _ := u32(data, rec+8)
		length, _ := u32(data, rec+12)
		if uint64(off)+uint64(length) > uint64(len(data)) {
			return nil, errFont
		}
		f.tables[tag] = data[off : off+length]
	}
	for _, t := range []string{"head", "hhea", "maxp", "hmtx", "loca", "glyf", "cmap"} {
		if f.tables[t] == nil {
			return nil, fmt.Errorf("pdffont: %s has no %s table", name, t)
		}
	}
	head, hhea := f.tables["head"], f.tables["hhea"]
	if f.unitsPerEm, err = u16(head, 18); err != nil || f.unitsPerEm == 0 {
		return nil, errFont
	}
	for i := range f.bbox {
		if f.bbox[i], err = i16(head, 36+2*i); err != nil {
			return nil, err
		}
		f.bbox[i] = f.scale(f.bbox[i])
	}
	longLoca, err := i16(head, 50)
	if err != nil {
		return nil, err
	}
	if f.numGlyphs, err = u16(f.tables["maxp"], 4); err != nil || f.numGlyphs == 0 {
		return nil, errFont
	}
	asc, err := i16(hhea, 4)
	if err != nil {
		return nil, err
	}
	desc, err := i16(hhea, 6)
	if err != nil {
		return nil, err
	}
	f.ascent, f.descent, f.capHeight = f.scale(asc), f.scale(desc), f.scale(asc)
	if os2 := f.tables["OS/2"]; len(os2) >= 90 {
		if ver, _ := u16(os2, 0); ver >= 2 {
			if c, err := i16(os2, 88); err == nil && c > 0 {
				f.capHeight = f.scale(c)
			}
		}
	}
	if err := f.readLoca(longLoca == 1); err != nil {
		return nil, err
	}
	if err := f.readAdvances(); err != nil {
		return nil, err
	}
	if err := f.readCmap(); err != nil {
		return nil, err
	}
	return f, nil
}

// scale converts font units to 1/1000 em, the unit PDF font metrics use.
func (f *Font) scale(v int) int {
	if v < 0 {
		return -((-v*1000 + f.unitsPerEm/2) / f.unitsPerEm)
	}
	return (v*1000 + f.unitsPerEm/2) / f.unitsPerEm
}

func (f *Font) readLoca(long bool) error {
	loca := f.tables["loca"]
	f.loca = make([]uint32, f.numGlyphs+1)
	for i := range f.loca {
		if long {
			v, err := u32(loca, 4*i)
			if err != nil {
				return err
			}
			f.loca[i] = v
		} else {
			v, err := u16(loca, 2*i)
			if err != nil {
				return err
			}
			f.loca[i] = uint32(v) * 2
		}
		if f.loca[i] > uint32(len(f.tables["glyf"])) || (i > 0 && f.loca[i] < f.loca[i-1]) {
			return errFont
		}
	}
	return nil
}

func (f *Font) readAdvances() error {
	metrics, err := u16(f.tables["hhea"], 34)
	if err != nil || metrics == 0 || metrics > f.numGlyphs {
		return errFont
	}
	hmtx := f.tables["hmtx"]
	f.advance = make([]uint16, f.numGlyphs)
	for g := range f.advance {
		src := g
		if src >= metrics {
			src = metrics - 1
		}
		w, err := u16(hmtx, 4*src)
		if err != nil {
			return err
		}
		f.advance[g] = uint16(f.scale(w))
	}
	return nil
}

// readCmap reads the Unicode character map: format 12 when the font has one, otherwise
// format 4.
func (f *Font) readCmap() error {
	cm := f.tables["cmap"]
	n, err := u16(cm, 2)
	if err != nil {
		return err
	}
	best, bestFormat := -1, 0
	for i := 0; i < n; i++ {
		pid, _ := u16(cm, 4+8*i)
		eid, _ := u16(cm, 6+8*i)
		off, err := u32(cm, 8+8*i)
		if err != nil {
			return err
		}
		if !(pid == 0 || (pid == 3 && (eid == 1 || eid == 10))) {
			continue
		}
		format, err := u16(cm, int(off))
		if err != nil {
			return err
		}
		if (format == 12 && bestFormat != 12) || (format == 4 && bestFormat == 0) {
			best, bestFormat = int(off), format
		}
	}
	f.cmap = map[rune]uint16{}
	switch bestFormat {
	case 12:
		return f.cmap12(cm[best:])
	case 4:
		return f.cmap4(cm[best:])
	}
	return fmt.Errorf("pdffont: %s has no Unicode character map", f.Name)
}

func (f *Font) cmap12(t []byte) error {
	groups, err := u32(t, 12)
	if err != nil || uint64(groups)*12+16 > uint64(len(t)) {
		return errFont
	}
	for i := 0; i < int(groups); i++ {
		start, _ := u32(t, 16+12*i)
		end, _ := u32(t, 20+12*i)
		gid, _ := u32(t, 24+12*i)
		if end < start || end > 0x10FFFF {
			return errFont
		}
		for c := start; c <= end; c++ {
			if g := gid + c - start; g > 0 && g < uint32(f.numGlyphs) {
				f.cmap[rune(c)] = uint16(g)
			}
		}
	}
	return nil
}

func (f *Font) cmap4(t []byte) error {
	segX2, err := u16(t, 6)
	if err != nil {
		return err
	}
	ends, starts, deltas, ranges := 14, 16+segX2, 16+2*segX2, 16+3*segX2
	for s := 0; s < segX2/2; s++ {
		end, err := u16(t, ends+2*s)
		if err != nil {
			return err
		}
		start, _ := u16(t, starts+2*s)
		delta, _ := u16(t, deltas+2*s)
		ro, err := u16(t, ranges+2*s)
		if err != nil {
			return err
		}
		for c := start; c <= end && c != 0xFFFF; c++ {
			g := 0
			if ro == 0 {
				g = (c + delta) & 0xFFFF
			} else {
				v, err := u16(t, ranges+2*s+ro+2*(c-start))
				if err != nil {
					return err
				}
				if v != 0 {
					g = (v + delta) & 0xFFFF
				}
			}
			if g > 0 && g < f.numGlyphs {
				f.cmap[rune(c)] = uint16(g)
			}
		}
	}
	return nil
}

// Glyph is the glyph id the font draws r with; false when the font has no glyph for r.
func (f *Font) Glyph(r rune) (uint16, bool) {
	g, ok := f.cmap[r]
	return g, ok
}

// Width is the advance width of glyph g in 1/1000 em.
func (f *Font) Width(g uint16) int {
	if int(g) >= len(f.advance) {
		return 0
	}
	return int(f.advance[g])
}

func (f *Font) glyph(g uint16) []byte {
	return f.tables["glyf"][f.loca[g]:f.loca[g+1]]
}

// components adds the glyphs a composite glyph is built from to keep.
func (f *Font) components(g uint16, keep map[uint16]bool) {
	b := f.glyph(g)
	if n, err := i16(b, 0); err != nil || n >= 0 {
		return
	}
	off := 10
	for {
		flags, err := u16(b, off)
		if err != nil {
			return
		}
		c, err := u16(b, off+2)
		if err != nil || c >= f.numGlyphs {
			return
		}
		if !keep[uint16(c)] {
			keep[uint16(c)] = true
			f.components(uint16(c), keep)
		}
		off += 4
		if flags&0x0001 != 0 {
			off += 4
		} else {
			off += 2
		}
		switch {
		case flags&0x0008 != 0:
			off += 2
		case flags&0x0040 != 0:
			off += 4
		case flags&0x0080 != 0:
			off += 8
		}
		if flags&0x0020 == 0 {
			return
		}
	}
}

// Subset is a TrueType font with the same glyph ids as f in which every glyph outside used
// (and the glyphs composites in used are built from) is empty. Keeping the ids lets the PDF
// map character codes to glyphs with Identity.
func (f *Font) Subset(used map[uint16]bool) []byte {
	keep := map[uint16]bool{0: true}
	for g := range used {
		if int(g) < f.numGlyphs {
			keep[g] = true
			f.components(g, keep)
		}
	}
	var glyf []byte
	loca := make([]byte, 4*(f.numGlyphs+1))
	for g := 0; g < f.numGlyphs; g++ {
		binary.BigEndian.PutUint32(loca[4*g:], uint32(len(glyf)))
		if keep[uint16(g)] {
			glyf = append(glyf, f.glyph(uint16(g))...)
			for len(glyf)%4 != 0 {
				glyf = append(glyf, 0)
			}
		}
	}
	binary.BigEndian.PutUint32(loca[4*f.numGlyphs:], uint32(len(glyf)))
	head := append([]byte(nil), f.tables["head"]...)
	binary.BigEndian.PutUint32(head[8:], 0)  // checkSumAdjustment, set below
	binary.BigEndian.PutUint16(head[50:], 1) // long loca offsets
	tables := map[string][]byte{"head": head, "hhea": f.tables["hhea"], "maxp": f.tables["maxp"],
		"hmtx": f.tables["hmtx"], "loca": loca, "glyf": glyf}
	for _, t := range []string{"cvt ", "fpgm", "prep"} {
		if f.tables[t] != nil {
			tables[t] = f.tables[t]
		}
	}
	out := writeSfnt(tables)
	headOff := int(binary.BigEndian.Uint32(out[12+16*indexOf(sortedTags(tables), "head")+8:]))
	binary.BigEndian.PutUint32(out[headOff+8:], 0xB1B0AFBA-checksum(out))
	return out
}

func sortedTags(tables map[string][]byte) []string {
	tags := make([]string, 0, len(tables))
	for t := range tables {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	return tags
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

func checksum(b []byte) uint32 {
	var sum uint32
	for i := 0; i < len(b); i += 4 {
		var w [4]byte
		copy(w[:], b[i:])
		sum += binary.BigEndian.Uint32(w[:])
	}
	return sum
}

// writeSfnt lays out a TrueType file: the table directory sorted by tag, then each table
// padded to four bytes.
func writeSfnt(tables map[string][]byte) []byte {
	tags := sortedTags(tables)
	n := len(tags)
	pow, log := 1, 0
	for pow*2 <= n {
		pow, log = pow*2, log+1
	}
	out := make([]byte, 12+16*n)
	binary.BigEndian.PutUint32(out, 0x00010000)
	binary.BigEndian.PutUint16(out[4:], uint16(n))
	binary.BigEndian.PutUint16(out[6:], uint16(pow*16))
	binary.BigEndian.PutUint16(out[8:], uint16(log))
	binary.BigEndian.PutUint16(out[10:], uint16(n*16-pow*16))
	for i, t := range tags {
		data := tables[t]
		rec := out[12+16*i:]
		copy(rec, t)
		binary.BigEndian.PutUint32(rec[4:], checksum(data))
		binary.BigEndian.PutUint32(rec[8:], uint32(len(out)))
		binary.BigEndian.PutUint32(rec[12:], uint32(len(data)))
		out = append(out, data...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
	}
	return out
}
