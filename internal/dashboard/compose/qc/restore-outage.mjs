// Restore outage in a real browser: a staff member types into their profile, Togavsu
// stops answering, and the save is pressed. The page must keep what was typed and show
// the box, and must recover when Togavsu answers again.
//
//   node restore-outage.mjs plan.json
//
// plan.json comes from TestRestoreOutageInBrowser: {base, cookies, phone, phone2}. base
// is a proxy whose /__qc/mode?to=up|down|save switches it between passing requests on,
// answering every request as Caddy does while the core is down, and answering only
// saves that way. Exit 1 on any failed step.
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
const pageErrors = [];
let failed = false;
function check(ok, what) {
  console.log((ok ? "ok   " : "FAIL ") + what);
  if (!ok) failed = true;
}
async function mode(to) {
  const r = await fetch(plan.base + "/__qc/mode?to=" + to);
  if (r.status !== 204) throw new Error("proxy mode " + to + ": " + r.status);
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const visible = (page, sel) => page.$eval(sel, (el) => !el.hasAttribute("hidden")).catch(() => false);

try {
  const ctx = await browser.createBrowserContext();
  const page = await ctx.newPage();
  page.on("pageerror", (e) => pageErrors.push(e.message));
  await page.setViewport({ width: 1366, height: 900 });
  await page.setCookie(...plan.cookies.map((c) => ({ name: c.name, value: c.value, domain: base.hostname, path: "/", httpOnly: true })));
  const profile = plan.base + "/me/profile";

  // 1. Togavsu stops answering before the save: the check before the submit finds it.
  await mode("up");
  await page.goto(profile, { waitUntil: "networkidle0", timeout: 30000 });
  await page.click("#pf-phone", { clickCount: 3 });
  await page.keyboard.type(plan.phone);
  await mode("down");
  await page.click("form[action='/me/profile'] button[type=submit]");
  await page.waitForSelector("#restore-overlay", { timeout: 10000 });
  await sleep(500);
  check(page.url() === profile, "the page stays put when the save is pressed during an outage (" + page.url() + ")");
  check((await page.$eval("#pf-phone", (el) => el.value)) === plan.phone, "the typed phone survives the blocked save");
  check(await visible(page, "#restore-overlay .restore-blocked"), "the box says the save didn't go");
  await mode("up");
  await page.waitForFunction(() => !document.getElementById("restore-overlay"), { timeout: 45000 });
  check(true, "the box goes away when Togavsu answers again");
  check((await page.$eval("#pf-phone", (el) => el.value)) === plan.phone, "the typed phone is still there after the box goes");
  await Promise.all([
    page.waitForNavigation({ waitUntil: "networkidle0", timeout: 30000 }),
    page.click("form[action='/me/profile'] button[type=submit]"),
  ]);
  check((await page.$eval("#pf-phone", (el) => el.value)) === plan.phone, "pressing Save again saves the phone");

  // 2. Togavsu stops between the check and the save: the save itself gets the
  // maintenance answer, so the page can't tell whether it saved.
  await page.click("#pf-phone", { clickCount: 3 });
  await page.keyboard.type(plan.phone2);
  await mode("save");
  await page.click("form[action='/me/profile'] button[type=submit]");
  await page.waitForSelector("#restore-overlay", { timeout: 10000 });
  await sleep(500);
  check(page.url() === profile, "the page stays put when the save itself gets no answer (" + page.url() + ")");
  check((await page.$eval("#pf-phone", (el) => el.value)) === plan.phone2, "the typed phone survives a save that got no answer");
  check(await visible(page, "#restore-overlay .restore-blocked"), "the box says to check before sending it again");
  await mode("up");
  await page.waitForSelector("#restore-overlay .restore-actions button", { timeout: 45000 });
  check(true, "the box says Togavsu is back");
  const buttons = await page.$$("#restore-overlay .restore-actions button");
  await buttons[buttons.length - 1].click(); // Close
  await page.waitForFunction(() => !document.getElementById("restore-overlay"), { timeout: 5000 });
  check((await page.$eval("#pf-phone", (el) => el.value)) === plan.phone2, "the typed phone is still there after Close");
  await Promise.all([
    page.waitForNavigation({ waitUntil: "networkidle0", timeout: 30000 }),
    page.click("form[action='/me/profile'] button[type=submit]"),
  ]);
  check((await page.$eval("#pf-phone", (el) => el.value)) === plan.phone2, "pressing Save again saves the second phone");
  await ctx.close();
} catch (e) {
  check(false, "step failed: " + e.message);
} finally {
  await browser.close();
}
check(pageErrors.length === 0, "no page errors" + (pageErrors.length ? ": " + pageErrors.join("; ") : ""));
process.exit(failed ? 1 : 0);
