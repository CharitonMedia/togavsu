package modules_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// F01: a refusal of a module screen says what to do next. A browser navigation gets the
// classified page (missing context, permission, unavailable module, missing matter,
// not found) with a recovery link; every other client keeps the problem+json refusal.
// The A07 client gate and the role enforcement behind each refusal stay theirs.
func TestPGScreenRefusalsClassifyForBrowsers(t *testing.T) {
	e := newEnv(t)
	// The sample with a role-gated widget and a role-gated quick-create link, so the
	// permission kind has a fixture of its own, plus an open home tab the widgets
	// don't narrow, and an accountant to check the capability gate against.
	raw := e.build(func(f map[string][]byte) {
		replace(f, modules.ManifestFile,
			"    path: /widget\n    size:",
			"    path: /widget\n    roles:\n      - attorney\n    size:")
		replace(f, modules.ManifestFile,
			"  - id: hours\n    title: Matter Clock\n    placement: home\n    path: /tab\n",
			"  - id: hours\n    title: Matter Clock\n    placement: home\n    path: /tab\n"+
				"  - id: open\n    title: Open hours\n    placement: home\n    path: /tab\n")
		f[modules.ManifestFile] = append(f[modules.ManifestFile],
			[]byte("\nquick_create:\n  - id: private-link\n    title: Synthetic private link\n    path: /phone\n    roles:\n      - attorney\n")...)
	})
	e.user("Acc Accountant", "acc@example.test", domain.RoleAccountant)
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("matter-clock")

	nav := []string{"Sec-Fetch-Mode", "navigate"}

	// A matter tab opened without its matter: the context page points back to the
	// matters list instead of a bare invalid-parameter refusal.
	r := e.do("GET", "/modules/matter-clock/tabs/matter", nil, append(e.as("staff"), nav...)...)
	if r.code != http.StatusBadRequest || !strings.Contains(r.body, "A matter is missing") || !strings.Contains(r.body, `/practice/matters`) {
		t.Fatalf("matter tab without matter: %d %s", r.code, r.body)
	}
	// The same request from an iframe (a widget or panel frame) is the bare page: the
	// message and the recovery, no shell nested inside a frame.
	r = e.do("GET", "/modules/matter-clock/tabs/matter", nil, append(e.as("staff"), "Accept", "text/html", "Sec-Fetch-Dest", "iframe")...)
	if r.code != http.StatusBadRequest || !strings.Contains(r.body, "A matter is missing") || strings.Contains(r.body, `<aside class="sidebar"`) {
		t.Fatalf("matter tab without matter in a frame: %d %s", r.code, r.body)
	}
	// A matter tab for a matter that doesn't exist: the matter page, not a raw 404.
	r = e.do("GET", "/modules/matter-clock/tabs/matter?matter_id=11111111-2222-3333-4444-555555555555", nil, append(e.as("staff"), nav...)...)
	if r.code != http.StatusNotFound || !strings.Contains(r.body, "Matter unavailable") || !strings.Contains(r.body, `/practice/matters`) {
		t.Fatalf("matter tab for a missing matter: %d %s", r.code, r.body)
	}

	// A module that isn't installed: the module page. Staff are told to ask an
	// administrator; an administrator gets the settings link.
	r = e.do("GET", "/modules/absent-module/tabs/hours", nil, append(e.as("staff"), nav...)...)
	if r.code != http.StatusNotFound || !strings.Contains(r.body, "Module unavailable") || !strings.Contains(r.body, "Ask your administrator") {
		t.Fatalf("uninstalled module tab (staff): %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/absent-module/tabs/hours", nil, append(e.as("admin"), nav...)...)
	if r.code != http.StatusNotFound || !strings.Contains(r.body, `/admin?tab=modules`) {
		t.Fatalf("uninstalled module tab (admin): %d %s", r.code, r.body)
	}
	// An unknown tab of an installed module: the not-found page.
	r = e.do("GET", "/modules/matter-clock/tabs/nope", nil, append(e.as("staff"), nav...)...)
	if r.code != http.StatusNotFound || !strings.Contains(r.body, "Page not found") {
		t.Fatalf("unknown tab: %d %s", r.code, r.body)
	}

	// A role-gated widget: the dashboard hides it from a role it doesn't name, and the
	// page refuses the same role instead of opening for whoever knows the address.
	r = e.do("GET", "/modules/matter-clock/widgets/hours", nil, append(e.as("staff"), nav...)...)
	if r.code != http.StatusForbidden || !strings.Contains(r.body, "Not available to your role") {
		t.Fatalf("role-gated widget (staff): %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/matter-clock/widgets/hours", nil, append(e.as("attorney"), nav...)...)
	if r.code != http.StatusOK || !strings.Contains(r.body, "/m/matter-clock/widget") {
		t.Fatalf("role-gated widget (attorney): %d %s", r.code, r.body)
	}
	// A role-gated quick-create link refuses the same way.
	r = e.do("GET", "/modules/matter-clock/quick/private-link", nil, append(e.as("staff"), nav...)...)
	if r.code != http.StatusForbidden || !strings.Contains(r.body, "Not available to your role") {
		t.Fatalf("role-gated quick create (staff): %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/matter-clock/quick/private-link", nil, append(e.as("attorney"), nav...)...)
	if r.code != http.StatusOK || !strings.Contains(r.body, "/m/matter-clock/phone") {
		t.Fatalf("role-gated quick create (attorney): %d %s", r.code, r.body)
	}

	// F01: the tab page refuses the roles the sidebar hides. The hours tab's widget
	// names attorney only, so staff, admin and accountant are out of it; the open
	// tab is case work, so the accountant is out and the firm people are in.
	r = e.do("GET", "/modules/matter-clock/tabs/hours", nil, append(e.as("staff"), nav...)...)
	if r.code != http.StatusForbidden || !strings.Contains(r.body, "Not available to your role") {
		t.Fatalf("role-gated tab (staff): %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/matter-clock/tabs/hours", nil, append(e.as("admin"), nav...)...)
	if r.code != http.StatusForbidden {
		t.Fatalf("role-gated tab (admin): %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/matter-clock/tabs/open", nil, append(e.as("accountant"), nav...)...)
	if r.code != http.StatusForbidden || !strings.Contains(r.body, "Not available to your role") {
		t.Fatalf("case-work tab (accountant): %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/matter-clock/tabs/open", nil, append(e.as("staff"), nav...)...)
	if r.code != http.StatusOK || !strings.Contains(r.body, "/m/matter-clock/tab") {
		t.Fatalf("case-work tab (staff): %d %s", r.code, r.body)
	}
	// The frame bridge refuses the same roles in JSON.
	r = e.do("GET", "/modules/matter-clock/tabs/hours/context-token", nil, e.as("staff")...)
	if r.code != http.StatusForbidden || r.json == nil {
		t.Fatalf("role-gated tab context token (staff): %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/matter-clock/tabs/open/context-token", nil, e.as("accountant")...)
	if r.code != http.StatusForbidden || r.json == nil {
		t.Fatalf("case-work tab context token (accountant): %d %s", r.code, r.body)
	}

	// Every other client keeps the JSON refusal: no Accept, no Sec-Fetch-Mode.
	r = e.do("GET", "/modules/matter-clock/tabs/matter", nil, e.as("staff")...)
	if r.code != http.StatusBadRequest || r.json == nil {
		t.Fatalf("matter tab without matter (json): %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/absent-module/tabs/hours", nil, e.as("staff")...)
	if r.code != http.StatusNotFound || r.json == nil {
		t.Fatalf("uninstalled module tab (json): %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/matter-clock/widgets/hours", nil, e.as("staff")...)
	if r.code != http.StatusForbidden || r.json == nil {
		t.Fatalf("role-gated widget (json): %d %s", r.code, r.body)
	}

	// A07 stays: a client portal user gets the plain 404 at the module screens, even
	// from a browser navigation.
	e.user("Cora Client", "cora@client.example", domain.RoleClient)
	r = e.do("GET", "/modules/matter-clock/tabs/hours", nil, append(e.as("client"), nav...)...)
	if r.code != http.StatusNotFound {
		t.Fatalf("client at a module tab: %d %s", r.code, r.body)
	}

	// A disabled module: the same module page, and enabling brings the tab back.
	if r := e.do("POST", "/api/v1/modules/matter-clock/disable", nil, e.as("admin")...); r.code != http.StatusOK {
		t.Fatalf("disable: %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/matter-clock/tabs/hours", nil, append(e.as("staff"), nav...)...)
	if r.code != http.StatusNotFound || !strings.Contains(r.body, "Module unavailable") || !strings.Contains(r.body, "installed or is disabled") {
		t.Fatalf("disabled module tab: %d %s", r.code, r.body)
	}
	if r := e.do("POST", "/api/v1/modules/matter-clock/enable", nil, e.as("admin")...); r.code != http.StatusOK {
		t.Fatalf("enable: %d %s", r.code, r.body)
	}
	r = e.do("GET", "/modules/matter-clock/tabs/open", nil, append(e.as("staff"), nav...)...)
	if r.code != http.StatusOK || !strings.Contains(r.body, "/m/matter-clock/tab") {
		t.Fatalf("re-enabled module tab: %d %s", r.code, r.body)
	}

	// The frame itself: a module that isn't answering or isn't installed says so in
	// the frame instead of a masked body. The API client keeps the answer it had
	// before: problem+json for a module that isn't installed, the proxy's own text
	// for one that is not answering.
	if err := e.rt.Stop(e.ctx, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	r = e.do("GET", "/m/matter-clock/tab", nil, "Accept", "text/html")
	if r.code != http.StatusBadGateway || !strings.Contains(r.body, "not answering") || !strings.Contains(r.body, "Try again") {
		t.Fatalf("frame of a stopped module: %d %s", r.code, r.body)
	}
	r = e.do("GET", "/m/matter-clock/tab", nil)
	if r.code != http.StatusBadGateway || !strings.Contains(r.body, "not answering") {
		t.Fatalf("frame of a stopped module (json): %d %s", r.code, r.body)
	}
	r = e.do("GET", "/m/absent-module/tab", nil, "Accept", "text/html")
	if r.code != http.StatusNotFound || !strings.Contains(r.body, "installed or is disabled") {
		t.Fatalf("frame of an uninstalled module: %d %s", r.code, r.body)
	}
	r = e.do("GET", "/m/absent-module/tab", nil)
	if r.code != http.StatusNotFound || r.json == nil {
		t.Fatalf("frame of an uninstalled module (json): %d %s", r.code, r.body)
	}
}
