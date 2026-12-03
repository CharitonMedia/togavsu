package core

import (
	"os/exec"
	"testing"
)

// Execute the actual browser loader against provider/DOM fakes. The submit boundary
// must contain only a token and core identifiers, for both card and ACH.
func TestLawPayHostedFieldsSubmitOnlyToken(t *testing.T) {
	const harness = `
const vm=require('node:vm'), assert=require('node:assert/strict');
const source=process.argv[1];
(async()=>{for(const method of ['card','bank']){
 const elements={}, configurations=[], metadata=[], posts=[];
 function element(id,value=''){return elements[id]={id,value,hidden:false,handlers:{},addEventListener(name,fn){this.handlers[name]=fn;}};}
 const form=element('pay-form');form.action='/portal/pay/submit';
 form.elements={csrf:{value:'placeholder-csrf'},intent_id:{value:'placeholder-intent'},return_to:{value:'/portal'}};
 form.getAttribute=name=>name==='data-public-key'?'placeholder-public':'/fake-hosted-fields.js';
 for(const [id,value]of Object.entries({'pay-error':'','payment-method':method,'card-fields':'','bank-fields':'','exp-month':'12','exp-year':'2030','billing-address':'Synthetic street','billing-postal':'12345','bank-holder':'individual','bank-type':'checking','bank-given':'Synthetic','bank-surname':'Payer','bank-business':''}))element(id,value);
 const document={getElementById:id=>elements[id],head:{appendChild(script){script.onload();}},body:{appendChild(){}},createElement(type){if(type==='form')return{children:[],appendChild(input){this.children.push(input);},submit(){posts.push(this.children);}};return{};}};
 const window={AffiniPay:{HostedFields:{initializeFields(config){configurations.push(config);return{getPaymentToken(data){metadata.push(data);return Promise.resolve({id:'placeholder-token'});}};}}}};
 vm.runInNewContext(source,{document,window});
 form.handlers.submit({preventDefault(){}});await new Promise(resolve=>setImmediate(resolve));
 assert.deepEqual(JSON.parse(JSON.stringify(configurations.map(c=>c.fields.map(f=>f.input.type)))),[['credit_card_number','cvv'],['bank_account_number','routing_number']]);
 assert.equal(posts.length,1);assert.deepEqual(posts[0].map(x=>x.name),['csrf','intent_id','return_to','token']);
 assert.equal(posts[0][3].value,'placeholder-token');
 if(method==='card')assert.equal(metadata[0].exp_year,'2030');else assert.equal(metadata[0].account_holder_type,'individual');
}})().catch(error=>{console.error(error);process.exitCode=1;});`
	if _, err := exec.LookPath("node"); err != nil {
		t.Fatal("node is required to verify hosted-field security")
	}
	if output, err := exec.Command("node", "-e", harness, payHostedFields).CombinedOutput(); err != nil {
		t.Fatalf("hosted fields: %v\n%s", err, output)
	}
}
