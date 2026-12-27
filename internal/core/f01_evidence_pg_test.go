package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestF01RoleNavigationEvidence records the F01 acceptance navigation: the attorney,
// staff and accountant roles against one 18-module synthetic fixture whose modules carry
// DISTINCT capability profiles, so the sidebar each role is served really differs. For
// every visible sidebar entry it fetches the tab page and the module frame's own /m/ src,
// and records the blank/populated/no-result searches (with the scope choices each role is
// offered), the missing-context, permission and unavailable-module outcomes, the
// direct-URL enforcement probes around the sidebar, and the client portal's A07 exclusion.
//
// It asserts only the invariants that hold on every tree — the setup is sound, and a tab
// the sidebar shows never answers a refusal — so the same file records the pre-fix tree
// (F01_EVIDENCE_FILE=before.json) and the fixed tree (after.json) into
// docs/build/repair/f01-evidence/. The pre-fix and fixed trees differ in the RECORDED
// outcomes (who sees what, and what a direct URL answers), which is the evidence. Set
// TOGAVSU_EVIDENCE=1 to run it.
func TestF01RoleNavigationEvidence(t *testing.T) {
	if os.Getenv("TOGAVSU_EVIDENCE") == "" {
		t.Skip("set TOGAVSU_EVIDENCE=1 to record the F01 navigation evidence")
	}
	file := os.Getenv("F01_EVIDENCE_FILE")
	if file == "" {
		file = "f01-navigation.json"
	}
	x := newExt(t)
	ctx := context.Background()
	x.matter("Estate of F01 Evidence", "", nil)

	// The 18-module fixture: matter-clock plus 17 id-and-title variants of the sample
	// package, installed and approved the way an admin installs any local module. Each
	// variant carries a distinct capability profile (profileFor) so the derived sidebar
	// roles differ across the fixture. The runtime doubles run each module in this
	// process; nothing leaves the test.
	ids := []string{"matter-clock"}
	for i := 2; i <= 18; i++ {
		ids = append(ids, fmt.Sprintf("f01-fixture-%02d", i))
	}
	// The variant modules' frames load through a minimal in-process double. The sample
	// module's server verifies a context token at its own hardcoded id, so it serves only
	// its own frame; a variant's frame would be refused by that mismatch — a property of
	// the sample double, not of F01. matter-clock keeps the real sample server, so the
	// context-token flow is exercised end to end there. The variants' frames prove the
	// core's frame plumbing: the /m/ proxy reaches the module's server and the frame
	// answers every role the sidebar shows.
	for _, id := range ids[1:] {
		id := id
		x.rt.Serve(id, func(testkit.Module) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title></head><body><h1>%s</h1><p>The module frame loaded.</p></body></html>`, id, id)
			})
		})
	}
	profiles := map[string]string{"matter-clock": "case"}
	titles := map[string]string{"matter-clock": "Matter Clock"}
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	for idx, id := range ids {
		id, idx := id, idx
		if id != "matter-clock" {
			profiles[id] = profileFor(idx)
		}
		pkg := x.build(func(f map[string][]byte) {
			m := string(f[modules.ManifestFile])
			if id != "matter-clock" {
				m = strings.ReplaceAll(m, "matter-clock", id)
				m = strings.Replace(m, "title: Matter Clock", "title: Fixture "+id, 1)
				m = strings.Replace(m, samplePermissions, profilePermissions(profiles[id]), 1)
				if !strings.Contains(m, profilePermissions(profiles[id])) {
					t.Fatalf("fixture %s: the permissions block did not take", id)
				}
			}
			f[modules.ManifestFile] = []byte(m)
		})
		if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
			t.Fatalf("install %s: %s", id, problem)
		}
		x.approveOnTab(id)
		if id != "matter-clock" {
			titles[id] = "Fixture " + id
		}
	}

	// The viewers: the three staff roles the acceptance names, plus the client portal
	// user whose A07 exclusion the record classifies.
	portal, _ := enrollUser(t, x.app, x.srv.URL, x.admin, "Cora Client", "cora@f01.example", domain.RoleClient)
	roles := []struct {
		name string
		c    *client
	}{
		{"attorney", x.atty},
		{"staff", x.staff},
		{"accountant", x.acct},
	}

	// A browser navigation: the headers a real navigation carries.
	htmlNav := []string{"Accept", "text/html", "Sec-Fetch-Mode", "navigate"}

	type evCase struct {
		Role    string          `json:"role,omitempty"`
		Module  string          `json:"module,omitempty"`
		Case    string          `json:"case"`
		Path    string          `json:"path"`
		Code    int             `json:"code"`
		Loc     string          `json:"loc,omitempty"`
		Src     string          `json:"src,omitempty"`
		Markers map[string]bool `json:"markers,omitempty"`
	}
	markers := func(r resp, id string) map[string]bool {
		m := map[string]bool{}
		for name, want := range map[string]string{
			"context_page":    "A matter is missing",
			"permission_page": "Not available to your role",
			"module_page":     "Module unavailable",
			"matter_page":     "Matter unavailable",
			"notfound_page":   "Page not found",
			"retry":           "Try again",
			"in_shell":        `class="sidebar"`,
			"search_form":     `id="practice-search-q"`,
			"no_match":        "No matches for",
			"hit":             "Estate of F01",
			"framed":          "/m/" + id + "/",
		} {
			m[name] = strings.Contains(r.body, want)
		}
		// The scope choices the practice search form's picker offers this viewer.
		// Only the practice form counts: the shell header's own search select lists
		// every scope for every role (the dashboard's /search and /ui/search handle
		// it, and the search service enforces the roles behind it), so the record
		// looks only inside the practice form.
		if i := strings.Index(r.body, `id="practice-search-scope"`); i >= 0 {
			block := r.body[i:]
			if j := strings.Index(block, "</select>"); j >= 0 {
				block = block[:j]
			}
			for _, scope := range []string{"all", "matters", "people", "invoices", "files"} {
				m["form_scope_"+scope] = strings.Contains(block, `value="`+scope+`"`)
			}
		}
		if r.json != nil {
			m["problem_json"] = true
		}
		return m
	}
	// refusal reports whether r is a classified refusal page or a non-success answer.
	refusal := func(r resp) bool {
		if r.code != http.StatusOK {
			return true
		}
		for _, k := range []string{"permission_page", "module_page", "notfound_page", "context_page", "matter_page"} {
			if markers(r, "")[k] {
				return true
			}
		}
		return false
	}

	var iframeSrcRe = regexp.MustCompile(`src="(/m/[^"]+)"`)
	iframeSrc := func(body string) string {
		m := iframeSrcRe.FindStringSubmatch(body)
		if len(m) != 2 {
			return ""
		}
		return html.UnescapeString(m[1])
	}

	// The sidebar: the nav context and the dashboard shell each role is served, and the
	// module entries the role can see. On the pre-fix tree every entry is visible to
	// every staff role; on the fixed tree the entries carry their derived roles.
	side := map[string]any{}
	vis := map[string]map[string]bool{}
	for _, rr := range roles {
		nav := rr.c.must(http.StatusOK, "GET", "/api/v1/nav/context", nil)
		navSeen := map[string]bool{}
		labels := map[string]bool{}
		dash := rr.c.do("GET", "/", nil)
		for _, id := range ids {
			navSeen[id] = strings.Contains(nav.body, `"id":"`+id+`.hours"`)
			labels[id] = dash.code == http.StatusOK && strings.Contains(dash.body, titles[id])
		}
		vis[rr.name] = navSeen
		side[rr.name] = map[string]any{
			"dashboard":        evCase{Role: rr.name, Case: "dashboard", Path: "/", Code: dash.code, Loc: dash.loc},
			"nav_context_seen": navSeen,
			"sidebar_labels":   labels,
		}
	}
	// Setup sanity, true on every tree: the admin passes every profile, so the admin
	// sidebar shows the whole fixture. If this fails the fixture itself is unsound.
	adminNav := x.admin.must(http.StatusOK, "GET", "/api/v1/nav/context", nil)
	adminSeen := map[string]bool{}
	for _, id := range ids {
		adminSeen[id] = strings.Contains(adminNav.body, `"id":"`+id+`.hours"`)
		if !adminSeen[id] {
			t.Fatalf("admin sidebar hides %s: the fixture is unsound", id)
		}
	}
	adminDash := x.admin.do("GET", "/", nil)
	adminLabels := map[string]bool{}
	for _, id := range ids {
		adminLabels[id] = adminDash.code == http.StatusOK && strings.Contains(adminDash.body, titles[id])
	}
	side["admin"] = map[string]any{
		"dashboard":        evCase{Role: "admin", Case: "dashboard", Path: "/", Code: adminDash.code, Loc: adminDash.loc},
		"nav_context_seen": adminSeen,
		"sidebar_labels":   adminLabels,
	}

	// The frames: for every role, every module the sidebar shows, the tab page and the
	// module frame's own /m/ src inside it. A tab the sidebar shows must answer 200 with
	// its frame loading: that is the F01 guarantee this record proves. Then the
	// missing-context and unknown-tab outcomes staff reaches from a stale link.
	var frames []evCase
	visibleRefusals := 0
	note := func(ok bool) {
		if !ok {
			visibleRefusals++
		}
	}
	for _, rr := range roles {
		for _, id := range ids {
			if !vis[rr.name][id] {
				continue // the sidebar hides this module from this role
			}
			path := "/modules/" + id + "/tabs/hours"
			r := rr.c.do("GET", path, nil, htmlNav...)
			frames = append(frames, evCase{Role: rr.name, Module: id, Case: "visible_tab", Path: path, Code: r.code, Markers: markers(r, id)})
			note(!refusal(r))
			src := iframeSrc(r.body)
			if src == "" {
				frames = append(frames, evCase{Role: rr.name, Module: id, Case: "visible_frame_src", Path: path, Code: 0, Markers: map[string]bool{"no_frame": true}})
				note(false)
				continue
			}
			fr := rr.c.do("GET", src, nil, htmlNav...)
			frames = append(frames, evCase{Role: rr.name, Module: id, Case: "visible_frame", Path: src, Code: fr.code, Src: src, Markers: markers(fr, id)})
			note(!refusal(fr))
		}
	}
	for _, id := range ids {
		r := x.staff.do("GET", "/modules/"+id+"/tabs/matter", nil, htmlNav...)
		frames = append(frames, evCase{Role: "staff", Module: id, Case: "matter_tab_no_context", Path: "/modules/" + id + "/tabs/matter", Code: r.code, Markers: markers(r, id)})
		r = x.staff.do("GET", "/modules/"+id+"/tabs/nope", nil, htmlNav...)
		frames = append(frames, evCase{Role: "staff", Module: id, Case: "unknown_tab", Path: "/modules/" + id + "/tabs/nope", Code: r.code, Markers: markers(r, id)})
	}
	if visibleRefusals != 0 {
		t.Fatalf("%d visible sidebar entries answered a refusal or a failed frame", visibleRefusals)
	}

	// The searches: blank, populated and no-result for each role, with the scope choices
	// each is offered, then the scope a role may not search, then the two clients the A07
	// gate keeps out.
	search := map[string]any{}
	for _, rr := range roles {
		cases := map[string]evCase{}
		for _, q := range []struct{ name, path string }{
			{"blank", "/practice/search"},
			{"populated", "/practice/search?q=Estate"},
			{"no_result", "/practice/search?q=zzqqxx"},
		} {
			r := rr.c.do("GET", q.path, nil)
			cases[q.name] = evCase{Role: rr.name, Case: q.name, Path: q.path, Code: r.code, Markers: markers(r, "")}
		}
		search[rr.name] = cases
	}
	clientSearch := portal.do("GET", "/practice/search?q=Estate", nil)
	anon := newClient(t, x.srv.URL)
	anonSearch := anon.do("GET", "/practice/search", nil)

	// Role enforcement stays: direct-URL probes around the sidebar. The probes aim at
	// modules by capability profile, picked from the fixture's own profile map: the
	// books probe goes to a books-profile module (open to admin and accountant only),
	// the admin probe to an admin-profile module (admin only), and matter-clock is the
	// case profile (admin, attorney, staff). The pre-fix tree answers these with the
	// page itself; the fixed tree refuses the roles the sidebar hides, before the query
	// is even considered.
	firstWith := func(profile string) string {
		for _, id := range ids {
			if profiles[id] == profile {
				return id
			}
		}
		t.Fatalf("the fixture carries no %s-profile module", profile)
		return ""
	}
	booksID, adminID := firstWith("books"), firstWith("admin")
	var enforcement []evCase
	probe := func(c *client, name, path string, hdr ...string) {
		r := c.do("GET", path, nil, hdr...)
		enforcement = append(enforcement, evCase{Case: name, Path: path, Code: r.code, Loc: r.loc, Markers: markers(r, "")})
	}
	probe(x.acct, "accountant_direct_case_tab", "/modules/matter-clock/tabs/hours", htmlNav...)
	probe(x.staff, "staff_direct_books_tab", "/modules/"+booksID+"/tabs/hours", htmlNav...)
	probe(x.atty, "attorney_direct_admin_tab", "/modules/"+adminID+"/tabs/hours", htmlNav...)
	probe(x.admin, "admin_direct_admin_tab", "/modules/"+adminID+"/tabs/hours", htmlNav...)
	probe(x.acct, "accountant_search_matters_scope", "/practice/search?scope=matters")
	probe(x.acct, "accountant_search_matters_blank", "/practice/search")
	probe(x.staff, "staff_at_module_settings", "/admin?tab=modules")
	probe(x.acct, "accountant_at_matters", "/practice/matters")
	probe(portal, "client_at_case_tab", "/modules/matter-clock/tabs/hours", htmlNav...)
	probe(portal, "client_at_search", "/practice/search?q=Estate", htmlNav...)
	// The frame bridge refuses the same hidden role in JSON: staff may not open the
	// books tab, so its context-token route refuses too. matter-clock stays open to
	// staff, so its bridge answers there (recorded, not refused).
	bridge := x.staff.do("GET", "/modules/"+booksID+"/tabs/hours/context-token", nil)
	enforcement = append(enforcement, evCase{Case: "staff_books_tab_context_token", Path: "/modules/" + booksID + "/tabs/hours/context-token", Code: bridge.code, Markers: markers(bridge, "")})
	bridge = x.staff.do("GET", "/modules/matter-clock/tabs/hours/context-token", nil)
	enforcement = append(enforcement, evCase{Case: "staff_case_tab_context_token", Path: "/modules/matter-clock/tabs/hours/context-token", Code: bridge.code, Markers: markers(bridge, "")})

	// The unavailable module: the last fixture stops answering, then is disabled. A frame
	// of a module that stopped answering is a visible failure, never a masked 200.
	var unavailable []evCase
	last := "f01-fixture-18"
	if err := x.rt.Stop(ctx, last); err != nil {
		t.Fatal(err)
	}
	r := x.staff.do("GET", "/m/"+last+"/tab", nil, htmlNav...)
	unavailable = append(unavailable, evCase{Role: "staff", Module: last, Case: "frame_of_stopped_module", Path: "/m/" + last + "/tab", Code: r.code, Markers: markers(r, last)})
	if r.code == http.StatusOK {
		t.Fatalf("frame of a stopped module answered 200: the failure is masked")
	}
	r = x.staff.do("GET", "/m/"+last+"/tab", nil)
	unavailable = append(unavailable, evCase{Role: "staff", Module: last, Case: "frame_of_stopped_module_json", Path: "/m/" + last + "/tab", Code: r.code, Markers: markers(r, last)})
	if r := x.admin.do("POST", "/api/v1/modules/"+last+"/disable", nil); r.code/100 != 2 {
		t.Fatalf("disable %s: %d %s", last, r.code, r.body)
	}
	r = x.staff.do("GET", "/modules/"+last+"/tabs/hours", nil, htmlNav...)
	unavailable = append(unavailable, evCase{Role: "staff", Module: last, Case: "tab_of_disabled_module", Path: "/modules/" + last + "/tabs/hours", Code: r.code, Markers: markers(r, last)})
	r = x.admin.do("GET", "/modules/"+last+"/tabs/hours", nil, htmlNav...)
	unavailable = append(unavailable, evCase{Role: "admin", Module: last, Case: "tab_of_disabled_module_admin", Path: "/modules/" + last + "/tabs/hours", Code: r.code, Markers: markers(r, last)})

	out := map[string]any{
		"generated_by": "TestF01RoleNavigationEvidence",
		"fixture": map[string]any{
			"modules":  ids,
			"profiles": profiles,
			"note":     "matter-clock plus 17 id-and-title variants of the sample package, each with a distinct capability profile (case=matters:read, books=books:read, admin=modules:read, open=events:read only): synthetic and disposable, local runtime doubles only",
		},
		"sidebar":               side,
		"frames":                frames,
		"visible_tab_guarantee": map[string]any{"refusals_in_visible_tabs": visibleRefusals},
		"search":                search,
		"client_excluded": []evCase{
			{Role: "client", Case: "search", Path: "/practice/search?q=Estate", Code: clientSearch.code},
			{Role: "client", Case: "signed_out_search", Path: "/practice/search", Code: anonSearch.code, Loc: anonSearch.loc},
		},
		"role_enforcement": enforcement,
		"unavailable":      unavailable,
		"exclusions": []string{
			"client portal users get the A07 404 at every /modules/ and /practice/ screen; no classified page is drawn for them",
			"the JSON search API keeps its 400 for a query shorter than the minimum; only the screen offers the form",
			"a failed /m/ proxy answer for a non-HTML client keeps the pre-fix text (the proxy's own refusal), not problem+json",
			"phone item and banner pages stay JSON-only; they have no screen refusal kind",
			"the frame bridge's context-token route and the widget context-token route are API calls, not screens; the tab context-token refuses a hidden role in JSON",
		},
	}
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join("..", "..", "docs", "build", "repair", "f01-evidence")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("evidence written to docs/build/repair/f01-evidence/%s", file)
}

// samplePermissions is the matter-clock manifest's permissions block, replaced per fixture
// to give each module a distinct capability profile.
const samplePermissions = `permissions:
  - scope: matters:read
    reason: Show each matter's name and its monthly target.
  - scope: time:read
    reason: Add up the hours worked on each matter this month.
  - scope: events:read
    reason: Hear about new time entries and matters.
`

// profileFor names the capability profile of the fixture at idx (0 is matter-clock).
// The cycle gives the fixture a spread of derived sidebar roles: case work reaches the
// firm people, books the accountant's ledger, modules:read the admin alone, and an
// events-only manifest narrows nothing.
func profileFor(idx int) string {
	return []string{"books", "admin", "open", "case"}[idx%4]
}

// profilePermissions is the manifest permissions block of one capability profile. The
// sample manifest subscribes to events, and an events subscription needs the
// events:read permission, so every profile carries it; events:read narrows no role, so
// the derived sidebar roles stay those of the profile's own scope.
func profilePermissions(name string) string {
	switch name {
	case "books":
		return `permissions:
  - scope: books:read
    reason: Read the ledger for the books widget.
  - scope: events:read
    reason: Hear about new time entries and matters.
`
	case "admin":
		return `permissions:
  - scope: modules:read
    reason: List the installed modules.
  - scope: events:read
    reason: Hear about new time entries and matters.
`
	case "open":
		return `permissions:
  - scope: events:read
    reason: Hear about firm events.
`
	default: // case
		return samplePermissions
	}
}
