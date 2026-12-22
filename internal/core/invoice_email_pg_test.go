package core

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestInvoiceEmailWithoutMailConfiguration(t *testing.T) {
	f := newFin(t)
	matter, _ := f.matter("Invoice mail setup", "mail-client@example.test", nil)
	f.timeEntry(matter, 2, 12000)
	inv := items(t, f.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0]
	id := str(t, inv, "id")
	apiPath := "/api/v1/invoices/" + id
	pagePath := "/billing/invoices/" + id
	f.atty.must(http.StatusOK, "POST", apiPath+"/approve", nil)
	before := f.atty.must(http.StatusOK, "GET", apiPath, nil).json
	history := f.atty.must(http.StatusOK, "GET", apiPath+"/history", nil).body
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]any{"value": ""})
	const message = "Email isn't set up yet. An administrator can set it up under Settings."
	r := f.atty.do("POST", apiPath+"/send", map[string]any{"deliver": "email"})
	if r.code != http.StatusConflict || r.json["code"] != "mail_not_configured" || r.json["message"] != message {
		t.Errorf("missing mail API: %d %s", r.code, r.body)
	}
	form := url.Values{"csrf": {f.atty.csrf}, "deliver": {"email"}}
	r = f.atty.raw("POST", pagePath+"/send", []byte(form.Encode()), "Content-Type", "application/x-www-form-urlencoded")
	if r.code != http.StatusSeeOther || !strings.HasPrefix(r.loc, pagePath+"?") {
		t.Fatalf("missing mail form: %d location=%s %s", r.code, r.loc, r.body)
	}
	page := f.atty.must(http.StatusOK, "GET", r.loc, nil)
	if !strings.Contains(page.body, "Email isn&#39;t set up yet.") || !strings.Contains(page.body, "An administrator can set it up under Settings.") {
		t.Errorf("no readable setup message on invoice")
	}
	after := f.atty.must(http.StatusOK, "GET", apiPath, nil).json
	if !reflect.DeepEqual(before, after) {
		t.Errorf("missing mail changed invoice: before=%v after=%v", before, after)
	}
	if got := f.atty.must(http.StatusOK, "GET", apiPath+"/history", nil).body; got != history {
		t.Error("missing mail wrote invoice history")
	}
	if len(f.smtp.to("mail-client@example.test")) != 0 {
		t.Error("unconfigured mail sent a message")
	}
	// Setting up mail restores both delivery paths. An accountant cannot send; staff
	// send as attorneys do.
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]any{"value": "127.0.0.1"})
	f.acct.must(http.StatusForbidden, "POST", apiPath+"/send", map[string]any{"deliver": "email"})
	f.staff.must(http.StatusOK, "POST", apiPath+"/send", map[string]any{"deliver": "email"})
	r = f.atty.raw("POST", pagePath+"/send", []byte(form.Encode()), "Content-Type", "application/x-www-form-urlencoded")
	if r.code != http.StatusSeeOther {
		t.Fatalf("configured form send: %d %s", r.code, r.body)
	}
	page = f.atty.must(http.StatusOK, "GET", r.loc, nil)
	if !strings.Contains(page.body, "Sent to mail-client@example.test.") {
		t.Error("configured send lost confirmation")
	}
	if len(f.smtp.to("mail-client@example.test")) != 2 {
		t.Error("API and form must each deliver one invoice email")
	}
}
