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

func a05HTTPStatus(t *testing.T, c caller, path string) (int, []byte) {
	t.Helper()
	code, body, _ := c.do("GET", path, nil)
	return code, body
}

func a05CSVLastBalance(t *testing.T, body []byte) string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
	if err != nil || len(rows) < 2 {
		t.Fatalf("csv %s %v", body, err)
	}
	header := rows[0]
	last := rows[len(rows)-1]
	for i, col := range header {
		if col == "balance" {
			return last[i]
		}
	}
	t.Fatalf("csv missing balance column: %v", header)
	return ""
}

func a05AccountLedgerParts(t *testing.T, rep Report) (opening string, movements int, close string) {
	t.Helper()
	close = a05ReportBalance(t, rep.Rows)
	for _, row := range rep.Rows {
		if row["entry_type"] == "opening_balance" {
			opening = row["balance"]
			continue
		}
		movements++
	}
	return opening, movements, close
}

func TestPGA05BackdatedReversalCannotMakeHistoricalBalanceNegative(t *testing.T) {
	e := newEnv(t)
	today, yesterday, _ := a05FreezeChicago(t, e)
	june13 := "2026-06-13"

	first := e.in(TypeDeposit, 10000)
	first.Method, first.EffectiveOn, first.Description = "ach", june13, "June 13 receipt"
	dep := e.post(e.staff, first).Entry
	wd := e.in(TypeWithdrawal, 10000)
	wd.EffectiveOn, wd.Description = yesterday, "June 14 spend"
	e.post(e.attorney, wd)
	second := e.in(TypeDeposit, 10000)
	second.Method, second.EffectiveOn, second.Description = "ach", today, "June 15 receipt"
	e.post(e.staff, second)

	if _, err := e.svc.Reverse(e.ctx, e.attorney, dep.ID, ReverseInput{Reason: "backdated undo", EffectiveOn: yesterday}, ""); code(err) != domain.CodeValidation && code(err) != domain.CodeConflict {
		t.Fatalf("June 14 reversal of June 13 receipt: %v", err)
	}
	if e.count("trust_ledger") != 3 {
		t.Fatal("refused backdated reversal wrote a ledger row")
	}
	ws, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, yesterday, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ws.BookCents < 0 {
		t.Fatalf("June 14 worksheet %d, historical balance went negative", ws.BookCents)
	}
	if ws.BookCents != 0 {
		t.Fatalf("June 14 worksheet %d, want 0", ws.BookCents)
	}

	t.Run("legacy receipt without details", func(t *testing.T) {
		e2 := newEnv(t)
		a05FreezeChicago(t, e2)
		legacy := mustID(t)
		created := time.Date(2026, 6, 15, 17, 0, 0, 0, time.UTC).UnixMicro()
		if _, err := e2.db.ExecContext(e2.ctx, `INSERT INTO trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description)
			VALUES ($1,$2,$2,$3,$4,$5,$6,'deposit',10000,'ach','Legacy June 15 receipt')`,
			string(legacy), created, string(e2.staff.UserID), string(e2.account), string(e2.clientID), string(e2.matter.ID)); err != nil {
			t.Fatal(err)
		}
		e2.rebuild()
		if _, err := e2.svc.Reverse(e2.ctx, e2.attorney, legacy, ReverseInput{Reason: "before posting day", EffectiveOn: "2026-06-14"}, ""); code(err) != domain.CodeValidation {
			t.Fatalf("legacy reversal before fallback book date: %v", err)
		}
		if e2.count("trust_ledger") != 1 {
			t.Fatal("legacy reversal before posting day wrote a ledger row")
		}
	})
}

func TestPGA05AccountLedgerUsesBookDateForOpeningAndMovements(t *testing.T) {
	e := newEnv(t)
	today, yesterday, _ := a05FreezeChicago(t, e)

	dep := e.in(TypeDeposit, 10000)
	dep.Method, dep.EffectiveOn, dep.Description = "ach", yesterday, "June 14 receipt posted June 15"
	e.post(e.staff, dep)
	wd := e.in(TypeWithdrawal, 3000)
	wd.EffectiveOn, wd.Description = yesterday, "June 14 spend posted June 15"
	e.post(e.attorney, wd)

	rep, err := e.svc.AccountLedger(e.ctx, e.attorney, e.account, today, today)
	if err != nil {
		t.Fatal(err)
	}
	opening, movements, close := a05AccountLedgerParts(t, rep)
	if opening != "70.00" || movements != 0 || close != "70.00" {
		t.Fatalf("June 15 account ledger opening %s movements %d close %s, want 70.00 / 0 / 70.00", opening, movements, close)
	}

	client, err := e.svc.ClientLedger(e.ctx, e.attorney, e.clientID, e.matter.ID, yesterday)
	if err != nil {
		t.Fatal(err)
	}
	if a05ReportBalance(t, client.Rows) != "70.00" {
		t.Fatalf("June 14 client ledger %s, want 70.00", a05ReportBalance(t, client.Rows))
	}
}

func TestPGA05DatedReportsHonorCutoffAndRejectBogusDates(t *testing.T) {
	e := newEnv(t)
	today, yesterday, _ := a05FreezeChicago(t, e)
	tomorrow := "2026-06-16"

	cur := e.in(TypeDeposit, 10000)
	cur.Method, cur.EffectiveOn, cur.Description = "ach", today, "June 15 receipt"
	e.post(e.staff, cur)
	a05InsertLedger(t, e, TypeDeposit, 40000, tomorrow, "June 16 receipt", nil)
	e.rebuild()

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")

	htmlWant := func(query, want string) {
		t.Helper()
		path := "/trust/balances"
		if query != "" {
			path += "?" + query
		}
		code, body := a05HTTPStatus(t, attorney, path)
		if code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, code, body)
		}
		if !strings.Contains(string(body), ">"+want+"<") {
			t.Fatalf("GET %s missing %s: %s", path, want, body)
		}
	}
	htmlMissing := func(query, bad string) {
		t.Helper()
		path := "/trust/balances?" + query
		code, body := a05HTTPStatus(t, attorney, path)
		if code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, code, body)
		}
		if strings.Contains(string(body), ">"+bad+"<") {
			t.Fatalf("GET %s still showed %s: %s", path, bad, body)
		}
	}
	htmlMissing("to_date="+yesterday, "100.00")
	htmlWant("to_date="+today, "100.00")
	htmlWant("to_date="+tomorrow, "500.00")
	htmlMissing("as_of="+yesterday, "100.00")
	if code, body := a05HTTPStatus(t, attorney, "/trust/balances?to_date=bogus"); code != http.StatusBadRequest {
		t.Fatalf("HTML balances to_date=bogus: %d %s", code, body)
	}
	if code, body := a05HTTPStatus(t, attorney, "/trust/balances?as_of=bogus"); code != http.StatusBadRequest {
		t.Fatalf("HTML balances as_of=bogus: %d %s", code, body)
	}

	type route struct {
		name, path, wantToday, wantTomorrow string
	}
	routes := []route{
		{"balances report", "/api/v1/reports/trust-balances?trust_account_id=" + string(e.account), "100.00", "500.00"},
		{"client ledger", "/api/v1/reports/trust-client-ledger?client_id=" + string(e.clientID) + "&matter_id=" + string(e.matter.ID), "100.00", "500.00"},
		{"account ledger", "/api/v1/reports/trust-account-ledger?trust_account_id=" + string(e.account), "100.00", "500.00"},
	}

	if got := a05HTTPMatterBalance(t, attorney, e.matter.ID, "as_of="+today); got != 10000 {
		t.Fatalf("balances as_of=%s = %d, want 10000", today, got)
	}
	if got := a05HTTPMatterBalance(t, attorney, e.matter.ID, "as_of="+tomorrow); got != 50000 {
		t.Fatalf("balances as_of=%s = %d, want 50000", tomorrow, got)
	}
	if code, body := a05HTTPStatus(t, attorney, "/api/v1/trust/balances?as_of=bogus"); code != http.StatusBadRequest {
		t.Fatalf("balances as_of=bogus: %d %s", code, body)
	}
	if code, body := a05HTTPStatus(t, attorney, "/api/v1/trust/balances?to_date=bogus"); code != http.StatusBadRequest {
		t.Fatalf("balances to_date=bogus: %d %s", code, body)
	}
	if code, body := a05HTTPStatus(t, attorney, "/api/v1/trust/balances?to_date="+today+"&as_of="+tomorrow); code != http.StatusBadRequest {
		t.Fatalf("balances conflicting cutoffs: %d %s", code, body)
	}

	for _, rt := range routes {
		for _, cutoff := range []string{"to_date=" + tomorrow, "as_of=" + tomorrow} {
			path := rt.path + "&" + cutoff
			if got := a05HTTPReportBalance(t, attorney, path); got != rt.wantTomorrow {
				t.Fatalf("%s %s JSON %s, want %s", rt.name, cutoff, got, rt.wantTomorrow)
			}
			code, csvBody := a05HTTPStatus(t, attorney, path+"&format=csv")
			if code != http.StatusOK {
				t.Fatalf("%s %s CSV: %d %s", rt.name, cutoff, code, csvBody)
			}
			if got := a05CSVLastBalance(t, csvBody); got != rt.wantTomorrow {
				t.Fatalf("%s %s CSV %s, want %s", rt.name, cutoff, got, rt.wantTomorrow)
			}
		}
		if code, body := a05HTTPStatus(t, attorney, rt.path+"&as_of=bogus"); code != http.StatusBadRequest {
			t.Fatalf("%s as_of=bogus: %d %s", rt.name, code, body)
		}
		if code, body := a05HTTPStatus(t, attorney, rt.path+"&to_date=bogus"); code != http.StatusBadRequest {
			t.Fatalf("%s to_date=bogus: %d %s", rt.name, code, body)
		}
		if code, body := a05HTTPStatus(t, attorney, rt.path+"&to_date="+today+"&as_of="+tomorrow); code != http.StatusBadRequest {
			t.Fatalf("%s conflicting cutoffs: %d %s", rt.name, code, body)
		}
		if code, body := a05HTTPStatus(t, attorney, rt.path+"&as_of="+tomorrow+"&format=csv"); code != http.StatusOK {
			t.Fatalf("%s as_of CSV: %d %s", rt.name, code, body)
		}
	}

	acctQ := url.Values{"trust_account_id": {string(e.account)}, "as_of": {tomorrow}}
	code, body := a05HTTPStatus(t, attorney, "/api/v1/reports/trust-account-ledger?"+acctQ.Encode())
	if code != http.StatusOK {
		t.Fatalf("account ledger as_of JSON: %d %s", code, body)
	}
	var rep Report
	if err := json.Unmarshal(body, &rep); err != nil {
		t.Fatal(err)
	}
	if a05ReportBalance(t, rep.Rows) != "500.00" {
		t.Fatalf("account ledger as_of=%s %s, want 500.00", tomorrow, a05ReportBalance(t, rep.Rows))
	}
}

func TestPGA05StaleCorruptCacheFailsVerifyOnMaturityDay(t *testing.T) {
	e := newEnv(t)
	a05FreezeChicago(t, e)

	a05InsertLedger(t, e, TypeDeposit, 40000, "2026-06-16", "June 16 receipt", nil)
	if err := e.svc.RebuildBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
	if cents, _ := a05CacheCents(t, e, e.matter.ID); cents != 0 {
		t.Fatalf("June 15 cache with leftover June 16 receipt %d, want 0", cents)
	}

	if _, err := e.db.ExecContext(e.ctx, `UPDATE trust_balance_cache SET balance_cents = 40000 WHERE trust_account_id = $1 AND client_id = $2 AND matter_id = $3`,
		string(e.account), string(e.clientID), string(e.matter.ID)); err != nil {
		t.Fatal(err)
	}
	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 17, 0, 0, 0, time.UTC) }
	if err := e.svc.VerifyBalances(e.ctx); err == nil {
		t.Fatal("VerifyBalances succeeded after stale $0 cache was tampered to $400 on the maturity day")
	}
	if cents, _ := a05CacheCents(t, e, e.matter.ID); cents != 40000 {
		t.Fatalf("corrupt cache overwritten to %d, want leftover 40000", cents)
	}
}

func TestPGA05RolloverUpdatesPracticeBalanceSink(t *testing.T) {
	e := newEnv(t)
	today, _, _ := a05FreezeChicago(t, e)

	a05InsertLedger(t, e, TypeDeposit, 40000, "2026-06-16", "June 16 receipt", nil)
	if err := e.svc.RebuildBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
	if today != "2026-06-15" {
		t.Fatalf("firm today %s", today)
	}
	if cents, _ := a05CacheCents(t, e, e.matter.ID); cents != 0 {
		t.Fatalf("June 15 cache %d, want 0", cents)
	}
	if last, _ := e.lastSunk(); last != 0 {
		t.Fatalf("practice copy after June 15 rebuild %s, want 0.00", last)
	}

	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 17, 0, 0, 0, time.UTC) }
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatalf("VerifyBalances on maturity day: %v", err)
	}
	if cents, _ := a05CacheCents(t, e, e.matter.ID); cents != 40000 {
		t.Fatalf("June 16 cache %d, want 40000", cents)
	}
	if last, _ := e.lastSunk(); last != 40000 {
		t.Fatalf("practice copy after rollover %s, want 400.00", last)
	}
}
