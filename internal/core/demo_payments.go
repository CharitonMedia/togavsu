package core

import (
	"bytes"
	"html/template"
	"io"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
)

var demoPayScreen = template.Must(template.New("demo-pay").Parse(`{{template "form" .}}<p><a href="{{.Return}}">Close</a></p>{{define "form"}}<p><strong>Demo: no card is charged</strong>. Use made-up card details only.</p>
<form id="demo-pay-form" data-staff="{{.Staff}}" data-matter="{{.Matter}}" data-contact="{{.Contact}}" data-replenishment="{{.Replenishment}}" data-return="{{.Return}}">
<input type="hidden" name="csrf" value="{{.CSRF}}">
{{if .Staff}}<label>Consultation <select id="demo-fee"><option value="standard_consultation">Standard</option><option value="emergency_consultation">Emergency</option></select></label><p id="demo-fee-amount"></p>{{else}}<label>Deposit amount (USD) <input id="demo-amount" inputmode="decimal" required></label>{{end}}
<label>Demo card number <input placeholder="Made-up number" autocomplete="off" required></label>
<label>Demo expiry <input placeholder="MM/YY" autocomplete="off" required></label>
<label>Demo CVV <input placeholder="Made-up code" autocomplete="off" required></label>
<p>These fields stay in your browser. The demo records a fictional payment.</p>
<p id="demo-pay-result" role="status"></p><button type="submit" id="demo-pay-submit" disabled>Record demo payment</button></form>{{end}}`))

func (a *App) renderDemoPaymentScreen(w http.ResponseWriter, r *http.Request, p domain.Principal, staff bool) {
	v := payScreenView{CSRF: csrfOf(r), Matter: r.URL.Query().Get("matter_id"), Contact: r.URL.Query().Get("contact_id"), Replenishment: r.URL.Query().Get("replenishment_request_id"), Return: payReturn(r.URL.Query().Get("return_to")), Staff: staff}
	if staff {
		v.Return = "/billing/payments"
	}
	var body bytes.Buffer
	tpl := demoPayScreen.Execute
	if staff {
		// Staff see the demo form in the payment panel, the Close link below the panels.
		tpl = func(w io.Writer, v any) error { return demoPayScreen.ExecuteTemplate(w, "form", v) }
	}
	if err := tpl(&body, v); err != nil {
		writeErr(w, err)
		return
	}
	page := frame.Page{Title: "Demo payment", Area: "billing", Body: template.HTML(body.String()), Scripts: []string{"/portal/pay/hostedfields.js"}}
	if staff {
		var err error
		if page.Body, err = a.staffPayBody(r, p, page.Body, `<p><a href="`+template.HTMLEscapeString(v.Return)+`">Close</a></p>`); err != nil {
			writeErr(w, err)
			return
		}
		frame.Write(w, r, page)
	} else {
		page.RestoreNotice = true
		frame.Bare(w, page)
	}
}

const demoPaymentJS = `(function(){
 var form=document.getElementById('demo-pay-form');if(!form)return;
 var staff=form.dataset.staff==='true',session='',button=document.getElementById('demo-pay-submit'),out=document.getElementById('demo-pay-result');
 async function post(path,body){var r=await fetch(path,{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':form.elements.csrf.value,'Idempotency-Key':crypto.randomUUID()},body:JSON.stringify(body)});var v=await r.json();if(!r.ok)throw new Error(v.message||v.error||'Demo payment failed');return v;}
 async function start(){
  if(staff){var r=await fetch('/api/v1/payments/hosted-fields');var config=await r.json();if(!r.ok)throw new Error(config.message||'Demo payment unavailable');var fee=document.getElementById('demo-fee');function show(){document.getElementById('demo-fee-amount').textContent='$'+(config.fees[fee.value]/100).toFixed(2);}fee.addEventListener('change',show);show();}
  else{var init=await post('/api/v1/portal/pay/init',{purpose:'trust_deposit',matter_id:form.dataset.matter,replenishment_request_id:form.dataset.replenishment});session=init.session_token;if(init.amount_cents)document.getElementById('demo-amount').value=(init.amount_cents/100).toFixed(2);}
  button.disabled=false;
 }
 form.addEventListener('submit',async function(e){e.preventDefault();button.disabled=true;
  try{var body=staff?{token_id:'demo-card',fee_type:document.getElementById('demo-fee').value,matter_id:form.dataset.matter,contact_id:form.dataset.contact}:{token_id:'demo-card',session_token:session,amount_cents:Math.round(Number(document.getElementById('demo-amount').value)*100)};
   var result=await post(staff?'/api/v1/operating/pay':'/api/v1/portal/pay',body);
   if(!result.ok||!result.payment_id)throw new Error('Demo payment was not recorded');
   out.textContent='Demo payment recorded: '+result.lawpay_transaction_id+'. No card was charged.';
  }catch(err){out.textContent=err.message;}
 });start().catch(function(err){out.textContent=err.message;});
})();`
