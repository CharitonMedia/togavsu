// A staff meeting in a real browser: a bot is told that it starts, hears it through the page
// minute by minute, and puts the assignments on the board. The connection drops and the page
// crashes on the way, and nothing is lost.
//
//   node meeting-page.mjs plan.json [screenshot-folder]
//
// plan.json comes from TestMeetingInBrowser: {base, cookies, sam, ada}. Exit 1 on any failed step.
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";

const require = createRequire(process.env.QC_NODE_MODULES ? path.join(process.env.QC_NODE_MODULES, "x.js") : import.meta.url);
const puppeteer = require("puppeteer-core");

const plan = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
const out = process.argv[3];
const base = new URL(plan.base);
const browser = await puppeteer.launch({
  executablePath: process.env.CHROME || "/usr/bin/google-chrome",
  args: ["--no-sandbox", "--disable-gpu", "--font-render-hinting=none", "--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream"],
});
let failed = false;
function check(ok, what) {
  console.log((ok ? "ok   " : "FAIL ") + what);
  if (!ok) failed = true;
}

const page = await browser.newPage();
try {
  page.setDefaultTimeout(20000);
  await page.setViewport({ width: 1366, height: 900 });
  page.on("pageerror", (e) => check(false, "page error: " + e.message));
  page.on("dialog", (d) => d.accept());
  let offline = false;
  page.on("console", (m) => { if (m.type() === "error" && !m.text().includes("ERR_INTERNET_DISCONNECTED") && !m.text().includes("ERR_FAILED")) check(false, "console error: " + m.text()); });
  // A minute lasts four seconds here, or this would take as long as a meeting.
  const quick = "pieceSeconds = 17, longest = 4, keepEvery = 500";
  await page.setRequestInterception(true);
  page.on("request", async (r) => {
    if (offline && r.url().includes("/api/")) return r.abort();
    if (!r.url().includes("/pasu-meeting-sound.js")) return r.continue();
    const code = await (await fetch(r.url())).text(), hurried = code.replace("pieceSeconds = 60, longest = 75, keepEvery = 5000", quick);
    if (hurried === code) check(false, "the page's minute can't be made shorter");
    r.respond({ contentType: "text/javascript", body: hurried });
  });
  await page.setCookie(...plan.cookies.map((c) => ({ name: c.name, value: c.value, domain: base.hostname, path: "/", httpOnly: true })));
  const shot = async (name, full) => { if (out) await page.screenshot({ path: path.join(out, "meeting-page-" + name + ".png"), fullPage: !!full }); };
  const visible = (s) => page.waitForSelector(s, { visible: true });
  const shows = (s, text) => page.waitForFunction((q, t) => [...document.querySelectorAll(q)].some((n) => n.innerText.includes(t)), {}, s, text);
  const stage = (s) => page.waitForSelector(`[data-pasu-meeting][data-stage="${s}"]`);
  const card = (title) => `::-p-xpath(//li[@data-card][.//a[contains(., "${title}")]])`;
  const fits = async (what) => {
    const wide = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
    check(wide <= 0, what + " fits the window: " + wide);
  };

  // The person tells the bot, and the bot asks before it listens.
  await page.goto(plan.base + "/pasu?view=my", { waitUntil: "networkidle0" });
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click('::-p-xpath(//*[@id="pasu-rail"]//a[contains(., "Scout")])')]);
  await visible("[data-chat-text]");
  await page.type("[data-chat-text]", "We're going into our staff meeting now.");
  await page.keyboard.press("Enter");
  await shows(".pasu-chat-message", "Tuesday staff meeting");
  await shot("1-chat");
  const go = await visible('::-p-xpath(//button[normalize-space()="Start listening"])');
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle2" }), go.click()]);

  // It listens at once, first to the names.
  await stage("on");
  await visible("[data-meet-round]");
  await page.waitForFunction(() => [...document.querySelectorAll("[data-meet-level] i")].some((b) => Number(b.style.getPropertyValue("--level")) > 0.05));
  check(true, "the page hears the microphone and listens at once");
  await fits("the introduction round");
  await shot("2-names");
  await page.click("[data-meet-round-done]");
  await page.waitForFunction((name) => [...document.querySelectorAll("[data-meet-voices] select")].some((s) => s.selectedOptions[0].textContent === name), {}, plan.sam);
  await shows("[data-meet-voices]", "Good morning, everybody.");

  // The cards come while the meeting goes on, each with its person.
  await visible(card("Call the clerk about the Miller hearing"));
  check(await page.$eval(card("Call the clerk about the Miller hearing"), (n, name) => n.closest("[data-person]").innerText.includes(name) && n.innerText.includes("Due Fri"), plan.sam), "the first task is with the person who was named, and has its day");
  await visible(card("Scan the old Harlow files"));
  check(await page.$eval(card("Scan the old Harlow files"), (n) => n.closest("[data-person]").innerText.includes("Nobody yet") && n.innerText.includes("Maybe")), "a voice that nobody knows gets a maybe");
  await shot("3-live");
  // Naming the voice settles the card.
  const open = await page.$(".meet-voice.is-open select");
  await open.select(await open.evaluate((s, name) => [...s.options].find((o) => o.textContent === name).value, plan.ada));
  await page.waitForFunction((name) => [...document.querySelectorAll("[data-person]")].some((n) => n.querySelector("h4").innerText.includes(name) && n.innerText.includes("Scan the old Harlow files")), {}, plan.ada);
  check(true, "naming the voice gives its task to that person");

  // Without a connection it goes on, and says so. The page crashes, and what it kept arrives after all.
  offline = true;
  await shows("[data-meet-note]", "No connection.");
  check((await page.$eval("[data-pasu-meeting]", (n) => n.dataset.stage)) === "on", "it goes on listening without a connection");
  await shot("4-offline");
  const id = page.url().split("/").pop();
  const pieces = () => page.evaluate(async (m) => (await (await fetch("/api/v1/pasu/meetings/" + m)).json()).pieces.length, id);
  await page.goto("about:blank");
  offline = false;
  await page.goto(plan.base + "/pasu/meetings", { waitUntil: "networkidle0" });
  const before = await pieces();
  await shows(".meet-list", "Tuesday staff meeting");
  await shot("5-list");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle2" }), page.click(".meet-list a")]);
  await stage("start");
  let after = before;
  for (let i = 0; i < 40 && after === before; i++) { await new Promise((r) => setTimeout(r, 250)); after = await pieces(); }
  check(after > before, `after a crash the page sends what it kept: ${before} pieces, then ${after}`);
  await page.click("[data-meet-go]");
  await stage("on");
  check(!(await page.$eval("[data-meet-round]", (n) => n.getClientRects().length)), "the names aren't asked for again");

  // The end: who has what, what was said, and a way back.
  await page.click("[data-meet-end]");
  await stage("done");
  await shows("[data-meet-sum]", "The Miller hearing is on Friday.");
  check((await page.$$("[data-card]")).length === 4, "four tasks, and none twice");
  await fits("the end of the meeting");
  await shot("6-done", true);
  await (await (await page.$(card("Review the copier lease"))).$('::-p-xpath(.//button[normalize-space()="Not a task"])')).click();
  await shows('[data-person="off"]', "Review the copier lease");
  check(true, "a card that isn't a task comes off the board");
  await page.setViewport({ width: 390, height: 844, isMobile: true, hasTouch: true });
  await page.reload({ waitUntil: "networkidle2" });
  await stage("done");
  await fits("the meeting on a phone");
  await shot("7-phone", true);

  await page.setViewport({ width: 1366, height: 900 });
  await page.goto(plan.base + "/pasu?view=firm", { waitUntil: "networkidle0" });
  await shows("main", "Scan the old Harlow files");
  check(!(await page.evaluate(() => document.querySelector("main").innerText.includes("Review the copier lease"))), "the board has the meeting's tasks, without the one taken back");
  await visible(".pasu-meet-open");
  await shot("8-board");
} catch (e) {
  check(false, e.stack || String(e));
  if (out) await page.screenshot({ path: path.join(out, "meeting-failed.png") }).catch(() => {});
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
