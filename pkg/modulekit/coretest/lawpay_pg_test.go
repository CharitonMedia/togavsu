package coretest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
	"golang.org/x/net/html"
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
	charge := map[string]any{"token_id": "synthetic-card-token", "fee_type": "standard_consultation", "expected_amount_cents": 17500, "intake_reference": "call-one"}
	c.Admin.Must(200, "PATCH", "/api/v1/settings/lawpay.consult_fee_enabled", map[string]any{"value": false})
	if r := bot.Must(422, "POST", "/api/v1/operating/pay", charge); r.JSON["code"] != "consult_fee_off" {
		t.Fatal(r.Body)
	}
	c.Admin.Must(200, "PATCH", "/api/v1/settings/lawpay.consult_fee_enabled", map[string]any{"value": true})
	for key, value := range map[string]int{"lawpay.consult_fee_cents": 19100, "lawpay.emergency_fee_cents": 65400} {
		c.Admin.Must(200, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": value})
	}
	for _, key := range []string{"lawpay.consult_fee_cents", "lawpay.emergency_fee_cents"} {
		for _, value := range []any{"", " ", 0, "0", "0.00", 99, 15001} {
			refused := c.Admin.Must(400, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": value})
			if !strings.Contains(refused.Body, "Enter a fee in whole dollars of at least $1.") || !strings.Contains(refused.Body, "To stop charging, turn off consultation fees.") {
				t.Fatal(refused.Body)
			}
			got := bot.Must(200, "GET", "/api/v1/payments/consult-fees", nil)
			if got.JSON["enabled"] != true || got.JSON["standard_cents"] != float64(19100) || got.JSON["emergency_cents"] != float64(65400) {
				t.Fatal(got.Body)
			}
		}
	}
	for k, v := range map[string]any{"lawpay.consult_fee_cents": 15000, "lawpay.emergency_fee_cents": 40000} {
		c.Admin.Must(200, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	if len(c.LawPay.Charges()) != 0 {
		t.Fatal("refused fees called the gateway")
	}
	charge["expected_amount_cents"] = 15000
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

func TestUnattachedIntakeReceiptCannotCrossMatterWallOnPostgres(t *testing.T) {
	c := coretest.New(t)
	c.LawPay.Configure()
	const module = "attach-wall-intake"
	c.Handle(module, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	install2d(t, c, module, []string{"payments:read", "payments:write"}, "")
	// Use a valid client on the target matter so only the wall prevents attachment.
	c.Attorney.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": c.Walled, "contact_id": c.ClientContact, "role": "client"})
	c.Staff.Must(http.StatusNotFound, "GET", "/api/v1/matters/"+c.Walled, nil)
	bot := c.ModuleClient(module)
	for _, actor := range []struct {
		name    string
		headers []string
	}{
		{"staff viewer", []string{coretest.ContextHeader, c.ContextFor(coretest.Staff, module, "")}},
		{"service principal", nil},
	} {
		t.Run(actor.name, func(t *testing.T) {
			r := bot.Do("POST", "/api/v1/operating/pay", map[string]any{"token_id": "synthetic-card-token", "fee_type": "standard_consultation", "expected_amount_cents": 17500, "intake_reference": actor.name}, actor.headers...)
			if r.Code != http.StatusOK {
				t.Fatalf("charge: %d %s", r.Code, r.Body)
			}
			id := str(t, r.JSON, "payment_id")
			path := "/api/v1/operating/payments/" + id
			assertUnattached := func() {
				t.Helper()
				if c.Count(`SELECT count(*) FROM core.payments WHERE id=$1`, id) != 0 {
					t.Fatal("walled attachment recorded a payment")
				}
				if c.Count(`SELECT count(*) FROM billing_records WHERE kind='operating_payment' AND id=$1 AND COALESCE(body::jsonb->>'matter_id', '')=''`, id) != 1 {
					t.Fatal("receipt no longer exists without a matter")
				}
				receipt := bot.Do("GET", path, nil, actor.headers...)
				if receipt.Code != http.StatusOK || receipt.JSON["matter_id"] != nil {
					t.Fatalf("receipt must remain unattached: %d %s", receipt.Code, receipt.Body)
				}
			}
			assertUnattached()
			calls := len(c.LawPay.Charges())
			headers := append(append([]string{}, actor.headers...), "Idempotency-Key", "wall-attach-refused")
			refused := bot.Do("POST", path+"/attach", map[string]any{"matter_id": c.Walled, "contact_id": c.ClientContact}, headers...)
			if refused.Code != http.StatusNotFound {
				t.Fatalf("walled attachment: %d %s", refused.Code, refused.Body)
			}
			assertUnattached()
			if len(c.LawPay.Charges()) != calls {
				t.Fatal("refused attachment called the gateway")
			}
		})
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
		r := bot.Do("POST", "/api/v1/operating/pay", map[string]any{"token_id": "synthetic-card-token", "fee_type": "standard_consultation", "expected_amount_cents": 15000, "contact_id": contact, "intake_reference": reference}, staff...)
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

func TestClientProBonoCannotChangeLawPayOrAttachOnPostgres(t *testing.T) {
	c := coretest.New(t)
	c.LawPay.Configure()
	const module = "pro-bono-intake"
	c.Handle(module, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	install2d(t, c, module, []string{"payments:read", "payments:write"}, "")
	bot := c.ModuleClient(module)
	viewer := c.ContextFor(coretest.ClientRole, module, c.Open)
	for _, fee := range []struct {
		name   string
		amount float64
	}{{"standard_consultation", 17500}, {"emergency_consultation", 50000}} {
		charge := map[string]any{"token_id": "synthetic-card-token", "fee_type": fee.name, "expected_amount_cents": fee.amount, "matter_id": c.Open, "contact_id": c.ClientContact, "amount_cents": 1, "is_pro_bono": true}
		before := len(c.LawPay.Charges())
		for _, actor := range []struct {
			client  *coretest.Client
			context string
		}{{c.Client.Client, ""}, {bot, viewer}} {
			var headers []string
			if actor.context != "" {
				headers = []string{coretest.ContextHeader, actor.context}
			}
			r := actor.client.Do("POST", "/api/v1/operating/pay", charge, headers...)
			if r.Code != http.StatusBadRequest {
				t.Fatalf("LawPay flag: %d %s", r.Code, r.Body)
			}
			toolResult2d(t, actor.client, "chargeOperatingFee", map[string]any{"body": charge, "context_token": actor.context}, true)
			manual := map[string]any{"contact_id": c.ClientContact, "matter_id": c.Open, "amount_cents": 1, "destination": "operating", "method": "card", "fee_type": fee.name, "is_pro_bono": true}
			r = actor.client.Do("POST", "/api/v1/payments", manual, headers...)
			if r.Code != http.StatusForbidden {
				t.Fatalf("generic client payment: %d %s", r.Code, r.Body)
			}
			toolResult2d(t, actor.client, "createPayment", map[string]any{"body": manual, "context_token": actor.context}, true)
		}
		if len(c.LawPay.Charges()) != before || c.Count(`SELECT count(*) FROM core.payments`) != before {
			t.Fatal("client flag wrote a payment or called the gateway")
		}
		delete(charge, "is_pro_bono")
		// Both a client session and a portal module use the full fee, despite amount_cents=1.
		for _, actor := range []struct {
			client  *coretest.Client
			context string
		}{{c.Client.Client, ""}, {bot, viewer}} {
			var headers []string
			if actor.context != "" {
				headers = []string{coretest.ContextHeader, actor.context}
			}
			r := actor.client.Do("POST", "/api/v1/operating/pay", charge, headers...)
			if r.Code != http.StatusOK || r.JSON["amount_cents"] != fee.amount {
				t.Fatalf("server fee: %d %s", r.Code, r.Body)
			}
		}
	}
	// Attachment only accepts the identities; it cannot alter a charged amount or pro bono flag.
	receipt := bot.Must(http.StatusOK, "POST", "/api/v1/operating/pay", map[string]any{"token_id": "synthetic-card-token", "fee_type": "standard_consultation", "expected_amount_cents": 17500, "intake_reference": "pro-bono-check"})
	id := str(t, receipt.JSON, "payment_id")
	attach := map[string]any{"matter_id": c.Open, "contact_id": c.ClientContact, "is_pro_bono": true}
	for _, actor := range []struct {
		client  *coretest.Client
		context string
	}{{c.Client.Client, ""}, {bot, viewer}, {bot, c.ContextFor(coretest.Staff, module, c.Open)}} {
		var headers []string
		if actor.context != "" {
			headers = []string{coretest.ContextHeader, actor.context}
		}
		r := actor.client.Do("POST", "/api/v1/operating/payments/"+id+"/attach", attach, append(headers, "Idempotency-Key", "reject-pro-bono")...)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("attach flag: %d %s", r.Code, r.Body)
		}
		toolResult2d(t, actor.client, "attachOperatingIntakePayment", map[string]any{"path": map[string]string{"payment_id": id}, "body": attach, "context_token": actor.context, "idempotency_key": "reject-pro-bono-mcp"}, true)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE id=$1`, id) != 0 {
		t.Fatal("invalid attachment recorded a payment")
	}
	delete(attach, "is_pro_bono")
	if r := bot.Do("POST", "/api/v1/operating/payments/"+id+"/attach", attach, "Idempotency-Key", "attach-normal"); r.Code != http.StatusOK {
		t.Fatal(r.Body)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE id=$1 AND amount_cents=17500`, id) != 1 {
		t.Fatal("attachment changed the authorized fee")
	}
}

func TestOperatingExpectedAmountOnPostgres(t *testing.T) {
	c := coretest.New(t)
	c.LawPay.Configure()
	const module = "expected-price-intake"
	c.Handle(module, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	install2d(t, c, module, []string{"payments:read", "payments:write"}, "")
	bot := c.ModuleClient(module)
	for _, existingMatter := range []bool{false, true} {
		for _, fee := range []string{"standard_consultation", "emergency_consultation", "consult_standard", "consult_emergency"} {
			name := fee
			if existingMatter {
				name += "-matter"
			}
			t.Run(name, func(t *testing.T) {
				c.LawPay.SetConsultFees(19100, 65400, true)
				want := 19100
				if fee == "emergency_consultation" || fee == "consult_emergency" {
					want = 65400
				}
				body := map[string]any{"token_id": "synthetic-card-token", "fee_type": fee, "intake_reference": name}
				var headers []string
				if existingMatter {
					body["matter_id"], body["contact_id"] = c.Open, c.ClientContact
					headers = []string{coretest.ContextHeader, c.ContextFor(coretest.Staff, module, "")}
				}
				headers = append(headers, "Idempotency-Key", name)
				calls := len(c.LawPay.Charges())
				payments := c.Count(`SELECT count(*) FROM core.payments`)
				records := c.Count(`SELECT count(*) FROM billing_records`)
				audits := c.Count(`SELECT count(*) FROM core.audit_log WHERE entity<>'service_call'`)
				events := c.Count(`SELECT count(*) FROM core.events`)
				keys := c.Count(`SELECT count(*) FROM core_idempotency`)
				unchanged := func() {
					t.Helper()
					if len(c.LawPay.Charges()) != calls || c.Count(`SELECT count(*) FROM core.payments`) != payments || c.Count(`SELECT count(*) FROM billing_records`) != records || c.Count(`SELECT count(*) FROM core.audit_log WHERE entity<>'service_call'`) != audits || c.Count(`SELECT count(*) FROM core.events`) != events || c.Count(`SELECT count(*) FROM core_idempotency`) != keys {
						t.Fatal("refusal called LawPay or wrote data")
					}
				}
				for _, invalid := range []any{nil, "19100", 19100.5, true} {
					body["expected_amount_cents"] = invalid
					r := bot.Do("POST", "/api/v1/operating/pay", body, headers...)
					if r.Code != http.StatusBadRequest || !strings.Contains(r.Body, "validation") {
						t.Fatalf("invalid expectation: %d %s", r.Code, r.Body)
					}
					unchanged()
				}
				body["expected_amount_cents"] = want - 100
				refused := bot.Do("POST", "/api/v1/operating/pay", body, headers...)
				details, ok := refused.JSON["details"].(map[string]any)
				if refused.Code != http.StatusConflict || refused.JSON["code"] != "consult_fee_changed" || !ok || details["amount_cents"] != float64(want) || details["enabled"] != true {
					t.Fatalf("changed price: %d %s", refused.Code, refused.Body)
				}
				unchanged()
				// A refused expectation did not consume this key. Confirm the new fee.
				body["expected_amount_cents"] = want
				first := bot.Do("POST", "/api/v1/operating/pay", body, headers...)
				if first.Code != http.StatusOK || first.JSON["amount_cents"] != float64(want) || len(c.LawPay.Charges()) != calls+1 {
					t.Fatalf("match: %d %s", first.Code, first.Body)
				}
				if c.LawPay.Charges()[calls].Amount != fmt.Sprint(want) {
					t.Fatal("gateway amount differs from confirmed fee")
				}
				id := str(t, first.JSON, "payment_id")
				if existingMatter && c.Count(`SELECT count(*) FROM core.payments WHERE id=$1 AND amount_cents=$2`, id, want) != 1 || !existingMatter && c.Count(`SELECT count(*) FROM billing_records WHERE kind='operating_payment' AND id=$1`, id) != 1 {
					t.Fatal("matching charge did not record its payment")
				}
				for _, enabled := range []bool{true, false} {
					c.LawPay.SetConsultFees(20100, 70100, enabled)
					replayed := bot.Do("POST", "/api/v1/operating/pay", body, headers...)
					if replayed.Code != first.Code || replayed.Body != first.Body || len(c.LawPay.Charges()) != calls+1 {
						t.Fatalf("replay after setting change: %d %s", replayed.Code, replayed.Body)
					}
				}
				// A staff retry switching fee types cannot reuse a charged key.
				body["fee_type"] = "emergency_consultation"
				if fee == "emergency_consultation" {
					body["fee_type"] = "standard_consultation"
				}
				conflict := bot.Do("POST", "/api/v1/operating/pay", body, headers...)
				if conflict.Code != http.StatusConflict || conflict.JSON["code"] != "idempotency_conflict" || len(c.LawPay.Charges()) != calls+1 {
					t.Fatalf("changed body: %d %s", conflict.Code, conflict.Body)
				}
				// With a fresh key the stale price is refused, and off is disclosed.
				body["fee_type"] = fee
				refused = bot.Do("POST", "/api/v1/operating/pay", body, append(headers[:len(headers)-1:len(headers)-1], name+"-stale")...)
				details, ok = refused.JSON["details"].(map[string]any)
				if refused.Code != http.StatusConflict || refused.JSON["code"] != "consult_fee_changed" || !ok || details["enabled"] != false || len(c.LawPay.Charges()) != calls+1 {
					t.Fatalf("stale price while off: %d %s", refused.Code, refused.Body)
				}
			})
		}
	}
}

func TestOperatingOmittedExpectedAmountChargesAsBeforeOnPostgres(t *testing.T) {
	c := coretest.New(t)
	c.LawPay.Configure()
	const module = "omitted-price-intake"
	c.Handle(module, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	install2d(t, c, module, []string{"payments:read", "payments:write"}, "")
	bot := c.ModuleClient(module)
	for _, existingMatter := range []bool{false, true} {
		for _, fee := range []string{"standard_consultation", "emergency_consultation", "consult_standard", "consult_emergency"} {
			name := fmt.Sprintf("%s-matter-%t", fee, existingMatter)
			t.Run(name, func(t *testing.T) {
				c.LawPay.SetConsultFees(19100, 65400, true)
				want := 19100
				if fee == "emergency_consultation" || fee == "consult_emergency" {
					want = 65400
				}
				body := map[string]any{"token_id": "synthetic-card-token", "fee_type": fee, "intake_reference": name, "amount_cents": 1}
				headers := []string{"Idempotency-Key", name}
				if existingMatter {
					body["matter_id"], body["contact_id"] = c.Open, c.ClientContact
					headers = append(headers, coretest.ContextHeader, c.ContextFor(coretest.Staff, module, ""))
				}
				calls := len(c.LawPay.Charges())
				first := bot.Do("POST", "/api/v1/operating/pay", body, headers...)
				if first.Code != http.StatusOK || first.JSON["amount_cents"] != float64(want) || len(c.LawPay.Charges()) != calls+1 || c.LawPay.Charges()[calls].Amount != fmt.Sprint(want) {
					t.Fatalf("omitted expectation: %s, charges=%+v", first.Body, c.LawPay.Charges())
				}
				id := str(t, first.JSON, "payment_id")
				if existingMatter && c.Count(`SELECT count(*) FROM core.payments WHERE id=$1 AND amount_cents=$2`, id, want) != 1 || !existingMatter && c.Count(`SELECT count(*) FROM billing_records WHERE kind='operating_payment' AND id=$1`, id) != 1 {
					t.Fatal("omitted expectation did not record its payment")
				}
				c.LawPay.SetConsultFees(20100, 70100, false)
				replayed := bot.Do("POST", "/api/v1/operating/pay", body, headers...)
				if replayed.Code != first.Code || replayed.Body != first.Body || len(c.LawPay.Charges()) != calls+1 {
					t.Fatalf("omitted replay: %s", replayed.Body)
				}
			})
		}
	}
}

// Parse the form core serves and run its shipped payment script against the real
// core. Only Hosted Fields is a local stand-in; the test builds no charge body.
func TestStaffConsultationFormConfirmsChangedFeeOnPostgres(t *testing.T) {
	c := coretest.New(t)
	c.LawPay.Configure()
	page := c.Staff.Must(http.StatusOK, "GET", "/billing/take-payment?matter_id="+c.Open+"&contact_id="+c.ClientContact, nil)
	doc, err := html.Parse(strings.NewReader(page.Body))
	if err != nil {
		t.Fatal(err)
	}
	elements := map[string]map[string]string{}
	var form *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		attrs := map[string]string{}
		for _, attr := range n.Attr {
			attrs[attr.Key] = attr.Val
		}
		if attrs["id"] != "" {
			elements[attrs["id"]] = attrs
		}
		if attrs["id"] == "pay-form" {
			form = n
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	if form == nil {
		t.Fatal("missing payment form")
	}
	csrf := ""
	var controls func(*html.Node)
	controls = func(n *html.Node) {
		attrs := map[string]string{}
		for _, attr := range n.Attr {
			attrs[attr.Key] = attr.Val
		}
		if n.Data == "input" && attrs["name"] == "csrf" {
			csrf = attrs["value"]
		}
		if n.Data == "select" && attrs["id"] == "fee-type" {
			for option := n.FirstChild; option != nil; option = option.NextSibling {
				if option.Data == "option" {
					for _, attr := range option.Attr {
						if attr.Key == "value" {
							elements["fee-type"]["value"] = attr.Val
						}
					}
					break
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			controls(child)
		}
	}
	controls(form)
	if csrf == "" || elements["fee-type"]["value"] == "" || elements["expected-amount"]["name"] != "expected_amount_cents" {
		t.Fatal("rendered form is missing CSRF, fee choice or expected amount")
	}
	script := c.Staff.Must(http.StatusOK, "GET", "/portal/pay/hostedfields.js", nil)
	base, err := url.Parse(c.URL)
	if err != nil {
		t.Fatal(err)
	}
	cookieHeader := func(client *coretest.Client) string {
		var values []string
		for _, cookie := range client.HTTP.Jar.Cookies(base) {
			values = append(values, cookie.String())
		}
		return strings.Join(values, "; ")
	}
	input, err := json.Marshal(map[string]any{"base": c.URL, "script": script.Body, "elements": elements, "csrf": csrf, "staffCookie": cookieHeader(c.Staff.Client), "adminCookie": cookieHeader(c.Admin.Client), "adminCSRF": c.Admin.CSRF})
	if err != nil {
		t.Fatal(err)
	}
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
(async()=>{
 const data=JSON.parse(require('node:fs').readFileSync(0,'utf8')),elements={},charges=[];
 let sdkReady,tokenizations=0;
 const initialized=new Promise(resolve=>{sdkReady=resolve;});
 for(const [id,attrs] of Object.entries(data.elements))elements[id]={value:attrs.value||'',textContent:'',handlers:{},disabled:false,getAttribute(key){return attrs[key];},addEventListener(type,fn){this.handlers[type]=fn;}};
 const form=elements['pay-form'];form.elements={csrf:{value:data.csrf}};
 for(const id of ['billing-name','billing-email','billing-address','billing-postal','exp-month','exp-year']){assert.ok(elements[id]);elements[id].value='Synthetic '+id;}
 async function fetchCore(path,options={}){
  options.headers={...options.headers,Cookie:data.staffCookie};
  const response=await fetch(data.base+path,options);
  if(path==='/api/v1/operating/pay')charges.push({body:JSON.parse(options.body),key:options.headers['Idempotency-Key'],status:response.status});
  return response;
 }
 const window={crypto:require('node:crypto').webcrypto,location:{href:data.base},AffiniPay:{HostedFields:{initializeFields(config,cb){cb({isReady:true});sdkReady();return{async getPaymentToken(){tokenizations++;return{id:'synthetic-card-token-'+tokenizations};}};}}}};
 const document={getElementById:id=>elements[id],createElement:()=>({}),head:{appendChild(script){script.onload();}}};
 vm.runInNewContext(data.script,{window,document,fetch:fetchCore});
 await initialized;
 assert.ok(elements['consult-matter']&&elements['consult-contact']);
 elements['consult-matter'].value=form.getAttribute('data-matter');
 elements['consult-contact'].value=form.getAttribute('data-contact');
 elements['consult-matter'].value='01a28c00-0000-7000-8000-000000000099';
 elements['consult-matter'].handlers.change();
 await form.handlers.submit({preventDefault(){}});
 assert.equal(charges.length,0);
 assert.match(elements['pay-error'].textContent,/Continue to secure card fields/);
 assert.equal(elements['pay-submit'].disabled,true);
 elements['consult-matter'].value=form.getAttribute('data-matter');
 elements['consult-matter'].handlers.change();
 assert.equal(elements['pay-error'].textContent,'');
 assert.equal(elements['fee-amount'].textContent,'$175.00');assert.equal(elements['expected-amount'].value,'17500');
 const edited=await fetch(data.base+'/api/v1/settings/lawpay.consult_fee_cents',{method:'PATCH',headers:{'Content-Type':'application/json','X-CSRF-Token':data.adminCSRF,Cookie:data.adminCookie},body:JSON.stringify({value:19100})});
 assert.equal(edited.status,200);
 await form.handlers.submit({preventDefault(){}});
 assert.equal(charges.length,1);assert.equal(charges[0].body.expected_amount_cents,17500);assert.equal(charges[0].status,409);
 assert.equal(elements['fee-amount'].textContent,'$191.00');assert.match(elements['pay-error'].textContent,/Review the current price/);assert.equal(elements['pay-submit'].disabled,false);
 // Only a second explicit submit confirms the displayed new fee.
 await form.handlers.submit({preventDefault(){}});
 assert.equal(charges.length,2);assert.equal(charges[1].body.expected_amount_cents,19100);assert.equal(charges[1].status,200);assert.notEqual(charges[0].key,charges[1].key);
 assert.equal(charges[0].body.matter_id,form.getAttribute('data-matter'));assert.equal(charges[1].body.matter_id,form.getAttribute('data-matter'));
 assert.equal(charges[0].body.contact_id,form.getAttribute('data-contact'));assert.equal(charges[1].body.contact_id,form.getAttribute('data-contact'));
 assert.equal(window.location.href,'/billing/payments');
})().catch(err=>{console.error(err);process.exitCode=1;});`
	cmd := exec.Command("node", "-e", harness)
	cmd.Stdin = bytes.NewReader(input)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rendered form script: %v\n%s", err, out)
	}
	if charges := c.LawPay.Charges(); len(charges) != 1 || charges[0].Amount != "19100" || c.Count(`SELECT count(*) FROM core.payments WHERE matter_id=$1 AND amount_cents=19100`, c.Open) != 1 {
		t.Fatalf("confirmed form payment: %+v", charges)
	}
}
