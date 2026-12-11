package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// moneyRecordTypes are the event record types whose summaries carry amounts.
var moneyRecordTypes = map[string]bool{
	"payment": true, "payment_refund": true, "processor_initialization": true,
	"payment_plan": true, "payment_plan_occurrence": true,
}

// TestTimelineAndFeedHideMoneyWithoutPaymentsRead: a matter timeline and the Activities
// feed show payment and payment plan entries only to a caller whose payment read allows
// them. A module token with events:read and no payments:read, with no staff viewer, sees
// the matter's other entries and no money entries on an unwalled matter; the same module
// with payments:read and no viewer still sees none, since a viewerless module reads a
// payment or trust entry only with books:read and a plan only through a viewer; one with
// payments:read, trust:read and books:read sees payment and trust entries and no plans.
// Through a staff viewer, the feed hides plan events from the module without
// payments:read. Staff sessions see every entry, as before.
func TestTimelineAndFeedHideMoneyWithoutPaymentsRead(t *testing.T) {
	g := fake.NewLawPay()
	x := newExt(t, func(c *Config) { c.LawPayGateway = func(string, string) adapters.LawPay { return g } })
	ctx := context.Background()
	x.trustKey("Timeline money key", x.priv.Public().(ed25519.PublicKey))
	for id, extra := range map[string]string{"peek": "", "peekpay": "  - scope: payments:read\n",
		"peekbooks": "  - scope: payments:read\n  - scope: trust:read\n  - scope: books:read\n"} {
		x.rt.Handle(id, &processorInbox{})
		if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(watcherManifest(id, extra)))); problem != "" {
			t.Fatalf("install %s: %s", id, problem)
		}
		x.approveOnTab(id)
	}
	for k, v := range map[string]string{"lawpay.webhook_token": "synthetic-hook", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public",
		"lawpay.operating_account": "synthetic-op", "lawpay.trust_account": "synthetic-trust", "lawpay.core_trust_account": x.account} {
		x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	matter, contact := x.matter("Timeline Money Estate", "timeline.money@client.example", nil)
	c := pmsClient(t, x.fin, contact, "timeline.money@client.example")
	authorized(t, x.fin, c, matter, map[string]any{"interval": "week", "installment_count": 2, "total_cents": 60000})
	g.AdvanceDays(2)
	if _, err := x.app.Billing.PollPlans(ctx); err != nil {
		t.Fatal(err)
	}
	x.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": contact, "matter_id": matter, "amount_cents": 25_00, "destination": "operating", "method": "check",
	})
	for _, rt := range []string{"payment", "payment_plan", "payment_plan_occurrence"} {
		if x.count(`SELECT COUNT(*) FROM core.events WHERE matter_id=$1 AND record_type=$2`, matter, rt) == 0 {
			t.Fatalf("setup wrote no %s event on the matter", rt)
		}
	}
	if x.count(`SELECT COUNT(*) FROM core.events WHERE matter_id=$1 AND record_type='trust_entry'`, matter) == 0 {
		t.Fatal("setup wrote no trust entry event for the installment paid into trust")
	}
	planEvents := x.count(`SELECT COUNT(*) FROM core.events WHERE matter_id=$1 AND record_type IN ('payment_plan','payment_plan_occurrence')`, matter)

	bot := func(module string) *client {
		b := newClient(t, x.srv.URL)
		b.bearer = x.rt.Last(module).Secrets["togavsu_api_token"]
		return b
	}
	peek, peekpay, peekbooks := bot("peek"), bot("peekpay"), bot("peekbooks")
	// count tallies a listing's money entries, its plan entries and its other entries.
	// Trust ledger entries count as money: they carry the installment's amount.
	count := func(rows []map[string]any) (money, plans, other int) {
		for _, row := range rows {
			rt, _ := row["record_type"].(string)
			switch {
			case strings.HasPrefix(rt, "trust"):
				money++
			case rt == "payment_plan" || rt == "payment_plan_occurrence":
				money++
				plans++
			case moneyRecordTypes[rt]:
				money++
			default:
				other++
			}
		}
		return money, plans, other
	}
	timeline := func(c *client) []map[string]any {
		t.Helper()
		return items(t, c.must(http.StatusOK, "GET", "/api/v1/matters/"+matter+"/timeline", nil))
	}

	// installment is the paid installment's amount as a summary writes it.
	const installment = "300.00"
	noAmount := func(t *testing.T, rows []map[string]any) {
		t.Helper()
		for _, row := range rows {
			if summary, _ := row["summary"].(string); strings.Contains(summary, installment) {
				t.Fatalf("%v entry shows the installment amount: %q", row["record_type"], summary)
			}
		}
	}
	t.Run("module without payments:read", func(t *testing.T) {
		rows := timeline(peek)
		money, _, other := count(rows)
		if money != 0 {
			t.Fatalf("timeline showed %d money or trust entries to a module without payments:read or trust:read", money)
		}
		if other == 0 {
			t.Fatal("timeline hid the matter's other entries")
		}
		noAmount(t, rows)
	})
	t.Run("module with payments:read and no viewer", func(t *testing.T) {
		// With no delegated viewer, a module reads a payment or trust entry only with
		// books:read as well (getPayment, getTrustEntry), and a plan only through a viewer
		// (getPaymentPlan), so this token sees no money entries at all.
		rows := timeline(peekpay)
		money, _, other := count(rows)
		if money != 0 || other == 0 {
			t.Fatalf("money entries %d (want 0) to a viewerless module without books:read, other %d", money, other)
		}
		noAmount(t, rows)
	})
	t.Run("module with payments, trust and books read and no viewer", func(t *testing.T) {
		rows := timeline(peekbooks)
		money, plans, other := count(rows)
		payments, trustRows := 0, 0
		for _, row := range rows {
			switch rt, _ := row["record_type"].(string); {
			case rt == "payment":
				payments++
			case strings.HasPrefix(rt, "trust"):
				trustRows++
			}
		}
		if plans != 0 || payments == 0 || trustRows == 0 || other == 0 {
			t.Fatalf("plan entries %d (want 0), payments %d, trust %d, money %d, other %d", plans, payments, trustRows, money, other)
		}
	})
	t.Run("staff session", func(t *testing.T) {
		rows := timeline(x.staff)
		money, plans, other := count(rows)
		trustRows := 0
		for _, row := range rows {
			if rt, _ := row["record_type"].(string); rt == "trust_entry" {
				trustRows++
			}
		}
		if trustRows == 0 {
			t.Fatal("staff timeline shows no trust entry")
		}
		if plans != planEvents || money <= plans || other == 0 {
			t.Fatalf("staff plan entries %d of %d, money %d, other %d", plans, planEvents, money, other)
		}
	})
	t.Run("public step cannot read financial history", func(t *testing.T) {
		p := domain.Principal{Source: domain.SourceModule, ModuleID: "peekpay", Roles: []domain.Role{domain.RoleStaff}, Scopes: []string{"events:read", "payments:read", "trust:read", "books:read"}, PublicWorkflowID: "synthetic-public-step"}
		for _, kind := range []string{"payment", "payment_plan", "payment_plan_occurrence", "trust_entry"} {
			if x.app.moneyEventReadable(ctx, p, domain.Event{RecordType: kind, MatterID: domain.ID(matter)}) {
				t.Errorf("public step read %s", kind)
			}
		}
	})
	t.Run("activity feed", func(t *testing.T) {
		staff := x.principal(x.staff)
		feed := func(module string, b *client) []map[string]any {
			t.Helper()
			ct, err := x.app.Modules.IssueContext(ctx, staff, module, domain.ID(matter))
			if err != nil {
				t.Fatal(err)
			}
			r := b.do("GET", "/api/v1/events?matter_id="+matter+"&limit=200", nil, modules.ContextHeader, ct.Token)
			if r.code != http.StatusOK {
				t.Fatalf("%s events: %d %s", module, r.code, r.body)
			}
			return items(t, r)
		}
		peekFeed := feed("peek", peek)
		if money, plans, other := count(peekFeed); money != 0 || plans != 0 || other == 0 {
			t.Fatalf("feed through a staff viewer, no payments:read or trust:read: money %d plans %d other %d", money, plans, other)
		}
		noAmount(t, peekFeed)
		if _, plans, _ := count(feed("peekpay", peekpay)); plans != planEvents {
			t.Fatalf("feed through a staff viewer with payments:read: plan entries %d of %d", plans, planEvents)
		}
		// The Activities screen's own reader, for the same delegated principal.
		delegated := domain.Principal{UserID: staff.UserID, Roles: staff.Roles, Source: domain.SourceModule, ModuleID: "peek",
			Scopes: []string{"events:read", "matters:read"}}
		view, err := x.app.Practice.Activity(ctx, delegated, practice.ActivityQuery{})
		if err != nil {
			t.Fatal(err)
		}
		staffView, err := x.app.Practice.Activity(ctx, staff, practice.ActivityQuery{})
		if err != nil {
			t.Fatal(err)
		}
		plansIn := func(v practice.ActivityView) int {
			n := 0
			for _, group := range v.Groups {
				for _, row := range group.Rows {
					if row.MatterID == domain.ID(matter) && (row.RecordType == "payment_plan" || row.RecordType == "payment_plan_occurrence") {
						n++
					}
				}
			}
			return n
		}
		if n := plansIn(view); n != 0 {
			t.Fatalf("Activities showed %d plan entries without payments:read", n)
		}
		if n := plansIn(staffView); n != planEvents {
			t.Fatalf("staff Activities plan entries %d of %d", n, planEvents)
		}
	})
}
