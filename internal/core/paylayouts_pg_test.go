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
		{"/billing/plans/" + offered + "/edit", billing.LayoutPlanEdit, []string{"matter", "terms", "schedule", "send"}, []string{`action="/billing/plans/` + offered + `/edit"`, "Show the schedule", "Show the schedule, then send the plan from here"}},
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
		if s.page == billing.LayoutPlanNew || s.page == billing.LayoutPlanEdit {
			link := regexp.MustCompile(`<a [^>]*id="edit-layout"[^>]*>`).FindString(body)
			href := regexp.MustCompile(`href="([^"]+)"`).FindStringSubmatch(link)
			if href == nil || strings.Contains(href[1], "draft=") || strings.Contains(href[1], "total=") {
				t.Fatalf("%s customize allocated a draft: %s", s.path, link)
			}
			if s.page == billing.LayoutPlanNew && !strings.Contains(html.UnescapeString(href[1]), "matter_id=") {
				t.Fatalf("new plan customize lost the matter: %s", href[1])
			}
		}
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
	v.Set("note", "Synthetic private note")
	preview := planSubmit(f.staff, "/billing/plans/new", v)
	if preview.code != http.StatusOK || !strings.Contains(preview.body, `id="plan-schedule"`) {
		t.Fatalf("preview %d", preview.code)
	}
	panelOrder(t, screens[0], preview.body, []string{"matter", "terms", "schedule", "send"})
	// Customize from the preview keeps the terms and the schedule. The return address
	// is an opaque draft id: the note, the amounts, and the record ids stay out of it.
	link := regexp.MustCompile(`<a [^>]*id="edit-layout"`).FindString(preview.body)
	href := regexp.MustCompile(`href="([^"]+)"`).FindStringSubmatch(link)
	if href == nil {
		t.Fatalf("customize link: %s", link)
	}
	planReturnIsDraft(t, "new customize", href[1])
	newDraft := draftQuery(t, href[1])
	custom := f.staff.must(http.StatusOK, "GET", html.UnescapeString(href[1]), nil).body
	if !strings.Contains(custom, "Installment") || !strings.Contains(custom, "Send the plan to") || !strings.Contains(custom, "Synthetic private note") || !strings.Contains(custom, `data-panel="schedule"`) || !strings.Contains(custom, `data-panel="send"`) {
		t.Fatal("Customize dropped the schedule")
	}
	planReturnIsDraft(t, "new panel back", planBackField(t, custom))
	moved := f.staff.do("POST", "/pages/"+billing.LayoutPlanNew+"/panels/schedule/side", url.Values{"csrf": {f.staff.csrf}, "back": {html.UnescapeString(planBackField(t, custom))}})
	if moved.code != http.StatusSeeOther {
		t.Fatalf("panel move %d %s", moved.code, moved.body)
	}
	planReturnIsDraft(t, "new panel redirect", moved.loc)
	if back, loc := draftQuery(t, planBackField(t, custom)), draftQuery(t, moved.loc); back != newDraft || loc != newDraft {
		t.Fatalf("layout navigation replaced the draft: %s %s %s", newDraft, back, loc)
	}
	if again := f.staff.must(http.StatusOK, "GET", moved.loc, nil).body; !strings.Contains(again, "Installment") || !strings.Contains(again, "Synthetic private note") {
		t.Fatal("the panel redirect dropped the draft")
	}
	if other := f.atty.do("GET", html.UnescapeString(href[1]), nil); strings.Contains(other.body, "Synthetic private note") || strings.Contains(other.body, "300.00") || strings.Contains(other.loc, "note=") {
		t.Fatalf("another user opened the draft: %d %s %s", other.code, other.loc, other.body)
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
	// Opening an offered plan does not turn Send on. A fresh preview does, and the
	// schedule, including a down payment, stays in the send panel when Schedule is hidden.
	edit := f.staff.must(http.StatusOK, "GET", screens[2].path, nil)
	if strings.Contains(edit.body, `id="plan-send-form"`) || strings.Contains(edit.body, `step" value="save"`) {
		t.Fatal("opening an offered plan enabled Send")
	}
	editForm := planPageForms(t, edit.body, screens[2].path)[0]
	editForm.Set("down_payment", "100.00")
	editPreview := planSubmit(f.staff, screens[2].path, editForm)
	if editPreview.code != http.StatusOK || !strings.Contains(editPreview.body, `id="plan-send-form"`) || !strings.Contains(editPreview.body, `id="plan-send-schedule"`) || !strings.Contains(editPreview.body, "The down payment of") || !strings.Contains(editPreview.body, "Installment") {
		t.Fatalf("edit preview %d", editPreview.code)
	}
	edit = editPreview
	editLink := regexp.MustCompile(`<a [^>]*id="edit-layout"`).FindString(edit.body)
	editHref := regexp.MustCompile(`href="([^"]+)"`).FindStringSubmatch(editLink)
	if editHref == nil {
		t.Fatalf("edit customize link: %s", editLink)
	}
	planReturnIsDraft(t, "edit customize", editHref[1])
	if editDraft := draftQuery(t, editHref[1]); editDraft == "" || editDraft == newDraft {
		t.Fatalf("edit draft %s is the new-plan draft %s", editDraft, newDraft)
	}
	if crossed := f.staff.must(http.StatusOK, "GET", screens[2].path+"?draft="+url.QueryEscape(newDraft), nil).body; strings.Contains(crossed, "Synthetic private note") {
		t.Fatal("the edit screen opened the new plan's draft")
	}
	bad := planPageForms(t, f.staff.must(http.StatusOK, "GET", screens[0].path, nil).body, "/billing/plans/new")[0]
	bad.Set("total", "not-money")
	refused := planSubmit(f.staff, "/billing/plans/new", bad)
	refusedLink := regexp.MustCompile(`href="([^"]+)"`).FindStringSubmatch(regexp.MustCompile(`<a [^>]*id="edit-layout"`).FindString(refused.body))
	if refused.code != http.StatusUnprocessableEntity || strings.Contains(refused.body, "draft=") || refusedLink == nil || !strings.Contains(html.UnescapeString(refusedLink[1]), "matter_id=") || strings.Contains(refusedLink[1], "not-money") || strings.Contains(refusedLink[1], "total=") {
		t.Fatalf("invalid plan stored a draft: %d %s", refused.code, refusedLink)
	}
	over := planPageForms(t, f.staff.must(http.StatusOK, "GET", screens[0].path, nil).body, "/billing/plans/new")[0]
	over.Set("total", "300.00")
	over.Set("down_payment", "500.00")
	over.Set("installment_count", "2")
	over.Set("first_on", planDay(3))
	if failed := planSubmit(f.staff, "/billing/plans/new", over); failed.code == http.StatusOK || strings.Contains(failed.body, "draft=") {
		t.Fatalf("failed preview stored a draft: %d", failed.code)
	}
	f.staff.must(http.StatusOK, "POST", "/api/v1/me/layout/panels/schedule/hide?page="+billing.LayoutPlanEdit, nil)
	editCustom := f.staff.must(http.StatusOK, "GET", html.UnescapeString(editHref[1]), nil).body
	if strings.Contains(editCustom, `data-panel="schedule"`) || !strings.Contains(editCustom, `id="plan-send-schedule"`) || !strings.Contains(editCustom, "The down payment of") || !strings.Contains(editCustom, `id="plan-send-form"`) {
		t.Fatal("hiding Schedule hid the preview Send needs")
	}
	editMoved := f.staff.do("POST", "/pages/"+billing.LayoutPlanEdit+"/panels/send/side", url.Values{"csrf": {f.staff.csrf}, "back": {html.UnescapeString(planBackField(t, editCustom))}})
	if editMoved.code != http.StatusSeeOther {
		t.Fatalf("edit panel move %d %s", editMoved.code, editMoved.body)
	}
	planReturnIsDraft(t, "edit panel redirect", editMoved.loc)
	if again := f.staff.must(http.StatusOK, "GET", editMoved.loc, nil).body; !strings.Contains(again, `id="plan-send-schedule"`) || !strings.Contains(again, "The down payment of") {
		t.Fatal("the edit panel redirect dropped the schedule")
	}

	// Hiding the plan and the authorization wording still leaves both next to the
	// phone enrollment submit button.
	phone := screens[3]
	var phoneLayout struct {
		Widgets []map[string]any `json:"widgets"`
	}
	if err := json.Unmarshal([]byte(f.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page="+phone.page, nil).body), &phoneLayout); err != nil {
		t.Fatal(err)
	}
	for _, w := range phoneLayout.Widgets {
		if w["widget_id"] == "plan" || w["widget_id"] == "authorization" {
			w["hidden"] = true
		}
	}
	f.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout?page="+phone.page, map[string]any{"widgets": phoneLayout.Widgets})
	enroll := f.staff.must(http.StatusOK, "GET", phone.path, nil).body
	if strings.Contains(enroll, `data-panel="plan"`) || strings.Contains(enroll, `data-panel="authorization"`) || !strings.Contains(enroll, `id="plan-pay-terms"`) || !strings.Contains(enroll, "Read this to the client") || !strings.Contains(enroll, `id="plan-form"`) || !strings.Contains(enroll, "Second v. Sample") {
		t.Fatal("phone enrollment can be submitted without the wording or the terms")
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
	pages := layoutPages(t, f.staff)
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

// planReturnIsDraft requires a layout return address to carry only an opaque draft id.
// The note, the amounts, and the record ids stay in the draft.
func draftQuery(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(html.UnescapeString(raw))
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("draft")
}

func planReturnIsDraft(t *testing.T, label, raw string) {
	t.Helper()
	raw = html.UnescapeString(raw)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if u.Query().Get("draft") == "" {
		t.Fatalf("%s has no draft id: %s", label, raw)
	}
	for _, k := range []string{"matter_id", "payer_contact_id", "total", "down_payment", "installment_count", "interval", "first_on", "destination", "note", "invoice_ids", "preview"} {
		if _, ok := u.Query()[k]; ok {
			t.Fatalf("%s carries %s: %s", label, k, raw)
		}
	}
	if strings.Contains(raw, "Synthetic private note") || strings.Contains(raw, "300.00") {
		t.Fatalf("%s still carries draft contents: %s", label, raw)
	}
}

// planBackField is a layout form's return address on a plan page.
func planBackField(t *testing.T, body string) string {
	t.Helper()
	for _, m := range regexp.MustCompile(`name="back" value="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		if strings.Contains(m[1], "draft=") {
			return m[1]
		}
	}
	t.Fatal("no draft back field")
	return ""
}
