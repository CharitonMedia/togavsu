package trust

import (
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A06: matched pairs keep their signed amounts on the screen and in CSV, history
// labels raw and adjusted differences separately, and draft, signed and reopened
// versions stay distinct without rewriting frozen totals.

const (
	a06DepositCents       int64 = 125025
	a06WithdrawalCents    int64 = 25010
	a06AutoCents          int64 = 30025
	a06BookCents          int64 = 130040
	a06OutstandingCents   int64 = 25010
	a06RawWithOutstanding int64 = 25010
	a06OutstandingBook    int64 = 100015
	a06CentCents          int64 = 1
	a06End                      = "2026-11-30"
	a06DepositOn                = "2026-11-05"
	a06WithdrawalOn             = "2026-11-12"
	a06AutoOn                   = "2026-11-18"
)

func a06Freeze(e *env) {
	at := time.Date(2026, 11, 20, 15, 0, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return at }
}

func a06Import(t *testing.T, e *env, name, balance string, lines ...ofxLine) ImportResult {
	t.Helper()
	res, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{
		FileName: name, ContentBase64: base64.StdEncoding.EncodeToString(ofxFile(a06End, balance, lines...)),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func a06LineByAmount(t *testing.T, e *env, cents int64) BankLine {
	t.Helper()
	lines, err := e.svc.BankLines(e.ctx, e.staff, e.account, BankLineFilter{Status: "all"})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines.Items {
		if l.AmountCents == cents {
			return l
		}
	}
	t.Fatalf("no bank line for %d", cents)
	return BankLine{}
}

func a06MatchByHand(t *testing.T, e *env, line BankLine, entry Entry) Match {
	t.Helper()
	m, err := e.svc.Match(e.ctx, e.staff, MatchInput{TrustAccountID: e.account, BankLineIDs: []domain.ID{line.ID}, LedgerIDs: []domain.ID{entry.ID}}, "")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func a06ReloadBookAmounts(t *testing.T, e *env) map[int64]Match {
	t.Helper()
	b, err := e.svc.loadBook(e.ctx, e.account)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]Match{}
	for _, m := range b.groups {
		out[m.AmountCents] = *m
	}
	return out
}

func a06MatchedAmountsOnPage(page string) []string {
	matched := page
	if i := strings.Index(page, `id="matched"`); i >= 0 {
		matched = page[i:]
		if j := strings.Index(matched, `id="imports"`); j >= 0 {
			matched = matched[:j]
		}
	}
	var amounts []string
	for _, cell := range regexp.MustCompile(`<td class="num[^"]*">([^<]+)</td>`).FindAllStringSubmatch(matched, -1) {
		amounts = append(amounts, cell[1])
	}
	return amounts
}

func a06CSVAmounts(t *testing.T, raw []byte) []string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) < 2 {
		t.Fatalf("match CSV has no data rows: %s", raw)
	}
	amountAt := -1
	for i, col := range rows[0] {
		if col == "Amount" {
			amountAt = i
		}
	}
	if amountAt < 0 {
		t.Fatalf("match CSV has no Amount column: %s", raw)
	}
	var amounts []string
	for _, row := range rows[1:] {
		if amountAt < len(row) {
			amounts = append(amounts, row[amountAt])
		}
	}
	return amounts
}

func a06ContainsAll(got []string, want ...string) bool {
	have := map[string]int{}
	for _, v := range got {
		have[v]++
	}
	for _, v := range want {
		if have[v] == 0 {
			return false
		}
		have[v]--
	}
	return true
}

func a06HistoryCSV(t *testing.T, e *env) []map[string]string {
	t.Helper()
	rep, err := e.svc.ReconciliationReport(e.ctx, e.accountant, e.account)
	if err != nil {
		t.Fatal(err)
	}
	return rep.Rows
}

// Manual matches of +$1,250.25 and −$250.10 and an automatic match of $300.25 keep
// those signed amounts on the bank-lines screen and in the signed CSV after reload.
func TestPGA06MatchedAmountsStaySignedOnScreenAndCSV(t *testing.T) {
	e := newEnv(t)
	a06Freeze(e)
	e.withReports()
	auto := e.dated(e.staff, TypeDeposit, a06AutoCents, a06AutoOn, "ach", "")
	imported := a06Import(t, e, "a06.ofx", "1300.40",
		ofxLine{"A06-IN", a06DepositOn, "1250.25", "Synthetic deposit", ""},
		ofxLine{"A06-OUT", a06WithdrawalOn, "-250.10", "Synthetic withdrawal", "1001"},
		ofxLine{"A06-AUTO", a06AutoOn, "300.25", "Synthetic automatic deposit", ""},
	)
	if imported.AutoMatched != 1 {
		t.Fatalf("automatic matches %d, want 1", imported.AutoMatched)
	}
	dep := e.dated(e.staff, TypeDeposit, a06DepositCents, a06DepositOn, "ach", "")
	wdIn := e.in(TypeWithdrawal, a06WithdrawalCents)
	wdIn.Description, wdIn.EffectiveOn, wdIn.CheckNumber = "Synthetic withdrawal", a06WithdrawalOn, "1001"
	wd := e.post(e.attorney, wdIn).Entry
	inLine := a06LineByAmount(t, e, a06DepositCents)
	outLine := a06LineByAmount(t, e, -a06WithdrawalCents)
	manualIn := a06MatchByHand(t, e, inLine, dep)
	manualOut := a06MatchByHand(t, e, outLine, wd)
	if manualIn.AmountCents != a06DepositCents || manualOut.AmountCents != -a06WithdrawalCents {
		t.Fatalf("manual match amounts %+v %+v", manualIn, manualOut)
	}

	reloaded := a06ReloadBookAmounts(t, e)
	if _, ok := reloaded[a06DepositCents]; !ok {
		t.Fatalf("reloaded book lost +1250.25 match amount: %+v", reloaded)
	}
	if _, ok := reloaded[-a06WithdrawalCents]; !ok {
		t.Fatalf("reloaded book lost -250.10 match amount: %+v", reloaded)
	}
	if _, ok := reloaded[a06AutoCents]; !ok {
		t.Fatalf("reloaded book lost 300.25 match amount: %+v", reloaded)
	}
	if _, zero := reloaded[0]; zero {
		t.Fatalf("reloaded matched pairs displayed zero: %+v", reloaded)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	code, page, _ := attorney.do("GET", "/trust/bank/"+string(e.account), nil)
	if code != http.StatusOK {
		t.Fatalf("bank lines %d %s", code, page)
	}
	screen := a06MatchedAmountsOnPage(string(page))
	if !a06ContainsAll(screen, "1250.25", "-250.10", "300.25") {
		t.Fatalf("matched screen amounts %v, page %s", screen, page)
	}
	if a06ContainsAll(screen, "0.00") {
		t.Fatalf("matched screen still shows a zero amount: %v", screen)
	}

	ws, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a06End, nil)
	if err != nil || !ws.Balanced || ws.BookCents != a06BookCents {
		t.Fatalf("matched worksheet %+v %v", ws, err)
	}
	rec := e.reconcile(e.attorney, a06End, a06BookCents)
	so, err := e.sign(e.attorney, rec.ID, "")
	if err != nil || !so.Balanced {
		t.Fatalf("sign %+v %v", so, err)
	}
	if len(so.MatchGroups) != 3 {
		t.Fatalf("signed match groups %+v", so.MatchGroups)
	}
	for _, g := range so.MatchGroups {
		if g.AmountCents == 0 {
			t.Fatalf("signed match group stored a zero amount: %+v", g)
		}
	}

	code, page, _ = attorney.do("GET", "/trust/bank/"+string(e.account), nil)
	if code != http.StatusOK {
		t.Fatalf("bank lines after sign %d %s", code, page)
	}
	screen = a06MatchedAmountsOnPage(string(page))
	if !a06ContainsAll(screen, "1250.25", "-250.10", "300.25") {
		t.Fatalf("matched screen after reload %v", screen)
	}

	csvBody, _, err := e.svc.ReportCSV(e.ctx, e.accountant, rec.ID, SectionMatches)
	if err != nil {
		t.Fatal(err)
	}
	csvAmounts := a06CSVAmounts(t, csvBody)
	if !a06ContainsAll(csvAmounts, "1250.25", "-250.10", "300.25") {
		t.Fatalf("match CSV amounts %v\n%s", csvAmounts, csvBody)
	}
	if a06ContainsAll(csvAmounts, "0.00") {
		t.Fatalf("match CSV still shows a zero amount: %v\n%s", csvAmounts, csvBody)
	}
	code, httpCSV, _ := attorney.do("GET", "/trust/reconciliations/"+string(rec.ID)+"/report?format=csv&section=match_groups", nil)
	if code != http.StatusOK || !a06ContainsAll(a06CSVAmounts(t, httpCSV), "1250.25", "-250.10", "300.25") {
		t.Fatalf("HTTP match CSV %d %s", code, httpCSV)
	}

	var storedIn, storedOut, storedAuto int64
	if err := e.db.QueryRowContext(e.ctx, `SELECT amount_cents FROM bank_statement_lines WHERE id = $1`, string(inLine.ID)).Scan(&storedIn); err != nil {
		t.Fatal(err)
	}
	if err := e.db.QueryRowContext(e.ctx, `SELECT amount_cents FROM bank_statement_lines WHERE id = $1`, string(outLine.ID)).Scan(&storedOut); err != nil {
		t.Fatal(err)
	}
	autoLine := a06LineByAmount(t, e, a06AutoCents)
	if err := e.db.QueryRowContext(e.ctx, `SELECT amount_cents FROM bank_statement_lines WHERE id = $1`, string(autoLine.ID)).Scan(&storedAuto); err != nil {
		t.Fatal(err)
	}
	if storedIn != a06DepositCents || storedOut != -a06WithdrawalCents || storedAuto != a06AutoCents {
		t.Fatalf("persisted bank amounts %d %d %d", storedIn, storedOut, storedAuto)
	}
	if auto.ID.IsZero() {
		t.Fatal("automatic deposit was not stored")
	}
}

// History, the worksheet and the signed report label raw and adjusted differences
// separately. Frozen signed totals stay put across reopen and re-sign. A one-cent
// unresolved difference remains visible and unsigned.
func TestPGA06HistoryLabelsDifferencesAndVersions(t *testing.T) {
	e := newEnv(t)
	a06Freeze(e)
	e.withReports()
	if _, err := e.reg.Set(e.ctx, "trust.recon_allow_unbalanced_signoff", "false", e.admin); err != nil {
		t.Fatal(err)
	}
	dep := e.dated(e.staff, TypeDeposit, a06DepositCents, a06DepositOn, "ach", "")
	wdIn := e.in(TypeWithdrawal, a06OutstandingCents)
	wdIn.Description, wdIn.EffectiveOn, wdIn.CheckNumber = "Synthetic outstanding check", a06WithdrawalOn, "1001"
	wd := e.post(e.attorney, wdIn).Entry
	imported := a06Import(t, e, "a06-outstanding.ofx", "1250.25",
		ofxLine{"A06-IN", a06DepositOn, "1250.25", "Synthetic deposit", ""},
	)
	if imported.AutoMatched != 1 {
		t.Fatalf("automatic matches %d, want 1", imported.AutoMatched)
	}
	if dep.ID.IsZero() || wd.ID.IsZero() {
		t.Fatal("ledger fixtures were not stored")
	}

	ws, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a06End, nil)
	if err != nil || !ws.Balanced || *ws.StatementBalanceCents != a06DepositCents || ws.BookCents != a06OutstandingBook ||
		ws.OutstandingOutCents != a06OutstandingCents || *ws.AdjustedBankCents != ws.BookCents {
		t.Fatalf("outstanding worksheet %+v %v", ws, err)
	}

	rec := e.reconcile(e.attorney, a06End, a06DepositCents)
	if rec.StatementDifferenceCents != a06RawWithOutstanding || rec.LedgerTotalCents != a06OutstandingBook {
		t.Fatalf("stored raw figures %+v", rec)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	admin := e.as(t, srv, "admin")
	code, page, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a06End, nil)
	text := string(page)
	if code != http.StatusOK || !strings.Contains(text, "Raw difference") || !strings.Contains(text, "Adjusted difference") ||
		!strings.Contains(text, "250.10") || !strings.Contains(text, "0.00") {
		t.Fatalf("worksheet labels %d %s", code, page)
	}

	code, page, _ = attorney.do("GET", "/trust/reconciliation", nil)
	hist := string(page)
	if code != http.StatusOK || !strings.Contains(hist, "Raw difference") || !strings.Contains(hist, "Adjusted difference") ||
		!strings.Contains(hist, "Draft") || !strings.Contains(hist, "250.10") {
		t.Fatalf("draft history %d %s", code, page)
	}
	rows := a06HistoryCSV(t, e)
	if len(rows) != 1 || rows[0]["statement_difference"] != "250.10" || rows[0]["adjusted_difference"] != "0.00" || rows[0]["signoff"] != "Draft" {
		t.Fatalf("draft history CSV %+v", rows)
	}

	so, err := e.sign(e.attorney, rec.ID, "")
	if err != nil || !so.Balanced || so.Worksheet.BookCents != rec.LedgerTotalCents {
		t.Fatalf("sign outstanding %+v %v", so, err)
	}
	frozenBook := so.Worksheet.BookCents
	frozenAdj := *so.Worksheet.AdjustedBankCents
	code, page, _ = attorney.do("GET", "/trust/reconciliation", nil)
	hist = string(page)
	if code != http.StatusOK || !strings.Contains(hist, "Signed, version 1") || !strings.Contains(hist, "Raw difference") ||
		!strings.Contains(hist, "Adjusted difference") {
		t.Fatalf("signed history %d %s", code, page)
	}
	code, page, _ = attorney.do("GET", "/trust/reconciliations/"+string(rec.ID), nil)
	signedPage := string(page)
	if code != http.StatusOK || !strings.Contains(signedPage, "Raw difference") || !strings.Contains(signedPage, "Adjusted difference") ||
		!strings.Contains(signedPage, "250.10") || !strings.Contains(signedPage, "Signed, version 1") {
		t.Fatalf("signed page labels %d %s", code, page)
	}
	summary, _, err := e.svc.ReportCSV(e.ctx, e.accountant, rec.ID, SectionSummary)
	if err != nil || !strings.Contains(string(summary), "Raw difference") || !strings.Contains(string(summary), "Adjusted difference") ||
		!strings.Contains(string(summary), "250.10") {
		t.Fatalf("summary CSV %v\n%s", err, summary)
	}

	reopened, err := e.svc.ReopenReconciliation(e.ctx, e.admin, rec.ID, ReopenInput{Reason: "Synthetic A06 review"}, "")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := e.svc.ReconciliationSignoff(e.ctx, e.accountant, rec.ID)
	if err != nil || !kept.Reopened || kept.Worksheet.BookCents != frozenBook || *kept.Worksheet.AdjustedBankCents != frozenAdj ||
		kept.Worksheet.StatementBalanceCents == nil || *kept.Worksheet.StatementBalanceCents != a06DepositCents {
		t.Fatalf("reopened version 1 lost frozen totals %+v %v", kept, err)
	}
	var storedDiff, storedLedger, storedStatement int64
	if err := e.db.QueryRowContext(e.ctx, `SELECT difference_cents, ledger_total_cents, statement_balance_cents FROM trust_reconciliations WHERE id = $1`, string(rec.ID)).
		Scan(&storedDiff, &storedLedger, &storedStatement); err != nil {
		t.Fatal(err)
	}
	if storedDiff != a06RawWithOutstanding || storedLedger != rec.LedgerTotalCents || storedStatement != a06DepositCents {
		t.Fatalf("historical recon row changed: diff %d ledger %d statement %d", storedDiff, storedLedger, storedStatement)
	}

	code, page, _ = attorney.do("GET", "/trust/reconciliation", nil)
	hist = string(page)
	if code != http.StatusOK || !strings.Contains(hist, "Version 1, reopened") || !strings.Contains(hist, "Draft") {
		t.Fatalf("reopened history %d %s", code, page)
	}

	centBalance := a06DepositCents + a06CentCents
	live, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, a06End, &centBalance)
	if err != nil || live.Balanced || live.BookCents != frozenBook || live.AdjustedBankCents == nil ||
		*live.AdjustedBankCents-live.BookCents != a06CentCents {
		t.Fatalf("one-cent worksheet %+v %v", live, err)
	}
	if _, err := e.svc.SignWorksheet(e.ctx, e.attorney, SignWorksheetInput{TrustAccountID: e.account, EndOn: a06End, StatementBalanceCents: &centBalance}, ""); apiCode(err) != "conflict" {
		t.Fatalf("one-cent sign-off %v", err)
	}
	if _, err := e.svc.ReconciliationSignoff(e.ctx, e.attorney, reopened.Reconciliation.ID); apiCode(err) != "not_found" {
		t.Fatalf("one-cent version became signed: %v", err)
	}

	code, page, _ = attorney.do("GET", "/trust/reconciliations/"+string(reopened.Reconciliation.ID), nil)
	draftPage := string(page)
	if code != http.StatusOK || !strings.Contains(draftPage, "Draft") {
		t.Fatalf("one-cent draft page %d %s", code, page)
	}
	code, page, _ = attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+a06End+"&statement_balance=1250.26", nil)
	wsPage := string(page)
	if code != http.StatusOK || strings.Contains(wsPage, "<strong>Balanced.</strong>") || !strings.Contains(wsPage, "0.01") ||
		!strings.Contains(wsPage, "Raw difference") || !strings.Contains(wsPage, "Adjusted difference") {
		t.Fatalf("one-cent worksheet page %d %s", code, page)
	}
	code, page, _ = attorney.do("GET", "/trust/reconciliation", nil)
	hist = string(page)
	if code != http.StatusOK || !strings.Contains(hist, "Draft") || !strings.Contains(hist, "Version 1, reopened") ||
		strings.Contains(hist, "Signed, version 2") {
		t.Fatalf("one-cent history %d %s", code, page)
	}

	v2, err := e.sign(e.attorney, reopened.Reconciliation.ID, "")
	if err != nil || v2.Version != 2 || !v2.Balanced || v2.Worksheet.BookCents != frozenBook {
		t.Fatalf("re-sign %+v %v", v2, err)
	}
	first, err := e.svc.ReconciliationSignoff(e.ctx, e.accountant, rec.ID)
	if err != nil || first.Worksheet.BookCents != frozenBook || *first.Worksheet.AdjustedBankCents != frozenAdj || !first.Reopened {
		t.Fatalf("version 1 after re-sign %+v %v", first, err)
	}
	code, page, _ = attorney.do("GET", "/trust/reconciliation", nil)
	hist = string(page)
	if code != http.StatusOK || !strings.Contains(hist, "Signed, version 2") || !strings.Contains(hist, "Version 1, reopened") {
		t.Fatalf("re-signed history %d %s", code, page)
	}
	code, page, _ = admin.do("GET", "/trust/reconciliations/"+string(rec.ID), nil)
	if code != http.StatusOK || !strings.Contains(string(page), "1250.25") || !strings.Contains(string(page), "Reopened") {
		t.Fatalf("version 1 page after re-sign %d %s", code, page)
	}
}

func a06Fact(page, label string) string {
	m := regexp.MustCompile(`<dt>` + regexp.QuoteMeta(label) + `</dt><dd[^>]*>([^<]*)</dd>`).FindStringSubmatch(page)
	if m == nil {
		return ""
	}
	return m[1]
}

func a06HistoryCells(page, recID string) []string {
	needle := `href="/trust/reconciliations/` + recID + `"`
	for _, row := range regexp.MustCompile(`(?s)<tr>.*?</tr>`).FindAllString(page, -1) {
		if !strings.Contains(row, needle) {
			continue
		}
		var cells []string
		for _, cell := range regexp.MustCompile(`<td class="num[^"]*">([^<]*)</td>`).FindAllStringSubmatch(row, -1) {
			cells = append(cells, cell[1])
		}
		return cells
	}
	return nil
}

func a06CSVRow(t *testing.T, rows []map[string]string, recID string) map[string]string {
	t.Helper()
	for _, row := range rows {
		if row["reconciliation_id"] == recID {
			return row
		}
	}
	t.Fatalf("history CSV has no row for %s: %+v", recID, rows)
	return nil
}

func a06SummaryValue(t *testing.T, raw []byte, item string) string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if len(row) >= 2 && row[0] == item {
			return row[1]
		}
	}
	t.Fatalf("summary CSV has no %q: %s", item, raw)
	return ""
}

func a06WantSignedFigures(t *testing.T, where, statement, ledger, raw, adjusted string) {
	t.Helper()
	if statement != "1250.25" || ledger != "1000.15" || raw != "250.10" || adjusted != "0.00" {
		t.Fatalf("%s figures statement=%s ledger=%s raw=%s adjusted=%s", where, statement, ledger, raw, adjusted)
	}
}

func a06AssertSignedSurfaces(t *testing.T, e *env, attorney caller, recID domain.ID) {
	t.Helper()
	code, page, _ := attorney.do("GET", "/trust/reconciliations/"+string(recID), nil)
	detail := string(page)
	if code != http.StatusOK {
		t.Fatalf("signed detail %d %s", code, page)
	}
	a06WantSignedFigures(t, "signed detail", a06Fact(detail, "Statement balance"), a06Fact(detail, "Trust ledger total"),
		a06Fact(detail, "Raw difference"), a06Fact(detail, "Adjusted difference"))

	code, page, _ = attorney.do("GET", "/trust/reconciliation", nil)
	if code != http.StatusOK {
		t.Fatalf("history %d %s", code, page)
	}
	cells := a06HistoryCells(string(page), string(recID))
	if len(cells) < 5 {
		t.Fatalf("history row for %s: %v\n%s", recID, cells, page)
	}
	a06WantSignedFigures(t, "history table", cells[0], cells[1], cells[3], cells[4])

	row := a06CSVRow(t, a06HistoryCSV(t, e), string(recID))
	a06WantSignedFigures(t, "history CSV", row["statement_balance"], row["ledger_total"], row["raw_difference"], row["adjusted_difference"])
	if row["statement_difference"] != "250.10" {
		t.Fatalf("history CSV statement_difference %s", row["statement_difference"])
	}

	summary, _, err := e.svc.ReportCSV(e.ctx, e.accountant, recID, SectionSummary)
	if err != nil {
		t.Fatal(err)
	}
	a06WantSignedFigures(t, "signed summary CSV", a06SummaryValue(t, summary, "Statement balance"),
		a06SummaryValue(t, summary, "Trust ledger balance"), a06SummaryValue(t, summary, "Raw difference"),
		a06SummaryValue(t, summary, "Adjusted difference"))
}

// A draft saved before an outstanding check is posted keeps its stored totals.
// After sign-off, every signed surface reads the frozen snapshot, including after
// reopen and signing version 2.
func TestPGA06SignedFiguresFollowFrozenSnapshotWhenDraftPredatesCheck(t *testing.T) {
	e := newEnv(t)
	a06Freeze(e)
	e.withReports()
	if _, err := e.reg.Set(e.ctx, "trust.recon_allow_unbalanced_signoff", "false", e.admin); err != nil {
		t.Fatal(err)
	}
	dep := e.dated(e.staff, TypeDeposit, a06DepositCents, a06DepositOn, "ach", "")
	imported := a06Import(t, e, "a06-draft-first.ofx", "1250.25",
		ofxLine{"A06-IN", a06DepositOn, "1250.25", "Synthetic deposit", ""},
	)
	if imported.AutoMatched != 1 {
		t.Fatalf("automatic matches %d, want 1", imported.AutoMatched)
	}
	if dep.ID.IsZero() {
		t.Fatal("deposit was not stored")
	}

	rec := e.reconcile(e.attorney, a06End, a06DepositCents)
	if rec.StatementBalanceCents != a06DepositCents || rec.LedgerTotalCents != a06DepositCents || rec.StatementDifferenceCents != 0 {
		t.Fatalf("draft saved before the outstanding check %+v", rec)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	code, page, _ := attorney.do("GET", "/trust/reconciliations/"+string(rec.ID), nil)
	draftPage := string(page)
	if code != http.StatusOK || a06Fact(draftPage, "Trust ledger total") != "1250.25" || a06Fact(draftPage, "Raw difference") != "0.00" ||
		!strings.Contains(draftPage, "Draft") {
		t.Fatalf("unsigned draft still reads the saved row %d %s", code, page)
	}

	wdIn := e.in(TypeWithdrawal, a06OutstandingCents)
	wdIn.Description, wdIn.EffectiveOn, wdIn.CheckNumber = "Synthetic outstanding check", a06WithdrawalOn, "1001"
	wd := e.post(e.attorney, wdIn).Entry
	if wd.ID.IsZero() {
		t.Fatal("outstanding check was not stored")
	}

	so, err := e.sign(e.attorney, rec.ID, "")
	if err != nil || !so.Balanced || so.Worksheet.BookCents != a06OutstandingBook || so.Worksheet.StatementBalanceCents == nil ||
		*so.Worksheet.StatementBalanceCents != a06DepositCents {
		t.Fatalf("sign after later outstanding check %+v %v", so, err)
	}
	if d := adjustedDifference(so.Worksheet); d == nil || *d != 0 {
		t.Fatalf("signed adjusted difference %+v", so.Worksheet)
	}

	var storedDiff, storedLedger, storedStatement int64
	if err := e.db.QueryRowContext(e.ctx, `SELECT difference_cents, ledger_total_cents, statement_balance_cents FROM trust_reconciliations WHERE id = $1`, string(rec.ID)).
		Scan(&storedDiff, &storedLedger, &storedStatement); err != nil {
		t.Fatal(err)
	}
	if storedDiff != 0 || storedLedger != a06DepositCents || storedStatement != a06DepositCents {
		t.Fatalf("signing rewrote the saved draft row: diff %d ledger %d statement %d", storedDiff, storedLedger, storedStatement)
	}

	a06AssertSignedSurfaces(t, e, attorney, rec.ID)

	reopened, err := e.svc.ReopenReconciliation(e.ctx, e.admin, rec.ID, ReopenInput{Reason: "Synthetic A06 snapshot review"}, "")
	if err != nil {
		t.Fatal(err)
	}
	a06AssertSignedSurfaces(t, e, attorney, rec.ID)

	v2, err := e.sign(e.attorney, reopened.Reconciliation.ID, "")
	if err != nil || v2.Version != 2 || !v2.Balanced || v2.Worksheet.BookCents != a06OutstandingBook {
		t.Fatalf("sign version 2 %+v %v", v2, err)
	}
	a06AssertSignedSurfaces(t, e, attorney, rec.ID)
	a06AssertSignedSurfaces(t, e, attorney, reopened.Reconciliation.ID)

	if err := e.db.QueryRowContext(e.ctx, `SELECT difference_cents, ledger_total_cents, statement_balance_cents FROM trust_reconciliations WHERE id = $1`, string(rec.ID)).
		Scan(&storedDiff, &storedLedger, &storedStatement); err != nil {
		t.Fatal(err)
	}
	if storedDiff != 0 || storedLedger != a06DepositCents || storedStatement != a06DepositCents {
		t.Fatalf("reopen or version 2 rewrote version 1's saved row: diff %d ledger %d statement %d", storedDiff, storedLedger, storedStatement)
	}
}

// A reopened signed version headlines Version N, reopened, matching History.
func TestPGA06ReopenedDetailHeadlinesVersionReopened(t *testing.T) {
	e := newEnv(t)
	a06Freeze(e)
	e.withReports()
	dep := e.dated(e.staff, TypeDeposit, a06DepositCents, a06DepositOn, "ach", "")
	imported := a06Import(t, e, "a06-reopen-headline.ofx", "1250.25",
		ofxLine{"A06-IN", a06DepositOn, "1250.25", "Synthetic deposit", ""},
	)
	if imported.AutoMatched != 1 || dep.ID.IsZero() {
		t.Fatalf("fixtures auto=%d deposit=%s", imported.AutoMatched, dep.ID)
	}
	rec := e.reconcile(e.attorney, a06End, a06DepositCents)
	so, err := e.sign(e.attorney, rec.ID, "")
	if err != nil || so.Version != 1 {
		t.Fatalf("sign %+v %v", so, err)
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	code, page, _ := attorney.do("GET", "/trust/reconciliations/"+string(rec.ID), nil)
	if code != http.StatusOK || !strings.Contains(string(page), "Signed, version 1") {
		t.Fatalf("active signed headline %d %s", code, page)
	}

	if _, err := e.svc.ReopenReconciliation(e.ctx, e.admin, rec.ID, ReopenInput{Reason: "Synthetic A06 reopen headline"}, ""); err != nil {
		t.Fatal(err)
	}
	code, page, _ = attorney.do("GET", "/trust/reconciliation", nil)
	if code != http.StatusOK || !strings.Contains(string(page), "Version 1, reopened") {
		t.Fatalf("reopened history %d %s", code, page)
	}
	code, page, _ = attorney.do("GET", "/trust/reconciliations/"+string(rec.ID), nil)
	text := string(page)
	if code != http.StatusOK || !strings.Contains(text, "Version 1, reopened") {
		t.Fatalf("reopened detail headline %d %s", code, page)
	}
	if strings.Contains(text, "Signed, version 1") {
		t.Fatalf("reopened detail still headlines Signed, version 1: %s", page)
	}
}

func a06GET(client *http.Client, base, as, path string) (int, []byte, error) {
	req, err := http.NewRequest(http.MethodGet, base+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-Test-As", as)
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return res.StatusCode, body, err
}

func a06HistorySignoff(page, recID string) string {
	needle := `href="/trust/reconciliations/` + recID + `"`
	for _, row := range regexp.MustCompile(`(?s)<tr>.*?</tr>`).FindAllString(page, -1) {
		if !strings.Contains(row, needle) {
			continue
		}
		m := regexp.MustCompile(`<a href="/trust/reconciliations/` + regexp.QuoteMeta(recID) + `">([^<]*)</a>`).FindStringSubmatch(row)
		if m != nil {
			return m[1]
		}
	}
	return ""
}

func a06FindCSVRow(raw []byte, recID string) (map[string]string, error) {
	records, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("history CSV has no data rows")
	}
	idx := map[string]int{}
	for i, col := range records[0] {
		idx[col] = i
	}
	for _, rec := range records[1:] {
		row := map[string]string{}
		for col, i := range idx {
			if i < len(rec) {
				row[col] = rec[i]
			}
		}
		if row["reconciliation_id"] == recID {
			return row, nil
		}
	}
	return nil, fmt.Errorf("history CSV has no row for %s", recID)
}

func a06AssertHistoryRowConsistent(t *testing.T, where, status, ledger, raw string) {
	t.Helper()
	switch status {
	case "Signed, version 1":
		if ledger != "1000.15" || raw != "250.10" {
			t.Fatalf("%s labeled %s with draft figures ledger=%s raw=%s", where, status, ledger, raw)
		}
	case "Draft":
		if ledger != "1250.25" || raw != "0.00" {
			t.Fatalf("%s labeled %s with signed figures ledger=%s raw=%s", where, status, ledger, raw)
		}
	default:
		t.Fatalf("%s unexpected sign-off %q ledger=%s raw=%s", where, status, ledger, raw)
	}
}

// A concurrent sign-off must not let History or its CSV label a row Signed,
// version 1 while still showing the saved draft totals.
func TestPGA06HistorySignoffReadStaysConsistent(t *testing.T) {
	e := newEnv(t)
	a06Freeze(e)
	e.withReports()
	dep := e.dated(e.staff, TypeDeposit, a06DepositCents, a06DepositOn, "ach", "")
	imported := a06Import(t, e, "a06-history-race.ofx", "1250.25",
		ofxLine{"A06-IN", a06DepositOn, "1250.25", "Synthetic deposit", ""},
	)
	if imported.AutoMatched != 1 || dep.ID.IsZero() {
		t.Fatalf("fixtures auto=%d deposit=%s", imported.AutoMatched, dep.ID)
	}
	rec := e.reconcile(e.attorney, a06End, a06DepositCents)
	if rec.LedgerTotalCents != a06DepositCents || rec.StatementDifferenceCents != 0 {
		t.Fatalf("draft saved before the outstanding check %+v", rec)
	}
	wdIn := e.in(TypeWithdrawal, a06OutstandingCents)
	wdIn.Description, wdIn.EffectiveOn, wdIn.CheckNumber = "Synthetic outstanding check", a06WithdrawalOn, "1001"
	if wd := e.post(e.attorney, wdIn).Entry; wd.ID.IsZero() {
		t.Fatal("outstanding check was not stored")
	}

	srv := e.server(t)
	client := srv.Client()
	historyPath := "/trust/reconciliation?trust_account_id=" + string(e.account)
	csvPath := "/api/v1/reports/reconciliations?format=csv&trust_account_id=" + string(e.account)

	const readers = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan string, readers*80)
	checkPage := func(page string) {
		status := a06HistorySignoff(page, string(rec.ID))
		cells := a06HistoryCells(page, string(rec.ID))
		if status == "" || len(cells) < 4 {
			errCh <- "history page missing row: " + page
			return
		}
		if status == "Signed, version 1" && (cells[1] != "1000.15" || cells[3] != "250.10") {
			errCh <- "history page labeled Signed, version 1 with ledger=" + cells[1] + " raw=" + cells[3]
			return
		}
		if status == "Draft" && (cells[1] != "1250.25" || cells[3] != "0.00") {
			errCh <- "history page labeled Draft with ledger=" + cells[1] + " raw=" + cells[3]
		}
	}
	checkCSV := func(raw []byte) {
		row, err := a06FindCSVRow(raw, string(rec.ID))
		if err != nil {
			errCh <- err.Error()
			return
		}
		if row["signoff"] == "Signed, version 1" && (row["ledger_total"] != "1000.15" || row["raw_difference"] != "250.10") {
			errCh <- "history CSV labeled Signed, version 1 with ledger=" + row["ledger_total"] + " raw=" + row["raw_difference"]
			return
		}
		if row["signoff"] == "Draft" && (row["ledger_total"] != "1250.25" || row["raw_difference"] != "0.00") {
			errCh <- "history CSV labeled Draft with ledger=" + row["ledger_total"] + " raw=" + row["raw_difference"]
		}
	}

	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for n := 0; n < 40; n++ {
				code, page, err := a06GET(client, srv.URL, "attorney", historyPath)
				if err != nil || code != http.StatusOK {
					errCh <- "history page read failed"
					return
				}
				checkPage(string(page))
				code, csvBody, err := a06GET(client, srv.URL, "accountant", csvPath)
				if err != nil || code != http.StatusOK {
					errCh <- "history CSV read failed"
					return
				}
				checkCSV(csvBody)
				rep, err := e.svc.ReconciliationReport(e.ctx, e.accountant, e.account)
				if err != nil {
					errCh <- "history report read failed: " + err.Error()
					return
				}
				var row map[string]string
				for _, candidate := range rep.Rows {
					if candidate["reconciliation_id"] == string(rec.ID) {
						row = candidate
						break
					}
				}
				if row == nil {
					errCh <- "history report missing row"
					return
				}
				if row["signoff"] == "Signed, version 1" && (row["ledger_total"] != "1000.15" || row["raw_difference"] != "250.10") {
					errCh <- "history report labeled Signed, version 1 with ledger=" + row["ledger_total"] + " raw=" + row["raw_difference"]
					return
				}
			}
		}()
	}
	close(start)
	time.Sleep(20 * time.Millisecond)
	so, err := e.sign(e.attorney, rec.ID, "")
	if err != nil || so.Version != 1 || so.Worksheet.BookCents != a06OutstandingBook {
		t.Fatalf("concurrent sign %+v %v", so, err)
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}

	code, page, _ := e.as(t, srv, "attorney").do("GET", historyPath, nil)
	if code != http.StatusOK {
		t.Fatalf("signed history %d %s", code, page)
	}
	a06AssertHistoryRowConsistent(t, "history page", a06HistorySignoff(string(page), string(rec.ID)),
		a06HistoryCells(string(page), string(rec.ID))[1], a06HistoryCells(string(page), string(rec.ID))[3])
	row := a06CSVRow(t, a06HistoryCSV(t, e), string(rec.ID))
	a06AssertHistoryRowConsistent(t, "history CSV", row["signoff"], row["ledger_total"], row["raw_difference"])
}

// The signed detail page reads the account's sign-off rows once and uses that
// list for both the headline and the frozen figures.
func TestPGA06SignedDetailReadsSignoffOnce(t *testing.T) {
	e := newEnv(t)
	a06Freeze(e)
	e.withReports()
	dep := e.dated(e.staff, TypeDeposit, a06DepositCents, a06DepositOn, "ach", "")
	imported := a06Import(t, e, "a06-detail-once.ofx", "1250.25",
		ofxLine{"A06-IN", a06DepositOn, "1250.25", "Synthetic deposit", ""},
	)
	if imported.AutoMatched != 1 || dep.ID.IsZero() {
		t.Fatalf("fixtures auto=%d deposit=%s", imported.AutoMatched, dep.ID)
	}
	rec := e.reconcile(e.attorney, a06End, a06DepositCents)
	wdIn := e.in(TypeWithdrawal, a06OutstandingCents)
	wdIn.Description, wdIn.EffectiveOn, wdIn.CheckNumber = "Synthetic outstanding check", a06WithdrawalOn, "1001"
	if wd := e.post(e.attorney, wdIn).Entry; wd.ID.IsZero() {
		t.Fatal("outstanding check was not stored")
	}

	srv := e.server(t)
	client := srv.Client()
	detailPath := "/trust/reconciliations/" + string(rec.ID)
	const readers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan string, readers*40)
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for n := 0; n < 30; n++ {
				code, page, err := a06GET(client, srv.URL, "attorney", detailPath)
				if err != nil || code != http.StatusOK {
					errCh <- "detail page read failed"
					return
				}
				text := string(page)
				ledger, raw := a06Fact(text, "Trust ledger total"), a06Fact(text, "Raw difference")
				switch {
				case strings.Contains(text, "Signed, version 1"):
					if ledger != "1000.15" || raw != "250.10" {
						errCh <- "detail labeled Signed, version 1 with ledger=" + ledger + " raw=" + raw
						return
					}
				case strings.Contains(text, "Draft"):
					if ledger != "1250.25" || raw != "0.00" {
						errCh <- "detail labeled Draft with ledger=" + ledger + " raw=" + raw
						return
					}
				default:
					errCh <- "detail missing Draft or Signed headline"
					return
				}
			}
		}()
	}
	close(start)
	time.Sleep(15 * time.Millisecond)
	if so, err := e.sign(e.attorney, rec.ID, ""); err != nil || so.Version != 1 {
		t.Fatalf("concurrent detail sign %+v %v", so, err)
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
}

// One sign-off snapshot drives history totals, status, and adjusted difference.
func TestA06HistoryViewUsesOneSignoffSnapshot(t *testing.T) {
	statement, book, adjustedBank := a06DepositCents, a06OutstandingBook, a06OutstandingBook
	rec := Reconciliation{ID: "rec-a06", StatementBalanceCents: statement, LedgerTotalCents: statement, StatementDifferenceCents: 0}
	raw, err := json.Marshal(signoffSnapshot{Worksheet: Worksheet{
		StatementBalanceCents: &statement, BookCents: book, AdjustedBankCents: &adjustedBank, ClientsCents: book,
	}})
	if err != nil {
		t.Fatal(err)
	}
	signed := map[domain.ID]signoffRow{rec.ID: {Reconciliation: rec.ID, Action: signoffAction, Version: 1, Snapshot: string(raw)}}
	display, err := historyDisplayReconsFrom([]Reconciliation{rec}, signed)
	if err != nil {
		t.Fatal(err)
	}
	labels := signoffLabelsFrom([]Reconciliation{rec}, signed, map[domain.ID]bool{})
	if labels[rec.ID] != "Signed, version 1" {
		t.Fatalf("label %q", labels[rec.ID])
	}
	if display[0].LedgerTotalCents != a06OutstandingBook || display[0].StatementDifferenceCents != a06RawWithOutstanding {
		t.Fatalf("signed snapshot figures %+v", display[0])
	}
	draftLabels := signoffLabelsFrom([]Reconciliation{rec}, map[domain.ID]signoffRow{}, map[domain.ID]bool{})
	draftDisplay, err := historyDisplayReconsFrom([]Reconciliation{rec}, map[domain.ID]signoffRow{})
	if err != nil {
		t.Fatal(err)
	}
	if draftLabels[rec.ID] != "Draft" || draftDisplay[0].LedgerTotalCents != statement || draftDisplay[0].StatementDifferenceCents != 0 {
		t.Fatalf("draft snapshot figures %+v %q", draftDisplay[0], draftLabels[rec.ID])
	}
	accountSigned := map[domain.ID]signoffRow{rec.ID: {Reconciliation: rec.ID, Account: "acct-a06", StatementOn: "2026-11-30", Action: signoffAction}}
	if got := signedThroughFromHistory(accountSigned, map[domain.ID]bool{}, "acct-a06"); got != "2026-11-30" {
		t.Fatalf("live signedThrough %q", got)
	}
	if got := signedThroughFromHistory(accountSigned, map[domain.ID]bool{rec.ID: true}, "acct-a06"); got != "" {
		t.Fatalf("reopened signedThrough %q", got)
	}
}

// Draft history computes the adjusted difference from the worksheet without a
// second trust_reconciliation_signoffs read. HTML and CSV each stay on the one
// snapshot already loaded for totals and status.
func TestPGA06DraftHistoryReadsSignoffOnce(t *testing.T) {
	e := newEnv(t)
	a06Freeze(e)
	e.withReports()
	dep := e.dated(e.staff, TypeDeposit, a06DepositCents, a06DepositOn, "ach", "")
	imported := a06Import(t, e, "a06-draft-once.ofx", "1250.25",
		ofxLine{"A06-IN", a06DepositOn, "1250.25", "Synthetic deposit", ""},
	)
	if imported.AutoMatched != 1 || dep.ID.IsZero() {
		t.Fatalf("fixtures auto=%d deposit=%s", imported.AutoMatched, dep.ID)
	}
	rec := e.reconcile(e.attorney, a06End, a06DepositCents)
	wdIn := e.in(TypeWithdrawal, a06OutstandingCents)
	wdIn.Description, wdIn.EffectiveOn, wdIn.CheckNumber = "Synthetic outstanding check", a06WithdrawalOn, "1001"
	if wd := e.post(e.attorney, wdIn).Entry; wd.ID.IsZero() {
		t.Fatal("outstanding check was not stored")
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	accountant := e.as(t, srv, "accountant")
	historyPath := "/trust/reconciliation?trust_account_id=" + string(e.account)
	csvPath := "/api/v1/reports/reconciliations?format=csv&trust_account_id=" + string(e.account)

	signoffReads.Store(0)
	code, page, _ := attorney.do("GET", historyPath, nil)
	htmlReads := signoffReads.Load()
	hist := string(page)
	cells := a06HistoryCells(hist, string(rec.ID))
	if code != http.StatusOK || a06HistorySignoff(hist, string(rec.ID)) != "Draft" || len(cells) < 5 ||
		cells[1] != "1250.25" || cells[3] != "0.00" || cells[4] != "0.00" {
		t.Fatalf("draft history %d cells=%v %s", code, cells, page)
	}
	if htmlReads != 1 {
		t.Fatalf("draft HTML history sign-off reads %d, want 1", htmlReads)
	}

	signoffReads.Store(0)
	code, csvBody, _ := accountant.do("GET", csvPath, nil)
	csvReads := signoffReads.Load()
	if code != http.StatusOK {
		t.Fatalf("draft history CSV %d %s", code, csvBody)
	}
	row, err := a06FindCSVRow(csvBody, string(rec.ID))
	if err != nil {
		t.Fatal(err)
	}
	if row["signoff"] != "Draft" || row["ledger_total"] != "1250.25" || row["raw_difference"] != "0.00" || row["adjusted_difference"] != "0.00" {
		t.Fatalf("draft history CSV %+v", row)
	}
	if csvReads != 1 {
		t.Fatalf("draft CSV history sign-off reads %d, want 1", csvReads)
	}
}
