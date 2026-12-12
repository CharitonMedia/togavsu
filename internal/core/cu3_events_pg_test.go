package core

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// cu3WatcherManifest subscribes to every CORE-41 name. extra adds permissions.
const cu3WatcherManifest = `id: %s
name: Synthetic Reminder Watcher
version: "1.0.0"
author: Example Law LLC
container:
  image: ghcr.io/example/%s
  digest: sha256:6666666666666666666666666666666666666666666666666666666666666666
  port: 8080
  events: /events
permissions:
  - scope: events:read
  - scope: matters:read
%sevents:
  - invoices.*
  - calendar.*
  - payments.*
`

// cu3Events are the CORE-41 names this test expects on the bus.
var cu3Events = append([]string{modules.InvoicesSent, modules.InvoicesDueSoon, modules.CalendarEventCreated,
	modules.CalendarEventUpdated, modules.CalendarEventDeleted}, modules.PaymentsEvents...)

// cu3SentInvoice drafts, approves and emails an invoice on matter and returns its id.
func cu3SentInvoice(x *ext, matter string) string {
	x.t.Helper()
	x.timeEntry(matter, 3, 15000)
	inv := items(x.t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0]
	id := str(x.t, inv, "id")
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/approve", nil)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/send", map[string]any{"deliver": "email"})
	return id
}

// cu3CalendarRound creates, moves and deletes an event on matter.
func cu3CalendarRound(x *ext, matter string) string {
	x.t.Helper()
	start := time.Now().Add(72 * time.Hour).UTC()
	id := str(x.t, x.atty.must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{
		"title": "Client meeting with Avery Sample", "kind": "client_meeting", "matter_id": matter,
		"starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339),
	}).json, "id")
	x.atty.must(http.StatusOK, "PATCH", "/api/v1/calendar-events/"+id, map[string]any{
		"starts_at": start.Add(2 * time.Hour).Format(time.RFC3339), "ends_at": start.Add(3 * time.Hour).Format(time.RFC3339),
	})
	x.atty.must(http.StatusNoContent, "DELETE", "/api/v1/calendar-events/"+id, nil)
	return id
}

// TestCU302ModuleEvents is CU3-02 (CORE-41): each new core event reaches a fixture module
// holding the matching scope, and none about a walled matter reaches a module outside
// the wall. A module without the record's read scope gets none. Bodies carry ids and
// amounts only. invoices.due_soon goes once per invoice per day.
func TestCU302ModuleEvents(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	watcher, bystander := &processorInbox{}, &processorInbox{}
	x.rt.Handle("reminders", watcher)
	x.rt.Handle("bystander", bystander)
	scoped := "  - scope: invoices:read\n  - scope: calendar:read\n  - scope: payments:read\n"
	for id, extra := range map[string]string{"reminders": scoped, "bystander": ""} {
		manifest := strings.ReplaceAll(strings.Replace(cu3WatcherManifest, "%s", id, 2), "%s", extra)
		if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
			t.Fatalf("install %s: %s", id, problem)
		}
		x.approveOnTab(id)
	}
	// Invoices fall due a week out, inside the 14-day due-soon window.
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/billing.payment_terms_days", map[string]any{"value": 7})

	open, _ := x.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	walled, _ := x.matter("Walled v. Placeholder", "walled.sample@client.example", nil)
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(walled), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	openInvoice := cu3SentInvoice(x, open)
	cu3SentInvoice(x, walled)
	cu3CalendarRound(x, open)
	cu3CalendarRound(x, walled)
	for _, matter := range []string{open, walled} {
		for _, action := range modules.PaymentsEvents {
			id, _ := domain.NewID()
			plan, _ := domain.NewID()
			if err := db.PublishEvent(ctx, x.app.Pool, domain.Event{Meta: domain.Meta{ID: id, CreatedAt: time.Now(), UpdatedAt: time.Now()},
				ActorKind: "system", Action: action, RecordType: "payment_plan", RecordID: plan, MatterID: domain.ID(matter), Summary: "Synthetic plan event"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := x.app.PublishInvoicesDueSoon(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first != 1 {
		t.Fatalf("due soon queued %d deliveries; want 1, for the open matter's invoice to the module with invoices:read", first)
	}
	// Once a day: running the pass again, or after a restart forgot the day, queues nothing.
	if n, err := x.app.PublishInvoicesDueSoon(ctx); err != nil || n != 0 {
		t.Fatalf("second pass the same day queued %d (%v)", n, err)
	}
	x.app.dueSoon.last = ""
	if n, err := x.app.PublishInvoicesDueSoon(ctx); err != nil || n != 0 {
		t.Fatalf("a rerun of the same day queued %d (%v)", n, err)
	}

	queued := func(module, where string, args ...any) int {
		return x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = $1 AND `+where, append([]any{module}, args...)...)
	}
	for _, action := range cu3Events {
		if n := queued("reminders", `action = $2 AND payload LIKE $3`, action, "%"+open+"%"); n != 1 {
			t.Errorf("%s about the open matter queued %d times to the scoped module; want 1", action, n)
		}
	}
	if n := queued("reminders", `payload LIKE $2`, "%"+walled+"%"); n != 0 {
		t.Errorf("%d events about the walled matter were queued to a module outside the wall", n)
	}
	if n := queued("bystander", `TRUE`); n != 0 {
		t.Errorf("a module without invoices:read, calendar:read or payments:read got %d events", n)
	}

	if _, err := x.app.Modules.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"id": true, "action": true, "record_type": true, "record_id": true, "matter_id": true, "occurred_at": true,
		"module": true, "invoice_id": true, "plan_id": true, "occurrence_id": true, "autopay_id": true, "payment_id": true, "amount_cents": true}
	got := map[string]map[string]any{}
	watcher.mu.Lock()
	for _, body := range watcher.bodies {
		for key := range body {
			if !allowed[key] {
				t.Errorf("%v carries %q; module events carry ids and amounts only", body["action"], key)
			}
		}
		got[body["action"].(string)] = body
	}
	watcher.mu.Unlock()
	for _, action := range cu3Events {
		body, ok := got[action]
		if !ok {
			t.Errorf("%s was not delivered to the scoped module", action)
			continue
		}
		if body["matter_id"] != open {
			t.Errorf("%s: matter_id %v", action, body["matter_id"])
		}
	}
	for _, action := range []string{modules.InvoicesSent, modules.InvoicesDueSoon} {
		body := got[action]
		if body == nil || body["record_id"] != openInvoice || body["invoice_id"] != openInvoice {
			t.Errorf("%s names the wrong invoice: %v", action, body)
			continue
		}
		if cents, ok := body["amount_cents"].(float64); !ok || cents <= 0 {
			t.Errorf("%s carries no balance due: %v", action, body)
		}
	}
	// The aliases sit beside the actions the core already sent, under ids of their own.
	if body := got[modules.InvoicesSent]; body != nil {
		if n := x.count(`SELECT COUNT(*) FROM core.events WHERE id = $1`, body["id"]); n != 0 {
			t.Error("invoices.sent reused a timeline row's id")
		}
	}
	if n := x.count(`SELECT COUNT(*) FROM core.events WHERE action LIKE 'invoices.%' OR action LIKE 'calendar.event_%'`); n != 0 {
		t.Errorf("the module bus names added %d timeline rows", n)
	}
	bystander.mu.Lock()
	if len(bystander.bodies) != 0 {
		t.Errorf("bystander was sent %d events", len(bystander.bodies))
	}
	bystander.mu.Unlock()
}

// TestCU303PortalLink is CU3-03 (CORE-42): the portal link for an invoice equals the
// address in the core's invoice email for that invoice, and opening it without a session
// shows the portal sign-in page. Plan and payment method links sit on the same host, a
// walled invoice gets no link for a module outside the wall, and a module without
// invoices:read is refused.
func TestCU303PortalLink(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("client-portal", http.NotFoundHandler())
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extPortalManifest+"  - scope: invoices:read\n"))); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("client-portal")
	asModule := newClient(t, x.srv.URL)
	asModule.bearer = x.rt.Last("client-portal").Secrets["togavsu_api_token"]

	open, payer := x.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	walled, _ := x.matter("Walled v. Placeholder", "walled.sample@client.example", nil)
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(walled), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	invoice := cu3SentInvoice(x, open)
	walledInvoice := cu3SentInvoice(x, walled)

	link := str(t, asModule.must(http.StatusOK, "GET", "/api/v1/portal/links?kind=invoice&id="+invoice, nil).json, "url")
	want := "https://firm.example/portal/client-portal/invoices?invoice_id=" + invoice
	if link != want {
		t.Fatalf("invoice link %q; want %q", link, want)
	}
	mails := x.smtp.to("avery.sample@client.example")
	if len(mails) != 1 {
		t.Fatalf("invoice emails to the client: %d", len(mails))
	}
	if text := cu3MailText(t, mails[0].Data); !strings.Contains(text, link) {
		t.Fatalf("the invoice email does not carry the portal link %s:\n%s", link, text)
	}
	if staff := str(t, x.staff.must(http.StatusOK, "GET", "/api/v1/portal/links?kind=invoice&id="+invoice, nil).json, "url"); staff != link {
		t.Errorf("staff got %q, the module %q", staff, link)
	}

	// Opening it with no session lands on the sign-in page; nothing signs anyone in.
	path := strings.TrimPrefix(link, "https://firm.example")
	anon := newClient(t, x.srv.URL)
	r := anon.raw("GET", path, nil)
	if r.code != http.StatusSeeOther || r.loc != "/login" {
		t.Fatalf("portal link without a session: %d location=%q", r.code, r.loc)
	}
	page := anon.raw("GET", r.loc, nil)
	if page.code != http.StatusOK || !strings.Contains(page.body, `action="/login"`) || !strings.Contains(page.body, `name="password"`) {
		t.Fatalf("sign-in page: %d %s", page.code, page.body)
	}

	// A plan link needs a plan the caller can see (batch 3 PRD 5.10).
	if r := asModule.do("GET", "/api/v1/portal/links?kind=plan&id=01900000-0000-7000-8000-000000000001", nil); r.code != http.StatusNotFound {
		t.Errorf("link for a plan that doesn't exist: %d %s", r.code, r.body)
	}
	plan := domain.ID(str(t, x.staff.must(http.StatusCreated, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": open, "payer_contact_id": payer, "total_cents": 60000,
		"installment_count": 2, "interval": "month", "first_on": time.Now().AddDate(0, 0, 10).Format(time.DateOnly), "destination": "trust"}).json, "id"))
	if got := str(t, asModule.must(http.StatusOK, "GET", "/api/v1/portal/links?kind=plan&id="+string(plan), nil).json, "url"); got != "https://firm.example/portal/plans/"+string(plan) {
		t.Errorf("plan link %q", got)
	}
	if got := str(t, asModule.must(http.StatusOK, "GET", "/api/v1/portal/links?kind=payment_method&id="+string(plan), nil).json, "url"); got != "https://firm.example/portal/plans/"+string(plan)+"/method" {
		t.Errorf("payment method link %q", got)
	}

	// Walls: a module's service principal sits outside every wall.
	if r := asModule.do("GET", "/api/v1/portal/links?kind=invoice&id="+walledInvoice, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("walled invoice link for a module outside the wall: %d %s", r.code, r.body)
	}
	if r := x.staff.do("GET", "/api/v1/portal/links?kind=invoice&id="+walledInvoice, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("walled invoice link for staff outside the wall: %d %s", r.code, r.body)
	}
	x.atty.must(http.StatusOK, "GET", "/api/v1/portal/links?kind=invoice&id="+walledInvoice, nil)
	for _, bad := range []string{"kind=receipt&id=" + invoice, "kind=invoice&id=not-an-id"} {
		if r := asModule.do("GET", "/api/v1/portal/links?"+bad, nil); r.code != http.StatusBadRequest && r.code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", bad, r.code, r.body)
		}
	}
	// A module without invoices:read is refused by its scopes.
	x.rt.Handle("bystander", http.NotFoundHandler())
	manifest := strings.ReplaceAll(strings.Replace(cu3WatcherManifest, "%s", "bystander", 2), "%s", "")
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install bystander: %s", problem)
	}
	x.approveOnTab("bystander")
	other := newClient(t, x.srv.URL)
	other.bearer = x.rt.Last("bystander").Secrets["togavsu_api_token"]
	if r := other.do("GET", "/api/v1/portal/links?kind=invoice&id="+invoice, nil); r.code != http.StatusForbidden {
		t.Errorf("module without invoices:read: %d %s", r.code, r.body)
	}
}

// cu3MailText is the decoded text/plain body of a raw message.
func cu3MailText(t *testing.T, raw string) string {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var walk func(header map[string][]string, body io.Reader) string
	walk = func(header map[string][]string, body io.Reader) string {
		get := func(k string) string {
			if v := header[k]; len(v) > 0 {
				return v[0]
			}
			return ""
		}
		media, params, _ := mime.ParseMediaType(get("Content-Type"))
		if strings.HasPrefix(media, "multipart/") {
			r := multipart.NewReader(body, params["boundary"])
			var out string
			for {
				part, err := r.NextRawPart()
				if err != nil {
					return out
				}
				out += walk(part.Header, part)
			}
		}
		if media != "" && media != "text/plain" {
			return ""
		}
		switch strings.ToLower(get("Content-Transfer-Encoding")) {
		case "quoted-printable":
			body = quotedprintable.NewReader(body)
		case "base64":
			body = base64.NewDecoder(base64.StdEncoding, body)
		}
		b, _ := io.ReadAll(body)
		return string(b)
	}
	return walk(msg.Header, msg.Body)
}

// TestCU302AutopayEventsResolveTheCharge is CU3-02 (CORE-41) for the autopay events the
// core emits itself: a charge LawPay schedules from a real autopay, and the same charge
// failing, each reach a module with payments:read carrying the charge's record id, its
// autopay, its invoice and its amount, read from invoice_autopay_charges. The same events
// on a walled matter, which the module is outside, reach it not at all.
func TestCU302AutopayEventsResolveTheCharge(t *testing.T) {
	g := fake.NewLawPay()
	x := newExt(t, func(c *Config) { c.LawPayGateway = func(string, string) adapters.LawPay { return g } })
	f := x.fin
	ctx := context.Background()
	for k, v := range map[string]string{"lawpay.webhook_token": "synthetic-hook", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public",
		"lawpay.operating_account": "synthetic-op", "lawpay.trust_account": "synthetic-trust", "lawpay.core_trust_account": f.account} {
		f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	watcher := &processorInbox{}
	x.rt.Handle("reminders", watcher)
	manifest := strings.ReplaceAll(strings.Replace(cu3WatcherManifest, "%s", "reminders", 2), "%s", "  - scope: payments:read\n")
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("reminders")

	open, openContact := f.matter("Sample v. Placeholder", apClientEmail, nil)
	walled, walledContact := f.matter("Walled v. Placeholder", "walled.sample@client.example", nil)
	ro := &autopayRig{f: f, g: g, matter: open, contact: openContact, client: pmsClient(t, f, openContact, apClientEmail)}
	ro.autopayID, ro.sourceTx = ro.pay(t, ro.client, open, apCapCents)
	rw := &autopayRig{f: f, g: g, matter: walled, contact: walledContact, client: pmsClient(t, f, walledContact, "walled.sample@client.example")}
	rw.autopayID, rw.sourceTx = rw.pay(t, rw.client, walled, apCapCents)
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(walled), []domain.ID{domain.ID(f.attyID)}); err != nil {
		t.Fatal(err)
	}

	openInvoice, due := ro.invoice(t, open, 25, 300_00)
	walledInvoice, walledDue := rw.invoice(t, walled, 20, 300_00)
	openCharge, openSID, _, openCents := ro.charge(t, openInvoice)
	walledCharge, walledSID, _, _ := rw.charge(t, walledInvoice)
	if openCents != 75000 {
		t.Fatalf("open charge amount %d", openCents)
	}
	g.OccurrenceOutcomes(openSID, fake.Decline)
	g.OccurrenceOutcomes(walledSID, fake.Decline)
	ro.reach(t, max(due, walledDue))
	ro.poll(t)
	for _, charge := range []string{openCharge, walledCharge} {
		if f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed'`, charge) != 1 {
			t.Fatalf("charge %s did not fail", charge)
		}
	}

	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	autopayActions := []string{modules.PaymentsAutopayScheduled, modules.PaymentsAutopayFailed}
	for _, action := range autopayActions {
		if n := f.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'reminders' AND action = $1 AND payload LIKE $2`, action, "%"+open+"%"); n != 1 {
			t.Errorf("%s about the open matter queued %d times; want 1", action, n)
		}
	}
	if n := f.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'reminders' AND (payload LIKE $1 OR payload LIKE $2 OR payload LIKE $3)`,
		"%"+walled+"%", "%"+walledCharge+"%", "%"+walledInvoice+"%"); n != 0 {
		t.Errorf("%d events about the walled matter were queued to a module outside the wall", n)
	}

	if _, err := x.app.Modules.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	watcher.mu.Lock()
	for _, body := range watcher.bodies {
		action, _ := body["action"].(string)
		if action != modules.PaymentsAutopayScheduled && action != modules.PaymentsAutopayFailed {
			continue
		}
		if body["matter_id"] == walled || body["record_id"] == walledCharge || body["invoice_id"] == walledInvoice || body["autopay_id"] == rw.autopayID {
			t.Errorf("%s about the walled matter reached a module outside the wall: %v", action, body)
			continue
		}
		if got[action] != nil {
			t.Errorf("%s delivered twice", action)
		}
		got[action] = body
	}
	watcher.mu.Unlock()
	for _, action := range autopayActions {
		body := got[action]
		if body == nil {
			t.Errorf("%s was not delivered", action)
			continue
		}
		if body["record_type"] != billing.AutopayChargeRecord || body["record_id"] != openCharge || body["matter_id"] != open ||
			body["autopay_id"] != ro.autopayID || body["invoice_id"] != openInvoice {
			t.Errorf("%s names the wrong records: %v", action, body)
		}
		if cents, ok := body["amount_cents"].(float64); !ok || int64(cents) != openCents {
			t.Errorf("%s amount_cents %v; want the charge's %d", action, body["amount_cents"], openCents)
		}
		if _, ok := body["payment_id"]; ok {
			t.Errorf("%s names a payment for a charge nothing paid: %v", action, body)
		}
	}
}
