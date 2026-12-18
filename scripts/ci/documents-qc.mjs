// Visual QC of the phase 4 screens on a running core (calendar, Files tab, Files and
// storage, edit page, New Pleading, Doc Tender review queue, tab and guide). Headless
// Chromium signs in as each role with that role's cookies, opens each page, saves a
// full-page screenshot and records the status, final path, title, console errors, page
// errors and failed requests. Run by internal/core TestDocumentsScreens.
//
// usage: node documents-qc.mjs PLAN_JSON OUT_DIR   (prints the results as JSON)
// env:   CHROME (browser binary), PUPPETEER_CORE (the puppeteer-core package folder)
import { createRequire } from "node:module";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { setTimeout as delay } from "node:timers/promises";

const [planPath, outDir] = process.argv.slice(2);
const plan = JSON.parse(fs.readFileSync(planPath, "utf8"));
const require = createRequire(path.join(process.env.PUPPETEER_CORE, "package.json"));
const puppeteer = require("puppeteer-core");

const browser = await puppeteer.launch({
  executablePath: process.env.CHROME,
  headless: true,
  args: ["--no-sandbox", "--use-angle=swiftshader", "--enable-unsafe-swiftshader", "--ignore-gpu-blocklist"],
  defaultViewport: { width: 1280, height: 900 },
});
const results = [];
try {
  for (const step of plan.pages) {
    const downloadFormat = { "18-contacts-csv": "csv", "19-contacts-zip": "zip" }[step.name];
    const downloadDir = downloadFormat ? fs.mkdtempSync(path.join(os.tmpdir(), "contacts-download-")) : null;
    const context = await browser.createBrowserContext(downloadDir ? {
      downloadBehavior: { policy: "allow", downloadPath: downloadDir },
    } : {});
    const page = await context.newPage();
    const rec = { name: step.name, role: step.role, url: step.path, console: [], failed: [] };
    page.on("console", (m) => { if (m.type() === "error") rec.console.push(m.text()); });
    page.on("pageerror", (e) => rec.console.push(String(e)));
    page.on("response", (r) => {
      const u = new URL(r.url());
      if (r.status() >= 400 && u.pathname !== step.path) rec.failed.push(r.status() + " " + u.pathname);
    });
    const cookies = (plan.roles[step.role] || []).map((c) => ({ ...c, url: plan.base }));
    if (cookies.length) await page.setCookie(...cookies);
    const res = await page.goto(plan.base + step.path, { waitUntil: "networkidle0", timeout: 60000 });
    rec.status = res ? res.status() : 0;
    rec.landed = new URL(page.url()).pathname;
    rec.title = await page.title();
    if (step.wait) await new Promise((r) => setTimeout(r, step.wait));
    if (step.name === "03-matter-screen-module-panel") {
      await page.waitForSelector("iframe.module-frame", {visible: true});
      const field = '.field-row[data-field="court"]';
      await page.$eval(field, row => {
        row.querySelector("details").open = true;
        row.querySelector('[name="value"]').value = "Synthetic QC Court";
      });
      await Promise.all([
        page.waitForNavigation({waitUntil: "networkidle0"}),
        page.click(field + ' button[type="submit"]')
      ]);
      await page.waitForSelector("iframe.module-frame", {visible: true});
      if (!(await page.$eval(field + " .field-value", el => el.textContent.includes("Synthetic QC Court"))) ||
          !new URL(page.url()).searchParams.get("notice")?.startsWith("Saved ")) {
        throw new Error("Matter edit did not reach the saved overview");
      }
    }
    if (step.name === "03b-matter-lifecycle") {
      const navigate = async selector => {
        await Promise.all([page.waitForNavigation({waitUntil: "networkidle0"}), page.click(selector)]);
      };
      await page.waitForSelector("iframe.module-frame", {visible: true});
      await navigate("#act-close");
      await navigate('form[action$="/close"] button[type="submit"]');
      await page.waitForSelector("iframe.module-frame", {visible: true});
      await page.type("#reopen-reason", "Synthetic QC reopening");
      await navigate("form.reopen button");
      await page.waitForSelector("#act-close", {visible: true});
      await page.waitForSelector("iframe.module-frame", {visible: true});
    }
    await page.screenshot({ path: path.join(outDir, step.name + ".png"), fullPage: true });
    if (downloadDir) {
      try {
        if (downloadFormat === "csv" && await page.$('a[href="/api/v1/contacts?format=zip"]')) {
          throw new Error("Staff can see the administrator contacts ZIP link");
        }
        const link = await page.waitForSelector(`a[href="/api/v1/contacts?format=${downloadFormat}"]`, { visible: true });
        await link.click();
        const filename = `contacts.${downloadFormat}`;
        const file = path.join(downloadDir, filename);
        const deadline = Date.now() + 10000;
        while (!fs.existsSync(file) && Date.now() < deadline) await delay(50);
        const download = fs.readFileSync(file);
        if (downloadFormat === "csv") {
          const csv = download.toString("utf8");
          if (!csv.startsWith("id,kind,full_name,") || !csv.includes("Visible CSV Fixture") || csv.includes("Walled CSV Fixture")) {
            throw new Error("Contacts CSV is missing the visible fixture or includes the walled fixture");
          }
        } else if (!download.subarray(0, 4).equals(Buffer.from([0x50, 0x4b, 0x03, 0x04]))) {
          throw new Error("Contacts ZIP is missing the ZIP file header");
        }
        rec.download = filename;
      } finally {
        fs.rmSync(downloadDir, { recursive: true, force: true });
      }
    }
    results.push(rec);
    await context.close();
  }
} finally {
  await browser.close();
}
process.stdout.write(JSON.stringify({ pages: results }));
