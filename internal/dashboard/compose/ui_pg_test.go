package compose

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func widgets(ws ...dashboard.LayoutWidget) []dashboard.LayoutWidget { return ws }

// TestUIHomeLayouts is AC-010 on the running core: layouts save per user on Postgres; a
// named default restores exactly after a reset and is offered first; the admin's role
// default stays offered; the 11th saved layout is refused and nothing is written.
func TestUIHomeLayouts(t *testing.T) {
	e := newEnv(t)
	role := widgets(dashboard.LayoutWidget{WidgetID: "upcoming-deadlines", X: 0, Y: 0, W: 6, H: 4}, dashboard.LayoutWidget{WidgetID: "trust-alerts", X: 6, Y: 0, W: 6, H: 3})
	if r := e.atty.do("PUT", "/api/v1/role-layouts/attorney", map[string]any{"role": "attorney", "widgets": role}); r.code != http.StatusForbidden {
		t.Fatalf("attorney set a role layout: %d %s", r.code, r.body)
	}
	e.admin.must(http.StatusOK, "PUT", "/api/v1/role-layouts/attorney", map[string]any{"role": "attorney", "widgets": role})
	cur := e.atty.must(http.StatusOK, "GET", "/api/v1/me/layout", nil)
	if fmt.Sprint(cur.json["widgets"]) != fmt.Sprint(toJSON(t, role)) {
		t.Fatalf("attorney does not start from the role default: %s", cur.body)
	}
	mine := widgets(dashboard.LayoutWidget{WidgetID: "my-time", X: 0, Y: 0, W: 4, H: 3},
		dashboard.LayoutWidget{WidgetID: "upcoming-deadlines", X: 4, Y: 0, W: 8, H: 5, Filters: map[string]string{"from_date": "2026-11-01", "to_date": "2026-11-30"}},
		dashboard.LayoutWidget{WidgetID: "pending-conflict-checks", X: 0, Y: 5, W: 12, H: 2})
	e.atty.must(http.StatusOK, "PUT", "/api/v1/me/layout", map[string]any{"widgets": mine})
	// Save as through the home screen form, marked default.
	raw, _ := json.Marshal(mine)
	e.atty.form("/home/layouts", url.Values{"name": {"Trial prep"}, "widgets": {string(raw)}, "default": {"on"}})
	saved := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layouts", nil))
	if len(saved) != 1 || saved[0]["name"] != "Trial prep" || saved[0]["default"] != true {
		t.Fatalf("saved layouts: %v", saved)
	}
	// The layout belongs to the attorney only.
	if n := len(items(t, e.staff.must(http.StatusOK, "GET", "/api/v1/me/layouts", nil))); n != 0 {
		t.Fatalf("staff sees %d of the attorney's layouts", n)
	}
	e.atty.must(http.StatusCreated, "POST", "/api/v1/me/layouts", map[string]any{"name": "Billing day", "widgets": widgets(dashboard.LayoutWidget{WidgetID: "unbilled", X: 0, Y: 0, W: 12, H: 3})})
	// Change the working layout, then reset.
	e.atty.must(http.StatusOK, "PUT", "/api/v1/me/layout", map[string]any{"widgets": widgets(dashboard.LayoutWidget{WidgetID: "running-timer", X: 2, Y: 1, W: 3, H: 2})})
	opts := items(t, e.atty.must(http.StatusOK, "GET", "/api/v1/me/layout-reset-options", nil))
	if len(opts) != 3 || opts[0]["name"] != "Trial prep" || opts[1]["name"] != "Billing day" || opts[2]["id"] != string(dashboard.RoleOptionID) {
		t.Fatalf("reset options: %v", opts)
	}
	home := e.atty.must(http.StatusOK, "GET", "/", nil)
	first := strings.Index(home.body, "Trial prep (your default)")
	if first < 0 || first > strings.Index(home.body, "Role default (Attorney)") {
		t.Fatalf("the home screen's Reset does not offer the default first")
	}
	e.atty.form("/home/reset", url.Values{"layout_id": {opts[0]["id"].(string)}})
	cur = e.atty.must(http.StatusOK, "GET", "/api/v1/me/layout", nil)
	if fmt.Sprint(cur.json["widgets"]) != fmt.Sprint(toJSON(t, mine)) {
		t.Fatalf("restore is not exact:\n got %v\nwant %v", cur.json["widgets"], toJSON(t, mine))
	}
	// The role default stays available and restores too.
	e.atty.must(http.StatusOK, "POST", "/api/v1/me/layouts/"+string(dashboard.RoleOptionID)+"/apply", nil)
	if cur = e.atty.must(http.StatusOK, "GET", "/api/v1/me/layout", nil); fmt.Sprint(cur.json["widgets"]) != fmt.Sprint(toJSON(t, role)) {
		t.Fatalf("role default: %s", cur.body)
	}
	for i := 3; i <= 10; i++ {
		e.atty.must(http.StatusCreated, "POST", "/api/v1/me/layouts", map[string]any{"name": fmt.Sprintf("Layout %d", i), "widgets": mine})
	}
	r := e.atty.do("POST", "/api/v1/me/layouts", map[string]any{"name": "Eleventh", "widgets": mine})
	if r.code != http.StatusConflict || str(t, r.json, "code") != dashboard.CodeLayoutLimit {
		t.Fatalf("11th layout: %d %s", r.code, r.body)
	}
	var n int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM home_layouts WHERE user_id = $1`, e.atty.id).Scan(&n); err != nil || n != 10 {
		t.Fatalf("refused save wrote a row: %d %v", n, err)
	}
	// The form path is refused the same way and says why.
	if loc := e.atty.form("/home/layouts", url.Values{"name": {"Eleventh"}}).loc; !strings.Contains(loc, "error=") {
		t.Fatalf("form save over the cap: %s", loc)
	}
	// Rename, overwrite and delete work on the saved rows.
	id := saved[0]["id"].(string)
	e.atty.must(http.StatusOK, "PATCH", "/api/v1/me/layouts/"+id, map[string]any{"name": "Trial prep (Nov)"})
	e.atty.must(http.StatusNoContent, "DELETE", "/api/v1/me/layouts/"+id, nil)
	if r := e.atty.do("GET", "/api/v1/me/layouts/"+id, nil); r.code != http.StatusNotFound {
		t.Fatalf("deleted layout still readable: %d", r.code)
	}
	// A client principal never reaches the home screen API.
}

func toJSON(t *testing.T, v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

var hrefRe = regexp.MustCompile(`href="([^"]+)"`)

// TestUIWidgetClickThrough is AC-011: the upcoming deadlines widget's title opens the
// deadlines page with the same date range and a row opens that deadline; a staff user's
// clicks never reach a walled matter; a module widget opens the tab its manifest names;
// a manifest widget without a click-through target is refused.
func TestUIWidgetClickThrough(t *testing.T) {
	e := newEnv(t)
	open, _, _ := e.matter("Estate of Harlow", nil)
	walled, _, _ := e.matter("Walled Estate of Quist", nil)
	e.wall(walled, e.atty.id, e.admin.id)
	due := time.Now().AddDate(0, 0, 3).Format("2006-01-02")
	d1 := str(t, e.atty.must(http.StatusCreated, "POST", "/api/v1/deadlines", map[string]any{"matter_id": open, "title": "Inventory due", "due_on": due, "responsible_user_id": e.staff.id}).json, "id")
	d2 := str(t, e.atty.must(http.StatusCreated, "POST", "/api/v1/deadlines", map[string]any{"matter_id": walled, "title": "Quist accounting due", "due_on": due, "responsible_user_id": e.atty.id}).json, "id")
	from, to := time.Now().Format("2006-01-02"), time.Now().AddDate(0, 0, 10).Format("2006-01-02")
	e.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout", map[string]any{"widgets": widgets(dashboard.LayoutWidget{WidgetID: "upcoming-deadlines", X: 0, Y: 0, W: 6, H: 4, Filters: map[string]string{"from_date": from, "to_date": to}})})
	home := e.staff.must(http.StatusOK, "GET", "/", nil)
	if strings.Contains(home.body, "Quist") {
		t.Fatal("staff home screen shows the walled matter's deadline")
	}
	var title, row string
	for _, m := range hrefRe.FindAllStringSubmatch(home.body, -1) {
		h := strings.ReplaceAll(m[1], "&amp;", "&")
		if strings.HasPrefix(h, "/calendar/deadlines?") {
			title = h
		}
		if h == "/calendar/deadlines/"+d1 {
			row = h
		}
	}
	if title == "" || row == "" {
		t.Fatalf("home screen widget links: title %q row %q", title, row)
	}
	u, _ := url.Parse(title)
	if u.Query().Get("from_date") != from || u.Query().Get("to_date") != to {
		t.Fatalf("title click lost the date range: %s", title)
	}
	page := e.staff.must(http.StatusOK, "GET", title, nil)
	if !strings.Contains(page.body, "Inventory due") || strings.Contains(page.body, "Quist") {
		t.Fatalf("deadlines page from the widget: walled shown or own missing")
	}
	if r := e.staff.must(http.StatusOK, "GET", row, nil); !strings.Contains(r.body, "Inventory due") {
		t.Fatal("row click does not open the deadline")
	}
	if r := e.staff.do("GET", "/calendar/deadlines/"+d2, nil); r.code != http.StatusNotFound {
		t.Fatalf("staff opened the walled deadline: %d", r.code)
	}
	api := e.staff.must(http.StatusOK, "GET", "/api/v1/widgets/upcoming-deadlines?from_date="+from+"&to_date="+to, nil)
	if strings.Contains(api.body, d2) || !strings.Contains(api.body, d1) || str(t, api.json, "target", "path") != "/calendar/deadlines" {
		t.Fatalf("widget API: %s", api.body)
	}
	// Inside the wall, the attorney sees both.
	if w := e.atty.must(http.StatusOK, "GET", "/api/v1/widgets/upcoming-deadlines?from_date="+from+"&to_date="+to, nil); !strings.Contains(w.body, d2) {
		t.Fatalf("attorney inside the wall lacks the deadline: %s", w.body)
	}
	// My time counts the viewer's own entries for the firm-local day and week.
	e.staff.must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{"matter_id": open, "worked_on": firmToday(), "increments": 5,
		"description": "Inventory review", "activity_type_id": e.activityID, "billable": true, "rate_cents": 200_00})
	e.atty.must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{"matter_id": open, "worked_on": firmToday(), "increments": 20,
		"description": "Not staff's", "activity_type_id": e.activityID, "billable": true, "rate_cents": 200_00})
	mt := e.staff.must(http.StatusOK, "GET", "/api/v1/widgets/my-time", nil)
	if !strings.Contains(mt.body, "Today: 0.5 h") || !strings.Contains(mt.body, "1 entries since") || str(t, mt.json, "target", "path") != "/billing/time" {
		t.Fatalf("my time widget: %s", mt.body)
	}
	// Other core widgets on the home screen keep walls too.
	e.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout", map[string]any{"widgets": widgets(
		dashboard.LayoutWidget{WidgetID: "my-open-matters", X: 0, Y: 0, W: 6, H: 4}, dashboard.LayoutWidget{WidgetID: "pending-conflict-checks", X: 6, Y: 0, W: 6, H: 4},
		dashboard.LayoutWidget{WidgetID: "recent-activity", X: 0, Y: 4, W: 6, H: 4}, dashboard.LayoutWidget{WidgetID: "unbilled", X: 6, Y: 4, W: 6, H: 4})})
	if home := e.staff.must(http.StatusOK, "GET", "/", nil); strings.Contains(home.body, "Quist") || !strings.Contains(home.body, "Harlow") {
		t.Fatal("staff home screen widgets leak or miss matters")
	}
	// Module widget: the manifest names the tab; a target-less one is refused at install.
	cat := e.ui.Dashboard.Catalog()
	if err := cat.AddModule("matter-clock", []dashboard.ManifestWidget{{ID: "today", Title: "Matter clock"}}, nil); err == nil {
		t.Fatal("a widget with no click-through target installed")
	}
	if err := cat.AddModule("matter-clock", []dashboard.ManifestWidget{{ID: "today", Title: "Matter clock", Target: "/modules/matter-clock/tab"}},
		func(string) dashboard.Source {
			return func(ctx context.Context, p domain.Principal, f map[string]string) (dashboard.Widget, error) {
				q := map[string]string{}
				if f["matter_id"] != "" {
					q["matter_id"] = f["matter_id"]
				}
				return dashboard.Widget{Title: "Matter clock", Target: dashboard.Target{Path: "/modules/matter-clock/tab", Query: q}}, nil
			}
		}); err != nil {
		t.Fatal(err)
	}
	e.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout", map[string]any{"widgets": widgets(dashboard.LayoutWidget{WidgetID: "matter-clock.today", X: 0, Y: 0, W: 4, H: 3, Filters: map[string]string{"matter_id": open}})})
	w := e.staff.must(http.StatusOK, "GET", "/api/v1/widgets/matter-clock.today?matter_id="+open, nil)
	if str(t, w.json, "target", "path") != "/modules/matter-clock/tab" {
		t.Fatalf("module widget target: %s", w.body)
	}
	if home := e.staff.must(http.StatusOK, "GET", "/", nil); !strings.Contains(home.body, `href="/modules/matter-clock/tab?matter_id=`+open+`"`) {
		t.Fatal("module widget title does not open its tab with the widget's filter")
	}
	// Editing mode marks the grid so the script blocks clicks.
	if home := e.staff.must(http.StatusOK, "GET", "/?edit=1", nil); !strings.Contains(home.body, `data-editing="true"`) {
		t.Fatal("edit mode not marked")
	}
}

// TestUISidebar is AC-019: the sidebar shows only what the role and the installed
// modules allow, with live counts; a collapsed subgroup and the collapsed sidebar stay
// collapsed for that user on another computer (a second session).
func TestUISidebar(t *testing.T) {
	e := newEnv(t)
	e.matter("Estate of Harlow", nil)
	walled, _, _ := e.matter("Walled Estate of Quist", nil)
	e.wall(walled, e.atty.id)
	nav := func(c *client) resp { return c.must(http.StatusOK, "GET", "/api/v1/nav/context", nil) }
	entries := func(r resp) string {
		var ids []string
		for _, v := range r.json["entries"].([]any) {
			ids = append(ids, v.(map[string]any)["id"].(string))
		}
		return "," + strings.Join(ids, ",") + ","
	}
	a, s, acct := nav(e.admin), nav(e.staff), nav(e.acct)
	if !strings.Contains(entries(a), ",admin,") || a.json["is_admin"] != true {
		t.Fatalf("admin nav: %s", a.body)
	}
	if strings.Contains(entries(s), ",admin,") {
		t.Fatal("staff sees Administrative")
	}
	for _, hidden := range []string{"matters", "notes", "contacts", "activity", "admin"} {
		if strings.Contains(entries(acct), ","+hidden+",") {
			t.Fatalf("accountant sees %s: %s", hidden, entries(acct))
		}
	}
	if !strings.Contains(entries(acct), ",invoices,") {
		t.Fatal("accountant lacks Invoices")
	}
	// Live counts: staff outside the wall counts one active matter; the attorney inside,
	// and the admin outside (no wall keeps out a signed-in admin), count two.
	if c := s.json["badges"].(map[string]any)["matters"]; c != float64(1) {
		t.Fatalf("staff outside the wall counts %v", c)
	}
	if c := a.json["badges"].(map[string]any)["matters"]; c != float64(2) {
		t.Fatalf("admin outside the wall counts %v", c)
	}
	if c := nav(e.atty).json["badges"].(map[string]any)["matters"]; c != float64(2) {
		t.Fatalf("attorney inside the wall counts %v", c)
	}
	m3, _, _ := e.matter("Estate of Moreno", nil)
	if c := nav(e.staff).json["badges"].(map[string]any)["matters"]; c != float64(2) {
		t.Fatalf("count is not live: %v", c)
	}
	e.invoice(m3)
	e.atty.must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{"matter_id": m3, "worked_on": time.Now().UTC().Format("2006-01-02"), "increments": 2, "description": "More", "activity_type_id": e.activityID, "billable": true, "rate_cents": 100_00})
	e.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": m3})
	// An approved invoice stays a draft until it is sent, so both count.
	if c := nav(e.staff).json["badges"].(map[string]any)["invoices_draft"]; c != float64(2) {
		t.Fatalf("draft invoice count: %v", c)
	}
	// The rendered sidebar matches: no Administrative link for staff.
	if page := e.staff.must(http.StatusOK, "GET", "/", nil); strings.Contains(page.body, `href="/admin"`) || !strings.Contains(page.body, "Trust Ledger") {
		t.Fatal("staff sidebar HTML")
	}
	if page := e.acct.must(http.StatusOK, "GET", "/", nil); strings.Contains(page.body, `href="/practice/notes"`) || strings.Contains(page.body, ">Communications<") {
		t.Fatal("accountant sidebar shows Notes or an empty section")
	}
	// The sidebar hides links only: the route still refuses.
	if r := e.staff.do("GET", "/admin", nil); r.code != http.StatusForbidden {
		t.Fatalf("staff opened /admin: %d", r.code)
	}
	// A module entry shows once registered, with its count, and goes when removed.
	if err := e.ui.Dashboard.AddModuleNav("messages", []dashboard.ModuleNavEntry{{ID: "inbox", Section: dashboard.SectionCommunications, Label: "Messages", Icon: "note", Path: "/modules/messages", Order: 5}},
		func(context.Context, domain.Principal, string) (int, bool, error) { return 3, true, nil }); err != nil {
		t.Fatal(err)
	}
	if s := nav(e.staff); !strings.Contains(entries(s), ",messages.inbox,") || s.json["badges"].(map[string]any)["module:inbox"] != float64(3) {
		t.Fatalf("module entry: %s", s.body)
	}
	e.ui.Dashboard.RemoveModuleNav("messages")
	if strings.Contains(entries(nav(e.staff)), "messages.inbox") {
		t.Fatal("removed module entry shows")
	}
	// Collapse on one computer, open on another.
	e.staff.must(http.StatusOK, "PUT", "/api/v1/me/sidebar", map[string]any{"collapsed": true, "subgroups": []map[string]any{{"id": "money.trust", "collapsed": true}}})
	other := e.signIn("Sam Staff", "sam@firm.example")
	st := nav(other)
	if st.json["sidebar_collapsed"] != true || !strings.Contains(st.body, `"id":"money.trust","collapsed":true`) {
		t.Fatalf("second session: %s", st.body)
	}
	page := other.must(http.StatusOK, "GET", "/", nil)
	if !strings.Contains(page.body, `class="shell sidebar-collapsed"`) || !strings.Contains(page.body, `data-subgroup="money.trust">`) {
		t.Fatal("second computer's page is not collapsed")
	}
	// The no-script toggle form opens it again; the attorney's state is untouched.
	other.form("/ui/sidebar", url.Values{"subgroup": {"money.trust"}, "collapsed": {"false"}, "back": {"/"}})
	if b := nav(e.staff).body; strings.Contains(b, `"collapsed":true}`) && strings.Contains(b, "money.trust\",\"collapsed\":true") {
		t.Fatalf("toggle not saved: %s", b)
	}
	if nav(e.atty).json["sidebar_collapsed"] == true {
		t.Fatal("another user's sidebar collapsed")
	}
	// Writes need the CSRF token.
	if r := e.staff.do("PUT", "/api/v1/me/sidebar", map[string]any{"collapsed": false, "subgroups": []any{}}, "X-CSRF-Token", "wrong"); r.code != http.StatusForbidden {
		t.Fatalf("sidebar write without csrf: %d", r.code)
	}
}

// TestUISearch is AC-020 through the header box: a matter by number, a person by phone
// and an invoice by number in each scope and in All; nothing from a walled matter for a
// user outside the wall.
func TestUISearch(t *testing.T) {
	e := newEnv(t)
	m, number, clientID := e.matter("Estate of Harlow", nil)
	e.admin.must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{"contact_id": clientID, "label": "mobile", "phone": "+13125550187", "e164": "+13125550187", "primary": true})
	_, invNumber := e.invoice(m)
	walled, wNumber, wClient := e.matter("Walled Estate of Quist", nil)
	e.admin.must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{"contact_id": wClient, "label": "mobile", "phone": "+13125550999", "e164": "+13125550999", "primary": true})
	_, wInv := e.invoice(walled)
	e.wall(walled, e.atty.id)
	search := func(c *client, q, scope string) string {
		return c.must(http.StatusOK, "GET", "/ui/search?q="+url.QueryEscape(q)+"&scope="+scope, nil).body
	}
	for _, tc := range []struct{ q, scope, want string }{
		{number, "matters", "Estate of Harlow"}, {number, "all", "Estate of Harlow"},
		{"5550187", "people", "Client Harlow"}, {"5550187", "all", "Client Harlow"},
		{invNumber, "invoices", invNumber}, {invNumber, "all", invNumber},
	} {
		if body := search(e.staff, tc.q, tc.scope); !strings.Contains(body, tc.want) {
			t.Fatalf("%s in %s: %s", tc.q, tc.scope, body)
		}
	}
	for _, tc := range []struct{ q, scope string }{{wNumber, "matters"}, {wNumber, "all"}, {"5550999", "people"}, {"5550999", "all"}, {wInv, "invoices"}, {wInv, "all"}, {"Quist", "all"}} {
		body := search(e.staff, tc.q, tc.scope)
		if strings.Contains(body, `role="option"`) || strings.Contains(body, walled) || !strings.Contains(body, "No matches for") {
			t.Fatalf("staff outside the wall found %q in %s: %s", tc.q, tc.scope, body)
		}
		if body := search(e.atty, tc.q, tc.scope); !strings.Contains(body, "Quist") && !strings.Contains(body, wInv) {
			t.Fatalf("attorney inside the wall cannot find %q in %s: %s", tc.q, tc.scope, body)
		}
	}
	if body := search(e.staff, "x", "all"); !strings.Contains(body, "Type at least 2 characters") {
		t.Fatalf("short query: %s", body)
	}
	if r := e.staff.do("GET", "/ui/search?q=Harlow&scope=bogus", nil); r.code != http.StatusBadRequest {
		t.Fatalf("unknown scope: %d", r.code)
	}
	// The full page and the shell's box carry the setting-driven delay and placeholder.
	page := e.staff.must(http.StatusOK, "GET", "/search?q="+url.QueryEscape(number)+"&scope=matters", nil)
	if !strings.Contains(page.body, "Estate of Harlow") || !strings.Contains(page.body, `delay:180ms`) || !strings.Contains(page.body, "Search matters, people, invoices, files (Ctrl-K)") {
		t.Fatal("search page or header box")
	}
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/search.delay", map[string]any{"value": "250ms"})
	if page := e.staff.must(http.StatusOK, "GET", "/", nil); !strings.Contains(page.body, `delay:250ms`) {
		t.Fatal("search delay setting not live")
	}
}

// TestUINotifications is AC-021 in the shell: a new trust flag raises the responsible
// attorney's bell count on every screen; Mark all read clears it for that user only.
func TestUINotifications(t *testing.T) {
	e := newEnv(t)
	m, _, clientID := e.matter("Estate of Brandt", nil)
	bell := func(c *client) int {
		page := c.must(http.StatusOK, "GET", "/", nil)
		mm := regexp.MustCompile(`data-unread="(\d+)"`).FindStringSubmatch(page.body)
		if mm == nil {
			return 0
		}
		var n int
		fmt.Sscan(mm[1], &n)
		return n
	}
	if n := bell(e.atty); n != 0 {
		t.Fatalf("attorney starts with %d", n)
	}
	post := func(typ string, cents int64) {
		body := map[string]any{"trust_account_id": e.account, "client_id": clientID, "matter_id": m,
			"entry_type": typ, "amount_cents": cents, "method": "check", "description": "synthetic " + typ}
		if typ == "withdrawal" || typ == "refund" {
			body["check_number"] = "1001" // batch 3 TRC-01
		}
		e.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger", body)
	}
	post("deposit", 50_00)
	post("withdrawal", 80_00)
	if n := bell(e.atty); n != 1 {
		t.Fatalf("bell after a flag: %d", n)
	}
	if n := bell(e.staff); n != 0 {
		t.Fatalf("staff bell: %d", n)
	}
	adminBefore := bell(e.admin)
	panel := e.atty.must(http.StatusOK, "GET", "/ui/notifications", nil)
	if !strings.Contains(panel.body, "Mark all read") || !strings.Contains(panel.body, `class="unread"`) {
		t.Fatalf("bell panel: %s", panel.body)
	}
	// Opening one marks it read and goes to its item.
	id := regexp.MustCompile(`/notifications/([0-9a-f-]+)/open`).FindStringSubmatch(panel.body)[1]
	if loc := e.atty.form("/notifications/"+id+"/open", nil).loc; !strings.HasPrefix(loc, "/trust/") {
		t.Fatalf("notification opens %s", loc)
	}
	if n := bell(e.atty); n != 0 {
		t.Fatalf("open did not mark read: %d", n)
	}
	post("withdrawal", 5_00)
	post("withdrawal", 5_00)
	if n := bell(e.atty); n != 2 {
		t.Fatalf("bell after two more flags: %d", n)
	}
	// Another user cannot open the attorney's notification.
	if r := e.staff.do("POST", "/notifications/"+id+"/open", url.Values{"csrf": {e.staff.csrf}}); r.code != http.StatusSeeOther || !strings.Contains(r.loc, "error=") {
		t.Fatalf("staff opened the attorney's notification: %d %s", r.code, r.loc)
	}
	// Mark all read without the CSRF token is refused and changes nothing.
	if r := e.atty.do("POST", "/notifications/read-all", url.Values{"back": {"/"}}); r.code != http.StatusForbidden {
		t.Fatalf("read-all without csrf: %d", r.code)
	}
	e.atty.form("/notifications/read-all", url.Values{"back": {"/"}})
	if n := bell(e.atty); n != 0 {
		t.Fatalf("bell after Mark all read: %d", n)
	}
	if n := bell(e.admin); n != adminBefore+2 {
		t.Fatalf("attorney's Mark all read changed the admin's count: %d (was %d)", n, adminBefore)
	}
}

// TestUIHelp is AC-022 and the /help half of AC-032: /help shows the user guide in HTML
// and PDF for the running version and the firm's sections; an admin adds a help item
// from the dashboard; a client user gets 404 on /help/guide; every role's tutorial opens.
func TestUIHelp(t *testing.T) {
	e := newEnv(t)
	page := e.staff.must(http.StatusOK, "GET", "/help", nil)
	for _, want := range []string{`href="/help/guide" target="_blank"`, `href="/help/guide.pdf"`, "Getting started as an admin", "Getting started as an attorney", "Getting started as staff", "Getting started as an accountant"} {
		if !strings.Contains(page.body, want) {
			t.Fatalf("/help lacks %s", want)
		}
	}
	for _, id := range []string{"tutorial-admin", "tutorial-attorney", "tutorial-staff", "tutorial-accountant"} {
		if r := e.staff.must(http.StatusOK, "GET", "/help/topics/"+id, nil); !strings.Contains(r.body, "Sign in") && !strings.Contains(r.body, "sign in") {
			t.Fatalf("tutorial %s: %.300s", id, r.body)
		}
	}
	guide := e.staff.must(http.StatusOK, "GET", "/help/guide", nil)
	if !strings.Contains(guide.body, "Version dev") || !strings.Contains(guide.body, `id="admin-time_billing"`) || !strings.Contains(guide.ctype, "text/html") {
		t.Fatalf("guide HTML: %.400s", guide.body)
	}
	pdf := e.acct.must(http.StatusOK, "GET", "/help/guide.pdf", nil)
	if !strings.HasPrefix(pdf.body, "%PDF-") || pdf.ctype != "application/pdf" {
		t.Fatalf("guide PDF: %s", pdf.ctype)
	}
	// The admin adds a section and an item from the admin dashboard.
	e.admin.form("/admin/help/sections", url.Values{"title": {"Firm procedures"}})
	if page := e.staff.must(http.StatusOK, "GET", "/help", nil); !strings.Contains(page.body, "Firm procedures") || !strings.Contains(page.body, "No items in this section yet.") {
		t.Fatal("empty section text")
	}
	secs := items(t, e.staff.must(http.StatusOK, "GET", "/api/v1/help/sections", nil))
	sec := secs[0]["id"].(string)
	if loc := e.staff.do("POST", "/admin/help/items", url.Values{"csrf": {e.staff.csrf}, "section_id": {sec}, "title": {"x"}, "kind": {"text"}, "body": {"y"}}).loc; !strings.Contains(loc, "error=") {
		t.Fatalf("staff added a help item: %s", loc)
	}
	e.admin.form("/admin/help/items", url.Values{"section_id": {sec}, "title": {"Opening a new file"}, "kind": {"text"}, "body": {"Run the **conflict check** before the engagement letter."}})
	page = e.staff.must(http.StatusOK, "GET", "/help", nil)
	if !strings.Contains(page.body, "Opening a new file") || !strings.Contains(page.body, "<strong>conflict check</strong>") {
		t.Fatal("added item missing from /help")
	}
	if n := len(items(t, e.staff.must(http.StatusOK, "GET", "/api/v1/help/items?section_id="+sec, nil))); n != 1 {
		t.Fatalf("items API: %d", n)
	}
	// A client user gets 404 on the guide and the help center.
	// users.contact_id references the section 5 contacts table, while
	// practice keeps contacts in practice_records, so a client user is created unlinked here.
	e.createUser("Cora Client", "cora@client.example", "", domain.RoleClient)
	cl := e.signIn("Cora Client", "cora@client.example")
	for _, path := range []string{"/help/guide", "/help/guide.pdf", "/help", "/api/v1/help/guide", "/api/v1/help/sections", "/help/topics/home"} {
		if r := cl.do("GET", path, nil); r.code != http.StatusNotFound {
			t.Fatalf("client %s: %d", path, r.code)
		}
	}
	// Signed out, the guide sends the browser to sign in; the API answers 401.
	anon := newClient(t, e.srv.URL)
	if r := anon.do("GET", "/help/guide", nil); r.code != http.StatusSeeOther || r.loc != "/login" {
		t.Fatalf("anonymous guide: %d %s", r.code, r.loc)
	}
	if r := anon.do("GET", "/api/v1/help/guide", nil); r.code != http.StatusUnauthorized {
		t.Fatalf("anonymous guide API: %d", r.code)
	}
	// Every shell screen carries a ? icon to its topic; admin tabs open their own topic.
	for path, topic := range map[string]string{"/": "/help/topics/home", "/me/settings": "/help/topics/my-settings", "/notifications": "/help/topics/notifications",
		"/help": "/help/topics/help-center", "/search": "/help/topics/search"} {
		if r := e.staff.must(http.StatusOK, "GET", path, nil); !strings.Contains(r.body, `class="help-q" href="`+topic+`"`) {
			t.Fatalf("%s has no ? to %s", path, topic)
		}
	}
	if r := e.admin.must(http.StatusOK, "GET", "/admin?tab=time_billing", nil); !strings.Contains(r.body, `class="help-q" href="/help/topics/admin-time_billing"`) {
		t.Fatal("admin tab ? icon")
	}
	if r := e.staff.must(http.StatusOK, "GET", "/api/v1/help/topics?q=time+increment", nil); items(t, r)[0]["id"] != "admin-time_billing" {
		t.Fatalf("topic search: %s", r.body)
	}
}

// TestUIAppearanceAndLLMs is the ui half of AC-028: an Appearance change shows on the
// next page load with no restart and is audited; /llms.txt loads without sign-in and
// holds no firm records.
func TestUIAppearanceAndLLMs(t *testing.T) {
	e := newEnv(t)
	css := func(c *client) string { return c.must(http.StatusOK, "GET", "/ui/appearance.css", nil).body }
	if !strings.Contains(css(e.staff), "--sidebar:#14213d") {
		t.Fatalf("default theme: %s", css(e.staff))
	}
	if loc := e.staff.do("POST", "/admin/appearance", url.Values{"csrf": {e.staff.csrf}, "preset": {"forest_cream"}}).loc; !strings.Contains(loc, "error=") {
		t.Fatalf("staff changed appearance: %s", loc)
	}
	e.admin.form("/admin/appearance", url.Values{"preset": {"charcoal_copper"}, "heading_font": {"Lora"}, "body_font": {"Inter"}, "text_size": {"lg"}, "mode": {"dark"}})
	got := css(e.staff)
	for _, want := range []string{"--sidebar:#2b2b2b", "--accent:#b87333", `--font-head:"Lora"`, "--text-size:18px", "--page:#15181d"} {
		if !strings.Contains(got, want) {
			t.Fatalf("next load lacks %s: %s", want, got)
		}
	}
	if page := e.staff.must(http.StatusOK, "GET", "/", nil); !strings.Contains(page.body, `data-mode="dark"`) {
		t.Fatal("page mode")
	}
	var n int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity = 'setting' AND field = 'appearance.preset' AND new_value = 'Charcoal and copper'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("appearance change not audited: %d %v", n, err)
	}
	// The contract API reads and writes the same settings.
	a := e.acct.must(http.StatusOK, "GET", "/api/v1/settings/appearance", nil)
	if a.json["preset"] != "charcoal_copper" || a.json["heading_font"] != "Lora" {
		t.Fatalf("appearance API: %s", a.body)
	}
	e.admin.must(http.StatusOK, "PUT", "/api/v1/settings/appearance", map[string]any{"preset": "maximum_contrast", "staff_sidebar": "", "staff_header": "", "staff_page": "", "staff_accent": "",
		"client_header": "#225588", "heading_font": "Atkinson Hyperlegible", "body_font": "Atkinson Hyperlegible", "text_size": "md", "mode": "light"})
	if got := css(e.staff); !strings.Contains(got, "--sidebar:#000000") || !strings.Contains(got, "--client-header:#225588") {
		t.Fatalf("PUT not live: %s", got)
	}
	// The user's own mode wins over the firm's.
	e.staff.must(http.StatusOK, "PATCH", "/api/v1/me/settings", map[string]any{"mode": "dark", "text_size": "sm"})
	if got := css(e.staff); !strings.Contains(got, "--page:#15181d") || !strings.Contains(got, "--text-size:14px") {
		t.Fatalf("my settings mode: %s", got)
	}
	if got := css(e.atty); strings.Contains(got, "--page:#15181d") {
		t.Fatal("one user's mode changed another's")
	}
	// llms.txt: public, no firm records.
	e.matter("Estate of Harlow", nil)
	e.admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Secret", "family_name": "Clientname"})
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/llms.firm_paragraph", map[string]any{"value": "We take probate matters in three counties."})
	anon := newClient(t, e.srv.URL)
	for _, path := range []string{"/llms.txt", "/api/v1/llms.txt"} {
		r := anon.must(http.StatusOK, "GET", path, nil)
		for _, want := range []string{"Synthetic Firm LLP", "/api/v1/openapi.json", "/mcp", "bearer token", "We take probate matters"} {
			if !strings.Contains(r.body, want) {
				t.Fatalf("%s lacks %s: %s", path, want, r.body)
			}
		}
		for _, leak := range []string{"Harlow", "Clientname", "avery@firm.example", "Ada Attorney", "IOLTA", "Probate"} {
			if strings.Contains(r.body, leak) {
				t.Fatalf("%s leaks %s", path, leak)
			}
		}
	}
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/llms.show_firm_name", map[string]any{"value": false})
	if r := anon.must(http.StatusOK, "GET", "/llms.txt", nil); strings.Contains(r.body, "Synthetic Firm LLP") {
		t.Fatal("hidden firm name shown")
	}
}

// TestUIAdminSettings is AC-029 through the admin page: every default the PRD names is a
// setting on its tab with that default; a change made there applies on the next request
// with no restart and logs the old and new values; Reset to default restores it.
func TestUIAdminSettings(t *testing.T) {
	e := newEnv(t)
	byTab := map[string]string{}
	pageFor := func(tab string) string {
		if _, ok := byTab[tab]; !ok {
			byTab[tab] = e.admin.must(http.StatusOK, "GET", "/admin?tab="+tab, nil).body
		}
		return byTab[tab]
	}
	checked := 0
	for _, d := range settings.Definitions() {
		if !d.PRD {
			continue
		}
		page := pageFor(d.Tab)
		rowOf := func(page string) string {
			row := between(page, `<article id="s-`+d.Key+`"`, "</article>")
			// Raw JSON settings show a plain summary in the main list; their default and
			// reset sit on the editable copy under Advanced.
			if settings.HasAdvancedJSON(d) {
				row = between(page, `<article id="s-`+d.Key+`-advanced"`, "</article>")
			}
			// Hidden CSRF tokens can contain a short raw default by chance.
			return regexp.MustCompile(`(<input[^>]*name="csrf"[^>]*value=")[^"]*(")`).ReplaceAllString(row, "${1}${2}")
		}
		row := rowOf(page)
		if row == "" {
			t.Errorf("PRD default %s is not on its tab %s", d.Key, d.Tab)
			continue
		}
		def := settings.DisplayPlain(d, d.Default)
		// A setting at its default offers no reset; a locked one shows its value as text.
		if v := fmt.Sprint(e.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+d.Key, nil).json["value"]); (v == d.Default || sameJSON(v, d.Default)) && strings.Contains(row, "Reset to default") {
			t.Errorf("%s offers Reset to default while it is at its default", d.Key)
		}
		if d.Locked {
			if !strings.Contains(html.UnescapeString(row), def) {
				t.Errorf("locked %s does not show its plain default %q on %s", d.Key, def, d.Tab)
			}
			continue
		}
		if d.Secret {
			continue
		}
		next, ok := altValue(d)
		if !ok {
			t.Errorf("no alternate test value for %s (%s)", d.Key, d.Kind)
			continue
		}
		e.admin.form("/admin/settings/"+d.Key, url.Values{"value": {next}, "tab": {d.Tab}, "kind": {d.Kind}})
		// Once changed, the field offers Reset to default and names the plain default.
		row = rowOf(e.admin.must(http.StatusOK, "GET", "/admin?tab="+d.Tab, nil).body)
		if !strings.Contains(row, "Reset to default") {
			t.Errorf("changed %s offers no Reset to default on %s", d.Key, d.Tab)
		}
		if !strings.Contains(html.UnescapeString(row), def) {
			t.Errorf("%s does not show its plain default %q on %s", d.Key, def, d.Tab)
		}
		if settings.PlainOf(d) == settings.PlainDuration || settings.PlainOf(d) == settings.PlainBytes {
			if strings.Contains(between(row, `class="setting-reset"`, "</div>"), d.Default) && d.Default != def {
				t.Errorf("%s still shows raw default %q", d.Key, d.Default)
			}
		}
		cur := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+d.Key, nil)
		if fmt.Sprint(cur.json["value"]) != next && !sameJSON(fmt.Sprint(cur.json["value"]), next) && !(d.Kind == settings.KindBool && fmt.Sprint(cur.json["value"]) == next) {
			t.Errorf("%s: set %q, next request reads %v", d.Key, next, cur.json["value"])
		}
		var n int
		if err := e.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity = 'setting' AND field = $1 AND new_value = $2`, d.Key, next).Scan(&n); err != nil || n == 0 {
			t.Errorf("%s change not audited with its new value: %v", d.Key, err)
		}
		e.admin.form("/admin/settings/"+d.Key+"/reset", url.Values{"tab": {d.Tab}})
		cur = e.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+d.Key, nil)
		if v := fmt.Sprint(cur.json["value"]); v != d.Default && !sameJSON(v, d.Default) && !(d.Kind == settings.KindBool && v == d.Default) {
			t.Errorf("%s: reset reads %v, default %q", d.Key, cur.json["value"], d.Default)
		}
		checked++
	}
	if checked < 50 {
		t.Fatalf("only %d PRD settings round-tripped", checked)
	}
	// One change shows its effect on a screen at once: the saved-layout cap.
	e.admin.form("/admin/settings/home.max_saved_layouts", url.Values{"value": {"1"}, "tab": {"home_screen"}})
	e.staff.must(http.StatusCreated, "POST", "/api/v1/me/layouts", map[string]any{"name": "Only", "widgets": []any{}})
	if r := e.staff.do("POST", "/api/v1/me/layouts", map[string]any{"name": "Second", "widgets": []any{}}); r.code != http.StatusConflict {
		t.Fatalf("cap of 1 not applied on the next request: %d", r.code)
	}
	// An invalid value is refused with its reason; a non-admin cannot write.
	if loc := e.admin.form("/admin/settings/billing.time_increment_minutes", url.Values{"value": {"7"}, "tab": {"time_billing"}}).loc; !strings.Contains(loc, "error=") {
		t.Fatalf("invalid increment accepted: %s", loc)
	} else if errText := queryParam(loc, "error"); !strings.Contains(errText, "Time increment") || strings.Contains(errText, "billing.time_increment_minutes") {
		t.Fatalf("invalid increment error names the key, not the label: %q", errText)
	}
	if loc := e.atty.do("POST", "/admin/settings/billing.time_increment_minutes", url.Values{"csrf": {e.atty.csrf}, "value": {"15"}}).loc; !strings.Contains(loc, "error=") {
		t.Fatalf("attorney changed a setting: %s", loc)
	}
	if r := e.atty.do("GET", "/admin?tab=security", nil); r.code != http.StatusForbidden {
		t.Fatalf("attorney opened the admin page: %d", r.code)
	}
	// Every tab renders, with its ? icon, and the System tab shows the seat count.
	for _, tab := range dashboard.AdminTabIDs() {
		r := e.admin.must(http.StatusOK, "GET", "/admin?tab="+tab, nil)
		if !strings.Contains(r.body, `class="help-q" href="/help/topics/admin-`+tab+`"`) {
			t.Fatalf("tab %s has no ? icon", tab)
		}
	}
	// Seats are active staff-app users (PRD 3); an active client-portal user is shown
	// separately and is not a seat (Codex P2 on 8383f19).
	e.createUser("Cora Client", "cora@client.example", "", domain.RoleClient)
	if r := e.admin.must(http.StatusOK, "GET", "/admin?tab=system", nil); !strings.Contains(r.body, "<strong>4</strong> active staff seats") || !strings.Contains(r.body, "1 active client-portal users, not counted as seats") || !strings.Contains(r.body, "home.max_saved_layouts") {
		t.Fatalf("system tab: seat count, portal-user count or audit rows missing")
	}
	// The secret SMTP password never shows.
	e.admin.form("/admin/settings/mail.smtp_password", url.Values{"value": {"synthetic-secret-value"}, "tab": {"notifications_mail"}})
	if r := e.admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil); strings.Contains(r.body, "synthetic-secret-value") {
		t.Fatal("secret shown on the admin page")
	}
}

// TestUIAdminSettingsLabels covers the desk-fix plain names: each row leads with the
// label, help, then muted key; the Name heading and visually hidden label use it; save
// and error notices name the setting by label; GET /api/v1/settings includes label.
func TestUIAdminSettingsLabels(t *testing.T) {
	e := newEnv(t)
	const key = "billing.time_increment_minutes"
	label := settings.LabelOf(key)
	page := e.admin.must(http.StatusOK, "GET", "/admin?tab=time_billing", nil).body
	if strings.Contains(page, "settings-table") || strings.Contains(page, "<th>Default</th>") {
		t.Fatalf("settings should be labeled fields, not a table")
	}
	row := between(page, `<article id="s-`+key+`"`, "</article>")
	if row == "" {
		t.Fatalf("row for %s missing", key)
	}
	labelAt := strings.Index(row, label)
	helpAt := strings.Index(row, `<p class="help-text">`)
	keyAt := strings.Index(row, `<p class="setting-key">`+key+`</p>`)
	if labelAt < 0 || helpAt < 0 || keyAt < 0 || !(labelAt < helpAt && helpAt < keyAt) {
		t.Fatalf("row order want label, help, muted key; got label=%d help=%d key=%d in %s", labelAt, helpAt, keyAt, row)
	}
	if !strings.Contains(row, `<details><summary>Advanced</summary><p class="setting-key">`+key+`</p></details>`) {
		t.Fatal("raw setting key must stay behind closed Advanced details")
	}
	if !strings.Contains(row, `<label class="setting-label" for="v-`+key+`">`+label+`</label>`) {
		t.Fatalf("field label is not %q: %s", label, row)
	}
	api := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+key, nil)
	if api.json["label"] != label || api.json["key"] != key {
		t.Fatalf("GET setting JSON: %s", api.body)
	}
	list := e.admin.must(http.StatusOK, "GET", "/api/v1/settings", nil)
	found := false
	for _, item := range items(t, list) {
		if item["key"] == key {
			found = true
			if item["label"] != label {
				t.Fatalf("listSettings label for %s: %v", key, item["label"])
			}
			break
		}
	}
	if !found {
		t.Fatalf("%s missing from listSettings", key)
	}
	save := e.admin.form("/admin/settings/"+key, url.Values{"value": {"15"}, "tab": {"time_billing"}, "kind": {"int"}})
	if notice := queryParam(save.loc, "notice"); !strings.Contains(notice, "Saved "+label+":") || strings.Contains(notice, key) {
		t.Fatalf("save notice: %q", notice)
	}
	bad := e.admin.form("/admin/settings/"+key, url.Values{"value": {"7"}, "tab": {"time_billing"}, "kind": {"int"}})
	if errText := queryParam(bad.loc, "error"); !strings.Contains(errText, label) || strings.Contains(errText, key) {
		t.Fatalf("error text: %q", errText)
	}
	// Special validations wrap a domain reason without the key; the UI keeps that hint.
	const patternKey = "doctender.naming_pattern"
	patternLabel := settings.LabelOf(patternKey)
	patternBad := e.admin.form("/admin/settings/"+patternKey, url.Values{"value": {"no-ext-token"}, "tab": {"doc_tender"}, "kind": {"string"}})
	if errText := queryParam(patternBad.loc, "error"); !strings.Contains(errText, patternLabel) || !strings.Contains(errText, "needs <ext>") || strings.Contains(errText, patternKey) {
		t.Fatalf("naming pattern error should keep the domain reason: %q", errText)
	}
	// API validation bodies still name the key (contract), while the page uses the label.
	if r := e.admin.do("PATCH", "/api/v1/settings/"+key, map[string]any{"value": 7}); r.code != http.StatusBadRequest || !strings.Contains(r.body, key) || strings.Contains(r.body, label) {
		t.Fatalf("API error should keep the key: %d %s", r.code, r.body)
	}
	reset := e.admin.form("/admin/settings/"+key+"/reset", url.Values{"tab": {"time_billing"}})
	if notice := queryParam(reset.loc, "notice"); !strings.Contains(notice, "Reset "+label+" to its default.") || strings.Contains(notice, key) {
		t.Fatalf("reset notice: %q", notice)
	}
}

func queryParam(loc, name string) string {
	u, err := url.Parse(loc)
	if err != nil {
		return ""
	}
	return u.Query().Get(name)
}

// TestUIAdminSettingsLayout covers the admin page layout: tabs sit in a grouped list
// on the left, the open tab is marked, and each setting is a labeled field that offers
// Reset to default (posting to the reset address, naming the default) only once changed.
func TestUIAdminSettingsLayout(t *testing.T) {
	e := newEnv(t)
	const key = "billing.time_increment_minutes"
	page := e.admin.must(http.StatusOK, "GET", "/admin?tab=time_billing", nil).body
	nav := between(page, `<nav class="admin-nav" aria-label="Admin tabs">`, "</nav>")
	last := -1
	for _, g := range []string{"Firm", "Practice", "Documents", "Look and screens", "System"} {
		at := strings.Index(nav, `<h2 class="admin-nav-heading">`+g+`</h2>`)
		if at < 0 || at < last {
			t.Fatalf("sidebar group %q missing or out of order: %s", g, nav)
		}
		last = at
	}
	for _, tab := range dashboard.AdminTabIDs() {
		if strings.Count(nav, `href="/admin?tab=`+tab+`"`) != 1 {
			t.Errorf("tab %s is not listed exactly once in the sidebar", tab)
		}
	}
	if !strings.Contains(nav, `<a href="/admin?tab=time_billing" aria-current="page" class="active">Time and billing</a>`) {
		t.Fatal("open tab is not marked in the sidebar")
	}
	if strings.Contains(page, `class="tabs"`) {
		t.Fatal("old tab row still rendered")
	}
	row := between(page, `<article id="s-`+key+`" class="setting">`, "</article>")
	if row == "" || !strings.Contains(row, `id="v-`+key+`"`) || !strings.Contains(row, `<p class="help-text">`) {
		t.Fatalf("unchanged field missing its input or help: %s", row)
	}
	if strings.Contains(row, "Reset to default") || strings.Contains(row, "setting-default") {
		t.Fatalf("unchanged setting offers a reset: %s", row)
	}
	// One Save for the whole tab, at the bottom of one form; no Save beside a field.
	if strings.Count(page, `action="/admin/settings"`) != 1 || strings.Count(page, ">Save changes</button>") != 1 || strings.Contains(page, ">Save</button>") {
		t.Fatal("the tab should have exactly one settings form with one Save changes button")
	}
	form := between(page, `<form method="post" action="/admin/settings"`, "</form>")
	if strings.Index(form, ">Save changes</button>") < strings.LastIndex(form, `<article id="s-`) {
		t.Fatal("Save changes should sit below the last setting")
	}
	e.admin.form("/admin/settings/"+key, url.Values{"value": {"15"}, "tab": {"time_billing"}, "kind": {"int"}})
	page = e.admin.must(http.StatusOK, "GET", "/admin?tab=time_billing", nil).body
	row = between(page, `<article id="s-`+key+`" class="setting changed">`, "</article>")
	reset := between(row, `<div class="setting-reset">`, "</div>")
	if !strings.Contains(reset, `form="reset-`+key+`"`) || !strings.Contains(reset, "Reset to default") || !strings.Contains(reset, `setting-default">6<`) {
		t.Fatalf("changed setting has no reset control naming its default: %s", row)
	}
	// Reset posts its own small form, outside the Save form, so forms never nest and
	// pressing Enter in a field saves rather than resets.
	resetForm := between(page, `<form id="reset-`+key+`"`, "</form>")
	if !strings.Contains(resetForm, `action="/admin/settings/`+key+`/reset"`) || !strings.Contains(resetForm, `name="tab" value="time_billing"`) ||
		strings.Contains(between(page, `<form method="post" action="/admin/settings"`, "</form>"), `<form id="reset-`) {
		t.Fatalf("reset form missing or nested: %s", resetForm)
	}
	other := between(page, `<article id="s-billing.payment_terms_days"`, "</article>")
	if other == "" || strings.Contains(other, "Reset to default") {
		t.Fatalf("an unchanged neighbour offers a reset: %s", other)
	}
}

// settingsFormValues reads the admin tab's settings form as a browser would send it.
func settingsFormValues(page string) url.Values {
	form := between(page, `<form method="post" action="/admin/settings"`, "</form>")
	attr := func(tag, name string) (string, bool) {
		m := regexp.MustCompile(`\s` + name + `="([^"]*)"`).FindStringSubmatch(tag)
		if m == nil {
			return "", false
		}
		return html.UnescapeString(m[1]), true
	}
	bare := func(tag, name string) bool { return regexp.MustCompile(`\s` + name + `[\s>]`).MatchString(tag) }
	out := url.Values{}
	for _, tag := range regexp.MustCompile(`<input[^>]*>`).FindAllString(form, -1) {
		name, ok := attr(tag, "name")
		if !ok || bare(tag, "disabled") {
			continue
		}
		typ, _ := attr(tag, "type")
		if (typ == "checkbox" || typ == "radio") && !bare(tag, "checked") {
			continue
		}
		v, ok := attr(tag, "value")
		if !ok && typ == "checkbox" {
			v = "on"
		}
		out.Add(name, v)
	}
	for _, m := range regexp.MustCompile(`(?s)(<select[^>]*>)(.*?)</select>`).FindAllStringSubmatch(form, -1) {
		name, _ := attr(m[1], "name")
		opts := regexp.MustCompile(`(<option[^>]*>)([^<]*)</option>`).FindAllStringSubmatch(m[2], -1)
		pick := 0
		for i, o := range opts {
			if bare(o[1], "selected") {
				pick = i
			}
		}
		if len(opts) == 0 {
			continue
		}
		v, ok := attr(opts[pick][1], "value")
		if !ok {
			v = html.UnescapeString(opts[pick][2])
		}
		out.Add(name, v)
	}
	for _, m := range regexp.MustCompile(`(?s)(<textarea[^>]*>)(.*?)</textarea>`).FindAllStringSubmatch(form, -1) {
		name, _ := attr(m[1], "name")
		out.Add(name, html.UnescapeString(m[2]))
	}
	return out
}

func settingDef(key string) (settings.Definition, bool) {
	for _, d := range settings.Definitions() {
		if d.Key == key {
			return d, true
		}
	}
	return settings.Definition{}, false
}

// TestUIAdminSettingsSaveOnce covers one Save per tab: sending a tab back untouched saves
// nothing on any tab; a Save that changes two fields writes and audits both; a Save with
// one bad field writes nothing, keeps what was typed and names the problem next to that
// field; money fields carry a $ sign and take dollars.
func TestUIAdminSettingsSaveOnce(t *testing.T) {
	e := newEnv(t)
	audits := func() int {
		var n int
		if err := e.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity = 'setting' AND field <> 'value'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := audits()
	for _, tab := range dashboard.AdminTabIDs() {
		page := e.admin.must(http.StatusOK, "GET", "/admin?tab="+tab, nil).body
		if n := strings.Count(page, `action="/admin/settings"`); n > 1 || n != strings.Count(page, ">Save changes</button>") {
			t.Errorf("%s tab has %d settings forms", tab, n)
		}
		v := settingsFormValues(page)
		if len(v["keys"]) == 0 {
			continue
		}
		for _, key := range v["keys"] {
			if d, ok := settingDef(key); !ok || d.Tab != tab {
				t.Errorf("%s tab's form carries %s from another tab", tab, key)
			}
		}
		if v.Get("tab") != tab {
			t.Fatalf("%s form carries tab %q", tab, v.Get("tab"))
		}
		r := e.admin.form("/admin/settings", v)
		if notice := queryParam(r.loc, "notice"); notice != "No changes to save." {
			t.Errorf("unchanged %s tab saved something: %q %q", tab, notice, queryParam(r.loc, "error"))
		}
	}
	if n := audits(); n != before {
		t.Fatalf("unchanged saves wrote %d audit rows", n-before)
	}

	page := e.admin.must(http.StatusOK, "GET", "/admin?tab=time_billing", nil).body
	rate := between(page, `<article id="s-billing.default_hourly_rate_cents"`, "</article>")
	if !strings.Contains(rate, `<span class="setting-prefix" aria-hidden="true">$</span><input id="v-billing.default_hourly_rate_cents" name="billing.default_hourly_rate_cents:value" inputmode="decimal" value="0.00"`) {
		t.Fatalf("hourly rate is not a $ field showing 0.00: %s", rate)
	}
	if label := between(page, `<label class="setting-label" for="v-payments.processor_pending_grant_days">`, "</label>"); label != `<label class="setting-label" for="v-payments.processor_pending_grant_days">Pending payment window` {
		t.Fatalf("long label not shortened: %q", label)
	}
	for key, unit := range map[string]string{"billing.payment_terms_days": "days", "billing.grace_period_days": "days", "billing.expense_markup_percent": "%", "billing.late_interest_annual_percent": "%", "billing.time_increment_minutes": "minutes"} {
		if row := between(page, `<article id="s-`+key+`"`, "</article>"); !strings.Contains(row, `<span class="setting-suffix" aria-hidden="true">`+html.EscapeString(unit)+`</span>`) {
			t.Errorf("%s shows no %q beside its field: %s", key, unit, row)
		}
	}
	for tab, rows := range map[string]map[string]string{
		"security": {"client_access.days_after_close": "days"},
		"modules":  {"modules.service_call_limit.getNote": "per minute"},
	} {
		other := e.admin.must(http.StatusOK, "GET", "/admin?tab="+tab, nil).body
		for key, unit := range rows {
			if row := between(other, `<article id="s-`+key+`"`, "</article>"); !strings.Contains(row, `<span class="setting-suffix" aria-hidden="true">`+unit+`</span>`) {
				t.Errorf("%s shows no %q beside its field: %s", key, unit, row)
			}
		}
	}
	if row := between(page, `<article id="s-billing.invoice_number_format"`, "</article>"); !strings.Contains(row, `placeholder="INV-YYYY-NNNN"`) || !strings.Contains(row, "INV-2026-0042") {
		t.Errorf("invoice number format gives no example: %s", row)
	}
	if row := between(page, `<article id="s-billing.invoice_number_start"`, "</article>"); !strings.Contains(between(row, "<details>", "</details>"), "dividing line") {
		t.Errorf("starting invoice number detail should sit behind Advanced: %s", row)
	}
	v := settingsFormValues(page)
	// A field from another tab sent with this tab is ignored.
	v.Add("keys", "firm.short_name")
	v.Set("firm.short_name:value", "Elsewhere")
	v.Set("billing.payment_terms_days:value", "45")
	v.Set("billing.time_increment_minutes:value", "15")
	v.Set("billing.default_hourly_rate_cents:value", "$350")
	r := e.admin.form("/admin/settings", v)
	if notice := queryParam(r.loc, "notice"); !strings.HasPrefix(notice, "Saved ") || !strings.Contains(notice, "Payment terms: 30 → 45") || !strings.Contains(notice, "Time increment: 6 → 15") || !strings.Contains(notice, "Default hourly rate: $0.00 → $350.00") {
		t.Fatalf("save notice: %q (error %q)", notice, queryParam(r.loc, "error"))
	}
	for key, want := range map[string]string{"billing.payment_terms_days": "45", "billing.time_increment_minutes": "15", "billing.default_hourly_rate_cents": "350.00"} {
		if got := fmt.Sprint(e.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+key, nil).json["value"]); got != want {
			t.Errorf("%s reads %s, want %s", key, got, want)
		}
		var n int
		if err := e.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity = 'setting' AND field = $1 AND new_value = $2`, key, want).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s change audited %d times: %v", key, n, err)
		}
	}
	if n := audits(); n != before+3 {
		t.Fatalf("one save of three changes wrote %d audit rows", n-before)
	}
	if got := fmt.Sprint(e.admin.must(http.StatusOK, "GET", "/api/v1/settings/firm.short_name", nil).json["value"]); got == "Elsewhere" {
		t.Fatal("the Time and billing Save changed a Firm profile setting")
	}

	// A bad value refuses the whole Save: nothing is written, the typed values stay.
	page = e.admin.must(http.StatusOK, "GET", "/admin?tab=time_billing", nil).body
	v = settingsFormValues(page)
	v.Set("billing.payment_terms_days:value", "60")
	v.Set("billing.time_increment_minutes:value", "7")
	v.Set("csrf", e.admin.csrf)
	bad := e.admin.do("POST", "/admin/settings", v)
	if bad.code != http.StatusOK || !strings.Contains(bad.body, "Nothing was saved.") {
		t.Fatalf("refused save: %d %.500s", bad.code, bad.body)
	}
	inc := between(bad.body, `<article id="s-billing.time_increment_minutes"`, "</article>")
	if !strings.Contains(inc, `class="setting changed invalid"`) || !strings.Contains(inc, `<p class="setting-error" id="err-billing.time_increment_minutes" role="alert">`) ||
		!strings.Contains(inc, "Time increment") || !strings.Contains(inc, `aria-describedby="err-billing.time_increment_minutes"`) {
		t.Fatalf("refused field shows no reason beside it: %s", inc)
	}
	if terms := between(bad.body, `<article id="s-billing.payment_terms_days"`, "</article>"); !strings.Contains(terms, `value="60"`) || strings.Contains(terms, "setting-error") {
		t.Fatalf("typed payment terms lost on a refused save: %s", terms)
	}
	if got := fmt.Sprint(e.admin.must(http.StatusOK, "GET", "/api/v1/settings/billing.payment_terms_days", nil).json["value"]); got != "45" {
		t.Fatalf("a refused save wrote payment terms %s", got)
	}
	if n := audits(); n != before+3 {
		t.Fatalf("a refused save wrote %d audit rows", n-before-3)
	}

	// Values that cannot be read at all stay as typed, each with its reason, and the
	// fields that could be read are still checked in the same pass.
	v = settingsFormValues(page)
	v.Set("billing.default_hourly_rate_cents:value", "$12.345")
	v.Set("billing.processor_authorization_lifetime:amount", "half")
	v.Set("billing.payment_terms_days:value", "abc")
	v.Set("billing.grace_period_days:value", "20")
	v.Set("csrf", e.admin.csrf)
	unread := e.admin.do("POST", "/admin/settings", v)
	if unread.code != http.StatusOK || !strings.Contains(unread.body, "Nothing was saved.") {
		t.Fatalf("unreadable save: %d %.500s", unread.code, unread.body)
	}
	for key, typed := range map[string]string{
		"billing.default_hourly_rate_cents":        `value="$12.345"`,
		"billing.processor_authorization_lifetime": `value="half"`,
		"billing.payment_terms_days":               `value="abc"`,
	} {
		row := between(unread.body, `<article id="s-`+key+`"`, "</article>")
		if !strings.Contains(row, html.EscapeString(typed)) && !strings.Contains(row, typed) {
			t.Errorf("%s lost what was typed (%s): %s", key, typed, row)
		}
		if !strings.Contains(row, `<p class="setting-error" id="err-`+key+`" role="alert">`) {
			t.Errorf("%s shows no reason beside it: %s", key, row)
		}
	}
	if row := between(unread.body, `<article id="s-billing.grace_period_days"`, "</article>"); !strings.Contains(row, `value="20"`) || strings.Contains(row, "setting-error") {
		t.Errorf("a readable value lost or marked on an unreadable save: %s", row)
	}
	if got := fmt.Sprint(e.admin.must(http.StatusOK, "GET", "/api/v1/settings/billing.grace_period_days", nil).json["value"]); got != "15" {
		t.Fatalf("an unreadable save wrote grace period %s", got)
	}
	if n := audits(); n != before+3 {
		t.Fatalf("an unreadable save wrote %d audit rows", n-before-3)
	}

	// A refused Save keeps edits made in the color and notification editors.
	look := settingsFormValues(e.admin.must(http.StatusOK, "GET", "/admin?tab=appearance", nil).body)
	look.Set("appearance.colors:color_staff_accent_mode", "custom")
	look.Set("appearance.colors:color_staff_accent", "#123456")
	look.Set("appearance.heading_font:value", "No such font")
	look.Set("csrf", e.admin.csrf)
	refusedLook := e.admin.do("POST", "/admin/settings", look)
	if refusedLook.code != http.StatusOK || !strings.Contains(refusedLook.body, "Nothing was saved.") {
		t.Fatalf("refused appearance save: %d %.300s", refusedLook.code, refusedLook.body)
	}
	colors := between(refusedLook.body, `<article id="s-appearance.colors"`, "</article>")
	if !strings.Contains(colors, `name="appearance.colors:color_staff_accent" value="#123456"`) || !strings.Contains(colors, `name="appearance.colors:color_staff_accent_mode" value="custom" checked`) {
		t.Errorf("color edit lost on a refused save: %s", colors)
	}
	mail := settingsFormValues(e.admin.must(http.StatusOK, "GET", "/admin?tab=notifications_mail", nil).body)
	box := "notifications.defaults:deadline_reminder.in_app"
	wasOn := mail.Get(box) != ""
	if wasOn {
		mail.Del(box)
	} else {
		mail.Set(box, "on")
	}
	mail.Set("mail.smtp_timeout_seconds:value", "abc")
	mail.Set("csrf", e.admin.csrf)
	refusedMail := e.admin.do("POST", "/admin/settings", mail)
	if refusedMail.code != http.StatusOK || !strings.Contains(refusedMail.body, "Nothing was saved.") {
		t.Fatalf("refused mail save: %d %q", refusedMail.code, refusedMail.loc)
	}
	grid := between(refusedMail.body, `<article id="s-notifications.defaults"`, "</article>")
	if checked := strings.Contains(grid, `name="`+box+`" checked`); checked == wasOn {
		t.Errorf("notification box edit lost on a refused save (was on %v): %s", wasOn, grid)
	}
	for _, key := range []string{"appearance.colors", "notifications.defaults"} {
		var n int
		if err := e.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity = 'setting' AND field = $1`, key).Scan(&n); err != nil || n != 0 {
			t.Errorf("a refused save wrote %s (%d audit rows, %v)", key, n, err)
		}
	}

	// Whole-cent money settings show dollars and store cents.
	pay := e.admin.must(http.StatusOK, "GET", "/admin?tab=payments", nil).body
	if fee := between(pay, `<article id="s-lawpay.consult_fee_cents"`, "</article>"); !strings.Contains(fee, `name="lawpay.consult_fee_cents:value" inputmode="decimal" value="175.00"`) || !strings.Contains(fee, "setting-prefix") {
		t.Fatalf("consultation fee should start at $175: %s", fee)
	}
	v = settingsFormValues(pay)
	v.Set("lawpay.consult_fee_cents:value", "200")
	if notice := queryParam(e.admin.form("/admin/settings", v).loc, "notice"); notice != "Saved Consultation fee: $175.00 → $200.00." {
		t.Fatalf("whole-cent save notice: %q", notice)
	}
	if got := fmt.Sprint(e.admin.must(http.StatusOK, "GET", "/api/v1/settings/lawpay.consult_fee_cents", nil).json["value"]); got != "20000" {
		t.Fatalf("consultation fee stored %s, want 20000 cents", got)
	}
	// An API caller sending dollars to a whole-cent setting is still understood.
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.consult_fee_cents", map[string]any{"value": "175.00"})
	if got := fmt.Sprint(e.admin.must(http.StatusOK, "GET", "/api/v1/settings/lawpay.consult_fee_cents", nil).json["value"]); got != "17500" {
		t.Fatalf("PATCH 175.00 stored %s, want 17500 cents", got)
	}
	// Durations read as the page shows them; JSON settings are named without values.
	sec := settingsFormValues(e.admin.must(http.StatusOK, "GET", "/admin?tab=time_billing", nil).body)
	sec.Set("billing.processor_authorization_lifetime:amount", "2")
	sec.Set("billing.processor_authorization_lifetime:unit", "hours")
	if notice := queryParam(e.admin.form("/admin/settings", sec).loc, "notice"); notice != "Saved Payment authorization lifetime: 30 minutes → 2 hours." {
		t.Fatalf("duration save notice: %q", notice)
	}
	practice := settingsFormValues(e.admin.must(http.StatusOK, "GET", "/admin?tab=practice", nil).body)
	practice.Set("practice.case_number_examples:value", "23AR-CV00825\n2026-CV-1")
	if r := e.admin.form("/admin/settings", practice); !strings.Contains(queryParam(r.loc, "notice"), "Case number formats changed") || strings.Contains(r.loc, "23AR") {
		t.Fatalf("JSON save notice: %q (error %q)", queryParam(r.loc, "notice"), queryParam(r.loc, "error"))
	}
	// A reset names a grouped setting with its group, as save and error messages do.
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/modules.service_call_limit.getNote", map[string]any{"value": 60})
	if notice := queryParam(e.admin.form("/admin/settings/modules.service_call_limit.getNote/reset", url.Values{"tab": {"modules"}}).loc, "notice"); notice != "Reset per-minute limit for Read a note to its default." {
		t.Fatalf("grouped reset notice: %q", notice)
	}
	// A secret left blank keeps what is stored.
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.webhook_token", map[string]any{"value": "synthetic-token-value"})
	pay = e.admin.must(http.StatusOK, "GET", "/admin?tab=payments", nil).body
	if r := e.admin.form("/admin/settings", settingsFormValues(pay)); queryParam(r.loc, "notice") != "No changes to save." {
		t.Fatalf("blank secret saved: %q", queryParam(r.loc, "notice"))
	}
}

// TestUIAdminSettingsPlainValues covers desk-fix plain editors: duration and
// case-number examples convert on the server, Advanced stays closed by default,
// and raw JSON/regex stay out of the main Firm/Practice/Files/AI tables.
func TestUIAdminSettingsPlainValues(t *testing.T) {
	e := newEnv(t)
	practice := e.admin.must(http.StatusOK, "GET", "/admin?tab=practice", nil).body
	if !strings.Contains(practice, `id="s-practice.case_number_examples"`) {
		t.Fatal("Case number formats row missing")
	}
	if !strings.Contains(practice, "23AR-CV00825") || strings.Contains(between(practice, `<article id="s-practice.case_number_examples"`, "</article>"), `^\d{2}`) {
		t.Fatal("examples row should show the sample, not the regexp")
	}
	if !strings.Contains(practice, `<details class="settings-advanced">`) || strings.Contains(practice, `<details class="settings-advanced" open`) {
		t.Fatal("Advanced should be present and closed by default")
	}
	if !strings.Contains(practice, `id="s-practice.case_number_patterns"`) {
		t.Fatal("patterns row should sit behind Advanced")
	}
	openAdv := e.admin.must(http.StatusOK, "GET", "/admin?tab=practice&advanced=1", nil).body
	if !strings.Contains(openAdv, `<details class="settings-advanced" open`) {
		t.Fatal("advanced=1 should open Advanced")
	}
	// Plain duration save stores Duration.String() for the same length.
	e.admin.form("/admin/settings/security.idle_timeout", url.Values{
		"tab": {"security"}, "kind": {"duration"}, "plain": {"duration"}, "amount": {"6"}, "unit": {"hours"},
	})
	cur := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/security.idle_timeout", nil)
	if fmt.Sprint(cur.json["value"]) != (6 * time.Hour).String() {
		t.Fatalf("idle timeout stored %v, want %s", cur.json["value"], (6 * time.Hour).String())
	}
	sec := e.admin.must(http.StatusOK, "GET", "/admin?tab=security", nil).body
	row := between(sec, `<article id="s-security.idle_timeout"`, "</article>")
	// The hidden field holding the stored value the form was drawn with is not shown.
	visible := strings.Replace(row, `<input type="hidden" name="security.idle_timeout:shown" value="6h0m0s">`, "", 1)
	if !strings.Contains(row, `value="6"`) || !strings.Contains(row, `value="hours" selected`) || strings.Contains(visible, "6h0m0s") {
		t.Fatalf("idle timeout should show plain amount 6 hours: %s", row)
	}
	if !strings.Contains(row, `setting-default">12 hours<`) {
		t.Fatalf("idle timeout default should read 12 hours: %s", row)
	}
	// Case number examples derive patterns in one save.
	e.admin.form("/admin/settings/practice.case_number_examples", url.Values{
		"tab": {"practice"}, "kind": {"json"}, "plain": {"case_examples"}, "value": {"23AR-CV00825\n2026-CV-1"},
	})
	ex := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/practice.case_number_examples", nil)
	pat := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/practice.case_number_patterns", nil)
	if !sameJSON(fmt.Sprint(ex.json["value"]), `["23AR-CV00825","2026-CV-1"]`) {
		t.Fatalf("examples: %v", ex.json["value"])
	}
	wantPat, _ := json.Marshal([]string{domain.DefaultCasePattern, `^\d{4}-[A-Z]{2}-\d+$`})
	if !sameJSON(fmt.Sprint(pat.json["value"]), string(wantPat)) {
		t.Fatalf("patterns: %v", pat.json["value"])
	}
	files := e.admin.must(http.StatusOK, "GET", "/admin?tab=files_storage", nil).body
	if r := between(files, `<article id="s-files.max_upload_bytes"`, "</article>"); !strings.Contains(r, `value="2"`) || !strings.Contains(r, `value="GB" selected`) {
		t.Fatal("Largest upload should show 2 GB")
	}
	// Non-MB-aligned stored bytes keep unit "bytes" so an unchanged Save does not rescale.
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/files.max_upload_bytes", map[string]any{"value": 1500000})
	files = e.admin.must(http.StatusOK, "GET", "/admin?tab=files_storage", nil).body
	uploadRow := between(files, `<article id="s-files.max_upload_bytes"`, "</article>")
	if !strings.Contains(uploadRow, `value="1500000"`) || !strings.Contains(uploadRow, `value="bytes" selected`) {
		t.Fatalf("non-aligned bytes should pre-fill amount 1500000 unit bytes: %s", uploadRow)
	}
	e.admin.form("/admin/settings/files.max_upload_bytes", url.Values{
		"tab": {"files_storage"}, "kind": {"int"}, "plain": {"bytes"}, "amount": {"1500000"}, "unit": {"bytes"},
	})
	up := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/files.max_upload_bytes", nil)
	if fmt.Sprint(up.json["value"]) != "1500000" {
		t.Fatalf("unchanged bytes save rescaled: %v", up.json["value"])
	}
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/files.max_upload_bytes", map[string]any{"value": 2147483648})
	// Custom patterns (API) replace the examples textarea with the Advanced hint.
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/practice.case_number_patterns", map[string]any{
		"value": []string{`^\d{4}-CV-\d+$`},
	})
	customPractice := e.admin.must(http.StatusOK, "GET", "/admin?tab=practice", nil).body
	exRow := between(customPractice, `<article id="s-practice.case_number_examples"`, "</article>")
	if !strings.Contains(exRow, "Custom patterns are in use; see Advanced.") {
		t.Fatalf("custom patterns hint missing: %s", exRow)
	}
	// The field shows the hint instead of the stored examples; the default note may still list them.
	valueCell := exRow
	if i := strings.Index(exRow, `class="setting-reset"`); i >= 0 {
		valueCell = exRow[:i]
	}
	if strings.Contains(valueCell, "23AR-CV00825") || strings.Contains(valueCell, "2026-CV-1") {
		t.Fatalf("examples should not fill the current value when custom patterns are in use: %s", valueCell)
	}
	ai := e.admin.must(http.StatusOK, "GET", "/admin?tab=ai", nil).body
	if !strings.Contains(between(ai, `<article id="s-ai.model_prices"`, "</article>"), "None set") {
		t.Fatal("Model prices plain summary missing")
	}
	if strings.Contains(between(ai, `<article id="s-ai.model_prices"`, "</article>"), `name="value"`) {
		t.Fatal("Model prices main row should be read-only")
	}
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.model_prices", map[string]any{
		"value": map[string]any{"gpt-frac": map[string]any{"input": 0.4, "output": 15.5}},
	})
	ai = e.admin.must(http.StatusOK, "GET", "/admin?tab=ai", nil).body
	priceRow := between(ai, `<article id="s-ai.model_prices"`, "</article>")
	// Stored in cents, shown in dollars, exactly.
	if !strings.Contains(priceRow, "$0.004 in") || !strings.Contains(priceRow, "$0.155 out") {
		t.Fatalf("model prices must show fractional amounts exactly, in dollars: %s", priceRow)
	}
	// Word-list, retry, notifications and colors saves through the admin form.
	e.admin.form("/admin/settings/practice.party_roles", url.Values{
		"tab": {"practice"}, "kind": {"json"}, "plain": {"lines"},
		"value": {"client\nopposing party\ncustom role"},
	})
	roles := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/practice.party_roles", nil)
	if !sameJSON(fmt.Sprint(roles.json["value"]), `["client","opposing party","custom role"]`) {
		t.Fatalf("party roles form save: %v", roles.json["value"])
	}
	practice = e.admin.must(http.StatusOK, "GET", "/admin?tab=practice", nil).body
	rolesDefault := between(between(practice, `<article id="s-practice.party_roles"`, "</article>"), `setting-default">`, "<")
	if !strings.Contains(rolesDefault, "\n") {
		t.Fatalf("party roles Default must keep one role per line in HTML: %q", rolesDefault)
	}
	e.admin.form("/admin/settings/doctender.retry_schedule", url.Values{
		"tab": {"doc_tender"}, "kind": {"json"}, "plain": {"retry"},
		"value": {"Right away\n15 minutes\n2 hours"},
	})
	retry := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/doctender.retry_schedule", nil)
	if !sameJSON(fmt.Sprint(retry.json["value"]), `["0s","15m0s","2h0m0s"]`) {
		t.Fatalf("retry form save: %v", retry.json["value"])
	}
	e.admin.form("/admin/settings/notifications.defaults", url.Values{
		"tab": {"notifications_mail"}, "kind": {"json"}, "plain": {"notifications"},
		"trust_flag.email": {"on"}, "trust_flag.in_app": {"on"},
		"deadline_reminder.in_app": {"on"},
	})
	notify := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/notifications.defaults", nil)
	notifyVal := fmt.Sprint(notify.json["value"])
	if !strings.Contains(notifyVal, "trust_flag") || !strings.Contains(notifyVal, "deadline_reminder") {
		t.Fatalf("notifications form save: %v", notify.json["value"])
	}
	e.admin.form("/admin/settings/appearance.colors", url.Values{
		"tab": {"appearance"}, "kind": {"json"}, "plain": {"colors"},
		"color_staff_sidebar_mode": {"custom"}, "color_staff_sidebar": {"#112233"},
		"color_staff_header_mode": {"preset"}, "color_staff_header": {"#abcdef"},
	})
	colors := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/appearance.colors", nil)
	if !sameJSON(fmt.Sprint(colors.json["value"]), `{"staff_sidebar":"#112233"}`) {
		t.Fatalf("colors form save: %v", colors.json["value"])
	}
	// Sub-millisecond search.delay round-trips through the plain editor.
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/search.delay", map[string]any{"value": "500µs"})
	lists := e.admin.must(http.StatusOK, "GET", "/admin?tab=lists_search", nil).body
	delayRow := between(lists, `<article id="s-search.delay"`, "</article>")
	if !strings.Contains(delayRow, `value="500"`) || !strings.Contains(delayRow, `value="microseconds" selected`) {
		t.Fatalf("500µs should pre-fill 500 microseconds: %s", delayRow)
	}
	e.admin.form("/admin/settings/search.delay", url.Values{
		"tab": {"lists_search"}, "kind": {"duration"}, "plain": {"duration"},
		"amount": {"500"}, "unit": {"microseconds"},
	})
	delay := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/search.delay", nil)
	if fmt.Sprint(delay.json["value"]) != (500 * time.Microsecond).String() {
		t.Fatalf("unchanged sub-ms save: %v", delay.json["value"])
	}
}

// TestUIProblemReportAndSettings covers Report a problem, My settings and the role
// default editor through their forms.
func TestUIProblemReportAndSettings(t *testing.T) {
	e := newEnv(t)
	e.staff.form("/problem-reports", url.Values{"page": {"/billing/time"}, "message": {"The timer froze on save."}})
	rows := items(t, e.admin.must(http.StatusOK, "GET", "/api/v1/problem-reports", nil))
	if len(rows) != 1 || rows[0]["page"] != "/billing/time" || rows[0]["user_id"] != e.staff.id {
		t.Fatalf("problem reports: %v", rows)
	}
	if r := e.staff.do("GET", "/api/v1/problem-reports", nil); r.code != http.StatusForbidden {
		t.Fatalf("staff listed problem reports: %d", r.code)
	}
	e.staff.form("/me/settings", url.Values{"mode": {"dark"}, "text_size": {"lg"}, "time_zone": {"America/New_York"}, "event_reminders": {"2"}, "deadline_reminders": {"5, 1"}, "idle_minutes": {"30"}})
	ms := e.staff.must(http.StatusOK, "GET", "/api/v1/me/settings", nil)
	if ms.json["mode"] != "dark" || ms.json["idle_timeout_seconds"] != float64(1800) || fmt.Sprint(ms.json["deadline_reminder_offsets_days"]) != "[5 1]" {
		t.Fatalf("my settings: %s", ms.body)
	}
	if loc := e.staff.form("/me/settings", url.Values{"idle_minutes": {"100000"}}).loc; !strings.Contains(loc, "error=") {
		t.Fatalf("idle above the firm limit accepted: %s", loc)
	}
	e.staff.form("/me/notification-preferences", url.Values{"trust_flag.in_app": {"on"}, "deadline_reminder.in_app": {"on"}})
	prefs := e.staff.must(http.StatusOK, "GET", "/api/v1/me/notification-preferences", nil).body
	if !strings.Contains(prefs, `"kind":"trust_flag","in_app":true,"email":true,"email_required":true`) || !strings.Contains(prefs, `"kind":"deadline_reminder","in_app":true,"email":false`) {
		t.Fatalf("prefs: %s", prefs)
	}
	if r := e.staff.do("PUT", "/api/v1/me/notification-preferences", map[string]any{"items": []map[string]any{{"kind": "trust_flag", "in_app": true, "email": false, "email_required": true}}}); r.code != http.StatusBadRequest {
		t.Fatalf("trust email turned off: %d", r.code)
	}
	// Role default editor on the Home screen tab.
	e.admin.form("/admin/role-layouts/staff/widgets", url.Values{"widget_id": {"ar-aging"}})
	if r := e.admin.must(http.StatusOK, "GET", "/api/v1/role-layouts/staff", nil); !strings.Contains(r.body, "ar-aging") {
		t.Fatalf("role widget add: %s", r.body)
	}
	fresh := e.enroll("Nia New", "nia@firm.example", domain.RoleStaff)
	if r := fresh.must(http.StatusOK, "GET", "/api/v1/me/layout", nil); !strings.Contains(r.body, "ar-aging") {
		t.Fatalf("new staff does not start from the edited role default: %s", r.body)
	}
	if r := e.admin.do("PUT", "/api/v1/role-layouts/staff", map[string]any{"role": "staff", "widgets": []map[string]any{{"widget_id": "module-alerts", "x": 0, "y": 0, "w": 4, "h": 3}}}); r.code != http.StatusBadRequest {
		t.Fatalf("admin-only widget put on the staff default: %d", r.code)
	}
	// Profile and timers render.
	if r := e.staff.must(http.StatusOK, "GET", "/me/profile", nil); !strings.Contains(r.body, "sam@firm.example") {
		t.Fatal("profile")
	}
	m, _, _ := e.matter("Estate of Timer", nil)
	e.staff.must(http.StatusCreated, "POST", "/api/v1/timers", map[string]any{"matter_id": m})
	if r := e.staff.must(http.StatusOK, "GET", "/ui/timers", nil); !strings.Contains(r.body, "Estate of Timer") || !strings.Contains(r.body, "Pause") {
		t.Fatalf("timers panel: %s", r.body)
	}
	if r := e.acct.must(http.StatusOK, "GET", "/ui/timers", nil); !strings.Contains(r.body, "No timers running.") {
		t.Fatalf("accountant timers: %s", r.body)
	}
	// What the visual QC drives: the header's Timers button opens the timers popout.
	if r := e.staff.must(http.StatusOK, "GET", "/", nil); !strings.Contains(r.body, `<a class="icon-btn timers" href="/billing/timers" data-popout="/billing/ui/timers"`) ||
		!strings.Contains(r.body, `id="popout"`) || !strings.Contains(r.body, `id="popout-body"`) {
		t.Fatalf("header Timers button or popout missing")
	}
	if r := e.staff.must(http.StatusOK, "GET", "/billing/ui/timers", nil); !strings.Contains(r.body, `id="timers-panel"`) || !strings.Contains(r.body, "Estate of Timer") {
		t.Fatalf("timers popout: %s", r.body)
	}
}

// TestUIBearerTokensFollowTheContract checks the ui routes take bearer tokens with the
// contract's scopes and refuse tokens without them.
func TestUIBearerTokensFollowTheContract(t *testing.T) {
	e := newEnv(t)
	issue := func(scopes ...string) string {
		r := e.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "agent", "scopes": scopes, "user_id": e.staff.id})
		if tok, ok := r.json["token"].(string); ok {
			return tok
		}
		return str(t, r.json, "secret")
	}
	agent := newClient(t, e.srv.URL)
	agent.bearer = issue("layouts:read")
	agent.must(http.StatusOK, "GET", "/api/v1/me/layouts", nil)
	if r := agent.do("POST", "/api/v1/me/layouts", map[string]any{"name": "x", "widgets": []any{}}); r.code != http.StatusForbidden {
		t.Fatalf("layouts:read token wrote: %d %s", r.code, r.body)
	}
	if r := agent.do("GET", "/api/v1/nav/context", nil); r.code != http.StatusForbidden {
		t.Fatalf("token without profile:read read nav: %d", r.code)
	}
	if r := agent.do("GET", "/admin", nil); r.code != http.StatusForbidden {
		t.Fatalf("token reached a screen: %d", r.code)
	}
}

func between(s, a, b string) string {
	i := strings.Index(s, a)
	if i < 0 {
		return ""
	}
	j := strings.Index(s[i:], b)
	if j < 0 {
		return ""
	}
	return s[i : i+j]
}

func sameJSON(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return fmt.Sprint(x) == fmt.Sprint(y)
}

// altValue is a valid non-default value for a definition.
func altValue(d settings.Definition) (string, bool) {
	switch d.Special {
	case "day_list":
		return "3", true
	case "event_kinds":
		return "court_date", true
	case "zone":
		return "America/Denver", true
	case "time_of_day":
		return "05:30", true
	case "confidence":
		return "0.85", true
	case "backup_scope":
		return `["local-disk"]`, true
	case "matter_number_format":
		return "M-YYYY-NNNN", true
	case "naming_pattern":
		return "Copy " + d.Default, true
	case "internal_url":
		return "http://laya-gpu:8000", true
	case "required":
		return d.Default + " (changed)", d.Default != ""
	case "regexp_list":
		var list []string
		if json.Unmarshal([]byte(d.Default), &list) != nil {
			return "", false
		}
		raw, _ := json.Marshal(append(list, `^X\d+$`))
		return string(raw), true
	case "role_list":
		return "attorney,admin,accountant", true
	}
	if d.Key == "notifications.defaults" {
		return `{"email":["trust_flag","update_failure"],"email_locked":["trust_flag"],"in_app":["trust_flag","deadline_reminder","replenishment","matter_assignment","update_failure","module_alert"]}`, true
	}
	if d.Key == "modules.staff_banner_order" {
		return `["example-banner-mod"]`, true
	}
	switch d.Kind {
	case settings.KindBool:
		if d.Default == "true" {
			return "false", true
		}
		return "true", true
	case settings.KindEnum:
		for _, a := range d.Allowed {
			if a != d.Default {
				return a, true
			}
		}
	case settings.KindInt, settings.KindCents:
		var n int64
		fmt.Sscan(d.Default, &n)
		step := int64(1)
		if d.Special == "whole_dollars" {
			step = 100
		}
		for _, c := range []int64{n + step, n - step, d.Min, d.Max} {
			if c != n && (!d.HasMin || c >= d.Min) && (!d.HasMax || c <= d.Max) {
				if d.Key == "billing.time_increment_minutes" {
					return "15", true
				}
				return fmt.Sprint(c), true
			}
		}
	case settings.KindDuration:
		dur, err := time.ParseDuration(d.Default)
		if err != nil {
			return "", false
		}
		for _, c := range []time.Duration{dur + time.Second, dur - time.Second, dur * 2, dur / 2} {
			if c != dur && (!d.HasMin || int64(c) >= d.Min) && (!d.HasMax || int64(c) <= d.Max) {
				return c.String(), true
			}
		}
	case settings.KindString:
		if d.Special == "" {
			return d.Default + " (changed)", true
		}
	case settings.KindJSON:
		var list []any
		if json.Unmarshal([]byte(d.Default), &list) != nil || len(list) < 2 {
			return "", false
		}
		for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
			list[i], list[j] = list[j], list[i]
		}
		raw, _ := json.Marshal(list)
		return string(raw), true
	}
	return "", false
}
