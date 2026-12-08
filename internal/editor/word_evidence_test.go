package editor

import (
	"archive/zip"
	"bytes"
	"compress/flate"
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
// package: the same archive comment and the same parts in the same order, each with the
// same zip headers (flags, versions, method, CRC-32, sizes, extra fields, attributes,
// comment) and the same compressed bytes. Only each entry's modified time, and the two
// dates in docProps/core.xml (when the test made the file and when it saved it) with that
// part's CRC-32, sizes and compressed bytes, may differ; its decompressed bytes must match
// once the dates are blanked, and each date must still be a W3CDTF UTC time. When the diff
// is empty, Word's verdict on the recorded file is its verdict on this one.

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

func docxArchive(b []byte) (*zip.Reader, error) {
	return zip.NewReader(bytes.NewReader(b), int64(len(b)))
}

func docxParts(b []byte) ([]*zip.File, error) {
	zr, err := docxArchive(b)
	if err != nil {
		return nil, err
	}
	return zr.File, nil
}

func partBytes(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func rawBytes(f *zip.File) ([]byte, error) {
	r, err := f.OpenRaw()
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

const coreProps = "docProps/core.xml"

// headerDiff lists the zip header fields of one part that differ. The modified time never
// counts; for docProps/core.xml the CRC-32 and sizes follow its dates and are left out.
func headerDiff(w, h *zip.File) []string {
	var diff []string
	add := func(field string, got, want any) {
		if fmt.Sprint(got) != fmt.Sprint(want) {
			diff = append(diff, fmt.Sprintf("%s %s %v, recorded %v", w.Name, field, got, want))
		}
	}
	add("method", h.Method, w.Method)
	add("flags", h.Flags, w.Flags)
	add("creator version", h.CreatorVersion, w.CreatorVersion)
	add("reader version", h.ReaderVersion, w.ReaderVersion)
	add("extra", h.Extra, w.Extra)
	add("external attributes", h.ExternalAttrs, w.ExternalAttrs)
	add("comment", h.Comment, w.Comment)
	if w.Name != coreProps {
		add("CRC-32", h.CRC32, w.CRC32)
		add("compressed size", h.CompressedSize64, w.CompressedSize64)
		add("size", h.UncompressedSize64, w.UncompressedSize64)
	}
	return diff
}

// wordEvidenceDiff lists how got differs from the recorded file; empty means the same package.
func wordEvidenceDiff(recorded, got []byte) ([]string, error) {
	wz, err := docxArchive(recorded)
	if err != nil {
		return nil, fmt.Errorf("recorded file: %w", err)
	}
	hz, err := docxArchive(got)
	if err != nil {
		return []string{"not a zip package: " + err.Error()}, nil
	}
	want, have := wz.File, hz.File
	names := func(fs []*zip.File) []string {
		out := make([]string, 0, len(fs))
		for _, f := range fs {
			out = append(out, f.Name)
		}
		return out
	}
	if fmt.Sprint(names(want)) != fmt.Sprint(names(have)) {
		return []string{fmt.Sprintf("parts %v, recorded %v", names(have), names(want))}, nil
	}
	var diff []string
	if hz.Comment != wz.Comment {
		diff = append(diff, fmt.Sprintf("archive comment %q, recorded %q", hz.Comment, wz.Comment))
	}
	for i, w := range want {
		h := have[i]
		diff = append(diff, headerDiff(w, h)...)
		if w.Name != coreProps {
			wr, err := rawBytes(w)
			if err != nil {
				return nil, fmt.Errorf("recorded %s: %w", w.Name, err)
			}
			hr, err := rawBytes(h)
			if err != nil {
				diff = append(diff, fmt.Sprintf("%s does not read: %v", h.Name, err))
				continue
			}
			if !bytes.Equal(wr, hr) {
				diff = append(diff, fmt.Sprintf("%s compressed bytes differ (%d, recorded %d)", w.Name, len(hr), len(wr)))
			}
			continue
		}
		wb, err := partBytes(w)
		if err != nil {
			return nil, fmt.Errorf("recorded %s: %w", w.Name, err)
		}
		hb, err := partBytes(h)
		if err != nil {
			diff = append(diff, fmt.Sprintf("%s does not read: %v", h.Name, err))
			continue
		}
		if wb, err = normalizeCoreDates(wb); err != nil {
			return nil, fmt.Errorf("recorded file: %w", err)
		}
		if hb, err = normalizeCoreDates(hb); err != nil {
			diff = append(diff, err.Error())
			continue
		}
		if !bytes.Equal(wb, hb) {
			diff = append(diff, fmt.Sprintf("%s differs (%d bytes, recorded %d)", w.Name, len(hb), len(wb)))
		}
	}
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

// rebuildDOCX copies b part by part with each part's own headers and compressed bytes, as
// the editor's writer laid them out. change may replace a part's data; a replaced part is
// compressed again with its own method and gets a new CRC-32 and sizes. header may edit a
// part's headers. extra adds a part.
func rebuildDOCX(t *testing.T, b []byte, change func(name string, data []byte) []byte, header func(*zip.FileHeader), extra string) []byte {
	t.Helper()
	zr, err := docxArchive(b)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	if err := zw.SetComment(zr.Comment); err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		fh := f.FileHeader
		data, err := partBytes(f)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := rawBytes(f)
		if err != nil {
			t.Fatal(err)
		}
		if changed := change(f.Name, data); !bytes.Equal(changed, data) {
			fh.CRC32 = crc32.ChecksumIEEE(changed)
			fh.UncompressedSize64 = uint64(len(changed))
			raw = changed
			if fh.Method == zip.Deflate {
				var c bytes.Buffer
				fw, err := flate.NewWriter(&c, flate.DefaultCompression)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := fw.Write(changed); err != nil {
					t.Fatal(err)
				}
				if err := fw.Close(); err != nil {
					t.Fatal(err)
				}
				raw = c.Bytes()
			}
			fh.CompressedSize64 = uint64(len(raw))
		}
		if header != nil {
			header(&fh)
		}
		w, err := zw.CreateRaw(&fh)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
	}
	if extra != "" {
		w, err := zw.Create(extra)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// rewriteDOCX writes the same part contents with Go's own zip writer: same data, but not
// the package Word opened (other flags, data descriptors, compression).
func rewriteDOCX(t *testing.T, b []byte) []byte {
	t.Helper()
	parts, err := docxParts(b)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, f := range parts {
		data, err := partBytes(f)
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
	keep := func(_ string, d []byte) []byte { return d }
	only := func(part string, edit func([]byte) []byte) func(string, []byte) []byte {
		return func(name string, d []byte) []byte {
			if name == part {
				return edit(d)
			}
			return d
		}
	}
	redate := only(coreProps, func(d []byte) []byte { return coreDate.ReplaceAll(d, []byte("${1}2031-02-03T04:05:06Z${4}")) })
	cases := []struct {
		name    string
		file    []byte
		differs bool
	}{
		{"the recorded file", recorded, false},
		{"the same parts with their own headers and bytes", rebuildDOCX(t, recorded, keep, nil, ""), false},
		{"new entry times", rebuildDOCX(t, recorded, keep, func(fh *zip.FileHeader) { fh.Modified = fh.Modified.AddDate(3, 0, 0) }, ""), false},
		{"new created and modified dates", rebuildDOCX(t, recorded, redate, nil, ""), false},
		{"the same contents in another zip layout", rewriteDOCX(t, recorded), true},
		{"a changed body", rebuildDOCX(t, recorded, only("word/document.xml", func(d []byte) []byte {
			return bytes.Replace(d, []byte("Typed in"), []byte("Typed on"), 1)
		}), nil, ""), true},
		{"a changed author", rebuildDOCX(t, recorded, only(coreProps, func(d []byte) []byte {
			return bytes.Replace(d, []byte("Sam Staff"), []byte("Pat Staff"), 1)
		}), nil, ""), true},
		{"a malformed date", rebuildDOCX(t, recorded, only(coreProps, func(d []byte) []byte {
			return coreDate.ReplaceAll(d, []byte("${1}yesterday${4}"))
		}), nil, ""), true},
		{"a data descriptor flag", rebuildDOCX(t, recorded, keep, func(fh *zip.FileHeader) {
			if fh.Name == "word/document.xml" {
				fh.Flags |= 0x8
			}
		}, ""), true},
		{"a zip64 extra field", rebuildDOCX(t, recorded, keep, func(fh *zip.FileHeader) {
			if fh.Name == "word/styles.xml" {
				fh.Extra = append(fh.Extra, 0x01, 0x00, 0x00, 0x00)
			}
		}, ""), true},
		{"other attributes", rebuildDOCX(t, recorded, keep, func(fh *zip.FileHeader) {
			if fh.Name == coreProps {
				fh.ExternalAttrs ^= 0x01
			}
		}, ""), true},
		{"an extra part", rebuildDOCX(t, recorded, keep, nil, "word/extra.xml"), true},
		{"not a zip", []byte("not a zip"), true},
	}
	for _, c := range cases {
		diff, err := wordEvidenceDiff(recorded, c.file)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if (len(diff) > 0) != c.differs {
			t.Errorf("%s: diff %v, want a difference %v", c.name, diff, c.differs)
		}
	}
	// The same compressed contents under a new archive comment are another package too.
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	zr, _ := docxArchive(rebuildDOCX(t, recorded, keep, nil, ""))
	for _, f := range zr.File {
		fh := f.FileHeader
		raw, _ := rawBytes(f)
		w, _ := zw.CreateRaw(&fh)
		_, _ = w.Write(raw)
	}
	_ = zw.SetComment("rewritten")
	_ = zw.Close()
	if diff, err := wordEvidenceDiff(recorded, out.Bytes()); err != nil || len(diff) != 1 {
		t.Errorf("a new archive comment: diff %v, err %v", diff, err)
	}
}
