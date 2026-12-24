package core

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// TestPaymentRefundsAPI is CORE-24 on the running core: create/list/complete a refund on a
// completed operating payment, refuse an over-remaining amount, and post a trust refund
// ledger row in the same transaction.
func TestPaymentRefundsAPI(t *testing.T) {
	x := newExt(t)
	matter, clientID := x.matter("Refund Estate", "refund@client.example", nil)
	x.timeEntry(matter, 10, 200_00)
	drafts := x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter})
	list := items(t, drafts)
	invID := list[0]["id"].(string)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+invID+"/approve", nil)
	sent := x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+invID+"/send", map[string]any{"deliver": "file"})
	total := int64(sent.json["total_cents"].(float64))

	pay := x.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": clientID, "matter_id": matter, "amount_cents": total,
		"destination": "operating", "method": "check", "invoice_id": invID,
	}).json
	payID := str(t, pay, "id")

	if r := x.acct.do("POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{
		"amount_cents": 50_00, "reason": "partial", "status": "completed",
	}); r.code != http.StatusForbidden {
		t.Fatalf("accountant refund: %d %v", r.code, r.json)
	}

	// Staff record refunds as attorneys do.
	ref := x.staff.must(http.StatusCreated, "POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{
		"amount_cents": 50_00, "reason": "client dispute", "status": "completed",
	}).json
	if ref["status"] != "completed" || int64(ref["amount_cents"].(float64)) != 50_00 {
		t.Fatalf("refund: %v", ref)
	}
	got := x.atty.must(http.StatusOK, "GET", "/api/v1/payments/"+payID, nil).json
	if int64(got["refunded_cents"].(float64)) != 50_00 || got["refund_state"] != "partial" || got["status"] != "completed" {
		t.Fatalf("payment: %v", got)
	}
	listed := x.atty.must(http.StatusOK, "GET", "/api/v1/payments/"+payID+"/refunds", nil).json
	if data, _ := listed["data"].([]any); len(data) != 1 {
		t.Fatalf("list: %v", listed)
	}

	if r := x.atty.do("POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{
		"amount_cents": total, "reason": "too much",
	}); r.code != http.StatusBadRequest || r.json["code"] != "refund_exceeds_payment" {
		t.Fatalf("over-remaining: %d %v", r.code, r.json)
	}

	pending := x.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{
		"amount_cents": 25_00, "reason": "hold", "status": "pending",
	}).json
	refundID := str(t, pending, "id")
	x.atty.must(http.StatusOK, "POST", "/api/v1/payments/"+payID+"/refunds/"+refundID+"/status", map[string]any{"status": "pending"})
	x.atty.must(http.StatusOK, "POST", "/api/v1/payments/"+payID+"/refunds/"+refundID+"/status", map[string]any{"status": "completed"})

	listed2 := x.atty.must(http.StatusOK, "GET", "/api/v1/payments/"+payID+"/refunds", nil).json
	if data, _ := listed2["data"].([]any); len(data) != 2 {
		t.Fatalf("list after complete: %v", listed2)
	}
	got2 := x.atty.must(http.StatusOK, "GET", "/api/v1/payments/"+payID, nil).json
	if int64(got2["refunded_cents"].(float64)) != 75_00 || got2["refund_state"] != "partial" {
		t.Fatalf("payment after refunds: %v", got2)
	}

	trustPay := x.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": clientID, "matter_id": matter, "amount_cents": 100_00,
		"destination": "trust", "trust_account_id": x.account, "method": "ach",
	}).json
	trustID := str(t, trustPay, "id")
	tref := x.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+trustID+"/refunds", map[string]any{
		"amount_cents": 40_00, "reason": "overpayment", "status": "completed",
	}).json
	if tref["trust_entry_id"] == nil || tref["trust_entry_id"] == "" {
		t.Fatalf("trust refund entry: %v", tref)
	}
	if entries := x.count(`SELECT COUNT(*) FROM trust_ledger WHERE entry_type = 'refund' AND matter_id = $1`, matter); entries != 1 {
		t.Fatalf("trust refund ledger rows: %d", entries)
	}
	if rows := x.count(`SELECT COUNT(*) FROM payment_refunds WHERE payment_id = $1`, trustID); rows != 1 {
		t.Fatalf("payment_refunds projection: %d", rows)
	}
	if rows := x.count(`SELECT COUNT(*) FROM payments WHERE id = $1 AND refunded_cents = 4000`, trustID); rows != 1 {
		t.Fatalf("payments refund columns: %d", rows)
	}
}

// A flat fee applied from trust and then refunded can't be reversed in the trust ledger:
// the client would get the refunded money twice. The invoice and trust stay as they were.
func TestTrustFlatFeeReversalAfterRefundAPI(t *testing.T) {
	cases := []struct {
		name   string
		refund int64
		status string
	}{
		{name: "partial", refund: 200_00, status: "completed"},
		{name: "full", refund: 500_00, status: "completed"},
		{name: "pending", refund: 200_00, status: "pending"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := newExt(t)
			matter, clientID := x.matter("Refunded flat will "+tc.name, "flatref-"+tc.name+"@client.example", map[string]any{
				"billing_type": "flat", "flat_fee_cents": 500_00,
			})
			x.post(x.admin, matter, clientID, "deposit", 1000_00)
			drafts := x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter})
			invID := items(t, drafts)[0]["id"].(string)
			x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+invID+"/approve", nil)
			x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+invID+"/send", map[string]any{"deliver": "file"})

			x.atty.must(http.StatusOK, "POST", "/api/v1/billing/flat-fees/"+matter+"/apply", map[string]any{
				"client_id": clientID, "trust_account_id": x.account, "amount_cents": 500_00,
			})
			paid := x.atty.must(http.StatusOK, "GET", "/api/v1/invoices/"+invID, nil).json
			if paid["status"] != "paid" || int64(paid["amount_paid_cents"].(float64)) != 500_00 {
				t.Fatalf("invoice after flat-fee apply: %v", paid)
			}

			pays := items(t, x.atty.must(http.StatusOK, "GET", "/api/v1/payments?invoice_id="+invID, nil))
			if len(pays) != 1 {
				t.Fatalf("synced fee payments: %v", pays)
			}
			payID := str(t, pays[0], "id")

			ledger := items(t, x.atty.must(http.StatusOK, "GET", "/api/v1/trust-ledger?matter_id="+matter, nil))
			var entryID string
			for _, row := range ledger {
				if row["entry_type"] == "transfer_to_operating" {
					entryID = str(t, row, "id")
					break
				}
			}
			if entryID == "" {
				t.Fatalf("missing transfer_to_operating ledger entry: %v", ledger)
			}

			x.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+payID+"/refunds", map[string]any{
				"amount_cents": tc.refund, "reason": "fee refund", "status": tc.status,
			})
			before := x.atty.must(http.StatusOK, "GET", "/api/v1/invoices/"+invID, nil).json
			trustCents := func() int {
				return x.count(`SELECT COALESCE(SUM(amount_cents), 0) FROM trust_ledger WHERE matter_id = $1`, matter)
			}
			refused(t, x.atty.do("POST", "/api/v1/trust-ledger/"+entryID+"/reversals", map[string]any{"reason": "reversed after refund"}))
			refused(t, x.atty.do("POST", "/api/v1/payments/"+payID+"/reverse", map[string]any{"reason": "reversed after refund"}))

			got := x.atty.must(http.StatusOK, "GET", "/api/v1/invoices/"+invID, nil).json
			for _, k := range []string{"amount_paid_cents", "balance_due_cents", "status"} {
				if got[k] != before[k] {
					t.Fatalf("a refused reversal changed the invoice's %s from %v to %v", k, before[k], got[k])
				}
			}
			if trustCents() != 500_00 {
				t.Fatalf("a refused reversal left %d in trust", trustCents())
			}
		})
	}
}

// refused is the answer to reversing a payment made from trust that has a refund.
func refused(t *testing.T, r resp) {
	t.Helper()
	if r.code != http.StatusConflict || !strings.Contains(r.body, "refund") {
		t.Fatalf("reversing a refunded payment = %d %s", r.code, r.body)
	}
}

// $100 moves from trust to an invoice and $40 of it is refunded. Reversing the payment
// would put the full $100 back in trust, so the client would have $140. It is refused
// while the refund is pending or completed, and allowed once the refund failed.
func TestReversingARefundedTrustPaymentIsRefused(t *testing.T) {
	x := newExt(t)
	matter, clientID := x.matter("Refunded trust payment", "trustref@client.example", nil)
	x.post(x.admin, matter, clientID, "deposit", 300_00)
	x.timeEntry(matter, 20, 100_00)
	invID := items(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0]["id"].(string)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+invID+"/approve", nil)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+invID+"/send", map[string]any{"deliver": "file"})
	trustCents := func() int {
		return x.count(`SELECT COALESCE(SUM(amount_cents), 0) FROM trust_ledger WHERE matter_id = $1`, matter)
	}
	apply := func() (id, entry string) {
		t.Helper()
		x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+invID+"/apply-trust", map[string]any{"client_id": clientID, "trust_account_id": x.account, "amount_cents": 100_00})
		for _, p := range items(t, x.atty.must(http.StatusOK, "GET", "/api/v1/payments?invoice_id="+invID, nil)) {
			if p["status"] == "completed" && p["refund_state"] == "none" {
				return str(t, p, "id"), str(t, p, "trust_entry_id")
			}
		}
		t.Fatal("no payment from trust")
		return "", ""
	}
	refund := func(pay, status string) string {
		t.Helper()
		return str(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+pay+"/refunds", map[string]any{"amount_cents": 40_00, "reason": "Overbilled", "status": status}).json, "id")
	}

	pay, entry := apply()
	ref := refund(pay, "pending")
	refused(t, x.atty.do("POST", "/api/v1/payments/"+pay+"/reverse", map[string]any{"reason": "Wrong invoice"}))
	page := x.atty.must(http.StatusOK, "GET", "/billing/payments/"+pay, nil).body
	if strings.Contains(page, "/billing/payments/"+pay+"/reverse") || !strings.Contains(page, "can&#39;t be reversed") {
		t.Fatalf("the payment page offers a reversal the service refuses:\n%s", page)
	}
	x.atty.must(http.StatusOK, "POST", "/api/v1/payments/"+pay+"/refunds/"+ref+"/status", map[string]any{"status": "completed"})
	refused(t, x.atty.do("POST", "/api/v1/payments/"+pay+"/reverse", map[string]any{"reason": "Wrong invoice"}))
	if r := x.atty.do("POST", "/api/v1/trust-ledger/"+entry+"/reversals", map[string]any{"reason": "Wrong invoice"}); r.code != http.StatusConflict {
		t.Fatalf("trust side reversal = %d %s", r.code, r.body)
	}
	// Reverse itself refuses too, whatever called it.
	if _, err := x.app.Trust.Reverse(context.Background(), x.principal(x.atty), domain.ID(entry), trust.ReverseInput{Reason: "Wrong invoice"}, ""); err == nil {
		t.Fatal("trust reversed a refunded payment's entry")
	}
	if trustCents() != 200_00 || str(t, x.atty.must(http.StatusOK, "GET", "/api/v1/payments/"+pay, nil).json, "status") != "completed" {
		t.Fatalf("a refused reversal changed something: %d in trust", trustCents())
	}

	second, _ := apply()
	x.atty.must(http.StatusOK, "POST", "/api/v1/payments/"+second+"/refunds/"+refund(second, "pending")+"/status", map[string]any{"status": "failed"})
	x.atty.must(http.StatusOK, "POST", "/api/v1/payments/"+second+"/reverse", map[string]any{"reason": "Wrong invoice"})
	if trustCents() != 200_00 {
		t.Fatalf("%d in trust after the allowed reversal", trustCents())
	}

	// The bank can take back a deposit whatever was refunded from it.
	dep := x.admin.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": clientID, "matter_id": matter,
		"amount_cents": 50_00, "destination": "trust", "trust_account_id": x.account, "method": "ach"}).json
	refund(str(t, dep, "id"), "completed")
	x.atty.must(http.StatusOK, "POST", "/api/v1/payments/"+str(t, dep, "id")+"/reverse", map[string]any{"reason": "Returned by the bank"})
	if trustCents() != 160_00 {
		t.Fatalf("%d in trust after the bank took the deposit back", trustCents())
	}
}

// A flat fee applied on the trust page is credited to the invoice as a payment that names
// no trust entry. A refund on that payment still stops the application's reversal.
func TestReversingARefundedTrustPageFlatFeeIsRefused(t *testing.T) {
	x := newExt(t)
	fee := func(name string) (entry, pay string) {
		t.Helper()
		matter, clientID := x.matter(name, strings.ReplaceAll(strings.ToLower(name), " ", "")+"@client.example", map[string]any{"billing_type": "flat", "flat_fee_cents": 500_00})
		x.post(x.admin, matter, clientID, "deposit", 500_00)
		inv := items(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0]["id"].(string)
		x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/approve", nil)
		x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/send", map[string]any{"deliver": "file"})
		cents := int64(500_00)
		res, err := x.app.Trust.ApplyFlatFee(context.Background(), x.principal(x.atty), trust.ApplyFlatFeeInput{MatterID: domain.ID(matter), ClientID: domain.ID(clientID),
			TrustAccountID: domain.ID(x.account), AmountCents: &cents}, "")
		if err != nil {
			t.Fatal(err)
		}
		pays := items(t, x.atty.must(http.StatusOK, "GET", "/api/v1/payments?invoice_id="+inv, nil))
		if len(pays) != 1 || pays[0]["status"] != "completed" {
			t.Fatalf("fee credit: %v", pays)
		}
		return string(res.Entry.ID), str(t, pays[0], "id")
	}
	entry, pay := fee("Refunded page fee")
	x.atty.must(http.StatusCreated, "POST", "/api/v1/payments/"+pay+"/refunds", map[string]any{"amount_cents": 40_00, "reason": "Overbilled", "status": "completed"})
	refused(t, x.atty.do("POST", "/api/v1/trust-ledger/"+entry+"/reversals", map[string]any{"reason": "Fee taken early"}))
}

// Trust commits a reversal before billing's payment follows it. A refund recorded or
// completed in between would pay the client twice, so it is refused: for a payment with
// its own trust entry, and for a flat fee applied on the trust page.
func TestNoRefundOfAPaymentTrustTookBack(t *testing.T) {
	x := newExt(t)
	// tookBack reverses a trust entry behind billing's back, as in the moment before
	// billing follows trust.
	tookBack := func(entry string) {
		t.Helper()
		id, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := x.app.Pool.Exec(`INSERT INTO trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description, reverses_id)
			SELECT $1, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, -amount_cents, method, description, id FROM trust_ledger WHERE id = $2`, string(id), entry); err != nil {
			t.Fatal(err)
		}
	}
	invoice := func(matter string) string {
		t.Helper()
		inv := items(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0]["id"].(string)
		x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/approve", nil)
		x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/send", map[string]any{"deliver": "file"})
		return inv
	}
	payment := func(inv string) map[string]any {
		t.Helper()
		pays := items(t, x.atty.must(http.StatusOK, "GET", "/api/v1/payments?invoice_id="+inv, nil))
		if len(pays) != 1 {
			t.Fatalf("payments: %v", pays)
		}
		return pays[0]
	}
	conflict := func(path string, body map[string]any) {
		t.Helper()
		if r := x.atty.do("POST", path, body); r.code != http.StatusConflict {
			t.Fatalf("%s = %d %s", path, r.code, r.body)
		}
	}

	matter, clientID := x.matter("Took back", "tookback@client.example", nil)
	x.post(x.admin, matter, clientID, "deposit", 300_00)
	x.timeEntry(matter, 10, 100_00)
	inv := invoice(matter)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/apply-trust", map[string]any{"client_id": clientID, "trust_account_id": x.account, "amount_cents": 100_00})
	pay := payment(inv)
	refunds := "/api/v1/payments/" + str(t, pay, "id") + "/refunds"
	pending := str(t, x.atty.must(http.StatusCreated, "POST", refunds, map[string]any{"amount_cents": 10_00, "reason": "Overbilled", "status": "pending"}).json, "id")
	tookBack(str(t, pay, "trust_entry_id"))
	conflict(refunds, map[string]any{"amount_cents": 40_00, "reason": "Overbilled", "status": "completed"})
	conflict(refunds+"/"+pending+"/status", map[string]any{"status": "completed"})
	x.atty.must(http.StatusOK, "POST", refunds+"/"+pending+"/status", map[string]any{"status": "failed"})
	// Reverse then finishes billing's half: no second trust entry posts.
	x.atty.must(http.StatusOK, "POST", "/api/v1/payments/"+str(t, pay, "id")+"/reverse", map[string]any{"reason": "Wrong invoice"})
	if n := x.count(`SELECT COALESCE(SUM(amount_cents), 0) FROM trust_ledger WHERE matter_id = $1`, matter); n != 300_00 {
		t.Fatalf("%d in trust", n)
	}

	matter, clientID = x.matter("Took the fee back", "tookfee@client.example", map[string]any{"billing_type": "flat", "flat_fee_cents": 500_00})
	x.post(x.admin, matter, clientID, "deposit", 500_00)
	inv = invoice(matter)
	cents := int64(500_00)
	res, err := x.app.Trust.ApplyFlatFee(context.Background(), x.principal(x.atty), trust.ApplyFlatFeeInput{MatterID: domain.ID(matter), ClientID: domain.ID(clientID),
		TrustAccountID: domain.ID(x.account), AmountCents: &cents}, "")
	if err != nil {
		t.Fatal(err)
	}
	pay = payment(inv)
	tookBack(string(res.Entry.ID))
	conflict("/api/v1/payments/"+str(t, pay, "id")+"/refunds", map[string]any{"amount_cents": 40_00, "reason": "Overbilled", "status": "completed"})
}

// A refund and a trust-side reversal of the same flat fee sent together: one is refused,
// whichever comes first, so the client never gets the money twice.
func TestRefundAndReversalOfAFlatFeeRace(t *testing.T) {
	x := newExt(t)
	for i := range 6 {
		name := "Raced fee " + strconv.Itoa(i)
		matter, clientID := x.matter(name, "raced"+strconv.Itoa(i)+"@client.example", map[string]any{"billing_type": "flat", "flat_fee_cents": 500_00})
		x.post(x.admin, matter, clientID, "deposit", 500_00)
		x.atty.must(http.StatusOK, "POST", "/api/v1/billing/flat-fees/"+matter+"/apply", map[string]any{"client_id": clientID, "trust_account_id": x.account, "amount_cents": 500_00})
		pay := items(t, x.atty.must(http.StatusOK, "GET", "/api/v1/payments?matter_id="+matter, nil))[0]
		id, entry := domain.ID(str(t, pay, "id")), domain.ID(str(t, pay, "trust_entry_id"))
		who := x.principal(x.atty)
		var refundErr, reverseErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			_, refundErr = x.app.Billing.CreatePaymentRefund(context.Background(), who, id, billing.RefundInput{AmountCents: 40_00, Reason: "Overbilled", Status: billing.RefundCompleted})
		})
		wg.Go(func() {
			_, reverseErr = x.app.Trust.Reverse(context.Background(), who, entry, trust.ReverseInput{Reason: "Fee taken early"}, "")
		})
		wg.Wait()
		if (refundErr == nil) == (reverseErr == nil) {
			t.Fatalf("refund: %v; reversal: %v; want exactly one refused", refundErr, reverseErr)
		}
	}
}

// A refund of a payment made from trust locks the invoice before trust, the order a trust
// application takes them in. While another session holds the invoice, the refund waits
// without holding trust, so the two can't deadlock across core processes.
func TestRefundLocksTheInvoiceBeforeTrust(t *testing.T) {
	x := newExt(t)
	matter, clientID := x.matter("Lock order", "lockorder@client.example", nil)
	x.post(x.admin, matter, clientID, "deposit", 300_00)
	x.timeEntry(matter, 20, 100_00)
	inv := items(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0]["id"].(string)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/approve", nil)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/send", map[string]any{"deliver": "file"})
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/apply-trust", map[string]any{"client_id": clientID, "trust_account_id": x.account, "amount_cents": 100_00})
	refunds := "/api/v1/payments/" + str(t, items(t, x.atty.must(http.StatusOK, "GET", "/api/v1/payments?invoice_id="+inv, nil))[0], "id") + "/refunds"
	pending := str(t, x.atty.must(http.StatusCreated, "POST", refunds, map[string]any{"amount_cents": 10_00, "reason": "Overbilled", "status": "pending"}).json, "id")
	su := x.superuser()
	defer su.Close()
	for _, c := range []struct {
		name, path string
		body       map[string]any
		want       int
	}{
		{"recorded completed", refunds, map[string]any{"amount_cents": 40_00, "reason": "Overbilled", "status": "completed"}, http.StatusCreated},
		{"pending then completed", refunds + "/" + pending + "/status", map[string]any{"status": "completed"}, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx, err := su.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.Exec(`SELECT id FROM core.billing_records WHERE kind = 'invoice' AND id = $1 FOR UPDATE`, inv); err != nil {
				t.Fatal(err)
			}
			done := make(chan resp, 1)
			go func() { done <- x.atty.do("POST", c.path, c.body) }()
			waitingOn(t, x.fin, 1)
			// What a trust application on another core does next with the invoice it holds.
			_, trustErr := tx.Exec(`SELECT id FROM core.trust_accounts FOR UPDATE NOWAIT`)
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if r := <-done; r.code != c.want {
				t.Fatalf("refund = %d %s", r.code, r.body)
			}
			if trustErr != nil {
				t.Fatalf("the refund held trust while it waited for the invoice: %v", trustErr)
			}
		})
	}
}

// Reversing a payment made from trust locks its invoice before trust, the order a trust
// application takes them in, and so does a batch that deposits to trust and then pays an
// invoice. Once the reversal has the invoice it reads the payment again.
func TestReversalAndBatchLockTheInvoiceBeforeTrust(t *testing.T) {
	x := newExt(t)
	matter, clientID := x.matter("Reversal lock order", "revlock@client.example", nil)
	x.post(x.admin, matter, clientID, "deposit", 500_00)
	x.timeEntry(matter, 40, 100_00)
	inv := items(t, x.atty.must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter}))[0]["id"].(string)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/approve", nil)
	x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/send", map[string]any{"deliver": "file"})
	apply := func() string {
		t.Helper()
		x.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv+"/apply-trust", map[string]any{"client_id": clientID, "trust_account_id": x.account, "amount_cents": 100_00})
		for _, p := range items(t, x.atty.must(http.StatusOK, "GET", "/api/v1/payments?invoice_id="+inv, nil)) {
			if p["status"] == "completed" && p["trust_entry_id"] != nil {
				return str(t, p, "id")
			}
		}
		t.Fatal("no payment from trust")
		return ""
	}
	su := x.superuser()
	defer su.Close()
	// held runs one request while another session holds the invoice, reports whether that
	// session could take trust meanwhile, and lets change edit rows before it lets go.
	held := func(path string, body map[string]any, change func(*sql.Tx)) (resp, error) {
		t.Helper()
		tx, err := su.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`SELECT id FROM core.billing_records WHERE kind = 'invoice' AND id = $1 FOR UPDATE`, inv); err != nil {
			t.Fatal(err)
		}
		done := make(chan resp, 1)
		go func() { done <- x.atty.do("POST", path, body) }()
		waitingOn(t, x.fin, 1)
		if change != nil {
			change(tx)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			return <-done, nil
		}
		_, trustErr := tx.Exec(`SELECT id FROM core.trust_accounts FOR UPDATE NOWAIT`)
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		return <-done, trustErr
	}

	r, trustErr := held("/api/v1/payments/"+apply()+"/reverse", map[string]any{"reason": "Wrong invoice"}, nil)
	if r.code != http.StatusOK || trustErr != nil {
		t.Fatalf("reversal = %d %s; trust while it waited: %v", r.code, r.body, trustErr)
	}
	r, trustErr = held("/api/v1/payments:bulk", map[string]any{"items": []map[string]any{
		{"contact_id": clientID, "matter_id": matter, "amount_cents": 20_00, "destination": "trust", "trust_account_id": x.account, "method": "cash"},
		{"contact_id": clientID, "matter_id": matter, "amount_cents": 30_00, "destination": "operating", "method": "cash", "invoice_id": inv},
	}}, nil)
	if r.code != http.StatusCreated || trustErr != nil {
		t.Fatalf("batch = %d %s; trust while it waited: %v", r.code, r.body, trustErr)
	}

	// Another core reversed the payment while this reversal waited for the invoice.
	pay := apply()
	entries := x.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id = $1`, matter)
	r, _ = held("/api/v1/payments/"+pay+"/reverse", map[string]any{"reason": "Wrong invoice"}, func(tx *sql.Tx) {
		if _, err := tx.Exec(`UPDATE core.billing_records SET body = jsonb_set(body::jsonb, '{status}', '"reversed"')::text WHERE kind = 'payment' AND id = $1`, pay); err != nil {
			t.Fatal(err)
		}
	})
	if r.code != http.StatusConflict || x.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id = $1`, matter) != entries {
		t.Fatalf("a payment already reversed was reversed again: %d %s", r.code, r.body)
	}
}
