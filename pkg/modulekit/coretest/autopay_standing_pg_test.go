package coretest_test

import (
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The client's standing on a processor grant (batch 3 PRD 5.7 and 5.8): the grant's own
// checks always apply, but a client turned off, or taken off the matter as its client,
// after the module's page opened only decides whether autopay may turn on and whether a
// new payment may start. Money the module reports already collected is recorded once as
// a trust deposit on the matter, applied to nothing, with no autopay, and staff are told.

// deactivateClient turns off the client's user account.
func deactivateClient(c *coretest.Core) {
	c.Admin.Must(http.StatusOK, "POST", "/api/v1/users/"+c.Client.ID+"/deactivate", nil)
}

// takeClientOffMatter makes the client's contact a witness on the open matter instead of
// its client, so the client no longer sees or pays on it. The core refuses that change
// while money on the matter depends on the client, which is the state these tests need,
// so the role is written straight to the practice store, as an older install may hold it.
func takeClientOffMatter(t *testing.T, c *coretest.Core) {
	t.Helper()
	list := c.Admin.Must(http.StatusOK, "GET", "/api/v1/matter-parties?matter_id="+c.Open+"&contact_id="+c.ClientContact, nil)
	rows, _ := list.JSON["data"].([]any)
	if len(rows) != 1 {
		t.Fatalf("client parties on the open matter: %s", list.Body)
	}
	party := rows[0].(map[string]any)["id"].(string)
	c.SetPartyRole(party, "witness")
}

// standingDeposit checks the set-aside money is in trust: one deposit on the matter in the
// payer's name for the payment's amount, linked to the payment.
func standingDeposit(t *testing.T, c *coretest.Core, start coretest.Resp) {
	t.Helper()
	if n := c.Count(`SELECT count(*) FROM core.payments p JOIN core.trust_ledger l ON l.id = p.trust_entry_id
		WHERE p.id = $1 AND p.invoice_id IS NULL AND l.entry_type = 'deposit' AND l.amount_cents = $2 AND l.client_id = $3 AND l.matter_id = $4`,
		start.JSON["payment_id"], start.JSON["amount_cents"], start.JSON["contact_id"], start.JSON["matter_id"]); n != 1 {
		t.Fatalf("trust deposits for the set-aside payment: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM core.trust_ledger l JOIN core.payments p ON l.description = 'Payment ' || p.reference_number WHERE p.id = $1`, start.JSON["payment_id"]); n != 1 {
		t.Fatalf("trust entries for the charge: %d", n)
	}
}

// standingCompleted runs the module reporting its collected charge for a client who lost
// standing: either as a new completed payment or by completing a pending one recorded while
// the client could still pay.
func standingCompleted(t *testing.T, lose func(*testing.T, *coretest.Core), pending bool) {
	c, pp := planModuleFixture(t)
	body := autopayCheckoutBody(t, c)
	start := c.Client.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", body)
	charge := "synthetic-standing-new"
	if pending {
		charge = "synthetic-standing-pending"
		if r := checkoutPayment(c, pp, start, "pending", charge); r.Code != http.StatusCreated {
			t.Fatalf("pending payment: %d %s", r.Code, r.Body)
		}
	}
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	lose(t, c)
	// A new pay page submission for the matter is refused.
	if r := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body); r.Code < 400 {
		t.Fatalf("a new payment start after the client lost standing: %d %s", r.Code, r.Body)
	}
	// A new payment the module has not collected is refused.
	if !pending {
		if r := checkoutPayment(c, pp, start, "pending", charge); r.Code != http.StatusForbidden {
			t.Fatalf("pending payment after the client lost standing: %d %s", r.Code, r.Body)
		}
		if n := c.Count(`SELECT count(*) FROM core.payments WHERE id = $1`, start.JSON["payment_id"]); n != 0 {
			t.Fatalf("a payment was recorded for a client who lost standing: %d", n)
		}
		if r := pp.Pay(start, charge); r.Code != http.StatusCreated {
			t.Fatalf("completed module payment after the client lost standing: %d %s", r.Code, r.Body)
		}
		if r := checkoutPayment(c, pp, start, "completed", charge); r.Code != http.StatusCreated {
			t.Fatalf("repeat of the completed payment: %d %s", r.Code, r.Body)
		}
	} else {
		grant := pp.Grant(start.JSON["payment_id"].(string))
		done := func() coretest.Resp {
			return c.ModuleClient("synthetic-plans").Do(http.MethodPost, "/api/v1/payments/"+start.JSON["payment_id"].(string)+"/status", map[string]any{"status": "completed"},
				modules.TaskAuthorizationHeader, grant)
		}
		if r := done(); r.Code != http.StatusOK {
			t.Fatalf("completing the pending payment after the client lost standing: %d %s", r.Code, r.Body)
		}
		if r := done(); r.Code != http.StatusOK {
			t.Fatalf("repeat completion: %d %s", r.Code, r.Body)
		}
	}
	checkoutSetAside(t, c, start, charge, mails)
	standingDeposit(t, c, start)
}

func TestAutopayCheckoutDeactivatedClientNewCompletion(t *testing.T) {
	standingCompleted(t, func(_ *testing.T, c *coretest.Core) { deactivateClient(c) }, false)
}

func TestAutopayCheckoutDeactivatedClientPendingCompleted(t *testing.T) {
	standingCompleted(t, func(_ *testing.T, c *coretest.Core) { deactivateClient(c) }, true)
}

func TestAutopayCheckoutClientOffMatterNewCompletion(t *testing.T) {
	standingCompleted(t, takeClientOffMatter, false)
}

func TestAutopayCheckoutClientOffMatterPendingCompleted(t *testing.T) {
	standingCompleted(t, takeClientOffMatter, true)
}

// TestProcessorPlainGrantClientOffMatter: a client's plain trust deposit through the
// module (no autopay box) takes the same path: a new payment start for the matter is
// refused once the client is off it, and the charge the module already collected is kept
// once as a set-aside trust deposit with staff told.
func TestProcessorPlainGrantClientOffMatter(t *testing.T) {
	c, pp := planModuleFixture(t)
	body := autopayCheckoutBody(t, c)
	delete(body, "autopay")
	delete(body, "autopay_cap_cents")
	delete(body, "autopay_authorization_text")
	start := c.Client.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", body)
	if start.JSON["autopay"] == true {
		t.Fatalf("a plain deposit started autopay: %s", start.Body)
	}
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	takeClientOffMatter(t, c)
	if r := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body); r.Code < 400 {
		t.Fatalf("a new payment start after the client was taken off the matter: %d %s", r.Code, r.Body)
	}
	if r := pp.Pay(start, "synthetic-standing-plain"); r.Code != http.StatusCreated {
		t.Fatalf("completed module payment after the client was taken off: %d %s", r.Code, r.Body)
	}
	checkoutSetAside(t, c, start, "synthetic-standing-plain", mails)
	standingDeposit(t, c, start)
}
