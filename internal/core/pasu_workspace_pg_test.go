package core

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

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
	const layoutPath = "/api/v1/me/layout?page=pasu"
	peerBefore := peer.must(http.StatusOK, "GET", layoutPath, nil).body
	adminBefore := d.admin.must(http.StatusOK, "GET", layoutPath, nil).body
	prefs := func(c *client, w, h, order, lbl string) {
		boardForm(t, c, "preferences", "firm", url.Values{"panel": {"firm-board"}, "width": {w}, "height": {h}, "default_columns": {order}, "default_label_open": {lbl}})
	}
	prefs(d.staff, "5", "3", "done,open,waived", "Needs action")
	compact := d.staff.must(http.StatusOK, "GET", layoutPath, nil).body
	d.staff.must(http.StatusSeeOther, "POST", "/pages/pasu/layouts", url.Values{"name": {"Compact firm"}, "back": {"/pasu?view=firm"}})
	prefs(d.staff, "7", "4", "open,waived,done", "New work")
	d.staff.must(http.StatusSeeOther, "POST", "/pages/pasu/layouts", url.Values{"name": {"Wide firm"}, "back": {"/pasu?view=firm"}})
	list := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/me/layouts?page=pasu", nil))
	var compactID string
	for _, x := range list {
		if x["name"] == "Compact firm" {
			compactID = str(t, x, "id")
		}
	}
	if compactID == "" {
		t.Fatalf("missing named setup: %v", list)
	}
	d.staff.must(http.StatusOK, "POST", "/api/v1/me/layouts/"+compactID+"/apply?page=pasu", nil)
	if got := d.staff.must(http.StatusOK, "GET", layoutPath, nil).body; !strings.Contains(got, "Needs action") || !strings.Contains(compact, "Needs action") {
		t.Fatal("saved filter-only presentation did not return on apply")
	}
	peer.must(http.StatusNotFound, "POST", "/api/v1/me/layouts/"+compactID+"/apply?page=pasu", nil)
	d.admin.must(http.StatusOK, "GET", "/pasu?view=firm&member="+d.staffID, nil)
	if got := d.admin.must(http.StatusOK, "GET", layoutPath, nil).body; got != adminBefore {
		t.Fatal("admin inspection changed its own layout")
	}
	if got := peer.must(http.StatusOK, "GET", layoutPath, nil).body; got != peerBefore {
		t.Fatal("another person's layout changed")
	}
	prefs(peer, "4", "2", "waived,open,done", "Peer only")
	if got := d.staff.must(http.StatusOK, "GET", layoutPath, nil).body; strings.Contains(got, "Peer only") {
		t.Fatal("peer's independent layout leaked")
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": false})
	if got := d.staff.must(http.StatusOK, "GET", layoutPath, nil).body; !strings.Contains(got, "Needs action") {
		t.Fatal("turning off board discarded preset")
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": true})
	d.restart()
	rendered := d.staff.must(http.StatusOK, "GET", "/pasu?view=firm", nil).body
	if !strings.Contains(rendered, "Needs action") || !strings.Contains(rendered, boardID) {
		t.Fatal("re-enabled native board lost its preset or shared task")
	}
	if got := d.staff.must(http.StatusOK, "GET", taskPath, nil).json; num(t, got, "version") != 3 || got["state"] != "open" {
		t.Fatalf("layout operations modified canonical task: %v", got)
	}
}
