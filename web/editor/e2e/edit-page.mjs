// End-to-end check of the edit page with the real browser editor (PRD 8.20, AC-041):
// headless Chromium (SwiftShader WebGL2) loads /files/{id}/edit, the LawCraft wrapper
// reports wordcraft:ready, the page sends the current version in and the firm's
// details and the matter's caption (togavsu:run), a person types and presses Ctrl+S, and
// the page stores the save as a new version; then New Pleading, opened from Tell me
// (Alt+Q), opens filled from the matter (togavsu:pleading). Run by internal/editor
// TestBrowserEditPageE2E.
//
// usage: node edit-page.mjs BASE_URL FILE_ID USER SHOT_DIR
// env:   CHROME (browser binary), PUPPETEER_CORE (the puppeteer-core package folder)
import { createRequire } from "node:module";
import path from "node:path";

const [base, fileId, user, shots, mode] = process.argv.slice(2);
const require = createRequire(path.join(process.env.PUPPETEER_CORE, "package.json"));
const puppeteer = require("puppeteer-core");

const out = { messages: [], console: [], violations: [], missing: [], state: "", saved: false, pleading: null };
const browser = await puppeteer.launch({
  executablePath: process.env.CHROME,
  headless: true,
  args: ["--no-sandbox", "--use-angle=swiftshader", "--enable-unsafe-swiftshader", "--ignore-gpu-blocklist", "--window-size=1400,1000"],
  defaultViewport: { width: 1400, height: 1000 },
});
let page;
try {
  page = await browser.newPage();
  await page.setExtraHTTPHeaders({ "X-Test-User": user });
  page.on("console", (m) => { if (m.type() === "error") out.console.push(m.text()); });
  page.on("pageerror", (e) => out.console.push(String(e)));
  page.on("response", (r) => { if (r.status() >= 400) out.missing.push(r.status() + " " + new URL(r.url()).pathname); });
  await page.evaluateOnNewDocument(() => {
    window.__seen = [];
    window.addEventListener("message", (e) => {
      const d = e.data || {};
      window.__seen.push({ type: d.type, error: d.error || null, name: d.name || null, params: d.params || null, profile: d.profile ? { id: d.profile.id, name: d.profile.name } : null });
    });
    document.addEventListener("securitypolicyviolation", (e) => {
      (window.__csp = window.__csp || []).push(e.violatedDirective + " " + e.blockedURI);
    });
  });
  await page.goto(`${base}/files/${fileId}/edit`, { waitUntil: "domcontentloaded" });
  const seen = (type) => page.evaluate((t) => window.__seen.some((m) => m.type === t), type);
  const until = async (fn, ms, what) => {
    const end = Date.now() + ms;
    while (Date.now() < end) { if (await fn()) return; await new Promise((r) => setTimeout(r, 250)); }
    throw new Error("timed out waiting for " + what);
  };
  await until(async () => (await seen("wordcraft:ready")) || (await seen("wordcraft:failed")), 120000, "wordcraft:ready");
  if (await seen("wordcraft:failed")) throw new Error("the editor reported wordcraft:failed");
  await until(() => seen("togavsu:result"), 30000, "togavsu:result");
  await new Promise((r) => setTimeout(r, 3000));
  if (shots) await page.screenshot({ path: path.join(shots, "edit-open.png") });
  const frame = await page.$("#frame");
  const checkStopHidden = async () => {
    if (await page.$eval("#stop-waiting button", el => el.getClientRects().length)) throw Error("Idle Stop waiting button is visible");
  };
  await checkStopHidden();
  const box = await frame.boundingBox();
  await page.mouse.click(box.x + box.width / 2, box.y + box.height / 3);
  await page.keyboard.press("End");
  await page.keyboard.type(" Typed in the browser editor.");
  await until(async () => (await page.$eval("#state", (e) => e.textContent)) === "Unsaved changes", 15000, "the unsaved-changes header");
  if (shots) await page.screenshot({ path: path.join(shots, "edit-dirty.png") });
  await page.keyboard.down("Control");
  await page.keyboard.press("KeyS");
  await page.keyboard.up("Control");
  if (mode === "before") {
    await until(async () => await page.$eval("#state", e => e.textContent) === "Save unconfirmed", 30000, "the unconfirmed warning");
    if (shots) await page.screenshot({ path: path.join(shots, "edit-before-unconfirmed.png") });
    let cancelled = false;
    page.once("dialog", async dialog => {
      cancelled = dialog.message().includes("Leave the editor?");
      await dialog.dismiss();
    });
    await page.click("#close");
    if (!cancelled) throw Error("No leave warning");
    await page.click("#versions");
    await until(async () => await page.$eval("#history-list", el => el.textContent.startsWith("Version 1 ")), 10000, "version 1 in history");
    const link = await page.$eval("#history-list a", a => [a.pathname, a.target]);
    if (!link[0].startsWith("/api/v1/files/" + fileId + "/versions/") || !link[0].endsWith("/download") || link[1] !== "_blank") throw Error("Missing version download");
    if (shots) await page.screenshot({ path: path.join(shots, "edit-" + mode + "-history.png") });
    await page.click("#hide-history");
    // Save the still-open draft without retyping. Go reads version 2 back
    // and checks for the exact words entered before the dropped request.
    const draftBox = await frame.boundingBox();
    await page.mouse.click(draftBox.x + draftBox.width / 2, draftBox.y + draftBox.height / 3);
    page.once("dialog", async dialog => {
      if (dialog.message().includes("Save another version?")) await dialog.accept();
      else await dialog.dismiss();
    });
    await page.keyboard.down("Control");
    await page.keyboard.press("KeyS");
    await page.keyboard.up("Control");
  }
  if (mode === "drop" || mode === "conflict") {
    await until(async () => await page.$eval("#state", e => e.textContent) === "Save unconfirmed", 30000, "the unconfirmed warning");
    await page.click("#versions");
    await until(async () => await page.$eval("#history-list", el => el.textContent.startsWith("Version 2 ")), 10000, "version 2 in history");
    const link = await page.$eval("#history-list a", a => [a.pathname, a.target]);
    if (!link[0].startsWith("/api/v1/files/" + fileId + "/versions/") || !link[0].endsWith("/download") || link[1] !== "_blank") throw Error("Missing version download");
    if (shots) await page.screenshot({ path: path.join(shots, "edit-" + mode + "-history.png") });
    await page.click("#hide-history");
    if (!await frame.evaluate(el => el.isConnected && !el.hidden && !!el.contentWindow)) throw Error("Draft closed");
    const draftBox = await frame.boundingBox();
    await page.mouse.click(draftBox.x + draftBox.width / 2, draftBox.y + draftBox.height / 3);
    if (mode === "conflict") {
      // Seeing version 2 must not rebase the draft opened from version 1.
      page.once("dialog", async dialog => dialog.accept());
      await page.keyboard.down("Control");
      await page.keyboard.press("KeyS");
      await page.keyboard.up("Control");
      await until(async () => await page.$eval("#state", e => e.textContent) === "Newer version available", 15000, "stale draft refusal");
    }
  } else {
    await until(async () => /^Saved as version/.test(await page.$eval("#state", (e) => e.textContent)), 30000, "the save");
  }
  await checkStopHidden();
  out.state = await page.$eval("#state", (e) => e.textContent);
  out.saved = true;
  if (shots) await page.screenshot({ path: path.join(shots, "edit-" + mode + "-result.png") });
  // New Pleading from Tell me, as a person opens it: the wrapper fills it from the matter.
  await page.keyboard.down("Alt");
  await page.keyboard.press("KeyQ");
  await page.keyboard.up("Alt");
  await new Promise((r) => setTimeout(r, 1000));
  await page.keyboard.type("New Pleading");
  await new Promise((r) => setTimeout(r, 1000));
  if (shots) await page.screenshot({ path: path.join(shots, "tell-me.png") });
  await page.keyboard.press("Enter");
  await until(() => seen("togavsu:pleading"), 15000, "New Pleading filled from the matter");
  await new Promise((r) => setTimeout(r, 1500));
  if (shots) await page.screenshot({ path: path.join(shots, "new-pleading.png") });
  out.pleading = await page.evaluate(() => (window.__seen.filter((m) => m.type === "togavsu:pleading")[0] || {}).params || null);
  out.messages = await page.evaluate(() => window.__seen);
  out.violations = await page.evaluate(() => window.__csp || []);
} catch (e) {
  out.error = String(e && e.message || e);
  if (page) out.error += await page.evaluate(() => ["state","history-status","history-list","message"].map(id => document.getElementById(id)?.textContent).join(" / ")).catch(() => "");
} finally {
  await browser.close();
}
console.log(JSON.stringify(out));
process.exit(out.error ? 1 : 0);
