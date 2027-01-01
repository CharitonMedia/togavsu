// The Connections page and AI Chat in a real browser: connect a server and PACER, choose tools
// and people, look things up, and answer the cards that ask first. On a desktop and a phone.
//
//   node connections.mjs plan.json [screenshot-folder]
//
// plan.json comes from TestConnectionsInBrowser: {base, cookies, address, signed, key}.
// Exit 1 on any failed step.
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
  args: ["--no-sandbox", "--disable-gpu", "--font-render-hinting=none"],
});
let failed = false;
let expected = 0; // refused requests that a step below causes on purpose
function check(ok, what) {
  console.log((ok ? "ok   " : "FAIL ") + what);
  if (!ok) failed = true;
}

try {
  const page = await browser.newPage();
  page.setDefaultTimeout(15000);
  await page.setViewport({ width: 1366, height: 900 });
  page.on("pageerror", (e) => check(false, "page error: " + e.message));
  page.on("console", (m) => {
    if (m.type() !== "error") return;
    if (/Failed to load resource/.test(m.text()) && expected > 0) { expected--; return; }
    check(false, "console error: " + m.text());
  });
  await page.setCookie(...plan.cookies.map((c) => ({ name: c.name, value: c.value, domain: base.hostname, path: "/", httpOnly: true })));
  const shot = async (name, whole = false) => { if (out) await page.screenshot({ path: path.join(out, "connections-" + name + ".png"), fullPage: whole }); };
  const dialog = "[data-links-dialog][open]";
  const visible = (s) => page.waitForSelector(s, { visible: true });
  const shows = (s, text) => page.waitForFunction((q, t) => [...document.querySelectorAll(q)].some((n) => n.innerText.includes(t)), {}, s, text);
  const closed = () => page.waitForFunction((s) => !document.querySelector(s), {}, dialog);
  const press = async (within, label) => {
    for (let again = 3; ; again--) {
      const button = await visible(`${within} ::-p-xpath(.//button[starts-with(normalize-space(), "${label}")])`);
      try { return await button.click(); } catch (e) { if (!again) throw e; }
    }
  };
  const fill = async (label, text) => {
    const input = await visible(`${dialog} ::-p-xpath(.//label[starts-with(normalize-space(), "${label}")]//input)`);
    await input.click({ clickCount: 3 });
    await input.type(text);
  };
  const fits = async (what) => check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), what + " fits the width");

  await page.goto(plan.base + "/admin?tab=connections", { waitUntil: "networkidle0" });
  await shows("[data-links-state]", "Nothing is connected yet.");
  for (const name of ["CourtListener", "OpenCase", "PACER", "Your own"]) await shows("[data-links-cards]", name);

  // A service that comes ready says what its policy says before it is connected.
  await press('[data-card="courtlistener"]', "Connect");
  for (const text of ["What it keeps", "Training AI", "What its policy doesn't say", "read on January 1, 2027", "your decision"]) await shows(dialog, text);
  await shot("1-courtlistener");
  await press(dialog, "Cancel");
  await closed();

  // A server of the firm's own: a wrong key is said in words, and the right one goes on.
  await press('[data-card="own"]', "Add");
  await fill("Name", "Office library");
  await fill("Address", plan.address);
  await fill("Key", "wrong-key");
  expected = 1;
  await press(dialog, "Check it");
  await shows(dialog + " [role=alert]", "refused the key");
  await fill("Key", plan.key);
  await shot("2-your-own");
  await press(dialog, "Check it");
  await shows(dialog, "It works. Office library answered and has 3 tools. None is on yet.");
  await shows(dialog, "Can change something");
  check(await page.$$eval(dialog + " .links-tools input:checked", (n) => n.length) === 0, "nothing of a firm's own server is on by itself");
  await press(dialog, "Check all 2");
  await (await visible(`${dialog} ::-p-xpath(.//label[contains(normalize-space(), "Save an alert")]//input)`)).click();
  await shot("3-tools");
  await press(dialog, "Save, 3 on");
  await closed();
  await shows('[data-connection="office-library"]', "Working");

  // PACER: what it charges stands beside it.
  await press('[data-card="pacer"]', "Connect");
  await fill("PACER username", "synthetic-firm");
  await fill("PACER password", plan.key);
  await shot("4-pacer");
  await press(dialog, "Connect");
  await shows(dialog, "It works. PACER answered");
  await press(dialog, "Save, 2 on");
  await closed();

  // A sign-in goes to the service's own page and comes back here.
  await press('[data-card="own"]', "Add");
  await fill("Name", "Research desk");
  await fill("Address", plan.signed);
  await (await visible(dialog + " input[value=sign_in]")).click();
  await fill("Its privacy policy", "https://research.example/privacy");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), press(dialog, "Check it")]);
  await shows(dialog, "It works. Research desk answered");
  check(!page.url().includes("code="), "nothing of the sign-in stays in the address");
  await press(dialog, "Cancel");
  await closed();

  // Who may use it, and its policy for later.
  await press('[data-connection="research-desk"]', "Edit");
  await shows(dialog, "Only these people");
  await shot("5-edit");
  await press(dialog, "Cancel");
  await closed();
  await press('[data-connection="research-desk"]', "Remove");
  await press(dialog, "Remove");
  await closed();
  await page.waitForFunction(() => !document.querySelector('[data-connection="research-desk"]'));
  await page.evaluate(() => scrollTo(0, 0));
  await shot("6-page", true);

  // ------------------------------------------------------------ AI Chat
  const box = "[data-chat-text]";
  const ask = async (text) => { await page.click(box); await page.keyboard.type(text); await page.keyboard.press("Enter"); };
  const last = ".pasu-chat-message.is-reply:last-of-type";
  const pick = async () => {
    await page.click("[data-chat-picker] .pasu-picker-trigger");
    await (await visible(`[data-chat-picker] ::-p-xpath(.//*[@role="option"][contains(normalize-space(), "practice-model")])`)).click();
  };
  await page.goto(plan.base + "/pasu?view=chat", { waitUntil: "networkidle0" });
  await visible(box);
  await pick();
  await shows("[data-chat-links-button]", "2 connections");
  await page.click("[data-chat-links-button]");
  await shows("[data-chat-links-panel]", "Office library");
  await shows("[data-chat-links-panel]", "Administrators can see what was sent.");
  await shot("7-in-this-chat");
  await page.keyboard.press("Escape");
  await ask("Does a landlord pay when a rotten tree falls on a tenant's car?");
  await shows(last, "Example v. Sample");
  await shows(last + " .pasu-step summary", "Office library: Search opinions");
  await page.click(last + " .pasu-step summary");
  await shows(last + " .pasu-step", "landlord duty rotten tree falls tenant car");
  await shot("8-answer");
  await page.click(last + " .pasu-step summary");

  // It costs money, so it asks, with the price on the button.
  await ask("Does Orchard have a federal case?");
  await shows(last + " .pasu-chat-offer", "PACER charges for this: $0.12");
  await shot("9-pacer-asks");
  await press(last + " .pasu-chat-offer", "Yes, for $0.12");
  await shows(last, "was filed in the Eastern District of Missouri");
  await shows(last + " .pasu-step summary", "$0.12");

  // It changes something outside, so it asks, and a no leaves it at that.
  await ask("Tell me when there is a new one.");
  await shows(last + " .pasu-chat-offer", "This changes something in Office library.");
  await press(last + " .pasu-chat-offer", "No");
  await shows(last + " .pasu-chat-offer", "You said no.");

  // In a client's chat the words are shown first, and can be changed. On a phone.
  await page.setViewport({ width: 390, height: 844, isMobile: true, hasTouch: true });
  await page.goto(plan.base + "/pasu?view=chat", { waitUntil: "networkidle0" });
  await page.click("[data-chat-matter-button]");
  await (await visible(`[data-chat-matter-list] ::-p-xpath(.//button[contains(normalize-space(), "Estate of Browser")])`)).click();
  await shows("[data-chat-matter-button]", "Estate of Browser");
  await pick();
  await page.click(box);
  await page.keyboard.type("Does a landlord pay when a rotten tree falls on a tenant's car?"); // on a phone, Enter starts a line
  await page.click("[data-chat-send]");
  await shows(last + " .pasu-chat-offer", "Look this up in Office library?");
  await fits("the card that asks");
  await shot("10-client-chat-phone");
  await press(last + " .pasu-chat-offer", "Change it");
  const words = await visible(last + ' textarea[data-name="query"]');
  await words.click({ clickCount: 3 });
  await words.type("landlord knew tree was rotten");
  await press(last + " .pasu-chat-offer", "Yes, look it up");
  await shows(last, "Example v. Sample");
  await page.click(last + " .pasu-step summary");
  await shows(last + " .pasu-step", "landlord knew tree was rotten");
  await fits("the answer");

  await page.goto(plan.base + "/admin?tab=connections", { waitUntil: "networkidle0" });
  await shows('[data-connection="pacer"]', "PACER billed $0.12 through Togavsu this quarter.");
  await fits("the page on a phone");
  await page.evaluate(() => document.querySelector("#connected").scrollIntoView());
  await shot("11-page-phone");
  await press('[data-connection="office-library"]', "See what was sent");
  await shows(dialog, "landlord knew tree was rotten");
  await shot("12-what-was-sent-phone");
} catch (e) {
  check(false, e.stack || e.message);
  try {
    const page = (await browser.pages()).pop();
    if (out) await page.screenshot({ path: path.join(out, "connections-failed.png") });
  } catch { /* the page is gone */ }
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
