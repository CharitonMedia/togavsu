import fs from 'node:fs';
import path from 'node:path';
import assert from 'node:assert/strict';
import {createRequire} from 'node:module';
const require = createRequire(import.meta.url);
const puppeteer = require(process.env.PUPPETEER_CORE);
const plan = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const policy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; media-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'";
const browser = await puppeteer.launch({executablePath: process.env.CHROME, args: ['--no-sandbox', '--disable-dev-shm-usage']});
const errors = [];
const evidence = [];
try {
 const page = await browser.newPage();
 page.setDefaultTimeout(30000);
 await page.setViewport({width: 1440, height: 1000});
 page.on('pageerror', e => errors.push(e.message));
 page.on('console', m => { if (m.type() === 'error') errors.push(m.text()); });
 page.on('requestfailed', r => { if (r.failure()?.errorText !== 'net::ERR_ABORTED') errors.push(r.failure()?.errorText || 'request failed'); });
 let posts = 0;
 page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname.startsWith('/calendar/connected/accounts')) posts++; });
 for (const ck of plan.cookies) await page.setCookie({...ck, url: plan.base});
 fs.mkdirSync(plan.out, {recursive: true});
 async function openConnected() {
  const r = await page.goto(plan.base + '/calendar/connected');
  assert.equal(r.status(), 200);
  assert.equal(r.headers()['content-security-policy'], policy);
  await page.waitForSelector('#accounts');
 }
 async function capture(name) {
  const css = await page.evaluate(() => ({
   font: getComputedStyle(document.body).fontFamily,
   bg: getComputedStyle(document.body).backgroundColor,
   styles: [...document.styleSheets].map(s => s.href),
   text: document.body.innerText.trim().length
  }));
  assert.ok(css.styles.some(s => s && new URL(s).pathname.endsWith('/app.css')));
  assert.ok(css.text > 0 && css.font && !/^Times New Roman/.test(css.font));
  await page.screenshot({path: path.join(plan.out, name + '.png'), fullPage: true});
  assert.deepEqual(errors, []);
  evidence.push({name, css, posts});
 }
 async function submit(selector, text) {
  const postCount = posts;
  const post = page.waitForResponse(r => r.request().method() === 'POST' && new URL(r.url()).pathname.startsWith('/calendar/connected/accounts'));
  const answer = page.waitForResponse(r => r.request().method() === 'GET' && new URL(r.url()).searchParams.has('togavsu_answer'));
  await page.click(selector);
  const saved = await post;
  assert.equal(saved.status(), 204);
  assert.equal(saved.headers()['togavsu-answer'], '1');
  const result = await answer;
  assert.equal(result.status(), 200);
  assert.equal(result.headers()['content-security-policy'], policy);
  await page.waitForFunction(text => document.body.innerText.includes(text) && location.search.includes('togavsu_answer'), {}, text);
  assert.equal(posts, postCount + 1);
  assert.equal(await page.evaluate(() => document.body.innerText.includes('SYNTHETIC-GOOGLE-PRIVATE-KEY')), false);
 }
 await openConnected();
 await capture('calendar-accounts');
 const google = 'form:has(input[name="provider"][value="google"])';
 await page.type(google + ' textarea[name="secret"]', plan.syntheticKey);
 await page.type(google + ' input[name="delegated_admin"]', 'admin@firm.example');
 await submit(google + ' button[type="submit"]', 'Google Calendar is connected');
 await capture('calendar-account-saved');
 await openConnected();
 await submit('form[action$="/delete"]:has(button.danger) button.danger', 'The account is disconnected');
 await capture('calendar-account-removed');
 assert.equal(posts, 2);
 fs.writeFileSync(path.join(plan.out, 'calendar-save-qc.json'), JSON.stringify(evidence, null, 2));
} finally {
 await browser.close();
}
