package compose

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// TestUIAdminSettingsBlankMailEncryptionKeptUntilPicked checks a Mail encryption value
// saved blank by a direct database edit. The page shows it as "Not set, pick one", not
// as the first choice; a Save of another setting on the tab leaves the blank in place,
// so mail stays stopped until an admin picks a mode; picking a mode or Reset to default
// repairs it.
func TestUIAdminSettingsBlankMailEncryptionKeptUntilPicked(t *testing.T) {
	e := newEnv(t)
	const key, other = "mail.smtp_security", "mail.smtp_timeout_seconds"
	const tabPath = "/admin?tab=notifications_mail"
	stored := func() string {
		t.Helper()
		var v string
		if err := e.app.Pool.QueryRow(`SELECT value FROM settings WHERE key = $1`, key).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	saveBlank := func(blank string) {
		t.Helper()
		e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": "starttls"})
		if _, err := e.app.Pool.Exec(`UPDATE settings SET value = $1 WHERE key = $2`, blank, key); err != nil {
			t.Fatal(err)
		}
	}
	row := func(page string) string {
		return between(page, `<article id="s-`+key+`"`, "</article>")
	}
	selected := regexp.MustCompile(`<option[^>]*\sselected[^>]*>[^<]*</option>`)

	for i, blank := range []string{"", "   "} {
		saveBlank(blank)
		page := e.admin.must(http.StatusOK, "GET", tabPath, nil).body
		r := row(page)
		picked := selected.FindAllString(r, -1)
		want := `<option value="` + blank + `" selected>Not set, pick one</option>`
		if len(picked) != 1 || picked[0] != want {
			t.Errorf("saved %q: selected options %q, want only %s", blank, picked, want)
		}
		if !strings.Contains(page, `action="/admin/settings/`+key+`/reset"`) {
			t.Fatalf("saved %q: no Reset to default for the blank value", blank)
		}

		// Saving another setting on the tab leaves the blank as it is.
		v := settingsFormValues(page)
		if got := v.Get(key + ":value"); got != blank {
			t.Errorf("saved %q: the form posts %q for Mail encryption", blank, got)
		}
		limit := []string{"90", "120"}[i]
		v.Set(other+":value", limit)
		resp := e.admin.form("/admin/settings", v)
		notice := queryParam(resp.loc, "notice")
		if !strings.Contains(notice, "Mail send time limit") || strings.Contains(notice, "Mail encryption") {
			t.Fatalf("saved %q: save notice %q (error %q)", blank, notice, queryParam(resp.loc, "error"))
		}
		if got := stored(); got != blank {
			t.Fatalf("saved %q: an unrelated save wrote Mail encryption %q", blank, got)
		}
	}

	// Picking a mode repairs it.
	page := e.admin.must(http.StatusOK, "GET", tabPath, nil).body
	v := settingsFormValues(page)
	v.Set(key+":value", "implicit_tls")
	if notice := queryParam(e.admin.form("/admin/settings", v).loc, "notice"); !strings.Contains(notice, "Mail encryption") {
		t.Fatalf("picking a mode: notice %q", notice)
	}
	if got := stored(); got != "implicit_tls" {
		t.Fatalf("after picking a mode Mail encryption reads %q, want implicit_tls", got)
	}
	if r := row(e.admin.must(http.StatusOK, "GET", tabPath, nil).body); strings.Contains(r, "Not set, pick one") {
		t.Fatalf("a picked mode still shows as not set: %s", r)
	}

	// Reset to default repairs it too.
	saveBlank("")
	e.admin.form("/admin/settings/"+key+"/reset", url.Values{"tab": {"notifications_mail"}})
	got := e.admin.must(http.StatusOK, "GET", "/api/v1/settings/"+key, nil).json["value"]
	if got != "auto" {
		t.Fatalf("after Reset to default Mail encryption reads %v, want auto", got)
	}
	r := row(e.admin.must(http.StatusOK, "GET", tabPath, nil).body)
	if strings.Contains(r, "Not set, pick one") || !strings.Contains(r, `<option selected>auto</option>`) {
		t.Fatalf("after Reset to default the list doesn't show auto: %s", r)
	}
}
