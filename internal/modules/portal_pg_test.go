package modules_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestPGClientPortalFrames(t *testing.T) {
	e := newEnv(t)
	e.user("Cora Client", "cora@client.example", domain.RoleClient)

	homeTab := "  - id: hours\n    title: Matter Clock\n    placement: home\n    path: /tab\n"
	raw := e.build(func(f map[string][]byte) {
		replace(f, modules.ManifestFile, "tabs:\n", "client_home: home\ntabs:\n")
		replace(f, modules.ManifestFile, homeTab,
			"  - id: home\n    title: Home\n    placement: client\n    path: /client/home\n    params: [matter_id]\n"+
				"  - id: docs\n    title: Documents\n    placement: client\n    path: /client/docs\n"+
				"  - id: pay\n    title: Pay\n    placement: client\n    path: /pay\n    params: [invoice_id, return_to]\n    nav: false\n"+
				homeTab)
	})
	r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...)
	if r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("matter-clock")

	r = e.do("GET", "/portal/matter-clock/home", nil, e.as("client")...)
	want := `sandbox="allow-scripts allow-forms allow-downloads allow-popups allow-popups-to-escape-sandbox allow-top-navigation-by-user-activation"`
	if r.code != http.StatusOK || !strings.Contains(r.body, want) || strings.Contains(r.body, "allow-same-origin") {
		t.Fatalf("client frame: %d %s", r.code, r.body)
	}
	if !strings.Contains(r.body, "/m/matter-clock/client/home?context=") {
		t.Fatalf("src: %s", r.body)
	}
	assertRestoreNotice(t, r, "client tab")
	// The same page inside another page's frame is a panel: no second notice.
	if r := e.do("GET", "/portal/matter-clock/home", nil, append(e.as("client"), "Sec-Fetch-Dest", "iframe")...); strings.Contains(r.body, "restore-notice") {
		t.Fatalf("framed client tab carries the notice: %s", r.body)
	}
	// Declared params pass through; undeclared ones do not (no matter claim needed).
	r = e.do("GET", "/portal/matter-clock/pay?invoice_id=inv-1&secret=x&return_to=/portal", nil, e.as("client")...)
	if r.code != http.StatusOK || strings.Contains(r.body, "secret=") || !strings.Contains(r.body, "invoice_id=") {
		t.Fatalf("params: %d %s", r.code, r.body)
	}
	for _, who := range []string{"staff", "attorney", "admin"} {
		if r := e.do("GET", "/portal/matter-clock/home", nil, e.as(who)...); r.code != http.StatusNotFound {
			t.Fatalf("%s: %d", who, r.code)
		}
	}
	r = e.do("GET", "/api/v1/nav/client-context", nil, e.as("client")...)
	if r.code != http.StatusOK || !strings.Contains(r.body, `"tab_id":"home"`) || strings.Contains(r.body, `"tab_id":"pay"`) {
		t.Fatalf("nav: %d %s", r.code, r.body)
	}
	if r := e.do("GET", "/api/v1/nav/client-context", nil, e.as("staff")...); r.code != http.StatusForbidden {
		t.Fatalf("staff nav: %d", r.code)
	}

	raw2 := e.build(func(f map[string][]byte) {
		replace(f, modules.ManifestFile, "id: matter-clock\n", "id: other-portal\n")
		replace(f, modules.ManifestFile, "tabs:\n", "client_home: home\ntabs:\n")
		replace(f, modules.ManifestFile, homeTab,
			"  - id: home\n    title: Home\n    placement: client\n    path: /home\n"+homeTab)
	})
	if r := e.do("POST", "/api/v1/modules", raw2, e.as("admin")...); r.code != http.StatusConflict {
		t.Fatalf("second home: %d %s", r.code, r.body)
	}
}

func TestPGClientPortalEmptyState(t *testing.T) {
	e := newEnv(t)
	e.user("Cora Client", "cora@client.example", domain.RoleClient)
	r := e.do("GET", "/portal", nil, e.as("client")...)
	if r.code != http.StatusOK || !strings.Contains(r.body, "isn't set up yet") {
		t.Fatalf("empty: %d %s", r.code, r.body)
	}
	assertRestoreNotice(t, r, "empty portal")
}

// assertRestoreNotice checks a client portal page carries the restore notice: its box,
// its script with the page's CSP nonce, and a policy that lets it poll.
func assertRestoreNotice(t *testing.T, r resp, what string) {
	t.Helper()
	csp := r.csp
	nonce := ""
	if i := strings.Index(csp, "'nonce-"); i >= 0 {
		nonce = strings.SplitN(csp[i+len("'nonce-"):], "'", 2)[0]
	}
	if nonce == "" || !strings.Contains(csp, "connect-src 'self'") ||
		!strings.Contains(r.body, `<script src="/ui/static/restore-notice.js" nonce="`+nonce+`" defer></script>`) ||
		!strings.Contains(r.body, `id="restore-notice"`) {
		t.Fatalf("%s: no restore notice (CSP %q): %s", what, csp, r.body)
	}
}
