package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"golang.org/x/net/html"
)

// Invoice autopay (batch 3 PRD 5.7) on the composed core against the LawPay fake.

const (
	apClientEmail = "avery.sample@example.test"
	apCapCents    = 200000 // $2,000
)

// autopayRig is a matter whose client paid a trust deposit with the autopay box ticked.
type autopayRig struct {
	f         *fin
	g         *fake.LawPay
	matter    string
	contact   string
	client    *client
	autopayID string
	sourceTx  string
}

func newAutopayRig(t *testing.T) *autopayRig {
	t.Helper()
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", apClientEmail, nil)
	c := pmsClient(t, f, contact, apClientEmail)
	r := &autopayRig{f: f, g: g, matter: matter, contact: contact, client: c}
	r.autopayID, r.sourceTx = r.pay(t, c, matter, apCapCents)
	return r
}

// pay is the client's deposit with the box ticked, using the cap and words the pay page
// was given.
func (r *autopayRig) pay(t *testing.T, c *client, matter string, capCents int64) (autopayID, tx string) {
	t.Helper()
	init := c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter})
	offer, _ := init.json["autopay"].(map[string]any)
	if offer == nil || offer["offered"] != true || num(t, offer, "default_cap_cents") != 500000 {
		t.Fatalf("autopay offer: %s", init.body)
	}
	text := str(t, offer, "authorization_text")
	if strings.Contains(text, "{firm_name}") || !strings.Contains(text, "up to the limit I set per invoice") {
		t.Fatalf("authorization text: %q", text)
	}
	res := c.must(http.StatusOK, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": str(t, init.json, "session_token"),
		"amount_cents": 10000, "autopay": true, "autopay_cap_cents": capCents, "autopay_authorization_text": text})
	autopayID = str(t, res.json, "autopay_id")
	tx = str(t, res.json, "lawpay_transaction_id")
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND source_charge_id=$2 AND cap_cents=$3 AND authorization_text=$4 AND status='active' AND client_user_id <> ''`,
		autopayID, tx, capCents, text) != 1 {
		t.Fatalf("autopay row missing for %s", res.body)
	}
	return autopayID, tx
}

// invoice drafts, approves and sends an invoice of increments tenths of an hour at rate.
func (r *autopayRig) invoice(t *testing.T, matter string, increments int, rate int64) (id, due string) {
	t.Helper()
	r.f.timeEntry(matter, increments, rate)
	id = items(t, r.f.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0]["id"].(string)
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/approve", nil)
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/send", map[string]any{"deliver": "file"})
	if err := r.f.app.Pool.QueryRow(`SELECT body::json->>'due_on' FROM core.billing_records WHERE kind='invoice' AND id=$1`, id).Scan(&due); err != nil || due == "" {
		t.Fatalf("due date of %s: %q %v", id, due, err)
	}
	return id, due
}

func (r *autopayRig) scheduled(t *testing.T) []adapters.Recurring {
	t.Helper()
	var out []adapters.Recurring
	for _, id := range r.g.RecurringIDs() {
		rec, err := r.g.GetScheduled(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, rec)
	}
	return out
}

func (r *autopayRig) charge(t *testing.T, invoice string) (id, scheduledID, status string, amount int64) {
	t.Helper()
	err := r.f.app.Pool.QueryRow(`SELECT id, scheduled_id, status, amount_cents FROM core.invoice_autopay_charges WHERE invoice_id=$1 ORDER BY created_at DESC, id DESC LIMIT 1`, invoice).
		Scan(&id, &scheduledID, &status, &amount)
	if err != nil {
		t.Fatalf("charge for %s: %v", invoice, err)
	}
	return
}

// reach moves the fake's clock to noon UTC on day, so a charge due then runs.
func (r *autopayRig) reach(t *testing.T, day string) {
	t.Helper()
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatal(err)
	}
	r.g.SetNow(d.Add(12 * time.Hour))
}

func (r *autopayRig) poll(t *testing.T) {
	t.Helper()
	if err := r.f.app.Billing.PollAutopay(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (r *autopayRig) events(action string) int {
	return r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='event' AND body LIKE '%' || $1 || '%'`, `"`+action+`"`)
}

// unfold joins quoted-printable soft line breaks and line ends in each message body, so a
// phrase can be matched across them.
func unfold(msgs []smtpMsg) []smtpMsg {
	out := make([]smtpMsg, len(msgs))
	for i, m := range msgs {
		m.Data = strings.NewReplacer("=\r\n", "", "=\n", "", "\r\n", " ", "\n", " ").Replace(m.Data)
		out[i] = m
	}
	return out
}

func mailWith(msgs []smtpMsg, text string) bool {
	for _, m := range msgs {
		if strings.Contains(m.Data, text) {
			return true
		}
	}
	return false
}

// TestAutopayPLN10SchedulesUnderTheCapAndEmailsOverIt is PLN-10.
func TestAutopayPLN10SchedulesUnderTheCapAndEmailsOverIt(t *testing.T) {
	r := newAutopayRig(t)
	if r.g.RecurringCalls["ScheduleFromCharge"] != 0 {
		t.Fatal("paying scheduled a charge")
	}
	inv, due := r.invoice(t, r.matter, 25, 300_00) // 2.5 hours at $300 is $750
	if r.g.RecurringCalls["ScheduleFromCharge"] != 1 {
		t.Fatalf("schedule calls %v", r.g.RecurringCalls)
	}
	recs := r.scheduled(t)
	if len(recs) != 1 || recs[0].AmountCents != 75000 || recs[0].Schedule.Start != due || recs[0].MaxOccurrences != 1 || recs[0].Status != adapters.RecurringActive {
		t.Fatalf("scheduled %+v, due %s", recs, due)
	}
	if r.g.RecurringToken(recs[0].ID) != fake.CardToken {
		t.Fatal("not scheduled from the source charge")
	}
	_, sid, status, amount := r.charge(t, inv)
	if sid != recs[0].ID || status != "scheduled" || amount != 75000 {
		t.Fatalf("charge row %s %s %d", sid, status, amount)
	}
	if r.events("payments.autopay_scheduled") != 1 {
		t.Fatal("no payments.autopay_scheduled event")
	}
	page := r.f.atty.must(http.StatusOK, "GET", "/billing/invoices/"+inv, nil)
	if !strings.Contains(page.body, "Autopay on "+due) {
		t.Fatal("invoice page doesn't show the autopay date")
	}

	// $2,500 is over the $2,000 limit: nothing is scheduled and both people are told.
	big, _ := r.invoice(t, r.matter, 25, 1000_00)
	if r.g.RecurringCalls["ScheduleFromCharge"] != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, big) != 0 {
		t.Fatal("over-limit invoice was scheduled")
	}
	var number string
	if err := r.f.app.Pool.QueryRow(`SELECT number FROM core.invoices WHERE id=$1`, big).Scan(&number); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{apClientEmail, attyEmail} {
		if !mailWith(r.f.smtp.to(to), "Invoice "+number+" is over the autopay limit") {
			t.Fatalf("no over-limit email to %s", to)
		}
	}
}

// TestAutopayPLN11FollowsTheInvoice is PLN-11: a credit reschedules for the new balance,
// a payment by hand cancels, and a void cancels.
func TestAutopayPLN11FollowsTheInvoice(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	_, first, _, _ := r.charge(t, inv)

	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/write-off", map[string]any{"amount_cents": 25000, "reason": "Synthetic courtesy credit"})
	if rec, _ := r.g.GetScheduled(context.Background(), first); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("old charge %s", rec.Status)
	}
	_, second, status, amount := r.charge(t, inv)
	rec, _ := r.g.GetScheduled(context.Background(), second)
	if second == first || status != "scheduled" || amount != 50000 || rec.AmountCents != 50000 || rec.Schedule.Start != due {
		t.Fatalf("rescheduled %s %s %d %+v", second, status, amount, rec)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='cancelled'`, inv) != 1 {
		t.Fatal("first charge not marked cancelled")
	}

	// Paying by hand before the date cancels the charge.
	r.f.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": r.contact, "matter_id": r.matter, "amount_cents": 50000,
		"destination": "operating", "method": "check", "invoice_id": inv})
	if rec, _ := r.g.GetScheduled(context.Background(), second); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("charge after manual payment %s", rec.Status)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv) != 0 || r.g.RecurringCalls["ScheduleFromCharge"] != 2 {
		t.Fatal("paid invoice still scheduled")
	}

	// A void cancels too.
	voided, _ := r.invoice(t, r.matter, 10, 300_00)
	_, sid, _, _ := r.charge(t, voided)
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+voided+"/void", map[string]any{"reason": "Synthetic mistake"})
	if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("charge after void %s", rec.Status)
	}
}

// TestAutopayPLN12RecordsThePaidCharge is PLN-12: the paid charge is a trust deposit,
// recorded once by its transaction id, and applied by the system only with the setting on.
func TestAutopayPLN12RecordsThePaidCharge(t *testing.T) {
	for _, apply := range []bool{true, false} {
		name := "deposit_only"
		if apply {
			name = "applied"
		}
		t.Run(name, func(t *testing.T) {
			r := newAutopayRig(t)
			if apply {
				r.f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": true})
			}
			inv, due := r.invoice(t, r.matter, 25, 300_00)
			charge, sid, _, _ := r.charge(t, inv)
			r.poll(t) // not due yet
			if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE status='scheduled'`) != 1 {
				t.Fatal("poll before the date changed the charge")
			}
			r.reach(t, due)
			r.poll(t)
			var tx, payment string
			if err := r.f.app.Pool.QueryRow(`SELECT lawpay_transaction_id, payment_id FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid'`, charge).Scan(&tx, &payment); err != nil {
				t.Fatal(err)
			}
			if r.f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND reference_number=$2 AND source='lawpay' AND status='completed' AND amount_cents=75000 AND matter_id=$3`, payment, tx, r.matter) != 1 {
				t.Fatal("deposit payment missing")
			}
			if r.f.count(`SELECT count(*) FROM core.trust_ledger WHERE id=(SELECT trust_entry_id FROM core.payments WHERE id=$1)`, payment) != 1 {
				t.Fatal("trust deposit missing")
			}
			sys := string(domain.SystemUserID)
			if r.f.count(`SELECT count(*) FROM core.audit_log WHERE entity_id=$1 AND actor_id=$2`, payment, sys) == 0 ||
				r.f.count(`SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay_charge' AND entity_id=$1 AND field='status' AND new_value='paid'`, charge) != 1 {
				t.Fatal("deposit not in the audit log")
			}
			applied := r.f.count(`SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay_charge' AND entity_id=$1 AND field='applied_payment_id' AND actor_id=$2`, charge, sys)
			var balance int64
			if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents FROM core.invoices WHERE id=$1`, inv).Scan(&balance); err != nil {
				t.Fatal(err)
			}
			if apply && (applied != 1 || balance != 0) || !apply && (applied != 0 || balance != 75000) {
				t.Fatalf("apply=%v: applied %d, balance %d", apply, applied, balance)
			}
			if apply && r.f.count(`SELECT count(*) FROM core.audit_log WHERE reason LIKE '%autopay ' || $1 || '%' AND actor_id=$2 AND entity <> 'invoice_autopay_charge'`, r.autopayID, sys) == 0 {
				t.Fatal("application not audited with the autopay id")
			}

			// A second read and a webhook naming the charge write nothing more.
			payments := r.f.count(`SELECT count(*) FROM core.payments`)
			r.poll(t)
			hookPMS(t, r.f, []byte(`{"data":{"id":"`+sid+`","status":"PAID"}}`))
			if r.f.count(`SELECT count(*) FROM core.payments`) != payments || r.f.count(`SELECT count(*) FROM core.payments WHERE reference_number=$1`, tx) != 1 {
				t.Fatal("paid charge recorded twice")
			}
		})
	}
}

// TestAutopayFailedChargeStaysFailed is PRD 5.7's failure rule: both people are emailed,
// the invoice stays open and nothing tries again.
func TestAutopayFailedChargeStaysFailed(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, _ := r.charge(t, inv)
	r.g.OccurrenceOutcomes(sid, fake.Decline)
	r.reach(t, due)
	hookPMS(t, r.f, []byte(`{"data":{"id":"`+sid+`","status":"FAILED"}}`)) // the webhook reads it from LawPay
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND failure_reason <> ''`, charge) != 1 {
		t.Fatal("charge not failed")
	}
	if r.events("payments.autopay_failed") != 1 {
		t.Fatal("no payments.autopay_failed event")
	}
	var number string
	var balance int64
	if err := r.f.app.Pool.QueryRow(`SELECT number, balance_due_cents FROM core.invoices WHERE id=$1`, inv).Scan(&number, &balance); err != nil || balance != 75000 {
		t.Fatalf("invoice %d %v", balance, err)
	}
	for _, to := range []string{apClientEmail, attyEmail} {
		if !mailWith(r.f.smtp.to(to), "Autopay for invoice "+number+" didn") {
			t.Fatalf("no failure email to %s", to)
		}
	}
	// With autopay deposits not applied to invoices (the default), a retry that goes
	// through doesn't pay the invoice, so neither email may say it does.
	if mailWith(unfold(r.f.smtp.to(apClientEmail)), "nothing more to do") || !mailWith(unfold(r.f.smtp.to(apClientEmail)), "contact the firm before you pay another way") {
		t.Fatalf("client failure email promises a retry pays the invoice: %q", unfold(r.f.smtp.to(apClientEmail)))
	}
	if mailWith(unfold(r.f.smtp.to(attyEmail)), "still pays the invoice") || !mailWith(unfold(r.f.smtp.to(attyEmail)), "doesn't pay the invoice until you apply it") {
		t.Fatalf("attorney failure email promises a retry pays the invoice: %q", unfold(r.f.smtp.to(attyEmail)))
	}
	mails := len(r.f.smtp.messages())
	r.poll(t)
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	if len(r.f.smtp.messages()) != mails || r.events("payments.autopay_failed") != 1 || r.g.RecurringCalls["ScheduleFromCharge"] != 1 {
		t.Fatal("failed charge was retried or reported again")
	}
}

// TestAutopayPLN14APIAndMCP is PLN-14 for autopay: list, get and stop through the API and
// MCP tools, scopes, walls, a client's own view, and no authorization by token or staff.
func TestAutopayPLN14APIAndMCP(t *testing.T) {
	r := newAutopayRig(t)
	f := r.f
	inv, _ := r.invoice(t, r.matter, 25, 300_00)
	_, sid, _, _ := r.charge(t, inv)

	list := f.atty.must(http.StatusOK, "GET", "/api/v1/invoice-autopay?matter_id="+r.matter, nil)
	rows := items(t, list)
	if len(rows) != 1 || rows[0]["id"] != r.autopayID || num(t, rows[0], "cap_cents") != apCapCents {
		t.Fatalf("list: %s", list.body)
	}
	got := f.atty.must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+r.autopayID, nil)
	if !strings.Contains(got.body, sid) || !strings.Contains(got.body, "Sample v. Placeholder") {
		t.Fatalf("get: %s", got.body)
	}
	viaMCP := mcpCall(f.atty, "list_invoice_autopay", map[string]any{"query": map[string]any{"matter_id": r.matter}})
	if !strings.Contains(viaMCP.body, r.autopayID) || strings.Contains(viaMCP.body, `"isError":true`) {
		t.Fatalf("MCP list: %s", viaMCP.body)
	}
	if call := mcpCall(f.atty, toolName(t, "GET", "/api/v1/invoice-autopay/{autopay_id}"), map[string]any{"path": map[string]any{"autopay_id": r.autopayID}}); !strings.Contains(call.body, sid) {
		t.Fatalf("MCP get: %s", call.body)
	}

	// The client sees their own autopay; another client sees nothing.
	r.client.must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+r.autopayID, nil)
	other, otherContact := f.matter("Placeholder estate", "riley.placeholder@example.test", nil)
	_ = other
	stranger := pmsClient(t, f, otherContact, "riley.placeholder@example.test")
	if res := stranger.do("GET", "/api/v1/invoice-autopay/"+r.autopayID, nil); res.code != http.StatusNotFound {
		t.Fatalf("other client get: %d", res.code)
	}
	if res := stranger.must(http.StatusOK, "GET", "/api/v1/invoice-autopay", nil); strings.Contains(res.body, r.autopayID) {
		t.Fatal("other client listed the autopay")
	}

	// Scopes: read lists, write stops.
	token := func(owner string, scopes ...string) *client {
		tok := f.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "autopay agent", "owner_user_id": owner, "scopes": scopes})
		c := newClient(t, f.srv.URL)
		c.bearer = str(t, tok.json, "secret")
		return c
	}
	reader := token(f.attyID, "payments:read")
	reader.must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+r.autopayID, nil)
	if res := reader.do("POST", "/api/v1/invoice-autopay/"+r.autopayID+"/stop", nil); res.code != http.StatusForbidden {
		t.Fatalf("stop without payments:write: %d", res.code)
	}
	if res := token(f.attyID, "matters:read").do("GET", "/api/v1/invoice-autopay", nil); res.code != http.StatusForbidden {
		t.Fatalf("list without payments:read: %d", res.code)
	}

	// An agent token or a staff user can't authorize autopay, and neither can a module
	// acting for the client or a token the client holds; nothing is charged.
	charges := r.g.ChargeCalls
	agent := token(f.attyID, "payments:write", "trust:write", "payments:read")
	for _, who := range []*client{agent, f.staff} {
		if res := who.do("POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": r.matter}); res.code != http.StatusForbidden {
			t.Fatalf("non-client init: %d %s", res.code, res.body)
		}
		body := map[string]any{"token_id": fake.CardToken, "session_token": "synthetic", "amount_cents": 100, "autopay": true, "autopay_cap_cents": 100000, "autopay_authorization_text": "I agree"}
		if res := who.do("POST", "/api/v1/portal/pay", body); res.code == http.StatusOK {
			t.Fatalf("authorized by a non-client: %s", res.body)
		}
	}
	ctx := context.Background()
	session := portalInit(t, r.client, r.matter, nil)
	text := str(t, r.client.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": r.matter}).json, "autopay", "authorization_text")
	cp := testkit.Caller(t, f.app.Identity, r.client.kit()).Principal
	viaModule, viaToken := cp, cp
	viaModule.SessionID, viaModule.ModuleID = "", "client-portal"
	viaToken.SessionID, viaToken.TokenID = "", domain.ID(f.attyID)
	capCents := domain.Cents(100000)
	amount := domain.Cents(100)
	for _, p := range []domain.Principal{viaModule, viaToken} {
		_, err := f.app.Billing.PortalPay(ctx, p, billing.PayInput{TokenID: fake.CardToken, SessionToken: session, AmountCents: &amount,
			Autopay: true, AutopayCapCents: &capCents, AutopayAuthorizationText: text})
		if err == nil || !strings.Contains(err.Error(), "Only the client can turn on autopay") {
			t.Fatalf("module or token authorized autopay: %v", err)
		}
	}
	if r.g.ChargeCalls != charges || f.count(`SELECT count(*) FROM core.invoice_autopay`) != 1 {
		t.Fatal("a non-client authorization charged or saved autopay")
	}

	// A wall the staff user is outside hides the autopay from them.
	if err := f.app.Practice.SetWall(context.Background(), domain.SystemPrincipal(), domain.ID(r.matter), []domain.ID{domain.ID(f.attyID)}); err != nil {
		t.Fatal(err)
	}
	if res := f.staff.do("GET", "/api/v1/invoice-autopay/"+r.autopayID, nil); res.code != http.StatusNotFound {
		t.Fatalf("walled get: %d", res.code)
	}
	if res := f.staff.must(http.StatusOK, "GET", "/api/v1/invoice-autopay", nil); strings.Contains(res.body, r.autopayID) {
		t.Fatal("walled autopay listed")
	}
	if res := f.staff.do("POST", "/api/v1/invoice-autopay/"+r.autopayID+"/stop", nil); res.code != http.StatusNotFound {
		t.Fatalf("walled stop: %d", res.code)
	}
	if res := f.staff.do("GET", "/billing/autopay/"+r.autopayID, nil); res.code != http.StatusNotFound {
		t.Fatalf("walled page: %d", res.code)
	}

	// Stop through MCP with a write token cancels the scheduled charge at LawPay.
	stopper := token(f.attyID, "payments:write", "payments:read")
	call := mcpCall(stopper, "stop_invoice_autopay", map[string]any{"path": map[string]any{"autopay_id": r.autopayID}})
	if strings.Contains(call.body, `"isError":true`) || !strings.Contains(call.body, "stopped") {
		t.Fatalf("MCP stop: %s", call.body)
	}
	if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("scheduled charge %s after stop", rec.Status)
	}
	if r.events("invoice_autopay.stopped") != 1 || f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='stopped' AND stopped_at IS NOT NULL`, r.autopayID) != 1 {
		t.Fatal("stop not recorded")
	}
	// A later invoice schedules nothing.
	r.invoice(t, r.matter, 5, 300_00)
	if r.g.RecurringCalls["ScheduleFromCharge"] != 1 {
		t.Fatal("stopped autopay scheduled a charge")
	}
}

// TestAutopayAuditKeepsTheWall: the autopay authorization and its charges are written to
// the shared audit ledger with the client's IP and cap. The audit API and the MCP audit
// tool show them to administrators regardless of matter wall.
func TestAutopayAuditKeepsTheWall(t *testing.T) {
	r := newAutopayRig(t)
	f := r.f
	inv, _ := r.invoice(t, r.matter, 25, 300_00)
	chargeID, _, _, _ := r.charge(t, inv)
	ctx := context.Background()
	for _, id := range []string{r.autopayID, chargeID} {
		if f.count(`SELECT count(*) FROM core.audit_log WHERE entity_id = $1`, id) == 0 {
			t.Fatalf("no audit row for %s", id)
		}
	}
	reads := func() map[string]string {
		out := map[string]string{
			"autopay API": f.admin.must(http.StatusOK, "GET", "/api/v1/audit-log?entity_type=invoice_autopay&entity_id="+r.autopayID, nil).body,
			"charge API":  f.admin.must(http.StatusOK, "GET", "/api/v1/audit-log?entity_type=invoice_autopay_charge&entity_id="+chargeID, nil).body,
			"whole API":   f.admin.must(http.StatusOK, "GET", "/api/v1/audit-log", nil).body,
		}
		call := mcpCall(f.admin, "listAuditLog", map[string]any{})
		if strings.Contains(call.body, `"isError":true`) {
			t.Fatalf("MCP audit log: %s", call.body)
		}
		out["MCP"] = call.body
		return out
	}

	// On the wall: the admin sees both records.
	if err := f.app.Practice.SetWall(ctx, domain.SystemPrincipal(), domain.ID(r.matter), []domain.ID{domain.ID(f.adminID), domain.ID(f.attyID)}); err != nil {
		t.Fatal(err)
	}
	for where, body := range reads() {
		// Each charge row names its autopay; the autopay's own rows don't name the charge.
		if !strings.Contains(body, r.autopayID) || (where != "autopay API" && !strings.Contains(body, chargeID)) {
			t.Fatalf("admin on the wall misses the autopay audit rows at %s: %.600s", where, body)
		}
	}

	// Outside the wall: administrators retain full audit access.
	if err := f.app.Practice.SetWall(ctx, domain.SystemPrincipal(), domain.ID(r.matter), []domain.ID{domain.ID(f.attyID)}); err != nil {
		t.Fatal(err)
	}
	for where, body := range reads() {
		if !strings.Contains(body, r.autopayID) || (where != "autopay API" && !strings.Contains(body, chargeID)) {
			t.Fatalf("admin outside the wall misses audit rows at %s: %.600s", where, body)
		}
	}
}

// TestProcessorInitAuditKeepsTheWall: a processor initialization's audit rows carry its
// matter, contact, amount and autopay flag. The audit API and the MCP audit tool show them
// to an administrator regardless of matter wall.
func TestProcessorInitAuditKeepsTheWall(t *testing.T) {
	x := newExt(t)
	f := x.fin
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.core_trust_account", map[string]any{"value": f.account})
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("pay-proc", &recordingProcessor{})
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extProcessorManifest))); problem != "" {
		t.Fatalf("install pay-proc: %s", problem)
	}
	x.approveOnTab("pay-proc")
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "pay-proc"})
	matter, contact := f.matter("Sample v. Placeholder", apClientEmail, nil)
	c := pmsClient(t, f, contact, apClientEmail)
	init := c.must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", map[string]any{"processor_module_id": "pay-proc", "contact_id": contact,
		"matter_id": matter, "amount_cents": 12345, "destination": "trust", "trust_account_id": f.account})
	initID := str(t, init.json, "id")
	if f.count(`SELECT count(*) FROM core.audit_log WHERE entity = 'processor_initialization' AND entity_id = $1`, initID) == 0 {
		t.Fatalf("no audit row for %s", initID)
	}
	ctx := context.Background()
	reads := func() map[string]string {
		out := map[string]string{
			"init API":  f.admin.must(http.StatusOK, "GET", "/api/v1/audit-log?entity_type=processor_initialization&entity_id="+initID, nil).body,
			"whole API": f.admin.must(http.StatusOK, "GET", "/api/v1/audit-log", nil).body,
		}
		call := mcpCall(f.admin, "listAuditLog", map[string]any{})
		if strings.Contains(call.body, `"isError":true`) {
			t.Fatalf("MCP audit log: %s", call.body)
		}
		out["MCP"] = call.body
		return out
	}

	if err := f.app.Practice.SetWall(ctx, domain.SystemPrincipal(), domain.ID(matter), []domain.ID{domain.ID(f.adminID), domain.ID(f.attyID)}); err != nil {
		t.Fatal(err)
	}
	for where, body := range reads() {
		if !strings.Contains(body, initID) {
			t.Fatalf("admin on the wall misses the initialization's audit rows at %s: %.600s", where, body)
		}
	}

	if err := f.app.Practice.SetWall(ctx, domain.SystemPrincipal(), domain.ID(matter), []domain.ID{domain.ID(f.attyID)}); err != nil {
		t.Fatal(err)
	}
	for where, body := range reads() {
		if !strings.Contains(body, initID) {
			t.Fatalf("admin outside the wall misses the initialization's audit rows at %s: %.600s", where, body)
		}
	}
}

// autopayFormFields returns what a browser sends for the form posting to action.
func autopayFormFields(t *testing.T, page, action string) url.Values {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	attr := func(n *html.Node, key string) string {
		for _, a := range n.Attr {
			if a.Key == key {
				return a.Val
			}
		}
		return ""
	}
	var form *html.Node
	var find func(*html.Node)
	find = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "form" && attr(n, "action") == action {
			form = n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)
	if form == nil {
		t.Fatalf("no form posting to %s", action)
	}
	v := url.Values{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && (n.Data == "input" || n.Data == "button") && attr(n, "name") != "" {
			v.Add(attr(n, "name"), attr(n, "value"))
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(form)
	return v
}

// TestAutopayScreens: the pay page carries the box, the cap and the words; the staff
// screen's stop form, submitted with exactly its fields, turns autopay off and cancels
// every pending charge.
func TestAutopayScreens(t *testing.T) {
	r := newAutopayRig(t)
	f := r.f
	pay := r.client.must(http.StatusOK, "GET", "/portal/pay?matter_id="+r.matter, nil)
	for _, id := range []string{`id="autopay-on"`, `id="autopay-cap"`, `id="autopay-terms"`} {
		if !strings.Contains(pay.body, id) {
			t.Fatalf("pay page lacks %s", id)
		}
	}
	staffPay := f.staff.must(http.StatusOK, "GET", "/billing/take-payment?matter_id="+r.matter+"&contact_id="+r.contact, nil)
	if strings.Contains(staffPay.body, `id="autopay-on"`) {
		t.Fatal("staff pay page offers autopay")
	}

	one, _ := r.invoice(t, r.matter, 25, 300_00)
	two, _ := r.invoice(t, r.matter, 10, 300_00)
	_, sid1, _, _ := r.charge(t, one)
	_, sid2, _, _ := r.charge(t, two)

	list := f.atty.must(http.StatusOK, "GET", "/billing/autopay", nil)
	if !strings.Contains(list.body, "Sample v. Placeholder") || !strings.Contains(list.body, "/billing/autopay/"+r.autopayID) {
		t.Fatal("autopay list page")
	}
	page := f.atty.must(http.StatusOK, "GET", "/billing/autopay/"+r.autopayID, nil)
	if !strings.Contains(page.body, "$2,000.00") || strings.Contains(page.body, r.autopayID+"</") {
		t.Fatal("autopay page should show the limit and names")
	}
	action := "/billing/autopay/" + r.autopayID + "/stop"
	done := f.atty.must(http.StatusOK, "POST", action, autopayFormFields(t, page.body, action))
	if !strings.Contains(done.body, "Autopay turned off") || !strings.Contains(done.body, "Cancelled 2 scheduled charges") || strings.HasPrefix(strings.TrimSpace(done.body), "{") || !strings.Contains(done.body, `href="/billing/autopay"`) {
		t.Fatalf("result page: %s", done.body)
	}
	for _, sid := range []string{sid1, sid2} {
		if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringCancelled {
			t.Fatalf("%s left %s", sid, rec.Status)
		}
	}
	again := f.atty.do("POST", action, autopayFormFields(t, page.body, action))
	if again.code != http.StatusOK || !strings.Contains(again.body, "is off") || strings.Contains(again.body, "Cancelled") {
		t.Fatalf("second stop: %d %s", again.code, again.body)
	}
	if res := r.client.do("GET", "/billing/autopay/"+r.autopayID, nil); res.code == http.StatusOK {
		t.Fatal("client reached the staff screen")
	}
}

// PLN-13 synthetic values. Each is distinctive, so a match anywhere is a leak and never a
// coincidence. The card and bank numbers are what the client types into LawPay's Hosted
// Fields; the tokens are what Hosted Fields hands back; the keys are the firm's LawPay
// settings.
const (
	pln13CardNumber    = "4242818175753939"
	pln13BankAccount   = "60718293045"
	pln13RoutingNumber = "091300159"
	pln13SecretKey     = "synthetic-secret-pln13-key"
	pln13PublicKey     = "synthetic-public-pln13-key"
	pln13HookToken     = "synthetic-hook-pln13-token"
)

// pln13Refusal is a LawPay error answer with code that echoes, in its message, the
// typed card number, bank account and routing number and both Hosted Fields tokens.
func pln13Refusal(status int, code string) *adapters.LawPayError {
	return &adapters.LawPayError{HTTPStatus: status, Code: code, Message: "Declined card " + pln13CardNumber + " bank account " + pln13BankAccount +
		" routing " + pln13RoutingNumber + " tokens " + fake.CardToken + " " + fake.BankToken}
}

// rawInbox records the raw body of every module event delivered to it.
type rawInbox struct {
	mu     sync.Mutex
	bodies []string
}

func (p *rawInbox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	p.bodies = append(p.bodies, string(raw))
	p.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// pln13Needles are the forms a PLN-13 value could take when stored: as written, as the
// hex of a bytea column, and base64 encoded.
func pln13Needles(values ...string) map[string]string {
	out := map[string]string{}
	for _, v := range values {
		out[v] = v
		out[hex.EncodeToString([]byte(v))] = v
		out[base64.StdEncoding.EncodeToString([]byte(v))] = v
		out[base64.RawURLEncoding.EncodeToString([]byte(v))] = v
	}
	return out
}

// pln13Scan fails the test if any surface holds any of values, in any form pln13Needles
// lists. Each surface is named, so a failure says where the value was found.
func pln13Scan(t *testing.T, surfaces map[string]string, values ...string) {
	t.Helper()
	for needle, value := range pln13Needles(values...) {
		for name, body := range surfaces {
			if i := strings.Index(body, needle); i >= 0 {
				t.Errorf("PLN-13: %s holds %q (as %q): ...%s...", name, value, needle, body[max(0, i-120):min(len(body), i+len(needle)+40)])
			}
		}
	}
}

// pln13Tables is every row of every base table in every schema of the test database,
// each column as JSON (bytea as hex), keyed by table name.
func pln13Tables(t *testing.T, f *fin) map[string]string {
	t.Helper()
	su := f.superuser()
	defer su.Close()
	tables, err := su.Query(`SELECT quote_ident(table_schema) || '.' || quote_ident(table_name) FROM information_schema.tables WHERE table_type='BASE TABLE' AND table_schema NOT IN ('pg_catalog', 'information_schema')`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		if err := tables.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	tables.Close()
	out := map[string]string{}
	for _, table := range names {
		var data string
		if err := su.QueryRow(`SELECT coalesce(string_agg(row_to_json(r)::text, E'\n'), '') FROM ` + table + ` r`).Scan(&data); err != nil {
			t.Fatal(table, err)
		}
		out["table "+table] = data
	}
	return out
}

// TestAutopayPLN13KeepsNoSecrets is PLN-13 for autopay, once with a card and once with a
// bank account (ACH). The run goes end to end: the pay page, a client error report and a
// tampered pay request that carry the typed numbers, the deposit with autopay on, a
// charge LawPay schedules and runs, one that fails, an invoice over the limit that emails
// the client and the attorney, LawPay's webhooks, module event delivery and the stop.
// Then no table row, log line, email, module event, API response or page holds the card
// number, the bank account or routing number, either Hosted Fields token or a LawPay
// key. The public key is the one exception: the Hosted Fields setup response must hand
// it to the browser, so that response alone may carry it.
func TestAutopayPLN13KeepsNoSecrets(t *testing.T) {
	for _, method := range []struct{ name, token, kind string }{{"card", fake.CardToken, "card"}, {"bank", fake.BankToken, "ach"}} {
		t.Run(method.name, func(t *testing.T) {
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })

			g := fake.NewLawPay()
			x := newExt(t, func(c *Config) { c.LawPayGateway = func(string, string) adapters.LawPay { return g } })
			f := x.fin
			ctx := context.Background()
			for k, v := range map[string]string{"lawpay.webhook_token": pln13HookToken, "lawpay.secret_key": pln13SecretKey, "lawpay.public_key": pln13PublicKey,
				"lawpay.operating_account": "synthetic-op", "lawpay.trust_account": "synthetic-trust", "lawpay.core_trust_account": f.account} {
				f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
			}
			x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
			inbox := &rawInbox{}
			x.rt.Handle("pln13-watch", inbox)
			manifest := strings.ReplaceAll(strings.Replace(cu3WatcherManifest, "%s", "pln13-watch", 2), "%s", "  - scope: payments:read\n  - scope: invoices:read\n")
			if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
				t.Fatalf("install: %s", problem)
			}
			x.approveOnTab("pln13-watch")

			matter, contact := f.matter("Sample v. Placeholder", apClientEmail, nil)
			c := pmsClient(t, f, contact, apClientEmail)
			seen := map[string]string{}
			see := func(name string, res resp) resp {
				t.Helper()
				seen[name] = res.body
				return res
			}

			// The pay page: the numbers go into LawPay's frames, never into a field of
			// the page's own form, so a submitted form can't carry them.
			page := see("page /portal/pay", c.must(http.StatusOK, "GET", "/portal/pay?matter_id="+matter, nil)).body
			for _, frame := range []string{`<div id="card-number" class="lawpay-field">`, `<div id="card-cvv" class="lawpay-field">`,
				`<div id="routing-number" class="lawpay-field">`, `<div id="bank-account-number" class="lawpay-field">`} {
				if !strings.Contains(page, frame) {
					t.Fatalf("pay page lacks the Hosted Fields frame %s", frame)
				}
			}
			doc, err := html.Parse(strings.NewReader(page))
			if err != nil {
				t.Fatal(err)
			}
			var named []string
			var walk func(*html.Node)
			walk = func(n *html.Node) {
				if n.Type == html.ElementNode && (n.Data == "input" || n.Data == "select" || n.Data == "textarea" || n.Data == "button") {
					for _, a := range n.Attr {
						if a.Key == "name" {
							named = append(named, a.Val)
						}
					}
				}
				for k := n.FirstChild; k != nil; k = k.NextSibling {
					walk(k)
				}
			}
			walk(doc)
			for _, name := range named {
				switch name {
				case "csrf", "pay_with", "autopay", "autopay_cap":
				default:
					t.Fatalf("pay page form field %q would send typed details to the server", name)
				}
			}
			see("response /portal/pay/hostedfields.js", c.must(http.StatusOK, "GET", "/portal/pay/hostedfields.js", nil))
			hosted := c.must(http.StatusOK, "GET", "/api/v1/payments/hosted-fields", nil)
			if !strings.Contains(hosted.body, pln13PublicKey) {
				t.Fatalf("Hosted Fields setup lacks the public key: %s", hosted.body)
			}
			pln13Scan(t, map[string]string{"response /api/v1/payments/hosted-fields": hosted.body}, pln13SecretKey, pln13HookToken)

			// The browser reports a Hosted Fields error. A tampered or older page puts the typed
			// numbers and both Hosted Fields tokens in every field it could send: the code, a
			// message, the page address, the user agent, the referrer and fields the report
			// doesn't have. Only a known code (or "other"), the page the server knows and the
			// matter are stored.
			typed := "Invalid card " + pln13CardNumber + " or bank account " + pln13BankAccount + " routing " + pln13RoutingNumber +
				" tokens " + fake.CardToken + " " + fake.BankToken
			browser := []string{"User-Agent", "Synthetic browser " + typed, "Referer", f.srv.URL + "/portal/pay?matter_id=" + matter + "&account=" + pln13BankAccount + "&token=" + fake.CardToken}
			report := func(name string, want int, body map[string]any) {
				t.Helper()
				res := see("response client-error "+name, c.do("POST", "/api/v1/portal/pay/client-error", body, browser...))
				if want != 0 && res.code != want {
					t.Fatalf("client-error %s: %d %s", name, res.code, res.body)
				}
			}
			report("known code", http.StatusNoContent, map[string]any{"matter_id": matter, "error_code": "PAY-104"})
			others := []string{pln13CardNumber, pln13BankAccount, pln13RoutingNumber, fake.CardToken, fake.BankToken, "PAY-104 " + typed}
			for i, code := range others {
				report(fmt.Sprintf("code %d", i), http.StatusNoContent, map[string]any{"matter_id": matter, "error_code": code})
			}
			// Older pages sent a message and the page address; they are still accepted, and
			// their values are discarded, so only the code is stored.
			report("message and address", http.StatusNoContent, map[string]any{"matter_id": matter, "error_code": "PAY-104", "error_message": typed,
				"page_url": f.srv.URL + "/portal/pay?matter_id=" + matter + "&account=" + pln13BankAccount + "&token=" + fake.BankToken})
			report("extra fields", 0, map[string]any{"matter_id": matter, "error_code": "PAY-104", "detail": typed, "user_agent": typed,
				"card_number": pln13CardNumber, "bank_account_number": pln13BankAccount, "routing_number": pln13RoutingNumber,
				"token_id": fake.CardToken, "bank_token": fake.BankToken})

			init := see("response pay/init", c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter}))
			offer, _ := init.json["autopay"].(map[string]any)
			if offer == nil || offer["offered"] != true {
				t.Fatalf("autopay offer: %s", init.body)
			}
			body := map[string]any{"token_id": method.token, "session_token": str(t, init.json, "session_token"), "amount_cents": 10000,
				"autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": str(t, offer, "authorization_text")}
			// A tampered page sends the typed numbers beside the token: refused, nothing charged.
			tampered := map[string]any{"card_number": pln13CardNumber, "bank_account_number": pln13BankAccount, "routing_number": pln13RoutingNumber}
			for k, v := range body {
				tampered[k] = v
			}
			if res := see("response tampered pay", c.do("POST", "/api/v1/portal/pay", tampered, "Idempotency-Key", "pln13-tampered")); res.code != http.StatusBadRequest {
				t.Fatalf("tampered pay %d %s", res.code, res.body)
			}
			if g.ChargeCalls != 0 {
				t.Fatal("the tampered pay request charged")
			}
			// A charge LawPay declines and one whose outcome LawPay leaves unconfirmed, each
			// sent while the browser's user agent and referrer carry the typed numbers. Both
			// are logged to the payment error log, and neither entry keeps a browser header.
			for _, gw := range []struct {
				name, script string
				want         int
			}{{"declined", "decline", http.StatusUnprocessableEntity}, {"unconfirmed", "network", http.StatusInternalServerError}} {
				gwInit := see("response pay/init "+gw.name, c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter}))
				gwBody := maps.Clone(body)
				gwBody["session_token"] = str(t, gwInit.json, "session_token")
				g.Script(gw.script)
				if res := see("response pay "+gw.name, c.do("POST", "/api/v1/portal/pay", gwBody, append([]string{"Idempotency-Key", "pln13-pay-" + gw.name}, browser...)...)); res.code != gw.want {
					t.Fatalf("%s pay %d %s", gw.name, res.code, res.body)
				}
			}
			// LawPay refuses the charge with an error answer that echoes the typed numbers and
			// both Hosted Fields tokens: in its message under a code Togavsu knows, in a code
			// Togavsu doesn't know, and in a 5xx answer. Only the known code (or "unknown") and
			// the HTTP status are kept, and the browser gets the fixed words for the code.
			for _, rf := range []struct {
				name string
				e    *adapters.LawPayError
				want int
				says string
			}{
				{"refused words", pln13Refusal(http.StatusPaymentRequired, "card_declined"), http.StatusUnprocessableEntity, "The card or bank account was declined. No charge was made."},
				{"refused code", pln13Refusal(http.StatusUnprocessableEntity, "card_"+pln13CardNumber+"_"+fake.CardToken), http.StatusUnprocessableEntity, "LawPay refused the request. No charge was made."},
				{"refused outage", pln13Refusal(http.StatusServiceUnavailable, pln13BankAccount+" "+pln13RoutingNumber), http.StatusBadGateway, "contact the firm"},
			} {
				rfInit := see("response pay/init "+rf.name, c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter}))
				rfBody := maps.Clone(body)
				rfBody["session_token"] = str(t, rfInit.json, "session_token")
				g.RefuseNext("Charge", rf.e)
				res := see("response pay "+rf.name, c.do("POST", "/api/v1/portal/pay", rfBody, append([]string{"Idempotency-Key", "pln13-pay-" + rf.name}, browser...)...))
				if res.code != rf.want || !strings.Contains(res.body, rf.says) {
					t.Fatalf("%s pay %d %s", rf.name, res.code, res.body)
				}
			}
			if n := f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'matter_id'=$1
				AND body::jsonb->>'error_code' LIKE 'PAY-LP-%'`, matter); n != 5 {
				t.Fatalf("the declined, unconfirmed and refused charges logged %d payment errors; want 5", n)
			}
			if n := f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'matter_id'=$1
				AND body::jsonb->>'error_code' = 'PAY-LP-unknown'`, matter); n != 2 {
				t.Fatalf("the refusals with a code Togavsu doesn't know logged %d PAY-LP-unknown errors; want 2", n)
			}
			// A deposit whose autopay can't be saved: the charge goes through, the autopay
			// write is refused, and the failure is logged. The browser's user agent and
			// referrer carry the typed numbers; the stored diagnostic keeps none of them.
			failInit := see("response pay/init failed autopay", c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter}))
			failBody := maps.Clone(body)
			failBody["session_token"] = str(t, failInit.json, "session_token")
			allow := (&autopayRig{f: f}).refuseInserts(t, "invoice_autopay", "true")
			refused := see("response pay failed autopay", c.do("POST", "/api/v1/portal/pay", failBody, append([]string{"Idempotency-Key", "pln13-pay-failed-autopay"}, browser...)...))
			allow()
			if refused.code != http.StatusOK || refused.json["autopay_id"] != nil {
				t.Fatalf("pay with a refused autopay write %d %s", refused.code, refused.body)
			}
			if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'matter_id'=$1 AND body::jsonb->>'error_code'='PAY-AUTOPAY-SAVE'`, matter) != 1 {
				t.Fatal("the refused autopay write was not logged as PAY-AUTOPAY-SAVE")
			}
			res := see("response pay", c.do("POST", "/api/v1/portal/pay", body, "Idempotency-Key", "pln13-pay"))
			if res.code != http.StatusOK {
				t.Fatalf("pay %d %s", res.code, res.body)
			}
			payment := str(t, res.json, "payment_id")
			autopayID := str(t, res.json, "autopay_id")
			if f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND method=$2`, payment, method.kind) != 1 {
				t.Fatalf("deposit not recorded as %s: %s", method.kind, res.body)
			}
			r := &autopayRig{f: f, g: g, matter: matter, contact: contact, client: c, autopayID: autopayID, sourceTx: str(t, res.json, "lawpay_transaction_id")}

			// LawPay refuses an invoice's schedule with an answer that echoes the same values:
			// the call keeps only refused: and the known code, and the log and the
			// failed-charge emails quote none of LawPay's words.
			g.RefuseNext("ScheduleFromCharge", pln13Refusal(http.StatusUnprocessableEntity, "invalid_request"))
			refusedInvoice, _ := r.invoice(t, matter, 3, 300_00)
			if f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND outcome='refused:invalid_request'`, refusedInvoice) != 1 {
				t.Fatal("the refused schedule call wasn't answered refused:invalid_request")
			}
			paid, due := r.invoice(t, matter, 25, 300_00)
			failed, _ := r.invoice(t, matter, 10, 300_00)
			mails := len(f.smtp.messages())
			over, _ := r.invoice(t, matter, 25, 1000_00)
			if len(f.smtp.messages()) != mails+2 {
				t.Fatalf("over-limit invoice sent %d emails; want the client's and the attorney's", len(f.smtp.messages())-mails)
			}
			paidCharge, paidSID, _, _ := r.charge(t, paid)
			failedCharge, failedSID, _, _ := r.charge(t, failed)
			g.OccurrenceOutcomes(failedSID, fake.Decline)
			r.reach(t, due)
			last4 := map[string]string{"card": `"type":"card","number":"************` + pln13CardNumber[12:] + `"`,
				"bank": `"type":"bank","number":"*******` + pln13BankAccount[7:] + `"`}[method.name]
			for sid, status := range map[string]string{paidSID: "COMPLETED", failedSID: "FAILED"} {
				raw := []byte(`{"data":{"id":"` + sid + `","status":"` + status + `","method":{` + last4 + `}}}`)
				hook, err := http.Post(f.srv.URL+"/hooks/lawpay?token="+pln13HookToken, "application/json", bytes.NewReader(raw))
				if err != nil {
					t.Fatal(err)
				}
				out, _ := io.ReadAll(hook.Body)
				hook.Body.Close()
				seen["response webhook "+status] = string(out)
			}
			r.poll(t)
			if f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid'`, paidCharge) != 1 ||
				f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed'`, failedCharge) != 1 {
				t.Fatal("expected one paid and one failed charge")
			}
			if _, err := x.app.Modules.Pump(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := x.app.Modules.Deliver(ctx); err != nil {
				t.Fatal(err)
			}

			for _, path := range []string{"/api/v1/invoice-autopay", "/api/v1/invoice-autopay/" + autopayID, "/api/v1/invoice-autopay?matter_id=" + matter,
				"/api/v1/payments", "/api/v1/payments/" + payment, "/api/v1/events?limit=200", "/api/v1/audit-log?limit=500",
				"/api/v1/webhook-deliveries?module_id=pln13-watch", "/api/v1/settings"} {
				see("response admin "+path, f.admin.must(http.StatusOK, "GET", path, nil))
			}
			for _, path := range []string{"/billing/autopay", "/billing/autopay/" + autopayID, "/billing/invoices/" + paid, "/billing/invoices/" + failed,
				"/billing/invoices/" + over, "/billing/payments"} {
				see("page admin "+path, f.admin.must(http.StatusOK, "GET", path, nil))
			}
			see("response client autopay", c.must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopayID, nil))
			see("response client autopay list", c.must(http.StatusOK, "GET", "/api/v1/invoice-autopay", nil))
			see("page client /portal", c.must(http.StatusOK, "GET", "/portal", nil))
			// LawPay refuses the stop's cancel of the failed charge's retries with the same
			// kind of answer: the stop is refused, and the next one goes through.
			g.RefuseNext("CancelScheduled", pln13Refusal(http.StatusUnprocessableEntity, "card_"+pln13BankAccount))
			if res := see("response stop refused", f.atty.do("POST", "/api/v1/invoice-autopay/"+autopayID+"/stop", nil)); res.code != http.StatusConflict {
				t.Fatalf("stop with a refused cancel %d %s", res.code, res.body)
			}
			see("response stop", f.atty.must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopayID+"/stop", nil))
			see("response stopped", f.admin.must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopayID, nil))

			inbox.mu.Lock()
			if len(inbox.bodies) == 0 {
				t.Fatal("the module got no events")
			}
			for i, b := range inbox.bodies {
				seen[fmt.Sprintf("module event %d", i)] = b
			}
			inbox.mu.Unlock()
			msgs := f.smtp.messages()
			if len(msgs) < 2 {
				t.Fatalf("expected the over-limit emails, got %d", len(msgs))
			}
			for i, m := range msgs {
				seen[fmt.Sprintf("email %d", i)] = m.Data
				seen[fmt.Sprintf("email %d unfolded", i)] = unfold([]smtpMsg{m})[0].Data
				seen[fmt.Sprintf("email %d text", i)] = cu3MailText(t, m.Data)
			}
			maps.Copy(seen, pln13Tables(t, f))
			seen["log"] = logs.String()
			if !strings.Contains(seen["table core.invoice_autopay"], autopayID) || !strings.Contains(seen["table core.invoice_autopay_charges"], failedCharge) {
				t.Fatal("the table dump missed the autopay rows")
			}
			pln13Scan(t, seen, pln13CardNumber, pln13BankAccount, pln13RoutingNumber, fake.CardToken, fake.BankToken,
				pln13SecretKey, pln13PublicKey, pln13HookToken)
			if n := f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'matter_id'=$1 AND body::jsonb->>'page'='/portal/pay'
				AND body::jsonb->>'error_code'='other'`, matter); n != len(others) {
				t.Errorf("client error reports stored as other: %d; want %d", n, len(others))
			}
			if n := f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'page'='/portal/pay'
				AND body::jsonb->>'error_code'='PAY-104'`); n != 2 {
				t.Errorf("client error reports stored as PAY-104: %d; want 2 (the known code and the older page's report)", n)
			}
			if n := f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND (body::jsonb ? 'error_message' OR body::jsonb ? 'user_agent' OR body::jsonb ? 'page_url')
				AND body::jsonb ? 'page'`); n != 0 {
				t.Errorf("%d client error reports hold browser text fields", n)
			}
			// No payment error log entry, the server's or a browser's report, keeps a browser
			// header: the declined charge, the unconfirmed one and the refused autopay save
			// included.
			if n := f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND (body::jsonb ? 'user_agent' OR body::jsonb ? 'page_url'
				OR body::jsonb ? 'referer' OR body::jsonb ? 'referrer')`); n != 0 {
				t.Errorf("%d payment error log entries hold a browser header field", n)
			}
		})
	}
}

// TestAutopayNotOfferedWithAProcessorModule: with a processor module that doesn't provide
// payment.plans.v1, the pay page offers no autopay and the API refuses it before anything
// is authorized or charged. An autopay recorded with built-in LawPay stays with LawPay
// (payment.plans.v1, "When the setting changes"): new invoices are still scheduled there,
// over-limit emails still go out, a changed invoice's charge is moved, and a charge that
// runs is recorded. The module is never called for autopay. (A module that provides
// payment.plans.v1 with its setup does get autopay; pkg/modulekit/coretest's autopay
// module tests cover that.)
func TestAutopayNotOfferedWithAProcessorModule(t *testing.T) {
	g := fake.NewLawPay()
	x := newExt(t, func(c *Config) { c.LawPayGateway = func(string, string) adapters.LawPay { return g } })
	f := x.fin
	for k, v := range map[string]string{"lawpay.webhook_token": "synthetic-hook", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "synthetic-op", "lawpay.trust_account": "synthetic-trust", "lawpay.core_trust_account": f.account} {
		f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	matter, contact := f.matter("Sample v. Placeholder", apClientEmail, nil)
	c := pmsClient(t, f, contact, apClientEmail)
	r := &autopayRig{f: f, g: g, matter: matter, contact: contact, client: c}
	r.autopayID, r.sourceTx = r.pay(t, c, matter, apCapCents)
	changed, _ := r.invoice(t, matter, 25, 300_00)
	runs, due := r.invoice(t, matter, 20, 300_00)
	if g.RecurringCalls["ScheduleFromCharge"] != 2 {
		t.Fatalf("schedule calls before the switch %v", g.RecurringCalls)
	}

	// The module is a processor without payment.plans.v1; the core must never call it
	// for autopay.
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	proc := &recordingProcessor{}
	x.rt.Handle("pay-proc", proc)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extProcessorManifest))); problem != "" {
		t.Fatalf("install pay-proc: %s", problem)
	}
	x.approveOnTab("pay-proc")
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "pay-proc"})

	init := c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter, "amount_cents": 10000})
	if offer, ok := init.json["autopay"].(map[string]any); ok && offer["offered"] == true {
		t.Fatalf("autopay offered with a module: %s", init.body)
	}
	charges := g.ChargeCalls
	inits := f.count(`SELECT count(*) FROM billing_records WHERE kind='processor_initialization'`)
	res := c.do("POST", "/api/v1/payments/processor-initializations", map[string]any{"processor_module_id": "pay-proc", "contact_id": contact, "matter_id": matter,
		"amount_cents": 10000, "destination": "trust", "trust_account_id": f.account, "autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": "Synthetic terms"})
	if res.code != http.StatusConflict || !strings.Contains(res.body, "autopay_unavailable") || !strings.Contains(res.body, "doesn't support autopay") {
		t.Fatalf("autopay with a module %d %s", res.code, res.body)
	}
	if f.count(`SELECT count(*) FROM billing_records WHERE kind='processor_initialization'`) != inits {
		t.Fatal("refused autopay authorized the processor")
	}
	res = c.do("POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": "synthetic-session", "amount_cents": 10000,
		"autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": "Synthetic terms"})
	if res.code != http.StatusConflict {
		t.Fatalf("LawPay pay with a module %d %s", res.code, res.body)
	}
	if g.ChargeCalls != charges {
		t.Fatal("refused autopay charged")
	}

	// The LawPay autopay stays with LawPay: a new invoice under the limit is scheduled
	// there, and one over it emails the client and the attorney.
	mails := len(f.smtp.messages())
	r.invoice(t, matter, 25, 300_00)
	if g.RecurringCalls["ScheduleFromCharge"] != 3 || len(f.smtp.messages()) != mails {
		t.Fatalf("new invoice after the switch: %v, %d new mails", g.RecurringCalls, len(f.smtp.messages())-mails)
	}
	r.invoice(t, matter, 25, 1000_00)
	if g.RecurringCalls["ScheduleFromCharge"] != 3 || len(f.smtp.messages()) != mails+2 {
		t.Fatalf("over-limit invoice after the switch: %v, %d new mails", g.RecurringCalls, len(f.smtp.messages())-mails)
	}

	// A charge LawPay holds is moved when its invoice changes: cancelled, then scheduled
	// again at LawPay for the new balance.
	old, _, _, _ := r.charge(t, changed)
	f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+changed+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	if f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='cancelled'`, old) != 1 || g.RecurringCalls["ScheduleFromCharge"] != 4 {
		t.Fatalf("changed invoice's charge, calls %v", g.RecurringCalls)
	}
	if moved, _, status, _ := r.charge(t, changed); moved == old || status != "scheduled" ||
		f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND processor='lawpay'`, moved) != 1 {
		t.Fatalf("changed invoice's new charge %s %s", moved, status)
	}

	// And one that runs is still recorded.
	charge, _, _, _ := r.charge(t, runs)
	r.reach(t, due)
	r.poll(t)
	if f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND payment_id <> ''`, charge) != 1 {
		t.Fatal("paid charge not recorded after the switch")
	}
	if got := proc.reserved(); len(got) != 0 {
		t.Fatalf("the core called the module's reserved autopay operations: %v", got)
	}
}

// recordingProcessor answers every request to the processor module with 204 and keeps
// any that names a reserved autopay operation by path or contract header.
type recordingProcessor struct {
	mu  sync.Mutex
	hit []string
}

func (p *recordingProcessor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	op := r.Header.Get("X-Togavsu-Contract-Operation")
	for _, name := range []string{"schedule_invoice", "cancel_scheduled", "start_autopay_payment"} {
		if op == name || strings.Contains(r.URL.Path, name) {
			p.mu.Lock()
			p.hit = append(p.hit, r.Method+" "+r.URL.Path+" "+op)
			p.mu.Unlock()
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *recordingProcessor) reserved() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.hit...)
}

// TestAutopayEmailsKeepTheWall: on a walled matter the autopay emails name the matter
// only to people on the wall. A client outside it gets a short note, and an attorney
// outside it gets nothing.
func TestAutopayEmailsKeepTheWall(t *testing.T) {
	r := newAutopayRig(t)
	f := r.f
	small, due := r.invoice(t, r.matter, 25, 300_00)
	if err := f.app.Practice.SetWall(context.Background(), domain.SystemPrincipal(), domain.ID(r.matter), []domain.ID{domain.ID(f.attyID)}); err != nil {
		t.Fatal(err)
	}
	seen := len(f.smtp.to(apClientEmail))
	big, _ := r.invoice(t, r.matter, 25, 1000_00)
	var number string
	if err := f.app.Pool.QueryRow(`SELECT number FROM core.invoices WHERE id=$1`, big).Scan(&number); err != nil {
		t.Fatal(err)
	}
	if !mailWith(f.smtp.to(attyEmail), "Invoice "+number+" is over the autopay limit") {
		t.Fatal("attorney on the wall got no over-limit email")
	}
	news := f.smtp.to(apClientEmail)[seen:]
	if !mailWith(news, "needs attention") {
		t.Fatal("client outside the wall got no note")
	}
	for _, leak := range []string{"Placeholder", number, "/portal"} {
		if mailWith(news, leak) {
			t.Fatalf("client outside the wall was told %q", leak)
		}
	}

	// With the attorney outside the wall too, a failed charge tells them nothing.
	if err := f.app.Practice.SetWall(context.Background(), domain.SystemPrincipal(), domain.ID(r.matter), []domain.ID{domain.ID(f.adminID)}); err != nil {
		t.Fatal(err)
	}
	attyMails, clientMails := len(f.smtp.to(attyEmail)), len(f.smtp.to(apClientEmail))
	_, sid, _, _ := r.charge(t, small)
	r.g.OccurrenceOutcomes(sid, fake.Decline)
	r.reach(t, due)
	r.poll(t)
	if len(f.smtp.to(attyEmail)) != attyMails {
		t.Fatal("attorney outside the wall was emailed")
	}
	news = f.smtp.to(apClientEmail)[clientMails:]
	if !mailWith(news, "needs attention") || mailWith(news, "Placeholder") {
		t.Fatal("client failure note on a walled matter")
	}
}

// TestAutopayAuthorizedIPBehindProxy (PLN-10, PRD 5.7): behind the reverse proxy the
// autopay authorization records the client's address, the right-most X-Forwarded-For hop
// the proxy added, the same rule payment plans use (modules.ClientIP). A peer that isn't
// loopback, private or link-local can't set the address with that header; its own address
// is recorded.
func TestAutopayAuthorizedIPBehindProxy(t *testing.T) {
	f, _ := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", apClientEmail, nil)
	c := pmsClient(t, f, contact, apClientEmail)
	pay := func(c *client, forwarded, want string) {
		t.Helper()
		init := c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter})
		offer, _ := init.json["autopay"].(map[string]any)
		if offer == nil || offer["offered"] != true {
			t.Fatalf("autopay offer: %s", init.body)
		}
		res := c.do("POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": str(t, init.json, "session_token"),
			"amount_cents": 10000, "autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": str(t, offer, "authorization_text")},
			"X-Forwarded-For", forwarded)
		if res.code != http.StatusOK {
			t.Fatalf("pay with the box ticked: %d %s", res.code, res.body)
		}
		id := str(t, res.json, "autopay_id")
		if f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND authorized_ip=$2`, id, want) != 1 {
			t.Fatalf("autopay %s: authorized_ip in the table isn't %s", id, want)
		}
	}
	// The test server's peer is 127.0.0.1, as Caddy's is on the same host.
	pay(c, "192.0.2.77, 198.51.100.23", "198.51.100.23")

	// A public peer: the same core, reached with its peer address set to a public one.
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "203.0.113.50:40000"
		(*f.handler.Load()).ServeHTTP(w, r)
	}))
	t.Cleanup(public.Close)
	direct := *c
	direct.base = public.URL
	pay(&direct, "198.51.100.23", "203.0.113.50")
}

// lawPayCalls counts the stored LawPay schedule calls for the invoice in status.
func (r *autopayRig) lawPayCalls(invoice, status string) int {
	return r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND module_id='lawpay' AND operation='schedule_invoice' AND status=$2`, invoice, status)
}

// TestAutopayLawPayScheduleAnswerLost: LawPay schedules the charge but its answer is lost,
// and the sync after the send can't reach LawPay either. The call waits, and the next
// timed read asks again with the same idempotency key and records the one charge LawPay
// holds, not a second.
func TestAutopayLawPayScheduleAnswerLost(t *testing.T) {
	r := newAutopayRig(t)
	r.g.Script("lost", "network")
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	if len(r.g.RecurringIDs()) != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv) != 0 || r.lawPayCalls(inv, "waiting") != 1 {
		t.Fatalf("after a lost answer: LawPay holds %d, waiting calls %d", len(r.g.RecurringIDs()), r.lawPayCalls(inv, "waiting"))
	}
	r.poll(t)
	recs := r.scheduled(t)
	_, sid, status, amount := r.charge(t, inv)
	if len(recs) != 1 || sid != recs[0].ID || status != "scheduled" || amount != 75000 || recs[0].Schedule.Start != due || recs[0].Status != adapters.RecurringActive {
		t.Fatalf("recorded %s %s %d, LawPay holds %+v", sid, status, amount, recs)
	}
	if r.g.RecurringCalls["ScheduleFromCharge"] != 3 || r.lawPayCalls(inv, "waiting") != 0 || r.lawPayCalls(inv, "answered") != 1 || r.events("payments.autopay_scheduled") != 1 {
		t.Fatalf("calls %v, waiting %d, events %d", r.g.RecurringCalls, r.lawPayCalls(inv, "waiting"), r.events("payments.autopay_scheduled"))
	}
	r.poll(t)
	if len(r.g.RecurringIDs()) != 1 || r.g.RecurringCalls["ScheduleFromCharge"] != 3 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv) != 1 {
		t.Fatal("a second read scheduled or recorded again")
	}
}

// TestAutopayLawPayScheduleRetriedAfterAFailure: LawPay never saw the first call or the
// sync's retry after the send. The next timed read asks again and records the charge.
func TestAutopayLawPayScheduleRetriedAfterAFailure(t *testing.T) {
	r := newAutopayRig(t)
	r.g.Script("network", "network")
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	if len(r.g.RecurringIDs()) != 0 || r.lawPayCalls(inv, "waiting") != 1 {
		t.Fatalf("after a failure: LawPay holds %d, waiting calls %d", len(r.g.RecurringIDs()), r.lawPayCalls(inv, "waiting"))
	}
	r.poll(t)
	recs := r.scheduled(t)
	_, sid, status, amount := r.charge(t, inv)
	if len(recs) != 1 || sid != recs[0].ID || status != "scheduled" || amount != 75000 || recs[0].Schedule.Start != due || r.lawPayCalls(inv, "waiting") != 0 {
		t.Fatalf("recorded %s %s %d, LawPay holds %+v", sid, status, amount, recs)
	}
}

// TestAutopayLawPayScheduleRefused: LawPay's clear refusal ends the attempt. The client
// and the attorney get the failed-charge email, and nothing asks LawPay again.
func TestAutopayLawPayScheduleRefused(t *testing.T) {
	r := newAutopayRig(t)
	r.g.Script("invalid")
	inv, _ := r.invoice(t, r.matter, 25, 300_00)
	if len(r.g.RecurringIDs()) != 0 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv) != 0 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND module_id='lawpay' AND status='answered' AND outcome LIKE 'refused:%'`, inv) != 1 {
		t.Fatal("the refusal wasn't recorded on the call")
	}
	var number string
	if err := r.f.app.Pool.QueryRow(`SELECT number FROM core.invoices WHERE id=$1`, inv).Scan(&number); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{apClientEmail, attyEmail} {
		if !mailWith(r.f.smtp.to(to), "Autopay for invoice "+number+" didn") {
			t.Fatalf("no failure email to %s", to)
		}
	}
	// With autopay deposits not applied to invoices (the default), a retry that goes
	// through doesn't pay the invoice, so neither email may say it does.
	if mailWith(unfold(r.f.smtp.to(apClientEmail)), "nothing more to do") || !mailWith(unfold(r.f.smtp.to(apClientEmail)), "contact the firm before you pay another way") {
		t.Fatalf("client failure email promises a retry pays the invoice: %q", unfold(r.f.smtp.to(apClientEmail)))
	}
	if mailWith(unfold(r.f.smtp.to(attyEmail)), "still pays the invoice") || !mailWith(unfold(r.f.smtp.to(attyEmail)), "doesn't pay the invoice until you apply it") {
		t.Fatalf("attorney failure email promises a retry pays the invoice: %q", unfold(r.f.smtp.to(attyEmail)))
	}
	mails := len(r.f.smtp.messages())
	r.poll(t)
	if r.g.RecurringCalls["ScheduleFromCharge"] != 1 || len(r.f.smtp.messages()) != mails || r.lawPayCalls(inv, "waiting") != 0 {
		t.Fatalf("a refused schedule was asked again: %v", r.g.RecurringCalls)
	}
}

// TestAutopayLawPayScheduleLostThenPaid: the invoice is paid by hand while a schedule
// call whose answer was lost waits. The charge LawPay made is found and cancelled before
// its date, and nothing is charged.
func TestAutopayLawPayScheduleLostThenPaid(t *testing.T) {
	r := newAutopayRig(t)
	r.g.Script("lost", "network")
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	ids := r.g.RecurringIDs()
	if len(ids) != 1 || r.lawPayCalls(inv, "waiting") != 1 {
		t.Fatalf("after a lost answer: LawPay holds %d, waiting calls %d", len(ids), r.lawPayCalls(inv, "waiting"))
	}
	r.f.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": r.contact, "matter_id": r.matter, "amount_cents": 75000,
		"destination": "operating", "method": "check", "invoice_id": inv})
	r.poll(t)
	if rec, _ := r.g.GetScheduled(context.Background(), ids[0]); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("LawPay's charge after the invoice was paid: %s", rec.Status)
	}
	if len(r.g.RecurringIDs()) != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status <> 'cancelled'`, inv) != 0 || r.lawPayCalls(inv, "waiting") != 0 {
		t.Fatal("the paid invoice still has a charge")
	}
	payments := r.f.count(`SELECT count(*) FROM core.payments`)
	r.reach(t, due)
	r.poll(t)
	if occ, _ := r.g.ListOccurrences(context.Background(), ids[0]); len(occ) != 0 || r.f.count(`SELECT count(*) FROM core.payments`) != payments {
		t.Fatalf("the paid invoice was charged: %+v", occ)
	}
}

// lawPayCancels counts the stored LawPay cancel calls for the invoice in status.
func (r *autopayRig) lawPayCancels(invoice, status string) int {
	return r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND module_id='lawpay' AND operation='cancel_scheduled' AND status=$2`, invoice, status)
}

// payByHand records a check that pays the invoice in full.
func (r *autopayRig) payByHand(inv string) {
	r.f.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": r.contact, "matter_id": r.matter, "amount_cents": 75000,
		"destination": "operating", "method": "check", "invoice_id": inv})
}

// TestAutopayLawPayCancelRetried: the invoice is paid by hand and LawPay never sees the
// cancel. The cancel is kept as a waiting call, the charge stays scheduled, and the next
// timed read sends the cancel again and cancels the charge before its date, so nothing
// is charged. A cancel still unconfirmed when the charge's date comes marks the charge
// for staff to check and emails the attorney, and isn't sent again; a cancel LawPay
// refuses does the same at once.
func TestAutopayLawPayCancelRetried(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	_, sid, _, _ := r.charge(t, inv)
	r.g.Script("cancel_network")
	r.payByHand(inv)
	if _, _, status, _ := r.charge(t, inv); status != "scheduled" || r.lawPayCancels(inv, "waiting") != 1 {
		t.Fatalf("after a failed cancel: charge %s, waiting cancels %d", status, r.lawPayCancels(inv, "waiting"))
	}
	if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringActive {
		t.Fatalf("LawPay's charge after a failed cancel: %s", rec.Status)
	}
	r.poll(t)
	if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("the next read didn't cancel LawPay's charge: %s", rec.Status)
	}
	if _, _, status, _ := r.charge(t, inv); status != "cancelled" || r.lawPayCancels(inv, "waiting") != 0 || r.lawPayCancels(inv, "answered") != 1 {
		t.Fatalf("after the retry: charge %s, waiting cancels %d", status, r.lawPayCancels(inv, "waiting"))
	}
	payments := r.f.count(`SELECT count(*) FROM core.payments`)
	r.reach(t, due)
	r.poll(t)
	if occ, _ := r.g.ListOccurrences(context.Background(), sid); len(occ) != 0 || r.f.count(`SELECT count(*) FROM core.payments`) != payments {
		t.Fatalf("the paid invoice was charged: %+v", occ)
	}

	// A cancel still unconfirmed on the charge's date.
	r.g.SetNow(time.Now().UTC())
	inv2, _ := r.invoice(t, r.matter, 25, 300_00)
	r.g.Script("cancel_network")
	r.payByHand(inv2)
	if r.lawPayCancels(inv2, "waiting") != 1 {
		t.Fatal("the second failed cancel wasn't kept")
	}
	if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_charges SET scheduled_for = '2020-01-01' WHERE invoice_id=$1 AND status='scheduled'`, inv2); err != nil {
		t.Fatal(err)
	}
	r.g.Script("cancel_network")
	_ = r.f.app.Billing.PollAutopay(context.Background())
	var number string
	if err := r.f.app.Pool.QueryRow(`SELECT number FROM core.invoices WHERE id=$1`, inv2).Scan(&number); err != nil {
		t.Fatal(err)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled' AND attention='cancel_unknown'`, inv2) != 1 ||
		r.lawPayCancels(inv2, "waiting") != 0 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND operation='cancel_scheduled' AND outcome='outcome_unknown'`, inv2) != 1 {
		t.Fatal("an unconfirmed cancel on the date wasn't marked for staff")
	}
	if !mailWith(r.f.smtp.to(attyEmail), "Check LawPay for the autopay of invoice "+number) || mailWith(r.f.smtp.to(apClientEmail), "Check LawPay") {
		t.Fatal("the attorney wasn't asked to check LawPay")
	}
	cancels := r.g.RecurringCalls["CancelScheduled"]
	r.poll(t)
	if r.g.RecurringCalls["CancelScheduled"] != cancels {
		t.Fatal("a cancel marked for staff was sent again")
	}

	// A cancel LawPay refuses.
	inv3, _ := r.invoice(t, r.matter, 25, 300_00)
	r.g.Script("invalid")
	r.payByHand(inv3)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled' AND attention='cancel_unknown'`, inv3) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND operation='cancel_scheduled' AND outcome LIKE 'refused:%'`, inv3) != 1 {
		t.Fatal("a refused cancel wasn't marked for staff")
	}
}

// TestAutopayLawPayCancelNeedsConfirmation: a write-off changes the balance, so the
// charge is cancelled and the new balance scheduled. LawPay answers the cancel with a
// success that still shows the charge active, then with a success that names another
// scheduled charge. Neither confirms the cancel: the charge stays scheduled, the cancel
// stays waiting, LawPay's charge stays active and no replacement is scheduled, so the
// invoice is never charged twice. The next read sends the cancel again, LawPay confirms
// it, and only then is the new balance scheduled.
func TestAutopayLawPayCancelNeedsConfirmation(t *testing.T) {
	r := newAutopayRig(t)
	inv, _ := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, _ := r.charge(t, inv)
	r.g.Script("cancel_still_active")
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	check := func(when string) {
		t.Helper()
		id, _, status, _ := r.charge(t, inv)
		if id != charge || status != "scheduled" || r.lawPayCancels(inv, "waiting") != 1 || len(r.g.RecurringIDs()) != 1 {
			t.Fatalf("%s: latest charge %s %s, waiting cancels %d, LawPay holds %d", when, id, status, r.lawPayCancels(inv, "waiting"), len(r.g.RecurringIDs()))
		}
		if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringActive {
			t.Fatalf("%s: LawPay's charge is %s", when, rec.Status)
		}
	}
	check("after a cancel answered still active")
	// The timed read sends the waiting cancel twice: from the saved sync and as a retry.
	sent := r.g.RecurringCalls["CancelScheduled"]
	r.g.Script("cancel_other_id", "cancel_other_id")
	if err := r.f.app.Billing.PollAutopay(context.Background()); err == nil || r.g.RecurringCalls["CancelScheduled"] != sent+2 {
		t.Fatalf("a cancel answered with another id: %v, cancels sent %d", err, r.g.RecurringCalls["CancelScheduled"]-sent)
	}
	check("after a cancel answered with another id")
	r.poll(t)
	if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("the confirmed cancel left LawPay's charge %s", rec.Status)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='cancelled'`, charge) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled' AND amount_cents=74900`, inv) != 1 ||
		r.lawPayCancels(inv, "waiting") != 0 || len(r.g.RecurringIDs()) != 2 {
		t.Fatalf("after the confirmed cancel: waiting cancels %d, LawPay holds %d", r.lawPayCancels(inv, "waiting"), len(r.g.RecurringIDs()))
	}
}

// lawPayScheduleUnknown leaves a LawPay schedule call unclear until its date, so it is
// answered outcome_unknown and a schedule_unknown charge holds the invoice. It returns the
// invoice and that charge, after checking the attorney was asked to check LawPay.
func (r *autopayRig) lawPayScheduleUnknown(t *testing.T) (inv, unknown string) {
	t.Helper()
	r.g.Script("lost", "network")
	inv, _ = r.invoice(t, r.matter, 25, 300_00)
	if len(r.g.RecurringIDs()) != 1 || r.lawPayCalls(inv, "waiting") != 1 {
		t.Fatalf("after a lost answer: LawPay holds %d, waiting calls %d", len(r.g.RecurringIDs()), r.lawPayCalls(inv, "waiting"))
	}
	// The call's date comes while its answer is still unclear.
	if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_module_calls SET scheduled_for = '2020-01-01' WHERE invoice_id=$1 AND status='waiting'`, inv); err != nil {
		t.Fatal(err)
	}
	r.poll(t)
	if err := r.f.app.Pool.QueryRow(`SELECT id FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND attention='schedule_unknown' AND status='cancelled'`, inv).Scan(&unknown); err != nil {
		t.Fatalf("no schedule_unknown charge: %v", err)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND outcome='outcome_unknown'`, inv) != 1 {
		t.Fatal("the call wasn't answered outcome_unknown")
	}
	var number string
	if err := r.f.app.Pool.QueryRow(`SELECT number FROM core.invoices WHERE id=$1`, inv).Scan(&number); err != nil {
		t.Fatal(err)
	}
	if !mailWith(r.f.smtp.to(attyEmail), "Check LawPay for the autopay of invoice "+number) ||
		!mailWith(r.f.smtp.to(attyEmail), "LawPay collected the charge, or LawPay confirmed it won't run") {
		t.Fatal("the attorney wasn't asked to check LawPay and choose what it did")
	}
	return inv, unknown
}

// TestAutopayLawPayScheduleUnknownHoldsTheInvoice: a schedule call whose answer stayed
// unclear until its date is answered outcome_unknown. LawPay may hold that charge, so the
// invoice gets no new schedule, not from the timed read and not when the invoice changes,
// until staff mark the unknown schedule checked. Marking it checked without saying what
// LawPay did is refused; once staff say LawPay confirmed the charge won't run, the invoice
// is scheduled again, once.
func TestAutopayLawPayScheduleUnknownHoldsTheInvoice(t *testing.T) {
	r := newAutopayRig(t)
	inv, unknown := r.lawPayScheduleUnknown(t)
	sent := r.g.RecurringCalls["ScheduleFromCharge"]
	r.poll(t)
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	if r.g.RecurringCalls["ScheduleFromCharge"] != sent || len(r.g.RecurringIDs()) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv) != 0 {
		t.Fatalf("the invoice was scheduled again while LawPay may hold its charge: %v", r.g.RecurringCalls)
	}
	checked := "/api/v1/invoice-autopay/" + r.autopayID + "/charges/" + unknown + "/checked"
	for _, body := range []any{nil, map[string]any{}, map[string]any{"outcome": "maybe"}} {
		res := r.f.atty.do("POST", checked, body)
		if res.code != http.StatusBadRequest || res.json["field"] != "outcome" || !strings.Contains(res.body, "not_charged") {
			t.Fatalf("a check without what LawPay did: %d %s", res.code, res.body)
		}
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND attention='schedule_unknown'`, unknown) != 1 || len(r.g.RecurringIDs()) != 1 {
		t.Fatal("a refused check changed the hold")
	}
	r.f.atty.must(http.StatusOK, "POST", checked, map[string]any{"outcome": "not_charged"})
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND attention='' AND status='cancelled'`, unknown) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled' AND amount_cents=74900`, inv) != 1 ||
		len(r.g.RecurringIDs()) != 2 {
		t.Fatalf("after the check: LawPay holds %d", len(r.g.RecurringIDs()))
	}
}

// TestAutopayLawPayScheduleUnknownCollected: staff find LawPay collected the charge whose
// schedule answer was unknown, record the money by hand as a trust deposit, and mark the
// hold checked from the autopay screen, choosing that LawPay collected it. The invoice
// stays open until the deposit is applied, and autopay never schedules it again: not on
// the timed read and not when the invoice changes, so it is never charged twice.
func TestAutopayLawPayScheduleUnknownCollected(t *testing.T) {
	r := newAutopayRig(t)
	inv, unknown := r.lawPayScheduleUnknown(t)
	sent := r.g.RecurringCalls["ScheduleFromCharge"]
	page := r.f.atty.must(http.StatusOK, "GET", "/billing/autopay/"+r.autopayID, nil)
	if !strings.Contains(page.body, `value="collected"`) || !strings.Contains(page.body, `value="not_charged"`) {
		t.Fatal("the autopay screen doesn't ask what LawPay did")
	}
	action := "/billing/autopay/" + r.autopayID + "/charges/" + unknown + "/checked"
	fields := autopayFormFields(t, page.body, action)
	fields.Del("outcome")
	if res := r.f.atty.do("POST", action, fields); r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND attention='schedule_unknown'`, unknown) != 1 ||
		!strings.Contains(res.body, "not marked as checked") {
		t.Fatalf("the form without an answer: %d %s", res.code, res.body)
	}
	fields.Set("outcome", "collected")
	r.f.atty.must(http.StatusOK, "POST", action, fields)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND attention='' AND status='paid'`, unknown) != 1 {
		t.Fatal("the hold wasn't marked paid")
	}
	r.poll(t)
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	r.poll(t)
	if r.g.RecurringCalls["ScheduleFromCharge"] != sent || len(r.g.RecurringIDs()) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv) != 0 {
		t.Fatalf("the invoice was scheduled again after LawPay collected its charge: %v", r.g.RecurringCalls)
	}
}

// TestAutopayLawPayStopWaitsForAScheduleUnknownHold: a LawPay schedule call whose answer
// stayed unclear until its date leaves a schedule_unknown hold, and LawPay holds the
// charge it made. Togavsu has no id to cancel it with, so turning autopay off is refused
// with 409 and autopay stays on. Staff cancel the charge in LawPay and mark the hold
// checked; the invoice is scheduled again, and the stop then cancels that charge and
// turns autopay off.
func TestAutopayLawPayStopWaitsForAScheduleUnknownHold(t *testing.T) {
	r := newAutopayRig(t)
	inv, unknown := r.lawPayScheduleUnknown(t)
	live := r.g.RecurringIDs()
	if len(live) != 1 {
		t.Fatalf("LawPay holds %d charges", len(live))
	}
	stop := "/api/v1/invoice-autopay/" + r.autopayID + "/stop"
	res := r.f.atty.do("POST", stop, nil)
	if res.code != http.StatusConflict || !strings.Contains(res.body, "autopay_cancel_failed") || !strings.Contains(res.body, "check the scheduled charges in LawPay") ||
		!strings.Contains(res.body, "mark it as checked") || !strings.Contains(res.body, "autopay is still on") {
		t.Fatalf("a stop with a schedule_unknown hold: %d %s", res.code, res.body)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='active'`, r.autopayID) != 1 {
		t.Fatal("autopay was turned off while LawPay may still run the charge its unknown schedule made")
	}
	if rec, err := r.g.GetScheduled(context.Background(), live[0]); err != nil || rec.Status == adapters.RecurringCancelled {
		t.Fatalf("the refused stop touched LawPay's charge: %+v %v", rec, err)
	}

	// Staff cancel the charge in LawPay and mark the hold checked.
	if _, err := r.g.CancelScheduled(context.Background(), live[0], "staff-cancel"); err != nil {
		t.Fatal(err)
	}
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+r.autopayID+"/charges/"+unknown+"/checked", map[string]any{"outcome": "not_charged"})
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv) != 1 {
		t.Fatal("the invoice wasn't scheduled again after the check")
	}
	r.f.atty.must(http.StatusOK, "POST", stop, nil)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='stopped'`, r.autopayID) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv) != 0 {
		t.Fatal("the stop after the check didn't turn autopay off and cancel its charge")
	}
	for _, sid := range r.g.RecurringIDs() {
		if rec, err := r.g.GetScheduled(context.Background(), sid); err != nil || rec.Status != adapters.RecurringCancelled {
			t.Fatalf("LawPay still holds charge %s after the stop: %+v %v", sid, rec, err)
		}
	}
}

// TestAutopayLawPayRetryAfterAFailureIsRecorded: a charge LawPay reports failed may be
// collected by LawPay's own later attempt. The timed read keeps reading it, records the
// money once as a trust deposit, and marks the charge paid.
func TestAutopayLawPayRetryAfterAFailureIsRecorded(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, _ := r.charge(t, inv)
	r.g.OccurrenceOutcomes(sid, fake.Decline)
	r.reach(t, due)
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed'`, charge) != 1 {
		t.Fatal("charge not failed")
	}
	// The client is told LawPay may retry, and to check before paying another way.
	if !mailWith(r.f.smtp.to(apClientEmail), "LawPay may try the same charge again by itself") || !mailWith(r.f.smtp.to(apClientEmail), "To avoid paying twice") ||
		mailWith(r.f.smtp.to(apClientEmail), "won't be charged again") {
		t.Fatal("the failed-charge email doesn't say LawPay may retry")
	}
	occ, err := r.g.ListOccurrences(context.Background(), sid)
	if err != nil || len(occ) != 1 {
		t.Fatalf("occurrences: %+v %v", occ, err)
	}
	if !r.g.SettleOccurrence(occ[0].ID, fake.Paid) {
		t.Fatal("LawPay's retry didn't run")
	}
	r.poll(t)
	r.poll(t)
	var tx string
	if err := r.f.app.Pool.QueryRow(`SELECT lawpay_transaction_id FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND payment_id <> ''`, charge).Scan(&tx); err != nil {
		t.Fatalf("the retried charge wasn't recorded: %v", err)
	}
	if r.f.count(`SELECT count(*) FROM core.payments WHERE reference_number=$1 AND source='lawpay' AND status='completed' AND destination='trust' AND amount_cents=75000`, tx) != 1 {
		t.Fatal("the retried charge's money wasn't recorded once")
	}
}

// TestAutopayLawPayFailedChargeReadUntilSettled: Togavsu records a failed charge, then is
// offline while LawPay retries and collects, long past the charge's date. The read still
// reads the failed charge and records the money once. A second failed charge that LawPay
// reads as finished, with no further attempts, is marked settled and is not read again.
func TestAutopayLawPayFailedChargeReadUntilSettled(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, _ := r.charge(t, inv)
	r.g.OccurrenceOutcomes(sid, fake.Decline)
	r.reach(t, due)
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed'`, charge) != 1 {
		t.Fatal("charge not failed")
	}
	// Long past the date, LawPay's own retry collects.
	if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_charges SET scheduled_for = '2020-01-01' WHERE id=$1`, charge); err != nil {
		t.Fatal(err)
	}
	occ, err := r.g.ListOccurrences(context.Background(), sid)
	if err != nil || len(occ) != 1 || !r.g.SettleOccurrence(occ[0].ID, fake.Paid) {
		t.Fatalf("LawPay's retry didn't run: %+v %v", occ, err)
	}
	r.poll(t)
	r.poll(t)
	var tx string
	if err := r.f.app.Pool.QueryRow(`SELECT lawpay_transaction_id FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND payment_id <> ''`, charge).Scan(&tx); err != nil {
		t.Fatalf("the late retry wasn't recorded: %v", err)
	}
	if r.f.count(`SELECT count(*) FROM core.payments WHERE reference_number=$1 AND source='lawpay' AND status='completed' AND amount_cents=75000`, tx) != 1 {
		t.Fatal("the late retry's money wasn't recorded once")
	}

	// A failed charge LawPay gives up on.
	r.g.SetNow(time.Now().UTC())
	inv2, due2 := r.invoice(t, r.matter, 25, 300_00)
	charge2, sid2, _, _ := r.charge(t, inv2)
	r.g.OccurrenceOutcomes(sid2, fake.Decline)
	r.reach(t, due2)
	r.poll(t)
	occ, err = r.g.ListOccurrences(context.Background(), sid2)
	if err != nil || len(occ) != 1 || !r.g.SettleOccurrence(occ[0].ID, fake.Ignored) {
		t.Fatalf("LawPay didn't end the charge: %+v %v", occ, err)
	}
	r.poll(t)
	reads := r.g.RecurringCalls["ListOccurrences"]
	r.poll(t)
	if r.g.RecurringCalls["ListOccurrences"] != reads {
		t.Fatal("a failed charge LawPay finished is still read")
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND processor_settled`, charge2) != 1 {
		t.Fatal("the finished charge wasn't marked settled")
	}
}

// TestAutopayLawPayStopCancelsRetriesOfAFailedCharge: a failed LawPay charge LawPay hasn't
// settled may still be collected by LawPay's own retry, so turning autopay off cancels its
// scheduled charge at LawPay too, through a stored cancel_scheduled call. When LawPay
// doesn't confirm that cancel, the stop is refused with 409 and autopay stays on. Once it
// confirms, autopay is off, the charge is settled, and LawPay can't retry it: a later
// attempt charges nothing and nothing more is recorded.
func TestAutopayLawPayStopCancelsRetriesOfAFailedCharge(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, _ := r.charge(t, inv)
	r.g.OccurrenceOutcomes(sid, fake.Decline)
	r.reach(t, due)
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND NOT processor_settled`, charge) != 1 {
		t.Fatal("charge not failed and unsettled")
	}
	stop := "/api/v1/invoice-autopay/" + r.autopayID + "/stop"

	// LawPay refuses the cancel and a read doesn't show it cancelled: autopay stays on.
	r.g.Script("invalid")
	res := r.f.atty.do("POST", stop, nil)
	if res.code != http.StatusConflict || !strings.Contains(res.body, "autopay_cancel_failed") || !strings.Contains(res.body, "may still try it again") ||
		!strings.Contains(res.body, "autopay is still on") {
		t.Fatalf("a stop LawPay didn't confirm the retries' cancel for: %d %s", res.code, res.body)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='active'`, r.autopayID) != 1 {
		t.Fatal("autopay was turned off while LawPay could still retry its failed charge")
	}
	if r.lawPayCancels(inv, "answered") != 1 || r.lawPayCancels(inv, "waiting") != 0 {
		t.Fatalf("the refused cancel call: answered %d, waiting %d", r.lawPayCancels(inv, "answered"), r.lawPayCancels(inv, "waiting"))
	}

	// The stop again: LawPay confirms the cancel, so autopay is off and the charge settled.
	r.f.atty.must(http.StatusOK, "POST", stop, nil)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='stopped'`, r.autopayID) != 1 {
		t.Fatal("autopay wasn't turned off")
	}
	if rec, err := r.g.GetScheduled(context.Background(), sid); err != nil || rec.Status != adapters.RecurringCancelled {
		t.Fatalf("the failed charge wasn't cancelled at LawPay: %+v %v", rec, err)
	}
	if r.lawPayCancels(inv, "answered") != 2 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND processor_settled`, charge) != 1 {
		t.Fatal("the confirmed cancel didn't settle the failed charge")
	}
	// LawPay's later attempt can't run, and the read records nothing.
	occ, err := r.g.ListOccurrences(context.Background(), sid)
	if err != nil || len(occ) != 1 {
		t.Fatalf("occurrences: %+v %v", occ, err)
	}
	payments := r.f.count(`SELECT count(*) FROM core.payments`)
	if r.g.SettleOccurrence(occ[0].ID, fake.Paid) {
		t.Fatal("LawPay retried a charge cancelled when autopay was turned off")
	}
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.payments`) != payments ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed'`, charge) != 1 {
		t.Fatal("something was recorded for the cancelled charge after the stop")
	}
}

// TestAutopayDepositGoesToTheSourceTrustAccount: the firm changes the Togavsu trust
// account in the LawPay settings between enrollment and the charge. The deposit still goes
// to the trust account the client's source payment went to, and is recorded even though
// the account the settings name now is inactive: only the source account is checked.
func TestAutopayDepositGoesToTheSourceTrustAccount(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, _, _, _ := r.charge(t, inv)
	other := str(t, r.f.admin.must(http.StatusCreated, "POST", "/api/v1/trust-accounts", map[string]any{"bank": "Synthetic Bank", "name": "Second IOLTA", "iolta": true, "last_four": "5353"}).json, "id")
	r.f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.core_trust_account", map[string]any{"value": other})
	r.f.admin.must(http.StatusOK, "PATCH", "/api/v1/trust-accounts/"+other, map[string]any{"active": false})
	r.reach(t, due)
	r.poll(t)
	var payment string
	if err := r.f.app.Pool.QueryRow(`SELECT payment_id FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid'`, charge).Scan(&payment); err != nil {
		t.Fatal(err)
	}
	if r.f.count(`SELECT count(*) FROM core.trust_ledger WHERE id=(SELECT trust_entry_id FROM core.payments WHERE id=$1) AND trust_account_id=$2`, payment, r.f.account) != 1 {
		t.Fatal("the deposit didn't go to the source payment's trust account")
	}
}

// TestAutopayApplicationFinishesAfterACrash: a paid charge whose deposit was recorded but
// whose application to the invoice never ran (apply_pending still set) is applied by the
// next timed read, once; a second flag on an applied charge applies nothing more.
func TestAutopayApplicationFinishesAfterACrash(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, _, _, _ := r.charge(t, inv)
	r.reach(t, due)
	r.poll(t) // the setting is off, so the deposit isn't applied
	if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_charges SET apply_pending = true WHERE id=$1 AND status='paid'`, charge); err != nil {
		t.Fatal(err)
	}
	balance := func() int64 {
		var b int64
		if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents FROM core.invoices WHERE id=$1`, inv).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	if balance() != 75000 {
		t.Fatal("applied before the read")
	}
	r.poll(t)
	sys := string(domain.SystemUserID)
	applied := `SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay_charge' AND entity_id=$1 AND field='applied_payment_id' AND actor_id=$2`
	if balance() != 0 || r.f.count(applied, charge, sys) != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND apply_pending`, charge) != 0 {
		t.Fatalf("after the read: balance %d", balance())
	}
	if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_charges SET apply_pending = true WHERE id=$1`, charge); err != nil {
		t.Fatal(err)
	}
	r.poll(t)
	if r.f.count(applied, charge, sys) != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND apply_pending`, charge) != 0 {
		t.Fatal("an applied charge was applied again")
	}
}

// TestAutopayApplicationReadsTheBalanceItApplies: with payments.autopay_apply_to_invoice
// on, a payment by hand commits after the application reads the invoice and before it
// applies the deposit. The application uses the balance its own transaction reads: a
// partial payment leaves a smaller application that pays the invoice, and a payment in
// full leaves none, with the deposit kept in trust and nothing logged for staff.
func TestAutopayApplicationReadsTheBalanceItApplies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		byHand  int64
		applied int64
	}{{"partial_payment", 25000, 50000}, {"paid_in_full", 75000, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAutopayRig(t)
			r.f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": true})
			inv, due := r.invoice(t, r.matter, 25, 300_00)
			charge, _, _, _ := r.charge(t, inv)
			var once sync.Once
			paid := 0
			billing.OnAutopayApplyReadForTest(func(id domain.ID) {
				if string(id) != inv {
					return
				}
				once.Do(func() {
					// The payment's own after-commit work waits behind the running poll in
					// production; here it is stopped, so the payment returns once it commits.
					billing.StopAutopaySyncForTest(true)
					defer billing.StopAutopaySyncForTest(false)
					paid = r.f.admin.do("POST", "/api/v1/payments", map[string]any{"contact_id": r.contact, "matter_id": r.matter, "amount_cents": tc.byHand,
						"destination": "operating", "method": "check", "invoice_id": inv}).code
				})
			})
			t.Cleanup(func() { billing.OnAutopayApplyReadForTest(nil) })
			r.reach(t, due)
			r.poll(t)
			billing.OnAutopayApplyReadForTest(nil)
			if paid != http.StatusCreated {
				t.Fatalf("payment before the application: %d", paid)
			}
			var balance int64
			var status string
			if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents, status FROM core.invoices WHERE id=$1`, inv).Scan(&balance, &status); err != nil {
				t.Fatal(err)
			}
			if balance != 0 || status != "paid" {
				t.Fatalf("invoice after the application: balance %d, status %s", balance, status)
			}
			var payment string
			if err := r.f.app.Pool.QueryRow(`SELECT payment_id FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND NOT apply_pending`, charge).Scan(&payment); err != nil {
				t.Fatalf("charge still waiting to be applied: %v", err)
			}
			if r.f.count(`SELECT count(*) FROM core.trust_ledger WHERE id=(SELECT trust_entry_id FROM core.payments WHERE id=$1) AND amount_cents=75000`, payment) != 1 {
				t.Fatal("the deposit isn't in trust")
			}
			sys := string(domain.SystemUserID)
			applied := r.f.count(`SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay_charge' AND entity_id=$1 AND field='applied_payment_id' AND actor_id=$2`, charge, sys)
			transfers := r.f.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id=$1 AND entry_type='transfer_to_operating'`, r.matter)
			if tc.applied > 0 {
				if applied != 1 || transfers != 1 || r.f.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id=$1 AND entry_type='transfer_to_operating' AND amount_cents=$2`, r.matter, -tc.applied) != 1 ||
					r.f.count(`SELECT count(*) FROM core.payments WHERE invoice_id=$1 AND method='internal_transfer' AND status='completed' AND amount_cents=$2`, inv, tc.applied) != 1 {
					t.Fatalf("application of %d: audited %d, transfers %d", tc.applied, applied, transfers)
				}
			} else if applied != 0 || transfers != 0 || r.f.count(`SELECT count(*) FROM core.payments WHERE invoice_id=$1 AND method='internal_transfer'`, inv) != 0 ||
				r.f.count(`SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay_charge' AND entity_id=$1 AND field='apply_pending' AND new_value='false' AND actor_id=$2`, charge, sys) != 1 {
				t.Fatalf("an invoice paid in full: audited %d, transfers %d", applied, transfers)
			}
			if n := r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'error_code'='PAY-AUTOPAY-APPLY'`); n != 0 {
				t.Fatalf("%d application failures logged for staff", n)
			}
		})
	}
}

// TestAutopayTwoCoresApplicationHoldsTheBalance: with payments.autopay_apply_to_invoice
// on, a second core on the same database records a payment by hand on the invoice at the
// moment the application has read the balance in its transaction and sized the transfer,
// before it applies it.
//
// locked: the application holds the invoice's row lock, so the second core's payment waits
// for it. The application pays the whole balance, and the payment then reads a paid
// invoice and is refused as more than the balance due.
//
// stale: with the lock turned off, the payment commits first and the transfer sized before
// it no longer fits. That isn't a refusal: apply_pending stays set and nothing is logged
// for staff, so the poll's pass over waiting applications sizes it again and applies only
// what remains, and the invoice ends paid.
func TestAutopayTwoCoresApplicationHoldsTheBalance(t *testing.T) {
	for _, stale := range []bool{false, true} {
		name := "locked"
		if stale {
			name = "stale"
		}
		t.Run(name, func(t *testing.T) {
			r := newAutopayRig(t)
			r.f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": true})
			inv, due := r.invoice(t, r.matter, 25, 300_00)
			charge, _, _, _ := r.charge(t, inv)

			// The second core's connections carry their own application_name, so the hook can
			// see its payment waiting on a lock.
			app := "togavsu-second-core-" + name
			cfg := r.f.cfg
			u, err := url.Parse(cfg.DatabaseURL)
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			q.Set("application_name", app)
			u.RawQuery = q.Encode()
			cfg.DatabaseURL = u.String()
			other, err := Open(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = other.Close() })
			p := testkit.Caller(t, r.f.app.Identity, r.f.admin.kit()).Principal
			hand := billing.PaymentInput{ContactID: domain.ID(r.contact), MatterID: domain.ID(r.matter), AmountCents: 25000,
				Destination: billing.DestOperating, Method: "check", InvoiceID: domain.ID(inv)}

			billing.SkipInvoiceLockForTest(stale)
			t.Cleanup(func() { billing.SkipInvoiceLockForTest(false) })
			var entered atomic.Bool
			done := make(chan error, 1)
			billing.OnAutopayApplyFitForTest(func(id domain.ID) {
				if string(id) != inv || !entered.CompareAndSwap(false, true) {
					return
				}
				// The payment's own after-commit work waits behind the running poll in
				// production; here it is stopped until the payment is done.
				billing.StopAutopaySyncForTest(true)
				go func() {
					_, err := other.Billing.CreatePayment(context.Background(), p, hand)
					done <- err
				}()
				for {
					if len(done) > 0 {
						return
					}
					var waiting int
					if err := r.f.app.Pool.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND wait_event_type='Lock'`, app).Scan(&waiting); err != nil {
						t.Error(err)
						return
					}
					if waiting > 0 {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
			})
			t.Cleanup(func() { billing.OnAutopayApplyFitForTest(nil) })
			r.reach(t, due)
			r.poll(t)
			billing.OnAutopayApplyFitForTest(nil)
			if !entered.Load() {
				t.Fatal("the application never sized a transfer")
			}
			payErr := <-done
			billing.StopAutopaySyncForTest(false)
			billing.SkipInvoiceLockForTest(false)

			applied := int64(75000)
			if stale {
				if payErr != nil {
					t.Fatalf("the second core's payment: %v", payErr)
				}
				// The poll's own pass over waiting applications sized it again already; a
				// later tick finds nothing left to apply.
				r.poll(t)
				applied = 50000
			} else {
				var api *domain.APIError
				if !errors.As(payErr, &api) || api.Code != domain.CodeValidation {
					t.Fatalf("the second core's payment against a paid invoice: %v", payErr)
				}
			}
			var balance int64
			var status string
			if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents, status FROM core.invoices WHERE id=$1`, inv).Scan(&balance, &status); err != nil {
				t.Fatal(err)
			}
			if balance != 0 || status != "paid" {
				t.Fatalf("invoice after the application: balance %d, status %s", balance, status)
			}
			if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND NOT apply_pending`, charge) != 1 {
				t.Fatal("the charge is still waiting to be applied")
			}
			sys := string(domain.SystemUserID)
			if n := r.f.count(`SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay_charge' AND entity_id=$1 AND field='applied_payment_id' AND actor_id=$2`, charge, sys); n != 1 {
				t.Fatalf("application audited %d times", n)
			}
			if r.f.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id=$1 AND entry_type='transfer_to_operating'`, r.matter) != 1 ||
				r.f.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id=$1 AND entry_type='transfer_to_operating' AND amount_cents=$2`, r.matter, -applied) != 1 ||
				r.f.count(`SELECT count(*) FROM core.payments WHERE invoice_id=$1 AND method='internal_transfer' AND status='completed' AND amount_cents=$2`, inv, applied) != 1 {
				t.Fatalf("the application didn't transfer %d once", applied)
			}
			if n := r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'error_code'='PAY-AUTOPAY-APPLY'`); n != 0 {
				t.Fatalf("%d application failures logged for staff", n)
			}
		})
	}
}

// TestAutopayMissedChargeEmailKeepsTheWall: a LawPay autopay charge that can't be
// recorded emails the missed-charge alert. On a walled matter the attorney on the wall
// gets the details; the admin gets the full alert and the extra address gets only the
// walled note.
func TestAutopayMissedChargeEmailKeepsTheWall(t *testing.T) {
	r := newAutopayRig(t)
	f := r.f
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.missed_charge_email_extra", map[string]any{"value": "books@outside.example"})
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, _, _, _ := r.charge(t, inv)
	if err := f.app.Practice.SetWall(context.Background(), domain.SystemPrincipal(), domain.ID(r.matter), []domain.ID{domain.ID(f.attyID)}); err != nil {
		t.Fatal(err)
	}
	// The source payment's trust account is closed, so the deposit can't be recorded.
	other := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/trust-accounts", map[string]any{"bank": "Synthetic Bank", "name": "Second IOLTA", "iolta": true, "last_four": "5353"}).json, "id")
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.core_trust_account", map[string]any{"value": other})
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/trust-accounts/"+f.account, map[string]any{"active": false})
	r.reach(t, due)
	_ = f.app.Billing.PollAutopay(context.Background())
	if f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid'`, charge) != 0 {
		t.Fatal("the charge was recorded")
	}
	if !mailWith(f.smtp.to(attyEmail), "LawPay charge could not be recorded") {
		t.Fatal("the attorney on the wall got no missed-charge email")
	}
	if !mailWith(f.smtp.to(adminEmail), "LawPay charge could not be recorded") {
		t.Fatal("administrator did not receive the full alert")
	}
	for _, to := range []string{"books@outside.example"} {
		got := f.smtp.to(to)
		if !mailWith(got, "The matter is walled, so this email doesn't name it") {
			t.Fatalf("%s got no walled note", to)
		}
		for _, leak := range []string{"Placeholder", "could not be recorded", "Sample"} {
			if mailWith(got, leak) {
				t.Fatalf("%s outside the wall was told %q", to, leak)
			}
		}
	}
}

// TestAutopayEnrollmentMissedChargeEmailKeepsTheWall: the client ticks the autopay box
// on a walled matter, LawPay approves the deposit, and the deposit can't be recorded. The
// missed-charge email keeps the wall: the lead attorney on the wall gets the client, matter,
// amount and transaction; the admin gets the full alert and the extra address gets only the
// note that names nothing.
func TestAutopayEnrollmentMissedChargeEmailKeepsTheWall(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", apClientEmail, nil)
	kit, clientUser := testkit.EnrollUser(t, f.app.Identity, f.srv.URL, f.admin.kit(), "PMS Client", apClientEmail, domain.ID(contact), domain.RoleClient)
	c := wrapClient(kit)
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/lawpay.missed_charge_email_extra", map[string]any{"value": "books@outside.example"})
	if err := f.app.Practice.SetWall(context.Background(), domain.SystemPrincipal(), domain.ID(matter), []domain.ID{domain.ID(f.attyID), clientUser}); err != nil {
		t.Fatal(err)
	}
	init := c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter})
	offer, _ := init.json["autopay"].(map[string]any)
	if offer == nil || offer["offered"] != true {
		t.Fatalf("autopay offer: %s", init.body)
	}
	r := &autopayRig{f: f, g: g, matter: matter, contact: contact, client: c}
	r.refuseInserts(t, "billing_records", "NEW.kind = 'payment' AND NEW.matter_id = '"+matter+"'")
	charges := g.ChargeCalls
	res := c.do("POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": str(t, init.json, "session_token"),
		"amount_cents": 12345, "autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": str(t, offer, "authorization_text")})
	if res.code != http.StatusInternalServerError || res.json["code"] != "post_charge_write_failed" || g.ChargeCalls != charges+1 {
		t.Fatalf("payment write should fail after LawPay approved the charge: %d %s", res.code, res.body)
	}
	tx := str(t, res.json, "lawpay_transaction_id")
	if f.count(`SELECT count(*) FROM core.invoice_autopay WHERE matter_id=$1`, matter) != 0 {
		t.Fatal("autopay turned on without its payment")
	}
	atty := unfold(f.smtp.to(attyEmail))
	for _, want := range []string{"LawPay charge could not be recorded", "Placeholder", tx, "123.45"} {
		if !mailWith(atty, want) {
			t.Fatalf("the lead attorney on the wall was not told %q", want)
		}
	}
	if !mailWith(f.smtp.to(adminEmail), "LawPay charge could not be recorded") {
		t.Fatal("administrator did not receive the full alert")
	}
	for _, to := range []string{"books@outside.example"} {
		got := unfold(f.smtp.to(to))
		if !mailWith(got, "The matter is walled, so this email doesn't name it") {
			t.Fatalf("%s got no walled note", to)
		}
		for _, leak := range []string{"Placeholder", "Sample", tx, "123.45", "12345", "could not be recorded", matter, contact} {
			if mailWith(got, leak) {
				t.Fatalf("%s outside the wall was told %q", to, leak)
			}
		}
	}
}

// TestAutopayBankAccountOnThePortalPayPage: the client's pay page offers a bank account
// (ACH) in LawPay's Hosted Fields beside the card (PRD 5.2 and 5.7). A bank token makes
// the deposit, recorded as ACH, and turns autopay on from that charge, so the next invoice
// is scheduled on the same bank account. TestAutopayPLN13KeepsNoSecrets/bank checks the same
// bank account run for leaked numbers, tokens and keys.
func TestAutopayBankAccountOnThePortalPayPage(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Sample v. Placeholder", apClientEmail, nil)
	c := pmsClient(t, f, contact, apClientEmail)
	page := c.must(http.StatusOK, "GET", "/portal/pay?matter_id="+matter, nil).body
	for _, want := range []string{`name="pay_with" value="card"`, `name="pay_with" value="bank"`, "Bank account (ACH)", `id="routing-number"`, `id="bank-account-number"`, `id="bank-account-type"`, `id="bank-holder"`, "card or bank account, up to"} {
		if !strings.Contains(page, want) {
			t.Fatalf("pay page lacks %s", want)
		}
	}
	js := c.must(http.StatusOK, "GET", "/portal/pay/hostedfields.js", nil).body
	for _, want := range []string{"bank_account_number", "routing_number", "account_holder_type", "account_type", "given_name", "surname"} {
		if !strings.Contains(js, want) {
			t.Fatalf("pay script lacks %s", want)
		}
	}
	init := c.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": matter})
	offer, _ := init.json["autopay"].(map[string]any)
	if offer == nil || offer["offered"] != true {
		t.Fatalf("autopay offer: %s", init.body)
	}
	res := c.must(http.StatusOK, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.BankToken, "session_token": str(t, init.json, "session_token"),
		"amount_cents": 10000, "autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": str(t, offer, "authorization_text")})
	tx := str(t, res.json, "lawpay_transaction_id")
	if f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND reference_number=$2 AND method='ach' AND destination='trust'`, str(t, res.json, "payment_id"), tx) != 1 {
		t.Fatalf("bank deposit not recorded as ACH: %s", res.body)
	}
	if f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND source_charge_id=$2 AND status='active'`, str(t, res.json, "autopay_id"), tx) != 1 {
		t.Fatalf("autopay from the bank deposit: %s", res.body)
	}
	r := &autopayRig{f: f, g: g, matter: matter, contact: contact, client: c}
	invoice, _ := r.invoice(t, matter, 10, 30000)
	if _, scheduled, status, _ := r.charge(t, invoice); status != "scheduled" || scheduled == "" {
		t.Fatalf("invoice charge from the bank account: %s %s", scheduled, status)
	}
}

// refuseInserts makes the database refuse every insert into the core table whose new row
// matches when (an SQL condition on NEW), as a failed write at that step would. The func it
// returns lets those inserts through again, as the test's cleanup does.
func (r *autopayRig) refuseInserts(t *testing.T, table, when string) func() {
	t.Helper()
	return r.refuse(t, "INSERT", table, when)
}

// refuseUpdates is refuseInserts for updates: the database refuses every update of the core
// table whose new row matches when.
func (r *autopayRig) refuseUpdates(t *testing.T, table, when string) func() {
	t.Helper()
	return r.refuse(t, "UPDATE", table, when)
}

func (r *autopayRig) refuse(t *testing.T, op, table, when string) func() {
	t.Helper()
	trigger := "synthetic_refuse_" + table
	if op != "INSERT" {
		trigger = "synthetic_refuse_" + strings.ToLower(op) + "_" + table
	}
	for _, q := range []string{
		`CREATE OR REPLACE FUNCTION core.synthetic_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic refused write'; END $$`,
		`CREATE TRIGGER ` + trigger + ` BEFORE ` + op + ` ON core.` + table + ` FOR EACH ROW WHEN (` + when + `) EXECUTE FUNCTION core.synthetic_refuse()`,
	} {
		if _, err := r.f.app.Pool.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	allow := func() {
		if _, err := r.f.app.Pool.Exec(`DROP TRIGGER IF EXISTS ` + trigger + ` ON core.` + table); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(allow)
	return allow
}

// TestAutopayFinishesItsWorkAfterACrash: core stops right after a billing write commits,
// before it asks LawPay anything. The write saved the autopay work with the invoice change,
// so the next timed read cancels the charge of an invoice paid by hand and schedules the
// invoice that was sent.
func TestAutopayFinishesItsWorkAfterACrash(t *testing.T) {
	r := newAutopayRig(t)
	inv, _ := r.invoice(t, r.matter, 25, 300_00)
	_, sid, _, _ := r.charge(t, inv)

	billing.StopAutopaySyncForTest(true)
	t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
	r.f.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": r.contact, "matter_id": r.matter, "amount_cents": 75000,
		"destination": "operating", "method": "check", "invoice_id": inv})
	next, due := r.invoice(t, r.matter, 10, 300_00)
	if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringActive || r.g.RecurringCalls["ScheduleFromCharge"] != 1 {
		t.Fatalf("LawPay was asked before the crash: %s %v", rec.Status, r.g.RecurringCalls)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id IN ($1, $2) AND sent`, inv, next) != 2 {
		t.Fatal("the writes didn't save their autopay work")
	}

	billing.StopAutopaySyncForTest(false)
	r.poll(t)
	if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("the paid invoice's charge after the read: %s", rec.Status)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv) != 0 {
		t.Fatal("the paid invoice is still scheduled")
	}
	_, nsid, status, amount := r.charge(t, next)
	if rec, _ := r.g.GetScheduled(context.Background(), nsid); status != "scheduled" || amount != 30000 || rec.Schedule.Start != due || rec.Status != adapters.RecurringActive {
		t.Fatalf("the sent invoice after the read: %s %d %+v", status, amount, rec)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync`) != 0 {
		t.Fatal("finished work was left to do again")
	}
	r.poll(t)
	if r.g.RecurringCalls["ScheduleFromCharge"] != 2 {
		t.Fatalf("a second read scheduled again: %v", r.g.RecurringCalls)
	}
}

// Recover a paid invoice's saved sync after its scheduled date arrives, before the
// provider collects the charge. No cancel had been sent when the core stopped.
func TestAutopayRecoveryCancelsPaidInvoiceAfterDueDate(t *testing.T) {
	r := newAutopayRig(t)
	inv, _ := r.invoice(t, r.matter, 25, 300_00)
	_, sid, _, _ := r.charge(t, inv)
	billing.StopAutopaySyncForTest(true)
	t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
	r.payByHand(inv)
	if r.lawPayCancels(inv, "waiting") != 0 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv) != 1 {
		t.Fatal("fixture must have saved work but no cancel call")
	}
	if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_charges SET scheduled_for='2020-01-01' WHERE invoice_id=$1`, inv); err != nil {
		t.Fatal(err)
	}
	billing.StopAutopaySyncForTest(false)
	r.poll(t)
	if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("paid invoice remained scheduled: %s", rec.Status)
	}
	if n := r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv); n != 0 {
		t.Fatal("completed sync was not removed")
	}
}

// TestAutopayNewSourceMovesChargesAfterACrash: the client pays again from a bank account
// with the autopay box ticked, and core stops right after the new autopay commits, before
// it moves the invoice's charge off the card. The replacement saved that work with the new
// source, so the next minute tick cancels the card's charge at LawPay and schedules the
// invoice on the bank account, and on the due date LawPay charges the bank account once
// and never the card.
func TestAutopayNewSourceMovesChargesAfterACrash(t *testing.T) {
	r := newAutopayRig(t)
	ctx := context.Background()
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	_, card, _, amount := r.charge(t, inv)
	if r.g.RecurringToken(card) != fake.CardToken {
		t.Fatalf("the first charge isn't on the card: %q", r.g.RecurringToken(card))
	}

	billing.StopAutopaySyncForTest(true)
	t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
	init := r.client.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": r.matter})
	res := r.client.must(http.StatusOK, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.BankToken, "session_token": str(t, init.json, "session_token"),
		"amount_cents": 10000, "autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": str(t, init.json, "autopay", "authorization_text")})
	bank := str(t, res.json, "autopay_id")
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='stopped'`, r.autopayID) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='active' AND source_charge_id=$2`, bank, str(t, res.json, "lawpay_transaction_id")) != 1 {
		t.Fatalf("the bank account didn't replace the card: %s", res.body)
	}
	if rec, _ := r.g.GetScheduled(ctx, card); rec.Status != adapters.RecurringActive || r.g.RecurringCalls["CancelScheduled"] != 0 || r.g.RecurringCalls["ScheduleFromCharge"] != 1 {
		t.Fatalf("LawPay was asked before the crash: %s %v", rec.Status, r.g.RecurringCalls)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1 AND sent`, inv) != 1 {
		t.Error("the new source committed without the work of moving the card's charge")
	}

	billing.StopAutopaySyncForTest(false)
	if err := r.f.app.Billing.PollAutopayIfDue(ctx); err != nil {
		t.Fatal(err)
	}
	if rec, _ := r.g.GetScheduled(ctx, card); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("the card's charge after the next tick: %s", rec.Status)
	}
	id, moved, status, moveAmount := r.charge(t, inv)
	rec, _ := r.g.GetScheduled(ctx, moved)
	if moved == card || status != "scheduled" || moveAmount != amount || rec.Status != adapters.RecurringActive || rec.Schedule.Start != due ||
		r.g.RecurringToken(moved) != fake.BankToken || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND autopay_id=$2`, id, bank) != 1 {
		t.Fatalf("the invoice after the next tick: %s %s %d %+v on %q", moved, status, moveAmount, rec, r.g.RecurringToken(moved))
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync`) != 0 {
		t.Fatal("finished work was left to do again")
	}

	r.reach(t, due)
	r.poll(t)
	if occ, err := r.g.ListOccurrences(ctx, card); err != nil || len(occ) != 0 {
		t.Fatalf("LawPay charged the replaced card: %+v %v", occ, err)
	}
	if occ, err := r.g.ListOccurrences(ctx, moved); err != nil || len(occ) != 1 {
		t.Fatalf("the bank account's charge on its date: %+v %v", occ, err)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='paid'`, inv) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid'`, id) != 1 {
		t.Fatal("the invoice wasn't paid once, from the bank account")
	}
}

// TestAutopayReplacesAChargeAfterAFailedSchedule: a write-off moves the invoice's charge.
// LawPay cancels the old charge, then saving the new schedule call fails. The invoice's
// work stays saved, so the next timed read schedules the new balance.
func TestAutopayReplacesAChargeAfterAFailedSchedule(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	_, first, _, _ := r.charge(t, inv)

	allow := r.refuseInserts(t, "invoice_autopay_module_calls", "NEW.operation = 'schedule_invoice'")
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/write-off", map[string]any{"amount_cents": 25000, "reason": "Synthetic courtesy credit"})
	if rec, _ := r.g.GetScheduled(context.Background(), first); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("old charge %s", rec.Status)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv) != 0 {
		t.Fatal("a new charge was recorded while its call couldn't be saved")
	}

	allow()
	r.poll(t)
	_, second, status, amount := r.charge(t, inv)
	rec, _ := r.g.GetScheduled(context.Background(), second)
	if second == first || status != "scheduled" || amount != 50000 || rec.AmountCents != 50000 || rec.Schedule.Start != due {
		t.Fatalf("after the read: %s %s %d %+v", second, status, amount, rec)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync`) != 0 {
		t.Fatal("finished work was left to do again")
	}
}

// TestAutopayScheduleUnknownCommitsWithItsHold: a LawPay schedule call still unclear on its
// date is answered outcome_unknown in the same transaction that saves the schedule_unknown
// hold. When saving the hold fails, the call stays waiting, and the next read answers it
// and holds the invoice.
func TestAutopayScheduleUnknownCommitsWithItsHold(t *testing.T) {
	r := newAutopayRig(t)
	r.g.Script("lost", "network")
	inv, _ := r.invoice(t, r.matter, 25, 300_00)
	if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_module_calls SET scheduled_for = '2020-01-01' WHERE invoice_id=$1 AND status='waiting'`, inv); err != nil {
		t.Fatal(err)
	}
	allow := r.refuseInserts(t, "invoice_autopay_charges", "NEW.attention = 'schedule_unknown'")
	_ = r.f.app.Billing.PollAutopay(context.Background())
	if r.lawPayCalls(inv, "waiting") != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND outcome='outcome_unknown'`, inv) != 0 {
		t.Fatal("the call was answered without the hold on its invoice")
	}

	allow()
	r.poll(t)
	if r.lawPayCalls(inv, "waiting") != 0 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND outcome='outcome_unknown'`, inv) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND attention='schedule_unknown' AND status='cancelled'`, inv) != 1 {
		t.Fatal("the next read didn't answer the call and hold the invoice")
	}
}

// TestAutopayWriteDuringASyncIsCompared: a payment commits while the sync of a sent
// invoice has read the invoice but not yet saved its schedule call. The sync's claim reads
// the invoice again under its lock, finds the balance changed and asks LawPay for nothing;
// the invoice's work stays saved, so the next read schedules the new balance.
func TestAutopayWriteDuringASyncIsCompared(t *testing.T) {
	r := newAutopayRig(t)
	// The send's own work is left for the timed read, so the read's sync is the only one.
	billing.StopAutopaySyncForTest(true)
	t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	billing.StopAutopaySyncForTest(false)

	var once sync.Once
	paid := 0
	billing.OnAutopayInvoiceReadForTest(func(id domain.ID) {
		if string(id) != inv {
			return
		}
		once.Do(func() {
			// The payment's own after-commit work waits behind this sync in production; here it
			// is stopped, as a crash would, so only the saved row can finish the work.
			billing.StopAutopaySyncForTest(true)
			defer billing.StopAutopaySyncForTest(false)
			paid = r.f.admin.do("POST", "/api/v1/payments", map[string]any{"contact_id": r.contact, "matter_id": r.matter, "amount_cents": 25000,
				"destination": "operating", "method": "check", "invoice_id": inv}).code
		})
	})
	t.Cleanup(func() { billing.OnAutopayInvoiceReadForTest(nil) })
	r.poll(t)
	billing.OnAutopayInvoiceReadForTest(nil)
	if paid != http.StatusCreated {
		t.Fatalf("payment during the sync: %d", paid)
	}
	if n := r.g.RecurringCalls["ScheduleFromCharge"]; n != 0 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv) != 0 {
		t.Fatalf("the sync scheduled the balance it read before the payment: %d LawPay requests", n)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv) != 1 {
		t.Fatal("the invoice's work wasn't kept after the payment")
	}

	r.poll(t)
	_, sid, status, amount := r.charge(t, inv)
	rec, _ := r.g.GetScheduled(context.Background(), sid)
	if status != "scheduled" || amount != 50000 || rec.AmountCents != 50000 || rec.Schedule.Start != due {
		t.Fatalf("after the next read: charge %s %s %d, LawPay %+v", sid, status, amount, rec)
	}
	if n := r.g.RecurringCalls["ScheduleFromCharge"]; n != 1 || len(r.g.RecurringIDs()) != 1 {
		t.Fatalf("LawPay got %d schedule requests and holds %d schedules", n, len(r.g.RecurringIDs()))
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync`) != 0 {
		t.Fatal("finished work was left to do again")
	}
}

// TestAutopayTwoCoresScheduleAnInvoiceOnce: during a core swap an old and a new core run on
// one database. The first core's sync reads a sent invoice with no charge; before it saves
// its schedule call, the second core's sync schedules the invoice and records the charge.
// The first core finds the invoice decided in Postgres and asks LawPay for nothing, so
// LawPay holds one schedule for the invoice and Togavsu records one charge.
func TestAutopayTwoCoresScheduleAnInvoiceOnce(t *testing.T) {
	r := newAutopayRig(t)
	// The send's own work is left for the timed reads, so the two cores' syncs are the only ones.
	billing.StopAutopaySyncForTest(true)
	t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	billing.StopAutopaySyncForTest(false)

	other, err := Open(context.Background(), r.f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })

	var entered atomic.Bool
	var otherErr error
	billing.OnAutopayInvoiceReadForTest(func(id domain.ID) {
		if string(id) != inv || !entered.CompareAndSwap(false, true) {
			return
		}
		otherErr = other.Billing.PollAutopay(context.Background())
	})
	t.Cleanup(func() { billing.OnAutopayInvoiceReadForTest(nil) })
	_ = r.f.app.Billing.PollAutopay(context.Background())
	billing.OnAutopayInvoiceReadForTest(nil)
	if !entered.Load() || otherErr != nil {
		t.Fatalf("the second core's sync: ran %v, %v", entered.Load(), otherErr)
	}

	if n := r.g.RecurringCalls["ScheduleFromCharge"]; n != 1 || len(r.g.RecurringIDs()) != 1 {
		t.Fatalf("LawPay got %d schedule requests and holds %d schedules for one invoice", n, len(r.g.RecurringIDs()))
	}
	_, sid, status, amount := r.charge(t, inv)
	rec, _ := r.g.GetScheduled(context.Background(), sid)
	if status != "scheduled" || amount != 75000 || rec.Status != adapters.RecurringActive || rec.Schedule.Start != due {
		t.Fatalf("the charge: %s %d, LawPay %+v", status, amount, rec)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND operation='schedule_invoice'`, inv) != 1 ||
		r.lawPayCalls(inv, "waiting") != 0 {
		t.Fatal("the invoice has more than its one schedule call and charge")
	}

	// A later read by either core keeps the one charge.
	r.poll(t)
	if err := other.Billing.PollAutopay(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.g.RecurringCalls["ScheduleFromCharge"] != 1 {
		t.Fatalf("a later read scheduled again: %v", r.g.RecurringCalls)
	}
}

// TestAutopayTwoCoresKeepWorkSavedAfterTheirRead: a part payment on a scheduled invoice
// saves its autopay work as a new row, and two cores on one database both read that row.
// While the first core's sync waits after its read, the second core's sync moves the charge
// and deletes the row, then a payment of the rest commits and saves the invoice's work as a
// new row. The first core's sync then finishes and must delete only the row it read: the
// last payment's row stays, and the next read cancels the paid invoice's charge.
func TestAutopayTwoCoresKeepWorkSavedAfterTheirRead(t *testing.T) {
	r := newAutopayRig(t)
	inv, _ := r.invoice(t, r.matter, 25, 300_00)
	// The part payment's own work is left for the timed reads, so the two cores' syncs are
	// the only ones.
	billing.StopAutopaySyncForTest(true)
	t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
	r.f.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": r.contact, "matter_id": r.matter, "amount_cents": 25000,
		"destination": "operating", "method": "check", "invoice_id": inv})
	billing.StopAutopaySyncForTest(false)

	other, err := Open(context.Background(), r.f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })

	var entered atomic.Bool
	var otherErr error
	paid := 0
	billing.OnAutopayInvoiceReadForTest(func(id domain.ID) {
		if string(id) != inv || !entered.CompareAndSwap(false, true) {
			return
		}
		otherErr = other.Billing.PollAutopay(context.Background())
		// The payment's own after-commit work waits behind the first sync in production; here
		// it is stopped, as a crash would, so only the saved row can finish the work.
		billing.StopAutopaySyncForTest(true)
		defer billing.StopAutopaySyncForTest(false)
		paid = r.f.admin.do("POST", "/api/v1/payments", map[string]any{"contact_id": r.contact, "matter_id": r.matter, "amount_cents": 50000,
			"destination": "operating", "method": "check", "invoice_id": inv}).code
	})
	t.Cleanup(func() { billing.OnAutopayInvoiceReadForTest(nil) })
	_ = r.f.app.Billing.PollAutopay(context.Background())
	billing.OnAutopayInvoiceReadForTest(nil)
	if !entered.Load() || otherErr != nil || paid != http.StatusCreated {
		t.Fatalf("the second core's sync: ran %v, %v; payment %d", entered.Load(), otherErr, paid)
	}
	_, sid, status, amount := r.charge(t, inv)
	if status != "scheduled" || amount != 50000 {
		t.Fatalf("the second core didn't move the charge: %s %d", status, amount)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv) != 1 {
		t.Fatal("the first core's sync deleted the work the payment saved after its read")
	}

	r.poll(t)
	if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("the paid invoice's charge at LawPay: %s", rec.Status)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv) != 0 {
		t.Fatal("the paid invoice is still scheduled")
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync`) != 0 {
		t.Fatal("finished work was left to do again")
	}
}

// TestAutopayCancelKeepsItsWorkUntilReplaced: a write-off moves the invoice's charge and
// LawPay never sees the cancel. The invoice's work stays saved while the cancel waits. The
// next read confirms the cancel, then saving the replacement fails, as a crash there would;
// the work is still saved, and the read after that schedules the new balance.
func TestAutopayCancelKeepsItsWorkUntilReplaced(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	_, first, _, _ := r.charge(t, inv)

	r.g.Script("cancel_network")
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/write-off", map[string]any{"amount_cents": 25000, "reason": "Synthetic courtesy credit"})
	if r.lawPayCancels(inv, "waiting") != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv) != 1 {
		t.Errorf("after an unclear cancel: waiting cancels %d, saved work %d", r.lawPayCancels(inv, "waiting"),
			r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv))
	}

	allow := r.refuseInserts(t, "invoice_autopay_module_calls", "NEW.operation = 'schedule_invoice'")
	_ = r.f.app.Billing.PollAutopay(context.Background())
	if rec, _ := r.g.GetScheduled(context.Background(), first); rec.Status != adapters.RecurringCancelled || r.lawPayCancels(inv, "answered") != 1 {
		t.Fatalf("the retried cancel: %s", rec.Status)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv) != 0 {
		t.Fatal("a new charge was recorded while its call couldn't be saved")
	}

	allow()
	r.poll(t)
	_, second, status, amount := r.charge(t, inv)
	rec, _ := r.g.GetScheduled(context.Background(), second)
	if second == first || status != "scheduled" || amount != 50000 || rec.AmountCents != 50000 || rec.Schedule.Start != due {
		t.Fatalf("after the read: %s %s %d %+v", second, status, amount, rec)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync`) != 0 {
		t.Fatal("finished work was left to do again")
	}
}

// TestAutopayTickFinishesWorkBeforeThePollInterval: the minute tick finishes saved autopay
// work and sends a waiting cancel again on every tick, though LawPay's charges are read
// only every payments.plan_poll_minutes.
func TestAutopayTickFinishesWorkBeforeThePollInterval(t *testing.T) {
	r := newAutopayRig(t)
	ctx := context.Background()
	paid, _ := r.invoice(t, r.matter, 25, 300_00)
	_, sid, _, _ := r.charge(t, paid)
	// The first tick reads, so the next read waits for the 60-minute interval.
	if err := r.f.app.Billing.PollAutopayIfDue(ctx); err != nil {
		t.Fatal(err)
	}

	r.g.Script("cancel_network")
	r.payByHand(paid)
	if r.lawPayCancels(paid, "waiting") != 1 {
		t.Fatal("the unclear cancel wasn't kept")
	}
	billing.StopAutopaySyncForTest(true)
	t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
	sent, due := r.invoice(t, r.matter, 10, 300_00)
	billing.StopAutopaySyncForTest(false)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, sent) != 0 {
		t.Fatal("the send was worked before the crash")
	}

	if err := r.f.app.Billing.PollAutopayIfDue(ctx); err != nil {
		t.Fatal(err)
	}
	if rec, _ := r.g.GetScheduled(ctx, sid); rec.Status != adapters.RecurringCancelled || r.lawPayCancels(paid, "waiting") != 0 {
		t.Fatalf("the waiting cancel on the next tick: %s", rec.Status)
	}
	_, nsid, status, amount := r.charge(t, sent)
	if rec, _ := r.g.GetScheduled(ctx, nsid); status != "scheduled" || amount != 30000 || rec.Schedule.Start != due {
		t.Fatalf("the saved send on the next tick: %s %d %+v", status, amount, rec)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync`) != 0 {
		t.Fatal("finished work was left to do again")
	}
}

// TestAutopayLawPayCancelAnswerCommitsWithItsFlag: LawPay refuses a cancel, and saving the
// charge's staff flag fails. The cancel's answer is saved only with the flag, so the
// cancel stays waiting and the next read sends it again.
func TestAutopayLawPayCancelAnswerCommitsWithItsFlag(t *testing.T) {
	r := newAutopayRig(t)
	inv, _ := r.invoice(t, r.matter, 25, 300_00)
	_, sid, _, _ := r.charge(t, inv)

	allow := r.refuseUpdates(t, "invoice_autopay_charges", "NEW.attention = 'cancel_unknown'")
	r.g.Script("invalid")
	r.payByHand(inv)
	if r.lawPayCancels(inv, "waiting") != 1 || r.lawPayCancels(inv, "answered") != 0 {
		t.Fatalf("after a failed flag write: waiting cancels %d, answered %d", r.lawPayCancels(inv, "waiting"), r.lawPayCancels(inv, "answered"))
	}
	if _, _, status, _ := r.charge(t, inv); status != "scheduled" {
		t.Fatalf("charge after a failed flag write: %s", status)
	}

	allow()
	r.poll(t)
	if rec, _ := r.g.GetScheduled(context.Background(), sid); rec.Status != adapters.RecurringCancelled {
		t.Fatalf("the cancel sent again: %s", rec.Status)
	}
	if _, _, status, _ := r.charge(t, inv); status != "cancelled" || r.lawPayCancels(inv, "waiting") != 0 {
		t.Fatalf("after the read: charge %s, waiting cancels %d", status, r.lawPayCancels(inv, "waiting"))
	}
}
