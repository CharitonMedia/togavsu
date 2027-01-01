package core

import (
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

// LawPay's script compiles text to code when it starts and calls LawPay's API for the token,
// and its frames come taller than a text box. A page without any of these shows an empty
// card box nobody can type in.
func TestHostedFieldsPageLetsLawPayDrawItsBoxes(t *testing.T) {
	u, err := url.Parse("https://cdn.example.test/hostedfields/fields.js")
	if err != nil {
		t.Fatal(err)
	}
	policy := hostedFieldsPolicy(u)
	for _, want := range []string{"script-src 'self' 'unsafe-eval' https://cdn.example.test;", "frame-src 'self' https://cdn.example.test;", "connect-src 'self' https://api.affinipay.com"} {
		if !strings.Contains(policy+";", want) {
			t.Errorf("%q is missing from %q", want, policy)
		}
	}
	if !strings.Contains(payStyles, ".lawpay-field iframe{display:block;width:100%;height:100%") {
		t.Error("LawPay's boxes don't fit ours")
	}
}

// A person who can't pay is told why, next to the box: each of LawPay's own states has words,
// a press with a box still wrong asks for no token, and a refusal is shown, never silent.
func TestCardWindowSaysWhatIsWrong(t *testing.T) {
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
(async()=>{
 const elements={},replies=[];let listener,state,changed,outcome=async()=>({id:'token'}),asked=[];
 function element(id){const kinds=new Set();return elements[id]={id,value:'Typed '+id,textContent:'',handlers:{},addEventListener(n,f){this.handlers[n]=f;},classList:{toggle(k,on){on?kinds.add(k):kinds.delete(k);},has:k=>kinds.has(k)},parentNode:{insertBefore(p){elements[p.id]=p;}},scrollIntoView(){}};}
 for(const id of ['card-form','card-submit','card-error','card-cancel','name','email','address','postal','month','year','number','cvv'])element(id);
 elements['card-submit'].textContent='Use this card';elements.year.value='30';
 elements['card-form'].dataset={request:'0123456789abcdef',purpose:'standard_consultation',public:'key',hosted:'https://sdk.test/sdk.js'};
 const field=(type,more)=>({selector:type==='cvv'?'#cvv':'#number',type,error:'',length:0,focus:false,...more});
 state={isReady:false,fields:[field('credit_card_number',{error:'Input field is empty'}),field('cvv')]};
 const opener={postMessage(){}},window={opener,addEventListener(n,f){listener=f;},close(){},AffiniPay:{HostedFields:{initializeFields(c,cb){changed=cb;return{getState:()=>state,async getPaymentToken(x){asked.push(x);return outcome();}};}}}};
 const document={getElementById:id=>elements[id]||null,createElement:()=>({setAttribute(){},textContent:''}),head:{appendChild(s){s.onload();}}};
 vm.runInNewContext(process.argv[1],{window,document});
 listener({source:opener,origin:'null',data:{type:'togavsu:card.collect',request_id:'0123456789abcdef',purpose:'standard_consultation'},ports:[{postMessage(d){replies.push(d);},close(){}}]});
 const button=elements['card-submit'],said=id=>(elements[id+'-note']||{textContent:''}).textContent,press=()=>elements['card-form'].handlers.submit({preventDefault(){}});
 assert.equal(button.disabled,false,'the button works once the boxes are open');
 assert.equal(said('number'),'','nothing is wrong before anyone has tried');
 await press();
 assert.equal(asked.length,0,'no token is asked for while a box is wrong');
 assert.match(said('number'),/Enter the card number/);assert.match(said('cvv'),/3 digits on the back/);assert.ok(elements.number.classList.has('wrong'));
 state={isReady:false,fields:[field('credit_card_number',{error:'Invalid credit card number',length:9,card:'visa'}),field('cvv',{length:3})]};changed(state);
 assert.match(said('number'),/isn't right/);assert.equal(said('cvv'),'');
 state={isReady:false,fields:[field('credit_card_number',{length:15,card:'amex'}),field('cvv',{error:'CVV length error, expected length: 4, actual length: 3 ',length:3})]};changed(state);
 assert.equal(said('number'),'');assert.match(said('cvv'),/is the 4 digits on the front/);
 await press();assert.equal(asked.length,0);
 state={isReady:true,fields:[field('credit_card_number',{length:16,card:'visa'}),field('cvv',{length:3})]};changed(state);
 outcome=async()=>{assert.equal(button.disabled,true);assert.match(button.textContent,/Checking the card/);throw Object.assign(Error('invalid response status code'),{messages:['code: 422','response: {"messages":[{"code":"card_expired","message":"bad 4242424242424242"}]}']});};
 await press();
 assert.equal(asked[0].exp_year,'2030','a two-digit year is the year on the card');
 assert.match(elements['card-error'].textContent,/didn't accept this, so nothing was charged\. The card has expired\./);
 assert.equal(button.disabled,false);assert.equal(button.textContent,'Use this card');
 outcome=async()=>{throw Object.assign(Error('invalid response status code'),{messages:['response: {"messages":[{"code":"4242424242424242","message":"Avery Typed 4242"}]}']});};
 await press();assert.match(elements['card-error'].textContent,/so nothing was charged\. Check each box/);assert.ok(!/4242|Avery/.test(elements['card-error'].textContent),'LawPay\'s own words are not repeated');
 outcome=async()=>{throw Error('tokenization timeout');};
 await press();assert.match(elements['card-error'].textContent,/didn't answer, so nothing was charged/);
 outcome=async()=>({id:'token'});await press();assert.equal(replies.length,1);assert.equal(button.disabled,true);
})().catch(e=>{console.error(e);process.exitCode=1;});`
	if out, err := exec.Command("node", "-e", harness, moduleCardJS).CombinedOutput(); err != nil {
		t.Fatalf("card window: %v\n%s", err, out)
	}
}

// The first script never hears a card the browser fills in. A firm that saved its address
// with the payment settings gets the current one; an address of the firm's own stays.
func TestSavedFirstHostedFieldsScriptReadsAsCurrent(t *testing.T) {
	for saved, want := range map[string]string{
		hostedFieldsFirst:                    hostedFieldsCurrent,
		hostedFieldsCurrent:                  hostedFieldsCurrent,
		"https://cdn.example.test/fields.js": "https://cdn.example.test/fields.js",
	} {
		if got := currentHostedFields(saved); got != want {
			t.Errorf("%s reads as %s", saved, got)
		}
	}
	for _, d := range settings.Definitions() {
		if d.Key == "lawpay.hosted_fields_url" && d.Default != hostedFieldsCurrent {
			t.Errorf("the default is %q", d.Default)
		}
	}
}
