package core

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"testing"
	"time"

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
