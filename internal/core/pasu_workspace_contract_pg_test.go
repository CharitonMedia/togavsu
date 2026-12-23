package core

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

func TestPGPasuBoardContractAndFocusedNotifications(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	makeTask := func(c *client, label, assignee, priority string) string {
		return str(t, c.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
			"title": label, "assignee_id": assignee, "lane": "triage", "priority": priority,
		}).json, "id")
	}
	assigned := makeTask(d.staff, "Synthetic initial assignment", d.attyID, "high")
	other := makeTask(d.atty, "Synthetic newer task", d.attyID, "low")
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
	findNotice := func(c *client, page, title string) string {
		t.Helper()
		view := c.must(http.StatusOK, "GET", page, nil).body
		matches := regexp.MustCompile(`/notifications/([0-9a-f-]+)/open`).FindAllString(view, -1)
		if !strings.Contains(view, title) || len(matches) != 1 {
			t.Fatalf("shell did not expose one expected notification at max page size one: %s", page)
		}
		return matches[0]
	}
	openNotice := func(c *client, notePath, query, record string) string {
		t.Helper()
		target := c.must(http.StatusSeeOther, "POST", notePath, url.Values{"csrf": {csrfFrom(t, c)}}).loc
		if target != "/pasu/notices/"+strings.TrimSuffix(strings.TrimPrefix(notePath, "/notifications/"), "/open") {
			t.Fatalf("notification did not open its stable history: %s", target)
		}
		body := c.must(http.StatusOK, "GET", target, nil).body
		if !strings.Contains(body, query) || strings.Contains(body, record) {
			t.Fatal("history did not preserve the original item reference independently of the live card")
		}
		note := c.must(http.StatusOK, "GET", "/api/v1"+strings.TrimSuffix(notePath, "/open"), nil).json
		if note["read_at"] == nil {
			t.Fatal("notification acknowledgement missing")
		}
		return target
	}
	focus := func(c *client, title, query, record string) string {
		t.Helper()
		bell := findNotice(c, "/ui/notifications", title)
		full := findNotice(c, "/notifications", title)
		if bell != full {
			t.Fatal("bell and full history did not expose the same newest unread item")
		}
		return openNotice(c, full, query, record)
	}
	taskTarget := focus(d.atty, "A Pasu task was assigned to you", "focus_task="+assigned, `data-task-id="`+assigned+`"`)
	d.staff.must(http.StatusNotFound, "GET", taskTarget, nil)
	d.staff.must(http.StatusOK, "POST", pasuTaskPath+"/"+assigned+"/assignment", map[string]any{
		"version": 1, "assignee_id": d.staffID,
	})
	d.atty.must(http.StatusOK, "GET", taskTarget, nil)
	handoff := d.staff.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": assigned, "recipient_id": d.attyID, "request_key": "synthetic-original",
	})
	original := str(t, handoff.json, "id")
	// Distinct millisecond keys make the native history ordering deterministic.
	time.Sleep(2 * time.Millisecond)
	newer := d.staff.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": other, "recipient_id": d.attyID, "request_key": "synthetic-newer",
	})
	newerReceipt := str(t, newer.json, "id")
	const handoffTitle = "A Pasu task was sent to your inbox"
	newerPath := findNotice(d.atty, "/ui/notifications", handoffTitle)
	focus(d.atty, handoffTitle, "focus_receipt="+newerReceipt, `data-inbox-id="`+newerReceipt+`"`)
	fullPage := d.atty.must(http.StatusOK, "GET", "/notifications", nil).body
	older := regexp.MustCompile(`href="(/notifications\?cursor=[^"]+)">Older notifications`).FindStringSubmatch(fullPage)
	if len(older) != 2 {
		t.Fatal("opening newest did not leave a browser route to the older unread handoff")
	}
	olderPath := findNotice(d.atty, html.UnescapeString(older[1]), handoffTitle)
	if findNotice(d.atty, "/ui/notifications", handoffTitle) != newerPath {
		t.Fatal("the bell preview did not retain the recently opened handoff")
	}
	if findNotice(d.atty, "/notifications?unread=1", handoffTitle) != olderPath {
		t.Fatal("the unread view did not surface the older handoff")
	}
	receiptTarget := openNotice(d.atty, olderPath, "focus_receipt="+original, `data-inbox-id="`+original+`"`)
	d.admin.must(http.StatusOK, "GET", receiptTarget, nil)
	d.staff.must(http.StatusNotFound, "GET", receiptTarget, nil)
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
	d.atty.must(http.StatusOK, "GET", receiptTarget, nil)
	got := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+assigned, nil).json
	if got["assignee_id"] != d.staffID || num(t, got, "version") != 2 {
		t.Fatalf("forwarding changed the task: %v", got)
	}
}

type pasuNoticeWriteResult struct {
	count int
	err   error
}

// Wait for the exact notice SQL to block on the uncommitted source writer.
// A timeout alone would also pass without proving a conflicting mutation ran.
func waitForPasuNoticeLock(ctx context.Context, pool *sql.DB, blocker int, pattern string, done <-chan pasuNoticeWriteResult) error {
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		var blocked bool
		if err := pool.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
			AND query LIKE $2)`, blocker, pattern).Scan(&blocked); err != nil {
			return err
		}
		if blocked {
			return nil
		}
		select {
		case got := <-done:
			return fmt.Errorf("acknowledgement completed before checking its concurrent source update: %d, %v", got.count, got.err)
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func TestPGPasuAcknowledgementWaitsForConcurrentReassignment(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	actor := testkit.Caller(t, d.app.Identity, d.admin.kit()).Principal
	recipient := testkit.Caller(t, d.app.Identity, d.atty.kit()).Principal
	for _, mode := range []string{"single", "bulk", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			task := str(t, d.admin.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
				"title": "Synthetic concurrent notice " + mode, "assignee_id": d.attyID,
			}).json, "id")
			var note domain.ID
			if err := d.app.Pool.QueryRow(`SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2`,
				d.attyID, "%"+task+"%").Scan(&note); err != nil {
				t.Fatal(err)
			}
			done := make(chan pasuNoticeWriteResult, 1)
			wait, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			err := audit.WithTx(t.Context(), d.app.Pool, func(txCtx context.Context) error {
				tx := audit.Tx(txCtx, d.app.Pool)
				var assignPID int
				if err := tx.QueryRowContext(txCtx, `SELECT pg_backend_pid()`).Scan(&assignPID); err != nil {
					return err
				}
				if mode == "disabled" {
					var id domain.ID
					if err := tx.QueryRowContext(txCtx, `SELECT id FROM core.pasu_tasks WHERE id=$1 FOR UPDATE`, task).Scan(&id); err != nil {
						return err
					}
				} else {
					assignee := domain.ID(d.staffID)
					if _, err := d.app.PasuTasks.Assign(txCtx, actor, domain.ID(task), domain.PasuTaskInitialVersion, &assignee); err != nil {
						return err
					}
				}
				go func() {
					if mode != "single" {
						n, err := d.app.Trust.MarkAllRead(wait, recipient)
						done <- pasuNoticeWriteResult{n, err}
					} else {
						_, err := d.app.Trust.MarkRead(wait, recipient, note)
						done <- pasuNoticeWriteResult{err: err}
					}
				}()
				if err := waitForPasuNoticeLock(wait, d.app.Pool, assignPID, "%FOR SHARE OF t%", done); err != nil {
					return err
				}
				if mode == "disabled" {
					_, err := d.app.Settings.Set(wait, string(pasu.KanbanInbox), "false", actor)
					return err
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				var api *domain.APIError
				if mode == "single" && (!errors.As(got.err, &api) || api.HTTPStatus() != http.StatusNotFound) {
					t.Fatalf("a former recipient could acknowledge the notice: %v", got.err)
				}
				if mode != "single" && (got.err != nil || got.count != 0) {
					t.Fatalf("bulk acknowledged a hidden notice: %d %v", got.count, got.err)
				}
			case <-wait.Done():
				t.Fatal(wait.Err())
			}
			var readAt int64
			var audited int
			if err := d.app.Pool.QueryRow(`SELECT read_at,
				(SELECT count(*) FROM core.audit_log WHERE entity='notification'
				AND entity_id=$1 AND reason='notification.read')
				FROM core.notifications WHERE id=$1`, note).Scan(&readAt, &audited); err != nil {
				t.Fatal(err)
			}
			if readAt != 0 || audited != 0 {
				t.Fatal("a rejected acknowledgement changed or audited the hidden notice")
			}
		})
	}
}

func TestPGPasuDismissalWinsWaitingAcknowledgement(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	recipient := testkit.Caller(t, d.app.Identity, d.atty.kit()).Principal
	for _, mode := range []string{"single", "bulk"} {
		t.Run(mode, func(t *testing.T) {
			task := str(t, d.admin.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
				"title": "Synthetic dismissal ordering " + mode, "assignee_id": d.attyID,
			}).json, "id")
			var note domain.ID
			if err := d.app.Pool.QueryRow(`SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2`,
				d.attyID, "%"+task+"%").Scan(&note); err != nil {
				t.Fatal(err)
			}
			wait, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			done := make(chan pasuNoticeWriteResult, 1)
			err := audit.WithTx(wait, d.app.Pool, func(ctx context.Context) error {
				var pid int
				if err := audit.Conn(ctx, d.app.Pool).QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
					return err
				}
				if err := d.app.Trust.DeleteNotification(ctx, recipient, note); err != nil {
					return err
				}
				go func() {
					if mode == "bulk" {
						n, err := d.app.Trust.MarkAllRead(wait, recipient)
						done <- pasuNoticeWriteResult{n, err}
						return
					}
					_, err := d.app.Trust.MarkRead(wait, recipient, note)
					done <- pasuNoticeWriteResult{err: err}
				}()
				return waitForPasuNoticeLock(wait, d.app.Pool, pid, "%WHERE id=$1 AND user_id=$2 FOR UPDATE%", done)
			})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				var api *domain.APIError
				if mode == "single" && (!errors.As(got.err, &api) || api.HTTPStatus() != http.StatusNotFound) {
					t.Fatalf("dismissed notice was acknowledged: %v", got.err)
				}
				if mode == "bulk" && (got.err != nil || got.count != 0) {
					t.Fatalf("dismissed notice was bulk acknowledged: %d %v", got.count, got.err)
				}
			case <-wait.Done():
				t.Fatal(wait.Err())
			}
			if n := d.count(`SELECT count(*) FROM core.notifications WHERE id=$1 AND read_at=0`, note); n != 1 {
				t.Fatal("dismissal did not retain the unread notice")
			}
			if n := d.count(`SELECT count(*) FROM core.events WHERE record_id=$1 AND action='notification.read'`, note); n != 0 {
				t.Fatal("dismissal incorrectly appended an acknowledgement")
			}
		})
	}
}

func TestPGPasuAcknowledgementPreservesHistoryAfterReassignmentAndSwitchOff(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	task := str(t, d.admin.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic original task", "assignee_id": d.attyID,
	}).json, "id")
	var note domain.ID
	if err := d.app.Pool.QueryRow(`SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2`,
		d.attyID, "%"+task+"%").Scan(&note); err != nil {
		t.Fatal(err)
	}
	path := "/pasu/notices/" + string(note)
	apiPath := "/api/v1" + path
	live := d.atty.must(http.StatusOK, "GET", "/api/v1/notifications/"+string(note), nil)
	if got := str(t, live.json, "link"); got != apiPath {
		t.Fatalf("live notice link = %q, want %q", got, apiPath)
	}
	d.admin.must(http.StatusNotFound, "POST", "/api/v1/notifications/"+string(note)+"/read", nil)
	d.atty.must(http.StatusNoContent, "DELETE", "/api/v1/notifications/"+string(note), nil)
	d.admin.must(http.StatusOK, "POST", pasuTaskPath+"/"+task+"/assignment", map[string]any{
		"version": 1, "assignee_id": d.staffID,
	})
	for _, event := range items(t, d.atty.must(http.StatusOK, "GET", "/api/v1/events", nil)) {
		if event["record_id"] == string(note) && event["action"] == domain.PasuNoticeDeletedEvent {
			t.Fatal("the live event feed disclosed dismissal after reassignment")
		}
	}
	d.admin.must(http.StatusOK, "POST", pasuTaskPath+"/"+task+"/assignment", map[string]any{
		"version": 2, "assignee_id": d.attyID,
	})
	var newer domain.ID
	if err := d.app.Pool.QueryRow(`SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2 AND id<>$3`,
		d.attyID, "%"+task+"%", note).Scan(&newer); err != nil {
		t.Fatal(err)
	}
	newerPath := "/api/v1/pasu/notices/" + string(newer)
	newerREST := d.atty.must(http.StatusOK, "GET", "/api/v1/notifications/"+string(newer), nil)
	newerMCP := mcpCall(d.atty, toolName(t, "GET", "/api/v1/notifications/{notification_id}"),
		map[string]any{"path": map[string]any{"notification_id": newer}})
	if newerPath == apiPath || newerREST.json["link"] != newerPath || !strings.Contains(newerMCP.body, newerPath) {
		t.Fatal("distinct notices did not keep distinct REST and MCP history links")
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": false})
	history := d.atty.must(http.StatusOK, "GET", path, nil).body
	if !strings.Contains(history, "A Pasu task was assigned to you") ||
		!strings.Contains(history, task) || strings.Contains(history, "Synthetic later task title") {
		t.Fatal("history did not preserve the notice independently of newer task contents")
	}
	d.staff.must(http.StatusNotFound, "GET", path, nil)
	d.staff.must(http.StatusNotFound, "GET", apiPath, nil)
	d.admin.must(http.StatusOK, "GET", path, nil)
	taskToken := d.token(map[string]any{"name": "Synthetic archive task read", "scopes": []string{"notifications:read", "pasu_tasks:read"}})
	inboxToken := d.token(map[string]any{"name": "Synthetic archive inbox read", "scopes": []string{"notifications:read", "pasu_inbox:read"}})
	discover := func(p domain.Principal) bool {
		for _, item := range d.app.listTools(p) {
			if item["name"] != "getPasuNoticeHistory" {
				continue
			}
			data, err := json.Marshal(item["inputSchema"])
			if err != nil || strings.Contains(string(data), "context_token") {
				t.Fatalf("archive discovery offered module delegation: %s %v", data, err)
			}
			return true
		}
		return false
	}
	viewer := domain.Principal{UserID: domain.ID(d.adminID), Roles: []domain.Role{domain.RoleAdmin}}
	for _, source := range []domain.ActorSource{domain.SourceModule, domain.SourceService, domain.SourceAPIToken} {
		viewer.Source, viewer.Scopes = source, []string{"notifications:read"}
		if discover(viewer) {
			t.Fatalf("archive discovered with unauthorized source or scopes: %s", source)
		}
	}
	viewer.Scopes = []string{"notifications:read", "pasu_tasks:read"}
	if !discover(viewer) {
		t.Fatal("eligible personal token could not discover the archive")
	}
	archive := taskToken.must(http.StatusOK, "GET", apiPath, nil)
	if archive.json["source_id"] != task || !strings.Contains(archive.body, "Notice dismissed") ||
		strings.Contains(archive.body, "Synthetic original task") {
		t.Fatal("archive API did not return the original notice and only safe metadata")
	}
	mcpArchive := mcpCall(taskToken, toolName(t, "GET", "/api/v1/pasu/notices/{notification_id}"),
		map[string]any{"path": map[string]any{"notification_id": note}})
	if strings.Contains(mcpArchive.body, `"isError":true`) || !strings.Contains(mcpArchive.body, "Notice dismissed") {
		t.Fatal("archive MCP tool did not return the retained notice")
	}
	inboxToken.must(http.StatusNotFound, "GET", apiPath, nil)
	auditOnly := d.token(map[string]any{"name": "Synthetic audit without notice scopes", "scopes": []string{"audit:read"}})
	auditTask := d.token(map[string]any{"name": "Synthetic scoped notice audit", "scopes": []string{"audit:read", "notifications:read", "pasu_tasks:read"}})
	for _, route := range []string{"/api/v1/audit-log", "/api/v1/audit-log?entity_type=notification&entity_id=" + string(note)} {
		if body := auditOnly.must(http.StatusOK, "GET", route, nil).body; strings.Contains(body, string(note)) {
			t.Fatal("audit-only bearer saw private notice audit records")
		}
		if body := auditTask.must(http.StatusOK, "GET", route, nil).body; !strings.Contains(body, string(note)) {
			t.Fatal("scoped administrator could not inspect retained notice audit records")
		}
	}
	empty := inboxToken.must(http.StatusOK, "GET", "/api/v1/pasu/notices?view=firm", nil)
	if !strings.Contains(empty.body, `"data":[]`) {
		t.Fatal("scope-filtered archive was not an empty array")
	}
	if archive.json["notice"].(map[string]any)["read_at"] != nil || strings.Contains(archive.body, "Notice marked read") {
		t.Fatal("dismissing an unread alert was incorrectly recorded as reading it")
	}
	if list := taskToken.must(http.StatusOK, "GET", "/api/v1/pasu/notices?view=firm", nil); !strings.Contains(list.body, apiPath) {
		t.Fatal("firm archive API did not include the original notice")
	}
	if got := d.admin.must(http.StatusOK, "GET", "/pasu/notices?view=firm", nil).body; !strings.Contains(got, path) {
		t.Fatal("admin could not find another recipient's historical notice")
	}
	d.atty.must(http.StatusNotFound, "GET", "/api/v1/notifications/"+string(note), nil)
	d.atty.must(http.StatusForbidden, "GET", "/pasu/notices?view=firm", nil)
	if got := d.atty.must(http.StatusOK, "GET", "/pasu/notices", nil).body; !strings.Contains(got, path) {
		t.Fatal("recipient could not find the dismissed notice in their archive")
	}
	d.admin.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+task, map[string]any{
		"version": 3, "title": "Synthetic later task title", "state": "done",
	})
	if old := d.atty.must(http.StatusSeeOther, "GET", "/pasu?view=my&focus_task="+task, nil); old.loc != "/pasu/notices" {
		t.Fatal("a legacy task URL with multiple notices did not open the archive")
	}
	afterDismiss := d.atty.must(http.StatusOK, "GET", path, nil).body
	if !strings.Contains(afterDismiss, "A Pasu task was assigned to you") ||
		!strings.Contains(afterDismiss, "Notice delivered") ||
		!strings.Contains(afterDismiss, "Notice dismissed") ||
		!regexp.MustCompile(`Notice dismissed · [0-9-]+ [0-9]{2}:[0-9]{2}:[0-9]{2} `).MatchString(afterDismiss) ||
		strings.Contains(afterDismiss, "Synthetic later task title") {
		t.Fatal("dismissal or task correction rewrote the stored notice or its action history")
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/users/"+d.attyID, map[string]any{"roles": []string{"accountant"}})
	d.atty.must(http.StatusOK, "GET", path, nil)
	d.atty.must(http.StatusSeeOther, "GET", "/pasu?view=my&focus_task="+task, nil)
	_, contact := testkit.Matter(t, d.admin.kit(), d.area, d.adminID,
		"Synthetic portal access boundary", "pasu-archive@client.example", nil)
	kit, _ := testkit.EnrollUser(t, d.app.Identity, d.srv.URL, d.admin.kit(),
		"Synthetic portal client", "pasu-archive@client.example", domain.ID(contact), domain.RoleClient)
	portal := wrapClient(kit)
	portal.must(http.StatusNotFound, "GET", path, nil)
	portal.must(http.StatusForbidden, "GET", "/pasu/notices", nil)
	portal.must(http.StatusForbidden, "GET", "/pasu?view=my&focus_task="+task, nil)
	var correctionActor, correctionSummary string
	if err := d.app.Pool.QueryRow(`SELECT actor_id, summary FROM core.events
		WHERE record_id=$1 AND action='pasu_task.updated'`, task).Scan(&correctionActor, &correctionSummary); err != nil ||
		correctionActor != d.adminID || correctionSummary != "Pasu task updated" {
		t.Fatalf("correction did not append a metadata-only event for its actor: %v", err)
	}
	var events int
	if err := d.app.Pool.QueryRow(`SELECT count(*) FROM core.events WHERE record_id=$1
		AND action IN ('notification.created','notification.read','notification.deleted')`, note).Scan(&events); err != nil || events != 2 {
		t.Fatalf("original and subsequent notice events were not retained: %d, %v", events, err)
	}
}

func TestPGPasuNoticeWritesWaitForRecipientRevocation(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	admin := testkit.Caller(t, d.app.Identity, d.admin.kit()).Principal
	accounts, err := d.app.accounts()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode   string
		id     string
		client *client
	}{{"downgrade", d.attyID, d.atty}, {"deactivate", d.staffID, d.staff}} {
		t.Run(tc.mode, func(t *testing.T) {
			viewer := testkit.Caller(t, d.app.Identity, tc.client.kit()).Principal
			task := str(t, d.admin.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
				"title": "Synthetic role-race notice " + tc.mode, "assignee_id": tc.id,
			}).json, "id")
			var note domain.ID
			if err := d.app.Pool.QueryRow(`SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2`,
				tc.id, "%"+task+"%").Scan(&note); err != nil {
				t.Fatal(err)
			}
			wait, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			done := make(chan pasuNoticeWriteResult, 1)
			err := audit.WithTx(t.Context(), d.app.Pool, func(txCtx context.Context) error {
				var pid int
				if err := audit.Tx(txCtx, d.app.Pool).QueryRowContext(txCtx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
					return err
				}
				if tc.mode == "downgrade" {
					roles := []domain.Role{domain.RoleAccountant}
					if _, err := accounts.UpdateUser(txCtx, admin, domain.ID(tc.id), dashboard.UserInput{Roles: &roles}); err != nil {
						return err
					}
				} else if err := accounts.DeactivateUser(txCtx, admin, domain.ID(tc.id)); err != nil {
					return err
				}
				go func() {
					if tc.mode == "downgrade" {
						n, err := d.app.Trust.MarkRead(wait, viewer, note)
						if n.Link != "" {
							err = errors.New("revoked recipient received the private notice link")
						}
						done <- pasuNoticeWriteResult{err: err}
					} else {
						done <- pasuNoticeWriteResult{err: d.app.Trust.DeleteNotification(wait, viewer, note)}
					}
				}()
				return waitForPasuNoticeLock(wait, d.app.Pool, pid, "%FROM users WHERE id=%FOR SHARE%", done)
			})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				want := http.StatusForbidden
				if tc.mode == "deactivate" {
					want = http.StatusUnauthorized
				}
				var problem *domain.APIError
				if !errors.As(got.err, &problem) || problem.HTTPStatus() != want {
					t.Fatalf("revoked recipient could act on its notice: %v", got.err)
				}
			case <-wait.Done():
				t.Fatal(wait.Err())
			}
			if n := d.count(`SELECT count(*) FROM core.notifications WHERE id=$1 AND read_at=0`, note); n != 1 {
				t.Fatal("revoked notice was acknowledged or deleted")
			}
		})
	}
}

func TestPGPasuSharedInboxMutationsRejectsSwitchOffWhileWaiting(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	admin := testkit.Caller(t, d.app.Identity, d.admin.kit()).Principal
	task := str(t, d.admin.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic shared forward wait", "assignee_id": d.attyID,
	}).json, "id")
	receipt := str(t, d.admin.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": task, "recipient_id": d.attyID, "request_key": "synthetic-forward-source",
	}).json, "id")
	for _, tc := range []struct{ action, mode string }{{"delegate", "rest"}, {"delegate", "mcp"}, {"accept", "rest"}, {"accept", "mcp"}} {
		t.Run(tc.action+"/"+tc.mode, func(t *testing.T) {
			d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": true})
			wait, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			done := make(chan pasuNoticeWriteResult, 1)
			key := "synthetic-forward-switch-" + tc.mode
			input := map[string]any{"recipient_id": d.staffID, "request_key": key}
			heldUser := d.staffID
			if tc.action == "accept" {
				heldUser = d.attyID
				input = map[string]any{"version": 1}
			}
			tool := toolName(t, "POST", pasuInboxPath+"/{inbox_id}/"+tc.action)
			err := audit.WithTx(t.Context(), d.app.Pool, func(txCtx context.Context) error {
				tx := audit.Tx(txCtx, d.app.Pool)
				var pid int
				var id domain.ID
				if err := tx.QueryRowContext(txCtx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
					return err
				}
				if err := tx.QueryRowContext(txCtx, `SELECT id FROM core.users WHERE id=$1 FOR UPDATE`, heldUser).Scan(&id); err != nil {
					return err
				}
				go func() {
					if tc.mode == "rest" {
						r := d.atty.do("POST", pasuInboxPath+"/"+receipt+"/"+tc.action, input)
						done <- pasuNoticeWriteResult{count: r.code}
					} else {
						r := mcpCall(d.atty, tool, map[string]any{"path": map[string]any{"inbox_id": receipt}, "body": input})
						var err error
						if r.code != http.StatusOK || !strings.Contains(r.body, `"isError":true`) || !strings.Contains(r.body, "turned off") {
							err = fmt.Errorf("MCP did not forbid forwarding after switch-off: %d %s", r.code, r.body)
						}
						done <- pasuNoticeWriteResult{err: err}
					}
				}()
				if err := waitForPasuNoticeLock(wait, d.app.Pool, pid, "%SELECT roles FROM users%FOR SHARE%", done); err != nil {
					return err
				}
				_, err := d.app.Settings.Set(wait, string(pasu.KanbanInbox), "false", admin)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				if got.err != nil || (tc.mode == "rest" && got.count != http.StatusForbidden) {
					t.Fatalf("shared inbox mutation was not refused: %d %v", got.count, got.err)
				}
			case <-wait.Done():
				t.Fatal(wait.Err())
			}
			if n := d.count(`SELECT count(*) FROM core.pasu_inbox WHERE sender_id=$1 AND request_key=$2`, d.attyID, key); n != 0 {
				t.Fatal("refused forward left a persisted handoff")
			}
			if n := d.count(`SELECT count(*) FROM core.pasu_inbox WHERE id=$1 AND accepted_at IS NULL`, receipt); n != 1 {
				t.Fatal("refused acceptance updated its receipt")
			}
			if n := d.count(`SELECT count(*) FROM core.pasu_tasks WHERE id=$1 AND version=1`, task); n != 1 {
				t.Fatal("refused acceptance advanced the canonical task version")
			}
		})
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": true})
	path := pasuInboxPath + "/" + receipt + "/accept"
	d.atty.must(http.StatusOK, "POST", path, map[string]any{"version": 1})
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": false})
	d.atty.must(http.StatusOK, "POST", path, map[string]any{"version": 1})
	if n := d.count(`SELECT count(*) FROM core.pasu_tasks WHERE id=$1 AND version=2`, task); n != 1 {
		t.Fatal("authorized existing acceptance replay changed the canonical task")
	}
}

func TestPGPasuNativeMoveRollsBackIfBoardTurnsOffWhileWaiting(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	admin := testkit.Caller(t, d.app.Identity, d.admin.kit()).Principal
	task := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic blocked native move",
	}).json, "id")
	wait, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	done := make(chan pasuNoticeWriteResult, 1)
	err := audit.WithTx(t.Context(), d.app.Pool, func(txCtx context.Context) error {
		tx := audit.Tx(txCtx, d.app.Pool)
		var pid int
		var held domain.ID
		if err := tx.QueryRowContext(txCtx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			return err
		}
		if err := tx.QueryRowContext(txCtx, `SELECT id FROM core.pasu_tasks WHERE id=$1 FOR UPDATE`, task).Scan(&held); err != nil {
			return err
		}
		go func() {
			r := d.staff.do("POST", "/pasu/actions/move", url.Values{
				"view": {"firm"}, "task_id": {task}, "version": {"1"}, "new_state": {"done"},
			})
			done <- pasuNoticeWriteResult{count: r.code}
		}()
		if err := waitForPasuNoticeLock(wait, d.app.Pool, pid, "%FROM pasu_tasks WHERE id=%FOR UPDATE%", done); err != nil {
			return err
		}
		_, err := d.app.Settings.Set(wait, string(pasu.KanbanInbox), "false", admin)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.count != http.StatusForbidden {
			t.Fatalf("blocked native move did not honor switch-off: %d", got.count)
		}
	case <-wait.Done():
		t.Fatal(wait.Err())
	}
	if n := d.count(`SELECT count(*) FROM core.pasu_tasks WHERE id=$1 AND state='open' AND version=1`, task); n != 1 {
		t.Fatal("forbidden native move changed the canonical task")
	}
	d.staff.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+task, map[string]any{"version": 1, "state": "done"})
}

func TestPGPasuNoticeLifecycleStaysOutOfSubscribedModule(t *testing.T) {
	x := newExt(t)
	const watcher = "pasu-notice-watcher"
	x.trustKey("Synthetic Pasu watcher key", x.priv.Public().(ed25519.PublicKey))
	manifest := strings.Replace(watcherManifest(watcher, "  - scope: notifications:read\n"),
		"events:\n", "events:\n  - notification.*\n", 1)
	x.rt.Handle(watcher, &processorInbox{})
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install subscribed module: %s", problem)
	}
	x.approveOnTab(watcher)
	positive, _ := x.matter("Synthetic watcher control", "pasu-watcher@client.example", nil)
	task := str(t, x.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic private assignment", "assignee_id": x.attyID,
	}).json, "id")
	receipt := str(t, x.staff.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": task, "recipient_id": x.attyID, "request_key": "synthetic-private-watcher",
	}).json, "id")

	for focus, deletion := range map[string]string{
		task: domain.PasuTaskNoticeDeletionRecord, receipt: domain.PasuInboxNoticeDeletionRecord,
	} {
		var note string
		if err := x.app.Pool.QueryRow(`SELECT id FROM core.notifications
			WHERE user_id=$1 AND kind=$2 AND link LIKE $3`, x.attyID, domain.PasuTaskNoticeKind, "%"+focus+"%").Scan(&note); err != nil {
			t.Fatal(err)
		}
		x.atty.must(http.StatusOK, "POST", "/api/v1/notifications/"+note+"/read", nil)
		x.atty.must(http.StatusNoContent, "DELETE", "/api/v1/notifications/"+note, nil)
		if n := x.count(`SELECT count(*) FROM core.events WHERE record_id=$1
			AND ((record_type=$2 AND action IN ($3,$4)) OR (record_type=$5 AND action=$6))`,
			note, domain.PasuNoticeEventRecord, domain.PasuNoticeCreatedEvent, domain.PasuNoticeReadEvent, deletion, domain.PasuNoticeDeletedEvent); n != 3 {
			t.Fatalf("expected all three notice events, got %d", n)
		}
	}
	if _, err := x.app.Modules.Pump(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := x.count(`SELECT count(*) FROM core.module_deliveries d JOIN core.events e ON e.id=d.event_id
		WHERE d.module_id=$1 AND e.action='matter.created' AND e.record_id=$2`, watcher, positive); n != 1 {
		t.Fatalf("installed watcher did not receive its allowed control event: %d", n)
	}
	if n := x.count(`SELECT count(*) FROM core.module_deliveries d JOIN core.events e ON e.id=d.event_id
		WHERE d.module_id=$1 AND e.record_type IN ($2,$3,$4)`, watcher,
		domain.PasuNoticeEventRecord, domain.PasuTaskNoticeDeletionRecord, domain.PasuInboxNoticeDeletionRecord); n != 0 {
		t.Fatalf("subscribed module received private notice events: %d", n)
	}
}

func TestPGPasuLegacyFirmNoticeDefaultsAndExplicitOptOut(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const route = "/api/v1/settings/notifications.defaults"
	const legacy = `{"email":["trust_flag"],"email_locked":["trust_flag"],"in_app":["deadline_reminder"]}`
	const disabled = `{"email":["trust_flag"],"email_locked":["trust_flag"],"in_app":["deadline_reminder"],"pasu_in_app_disabled":true}`
	makeTask := func(title string) string {
		return str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
			"title": title, "assignee_id": d.attyID,
		}).json, "id")
	}
	d.admin.must(http.StatusOK, "PATCH", route, map[string]any{"value": legacy})
	original := makeTask("Synthetic legacy firm settings")
	list := func() string { return d.atty.must(http.StatusOK, "GET", "/api/v1/pasu/notices", nil).body }
	noticeCount := func(task string) int {
		var count int
		err := d.app.Pool.QueryRowContext(t.Context(), `SELECT count(*) FROM core.notifications
			WHERE user_id=$1 AND kind=$2 AND link LIKE $3`, d.attyID, domain.PasuTaskNoticeKind, "%"+task+"%").Scan(&count)
		if err != nil {
			t.Fatal(err)
		}
		return count
	}
	if noticeCount(original) != 1 {
		t.Fatal("legacy defaults silently prevented the new Pasu notice")
	}
	var originalNotice domain.ID
	if err := d.app.Pool.QueryRowContext(t.Context(), `SELECT id FROM core.notifications
		WHERE user_id=$1 AND kind=$2 AND link LIKE $3`, d.attyID, domain.PasuTaskNoticeKind, "%"+original+"%").Scan(&originalNotice); err != nil {
		t.Fatal(err)
	}
	d.admin.must(http.StatusOK, "PATCH", route, map[string]any{"value": disabled})
	quiet := makeTask("Synthetic explicit firm notice opt-out")
	if noticeCount(quiet) != 0 || !strings.Contains(list(), string(originalNotice)) {
		t.Fatal("explicit opt-out did not suppress future notices without erasing history")
	}
}

func TestPGPasuOrdinaryNoticeDoesNotInheritAccountantTrustAccess(t *testing.T) {
	f := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, contact := f.matter("Synthetic notice scope classification", "pasu-classify@client.example", nil)
	bearer := f.token(map[string]any{"name": "Synthetic notice provenance", "scopes": []string{"notifications:write", "matters:read"}})
	ordinary := []string{}
	for _, input := range []struct {
		kind   string
		sender *client
	}{{"synthetic.ordinary", f.admin}, {trust.NotifyTrustFlag, f.admin}, {trust.NotifyTrustFlag, bearer}} {
		r := input.sender.must(http.StatusCreated, "POST", "/api/v1/notifications", map[string]any{
			"user_id": f.attyID, "kind": input.kind, "title": "Synthetic ordinary notice " + input.kind, "link": "/", "matter_id": matter,
		})
		ids, ok := r.json["notification_ids"].([]any)
		if !ok || len(ids) != 1 {
			t.Fatalf("notice not stored: %s", r.body)
		}
		id := ids[0].(string)
		ordinary = append(ordinary, id)
		f.atty.must(http.StatusOK, "GET", "/api/v1/notifications/"+id, nil)
	}
	// Use the real trust writer to generate the same kind from a financial source.
	f.post(f.staff, matter, contact, "deposit", 100)
	f.post(f.atty, matter, contact, "withdrawal", 200)
	var financial string
	if err := f.app.Pool.QueryRow(`SELECT id FROM core.notifications
		WHERE user_id=$1 AND kind=$2 AND matter_id=$3 AND link LIKE '/trust/flags/%'`,
		f.attyID, trust.NotifyTrustFlag, matter).Scan(&financial); err != nil {
		t.Fatal(err)
	}
	native := []string{financial}
	for kind, link := range map[string]string{
		"payment_plan_attention":    "/billing/plans/" + matter,
		"invoice_autopay_attention": "/billing/invoices/" + matter,
	} {
		if err := f.app.planNotify(t.Context(), []domain.ID{domain.ID(f.attyID)}, kind, "Synthetic billing attention", link, domain.ID(matter)); err != nil {
			t.Fatal(err)
		}
		var id string
		if err := f.app.Pool.QueryRow(`SELECT id FROM core.notifications WHERE user_id=$1 AND kind=$2 AND matter_id=$3`,
			f.attyID, kind, matter).Scan(&id); err != nil {
			t.Fatal(err)
		}
		native = append(native, id)
	}
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/users/"+f.attyID, map[string]any{"roles": []string{"accountant"}})
	for _, id := range ordinary {
		f.atty.must(http.StatusNotFound, "GET", "/api/v1/notifications/"+id, nil)
		f.atty.must(http.StatusNotFound, "POST", "/api/v1/notifications/"+id+"/read", nil)
		f.atty.must(http.StatusNotFound, "DELETE", "/api/v1/notifications/"+id, nil)
	}
	for _, id := range native {
		f.atty.must(http.StatusOK, "GET", "/api/v1/notifications/"+id, nil)
	}
	f.atty.must(http.StatusNoContent, "POST", "/api/v1/notifications:read-all", nil)
	for _, id := range ordinary {
		if n := f.count(`SELECT count(*) FROM core.notifications WHERE id=$1 AND read_at=0`, id); n != 1 {
			t.Fatal("accountant bulk acknowledgement consumed an ordinary matter notice")
		}
	}
	for _, id := range native {
		if n := f.count(`SELECT count(*) FROM core.notifications WHERE id=$1 AND read_at<>0`, id); n != 1 {
			t.Fatal("accountant lost existing native financial notice authority")
		}
	}
}

func TestPGPasuClientNoticeExpiryUsesUTCDay(t *testing.T) {
	// Local evening still falls on the previous calendar date, exactly
	// when failing to normalize UTC would extend a client's old access.
	at := time.Date(2026, 12, 22, 0, 15, 0, 0, time.UTC).In(time.FixedZone("synthetic UTC-6", -6*60*60))
	f := newFin(t, func(c *Config) { c.NoBackground = true; c.Now = func() time.Time { return at } })
	matter, contact := f.matter("Synthetic UTC access window", "pasu-utc@client.example", nil)
	kit, user := testkit.EnrollUser(t, f.app.Identity, f.srv.URL, f.admin.kit(),
		"Synthetic UTC client", "pasu-utc@client.example", domain.ID(contact), domain.RoleClient)
	viewer := wrapClient(kit)
	res := f.admin.must(http.StatusCreated, "POST", "/api/v1/notifications", map[string]any{
		"user_id": user, "kind": "synthetic.utc", "title": "Synthetic UTC expiring notice", "link": "/", "matter_id": matter,
	})
	ids, ok := res.json["notification_ids"].([]any)
	if !ok || len(ids) != 1 {
		t.Fatalf("missing UTC notice: %s", res.body)
	}
	id := ids[0].(string)
	row, err := f.app.Store.Matter(t.Context(), domain.ID(matter))
	if err != nil {
		t.Fatal(err)
	}
	closeAt := func(daysAgo int) {
		t.Helper()
		row.Status, row.ClosedOn = "closed", at.UTC().AddDate(0, 0, -daysAgo).Format("2006-01-02")
		if err := f.app.Store.UpdateMatter(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	closeAt(domain.ClientAccessDaysAfterClose)
	viewer.must(http.StatusOK, "GET", "/api/v1/notifications/"+id, nil)
	closeAt(domain.ClientAccessDaysAfterClose + 1)
	viewer.must(http.StatusNotFound, "GET", "/api/v1/notifications/"+id, nil)
	viewer.must(http.StatusNotFound, "POST", "/api/v1/notifications/"+id+"/read", nil)
	viewer.must(http.StatusNotFound, "DELETE", "/api/v1/notifications/"+id, nil)
	viewer.must(http.StatusNoContent, "POST", "/api/v1/notifications:read-all", nil)
	if n := f.count(`SELECT count(*) FROM core.notifications WHERE id=$1 AND read_at=0`, id); n != 1 {
		t.Fatal("local-time boundary allowed an expired notice to change")
	}
}

func TestPGPasuBulkAcknowledgementUsesCurrentMatterScope(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	matter, contact := f.matter("Synthetic notice matter", "pasu-bulk-notice@client.example", nil)
	otherMatter, otherContact := f.matter("Synthetic different matter", "pasu-bulk-other@client.example", nil)
	kit, who := testkit.EnrollUser(t, f.app.Identity, f.srv.URL, f.admin.kit(),
		"Casey Notice", "pasu-bulk-notice@client.example", domain.ID(contact), domain.RoleClient)
	recipient := wrapClient(kit)
	send := func(title, matterID string) string {
		t.Helper()
		body := map[string]any{"user_id": who, "kind": "synthetic.legacy", "title": title, "link": "/"}
		if matterID != "" {
			body["matter_id"] = matterID
		}
		got := f.admin.must(http.StatusCreated, "POST", "/api/v1/notifications", body)
		ids, ok := got.json["notification_ids"].([]any)
		if !ok || len(ids) != 1 {
			t.Fatalf("notification not filed: %s", got.body)
		}
		return ids[0].(string)
	}
	protected := send("Synthetic matter notice", matter)
	ordinary := send("Synthetic firm notice", "")
	recipient.must(http.StatusOK, "GET", "/api/v1/notifications/"+protected, nil)
	switchContact := func(id string) {
		t.Helper()
		f.admin.must(http.StatusOK, "PATCH", "/api/v1/users/"+string(who), map[string]any{"linked_contact_id": id})
	}
	switchContact(otherContact)
	recipient.must(http.StatusNotFound, "GET", "/api/v1/notifications/"+protected, nil)
	recipient.must(http.StatusNotFound, "POST", "/api/v1/notifications/"+protected+"/read", nil)
	bulk := func(key string) {
		t.Helper()
		r := recipient.do("POST", "/api/v1/notifications:read-all", nil, "Idempotency-Key", key)
		if r.code != http.StatusNoContent || r.body != "" {
			t.Fatalf("bulk acknowledgement: %d %s", r.code, r.body)
		}
	}
	readAt := func(id string) int64 {
		t.Helper()
		var at int64
		if err := f.app.Pool.QueryRow(`SELECT read_at FROM core.notifications WHERE id=$1`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	const key = "synthetic-matter-scope"
	bulk(key)
	if readAt(protected) != 0 || readAt(ordinary) == 0 {
		t.Fatal("bulk acknowledgement did not match the caller's current visibility")
	}
	var receipt string
	if err := f.app.Pool.QueryRow(`SELECT response FROM core.core_idempotency
		WHERE operation=$1 AND idem_key=$2`, pasuReadAllOperation, key).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	var changed []pasuWriteReceipt
	if err := json.Unmarshal([]byte(receipt), &changed); err != nil || len(changed) != 1 || changed[0].ID != domain.ID(ordinary) {
		t.Fatalf("replay receipt did not name only the visible row: %v", err)
	}
	switchContact(contact)
	recipient.must(http.StatusOK, "GET", "/api/v1/notifications/"+protected, nil)
	bulk(key)
	if readAt(protected) != 0 {
		t.Fatal("restored access let a replay acknowledge a newly visible notice")
	}
	bulk("synthetic-matter-scope-fresh")
	if readAt(protected) == 0 {
		t.Fatal("a fresh acknowledgement could not read the now-visible notice")
	}

	// Give the two mutually exclusive contacts one unread notice each, then
	// hold a real relink in a transaction while the acknowledgement begins.
	first := send("Synthetic first contact only", matter)
	switchContact(otherContact)
	second := send("Synthetic second contact only", otherMatter)
	switchContact(contact)
	admin := testkit.Caller(t, f.app.Identity, f.admin.kit()).Principal
	viewer := testkit.Caller(t, f.app.Identity, recipient.kit()).Principal
	accounts, err := f.app.accounts()
	if err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	done := make(chan pasuNoticeWriteResult, 1)
	err = audit.WithTx(t.Context(), f.app.Pool, func(txCtx context.Context) error {
		var relinkPID int
		if err := audit.Tx(txCtx, f.app.Pool).QueryRowContext(txCtx, `SELECT pg_backend_pid()`).Scan(&relinkPID); err != nil {
			return err
		}
		next := domain.ID(otherContact)
		if _, err := accounts.UpdateUser(txCtx, admin, who, dashboard.UserInput{ContactID: &next}); err != nil {
			return err
		}
		go func() {
			n, err := f.app.Trust.MarkAllRead(wait, viewer)
			done <- pasuNoticeWriteResult{n, err}
		}()
		return waitForPasuNoticeLock(wait, f.app.Pool, relinkPID, "%FROM users WHERE id=%FOR SHARE%", done)
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.count != 1 {
			t.Fatalf("bulk after concurrent relink: %d, %v", got.count, got.err)
		}
	case <-wait.Done():
		t.Fatal(wait.Err())
	}
	if readAt(first) != 0 || readAt(second) == 0 {
		t.Fatal("bulk acknowledged a notice outside the committed linked contact")
	}

	// Practice stages party/status updates in memory before persistence. None
	// of these mounted notification reads or writes may see staged access.
	abort := errors.New("synthetic practice rollback")
	func() {
		pending, end := f.app.Store.Begin(t.Context())
		defer func() {
			if err := end(abort); !errors.Is(err, abort) {
				t.Fatal(err)
			}
		}()
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		err = f.app.Store.InsertParty(pending, domain.MatterParty{
			Meta: domain.Meta{ID: id}, MatterID: domain.ID(matter), ContactID: domain.ID(otherContact), Role: "client",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(f.app.Store.Parties(domain.ID(matter), domain.ID(otherContact))) == 0 {
			t.Fatal("fixture did not stage the party in practice memory")
		}
		recipient.must(http.StatusNotFound, "GET", "/api/v1/notifications/"+first, nil)
		recipient.must(http.StatusNotFound, "POST", "/api/v1/notifications/"+first+"/read", nil)
		recipient.must(http.StatusNotFound, "DELETE", "/api/v1/notifications/"+first, nil)
		bulk("synthetic-uncommitted-party")
		if readAt(first) != 0 {
			t.Fatal("uncommitted party granted a bulk acknowledgement")
		}
	}()
	f.admin.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{
		"matter_id": matter, "contact_id": otherContact, "role": "client", "primary": false,
	})
	recipient.must(http.StatusOK, "GET", "/api/v1/notifications/"+first, nil)
	row, err := f.app.Store.Matter(t.Context(), domain.ID(matter))
	if err != nil {
		t.Fatal(err)
	}
	row.Status, row.ClosedOn = "closed", "2000-01-01"
	if err := f.app.Store.UpdateMatter(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	func() {
		pending, end := f.app.Store.Begin(t.Context())
		defer func() {
			if err := end(abort); !errors.Is(err, abort) {
				t.Fatal(err)
			}
		}()
		row.Status, row.ClosedOn = "open", ""
		if err := f.app.Store.UpdateMatter(pending, row); err != nil {
			t.Fatal(err)
		}
		recipient.must(http.StatusNotFound, "GET", "/api/v1/notifications/"+first, nil)
		bulk("synthetic-uncommitted-reopen")
		if readAt(first) != 0 {
			t.Fatal("uncommitted reopening granted acknowledgement")
		}
	}()

	// Initially the client was a party but the matter was expired. Reopen
	// and remove that party together. Capturing facts from different epochs
	// could combine the old party with the newly open matter.
	reader, err := f.app.Store.NoticeMatterViews(t.Context(), viewer, false, f.app.now(), f.app.intSetting)
	if err != nil {
		t.Fatal(err)
	}
	pending, end := f.app.Store.Begin(t.Context())
	err = func() error {
		parties := f.app.Store.Parties(domain.ID(matter), domain.ID(otherContact))
		if len(parties) != 1 {
			return fmt.Errorf("expected one synthetic client party, got %d", len(parties))
		}
		party := parties[0]
		party.Role = "witness"
		if err := f.app.Store.UpdateParty(pending, party); err != nil {
			return err
		}
		open := row
		open.Status, open.ClosedOn = "open", ""
		return f.app.Store.UpdateMatter(pending, open)
	}()
	if err := end(err); err != nil {
		t.Fatal(err)
	}
	views, err := reader([]domain.ID{domain.ID(matter)})
	if err != nil || views[domain.ID(matter)].ClientMatter {
		t.Fatalf("notification combined permission facts that never coexisted: %v", err)
	}
	recipient.must(http.StatusNotFound, "GET", "/api/v1/notifications/"+first, nil)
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
	var nativeReplay string
	if err := d.app.Pool.QueryRow(`SELECT response FROM core.core_idempotency
		WHERE operation='createPasuTaskForm' AND idem_key=$1`, key).Scan(&nativeReplay); err != nil {
		t.Fatal(err)
	}
	var taskReceipt pasuWriteReceipt
	if err := json.Unmarshal([]byte(nativeReplay), &taskReceipt); err != nil || taskReceipt.ID != domain.ID(task) {
		t.Fatalf("native create replay does not identify its task for selective restore: %v", err)
	}
	sent := d.staff.must(http.StatusCreated, "POST", pasuInboxPath, map[string]any{
		"task_id": task, "recipient_id": owner, "request_key": "synthetic-notification-scope",
	})
	receipt := str(t, sent.json, "id")
	var noteID string
	if err := d.app.Pool.QueryRow("SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2", owner, "%"+receipt+"%").Scan(&noteID); err != nil {
		t.Fatal(err)
	}
	// Correlate the new record to the append-only audit, without exposing the
	// kind, private record identity, destination or recipient in its audit value.
	var count int
	var source, field, stored string
	if err := d.app.Pool.QueryRow(`SELECT count(*),min(source),min(field),min(new_value)
		FROM core.audit_log WHERE entity='notification' AND entity_id=$1 AND reason='notification.created'`,
		noteID).Scan(&count, &source, &field, &stored); err != nil || count != 1 ||
		source != string(domain.SourceSystem) || field != "created" || stored != "true" {
		t.Fatalf("missing or nonminimal transactional notification audit: %d %s %s %s %v", count, source, field, stored, err)
	}
	var taskNoteID string
	if err := d.app.Pool.QueryRow("SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2", owner, "%"+task+"%").Scan(&taskNoteID); err != nil {
		t.Fatal(err)
	}
	readOnly := d.token(map[string]any{"name": "Synthetic notifications only", "scopes": []string{"notifications:read", "notifications:write"}})
	taskRead := d.token(map[string]any{"name": "Synthetic task notice", "scopes": []string{"notifications:read", "pasu_tasks:read"}})
	inboxRead := d.token(map[string]any{"name": "Synthetic inbox notice", "scopes": []string{"notifications:read", "pasu_inbox:read"}})
	check := func(c *client, seesTask, seesReceipt bool) {
		t.Helper()
		got := c.must(http.StatusOK, "GET", "/api/v1/notifications?read=false", nil).body
		if strings.Contains(got, "/api/v1/pasu/notices/"+taskNoteID) != seesTask || strings.Contains(got, "/api/v1/pasu/notices/"+noteID) != seesReceipt {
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
	legacy := d.admin.must(http.StatusCreated, "POST", "/api/v1/notifications", map[string]any{
		"user_id": owner, "kind": "generic_notice", "title": "Synthetic legacy notice", "link": "/",
	})
	legacyIDs, ok := legacy.json["notification_ids"].([]any)
	if !ok || len(legacyIDs) != 1 {
		t.Fatal("legacy notification creation did not return one ID")
	}
	legacyID, ok := legacyIDs[0].(string)
	if !ok {
		t.Fatal("legacy notification ID was not a string")
	}
	// Simulate a generic historical row that predates reservation of the kind.
	if _, err := d.app.Pool.Exec("UPDATE core.notifications SET kind=$1 WHERE id=$2", domain.PasuTaskNoticeKind, legacyID); err != nil {
		t.Fatal(err)
	}
	readOnly.must(http.StatusOK, "GET", "/api/v1/notifications/"+legacyID, nil)
	readOnly.must(http.StatusOK, "POST", "/api/v1/notifications/"+legacyID+"/read", nil)
	readOnly.must(http.StatusNoContent, "DELETE", "/api/v1/notifications/"+legacyID, nil)
	readOnly.must(http.StatusNoContent, "POST", "/api/v1/notifications:read-all", nil)
	check(d.admin, true, true)
	inboxEventReader := d.token(map[string]any{"name": "Synthetic inbox event access",
		"scopes": []string{"events:read", "notifications:read", "pasu_inbox:read"}})
	eventsNoDomain := d.token(map[string]any{"name": "Synthetic events without Pasu access",
		"scopes": []string{"events:read", "notifications:read"}})
	eventsNoNotice := d.token(map[string]any{"name": "Synthetic events without notification access",
		"scopes": []string{"events:read", "pasu_inbox:read"}})
	eventCount := func(c *client, id, action string) int {
		t.Helper()
		found := 0
		for _, ev := range items(t, c.must(http.StatusOK, "GET", "/api/v1/events", nil)) {
			if ev["record_id"] == id && ev["action"] == action && ev["record_type"] == domain.PasuNoticeEventRecord {
				found++
				if ev["matter_id"] != nil && ev["matter_id"] != "" {
					t.Fatal("private notification event names a matter")
				}
			}
		}
		return found
	}
	if eventCount(inboxEventReader, noteID, domain.PasuNoticeCreatedEvent) != 1 ||
		eventCount(eventsNoDomain, noteID, domain.PasuNoticeCreatedEvent) != 0 ||
		eventCount(eventsNoNotice, noteID, domain.PasuNoticeCreatedEvent) != 0 ||
		eventCount(d.staff, noteID, domain.PasuNoticeCreatedEvent) != 0 {
		t.Fatal("creation event did not follow the private notification's live owner and scopes")
	}
	d.admin.must(http.StatusOK, "POST", "/api/v1/notifications/"+noteID+"/read", nil)
	d.admin.must(http.StatusOK, "POST", "/api/v1/notifications/"+noteID+"/read", nil)
	markAll := func(key string) {
		t.Helper()
		if got := d.admin.do("POST", "/api/v1/notifications:read-all", nil, "Idempotency-Key", key); got.code != http.StatusNoContent || got.body != "" {
			t.Fatalf("keyed bulk read did not return an empty 204: %d %s", got.code, got.body)
		}
	}
	const bulkKey = "synthetic-original-notification-snapshot"
	markAll(bulkKey)
	var bulkReplay string
	if err := d.app.Pool.QueryRow(`SELECT response FROM core.core_idempotency
		WHERE operation=$1 AND idem_key=$2`, pasuReadAllOperation, bulkKey).Scan(&bulkReplay); err != nil {
		t.Fatal(err)
	}
	var changed []pasuWriteReceipt
	if err := json.Unmarshal([]byte(bulkReplay), &changed); err != nil || len(changed) != 1 || changed[0].ID != domain.ID(taskNoteID) {
		t.Fatalf("bulk read replay does not identify exactly its changed rows for selective restore: %v", err)
	}
	check(d.admin, false, false)
	intervening := str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic notice after bulk acknowledgement", "assignee_id": owner,
	}).json, "id")
	replayMCP := mcpCall(d.admin, toolName(t, "POST", "/api/v1/notifications:read-all"),
		map[string]any{"idempotency_key": bulkKey})
	if replayMCP.json["result"] == nil || strings.Contains(replayMCP.body, `"isError":true`) {
		t.Fatalf("MCP did not replay the same bulk acknowledgement: %s", replayMCP.body)
	}
	markAll(bulkKey)
	unread := d.admin.must(http.StatusOK, "GET", "/api/v1/notifications?read=false", nil)
	unreadRows := items(t, unread)
	var interveningID string
	if err := d.app.Pool.QueryRow("SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2", owner, "%"+intervening+"%").Scan(&interveningID); err != nil {
		t.Fatal(err)
	}
	if len(unreadRows) != 1 || !strings.Contains(unread.body, "/api/v1/pasu/notices/"+interveningID) {
		t.Fatal("retry of older acknowledgement read a newly arrived notice")
	}
	interveningNotice := str(t, unreadRows[0], "id")
	if eventCount(d.admin, interveningNotice, domain.PasuNoticeReadEvent) != 0 {
		t.Fatal("retry emitted a new acknowledgement")
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.idempotency_retention_hours", map[string]any{"value": 1})
	pastRetention := domain.UnixMicroUTC(time.Now().UTC().Add(-2 * time.Hour))
	if _, err := d.app.Pool.Exec(`UPDATE core.core_idempotency SET created_at=$1
		WHERE operation=$2 AND idem_key=$3`, pastRetention, pasuReadAllOperation, bulkKey); err != nil {
		t.Fatal(err)
	}
	markAll(bulkKey)
	if eventCount(d.admin, interveningNotice, domain.PasuNoticeReadEvent) != 1 {
		t.Fatal("expired key did not accept the current unread snapshot")
	}
	if err := d.app.Pool.QueryRow(`SELECT response FROM core.core_idempotency
		WHERE operation=$1 AND idem_key=$2`, pasuReadAllOperation, bulkKey).Scan(&bulkReplay); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(bulkReplay), &changed); err != nil || len(changed) != 1 || changed[0].ID != domain.ID(interveningNotice) {
		t.Fatalf("expired key was not replaced with the newly changed row: %v", err)
	}
	for _, id := range []string{noteID, taskNoteID} {
		if eventCount(d.admin, id, domain.PasuNoticeReadEvent) != 1 || eventCount(d.staff, id, domain.PasuNoticeReadEvent) != 0 {
			t.Fatal("single or bulk acknowledgement emitted the wrong number of visible private read events")
		}
		var reads int
		if err := d.app.Pool.QueryRow(`SELECT count(*) FROM core.audit_log
			WHERE entity='notification' AND entity_id=$1 AND reason='notification.read'
			AND actor_id=$2 AND field='read' AND new_value='true'`, id, owner).Scan(&reads); err != nil || reads != 1 {
			t.Fatalf("single or bulk notification audit did not attribute exactly one change: %d %v", reads, err)
		}
	}

	// Closed tasks stay inspectable, but a historical receipt cannot be accepted or delegated.
	d.staff.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+task, map[string]any{"version": 1, "state": "done"})
	page := d.admin.must(http.StatusOK, "GET", "/pasu?view=inbox&live=1&focus_receipt="+receipt, nil).body
	if !strings.Contains(page, "Task closed") || strings.Contains(page, "/pasu/actions/accept") ||
		strings.Contains(page, "/pasu/actions/delegate") {
		t.Fatal("closed receipt still offered an unavailable action")
	}
	d.admin.must(http.StatusNoContent, "DELETE", "/api/v1/notifications/"+noteID, nil)
	d.admin.must(http.StatusNotFound, "DELETE", "/api/v1/notifications/"+noteID, nil)
	d.admin.must(http.StatusNotFound, "GET", "/api/v1/notifications/"+noteID, nil)
	taskEvents := d.token(map[string]any{"name": "Synthetic task event access",
		"scopes": []string{"events:read", "notifications:read", "pasu_tasks:read"}})
	canSeeDeletion := func(c *client) bool {
		t.Helper()
		rows := items(t, c.must(http.StatusOK, "GET", "/api/v1/events", nil))
		for _, ev := range rows {
			if ev["record_id"] == noteID && ev["record_type"] == domain.PasuInboxNoticeDeletionRecord &&
				ev["action"] == domain.PasuNoticeDeletedEvent {
				if ev["summary"] != "Notification dismissed" || ev["actor_id"] != owner ||
					(ev["matter_id"] != nil && ev["matter_id"] != "") {
					t.Fatal("deletion event exposed more than safe lifecycle metadata")
				}
				return true
			}
		}
		return false
	}
	if !canSeeDeletion(inboxEventReader) || canSeeDeletion(eventsNoDomain) ||
		canSeeDeletion(eventsNoNotice) || canSeeDeletion(taskEvents) || canSeeDeletion(d.staff) {
		t.Fatal("deletion event did not preserve its actual recipient and scope class")
	}
	if eventCount(d.admin, noteID, domain.PasuNoticeCreatedEvent) != 0 {
		t.Fatal("a deleted notice's active creation event still bypassed current ownership")
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": false})
	for _, n := range items(t, d.admin.must(http.StatusOK, "GET", "/api/v1/notifications", nil)) {
		if n["kind"] == domain.PasuTaskNoticeKind {
			t.Fatal("feature-off still listed a retained Pasu notice")
		}
	}
	if canSeeDeletion(inboxEventReader) || eventCount(d.admin, interveningNotice, domain.PasuNoticeReadEvent) != 0 {
		t.Fatal("feature-off did not isolate retained Pasu lifecycle events")
	}
	d.admin.must(http.StatusForbidden, "GET", "/pasu?view=inbox", nil)
	d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+task, nil)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(pasu.KanbanInbox), map[string]any{"value": true})
	peer := d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
		"title": "Synthetic revoked role notice", "assignee_id": d.attyID,
	})
	assigned := str(t, peer.json, "id")
	inbox := func() resp { return d.atty.do("GET", "/api/v1/notifications", nil) }
	var assignedNotice string
	if err := d.app.Pool.QueryRow(`SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2`,
		d.attyID, "%"+assigned+"%").Scan(&assignedNotice); err != nil {
		t.Fatal(err)
	}
	if got := inbox(); got.code != http.StatusOK || !strings.Contains(got.body, assignedNotice) {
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
	boardURL := "/pasu?view=my&member=" + d.attyID
	board := d.admin.must(http.StatusOK, "GET", boardURL, nil).body
	if !strings.Contains(board, "retained board") || !strings.Contains(board, `data-task-id="`+assigned+`"`) ||
		strings.Contains(board, "/pasu/actions/assign") {
		t.Fatal("admin could not inspect the retained board without assuming the assignee's powers")
	}
	d.staff.must(http.StatusForbidden, "GET", boardURL, nil)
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
		strings.Contains(got.body, assignedNotice) {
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

func TestPGPasuHistoricalMatterFiltersCannotFileNewTasksAcrossInterfaces(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	closed, _ := d.matter("Synthetic closed task matter", "", nil)
	archived, _ := d.matter("Synthetic archived task matter", "", nil)
	const fixtureMailbox = "pasu-nogo@example.test"
	const fixtureName = "Pasu Synthetic Conflict"
	noGo, _ := d.matter(fixtureName, fixtureMailbox, nil)
	active, _ := d.matter("Synthetic pickable matter", "", nil)

	original := map[string]string{}
	for _, id := range []string{closed, archived, noGo} {
		r := d.atty.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Synthetic historical task", "matter_id": id})
		original[id] = str(t, r.json, "id")
	}
	d.atty.must(http.StatusOK, "POST", "/api/v1/matters/"+closed+"/close", map[string]any{
		"reason": "Synthetic completed matter", "acknowledge": true,
	})
	d.atty.must(http.StatusOK, "POST", "/api/v1/matters/"+archived+"/archive", nil)
	ctx := context.Background()
	p := domain.Principal{UserID: domain.ID(d.attyID), Roles: []domain.Role{domain.RoleAttorney}, Source: domain.SourceUI}
	if _, err := d.app.Practice.CreateConflict(ctx, p, practice.ConflictInput{Name: fixtureName, Reason: "Synthetic fixture", Scope: "matter"}); err != nil {
		t.Fatal(err)
	}
	run, err := d.app.Practice.RunConflictCheck(ctx, p, domain.ID(noGo), fixtureName)
	if err != nil || len(run.Hits) == 0 {
		t.Fatalf("could not seed synthetic No-Go matter: %v", err)
	}
	decision := d.atty.must(http.StatusOK, "POST", "/api/v1/conflict-checks/"+string(run.ID)+"/decisions", map[string]any{
		"hit_id": run.Hits[0].ID, "decision": "no_go", "reason": "Synthetic no-go",
	})
	noGoResult, ok := decision.json["no_go"].(map[string]any)
	if !ok || noGoResult["success"] != true ||
		d.atty.must(http.StatusOK, "GET", "/api/v1/matters/"+noGo, nil).json["status"] != practice.StatusConflictNoGo ||
		len(d.smtp.to(fixtureMailbox)) != 1 {
		t.Fatal("synthetic No-Go transition or loopback-only mail setup did not succeed")
	}

	choices := regexp.MustCompile(`(?s)<select id="pasu-new-matter" name="task_matter_id">(.*?)</select>`)
	for _, id := range []string{closed, archived, noGo, active} {
		page := d.atty.must(http.StatusOK, "GET", "/pasu?view=firm&matter_id="+id, nil).body
		newChoices := choices.FindString(page)
		if newChoices == "" || strings.Contains(newChoices, id) != (id == active) {
			t.Fatal("creation picker did not use the shared pickable-matter policy")
		}
		key, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		form := url.Values{"view": {"firm"}, "title": {"Synthetic native create"}, "task_matter_id": {id}, "idempotency_key": {string(key)}}
		if id == active {
			d.atty.must(http.StatusSeeOther, "POST", "/pasu/actions/create", form)
			continue
		}
		if !strings.Contains(page, `data-task-id="`+original[id]+`"`) {
			t.Fatal("filtering a historical matter lost its existing task")
		}
		d.atty.must(http.StatusBadRequest, "POST", "/pasu/actions/create", form)
		draft := map[string]any{"title": "Synthetic stale matter creation", "matter_id": id}
		d.atty.must(http.StatusBadRequest, "POST", pasuTaskPath, draft)
		refusal := mcpCall(d.atty, toolName(t, "POST", pasuTaskPath), map[string]any{"body": draft})
		if !strings.Contains(refusal.body, `"isError":true`) || !strings.Contains(refusal.body, "matter_id") {
			t.Fatal("MCP did not enforce the same new-task matter policy")
		}
		rows := items(t, d.atty.must(http.StatusOK, "GET", pasuTaskPath+"?matter_id="+id, nil))
		if len(rows) != 1 || rows[0]["id"] != original[id] {
			t.Fatalf("native refusal lost or added a historical task: %v", rows)
		}
	}
}

func TestPGPasuNotificationVisibleCursorSkipsHiddenBatches(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	newTask := func(owner, title string) string {
		return str(t, d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{
			"title": title, "assignee_id": owner,
		}).json, "id")
	}
	old := newTask(d.attyID, "Synthetic older authorized task")
	time.Sleep(2 * time.Millisecond)
	recent := newTask(d.attyID, "Synthetic newer authorized task")
	other := newTask(d.staffID, "Synthetic no longer yours")
	time.Sleep(2 * time.Millisecond)
	// These are historical rows for the reader, but their task is no longer
	// assigned to that reader. Seed enough raw rows to cross a keyset batch.
	for index := range domain.APIPageSizeDefault + 5 {
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		if err := audit.WithTx(context.Background(), d.app.Pool, func(ctx context.Context) error {
			_, err := audit.Conn(ctx, d.app.Pool).ExecContext(ctx, `INSERT INTO core.notifications
				(id,created_at,updated_at,created_by,user_id,kind,title,link,read_at)
				VALUES ($1,$2,$2,$3,$4,$5,'Synthetic hidden target',$6,0)`,
				id, domain.UnixMicroUTC(d.app.now()), domain.SystemUserID, d.attyID,
				domain.PasuTaskNoticeKind, "/pasu?focus_task="+other+"&view=my")
			if err != nil {
				return err
			}
			if index != 0 {
				return d.app.Trust.RecordPasuNotificationCreated(ctx, id)
			}
			// One restored row is missing optional history and must still
			// pass native visibility checks rather than become generic.
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/api.max_page_size", map[string]any{"value": 1})
	first := d.atty.must(http.StatusOK, "GET", "/api/v1/notifications?read=false", nil)
	firstRows := items(t, first)
	noteFor := func(task string) string {
		t.Helper()
		var id string
		if err := d.app.Pool.QueryRow("SELECT id FROM core.notifications WHERE user_id=$1 AND link LIKE $2",
			d.attyID, "%"+task+"%").Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if len(firstRows) != 1 || firstRows[0]["id"] != noteFor(recent) || strings.Contains(first.body, "Synthetic hidden target") {
		t.Fatal("hidden keyset rows displaced the first authorized notice")
	}
	cursor := str(t, first.json, "page", "next_cursor")
	second := d.atty.must(http.StatusOK, "GET", "/api/v1/notifications?read=false&cursor="+url.QueryEscape(cursor), nil)
	secondRows := items(t, second)
	if len(secondRows) != 1 || secondRows[0]["id"] != noteFor(old) || strings.Contains(second.body, "Synthetic hidden target") {
		t.Fatal("visible cursor failed to find the older authorized notice")
	}
	d.staff.must(http.StatusNotFound, "GET", "/api/v1/notifications/"+str(t, secondRows[0], "id"), nil)
}

func TestPGPasuKeyedNoticeAcknowledgementIsBoundedBeforeWrite(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	const title = "Synthetic keyed receipt bound"
	if err := audit.WithTx(ctx, d.app.Pool, func(ctx context.Context) error {
		for range domain.APIMaxPageSize + 1 {
			id, err := domain.NewID()
			if err != nil {
				return err
			}
			_, err = audit.Conn(ctx, d.app.Pool).ExecContext(ctx, `INSERT INTO core.notifications
				(id,created_at,updated_at,created_by,user_id,kind,title,link,read_at)
				VALUES ($1,$2,$2,$3,$4,'generic_notice',$5,'/',0)`,
				id, domain.UnixMicroUTC(d.app.now()), domain.SystemUserID, d.attyID, title)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := d.atty.do("POST", "/api/v1/notifications:read-all", nil, "Idempotency-Key", "synthetic-keyed-bound"); got.code != http.StatusNoContent {
		t.Fatalf("large keyed request: %d %s", got.code, got.body)
	}
	assertUnread := func(want int) {
		t.Helper()
		var got int
		if err := d.app.Pool.QueryRow(`SELECT count(*) FROM core.notifications
			WHERE user_id=$1 AND title=$2 AND read_at=0`, d.attyID, title).Scan(&got); err != nil || got != want {
			t.Fatalf("unread count %d, want %d: %v", got, want, err)
		}
	}
	assertUnread(0)
	var rawReceipt string
	if err := d.app.Pool.QueryRow(`SELECT response FROM core.core_idempotency
		WHERE operation=$1 AND idem_key=$2`, pasuReadAllOperation, "synthetic-keyed-bound").Scan(&rawReceipt); err != nil {
		t.Fatal(err)
	}
	var summary pasuReadAllReceipt
	if err := json.Unmarshal([]byte(rawReceipt), &summary); err != nil || summary.Count != domain.APIMaxPageSize+1 || summary.Digest == "" {
		t.Fatalf("large keyed mark-all receipt was not bounded summary: %q (%v)", rawReceipt, err)
	}
	// A subsequent unread notice must remain unread when the same key replays,
	// while the stored receipt stays compact regardless of bulk size.
	extraID, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.app.Pool.Exec(`INSERT INTO core.notifications
		(id,created_at,updated_at,created_by,user_id,kind,title,link,read_at)
		VALUES ($1,$2,$2,$3,$4,'generic_notice',$5,'/',0)`,
		extraID, domain.UnixMicroUTC(d.app.now()), domain.SystemUserID, d.attyID, title); err != nil {
		t.Fatal(err)
	}
	if got := d.atty.do("POST", "/api/v1/notifications:read-all", nil, "Idempotency-Key", "synthetic-keyed-bound"); got.code != http.StatusNoContent {
		t.Fatalf("replayed keyed request: %d %s", got.code, got.body)
	}
	assertUnread(1)
	d.atty.must(http.StatusNoContent, "POST", "/api/v1/notifications:read-all", nil)
	assertUnread(0)
}
