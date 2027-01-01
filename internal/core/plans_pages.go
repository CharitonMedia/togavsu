package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// Payment plan screens (batch 3 PRD 5.4 to 5.6): the staff New payment plan form with its
// schedule shown before saving, the staff plan page with phone enrollment and taking a past
// due installment, and the client's plan and payment method pages. Every form posts to its
// own page and answers with a plain result page; the JSON endpoints stay beside them.

func (a *App) planPageRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /billing/plans/new", a.newPlanPage)
	m.HandleFunc("POST /billing/plans/new", a.newPlanPost)
	m.HandleFunc("GET /billing/plans/{plan_id}", a.staffPlanPage)
	m.HandleFunc("GET /billing/plans/{plan_id}/edit", a.editPlanPage)
	m.HandleFunc("POST /billing/plans/{plan_id}/edit", a.editPlanPost)
	m.HandleFunc("POST /billing/plans/{plan_id}/withdraw", a.withdrawPlanPost)
	m.HandleFunc("POST /billing/plans/{plan_id}/cancel", a.cancelPlanPost)
	m.HandleFunc("POST /billing/plans/{plan_id}/checked", a.checkedPlanPost)
	m.HandleFunc("GET /billing/plans/{plan_id}/phone", a.phonePlanPage)
	m.HandleFunc("POST /billing/plans/{plan_id}/phone", a.phonePlanPost)
	m.HandleFunc("GET /billing/plans/{plan_id}/take", a.takeInstallmentPage)
	m.HandleFunc("POST /billing/plans/{plan_id}/take", a.takeInstallmentPost)
	m.HandleFunc("GET /portal/plans/{plan_id}", a.portalPlanPage)
	m.HandleFunc("POST /portal/plans/{plan_id}", a.portalPlanPost)
	m.HandleFunc("GET /portal/plans/{plan_id}/method", a.portalMethodPage)
	m.HandleFunc("POST /portal/plans/{plan_id}/method", a.portalMethodPost)
	m.HandleFunc("POST /portal/plans/{plan_id}/cancel", a.portalCancelPost)
	m.HandleFunc("GET /portal/plans/hostedfields.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte(planHostedFields))
	})
}

var planFuncs = template.FuncMap{
	"money": practice.Money, "day": practice.Day, "status": billing.PlanStatusLabel, "interval": billing.IntervalLabel,
	"dollars": func(c domain.Cents) string {
		if c == domain.Cents(none) {
			return ""
		}
		return strings.TrimPrefix(practice.Money(c), "$")
	},
	"where": billing.PlanDestinationWords,
}

// planProblem is an error as one plain sentence for a page.
func planProblem(err error) string {
	var pay *billing.PaymentError
	if errors.As(err, &pay) {
		if pay.TransactionID != "" {
			return pay.Message + " LawPay transaction " + pay.TransactionID + "."
		}
		return pay.Message
	}
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == domain.CodeNotFound {
		return "Togavsu couldn't find that payment plan or matter, or you don't have access to it."
	}
	if errors.As(err, &api) && api.Message != "" {
		msg := api.Message
		if !strings.HasSuffix(msg, ".") {
			msg += "."
		}
		return strings.ToUpper(msg[:planOne]) + msg[planOne:]
	}
	return "Togavsu couldn't finish that. Try again. If it keeps failing, use Report a problem at the bottom of the sidebar."
}

// planLink is one link on a result page.
type planLink struct{ Href, Text string }

var planResult = template.Must(template.New("result").Parse(`{{if .Problem}}<p role="alert">{{.Problem}}</p>{{else}}<p>{{.Message}}</p>{{end}}
<ul class="links">{{range .Links}}<li><a href="{{.Href}}">{{.Text}}</a></li>{{end}}</ul>`))

// planOutcome writes a plain result page: the message, or the problem, and links.
func planOutcome(w http.ResponseWriter, r *http.Request, portal bool, title, message string, err error, links ...planLink) {
	view := struct {
		Problem, Message string
		Links            []planLink
	}{Message: message, Links: links}
	pg := frame.Page{Title: title, Area: "billing"}
	if err != nil {
		view.Problem = planProblem(err)
		pg.Status = status(err)
		var pay *billing.PaymentError
		if errors.As(err, &pay) {
			pg.Status = pay.HTTPStatus
		}
	}
	var buf bytes.Buffer
	_ = planResult.Execute(&buf, view)
	pg.Body = template.HTML(buf.String())
	if portal {
		pg.RestoreNotice = true
		frame.Bare(w, pg)
		return
	}
	frame.Write(w, r, pg)
}

// planFail shows a plan page's error as a page: in the staff shell, or on the bare portal
// page for a client, with the status the error carries.
func planFail(w http.ResponseWriter, r *http.Request, portal bool, err error) {
	back := planLink{"/billing", "Open Billing"}
	if portal {
		back = planLink{"/portal", "Open the client portal"}
	}
	planOutcome(w, r, portal, "Payment plan", "", err, back)
}

// pageKey is a fresh idempotency key for one rendered form.
func pageKey() string {
	id, err := domain.NewID()
	if err != nil {
		return ""
	}
	return string(id)
}

// formKey moves a form's idempotency_key into the header the JSON path reads.
func formKey(r *http.Request) {
	r.Header.Set("Idempotency-Key", r.PostForm.Get("idempotency_key"))
}

// staffPlanCaller is a staff member signed in with a browser.
func (a *App) staffPlanCaller(r *http.Request) (domain.Principal, error) {
	p, err := a.paymentCaller(r, "payments:read")
	if err != nil {
		return p, err
	}
	if billing.ClientOnly(p) {
		return p, domain.Forbidden("Payment plans are managed by firm staff.")
	}
	return p, nil
}

// clientPlanCaller is a client signed in to the portal.
func (a *App) clientPlanCaller(r *http.Request) (domain.Principal, error) {
	p, err := a.paymentCaller(r, "payments:read")
	if err != nil {
		return p, err
	}
	if !billing.ClientOnly(p) {
		return p, domain.NotFound("payment_plan")
	}
	return p, nil
}

// ---- New and edit plan form ----

type planChoice struct {
	Value, Label string
	Selected     bool
}

type planInvoiceChoice struct {
	ID      domain.ID
	Number  string
	Balance domain.Cents
	Checked bool
}

type planFormView struct {
	Action, CSRF, Key, Problem string
	Matter                     domain.ID
	MatterLabel                string
	Payers                     []planChoice
	Intervals                  []planChoice
	Destinations               []planChoice
	Invoices                   []planInvoiceChoice
	In                         billing.PlanInput
	Total, Down                string
	Count                      string
	Preview                    *billing.PaymentPlan
	PreviewIDs                 []domain.ID
	Submit                     string
	Editing                    bool
	Draft                      string
	// page is the form's layout page (new or change), back the address its layout
	// forms return to, and who the viewer it is arranged for.
	page, back string
	who        domain.Principal
}

// planForm is the plan form's panels: the matter, the terms form, and after Show the
// schedule, the schedule and the form that sends it (billing.LayoutPlanNew).
var planForm = template.Must(template.New("form").Funcs(planFuncs).Parse(`{{define "matter"}}<p>{{.MatterLabel}}</p>{{end}}
{{define "terms"}}<form method="post" action="{{.Action}}" id="plan-terms">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="matter_id" value="{{.Matter}}">
{{if .Draft}}<input type="hidden" name="draft" value="{{.Draft}}">{{end}}
<input type="hidden" name="step" value="preview">
<p><label>Payer<br><select name="payer_contact_id">{{range .Payers}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select></label></p>
<p><label>Total amount (USD)<br><input name="total" inputmode="decimal" required value="{{.Total}}"></label></p>
<p><label>Down payment (USD, optional)<br><input name="down_payment" inputmode="decimal" value="{{.Down}}"></label></p>
<p><label>Number of installments<br><input name="installment_count" inputmode="numeric" required value="{{.Count}}"></label></p>
<p><label>How often<br><select name="interval">{{range .Intervals}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select></label></p>
<p><label>First installment on<br><input type="date" name="first_on" required value="{{.In.FirstOn}}"></label></p>
<p><label>Where the money goes<br><select name="destination">{{range .Destinations}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select></label></p>
{{if .Invoices}}<fieldset><legend>Invoices an operating plan pays, oldest first</legend>{{range .Invoices}}<p><label><input type="checkbox" name="invoice_ids" value="{{.ID}}"{{if .Checked}} checked{{end}}> Invoice {{.Number}}, {{money .Balance}} due</label></p>{{end}}</fieldset>{{end}}
<p><label>Note to the client (optional)<br><textarea name="note">{{.In.Note}}</textarea></label></p>
{{if .Editing}}<input type="hidden" name="edit" value="1">{{end}}
<button type="submit">Show the schedule</button>
</form>
<script src="/ui/static/plan-terms.js" defer></script>{{end}}
{{define "plan-preview"}}<p>{{.PayerName}} pays {{money .TotalCents}} in all.{{if .DownPaymentCents}} The down payment of {{money .DownPaymentCents}} is charged when they authorize the plan.{{end}}</p>
<table><thead><tr><th>Installment</th><th>Date</th><th class="num">Amount</th></tr></thead><tbody>
{{range .Installments}}<tr><td>{{.Number}}</td><td>{{day .DueOn}}</td><td class="num">{{money .AmountCents}}</td></tr>{{end}}
</tbody></table>
<p>{{where .}}</p>{{end}}
{{define "schedule"}}{{with .Preview}}<div id="plan-schedule">{{template "plan-preview" .}}</div>{{else}}<p id="plan-schedule">Show the schedule to see the installments here.</p>{{end}}{{end}}
{{define "send"}}{{with .Preview}}<div id="plan-send-schedule">{{template "plan-preview" .}}</div>
<form method="post" action="{{$.Action}}" id="plan-send-form">
<input type="hidden" name="csrf" value="{{$.CSRF}}">
<input type="hidden" name="idempotency_key" value="{{$.Key}}">
{{if $.Draft}}<input type="hidden" name="draft" value="{{$.Draft}}">{{end}}
<input type="hidden" name="step" value="save">
<input type="hidden" name="matter_id" value="{{$.Matter}}">
<input type="hidden" name="payer_contact_id" value="{{.PayerContactID}}">
<input type="hidden" name="total" value="{{dollars .TotalCents}}">
<input type="hidden" name="down_payment" value="{{dollars .DownPaymentCents}}">
<input type="hidden" name="installment_count" value="{{.InstallmentCount}}">
<input type="hidden" name="interval" value="{{.Interval}}">
<input type="hidden" name="first_on" value="{{.FirstOn}}">
<input type="hidden" name="destination" value="{{.Destination}}">
{{range $.PreviewIDs}}<input type="hidden" name="invoice_ids" value="{{.}}">
{{end}}<input type="hidden" name="note" value="{{.Note}}">
<button type="submit">{{$.Submit}}</button>
</form>
<p id="plan-send-stale" hidden>The terms changed. Show the schedule again before sending.</p>{{else}}<p id="plan-send">Show the schedule, then send the plan from here.</p>{{end}}{{end}}`))

// planFormProblem is the plan form's error, above its panels.
var planFormProblem = template.Must(template.New("problem").Parse(`{{if .}}<p role="alert">{{.}}</p>
{{end}}`))

// planInput reads the plan form's fields.
func planInput(r *http.Request) (billing.PlanInput, error) {
	return planInputFrom(r.PostForm)
}

// planDraft is one caller's payment-plan draft for one screen. The browser only ever
// sees its id. action is /billing/plans/new or /billing/plans/{id}/edit, and planID is
// set for an edit, so a draft cannot be opened on a different screen or plan.
type planDraft struct {
	owner   domain.ID
	action  string
	planID  domain.ID
	in      billing.PlanInput
	preview bool
	at      time.Time
}

// planIDFromAction is the plan an edit screen changes. A new plan has none.
func planIDFromAction(action string) domain.ID {
	rest, ok := strings.CutPrefix(action, "/billing/plans/")
	if !ok || rest == "new" {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	return domain.ID(id)
}

// savePlanDraft stores in for owner on action. currentID, when it is this caller's draft
// for the same screen, plan and matter, is updated and returned so layout navigation
// keeps one address. Any other visit gets a new id and does not replace that draft.
// A draft is kept only as long as a saved-answer navigation tombstone, then dropped.
func (a *App) savePlanDraft(owner domain.ID, action, currentID string, in billing.PlanInput, preview bool) string {
	if owner.IsZero() || action == "" || in.MatterID.IsZero() {
		return ""
	}
	planID := planIDFromAction(action)
	now := time.Now().UTC()
	a.planDraftMu.Lock()
	defer a.planDraftMu.Unlock()
	if a.planDrafts == nil {
		a.planDrafts = map[string]planDraft{}
	}
	a.expirePlanDrafts(now)
	if d, ok := a.planDrafts[currentID]; ok && d.owner == owner && d.action == action && d.planID == planID && d.in.MatterID == in.MatterID {
		d.in, d.preview, d.at = in, preview, now
		a.planDrafts[currentID] = d
		return currentID
	}
	nid, err := domain.NewID()
	if err != nil {
		return ""
	}
	a.planDrafts[string(nid)] = planDraft{owner: owner, action: action, planID: planID, in: in, preview: preview, at: now}
	return string(nid)
}

// loadPlanDraft reads id for owner on action. A missing id, someone else's draft, an
// expired draft, or a draft for another screen or plan is not found.
func (a *App) loadPlanDraft(owner domain.ID, action, id string) (billing.PlanInput, bool, bool) {
	a.planDraftMu.Lock()
	defer a.planDraftMu.Unlock()
	a.expirePlanDrafts(time.Now().UTC())
	d, ok := a.planDrafts[id]
	if !ok || d.owner != owner || d.action != action || d.planID != planIDFromAction(action) {
		return billing.PlanInput{}, false, false
	}
	return d.in, d.preview, true
}

// touchPlanDraft keeps an authorized draft through the next form step.
func (a *App) touchPlanDraft(owner domain.ID, action, id string) {
	if id == "" {
		return
	}
	now := time.Now().UTC()
	a.planDraftMu.Lock()
	defer a.planDraftMu.Unlock()
	a.expirePlanDrafts(now)
	d, ok := a.planDrafts[id]
	if !ok || d.owner != owner || d.action != action || d.planID != planIDFromAction(action) {
		return
	}
	d.at = now
	a.planDrafts[id] = d
}

// dropPlanDraft removes one caller's draft after the plan is sent.
func (a *App) dropPlanDraft(owner domain.ID, action, id string) {
	if id == "" {
		return
	}
	a.planDraftMu.Lock()
	defer a.planDraftMu.Unlock()
	d, ok := a.planDrafts[id]
	if ok && d.owner == owner && d.action == action {
		delete(a.planDrafts, id)
	}
}

// expirePlanDrafts drops drafts past the saved-answer navigation window. The caller holds planDraftMu.
func (a *App) expirePlanDrafts(now time.Time) {
	for id, d := range a.planDrafts {
		if d.at.IsZero() || now.Sub(d.at) > domain.SavedAnswerBackTTL {
			delete(a.planDrafts, id)
		}
	}
}

// planMatterBack is a layout return that keeps the matter and none of the terms.
func planMatterBack(action string, matter domain.ID) string {
	if matter.IsZero() || strings.Contains(action, "/edit") {
		return action
	}
	return action + "?matter_id=" + url.QueryEscape(string(matter))
}

// planDraftBack is the layout return address: the screen plus an opaque draft id.
// Terms, the note, and record ids stay in the draft, not in the URL.
func (a *App) planDraftBack(owner domain.ID, action, currentID string, in billing.PlanInput, preview bool) string {
	id := a.savePlanDraft(owner, action, currentID, in, preview)
	if id == "" {
		return action
	}
	return action + "?draft=" + url.QueryEscape(id)
}

func planInputFrom(f url.Values) (billing.PlanInput, error) {
	in := billing.PlanInput{
		MatterID: domain.ID(f.Get("matter_id")), PayerContactID: domain.ID(f.Get("payer_contact_id")),
		Interval: f.Get("interval"), FirstOn: strings.TrimSpace(f.Get("first_on")), Destination: f.Get("destination"), Note: f.Get("note"),
	}
	for _, id := range f["invoice_ids"] {
		in.InvoiceIDs = append(in.InvoiceIDs, domain.ID(id))
	}
	total, err := parseMoneyForm(f.Get("total"))
	if err != nil {
		return in, domain.Invalid("total", "Enter the total as dollars and cents, like 1200.00.")
	}
	down, err := parseMoneyForm(f.Get("down_payment"))
	if err != nil {
		return in, domain.Invalid("down_payment", "Enter the down payment as dollars and cents, like 200.00.")
	}
	in.TotalCents, in.DownPaymentCents = total, down
	if v := strings.TrimSpace(f.Get("installment_count")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < planOne {
			return in, domain.Invalid("installment_count", "Enter the number of installments as a whole number, 1 or more.")
		}
		in.InstallmentCount = n
	}
	return in, nil
}

// planFormView fills the form's choices for the matter as p sees it. It does not store
// a draft: only a successful preview does, and a fresh visit allocates nothing.
func (a *App) planFormView(ctx context.Context, r *http.Request, p domain.Principal, action string, in billing.PlanInput) (planFormView, error) {
	view := planFormView{Action: action, CSRF: csrfOf(r), Key: pageKey(), Matter: in.MatterID, In: in, Submit: "Send the plan", who: p,
		page: billing.LayoutPlanEdit, back: action, Editing: r.URL.Query().Get("edit") == "1"}
	if action == "/billing/plans/new" {
		view.page = billing.LayoutPlanNew
	}
	mv, err := a.Practice.GetMatter(ctx, p, in.MatterID)
	if err != nil {
		return view, err
	}
	view.MatterLabel = mv.Matter.Number + " " + mv.Matter.Name
	for _, party := range mv.PartyLines {
		view.Payers = append(view.Payers, planChoice{Value: string(party.ContactID), Label: party.Name + " (" + party.Role + ")",
			Selected: party.ContactID == in.PayerContactID || (in.PayerContactID.IsZero() && party.Primary)})
	}
	for _, iv := range []string{billing.PlanWeekly, billing.PlanTwoWeeks, billing.PlanMonthly} {
		view.Intervals = append(view.Intervals, planChoice{Value: iv, Label: billing.IntervalLabel(iv), Selected: iv == in.Interval || (in.Interval == "" && iv == billing.PlanMonthly)})
	}
	view.Destinations = []planChoice{{Value: billing.DestTrust, Label: "Trust", Selected: in.Destination != billing.DestOperating}}
	if on, _ := a.Settings.Get(ctx, "payments.plan_allow_operating"); on == "true" {
		view.Destinations = append(view.Destinations, planChoice{Value: billing.DestOperating, Label: "Operating, to pay invoices", Selected: in.Destination == billing.DestOperating})
		invoices, err := a.Billing.Invoices(ctx, p, billing.InvoiceFilter{MatterID: in.MatterID, Heads: true})
		if err == nil {
			chosen := map[domain.ID]bool{}
			for _, id := range in.InvoiceIDs {
				chosen[id] = true
			}
			for _, inv := range invoices {
				if inv.Open() {
					view.Invoices = append(view.Invoices, planInvoiceChoice{ID: inv.ID, Number: inv.Number, Balance: inv.BalanceDueCents, Checked: chosen[inv.ID]})
				}
			}
		}
	}
	view.Total, view.Down = planFuncs["dollars"].(func(domain.Cents) string)(in.TotalCents), planFuncs["dollars"].(func(domain.Cents) string)(in.DownPaymentCents)
	if in.InstallmentCount > none {
		view.Count = strconv.Itoa(in.InstallmentCount)
	}
	return view, nil
}

func (a *App) renderPlanForm(w http.ResponseWriter, r *http.Request, title string, view planFormView) {
	var buf bytes.Buffer
	err := planFormProblem.Execute(&buf, view.Problem)
	var bodies map[string]template.HTML
	if err == nil {
		bodies, err = payBodies(planForm, view, "matter", "terms", "schedule", "send")
	}
	var panels template.HTML
	if err == nil {
		panels, err = a.payPanels(r, view.who, view.page, view.back, bodies)
	}
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	buf.WriteString(string(panels))
	pg := frame.Page{Title: title, Area: "billing", Body: template.HTML(buf.String())}
	if view.Problem != "" {
		pg.Status = http.StatusUnprocessableEntity
	}
	frame.Write(w, r, pg)
}

func (a *App) newPlanPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.staffPlanCaller(r)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	in, showPreview, found := a.planFromRequest(r, p, "/billing/plans/new", billing.PlanInput{MatterID: domain.ID(r.URL.Query().Get("matter_id"))})
	if ok, why := a.Billing.PlansAvailable(r.Context()); !ok {
		planOutcome(w, r, false, "New payment plan", "", domain.Conflict(why), planLink{"/practice/matters/" + string(in.MatterID), "Back to the matter"})
		return
	}
	view, err := a.planFormView(r.Context(), r, p, "/billing/plans/new", in)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	if found {
		id := strings.TrimSpace(r.URL.Query().Get("draft"))
		view.Draft, view.Key = id, id
		view.back = "/billing/plans/new?draft=" + url.QueryEscape(id)
		a.touchPlanDraft(p.UserID, "/billing/plans/new", id)
	} else {
		view.back = planMatterBack("/billing/plans/new", in.MatterID)
	}
	if showPreview {
		a.fillPlanPreview(r.Context(), p, "/billing/plans/new", view.Draft, in, &view)
	}
	a.renderPlanForm(w, r, "New payment plan", view)
}

// planFromRequest reads a caller-bound draft when the address carries its id. The
// fallback is used when there is no draft, or the id belongs to someone else.
func (a *App) planFromRequest(r *http.Request, p domain.Principal, action string, fallback billing.PlanInput) (billing.PlanInput, bool, bool) {
	id := strings.TrimSpace(r.URL.Query().Get("draft"))
	if id == "" {
		return fallback, false, false
	}
	in, preview, ok := a.loadPlanDraft(p.UserID, action, id)
	if !ok {
		return fallback, false, false
	}
	if matter := strings.TrimSpace(r.URL.Query().Get("matter_id")); matter != "" && matter != string(in.MatterID) {
		return fallback, false, false
	}
	return in, preview, true
}

// fillPlanPreview shows the schedule for in and points layout navigation at that draft.
func (a *App) fillPlanPreview(ctx context.Context, p domain.Principal, action, currentID string, in billing.PlanInput, view *planFormView) {
	preview, err := a.Billing.PreviewPlan(ctx, p, in)
	if err != nil {
		view.Problem = planProblem(err)
		return
	}
	view.Preview, view.PreviewIDs = &preview, preview.InvoiceIDs
	view.Submit = "Send the plan to " + preview.PayerName
	view.back = a.planDraftBack(p.UserID, action, currentID, in, true)
	view.Draft = draftID(view.back)
	// The draft id is the send form's idempotency key, so two tabs of this preview
	// are one submission.
	if view.Draft != "" {
		view.Key = view.Draft
	}
}

// draftID is the opaque id in a layout return address.
func draftID(back string) string {
	u, err := url.Parse(back)
	if err != nil {
		return ""
	}
	return u.Query().Get("draft")
}

// planFormPost previews the plan or, on the second step, saves it.
func (a *App) planFormPost(w http.ResponseWriter, r *http.Request, title, action string, save func(ctx context.Context, p domain.Principal, in billing.PlanInput) (billing.PaymentPlan, error), done func(plan billing.PaymentPlan) string) {
	p, err := a.staffPlanCaller(r)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		planFail(w, r, false, domain.Invalid("form", "The form couldn't be read. Reload the page and try again."))
		return
	}
	if r.PostForm.Get("edit") == "1" {
		q := r.URL.Query()
		q.Set("edit", "1")
		r.URL.RawQuery = q.Encode()
	}
	in, inErr := planInput(r)
	view, err := a.planFormView(r.Context(), r, p, action, in)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	posted := strings.TrimSpace(r.PostForm.Get("draft"))
	if inErr != nil {
		view.Problem = planProblem(inErr)
		view.back = planMatterBack(action, in.MatterID)
		a.renderPlanForm(w, r, title, view)
		return
	}
	if r.PostForm.Get("step") != "save" {
		preview, err := a.Billing.PreviewPlan(r.Context(), p, in)
		if err != nil {
			view.Problem = planProblem(err)
			view.back = planMatterBack(action, in.MatterID)
			a.renderPlanForm(w, r, title, view)
			return
		}
		view.Preview, view.PreviewIDs = &preview, preview.InvoiceIDs
		view.Submit = "Send the plan to " + preview.PayerName
		view.back = a.planDraftBack(p.UserID, action, posted, in, true)
		view.Draft = draftID(view.back)
		if view.Draft != "" {
			view.Key = view.Draft
		}
		a.renderPlanForm(w, r, title, view)
		return
	}
	if err := a.scopes(r, "payments:write"); err != nil {
		planFail(w, r, false, err)
		return
	}
	raw, _ := json.Marshal(in)
	// A draft's id is the idempotency key, including a second tab that rendered its own key.
	if posted != "" {
		r.PostForm.Set("idempotency_key", posted)
	}
	formKey(r)
	draftInvalid := false
	res, _, err := a.idempotentTx(r.Context(), p, action, r.Header.Get("Idempotency-Key"), raw, func(ctx context.Context) (idemResult, error) {
		// Only a new save must match the authorized current preview. An already
		// completed identical request still replays through idempotentTx.
		draft, previewed, found := a.loadPlanDraft(p.UserID, action, posted)
		if !found || !previewed {
			draftInvalid = true
			return idemResult{}, domain.Conflict("Show the schedule again before sending.")
		}
		preview, err := a.Billing.PreviewPlan(ctx, p, draft)
		if err != nil {
			draftInvalid = true
			return idemResult{}, err
		}
		if !matchesPlanPreview(in, preview) {
			draftInvalid = true
			return idemResult{}, domain.Conflict("The terms changed. Show the schedule again before sending.")
		}
		plan, err := save(ctx, p, in)
		if err != nil {
			return idemResult{}, err
		}
		return idemResult{Status: http.StatusOK, Body: plan}, nil
	})
	if err != nil {
		if posted != "" && !draftInvalid {
			view.Draft = posted
			view.back = action + "?draft=" + url.QueryEscape(posted)
			a.fillPlanPreview(r.Context(), p, action, posted, in, &view)
		}
		view.Problem = planProblem(err)
		a.renderPlanForm(w, r, title, view)
		return
	}
	plan, err := resultPlan(res)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	a.dropPlanDraft(p.UserID, action, posted)
	planOutcome(w, r, false, title, done(plan), nil,
		planLink{"/billing/plans/" + string(plan.ID), "Open the plan"}, planLink{"/practice/matters/" + string(plan.MatterID), "Back to the matter"})
}

// matchesPlanPreview compares the normalized values shown in the Send form.
func matchesPlanPreview(in billing.PlanInput, p billing.PaymentPlan) bool {
	return in.MatterID == p.MatterID && in.PayerContactID == p.PayerContactID &&
		in.TotalCents == p.TotalCents && in.DownPaymentCents == p.DownPaymentCents &&
		in.InstallmentCount == p.InstallmentCount && in.Interval == p.Interval &&
		in.FirstOn == p.FirstOn && in.Destination == p.Destination && in.Note == p.Note &&
		slices.Equal(in.InvoiceIDs, p.InvoiceIDs)
}

// resultPlan reads the plan back from a stored or fresh idempotent answer.
func resultPlan(res idemResult) (billing.PaymentPlan, error) {
	if plan, ok := res.Body.(billing.PaymentPlan); ok {
		return plan, nil
	}
	var plan billing.PaymentPlan
	raw, err := json.Marshal(res.Body)
	if err == nil {
		err = json.Unmarshal(raw, &plan)
	}
	return plan, err
}

func (a *App) newPlanPost(w http.ResponseWriter, r *http.Request) {
	a.planFormPost(w, r, "New payment plan", "/billing/plans/new", a.Billing.CreatePlan, func(plan billing.PaymentPlan) string {
		return "The plan is offered to " + plan.PayerName + ". They were emailed a link to review and authorize it. Nothing is charged until they do."
	})
}

func (a *App) editPlanPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.staffPlanCaller(r)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	plan, err := a.Billing.GetPlan(r.Context(), p, planID(r))
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	if plan.Status != billing.PlanOffered {
		planOutcome(w, r, false, "Change payment plan", "", domain.Conflict("Only an offered plan can be changed. Cancel this one and offer a new plan instead."), planLink{"/billing/plans/" + string(plan.ID), "Open the plan"})
		return
	}
	saved := billing.PlanInput{MatterID: plan.MatterID, PayerContactID: plan.PayerContactID, TotalCents: plan.TotalCents, DownPaymentCents: plan.DownPaymentCents,
		InstallmentCount: plan.InstallmentCount, Interval: plan.Interval, FirstOn: plan.FirstOn, Destination: plan.Destination, InvoiceIDs: plan.InvoiceIDs, Note: plan.Note}
	action := "/billing/plans/" + string(plan.ID) + "/edit"
	in, showPreview, found := a.planFromRequest(r, p, action, saved)
	view, err := a.planFormView(r.Context(), r, p, action, in)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	if found {
		id := strings.TrimSpace(r.URL.Query().Get("draft"))
		view.Draft, view.Key = id, id
		view.back = action + "?draft=" + url.QueryEscape(id)
		a.touchPlanDraft(p.UserID, action, id)
	}
	// Send stays off until this visit shows the schedule. A draft from that preview,
	// including one Customize returns to, is the only way the send form is drawn.
	if showPreview {
		a.fillPlanPreview(r.Context(), p, action, view.Draft, in, &view)
	}
	a.renderPlanForm(w, r, "Change payment plan", view)
}

func (a *App) editPlanPost(w http.ResponseWriter, r *http.Request) {
	id := planID(r)
	a.planFormPost(w, r, "Change payment plan", "/billing/plans/"+string(id)+"/edit", func(ctx context.Context, p domain.Principal, in billing.PlanInput) (billing.PaymentPlan, error) {
		return a.Billing.UpdatePlan(ctx, p, id, in)
	}, func(plan billing.PaymentPlan) string {
		return "The plan is changed and " + plan.PayerName + " was emailed the new terms."
	})
}

// ---- Staff plan page ----

type staffPlanView struct {
	Plan              billing.PaymentPlan
	CSRF              string
	WithdrawKey       string
	CancelKey         string
	Offered, Running  bool
	PhoneOn           bool
	AuthorizedAt      string
	AuthorizedByPhone bool
	Module            bool
	CheckedKey        string
	Checkable         bool
}

// staffPlanPage is the plan page's panels (billing.LayoutPlan) and, above them, the
// alert a plan that needs checking carries.
var staffPlanPage = template.Must(template.New("plan").Funcs(planFuncs).Parse(`{{define "attention"}}{{if .Plan.Attention}}<p class="card" role="alert" id="plan-attention">{{.Plan.Attention}}</p>{{end}}{{end}}
{{define "details"}}{{with .Plan}}<dl>
<dt>Matter</dt><dd><a href="/practice/matters/{{.MatterID}}">{{.MatterNumber}} {{.MatterName}}</a></dd>
<dt>Payer</dt><dd>{{.PayerName}}</dd>
<dt>Status</dt><dd data-status="{{.Status}}">{{status .Status}}</dd>
<dt>Total</dt><dd>{{money .TotalCents}}</dd>
{{if .DownPaymentCents}}<dt>Down payment</dt><dd>{{money .DownPaymentCents}}</dd>{{end}}
<dt>Installments</dt><dd>{{.InstallmentCount}} of {{money .InstallmentCents}}, {{interval .Interval}}, from {{day .FirstOn}}</dd>
<dt>Where the money goes</dt><dd>{{where .}}</dd>
<dt>Paid so far</dt><dd>{{money .PaidCents}}</dd>
{{if .Invoices}}<dt>Invoices</dt><dd>{{range $i, $v := .Invoices}}{{if $i}}, {{end}}<a href="/billing/invoices/{{$v.ID}}">{{$v.Number}}</a>{{end}}</dd>{{end}}
{{if .Note}}<dt>Note to the client</dt><dd>{{.Note}}</dd>{{end}}
{{if .AuthorizationText}}<dt>Authorization</dt><dd>{{.AuthorizationText}}{{if $.AuthorizedAt}}, {{$.AuthorizedAt}}{{end}}</dd>{{end}}
{{if $.Module}}<dt>Runs on</dt><dd>The payment module {{.Processor}}</dd>{{end}}
</dl>{{end}}{{end}}
{{define "installments"}}{{with .Plan}}<table><thead><tr><th>Installment</th><th>Date</th><th class="num">Amount</th><th>Status</th><th>{{if $.Module}}Transaction{{else}}LawPay transaction{{end}}</th><th></th></tr></thead><tbody>
{{range .Installments}}<tr><td>{{.Number}}</td><td>{{day .DueOn}}</td><td class="num">{{money .AmountCents}}</td><td>{{.Status}}</td><td>{{.TransactionID}}</td><td>{{if and (eq .Status "failed") (not $.Module)}}<a href="/billing/plans/{{$.Plan.ID}}/take?occurrence_id={{.OccurrenceID}}">Take this payment</a>{{end}}</td></tr>
{{end}}</tbody></table>{{end}}{{end}}
{{define "offered"}}{{if .Offered}}<p><a class="button" href="/billing/plans/{{.Plan.ID}}/edit">Change the plan</a>{{if .PhoneOn}} <a class="button" href="/billing/plans/{{.Plan.ID}}/phone">Enroll by phone</a>{{end}}</p>
<form method="post" action="/billing/plans/{{.Plan.ID}}/withdraw">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="idempotency_key" value="{{.WithdrawKey}}">
<button type="submit">Withdraw the plan</button>
</form>{{end}}{{end}}
{{define "cancel"}}{{if .Running}}<form method="post" action="/billing/plans/{{.Plan.ID}}/cancel">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="idempotency_key" value="{{.CancelKey}}">
<p>Cancelling stops {{if .Module}}the payment module's{{else}}LawPay's{{end}} future charges. Payments already made stay.</p>
<button type="submit">Cancel the plan</button>
</form>{{end}}{{end}}
{{define "checked"}}{{if .Checkable}}<form method="post" action="/billing/plans/{{.Plan.ID}}/checked">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="idempotency_key" value="{{.CheckedKey}}">
<p>Use this once you've checked the plan with the payment module.</p>
<button type="submit">Mark as checked</button>
</form>{{end}}{{end}}`))

func (a *App) staffPlanPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.staffPlanCaller(r)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	plan, err := a.Billing.GetPlan(r.Context(), p, planID(r))
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	phone, _ := a.Settings.Get(r.Context(), "payments.plan_allow_staff_enrollment")
	view := staffPlanView{Plan: plan, CSRF: csrfOf(r), WithdrawKey: pageKey(), CancelKey: pageKey(), Offered: plan.Status == billing.PlanOffered,
		Running: plan.Status == billing.PlanActive || plan.Status == billing.PlanPastDue, PhoneOn: phone == "true",
		Module: plan.Processor != billing.BuiltinLawPay, CheckedKey: pageKey(), Checkable: plan.AttentionCode != ""}
	if plan.AuthorizedAt != nil {
		view.AuthorizedAt = a.firmTime(r.Context(), *plan.AuthorizedAt).Format(domain.ShownTime)
	}
	var buf bytes.Buffer
	err = staffPlanPage.ExecuteTemplate(&buf, "attention", view)
	var bodies map[string]template.HTML
	if err == nil {
		bodies, err = payBodies(staffPlanPage, view, "details", "installments", "offered", "cancel", "checked")
	}
	var panels template.HTML
	if err == nil {
		panels, err = a.payPanels(r, p, billing.LayoutPlan, "", bodies)
	}
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	buf.WriteString(string(panels))
	frame.Write(w, r, frame.Page{Title: "Payment plan", Area: "billing", Body: template.HTML(buf.String())})
}

// staffPlanAction runs a withdraw or cancel form once per its idempotency key.
func (a *App) staffPlanAction(w http.ResponseWriter, r *http.Request, title, op string, act func(ctx context.Context, p domain.Principal, id domain.ID) (billing.PaymentPlan, error), done string) {
	p, err := a.staffPlanCaller(r)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	id := planID(r)
	back := planLink{"/billing/plans/" + string(id), "Open the plan"}
	if err := r.ParseForm(); err != nil {
		planOutcome(w, r, false, title, "", domain.Invalid("form", "The form couldn't be read. Reload the page and try again."), back)
		return
	}
	if err := a.scopes(r, "payments:write"); err != nil {
		planFail(w, r, false, err)
		return
	}
	formKey(r)
	res, _, err := a.idempotentTx(r.Context(), p, op+"/"+string(id), r.Header.Get("Idempotency-Key"), nil, func(ctx context.Context) (idemResult, error) {
		plan, err := act(ctx, p, id)
		if err != nil {
			return idemResult{}, err
		}
		return idemResult{Status: http.StatusOK, Body: plan}, nil
	})
	if err != nil {
		planOutcome(w, r, false, title, "", err, back)
		return
	}
	plan, err := resultPlan(res)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	planOutcome(w, r, false, title, done, nil, back, planLink{"/practice/matters/" + string(plan.MatterID), "Back to the matter"})
}

func (a *App) withdrawPlanPost(w http.ResponseWriter, r *http.Request) {
	a.staffPlanAction(w, r, "Withdraw payment plan", "withdrawPaymentPlan", a.Billing.WithdrawPlan, "The plan is withdrawn. Nothing was charged.")
}

func (a *App) cancelPlanPost(w http.ResponseWriter, r *http.Request) {
	a.staffPlanAction(w, r, "Cancel payment plan", "cancelPaymentPlan", a.Billing.CancelPlan, "The plan is cancelled. No more installments will be charged. Payments already made stay.")
}

func (a *App) checkedPlanPost(w http.ResponseWriter, r *http.Request) {
	a.staffPlanAction(w, r, "Mark payment plan as checked", "markPaymentPlanChecked", a.Billing.MarkPlanChecked, "The plan is marked as checked.")
}

// ---- Hosted Fields pages: phone enrollment, taking an installment, the client's pages ----

type planCardView struct {
	// Hosted and PublicKey are LawPay's Hosted Fields script and public key. The form
	// carries them, so a LawPay plan loads LawPay's fields whatever payments.processor
	// names now: a plan stays with the processor recorded on it.
	Action, CSRF, Key, Button, Hosted, PublicKey, Return string
	Plan                                                 billing.PaymentPlan
	AuthText                                             string
	Authorize                                            string
	OccurrenceID                                         string
	Amount                                               domain.Cents
	Portal                                               bool
	// CardOnly leaves the bank account out (lawpay.card_only).
	CardOnly bool
	// page is the staff screen's layout page (phone or take) and who its viewer; the
	// client's portal pages have no panels.
	page string
	who  domain.Principal
}

// planCard is the Hosted Fields page. The client's portal page draws its parts in a
// column; a staff page draws them as panels (plan, authorization and payment).
var planCard = template.Must(template.New("card").Funcs(planFuncs).Parse(`<link rel="stylesheet" href="/ui/appearance.css"><link rel="stylesheet" href="/portal/pay/hostedfields.css">
{{template "plan" .}}
{{template "amount" .}}
{{template "authorization" .}}
{{template "payment" .}}
<p><a href="{{.Return}}">Back</a></p>
{{define "plan"}}{{with .Plan}}<dl{{if $.Portal}} class="card"{{end}}>
<dt>Matter</dt><dd>{{.MatterNumber}} {{.MatterName}}</dd>
<dt>Total</dt><dd>{{money .TotalCents}}</dd>
{{if .DownPaymentCents}}<dt>Down payment, charged now</dt><dd>{{money .DownPaymentCents}}</dd>{{end}}
<dt>Installments</dt><dd>{{.InstallmentCount}} of {{money .InstallmentCents}}, {{interval .Interval}}, from {{day .FirstOn}}</dd>
<dt>Where the money goes</dt><dd>{{where .}}</dd>
{{if .Note}}<dt>Note from the firm</dt><dd>{{.Note}}</dd>{{end}}
</dl>{{end}}{{end}}
{{define "amount"}}{{if .Amount}}<p>This charges {{money .Amount}} once. LawPay's schedule for the other installments doesn't change.</p>{{end}}{{end}}
{{define "authorization"}}{{if .AuthText}}<p{{if .Portal}} class="card"{{end}} id="plan-authorization">{{.AuthText}}</p>{{end}}{{end}}
{{define "payment"}}{{if not .Portal}}<div id="plan-pay-terms">{{template "plan" .}}{{template "authorization" .}}</div>{{template "amount" .}}
{{end}}<form id="plan-form" class="lawpay-dialog lawpay-inline{{if .Portal}} card{{end}}" method="post" action="{{.Action}}" data-hosted-fields="{{.Hosted}}" data-public-key="{{.PublicKey}}">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="idempotency_key" value="{{.Key}}">
<input type="hidden" name="token_id" value="">
{{if .OccurrenceID}}<input type="hidden" name="occurrence_id" value="{{.OccurrenceID}}">{{end}}
{{if not .CardOnly}}<fieldset id="plan-pay-with"><legend>Pay with</legend>
<label><input type="radio" name="pay_with" value="card" checked> Card</label>
<label><input type="radio" name="pay_with" value="bank"> Bank account (ACH)</label>
</fieldset>{{end}}
<fieldset id="plan-card"><legend>Card</legend>
<p><label>Name on card<br><input id="billing-name" required autocomplete="{{if .Portal}}cc-name{{else}}off{{end}}"></label></p>
<p><label>Email<br><input id="billing-email" type="email" required autocomplete="{{if .Portal}}email{{else}}off{{end}}"></label></p>
<div class="lawpay-row"><label class="wide">Billing address<br><input id="billing-address" required autocomplete="{{if .Portal}}billing address-line1{{else}}off{{end}}"></label>
<label>Billing ZIP<br><input id="billing-postal" required autocomplete="{{if .Portal}}billing postal-code{{else}}off{{end}}"></label></div>
<label>Card number<div id="card-number" class="lawpay-field"></div></label>
<div class="lawpay-row"><label>Expiration month<br><input id="exp-month" inputmode="numeric" required ` + monthRule + ` autocomplete="{{if .Portal}}cc-exp-month{{else}}off{{end}}"></label>
<label>Expiration year<br><input id="exp-year" inputmode="numeric" required ` + yearRule + ` autocomplete="{{if .Portal}}cc-exp-year{{else}}off{{end}}"></label>
<label>CVV<div id="card-cvv" class="lawpay-field"></div></label></div>
</fieldset>
{{if not .CardOnly}}<fieldset id="plan-bank" disabled hidden><legend>Bank account</legend>
<p><label>Account holder<br><select id="bank-holder"><option value="individual">A person</option><option value="business">A business</option></select></label></p>
<p id="bank-person"><label>First name<br><input id="bank-given-name" required autocomplete="off"></label><br><label>Last name<br><input id="bank-surname" required autocomplete="off"></label></p>
<p id="bank-company" hidden><label>Business name<br><input id="bank-business-name" required disabled autocomplete="off"></label></p>
<p><label>Account type<br><select id="bank-account-type"><option value="checking">Checking</option><option value="savings">Savings</option></select></label></p>
<label>Routing number<div id="routing-number" class="lawpay-field"></div></label>
<label>Bank account number<div id="bank-account-number" class="lawpay-field"></div></label>
</fieldset>{{end}}
{{if .Authorize}}<p><label><input type="checkbox" name="authorize" value="true" required> {{.Authorize}}</label></p>{{end}}
<p id="plan-error" role="alert"></p>
<button id="plan-submit" class="lawpay-go" type="submit" disabled>{{.Button}}</button>
</form>
<p>Payments processed securely by LawPay. Card{{if not .CardOnly}} and bank account{{end}} details go straight to LawPay and never reach Togavsu.</p>{{end}}`))

// planModuleCard is the form for a plan on a payment module (payment.plans.v1). The core
// loads no payment fields: the post sends the browser to the module's own page.
var planModuleCard = template.Must(template.New("module").Funcs(planFuncs).Parse(`{{template "plan" .}}
{{template "authorization" .}}
{{template "payment" .}}
<p><a href="{{.Return}}">Back</a></p>
{{define "plan"}}{{with .Plan}}<dl{{if $.Portal}} class="card"{{end}}>
<dt>Matter</dt><dd>{{.MatterNumber}} {{.MatterName}}</dd>
<dt>Total</dt><dd>{{money .TotalCents}}</dd>
{{if .DownPaymentCents}}<dt>Down payment</dt><dd>{{money .DownPaymentCents}}</dd>{{end}}
<dt>Installments</dt><dd>{{.InstallmentCount}} of {{money .InstallmentCents}}, {{interval .Interval}}, from {{day .FirstOn}}</dd>
<dt>Where the money goes</dt><dd>{{where .}}</dd>
{{if .Note}}<dt>Note from the firm</dt><dd>{{.Note}}</dd>{{end}}
</dl>{{end}}{{end}}
{{define "authorization"}}{{if .AuthText}}<p{{if .Portal}} class="card"{{end}} id="plan-authorization">{{.AuthText}}</p>{{end}}{{end}}
{{define "payment"}}{{if not .Portal}}<div id="plan-pay-terms">{{template "plan" .}}{{template "authorization" .}}</div>{{end}}<form id="plan-module-form"{{if .Portal}} class="card"{{end}} method="post" action="{{.Action}}">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="idempotency_key" value="{{.Key}}">
{{if .Authorize}}<p><label><input type="checkbox" name="authorize" value="true" required> {{.Authorize}}</label></p>{{end}}
<button type="submit">{{.Button}}</button>
</form>
<p>The firm's payment module takes the card or bank details on its own page. They never reach Togavsu.</p>{{end}}`))

// planCardBody draws a card page's body from t: the client's portal page as it is, or
// a staff page's panels between the page's style sheet and its Back link.
func (a *App) planCardBody(r *http.Request, t *template.Template, view planCardView) (template.HTML, error) {
	var buf bytes.Buffer
	if view.Portal {
		err := t.Execute(&buf, view)
		return template.HTML(buf.String()), err
	}
	bodies, err := payBodies(t, view, "plan", "authorization", "payment")
	if err != nil {
		return "", err
	}
	panels, err := a.payPanels(r, view.who, view.page, "", bodies)
	if err != nil {
		return "", err
	}
	if view.Hosted != "" {
		buf.WriteString(`<link rel="stylesheet" href="/portal/pay/hostedfields.css">` + "\n")
	}
	buf.WriteString(string(panels))
	buf.WriteString(`<p><a href="` + template.HTMLEscapeString(view.Return) + `">Back</a></p>`)
	return template.HTML(buf.String()), nil
}

func (a *App) renderPlanCard(w http.ResponseWriter, r *http.Request, title string, view planCardView) {
	if view.Plan.Processor != billing.BuiltinLawPay {
		if view.OccurrenceID != "" {
			planOutcome(w, r, view.Portal, title, "", domain.Conflict(billing.PlanModuleNotRun), planLink{view.Return, "Back"})
			return
		}
		view.CSRF, view.Key = csrfOf(r), pageKey()
		body, err := a.planCardBody(r, planModuleCard, view)
		if err != nil {
			planFail(w, r, view.Portal, err)
			return
		}
		pg := frame.Page{Title: title, Area: "billing", Body: body}
		if view.Portal {
			w.Header().Set("Cache-Control", "no-store")
			pg.RestoreNotice = true
			frame.Bare(w, pg)
			return
		}
		frame.Write(w, r, pg)
		return
	}
	hosted, err := a.hostedFieldsHeaders(w, r)
	if err != nil {
		planFail(w, r, view.Portal, err)
		return
	}
	public, _ := a.Settings.Get(r.Context(), "lawpay.public_key")
	if demo.Enabled {
		public = ""
	}
	cards, _ := a.Settings.Get(r.Context(), "lawpay.card_only")
	view.CardOnly = cards == "true"
	view.Hosted, view.PublicKey, view.CSRF, view.Key = hosted, public, csrfOf(r), pageKey()
	body, err := a.planCardBody(r, planCard, view)
	if err != nil {
		planFail(w, r, view.Portal, err)
		return
	}
	pg := frame.Page{Title: title, Area: "billing", Body: body, Scripts: []string{"/portal/plans/hostedfields.js"}}
	if view.Portal {
		pg.RestoreNotice = true
		frame.Bare(w, pg)
		return
	}
	frame.Write(w, r, pg)
}

// tokenForm reads a Hosted Fields form: its token, the authorize box and the key.
func tokenForm(r *http.Request) (billing.AuthorizeInput, error) {
	if err := r.ParseForm(); err != nil {
		return billing.AuthorizeInput{}, domain.Invalid("form", "The form couldn't be read. Reload the page and try again.")
	}
	formKey(r)
	return billing.AuthorizeInput{TokenID: r.PostForm.Get("token_id"), Authorize: r.PostForm.Get("authorize") == "true"}, nil
}

// planCardPost runs one Hosted Fields form through the JSON path's idempotent charge and
// shows its result as a page.
func (a *App) planCardPost(w http.ResponseWriter, r *http.Request, portal bool, title, op string, body any, call func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error), done string, links ...planLink) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		planFail(w, r, portal, err)
		return
	}
	if a.Billing.PlanRunsOnModule(r.Context(), planID(r)) {
		// payment.plans.v1: the module's authorization_url is never stored, so the answer
		// isn't kept for replay; an unanswered module call is sent again with its request_id.
		plan, err := call(r.Context(), p)
		if err != nil {
			planOutcome(w, r, portal, title, "", err, links...)
			return
		}
		if plan.AuthorizationURL == "" {
			planOutcome(w, r, portal, title, done, nil, links...)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, plan.AuthorizationURL, http.StatusSeeOther)
		return
	}
	raw, _ := json.Marshal(body)
	rec := &planRecorder{header: http.Header{}}
	a.idempotentCharge(rec, r, p, op, raw, func(w http.ResponseWriter) {
		plan, err := call(r.Context(), p)
		writePaymentResult(w, plan, err)
	})
	if rec.code == http.StatusOK {
		planOutcome(w, r, portal, title, done, nil, links...)
		return
	}
	var problem struct {
		Message, Error, Code string
		TransactionID        string `json:"lawpay_transaction_id"`
	}
	_ = json.Unmarshal(rec.body.Bytes(), &problem)
	msg := problem.Message
	if msg == "" {
		msg = problem.Error
	}
	err = &billing.PaymentError{Message: msg, Code: problem.Code, TransactionID: problem.TransactionID, HTTPStatus: rec.code}
	if msg == "" {
		err = &billing.PaymentError{Message: planProblem(errors.New("")), HTTPStatus: rec.code}
	}
	planOutcome(w, r, portal, title, "", err, links...)
}

// planRecorder keeps a JSON answer so a form post can show it as a page.
type planRecorder struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (p *planRecorder) Header() http.Header { return p.header }
func (p *planRecorder) Write(b []byte) (int, error) {
	if p.code == none {
		p.code = http.StatusOK
	}
	return p.body.Write(b)
}
func (p *planRecorder) WriteHeader(code int) { p.code = code }

func (a *App) phonePlanPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.staffPlanCaller(r)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	plan, err := a.Billing.GetPlan(r.Context(), p, planID(r))
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	back := "/billing/plans/" + string(plan.ID)
	if on, _ := a.Settings.Get(r.Context(), "payments.plan_allow_staff_enrollment"); on != "true" || plan.Status != billing.PlanOffered {
		planOutcome(w, r, false, "Enroll by phone", "", domain.Conflict("Phone enrollment is for an offered plan, with Staff can enroll by phone on in Administrative > Payments."), planLink{back, "Open the plan"})
		return
	}
	a.renderPlanCard(w, r, "Enroll by phone", planCardView{Action: back + "/phone", Plan: plan, Return: back, Button: "Set up the plan", page: billing.LayoutPlanPhone, who: p,
		AuthText:  "Read this to the client: " + a.Billing.PlanAuthorizationText(r.Context()),
		Authorize: "The client authorized these charges by phone"})
}

func (a *App) phonePlanPost(w http.ResponseWriter, r *http.Request) {
	id := planID(r)
	back := planLink{"/billing/plans/" + string(id), "Open the plan"}
	in, err := tokenForm(r)
	if err != nil {
		planOutcome(w, r, false, "Enroll by phone", "", err, back)
		return
	}
	a.planCardPost(w, r, false, "Enroll by phone", "authorizePaymentPlan/"+string(id), in, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.AuthorizePlan(ctx, p, id, in, requestIP(r))
	}, "The plan is set up in LawPay. The authorization is recorded as taken by phone.", back)
}

func (a *App) takeInstallmentPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.staffPlanCaller(r)
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	plan, err := a.Billing.GetPlan(r.Context(), p, planID(r))
	if err != nil {
		planFail(w, r, false, err)
		return
	}
	back := "/billing/plans/" + string(plan.ID)
	occurrence := r.URL.Query().Get("occurrence_id")
	for _, inst := range plan.Installments {
		if inst.OccurrenceID == occurrence && occurrence != "" && inst.Status == billing.InstallmentFailed {
			a.renderPlanCard(w, r, "Take a past due installment", planCardView{Action: back + "/take", Plan: plan, Return: back, Button: "Charge " + practice.Money(inst.AmountCents),
				OccurrenceID: occurrence, Amount: inst.AmountCents, page: billing.LayoutPlanTake, who: p})
			return
		}
	}
	planOutcome(w, r, false, "Take a past due installment", "", domain.Conflict("Only a failed installment can be taken as a one-time payment."), planLink{back, "Open the plan"})
}

func (a *App) takeInstallmentPost(w http.ResponseWriter, r *http.Request) {
	id := planID(r)
	back := planLink{"/billing/plans/" + string(id), "Open the plan"}
	tok, err := tokenForm(r)
	if err != nil {
		planOutcome(w, r, false, "Take a past due installment", "", err, back)
		return
	}
	in := billing.TakeInstallmentInput{OccurrenceID: r.PostForm.Get("occurrence_id"), TokenID: tok.TokenID}
	a.planCardPost(w, r, false, "Take a past due installment", "takePaymentPlanInstallment/"+string(id), in, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.TakeInstallment(ctx, p, id, in)
	}, "The installment is paid and counts toward the plan.", back)
}

// ---- Client portal pages ----

type portalPlanView struct {
	Plan      billing.PaymentPlan
	CSRF, Key string
	Running   bool
}

var portalPlanSummary = template.Must(template.New("portal").Funcs(planFuncs).Parse(`{{with .Plan}}<dl class="card">
<dt>Matter</dt><dd>{{.MatterNumber}} {{.MatterName}}</dd>
<dt>Status</dt><dd data-status="{{.Status}}">{{status .Status}}</dd>
<dt>Total</dt><dd>{{money .TotalCents}}</dd>
<dt>Paid so far</dt><dd>{{money .PaidCents}}</dd>
<dt>Where the money goes</dt><dd>{{where .}}</dd>
</dl>
{{if .Attention}}<p class="card" role="alert">The firm is checking this plan with its payment module. Contact the firm if you have questions.</p>{{end}}
<table><thead><tr><th>Installment</th><th>Date</th><th class="num">Amount</th><th>Status</th></tr></thead><tbody>
{{range .Installments}}<tr><td>{{.Number}}</td><td>{{day .DueOn}}</td><td class="num">{{money .AmountCents}}</td><td>{{.Status}}</td></tr>
{{end}}</tbody></table>{{end}}
{{if .Running}}<p><a class="button" href="/portal/plans/{{.Plan.ID}}/method">Change card or bank account</a></p>
<form class="card" method="post" action="/portal/plans/{{.Plan.ID}}/cancel">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="idempotency_key" value="{{.Key}}">
<p>Cancelling stops future installments. Payments already made stay.</p>
<button type="submit">Cancel my payment plan</button>
</form>{{end}}
<p><a href="/portal">Back to the portal</a></p>`))

func (a *App) portalPlanPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.clientPlanCaller(r)
	if err != nil {
		planFail(w, r, true, err)
		return
	}
	plan, err := a.Billing.GetPlan(r.Context(), p, planID(r))
	if err != nil {
		planFail(w, r, true, err)
		return
	}
	self := domain.PortalPlanPath(plan.ID)
	if plan.Status == billing.PlanOffered {
		a.renderPlanCard(w, r, "Your payment plan", planCardView{Action: self, Plan: plan, Return: "/portal", Portal: true,
			Button: "Authorize the plan", AuthText: a.Billing.PlanAuthorizationText(r.Context()), Authorize: "I authorize these charges"})
		return
	}
	view := portalPlanView{Plan: plan, CSRF: csrfOf(r), Key: pageKey(), Running: plan.Status == billing.PlanActive || plan.Status == billing.PlanPastDue}
	var buf bytes.Buffer
	if err := portalPlanSummary.Execute(&buf, view); err != nil {
		planFail(w, r, true, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	frame.Bare(w, frame.Page{Title: "Your payment plan", Area: "billing", Body: template.HTML(buf.String()), RestoreNotice: true})
}

func (a *App) portalPlanPost(w http.ResponseWriter, r *http.Request) {
	id := planID(r)
	back := planLink{domain.PortalPlanPath(id), "Open your payment plan"}
	if _, err := a.clientPlanCaller(r); err != nil {
		planFail(w, r, true, err)
		return
	}
	in, err := tokenForm(r)
	if err != nil {
		planOutcome(w, r, true, "Your payment plan", "", err, back)
		return
	}
	a.planCardPost(w, r, true, "Your payment plan", "authorizePaymentPlan/"+string(id), in, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.AuthorizePlan(ctx, p, id, in, requestIP(r))
	}, "Your payment plan is set up. You'll get an email from the firm if an installment doesn't go through.", back, planLink{"/portal", "Back to the portal"})
}

func (a *App) portalMethodPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.clientPlanCaller(r)
	if err != nil {
		planFail(w, r, true, err)
		return
	}
	plan, err := a.Billing.GetPlan(r.Context(), p, planID(r))
	if err != nil {
		planFail(w, r, true, err)
		return
	}
	self := domain.PortalPlanPath(plan.ID)
	if plan.Status != billing.PlanActive && plan.Status != billing.PlanPastDue {
		planOutcome(w, r, true, "Change card", "", domain.Conflict("Only a running plan's card can be changed."), planLink{self, "Open your payment plan"})
		return
	}
	button := "Use this card or bank account"
	if plan.Processor != billing.BuiltinLawPay {
		button = "Change it on the payment module's page"
	}
	a.renderPlanCard(w, r, "Change card", planCardView{Action: domain.PortalPlanMethodPath(plan.ID), Plan: plan, Return: self, Portal: true, Button: button})
}

func (a *App) portalMethodPost(w http.ResponseWriter, r *http.Request) {
	id := planID(r)
	back := planLink{domain.PortalPlanPath(id), "Open your payment plan"}
	if _, err := a.clientPlanCaller(r); err != nil {
		planFail(w, r, true, err)
		return
	}
	in, err := tokenForm(r)
	if err != nil {
		planOutcome(w, r, true, "Change card", "", err, back)
		return
	}
	a.planCardPost(w, r, true, "Change card", "updatePaymentPlanMethod/"+string(id), in, func(ctx context.Context, p domain.Principal) (billing.PaymentPlan, error) {
		return a.Billing.UpdatePlanMethod(ctx, p, id, in)
	}, "Your card or bank account is changed. LawPay uses it for the rest of your installments.", back)
}

func (a *App) portalCancelPost(w http.ResponseWriter, r *http.Request) {
	p, err := a.clientPlanCaller(r)
	if err != nil {
		planFail(w, r, true, err)
		return
	}
	id := planID(r)
	back := planLink{domain.PortalPlanPath(id), "Open your payment plan"}
	if err := r.ParseForm(); err != nil {
		planOutcome(w, r, true, "Cancel payment plan", "", domain.Invalid("form", "The form couldn't be read. Reload the page and try again."), back)
		return
	}
	formKey(r)
	_, _, err = a.idempotentTx(r.Context(), p, "cancelPaymentPlan/"+string(id), r.Header.Get("Idempotency-Key"), nil, func(ctx context.Context) (idemResult, error) {
		plan, err := a.Billing.CancelPlan(ctx, p, id)
		if err != nil {
			return idemResult{}, err
		}
		return idemResult{Status: http.StatusOK, Body: plan}, nil
	})
	if err != nil {
		planOutcome(w, r, true, "Cancel payment plan", "", err, back)
		return
	}
	planOutcome(w, r, true, "Cancel payment plan", "Your payment plan is cancelled. No more installments will be charged. Payments already made stay.", nil, back, planLink{"/portal", "Back to the portal"})
}

// planHostedFields fills a plan form's token_id from LawPay's Hosted Fields, then posts the
// form. The payer picks a card or a bank account (ACH); each has its own Hosted Fields, as
// 8am documents: the card number and CVV, or the routing and account numbers, stay in
// LawPay's frames, and the other inputs have no name, so the browser never sends them to
// Togavsu. The script address and public key come from the form, which only a LawPay plan
// renders, so the firm's current payments.processor never stops a LawPay plan's fields.
const planHostedFields = cardBoxesJS + `(function () {
 var form=document.getElementById('plan-form'); if(!form)return;
 var out=document.getElementById('plan-error'),button=document.getElementById('plan-submit'),boxes={card:null,bank:null},api,sent=false;
 var broken='Card and bank account entry could not load. Reload the page and try again.';
 var cardSet=document.getElementById('plan-card'),bankSet=document.getElementById('plan-bank'),key=form.getAttribute('data-public-key');
 function el(id){return document.getElementById(id);}
 function value(id){return el(id).value;}
 function method(){var on=form.querySelector('input[name=pay_with]:checked');return on?on.value:'card';}
 function business(){return value('bank-holder')==='business';}
 function show(){var m=method();if(bankSet){var b=business();cardSet.disabled=cardSet.hidden=m!=='card';bankSet.disabled=bankSet.hidden=m!=='bank';
  el('bank-person').hidden=b;el('bank-given-name').disabled=el('bank-surname').disabled=b;el('bank-company').hidden=!b;el('bank-business-name').disabled=!b;}
  button.disabled=!boxes[m]||sent;}
 function changed(){retoken();show();}
 function loadBank(){if(boxes.bank||!api)return;try{boxes.bank=lawPayBoxes.open(api,key,[{id:'routing-number',type:'routing_number'},{id:'bank-account-number',type:'bank_account_number'}],changed);show();}catch(err){out.textContent=broken;}}
 var script=document.createElement('script');script.src=form.getAttribute('data-hosted-fields');
 script.onload=function(){try{api=window.AffiniPay.HostedFields;boxes.card=lawPayBoxes.open(api,key,[{id:'card-number',type:'credit_card_number'},{id:'card-cvv',type:'cvv'}],changed);show();if(method()==='bank')loadBank();}catch(err){out.textContent=broken;}};
 script.onerror=function(){out.textContent=broken;};document.head.appendChild(script);
 Array.prototype.forEach.call(form.querySelectorAll('input[name=pay_with]'),function(r){r.addEventListener('change',function(){out.textContent='';if(method()==='bank')loadBank();show();});});
 if(bankSet)el('bank-holder').addEventListener('change',show);show();
 // A press also checks LawPay's boxes when one of the page's own stops the form.
 button.addEventListener('click',function(){if(!sent&&boxes[method()]&&!form.elements.token_id.value)boxes[method()].press();});
 form.addEventListener('submit',async function(event){
  if(form.elements.token_id.value)return;
  event.preventDefault();var m=method(),use=boxes[m];if(sent||!use)return;out.textContent='';if(!use.press())return;sent=true;button.disabled=true;lawPayBoxes.working(button,'Checking your details…');
  try{var extra={name:value('billing-name'),email:value('billing-email'),address1:value('billing-address'),postal_code:value('billing-postal'),exp_month:value('exp-month'),exp_year:lawPayBoxes.year(value('exp-year'))};
   if(m==='bank'){extra={account_holder_type:business()?'business':'individual',account_type:value('bank-account-type')};if(business()){extra.name=value('bank-business-name');}else{extra.given_name=value('bank-given-name');extra.surname=value('bank-surname');}}
   var token=await use.fields.getPaymentToken(extra);if(!token||!token.id)throw new Error('no token');
   form.elements.token_id.value=token.id;
   // requestSubmit, so the restore check sees the post; with the token set, this listener lets it go.
   // If the restore check keeps the page, the payer can press again: the same token and
   // idempotency key go with the retry, and the check guards a press while a save is out.
   if(form.requestSubmit){form.requestSubmit();sent=false;lawPayBoxes.working(button);show();}else{form.submit();}
  }catch(err){sent=false;lawPayBoxes.working(button);show();out.textContent=lawPayBoxes.refusal(err);}
 });
 // A changed field needs a new token, so the next press tokenizes what was typed. The card
 // and bank numbers change inside LawPay's frames, which report each change through the
 // Hosted Fields state callback.
 function retoken(e){if(!e||e.target!==form.elements.token_id)form.elements.token_id.value='';}
 form.addEventListener('input',retoken);form.addEventListener('change',retoken);
})();`
