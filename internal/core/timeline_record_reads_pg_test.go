package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// TestTimelineEntriesFollowTheirRecordPage: every money and books entry on a matter
// timeline shows its amount and record id only to a reader who could open that record's
// own page. A reader who can't sees the entry withheld: still listed, with no action,
// record type, record id or amount. Each entry type is checked for a module with
// events:read and matters:read only, for a module holding every read scope and books:read with no viewer (it
// reads payments, invoices, expenses and trust entries as the books reader, and nothing
// whose page needs a delegated viewer), for both modules through a staff viewer, and for
// a staff session.
func TestTimelineEntriesFollowTheirRecordPage(t *testing.T) {
	g := fake.NewLawPay()
	x := newExt(t, func(c *Config) { c.LawPayGateway = func(string, string) adapters.LawPay { return g } })
	ctx := context.Background()
	x.trustKey("Timeline record key", x.priv.Public().(ed25519.PublicKey))
	const allReads = "  - scope: payments:read\n  - scope: invoices:read\n  - scope: expenses:read\n  - scope: time:read\n" +
		"  - scope: trust:read\n  - scope: books:read\n"
	for id, extra := range map[string]string{"peek": "", "peekall": allReads} {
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
	matter, contact := x.matter("Timeline Records Estate", "timeline.records@client.example", nil)

	// One record of every money and books kind on the matter.
	x.timeEntry(matter, 10, 200_00)
	invoice := str(t, items(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0], "id")
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/approve", nil)
	total := int64(x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/send", map[string]any{"deliver": "file"}).json["total_cents"].(float64))
	payment := str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": contact, "matter_id": matter, "amount_cents": total, "destination": "operating", "method": "check", "invoice_id": invoice,
	}).json, "id")
	x.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+payment+"/refunds", map[string]any{
		"amount_cents": 10_00, "reason": "courtesy credit", "status": "completed",
	})
	expType := str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/expense-types", map[string]any{"name": "Timeline copy fee"}).json, "id")
	x.staff.must(http.StatusCreated, "POST", "/api/v1/expenses", map[string]any{
		"matter_id": matter, "amount_cents": 31_00, "description": "Certified copies", "incurred_on": time.Now().UTC().Format("2006-01-02"), "expense_type_id": expType,
	})
	x.atty.must(http.StatusCreated, "POST", "/api/v1/timers", map[string]any{"matter_id": matter})
	x.staff.must(http.StatusCreated, "POST", "/api/v1/fee-agreements", map[string]any{
		"matter_id": matter, "fee_type": "flat", "amount_cents": 2_500_00, "services_description": "Estate administration"})
	x.admin.must(http.StatusCreated, "POST", "/api/v1/trust-replenishment-requests", map[string]any{
		"matter_id": matter, "client_id": contact, "amount_requested_cents": 400_00, "message": "Please fund the retainer",
	})
	// A second invoice stays sent and unread, for the client's timeline read below.
	x.timeEntry(matter, 3, 200_00)
	unread := str(t, items(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0], "id")
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+unread+"/approve", nil)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+unread+"/send", map[string]any{"deliver": "file"})
	c := pmsClient(t, x.fin, contact, "timeline.records@client.example")
	authorized(t, x.fin, c, matter, map[string]any{"interval": "week", "installment_count": 2, "total_cents": 60000})
	g.AdvanceDays(2)
	if _, err := x.app.Billing.PollPlans(ctx); err != nil {
		t.Fatal(err)
	}

	// The records each entry type names, from the matter's events.
	ids := map[string]map[string]bool{}
	rows, err := x.app.Pool.QueryContext(ctx, `SELECT record_type, record_id FROM core.events WHERE matter_id=$1`, matter)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var rt, id string
		if err := rows.Scan(&rt, &id); err != nil {
			t.Fatal(err)
		}
		probe := domain.Event{RecordType: rt, RecordID: domain.ID(id), MatterID: domain.ID(matter)}
		if _, guarded := x.app.recordPageFor(probe); guarded {
			if ids[rt] == nil {
				ids[rt] = map[string]bool{}
			}
			ids[rt][id] = true
		}
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	// viewerOnly are the entry types whose page needs a delegated viewer.
	viewerOnly := map[string]bool{"payment_refund": true, "payment_plan": true, "payment_plan_occurrence": true,
		"time_entry": true, "timer": true, "fee_agreement": true, "trust_replenishment": true}
	for _, rt := range []string{"payment", "payment_refund", "payment_plan", "payment_plan_occurrence", "invoice", "expense",
		"time_entry", "timer", "fee_agreement", "trust_entry", "trust_replenishment"} {
		if len(ids[rt]) == 0 {
			t.Fatalf("setup wrote no %s event on the matter", rt)
		}
	}

	bot := func(module string) *client {
		b := newClient(t, x.srv.URL)
		b.bearer = x.rt.Last(module).Secrets["togavsu_api_token"]
		return b
	}
	staff := x.principal(x.staff)
	viewer := func(module string) []string {
		ct, err := x.app.Modules.IssueContext(ctx, staff, module, domain.ID(matter))
		if err != nil {
			t.Fatal(err)
		}
		return []string{modules.ContextHeader, ct.Token}
	}
	type reading struct {
		name    string
		c       *client
		headers []string
		sees    func(rt string) bool
	}
	// A timer's page opens only for the timer's owner, the attorney here.
	notTimer := func(rt string) bool { return rt != "timer" }
	readers := []reading{
		{"staff session", x.staff, nil, notTimer},
		{"attorney session, the timer's owner", x.atty, nil, func(string) bool { return true }},
		{"module with no money scope", bot("peek"), nil, func(string) bool { return false }},
		{"module with every read scope and no viewer", bot("peekall"), nil, func(rt string) bool { return !viewerOnly[rt] }},
		// A fee agreement's page needs only matters:read, which every module here holds.
		{"module with no money scope through a staff viewer", bot("peek"), viewer("peek"), func(rt string) bool { return rt == "fee_agreement" }},
		{"module with every read scope through a staff viewer", bot("peekall"), viewer("peekall"), notTimer},
	}
	staffRows := -1
	for _, rd := range readers {
		r := rd.c.do("GET", "/api/v1/matters/"+matter+"/timeline", nil, rd.headers...)
		if r.code != http.StatusOK {
			t.Fatalf("%s: timeline %d %s", rd.name, r.code, r.body)
		}
		listed := items(t, r)
		shown := map[string]bool{}
		for _, row := range listed {
			if id, _ := row["record_id"].(string); id != "" {
				shown[id] = true
			}
			if rt, _ := row["record_type"].(string); rt == "" {
				if summary, _ := row["summary"].(string); summary != "Billing activity" || row["action"] != "" {
					t.Fatalf("%s: withheld entry carries %v", rd.name, row)
				}
			}
		}
		if rd.name == "staff session" {
			staffRows = len(listed)
		}
		for rt, set := range ids {
			t.Run(rd.name+"/"+rt, func(t *testing.T) {
				for id := range set {
					switch {
					case rd.sees(rt) && !shown[id]:
						t.Fatalf("%s %s is withheld from a reader who can open its page", rt, id)
					case !rd.sees(rt) && (shown[id] || strings.Contains(r.body, id)):
						t.Fatalf("%s %s is shown to a reader who can't open its page", rt, id)
					}
				}
			})
		}
		// Withheld entries stay listed: every reader gets the same number of entries.
		if staffRows >= 0 && len(listed) != staffRows {
			t.Fatalf("%s: %d entries, staff %d", rd.name, len(listed), staffRows)
		}
	}
	// The client's timeline lists the sent invoice without opening it: the invoice stays
	// sent, with no viewed event.
	if r := c.do("GET", "/api/v1/matters/"+matter+"/timeline", nil); r.code != http.StatusOK || !strings.Contains(r.body, unread) {
		t.Fatalf("client timeline %d: %s", r.code, r.body)
	}
	if got := str(t, x.atty.must(http.StatusOK, "GET", "/api/v1/invoices/"+unread, nil).json, "status"); got != "sent" {
		t.Fatalf("client timeline read marked the invoice %s", got)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.events WHERE record_id=$1 AND action='invoice.viewed'`, unread); n != 0 {
		t.Fatalf("client timeline read wrote %d invoice.viewed events", n)
	}
	// Amounts: the refund, expense and fee agreement amounts appear nowhere for the
	// module with events:read only.
	body := bot("peek").must(http.StatusOK, "GET", "/api/v1/matters/"+matter+"/timeline", nil).body
	for _, amount := range []string{"10.00", "31.00", "2,500.00", "2500.00", "400.00", "300.00"} {
		if strings.Contains(body, amount) {
			t.Fatalf("timeline shows %s to a module with events:read only", amount)
		}
	}
}
