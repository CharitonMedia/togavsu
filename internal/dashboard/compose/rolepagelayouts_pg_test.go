package compose

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// panelOrder is the working layout's shown panels of the main column in order, then
// "|" and the side column; a hidden panel reads "-id".
func panelOrder(t *testing.T, r resp) string {
	t.Helper()
	ws, _ := r.json["widgets"].([]any)
	type row struct {
		id         string
		side, hide bool
		y          float64
	}
	var rows []row
	for _, w := range ws {
		m := w.(map[string]any)
		hidden, _ := m["hidden"].(bool)
		rows = append(rows, row{id: m["widget_id"].(string), side: m["x"].(float64) >= 8, hide: hidden, y: m["y"].(float64)})
	}
	sort.SliceStable(rows, func(a, b int) bool { return rows[a].y < rows[b].y })
	var main, side []string
	for _, r := range rows {
		id := r.id
		if r.hide {
			id = "-" + id
		}
		if r.side {
			side = append(side, id)
		} else {
			main = append(main, id)
		}
	}
	return strings.Join(main, " ") + "|" + strings.Join(side, " ")
}

// Staff arrange a page other than home through the agent endpoint, one panel at a time,
// and their named setups of the page work through ?page= as home's do. The change is
// theirs alone and is drawn on the page.
func TestAgentMovesPanelsOnAPage(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Quill", nil)
	path := "/practice/matters/" + id + "/files"
	base := "/api/v1/me/layout/panels/"

	r := e.staff.must(http.StatusOK, "POST", base+"upload/hide?page=matter-files", nil)
	if got := panelOrder(t, r); got != "-upload folders files|" {
		t.Fatalf("after hide %q", got)
	}
	r = e.staff.must(http.StatusOK, "POST", base+"files/up?page=matter-files", map[string]any{"past": "folders"})
	if got := panelOrder(t, r); got != "-upload files folders|" {
		t.Fatalf("after up %q", got)
	}
	r = e.staff.must(http.StatusOK, "POST", base+"folders/side?page=matter-files", nil)
	if got := panelOrder(t, r); got != "-upload files|folders" {
		t.Fatalf("after side %q", got)
	}
	page := e.staff.must(http.StatusOK, "GET", path, nil).body
	lacks(t, page, `data-panel="upload"`)
	has(t, page, `<aside class="matter-side"`)
	before(t, page, `data-panel="files"`, `<aside class="matter-side"`)
	// The attorney's page is untouched.
	has(t, e.atty.must(http.StatusOK, "GET", path, nil).body, `data-panel="upload"`, `class="matter-grid one"`)
	// The working layout the endpoint answers is the one GET reads.
	if got := panelOrder(t, e.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page=matter-files", nil)); got != "-upload files|folders" {
		t.Fatalf("GET working %q", got)
	}
	for _, bad := range []struct {
		path string
		body any
	}{
		{base + "nope/hide?page=matter-files", nil},
		{base + "files/sideways?page=matter-files", nil},
		{base + "files/up?page=matter-files", map[string]any{"neighbor": "folders"}},
		{base + "files/hide", nil},
	} {
		if r := e.staff.do("POST", bad.path, bad.body); r.code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", bad.path, r.code, r.body)
		}
	}
	if r := e.staff.do("POST", base+"files/hide?page=no-such-page", nil); r.code != http.StatusNotFound {
		t.Fatalf("unknown page: %d %s", r.code, r.body)
	}
	// An admin page is not a staff user's to arrange.
	if r := e.staff.do("POST", base+"backends/hide?page=file-storage", nil); r.code != http.StatusNotFound {
		t.Fatalf("staff arranged an admin page: %d %s", r.code, r.body)
	}

	// Save as, apply, default and delete with ?page=.
	saved := e.staff.must(http.StatusCreated, "POST", "/api/v1/me/layouts?page=matter-files", map[string]any{"name": "Sorting",
		"widgets": e.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page=matter-files", nil).json["widgets"]})
	sid := str(t, saved.json, "id")
	if saved.json["page"] != "matter-files" {
		t.Fatalf("saved %s", saved.body)
	}
	e.staff.must(http.StatusOK, "POST", "/api/v1/me/layouts/"+string(dashboard.RoleOptionID)+"/apply?page=matter-files", nil)
	if got := panelOrder(t, e.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page=matter-files", nil)); got != "upload folders files|" {
		t.Fatalf("standard %q", got)
	}
	e.staff.must(http.StatusOK, "POST", "/api/v1/me/layouts/"+sid+"/apply?page=matter-files", nil)
	if got := panelOrder(t, e.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page=matter-files", nil)); got != "-upload files|folders" {
		t.Fatalf("applied %q", got)
	}
	if r := e.staff.do("POST", "/api/v1/me/layouts/"+sid+"/apply?page=matter", nil); r.code != http.StatusNotFound {
		t.Fatalf("applied on another page: %d", r.code)
	}
	if d := e.staff.must(http.StatusOK, "POST", "/api/v1/me/layouts/"+sid+"/default?page=matter-files", nil); d.json["default"] != true {
		t.Fatalf("default %s", d.body)
	}
	if ls := items(t, e.staff.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=matter-files", nil)); len(ls) != 1 || ls[0]["default"] != true {
		t.Fatalf("list %v", ls)
	}
	if ls := items(t, e.staff.must(http.StatusOK, "GET", "/api/v1/me/layouts", nil)); len(ls) != 0 {
		t.Fatalf("home lists the page's setups: %v", ls)
	}
	e.staff.must(http.StatusNoContent, "DELETE", "/api/v1/me/layouts/"+sid+"?page=matter-files", nil)
	if ls := items(t, e.staff.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=matter-files", nil)); len(ls) != 0 {
		t.Fatalf("after delete %v", ls)
	}

	// An agent's token takes the contract's scope: layouts:write moves, layouts:read does not.
	issue := func(scopes ...string) string {
		r := e.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "agent", "scopes": scopes, "owner_user_id": e.staff.id})
		if tok, ok := r.json["token"].(string); ok {
			return tok
		}
		return str(t, r.json, "secret")
	}
	agent := newClient(t, e.srv.URL)
	agent.bearer = issue("layouts:read")
	if r := agent.do("POST", base+"upload/show?page=matter-files", nil); r.code != http.StatusForbidden {
		t.Fatalf("layouts:read token moved a panel: %d %s", r.code, r.body)
	}
	agent.bearer = issue("layouts:write")
	if got := panelOrder(t, agent.must(http.StatusOK, "POST", base+"upload/show?page=matter-files", nil)); got != "upload files|folders" {
		t.Fatalf("token move %q", got)
	}
}

// A repeated movePanel with the same Idempotency-Key returns the stored layout and does
// not move, audit, or publish again. The same key with a different body conflicts.
func TestMovePanelReplaysStoredResponse(t *testing.T) {
	e := newEnv(t)
	e.matter("Estate of Reed", nil)
	path := "/api/v1/me/layout/panels/files/up?page=matter-files"
	body := map[string]any{"past": "folders"}
	first := e.staff.do("POST", path, body, "Idempotency-Key", "move-1")
	if first.code != http.StatusOK {
		t.Fatalf("move: %d %s", first.code, first.body)
	}
	order := panelOrder(t, first)
	again := e.staff.do("POST", path, body, "Idempotency-Key", "move-1")
	if again.code != http.StatusOK || panelOrder(t, again) != order {
		t.Fatalf("replay %d %s", again.code, again.body)
	}
	if got := panelOrder(t, e.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page=matter-files", nil)); got != order {
		t.Fatalf("replay moved the panel again: %s want %s", got, order)
	}
	conflict := e.staff.do("POST", path, map[string]any{"past": "upload"}, "Idempotency-Key", "move-1")
	if conflict.code != http.StatusConflict || !strings.Contains(conflict.body, "idempotency_conflict") {
		t.Fatalf("changed body: %d %s", conflict.code, conflict.body)
	}
	if got := panelOrder(t, e.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page=matter-files", nil)); got != order {
		t.Fatalf("conflict moved the panel: %s", got)
	}
	var events, audits int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM events WHERE action = 'layout.updated' AND actor_id = $1`, e.staff.id).Scan(&events); err != nil || events != 1 {
		t.Fatalf("layout.updated events %d %v", events, err)
	}
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity = 'layout' AND field = 'matter-files/files/up' AND actor_id = $1`, e.staff.id).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("panel audit rows %d %v", audits, err)
	}
}

// A role-layout write replays its stored answer. The same key does not write or
// publish again, and a different body is a conflict.
func TestRoleLayoutPutReplaysStoredResponse(t *testing.T) {
	e := newEnv(t)
	e.matter("Estate of Role", nil)
	widgets := []map[string]any{
		{"widget_id": "files", "x": 0, "y": 0, "w": 8, "h": 1},
		{"widget_id": "folders", "x": 0, "y": 1, "w": 8, "h": 1, "hidden": true},
	}
	path := "/api/v1/role-layouts/staff?page=matter-files"
	body := map[string]any{"role": "staff", "page": "matter-files", "widgets": widgets}
	first := e.admin.do("PUT", path, body, "Idempotency-Key", "role-1")
	if first.code != http.StatusOK || !strings.Contains(first.body, `"hidden":true`) {
		t.Fatalf("role layout: %d %s", first.code, first.body)
	}
	again := e.admin.do("PUT", path, body, "Idempotency-Key", "role-1")
	if again.code != http.StatusOK || again.body != first.body {
		t.Fatalf("replay %d %s", again.code, again.body)
	}
	var events, audits int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM events WHERE action = 'setting.updated' AND summary = 'Starting layout for staff on matter-files'`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("setting.updated events %d %v", events, err)
	}
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity = 'role_layout' AND field = 'staff/matter-files'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("role audit rows %d %v", audits, err)
	}
	other := map[string]any{"role": "staff", "page": "matter-files", "widgets": []map[string]any{{"widget_id": "upload", "x": 0, "y": 0, "w": 8, "h": 1}}}
	if conflict := e.admin.do("PUT", path, other, "Idempotency-Key", "role-1"); conflict.code != http.StatusConflict || !strings.Contains(conflict.body, "idempotency_conflict") {
		t.Fatalf("changed body: %d %s", conflict.code, conflict.body)
	}
	if got := e.admin.must(http.StatusOK, "GET", path, nil).body; !strings.Contains(got, `"widget_id":"folders"`) || strings.Contains(got, `"widget_id":"upload"`) {
		t.Fatalf("conflict replaced the role layout: %s", got)
	}
}

// A shared setup write and a working-layout write each audit and publish once. A
// replay does not publish again, and the event summary does not carry the setup name.
func TestSharedLayoutWritesPublishOnce(t *testing.T) {
	e := newEnv(t)
	e.matter("Estate of Shared", nil)
	widgets := []map[string]any{{"widget_id": "files", "x": 0, "y": 0, "w": 8, "h": 1}}
	body := map[string]any{"name": "Private sorting", "widgets": widgets}
	first := e.staff.do("POST", "/api/v1/me/layouts?page=matter-files", body, "Idempotency-Key", "save-1")
	if first.code != http.StatusCreated || !strings.Contains(first.body, "Private sorting") {
		t.Fatalf("save: %d %s", first.code, first.body)
	}
	again := e.staff.do("POST", "/api/v1/me/layouts?page=matter-files", body, "Idempotency-Key", "save-1")
	if again.code != first.code || again.body != first.body {
		t.Fatalf("replay %d %s", again.code, again.body)
	}
	var created, named, audits int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM events WHERE action = 'layout.created' AND summary = 'Saved a layout setup' AND actor_id = $1`, e.staff.id).Scan(&created); err != nil || created != 1 {
		t.Fatalf("layout.created %d %v", created, err)
	}
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM events WHERE summary LIKE '%Private sorting%' AND actor_id = $1`, e.staff.id).Scan(&named); err != nil || named != 0 {
		t.Fatalf("named summaries %d %v", named, err)
	}
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity = 'layout' AND field = 'save' AND actor_id = $1`, e.staff.id).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("save audit %d %v", audits, err)
	}
	setupID, _ := first.json["id"].(string)
	var entityID, recordID string
	if err := e.app.Pool.QueryRow(`SELECT entity_id FROM audit_log WHERE entity = 'layout' AND field = 'save' AND actor_id = $1`, e.staff.id).Scan(&entityID); err != nil || entityID != setupID {
		t.Fatalf("save audit entity %q want %q: %v", entityID, setupID, err)
	}
	if err := e.app.Pool.QueryRow(`SELECT record_id FROM events WHERE action = 'layout.created' AND actor_id = $1`, e.staff.id).Scan(&recordID); err != nil || recordID != setupID {
		t.Fatalf("save event record %q want %q: %v", recordID, setupID, err)
	}
	renamed := e.staff.must(http.StatusOK, "PATCH", "/api/v1/me/layouts/"+setupID, map[string]any{"name": "Private sorting revised"})
	if renamed.json["id"] != setupID {
		t.Fatalf("rename id %v", renamed.json["id"])
	}
	if err := e.app.Pool.QueryRow(`SELECT entity_id FROM audit_log WHERE entity = 'layout' AND field = 'name' AND new_value = 'Private sorting revised'`).Scan(&entityID); err != nil || entityID != setupID {
		t.Fatalf("rename audit entity %q: %v", entityID, err)
	}
	if conflict := e.staff.do("POST", "/api/v1/me/layouts?page=matter-files", map[string]any{"name": "Other", "widgets": widgets}, "Idempotency-Key", "save-1"); conflict.code != http.StatusConflict {
		t.Fatalf("changed body: %d %s", conflict.code, conflict.body)
	}
	work := e.staff.do("PUT", "/api/v1/me/layout?page=matter-files", map[string]any{"widgets": widgets}, "Idempotency-Key", "work-1")
	if work.code != http.StatusOK {
		t.Fatalf("working layout: %d %s", work.code, work.body)
	}
	if replay := e.staff.do("PUT", "/api/v1/me/layout?page=matter-files", map[string]any{"widgets": widgets}, "Idempotency-Key", "work-1"); replay.code != http.StatusOK || replay.body != work.body {
		t.Fatalf("working replay %d %s", replay.code, replay.body)
	}
	var updated int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM events WHERE action = 'layout.updated' AND summary = 'Updated the working layout' AND actor_id = $1`, e.staff.id).Scan(&updated); err != nil || updated != 1 {
		t.Fatalf("working events %d %v", updated, err)
	}
}

// A role-layout write without widgets is refused and leaves the saved default. An
// explicit empty list clears it.
func TestRoleLayoutRequiresWidgets(t *testing.T) {
	e := newEnv(t)
	e.matter("Estate of Widgets", nil)
	path := "/api/v1/role-layouts/staff?page=matter-files"
	widgets := []map[string]any{{"widget_id": "files", "x": 0, "y": 0, "w": 8, "h": 1}}
	e.admin.must(http.StatusOK, "PUT", path, map[string]any{"role": "staff", "page": "matter-files", "widgets": widgets})
	before := e.admin.must(http.StatusOK, "GET", path, nil).body
	for _, body := range []any{nil, map[string]any{"role": "staff", "page": "matter-files"}, []any{}} {
		if r := e.admin.do("PUT", path, body); r.code == http.StatusOK {
			t.Fatalf("missing widgets stored a layout: %d %s", r.code, r.body)
		}
		if got := e.admin.must(http.StatusOK, "GET", path, nil).body; got != before {
			t.Fatalf("refused write changed the role layout: %s", got)
		}
	}
	cleared := e.admin.must(http.StatusOK, "PUT", path, map[string]any{"role": "staff", "page": "matter-files", "widgets": []any{}})
	if widgets, _ := cleared.json["widgets"].([]any); len(widgets) != 0 {
		t.Fatalf("empty widgets did not clear: %s", cleared.body)
	}
}

// Saving a layout reads the cap on the transaction's own connection, and two
// saves at once still stop at that cap.
func TestSaveLayoutOnOneConnection(t *testing.T) {
	e := newEnv(t)
	e.matter("Estate of Limit", nil)
	e.app.Pool.SetMaxOpenConns(1)
	t.Cleanup(func() { e.app.Pool.SetMaxOpenConns(0) })
	body := map[string]any{"name": "Only one", "widgets": []map[string]any{{"widget_id": "files", "x": 0, "y": 0, "w": 8, "h": 1}}}
	done := make(chan resp, 1)
	go func() {
		done <- e.staff.do("POST", "/api/v1/me/layouts?page=matter-files", body, "Idempotency-Key", "limit-conn")
	}()
	select {
	case r := <-done:
		if r.code != http.StatusCreated {
			t.Fatalf("save on one connection: %d %s", r.code, r.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("save waited on a second database connection")
	}
	// A browser form and the API save at the same time, still with one connection.
	both := make(chan resp, 2)
	go func() {
		both <- e.staff.do("POST", "/api/v1/me/layouts?page=matter-files", map[string]any{
			"name": "From the API", "widgets": body["widgets"],
		}, "Idempotency-Key", "limit-api")
	}()
	go func() {
		both <- e.staff.do("POST", "/pages/matter-files/layouts", url.Values{
			"csrf": {e.staff.csrf}, "name": {"From the browser"}, "back": {"/practice/matters"},
		}, "X-CSRF-Token", "")
	}()
	for range 2 {
		select {
		case r := <-both:
			if r.code >= http.StatusInternalServerError {
				t.Fatalf("concurrent save: %d %s", r.code, r.body)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a browser save and an API save stalled on one connection")
		}
	}
	e.app.Pool.SetMaxOpenConns(0)
	var have int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM home_layouts WHERE page = 'matter-files'`).Scan(&have); err != nil {
		t.Fatal(err)
	}
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/home.max_saved_layouts", map[string]any{"value": strconv.Itoa(have + 1)})
	results := make(chan int, 2)
	for _, name := range []string{"Second", "Third"} {
		go func(name string) {
			results <- e.staff.do("POST", "/api/v1/me/layouts?page=matter-files", map[string]any{
				"name": name, "widgets": body["widgets"],
			}).code
		}(name)
	}
	codes := []int{<-results, <-results}
	ok, limited := 0, 0
	for _, code := range codes {
		switch code {
		case http.StatusCreated:
			ok++
		case http.StatusConflict:
			limited++
		default:
			t.Fatalf("concurrent save %d", code)
		}
	}
	if ok != 1 || limited != 1 {
		t.Fatalf("concurrent saves %v", codes)
	}
	var n int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM home_layouts WHERE page = 'matter-files'`).Scan(&n); err != nil || n != have+1 {
		t.Fatalf("stored %d layouts, want %d: %v", n, have+1, err)
	}
}

func TestConcurrentPanelMovesKeepBoth(t *testing.T) {
	e := newEnv(t)
	e.matter("Estate of Moves", nil)
	done := make(chan resp, 2)
	go func() {
		done <- e.staff.do("POST", "/api/v1/me/layout/panels/upload/hide?page=matter-files", nil, "Idempotency-Key", "hide-upload")
	}()
	go func() {
		done <- e.staff.do("POST", "/pages/matter-files/panels/folders/hide", url.Values{
			"csrf": {e.staff.csrf}, "back": {"/practice/matters"},
		}, "X-CSRF-Token", "", "Idempotency-Key", "hide-folders")
	}()
	for range 2 {
		select {
		case r := <-done:
			if r.code >= http.StatusInternalServerError {
				t.Fatalf("panel move: %d %s", r.code, r.body)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a panel move did not finish")
		}
	}
	got := e.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page=matter-files", nil)
	order := panelOrder(t, got)
	if !strings.Contains(order, "-upload") || !strings.Contains(order, "-folders") {
		t.Fatalf("one move was lost: %s", order)
	}
	var events int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM events WHERE action = 'layout.updated' AND actor_id = $1 AND summary LIKE 'Panel % on matter-files'`, e.staff.id).Scan(&events); err != nil || events != 2 {
		t.Fatalf("panel events %d %v", events, err)
	}
}

func TestPreferenceWritesOnOneConnection(t *testing.T) {
	e := newEnv(t)
	e.matter("Estate of Prefs", nil)
	e.app.Pool.SetMaxOpenConns(1)
	t.Cleanup(func() { e.app.Pool.SetMaxOpenConns(0) })
	widgets := []map[string]any{{"widget_id": "files", "x": 0, "y": 0, "w": 8, "h": 1}}
	done := make(chan resp, 5)
	go func() {
		done <- e.staff.do("POST", "/api/v1/me/layouts?page=matter-files", map[string]any{"name": "Beside prefs", "widgets": widgets}, "Idempotency-Key", "prefs-layout")
	}()
	go func() {
		done <- e.staff.do("PATCH", "/api/v1/me/settings", map[string]any{"mode": "dark"})
	}()
	go func() {
		done <- e.staff.do("PUT", "/api/v1/me/sidebar", map[string]any{"collapsed": true, "subgroups": []any{}})
	}()
	go func() {
		done <- e.staff.do("POST", "/me/settings", url.Values{"csrf": {e.staff.csrf}, "mode": {"light"}}, "X-CSRF-Token", "")
	}()
	go func() {
		done <- e.staff.do("POST", "/ui/sidebar", url.Values{"csrf": {e.staff.csrf}, "collapsed": {"true"}, "back": {"/"}}, "X-CSRF-Token", "")
	}()
	for range 5 {
		select {
		case r := <-done:
			if r.code >= http.StatusInternalServerError {
				t.Fatalf("preference save: %d %s", r.code, r.body)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a preference save stalled on one connection")
		}
	}
}

func TestSavedLayoutAuditIdentifiesTheSetup(t *testing.T) {
	e := newEnv(t)
	e.matter("Estate of Audit", nil)
	widgets := []map[string]any{{"widget_id": "files", "x": 0, "y": 0, "w": 8, "h": 1}}
	created := e.staff.must(http.StatusCreated, "POST", "/api/v1/me/layouts?page=matter-files", map[string]any{"name": "Trial prep private", "widgets": widgets})
	id, _ := created.json["id"].(string)
	if id == "" {
		t.Fatalf("saved id: %s", created.body)
	}
	e.staff.must(http.StatusOK, "PATCH", "/api/v1/me/layouts/"+id, map[string]any{"name": "Renamed privately"})
	var field, old, next string
	if err := e.app.Pool.QueryRow(`SELECT field, old_value, new_value FROM audit_log WHERE entity = 'layout' AND entity_id = $1 AND reason = 'layout.updated'`, id).Scan(&field, &old, &next); err != nil {
		t.Fatal(err)
	}
	if field != "name" || old != "Trial prep private" || next != "Renamed privately" {
		t.Fatalf("rename audit %s %q -> %q", field, old, next)
	}
	var summary string
	if err := e.app.Pool.QueryRow(`SELECT summary FROM events WHERE action = 'layout.updated' AND record_id = $1`, id).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if summary != "Updated a saved layout" || strings.Contains(summary, "private") {
		t.Fatalf("event summary %q", summary)
	}
	e.staff.must(http.StatusOK, "PATCH", "/api/v1/me/layouts/"+id, map[string]any{"widgets": []map[string]any{{"widget_id": "folders", "x": 0, "y": 0, "w": 8, "h": 1}}})
	if err := e.app.Pool.QueryRow(`SELECT field, old_value, new_value FROM audit_log WHERE entity = 'layout' AND entity_id = $1 AND reason = 'layout.updated' AND field = 'widgets'`, id).Scan(&field, &old, &next); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(old, "files") || !strings.Contains(next, "folders") || strings.Contains(old, "Renamed") || strings.Contains(next, "Renamed") {
		t.Fatalf("overwrite audit %q -> %q", old, next)
	}
	if e.staff.do("DELETE", "/api/v1/me/layouts/"+id, nil).code != http.StatusNoContent {
		t.Fatal("delete")
	}
	if err := e.app.Pool.QueryRow(`SELECT old_value, new_value FROM audit_log WHERE entity = 'layout' AND entity_id = $1 AND reason = 'layout.deleted'`, id).Scan(&old, &next); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(old, "folders") || next != "" {
		t.Fatalf("delete audit %q -> %q", old, next)
	}
	if err := e.app.Pool.QueryRow(`SELECT summary FROM events WHERE action = 'layout.deleted' AND record_id = $1`, id).Scan(&summary); err != nil || summary != "Deleted a saved layout" || strings.Contains(summary, "Renamed") {
		t.Fatalf("delete summary %q %v", summary, err)
	}
}

// An admin customizes a page and saves the arrangement as the layout staff start from.
// A new staff user sees it; a staff user cannot set or read role layouts; home's role
// layouts are unchanged; the setup bar offers the picker to admins only.
func TestAdminSetsRoleStartingLayoutForAPage(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Rook", nil)
	path := "/practice/matters/" + id + "/files"
	homeRole := []dashboard.LayoutWidget{{WidgetID: "upcoming-deadlines", X: 0, Y: 0, W: 6, H: 4}}
	e.admin.must(http.StatusOK, "PUT", "/api/v1/role-layouts/staff", map[string]any{"role": "staff", "widgets": homeRole})
	homeBefore := e.admin.must(http.StatusOK, "GET", "/api/v1/role-layouts/staff", nil).body

	// The picker shows for an admin in Customize, never for staff or outside Customize.
	edit := e.admin.must(http.StatusOK, "GET", path+"?edit=1", nil).body
	has(t, edit, `id="role-start"`, `action="/pages/matter-files/role-layout"`, "Use as the starting layout for", `<option value="staff">Staff</option>`, "Set starting layout")
	lacks(t, e.admin.must(http.StatusOK, "GET", path, nil).body, `id="role-start"`)
	lacks(t, e.staff.must(http.StatusOK, "GET", path+"?edit=1", nil).body, `id="role-start"`, "Use as the starting layout for")
	lacks(t, e.atty.must(http.StatusOK, "GET", path+"?edit=1", nil).body, `id="role-start"`)

	// The admin arranges the page, then gives it to staff from the setup bar.
	v := url.Values{"back": {path}}
	e.admin.form("/pages/matter-files/panels/upload/hide", v)
	e.admin.form("/pages/matter-files/panels/folders/side", v)
	r := e.admin.form("/pages/matter-files/role-layout", url.Values{"back": {path}, "role": {"staff"}})
	if strings.Contains(r.loc, "error=") || !strings.Contains(r.loc, "edit=1") {
		t.Fatalf("role layout post went to %s", r.loc)
	}
	rl := e.admin.must(http.StatusOK, "GET", "/api/v1/role-layouts/staff?page=matter-files", nil)
	if rl.json["page"] != "matter-files" || panelOrder(t, rl) != "-upload files|folders" {
		t.Fatalf("staff role layout %s", rl.body)
	}
	// A new staff user starts from it, on the page and in the API.
	nia := e.enroll("Nia New", "nia@firm.example", domain.RoleStaff)
	page := nia.must(http.StatusOK, "GET", path, nil).body
	lacks(t, page, `data-panel="upload"`)
	has(t, page, `<aside class="matter-side"`)
	before(t, page, `<aside class="matter-side"`, `data-panel="folders"`)
	if got := panelOrder(t, nia.must(http.StatusOK, "GET", "/api/v1/me/layout?page=matter-files", nil)); got != "-upload files|folders" {
		t.Fatalf("new staff starts from %q", got)
	}
	// Reset offers it as the standard layout.
	opts := items(t, nia.must(http.StatusOK, "GET", "/api/v1/me/layout-reset-options?page=matter-files", nil))
	if len(opts) != 1 || opts[0]["name"] != "Standard layout" {
		t.Fatalf("reset options %v", opts)
	}
	// Other roles keep the page's declared order.
	has(t, e.atty.must(http.StatusOK, "GET", path, nil).body, `data-panel="upload"`, `class="matter-grid one"`)
	// A staff user cannot set or read role layouts, of a page or of home.
	put := map[string]any{"role": "staff", "widgets": []map[string]any{{"widget_id": "upload", "x": 0, "y": 0, "w": 8, "h": 1}}}
	for _, p := range []string{"/api/v1/role-layouts/staff?page=matter-files", "/api/v1/role-layouts/staff"} {
		if r := e.staff.do("PUT", p, put); r.code != http.StatusForbidden {
			t.Fatalf("staff PUT %s: %d %s", p, r.code, r.body)
		}
		if r := e.staff.do("GET", p, nil); r.code != http.StatusForbidden {
			t.Fatalf("staff GET %s: %d", p, r.code)
		}
	}
	if r := e.staff.do("POST", "/pages/matter-files/role-layout", url.Values{"csrf": {e.staff.csrf}, "back": {path}, "role": {"staff"}}); r.code != http.StatusSeeOther || !strings.Contains(r.loc, "error=") {
		t.Fatalf("staff form: %d %s", r.code, r.loc)
	}
	// The admin's API checks the page's panels and the body's page.
	if r := e.admin.do("PUT", "/api/v1/role-layouts/staff?page=matter-files", map[string]any{"role": "staff", "widgets": []map[string]any{{"widget_id": "nope", "x": 0, "y": 0, "w": 8, "h": 1}}}); r.code != http.StatusBadRequest {
		t.Fatalf("unknown panel: %d %s", r.code, r.body)
	}
	if r := e.admin.do("PUT", "/api/v1/role-layouts/staff?page=matter-files", map[string]any{"role": "staff", "page": "matter", "widgets": []any{}}); r.code != http.StatusBadRequest {
		t.Fatalf("body page mismatch: %d %s", r.code, r.body)
	}
	e.admin.must(http.StatusOK, "PUT", "/api/v1/role-layouts/attorney?page=matter-files", map[string]any{"role": "attorney", "page": "matter-files",
		"widgets": []map[string]any{{"widget_id": "files", "x": 0, "y": 0, "w": 8, "h": 1}}})
	before(t, e.atty.must(http.StatusOK, "GET", path, nil).body, `data-panel="files"`, `data-panel="upload"`)
	// Home's role layout is as it was.
	if got := e.admin.must(http.StatusOK, "GET", "/api/v1/role-layouts/staff", nil).body; got != homeBefore {
		t.Fatalf("home role layout changed:\n%s\n%s", homeBefore, got)
	}
	if !strings.Contains(homeBefore, `"page":"home"`) || !strings.Contains(homeBefore, "upcoming-deadlines") {
		t.Fatalf("home role layout %s", homeBefore)
	}
	var audited int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity = 'role_layout' AND field = 'staff/matter-files' AND actor_id = $1`, e.admin.id).Scan(&audited); err != nil || audited < 1 {
		t.Fatalf("role layout audit rows %d %v", audited, err)
	}
	var published int
	if err := e.app.Pool.QueryRow(`SELECT count(*) FROM events WHERE action = 'setting.updated' AND summary = 'Starting layout for staff on matter-files'`).Scan(&published); err != nil || published < 1 {
		t.Fatalf("role layout events %d %v", published, err)
	}

	// Migration 2420 down drops page role layouts and keeps home's. Up creates the
	// page table again; home still reads from role_layouts.
	ms, err := dashboard.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var up, down string
	for _, m := range ms {
		if m.Version == 2420 {
			parts := strings.SplitN(m.SQL, "-- +goose Down", 2)
			up, down = strings.TrimPrefix(parts[0], "-- +goose Up"), parts[1]
		}
	}
	if up == "" || down == "" {
		t.Fatal("migration 2420 has no up and down")
	}
	pool, err := db.OpenPostgres(e.dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ctx := context.Background()
	count := func(q string) int {
		t.Helper()
		var n int
		if err := pool.QueryRowContext(ctx, q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM role_page_layouts WHERE page = 'matter-files'`); n != 2 {
		t.Fatalf("page role layouts before down: %d", n)
	}
	if _, err := pool.ExecContext(ctx, down); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := count(`SELECT count(*) FROM role_layouts WHERE role = 'staff' AND widgets LIKE '%upcoming-deadlines%'`); n != 1 {
		t.Fatalf("home role layouts after down: %d", n)
	}
	if n := count(`SELECT count(*) FROM information_schema.tables WHERE table_name = 'role_page_layouts'`); n != 0 {
		t.Fatal("role_page_layouts left after down")
	}
	if _, err := pool.ExecContext(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	if n := count(`SELECT count(*) FROM role_layouts WHERE role = 'staff' AND widgets LIKE '%upcoming-deadlines%'`); n != 1 {
		t.Fatalf("home row after up: %d", n)
	}
	if got := e.admin.must(http.StatusOK, "GET", "/api/v1/role-layouts/staff", nil).body; got != homeBefore {
		t.Fatalf("home role layout after down and up:\n%s\n%s", homeBefore, got)
	}
}
