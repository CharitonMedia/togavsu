package billing

import (
	"strings"
	"testing"
)

func TestClientRefusedStaffBillingScreens(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, contact := f.matter("A07 billing matter", "hourly", 0, 0)
	cl := f.clientUser(contact)
	a.who[cl.UserID] = cl
	f.logTime(f.attorney, m.ID, "2026-06-01", 10, nil)
	inv := f.sent(m.ID)

	for _, path := range []string{"/billing", "/billing/invoices", "/billing/time", "/billing/payments"} {
		code, body := a.page(cl, path)
		if code != 404 {
			t.Errorf("client GET %s: %d %s", path, code, body)
		}
		if strings.Contains(body, inv.Number) || strings.Contains(body, "Invoices") {
			t.Errorf("client GET %s leaked staff billing content", path)
		}
		if code, _ := a.page(f.staff, path); code != 200 {
			t.Errorf("staff GET %s: %d", path, code)
		}
		if code, _ := a.page(f.admin, path); code != 200 {
			t.Errorf("admin GET %s: %d", path, code)
		}
		if code, _ := a.page(f.accountant, path); code != 200 {
			t.Errorf("accountant GET %s: %d", path, code)
		}
	}

	code, page := a.page(cl, "/billing/invoices/"+string(inv.ID))
	if code != 200 || !strings.Contains(page, inv.Number) {
		t.Fatalf("client invoice page: %d %s", code, page)
	}
	if strings.Contains(page, "Edit history") || strings.Contains(page, "Void this invoice") {
		t.Fatal("client invoice page showed staff controls")
	}
	if _, err := f.svc.Invoice(f.ctx, cl, inv.ID); err != nil {
		t.Fatalf("client invoice read: %v", err)
	}
}
