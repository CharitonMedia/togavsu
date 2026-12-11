package coretest_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// TestPLNModuleReadsPlanAsItself: a module with payments:read reads one payment plan with
// its own token, as a texting module does before it sends a plan notice. It gets the
// payer the staff picked, who need not be the client, and the plan's current status, and
// nothing else: no amounts, dates, invoices, authorization record or LawPay ids, over REST
// or MCP. A plan on a walled matter answers not_found, a module without payments:read is
// refused, and listing plans stays viewer-only.
func TestPLNModuleReadsPlanAsItself(t *testing.T) {
	c := coretest.New(t)
	c.EnablePaymentPlans()
	const texter, other = "plan-texter", "plan-no-payments"
	var mu sync.Mutex
	var delivered []modulekit.Event
	c.Serve(texter, func(m coretest.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, body, err := coretest.ReadDelivery(m, r)
			if err != nil {
				http.Error(w, "bad signature", http.StatusUnauthorized)
				return
			}
			ev, err := modulekit.ParseEvent(body)
			if err != nil {
				http.Error(w, "bad event", http.StatusBadRequest)
				return
			}
			mu.Lock()
			delivered = append(delivered, ev)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		})
	})
	install2d(t, c, texter, []string{"payments:read", "contacts:read"}, "", func(files map[string][]byte) {
		files[modulekit.ManifestFile] = []byte(strings.Replace(string(files[modulekit.ManifestFile]), "events:\n", "events:\n  - payments.plan_offered\n  - payments.plan_occurrence_failed\n", 1))
	})
	c.Handle(other, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	install2d(t, c, other, []string{"contacts:read"}, "")
	first := time.Now().AddDate(0, 0, 10).Format(time.DateOnly)
	notice := []string{"id", "matter_id", "payer_contact_id", "status"}

	// The client's own plan: the module sees it offered, then active once authorized.
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 100000, 10000, 3, "month", first)
	got := c.ModulePaymentPlan(texter, plan.ID)
	if got.ID != plan.ID || got.PayerContactID != c.ClientContact || got.Status != "offered" {
		t.Fatalf("module read offered plan: %+v", got)
	}
	if !slices.Equal(keys(got.Raw), notice) {
		t.Fatalf("module read of an offered plan: %v", keys(got.Raw))
	}
	authorized := c.AuthorizePaymentPlan(c.Client, plan.ID)
	got = c.ModulePaymentPlan(texter, plan.ID)
	if got.Status != "active" || !slices.Equal(keys(got.Raw), notice) {
		t.Fatalf("module re-read after authorize: %v", got.Raw)
	}
	// Staff still read the whole plan, authorization record included.
	staff := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/payment-plans/"+plan.ID, nil).JSON
	for _, k := range []string{"total_cents", "installments", "invoice_ids", "authorized_ip", "authorization_text"} {
		if _, ok := staff[k]; !ok {
			t.Fatalf("staff read lost %s: %v", k, keys(staff))
		}
	}

	// A payer who isn't the client: another contact on the matter.
	matter, _ := c.Matter("Sample v. Placeholder", "avery@client.example", nil)
	payer, _ := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Riley", "family_name": "Placeholder"}).JSON["id"].(string)
	c.Admin.Must(http.StatusCreated, "POST", "/api/v1/contact-emails", map[string]any{
		"contact_id": payer, "label": "home", "email": "riley@payer.example", "primary": true})
	c.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": matter, "contact_id": payer, "role": "authorized user"})
	paid := c.OfferPaymentPlan(matter, payer, 50000, 0, 2, "month", first)
	if got := c.ModulePaymentPlan(texter, paid.ID); got.PayerContactID != payer || got.Status != "offered" {
		t.Fatalf("module read of a plan paid by another contact: %+v", got)
	}

	// MCP parity: the same read as a tool.
	out := toolResult2d(t, c.ModuleClient(texter), "getPaymentPlan", map[string]any{"path": map[string]string{"plan_id": paid.ID}}, false)
	if out["payer_contact_id"] != payer || out["status"] != "offered" || !slices.Equal(keys(out), notice) {
		t.Fatalf("MCP plan read: %v", out)
	}
	out = toolResult2d(t, c.ModuleClient(texter), "getPaymentPlan", map[string]any{"path": map[string]string{"plan_id": plan.ID}}, false)
	if out["status"] != "active" || !slices.Equal(keys(out), notice) {
		t.Fatalf("MCP read of an authorized plan: %v", out)
	}

	// Exercise the actual approved notice subscriptions and amounts, using only the LawPay fake.
	c.LawPay.ChargeInstallment(authorized.RecurringID, first, false)
	c.CheckPaymentPlans()
	c.DeliverEvents()
	mu.Lock()
	seen := map[string]bool{}
	for _, ev := range delivered {
		if !strings.HasPrefix(ev.Action, "payments.") || ev.PlanID != plan.ID {
			continue
		}
		var expected int64
		switch ev.Action {
		case "payments.plan_offered":
			expected = plan.TotalCents
		case "payments.plan_occurrence_failed":
			expected = plan.InstallmentCents
		default:
			t.Errorf("unexpected payment subscription delivery: %s", ev.Action)
			continue
		}
		if ev.AmountCents == nil || *ev.AmountCents != expected {
			t.Errorf("%s amount: %+v want %d", ev.Action, ev.AmountCents, expected)
		}
		seen[ev.Action] = true
	}
	mu.Unlock()
	for _, action := range []string{"payments.plan_offered", "payments.plan_occurrence_failed"} {
		if !seen[action] {
			t.Errorf("missing notice %s", action)
		}
	}
	if got := c.ModulePaymentPlan(texter, plan.ID); got.Status != "past_due" {
		t.Fatalf("module read after failed installment: %+v", got)
	}

	// Walls: the module's own token sits outside every wall.
	c.Wall(matter, c.Attorney)
	if r := c.ModuleClient(texter).Do("GET", "/api/v1/payment-plans/"+paid.ID, nil); r.Code != http.StatusNotFound || r.JSON["code"] != "not_found" {
		t.Fatalf("module read a walled plan: %d %s", r.Code, r.Body)
	}
	c.Attorney.Must(http.StatusOK, "GET", "/api/v1/payment-plans/"+paid.ID, nil)

	// No payments:read: refused. Listing and the occurrences list stay viewer-only.
	if r := c.ModuleClient(other).Do("GET", "/api/v1/payment-plans/"+plan.ID, nil); r.Code != http.StatusForbidden {
		t.Fatalf("module without payments:read: %d %s", r.Code, r.Body)
	}
	for _, path := range []string{"/api/v1/payment-plans", "/api/v1/payment-plans/" + plan.ID + "/occurrences"} {
		if r := c.ModuleClient(texter).Do("GET", path, nil); r.Code != http.StatusForbidden || r.JSON["code"] != "scope_denied" {
			t.Fatalf("module own token on %s: %d %s", path, r.Code, r.Body)
		}
	}
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
