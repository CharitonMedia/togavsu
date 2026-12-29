package core

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// The opened task changes everything at once, as one version-checked change.
func TestPGPasuOpenedTaskSavesEverythingAtOnce(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, _ := d.matter("Synthetic opened task matter", "", nil)
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic misspeled task", "matter_id": matter, "assignee_id": d.staffID,
	}).json, "id")
	path := pasuTaskPath + "/" + task
	box := func(c *client) string {
		t.Helper()
		return c.must(http.StatusOK, "GET", "/pasu/task?view=my&card="+task, nil).body
	}
	first := box(d.staff)
	for _, want := range []string{"Synthetic misspeled task", "Synthetic opened task matter", `action="/pasu/actions/save"`, `name="new_state" value="open" checked`, `name="new_priority" value="normal" checked`, `value="` + d.staffID + `" selected`} {
		if !strings.Contains(first, want) {
			t.Fatalf("the opened task lacks %q: %s", want, first)
		}
	}
	if strings.Contains(first, "<html") || strings.Contains(first, "pasu-column\"") {
		t.Fatal("opening a task sent the whole page")
	}
	form := func(version string) url.Values {
		return url.Values{"task_id": {task}, "version": {version}, "card": {task}, "title": {"Synthetic misspelled task"},
			"description": {"First line\r\nSecond line"}, "new_state": {"in_progress"}, "assignee_id": {d.attyID},
			"due_on": {"2027-01-04"}, "new_priority": {"urgent"}, "new_lane": {"Drafting"}, "comment": {"Called the clerk.\r\nNo answer."}}
	}
	saved := boardForm(t, d.staff, "save", "my", form("1"))
	if strings.Contains(saved.loc, "card=") {
		t.Fatalf("saving left the task open: %s", saved.loc)
	}
	row := d.staff.must(http.StatusOK, "GET", path, nil).json
	for field, want := range map[string]any{"title": "Synthetic misspelled task", "description": "First line\nSecond line", "state": "open", "in_progress": true,
		"assignee_id": d.attyID, "due_on": "2027-01-04", "priority": "urgent", "lane": "Drafting", "matter_id": matter} {
		if row[field] != want {
			t.Fatalf("%s is %v, want %v", field, row[field], want)
		}
	}
	if n := d.count(`SELECT count(*) FROM core.notifications WHERE user_id=$1 AND kind='pasu_task'`, d.attyID); n != 1 {
		t.Fatalf("the new owner got %d notices, want 1", n)
	}
	reopened := box(d.atty)
	if !strings.Contains(reopened, "Called the clerk.\nNo answer.") || !strings.Contains(reopened, "Drafting") {
		t.Fatalf("the comment or lane is missing: %s", reopened)
	}
	board := d.staff.must(http.StatusOK, "GET", "/pasu?view=firm", nil).body
	if !strings.Contains(board, `data-priority="urgent"`) || !regexp.MustCompile(`(?s)title="Comments">.*?</svg>1<`).MatchString(board) {
		t.Fatal("the card doesn't show how urgent it is or its comment")
	}

	// Posting a comment keeps the box open.
	stay := form(f02CardVersion(t, f02CardArticle(t, board, task)))
	stay.Set("comment", "Second call.")
	stay.Set("stay", "1")
	if again := boardForm(t, d.staff, "save", "firm", stay); f02RedirectQuery(t, again.loc).Get("card") != task {
		t.Fatalf("posting a comment closed the task: %s", again.loc)
	}

	// A change made meanwhile isn't overwritten, and nothing typed is lost.
	late := form("1")
	late.Set("view", "firm")
	late.Set("title", "Typed over an old copy")
	late.Set("comment", "Typed comment")
	late.Set("csrf", d.staff.csrf)
	refused := d.staff.do("POST", "/pasu/actions/save", late)
	if refused.code != http.StatusConflict {
		t.Fatalf("a stale save answered %d", refused.code)
	}
	for _, want := range []string{"Someone changed this task while you had it open", `value="Typed over an old copy"`, "Typed comment"} {
		if !strings.Contains(refused.body, want) {
			t.Fatalf("the refused change lost %q", want)
		}
	}
	if now := d.staff.must(http.StatusOK, "GET", path, nil).json; now["title"] != "Synthetic misspelled task" {
		t.Fatalf("a refused change was saved: %v", now["title"])
	}
	if n := d.count(`SELECT count(*) FROM pasu_task_comments WHERE task_id=$1`, task); n != 2 {
		t.Fatalf("%d comments, want 2", n)
	}
	// An empty name is turned down in the box as well, and rolls everything back.
	empty := form(f02Hidden(f02Form(t, refused.body, "/pasu/actions/save"), "version"))
	empty.Set("view", "firm")
	empty.Set("csrf", d.staff.csrf)
	empty.Set("title", " ")
	if got := d.staff.do("POST", "/pasu/actions/save", empty); got.code != http.StatusBadRequest || !strings.Contains(got.body, "enter a title") || !strings.Contains(got.body, "data-board-task") {
		t.Fatalf("an empty name: %d", got.code)
	}

	// Handing a task on from the page of its own notice leads back to the whole board: the
	// notice's page is only for the person who has the task.
	mine := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Synthetic task to hand on", "assignee_id": d.attyID}).json, "id")
	for i := 0; i < 60; i++ {
		d.staff.must(http.StatusCreated, "POST", pasuTaskPath+"/"+mine+"/comments", map[string]any{"body": fmt.Sprintf("Synthetic comment %d.", i)})
	}
	opened := d.atty.must(http.StatusOK, "GET", "/pasu/task?view=my&focus_task="+mine+"&card="+mine, nil).body
	if !strings.Contains(opened, "Synthetic comment 0.") || !strings.Contains(opened, "Synthetic comment 59.") {
		t.Fatal("the opened task doesn't show the whole conversation")
	}
	on := boardForm(t, d.atty, "save", "my", url.Values{"task_id": {mine}, "version": {"1"}, "focus_task": {mine}, "title": {"Synthetic task to hand on"},
		"new_state": {"open"}, "new_priority": {"normal"}, "assignee_id": {d.staffID}})
	if strings.Contains(on.loc, "focus_task") {
		t.Fatalf("handing a task on led back to its notice: %s", on.loc)
	}
	d.atty.must(http.StatusOK, "GET", on.loc, nil)

	// Reading follows the board's own rules.
	d.acct.must(http.StatusForbidden, "GET", "/pasu/task?view=firm&card="+task, nil)
	d.staff.must(http.StatusForbidden, "GET", "/pasu/task?view=my&member="+d.attyID+"&card="+task, nil)
	d.staff.must(http.StatusNotFound, "GET", "/pasu/task?view=firm&card=nothing", nil)
	d.staff.must(http.StatusForbidden, "GET", "/pasu/task?view=inbox&card="+task, nil)
	if look := d.admin.must(http.StatusOK, "GET", "/pasu/task?view=my&member="+d.attyID+"&card="+task, nil).body; strings.Contains(look, "/pasu/actions/") || !strings.Contains(look, "Synthetic misspelled task") {
		t.Fatal("inspecting somebody's task offered to change it, or didn't show it")
	}
}

// Finished work never pushes unfinished work off the board, and what is due first
// stands first.
func TestPGPasuBoardKeepsOpenWorkInView(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.page_size", map[string]any{"value": 2})
	add := func(title, due string, done bool) string {
		t.Helper()
		id := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": title, "due_on": due, "assignee_id": d.staffID}).json, "id")
		if done {
			d.staff.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+id, map[string]any{"version": 1, "state": "done"})
		}
		return id
	}
	first, later, undated := add("Oldest open task", "2026-01-05", false), add("Later open task", "2099-01-05", false), add("Undated open task", "", false)
	for _, title := range []string{"Done one", "Done two", "Done three"} {
		add(title, "", true)
	}
	body := d.staff.must(http.StatusOK, "GET", "/pasu?view=my", nil).body
	at := func(id string) int { return strings.Index(body, `data-task-id="`+id+`"`) }
	if at(first) < 0 || at(first) > at(later) || at(later) > at(undated) {
		t.Fatalf("open tasks are missing or out of order: %d %d %d", at(first), at(later), at(undated))
	}
	if strings.Count(body, "Done t") == 0 || strings.Contains(body, ">Done one<") {
		t.Fatal("the Done column didn't stop at a page of tasks")
	}
	older := regexp.MustCompile(`<a href="([^"]+)">Show older tasks</a>`).FindAllStringSubmatch(body, -1)
	if len(older) != 1 {
		t.Fatalf("%d links to older tasks, want 1 in Done", len(older))
	}
	if next := d.staff.must(http.StatusOK, "GET", strings.ReplaceAll(older[0][1], "&amp;", "&"), nil).body; !strings.Contains(next, ">Done one<") || strings.Contains(next, "Oldest open task") {
		t.Fatal("the link to older tasks doesn't show them")
	}
	if !strings.Contains(body, "Late 1") {
		t.Fatal("the board doesn't count what is late")
	}
	// A guide that nobody asked for no longer takes a third of the board.
	if strings.Contains(body, `data-panel="my-guide"`) {
		t.Fatal("the board guide is still open by default")
	}
}

// Adding from the column keeps the board's matter, and details go in with a new task.
func TestPGPasuQuickAdd(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, _ := d.matter("Synthetic quick matter", "", nil)
	body := d.staff.must(http.StatusOK, "GET", "/pasu?view=firm&matter_id="+matter, nil).body
	quick := regexp.MustCompile(`(?s)<form class="pasu-quick".*?</form>`).FindString(body)
	if f02Hidden(quick, "task_matter_id") != matter || f02Hidden(quick, "idempotency_key") == f02Hidden(f02CreateForm(t, body), "idempotency_key") {
		t.Fatalf("quick add form: %s", quick)
	}
	boardForm(t, d.staff, "create", "firm", url.Values{"title": {"Synthetic quick task"}, "description": {"A\r\nB"},
		"idempotency_key": {f02Hidden(quick, "idempotency_key")}, "task_matter_id": {matter}})
	rows := items(t, d.staff.must(http.StatusOK, "GET", pasuTaskPath+"?matter_id="+matter, nil))
	if len(rows) != 1 || rows[0]["title"] != "Synthetic quick task" || rows[0]["description"] != "A\nB" || rows[0]["priority"] != "normal" || rows[0]["lane"] != "todo" {
		t.Fatalf("quick task: %v", rows)
	}
}
