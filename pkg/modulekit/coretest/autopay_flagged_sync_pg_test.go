package coretest_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// flaggedLiveCharge sets up a module charge flagged code (occurrence_mismatch or
// transaction_conflict) whose schedule is still live at the module, and returns the core,
// the module, the autopay, the flagged charge's invoice, its schedule at the module and
// the charge's id. A mismatch is a failed occurrence on another date, so no money is set
// aside for it; a conflict is a paid occurrence with a transaction another charge on the
// matter already holds.
func flaggedLiveCharge(t *testing.T, code string) (*coretest.Core, *coretest.PlanProcessor, string, string, coretest.ScheduledInvoice, string) {
	t.Helper()
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-flagged-sync-"+code)
	var invoice string
	var held coretest.ScheduledInvoice
	switch code {
	case "occurrence_mismatch":
		invoice, _ = sendModuleInvoice(t, c, 10)
		list := pp.ScheduledInvoices()
		held = list[len(list)-1]
		day, err := time.Parse(time.DateOnly, held.ScheduledFor)
		if err != nil {
			t.Fatal(err)
		}
		autopayPush(t, pp, http.StatusNoContent, false, autopay, invoice, held.ID, day.AddDate(0, 0, 2).Format(time.DateOnly), "", held.AmountCents)
	case "transaction_conflict":
		inv1, _ := sendModuleInvoice(t, c, 10)
		invoice, _ = sendModuleInvoice(t, c, 6)
		list := pp.ScheduledInvoices()
		held1 := list[len(list)-2]
		held = list[len(list)-1]
		if held1.InvoiceID != inv1 {
			t.Fatalf("schedules: %+v", list)
		}
		autopayPush(t, pp, http.StatusNoContent, true, autopay, inv1, held1.ID, held1.ScheduledFor, "synthetic-flagged-sync-tx", held1.AmountCents)
		autopayPush(t, pp, http.StatusNoContent, true, autopay, invoice, held.ID, held.ScheduledFor, "synthetic-flagged-sync-tx", held.AmountCents)
	default:
		t.Fatalf("unknown flag %s", code)
	}
	if held.InvoiceID != invoice {
		t.Fatalf("schedule %+v isn't for invoice %s", held, invoice)
	}
	ch := chargeOf(t, c, autopay, held.ID)
	if ch["status"] != "scheduled" || ch["attention_code"] != code {
		t.Fatalf("charge before the invoice changes: %v", ch)
	}
	return c, pp, autopay, invoice, held, ch["id"].(string)
}

// TestAutopayModuleFlaggedChargeFollowsTheInvoice: a module charge flagged
// occurrence_mismatch or transaction_conflict is still scheduled at the module. When its
// invoice is paid in full, voided or written down before the due date, the sync must
// still have the module cancel that schedule (cancel_scheduled), so the module holds no
// live schedule for it. The charge keeps its flag, and nothing new is scheduled for the
// invoice until staff mark it checked. While the module doesn't answer the cancel, the
// invoice's saved sync work stays, and the minute tick sends the cancel again.
func TestAutopayModuleFlaggedChargeFollowsTheInvoice(t *testing.T) {
	for _, code := range []string{"occurrence_mismatch", "transaction_conflict"} {
		for _, change := range []string{"paid", "voided", "written_down"} {
			t.Run(code+"/"+change, func(t *testing.T) {
				c, pp, autopay, invoice, held, charge := flaggedLiveCharge(t, code)
				cancelsOf := func() int {
					n := 0
					for _, call := range scheduleCalls(pp, "cancel_scheduled") {
						if call.Input["scheduled_id"] == held.ID {
							n++
						}
					}
					return n
				}
				statusAt := func() string {
					for _, si := range pp.ScheduledInvoices() {
						if si.ID == held.ID {
							return si.Status
						}
					}
					return ""
				}
				syncRows := func() int {
					return c.Count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id = $1`, invoice)
				}
				schedules := len(scheduleCalls(pp, "schedule_invoice"))
				cancels := cancelsOf()
				balance := int64(c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invoice, nil).JSON["balance_due_cents"].(float64))

				// A voided invoice's cancel first gets no answer: the work stays saved and the
				// tick sends it again.
				down := change == "voided"
				if down {
					pp.SetUnavailable("cancel_scheduled", true)
				}
				switch change {
				case "paid":
					c.Admin.Must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": c.ClientContact, "matter_id": c.Open, "amount_cents": balance,
						"destination": "operating", "method": "check", "invoice_id": invoice})
				case "voided":
					c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/void", map[string]any{"reason": "Synthetic mistake"})
				case "written_down":
					c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
				}
				if cancelsOf() <= cancels {
					t.Fatalf("the module got no cancel_scheduled for the flagged charge after the invoice was %s", change)
				}
				if down {
					if statusAt() != "scheduled" {
						t.Fatalf("module schedule while the cancel got no answer: %q", statusAt())
					}
					if n := syncRows(); n != 1 {
						t.Fatalf("saved sync work while the cancel got no answer: %d rows", n)
					}
					if got := chargeOf(t, c, autopay, held.ID); got["status"] != "scheduled" || got["attention_code"] != code {
						t.Fatalf("charge while the cancel got no answer: %v", got)
					}
					pp.SetUnavailable("cancel_scheduled", false)
					before := cancelsOf()
					c.PollAutopay()
					if cancelsOf() <= before {
						t.Fatal("the tick didn't send the waiting cancel again")
					}
				}
				if s := statusAt(); s != "cancelled" {
					t.Fatalf("the module still holds the flagged schedule: %q", s)
				}
				if n := syncRows(); n != 0 {
					t.Fatalf("saved sync work after a confirmed cancel: %d rows", n)
				}
				if got := chargeOf(t, c, autopay, held.ID); got["status"] != "cancelled" || got["attention_code"] != code {
					t.Fatalf("flagged charge after its invoice was %s: %v", change, got)
				}
				c.PollAutopay()
				if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
					t.Fatalf("schedule_invoice calls before the check: %d, before %d", n, schedules)
				}
				if got := autopayCharge(t, c, autopay, invoice); got == nil || got["id"] != charge {
					t.Fatalf("the invoice got another charge before the check: %v", got)
				}

				// The check clears the flag and sends no second cancel. Only an invoice still
				// open with a balance is scheduled again then, for its new balance.
				cancels = cancelsOf()
				c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+charge+"/checked", nil)
				if got := chargeOf(t, c, autopay, held.ID); got["status"] != "cancelled" || got["attention_code"] != nil {
					t.Fatalf("flagged charge after the check: %v", got)
				}
				if n := cancelsOf(); n != cancels {
					t.Fatalf("the check sent another cancel: %d, before %d", n, cancels)
				}
				got := autopayCharge(t, c, autopay, invoice)
				if change != "written_down" {
					if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
						t.Fatalf("a %s invoice was scheduled after the check: %d calls, before %d", change, n, schedules)
					}
					return
				}
				if got == nil || got["id"] == charge || got["status"] != "scheduled" || int64(got["amount_cents"].(float64)) != balance-100 {
					t.Fatalf("the written-down invoice wasn't scheduled anew after the check: %v", got)
				}
			})
		}
	}
}
