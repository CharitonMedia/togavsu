package core

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

const adoptPath = "/api/v1/intake-workflow-adoptions"

// adoptScopes are the scopes Intake's staff writes use.
const adoptScopes = "  - scope: contacts:read\n    reason: Read contacts.\n" +
	"  - scope: contacts:write\n    reason: Write contacts.\n" +
	"  - scope: matters:write\n    reason: Write matters.\n" +
	"  - scope: calendar:write\n    reason: Write events.\n" +
	"  - scope: notes:write\n    reason: Write notes.\n" +
	"  - scope: conflicts:write\n    reason: Write conflict records.\n" +
	"  - scope: events:write\n    reason: Write the timeline.\n" +
	"  - scope: payments:write\n    reason: Record payments.\n" +
	"  - scope: client_access:write\n    reason: Invite clients.\n"

// installDesk installs and approves one synthetic intake module, with or without
// adoptIntakeWorkflow under staff_operations, and returns a client on its own token.
func installDesk(t *testing.T, x *ext, id string, listed bool) *client {
	t.Helper()
	tail := ""
	if listed {
		tail = "staff_operations:\n  - adoptIntakeWorkflow\n"
	}
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = patchManifest(f[modules.ManifestFile], id, "Synthetic "+id, adoptScopes, tail)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install %s: %s", id, problem)
	}
	x.approveOnTab(id)
	bot := newClient(t, x.srv.URL)
	bot.bearer = x.rt.Last(id).Secrets["togavsu_api_token"]
	return bot
}

// deskViewer is a context token that lets module act for the person signed in on c.
func deskViewer(t *testing.T, x *ext, c *client, module string) string {
	t.Helper()
	tok, err := x.app.Modules.IssueContext(context.Background(), x.principal(c), module, "")
	if err != nil {
		t.Fatalf("context token for %s: %v", module, err)
	}
	return tok.Token
}

// adoptKind is one kind of request an intake's staff workflow saves.
type adoptKind struct {
	name, path string
	body       map[string]any
	// changed is body with one caller detail different.
	changed map[string]any
	// id is the field of the answer that names the record made.
	id string
	// count counts the records of this kind.
	count string
}

func (k adoptKind) key() string { return "handover-1:" + k.name }

func adoptRequest(k adoptKind) map[string]any {
	return map[string]any{"method": "POST", "path": k.path, "idempotency_key": k.key()}
}

// TestAdoptIntakeWorkflow: after a card is approved and an intake fails partway, another
// staff member finishes it. Each kind of request the first person sent is handed over;
// the new person's repeat answers the first record and makes no second one, a changed
// body conflicts, and the first person's repeat is refused. Every refusal, and a failure
// halfway, moves nothing. A payment is recorded once.
func TestAdoptIntakeWorkflow(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("pay-proc", &processorInbox{})
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extProcessorManifest))); problem != "" {
		t.Fatalf("install pay-proc: %s", problem)
	}
	x.approveOnTab("pay-proc")
	desk := installDesk(t, x, "intake-desk", true)
	otherDesk := installDesk(t, x, "other-desk", true)
	plainDesk := installDesk(t, x, "plain-desk", false)

	matter, contact := x.matter("Handover Estate", "handover@client.example", nil)
	_, second := x.matter("Second Estate", "", nil)
	_, clientContact := x.matter("Portal Estate", "portal.person@client.example", nil)
	cliKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Casey Client", "portal.person@client.example", domain.ID(clientContact), domain.RoleClient)
	cli := wrapClient(cliKit)

	staffTok := deskViewer(t, x, x.staff, "intake-desk")
	attyTok := deskViewer(t, x, x.atty, "intake-desk")
	adminTok := deskViewer(t, x, x.admin, "intake-desk")
	// send is the module's request for the person behind tok.
	send := func(bot *client, tok, path string, body any, key string) resp {
		t.Helper()
		return bot.do("POST", path, body, modules.ContextHeader, tok, "Idempotency-Key", key)
	}
	at := func(hours int) string {
		return time.Now().Add(time.Duration(hours) * time.Hour).UTC().Format(time.RFC3339)
	}
	starts, ends := at(72), at(73)
	practiceCount := func(kind string) string {
		return `SELECT count(*) FROM core.practice_records WHERE kind = '` + kind + `'`
	}
	with := func(body map[string]any, k string, v any) map[string]any {
		out := map[string]any{}
		for key, val := range body {
			out[key] = val
		}
		out[k] = v
		return out
	}
	contactBody := map[string]any{"kind": "person", "given_name": "Avery", "family_name": "Sample"}
	phoneBody := map[string]any{"contact_id": contact, "label": "mobile", "phone": "+16605550101"}
	emailBody := map[string]any{"contact_id": contact, "label": "work", "email": "avery.sample@client.example"}
	matterBody := map[string]any{"name": "Sample Intake Matter", "practice_area_id": x.area, "billing_type": "hourly", "responsible_attorney_user_id": x.attyID}
	partyBody := map[string]any{"matter_id": matter, "contact_id": second, "role": "client", "primary": false}
	eventBody := map[string]any{"title": "Sample consult", "kind": "client_meeting", "starts_at": starts, "ends_at": ends, "matter_id": matter}
	noteBody := map[string]any{"matter_id": matter, "title": "Intake call", "body": "Called about the estate."}
	conflictBody := map[string]any{"name": "Riley Opponent", "relationship": "opposing party", "matter_id": matter}
	timelineBody := map[string]any{"action": "intake-desk.call_taken", "record_type": "matter", "record_id": matter, "matter_id": matter, "summary": "Intake call taken", "client_visible": false}
	portalBody := map[string]any{"contact_id": contact, "email": "handover@client.example"}
	paymentBody := map[string]any{"contact_id": contact, "matter_id": matter, "amount_cents": 15000, "destination": "operating", "method": "check"}
	processorBody := map[string]any{"processor_module_id": "pay-proc", "contact_id": contact, "matter_id": matter, "amount_cents": 12000, "destination": "operating"}
	kinds := []adoptKind{
		{"contact", "/api/v1/contacts", contactBody, with(contactBody, "family_name", "Changed"), "id", practiceCount("contact")},
		{"phone", "/api/v1/contact-phones", phoneBody, with(phoneBody, "phone", "+16605550199"), "id", practiceCount("phone")},
		{"email", "/api/v1/contact-emails", emailBody, with(emailBody, "email", "changed.sample@client.example"), "id", practiceCount("email")},
		{"address", contactAddressPath, addressBody(contact, "9 Handover St"), addressBody(contact, "10 Changed St"), "id", practiceCount("address")},
		{"matter", "/api/v1/matters", matterBody, with(matterBody, "name", "Changed Intake Matter"), "id", practiceCount("matter")},
		{"party", "/api/v1/matter-parties", partyBody, with(partyBody, "primary", true), "id", practiceCount("party")},
		{"event", "/api/v1/calendar-events", eventBody, with(eventBody, "title", "Changed consult"), "id", `SELECT count(*) FROM core.calendar_events`},
		{"note", "/api/v1/notes", noteBody, with(noteBody, "title", "Changed call"), "id", practiceCount("note")},
		{"conflict", "/api/v1/conflict-records", conflictBody, with(conflictBody, "name", "Rowan Opponent"), "id", practiceCount("conflict")},
		{"timeline", "/api/v1/events", timelineBody, with(timelineBody, "summary", "Changed summary"), "id", `SELECT count(*) FROM core.events WHERE action = 'intake-desk.call_taken'`},
		{"portal", "/api/v1/client-access", portalBody, with(portalBody, "email", "changed.handover@client.example"), "user_id", `SELECT count(*) FROM core.users`},
		{"payment", "/api/v1/payments", paymentBody, with(paymentBody, "amount_cents", 15001), "id", `SELECT count(*) FROM core.payments`},
		{"processor", "/api/v1/payments/processor-initializations", processorBody, with(processorBody, "amount_cents", 12001), "id", `SELECT count(*) FROM core.billing_records WHERE kind = 'processor_initialization'`},
	}
	ok := func(code int) bool { return code == http.StatusOK || code == http.StatusCreated }

	// The first staff member sends each kind once. A kind whose first request fails is
	// reported and left out of what follows.
	first := map[string]string{}
	var live []adoptKind
	for _, k := range kinds {
		before := x.count(k.count)
		r := send(desk, staffTok, k.path, k.body, k.key())
		if !ok(r.code) {
			t.Errorf("%s: the first request: %d %s", k.name, r.code, r.body)
			continue
		}
		id, _ := r.json[k.id].(string)
		if id == "" {
			t.Errorf("%s: the answer has no %s: %s", k.name, k.id, r.body)
			continue
		}
		if got := x.count(k.count); got != before+1 {
			t.Errorf("%s: the first request made %d records, want 1", k.name, got-before)
		}
		first[k.name] = id
		live = append(live, k)
	}
	if len(live) == 0 {
		t.Fatal("no request went through")
	}
	// replays reports whether the person behind tok gets every first answer back, with
	// no second record.
	replays := func(what, tok string) {
		t.Helper()
		for _, k := range live {
			before := x.count(k.count)
			r := send(desk, tok, k.path, k.body, k.key())
			if id, _ := r.json[k.id].(string); !ok(r.code) || id != first[k.name] {
				t.Errorf("%s, %s: the repeat answered %d %s, want the first record %s", what, k.name, r.code, r.body, first[k.name])
			}
			if got := x.count(k.count); got != before {
				t.Errorf("%s, %s: the repeat made %d more records", what, k.name, got-before)
			}
		}
	}
	// refused reports whether the person behind tok is refused every repeat, with no
	// second record.
	refused := func(what, tok string) {
		t.Helper()
		for _, k := range live {
			before := x.count(k.count)
			if r := send(desk, tok, k.path, k.body, k.key()); r.code != http.StatusConflict {
				t.Errorf("%s, %s: the repeat answered %d %s, want a conflict", what, k.name, r.code, r.body)
			}
			if got := x.count(k.count); got != before {
				t.Errorf("%s, %s: the refused repeat made %d more records", what, k.name, got-before)
			}
		}
	}
	marks := func() int {
		return x.count(`SELECT count(*) FROM core.core_idempotency WHERE request_hash = 'handed-over'`) +
			x.count(`SELECT count(*) FROM core.calendar_idempotency WHERE request_hash = 'handed-over'`) +
			x.count(`SELECT count(*) FROM core.billing_records WHERE kind = 'idempotency' AND body LIKE '%handed-over%'`)
	}
	audits := func() int { return x.count(`SELECT count(*) FROM core.audit_log WHERE entity = 'intake_workflow'`) }
	replays("before the handover, the first person", staffTok)

	requests := make([]any, 0, len(live)+2)
	for _, k := range live {
		requests = append(requests, adoptRequest(k))
	}
	// A request that never reached the core, and a route that saves no answer.
	requests = append(requests,
		map[string]any{"method": "POST", "path": "/api/v1/notes", "idempotency_key": "handover-1:never-sent"},
		map[string]any{"method": "PATCH", "path": "/api/v1/matters/" + matter, "idempotency_key": "handover-1:matter-intake"})
	body := map[string]any{"original_user_id": x.staffID, "requests": requests}
	adopt := func(bot *client, tok string, body any) resp {
		t.Helper()
		if tok == "" {
			return bot.do("POST", adoptPath, body)
		}
		return bot.do("POST", adoptPath, body, modules.ContextHeader, tok)
	}
	nothingMoved := func(what string) {
		t.Helper()
		if n := marks(); n != 0 {
			t.Errorf("%s: %d saved requests were marked handed over", what, n)
		}
		if n := audits(); n != 0 {
			t.Errorf("%s: %d audit entries", what, n)
		}
		replays(what+", the first person", staffTok)
	}

	// Callers that may not use it.
	for what, r := range map[string]resp{
		"a client":                         adopt(desk, deskViewer(t, x, cli, "intake-desk"), body),
		"an accountant":                    adopt(desk, deskViewer(t, x, x.acct, "intake-desk"), body),
		"a module with no person":          adopt(desk, "", body),
		"a person's own session":           adopt(x.atty, "", body),
		"a module that does not list it":   adopt(plainDesk, deskViewer(t, x, x.atty, "plain-desk"), body),
		"another module, for its own keys": adopt(otherDesk, deskViewer(t, x, x.atty, "other-desk"), with(body, "requests", []any{map[string]any{"method": "PATCH", "path": "/api/v1/matters/" + matter, "idempotency_key": "x"}})),
	} {
		switch what {
		case "another module, for its own keys":
			// It lists the operation, so it may call; it holds none of these keys.
			if r.code != http.StatusOK || !strings.Contains(r.body, `"status":"not_found"`) {
				t.Errorf("%s: %d %s", what, r.code, r.body)
			}
		default:
			if r.code != http.StatusForbidden && r.code != http.StatusUnauthorized {
				t.Errorf("%s: want a refusal, got %d %s", what, r.code, r.body)
			}
		}
	}
	if r := adopt(plainDesk, deskViewer(t, x, x.atty, "plain-desk"), body); !strings.Contains(r.body, "scope_denied") || !strings.Contains(r.body, "staff_operations") {
		t.Errorf("a module that does not list it must be told about staff_operations: %d %s", r.code, r.body)
	}
	// The other module holds none of intake-desk's keys: it finds nothing to move.
	if r := adopt(otherDesk, deskViewer(t, x, x.atty, "other-desk"), body); r.code == http.StatusOK && strings.Contains(r.body, `"status":"adopted"`) {
		t.Errorf("another module adopted intake-desk's requests: %s", r.body)
	} else if r.code != http.StatusOK && r.code != http.StatusForbidden {
		t.Errorf("another module: %d %s", r.code, r.body)
	}
	nothingMoved("after refused callers")

	// A bad list.
	many := make([]any, 0, domain.IntakeAdoptionMaxRequests+1)
	for i := 0; i <= domain.IntakeAdoptionMaxRequests; i++ {
		many = append(many, map[string]any{"method": "POST", "path": "/api/v1/notes", "idempotency_key": fmt.Sprintf("many-%d", i)})
	}
	for what, list := range map[string][]any{
		"an empty list":     {},
		"a duplicate":       {requests[0], requests[0]},
		"more than the cap": many,
	} {
		if r := adopt(desk, attyTok, with(body, "requests", list)); r.code != http.StatusBadRequest || !strings.Contains(r.body, "validation") {
			t.Errorf("%s: want a validation refusal, got %d %s", what, r.code, r.body)
		}
	}
	if r := adopt(desk, attyTok, with(body, "original_user_id", x.attyID)); r.code != http.StatusBadRequest {
		t.Errorf("handing over to the same person: %d %s", r.code, r.body)
	}

	// Another module's key and another person's key each refuse the whole call. The
	// other module and the admin each hold a timeline event, an event and an address.
	foreign := []adoptKind{
		{name: "timeline", path: "/api/v1/events", body: with(timelineBody, "action", "other-desk.call_taken")},
		{name: "event", path: "/api/v1/calendar-events", body: with(with(eventBody, "starts_at", at(96)), "ends_at", at(97))},
		{name: "address", path: contactAddressPath, body: addressBody(contact, "11 Other St")},
	}
	otherStaff := deskViewer(t, x, x.staff, "other-desk")
	for _, k := range foreign {
		key := "foreign-1:" + k.name
		if r := send(otherDesk, otherStaff, k.path, k.body, key); !ok(r.code) {
			t.Errorf("another module's %s: %d %s", k.name, r.code, r.body)
			continue
		}
		mixed := []any{requests[0], map[string]any{"method": "POST", "path": k.path, "idempotency_key": key}}
		if r := adopt(desk, attyTok, with(body, "requests", mixed)); r.code != http.StatusForbidden {
			t.Errorf("another module's %s key: want 403, got %d %s", k.name, r.code, r.body)
		}
		if r := send(otherDesk, otherStaff, k.path, k.body, key); !ok(r.code) {
			t.Errorf("another module's %s no longer replays for it: %d %s", k.name, r.code, r.body)
		}
	}
	for _, k := range foreign {
		key := "admin-1:" + k.name
		b := k.body
		switch k.name {
		case "timeline":
			b = with(timelineBody, "summary", "Admin's call")
		case "event":
			b = with(with(eventBody, "starts_at", at(120)), "ends_at", at(121))
		}
		if r := send(desk, adminTok, k.path, b, key); !ok(r.code) {
			t.Errorf("the admin's %s: %d %s", k.name, r.code, r.body)
			continue
		}
		mixed := []any{requests[0], map[string]any{"method": "POST", "path": k.path, "idempotency_key": key}}
		if r := adopt(desk, attyTok, with(body, "requests", mixed)); r.code != http.StatusForbidden {
			t.Errorf("another person's %s key: want 403, got %d %s", k.name, r.code, r.body)
		}
		if r := send(desk, adminTok, k.path, b, key); !ok(r.code) {
			t.Errorf("the admin's %s no longer replays for the admin: %d %s", k.name, r.code, r.body)
		}
	}
	nothingMoved("after another module's and another person's keys")

	// A failure at the last step, after every store has been written, moves nothing.
	super := x.superuser()
	for _, q := range []string{
		`CREATE FUNCTION core.zz_adoption_fails() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.entity = 'intake_workflow' THEN RAISE EXCEPTION 'synthetic adoption failure'; END IF;
  RETURN NEW;
END $$`,
		`CREATE TRIGGER zz_adoption_fails BEFORE INSERT ON core.audit_log FOR EACH ROW EXECUTE FUNCTION core.zz_adoption_fails()`,
	} {
		if _, err := super.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	failed := adopt(desk, attyTok, body)
	for _, q := range []string{`DROP TRIGGER zz_adoption_fails ON core.audit_log`, `DROP FUNCTION core.zz_adoption_fails()`} {
		if _, err := super.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if failed.code != http.StatusInternalServerError {
		t.Errorf("a failure halfway: want 500, got %d %s", failed.code, failed.body)
	}
	nothingMoved("after a failure halfway")

	// The handover.
	done := adopt(desk, attyTok, body)
	if done.code != http.StatusOK {
		t.Fatalf("handover: %d %s", done.code, done.body)
	}
	if got := num(t, done.json, "adopted"); int(got) != len(live) {
		t.Errorf("handover adopted %d, want %d: %s", got, len(live), done.body)
	}
	if done.json["original_user_id"] != x.staffID || done.json["user_id"] != x.attyID {
		t.Errorf("handover names %v and %v: %s", done.json["original_user_id"], done.json["user_id"], done.body)
	}
	answers, _ := done.json["requests"].([]any)
	if len(answers) != len(requests) {
		t.Fatalf("handover answered %d requests, want %d: %s", len(answers), len(requests), done.body)
	}
	for i, a := range answers {
		row, _ := a.(map[string]any)
		want := "adopted"
		if i >= len(live) {
			want = "not_found"
		}
		if row["status"] != want {
			t.Errorf("request %d (%v %v): status %v, want %s", i, row["path"], row["idempotency_key"], row["status"], want)
		}
	}
	if n := x.count(`SELECT count(*) FROM core.audit_log WHERE entity = 'intake_workflow' AND field = 'owner' AND old_value = $1 AND new_value = $2 AND reason LIKE $3`,
		x.staffID, x.attyID, fmt.Sprintf("%%requests=%d", len(live))); n != 1 {
		t.Errorf("want one audit entry with the two people and %d requests, found %d", len(live), n)
	}
	if n := x.count(`SELECT count(*) FROM core.audit_log WHERE entity = 'intake_workflow' AND (reason LIKE '%Avery%' OR reason LIKE '%Handover St%' OR old_value LIKE '%Avery%' OR new_value LIKE '%Avery%')`); n != 0 {
		t.Error("the audit entry holds request details")
	}

	// The same call again gives the same answer and changes nothing.
	again := adopt(desk, attyTok, body)
	if again.code != http.StatusOK || again.body != done.body {
		t.Errorf("the same call again answered %d %s, first %s", again.code, again.body, done.body)
	}
	if n := audits(); n != 1 {
		t.Errorf("%d audit entries after the same call again, want 1", n)
	}

	// The new person's repeat answers the first record. A changed body is still a
	// conflict. The first person's repeat is refused. No kind has a second record.
	replays("after the handover, the new person", attyTok)
	for _, k := range live {
		before := x.count(k.count)
		if r := send(desk, attyTok, k.path, k.changed, k.key()); r.code != http.StatusConflict {
			t.Errorf("%s: the new person's changed body answered %d %s, want a conflict", k.name, r.code, r.body)
		}
		if got := x.count(k.count); got != before {
			t.Errorf("%s: the changed body made %d more records", k.name, got-before)
		}
	}
	refused("after the handover, the first person", staffTok)
	replays("after the refusals, the new person", attyTok)

	// A payment is recorded once and the processor is authorized once.
	if id := first["payment"]; id != "" {
		if n := x.count(`SELECT count(*) FROM core.payments WHERE amount_cents = 15000 AND matter_id = $1`, matter); n != 1 {
			t.Errorf("%d payments of the intake amount on the matter, want 1", n)
		}
	}
	if id := first["processor"]; id != "" {
		if n := x.count(`SELECT count(*) FROM core.billing_records WHERE kind = 'processor_initialization'`); n != 1 {
			t.Errorf("%d processor initializations, want 1", n)
		}
	}
	// Creator and author stay the first person's.
	if id := first["note"]; id != "" {
		if r := x.admin.do("GET", "/api/v1/notes/"+id, nil); r.code != http.StatusOK || !strings.Contains(r.body, x.staffID) || strings.Contains(r.body, x.attyID) {
			t.Errorf("the note no longer names its author, or names the new person: %d %s", r.code, r.body)
		}
	}
	if id := first["contact"]; id != "" {
		if n := x.count(`SELECT count(*) FROM core.audit_log WHERE entity = 'contact' AND entity_id = $1 AND actor_id = $2`, id, x.attyID); n != 0 {
			t.Errorf("the contact has %d history rows by the new person", n)
		}
	}

	// A request the first person never got to the core runs for the new person.
	late := map[string]any{"matter_id": matter, "title": "Late note", "body": "Sent after the handover."}
	if r := send(desk, attyTok, "/api/v1/notes", late, "handover-1:never-sent"); !ok(r.code) {
		t.Errorf("the new person's first send of an unsent request: %d %s", r.code, r.body)
	}

	// Handing it back works the same way.
	back := adopt(desk, staffTok, with(body, "original_user_id", x.attyID))
	if back.code != http.StatusOK || int(num(t, back.json, "adopted")) != len(live)+1 {
		t.Errorf("handing back: %d %s", back.code, back.body)
	}
	replays("after handing back, the first person", staffTok)
	refused("after handing back, the second person", attyTok)
}

// TestAdoptIntakeWorkflowUnreadableRecord: the new person must be able to open what the
// saved answers name. A handover naming a matter another firm member cannot open is
// refused and moves nothing.
func TestAdoptIntakeWorkflowUnreadableRecord(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	desk := installDesk(t, x, "intake-desk", true)
	matter, _ := x.matter("Removed Estate", "removed@client.example", nil)
	staffTok := deskViewer(t, x, x.staff, "intake-desk")
	note := map[string]any{"matter_id": matter, "title": "Intake call", "body": "Called."}
	first := desk.do("POST", "/api/v1/notes", note, modules.ContextHeader, staffTok, "Idempotency-Key", "gone-1:note")
	if first.code != http.StatusCreated {
		t.Fatalf("note: %d %s", first.code, first.body)
	}
	body := map[string]any{"original_user_id": x.staffID, "requests": []any{
		map[string]any{"method": "POST", "path": "/api/v1/notes", "idempotency_key": "gone-1:note"},
	}}
	// Make the saved answer name a matter nobody can open. The answer is stored as bytes
	// inside the saved request's row.
	const row = `kind = 'idem' AND id = 'create_note/gone-1:note'`
	var stored string
	if err := x.app.Pool.QueryRow(`SELECT body FROM core.practice_records WHERE ` + row).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal([]byte(stored), &saved); err != nil {
		t.Fatal(err)
	}
	answer, err := base64.StdEncoding.DecodeString(saved["Body"].(string))
	if err != nil || !strings.Contains(string(answer), matter) {
		t.Fatalf("the saved answer does not name the matter: %v %s", err, answer)
	}
	saved["Body"] = base64.StdEncoding.EncodeToString([]byte(strings.ReplaceAll(string(answer), matter, string(mustID(t)))))
	edited, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.superuser().Exec(`UPDATE core.practice_records SET body = $1 WHERE `+row, string(edited)); err != nil {
		t.Fatal(err)
	}
	x.restart()
	attyTok := deskViewer(t, x, x.atty, "intake-desk")
	if r := desk.do("POST", adoptPath, body, modules.ContextHeader, attyTok); r.code != http.StatusForbidden {
		t.Fatalf("a record the new person cannot open: want 403, got %d %s", r.code, r.body)
	}
	if n := x.count(`SELECT count(*) FROM core.audit_log WHERE entity = 'intake_workflow'`); n != 0 {
		t.Fatalf("%d audit entries after a refusal", n)
	}
	if r := desk.do("POST", "/api/v1/notes", note, modules.ContextHeader, attyTok, "Idempotency-Key", "gone-1:note"); r.code != http.StatusConflict {
		t.Fatalf("the refused handover still moved the note: %d %s", r.code, r.body)
	}
}

// TestAdoptIntakeWorkflowAfterRetention: a saved request older than
// api.idempotency_retention_hours is still in its table, and its key is free. A handover
// that lists it answers not_found, and the new person then sends the request for the
// first time.
func TestAdoptIntakeWorkflowAfterRetention(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	desk := installDesk(t, x, "intake-desk", true)
	matter, _ := x.matter("Stale Estate", "stale@client.example", nil)
	staffTok := deskViewer(t, x, x.staff, "intake-desk")
	attyTok := deskViewer(t, x, x.atty, "intake-desk")
	event := map[string]any{"action": "intake-desk.call_taken", "record_type": "matter", "record_id": matter, "matter_id": matter, "summary": "Intake call taken", "client_visible": false}
	const key = "stale-1:timeline"
	if r := desk.do("POST", "/api/v1/events", event, modules.ContextHeader, staffTok, "Idempotency-Key", key); r.code != http.StatusCreated {
		t.Fatalf("timeline event: %d %s", r.code, r.body)
	}
	res, err := x.app.Pool.Exec(`UPDATE core.core_idempotency SET created_at = 1 WHERE idem_key = $1`, key)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("aged %d saved requests, want 1", n)
	}
	body := map[string]any{"original_user_id": x.staffID, "requests": []any{
		map[string]any{"method": "POST", "path": "/api/v1/events", "idempotency_key": key},
	}}
	r := desk.do("POST", adoptPath, body, modules.ContextHeader, attyTok)
	if r.code != http.StatusOK || !strings.Contains(r.body, `"status":"not_found"`) || num(t, r.json, "adopted") != 0 {
		t.Fatalf("handover of a request past retention: %d %s", r.code, r.body)
	}
	if n := x.count(`SELECT count(*) FROM core.audit_log WHERE entity = 'intake_workflow'`); n != 0 {
		t.Fatalf("%d audit entries for a handover that moved nothing", n)
	}
	if r := desk.do("POST", "/api/v1/events", event, modules.ContextHeader, attyTok, "Idempotency-Key", key); r.code != http.StatusCreated {
		t.Fatalf("the new person's first send: %d %s", r.code, r.body)
	}
	if r := desk.do("POST", "/api/v1/events", event, modules.ContextHeader, staffTok, "Idempotency-Key", key); r.code != http.StatusConflict {
		t.Fatalf("the first person's send after the handover: want a conflict, got %d %s", r.code, r.body)
	}
	if n := x.count(`SELECT count(*) FROM core.events WHERE action = 'intake-desk.call_taken'`); n != 2 {
		t.Fatalf("%d timeline events, want the first person's and the new person's", n)
	}
}
