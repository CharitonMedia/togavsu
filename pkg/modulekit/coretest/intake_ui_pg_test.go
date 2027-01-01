package coretest_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
	"golang.org/x/net/html"
)

// browserForm returns the successful controls in DOM order, including duplicate
// names. This is what a browser sends without adding context by hand.
func browserForm(t *testing.T, page, action string, checked bool) url.Values {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	attr := func(n *html.Node, key string) string {
		for _, a := range n.Attr {
			if a.Key == key {
				return a.Val
			}
		}
		return ""
	}
	var form *html.Node
	var find func(*html.Node)
	find = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "form" && attr(n, "action") == action {
			form = n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)
	if form == nil {
		t.Fatalf("missing form %s", action)
	}
	fields := url.Values{}
	var controls func(*html.Node)
	controls = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "input" && attr(n, "name") != "" {
			typ := attr(n, "type")
			if typ == "button" || typ == "submit" || typ == "reset" {
				return
			}
			if typ != "checkbox" || checked {
				fields.Add(attr(n, "name"), attr(n, "value"))
			}
		}
		if n.Type == html.ElementNode && n.Data == "select" && attr(n, "name") != "" {
			var value string
			first := true
			for option := n.FirstChild; option != nil; option = option.NextSibling {
				if option.Type != html.ElementNode || option.Data != "option" {
					continue
				}
				selected, valued := false, false
				for _, a := range option.Attr {
					selected = selected || a.Key == "selected"
					valued = valued || a.Key == "value"
				}
				if first || selected {
					value = attr(option, "value")
					// As in a browser, an empty value is sent as it is; only a missing one means the text.
					if !valued && option.FirstChild != nil {
						value = option.FirstChild.Data
					}
					first = false
				}
			}
			fields.Add(attr(n, "name"), value)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			controls(c)
		}
	}
	controls(form)
	return fields
}
func TestIntakeModuleSettingsFormAndQuickCreateOnPostgres(t *testing.T) {
	c := coretest.New(t)
	c.Handle("intake-ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	install2d(t, c, "intake-ui", nil, "quick_create:\n  - id: phone-intake\n    title: New intake call\n    path: /phone-intake\n    roles: [staff]\n", func(files map[string][]byte) {
		files[modulekit.ManifestFile] = []byte(strings.Replace(string(files[modulekit.ManifestFile]), "settings:\n", "settings:\n  - key: public_flow_enabled\n    label: Public intake\n    type: bool\n    default: \"false\"\n  - key: intake_note\n    label: Intake note\n    type: string\n    default: \"Welcome\"\n", 1))
	})
	const action = "/admin/modules/settings"
	page := c.Admin.Must(200, "GET", "/admin/modules/intake-ui", nil)
	for _, part := range []string{`type="checkbox" id="ms-public_flow_enabled"`, `name="setting:increment_minutes" value="6" type="number" step="1"`, `name="setting:intake_note" value="Welcome"`} {
		if !strings.Contains(page.Body, part) {
			t.Fatalf("missing %s", part)
		}
	}
	for _, checked := range []bool{true, false} {
		fields := browserForm(t, page.Body, action, checked)
		if fields.Get("csrf") == "" || fields.Get("module_id") != "intake-ui" {
			t.Fatal(fields)
		}
		saved := c.Admin.Do("POST", action, fields, "X-CSRF-Token", "")
		if saved.Code != 303 || !strings.Contains(saved.Loc, "notice=") {
			t.Fatal(saved)
		}
		value := "false"
		if checked {
			value = "true"
		}
		if c.Count(`SELECT count(*) FROM core.module_settings WHERE module_id='intake-ui' AND key='public_flow_enabled' AND value=$1`, value) != 1 {
			t.Fatal("checkbox value did not save")
		}
		page = c.Admin.Must(200, "GET", "/admin/modules/intake-ui", nil)
	}
	fields := browserForm(t, page.Body, action, false)
	fields.Set("setting:increment_minutes", "six")
	invalid := c.Admin.Do("POST", action, fields, "X-CSRF-Token", "")
	if invalid.Code != 303 || !strings.Contains(invalid.Loc, "error=") {
		t.Fatal(invalid)
	}
	if c.Count(`SELECT count(*) FROM core.module_settings WHERE module_id='intake-ui' AND key='increment_minutes' AND value<>'6'`) != 0 {
		t.Fatal("invalid number saved")
	}
	for _, user := range []*coretest.User{c.Staff, c.Attorney, c.Admin, c.Accountant} {
		page := user.Must(200, "GET", "/", nil)
		offered := strings.Contains(page.Body, `href="/modules/intake-ui/quick/phone-intake"`)
		if offered != (user == c.Staff) {
			t.Fatalf("role %s offered=%v", user.Role, offered)
		}
	}
	opened := c.Staff.Must(200, "GET", "/modules/intake-ui/quick/phone-intake", nil)
	for _, mark := range []string{`<body class="shell`, `<aside class="sidebar"`, `<header class="topbar">`} {
		if !strings.Contains(opened.Body, mark) {
			t.Fatalf("quick-create shell missing %s", mark)
		}
	}
	if !strings.Contains(opened.Body, `sandbox="allow-scripts allow-forms allow-downloads allow-popups allow-popups-to-escape-sandbox"`) || !strings.Contains(opened.Body, "/m/intake-ui/phone-intake?context=") {
		t.Fatal(opened.Body)
	}
	c.Staff.Must(200, "GET", "/modules/intake-ui/quick/phone-intake/context-token", nil)
	c.Attorney.Must(404, "GET", "/modules/intake-ui/quick/phone-intake/context-token", nil)
	c.Attorney.Must(403, "GET", "/modules/intake-ui/quick/phone-intake", nil)
	c.Admin.Must(200, "POST", "/api/v1/modules/intake-ui/disable", nil)
	if page := c.Staff.Must(200, "GET", "/", nil); strings.Contains(page.Body, "/modules/intake-ui/quick/phone-intake") {
		t.Fatal("disabled module kept New link")
	}
	c.Staff.Must(404, "GET", "/modules/intake-ui/quick/phone-intake", nil)
}

func TestAccountantModuleQuickCreateMenuOnPostgres(t *testing.T) {
	c := coretest.New(t)
	const module = "accountant-quick-create"
	const path = "/modules/accountant-quick-create/quick/report"
	checkMenu := func(want bool) {
		t.Helper()
		page := c.Accountant.Must(200, "GET", "/", nil)
		start := strings.Index(page.Body, `<details class="menu quick">`)
		if !want {
			if start >= 0 || strings.Contains(page.Body, path) {
				t.Fatal("accountant has an empty or unavailable New menu")
			}
			return
		}
		if start < 0 {
			t.Fatal("accountant has no New menu for an allowed module entry")
		}
		menu, _, ok := strings.Cut(page.Body[start:], "</details>")
		if !ok || !strings.Contains(menu, `href="`+path+`"`) || !strings.Contains(menu, "New report") {
			t.Fatal("allowed module entry is missing from New")
		}
		for _, forbidden := range []string{"plugin-staff-only", "/practice/matters/new", "/practice/contacts/new", "/billing/time/log"} {
			if strings.Contains(menu, forbidden) {
				t.Fatalf("accountant New menu exposes %s", forbidden)
			}
		}
	}
	checkMenu(false)
	c.Handle(module, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	install2d(t, c, module, nil, "quick_create:\n  - id: report\n    title: New report\n    path: /report\n    roles: [accountant]\n  - id: plugin-staff-only\n    title: Staff entry\n    path: /staff\n    roles: [staff]\n")
	checkMenu(true)
	opened := c.Accountant.Must(200, "GET", path, nil)
	if !strings.Contains(opened.Body, "/m/"+module+"/report?context=") {
		t.Fatal("accountant quick-create link did not open its module frame")
	}
	c.Admin.Must(200, "POST", "/api/v1/modules/"+module+"/disable", nil)
	checkMenu(false)
}

func TestConsultFeeSettingsRenderedFormOnPostgres(t *testing.T) {
	c := coretest.New(t)
	page := c.Admin.Must(200, "GET", "/admin?tab=payments", nil)
	fields := browserForm(t, page.Body, "/admin/settings", false)
	for key, want := range map[string]string{"lawpay.consult_fee_cents": "175.00", "lawpay.emergency_fee_cents": "500.00"} {
		if fields.Get(key+":value") != want {
			t.Fatalf("%s: got %q, want %q", key, fields.Get(key+":value"), want)
		}
	}
	if fields.Get("lawpay.consult_fee_enabled:value") != "true" {
		t.Fatal(fields)
	}
	fields.Set("lawpay.consult_fee_enabled:value", "false")
	fields.Set("lawpay.consult_fee_cents:value", "150")
	fields.Set("lawpay.emergency_fee_cents:value", "400")
	saved := c.Admin.Do("POST", "/admin/settings", fields, "X-CSRF-Token", "")
	if saved.Code != 303 {
		t.Fatal(saved)
	}
	got := c.Staff.Must(200, "GET", "/api/v1/payments/consult-fees", nil)
	if got.JSON["enabled"] != false || got.JSON["standard_cents"] != float64(15000) || got.JSON["emergency_cents"] != float64(40000) {
		t.Fatal(got.Body)
	}
	for _, key := range []string{"lawpay.consult_fee_cents", "lawpay.emergency_fee_cents"} {
		for _, value := range []string{"", "0", "0.00", "1.50"} {
			page = c.Admin.Must(200, "GET", "/admin?tab=payments", nil)
			fields = browserForm(t, page.Body, "/admin/settings", false)
			fields.Set("lawpay.consult_fee_enabled:value", "true")
			fields.Set(key+":value", value)
			saved = c.Admin.Do("POST", "/admin/settings", fields, "X-CSRF-Token", "")
			if saved.Code != 200 || !strings.Contains(saved.Body, "Enter a fee in whole dollars of at least $1.") || !strings.Contains(saved.Body, "To stop charging, turn off consultation fees.") {
				t.Fatalf("form %s=%q: %d %s", key, value, saved.Code, saved.Body)
			}
			got = c.Staff.Must(200, "GET", "/api/v1/payments/consult-fees", nil)
			if got.JSON["enabled"] != false || got.JSON["standard_cents"] != float64(15000) || got.JSON["emergency_cents"] != float64(40000) {
				t.Fatal(got.Body)
			}
		}
	}
}
