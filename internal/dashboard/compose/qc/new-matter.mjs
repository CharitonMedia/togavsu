// New matter in a real browser: choosing another practice area swaps the custom fields.
// The chosen area's fields show and are sent; the other area's are hidden, and don't stop
// the save though they're required and blank.
//
//   node new-matter.mjs plan.json
//
// plan.json comes from TestNewMatterFieldsInBrowser: {base, cookies, first, second, both},
// where first and second are {area, field} of two practice areas and both is a field of
// the two. Exit 1 on any failed step.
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
const sel = (field) => `[name="cf_${field}"]`;

try {
  const page = await browser.newPage();
  page.on("pageerror", (e) => check(false, "page error: " + e.message));
  page.on("console", (m) => { if (m.type() === "error") check(false, "console error: " + m.text()); });
  await page.setCookie(...plan.cookies.map((c) => ({ name: c.name, value: c.value, domain: base.hostname, path: "/", httpOnly: true })));

  // shows checks what the user sees, by layout, and what the form would send.
  const shows = async (on, off, when) => {
    const state = await page.evaluate((names) => {
      const sent = new FormData(document.getElementById("new-matter-form"));
      return {
        area: document.getElementById("new-matter-area").value,
        fields: names.map((n) => {
          const el = document.querySelector(n);
          return { seen: el.checkVisibility(), sent: sent.has(el.name) };
        }),
      };
    }, [sel(on.field), sel(off.field), sel(plan.both)]);
    const [mine, other, both] = state.fields;
    check(state.area === on.area, when + ": the area is the chosen one");
    check(mine.seen && mine.sent, when + ": the chosen area's field shows and is sent");
    check(!other.seen && !other.sent, when + ": the other area's field is hidden and isn't sent");
    check(both.seen && both.sent, when + ": a field of both areas shows");
  };

  const address = plan.base + "/practice/matters/new?practice_area_id=" + plan.first.area;
  await page.goto(address, { waitUntil: "networkidle0", timeout: 30000 });
  await shows(plan.first, plan.second, "opened");
  check((await page.$("#new-matter-show-fields")) === null, "the button for browsers without scripts is gone");
  await page.type(sel(plan.both), "Kept");
  await page.select("#new-matter-area", plan.second.area);
  await shows(plan.second, plan.first, "changed");
  await page.select("#new-matter-area", plan.first.area);
  await shows(plan.first, plan.second, "changed back");
  await page.select("#new-matter-area", plan.second.area);

  // Leave and come back: the browser puts the chosen area back, and the fields follow it.
  await page.goto(plan.base + "/practice/matters", { waitUntil: "networkidle0", timeout: 30000 });
  await page.goBack({ waitUntil: "networkidle0", timeout: 30000 });
  const back = (await page.$eval("#new-matter-area", (el) => el.value)) === plan.second.area ? [plan.second, plan.first] : [plan.first, plan.second];
  await shows(...back, "after Back");

  await page.goto(address, { waitUntil: "networkidle0", timeout: 30000 });
  await page.select("#new-matter-area", plan.second.area);
  await page.type('[name="name"][form="new-matter-form"]', "Browser matter");
  await page.type(sel(plan.both), "Both areas");
  await page.type(sel(plan.second.field), "Second area");
  await Promise.all([
    page.waitForNavigation({ waitUntil: "networkidle0", timeout: 30000 }),
    page.click('button[type="submit"][form="new-matter-form"].primary'),
  ]);
  check(/^\/practice\/matters\/[0-9a-f-]{36}$/.test(new URL(page.url()).pathname), "the matter is created (" + page.url() + ")");
} catch (e) {
  check(false, String(e));
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
