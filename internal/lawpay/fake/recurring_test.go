package fake

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

var ctx = context.Background()

// 2026-12-09 at noon in UTC; the fake counts days in UTC unless SetZone changes it.
var start = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func newFake() *LawPay {
	f := NewLawPay()
	f.SetNow(start)
	return f
}

func monthly(from string) adapters.Schedule {
	return adapters.Schedule{Start: from, IntervalUnit: adapters.IntervalMonth, IntervalDelay: 1}
}

func lawPayErr(t *testing.T, err error, status int, code string) {
	t.Helper()
	var le *adapters.LawPayError
	if !errors.As(err, &le) || le.HTTPStatus != status || le.Code != code {
		t.Fatalf("want %d %s, got %#v", status, code, err)
	}
}

// PLN-03: one charge pays the down payment and sets up one recurring charge with the
// plan's max_occurrences and max_amount on the same token.
func TestChargeWithRecurringSetsUpOneScheduleOnTheSameTokenPLN03(t *testing.T) {
	f := newFake()
	tx, err := f.Charge(ctx, adapters.ChargeRequest{AccountID: "trust", TokenID: CardToken, AmountCents: 10000,
		Recurring: &adapters.RecurringElement{Description: "Plan for 2026-0001", AmountCents: 10000, Schedule: monthly("2026-12-10"), MaxOccurrences: 11, MaxAmountCents: 110000}})
	if err != nil || tx.Status != "COMPLETED" || tx.RecurringChargeID == "" {
		t.Fatalf("%+v %v", tx, err)
	}
	if f.ChargeCalls != 1 || len(f.RecurringIDs()) != 1 {
		t.Fatalf("charges %d recurring %v", f.ChargeCalls, f.RecurringIDs())
	}
	r, err := f.GetRecurring(ctx, tx.RecurringChargeID)
	if err != nil || r.MaxOccurrences != 11 || r.MaxAmountCents != 110000 || r.AmountCents != 10000 || r.Status != adapters.RecurringActive || r.NextPayment != "2026-12-10" {
		t.Fatalf("%+v %v", r, err)
	}
	if f.RecurringToken(r.ID) != CardToken {
		t.Fatal("token")
	}
	// Eleven monthly charges, then LawPay stops on its own.
	f.AdvanceDays(400)
	occ, _ := f.ListOccurrences(ctx, r.ID)
	r, _ = f.GetRecurring(ctx, r.ID)
	if len(occ) != 11 || r.TotalAmountCents != 110000 || r.Status != adapters.RecurringCompleted || occ[10].DueDate != "2027-10-10" {
		t.Fatalf("%d occurrences %+v", len(occ), r)
	}
}

// PLN-04: the switch makes 8am charge the down payment and return no recurring charge.
func TestChargeWithoutRecurringIDPLN04(t *testing.T) {
	f := newFake()
	f.Script("no_recurring_id")
	tx, err := f.Charge(ctx, adapters.ChargeRequest{AccountID: "trust", TokenID: CardToken, AmountCents: 10000,
		Recurring: &adapters.RecurringElement{AmountCents: 10000, Schedule: monthly("2026-12-10"), MaxOccurrences: 11}})
	if err != nil || tx.Status != "COMPLETED" || tx.RecurringChargeID != "" || len(f.RecurringIDs()) != 0 {
		t.Fatalf("%+v %v %v", tx, err, f.RecurringIDs())
	}
}

// PLN-05, PLN-06: the switches make occurrences pay, decline or stay pending as the clock
// moves, and each paid one has a readable completed transaction.
func TestOccurrenceSwitchesAndClockPLN05PLN06(t *testing.T) {
	f := newFake()
	r, err := f.CreateRecurring(ctx, adapters.RecurringRequest{AccountID: "trust", TokenID: CardToken, AmountCents: 33333,
		Schedule: adapters.Schedule{Start: "2026-12-10", IntervalUnit: adapters.IntervalWeek, IntervalDelay: 2}, MaxOccurrences: 3})
	if err != nil {
		t.Fatal(err)
	}
	f.OccurrenceOutcomes(r.ID, Paid, Decline, Pending)
	if occ, _ := f.ListOccurrences(ctx, r.ID); len(occ) != 0 {
		t.Fatalf("nothing is due yet: %+v", occ)
	}
	f.AdvanceDays(1)
	occ, _ := f.ListOccurrences(ctx, r.ID)
	if len(occ) != 1 || occ[0].Status != adapters.OccurrencePaid || occ[0].Attempts != 1 || occ[0].DueDate != "2026-12-10" || occ[0].TransactionID == "" {
		t.Fatalf("%+v", occ)
	}
	tx, err := f.Transaction(ctx, occ[0].TransactionID)
	if err != nil || tx.Status != "COMPLETED" || tx.AmountCents != 33333 {
		t.Fatalf("%+v %v", tx, err)
	}
	f.Advance(14 * 24 * time.Hour)
	occ, _ = f.ListOccurrences(ctx, r.ID)
	if len(occ) != 2 || occ[1].Status != adapters.OccurrenceFailed || occ[1].Attempts != 1 || occ[1].TransactionID != "" || occ[1].DueDate != "2026-12-24" {
		t.Fatalf("%+v", occ)
	}
	// The client gives a new card; the recurring charge now shows the new token.
	if _, err := f.UpdateRecurringMethod(ctx, r.ID, "tok_test_card_2", "k-method"); err != nil || f.RecurringToken(r.ID) != "tok_test_card_2" {
		t.Fatalf("%v %s", err, f.RecurringToken(r.ID))
	}
	f.AdvanceDays(14)
	occ, _ = f.ListOccurrences(ctx, r.ID)
	if len(occ) != 3 || occ[2].Status != adapters.OccurrencePending || occ[2].Attempts != 0 {
		t.Fatalf("%+v", occ)
	}
	if got, _ := f.GetRecurring(ctx, r.ID); got.Status != adapters.RecurringCompleted || got.TotalAmountCents != 33333 || got.TotalOccurrences != 3 {
		t.Fatalf("%+v", got)
	}
	// 8am's later attempts decide the pending and failed ones.
	if !f.SettleOccurrence(occ[2].ID, Paid) || !f.SettleOccurrence(occ[1].ID, Paid) || f.SettleOccurrence(occ[0].ID, Paid) {
		t.Fatal("settle")
	}
	occ, _ = f.ListOccurrences(ctx, r.ID)
	if occ[1].Status != adapters.OccurrencePaid || occ[1].Attempts != 2 || occ[2].Status != adapters.OccurrencePaid {
		t.Fatalf("%+v", occ)
	}
	// No charge call was made to collect any occurrence.
	if f.ChargeCalls != 0 {
		t.Fatalf("%d charge calls", f.ChargeCalls)
	}
}

// DefaultOutcome sets what every unqueued occurrence does.
func TestDefaultOutcome(t *testing.T) {
	f := newFake()
	f.DefaultOutcome(Decline)
	r, _ := f.CreateRecurring(ctx, adapters.RecurringRequest{AccountID: "a", TokenID: CardToken, AmountCents: 100, Schedule: monthly("2026-12-10"), MaxAmountCents: 300})
	f.AdvanceDays(70)
	occ, _ := f.ListOccurrences(ctx, r.ID)
	if len(occ) != 3 || occ[0].Status != adapters.OccurrenceFailed || occ[2].DueDate != "2027-02-10" {
		t.Fatalf("%+v", occ)
	}
}

// PLN-08: cancel stops later occurrences; paid ones stay.
func TestCancelRecurringKeepsPastOccurrencesPLN08(t *testing.T) {
	f := newFake()
	r, _ := f.CreateRecurring(ctx, adapters.RecurringRequest{AccountID: "a", TokenID: CardToken, AmountCents: 10000, Schedule: monthly("2026-12-10"), MaxOccurrences: 11})
	f.AdvanceDays(1)
	c, err := f.CancelRecurring(ctx, r.ID, "k-cancel")
	if err != nil || c.Status != adapters.RecurringCancelled || c.NextPayment != "" {
		t.Fatalf("%+v %v", c, err)
	}
	f.AdvanceDays(100)
	occ, _ := f.ListOccurrences(ctx, r.ID)
	if len(occ) != 1 || occ[0].Status != adapters.OccurrencePaid {
		t.Fatalf("%+v", occ)
	}
	_, err = f.CancelRecurring(ctx, r.ID, "k-other")
	lawPayErr(t, err, http.StatusUnprocessableEntity, "invalid_request")
	_, err = f.UpdateRecurringMethod(ctx, r.ID, "tok_test_card_2", "")
	lawPayErr(t, err, http.StatusUnprocessableEntity, "invalid_request")
	if f.RecurringCalls["CancelRecurring"] != 2 {
		t.Fatal(f.RecurringCalls)
	}
}

// UpdateRecurringSchedule moves later occurrences to the new schedule.
func TestUpdateRecurringSchedule(t *testing.T) {
	f := newFake()
	r, _ := f.CreateRecurring(ctx, adapters.RecurringRequest{AccountID: "a", TokenID: CardToken, AmountCents: 100, Schedule: monthly("2026-12-10"), MaxOccurrences: 4})
	f.AdvanceDays(1)
	s := adapters.Schedule{Start: "2026-12-20", IntervalUnit: adapters.IntervalDay, IntervalDelay: 3}
	u, err := f.UpdateRecurringSchedule(ctx, r.ID, s, "")
	if err != nil || u.Schedule != s || u.NextPayment != "2026-12-20" {
		t.Fatalf("%+v %v", u, err)
	}
	_, err = f.UpdateRecurringSchedule(ctx, r.ID, monthly("2026-12-10"), "")
	lawPayErr(t, err, http.StatusUnprocessableEntity, "invalid_request")
	f.AdvanceDays(20)
	occ, _ := f.ListOccurrences(ctx, r.ID)
	var dates []string
	for _, o := range occ {
		dates = append(dates, o.DueDate)
	}
	if !reflect.DeepEqual(dates, []string{"2026-12-10", "2026-12-20", "2026-12-23", "2026-12-26"}) {
		t.Fatal(dates)
	}
}

// PLN-10, PLN-11: a scheduled charge reuses the earlier charge's token for one occurrence;
// cancelling it before its date charges nothing.
func TestScheduleFromChargePLN10PLN11(t *testing.T) {
	f := newFake()
	src, _ := f.Charge(ctx, adapters.ChargeRequest{AccountID: "trust", TokenID: CardToken, AmountCents: 50000})
	sc, err := f.ScheduleFromCharge(ctx, adapters.ScheduleRequest{ChargeID: src.ID, AmountCents: 75000, Schedule: monthly("2026-12-20"), MaxOccurrences: 1, IdempotencyKey: "k-1"})
	if err != nil || sc.AmountCents != 75000 || sc.AccountID != "trust" || f.RecurringToken(sc.ID) != CardToken {
		t.Fatalf("%+v %v", sc, err)
	}
	g, err := f.GetScheduled(ctx, sc.ID)
	if err != nil || g.NextPayment != "2026-12-20" {
		t.Fatalf("%+v %v", g, err)
	}
	f.AdvanceDays(60)
	occ, _ := f.ListOccurrences(ctx, sc.ID)
	if g, _ = f.GetScheduled(ctx, sc.ID); len(occ) != 1 || occ[0].AmountCents != 75000 || g.Status != adapters.RecurringCompleted {
		t.Fatalf("%+v %+v", occ, g)
	}

	later, _ := f.ScheduleFromCharge(ctx, adapters.ScheduleRequest{ChargeID: src.ID, AmountCents: 75000, Schedule: monthly("2027-03-01"), MaxOccurrences: 1})
	if c, err := f.CancelScheduled(ctx, later.ID, ""); err != nil || c.Status != adapters.RecurringCancelled {
		t.Fatalf("%+v %v", c, err)
	}
	f.AdvanceDays(60)
	if occ, _ := f.ListOccurrences(ctx, later.ID); len(occ) != 0 {
		t.Fatalf("%+v", occ)
	}
	_, err = f.ScheduleFromCharge(ctx, adapters.ScheduleRequest{ChargeID: "ch_missing", AmountCents: 1, Schedule: monthly("2027-12-01"), MaxOccurrences: 1})
	lawPayErr(t, err, http.StatusNotFound, "not_found")
	if f.RecurringCalls["ScheduleFromCharge"] != 3 || f.RecurringCalls["CancelScheduled"] != 1 || f.RecurringCalls["GetScheduled"] != 2 {
		t.Fatal(f.RecurringCalls)
	}
}

// A repeated idempotency key with the same request returns the first answer and makes
// nothing new; with a different request it is 8am's conflict.
func TestIdempotencyKeys(t *testing.T) {
	f := newFake()
	req := adapters.RecurringRequest{AccountID: "a", TokenID: CardToken, AmountCents: 100, Schedule: monthly("2026-12-10"), MaxOccurrences: 2, IdempotencyKey: "k-1"}
	a, err1 := f.CreateRecurring(ctx, req)
	b, err2 := f.CreateRecurring(ctx, req)
	if err1 != nil || err2 != nil || a.ID != b.ID || len(f.RecurringIDs()) != 1 {
		t.Fatalf("%+v %+v %v %v", a, b, err1, err2)
	}
	req.AmountCents = 200
	_, err := f.CreateRecurring(ctx, req)
	lawPayErr(t, err, http.StatusConflict, "idempotency_conflict")

	charge := adapters.ChargeRequest{AccountID: "a", TokenID: CardToken, AmountCents: 500, IdempotencyKey: "k-charge",
		Recurring: &adapters.RecurringElement{AmountCents: 100, Schedule: monthly("2026-12-10"), MaxOccurrences: 2}}
	c1, _ := f.Charge(ctx, charge)
	c2, _ := f.Charge(ctx, charge)
	if c1 != c2 || len(f.RecurringIDs()) != 2 {
		t.Fatalf("%+v %+v %v", c1, c2, f.RecurringIDs())
	}

	m1, _ := f.UpdateRecurringMethod(ctx, a.ID, "tok_test_card_2", "k-m")
	if _, err := f.UpdateRecurringMethod(ctx, a.ID, "tok_test_card_3", "k-m"); err == nil {
		t.Fatal("same key, new token")
	}
	m2, _ := f.UpdateRecurringMethod(ctx, a.ID, "tok_test_card_2", "k-m")
	if m1 != m2 || f.RecurringToken(a.ID) != "tok_test_card_2" {
		t.Fatal("replay")
	}
	if _, err := f.CancelRecurring(ctx, a.ID, "k-c"); err != nil {
		t.Fatal(err)
	}
	if again, err := f.CancelRecurring(ctx, a.ID, "k-c"); err != nil || again.Status != adapters.RecurringCancelled {
		t.Fatalf("a replayed cancel answers as the first did: %+v %v", again, err)
	}
	sreq := adapters.ScheduleRequest{ChargeID: c1.ID, AmountCents: 100, Schedule: monthly("2026-12-31"), MaxOccurrences: 1, IdempotencyKey: "k-s"}
	s1, _ := f.ScheduleFromCharge(ctx, sreq)
	s2, _ := f.ScheduleFromCharge(ctx, sreq)
	if s1.ID != s2.ID || len(f.RecurringIDs()) != 3 {
		t.Fatal(f.RecurringIDs())
	}
}

// Scripted failures for every new call, and the fake refusing what 8am refuses.
func TestScriptedFailuresAndRefusals(t *testing.T) {
	f := newFake()
	ok := adapters.RecurringRequest{AccountID: "a", TokenID: CardToken, AmountCents: 100, Schedule: monthly("2026-12-10"), MaxOccurrences: 2}
	f.Script("network")
	if _, err := f.CreateRecurring(ctx, ok); !errors.Is(err, ErrNetwork) {
		t.Fatal(err)
	}
	f.Script("decline")
	_, err := f.CreateRecurring(ctx, ok)
	lawPayErr(t, err, http.StatusPaymentRequired, "card_declined")
	f.Script("invalid")
	_, err = f.CreateRecurring(ctx, ok)
	lawPayErr(t, err, http.StatusUnprocessableEntity, "invalid_request")
	today := ok
	today.Schedule = monthly("2026-12-09")
	_, err = f.CreateRecurring(ctx, today)
	lawPayErr(t, err, http.StatusUnprocessableEntity, "invalid_request")
	f.Script("no_recurring_id")
	_, err = f.Charge(ctx, adapters.ChargeRequest{AccountID: "a", TokenID: CardToken, AmountCents: 1, Recurring: &adapters.RecurringElement{AmountCents: 1, Schedule: monthly("2026-12-09")}})
	lawPayErr(t, err, http.StatusUnprocessableEntity, "invalid_request")
	// The refused charge never reached no_recurring_id; drop it.
	f.next = nil
	if len(f.RecurringIDs()) != 0 {
		t.Fatal(f.RecurringIDs())
	}

	r, _ := f.CreateRecurring(ctx, ok)
	f.Script("network")
	if _, err := f.GetRecurring(ctx, r.ID); !errors.Is(err, ErrNetwork) {
		t.Fatal(err)
	}
	f.Script("not_found")
	_, err = f.ListOccurrences(ctx, r.ID)
	lawPayErr(t, err, http.StatusNotFound, "not_found")
	f.Script("invalid")
	_, err = f.CancelRecurring(ctx, r.ID, "")
	lawPayErr(t, err, http.StatusUnprocessableEntity, "invalid_request")
	f.Script("network")
	if _, err := f.UpdateRecurringMethod(ctx, r.ID, "tok_test_card_2", ""); !errors.Is(err, ErrNetwork) || f.RecurringToken(r.ID) != CardToken {
		t.Fatal(err)
	}
	_, err = f.GetScheduled(ctx, "sc_missing")
	lawPayErr(t, err, http.StatusNotFound, "not_found")
	_, err = f.CancelScheduled(ctx, "sc_missing", "")
	lawPayErr(t, err, http.StatusNotFound, "not_found")
}

// The fake counts days in its zone: 9 PM on 2026-12-09 in Chicago is still the 9th there.
func TestZoneControlsToday(t *testing.T) {
	z, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skip(err)
	}
	f := NewLawPay()
	f.SetZone(z)
	f.SetNow(time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC))
	r, err := f.CreateRecurring(ctx, adapters.RecurringRequest{AccountID: "a", TokenID: CardToken, AmountCents: 1, Schedule: monthly("2026-12-10"), MaxOccurrences: 1})
	if err != nil {
		t.Fatal(err)
	}
	if occ, _ := f.ListOccurrences(ctx, r.ID); len(occ) != 0 {
		t.Fatal("charged before its date in the firm's zone")
	}
	f.Advance(6 * time.Hour)
	if occ, _ := f.ListOccurrences(ctx, r.ID); len(occ) != 1 {
		t.Fatal("not charged on its date")
	}
	if !f.Now().Equal(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)) {
		t.Fatal(f.Now())
	}
}

// The fake satisfies the gateway interface the core uses.
var _ adapters.LawPay = (*LawPay)(nil)

// unclearCase is one call for the unclear-outcome tests. applied reports whether the write
// took effect at 8am; reads leave it nil.
type unclearCase struct {
	name    string
	call    func(f *LawPay, rcID, chID, key string) error
	applied func(f *LawPay, rcID string, before int) bool
}

func unclearCases() []unclearCase {
	newIDs := func(f *LawPay, _ string, before int) bool { return len(f.RecurringIDs()) > before }
	cancelled := func(f *LawPay, rcID string, _ int) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.recs[rcID].r.Status == adapters.RecurringCancelled
	}
	return []unclearCase{
		{"Charge", func(f *LawPay, _, _, key string) error {
			_, err := f.Charge(ctx, adapters.ChargeRequest{AccountID: "trust", TokenID: CardToken, AmountCents: 10000, IdempotencyKey: key,
				Recurring: &adapters.RecurringElement{AmountCents: 10000, Schedule: monthly("2026-12-10"), MaxOccurrences: 11, MaxAmountCents: 110000}})
			return err
		}, newIDs},
		{"CreateRecurring", func(f *LawPay, _, _, key string) error {
			_, err := f.CreateRecurring(ctx, adapters.RecurringRequest{AccountID: "trust", TokenID: CardToken, AmountCents: 100, Schedule: monthly("2026-12-10"), MaxOccurrences: 2, IdempotencyKey: key})
			return err
		}, newIDs},
		{"GetRecurring", func(f *LawPay, rc, _, _ string) error { _, err := f.GetRecurring(ctx, rc); return err }, nil},
		{"ListOccurrences", func(f *LawPay, rc, _, _ string) error { _, err := f.ListOccurrences(ctx, rc); return err }, nil},
		{"UpdateRecurringMethod", func(f *LawPay, rc, _, key string) error {
			_, err := f.UpdateRecurringMethod(ctx, rc, "tok_test_card_2", key)
			return err
		}, func(f *LawPay, rc string, _ int) bool { return f.RecurringToken(rc) == "tok_test_card_2" }},
		{"UpdateRecurringSchedule", func(f *LawPay, rc, _, key string) error {
			_, err := f.UpdateRecurringSchedule(ctx, rc, adapters.Schedule{Start: "2026-12-20", IntervalUnit: adapters.IntervalDay, IntervalDelay: 3}, key)
			return err
		}, func(f *LawPay, rc string, _ int) bool {
			r, _ := f.GetRecurring(ctx, rc)
			return r.Schedule.IntervalUnit == adapters.IntervalDay
		}},
		{"CancelRecurring", func(f *LawPay, rc, _, key string) error { _, err := f.CancelRecurring(ctx, rc, key); return err }, cancelled},
		{"ScheduleFromCharge", func(f *LawPay, _, ch, key string) error {
			_, err := f.ScheduleFromCharge(ctx, adapters.ScheduleRequest{ChargeID: ch, AmountCents: 75000, Schedule: monthly("2026-12-20"), MaxOccurrences: 1, IdempotencyKey: key})
			return err
		}, newIDs},
		{"GetScheduled", func(f *LawPay, rc, _, _ string) error { _, err := f.GetScheduled(ctx, rc); return err }, nil},
		{"CancelScheduled", func(f *LawPay, rc, _, key string) error { _, err := f.CancelScheduled(ctx, rc, key); return err }, cancelled},
	}
}

// unclearSetup makes a fake with one recurring charge and one plain charge to schedule from.
func unclearSetup(t *testing.T) (f *LawPay, rcID, chID string) {
	t.Helper()
	f = newFake()
	r, err := f.CreateRecurring(ctx, adapters.RecurringRequest{AccountID: "trust", TokenID: CardToken, AmountCents: 100, Schedule: monthly("2026-12-10"), MaxOccurrences: 4})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := f.Charge(ctx, adapters.ChargeRequest{AccountID: "trust", TokenID: CardToken, AmountCents: 500})
	if err != nil {
		t.Fatal(err)
	}
	return f, r.ID, ch.ID
}

// PLN-03, PLN-06, PLN-13: every call has an unclear outcome. "network" means 8am never saw
// the call: the caller gets ErrNetwork and nothing changes. The error names no token.
func TestEveryCallUnclearOutcomeNetworkPLN03PLN06PLN13(t *testing.T) {
	for _, tc := range unclearCases() {
		t.Run(tc.name, func(t *testing.T) {
			f, rc, ch := unclearSetup(t)
			before, calls := len(f.RecurringIDs()), f.Calls()
			f.Script("network")
			err := tc.call(f, rc, ch, "k-net")
			if !errors.Is(err, ErrNetwork) {
				t.Fatalf("want ErrNetwork, got %v", err)
			}
			if strings.Contains(err.Error(), CardToken) {
				t.Fatalf("error names the token: %v", err)
			}
			if f.Calls() != calls+1 || len(f.next) != 0 {
				t.Fatalf("calls %d script %v", f.Calls()-calls, f.next)
			}
			if tc.applied != nil && tc.applied(f, rc, before) {
				t.Fatal("a call 8am never saw took effect")
			}
			// The same call goes through once the network is back.
			if err := tc.call(f, rc, ch, "k-net"); err != nil {
				t.Fatal(err)
			}
			if tc.applied != nil && !tc.applied(f, rc, before) {
				t.Fatal("the repeat did not take effect")
			}
		})
	}
}

// PLN-03, PLN-06: the other unclear outcome. "lost" makes 8am carry out the write and then
// drops its answer, as with plan authorization's payment_outcome_unknown (PRD 5.5). The
// write took effect; a repeat with the same idempotency key gets the first answer and makes
// nothing new.
func TestEveryWriteUnclearOutcomeLostAnswerPLN03PLN06(t *testing.T) {
	for _, tc := range unclearCases() {
		if tc.applied == nil {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			f, rc, ch := unclearSetup(t)
			before, charges := len(f.RecurringIDs()), f.ChargeCalls
			f.Script("lost")
			if err := tc.call(f, rc, ch, "k-lost"); !errors.Is(err, ErrNetwork) {
				t.Fatalf("want ErrNetwork, got %v", err)
			}
			if len(f.next) != 0 {
				t.Fatalf("script left %v", f.next)
			}
			if !tc.applied(f, rc, before) {
				t.Fatal("the write did not take effect at 8am")
			}
			ids := len(f.RecurringIDs())
			if err := tc.call(f, rc, ch, "k-lost"); err != nil {
				t.Fatalf("replay: %v", err)
			}
			if len(f.RecurringIDs()) != ids {
				t.Fatalf("the replay made a new charge: %v", f.RecurringIDs())
			}
			if tc.name != "Charge" && f.ChargeCalls != charges {
				t.Fatalf("%d charge calls", f.ChargeCalls-charges)
			}
		})
	}
}

// Reads take no "lost": it stays queued for the next write.
func TestLostIsOnlyForWrites(t *testing.T) {
	f, rc, _ := unclearSetup(t)
	f.Script("lost")
	if _, err := f.GetRecurring(ctx, rc); err != nil {
		t.Fatal(err)
	}
	if len(f.next) != 1 {
		t.Fatal(f.next)
	}
	if _, err := f.CancelRecurring(ctx, rc, ""); !errors.Is(err, ErrNetwork) {
		t.Fatal(err)
	}
}
