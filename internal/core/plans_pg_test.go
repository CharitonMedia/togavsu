package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"html"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// Payment plan acceptance (batch 3 PRD 5.1 to 5.6, 5.8 to 5.10) on the running core with the
// synthetic firm and the LawPay fake.

// planDay is a date days from today in UTC. Two days ahead is tomorrow or later in any
// firm zone and later than the fake's own today.
func planDay(days int) string { return time.Now().UTC().AddDate(0, 0, days).Format("2006-01-02") }

var (
	formRe     = regexp.MustCompile(`(?s)<form([^>]*)>(.*?)</form>`)
	attrRe     = regexp.MustCompile(`([a-z_-]+)="([^"]*)"`)
	inputRe    = regexp.MustCompile(`<input[^>]*>`)
	selectRe   = regexp.MustCompile(`(?s)<select[^>]*name="([^"]+)"[^>]*>(.*?)</select>`)
	optionRe   = regexp.MustCompile(`<option([^>]*)>`)
	textareaRe = regexp.MustCompile(`(?s)<textarea[^>]*name="([^"]+)"[^>]*>(.*?)</textarea>`)
)

func attrs(tag string) map[string]string {
	out := map[string]string{}
	for _, m := range attrRe.FindAllStringSubmatch(tag, -1) {
		out[m[1]] = html.UnescapeString(m[2])
	}
	if strings.Contains(tag, " checked") {
		out["checked"] = "checked"
	}
	if strings.Contains(tag, " selected") {
		out["selected"] = "selected"
	}
	return out
}

// planPageForms returns the fields of each form on body posting to action, as a browser would
// send them: hidden and text inputs, ticked boxes, each select's chosen option and textareas.
func planPageForms(t *testing.T, body, action string) []url.Values {
	t.Helper()
	var out []url.Values
	for _, f := range formRe.FindAllStringSubmatch(body, -1) {
		if attrs(f[1])["action"] != action {
			continue
		}
		if strings.ToLower(attrs(f[1])["method"]) != "post" {
			t.Fatalf("form to %s is not a post", action)
		}
		v := url.Values{}
		for _, in := range inputRe.FindAllString(f[2], -1) {
			a := attrs(in)
			name := a["name"]
			if name == "" {
				continue
			}
			if a["type"] == "checkbox" && a["checked"] == "" {
				continue
			}
			v.Add(name, a["value"])
		}
		for _, s := range selectRe.FindAllStringSubmatch(f[2], -1) {
			chosen := ""
			for i, o := range optionRe.FindAllStringSubmatch(s[2], -1) {
				a := attrs(o[1])
				if i == 0 || a["selected"] != "" {
					chosen = a["value"]
				}
			}
			v.Set(s[1], chosen)
		}
		for _, ta := range textareaRe.FindAllStringSubmatch(f[2], -1) {
			v.Set(ta[1], html.UnescapeString(ta[2]))
		}
		if v.Get("csrf") == "" {
			t.Fatalf("form to %s has no csrf field", action)
		}
		out = append(out, v)
	}
	if len(out) == 0 {
		t.Fatalf("no form posts to %s in:\n%s", action, body)
	}
	return out
}

// planSubmit posts v as a browser form: the csrf field, not the header, carries the token.
func planSubmit(c *client, path string, v url.Values) resp {
	c.t.Helper()
	return c.do("POST", path, v, "X-CSRF-Token", "")
}

// offerByForm walks the New payment plan form: fill, show the schedule, send.
func offerByForm(t *testing.T, c *client, matter string, fill map[string]string, before func()) (preview resp, done resp) {
	t.Helper()
	page := c.must(200, "GET", "/billing/plans/new?matter_id="+matter, nil)
	v := planPageForms(t, page.body, "/billing/plans/new")[0]
	for k, val := range fill {
		v.Set(k, val)
	}
	preview = planSubmit(c, "/billing/plans/new", v)
	if preview.code != 200 || !strings.Contains(preview.body, `id="plan-schedule"`) {
		t.Fatalf("preview %d %s", preview.code, preview.body)
	}
	forms := planPageForms(t, preview.body, "/billing/plans/new")
	save := forms[len(forms)-1]
	if save.Get("step") != "save" || save.Get("idempotency_key") == "" {
		t.Fatalf("save form %v", save)
	}
	if before != nil {
		before()
	}
	done = planSubmit(c, "/billing/plans/new", save)
	return preview, done
}

func planOf(t *testing.T, f *fin, matter string) map[string]any {
	t.Helper()
	list := items(t, f.staff.must(200, "GET", "/api/v1/payment-plans?matter_id="+matter, nil))
	if len(list) == 0 {
		t.Fatal("no plan on the matter")
	}
	return list[len(list)-1]
}

func planEvents(f *fin, action, plan string) int {
	return f.count(`SELECT count(*) FROM core.events WHERE action=$1 AND record_id=$2`, action, plan)
}

// TestPLN01OfferPlanFromBillingTab: staff offer a plan from the matter's Billing tab, see
// the schedule before saving with leftover cents on the down payment, and the client gets
// the offered email with the portal link. Editing and withdrawing work while it's offered.
func TestPLN01OfferPlanFromBillingTab(t *testing.T) {
	f, _ := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	tab := f.staff.must(200, "GET", "/practice/matters/"+matter+"?tab=time", nil)
	if !strings.Contains(tab.body, "/billing/plans/new?matter_id="+matter) || !strings.Contains(tab.body, "Payment plans") {
		t.Fatal("Billing tab has no New payment plan")
	}
	first := planDay(3)
	preview, done := offerByForm(t, f.staff, matter, map[string]string{"total": "1,000.01", "down_payment": "100.00", "installment_count": "3", "interval": "month", "first_on": first, "note": "Synthetic note"}, func() {
		if f.count(`SELECT count(*) FROM core.payment_plans`) != 0 {
			t.Fatal("preview saved a plan")
		}
	})
	// 900.01 over three installments: 300.00 each and the leftover cent on the down payment.
	if !strings.Contains(preview.body, "$100.01") || strings.Count(preview.body, "$300.00") < 3 {
		t.Fatalf("schedule not shown before saving: %s", preview.body)
	}
	if done.code != 200 || !strings.Contains(done.body, "offered to") || !strings.Contains(done.body, "Open the plan") || strings.HasPrefix(strings.TrimSpace(done.body), "{") {
		t.Fatalf("result page %d %s", done.code, done.body)
	}
	plan := planOf(t, f, matter)
	id := str(t, plan, "id")
	if plan["status"] != "offered" || num(t, plan, "down_payment_cents") != 10001 || num(t, plan, "installment_cents") != 30000 || plan["payer_contact_id"] != contact {
		t.Fatalf("plan %v", plan)
	}
	if f.count(`SELECT count(*) FROM core.payment_plans WHERE id=$1 AND down_payment_cents + installment_cents*installment_count = total_cents`, id) != 1 {
		t.Fatal("stored amounts don't add up")
	}
	mail := f.smtp.to("avery@example.test")
	if len(mail) != 1 || !strings.Contains(mailText(t, mail[0]), "https://firm.example/portal/plans/"+id) || !strings.Contains(mailText(t, mail[0]), "Nothing is charged until you authorize") {
		t.Fatalf("offered email %+v", mail)
	}
	if planEvents(f, "payments.plan_offered", id) != 1 {
		t.Fatal("payments.plan_offered not emitted")
	}
	sentDraft := planPageForms(t, preview.body, "/billing/plans/new")
	save := sentDraft[len(sentDraft)-1]
	kept := save.Get("draft")
	if kept == "" || save.Get("idempotency_key") != kept {
		t.Fatalf("send key %q is not the draft %q", save.Get("idempotency_key"), kept)
	}
	if gone := f.staff.must(200, "GET", "/billing/plans/new?matter_id="+matter+"&draft="+url.QueryEscape(kept), nil); strings.Contains(gone.body, "Synthetic note") {
		t.Fatal("a sent plan kept its draft")
	}
	// The same draft, sent again and from two tabs at once, offers one plan and one email.
	if again := planSubmit(f.staff, "/billing/plans/new", save); again.code != 200 || !strings.Contains(again.body, "offered to") {
		t.Fatalf("replayed send %d %s", again.code, again.body)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	for range 2 {
		go func() {
			defer wg.Done()
			planSubmit(f.staff, "/billing/plans/new", save)
		}()
	}
	wg.Wait()
	if f.count(`SELECT count(*) FROM core.payment_plans`) != 1 || len(f.smtp.to("avery@example.test")) != 1 {
		t.Fatal("the same draft offered more than one plan")
	}

	// Edit while offered: the edit form, then the new terms by email.
	edit := f.staff.must(200, "GET", "/billing/plans/"+id+"/edit", nil)
	v := planPageForms(t, edit.body, "/billing/plans/"+id+"/edit")[0]
	v.Set("installment_count", "4")
	v.Set("down_payment", "")
	pv := planSubmit(f.staff, "/billing/plans/"+id+"/edit", v)
	forms := planPageForms(t, pv.body, "/billing/plans/"+id+"/edit")
	if r := planSubmit(f.staff, "/billing/plans/"+id+"/edit", forms[len(forms)-1]); r.code != 200 || !strings.Contains(r.body, "The plan is changed") {
		t.Fatalf("edit %d %s", r.code, r.body)
	}
	got := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	// 1000.01 over four: 250.00 each and one cent down.
	if num(t, got, "installment_count") != 4 || num(t, got, "installment_cents") != 25000 || num(t, got, "down_payment_cents") != 1 {
		t.Fatalf("edited %v", got)
	}
	if len(f.smtp.to("avery@example.test")) != 2 || planEvents(f, "payment_plan.updated", id) != 1 {
		t.Fatal("edit not emailed or recorded")
	}

	// Withdraw while offered; then it can't be authorized or changed.
	page := f.staff.must(200, "GET", "/billing/plans/"+id, nil)
	w := planPageForms(t, page.body, "/billing/plans/"+id+"/withdraw")[0]
	if r := planSubmit(f.staff, "/billing/plans/"+id+"/withdraw", w); r.code != 200 || !strings.Contains(r.body, "withdrawn") {
		t.Fatalf("withdraw %d %s", r.code, r.body)
	}
	if r := planSubmit(f.staff, "/billing/plans/"+id+"/withdraw", w); r.code != 200 {
		t.Fatalf("repeat withdraw form replays: %d %s", r.code, r.body)
	}
	if planEvents(f, "payment_plan.withdrawn", id) != 1 {
		t.Fatal("withdraw event")
	}
	f.staff.must(409, "PATCH", "/api/v1/payment-plans/"+id, map[string]any{"total_cents": 50000, "installment_count": 2, "interval": "month", "first_on": first, "destination": "trust"})
}

// TestPLN02PlanAmountRules: the first installment is tomorrow or later, the payer needs an
// email, operating plans follow payments.plan_allow_operating, and a preview writes nothing.
func TestPLN02PlanAmountRules(t *testing.T) {
	f, _ := pmsCore(t)
	matter, _ := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	body := map[string]any{"matter_id": matter, "total_cents": 90000, "installment_count": 3, "interval": "week", "first_on": planDay(2), "destination": "trust"}
	pv := f.staff.must(200, "POST", "/api/v1/payment-plans/preview", body)
	if num(t, pv.json, "installment_cents") != 30000 || len(pv.json["installments"].([]any)) != 3 || f.count(`SELECT count(*) FROM core.payment_plans`) != 0 {
		t.Fatalf("preview %v", pv.json)
	}
	today := map[string]any{}
	for k, v := range body {
		today[k] = v
	}
	today["first_on"] = time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	if r := f.staff.do("POST", "/api/v1/payment-plans", today); r.code != 400 && r.code != 422 {
		t.Fatalf("past first date %d %s", r.code, r.body)
	}
	op := map[string]any{}
	for k, v := range body {
		op[k] = v
	}
	op["destination"] = "operating"
	if r := f.staff.do("POST", "/api/v1/payment-plans", op); r.code == 201 || !strings.Contains(r.body, "operating") {
		t.Fatalf("operating plan without the setting %d %s", r.code, r.body)
	}
	// An admin turns operating plans on; the form then offers operating and invoices.
	f.admin.must(200, "PATCH", "/api/v1/settings/payments.plan_allow_operating", map[string]any{"value": true})
	page := f.staff.must(200, "GET", "/billing/plans/new?matter_id="+matter, nil)
	if !strings.Contains(page.body, `value="operating"`) {
		t.Fatal("operating choice missing")
	}
	if r := f.staff.do("POST", "/api/v1/payment-plans", op); r.code == 201 || !strings.Contains(r.body, "invoice") {
		t.Fatalf("operating plan without invoices %d %s", r.code, r.body)
	}
	// Bad amounts are plain sentences on the form.
	v := planPageForms(t, page.body, "/billing/plans/new")[0]
	v.Set("total", "lots")
	r := planSubmit(f.staff, "/billing/plans/new", v)
	if r.code != 422 || !strings.Contains(r.body, "role=\"alert\"") || !strings.Contains(r.body, "dollars and cents") {
		t.Fatalf("bad total %d %s", r.code, r.body)
	}
	// The created plan comes back from the API with 201 and its idempotency key replays.
	c1 := f.staff.do("POST", "/api/v1/payment-plans", body, "Idempotency-Key", "pln02")
	c2 := f.staff.do("POST", "/api/v1/payment-plans", body, "Idempotency-Key", "pln02")
	if c1.code != 201 || c2.code != 201 || c1.body != c2.body || f.count(`SELECT count(*) FROM core.payment_plans`) != 1 {
		t.Fatalf("create replay %d %d", c1.code, c2.code)
	}
}

// TestPLN03ClientAuthorizesOnPortal: the client reads the plan, the frozen authorization
// text and where the money goes, ticks the box and authorizes with Hosted Fields. One LawPay
// charge pays the down payment and sets up the installments; the plan stores the frozen
// text, time, user and IP.
func TestPLN03ClientAuthorizesOnPortal(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	plan := f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 100000, "down_payment_cents": 10000,
		"installment_count": 3, "interval": "month", "first_on": planDay(2), "destination": "trust"}).json
	id := str(t, plan, "id")
	page := c.must(200, "GET", "/portal/plans/"+id, nil)
	text := "I authorize Example Law LLC"
	f.admin.must(200, "PATCH", "/api/v1/settings/firm.name", map[string]any{"value": "Example Law LLC"})
	page = c.must(200, "GET", "/portal/plans/"+id, nil)
	if !strings.Contains(page.body, `id="restore-notice"`) || !strings.Contains(page.body, "/ui/static/restore-notice.js") {
		t.Fatalf("the client's plan page has no restore countdown: %s", page.body)
	}
	if !strings.Contains(page.body, text) || !strings.Contains(page.body, "trust") || !strings.Contains(page.body, "I authorize these charges") || !strings.Contains(page.body, "/portal/plans/hostedfields.js") {
		t.Fatalf("plan page %s", page.body)
	}
	v := planPageForms(t, page.body, "/portal/plans/"+id)[0]
	// Without the box ticked nothing is charged.
	v.Set("token_id", fake.CardToken)
	if r := planSubmit(c, "/portal/plans/"+id, v); r.code == 200 || g.ChargeCalls != 0 {
		t.Fatalf("unticked box charged: %d %s", r.code, r.body)
	}
	v = planPageForms(t, c.must(200, "GET", "/portal/plans/"+id, nil).body, "/portal/plans/"+id)[0]
	v.Set("token_id", fake.CardToken) // what the Hosted Fields script fills in
	v.Set("authorize", "true")        // the box the client ticks
	r := planSubmit(c, "/portal/plans/"+id, v)
	if r.code != 200 || !strings.Contains(r.body, "is set up") {
		t.Fatalf("authorize %d %s", r.code, r.body)
	}
	if again := planSubmit(c, "/portal/plans/"+id, v); again.code != 200 || g.ChargeCalls != 1 {
		t.Fatalf("resubmitted form charged again: %d calls=%d", again.code, g.ChargeCalls)
	}
	ch := g.Charges[0]
	if ch.AmountCents != 10000 || ch.Recurring == nil || ch.Recurring.MaxOccurrences != 3 || ch.Recurring.MaxAmountCents != 90000 || ch.Recurring.AmountCents != 30000 || ch.AccountID != "synthetic-trust" {
		t.Fatalf("charge %+v", ch)
	}
	got := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	if got["status"] != "active" || got["authorized_kind"] != "client_portal" || !strings.HasPrefix(str(t, got, "authorization_text"), text) || got["authorized_ip"] != "127.0.0.1" || got["authorized_at"] == nil || got["recurring_id"] == "" {
		t.Fatalf("plan %v", got)
	}
	if f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND source='lawpay' AND status='completed' AND trust_entry_id IS NOT NULL`, str(t, got, "down_payment_id")) != 1 {
		t.Fatal("down payment not deposited to trust")
	}
	if planEvents(f, "payments.plan_activated", id) != 1 {
		t.Fatal("plan_activated")
	}
	// Changing the setting later never changes what the client agreed to.
	f.admin.must(200, "PATCH", "/api/v1/settings/payments.plan_authorization_text", map[string]any{"value": "New synthetic words for {firm_name}."})
	if after := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json; after["authorization_text"] != got["authorization_text"] {
		t.Fatal("authorization text not frozen")
	}
	if c.do("POST", "/portal/plans/"+id, v).code == 200 && g.ChargeCalls != 1 {
		t.Fatal("authorized twice")
	}
}

// TestPLN04NoRecurringIDIsSetupFailed: LawPay takes the down payment but returns no
// recurring charge id. The down payment stays recorded, the plan is setup_failed, the
// attorney and admins get the missed-charge email, and nothing is charged again.
func TestPLN04NoRecurringIDIsSetupFailed(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	id := str(t, f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 40000, "down_payment_cents": 10000,
		"installment_count": 3, "interval": "two_weeks", "first_on": planDay(2), "destination": "trust"}).json, "id")
	g.Script("no_recurring_id")
	c.must(200, "POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true})
	got := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	if got["status"] != "setup_failed" || got["down_payment_id"] == nil || g.ChargeCalls != 1 {
		t.Fatalf("plan %v calls %d", got, g.ChargeCalls)
	}
	if f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND status='completed'`, str(t, got, "down_payment_id")) != 1 {
		t.Fatal("down payment lost")
	}
	if len(f.smtp.to(attyEmail)) == 0 || !strings.Contains(mailText(t, f.smtp.to(attyEmail)[0]), "LawPay charged the down payment") {
		t.Fatalf("missed-charge email %+v", f.smtp.messages())
	}
	if r := c.do("POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true}); r.code != 409 || g.ChargeCalls != 1 {
		t.Fatalf("retry %d calls %d", r.code, g.ChargeCalls)
	}
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil || g.RecurringCalls["ListOccurrences"] != 0 {
		t.Fatal("setup_failed plan read from LawPay")
	}
}

// TestPLN05StaffPhoneEnrollment: staff record a phone authorization with Hosted Fields when
// payments.plan_allow_staff_enrollment is on; it's refused when off.
func TestPLN05StaffPhoneEnrollment(t *testing.T) {
	f, g := pmsCore(t)
	matter, _ := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	id := str(t, f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 60000,
		"installment_count": 2, "interval": "month", "first_on": planDay(2), "destination": "trust"}).json, "id")
	plan := f.staff.must(200, "GET", "/billing/plans/"+id, nil)
	if !strings.Contains(plan.body, "/billing/plans/"+id+"/phone") {
		t.Fatal("no phone enrollment link")
	}
	page := f.staff.must(200, "GET", "/billing/plans/"+id+"/phone", nil)
	if !strings.Contains(page.body, "Read this to the client") {
		t.Fatal("authorization text not shown to read")
	}
	v := planPageForms(t, page.body, "/billing/plans/"+id+"/phone")[0]
	v.Set("token_id", fake.CardToken)
	v.Set("authorize", "true")
	r := planSubmit(f.staff, "/billing/plans/"+id+"/phone", v)
	if r.code != 200 || !strings.Contains(r.body, "set up in LawPay") {
		t.Fatalf("phone enrollment %d %s", r.code, r.body)
	}
	got := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	if got["authorized_kind"] != "staff_phone" || got["authorization_text"] != "Authorized by phone, recorded by Sam Staff" || got["recorded_by"] == nil || g.RecurringCalls["CreateRecurring"] != 1 {
		t.Fatalf("phone plan %v", got)
	}
	// Off: the page and the call are refused.
	id2 := str(t, f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 60000,
		"installment_count": 2, "interval": "month", "first_on": planDay(2), "destination": "trust"}).json, "id")
	f.admin.must(200, "PATCH", "/api/v1/settings/payments.plan_allow_staff_enrollment", map[string]any{"value": false})
	if p := f.staff.do("GET", "/billing/plans/"+id2+"/phone", nil); p.code != 409 || !strings.Contains(p.body, "Staff can enroll by phone") {
		t.Fatalf("phone page while off %d", p.code)
	}
	if r := planSubmit(f.staff, "/billing/plans/"+id2+"/phone", v); r.code != 403 || g.RecurringCalls["CreateRecurring"] != 1 {
		t.Fatalf("phone enrollment while off %d", r.code)
	}
}

// authorized sets up a trust plan for the client and returns its id.
func authorized(t *testing.T, f *fin, c *client, matter string, body map[string]any) string {
	t.Helper()
	b := map[string]any{"matter_id": matter, "total_cents": 90000, "installment_count": 3, "interval": "month", "first_on": planDay(2), "destination": "trust"}
	for k, v := range body {
		b[k] = v
	}
	id := str(t, f.staff.must(201, "POST", "/api/v1/payment-plans", b).json, "id")
	c.must(200, "POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true})
	return id
}

// TestPLN03AuthorizedIPBehindProxy: behind the reverse proxy the authorization records the
// client's address, the right-most X-Forwarded-For hop the proxy added, on the JSON path and
// the portal form. A peer that isn't loopback, private or link-local can't set the address
// with that header; its own address is recorded.
func TestPLN03AuthorizedIPBehindProxy(t *testing.T) {
	f, _ := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	offer := func() string {
		return str(t, f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 90000,
			"installment_count": 3, "interval": "month", "first_on": planDay(2), "destination": "trust"}).json, "id")
	}
	stored := func(id, ip string) {
		t.Helper()
		if f.count(`SELECT count(*) FROM core.payment_plans WHERE id=$1 AND authorized_ip=$2`, id, ip) != 1 {
			t.Fatalf("plan %s: authorized_ip in the table isn't %s", id, ip)
		}
	}

	// The test server's peer is 127.0.0.1, as Caddy's is on the same host.
	id := offer()
	if r := c.do("POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true},
		"X-Forwarded-For", "192.0.2.77, 198.51.100.23"); r.code != 200 || r.json["authorized_ip"] != "198.51.100.23" {
		t.Fatalf("JSON authorize behind the proxy: %d %v", r.code, r.json)
	}
	stored(id, "198.51.100.23")

	id = offer()
	v := planPageForms(t, c.must(200, "GET", "/portal/plans/"+id, nil).body, "/portal/plans/"+id)[0]
	v.Set("token_id", fake.CardToken)
	v.Set("authorize", "true")
	if r := c.do("POST", "/portal/plans/"+id, v, "X-CSRF-Token", "", "X-Forwarded-For", "198.51.100.24"); r.code != 200 || !strings.Contains(r.body, "is set up") {
		t.Fatalf("portal authorize behind the proxy: %d %s", r.code, r.body)
	}
	stored(id, "198.51.100.24")

	// A public peer: the same core, reached with its peer address set to a public one.
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "203.0.113.50:40000"
		(*f.handler.Load()).ServeHTTP(w, r)
	}))
	t.Cleanup(public.Close)
	direct := *c
	direct.base = public.URL
	id = offer()
	if r := direct.do("POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true},
		"X-Forwarded-For", "198.51.100.23"); r.code != 200 || r.json["authorized_ip"] != "203.0.113.50" {
		t.Fatalf("JSON authorize from a public peer: %d %v", r.code, r.json)
	}
	stored(id, "203.0.113.50")
}

// TestPLN06RecordOccurrences: paid installments are recorded once each, by poll and by the
// webhook nudge, keyed by LawPay transaction id, as trust deposits; an operating plan applies
// to its invoices oldest first with the excess unapplied. The plan completes.
func TestPLN06RecordOccurrences(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	id := authorized(t, f, c, matter, map[string]any{"interval": "week", "installment_count": 2, "total_cents": 60000})
	rec := str(t, f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json, "recurring_id")
	g.AdvanceDays(2)
	// The webhook names the recurring charge: the core reads LawPay and records it.
	hookPMS(t, f, []byte(`{"type":"recurring_charge.occurrence.paid","data":{"recurring_charge_id":"`+rec+`"}}`))
	hookPMS(t, f, []byte(`{"type":"recurring_charge.occurrence.paid","data":{"recurring_charge_id":"`+rec+`"}}`))
	if f.count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE plan_id=$1 AND status='paid' AND lawpay_transaction_id<>''`, id) != 1 {
		t.Fatal("occurrence not recorded once")
	}
	if f.count(`SELECT count(*) FROM core.payments WHERE matter_id=$1 AND source='lawpay' AND trust_entry_id IS NOT NULL`, matter) != 1 {
		t.Fatal("installment not a trust deposit")
	}
	if planEvents(f, "payments.plan_occurrence_paid", f.firstOccurrence(id)) != 1 {
		t.Fatal("plan_occurrence_paid")
	}
	g.AdvanceDays(7)
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	if got["status"] != "completed" || num(t, got, "paid_cents") != 60000 || f.count(`SELECT count(*) FROM core.payments WHERE matter_id=$1 AND source='lawpay'`, matter) != 2 {
		t.Fatalf("plan %v", got)
	}
	if planEvents(f, "payments.plan_completed", id) != 1 {
		t.Fatal("plan_completed")
	}
	occ := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id+"/occurrences", nil)
	if len(items(t, occ)) != 2 {
		t.Fatalf("occurrences %s", occ.body)
	}

	// Operating: applied to the plan's invoices oldest first, whatever order staff picked
	// them in. $200 then $100 are due; a $250 installment pays the first and half the second.
	f.admin.must(200, "PATCH", "/api/v1/settings/payments.plan_allow_operating", map[string]any{"value": true})
	inv1, inv2 := f.sentInvoice(matter, 2), f.sentInvoice(matter, 1)
	opID := authorized(t, f, c, matter, map[string]any{"destination": "operating", "invoice_ids": []string{inv2, inv1}, "total_cents": 25000, "installment_count": 1, "down_payment_cents": 0, "first_on": planDay(12)})
	opRec, err := g.GetRecurring(context.Background(), str(t, f.staff.must(200, "GET", "/api/v1/payment-plans/"+opID, nil).json, "recurring_id"))
	if err != nil || opRec.AccountID != "synthetic-op" {
		t.Fatalf("operating plan account %+v %v", opRec, err)
	}
	g.AdvanceDays(3)
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pay := f.staff.must(200, "GET", "/api/v1/payment-plans/"+opID, nil).json; pay["status"] != "completed" {
		t.Fatalf("operating plan %v", pay)
	}
	b1 := num(t, f.staff.must(200, "GET", "/api/v1/invoices/"+inv1, nil).json, "balance_due_cents")
	b2 := num(t, f.staff.must(200, "GET", "/api/v1/invoices/"+inv2, nil).json, "balance_due_cents")
	if b1 != 0 || b2 != 5000 {
		t.Fatalf("not applied oldest first: %d %d", b1, b2)
	}
	// A $200 plan on the same invoices pays the last $50; $150 stays unapplied.
	ex := authorized(t, f, c, matter, map[string]any{"destination": "operating", "invoice_ids": []string{inv2}, "total_cents": 20000, "installment_count": 1, "down_payment_cents": 0, "first_on": planDay(14)})
	g.AdvanceDays(3)
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	var payID string
	if err := f.app.Pool.QueryRow(`SELECT payment_id FROM core.payment_plan_occurrences WHERE plan_id=$1`, ex).Scan(&payID); err != nil {
		t.Fatal(err)
	}
	p := f.staff.must(200, "GET", "/api/v1/payments/"+payID, nil).json
	if num(t, p, "unapplied_cents") != 15000 || p["payment_plan_id"] != ex || num(t, f.staff.must(200, "GET", "/api/v1/invoices/"+inv2, nil).json, "balance_due_cents") != 0 {
		t.Fatalf("excess payment %v", p)
	}
}

// firstOccurrence is the plan's first recorded LawPay occurrence id.
func (f *fin) firstOccurrence(plan string) string {
	f.t.Helper()
	var id string
	if err := f.app.Pool.QueryRow(`SELECT provider_occurrence_id FROM core.payment_plan_occurrences WHERE plan_id=$1 ORDER BY due_on LIMIT 1`, plan).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// sentInvoice bills hours of time at $100 on matter and sends the invoice.
func (f *fin) sentInvoice(matter string, hours int) string {
	f.t.Helper()
	f.timeEntry(matter, hours*10, 10000)
	drafts := f.admin.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter})
	id := str(f.t, items(f.t, drafts)[0], "id")
	f.atty.must(200, "POST", "/api/v1/invoices/"+id+"/approve", nil)
	f.atty.must(200, "POST", "/api/v1/invoices/"+id+"/send", map[string]any{"deliver": "file"})
	return id
}

// TestPLN07FailedInstallment: a declined installment makes the plan past due; the client
// gets an email with the payment method link, the attorney and admins get an in-app notice
// and an email; the client changes the card; staff take the past due installment once.
func TestPLN07FailedInstallment(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	id := authorized(t, f, c, matter, nil)
	rec := str(t, f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json, "recurring_id")
	g.OccurrenceOutcomes(rec, fake.Decline)
	g.AdvanceDays(2)
	calls := g.ChargeCalls
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	if g.ChargeCalls != calls {
		t.Fatalf("a failed installment led to %d charge calls", g.ChargeCalls-calls)
	}
	if got["status"] != "past_due" || planEvents(f, "payments.plan_occurrence_failed", f.firstOccurrence(id)) != 1 {
		t.Fatalf("plan %v", got)
	}
	client := f.smtp.to("avery@example.test")
	if len(client) == 0 || !strings.Contains(mailText(t, client[len(client)-1]), "https://firm.example/portal/plans/"+id+"/method") {
		t.Fatalf("client failure email %+v", client)
	}
	if f.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_plan_failed' AND user_id=$1`, f.attyID) != 1 || f.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_plan_failed' AND user_id=$1`, f.adminID) != 1 {
		t.Fatal("in-app notices")
	}
	if len(f.smtp.to(attyEmail)) == 0 {
		t.Fatal("attorney failure email")
	}
	// A second read of the same failure notifies nobody again.
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_plan_failed'`) != 2 {
		t.Fatal("repeat notices")
	}

	// The client changes the card on the method page.
	page := c.must(200, "GET", "/portal/plans/"+id+"/method", nil)
	v := planPageForms(t, page.body, "/portal/plans/"+id+"/method")[0]
	v.Set("token_id", "tok_test_card_new")
	if r := planSubmit(c, "/portal/plans/"+id+"/method", v); r.code != 200 || !strings.Contains(r.body, "card or bank account is changed") {
		t.Fatalf("method %d %s", r.code, r.body)
	}
	if g.RecurringToken(rec) != "tok_test_card_new" || planEvents(f, "payment_plan.method_changed", id) != 1 {
		t.Fatal("new card not passed to LawPay")
	}

	// Staff take the past due installment once; it counts toward the plan.
	plan := f.staff.must(200, "GET", "/billing/plans/"+id, nil)
	occ := f.firstOccurrence(id)
	if !strings.Contains(plan.body, "/billing/plans/"+id+"/take?occurrence_id="+occ) {
		t.Fatal("no take link on the failed installment")
	}
	take := f.staff.must(200, "GET", "/billing/plans/"+id+"/take?occurrence_id="+occ, nil)
	tv := planPageForms(t, take.body, "/billing/plans/"+id+"/take")[0]
	tv.Set("token_id", fake.CardToken)
	before := g.ChargeCalls
	if r := planSubmit(f.staff, "/billing/plans/"+id+"/take", tv); r.code != 200 || !strings.Contains(r.body, "counts toward the plan") {
		t.Fatalf("take %d %s", r.code, r.body)
	}
	if r := planSubmit(f.staff, "/billing/plans/"+id+"/take", tv); g.ChargeCalls != before+1 {
		t.Fatalf("take charged twice: %d", r.code)
	}
	got = f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	if got["status"] != "active" || num(t, got, "paid_cents") != 30000 {
		t.Fatalf("after take %v", got)
	}
	if f.count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE plan_id=$1 AND status='taken'`, id) != 1 {
		t.Fatal("occurrence not taken")
	}
	// LawPay's later answer about the same occurrence doesn't record it again.
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if num(t, f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json, "paid_cents") != 30000 {
		t.Fatal("taken installment recorded twice")
	}
}

// TestPLN08CancelAndCloseWarning: closing a matter warns while a plan runs; cancel calls
// LawPay's cancel and keeps past payments.
func TestPLN08CancelAndCloseWarning(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	id := authorized(t, f, c, matter, map[string]any{"down_payment_cents": 10000, "total_cents": 100000})
	close := f.staff.must(200, "GET", "/practice/matters/"+matter+"/close", nil)
	if !strings.Contains(close.body, `data-warning="active_payment_plan"`) || !strings.Contains(close.body, "$1,000.00 payment plan") {
		i := strings.Index(close.body, "<main")
		t.Fatalf("close warning missing: %s", close.body[i:])
	}
	page := f.staff.must(200, "GET", "/billing/plans/"+id, nil)
	v := planPageForms(t, page.body, "/billing/plans/"+id+"/cancel")[0]
	if r := planSubmit(f.staff, "/billing/plans/"+id+"/cancel", v); r.code != 200 || !strings.Contains(r.body, "cancelled") {
		t.Fatalf("cancel %d %s", r.code, r.body)
	}
	if g.RecurringCalls["CancelRecurring"] != 1 || planEvents(f, "payments.plan_cancelled", id) != 1 {
		t.Fatal("LawPay cancel")
	}
	got := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	if got["status"] != "cancelled" || f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND status='completed'`, str(t, got, "down_payment_id")) != 1 {
		t.Fatalf("after cancel %v", got)
	}
	if strings.Contains(f.staff.must(200, "GET", "/practice/matters/"+matter+"/close", nil).body, "active_payment_plan") {
		t.Fatal("warning after cancel")
	}
	// The client cancels their own plan from the portal.
	id2 := authorized(t, f, c, matter, nil)
	pp := c.must(200, "GET", "/portal/plans/"+id2, nil)
	cv := planPageForms(t, pp.body, "/portal/plans/"+id2+"/cancel")[0]
	if r := planSubmit(c, "/portal/plans/"+id2+"/cancel", cv); r.code != 200 || !strings.Contains(r.body, "is cancelled") {
		t.Fatalf("client cancel %d %s", r.code, r.body)
	}
	if g.RecurringCalls["CancelRecurring"] != 2 {
		t.Fatal("client cancel did not reach LawPay")
	}
}

// TestPLN09DeclinedAuthorization: a declined card at authorize leaves the plan offered with
// nothing recorded, and LawPay isn't called again without a new submit.
func TestPLN09DeclinedAuthorization(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	id := str(t, f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 40000, "down_payment_cents": 10000,
		"installment_count": 3, "interval": "month", "first_on": planDay(2), "destination": "trust"}).json, "id")
	g.Script("decline")
	r := c.do("POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true})
	if r.code != 422 || r.json["code"] != "card_declined" {
		t.Fatalf("decline %d %s", r.code, r.body)
	}
	got := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	if got["status"] != "offered" || f.count(`SELECT count(*) FROM core.payments WHERE source='lawpay'`) != 0 || g.ChargeCalls != 1 {
		t.Fatalf("after decline %v", got)
	}
	// A network failure is an unclear outcome: the plan stays offered and isn't retried.
	g.Script("network")
	r = c.do("POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true})
	if r.code < 400 || g.ChargeCalls != 2 {
		t.Fatalf("network %d %s", r.code, r.body)
	}
}

// TestPLN14AgentOffersButCannotAuthorize: an agent's API token and MCP tools can list,
// offer and read plans, and are refused authorize; walls and roles hold.
func TestPLN14AgentOffersButCannotAuthorize(t *testing.T) {
	f, g := pmsCore(t)
	matter, _ := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	staffID := str(t, f.staff.must(200, "GET", "/api/v1/me", nil).json, "id")
	agent := newClient(t, f.srv.URL)
	agent.bearer = str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{
		"name": "plan agent", "owner_user_id": staffID, "scopes": []string{"payments:read", "payments:write", "matters:read"}}).json, "secret")
	body := map[string]any{"matter_id": matter, "total_cents": 60000, "installment_count": 2, "interval": "month", "first_on": planDay(2), "destination": "trust"}
	rpc := func(name string, args map[string]any) resp {
		return agent.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	}
	created := rpc("createPaymentPlan", map[string]any{"body": body, "idempotency_key": "agent-offer"})
	if created.code != 200 || strings.Contains(created.body, `"isError":true`) || !strings.Contains(created.body, "offered") {
		t.Fatalf("agent offer %s", created.body)
	}
	id := str(t, planOf(t, f, matter), "id")
	if r := rpc("getPaymentPlan", map[string]any{"path": map[string]any{"plan_id": id}}); strings.Contains(r.body, `"isError":true`) || !strings.Contains(r.body, id) {
		t.Fatalf("agent read %s", r.body)
	}
	if r := rpc("listPaymentPlans", map[string]any{"query": map[string]any{"matter_id": matter}}); strings.Contains(r.body, `"isError":true`) || !strings.Contains(r.body, id) {
		t.Fatalf("agent list %s", r.body)
	}
	auth := rpc("authorizePaymentPlan", map[string]any{"path": map[string]any{"plan_id": id}, "body": map[string]any{"token_id": fake.CardToken, "authorize": true}, "idempotency_key": "agent-auth"})
	if !strings.Contains(auth.body, `"isError":true`) || !strings.Contains(auth.body, "forbidden") || g.ChargeCalls != 0 || g.RecurringCalls["CreateRecurring"] != 0 {
		t.Fatalf("agent authorize %s", auth.body)
	}
	if r := agent.do("POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true}); r.code != 403 {
		t.Fatalf("token authorize %d", r.code)
	}
	if r := agent.do("POST", "/api/v1/payment-plans/"+id+"/take-installment", map[string]any{"token_id": fake.CardToken, "occurrence_id": "x"}); r.code != 403 {
		t.Fatalf("token take %d", r.code)
	}
	// Scopes: a read-only token can't offer.
	reader := newClient(t, f.srv.URL)
	reader.bearer = str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{
		"name": "plan reader", "owner_user_id": staffID, "scopes": []string{"payments:read"}}).json, "secret")
	if r := reader.do("POST", "/api/v1/payment-plans", body); r.code != 403 {
		t.Fatalf("read-only token offered: %d", r.code)
	}
	reader.must(200, "GET", "/api/v1/payment-plans?matter_id="+matter, nil)
	// The accountant reads plans and can't offer one.
	f.acct.must(200, "GET", "/api/v1/payment-plans/"+id, nil)
	if r := f.acct.do("POST", "/api/v1/payment-plans", body); r.code != 403 {
		t.Fatalf("accountant offered: %d", r.code)
	}
	// Walls: a staff member outside the wall sees nothing of the plan.
	adminP := domain.Principal{UserID: domain.ID(f.adminID), Roles: []domain.Role{domain.RoleAdmin}}
	if err := f.app.Practice.SetWall(context.Background(), adminP, domain.ID(matter), []domain.ID{domain.ID(f.attyID)}); err != nil {
		t.Fatal(err)
	}
	if r := f.staff.do("GET", "/api/v1/payment-plans/"+id, nil); r.code != 404 && r.code != 403 {
		t.Fatalf("walled plan read %d", r.code)
	}
	if list := items(t, f.staff.must(200, "GET", "/api/v1/payment-plans", nil)); len(list) != 0 {
		t.Fatal("walled plan listed")
	}
	if r := f.staff.do("GET", "/billing/plans/"+id, nil); r.code != 404 && r.code != 403 {
		t.Fatalf("walled plan page %d", r.code)
	}
	if r := f.staff.do("POST", "/api/v1/payment-plans", body); r.code != 404 && r.code != 403 {
		t.Fatalf("walled offer %d", r.code)
	}
	f.atty.must(200, "GET", "/api/v1/payment-plans/"+id, nil)
}

// TestPLN13PlanHoldsNoSecrets: after offering, authorizing, recording, failing, changing the
// card and cancelling, no core table other than the secret store, no page, response, event
// or log line holds the Hosted Fields token, the LawPay secret key or a card number.
func TestPLN13PlanHoldsNoSecrets(t *testing.T) {
	var logs strings.Builder
	restore := captureLog(&logs)
	defer restore()
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	id := authorized(t, f, c, matter, map[string]any{"down_payment_cents": 30000, "total_cents": 120000})
	rec := str(t, f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json, "recurring_id")
	g.OccurrenceOutcomes(rec, fake.Decline)
	g.AdvanceDays(2)
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.must(200, "POST", "/api/v1/payment-plans/"+id+"/method", map[string]any{"token_id": "tok_test_secret_new"})
	var seen []string
	seen = append(seen, f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).body,
		f.staff.must(200, "GET", "/api/v1/payment-plans/"+id+"/occurrences", nil).body,
		f.staff.must(200, "GET", "/billing/plans/"+id, nil).body,
		c.must(200, "GET", "/portal/plans/"+id, nil).body,
		f.staff.must(200, "GET", "/practice/matters/"+matter+"?tab=time", nil).body)
	// LawPay refuses a schedule, a card change and a cancel with an error answer whose
	// message repeats the card number, bank account, routing number and both tokens, once
	// with a code Togavsu doesn't know that carries the card number.
	other := str(t, f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 60000, "installment_count": 2,
		"interval": "month", "first_on": planDay(2), "destination": "trust"}).json, "id")
	g.RefuseNext("CreateRecurring", pln13Refusal(http.StatusPaymentRequired, "card_declined"))
	refused := c.do("POST", "/api/v1/payment-plans/"+other+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true})
	if refused.code < http.StatusBadRequest || !strings.Contains(refused.body, "The card or bank account was declined. Nothing was charged or changed.") {
		t.Fatalf("authorize LawPay refused: %d %s", refused.code, refused.body)
	}
	g.RefuseNext("UpdateRecurringMethod", pln13Refusal(http.StatusBadRequest, "card_"+pln13CardNumber))
	method := c.do("POST", "/api/v1/payment-plans/"+id+"/method", map[string]any{"token_id": fake.BankToken})
	if method.code < http.StatusBadRequest {
		t.Fatalf("card change LawPay refused: %d %s", method.code, method.body)
	}
	g.RefuseNext("CancelRecurring", pln13Refusal(http.StatusBadRequest, "invalid_request"))
	cancel := f.staff.do("POST", "/api/v1/payment-plans/"+id+"/cancel", nil)
	if cancel.code < http.StatusBadRequest || !strings.Contains(cancel.body, "LawPay didn't cancel the plan") {
		t.Fatalf("cancel LawPay refused: %d %s", cancel.code, cancel.body)
	}
	seen = append(seen, refused.body, method.body, cancel.body, f.staff.must(200, "GET", "/billing/plans/"+id, nil).body,
		f.staff.must(200, "GET", "/billing/plans/"+other, nil).body)
	f.staff.must(200, "POST", "/api/v1/payment-plans/"+id+"/cancel", nil)
	for _, m := range f.smtp.messages() {
		seen = append(seen, m.Data, mailText(t, m))
	}
	seen = append(seen, logs.String())
	secrets := []string{fake.CardToken, fake.BankToken, "tok_test_secret_new", "synthetic-secret", "4242424242424242", pln13CardNumber, pln13BankAccount, pln13RoutingNumber}
	for _, s := range seen {
		for _, secret := range secrets {
			if strings.Contains(s, secret) {
				t.Fatalf("%q shown: %.300s", secret, s)
			}
		}
	}
	// Every text column of every core table, secret store aside.
	su := f.superuser()
	rows, err := su.Query(`SELECT table_name, column_name FROM information_schema.columns WHERE table_schema='core' AND data_type IN ('text','character varying','jsonb','json') AND table_name NOT IN ('secrets','setting_secrets')`)
	if err != nil {
		t.Fatal(err)
	}
	type col struct{ table, name string }
	var cols []col
	for rows.Next() {
		var c col
		if err := rows.Scan(&c.table, &c.name); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	rows.Close()
	for _, cl := range cols {
		for _, secret := range secrets {
			var n int
			q := `SELECT count(*) FROM core."` + cl.table + `" WHERE "` + cl.name + `"::text LIKE '%' || $1 || '%'`
			if err := su.QueryRow(q, secret).Scan(&n); err != nil {
				continue
			}
			if n > 0 {
				t.Errorf("core.%s.%s holds %q", cl.table, cl.name, secret)
			}
		}
	}
	if f.count(`SELECT count(*) FROM core.events WHERE action LIKE 'payments.plan_%'`) < 3 {
		t.Fatal("plan events missing")
	}
}

// TestPLN58PlansNeedAProcessorThatRunsThem: with a processor module that doesn't provide
// payment.plans.v1, the Billing tab says so instead of offering New payment plan, and
// offering a plan is refused (PRD 5.8).
func TestPLN58PlansNeedAProcessorThatRunsThem(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("pay-proc", &processorInbox{})
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extProcessorManifest))); problem != "" {
		t.Fatalf("install pay-proc: %s", problem)
	}
	x.approveOnTab("pay-proc")
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "pay-proc"})
	matter, _ := x.matter("Sample v. Placeholder", "avery@example.test", nil)
	const why = "Payment plans need LawPay or a payment module that supports plans."
	if ok, got := x.app.Billing.PlansAvailable(context.Background()); ok || got != why {
		t.Fatalf("plans available %v %q", ok, got)
	}
	tab := x.admin.must(200, "GET", "/practice/matters/"+matter+"?tab=time", nil)
	if !strings.Contains(tab.body, why) || strings.Contains(tab.body, "/billing/plans/new") {
		t.Fatal("Billing tab line")
	}
	body := map[string]any{"matter_id": matter, "total_cents": 60000, "installment_count": 2, "interval": "month", "first_on": planDay(2), "destination": "trust"}
	if r := x.admin.do("POST", "/api/v1/payment-plans", body); r.code != 409 || !strings.Contains(r.body, why) {
		t.Fatalf("offer without plan support %d %s", r.code, r.body)
	}

	// A module that provides payment.plans.v1 with only three of its five operations
	// doesn't have the contract's setup, so plans stay off.
	three := "provides:\n  - contract: payment.plans.v1\n    operations:\n      - name: create_plan\n        path: /contracts/create_plan\n" +
		"      - name: update_method\n        path: /contracts/update_method\n      - name: cancel_plan\n        path: /contracts/cancel_plan\n"
	withScope := strings.Replace(extProcessorManifest, "  - scope: events:read\n", "  - scope: events:read\n  - scope: contracts:provide\n", 1)
	manifest := strings.Replace(withScope, "id: pay-proc", "id: plan-proc", 1) + three
	x.rt.Handle("plan-proc", &processorInbox{})
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install plan-proc: %s", problem)
	}
	x.approveOnTab("plan-proc")
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "plan-proc"})
	if ok, got := x.app.Billing.PlansAvailable(context.Background()); ok || got != why {
		t.Fatalf("plans with three of five operations %v %q", ok, got)
	}

	// With all its operations and approved scopes, plans show. The plan's pages load no
	// payment fields: the payer enters card or bank details on the module's own page.
	five := three + "      - name: schedule_invoice\n        path: /contracts/schedule_invoice\n      - name: cancel_scheduled\n        path: /contracts/cancel_scheduled\n" +
		"      - name: start_autopay_payment\n        path: /contracts/start_autopay_payment\n"
	manifest = strings.Replace(withScope, "id: pay-proc", "id: plan-proc-five", 1) + five
	x.rt.Handle("plan-proc-five", &processorInbox{})
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install plan-proc-five: %s", problem)
	}
	x.approveOnTab("plan-proc-five")
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "plan-proc-five"})
	// A trust plan on a module deposits to the Togavsu trust account.
	if r := x.admin.do("POST", "/api/v1/payment-plans", body); r.code != 400 || !strings.Contains(r.body, "Togavsu trust account") {
		t.Fatalf("module trust plan with no core trust account %d %s", r.code, r.body)
	}
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.core_trust_account", map[string]any{"value": x.account})
	if ok, got := x.app.Billing.PlansAvailable(context.Background()); !ok {
		t.Fatalf("plans with a provider: %q", got)
	}
	plan := x.admin.must(201, "POST", "/api/v1/payment-plans", body).json
	if plan["processor"] != "plan-proc-five" {
		t.Fatalf("plan processor %v", plan["processor"])
	}
	phone := x.admin.do("GET", "/billing/plans/"+str(t, plan, "id")+"/phone", nil)
	if phone.code != 200 || strings.Contains(phone.body, "hostedfields") || strings.Contains(phone.body, "card-number") || !strings.Contains(phone.body, "plan-module-form") {
		t.Fatalf("module plan page %d", phone.code)
	}
	var moduleLayout struct {
		Widgets []map[string]any `json:"widgets"`
	}
	if err := json.Unmarshal([]byte(x.admin.must(http.StatusOK, "GET", "/api/v1/me/layout?page=billing-plan-phone", nil).body), &moduleLayout); err != nil {
		t.Fatal(err)
	}
	for _, w := range moduleLayout.Widgets {
		if w["widget_id"] == "plan" || w["widget_id"] == "authorization" {
			w["hidden"] = true
		}
	}
	x.admin.must(http.StatusOK, "PUT", "/api/v1/me/layout?page=billing-plan-phone", map[string]any{"widgets": moduleLayout.Widgets})
	hidden := x.admin.must(http.StatusOK, "GET", "/billing/plans/"+str(t, plan, "id")+"/phone", nil).body
	if strings.Contains(hidden, `data-panel="plan"`) || strings.Contains(hidden, `data-panel="authorization"`) || !strings.Contains(hidden, `id="plan-pay-terms"`) || !strings.Contains(hidden, "Read this to the client") || !strings.Contains(hidden, `id="plan-module-form"`) {
		t.Fatal("a module phone form can be submitted without the wording or the terms")
	}
}

// captureLog sends the standard logger to w until restore.
func captureLog(w io.Writer) (restore func()) {
	prev := log.Writer()
	log.SetOutput(io.MultiWriter(prev, w))
	return func() { log.SetOutput(prev) }
}

// mailText is a delivered message's decoded text.
func mailText(t *testing.T, m smtpMsg) string { t.Helper(); return cu3MailText(t, m.Data) }

// TestPLNPRDNumbers runs PLN-01, PLN-02 and PLN-03 with the PRD's own numbers: a $1,200
// trust plan with $100 down and 11 monthly $100 installments from tomorrow is offered with
// the portal link, and authorizing sends one charge with max_occurrences 11 and max_amount
// 110000; $1,000 over 3 with no down payment previews $333.33 installments and $0.01 down.
func TestPLNPRDNumbers(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")

	preview := f.staff.must(200, "POST", "/api/v1/payment-plans/preview", map[string]any{"matter_id": matter, "total_cents": 100000, "down_payment_cents": 0,
		"installment_count": 3, "interval": "month", "first_on": planDay(1), "destination": "trust"}).json
	if num(t, preview, "installment_cents") != 33333 || num(t, preview, "down_payment_cents") != 1 {
		t.Fatalf("PLN-02 preview %v", preview)
	}

	plan := f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 120000, "down_payment_cents": 10000,
		"installment_count": 11, "interval": "month", "first_on": planDay(1), "destination": "trust"}).json
	id := str(t, plan, "id")
	if plan["status"] != "offered" || num(t, plan, "installment_cents") != 10000 {
		t.Fatalf("PLN-01 plan %v", plan)
	}
	mails := f.smtp.to("avery@example.test")
	if len(mails) != 1 || !strings.Contains(mailText(t, mails[0]), "https://firm.example/portal/plans/"+id) {
		t.Fatalf("PLN-01 offered email: %d", len(mails))
	}

	authorized := c.must(200, "POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true}).json
	if g.ChargeCalls != 1 || len(g.Charges) != 1 {
		t.Fatalf("PLN-03 charge calls %d", g.ChargeCalls)
	}
	ch := g.Charges[0]
	if ch.AmountCents != 10000 || ch.Recurring == nil || ch.Recurring.MaxOccurrences != 11 || ch.Recurring.MaxAmountCents != 110000 {
		t.Fatalf("PLN-03 charge %+v", ch)
	}
	if authorized["status"] != "active" || authorized["authorization_text"] == "" || authorized["authorized_at"] == nil || authorized["authorized_ip"] != "127.0.0.1" || authorized["authorized_by_user_id"] == nil {
		t.Fatalf("PLN-03 plan %v", authorized)
	}
}

// TestPLN06MethodChangeOutcomeUnknown: an unclear answer to the client's card change
// (payment.plans.v1 outcome_unknown for update_method) leaves the plan as it was, tells
// staff the change may or may not have gone through, and tries nothing again.
func TestPLN06MethodChangeOutcomeUnknown(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	id := authorized(t, f, c, matter, nil)
	before := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	rec := str(t, before, "recurring_id")
	attyMail := len(f.smtp.to(attyEmail))

	// LawPay takes the change, then the answer is lost.
	g.Script("lost")
	page := c.must(200, "GET", "/portal/plans/"+id+"/method", nil)
	v := planPageForms(t, page.body, "/portal/plans/"+id+"/method")[0]
	v.Set("token_id", "tok_test_card_new")
	r := planSubmit(c, "/portal/plans/"+id+"/method", v)
	if r.code < 400 || !strings.Contains(r.body, "couldn&#39;t confirm whether LawPay changed your card") {
		t.Fatalf("unclear change page %d %s", r.code, r.body)
	}
	after := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	if after["status"] != before["status"] || after["recurring_id"] != rec {
		t.Fatalf("plan changed: %v", after)
	}
	if g.RecurringCalls["UpdateRecurringMethod"] != 1 || planEvents(f, "payment_plan.method_changed", id) != 0 {
		t.Fatalf("change tried %d times", g.RecurringCalls["UpdateRecurringMethod"])
	}
	if f.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_plan_method_unknown' AND user_id=$1`, f.attyID) != 1 {
		t.Fatal("no notice to the attorney")
	}
	mails := f.smtp.to(attyEmail)
	if len(mails) != attyMail+1 || !strings.Contains(mailText(t, mails[len(mails)-1]), "may or may not have gone through") {
		t.Fatalf("attorney email %d", len(mails)-attyMail)
	}
	if f.count(`SELECT count(*) FROM core.audit_log WHERE entity_id=$1 AND new_value='change not confirmed by LawPay'`, id) != 1 {
		t.Fatal("no history row")
	}
	// The plan check reads LawPay as before and tries no change.
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g.RecurringCalls["UpdateRecurringMethod"] != 1 {
		t.Fatal("the change was tried again")
	}
}

// TestPLNWalledPlanLinks: a plan on a walled matter gives no portal link or email that
// names the matter to anyone outside the wall, and CORE-42's plan link applies the same
// checks (PRD 5.10, walls apply).
func TestPLNWalledPlanLinks(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c, clientUser := testkit.EnrollUser(t, f.app.Identity, f.srv.URL, f.admin.kit(), "Avery Sample", "avery@example.test", domain.ID(contact), domain.RoleClient)
	cl := wrapClient(c)
	body := map[string]any{"matter_id": matter, "total_cents": 60000, "installment_count": 2, "interval": "month", "first_on": planDay(2), "destination": "trust"}
	id := str(t, f.atty.must(201, "POST", "/api/v1/payment-plans", body).json, "id")
	sent := len(f.smtp.to("avery@example.test"))

	wall := func(users ...domain.ID) {
		t.Helper()
		if err := f.app.Practice.SetWall(context.Background(), domain.SystemPrincipal(), domain.ID(matter), users); err != nil {
			t.Fatal(err)
		}
	}
	wall(domain.ID(f.attyID))

	// Outside the wall: staff get no plan link, of either kind.
	for _, kind := range []string{"plan", "payment_method"} {
		if r := f.staff.do("GET", "/api/v1/portal/links?kind="+kind+"&id="+id, nil); r.code != 404 || strings.Contains(r.body, "/portal/plans/") {
			t.Fatalf("link outside the wall %s %d %s", kind, r.code, r.body)
		}
	}
	// Inside the wall, and for an admin, whom no wall keeps out, the link is refused
	// while the payer is outside it, and the plan can't be changed or offered again, so
	// no email names the matter.
	for _, who := range []*client{f.atty, f.admin} {
		if r := who.do("GET", "/api/v1/portal/links?kind=plan&id="+id, nil); r.code != 409 || strings.Contains(r.body, "/portal/plans/") {
			t.Fatalf("link with the payer outside the wall %d %s", r.code, r.body)
		}
	}
	changed := map[string]any{"total_cents": 70000}
	for k, v := range body {
		if k != "total_cents" {
			changed[k] = v
		}
	}
	if r := f.atty.do("PATCH", "/api/v1/payment-plans/"+id, changed); r.code != 409 {
		t.Fatalf("change with the payer outside the wall %d %s", r.code, r.body)
	}
	if r := f.atty.do("POST", "/api/v1/payment-plans", body); r.code != 409 || !strings.Contains(r.body, "isn't on the wall") {
		t.Fatalf("offer with the payer outside the wall %d %s", r.code, r.body)
	}
	if got := len(f.smtp.to("avery@example.test")); got != sent {
		t.Fatalf("%d emails to a payer outside the wall", got-sent)
	}
	if r := cl.do("GET", "/portal/plans/"+id, nil); r.code != 404 {
		t.Fatalf("payer outside the wall opened the plan %d", r.code)
	}

	// With the payer's portal user on the wall, the link, the email and the page work.
	wall(domain.ID(f.attyID), clientUser)
	if r := f.atty.must(200, "GET", "/api/v1/portal/links?kind=plan&id="+id, nil); !strings.Contains(r.body, "/portal/plans/"+id) {
		t.Fatalf("link inside the wall %s", r.body)
	}
	if r := f.staff.do("GET", "/api/v1/portal/links?kind=plan&id="+id, nil); r.code != 404 {
		t.Fatalf("staff outside the wall %d", r.code)
	}
	f.admin.must(200, "PATCH", "/api/v1/settings/lawpay.missed_charge_email_extra", map[string]any{"value": "extra@example.test"})
	adminMail := len(f.smtp.to(adminEmail))
	id2 := str(t, f.atty.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 40000, "down_payment_cents": 10000,
		"installment_count": 3, "interval": "two_weeks", "first_on": planDay(2), "destination": "trust"}).json, "id")
	mails := f.smtp.to("avery@example.test")
	if len(mails) != sent+1 || !strings.Contains(mailText(t, mails[len(mails)-1]), "/portal/plans/"+id2) {
		t.Fatal("no offer email to the payer on the wall")
	}
	cl.must(200, "GET", "/portal/plans/"+id2, nil)

	// Setup fails: the attorney on the wall and the admin, whom no wall keeps out, get the
	// full email; the extra address gets one that names no client or matter.
	g.Script("no_recurring_id")
	cl.must(200, "POST", "/api/v1/payment-plans/"+id2+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true})
	if got := f.staff.do("GET", "/api/v1/payment-plans/"+id2, nil); got.code != 404 {
		t.Fatalf("staff read a walled plan %d", got.code)
	}
	atty := f.smtp.to(attyEmail)
	if len(atty) == 0 || !strings.Contains(mailText(t, atty[len(atty)-1]), "Sample v. Placeholder") {
		t.Fatal("attorney on the wall got no setup email")
	}
	if admin := f.smtp.to(adminEmail); len(admin) != adminMail+1 || !strings.Contains(mailText(t, admin[len(admin)-1]), "Sample v. Placeholder") {
		t.Fatalf("admin got %d setup emails, want one naming the matter", len(admin)-adminMail)
	}
	extra := f.smtp.to("extra@example.test")
	if len(extra) != 1 {
		t.Fatalf("extra address got %d emails", len(extra))
	}
	if text := mailText(t, extra[0]); strings.Contains(text, "Sample v. Placeholder") || strings.Contains(text, "Avery") || !strings.Contains(text, "walled") {
		t.Fatalf("extra address email names the matter: %s", text)
	}

	// A failed installment: notices and staff email reach the wall and the admin only.
	id3 := str(t, f.atty.must(201, "POST", "/api/v1/payment-plans", body).json, "id")
	cl.must(200, "POST", "/api/v1/payment-plans/"+id3+"/authorize", map[string]any{"token_id": fake.CardToken, "authorize": true})
	rec := str(t, f.atty.must(200, "GET", "/api/v1/payment-plans/"+id3, nil).json, "recurring_id")
	g.OccurrenceOutcomes(rec, fake.Decline)
	g.AdvanceDays(3)
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.atty.must(200, "GET", "/api/v1/payment-plans/"+id3, nil).json["status"] != "past_due" {
		t.Fatal("plan not past due")
	}
	if f.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_plan_failed' AND user_id=$1`, f.attyID) != 1 ||
		f.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_plan_failed' AND user_id=$1`, f.adminID) != 1 ||
		f.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_plan_failed' AND user_id=$1`, str(t, f.staff.must(200, "GET", "/api/v1/me", nil).json, "id")) != 0 {
		t.Fatal("failure notices crossed the wall")
	}
	if n := len(f.smtp.to(adminEmail)) - adminMail; n != 2 {
		t.Fatalf("admin got %d emails, want the setup email and the failure email", n)
	}
	client := f.smtp.to("avery@example.test")
	if !strings.Contains(mailText(t, client[len(client)-1]), "/portal/plans/"+id3+"/method") {
		t.Fatal("payer on the wall got no method link")
	}
}

// TestPLNInstallmentIDsPerProcessor: LawPay and two payment modules number their
// installments and transactions on their own, so the same installment id and the same
// transaction id can come from each. Plans on all three run side by side (a plan stays with
// its recorded processor when payments.processor changes): each installment is recorded on
// its own plan with its own payment, a repeat records nothing more, a second plan on the
// same module can't take another plan's installment, and each payments.plan_occurrence_paid
// event names its own plan and payment.
func TestPLNInstallmentIDsPerProcessor(t *testing.T) {
	f, g := pmsCore(t)
	ctx := context.Background()
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")

	// The LawPay plan records its first installment from the fake.
	lawpayPlan := authorized(t, f, c, matter, map[string]any{"interval": "week", "installment_count": 2, "total_cents": 60000})
	g.AdvanceDays(2)
	if _, err := f.app.Billing.PollPlans(ctx); err != nil {
		t.Fatal(err)
	}
	var occ, tx string
	if err := f.app.Pool.QueryRow(`SELECT provider_occurrence_id, lawpay_transaction_id FROM core.payment_plan_occurrences WHERE plan_id=$1 AND status='paid'`, lawpayPlan).Scan(&occ, &tx); err != nil {
		t.Fatal(err)
	}
	if occ == "" || tx == "" {
		t.Fatalf("LawPay installment %q transaction %q", occ, tx)
	}

	// Two plans recorded with payment modules on the same matter: offered, then set as the
	// modules recorded them once they set up their schedules.
	modulePlan := func(module, recurring string) string {
		t.Helper()
		id := str(t, f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 60000,
			"installment_count": 2, "interval": "month", "first_on": planDay(10), "destination": "trust"}).json, "id")
		if _, err := f.app.Pool.Exec(`UPDATE core.payment_plans SET processor=$2, status='active', recurring_id=$3 WHERE id=$1`, id, module, recurring); err != nil {
			t.Fatal(err)
		}
		return id
	}
	push := func(module, eventID, plan, recurring string) error {
		data := `{"kind":"plan","plan_id":"` + plan + `","recurring_id":"` + recurring + `","autopay_id":null,"invoice_id":null,"scheduled_id":null,` +
			`"provider_occurrence_id":"` + occ + `","due_on":"` + planDay(10) + `","amount_cents":30000,"attempts":1,"transaction_id":"` + tx + `","paid_at":"` + time.Now().UTC().Format(time.RFC3339) + `"}`
		return f.app.Billing.RecordModulePlanEvent(ctx, module, "plan.occurrence_paid", eventID, []byte(data))
	}
	first := modulePlan("synthetic-plans", "synthetic-rec-1")
	second := modulePlan("synthetic-plans-two", "synthetic-rec-2")
	if err := push("synthetic-plans", "synthetic-evt-1", first, "synthetic-rec-1"); err != nil {
		t.Fatalf("first module's installment with LawPay's ids: %v", err)
	}
	if err := push("synthetic-plans-two", "synthetic-evt-2", second, "synthetic-rec-2"); err != nil {
		t.Fatalf("second module's installment with LawPay's ids: %v", err)
	}
	// A repeat under a new event id, and the next LawPay read, record nothing more.
	if err := push("synthetic-plans", "synthetic-evt-3", first, "synthetic-rec-1"); err != nil {
		t.Fatalf("repeat: %v", err)
	}
	if _, err := f.app.Billing.PollPlans(ctx); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{"lawpay": lawpayPlan, "synthetic-plans": first, "synthetic-plans-two": second}
	payments := map[string]string{}
	for processor, plan := range want {
		var payment string
		if err := f.app.Pool.QueryRow(`SELECT payment_id FROM core.payment_plan_occurrences WHERE processor=$1 AND provider_occurrence_id=$2 AND lawpay_transaction_id=$3 AND plan_id=$4 AND status='paid'`,
			processor, occ, tx, plan).Scan(&payment); err != nil {
			t.Fatalf("%s installment on its own plan: %v", processor, err)
		}
		if f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND source=$2 AND reference_number=$3 AND trust_entry_id IS NOT NULL`, payment, processor, tx) != 1 {
			t.Fatalf("%s installment's payment %s isn't its own trust deposit", processor, payment)
		}
		payments[processor] = payment
	}
	if f.count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE provider_occurrence_id=$1`, occ) != 3 || f.count(`SELECT count(*) FROM core.payments WHERE reference_number=$1`, tx) != 3 {
		t.Fatal("the same ids from three processors weren't recorded once each")
	}

	// The same module can't report one installment id for two of its plans.
	third := modulePlan("synthetic-plans", "synthetic-rec-3")
	if err := push("synthetic-plans", "synthetic-evt-4", third, "synthetic-rec-3"); err == nil || !strings.Contains(err.Error(), "another plan") {
		t.Fatalf("one module's installment id on a second plan: %v", err)
	}
	if f.count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE plan_id=$1`, third) != 0 {
		t.Fatal("the conflicting installment was recorded")
	}

	// Each event names its own processor's plan and payment.
	rows, err := f.app.Pool.Query(`SELECT record_id, matter_id, module_id FROM core.events WHERE action='payments.plan_occurrence_paid' AND record_type=$1 AND record_id=$2`, "payment_plan_occurrence", occ)
	if err != nil {
		t.Fatal(err)
	}
	var evs []domain.Event
	for rows.Next() {
		var ev domain.Event
		if err := rows.Scan(&ev.RecordID, &ev.MatterID, &ev.ModuleID); err != nil {
			t.Fatal(err)
		}
		ev.RecordType = "payment_plan_occurrence"
		evs = append(evs, ev)
	}
	rows.Close()
	if len(evs) != 3 {
		t.Fatalf("%d occurrence paid events; want one per processor", len(evs))
	}
	seen := map[string]bool{}
	for _, ev := range evs {
		processor := ev.ModuleID
		if processor == "" {
			processor = "lawpay"
		}
		plan, occurrence, payment, cents, err := f.app.Billing.PlanEventDetail(ctx, ev)
		if err != nil || plan != want[processor] || occurrence != occ || payment != payments[processor] || cents == nil || *cents != 30000 {
			t.Fatalf("%s event detail: plan %s occurrence %s payment %s cents %v err %v; want plan %s payment %s", processor, plan, occurrence, payment, cents, err, want[processor], payments[processor])
		}
		seen[processor] = true
	}
	if len(seen) != 3 {
		t.Fatalf("events from %v; want LawPay and both modules", seen)
	}
}

// TestPLN08CancelRecordsChargesSinceLastRead: LawPay charges an installment after
// Togavsu's last read, and the plan is cancelled before the next poll. A cancelled plan is
// never read again, so the cancel reads LawPay once LawPay confirms it and records that
// installment, its payment and its trust deposit before marking the plan cancelled.
func TestPLN08CancelRecordsChargesSinceLastRead(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	id := authorized(t, f, c, matter, map[string]any{"interval": "week", "installment_count": 3, "total_cents": 90000})
	// LawPay charges the first installment; Togavsu hasn't read it yet.
	g.AdvanceDays(2)
	if f.count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE plan_id=$1`, id) != 0 {
		t.Fatal("the installment was read before the cancel")
	}
	got := f.staff.must(200, "POST", "/api/v1/payment-plans/"+id+"/cancel", nil).json
	if got["status"] != "cancelled" || g.RecurringCalls["CancelRecurring"] != 1 {
		t.Fatalf("after cancel %v", got)
	}
	if num(t, got, "paid_cents") != 30000 || f.count(`SELECT count(*) FROM core.payment_plan_occurrences WHERE plan_id=$1 AND status='paid' AND lawpay_transaction_id<>''`, id) != 1 {
		t.Fatalf("the installment LawPay charged before the cancel wasn't recorded: %v", got)
	}
	if f.count(`SELECT count(*) FROM core.payments WHERE matter_id=$1 AND source='lawpay' AND amount_cents=30000 AND trust_entry_id IS NOT NULL`, matter) != 1 {
		t.Fatal("the installment isn't a trust deposit on the ledger")
	}
	if planEvents(f, "payments.plan_occurrence_paid", f.firstOccurrence(id)) != 1 || planEvents(f, "payments.plan_cancelled", id) != 1 {
		t.Fatal("plan events")
	}

	// A read that fails after LawPay cancels leaves the plan running in Togavsu; the cancel
	// again records the installment and then marks the plan cancelled.
	id2 := authorized(t, f, c, matter, map[string]any{"interval": "week", "installment_count": 3, "total_cents": 90000, "first_on": planDay(4)})
	g.AdvanceDays(3)
	g.Script("list_network")
	before := g.RecurringCalls["CancelRecurring"]
	if r := f.staff.do("POST", "/api/v1/payment-plans/"+id2+"/cancel", nil); r.code < 400 || r.json["code"] != "cancel_not_recorded" {
		t.Fatalf("cancel with a failed read: %d %s", r.code, r.body)
	}
	if got := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id2, nil).json; got["status"] != "active" {
		t.Fatalf("plan after a failed read %v", got)
	}
	got = f.staff.must(200, "POST", "/api/v1/payment-plans/"+id2+"/cancel", nil).json
	if got["status"] != "cancelled" || num(t, got, "paid_cents") != 30000 || g.RecurringCalls["CancelRecurring"] != before+2 {
		t.Fatalf("second cancel %v", got)
	}
}

// TestPLNModulePlanRefundsUndoApplications: a payment module's operating plan payment
// applied to the plan's invoices. A refund or a reversal of it gives its amount back to
// those invoices: the unapplied excess first, then the last applied invoice first, and a
// reversal gives back what refunds haven't (PRD 5.6, CORE-24).
func TestPLNModulePlanRefundsUndoApplications(t *testing.T) {
	f, _ := pmsCore(t)
	ctx := context.Background()
	matter, _ := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	f.admin.must(200, "PATCH", "/api/v1/settings/payments.plan_allow_operating", map[string]any{"value": true})
	balance := func(inv string) int64 {
		t.Helper()
		return num(t, f.staff.must(200, "GET", "/api/v1/invoices/"+inv, nil).json, "balance_due_cents")
	}
	// paidPlan is an operating plan on a payment module that charged total for invoices.
	paidPlan := func(n string, total int64, invoices ...string) string {
		t.Helper()
		id := str(t, f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": total, "installment_count": 1,
			"interval": "month", "first_on": planDay(10), "destination": "operating", "invoice_ids": invoices}).json, "id")
		recurring := "synthetic-refund-rec-" + n
		if _, err := f.app.Pool.Exec(`UPDATE core.payment_plans SET processor='synthetic-plans', status='active', recurring_id=$2 WHERE id=$1`, id, recurring); err != nil {
			t.Fatal(err)
		}
		amount := strconv.FormatInt(total, 10)
		data := `{"kind":"plan","plan_id":"` + id + `","recurring_id":"` + recurring + `","autopay_id":null,"invoice_id":null,"scheduled_id":null,` +
			`"provider_occurrence_id":"synthetic-refund-occ-` + n + `","due_on":"` + planDay(10) + `","amount_cents":` + amount + `,"attempts":1,"transaction_id":"synthetic-refund-tx-` + n + `","paid_at":"` + time.Now().UTC().Format(time.RFC3339) + `"}`
		if err := f.app.Billing.RecordModulePlanEvent(ctx, "synthetic-plans", "plan.occurrence_paid", "synthetic-refund-evt-"+n, []byte(data)); err != nil {
			t.Fatal(err)
		}
		var pay string
		if err := f.app.Pool.QueryRow(`SELECT payment_id FROM core.payment_plan_occurrences WHERE plan_id=$1`, id).Scan(&pay); err != nil {
			t.Fatal(err)
		}
		return pay
	}
	refund := func(pay string, cents int64) {
		t.Helper()
		f.admin.must(http.StatusCreated, "POST", "/api/v1/payments/"+pay+"/refunds", map[string]any{"amount_cents": cents, "reason": "Refunded by the payment module", "status": "completed"})
	}

	// $250 pays the $200 invoice and $50 of the $100 one.
	inv1, inv2 := f.sentInvoice(matter, 2), f.sentInvoice(matter, 1)
	pay := paidPlan("a", 25000, inv1, inv2)
	if balance(inv1) != 0 || balance(inv2) != 5000 {
		t.Fatalf("applied %d %d", balance(inv1), balance(inv2))
	}
	// A $30 refund comes off the last invoice applied.
	refund(pay, 3000)
	if balance(inv1) != 0 || balance(inv2) != 8000 {
		t.Fatalf("after a partial refund %d %d", balance(inv1), balance(inv2))
	}
	// The reversal gives back the other $220.
	f.admin.must(http.StatusOK, "POST", "/api/v1/payments/"+pay+"/reverse", map[string]any{"reason": "The payment module reversed the charge"})
	if balance(inv1) != 20000 || balance(inv2) != 10000 {
		t.Fatalf("after the reversal %d %d", balance(inv1), balance(inv2))
	}

	// $150 pays a $100 invoice and leaves $50 unapplied. A $50 refund is the unapplied
	// money; the next $20 comes off the invoice.
	inv3 := f.sentInvoice(matter, 1)
	pay = paidPlan("b", 15000, inv3)
	if p := f.staff.must(200, "GET", "/api/v1/payments/"+pay, nil).json; num(t, p, "unapplied_cents") != 5000 || balance(inv3) != 0 {
		t.Fatalf("excess payment %v", p)
	}
	refund(pay, 5000)
	if balance(inv3) != 0 {
		t.Fatalf("refunding the unapplied excess changed the invoice: %d", balance(inv3))
	}
	refund(pay, 2000)
	if balance(inv3) != 2000 {
		t.Fatalf("after refunding into the applied part %d", balance(inv3))
	}
}

// TestPLNHostedFieldsFollowThePlansProcessor: a LawPay plan's card and bank pages load
// LawPay's Hosted Fields from the plan's own recorded processor. After the firm switches
// payments.processor to a payment module, the client still changes the plan's card and
// staff still take a past due installment on LawPay's fields (PRD 5.8).
func TestPLNHostedFieldsFollowThePlansProcessor(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	id := authorized(t, f, c, matter, nil)
	rec := str(t, f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json, "recurring_id")
	g.OccurrenceOutcomes(rec, fake.Decline)
	g.AdvanceDays(2)
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The firm now sends new payments to a payment module.
	if _, err := f.app.Pool.Exec(`DELETE FROM core.settings WHERE key='payments.processor'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.Exec(`INSERT INTO core.settings (id, created_at, updated_at, created_by, key, value) VALUES ('synthetic-processor-setting', 1, 1, $1, 'payments.processor', 'synthetic-plans')`, f.adminID); err != nil {
		t.Fatal(err)
	}
	if v, _ := f.app.Settings.Get(context.Background(), "payments.processor"); v != "synthetic-plans" {
		t.Fatalf("payments.processor %q", v)
	}
	hosted, _ := f.app.Settings.Get(context.Background(), "lawpay.hosted_fields_url")
	lawpayForm := func(body string) {
		t.Helper()
		for _, form := range formRe.FindAllStringSubmatch(body, -1) {
			if a := attrs(form[1]); a["id"] == "plan-form" {
				if a["data-public-key"] != "synthetic-public" || a["data-hosted-fields"] != hosted {
					t.Fatalf("plan form doesn't carry LawPay's Hosted Fields: %v", a)
				}
				return
			}
		}
		t.Fatalf("no LawPay plan form in %s", body)
	}
	method := c.must(200, "GET", "/portal/plans/"+id+"/method", nil)
	lawpayForm(method.body)
	take := f.staff.must(200, "GET", "/billing/plans/"+id+"/take?occurrence_id="+f.firstOccurrence(id), nil)
	lawpayForm(take.body)
	// The script loads the fields from the form, never from the firm's current processor.
	js := c.must(200, "GET", "/portal/plans/hostedfields.js", nil).body
	if strings.Contains(js, "/api/v1/payments/hosted-fields") || strings.Contains(js, "config.processor") || !strings.Contains(js, "data-public-key") {
		t.Fatal("the plan script depends on the firm's current processor")
	}
	v := planPageForms(t, method.body, "/portal/plans/"+id+"/method")[0]
	v.Set("token_id", "tok_test_card_switch")
	if r := planSubmit(c, "/portal/plans/"+id+"/method", v); r.code != 200 || !strings.Contains(r.body, "is changed") {
		t.Fatalf("method %d %s", r.code, r.body)
	}
	if g.RecurringToken(rec) != "tok_test_card_switch" {
		t.Fatal("the new card didn't reach LawPay")
	}
}

// TestPLNBankAccountOnPlanPages: the plan pages offer a card or a bank account (ACH) in
// LawPay's Hosted Fields (PRD 5.5). A bank account's token sets the plan up like a card's,
// and the down payment and each installment are recorded as ACH payments.
func TestPLNBankAccountOnPlanPages(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", "avery@example.test", nil)
	c := pmsClient(t, f, contact, "avery@example.test")
	id := str(t, f.staff.must(201, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": matter, "total_cents": 70000, "down_payment_cents": 10000,
		"installment_count": 2, "interval": "week", "first_on": planDay(2), "destination": "trust"}).json, "id")
	bankFields := func(body string) {
		t.Helper()
		for _, want := range []string{`name="pay_with" value="card"`, `name="pay_with" value="bank"`, "Bank account (ACH)", `id="routing-number"`, `id="bank-account-number"`, `id="bank-account-type"`, `id="bank-holder"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("plan page lacks %s", want)
			}
		}
	}
	page := c.must(200, "GET", "/portal/plans/"+id, nil)
	bankFields(page.body)
	f.admin.must(200, "PATCH", "/api/v1/settings/payments.plan_allow_staff_enrollment", map[string]any{"value": true})
	bankFields(f.staff.must(200, "GET", "/billing/plans/"+id+"/phone", nil).body)
	js := c.must(200, "GET", "/portal/plans/hostedfields.js", nil).body
	for _, want := range []string{"bank_account_number", "routing_number", "account_holder_type", "account_type", "given_name", "surname"} {
		if !strings.Contains(js, want) {
			t.Fatalf("plan script lacks %s", want)
		}
	}
	v := planPageForms(t, page.body, "/portal/plans/"+id)[0]
	v.Set("token_id", fake.BankToken)
	v.Set("authorize", "true")
	if r := planSubmit(c, "/portal/plans/"+id, v); r.code != 200 || !strings.Contains(r.body, "is set up") {
		t.Fatalf("authorize with a bank account %d %s", r.code, r.body)
	}
	got := f.staff.must(200, "GET", "/api/v1/payment-plans/"+id, nil).json
	if got["status"] != "active" || f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND method='ach'`, str(t, got, "down_payment_id")) != 1 {
		t.Fatalf("bank plan %v", got)
	}
	g.AdvanceDays(2)
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.count(`SELECT count(*) FROM core.payments p JOIN core.payment_plan_occurrences o ON o.payment_id = p.id WHERE o.plan_id=$1 AND p.method='ach'`, id) != 1 {
		t.Fatal("the bank installment isn't recorded as an ACH payment")
	}
}
