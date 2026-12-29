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
  // tidy finds what a look at the page would: words that run out of their box, and parts beside
  // or under one another that overlap.
  const tidy = async (scope, what) => {
    const wrong = await page.evaluate((q) => {
      const out = [], root = document.querySelector(q);
      const name = (n) => n.tagName.toLowerCase() + (typeof n.className === "string" && n.className ? "." + n.className.split(" ")[0] : "") + " " + (n.innerText || n.value || "").trim().slice(0, 24);
      const seen = (n) => n.getClientRects().length && getComputedStyle(n).visibility !== "hidden" && getComputedStyle(n).opacity !== "0" && !n.closest(".visually-hidden") && !["absolute", "fixed", "sticky"].includes(getComputedStyle(n).position);
      for (const n of root.querySelectorAll("*")) {
        if (n.closest("svg, option, .pasu-md") || !n.getClientRects().length) continue;
        if (n.closest("[hidden]")) out.push("hidden, but on view: " + name(n));
        if (!seen(n)) continue;
        const style = getComputedStyle(n);
        if (style.overflowX === "visible" && style.display !== "inline" && n.scrollWidth > n.clientWidth + 2 && n.clientWidth) out.push("runs out: " + name(n));
        const kids = [...n.children].filter((k) => seen(k) && getComputedStyle(k).display !== "inline" && !k.closest("svg"));
        for (let i = 1; i < kids.length; i++) {
          const a = kids[i - 1].getBoundingClientRect(), b = kids[i].getBoundingClientRect();
          const w = Math.min(a.right, b.right) - Math.max(a.left, b.left), h = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
          if (w > 2 && h > 2) out.push("overlap: " + name(kids[i - 1]) + " and " + name(kids[i]));
        }
      }
      return out.slice(0, 8);
    }, scope);
    check(!wrong.length, what + " is tidy" + (wrong.length ? ": " + JSON.stringify(wrong) : ""));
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
  await tidy("[data-pasu-rail]", "the list of bots");
  await page.click("[data-rail-fold]");
  await page.waitForFunction((s) => document.querySelector(s).getBoundingClientRect().width < 120, {}, rail);
  await page.reload({ waitUntil: "networkidle0" });
  check((await width(rail)) < 120, "folding the list is remembered");
  await shot("2-folded");
  await tidy("[data-pasu-rail]", "the folded list");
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
  check(!(await page.$$eval("[data-bot-dialog] [hidden]", (all) => all.filter((n) => n.getClientRects().length).length)), "what the box hides is out of sight");
  await shot("3-new");
  await tidy("[data-bot-dialog]", "the box for a new bot");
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
  await tidy("[data-pasu-chat]", "a chat with a bot");

  // It offers a task. Nothing is on the board before the yes, and undo takes it back.
  await page.type(box, "Put the call on my list.");
  await page.keyboard.press("Enter");
  await shows(".pasu-chat-offer.is-open", "Call the client about Tuesday");
  check(!(await page.$eval("[data-chat-scroll]", (n) => n.innerText)).includes("add_task"), "what the model wrote for Togavsu isn't on the page");
  await shot("h-offer");
  await tidy("[data-pasu-chat]", "an offer");
  await press(".pasu-chat-offer", "Yes, add it");
  await shows(".pasu-chat-offer.is-done", "It is on your board.");
  const tasks = () => page.evaluate(async () => (await (await fetch("/api/v1/pasu/tasks?scope=mine")).json()).data.filter((t) => t.title === "Call the client about Tuesday").map((t) => t.state + " " + t.due_on).join());
  check((await tasks()) === "open 2027-01-15", "a yes puts the task on the board");
  await press(".pasu-chat-offer", "Undo");
  await shows(".pasu-chat-offer.is-undone", "Taken back.");
  check((await tasks()) === "waived 2027-01-15", "undo takes the task back");

  // A list that somebody talked through becomes one card each, with one yes for what is left.
  await page.type(box, "Everything on my mind: call the clerk about Miller, two certified copies of the deed, Mrs. Avery's letter by Friday, the conference room, and that thing with the roof.");
  await page.keyboard.press("Enter");
  await shows(".pasu-chat-offer.is-open", "Ask about the thing with the roof");
  await shows(".pasu-chat-offer-all", "Yes to all 5");
  await tidy("[data-pasu-chat]", "a list of offers");
  await shot("h-offers");
  await press(".pasu-chat-offer.is-open", "No");
  await shows(".pasu-chat-offer-all", "Yes to all 4");
  await press(".pasu-chat-offer-all", "Yes to all 4");
  await page.waitForFunction(() => document.querySelectorAll(".pasu-chat-offer.is-done").length === 4 && !document.querySelector(".pasu-chat-offer-all"));
  const listed = await page.evaluate(async () => (await (await fetch("/api/v1/pasu/tasks?scope=mine")).json()).data.map((t) => t.title));
  check(listed.includes("Ask about the thing with the roof") && !listed.includes("Call the clerk about the Miller hearing"), "one yes puts the rest of the list on the board: " + JSON.stringify(listed));
  await shot("h-offers-done");

  // The other bots, and the chats without a bot, each keep their own.
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click(bot("Scout"))]);
  await shows("[data-chat-greeting]", "What can Scout do for you?");
  check(!(await page.$("[data-chat-list] button[data-conversation-id]")), "a chat with one bot isn't among another's");
  check(!(await page.$("[data-bot-edit]")), "a firm bot can't be changed by staff");
  await page.type(box, "For Scout alone");
  await page.goto(plan.base + "/pasu?view=chat", { waitUntil: "networkidle0" });
  check((await page.$eval(box, (n) => n.value)) === "", "words begun for one bot don't show up in another chat");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click(bot("Scout"))]);
  check((await page.$eval(box, (n) => n.value)) === "For Scout alone", "and they still wait where they were begun");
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
  await tidy("[data-pasu-bots]", "the page for jobs");
  await page.click("[data-bot-run-submit]");
  await shows(jobs + " .is-awaiting_approval", "Quill wants to save this in your notes, as outputs/hearing-steps.md.");
  await shows(jobs + " .is-awaiting_approval .pasu-md ol", "Call the clerk");
  await shows(".pasu-rail-bot.is-asking", "Quill");
  check((await sideways()) <= 0, "a job that waits for a yes fits the page");
  await shot("e-job-asks");
  await tidy("[data-pasu-bots]", "a job that waits for a yes");
  await press(jobs, "Yes, save it");
  await shows(jobs + " .is-complete .bots-state", "Done");
  await page.click("[data-bot-about] > summary");
  await shows("[data-bot-effective]", "It can save something in your notes and the matter's notes, and only after you say yes.");
  await shot("f-about");
  await tidy("[data-pasu-bots]", "what a bot knows");

  // Notes can be read, changed, and brought back.
  const notes = "[data-bot-icm-list]";
  await page.click("[data-bot-notes] > summary");
  await shows(notes, "hearing steps");
  await press(notes + " li:first-child", "Write it");
  await page.type(notes + " textarea", "Hearings are on Tuesdays.");
  await press(notes, "Save");
  await shows(notes + " li:first-child .pasu-md", "Hearings are on Tuesdays.");
  await press(notes + " li:first-child", "Change");
  await page.type(notes + " textarea", " Always.");
  await press(notes, "Save");
  await shows(notes + " li:first-child .pasu-md", "Always.");
  await page.click(notes + " li:first-child details > summary");
  await shot("i-notes");
  await tidy("[data-pasu-bots]", "the notes");
  await press(notes + " li:first-child", "Go back to this");
  await page.waitForFunction((q) => { const n = document.querySelector(q + " li:first-child > .pasu-md"); return n && n.innerText.trim() === "Hearings are on Tuesdays."; }, {}, notes);
  check(true, "a note goes back to what it was");

  // A regular job: allowed first, then set up, done now, paused, changed and deleted.
  const regular = "[data-bots-regular]";
  await page.type("[data-bot-run-input]", "Tell me what to get ready.");
  await page.select("[data-bot-every]", "week");
  await page.select("[data-bot-weekday]", "3");
  await page.select("[data-bot-tell]", "needed");
  await shows("[data-bot-grant]", "Quill may not work by itself yet.");
  await tidy("[data-pasu-bots]", "a regular job being set up");
  await press("[data-bot-grant]", "Allow it");
  await page.waitForFunction(() => document.querySelector("[data-bot-grant]").hidden);
  await shot("j-regular-new");
  await page.click("[data-bot-run-submit]");
  await shows(regular, "Every Wednesday at 7:30");
  await shows("[data-bots-notice]", "Quill does this every Wednesday at 7:30");
  await tidy("[data-pasu-bots]", "a regular job");
  await shot("k-regular");
  await press(regular, "Do it now");
  await shows(jobs + " li:first-child", "Tell me what to get ready.");
  await press(regular, "Pause");
  await shows(regular + " .bots-state", "Paused");
  await press(regular, "Change");
  await shows("[data-bot-run-submit]", "Save");
  check(await page.$eval("[data-bot-weekday]", (n) => n.value) === "3" && await page.$eval("[data-bot-run-input]", (n) => n.value) === "Tell me what to get ready.", "a regular job comes back into the form as it was");
  await page.select("[data-bot-every]", "weekday");
  await page.click("[data-bot-run-submit]");
  await shows(regular + " .bots-state", "Every weekday at 7:30");
  page.once("dialog", (d) => d.accept());
  await press(regular, "Delete");
  await page.waitForFunction((q) => document.querySelector(q).hidden, {}, regular);
  check(true, "a regular job can be paused, changed and deleted");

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

  // A ready-made bot fills the box, and one with a regular job goes on to set it up.
  await page.click("[data-bot-new]");
  await visible("[data-bot-dialog][open]");
  await page.select("[data-bot-ready]", "estate");
  check(await page.$eval('[data-bot-form] [name="name"]', (n) => n.value) === "Estate planning", "a ready-made bot fills the box");
  await page.select("[data-bot-ready]", "planner");
  await tidy("[data-bot-dialog]", "the box with a ready-made bot");
  await shot("l-ready");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.click(".bot-dialog-save")]);
  await visible(bot("Planner"));
  await shows("[data-bots-notice]", "Planner is ready");
  await shows("[data-bot-grant]", "Planner may not work by itself yet.");
  check(await page.$eval("[data-bot-every]", (n) => n.value) === "weekday" && await page.$eval("[data-bot-sees]", (n) => n.value) === "7", "its regular job stands in the form");
  await shot("m-ready-job");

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
  await tidy("[data-pasu-rail]", "the row of bots on a phone");
  await page.goto(plan.base + "/pasu?view=bots", { waitUntil: "networkidle0" });
  await shows(jobs, "Write down what we do before a hearing.");
  check((await sideways()) <= 0, "the jobs fit a phone");
  await shot("g-phone-jobs");
  await tidy("[data-pasu-bots]", "the jobs on a phone");
  await page.goto(plan.base + "/pasu?view=my", { waitUntil: "networkidle0" });
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.tap(bot("Quill"))]);
  await shows(".pasu-chat-message", "Dear Ms. Example");
  check(!(await page.$eval(rail, (n) => n.getClientRects().length)) && (await sideways()) <= 0, "inside a chat the row makes room");
  await shot("b-phone-chat");
  await tidy("[data-pasu-chat]", "a chat with a bot on a phone");
  await Promise.all([page.waitForNavigation({ waitUntil: "networkidle0" }), page.tap(".pasu-chat-back")]);
  await visible(bot("Scout"));
  check(true, "an arrow leads back to the bots");
  await page.tap("[data-bot-new]");
  await visible("[data-bot-dialog][open]");
  check((await sideways()) <= 0, "the box for a new bot fits a phone");
  await shot("c-phone-new");
  await tidy("[data-bot-dialog]", "the box on a phone");
} catch (e) {
  check(false, e.stack);
  if (out && page) await page.screenshot({ path: path.join(out, "bots-failed.png") }).catch(() => {});
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
