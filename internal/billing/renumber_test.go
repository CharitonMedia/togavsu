package billing

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A number a client may hold never changes; one that has never gone out can, for an admin.
func TestRenumberUnsentInvoice(t *testing.T) {
	f := newFx(t)
	draft := func(name string) Invoice {
		t.Helper()
		m, _ := f.matter(name, "hourly", 0, 0)
		f.logTime(f.attorney, m.ID, "2026-06-01", 10, nil)
		rows, err := f.svc.DraftInvoices(f.ctx, f.staff, DraftRequest{MatterID: m.ID})
		if err != nil {
			t.Fatal(err)
		}
		return rows[0]
	}
	a, b := draft("First"), draft("Second")
	to := func(n string) InvoicePatch { return InvoicePatch{Number: &n} }

	wantCode(t, mustErr(f.svc.UpdateInvoice(f.ctx, f.attorney, a.ID, to("900001"))), domain.CodeForbidden)
	wantCode(t, mustErr(f.svc.UpdateInvoice(f.ctx, f.admin, a.ID, to(" "))), domain.CodeValidation)
	wantCode(t, mustErr(f.svc.UpdateInvoice(f.ctx, f.admin, a.ID, to(b.Number))), domain.CodeValidation)

	got, err := f.svc.UpdateInvoice(f.ctx, f.admin, a.ID, to("900001"))
	if err != nil || got.Number != "900001" || got.TotalCents != a.TotalCents || len(got.Lines) != len(a.Lines) || got.Status != StatusDraft {
		t.Fatalf("renumbered draft: %v %+v", err, got)
	}
	hist, err := f.svc.History(f.ctx, f.admin, "invoice", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, h := range hist {
		seen = seen || h.OldValue == a.Number && h.NewValue == "900001"
	}
	if !seen {
		t.Fatalf("the history doesn't show the old and new number: %+v", hist)
	}

	// The number it gave up is free, and a voided draft can give its number up too.
	if got, err = f.svc.UpdateInvoice(f.ctx, f.admin, b.ID, to(a.Number)); err != nil || got.Number != a.Number {
		t.Fatalf("freed number: %v %+v", err, got)
	}
	if _, err := f.svc.VoidInvoice(f.ctx, f.attorney, b.ID, "not needed"); err != nil {
		t.Fatal(err)
	}
	both := to("900002")
	both.InternalNotes = strPtr("no")
	wantCode(t, mustErr(f.svc.UpdateInvoice(f.ctx, f.admin, b.ID, both)), domain.CodeConflict)
	if got, err = f.svc.UpdateInvoice(f.ctx, f.admin, b.ID, to("900002")); err != nil || got.Number != "900002" || got.Status != StatusVoid {
		t.Fatalf("voided before it was sent: %v %+v", err, got)
	}

	m, _ := f.matter("Sent", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 10, nil)
	sent := f.sent(m.ID)
	wantCode(t, mustErr(f.svc.UpdateInvoice(f.ctx, f.admin, sent.ID, to("900003"))), domain.CodeConflict)
	if _, err := f.svc.VoidInvoice(f.ctx, f.attorney, sent.ID, "sent in error"); err != nil {
		t.Fatal(err)
	}
	wantCode(t, mustErr(f.svc.UpdateInvoice(f.ctx, f.admin, sent.ID, to("900003"))), domain.CodeConflict)
}
