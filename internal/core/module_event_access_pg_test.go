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
		"entry_type": "withdrawal", "amount_cents": 80_00, "method": "check", "description": "draw",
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
