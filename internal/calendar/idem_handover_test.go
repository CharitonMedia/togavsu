package calendar

import (
	"net/http"
	"strings"
	"testing"
)

// A stored response found by its route and Idempotency-Key can be moved to another
// person: that person's identical request then gets the first event back, a changed body
// conflicts, and the first person's repeat meets the mark left in its place.
func TestIdemHandoverMovesAStoredResponse(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	m := f.matter("Open case")
	const path = "/api/v1/calendar-events"
	body := `{"title":"Status conference","kind":"client_meeting","starts_at":"2026-11-18T15:00:00Z","ends_at":"2026-11-18T16:00:00Z","matter_id":"` + string(m.ID) + `"}`
	key := map[string]string{"Idempotency-Key": "handover|k1"}
	status, first := send(t, srv.URL, f.staff, http.MethodPost, path, body, key)
	if status != http.StatusCreated {
		t.Fatalf("create: %d %s", status, first)
	}
	// Another key that ends the same way is not this request.
	if status, out := send(t, srv.URL, f.staff, http.MethodPost, path, strings.Replace(body, "Status", "Other", 1), map[string]string{"Idempotency-Key": "x|handover|k1"}); status != http.StatusCreated {
		t.Fatalf("second event: %d %s", status, out)
	}

	unlock := f.svc.IdemLock()
	holders, err := f.svc.IdemHolders(f.ctx, http.MethodPost, path, "handover|k1")
	if err != nil || len(holders) != 1 || holders[0].User != f.staff.UserID || holders[0].Module != "" {
		unlock()
		t.Fatalf("holders: %+v %v", holders, err)
	}
	held := holders[0]
	if held.Scope != IdemScope(f.staff.UserID, f.staff.TokenID, "", http.MethodPost, path, "handover|k1") {
		unlock()
		t.Fatalf("scope %q", held.Scope)
	}
	mark := IdemRecord{Hash: "handed-over", Status: http.StatusConflict, Body: []byte(`{"code":"idempotency_conflict"}`)}
	for _, err := range []error{
		f.svc.IdemDelete(f.ctx, held.Scope),
		f.svc.IdemSet(f.ctx, IdemScope(f.attorney.UserID, f.attorney.TokenID, "", http.MethodPost, path, "handover|k1"), held.Rec),
		f.svc.IdemSet(f.ctx, held.Scope, mark),
	} {
		if err != nil {
			unlock()
			t.Fatal(err)
		}
	}
	unlock()

	if status, out := send(t, srv.URL, f.attorney, http.MethodPost, path, body, key); status != http.StatusCreated || out != first {
		t.Fatalf("the new person's repeat: %d %s, want %s", status, out, first)
	}
	if status, out := send(t, srv.URL, f.attorney, http.MethodPost, path, strings.Replace(body, "Status", "Changed", 1), key); status != http.StatusConflict {
		t.Fatalf("the new person's changed body: %d %s", status, out)
	}
	if status, out := send(t, srv.URL, f.staff, http.MethodPost, path, body, key); status != http.StatusConflict {
		t.Fatalf("the first person's repeat: %d %s", status, out)
	}
	if rows, _ := f.store.Events(f.ctx); len(rows) != 2 {
		t.Fatalf("%d events, want the two first requests", len(rows))
	}
	holders, err = f.svc.IdemHolders(f.ctx, http.MethodPost, path, "handover|k1")
	if err != nil || len(holders) != 2 {
		t.Fatalf("holders after the move: %+v %v", holders, err)
	}
}

// A caller acting through a module is named without its token, so the module's next
// token finds the same stored response. Any other caller is still named with its token.
func TestIdemScopeLeavesOutAModulesToken(t *testing.T) {
	const path = "/api/v1/calendar-events"
	if got := IdemScope("u1", "tok-1", "intake", http.MethodPost, path, "k"); got != IdemScope("u1", "tok-2", "intake", http.MethodPost, path, "k") || got != "u1||intake|POST "+path+"|k" {
		t.Errorf("a module's token is in the scope: %q", got)
	}
	if got := IdemScope("u1", "tok-1", "", http.MethodPost, path, "k"); got != "u1|tok-1||POST "+path+"|k" {
		t.Errorf("a person's own token is not in the scope: %q", got)
	}
}
