package modulekit

import (
	"encoding/json"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// Event is the body the core posts to a module's events address. Verify the delivery
// first (VerifyWebhookSender or VerifyWebhookHeaders), then decode it with ParseEvent.
// Core update 3 events add invoice_id, plan_id, occurrence_id, autopay_id, payment_id
// and amount_cents where they apply. No event carries card or bank details.
type Event = modules.EventPayload

// ParseEvent decodes a verified delivery body.
func ParseEvent(body []byte) (Event, error) {
	var ev Event
	err := json.Unmarshal(body, &ev)
	return ev, err
}

// Core update 3 events (CORE-41). Subscribe to them in the manifest's events list
// (invoices.*, calendar.*, payments.* or each name) and hold events:read plus the
// record's read scope: invoices:read, calendar:read or payments:read. An event about a
// walled matter never reaches a module, whose service principal is outside every wall.
const (
	// EventInvoicesSent goes out each time the core sends an invoice, by email or marked
	// sent. amount_cents is the balance due.
	EventInvoicesSent = modules.InvoicesSent
	// EventInvoicesDueSoon goes out once a day for each open invoice due today or in the
	// next InvoicesDueSoonDays days, so a module can pick its own reminder days.
	EventInvoicesDueSoon = modules.InvoicesDueSoon
	// EventCalendarCreated, EventCalendarUpdated and EventCalendarDeleted follow the
	// calendar service's event writes. record_id is the calendar event id.
	EventCalendarCreated = modules.CalendarEventCreated
	EventCalendarUpdated = modules.CalendarEventUpdated
	EventCalendarDeleted = modules.CalendarEventDeleted

	EventPaymentsPlanOffered          = modules.PaymentsPlanOffered
	EventPaymentsPlanActivated        = modules.PaymentsPlanActivated
	EventPaymentsPlanOccurrencePaid   = modules.PaymentsPlanOccurrencePaid
	EventPaymentsPlanOccurrenceFailed = modules.PaymentsPlanOccurrenceFailed
	EventPaymentsPlanCompleted        = modules.PaymentsPlanCompleted
	EventPaymentsPlanCancelled        = modules.PaymentsPlanCancelled
	EventPaymentsAutopayScheduled     = modules.PaymentsAutopayScheduled
	EventPaymentsAutopayFailed        = modules.PaymentsAutopayFailed

	// InvoicesDueSoonDays is the invoices.due_soon window in days.
	InvoicesDueSoonDays = modules.InvoicesDueSoonDays
)

// PaymentsEvents lists the payments.* event names.
func PaymentsEvents() []string { return append([]string(nil), modules.PaymentsEvents...) }

// Portal link kinds for GET /api/v1/portal/links (CORE-42).
const (
	PortalLinkInvoice       = "invoice"
	PortalLinkPlan          = "plan"
	PortalLinkPaymentMethod = "payment_method"
)

// PortalLink is the core's answer to GET /api/v1/portal/links: an absolute https address
// on the firm's host. A module that texts or emails a client a link sends this address
// and never builds one. The page needs the client to sign in.
type PortalLink struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	URL  string `json:"url"`
}

// PortalLinkPath is the core API path that returns kind's portal address for id. Call it
// with the module's token (invoices:read); walls apply.
func PortalLinkPath(kind, id string) string {
	return "/api/v1/portal/links?" + url.Values{"kind": {kind}, "id": {id}}.Encode()
}
