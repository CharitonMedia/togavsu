package core

import (
	"context"
	"crypto/ed25519"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// TestModulePlanOccurrenceDelivered checks that an installment event from a payment
// module's plan reaches a subscriber with payments:read and shows in the delivery
// history. The queued payload names the receiving module, so the send and the history
// must read the processor from the event itself, not assume LawPay, which has no such
// installment.
func TestModulePlanOccurrenceDelivered(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	watcher := &processorInbox{}
	x.rt.Handle("reminders", watcher)
	manifest := strings.ReplaceAll(strings.Replace(cu3WatcherManifest, "%s", "reminders", 2), "%s", "  - scope: payments:read\n")
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("reminders")

	matter, payer := x.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	plan, _ := domain.NewID()
	const processor, occurrence = "sample-pay", "sample-occurrence-1"
	if _, err := x.app.Pool.ExecContext(ctx, `INSERT INTO core.payment_plans (id, matter_id, payer_contact_id, created_by, total_cents,
installment_cents, installment_count, interval, first_on, destination, status, processor, created_at, updated_at)
VALUES ($1, $2, $3, $4, 30000, 10000, 3, 'month', CURRENT_DATE, 'trust', 'active', $5, now(), now())`, string(plan), matter, payer, x.attyID, processor); err != nil {
		t.Fatal(err)
	}
	if _, err := x.app.Pool.ExecContext(ctx, `INSERT INTO core.payment_plan_occurrences (plan_id, processor, provider_occurrence_id, due_on, amount_cents, status, last_read_at)
VALUES ($1, $2, $3, CURRENT_DATE, 10000, 'paid', now())`, string(plan), processor, occurrence); err != nil {
		t.Fatal(err)
	}
	id, _ := domain.NewID()
	if err := db.PublishEvent(ctx, x.app.Pool, domain.Event{Meta: domain.Meta{ID: id, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		ActorKind: "system", Action: modules.PaymentsPlanOccurrencePaid, RecordType: "payment_plan_occurrence", RecordID: occurrence,
		MatterID: domain.ID(matter), ModuleID: processor, Summary: "Synthetic installment event"}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.app.Modules.Pump(ctx); err != nil {
		t.Fatal(err)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = 'reminders' AND event_id = $1`, string(id)); n != 1 {
		t.Fatalf("installment event queued %d times; want 1", n)
	}
	if _, err := x.app.Modules.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	var status, lastError string
	if err := x.app.Pool.QueryRowContext(ctx, `SELECT status, last_error FROM core.module_deliveries WHERE module_id = 'reminders' AND event_id = $1`, string(id)).Scan(&status, &lastError); err != nil {
		t.Fatal(err)
	}
	if status != "delivered" {
		t.Errorf("installment delivery is %q (%s); want delivered", status, lastError)
	}
	got := false
	watcher.mu.Lock()
	for _, body := range watcher.bodies {
		if body["id"] == string(id) {
			got = true
			if body["occurrence_id"] != occurrence || body["plan_id"] != string(plan) {
				t.Errorf("installment body names %v and %v", body["occurrence_id"], body["plan_id"])
			}
		}
	}
	watcher.mu.Unlock()
	if !got {
		t.Error("the subscriber was not sent the module plan's installment event")
	}
	rows, _, err := x.app.Modules.Deliveries(ctx, x.adminP(), modules.DeliveryQuery{Module: "reminders", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, d := range rows {
		if d.EventID == string(id) {
			listed = true
		}
	}
	if !listed {
		t.Error("the delivery history leaves out the module plan's installment event")
	}
}
