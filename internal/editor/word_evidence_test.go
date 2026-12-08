package editor

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
)

// AC-041's Word check (docs/release/evidence/AC-041-word.md) ran Microsoft Word on one DOCX
// the browser editor saved. wordEvidenceDiff says whether a DOCX saved now is that same
// package: the same parts in the same order, each stored the same way with the same bytes.
// The only values allowed to differ are the two dates in docProps/core.xml (when the test
// made the file and when it saved it), and each must still be a W3CDTF UTC time. When the
// diff is empty, Word's verdict on the recorded file is its verdict on this one.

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

func docxParts(b []byte) ([]*zip.File, error) {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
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

// wordEvidenceDiff lists how got differs from the recorded file; empty means the same package.
func wordEvidenceDiff(recorded, got []byte) ([]string, error) {
	want, err := docxParts(recorded)
	if err != nil {
		return nil, fmt.Errorf("recorded file: %w", err)
	}
	have, err := docxParts(got)
	if err != nil {
		return []string{"not a zip package: " + err.Error()}, nil
	}
	var diff []string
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
	for i, w := range want {
		h := have[i]
		if w.Method != h.Method {
			diff = append(diff, fmt.Sprintf("%s stored with method %d, recorded %d", w.Name, h.Method, w.Method))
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
		if w.Name == "docProps/core.xml" {
			if wb, err = normalizeCoreDates(wb); err != nil {
				return nil, fmt.Errorf("recorded file: %w", err)
			}
			if hb, err = normalizeCoreDates(hb); err != nil {
				diff = append(diff, err.Error())
				continue
			}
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

func rewriteDOCX(t *testing.T, b []byte, change func(name string, data []byte) []byte, extra string) []byte {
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
		if _, err := w.Write(change(f.Name, data)); err != nil {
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

func TestWordEvidenceComparison(t *testing.T) {
	recorded, err := os.ReadFile(wordEvidencePath(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckDOCX(recorded); err != nil {
		t.Fatal(err)
	}
	keep := func(_ string, d []byte) []byte { return d }
	redate := func(name string, d []byte) []byte {
		if name != "docProps/core.xml" {
			return d
		}
		return coreDate.ReplaceAll(d, []byte("${1}2031-02-03T04:05:06Z${4}"))
	}
	cases := []struct {
		name  string
		file  []byte
		wantN int
	}{
		{"the recorded file", recorded, 0},
		{"a rewritten zip with the same parts", rewriteDOCX(t, recorded, keep, ""), 0},
		{"new created and modified dates", rewriteDOCX(t, recorded, redate, ""), 0},
		{"a changed body", rewriteDOCX(t, recorded, func(name string, d []byte) []byte {
			if name == "word/document.xml" {
				return bytes.Replace(d, []byte("Typed in"), []byte("Typed on"), 1)
			}
			return d
		}, ""), 1},
		{"a changed author", rewriteDOCX(t, recorded, func(name string, d []byte) []byte {
			if name == "docProps/core.xml" {
				return bytes.Replace(d, []byte("Sam Staff"), []byte("Pat Staff"), 1)
			}
			return d
		}, ""), 1},
		{"a malformed date", rewriteDOCX(t, recorded, func(name string, d []byte) []byte {
			if name == "docProps/core.xml" {
				return coreDate.ReplaceAll(d, []byte("${1}yesterday${4}"))
			}
			return d
		}, ""), 1},
		{"an extra part", rewriteDOCX(t, recorded, keep, "word/extra.xml"), 1},
		{"not a zip", []byte("not a zip"), 1},
	}
	for _, c := range cases {
		diff, err := wordEvidenceDiff(recorded, c.file)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(diff) != c.wantN {
			t.Errorf("%s: diff %v, want %d entries", c.name, diff, c.wantN)
		}
	}
	// A part stored another way is a different package too.
	stored := rewriteDOCX(t, recorded, keep, "")
	parts, _ := docxParts(stored)
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for i, f := range parts {
		data, _ := partBytes(f)
		m := f.Method
		if i == 0 {
			m = zip.Store
		}
		w, _ := zw.CreateHeader(&zip.FileHeader{Name: f.Name, Method: m})
		_, _ = w.Write(data)
	}
	_ = zw.Close()
	if diff, err := wordEvidenceDiff(recorded, out.Bytes()); err != nil || len(diff) != 1 {
		t.Errorf("a part stored uncompressed: diff %v, err %v", diff, err)
	}
}
