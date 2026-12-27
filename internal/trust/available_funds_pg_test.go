package trust

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestPGAvailableFundsRejectOverdraftOnEachPath: exact available funds post; one cent
// over is refused on withdrawal, refund, operating transfer, debit adjustment and a
// reversal that removes funds. A rejected post leaves the ledger, cache and reports
// unchanged.
func TestPGAvailableFundsRejectOverdraftOnEachPath(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 42550))

	assertIntact := func(t *testing.T, want int64, rows int) {
		t.Helper()
		if n := e.count("trust_ledger"); n != rows {
			t.Fatalf("ledger rows %d, want %d", n, rows)
		}
		if err := e.svc.VerifyBalances(e.ctx); err != nil {
			t.Fatal(err)
		}
		bal, err := e.svc.balances(e.ctx, e.account, e.clientID, e.matter.ID)
		if err != nil {
			t.Fatal(err)
		}
		if bal.MatterCents != want {
			t.Fatalf("matter balance %d, want %d", bal.MatterCents, want)
		}
		rep, err := e.svc.ClientLedger(e.ctx, e.attorney, e.clientID, e.matter.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Rows) == 0 {
			t.Fatal("client ledger report is empty")
		}
		last := rep.Rows[len(rep.Rows)-1]["balance"]
		if last != domain.Cents(want).String() {
			t.Fatalf("report balance %s, want %s", last, domain.Cents(want).String())
		}
		brows, err := e.svc.BalancesReport(e.ctx, e.attorney, e.account, "")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range brows.Rows {
			if row["matter_id"] == string(e.matter.ID) && row["client_id"] == string(e.clientID) {
				found = true
				if row["balance"] != domain.Cents(want).String() {
					t.Fatalf("balances report %s, want %s", row["balance"], domain.Cents(want).String())
				}
			}
		}
		if !found {
			t.Fatal("balances report missing the matter")
		}
	}

	reject := func(t *testing.T, in PostInput) {
		t.Helper()
		before := e.count("trust_ledger")
		_, err := e.svc.Post(e.ctx, e.attorney, in, "")
		if code(err) != domain.CodeConflict {
			t.Fatalf("%s of %d: %v", in.EntryType, in.AmountCents, err)
		}
		assertIntact(t, 42550, before)
	}

	reject(t, e.in(TypeWithdrawal, 42551))
	reject(t, e.in(TypeRefund, 42551))
	tr := e.in(TypeTransfer, 42551)
	tr.Method = "internal_transfer"
	reject(t, tr)
	adj := e.in(TypeAdjustment, -42551)
	adj.AdjustmentDirection = Debit
	reject(t, adj)

	wdIn := e.in(TypeWithdrawal, 42550)
	wd, err := e.svc.Post(e.ctx, e.attorney, wdIn, "exact-wd")
	if err != nil || wd.Balances.MatterCents != 0 {
		t.Fatalf("exact withdrawal %+v %v", wd.Balances, err)
	}
	assertIntact(t, 0, 2)

	replay, err := e.svc.Post(e.ctx, e.attorney, wdIn, "exact-wd")
	if err != nil || replay.Entry.ID != wd.Entry.ID {
		t.Fatalf("replay %+v %v", replay.Entry, err)
	}
	if e.count("trust_ledger") != 2 {
		t.Fatalf("replay duplicated a row: %d", e.count("trust_ledger"))
	}

	// Restore funds, then reverse the deposit after the money is gone.
	e.post(e.staff, e.in(TypeDeposit, 42550))
	dep := e.post(e.staff, e.in(TypeDeposit, 10000))
	e.post(e.attorney, e.in(TypeWithdrawal, 52550))
	before := e.count("trust_ledger")
	_, err = e.svc.Reverse(e.ctx, e.attorney, dep.Entry.ID, ReverseInput{Reason: "bounced check"}, "")
	if code(err) != domain.CodeConflict {
		t.Fatalf("deposit reversal without funds: %v", err)
	}
	assertIntact(t, 0, before)

	// Exact remaining funds can still reverse a later deposit of that amount.
	e.post(e.staff, e.in(TypeDeposit, 42550))
	small := e.post(e.staff, e.in(TypeDeposit, 100))
	e.post(e.attorney, e.in(TypeWithdrawal, 42550))
	rv, err := e.svc.Reverse(e.ctx, e.attorney, small.Entry.ID, ReverseInput{Reason: "keyed twice"}, "rev-small")
	if err != nil || rv.Balances.MatterCents != 0 {
		t.Fatalf("exact deposit reversal %+v %v", rv.Balances, err)
	}
	replayRv, err := e.svc.Reverse(e.ctx, e.attorney, small.Entry.ID, ReverseInput{Reason: "keyed twice"}, "rev-small")
	if err != nil || replayRv.Entry.ID != rv.Entry.ID {
		t.Fatalf("reversal replay %+v %v", replayRv.Entry, err)
	}
}

// TestPGConcurrentPayoutsSpendAvailableOnce: with $1,000 available, ten distinct
// concurrent $600 payouts post exactly once and leave $400. A second matter of the
// same client and an unrelated funded client keep their own balances.
func TestPGConcurrentPayoutsSpendAvailableOnce(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 100000))

	m2 := e.newMatter("2026-0002", "Second Synthetic", "hourly", 0, e.clientID)
	onM2 := e.in(TypeDeposit, 100000)
	onM2.MatterID = m2.ID
	e.post(e.staff, onM2)

	otherClient := e.contact("Riley Other")
	otherMatter := e.newMatter("2026-0003", "Other Client Matter", "hourly", 0, otherClient)
	onOther := e.in(TypeDeposit, 100000)
	onOther.ClientID = otherClient
	onOther.MatterID = otherMatter.ID
	e.post(e.staff, onOther)

	race := func(matter, client domain.ID) (posted int, last error) {
		t.Helper()
		const racers = 10
		errs := make([]error, racers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < racers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				in := e.in(TypeWithdrawal, 60000)
				in.MatterID = matter
				in.ClientID = client
				in.Description = fmt.Sprintf("concurrent payout %d", i)
				in.CheckNumber = fmt.Sprintf("%d", 2000+i)
				_, errs[i] = e.svc.Post(e.ctx, e.attorney, in, fmt.Sprintf("payout-%s-%d", matter, i))
			}(i)
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			if err == nil {
				posted++
				continue
			}
			if code(err) != domain.CodeConflict {
				last = err
			}
		}
		return posted, last
	}

	posted, err := race(e.matter.ID, e.clientID)
	if err != nil {
		t.Fatal(err)
	}
	if posted != 1 {
		t.Fatalf("matter 1 posted %d of 10 concurrent $600 payouts, want 1", posted)
	}

	posted, err = race(m2.ID, e.clientID)
	if err != nil {
		t.Fatal(err)
	}
	if posted != 1 {
		t.Fatalf("matter 2 posted %d of 10 concurrent $600 payouts, want 1", posted)
	}

	check := func(matter, client domain.ID, want int64) {
		t.Helper()
		bal, err := e.svc.balances(e.ctx, e.account, client, matter)
		if err != nil {
			t.Fatal(err)
		}
		if bal.MatterCents != want {
			t.Fatalf("matter %s client %s balance %d, want %d", matter, client, bal.MatterCents, want)
		}
	}
	check(e.matter.ID, e.clientID, 40000)
	check(m2.ID, e.clientID, 40000)
	check(otherMatter.ID, otherClient, 100000)

	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}

	// The unrelated client can still spend their own $1,000; the first client's
	// remaining $400 cannot cover a $600 payout.
	in := e.in(TypeWithdrawal, 60000)
	in.ClientID = otherClient
	in.MatterID = otherMatter.ID
	if _, err := e.svc.Post(e.ctx, e.attorney, in, ""); err != nil {
		t.Fatalf("unrelated client payout: %v", err)
	}
	in = e.in(TypeWithdrawal, 60000)
	if _, err := e.svc.Post(e.ctx, e.attorney, in, ""); code(err) != domain.CodeConflict {
		t.Fatalf("drew on another matter or client: %v", err)
	}
	check(e.matter.ID, e.clientID, 40000)
	check(otherMatter.ID, otherClient, 40000)
}

// TestPGAvailableFundsDoNotUseAnotherMatter: funds on a second matter of the same
// client cannot cover a withdrawal on a matter that holds less.
func TestPGAvailableFundsDoNotUseAnotherMatter(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 10000))
	m2 := e.newMatter("2026-0002", "Second Synthetic", "hourly", 0, e.clientID)
	onM2 := e.in(TypeDeposit, 50000)
	onM2.MatterID = m2.ID
	e.post(e.staff, onM2)

	_, err := e.svc.Post(e.ctx, e.attorney, e.in(TypeWithdrawal, 10001), "")
	if code(err) != domain.CodeConflict {
		t.Fatalf("drew on the other matter: %v", err)
	}
	bal, err := e.svc.balances(e.ctx, e.account, e.clientID, e.matter.ID)
	if err != nil || bal.MatterCents != 10000 {
		t.Fatalf("matter 1 %+v %v", bal, err)
	}
	bal, err = e.svc.balances(e.ctx, e.account, e.clientID, m2.ID)
	if err != nil || bal.MatterCents != 50000 {
		t.Fatalf("matter 2 %+v %v", bal, err)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
}

// TestPGAvailableFundsRejectMinInt64DebitAdjustment: a debit adjustment of
// math.MinInt64 cents against $425.50 must not post. Negating MinInt64 overflows
// signed int64, so the available-funds check has to refuse it without that negation.
// The API returns 409 and inserts no debit row.
func TestPGAvailableFundsRejectMinInt64DebitAdjustment(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 42550))
	before := e.count("trust_ledger")

	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")
	adj := e.in(TypeAdjustment, math.MinInt64)
	adj.AdjustmentDirection = Debit
	adj.Method = "other"
	code, body, _ := attorney.do("POST", "/api/v1/trust-ledger", adj)
	if code != http.StatusConflict {
		t.Fatalf("MinInt64 debit adjustment: HTTP %d %s, want 409", code, body)
	}
	var problem struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &problem); err != nil || problem.Code != domain.CodeConflict {
		t.Fatalf("MinInt64 debit adjustment body %s", body)
	}
	if n := e.count("trust_ledger"); n != before {
		t.Fatalf("MinInt64 debit inserted rows: ledger %d, want %d", n, before)
	}
	var debitRows int
	if err := e.db.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM trust_ledger WHERE amount_cents < 0`).Scan(&debitRows); err != nil {
		t.Fatal(err)
	}
	if debitRows != 0 {
		t.Fatalf("MinInt64 debit inserted %d debit rows", debitRows)
	}
	bal, err := e.svc.balances(e.ctx, e.account, e.clientID, e.matter.ID)
	if err != nil || bal.MatterCents != 42550 {
		t.Fatalf("balance after MinInt64 debit %+v %v", bal, err)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
}
