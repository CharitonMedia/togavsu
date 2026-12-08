package compose

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestUIAdminSettingsStaleFormKeepsOthersChanges checks that saving a tab drawn
// before someone else changed a setting does not undo that change: a field the
// admin left alone keeps the newer stored value, and a field the admin edited
// whose stored value also moved is refused with the value it now holds.
func TestUIAdminSettingsStaleFormKeepsOthersChanges(t *testing.T) {
	e := newEnv(t)
	const terms, inc = "billing.payment_terms_days", "billing.time_increment_minutes"
	page := e.admin.must(http.StatusOK, "GET", "/admin?tab=time_billing", nil).body
	if !strings.Contains(page, `name="`+terms+`:shown"`) {
		t.Fatal("the settings form does not carry the values it was drawn with")
	}
	stale := settingsFormValues(page)

	// Someone else changes payment terms after the page was drawn.
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+terms, map[string]any{"value": 45})

	// The stale form changes only the time increment.
	v := settingsFormValues(page)
	v.Set(inc+":value", "15")
	r := e.admin.form("/admin/settings", v)
	if notice := queryParam(r.loc, "notice"); !strings.Contains(notice, "Time increment") || strings.Contains(notice, "Payment terms") {
		t.Fatalf("save notice: %q (error %q)", notice, queryParam(r.loc, "error"))
	}
	read := func(key string) string {
		return fmt.Sprint(e.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+key, nil).json["value"])
	}
	if got := read(terms); got != "45" {
		t.Fatalf("an untouched field undid someone else's change: payment terms read %s, want 45", got)
	}
	if got := read(inc); got != "15" {
		t.Fatalf("time increment reads %s, want 15", got)
	}

	// The same stale form now edits payment terms too: that field's stored value
	// moved since the page was drawn, so the Save is refused and nothing is written.
	stale.Set(terms+":value", "60")
	stale.Set("csrf", e.admin.csrf)
	bad := e.admin.do("POST", "/admin/settings", stale)
	if bad.code != http.StatusOK || !strings.Contains(bad.body, "Nothing was saved.") {
		t.Fatalf("conflicting save: %d %.500s", bad.code, bad.body)
	}
	row := between(bad.body, `<article id="s-`+terms+`"`, "</article>")
	if !strings.Contains(row, "Someone else changed this setting after you opened the page. It now reads 45") {
		t.Fatalf("conflicting field gives no reason: %s", row)
	}
	if got := read(terms); got != "45" {
		t.Fatalf("a refused save wrote payment terms: %s", got)
	}
	// Saving the redrawn page again writes the admin's value, now that they have seen 45.
	again := settingsFormValues(bad.body)
	again.Set(terms+":value", "60")
	if r := e.admin.form("/admin/settings", again); !strings.Contains(queryParam(r.loc, "notice"), "Payment terms: 45 → 60") {
		t.Fatalf("second save: notice %q error %q", queryParam(r.loc, "notice"), queryParam(r.loc, "error"))
	}
}
