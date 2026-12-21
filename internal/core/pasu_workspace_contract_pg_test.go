package core

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
)

func TestPGPasuBoardContractAndFocusedNotifications(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	makeTask := func(c *client, label, assignee, priority string) string {
		return str(t, c.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
			"title": label, "assignee_id": assignee, "lane": "triage", "priority": priority,
		}).json, "id")
	}
	assigned := makeTask(d.staff, "Synthetic initial assignment", d.attyID, "high")
	makeTask(d.atty, "Synthetic newer task", d.attyID, "low")
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.max_page_size", map[string]any{"value": 1})
	filters := map[string]any{"scope": "firm", "assignee_id": d.attyID, "priority": "high",
		"lane": "triage", "state": "open", "assignment": "assigned"}
	u := url.Values{}
	for key, val := range filters {
		u.Set(key, val.(string))
	}
	rows := items(t, d.admin.must(http.StatusOK, "GET", pasuTaskPath+"?"+u.Encode(), nil))
	if len(rows) != 1 || rows[0]["id"] != assigned {
		t.Fatalf("board filters did not operate before pagination: %v", rows)
	}
	d.staff.must(http.StatusForbidden, "GET", pasuTaskPath+"?"+u.Encode(), nil)
	mcp := mcpCall(d.admin, toolName(t, "GET", pasuTaskPath), map[string]any{"query": filters})
	if strings.Contains(mcp.body, `"isError":true`) || !strings.Contains(mcp.body, assigned) {
		t.Fatalf("MCP filters differed from REST: %s", mcp.body)
	}
	// Open the actual notification under the assignee's session. The initial
	// assignment must remain reachable after a newer card displaced it from page 1.
	focus := func(c *client, title, query, record string) string {
		t.Helper()
		var notePath string
		for _, page := range []string{"/ui/notifications", "/notifications"} {
			view := c.must(http.StatusOK, "GET", page, nil).body
			matches := regexp.MustCompile(`/notifications/([0-9a-f-]+)/open`).FindAllString(view, -1)
			if !strings.Contains(view, title) || len(matches) != 1 {
				t.Fatalf("shell did not expose the one expected notification at max page size one: %s", page)
			}
			notePath = matches[0]
		}
		target := c.must(http.StatusSeeOther, "POST", notePath, url.Values{"csrf": {csrfFrom(t, c)}}).loc
		if !strings.Contains(target, query) || !strings.Contains(c.must(http.StatusOK, "GET", target, nil).body, record) {
			t.Fatalf("notification did not open its exact record: %s", target)
		}
		note := c.must(http.StatusOK, "GET", "/api/v1"+strings.TrimSuffix(notePath, "/open"), nil).json
		if note["read_at"] == nil {
			t.Fatal("notification acknowledgement missing")
		}
		return target
	}
	taskTarget := focus(d.atty, "A Pasu task was assigned to you", "focus_task="+assigned, `data-task-id="`+assigned+`"`)
	d.staff.must(http.StatusNotFound, "GET", taskTarget, nil)
	d.staff.must(http.StatusOK, "POST", pasuTaskPath+"/"+assigned+"/assignment", map[string]any{
		"version": 1, "assignee_id": d.staffID,
	})
	d.atty.must(http.StatusNotFound, "GET", taskTarget, nil)
	handoff := d.staff.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": assigned, "recipient_id": d.attyID, "request_key": "synthetic-original",
	})
	original := str(t, handoff.json, "id")
	receiptTarget := focus(d.atty, "A Pasu task was sent to your inbox", "focus_receipt="+original, `data-inbox-id="`+original+`"`)
	d.admin.must(http.StatusNotFound, "GET", receiptTarget, nil)
	delegate := pasuInboxPath + "/" + original + "/delegate"
	open := map[string]any{"recipient_id": d.staffID, "request_key": "synthetic-forwarded"}
	d.admin.must(http.StatusNotFound, "POST", delegate, open)
	d.atty.must(http.StatusBadRequest, "POST", delegate, map[string]any{"recipient_id": d.attyID, "request_key": "synthetic-self-forward"})
	sent := d.atty.must(http.StatusCreated, "POST", delegate, open)
	forwarded := str(t, sent.json, "id")
	mcp = mcpCall(d.atty, toolName(t, "POST", pasuInboxPath+"/{inbox_id}/delegate"), map[string]any{
		"path": map[string]any{"inbox_id": original}, "body": open,
	})
	if forwarded == original || strings.Contains(mcp.body, `"isError":true`) || !strings.Contains(mcp.body, forwarded) ||
		str(t, sent.json, "task_id") != assigned {
		t.Fatalf("REST/MCP forwarding did not preserve the canonical task: %s %s", sent.body, mcp.body)
	}
	replay := d.atty.must(http.StatusOK, "POST", delegate, open)
	if replay.json["id"] != forwarded {
		t.Fatal("request-key replay duplicated the handoff")
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": false})
	d.atty.must(http.StatusForbidden, "POST", delegate, open)
	d.atty.must(http.StatusForbidden, "GET", receiptTarget, nil)
	got := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+assigned, nil).json
	if got["assignee_id"] != d.staffID || num(t, got, "version") != 2 {
		t.Fatalf("forwarding changed the task: %v", got)
	}
}

func TestPGPasuNotificationScopesAndNativeCreateReplay(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	owner := str(t, d.admin.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	key, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	payload := url.Values{"title": {"Synthetic double click"}, "assignee_id": {owner}, "idempotency_key": {string(key)}}
	boardForm(t, d.staff, "create", "firm", payload)
	boardForm(t, d.staff, "create", "firm", payload)
	reused := url.Values{"view": {"firm"}, "title": {"Different title"}, "idempotency_key": {string(key)}}
	d.staff.must(http.StatusConflict, "POST", "/pasu/actions/create", reused)
	rows := items(t, d.staff.must(http.StatusOK, "GET", pasuTaskPath, nil))
	if len(rows) != 1 {
		t.Fatalf("native create retry generated %d canonical tasks", len(rows))
	}
	task := str(t, rows[0], "id")
	sent := d.staff.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": task, "recipient_id": owner, "request_key": "synthetic-notification-scope",
	})
	receipt := str(t, sent.json, "id")
	var noteID string
	if err := d.app.Pool.QueryRow("SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2", owner, "%"+receipt+"%").Scan(&noteID); err != nil {
		t.Fatal(err)
	}
	readOnly := d.token(map[string]any{"name": "Synthetic notifications only", "scopes": []string{"notifications:read", "notifications:write"}})
	taskRead := d.token(map[string]any{"name": "Synthetic task notice", "scopes": []string{"notifications:read", "pasu_tasks:read"}})
	inboxRead := d.token(map[string]any{"name": "Synthetic inbox notice", "scopes": []string{"notifications:read", "pasu_inbox:read"}})
	check := func(c *client, seesTask, seesReceipt bool) {
		t.Helper()
		got := c.must(http.StatusOK, "GET", "/api/v1/notifications?read=false", nil).body
		if strings.Contains(got, task) != seesTask || strings.Contains(got, receipt) != seesReceipt {
			t.Fatal("Pasu notification did not respect the caller's current task/inbox scope")
		}
	}
	check(d.admin, true, true)
	check(readOnly, false, false)
	check(taskRead, true, false)
	check(inboxRead, false, true)
	readOnly.must(http.StatusNotFound, "GET", "/api/v1/notifications/"+noteID, nil)
	readOnly.must(http.StatusNotFound, "POST", "/api/v1/notifications/"+noteID+"/read", nil)
	readOnly.must(http.StatusNotFound, "DELETE", "/api/v1/notifications/"+noteID, nil)
	d.admin.must(http.StatusBadRequest, "POST", "/api/v1/notifications", map[string]any{
		"user_id": owner, "kind": domain.PasuTaskNoticeKind, "title": "Synthetic false notice",
		"link": "/pasu?view=inbox&focus_receipt=" + receipt,
	})
	readOnly.must(http.StatusNoContent, "POST", "/api/v1/notifications:read-all", nil)
	check(d.admin, true, true)

	// Closed tasks stay inspectable, but a historical receipt cannot be accepted or delegated.
	d.staff.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+task, map[string]any{"version": 1, "state": "done"})
	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=inbox&focus_receipt="+receipt, nil).body
	if !strings.Contains(page, "Task closed") || strings.Contains(page, "/pasu/actions/accept") ||
		strings.Contains(page, "/pasu/actions/delegate") {
		t.Fatal("closed receipt still offered an unavailable action")
	}
	peer := d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic revoked role notice", "assignee_id": d.attyID,
	})
	assigned := str(t, peer.json, "id")
	inbox := func() resp { return d.atty.do("GET", "/api/v1/notifications", nil) }
	if got := inbox(); got.code != http.StatusOK || !strings.Contains(got.body, assigned) {
		t.Fatal("staff recipient did not receive their initial assignment")
	}
	working := d.atty.must(http.StatusOK, "GET", "/api/v1/me/layout?page=pasu", nil).json
	saved := d.atty.must(http.StatusCreated, "POST", "/api/v1/me/layouts?page=pasu",
		map[string]any{"name": "Synthetic private replay preset", "widgets": working["widgets"]})
	apply := "/api/v1/me/layouts/" + str(t, saved.json, "id") + "/apply"
	first := d.atty.do("POST", apply, nil, "Idempotency-Key", "synthetic-role-scoped-layout-replay")
	if first.code != http.StatusOK || !strings.Contains(first.body, "Synthetic private replay preset") {
		t.Fatalf("could not establish the private stored response: %d", first.code)
	}

	keepReceipt := d.staff.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": assigned, "recipient_id": d.attyID, "request_key": "synthetic-retained-inbox",
	})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/users/"+d.attyID, map[string]any{"roles": []string{"accountant"}})
	inspectionURL := "/pasu?view=inbox&member=" + d.attyID
	inspection := d.admin.must(http.StatusOK, "GET", inspectionURL, nil).body
	if !strings.Contains(inspection, "retained inbox") ||
		!strings.Contains(inspection, `data-inbox-id="`+str(t, keepReceipt.json, "id")+`"`) ||
		strings.Contains(inspection, "/pasu/actions/accept") {
		t.Fatal("admin could not read the retained inbox without assuming recipient powers")
	}
	d.staff.must(http.StatusForbidden, "GET", inspectionURL, nil)
	card := d.staff.must(http.StatusOK, "GET", "/pasu?view=firm", nil).body
	current := regexp.MustCompile(`value="([0-9a-f-]+)" selected>Keep current assignee \(unavailable\)`).FindStringSubmatch(card)
	if len(current) != 2 || current[1] != d.attyID {
		t.Fatal("native form did not preserve the existing unavailable assignee as its default")
	}
	boardForm(t, d.staff, "assign", "firm", url.Values{"task_id": {assigned}, "version": {"1"}, "assignee_id": {current[1]}})
	after := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+assigned, nil).json
	if num(t, after, "version") != 1 || after["assignee_id"] != d.attyID {
		t.Fatal("saving the default assignment silently changed the task")
	}
	d.atty.must(http.StatusOK, "GET", "/api/v1/me/layout", nil)
	replay := d.atty.do("POST", apply, nil, "Idempotency-Key", "synthetic-role-scoped-layout-replay")
	if replay.code != http.StatusNotFound || strings.Contains(replay.body, "Synthetic private replay preset") {
		t.Fatalf("former staff received cached private layout data: %d", replay.code)
	}
	if got := inbox(); (got.code != http.StatusOK && got.code != http.StatusUnauthorized && got.code != http.StatusForbidden) ||
		strings.Contains(got.body, assigned) {
		t.Fatal("historical Pasu metadata remained available after staff role revocation")
	}
}

func TestPasuWorkspacePreferenceCharacterLimits(t *testing.T) {
	atLimit := strings.Repeat("\u00e9", domain.PasuTaskLaneMaxChars)
	for _, key := range []string{"lane", "label_open", "label_done", "label_waived"} {
		supplementary := strings.Repeat("\U0001f5c2", domain.PasuTaskLaneMaxChars)
		if !pasuPreference(key, atLimit, true) || !pasuPreference(key, supplementary, true) ||
			pasuPreference(key, atLimit+"x", true) || pasuPreference(key, supplementary+"x", true) ||
			pasuPreference(key, "bad\x00value", true) || pasuPreference(key, "\xff", true) {
			t.Fatalf("%s did not enforce the canonical character limit", key)
		}
	}
}
