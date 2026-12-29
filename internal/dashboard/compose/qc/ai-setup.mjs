// The AI screen in a real browser: sign in to Gemini, use a key, bring in OpenCode's local
// models, choose which model does what, switch and remove accounts, and rename.
//
//   node ai-setup.mjs plan.json [screenshot-folder]
//
// plan.json comes from TestAISetupInBrowser: {base, cookies, google, opencode, address, key, sorter}.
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
    for (let again = 3; ; again--) {
      const button = await page.waitForSelector(`${within} ::-p-xpath(.//button[normalize-space()="${label}"])`, { visible: true });
      // The page can redraw between finding a button and pressing it.
      try { return await button.click(); } catch (e) { if (!again) throw e; }
    }
  };
  const mark = async (value) => (await page.waitForSelector(`${dialog} [value="${value}"]`, { visible: true })).click();
  const shows = (within, text) => page.waitForFunction((s, t) => [...document.querySelectorAll(s)].some((n) => n.innerText.includes(t)), {}, within, text);
  const card = (id) => `[data-card="${id}"]`;
  const at = async (name) => `[data-connection="${(await connection(name)).id}"]`;
  // google finishes a sign-in as one account.
  const google = async (account) => {
    await page.waitForSelector(dialog + " input", { visible: true });
    await page.type(dialog + " input", account);
    await press(dialog, "Continue");
    await shows(dialog + " h2", "is connected");
  };
  const connection = (name) => page.evaluate((n) => {
    const row = [...document.querySelectorAll("[data-ai-connected] > li")].find((li) => li.querySelector(".ai-name").textContent === n);
    return row ? { id: row.dataset.connection, text: row.innerText, files: row.querySelector("input[type=checkbox]").checked } : null;
  }, name);
  // choose opens a job's picker, finds the model by typing, and presses it.
  const choose = async (job, search, option, others = 0) => {
    const row = `[data-job="${job}"]`;
    await (await page.waitForSelector(row + " .pasu-picker-trigger", { visible: true })).click();
    await page.waitForSelector(row + " [role=option]", { visible: true });
    await page.type(row + " .pasu-picker-filter", search);
    const found = await page.$$eval(row + " [role=option]", (all) => all.map((o) => o.textContent.trim()));
    check(found.length === 1 + others && found[0].includes(option), `searching for "${search}" finds ${option} first: ${JSON.stringify(found)}`);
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
  // The way over to a key ends the sign-in, so its page doesn't come back over the key's.
  await press(dialog, "Use an API key instead");
  await shows(dialog + " h2", "Add an API key for Gemini");
  await new Promise((done) => setTimeout(done, 2500));
  await shows(dialog + " h2", "Add an API key for Gemini");
  await press(dialog, "Cancel");
  await press(card("gemini"), "Sign in");
  await page.waitForSelector(dialog + " a.button", { visible: true });
  await press(dialog, "Continue");
  await shows(dialog + " .ai-error", "Paste the code first");
  await shows(dialog, "open it in a private window");
  await google("wrong-person");
  await shows(dialog, "Account: wrong-person@example.com");
  await shot("3-connected");
  await press(dialog, "Done");
  let row = await connection("Gemini");
  check(row && row.text.includes("1 model") && !row.files, "Gemini is listed with its model, without client files: " + JSON.stringify(row));

  // The wrong account: the way to switch it is on the row, with no menu to open.
  const visible = await page.$$eval((await at("Gemini")) + " button", (all) => all.filter((b) => b.checkVisibility()).map((b) => b.textContent));
  check(visible.join() === "Switch account,Add an API key,Remove", "Switch account, Add an API key and Remove are in plain view: " + visible);
  check(row.text.includes("Account: wrong-person@example.com"), "the row says whose account it is");
  await shot("3-row", false);
  await press(await at("Gemini"), "Add an API key");
  await shows(dialog + " h2", "Add an API key for Gemini");
  await shows(dialog, "beside your sign-in. Nothing you have now changes.");
  await shot("3-add-key", false);
  await press(dialog, "Cancel");
  await press(await at("Gemini"), "Switch account");
  await shows(dialog + " h2", "Switch the account for Gemini");
  await shows(dialog, "Connected now: wrong-person@example.com. It stays in use until the new one is in.");
  await shot("3-switch", false);
  await google("right-person");
  await press(dialog, "Done");
  row = await connection("Gemini");
  check(row.text.includes("Account: right-person@example.com") && !row.text.includes("wrong-person"), "the other account took its place");
  // A second account beside it. The provider's page can remember the first one.
  await press(card("gemini"), "Add another account");
  await google("right-person");
  await shows(dialog + " .ai-error", "This is the same account as Gemini.");
  await shot("3-same", false);
  await press(dialog, "Switch account");
  await google("second-person");
  await press(dialog, "Done");
  row = await connection("Gemini 2");
  check(row && row.text.includes("second-person@example.com") && (await connection("Gemini")).text.includes("right-person@example.com"), "two accounts of one provider sit side by side");
  await press(await at("Gemini 2"), "Remove");
  await shows(dialog, "signs out of this account (second-person@example.com)");
  check(await page.evaluate(() => document.activeElement.textContent) === "Cancel", "Enter does not remove anything by accident");
  await press(dialog, "Cancel");
  check(!!(await connection("Gemini 2")), "Cancel removes nothing");
  await press(await at("Gemini 2"), "Remove");
  await press(dialog, "Remove");
  await page.waitForFunction(() => !document.querySelector("[data-ai-connected]").innerText.includes("Gemini 2"));
  check(!!(await connection("Gemini")), "removing the second account leaves the first");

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
  await choose("everyday", "gemini", "Gemini Test", 1);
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

  // Recordings: Grok is offered first, and a connection that can't take them says why.
  const speech = '[data-job="speech"]';
  await shows(speech, "Best for recordings: Grok itself");
  await page.click(speech + " details > summary");
  await shows(speech, "Gemini: a sign-in here can't take recordings.");
  await page.$eval(speech, (n) => n.scrollIntoView());
  await shot("7-recordings", false);
  await press(speech, "Add an xAI key");
  await shows(dialog + " h2", "Grok");
  await page.waitForSelector(dialog + ' [name="key"]', { visible: true });
  await press(dialog, "Cancel");

  // The decision model: Gemini's leads the list, answers a made-up letter, and can give way to
  // the firm's own service.
  const decision = '[data-job="decision"]';
  await shows(decision, "Off. The model for sorting documents decides.");
  await shows(decision, "Any other text model works too, but it estimates its own certainty");
  // Models made for decisions come first and apart, and every other text model can be picked.
  await page.click(decision + " .pasu-picker-trigger");
  await page.waitForSelector(decision + " [role=option]", { visible: true });
  const listed = await page.$$eval(decision + " .pasu-picker-list > li", (all) => all.map((n) => n.textContent.trim()));
  check(listed[0] === "Made for decisions" && listed[1].includes("Gemini Decision 2") && listed[2].includes("other-decision-1") && listed[3] === "Other text models", "decision models lead their own part of the list: " + JSON.stringify(listed));
  await page.evaluate((s) => window.scrollTo(0, window.scrollY + document.querySelector(s).getBoundingClientRect().top - 90), decision);
  await shot("7-decision-list", false);
  await page.click(decision + " .pasu-picker-trigger");
  await choose("decision", "hosted-large", "hosted-large");
  await shows(decision, "hosted-large wasn't made for decisions. It estimates its own certainty, so its score is less reliable.");
  await press(decision, "Try it");
  await shows(decision, "It answers. It filed a made-up letter under correspondence, 90% sure by its own estimate.");
  await page.$eval(decision, (n) => n.scrollIntoView({ block: "center" }));
  await shot("7-decision-plain", false);
  await choose("decision", "decision", "Gemini Decision 2", 1);
  // Said once the page shows the new choice; before that, Try it would still ask the last one.
  await shows("[data-ai-jobs-state]", "Saved: Decision model uses Hosted · Gemini Decision 2.");
  await press(decision, "Try it");
  await shows(decision, "It answers. It filed a made-up letter under correspondence, 97% sure.");
  await page.$eval(decision, (n) => n.scrollIntoView({ block: "center" }));
  await shot("7-decision", false);
  await press(decision, "How sure: 0.955");
  await page.$eval(dialog + ' [name="confidence"]', (i) => { i.value = "0.8"; });
  await press(dialog, "Save");
  await shows(decision, "How sure: 0.8");
  await press(decision, "Use my own service");
  await mark("other");
  await page.type(dialog + ' [name="address"]', plan.sorter);
  await shot("7-own-service", false);
  await press(dialog, "Save");
  await shows(decision, "Your own service is on: office-sorter answers at " + plan.sorter);
  await shows(decision + " .pasu-picker-trigger", "Choose a model");
  await press(decision, "Change my own service");
  await mark("own");
  await press(dialog, "Save");
  await shows(decision, "Nothing answers at http://laya:8000.");
  await shot("7-decision-silent", false);
  await press(decision, "Change my own service");
  check(await page.$eval(dialog + ' [value="own"]', (n) => n.checked), "the choice in use is marked");
  await mark("off");
  await press(dialog, "Save");
  await shows(decision, "Off. The model for sorting documents decides.");
  const guide = await page.$eval(decision + " .ai-job-help a", (a) => a.href);

  // Every job of the older settings has a place, a second opinion of its own included.
  for (const job of ["voice", "speech_again", "check_ocr", "check_photo_description", "check_photo_grouping", "check_labeling", "check_categorizing"]) check(!!(await page.$(`[data-job="${job}"]`)), job + " can be chosen");
  await page.evaluate(() => document.querySelectorAll("#ai-jobs details").forEach((d) => { d.open = true; }));
  await shows('[data-job="check_ocr"] .pasu-picker-trigger', "Same as Second opinion");
  await shot("7-all-jobs");
  await page.goto(guide, { waitUntil: "networkidle0" });
  await page.waitForSelector("#decision-model", { visible: true });
  check(true, "the guide to train a decision model opens from the AI page");
  await shot("7-guide", false);

  // The choices are still there after a reload, and the chat opens on its model.
  await page.goto(plan.base + "/admin?tab=ai", { waitUntil: "networkidle0" });
  await shows('[data-job="everyday"] .pasu-picker-trigger', "Gemini Test");
  await shows('[data-job="chat"] .pasu-picker-trigger', "Office model one");
  check(!(await page.content()).includes(plan.key), "the page never holds the key");

  // AI Chat: every connected provider is in plain view, however many models another one has,
  // and the list doesn't wait for the slowest provider.
  const mount = "[data-chat-picker]";
  const headings = () => page.$$eval(mount + " .pasu-picker-group", (all) => all.map((n) => {
    const box = n.closest("ul").getBoundingClientRect(), own = n.getBoundingClientRect();
    return { text: n.innerText.replace(/\s+/g, " ").trim(), seen: own.top >= box.top - 1 && own.bottom <= box.bottom + 1 && own.bottom <= innerHeight && own.top >= 0 };
  }));
  const openChatPicker = async () => {
    const start = Date.now();
    await page.click(mount + " .pasu-picker-trigger");
    await page.waitForSelector(mount + " [role=option]", { visible: true });
    return Date.now() - start;
  };
  await page.goto(plan.base + "/pasu?view=chat", { waitUntil: "networkidle0" });
  await page.click("[data-chat-new]");
  await page.waitForSelector(mount + " .pasu-picker-trigger", { visible: true });
  await shot("chat-1", false);
  const took = await openChatPicker();
  check(took < 1900, "the list opens before the slowest provider has answered: " + took + " ms");
  let heads = await headings();
  for (const name of ["Gemini 1", "Hosted 302", "Office One 1", "Office Two 1"]) check(heads.some((h) => h.text === name && h.seen), name + " is in plain view: " + JSON.stringify(heads));
  await shot("chat-2", false);
  await page.click(mount + ' [aria-label^="Show Gemini"]');
  const gemini = await page.waitForSelector(mount + " ::-p-xpath(.//li[@aria-label='Hide Gemini, 1 model']/following-sibling::li[1])", { visible: true });
  check(await gemini.evaluate((n) => n.textContent) === "Gemini Test", "its models are under its name");
  await gemini.click();
  await shows(mount + " .pasu-picker-trigger", "Gemini · Gemini Test");
  await openChatPicker();
  await page.type(mount + " .pasu-picker-filter", "gemini");
  heads = await headings();
  check(heads.map((h) => h.text).join() === "Gemini 1,Hosted 1", "a search finds a provider by name, before one that resells it: " + JSON.stringify(heads));
  await shot("chat-3", false);
  await page.keyboard.press("Escape");
  await page.setViewport({ width: 390, height: 844, isMobile: true, hasTouch: true }); // this reloads the page
  await shows(mount + " .pasu-picker-trigger", "Office model one"); // nothing was sent, so the page is on a new chat again
  await openChatPicker();
  heads = await headings();
  check(heads.filter((h) => h.text !== "In use").every((h) => h.seen), "every provider is in plain view on a phone: " + JSON.stringify(heads));
  const off = await page.$eval(mount + " .pasu-picker-popup", (n) => n.getBoundingClientRect().right - document.documentElement.clientWidth);
  check(off <= 0, "the list fits a phone");
  await shot("chat-4-phone", false);
  await page.setViewport({ width: 1366, height: 900 });
  await page.goto(plan.base + "/admin?tab=ai", { waitUntil: "networkidle0" });

  await page.click((await at("Hosted")) + " .ai-menu > summary");
  await shot("7-menu", false);
  await press((await at("Hosted")) + " .ai-menu", "Rename");
  await page.$eval(dialog + " input", (i) => { i.value = ""; });
  await page.type(dialog + " input", "Speech service");
  await press(dialog, "Save");
  await shows("[data-ai-connected] .ai-name", "Speech service");
  await press(await at("Speech service"), "Replace key");
  await shows(dialog, "The new key takes the place of the saved one");
  await page.type(dialog + ' [name="key"]', plan.key);
  await press(dialog, "Save key");
  await page.waitForFunction(() => !document.querySelector("[data-ai-dialog][open]"));
  await press(await at("Office Two"), "Replace file");
  await page.waitForSelector(dialog + " textarea", { visible: true });
  await page.$eval(dialog + " textarea", (t, v) => { t.value = v; }, plan.opencode);
  await press(dialog, "Bring it in");
  await shows(dialog, "Office Two: 1 model");
  await press(dialog, "Done");
  await press(await at("Speech service"), "Remove");
  await shows(dialog, "will wait until you choose another: Recordings.");
  await press(dialog, "Remove");
  await page.waitForFunction(() => !document.querySelector("[data-ai-connected]").innerText.includes("Speech service"));
  check(true, "a removed connection leaves the list");
  await shot("8-after");

  // The same screen on a phone: nothing runs off the side.
  await page.setViewport({ width: 390, height: 844, isMobile: true, hasTouch: true });
  await page.goto(plan.base + "/admin?tab=ai", { waitUntil: "networkidle0" });
  await page.waitForSelector("[data-ai-connected] > li", { visible: true });
  await page.click("[data-ai-add] > summary");
  const wide = await page.evaluate(() => [...document.querySelectorAll("[data-ai-setup] *")].filter((n) => n.checkVisibility() && n.getBoundingClientRect().right > document.documentElement.clientWidth + 1).map((n) => n.className || n.tagName));
  check(!wide.length, "it fits a phone: " + JSON.stringify(wide));
  await shot("9-phone");
  // Removing the connection that Everyday work uses names it, and nothing takes over.
  const small = await page.$$eval((await at("Gemini")) + " button", (all) => all.filter((b) => b.checkVisibility()).map((b) => [b.textContent, b.getBoundingClientRect().height >= 44]));
  check(small.length === 3 && small.every((b) => b[1]), "all three are in plain view on a phone, and big enough: " + JSON.stringify(small));
  await press(await at("Gemini"), "Remove");
  await shows(dialog, "will wait until you choose another: Everyday work. So will every job that uses Everyday work's model.");
  await shot("9-phone-remove", false);
  await press(dialog, "Remove");
  await shows('[data-job="everyday"]', "Waits for a model: you removed the connection it used.");
  await shows('[data-job="chat"] .pasu-picker-trigger', "Office model one");
  check(!(await connection("Gemini")), "Gemini is gone and its job waits");
  await page.$eval("#ai-jobs", (n) => n.scrollIntoView());
  await shot("9-phone-waits", false);
} catch (e) {
  check(false, e.stack);
  if (out) await (await browser.pages()).at(-1).screenshot({ path: path.join(out, "ai-failed.png") });
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
