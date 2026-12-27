package core

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/api"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestA07ClientStaffScreenPolicy is the A07 regression: a client-only user sees the
// portal and the items shared with them, and no staff screen, staff control or mail
// queue. Staff, attorneys, accountants and admins keep the staff screens.
func TestA07ClientStaffScreenPolicy(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]),
			"  - id: hours\n    title: Matter Clock\n    placement: home\n    path: /tab\n",
			"  - id: hours\n    title: Matter Clock\n    placement: home\n    path: /tab\n"+
				"  - id: unfiled\n    title: Unfiled email\n    placement: home\n    path: /tab\n", 1))
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("matter-clock")

	matter, contact := x.matter("A07 Estate of Hale", "hale.client@example.test", nil)
	other, otherContact := x.matter("A07 Other Estate", "other.hale@example.test", nil)
	x.timeEntry(matter, 10, 300_00)
	x.timeEntry(other, 4, 200_00)
	inv := sendInvoice(t, x.fin, matter)
	otherInv := sendInvoice(t, x.fin, other)
	shared := x.upload(x.staff, matter, "hale-shared.txt", "text/plain", []byte("Synthetic shared letter"), map[string]any{"shared_with_client": true})
	sharedID := str(t, shared, "id")
	secret := x.upload(x.staff, matter, "hale-firm-only.txt", "text/plain", []byte("Synthetic firm-only note"), nil)
	secretID := str(t, secret, "id")

	cliKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Hale Client", "hale.client@example.test", domain.ID(contact), domain.RoleClient)
	cli := wrapClient(cliKit)
	otherKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Other Hale", "other.hale@example.test", domain.ID(otherContact), domain.RoleClient)
	otherCli := wrapClient(otherKit)

	staffScreens := []string{
		"/practice/matters",
		"/practice/matters/" + matter,
		"/practice/areas",
		"/practice/contacts",
		"/practice/contacts/new",
		"/practice/notes",
		"/practice/search?q=Hale",
		"/billing",
		"/billing/invoices",
		"/billing/time",
		"/billing/payments",
		"/calendar",
		"/trust/ledger",
		"/files/admin/storage",
		"/modules/matter-clock/tabs/hours",
		"/modules/matter-clock/tabs/unfiled",
		"/admin",
		"/search",
	}
	for _, path := range staffScreens {
		r := cli.do("GET", path, nil)
		if r.code != http.StatusNotFound {
			t.Errorf("client GET %s: %d, want 404; body %.240s", path, r.code, r.body)
		}
		for _, leak := range []string{"A07 Estate of Hale", "A07 Other Estate", "Unfiled email", "New person", `class="sidebar"`, "hale-firm-only"} {
			if strings.Contains(r.body, leak) {
				t.Errorf("client GET %s leaked %q", path, leak)
			}
		}
	}

	home := cli.do("GET", "/home", nil)
	if home.code != http.StatusSeeOther || !strings.Contains(home.loc, "/portal") {
		t.Fatalf("client /home: %d loc=%q", home.code, home.loc)
	}

	portal := cli.do("GET", "/portal", nil)
	if portal.code != http.StatusOK && portal.code != http.StatusSeeOther {
		t.Fatalf("client portal: %d %s", portal.code, portal.body)
	}
	if strings.Contains(portal.body, `class="sidebar"`) || strings.Contains(portal.body, "Unfiled email") {
		t.Fatalf("portal showed staff chrome or mail: %s", portal.body)
	}

	page := cli.must(http.StatusOK, "GET", "/billing/invoices/"+inv, nil)
	if !strings.Contains(page.body, "Invoice") {
		t.Fatalf("client invoice page: %s", page.body)
	}
	pdf := cli.must(http.StatusOK, "GET", "/billing/invoices/"+inv+"/pdf", nil)
	if pdf.code != http.StatusOK || len(pdf.body) == 0 {
		t.Fatalf("client invoice PDF: %d len=%d", pdf.code, len(pdf.body))
	}
	for _, staffOnly := range []string{"Edit history", "Void this invoice", "Internal notes"} {
		if strings.Contains(page.body, staffOnly) {
			t.Errorf("client invoice page leaked %q", staffOnly)
		}
	}
	if r := cli.do("GET", "/billing/invoices/"+otherInv, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("client opened another client's invoice: %d %s", r.code, r.body)
	}
	if r := otherCli.do("GET", "/billing/invoices/"+inv, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("other client opened Hale invoice: %d %s", r.code, r.body)
	}
	cli.must(http.StatusOK, "GET", "/api/v1/invoices/"+inv, nil)
	if r := cli.do("GET", "/api/v1/invoices/"+otherInv, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("client API read another invoice: %d %s", r.code, r.body)
	}

	files := cli.must(http.StatusOK, "GET", "/practice/matters/"+matter+"/files", nil)
	if !strings.Contains(files.body, "hale-shared.txt") {
		t.Fatalf("client files tab missing shared file: %s", files.body)
	}
	if strings.Contains(files.body, "hale-firm-only.txt") {
		t.Fatal("client files tab showed a firm-only file")
	}
	for _, staffOnly := range []string{"Move to trash", "Keep as a record", "/files/" + sharedID + "/edit", ">Edit<", `id="pick"`, `id="upload"`, `data-panel="upload"`} {
		if strings.Contains(files.body, staffOnly) {
			t.Errorf("client files tab leaked %q", staffOnly)
		}
	}
	sharedPage := cli.must(http.StatusOK, "GET", "/files/"+sharedID, nil)
	if !strings.Contains(sharedPage.body, "hale-shared.txt") {
		t.Fatalf("client shared file page: %s", sharedPage.body)
	}
	if !strings.Contains(sharedPage.body, "Download") {
		t.Fatalf("client shared file page lost download: %s", sharedPage.body)
	}
	for _, staffOnly := range []string{"Move to trash", "Keep as a record", "/files/" + sharedID + "/edit", ">Edit<", "Rename", "Set status"} {
		if strings.Contains(sharedPage.body, staffOnly) {
			t.Errorf("client shared file page leaked %q", staffOnly)
		}
	}
	staffFiles := x.staff.must(http.StatusOK, "GET", "/practice/matters/"+matter+"/files", nil)
	if !strings.Contains(staffFiles.body, "Move to trash") || !strings.Contains(staffFiles.body, "Keep as a record") || !strings.Contains(staffFiles.body, `id="pick"`) {
		t.Fatalf("staff files tab lost staff controls: %s", staffFiles.body)
	}
	staffShared := x.staff.must(http.StatusOK, "GET", "/files/"+sharedID, nil)
	if !strings.Contains(staffShared.body, "/files/"+sharedID+"/edit") {
		t.Fatalf("staff shared file page lost Edit: %s", staffShared.body)
	}
	if r := cli.do("GET", "/files/"+secretID, nil); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
		t.Errorf("client opened firm-only file: %d %s", r.code, r.body)
	}
	cli.must(http.StatusForbidden, "GET", "/files/"+sharedID+"/edit", nil)
	cli.must(http.StatusForbidden, "GET", "/pasu/notices", nil)

	list := cli.must(http.StatusOK, "GET", "/api/v1/matters", nil)
	if !strings.Contains(list.body, matter) || strings.Contains(list.body, other) {
		t.Fatalf("client matter API scope: %s", list.body)
	}

	for _, who := range []*client{x.admin, x.atty, x.staff} {
		who.must(http.StatusOK, "GET", "/practice/matters", nil)
		who.must(http.StatusOK, "GET", "/practice/areas", nil)
		who.must(http.StatusOK, "GET", "/practice/contacts/new", nil)
		who.must(http.StatusOK, "GET", "/billing/invoices", nil)
		who.must(http.StatusOK, "GET", "/modules/matter-clock/tabs/unfiled", nil)
		who.must(http.StatusOK, "GET", "/practice/matters/"+matter, nil)
	}
	x.acct.must(http.StatusOK, "GET", "/billing/invoices", nil)
	x.admin.must(http.StatusOK, "GET", "/files/admin/storage", nil)
	x.admin.must(http.StatusOK, "GET", "/admin", nil)

	staffInv := x.staff.must(http.StatusOK, "GET", "/billing/invoices/"+inv, nil)
	if !strings.Contains(staffInv.body, "Edit history") {
		t.Fatalf("staff invoice page lost history: %s", staffInv.body)
	}
	unfiled := x.staff.must(http.StatusOK, "GET", "/modules/matter-clock/tabs/unfiled", nil)
	if !strings.Contains(unfiled.body, "/m/matter-clock/") {
		t.Fatalf("staff unfiled tab: %s", unfiled.body)
	}
}

// TestA07ClientRefusedReplacedStaffScreens checks that core applies the client
// staff-screen gate before forwarding a replaced billing or calendar URL.
// The gate runs for every replaceable-domain request, and forwarding uses the
// same resolved replacement, so a concurrent activation cannot skip the gate.
func TestA07ClientRefusedReplacedStaffScreens(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))

	matter, contact := x.matter("A07 Replace Estate", "replace.client@example.test", nil)
	x.timeEntry(matter, 10, 300_00)
	inv := sendInvoice(t, x.fin, matter)
	cliKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Replace Client", "replace.client@example.test", domain.ID(contact), domain.RoleClient)
	cli := wrapClient(cliKit)

	calendar, _ := extCalendarModule(t)
	x.rt.Handle("calendar-plus", calendar)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extCalendarManifest))); problem != "" {
		t.Fatalf("install calendar-plus: %s", problem)
	}
	x.approveOnTab("calendar-plus")
	if notice, problem := x.tabForm(x.admin, "domain", url.Values{"domain": {"calendar"}, "module_id": {"calendar-plus"}}, nil); problem != "" || !strings.Contains(notice, "calendar") {
		t.Fatalf("switch calendar: %q %q", notice, problem)
	}

	timeMod := extTimeReplaceModule(t)
	x.rt.Handle("time-plus", timeMod)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extTimeManifest))); problem != "" {
		t.Fatalf("install time-plus: %s", problem)
	}
	x.approveOnTab("time-plus")
	if notice, problem := x.tabForm(x.admin, "domain", url.Values{"domain": {"time"}, "module_id": {"time-plus"}}, nil); problem != "" || !strings.Contains(notice, "time") {
		t.Fatalf("switch time: %q %q", notice, problem)
	}

	for _, path := range []string{"/calendar", "/billing", "/billing/invoices"} {
		beforeCal := len(x.rt.Paths("calendar-plus"))
		beforeTime := len(x.rt.Paths("time-plus"))
		r := cli.do("GET", path, nil)
		if r.code != http.StatusNotFound {
			t.Errorf("client GET replaced %s: %d, want 404; body %.240s", path, r.code, r.body)
		}
		if strings.Contains(r.body, "calendar-plus") || strings.Contains(r.body, "time-plus") || strings.Contains(r.body, "served_by") {
			t.Errorf("client GET replaced %s reached the replacement module: %s", path, r.body)
		}
		if got := x.rt.Paths("calendar-plus"); len(got) != beforeCal {
			t.Errorf("client GET %s forwarded to calendar-plus: %v", path, got[beforeCal:])
		}
		if got := x.rt.Paths("time-plus"); len(got) != beforeTime {
			t.Errorf("client GET %s forwarded to time-plus: %v", path, got[beforeTime:])
		}
	}

	if r := x.staff.must(http.StatusOK, "GET", "/calendar", nil); r.json["served_by"] != "calendar-plus" {
		t.Fatalf("staff replaced calendar: %s", r.body)
	}
	if r := x.staff.must(http.StatusOK, "GET", "/billing/invoices", nil); r.json["served_by"] != "time-plus" {
		t.Fatalf("staff replaced billing: %s", r.body)
	}

	beforeTime := len(x.rt.Paths("time-plus"))
	invPage := cli.do("GET", "/billing/invoices/"+inv, nil)
	if invPage.code == http.StatusNotFound {
		t.Fatalf("client linked invoice refused after billing replacement: %d %s", invPage.code, invPage.body)
	}
	if got := x.rt.Paths("time-plus"); len(got) == beforeTime {
		t.Fatalf("client linked invoice was not forwarded to the billing replacement")
	}
	portal := cli.do("GET", "/portal", nil)
	if portal.code != http.StatusOK && portal.code != http.StatusSeeOther {
		t.Fatalf("client portal after replacement: %d %s", portal.code, portal.body)
	}
}

// TestA07TemporaryPasswordRedirectsStaffDomainScreens checks that a client signed in
// with a temporary password is sent to /portal/security before the staff-screen 404
// and before any replacement module sees /calendar, /billing/invoices or /trust/ledger.
func TestA07TemporaryPasswordRedirectsStaffDomainScreens(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))

	_, contact := x.matter("A07 Temp Estate", "temp.client@example.test", nil)
	grant := x.staff.must(http.StatusOK, "POST", "/api/v1/client-access", map[string]any{"contact_id": contact})
	userID := str(t, grant.json, "user_id")
	pw := str(t, x.staff.must(http.StatusOK, "POST", "/api/v1/client-access/"+userID+"/temporary-password", nil).json, "temporary_password")
	portal := newClient(t, x.srv.URL)
	login := portal.must(http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{
		"email": "temp.client@example.test", "password": pw,
	})
	if str(t, login.json, "status") != "authenticated" {
		t.Fatalf("temporary password sign-in: %s", login.body)
	}
	portal.csrf = str(t, login.json, "csrf_token")

	paths := []string{"/calendar", "/billing/invoices", "/trust/ledger"}
	assertPasswordRedirect := func(when string) {
		t.Helper()
		for _, path := range paths {
			r := portal.do("GET", path, nil)
			if r.code != http.StatusSeeOther || r.loc != "/portal/security" {
				t.Errorf("%s GET %s: %d loc=%q, want 303 /portal/security; body %.240s", when, path, r.code, r.loc, r.body)
			}
		}
	}
	assertPasswordRedirect("no replacement")

	calendar, _ := extCalendarModule(t)
	x.rt.Handle("calendar-plus", calendar)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extCalendarManifest))); problem != "" {
		t.Fatalf("install calendar-plus: %s", problem)
	}
	x.approveOnTab("calendar-plus")
	if notice, problem := x.tabForm(x.admin, "domain", url.Values{"domain": {"calendar"}, "module_id": {"calendar-plus"}}, nil); problem != "" || !strings.Contains(notice, "calendar") {
		t.Fatalf("switch calendar: %q %q", notice, problem)
	}

	timeMod := extTimeReplaceModule(t)
	x.rt.Handle("time-plus", timeMod)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extTimeManifest))); problem != "" {
		t.Fatalf("install time-plus: %s", problem)
	}
	x.approveOnTab("time-plus")
	if notice, problem := x.tabForm(x.admin, "domain", url.Values{"domain": {"time"}, "module_id": {"time-plus"}}, nil); problem != "" || !strings.Contains(notice, "time") {
		t.Fatalf("switch time: %q %q", notice, problem)
	}

	trustMod := extTrustReplaceModule(t)
	x.rt.Handle("trust-plus", trustMod)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extTrustManifest))); problem != "" {
		t.Fatalf("install trust-plus: %s", problem)
	}
	x.approveOnTab("trust-plus")
	if notice, problem := x.tabForm(x.admin, "domain", url.Values{"domain": {"trust"}, "module_id": {"trust-plus"}}, nil); problem != "" || !strings.Contains(notice, "trust") {
		t.Fatalf("switch trust: %q %q", notice, problem)
	}

	before := map[string]int{
		"calendar-plus": len(x.rt.Paths("calendar-plus")),
		"time-plus":     len(x.rt.Paths("time-plus")),
		"trust-plus":    len(x.rt.Paths("trust-plus")),
	}
	assertPasswordRedirect("replacement active")
	for _, module := range []string{"calendar-plus", "time-plus", "trust-plus"} {
		if got := x.rt.Paths(module); len(got) != before[module] {
			t.Errorf("temporary-password client forwarded to %s: %v", module, got[before[module]:])
		}
	}
}

// TestA07StaffBannerAdminOnly is the CORE-34 contract: listing staff banners is admin-only
// for browser sessions as well as bearer callers.
func TestA07StaffBannerAdminOnly(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Serve("banner-mod", func(m testkit.Module) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("banner"))
		})
	})
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = patchManifest(f[modules.ManifestFile], "banner-mod", "Banner",
			"  - scope: banner:show\n    reason: Staff banner.\n",
			"staff_banner:\n  path: /banner\n  height: 40\n")
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("banner-mod")

	matter, contact := x.matter("A07 Banner Estate", "banner.client@example.test", nil)
	_ = matter
	cliKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Banner Client", "banner.client@example.test", domain.ID(contact), domain.RoleClient)
	cli := wrapClient(cliKit)

	if r := cli.do("GET", "/api/v1/modules/banners", nil); r.code != http.StatusForbidden {
		t.Errorf("client session GET banners: %d %s", r.code, r.body)
	}
	if r := x.staff.do("GET", "/api/v1/modules/banners", nil); r.code != http.StatusForbidden {
		t.Errorf("staff session GET banners: %d %s", r.code, r.body)
	}
	if r := x.atty.do("GET", "/api/v1/modules/banners", nil); r.code != http.StatusForbidden {
		t.Errorf("attorney session GET banners: %d %s", r.code, r.body)
	}
	list := x.admin.must(http.StatusOK, "GET", "/api/v1/modules/banners", nil)
	if !strings.Contains(list.body, "banner-mod") {
		t.Fatalf("admin banners: %s", list.body)
	}
}

func extTimeReplaceModule(t *testing.T) http.Handler {
	t.Helper()
	return extDomainReplaceModule(t, modules.DomainTime, "time-plus")
}

const extTrustManifest = `id: trust-plus
name: Trust Plus
version: "1.0.0"
author: Synthetic author
container:
  image: ghcr.io/example/trust-plus
  digest: sha256:4444444444444444444444444444444444444444444444444444444444444444
  port: 8080
permissions:
  - scope: matters:read
replaces: trust
emits: [trust.flag_raised]
`

func extTrustReplaceModule(t *testing.T) http.Handler {
	t.Helper()
	return extDomainReplaceModule(t, modules.DomainTrust, "trust-plus")
}

func extDomainReplaceModule(t *testing.T, d, servedBy string) http.Handler {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(api.OpenAPI, &spec); err != nil {
		t.Fatal(err)
	}
	paths := map[string]map[string]json.RawMessage{}
	for p, ops := range spec.Paths {
		if modules.DomainOf(p) == d {
			paths[p] = ops
		}
	}
	doc, _ := json.Marshal(map[string]any{"openapi": "3.1.0", "paths": paths})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/openapi.json" {
			_, _ = w.Write(doc)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "served_by": servedBy, "path": r.URL.Path})
	})
}

func sendInvoice(t *testing.T, f *fin, matter string) string {
	t.Helper()
	drafts := items(t, f.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))
	id := drafts[0]["id"].(string)
	f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/approve", nil)
	f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/send", map[string]any{"deliver": "file"})
	return id
}
