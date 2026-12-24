package core

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/api"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

const (
	pasuTaskPath  = "/api/v1/pasu/tasks"
	pasuInboxPath = "/api/v1/pasu/inbox"
)

func TestPGPasuTaskViewsAndMCP(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, _ := d.matter("Synthetic Pasu matter", "", nil)
	create := d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic matter task", "matter_id": matter, "assignee_id": d.staffID,
		"lane": "triage", "priority": "high", "due_on": "2027-01-01",
	})
	task := str(t, create.json, "id")
	path := pasuTaskPath + "/" + task
	office := d.atty.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Synthetic office task"})
	officeID := str(t, office.json, "id")
	if office.json["matter_id"] != nil || num(t, create.json, "version") != 1 {
		t.Fatalf("new task contract: matter=%v office=%v", create.json, office.json)
	}
	for _, filter := range []string{"?scope=firm", "?scope=mine", "?matter_id=" + matter} {
		rows := items(t, d.staff.must(http.StatusOK, "GET", pasuTaskPath+filter, nil))
		if !ids(rows)[task] {
			t.Fatalf("same canonical task not found via %s", filter)
		}
		if filter != "?scope=firm" && ids(rows)[officeID] {
			t.Fatalf("office task outside filter %s", filter)
		}
	}
	call := mcpCall(d.staff, toolName(t, "GET", pasuTaskPath+"/{task_id}"), map[string]any{"path": map[string]any{"task_id": task}})
	if strings.Contains(call.body, `"isError":true`) || !strings.Contains(call.body, task) {
		t.Fatalf("MCP read did not find the same task: %s", call.body)
	}
	call = mcpCall(d.staff, toolName(t, "GET", pasuTaskPath), map[string]any{"query": map[string]any{"scope": "mine"}})
	if strings.Contains(call.body, `"isError":true`) || !strings.Contains(call.body, task) || strings.Contains(call.body, officeID) {
		t.Fatalf("MCP role query did not apply the same my-task filter: %s", call.body)
	}
	d.acct.must(http.StatusForbidden, "GET", path, nil)
	bearer := d.token(map[string]any{"name": "Pasu read-only", "scopes": []string{"pasu_tasks:read"}})
	bearer.must(http.StatusOK, "GET", path, nil)
	bearer.must(http.StatusForbidden, "PATCH", path, map[string]any{"version": 1, "state": "done"})
	writer := d.token(map[string]any{"name": "Pasu write-only", "scopes": []string{"pasu_tasks:write", "files:read"}})
	writer.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Write-only may create its own task"})
	writer.must(http.StatusForbidden, "PATCH", path, map[string]any{"version": 1, "state": "open"})
	writer.must(http.StatusForbidden, "POST", path+"/assignment", map[string]any{"version": 1, "assignee_id": d.staffID})
	writer.must(http.StatusForbidden, "POST", path+"/artifact", map[string]any{"version": 1, "artifact": nil})

	comment := d.atty.must(http.StatusCreated, "POST", path+"/comments", map[string]any{"body": "Synthetic internal comment"})
	if rows := items(t, d.staff.must(http.StatusOK, "GET", path+"/comments", nil)); len(rows) != 1 || rows[0]["id"] != comment.json["id"] || rows[0]["task_id"] != task {
		t.Fatalf("wrong comments: %v", rows)
	}
	call = mcpCall(d.staff, toolName(t, "PATCH", pasuTaskPath+"/{task_id}"), map[string]any{
		"path": map[string]any{"task_id": task}, "body": map[string]any{"version": 1, "state": "done"},
	})
	if strings.Contains(call.body, `"isError":true`) || !strings.Contains(call.body, "done") {
		t.Fatalf("MCP update failed: %s", call.body)
	}
	d.staff.must(http.StatusConflict, "PATCH", path, map[string]any{"version": 1, "title": "Must not persist"})
	back := d.admin.must(http.StatusOK, "GET", path, nil)
	if back.json["state"] != "done" || back.json["title"] != create.json["title"] || num(t, back.json, "version") != 2 {
		t.Fatalf("stale update overwrote canonical state: %v", back.json)
	}
	assigned := d.admin.must(http.StatusOK, "POST", path+"/assignment", map[string]any{"version": 2, "assignee_id": d.attyID})
	if assigned.json["assignee_id"] != d.attyID || num(t, assigned.json, "version") != 3 {
		t.Fatalf("direct assignment did not update the same task: %v", assigned.json)
	}
	// Arbitrary working Markdown and bare IDs are not inputs to the task API.
	d.staff.must(http.StatusBadRequest, "PATCH", path, map[string]any{"version": 3, "run_id": task, "markdown": "state: open"})
	var competing [2]resp
	var wg sync.WaitGroup
	for i, title := range []string{"Synthetic edit A", "Synthetic edit B"} {
		wg.Go(func() {
			competing[i] = d.staff.do("PATCH", path, map[string]any{"version": 3, "title": title})
		})
	}
	wg.Wait()
	if !((competing[0].code == http.StatusOK && competing[1].code == http.StatusConflict) ||
		(competing[1].code == http.StatusOK && competing[0].code == http.StatusConflict)) {
		t.Fatalf("concurrent edits did not serialize to one commit: %d/%d", competing[0].code, competing[1].code)
	}
	next := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"?limit=1", nil)
	cursor := str(t, next.json, "page", "next_cursor")
	remainder := items(t, d.staff.must(http.StatusOK, "GET", pasuTaskPath+"?limit=1&cursor="+cursor, nil))
	first := items(t, next)
	if len(first) != 1 || len(remainder) != 1 || first[0]["id"] == remainder[0]["id"] {
		t.Fatalf("paging duplicated or dropped a task: %v %v", first, remainder)
	}
	d.restart()
	if got := d.staff.must(http.StatusOK, "GET", path, nil); got.json["state"] != "done" || got.json["assignee_id"] != d.attyID || num(t, got.json, "version") != 4 {
		t.Fatalf("task did not survive restart: %v", got.json)
	}
	if err := tryPasuDown(t, d.app); err == nil || !strings.Contains(err.Error(), "cannot roll back Pasu tasks with existing records") {
		t.Fatalf("populated Pasu down must refuse without deleting tasks: %v", err)
	}
	d.staff.must(http.StatusOK, "GET", path, nil)
}

func TestPGPasuWriteIdempotencyAndSafeEvents(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, _ := d.matter("Synthetic event matter", "", nil)
	// Explicit null/blank input is not the same as an omitted default.
	for _, invalid := range []map[string]any{
		{"title": "Synthetic invalid", "lane": ""},
		{"title": "Synthetic invalid", "priority": ""},
		{"title": "Synthetic invalid", "description": nil},
		{"title": "Synthetic invalid", "LANE": ""},
	} {
		d.staff.must(http.StatusBadRequest, "POST", pasuTaskPath, invalid)
	}
	if defaults := d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic omitted defaults", "matter_id": nil, "assignee_id": nil,
	}); defaults.json["lane"] != "todo" || defaults.json["priority"] != "normal" {
		t.Fatalf("omitted defaults and nullable references must still be accepted: %s", defaults.body)
	}
	draft := map[string]any{"matter_id": matter, "title": "Synthetic private task title"}
	create := d.staff.do("POST", pasuTaskPath, draft, "Idempotency-Key", "task-create")
	if create.code != http.StatusCreated {
		t.Fatalf("keyed task create: %d %s", create.code, create.body)
	}
	task := str(t, create.json, "id")
	path := pasuTaskPath + "/" + task
	call := mcpCall(d.staff, toolName(t, "POST", pasuTaskPath), map[string]any{
		"idempotency_key": "task-create", "body": draft,
	})
	if strings.Contains(call.body, `"isError":true`) || !strings.Contains(call.body, task) {
		t.Fatalf("MCP should replay the same REST receipt: %s", call.body)
	}
	if got := d.staff.do("POST", pasuTaskPath, map[string]any{"title": "Changed content"}, "Idempotency-Key", "task-create"); got.code != http.StatusConflict {
		t.Fatalf("same key accepted changed body: %d %s", got.code, got.body)
	}
	badEdit := map[string]any{"version": 1, "state": "done", "title": nil}
	d.staff.must(http.StatusBadRequest, "PATCH", path, badEdit)
	bad := mcpCall(d.staff, toolName(t, "PATCH", pasuTaskPath+"/{task_id}"), map[string]any{
		"path": map[string]any{"task_id": task}, "body": badEdit,
	})
	if !strings.Contains(bad.body, `"isError":true`) && bad.json["error"] == nil {
		t.Fatalf("MCP must also reject explicitly null edit input: %s", bad.body)
	}
	if unmodified := d.staff.must(http.StatusOK, "GET", path, nil); num(t, unmodified.json, "version") != 1 || unmodified.json["state"] != "open" {
		t.Fatalf("invalid mixed edit must not apply any valid fields: %s", unmodified.body)
	}
	other := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Different canonical task"}).json, "id")
	comment := map[string]any{"body": "Synthetic private comment text"}
	a := d.staff.do("POST", path+"/comments", comment, "Idempotency-Key", "comment-1")
	b := d.staff.do("POST", path+"/comments", comment, "Idempotency-Key", "comment-1")
	if a.code != http.StatusCreated || b.code != http.StatusCreated || str(t, a.json, "id") != str(t, b.json, "id") {
		t.Fatalf("comment header replay returned a different receipt: %d / %d", a.code, b.code)
	}
	if got := d.staff.do("POST", pasuTaskPath+"/"+other+"/comments", comment, "Idempotency-Key", "comment-1"); got.code != http.StatusConflict {
		t.Fatalf("same key accepted changed URL target: %d %s", got.code, got.body)
	}
	edit := map[string]any{"version": 1, "lane": "review", "priority": "high", "due_on": "2027-02-01", "description": "Synthetic private description"}
	d.staff.must(http.StatusOK, "PATCH", path, edit)
	d.staff.must(http.StatusConflict, "PATCH", path, edit)
	unchanged := d.staff.must(http.StatusOK, "PATCH", path, map[string]any{"version": 2, "title": "  Synthetic private task title  "})
	if num(t, unchanged.json, "version") != 2 {
		t.Fatalf("normalized no-op patch changed the task revision: %s", unchanged.body)
	}
	for _, step := range []struct {
		before, after int
		assignee      any
	}{
		{2, 3, d.staffID}, {3, 3, d.staffID}, {3, 4, nil}, {4, 4, nil},
	} {
		got := d.staff.must(http.StatusOK, "POST", path+"/assignment", map[string]any{"version": step.before, "assignee_id": step.assignee})
		if num(t, got.json, "version") != int64(step.after) || got.json["assignee_id"] != step.assignee {
			t.Fatalf("direct assignment no-op/change version was wrong: %+v %s", step, got.body)
		}
	}
	var commentCreated, commentUpdated int64
	if err := d.app.Pool.QueryRow(`SELECT created_at,updated_at FROM pasu_task_comments WHERE id=$1`, str(t, a.json, "id")).Scan(&commentCreated, &commentUpdated); err != nil || commentCreated != commentUpdated {
		t.Fatalf("immutable comment metadata must have matching timestamps: %d %d %v", commentCreated, commentUpdated, err)
	}
	rows, err := d.app.Audit.ForEntity(context.Background(), "pasu_task", domain.ID(task))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"created": "true", "lane": "review", "priority": "high", "due_on": "2027-02-01", "description_changed": "true"}
	for _, row := range rows {
		if v := want[row.Field]; v != "" && v == row.NewValue {
			delete(want, row.Field)
		}
		if strings.Contains(row.NewValue, "Synthetic private") {
			t.Fatalf("sensitive text copied to audit field %s", row.Field)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing task audit field changes: %v", want)
	}
	feedPath := "/api/v1/events?matter_id=" + matter
	feed := d.staff.must(http.StatusOK, "GET", feedPath, nil).body
	for _, action := range []string{"pasu_task.created", "pasu_task.updated", "pasu_task.comment_added"} {
		if strings.Count(feed, action) != 1 {
			t.Fatalf("expected exactly one committed %s: %s", action, feed)
		}
	}
	if strings.Count(feed, "pasu_task.assigned") != 2 {
		t.Fatalf("assignment events must represent the two real changes only: %s", feed)
	}
	if strings.Contains(feed, str(t, a.json, "id")) || strings.Contains(feed, "Synthetic private") {
		t.Fatalf("event leaked private comment ID or task content: %s", feed)
	}
	for _, scopes := range [][]string{{"events:read"}, {"events:read", "pasu_tasks:read"}} {
		bearer := d.token(map[string]any{"name": "Synthetic Pasu event reader", "scopes": scopes})
		has := strings.Contains(bearer.must(http.StatusOK, "GET", feedPath, nil).body, "pasu_task.created")
		if has != (len(scopes) == 2) {
			t.Fatalf("event did not enforce generated capability scopes: %v %v", scopes, has)
		}
	}
}

func TestPGPasuInboxPrivacyAndAtomicReplay(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, _ := d.matter("Synthetic handoff matter", "", nil)
	task := str(t, d.admin.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Synthetic handoff", "matter_id": matter}).json, "id")
	path := pasuTaskPath + "/" + task
	body := map[string]any{"task_id": task, "recipient_id": d.staffID, "request_key": "synthetic-1"}
	item := d.atty.must(http.StatusCreated, "POST", pasuInboxPath, body)
	id := str(t, item.json, "id")
	accept := pasuInboxPath + "/" + id + "/accept"
	inboxMetadata := func(accepted bool) {
		t.Helper()
		var createdBy domain.ID
		var created, updated int64
		var acceptedAt *int64
		err := d.app.Pool.QueryRow(`SELECT created_by,created_at,updated_at,accepted_at FROM pasu_inbox WHERE id=$1`, id).
			Scan(&createdBy, &created, &updated, &acceptedAt)
		if err != nil || createdBy != domain.ID(d.attyID) || (acceptedAt != nil) != accepted {
			t.Fatalf("inbox metadata is not attributed to its original author: %s %d %d %v", createdBy, created, updated, err)
		}
		if (!accepted && updated != created) || (accepted && (updated != *acceptedAt || updated < created)) {
			t.Fatalf("updated_at must reflect creation or the real acceptance: %d %d %v", created, updated, acceptedAt)
		}
	}
	inboxMetadata(false)
	eventAdmin := d.token(map[string]any{"name": "Synthetic administrator handoff events", "scopes": []string{"events:read", "matters:read", "pasu_inbox:read"}})
	if got := d.atty.must(http.StatusOK, "POST", pasuInboxPath, body); got.json["id"] != id {
		t.Fatalf("send replay created a duplicate: %s", got.body)
	}
	d.atty.must(http.StatusConflict, "POST", pasuInboxPath, map[string]any{"task_id": task, "recipient_id": d.attyID, "request_key": "synthetic-1"})
	narrowAdmin := d.token(map[string]any{"name": "Synthetic administrator without inbox scope", "scopes": []string{"events:read", "matters:read"}})
	checkHandoffEvent := func(event string) {
		t.Helper()
		for _, feed := range []string{"/api/v1/events?matter_id=" + matter, "/api/v1/matters/" + matter + "/timeline"} {
			for _, viewer := range []*client{d.staff, d.admin, eventAdmin} {
				activity := viewer.must(http.StatusOK, "GET", feed, nil).body
				if strings.Count(activity, event) != 1 || !strings.Contains(activity, id) {
					t.Fatalf("recipient or administrator did not see one %s event in %s: %s", event, feed, activity)
				}
			}
			for _, viewer := range []*client{d.atty, narrowAdmin} {
				activity := viewer.must(http.StatusOK, "GET", feed, nil).body
				if strings.Contains(activity, event) || strings.Contains(activity, id) {
					t.Fatalf("unqualified viewer saw another recipient's %s event in %s: %s", event, feed, activity)
				}
			}
		}
	}
	checkHandoffEvent(domain.PasuInboxEventAction)
	for _, event := range []string{domain.PasuInboxEventAction, "pasu_inbox.accepted"} {
		if scopes, known, err := api.CoreEventReadScopes(event); err != nil || !known || len(scopes) != 0 {
			t.Fatalf("private event %s must be absent from module delivery: %v %t %v", event, scopes, known, err)
		}
	}

	d.atty.must(http.StatusNotFound, "GET", pasuInboxPath+"?recipient_id="+d.staffID, nil)
	if got := items(t, d.atty.must(http.StatusOK, "GET", pasuInboxPath, nil)); len(got) != 0 {
		t.Fatalf("sender could read the recipient's private inbox: %v", got)
	}
	if got := items(t, d.admin.must(http.StatusOK, "GET", pasuInboxPath+"?recipient_id="+d.staffID, nil)); len(got) != 1 || got[0]["id"] != id {
		t.Fatalf("admin inspection did not return the correct inbox: %v", got)
	}
	d.admin.must(http.StatusNotFound, "POST", accept, map[string]any{"version": 1})
	d.staff.must(http.StatusConflict, "POST", accept, map[string]any{"version": 99})
	otherItem := d.admin.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": task, "recipient_id": d.attyID, "request_key": "competing-assignment",
	})
	secondAccept := pasuInboxPath + "/" + str(t, otherItem.json, "id") + "/accept"

	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": false})
	d.staff.must(http.StatusForbidden, "POST", accept, map[string]any{"version": 1})
	d.atty.must(http.StatusForbidden, "POST", pasuInboxPath, map[string]any{"task_id": task, "recipient_id": d.staffID, "request_key": "synthetic-off"})
	if got := items(t, d.staff.must(http.StatusOK, "GET", pasuInboxPath, nil)); len(got) != 1 || got[0]["accepted_at"] != nil {
		t.Fatalf("disable changed retained inbox items: %v", got)
	}
	d.staff.must(http.StatusOK, "GET", path, nil)
	d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Conventional task while inbox is off"})
	d.admin.must(http.StatusOK, "POST", "/api/v1/settings/"+string(pasu.KanbanInbox)+"/reset", nil)

	var results [2]resp
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i] = d.staff.do("POST", accept, map[string]any{"version": 1}) })
	}
	wg.Wait()
	for _, got := range results {
		if got.code != http.StatusOK || got.json["id"] != id || num(t, got.json, "accepted_task_version") != 2 {
			t.Fatalf("concurrent accept was not a single durable replay: %d %s", got.code, got.body)
		}
	}
	inboxMetadata(true)
	checkHandoffEvent("pasu_inbox.accepted")
	var acceptanceEvents int
	if err := d.app.Pool.QueryRow(`SELECT count(*) FROM core.events WHERE action='pasu_inbox.accepted'
		AND record_id=$1 AND actor_id=$2`, id, d.staffID).Scan(&acceptanceEvents); err != nil || acceptanceEvents != 1 {
		t.Fatalf("acceptance did not record exactly one event: %d %v", acceptanceEvents, err)
	}
	d.atty.must(http.StatusConflict, "POST", secondAccept, map[string]any{"version": 1})
	if got := d.atty.must(http.StatusOK, "POST", pasuInboxPath, body); got.json["accepted_at"] != nil || got.json["accepted_task_version"] != nil || got.json["id"] != id {
		t.Fatalf("sender retry exposed private recipient acceptance: %s", got.body)
	}
	v := d.staff.must(http.StatusOK, "GET", path, nil)
	if num(t, v.json, "version") != 2 || v.json["state"] != "open" || v.json["assignee_id"] != d.staffID {
		t.Fatalf("accept did not assign exactly once while keeping task open: %v", v.json)
	}
	d.admin.must(http.StatusOK, "POST", path+"/assignment", map[string]any{"version": 2, "assignee_id": d.attyID})
	call := mcpCall(d.staff, toolName(t, "POST", pasuInboxPath+"/{inbox_id}/accept"), map[string]any{
		"path": map[string]any{"inbox_id": id}, "body": map[string]any{"version": 1},
	})
	if strings.Contains(call.body, `"isError":true`) || !strings.Contains(call.body, id) {
		t.Fatalf("MCP replay failed: %s", call.body)
	}
	v = d.staff.must(http.StatusOK, "GET", path, nil)
	if num(t, v.json, "version") != 3 || v.json["assignee_id"] != d.attyID {
		t.Fatalf("replay reverted a later assignment: %v", v.json)
	}
	auditRows, err := d.app.Audit.ForEntity(context.Background(), "pasu_inbox", domain.ID(id))
	if err != nil || len(auditRows) != 2 {
		t.Fatalf("wanted send and accept audit rows, got %v (%v)", auditRows, err)
	}
	accepted := 0
	for _, row := range auditRows {
		if row.Field == "accepted" && row.ActorID == domain.ID(d.staffID) {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("missing recipient attribution: %v", auditRows)
	}
}

func TestPGPasuServiceRequiresOperationScopes(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	apiActor := func(scopes ...string) domain.Principal {
		return domain.Principal{UserID: domain.ID(d.staffID), Roles: []domain.Role{domain.RoleStaff},
			Source: domain.SourceAPIToken, Scopes: scopes}
	}
	svc := d.app.PasuTasks
	writer := apiActor("pasu_tasks:write")
	reader := apiActor("pasu_tasks:read")
	draft := pasutasks.Draft{Title: "Synthetic scope test", AssigneeID: &writer.UserID}
	task, err := svc.Create(ctx, writer, draft)
	if err != nil {
		t.Fatalf("create should accept write scope without read: %v", err)
	}
	mustDeny := func(op string, err error) {
		t.Helper()
		if !isPasuCode(err, domain.CodeForbidden) {
			t.Fatalf("direct service %s must deny missing scope: %v", op, err)
		}
	}
	replayed, err := svc.ReplayTask(ctx, writer, task, true)
	if err != nil || replayed.ID != task.ID {
		t.Fatalf("writer could not replay own create: %+v %v", replayed, err)
	}
	_, err = svc.Create(ctx, reader, draft)
	mustDeny("create", err)
	_, err = svc.Get(ctx, writer, task.ID)
	mustDeny("get", err)
	_, err = svc.List(ctx, writer, pasutasks.TaskQuery{})
	mustDeny("list", err)
	_, err = svc.Update(ctx, reader, task.ID, pasutasks.Edit{Version: 1})
	mustDeny("edit", err)
	_, err = svc.Assign(ctx, reader, task.ID, 1, &reader.UserID)
	mustDeny("assign", err)
	_, err = svc.LinkArtifact(ctx, apiActor("pasu_tasks:read", "pasu_tasks:write"), task.ID, 1, nil)
	mustDeny("artifact", err)
	_, err = svc.LinkStage(ctx, reader, task.ID, 1, pasutasks.Stage{})
	mustDeny("stage", err)
	_, err = svc.Comments(ctx, writer, task.ID, "", 1)
	mustDeny("list comments", err)
	_, err = svc.Comment(ctx, reader, task.ID, "Synthetic comment")
	mustDeny("comment", err)
	_, err = svc.Inbox(ctx, writer, "", "", 1)
	mustDeny("inbox", err)
	handoff := pasutasks.Handoff{TaskID: task.ID, RecipientID: writer.UserID, RequestKey: "scope-test"}
	_, _, err = svc.Send(ctx, reader, handoff)
	mustDeny("send", err)
	inboxWriter := apiActor("pasu_inbox:write")
	item, made, err := svc.Send(ctx, inboxWriter, handoff)
	if err != nil || !made {
		t.Fatalf("inbox write-only should be able to send a handoff: %t %v", made, err)
	}
	if err := svc.CanReplayInbox(ctx, inboxWriter, item, false); err != nil {
		t.Fatalf("inbox write-only could not replay their send: %v", err)
	}
	_, err = svc.Accept(ctx, apiActor("pasu_inbox:read"), item.ID, 1)
	mustDeny("accept", err)
	accepted, err := svc.Accept(ctx, inboxWriter, item.ID, 1)
	if err != nil || accepted.AcceptedAt == nil || accepted.AcceptedTaskVersion == nil || *accepted.AcceptedTaskVersion != 2 {
		t.Fatalf("authorized recipient already assigned to the task still needs a first acceptance receipt: %+v %v", accepted, err)
	}
	if err := svc.CanReplayInbox(ctx, inboxWriter, accepted, true); err != nil {
		t.Fatalf("same recipient couldn't replay accepted receipt: %v", err)
	}
	// An authorized reminder for one's current assignment is not a future
	// assignment grant. Check permission under the transfer's current version.
	owner := domain.Principal{UserID: domain.ID(d.adminID), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	other := domain.ID(d.attyID)
	ownedElsewhere, err := svc.Create(ctx, owner, pasutasks.Draft{Title: "Synthetic assignment owner", AssigneeID: &other})
	if err != nil {
		t.Fatal(err)
	}
	inboxAndTaskRead := apiActor("pasu_inbox:write", "pasu_tasks:read")
	_, _, err = svc.Send(ctx, inboxAndTaskRead, pasutasks.Handoff{
		TaskID: ownedElsewhere.ID, RecipientID: writer.UserID, RequestKey: "scope-no-reassign",
	})
	mustDeny("self-directed new assignment", err)
	reminder, err := svc.Create(ctx, writer, pasutasks.Draft{Title: "Synthetic existing assignment", AssigneeID: &writer.UserID})
	if err != nil {
		t.Fatal(err)
	}
	reminded, _, err := svc.Send(ctx, inboxWriter, pasutasks.Handoff{
		TaskID: reminder.ID, RecipientID: writer.UserID, RequestKey: "scope-own-reminder",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Assign(ctx, owner, reminder.ID, 1, &other); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Accept(ctx, inboxAndTaskRead, reminded.ID, 2)
	mustDeny("recipient reassigning via old own reminder", err)
	if got, err := svc.Get(ctx, reader, reminder.ID); err != nil || got.AssigneeID == nil || *got.AssigneeID != other || got.Version != 2 {
		t.Fatalf("refused recipient must not change ownership or version: %+v %v", got, err)
	}
	assignmentAuthority := apiActor("pasu_inbox:write", "pasu_tasks:read", "pasu_tasks:write")
	if got, err := svc.Accept(ctx, assignmentAuthority, reminded.ID, 2); err != nil || got.AcceptedAt == nil {
		t.Fatalf("actor with current assignment authority should be able to accept: %+v %v", got, err)
	}
	comment, err := svc.Comment(ctx, writer, task.ID, "Synthetic protected audit comment")
	if err != nil {
		t.Fatal(err)
	}
	auditOnly := d.token(map[string]any{"name": "Audit only", "scopes": []string{"audit:read"}})
	taskAudit := d.token(map[string]any{"name": "Task audit", "scopes": []string{"audit:read", "pasu_tasks:read"}})
	inboxAudit := d.token(map[string]any{"name": "Inbox audit", "scopes": []string{"audit:read", "pasu_inbox:read"}})
	for _, row := range items(t, auditOnly.must(http.StatusOK, "GET", "/api/v1/audit-log?limit=200", nil)) {
		if kind, _ := row["entity_type"].(string); strings.HasPrefix(kind, "pasu_") {
			t.Fatalf("unfiltered audit list revealed scoped Pasu records: %v", row)
		}
	}
	call := mcpCall(auditOnly, toolName(t, "GET", "/api/v1/audit-log"), map[string]any{"query": map[string]any{"entity_type": domain.PasuInboxEventRecord, "entity_id": item.ID}})
	if strings.Contains(call.body, `"isError":true`) || strings.Contains(call.body, string(item.ID)) {
		t.Fatalf("MCP audit-only caller reached the private receipt: %s", call.body)
	}
	for _, record := range []struct {
		kind        string
		id          domain.ID
		allow, deny *client
	}{
		{"pasu_task", task.ID, taskAudit, inboxAudit},
		{"pasu_task_comment", comment.ID, taskAudit, inboxAudit},
		{domain.PasuInboxEventRecord, item.ID, inboxAudit, taskAudit},
	} {
		path := "/api/v1/audit-log?entity_type=" + record.kind + "&entity_id=" + string(record.id)
		for _, denied := range []*client{auditOnly, record.deny} {
			if got := items(t, denied.must(http.StatusOK, "GET", path, nil)); len(got) != 0 {
				t.Fatalf("audit token lacked underlying %s read scope but could inspect rows: %v", record.kind, got)
			}
		}
		if got := items(t, record.allow.must(http.StatusOK, "GET", path, nil)); len(got) == 0 {
			t.Fatalf("authorized bearer did not get %s audit rows", record.kind)
		}
	}
}

func TestPGPasuTaskPinnedArtifactAndStageBoundaries(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, _ := d.matter("Synthetic first matter", "", nil)
	other, _ := d.matter("Synthetic second matter", "", nil)
	file := d.upload(d.atty, matter, "reference.txt", "text/plain", []byte("# Synthetic working note\nstate: waived"), nil)
	fileID, ver := str(t, file, "id"), str(t, file, "current_version_id")
	task := str(t, d.atty.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Synthetic artifact task", "matter_id": matter}).json, "id")
	wrong := str(t, d.atty.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Synthetic wrong matter", "matter_id": other}).json, "id")
	path := pasuTaskPath + "/" + task
	body := map[string]any{"version": 1, "artifact": map[string]any{"file_id": fileID, "version_id": ver}}
	d.atty.must(http.StatusNotFound, "POST", pasuTaskPath+"/"+wrong+"/artifact", body)
	pin := d.staff.do("POST", path+"/artifact", body, "Idempotency-Key", "artifact-pin")
	if pin.code != http.StatusOK || !strings.Contains(pin.body, ver) {
		t.Fatalf("original file link should be visible to authorized staff: %d %s", pin.code, pin.body)
	}
	if got := d.staff.must(http.StatusOK, "GET", path, nil); !strings.Contains(got.body, ver) {
		t.Fatalf("staff could not read originally accessible pin: %s", got.body)
	}
	d.atty.must(http.StatusOK, "POST", "/api/v1/files/"+fileID+"/trash", nil)
	d.staff.must(http.StatusNotFound, "POST", path+"/artifact", map[string]any{"version": 2, "artifact": body["artifact"]})
	if got := d.staff.do("POST", path+"/artifact", body, "Idempotency-Key", "artifact-pin"); got.code != http.StatusOK || strings.Contains(got.body, ver) || strings.Contains(got.body, fileID) {
		t.Fatalf("cached link receipt did not revalidate revoked file access: %d %s", got.code, got.body)
	}
	if got := d.staff.must(http.StatusOK, "GET", path, nil); strings.Contains(got.body, ver) || strings.Contains(got.body, fileID) {
		t.Fatalf("task exposed a forbidden artifact: %s", got.body)
	}
	d.atty.must(http.StatusOK, "POST", "/api/v1/files/"+fileID+"/restore", nil)
	if got := d.atty.must(http.StatusOK, "GET", path, nil); !strings.Contains(got.body, ver) || got.json["state"] != "open" || num(t, got.json, "version") != 2 {
		t.Fatalf("native file restoration did not recover the same immutable task pin: %s", got.body)
	}
	token := d.token(map[string]any{"name": "synthetic-task-only", "scopes": []string{"pasu_tasks:read"}})
	if got := token.must(http.StatusOK, "GET", path, nil); strings.Contains(got.body, ver) {
		t.Fatal("task bearer without file scope discovered the version")
	}
	p := domain.Principal{UserID: domain.ID(d.attyID), Roles: []domain.Role{domain.RoleAttorney}, Source: domain.SourceUI}
	ref := pasutasks.Stage{RunID: domain.ID(task), StageID: domain.ID(task), CheckpointID: domain.ID(task)}
	unboundTasks := *d.app.PasuTasks
	unboundTasks.VerifyStage = nil
	if _, err := unboundTasks.LinkStage(context.Background(), p, domain.ID(task), 2, ref); !isPasuCode(err, domain.CodeForbidden) {
		t.Fatalf("unbound runtime should fail closed: %v", err)
	}
	if _, err := d.app.PasuTasks.LinkStage(context.Background(), p, domain.ID(task), 2, ref); !isPasuCode(err, domain.CodeNotFound) {
		t.Fatalf("bound Pasu runtime should reject nonexistent stage checkpoint: %v", err)
	}
	// Synthetic test adapter only. It models an exact matter/run grant and proves
	// the task service calls authorization on both link and read. The assistant
	// resolver does not accept arbitrary client input.
	runtimeTasks := *d.app.PasuTasks
	runtimeTasks.VerifyStage = func(_ context.Context, who domain.Principal, m *domain.ID, got pasutasks.Stage) error {
		if who.UserID != p.UserID || m == nil || string(*m) != matter || got != ref {
			return domain.NotFound("stage checkpoint")
		}
		return nil
	}
	if _, err := runtimeTasks.LinkStage(context.Background(), p, domain.ID(wrong), 1, ref); !isPasuCode(err, domain.CodeNotFound) {
		t.Fatalf("cross-matter checkpoint was not refused: %v", err)
	}
	stageEventCount := func() int {
		t.Helper()
		var count int
		err := d.app.Pool.QueryRow(`SELECT count(*) FROM core.events
			WHERE record_id=$1 AND action='pasu_task.updated'`, task).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}
		return count
	}
	before := stageEventCount()
	linked, err := runtimeTasks.LinkStage(context.Background(), p, domain.ID(task), 2, ref)
	if err != nil || linked.Stage == nil || linked.Version != 3 || linked.State != "open" {
		t.Fatalf("valid checkpoint reference changed task state or was lost: %+v %v", linked, err)
	}
	staff := domain.Principal{UserID: domain.ID(d.staffID), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	if got, err := runtimeTasks.Get(context.Background(), staff, domain.ID(task)); err != nil || got.Stage != nil {
		t.Fatalf("task exposed another user's checkpoint: %+v %v", got.Stage, err)
	}
	if stageEventCount() != before+1 {
		t.Fatal("authorized stage attachment did not publish exactly one task update")
	}
	replacement := d.upload(d.atty, matter, "other-reference.txt", "text/plain", []byte("Synthetic replacement body"), nil)
	file2, version2 := str(t, replacement, "id"), str(t, replacement, "current_version_id")
	d.atty.must(http.StatusOK, "POST", path+"/artifact", map[string]any{"version": 3, "artifact": map[string]any{"file_id": file2, "version_id": version2}})
	d.atty.must(http.StatusOK, "POST", path+"/artifact", map[string]any{"version": 4, "artifact": nil})
	artifactHistory, err := d.app.Audit.ForEntity(context.Background(), "pasu_task", domain.ID(task))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"": fileID + ":" + ver, fileID + ":" + ver: file2 + ":" + version2, file2 + ":" + version2: ""}
	for _, row := range artifactHistory {
		if v, ok := want[row.OldValue]; ok && row.Field == pasutasks.ArtifactAuditField && row.NewValue == v {
			delete(want, row.OldValue)
		}
	}
	if len(want) != 0 {
		t.Fatalf("immutable attachment history could not be reconstructed: %v", want)
	}
	historyPath := "/api/v1/audit-log?entity_type=pasu_task&entity_id=" + task
	allowed := d.admin.must(http.StatusOK, "GET", historyPath, nil).body
	if !strings.Contains(allowed, ver) || !strings.Contains(allowed, version2) || strings.Contains(allowed, "Synthetic replacement body") {
		t.Fatalf("authorized audit does not distinguish opaque pins safely: %s", allowed)
	}
	full := d.token(map[string]any{"name": "Pasu audit with file capability", "scopes": []string{"audit:read", "pasu_tasks:read", "files:read"}})
	if got := full.must(http.StatusOK, "GET", historyPath, nil).body; !strings.Contains(got, ver) || !strings.Contains(got, version2) {
		t.Fatalf("authorized bearer could not reconstruct the same pin history: %s", got)
	}
	call := mcpCall(full, toolName(t, "GET", "/api/v1/audit-log"), map[string]any{"query": map[string]any{"entity_type": "pasu_task", "entity_id": task}})
	if strings.Contains(call.body, `"isError":true`) || !strings.Contains(call.body, ver) || !strings.Contains(call.body, version2) {
		t.Fatalf("authorized MCP audit did not match REST: %s", call.body)
	}
	nofile := d.token(map[string]any{"name": "Pasu audit without file capability", "scopes": []string{"audit:read", "pasu_tasks:read"}})
	if denied := nofile.must(http.StatusOK, "GET", historyPath, nil).body; strings.Contains(denied, ver) || strings.Contains(denied, version2) || !strings.Contains(denied, "redacted") {
		t.Fatalf("audit reader without file access discovered an immutable version: %s", denied)
	}
	uiPins := func(filter string) string {
		t.Helper()
		ui := d.admin.must(http.StatusOK, "GET", "/admin?tab=system"+filter, nil).body
		_, panel, ok := strings.Cut(ui, "<h2>Audit log</h2>")
		if !ok {
			t.Fatal("admin System tab omitted its Audit log panel")
		}
		return strings.SplitN(panel, "</section>", 2)[0]
	}
	taskOnly := "&audit_type=pasu_task&audit_record=" + task
	if got := uiPins(taskOnly); !strings.Contains(got, ver) || !strings.Contains(got, version2) {
		t.Fatal("admin System tab did not expose currently authorized historical pins")
	}
	d.atty.must(http.StatusOK, "POST", "/api/v1/files/"+file2+"/trash", nil)
	for _, principal := range []*client{d.admin, full} {
		if revoked := principal.must(http.StatusOK, "GET", historyPath, nil).body; strings.Contains(revoked, file2) || strings.Contains(revoked, version2) {
			t.Fatalf("audit REST history exposed a now-revoked file pin: %s", revoked)
		}
	}
	if revoked := uiPins(taskOnly); !strings.Contains(revoked, "pasu_task") || strings.Contains(revoked, file2) || strings.Contains(revoked, version2) {
		t.Fatal("admin System tab audit exposed a now-revoked file pin")
	}
	// The whole log also has the file's own rows, such as its move to the trash, which
	// name the file as their record. The pinned version still doesn't show.
	if strings.Contains(uiPins(""), version2) {
		t.Fatal("admin System tab audit exposed a now-revoked version pin")
	}
	call = mcpCall(full, toolName(t, "GET", "/api/v1/audit-log"), map[string]any{"query": map[string]any{"entity_type": "pasu_task", "entity_id": task}})
	if strings.Contains(call.body, `"isError":true`) || strings.Contains(call.body, file2) || strings.Contains(call.body, version2) {
		t.Fatalf("MCP audit exposed a now-revoked file pin or stopped the audit entirely: %s", call.body)
	}
}

func TestPGPasuTaskMigrationOrdinaryCoreUpgrade(t *testing.T) {
	ctx := context.Background()
	dsn := testDSN(t)
	pool, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	all, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	before := make([]db.Migration, 0, len(all))
	for _, m := range all {
		if m.Version < 2470 {
			before = append(before, m)
		}
	}
	if err := db.Apply(ctx, pool, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatal(err)
	}
	var tableBefore bool
	if err := pool.QueryRowContext(ctx, `SELECT to_regclass('core.pasu_tasks') IS NULL`).Scan(&tableBefore); err != nil || !tableBefore {
		t.Fatalf("pre-Pasu schema should not have Pasu tasks: %v", err)
	}
	_, err = pool.ExecContext(ctx, `INSERT INTO core.settings (id,created_at,updated_at,created_by,key,value)
		VALUES ($1,1,1,$1,'firm.name','Synthetic existing firm')`, domain.SystemUserID)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := MigrateCount(ctx, dsn); err != nil || n != len(all)-len(before) {
		t.Fatalf("ordinary upgrade migrated %d: %v", n, err)
	}
	if n, err := MigrateCount(ctx, dsn); err != nil || n != 0 {
		t.Fatalf("repeat upgrade migrated %d: %v", n, err)
	}
	var firm string
	if err := pool.QueryRowContext(ctx, `SELECT value FROM core.settings WHERE key='firm.name'`).Scan(&firm); err != nil || firm != "Synthetic existing firm" {
		t.Fatalf("upgrade touched existing core data: %q %v", firm, err)
	}
	for _, name := range []string{"core.pasu_tasks", "core.pasu_task_comments", "core.pasu_inbox"} {
		var installed bool
		if err := pool.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&installed); err != nil || !installed {
			t.Fatalf("missing upgraded table: %s %v", name, err)
		}
	}
}

func tryPasuDown(t *testing.T, a *App) error {
	t.Helper()
	ctx := context.Background()
	all, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := a.Pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	spec := db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: all, OneTransaction: true}
	return db.RevertConn(ctx, conn, spec, []int{2470, 2480})
}

func isPasuCode(err error, code string) bool {
	e, ok := err.(*domain.APIError)
	return ok && e.Code == code
}
