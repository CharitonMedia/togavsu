package core

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const eventWatcherManifest = `id: %s
name: Synthetic Event Watcher
version: "1.0.0"
author: Synthetic author
container:
  image: ghcr.io/example/%s
  digest: sha256:5555555555555555555555555555555555555555555555555555555555555555
  port: 8080
  events: /events
permissions:
  - scope: events:read
  - scope: matters:read
%sevents:
  - matter.*
  - trust.*
  - payment.*
`

func watcherManifest(id, extra string) string {
	return fmt.Sprintf(eventWatcherManifest, id, id, extra)
}

// TestModuleEventAccess: module event delivery follows the same walls and read scopes as
// the module's API reads. An event about a walled matter is never queued or sent and is
// left out of the delivery history; trust events need trust:read and payment events
// payments:read; trust.flag_raised carries the balance the contract promises.
func TestModuleEventAccess(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	watcher, trustee := &processorInbox{}, &processorInbox{}
	x.rt.Handle("watcher", watcher)
	x.rt.Handle("trustee", trustee)
	for id, extra := range map[string]string{"watcher": "", "trustee": "  - scope: trust:read\n  - scope: payments:read\n"} {
		if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(watcherManifest(id, extra)))); problem != "" {
			t.Fatalf("install %s: %s", id, problem)
		}
		x.approveOnTab(id)
	}

	open, openClient := x.matter("Open Event Estate", "open.events@client.example", nil)
	walled, _ := x.matter("Walled Event Estate", "walled.events@client.example", nil)
	wallAdmin, wallAdminID := enrollUser(t, x.app, x.srv.URL, x.admin, "Wall Custodian", "events.custodian@firm.example", domain.RoleAdmin)
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(walled), []domain.ID{domain.ID(x.attyID), wallAdminID}); err != nil {
		t.Fatal(err)
	}
	// A withdrawal with nothing on deposit leaves the matter below zero: it posts and flags.
	x.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger", map[string]any{
		"trust_account_id": x.account, "client_id": openClient, "matter_id": open,
		"entry_type": "withdrawal", "amount_cents": 80_00, "method": "check", "check_number": "1001", "description": "draw",
	})
	x.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": openClient, "matter_id": open, "amount_cents": 25_00, "destination": "operating", "method": "check",
	})
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}

	queued := func(module, where string, args ...any) int {
		return x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = $1 AND `+where, append([]any{module}, args...)...)
	}
	for _, module := range []string{"watcher", "trustee"} {
		if queued(module, `action = 'matter.created' AND payload LIKE $2`, "%"+open+"%") != 1 {
			t.Fatalf("%s: the open matter's matter.created was not queued", module)
		}
		if n := queued(module, `payload LIKE $2`, "%"+walled+"%"); n != 0 {
			t.Fatalf("%s: %d events about the walled matter were queued", module, n)
		}
	}
	if n := queued("watcher", `(action LIKE 'trust.%' OR action LIKE 'payment.%')`); n != 0 {
		t.Fatalf("watcher has neither trust:read nor payments:read but got %d trust or payment events", n)
	}
	// One withdrawal on an empty account takes the matter, the client and the account
	// below zero: one flag each.
	if queued("trustee", `action LIKE 'payment.%'`) == 0 || queued("trustee", `action = 'trust.flag_raised'`) != 3 {
		t.Fatal("trustee has trust:read and payments:read and should get the payment and the flags")
	}

	if _, err := x.app.Modules.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	scopes := map[string]bool{}
	trustee.mu.Lock()
	for _, flag := range trustee.bodies {
		if flag["action"] != "trust.flag_raised" {
			continue
		}
		if flag["matter_id"] != open || flag["client_id"] != openClient || flag["trust_account_id"] != x.account ||
			flag["balance_cents"] != float64(-80_00) || flag["trust_entry_id"] == nil || flag["trust_entry_id"] == "" {
			trustee.mu.Unlock()
			t.Fatalf("trust.flag_raised body: %v", flag)
		}
		scopes[fmt.Sprint(flag["balance_scope"])] = true
	}
	trustee.mu.Unlock()
	if !scopes["matter"] || !scopes["client"] || !scopes["account"] {
		t.Fatalf("flag scopes delivered: %v", scopes)
	}

	// Rows queued before a wall or a scope applied: a walled matter's event, and a trust
	// flag for a module without trust:read. Neither is sent or listed.
	now := time.Now().UnixMicro()
	stale := map[string]string{"matter.updated": `{"id":"%s","action":"matter.updated","record_type":"matter","record_id":"` + walled + `","matter_id":"` + walled + `","module":"watcher"}`,
		"trust.flag_raised": `{"id":"%s","action":"trust.flag_raised","record_type":"trust","record_id":"stale-flag","matter_id":"` + open + `","module":"watcher"}`}
	staleIDs := map[string]bool{}
	for action, body := range stale {
		id, _ := domain.NewID()
		event, _ := domain.NewID()
		staleIDs[string(event)] = true
		if _, err := x.app.Pool.ExecContext(ctx, `INSERT INTO core.module_deliveries (id, created_at, updated_at, created_by, module_id, event_id, action, payload, status, attempts, next_attempt_at, last_error, delivered_at)
VALUES ($1,$2,$2,'','watcher',$3,$4,$5,'pending',0,$2,'',0)`, string(id), now, string(event), action, strings.Replace(body, "%s", string(event), 1)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := x.app.Modules.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	watcher.mu.Lock()
	for _, body := range watcher.bodies {
		if staleIDs[body["id"].(string)] {
			watcher.mu.Unlock()
			t.Fatalf("watcher was sent an event it may not read: %v", body)
		}
	}
	watcher.mu.Unlock()
	if n := x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'watcher' AND status = 'pending'`); n != 0 {
		t.Fatalf("%d withheld deliveries stay pending", n)
	}
	for _, viewer := range []*client{x.admin, wallAdmin} {
		history := viewer.must(http.StatusOK, "GET", "/api/v1/webhook-deliveries?module_id=watcher", nil)
		if !strings.Contains(history.body, `"matter.created"`) {
			t.Fatalf("history lost the open matter's delivery: %s", history.body)
		}
		for id := range staleIDs {
			if strings.Contains(history.body, id) {
				t.Fatalf("history lists an event the module may not read: %s", history.body)
			}
		}
	}
}

// TestModuleFlagBalanceAtSend: a client or account balance in trust.flag_raised counts the
// matters outside every wall when the webhook is sent, not when it was queued. A matter
// walled between the two drops out of the delivered balance.
func TestModuleFlagBalanceAtSend(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	trustee := &processorInbox{}
	x.rt.Handle("trustee", trustee)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(watcherManifest("trustee", "  - scope: trust:read\n")))); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("trustee")

	drawn, client := x.matter("Drawn Flag Estate", "drawn.flags@client.example", nil)
	funded := str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{
		"name": "Funded Flag Estate", "practice_area_id": x.area, "billing_type": "hourly", "responsible_attorney_user_id": x.attyID}).json, "id")
	x.admin.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": funded, "contact_id": client, "role": "client", "primary": true})
	ledger := func(matter, kind string, cents int) {
		body := map[string]any{
			"trust_account_id": x.account, "client_id": client, "matter_id": matter,
			"entry_type": kind, "amount_cents": cents, "method": "check", "description": kind,
		}
		if kind == "withdrawal" || kind == "refund" {
			body["check_number"] = "1001" // batch 3 TRC-01
		}
		x.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger", body)
	}
	// The funded matter holds 30.00; the drawn matter goes 80.00 below zero, so the client
	// and the account stand at -50.00 across both matters.
	ledger(funded, "deposit", 30_00)
	ledger(drawn, "withdrawal", 80_00)
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'trustee' AND action = 'trust.flag_raised' AND payload LIKE '%"balance_cents":-5000%'`); n != 2 {
		t.Fatalf("queued client and account flags with both matters: %d, want 2", n)
	}
	// The funded matter is walled after the flags were queued and before they are sent.
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(funded), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.app.Modules.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	scopes := map[string]bool{}
	trustee.mu.Lock()
	defer trustee.mu.Unlock()
	for _, flag := range trustee.bodies {
		if flag["action"] != "trust.flag_raised" {
			continue
		}
		scopes[fmt.Sprint(flag["balance_scope"])] = true
		if flag["balance_cents"] != float64(-80_00) {
			t.Errorf("%v flag sent with balance %v, want -8000 (the walled matter left out)", flag["balance_scope"], flag["balance_cents"])
		}
	}
	if !scopes["matter"] || !scopes["client"] || !scopes["account"] {
		t.Fatalf("flag scopes delivered: %v", scopes)
	}
}

// TestModuleUnregisteredCoreEvents: a core action the contract gives no read scope is not
// delivered, whatever scopes the module holds; no root's scope stands in for it. An
// appended timeline action, under a shared root or the module's own, still goes to its
// subscribers.
func TestModuleUnregisteredCoreEvents(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	manifest := strings.Replace(watcherManifest("lister", "  - scope: trust:read\n  - scope: payments:read\n"),
		"events:\n", "events:\n  - conflict.*\n  - county.*\n  - calendar.*\n  - core.*\n  - lister_notes.*\n", 1)
	x.rt.Handle("lister", &processorInbox{})
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("lister")
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO core.events (id, created_at, updated_at, created_by, actor_kind, actor_id, action, record_type, record_id, summary, client_visible)
VALUES ($1,$2,$2,$3,'staff',$3,$4,$5,$1,'synthetic',0)`
	at := time.Now().UnixMicro()
	ids := map[string]string{}
	for i, action := range []string{"conflict.checked", "conflict.no_go", "county.created", "calendar.synced", "core.started",
		"trust.entry_reversed", "matter.lister_milestone", "lister_notes.added"} {
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		ids[action] = string(id)
		root, _, _ := strings.Cut(action, ".")
		if _, err := x.app.Pool.ExecContext(ctx, insert, string(id), at+int64(i), x.attyID, action, root); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	for action, id := range ids {
		n := x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'lister' AND event_id = $1`, id)
		if want := map[bool]int{true: 1, false: 0}[action == "lister_notes.added" || action == "matter.lister_milestone"]; n != want {
			t.Errorf("%s queued %d times, want %d", action, n, want)
		}
	}
}

// TestWebhookDeliveriesPaging: the delivery history is paged in SQL and each page is
// filled past rows the admin may not see, so every visible row is listed once, a page
// is never short while more visible rows remain, and the last page has no cursor.
func TestWebhookDeliveriesPaging(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("pager", &processorInbox{})
	manifest := strings.Replace(watcherManifest("pager", ""), "  - matter.*\n  - trust.*\n  - payment.*\n", "  - pager_notes.*\n", 1)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("pager")
	open, _ := x.matter("Open Paging Estate", "open.paging@client.example", nil)
	walled, _ := x.matter("Walled Paging Estate", "walled.paging@client.example", nil)
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(walled), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	// Twelve rows, newest last: every third one is about the walled matter.
	visible := []string{}
	at := time.Now().UnixMicro()
	for i := 0; i < 12; i++ {
		matter := open
		if i%3 == 1 {
			matter = walled
		}
		id, _ := domain.NewID()
		event, _ := domain.NewID()
		body := `{"id":"` + string(event) + `","action":"matter.updated","record_type":"matter","record_id":"` + matter + `","matter_id":"` + matter + `","module":"pager"}`
		if _, err := x.app.Pool.ExecContext(ctx, `INSERT INTO core.module_deliveries (id, created_at, updated_at, created_by, module_id, event_id, action, payload, status, attempts, next_attempt_at, last_error, delivered_at)
VALUES ($1,$2,$2,'','pager',$3,'matter.updated',$4,'delivered',1,$2,'',$2)`, string(id), at+int64(i), string(event), body); err != nil {
			t.Fatal(err)
		}
		if matter == open {
			visible = append([]string{string(id)}, visible...)
		}
	}
	pages := func(limit int) (got []string, sizes []int) {
		cursor := ""
		for {
			path := fmt.Sprintf("/api/v1/webhook-deliveries?module_id=pager&limit=%d", limit)
			if cursor != "" {
				path += "&cursor=" + cursor
			}
			r := x.admin.must(http.StatusOK, "GET", path, nil)
			data := r.json["data"].([]any)
			sizes = append(sizes, len(data))
			for _, d := range data {
				got = append(got, d.(map[string]any)["id"].(string))
			}
			page := r.json["page"].(map[string]any)
			if page["limit"] != float64(limit) {
				t.Fatalf("page.limit = %v, want %d", page["limit"], limit)
			}
			next, _ := page["next_cursor"].(string)
			if next == "" {
				return got, sizes
			}
			if len(sizes) > len(visible) {
				t.Fatal("paging does not end")
			}
			cursor = next
		}
	}
	for limit, want := range map[int][]int{3: {3, 3, 2}, 4: {4, 4}, 8: {8}, 50: {8}} {
		got, sizes := pages(limit)
		if strings.Join(got, ",") != strings.Join(visible, ",") || fmt.Sprint(sizes) != fmt.Sprint(want) {
			t.Errorf("limit %d: pages %v listed %v, want pages %v listing %v", limit, sizes, got, want, visible)
		}
	}
	if r := x.admin.do("GET", "/api/v1/webhook-deliveries?cursor=not-a-cursor", nil); r.code != http.StatusBadRequest {
		t.Fatalf("a made-up cursor: %d %s", r.code, r.body)
	}
	if r := x.admin.do("GET", "/api/v1/webhook-deliveries?limit=0", nil); r.code != http.StatusBadRequest {
		t.Fatalf("limit 0: %d %s", r.code, r.body)
	}
}

// TestModuleContactEventWalls: a contact event goes only to a module that could read the
// contact through getContact. A contact that is a party only to a walled matter is hidden
// from the module's own read, so none of its events (an added address included) are
// queued or listed in the delivery history; the open matter's contact still gets them.
func TestModuleContactEventWalls(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("mailer", &processorInbox{})
	manifest := strings.Replace(watcherManifest("mailer", "  - scope: contacts:read\n"), "  - matter.*\n  - trust.*\n  - payment.*\n", "  - contact.*\n", 1)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("mailer")
	_, openContact := x.matter("Open Contact Estate", "open.contact@client.example", nil)
	walled, walledContact := x.matter("Walled Contact Estate", "walled.contact@client.example", nil)
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(walled), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	address := func(contact string) string {
		return str(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/contact-addresses", map[string]any{
			"contact_id": contact, "label": "mailing", "primary": true, "line1": "1 Synthetic St", "city": "Macon",
			"region": "MO", "postal_code": "63552", "country": "US", "effective_from": "2026-01-01",
		}).json, "id")
	}
	openAddress, walledAddress := address(openContact), address(walledContact)
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	queued := func(where string, args ...any) int {
		return x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'mailer' AND `+where, args...)
	}
	if queued(`action = 'contact.address_added' AND payload LIKE $1`, "%"+openAddress+"%") != 1 {
		t.Fatal("the open matter's contact address was not queued")
	}
	for _, id := range []string{walledContact, walledAddress} {
		if n := queued(`payload LIKE $1`, "%"+id+"%"); n != 0 {
			t.Fatalf("%d events about the walled matter's contact were queued", n)
		}
	}
	// A row queued before the wall: not sent, and not in the history.
	stale, _ := domain.NewID()
	event, _ := domain.NewID()
	body := `{"id":"` + string(event) + `","action":"contact.address_added","record_type":"contact_address","record_id":"` + walledAddress + `","module":"mailer"}`
	now := time.Now().UnixMicro()
	if _, err := x.app.Pool.ExecContext(ctx, `INSERT INTO core.module_deliveries (id, created_at, updated_at, created_by, module_id, event_id, action, payload, status, attempts, next_attempt_at, last_error, delivered_at)
VALUES ($1,$2,$2,'','mailer',$3,'contact.address_added',$4,'pending',0,$2,'',0)`, string(stale), now, string(event), body); err != nil {
		t.Fatal(err)
	}
	if _, err := x.app.Modules.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	if n := queued(`id = $1 AND status = 'failed' AND last_error LIKE 'withheld:%'`, string(stale)); n != 1 {
		t.Fatal("the walled contact's queued address was not withheld")
	}
	history := x.admin.must(http.StatusOK, "GET", "/api/v1/webhook-deliveries?module_id=mailer&limit=200", nil)
	if !strings.Contains(history.body, `"contact.address_added"`) || strings.Contains(history.body, string(event)) {
		t.Fatalf("history: %s", history.body)
	}
}

// TestModuleCustomFieldEventScopes: a custom_field.* event takes the read scope of the
// record type it is on, as the contract's event_read_scopes does, under the same wall and
// contact checks. A definition event, or a value on a record type the module may not
// read, is not delivered.
func TestModuleCustomFieldEventScopes(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("fielder", &processorInbox{})
	manifest := strings.Replace(watcherManifest("fielder", "  - scope: contacts:read\n"), "  - matter.*\n  - trust.*\n  - payment.*\n", "  - custom_field.*\n", 1)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("fielder")
	open, openContact := x.matter("Open Field Estate", "open.field@client.example", nil)
	walled, walledContact := x.matter("Walled Field Estate", "walled.field@client.example", nil)
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(walled), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO core.events (id, created_at, updated_at, created_by, actor_kind, actor_id, action, record_type, record_id, matter_id, summary, client_visible)
VALUES ($1,$2,$2,$3,'staff',$3,$4,$5,$6,NULLIF($7,''),'synthetic',0)`
	at := time.Now().UnixMicro()
	cases := []struct {
		name, action, rtype, rid, matter string
		want                             int
	}{
		{"open contact", "custom_field.updated", "contact", openContact, "", 1},
		{"open matter", "custom_field.updated", "matter", open, open, 1},
		{"walled matter", "custom_field.updated", "matter", walled, walled, 0},
		{"contact only on a walled matter", "custom_field.updated", "contact", walledContact, "", 0},
		{"time entry without time:read", "custom_field.updated", "time_entry", open, open, 0},
		{"definition", "custom_field.created", "custom_field_definition", open, "", 0},
	}
	ids := make([]string, len(cases))
	for i, c := range cases {
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = string(id)
		if _, err := x.app.Pool.ExecContext(ctx, insert, string(id), at+int64(i), x.attyID, c.action, c.rtype, c.rid, c.matter); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		if n := x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'fielder' AND event_id = $1`, ids[i]); n != c.want {
			t.Errorf("%s: queued %d times, want %d", c.name, n, c.want)
		}
	}
}

// TestModuleAppendedMoneyEvents: a timeline action appended under the payment or trust
// root, which the contract gives no scope entry, still needs payments:read or trust:read,
// so a module with only events:read never learns of the payment or trust record.
func TestModuleAppendedMoneyEvents(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	for id, extra := range map[string]string{"watcher": "", "trustee": "  - scope: trust:read\n  - scope: payments:read\n"} {
		x.rt.Handle(id, &processorInbox{})
		if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(watcherManifest(id, extra)))); problem != "" {
			t.Fatalf("install %s: %s", id, problem)
		}
		x.approveOnTab(id)
	}
	open, client := x.matter("Appended Money Estate", "appended.money@client.example", nil)
	pay := x.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": client, "matter_id": open, "amount_cents": 25_00, "destination": "operating", "method": "check",
	})
	for _, ev := range []map[string]any{
		{"action": "payment.note_added", "record_type": "payment", "record_id": str(t, pay.json, "id"), "matter_id": open, "summary": "Noted the check"},
		{"action": "trust.note_added", "record_type": "trust_entry", "record_id": "entry-1", "matter_id": open, "summary": "Noted the deposit"},
	} {
		x.staff.must(http.StatusCreated, "POST", "/api/v1/events", ev)
	}
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	count := func(module, action string) int {
		return x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = $1 AND action = $2`, module, action)
	}
	for _, action := range []string{"payment.note_added", "trust.note_added"} {
		if n := count("watcher", action); n != 0 {
			t.Fatalf("watcher without money scopes was queued %s %d times", action, n)
		}
		if n := count("trustee", action); n != 1 {
			t.Fatalf("trustee with money scopes: %s queued %d times, want 1", action, n)
		}
	}
}
