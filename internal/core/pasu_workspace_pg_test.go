package core

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
)

func boardForm(t *testing.T, c *client, op, tab string, fields url.Values) resp {
	t.Helper()
	fields.Set("view", tab)
	fields.Set("csrf", c.csrf)
	return c.must(http.StatusSeeOther, "POST", "/pasu/actions/"+op, fields)
}

func TestPGPasuWorkspaceSwitchesAndRoles(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	if guest := newClient(t, d.srv.URL).must(http.StatusSeeOther, "GET", "/pasu", nil); guest.loc != "/login" {
		t.Fatalf("signed-out workspace did not redirect to the login page: %s", guest.loc)
	}
	d.acct.must(http.StatusForbidden, "GET", "/pasu", nil)
	settings := []pasu.Surface{pasu.KanbanInbox, pasu.Bots, pasu.Chat}
	for mask := 0; mask < 8; mask++ {
		for i, key := range settings {
			d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(key), map[string]any{"value": mask&(1<<i) != 0})
		}
		nav := d.staff.must(http.StatusOK, "GET", "/api/v1/nav/context", nil).body
		visible := strings.Contains(nav, `"id":"pasu"`)
		if visible != (mask != 0) || (visible && strings.Index(nav, `"id":"pasu"`) > strings.Index(nav, `"id":"matters"`)) {
			t.Fatalf("native sidebar order/availability inconsistent for %03b: %s", mask, nav)
		}
		noPasu := d.acct.must(http.StatusOK, "GET", "/api/v1/nav/context", nil).body
		if strings.Contains(noPasu, `"id":"pasu"`) {
			t.Fatal("accountant received a Pasu link")
		}
		if mask == 0 {
			d.staff.must(http.StatusForbidden, "GET", "/pasu", nil)
		} else {
			page := d.staff.must(http.StatusOK, "GET", "/pasu", nil).body
			for _, tab := range []struct {
				view string
				bit  int
			}{{"my", 1}, {"firm", 1}, {"inbox", 1}, {"bots", 2}, {"chat", 4}} {
				want := mask&tab.bit != 0
				if strings.Contains(page, `href="/pasu?view=`+tab.view+`"`) != want {
					t.Fatalf("view %s availability inconsistent on %03b", tab.view, mask)
				}
				status := http.StatusForbidden
				if want {
					status = http.StatusOK
				}
				d.staff.must(status, "GET", "/pasu?view="+tab.view, nil)
			}
		}
		if mask&1 == 0 {
			d.staff.must(http.StatusForbidden, "POST", "/pasu/actions/create", url.Values{"view": {"firm"}, "title": {"Disabled board must refuse"}})
			d.staff.must(http.StatusOK, "GET", pasuTaskPath, nil)
		}
	}
	if pages := d.acct.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body; strings.Contains(pages, `"id":"pasu"`) {
		t.Fatal("accountant received Pasu layout metadata")
	}
	d.acct.must(http.StatusNotFound, "GET", "/api/v1/me/layout?page=pasu", nil)
}

func TestPGPasuWorkspaceHandoffLayoutAndNotifications(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic Pasu peer", "pasu-peer@firm.example", domain.RoleStaff)
	matter, _ := d.matter("Synthetic Pasu workspace matter", "", nil)
	created := d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Synthetic document checklist", "matter_id": matter, "assignee_id": d.staffID, "priority": "high"})
	task := str(t, created.json, "id")
	taskPath := pasuTaskPath + "/" + task
	boardID := `data-task-id="` + task + `"`
	assertBoard := func(c *client, page string, want bool) {
		t.Helper()
		got := c.must(http.StatusOK, "GET", page, nil).body
		if strings.Contains(got, boardID) != want {
			t.Fatalf("wrong canonical task visibility at %s, wanted=%v", page, want)
		}
	}
	assertBoard(d.staff, "/pasu?view=my", true)
	assertBoard(peer, "/pasu?view=my", false)
	assertBoard(peer, "/pasu?view=firm&matter_id="+matter, true)
	assertBoard(peer, "/pasu?view=firm&filters=1&priority=low", false)
	// Host UI POSTs reuse sessions and CSRF, rather than accepting form authors.
	if bad := d.staff.do("POST", "/pasu/actions/move", url.Values{"view": {"firm"}, "task_id": {task}, "version": {"1"}, "new_state": {"done"}}, "X-CSRF-Token", ""); bad.code != http.StatusForbidden {
		t.Fatalf("board form without CSRF was not refused: %d", bad.code)
	}
	boardForm(t, d.staff, "send", "my", url.Values{"task_id": {task}, "recipient_id": {string(peerID)}, "request_key": {"synthetic-workspace-send"}})
	boardForm(t, d.staff, "send", "my", url.Values{"task_id": {task}, "recipient_id": {string(peerID)}, "request_key": {"synthetic-workspace-send"}})
	box := items(t, peer.must(http.StatusOK, "GET", pasuInboxPath, nil))
	if len(box) != 1 || box[0]["task_id"] != task {
		t.Fatalf("replayed native handoff did not point to the one task: %v", box)
	}
	receipt := str(t, box[0], "id")
	if strings.Contains(d.staff.must(http.StatusOK, "GET", "/pasu?view=inbox", nil).body, receipt) {
		t.Fatal("sender saw the peer receipt")
	}
	inspection := d.admin.must(http.StatusOK, "GET", "/pasu?view=inbox&member="+string(peerID), nil).body
	if !strings.Contains(inspection, receipt) || strings.Contains(inspection, "/pasu/actions/accept") || !strings.Contains(inspection, "inspection") {
		t.Fatal("inspection did not preserve independent recipient action")
	}
	if bad := d.admin.do("POST", "/pasu/actions/accept", url.Values{"view": {"inbox"}, "member": {string(peerID)}, "inbox_id": {receipt}, "version": {"1"}}); bad.code != http.StatusForbidden {
		t.Fatalf("inspection bypass: %d", bad.code)
	}
	boardForm(t, peer, "delegate", "inbox", url.Values{"inbox_id": {receipt}, "recipient_id": {d.attyID}, "request_key": {"synthetic-forward"}})
	forward := items(t, d.atty.must(http.StatusOK, "GET", pasuInboxPath, nil))
	if len(forward) != 1 || forward[0]["task_id"] != task {
		t.Fatalf("forward did not retain canonical task: %v", forward)
	}
	boardForm(t, peer, "accept", "inbox", url.Values{"inbox_id": {receipt}, "version": {"1"}})
	boardForm(t, peer, "accept", "inbox", url.Values{"inbox_id": {receipt}, "version": {"1"}})
	assertBoard(peer, "/pasu?view=my", true)
	assertBoard(d.staff, "/pasu?view=my", false)
	current := d.staff.must(http.StatusOK, "GET", taskPath, nil).json
	if current["assignee_id"] != string(peerID) || num(t, current, "version") != 2 {
		t.Fatalf("acceptance was not exactly once: %v", current)
	}
	notifyCount := func(id string) int {
		t.Helper()
		var n int
		if err := d.app.Pool.QueryRow(`SELECT count(*) FROM core.notifications WHERE user_id=$1 AND kind='pasu_task'`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if notifyCount(string(peerID)) != 1 || notifyCount(d.attyID) != 1 || notifyCount(d.staffID) != 0 {
		t.Fatal("handoff notices were not private and deduplicated")
	}
	boardForm(t, d.atty, "assign", "firm", url.Values{"task_id": {task}, "version": {"2"}, "assignee_id": {d.staffID}})
	if notifyCount(d.staffID) != 1 {
		t.Fatal("real direct assignment did not produce one notice")
	}
	boardForm(t, d.atty, "assign", "firm", url.Values{"task_id": {task}, "version": {"3"}, "assignee_id": {d.staffID}})
	if notifyCount(d.staffID) != 1 {
		t.Fatal("same-assignee no-op delivered another notice")
	}
	if stale := peer.do("POST", "/pasu/actions/move", url.Values{"view": {"firm"}, "task_id": {task}, "version": {"2"}, "new_state": {"done"}}); stale.code != http.StatusConflict {
		t.Fatalf("stale board write %d", stale.code)
	}
	low := d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic low priority companion", "matter_id": matter, "assignee_id": d.staffID, "priority": "low",
	})
	lowCard := `data-task-id="` + str(t, low.json, "id") + `"`
	const (
		layoutPath = "/api/v1/me/layout?page=pasu"
		setupsPath = "/api/v1/me/layouts?page=pasu"
		rolePath   = "/api/v1/role-layouts/staff?page=pasu"
		firmView   = "/pasu?view=firm"
		panelID    = "firm-board"
	)
	working := func(c *client) []dashboard.LayoutWidget {
		t.Helper()
		response := c.must(http.StatusOK, "GET", layoutPath, nil)
		var layout dashboard.Layout
		if err := json.Unmarshal([]byte(response.body), &layout); err != nil || layout.Page != "pasu" || len(layout.Widgets) == 0 {
			t.Fatalf("invalid Pasu working layout: %v, %s", err, response.body)
		}
		// GET uses a fresh request timestamp. Compare only the saved panels,
		// not the response envelope.
		return layout.Widgets
	}
	assertWorking := func(c *client, want []dashboard.LayoutWidget) {
		t.Helper()
		if got := working(c); !reflect.DeepEqual(got, want) {
			t.Fatalf("working panels changed: got %+v, want %+v", got, want)
		}
	}
	filteredCards := func(c *client, high, low bool, label string) {
		t.Helper()
		body := c.must(http.StatusOK, "GET", firmView, nil).body
		if strings.Contains(body, boardID) != high || strings.Contains(body, lowCard) != low ||
			(label != "" && !strings.Contains(body, label)) {
			t.Fatalf("actual firm board cards/labels did not follow saved preferences: high=%v low=%v label=%q", high, low, label)
		}
	}
	withPanel := func(widgets []dashboard.LayoutWidget, w, h int, priority, label string) []dashboard.LayoutWidget {
		t.Helper()
		out := append([]dashboard.LayoutWidget(nil), widgets...)
		for i := range out {
			if out[i].WidgetID == panelID {
				out[i].W, out[i].H = w, h
				out[i].Filters = map[string]string{"priority": priority, "label_open": label}
				return out
			}
		}
		t.Fatal("firm-board panel missing from layout")
		return nil
	}
	prefs := func(c *client, w, h, order, label, priority string) {
		t.Helper()
		boardForm(t, c, "preferences", "firm", url.Values{
			"panel": {panelID}, "width": {w}, "height": {h}, "default_columns": {order},
			"default_label_open": {label}, "default_priority": {priority},
		})
	}
	save := func(c *client, name string) string {
		t.Helper()
		c.must(http.StatusSeeOther, "POST", "/pages/pasu/layouts", url.Values{"name": {name}, "back": {firmView}})
		for _, setup := range items(t, c.must(http.StatusOK, "GET", setupsPath, nil)) {
			if setup["name"] == name {
				return str(t, setup, "id")
			}
		}
		t.Fatalf("missing saved setup %q", name)
		return ""
	}
	layoutAction := func(id, op string) string {
		return "/api/v1/me/layouts/" + id + "/" + op + "?page=pasu"
	}
	peerBefore, adminBefore := working(peer), working(d.admin)
	filteredCards(d.staff, true, true, "")
	prefs(d.staff, "5", "3", "done,open,waived", "Needs action", "low")
	compact := working(d.staff)
	filteredCards(d.staff, false, true, "Needs action")
	compactID := save(d.staff, "Compact firm")
	prefs(d.staff, "7", "4", "open,waived,done", "New work", "high")
	wide := working(d.staff)
	filteredCards(d.staff, true, false, "New work")
	wideID := save(d.staff, "Wide firm")
	d.staff.must(http.StatusOK, "POST", layoutAction(compactID, "apply"), nil)
	assertWorking(d.staff, compact)
	filteredCards(d.staff, false, true, "Needs action")
	peer.must(http.StatusNotFound, "POST", layoutAction(compactID, "apply"), nil)
	assertWorking(peer, peerBefore)
	filteredCards(peer, true, true, "")

	// Create a named preset without setting the peer's working layout, then
	// choose it as that user's default. The unqualified board read must use it.
	peerDefault := withPanel(peerBefore, 4, 2, "high", "Peer only")
	peerSetup := peer.must(http.StatusCreated, "POST", setupsPath, map[string]any{"name": "Peer default", "widgets": peerDefault}).json
	peerSetupID := str(t, peerSetup, "id")
	setDefault := peer.must(http.StatusOK, "POST", layoutAction(peerSetupID, "default"), nil).json
	if setDefault["default"] != true {
		t.Fatalf("peer preset was not marked default: %v", setDefault)
	}
	assertWorking(peer, peerDefault)
	filteredCards(peer, true, false, "Peer only")
	assertWorking(d.staff, compact)

	roleDefault := withPanel(peerBefore, 6, 2, "low", "Role triage")
	d.admin.must(http.StatusOK, "PUT", rolePath, map[string]any{"role": "staff", "page": "pasu", "widgets": roleDefault})
	peer.must(http.StatusForbidden, "PUT", rolePath, map[string]any{"widgets": peerDefault})
	d.staff.must(http.StatusOK, "POST", layoutAction(wideID, "apply"), nil)
	assertWorking(d.staff, wide)
	filteredCards(d.staff, true, false, "New work")
	options := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/me/layout-reset-options?page=pasu", nil))
	var roleID string
	for _, option := range options {
		if option["name"] == "Role default (Staff)" {
			roleID = str(t, option, "id")
		}
	}
	if roleID != string(dashboard.RoleOptionID) {
		t.Fatalf("Pasu role default was not offered as a reset: %v", options)
	}
	manual := d.staff.must(http.StatusOK, "GET", firmView+"&filters=1&priority=high&edit=1", nil).body
	if strings.Contains(manual, "name=\"back\" value=\"/pasu?filters=1") {
		t.Fatal("native layout controls carry transient task filters")
	}
	reset := d.staff.must(http.StatusSeeOther, "POST", "/pages/pasu/reset", url.Values{"layout_id": {roleID}, "back": {firmView}})
	d.staff.must(http.StatusOK, "GET", reset.loc, nil)
	assertWorking(d.staff, roleDefault)
	filteredCards(d.staff, false, true, "Role triage")
	assertWorking(peer, peerDefault)
	filteredCards(peer, true, false, "Peer only")

	// Inspect a real subject, but never write or inherit their preferences.
	assertWorking(d.admin, adminBefore)
	d.admin.must(http.StatusOK, "POST", "/api/v1/me/layout/panels/firm-board/hide?page=pasu", nil)
	hiddenAdmin := working(d.admin)
	assertBoard(d.admin, firmView, false)
	assertBoard(d.admin, firmView+"&member="+d.staffID, true)
	assertWorking(d.admin, hiddenAdmin)
	assertWorking(d.staff, roleDefault)
	assertWorking(peer, peerDefault)
	d.staff.must(http.StatusOK, "POST", layoutAction(compactID, "apply"), nil)

	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": false})
	d.staff.must(http.StatusForbidden, "GET", firmView, nil)
	assertWorking(d.staff, compact)
	assertWorking(peer, peerDefault)
	if setups := items(t, d.staff.must(http.StatusOK, "GET", setupsPath, nil)); len(setups) != 2 {
		t.Fatalf("turning off the board discarded named presets: %v", setups)
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": true})
	d.restart()
	assertWorking(d.staff, compact)
	assertWorking(peer, peerDefault)
	filteredCards(d.staff, false, true, "Needs action")
	filteredCards(peer, true, false, "Peer only")
	if got := d.staff.must(http.StatusOK, "GET", taskPath, nil).json; num(t, got, "version") != 3 || got["state"] != "open" {
		t.Fatalf("layout operations modified canonical task: %v", got)
	}
}
