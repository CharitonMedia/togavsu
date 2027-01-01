package core

import (
	"bytes"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// payScreen is the client's deposit dialog. Take consultation payment draws its "body"
// in a panel of the staff screen instead (staffPayBody), with no dialog over the page.
var payScreen = template.Must(template.New("pay").Parse(`<link rel="stylesheet" href="/ui/appearance.css"><link rel="stylesheet" href="/portal/pay/hostedfields.css"><div role="dialog" aria-modal="true" aria-labelledby="pay-heading" class="lawpay-overlay"><div class="lawpay-dialog"><h1 id="pay-heading">{{if .Staff}}Consultation payment{{else if .Invoice}}Pay invoice {{.Invoice}}{{else}}Deposit to trust{{end}}</h1>{{if .Off}}<p id="pay-off">{{.Off}}</p>{{else}}{{template "body" .}}{{end}}<p><a href="{{.Return}}">Close</a> · <a href="/portal/pay/help">Payment help</a></p></div></div>{{define "body"}}<p id="pay-instructions">{{if .Staff}}Enter your card details manually.{{else if .CardOnly}}Enter your card details.{{else}}Enter your card or bank account details.{{end}}</p>{{if .Invoice}}<p id="pay-held">Your payment is held in the firm's trust account until it's applied to this invoice.</p>{{else if not .Staff}}<p id="pay-held">Your deposit is held in the firm's trust account and applied to your invoices as work is completed.</p>{{end}}<form id="pay-form" data-return="{{.Return}}" data-staff="{{.Staff}}" data-hosted-fields="{{.Hosted}}" data-matter="{{.Matter}}" data-replenishment="{{.Replenishment}}" data-invoice="{{.InvoiceID}}" data-contact="{{.Contact}}"><input type="hidden" name="csrf" value="{{.CSRF}}">{{if .Staff}}<input type="hidden" id="expected-amount" name="expected_amount_cents"><label>Consultation <select id="fee-type"><option value="standard_consultation">Standard</option><option value="emergency_consultation">Emergency</option></select></label><p id="fee-amount"></p>{{else}}<label>{{if .Invoice}}Amount (USD){{else}}Deposit amount (USD){{end}} <input id="pay-amount" inputmode="decimal" required></label>{{end}}{{if not .Staff}}{{if not .CardOnly}}<fieldset id="pay-with"><legend>Pay with</legend><label><input type="radio" name="pay_with" value="card" checked> Card</label><label><input type="radio" name="pay_with" value="bank"> Bank account (ACH)</label></fieldset>{{end}}<fieldset id="pay-card"><legend>Card</legend>{{end}}<label>Name on card <input id="billing-name" required autocomplete="{{if .Staff}}off{{else}}cc-name{{end}}"></label><label>Email <input id="billing-email" type="email" required autocomplete="{{if .Staff}}off{{else}}email{{end}}"></label><div class="lawpay-row"><label class="wide">Billing address <input id="billing-address" required autocomplete="{{if .Staff}}off{{else}}billing address-line1{{end}}"></label><label>Billing ZIP <input id="billing-postal" required autocomplete="{{if .Staff}}off{{else}}billing postal-code{{end}}"></label></div><label>Card number<div id="card-number" class="lawpay-field"></div></label><div class="lawpay-row"><label>Expiration month <input id="exp-month" inputmode="numeric" required ` + monthRule + ` autocomplete="{{if .Staff}}off{{else}}cc-exp-month{{end}}"></label><label>Expiration year <input id="exp-year" inputmode="numeric" required ` + yearRule + ` autocomplete="{{if .Staff}}off{{else}}cc-exp-year{{end}}"></label><label>CVV<div id="card-cvv" class="lawpay-field"></div></label></div>{{if not .Staff}}</fieldset>{{end}}{{if not (or .Staff .CardOnly)}}<fieldset id="pay-bank" disabled hidden><legend>Bank account</legend><label>Account holder <select id="bank-holder"><option value="individual">A person</option><option value="business">A business</option></select></label><p id="bank-person"><label>First name <input id="bank-given-name" required autocomplete="off"></label><label>Last name <input id="bank-surname" required autocomplete="off"></label></p><p id="bank-company" hidden><label>Business name <input id="bank-business-name" required disabled autocomplete="off"></label></p><label>Account type <select id="bank-account-type"><option value="checking">Checking</option><option value="savings">Savings</option></select></label><label>Routing number<div id="routing-number" class="lawpay-field"></div></label><label>Bank account number<div id="bank-account-number" class="lawpay-field"></div></label></fieldset>{{end}}{{if not .Staff}}<fieldset id="autopay" hidden><legend>Autopay</legend><label><input type="checkbox" id="autopay-on" name="autopay" value="true"> Pay this matter's future invoices automatically from this card{{if not .CardOnly}} or bank account{{end}}, up to $<input id="autopay-cap" name="autopay_cap" inputmode="decimal" size="9" aria-label="Autopay limit per invoice in dollars"> per invoice</label><p id="autopay-terms"></p><p class="hint">You can turn off autopay at any time from your client portal.</p></fieldset>{{end}}<p id="pay-error" role="alert"></p><button id="pay-submit" class="lawpay-go" type="submit" disabled>{{if .Staff}}Pay consultation fee{{else if .Invoice}}Pay invoice{{else}}Deposit to trust{{end}}</button></form><p id="pay-by">Payments processed securely by LawPay. {{if or .Staff .CardOnly}}Your card details never reach our servers.{{else}}Your card or bank account details never reach our servers.{{end}}</p>{{end}}`))

type payScreenView struct {
	CSRF, Public, Hosted, Matter, Contact, Replenishment, Return string
	// InvoiceID and Invoice, its number, are set when the client came to pay an invoice.
	// Off, when set, is shown in place of the form.
	InvoiceID, Invoice, Off string
	Staff, CardOnly         bool
}

func payReturn(raw string) string {
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "" && u.Host == "" && strings.HasPrefix(u.Path, "/portal/client-portal/") && !strings.ContainsAny(raw, "\\\r\n") {
		return raw
	}
	return "/portal"
}
func (a *App) payPageRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /portal/pay", a.payPage)
	m.HandleFunc("GET /billing/take-payment", a.staffPayPage)
	m.HandleFunc("GET /portal/pay/hostedfields.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		_, _ = w.Write([]byte(payStyles))
	})
	m.HandleFunc("GET /portal/pay/hostedfields.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		if demo.Enabled {
			_, _ = w.Write([]byte(demoPaymentJS))
			return
		}
		_, _ = w.Write([]byte(payHostedFields))
	})
	m.HandleFunc("GET /portal/pay/help", func(w http.ResponseWriter, r *http.Request) {
		if _, err := a.principal(r); err != nil {
			writeErr(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<h1>Payments</h1><p>Use Deposit to trust in your client account. Enter your card, address, ZIP and expiry yourself. The firm sets the minimum and maximum deposit in Administrative > Payments. If your card was charged but the deposit could not be recorded, contact the firm with the transaction number shown. Staff handle refunds in the LawPay console.</p><a href="/portal">Return to portal</a>`))
	})
}
func (a *App) payPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "matters:read")
	if err != nil {
		writeErr(w, err)
		return
	}
	if !billing.ClientOnly(p) {
		http.NotFound(w, r)
		return
	}
	if _, err = a.Billing.MatterPayability(r.Context(), p, domain.ID(r.URL.Query().Get("matter_id"))); err != nil {
		writeErr(w, err)
		return
	}
	a.renderPaymentScreen(w, r, p, false)
}
func (a *App) staffPayPage(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	if !p.HasRole(domain.RoleStaff) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleAdmin) {
		writeErr(w, domain.Forbidden("staff payment access required"))
		return
	}
	if r.URL.Query().Get("matter_id") == "" || r.URL.Query().Get("contact_id") == "" {
		body, err := a.staffPayBody(r, p, "", "")
		if err != nil {
			writeErr(w, err)
			return
		}
		frame.Write(w, r, frame.Page{Title: "Take consultation payment", Area: "billing", Body: body})
		return
	}
	if err = a.Billing.ValidateConsultPayment(r.Context(), p, domain.ID(r.URL.Query().Get("contact_id")), domain.ID(r.URL.Query().Get("matter_id"))); err != nil {
		writeErr(w, err)
		return
	}
	a.renderPaymentScreen(w, r, p, true)
}

// staffPayBody draws Take consultation payment as panels: picking the matter and client,
// and once both are picked, the payment form (payment, empty until then) with the page's
// style sheet above the panels and its links below.
func (a *App) staffPayBody(r *http.Request, p domain.Principal, payment template.HTML, foot string) (template.HTML, error) {
	bodies := map[string]template.HTML{"pick": a.consultForm(r, p)}
	if payment != "" {
		bodies["payment"] = payment
	}
	panels, err := a.payPanels(r, p, billing.LayoutTakePayment, "", bodies)
	if err != nil {
		return "", err
	}
	head := ""
	if payment != "" {
		head = `<link rel="stylesheet" href="/portal/pay/hostedfields.css">`
	}
	return template.HTML(head + string(panels) + foot), nil
}

// consultForm asks which matter and client a consultation payment is for. The matter
// picker lists the open matters p can read, as practice lists them; when they can't
// be listed it's a typed matter id box.
func (a *App) consultForm(r *http.Request, p domain.Principal) template.HTML {
	var picks practice.MatterList
	if a.Practice != nil {
		if lists, err := a.Practice.PickerMatters(r.Context(), p); err == nil {
			picks = lists.Pickable
		}
	}
	q := r.URL.Query()
	return template.HTML(`<form method="get"><label>Matter ` + string(picks.Field("matter_id", "consult-matter", "Select matter", true, q.Get("matter_id"))) +
		`</label><label>Client's contact id <input id="consult-contact" name="contact_id" required value="` + template.HTMLEscapeString(q.Get("contact_id")) +
		`"></label><button>Continue to secure card fields</button></form>`)
}

// lawPayAPI is where LawPay's script sends a finished card or bank account for its token.
const lawPayAPI = "https://api.affinipay.com"

// hostedFieldsPolicy is what LawPay's script needs of a page's security policy: the script
// itself, the frames its card boxes are in, and its token call. The script also compiles its
// own checks from text when it starts, and without unsafe-eval it stops before it draws a
// box. Only the pages that take a card or bank account allow that.
func hostedFieldsPolicy(script *url.URL) string {
	source := script.Scheme + "://" + script.Host
	return "script-src 'self' 'unsafe-eval' " + source + "; frame-src 'self' " + source + "; connect-src 'self' " + lawPayAPI
}

// hostedFieldsHeaders lets the page load LawPay's Hosted Fields script and frames and
// returns the script's address.
func (a *App) hostedFieldsHeaders(w http.ResponseWriter, r *http.Request) (string, error) {
	hosted := a.hostedFieldsScript(r.Context())
	u, err := url.Parse(hosted)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(u.Host, "* ;'\"\\\r\n\t") {
		return "", domain.Invalid("lawpay.hosted_fields_url", "must be an HTTPS script URL")
	}
	w.Header().Set("Content-Security-Policy", strings.ReplaceAll(help.CSP, "script-src 'self'", hostedFieldsPolicy(u)))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	return hosted, nil
}

func (a *App) renderPaymentScreen(w http.ResponseWriter, r *http.Request, p domain.Principal, staff bool) {
	if demo.Enabled {
		a.renderDemoPaymentScreen(w, r, p, staff)
		return
	}
	hosted, err := a.hostedFieldsHeaders(w, r)
	if err != nil {
		writeErr(w, err)
		return
	}
	v := payScreenView{CSRF: csrfOf(r), Hosted: hosted, Matter: r.URL.Query().Get("matter_id"), Contact: r.URL.Query().Get("contact_id"), Replenishment: r.URL.Query().Get("replenishment_request_id"), Return: payReturn(r.URL.Query().Get("return_to")), Staff: staff}
	if staff {
		v.Return = "/billing/payments"
	} else {
		invoice := domain.ID(r.URL.Query().Get("invoice_id"))
		page, err := a.Billing.DepositPage(r.Context(), p, domain.ID(v.Matter), invoice)
		if err != nil {
			writeErr(w, err)
			return
		}
		v.InvoiceID, v.Invoice, v.Off, v.CardOnly = string(invoice), page.InvoiceNumber, page.Off, page.CardOnly
	}
	var buf bytes.Buffer
	if staff {
		// The staff form sits in a panel, so its labels keep the dialog's styles.
		buf.WriteString(`<div class="lawpay-dialog lawpay-inline">`)
		err = payScreen.ExecuteTemplate(&buf, "body", v)
		buf.WriteString(`</div>`)
	} else {
		err = payScreen.Execute(&buf, v)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	page := frame.Page{Title: "LawPay", Area: "billing", Body: template.HTML(buf.String()), Scripts: []string{"/portal/pay/hostedfields.js"}}
	if staff {
		if page.Body, err = a.staffPayBody(r, p, page.Body, staffPayFoot(v.Return)); err != nil {
			writeErr(w, err)
			return
		}
		frame.Write(w, r, page)
	} else {
		page.RestoreNotice = true
		frame.Bare(w, page)
	}
}

// Both screens initialize the card-number and CVV iframe slots. The client's screen can
// also take a bank account (ACH) in LawPay's routing and account number slots, as the
// plan pages do (PRD 5.2); those load when the client picks it. Plain billing fields start
// empty and are read only when the person submits the form, and the inputs have no name,
// so only the token reaches Togavsu.
const payHostedFields = cardBoxesJS + `(function () {
 var form=document.getElementById('pay-form'); if(!form)return;
 var out=document.getElementById('pay-error'),button=document.getElementById('pay-submit');
 var staff=form.getAttribute('data-staff')==='true',ready=false,api=null,publicKey='',boxes={card:null,bank:null},cardSet=document.getElementById('pay-card'),bankSet=document.getElementById('pay-bank'),busy=false,session='',attemptLocked=false,fees={},expectedField=document.getElementById('expected-amount'),autopayText='',moduleInit=null,moduleAttempts=new Map();
 function value(id){return document.getElementById(id).value;}
 function el(id){return document.getElementById(id);}
 function method(){if(staff||!bankSet)return 'card';var on=form.querySelector('input[name=pay_with]:checked');return on?on.value:'card';}
 function business(){return value('bank-holder')==='business';}
 function selectionMatches(){if(!staff)return true;var matter=document.getElementById('consult-matter'),contact=document.getElementById('consult-contact');if(!matter||!contact)return true;return matter.value===form.getAttribute('data-matter')&&contact.value===form.getAttribute('data-contact');}
 function watchSelection(){if(!staff)return;['consult-matter','consult-contact'].forEach(function(id){var node=document.getElementById(id);if(!node)return;var note=function(){if(!selectionMatches())out.textContent='The matter or client changed. Continue to secure card fields again before paying.';else if(out.textContent.indexOf('The matter or client changed')===0)out.textContent='';showMethod();};node.addEventListener('change',note);node.addEventListener('input',note);});}
 function showMethod(){var m=method();if(bankSet&&!moduleInit){var b=business();cardSet.disabled=cardSet.hidden=m!=='card';bankSet.disabled=bankSet.hidden=m!=='bank';el('bank-person').hidden=b;el('bank-given-name').disabled=el('bank-surname').disabled=b;el('bank-company').hidden=!b;el('bank-business-name').disabled=!b;}
  ready=!!boxes[m]&&selectionMatches();button.disabled=!ready||busy||attemptLocked;}
 function loadBank(){if(boxes.bank||!api||!bankSet)return;try{boxes.bank=lawPayBoxes.open(api,publicKey,[{id:'routing-number',type:'routing_number'},{id:'bank-account-number',type:'bank_account_number'}],showMethod);showMethod();}catch(err){report('PAY-104','Payment fields could not be initialized. Please reload the page.');}}
 function bankDetails(){var extra={account_holder_type:business()?'business':'individual',account_type:value('bank-account-type')};if(business()){extra.name=value('bank-business-name');}else{extra.given_name=value('bank-given-name');extra.surname=value('bank-surname');}return extra;}
 function showFee(){var amount=fees[value('fee-type')];if(expectedField)expectedField.value=amount===undefined?'':String(amount);document.getElementById('fee-amount').textContent=amount?'$'+(amount/100).toFixed(2):'Set the consultation fee in Admin > Payments.';}
 function report(code,detail){out.textContent=detail;return fetch('/api/v1/portal/pay/client-error',{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':form.elements.csrf.value},body:JSON.stringify({matter_id:form.getAttribute('data-matter'),error_code:code})}).then(function(r){return r.text();}).catch(function(){});}
 function showAutopay(init){if(init.autopay&&init.autopay.offered){autopayText=init.autopay.authorization_text;document.getElementById('autopay-terms').textContent=autopayText;document.getElementById('autopay-cap').value=(init.autopay.default_cap_cents/100).toFixed(2);document.getElementById('autopay').hidden=false;}}
 // PRD 5.8: with a processor module that offers autopay (it provides start_autopay_payment),
 // the card is entered on the module's own page, so the page keeps the amount and the
 // autopay box and hands the deposit to the module. Any other module handles the payment
 // on its own, outside this page.
 function moduleForm(){['pay-with','pay-card','pay-bank'].forEach(function(id){var set=el(id);if(set){set.hidden=true;set.disabled=true;}});['billing-name','billing-email','billing-address','billing-postal','exp-month','exp-year','card-number','card-cvv'].forEach(function(id){var el=document.getElementById(id),label=el&&el.closest('label');if(el)el.required=false;if(label)label.hidden=true;});
  var instructions=el('pay-instructions');if(instructions)instructions.textContent='Enter your deposit amount and continue to the payment module.';
  document.getElementById('pay-by').textContent='The firm\'s payment module takes your card or bank details. They never reach our servers.';
  document.getElementById('pay-amount').value=moduleInit.amount_cents?(moduleInit.amount_cents/100).toFixed(2):'';showAutopay(moduleInit);
  button.textContent='Continue to payment';ready=true;button.disabled=false;}
 async function moduleSubmit(){var body={processor_module_id:moduleInit.processor,contact_id:moduleInit.contact_id,matter_id:form.getAttribute('data-matter'),amount_cents:Math.round(Number(value('pay-amount'))*100),destination:'trust',trust_account_id:moduleInit.trust_account_id};
  if(form.getAttribute('data-replenishment'))body.replenishment_request_id=form.getAttribute('data-replenishment');
  // payment.plans.v1: the card or bank account is entered only on the module's page
  // (start_autopay_payment), which opens for a deposit with the autopay box ticked, so the
  // browser goes to authorization_url at once. This page has no card fields for a module, so
  // with the box unticked it sends nothing and says so. Until the client gets to the module's
  // page nothing can be charged, so a refusal leaves the form usable, and an answer with no
  // https address is never taken as a payment.
  if(!(autopayText&&document.getElementById('autopay-on').checked)){out.textContent='Nothing was charged. With the firm\'s payment module, this page takes a deposit only with autopay, on the module\'s own page. Tick the autopay box to go there, or contact the firm to pay another way.';return;}
  body.autopay=true;body.autopay_cap_cents=Math.round(Number(value('autopay-cap'))*100);body.autopay_authorization_text=autopayText;
  // A retry of the same checkout must use its original key, including after
  // a lost response or a failed final database write.
  var identity=JSON.stringify(body),key=moduleAttempts.get(identity);
  if(!key){key=window.crypto.randomUUID();moduleAttempts.set(identity,key);}
  var started;try{started=await post('/api/v1/payments/processor-initializations',body,key);}catch(err){
   // Only a confirmed denial permits a new key. A failed replacement may
   // leave the original payment grant active, so reuse its key.
   if(err.code==='checkout_denied'||(err.details&&err.details.checkout_denied===true))moduleAttempts.delete(identity);throw err;}
  var page=started.authorization_url;
  ready=false;attemptLocked=true;
  if(typeof page!=='string'||page.indexOf('https://')!==0){out.textContent='The payment module\'s page didn\'t open, so nothing was charged. Please contact the firm.';return;}
  out.textContent='Opening the payment module\'s page.';window.location.href=page;}
 function post(path,body,key){var headers={'Content-Type':'application/json','X-CSRF-Token':form.elements.csrf.value};if(key)headers['Idempotency-Key']=key;return fetch(path,{method:'POST',headers:headers,body:JSON.stringify(body)}).then(async function(res){var data=await res.json();if(!res.ok){var error=new Error(data.error||data.message||'Payment failed');error.status=res.status;error.code=data.code;error.details=data.details;throw error;}return data;});}
 async function start(){
  watchSelection();
  if(!staff){var init=await post('/api/v1/portal/pay/init',{purpose:'trust_deposit',matter_id:form.getAttribute('data-matter'),replenishment_request_id:form.getAttribute('data-replenishment'),invoice_id:form.getAttribute('data-invoice')});if(init.processor!=='lawpay'){if(init.autopay&&init.autopay.offered){moduleInit=init;moduleForm();return;}out.textContent='The selected payment processor module is handling this payment.';return;}session=init.session_token;document.getElementById('pay-amount').value=init.amount_cents?(init.amount_cents/100).toFixed(2):'';
   // PRD 5.7: the autopay box shows only when the core offers it, with the firm's own words.
   showAutopay(init);}
  var config=await fetch('/api/v1/payments/hosted-fields').then(async function(r){var data=await r.json();if(!r.ok)throw new Error(data.error||data.message||'Payment configuration unavailable');return data;});
  if(config.processor!=='lawpay'){out.textContent='This payment is handled by the selected payment module.';return;}
  if(staff){fees=config.fees;if(config.consult_fee_enabled===false)throw new Error('Consultation fees are off in Admin > Payments.');var fee=document.getElementById('fee-type');fee.addEventListener('change',showFee);showFee();}
  publicKey=config.public_key;
  if(bankSet){Array.prototype.forEach.call(form.querySelectorAll('input[name=pay_with]'),function(r){r.addEventListener('change',function(){out.textContent='';if(method()==='bank')loadBank();showMethod();});});el('bank-holder').addEventListener('change',showMethod);showMethod();}
  var script=document.createElement('script');script.src=config.hosted_fields_url;
  script.onload=function(){try{api=window.AffiniPay.HostedFields;boxes.card=lawPayBoxes.open(api,publicKey,[{id:'card-number',type:'credit_card_number'},{id:'card-cvv',type:'cvv'}],showMethod);showMethod();if(method()==='bank')loadBank();}catch(err){report('PAY-104','Payment fields could not be initialized. Please reload the page.');}};
  script.onerror=function(){report('PAY-101','Payment SDK failed to load.');};document.head.appendChild(script);
 }
 // A press also checks LawPay's boxes when one of the page's own stops the form.
 button.addEventListener('click',function(){if(!moduleInit&&!busy&&!attemptLocked&&ready)boxes[method()].press();});
 form.addEventListener('submit',async function(event){event.preventDefault();
  if(staff&&!selectionMatches()){out.textContent='The matter or client changed. Continue to secure card fields again before paying.';button.disabled=true;return;}
  if(moduleInit){if(busy||attemptLocked||!ready)return;busy=true;button.disabled=true;try{await moduleSubmit();}catch(err){await report('PAY-105',err.message+(attemptLocked?' Please contact the firm before attempting another payment.':''));}finally{busy=false;button.disabled=!ready||attemptLocked;}return;}
  var m=method(),use=boxes[m];
  if(busy||attemptLocked||!ready||!use)return;out.textContent='';if(!use.press())return;busy=true;button.disabled=true;lawPayBoxes.working(button,'Sending the payment…');
  try{var feeType=staff?value('fee-type'):'',expectedAmount=expectedField&&expectedField.value!==''?Number(expectedField.value):undefined;var token=await use.fields.getPaymentToken(m==='bank'?bankDetails():{name:value('billing-name'),email:value('billing-email'),address1:value('billing-address'),postal_code:value('billing-postal'),exp_month:value('exp-month'),exp_year:lawPayBoxes.year(value('exp-year'))});
   var body,path;
   if(staff){path='/api/v1/operating/pay';body={token_id:token.id,fee_type:feeType,expected_amount_cents:expectedAmount,matter_id:form.getAttribute('data-matter'),contact_id:form.getAttribute('data-contact')};}
   else {path='/api/v1/portal/pay';body={token_id:token.id,session_token:session,amount_cents:Math.round(Number(value('pay-amount'))*100)};
    if(autopayText&&document.getElementById('autopay-on').checked){body.autopay=true;body.autopay_cap_cents=Math.round(Number(value('autopay-cap'))*100);body.autopay_authorization_text=autopayText;}}
   var key=window.crypto.randomUUID();
   // A lost response can hide a successful charge. Never tokenize or charge again
   // from this attempt, including after subsequent SDK readiness callbacks.
   attemptLocked=true;
   var result=await post(path,body,key);
   if(result.processor&&result.processor!=='lawpay'){ready=false;out.textContent='This payment is handled by the selected payment module.';return;}
   if(result.ok!==true||!result.payment_id||!result.lawpay_transaction_id||!['COMPLETED','AUTHORIZED','completed'].includes(result.status)){ready=false;throw new Error('Payment was not confirmed. Please contact the firm before attempting another payment.');}
   if(result.autopay_note){ready=false;out.textContent=result.autopay_note;var back=document.createElement('a');back.href=form.getAttribute('data-return');back.textContent='Back to the portal';out.appendChild(document.createTextNode(' '));out.appendChild(back);return;}
   if(Number.isInteger(result.amount_cents)){out.className='lawpay-done';out.textContent='Paid $'+(result.amount_cents/100).toFixed(2)+'.';}
   window.location.href=form.getAttribute('data-return');
  }catch(err){if(staff&&err.code==='consult_fee_changed'&&err.details&&Number.isInteger(err.details.amount_cents)){fees[feeType]=err.details.amount_cents;showFee();if(err.details.enabled===true){attemptLocked=false;out.textContent='The consultation fee changed. Review the current price and submit again to confirm.';}else{out.textContent='Consultation fees are off in Admin > Payments.';}}else if(attemptLocked&&err.status===422){
   // 422 is the core's word that nothing was charged: a declined card, an amount outside the
   // firm's limits. Any other answer leaves the attempt locked.
   attemptLocked=false;report('PAY-105',err.message+' You can try again, or use another card.');
  }else{report('PAY-105',(attemptLocked?err.message:lawPayBoxes.refusal(err))+(attemptLocked?' Please contact the firm before attempting another payment.':''));}}finally{busy=false;lawPayBoxes.working(button);button.disabled=!ready||attemptLocked;}
 });
 start().catch(function(err){report('PAY-INIT',err.message);});
})();`

// staffPayFoot is the staff payment screen's links, below its panels.
func staffPayFoot(back string) string {
	return `<p><a href="` + template.HTMLEscapeString(back) + `">Close</a> · <a href="/portal/pay/help">Payment help</a></p>`
}

// monthRule and yearRule let the browser say what a card's date needs before the form goes.
const (
	monthRule = `pattern="0?[1-9]|1[0-2]" title="The month as a number, 1 to 12"`
	yearRule  = `pattern="(20)?[0-9]{2}" title="The year on the card, such as 2030"`
)

const payStyles = `.lawpay-dialog .lawpay-done{color:inherit;font-weight:600}.lawpay-inline{width:auto;max-height:none;overflow:visible;background:none;padding:0;border-radius:0}.lawpay-overlay{position:fixed;inset:0;z-index:100;display:flex;align-items:center;justify-content:center;background:#0006;padding:1rem}.lawpay-dialog{width:min(560px,92vw);max-height:92vh;overflow:auto;background:var(--surface);color:var(--text);padding:1.25rem;border-radius:8px}.lawpay-dialog.lawpay-inline{width:auto;max-height:none;overflow:visible;background:none;padding:0;border-radius:0}.lawpay-dialog.lawpay-inline.card{background:var(--surface);padding:14px 18px;border-radius:10px}.lawpay-window{width:100%;max-width:560px;max-height:none;overflow:visible}.lawpay-dialog label{display:block;margin:0 0 .9rem}.lawpay-dialog input:not([type=radio]):not([type=checkbox]),.lawpay-dialog select,.lawpay-field{display:block;box-sizing:border-box;width:100%;max-width:100%;height:44px;margin:.3rem 0 0;border:1px solid var(--line);border-radius:6px;background:var(--surface);color:var(--text);font-size:16px}.lawpay-dialog input:not([type=radio]):not([type=checkbox]),.lawpay-dialog select{padding:0 12px}.lawpay-dialog #autopay-cap{display:inline-block;width:8rem;margin:0 .3rem}.lawpay-dialog fieldset{border:0;margin:0 0 1rem;padding:0;min-width:0}.lawpay-dialog legend{padding:0;margin:0 0 .5rem;font-weight:600}.lawpay-field{position:relative;overflow:hidden}.lawpay-field iframe{display:block;width:100%;height:100%;border:0}.lawpay-field.on{outline:2px solid var(--client-header,var(--header));outline-offset:1px}.lawpay-field.wrong{border-color:var(--danger)}.lawpay-note{display:block;margin-top:.3rem;color:var(--danger);font-size:.9rem}.lawpay-note:empty{display:none}.lawpay-row{display:flex;flex-wrap:wrap;gap:0 .9rem}.lawpay-row label{flex:1 1 8rem;min-width:0}.lawpay-row label.wide{flex:3 1 14rem}.lawpay-actions{display:flex;flex-wrap:wrap;gap:.75rem;margin:1rem 0}.lawpay-actions button,button.lawpay-go{min-height:44px;padding:0 1.25rem}button.lawpay-go{background:var(--client-header,var(--header));border-color:var(--client-header,var(--header));color:#fff;font-weight:600}button.lawpay-go:disabled{opacity:.5;cursor:not-allowed}.lawpay-by{color:var(--muted);font-size:.9rem}.lawpay-dialog [role=alert]{color:var(--danger)}.lawpay-dialog p[role=alert]:empty{display:none}`
