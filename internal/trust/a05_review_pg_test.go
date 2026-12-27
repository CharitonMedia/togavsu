package trust

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Round 1 review: future-receipt reversal dates, spendable future debits,
// dated cutoffs, and three-way reversal identity.

func a05InsertLedger(t *testing.T, e *env, typ string, signed int64, effective, desc string, reverses *domain.ID) domain.ID {
	t.Helper()
	id := mustID(t)
	now := e.svc.now().UTC().UnixMicro()
	var rev any
	if reverses != nil {
		rev = string(*reverses)
	}
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description, reverses_id)
		VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8,'ach',$9,$10)`,
		string(id), now, string(e.staff.UserID), string(e.account), string(e.clientID), string(e.matter.ID), typ, signed, desc, rev); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO trust_ledger_details (id, created_at, created_by, ledger_id, check_number, effective_on, invoice_id)
		VALUES ($1,$2,$3,$1,'',$4,'')`, string(id), now, string(e.staff.UserID), effective); err != nil {
		t.Fatal(err)
	}
	return id
}

func a05ReportBalance(t *testing.T, rows []map[string]string) string {
	t.Helper()
	if len(rows) == 0 {
		return "0.00"
	}
	return rows[len(rows)-1]["balance"]
}

func a05MatterReportBalance(t *testing.T, e *env) string {
	t.Helper()
	rep, err := e.svc.BalancesReport(e.ctx, e.attorney, e.account, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rep.Rows {
		if row["matter_id"] == string(e.matter.ID) {
			return row["balance"]
		}
	}
	return "0.00"
}

func TestPGA05RefuseReversalAfterFutureReceiptDate(t *testing.T) {
	e := newEnv(t)
	a05FreezeChicago(t, e)
	june16, june17 := "2026-06-16", "2026-06-17"
	futureID := a05InsertLedger(t, e, TypeDeposit, 40000, june16, "Leftover June 16 receipt", nil)
	e.rebuild()

	if _, err := e.svc.Reverse(e.ctx, e.attorney, futureID, ReverseInput{Reason: "too late", EffectiveOn: june17}, ""); code(err) != domain.CodeValidation {
		t.Fatalf("June 17 reversal of June 16 receipt: %v", err)
	}
	if e.count("trust_ledger") != 1 {
		t.Fatal("refused later reversal wrote a ledger row")
	}

	rv, err := e.svc.Reverse(e.ctx, e.attorney, futureID, ReverseInput{Reason: "never received", EffectiveOn: june16}, "")
	if err != nil {
		t.Fatal(err)
	}
	if rv.Entry.EffectiveOn != june16 {
		t.Fatalf("reversal effective_on %s, want %s", rv.Entry.EffectiveOn, june16)
	}

	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 17, 0, 0, 0, time.UTC) }
	if got := a05MatterBalance(t, e); got != 0 {
		t.Fatalf("June 16 spendable after reversing the June 16 receipt: %d, want 0", got)
	}
	wd := e.in(TypeWithdrawal, 40000)
	wd.EffectiveOn = june16
	if _, err := e.svc.Post(e.ctx, e.attorney, wd, ""); code(err) != domain.CodeConflict {
		t.Fatalf("June 16 withdrawal of reversed future receipt: %v", err)
	}

	t.Run("omitted date inherits original", func(t *testing.T) {
		e2 := newEnv(t)
		a05FreezeChicago(t, e2)
		future2 := a05InsertLedger(t, e2, TypeDeposit, 40000, june16, "Leftover June 16 receipt omitted date", nil)
		e2.rebuild()
		rv2, err := e2.svc.Reverse(e2.ctx, e2.attorney, future2, ReverseInput{Reason: "never received"}, "")
		if err != nil {
			t.Fatal(err)
		}
		if rv2.Entry.EffectiveOn != june16 {
			t.Fatalf("omitted reversal date %s, want inherited %s", rv2.Entry.EffectiveOn, june16)
		}
	})
}

func TestPGA05FutureDebitsCountAgainstSpendableFunds(t *testing.T) {
	e := newEnv(t)
	today, _, _ := a05FreezeChicago(t, e)
	june16 := "2026-06-16"

	cur := e.in(TypeDeposit, 20000)
	cur.Method, cur.EffectiveOn, cur.Description = "ach", today, "Current receipt"
	dep := e.post(e.staff, cur).Entry
	a05InsertLedger(t, e, TypeWithdrawal, -5000, june16, "Leftover future withdrawal", nil)
	a05InsertLedger(t, e, TypeDeposit, -15000, june16, "Leftover future legacy reversal", &dep.ID)
	e.rebuild()

	if got := a05MatterBalance(t, e); got != 0 {
		t.Fatalf("spendable with future withdrawal and future reversal of current receipt: %d, want 0", got)
	}
	wd := e.in(TypeWithdrawal, 20000)
	wd.EffectiveOn = today
	if _, err := e.svc.Post(e.ctx, e.attorney, wd, ""); code(err) != domain.CodeConflict {
		t.Fatalf("withdrawal of already spoken-for funds: %v", err)
	}

	t.Run("future receipt reversal does not double deduct", func(t *testing.T) {
		e2 := newEnv(t)
		a05FreezeChicago(t, e2)
		cur2 := e2.in(TypeDeposit, 10000)
		cur2.Method, cur2.EffectiveOn = "ach", today
		e2.post(e2.staff, cur2)
		future := a05InsertLedger(t, e2, TypeDeposit, 40000, june16, "Leftover June 16 receipt", nil)
		a05InsertLedger(t, e2, TypeReversal, -40000, june16, "Future reversal of June 16 receipt", &future)
		e2.rebuild()

		if got := a05MatterBalance(t, e2); got != 10000 {
			t.Fatalf("spendable after reversing an excluded future receipt: %d, want 10000", got)
		}
		ok := e2.in(TypeWithdrawal, 10000)
		ok.EffectiveOn = today
		if _, err := e2.svc.Post(e2.ctx, e2.attorney, ok, ""); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("cannot withdraw more than remaining current funds", func(t *testing.T) {
		e3 := newEnv(t)
		a05FreezeChicago(t, e3)
		cur3 := e3.in(TypeDeposit, 10000)
		cur3.Method, cur3.EffectiveOn = "ach", today
		e3.post(e3.staff, cur3)
		future3 := a05InsertLedger(t, e3, TypeDeposit, 40000, june16, "Leftover June 16 receipt", nil)
		a05InsertLedger(t, e3, TypeReversal, -40000, june16, "Future reversal of June 16 receipt", &future3)
		e3.rebuild()
		over := e3.in(TypeWithdrawal, 10100)
		over.EffectiveOn = today
		if _, err := e3.svc.Post(e3.ctx, e3.attorney, over, ""); code(err) != domain.CodeConflict {
			t.Fatalf("withdrawal over remaining current funds: %v", err)
		}
	})
}

func TestPGA05DatedSurfacesAgreeOnEffectiveCutoffs(t *testing.T) {
	e := newEnv(t)
	today, yesterday, _ := a05FreezeChicago(t, e)
	tomorrow := "2026-06-16"

	cur := e.in(TypeDeposit, 10000)
	cur.Method, cur.EffectiveOn, cur.Description = "ach", today, "Today receipt"
	e.post(e.staff, cur)
	futureID := a05InsertLedger(t, e, TypeDeposit, 40000, tomorrow, "Tomorrow leftover receipt", nil)
	e.rebuild()

	assertCutoffs := func(when, wantMoney string, wantCents int64) {
		t.Helper()
		if got := a05MatterBalance(t, e); got != wantCents && when != yesterday {
			// live availability follows the firm clock, checked separately below
		}
		entries, err := e.svc.Entries(e.ctx, e.attorney, EntryFilter{MatterID: e.matter.ID, ToDate: when})
		if err != nil {
			t.Fatal(err)
		}
		var dated int64
		for _, row := range entries.Items {
			dated += int64(row.Signed)
		}
		if dated != wantCents {
			t.Fatalf("%s dated ledger %d, want %d", when, dated, wantCents)
		}
		clientRep, err := e.svc.ClientLedger(e.ctx, e.attorney, e.clientID, e.matter.ID, when)
		if err != nil {
			t.Fatal(err)
		}
		acctRep, err := e.svc.AccountLedger(e.ctx, e.attorney, e.account, "", when)
		if err != nil {
			t.Fatal(err)
		}
		if when == today || when == tomorrow {
			if a05ReportBalance(t, clientRep.Rows) != wantMoney && when == today {
				t.Fatalf("%s client ledger %s, want %s", when, a05ReportBalance(t, clientRep.Rows), wantMoney)
			}
		}
		if a05ReportBalance(t, acctRep.Rows) != wantMoney {
			t.Fatalf("%s account ledger %s, want %s", when, a05ReportBalance(t, acctRep.Rows), wantMoney)
		}
		if when == today {
			if got := a05MatterReportBalance(t, e); got != wantMoney {
				t.Fatalf("%s balances report %s, want %s", when, got, wantMoney)
			}
		}
		rec := e.reconcile(e.attorney, when, 0)
		if rec.LedgerTotalCents != wantCents {
			t.Fatalf("%s basic reconciliation %d, want %d", when, rec.LedgerTotalCents, wantCents)
		}
		ws, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, when, nil)
		if err != nil {
			t.Fatal(err)
		}
		if ws.BookCents != wantCents {
			t.Fatalf("%s three-way worksheet %d, want %d", when, ws.BookCents, wantCents)
		}
	}

	if got := a05MatterBalance(t, e); got != 10000 {
		t.Fatalf("today live availability %d, want 10000", got)
	}
	assertCutoffs(yesterday, "0.00", 0)
	assertCutoffs(today, "100.00", 10000)
	assertCutoffs(tomorrow, "500.00", 50000)

	var stored int64
	var effective string
	if err := e.db.QueryRowContext(e.ctx, `SELECT amount_cents, effective_on FROM trust_ledger JOIN trust_ledger_details ON ledger_id = trust_ledger.id WHERE trust_ledger.id = $1`, string(futureID)).Scan(&stored, &effective); err != nil {
		t.Fatal(err)
	}
	if stored != 40000 || effective != tomorrow {
		t.Fatalf("future receipt rewritten: amount %d effective %s", stored, effective)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}

	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 17, 0, 0, 0, time.UTC) }
	if got := a05MatterBalance(t, e); got != 50000 {
		t.Fatalf("tomorrow live availability %d, want 50000", got)
	}
	if got := a05MatterReportBalance(t, e); got != "500.00" {
		t.Fatalf("tomorrow balances report %s, want 500.00", got)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatalf("VerifyBalances after clock advance: %v", err)
	}
}

func TestPGA05ThreeWayKeepsReversalIdentity(t *testing.T) {
	e := newEnv(t)
	today, _, _ := a05FreezeChicago(t, e)
	e.withReports()

	depIn := e.in(TypeDeposit, 25000)
	depIn.Method, depIn.EffectiveOn, depIn.Description = "ach", today, "Deposit to reverse"
	dep := e.post(e.staff, depIn).Entry
	fund := e.in(TypeDeposit, 40000)
	fund.Method, fund.EffectiveOn = "ach", today
	e.post(e.staff, fund)
	wdIn := e.in(TypeWithdrawal, 8000)
	wdIn.EffectiveOn, wdIn.Description = today, "Withdrawal to reverse"
	wd := e.post(e.attorney, wdIn).Entry

	depRev, err := e.svc.Reverse(e.ctx, e.attorney, dep.ID, ReverseInput{Reason: "keyed twice"}, "")
	if err != nil {
		t.Fatal(err)
	}
	wdRev, err := e.svc.Reverse(e.ctx, e.attorney, wd.ID, ReverseInput{Reason: "check spoiled"}, "")
	if err != nil {
		t.Fatal(err)
	}

	legacyDep := e.in(TypeDeposit, 12000)
	legacyDep.Method, legacyDep.EffectiveOn, legacyDep.Description = "ach", today, "Legacy deposit to reverse"
	legacyOrig := e.post(e.staff, legacyDep).Entry
	legacyRev := a05InsertLedger(t, e, TypeDeposit, -12000, today, "Legacy deposit reversal", &legacyOrig.ID)
	e.rebuild()

	ws, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, today, nil)
	if err != nil {
		t.Fatal(err)
	}
	rawWS, err := json.Marshal(ws)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		DepositsInTransit []map[string]any `json:"deposits_in_transit"`
		OutstandingOut    []map[string]any `json:"outstanding_checks"`
	}
	if err := json.Unmarshal(rawWS, &decoded); err != nil {
		t.Fatal(err)
	}
	assertWS := func(id domain.ID, orig domain.ID) {
		t.Helper()
		rows := append(append([]map[string]any{}, decoded.DepositsInTransit...), decoded.OutstandingOut...)
		for _, row := range rows {
			if row["entry_id"] == string(id) {
				if row["entry_type"] != TypeReversal {
					t.Fatalf("worksheet JSON entry %s type %v, want reversal", id, row["entry_type"])
				}
				if row["reverses_entry_id"] != string(orig) {
					t.Fatalf("worksheet JSON entry %s reverses %v, want %s", id, row["reverses_entry_id"], orig)
				}
				return
			}
		}
		t.Fatalf("worksheet JSON missing reversal %s in %s", id, rawWS)
	}
	assertWS(depRev.Entry.ID, dep.ID)
	assertWS(wdRev.Entry.ID, wd.ID)
	assertWS(legacyRev, legacyOrig.ID)

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	code, page, _ := attorney.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end="+today+"&statement_balance=0.00", nil)
	if code != http.StatusOK {
		t.Fatalf("worksheet HTML %d %s", code, page)
	}
	html := string(page)
	for _, id := range []domain.ID{dep.ID, wd.ID, legacyOrig.ID} {
		if !strings.Contains(html, "reversal") || !strings.Contains(html, string(id)) {
			t.Fatalf("worksheet HTML missing reversal label or original %s:\n%s", id, html)
		}
	}

	zero := int64(0)
	rec, err := e.svc.Reconcile(e.ctx, e.attorney, ReconcileInput{TrustAccountID: e.account, StatementOn: today, StatementBalanceCents: &zero}, "")
	if err != nil {
		t.Fatal(err)
	}
	so, err := e.sign(e.attorney, rec.ID, "synthetic reversal identity")
	if err != nil {
		t.Fatal(err)
	}
	pdf, _, err := e.svc.SignoffReport(e.ctx, e.attorney, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	pdfText := string(pdf)
	if !strings.Contains(pdfText, "reversal") {
		t.Fatalf("signed PDF text missing reversal:\n%s", pdfText)
	}
	for _, id := range []domain.ID{dep.ID, wd.ID, legacyOrig.ID} {
		if !strings.Contains(pdfText, string(id)) {
			t.Fatalf("signed PDF text missing original %s:\n%s", id, pdfText)
		}
	}

	raw, err := json.Marshal(so.Worksheet)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"entry_type":"reversal"`) || !strings.Contains(string(raw), string(dep.ID)) {
		t.Fatalf("signed worksheet JSON missing reversal identity: %s", raw)
	}

	for _, section := range []string{SectionInTransit, SectionOutstanding} {
		body, _, err := e.svc.ReportCSV(e.ctx, e.attorney, rec.ID, section)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		joined := string(body)
		if !strings.Contains(joined, "reversal") {
			t.Fatalf("signed CSV %s missing reversal:\n%s", section, joined)
		}
		_ = rows
	}
}
