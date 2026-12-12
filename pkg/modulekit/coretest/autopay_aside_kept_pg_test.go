package coretest_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// A flagged module charge's set-aside money, and the module's already_charged answer to
// a staff check's cancel, must each end with autopay never charging the invoice for that
// amount again, and never with a check refused for good.

// asideMismatchCharge has the module report the invoice's held charge paid for its full
// amount on another date, so the money is set aside as a trust deposit and the charge is
// flagged occurrence_mismatch while its schedule is still live. It returns the autopay,
// the invoice, its balance, the module's schedule and the charge's id.
func asideMismatchCharge(t *testing.T, name string) (*coretest.Core, *coretest.PlanProcessor, string, string, int64, string, string) {
	t.Helper()
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-aside-"+name)
	invoice, balance := sendModuleInvoice(t, c, 10)
	list := pp.ScheduledInvoices()
	held := list[len(list)-1]
	if held.InvoiceID != invoice || held.AmountCents != balance {
		t.Fatalf("schedule: %+v", list)
	}
	day, err := time.Parse(time.DateOnly, held.ScheduledFor)
	if err != nil {
		t.Fatal(err)
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, invoice, held.ID, day.AddDate(0, 0, 2).Format(time.DateOnly), "synthetic-aside-"+name+"-tx", held.AmountCents)
	ch := chargeOf(t, c, autopay, held.ID)
	if ch["status"] != "scheduled" || ch["attention_code"] != "occurrence_mismatch" {
		t.Fatalf("charge after a paid occurrence on another date: %v", ch)
	}
	return c, pp, autopay, invoice, balance, held.ID, ch["id"].(string)
}

// TestAutopayModuleUnclearCancelKeepsMoneyAside: a charge flagged occurrence_mismatch
// whose money was set aside is still live at the module, so a write-off sends the module
// cancel_scheduled for it. The module answers not_found or outcome_unknown, which flags the
// charge cancel_not_found or cancel_unknown in place of occurrence_mismatch. The money set
// aside must still decide: the charge's attention says so, the check has the module cancel
// the old schedule and then marks the charge paid, and autopay never schedules the invoice
// again. A stop whose cancel the module confirms marks it paid the same way.
func TestAutopayModuleUnclearCancelKeepsMoneyAside(t *testing.T) {
	for _, tc := range []struct{ name, answer, flag string }{
		{"not_found", "not_found", "cancel_not_found"},
		{"outcome_unknown", "outcome_unknown", "cancel_unknown"},
		{"outcome_unknown_stop", "outcome_unknown", "cancel_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, pp, autopay, invoice, balance, scheduled, charge := asideMismatchCharge(t, strings.ReplaceAll(tc.name, "_", "-"))
			statusAt := func() string {
				for _, si := range pp.ScheduledInvoices() {
					if si.ID == scheduled {
						return si.Status
					}
				}
				return ""
			}
			pp.FailNext("cancel_scheduled", tc.answer)
			c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
			ch := chargeOf(t, c, autopay, scheduled)
			if ch["status"] != "scheduled" || ch["attention_code"] != tc.flag {
				t.Fatalf("charge after the module answered %s: %v", tc.answer, ch)
			}
			if !strings.Contains(ch["attention"].(string), "set money aside") {
				t.Errorf("attention doesn't tell staff about the money set aside: %v", ch["attention"])
			}
			if statusAt() != "scheduled" {
				t.Fatalf("module schedule after an unclear cancel: %q", statusAt())
			}
			schedules := len(scheduleCalls(pp, "schedule_invoice"))

			if tc.name == "outcome_unknown_stop" {
				c.Client.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)
				if got := chargeOf(t, c, autopay, scheduled); got["status"] != "paid" || got["attention_code"] != tc.flag {
					t.Fatalf("charge after a stop the module confirmed: %v", got)
				}
			} else {
				c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+charge+"/checked", nil)
				if got := chargeOf(t, c, autopay, scheduled); got["status"] != "paid" || got["attention_code"] != nil {
					t.Fatalf("charge after the check: %v", got)
				}
			}
			if s := statusAt(); s != "cancelled" {
				t.Fatalf("the module still holds the old schedule: %q", s)
			}
			c.PollAutopay()
			for _, call := range scheduleCalls(pp, "schedule_invoice")[schedules:] {
				t.Fatalf("schedule_invoice sent with money set aside for the invoice: %+v", call)
			}
			if got := autopayCharge(t, c, autopay, invoice); got == nil || got["id"] != charge {
				t.Fatalf("the invoice got another charge: %v", got)
			}
			if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invoice, nil); int64(inv.JSON["balance_due_cents"].(float64)) != balance-100 {
				t.Fatalf("the set-aside deposit was applied: %s", inv.Body)
			}
		})
	}
}

// TestAutopayModuleHeldChargeLaterPaidKeepsTheInvoice: a charge flagged
// occurrence_mismatch for a failure on another date reported no money, and a write-off's
// cancel, which the module confirms, marks it cancelled with its flag kept, holding the
// invoice. The module then reports money on that cancelled charge: it is set aside as a
// trust deposit and the flag becomes set_aside. That money must keep the invoice from a
// new schedule for the same amount: the charge is marked paid, and neither a tick nor the
// check schedules the invoice again. Staff apply the deposit by hand.
func TestAutopayModuleHeldChargeLaterPaidKeepsTheInvoice(t *testing.T) {
	c, pp, autopay, invoice, held, charge := flaggedLiveCharge(t, "occurrence_mismatch")
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	if got := chargeOf(t, c, autopay, held.ID); got["status"] != "cancelled" || got["attention_code"] != "occurrence_mismatch" {
		t.Fatalf("charge after the confirmed cancel: %v", got)
	}
	balance := int64(c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invoice, nil).JSON["balance_due_cents"].(float64))
	schedules := len(scheduleCalls(pp, "schedule_invoice"))

	autopayPush(t, pp, http.StatusNoContent, true, autopay, invoice, held.ID, held.ScheduledFor, "synthetic-held-later-paid-tx", held.AmountCents)
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-held-later-paid-tx' AND destination = 'trust' AND status = 'completed'`); n != 1 {
		t.Fatalf("set-aside deposits: %d", n)
	}
	got := chargeOf(t, c, autopay, held.ID)
	if got["status"] != "paid" || got["attention_code"] != "set_aside" {
		t.Fatalf("held charge after the module reported money on it: status %v, attention_code %v", got["status"], got["attention_code"])
	}
	if !strings.Contains(got["attention"].(string), "never charges this invoice again") {
		t.Fatalf("attention doesn't say the invoice is held: %v", got["attention"])
	}
	c.PollAutopay()
	if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
		t.Fatalf("schedule_invoice calls after the money was set aside: %d, before %d", n, schedules)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+charge+"/checked", nil)
	if got := chargeOf(t, c, autopay, held.ID); got["status"] != "paid" || got["attention_code"] != nil {
		t.Fatalf("charge after the check: %v", got)
	}
	c.PollAutopay()
	if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
		t.Fatalf("schedule_invoice calls after the check: %d, before %d", n, schedules)
	}
	if got := autopayCharge(t, c, autopay, invoice); got == nil || got["id"] != charge {
		t.Fatalf("the invoice got another charge: %v", got)
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invoice, nil); int64(inv.JSON["balance_due_cents"].(float64)) != balance {
		t.Fatalf("the set-aside deposit was applied: %s", inv.Body)
	}
}

// TestAutopayModuleAlreadyChargedCheckEnds: a charge flagged occurrence_mismatch (a
// failure on another date) or transaction_conflict (a transaction another charge holds),
// with no money recorded for it, whose schedule then runs at the module with no event
// reaching the core. Every cancel the check sends now answers already_charged. The check
// must not stay refused for good: the first marks the charge paid with its flag kept and
// answers 409 telling staff what to check, nothing is scheduled for the invoice, and the
// next check clears the flag. Autopay can then be turned off.
func TestAutopayModuleAlreadyChargedCheckEnds(t *testing.T) {
	for _, code := range []string{"occurrence_mismatch", "transaction_conflict"} {
		t.Run(code, func(t *testing.T) {
			c, pp, autopay, invoice, held, charge := flaggedLiveCharge(t, code)
			pp.RunScheduledInvoiceUnreported(held.ID)
			schedules := len(scheduleCalls(pp, "schedule_invoice"))
			checked := "/api/v1/invoice-autopay/" + autopay + "/charges/" + charge + "/checked"

			r := c.Attorney.Do("POST", checked, nil)
			if r.Code != http.StatusConflict || r.JSON["code"] != "autopay_cancel_failed" || !strings.Contains(r.Body, "already ran") {
				t.Fatalf("a check the module answered already_charged: %d %s", r.Code, r.Body)
			}
			got := chargeOf(t, c, autopay, held.ID)
			if got["status"] != "paid" || got["attention_code"] != code {
				t.Fatalf("charge after already_charged: status %v, attention_code %v", got["status"], got["attention_code"])
			}
			if !strings.Contains(got["attention"].(string), "already ran") {
				t.Fatalf("attention doesn't say the schedule ran: %v", got["attention"])
			}
			c.PollAutopay()
			if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
				t.Fatalf("schedule_invoice calls after already_charged: %d, before %d", n, schedules)
			}

			cancels := len(scheduleCalls(pp, "cancel_scheduled"))
			c.Attorney.Must(http.StatusOK, "POST", checked, nil)
			if got := chargeOf(t, c, autopay, held.ID); got["status"] != "paid" || got["attention_code"] != nil {
				t.Fatalf("charge after the second check: %v", got)
			}
			if n := len(scheduleCalls(pp, "cancel_scheduled")); n != cancels {
				t.Fatalf("the second check sent another cancel: %d, before %d", n, cancels)
			}
			c.PollAutopay()
			if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
				t.Fatalf("schedule_invoice calls after the second check: %d, before %d", n, schedules)
			}
			if got := autopayCharge(t, c, autopay, invoice); got == nil || got["id"] != charge {
				t.Fatalf("the invoice got another charge: %v", got)
			}
			c.Client.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)
		})
	}
}
