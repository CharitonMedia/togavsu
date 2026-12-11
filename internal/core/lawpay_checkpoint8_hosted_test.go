package core

import (
	"os/exec"
	"testing"
)

func TestCheckpoint8HostedFieldsAttemptAndErrorLogging(t *testing.T) {
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict'),crypto=require('node:crypto').webcrypto;
(async()=>{for(const staff of [false,true])for(const scenario of ['network','no-response','bad-json','unknown','write-failed','sdk-load','sdk-init','init','config','token','success']){
 const elements={},requests=[];let tokenized=0,approved=0,callback;
 function element(id){return elements[id]={value:'typed',disabled:false,textContent:'',handlers:{},addEventListener(n,f){this.handlers[n]=f;}};}
 const form=element('pay-form');form.elements={csrf:{value:'csrf'}};form.getAttribute=k=>({'data-staff':String(staff),'data-matter':'matter','data-contact':'contact','data-return':'/success'})[k]||'';
 for(const id of ['pay-error','pay-submit','pay-amount','fee-type','fee-amount','billing-name','billing-email','billing-address','billing-postal','exp-month','exp-year'])element(id);
 elements['pay-submit'].disabled=true;elements['fee-type'].value='standard_consultation';
 const document={getElementById:id=>elements[id],createElement:()=>({}),head:{appendChild(s){if(scenario==='sdk-load')s.onerror();else s.onload();}}};
 const window={crypto,location:{href:'/original'},AffiniPay:{HostedFields:{initializeFields(c,cb){if(scenario==='sdk-init')throw Error('synthetic-sensitive-sdk-value');callback=cb;cb({isReady:true});return{async getPaymentToken(){tokenized++;if(scenario==='token')throw Error('synthetic-sensitive-sdk-value');return{id:'token-'+tokenized};}};}}}};
 async function fetch(path,request){requests.push({path,request});let data={};
  if(path.endsWith('/init')){if(scenario==='init')throw Error('init failed');data={processor:'lawpay',session_token:'session'};}
  else if(path.endsWith('/hosted-fields')){if(scenario==='config')throw Error('config failed');data={processor:'lawpay',public_key:'key',hosted_fields_url:'/sdk',fees:{standard_consultation:17500}};}
  else if(path==='/api/v1/operating/pay'||path==='/api/v1/portal/pay'){
   assert.match(request.headers['Idempotency-Key'],/^[a-f0-9-]{36}$/);approved++;
   if(scenario==='network')throw Error('response lost after approval');
   if(scenario==='no-response')return undefined;
   if(scenario==='bad-json')return{ok:true,async json(){throw Error('truncated response');}};
   if(scenario==='unknown')return{ok:false,status:409,async json(){return{code:'payment_outcome_unknown',error:'Payment outcome unknown'};}};
   if(scenario==='write-failed')return{ok:false,status:500,async json(){return{code:'post_charge_write_failed',error:'Card charged. Contact firm with transaction tx'};}};
   data={ok:true,payment_id:'payment',lawpay_transaction_id:'tx',status:'COMPLETED'};
  }
  return{ok:true,async json(){return data;}};
 }
 vm.runInNewContext(process.argv[1],{window,document,fetch});await new Promise(setImmediate);
 await form.handlers.submit({preventDefault(){}});
 const code=scenario==='sdk-load'?'PAY-101':scenario==='sdk-init'?'PAY-104':(['config','init'].includes(scenario)&&!(staff&&scenario==='init'))?'PAY-INIT':'PAY-105';
 if(['network','no-response','bad-json','unknown','write-failed'].includes(scenario)){
  assert.equal(approved,1);assert.equal(tokenized,1);assert.equal(elements['pay-submit'].disabled,true);assert.match(elements['pay-error'].textContent,/contact the firm/i);
  callback({isReady:true});assert.equal(elements['pay-submit'].disabled,true,'SDK callback unlocked charge');
  await form.handlers.submit({preventDefault(){}});assert.equal(approved,1);assert.equal(tokenized,1);assert.equal(window.location.href,'/original');
 }
 if(scenario==='success'||(staff&&scenario==='init')){assert.equal(window.location.href,'/success');assert.equal(approved,1);}
 else{
  assert.ok(!elements['pay-error'].textContent.includes('synthetic-sensitive-sdk-value'),'raw SDK exception exposed');
  const log=requests.find(r=>r.path.endsWith('/client-error'));assert.ok(log,staff+':'+scenario);
  const body=JSON.parse(log.request.body);assert.deepEqual(Object.keys(body).sort(),['error_code','matter_id'],'the report sends only the matter and the code');assert.equal(body.error_code,code);assert.equal(body.matter_id,'matter');assert.equal(log.request.headers['X-CSRF-Token'],'csrf');
 }
}})().catch(e=>{console.error(e);process.exitCode=1;});`
	if out, err := exec.Command("node", "-e", harness, payHostedFields).CombinedOutput(); err != nil {
		t.Fatalf("hosted payment attempts: %v\n%s", err, out)
	}
}
