// Works Pasu's boards in a real browser with made-up tasks: what an office does all day,
// by mouse, by keyboard and by finger. Run by TestPasuBoardInBrowser.
import {createRequire} from "node:module";
import fs from "node:fs";
import path from "node:path";
import assert from "node:assert/strict";

const [planName, out] = process.argv.slice(2);
const {base, cookies} = JSON.parse(fs.readFileSync(planName, "utf8"));
const require = createRequire(path.join(process.env.PUPPETEER_CORE, "package.json"));
const puppeteer = require("puppeteer-core");
const browser = await puppeteer.launch({executablePath: process.env.CHROME, headless: true,
  // A mouse that hovers, as on an office computer; the phone below brings its own finger.
  args: ["--no-sandbox", "--blink-settings=primaryHoverType=2,availableHoverTypes=2,primaryPointerType=4,availablePointerTypes=4"]});
const problems = [];
let page;

const card = title => `::-p-xpath(//article[contains(@class, "pasu-card")][.//h4[normalize-space()="${title}"]])`;
const inCard = async (title, css) => (await page.waitForSelector(card(title))).$(css);
const columnOf = async title => (await page.waitForSelector(card(title))).evaluate(node => node.closest(".pasu-column").dataset.state);
const seen = () => page.$$eval(".pasu-card", all => all.filter(node => node.getClientRects().length).map(node => node.querySelector("h4").textContent.trim()));
async function shot(name) {
  await new Promise(done => setTimeout(done, 400)); // the browser's own flash under a finger fades first
  await page.screenshot({path: path.join(out, "board-" + name + ".png")});
}
// The shell answers a form by drawing the next page in place, so wait for the page's script.
async function saved(act) {
  await page.evaluate(() => { document.querySelector("[data-pasu-board]").dataset.old = "1"; });
  await act();
  await page.waitForFunction(() => { const b = document.querySelector("[data-pasu-board]"); return b && !b.dataset.old && document.querySelector(".pasu-columns[data-one]"); });
  await page.waitForNetworkIdle();
}
const said = () => page.$eval("[data-board-toast]", node => node.matches(":popover-open") ? node.innerText.trim().replace(/\s+/g, " ") : "");
async function whole(where) {
  const wide = await page.evaluate(() => {
    const over = [];
    for (const node of document.querySelectorAll(".pasu-board *")) {
      const box = node.getBoundingClientRect();
      if (box.width && node.checkVisibility() && (box.right > innerWidth + 1 || box.left < -1) && !node.closest("svg, .pasu-toast, .visually-hidden")) over.push(node.className || node.tagName);
    }
    for (const row of document.querySelectorAll(".pasu-card-facts")) {
      const all = [...row.children].map(node => node.getBoundingClientRect()).filter(box => box.width);
      all.forEach((a, i) => all.slice(i + 1).forEach(b => {
        if (a.left < b.right - 1 && b.left < a.right - 1 && a.top < b.bottom - 1 && b.top < a.bottom - 1) over.push("overlap: " + row.textContent.trim().replace(/\s+/g, " "));
      }));
    }
    return {sideways: document.documentElement.scrollWidth - document.documentElement.clientWidth, over: over.slice(0, 6)};
  });
  assert.deepEqual(wide, {sideways: 0, over: []}, where + " is cut off");
}

async function open(viewport) {
  const context = await browser.createBrowserContext();
  page = await context.newPage();
  page.on("pageerror", err => problems.push(String(err)));
  page.on("console", msg => { if (msg.type() === "error") problems.push(msg.text()); });
  page.on("response", res => { if (res.status() >= 400) problems.push(res.status() + " " + new URL(res.url()).pathname); });
  await page.setViewport(viewport);
  await page.setCookie(...cookies.map(cookie => ({...cookie, url: base})));
  return context;
}

try {
  let context = await open({width: 1600, height: 960, deviceScaleFactor: 1.5});
  await page.goto(base + "/pasu?view=firm", {waitUntil: "networkidle0"});
  await shot("1-firm");
  await whole("the board");
  const order = await page.$$eval('.pasu-column[data-state="open"] h4', all => all.map(node => node.textContent.trim()));
  assert.deepEqual(order, ["File the inventory with the court", "Call the clerk about the hearing room", "Order a certified copy of the deed", "Order the plat for lot 9", "Renew the postage meter"], "what is due first stands first");
  const waived = '.pasu-column[data-state="waived"]';
  assert.ok(await page.$eval(waived, node => node.getBoundingClientRect().width) < 60, "Waived starts folded");

  // Finding
  await page.type("[data-board-find]", "wexley dana");
  assert.deepEqual(await seen(), ["File the inventory with the court"]);
  await page.click("[data-board-clear]");
  await page.click('[data-board-who=""]');
  assert.deepEqual(await seen(), ["Order the plat for lot 9"]);
  await page.click('[data-board-who=""]');
  await page.click('[data-board-due="late"]');
  assert.deepEqual(await seen(), ["File the inventory with the court"]);
  await page.type("[data-board-find]", "nothing like this");
  assert.ok(await page.$eval("[data-board-none]", node => !node.hidden), "an empty search says so");
  await page.click("[data-board-clear]");
  assert.ok((await seen()).length > 10);

  // Changing a task in its box
  await (await inCard("Order the plat for lot 9", "[data-board-open]")).click();
  await page.waitForSelector("[data-board-task]:modal");
  await page.evaluate(() => { const title = document.querySelector('[data-board-task] input[name="title"]'); title.focus(); title.setSelectionRange(title.value.length - 1, title.value.length); });
  await page.keyboard.type("19");
  await page.click('[data-board-task] [data-day="1"]');
  await page.click('[data-board-task] .pasu-choice [data-priority="high"]');
  await page.type('[data-board-task] textarea[name="description"]', "Ask for two copies.");
  await shot("2-task");
  let asked = 0;
  page.once("dialog", dialog => { asked++; dialog.dismiss(); });
  await page.keyboard.press("Escape");
  assert.equal(asked, 1, "closing with unsaved changes asks first");
  assert.ok(await page.$("[data-board-task]:modal"), "and stays open on no");
  await saved(() => page.click("[data-board-task] .pasu-save"));
  assert.equal(await said(), "Task saved.");
  assert.equal(await page.$("[data-board-task]"), null, "saving closes the box");
  assert.ok((await seen()).includes("Order the plat for lot 19"));

  // A comment keeps the box open
  await (await inCard("File the inventory with the court", "[data-board-open]")).click();
  await page.waitForSelector("[data-board-task]:modal");
  await page.type('[data-board-task] textarea[name="comment"]', "Filing it this morning.");
  await saved(() => page.click('[data-board-task] button[name="stay"]'));
  await page.waitForSelector("[data-board-task]:modal");
  assert.equal((await page.$$("[data-board-task] .pasu-note")).length, 2);
  await shot("3-comments");
  await page.click("[data-board-task] [data-box-close]");
  await page.waitForFunction(() => !document.querySelector("[data-board-task]"));
  assert.ok(!new URL(page.url()).searchParams.has("card"), "a closed task leaves the address");

  // Quick add, twice in a row without touching the mouse
  await page.focus('.pasu-quick input[name="title"]');
  await page.keyboard.type("Buy stamps");
  await saved(() => page.keyboard.press("Enter"));
  assert.ok(await page.evaluate(() => document.activeElement.closest(".pasu-quick")), "the box is ready for the next one");
  await page.keyboard.type("Mail the deed");
  await saved(() => page.keyboard.press("Enter"));

  // The circle finishes a task, and Undo takes it back
  await saved(async () => (await inCard("Collect the home study report", ".pasu-tick")).click());
  assert.equal(await columnOf("Collect the home study report"), "done");
  assert.equal(await said(), "Moved to Done. Undo");
  await shot("4-undo");
  await saved(() => page.click("[data-toast-undo]"));
  assert.equal(await columnOf("Collect the home study report"), "in_progress");

  // Finished tasks leave the board, one or all at once, and come back
  await saved(async () => (await inCard("Holiday closing notice", ".pasu-clear button")).click());
  assert.ok(!(await seen()).includes("Holiday closing notice"), "Clear takes the card off the board");
  assert.equal(await said(), "Cleared off the board. Undo");
  await saved(() => page.click("[data-toast-undo]"));
  assert.ok((await seen()).includes("Holiday closing notice"), "Undo brings it back");
  await page.type("[data-board-find]", "exhibits");
  assert.equal(await page.$eval(".pasu-clear-all", node => node.getClientRects().length), 0, "Clear all never takes tasks that a search hides");
  await page.click("[data-board-clear]");
  const answer = yes => new Promise(done => page.once("dialog", async dialog => { await (yes ? dialog.accept() : dialog.dismiss()); done(dialog.message()); }));
  const clearAll = '.pasu-column[data-state="done"] .pasu-clear-all button';
  const question = answer(false);
  await page.click(clearAll);
  assert.equal(await question, "Clear 3 tasks from Done? They leave the board for everyone, stay on record, and can be put back.");
  assert.ok(await page.$(clearAll), "no means no");
  answer(true);
  await saved(() => page.click(clearAll));
  assert.equal(await said(), "Cleared 3 tasks. Undo");
  assert.equal(await page.$(clearAll), null);
  await shot("h-cleared");
  await Promise.all([page.waitForNavigation({waitUntil: "networkidle0"}), page.click('.pasu-column[data-state="done"] .pasu-older a')]);
  assert.deepEqual((await seen()).sort(), ["Holiday closing notice", "Name the 14 exhibits", "Send the engagement letter"]);
  await page.type("[data-board-find]", "exhibits");
  assert.deepEqual(await seen(), ["Name the 14 exhibits"]);
  await page.click("[data-board-clear]");
  await shot("i-cleared-tasks");
  await whole("the cleared tasks");
  for (const title of ["Name the 14 exhibits", "Holiday closing notice", "Send the engagement letter"]) {
    await saved(async () => (await inCard(title, ".pasu-clear button")).click());
    assert.equal(await said(), "Put 1 task back on the board.");
  }
  await Promise.all([page.waitForNavigation({waitUntil: "networkidle0"}), page.click(".pasu-cleared-note a")]);
  assert.ok((await seen()).includes("Name the 14 exhibits"));

  // Move beside the card, the filter, a new task, Waived and Customize
  await (await page.waitForSelector(card("Draft the pour-over will"))).hover();
  await (await inCard("Draft the pour-over will", ".pasu-move")).click();
  await page.waitForSelector(".pasu-move-to:popover-open");
  await shot("5-move");
  await page.keyboard.press("Escape");
  await page.click(".pasu-more > summary");
  await shot("6-filter");
  await whole("the filter");
  await page.click("[data-board-new]");
  await page.waitForSelector("[data-board-new-box]:modal");
  await shot("7-new");
  await whole("a new task");
  await page.keyboard.press("Escape");
  await page.click(waived + " [data-board-fold]");
  assert.ok(await page.$eval(waived, node => node.getBoundingClientRect().width) > 150, "Waived opens");
  await page.reload({waitUntil: "networkidle0"});
  assert.ok(await page.$eval(waived, node => node.getBoundingClientRect().width) > 150, "and stays open");
  await shot("8-waived");
  await page.click(waived + " [data-board-fold]");
  await page.click(".pasu-setup > summary");
  await shot("9-setup");
  await whole("the page setup");
  await page.goto(base + "/pasu?view=firm&edit=1", {waitUntil: "networkidle0"});
  await shot("a-customize");
  await page.emulateMediaFeatures([{name: "prefers-color-scheme", value: "dark"}]);
  await page.goto(base + "/pasu?view=firm", {waitUntil: "networkidle0"});
  await shot("b-dark");
  await page.setViewport({width: 1100, height: 800});
  await page.emulateMediaFeatures([]);
  await page.goto(base + "/pasu?view=firm", {waitUntil: "networkidle0"});
  await shot("c-small-window");
  await whole("a small window");
  await context.close();

  // A phone
  context = await open({width: 390, height: 844, isMobile: true, hasTouch: true, deviceScaleFactor: 2});
  await page.goto(base + "/pasu?view=firm", {waitUntil: "networkidle0"});
  await shot("d-phone");
  await whole("the board on a phone");
  const small = await page.$$eval(".pasu-board :is(button, summary, .pasu-find)", all => all.map(node => [node.getAttribute("aria-label") || node.textContent.trim(), node.getBoundingClientRect(), getComputedStyle(node, "::after")])
    .filter(([, box, after]) => box.width && Math.min(box.height, box.width) + (after.position === "absolute" ? -2 * parseFloat(after.top) : 0) < 39.5).map(([name, box]) => [name, Math.round(box.width), Math.round(box.height)]));
  assert.deepEqual(small, [], "too small for a finger");
  await page.tap('[data-board-tabs] [data-state="done"]');
  await shot("j-phone-done");
  await page.tap('[data-board-tabs] [data-state="open"]');
  await (await inCard("File the inventory with the court", ".pasu-move")).tap();
  await page.waitForSelector(".pasu-move-to:popover-open");
  await shot("e-phone-move");
  await saved(() => page.tap('.pasu-move-to:popover-open [data-state="in_progress"]'));
  await page.tap('[data-board-tabs] [data-state="in_progress"]');
  assert.ok((await seen()).includes("File the inventory with the court"));
  await shot("f-phone-moved");
  await (await inCard("File the inventory with the court", "[data-board-open]")).tap();
  await page.waitForSelector("[data-board-task]:modal");
  await shot("g-phone-task");
  await whole("a task on a phone");
  await context.close();
  assert.deepEqual(problems, []);
} catch (err) {
  if (page) await shot("failed").catch(() => {});
  console.error(problems);
  throw err;
} finally {
  await browser.close();
}
console.log("the board works in a browser");
