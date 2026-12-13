package modulekit_test

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// TestCU302EventNames: the kit names every CORE-41 event, and ParseEvent reads the ids and
// amount an invoices.* body carries.
func TestCU302EventNames(t *testing.T) {
	names := append([]string{modulekit.EventInvoicesSent, modulekit.EventInvoicesDueSoon, modulekit.EventCalendarCreated,
		modulekit.EventCalendarUpdated, modulekit.EventCalendarDeleted}, modulekit.PaymentsEvents()...)
	want := []string{"invoices.sent", "invoices.due_soon", "calendar.event_created", "calendar.event_updated", "calendar.event_deleted",
		"payments.plan_offered", "payments.plan_activated", "payments.plan_occurrence_paid", "payments.plan_occurrence_failed",
		"payments.plan_completed", "payments.plan_cancelled", "payments.autopay_scheduled", "payments.autopay_failed"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("event names %v", names)
	}
	list := modulekit.PaymentsEvents()
	list[0] = "changed"
	if modulekit.PaymentsEvents()[0] != "payments.plan_offered" {
		t.Fatal("PaymentsEvents hands out the shared list")
	}
	ev, err := modulekit.ParseEvent([]byte(`{"id":"e1","action":"invoices.due_soon","record_type":"invoice","record_id":"i1","matter_id":"m1","invoice_id":"i1","amount_cents":125000}`))
	if err != nil || ev.Action != modulekit.EventInvoicesDueSoon || ev.InvoiceID != "i1" || ev.AmountCents == nil || *ev.AmountCents != 125000 {
		t.Fatalf("ParseEvent: %+v %v", ev, err)
	}
	if modulekit.InvoicesDueSoonDays != 14 {
		t.Fatalf("due soon window %d", modulekit.InvoicesDueSoonDays)
	}
}

// TestCU303PortalLinkPath: the kit's path escapes the id and names the kind.
func TestCU303PortalLinkPath(t *testing.T) {
	if got := modulekit.PortalLinkPath(modulekit.PortalLinkPaymentMethod, "a b&c"); got != "/api/v1/portal/links?id=a+b%26c&kind=payment_method" {
		t.Fatalf("PortalLinkPath %q", got)
	}
}
