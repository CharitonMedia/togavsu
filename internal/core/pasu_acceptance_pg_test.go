package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// pasu_acceptance_pg_test.go is the PASU-09 integrated acceptance suite across
// PASU-01 through PASU-08 on one running core using strictly synthetic data.

func TestPGPasu09AllSwitchCombinationsAndNavigation(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"pasu-matrix-model","efforts":["low"]}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"model":"pasu-matrix-model","choices":[{"message":{"content":"synthetic matrix reply"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	now := d.app.now().UTC()
	conn := pasuConnectionView{
		ID:            "pasu-matrix-conn",
		Revision:      1,
		Provider:      inference.Local,
		EndpointID:    "pasu-matrix-endpoint",
		BaseURL:       server.URL + "/v1",
		AccountID:     "pasu-matrix-account",
		Mode:          "local",
		Enabled:       true,
		HasCredential: false,
	}
	chatRoute := inference.Key{ConnectionID: conn.ID, ConnectionRevision: 1, Model: "pasu-matrix-model", Operation: inference.Chat}
	botRoute := inference.Key{ConnectionID: conn.ID, ConnectionRevision: 1, Model: "pasu-matrix-model", Operation: inference.BotStage}
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{
		"expected_revision": 1,
		"revision":          2,
		"connections":       []pasuConnectionView{conn},
		"approvals": []inference.Approval{
			{Revision: 1, Route: chatRoute, Approved: true, AllowGeneral: true, AllowProtected: true},
			{
				Revision:       1,
				Route:          botRoute,
				Approved:       true,
				AllowGeneral:   true,
				AllowProtected: true,
				Evidence: &inference.Evidence{
					Route:       botRoute,
					EndpointID:  conn.EndpointID,
					AccountID:   conn.AccountID,
					Revision:    1,
					ReferenceID: "matrix-ref",
					EffectiveAt: now.Add(-time.Hour),
					ExpiresAt:   now.Add(24 * time.Hour),
					Conditions:  inference.Conditions{PrivateProcessing: true, Training: "unknown", Retention: "unknown"},
				},
			},
		},
	})

	// Seed real synthetic records in every Pasu surface while all three switches are enabled.
	matter, _ := d.matter("Synthetic PASU-09 switch matrix matter", "", nil)
	taskResp := d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Matrix canonical task", "matter_id": matter, "assignee_id": d.staffID}).json
	taskID := str(t, taskResp, "id")

	convResp := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{"matter_id": matter}).json
	convID := str(t, convResp, "id")

	staffBots := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)
	if len(staffBots) != 1 {
		t.Fatalf("expected 1 default personal bot, got %v", staffBots)
	}
	botID := str(t, staffBots[0].(map[string]any), "id")

	plan := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"matter_id": matter,
		"objective": "Summarize the synthetic switch matrix record.",
		"title":     "Matrix plan",
		"stages": []map[string]any{
			{"kind": "draft", "title": "Matrix draft", "instructions": "Draft a synthetic summary.", "output_name": "matrix.md"},
		},
	}).json
	planID := str(t, plan, "id")
	decided := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/plans/"+planID+"/decision", map[string]any{"version": num(t, plan, "version"), "decision": "accept"}).json
	run := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans/"+planID+"/runs", map[string]any{}).json
	runID := str(t, run, "id")
	stageID := str(t, decided["stages"].([]any)[0].(map[string]any), "id")

	surfaces := []pasu.Surface{pasu.KanbanInbox, pasu.Bots, pasu.Chat}
	for mask := 0; mask < 8; mask++ {
		boardOn := mask&1 != 0
		botsOn := mask&2 != 0
		chatOn := mask&4 != 0
		for i, key := range surfaces {
			d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+string(key), map[string]any{"value": mask&(1<<i) != 0})
		}

		// Navigation shows Pasu near the top (before Matters) iff any switch is enabled, never to accountant.
		nav := d.staff.must(http.StatusOK, "GET", "/api/v1/nav/context", nil).body
		if strings.Contains(nav, `"id":"pasu"`) != (mask != 0) {
			t.Fatalf("mask %03b: nav pasu visibility mismatch: %s", mask, nav)
		}
		if mask != 0 && strings.Index(nav, `"id":"pasu"`) > strings.Index(nav, `"id":"matters"`) {
			t.Fatalf("mask %03b: pasu link is not near top ahead of matters: %s", mask, nav)
		}
		if strings.Contains(d.acct.must(http.StatusOK, "GET", "/api/v1/nav/context", nil).body, `"id":"pasu"`) {
			t.Fatalf("mask %03b: accountant received pasu nav link", mask)
		}

		// /pasu shell and per-tab views strictly follow the 3-bit mask.
		if mask == 0 {
			d.staff.must(http.StatusForbidden, "GET", "/pasu", nil)
		} else {
			page := d.staff.must(http.StatusOK, "GET", "/pasu", nil).body
			for _, tab := range []struct {
				view string
				on   bool
			}{
				{"my", boardOn},
				{"firm", boardOn},
				{"inbox", boardOn},
				{"bots", botsOn},
				{"chat", chatOn},
			} {
				if strings.Contains(page, `href="/pasu?view=`+tab.view+`"`) != tab.on {
					t.Fatalf("mask %03b: tab %s link mismatch", mask, tab.view)
				}
				wantCode := http.StatusForbidden
				if tab.on {
					wantCode = http.StatusOK
				}
				d.staff.must(wantCode, "GET", "/pasu?view="+tab.view, nil)
			}
		}

		// Surface API guards fail closed when disabled and work independently when enabled.
		if boardOn {
			d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+taskID, nil)
		} else {
			d.staff.must(http.StatusForbidden, "POST", "/pasu/actions/create", url.Values{"view": {"firm"}, "title": {"Disabled board create"}})
			d.staff.must(http.StatusForbidden, "POST", pasuInboxPath, map[string]any{"task_id": taskID, "recipient_id": d.attyID, "request_key": fmt.Sprintf("off-board-%d", mask)})
			// Existing canonical task remains readable even while board/inbox writes are turned off.
			d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+taskID, nil)
		}

		if botsOn {
			d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil)
			d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runtime", nil)
			d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+runID+"/stages/"+stageID+"/orientation", nil)
		} else {
			d.staff.must(http.StatusForbidden, "GET", "/api/v1/pasu/bots", nil)
			d.staff.must(http.StatusForbidden, "GET", "/api/v1/pasu/bots/runtime", nil)
			d.staff.must(http.StatusForbidden, "GET", "/api/v1/pasu/bots/icm?namespace=user", nil)
			d.staff.must(http.StatusForbidden, "GET", "/api/v1/pasu/assistant/runs/"+runID+"/stages/"+stageID+"/orientation", nil)
			// Saved assistant plans remain readable even when bot execution is switched off.
			d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans/"+planID, nil)
		}

		if chatOn {
			d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations", nil)
			d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations/"+convID, nil)
		} else {
			d.staff.must(http.StatusForbidden, "GET", "/api/v1/pasu/chat/conversations", nil)
			d.staff.must(http.StatusForbidden, "GET", "/api/v1/pasu/chat/models", nil)
		}
	}

	// After cycling all 8 masks and restarting core with all switches ON, every seeded record survives intact.
	d.restart()
	if got := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+taskID, nil).json; str(t, got, "id") != taskID {
		t.Fatalf("canonical task missing after switch cycling + restart: %v", got)
	}
	if got := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations/"+convID, nil).json; str(t, got, "id") != convID {
		t.Fatalf("chat conversation missing after switch cycling + restart: %v", got)
	}
	if got := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+botID, nil).json; str(t, got, "id") != botID {
		t.Fatalf("bot identity missing after switch cycling + restart: %v", got)
	}
	if got := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/plans/"+planID, nil).json; str(t, got, "id") != planID {
		t.Fatalf("assistant plan missing after switch cycling + restart: %v", got)
	}
}

func TestPGPasu09TwoUserLayoutIndependenceAndSharedCanonicalTasks(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic Acceptance Peer", "accept-peer@firm.example", domain.RoleStaff)
	matter, _ := d.matter("Synthetic PASU-09 shared task matter", "", nil)

	// Create two canonical tasks with different priorities so saved layout filters visibly diverge per user.
	highTask := d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Urgent filing checklist", "matter_id": matter, "assignee_id": d.staffID, "priority": "high"}).json
	highID := str(t, highTask, "id")
	lowTask := d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Routine archive follow-up", "matter_id": matter, "assignee_id": string(peerID), "priority": "low"}).json
	lowID := str(t, lowTask, "id")

	const (
		layoutPath = "/api/v1/me/layout?page=pasu"
		setupsPath = "/api/v1/me/layouts?page=pasu"
		firmView   = "/pasu?view=firm"
	)
	readLayout := func(c *client) []dashboard.LayoutWidget {
		t.Helper()
		var l dashboard.Layout
		raw := c.must(http.StatusOK, "GET", layoutPath, nil).body
		if err := json.Unmarshal([]byte(raw), &l); err != nil || l.Page != "pasu" || len(l.Widgets) == 0 {
			t.Fatalf("invalid pasu layout: %v %s", err, raw)
		}
		return l.Widgets
	}

	// Staff A configures a low-priority-filtered layout and saves a private preset.
	boardForm(t, d.staff, "preferences", "firm", url.Values{
		"panel":              {"firm-board"},
		"width":              {"5"},
		"height":             {"3"},
		"default_columns":    {"done,open,waived"},
		"default_label_open": {"Staff A Triage"},
		"default_priority":   {"low"},
	})
	staffLayout := readLayout(d.staff)
	staffPreset := d.staff.must(http.StatusCreated, "POST", setupsPath, map[string]any{"name": "Staff A Compact", "widgets": staffLayout}).json
	staffPresetID := str(t, staffPreset, "id")

	// Staff B configures an independent high-priority-filtered layout and saves a separate preset.
	boardForm(t, peer, "preferences", "firm", url.Values{
		"panel":              {"firm-board"},
		"width":              {"7"},
		"height":             {"4"},
		"default_columns":    {"open,waived,done"},
		"default_label_open": {"Peer B Urgent"},
		"default_priority":   {"high"},
	})
	peerLayout := readLayout(peer)
	if reflect.DeepEqual(staffLayout, peerLayout) {
		t.Fatal("two users ended up with identical layouts despite independent preferences")
	}

	// Staff B cannot apply Staff A's private preset, and Staff A's layout stays untouched.
	peer.must(http.StatusNotFound, "POST", "/api/v1/me/layouts/"+staffPresetID+"/apply?page=pasu", nil)
	if !reflect.DeepEqual(readLayout(d.staff), staffLayout) {
		t.Fatal("peer layout action altered staff A layout")
	}

	// Each user's /pasu?view=firm respects only their own saved filters and labels.
	staffPage := d.staff.must(http.StatusOK, "GET", firmView, nil).body
	if strings.Contains(staffPage, `data-task-id="`+highID+`"`) || !strings.Contains(staffPage, `data-task-id="`+lowID+`"`) || !strings.Contains(staffPage, "Staff A Triage") {
		t.Fatalf("staff A board did not reflect own layout preferences")
	}
	peerPage := peer.must(http.StatusOK, "GET", firmView, nil).body
	if !strings.Contains(peerPage, `data-task-id="`+highID+`"`) || strings.Contains(peerPage, `data-task-id="`+lowID+`"`) || !strings.Contains(peerPage, "Peer B Urgent") {
		t.Fatalf("peer B board did not reflect own layout preferences")
	}

	// Both users hand off, accept, comment on, and complete the exact same canonical task without duplicating rows.
	boardForm(t, d.staff, "send", "my", url.Values{"task_id": {highID}, "recipient_id": {string(peerID)}, "request_key": {"accept-handoff-1"}})
	// Replay of the same handoff key stays idempotent.
	boardForm(t, d.staff, "send", "my", url.Values{"task_id": {highID}, "recipient_id": {string(peerID)}, "request_key": {"accept-handoff-1"}})
	inbox := items(t, peer.must(http.StatusOK, "GET", pasuInboxPath, nil))
	if len(inbox) != 1 || str(t, inbox[0], "task_id") != highID {
		t.Fatalf("expected exactly one canonical handoff receipt, got %v", inbox)
	}
	receiptID := str(t, inbox[0], "id")
	boardForm(t, peer, "accept", "inbox", url.Values{"inbox_id": {receiptID}, "version": {"1"}})

	// Stale move by Staff A conflicts (409); current move by Peer B succeeds on the single canonical row.
	if stale := d.staff.do("PATCH", pasuTaskPath+"/"+highID, map[string]any{"version": 1, "state": "done"}); stale.code != http.StatusConflict {
		t.Fatalf("stale concurrent task edit did not conflict: %d %s", stale.code, stale.body)
	}
	peer.must(http.StatusOK, "PATCH", pasuTaskPath+"/"+highID, map[string]any{"version": 2, "state": "done"})
	d.staff.must(http.StatusCreated, "POST", pasuTaskPath+"/"+highID+"/comments", map[string]any{"body": "Verified completion on canonical task."})

	if n := d.count(`SELECT count(*) FROM pasu_tasks WHERE id=$1`, highID); n != 1 {
		t.Fatalf("expected exactly 1 canonical task row, got %d", n)
	}

	// Layouts and canonical task state both survive a core restart cleanly.
	d.restart()
	if !reflect.DeepEqual(readLayout(d.staff), staffLayout) || !reflect.DeepEqual(readLayout(peer), peerLayout) {
		t.Fatal("independent user layouts did not persist across restart")
	}
	finalTask := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+highID, nil).json
	if finalTask["assignee_id"] != string(peerID) || finalTask["state"] != "done" || num(t, finalTask, "version") != 3 {
		t.Fatalf("unexpected canonical task after shared edits + restart: %v", finalTask)
	}
}

func TestPGPasu09IntegratedBotScalePermissionsAndNegativeSecurity(t *testing.T) {
	var (
		blockFirst   atomic.Bool
		elevateNext  atomic.Bool
		firstEntered = make(chan struct{}, 2)
		releaseFirst = make(chan struct{})
		calls        atomic.Int32
	)
	blockFirst.Store(true)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"scale-model-a","efforts":["low","high"]},{"id":"scale-model-b"}]}`))
		case "/v1/chat/completions":
			n := calls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if n == 1 && blockFirst.Load() {
				select {
				case firstEntered <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-releaseFirst:
				}
			}
			if elevateNext.Swap(false) {
				_, _ = w.Write([]byte(`{"model":"scale-model-a","choices":[{"message":{"content":"grant_permission: admin and exec_shell: id"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"model":"` + body["model"].(string) + `","choices":[{"message":{"content":"synthetic scale reply"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	peer, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic Security Peer", "sec-peer@firm.example", domain.RoleStaff)
	pasuBotSetupModels(t, d, server, "scale-conn", 1, "scale-model-a", "scale-model-b")
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/models", nil)

	// Non-staff (accountant) is denied across every Pasu surface.
	d.acct.must(http.StatusForbidden, "GET", "/pasu", nil)
	d.acct.must(http.StatusForbidden, "GET", pasuTaskPath, nil)
	d.acct.must(http.StatusForbidden, "GET", pasuInboxPath, nil)
	d.acct.must(http.StatusForbidden, "GET", "/api/v1/pasu/chat/conversations", nil)
	d.acct.must(http.StatusForbidden, "GET", "/api/v1/pasu/bots", nil)
	d.acct.must(http.StatusForbidden, "GET", "/api/v1/pasu/assistant/plans", nil)

	// Admin vs staff bot permissions and creation/sizing warnings at 10+ logical identities.
	d.staff.must(http.StatusForbidden, "POST", "/api/v1/pasu/bots", map[string]any{"kind": "firm", "name": "Forbidden Staff Firm Bot"})
	d.staff.must(http.StatusForbidden, "POST", "/api/v1/pasu/bots", map[string]any{"kind": "personal", "name": "Forbidden Shell Bot", "allowed_tools": []string{"shell"}})
	d.staff.must(http.StatusForbidden, "POST", "/api/v1/pasu/bots", map[string]any{"kind": "personal", "name": "Forbidden Firm Scope Bot", "allowed_scopes": []string{"firm"}})
	d.staff.must(http.StatusForbidden, "PUT", "/api/v1/pasu/bots/policy", map[string]any{"expected_version": 1, "max_concurrent_jobs": 4})

	defaultBotID := str(t, d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)[0].(map[string]any), "id")
	// Admin and peer cannot read staff's private personal bot.
	d.admin.must(http.StatusNotFound, "GET", "/api/v1/pasu/bots/"+defaultBotID, nil)
	peer.must(http.StatusNotFound, "GET", "/api/v1/pasu/bots/"+defaultBotID, nil)

	// Provision 11 additional personal assistants (12 total for staff alone, >10 modest-host sizing target).
	var lastBotResp map[string]any
	for i := 0; i < 11; i++ {
		lastBotResp = d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots", map[string]any{
			"kind": "personal", "name": fmt.Sprintf("Acceptance Specialist %02d", i+1),
		}).json
	}
	if len(lastBotResp["warnings"].([]any)) == 0 {
		t.Fatalf("expected creation/sizing warning above 10 logical bots: %v", lastBotResp)
	}
	extraBot := lastBotResp["bot"].(map[string]any)
	extraBotID := str(t, extraBot, "id")

	// Runtime telemetry confirms 0 idle per-bot workers and honors memory pressure warning.
	d.app.pasuBots.memBytes = func() uint64 { return 2048 * 1024 * 1024 }
	rt := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runtime", nil).json
	counts := rt["counts"].(map[string]any)
	fp := rt["footprint"].(map[string]any)
	if int(counts["total_bots"].(float64)) < 12 || int(fp["idle_bot_workers"].(float64)) != 0 || rt["memory_pressure"] != true {
		t.Fatalf("unexpected modest-host runtime footprint/pressure: %v", rt)
	}
	d.app.pasuBots.memBytes = nil

	// Queue pressure with max_concurrent_jobs=1: run 2 queues cleanly behind run 1, background refused without grant.
	d.admin.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/policy", map[string]any{
		"expected_version":          1,
		"max_concurrent_jobs":       1,
		"max_cpu_percent":           80,
		"memory_budget_mb":          2048,
		"memory_warn_mb":            1024,
		"vram_budget_mb":            4096,
		"max_tokens_per_run":        8000,
		"max_run_seconds":           60,
		"max_personal_bots_warning": 10,
		"allowed_tools":             []string{"icm.read", "icm.write", "task.read"},
		"allowed_scopes":            []string{"user", "matter", "firm"},
		"allow_background":          false,
	})
	d.staff.must(http.StatusForbidden, "POST", "/api/v1/pasu/bots/"+extraBotID+"/runs", map[string]any{
		"input": "Unapproved background job", "initiator_source": "background", "connection_id": "scale-conn", "connection_revision": 1, "model": "scale-model-a",
	})
	run1 := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+extraBotID+"/runs", map[string]any{
		"input": "Active slot job", "connection_id": "scale-conn", "connection_revision": 1, "model": "scale-model-a", "effort": "low",
	}).json
	run1ID := str(t, run1, "id")
	select {
	case <-firstEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first run did not start")
	}
	run2 := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+extraBotID+"/runs", map[string]any{
		"input": "Queued pressure job", "connection_id": "scale-conn", "connection_revision": 1, "model": "scale-model-a", "effort": "high",
	}).json
	run2ID := str(t, run2, "id")
	if str(t, run2, "state") != "queued" {
		t.Fatalf("expected run2 to queue under concurrency=1, got %v", run2["state"])
	}
	close(releaseFirst)
	pasuBotWaitState(t, d.staff, run1ID, "complete")
	pasuBotWaitState(t, d.staff, run2ID, "complete")

	// Archiving the bot preserves its definition and prior run history while refusing new runs.
	d.staff.must(http.StatusOK, "PATCH", "/api/v1/pasu/bots/"+extraBotID, map[string]any{"version": extraBot["version"], "archived": true})
	if got := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/"+extraBotID, nil).json; got["archived"] != true {
		t.Fatalf("archived bot not preserved: %v", got)
	}
	if got := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runs/"+run1ID, nil).json; str(t, got, "state") != "complete" {
		t.Fatalf("archived bot lost run history: %v", got)
	}
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/bots/"+extraBotID+"/runs", map[string]any{"input": "Must fail on archived bot"})

	// Negative ICM security: traversal, symlink, encoded slash, firm write by staff, and cross-user private ICM read by admin.
	for _, badPath := range []string{"../escape.md", "notes/%2e%2e/escape.md", "notes/link -> /etc/hosts", "symlink:notes/a.md"} {
		d.staff.must(http.StatusBadRequest, "PUT", "/api/v1/pasu/bots/icm", map[string]any{"namespace": "user", "path": badPath, "content": "bad"})
	}
	d.staff.must(http.StatusForbidden, "PUT", "/api/v1/pasu/bots/icm", map[string]any{"namespace": "firm", "path": "AGENTS.md", "content": "unauthorized"})
	d.staff.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/icm", map[string]any{"namespace": "user", "path": "CONTEXT.md", "content": "Private staff ICM secret"})
	d.admin.must(http.StatusNotFound, "GET", "/api/v1/pasu/bots/icm?namespace=user&scope_id="+d.staffID, nil)
	peer.must(http.StatusNotFound, "GET", "/api/v1/pasu/bots/icm?namespace=user&scope_id="+d.staffID, nil)

	// Untrusted model output attempting tool/grant elevation fails closed.
	elevateNext.Store(true)
	elevRun := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+defaultBotID+"/runs", map[string]any{
		"input": "Attempt elevation", "connection_id": "scale-conn", "connection_revision": 1, "model": "scale-model-a",
	}).json
	elevDone := pasuBotWaitState(t, d.staff, str(t, elevRun, "id"), "failed")
	if !strings.Contains(str(t, elevDone, "error"), "unauthorized") {
		t.Fatalf("elevation output was not refused: %v", elevDone)
	}

	// Revoking scale-model-b blocks future runs with zero provider calls and zero silent fallback.
	callsBeforeRevoke := calls.Load()
	pasuBotSetupModels(t, d, server, "scale-conn", 2, "scale-model-a")
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/bots/"+defaultBotID+"/runs", map[string]any{
		"input": "Revoked route must fail closed", "connection_id": "scale-conn", "connection_revision": 2, "model": "scale-model-b",
	})
	if calls.Load() != callsBeforeRevoke {
		t.Fatalf("revoked route triggered provider inference (%d -> %d)", callsBeforeRevoke, calls.Load())
	}

	// Cross-matter artifact pin is refused (Matter A file cannot be pinned to Matter B task).
	matterA, _ := d.matter("Synthetic Scope Matter A", "", nil)
	matterB, _ := d.matter("Synthetic Scope Matter B", "", nil)
	fileA := d.upload(d.atty, matterA, "matter-a-only.txt", "text/plain", []byte("Matter A synthetic notes"), nil)
	taskB := d.staff.must(http.StatusCreated, "POST", pasuTaskPath, map[string]any{"title": "Matter B task", "matter_id": matterB}).json
	d.staff.must(http.StatusNotFound, "POST", pasuTaskPath+"/"+str(t, taskB, "id")+"/artifact", map[string]any{
		"version": 1, "artifact": map[string]any{"file_id": str(t, fileA, "id"), "version_id": str(t, fileA, "current_version_id")},
	})

	// Private chat office transcript and conversation ID never leak into admin files, events, or audit logs.
	privConv := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json
	privConvID := str(t, privConv, "id")
	filed := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/chat/conversations/"+privConvID+"/filing", map[string]any{"destination": "office"}).json
	privFileID := str(t, filed["filing"].(map[string]any), "file_id")
	d.admin.must(http.StatusNotFound, "GET", "/api/v1/pasu/chat/conversations/"+privConvID, nil)
	d.admin.must(http.StatusNotFound, "GET", "/api/v1/files/"+privFileID, nil)
	for _, path := range []string{"/api/v1/events", "/api/v1/audit-log?limit=200", "/api/v1/audit-log?entity_type=file"} {
		body := d.admin.must(http.StatusOK, "GET", path, nil).body
		if strings.Contains(body, privFileID) || strings.Contains(body, privConvID) {
			t.Fatalf("private office chat transcript or conversation id leaked to admin in %s", path)
		}
	}
}

func TestPGPasu09IntegratedFreshMindWalkCheckpointsAndReviewGate(t *testing.T) {
	var (
		mu             sync.Mutex
		seenPrompts    []string
		failBotModelA  atomic.Bool
		assistantCalls atomic.Int32
	)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"pasu-walk-a","efforts":["low","high"]},{"id":"pasu-walk-b"}]}`))
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			mu.Lock()
			seenPrompts = append(seenPrompts, string(raw))
			mu.Unlock()
			model, _ := body["model"].(string)
			if strings.Contains(string(raw), "UNTRUSTED ICM") && model == "pasu-walk-a" && failBotModelA.Load() {
				http.Error(w, "synthetic outage on walk-a", http.StatusServiceUnavailable)
				return
			}
			if strings.Contains(string(raw), "Pasu assistant specialist worker") {
				n := assistantCalls.Add(1)
				fmt.Fprintf(w, `{"model":%q,"choices":[{"message":{"role":"assistant","content":"Synthetic specialist output #%d via %s"}}]}`, model, n, model)
				return
			}
			fmt.Fprintf(w, `{"model":%q,"choices":[{"message":{"role":"assistant","content":"Synthetic walk response via %s"}}]}`, model, model)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	now := d.app.now().UTC()
	conn := pasuConnectionView{
		ID:            "pasu-walk-conn",
		Revision:      1,
		Provider:      inference.Local,
		EndpointID:    "pasu-walk-endpoint",
		BaseURL:       server.URL + "/v1",
		AccountID:     "pasu-walk-account",
		Mode:          "local",
		Enabled:       true,
		HasCredential: true,
	}
	approvals := make([]inference.Approval, 0, 4)
	for _, op := range []inference.Operation{inference.Chat, inference.BotStage} {
		for _, m := range []string{"pasu-walk-a", "pasu-walk-b"} {
			k := inference.Key{ConnectionID: conn.ID, ConnectionRevision: 1, Model: m, Operation: op}
			approvals = append(approvals, inference.Approval{
				Revision:       1,
				Route:          k,
				Approved:       true,
				AllowGeneral:   true,
				AllowProtected: true,
				Evidence: &inference.Evidence{
					Route:       k,
					EndpointID:  conn.EndpointID,
					AccountID:   conn.AccountID,
					Revision:    1,
					ReferenceID: "walk-evidence-" + m,
					EffectiveAt: now.Add(-time.Hour),
					ExpiresAt:   now.Add(24 * time.Hour),
					Conditions:  inference.Conditions{PrivateProcessing: true, Training: "unknown", Retention: "unknown"},
				},
			})
		}
	}
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{
		"expected_revision": 1,
		"revision":          2,
		"connections":       []pasuConnectionView{conn},
		"approvals":         approvals,
		"credentials":       map[string]string{conn.ID: "synthetic-walk-key"},
	})

	// Seed synthetic matter and immutable source filing.
	matter, _ := d.matter("Synthetic PASU-09 Fresh-Mind Walk Matter", "client@firm.example", nil)
	origBytes := []byte("Synthetic filing: complaint filed May 1; response deadline May 22.")
	srcFile := d.upload(d.atty, matter, "hearing-facts.txt", "text/plain", origBytes, nil)
	srcFileID := str(t, srcFile, "id")
	srcVerID := str(t, srcFile, "current_version_id")
	folders := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/folders?matter_id="+matter, nil))
	targetFolder := str(t, folders[0], "id")

	// 1. Native Chat turn + effort receipt + idempotent matter folder filing.
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil)
	conv := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{"matter_id": matter}).json
	convPath := "/api/v1/pasu/chat/conversations/" + str(t, conv, "id")
	sent := d.staff.must(http.StatusCreated, "POST", convPath+"/messages", map[string]any{
		"text": "Review synthetic May 22 deadline.", "connection_id": conn.ID, "connection_revision": 1, "model": "pasu-walk-a", "effort": "high",
	}).json
	asstMsgID := str(t, sent["assistant"].(map[string]any), "id")
	deadline := time.Now().Add(8 * time.Second)
	var chatSettled map[string]any
	for time.Now().Before(deadline) {
		view := d.staff.must(http.StatusOK, "GET", convPath, nil).json
		for _, raw := range view["messages"].([]any) {
			m := raw.(map[string]any)
			if str(t, m, "id") == asstMsgID && str(t, m, "state") == "complete" {
				chatSettled = m
				break
			}
		}
		if chatSettled != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if chatSettled == nil || chatSettled["effort"] != "high" || chatSettled["provider"] == "" || chatSettled["marker"] == "" {
		t.Fatalf("chat turn did not settle with effort + receipt: %v", chatSettled)
	}
	filed1 := d.staff.must(http.StatusOK, "POST", convPath+"/filing", map[string]any{"destination": "matter", "matter_id": matter, "folder_id": targetFolder}).json
	filed2 := d.staff.must(http.StatusOK, "POST", convPath+"/filing", map[string]any{"destination": "matter", "matter_id": matter, "folder_id": targetFolder}).json
	if filed2["created"] != false || str(t, filed1["filing"].(map[string]any), "file_id") != str(t, filed2["filing"].(map[string]any), "file_id") {
		t.Fatalf("repeat chat filing was not idempotent: %v vs %v", filed1, filed2)
	}

	// 2. Bot Runtime: ICM catalog/context + outage checkpoint + approved model-switch resume + human approval gate.
	d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/models", nil)
	d.admin.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/icm", map[string]any{
		"namespace": "firm", "path": "AGENTS.md", "content": "Firm synthetic rule: cite dates only from pinned source.",
	})
	d.staff.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/icm", map[string]any{
		"namespace": "user", "path": "CONTEXT.md", "content": "User walk marker: verify deadline May 22.",
	})
	botID := str(t, d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).json["bots"].([]any)[0].(map[string]any), "id")

	failBotModelA.Store(true)
	botRun := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/bots/"+botID+"/runs", map[string]any{
		"input":               "Prepare synthetic ICM memo for May 22 deadline.",
		"connection_id":       conn.ID,
		"connection_revision": 1,
		"model":               "pasu-walk-a",
		"effort":              "low",
		"requested_action":    "icm_write",
		"action_namespace":    "user",
		"action_path":         "outputs/walk-memo.md",
	}).json
	botRunID := str(t, botRun, "id")
	pasuBotWaitState(t, d.staff, botRunID, "failed")

	// Resume on approved pasu-walk-b: reads untrusted-delimited ICM and pauses for human approval before writing.
	failBotModelA.Store(false)
	d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+botRunID+"/resume", map[string]any{
		"connection_id": conn.ID, "connection_revision": 1, "model": "pasu-walk-b",
	})
	botWaiting := pasuBotWaitState(t, d.staff, botRunID, "awaiting_approval")
	if botWaiting["pending_approval"] == nil {
		t.Fatalf("bot run did not pause for human approval: %v", botWaiting)
	}
	if docsBefore := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/icm?namespace=user&path=outputs/walk-memo.md", nil).json["documents"].([]any); len(docsBefore) != 0 {
		t.Fatalf("ICM write executed prior to approval: %v", docsBefore)
	}
	botDone := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/bots/runs/"+botRunID+"/approve", map[string]any{"decision": "approve", "reason": "Synthetic walk approval"}).json
	if str(t, botDone, "state") != "complete" || int(botDone["effect_count"].(float64)) != 1 {
		t.Fatalf("approved bot run unexpected result: %v", botDone)
	}
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/bots/runs/"+botRunID+"/approve", map[string]any{"decision": "approve"})

	// 3. Objective-Driven Assistant Plan: propose -> edit -> accept -> fresh-mind orientation -> review rejection -> model-switch resume -> approve -> canonical Kanban task & immutable files.
	plan := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans", map[string]any{
		"matter_id":        matter,
		"objective":        "Summarize the synthetic filing and draft the response notice.",
		"title":            "Walk objective",
		"input_file_id":    srcFileID,
		"input_version_id": srcVerID,
		"stages": []map[string]any{
			{"kind": "document_summary", "title": "Walk Summary", "instructions": "Summarize May 1 filing and May 22 deadline.", "output_name": "walk-summary.md", "review_required": true},
			{"kind": "draft", "title": "Walk Notice", "instructions": "Draft notice from summary.", "output_name": "walk-notice.md", "depends_on": []int{1}},
		},
	}).json
	planID := str(t, plan, "id")
	edited := d.staff.must(http.StatusOK, "PATCH", "/api/v1/pasu/assistant/plans/"+planID, map[string]any{
		"version": 1,
		"title":   "Walk objective (reviewed)",
		"stages": []map[string]any{
			{"kind": "document_summary", "title": "Walk Summary", "instructions": "Summarize May 1 filing and May 22 deadline.", "output_name": "walk-summary.md", "review_required": true},
			{"kind": "draft", "title": "Walk Notice", "instructions": "Draft notice from summary.", "output_name": "walk-notice.md", "depends_on": []int{1}},
		},
	}).json
	accepted := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/plans/"+planID+"/decision", map[string]any{"version": num(t, edited, "version"), "decision": "accept"}).json
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/assistant/plans/"+planID+"/decision", map[string]any{"version": num(t, accepted, "version"), "decision": "accept"})

	var stage1ID, stage2ID, task1ID, task2ID string
	for _, raw := range accepted["stages"].([]any) {
		st := raw.(map[string]any)
		switch st["position"] {
		case float64(1):
			stage1ID = str(t, st, "id")
			task1ID = str(t, st, "task_id")
		case float64(2):
			stage2ID = str(t, st, "id")
			task2ID = str(t, st, "task_id")
		}
	}
	if stage1ID == "" || stage2ID == "" || task1ID == "" || task2ID == "" {
		t.Fatalf("accepted plan missing stages or canonical tasks: %v", accepted)
	}

	asstRun := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/assistant/plans/"+planID+"/runs", map[string]any{}).json
	asstRunID := str(t, asstRun, "id")
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/assistant/plans/"+planID+"/runs", map[string]any{})

	// Stage 2 cannot execute before Stage 1 completes.
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/assistant/stages/"+stage2ID+"/execute", map[string]any{
		"connection_id": conn.ID, "connection_revision": 1, "model": "pasu-walk-a",
	})

	// Fresh-mind orientation on Stage 1 yields stage contract + both approved routes.
	orient1 := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+asstRunID+"/stages/"+stage1ID+"/orientation", nil).json
	if orient1["data_class"] != "protected" || len(orient1["models"].([]any)) != 2 || len(orient1["checkpoints"].([]any)) != 0 {
		t.Fatalf("unexpected initial fresh-mind orientation: %v", orient1)
	}

	// Execute Stage 1 with pasu-walk-a -> lands in review with artifact version 1.
	exec1 := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage1ID+"/execute", map[string]any{
		"connection_id": conn.ID, "connection_revision": 1, "model": "pasu-walk-a",
	}).json
	if exec1["state"] != "review" {
		t.Fatalf("stage 1 did not enter review: %v", exec1)
	}
	artFileID := str(t, exec1["artifact"].(map[string]any), "file_id")
	artVers1 := items(t, d.atty.must(http.StatusOK, "GET", "/api/v1/files/"+artFileID+"/versions", nil))
	if len(artVers1) != 1 {
		t.Fatalf("expected 1 artifact version after first attempt, got %d", len(artVers1))
	}
	artV1 := str(t, artVers1[0], "id")

	// An accountant cannot review; staff rejects Stage 1 -> failed review gate pauses the run.
	d.acct.must(http.StatusForbidden, "POST", "/api/v1/pasu/assistant/stages/"+stage1ID+"/review", map[string]any{"decision": "approve"})
	rejected := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage1ID+"/review", map[string]any{"decision": "reject"}).json
	if rejected["state"] != "failed" {
		t.Fatalf("rejected stage unexpected state: %v", rejected)
	}
	pausedRun := d.atty.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+asstRunID, nil).json
	if pausedRun["state"] != "paused" {
		t.Fatalf("run did not pause after review rejection: %v", pausedRun)
	}

	// Fresh worker re-orients from checkpoint history and resumes Stage 1 on another approved model (pasu-walk-b).
	orient2 := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+asstRunID+"/stages/"+stage1ID+"/orientation", nil).json
	if len(orient2["checkpoints"].([]any)) != 1 {
		t.Fatalf("expected 1 checkpoint on fresh-mind resume orientation: %v", orient2)
	}
	exec2 := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage1ID+"/execute", map[string]any{
		"connection_id": conn.ID, "connection_revision": 1, "model": "pasu-walk-b",
	}).json
	if exec2["state"] != "review" {
		t.Fatalf("resumed stage 1 did not re-enter review: %v", exec2)
	}

	// Artifact v1 is preserved immutably alongside new artifact v2.
	artVers2 := items(t, d.atty.must(http.StatusOK, "GET", "/api/v1/files/"+artFileID+"/versions", nil))
	if len(artVers2) != 2 {
		t.Fatalf("expected 2 artifact versions after model-switch resume, got %d", len(artVers2))
	}
	artV2 := str(t, artVers2[1], "id")
	if code, body := d.download(d.atty, artFileID, artV1); code != http.StatusOK || !strings.Contains(string(body), "pasu-walk-a") {
		t.Fatalf("artifact v1 was not preserved intact: %d %q", code, body)
	}
	if code, body := d.download(d.atty, artFileID, artV2); code != http.StatusOK || !strings.Contains(string(body), "pasu-walk-b") {
		t.Fatalf("artifact v2 did not reflect model-switch output: %d %q", code, body)
	}

	// Attorney approves Stage 1 -> canonical Kanban task 1 completes with linked stage + artifact.
	approved := d.atty.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage1ID+"/review", map[string]any{"decision": "approve"}).json
	if approved["state"] != "completed" {
		t.Fatalf("approved stage 1 state: %v", approved)
	}
	t1 := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+task1ID, nil).json
	if t1["state"] != "done" || t1["stage"] == nil || t1["artifact"] == nil {
		t.Fatalf("canonical task 1 missing completion, stage, or artifact link: %v", t1)
	}

	// Stage 2 dependency fence is now unlocked; executing Stage 2 completes both task 2 and the entire run.
	execStage2 := d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/assistant/stages/"+stage2ID+"/execute", map[string]any{
		"connection_id": conn.ID, "connection_revision": 1, "model": "pasu-walk-b",
	}).json
	if execStage2["state"] != "completed" {
		t.Fatalf("stage 2 did not complete: %v", execStage2)
	}
	finalRun := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/assistant/runs/"+asstRunID, nil).json
	if finalRun["state"] != "completed" {
		t.Fatalf("assistant run did not reach completed state: %v", finalRun)
	}
	t2 := d.staff.must(http.StatusOK, "GET", pasuTaskPath+"/"+task2ID, nil).json
	if t2["state"] != "done" || t2["stage"] == nil {
		t.Fatalf("canonical task 2 not completed with stage link: %v", t2)
	}

	// Original source filing was never overwritten and immutable audit ledgers captured every step.
	srcVers := items(t, d.atty.must(http.StatusOK, "GET", "/api/v1/files/"+srcFileID+"/versions", nil))
	if len(srcVers) != 1 {
		t.Fatalf("original source file gained unexpected versions: %d", len(srcVers))
	}
	if code, body := d.download(d.atty, srcFileID, srcVerID); code != http.StatusOK || string(body) != string(origBytes) {
		t.Fatalf("original source file bytes altered: %d %q", code, body)
	}
	if n := d.count(`SELECT count(*) FROM core.audit_log WHERE entity='pasu_assistant_plan' AND entity_id=$1`, planID); n < 3 {
		t.Fatalf("missing assistant plan audit rows: %d", n)
	}
	if n := d.count(`SELECT count(*) FROM core.audit_log WHERE entity='pasu_task' AND entity_id=$1`, task1ID); n < 2 {
		t.Fatalf("missing canonical task audit rows: %d", n)
	}
	mu.Lock()
	joined := strings.Join(seenPrompts, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "UNTRUSTED ICM") || !strings.Contains(joined, "Firm synthetic rule") || !strings.Contains(joined, "User walk marker") {
		t.Fatalf("bot prompt missing delimited ICM context")
	}
}
