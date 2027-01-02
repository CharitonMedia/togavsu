import fs from 'node:fs';
import path from 'node:path';
import assert from 'node:assert/strict';
import {createRequire} from 'node:module';
const require = createRequire(import.meta.url);
const {chromium} = require(process.env.TOGAVSU_SETUP_PLAYWRIGHT);
const {base, input, width, out} = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const browser = await chromium.launch({
  executablePath: process.env.CHROME || undefined,
  headless: true,
  args: ['--no-sandbox', '--disable-gpu'],
});
const errors = [], warnings = [], failedAssets = [], evidence = [];
let posts = 0, expectedRejection = false;
try {
  const page = await browser.newPage({viewport: {width, height: 900}, isMobile: width === 390, hasTouch: width === 390});
  page.setDefaultTimeout(30000);
  page.on('pageerror', error => errors.push(error.message));
  page.on('console', msg => {
    if (msg.type() === 'warning') warnings.push(msg.text());
    if (msg.type() === 'error') {
      // Chromium may log the deliberately rejected document navigation.
      if (!(expectedRejection && /Failed to load resource.*400/.test(msg.text()))) errors.push(msg.text());
    }
  });
  page.on('request', req => {
    if (req.method() === 'POST' && new URL(req.url()).pathname === '/setup') posts++;
  });
  page.on('response', res => {
    if (new URL(res.url()).origin === base && ['stylesheet','script','font','image'].includes(res.request().resourceType()) && res.status() >= 400) {
      failedAssets.push({path: new URL(res.url()).pathname, status: res.status()});
    }
  });
  page.on('requestfailed', req => {
    if (new URL(req.url()).origin === base && ['stylesheet','script','font','image'].includes(req.resourceType())) failedAssets.push({path: new URL(req.url()).pathname, error: req.failure()?.errorText});
  });
  fs.mkdirSync(out, {recursive: true});
  const field = name => page.locator('input[name="' + name + '"]');
  const button = name => page.getByRole('button', {name, exact: true});
  const capture = async label => {
    const metrics = await page.evaluate(() => {
      const b = getComputedStyle(document.body);
      const sheets = [...document.styleSheets];
      return {path: location.pathname, title: document.title, bodyBg: b.backgroundColor, bodyFont: b.fontFamily, styleSheets: sheets.length,
        sheetsWithRules: sheets.filter(s => {try {return s.cssRules.length > 0;} catch {return true;}}).length,
        mainDisplay: getComputedStyle(document.querySelector('main')).display, textLength: document.body.innerText.trim().length,
        horizontalOverflow: document.documentElement.scrollWidth > window.innerWidth,
        practiceCSS: sheets.some(s => s.href?.endsWith('/practice/static/practice.css'))};
    });
    assert.equal(metrics.path, '/setup');
    assert.match(metrics.title, /Set up Togavsu/);
    assert.ok(metrics.sheetsWithRules > 0 && metrics.practiceCSS && metrics.textLength > 0);
    assert.equal(metrics.horizontalOverflow, false);
    assert.doesNotMatch(metrics.bodyFont, /^Times New Roman/);
    assert.deepEqual(errors, []);
    assert.deepEqual(failedAssets, []);
    const screenshot = path.join(out, 'setup-' + width + '-' + label + '.png');
    await page.screenshot({path: screenshot, fullPage: true, mask: [field('setup_code'), field('password'), field('backup_passphrase')]});
    evidence.push({label, width, metrics, errors: [...errors], warnings: [...warnings], failedAssets: [...failedAssets], screenshot});
  };
  const response = await page.goto(base + '/setup');
  assert.equal(response.status(), 200);
  for (const name of ['setup_code', 'firm_name', 'admin_name', 'admin_email']) await field(name).fill(input[name]);
  // The page doesn't ask for the time zone; it takes the browser's.
  assert.equal(await field('time_zone').inputValue(), await page.evaluate(() => Intl.DateTimeFormat().resolvedOptions().timeZone));
  await field('password').pressSequentially('short11char');
  await field('backup_passphrase').fill(input.backup_passphrase);
  for (const [name, label] of [['password','password'], ['backup_passphrase','backup passphrase']]) {
    assert.equal(await field(name).getAttribute('type'), 'password');
    const before = await field(name).inputValue();
    await button('Show ' + label).click();
    assert.equal(await field(name).getAttribute('type'), 'text');
    assert.equal(await field(name).inputValue(), before);
    await button('Hide ' + label).click();
    assert.equal(await field(name).getAttribute('type'), 'password');
    assert.equal(await field(name).inputValue(), before);
    assert.equal(posts, 0);
  }
  await capture('initial');
  assert.equal(await field('password').evaluate(el => el.validity.tooShort), true);
  await button('Continue').click();
  assert.equal(posts, 0);
  assert.equal(await field('setup_code').inputValue(), input.setup_code);
  // Also test the authoritative server-side validation, even for clients that
  // do not enforce the native minimum length.
  await page.locator('form[action="/setup"]').evaluate(form => { form.noValidate = true; });
  expectedRejection = true;
  const rejected = page.waitForResponse(r => r.request().method() === 'POST' && new URL(r.url()).pathname === '/setup');
  await button('Continue').click();
  const rejection = await rejected;
  assert.equal(rejection.status(), 400);
  assert.equal(rejection.headers()['cache-control'], 'no-store');
  assert.equal(rejection.headers()['referrer-policy'], 'no-referrer');
  await page.getByText('Your setup code is still valid.', {exact: false}).waitFor();
  await capture('retry');
  expectedRejection = false;
  assert.equal(await field('setup_code').inputValue(), input.setup_code);
  assert.equal(await field('password').inputValue(), '');
  assert.equal(await field('backup_passphrase').inputValue(), '');
  // The address no longer holds the code. Opening the page again, which is what a phone
  // does with a tab it dropped, must bring it back.
  for (const again of [() => page.goto(base + '/setup'), () => page.reload()]) {
    await again();
    assert.equal(await field('setup_code').inputValue(), input.setup_code);
    assert.equal(await field('password').inputValue(), '');
  }
  for (const name of ['firm_name', 'admin_name', 'admin_email']) await field(name).fill(input[name]);
  await field('setup_code').fill('');
  await field('setup_code').fill(input.setup_code);
  await field('password').fill(input.password);
  await field('backup_passphrase').fill(input.backup_passphrase);
  const finished = page.waitForResponse(r => r.request().method() === 'POST' && new URL(r.url()).pathname === '/setup');
  await button('Continue').click();
  assert.equal((await finished).status(), 303);
  // Setup signs the new admin in and goes on to the page for the rest of the firm.
  await page.waitForURL(base + '/admin/setup');
  await page.getByRole('heading', {name: "Let's set up your firm.", exact: false}).waitFor();
  assert.equal(await page.evaluate(() => sessionStorage.length), 0);
  assert.equal(posts, 2);
  assert.deepEqual(errors, []);
  assert.deepEqual(failedAssets, []);
  fs.writeFileSync(path.join(out, 'setup-' + width + '.json'), JSON.stringify(evidence, null, 2));
  console.log('PASS: setup retry and both visibility controls at ' + width + 'px');
} finally {
  await browser.close();
}
