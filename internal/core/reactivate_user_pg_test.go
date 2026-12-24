package core

import (
	"bytes"
	"crypto/ed25519"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestReactivateUser deactivates on the admin page and reactivates: the person signs in
// again, and the session, API token and module device from before stay off.
func TestReactivateUser(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = bytes.Replace(f[modules.ManifestFile], []byte("tabs:\n"), []byte("device_connect: /outlook-addin/connected\ntabs:\n"), 1)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("matter-clock")
	issued, err := x.app.Identity.IssueToken(t.Context(), identity.Caller{Principal: x.adminP()}, identity.Issue{Name: "matter-clock-device",
		ModuleID: "matter-clock", Scopes: []string{"modules:read"}, Approved: []string{"modules:read"}})
	if err != nil {
		t.Fatal(err)
	}
	module := newClient(t, x.srv.URL)
	module.bearer = issued.Secret

	const name, email = "Rita Returning", "rita@firm.example"
	old, userID := enrollUser(t, x.app, x.srv.URL, x.admin, name, email, domain.RoleStaff)
	id := string(userID)
	bearer := newClient(t, x.srv.URL)
	bearer.bearer = str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "Rita's token", "owner_user_id": id, "scopes": []string{"matters:read"}}).json, "secret")
	device := func(c *client) string {
		t.Helper()
		return str(t, c.must(http.StatusCreated, "POST", "/api/v1/me/module-devices", map[string]any{"module_id": "matter-clock", "name": "Outlook"}).json, "secret")
	}
	exchange := func(secret string) int {
		t.Helper()
		return module.do("POST", "/api/v1/modules/matter-clock/device-context-tokens", map[string]any{"secret": secret}).code
	}
	secret := device(old)
	// Rita's own iCal feed link, which needs no sign-in.
	feed := old.must(http.StatusCreated, "POST", "/api/v1/ical-feeds", map[string]any{"owner_user_id": id}).json
	feedURL, err := url.Parse(str(t, feed, "url"))
	if err != nil || !strings.HasPrefix(feedURL.Path, "/ical/") {
		t.Fatalf("feed %v", feed)
	}
	anon := newClient(t, x.srv.URL)
	anon.must(http.StatusOK, "GET", feedURL.Path, nil)
	bearer.must(http.StatusOK, "GET", "/api/v1/matters", nil)
	if code := exchange(secret); code != http.StatusCreated {
		t.Fatalf("exchange before: %d", code)
	}

	// Reactivating an active user changes nothing and ends no session.
	audits := x.count(`SELECT COUNT(*) FROM core.audit_log`)
	x.admin.must(http.StatusOK, "POST", "/api/v1/users/"+id+"/reactivate", nil)
	old.must(http.StatusOK, "GET", "/api/v1/me", nil)
	if n := x.count(`SELECT COUNT(*) FROM core.audit_log`); n != audits {
		t.Fatalf("reactivating an active user wrote %d audit rows", n-audits)
	}

	page := func(c *client, action string) (notice, problem string) {
		t.Helper()
		return formOutcome(t, c.do("POST", "/admin/users/"+id+"/"+action, url.Values{"csrf": {c.csrf}}))
	}
	if _, problem := page(x.admin, "deactivate"); problem != "" {
		t.Fatalf("deactivate: %s", problem)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.module_devices WHERE user_id = $1 AND revoked_at IS NULL`, id); n != 0 {
		t.Fatalf("deactivating on the page left %d live devices", n)
	}
	html := x.admin.must(http.StatusOK, "GET", "/admin/users/"+id, nil).body
	for _, want := range []string{"Reactivate " + name, "Old sessions, API tokens, and connected devices stay off."} {
		if !strings.Contains(html, want) {
			t.Fatalf("the user page lacks %q", want)
		}
	}

	// Only an admin can reactivate, on the page and the API.
	if _, problem := page(x.staff, "reactivate"); problem == "" {
		t.Fatal("staff reactivated a user on the page")
	}
	if r := x.staff.do("POST", "/api/v1/users/"+id+"/reactivate", nil); r.code != http.StatusForbidden {
		t.Fatalf("staff reactivate: %d %s", r.code, r.body)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.users WHERE id = $1 AND active = 1`, id); n != 0 {
		t.Fatal("a refused reactivation turned the user on")
	}

	if _, problem := page(x.admin, "reactivate"); problem != "" {
		t.Fatalf("reactivate: %s", problem)
	}
	fresh := wrapClient(testkit.SignIn(t, x.srv.URL, email, testkit.UserPassword(name)))
	fresh.must(http.StatusOK, "GET", "/api/v1/me", nil)
	for what, c := range map[string]*client{"session": old, "API token": bearer} {
		if r := c.do("GET", "/api/v1/matters", nil); r.code != http.StatusUnauthorized {
			t.Fatalf("the old %s works again: %d", what, r.code)
		}
	}
	if code := exchange(secret); code != http.StatusUnauthorized {
		t.Fatalf("the old device works again: %d", code)
	}
	if r := anon.do("GET", feedURL.Path, nil); r.code != http.StatusNotFound {
		t.Fatalf("the old iCal feed link works again: %d", r.code)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.ical_feeds WHERE owner_user_id = $1 AND revoked = 1 AND revoked_by = $2`, id, x.adminID); n != 1 {
		t.Fatalf("%d of Rita's feeds revoked by the admin, want 1", n)
	}
	if code := exchange(device(fresh)); code != http.StatusCreated {
		t.Fatalf("a new device: %d", code)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity = 'user' AND entity_id = $1 AND reason = 'user.reactivated' AND actor_id = $2`, id, x.adminID); n != 1 {
		t.Fatalf("%d reactivation audit rows", n)
	}

	if r := x.admin.do("POST", "/api/v1/users/"+string(domain.SystemUserID)+"/reactivate", nil); r.code != http.StatusBadRequest {
		t.Fatalf("system user: %d %s", r.code, r.body)
	}
}
