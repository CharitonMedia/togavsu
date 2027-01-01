package core

import (
	"os/exec"
	"testing"
)

func TestModuleCardMessageValidation(t *testing.T) {
	const id = "0123456789abcdef"
	const purpose = "standard_consultation"
	good := `{"type":"togavsu:card.collect","request_id":"0123456789abcdef","purpose":"standard_consultation"}`
	for _, tc := range []struct {
		name, body, origin, request, purpose string
		opener, want                         bool
	}{
		{"valid", good, "null", id, purpose, true, true},
		{"wrong origin", good, "https://attacker.test", id, purpose, true, false},
		{"core origin", good, "https://firm.test", id, purpose, true, false},
		{"wrong window", good, "null", id, purpose, false, false},
		{"wrong request", good, "null", "fedcba9876543210", purpose, true, false},
		{"wrong purpose", good, "null", id, "emergency_consultation", true, false},
		{"pro bono flag", `{"type":"togavsu:card.collect","request_id":"0123456789abcdef","purpose":"standard_consultation","is_pro_bono":true}`, "null", id, purpose, true, false},
		{"unknown field", `{"type":"togavsu:card.collect","request_id":"0123456789abcdef","purpose":"standard_consultation","amount":1}`, "null", id, purpose, true, false},
		{"trailing", good + `{}`, "null", id, purpose, true, false},
		{"invalid", `null`, "null", id, purpose, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateCardMessage([]byte(tc.body), tc.origin, tc.request, tc.purpose, tc.opener); got != tc.want {
				t.Fatalf("accepted=%v", got)
			}
		})
	}
}

func TestModuleCardScriptChecksRealMessages(t *testing.T) {
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
(async function(){
 const elements={},sent=[],replies=[],scripts=[];let listener,configs=0,tokenized=0;
 const port={postMessage(d){replies.push(d);},close(){}};
 for(const id of ['card-form','card-submit','card-error','card-cancel','name','email','address','postal','month','year'])elements[id]={value:'Typed '+id,handlers:{},addEventListener(type,fn){this.handlers[type]=fn;}};
 elements['card-form'].dataset={request:'0123456789abcdef',purpose:'standard_consultation',public:'public-key',hosted:'https://sdk.test/sdk.js'};
 const opener={postMessage(d,origin){sent.push({d,origin});}},window={opener,addEventListener(type,fn){listener=fn;},close(){},AffiniPay:{HostedFields:{initializeFields(config,callback){configs++;assert.equal(config.publicKey,'public-key');callback({isReady:true});return{async getPaymentToken(){tokenized++;return{id:'single-use',secret:'never-return'};}};}}}};
 const document={getElementById:id=>elements[id],createElement:()=>({}),head:{appendChild(script){scripts.push(script);script.onload();}}};
 vm.runInNewContext(process.argv[1],{window,document});
 const d={type:'togavsu:card.collect',request_id:'0123456789abcdef',purpose:'standard_consultation'};
 for(const e of [{source:opener,origin:'https://firm.test',data:d},{source:{},origin:'null',data:d},{source:opener,origin:'null',data:{...d,request_id:'different'}},{source:opener,origin:'null',data:{...d,amount:1}},{source:opener,origin:'null',data:{...d,is_pro_bono:true}}])listener(e);
 assert.equal(configs,0);assert.equal(scripts.length,0);
 listener({source:opener,origin:'null',data:d,ports:[port]});assert.equal(configs,1);assert.equal(tokenized,0);
 listener({source:opener,origin:'null',data:d,ports:[port]});assert.equal(configs,1);
 const said={type:'togavsu:card.fill',request_id:'0123456789abcdef',name:'Avery Sample',email:'avery@example.test',address:'100 Sample Street',postal:'65000'};
 elements.email.value='';elements.address.value='';
 for(const bad of [{...said,request_id:'different'},{...said,month:'12'},{...said,type:'togavsu:card.collect'},null,[said]])port.onmessage({data:bad});
 assert.equal(elements.email.value,'');
 port.onmessage({data:{...said,address:'x'.repeat(201)}});
 assert.equal(elements.email.value,'avery@example.test');assert.equal(elements.address.value,'');assert.equal(elements.name.value,'Typed name');assert.equal(elements.month.value,'Typed month');
 elements.address.value='Typed address';
 await elements['card-form'].handlers.submit({preventDefault(){}});
 assert.equal(tokenized,1);
 assert.deepEqual(JSON.parse(JSON.stringify(replies[0])),{type:'togavsu:card.token',request_id:'0123456789abcdef',token_id:'single-use'});
 assert.equal(sent.length,1);
 await elements['card-form'].handlers.submit({preventDefault(){}});assert.equal(tokenized,1);
})().catch(e=>{console.error(e);process.exitCode=1;});`
	if out, err := exec.Command("node", "-e", harness, moduleCardJS).CombinedOutput(); err != nil {
		t.Fatalf("script: %v\n%s", err, out)
	}
}
