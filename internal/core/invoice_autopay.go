package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
)

// Invoice autopay endpoints and staff screens (batch 3 PRD 5.7 and 5.10). The service
// checks roles, client scope and the client's own autopay; these handlers only carry requests.
func (a *App) autopayRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/invoice-autopay", a.listAutopayJSON)
	m.HandleFunc("GET /api/v1/invoice-autopay/{autopay_id}", a.getAutopayJSON)
	m.HandleFunc("POST /api/v1/invoice-autopay/{autopay_id}/stop", a.stopAutopayJSON)
	m.HandleFunc("GET /billing/autopay", a.autopayListPage)
	m.HandleFunc("GET /billing/autopay/{autopay_id}", a.autopayPage)
	m.HandleFunc("POST /billing/autopay/{autopay_id}/stop", a.autopayStopForm)
	m.HandleFunc("POST /api/v1/invoice-autopay/{autopay_id}/charges/{charge_id}/checked", a.checkedAutopayChargeJSON)
	m.HandleFunc("POST /billing/autopay/{autopay_id}/charges/{charge_id}/checked", a.autopayCheckedForm)
}

func (a *App) listAutopayJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:read")
	if !ok {
		return
	}
	q := r.URL.Query()
	rows, err := a.Billing.ListAutopay(r.Context(), p, billing.AutopayFilter{MatterID: domain.ID(q.Get("matter_id")), Status: q.Get("status")})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeDirectoryPage(a, w, r, rows)
}

func (a *App) getAutopayJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:read")
	if !ok {
		return
	}
	v, err := a.Billing.GetAutopay(r.Context(), p, domain.ID(r.PathValue("autopay_id")))
	writeResult(w, v, err)
}

func (a *App) stopAutopayJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:write")
	if !ok {
		return
	}
	v, err := a.Billing.StopAutopay(r.Context(), p, domain.ID(r.PathValue("autopay_id")))
	writePaymentResult(w, v, err)
}

// checkedAutopayChargeJSON records that staff checked a charge flagged for them, such as
// one a payment module couldn't cancel (payment.plans.v1 not_found or outcome_unknown).
// The body may be empty; a schedule_unknown charge needs its outcome.
func (a *App) checkedAutopayChargeJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:write")
	if !ok {
		return
	}
	var in struct {
		Outcome string `json:"outcome"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err == nil && len(bytes.TrimSpace(raw)) > 0 {
		err = json.Unmarshal(raw, &in)
	}
	if err != nil {
		writeErr(w, domain.Invalid("body", "request body must be a JSON object"))
		return
	}
	v, err := a.Billing.MarkAutopayChargeChecked(r.Context(), p, domain.ID(r.PathValue("autopay_id")), domain.ID(r.PathValue("charge_id")), in.Outcome)
	writePaymentResult(w, v, err)
}

var autopayScreens = template.Must(template.New("autopay").Funcs(template.FuncMap{
	"money": billing.Dollars,
	"status": func(s string) string {
		return map[string]string{billing.AutopayActive: "On", billing.AutopayStopped: "Off",
			billing.AutopayChargeScheduled: "Scheduled", billing.AutopayChargePaid: "Paid",
			billing.AutopayChargeFailed: "Failed", billing.AutopayChargeCancelled: "Cancelled"}[s]
	},
}).Parse(`{{define "about"}}<p>Clients turn on autopay on the pay page. Each invoice sent on the matter is then charged on its due date when it's at or under the client's limit.</p>{{end}}
{{define "list"}}{{if .Rows}}<div class="scroll"><table><thead><tr><th>Client</th><th>Matter</th><th class="num">Limit per invoice</th><th>Autopay</th><th>Turned on</th></tr></thead>
<tbody>{{range .Rows}}<tr><td data-label="Client"><a href="/billing/autopay/{{.ID}}">{{.ContactName}}</a></td><td data-label="Matter">{{.MatterName}}</td><td data-label="Limit per invoice" class="num">{{money .CapCents}}</td><td data-label="Autopay">{{status .Status}}</td><td data-label="Turned on">{{.AuthorizedAt.Format "2006-01-02"}}</td></tr>{{end}}</tbody></table></div>
{{else}}<p class="muted">No client has turned on autopay{{if .Matter}} on this matter{{end}}.</p>{{end}}{{end}}
{{define "list-foot"}}<p><a href="/billing/payments">Back to payments</a></p>{{end}}
{{define "one-attention"}}{{if .Row.Attention}}<p role="status" class="attention">{{.Row.Attention}}</p>{{end}}{{end}}
{{define "summary"}}{{with .Row}}<p>{{.ContactName}} · <a href="/practice/matters/{{.MatterID}}">{{.MatterName}}</a></p>
<p>{{if eq .Status "active"}}Autopay is on, up to {{money .CapCents}} per invoice.{{else}}Autopay is off.{{end}}</p>{{end}}{{end}}
{{define "agreement"}}{{with .Row}}<blockquote>{{.AuthorizationText}}</blockquote>
<p class="meta">Agreed {{.AuthorizedAt.Format "2006-01-02 15:04 MST"}}{{if .AuthorizedIP}} from {{.AuthorizedIP}}{{end}}, with {{.ProcessorName}} charge {{.SourceChargeID}}.</p>{{end}}{{end}}
{{define "charges"}}{{with .Row}}{{if .Charges}}<div class="scroll"><table><thead><tr><th>Invoice</th><th>Date</th><th class="num">Amount</th><th>Status</th><th>Transaction</th></tr></thead>
<tbody>{{range .Charges}}<tr><td data-label="Invoice"><a href="/billing/invoices/{{.InvoiceID}}">{{.InvoiceNumber}}</a></td><td data-label="Date">{{.ScheduledFor}}</td><td data-label="Amount" class="num">{{money .AmountCents}}</td><td data-label="Status">{{status .Status}}{{if .FailureReason}}: {{.FailureReason}}{{end}}{{if .Attention}}<p class="attention">{{.Attention}}</p>{{if and .AttentionCode $.CanStop}}<form method="post" action="/billing/autopay/{{.AutopayID}}/charges/{{.ID}}/checked"><input type="hidden" name="csrf" value="{{$.CSRF}}">{{if eq .AttentionCode "schedule_unknown"}}<fieldset><legend>What did the processor do with this charge?</legend><label><input type="radio" name="outcome" value="collected" required> It collected the charge. Autopay won't charge this invoice again; apply the payment you recorded.</label> <label><input type="radio" name="outcome" value="not_charged" required> It confirmed the charge won't run. Autopay may schedule this invoice again.</label></fieldset>{{end}}<button>Mark as checked</button></form>{{end}}{{end}}</td><td data-label="Transaction">{{.TransactionID}}</td></tr>{{end}}</tbody></table></div>
{{else}}<p class="muted">No invoice has been scheduled yet.</p>{{end}}{{end}}{{end}}
{{define "stop"}}{{with .Row}}{{if and (eq .Status "active") $.CanStop}}<form method="post" action="/billing/autopay/{{.ID}}/stop"><input type="hidden" name="csrf" value="{{$.CSRF}}"><p>Turning off autopay cancels every charge still scheduled for it. Invoices stay open.</p><button>Turn off autopay</button></form>{{end}}{{end}}{{end}}
{{define "one-foot"}}<p><a href="/billing/autopay?matter_id={{.Row.MatterID}}">Autopay on this matter</a> · <a href="/billing/autopay">All autopay</a></p>{{end}}
{{define "stopped"}}{{with .Row}}<p>Autopay for {{.ContactName}} on {{.MatterName}} is off.{{if $.Cancelled}} Cancelled {{$.Cancelled}} scheduled {{if eq $.Cancelled 1}}charge{{else}}charges{{end}}.{{end}} The matter's invoices stay open.</p>
<p><a href="/billing/autopay/{{.ID}}">See this autopay</a> · <a href="/practice/matters/{{.MatterID}}">Open the matter</a> · <a href="/billing/autopay">All autopay</a></p>{{end}}{{end}}`))

type autopayView struct {
	Rows      []billing.InvoiceAutopay
	Row       billing.InvoiceAutopay
	Matter    string
	CSRF      string
	CanStop   bool
	Cancelled int
	// who is the viewer the screen is arranged for, back where its layout forms return.
	who  domain.Principal
	back string
}

// autopayPanels are each autopay screen's layout page and panels (each drawn by the
// template of its name), with the note above the panels and the links below them.
var autopayPanels = map[string]struct {
	page, head, foot string
	panels           []string
}{
	"list": {page: billing.LayoutAutopayList, foot: "list-foot", panels: []string{"about", "list"}},
	"one":  {page: billing.LayoutAutopay, head: "one-attention", foot: "one-foot", panels: []string{"summary", "agreement", "charges", "stop"}},
}

// autopayBody draws an autopay screen: the named template, or a screen with panels the
// viewer arranges. back is where the layout forms return; empty is this page.
func (a *App) autopayBody(r *http.Request, name, back string, v autopayView) (template.HTML, error) {
	var buf bytes.Buffer
	s, ok := autopayPanels[name]
	if !ok {
		err := autopayScreens.ExecuteTemplate(&buf, name, v)
		return template.HTML(buf.String()), err
	}
	bodies, err := payBodies(autopayScreens, v, s.panels...)
	if err != nil {
		return "", err
	}
	if s.head != "" {
		if err := autopayScreens.ExecuteTemplate(&buf, s.head, v); err != nil {
			return "", err
		}
	}
	panels, err := a.payPanels(r, v.who, s.page, back, bodies)
	if err != nil {
		return "", err
	}
	buf.WriteString(string(panels))
	err = autopayScreens.ExecuteTemplate(&buf, s.foot, v)
	return template.HTML(buf.String()), err
}

// autopayScreen draws one autopay screen in the staff shell. Errors are plain sentences.
func (a *App) autopayScreen(w http.ResponseWriter, r *http.Request, title, name string, v autopayView, err error) {
	if err != nil {
		a.autopayScreenError(w, r, title, err)
		return
	}
	body, err := a.autopayBody(r, name, v.back, v)
	if err != nil {
		a.autopayScreenError(w, r, title, err)
		return
	}
	frame.Write(w, r, frame.Page{Title: title, Area: "billing", Body: body})
}

func (a *App) autopayScreenError(w http.ResponseWriter, r *http.Request, title string, err error) {
	var api *domain.APIError
	var pay *billing.PaymentError
	message, code := "This page didn't load because of a server error. Reload it; if it still fails, tell your admin.", http.StatusInternalServerError
	switch {
	case errors.As(err, &pay):
		message, code = pay.Message, pay.HTTPStatus
	case errors.As(err, &api) && api.Code == domain.CodeNotFound:
		message, code = "That autopay doesn't exist, or you can't see it.", http.StatusNotFound
	case errors.As(err, &api):
		message, code = api.Message, api.HTTPStatus()
	}
	frame.Write(w, r, frame.Page{Title: title, Area: "billing", Status: code, Error: message,
		Body: template.HTML(`<p><a href="/billing/autopay">All autopay</a> · <a href="/billing/payments">Payments</a></p>`)})
}

func (a *App) autopayStaff(r *http.Request, scope string) (domain.Principal, error) {
	p, err := a.paymentCaller(r, scope)
	if err == nil && billing.ClientOnly(p) {
		err = domain.NotFound("invoice_autopay")
	}
	return p, err
}

func (a *App) autopayListPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.autopayStaff(r, "payments:read")
	v := autopayView{Matter: r.URL.Query().Get("matter_id"), who: p, CSRF: csrfOf(r)}
	if err == nil {
		v.Rows, err = a.Billing.ListAutopay(r.Context(), p, billing.AutopayFilter{MatterID: domain.ID(v.Matter)})
	}
	a.autopayScreen(w, r, "Invoice autopay", "list", v, err)
}

func (a *App) autopayPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.autopayStaff(r, "payments:read")
	v := autopayView{CSRF: csrfOf(r), who: p}
	if err == nil {
		v.Row, err = a.Billing.GetAutopay(r.Context(), p, domain.ID(r.PathValue("autopay_id")))
		v.CanStop = a.scopes(r, "payments:write") == nil
	}
	title := "Invoice autopay"
	if err == nil {
		title = "Autopay for " + v.Row.ContactName
	}
	a.autopayScreen(w, r, title, "one", v, err)
}

func (a *App) autopayStopForm(w http.ResponseWriter, r *http.Request) {
	p, err := a.autopayStaff(r, "payments:write")
	var v autopayView
	if err == nil {
		var before billing.InvoiceAutopay
		if before, err = a.Billing.GetAutopay(r.Context(), p, domain.ID(r.PathValue("autopay_id"))); err == nil {
			v.Row, err = a.Billing.StopAutopay(r.Context(), p, before.ID)
			for _, c := range before.Charges {
				if c.Status == billing.AutopayChargeScheduled {
					v.Cancelled++
				}
			}
		}
	}
	if err != nil {
		a.autopayScreenError(w, r, "Autopay not turned off", err)
		return
	}
	a.autopayScreen(w, r, "Autopay turned off", "stopped", v, nil)
}

func (a *App) autopayCheckedForm(w http.ResponseWriter, r *http.Request) {
	p, err := a.autopayStaff(r, "payments:write")
	v := autopayView{CSRF: csrfOf(r), CanStop: true, who: p, back: "/billing/autopay/" + r.PathValue("autopay_id")}
	if err == nil {
		v.Row, err = a.Billing.MarkAutopayChargeChecked(r.Context(), p, domain.ID(r.PathValue("autopay_id")), domain.ID(r.PathValue("charge_id")), r.FormValue("outcome"))
	}
	if err != nil {
		a.autopayScreenError(w, r, "Charge not marked as checked", err)
		return
	}
	a.autopayScreen(w, r, "Autopay for "+v.Row.ContactName, "one", v, nil)
}
