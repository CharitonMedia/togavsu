import fs from 'node:fs';
import path from 'node:path';
import assert from 'node:assert/strict';
import {createRequire} from 'node:module';
const require = createRequire(import.meta.url);
const puppeteer = require(process.env.PUPPETEER_CORE);
const plan = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const browser = await puppeteer.launch({executablePath: process.env.CHROME, args: ['--no-sandbox', '--disable-dev-shm-usage']});
const errors = [];
try {
  const page = await browser.newPage();
  page.setDefaultTimeout(30000);
  await page.setViewport({width: 1440, height: 1000});
  page.on('pageerror', e => errors.push(e.message));
  page.on('console', m => {
    if (m.type() !== 'error') return;
    const text = m.text();
    // A refused save is HTTP 400; Chrome reports that as a failed resource.
    if (text.includes('status of 400')) return;
    errors.push(text);
  });
  for (const ck of plan.cookies) await page.setCookie({...ck, url: plan.base});
  fs.mkdirSync(plan.out, {recursive: true});

  async function openNew(from) {
    const r = await page.goto(plan.base + from);
    assert.equal(r.status(), 200);
    await page.waitForSelector('form[action="/calendar/events"]');
    const open = await page.$eval('details.new', el => el.open);
    if (!open) await page.click('details.new summary');
  }

  async function fillDraft() {
    await page.$eval('#new-event-title', el => { el.value = ''; });
    await page.type('#new-event-title', plan.title);
    await page.select('#new-event-kind', 'client_meeting');
    await page.$eval('#new-event-starts', (el, v) => { el.value = v; }, plan.starts);
    await page.$eval('#new-event-ends', (el, v) => { el.value = v; }, plan.badEnds);
    await page.select('#event-matter', plan.matter);
    await page.$eval('#new-event-location', el => { el.value = ''; });
    await page.type('#new-event-location', plan.location);
    const attend = await page.$('input[name="attend_me"]');
    if (!(await page.$eval('input[name="attend_me"]', el => el.checked))) await attend.click();
    await page.select('select[name="attendee_user_ids"]', plan.attendee);
    await page.$eval('#new-event-notes', el => { el.value = ''; });
    await page.type('#new-event-notes', plan.notes);
  }

  async function values() {
    return page.evaluate(() => ({
      title: document.querySelector('#new-event-title').value,
      kind: document.querySelector('#new-event-kind').value,
      starts: document.querySelector('#new-event-starts').value,
      ends: document.querySelector('#new-event-ends').value,
      matter: document.querySelector('#event-matter').value,
      location: document.querySelector('#new-event-location').value,
      notes: document.querySelector('#new-event-notes').value.trim(),
      attend: document.querySelector('input[name="attend_me"]').checked,
      attendees: [...document.querySelector('select[name="attendee_user_ids"]').selectedOptions].map(o => o.value),
      zone: document.body.innerText.includes('America/Chicago'),
      error: document.querySelector('[role="alert"]')?.textContent || '',
      focus: document.activeElement && document.activeElement.id,
      form: !!document.querySelector('form[action="/calendar/events"]')
    }));
  }

  for (const from of plan.opens) {
    await openNew(from.path);
    await fillDraft();
    await Promise.all([
      page.waitForNavigation({waitUntil: 'networkidle0'}),
      page.click('form[action="/calendar/events"] button[type="submit"]')
    ]);
    const kept = await values();
    assert.equal(kept.form, true, from.name + ' left the form');
    assert.equal(kept.title, plan.title);
    assert.equal(kept.kind, 'client_meeting');
    assert.equal(kept.starts, plan.starts);
    assert.equal(kept.ends, plan.badEnds);
    assert.equal(kept.matter, plan.matter);
    assert.equal(kept.location, plan.location);
    assert.equal(kept.notes, plan.notes);
    assert.equal(kept.attend, true);
    assert.ok(kept.attendees.includes(plan.attendee), from.name + ' lost attendee');
    assert.equal(kept.zone, true);
    assert.match(kept.error, /Ends must be after Starts/);
    assert.equal(kept.focus, 'new-event-ends');
    await page.screenshot({path: path.join(plan.out, from.name + '-invalid.png'), fullPage: true});

    await page.$eval('#new-event-ends', (el, v) => { el.value = v; }, plan.goodEnds);
    await Promise.all([
      page.waitForNavigation({waitUntil: 'networkidle0'}),
      page.click('form[action="/calendar/events"] button[type="submit"]')
    ]);
    const body = await page.evaluate(() => document.body.innerText);
    assert.match(page.url(), /\/calendar\/events\//);
    assert.match(body, new RegExp(plan.title));
    assert.match(body, /4:00 PM/);
    assert.match(body, /4:30 PM/);
    assert.match(body, /Ada Attorney/);
    assert.match(body, /Sam Staff/);
    await page.screenshot({path: path.join(plan.out, from.name + '-saved.png'), fullPage: true});
    plan.saved = plan.saved || [];
    plan.saved.push({from: from.name, url: page.url()});
  }
  assert.deepEqual(errors, []);
  fs.writeFileSync(path.join(plan.out, 'browser.json'), JSON.stringify({saved: plan.saved, errors}, null, 2));
} finally {
  await browser.close();
}
