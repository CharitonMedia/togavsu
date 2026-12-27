package trust

import (
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A leftover future withdrawal is reserved against spendable funds. Reversing it
// must restore those funds immediately, even though the reversal keeps the
// original future date. Reversing a leftover future receipt must still leave
// today's spendable balance unchanged.
func TestPGA05ReversedFutureDebitRestoresSpendableFunds(t *testing.T) {
	e := newEnv(t)
	today, _, _ := a05FreezeChicago(t, e)
	june16 := "2026-06-16"

	cur := e.in(TypeDeposit, 20000)
	cur.Method, cur.EffectiveOn, cur.Description = "ach", today, "June 15 receipt"
	e.post(e.staff, cur)
	futureID := a05InsertLedger(t, e, TypeWithdrawal, -5000, june16, "Leftover June 16 withdrawal", nil)
	e.rebuild()
	attorney := e.as(t, e.server(t), "attorney")

	assertSpendable := func(t *testing.T, want int64) {
		t.Helper()
		if got := a05MatterBalance(t, e); got != want {
			t.Fatalf("spendable %d, want %d", got, want)
		}
		if cents, _ := a05CacheCents(t, e, e.matter.ID); cents != want {
			t.Fatalf("SQL cache %d, want %d", cents, want)
		}
		if err := e.svc.VerifyBalances(e.ctx); err != nil {
			t.Fatal(err)
		}
		if got := a05HTTPMatterBalance(t, attorney, e.matter.ID, ""); got != want {
			t.Fatalf("balances API %d, want %d", got, want)
		}
		if got := a05MatterReportBalance(t, e); got != domain.Cents(want).String() {
			t.Fatalf("balances report %s, want %s", got, domain.Cents(want).String())
		}
	}

	assertSpendable(t, 15000)
	over := e.in(TypeWithdrawal, 20000)
	over.EffectiveOn = today
	if _, err := e.svc.Post(e.ctx, e.attorney, over, ""); code(err) != domain.CodeConflict {
		t.Fatalf("unreversed future withdrawal still reserved: %v", err)
	}

	if got := a05HTTPMatterBalance(t, attorney, e.matter.ID, "to_date="+today); got != 20000 {
		t.Fatalf("June 15 dated balance %d, want 20000", got)
	}
	if got := a05HTTPMatterBalance(t, attorney, e.matter.ID, "to_date="+june16); got != 15000 {
		t.Fatalf("June 16 dated balance before reversal %d, want 15000", got)
	}

	rv, err := e.svc.Reverse(e.ctx, e.attorney, futureID, ReverseInput{Reason: "payment cancelled"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if rv.Entry.EffectiveOn != june16 || rv.Entry.EntryType != TypeReversal || int64(rv.Entry.Signed) != 5000 {
		t.Fatalf("future debit reversal %+v", rv.Entry)
	}

	assertSpendable(t, 20000)
	if got := a05HTTPMatterBalance(t, attorney, e.matter.ID, "to_date="+today); got != 20000 {
		t.Fatalf("June 15 dated balance after reversal %d, want 20000", got)
	}
	if got := a05HTTPMatterBalance(t, attorney, e.matter.ID, "to_date="+june16); got != 20000 {
		t.Fatalf("June 16 dated balance after reversal %d, want 20000", got)
	}

	ok := e.in(TypeWithdrawal, 20000)
	ok.EffectiveOn = today
	if _, err := e.svc.Post(e.ctx, e.attorney, ok, ""); err != nil {
		t.Fatalf("June 15 withdrawal of restored funds: %v", err)
	}
	assertSpendable(t, 0)

	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC) }
	assertSpendable(t, 0)
}

func TestPGA05ReversedFutureDebitRestoresFlatFeeFunds(t *testing.T) {
	e := newEnv(t)
	today, _, _ := a05FreezeChicago(t, e)
	june16 := "2026-06-16"
	e.matter = e.newMatter("2026-0002", "Flat fee", "flat", 20000, e.clientID)

	cur := e.in(TypeDeposit, 20000)
	cur.Method, cur.EffectiveOn, cur.Description = "ach", today, "June 15 receipt"
	e.post(e.staff, cur)
	futureID := a05InsertLedger(t, e, TypeWithdrawal, -5000, june16, "Leftover June 16 withdrawal", nil)
	e.rebuild()

	st, err := e.svc.FlatFeeStatus(e.ctx, e.staff, e.matter.ID)
	if err != nil || st.TrustCents != 15000 || st.Status != FeeAwaitingFunds {
		t.Fatalf("flat fee with reserved future debit %+v %v", st, err)
	}

	if _, err := e.svc.Reverse(e.ctx, e.attorney, futureID, ReverseInput{Reason: "payment cancelled"}, ""); err != nil {
		t.Fatal(err)
	}
	st, err = e.svc.FlatFeeStatus(e.ctx, e.staff, e.matter.ID)
	if err != nil || st.TrustCents != 20000 || st.Status != FeeReadyToApply {
		t.Fatalf("flat fee after reversing future debit %+v %v", st, err)
	}
	amount := int64(20000)
	if _, err := e.svc.ApplyFlatFee(e.ctx, e.attorney, ApplyFlatFeeInput{MatterID: e.matter.ID, AmountCents: &amount}, ""); err != nil {
		t.Fatalf("apply restored flat fee: %v", err)
	}
	if got := a05MatterBalance(t, e); got != 0 {
		t.Fatalf("balance after flat-fee application %d, want 0", got)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}

	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC) }
	if got := a05MatterBalance(t, e); got != 0 {
		t.Fatalf("June 16 balance after flat-fee application %d, want 0", got)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPGA05ReversedFutureReceiptKeepsSpendableFunds(t *testing.T) {
	e := newEnv(t)
	today, _, _ := a05FreezeChicago(t, e)
	june16 := "2026-06-16"

	cur := e.in(TypeDeposit, 20000)
	cur.Method, cur.EffectiveOn, cur.Description = "ach", today, "June 15 receipt"
	e.post(e.staff, cur)
	futureID := a05InsertLedger(t, e, TypeDeposit, 40000, june16, "Leftover June 16 receipt", nil)
	e.rebuild()
	if got := a05MatterBalance(t, e); got != 20000 {
		t.Fatalf("spendable with leftover future receipt %d, want 20000", got)
	}

	rv, err := e.svc.Reverse(e.ctx, e.attorney, futureID, ReverseInput{Reason: "never received"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if rv.Entry.EffectiveOn != june16 {
		t.Fatalf("receipt reversal date %s, want %s", rv.Entry.EffectiveOn, june16)
	}
	if got := a05MatterBalance(t, e); got != 20000 {
		t.Fatalf("spendable after reversing future receipt %d, want 20000", got)
	}
	if cents, _ := a05CacheCents(t, e, e.matter.ID); cents != 20000 {
		t.Fatalf("cache after reversing future receipt %d, want 20000", cents)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
	over := e.in(TypeWithdrawal, 20001)
	over.EffectiveOn = today
	if _, err := e.svc.Post(e.ctx, e.attorney, over, ""); code(err) != domain.CodeConflict {
		t.Fatalf("withdrawal that would go negative after reversing a future receipt: %v", err)
	}

	e.svc.now = func() time.Time { return time.Date(2026, 6, 16, 5, 0, 0, 0, time.UTC) }
	if got := a05MatterBalance(t, e); got != 20000 {
		t.Fatalf("June 16 spendable after reversing future receipt %d, want 20000", got)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPGA05UnreversedFutureDebitStaysReserved(t *testing.T) {
	e := newEnv(t)
	today, _, _ := a05FreezeChicago(t, e)
	june16 := "2026-06-16"

	cur := e.in(TypeDeposit, 20000)
	cur.Method, cur.EffectiveOn = "ach", today
	e.post(e.staff, cur)
	a05InsertLedger(t, e, TypeDeposit, 40000, june16, "Leftover June 16 receipt", nil)
	a05InsertLedger(t, e, TypeWithdrawal, -5000, june16, "Leftover June 16 withdrawal", nil)
	e.rebuild()

	if got := a05MatterBalance(t, e); got != 15000 {
		t.Fatalf("spendable with future receipt and unreversed future debit %d, want 15000", got)
	}
	ok := e.in(TypeWithdrawal, 15000)
	ok.EffectiveOn = today
	if _, err := e.svc.Post(e.ctx, e.attorney, ok, ""); err != nil {
		t.Fatal(err)
	}
}
