package core

import (
	"bytes"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

var payScreen = template.Must(template.New("pay").Parse(`<p><a href="/portal/pay/help">Payment help</a></p>{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}{{if .Intent}}<p>{{.Intent.Message}}</p><p>Amount: {{.AmountText}}. Destination: {{.Intent.Destination}}.</p>{{if eq .Intent.State "intent"}}<form id="pay-form" method="post" action="{{.SubmitAction}}" data-public-key="{{.Public}}" data-hosted-fields="{{.HostedFields}}"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="intent_id" value="{{.Intent.ID}}"><input type="hidden" name="return_to" value="{{.Return}}"><input type="hidden" name="token"><label>Payment method <select id="payment-method"><option value="card">Credit card</option><option value="bank">Bank transfer (ACH)</option></select></label><fieldset id="card-fields"><legend>Credit card</legend><label>Card number<div id="card-number"></div></label><label>Expiration month <input id="exp-month" inputmode="numeric" autocomplete="cc-exp-month"></label><label>Expiration year <input id="exp-year" inputmode="numeric" autocomplete="cc-exp-year"></label><label>Security code<div id="card-cvv"></div></label><label>Billing street <input id="billing-address" autocomplete="billing address-line1"></label><label>Billing ZIP <input id="billing-postal" autocomplete="billing postal-code"></label></fieldset><fieldset id="bank-fields" hidden><legend>Bank transfer (ACH)</legend><label>Routing number<div id="bank-routing"></div></label><label>Account number<div id="bank-number"></div></label><label>Account type <select id="bank-type"><option value="checking">Checking</option><option value="savings">Savings</option></select></label><label>Account holder <select id="bank-holder"><option value="individual">Individual</option><option value="business">Business</option></select></label><label>First name <input id="bank-given"></label><label>Last name <input id="bank-surname"></label><label>Business name <input id="bank-business"></label><p>I authorize {{.Firm}} to debit the account shown once for this payment. I confirm I can authorize this debit. This authorization ends when the debit is processed or I cancel it by contacting the firm.</p></fieldset><p id="pay-error" role="alert"></p><button type="submit">Pay</button></form>{{else}}<p>Transaction: {{.Intent.TransactionID}}</p>{{end}}{{else}}<form method="post" action="/portal/pay"><input type="hidden" name="csrf" value="{{.CSRF}}">{{range $key,$value:=.Fields}}<input type="hidden" name="{{$key}}" value="{{$value}}">{{end}}{{if .EnterAmount}}<label>Deposit amount <input inputmode="decimal" name="amount" required></label>{{end}}<button>Continue to payment</button></form>{{end}}<p><a href="{{.Return}}">Return to your account</a></p>`))

type payScreenView struct {
	CSRF, Error, Public, Return, SubmitAction, HostedFields, Firm, AmountText string
	Intent                                                                    *billing.PayIntent
	Amount                                                                    domain.Cents
	Fields                                                                    map[string]string
	EnterAmount                                                               bool
}

func payReturn(raw string) string {
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "" && u.Host == "" && strings.HasPrefix(u.Path, "/portal/client-portal/") && !strings.ContainsAny(raw, "\\\r\n") {
		return raw
	}
	return "/portal"
}
func (a *App) payPageRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /billing/take-payment", a.staffPayPage)
	m.HandleFunc("POST /billing/take-payment", a.staffPayStart)
	m.HandleFunc("POST /billing/take-payment/submit", a.staffPaySubmit)
	m.HandleFunc("GET /portal/pay", a.payPage)
	m.HandleFunc("POST /portal/pay", a.payPageStart)
	m.HandleFunc("POST /portal/pay/submit", a.payPageSubmit)
	m.HandleFunc("GET /portal/pay/help", func(w http.ResponseWriter, r *http.Request) {
		if _, err := a.principal(r); err != nil {
			writeErr(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<h1>Payments</h1><p>Open Pay beside your invoice, or Make a deposit on your account. The firm decides the amount of an invoice or replenishment request. Other deposits accept an amount in dollars. Card and bank account details go directly to LawPay hosted fields. Bank transfers may remain processing for a few business days.</p><p>Invoice payments normally go to trust; staff apply those funds to the invoice later. If you see a transaction number with a recording error, contact the firm with that number before trying again. Refunds are handled by the firm.</p><a href="/portal">Return to portal</a>`))
	})
	m.HandleFunc("GET /portal/pay/hostedfields.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte(payHostedFields))
	})
	m.HandleFunc("GET /admin/payments/reconciliation", a.paymentReconciliationPage)
	m.HandleFunc("POST /admin/payments/reconciliation", a.paymentReconciliationPost)
}
func (a *App) payPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if !billing.ClientOnly(p) {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	purpose := q.Get("purpose")
	switch purpose {
	case "invoice_pay":
		if _, err := a.Billing.InvoicePayability(r.Context(), p, domain.ID(q.Get("invoice_id"))); err != nil {
			writeErr(w, err)
			return
		}
	case "trust_deposit":
		if _, err := a.Billing.MatterPayability(r.Context(), p, domain.ID(q.Get("matter_id"))); err != nil {
			writeErr(w, err)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	fields := map[string]string{}
	for _, k := range []string{"purpose", "invoice_id", "matter_id", "replenishment_request_id", "return_to"} {
		fields[k] = q.Get(k)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	a.writePaymentScreen(w, r, payScreen, payScreenView{CSRF: csrfOf(r), Return: payReturn(q.Get("return_to")), Fields: fields, EnterAmount: purpose == "trust_deposit" && q.Get("replenishment_request_id") == ""}, "Make a payment", true)
}
func (a *App) payPageStart(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write", "trust:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	if !billing.ClientOnly(p) {
		http.NotFound(w, r)
		return
	}
	cents := int64(0)
	if raw := r.FormValue("amount"); raw != "" {
		cents, err = adapters.ParseDollars(raw)
		if err != nil {
			writeErr(w, domain.Invalid("amount_cents", "enter dollars and cents"))
			return
		}
	}
	in := billing.PayRequest{Purpose: r.FormValue("purpose"), MatterID: domain.ID(r.FormValue("matter_id")), InvoiceID: domain.ID(r.FormValue("invoice_id")), ReplenishmentRequestID: domain.ID(r.FormValue("replenishment_request_id")), AmountCents: domain.Cents(cents)}
	row, err := a.Billing.CreatePayIntent(r.Context(), p, in)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.renderPayIntent(w, r, row)
}
func (a *App) renderPayIntent(w http.ResponseWriter, r *http.Request, row billing.PayIntent) {
	returnPath := payReturn(r.FormValue("return_to"))
	action := "/portal/pay/submit"
	if strings.HasPrefix(r.URL.Path, "/billing/") {
		action = "/billing/take-payment/submit"
		returnPath = "/billing/payments"
	}
	public, _ := a.Settings.Get(r.Context(), "lawpay.public_key")
	hosted, _ := a.Settings.Get(r.Context(), "lawpay.hosted_fields_url")
	firm, _ := a.Settings.Get(r.Context(), "firm.name")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	a.writePaymentScreen(w, r, payScreen, payScreenView{CSRF: csrfOf(r), Public: public, HostedFields: hosted, Firm: firm, AmountText: adapters.FormatDollars(int64(row.AmountCents)), SubmitAction: action, Intent: &row, Amount: row.AmountCents, Return: returnPath}, "Make a payment", !strings.HasPrefix(r.URL.Path, "/billing/"))
}
func (a *App) payPageSubmit(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write", "trust:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	if !billing.ClientOnly(p) {
		http.NotFound(w, r)
		return
	}
	row, err := a.Billing.SubmitPayIntent(r.Context(), p, domain.ID(r.FormValue("intent_id")), r.FormValue("token"))
	if err != nil {
		writeErr(w, err)
		return
	}
	a.renderPayIntent(w, r, row)
}

var reconciliationScreen = template.Must(template.New("reconcile").Parse(`<p><a href="/admin?tab=payments">Payment settings</a> · <a href="/billing/take-payment">Take payment</a> · <a href="/help/topics/admin-payments">Help</a></p><form method="post"><input type="hidden" name="csrf" value="{{.CSRF}}"><button name="action" value="reconcile">Reconcile now</button></form><h2>Transactions</h2><form method="get"><label>Kind <select name="kind"><option value="">All</option><option value="charge">Charges</option><option value="refund">Refunds</option></select></label><label>State <input name="state"></label><button>Filter</button></form>{{range .Transactions.Charges}}<article><p>Matter {{.MatterID}} · {{.AmountCents}} cents · {{.Destination}} · {{.State}} · {{.TransactionID}}</p>{{if .PaymentID}}<a href="/billing/payments/{{.PaymentID}}">Core payment</a>{{end}}{{if eq .State "recorded_completed"}}<p>{{.RefundWarning}}</p><form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="payment_id" value="{{.PaymentID}}"><label>Refund amount <input name="amount" inputmode="decimal" required></label><label>Reason <input name="reason" required></label><button name="action" value="refund">Refund</button></form>{{end}}</article>{{end}}{{range .Transactions.Refunds}}<p>Refund {{.AmountCents}} cents · {{.State}} · {{.TransactionID}}</p>{{end}}<h2>Exceptions</h2>{{range .Exceptions}}<article><h3>{{.Kind}}</h3><p>{{.Status}} · {{.TransactionID}}</p><p>{{.Note}}</p>{{if eq .Status "open"}}{{if eq .Kind "unknown_transaction"}}<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="exception_id" value="{{.ID}}"><label>Matter <input name="matter_id" required></label><label>Client <input name="contact_id" required></label><button name="action" value="record_payment">Record verified payment</button></form>{{end}}{{if eq .Kind "external_refund"}}<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="exception_id" value="{{.ID}}"><button name="action" value="post_refund">Post verified refund</button></form>{{end}}{{if eq .Kind "refund_proposed"}}<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="exception_id" value="{{.ID}}"><button name="action" value="issue_refund">Issue proposed refund</button></form>{{end}}<form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="exception_id" value="{{.ID}}"><label>Resolution note <input name="note" required></label><button name="action" value="resolve">Resolve</button>{{if .IntentID}}<label>Verified LawPay transaction <input name="transaction_id"></label><button name="action" value="settle_charge">Settle interrupted charge</button><button name="action" value="release_charge">Release interrupted charge</button>{{end}}</form>{{end}}</article>{{else}}<p>No payment exceptions.</p>{{end}}`))

func (a *App) paymentReconciliationPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := a.Billing.LawPayExceptions(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	txs, err := a.Billing.LawPayTransactions(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	a.writePaymentScreen(w, r, reconciliationScreen, struct {
		CSRF         string
		Exceptions   []billing.LawPayException
		Transactions billing.LawPayReconciliation
	}{csrfOf(r), rows, filterLawPayTransactions(txs, r.URL.Query().Get("state"), r.URL.Query().Get("kind"))}, "Payment reconciliation", false)
}
func (a *App) paymentReconciliationPost(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentActionCaller(r, r.FormValue("action"))
	if err != nil {
		writeErr(w, err)
		return
	}
	switch r.FormValue("action") {
	case "test_connection":
		err = a.Billing.TestLawPayConnection(r.Context(), p)
	case "reconcile":
		if !p.HasRole(domain.RoleAdmin) {
			writeErr(w, domain.Forbidden("admin required"))
			return
		}
		err = a.Billing.SweepLawPay(r.Context())
	case "record_payment":
		_, err = a.Billing.RecordUnknownLawPay(r.Context(), p, domain.ID(r.FormValue("exception_id")), domain.ID(r.FormValue("matter_id")), domain.ID(r.FormValue("contact_id")))
	case "post_refund":
		_, err = a.Billing.PostExternalLawPayRefund(r.Context(), p, domain.ID(r.FormValue("exception_id")))
	case "issue_refund":
		_, err = a.Billing.IssueProposedLawPayRefund(r.Context(), p, domain.ID(r.FormValue("exception_id")))
	case "refund":
		amount, parseErr := adapters.ParseDollars(r.FormValue("amount"))
		if parseErr != nil {
			writeErr(w, domain.Invalid("amount", "enter dollars and cents"))
			return
		}
		_, err = a.Billing.RefundLawPay(r.Context(), p, domain.ID(r.FormValue("payment_id")), billing.RefundInput{AmountCents: domain.Cents(amount), Reason: r.FormValue("reason")})
	case "release_charge", "settle_charge":
		action := "release"
		if r.FormValue("action") == "settle_charge" {
			action = "settle"
		}
		err = a.Billing.ResolveLawPayChargeException(r.Context(), p, domain.ID(r.FormValue("exception_id")), r.FormValue("note"), action, r.FormValue("transaction_id"))
	case "resolve":
		err = a.Billing.ResolveLawPayException(r.Context(), p, domain.ID(r.FormValue("exception_id")), r.FormValue("note"))
	default:
		err = domain.Invalid("action", "unknown action")
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/admin/payments/reconciliation", http.StatusSeeOther)
}

// Hosted fields are provider-owned iframes; only their one-time token reaches core.
// Field types and token metadata follow the provider's hosted-fields contract.
// Sensitive field inputs are provider iframes; metadata inputs have no form names.
const payHostedFields = `(function () {
  var form = document.getElementById("pay-form");
  if (!form) return;
  var out = document.getElementById("pay-error");
  var method = document.getElementById("payment-method");
  var card, bank, busy = false;
  function value(id) { return document.getElementById(id).value; }
  function changeMethod() {
    document.getElementById("card-fields").hidden = method.value !== "card";
    document.getElementById("bank-fields").hidden = method.value !== "bank";
  }
  method.addEventListener("change", changeMethod);
  form.addEventListener("submit", function (event) {
    event.preventDefault();
    if (busy) return;
    if (!card || !bank) { out.textContent = "The payment fields are still loading."; return; }
    var fields = card, data;
    if (method.value === "bank") {
      fields = bank;
      data = {account_holder_type: value("bank-holder"), account_type: value("bank-type")};
      if (data.account_holder_type === "business") data.name = value("bank-business");
      else { data.given_name = value("bank-given"); data.surname = value("bank-surname"); }
    } else {
      data = {exp_month: value("exp-month"), exp_year: value("exp-year"), postal_code: value("billing-postal"), address1: value("billing-address")};
    }
    busy = true;
    fields.getPaymentToken(data).then(function (token) {
      // Submit exactly the core identifiers, CSRF and the one-time provider token.
      var request = document.createElement("form");
      request.method = "post"; request.action = form.action;
      ["csrf", "intent_id", "return_to"].forEach(function (name) {
        var input = document.createElement("input"); input.type = "hidden"; input.name = name; input.value = form.elements[name].value; request.appendChild(input);
      });
      var input = document.createElement("input"); input.type = "hidden"; input.name = "token"; input.value = token.id; request.appendChild(input);
      document.body.appendChild(request); request.submit();
    }).catch(function () { busy = false; out.textContent = "Check the payment details and try again."; });
  });
  var script = document.createElement("script"); script.src = form.getAttribute("data-hosted-fields");
  script.onload = function () {
    var key = form.getAttribute("data-public-key");
    try {
      card = window.AffiniPay.HostedFields.initializeFields({publicKey: key, fields: [
        {selector: "#card-number", input: {type: "credit_card_number"}},
        {selector: "#card-cvv", input: {type: "cvv"}}
      ]}, function () {});
      bank = window.AffiniPay.HostedFields.initializeFields({publicKey: key, fields: [
        {selector: "#bank-number", input: {type: "bank_account_number"}},
        {selector: "#bank-routing", input: {type: "routing_number"}}
      ]}, function () {});
    } catch (_) { out.textContent = "The payment form could not load. Try again later."; }
  };
  script.onerror = function () { out.textContent = "The payment form could not load. Try again later."; };
  document.head.appendChild(script); changeMethod();
})();`

var staffPayScreen = template.Must(template.New("staff-pay").Parse(`<p><a href="/help/topics/admin-payments">Payment help</a></p><form method="post" action="/billing/take-payment"><input type="hidden" name="csrf" value="{{.CSRF}}"><label>Matter <input name="matter_id" value="{{.Matter}}" required></label><label>Client <input name="contact_id" value="{{.Contact}}"></label><label>Invoice (operating payments only) <input name="invoice_id" value="{{.Invoice}}"></label><label>Amount <input name="amount" inputmode="decimal" required></label><label>Destination <select name="destination"><option value="operating">Operating</option><option value="trust">Trust</option></select></label><button>Continue to payment</button></form><a href="/billing/payments">Back to payments</a>`))

func (a *App) staffPayPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) {
		writeErr(w, domain.Forbidden("staff payment access required"))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	a.writePaymentScreen(w, r, staffPayScreen, struct{ CSRF, Matter, Contact, Invoice string }{csrfOf(r), r.URL.Query().Get("matter_id"), r.URL.Query().Get("contact_id"), r.URL.Query().Get("invoice_id")}, "Take payment", false)
}
func (a *App) staffPayStart(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	if r.FormValue("destination") == billing.DestTrust {
		if err := a.scopes(r, "trust:write"); err != nil {
			writeErr(w, err)
			return
		}
	}
	amount, err := adapters.ParseDollars(r.FormValue("amount"))
	if err != nil {
		writeErr(w, domain.Invalid("amount", "enter dollars and cents"))
		return
	}
	row, err := a.Billing.CreatePayIntent(r.Context(), p, billing.PayRequest{Purpose: "staff_charge", MatterID: domain.ID(r.FormValue("matter_id")), ContactID: domain.ID(r.FormValue("contact_id")), InvoiceID: domain.ID(r.FormValue("invoice_id")), Destination: r.FormValue("destination"), AmountCents: domain.Cents(amount)})
	if err != nil {
		writeErr(w, err)
		return
	}
	a.renderPayIntent(w, r, row)
}
func (a *App) staffPaySubmit(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	id := domain.ID(r.FormValue("intent_id"))
	row, err := a.Billing.PayIntent(r.Context(), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if row.Destination == billing.DestTrust {
		if err := a.scopes(r, "trust:write"); err != nil {
			writeErr(w, err)
			return
		}
	}
	row, err = a.Billing.SubmitPayIntent(r.Context(), p, id, r.FormValue("token"))
	if err != nil {
		writeErr(w, err)
		return
	}
	a.renderPayIntent(w, r, row)
}

func (a *App) writePaymentScreen(w http.ResponseWriter, r *http.Request, t *template.Template, data any, title string, client bool) {
	if t == payScreen || t == staffPayScreen {
		policy := help.CSP
		sources := "'self'"
		hosted, err := a.Settings.Get(r.Context(), "lawpay.hosted_fields_url")
		if err != nil {
			writeErr(w, err)
			return
		}
		u, err := url.Parse(hosted)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(u.Host, "* ;'\"\\\r\n\t") {
			writeErr(w, domain.Invalid("lawpay.hosted_fields_url", "must be an HTTPS script URL"))
			return
		}
		sources += " " + u.Scheme + "://" + u.Host
		policy = strings.ReplaceAll(policy, "script-src 'self'", "script-src "+sources)
		w.Header().Set("Content-Security-Policy", policy+"; frame-src "+sources)
		w.Header().Set("X-Content-Type-Options", "nosniff")
	}
	var body bytes.Buffer
	if err := t.Execute(&body, data); err != nil {
		writeErr(w, err)
		return
	}
	page := frame.Page{Title: title, Area: "billing", Body: template.HTML(body.String())}
	if t == payScreen {
		page.Scripts = []string{"/portal/pay/hostedfields.js"}
	}
	if client {
		frame.Bare(w, page)
	} else {
		frame.Write(w, r, page)
	}
}
