package editor

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
)

// AC-041's Word check (docs/release/evidence/AC-041-word.md) ran Microsoft Word on one DOCX
// the browser editor saved. wordEvidenceDiff says whether a DOCX saved now is that same
// file, byte for byte, apart from what changes every time the editor saves:
//
//   - the DOS modified time and date of each entry, in its local header and in the
//     central directory;
//   - the created and modified dates inside docProps/core.xml, and so that part's CRC-32,
//     sizes and compressed bytes (in its local header, any data descriptor and its central
//     directory record), and the offsets of the entries after it, the central directory
//     and the end record. Once the dates are blanked, core.xml's text must be identical,
//     and each date must still be a W3CDTF UTC time.
//
// Everything else is compared as raw bytes: whatever precedes the first entry, every local
// header, every part's compressed data, every data descriptor or other bytes after a part,
// the physical order of the entries, every central directory record, anything between the
// central directory and the end record, and the end record with the archive comment. When
// the diff is empty, Word's verdict on the recorded file is its verdict on this one.

// wordEvidencePath is the committed file Word opened.
func wordEvidencePath(t *testing.T) string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(here), "..", "..", "docs", "release", "evidence", "AC-041-word.docx")
}

var coreDate = regexp.MustCompile(`(<dcterms:(created|modified) xsi:type="dcterms:W3CDTF">)([^<]*)(</dcterms:(created|modified)>)`)
var w3cdtfUTC = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)

// normalizeCoreDates blanks the created and modified dates, refusing a date that is not a
// W3CDTF UTC time (Word reads these values, so a malformed one is a real difference).
func normalizeCoreDates(b []byte) ([]byte, error) {
	var bad error
	out := coreDate.ReplaceAllFunc(b, func(m []byte) []byte {
		g := coreDate.FindSubmatch(m)
		if !w3cdtfUTC.Match(g[3]) && bad == nil {
			bad = fmt.Errorf("docProps/core.xml %s date %q is not a W3CDTF UTC time", g[2], g[3])
		}
		return append(append(append([]byte{}, g[1]...), "DATE"...), g[4]...)
	})
	return out, bad
}

const coreProps = "docProps/core.xml"

const (
	sigLocal   = 0x04034b50
	sigCentral = 0x02014b50
	sigEnd     = 0x06054b50
	sigDesc    = 0x08074b50
	localLen   = 30
	centralLen = 46
	endLen     = 22
)

// zipEntry is one part as it lies in the file.
type zipEntry struct {
	name    string
	local   []byte // the local header with its name and extra field
	data    []byte // the compressed bytes
	trailer []byte // whatever follows the data up to the next entry: a data descriptor, or nothing
	central []byte // the central directory record
}

// zipLayout splits a zip file into every byte range it is made of.
type zipLayout struct {
	pre     []byte     // bytes before the first local header
	entries []zipEntry // in physical order
	order   []string   // names in central directory order
	mid     []byte     // bytes between the central directory and the end record
	end     []byte     // the end record and everything after it (the archive comment)
}

func u16(b []byte, at int) int { return int(binary.LittleEndian.Uint16(b[at:])) }
func u32(b []byte, at int) int { return int(binary.LittleEndian.Uint32(b[at:])) }

// parseZip lays out a plain (non-zip64) archive. Anything it cannot place exactly is an error.
func parseZip(b []byte) (*zipLayout, error) {
	e := bytes.LastIndex(b, []byte{0x50, 0x4b, 0x05, 0x06})
	if e < 0 || len(b)-e < endLen {
		return nil, fmt.Errorf("no end of central directory record")
	}
	n, cdSize, cdOff := u16(b, e+10), u32(b, e+12), u32(b, e+16)
	if u16(b, e+8) != n || cdOff+cdSize > e || cdSize == 0xffffffff || cdOff == 0xffffffff {
		return nil, fmt.Errorf("central directory does not fit (zip64 or a split archive)")
	}
	z := &zipLayout{mid: b[cdOff+cdSize : e], end: b[e:]}
	type rec struct {
		name        string
		off, csize  int
		centralByte []byte
	}
	var recs []rec
	for p := cdOff; p < cdOff+cdSize; {
		if p+centralLen > cdOff+cdSize || u32(b, p) != sigCentral {
			return nil, fmt.Errorf("central directory record %d at %d is malformed", len(recs), p)
		}
		size := centralLen + u16(b, p+28) + u16(b, p+30) + u16(b, p+32)
		if p+size > cdOff+cdSize {
			return nil, fmt.Errorf("central directory record %d overruns the directory", len(recs))
		}
		r := rec{name: string(b[p+centralLen : p+centralLen+u16(b, p+28)]), off: u32(b, p+42), csize: u32(b, p+20), centralByte: b[p : p+size]}
		if r.csize == 0xffffffff || r.off == 0xffffffff {
			return nil, fmt.Errorf("%s uses zip64", r.name)
		}
		recs = append(recs, r)
		z.order = append(z.order, r.name)
		p += size
	}
	if len(recs) != n {
		return nil, fmt.Errorf("the end record counts %d entries, the directory holds %d", n, len(recs))
	}
	phys := append([]rec{}, recs...)
	for i := 1; i < len(phys); i++ { // insertion sort by offset; offsets must be distinct
		for j := i; j > 0 && phys[j].off < phys[j-1].off; j-- {
			phys[j], phys[j-1] = phys[j-1], phys[j]
		}
	}
	start := cdOff
	if len(phys) > 0 {
		start = phys[0].off
	}
	z.pre = b[:start]
	for i, r := range phys {
		stop := cdOff
		if i+1 < len(phys) {
			stop = phys[i+1].off
		}
		if r.off+localLen > stop || u32(b, r.off) != sigLocal {
			return nil, fmt.Errorf("%s has no local header at %d", r.name, r.off)
		}
		hdr := localLen + u16(b, r.off+26) + u16(b, r.off+28)
		if name := string(b[r.off+localLen : r.off+localLen+u16(b, r.off+26)]); name != r.name {
			return nil, fmt.Errorf("local header at %d names %q, the directory %q", r.off, name, r.name)
		}
		if r.off+hdr+r.csize > stop {
			return nil, fmt.Errorf("%s overruns the next entry", r.name)
		}
		z.entries = append(z.entries, zipEntry{name: r.name, local: b[r.off : r.off+hdr],
			data: b[r.off+hdr : r.off+hdr+r.csize], trailer: b[r.off+hdr+r.csize : stop], central: r.centralByte})
	}
	return z, nil
}

// masked copies b with the given byte ranges zeroed (ranges past the end are ignored).
func masked(b []byte, ranges ...[2]int) []byte {
	out := append([]byte{}, b...)
	for _, r := range ranges {
		for i := r[0]; i < r[1] && i < len(out); i++ {
			out[i] = 0
		}
	}
	return out
}

var (
	localTime    = [2]int{10, 14} // DOS time and date
	localSums    = [2]int{14, 26} // CRC-32, compressed and uncompressed size
	centralTime  = [2]int{12, 16}
	centralSums  = [2]int{16, 28}
	centralOff   = [2]int{42, 46} // the local header offset, checked by parseZip's layout instead
	endDirOffset = [2]int{16, 20}
)

// descriptorSums is where a data descriptor keeps the CRC-32 and sizes.
func descriptorSums(trailer []byte) [2]int {
	if len(trailer) >= 4 && u32(trailer, 0) == sigDesc {
		return [2]int{4, 16}
	}
	return [2]int{0, 12}
}

func inflate(method int, data []byte) ([]byte, error) {
	switch uint16(method) {
	case zip.Store:
		return data, nil
	case zip.Deflate:
		return io.ReadAll(flate.NewReader(bytes.NewReader(data)))
	}
	return nil, fmt.Errorf("compression method %d", method)
}

// coreSums checks the CRC-32 and sizes masked out of core.xml's comparison against its real
// data: the central record always, and the local header (or, with flag bit 3, the data
// descriptor that replaces it) too. A writer that patched the dates after writing a header
// leaves a stale value here, which is a different file to Word.
func coreSums(e zipEntry, text []byte) []string {
	want := make([]byte, 12)
	binary.LittleEndian.PutUint32(want[0:], crc32.ChecksumIEEE(text))
	binary.LittleEndian.PutUint32(want[4:], uint32(len(e.data)))
	binary.LittleEndian.PutUint32(want[8:], uint32(len(text)))
	var diff []string
	check := func(where string, got []byte) {
		if !bytes.Equal(got, want) {
			diff = append(diff, fmt.Sprintf("%s %s CRC-32 and sizes % x, its data gives % x", e.name, where, got, want))
		}
	}
	check("central directory", e.central[16:28])
	if u16(e.local, 6)&0x08 == 0 {
		check("local header", e.local[14:26])
	} else if r := descriptorSums(e.trailer); len(e.trailer) >= r[1] {
		check("data descriptor", e.trailer[r[0]:r[1]])
	} else {
		diff = append(diff, e.name+" sets the data descriptor flag but has no descriptor")
	}
	return diff
}

// wordEvidenceDiff lists how got differs from the recorded file; empty means the same package.
func wordEvidenceDiff(recorded, got []byte) ([]string, error) {
	want, err := parseZip(recorded)
	if err != nil {
		return nil, fmt.Errorf("recorded file: %w", err)
	}
	have, err := parseZip(got)
	if err != nil {
		return []string{"not the same zip layout: " + err.Error()}, nil
	}
	names := func(es []zipEntry) []string {
		out := make([]string, 0, len(es))
		for _, e := range es {
			out = append(out, e.name)
		}
		return out
	}
	if fmt.Sprint(have.order) != fmt.Sprint(want.order) || fmt.Sprint(names(have.entries)) != fmt.Sprint(names(want.entries)) {
		return []string{fmt.Sprintf("parts %v laid out as %v, recorded %v laid out as %v",
			have.order, names(have.entries), want.order, names(want.entries))}, nil
	}
	var diff []string
	same := func(what string, w, h []byte) {
		if !bytes.Equal(w, h) {
			diff = append(diff, fmt.Sprintf("%s differs (%d bytes, recorded %d)", what, len(h), len(w)))
		}
	}
	same("bytes before the first part", want.pre, have.pre)
	for i, w := range want.entries {
		h := have.entries[i]
		if w.name != coreProps {
			same(w.name+" local header", masked(w.local, localTime), masked(h.local, localTime))
			same(w.name+" compressed data", w.data, h.data)
			same(w.name+" bytes after the data", w.trailer, h.trailer)
			same(w.name+" central directory record", masked(w.central, centralTime, centralOff), masked(h.central, centralTime, centralOff))
			continue
		}
		same(w.name+" local header", masked(w.local, localTime, localSums), masked(h.local, localTime, localSums))
		same(w.name+" central directory record", masked(w.central, centralTime, centralSums, centralOff),
			masked(h.central, centralTime, centralSums, centralOff))
		if len(w.trailer) != len(h.trailer) {
			diff = append(diff, fmt.Sprintf("%s bytes after the data: %d, recorded %d", w.name, len(h.trailer), len(w.trailer)))
		} else {
			same(w.name+" data descriptor", masked(w.trailer, descriptorSums(w.trailer)), masked(h.trailer, descriptorSums(h.trailer)))
		}
		wb, err := inflate(u16(w.local, 8), w.data)
		if err != nil {
			return nil, fmt.Errorf("recorded %s: %w", w.name, err)
		}
		if wb, err = normalizeCoreDates(wb); err != nil {
			return nil, fmt.Errorf("recorded file: %w", err)
		}
		hb, err := inflate(u16(h.local, 8), h.data)
		if err != nil {
			diff = append(diff, fmt.Sprintf("%s does not inflate: %v", h.name, err))
			continue
		}
		diff = append(diff, coreSums(h, hb)...)
		if hb, err = normalizeCoreDates(hb); err != nil {
			diff = append(diff, err.Error())
			continue
		}
		same(w.name+" text with the dates blanked", wb, hb)
	}
	same("bytes between the central directory and the end record", want.mid, have.mid)
	same("end record and archive comment", masked(want.end, endDirOffset), masked(have.end, endDirOffset))
	return diff, nil
}

// checkWordEvidence compares a browser-saved DOCX with the file Word opened. It always
// logs the verdict; with TOGAVSU_WORD_EVIDENCE_STRICT set (scripts/ci/test-word-evidence.sh,
// AC-041's reproduction check) a difference fails the test, since only then does the
// acceptance run rely on it. Elsewhere a difference only means the Word check must be
// repeated before AC-041 passes again, which the acceptance run reports.
func checkWordEvidence(t *testing.T, saved []byte) {
	t.Helper()
	// TOGAVSU_WORD_EVIDENCE_OUT keeps the saved bytes, for the next Word check.
	if out := os.Getenv("TOGAVSU_WORD_EVIDENCE_OUT"); out != "" {
		if err := os.WriteFile(out, saved, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	recorded, err := os.ReadFile(wordEvidencePath(t))
	if err != nil {
		t.Fatal(err)
	}
	diff, err := wordEvidenceDiff(recorded, saved)
	if err != nil {
		t.Fatal(err)
	}
	if len(diff) == 0 {
		t.Log("AC-041 word evidence: reproduced (the saved DOCX is the package Word opened)")
		return
	}
	if os.Getenv("TOGAVSU_WORD_EVIDENCE_STRICT") != "" {
		t.Fatalf("AC-041 word evidence: the browser editor now saves a different DOCX from the one Word opened: %v", diff)
	}
	t.Logf("AC-041 word evidence: differs, repeat the Word check: %v", diff)
}

// serialize writes a layout back out, fixing each central record's local header offset and
// the end record's directory size and offset, so a test can change one range at a time.
func (z *zipLayout) serialize() []byte {
	var out bytes.Buffer
	out.Write(z.pre)
	offs := map[string]int{}
	for _, e := range z.entries {
		offs[e.name] = out.Len()
		out.Write(e.local)
		out.Write(e.data)
		out.Write(e.trailer)
	}
	cdOff := out.Len()
	byName := map[string]zipEntry{}
	for _, e := range z.entries {
		byName[e.name] = e
	}
	for _, n := range z.order {
		c := append([]byte{}, byName[n].central...)
		binary.LittleEndian.PutUint32(c[42:], uint32(offs[n]))
		out.Write(c)
	}
	cdSize := out.Len() - cdOff
	out.Write(z.mid)
	end := append([]byte{}, z.end...)
	binary.LittleEndian.PutUint32(end[12:], uint32(cdSize))
	binary.LittleEndian.PutUint32(end[16:], uint32(cdOff))
	out.Write(end)
	return out.Bytes()
}

func mustLayout(t *testing.T, b []byte) *zipLayout {
	t.Helper()
	z, err := parseZip(b)
	if err != nil {
		t.Fatal(err)
	}
	// Copy every range so a test's edits never touch the recorded bytes.
	cp := func(b []byte) []byte { return append([]byte{}, b...) }
	z.pre, z.mid, z.end = cp(z.pre), cp(z.mid), cp(z.end)
	for i := range z.entries {
		e := &z.entries[i]
		e.local, e.data, e.trailer, e.central = cp(e.local), cp(e.data), cp(e.trailer), cp(e.central)
	}
	return z
}

func (z *zipLayout) entry(t *testing.T, name string) *zipEntry {
	t.Helper()
	for i := range z.entries {
		if z.entries[i].name == name {
			return &z.entries[i]
		}
	}
	t.Fatalf("no part %s", name)
	return nil
}

// setText replaces a part's contents, deflating them again and updating its CRC-32 and
// sizes in the local header and the central record, as a writer would.
func (z *zipLayout) setText(t *testing.T, name string, text []byte) {
	t.Helper()
	e := z.entry(t, name)
	var c bytes.Buffer
	fw, err := flate.NewWriter(&c, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(text); err != nil {
		t.Fatal(err)
	}
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	e.data = c.Bytes()
	for _, at := range [][]byte{e.local[14:], e.central[16:]} {
		binary.LittleEndian.PutUint32(at[0:], crc32.ChecksumIEEE(text))
		binary.LittleEndian.PutUint32(at[4:], uint32(len(e.data)))
		binary.LittleEndian.PutUint32(at[8:], uint32(len(text)))
	}
}

func (z *zipLayout) text(t *testing.T, name string) []byte {
	t.Helper()
	e := z.entry(t, name)
	b, err := inflate(u16(e.local, 8), e.data)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// rewriteDOCX writes the same part contents with Go's own zip writer: same data, but not
// the package Word opened (other flags, data descriptors, compression).
func rewriteDOCX(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: f.Name, Method: f.Method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestWordEvidenceComparison(t *testing.T) {
	recorded, err := os.ReadFile(wordEvidencePath(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckDOCX(recorded); err != nil {
		t.Fatal(err)
	}
	// edit returns the recorded file with one change made to its layout.
	edit := func(change func(z *zipLayout)) []byte {
		z := mustLayout(t, recorded)
		change(z)
		return z.serialize()
	}
	bump := func(b []byte, at int) { b[at]++ }
	cases := []struct {
		name    string
		file    []byte
		differs bool
	}{
		{"the recorded file", recorded, false},
		{"the recorded layout written back", edit(func(*zipLayout) {}), false},
		{"new entry times and dates", edit(func(z *zipLayout) {
			for i := range z.entries {
				e := &z.entries[i]
				bump(e.local, 10)
				bump(e.local, 12)
				bump(e.central, 12)
				bump(e.central, 14)
			}
		}), false},
		{"new created and modified dates", edit(func(z *zipLayout) {
			z.setText(t, coreProps, coreDate.ReplaceAll(z.text(t, coreProps), []byte("${1}2031-02-03T04:05:06Z${4}")))
		}), false},
		{"the same contents in another zip layout", rewriteDOCX(t, recorded), true},
		{"a changed body", edit(func(z *zipLayout) {
			z.setText(t, "word/document.xml", bytes.Replace(z.text(t, "word/document.xml"), []byte("Typed in"), []byte("Typed on"), 1))
		}), true},
		{"the same body compressed another way", edit(func(z *zipLayout) {
			z.setText(t, "word/document.xml", z.text(t, "word/document.xml"))
		}), true},
		{"a changed author", edit(func(z *zipLayout) {
			z.setText(t, coreProps, bytes.Replace(z.text(t, coreProps), []byte("Sam Staff"), []byte("Pat Staff"), 1))
		}), true},
		{"a malformed date", edit(func(z *zipLayout) {
			z.setText(t, coreProps, coreDate.ReplaceAll(z.text(t, coreProps), []byte("${1}yesterday${4}")))
		}), true},
		{"core.xml with a CRC-32 that does not match", edit(func(z *zipLayout) {
			bump(z.entry(t, coreProps).local, 14)
			bump(z.entry(t, coreProps).central, 16)
		}), true},
		{"a stale core.xml local CRC-32 only", edit(func(z *zipLayout) { bump(z.entry(t, coreProps).local, 14) }), true},
		{"a stale core.xml local compressed size only", edit(func(z *zipLayout) { bump(z.entry(t, coreProps).local, 18) }), true},
		{"a stale core.xml local size only", edit(func(z *zipLayout) { bump(z.entry(t, coreProps).local, 22) }), true},
		{"a stale core.xml central size only", edit(func(z *zipLayout) { bump(z.entry(t, coreProps).central, 24) }), true},
		{"a stale core.xml central compressed size only", edit(func(z *zipLayout) { bump(z.entry(t, coreProps).central, 20) }), true},
		{"core.xml with a stale data descriptor", edit(func(z *zipLayout) {
			e := z.entry(t, coreProps)
			e.local[6] |= 0x08
			e.trailer = append([]byte{0x50, 0x4b, 0x07, 0x08}, e.local[14:26]...)
			e.trailer[4]++
		}), true},
		{"a local header version only", edit(func(z *zipLayout) { bump(z.entry(t, "word/styles.xml").local, 4) }), true},
		{"a local header data descriptor flag only", edit(func(z *zipLayout) { z.entry(t, "word/document.xml").local[6] |= 0x08 }), true},
		{"a local header CRC-32 only", edit(func(z *zipLayout) { bump(z.entry(t, "word/settings.xml").local, 14) }), true},
		{"a local header size only", edit(func(z *zipLayout) { bump(z.entry(t, "_rels/.rels").local, 22) }), true},
		{"a local zip64 extra field only", edit(func(z *zipLayout) {
			e := z.entry(t, "word/document.xml")
			binary.LittleEndian.PutUint16(e.local[28:], 4)
			e.local = append(e.local, 0x01, 0x00, 0x00, 0x00)
		}), true},
		{"a data descriptor after a part", edit(func(z *zipLayout) {
			e := z.entry(t, "word/document.xml")
			e.trailer = append(e.trailer, append([]byte{0x50, 0x4b, 0x07, 0x08}, e.local[14:26]...)...)
		}), true},
		{"bytes before the first part", edit(func(z *zipLayout) { z.pre = append(z.pre, 0) }), true},
		{"bytes before the central directory", edit(func(z *zipLayout) {
			e := &z.entries[len(z.entries)-1]
			e.trailer = append(e.trailer, 0, 0, 0, 0)
		}), true},
		{"bytes before the end record", edit(func(z *zipLayout) { z.mid = append(z.mid, 0) }), true},
		{"parts in another physical order", edit(func(z *zipLayout) {
			z.entries[0], z.entries[1] = z.entries[1], z.entries[0]
		}), true},
		{"a central directory attribute only", edit(func(z *zipLayout) { bump(z.entry(t, coreProps).central, 38) }), true},
		{"a central directory version only", edit(func(z *zipLayout) { bump(z.entry(t, "word/styles.xml").central, 4) }), true},
		{"an archive comment", edit(func(z *zipLayout) {
			binary.LittleEndian.PutUint16(z.end[20:], 2)
			z.end = append(z.end, 'h', 'i')
		}), true},
		{"an extra part", edit(func(z *zipLayout) {
			e := *z.entry(t, "docProps/app.xml")
			e.local = append([]byte{}, e.local...)
			e.central = append([]byte{}, e.central...)
			e.local[30+len("docProps/")] = 'b' // docProps/bpp.xml
			e.central[46+len("docProps/")] = 'b'
			e.name = "docProps/bpp.xml"
			z.entries = append(z.entries, e)
			z.order = append(z.order, e.name)
			binary.LittleEndian.PutUint16(z.end[8:], uint16(len(z.entries)))
			binary.LittleEndian.PutUint16(z.end[10:], uint16(len(z.entries)))
		}), true},
		{"not a zip", []byte("not a zip"), true},
	}
	for _, c := range cases {
		if !c.differs {
			if err := CheckDOCX(c.file); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		diff, err := wordEvidenceDiff(recorded, c.file)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if (len(diff) > 0) != c.differs {
			t.Errorf("%s: diff %v, want a difference %v", c.name, diff, c.differs)
		}
	}
}
