package core

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// Clearing takes finished work off everybody's boards and changes nothing else.
func TestPGPasuClearedTasksLeaveTheBoardAndComeBack(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := func(title, owner, state string, more ...string) string {
		t.Helper()
		body := map[string]any{"title": title, "assignee_id": owner}
		if len(more) > 0 {
			body["priority"] = more[0]
		}
		id := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, body).json, "id")
		if state != "open" {
			d.staff.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+id, map[string]any{"version": 1, "state": state})
		}
		return id
	}
	const firm, my = "/pasu?view=firm", "/pasu?view=my"
	const cleared = "&filters=1&cleared=1"
	on := func(c *client, page, id string) bool {
		t.Helper()
		return strings.Contains(c.must(http.StatusOK, "GET", page, nil).body, `<article class="pasu-card" id="task-`+id+`"`)
	}
	want := func(c *client, page, id string, shown bool) {
		t.Helper()
		if got := on(c, page, id); got != shown {
			t.Fatalf("%s shows %s: %v, want %v", page, id, got, shown)
		}
	}
	mine, theirs := task("Synthetic finished task", d.staffID, "done"), task("Synthetic colleague task", d.attyID, "done", "urgent")
	waived, open := task("Synthetic waived task", d.staffID, "waived"), task("Synthetic open task", d.staffID, "open")

	// One card: gone from every board, for everyone, and otherwise as it was.
	before := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+mine, nil).body
	boardForm(t, d.staff, "clear", "my", url.Values{"task_id": {mine}})
	for _, c := range []*client{d.staff, d.atty} {
		want(c, firm, mine, false)
		want(c, firm+cleared, mine, true)
	}
	want(d.staff, my, mine, false)
	want(d.staff, my+cleared, mine, true)
	want(d.staff, my+cleared, theirs, false)
	want(d.staff, firm+cleared, theirs, false)
	if after := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+mine, nil).body; after != before {
		t.Fatalf("clearing changed the task: %s, was %s", after, before)
	}
	if n := d.count(`SELECT count(*) FROM audit_log WHERE entity='pasu_task' AND entity_id=$1 AND field='cleared' AND new_value='true'`, mine); n != 1 {
		t.Fatalf("%d records of the clearing, want 1", n)
	}
	board := d.staff.must(http.StatusOK, "GET", firm, nil).body
	if !strings.Contains(board, "Show 1 cleared") || !strings.Contains(board, `data-confirm="Clear 1 task from Done?`) {
		t.Fatal("the board doesn't lead to its cleared tasks, or doesn't say what Clear all takes")
	}
	// It can still be opened by its link, and put back.
	if card := f02CardArticle(t, d.staff.must(http.StatusOK, "GET", my+"&card="+mine, nil).body, mine); !strings.Contains(card, "Put back") || strings.Contains(card, `class="pasu-move"`) {
		t.Fatalf("a cleared card offers the wrong things: %s", card)
	}
	// Its box offers every column, also those that the page of cleared tasks leaves out.
	if box := d.staff.must(http.StatusOK, "GET", my+cleared+"&card="+mine, nil).body; !strings.Contains(box, `name="new_state" value="open"`) || !strings.Contains(box, `name="new_state" value="in_progress"`) {
		t.Fatal("a cleared task can't be opened again from its box")
	}
	if back := boardForm(t, d.atty, "restore", "firm", url.Values{"task_id": {mine}, "cleared": {"1"}, "filters": {"1"}}); f02RedirectQuery(t, back.loc).Get("cleared") != "1" {
		t.Fatalf("putting a task back left the page of cleared tasks: %s", back.loc)
	}
	want(d.staff, firm, mine, true)

	// Open work can't be cleared, and a cleared task that moves again is back at once.
	form := url.Values{"task_id": {open}, "view": {"firm"}, "csrf": {d.staff.csrf}}
	if got := d.staff.do("POST", "/pasu/actions/clear", form); got.code != http.StatusConflict {
		t.Fatalf("clearing an open task answered %d", got.code)
	}
	boardForm(t, d.staff, "clear", "firm", url.Values{"task_id": {waived}})
	d.staff.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+waived, map[string]any{"version": 2, "title": "Synthetic waived task, renamed"})
	want(d.staff, firm, waived, false)
	d.staff.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+waived, map[string]any{"version": 3, "state": "open"})
	want(d.staff, firm, waived, true)
	d.staff.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+waived, map[string]any{"version": 4, "state": "waived"})
	want(d.staff, firm, waived, true)

	// Clear all takes the column as it was drawn: what the filter shows, and nothing that
	// was finished since.
	all := func(c *client, page, tab, column string) resp {
		t.Helper()
		body := c.must(http.StatusOK, "GET", page, nil).body
		for _, one := range regexp.MustCompile(`(?s)<form class="pasu-clear-all".*?</form>`).FindAllString(body, -1) {
			if f02Hidden(one, "column") == column {
				late := task("Synthetic task finished meanwhile", d.staffID, "done", "urgent")
				res := boardForm(t, c, "clear", tab, url.Values{"column": {column}, "scope": {f02Hidden(one, "scope")}, "seen": {f02Hidden(one, "seen")}})
				want(c, firm, late, true)
				return res
			}
		}
		t.Fatalf("%s has no Clear all for %s", page, column)
		return resp{}
	}
	undo := all(d.staff, firm+"&filters=1&priority=urgent", "firm", "done")
	want(d.staff, firm, theirs, false)
	want(d.staff, firm, mine, true)
	want(d.staff, firm, waived, true)
	q := f02RedirectQuery(t, undo.loc)
	if q.Get("notice") != "Cleared 1 task." || !strings.Contains(d.staff.must(http.StatusOK, "GET", undo.loc, nil).body, `data-board-undo`) {
		t.Fatalf("Clear all doesn't say what it did or can't be undone: %s", undo.loc)
	}
	boardForm(t, d.staff, "restore", "firm", url.Values{"undo": {q.Get("undo")}})
	want(d.staff, firm, theirs, true)
	all(d.staff, my, "my", "done")
	want(d.staff, firm, mine, false)
	want(d.staff, firm, theirs, true)

	// Only staff who may change tasks can clear them.
	boardFormRefused := func(c *client, code int, fields url.Values) {
		t.Helper()
		fields.Set("view", "firm")
		fields.Set("csrf", c.csrf)
		if got := c.do("POST", "/pasu/actions/clear", fields); got.code != code {
			t.Fatalf("clearing answered %d, want %d", got.code, code)
		}
	}
	boardFormRefused(d.acct, http.StatusForbidden, url.Values{"task_id": {theirs}})
	boardFormRefused(d.staff, http.StatusBadRequest, url.Values{"column": {"open"}, "seen": {"1"}})
	boardFormRefused(d.staff, http.StatusNotFound, url.Values{"task_id": {"nothing"}})
	look := d.admin.must(http.StatusOK, "GET", firm+"&member="+d.attyID, nil).body
	if strings.Contains(look, "/pasu/actions/clear") {
		t.Fatal("inspecting somebody's board offers to clear it")
	}
}
