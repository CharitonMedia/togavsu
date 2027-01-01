package core

import "context"

// LawPay's first script only hears keys and pastes in its boxes, so a card the browser fills
// in looks entered but never counts. hostedFieldsCurrent hears those too.
const (
	hostedFieldsFirst   = "https://cdn.affinipay.com/hostedfields/1.5.3/fieldGen_1.5.3.js"
	hostedFieldsCurrent = "https://cdn.affinipay.com/hostedfields/1.5.6/fieldGen_1.5.6.js"
)

// hostedFieldsScript is the address of LawPay's script for this firm.
func (a *App) hostedFieldsScript(ctx context.Context) string {
	script, _ := a.Settings.Get(ctx, "lawpay.hosted_fields_url")
	return currentHostedFields(script)
}

// currentHostedFields reads the first script's address as the current one: it was the
// default, and a firm that saved its payment settings saved it too. Any other address is
// the firm's own and stays.
func currentHostedFields(script string) string {
	if script == hostedFieldsFirst {
		return hostedFieldsCurrent
	}
	return script
}

// cardBoxesJS is what every page with LawPay's boxes shares: it opens them, styles the text
// inside like the page's own boxes, says in words what is missing under each box, and turns
// a refusal by LawPay into words. Numbers stay in LawPay's frames; this sees only whether a
// box is right and how many digits it holds.
const cardBoxesJS = `var lawPayBoxes=(function(){
'use strict';
function words(f,card){
 var four=card==='amex';
 if(f.type==='cvv'){
  if(!f.length)return four?'Enter the 4 digits on the front of the card.':'Enter the 3 digits on the back of the card.';
  if(!f.error)return '';
  if(/unknown card/i.test(f.error))return 'Check the card number first.';
  return four?'This card has 4 digits, on the front.':'This card has 3 digits, on the back.';
 }
 if(!f.error)return '';
 if(f.type==='credit_card_number')return f.length?'This card number isn\'t right. Check it against the card.':'Enter the card number.';
 if(f.type==='routing_number')return f.length?'A routing number has 9 digits.':'Enter the routing number.';
 if(f.type==='bank_account_number')return f.length?'A bank account number has 4 to 17 digits.':'Enter the bank account number.';
 return 'Check this box.';
}
function note(box,text){
 if(!box||!box.parentNode||!box.classList)return;
 var p=document.getElementById(box.id+'-note');
 if(!p){p=document.createElement('span');p.id=box.id+'-note';p.className='lawpay-note';p.setAttribute('role','alert');box.parentNode.insertBefore(p,box.nextSibling);}
 if(p.textContent!==text)p.textContent=text;
 box.classList.toggle('wrong',text!=='');
}
// The text inside LawPay's frames follows the page's own boxes, in the firm's light or dark look.
function look(box){
 if(!box||!window.getComputedStyle)return null;
 var s=window.getComputedStyle(box);
 return {position:'absolute',top:'0',left:'0',width:'100%',height:'100%',margin:'0','box-sizing':'border-box',padding:'0 12px','font-size':'16px','font-family':'system-ui, -apple-system, "Segoe UI", sans-serif',color:s.color,'background-color':'transparent','color-scheme':'light dark'};
}
return {
 open:function(api,key,wanted,changed){
  var state=null,left={},entered={},pressed=false,fields;
  function box(f){return f.selector?document.getElementById(f.selector.slice(1)):null;}
  function wrong(){var list=(state&&state.fields)||[],card='';list.forEach(function(f){if(f.card)card=f.card;});
   return list.map(function(f){return{field:f,text:words(f,card)};});}
  function show(){wrong().forEach(function(w){var f=w.field,el=box(f);
   if(f.focus)entered[f.selector]=true;else if(entered[f.selector])left[f.selector]=true;
   if(el&&el.classList)el.classList.toggle('on',!!f.focus);
   note(el,pressed||(left[f.selector]&&!f.focus)?w.text:'');});}
  fields=api.initializeFields({publicKey:key,fields:wanted.map(function(w){var input={type:w.type},css=look(document.getElementById(w.id));if(css)input.css=css;return{selector:'#'+w.id,input:input};})},function(s){state=s;show();changed();});
  return {fields:fields,
   // press checks every box at once, as the person pays, and says what each still needs.
   press:function(){if(fields&&fields.getState)state=fields.getState()||state;pressed=true;show();
    var bad=wrong().filter(function(w){return w.text!=='';});
    if(bad.length){var el=box(bad[0].field);if(el&&el.scrollIntoView)el.scrollIntoView({block:'center'});return false;}
    return !!state&&state.isReady===true;}};
 },
 year:function(v){v=String(v).trim();return (/^\d\d$/).test(v)?'20'+v:v;},
 // refusal says why LawPay gave no token. Nothing is charged before there is one. Only
 // LawPay's own short answer is repeated, and never one with digits that could be a number.
 refusal:function(err){
  var all=[err&&err.message].concat((err&&err.messages)||[]).join(' ');
  if(/timeout|timed out/i.test(all))return 'LawPay didn\'t answer, so nothing was charged. Check your connection and try again.';
  var said='';((err&&err.messages)||[]).forEach(function(m){var at=String(m).indexOf('{');if(at<0||said)return;try{var v=JSON.parse(String(m).slice(at)),first=(v.messages||v.errors||[])[0]||{};said=first.message||first.detail||first.title||'';}catch(e){}});
  said=typeof said==='string'&&said.length<200&&!(/\d{4}/).test(said)?said.trim().replace(/[.\s]+$/,''):'';
  return 'LawPay didn\'t accept this, so nothing was charged. '+(said?'It said: '+said+'. ':'')+'Check every box, or pay another way.';
 },
 // working shows that a press is being handled, and puts the button's words back after.
 working:function(button,text){
  if(text){button.lawPayWords=button.textContent;button.textContent=text;}
  else if(button.lawPayWords!==undefined){button.textContent=button.lawPayWords;button.lawPayWords=undefined;}
 }
};
})();
`
