package billing

import (
	"bytes"
	"testing"
)

// A payment's saved request moved to another person is that person's to repeat: the same
// body returns the first payment and records nothing, a changed body conflicts, and the
// first person's repeat meets the mark left in its place. One payment exists throughout.
func TestIdemHandoverMovesASavedPayment(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, client := f.matter("Handover", "hourly", 0, 0)
	const path = "/api/v1/payments"
	body := map[string]any{"contact_id": client, "matter_id": m.ID, "amount_cents": 15000, "destination": "operating", "method": "check"}
	code, first, _ := a.do(f.staff, "POST", path, body, "Idempotency-Key", "handover-1:pay")
	if code != 201 {
		t.Fatalf("payment %d %s", code, first)
	}
	src := IdemID(f.staff.UserID, f.staff.TokenID, f.staff.ModuleID, "POST", path, "handover-1:pay")
	dst := IdemID(f.staff2.UserID, f.staff2.TokenID, f.staff2.ModuleID, "POST", path, "handover-1:pay")
	held, err := f.svc.IdemTake(f.ctx, src)
	if err != nil || !held.Found || held.HandedOver || !bytes.Equal(bytes.TrimSpace(held.Answer), bytes.TrimSpace(first)) {
		t.Fatalf("the first person's saved request: %+v %v", held, err)
	}
	if got, err := f.svc.IdemTake(f.ctx, dst); err != nil || got.Found || got.HandedOver {
		t.Fatalf("the new person already holds one: %+v %v", got, err)
	}
	if err := f.svc.IdemMove(f.ctx, dst, held); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.IdemMark(f.ctx, src); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.IdemTake(f.ctx, src); err != nil || got.Found || !got.HandedOver {
		t.Fatalf("the mark: %+v %v", got, err)
	}

	code, again, hdr := a.do(f.staff2, "POST", path, body, "Idempotency-Key", "handover-1:pay")
	if code != 201 || !bytes.Equal(bytes.TrimSpace(again), bytes.TrimSpace(first)) || hdr.Get("Idempotent-Replay") != "true" {
		t.Fatalf("the new person's repeat: %d %s, want %s", code, again, first)
	}
	changed := map[string]any{"contact_id": client, "matter_id": m.ID, "amount_cents": 15001, "destination": "operating", "method": "check"}
	if code, out, _ := a.do(f.staff2, "POST", path, changed, "Idempotency-Key", "handover-1:pay"); code != 409 || !bytes.Contains(out, []byte("idempotency_conflict")) {
		t.Fatalf("the new person's changed body: %d %s", code, out)
	}
	if code, out, _ := a.do(f.staff, "POST", path, body, "Idempotency-Key", "handover-1:pay"); code != 409 || !bytes.Contains(out, []byte("idempotency_conflict")) {
		t.Fatalf("the first person's repeat: %d %s", code, out)
	}
	if rows, err := f.svc.Payments(f.ctx, f.staff, PaymentFilter{}); err != nil || len(rows) != 1 {
		t.Fatalf("%d payments, want 1: %v", len(rows), err)
	}

	// Clearing the mark frees the key for a first send.
	if err := f.svc.IdemClear(f.ctx, src); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.IdemTake(f.ctx, src); err != nil || got.Found || got.HandedOver {
		t.Fatalf("after clearing: %+v %v", got, err)
	}
}

// A caller acting through a module is named by the module, so the module's next token
// finds the same saved request. Any other caller is still named by its token.
func TestIdemIDLeavesOutAModulesToken(t *testing.T) {
	const path = "/api/v1/payments"
	if IdemID("u1", "tok-1", "intake", "POST", path, "k") != IdemID("u1", "tok-2", "intake", "POST", path, "k") {
		t.Error("a module's two tokens name two saved requests")
	}
	if IdemID("u1", "tok-1", "intake", "POST", path, "k") == IdemID("u1", "tok-1", "other", "POST", path, "k") {
		t.Error("two modules name one saved request")
	}
	if IdemID("u1", "tok-1", "intake", "POST", path, "k") == IdemID("u2", "tok-1", "intake", "POST", path, "k") {
		t.Error("two people name one saved request")
	}
	if IdemID("u1", "tok-1", "", "POST", path, "k") == IdemID("u1", "tok-2", "", "POST", path, "k") {
		t.Error("a person's two tokens name one saved request")
	}
	if IdemID("u1", "tok-1", "", "POST", path, "k") == IdemID("u1", "tok-1", "intake", "POST", path, "k") {
		t.Error("a person's own token and a module name one saved request")
	}
}
