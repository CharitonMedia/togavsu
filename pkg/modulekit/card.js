(function(){
'use strict';
window.TogavsuCard={collect:function(options){
 // Call directly from a click handler so the browser permits the popup.
 var origin=new URL(options.coreOrigin).origin;
 // getRandomValues also works in opaque origins where randomUUID may be absent.
 var entropy=new Uint8Array(16);crypto.getRandomValues(entropy);
 var id=Array.from(entropy,function(n){return n.toString(16).padStart(2,'0');}).join(''),popup,port,started=false;
 var purpose=options.purpose,settled=false;
 if(!['standard_consultation','emergency_consultation'].includes(purpose))return Promise.reject(new Error('Choose a consultation fee.'));
 var url=new URL('/payments/card/'+encodeURIComponent(options.module),origin);
 url.searchParams.set('request_id',id);url.searchParams.set('purpose',purpose);
 if(options.step)url.searchParams.set('step',options.step);else url.searchParams.set('context',options.context||'');
 return new Promise(function(resolve,reject){
  function cleanup(){settled=true;window.removeEventListener('message',receive);if(port)port.close();}
  function acknowledge(){port.postMessage({type:'togavsu:card.received',request_id:id});}
  function receiveToken(e){
   var d=e.data;
   if(!d||typeof d!=='object'||Array.isArray(d)||d.request_id!==id)return;
   var keys=Object.keys(d).sort().join(',');
   if(d.type==='togavsu:card.cancel'&&keys==='request_id,type'){acknowledge();cleanup();reject(new Error('Card entry cancelled.'));return;}
   if(d.type==='togavsu:card.token'&&keys==='request_id,token_id,type'&&typeof d.token_id==='string'&&d.token_id){acknowledge();cleanup();resolve({token_id:d.token_id});}
  }
  function receive(e){
   var d=e.data;
   if(started||e.source!==popup||e.origin!==origin||!d||typeof d!=='object'||Array.isArray(d)||d.request_id!==id||d.type!=='togavsu:card.ready'||Object.keys(d).sort().join(',')!=='request_id,type')return;
   started=true;
   var channel=new MessageChannel();port=channel.port1;port.onmessage=receiveToken;
   popup.postMessage({type:'togavsu:card.collect',request_id:id,purpose:purpose},origin,[channel.port2]);
   // What the person already typed, so they don't type it again. An older card window ignores it.
   if(options.fill){var said={type:'togavsu:card.fill',request_id:id};['name','email','address','postal'].forEach(function(key){said[key]=String(options.fill[key]||'').slice(0,200);});port.postMessage(said);}
  }
  window.addEventListener('message',receive);
  popup=window.open(url.href,'_blank','popup,width=600,height=800');
  if(!popup){cleanup();reject(new Error('Allow the card window to open, then try again.'));return;}
  function checkClosed(){if(settled)return;if(popup.closed){cleanup();reject(new Error('Card window closed.'));return;}window.requestAnimationFrame(checkClosed);}
  window.requestAnimationFrame(checkClosed);
 });
}};
})();
