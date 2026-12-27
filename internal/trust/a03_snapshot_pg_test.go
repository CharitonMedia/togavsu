package trust

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A03: a signed reconciliation keeps its frozen figures, matches and report.
// The worksheet after sign-off shows current figures, labeled as current, and
// links the exact signed version. A later posting, including offsetting entries
// with no net change, requires review. Synthetic fixtures only.

const (
	a03SignedCents   int64 = 36025
	a03PostingCents  int64 = 1505
	a03CurrentCents  int64 = 34520
	a03End                 = "2026-11-30"
	a03DepositOn           = "2026-11-15"
	a03PostingOn           = "2026-11-20"
	a03ReviewPhrase        = "review"
	a03CurrentPhrase       = "Current figures"
)

func a03Sign360(t *testing.T, e *env) (Signoff, []byte, *fakeReports) {
	t.Helper()
	f := e.withReports()
	dep := e.in(TypeDeposit, a03SignedCents)
	dep.Description, dep.EffectiveOn, dep.Method, dep.CheckNumber = "Synthetic retainer", a03DepositOn, "ach", ""
	posted := e.post(e.staff, dep)
	file := ofxFile(a03End, "360.25", ofxLine{"A03-IN", a03DepositOn, "360.25", "Synthetic retainer", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}
	ws, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a03End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ws.Balanced || ws.BookCents != a03SignedCents || ws.ClientsCents != a03SignedCents || *ws.StatementBalanceCents != a03SignedCents {
		t.Fatalf("unsigned worksheet %+v", ws)
	}
	if posted.Entry.ID.IsZero() {
		t.Fatal("deposit was not stored")
	}
	rec := e.reconcile(e.attorney, a03End, a03SignedCents)
	so, err := e.sign(e.attorney, rec.ID, "")
	if err != nil || !so.Balanced || so.Version != 1 || so.Worksheet.BookCents != a03SignedCents {
		t.Fatalf("sign-off %+v %v", so, err)
	}
	pdf, _, err := e.svc.SignoffReport(e.ctx, e.accountant, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	return so, pdf, f
}

func a03PostSameDay(e *env, typ string, cents int64, desc, on, check string) Entry {
	e.t.Helper()
	in := e.in(typ, cents)
	in.Description, in.EffectiveOn, in.CheckNumber = desc, on, check
	who := e.staff
	if typ != TypeDeposit {
		who = e.attorney
	}
	return e.post(who, in).Entry
}

func a03SnapshotJSON(t *testing.T, e *env, recon domain.ID) []byte {
	t.Helper()
	var snap string
	if err := e.db.QueryRowContext(e.ctx, `SELECT snapshot FROM trust_reconciliation_signoffs WHERE reconciliation_id = $1 AND action = $2`, string(recon), signoffAction).Scan(&snap); err != nil {
		t.Fatal(err)
	}
	return []byte(snap)
}

func a03SnapshotBook(t *testing.T, snap []byte) int64 {
	t.Helper()
	var parsed signoffSnapshot
	if err := json.Unmarshal(snap, &parsed); err != nil {
		t.Fatal(err)
	}
	return parsed.Worksheet.BookCents
}

// The observed defect: a same-day $15.05 posting changed a signed $360.25
// worksheet to $345.20 while it still appeared signed.
func TestPGA03SameDayPostingLeavesSignedSnapshot(t *testing.T) {
	e := newEnv(t)
	so, firstPDF, _ := a03Sign360(t, e)
	before := a03SnapshotJSON(t, e, so.ReconciliationID)
	if a03SnapshotBook(t, before) != a03SignedCents {
		t.Fatalf("signed snapshot book %d", a03SnapshotBook(t, before))
	}

	a03PostSameDay(e, TypeWithdrawal, a03PostingCents, "Synthetic same-day withdrawal", a03PostingOn, "1505")

	live, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a03End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if live.BookCents != a03CurrentCents || live.ClientsCents != a03CurrentCents {
		t.Fatalf("current worksheet after $15.05 posting %+v", live)
	}
	if live.OutstandingOutCents != a03PostingCents || len(live.OutstandingOut) != 1 {
		t.Fatalf("same-day withdrawal should be outstanding on the current worksheet %+v", live.OutstandingOut)
	}

	kept, err := e.svc.ReconciliationSignoff(e.ctx, e.accountant, so.ReconciliationID)
	if err != nil || kept.Worksheet.BookCents != a03SignedCents || kept.Worksheet.ClientsCents != a03SignedCents || kept.Version != 1 {
		t.Fatalf("signed snapshot moved %+v %v", kept, err)
	}
	after := a03SnapshotJSON(t, e, so.ReconciliationID)
	if !bytes.Equal(before, after) {
		t.Fatalf("persisted snapshot changed after posting\nbefore %s\nafter %s", before, after)
	}
	pdf, _, err := e.svc.SignoffReport(e.ctx, e.accountant, so.ReconciliationID)
	if err != nil || !bytes.Equal(pdf, firstPDF) {
		t.Fatal("signed export is not byte-identical after the later posting")
	}
	csv, _, err := e.svc.ReportCSV(e.ctx, e.accountant, so.ReconciliationID, SectionSummary)
	if err != nil || !strings.Contains(string(csv), "360.25") || strings.Contains(string(csv), "345.20") {
		t.Fatalf("signed summary CSV %v\n%s", err, csv)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	wsPath := "/trust/bank/" + string(e.account) + "/worksheet?end=" + a03End
	code, page, _ := attorney.do("GET", wsPath, nil)
	text := string(page)
	if code != http.StatusOK {
		t.Fatalf("worksheet reload %d %s", code, page)
	}
	if !strings.Contains(text, "345.20") {
		t.Fatalf("worksheet does not show the current $345.20 figures: %s", page)
	}
	if !strings.Contains(text, a03CurrentPhrase) {
		t.Fatalf("worksheet does not label current figures: %s", page)
	}
	signedPath := "/trust/reconciliations/" + string(so.ReconciliationID)
	if !strings.Contains(text, signedPath) {
		t.Fatalf("worksheet does not link the exact signed version %s: %s", signedPath, page)
	}
	if !strings.Contains(strings.ToLower(text), a03ReviewPhrase) {
		t.Fatalf("changed figures do not require review: %s", page)
	}
	if strings.Contains(text, "Signed by Avery Attorney, version 1") && !strings.Contains(text, a03CurrentPhrase) {
		t.Fatalf("mutated worksheet still appears signed: %s", page)
	}

	code, signedPage, _ := attorney.do("GET", signedPath, nil)
	signedText := string(signedPage)
	if code != http.StatusOK || !strings.Contains(signedText, "Signed, version 1") || !strings.Contains(signedText, "360.25") {
		t.Fatalf("signed page after posting %d %s", code, signedPage)
	}
	if strings.Contains(signedText, "345.20") {
		t.Fatalf("signed reconciliation page shows the later posting: %s", signedPage)
	}
	if !strings.Contains(strings.ToLower(signedText), a03ReviewPhrase) {
		t.Fatalf("signed page does not require review after figures changed: %s", signedPage)
	}

	code, pdfPage, hdr := attorney.do("GET", signedPath+"/report", nil)
	if code != http.StatusOK || hdr.Get("Content-Type") != "application/pdf" || !bytes.Equal(pdfPage, firstPDF) {
		t.Fatalf("downloaded signed PDF changed %d %s", code, hdr.Get("Content-Type"))
	}
}

func TestPGA03UnchangedReloadKeepsSignedFigures(t *testing.T) {
	e := newEnv(t)
	so, firstPDF, _ := a03Sign360(t, e)
	live, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a03End, nil)
	if err != nil || live.BookCents != a03SignedCents || !live.Balanced {
		t.Fatalf("unchanged worksheet %+v %v", live, err)
	}
	pdf, kept, err := e.svc.SignoffReport(e.ctx, e.accountant, so.ReconciliationID)
	if err != nil || !bytes.Equal(pdf, firstPDF) || kept.Worksheet.BookCents != a03SignedCents {
		t.Fatalf("unchanged signed export %+v %v", kept, err)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	wsPath := "/trust/bank/" + string(e.account) + "/worksheet?end=" + a03End
	code, page, _ := attorney.do("GET", wsPath, nil)
	text := string(page)
	if code != http.StatusOK || !strings.Contains(text, "360.25") {
		t.Fatalf("unchanged worksheet %d %s", code, page)
	}
	if !strings.Contains(text, "Signed by Avery Attorney, version 1") {
		t.Fatalf("unchanged signed worksheet lost its sign-off: %s", page)
	}
	if strings.Contains(strings.ToLower(text), "changed since") {
		t.Fatalf("unchanged reload claimed a change: %s", page)
	}
	signedPath := "/trust/reconciliations/" + string(so.ReconciliationID)
	if !strings.Contains(text, signedPath) {
		t.Fatalf("unchanged worksheet does not link the signed version: %s", page)
	}
}

func TestPGA03OffsettingEntriesRequireReview(t *testing.T) {
	e := newEnv(t)
	so, firstPDF, _ := a03Sign360(t, e)
	before := a03SnapshotJSON(t, e, so.ReconciliationID)
	a03PostSameDay(e, TypeDeposit, a03PostingCents, "Synthetic offsetting deposit", a03PostingOn, "")
	a03PostSameDay(e, TypeWithdrawal, a03PostingCents, "Synthetic offsetting withdrawal", a03PostingOn, "1506")

	live, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a03End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if live.BookCents != a03SignedCents || live.ClientsCents != a03SignedCents {
		t.Fatalf("offsetting entries changed the net %+v", live)
	}
	if live.DepositsInTransitCents != a03PostingCents || live.OutstandingOutCents != a03PostingCents {
		t.Fatalf("offsetting entries missing from current outstanding lists %+v", live)
	}

	kept, err := e.svc.ReconciliationSignoff(e.ctx, e.accountant, so.ReconciliationID)
	if err != nil || kept.Worksheet.BookCents != a03SignedCents || len(kept.Worksheet.DepositsInTransit) != 0 || len(kept.Worksheet.OutstandingOut) != 0 {
		t.Fatalf("offsetting entries mutated the signed snapshot %+v %v", kept, err)
	}
	if !bytes.Equal(before, a03SnapshotJSON(t, e, so.ReconciliationID)) {
		t.Fatal("persisted snapshot changed after offsetting entries")
	}
	pdf, _, err := e.svc.SignoffReport(e.ctx, e.accountant, so.ReconciliationID)
	if err != nil || !bytes.Equal(pdf, firstPDF) {
		t.Fatal("signed export changed after offsetting entries")
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	code, page, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a03End, nil)
	text := string(page)
	if code != http.StatusOK {
		t.Fatalf("offsetting worksheet %d %s", code, page)
	}
	if !strings.Contains(text, "Synthetic offsetting deposit") || !strings.Contains(text, "Synthetic offsetting withdrawal") {
		t.Fatalf("current worksheet hides offsetting entries: %s", page)
	}
	if !strings.Contains(strings.ToLower(text), a03ReviewPhrase) {
		t.Fatalf("offsetting entries with no net change did not require review: %s", page)
	}
	if !strings.Contains(text, "/trust/reconciliations/"+string(so.ReconciliationID)) {
		t.Fatalf("offsetting worksheet does not link the signed version: %s", page)
	}
}

func TestPGA03ReopenAndResignKeepsHistory(t *testing.T) {
	e := newEnv(t)
	so, firstPDF, _ := a03Sign360(t, e)
	a03PostSameDay(e, TypeWithdrawal, a03PostingCents, "Synthetic same-day withdrawal", a03PostingOn, "1505")

	reopened, err := e.svc.ReopenReconciliation(e.ctx, e.admin, so.ReconciliationID, ReopenInput{Reason: "Synthetic review of the later posting"}, "")
	if err != nil {
		t.Fatal(err)
	}
	pdf, kept, err := e.svc.SignoffReport(e.ctx, e.accountant, so.ReconciliationID)
	if err != nil || !bytes.Equal(pdf, firstPDF) || !kept.Reopened || kept.Worksheet.BookCents != a03SignedCents {
		t.Fatalf("first report after reopen %+v %v", kept, err)
	}

	live, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a03End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if live.BookCents != a03CurrentCents || live.ClientsCents != a03CurrentCents || live.OutstandingOutCents != a03PostingCents || !live.Balanced {
		t.Fatalf("reopened worksheet with the later outstanding withdrawal %+v", live)
	}
	v2, err := e.sign(e.attorney, reopened.Reconciliation.ID, "")
	if err != nil || v2.Version != 2 || v2.Worksheet.BookCents != a03CurrentCents || !v2.Balanced {
		t.Fatalf("re-sign %+v %v", v2, err)
	}

	first, err := e.svc.ReconciliationSignoff(e.ctx, e.accountant, so.ReconciliationID)
	if err != nil || first.Worksheet.BookCents != a03SignedCents || !first.Reopened || first.Version != 1 {
		t.Fatalf("version 1 after re-sign %+v %v", first, err)
	}
	pdf, _, err = e.svc.SignoffReport(e.ctx, e.accountant, so.ReconciliationID)
	if err != nil || !bytes.Equal(pdf, firstPDF) {
		t.Fatal("version 1 export changed after re-sign")
	}

	list, err := e.svc.AccountSignoffs(e.ctx, e.accountant, e.account)
	if err != nil || len(list) != 2 || list[0].Version != 2 || list[1].Version != 1 || !list[1].Reopened {
		t.Fatalf("history %+v %v", list, err)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	code, page, _ := attorney.do("GET", "/trust/reconciliations/"+string(v2.ReconciliationID), nil)
	text := string(page)
	if code != http.StatusOK || !strings.Contains(text, "Signed, version 2") || !strings.Contains(text, "345.20") {
		t.Fatalf("version 2 page %d %s", code, page)
	}
	if !strings.Contains(text, `href="/trust/reconciliations/`+string(so.ReconciliationID)+`"`) || !strings.Contains(text, "Version 1") {
		t.Fatalf("version 2 page does not link version 1: %s", page)
	}
	code, page, _ = attorney.do("GET", "/trust/reconciliation", nil)
	hist := string(page)
	if code != http.StatusOK || !strings.Contains(hist, "Signed, version 2") || !strings.Contains(hist, "Version 1, reopened") {
		t.Fatalf("history page %d %s", code, page)
	}
	code, v2pdf, _ := attorney.do("GET", "/trust/reconciliations/"+string(v2.ReconciliationID)+"/report", nil)
	if code != http.StatusOK || bytes.Equal(v2pdf, firstPDF) || !bytes.Contains(v2pdf, []byte("345.20")) {
		t.Fatalf("version 2 report %d", code)
	}
}

func TestPGA03OutstandingAndUnmatchedLinesStayDistinct(t *testing.T) {
	e := newEnv(t)
	e.withReports()
	dep := e.in(TypeDeposit, 40000)
	dep.Description, dep.EffectiveOn, dep.Method, dep.CheckNumber = "Synthetic deposit", "2026-11-05", "ach", ""
	e.post(e.staff, dep)
	wd := e.in(TypeWithdrawal, 3975)
	wd.Description, wd.EffectiveOn, wd.CheckNumber = "Unpresented synthetic check", "2026-11-20", "1002"
	e.post(e.attorney, wd)
	file := ofxFile(a03End, "400.00", ofxLine{"A03-IN", "2026-11-05", "400.00", "Synthetic deposit", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-check.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}
	ws, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a03End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ws.Balanced || ws.BookCents != a03SignedCents || ws.OutstandingOutCents != 3975 || len(ws.UnmatchedBankLines) != 0 {
		t.Fatalf("outstanding-check worksheet %+v", ws)
	}
	rec := e.reconcile(e.attorney, a03End, 40000)
	so, err := e.sign(e.attorney, rec.ID, "")
	if err != nil || !so.Balanced || so.Worksheet.BookCents != a03SignedCents {
		t.Fatalf("sign with outstanding check %+v %v", so, err)
	}
	if so.Worksheet.ClientsCents != so.Worksheet.BookCents || *so.Worksheet.AdjustedBankCents != so.Worksheet.BookCents {
		t.Fatalf("three-way figures drifted at sign-off %+v", so.Worksheet)
	}

	a03PostSameDay(e, TypeWithdrawal, a03PostingCents, "Synthetic later withdrawal", a03PostingOn, "1505")
	live, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a03End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if live.BookCents != a03CurrentCents || live.OutstandingOutCents != 3975+a03PostingCents {
		t.Fatalf("current outstanding after later posting %+v", live)
	}
	kept, err := e.svc.ReconciliationSignoff(e.ctx, e.accountant, rec.ID)
	if err != nil || kept.Worksheet.OutstandingOutCents != 3975 || kept.Worksheet.BookCents != a03SignedCents {
		t.Fatalf("signed outstanding list moved %+v %v", kept, err)
	}

	extra := ofxFile(a03End, "400.00", ofxLine{"A03-FEE", "2026-11-18", "-15.05", "Synthetic bank fee", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-fee.ofx", ContentBase64: base64.StdEncoding.EncodeToString(extra)}, ""); err != nil {
		t.Fatal(err)
	}
	live, err = e.svc.Worksheet(e.ctx, e.attorney, e.account, a03End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(live.UnmatchedBankLines) != 1 || live.UnmatchedBankLines[0].AmountCents != -a03PostingCents {
		t.Fatalf("unmatched imported line %+v", live.UnmatchedBankLines)
	}
	if live.Balanced {
		t.Fatal("unmatched imported line still looks balanced")
	}
	kept, err = e.svc.ReconciliationSignoff(e.ctx, e.accountant, rec.ID)
	if err != nil || len(kept.Worksheet.UnmatchedBankLines) != 0 || kept.Worksheet.BookCents != a03SignedCents {
		t.Fatalf("imported line mutated the signed snapshot %+v %v", kept, err)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	code, page, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a03End, nil)
	if code != http.StatusOK || !strings.Contains(string(page), "Synthetic bank fee") || !strings.Contains(strings.ToLower(string(page)), a03ReviewPhrase) {
		t.Fatalf("worksheet after unmatched imported line %d %s", code, page)
	}
}

func ofxFileNoLedgerBalance(end string, lines ...ofxLine) []byte {
	raw := string(ofxFile(end, "0.00", lines...))
	return []byte(strings.Replace(raw, "<LEDGERBAL><BALAMT>0.00<DTASOF>"+strings.ReplaceAll(end, "-", "")+"</LEDGERBAL>", "", 1))
}

func a03PageLink(t *testing.T, page []byte, label string) string {
	t.Helper()
	re := regexp.MustCompile(`href="([^"]+)">` + regexp.QuoteMeta(label))
	m := re.FindSubmatch(page)
	if m == nil {
		t.Fatalf("page has no %q link: %s", label, page)
	}
	return html.UnescapeString(string(m[1]))
}

// Section 7.6: a balanced worksheet signed with a typed statement balance must keep
// that balance when the signed page's Worksheet for this date link is followed.
func TestPGA03TypedBalanceWorksheetLinkKeepsSignedState(t *testing.T) {
	e := newEnv(t)
	e.withReports()
	dep := e.in(TypeDeposit, a03SignedCents)
	dep.Description, dep.EffectiveOn, dep.Method, dep.CheckNumber = "Synthetic retainer", a03DepositOn, "ach", ""
	e.post(e.staff, dep)
	file := ofxFileNoLedgerBalance(a03End, ofxLine{"A03-TYPED", a03DepositOn, "360.25", "Synthetic retainer", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-typed.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	wsPath := "/trust/bank/" + string(e.account) + "/worksheet?end=" + a03End + "&statement_balance=360.25"
	action := "/trust/bank/" + string(e.account) + "/signoff"
	code, page, _ := attorney.do("GET", wsPath, nil)
	forms := pageForms(t, page)[action]
	if code != http.StatusOK || len(forms) != 1 || !strings.Contains(string(page), "<strong>Balanced.</strong>") {
		t.Fatalf("typed balanced worksheet %d %s", code, page)
	}
	code, _, h := attorney.do("POST", action, formValues(forms[0]))
	loc := h.Get("Location")
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/trust/reconciliations/") {
		t.Fatalf("typed sign-off %d %v", code, h)
	}
	code, signedPage, _ := attorney.do("GET", loc, nil)
	if code != http.StatusOK || !strings.Contains(string(signedPage), "Signed, version 1") {
		t.Fatalf("signed page after typed balance %d %s", code, signedPage)
	}

	link := a03PageLink(t, signedPage, "Worksheet for this date")
	code, wsPage, _ := attorney.do("GET", link, nil)
	text := string(wsPage)
	if code != http.StatusOK {
		t.Fatalf("worksheet for this date %d %s", code, wsPage)
	}
	if strings.Contains(text, "No statement balance for this date") {
		t.Fatalf("following Worksheet for this date lost the typed statement balance: %s", wsPage)
	}
	if strings.Contains(text, "Review required") {
		t.Fatalf("unchanged typed-balance worksheet falsely requires review: %s", wsPage)
	}
	if !strings.Contains(text, "Signed by Avery Attorney, version 1") || !strings.Contains(text, "360.25") {
		t.Fatalf("typed-balance worksheet lost the signed state: %s", wsPage)
	}

	code, reload, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a03End, nil)
	reloadText := string(reload)
	if code != http.StatusOK {
		t.Fatalf("typed-balance worksheet reload %d %s", code, reload)
	}
	if strings.Contains(reloadText, "No statement balance for this date") || strings.Contains(reloadText, "Review required") {
		t.Fatalf("reloading the signed typed-balance worksheet lost the signed state: %s", reload)
	}
	if !strings.Contains(reloadText, "Signed by Avery Attorney, version 1") {
		t.Fatalf("reloaded typed-balance worksheet is not signed: %s", reload)
	}
}

// A corrected imported statement for the same date must require review on both
// the worksheet and the signed page, while the stored snapshot and PDF stay frozen.
func TestPGA03CorrectedStatementRequiresReviewOnSignedPage(t *testing.T) {
	e := newEnv(t)
	so, firstPDF, _ := a03Sign360(t, e)
	before := a03SnapshotJSON(t, e, so.ReconciliationID)
	if a03SnapshotBook(t, before) != a03SignedCents {
		t.Fatalf("signed snapshot book %d", a03SnapshotBook(t, before))
	}

	corrected := ofxFile(a03End, "345.20", ofxLine{"A03-IN", a03DepositOn, "360.25", "Synthetic retainer", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-corrected.ofx", ContentBase64: base64.StdEncoding.EncodeToString(corrected)}, ""); err != nil {
		t.Fatal(err)
	}

	after := a03SnapshotJSON(t, e, so.ReconciliationID)
	if !bytes.Equal(before, after) {
		t.Fatalf("persisted snapshot changed after corrected statement\nbefore %s\nafter %s", before, after)
	}
	if a03SnapshotBook(t, after) != a03SignedCents || !bytes.Contains(after, []byte("36025")) {
		t.Fatalf("signed snapshot is not frozen at 360.25: %s", after)
	}
	pdf, kept, err := e.svc.SignoffReport(e.ctx, e.accountant, so.ReconciliationID)
	if err != nil || !bytes.Equal(pdf, firstPDF) || kept.Worksheet.BookCents != a03SignedCents || *kept.Worksheet.StatementBalanceCents != a03SignedCents {
		t.Fatalf("signed export moved after corrected statement %+v %v", kept, err)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	code, page, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a03End, nil)
	text := string(page)
	if code != http.StatusOK {
		t.Fatalf("worksheet after corrected statement %d %s", code, page)
	}
	if !strings.Contains(text, "345.20") {
		t.Fatalf("worksheet does not show the corrected $345.20 statement balance: %s", page)
	}
	if !strings.Contains(text, "Review required") {
		t.Fatalf("worksheet does not require review after the corrected statement: %s", page)
	}

	signedPath := "/trust/reconciliations/" + string(so.ReconciliationID)
	code, signedPage, _ := attorney.do("GET", signedPath, nil)
	signedText := string(signedPage)
	if code != http.StatusOK || !strings.Contains(signedText, "Signed, version 1") || !strings.Contains(signedText, "360.25") {
		t.Fatalf("signed page after corrected statement %d %s", code, signedPage)
	}
	if !strings.Contains(signedText, "Review required") {
		t.Fatalf("signed page does not require review after the corrected statement: %s", signedPage)
	}

	code, pdfPage, hdr := attorney.do("GET", signedPath+"/report", nil)
	if code != http.StatusOK || hdr.Get("Content-Type") != "application/pdf" || !bytes.Equal(pdfPage, firstPDF) {
		t.Fatalf("downloaded signed PDF changed after corrected statement %d %s", code, hdr.Get("Content-Type"))
	}
}

func a03HTTPSignTyped(t *testing.T, attorney caller, account domain.ID, end, balance string) string {
	t.Helper()
	wsPath := "/trust/bank/" + string(account) + "/worksheet?end=" + end + "&statement_balance=" + balance
	action := "/trust/bank/" + string(account) + "/signoff"
	code, page, _ := attorney.do("GET", wsPath, nil)
	forms := pageForms(t, page)[action]
	if code != http.StatusOK || len(forms) != 1 || !strings.Contains(string(page), "<strong>Balanced.</strong>") {
		t.Fatalf("typed balanced worksheet %s %d %s", balance, code, page)
	}
	code, _, h := attorney.do("POST", action, formValues(forms[0]))
	loc := h.Get("Location")
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/trust/reconciliations/") {
		t.Fatalf("typed sign-off %s %d %v", balance, code, h)
	}
	return loc[:strings.Index(loc+"?", "?")]
}

// A historical signed version must not push its old typed balance onto the current
// worksheet. Version 1 stays frozen at $0.00; Worksheet for this date follows version 2.
func TestPGA03HistoricalWorksheetLinkUsesCurrentBalance(t *testing.T) {
	e := newEnv(t)
	e.withReports()
	empty := ofxFileNoLedgerBalance(a03End)
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-zero.ofx", ContentBase64: base64.StdEncoding.EncodeToString(empty)}, ""); err != nil {
		t.Fatal(err)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	admin := e.as(t, srv, "admin")
	v1Path := a03HTTPSignTyped(t, attorney, e.account, a03End, "0.00")
	code, v1Page, _ := attorney.do("GET", v1Path, nil)
	if code != http.StatusOK || !strings.Contains(string(v1Page), "Signed, version 1") || !strings.Contains(string(v1Page), "0.00") {
		t.Fatalf("version 1 signed page %d %s", code, v1Page)
	}

	code, reopenPage, _ := admin.do("GET", v1Path, nil)
	reopen := pageForms(t, reopenPage)[v1Path+"/reopen"]
	if code != http.StatusOK || len(reopen) != 1 {
		t.Fatalf("reopen form %d %s", code, reopenPage)
	}
	code, _, h := admin.do("POST", v1Path+"/reopen", fill(t, reopen[0], map[string]string{"reason": "Synthetic later deposit"}))
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "notice=Reopened+version+1") {
		t.Fatalf("reopen version 1 %d %v", code, h)
	}

	dep := e.in(TypeDeposit, a03SignedCents)
	dep.Description, dep.EffectiveOn, dep.Method, dep.CheckNumber = "Synthetic retainer", a03DepositOn, "ach", ""
	e.post(e.staff, dep)
	later := ofxFileNoLedgerBalance(a03End, ofxLine{"A03-V2", a03DepositOn, "360.25", "Synthetic retainer", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-v2.ofx", ContentBase64: base64.StdEncoding.EncodeToString(later)}, ""); err != nil {
		t.Fatal(err)
	}
	v2Path := a03HTTPSignTyped(t, attorney, e.account, a03End, "360.25")

	code, current, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a03End, nil)
	currentText := string(current)
	if code != http.StatusOK || !strings.Contains(currentText, "360.25") || !strings.Contains(currentText, "Signed by Avery Attorney, version 2") {
		t.Fatalf("direct worksheet does not agree with version 2: %d %s", code, current)
	}
	if strings.Contains(currentText, "Review required") {
		t.Fatalf("direct worksheet falsely requires review after version 2: %s", current)
	}

	code, v1Page, _ = attorney.do("GET", v1Path, nil)
	v1Text := string(v1Page)
	if code != http.StatusOK || !strings.Contains(v1Text, "0.00") || !strings.Contains(v1Text, "Reopened") {
		t.Fatalf("version 1 page lost its frozen $0.00 figures %d %s", code, v1Page)
	}
	if strings.Contains(v1Text, "360.25") {
		t.Fatalf("version 1 signed page shows version 2 figures: %s", v1Page)
	}
	link := a03PageLink(t, v1Page, "Worksheet for this date")
	if strings.Contains(link, "statement_balance=0.00") {
		t.Fatalf("historical Worksheet for this date injected version 1's typed $0.00: %s", link)
	}
	code, wsPage, _ := attorney.do("GET", link, nil)
	text := string(wsPage)
	if code != http.StatusOK {
		t.Fatalf("worksheet from version 1 %d %s", code, wsPage)
	}
	if strings.Contains(text, "Review required") {
		t.Fatalf("following Worksheet for this date from version 1 falsely requires review: %s", wsPage)
	}
	if strings.Contains(link, "statement_balance=0.00") || strings.Contains(text, "statement_balance=0.00") {
		t.Fatalf("version 1 worksheet link restored the old $0.00 typed balance: %s %s", link, wsPage)
	}
	if !strings.Contains(text, "360.25") || !strings.Contains(text, "Signed by Avery Attorney, version 2") {
		t.Fatalf("worksheet from version 1 does not agree with version 2: %s", wsPage)
	}

	code, v2Page, _ := attorney.do("GET", v2Path, nil)
	if code != http.StatusOK || !strings.Contains(string(v2Page), "Signed, version 2") || !strings.Contains(string(v2Page), "360.25") {
		t.Fatalf("version 2 signed page %d %s", code, v2Page)
	}
}

// A typed override signed over a statement that was already imported must stay the
// current balance until a later statement is imported. A corrected import after
// sign-off requires review; the snapshot and PDF stay frozen.
func TestPGA03TypedOverrideOverExistingImportStaysUntilCorrected(t *testing.T) {
	e := newEnv(t)
	e.withReports()
	dep := e.in(TypeDeposit, a03SignedCents)
	dep.Description, dep.EffectiveOn, dep.Method, dep.CheckNumber = "Synthetic retainer", a03DepositOn, "ach", ""
	e.post(e.staff, dep)
	existing := ofxFile(a03End, "345.20", ofxLine{"A03-PRE", a03DepositOn, "360.25", "Synthetic retainer", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-existing.ofx", ContentBase64: base64.StdEncoding.EncodeToString(existing)}, ""); err != nil {
		t.Fatal(err)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	signedPath := a03HTTPSignTyped(t, attorney, e.account, a03End, "360.25")
	code, signedPage, _ := attorney.do("GET", signedPath, nil)
	signedText := string(signedPage)
	if code != http.StatusOK || !strings.Contains(signedText, "Signed, version 1") || !strings.Contains(signedText, "360.25") {
		t.Fatalf("signed page after typed override %d %s", code, signedPage)
	}
	if strings.Contains(signedText, "Review required") {
		t.Fatalf("signed page falsely requires review over a pre-existing import: %s", signedPage)
	}

	link := a03PageLink(t, signedPage, "Worksheet for this date")
	code, wsPage, _ := attorney.do("GET", link, nil)
	text := string(wsPage)
	if code != http.StatusOK {
		t.Fatalf("worksheet for this date after typed override %d %s", code, wsPage)
	}
	if strings.Contains(text, "Review required") {
		t.Fatalf("worksheet link falsely requires review over a pre-existing import: %s", wsPage)
	}
	if !strings.Contains(text, "360.25") || strings.Contains(text, "345.20") {
		t.Fatalf("worksheet link did not keep the signed typed $360.25: %s", wsPage)
	}
	if !strings.Contains(text, "Signed by Avery Attorney, version 1") {
		t.Fatalf("worksheet link lost the signed state: %s", wsPage)
	}

	code, reload, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a03End, nil)
	reloadText := string(reload)
	if code != http.StatusOK || strings.Contains(reloadText, "Review required") || !strings.Contains(reloadText, "360.25") || strings.Contains(reloadText, "345.20") {
		t.Fatalf("worksheet reload did not keep the signed typed $360.25: %d %s", code, reload)
	}

	var reconID domain.ID
	if err := e.db.QueryRowContext(e.ctx, `SELECT reconciliation_id FROM trust_reconciliation_signoffs WHERE action = $1`, signoffAction).Scan(&reconID); err != nil {
		t.Fatal(err)
	}
	before := a03SnapshotJSON(t, e, reconID)
	pdf, _, err := e.svc.SignoffReport(e.ctx, e.accountant, reconID)
	if err != nil {
		t.Fatal(err)
	}

	corrected := ofxFile(a03End, "345.20", ofxLine{"A03-PRE", a03DepositOn, "360.25", "Synthetic retainer", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-corrected-after.ofx", ContentBase64: base64.StdEncoding.EncodeToString(corrected)}, ""); err != nil {
		t.Fatal(err)
	}
	after := a03SnapshotJSON(t, e, reconID)
	if !bytes.Equal(before, after) {
		t.Fatalf("persisted snapshot changed after corrected statement\nbefore %s\nafter %s", before, after)
	}
	keptPDF, kept, err := e.svc.SignoffReport(e.ctx, e.accountant, reconID)
	if err != nil || !bytes.Equal(keptPDF, pdf) || kept.Worksheet.BookCents != a03SignedCents || *kept.Worksheet.StatementBalanceCents != a03SignedCents {
		t.Fatalf("signed export moved after corrected statement %+v %v", kept, err)
	}

	code, page, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a03End, nil)
	text = string(page)
	if code != http.StatusOK || !strings.Contains(text, "345.20") || !strings.Contains(text, "Review required") {
		t.Fatalf("worksheet after corrected import %d %s", code, page)
	}
	code, signedPage, _ = attorney.do("GET", signedPath, nil)
	signedText = string(signedPage)
	if code != http.StatusOK || !strings.Contains(signedText, "360.25") || !strings.Contains(signedText, "Review required") {
		t.Fatalf("signed page after corrected import %d %s", code, signedPage)
	}
	link = a03PageLink(t, signedPage, "Worksheet for this date")
	code, wsPage, _ = attorney.do("GET", link, nil)
	if code != http.StatusOK || !strings.Contains(string(wsPage), "Review required") || !strings.Contains(string(wsPage), "345.20") {
		t.Fatalf("worksheet link after corrected import %d %s", code, wsPage)
	}
	code, pdfPage, hdr := attorney.do("GET", signedPath+"/report", nil)
	if code != http.StatusOK || hdr.Get("Content-Type") != "application/pdf" || !bytes.Equal(pdfPage, pdf) {
		t.Fatalf("downloaded signed PDF changed after corrected statement %d %s", code, hdr.Get("Content-Type"))
	}
}

// A signed page left open before a later import must not keep a typed
// statement_balance on Worksheet for this date. Opening that already-extracted
// link after a corrected $345.20 statement has to resolve the current balance.
func TestPGA03OpenSignedPageWorksheetLinkResolvesBalanceAfterImport(t *testing.T) {
	e := newEnv(t)
	e.withReports()
	dep := e.in(TypeDeposit, a03SignedCents)
	dep.Description, dep.EffectiveOn, dep.Method, dep.CheckNumber = "Synthetic retainer", a03DepositOn, "ach", ""
	e.post(e.staff, dep)
	file := ofxFileNoLedgerBalance(a03End, ofxLine{"A03-OPEN", a03DepositOn, "360.25", "Synthetic retainer", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-open.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	signedPath := a03HTTPSignTyped(t, attorney, e.account, a03End, "360.25")
	code, signedPage, _ := attorney.do("GET", signedPath, nil)
	if code != http.StatusOK || !strings.Contains(string(signedPage), "Signed, version 1") || !strings.Contains(string(signedPage), "360.25") {
		t.Fatalf("signed page after typed $360.25 %d %s", code, signedPage)
	}

	link := a03PageLink(t, signedPage, "Worksheet for this date")
	if strings.Contains(link, "statement_balance") {
		t.Fatalf("signed Worksheet for this date still embeds a statement balance: %s", link)
	}

	code, wsPage, _ := attorney.do("GET", link, nil)
	text := string(wsPage)
	if code != http.StatusOK {
		t.Fatalf("worksheet for this date before import %d %s", code, wsPage)
	}
	if strings.Contains(text, "No statement balance for this date") {
		t.Fatalf("date-only worksheet link lost the signed typed $360.25: %s", wsPage)
	}
	if strings.Contains(text, "Review required") {
		t.Fatalf("unchanged signed worksheet falsely requires review: %s", wsPage)
	}
	if !strings.Contains(text, "360.25") || !strings.Contains(text, "Signed by Avery Attorney, version 1") {
		t.Fatalf("date-only worksheet link did not keep the signed $360.25 state: %s", wsPage)
	}

	corrected := ofxFile(a03End, "345.20", ofxLine{"A03-OPEN", a03DepositOn, "360.25", "Synthetic retainer", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-open-corrected.ofx", ContentBase64: base64.StdEncoding.EncodeToString(corrected)}, ""); err != nil {
		t.Fatal(err)
	}

	code, stalePage, _ := attorney.do("GET", link, nil)
	staleText := string(stalePage)
	if code != http.StatusOK {
		t.Fatalf("already-open Worksheet for this date after corrected import %d %s", code, stalePage)
	}
	if !strings.Contains(staleText, "345.20") {
		t.Fatalf("already-open worksheet link did not resolve the corrected $345.20 balance: %s", stalePage)
	}
	if !strings.Contains(staleText, "Review required") {
		t.Fatalf("already-open worksheet link did not require review after the corrected import: %s", stalePage)
	}
}

func a03WorksheetOverride(t *testing.T, page []byte, account domain.ID) (string, []formField) {
	t.Helper()
	action := "/trust/bank/" + string(account) + "/worksheet"
	forms := pageForms(t, page)[action]
	if len(forms) != 1 {
		t.Fatalf("worksheet form count %d: %s", len(forms), page)
	}
	for _, f := range forms[0] {
		if f.name == "statement_balance" {
			return f.value, forms[0]
		}
	}
	t.Fatalf("worksheet form has no statement_balance: %v", forms[0])
	return "", nil
}

// Opening a signed typed-balance worksheet by date alone must keep the signed
// $360.25 figures without copying that balance into the editable override. Changing
// only the end date then has to load the next month's imported statement balance.
func TestPGA03SignedDateOnlyWorksheetKeepsOverrideBlank(t *testing.T) {
	e := newEnv(t)
	e.withReports()
	dep := e.in(TypeDeposit, a03SignedCents)
	dep.Description, dep.EffectiveOn, dep.Method, dep.CheckNumber = "Synthetic retainer", a03DepositOn, "ach", ""
	e.post(e.staff, dep)
	file := ofxFileNoLedgerBalance(a03End, ofxLine{"A03-BLANK", a03DepositOn, "360.25", "Synthetic retainer", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-blank.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	a03HTTPSignTyped(t, attorney, e.account, a03End, "360.25")

	const date2, date2On, date2Deposit, date2Balance = "2026-12-31", "2026-12-15", "410.00", "770.25"
	later := e.in(TypeDeposit, 41000)
	later.Description, later.EffectiveOn, later.Method, later.CheckNumber = "Synthetic December retainer", date2On, "ach", ""
	e.post(e.staff, later)
	next := ofxFile(date2, date2Balance, ofxLine{"A03-DEC", date2On, date2Deposit, "Synthetic December retainer", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a03-dec.ofx", ContentBase64: base64.StdEncoding.EncodeToString(next)}, ""); err != nil {
		t.Fatal(err)
	}

	code, page, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a03End, nil)
	text := string(page)
	if code != http.StatusOK {
		t.Fatalf("signed date-only worksheet %d %s", code, page)
	}
	if strings.Contains(text, "No statement balance for this date") {
		t.Fatalf("date-only signed worksheet lost the signed $360.25: %s", page)
	}
	if !strings.Contains(text, "360.25") || !strings.Contains(text, "Signed by Avery Attorney, version 1") {
		t.Fatalf("date-only signed worksheet did not keep the signed $360.25 state: %s", page)
	}
	if strings.Contains(text, "Review required") {
		t.Fatalf("unchanged signed worksheet falsely requires review: %s", page)
	}
	override, fields := a03WorksheetOverride(t, page, e.account)
	if override != "" {
		t.Fatalf("editable statement_balance override is %q, want blank so a later date change does not carry $360.25", override)
	}

	code, typedPage, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a03End+"&statement_balance=360.25", nil)
	if code != http.StatusOK {
		t.Fatalf("explicit typed override worksheet %d %s", code, typedPage)
	}
	typedOverride, _ := a03WorksheetOverride(t, typedPage, e.account)
	if typedOverride != "360.25" {
		t.Fatalf("explicit statement_balance override is %q, want 360.25", typedOverride)
	}

	vals := fill(t, fields, map[string]string{"end": date2})
	if vals.Get("statement_balance") != "" {
		t.Fatalf("submitted worksheet form carried statement_balance %q", vals.Get("statement_balance"))
	}
	code, nextPage, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?"+vals.Encode(), nil)
	nextText := string(nextPage)
	if code != http.StatusOK {
		t.Fatalf("DATE2 worksheet after date-only form submit %d %s", code, nextPage)
	}
	if !strings.Contains(nextText, date2Balance) {
		t.Fatalf("DATE2 worksheet did not load the imported $770.25 statement balance: %s", nextPage)
	}
	if strings.Contains(nextText, ">360.25<") || strings.Contains(nextText, `value="360.25"`) {
		t.Fatalf("DATE2 worksheet carried DATE1's signed $360.25 override: %s", nextPage)
	}
	if !strings.Contains(nextText, "<strong>Balanced.</strong>") {
		t.Fatalf("DATE2 imported statement worksheet is not balanced: %s", nextPage)
	}
}
