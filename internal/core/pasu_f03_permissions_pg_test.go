package core

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// F03 shows each bot's effective namespaces and keeps lifecycle counts aligned
// with the identities the caller can actually see.

func f03Strings(t *testing.T, v any) []string {
	t.Helper()
	if v == nil {
		return nil
	}
	raw, ok := v.([]any)
	if !ok {
		t.Fatalf("want string array, got %T %v", v, v)
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("want string item, got %T %v", item, item)
		}
		out = append(out, s)
	}
	return out
}

func f03Has(list []string, want string) bool {
	return slices.Contains(list, want)
}

func f03Counts(t *testing.T, c *client) map[string]any {
	t.Helper()
	rt := c.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runtime", nil).json
	counts, ok := rt["counts"].(map[string]any)
	if !ok {
		t.Fatalf("runtime counts missing: %v", rt)
	}
	return counts
}

func f03Int(t *testing.T, m map[string]any, key string) int {
	t.Helper()
	n, ok := m[key].(float64)
	if !ok {
		t.Fatalf("count %s missing or not a number: %v", key, m)
	}
	return int(n)
}

func f03List(t *testing.T, c *client, archived bool) []map[string]any {
	t.Helper()
	path := "/api/v1/pasu/bots"
	if archived {
		path += "?include_archived=true"
	}
	raw := c.must(http.StatusOK, "GET", path, nil).json["bots"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		out = append(out, item.(map[string]any))
	}
	return out
}

func f03Names(bots []map[string]any) []string {
	out := make([]string, 0, len(bots))
	for _, b := range bots {
		out = append(out, strOrEmpty(b, "name"))
	}
	return out
}

func strOrEmpty(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func f03VisibleTally(bots []map[string]any) (active, disabled, archived, published int) {
	for _, b := range bots {
		if b["archived"] == true {
			archived++
			continue
		}
		if b["enabled"] == false {
			disabled++
		} else {
			active++
		}
		if b["kind"] == "firm" && b["published"] == true {
			published++
		}
	}
	return
}

func f03ReloadCounts(t *testing.T, c *client, includeArchived bool) (map[string]any, []map[string]any) {
	t.Helper()
	_ = c.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runtime", nil)
	bots := f03List(t, c, includeArchived)
	return f03Counts(t, c), bots
}

func f03ICMContent(t *testing.T, c *client, namespace, path string) string {
	t.Helper()
	docs := c.must(http.StatusOK, "GET", "/api/v1/pasu/bots/icm?namespace="+namespace+"&path="+path, nil).json["documents"].([]any)
	if len(docs) == 0 {
		return ""
	}
	return str(t, docs[0].(map[string]any), "content")
}

func TestPGF03PersonalAndWorkerShowDifferentEffectiveNamespaces(t *testing.T) {
	p := newD05Provider(t)
	d := d05Setup(t, p)
	personalID, workerID := d05PersonalAndWorker(t, d)

	personal := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+personalID, nil).json
	worker := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+workerID, nil).json

	personalWrite := f03Strings(t, personal["effective_write_namespaces"])
	workerWrite := f03Strings(t, worker["effective_write_namespaces"])
	personalRead := f03Strings(t, personal["effective_read_namespaces"])
	workerRead := f03Strings(t, worker["effective_read_namespaces"])
	if !f03Has(personalWrite, "user") || f03Has(workerWrite, "user") {
		t.Fatalf("personal and worker write namespaces = %v vs %v", personalWrite, workerWrite)
	}
	if !f03Has(personalRead, "user") {
		t.Fatalf("personal assistant read namespaces omitted user: %v", personalRead)
	}
	if !f03Has(workerRead, "firm") {
		t.Fatalf("published worker read namespaces omitted firm: %v", workerRead)
	}
	if f03Has(workerRead, "user") {
		t.Fatalf("published worker read namespaces included user: %v", workerRead)
	}
	if f03Has(personalWrite, "firm") {
		t.Fatalf("personal assistant gained firm write: %v", personalWrite)
	}
	if !f03Has(f03Strings(t, personal["allowed_tools"]), "icm.write") || !f03Has(f03Strings(t, worker["allowed_tools"]), "icm.write") {
		t.Fatalf("listed write tool missing: personal=%v worker=%v", personal["allowed_tools"], worker["allowed_tools"])
	}
	if f03Has(f03Strings(t, worker["allowed_scopes"]), "user") {
		t.Fatalf("published worker stored user scope without a grant: %v", worker["allowed_scopes"])
	}

	beforeUser := f03ICMContent(t, d.staff, "user", "CONTEXT.md")
	d.staff.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/icm", map[string]any{
		"namespace": "user", "path": "CONTEXT.md", "content": "F03 allowed personal context ALPHA",
	})
	if got := f03ICMContent(t, d.staff, "user", "CONTEXT.md"); got != "F03 allowed personal context ALPHA" {
		t.Fatalf("allowed user context update did not persist: %q (was %q)", got, beforeUser)
	}

	d.admin.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/icm", map[string]any{
		"namespace": "firm", "path": "AGENTS.md", "content": "F03 firm catalog original",
	})
	d.staff.must(http.StatusForbidden, "PUT", "/api/v1/pasu/bots/icm", map[string]any{
		"namespace": "firm", "path": "AGENTS.md", "content": "F03 staff overwrite attempt",
	})
	if got := f03ICMContent(t, d.staff, "firm", "AGENTS.md"); got != "F03 firm catalog original" {
		t.Fatalf("disallowed firm target changed: %q", got)
	}

	personalTurn := d05BotTurn(t, d, personalID)
	if str(t, personalTurn, "state") != "complete" || d05Text(personalTurn, "output") != "52" {
		t.Fatalf("personal D05 turn = %v", personalTurn)
	}
	workerTurn := d05BotTurn(t, d, workerID)
	if str(t, workerTurn, "state") != "complete" || d05Text(workerTurn, "output") != "52" {
		t.Fatalf("worker D05 turn = %v", workerTurn)
	}

	d.staff.must(http.StatusForbidden, "POST", "/api/v1/pasu/bots/"+workerID+"/runs", map[string]any{
		"input": "Write worker output into the private user namespace", "connection_id": "d05-conn", "connection_revision": 1, "model": d05Model,
		"requested_action": "icm_write", "action_namespace": "user", "action_path": "outputs/f03-worker-user.md",
	})
	if got := f03ICMContent(t, d.staff, "user", "outputs/f03-worker-user.md"); got != "" {
		t.Fatalf("disallowed worker user write persisted: %q", got)
	}

	writeRun := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+personalID+"/runs", map[string]any{
		"input": "Write personal stage output", "connection_id": "d05-conn", "connection_revision": 1, "model": d05Model,
		"requested_action": "icm_write", "action_namespace": "user", "action_path": "outputs/f03-personal.md",
	}).json
	waiting := pasuBotWaitState(t, d.staff, str(t, writeRun, "id"), "awaiting_approval", "failed")
	if str(t, waiting, "state") != "awaiting_approval" {
		t.Fatalf("personal write skipped approval: %v", waiting)
	}
	if got := f03ICMContent(t, d.staff, "user", "outputs/f03-personal.md"); got != "" {
		t.Fatalf("personal ICM write executed before approval: %q", got)
	}
	approved := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+str(t, writeRun, "id")+"/approve", map[string]any{
		"decision": "approve", "reason": "F03 synthetic approval",
	}).json
	if str(t, approved, "state") != "complete" {
		t.Fatalf("approved personal write = %v", approved)
	}
	if got := f03ICMContent(t, d.staff, "user", "outputs/f03-personal.md"); got == "" {
		t.Fatal("approved personal write did not persist")
	}

	reloadedPersonal := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+personalID, nil).json
	reloadedWorker := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+workerID, nil).json
	if !f03Has(f03Strings(t, reloadedPersonal["effective_write_namespaces"]), "user") {
		t.Fatalf("reload lost personal user write: %v", reloadedPersonal["effective_write_namespaces"])
	}
	if f03Has(f03Strings(t, reloadedWorker["effective_write_namespaces"]), "user") {
		t.Fatalf("reload granted worker user write: %v", reloadedWorker["effective_write_namespaces"])
	}
}

func TestPGF03FirmOnlyWorkerHidesWriteToolFromStaff(t *testing.T) {
	p := newD05Provider(t)
	d := d05Setup(t, p)
	_ = d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil)
	created := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/bots", map[string]any{
		"kind": "firm", "name": "F03 Firm-Only Worker", "published": true,
		"allowed_tools": []string{"icm.write"}, "allowed_scopes": []string{"firm"},
		"default_connection_id": "d05-conn", "default_connection_revision": 1, "default_model": d05Model,
	}).json["bot"].(map[string]any)
	workerID := str(t, created, "id")

	staffGet := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+workerID, nil).json
	if !f03Has(f03Strings(t, staffGet["allowed_tools"]), "icm.write") {
		t.Fatalf("stored worker grant lost icm.write: %v", staffGet["allowed_tools"])
	}
	staffWrite := f03Strings(t, staffGet["effective_write_namespaces"])
	staffRead := f03Strings(t, staffGet["effective_read_namespaces"])
	staffTools := f03Strings(t, staffGet["effective_tools"])
	if len(staffWrite) != 0 {
		t.Fatalf("staff firm-only worker write namespaces = %v", staffWrite)
	}
	if f03Has(staffWrite, "firm") {
		t.Fatalf("staff gained firm write through a firm-only worker: %v", staffWrite)
	}
	if f03Has(staffTools, "icm.write") {
		t.Fatalf("staff effective_tools listed icm.write with empty write namespaces: tools=%v write=%v", staffTools, staffWrite)
	}
	if len(staffRead) == 0 && f03Has(staffTools, "icm.read") {
		t.Fatalf("staff effective_tools listed icm.read with empty read namespaces: tools=%v read=%v", staffTools, staffRead)
	}

	var listed map[string]any
	for _, b := range f03List(t, d.staff, false) {
		if strOrEmpty(b, "id") == workerID {
			listed = b
			break
		}
	}
	if listed == nil {
		t.Fatal("staff list omitted the published firm-only worker")
	}
	if f03Has(f03Strings(t, listed["effective_tools"]), "icm.write") {
		t.Fatalf("staff list effective_tools listed icm.write: %v", listed["effective_tools"])
	}
	if len(f03Strings(t, listed["effective_write_namespaces"])) != 0 {
		t.Fatalf("staff list write namespaces = %v", listed["effective_write_namespaces"])
	}

	adminGet := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+workerID, nil).json
	adminTools := f03Strings(t, adminGet["effective_tools"])
	adminWrite := f03Strings(t, adminGet["effective_write_namespaces"])
	if !f03Has(adminTools, "icm.write") {
		t.Fatalf("admin effective_tools omitted icm.write: %v", adminTools)
	}
	if !f03Has(adminWrite, "firm") {
		t.Fatalf("admin write namespaces omitted firm: %v", adminWrite)
	}
}

func TestPGF03StaffRuntimeOmitsHiddenAdminAwaitingApproval(t *testing.T) {
	p := newD05Provider(t)
	d := d05Setup(t, p)
	_, workerID := d05PersonalAndWorker(t, d)
	_ = d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil)

	writeRun := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+workerID+"/runs", map[string]any{
		"input": "Write firm catalog from the published worker", "connection_id": "d05-conn", "connection_revision": 1, "model": d05Model,
		"requested_action": "icm_write", "action_namespace": "firm", "action_path": "outputs/f03-admin-firm.md",
	}).json
	waiting := pasuBotWaitState(t, d.admin, str(t, writeRun, "id"), "awaiting_approval", "failed")
	if str(t, waiting, "state") != "awaiting_approval" {
		t.Fatalf("admin worker write skipped approval: %v", waiting)
	}

	staffRuns := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs?bot_id="+workerID, nil).json["runs"].([]any)
	if len(staffRuns) != 0 {
		t.Fatalf("staff run list exposed the administrator run: %v", staffRuns)
	}
	staffCounts := f03Counts(t, d.staff)
	if f03Int(t, staffCounts, "awaiting_approval") != 0 {
		t.Fatalf("staff runtime counted a hidden administrator awaiting_approval run: %v", staffCounts)
	}
	adminCounts := f03Counts(t, d.admin)
	if f03Int(t, adminCounts, "awaiting_approval") != 1 {
		t.Fatalf("admin runtime awaiting_approval = %v", adminCounts)
	}
	adminRuns := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs?bot_id="+workerID, nil).json["runs"].([]any)
	if len(adminRuns) != 1 {
		t.Fatalf("admin run list omitted the awaiting run: %v", adminRuns)
	}
}

func TestPGF03StaffRuntimeCountsOwnRunAfterWorkerUnpublish(t *testing.T) {
	p := newD05Provider(t)
	d := d05Setup(t, p)
	_ = d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil)
	created := d.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/bots", map[string]any{
		"kind": "firm", "name": "F03 Unpublished Worker", "published": true,
		"allowed_tools": []string{"icm.read", "icm.write"}, "allowed_scopes": []string{"user", "matter"},
		"default_connection_id": "d05-conn", "default_connection_revision": 1, "default_model": d05Model,
	}).json["bot"].(map[string]any)
	workerID := str(t, created, "id")
	_ = d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil)

	writeRun := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+workerID+"/runs", map[string]any{
		"input": "Write staff output from the published worker", "connection_id": "d05-conn", "connection_revision": 1, "model": d05Model,
		"requested_action": "icm_write", "action_namespace": "user", "action_path": "outputs/f03-staff-unpublish.md",
	}).json
	waiting := pasuBotWaitState(t, d.staff, str(t, writeRun, "id"), "awaiting_approval", "failed")
	if str(t, waiting, "state") != "awaiting_approval" {
		t.Fatalf("staff worker write skipped approval: %v", waiting)
	}

	staffRuns := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs?bot_id="+workerID, nil).json["runs"].([]any)
	if len(staffRuns) != 1 {
		t.Fatalf("staff run list omitted the pending write before unpublish: %v", staffRuns)
	}
	if f03Int(t, f03Counts(t, d.staff), "awaiting_approval") != 1 {
		t.Fatalf("staff runtime awaiting_approval before unpublish = %v", f03Counts(t, d.staff))
	}

	worker := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+workerID, nil).json
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/pasu/bots/"+workerID, map[string]any{
		"version": worker["version"], "published": false,
	})
	d.staff.must(http.StatusNotFound, "GET", "/api/v1/pasu/bots/"+workerID, nil)

	staffRuns = d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs?bot_id="+workerID, nil).json["runs"].([]any)
	if len(staffRuns) != 1 {
		t.Fatalf("staff run list omitted the pending write after unpublish: %v", staffRuns)
	}
	if str(t, staffRuns[0].(map[string]any), "id") != str(t, writeRun, "id") {
		t.Fatalf("staff run list returned a different run after unpublish: %v", staffRuns)
	}
	if str(t, staffRuns[0].(map[string]any), "state") != "awaiting_approval" {
		t.Fatalf("staff pending run left awaiting_approval after unpublish: %v", staffRuns)
	}
	staffCounts := f03Counts(t, d.staff)
	if f03Int(t, staffCounts, "awaiting_approval") != 1 {
		t.Fatalf("staff runtime awaiting_approval after unpublish = %v, want 1 to match the run list", staffCounts)
	}
}

func TestPGF03LifecycleCountsMatchVisibleIdentitiesAfterReload(t *testing.T) {
	p := newD05Provider(t)
	d := d05Setup(t, p)
	personalID, workerID := d05PersonalAndWorker(t, d)
	_ = d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil)

	assertView := func(label string, c *client, includeArchived bool) {
		t.Helper()
		counts, bots := f03ReloadCounts(t, c, includeArchived)
		active, disabled, archived, published := f03VisibleTally(bots)
		if f03Int(t, counts, "active_bots") != active {
			t.Fatalf("%s active_bots=%d visible active=%d names=%v counts=%v", label, f03Int(t, counts, "active_bots"), active, f03Names(bots), counts)
		}
		if f03Int(t, counts, "disabled_bots") != disabled {
			t.Fatalf("%s disabled_bots=%d visible disabled=%d names=%v counts=%v", label, f03Int(t, counts, "disabled_bots"), disabled, f03Names(bots), counts)
		}
		if includeArchived && f03Int(t, counts, "archived_bots") != archived {
			t.Fatalf("%s archived_bots=%d visible archived=%d names=%v counts=%v", label, f03Int(t, counts, "archived_bots"), archived, f03Names(bots), counts)
		}
		if !includeArchived && archived != 0 {
			t.Fatalf("%s default list included archived identities: %v", label, f03Names(bots))
		}
		if f03Int(t, counts, "published_bots") != published {
			t.Fatalf("%s published_bots=%d visible published=%d names=%v counts=%v", label, f03Int(t, counts, "published_bots"), published, f03Names(bots), counts)
		}
		visibleLive := 0
		for _, b := range bots {
			if b["archived"] != true {
				visibleLive++
			}
		}
		if !includeArchived && f03Int(t, counts, "active_bots")+f03Int(t, counts, "disabled_bots") != visibleLive {
			t.Fatalf("%s live visible identities %d != active+disabled counts %v list=%v", label, visibleLive, counts, f03Names(bots))
		}
	}

	assertView("staff baseline", d.staff, false)
	assertView("admin baseline", d.admin, false)
	staffBaseline := f03List(t, d.staff, false)
	adminBaseline := f03List(t, d.admin, false)
	if !slices.Contains(f03Names(staffBaseline), "Personal Assistant") || !slices.Contains(f03Names(staffBaseline), "D05 Published Worker") {
		t.Fatalf("staff baseline identities = %v", f03Names(staffBaseline))
	}
	if slices.Contains(f03Names(adminBaseline), "Personal Assistant") && str(t, adminBaseline[0], "id") == personalID {
		t.Fatalf("admin saw staff personal assistant: %v", adminBaseline)
	}

	worker := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+workerID, nil).json
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/pasu/bots/"+workerID, map[string]any{
		"version": worker["version"], "enabled": false,
	})
	assertView("staff after disable", d.staff, false)
	assertView("admin after disable", d.admin, false)
	if f03Int(t, f03Counts(t, d.staff), "disabled_bots") < 1 {
		t.Fatal("disabled worker was not counted after reload")
	}

	worker = d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+workerID, nil).json
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/pasu/bots/"+workerID, map[string]any{
		"version": worker["version"], "enabled": true,
	})
	assertView("staff after enable", d.staff, false)
	assertView("admin after enable", d.admin, false)

	done := d05BotTurn(t, d, workerID)
	if str(t, done, "state") != "complete" {
		t.Fatalf("worker turn after enable = %v", done)
	}
	assertView("staff after D05 turn", d.staff, false)

	worker = d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+workerID, nil).json
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/pasu/bots/"+workerID, map[string]any{
		"version": worker["version"], "archived": true,
	})
	assertView("staff after archive default filter", d.staff, false)
	assertView("admin after archive default filter", d.admin, false)
	if slices.Contains(f03Names(f03List(t, d.staff, false)), "D05 Published Worker") {
		t.Fatal("archived worker remained in the default staff list")
	}

	assertView("staff archive filter", d.staff, true)
	assertView("admin archive filter", d.admin, true)
	staffArchived := f03List(t, d.staff, true)
	if !slices.Contains(f03Names(staffArchived), "D05 Published Worker") {
		t.Fatalf("archive filter hid the worker: %v", f03Names(staffArchived))
	}
	staffCounts := f03Counts(t, d.staff)
	if f03Int(t, staffCounts, "archived_bots") != 1 {
		t.Fatalf("staff archive view counts = %v names=%v", staffCounts, f03Names(staffArchived))
	}
	if f03Int(t, staffCounts, "active_bots") != 1 {
		t.Fatalf("staff archive view counted %d active identities with one archived; names=%v counts=%v", f03Int(t, staffCounts, "active_bots"), f03Names(staffArchived), staffCounts)
	}

	d.restart()
	assertView("staff after restart archive filter", d.staff, true)
	assertView("admin after restart", d.admin, false)
	persisted := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+workerID, nil).json
	if persisted["archived"] != true {
		t.Fatalf("archived worker did not persist: %v", persisted)
	}
}

func TestPGF03BrowserRendersEffectivePermissionsAndLifecycleCounts(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	if os.Getenv("CHROME") == "" || os.Getenv("PLAYWRIGHT_MODULE") == "" {
		t.Skip("CHROME and PLAYWRIGHT_MODULE are required for the bot workspace browser check")
	}
	p := newD05Provider(t)
	d := d05Setup(t, p)
	personalID, workerID := d05PersonalAndWorker(t, d)
	_ = d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil)
	d.staff.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/icm", map[string]any{
		"namespace": "user", "path": "CONTEXT.md", "content": "F03 browser personal context",
	})

	out := t.TempDir()
	plan := map[string]any{
		"base":         d.srv.URL,
		"personalId":   personalID,
		"workerId":     workerID,
		"staffCookies": pasuChatBrowserCookies(t, d.staff, d.srv.URL),
		"adminCookies": pasuChatBrowserCookies(t, d.admin, d.srv.URL),
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(out, "plan.json")
	if err := os.WriteFile(planPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	root := moduleRoot(t)
	cmd := exec.Command("node",
		nodeVisiblePath(filepath.Join(root, "internal", "core", "testdata", "pasu-bots-f03-browser.mjs")),
		nodeVisiblePath(planPath),
		nodeVisiblePath(out),
	)
	cmd.Dir = root
	cmd.Env = os.Environ()
	browserOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("F03 bot workspace browser: %v\n%s", err, browserOut)
	}
	t.Logf("F03 bot workspace browser: %s", browserOut)

	if got := f03ICMContent(t, d.staff, "user", "CONTEXT.md"); got != "F03 browser personal context" {
		t.Fatalf("browser context update did not persist: %q", got)
	}
	worker := d.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+workerID, nil).json
	if worker["archived"] != true {
		t.Fatalf("browser archive did not persist: %v", worker)
	}
	staffCounts := f03Counts(t, d.staff)
	if f03Int(t, staffCounts, "archived_bots") != 1 || f03Int(t, staffCounts, "active_bots") != 1 {
		t.Fatalf("persisted staff counts after browser archive = %v", staffCounts)
	}
	if f03Int(t, staffCounts, "published_bots") != 0 {
		t.Fatalf("archived worker still counted as published: %v", staffCounts)
	}
	if !strings.Contains(string(browserOut), "after-archive") {
		t.Fatalf("browser evidence omitted after-archive snapshot: %s", browserOut)
	}
}
