package core

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestPMSHostedFieldsRenderWithoutPrefill(t *testing.T) {
	for _, staff := range []bool{false, true} {
		var buf bytes.Buffer
		if err := payScreen.Execute(&buf, payScreenView{Staff: staff, Public: "synthetic-public", Matter: "synthetic-matter"}); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(buf.Bytes(), []byte("style=")) {
			t.Fatal("inline style blocked by CSP")
		}
		for _, id := range []string{"billing-name", "billing-email", "billing-address", "billing-postal", "exp-month", "exp-year"} {
			re := regexp.MustCompile(`<input[^>]*id="` + id + `"[^>]*>`)
			tag := re.FindString(buf.String())
			if tag == "" || regexp.MustCompile(`\bvalue=`).MatchString(tag) {
				t.Fatalf("missing or prefilled field %s: %s", id, tag)
			}
		}
	}
}

// A declined card lets the client enter another one; an answer that doesn't say nothing was
// charged keeps the form locked.
func TestDeclinedCardCanBeTriedAgain(t *testing.T) {
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
(async()=>{for(const staff of [false,true])for(const status of [422,500,502,409]){
 const elements={};let charges=0,answer=status;
 function element(id){return elements[id]={value:'1',disabled:false,textContent:'',handlers:{},addEventListener(n,f){this.handlers[n]=f;}};}
 const form=element('pay-form');form.elements={csrf:{value:'csrf'}};form.getAttribute=k=>({'data-staff':String(staff),'data-matter':'matter','data-contact':'contact','data-return':'/success'})[k]||'';
 for(const id of ['pay-error','pay-submit','pay-amount','fee-type','fee-amount','billing-name','billing-email','billing-address','billing-postal','exp-month','exp-year'])element(id);
 elements['fee-type'].value='standard_consultation';
 const document={getElementById:id=>elements[id],createElement:()=>({}),head:{appendChild(s){s.onload();}}};
 const window={crypto:require('node:crypto').webcrypto,location:{href:'/original'},AffiniPay:{HostedFields:{initializeFields(c,cb){cb({isReady:true});return{async getPaymentToken(){return{id:'token'};}};}}}};
 async function fetch(path){if(path.endsWith('/pay')){charges++;const ok=answer===200;return{ok,status:answer,async json(){return ok?{ok:true,payment_id:'p',lawpay_transaction_id:'t',status:'COMPLETED',amount_cents:2500}:{error:'The card was declined. No charge was made.'};}};}
  return{ok:true,async text(){return''},async json(){return path.endsWith('/init')?{processor:'lawpay',session_token:'s'}:{processor:'lawpay',public_key:'k',hosted_fields_url:'/sdk',fees:{standard_consultation:17500}};}};}
 vm.runInNewContext(process.argv[1],{window,document,fetch});await new Promise(setImmediate);
 await form.handlers.submit({preventDefault(){}});
 const open=status===422,says=elements['pay-error'].textContent;
 assert.equal(elements['pay-submit'].disabled,!open,String(status));assert.match(says,open?/declined\. No charge was made\. You can try again, or use another card\./:/contact the firm before/);
 answer=200;await form.handlers.submit({preventDefault(){}});
 assert.equal(charges,open?2:1);assert.equal(window.location.href,open?'/success':'/original');if(open)assert.equal(elements['pay-error'].textContent,'Paid $25.00.');
}})().catch(e=>{console.error(e);process.exitCode=1;});`
	if out, err := exec.Command("node", "-e", harness, payHostedFields).CombinedOutput(); err != nil {
		t.Fatalf("a declined card: %v\n%s", err, out)
	}
}

// The deposit page names the invoice the client came from and says where the money waits;
// with cards only it has nothing about bank accounts, and with deposits off it has no form.
func TestDepositPageForAnInvoiceCardsOnlyAndOff(t *testing.T) {
	draw := func(v payScreenView) string {
		t.Helper()
		var buf bytes.Buffer
		if err := payScreen.Execute(&buf, v); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	for _, c := range []struct {
		name      string
		view      payScreenView
		has, lack []string
	}{
		{"deposit", payScreenView{}, []string{">Deposit to trust</h1>", "Bank account (ACH)", `id="pay-bank"`, "held in the firm's trust account and applied to your invoices"}, []string{"Pay invoice"}},
		{"invoice", payScreenView{InvoiceID: "inv-1", Invoice: "2027-0007"}, []string{">Pay invoice 2027-0007</h1>", `data-invoice="inv-1"`, "held in the firm's trust account until it's applied to this invoice", ">Pay invoice</button>"}, []string{"Deposit to trust"}},
		{"cards only", payScreenView{CardOnly: true}, []string{`id="pay-card"`, "Enter your card details."}, []string{"ank account", "ACH", `name="pay_with"`}},
		{"off", payScreenView{Off: billing.DepositsOff}, []string{"The firm isn&#39;t taking payments online right now."}, []string{"<form", "<button"}},
	} {
		out := draw(c.view)
		for _, want := range c.has {
			if !strings.Contains(out, want) {
				t.Errorf("%s: no %q in %s", c.name, want, out)
			}
		}
		for _, not := range c.lack {
			if strings.Contains(out, not) {
				t.Errorf("%s: %q in %s", c.name, not, out)
			}
		}
	}
}
func TestPMSHostedFieldsTokenizesOnlyAfterTypedInput(t *testing.T) {
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
(async()=>{for(const staff of [false,true]){
 const elements={},configs=[],metadata=[],requests=[];
 function element(id,value=''){return elements[id]={value,disabled:false,handlers:{},textContent:'',addEventListener(n,fn){this.handlers[n]=fn;}};}
 const form=element('pay-form');form.elements={csrf:{value:'synthetic-csrf'}};
 form.getAttribute=k=>({'data-staff':String(staff),'data-public-key':'synthetic-public','data-hosted-fields':'/fake-sdk.js','data-matter':'synthetic-matter','data-contact':'synthetic-contact','data-replenishment':'','data-return':'/portal'})[k];
 for(const id of ['pay-error','pay-submit','pay-amount','fee-type','fee-amount','billing-name','billing-email','billing-address','billing-postal','exp-month','exp-year'])element(id);
 elements['fee-type'].value='standard_consultation';
 const document={getElementById:id=>elements[id],createElement:()=>({}),head:{appendChild(s){s.onload();}}};
 const window={crypto:require('node:crypto').webcrypto,location:{href:'/portal/pay'},AffiniPay:{HostedFields:{initializeFields(config,cb){configs.push(config);cb({isReady:true});return{async getPaymentToken(data){metadata.push(data);return{id:'synthetic-token'};}};}}}};
 async function fetch(path,request){requests.push({path,body:request&&JSON.parse(request.body)});return{ok:true,async json(){if(path.endsWith('/init'))return{session_token:'signed-session',amount_cents:100,processor:'lawpay'};if(path.endsWith('/hosted-fields'))return{processor:'lawpay',public_key:'synthetic-public',hosted_fields_url:'/fake-sdk.js',fees:{standard_consultation:17500,emergency_consultation:50000}};return{ok:true,payment_id:'payment',lawpay_transaction_id:'transaction',status:'COMPLETED'};}};}
 vm.runInNewContext(process.argv[1],{window,document,fetch});await new Promise(setImmediate);
 assert.equal(configs.length,1);assert.deepEqual(JSON.parse(JSON.stringify(configs[0])),{publicKey:'synthetic-public',fields:[{selector:'#card-number',input:{type:'credit_card_number'}},{selector:'#card-cvv',input:{type:'cvv'}}]});
 assert.equal(metadata.length,0);for(const id of ['billing-name','billing-email','billing-address','billing-postal','exp-month','exp-year'])assert.equal(elements[id].value,'');
 Object.assign(elements['billing-name'],{value:'Typed Client'});elements['billing-email'].value='typed@example.test';elements['billing-address'].value='Typed Street';elements['billing-postal'].value='12345';elements['exp-month'].value='12';elements['exp-year'].value='2030';elements['pay-amount'].value='12.34';
 await form.handlers.submit({preventDefault(){}});
 assert.deepEqual(JSON.parse(JSON.stringify(metadata)),[{name:'Typed Client',email:'typed@example.test',address1:'Typed Street',postal_code:'12345',exp_month:'12',exp_year:'2030'}]);
 const charge=requests.find(r=>r.path===(staff?'/api/v1/operating/pay':'/api/v1/portal/pay'));assert.ok(charge);
 assert.deepEqual(charge.body,staff?{token_id:'synthetic-token',fee_type:'standard_consultation',matter_id:'synthetic-matter',contact_id:'synthetic-contact'}:{token_id:'synthetic-token',session_token:'signed-session',amount_cents:1234});
}})().catch(e=>{console.error(e);process.exitCode=1;});`
	if out, err := exec.Command("node", "-e", harness, payHostedFields).CombinedOutput(); err != nil {
		t.Fatalf("Hosted Fields: %v\n%s", err, out)
	}
}

type oversizedWebhookBody struct{ read int }

func (b *oversizedWebhookBody) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	b.read += len(p)
	return len(p), nil
}
func (*oversizedWebhookBody) Close() error { return nil }

func TestPMSWebhookBodyCapRefusesOverflow(t *testing.T) {
	// An unlimited stream must stop after the cap plus the overflow-detection byte.
	body := &oversizedWebhookBody{}
	req := httptest.NewRequest(http.MethodPost, "/hooks/lawpay?token=synthetic-hook", nil)
	req.Body = body
	req.Header.Set("Content-Type", "application/json")
	mem := settings.NewMemory()
	if err := mem.Put(context.Background(), "lawpay.webhook_token", "synthetic-hook", time.Now(), domain.SystemUserID); err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(mem, core30NopAudit{})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	(&App{Settings: reg}).lawPayRoutes(mux)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	raw, err := io.ReadAll(res.Result().Body)
	if err != nil || res.Code != http.StatusRequestEntityTooLarge || len(raw) != 0 {
		t.Fatalf("response %d %s %v", res.Code, raw, err)
	}
	if body.read != (1<<20)+1 {
		t.Fatalf("read %d bytes", body.read)
	}
}

func TestCheckpoint7HostedFieldsRequiresConfirmedPayment(t *testing.T) {
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
(async()=>{for(const staff of [true,false])for(const scenario of ['module-at-start','module-at-charge','empty','pending','missing-receipt','confirmed']){
 const elements={},requests=[];let loaded=0,tokenized=0;
 function element(id){return elements[id]={value:'typed',disabled:false,textContent:'',handlers:{},addEventListener(n,f){this.handlers[n]=f;}};}
 const form=element('pay-form');form.elements={csrf:{value:'csrf'}};form.getAttribute=k=>({'data-staff':String(staff),'data-matter':'matter','data-contact':'contact','data-return':'/success'})[k]||'';
 for(const id of ['pay-error','pay-submit','pay-amount','fee-type','fee-amount','billing-name','billing-email','billing-address','billing-postal','exp-month','exp-year'])element(id);
 elements['pay-submit'].disabled=true;elements['fee-type'].value='standard_consultation';elements['pay-amount'].value='12.34';
 const document={getElementById:id=>elements[id],createElement:()=>({}),head:{appendChild(s){loaded++;s.onload();}}};
 const window={crypto:require('node:crypto').webcrypto,location:{href:'/original'},AffiniPay:{HostedFields:{initializeFields(c,cb){cb({isReady:true});return{async getPaymentToken(){tokenized++;return{id:'token'};}};}}}};
 async function fetch(path,request){requests.push(path);let data={};
  if(path.endsWith('/init'))data={processor:scenario==='module-at-start'?'selected-module':'lawpay',session_token:'session'};
  else if(path.endsWith('/hosted-fields'))data={processor:scenario==='module-at-start'?'selected-module':'lawpay',public_key:'key',hosted_fields_url:'/sdk',fees:{standard_consultation:17500}};
  else if(path==='/api/v1/operating/pay'||path==='/api/v1/portal/pay')data=scenario==='module-at-charge'?{processor:'selected-module',amount_cents:17500}:scenario==='empty'?{}:{ok:true,payment_id:scenario==='missing-receipt'?'':'payment',lawpay_transaction_id:'tx',status:scenario==='pending'?'PENDING':'COMPLETED'};
  return{ok:true,async json(){return data;}};
 }
 vm.runInNewContext(process.argv[1],{window,document,fetch});await new Promise(setImmediate);
 if(scenario==='module-at-start'){assert.equal(loaded,0);assert.equal(elements['pay-submit'].disabled,true);}
 await form.handlers.submit({preventDefault(){}});
 if(scenario==='confirmed'){assert.equal(window.location.href,'/success');assert.equal(tokenized,1);}
 else{assert.equal(window.location.href,'/original',scenario);assert.equal(elements['pay-submit'].disabled,true,scenario);assert.match(elements['pay-error'].textContent,scenario.startsWith('module')?/selected payment/:/not confirmed/);}
 if(scenario==='module-at-start')assert.equal(tokenized,0);
}})().catch(e=>{console.error(e);process.exitCode=1;});`
	if out, err := exec.Command("node", "-e", harness, payHostedFields).CombinedOutput(); err != nil {
		t.Fatalf("processor and confirmation guards: %v\n%s", err, out)
	}
}

// TestPayPageHandsAutopayToTheModule: with a processor module that offers autopay, the
// client's pay page loads no LawPay fields, keeps the amount and the autopay box, sends
// the deposit with the box, limit and words to the processor initialization and then
// sends the browser to the module's own page (payment.plans.v1 start_autopay_payment) at
// once. When the module's page doesn't open (a refusal, an answer with no address or an
// address that isn't https), the page stays, says nothing was charged and goes nowhere; it
// never says the module has the payment. With the box unticked the page sends nothing,
// since it has no card fields for a module: it says nothing was charged and how to pay,
// and the form stays usable.
func TestPayPageHandsAutopayToTheModule(t *testing.T) {
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
(async()=>{for(const scenario of ['opened','retry','denied-retry','denied-replay','denied-unavailable','replacement-uncertain','refused','bad-address','no-address','unticked']){const elements={},requests=[];let loaded=0,reportsRead=0;
 function element(id){const label={hidden:false};return elements[id]={id,value:'',checked:false,hidden:false,required:true,disabled:false,textContent:'',handlers:{},label,closest(){return label;},addEventListener(n,f){this.handlers[n]=f;}};}
 const form=element('pay-form');form.elements={csrf:{value:'csrf'}};form.getAttribute=k=>({'data-staff':'false','data-matter':'matter','data-return':'/success'})[k]||'';
 for(const id of ['pay-error','pay-submit','pay-amount','billing-name','billing-email','billing-address','billing-postal','exp-month','exp-year','card-number','card-cvv','pay-card','pay-bank','pay-with','pay-instructions','pay-by','autopay','autopay-on','autopay-cap','autopay-terms'])element(id);
 elements['pay-submit'].disabled=true;elements['autopay'].hidden=true;
 const document={getElementById:id=>elements[id],createElement:()=>({}),head:{appendChild(){loaded++;}}};
 const window={crypto:require('node:crypto').webcrypto,location:{href:'/original'}};
 async function fetch(path,request){requests.push({path,body:request&&request.body?JSON.parse(request.body):null,key:request&&request.headers&&request.headers['Idempotency-Key']});let data={},ok=true;
  if(path.endsWith('/init'))data={processor:'plans-module',contact_id:'contact',trust_account_id:'trust',amount_cents:0,autopay:{offered:true,authorization_text:'Synthetic terms',default_cap_cents:500000}};
  else if(path==='/api/v1/payments/processor-initializations'){
   const attempt=requests.filter(r=>r.path===path).length;
   if(scenario==='opened'||(['retry','denied-retry','denied-replay','denied-unavailable'].includes(scenario)&&attempt===2)||(scenario==='replacement-uncertain'&&attempt===3))data={id:'init',autopay:true,authorization_url:'https://plans.synthetic-processor.test/authorize/one'};
   else if(scenario==='retry'||(scenario==='replacement-uncertain'&&attempt===1))throw new Error('connection lost');
   else if(scenario==='replacement-uncertain'){ok=false;data={code:'module_unavailable',message:'The earlier payment may still be processed.'};}
   else if(scenario==='denied-unavailable'){ok=false;data={code:'module_unavailable',details:{checkout_denied:true},message:'Nothing was charged.'};}
   else if(scenario==='denied-replay'){ok=false;data={code:'checkout_denied',message:'The previous checkout was denied.'};}
   else if(scenario==='bad-address')data={id:'init',autopay:true,authorization_url:'http://plans.synthetic-processor.test/authorize/one'};
   else if(scenario==='no-address')data={id:'init',autopay:true};
   else{ok=false;data={code:'module_refused',details:{checkout_denied:true},message:'The module couldn\'t open its payment page. Nothing was charged.'};}}
  return{ok,async json(){return data;},async text(){if(path.endsWith('/client-error')){assert.equal(elements['pay-submit'].disabled,true,'report must finish before retry');reportsRead++;}return '';}};
 }
 vm.runInNewContext(process.argv[1],{window,document,fetch});await new Promise(setImmediate);
 assert.equal(loaded,0);assert.equal(elements['autopay'].hidden,false);assert.equal(elements['autopay-terms'].textContent,'Synthetic terms');
 assert.equal(elements['autopay-cap'].value,'5000.00');assert.equal(elements['card-number'].label.hidden,true);assert.equal(elements['billing-name'].required,false);assert.equal(elements['pay-card'].hidden,true);assert.equal(elements['pay-bank'].hidden,true);assert.equal(elements['pay-card'].disabled,true);
 assert.equal(elements['pay-submit'].disabled,false);
 elements['pay-amount'].value='100.00';elements['autopay-on'].checked=scenario!=='unticked';
 await form.handlers.submit({preventDefault(){}});
 const sent=requests.filter(r=>r.path==='/api/v1/payments/processor-initializations');
 assert.equal(reportsRead,requests.filter(r=>r.path.endsWith('/client-error')).length,'consume the report response');
 assert.doesNotMatch(elements['pay-error'].textContent,/has your payment/,scenario);
 if(scenario==='unticked'){assert.equal(sent.length,0);assert.equal(window.location.href,'/original');assert.match(elements['pay-error'].textContent,/Nothing was charged.*Tick the autopay box/);assert.equal(elements['pay-submit'].disabled,false,'an unticked box leaves the form usable');continue;}
 assert.equal(sent.length,1,scenario);
 assert.deepEqual(sent[0].body,{processor_module_id:'plans-module',contact_id:'contact',matter_id:'matter',amount_cents:10000,destination:'trust',trust_account_id:'trust',autopay:true,autopay_cap_cents:500000,autopay_authorization_text:'Synthetic terms'});
 assert.ok(!requests.some(r=>r.path==='/api/v1/portal/pay'||r.path==='/api/v1/payments/hosted-fields'));
 if(['retry','denied-retry','denied-replay','denied-unavailable','replacement-uncertain'].includes(scenario)){assert.equal(window.location.href,'/original');assert.equal(elements['pay-submit'].disabled,false);
  await form.handlers.submit({preventDefault(){}});
  if(scenario==='replacement-uncertain'){assert.equal(window.location.href,'/original');await form.handlers.submit({preventDefault(){}});}
  const retried=requests.filter(r=>r.path==='/api/v1/payments/processor-initializations');
  assert.equal(retried.length,scenario==='replacement-uncertain'?3:2);assert.ok(retried[0].key);if(scenario==='retry'||scenario==='replacement-uncertain'){for(const r of retried)assert.equal(r.key,retried[0].key);}else assert.notEqual(retried[1].key,retried[0].key);
  assert.deepEqual(retried[1].body,retried[0].body);assert.equal(window.location.href,'https://plans.synthetic-processor.test/authorize/one');continue;}
 if(scenario==='opened'){assert.equal(window.location.href,'https://plans.synthetic-processor.test/authorize/one');assert.equal(elements['pay-submit'].disabled,true);continue;}
 assert.equal(window.location.href,'/original',scenario);assert.match(elements['pay-error'].textContent,/[Nn]othing was charged/,scenario);
 if(scenario==='refused'){assert.equal(elements['pay-submit'].disabled,false,'a refusal leaves the form usable');assert.ok(requests.some(r=>r.path==='/api/v1/portal/pay/client-error'));}
 else assert.equal(elements['pay-submit'].disabled,true);
}})().catch(e=>{console.error(e);process.exitCode=1;});`
	if out, err := exec.Command("node", "-e", harness, payHostedFields).CombinedOutput(); err != nil {
		t.Fatalf("module autopay on the pay page: %v\n%s", err, out)
	}
}

// TestPayPageTakesABankAccount: on the client's pay page, picking a bank account loads
// LawPay's routing and account number fields, sends the holder details only to LawPay's
// tokenizer, and posts only the token to Togavsu, with the autopay box as ticked.
func TestPayPageTakesABankAccount(t *testing.T) {
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
(async()=>{
 const elements={},configs=[],metadata=[],requests=[];
 function element(id,value=''){return elements[id]={value,disabled:false,hidden:false,checked:false,handlers:{},textContent:'',addEventListener(n,fn){this.handlers[n]=fn;}};}
 const form=element('pay-form');form.elements={csrf:{value:'synthetic-csrf'}};
 form.getAttribute=k=>({'data-staff':'false','data-matter':'synthetic-matter','data-replenishment':'','data-return':'/portal'})[k];
 for(const id of ['pay-error','pay-submit','pay-amount','billing-name','billing-email','billing-address','billing-postal','exp-month','exp-year','pay-with','pay-card','pay-bank','bank-person','bank-given-name','bank-surname','bank-company','bank-business-name','autopay','autopay-on','autopay-cap','autopay-terms'])element(id);
 elements['bank-holder']=element('bank-holder','individual');elements['bank-account-type']=element('bank-account-type','savings');
 const card={value:'card',checked:true,handlers:{},addEventListener(n,f){this.handlers[n]=f;}},bank={value:'bank',checked:false,handlers:{},addEventListener(n,f){this.handlers[n]=f;}};
 form.querySelectorAll=()=>[card,bank];form.querySelector=()=>card.checked?card:bank;
 const document={getElementById:id=>elements[id],createElement:()=>({}),head:{appendChild(s){s.onload();}}};
 const window={crypto:require('node:crypto').webcrypto,location:{href:'/portal/pay'},AffiniPay:{HostedFields:{initializeFields(config,cb){configs.push(config);cb({isReady:true});return{async getPaymentToken(data){metadata.push(data);return{id:config.fields[0].input.type==='routing_number'?'synthetic-bank-token':'synthetic-card-token'};}};}}}};
 async function fetch(path,request){requests.push({path,body:request&&JSON.parse(request.body)});return{ok:true,async json(){if(path.endsWith('/init'))return{session_token:'signed-session',amount_cents:100,processor:'lawpay',autopay:{offered:true,authorization_text:'I agree',default_cap_cents:500000}};if(path.endsWith('/hosted-fields'))return{processor:'lawpay',public_key:'synthetic-public',hosted_fields_url:'/fake-sdk.js'};return{ok:true,payment_id:'payment',lawpay_transaction_id:'transaction',status:'COMPLETED'};}};}
 vm.runInNewContext(process.argv[1],{window,document,fetch});await new Promise(setImmediate);
 assert.equal(configs.length,1);assert.equal(elements['pay-bank'].hidden,true);assert.equal(elements['pay-bank'].disabled,true);
 card.checked=false;bank.checked=true;bank.handlers.change();
 assert.equal(configs.length,2);assert.deepEqual(JSON.parse(JSON.stringify(configs[1])),{publicKey:'synthetic-public',fields:[{selector:'#routing-number',input:{type:'routing_number'}},{selector:'#bank-account-number',input:{type:'bank_account_number'}}]});
 assert.equal(elements['pay-card'].disabled,true);assert.equal(elements['pay-bank'].disabled,false);assert.equal(elements['pay-submit'].disabled,false);
 elements['bank-given-name'].value='Typed';elements['bank-surname'].value='Client';elements['pay-amount'].value='12.34';elements['autopay-on'].checked=true;elements['autopay-cap'].value='500.00';
 await form.handlers.submit({preventDefault(){}});
 assert.deepEqual(JSON.parse(JSON.stringify(metadata)),[{account_holder_type:'individual',account_type:'savings',given_name:'Typed',surname:'Client'}]);
 const charge=requests.find(r=>r.path==='/api/v1/portal/pay');assert.ok(charge);
 assert.deepEqual(charge.body,{token_id:'synthetic-bank-token',session_token:'signed-session',amount_cents:1234,autopay:true,autopay_cap_cents:50000,autopay_authorization_text:'I agree'});
})().catch(e=>{console.error(e);process.exitCode=1;});`
	if out, err := exec.Command("node", "-e", harness, payHostedFields).CombinedOutput(); err != nil {
		t.Fatalf("bank account: %v\n%s", err, out)
	}
}
