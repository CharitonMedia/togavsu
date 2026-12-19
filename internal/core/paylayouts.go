package core

import (
	"bytes"
	"html/template"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The staff payment screens (payment plans, invoice autopay and Take consultation
// payment) draw their sections as panels each user arranges, as the other billing
// screens do (billing.PayLayouts). wireBillingLayouts registers the pages; these
// helpers draw them. A section that has nothing to show for this view draws empty
// and is left off the page, so Customize never offers it.

// payLayoutStore is the dashboard's layout store, or nil when the core runs without
// the dashboard (the screens then draw their standard arrangement).
func (a *App) payLayoutStore() pagelayout.Layouts {
	if a.UI == nil || a.UI.Dashboard == nil || a.UI.dashH == nil {
		return nil
	}
	return a.UI.dashH
}

// payBodies draws each panel's body from its named template in t.
func payBodies(t *template.Template, data any, panels ...string) (map[string]template.HTML, error) {
	out := make(map[string]template.HTML, len(panels))
	for _, id := range panels {
		var buf bytes.Buffer
		if err := t.ExecuteTemplate(&buf, id, data); err != nil {
			return nil, err
		}
		if body := strings.TrimSpace(buf.String()); body != "" {
			out[id] = template.HTML(body)
		}
	}
	return out, nil
}

// payPanels draws the payment screen id with the given panel bodies, arranged as the
// viewer keeps it. back is where the layout forms return; empty is this page.
func (a *App) payPanels(r *http.Request, p domain.Principal, id, back string, bodies map[string]template.HTML) (template.HTML, error) {
	lay, err := billing.ArrangePay(r, p, a.payLayoutStore(), id, back, func(panel string) bool { return bodies[panel] != "" })
	if err != nil {
		return "", err
	}
	return billing.DrawPay(billing.PayScreen{Layout: lay, CSRF: csrfOf(r), Bodies: bodies})
}
