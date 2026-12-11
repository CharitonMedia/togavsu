package core

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// A replayed charge receipt names its payment, not its matter in plain view. The
// payment resolves to its matter, so staff walled out after the charge gets not_found
// and no receipt, while an admin off the wall still gets the saved receipt. Neither
// replay charges the card again.
func TestOperatingChargeReplayRechecksTheWall(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Synthetic walled charge", "walled-charge@example.test", nil)
	body := map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "matter_id": matter, "contact_id": contact}
	first := map[string]resp{}
	for key, c := range map[string]*client{"wall-staff": f.staff, "wall-admin": f.admin} {
		r := c.do("POST", "/api/v1/operating/pay", body, "Idempotency-Key", key)
		if r.code != http.StatusOK || !strings.Contains(r.body, "payment_id") {
			t.Fatalf("%s: %d %s", key, r.code, r.body)
		}
		first[key] = r
	}
	calls := g.ChargeCalls
	f.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+matter+"/wall", map[string]any{"user_ids": []string{f.attyID}})
	if r := f.staff.do("POST", "/api/v1/operating/pay", body, "Idempotency-Key", "wall-staff"); r.code != http.StatusNotFound || strings.Contains(r.body, "payment_id") {
		t.Fatalf("staff walled out after the charge: %d %s", r.code, r.body)
	}
	if r := f.admin.do("POST", "/api/v1/operating/pay", body, "Idempotency-Key", "wall-admin"); r.code != http.StatusOK || r.body != first["wall-admin"].body {
		t.Fatalf("admin off the wall: %d %s", r.code, r.body)
	}
	if g.ChargeCalls != calls {
		t.Fatalf("a replay charged again: %d -> %d", calls, g.ChargeCalls)
	}
}

// A calendar event moved onto a walled matter after it was made is judged by the matter
// it sits on now: staff walled out of the new matter gets not_found on a replay of the
// create, and an admin off the wall gets the saved answer.
func TestCalendarReplayFollowsAMovedEvent(t *testing.T) {
	f := newFin(t)
	open, _ := f.matter("Synthetic open matter", "", nil)
	walled, _ := f.matter("Synthetic walled matter", "", nil)
	start := time.Now().Add(72 * time.Hour).UTC()
	body := map[string]any{"title": "Synthetic moved hearing", "kind": "court_date", "starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339), "matter_id": open}
	first := map[string]resp{}
	for key, c := range map[string]*client{"move-staff": f.staff, "move-admin": f.admin} {
		r := c.do("POST", "/api/v1/calendar-events", body, "Idempotency-Key", key)
		if r.code != http.StatusCreated {
			t.Fatalf("%s: %d %s", key, r.code, r.body)
		}
		first[key] = r
		f.admin.must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+str(t, r.json, "id"), map[string]any{"matter_id": walled})
	}
	f.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+walled+"/wall", map[string]any{"user_ids": []string{f.attyID}})
	if r := f.staff.do("POST", "/api/v1/calendar-events", body, "Idempotency-Key", "move-staff"); r.code != http.StatusNotFound || strings.Contains(r.body, "Synthetic moved hearing") {
		t.Fatalf("staff walled out of the event's new matter: %d %s", r.code, r.body)
	}
	if r := f.admin.do("POST", "/api/v1/calendar-events", body, "Idempotency-Key", "move-admin"); r.code != http.StatusCreated || str(t, r.json, "id") != str(t, first["move-admin"].json, "id") {
		t.Fatalf("admin off the wall: %d %s", r.code, r.body)
	}
}
