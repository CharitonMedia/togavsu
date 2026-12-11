package coretest_test

import (
	"crypto/ed25519"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

const cu3Manifest = `id: reminder-fixture
name: Reminder fixture
version: "1.0.0"
author: Example Law LLC
container:
  image: ghcr.io/example/reminder-fixture
  digest: sha256:7777777777777777777777777777777777777777777777777777777777777777
  port: 8080
  events: /events
permissions:
  - scope: events:read
  - scope: matters:read
  - scope: invoices:read
  - scope: calendar:read
  - scope: payments:read
events:
  - invoices.*
  - calendar.*
  - payments.*
`

// TestCU302KitEvents is CU3-02 through the public kit: a module built only from
// pkg/modulekit and coretest receives the core update 3 events it subscribes to, verified
// and decoded with the kit, and none about the walled matter. It also reads a plan's
// portal link (CU3-03) with its own token.
func TestCU302KitEvents(t *testing.T) {
	c := coretest.New(t)
	var mu sync.Mutex
	got := map[string]modulekit.Event{}
	c.Serve("reminder-fixture", func(m coretest.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, body, err := coretest.ReadDelivery(m, r)
			if err != nil {
				http.Error(w, "bad signature", http.StatusUnauthorized)
				return
			}
			ev, err := modulekit.ParseEvent(body)
			if err != nil {
				http.Error(w, "bad body", http.StatusBadRequest)
				return
			}
			mu.Lock()
			got[ev.Action+" "+ev.MatterID] = ev
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		})
	})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := modulekit.Build(priv, map[string][]byte{modulekit.ManifestFile: []byte(cu3Manifest)})
	if err != nil {
		t.Fatal(err)
	}
	c.TrustKey("Reminder fixture key", pub)
	c.Install(signed)
	c.ApproveAll("reminder-fixture")

	// Plan events follow the plan's live payment read, so they name a real plan. The
	// walled matter's copies name the same plan and stay behind that matter's wall.
	c.EnablePaymentPlans()
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 30000, 0, 3, "month", time.Now().UTC().AddDate(0, 0, 10).Format(time.DateOnly)).ID
	for _, matter := range []string{c.Open, c.Walled} {
		for _, action := range modulekit.PaymentsEvents() {
			c.EmitPaymentsEvent(action, "payment_plan", plan, matter)
		}
	}
	// An invoice due inside the window gives invoices.sent now and invoices.due_soon from
	// the daily pass.
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/billing.payment_terms_days", map[string]any{"value": 3})
	c.Attorney.Must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{"matter_id": c.Open, "worked_on": time.Now().UTC().Format(time.DateOnly),
		"increments": 2, "description": "Synthetic work", "activity_type_id": c.Activity, "billable": true, "rate_cents": 20000})
	draft := c.Attorney.Must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": c.Open})
	invoice := draft.JSON["data"].([]any)[0].(map[string]any)["id"].(string)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/approve", nil)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/send", map[string]any{"deliver": "file"})
	c.DeliverEvents()
	if n := c.PublishInvoicesDueSoon(); n != 1 {
		t.Fatalf("due soon queued %d", n)
	}
	c.DeliverEvents()

	mu.Lock()
	defer mu.Unlock()
	for _, action := range append([]string{modulekit.EventInvoicesSent, modulekit.EventInvoicesDueSoon}, modulekit.PaymentsEvents()...) {
		ev, ok := got[action+" "+c.Open]
		if !ok {
			t.Errorf("%s on the open matter did not reach the module", action)
			continue
		}
		if _, walled := got[action+" "+c.Walled]; walled {
			t.Errorf("%s on the walled matter reached a module outside the wall", action)
		}
		if action == modulekit.EventInvoicesSent || action == modulekit.EventInvoicesDueSoon {
			if ev.InvoiceID != invoice || ev.AmountCents == nil || *ev.AmountCents <= 0 {
				t.Errorf("%s body: %+v", action, ev)
			}
		}
	}
	// The portal link is for a plan that exists and the module can see (batch 3 PRD 5.10).
	c.EnablePaymentPlans()
	plan = c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", time.Now().AddDate(0, 0, 10).Format(time.DateOnly)).ID
	link := c.PortalLink("reminder-fixture", modulekit.PortalLinkPlan, plan)
	if link.URL != "https://firm.example/portal/plans/"+plan || link.Kind != modulekit.PortalLinkPlan || link.ID != plan {
		t.Fatalf("plan link %+v", link)
	}
}
