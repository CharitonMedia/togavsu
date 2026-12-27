package doctender

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestF09SkippedCategoryIsNeverPassed(t *testing.T) {
	e := newEnv(t)
	f := e.upload(e.staff, e.open, "letter.txt", "text/plain", []byte("Letter about the hearing on 2026-10-15.\n"))
	cat := "correspondence"
	if _, err := e.files.UpdateMetadata(e.ctx, e.staff, f.ID, files.Metadata{CategoryID: &cat}); err != nil {
		t.Fatal(err)
	}
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished && j.Status != StatusException {
		t.Fatalf("job %s %s", j.Status, j.LastError)
	}
	var catUnit Unit
	for _, u := range e.unitsFor(e.jobFor(f.ID).ID) {
		if u.Name == "categorize" {
			catUnit = u
		}
		if u.Name == "categorize" && (u.Status == unitPassed || stageStatusLabel(u.Status) == "completed") {
			t.Fatalf("skipped category looked passed: %+v", u)
		}
	}
	if catUnit.Status != unitSkipped {
		t.Fatalf("categorize status %q, want skipped", catUnit.Status)
	}
	if e.ai.callCount("categorizing") != 0 {
		t.Fatal("a skipped category stage still called the categorizing model")
	}
	_, md := e.markdown(e.attorney, f.ID)
	if !strings.Contains(md, "categorize:") || !strings.Contains(md, "(skipped)") || strings.Contains(md, "categorize:") && strings.Contains(md, "(completed)") && strings.Contains(md, "category was set by staff") {
		if !strings.Contains(md, "(skipped)") {
			t.Fatalf("markdown copy hid the skipped category:\n%s", md)
		}
	}
	if strings.Contains(md, "categorize:") && strings.Contains(strings.Split(md, "categorize:")[1], "(completed)") {
		t.Fatalf("markdown copy marked skipped category completed:\n%s", md)
	}
	tender, err := e.svc.Tender(e.ctx, e.attorney, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, st := range tender.Stages {
		if st.Name == "categorize" {
			found = true
			if st.Status != unitSkipped || st.Label != "skipped" {
				t.Fatalf("stage history %+v", st)
			}
		}
	}
	if !found {
		t.Fatalf("stage history missing categorize: %+v", tender.Stages)
	}
	again, err := e.svc.Tender(e.ctx, e.attorney, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Stages) != len(tender.Stages) {
		t.Fatal("stage history did not persist on reload")
	}
}

func TestF09OfficeAndCurrencyKeepOriginalAndReportLimits(t *testing.T) {
	e := newEnv(t)
	docx := splitOfficeDocx(t)
	e.svc.d.Docs = fakeDocs{md: "The Office filed the motion.", words: 5, pages: 1}
	word := e.upload(e.staff, e.open, "office.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", docx)
	sheet := e.upload(e.staff, e.open, "fees.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", currencyXLSX(t, true))
	plain := e.upload(e.staff, e.open, "stored.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", currencyXLSX(t, false))
	e.drain()

	if got := downloadBytes(t, e, word); !bytes.Equal(got, docx) {
		t.Fatal("Doc Tender rewrote the original Office file")
	}
	_, md := e.markdown(e.attorney, word.ID)
	if !strings.Contains(md, "Office") || strings.Contains(md, "Off ice") {
		t.Fatalf("Office text:\n%s", md)
	}

	if got := downloadBytes(t, e, sheet); !bytes.Equal(got, currencyXLSX(t, true)) {
		t.Fatal("Doc Tender rewrote the original currency workbook")
	}
	_, smd := e.markdown(e.attorney, sheet.ID)
	if !strings.Contains(smd, "$230") || !strings.Contains(smd, "$45") {
		t.Fatalf("currency workbook lost $230 or $45:\n%s", smd)
	}

	u := e.unitsFor(e.jobFor(plain.ID).ID)[0]
	if !strings.Contains(u.CheckResult, "conversion limit:") {
		t.Fatalf("unstyled currency workbook did not report a conversion limit: %q", u.CheckResult)
	}
	_, pmd := e.markdown(e.attorney, plain.ID)
	if strings.Contains(pmd, "$230") {
		t.Fatalf("unstyled workbook invented a currency symbol:\n%s", pmd)
	}
}

func TestF09OfficeRunsStayOneWord(t *testing.T) {
	text := officeVisibleText(splitOfficeDocx(t))
	if !strings.Contains(text, "Office") || strings.Contains(text, "Off ice") {
		t.Fatalf("visible Office text %q", text)
	}
}

func TestF09HealthExplainsAbsentConfigBeforeCallingProvider(t *testing.T) {
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	if _, err := reg.Set(ctx, "ai.timeout", "2s", admin); err != nil {
		t.Fatal(err)
	}
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer srv.Close()
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderAnthropic: srv.URL}}
	err = r.Health(ctx, ProviderAnthropic)
	if err == nil || !strings.Contains(err.Error(), "not configured") || strings.Contains(err.Error(), "rejected") {
		t.Fatalf("missing key: %v", err)
	}
	if hits != 0 {
		t.Fatalf("missing Anthropic key still called the provider %d times", hits)
	}

	if _, err := reg.Set(ctx, "ai.anthropic_api_key", "synthetic-anthropic-key", admin); err != nil {
		t.Fatal(err)
	}
	err = r.Health(ctx, ProviderAnthropic)
	if err == nil || !strings.Contains(err.Error(), "rejected") || strings.Contains(err.Error(), "not configured") {
		t.Fatalf("provider rejection: %v", err)
	}
	if hits == 0 {
		t.Fatal("configured rejection never called the local double")
	}

	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer ok.Close()
	r.BaseURLs[ProviderAnthropic] = ok.URL
	if err := r.Health(ctx, ProviderAnthropic); err != nil {
		t.Fatalf("successful local response: %v", err)
	}
}

func downloadBytes(t *testing.T, e *env, f files.FileView) []byte {
	t.Helper()
	if f.CurrentVersionID == nil {
		t.Fatal("no current version")
	}
	dl, err := e.files.OpenVersion(e.ctx, e.attorney, f.ID, *f.CurrentVersionID, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dl.Close()
	b, err := io.ReadAll(dl.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func splitOfficeDocx(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	add("word/document.xml", `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>The </w:t></w:r><w:r><w:t>Off</w:t></w:r><w:r><w:t>ice</w:t></w:r><w:r><w:t> filed the motion.</w:t></w:r></w:p></w:body></w:document>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func currencyXLSX(t *testing.T, styled bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	add("xl/workbook.xml", `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Fees" sheetId="1" r:id="rId1"/></sheets></workbook>`)
	add("xl/_rels/workbook.xml.rels", `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`)
	add("xl/sharedStrings.xml", `<sst><si><t>Item</t></si><si><t>Amount</t></si><si><r><t>Off</t></r><r><t>ice</t></r></si><si><t>Filing</t></si></sst>`)
	style := ""
	if styled {
		style = ` s="1"`
		add("xl/styles.xml", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`)
	}
	add("xl/worksheets/sheet1.xml", `<worksheet><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row><row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"`+style+`><v>230</v></c></row><row r="3"><c r="A3" t="s"><v>3</v></c><c r="B3"`+style+`><v>45</v></c></row></sheetData></worksheet>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
