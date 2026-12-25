package core

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// operatingPayPath is the card charge for a consultation fee.
const operatingPayPath = "/api/v1/operating/pay"

// lawPaySettings turns the consultation fee on with a synthetic LawPay account.
func lawPaySettings(x *ext) {
	x.t.Helper()
	for k, v := range map[string]string{
		"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "17500", "lawpay.emergency_fee_cents": "50000",
		"lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "synthetic-op",
	} {
		x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
}

// heldLawPay is the LawPay stand-in with a first charge that waits for release.
type heldLawPay struct {
	*fake.LawPay
	entered, release chan struct{}
}

func (h *heldLawPay) Charge(ctx context.Context, r adapters.ChargeRequest) (adapters.Transaction, error) {
	select {
	case h.entered <- struct{}{}:
		<-h.release
	default:
	}
	return h.LawPay.Charge(ctx, r)
}

// TestModuleTokenReissueKeepsSavedRequests: a module gets a new token when it is turned
// off and on again. A payment, a calendar event, a timeline event and a card charge sent
// through the module before that are each repeated after it, with the same
// Idempotency-Key. Each repeat answers the first record and makes no second one, and the
// card is charged once.
func TestModuleTokenReissueKeepsSavedRequests(t *testing.T) {
	g := fake.NewLawPay()
	x := newExt(t, func(c *Config) {
		c.LawPayGateway = func(string, string) adapters.LawPay { return g }
	})
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	// The sample module under its own id: its help pages name that id, and turning a
	// module on again checks them.
	desk := installDesk(t, x, "matter-clock", true)
	lawPaySettings(x)
	matter, contact := x.matter("Reissue Estate", "reissue@client.example", nil)
	staffTok := deskViewer(t, x, x.staff, "matter-clock")
	send := func(tok, path string, body any, key string) resp {
		t.Helper()
		return desk.do("POST", path, body, modules.ContextHeader, tok, "Idempotency-Key", key)
	}
	starts := time.Now().Add(72 * time.Hour).UTC()
	kinds := []adoptKind{
		{name: "payment", path: "/api/v1/payments", id: "id", count: `SELECT count(*) FROM core.payments`,
			body: map[string]any{"contact_id": contact, "matter_id": matter, "amount_cents": 15000, "destination": "operating", "method": "check"}},
		{name: "event", path: "/api/v1/calendar-events", id: "id", count: `SELECT count(*) FROM core.calendar_events`,
			body: map[string]any{"title": "Sample consult", "kind": "client_meeting", "starts_at": starts.Format(time.RFC3339), "ends_at": starts.Add(time.Hour).Format(time.RFC3339), "matter_id": matter}},
		{name: "timeline", path: "/api/v1/events", id: "id", count: `SELECT count(*) FROM core.events WHERE action = 'matter-clock.call_taken'`,
			body: map[string]any{"action": "matter-clock.call_taken", "record_type": "matter", "record_id": matter, "matter_id": matter, "summary": "Intake call taken", "client_visible": false}},
		{name: "charge", path: operatingPayPath, id: "payment_id", count: `SELECT count(*) FROM core.billing_records WHERE kind = 'operating_payment'`,
			body: map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "intake_reference": "reissue-1"}},
	}
	ok := func(code int) bool { return code == http.StatusOK || code == http.StatusCreated }
	first := map[string]resp{}
	for _, k := range kinds {
		before := x.count(k.count)
		r := send(staffTok, k.path, k.body, k.key())
		if id, _ := r.json[k.id].(string); !ok(r.code) || id == "" {
			t.Fatalf("%s: the first request: %d %s", k.name, r.code, r.body)
		}
		if got := x.count(k.count); got != before+1 {
			t.Fatalf("%s: the first request made %d records, want 1", k.name, got-before)
		}
		first[k.name] = r
	}
	if g.ChargeCalls != 1 {
		t.Fatalf("the card was charged %d times, want 1", g.ChargeCalls)
	}

	// Turn the module off and on: it comes back with a new token.
	oldToken := desk.bearer
	for _, action := range []string{"disable", "enable"} {
		if _, problem := x.tabForm(x.admin, action, url.Values{"module_id": {"matter-clock"}}, nil); problem != "" {
			t.Fatalf("%s: %s", action, problem)
		}
	}
	desk.bearer = x.rt.Last("matter-clock").Secrets["togavsu_api_token"]
	if desk.bearer == "" || desk.bearer == oldToken {
		t.Fatal("the module did not get a new token")
	}
	stale := newClient(t, x.srv.URL)
	stale.bearer = oldToken
	if r := stale.do("GET", "/api/v1/matters/"+matter, nil); r.code != http.StatusUnauthorized && r.code != http.StatusForbidden {
		t.Fatalf("the old token still works: %d %s", r.code, r.body)
	}
	staffTok = deskViewer(t, x, x.staff, "matter-clock")

	for _, k := range kinds {
		before := x.count(k.count)
		r := send(staffTok, k.path, k.body, k.key())
		if r.code != first[k.name].code || r.json[k.id] != first[k.name].json[k.id] {
			t.Errorf("%s: the repeat on the new token answered %d %s, want the first answer %d %s", k.name, r.code, r.body, first[k.name].code, first[k.name].body)
		}
		if got := x.count(k.count); got != before {
			t.Errorf("%s: the repeat on the new token made %d more records", k.name, got-before)
		}
	}
	if g.ChargeCalls != 1 {
		t.Errorf("the card was charged %d times after the repeat, want 1", g.ChargeCalls)
	}
	if n := x.count(`SELECT count(*) FROM core.payments WHERE amount_cents = 15000 AND matter_id = $1`, matter); n != 1 {
		t.Errorf("%d payments of the amount on the matter, want 1", n)
	}
	if n := x.count(`SELECT count(*) FROM core.core_idempotency WHERE operation = 'chargeOperatingFee' AND idem_key = $1 AND actor = $2`, kinds[3].key(), x.staffID+"|matter-clock|"); n != 1 {
		t.Errorf("%d saved charges under the person and the module with no token, want 1", n)
	}
}

// TestAdoptIntakeWorkflowTwoAtOnce: two staff members hand the same requests to
// themselves at the same moment. Exactly one of them gets the requests, the other gets
// none, each saved answer has one holder, and there is one audit entry. It runs for a
// list of every kind of store and for a list with only a payment in it.
func TestAdoptIntakeWorkflowTwoAtOnce(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	desk := installDesk(t, x, "intake-desk", true)
	matter, contact := x.matter("Race Estate", "race@client.example", nil)
	staffTok := deskViewer(t, x, x.staff, "intake-desk")
	// Each of the two has a client of their own on the module's token.
	takers := [2]struct {
		bot *client
		tok string
	}{{newClient(t, x.srv.URL), deskViewer(t, x, x.atty, "intake-desk")}, {newClient(t, x.srv.URL), deskViewer(t, x, x.admin, "intake-desk")}}
	for i := range takers {
		takers[i].bot.bearer = desk.bearer
	}
	send := func(tok, path string, body any, key string) resp {
		t.Helper()
		return desk.do("POST", path, body, modules.ContextHeader, tok, "Idempotency-Key", key)
	}
	ok := func(code int) bool { return code == http.StatusOK || code == http.StatusCreated }
	practiceCount := func(kind string) string {
		return `SELECT count(*) FROM core.practice_records WHERE kind = '` + kind + `'`
	}
	audits := func() int { return x.count(`SELECT count(*) FROM core.audit_log WHERE entity = 'intake_workflow'`) }
	// Billing's saved answers, without the marks and the empty rows a hand-over leaves.
	billingAnswers := func() int {
		return x.count(`SELECT count(*) FROM core.billing_records WHERE kind = 'idempotency' AND body NOT LIKE '%handed-over%' AND body <> '{}'`)
	}
	const rounds = 3
	payments := 0
	for round := 0; round < rounds; round++ {
		starts := time.Now().Add(time.Duration(72+24*round) * time.Hour).UTC()
		every := []adoptKind{
			{name: "contact", path: "/api/v1/contacts", id: "id", count: practiceCount("contact"),
				body: map[string]any{"kind": "person", "given_name": "Avery", "family_name": fmt.Sprintf("Sample%d", round)}},
			{name: "timeline", path: "/api/v1/events", id: "id", count: `SELECT count(*) FROM core.events WHERE action = 'intake-desk.call_taken'`,
				body: map[string]any{"action": "intake-desk.call_taken", "record_type": "matter", "record_id": matter, "matter_id": matter, "summary": fmt.Sprintf("Intake call %d", round), "client_visible": false}},
			{name: "event", path: "/api/v1/calendar-events", id: "id", count: `SELECT count(*) FROM core.calendar_events`,
				body: map[string]any{"title": "Sample consult", "kind": "client_meeting", "starts_at": starts.Format(time.RFC3339), "ends_at": starts.Add(time.Hour).Format(time.RFC3339), "matter_id": matter}},
			{name: "payment", path: "/api/v1/payments", id: "id", count: `SELECT count(*) FROM core.payments`,
				body: map[string]any{"contact_id": contact, "matter_id": matter, "amount_cents": 15000 + round, "destination": "operating", "method": "check"}},
		}
		only := []adoptKind{
			{name: "payment", path: "/api/v1/payments", id: "id", count: `SELECT count(*) FROM core.payments`,
				body: map[string]any{"contact_id": contact, "matter_id": matter, "amount_cents": 25000 + round, "destination": "operating", "method": "check"}},
		}
		for what, list := range map[string][]adoptKind{"every kind": every, "a payment only": only} {
			what = fmt.Sprintf("round %d, %s", round, what)
			key := func(k adoptKind) string { return fmt.Sprintf("race-%d:%d:%s", round, len(list), k.name) }
			first := map[string]string{}
			requests := make([]any, 0, len(list))
			for _, k := range list {
				r := send(staffTok, k.path, k.body, key(k))
				id, _ := r.json[k.id].(string)
				if !ok(r.code) || id == "" {
					t.Fatalf("%s, %s: the first request: %d %s", what, k.name, r.code, r.body)
				}
				first[k.name] = id
				requests = append(requests, map[string]any{"method": "POST", "path": k.path, "idempotency_key": key(k)})
				if k.name == "payment" {
					payments++
				}
			}
			body := map[string]any{"original_user_id": x.staffID, "requests": requests}
			auditsBefore := audits()

			var answers [2]resp
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range takers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					answers[i] = takers[i].bot.do("POST", adoptPath, body, modules.ContextHeader, takers[i].tok)
				}()
			}
			close(start)
			wg.Wait()

			winner := -1
			for i, r := range answers {
				if r.code == http.StatusOK && int(num(t, r.json, "adopted")) == len(list) {
					if winner >= 0 {
						t.Fatalf("%s: both got the requests: %s and %s", what, answers[0].body, answers[1].body)
					}
					winner = i
				}
			}
			if winner < 0 {
				t.Fatalf("%s: neither got the requests: %d %s and %d %s", what, answers[0].code, answers[0].body, answers[1].code, answers[1].body)
			}
			loser := answers[1-winner]
			if strings.Contains(loser.body, `"status":"adopted"`) {
				t.Errorf("%s: the other person was also told a request was adopted: %s", what, loser.body)
			}
			if loser.code != http.StatusOK && loser.code != http.StatusForbidden && loser.code != http.StatusConflict {
				t.Errorf("%s: the other person got %d %s, want nothing adopted or a refusal", what, loser.code, loser.body)
			}
			if got := audits() - auditsBefore; got != 1 {
				t.Errorf("%s: %d audit entries, want 1", what, got)
			}
			// One holder for each saved answer.
			for _, k := range list {
				switch k.name {
				case "timeline":
					if n := x.count(`SELECT count(*) FROM core.core_idempotency WHERE idem_key = $1 AND request_hash <> 'handed-over'`, key(k)); n != 1 {
						t.Errorf("%s: %d people hold the timeline event's saved answer, want 1", what, n)
					}
				case "event":
					if n := x.count(`SELECT count(*) FROM core.calendar_idempotency WHERE right(idem_key, char_length($1)) = $1 AND request_hash <> 'handed-over'`, "|"+key(k)); n != 1 {
						t.Errorf("%s: %d people hold the calendar event's saved answer, want 1", what, n)
					}
				case "payment":
					if n := billingAnswers(); n != payments {
						t.Errorf("%s: billing holds %d saved answers for %d payments", what, n, payments)
					}
				}
			}
			// The one who got them repeats each and gets the first record. The first
			// person's repeat is refused. Nothing is recorded twice.
			for _, k := range list {
				before := x.count(k.count)
				r := send(takers[winner].tok, k.path, k.body, key(k))
				if id, _ := r.json[k.id].(string); !ok(r.code) || id != first[k.name] {
					t.Errorf("%s, %s: the new holder's repeat answered %d %s, want the first record %s", what, k.name, r.code, r.body, first[k.name])
				}
				if r := send(staffTok, k.path, k.body, key(k)); r.code != http.StatusConflict {
					t.Errorf("%s, %s: the first person's repeat answered %d %s, want a conflict", what, k.name, r.code, r.body)
				}
				if got := x.count(k.count); got != before {
					t.Errorf("%s, %s: the repeats made %d more records", what, k.name, got-before)
				}
			}
		}
	}
	if n := x.count(`SELECT count(*) FROM core.payments WHERE matter_id = $1`, matter); n != payments {
		t.Errorf("%d payments on the matter, want the %d first sent", n, payments)
	}
}

// TestAdoptIntakeWorkflowDuringRunningRequest: a card charge is still at the processor
// when another staff member asks for the intake. The hand-over is refused with
// request_in_progress and moves nothing, not the charge and not a finished request
// listed with it. Once the charge has finished the same call moves both, and the card is
// charged once.
func TestAdoptIntakeWorkflowDuringRunningRequest(t *testing.T) {
	g := &heldLawPay{LawPay: fake.NewLawPay(), entered: make(chan struct{}, 1), release: make(chan struct{})}
	x := newExt(t, func(c *Config) {
		c.LawPayGateway = func(string, string) adapters.LawPay { return g }
	})
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	desk := installDesk(t, x, "intake-desk", true)
	lawPaySettings(x)
	matter, _ := x.matter("Running Estate", "running@client.example", nil)
	staffTok := deskViewer(t, x, x.staff, "intake-desk")
	attyTok := deskViewer(t, x, x.atty, "intake-desk")
	send := func(bot *client, tok, path string, body any, key string) resp {
		return bot.do("POST", path, body, modules.ContextHeader, tok, "Idempotency-Key", key)
	}
	const timelineKey, chargeKey = "running-1:timeline", "running-1:charge"
	timeline := map[string]any{"action": "intake-desk.call_taken", "record_type": "matter", "record_id": matter, "matter_id": matter, "summary": "Intake call taken", "client_visible": false}
	charge := map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "intake_reference": "running-1"}
	event := send(desk, staffTok, "/api/v1/events", timeline, timelineKey)
	if event.code != http.StatusCreated {
		t.Fatalf("timeline event: %d %s", event.code, event.body)
	}

	// The first person's charge reaches the processor and waits there.
	charger := newClient(t, x.srv.URL)
	charger.bearer = desk.bearer
	charged := make(chan resp, 1)
	go func() { charged <- send(charger, staffTok, operatingPayPath, charge, chargeKey) }()
	released := false
	release := func() {
		if !released {
			released = true
			close(g.release)
		}
	}
	defer release()
	select {
	case <-g.entered:
	case r := <-charged:
		t.Fatalf("the charge answered before it reached the processor: %d %s", r.code, r.body)
	case <-time.After(time.Minute):
		t.Fatal("the charge never reached the processor")
	}

	held := func(what string) {
		t.Helper()
		if n := x.count(`SELECT count(*) FROM core.core_idempotency WHERE idem_key IN ($1, $2) AND actor = $3`, timelineKey, chargeKey, x.staffID+"|intake-desk|"); n != 2 {
			t.Errorf("%s: the first person holds %d of the two saved requests, want 2", what, n)
		}
		if n := x.count(`SELECT count(*) FROM core.core_idempotency WHERE idem_key IN ($1, $2)`, timelineKey, chargeKey); n != 2 {
			t.Errorf("%s: %d saved requests and marks for the two keys, want the first person's 2", what, n)
		}
		if n := x.count(`SELECT count(*) FROM core.audit_log WHERE entity = 'intake_workflow'`); n != 0 {
			t.Errorf("%s: %d audit entries", what, n)
		}
	}
	both := map[string]any{"original_user_id": x.staffID, "requests": []any{
		map[string]any{"method": "POST", "path": "/api/v1/events", "idempotency_key": timelineKey},
		map[string]any{"method": "POST", "path": operatingPayPath, "idempotency_key": chargeKey},
	}}
	alone := map[string]any{"original_user_id": x.staffID, "requests": []any{
		map[string]any{"method": "POST", "path": operatingPayPath, "idempotency_key": chargeKey},
	}}
	for what, body := range map[string]any{"the charge with a finished request": both, "the charge alone": alone} {
		r := desk.do("POST", adoptPath, body, modules.ContextHeader, attyTok)
		if r.code != http.StatusConflict || r.json["code"] != "request_in_progress" {
			t.Errorf("a hand-over of %s while the charge runs: %d %s, want 409 request_in_progress", what, r.code, r.body)
		}
		held("after a hand-over of " + what)
	}
	// The finished request still belongs to the first person.
	if r := send(desk, staffTok, "/api/v1/events", timeline, timelineKey); r.code != http.StatusCreated || r.json["id"] != event.json["id"] {
		t.Errorf("the first person's timeline repeat after the refusals: %d %s", r.code, r.body)
	}

	// The processor answers, and the charge finishes for the first person.
	release()
	var paid resp
	select {
	case paid = <-charged:
	case <-time.After(time.Minute):
		t.Fatal("the charge never finished")
	}
	payment, _ := paid.json["payment_id"].(string)
	if paid.code != http.StatusOK || payment == "" {
		t.Fatalf("the charge: %d %s", paid.code, paid.body)
	}

	// The same hand-over now moves both.
	done := desk.do("POST", adoptPath, both, modules.ContextHeader, attyTok)
	if done.code != http.StatusOK || int(num(t, done.json, "adopted")) != 2 {
		t.Fatalf("the hand-over after the charge finished: %d %s", done.code, done.body)
	}
	if r := send(desk, attyTok, operatingPayPath, charge, chargeKey); r.code != http.StatusOK || r.json["payment_id"] != payment {
		t.Errorf("the new person's charge repeat: %d %s, want payment %s", r.code, r.body, payment)
	}
	if r := send(desk, staffTok, operatingPayPath, charge, chargeKey); r.code != http.StatusConflict {
		t.Errorf("the first person's charge repeat after the hand-over: %d %s, want a conflict", r.code, r.body)
	}
	if g.ChargeCalls != 1 {
		t.Errorf("the card was charged %d times, want 1", g.ChargeCalls)
	}
	if n := x.count(`SELECT count(*) FROM core.billing_records WHERE kind = 'operating_payment'`); n != 1 {
		t.Errorf("%d operating payments, want 1", n)
	}
}
