package trust

import (
	"encoding/base64"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A02: imported bank lines stay unresolved until they are matched. A genuine
// outstanding book item is a different thing: it can still reconcile. Sign-off
// refuses while any imported line in the period is unmatched, even when the
// three-way figures happen to agree and even when unbalanced signing is allowed.

const (
	a02DepositCents     int64 = 125025
	a02WithdrawalCents  int64 = 25010
	a02BookCents        int64 = 100015
	a02End                    = "2026-11-30"
	a02UnresolvedReason       = "This reconciliation still has an imported bank line that isn't matched. Match each imported bank line or create its ledger entry, then sign. An unmatched imported line is not an outstanding book item."
)

// a02ErrorBanner is the rendered error banner's text, or empty when the page has none.
func a02ErrorBanner(page []byte) string {
	text := string(page)
	const open = `<p class="error" role="alert">`
	i := strings.Index(text, open)
	if i < 0 {
		return ""
	}
	rest := text[i+len(open):]
	j := strings.Index(rest, "</p>")
	if j < 0 {
		return html.UnescapeString(rest)
	}
	return html.UnescapeString(rest[:j])
}

func a02ImportPair(t *testing.T, e *env, statementBalance string) {
	t.Helper()
	file := ofxFile(a02End, statementBalance,
		ofxLine{"A02-IN", "2026-11-05", "1250.25", "Synthetic deposit", ""},
		ofxLine{"A02-OUT", "2026-11-12", "-250.10", "Synthetic withdrawal", "1001"},
	)
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a02.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}
}

func a02PostPair(e *env) (deposit, withdrawal Entry) {
	dep := e.in(TypeDeposit, a02DepositCents)
	dep.Description, dep.EffectiveOn, dep.Method, dep.CheckNumber = "Synthetic deposit", "2026-11-05", "ach", ""
	deposit = e.post(e.staff, dep).Entry
	wd := e.in(TypeWithdrawal, a02WithdrawalCents)
	wd.Description, wd.EffectiveOn, wd.CheckNumber = "Synthetic withdrawal", "2026-11-12", "1001"
	withdrawal = e.post(e.attorney, wd).Entry
	return deposit, withdrawal
}

func a02MatchForLedger(t *testing.T, e *env, ledger domain.ID) *Match {
	t.Helper()
	groups, err := e.svc.matchGroups(e.ctx, e.account, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range groups {
		if !m.Unmatched && containsID(m.LedgerIDs, ledger) {
			return m
		}
	}
	t.Fatalf("no live match for ledger %s", ledger)
	return nil
}

func a02SignoffCount(e *env) int {
	return e.count("trust_reconciliation_signoffs")
}

// The observed defect: after matching $1,250.25 in and $250.10 out, reopening and
// unmatching the withdrawal let a $1,250.25 statement appear balanced at $1,000.15.
func TestPGA02UnmatchedImportedWithdrawalBlocksSignoff(t *testing.T) {
	e := newEnv(t)
	f := e.withReports()
	_, withdrawal := a02PostPair(e)
	a02ImportPair(t, e, "1000.15")

	matched, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a02End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !matched.Balanced || *matched.StatementBalanceCents != a02BookCents || matched.BookCents != a02BookCents ||
		matched.ClientsCents != a02BookCents || len(matched.UnmatchedBankLines) != 0 || matched.OutstandingOutCents != 0 {
		t.Fatalf("matched pair worksheet %+v", matched)
	}

	rec := e.reconcile(e.attorney, a02End, a02BookCents)
	so, err := e.sign(e.attorney, rec.ID, "")
	if err != nil || !so.Balanced || so.Version != 1 || so.Worksheet.BookCents != a02BookCents {
		t.Fatalf("first sign-off %+v %v", so, err)
	}
	firstSnap := so.Worksheet
	if a02SignoffCount(e) != 1 || f.count() != 1 {
		t.Fatalf("first sign-off stored %d rows %d reports", a02SignoffCount(e), f.count())
	}

	reopened, err := e.svc.ReopenReconciliation(e.ctx, e.admin, rec.ID, ReopenInput{Reason: "Synthetic review of the withdrawal match"}, "")
	if err != nil {
		t.Fatal(err)
	}
	wdMatch := a02MatchForLedger(t, e, withdrawal.ID)
	if _, err := e.svc.Unmatch(e.ctx, e.accountant, wdMatch.ID, ""); err != nil {
		t.Fatal(err)
	}

	// A $1,250.25 statement used to look balanced at $1,000.15 because the unmatched
	// imported withdrawal was ignored and the unmatched book withdrawal was treated as
	// an outstanding check.
	typed := a02DepositCents
	misleading, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a02End, &typed)
	if err != nil {
		t.Fatal(err)
	}
	if misleading.Balanced {
		t.Fatalf("unmatched imported withdrawal still looks balanced: %+v", misleading)
	}
	if len(misleading.UnmatchedBankLines) != 1 || misleading.UnmatchedBankLines[0].AmountCents != -a02WithdrawalCents {
		t.Fatalf("unresolved imported line %+v", misleading.UnmatchedBankLines)
	}
	if len(misleading.OutstandingOut) != 1 || misleading.OutstandingOut[0].EntryID != withdrawal.ID {
		t.Fatalf("book withdrawal should stay an outstanding book item, not hide the bank line: %+v", misleading.OutstandingOut)
	}

	open, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a02End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if open.Balanced || len(open.UnmatchedBankLines) != 1 {
		t.Fatalf("statement worksheet after unmatch %+v", open)
	}

	before := a02SignoffCount(e)
	reports := f.count()
	if _, err := e.sign(e.attorney, reopened.Reconciliation.ID, "Synthetic explanation that must not bypass an unmatched imported line."); apiCode(err) != "conflict" ||
		!strings.Contains(err.Error(), "imported bank line") {
		t.Fatalf("sign-off with unmatched imported line: %v", err)
	}
	if a02SignoffCount(e) != before || f.count() != reports {
		t.Fatal("a refused sign-off stored a new signed version")
	}
	if _, err := e.svc.ReconciliationSignoff(e.ctx, e.attorney, reopened.Reconciliation.ID); apiCode(err) != "not_found" {
		t.Fatalf("unsigned next version has a sign-off: %v", err)
	}

	// SignWorksheet is the same gate: a refused worksheet sign-off stores nothing.
	recons := e.count("trust_reconciliations")
	if _, err := e.svc.SignWorksheet(e.ctx, e.attorney, SignWorksheetInput{TrustAccountID: e.account, EndOn: a02End, StatementBalanceCents: &typed,
		Explanation: "Synthetic typed statement"}, ""); apiCode(err) != "conflict" {
		t.Fatalf("worksheet sign-off with unmatched line: %v", err)
	}
	if e.count("trust_reconciliations") != recons || a02SignoffCount(e) != before {
		t.Fatal("a refused worksheet sign-off stored a reconciliation or sign-off")
	}

	if _, err := e.svc.Match(e.ctx, e.staff, MatchInput{TrustAccountID: e.account, BankLineIDs: wdMatch.BankLineIDs, LedgerIDs: wdMatch.LedgerIDs}, ""); err != nil {
		t.Fatal(err)
	}
	v2, err := e.sign(e.attorney, reopened.Reconciliation.ID, "")
	if err != nil || v2.Version != 2 || !v2.Balanced || v2.Worksheet.BookCents != a02BookCents ||
		*v2.Worksheet.StatementBalanceCents != a02BookCents || v2.Worksheet.ClientsCents != a02BookCents {
		t.Fatalf("rematch sign-off %+v %v", v2, err)
	}

	kept, err := e.svc.ReconciliationSignoff(e.ctx, e.accountant, rec.ID)
	if err != nil || !kept.Reopened || kept.Worksheet.BookCents != firstSnap.BookCents || kept.Version != 1 {
		t.Fatalf("first snapshot after rematch %+v %v", kept, err)
	}

	later := e.in(TypeDeposit, 5000)
	later.Description, later.EffectiveOn = "Synthetic December deposit", "2026-12-02"
	e.post(e.staff, later)
	kept, err = e.svc.ReconciliationSignoff(e.ctx, e.accountant, rec.ID)
	if err != nil || kept.Worksheet.BookCents != a02BookCents {
		t.Fatalf("signed snapshot moved after a later posting %+v %v", kept, err)
	}

	again, err := e.svc.ReopenReconciliation(e.ctx, e.admin, reopened.Reconciliation.ID, ReopenInput{Reason: "Synthetic second review"}, "")
	if err != nil {
		t.Fatal(err)
	}
	v3, err := e.sign(e.attorney, again.Reconciliation.ID, "")
	if err != nil || v3.Version != 3 || !v3.Balanced {
		t.Fatalf("re-sign %+v %v", v3, err)
	}
}

// A genuine unpresented check is an outstanding book item. It is not an imported
// bank line, so the worksheet can balance with the outstanding-check adjustment
// and sign-off succeeds.
func TestPGA02GenuineUnpresentedCheckCanSign(t *testing.T) {
	e := newEnv(t)
	e.withReports()
	dep := e.in(TypeDeposit, a02DepositCents)
	dep.Description, dep.EffectiveOn, dep.Method, dep.CheckNumber = "Synthetic deposit", "2026-11-05", "ach", ""
	e.post(e.staff, dep)
	wd := e.in(TypeWithdrawal, a02WithdrawalCents)
	wd.Description, wd.EffectiveOn, wd.CheckNumber = "Unpresented synthetic check", "2026-11-20", "1001"
	e.post(e.attorney, wd)
	file := ofxFile(a02End, "1250.25", ofxLine{"A02-IN", "2026-11-05", "1250.25", "Synthetic deposit", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a02-check.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}
	ws, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a02End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ws.Balanced || *ws.StatementBalanceCents != a02DepositCents || ws.OutstandingOutCents != a02WithdrawalCents ||
		*ws.AdjustedBankCents != a02BookCents || ws.BookCents != a02BookCents || ws.ClientsCents != a02BookCents ||
		len(ws.UnmatchedBankLines) != 0 || len(ws.OutstandingOut) != 1 {
		t.Fatalf("unpresented check worksheet %+v", ws)
	}
	rec := e.reconcile(e.attorney, a02End, a02DepositCents)
	so, err := e.sign(e.attorney, rec.ID, "")
	if err != nil || !so.Balanced || so.Worksheet.OutstandingOutCents != a02WithdrawalCents {
		t.Fatalf("sign with outstanding check %+v %v", so, err)
	}
}

// The product has no documented way to exclude an imported bank line from
// sign-off. An unmatched imported line stays unresolved until it is matched.
func TestPGA02NoDocumentedBankLineExclusion(t *testing.T) {
	e := newEnv(t)
	e.withReports()
	a02PostPair(e)
	file := ofxFile(a02End, "1250.25",
		ofxLine{"A02-IN", "2026-11-05", "1250.25", "Synthetic deposit", ""},
		ofxLine{"A02-FEE", "2026-11-18", "-15.00", "Synthetic bank fee", ""},
	)
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "a02-fee.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}
	ws, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a02End, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ws.UnmatchedBankLines) != 1 || ws.UnmatchedBankLines[0].AmountCents != -1500 {
		t.Fatalf("fee line %+v", ws.UnmatchedBankLines)
	}
	rec := e.reconcile(e.attorney, a02End, a02DepositCents)
	if _, err := e.sign(e.attorney, rec.ID, "Synthetic exclusion of the bank fee."); apiCode(err) != "conflict" ||
		!strings.Contains(err.Error(), "imported bank line") {
		t.Fatalf("exclusion by explanation: %v", err)
	}
	if a02SignoffCount(e) != 0 {
		t.Fatal("sign-off stored while an imported line was unresolved")
	}
}

// The worksheet and reconciliation screens show the unresolved imported lines
// before the sign button, refuse the post, keep the rejection reason, and sign
// only after the line is matched. The stored sign-off is what the next read sees.
func TestPGA02SignoffPagesRefuseUnresolvedImportedLines(t *testing.T) {
	e := newEnv(t)
	e.withReports()
	_, withdrawal := a02PostPair(e)
	a02ImportPair(t, e, "1000.15")
	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	wsPath := "/trust/bank/" + string(e.account) + "/worksheet?end=" + a02End
	action := "/trust/bank/" + string(e.account) + "/signoff"

	code, page, _ := attorney.do("GET", wsPath, nil)
	if code != http.StatusOK || len(pageForms(t, page)[action]) != 1 || !strings.Contains(string(page), "<strong>Balanced.</strong>") {
		t.Fatalf("matched worksheet %d %s", code, page)
	}

	wdMatch := a02MatchForLedger(t, e, withdrawal.ID)
	if _, err := e.svc.Unmatch(e.ctx, e.staff, wdMatch.ID, ""); err != nil {
		t.Fatal(err)
	}

	code, page, _ = attorney.do("GET", wsPath+"&statement_balance=1250.25", nil)
	text := string(page)
	if code != http.StatusOK {
		t.Fatalf("unmatched worksheet %d %s", code, page)
	}
	if strings.Contains(text, "<strong>Balanced.</strong>") {
		t.Fatalf("unmatched imported line still shown as balanced: %s", page)
	}
	if !strings.Contains(text, "imported bank line") || !strings.Contains(text, "Synthetic withdrawal") {
		t.Fatalf("worksheet does not surface the unresolved imported line: %s", page)
	}
	if len(pageForms(t, page)[action]) != 0 {
		t.Fatal("Sign off form is still offered while an imported line is unresolved")
	}
	signAt := strings.Index(text, "Sign off")
	lineAt := strings.Index(text, "Synthetic withdrawal")
	if lineAt < 0 || (signAt >= 0 && lineAt > signAt) {
		t.Fatalf("unresolved imported line is not shown before sign-off: %s", page)
	}
	if banner := a02ErrorBanner(page); banner != "" {
		t.Fatalf("worksheet already shows an error banner before the refused post: %s", banner)
	}

	code, _, h := attorney.do("POST", action, url.Values{
		"end": {a02End}, "statement_balance": {"1250.25"}, "explanation": {"Synthetic bypass"}, "idempotency_key": {"a02-ui-refuse"},
	})
	loc := h.Get("Location")
	if code != http.StatusSeeOther || !strings.Contains(loc, "error=") || !strings.Contains(loc, "imported+bank+line") && !strings.Contains(loc, "imported%20bank%20line") {
		t.Fatalf("worksheet sign post %d %s", code, loc)
	}
	if a02SignoffCount(e) != 0 {
		t.Fatal("UI sign-off stored a version while an imported line was unresolved")
	}
	code, page, _ = attorney.do("GET", loc, nil)
	if code != http.StatusOK {
		t.Fatalf("worksheet after refused sign-off %d %s", code, page)
	}
	if got := a02ErrorBanner(page); got != a02UnresolvedReason {
		t.Fatalf("worksheet error banner %q, want %q; page %s", got, a02UnresolvedReason, page)
	}

	if _, err := e.svc.Match(e.ctx, e.staff, MatchInput{TrustAccountID: e.account, BankLineIDs: wdMatch.BankLineIDs, LedgerIDs: wdMatch.LedgerIDs}, ""); err != nil {
		t.Fatal(err)
	}
	code, page, _ = attorney.do("GET", wsPath, nil)
	forms := pageForms(t, page)[action]
	if code != http.StatusOK || len(forms) != 1 {
		t.Fatalf("rematched worksheet %d %s", code, page)
	}
	code, _, h = attorney.do("POST", action, formValues(forms[0]))
	loc = h.Get("Location")
	if code != http.StatusSeeOther || !strings.Contains(loc, "notice=Signed+version+1") {
		t.Fatalf("sign after rematch %d %s", code, loc)
	}
	code, page, _ = attorney.do("GET", loc, nil)
	if code != http.StatusOK || !strings.Contains(string(page), "Signed, version 1") || !strings.Contains(string(page), "1000.15") {
		t.Fatalf("signed page %d %s", code, page)
	}
	if a02SignoffCount(e) != 1 {
		t.Fatalf("sign-off rows %d", a02SignoffCount(e))
	}

	recPath := loc[:strings.Index(loc, "?")]
	admin := e.as(t, srv, "admin")
	code, page, _ = admin.do("GET", recPath, nil)
	reopen := pageForms(t, page)[recPath+"/reopen"]
	if code != http.StatusOK || len(reopen) != 1 {
		t.Fatalf("reopen form %d %s", code, page)
	}
	code, _, h = admin.do("POST", recPath+"/reopen", fill(t, reopen[0], map[string]string{"reason": "Synthetic UI reopen"}))
	if code != http.StatusSeeOther {
		t.Fatalf("reopen %d %v", code, h)
	}
	next := h.Get("Location")
	nextPath := next[:strings.Index(next, "?")]
	if _, err := e.svc.Unmatch(e.ctx, e.staff, a02MatchForLedger(t, e, withdrawal.ID).ID, ""); err != nil {
		t.Fatal(err)
	}
	code, page, _ = attorney.do("GET", nextPath, nil)
	if code != http.StatusOK || len(pageForms(t, page)[nextPath+"/signoff"]) != 0 || !strings.Contains(string(page), "imported bank line") {
		t.Fatalf("unsigned version still offers sign-off %d %s", code, page)
	}
	if banner := a02ErrorBanner(page); banner != "" {
		t.Fatalf("reopened page already shows an error banner before the refused post: %s", banner)
	}
	code, _, h = attorney.do("POST", nextPath+"/signoff", url.Values{"explanation": {"Synthetic"}, "idempotency_key": {"a02-ui-refuse-2"}})
	loc = h.Get("Location")
	if code != http.StatusSeeOther || !strings.Contains(loc, "error=") {
		t.Fatalf("page sign-off refuse %d %s", code, loc)
	}
	code, page, _ = attorney.do("GET", loc, nil)
	if code != http.StatusOK {
		t.Fatalf("reopened page after refused sign-off %d %s", code, page)
	}
	if got := a02ErrorBanner(page); got != a02UnresolvedReason {
		t.Fatalf("reopened page error banner %q, want %q; page %s", got, a02UnresolvedReason, page)
	}
	if a02SignoffCount(e) != 2 { // version 1 sign-off plus its reopen row
		t.Fatalf("refused page sign-off changed stored rows: %d", a02SignoffCount(e))
	}
}
