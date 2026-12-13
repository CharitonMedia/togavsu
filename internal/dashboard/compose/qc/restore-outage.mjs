// Restore outage in a real browser: a staff member types into their profile, Togavsu
// stops answering, and the save is pressed. The page must keep what was typed and show
// the box, and must recover when Togavsu answers again.
//
//   node restore-outage.mjs plan.json
//
// A third case uploads a bank statement whose answer is the column mapping page: it
// must open as its own page, so Back returns to the upload, and going to its address
// again leads back to the upload. A fourth posts a form with a control named
// "action" and checks where it goes.
//
// plan.json comes from TestRestoreOutageInBrowser: {base, cookies, phone, phone2,
// admin_cookies, account, csv}. base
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
  {
    const old = await page.$("#pf-phone");
    await Promise.all([
      page.waitForFunction(el => !el.isConnected && document.readyState === "complete" && location.search.includes("notice=") && document.querySelector("#pf-phone") && document.body.innerText.includes("Saved your profile."), { timeout: 30000 }, old),
      page.click("form[action='/me/profile'] button[type=submit]"),
    ]);
    await old.dispose();
  }
  check((await page.$eval("#pf-phone", (el) => el.value)) === plan.phone, "pressing Save again saves the phone");

  // 2. Togavsu stops between the check and the save: the save itself gets the
  // maintenance answer, so the page can't tell whether it saved.
  await page.click("#pf-phone", { clickCount: 3 });
  await page.keyboard.type(plan.phone2);
  const beforeSecondSave = page.url();
  await mode("save");
  await page.click("form[action='/me/profile'] button[type=submit]");
  await page.waitForSelector("#restore-overlay", { timeout: 10000 });
  await sleep(500);
  check(page.url() === beforeSecondSave, "the page stays put when the save itself gets no answer (" + page.url() + ")");
  check((await page.$eval("#pf-phone", (el) => el.value)) === plan.phone2, "the typed phone survives a save that got no answer");
  check(await visible(page, "#restore-overlay .restore-blocked"), "the box says to check before sending it again");
  await mode("up");
  await page.waitForSelector("#restore-overlay .restore-actions button", { timeout: 45000 });
  check(true, "the box says Togavsu is back");
  const buttons = await page.$$("#restore-overlay .restore-actions button");
  await buttons[buttons.length - 1].click(); // Close
  await page.waitForFunction(() => !document.getElementById("restore-overlay"), { timeout: 5000 });
  check((await page.$eval("#pf-phone", (el) => el.value)) === plan.phone2, "the typed phone is still there after Close");
  {
    const old = await page.$("#pf-phone");
    await Promise.all([
      page.waitForFunction(el => !el.isConnected && document.readyState === "complete" && location.search.includes("notice=") && document.querySelector("#pf-phone") && document.body.innerText.includes("Saved your profile."), { timeout: 30000 }, old),
      page.click("form[action='/me/profile'] button[type=submit]"),
    ]);
    await old.dispose();
  }
  check((await page.$eval("#pf-phone", (el) => el.value)) === plan.phone2, "pressing Save again saves the second phone");
  // The previous Caddyfile sends an unmarked 502. The response must never
  // overwrite the populated form or automatically replay the save.
  await page.click("#pf-phone", { clickCount: 3 });
  await page.keyboard.type(plan.phone);
  const legacyAddress = page.url();
  let legacyPosts = 0;
  const countLegacy = (rq) => { if (rq.method() === "POST") legacyPosts++; };
  page.on("request", countLegacy);
  await mode("legacy-save");
  await page.click("form[action='/me/profile'] button[type=submit]");
  await page.waitForSelector("#restore-overlay", { timeout: 10000 });
  check(page.url() === legacyAddress && (await page.$eval("#pf-phone", (el) => el.value)) === plan.phone,
    "a legacy proxy's bare 502 preserves the typed profile");
  await mode("up");
  await page.waitForSelector("#restore-overlay .restore-actions button", { timeout: 45000 });
  check(legacyPosts === 1, "a bare 502 never automatically replays a save");
  page.off("request", countLegacy);
  await page.click("#restore-overlay .restore-actions button:last-child");
  await page.waitForFunction(() => !document.getElementById("restore-overlay"), { timeout: 5000 });

  // A rejected save redirects to the profile with a validation error. Interrupt
  // only that GET, after the POST was handled, to exercise the actual race.
  await page.$eval("#pf-name", el => { el.value = "   "; });
  const beforeRedirect = page.url();
  let redirectPosts = 0, redirectGets = 0;
  page.on("request", rq => {
    if (rq.method() === "POST") redirectPosts++;
    if (rq.method() === "GET" && new URL(rq.url()).searchParams.has("error")) redirectGets++;
  });
  await mode("redirect");
  await page.click("form[action='/me/profile'] button[type=submit]");
  await page.waitForSelector("#restore-overlay", { timeout: 10000 });
  check(page.url() === beforeRedirect && (await page.$eval("#pf-name", el => el.value)) === "   " && (await page.$eval("#pf-phone", el => el.value)) === plan.phone,
    "an interrupted validation redirect keeps all unsaved profile fields");
  await mode("up");
  await page.waitForSelector("#restore-overlay .restore-actions button", { timeout: 45000 });
  check(redirectPosts === 1 && redirectGets === 1, "interrupted redirect does not replay either request");
  await ctx.close();

  // 3. A save answered with a page of its own, here the column mapping step.
  const actx = await browser.createBrowserContext();
  const ap = await actx.newPage();
  ap.on("pageerror", (e) => pageErrors.push(e.message));

  await ap.setViewport({ width: 1366, height: 900 });
  await ap.setCookie(...plan.admin_cookies.map((c) => ({ name: c.name, value: c.value, domain: base.hostname, path: "/", httpOnly: true })));
  const bank = plan.base + "/trust/bank";
  const upload = "form[action='/trust/bank/" + plan.account + "/import']";
  await ap.goto(bank, { waitUntil: "networkidle0", timeout: 30000 });
  // Let the actual core accept a multipart POST, then fail only the GET of
  // its saved answer. The chosen file must survive in the existing form.
  await (await ap.$(upload + " input[type=file]")).uploadFile(plan.csv);
  await mode("answer");
  let sent = 0;
  const countPost = (rq) => { if (rq.method() === "POST") sent++; };
  ap.on("request", countPost);
  await ap.click(upload + " button[type=submit]");
  await ap.waitForSelector("#restore-overlay", { timeout: 15000 });
  check(ap.url() === bank, "the failed saved-answer GET leaves the upload form at its original address");
  check(await ap.$eval(upload + " input[type=file]", (el) => el.files.length === 1 && el.files[0].name === "nov.csv"), "the multipart file selection survives the failed answer GET");
  check(sent === 1, "the saved-answer failure never reposts the upload");
  ap.off("request", countPost);
  await mode("up");
  await ap.goto(bank, { waitUntil: "networkidle0", timeout: 30000 });
  const file = await ap.$(upload + " input[type=file]");
  await file.uploadFile(plan.csv);
  await ap.click(upload + " button[type=submit]");
  const mapping = () => ap.evaluate(() => document.body.innerText.includes("Pick which column holds each value"));
  await ap.waitForFunction(() => document.body.innerText.includes("Pick which column holds each value"), { timeout: 15000 });
  const answered = ap.url();
  check(answered.startsWith(plan.base + "/trust/bank/" + plan.account + "/import?") && answered.includes("togavsu_answer="), "the mapping step opens at its own address (" + answered + ")");
  check(await mapping(), "the mapping step shows");
  await ap.goBack({ waitUntil: "networkidle0", timeout: 30000 });
  check(ap.url() === bank && (await ap.$(upload)) !== null, "Back returns to the upload form (" + ap.url() + ")");
  await ap.goForward({ waitUntil: "networkidle0", timeout: 30000 });
  await ap.waitForFunction((bank, answered, upload) =>
    (location.href === bank && document.querySelector(upload)) ||
    (location.href === answered && document.body.innerText.includes("Pick which column holds each value")),
    { timeout: 15000 }, bank, answered, upload);
  // Chrome may keep the shown page in memory for Forward; otherwise the address leads
  // back to the upload. Either way it is never a page that can't load.
  const kept = ap.url() === answered && (await mapping());
  const led = ap.url() === bank && (await ap.$(upload)) !== null;
  check(kept || led, "Forward shows the kept page or leads back to the upload form (" + ap.url() + ")");

  // 4. A form with a control named "action", as on Doc Tender's decision form, still
  // posts to its own address: in a browser that control takes the form's action.
  await ap.goto(bank, { waitUntil: "networkidle0", timeout: 30000 });
  const posted = new Promise((resolve) => ap.on("request", (rq) => { if (rq.method() === "POST") resolve(rq.url()); }));
  await ap.evaluate(() => {
    const f = document.createElement("form");
    f.method = "post";
    f.setAttribute("action", "/qc/decide");
    f.innerHTML = '<input type="radio" name="action" value="keep" checked><button type="submit">Save decision</button>';
    document.body.appendChild(f);
    f.querySelector("button").click();
  });
  const to = await Promise.race([posted, sleep(15000).then(() => "")]);
  check(to === plan.base + "/qc/decide", "a form with a control named action posts to its address (" + to + ")");
  // 5. Calendar responses use the same shell policy. A successful redirect
  // must show the event; an iCal link is shown only once and must not be lost.
  await ap.close();
  const cp = await actx.newPage();
  cp.on("pageerror", (e) => pageErrors.push(e.message));
  await cp.setViewport({ width: 1366, height: 900 });
  const calendarErrors = [];
  cp.on("console", msg => { if (msg.type() === "error") calendarErrors.push(msg.text()); });
  const eventForm = "form[action='/calendar/events']";
  const cal = await cp.goto(plan.base + "/calendar", { waitUntil: "networkidle0", timeout: 30000 });
  const shellPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; media-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'";
  check(cal.headers()["content-security-policy"] === shellPolicy, "calendar applies the ordinary shell CSP including base-uri");
  await cp.$eval(eventForm, f => {
    f.closest("details").open = true;
    f.elements.title.value = "Synthetic browser restore event";
    f.elements.starts_at.value = "2026-12-20T10:00";
    f.elements.ends_at.value = "2026-12-20T11:00";
  });
  await cp.click(eventForm + " button[type=submit]");
  await cp.waitForFunction(() => location.pathname.startsWith("/calendar/events/") &&
    document.body.innerText.includes("Synthetic browser restore event"), { timeout: 15000 });
  check(!(await visible(cp, "#restore-overlay")), "event save redirects without an outage dialog");
  const qcOut = process.env.TOGAVSU_UI_QC_OUT;
  const styled = () => cp.evaluate(() => document.styleSheets.length > 0 &&
    getComputedStyle(document.body).fontFamily !== "Times New Roman" && !!document.body.innerText.trim());
  check(await styled(), "calendar event response has loaded styles");
  if (qcOut) await cp.screenshot({ path: path.join(qcOut, "restore-calendar-event.png"), fullPage: true });
  await cp.goto(plan.base + "/calendar/feeds", { waitUntil: "networkidle0", timeout: 30000 });
  const feedButton = "form[action='/calendar/feeds'] button[value='me']";
  await cp.click(feedButton);
  await cp.waitForSelector("#feed-url", { timeout: 15000 });
  check(await cp.$eval("#feed-url", el => el.value.length > 20 && el.readOnly), "the one-time iCal feed URL is shown");
  check(cp.url().includes("togavsu_answer=") && !(await visible(cp, "#restore-overlay")), "feed response is delivered as a saved answer without an outage");
  check(await styled(), "calendar feed response has loaded styles");
  // Redact the synthetic credential from retained screenshots only.
  if (qcOut) {
    await cp.$eval("#feed-url", el => { el.value = "Synthetic feed URL (redacted)"; });
    await cp.screenshot({ path: path.join(qcOut, "restore-calendar-feed.png"), fullPage: true });
  }
  await cp.goto(plan.base + "/calendar/feeds", { waitUntil: "networkidle0", timeout: 30000 });
  check((await cp.$("#feed-url")) === null, "the feed credential is not displayed on a later visit");
  check(calendarErrors.length === 0, "calendar saves have no console errors" + (calendarErrors.length ? ": " + calendarErrors.join("; ") : ""));
  // Exercise the browser handoff without requiring the LawCraft binary in
  // the shell job. The document integration suite covers real DOCX creation.
  const pleading = "/matters/qc-matter/pleadings";
  const editor = "/files/qc-pleading/edit";
  let submissions = 0;
  await cp.setRequestInterception(true);
  cp.on("request", req => {
    const url = new URL(req.url());
    if (url.pathname === pleading && req.method() === "POST") {
      submissions++;
      if (submissions === 1) {
        return req.respond({status: 204, headers: {"Togavsu-Answer": "1", "Togavsu-Location": pleading + "?togavsu_answer=qc"}});
      }
      return req.respond({status: 204, headers: {"Togavsu-Location": editor}});
    }
    if (url.pathname === pleading && url.searchParams.has("togavsu_answer")) {
      return req.respond({status: 400, contentType: "text/html",
        headers: {"Togavsu-Answer": "1", "Content-Security-Policy": "default-src 'none'"},
        body: '<p class="error" role="alert">A pleading needs the firm address.</p>'});
    }
    if (url.pathname === editor) {
      return req.respond({status: 200, contentType: "text/html",
        headers: {"Content-Security-Policy": "default-src 'none'"},
        body: '<!doctype html><html><head></head><body id="qc-editor">Pleading editor</body></html>'});
    }
    return req.continue();
  });
  await cp.evaluate(action => {
    const form = document.createElement("form");
    form.action = action;
    form.method = "post";
    const button = document.createElement("button");
    button.id = "qc-create-pleading";
    button.textContent = "Create and edit";
    const title = document.createElement("input");
    title.id = "qc-pleading-title";
    title.value = "Motion to Continue";
    form.append(title, button);
    document.querySelector("main").prepend(form);
  }, pleading);
  const submitPleading = () => cp.$eval("#qc-create-pleading", button => button.form.requestSubmit(button));
  await submitPleading();
  await cp.waitForSelector(".pleading-error");
  check(await cp.$eval(".pleading-error", el => el.textContent.includes("firm address")) &&
    await cp.$eval("#qc-pleading-title", el => el.value === "Motion to Continue") && !(await visible(cp, "#restore-overlay")),
    "a refused pleading shows validation without losing the form");
  await Promise.all([cp.waitForNavigation({waitUntil: "load"}), submitPleading()]);
  check(submissions === 2 && new URL(cp.url()).pathname === editor && await visible(cp, "#qc-editor"),
    "confirmed pleading creation opens the editor under its own policy exactly once");
  await actx.close();
} catch (e) {
  check(false, "step failed: " + e.message);
} finally {
  await browser.close();
}
check(pageErrors.length === 0, "no page errors" + (pageErrors.length ? ": " + pageErrors.join("; ") : ""));
process.exit(failed ? 1 : 0);
