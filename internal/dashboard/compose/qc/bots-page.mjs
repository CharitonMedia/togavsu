// The bots at the left of Pasu's pages in a real browser: the list beside the board, making
// one with a face, talking with it, giving it a picture, pausing it, a job that asks before it
// saves, and archiving, on a desktop and on a phone.
//
//   node bots-page.mjs plan.json [screenshot-folder]
//
// plan.json comes from TestBotsInBrowser: {base, cookies}. Exit 1 on any failed step.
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
function check(ok, what) {
  console.log((ok ? "ok   " : "FAIL ") + what);
  if (!ok) failed = true;
}

let page;
try {
  page = await browser.newPage();
  page.setDefaultTimeout(15000);
  await page.setViewport({ width: 1440, height: 900 });
  page.on("pageerror", (e) => check(false, "page error: " + e.message));
  page.on("console", (m) => { if (m.type() === "error") check(false, "console error: " + m.text()); });
  await page.setCookie(...plan.cookies.map((c) => ({ name: c.name, value: c.value, domain: base.hostname, path: "/", httpOnly: true })));
  const shot = async (name) => { if (out) await page.screenshot({ path: path.join(out, "bots-" + name + ".png") }); };
  const visible = (s) => page.waitForSelector(s, { visible: true });
  const shows = (s, text) => page.waitForFunction((q, t) => [...document.querySelectorAll(q)].some((n) => n.innerText.includes(t)), {}, s, text);
  const press = async (s, label) => (await visible(`${s} ::-p-xpath(.//button[contains(normalize-space(), "${label}")])`)).click();
  const width = (s) => page.$eval(s, (n) => Math.round(n.getBoundingClientRect().width));
  const sideways = () => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
  // Every face is drawn: a picture has loaded, and a drawing takes up room on the page.
  const faces = async (what) => {
    const empty = await page.$$eval("[data-rail-bots] .bot-face", (all) => all.filter((f) =>
      f.tagName === "IMG" ? !f.naturalWidth : [...f.querySelectorAll("use")].some((u) => !u.getBoundingClientRect().width)).length);
    check(!empty, what + ": every bot has its face");
  };
  const rail = "[data-pasu-rail]";
  const box = "[data-chat-text]";
  const bot = (name) => `${rail} ::-p-xpath(.//a[contains(@class, "pasu-rail-bot")][contains(., "${name}")])`;

  for (const view of ["my", "firm", "inbox", "bots", "chat"]) {
    await page.goto(plan.base + "/pasu?view=" + view, { waitUntil: "networkidle0" });
    await visible(bot("Scout"));
    await faces(view);
    const at = await page.evaluate(() => {
      const list = document.querySelector("[data-pasu-rail]").getBoundingClientRect();
      const work = document.querySelector(".pasu-body").getBoundingClientRect();
      return { beside: list.right <= work.left + 1, inView: list.left >= 0 && list.top < innerHeight / 2 };
    });
    check(at.beside && at.inView && (await sideways()) <= 0, view + ": the bots stand at the left, and nothing is cut off");
  }
  await page.goto(plan.base + "/pasu?view=my", { waitUntil: "networkidle0" });
  check((await width(rail)) > 200, "a wide window shows names beside the faces");
  await shot("1-board");
  await page.click("[data-rail-fold]");
  await page.waitForFunction((s) => document.querySelector(s).getBoundingClientRect().width < 120, {}, rail);
  await page.reload({ waitUntil: "networkidle0" });
  check((await width(rail)) < 120, "folding the list is remembered");
  await shot("2-folded");
  await page.click("[data-rail-fold]");

  // A new bot, dressed by hand.
  await page.click("[data-bot-new]");
  await visible("[data-bot-dialog][open]");
  await page.type("[data-bot-form] [name=name]", "Quill");
  await page.type("[data-bot-form] [name=role]", "Letters and memos");
  await page.type("[data-bot-form] [name=instructions]", "Keep letters under one page. Use plain words.");
  await page.click('[data-bot-form] label:has([name=shape][value="inkwell"])');
  await page.click('[data-bot-form] label:has([name=color][value="teal"])');
  check((await page.$eval("[data-bot-look] .bot-face", (f) => f.dataset.shape + " " + f.dataset.color)) === "inkwell teal", "the face shows as it is picked");
  check((await page.$$("[data-bot-form] [name=kind]")).length === 0, "only an administrator is offered a bot for the firm");
  await shot("3-new");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click(".bot-dialog-save")]);
  await visible(`${rail} a[aria-current]`);
  await shows("[data-chat-bot-head]", "Quill");
  await shows("[data-chat-greeting]", "What can Quill do for you?");
  check(await page.evaluate((s) => document.activeElement === document.querySelector(s), box), "its chat opens ready to type in");
  await shot("4-empty-chat");

  // It answers under its own name, and the list follows.
  if (!(await page.$eval("[data-chat-picker]", (n) => n.innerText)).includes("office-model")) {
    await page.click("[data-chat-picker] .pasu-picker-trigger");
    await (await visible('[data-chat-picker] ::-p-xpath(.//*[@role="option"][contains(normalize-space(), "office-model")])')).click();
  }
  await page.type(box, "Write to the client about Tuesday's hearing.");
  await page.keyboard.press("Enter");
  await shows(".pasu-rail-bot.is-working", "Working on it");
  await shows(".pasu-chat-message.is-reply header", "Quill");
  await shot("5-working");
  await page.waitForSelector(".pasu-chat-message.is-reply.is-complete .bot-face");
  await shows(`${rail} a[aria-current] .bot-line`, "Here is a short letter");
  check(!(await page.$(`${rail} .bot-badge`)), "an answer that was read on the page doesn't count as new");
  await shot("6-chat");

  // The other bots, and the chats without a bot, each keep their own.
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click(bot("Scout"))]);
  await shows("[data-chat-greeting]", "What can Scout do for you?");
  check(!(await page.$("[data-chat-list] button[data-conversation-id]")), "a chat with one bot isn't among another's");
  check(!(await page.$("[data-bot-edit]")), "a firm bot can't be changed by staff");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click(bot("Quill"))]);
  await shows(".pasu-chat-message", "Dear Ms. Example");
  check(true, "pressing a bot opens the last chat with it");

  // A picture instead of the drawing.
  await page.click("[data-bot-edit]");
  await visible("[data-bot-dialog][open]");
  const photo = path.join(path.dirname(process.argv[2]), "face.png");
  fs.writeFileSync(photo, await page.evaluate(() => {
    const c = document.createElement("canvas");
    c.width = 900; c.height = 600;
    const p = c.getContext("2d");
    p.fillStyle = "#335c4a"; p.fillRect(0, 0, 900, 600);
    p.fillStyle = "#f2d6a2"; p.beginPath(); p.arc(450, 300, 180, 0, 7); p.fill();
    return c.toDataURL("image/png").split(",")[1];
  }), "base64");
  await (await page.$("[data-bot-picture-file]")).uploadFile(photo);
  await visible("[data-bot-look] img.bot-face");
  await visible("[data-bot-picture-off]");
  await shot("7-picture");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click(".bot-dialog-save")]);
  await visible(`${rail} a[aria-current] img.bot-face`);
  await faces("after a picture was chosen");
  await shows(".pasu-chat-message", "Dear Ms. Example");

  // Paused, it can be read and not asked.
  await page.click("[data-bot-edit]");
  await visible("[data-bot-dialog][open]");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click("[data-bot-pause]")]);
  await shows("[data-chat-readonly]", "Quill is paused.");
  await shows(".pasu-chat-message", "Dear Ms. Example");
  check(!(await page.$eval("[data-chat-composer]", (n) => n.getClientRects().length)), "a paused bot isn't asked anything");
  await shot("8-paused");
  await page.click("[data-bot-edit]");
  await visible("[data-bot-dialog][open]");
  await shows("[data-bot-pause]", "Start again");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click("[data-bot-pause]")]);
  await visible(box);

  // A job, with what it writes kept as a note after a yes.
  const jobs = "[data-bot-runs]";
  await page.goto(plan.base + "/pasu?view=bots", { waitUntil: "networkidle0" });
  const pickBot = async (name) => {
    await page.select("[data-bot-pick]", await page.$$eval("[data-bot-pick] option", (all, n) => all.find((o) => o.text === n).value, name));
    await shows("[data-bot-about-title]", name);
  };
  await shows("[data-bot-runs-empty]", "Nothing yet.");
  await pickBot("Scout");
  check(await page.$eval("[data-bot-save-offer]", (n) => n.hidden), "a firm bot that staff may not let write offers no place to save");
  await pickBot("Quill");
  await page.type("[data-bot-run-input]", "Write down what we do before a hearing.");
  await page.click("[data-bot-run-save]");
  await page.type("[data-bot-save-name]", "Hearing steps");
  if (!(await page.$eval("[data-bot-picker]", (n) => n.innerText)).includes("office-model")) {
    await page.click("[data-bot-picker] .pasu-picker-trigger");
    await (await visible('[data-bot-picker] ::-p-xpath(.//*[@role="option"][contains(normalize-space(), "office-model")])')).click();
  }
  await shot("d-job");
  await page.click("[data-bot-run-submit]");
  await shows(jobs + " .is-awaiting_approval", "Quill wants to save this in your notes, as outputs/hearing-steps.md.");
  await shows(jobs + " .is-awaiting_approval .pasu-md ol", "Call the clerk");
  await shows(".pasu-rail-bot.is-asking", "Quill");
  check((await sideways()) <= 0, "a job that waits for a yes fits the page");
  await shot("e-job-asks");
  await press(jobs, "Yes, save it");
  await shows(jobs + " .is-complete .bots-state", "Done");
  await page.click("[data-bot-about] > summary");
  await shows("[data-bot-icm-list]", "outputs/hearing-steps.md");
  await shows("[data-bot-effective]", "It can save something in your notes, and only after you say yes.");
  await shot("f-about");

  // A bot that is archived leaves the list and can come back.
  page.once("dialog", (d) => d.accept());
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click(bot("Quill"))]);
  await page.click("[data-bot-edit]");
  await visible("[data-bot-dialog][open]");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click("[data-bot-archive-it]")]);
  check(!(await page.$(bot("Quill"))), "an archived bot leaves the list");
  await page.click("[data-bots-archived] > summary");
  await press("[data-bots-archived-list]", "Bring back");
  await visible(bot("Quill"));
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click(bot("Quill"))]);
  await shows(".pasu-chat-message", "Dear Ms. Example");
  check(true, "a bot that is brought back has its chats");

  if (out) {
    await page.emulateMediaFeatures([{ name: "prefers-color-scheme", value: "dark" }]);
    await page.evaluate(() => { document.documentElement.dataset.mode = "dark"; });
    await shot("9-dark");
    await page.emulateMediaFeatures([]);
  }

  // A phone: faces in a row on the board, and room for the chat inside one.
  await page.setViewport({ width: 390, height: 844, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
  await page.goto(plan.base + "/pasu?view=my", { waitUntil: "networkidle0" });
  await visible(bot("Scout"));
  check((await sideways()) <= 0 && (await page.$eval(rail, (n) => n.getBoundingClientRect().height)) < 140, "on a phone the bots are one low row");
  const small = await page.$$eval("[data-pasu-rail] a, [data-pasu-rail] button", (all) => all.map((b) => [b.getAttribute("aria-label") || b.innerText, b.getBoundingClientRect()]).filter(([, r]) => r.width && (r.height < 44 || r.width < 44)).map(([n]) => n));
  check(!small.length, "every bot is big enough for a finger: " + JSON.stringify(small));
  await shot("a-phone-board");
  await page.goto(plan.base + "/pasu?view=bots", { waitUntil: "networkidle0" });
  await shows(jobs, "Write down what we do before a hearing.");
  check((await sideways()) <= 0, "the jobs fit a phone");
  await shot("g-phone-jobs");
  await page.goto(plan.base + "/pasu?view=my", { waitUntil: "networkidle0" });
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.tap(bot("Quill"))]);
  await shows(".pasu-chat-message", "Dear Ms. Example");
  check(!(await page.$eval(rail, (n) => n.getClientRects().length)) && (await sideways()) <= 0, "inside a chat the row makes room");
  await shot("b-phone-chat");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.tap(".pasu-chat-back")]);
  await visible(bot("Scout"));
  check(true, "an arrow leads back to the bots");
  await page.tap("[data-bot-new]");
  await visible("[data-bot-dialog][open]");
  check((await sideways()) <= 0, "the box for a new bot fits a phone");
  await shot("c-phone-new");
} catch (e) {
  check(false, e.stack);
  if (out && page) await page.screenshot({ path: path.join(out, "bots-failed.png") }).catch(() => {});
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
