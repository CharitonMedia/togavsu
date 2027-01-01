package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

var cardRequestID = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

type cardCollectMessage struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	Purpose   string `json:"purpose"`
}

// validateCardMessage also defines the browser bridge's accepted message shape.
func validateCardMessage(raw []byte, origin, requestID, purpose string, fromOpener bool) bool {
	var message cardCollectMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&message) != nil || dec.Decode(new(any)) != io.EOF {
		return false
	}
	return fromOpener && origin == "null" && message.Type == "togavsu:card.collect" && cardRequestID.MatchString(message.RequestID) && message.RequestID == requestID && message.Purpose == purpose && (purpose == "standard_consultation" || purpose == "emergency_consultation")
}
func (a *App) moduleCardRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /payments/card/{module_id}", a.moduleCardPage)
	m.HandleFunc("GET /payments/card.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte(moduleCardJS))
	})
	m.HandleFunc("GET /payments/module-card.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write(modulekit.CardCaptureJS)
	})
}
func moduleCardError(w http.ResponseWriter, err error) {
	code := status(err)
	detail := message(err)
	var payment *billing.PaymentError
	if errors.As(err, &payment) {
		code = payment.HTTPStatus
		detail = payment.Message
	}
	var body bytes.Buffer
	_ = template.Must(template.New("error").Parse(`<p role="alert">{{.}}</p><button id="card-cancel" type="button">Close</button>`)).Execute(&body, detail)
	frame.Bare(w, frame.Page{Title: "Card entry", Status: code, Body: template.HTML(body.String()), Scripts: []string{"/payments/card.js"}})
}
func (a *App) moduleCardPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	if a.ext == nil || a.ext.Modules == nil {
		http.NotFound(w, r)
		return
	}
	svc := a.ext.Modules
	id := r.PathValue("module_id")
	q := r.URL.Query()
	in, err := svc.Installed(r.Context(), id)
	if err != nil || !in.Enabled || !in.Approved["payments:read"] || !in.Approved["payments:write"] {
		moduleCardError(w, domain.Forbidden("This module can't take card payments. Ask the firm to approve payments for it in Admin > Modules."))
		return
	}
	if step := q.Get("step"); step != "" {
		claims, err := modules.VerifyStepToken(svc.PublicStepKey(), step, time.Now())
		if err != nil || claims.ModuleID != id || !in.Approved["public_pages:serve"] || !in.Manifest.AllowsPublicOperation("getPaymentHostedFields") || !in.Manifest.AllowsPublicOperation("chargeOperatingFee") {
			moduleCardError(w, domain.Forbidden("This page expired. Close this window and start again."))
			return
		}
	} else {
		claims, err := svc.VerifyContext(r.Context(), q.Get("context"))
		if err != nil || claims.Module != id || claims.Provider != "" {
			moduleCardError(w, domain.Forbidden("This page expired. Close this window and start again."))
			return
		}
		p := domain.Principal{UserID: claims.UserID, Roles: claims.Roles}
		if !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleStaff) && !p.HasRole(domain.RoleAttorney) {
			moduleCardError(w, domain.Forbidden("Only staff can take a card here."))
			return
		}
	}
	purpose := q.Get("purpose")
	requestID := q.Get("request_id")
	msg, _ := json.Marshal(cardCollectMessage{Type: "togavsu:card.collect", RequestID: requestID, Purpose: purpose})
	if !validateCardMessage(msg, "null", requestID, purpose, true) {
		moduleCardError(w, domain.Invalid("purpose", "Something went wrong starting this payment. Close this window and start again."))
		return
	}
	amount, err := a.Billing.OperatingFee(r.Context(), purpose)
	if err != nil {
		moduleCardError(w, err)
		return
	}
	processor, err := a.Billing.PaymentProcessor(r.Context())
	if err != nil || processor != "lawpay" {
		moduleCardError(w, domain.Conflict("Use the selected payment processor module."))
		return
	}
	if demo.Enabled {
		moduleCardError(w, domain.Forbidden("Card details are not collected in the public demo."))
		return
	}
	public, _ := a.Settings.Get(r.Context(), "lawpay.public_key")
	hosted := a.hostedFieldsScript(r.Context())
	u, err := url.Parse(hosted)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(u.Host, "* ;'\"\\\r\n\t") || public == "" {
		moduleCardError(w, domain.Conflict("Set up LawPay in Admin > Payments."))
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; "+hostedFieldsPolicy(u)+"; style-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	var body bytes.Buffer
	_ = moduleCardScreen.Execute(&body, moduleCardView{Request: requestID, Purpose: purpose, Public: public, Hosted: hosted, Fee: "$" + amount.String(), Client: q.Get("step") != ""})
	frame.Bare(w, frame.Page{Title: "Consultation card", Body: template.HTML(body.String()), Scripts: []string{"/payments/card.js"}})
}

// moduleCardView is the card window's page. Client is a person paying on a public page; their
// browser may offer the card it has saved for them, which staff taking a card don't want.
type moduleCardView struct {
	Request, Purpose, Public, Hosted, Fee string
	Client                                bool
}

var moduleCardScreen = template.Must(template.New("module-card").Parse(`<link rel="stylesheet" href="/ui/appearance.css"><link rel="stylesheet" href="/portal/pay/hostedfields.css"><form class="lawpay-dialog lawpay-window" id="card-form" data-request="{{.Request}}" data-purpose="{{.Purpose}}" data-public="{{.Public}}" data-hosted="{{.Hosted}}"><p>Consultation fee: {{.Fee}}. The intake page will confirm the payment.</p><label>Name on card <input id="name" required autocomplete="{{if .Client}}cc-name{{else}}off{{end}}"></label><label>Email <input id="email" type="email" required autocomplete="{{if .Client}}email{{else}}off{{end}}"></label><div class="lawpay-row"><label class="wide">Billing address <input id="address" required autocomplete="{{if .Client}}billing address-line1{{else}}off{{end}}"></label><label>Billing ZIP <input id="postal" required autocomplete="{{if .Client}}billing postal-code{{else}}off{{end}}"></label></div><label>Card number <div id="number" class="lawpay-field"></div></label><div class="lawpay-row"><label>Expiration month <input id="month" required inputmode="numeric" ` + monthRule + ` autocomplete="{{if .Client}}cc-exp-month{{else}}off{{end}}"></label><label>Expiration year <input id="year" required inputmode="numeric" ` + yearRule + ` autocomplete="{{if .Client}}cc-exp-year{{else}}off{{end}}"></label><label>CVV <div id="cvv" class="lawpay-field"></div></label></div><p id="card-error" role="alert"></p><p class="lawpay-actions"><button id="card-submit" class="lawpay-go" disabled>Use this card</button><button id="card-cancel" type="button">Cancel</button></p><p class="lawpay-by">LawPay takes your card. Its number never reaches our servers.</p></form>`))

const moduleCardJS = cardBoxesJS + `(function(){
'use strict';
var form=document.getElementById('card-form'),opener=window.opener;
if(!form){var close=document.getElementById('card-cancel');if(close)close.addEventListener('click',function(){window.close();});return;}
var button=document.getElementById('card-submit'),error=document.getElementById('card-error');
if(!opener){error.textContent='Close this window and open it again from the intake page.';return;}
var id=form.dataset.request,purpose=form.dataset.purpose,boxes,port,busy=false,started=false,done=false;
function send(value){opener.postMessage(value,'*');}
function draw(){button.disabled=!boxes||busy||done;}
function finish(value){if(done)return;done=true;draw();if(port){port.postMessage(value);
  // The page that opened this window closes it. One that moved on or timed out never will.
  if(window.setTimeout)window.setTimeout(function(){lawPayBoxes.working(button);error.textContent='The intake page didn\'t answer. Close this window and start again there.';},10000);
 }else{window.close();}}
// What the person already typed on the page that opened this window. They can change any of it.
function fill(d){if(done||!d||typeof d!=='object'||Array.isArray(d)||d.type!=='togavsu:card.fill'||d.request_id!==id||Object.keys(d).sort().join(',')!=='address,email,name,postal,request_id,type')return;
 ['name','email','address','postal'].forEach(function(key){var box=document.getElementById(key);if(typeof d[key]==='string'&&d[key].length<=200&&!box.value)box.value=d[key];});}
window.addEventListener('message',function(e){
 var d=e.data;
 if(e.source!==opener||e.origin!=='null'||!e.ports||e.ports.length!==1||!d||typeof d!=='object'||Array.isArray(d)||Object.keys(d).sort().join(',')!=='purpose,request_id,type'||d.type!=='togavsu:card.collect'||d.request_id!==id||d.purpose!==purpose||!(/^[A-Za-z0-9_-]{16,128}$/).test(d.request_id)||!['standard_consultation','emergency_consultation'].includes(d.purpose)||started)return;
 started=true;port=e.ports[0];port.onmessage=function(e){var reply=e.data;fill(reply);if(done&&reply&&reply.type==='togavsu:card.received'&&reply.request_id===id&&Object.keys(reply).sort().join(',')==='request_id,type'){port.close();window.close();}};
 var script=document.createElement('script');script.src=form.dataset.hosted;
 script.onload=function(){try{boxes=lawPayBoxes.open(window.AffiniPay.HostedFields,form.dataset.public,[{id:'number',type:'credit_card_number'},{id:'cvv',type:'cvv'}],draw);draw();}catch(err){error.textContent='The card boxes could not open. Close this window and try again.';}};
 script.onerror=function(){error.textContent='Card fields could not load. Close this window and try again.';};document.head.appendChild(script);
});
// A press also checks LawPay's boxes when one of the page's own stops the form.
button.addEventListener('click',function(){if(boxes&&!busy&&!done)boxes.press();});
form.addEventListener('submit',async function(e){e.preventDefault();if(!boxes||busy||done)return;error.textContent='';if(!boxes.press())return;busy=true;draw();lawPayBoxes.working(button,'Checking the card…');
 function value(id){return document.getElementById(id).value;}
 try{var token=await boxes.fields.getPaymentToken({name:value('name'),email:value('email'),address1:value('address'),postal_code:value('postal'),exp_month:value('month'),exp_year:lawPayBoxes.year(value('year'))});
 if(!token||typeof token.id!=='string'||!token.id)throw new Error('no token');
 finish({type:'togavsu:card.token',request_id:id,token_id:token.id});
 }catch(err){error.textContent=lawPayBoxes.refusal(err);}finally{busy=false;if(!done)lawPayBoxes.working(button);draw();}
});
document.getElementById('card-cancel').addEventListener('click',function(){finish({type:'togavsu:card.cancel',request_id:id});});
send({type:'togavsu:card.ready',request_id:id});
})();`
