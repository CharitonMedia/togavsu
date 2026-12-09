package coretest_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestBuiltInLawPayFeesAndAttachOnPostgres(t *testing.T) {
	c := coretest.New(t)
	c.LawPay.Configure()
	for _, id := range []string{"fee-intake", "other-intake"} {
		c.Handle(id, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
		install2d(t, c, id, []string{"payments:read", "payments:write", "settings:read"}, "")
	}
	bot := c.ModuleClient("fee-intake")
	other := c.ModuleClient("other-intake")
	fees := bot.Must(200, "GET", "/api/v1/payments/consult-fees", nil)
	if fees.JSON["enabled"] != true || fees.JSON["standard_cents"] != float64(17500) || fees.JSON["emergency_cents"] != float64(50000) || fees.JSON["currency"] != "usd" {
		t.Fatal(fees.Body)
	}
	for _, who := range []*coretest.Client{c.Admin.Client, c.Staff.Client, c.Attorney.Client, c.Accountant.Client} {
		who.Must(200, "GET", "/api/v1/payments/consult-fees", nil)
	}
	c.Client.Must(403, "GET", "/api/v1/payments/consult-fees", nil)
	config := bot.Must(200, "GET", "/api/v1/payments/hosted-fields", nil)
	if config.JSON["public_key"] != "synthetic-public" || strings.Contains(config.Body, "synthetic-secret") || strings.Contains(config.Body, "synthetic-operating") {
		t.Fatal(config.Body)
	}
	charge := map[string]any{"token_id": "synthetic-card-token", "fee_type": "standard_consultation", "intake_reference": "call-one"}
	c.Admin.Must(200, "PATCH", "/api/v1/settings/lawpay.consult_fee_enabled", map[string]any{"value": false})
	if r := bot.Must(422, "POST", "/api/v1/operating/pay", charge); r.JSON["code"] != "consult_fee_off" {
		t.Fatal(r.Body)
	}
	c.Admin.Must(200, "PATCH", "/api/v1/settings/lawpay.consult_fee_enabled", map[string]any{"value": true})
	c.Admin.Must(200, "PATCH", "/api/v1/settings/lawpay.consult_fee_cents", map[string]any{"value": ""})
	if r := bot.Must(422, "POST", "/api/v1/operating/pay", charge); r.JSON["code"] != "consult_fee_unset" || r.JSON["message"] != "Set the consultation fee in Admin > Payments." {
		t.Fatal(r.Body)
	}
	for _, value := range []any{0, 99, 15001} {
		c.Admin.Must(400, "PATCH", "/api/v1/settings/lawpay.consult_fee_cents", map[string]any{"value": value})
	}
	for k, v := range map[string]any{"lawpay.consult_fee_cents": 15000, "lawpay.emergency_fee_cents": 40000} {
		c.Admin.Must(200, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	if len(c.LawPay.Charges()) != 0 {
		t.Fatal("refused fees called the gateway")
	}
	c.LawPay.Decline()
	if r := bot.Must(422, "POST", "/api/v1/operating/pay", charge); r.JSON["code"] != "card_declined" {
		t.Fatal(r.Body)
	}
	c.LawPay.Approve()
	for _, delegated := range []bool{false, true} {
		var headers []string
		if delegated {
			headers = []string{coretest.ContextHeader, c.ContextFor(coretest.Staff, "fee-intake", "")}
		}
		r := bot.Do("POST", "/api/v1/operating/pay", charge, headers...)
		if r.Code != 200 {
			t.Fatal(r.Body)
		}
		id := str(t, r.JSON, "payment_id")
		path := "/api/v1/operating/payments/" + id + "/attach"
		body := map[string]any{"matter_id": c.Open, "contact_id": c.ClientContact}
		denied := other.Do("POST", path, body, "Idempotency-Key", "wrong-module")
		if denied.Code != 404 {
			t.Fatal(denied.Body)
		}
		if missing := bot.Do("POST", path, body); missing.Code != 400 {
			t.Fatal(missing.Body)
		}
		// Two distinct keys racing must still produce one relational payment.
		var wg sync.WaitGroup
		results := make(chan coretest.Resp, 2)
		for _, key := range []string{"attach-a", "attach-b"} {
			wg.Add(1)
			go func(key string) {
				defer wg.Done()
				h := append(append([]string{}, headers...), "Idempotency-Key", key)
				results <- bot.Do("POST", path, body, h...)
			}(key)
		}
		wg.Wait()
		close(results)
		for response := range results {
			if response.Code != 200 || response.JSON["payment_id"] != id {
				t.Fatal(response.Body)
			}
		}
		repeat := bot.Do("POST", path, body, append(headers, "Idempotency-Key", "attach-a")...)
		if repeat.Code != 200 || repeat.JSON["payment_id"] != id {
			t.Fatal(repeat.Body)
		}
		if c.Count(`SELECT COUNT(*) FROM core.payments WHERE id=$1 AND matter_id=$2 AND contact_id=$3 AND source='lawpay'`, id, c.Open, c.ClientContact) != 1 {
			t.Fatal("receipt not recorded on matter")
		}
		receipt := bot.Must(200, "GET", "/api/v1/operating/payments/"+id, nil)
		if receipt.JSON["matter_id"] != c.Open {
			t.Fatal(receipt.Body)
		}
		changed := bot.Do("POST", path, map[string]any{"matter_id": c.Walled, "contact_id": c.ClientContact}, "Idempotency-Key", "different-matter")
		if changed.Code != 409 {
			t.Fatal(changed.Body)
		}
		c.Staff.Must(200, "GET", "/api/v1/payments/"+id, nil)
	}
	if len(c.LawPay.Charges()) != 3 {
		t.Fatalf("gateway calls=%d", len(c.LawPay.Charges()))
	}
	for _, charge := range c.LawPay.Charges() {
		if charge.Amount != "15000" {
			t.Fatal(charge)
		}
	}
}

func TestAttachedIntakeReceiptUsesMatterWallOnPostgres(t *testing.T) {
	c := coretest.New(t)
	c.LawPay.Configure()
	const module = "receipt-wall-intake"
	c.Handle(module, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	install2d(t, c, module, []string{"payments:read", "payments:write"}, "")
	for key, value := range map[string]any{"lawpay.consult_fee_enabled": true, "lawpay.consult_fee_cents": 15000} {
		c.Admin.Must(200, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": value})
	}
	// The same contact belongs to an accessible matter and a walled matter.
	c.Attorney.Must(201, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": c.Walled, "contact_id": c.ClientContact, "role": "client"})
	bot := c.ModuleClient(module)
	staff := []string{coretest.ContextHeader, c.ContextFor(coretest.Staff, module, "")}
	attorney := []string{coretest.ContextHeader, c.ContextFor(coretest.Attorney, module, "")}
	charge := func(contact, reference string) string {
		t.Helper()
		r := bot.Do("POST", "/api/v1/operating/pay", map[string]any{"token_id": "synthetic-card-token", "fee_type": "standard_consultation", "contact_id": contact, "intake_reference": reference}, staff...)
		if r.Code != 200 {
			t.Fatal(r.Body)
		}
		return str(t, r.JSON, "payment_id")
	}
	attached := charge(c.ClientContact, "attached-call")
	unattached := charge(c.ClientContact, "unattached-call")
	referenceOnly := charge("", "reference-only-call")
	read := func(id string, code int, headers []string) coretest.Resp {
		t.Helper()
		r := bot.Do("GET", "/api/v1/operating/payments/"+id, nil, headers...)
		if r.Code != code {
			t.Fatalf("read receipt: %d want %d: %s", r.Code, code, r.Body)
		}
		return r
	}
	read(attached, 200, staff)
	body := map[string]any{"matter_id": c.Walled, "contact_id": c.ClientContact}
	if r := bot.Do("POST", "/api/v1/operating/payments/"+attached+"/attach", body, append(attorney, "Idempotency-Key", "wall-attach")...); r.Code != 200 {
		t.Fatal(r.Body)
	}
	if c.Count(`SELECT count(*) FROM billing_records WHERE kind='operating_payment' AND id=$1`, attached) != 1 {
		t.Fatal("attached receipt was not retained")
	}
	permitted := read(attached, 200, attorney)
	if permitted.JSON["matter_id"] != c.Walled || permitted.JSON["amount_cents"] != float64(15000) {
		t.Fatal(permitted.Body)
	}
	denied := read(attached, 404, staff)
	for _, secret := range []string{c.Walled, "transaction_id", "amount_cents", "intake_reference"} {
		if strings.Contains(denied.Body, secret) {
			t.Fatalf("refused receipt exposed %s: %s", secret, denied.Body)
		}
	}
	// Contact-only receipts still use any accessible matter for that contact.
	read(unattached, 200, staff)
	read(referenceOnly, 200, staff)
	c.Wall(c.Open, c.Attorney)
	read(unattached, 404, staff)
	read(unattached, 200, attorney)
	read(referenceOnly, 200, staff)
}
