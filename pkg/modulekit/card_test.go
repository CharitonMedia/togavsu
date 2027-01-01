package modulekit_test

import (
	"os/exec"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func TestCardHelperOriginSourceAndPort(t *testing.T) {
	const exchange = `const vm=require('node:vm'),assert=require('node:assert/strict');
(async function(){
 const channels=[],sent=[];let receive,url,removed=0;
 const popup={closed:false,postMessage(d,origin,ports){sent.push({d,origin,ports});}};
 class MessageChannel{constructor(){this.port1={postMessage(d){sent.push({ack:d});},close(){}};this.port2={};channels.push(this);}}
 const window={addEventListener(type,fn){receive=fn;},removeEventListener(){removed++;},requestAnimationFrame(){},open(value){url=new URL(value);return popup;}};
 const webcrypto=require('node:crypto').webcrypto;
 // Opaque module frames may expose getRandomValues without randomUUID.
 const crypto={getRandomValues:array=>webcrypto.getRandomValues(array)};
 vm.runInNewContext(process.argv[1],{window,URL,crypto,MessageChannel});
 const result=window.TogavsuCard.collect({coreOrigin:'https://firm.test',module:'intake',context:'context',purpose:'standard_consultation'});
 const id=url.searchParams.get('request_id');assert.match(id,/^[A-Za-z0-9_-]{16,128}$/);
 const d={type:'togavsu:card.ready',request_id:id};
 for(const e of [{source:popup,origin:'null',data:d},{source:{},origin:'https://firm.test',data:d},{source:popup,origin:'https://firm.test',data:{...d,extra:1}}])receive(e);
 assert.equal(channels.length,0);
 receive({source:popup,origin:'https://firm.test',data:d});assert.equal(channels.length,1);
 assert.equal(sent[0].origin,'https://firm.test');assert.equal(sent[0].ports[0],channels[0].port2);
 assert.deepEqual(JSON.parse(JSON.stringify(sent[0].d)),{type:'togavsu:card.collect',request_id:id,purpose:'standard_consultation'});
 let settled=false;result.then(()=>settled=true);
 receive({source:popup,origin:'https://firm.test',data:{type:'togavsu:card.token',request_id:id,token_id:'forged-window-token'}});
 channels[0].port1.onmessage({data:{type:'togavsu:card.token',request_id:'other',token_id:'forged-port-token'}});
 await Promise.resolve();assert.equal(settled,false);
 channels[0].port1.onmessage({data:{type:'togavsu:card.token',request_id:id,token_id:'single-use'}});
 assert.deepEqual(JSON.parse(JSON.stringify(await result)),{token_id:'single-use'});assert.equal(removed,1);
 assert.deepEqual(JSON.parse(JSON.stringify(sent[1].ack)),{type:'togavsu:card.received',request_id:id});
 // What the person already typed goes over the port once the window is ready, and nothing else does.
 window.TogavsuCard.collect({coreOrigin:'https://firm.test',module:'intake',context:'context',purpose:'standard_consultation',fill:{name:'Avery Sample',email:'avery@example.test',postal:65000,month:'12'}});
 receive({source:popup,origin:'https://firm.test',data:{type:'togavsu:card.ready',request_id:url.searchParams.get('request_id')}});
 assert.deepEqual(JSON.parse(JSON.stringify(sent[3].ack)),{type:'togavsu:card.fill',request_id:url.searchParams.get('request_id'),name:'Avery Sample',email:'avery@example.test',address:'',postal:'65000'});
})().catch(e=>{console.error(e);process.exitCode=1;});`
	if out, err := exec.Command("node", "-e", exchange, string(modulekit.CardCaptureJS)).CombinedOutput(); err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
}
