package trust

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func a05HTTPMatterBalance(t *testing.T, c caller, matter domain.ID, query string) int64 {
	t.Helper()
	path := "/api/v1/trust/balances?matter_id=" + string(matter)
	if query != "" {
		path += "&" + query
	}
	code, body, _ := c.do("GET", path, nil)
	if code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, code, body)
	}
	var page struct {
		Data []BalanceRow `json:"data"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	for _, row := range page.Data {
		if row.Scope == ScopeMatter && row.MatterID == matter {
			return row.BalanceCents
		}
	}
	return 0
}

func a05HTTPReportBalance(t *testing.T, c caller, path string) string {
	t.Helper()
	code, body, _ := c.do("GET", path, nil)
	if code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, code, body)
	}
	var rep Report
	if err := json.Unmarshal(body, &rep); err != nil {
		t.Fatal(err)
	}
	return a05ReportBalance(t, rep.Rows)
}

func a05CacheCents(t *testing.T, e *env, matter domain.ID) (cents int64, updated time.Time) {
	t.Helper()
	var microUpdated int64
	if err := e.db.QueryRowContext(e.ctx, `SELECT balance_cents, updated_at FROM trust_balance_cache WHERE trust_account_id = $1 AND client_id = $2 AND matter_id = $3`,
		string(e.account), string(e.clientID), string(matter)).Scan(&cents, &microUpdated); err != nil {
		t.Fatal(err)
	}
	return cents, fromMicro(microUpdated)
}

func TestPGA05DatedBalancesHonorToDateCutoff(t *testing.T) {
	e := newEnv(t)
	today, yesterday, _ := a05FreezeChicago(t, e)
	tomorrow := "2026-06-16"

	cur := e.in(TypeDeposit, 10000)
	cur.Method, cur.EffectiveOn, cur.Description = "ach", today, "June 15 receipt"
	e.post(e.staff, cur)
	a05InsertLedger(t, e, TypeDeposit, 40000, tomorrow, "Leftover June 16 receipt", nil)
	e.rebuild()

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")

	if got := a05HTTPMatterBalance(t, attorney, e.matter.ID, ""); got != 10000 {
		t.Fatalf("balances without to_date %d, want 10000", got)
	}
	for _, tc := range []struct {
		day  string
		want int64
	}{
		{yesterday, 0},
		{today, 10000},
		{tomorrow, 50000},
	} {
		if got := a05HTTPMatterBalance(t, attorney, e.matter.ID, "to_date="+tc.day); got != tc.want {
			t.Fatalf("GET /api/v1/trust/balances?to_date=%s = %d, want %d", tc.day, got, tc.want)
		}
	}

	qBal := url.Values{"trust_account_id": {string(e.account)}}
	if got := a05HTTPReportBalance(t, attorney, "/api/v1/reports/trust-balances?"+qBal.Encode()); got != "100.00" {
		t.Fatalf("balances report without cutoff %s, want 100.00", got)
	}
	for _, tc := range []struct {
		day, want string
	}{
		{yesterday, "0.00"},
		{today, "100.00"},
		{tomorrow, "500.00"},
	} {
		qBal.Set("to_date", tc.day)
		if got := a05HTTPReportBalance(t, attorney, "/api/v1/reports/trust-balances?"+qBal.Encode()); got != tc.want {
			t.Fatalf("balances report to_date=%s %s, want %s", tc.day, got, tc.want)
		}
		clientQ := url.Values{"client_id": {string(e.clientID)}, "matter_id": {string(e.matter.ID)}, "to_date": {tc.day}}
		if got := a05HTTPReportBalance(t, attorney, "/api/v1/reports/trust-client-ledger?"+clientQ.Encode()); got != tc.want {
			t.Fatalf("client ledger to_date=%s %s, want %s", tc.day, got, tc.want)
		}
		acctQ := url.Values{"trust_account_id": {string(e.account)}, "to_date": {tc.day}}
		if got := a05HTTPReportBalance(t, attorney, "/api/v1/reports/trust-account-ledger?"+acctQ.Encode()); got != tc.want {
			t.Fatalf("account ledger to_date=%s %s, want %s", tc.day, got, tc.want)
		}
	}
}

func TestPGA05VerifyBalancesRolloverIsPerRow(t *testing.T) {
	setup := func(t *testing.T) (*env, domain.Matter) {
		t.Helper()
		e := newEnv(t)
		today, _, _ := a05FreezeChicago(t, e)
		cur := e.in(TypeDeposit, 10000)
		cur.Method, cur.EffectiveOn, cur.Description = "ach", today, "Matter A June 15 receipt"
		e.post(e.staff, cur)
		a05InsertLedger(t, e, TypeDeposit, 40000, "2026-06-16", "Matter A leftover June 16 receipt", nil)
		e.rebuild()
		if cents, _ := a05CacheCents(t, e, e.matter.ID); cents != 10000 {
			t.Fatalf("Matter A June 15 cache %d, want 10000", cents)
		}
		e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 17, 0, 0, 0, time.UTC) }
		matterB := e.newMatter("2026-0002", "Matter B", "hourly", 0, e.clientID)
		depB := e.in(TypeDeposit, 20000)
		depB.MatterID, depB.Method, depB.EffectiveOn, depB.Description = matterB.ID, "ach", "2026-06-16", "Matter B June 16 receipt"
		e.post(e.staff, depB)
		return e, matterB
	}

	t.Run("stale Matter A cannot hide Matter B corruption", func(t *testing.T) {
		e, matterB := setup(t)
		if _, err := e.db.ExecContext(e.ctx, `UPDATE trust_balance_cache SET balance_cents = 7 WHERE trust_account_id = $1 AND client_id = $2 AND matter_id = $3`,
			string(e.account), string(e.clientID), string(matterB.ID)); err != nil {
			t.Fatal(err)
		}
		err := e.svc.VerifyBalances(e.ctx)
		if err == nil {
			t.Fatal("VerifyBalances succeeded after Matter B cache was corrupted to 7 cents")
		}
		if !strings.Contains(err.Error(), string(matterB.ID)) {
			t.Fatalf("VerifyBalances error %v, want Matter B discrepancy", err)
		}
		if cents, _ := a05CacheCents(t, e, matterB.ID); cents != 7 {
			t.Fatalf("Matter B cache overwritten to %d, want leftover 7", cents)
		}
	})

	t.Run("accurate stale Matter A refreshes when Matter B is intact", func(t *testing.T) {
		e, matterB := setup(t)
		if err := e.svc.VerifyBalances(e.ctx); err != nil {
			t.Fatalf("VerifyBalances after Matter A matured: %v", err)
		}
		if cents, _ := a05CacheCents(t, e, e.matter.ID); cents != 50000 {
			t.Fatalf("Matter A cache after rollover %d, want 50000", cents)
		}
		if cents, _ := a05CacheCents(t, e, matterB.ID); cents != 20000 {
			t.Fatalf("Matter B cache %d, want 20000", cents)
		}
	})
}

func TestPGA05BackdatedReceiptCutoffAgreesOnEffectiveDate(t *testing.T) {
	e := newEnv(t)
	today, yesterday, _ := a05FreezeChicago(t, e)

	back := e.in(TypeDeposit, 10000)
	back.Method, back.EffectiveOn, back.Description = "ach", yesterday, "Backdated June 14 receipt posted June 15"
	e.post(e.staff, back)
	if today != "2026-06-15" {
		t.Fatalf("firm today %s", today)
	}

	ws, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, yesterday, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ws.BookCents != 10000 {
		t.Fatalf("June 14 three-way worksheet %d, want 10000", ws.BookCents)
	}
	rec := e.reconcile(e.attorney, yesterday, 0)
	if rec.LedgerTotalCents != 10000 {
		t.Fatalf("June 14 basic reconciliation %d, want 10000", rec.LedgerTotalCents)
	}

	acct, err := e.svc.AccountLedger(e.ctx, e.attorney, e.account, "", yesterday)
	if err != nil {
		t.Fatal(err)
	}
	if a05ReportBalance(t, acct.Rows) != "100.00" {
		t.Fatalf("June 14 account ledger %s, want 100.00", a05ReportBalance(t, acct.Rows))
	}

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	clientQ := url.Values{"client_id": {string(e.clientID)}, "matter_id": {string(e.matter.ID)}, "to_date": {yesterday}}
	if got := a05HTTPReportBalance(t, attorney, "/api/v1/reports/trust-client-ledger?"+clientQ.Encode()); got != "100.00" {
		t.Fatalf("June 14 client ledger %s, want 100.00", got)
	}
	if got := a05HTTPMatterBalance(t, attorney, e.matter.ID, "to_date="+yesterday); got != 10000 {
		t.Fatalf("GET /api/v1/trust/balances?to_date=%s = %d, want 10000", yesterday, got)
	}
}
