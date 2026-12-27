import fs from 'node:fs';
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

  const opened = await page.goto(plan.base + '/calendar?view=week&date=2026-11-18', {waitUntil: 'networkidle0'});
  assert.equal(opened.status(), 200);
  await page.waitForSelector('form[action="/calendar/events"]');
  const open = await page.$eval('details.new', el => el.open);
  if (!open) await page.click('details.new summary');
  await page.waitForSelector('.matter-pick[data-ready] #event-matter');

  await page.evaluate(p => {
    const form = document.querySelector('form[action="/calendar/events"]');
    for (const [name, value] of Object.entries({
      title: p.title, kind: 'client_meeting', starts_at: p.starts, ends_at: p.ends,
      location: p.location, notes: p.notes
    })) {
      form.elements.namedItem(name).value = value;
    }
    const picker = form.elements.namedItem('matter_id');
    if (picker instanceof HTMLSelectElement && !Array.from(picker.options).some(opt => opt.value === p.matter)) {
      picker.add(new Option('Matter ' + p.matter, p.matter));
    }
    picker.value = p.matter;
  }, plan);

  await Promise.all([
    page.waitForNavigation({waitUntil: 'networkidle0'}),
    page.click('form[action="/calendar/events"] button[type="submit"]')
  ]);
  await page.waitForSelector('form[action="/calendar/events"]');
  await page.waitForSelector('.matter-pick[data-ready] #event-matter');
  await page.waitForFunction(() => document.querySelector('[role="alert"]')?.textContent.includes('Choose an available matter or leave Matter blank.'));

  const kept = await page.evaluate(() => {
    const form = document.querySelector('form[action="/calendar/events"]');
    const picker = document.querySelector('#event-matter');
    return {
      form: !!form,
      title: form?.elements.namedItem('title')?.value || '',
      kind: form?.elements.namedItem('kind')?.value || '',
      starts: form?.elements.namedItem('starts_at')?.value || '',
      ends: form?.elements.namedItem('ends_at')?.value || '',
      matter: picker?.value || '',
      location: form?.elements.namedItem('location')?.value || '',
      notes: (form?.elements.namedItem('notes')?.value || '').trim(),
      error: document.querySelector('[role="alert"]')?.textContent.trim() || '',
      tag: picker?.tagName || '',
      invalid: picker?.getAttribute('aria-invalid'),
      describedBy: picker?.getAttribute('aria-describedby'),
      focus: document.activeElement && document.activeElement.id
    };
  });
  assert.equal(kept.form, true, 'left the form');
  assert.equal(kept.title, plan.title);
  assert.equal(kept.kind, 'client_meeting');
  assert.equal(kept.starts, plan.starts);
  assert.equal(kept.ends, plan.ends);
  assert.equal(kept.matter, plan.matter);
  assert.equal(kept.location, plan.location);
  assert.equal(kept.notes, plan.notes);
  assert.equal(kept.error, 'Choose an available matter or leave Matter blank.');
  assert.equal(kept.tag, 'SELECT', 'Matter picker after JS is ' + kept.tag);
  assert.equal(kept.invalid, 'true', 'live Matter select lost aria-invalid');
  assert.equal(kept.focus, 'event-matter', 'live Matter select is not focused');
  assert.deepEqual(errors, []);
} finally {
  await browser.close();
}
