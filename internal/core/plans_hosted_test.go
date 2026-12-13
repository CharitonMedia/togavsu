package core

import (
	"os/exec"
	"testing"
)

// A plan form the restore check keeps on the page can be sent again: the button comes
// back, the same token goes with a plain retry, and a changed field, in the form or in
// LawPay's frames, gets a new token.
func TestPlanHostedFieldsRetryAfterTheRestoreCheckKeepsThePage(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
(async()=>{
 const elements={};let tokenized=0,submits=0,state;
 function element(id){return elements[id]={id,value:'typed',disabled:false,hidden:false,textContent:'',handlers:{},addEventListener(n,f){(this.handlers[n]=this.handlers[n]||[]).push(f);}};}
 const form=element('plan-form');
 form.elements={token_id:{value:''}};
 form.getAttribute=k=>({'data-hosted-fields':'/sdk','data-public-key':'key'})[k]||'';
 form.querySelector=()=>({value:'card'});form.querySelectorAll=()=>[];
 form.requestSubmit=()=>{submits++;}; // the restore check holds the save and keeps the page
 for(const id of ['plan-error','plan-submit','plan-card','plan-bank','bank-person','bank-given-name','bank-surname','bank-company','bank-business-name','bank-holder','bank-account-type','billing-name','billing-email','billing-address','billing-postal','exp-month','exp-year'])element(id);
 elements['bank-holder'].value='individual';
 const document={getElementById:id=>elements[id],createElement:()=>({}),head:{appendChild(s){s.onload();}}};
 const window={AffiniPay:{HostedFields:{initializeFields(c,cb){state=cb;cb({isReady:true});return{async getPaymentToken(){tokenized++;return{id:'token-'+tokenized};}};}}}};
 vm.runInNewContext(process.argv[1],{window,document});
 const button=elements['plan-submit'];
 async function press(){let held=false;for(const f of form.handlers.submit)await f({preventDefault(){held=true;}});return held;}
 assert.equal(button.disabled,false,'ready to pay');
 assert.equal(await press(),true,'the first press tokenizes');
 assert.equal(tokenized,1);assert.equal(submits,1);assert.equal(form.elements.token_id.value,'token-1');
 assert.equal(button.disabled,false,'the payer can press again after the check keeps the page');
 assert.equal(await press(),false,'a retry goes with the same token');
 assert.equal(tokenized,1);
 for(const f of form.handlers.input)f({target:elements['billing-name']});
 assert.equal(form.elements.token_id.value,'','a changed field drops the token');
 await press();
 assert.equal(tokenized,2);assert.equal(submits,2);assert.equal(form.elements.token_id.value,'token-2');
 state({isReady:true}); // the payer typed another card number in LawPay's frame
 assert.equal(form.elements.token_id.value,'','a changed card number drops the token');
 await press();
 assert.equal(tokenized,3);
})().catch(e=>{console.error(e);process.exitCode=1;});`
	if out, err := exec.Command("node", "-e", harness, planHostedFields).CombinedOutput(); err != nil {
		t.Fatalf("plan form retry: %v\n%s", err, out)
	}
}
