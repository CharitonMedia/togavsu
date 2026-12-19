package trust

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// fakeReports stands in for the core's files store and PDF writer in the trust package's
// tests. It keeps each saved report and the document it was drawn from. The core's own
// tests check the real PDF and the files store.
type fakeReports struct {
	mu    sync.Mutex
	files map[domain.ID][]byte
	docs  []ReportDoc
}

func (f *fakeReports) SaveReport(_ context.Context, _ domain.ID, _ string, pdf []byte) (domain.ID, domain.ID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	file, err := domain.NewID()
	if err != nil {
		return "", "", err
	}
	version, err := domain.NewID()
	if err != nil {
		return "", "", err
	}
	f.files[version] = append([]byte(nil), pdf...)
	return file, version, nil
}

func (f *fakeReports) ReadReport(_ context.Context, _, version domain.ID) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.files[version]
	if !ok {
		return nil, errors.New("no such report")
	}
	return b, nil
}

func (f *fakeReports) render(_ context.Context, d ReportDoc) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.docs = append(f.docs, d)
	return []byte("%PDF-synthetic\n" + docText(d)), nil
}

func (f *fakeReports) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.files)
}

// docText is the report's words in order.
func docText(d ReportDoc) string {
	var b strings.Builder
	b.WriteString(d.Title + "\n")
	for _, f := range d.Facts {
		b.WriteString(f.Label + ": " + f.Value + "\n")
	}
	for _, s := range d.Sections {
		b.WriteString(s.Heading + "\n")
		for _, t := range s.Text {
			b.WriteString(t + "\n")
		}
		for _, r := range s.Rows {
			b.WriteString(strings.Join(r, " | ") + "\n")
		}
		if len(s.Rows) == 0 {
			b.WriteString(s.Empty + "\n")
		}
		if len(s.Total) > 0 {
			b.WriteString(strings.Join(s.Total, " | ") + "\n")
		}
	}
	b.WriteString(d.Footer + "\n")
	return b.String()
}

func (e *env) withReports() *fakeReports {
	f := &fakeReports{files: map[domain.ID][]byte{}}
	e.svc.Reports, e.svc.RenderPDF = f, f.render
	return f
}

func (e *env) reconcile(who domain.Principal, on string, cents int64) Reconciliation {
	e.t.Helper()
	r, err := e.svc.Reconcile(e.ctx, who, ReconcileInput{TrustAccountID: e.account, StatementOn: on, StatementBalanceCents: &cents}, "")
	if err != nil {
		e.t.Fatalf("reconcile %s: %v", on, err)
	}
	return r
}

func (e *env) sign(who domain.Principal, id domain.ID, explanation string) (Signoff, error) {
	return e.svc.SignReconciliation(e.ctx, who, id, SignoffInput{Explanation: explanation}, "")
}

func apiField(err error) string {
	var api *domain.APIError
	if errors.As(err, &api) {
		return api.Field
	}
	return ""
}

// TRC-07: a reconciliation that doesn't balance signs only with a written explanation,
// which prints on the report; with trust.recon_allow_unbalanced_signoff off it is
// refused and nothing is stored. Who can sign follows trust.recon_signoff_roles.
func TestPGTRC07UnbalancedSignoff(t *testing.T) {
	e, _ := worksheetFixture(t, "")
	f := e.withReports()
	rec := e.reconcile(e.attorney, "2026-11-30", 91000)
	if _, err := e.sign(e.attorney, rec.ID, "  "); apiCode(err) != "validation" || apiField(err) != "explanation" {
		t.Fatalf("unbalanced without explanation: %v", err)
	}
	if e.count("trust_reconciliation_signoffs") != 0 || f.count() != 0 {
		t.Fatal("a refused sign-off stored something")
	}
	const why = "The bank shows 10.00 more. Synthetic deposit correction posts in December."
	so, err := e.sign(e.attorney, rec.ID, why)
	if err != nil {
		t.Fatal(err)
	}
	if so.Balanced || so.Explanation != why || so.Version != 1 || so.SignerName != "Avery Attorney" || len(so.Worksheet.Differences) == 0 || so.ReportVersionID.IsZero() {
		t.Fatalf("signed %+v", so)
	}
	text := docText(f.docs[len(f.docs)-1])
	if !strings.Contains(text, "Why it doesn't balance") || !strings.Contains(text, why) || !strings.Contains(text, "Result: Doesn't balance") || !strings.Contains(text, "Signed by: Avery Attorney") {
		t.Fatalf("report text:\n%s", text)
	}
	csv, _, err := e.svc.ReportCSV(e.ctx, e.accountant, rec.ID, SectionSummary)
	if err != nil || !strings.Contains(string(csv), "Explanation,") || !strings.Contains(string(csv), "Statement balance,910.00") {
		t.Fatalf("summary CSV %v\n%s", err, csv)
	}
	if !strings.Contains(strings.Join(e.events.names(), ","), "trust.reconciliation_signed") {
		t.Fatalf("events %v", e.events.names())
	}

	// Roles: by default staff sign like attorneys; the accountant can't sign until the
	// firm adds the role, and a role the firm takes out of the list can't sign.
	byStaff := e.reconcile(e.attorney, "2026-09-30", 0)
	if so, err := e.sign(e.staff, byStaff.ID, ""); err != nil || so.SignerName != "Sam Staff" {
		t.Fatalf("staff signs by default: %+v %v", so, err)
	}
	earlier := e.reconcile(e.attorney, "2026-10-31", 0)
	if _, err := e.sign(e.accountant, earlier.ID, ""); apiCode(err) != "forbidden" {
		t.Fatalf("accountant signs: %v", err)
	}
	if _, err := e.sign(e.client, earlier.ID, ""); apiCode(err) != "forbidden" {
		t.Fatalf("client signs: %v", err)
	}
	if _, err := e.reg.Set(e.ctx, "trust.recon_signoff_roles", "attorney,boss", e.admin); err == nil {
		t.Fatal("an unknown role was accepted")
	}
	if _, err := e.reg.Set(e.ctx, "trust.recon_signoff_roles", "attorney,admin,accountant", e.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := e.sign(e.staff, earlier.ID, ""); apiCode(err) != "forbidden" {
		t.Fatalf("staff signs once taken out of the list: %v", err)
	}
	if so, err := e.sign(e.accountant, earlier.ID, ""); err != nil || !so.Balanced || so.SignerName != "Cal Accountant" {
		t.Fatalf("accountant signs once added: %+v %v", so, err)
	}

	t.Run("setting off", unbalancedRefused)
}

func unbalancedRefused(t *testing.T) {
	e, _ := worksheetFixture(t, "")
	f := e.withReports()
	if _, err := e.reg.Set(e.ctx, "trust.recon_allow_unbalanced_signoff", "false", e.admin); err != nil {
		t.Fatal(err)
	}
	rec := e.reconcile(e.attorney, "2026-11-30", 91000)
	if _, err := e.sign(e.attorney, rec.ID, "A reason that doesn't help here."); apiCode(err) != "conflict" || !strings.Contains(err.Error(), "settings don't allow") {
		t.Fatalf("unbalanced with the setting off: %v", err)
	}
	if e.count("trust_reconciliation_signoffs") != 0 || f.count() != 0 {
		t.Fatal("a refused sign-off stored something")
	}
	// A balanced reconciliation still signs.
	ok := e.reconcile(e.attorney, "2026-11-30", 90000)
	if so, err := e.sign(e.admin, ok.ID, ""); err != nil || !so.Balanced {
		t.Fatalf("balanced with the setting off: %+v %v", so, err)
	}
}

// TRC-08: after sign-off the period's matches can't be undone; an admin reopen with a
// reason writes a new version and the first report still opens.
func TestPGTRC08SignoffLocksAndReopen(t *testing.T) {
	e, _ := worksheetFixture(t, "")
	f := e.withReports()
	rec := e.reconcile(e.attorney, "2026-11-30", 90000)
	so, err := e.sign(e.attorney, rec.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if !so.Balanced || so.Version != 1 || len(so.MatchGroups) != 2 || so.Worksheet.DepositsInTransitCents != 50000 || so.Worksheet.OutstandingOutCents != 20000 {
		t.Fatalf("signed %+v", so)
	}
	for _, m := range so.MatchGroups {
		if len(m.BankLines) != 1 || len(m.LedgerEntries) != 1 || !strings.Contains(m.LedgerEntries[0], "Casey Client") {
			t.Fatalf("frozen group %+v", m)
		}
	}
	first, err := f.ReadReport(e.ctx, so.ReportFileID, so.ReportVersionID)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := e.svc.matchGroups(e.ctx, e.account, "")
	if err != nil || len(groups) != 2 {
		t.Fatalf("groups %v %v", groups, err)
	}
	matchRows := e.count("trust_matches")
	srv := e.server(t)
	accountant := e.as(t, srv, "accountant")
	code, body, _ := accountant.do("POST", "/api/v1/trust/matches/"+string(groups[0].ID)+"/unmatch", nil, "Idempotency-Key", "locked-1")
	if code != http.StatusConflict || !strings.Contains(string(body), "signed for 2026-11-30") {
		t.Fatalf("unmatch in a signed period %d %s", code, body)
	}
	if e.count("trust_matches") != matchRows {
		t.Fatal("a refused unmatch stored a row")
	}
	// The bank lines screen shows the groups as signed, with no Unmatch form.
	code, page, _ := accountant.do("GET", "/trust/bank/"+string(e.account), nil)
	if code != http.StatusOK || !strings.Contains(string(page), "The reconciliation for 2026-11-30 is signed") {
		t.Fatalf("bank lines %d %s", code, page)
	}
	for action := range pageForms(t, page) {
		if strings.HasSuffix(action, "/unmatch") {
			t.Fatalf("locked group has an Unmatch form: %s", action)
		}
	}
	// A second sign-off of the same row, or another row for the same date, is refused.
	if _, err := e.sign(e.attorney, rec.ID, ""); apiCode(err) != "conflict" {
		t.Fatalf("signed twice: %v", err)
	}
	again := e.reconcile(e.attorney, "2026-11-30", 90000)
	if _, err := e.sign(e.attorney, again.ID, ""); apiCode(err) != "conflict" {
		t.Fatalf("second row for a signed date: %v", err)
	}

	// Reopen: admins only, with a reason.
	if _, err := e.svc.ReopenReconciliation(e.ctx, e.attorney, rec.ID, ReopenInput{Reason: "Synthetic correction"}, ""); apiCode(err) != "forbidden" {
		t.Fatalf("attorney reopens: %v", err)
	}
	if _, err := e.svc.ReopenReconciliation(e.ctx, e.admin, rec.ID, ReopenInput{Reason: " "}, ""); apiCode(err) != "validation" || apiField(err) != "reason" {
		t.Fatalf("reopen without a reason: %v", err)
	}
	if _, err := e.svc.ReopenReconciliation(e.ctx, e.admin, again.ID, ReopenInput{Reason: "Synthetic"}, ""); apiCode(err) != "conflict" {
		t.Fatalf("reopen an unsigned row: %v", err)
	}
	recons := e.count("trust_reconciliations")
	res, err := e.svc.ReopenReconciliation(e.ctx, e.admin, rec.ID, ReopenInput{Reason: "Synthetic check 1002 was voided"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Reopened.Reopened || res.Reopened.ReopenReason != "Synthetic check 1002 was voided" || res.Reopened.ReopenedByName != "Ada Admin" ||
		res.Reconciliation.ID == rec.ID || res.Reconciliation.StatementOn != "2026-11-30" || res.Reconciliation.StatementBalanceCents != 90000 {
		t.Fatalf("reopen %+v", res)
	}
	if e.count("trust_reconciliations") != recons+1 || e.count("trust_reconciliation_signoffs") != 2 {
		t.Fatalf("rows after reopen: %d %d", e.count("trust_reconciliations"), e.count("trust_reconciliation_signoffs"))
	}
	// The first version and its report stay.
	pdf, kept, err := e.svc.SignoffReport(e.ctx, e.accountant, rec.ID)
	if err != nil || !bytes.Equal(pdf, first) || !kept.Reopened || kept.Version != 1 || kept.NextReconciliationID == nil || *kept.NextReconciliationID != res.Reconciliation.ID {
		t.Fatalf("first report after reopen %+v %v", kept, err)
	}
	if _, err := e.svc.ReopenReconciliation(e.ctx, e.admin, rec.ID, ReopenInput{Reason: "Again"}, ""); apiCode(err) != "conflict" {
		t.Fatalf("reopen twice: %v", err)
	}
	// Matches in the period can change again.
	if _, err := e.svc.Unmatch(e.ctx, e.accountant, groups[0].ID, ""); err != nil {
		t.Fatalf("unmatch after reopen: %v", err)
	}
	if _, err := e.svc.Match(e.ctx, e.accountant, MatchInput{TrustAccountID: e.account, BankLineIDs: groups[0].BankLineIDs, LedgerIDs: groups[0].LedgerIDs}, ""); err != nil {
		t.Fatal(err)
	}
	v2, err := e.sign(e.admin, res.Reconciliation.ID, "")
	if err != nil || v2.Version != 2 || !v2.Balanced {
		t.Fatalf("second version %+v %v", v2, err)
	}
	list, err := e.svc.AccountSignoffs(e.ctx, e.accountant, e.account)
	if err != nil || len(list) != 2 || list[0].Version != 2 || !list[1].Reopened {
		t.Fatalf("history %+v %v", list, err)
	}
	if names := strings.Join(e.events.names(), ","); !strings.Contains(names, "trust.reconciliation_reopened") {
		t.Fatalf("events %s", names)
	}
	// The sign-off rows are append-only for the application role.
	if _, err := e.db.ExecContext(e.ctx, `UPDATE trust_reconciliation_signoffs SET explanation = 'changed'`); err == nil {
		t.Fatal("trust_reconciliation_signoffs allowed an update")
	}
	if _, err := e.db.ExecContext(e.ctx, `DELETE FROM trust_reconciliation_signoffs`); err == nil {
		t.Fatal("trust_reconciliation_signoffs allowed a delete")
	}
}

// TRC-11: the monthly reminder keeps going for a month that is only saved, and stops
// once last month's reconciliation is signed. A reopen counts as not signed.
func TestPGTRC11ReminderStopsWhenSigned(t *testing.T) {
	e := newEnv(t)
	e.withReports()
	e.reconcile(e.attorney, "2026-11-30", 0)
	if n, err := e.svc.RemindReconciliations(e.ctx, time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)); err != nil || n != 1 {
		t.Fatalf("saved but not signed: %d %v", n, err)
	}
	dec := e.reconcile(e.attorney, "2026-12-31", 0)
	if _, err := e.sign(e.attorney, dec.ID, ""); err != nil {
		t.Fatal(err)
	}
	jan := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	if n, err := e.svc.RemindReconciliations(e.ctx, jan); err != nil || n != 0 {
		t.Fatalf("signed month reminded: %d %v", n, err)
	}
	if _, err := e.svc.ReopenReconciliation(e.ctx, e.admin, dec.ID, ReopenInput{Reason: "Synthetic recount"}, ""); err != nil {
		t.Fatal(err)
	}
	if n, err := e.svc.RemindReconciliations(e.ctx, jan); err != nil || n != 1 {
		t.Fatalf("reopened month: %d %v", n, err)
	}
}

// TRC-10 (sign-off and the report): for an account holding a walled matter's money,
// someone outside the wall gets not_found on sign-off, reopen, the sign-off and the
// report, whatever their role, and nothing is stored. Someone on every wall reads it.
func TestPGTRC10SignoffWalls(t *testing.T) {
	e := newEnv(t)
	f := e.withReports()
	walledClient := e.contact("Avery Sample")
	m2 := e.newMatter("2026-0002", "Sample v. Placeholder", "hourly", 0, walledClient)
	e.wall(m2.ID, e.attorney.UserID, e.admin.UserID)
	walled := e.in(TypeDeposit, 731300)
	walled.MatterID, walled.ClientID, walled.EffectiveOn = m2.ID, walledClient, "2026-11-03"
	e.post(e.attorney, walled)
	signed := e.reconcile(e.attorney, "2026-11-30", 731300)
	if _, err := e.sign(e.attorney, signed.ID, "Synthetic: the statement isn't imported."); err != nil {
		t.Fatal(err)
	}
	open := e.reconcile(e.attorney, "2026-10-31", 0)
	srv := e.server(t)
	other, staff := e.as(t, srv, "other"), e.as(t, srv, "staff")
	counts := func() string {
		return fmt.Sprint(e.count("trust_reconciliation_signoffs"), e.count("trust_reconciliations"), e.count("trust_idempotency"), f.count())
	}
	before := counts()
	base := "/api/v1/trust/reconciliations/"
	hidden := []string{"731300", "7313.00", "Avery Sample", "Sample v. Placeholder"}
	for _, c := range []caller{other, staff} {
		for _, call := range []struct {
			method, path string
			body         any
		}{
			{"POST", base + string(open.ID) + "/signoff", SignoffInput{Explanation: "x"}},
			{"GET", base + string(signed.ID) + "/signoff", nil},
			{"POST", base + string(signed.ID) + "/reopen", ReopenInput{Reason: "x"}},
			{"GET", base + string(signed.ID) + "/report", nil},
			{"GET", base + string(signed.ID) + "/report?format=csv&section=client_balances", nil},
			{"GET", "/trust/reconciliations/" + string(signed.ID), nil},
			{"GET", "/trust/reconciliations/" + string(signed.ID) + "/report", nil},
		} {
			code, body, _ := c.do(call.method, call.path, call.body, "Idempotency-Key", "walled-"+c.as)
			if code != http.StatusNotFound {
				t.Fatalf("%s %s %s: %d %s", c.as, call.method, call.path, code, body)
			}
			for _, h := range hidden {
				if strings.Contains(string(body), h) {
					t.Fatalf("%s %s leaks %q", c.as, call.path, h)
				}
			}
		}
		code, _, h := c.do("POST", "/trust/bank/"+string(e.account)+"/signoff", url.Values{"end": {"2026-11-30"}, "statement_balance": {"7313.00"}, "explanation": {"x"}})
		if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "error=") {
			t.Fatalf("%s worksheet sign-off %d %v", c.as, code, h)
		}
	}
	if after := counts(); after != before {
		t.Fatalf("a refused call stored something: %s then %s", before, after)
	}
	// On every wall: the whole report.
	csv, _, err := e.svc.ReportCSV(e.ctx, e.admin, signed.ID, SectionClients)
	if err != nil || !strings.Contains(string(csv), "Avery Sample") || !strings.Contains(string(csv), "7313.00") {
		t.Fatalf("admin report %v %s", err, csv)
	}
	if _, _, err := e.svc.SignoffReport(e.ctx, e.admin, signed.ID); err != nil {
		t.Fatal(err)
	}
}

// The sign-off screens work in a browser: the worksheet's Sign off form, the
// reconciliation page with its report links, the admin's Reopen form and an unbalanced
// sign-off's explanation, each submitted with exactly the form's fields.
func TestPGTRCSignoffPages(t *testing.T) {
	e, _ := worksheetFixture(t, "")
	e.withReports()
	srv := e.server(t)
	attorney, admin, staff, accountant := e.as(t, srv, "attorney"), e.as(t, srv, "admin"), e.as(t, srv, "staff"), e.as(t, srv, "accountant")
	ws := "/trust/bank/" + string(e.account) + "/worksheet?end=2026-11-30"
	action := "/trust/bank/" + string(e.account) + "/signoff"
	// The accountant sees the worksheet but no Sign off form; staff get the form by default.
	if _, page, _ := accountant.do("GET", ws, nil); len(pageForms(t, page)[action]) != 0 || !strings.Contains(string(page), "Your role can't sign") {
		t.Fatalf("accountant worksheet %s", page)
	}
	if _, page, _ := staff.do("GET", ws, nil); len(pageForms(t, page)[action]) != 1 {
		t.Fatalf("staff worksheet %s", page)
	}
	code, page, _ := attorney.do("GET", ws, nil)
	forms := pageForms(t, page)[action]
	if code != http.StatusOK || len(forms) != 1 {
		t.Fatalf("worksheet sign form %d %s", code, page)
	}
	vals := formValues(forms[0])
	if !hasField(forms[0], "csrf") || vals.Get("idempotency_key") == "" || vals.Get("end") != "2026-11-30" || hasField(forms[0], "explanation") {
		t.Fatalf("sign form %v", forms[0])
	}
	code, _, h := attorney.do("POST", action, vals)
	loc := h.Get("Location")
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/trust/reconciliations/") || !strings.Contains(loc, "notice=Signed+version+1") {
		t.Fatalf("sign %d %v", code, h)
	}
	recPath := loc[:strings.Index(loc, "?")]
	code, page, _ = attorney.do("GET", loc, nil)
	text := string(page)
	if code != http.StatusOK || !strings.Contains(text, "Signed, version 1") || !strings.Contains(text, "Avery Attorney") || strings.HasPrefix(strings.TrimSpace(text), "{") ||
		!strings.Contains(text, `href="`+recPath+`/report"`) || !strings.Contains(text, "section=client_balances") {
		t.Fatalf("reconciliation page %d %s", code, page)
	}
	if len(pageForms(t, page)[recPath+"/reopen"]) != 0 {
		t.Fatal("an attorney sees the Reopen form")
	}
	code, pdf, ph := attorney.do("GET", recPath+"/report", nil)
	if code != http.StatusOK || ph.Get("Content-Type") != "application/pdf" || !bytes.HasPrefix(pdf, []byte("%PDF")) {
		t.Fatalf("report %d %v", code, ph)
	}
	code, csv, ch := attorney.do("GET", recPath+"/report?format=csv&section=client_balances", nil)
	if code != http.StatusOK || !strings.HasPrefix(ch.Get("Content-Type"), "text/csv") || !strings.Contains(string(csv), "Casey Client") {
		t.Fatalf("client CSV %d %s", code, csv)
	}
	// The history lists the sign-off with a link.
	if _, page, _ = attorney.do("GET", "/trust/reconciliation", nil); !strings.Contains(string(page), `href="`+recPath+`">Signed, version 1</a>`) {
		t.Fatalf("history %s", page)
	}
	// The admin reopens from the page.
	code, page, _ = admin.do("GET", recPath, nil)
	reopen := pageForms(t, page)[recPath+"/reopen"]
	if code != http.StatusOK || len(reopen) != 1 || !hasField(reopen[0], "reason") || !hasField(reopen[0], "csrf") {
		t.Fatalf("reopen form %d %s", code, page)
	}
	code, _, h = admin.do("POST", recPath+"/reopen", fill(t, reopen[0], map[string]string{"reason": ""}))
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "error=") {
		t.Fatalf("reopen without reason %d %v", code, h)
	}
	code, _, h = admin.do("POST", recPath+"/reopen", fill(t, reopen[0], map[string]string{"reason": "Synthetic statement was replaced"}))
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "notice=Reopened+version+1") || strings.HasPrefix(h.Get("Location"), recPath) {
		t.Fatalf("reopen %d %v", code, h)
	}
	code, page, _ = admin.do("GET", recPath, nil)
	if code != http.StatusOK || !strings.Contains(string(page), "Reopened") || !strings.Contains(string(page), "Synthetic statement was replaced") {
		t.Fatalf("reopened page %s", page)
	}
	// A typed balance that doesn't agree needs the explanation.
	code, page, _ = attorney.do("GET", ws+"&statement_balance=910.00", nil)
	forms = pageForms(t, page)[action]
	if code != http.StatusOK || len(forms) != 1 || !hasField(forms[0], "explanation") {
		t.Fatalf("unbalanced sign form %d %s", code, page)
	}
	code, _, h = attorney.do("POST", action, formValues(forms[0]))
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "error=") || !strings.Contains(h.Get("Location"), "statement_balance=910.00") {
		t.Fatalf("unbalanced without explanation %d %v", code, h)
	}
	code, _, h = attorney.do("POST", action, fill(t, forms[0], map[string]string{"explanation": "Synthetic bank error of 10.00"}))
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "notice=Signed+version+2") {
		t.Fatalf("unbalanced with explanation %d %v", code, h)
	}
	code, page, _ = attorney.do("GET", h.Get("Location"), nil)
	if code != http.StatusOK || !strings.Contains(string(page), "Synthetic bank error of 10.00") || !strings.Contains(string(page), "Version 1") {
		t.Fatalf("version 2 page %s", page)
	}
}

// TRC-08 for lines no one matched before sign-off: a bank line in the signed period
// shows as signed on the bank lines screen, with no Match form, no box in Match by
// hand and no Create ledger entry link; matching it is refused, and a later statement
// file's line in the period isn't matched automatically. B3-ALL-04: the bank account
// and routing numbers, and a long number in a line's text, appear in no sign-off row,
// response, saved report, CSV or screen, as text, hex or base64.
func TestPGTRC08SignedLinesStayLocked(t *testing.T) {
	e := newEnv(t)
	f := e.withReports()
	dep := e.in(TypeDeposit, 50000)
	dep.Description, dep.EffectiveOn = "Retainer Avery Sample", "2026-11-05"
	e.post(e.staff, dep)
	const wire = "4400123456789"
	file := ofxFile("2026-11-30", "1700.00",
		ofxLine{"L1", "2026-11-05", "500.00", "Deposit", ""},
		ofxLine{"L2", "2026-11-20", "1200.00", "Wire from " + wire, ""},
	)
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "nov-" + fullAccountNumber + ".ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}
	lines, err := e.svc.BankLines(e.ctx, e.staff, e.account, BankLineFilter{Status: MatchStateUnmatched})
	if err != nil || len(lines.Items) != 1 || lines.Items[0].AmountCents != 120000 {
		t.Fatalf("unmatched lines %+v %v", lines, err)
	}
	open := lines.Items[0]
	rec := e.reconcile(e.attorney, "2026-11-30", 170000)
	srv := e.server(t)
	attorney, staff := e.as(t, srv, "attorney"), e.as(t, srv, "staff")
	code, body, _ := attorney.do("POST", "/api/v1/trust/reconciliations/"+string(rec.ID)+"/signoff", SignoffInput{Explanation: "Synthetic wire not yet booked."}, "Idempotency-Key", "lines-sign")
	if code != http.StatusCreated {
		t.Fatalf("sign %d %s", code, body)
	}
	numbers := []string{fullAccountNumber, "111000025", wire}
	seen := map[string][]byte{"sign response": body}
	_, seen["sign-off"], _ = attorney.do("GET", "/api/v1/trust/reconciliations/"+string(rec.ID)+"/signoff", nil)
	_, seen["report"], _ = attorney.do("GET", "/api/v1/trust/reconciliations/"+string(rec.ID)+"/report", nil)
	for _, sec := range ReportSections {
		_, seen["CSV "+sec], _ = attorney.do("GET", "/api/v1/trust/reconciliations/"+string(rec.ID)+"/report?format=csv&section="+sec, nil)
	}
	_, seen["reconciliation page"], _ = attorney.do("GET", "/trust/reconciliations/"+string(rec.ID), nil)
	_, seen["history"], _ = attorney.do("GET", "/trust/reconciliation", nil)
	code, page, _ := staff.do("GET", "/trust/bank/"+string(e.account), nil)
	seen["bank lines"] = page
	var row []byte
	if err := e.db.QueryRowContext(e.ctx, `SELECT row_to_json(s)::text FROM trust_reconciliation_signoffs s`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	seen["sign-off row"] = row
	for name, b := range seen {
		if n := holdsNumber(b, numbers...); n != "" {
			t.Fatalf("%s shows %s", name, n)
		}
	}
	if !strings.Contains(string(seen["sign-off"]), "Wire from ****6789") {
		t.Fatalf("the frozen worksheet lacks the masked wire line: %s", seen["sign-off"])
	}

	// The screen: the line shows as signed and offers nothing that would fail.
	if code != http.StatusOK || !strings.Contains(string(page), `<tr id="line-`+string(open.ID)+`">`) {
		t.Fatalf("bank lines %d %s", code, page)
	}
	rowHTML := string(page)[strings.Index(string(page), `<tr id="line-`+string(open.ID)+`">`):]
	rowHTML = rowHTML[:strings.Index(rowHTML, "</tr>")]
	if !strings.Contains(rowHTML, "Signed") || strings.Contains(rowHTML, "Create ledger entry") || strings.Contains(rowHTML, "<form") {
		t.Fatalf("signed line row %s", rowHTML)
	}
	for _, forms := range pageForms(t, page) {
		for _, form := range forms {
			for _, id := range formValues(form)["bank_line_id"] {
				if id == string(open.ID) {
					t.Fatalf("a form offers the signed line: %v", form)
				}
			}
		}
	}
	if strings.Contains(string(page), `value="`+string(open.ID)+`"`) {
		t.Fatal("Match by hand offers the signed line")
	}

	// The service refuses, and a later file's line in the period isn't matched.
	wired := e.in(TypeDeposit, 120000)
	wired.Description, wired.EffectiveOn = "Wire Avery Sample", "2026-11-20"
	entry := e.post(e.staff, wired)
	matches := e.count("trust_matches")
	if _, err := e.svc.Match(e.ctx, e.staff, MatchInput{TrustAccountID: e.account, BankLineIDs: []domain.ID{open.ID}, LedgerIDs: []domain.ID{entry.Entry.ID}}, ""); apiCode(err) != "conflict" {
		t.Fatalf("match in a signed period: %v", err)
	}
	late := e.in(TypeDeposit, 7500)
	late.Description, late.EffectiveOn = "Late deposit", "2026-11-25"
	e.post(e.staff, late)
	more := ofxFile("2026-11-30", "1775.00", ofxLine{"L3", "2026-11-25", "75.00", "Late deposit", ""})
	res, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "late.ofx", ContentBase64: base64.StdEncoding.EncodeToString(more)}, "")
	if err != nil || res.AutoMatched != 0 || e.count("trust_matches") != matches {
		t.Fatalf("a line in the signed period was matched: %+v %v", res, err)
	}
	if f.count() != 1 {
		t.Fatalf("reports %d", f.count())
	}
}
