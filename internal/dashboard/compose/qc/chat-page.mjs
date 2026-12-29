// AI Chat in a real browser: it opens ready to type in, sends, draws the reply, stops one,
// and keeps, finds, renames, deletes and restores chats, on a desktop and on a phone.
//
//   node chat-page.mjs plan.json [screenshot-folder]
//
// plan.json comes from TestChatPageInBrowser: {base, cookies, matter}. Exit 1 on any failed step.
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
  // Chrome's own stand-in for a microphone beeps, and says yes to the page.
  args: ["--no-sandbox", "--disable-gpu", "--font-render-hinting=none", "--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream"],
});
let failed = false;
function check(ok, what) {
  console.log((ok ? "ok   " : "FAIL ") + what);
  if (!ok) failed = true;
}

try {
  const page = await browser.newPage();
  page.setDefaultTimeout(15000);
  await page.setViewport({ width: 1366, height: 900 });
  page.on("pageerror", (e) => check(false, "page error: " + e.message));
  let refusal = false; // an answer that says no is expected, and Chrome logs it
  page.on("console", (m) => { if (m.type() === "error" && !(refusal && m.text().includes("status of 409"))) check(false, "console error: " + m.text()); });
  await page.setCookie(...plan.cookies.map((c) => ({ name: c.name, value: c.value, domain: base.hostname, path: "/", httpOnly: true })));
  const shot = async (name) => { if (out) await page.screenshot({ path: path.join(out, "chat-page-" + name + ".png") }); };
  const visible = (s) => page.waitForSelector(s, { visible: true });
  const shows = (s, text) => page.waitForFunction((q, t) => [...document.querySelectorAll(q)].some((n) => n.innerText.includes(t)), {}, s, text);
  const press = async (s, label) => {
    for (let again = 3; ; again--) {
      const button = await visible(`${s} ::-p-xpath(.//button[contains(normalize-space(), "${label}")])`);
      // A list can be drawn again between finding a button and pressing it.
      try { return await button.click(); } catch (e) { if (!again) throw e; }
    }
  };
  const box = "[data-chat-text]";
  const replies = (n) => page.waitForFunction((want) => document.querySelectorAll(".pasu-chat-message.is-reply.is-complete").length === want, {}, n);
  // fits says whether the page keeps to the window: no scrolling sideways, and the box in view.
  const fits = async (what) => {
    const at = await page.evaluate(() => {
      const box = document.querySelector("[data-chat-composer]").getBoundingClientRect();
      const bar = document.querySelector(".tabbar");
      const floor = bar && getComputedStyle(bar).display !== "none" ? bar.getBoundingClientRect().top : innerHeight;
      const area = document.querySelector(".area-pasu");
      return { stretched: area.scrollHeight - area.clientHeight, wide: document.documentElement.scrollWidth - innerWidth, bottom: Math.round(floor - box.bottom), top: Math.round(box.top) };
    });
    check(at.stretched <= 0 && at.wide <= 0 && at.bottom >= 0 && at.top > 0, what + " fits the window: " + JSON.stringify(at));
  };

  await page.goto(plan.base + "/pasu?view=chat", { waitUntil: "networkidle0" });
  await visible(box);
  check(await page.evaluate((s) => document.activeElement === document.querySelector(s), box), "the page opens with the box ready to type in");
  await shows("[data-chat-greeting]", "Hello, ");
  await fits("a new chat");
  await shot("1-new");

  // The matter is chosen before the first message. This model isn't cleared for client files.
  await page.click("[data-chat-matter-button]");
  await shows("[data-chat-matter-list]", "Estate of Browser");
  await shot("2-matter");
  await press("[data-chat-matter-list]", "Estate of Browser");
  await shows("[data-chat-matter-button]", "Estate of Browser");
  await page.click("[data-chat-matter-button]");
  await press("[data-chat-matter-list]", "Office");
  await shows("[data-chat-matter-button]", "Office");

  await page.click("[data-chat-picker] .pasu-picker-trigger");
  const model = async (name) => (await visible(`[data-chat-picker] ::-p-xpath(.//*[@role="option"][contains(normalize-space(), "${name}")])`)).click();
  await model("office-model");
  await page.click(box);
  await page.keyboard.type("What does a pour-over will need");
  await page.keyboard.down("Shift");
  await page.keyboard.press("Enter");
  await page.keyboard.up("Shift");
  await page.keyboard.type("in Missouri?");
  check((await page.$eval(box, (n) => n.value)) === "What does a pour-over will need\nin Missouri?", "Shift and Enter start a new line");
  await page.keyboard.press("Enter");
  check((await page.$eval(box, (n) => n.value)) === "", "Enter sends, and the box is empty at once");
  await shows(".pasu-chat-message.is-user", "in Missouri?");
  await shows(".pasu-chat-message.is-pending .pasu-md strong", "signed like any other will");
  check(!(await page.$(".pasu-md table")), "the reply shows as it is written");
  await replies(1);
  check((await page.$$(".pasu-md table tbody tr")).length === 3 && (await page.$$(".pasu-md ol > li")).length === 3, "the reply's table and list are drawn");
  await shows("[data-chat-list] [aria-current]", "What does a pour-over will need in Missouri?");
  check(new URL(page.url()).searchParams.has("conversation"), "the address keeps the open chat");
  await page.type(box, "Thanks. Who can be a witness?");
  await page.keyboard.press("Enter");
  await replies(2);
  await page.waitForFunction(() => { const s = document.querySelector("[data-chat-scroll]"); return s.scrollHeight - s.scrollTop - s.clientHeight < 80; });
  check(true, "the newest reply is in view");
  await fits("a long chat");
  await page.$eval("[data-chat-scroll]", (s) => { s.scrollTop = 0; });
  await visible("[data-chat-down]");
  await shot("3-chat");

  // A reply that takes long can be stopped, and what is written meanwhile stays.
  await page.type(box, "Write me a very long memo");
  await page.keyboard.press("Enter");
  await shows(".pasu-chat-message.is-pending", "MEMORANDUM begins");
  await page.type(box, "Actually, a short one");
  await page.click("[data-chat-stop]");
  await shows(".pasu-chat-message.is-cancelled", "Stopped.");
  await shows(".pasu-chat-message.is-cancelled", "MEMORANDUM begins");
  check((await page.$eval(box, (n) => n.value)) === "Actually, a short one", "the next message is still in the box");
  await page.reload({ waitUntil: "networkidle0" });
  await shows(".pasu-chat-message", "in Missouri?");
  await page.waitForFunction((s) => document.querySelector(s).value === "Actually, a short one", {}, box);
  check(true, "a reload comes back to the chat and its draft");

  await page.click("[data-chat-menu]");
  await shot("4-menu");
  await press("[role=menu]", "Rename");
  const name = await visible("[data-chat-rename-text]");
  await name.click({ clickCount: 3 });
  await page.keyboard.type("Pour-over wills");
  await press("[data-chat-rename]", "Save");
  await shows("[data-chat-list] [aria-current]", "Pour-over wills");
  for (const [item, dialog] of [["Share with colleagues", "share"], ["File the transcript", "filing"], ["Link a board task", "tasklink"]]) {
    await page.click("[data-chat-menu]");
    await press("[role=menu]", item);
    await visible(`[data-chat-dialog="${dialog}"][open] form`);
    if (dialog === "share") await shot("5-share");
    await press(`[data-chat-dialog="${dialog}"]`, "Done");
  }
  check(true, "sharing, filing and task links open from the menu");

  await page.click("[data-chat-new]");
  await page.waitForFunction((s) => document.querySelector("[data-pasu-chat]").dataset.chatState === "new" && document.activeElement === document.querySelector(s), {}, box);
  check(!(await page.$(".pasu-chat-message")), "New chat is empty and ready to type in");
  await page.type("[data-chat-search]", "witnesses notary");
  await page.waitForFunction(() => document.querySelectorAll("[data-chat-list] button[data-conversation-id]").length === 1);
  await page.$eval("[data-chat-search]", (n) => { n.value = "zebra"; n.dispatchEvent(new Event("input", { bubbles: true })); });
  await shows("[data-chat-list-empty]", "No chat matches.");
  await page.$eval("[data-chat-search]", (n) => { n.value = ""; n.dispatchEvent(new Event("input", { bubbles: true })); });
  await visible("[data-chat-list] button[data-conversation-id]");
  check(true, "a search finds a chat by what was said in it");

  await page.hover(".pasu-chat-item");
  await page.click(".pasu-chat-item .pasu-chat-tool");
  await press("[role=menu]", "Delete");
  await shows(".pasu-chat-toast", "The chat is in the trash.");
  check(!(await page.$("[data-chat-list] button[data-conversation-id]")), "a deleted chat leaves the list");
  await page.click("[data-chat-trash]");
  await shows("[data-chat-list]", "Pour-over wills");
  await shot("6-trash");
  await page.click("[data-chat-trash]");
  await press(".pasu-chat-toast", "Undo");
  await shows(".pasu-chat-message", "in Missouri?");
  check(true, "Undo brings the chat back");

  // The panel: what the model is told, and only the settings that it takes.
  await page.click("[data-chat-controls-open]");
  await visible("[data-chat-controls]");
  await shows("[data-controls-settings]", "Temperature");
  await shows("[data-controls-says]", "Nobody has written one");
  await page.type("[data-controls-prompt]", "Answer for a Missouri estate lawyer.");
  await shows("[data-controls-says]", "This chat's own words apply");
  await press('[data-kind="temperature"]', "Default");
  await page.$eval('[data-kind="temperature"] input[type=number]', (n) => { n.value = "0.2"; n.dispatchEvent(new Event("input", { bubbles: true })); });
  await shows("[data-controls-status]", "Saved.");
  check((await page.$eval('[data-kind="temperature"] input[type=range]', (n) => n.value)) === "0.2", "the slider follows the number");
  await shot("7-controls");
  await page.type(box, "Who signs first?");
  await page.keyboard.press("Enter");
  await replies(3);
  await press("[data-chat-controls]", "Use this for all my chats");
  await shows("[data-controls-status]", "Saved as your default.");
  await page.click("[data-chat-new]");
  await shows("[data-controls-says]", "Your default applies");
  await fits("a chat beside its controls");
  await page.click("[data-chat-controls-close]");
  await page.click("[data-chat-list] button[data-conversation-id]");
  await shows(".pasu-chat-message", "in Missouri?");

  await page.click("[data-chat-side-close]");
  await page.waitForFunction(() => getComputedStyle(document.querySelector("[data-chat-side]")).display === "none");
  await shot("7-list-closed");
  await page.click("[data-chat-side-open]");
  await visible("[data-chat-side]");

  // A file goes with a message, and the page says whose it is.
  const lease = path.join(path.dirname(process.argv[2]), "Lease.txt");
  fs.writeFileSync(lease, "Made-up lease. The rent is 912 dollars a month.");
  const empty = () => page.$eval(box, (n) => { n.value = ""; n.dispatchEvent(new Event("input", { bubbles: true })); });
  await page.click("[data-chat-add]");
  await shows("[role=menu]", "Saved prompts");
  await page.keyboard.press("Escape");
  await (await page.$("[data-files-input]")).uploadFile(lease);
  await shows("[data-files-list]", "Lease.txt");
  await page.waitForFunction(() => !document.querySelector("[data-files-list] small"));
  await empty();
  await page.type(box, "What is the rent?");
  await shows("[data-chat-blocked]", "office-model may not read client files, and every file counts as one.");
  check(await page.$eval("[data-chat-send]", (b) => b.disabled), "a file is held back from a model that may not read client files");
  await shot("a-file-held");
  await page.click("[data-chat-picker] .pasu-picker-trigger");
  await shows("[data-chat-picker]", "isn't allowed to read client files, so it's left out here.");
  await shot("a-file-models");
  await model("client-model");
  await page.waitForFunction(() => document.querySelector("[data-chat-blocked]").hidden);
  await page.click(box);
  await shot("a-file");
  await page.keyboard.press("Enter");
  await replies(4);
  await shows(".pasu-chat-attachment a", "Lease.txt");
  check(!(await page.$("[data-files-list] li")), "a file goes with a message");

  // Other words for an earlier message, and another answer to the same one.
  const last = async (label) => {
    // When an answer has just ended, its buttons are drawn again and the page scrolls down to it. A
    // press before that is over can land on an earlier answer, so this waits until the button
    // stands still and is what the pointer would hit.
    for (let turn = 1; ; turn++) {
      try {
        const all = await page.$$(`.pasu-chat-message [aria-label="${label}"]`);
        const button = all[all.length - 1];
        await button.hover();
        const ready = await button.evaluate((b) => new Promise((ok) => {
          let was = NaN, still = 0, frames = 0;
          const look = () => {
            const at = b.getBoundingClientRect();
            const hit = document.elementFromPoint(at.x + at.width / 2, at.y + at.height / 2);
            still = at.top === was && b.contains(hit) ? still + 1 : 0;
            was = at.top;
            if (!b.isConnected || still === 10 || ++frames === 300) ok(still === 10);
            else requestAnimationFrame(look);
          };
          look();
        }));
        if (!ready) throw new Error("the button was detached or never stood still");
        await button.click();
        return;
      } catch (err) {
        if (turn === 3 || !/detached/.test(String(err))) throw err;
      }
    }
  };
  await last("Edit and send again");
  const rewrite = await visible(".pasu-chat-edit textarea");
  await rewrite.click({ clickCount: 3 });
  await page.keyboard.type("What is the rent for a year?");
  await shot("b-edit");
  await press(".pasu-chat-edit", "Send");
  await shows(".pasu-chat-old", "Earlier version, 2 messages");
  await replies(4);
  check(!(await page.$(".pasu-chat-edit")), "an edited message is sent again");
  await last("Ask for another answer");
  await press("[role=menu]", "Same model");
  await page.waitForFunction(() => document.querySelectorAll(".pasu-chat-old").length === 2);
  await replies(4);
  await last("How this was answered");
  await shows(".pasu-chat-route", "asked again");
  await page.click(".pasu-chat-old button");
  await shows(".pasu-chat-message.is-replaced", "What is the rent?");
  await shot("c-earlier");
  await page.click(".pasu-chat-old button");
  check(true, "another answer takes the place of the last, which can still be read");

  // Pins and folders.
  await page.click("[data-chat-menu]");
  await press("[role=menu]", "Pin");
  await page.waitForFunction(() => document.querySelector("[data-chat-list]").innerText.toLowerCase().startsWith("pinned"));
  await page.evaluate(async () => {
    const headers = { "Content-Type": "application/json", "X-CSRF-Token": document.querySelector('meta[name="csrf-token"]').content };
    const at = "/api/v1/pasu/chat/conversations";
    for (const [title, folder] of [["Trust funding steps", "Estate plans"], ["Letter about the deed", "Estate plans"], ["Parenting plan terms", "Family law"]]) {
      const made = await (await fetch(at, { method: "POST", headers, body: "{}" })).json();
      await fetch(at + "/" + made.id, { method: "PATCH", headers, body: JSON.stringify({ version: made.version, title, folder }) });
    }
  });
  await page.click("[data-chat-refresh]");
  await press("[data-chat-list]", "Estate plans");
  await shows(".pasu-chat-item.is-inside", "Trust funding steps");
  await shot("d-folders");
  await page.hover(".pasu-chat-item.is-inside");
  await page.click(".pasu-chat-item.is-inside .pasu-chat-tool");
  await press("[role=menu]", "Move to a folder");
  await press("[data-chat-folder-list]", "Family law");
  await page.waitForFunction(() => document.querySelectorAll(".pasu-chat-item.is-inside").length === 1);
  check(true, "chats are pinned, and kept in folders");

  // A saved prompt is written once and used from the box.
  await empty();
  await page.click("[data-chat-add]");
  await press("[role=menu]", "Saved prompts");
  await press('[data-chat-dialog="prompts"]', "New prompt");
  await page.type("[data-prompts-title]", "Client letter");
  await page.type("[data-prompts-text]", "Write a short letter to the client, in plain words, about ");
  await press("[data-prompts-form]", "Save");
  await shows("[data-prompts-list]", "Client letter");
  await shot("e-prompts");
  await press('[data-chat-dialog="prompts"]', "Close");
  await page.type(box, "/");
  await visible('[data-chat-dialog="prompts"][open]');
  await press("[data-prompts-list]", "Client letter");
  check((await page.$eval(box, (n) => n.value)).startsWith("Write a short letter"), "a slash finds a saved prompt");
  await fits("a chat with folders and files");

  // Talking instead of typing: the words come into the box, and nothing is sent.
  await page.click("[data-chat-new]");
  await page.waitForFunction(() => document.querySelector("[data-pasu-chat]").dataset.chatState === "new");
  await empty();
  const voice = "[data-chat-voice]", mic = "[data-chat-mic]";
  const quiet = () => page.waitForFunction((s) => document.querySelector(s).hidden, {}, voice);
  const holds = (text) => page.waitForFunction((s, t) => document.querySelector(s).value.includes(t), {}, box, text);
  const messages = () => page.$$eval(".pasu-chat-message", (all) => all.length);
  const talk = async () => {
    await page.click(mic);
    await shows(voice, "Listening");
    await page.waitForFunction(() => document.querySelector("[data-voice-time]").textContent === "0:02");
  };
  await page.type(box, "For this week:");
  await talk();
  check(await page.$eval("[data-chat-send]", (b) => b.disabled), "nothing can be sent while somebody talks");
  await page.waitForFunction(() => [...document.querySelectorAll("[data-voice-level] i")].some((i) => Number(i.style.getPropertyValue("--level")) > 0.05), { polling: 50 });
  check(true, "the page shows that the microphone hears something");
  await fits("a chat that listens");
  await shot("v-talk");
  await press(voice, "Done");
  await holds("For this week: Call the clerk about the Miller hearing");
  await quiet();
  check(!(await messages()) && !(await page.$eval("[data-chat-send]", (b) => b.disabled)), "the words wait in the box to be fixed and sent");
  await fits("the words of a voice");
  await shot("v-words");
  refusal = true;
  await talk();
  await page.click(mic); // the microphone ends it too
  await shows(voice, "Your recording is still here.");
  refusal = false;
  await shot("v-again");
  await press(voice, "Try again");
  await holds("by Friday. And book the conference room for Thursday.");
  await quiet();
  await talk();
  await press(voice, "Cancel");
  await quiet();
  check(!(await page.$eval(box, (n) => n.value)).includes("undefined"), "Cancel sends no recording and leaves the box alone");
  // Words never land in another chat by themselves, not even in the next new one.
  const before = await page.$eval(box, (n) => n.value);
  await talk();
  await page.click("[data-chat-new]");
  await page.waitForFunction((s) => document.activeElement === document.querySelector(s), {}, box);
  await press(voice, "Done");
  await shows(voice, "You said this in another chat");
  check((await page.$eval(box, (n) => n.value)) === before, "what was said in one new chat isn't typed into the next");
  await press(voice, "Throw it away");
  await quiet();
  // This connection isn't cleared for client files.
  await page.click("[data-chat-matter-button]");
  await press("[data-chat-matter-list]", "Estate of Browser");
  await shows("[data-chat-matter-button]", "Estate of Browser");
  await page.click(mic);
  await shows("[data-pasu-chat]", "Office speech may not read client files, so voice typing is off in this chat.");
  await quiet();
  await shot("v-client");
  await page.click("[data-chat-matter-button]");
  await press("[data-chat-matter-list]", "Office");
  await shows("[data-chat-matter-button]", "Office");
  await empty();
  await page.click("[data-chat-list] button[data-conversation-id]");
  await shows(".pasu-chat-message", "in Missouri?");

  if (out) {
    await page.emulateMediaFeatures([{ name: "prefers-color-scheme", value: "dark" }]);
    await page.evaluate(() => { document.documentElement.dataset.mode = "dark"; });
    await shot("8-dark");
    await page.emulateMediaFeatures([]);
  }

  // A phone.
  await page.setViewport({ width: 390, height: 844, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
  await page.goto(plan.base + "/pasu?view=chat", { waitUntil: "networkidle0" });
  await visible(box);
  await fits("a new chat on a phone");
  await shot("9-phone-new");
  await page.tap(mic);
  await shows(voice, "Listening");
  await fits("a phone that listens");
  await shot("9-phone-talk");
  await page.tap("[data-voice-drop]");
  await quiet();
  await page.tap("[data-chat-side-open]");
  await page.waitForFunction(() => document.querySelector("[data-chat-side]").getBoundingClientRect().left === 0);
  await shot("9-phone-list");
  await page.tap("[data-chat-list] button[data-conversation-id]");
  await shows(".pasu-chat-message", "in Missouri?");
  await page.waitForFunction(() => document.querySelector("[data-chat-side]").getBoundingClientRect().right <= 0);
  await fits("a chat on a phone");
  const small = await page.$$eval(".pasu-chat-main button, .pasu-chat-main select", (all) => all.map((b) => [b.getAttribute("aria-label") || b.innerText, b.getBoundingClientRect()]).filter(([, r]) => r.width && r.height < 44).map(([n]) => n));
  check(!small.length, "every control is big enough for a finger: " + JSON.stringify(small));
  await page.$eval("[data-chat-scroll]", (s) => { s.scrollTop = 0; });
  await shot("9-phone-chat");
  await page.tap("[data-chat-controls-open]");
  await shows("[data-controls-settings]", "Temperature");
  await shot("9-phone-controls");
  await page.tap("[data-chat-controls-close]");
  await page.type(box, "One line");
  await page.keyboard.press("Enter");
  check((await page.$eval(box, (n) => n.value)).endsWith("One line\n"), "Enter starts a line on a phone");
  await page.tap("[data-chat-send]");
  await replies(5);
  check(true, "the button sends on a phone");
} catch (e) {
  check(false, e.stack || String(e));
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
