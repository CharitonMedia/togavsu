package trust

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A trust day is the firm's calendar day. An entry at 21:30 Chicago on Mar 3 (03:30 UTC
// Mar 4) is a Mar 3 entry on the screens, in the CSV, in a date filter and in a Mar 3
// reconciliation. With no firm zone the same entry is a Mar 4 entry, as before.
func TestPGTrustDaysInFirmZone(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 3, 4, 3, 30, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return at }
	// The check or slip date (TRC-01) is a stored date, not a moment, so it doesn't move
	// with the firm zone. These entries carry Mar 2 so it never reads as Mar 3 or Mar 4.
	dep, wd := e.in(TypeDeposit, 20000), e.in(TypeWithdrawal, 15000)
	dep.EffectiveOn, wd.EffectiveOn = "2026-03-02", "2026-03-02"
	e.post(e.staff, dep)
	e.post(e.attorney, wd)
	// Live overdrafts are refused, so a restored below-zero balance raises the
	// notification whose firm-zone date this test checks. A second matter keeps the
	// first matter's March ledger, CSV and reconciliation totals unchanged.
	noteMatter := e.newMatter("2026-0002", "Firm Day Notice", "hourly", 0, e.clientID)
	e.restoreBelowZero(noteMatter.ID, -5000)
	srv := e.server(t)
	admin, attorney := e.as(t, srv, "admin"), e.as(t, srv, "attorney")

	get := func(path string) string {
		t.Helper()
		code, body, _ := admin.do("GET", path, nil)
		if code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, code, body)
		}
		return string(body)
	}
	entries := func(q url.Values) int {
		t.Helper()
		var out struct{ Data []Entry }
		if err := json.Unmarshal([]byte(get("/api/v1/trust-ledger?"+q.Encode())), &out); err != nil {
			t.Fatal(err)
		}
		return len(out.Data)
	}
	csvDates := func() []string {
		t.Helper()
		q := url.Values{"client_id": {string(e.clientID)}, "matter_id": {string(e.matter.ID)}, "format": {"csv"}}
		rows, err := csv.NewReader(strings.NewReader(get("/api/v1/reports/trust-client-ledger?" + q.Encode()))).ReadAll()
		if err != nil || len(rows) != 3 {
			t.Fatalf("client ledger CSV %v %v", rows, err)
		}
		return []string{rows[1][0], rows[2][0]}
	}
	accountRows := func(from, to string) int {
		t.Helper()
		q := url.Values{"trust_account_id": {string(e.account)}, "from_date": {from}, "to_date": {to}}
		var out struct{ Rows []map[string]string }
		if err := json.Unmarshal([]byte(get("/api/v1/reports/trust-account-ledger?"+q.Encode())), &out); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range out.Rows {
			if r["entry_type"] != "opening_balance" {
				n++
			}
		}
		return n
	}
	reconcile := func(day string) int64 {
		t.Helper()
		var zero int64
		code, body, _ := attorney.do("POST", "/api/v1/trust-reconciliations", ReconcileInput{TrustAccountID: e.account, StatementOn: day, StatementBalanceCents: &zero})
		if code != http.StatusCreated {
			t.Fatalf("reconcile %s: %d %s", day, code, body)
		}
		var r Reconciliation
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatal(err)
		}
		return r.LedgerTotalCents
	}
	day := func(q ...string) url.Values {
		return url.Values{"trust_account_id": {string(e.account)}, "from_date": {q[0]}, "to_date": {q[1]}}
	}
	screens := []string{"/trust/notifications", "/trust/matters/" + string(e.matter.ID)}

	// No firm zone: UTC days, as before.
	for _, path := range screens {
		if body := get(path); !strings.Contains(body, "2026-03-04") || strings.Contains(body, "2026-03-03") {
			t.Fatalf("no zone: %s should show the UTC date 2026-03-04: %s", path, body)
		}
	}
	if got := csvDates(); got[0] != "2026-03-04" || got[1] != "2026-03-04" {
		t.Fatalf("no zone: CSV dates %v", got)
	}
	if entries(day("2026-03-04", "2026-03-04")) != 2 || entries(day("2026-03-03", "2026-03-03")) != 0 {
		t.Fatal("no zone: the Mar 4 UTC range should hold both entries")
	}
	if accountRows("2026-03-02", "2026-03-02") != 2 || accountRows("2026-03-01", "2026-03-01") != 0 {
		t.Fatal("no zone: account ledger range")
	}
	if reconcile("2026-03-01") != 0 || reconcile("2026-03-02") != 5000 || reconcile("2026-03-04") != 5000 {
		t.Fatal("no zone: reconciliation should follow the check or slip date")
	}
	if body := get("/trust/reconciliation"); !strings.Contains(body, `value="2026-03-04"`) {
		t.Fatalf("no zone: default statement date should be the UTC date: %s", body)
	}

	if _, err := e.reg.Set(e.ctx, "firm.time_zone", "America/Chicago", e.admin); err != nil {
		t.Fatal(err)
	}
	for _, path := range screens {
		if body := get(path); !strings.Contains(body, "2026-03-03") || strings.Contains(body, "2026-03-04") {
			t.Fatalf("Chicago: %s should show 2026-03-03: %s", path, body)
		}
	}
	if body := get("/trust/matters/" + string(e.matter.ID)); strings.Count(body, "<td>2026-03-02</td>") != 2 {
		t.Fatalf("Chicago: the stored check or slip date should stay 2026-03-02: %s", body)
	}
	if got := csvDates(); got[0] != "2026-03-03" || got[1] != "2026-03-03" {
		t.Fatalf("Chicago: CSV dates %v, want 2026-03-03", got)
	}
	if entries(day("2026-03-03", "2026-03-03")) != 2 || entries(day("2026-03-04", "2026-03-04")) != 0 || entries(day("2026-03-01", "2026-03-02")) != 0 {
		t.Fatal("Chicago: only the Mar 3 range should hold the entries")
	}
	if accountRows("2026-03-02", "2026-03-02") != 2 || accountRows("2026-03-03", "2026-03-03") != 0 || accountRows("2026-03-04", "2026-03-05") != 0 {
		t.Fatal("Chicago: account ledger range")
	}
	chicagoOpen := url.Values{"trust_account_id": {string(e.account)}, "from_date": {"2026-03-03"}, "to_date": {"2026-03-03"}}
	var chicagoLedger struct{ Rows []map[string]string }
	if err := json.Unmarshal([]byte(get("/api/v1/reports/trust-account-ledger?"+chicagoOpen.Encode())), &chicagoLedger); err != nil {
		t.Fatal(err)
	}
	if len(chicagoLedger.Rows) == 0 || chicagoLedger.Rows[0]["entry_type"] != "opening_balance" || chicagoLedger.Rows[0]["balance"] != "50.00" {
		t.Fatalf("Chicago: Mar 3 account ledger should open at the Mar 2 book-date total: %+v", chicagoLedger.Rows)
	}
	if got := reconcile("2026-03-03"); got != 5000 {
		t.Fatalf("Chicago: Mar 3 reconciliation ledger total %d, want 5000", got)
	}
	if got := reconcile("2026-03-02"); got != 5000 {
		t.Fatalf("Chicago: Mar 2 reconciliation ledger total %d, want 5000", got)
	}
	if got := reconcile("2026-03-01"); got != 0 {
		t.Fatalf("Chicago: Mar 1 reconciliation ledger total %d, want 0", got)
	}
	// 21:30 Chicago is still Mar 3 there, though UTC has moved to Mar 4.
	if body := get("/trust/reconciliation"); !strings.Contains(body, `value="2026-03-03"`) {
		t.Fatalf("Chicago: default statement date should be 2026-03-03: %s", body)
	}
}
