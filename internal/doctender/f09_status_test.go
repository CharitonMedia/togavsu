package doctender

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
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

func TestF09SkippedCategorySuppliesStaffCategoryToNaming(t *testing.T) {
	e := newEnv(t)
	e.set("doctender.naming_pattern", "<category>.<ext>")
	f := e.upload(e.staff, e.open, "letter.txt", "text/plain", []byte("Letter about the hearing on 2026-10-15.\n"))
	cat := "correspondence"
	if _, err := e.files.UpdateMetadata(e.ctx, e.staff, f.ID, files.Metadata{CategoryID: &cat}); err != nil {
		t.Fatal(err)
	}
	e.drain()
	j := e.jobFor(f.ID)
	if j.Status != StatusPublished && j.Status != StatusException {
		t.Fatalf("staff-set category naming job %s %s", j.Status, j.LastError)
	}
	got := e.get(e.attorney, f.ID)
	if got.Name != "correspondence.txt" {
		t.Fatalf("published name %q, want staff category in the filename", got.Name)
	}
	if got.CategoryID == nil || *got.CategoryID != cat {
		t.Fatalf("staff category %v, want %s", got.CategoryID, cat)
	}
	var catUnit Unit
	for _, u := range e.unitsFor(j.ID) {
		if u.Name == "categorize" {
			catUnit = u
		}
	}
	if catUnit.Status != unitSkipped {
		t.Fatalf("categorize status %q, want skipped", catUnit.Status)
	}
	if e.ai.callCount("categorizing") != 0 {
		t.Fatal("a skipped category stage still called the categorizing model")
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

func TestF09SkippedStatusMigrationFollowsMain(t *testing.T) {
	ms, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ValidateMigrationVersions(ms); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, m := range ms {
		if strings.Contains(m.Name, "unit_status_skipped") {
			found = true
			if m.Version <= 2590 {
				t.Fatalf("skipped-status migration %s version %d is not after origin/main 2590", m.Name, m.Version)
			}
		}
		if m.Version == 2004 {
			t.Fatal("2004_unit_status_skipped.sql is out of order after origin/main 2590")
		}
	}
	if !found {
		t.Fatal("Doc Tender migrations omit the skipped-status change")
	}
}

func TestF09RetryAfterStaffCategoryRecordsSkippedAndClosesException(t *testing.T) {
	e := newEnv(t)
	e.ai.set(func(f *fakeAI) { f.category["UNCLEAR"] = map[string]string{"*": "nonsense"} })
	f := e.upload(e.staff, e.open, "a.txt", "text/plain", []byte("UNCLEAR ONE\n"))
	e.drain()
	for _, wait := range []int{1, 10, 60} {
		e.clock.advance(time.Duration(wait)*minuteUnit + secondUnit)
		e.drain()
	}
	ex := e.openExceptions(f.ID)
	if len(ex) != 1 || ex[0].Kind != "category_failed" {
		t.Fatalf("setup items %+v", ex)
	}
	cat := "correspondence"
	if _, err := e.files.UpdateMetadata(e.ctx, e.staff, f.ID, files.Metadata{CategoryID: &cat}); err != nil {
		t.Fatal(err)
	}
	before := e.ai.callCount("categorizing")
	if _, err := e.svc.RetryJob(e.ctx, e.attorney, e.jobFor(f.ID).ID); err != nil {
		t.Fatal(err)
	}
	e.drain()
	if n := e.ai.callCount("categorizing"); n != before {
		t.Fatalf("retry after staff category called categorizing %d times", n-before)
	}
	var catUnit Unit
	for _, u := range e.unitsFor(e.jobFor(f.ID).ID) {
		if u.Name == "categorize" {
			catUnit = u
		}
	}
	if catUnit.Status != unitSkipped {
		t.Fatalf("retry categorize status %q, want skipped (%+v)", catUnit.Status, catUnit)
	}
	if catUnit.CheckResult == "" {
		t.Fatal("skipped categorize stage has no reason")
	}
	if left := e.openExceptions(f.ID); len(left) != 0 {
		t.Fatalf("stale category exception stayed open: %+v", left)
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
				t.Fatalf("retry stage history %+v", st)
			}
		}
	}
	if !found {
		t.Fatalf("retry stage history missing categorize: %+v", tender.Stages)
	}
}

func TestF09SmallEditKeepsOpenCategoryFailedWhenCategoryUnset(t *testing.T) {
	e := newEnv(t)
	e.ai.set(func(f *fakeAI) { f.category["UNCLEAR"] = map[string]string{"*": "nonsense"} })
	body := "UNCLEAR ONE\n"
	f := e.upload(e.staff, e.open, "a.txt", "text/plain", []byte(body))
	e.drain()
	for _, wait := range []int{1, 10, 60} {
		e.clock.advance(time.Duration(wait)*minuteUnit + secondUnit)
		e.drain()
	}
	ex := e.openExceptions(f.ID)
	if len(ex) != 1 || ex[0].Kind != "category_failed" {
		t.Fatalf("setup items %+v", ex)
	}
	if got := e.get(e.attorney, f.ID); got.CategoryID != nil {
		t.Fatalf("setup category %v, want unset", got.CategoryID)
	}
	before := e.ai.callCount("categorizing")
	small := body + " "
	if _, err := e.files.SaveVersion(e.ctx, e.staff, f.ID, strings.NewReader(small), int64(len(small)), files.SaveOptions{How: "editor"}); err != nil {
		t.Fatal(err)
	}
	e.clock.advance(2*minuteUnit + secondUnit)
	e.drain()
	if j := e.jobFor(f.ID); j.Reason != reasonEdit {
		t.Fatalf("edit job %s/%s (%s)", j.Status, j.Reason, j.LastError)
	}
	var catUnit Unit
	for _, u := range e.unitsFor(e.jobFor(f.ID).ID) {
		if u.Name == "categorize" {
			catUnit = u
		}
	}
	if catUnit.Status != unitSkipped {
		t.Fatalf("small edit categorize status %q, want skipped", catUnit.Status)
	}
	if n := e.ai.callCount("categorizing"); n != before {
		t.Fatalf("small edit without a category called categorizing %d times", n-before)
	}
	if got := e.get(e.attorney, f.ID); got.CategoryID != nil {
		t.Fatalf("small edit set category %v", got.CategoryID)
	}
	left := e.openExceptions(f.ID)
	if len(left) != 1 || left[0].Kind != "category_failed" {
		t.Fatalf("small edit closed category_failed while category is still unset: %+v", left)
	}
}

func TestF09SmallEditRecordsSkippedCategoryStage(t *testing.T) {
	e := newEnv(t)
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished {
		t.Fatalf("setup job %s %s", j.Status, j.LastError)
	}
	small := motion + "\n"
	if _, err := e.files.SaveVersion(e.ctx, e.staff, f.ID, strings.NewReader(small), int64(len(small)), files.SaveOptions{How: "editor"}); err != nil {
		t.Fatal(err)
	}
	e.clock.advance(2*minuteUnit + secondUnit)
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished || j.Reason != reasonEdit {
		t.Fatalf("edit job %s/%s (%s)", j.Status, j.Reason, j.LastError)
	}
	var catUnit Unit
	for _, u := range e.unitsFor(e.jobFor(f.ID).ID) {
		if u.Name == "categorize" {
			catUnit = u
		}
	}
	if catUnit.Status != unitSkipped {
		t.Fatalf("small edit categorize status %q, want skipped", catUnit.Status)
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
				t.Fatalf("small edit stage history %+v", st)
			}
		}
	}
	if !found {
		t.Fatalf("small edit published with no category stage: %+v", tender.Stages)
	}
	again, err := e.svc.Tender(e.ctx, e.attorney, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Stages) != len(tender.Stages) {
		t.Fatal("small edit stage history did not persist on reload")
	}
}

func TestF09InferenceExplainsAbsentConfigBeforeCallingProvider(t *testing.T) {
	reg, err := settings.New(settings.NewMemory(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin := newAdmin(t)
	if _, err := reg.Set(ctx, "ai.timeout", "2s", admin); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Set(ctx, "ai.primary_strong_model", "claude-test", admin); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Set(ctx, "ai.primary_fast_model", "claude-test-fast", admin); err != nil {
		t.Fatal(err)
	}

	var anthropicHits int
	anthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anthropicHits++
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer anthropic.Close()
	if _, err := reg.Set(ctx, "ai.primary_provider", ProviderAnthropic, admin); err != nil {
		t.Fatal(err)
	}
	r := &Router{Settings: reg, BaseURLs: map[string]string{ProviderAnthropic: anthropic.URL}}
	_, err = r.Call(ctx, Request{Task: TaskLabeling, System: "label", Parts: []Part{{Text: "synthetic"}}})
	if err == nil || !strings.Contains(err.Error(), "not configured") || strings.Contains(err.Error(), "401") {
		t.Fatalf("unconfigured Anthropic inference: %v", err)
	}
	if anthropicHits != 0 {
		t.Fatalf("unconfigured Anthropic inference called the provider %d times", anthropicHits)
	}

	var compatHits int
	compat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		compatHits++
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer compat.Close()
	if _, err := reg.Set(ctx, "ai.primary_provider", ProviderCompatible, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Set(ctx, "ai.compatible_base_url", compat.URL, admin); err != nil {
		t.Fatal(err)
	}
	r = &Router{Settings: reg, BaseURLs: map[string]string{ProviderCompatible: compat.URL}}
	_, err = r.Call(ctx, Request{Task: TaskLabeling, System: "label", Parts: []Part{{Text: "synthetic"}}})
	if err == nil || !strings.Contains(err.Error(), "not configured") || strings.Contains(err.Error(), "401") {
		t.Fatalf("unconfigured OpenAI-compatible inference: %v", err)
	}
	if compatHits != 0 {
		t.Fatalf("unconfigured OpenAI-compatible inference called the provider %d times", compatHits)
	}
}

func TestF09WordcraftCLIConvertsSplitOfficeDocx(t *testing.T) {
	cli := os.Getenv("TOGAVSU_WORDCRAFT_CLI")
	if cli == "" {
		t.Skip("TOGAVSU_WORDCRAFT_CLI is not set")
	}
	docx := splitOfficeDocx(t)
	md, words, pages, err := WordcraftCLI{Path: cli}.ToMarkdown(context.Background(), "office.docx", docx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md, "Office") || strings.Contains(md, "Off ice") {
		t.Fatalf("Wordcraft markdown %q", md)
	}
	if words <= 0 || pages <= 0 {
		t.Fatalf("Wordcraft counts words=%d pages=%d", words, pages)
	}
}

func TestF09RealWordcraftKeepsOriginalAndWritesMarkdown(t *testing.T) {
	cli := os.Getenv("TOGAVSU_WORDCRAFT_CLI")
	if cli == "" {
		t.Skip("TOGAVSU_WORDCRAFT_CLI is not set")
	}
	e := newEnv(t)
	e.svc.d.Docs = WordcraftCLI{Path: cli}
	docx := splitOfficeDocx(t)
	word := e.upload(e.staff, e.open, "office.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", docx)
	e.drain()
	if got := downloadBytes(t, e, word); !bytes.Equal(got, docx) {
		t.Fatal("Doc Tender rewrote the original Office file")
	}
	_, md := e.markdown(e.attorney, word.ID)
	if !strings.Contains(md, "Office") || strings.Contains(md, "Off ice") {
		t.Fatalf("application markdown from real Wordcraft:\n%s", md)
	}
}

func TestF09XLSXStoredNumberLimitCoversAnyUnformattedAmount(t *testing.T) {
	for _, amounts := range [][3]string{
		{"230", "45", "$230.00"},
		{"231", "46", "$231.00"},
		{"1250.50", "9.75", "$1,250.50"},
	} {
		plain := currencyXLSXAmounts(t, amounts[0], amounts[1], false)
		sheets, err := readXLSX(plain)
		if err != nil {
			t.Fatal(err)
		}
		if sheets[0].CurrencyLimit != storedNumberLimit {
			t.Fatalf("unstyled amounts %s/%s: %q", amounts[0], amounts[1], sheets[0].CurrencyLimit)
		}
		got := sheetOriginalText(sheets[0].Rows)
		if strings.Contains(got, "$"+amounts[0]) || strings.Contains(got, "$"+amounts[1]) {
			t.Fatalf("unstyled amounts invented currency: %q", got)
		}
		if !strings.Contains(got, amounts[0]) || !strings.Contains(got, amounts[1]) {
			t.Fatalf("unstyled amounts lost stored numbers: %q", got)
		}

		styled := currencyXLSXAmounts(t, amounts[0], amounts[1], true)
		sheets, err = readXLSX(styled)
		if err != nil {
			t.Fatal(err)
		}
		if sheets[0].CurrencyLimit != "" {
			t.Fatalf("styled amounts %s/%s reported a false conversion limit: %q", amounts[0], amounts[1], sheets[0].CurrencyLimit)
		}
		got = sheetOriginalText(sheets[0].Rows)
		if sheets[0].Rows[1][1] != amounts[2] {
			t.Fatalf("styled amount %s: want %q in %q", amounts[0], amounts[2], got)
		}
	}

	missing := currencyXLSXAmounts(t, "231", "46", false)
	sheets, err := readXLSX(missing)
	if err != nil {
		t.Fatal(err)
	}
	if sheets[0].CurrencyLimit != storedNumberLimit {
		t.Fatalf("missing styles.xml: %q", sheets[0].CurrencyLimit)
	}

	unknown := currencyXLSXWithStylesAmounts(t, "1250.50", "46", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><cellXfs count="1"><xf numFmtId="0"/></cellXfs></styleSheet>`, ` s="9"`)
	sheets, err = readXLSX(unknown)
	if err != nil {
		t.Fatal(err)
	}
	if sheets[0].CurrencyLimit != storedNumberLimit {
		t.Fatalf("unknown style index: %q", sheets[0].CurrencyLimit)
	}

	locale := currencyXLSXWithStylesAmounts(t, "231", "46", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="[$-409]0"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err = readXLSX(locale)
	if err != nil {
		t.Fatal(err)
	}
	got := sheetOriginalText(sheets[0].Rows)
	if strings.Contains(got, "$231") || strings.Contains(got, "$46") {
		t.Fatalf("locale-only format invented currency: %q", got)
	}
	if !strings.Contains(got, "231") || !strings.Contains(got, "46") {
		t.Fatalf("locale-only format lost stored numbers: %q", got)
	}
	if sheets[0].CurrencyLimit != "" {
		t.Fatalf("locale-only explicit format reported a false conversion limit: %q", sheets[0].CurrencyLimit)
	}
}

func currencyXLSXAmounts(t *testing.T, a, b string, styled bool) []byte {
	t.Helper()
	style := ""
	styles := ""
	if styled {
		style = ` s="1"`
		styles = `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0.00"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`
	}
	return currencyXLSXWithStylesAmounts(t, a, b, styles, style)
}

func currencyXLSXWithStylesAmounts(t *testing.T, a, b, styles, styleAttr string) []byte {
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
	if styles != "" {
		add("xl/styles.xml", styles)
	}
	add("xl/worksheets/sheet1.xml", `<worksheet><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row><row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"`+styleAttr+`><v>`+a+`</v></c></row><row r="3"><c r="A3" t="s"><v>3</v></c><c r="B3"`+styleAttr+`><v>`+b+`</v></c></row></sheetData></worksheet>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestF09XLSXGeneralMalformedAndLocaleFormats(t *testing.T) {
	general := currencyXLSXWithStyles(t, `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><cellXfs count="1"><xf numFmtId="0"/></cellXfs></styleSheet>`, "")
	sheets, err := readXLSX(general)
	if err != nil {
		t.Fatal(err)
	}
	if sheets[0].CurrencyLimit != storedNumberLimit {
		t.Fatalf("General-format cells with styles.xml: %q", sheets[0].CurrencyLimit)
	}
	if got := sheetOriginalText(sheets[0].Rows); strings.Contains(got, "$230") || !strings.Contains(got, "230") {
		t.Fatalf("General-format amounts %q", got)
	}

	malformed := currencyXLSXWithStyles(t, `<styleSheet`, "")
	sheets, err = readXLSX(malformed)
	if err != nil {
		t.Fatal(err)
	}
	if sheets[0].CurrencyLimit != storedNumberLimit {
		t.Fatalf("malformed styles.xml: %q", sheets[0].CurrencyLimit)
	}

	locale := currencyXLSXWithStyles(t, `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="[$-409]0"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err = readXLSX(locale)
	if err != nil {
		t.Fatal(err)
	}
	got := sheetOriginalText(sheets[0].Rows)
	if strings.Contains(got, "$230") || strings.Contains(got, "$45") {
		t.Fatalf("locale-only format invented currency: %q", got)
	}
	if !strings.Contains(got, "230") || !strings.Contains(got, "45") {
		t.Fatalf("locale-only format lost stored numbers: %q", got)
	}

	styled := currencyXLSX(t, true)
	sheets, err = readXLSX(styled)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "$230") || !strings.Contains(got, "$45") {
		t.Fatalf("styled currency lost $230 or $45: %q", got)
	}

	localeCurrency := currencyXLSXWithStyles(t, `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="[$$-409]#,##0"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err = readXLSX(localeCurrency)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "$230") || !strings.Contains(got, "$45") {
		t.Fatalf("locale currency format lost $230 or $45: %q", got)
	}
}

func TestF09XLSXCurrencyKeepsStoredDecimalPrecision(t *testing.T) {
	three := currencyXLSXWithStylesAmounts(t, "230.456", "45.1", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0.000"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err := readXLSX(three)
	if err != nil {
		t.Fatal(err)
	}
	got := sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "$230.456") {
		t.Fatalf("three-decimal currency rounded stored 230.456: %q", got)
	}
	if sheets[0].CurrencyLimit != "" && strings.Contains(got, "$230.46") && !strings.Contains(got, "$230.456") {
		t.Fatalf("three-decimal currency reported a limit after rounding: %q %q", sheets[0].CurrencyLimit, got)
	}

	cents := currencyXLSXWithStylesAmounts(t, "230", "230.45", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0.00"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err = readXLSX(cents)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "$230.00") || !strings.Contains(got, "$230.45") {
		t.Fatalf("two-decimal currency lost $230.00 or $230.45: %q", got)
	}

	whole := currencyXLSXWithStylesAmounts(t, "230", "45", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err = readXLSX(whole)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "$230") || !strings.Contains(got, "$45") {
		t.Fatalf("integer currency lost $230 or $45: %q", got)
	}

	frac := currencyXLSXWithStylesAmounts(t, "230.456", "45", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err = readXLSX(frac)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	kept := strings.Contains(got, "$230.456") || strings.Contains(got, "230.456")
	if !kept && sheets[0].CurrencyLimit == "" {
		t.Fatalf("integer currency silently rounded stored 230.456: %q limit %q", got, sheets[0].CurrencyLimit)
	}
	if strings.Contains(got, "$230") && !strings.Contains(got, "$230.456") && sheets[0].CurrencyLimit == "" {
		t.Fatalf("integer currency rounded 230.456 to $230 without a conversion limit: %q", got)
	}

	if got := formatSheetNumber("230.456", `"$"#,##0.000`); got != "$230.456" {
		t.Fatalf("formatSheetNumber three-decimal = %q", got)
	}
	if got := formatSheetNumber("230", `"$"#,##0.00`); got != "$230.00" {
		t.Fatalf("formatSheetNumber two-decimal whole = %q", got)
	}
	if got := formatSheetNumber("230.45", `"$"#,##0.00`); got != "$230.45" {
		t.Fatalf("formatSheetNumber two-decimal cents = %q", got)
	}
	if got := formatSheetNumber("230", `"$"#,##0`); got != "$230" {
		t.Fatalf("formatSheetNumber integer = %q", got)
	}
	if got := formatSheetNumber("45", `"$"#,##0`); got != "$45" {
		t.Fatalf("formatSheetNumber integer 45 = %q", got)
	}
}

func TestF09XLSXCurrencyExpandsScientificNotation(t *testing.T) {
	centsFmt := `"$"#,##0.00`
	threeFmt := `"$"#,##0.000`
	wholeFmt := `"$"#,##0`

	if got := formatSheetNumber("2.30E+2", centsFmt); got != "$230.00" {
		t.Fatalf("scientific 2.30E+2 with two-decimal currency = %q, want $230.00", got)
	}
	if got := formatSheetNumber("2.30456E+2", threeFmt); got != "$230.456" {
		t.Fatalf("scientific 2.30456E+2 with three-decimal currency = %q, want $230.456", got)
	}
	if got := formatSheetNumber("4.5e1", wholeFmt); got != "$45" {
		t.Fatalf("scientific 4.5e1 with integer currency = %q, want $45", got)
	}
	if got := formatSheetNumber("2.3E+2", wholeFmt); got != "$230" {
		t.Fatalf("scientific 2.3E+2 with integer currency = %q, want $230", got)
	}

	kept := formatSheetNumber("5E-3", centsFmt)
	if !strings.Contains(kept, "0.005") && !strings.Contains(kept, ".005") {
		t.Fatalf("scientific 5E-3 lost .005: %q", kept)
	}
	if kept == "$5.00" || kept == "$5E-3.00" || strings.Contains(kept, "5E-3") {
		t.Fatalf("scientific 5E-3 was formatted without expanding the exponent: %q", kept)
	}

	small := formatSheetNumber("1.23E-4", centsFmt)
	if !strings.Contains(small, "0.000123") && !strings.Contains(small, ".000123") {
		t.Fatalf("scientific 1.23E-4 lost stored precision: %q", small)
	}

	neg := formatSheetNumber("-2.30E+2", centsFmt)
	if !strings.Contains(neg, "230.00") || strings.Contains(neg, "2.30") && !strings.Contains(neg, "230.00") {
		t.Fatalf("negative scientific -2.30E+2 = %q, want expanded -230.00", neg)
	}
	if strings.Contains(neg, "2.30E") || strings.Contains(neg, "$2.30") && !strings.Contains(neg, "230") {
		t.Fatalf("negative scientific -2.30E+2 kept the unexpanded mantissa: %q", neg)
	}

	if got := formatSheetNumber("230.456", centsFmt); got != "$230.456" {
		if !strings.Contains(got, "230.456") {
			t.Fatalf("two-decimal currency silently rounded 230.456: %q", got)
		}
	}
	if got := formatSheetNumber("230.5", wholeFmt); !strings.Contains(got, "230.5") {
		t.Fatalf("integer currency silently rounded 230.5: %q", got)
	}

	cents := currencyXLSXWithStylesAmounts(t, "2.30E+2", "5E-3", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0.00"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err := readXLSX(cents)
	if err != nil {
		t.Fatal(err)
	}
	got := sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "$230.00") {
		t.Fatalf("styled workbook scientific 2.30E+2 lost $230.00: %q", got)
	}
	if strings.Contains(got, "$2.30") && !strings.Contains(got, "$230.00") {
		t.Fatalf("styled workbook formatted 2.30E+2 as $2.30: %q", got)
	}
	if !strings.Contains(got, "0.005") && !strings.Contains(got, ".005") {
		t.Fatalf("styled workbook scientific 5E-3 lost .005: %q", got)
	}

	three := currencyXLSXWithStylesAmounts(t, "2.30456E+2", "230.456", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0.000"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err = readXLSX(three)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "$230.456") {
		t.Fatalf("three-decimal currency lost $230.456 from scientific or stored decimals: %q", got)
	}

	negSheet := currencyXLSXWithStylesAmounts(t, "-2.30E+2", "4.5e1", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0.00"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err = readXLSX(negSheet)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "230.00") {
		t.Fatalf("styled workbook negative scientific lost expanded 230.00: %q", got)
	}
	if strings.Contains(got, "$2.30") && !strings.Contains(got, "230.00") {
		t.Fatalf("styled workbook formatted -2.30E+2 as $2.30: %q", got)
	}
	if !strings.Contains(got, "$45.00") && !strings.Contains(got, "45.00") {
		t.Fatalf("styled workbook scientific 4.5e1 lost 45.00: %q", got)
	}
}

func TestF09XLSXCurrencyBoundsExponentsAndTrimsWhitespace(t *testing.T) {
	centsFmt := `"$"#,##0.00`

	if got := formatSheetNumber(" 2.30E+2 ", centsFmt); got != "$230.00" {
		t.Fatalf("trimmed scientific 2.30E+2 = %q, want $230.00", got)
	}

	for _, raw := range []string{"1e-10000000", "1e1000000"} {
		got := formatSheetNumber(raw, centsFmt)
		if got != raw {
			t.Fatalf("unbounded exponent %s formatted as %q, want raw fallback", raw, got)
		}
		if len(got) > len(raw) {
			t.Fatalf("unbounded exponent %s expanded to length %d", raw, len(got))
		}
	}

	sheet := currencyXLSXWithStylesAmounts(t, "1e-10000000", "1e1000000", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0.00"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err := readXLSX(sheet)
	if err != nil {
		t.Fatal(err)
	}
	got := sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "1e-10000000") || !strings.Contains(got, "1e1000000") {
		t.Fatalf("unbounded exponents were rewritten: %q", got)
	}
	if strings.Contains(got, "$0.00") || strings.Contains(got, "$1") && strings.Contains(got, strings.Repeat("0", 64)) {
		t.Fatalf("unbounded exponents were expanded into a huge currency string: %q", got)
	}
	if sheets[0].CurrencyLimit == "" {
		t.Fatalf("unbounded exponents recorded no conversion limit: %q", got)
	}

	padded := currencyXLSXWithStylesAmounts(t, " 2.30E+2 ", "45", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0.00"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`, ` s="1"`)
	sheets, err = readXLSX(padded)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "$230.00") {
		t.Fatalf("styled workbook padded scientific 2.30E+2 lost $230.00: %q", got)
	}
}

func TestF09XLSXPreservesCurrencyIdentifiers(t *testing.T) {
	cases := []struct {
		name   string
		format string
		want   string
	}{
		{name: "quoted NZ dollar", format: `"NZ$"#,##0.00`, want: "NZ$230.00"},
		{name: "quoted Brazilian real", format: `"R$"#,##0.00`, want: "R$230.00"},
		{name: "quoted US dollar prefix", format: `"US$"#,##0.00`, want: "US$230.00"},
		{name: "quoted CAD with space", format: `"CAD "#,##0.00`, want: "CAD 230.00"},
		{name: "bracketed NZ dollar", format: `[$NZ$-1409]#,##0.00`, want: "NZ$230.00"},
		{name: "bracketed euro", format: `[$€-407]#,##0.00`, want: "€230.00"},
		{name: "bracketed dollar", format: `[$$-409]#,##0.00`, want: "$230.00"},
		{name: "unquoted dollar", format: `$#,##0.00`, want: "$230.00"},
		{name: "escaped dollar", format: `\$#,##0.00`, want: "$230.00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatSheetNumber("230", tc.format); got != tc.want {
				t.Fatalf("formatSheetNumber(230, %q) = %q, want %q", tc.format, got, tc.want)
			}
			if got := formatSheetNumber("230", tc.format); got == "$230.00" && tc.want != "$230.00" {
				t.Fatalf("formatSheetNumber substituted a bare dollar for %q: %q", tc.format, got)
			}
			if !sheetFormatHasCurrency(tc.format) {
				t.Fatalf("sheetFormatHasCurrency(%q) = false, want true", tc.format)
			}
			sheet := currencyXLSXWithStylesAmounts(t, "230", "45", currencyFormatStylesXML(tc.format), ` s="1"`)
			sheets, err := readXLSX(sheet)
			if err != nil {
				t.Fatal(err)
			}
			got := sheetOriginalText(sheets[0].Rows)
			if !strings.Contains(got, tc.want) {
				t.Fatalf("extracted %q lost %s: %q", tc.format, tc.want, got)
			}
			if tc.want != "$230.00" && strings.Contains(got, "$230.00") && !strings.Contains(got, tc.want) {
				t.Fatalf("extracted %q substituted a bare dollar: %q", tc.format, got)
			}
			if sheets[0].CurrencyLimit != "" {
				t.Fatalf("supported currency %q reported a conversion limit: %q", tc.format, sheets[0].CurrencyLimit)
			}
		})
	}

	if got := formatSheetNumber("230", `[$-409]0`); got != "230" {
		t.Fatalf("locale-only format = %q, want 230", got)
	}
	if sheetFormatHasCurrency(`[$-409]0`) {
		t.Fatal("locale-only [$-409]0 was treated as currency")
	}
	locale := currencyXLSXWithStylesAmounts(t, "230", "45", currencyFormatStylesXML(`[$-409]0`), ` s="1"`)
	sheets, err := readXLSX(locale)
	if err != nil {
		t.Fatal(err)
	}
	got := sheetOriginalText(sheets[0].Rows)
	if strings.Contains(got, "$230") || strings.Contains(got, "$45") {
		t.Fatalf("locale-only format invented currency: %q", got)
	}
	if !strings.Contains(got, "230") || !strings.Contains(got, "45") {
		t.Fatalf("locale-only format lost stored numbers: %q", got)
	}
	if sheets[0].CurrencyLimit != "" {
		t.Fatalf("locale-only format reported a false conversion limit: %q", sheets[0].CurrencyLimit)
	}
}

func TestF09XLSXUnsupportedCurrencyKeepsStoredNumberAndLimit(t *testing.T) {
	limit := "conversion limit: currency formatting was stored with the workbook but not applied"
	for _, format := range []string{`#,##0.00"NZ$"`, `#,##0.00 [$€-407]`, `"USD "$#,##0.00`} {
		t.Run(format, func(t *testing.T) {
			if got := formatSheetNumber("230", format); got != "230" {
				t.Fatalf("unsupported currency %q formatted as %q, want stored 230", format, got)
			}
			if got := formatSheetNumber("230", format); strings.Contains(got, "$230") {
				t.Fatalf("unsupported currency %q substituted a dollar amount: %q", format, got)
			}
			if !sheetFormatHasCurrency(format) {
				t.Fatalf("sheetFormatHasCurrency(%q) = false, want true so the conversion limit is recorded", format)
			}
			sheet := currencyXLSXWithStylesAmounts(t, "230", "45", currencyFormatStylesXML(format), ` s="1"`)
			sheets, err := readXLSX(sheet)
			if err != nil {
				t.Fatal(err)
			}
			got := sheetOriginalText(sheets[0].Rows)
			if !strings.Contains(got, "230") || !strings.Contains(got, "45") {
				t.Fatalf("unsupported currency %q lost stored numbers: %q", format, got)
			}
			if strings.Contains(got, "$230.00") || strings.Contains(got, "$45.00") || strings.Contains(got, "$230") || strings.Contains(got, "$45") {
				t.Fatalf("unsupported currency %q silently became dollars: %q", format, got)
			}
			if sheets[0].CurrencyLimit != limit {
				t.Fatalf("unsupported currency %q limit %q, want %q", format, sheets[0].CurrencyLimit, limit)
			}
		})
	}
}

func currencyFormatStylesXML(format string) string {
	escaped := strings.ReplaceAll(format, `"`, `&quot;`)
	return `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="` + escaped + `"/></numFmts><cellXfs count="2"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/></cellXfs></styleSheet>`
}

func currencyXLSXWithStyles(t *testing.T, styles, styleAttr string) []byte {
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
	add("xl/styles.xml", styles)
	add("xl/worksheets/sheet1.xml", `<worksheet><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row><row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"`+styleAttr+`><v>230</v></c></row><row r="3"><c r="A3" t="s"><v>3</v></c><c r="B3"`+styleAttr+`><v>45</v></c></row></sheetData></worksheet>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestF09XLSXQuotedLabelsAreNotCurrency(t *testing.T) {
	for _, format := range []string{
		`"SKU "#,##0`, `"QTY "#,##0`, `#,##0" PCS"`, `#,##0" HRS"`, `"BOX "#,##0`,
		`"XXX "#,##0`, `"XTS "#,##0`,
	} {
		t.Run(format, func(t *testing.T) {
			if sheetFormatHasCurrency(format) {
				t.Fatalf("sheetFormatHasCurrency(%q) = true, want false", format)
			}
			if got := formatSheetNumber("230", format); got != "230" {
				t.Fatalf("formatSheetNumber(230, %q) = %q, want 230", format, got)
			}
			sheet := currencyXLSXWithStylesAmounts(t, "230", "45", currencyFormatStylesXML(format), ` s="1"`)
			sheets, err := readXLSX(sheet)
			if err != nil {
				t.Fatal(err)
			}
			got := sheetOriginalText(sheets[0].Rows)
			if !strings.Contains(got, "230") || !strings.Contains(got, "45") {
				t.Fatalf("quoted label format %q lost stored numbers: %q", format, got)
			}
			if strings.Contains(got, "SKU 230") || strings.Contains(got, "QTY 230") || strings.Contains(got, "230 PCS") {
				t.Fatalf("quoted label format %q rewrote stored numbers: %q", format, got)
			}
			if sheets[0].CurrencyLimit != "" {
				t.Fatalf("quoted label format %q emitted a false currency conversion warning: %q", format, sheets[0].CurrencyLimit)
			}
		})
	}
}

func TestF09XLSXCurrencyAllowlistAndLocaleIdentifiers(t *testing.T) {
	cases := []struct {
		format string
		want   string
		has    bool
	}{
		{format: `"CAD "#,##0.00`, want: "CAD 230.00", has: true},
		{format: `"NZ$"#,##0.00`, want: "NZ$230.00", has: true},
		{format: `"R$"#,##0.00`, want: "R$230.00", has: true},
		{format: `[$NZ$-1409]#,##0.00`, want: "NZ$230.00", has: true},
		{format: `[$€-407]#,##0.00`, want: "€230.00", has: true},
		{format: `[$$-409]#,##0.00`, want: "$230.00", has: true},
		{format: `[$-409]0`, want: "230", has: false},
	}
	for _, tc := range cases {
		t.Run(tc.format, func(t *testing.T) {
			if got := sheetFormatHasCurrency(tc.format); got != tc.has {
				t.Fatalf("sheetFormatHasCurrency(%q) = %v, want %v", tc.format, got, tc.has)
			}
			if got := formatSheetNumber("230", tc.format); got != tc.want {
				t.Fatalf("formatSheetNumber(230, %q) = %q, want %q", tc.format, got, tc.want)
			}
			sheet := currencyXLSXWithStylesAmounts(t, "230", "45", currencyFormatStylesXML(tc.format), ` s="1"`)
			sheets, err := readXLSX(sheet)
			if err != nil {
				t.Fatal(err)
			}
			got := sheetOriginalText(sheets[0].Rows)
			if tc.has {
				if !strings.Contains(got, tc.want) {
					t.Fatalf("extracted %q lost %s: %q", tc.format, tc.want, got)
				}
				if sheets[0].CurrencyLimit != "" {
					t.Fatalf("supported currency %q reported a conversion limit: %q", tc.format, sheets[0].CurrencyLimit)
				}
				return
			}
			if strings.Contains(got, "$230") || strings.Contains(got, "$45") {
				t.Fatalf("locale-only format invented currency: %q", got)
			}
			if !strings.Contains(got, "230") || !strings.Contains(got, "45") {
				t.Fatalf("locale-only format lost stored numbers: %q", got)
			}
			if sheets[0].CurrencyLimit != "" {
				t.Fatalf("locale-only format reported a false conversion limit: %q", sheets[0].CurrencyLimit)
			}
		})
	}
}

func TestF09XLSXMultiSectionCurrencyFormatsStayRawWithLimit(t *testing.T) {
	limit := "conversion limit: currency formatting was stored with the workbook but not applied"
	cases := []struct {
		name   string
		format string
		raw    string
		has    bool
	}{
		{name: "negative uses later currency section", format: `"NZ$"#,##0.00;[Red]("US$"#,##0.00)`, raw: "-230", has: true},
		{name: "currency only in negative section", format: `0.00;[Red]("NZ$"#,##0.00)`, raw: "-230", has: true},
		{name: "conditional currency section", format: `[>1000]"NZ$"#,##0.00;0.00`, raw: "230", has: true},
		{name: "zero text section", format: `"NZ$"#,##0.00;-"NZ$"#,##0.00;"none"`, raw: "0", has: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sheetFormatHasCurrency(tc.format); got != tc.has {
				t.Fatalf("sheetFormatHasCurrency(%q) = %v, want %v", tc.format, got, tc.has)
			}
			if got := formatSheetNumber(tc.raw, tc.format); got != tc.raw {
				t.Fatalf("formatSheetNumber(%s, %q) = %q, want raw %s", tc.raw, tc.format, got, tc.raw)
			}
			if got := formatSheetNumber(tc.raw, tc.format); strings.Contains(got, "NZ$") || strings.Contains(got, "US$") {
				t.Fatalf("multi-section format %q applied a currency identifier to %s: %q", tc.format, tc.raw, got)
			}
			sheet := currencyXLSXWithStylesAmounts(t, tc.raw, tc.raw, currencyFormatStylesXML(tc.format), ` s="1"`)
			sheets, err := readXLSX(sheet)
			if err != nil {
				t.Fatal(err)
			}
			got := sheetOriginalText(sheets[0].Rows)
			if !strings.Contains(got, tc.raw) {
				t.Fatalf("multi-section format %q lost stored %s: %q", tc.format, tc.raw, got)
			}
			if strings.Contains(got, "NZ$") || strings.Contains(got, "US$") {
				t.Fatalf("multi-section format %q applied currency in extracted text: %q", tc.format, got)
			}
			if sheets[0].CurrencyLimit != limit {
				t.Fatalf("multi-section format %q limit %q, want %q", tc.format, sheets[0].CurrencyLimit, limit)
			}
		})
	}
}

func TestF09XLSXPaddingEuroIsNotCurrency(t *testing.T) {
	format := `_€0.00`
	if sheetFormatHasCurrency(format) {
		t.Fatalf("sheetFormatHasCurrency(%q) = true, want false", format)
	}
	if got := formatSheetNumber("230", format); got != "230" {
		t.Fatalf("formatSheetNumber(230, %q) = %q, want 230", format, got)
	}
	sheet := currencyXLSXWithStylesAmounts(t, "230", "45", currencyFormatStylesXML(format), ` s="1"`)
	sheets, err := readXLSX(sheet)
	if err != nil {
		t.Fatal(err)
	}
	got := sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "230") || !strings.Contains(got, "45") {
		t.Fatalf("padding format lost stored numbers: %q", got)
	}
	if strings.Contains(got, "€230") || strings.Contains(got, "€45") {
		t.Fatalf("padding euro was treated as currency: %q", got)
	}
	if sheets[0].CurrencyLimit != "" {
		t.Fatalf("padding euro emitted a conversion warning: %q", sheets[0].CurrencyLimit)
	}
}

func TestF09XLSXOverflowScientificCurrencyKeepsLimit(t *testing.T) {
	if !sheetNumericValue("1e1000000") {
		t.Fatal(`sheetNumericValue("1e1000000") = false, want true for overflow scientific notation`)
	}
	if sheetNumericValue("Inf") || sheetNumericValue("NaN") || sheetNumericValue("+Inf") || sheetNumericValue("-Inf") {
		t.Fatal("literal Inf/NaN words were treated as sheet numbers")
	}
	format := `"$"#,##0.00`
	if got := formatSheetNumber("1e1000000", format); got != "1e1000000" {
		t.Fatalf("overflow scientific currency formatted as %q, want raw 1e1000000", got)
	}
	styled := currencyXLSXWithStylesAmounts(t, "1e1000000", "1e1000000", currencyFormatStylesXML(format), ` s="1"`)
	sheets, err := readXLSX(styled)
	if err != nil {
		t.Fatal(err)
	}
	got := sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "1e1000000") {
		t.Fatalf("styled overflow scientific lost stored 1e1000000: %q", got)
	}
	if sheets[0].CurrencyLimit != "conversion limit: currency formatting was stored with the workbook but not applied" {
		t.Fatalf("styled overflow scientific limit %q", sheets[0].CurrencyLimit)
	}

	plain := currencyXLSXWithStylesAmounts(t, "1e1000000", "1e1000000", "", "")
	sheets, err = readXLSX(plain)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "1e1000000") {
		t.Fatalf("unstyled overflow scientific lost stored 1e1000000: %q", got)
	}
	if sheets[0].CurrencyLimit != storedNumberLimit {
		t.Fatalf("unstyled overflow scientific limit %q, want %q", sheets[0].CurrencyLimit, storedNumberLimit)
	}
}

func TestF09XLSXPaddedNumericValuesKeepConversionLimits(t *testing.T) {
	currencyLimit := "conversion limit: currency formatting was stored with the workbook but not applied"
	centsFmt := `"$"#,##0.00`
	negCurrencyFmt := `0.00;[Red]("NZ$"#,##0.00)`

	for _, raw := range []string{" 1e1000000 ", " -230 ", " 2.30E+2 "} {
		if !sheetNumericValue(raw) {
			t.Fatalf("sheetNumericValue(%q) = false, want true for a padded sheet number", raw)
		}
	}
	if sheetNumericValue(" Inf ") || sheetNumericValue(" NaN ") || sheetNumericValue(" +Inf ") || sheetNumericValue(" -nan ") {
		t.Fatal("padded Inf/NaN words were treated as sheet numbers")
	}

	if got := formatSheetNumber(" 1e1000000 ", centsFmt); got != " 1e1000000 " {
		t.Fatalf("padded overflow scientific formatted as %q, want raw padded value", got)
	}
	overflow := currencyXLSXOneCell(t, " 1e1000000 ", currencyFormatStylesXML(centsFmt), ` s="1"`)
	sheets, err := readXLSX(overflow)
	if err != nil {
		t.Fatal(err)
	}
	got := sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "1e1000000") {
		t.Fatalf("padded overflow scientific lost stored number: %q", got)
	}
	if strings.Contains(got, "$") {
		t.Fatalf("padded overflow scientific invented currency: %q", got)
	}
	if sheets[0].CurrencyLimit != currencyLimit {
		t.Fatalf("padded overflow scientific limit %q, want %q", sheets[0].CurrencyLimit, currencyLimit)
	}

	if got := formatSheetNumber(" -230 ", negCurrencyFmt); got != " -230 " {
		t.Fatalf("padded negative multi-section currency formatted as %q, want raw padded value", got)
	}
	if !sheetFormatHasCurrency(negCurrencyFmt) {
		t.Fatalf("sheetFormatHasCurrency(%q) = false, want true", negCurrencyFmt)
	}
	neg := currencyXLSXOneCell(t, " -230 ", currencyFormatStylesXML(negCurrencyFmt), ` s="1"`)
	sheets, err = readXLSX(neg)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "-230") {
		t.Fatalf("padded negative currency lost stored number: %q", got)
	}
	if strings.Contains(got, "NZ$") || strings.Contains(got, "$230") {
		t.Fatalf("padded negative currency applied formatting: %q", got)
	}
	if sheets[0].CurrencyLimit != currencyLimit {
		t.Fatalf("padded negative currency limit %q, want %q", sheets[0].CurrencyLimit, currencyLimit)
	}

	general := currencyXLSXOneCell(t, " 2.30E+2 ", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><cellXfs count="1"><xf numFmtId="0"/></cellXfs></styleSheet>`, "")
	sheets, err = readXLSX(general)
	if err != nil {
		t.Fatal(err)
	}
	got = sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "2.30E+2") {
		t.Fatalf("padded General scientific lost stored number: %q", got)
	}
	if sheets[0].CurrencyLimit != storedNumberLimit {
		t.Fatalf("padded General scientific limit %q, want %q", sheets[0].CurrencyLimit, storedNumberLimit)
	}
}

func TestF09XLSXFourthTextSectionIsNotCurrency(t *testing.T) {
	format := `0.00;-0.00;0;"USD "@`
	if sheetFormatHasCurrency(format) {
		t.Fatalf("sheetFormatHasCurrency(%q) = true, want false because the fourth section is text-only", format)
	}
	if got := formatSheetNumber("230", format); got != "230" {
		t.Fatalf("formatSheetNumber(230, %q) = %q, want 230", format, got)
	}
	if !sheetFormatHasCurrency(`0.00;[Red]("NZ$"#,##0.00)`) {
		t.Fatal(`sheetFormatHasCurrency("0.00;[Red](\"NZ$\"#,##0.00)") = false, want true for currency in the second numeric section`)
	}

	sheet := currencyXLSXOneCell(t, "230", currencyFormatStylesXML(format), ` s="1"`)
	sheets, err := readXLSX(sheet)
	if err != nil {
		t.Fatal(err)
	}
	got := sheetOriginalText(sheets[0].Rows)
	if !strings.Contains(got, "230") {
		t.Fatalf("text-section format lost stored 230: %q", got)
	}
	if strings.Contains(got, "USD") || strings.Contains(got, "$230") {
		t.Fatalf("text-section format applied currency to a numeric cell: %q", got)
	}
	if sheets[0].CurrencyLimit == "conversion limit: currency formatting was stored with the workbook but not applied" || strings.Contains(sheets[0].CurrencyLimit, "currency formatting was stored") {
		t.Fatalf("text-section format emitted a false currency conversion warning: %q", sheets[0].CurrencyLimit)
	}
}

func TestF09XLSXUnrenderedCurrencyLiteralsKeepStoredNumberAndLimit(t *testing.T) {
	limit := "conversion limit: currency formatting was stored with the workbook but not applied"
	for _, format := range []string{
		`("NZ$"#,##0.00)`,
		`("$"#,##0.00)`,
		`"NZ$"#,##0.00)`,
		`"NZ$"#,##0.00" ea"`,
		`"$"#,##0,`,
		`"$"#,##0.00%`,
		`+"NZ$"#,##0.00`,
		`"NZ$" #,##0.00`,
		`"NZ$"#,##0.00 `,
		`"NZ$"#,##0.00*x`,
		`*€"NZ$"#,##0.00`,
		`"NZ$"#,##0.00_)`,
		`"NZ$"0000.00`,
		`"NZ$"???.00`,
		`"$"#,###.00`,
		`"$"#,##0.##`,
		`"$"#,##0.0?`,
		`"$"#,##0.`,
		`"$"0.00E+00`,
		`"$"0.00[h]`,
		`"$"0.00" "`,
		`"CAD  "0.00`,
		`#,##0.00" XCG"`,
		`#,##0.00" ZWG"`,
		`[$NZ$-1409-extra]#,##0.00`,
		`";";0;"NZ$"0.00`,
		`0\;;0;"NZ$"0.00`,
	} {
		t.Run(format, func(t *testing.T) {
			if got := formatSheetNumber("230", format); got != "230" {
				t.Fatalf("unrendered currency format %q formatted as %q, want stored 230", format, got)
			}
			if got := formatSheetNumber("230", format); strings.Contains(got, "NZ$230") || strings.Contains(got, "$230") {
				t.Fatalf("unrendered currency format %q silently applied currency: %q", format, got)
			}
			if !sheetFormatHasCurrency(format) {
				t.Fatalf("sheetFormatHasCurrency(%q) = false, want true so the conversion limit is recorded", format)
			}
			sheet := currencyXLSXOneCell(t, "230", currencyFormatStylesXML(format), ` s="1"`)
			sheets, err := readXLSX(sheet)
			if err != nil {
				t.Fatal(err)
			}
			got := sheetOriginalText(sheets[0].Rows)
			if got != "230" {
				t.Fatalf("unrendered currency format %q lost stored 230: %q", format, got)
			}
			if strings.Contains(got, "NZ$230.00") || strings.Contains(got, "$230.00") || strings.Contains(got, "$230") || strings.Contains(got, "NZ$230") {
				t.Fatalf("unrendered currency format %q silently became a formatted amount: %q", format, got)
			}
			if sheets[0].CurrencyLimit != limit {
				t.Fatalf("unrendered currency format %q limit %q, want %q", format, sheets[0].CurrencyLimit, limit)
			}
		})
	}
}

func currencyXLSXOneCell(t *testing.T, value, styles, styleAttr string) []byte {
	t.Helper()
	return currencyXLSXRow(t, styles, `<c r="A1"`+styleAttr+`><v>`+value+`</v></c>`)
}

func currencyXLSXRow(t *testing.T, styles, cells string) []byte {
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
	if styles != "" {
		add("xl/styles.xml", styles)
	}
	add("xl/worksheets/sheet1.xml", `<worksheet><sheetData><row r="1">`+cells+`</row></sheetData></worksheet>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestF09XLSXCurrencyDisplay(t *testing.T) {
	for _, tc := range []struct{ raw, format, want string }{
		{"1234", `"$"#,##0.00`, "$1,234.00"},
		{"1234567", `"$"#,##0`, "$1,234,567"},
		{"-230", `"$"#,##0.00`, "-$230.00"},
		{"-1.2345678E+6", `"NZ$"#,##0.00`, "-NZ$1,234,567.80"},
		{"1234", `"CAD "0.00`, "CAD 1234.00"},
		{"230", `"XCG "#,##0.00`, "XCG 230.00"},
		{"230", `"ZWG "#,##0.00`, "ZWG 230.00"},
		{"0", `[$€-407]#,##0.00`, "€0.00"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			if got := formatSheetNumber(tc.raw, tc.format); got != tc.want {
				t.Fatalf("formatSheetNumber(%q, %q) = %q, want %q", tc.raw, tc.format, got, tc.want)
			}
			data := currencyXLSXOneCell(t, tc.raw, currencyFormatStylesXML(tc.format), ` s="1"`)
			sheets, err := readXLSX(data)
			if err != nil {
				t.Fatal(err)
			}
			if got := sheets[0].Rows[0][0]; got != tc.want || sheets[0].CurrencyLimit != "" {
				t.Fatalf("extracted %q, limit %q, want %q without a limit", got, sheets[0].CurrencyLimit, tc.want)
			}
		})
	}
}

func TestF09XLSXExcessCurrencyPrecisionReportsLimit(t *testing.T) {
	const format = `"$"#,##0.00`
	for _, tc := range []struct{ raw, want string }{
		{"230.456", "230.456"},
		{"5E-3", "0.005"},
	} {
		data := currencyXLSXOneCell(t, tc.raw, currencyFormatStylesXML(format), ` s="1"`)
		sheets, err := readXLSX(data)
		if err != nil {
			t.Fatal(err)
		}
		if got := sheets[0].Rows[0][0]; got != tc.want || sheets[0].CurrencyLimit != "conversion limit: currency formatting was stored with the workbook but not applied" {
			t.Fatalf("extracted %q, limit %q, want %q with the currency warning", got, sheets[0].CurrencyLimit, tc.want)
		}
	}
}

func TestF09XLSXSheetKeepsBothNumberLimits(t *testing.T) {
	const currency = `<c s="1"><v> -230 </v></c>`
	const general = `<c s="0"><v> 2.30E+2 </v></c>`
	const want = "conversion limit: currency formatting was stored with the workbook but not applied; " + storedNumberLimit
	styles := currencyFormatStylesXML(`0.00;[Red]("NZ$"#,##0.00)`)
	for _, cells := range []string{currency + general, general + currency, currency + general + currency + general} {
		w := &work{file: files.FileView{Name: "fees.xlsx"}, data: currencyXLSXRow(t, styles, cells)}
		units, pre, err := new(Service).sheetUnits(w)
		if err != nil || pre != nil || len(units) != 1 {
			t.Fatalf("sheetUnits: %d units, precheck %v, error %v", len(units), pre, err)
		}
		u, err := units[0].Run(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if _, notes, ok := strings.Cut(u.CheckResult, "; "); !ok || notes != want {
			t.Errorf("cells %s: CheckResult %q, want notes %q", cells, u.CheckResult, want)
		}
		if !strings.Contains(u.Text, "| -230 |") || !strings.Contains(u.Text, "| 2.30E+2 |") {
			t.Errorf("lost stored numbers in %q", u.Text)
		}
	}
}
