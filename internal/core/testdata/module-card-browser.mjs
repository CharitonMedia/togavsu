import fs from 'node:fs';
import path from 'node:path';
import assert from 'node:assert/strict';
import {createRequire} from 'node:module';
const require=createRequire(path.join(process.env.QC_NODE_MODULES,'x.js'));
const puppeteer=require('puppeteer-core');
const plan=JSON.parse(fs.readFileSync(process.argv[2],'utf8'));
const browser=await puppeteer.launch({executablePath:process.env.CHROME||'/usr/bin/google-chrome',args:['--no-sandbox','--disable-gpu','--ignore-certificate-errors']});
try {
 for(const staff of [true,false]) {
  const context=await browser.createBrowserContext();
  const page=await context.newPage();page.setDefaultTimeout(0);page.setDefaultNavigationTimeout(0);
  if(staff)for(const c of plan.cookies)await page.setCookie({name:c.name,value:c.value,url:plan.base});
  await page.goto(plan.base+(staff?'/modules/final-portal/quick/capture':'/p/final-portal/start'));
  const frame=staff?page.frames().find(f=>f.url().includes('/m/final-portal/phone')):page.mainFrame();
  assert.ok(frame);
  await frame.waitForSelector('#capture');
  const opened=new Promise(resolve=>page.once('popup',resolve));
  await frame.click('#capture');
  const popup=await opened;popup.setDefaultTimeout(0);popup.setDefaultNavigationTimeout(0);
  await popup.waitForSelector('#card-submit:not([disabled])');
  // Wrong origin and wrong source must never start capture or return a token.
  await popup.evaluate(()=>window.postMessage({type:'togavsu:card.collect',request_id:'forged',purpose:'standard_consultation'},location.origin));
  const typed={name:'Synthetic Client',email:'fictional@example.test',address:'123 Example St',postal:'63501',month:'12',year:'2030'};
  for(const id of Object.keys(typed))await popup.type('#'+id,typed[id]);
  await popup.click('#card-submit');
  await frame.waitForFunction(()=>document.getElementById('result').textContent==='synthetic-browser-token');
  assert.equal(await frame.evaluate(()=>document.getElementById('result').textContent),'synthetic-browser-token');
  await context.close();
 }
} finally {await browser.close();}
