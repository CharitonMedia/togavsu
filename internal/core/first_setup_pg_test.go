package core

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The first-time setup page keeps what is right and names what isn't, the admin page lists
// what was left, and a firm that was running before the page existed sees neither.
func TestFirstSetupPage(t *testing.T) {
	ctx := context.Background()
	app, srv := start(t, testDSN(t))
	boss := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceSystem}
	admin := firstRun(t, srv.URL)
	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/security.totp_required.admin", map[string]any{"value": false})
	signIn := func() string {
		t.Helper()
		c := newClient(t, srv.URL)
		r := c.do("POST", "/login", url.Values{"email": {"admin@example.test"}, "password": {adminPassword}})
		return r.loc
	}

	// An install set up through the API gets the list but is never sent to the page.
	if st, ok, err := app.firstSetupState(ctx); err != nil || !ok || !st.Opened {
		t.Fatalf("record after setup: %+v %v %v", st, ok, err)
	}
	if body := admin.must(http.StatusOK, "GET", "/admin", nil).body; !strings.Contains(body, "Kinds of cases") || !strings.Contains(body, "Sending email") {
		t.Fatal("the admin page doesn't list what is left")
	}

	// Before it is opened, signing in lands on it; once opened, it doesn't.
	if err := app.putFirstSetup(ctx, boss, firstSetupState{}); err != nil {
		t.Fatal(err)
	}
	if got := app.landing(ctx, boss); got != dashboard.FirstSetupPath {
		t.Fatalf("a new firm's admin lands on %q", got)
	}
	page := admin.must(http.StatusOK, "GET", dashboard.FirstSetupPath, nil).body
	if !strings.Contains(page, "Estate planning") || !strings.Contains(page, `name="firm_name"`) {
		t.Fatalf("the page is missing its parts: %s", page)
	}
	if got := app.landing(ctx, boss); got == dashboard.FirstSetupPath {
		t.Fatal("the page comes back at every sign-in")
	}

	save := admin.do("POST", dashboard.FirstSetupPath, url.Values{
		"firm_name": {"Example Law LLC"}, "address": {"1 Main St\r\nKirksville, MO 63501"}, "phone": {"(660) 555-0100"}, "email": {"not an address"},
		"rate": {"275"}, "area": {"Estate planning", "Water law", "estate PLANNING"}, "mail_host": {"mail.example.test"}, "mail_user": {"office@example.test"}, "mail_password": {""},
	}, "Accept", "application/json")
	if save.code != http.StatusOK || strings.Count(save.body, `":"`) != 1 || !strings.Contains(save.body, `"email":"That doesn't look like an email address."`) {
		t.Fatalf("save: %d %s", save.code, save.body)
	}
	for key, want := range map[string]string{"firm.name": "Example Law LLC", "firm.address": "1 Main St, Kirksville, MO 63501", "firm.phone": "+16605550100", "firm.email": "",
		keyRate: "275.00", keyMailHost: "mail.example.test", keyMailPort: usualMailPort, keyMailFrom: "office@example.test"} {
		if got, err := app.Settings.Get(ctx, key); err != nil || got != want {
			t.Errorf("%s = %q, want %q (%v)", key, got, want, err)
		}
	}
	if areas, err := app.Practice.ListAreas(ctx, boss); err != nil || len(areas) != 2 {
		t.Errorf("practice areas: %v %v", areas, err)
	}

	admin.do("POST", dashboard.FirstSetupPath+"/left", url.Values{"item": {"logo"}})
	body := admin.must(http.StatusOK, "GET", "/admin", nil).body
	if strings.Contains(body, "Kinds of cases") || strings.Contains(body, "It prints on your invoices.") || !strings.Contains(body, "Firm details") {
		t.Error("the list still shows what was done or taken off, or lost what is left")
	}

	// A firm with no record is an older one.
	if err := app.Settings.PutFirstSetup(ctx, "", boss); err != nil {
		t.Fatal(err)
	}
	if got := app.landing(ctx, boss); got == dashboard.FirstSetupPath || signIn() == dashboard.FirstSetupPath {
		t.Fatalf("an older firm is sent to the setup page (%q)", got)
	}
	if strings.Contains(admin.must(http.StatusOK, "GET", "/admin", nil).body, "Firm details") {
		t.Fatal("an older firm sees the list")
	}
}
