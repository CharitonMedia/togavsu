package core

import (
	"crypto/ed25519"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// moduleState is what module id's card on the Modules tab says it is doing.
func moduleState(x *ext, id string) string {
	x.t.Helper()
	_, card, ok := strings.Cut(x.admin.must(http.StatusOK, "GET", "/admin?tab=modules", nil).body, `<li class="mod-card" id="module-`+id+`">`)
	if !ok {
		return ""
	}
	card, _, _ = strings.Cut(card, "</li>")
	if m := regexp.MustCompile(`<span class="mod-pill[^>]*>([^<]+)<`).FindStringSubmatch(card); m != nil {
		return m[1]
	}
	return ""
}

// waitState waits for a background setup to bring module id's card to want.
func waitState(x *ext, id, want string) {
	x.t.Helper()
	got := ""
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if got = moduleState(x, id); got == want {
			return
		}
	}
	x.t.Fatalf("%s is %q, want %q", id, got, want)
}

var planField = regexp.MustCompile(`name="plan" value="([0-9a-f]+)"`)

// yes reads the page that asks for the approval of ids and returns its form, everything
// ticked.
func yes(x *ext, query string) url.Values {
	x.t.Helper()
	body := x.admin.must(http.StatusOK, "GET", "/admin/modules/add?"+query, nil).body
	plan := planField.FindStringSubmatch(body)
	if plan == nil {
		x.t.Fatalf("no plan on the page: %s", body)
	}
	v := url.Values{"plan": {plan[1]}, "from": {"add"}}
	for _, m := range regexp.MustCompile(`<input type="(hidden|checkbox)" name="(shown|id|optional|allow)" value="([^"]+)"( checked)?`).FindAllStringSubmatch(body, -1) {
		if m[1] == "hidden" || m[4] != "" {
			v.Add(m[2], m[3])
		}
	}
	return v
}

// One yes on one page installs several modules in the background, one after another; an
// unticked one stays out, a refused optional permission stays refused, and a plan that
// changed since the page was drawn installs nothing.
func TestModulesOneYesInstallsSeveral(t *testing.T) {
	x := newExt(t)
	addr, call, authorKey, keyID := publishCatalog(t)
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/modules.marketplace_address", map[string]any{"value": addr})

	all := yes(x, "all=1")
	if len(all["shown"]) != 3 || len(all["id"]) != 3 {
		t.Fatalf("the page offers %v", all)
	}
	if r := x.staff.do("GET", "/admin/modules/add?all=1", nil); r.code != http.StatusForbidden {
		t.Fatalf("staff opened the approval page: %d", r.code)
	}
	if _, problem := x.tabForm(x.staff, "setup", all, nil); problem == "" || x.count(`SELECT COUNT(*) FROM core.modules`) != 0 {
		t.Fatal("staff installed modules")
	}

	pick := url.Values{"plan": all["plan"], "from": all["from"], "shown": all["shown"], "optional": all["optional"], "allow": all["allow"], "id": {"matter-clock", "mod-alpha"}}
	notice, problem := x.tabForm(x.admin, "setup", pick, nil)
	if problem != "" || !strings.Contains(notice, "2 modules") {
		t.Fatalf("yes: %q %q", notice, problem)
	}
	for _, id := range []string{"matter-clock", "mod-alpha"} {
		waitState(x, id, "Running")
	}
	if n := x.count(`SELECT COUNT(*) FROM core.modules`); n != 2 || moduleState(x, "mod-beta") != "" {
		t.Fatalf("%d modules installed, want the two that were ticked", n)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.module_permissions WHERE decision <> 'approved'`); n != 0 {
		t.Fatalf("%d permissions left undecided", n)
	}

	// A page drawn before a new version came out approves nothing.
	publishMatterClockVersion(t, call, authorKey, keyID, "1.1.0")
	old := yes(x, "id=matter-clock&id=mod-beta")
	publishMatterClockVersion(t, call, authorKey, keyID, "1.2.0")
	if _, problem := x.tabForm(x.admin, "setup", old, nil); !strings.Contains(problem, "changed since this page was drawn") {
		t.Fatalf("an outdated page answered %q", problem)
	}
	if moduleState(x, "mod-beta") != "" {
		t.Fatal("an outdated page installed a module")
	}

	// The newer version is offered on the tab and takes one yes too.
	if _, problem := x.tabForm(x.admin, "setup", yes(x, "id=matter-clock"), nil); problem != "" {
		t.Fatal(problem)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		v, err := x.app.Modules.Get(t.Context(), x.adminP(), "matter-clock")
		if err == nil && v.Version == "1.2.0" && v.Startup == modules.StartupRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("update: %+v %v", v, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The same in one API call, as an agent makes it, with progress to read.
func TestModulesSetupOverAPI(t *testing.T) {
	x := newExt(t)
	addr, _, _, _ := publishCatalog(t)
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/modules.marketplace_address", map[string]any{"value": addr})
	plan := x.admin.must(http.StatusOK, "GET", "/api/v1/modules/setup-plan?all=true", nil).json
	if list, _ := plan["modules"].([]any); len(list) != 3 {
		t.Fatalf("plan: %v", plan)
	}
	if r := x.staff.do("POST", "/api/v1/modules/setup", map[string]any{"all": true}); r.code != http.StatusForbidden {
		t.Fatalf("staff setup: %d", r.code)
	}
	if r := x.admin.do("POST", "/api/v1/modules/setup", map[string]any{"modules": []string{"mod-alpha"}, "plan_id": plan["id"]}); r.code != http.StatusConflict {
		t.Fatalf("another plan's id: %d %s", r.code, r.body)
	}
	if r := x.admin.do("POST", "/api/v1/modules/setup", map[string]any{"modules": []string{"mod-alpha"}, "decline": map[string][]string{"mod-alpha": {"matters:read"}}}); r.code != http.StatusUnprocessableEntity && r.code != http.StatusBadRequest {
		t.Fatalf("declining a required permission: %d %s", r.code, r.body)
	}
	x.admin.must(http.StatusAccepted, "POST", "/api/v1/modules/setup", map[string]any{"all": true, "plan_id": plan["id"]})
	for _, id := range []string{"matter-clock", "mod-alpha", "mod-beta"} {
		waitState(x, id, "Running")
	}
	jobs := items(t, x.admin.must(http.StatusOK, "GET", "/api/v1/modules/setup", nil))
	if len(jobs) != 3 {
		t.Fatalf("jobs: %v", jobs)
	}
	for _, j := range jobs {
		if j["state"] != modules.JobDone || j["message"] != "" {
			t.Fatalf("job: %v", j)
		}
	}
}

// An install that was cut off after its permissions were saved shows as unfinished, with
// a button that finishes it.
func TestModulesCutOffInstallCanBeFinished(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.installSample()
	if _, err := x.app.Pool.ExecContext(t.Context(), `UPDATE core.modules SET status = 'awaiting_approval', enabled = 0 WHERE id = 'matter-clock'`); err != nil {
		t.Fatal(err)
	}
	if got := moduleState(x, "matter-clock"); got != "Install not finished" {
		t.Fatalf("card says %q", got)
	}
	if page := x.admin.must(http.StatusOK, "GET", "/admin/modules/matter-clock", nil).body; !strings.Contains(page, ">Finish installing</button>") {
		t.Fatal("no button to finish the install")
	}
	if _, problem := x.tabForm(x.admin, "setup", yes(x, "id=matter-clock"), nil); problem != "" {
		t.Fatal(problem)
	}
	waitState(x, "matter-clock", "Running")
}

// A saved secret never reaches the page, and saving the page with its box empty keeps it.
func TestModulePageKeepsASavedSecret(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]), "settings:\n", "settings:\n  - key: api_key\n    label: API key\n    type: string\n    secret: true\n  - key: note\n    label: Note\n    type: string\n", 1))
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatal(problem)
	}
	x.approveOnTab("matter-clock")
	save := func(key, note string) {
		t.Helper()
		if _, problem := x.tabForm(x.admin, "settings", url.Values{"module_id": {"matter-clock"}, "from": {"matter-clock"}, "field": {"api_key", "note"}, "setting:api_key": {key}, "setting:note": {note}}, nil); problem != "" {
			t.Fatal(problem)
		}
	}
	save("synthetic-key", "one")
	save("", "two")
	page := x.admin.must(http.StatusOK, "GET", "/admin/modules/matter-clock", nil).body
	if strings.Contains(page, "synthetic-key") || !strings.Contains(page, "Saved. Type to replace it.") || !strings.Contains(page, `value="two"`) {
		t.Fatal("the page shows the secret, or lost a setting")
	}
	values, err := x.app.Modules.ModuleSettings(t.Context(), domain.Principal{ModuleID: "matter-clock", Source: domain.SourceService}, nil, false, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range values {
		if v.Key == "api_key" && v.Value != "synthetic-key" {
			t.Fatalf("the saved secret became %q", v.Value)
		}
	}
}
