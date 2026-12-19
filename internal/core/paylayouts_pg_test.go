package core

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// payScreenCase is one staff payment screen: its address, layout page, the panels it
// draws in their standard order, and text it must still show.
type payScreenCase struct {
	path, page string
	panels     []string
	wants      []string
}

// payScreenRig is a synthetic firm with an offered plan, a running plan with a failed
// installment, and a client's autopay, and the payment screens to open on it.
func payScreenRig(t *testing.T) (*autopayRig, []payScreenCase) {
	t.Helper()
	r := newAutopayRig(t)
	f := r.f
	taken := authorized(t, f, r.client, r.matter, nil)
	rec := str(t, f.staff.must(http.StatusOK, "GET", "/api/v1/payment-plans/"+taken, nil).json, "recurring_id")
	r.g.OccurrenceOutcomes(rec, fake.Decline)
	r.g.AdvanceDays(2)
	if _, err := f.app.Billing.PollPlans(context.Background()); err != nil {
		t.Fatal(err)
	}
	occ := f.firstOccurrence(taken)
	other, _ := f.matter("Second v. Sample", "second@example.test", nil)
	offered := str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/payment-plans", map[string]any{"matter_id": other, "total_cents": 60000,
		"installment_count": 2, "interval": "month", "first_on": planDay(2), "destination": "trust"}).json, "id")
	return r, []payScreenCase{
		{"/billing/plans/new?matter_id=" + other, billing.LayoutPlanNew, []string{"matter", "terms", "schedule", "send"}, []string{"Second v. Sample", "Show the schedule", "Show the schedule to see the installments here", "Show the schedule, then send the plan from here"}},
		{"/billing/plans/" + offered, billing.LayoutPlan, []string{"details", "installments", "offered"}, []string{"Withdraw the plan", "Change the plan"}},
		{"/billing/plans/" + offered + "/edit", billing.LayoutPlanEdit, []string{"matter", "terms", "schedule", "send"}, []string{`action="/billing/plans/` + offered + `/edit"`, "Installment", "Send the plan"}},
		{"/billing/plans/" + offered + "/phone", billing.LayoutPlanPhone, []string{"plan", "authorization", "payment"}, []string{"Read this to the client", `id="plan-form"`, `id="card-number"`}},
		{"/billing/plans/" + taken + "/take?occurrence_id=" + url.QueryEscape(occ), billing.LayoutPlanTake, []string{"plan", "payment"}, []string{"This charges", `name="occurrence_id"`, `id="card-cvv"`}},
		{"/billing/autopay", billing.LayoutAutopayList, []string{"about", "list"}, []string{"/billing/autopay/" + r.autopayID, "Back to payments"}},
		{"/billing/autopay/" + r.autopayID, billing.LayoutAutopay, []string{"summary", "agreement", "charges", "stop"}, []string{"Turn off autopay", "All autopay"}},
		{"/billing/take-payment", billing.LayoutTakePayment, []string{"pick"}, []string{`name="contact_id"`, "Continue to secure card fields"}},
		{"/billing/take-payment?matter_id=" + r.matter + "&contact_id=" + r.contact, billing.LayoutTakePayment, []string{"pick", "payment"},
			[]string{`id="pay-form"`, `id="card-number"`, "Pay consultation fee", "Payment help"}},
	}
}

func panelOrder(t *testing.T, s payScreenCase, body string, panels []string) {
	t.Helper()
	last := -1
	for _, p := range panels {
		at := strings.Index(body, `data-panel="`+p+`"`)
		if at < 0 {
			t.Fatalf("%s lacks panel %s", s.path, p)
		}
		if at < last {
			t.Fatalf("%s draws %s out of order", s.path, p)
		}
		last = at
	}
}

// Every staff payment screen draws its sections as panels with the setup bar, in the
// order the screen had before, and in Customize each panel's buttons. A staff member
// arranges them as anyone else does. The forms keep their fields.
func TestPayScreensDrawPanels(t *testing.T) {
	r, screens := payScreenRig(t)
	f := r.f
	for _, s := range screens {
		body := f.staff.must(http.StatusOK, "GET", s.path, nil).body
		for _, want := range append([]string{`id="page-setups"`, `data-page="` + s.page + `"`, `id="edit-layout"`, `matter-grid billing-grid one`}, s.wants...) {
			if !strings.Contains(body, want) {
				t.Fatalf("%s lacks %q", s.path, want)
			}
		}
		panelOrder(t, s, body, s.panels)
		sep := "?"
		if strings.Contains(s.path, "?") {
			sep = "&"
		}
		edit := f.staff.must(http.StatusOK, "GET", s.path+sep+"edit=1", nil).body
		for _, want := range []string{`id="customize-hint"`, `id="hidden-panels"`, `action="/pages/` + s.page + `/panels/` + s.panels[0] + `/hide"`,
			`action="/pages/` + s.page + `/panels/` + s.panels[0] + `/side"`} {
			if !strings.Contains(edit, want) {
				t.Fatalf("%s Customize lacks %q", s.path, want)
			}
		}
	}
	// The staff Take consultation payment screen is a page with panels, not a dialog over
	// it; the client's deposit page keeps its dialog.
	staffPay := f.staff.must(http.StatusOK, "GET", screens[len(screens)-1].path, nil).body
	if strings.Contains(staffPay, "lawpay-overlay") || !strings.Contains(staffPay, "lawpay-inline") {
		t.Fatal("staff payment screen still draws a dialog")
	}
	if client := r.client.must(http.StatusOK, "GET", "/portal/pay?matter_id="+r.matter, nil).body; !strings.Contains(client, `class="lawpay-overlay"`) || strings.Contains(client, `data-panel=`) {
		t.Fatal("the client's pay page changed")
	}
	// After Show the schedule, the schedule and the send form are panels too, and the
	// send form still sends the plan.
	page := f.staff.must(http.StatusOK, "GET", screens[0].path, nil)
	v := planPageForms(t, page.body, "/billing/plans/new")[0]
	v.Set("total", "300.00")
	v.Set("installment_count", "2")
	v.Set("first_on", planDay(3))
	preview := planSubmit(f.staff, "/billing/plans/new", v)
	if preview.code != http.StatusOK || !strings.Contains(preview.body, `id="plan-schedule"`) {
		t.Fatalf("preview %d", preview.code)
	}
	panelOrder(t, screens[0], preview.body, []string{"matter", "terms", "schedule", "send"})
	// Customize from the preview keeps the terms and the schedule, so Schedule and Send
	// can be shown and moved.
	matter := strings.TrimPrefix(screens[0].path, "/billing/plans/new?")
	link := regexp.MustCompile(`<a [^>]*id="edit-layout"`).FindString(preview.body)
	if !strings.Contains(link, `href="/billing/plans/new?`) || !strings.Contains(link, matter) || !strings.Contains(link, "preview=1") || !strings.Contains(link, "total=300") {
		t.Fatalf("the preview's Customize loses the draft: %s", link)
	}
	href := regexp.MustCompile(`href="([^"]+)"`).FindStringSubmatch(link)
	if href == nil {
		t.Fatalf("customize link: %s", link)
	}
	custom := f.staff.must(http.StatusOK, "GET", html.UnescapeString(href[1]), nil).body
	if !strings.Contains(custom, "Installment") || !strings.Contains(custom, "Send the plan to") || !strings.Contains(custom, `data-panel="schedule"`) || !strings.Contains(custom, `data-panel="send"`) {
		t.Fatal("Customize dropped the schedule")
	}
	f.staff.must(http.StatusOK, "POST", "/api/v1/me/layout/panels/send/hide?page="+billing.LayoutPlanNew, nil)
	hidden := f.staff.must(http.StatusOK, "GET", html.UnescapeString(href[1]), nil).body
	if strings.Contains(hidden, `data-panel="send"`) || !strings.Contains(hidden, "Send the plan") || !strings.Contains(hidden, `/panels/send/show`) {
		t.Fatal("a hidden Send panel cannot be shown from Customize")
	}
	forms := planPageForms(t, preview.body, "/billing/plans/new")
	if done := planSubmit(f.staff, "/billing/plans/new", forms[len(forms)-1]); done.code != http.StatusOK || !strings.Contains(done.body, "The plan is offered to") {
		t.Fatalf("send %d %s", done.code, done.body)
	}
	// The client's portal plan page has no panels.
	taken := strings.Split(strings.Split(screens[4].path, "?")[0], "/")[3]
	if portal := r.client.must(http.StatusOK, "GET", "/portal/plans/"+taken, nil); strings.Contains(portal.body, "data-panel=") || !strings.Contains(portal.body, "Cancel my payment plan") {
		t.Fatal("the client's plan page changed")
	}
}

// Agents list the payment screens and arrange them through the layout API: a PUT of a
// new arrangement moves and hides panels for that user only.
func TestPayScreensArrangeThroughTheAPI(t *testing.T) {
	r, screens := payScreenRig(t)
	f := r.f
	pages := f.staff.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body
	for _, s := range screens {
		if !strings.Contains(pages, `"id":"`+s.page+`"`) {
			t.Fatalf("layout pages lack %s", s.page)
		}
	}
	done := map[string]bool{}
	for _, s := range screens {
		if done[s.page] || len(s.panels) < 2 {
			continue
		}
		done[s.page] = true
		working := f.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page="+s.page, nil)
		var l struct {
			Widgets []map[string]any `json:"widgets"`
		}
		if err := json.Unmarshal([]byte(working.body), &l); err != nil || len(l.Widgets) == 0 {
			t.Fatalf("%s working layout %s", s.page, working.body)
		}
		// The last drawn panel goes to the top; the first is hidden.
		first, last := s.panels[0], s.panels[len(s.panels)-1]
		for _, w := range l.Widgets {
			switch w["widget_id"] {
			case first:
				w["hidden"] = true
			case last:
				w["y"] = 0
				continue
			}
			w["y"] = w["y"].(float64) + 1
		}
		f.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout?page="+s.page, map[string]any{"widgets": l.Widgets})
		body := f.staff.must(http.StatusOK, "GET", s.path, nil).body
		if strings.Contains(body, `data-panel="`+first+`"`) {
			t.Fatalf("%s still draws hidden %s", s.path, first)
		}
		top := strings.Index(body, `data-panel="`+last+`"`)
		for _, p := range s.panels[1 : len(s.panels)-1] {
			if at := strings.Index(body, `data-panel="`+p+`"`); at < 0 || at < top {
				t.Fatalf("%s: %s not moved above %s", s.path, last, p)
			}
		}
		// The attorney's screen keeps the standard order.
		other := f.atty.must(http.StatusOK, "GET", s.path, nil).body
		panelOrder(t, s, other, s.panels)
	}
	// A layout form on Take a past due installment returns to the same installment.
	take := screens[4]
	v := url.Values{"csrf": {f.staff.csrf}, "back": {take.path}}
	res := f.staff.do("POST", "/pages/"+take.page+"/panels/payment/side", v, "X-CSRF-Token", "")
	if !strings.Contains(res.loc, "occurrence_id=") {
		t.Fatalf("layout form went to %d %q", res.code, res.loc)
	}
	body := f.staff.must(http.StatusOK, "GET", take.path, nil).body
	if side := strings.Index(body, `class="matter-side"`); side < 0 || !strings.Contains(body[side:], `data-panel="payment"`) {
		t.Fatal("the payment panel did not move to the side column")
	}
}
