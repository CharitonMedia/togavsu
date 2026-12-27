package trust

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A05: yesterday and today post in the firm time zone; a year-ahead receipt is
// refused; leftover future receipts stay out of spendable funds; a reversal is
// stored as its own type and reported that way in the UI and CSV.

func a05FreezeChicago(t *testing.T, e *env) (today, yesterday, yearAhead string) {
	t.Helper()
	at := time.Date(2026, 6, 15, 17, 0, 0, 0, time.UTC) // 12:00 America/Chicago
	e.svc.now = func() time.Time { return at }
	if _, err := e.reg.Set(e.ctx, "firm.time_zone", "America/Chicago", e.admin); err != nil {
		t.Fatal(err)
	}
	return "2026-06-15", "2026-06-14", "2027-06-15"
}

func a05MatterBalance(t *testing.T, e *env) int64 {
	t.Helper()
	bal, err := e.svc.balances(e.ctx, e.account, e.clientID, e.matter.ID)
	if err != nil {
		t.Fatal(err)
	}
	return bal.MatterCents
}

func TestPGA05YesterdayTodayAndYearAheadAgree(t *testing.T) {
	e := newEnv(t)
	today, yesterday, yearAhead := a05FreezeChicago(t, e)

	yday := e.in(TypeDeposit, 10000)
	yday.Method, yday.EffectiveOn, yday.Description = "ach", yesterday, "Synthetic yesterday receipt"
	e.post(e.staff, yday)

	tdy := e.in(TypeDeposit, 20000)
	tdy.Method, tdy.EffectiveOn, tdy.Description = "ach", today, "Synthetic today receipt"
	e.post(e.staff, tdy)

	if got := a05MatterBalance(t, e); got != 30000 {
		t.Fatalf("available after yesterday and today %d, want 30000", got)
	}

	future := e.in(TypeDeposit, 50000)
	future.Method, future.EffectiveOn, future.Description = "ach", yearAhead, "Synthetic year-ahead receipt"
	before := e.count("trust_ledger")
	_, err := e.svc.Post(e.ctx, e.staff, future, "")
	if code(err) != domain.CodeValidation || !strings.Contains(err.Error(), "does not schedule trust entries") {
		t.Fatalf("year-ahead deposit: %v", err)
	}
	if e.count("trust_ledger") != before {
		t.Fatal("year-ahead deposit wrote a ledger row")
	}
	if got := a05MatterBalance(t, e); got != 30000 {
		t.Fatalf("available after refused year-ahead %d, want 30000", got)
	}

	entries, err := e.svc.Entries(e.ctx, e.attorney, EntryFilter{MatterID: e.matter.ID, FromDate: today, ToDate: today})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries.Items) != 2 {
		t.Fatalf("dated ledger today has %d rows, want 2", len(entries.Items))
	}

	rep, err := e.svc.ClientLedger(e.ctx, e.attorney, e.clientID, e.matter.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 2 || rep.Rows[len(rep.Rows)-1]["balance"] != "300.00" {
		t.Fatalf("client ledger report %+v", rep.Rows)
	}
	brows, err := e.svc.BalancesReport(e.ctx, e.attorney, e.account, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range brows.Rows {
		if row["matter_id"] == string(e.matter.ID) {
			found = true
			if row["balance"] != "300.00" {
				t.Fatalf("balances report %s, want 300.00", row["balance"])
			}
		}
	}
	if !found {
		t.Fatal("balances report missing the matter")
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPGA05ReverseDepositOnceShowsReversalType(t *testing.T) {
	e := newEnv(t)
	today, _, _ := a05FreezeChicago(t, e)
	depIn := e.in(TypeDeposit, 25000)
	depIn.Method, depIn.EffectiveOn, depIn.Description = "ach", today, "Synthetic deposit to reverse"
	dep := e.post(e.staff, depIn).Entry

	rv, err := e.svc.Reverse(e.ctx, e.attorney, dep.ID, ReverseInput{Reason: "keyed twice"}, "a05-rev")
	if err != nil {
		t.Fatal(err)
	}
	if rv.Entry.EntryType != TypeReversal || rv.Entry.AmountCents != -25000 || rv.Entry.ReversesEntryID == nil || *rv.Entry.ReversesEntryID != dep.ID {
		t.Fatalf("reversal %+v", rv.Entry)
	}
	if a05MatterBalance(t, e) != 0 {
		t.Fatalf("balance after reversal %d", a05MatterBalance(t, e))
	}

	var storedType string
	var storedAmount int64
	var reverses string
	if err := e.db.QueryRowContext(e.ctx, `SELECT entry_type, amount_cents, reverses_id FROM trust_ledger WHERE id = $1`, string(rv.Entry.ID)).Scan(&storedType, &storedAmount, &reverses); err != nil {
		t.Fatal(err)
	}
	if storedType != TypeReversal || storedAmount != -25000 || reverses != string(dep.ID) {
		t.Fatalf("storage type %s amount %d reverses %s", storedType, storedAmount, reverses)
	}
	var origType string
	var origAmount int64
	if err := e.db.QueryRowContext(e.ctx, `SELECT entry_type, amount_cents FROM trust_ledger WHERE id = $1`, string(dep.ID)).Scan(&origType, &origAmount); err != nil {
		t.Fatal(err)
	}
	if origType != TypeDeposit || origAmount != 25000 {
		t.Fatalf("original rewritten: %s %d", origType, origAmount)
	}

	if _, err := e.svc.Reverse(e.ctx, e.attorney, dep.ID, ReverseInput{Reason: "again"}, ""); code(err) != domain.CodeConflict {
		t.Fatalf("second reversal: %v", err)
	}
	if e.count("trust_ledger") != 2 {
		t.Fatalf("duplicate reversal wrote extra rows: %d", e.count("trust_ledger"))
	}
	if a05MatterBalance(t, e) != 0 {
		t.Fatal("second reversal changed the balance")
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	code, page, _ := attorney.do("GET", "/trust/ledger", nil)
	if code != http.StatusOK {
		t.Fatalf("ledger page %d %s", code, page)
	}
	body := string(page)
	if !strings.Contains(body, "reversal") || !strings.Contains(body, string(dep.ID)) {
		t.Fatalf("ledger UI missing reversal type or link:\n%s", body)
	}
	if strings.Contains(body, ">deposit<") && strings.Contains(body, "-250.00") && !strings.Contains(body, "reversal") {
		t.Fatal("ledger UI classified the reversal as a negative deposit")
	}

	q := url.Values{"client_id": {string(e.clientID)}, "matter_id": {string(e.matter.ID)}, "format": {"csv"}}
	code, csvBody, _ := attorney.do("GET", "/api/v1/reports/trust-client-ledger?"+q.Encode(), nil)
	if code != http.StatusOK {
		t.Fatalf("CSV %d %s", code, csvBody)
	}
	rows, err := csv.NewReader(strings.NewReader(string(csvBody))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows[1:] {
		if len(row) > 5 && row[1] == string(rv.Entry.ID) {
			found = true
			if row[5] != TypeReversal {
				t.Fatalf("CSV entry_type %q, want reversal: %v", row[5], row)
			}
			if row[10] != string(dep.ID) {
				t.Fatalf("CSV reverses_entry_id %q, want %s", row[10], dep.ID)
			}
		}
	}
	if !found {
		t.Fatalf("CSV missing reversal row: %s", csvBody)
	}

	code, apiBody, _ := attorney.do("GET", "/api/v1/trust-ledger/"+string(rv.Entry.ID), nil)
	if code != http.StatusOK || !strings.Contains(string(apiBody), `"entry_type":"reversal"`) {
		t.Fatalf("API reversal %d %s", code, apiBody)
	}
}

func TestPGA05HistoricalReversalStorageIsPreserved(t *testing.T) {
	e := newEnv(t)
	today, _, _ := a05FreezeChicago(t, e)
	depIn := e.in(TypeDeposit, 18000)
	depIn.Method, depIn.EffectiveOn = "ach", today
	dep := e.post(e.staff, depIn).Entry

	revID := mustID(t)
	now := e.svc.now().UTC().UnixMicro()
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description, reverses_id)
		VALUES ($1,$2,$2,$3,$4,$5,$6,'deposit',-18000,'ach','Historical reversal',$7)`,
		string(revID), now, string(e.attorney.UserID), string(e.account), string(e.clientID), string(e.matter.ID), string(dep.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO trust_ledger_details (id, created_at, created_by, ledger_id, check_number, effective_on, invoice_id)
		VALUES ($1,$2,$3,$1,'',$4,'')`, string(revID), now, string(e.attorney.UserID), today); err != nil {
		t.Fatal(err)
	}
	e.rebuild()

	var stored string
	if err := e.db.QueryRowContext(e.ctx, `SELECT entry_type FROM trust_ledger WHERE id = $1`, string(revID)).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != TypeDeposit {
		t.Fatalf("historical storage rewritten to %s", stored)
	}
	got, err := e.svc.Entry(e.ctx, e.accountant, revID)
	if err != nil || got.EntryType != TypeReversal || got.ReversesEntryID == nil || *got.ReversesEntryID != dep.ID {
		t.Fatalf("historical read %+v %v", got, err)
	}
}

func TestPGA05LeftoverFutureReceiptStaysOutOfSpendableFunds(t *testing.T) {
	e := newEnv(t)
	today, _, yearAhead := a05FreezeChicago(t, e)
	funded := e.in(TypeDeposit, 10000)
	funded.Method, funded.EffectiveOn = "ach", today
	e.post(e.staff, funded)

	futureID := mustID(t)
	now := e.svc.now().UTC().UnixMicro()
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description)
		VALUES ($1,$2,$2,$3,$4,$5,$6,'deposit',40000,'ach','Leftover future receipt')`,
		string(futureID), now, string(e.staff.UserID), string(e.account), string(e.clientID), string(e.matter.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO trust_ledger_details (id, created_at, created_by, ledger_id, check_number, effective_on, invoice_id)
		VALUES ($1,$2,$3,$1,'',$4,'')`, string(futureID), now, string(e.staff.UserID), yearAhead); err != nil {
		t.Fatal(err)
	}
	e.rebuild()

	if got := a05MatterBalance(t, e); got != 10000 {
		t.Fatalf("spendable with leftover future receipt %d, want 10000", got)
	}
	wd := e.in(TypeWithdrawal, 10001)
	wd.EffectiveOn = today
	if _, err := e.svc.Post(e.ctx, e.attorney, wd, ""); code(err) != domain.CodeConflict {
		t.Fatalf("withdrawal against leftover future funds: %v", err)
	}
	ok := e.in(TypeWithdrawal, 10000)
	ok.EffectiveOn = today
	if _, err := e.svc.Post(e.ctx, e.attorney, ok, ""); err != nil {
		t.Fatal(err)
	}

	rep, err := e.svc.BalancesReport(e.ctx, e.attorney, e.account, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rep.Rows {
		if row["matter_id"] == string(e.matter.ID) && row["balance"] != "0.00" {
			t.Fatalf("balances report counted leftover future funds: %s", row["balance"])
		}
	}

	rv, err := e.svc.Reverse(e.ctx, e.attorney, futureID, ReverseInput{Reason: "never received"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if rv.Entry.EffectiveOn != yearAhead || rv.Entry.EntryType != TypeReversal {
		t.Fatalf("leftover future reversal %+v", rv.Entry)
	}
	if a05MatterBalance(t, e) != 0 {
		t.Fatalf("balance after leftover reversal %d", a05MatterBalance(t, e))
	}
}

func TestPGA05FutureDateRefusedOnUIAndAPI(t *testing.T) {
	e := newEnv(t)
	_, _, yearAhead := a05FreezeChicago(t, e)
	srv := e.server(t)
	staff := e.as(t, srv, "staff")

	code, page, _ := staff.do("GET", "/trust/ledger", nil)
	if code != http.StatusOK {
		t.Fatalf("ledger %d", code)
	}
	if !strings.Contains(string(page), `max="2026-06-15"`) {
		t.Fatalf("ledger form missing max=today:\n%s", page)
	}

	before := e.count("trust_ledger")
	form := url.Values{
		"trust_account_id": {string(e.account)},
		"matter_id":        {string(e.matter.ID)},
		"client_id":        {string(e.clientID)},
		"entry_type":       {"deposit"},
		"amount":           {"75.00"},
		"method":           {"ach"},
		"description":      {"Synthetic future UI deposit"},
		"effective_on":     {yearAhead},
		"idempotency_key":  {"a05-future-ui"},
	}
	code, body, h := staff.do("POST", "/trust/ledger", form)
	shown := string(body)
	if code == http.StatusSeeOther {
		_, followed, _ := staff.do("GET", h.Get("Location"), nil)
		shown = string(followed)
	}
	if !strings.Contains(shown, "does not schedule trust entries") {
		t.Fatalf("UI future date was not refused:\n%s", shown)
	}
	if e.count("trust_ledger") != before {
		t.Fatal("UI future date wrote a ledger row")
	}

	payload := map[string]any{
		"trust_account_id": e.account, "client_id": e.clientID, "matter_id": e.matter.ID,
		"entry_type": "deposit", "amount_cents": 7500, "method": "ach",
		"description": "Synthetic future API deposit", "effective_on": yearAhead,
	}
	code, apiBody, _ := staff.do("POST", "/api/v1/trust-ledger", payload)
	if code != http.StatusBadRequest || !strings.Contains(string(apiBody), "does not schedule trust entries") {
		t.Fatalf("API future date %d %s", code, apiBody)
	}
	if e.count("trust_ledger") != before {
		t.Fatal("API future date wrote a ledger row")
	}

	var listed struct{ Data []Entry }
	code, listBody, _ := staff.do("GET", "/api/v1/trust-ledger?matter_id="+string(e.matter.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("list %d", code)
	}
	if err := json.Unmarshal(listBody, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Data) != 0 {
		t.Fatalf("refused future posts appeared on the ledger: %+v", listed.Data)
	}
}
