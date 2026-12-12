package coretest_test

import (
	"bytes"
	"encoding/base64"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// PLN-13 synthetic values a processor module might echo back: the card number, bank
// account and routing number the payer typed on its page, and a Hosted Fields token.
// Each is distinctive, so a match anywhere is a leak and never a coincidence.
const (
	modPLN13Card    = "4242818175753939"
	modPLN13Bank    = "60718293045"
	modPLN13Routing = "091300159"
	modPLN13Token   = "synthetic-hosted-fields-token-pln13"
)

// modPLN13Words is a module's error message or failure reason that echoes every value.
const modPLN13Words = "Card " + modPLN13Card + " bank account " + modPLN13Bank + " routing " + modPLN13Routing + " token " + modPLN13Token + " was declined."

// modPLN13Code is an error code the contract doesn't have, carrying the card number.
const modPLN13Code = "card_" + modPLN13Card

// modPLN13Values are the values no surface may hold.
var modPLN13Values = []string{modPLN13Card, modPLN13Bank, modPLN13Routing, modPLN13Token}

// modPLN13Held counts the columns of every table the core's role can read, in any
// schema, whose text holds text.
func modPLN13Held(c *coretest.Core, text string) int {
	return c.Count(`WITH cols AS MATERIALIZED (
SELECT c.table_schema, c.table_name, c.column_name FROM information_schema.columns c JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
WHERE t.table_type = 'BASE TABLE' AND c.table_schema NOT IN ('pg_catalog', 'information_schema') AND c.data_type IN ('text','character varying','jsonb','json','bytea')
AND has_table_privilege(format('%I.%I', c.table_schema, c.table_name), 'SELECT'))
SELECT count(*) FROM (SELECT (xpath('/row/n/text()', query_to_xml(format('SELECT count(*) AS n FROM %I.%I WHERE %I::text LIKE %L OR encode(convert_to(%I::text, ''UTF8''), ''hex'') LIKE %L', table_schema, table_name, column_name, '%' || $1 || '%', column_name, '%' || encode(convert_to($1, 'UTF8'), 'hex') || '%'), false, true, '')))[1]::text::int AS n FROM cols) held WHERE n > 0`, text)
}

// mailText is the decoded text of every part of a raw message, headers included.
func mailText(t *testing.T, raw string) string {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var walk func(header map[string][]string, body io.Reader) string
	walk = func(header map[string][]string, body io.Reader) string {
		get := func(k string) string {
			if v := header[k]; len(v) > 0 {
				return v[0]
			}
			return ""
		}
		media, params, _ := mime.ParseMediaType(get("Content-Type"))
		if strings.HasPrefix(media, "multipart/") {
			r := multipart.NewReader(body, params["boundary"])
			var out string
			for {
				part, err := r.NextRawPart()
				if err != nil {
					return out
				}
				out += walk(part.Header, part)
			}
		}
		switch strings.ToLower(get("Content-Transfer-Encoding")) {
		case "quoted-printable":
			body = quotedprintable.NewReader(body)
		case "base64":
			body = base64.NewDecoder(base64.StdEncoding, body)
		}
		b, _ := io.ReadAll(body)
		return string(b)
	}
	var head strings.Builder
	for k, v := range msg.Header {
		head.WriteString(k + ": " + strings.Join(v, " ") + "\n")
	}
	return head.String() + walk(msg.Header, msg.Body)
}

// TestAutopayModulePLN13KeepsNoProcessorWords is PLN-13 for the words a payment.plans.v1
// module sends back. Every refusal answers with an error message that echoes a card
// number, bank account, routing number and Hosted Fields token, some with an error code
// the contract doesn't have that carries the card number; failed charges and installments
// and unfinished authorizations report the same words as their reason. None of it may
// reach a table, a log line, an email, a module event, an API answer or a page: the core
// keeps only the contract's error code, or "unknown", and its own fixed words.
func TestAutopayModulePLN13KeepsNoProcessorWords(t *testing.T) {
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(io.MultiWriter(prev, &logged))
	t.Cleanup(func() { log.SetOutput(prev) })

	c, pp := planModuleFixture(t)
	surfaces := map[string]string{}
	keep := func(name string, r coretest.Resp) coretest.Resp {
		surfaces[name] = r.Body
		return r
	}

	// The autopay checkout: the module refuses to open its page, with a known code and
	// with one the contract doesn't have.
	init := c.Client.Must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": c.Open})
	offer, _ := init.JSON["autopay"].(map[string]any)
	checkout := map[string]any{"processor_module_id": init.JSON["processor"], "contact_id": init.JSON["contact_id"], "matter_id": c.Open, "amount_cents": 5000,
		"destination": "trust", "trust_account_id": init.JSON["trust_account_id"], "autopay": true, "autopay_cap_cents": moduleChargeCap,
		"autopay_authorization_text": offer["authorization_text"]}
	for i, code := range []string{"source_unusable", modPLN13Code} {
		pp.FailNextSaying("start_autopay_payment", code, modPLN13Words)
		r := keep("checkout refusal "+string(rune('a'+i)), c.Client.Do("POST", "/api/v1/payments/processor-initializations", checkout))
		if r.Code < http.StatusBadRequest {
			t.Fatalf("checkout the module refused: %d %s", r.Code, r.Body)
		}
	}
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-pln13")

	// schedule_invoice refused, with a known code and with one the contract doesn't have.
	for i, code := range []string{"already_scheduled", modPLN13Code} {
		pp.FailNextSaying("schedule_invoice", code, modPLN13Words)
		invoice, _ := sendModuleInvoice(t, c, 3+i)
		if autopayCharge(t, c, autopay, invoice) != nil {
			t.Fatalf("a refused schedule recorded a charge for %s", invoice)
		}
	}
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE operation = 'schedule_invoice' AND outcome IN ('already_scheduled', 'unknown')`); n != 2 {
		t.Errorf("refused schedule calls kept with their code: %d", n)
	}

	// A charge that fails with the module's words keeps fixed words.
	failing, _ := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	last := held[len(held)-1]
	if last.InvoiceID != failing {
		t.Fatalf("scheduled: %+v", held)
	}
	if r, _ := pp.RunScheduledInvoice(last.ID, false, modPLN13Words); r.Code != http.StatusNoContent {
		t.Fatalf("failed event: %d %s", r.Code, r.Body)
	}
	if ch := autopayCharge(t, c, autopay, failing); ch["status"] != "failed" || ch["failure_reason"] != "The payment module reported the charge failed." {
		t.Errorf("failed charge: %v", ch)
	}

	// The client's stop: the module refuses to cancel what is still scheduled.
	stopping, _ := sendModuleInvoice(t, c, 4)
	if ch := autopayCharge(t, c, autopay, stopping); ch == nil || ch["status"] != "scheduled" {
		t.Fatalf("charge to stop: %v", ch)
	}
	pp.FailNextSaying("cancel_scheduled", modPLN13Code, modPLN13Words)
	if r := keep("stop refused", c.Client.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)); r.Code < http.StatusBadRequest {
		t.Fatalf("stop the module refused: %d %s", r.Code, r.Body)
	}
	keep("autopay api", c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil))
	keep("autopay client api", c.Client.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay?matter_id="+c.Open, nil))
	keep("autopay page", c.Attorney.Must(http.StatusOK, "GET", "/billing/autopay/"+autopay, nil))

	// A plan: create_plan refused, then three authorizations that end with the module's
	// words, then an active plan whose installment fails with them.
	plan := c.OfferPaymentPlan(c.Open, c.ClientContact, 90000, 0, 3, "month", planDay(10))
	for i, code := range []string{"declined", modPLN13Code} {
		pp.FailNextSaying("create_plan", code, modPLN13Words)
		if r := keep("create_plan refusal "+string(rune('a'+i)), c.AuthorizeModulePlan(c.Client, plan.ID)); r.Code < http.StatusBadRequest {
			t.Fatalf("authorize the module refused: %d %s", r.Code, r.Body)
		}
		pp.FailNextSaying("create_plan", code, modPLN13Words)
		page := c.Client.Do("POST", "/portal/plans/"+plan.ID, url.Values{"idempotency_key": {"pln13-refused-" + string(rune('a'+i))}, "authorize": {"true"}})
		keep("portal create_plan refusal "+string(rune('a'+i)), page)
	}
	for _, outcome := range []string{"setup_failed", "declined", "outcome_unknown"} {
		ended := c.OfferPaymentPlan(c.Open, c.ClientContact, 60000, 0, 2, "month", planDay(10))
		if r := c.AuthorizeModulePlan(c.Client, ended.ID); r.Code != http.StatusOK {
			t.Fatalf("authorize before %s: %d %s", outcome, r.Code, r.Body)
		}
		if r, _ := pp.FinishSaying(pp.LastSession(ended.ID).ID, outcome, nil, modPLN13Words); r.Code != http.StatusNoContent {
			t.Fatalf("finish %s: %d %s", outcome, r.Code, r.Body)
		}
		keep("plan after "+outcome, c.Attorney.Must(http.StatusOK, "GET", "/api/v1/payment-plans/"+ended.ID, nil))
		keep("plan page after "+outcome, c.Attorney.Must(http.StatusOK, "GET", "/billing/plans/"+ended.ID, nil))
		keep("portal plan page after "+outcome, c.Client.Do("GET", "/portal/plans/"+ended.ID, nil))
	}
	if r := c.AuthorizeModulePlan(c.Client, plan.ID); r.Code != http.StatusOK {
		t.Fatalf("authorize: %d %s", r.Code, r.Body)
	}
	if r, _ := pp.Finish(pp.LastSession(plan.ID).ID, "active", nil); r.Code != http.StatusNoContent {
		t.Fatalf("finish active: %d %s", r.Code, r.Body)
	}
	got := c.GetPaymentPlan(c.Attorney, plan.ID)
	dues := planDues(t, got)
	if r, _ := pp.Occurrence(plan.ID, false, coretest.PlanOccurrence{ProviderOccurrenceID: "synthetic-occ-pln13", DueOn: dues[0], AmountCents: 30000, Attempts: 1, Reason: modPLN13Words}); r.Code != http.StatusNoContent {
		t.Fatalf("failed installment: %d %s", r.Code, r.Body)
	}
	pp.FailNextSaying("update_method", modPLN13Code, modPLN13Words)
	keep("update_method refusal", c.Client.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/method", map[string]any{}))
	pp.FailNextSaying("cancel_plan", modPLN13Code, modPLN13Words)
	keep("cancel_plan refusal", c.Attorney.Do("POST", "/api/v1/payment-plans/"+plan.ID+"/cancel", nil))
	keep("plan api", c.Attorney.Must(http.StatusOK, "GET", "/api/v1/payment-plans/"+plan.ID, nil))
	keep("plan page", c.Attorney.Must(http.StatusOK, "GET", "/billing/plans/"+plan.ID, nil))
	keep("portal plan page", c.Client.Do("GET", "/portal/plans/"+plan.ID, nil))
	keep("matter billing tab", c.Attorney.Must(http.StatusOK, "GET", "/practice/matters/"+c.Open+"?tab=time", nil))
	keep("portal home", c.Client.Do("GET", "/portal", nil))

	// Mail and module events go out, then every surface is read.
	c.DeliverEvents()
	c.DeliverMail()
	for i, m := range c.Mail.Messages() {
		surfaces["mail "+strconv.Itoa(i)+" raw"] = m.Data
		surfaces["mail "+strconv.Itoa(i)] = mailText(t, m.Data)
	}
	surfaces["log"] = logged.String()
	// The refusals reached the log and the payment error log, so their checks prove
	// something.
	if !strings.Contains(logged.String(), "refused start_autopay_payment: unknown") || !strings.Contains(logged.String(), "it refused the request (unknown).") {
		t.Error("the refusals weren't logged with their code")
	}
	if c.Count(`SELECT count(*) FROM core.billing_records WHERE kind = 'payment_error_log' AND body::jsonb->>'error_message' LIKE '%it refused the request (unknown).'`) == 0 {
		t.Error("the refused schedule isn't in the payment error log")
	}
	for _, value := range modPLN13Values {
		for name, body := range surfaces {
			if i := strings.Index(body, value); i >= 0 {
				t.Errorf("PLN-13: %s holds %q: ...%s...", name, value, body[max(0, i-120):min(len(body), i+len(value)+40)])
			}
		}
		if n := modPLN13Held(c, value); n != 0 {
			t.Errorf("PLN-13: %d columns hold %q", n, value)
		}
	}
}
