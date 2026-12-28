// The AI screen in a real browser: sign in to Gemini, use a key, bring in OpenCode's local
// models, choose which model does what, rename and disconnect.
//
//   node ai-setup.mjs plan.json [screenshot-folder]
//
// plan.json comes from TestAISetupInBrowser: {base, cookies, google, opencode, address, key}.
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
  const shot = async (name, whole = true) => { if (out) await page.screenshot({ path: path.join(out, "ai-" + name + ".png"), fullPage: whole }); };
  const dialog = "[data-ai-dialog][open]";
  const press = async (within, label) => {
    const button = await page.waitForSelector(`${within} ::-p-xpath(.//button[normalize-space()="${label}"])`, { visible: true });
    await button.click();
  };
  const shows = (within, text) => page.waitForFunction((s, t) => [...document.querySelectorAll(s)].some((n) => n.innerText.includes(t)), {}, within, text);
  const card = (id) => `[data-card="${id}"]`;
  // manage opens a connection's menu and presses one of its choices.
  const manage = async (name, label) => {
    const row = `[data-connection="${(await connection(name)).id}"]`;
    await page.click(row + " .ai-menu > summary");
    if (label === "Rename") await shot("7-menu", false);
    await press(row + " .ai-menu", label);
  };
  const connection = (name) => page.evaluate((n) => {
    const row = [...document.querySelectorAll("[data-ai-connected] > li")].find((li) => li.querySelector(".ai-name").textContent === n);
    return row ? { id: row.dataset.connection, text: row.innerText, files: row.querySelector("input[type=checkbox]").checked } : null;
  }, name);
  // choose opens a job's picker, finds the model by typing, and presses it.
  const choose = async (job, search, option) => {
    const row = `[data-job="${job}"]`;
    await (await page.waitForSelector(row + " .pasu-picker-trigger", { visible: true })).click();
    await page.waitForSelector(row + " [role=option]", { visible: true });
    await page.type(row + " .pasu-picker-filter", search);
    const found = await page.$$eval(row + " [role=option]", (all) => all.map((o) => o.textContent.trim()));
    check(found.length === 1 && found[0].includes(option), `searching for "${search}" finds only ${option}: ${JSON.stringify(found)}`);
    await page.click(row + " [role=option]");
  };

  await page.goto(plan.base + "/admin?tab=ai", { waitUntil: "networkidle0" });
  await shows("[data-ai-state]", "Nothing is connected yet");
  const cards = await page.$$eval("[data-ai-cards] .ai-name", (all) => all.map((n) => n.textContent));
  for (const name of ["Gemini", "Claude", "ChatGPT", "Grok", "OpenCode", "OpenRouter", "NVIDIA"]) check(cards.some((c) => c.includes(name)), name + " can be connected");
  await shot("1-empty");

  // Gemini, through Google's own program and sign-in page.
  await press(card("gemini"), "Sign in");
  const link = await page.waitForSelector(dialog + " a.button", { visible: true });
  check(await link.evaluate((a) => a.href) === plan.google, "Google's own sign-in page opens");
  await shot("2-sign-in");
  await press(dialog, "Continue");
  await shows(dialog + " .ai-error", "Paste the code first");
  await page.type(dialog + " input", "4/synthetic-code");
  await press(dialog, "Continue");
  await shows(dialog + " h2", "Gemini is connected");
  await shot("3-connected");
  await press(dialog, "Done");
  let row = await connection("Gemini");
  check(row && row.text.includes("1 model") && !row.files, "Gemini is listed with its model, without client files: " + JSON.stringify(row));

  // OpenCode's local models come in from its settings file.
  await press(card("opencode"), "Bring in my setup");
  await page.waitForSelector(dialog + " textarea", { visible: true });
  await page.$eval(dialog + " textarea", (t, v) => { t.value = v; }, plan.opencode);
  await press(dialog, "Bring it in");
  await shows(dialog, "Office Two: 1 model");
  await shot("4-opencode");
  await press(dialog, "Done");
  row = await connection("Office One");
  check(row && row.files, "a model server in the office may read client files: " + JSON.stringify(row));

  // A key: a wrong one is refused and nothing is saved.
  await press(card("other"), "Use a key");
  await page.type(dialog + ' [name="address"]', plan.address);
  await page.type(dialog + ' [name="key"]', "wrong");
  await page.type(dialog + ' [name="name"]', "Hosted");
  expected = 1;
  await press(dialog, "Connect");
  await page.waitForSelector(dialog + " .ai-error", { visible: true });
  check(!(await connection("Hosted")), "a wrong key saves nothing");
  await shot("5-wrong-key");
  await page.$eval(dialog + ' [name="key"]', (i) => { i.value = ""; });
  await page.type(dialog + ' [name="key"]', plan.key);
  await press(dialog, "Connect");
  await shows(dialog + " h2", "Hosted is connected");
  await press(dialog, "Done");

  // Which model does what. A job that reads client files asks first.
  await choose("everyday", "gemini", "Gemini Test");
  await shows(dialog + " h2", "Let Gemini read client files?");
  await shot("6-ask");
  await press(dialog, "Allow and use it");
  await shows("[data-ai-jobs-state]", "Saved: Everyday work uses Gemini · Gemini Test.");
  check((await connection("Gemini")).files, "Gemini may read client files now");
  await page.waitForFunction(() => document.activeElement.closest('[data-job="everyday"]'));
  check(true, "the keyboard stays on the job that was changed");
  // Escape leaves the choice as it was.
  await choose("speech", "whisper", "whisper-large");
  await shows(dialog + " h2", "Let Hosted read client files?");
  await page.keyboard.press("Escape");
  await shows('[data-job="speech"] .pasu-picker-trigger', "Choose a model");
  await choose("chat", "model one", "Office model one");
  await shows("[data-ai-jobs-state]", "Office One · Office model one");
  await choose("speech", "whisper", "whisper-large");
  await shows(dialog + " h2", "Let Hosted read client files?");
  await press(dialog, "Allow and use it");
  await shows("[data-ai-jobs-state]", "whisper-large");
  await page.$eval("#ai-jobs", (n) => n.scrollIntoView());
  await shot("7-jobs", false);

  // The choices are still there after a reload, and the chat opens on its model.
  await page.goto(plan.base + "/admin?tab=ai", { waitUntil: "networkidle0" });
  await shows('[data-job="everyday"] .pasu-picker-trigger', "Gemini Test");
  await shows('[data-job="chat"] .pasu-picker-trigger', "Office model one");
  check(!(await page.content()).includes(plan.key), "the page never holds the key");

  await manage("Hosted", "Rename");
  await page.$eval(dialog + " input", (i) => { i.value = ""; });
  await page.type(dialog + " input", "Speech service");
  await press(dialog, "Save");
  await shows("[data-ai-connected] .ai-name", "Speech service");
  await manage("Speech service", "Disconnect");
  await shows(dialog, "It still does: Recordings");
  await press(dialog, "Disconnect");
  await page.waitForFunction(() => !document.querySelector("[data-ai-connected]").innerText.includes("Speech service"));
  check(true, "a disconnected provider leaves the list");
  await shot("8-after");

  // The same screen on a phone: nothing runs off the side.
  await page.setViewport({ width: 390, height: 844, isMobile: true, hasTouch: true });
  await page.goto(plan.base + "/admin?tab=ai", { waitUntil: "networkidle0" });
  await page.waitForSelector("[data-ai-connected] > li", { visible: true });
  await page.click("[data-ai-add] > summary");
  const wide = await page.evaluate(() => [...document.querySelectorAll("[data-ai-setup] *")].filter((n) => n.checkVisibility() && n.getBoundingClientRect().right > document.documentElement.clientWidth + 1).map((n) => n.className || n.tagName));
  check(!wide.length, "it fits a phone: " + JSON.stringify(wide));
  await shot("9-phone");
} catch (e) {
  check(false, e.stack);
  if (out) await (await browser.pages()).at(-1).screenshot({ path: path.join(out, "ai-failed.png") });
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
