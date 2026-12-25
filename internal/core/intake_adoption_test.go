package core

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Each route an intake's staff workflow sends with an Idempotency-Key maps to the one
// store that keeps its answer.
func TestAdoptIntakeRoutes(t *testing.T) {
	for _, c := range []struct{ method, path, op string }{
		{"POST", "/api/v1/events", "createEvent"},
		{"POST", "/api/v1/client-access", grantClientAccessOperation},
		{"POST", "/api/v1/operating/pay", "chargeOperatingFee"},
		{"POST", "/api/v1/operating/payments/p1/attach", "attachOperatingIntakePayment:p1"},
		{"GET", "/api/v1/events", ""},
		{"POST", "/api/v1/operating/payments//attach", ""},
		{"POST", "/api/v1/operating/payments/p1/x/attach", ""},
		{"POST", "/api/v1/contacts", ""},
	} {
		if got := coreIdemOperation(c.method, c.path); got != c.op {
			t.Errorf("coreIdemOperation(%s %s) = %q, want %q", c.method, c.path, got, c.op)
		}
	}
	for path, want := range map[string]bool{
		"/api/v1/calendar-events":       true,
		"/api/v1/calendar-events/e1":    true,
		"/api/v1/calendar-eventsx":      false,
		"/api/v1/payments":              false,
		"/api/v1/calendar-events/e1/x":  true,
		"/api/v1/matters/calendar-evts": false,
	} {
		if got := calendarIdemRoute(path); got != want {
			t.Errorf("calendarIdemRoute(%s) = %v", path, got)
		}
	}
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/api/v1/payments", true},
		{"POST", "/api/v1/payments/processor-initializations", true},
		{"PATCH", "/api/v1/payments", false},
		{"POST", "/api/v1/payments/p1/refund", false},
	} {
		if got := billingIdemRoute(c.method, c.path); got != c.want {
			t.Errorf("billingIdemRoute(%s %s) = %v", c.method, c.path, got)
		}
	}
}

// One saved request moves when the first person holds it, counts as adopted when the new
// person already does, and refuses the call when both do.
func TestAdoptIntakePlan(t *testing.T) {
	for _, c := range []struct {
		src, dst bool
		want     handoverPlan
		refused  bool
	}{
		{true, false, planMove, false},
		{false, true, planAlready, false},
		{false, false, planNone, false},
		{true, true, planNone, true},
	} {
		got, err := planHandover(c.src, c.dst)
		if got != c.want || (err != nil) != c.refused {
			t.Errorf("planHandover(%v, %v) = %v, %v", c.src, c.dst, got, err)
		}
	}
	if user, module, ok := idemActorParts("u1|intake|tok"); !ok || user != "u1" || module != "intake" {
		t.Errorf("idemActorParts read %q %q %v", user, module, ok)
	}
	for _, actor := range []string{"", "u1", "u1|intake"} {
		if _, _, ok := idemActorParts(actor); ok {
			t.Errorf("idemActorParts(%q) read a person, a module and a token", actor)
		}
	}
	contacts, matters := answerRecords([]byte(`{"id":"x","contact_id":"c1","matter_id":"m1"}`))
	if len(contacts) != 1 || contacts[0] != "c1" || len(matters) != 1 || matters[0] != "m1" {
		t.Errorf("answerRecords read %v %v", contacts, matters)
	}
	if contacts, matters := answerRecords([]byte(`[1]`)); contacts != nil || matters != nil {
		t.Errorf("answerRecords read %v %v from a list", contacts, matters)
	}
}

// A card charge's reservation counts as a request still running while it is young. A
// stored outcome, and an old reservation, do not.
func TestAdoptIntakeChargeRunning(t *testing.T) {
	now := time.Now().UTC()
	row := func(res chargeResponse, age time.Duration) coreIdemRow {
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		return coreIdemRow{response: string(raw), at: domain.UnixMicroUTC(now.Add(-age))}
	}
	reservation := chargeResponse{ContentType: "application/json", Data: `{"code":"payment_outcome_unknown"}`, Attempt: "a1"}
	outcome := chargeResponse{ContentType: "application/json", Data: `{"id":"p1"}`}
	if !chargeRunning(row(reservation, time.Second), now) {
		t.Error("a reservation a second old does not count as running")
	}
	if chargeRunning(row(reservation, domain.IntakeAdoptionChargeWait+time.Second), now) {
		t.Error("a reservation past the wait still counts as running")
	}
	if chargeRunning(row(outcome, time.Second), now) {
		t.Error("a stored outcome counts as running")
	}
	if chargeRunning(coreIdemRow{response: `{"id":"e1","action":"x.y"}`, at: domain.UnixMicroUTC(now)}, now) {
		t.Error("another route's answer counts as a running charge")
	}
}

// A caller acting through a module is named without its token, so the module's next
// token finds the same saved answers. Any other caller is still named with its token.
func TestIdempotencyActorLeavesOutAModulesToken(t *testing.T) {
	through := func(token domain.ID) domain.Principal {
		return domain.Principal{UserID: "u1", ModuleID: "intake", TokenID: token}
	}
	if a, b := idempotencyActor(through("tok-1")), idempotencyActor(through("tok-2")); a != b || a != "u1|intake|" {
		t.Errorf("a module's two tokens name %q and %q, want u1|intake| for both", a, b)
	}
	if user, module, ok := idemActorParts(idempotencyActor(through("tok-1"))); !ok || user != "u1" || module != "intake" {
		t.Errorf("idemActorParts read %q %q %v", user, module, ok)
	}
	if got := idempotencyActor(domain.Principal{UserID: "u1", TokenID: "tok-1"}); got != "u1||tok-1" {
		t.Errorf("a person's own token names %q, want u1||tok-1", got)
	}
	if got := idempotencyActor(domain.Principal{UserID: "u1"}); got != "u1||" {
		t.Errorf("a person's session names %q, want u1||", got)
	}
}
