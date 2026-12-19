package billing

import (
	"bytes"
	"fmt"
	"html/template"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The staff payment screens (payment plans, invoice autopay and Take consultation
// payment) are drawn by the core, which owns their forms. They are arranged like the
// other billing screens: each declares its panels here, each user shows, hides and
// reorders them and keeps named setups, and DrawPay draws the panels with the same
// markup the billing-panels template uses. Only where a block sits changes: every form
// keeps its fields, ids and action, and the client's portal pages have no panels.

// Payment screen layout page ids, as /api/v1/layout-pages lists them.
const (
	LayoutPlanNew     = "billing-plan-new"
	LayoutPlan        = "billing-plan"
	LayoutPlanEdit    = "billing-plan-edit"
	LayoutPlanPhone   = "billing-plan-phone"
	LayoutPlanTake    = "billing-plan-take"
	LayoutAutopayList = "billing-autopay-list"
	LayoutAutopay     = "billing-autopay"
	LayoutTakePayment = "billing-take-payment"
)

// planFormPanels are the New and Change payment plan form's panels: the schedule and
// its send button show after Show the schedule.
func planFormPanels() []pagelayout.Panel {
	return []pagelayout.Panel{
		panel("matter", "Matter"),
		panel("terms", "Plan terms"),
		panel("schedule", "Schedule"),
		panel("send", "Send the plan"),
	}
}

// planCardPanels are the phone enrollment and Take a past due installment panels. The
// authorization shows only where the client must hear it.
func planCardPanels() []pagelayout.Panel {
	return []pagelayout.Panel{
		panel("plan", "Plan"),
		panel("authorization", "Authorization"),
		panel("payment", "Card or bank account"),
	}
}

// payScreens lists the arrangeable payment screens, each panel in the order the screen
// drew it before it had panels, all in the main column.
var payScreens = []pagelayout.Page{
	{ID: LayoutPlanNew, Title: "New payment plan", Panels: planFormPanels()},
	{ID: LayoutPlan, Title: "Payment plan", Panels: []pagelayout.Panel{
		panel("details", "Plan"),
		panel("installments", "Installments"),
		panel("offered", "Change or withdraw"),
		panel("cancel", "Cancel the plan"),
		panel("checked", "Mark as checked"),
	}},
	{ID: LayoutPlanEdit, Title: "Change payment plan", Panels: planFormPanels()},
	{ID: LayoutPlanPhone, Title: "Enroll by phone", Panels: planCardPanels()},
	{ID: LayoutPlanTake, Title: "Take a past due installment", Panels: planCardPanels()},
	{ID: LayoutAutopayList, Title: "Invoice autopay", Panels: []pagelayout.Panel{
		panel("about", "How autopay works"),
		panel("list", "Autopay"),
	}},
	{ID: LayoutAutopay, Title: "Autopay", Panels: []pagelayout.Panel{
		panel("summary", "Autopay"),
		panel("agreement", "What the client agreed to"),
		panel("charges", "Invoice charges"),
		panel("stop", "Turn off autopay"),
	}},
	{ID: LayoutTakePayment, Title: "Take consultation payment", Panels: []pagelayout.Panel{
		panel("pick", "Matter and client"),
		panel("payment", "Consultation payment"),
	}},
}

// PayLayouts lists the payment screens whose panels users arrange.
func PayLayouts() []pagelayout.Page {
	out := make([]pagelayout.Page, len(payScreens))
	copy(out, payScreens)
	return out
}

func payScreen(id string) (pagelayout.Page, bool) {
	for _, pg := range payScreens {
		if pg.ID == id {
			return pg, true
		}
	}
	return pagelayout.Page{}, false
}

// ArrangePay is the viewer's arrangement of the payment screen id, with only the panels
// has keeps (the screen's sections that show for this view). back is where the layout
// forms return; empty is the request's own address without its one-time flags. With no
// store, or for a client, it is the declared arrangement with no setup controls.
func ArrangePay(r *http.Request, p domain.Principal, store pagelayout.Layouts, id, back string, has func(id string) bool) (pagelayout.Arrangement, error) {
	decl, ok := payScreen(id)
	if !ok {
		return pagelayout.Arrangement{}, fmt.Errorf("billing: no payment screen %q", id)
	}
	view := pagelayout.Page{ID: decl.ID, Title: decl.Title}
	for _, pn := range decl.Panels {
		if has == nil || has(pn.ID) {
			view.Panels = append(view.Panels, pn)
		}
	}
	if back == "" {
		back = screenBack(r)
	}
	if store == nil || ClientOnly(p) {
		return pagelayout.Default(view, back), nil
	}
	return store.Arrange(r, p, view, back)
}

// PayScreen is one arranged payment screen: the arrangement, the viewer's form token for
// the panel buttons, and each panel's body by panel id.
type PayScreen struct {
	Layout pagelayout.Arrangement
	CSRF   string
	Bodies map[string]template.HTML
}

// payCell is one panel and its body for the pay-panel template.
type payCell struct {
	P pagelayout.Placed
	pagelayout.Controls
	Editing bool
	Body    template.HTML
}

// Cell pairs a panel, at place i of its column col, with its body.
func (s PayScreen) Cell(p pagelayout.Placed, i int, col []pagelayout.Placed) payCell {
	return payCell{P: p, Controls: s.Layout.Controls(p, i, col, s.CSRF), Editing: s.Layout.Editing, Body: s.Bodies[p.ID]}
}

// payPanels draws a payment screen's panels as the billing-panels template draws the
// other billing screens: the setup bar, the main and side columns, and in Customize each
// panel's buttons and the hidden panels.
var payPanels = template.Must(template.New("pay-panels").Parse(`{{$l := .Layout}}{{$l.Tools}}
{{if $l.Editing}}<p class="customize-hint" id="customize-hint">Use the buttons on each panel to move it or hide it; each click saves right away. Only you see this arrangement. To keep it under a name, click Save as.</p>{{end}}
{{$main := $l.In "" false false}}{{$side := $l.In "" true false}}
<div class="matter-grid billing-grid{{if not $side}} one{{end}}">
  <div class="matter-main">
    {{range $i, $p := $main}}{{template "pay-panel" ($.Cell $p $i $main)}}{{else}}{{if and $l.Panels (not $side)}}<p class="muted">Every panel on this page is hidden.{{if not $l.Editing}} Click Customize to show one.{{end}}</p>{{end}}{{end}}
  </div>
  {{if $side}}<aside class="matter-side" aria-label="Side panels">
    {{range $i, $p := $side}}{{template "pay-panel" ($.Cell $p $i $side)}}{{end}}
  </aside>{{end}}
</div>
{{if $l.Editing}}{{$hidden := $l.HiddenIn ""}}
<section class="card hidden-panels" id="hidden-panels" aria-labelledby="hidden-h">
  <h2 id="hidden-h">Hidden panels</h2>
  {{if $hidden}}<ul>{{range $i, $p := $hidden}}<li>{{$p.Title}} {{template "pay-panel-op" ($.Cell $p $i $hidden).Show}}</li>{{end}}</ul>{{else}}<p class="muted">No hidden panels on this page.</p>{{end}}
</section>
{{end}}
{{define "pay-panel-op"}}<form method="post" action="{{.Base}}/panels/{{.ID}}/{{.Op}}" class="inline panel-op"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="back" value="{{.Back}}">{{with .Past}}<input type="hidden" name="past" value="{{.}}">{{end}}<button type="submit" class="link" aria-label="{{.Label}}: {{.Title}}">{{.Label}}</button></form>{{end}}
{{define "pay-panel"}}<section class="card panel" id="panel-{{.P.ID}}" data-panel="{{.P.ID}}">
  <div class="panel-head">
    <h2>{{.P.Title}}</h2>
    {{if .Editing}}<div class="panel-ops">{{if not .Top}}{{template "pay-panel-op" .Up}}{{end}}{{if not .End}}{{template "pay-panel-op" .Down}}{{end}}{{template "pay-panel-op" .Move}}{{template "pay-panel-op" .Hide}}</div>{{end}}
  </div>
{{.Body}}
</section>
{{end}}`))

// DrawPay draws the screen's panels.
func DrawPay(s PayScreen) (template.HTML, error) {
	var buf bytes.Buffer
	if err := payPanels.Execute(&buf, s); err != nil {
		return "", err
	}
	return template.HTML(buf.String()), nil
}
