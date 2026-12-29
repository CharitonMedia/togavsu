package core

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

var pasuColumnRE = regexp.MustCompile(`(?s)class="pasu-column[^"]*" data-state="([a-z_]+)"[^>]*>\s*<h3.*?class="pasu-column-name">([^<]*)</span>`)

// pasuColumnOf reads which column of a rendered board holds a card, and every
// column with its label from left to right.
func pasuColumnOf(body, task string) (column string, columns []string) {
	at := strings.Index(body, `data-task-id="`+task+`"`)
	for _, m := range pasuColumnRE.FindAllStringSubmatchIndex(body, -1) {
		state := body[m[2]:m[3]]
		columns = append(columns, state+"="+body[m[4]:m[5]])
		if at > m[0] {
			column = state
		}
	}
	return column, columns
}

func TestPGPasuInProgressColumnMovesOneOpenTask(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, _ := d.matter("Synthetic in progress matter", "", nil)
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic started card", "matter_id": matter, "assignee_id": d.staffID, "due_on": "2026-01-05",
	}).json, "id")
	path := pasuTaskPath + "/" + task
	want := []string{"open=Open", "in_progress=In progress", "done=Done", "waived=Waived"}
	on := func(c *client, page, column string) {
		t.Helper()
		got, columns := pasuColumnOf(c.must(http.StatusOK, "GET", page, nil).body, task)
		if got != column || !reflect.DeepEqual(columns, want) {
			t.Fatalf("%s: card in %q, want %q; columns %v", page, got, column, columns)
		}
	}
	is := func(state string, started bool, version int) {
		t.Helper()
		row := d.staff.must(http.StatusOK, "GET", path, nil).json
		if row["state"] != state || row["in_progress"] != started || int(num(t, row, "version")) != version {
			t.Fatalf("task is %v/%v v%v, want %s/%v v%d", row["state"], row["in_progress"], row["version"], state, started, version)
		}
	}
	listed := func(query string) bool {
		t.Helper()
		rows := items(t, d.staff.must(http.StatusOK, "GET", pasuTaskPath+"?"+query, nil))
		return slices.ContainsFunc(rows, func(row map[string]any) bool { return row["id"] == task })
	}
	move := func(version, column string) {
		t.Helper()
		boardForm(t, d.staff, "move", "my", url.Values{"task_id": {task}, "version": {version}, "new_state": {column}})
	}

	is("open", false, 1)
	on(d.staff, "/pasu?view=my", "open")
	move("1", "in_progress")
	is("open", true, 2)
	on(d.staff, "/pasu?view=my", "in_progress")
	on(d.atty, "/pasu?view=firm", "in_progress")
	on(d.atty, "/pasu?view=firm&matter_id="+matter, "in_progress")
	if row := d.staff.must(http.StatusOK, "GET", path, nil).json; row["due_on"] != "2026-01-05" {
		t.Fatalf("starting a task changed its due date: %v", row["due_on"])
	}

	// Started work is unfinished work to a client that only knows the old states.
	if !listed("state=open") || listed("state=done") || listed("state=waived") ||
		!listed("in_progress=true") || listed("in_progress=false") || !listed("state=open&in_progress=true") {
		t.Fatal("list filters misplaced a started task")
	}
	d.staff.must(http.StatusBadRequest, "GET", pasuTaskPath+"?in_progress=maybe", nil)
	d.staff.must(http.StatusBadRequest, "GET", pasuTaskPath+"?state=in_progress", nil)
	on(d.staff, "/pasu?view=my&filters=1&state=open", "in_progress")
	on(d.staff, "/pasu?view=my&filters=1&state=in_progress", "in_progress")
	on(d.staff, "/pasu?view=my&filters=1&state=done", "")

	// A started task can still be handed off and accepted, and stays started.
	receipt := str(t, d.staff.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": task, "recipient_id": d.attyID, "request_key": "synthetic-started",
	}).json, "id")
	boardForm(t, d.atty, "accept", "inbox", url.Values{"inbox_id": {receipt}, "version": {"2"}})
	is("open", true, 3)
	on(d.atty, "/pasu?view=my", "in_progress")

	// An old client sends the state it read back, or closes the task; neither
	// needs to know the new field. Closing ends the progress mark for good.
	d.staff.must(http.StatusOK, "PATCH", path, map[string]any{"version": 3, "state": "open"})
	is("open", true, 3)
	d.staff.must(http.StatusOK, "PATCH", path, map[string]any{"version": 3, "state": "done"})
	is("done", false, 4)
	d.staff.must(http.StatusBadRequest, "PATCH", path, map[string]any{"version": 4, "in_progress": true})
	is("done", false, 4)
	d.staff.must(http.StatusOK, "PATCH", path, map[string]any{"version": 4, "state": "open"})
	is("open", false, 5)

	// Done straight to In progress, then back to Open, on the board.
	d.staff.must(http.StatusOK, "PATCH", path, map[string]any{"version": 5, "state": "waived"})
	boardForm(t, d.staff, "move", "firm", url.Values{"task_id": {task}, "version": {"6"}, "new_state": {"in_progress"}})
	is("open", true, 7)
	boardForm(t, d.staff, "move", "firm", url.Values{"task_id": {task}, "version": {"7"}, "new_state": {"open"}})
	is("open", false, 8)

	history, err := d.app.Pool.Query(`SELECT old_value || '>' || new_value FROM audit_log
		WHERE entity='pasu_task' AND entity_id=$1 AND field='in_progress' ORDER BY id`, task)
	if err != nil {
		t.Fatal(err)
	}
	defer history.Close()
	var changes []string
	for history.Next() {
		var change string
		if err := history.Scan(&change); err != nil {
			t.Fatal(err)
		}
		changes = append(changes, change)
	}
	if !reflect.DeepEqual(changes, []string{"false>true", "true>false", "false>true", "true>false"}) {
		t.Fatalf("audit did not record each start and stop: %v", changes)
	}
}

// A bot or module moves the card through MCP or REST under the task scopes it
// already needs for any other edit.
func TestPGPasuInProgressThroughAgentTools(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Synthetic agent card"}).json, "id")
	path := pasuTaskPath + "/" + task
	edit := map[string]any{"path": map[string]any{"task_id": task}, "body": map[string]any{"version": 1, "in_progress": true}}
	reader := d.token(map[string]any{"name": "Pasu reader", "scopes": []string{"pasu_tasks:read"}})
	if refused := mcpCall(reader, toolName(t, "PATCH", pasuTaskPath+"/{task_id}"), edit); !strings.Contains(refused.body, `"isError":true`) {
		t.Fatalf("a read-only agent moved a card: %s", refused.body)
	}
	agent := d.token(map[string]any{"name": "Pasu agent", "scopes": []string{"pasu_tasks:read", "pasu_tasks:write"}})
	if moved := mcpCall(agent, toolName(t, "PATCH", pasuTaskPath+"/{task_id}"), edit); strings.Contains(moved.body, `"isError":true`) {
		t.Fatalf("an agent could not start a card: %s", moved.body)
	}
	if row := agent.must(http.StatusOK, "GET", path, nil).json; row["state"] != "open" || row["in_progress"] != true {
		t.Fatalf("agent move was not stored: %v", row)
	}
	found := mcpCall(agent, toolName(t, "GET", pasuTaskPath), map[string]any{"query": map[string]any{"in_progress": true}})
	if strings.Contains(found.body, `"isError":true`) || !strings.Contains(found.body, task) {
		t.Fatalf("agent could not list work in progress: %s", found.body)
	}
}

// A setup saved before the column existed keeps its order, names and default
// filter, and gains In progress beside Open. Another person's board is untouched.
func TestPGPasuInProgressJoinsSavedLayouts(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic layout card", "assignee_id": d.staffID,
	}).json, "id")
	d.staff.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+task, map[string]any{"version": 1, "in_progress": true})
	prefs := url.Values{"panel": {"my-board"}, "width": {"8"}, "height": {"2"}, "default_columns": {"done,open,waived"},
		"default_label_open": {"To start"}, "default_label_done": {"Filed"}, "default_state": {"open"}}
	boardForm(t, d.staff, "preferences", "my", prefs)
	column, columns := pasuColumnOf(d.staff.must(http.StatusOK, "GET", "/pasu?view=my", nil).body, task)
	if column != "in_progress" || !reflect.DeepEqual(columns, []string{"done=Filed", "open=To start", "in_progress=In progress", "waived=Waived"}) {
		t.Fatalf("saved layout: card in %q, columns %v", column, columns)
	}
	prefs.Set("default_label_in_progress", "Underway")
	prefs.Set("default_state", "in_progress")
	boardForm(t, d.staff, "preferences", "my", prefs)
	column, columns = pasuColumnOf(d.staff.must(http.StatusOK, "GET", "/pasu?view=my", nil).body, task)
	if column != "in_progress" || !slices.Contains(columns, "in_progress=Underway") {
		t.Fatalf("renamed column: card in %q, columns %v", column, columns)
	}
	if _, peer := pasuColumnOf(d.atty.must(http.StatusOK, "GET", "/pasu?view=my", nil).body, task); !slices.Contains(peer, "in_progress=In progress") {
		t.Fatalf("a peer's board followed someone else's names: %v", peer)
	}
	for _, bad := range []string{"open,done", "open,open,done", "open,in_progress,done,waived"} {
		prefs.Set("default_columns", bad)
		prefs.Set("view", "my")
		if got := d.staff.do("POST", "/pasu/actions/preferences", prefs); got.code != http.StatusBadRequest {
			t.Fatalf("column order %q was not refused: %d", bad, got.code)
		}
	}
}

// Tasks from before the column keep every value, the column can be removed
// again, and a core that has never heard of it can still write to the table.
func TestPGPasuInProgressUpgradeAndWayBack(t *testing.T) {
	ctx := context.Background()
	adminDSN := testDSN(t)
	dsn := testkit.AppRole(t, adminDSN)
	plain, err := db.OpenPostgres(adminDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	pool, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	const version = 2640
	var before []db.Migration
	var down string
	for _, m := range ms {
		if m.Version < version {
			before = append(before, m)
		}
		if m.Version == version {
			_, down, _ = strings.Cut(m.SQL, "-- +goose Down")
		}
	}
	if strings.TrimSpace(down) == "" {
		t.Fatal("the in progress migration has no way back")
	}
	var role string
	if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	spec := db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}
	if _, err := db.ApplySealed(ctx, plain, role, spec); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := plain.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	plain.SetMaxOpenConns(1)
	exec(`SET search_path TO core`)
	exec(`INSERT INTO users (id,created_at,updated_at,created_by,name,email,roles,active,default_hourly_rate_cents,bar_number,bar_state) VALUES ('u1',1,1,'u1','Synthetic','s@firm.example','["staff"]',1,0,'','')`)
	rows := func() []string {
		t.Helper()
		got, err := plain.QueryContext(ctx, `SELECT id||'/'||state||'/'||lane||'/'||version||'/'||COALESCE(due_on::text,'') FROM core.pasu_tasks ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer got.Close()
		var out []string
		for got.Next() {
			var row string
			if err := got.Scan(&row); err != nil {
				t.Fatal(err)
			}
			out = append(out, row)
		}
		return out
	}
	for _, state := range []string{"open", "done", "waived"} {
		exec(`INSERT INTO pasu_tasks (id,created_by,created_at,updated_at,version,title,state,lane,due_on) VALUES ($1,'u1',1,1,4,'Old task',$1,'triage','2026-01-05')`, state)
	}
	saved := rows()
	spec.Migrations = ms
	if _, err := db.ApplySealedVersions(ctx, plain, role, spec); err != nil {
		t.Fatal(err)
	}
	exec(`SET search_path TO core`)
	var started int
	if err := plain.QueryRowContext(ctx, `SELECT count(*) FROM core.pasu_tasks WHERE in_progress`).Scan(&started); err != nil || started != 0 || !reflect.DeepEqual(rows(), saved) {
		t.Fatalf("upgrade changed existing tasks: started=%d %v, %v", started, rows(), err)
	}
	// The previous core's own statement closes a started task.
	exec(`UPDATE pasu_tasks SET in_progress=true WHERE id='open'`)
	exec(`UPDATE pasu_tasks SET title='Old task',description='',state='done',lane='triage',priority='normal',due_on=NULLIF('2026-01-05','')::date,updated_at=2,version=version+1 WHERE id='open'`)
	exec(`UPDATE pasu_tasks SET state='open',version=4 WHERE id='open'`)
	exec(down)
	if !reflect.DeepEqual(rows(), saved) {
		t.Fatalf("going back lost a task: %v, want %v", rows(), saved)
	}
}
