// Rendered Pasu bot workspace check: Personal Assistant vs published worker
// effective namespaces, then disable/enable/archive/filter with persisted counts.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import {createRequire} from "node:module";

const require = createRequire(import.meta.url);
const playwright = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const plan = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
const outDir = process.argv[3] || "";

async function openBots(context, cookies) {
  const page = await context.newPage();
  page.setDefaultTimeout(20000);
  await context.addCookies(cookies.map((c) => ({
    name: c.name, value: c.value, url: plan.base, httpOnly: true, secure: false, sameSite: "Lax",
  })));
  const res = await page.goto(plan.base + "/pasu?view=bots");
  assert.equal(res.status(), 200);
  await page.waitForSelector("[data-pasu-bots]");
  await page.waitForSelector("[data-bots-runtime]");
  await page.waitForFunction(() => {
    const text = document.querySelector("[data-bots-runtime]")?.textContent || "";
    return text.includes("Identities:");
  });
  return page;
}

async function openBot(page, id) {
  const button = page.locator("[data-bots-list] button[data-bot-id='" + id + "']");
  await button.waitFor();
  await button.click();
  await page.waitForSelector("[data-bot-effective]");
  await page.waitForFunction((want) => {
    const current = document.querySelector("[data-bots-list] button[aria-current='true']");
    return current && current.dataset.botId === want;
  }, id);
}

async function snapshot(page) {
  return {
    runtime: await page.$eval("[data-bots-runtime]", (node) => node.textContent),
    list: await page.$eval("[data-bots-list]", (node) => node.innerText),
    meta: await page.$eval("[data-bot-meta]", (node) => node.textContent),
    effective: await page.$eval("[data-bot-effective]", (node) => node.textContent),
    writeTargets: await page.$$eval("[data-bot-run-namespace] option", (nodes) => nodes.map((n) => n.value).filter(Boolean)),
  };
}

function writeEvidence(name, data) {
  if (!outDir) return;
  fs.writeFileSync(path.join(outDir, name), JSON.stringify(data, null, 2));
}

const browser = await playwright.chromium.launch({
  executablePath: process.env.CHROME,
  headless: true,
});
const staffContext = await browser.newContext();
const adminContext = await browser.newContext();
try {
  const staff = await openBots(staffContext, plan.staffCookies);
  await openBot(staff, plan.personalId);
  const personal = await snapshot(staff);
  writeEvidence("staff-personal.json", personal);
  console.log("staff-personal", JSON.stringify(personal));
  assert.match(personal.effective, /user/);
  assert.match(personal.effective, /write/i);
  assert.equal(personal.writeTargets.includes("user"), true, "personal assistant omitted user write target: " + JSON.stringify(personal));

  await openBot(staff, plan.workerId);
  const worker = await snapshot(staff);
  writeEvidence("staff-worker.json", worker);
  console.log("staff-worker", JSON.stringify(worker));
  assert.match(worker.effective, /firm/);
  assert.equal(worker.writeTargets.includes("user"), false, "published worker offered user write target: " + JSON.stringify(worker));
  assert.notEqual(personal.effective, worker.effective);
  assert.equal(worker.effective.includes("icm.write") && worker.writeTargets.length === 0, false, "staff worker listed icm.write with no write targets: " + JSON.stringify(worker));

  const beforeDisable = await snapshot(staff);
  writeEvidence("before-disable.json", beforeDisable);
  const admin = await openBots(adminContext, plan.adminCookies);
  await openBot(admin, plan.workerId);
  await admin.click("[data-bot-toggle-enabled]");
  await admin.waitForFunction(() => (document.querySelector("[data-bot-meta]")?.textContent || "").includes("Disabled"));
  await staff.reload();
  await staff.waitForSelector("[data-bots-runtime]");
  await openBot(staff, plan.workerId);
  const afterDisable = await snapshot(staff);
  writeEvidence("after-disable.json", afterDisable);
  console.log("after-disable", JSON.stringify(afterDisable));
  assert.match(afterDisable.runtime, /disabled/i);
  assert.match(afterDisable.list, /disabled/);

  await admin.reload();
  await openBot(admin, plan.workerId);
  await admin.click("[data-bot-toggle-enabled]");
  await admin.waitForFunction(() => (document.querySelector("[data-bot-toggle-enabled]")?.textContent || "") === "Disable");

  await admin.click("[data-bot-archive]");
  await admin.waitForFunction(() => (document.querySelector("[data-bots-runtime]")?.textContent || "").toLowerCase().includes("archived"));
  await staff.reload();
  await staff.waitForSelector("[data-bots-list]");
  const afterArchiveDefault = await snapshot(staff);
  writeEvidence("after-archive-default.json", afterArchiveDefault);
  assert.equal(afterArchiveDefault.list.includes("D05 Published Worker"), false);

  await staff.check("[data-bots-show-archived]");
  await staff.waitForFunction(() => (document.querySelector("[data-bots-list]")?.innerText || "").includes("D05 Published Worker"));
  const afterArchive = await snapshot(staff);
  writeEvidence("after-archive.json", afterArchive);
  assert.match(afterArchive.runtime, /1 active/);
  assert.match(afterArchive.runtime, /0 published/);
  assert.match(afterArchive.runtime, /1 archived/);
  assert.match(afterArchive.list, /archived/);
  assert.equal(afterArchive.list.includes("published · archived"), false, "archived worker still labeled published: " + afterArchive.list);
  assert.match(afterArchive.list, /D05 Published Worker · Firm worker · archived/);
  console.log("after-archive", JSON.stringify(afterArchive));

  const adminView = await snapshot(admin);
  writeEvidence("admin-after-archive.json", adminView);
  console.log("admin-runtime", adminView.runtime);
} finally {
  await staffContext.close();
  await adminContext.close();
  await browser.close();
}
