package coretest

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// PortalLink asks the real core for kind's client portal address for id with the
// installed module's bearer (CORE-42) and fails the test on any answer but 200.
func (c *Core) PortalLink(module, kind, id string) modulekit.PortalLink {
	c.T.Helper()
	r := c.ModuleClient(module).Must(http.StatusOK, "GET", modulekit.PortalLinkPath(kind, id), nil)
	var link modulekit.PortalLink
	if err := json.Unmarshal([]byte(r.Body), &link); err != nil {
		c.T.Fatal(err)
	}
	return link
}

// PublishInvoicesDueSoon runs the core's daily invoices.due_soon pass now and returns how
// many deliveries it queued. DeliverEvents then posts them.
func (c *Core) PublishInvoicesDueSoon() int {
	c.T.Helper()
	n, err := c.app.PublishInvoicesDueSoon(context.Background())
	if err != nil {
		c.T.Fatal(err)
	}
	return n
}

// EmitPaymentsEvent writes one payments.* core event about recordID on matter, the way
// the core's payment plan work does, so a module suite can follow plan and autopay events
// before that work ships. recordType is payment_plan, payment_plan_occurrence or
// invoice_autopay. It returns the event id. DeliverEvents queues and posts it.
func (c *Core) EmitPaymentsEvent(action, recordType, recordID, matter string) string {
	c.T.Helper()
	if !strings.HasPrefix(action, "payments.") {
		c.T.Fatalf("coretest: %s is not a payments.* event", action)
	}
	id, err := domain.NewID()
	if err != nil {
		c.T.Fatal(err)
	}
	now := time.Now()
	if err := db.PublishEvent(context.Background(), c.app.Pool, domain.Event{Meta: domain.Meta{ID: id, CreatedAt: now, UpdatedAt: now},
		ActorKind: "system", Action: action, RecordType: recordType, RecordID: domain.ID(recordID), MatterID: domain.ID(matter),
		Summary: "Payment plan event"}); err != nil {
		c.T.Fatal(err)
	}
	return string(id)
}
