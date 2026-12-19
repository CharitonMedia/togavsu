package core

import (
	"context"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// portalModule is the module whose client tabs hold the portal's invoice page.
const portalModule = "client-portal"

// Portal link kinds for GET /api/v1/portal/links (CORE-42).
const (
	portalLinkInvoice       = "invoice"
	portalLinkPlan          = "plan"
	portalLinkPaymentMethod = "payment_method"
	portalLinkSignature     = "signature"
)

func (a *App) portalLinkRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/portal/links", a.portalLinkJSON)
	m.HandleFunc("GET /portal/signatures/{request_id}", a.portalSignaturePage)
}

// PortalPlanCheck, when set, reports whether p may read payment plan id before the core
// hands out its portal address. The payment plan work sets it; until then any well-formed
// id gets an address, which carries no plan data and needs the client to sign in.
func (a *App) SetPortalPlanCheck(check func(ctx context.Context, p domain.Principal, plan domain.ID) error) {
	a.portalPlanCheck = check
}

// portalHost is the firm's public host for absolute portal links.
func (a *App) portalHost() string {
	if a.Trust == nil {
		return ""
	}
	return a.Trust.FirmDomain
}

// invoicePortalLink is the invoice's portal address, the one the invoice email carries.
// It is "" when the firm has no public host or the client portal module isn't on.
func (a *App) invoicePortalLink(ctx context.Context, id domain.ID) string {
	if a.portalHost() == "" {
		return ""
	}
	if on, err := a.moduleEnabled(ctx, portalModule); err != nil || !on {
		return ""
	}
	return domain.PortalURL(a.portalHost(), domain.PortalInvoicePath(id))
}

// PortalLink is the client portal address for one record (CORE-42): the invoice page the
// invoice email links to, or the core's plan and payment method pages. p must be able to
// read the record; client scope applies. The address needs the client to sign in.
func (a *App) PortalLink(ctx context.Context, p domain.Principal, kind string, id domain.ID) (string, error) {
	if billing.ClientOnly(p) {
		return "", domain.Forbidden("portal links are for firm staff and modules")
	}
	if _, err := domain.ParseID(string(id)); err != nil {
		return "", domain.Invalid("id", "Enter the id of the invoice, payment plan or signature request.")
	}
	var path string
	switch kind {
	case portalLinkInvoice:
		if err := a.Billing.InvoicePortalCheck(ctx, p, id); err != nil {
			return "", err
		}
		if on, err := a.moduleEnabled(ctx, portalModule); err != nil {
			return "", err
		} else if !on {
			return "", domain.Conflict("The client portal module isn't turned on, so invoices have no portal page.")
		}
		path = domain.PortalInvoicePath(id)
	case portalLinkPlan, portalLinkPaymentMethod:
		if a.portalPlanCheck != nil {
			if err := a.portalPlanCheck(ctx, p, id); err != nil {
				return "", err
			}
		}
		path = domain.PortalPlanPath(id)
		if kind == portalLinkPaymentMethod {
			path = domain.PortalPlanMethodPath(id)
		}
	case portalLinkSignature:
		rows, err := a.signatureRows(ctx, p, id)
		if err != nil {
			return "", err
		}
		if len(rows) == 0 {
			return "", domain.NotFound("signature request")
		}
		path = domain.PortalSignaturePath(id)
	default:
		return "", domain.Invalid("kind", "kind must be invoice, plan, payment_method or signature.")
	}
	if a.portalHost() == "" {
		return "", domain.Conflict("The firm's web address isn't set, so there's no portal address to send.")
	}
	return domain.PortalURL(a.portalHost(), path), nil
}

// portalLinkJSON serves GET /api/v1/portal/links?kind=&id=.
func (a *App) portalLinkJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	kind, id := q.Get("kind"), domain.ID(q.Get("id"))
	link, err := a.PortalLink(r.Context(), p, kind, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": kind, "id": id, "url": link})
}
