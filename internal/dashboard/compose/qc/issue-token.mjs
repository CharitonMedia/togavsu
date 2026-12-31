// The Issue a token form in a real browser, on Agents and API and on My profile.
//
//   node issue-token.mjs plan.json
//
// plan.json comes from TestTokenFormInBrowser: {base, cookies, out, admin, accountant,
// adminScopes, accountantScopes}, the last four being two users' ids and how many scopes
// each one's token can hold. Screenshots go to out when it is set. Exit 1 on any failed
// step.
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";

const require = createRequire(process.env.QC_NODE_MODULES ? path.join(process.env.QC_NODE_MODULES, "x.js") : import.meta.url);
const puppeteer = require("puppeteer-core");

const plan = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
const base = new URL(plan.base);
const browser = await puppeteer.launch({
  executablePath: process.env.CHROME || "/usr/bin/google-chrome",
  args: ["--no-sandbox", "--disable-gpu", "--font-render-hinting=none"],
});
let failed = false;
function check(ok, what) {
  console.log((ok ? "ok   " : "FAIL ") + what);
  if (!ok) failed = true;
}

try {
  const page = await browser.newPage();
  await page.setViewport({ width: 1280, height: 900 });
  page.on("pageerror", (e) => check(false, "page error: " + e.message));
  page.on("console", (m) => { if (m.type() === "error" && !/status of 422/.test(m.text())) check(false, "console error: " + m.text()); });
  await page.setCookie(...plan.cookies.map((c) => ({ name: c.name, value: c.value, domain: base.hostname, path: "/", httpOnly: true })));

  // state is what the user sees, by layout, and what the form would send.
  const state = (form) => page.evaluate((form) => {
    const f = document.querySelector(form);
    const boxes = Array.from(f.querySelectorAll('input[name="scopes"]'));
    return {
      seen: boxes.filter((b) => b.checkVisibility()).length,
      sent: new FormData(f).getAll("scopes").length,
      count: f.querySelector("[data-tick-count]").textContent,
      name: f.querySelector('[name="name"]').value,
      owner: (f.querySelector('[name="owner_user_id"]') || {}).value,
      focus: document.activeElement && document.activeElement.textContent.trim(),
      error: (f.querySelector(".error") || {}).textContent || "",
    };
  }, form);
  const is = async (form, seen, sent, when) => {
    const s = await state(form);
    check(s.seen === seen && s.sent === sent && s.count === `${sent} of ${seen} selected`, `${when}: ${seen} scopes show, ${sent} are sent and counted (${s.seen}, ${s.sent}, ${s.count})`);
    return s;
  };
  const shot = async (form, name) => {
    if (!plan.out) return;
    await (await page.$(form)).screenshot({ path: path.join(plan.out, name + ".png") });
  };
  // press tabs from the element at from to the button reading label, then presses key.
  const press = async (from, label, key) => {
    await page.focus(from);
    for (let i = 0; i < 6; i++) {
      await page.keyboard.press("Tab");
      if ((await page.evaluate(() => document.activeElement.textContent.trim())) === label) {
        const ring = await page.evaluate(() => { const c = getComputedStyle(document.activeElement); return c.outlineStyle !== "none" || c.boxShadow !== "none"; });
        check(ring, label + " shows it has the keyboard");
        await page.keyboard.press(key);
        return;
      }
    }
    check(false, "Tab reaches " + label);
  };
  const fits = (when) => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth).then((ok) => check(ok, when + ": nothing runs off the side"));

  const form = "#issue-token";
  await page.goto(plan.base + "/admin?tab=agents_api", { waitUntil: "networkidle0", timeout: 30000 });
  const first = await is(form, plan.adminScopes, 0, "opened");
  check(first.owner === plan.admin, "opened: the signed-in admin is picked");
  await press("#tk-owner", "Select all", "Enter");
  await is(form, plan.adminScopes, plan.adminScopes, "Select all by keyboard");
  await shot(form, "issue-token-all");
  await page.click(`${form} input[value="trust:withdraw"]`);
  await is(form, plan.adminScopes, plan.adminScopes - 1, "one box cleared");
  await press("#tk-owner", "Clear all", "Space");
  await is(form, plan.adminScopes, 0, "Clear all by keyboard");
  await page.focus(`${form} input[value="audit:read"]`);
  await page.keyboard.press("Space");
  await is(form, plan.adminScopes, 1, "one box ticked by keyboard");

  // Another user: only their scopes, and a hidden tick isn't sent.
  await page.select("#tk-owner", plan.accountant);
  await is(form, plan.accountantScopes, 0, "accountant picked");
  await page.click(`${form} [data-tick-all]`);
  await is(form, plan.accountantScopes, plan.accountantScopes, "accountant, Select all");
  await page.click(`${form} [data-tick-none]`);

  // Refused: nothing is lost, and the keyboard is where the problem is.
  await page.type("#tk-name", "Everything agent");
  await page.click(`${form} button[type="submit"]`);
  await page.waitForSelector(`${form} .error`, { timeout: 30000 });
  await page.waitForSelector(`${form} [data-tick-all]:not([hidden])`, { timeout: 30000 }); // the page's script has run
  const s = await is(form, plan.accountantScopes, 0, "refused");
  check(s.name === "Everything agent" && s.owner === plan.accountant && /at least one scope/.test(s.error), `refused: the name and user are kept and the form says why (${s.name}, ${s.error})`);
  check(s.focus === "Select all", `refused: the keyboard is on Select all (${s.focus})`);
  check(await page.$eval(form + " .error", (el) => { const r = el.getBoundingClientRect(); return r.top >= 0 && r.bottom <= window.innerHeight; }), "refused: the reason is on screen");
  await shot(form, "issue-token-refused");

  // Phone width, then a token with everything. Changing to a phone reloads the page.
  await page.setViewport({ width: 390, height: 844, isMobile: true, hasTouch: true });
  await page.goto(plan.base + "/admin?tab=agents_api", { waitUntil: "networkidle0", timeout: 30000 });
  await fits("phone");
  await page.type("#tk-name", "Everything agent");
  await page.select("#tk-owner", plan.admin);
  await page.tap(`${form} [data-tick-all]`);
  await is(form, plan.adminScopes, plan.adminScopes, "phone, Select all");
  await shot(form, "issue-token-phone");
  await page.tap(`${form} button[type="submit"]`);
  await page.waitForSelector("#token-secret", { timeout: 30000 });
  check((await page.$eval("#token-secret", (el) => el.textContent)).length > 20, "the token with everything ticked is issued");
  await fits("phone, issued");

  const own = 'form[action="/me/api-tokens"]';
  await page.goto(plan.base + "/me/profile", { waitUntil: "networkidle0", timeout: 30000 });
  await is(own, plan.adminScopes, 0, "My profile");
  await page.$eval(`${own} [data-tick-all]`, (el) => el.scrollIntoView({ block: "center" }));
  await page.click(`${own} [data-tick-all]`);
  await is(own, plan.adminScopes, plan.adminScopes, "My profile, Select all");
  await fits("My profile on a phone");
  await shot(own, "issue-token-profile-phone");
} catch (e) {
  check(false, String(e));
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
