package core

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/pasu"
)

func TestPGPasuBoardContractAndFocusedNotifications(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	makeTask := func(label, assignee, priority string) string {
		return str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
			"title": label, "assignee_id": assignee, "lane": "triage", "priority": priority,
		}).json, "id")
	}
	assigned := makeTask("Synthetic initial assignment", d.attyID, "high")
	makeTask("Synthetic newer task", d.attyID, "low")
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
	notice := func(userID, needle string) string {
		t.Helper()
		var id string
		err := d.app.Pool.QueryRow(`SELECT id FROM core.notifications WHERE user_id=$1 AND kind='pasu_task' AND link LIKE $2`,
			userID, "%"+needle+"%").Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	focus := func(c *client, userID, query, record string) string {
		t.Helper()
		id := notice(userID, query)
		target := c.must(http.StatusSeeOther, "POST", "/notifications/"+id+"/open",
			url.Values{"csrf": {csrfFrom(t, c)}}).loc
		if !strings.Contains(target, query) || !strings.Contains(c.must(http.StatusOK, "GET", target, nil).body, record) {
			t.Fatalf("notification did not open its exact record: %s", target)
		}
		var readAt int64
		if err := d.app.Pool.QueryRow("SELECT read_at FROM core.notifications WHERE id=$1", id).Scan(&readAt); err != nil || readAt <= 0 {
			t.Fatalf("notification acknowledgement missing: %d %v", readAt, err)
		}
		return target
	}
	taskTarget := focus(d.atty, d.attyID, "focus_task="+assigned, `data-task-id="`+assigned+`"`)
	d.staff.must(http.StatusNotFound, "GET", taskTarget, nil)
	d.staff.must(http.StatusOK, "POST", pasuTaskPath+"/"+assigned+"/assignment", map[string]any{
		"version": 1, "assignee_id": d.staffID,
	})
	d.atty.must(http.StatusNotFound, "GET", taskTarget, nil)
	handoff := d.staff.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": assigned, "recipient_id": d.attyID, "request_key": "synthetic-original",
	})
	original := str(t, handoff.json, "id")
	receiptTarget := focus(d.atty, d.attyID, "focus_receipt="+original, `data-inbox-id="`+original+`"`)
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
