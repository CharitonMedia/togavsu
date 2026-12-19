package billing

import (
	"strings"
	"testing"
)

// An invoice whose first email was never confirmed stays sent with autopay held.
// The page has to say so and offer staff who can send invoices a way to finish
// delivery, or the invoice looks sent and autopay never schedules.
func TestInvoicePageOffersDeliveryRecoveryWhileAutopayWaits(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Pending delivery", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 10, nil)
	inv := f.sent(m.ID)
	var row Invoice
	if err := f.st.Get(f.ctx, kindInvoice, string(inv.ID), &row); err != nil {
		t.Fatal(err)
	}
	path := "/billing/invoices/" + string(inv.ID)
	notice := "autopay won't charge it yet"
	if _, body := a.page(f.attorney, path); strings.Contains(body, notice) || strings.Contains(body, `value="email"`) {
		t.Fatal("a confirmed invoice must not show delivery recovery")
	}
	row.AutopayDeliveryPending = true
	if err := f.st.Put(f.ctx, kindInvoice, string(inv.ID), row); err != nil {
		t.Fatal(err)
	}
	_, body := a.page(f.attorney, path)
	if !strings.Contains(body, notice) {
		t.Fatalf("pending delivery notice is missing:\n%s", body)
	}
	for _, deliver := range []string{`value="email"`, `value="file"`} {
		if !strings.Contains(body, deliver) {
			t.Fatalf("attorney must be offered %s while delivery is pending", deliver)
		}
	}
	_, body = a.page(f.staff, path)
	if !strings.Contains(body, notice) {
		t.Fatal("staff must see that delivery is pending")
	}
	for _, deliver := range []string{`action="` + path + `/send"`} {
		if !strings.Contains(body, deliver) {
			t.Fatal("staff send invoices the same as attorneys, so they get the send forms")
		}
	}
}
