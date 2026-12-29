// Hosted synthetic desktop and touch pass for the native Pasu workspace.
import {createRequire} from "node:module";
import fs from "node:fs";
import path from "node:path";
import assert from "node:assert/strict";

const [planName, out] = process.argv.slice(2);
const {base, task, oldMatter, cookies, inbox} = JSON.parse(fs.readFileSync(planName, "utf8"));
const require = createRequire(path.join(process.env.PUPPETEER_CORE, "package.json"));
const puppeteer = require("puppeteer-core");
const browser = await puppeteer.launch({
  executablePath: process.env.CHROME, headless: true, args: ["--no-sandbox"],
});
const reports = [];
const board = "#panel-my-board";
const card = `[data-task-id="${task}"]`;
const tick = card + " .pasu-tick";
const moveButton = card + " .pasu-move";
const moveTo = column => `${card} .pasu-move-to:popover-open button[data-state="${column}"]`;

function track(page, rec) {
  page.on("pageerror", err => rec.console.push(String(err)));
  page.on("console", msg => { if (msg.type() === "error") rec.console.push(msg.text()); });
  page.on("requestfailed", req => {
    if (!req.failure()?.errorText?.includes("ERR_ABORTED")) rec.failures.push(req.failure()?.errorText);
  });
  page.on("response", res => { if (res.status() >= 400) rec.failures.push(res.status() + " " + new URL(res.url()).pathname); });
}

function controlSnapshot(page, selector) {
  return page.$eval(selector, node => {
    const box = node.getBoundingClientRect();
    const x = box.left + box.width / 2, y = box.top + box.height / 2;
    const over = document.elementFromPoint(x, y);
    const form = node.form;
    return {x, y, hit: node.contains(over), over: over?.id || over?.className || over?.tagName,
      action: form?.getAttribute("action") ? new URL(form.action).pathname :
        (node.href ? new URL(node.href).pathname : ""),
      method: form?.method.toUpperCase() || "GET",
      disabled: !!node.disabled,
      invalid: [...(form?.elements || [])].filter(field => field.willValidate && !field.validity.valid)
        .map(field => ({name: field.name, problem: field.validationMessage}))};
  });
}

async function centerControl(page, selector) {
  await page.waitForSelector(selector, {visible: true});
  await page.$eval(selector, node => node.scrollIntoView({block: "center", inline: "center", behavior: "instant"}));
  const control = await controlSnapshot(page, selector);
  assert.ok(control.hit && !control.disabled, `Control not reachable: ${selector} ${JSON.stringify(control)}`);
  return control;
}

async function formClick(page, selector) {
  const before = await centerControl(page, selector);
  assert.ok(before.action && !before.invalid.length, `Control cannot navigate: ${selector} ${JSON.stringify(before)}`);
  const matches = req => req.method() === before.method && new URL(req.url()).pathname === before.action;
  try {
    // The shell can update history after a real form response. That is not a
    // Puppeteer main-frame navigation and waitForNavigation may return null.
    // Observe the actual HTTP action and let each caller assert the new DOM.
    const [res] = await Promise.all([
      page.waitForResponse(response => matches(response.request())),
      page.mouse.click(before.x, before.y),
    ]);
    assert.ok(res.status() >= 200 && res.status() < 400, "server refused the expected browser request");
    await page.waitForNetworkIdle();
    assert.ok(!new URL(page.url()).searchParams.has("error"), "server refused the form");
  } catch (err) {
    const after = await controlSnapshot(page, selector).catch(() => "control no longer present");
    throw new Error(`Navigation failed for ${selector}: ${JSON.stringify({before, after, url: page.url()})}`, {cause: err});
  }
}

function boardGeometry(page) {
  return page.$eval(board + " .pasu-columns", grid => {
    const width = grid.getBoundingClientRect().width;
    const columns = [...grid.children].filter(column => column.getClientRects().length).map(column => {
      const {left, top, width} = column.getBoundingClientRect();
      return {state: column.dataset.state, left, top, width};
    });
    return {width, tracks: new Set(columns.map(column => Math.round(column.left))).size, columns,
      tabs: [...document.querySelectorAll("[data-board-tabs] button")].filter(tab => tab.getClientRects().length).map(tab => tab.dataset.state)};
  });
}
const STATES = ["open", "in_progress", "done", "waived"];

// Words on a color have to stand out for somebody who can't tell the colors apart: every
// colored label is measured against what is really behind it.
async function readable(page, where) {
  const weak = await page.evaluate(() => {
    const canvas = document.createElement("canvas").getContext("2d", {willReadFrequently: true});
    const rgba = color => { canvas.clearRect(0, 0, 1, 1); canvas.fillStyle = color; canvas.fillRect(0, 0, 1, 1); return [...canvas.getImageData(0, 0, 1, 1).data]; };
    const light = ([r, g, b]) => [r, g, b].map(v => v / 255).map(v => v <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4)
      .reduce((sum, v, i) => sum + v * [.2126, .7152, .0722][i], 0);
    const behind = node => { for (let at = node; at; at = at.parentElement) { const c = rgba(getComputedStyle(at).backgroundColor); if (c[3] > 250) return c; } return [255, 255, 255, 255]; };
    const css = ".pasu-column > h3, .pasu-due, .pasu-priority, .pasu-who, .pasu-chip, .pasu-column-tabs button, .pasu-card h4 a, .pasu-card-matter, .pasu-choice span, .pasu-save, .pasu-new-open, .pasu-move-to button, .pasu-empty";
    return [...document.querySelectorAll(css)].filter(node => node.getClientRects().length && !node.closest(".is-folded")).map(node => {
      const [a, b] = [light(rgba(getComputedStyle(node).color)), light(behind(node))].sort((x, y) => y - x);
      return {what: node.className || node.tagName, text: node.textContent.trim().slice(0, 30), ratio: (a + .05) / (b + .05)};
    }).filter(found => found.ratio < 4.5);
  });
  assert.deepEqual(weak, [], where + ": words too faint on their color");
}

// Marked as hidden has to mean hidden, and nothing may stick out of the page.
async function tidy(page, where) {
  const found = await page.evaluate(() => ({
    shown: [...document.querySelectorAll(".area-pasu [hidden]")].filter(node => node.getClientRects().length).map(node => node.outerHTML.slice(0, 120)),
    wide: document.documentElement.scrollWidth - document.documentElement.clientWidth,
  }));
  assert.deepEqual(found, {shown: [], wide: 0}, where);
  await readable(page, where);
}

async function targetGeometry(page, selector, touch = false) {
  await page.$eval(selector, node => node.scrollIntoView({block: "center", inline: "center", behavior: "instant"}));
  const info = await page.$eval(selector, node => {
    const box = node.getBoundingClientRect();
    const card = node.closest(".pasu-card").getBoundingClientRect();
    const x = box.left + box.width / 2, y = box.top + box.height / 2;
    const tabbar = document.querySelector(".tabbar");
    return {x, y, width: box.width, height: box.height,
      insideCard: box.left >= card.left && box.right <= card.right,
      aboveFooter: !tabbar?.getClientRects().length || box.bottom <= tabbar.getBoundingClientRect().top,
      hit: node.contains(document.elementFromPoint(x, y))};
  });
  assert.ok(info.hit && info.insideCard && info.aboveFooter && info.width >= 44 && info.height >= 44, JSON.stringify(info));
  if (!touch) {
    await page.mouse.move(info.x, info.y);
    assert.ok(await page.$eval(selector, node => node.matches(":hover")), "control missed the pointer");
  }
  return info;
}

async function verifyNarrowBoard(page, width, column, image) {
  const boardSelector = `.pasu-${column} > ${board}[data-width="${width}"]`;
  const preferences = board + ' form[action="/pasu/actions/preferences"]';
  const input = preferences + ' input[name="width"]';
  const widthControl = await centerControl(page, input);
  await page.mouse.click(widthControl.x, widthControl.y, {clickCount: 3});
  await page.keyboard.press("Backspace");
  await page.type(input, String(width));
  await formClick(page, preferences + ' button[type="submit"]');
  await page.waitForSelector(boardSelector, {visible: true});
  await formClick(page, "#edit-done");
  await page.waitForSelector("#edit-layout", {visible: true});

  // Every column stays in reach, one at a time.
  const geometry = await boardGeometry(page);
  assert.equal(geometry.columns.length, 1, JSON.stringify(geometry));
  assert.ok(Math.abs(geometry.columns[0].width - geometry.width) < 1, JSON.stringify(geometry));
  assert.deepEqual(geometry.tabs, STATES, "all task states must remain available");
  for (const state of [...STATES, "open"]) {
    await page.click(`[data-board-tabs] [data-state="${state}"]`);
    assert.deepEqual((await boardGeometry(page)).columns.map(column => column.state), [state]);
  }

  await page.focus(tick);
  await page.keyboard.press("Tab");
  const focus = await page.$eval(moveButton, node => document.activeElement === node &&
    node.matches(":focus-visible") && getComputedStyle(node).outlineStyle !== "none" && getComputedStyle(node).opacity !== "0");
  assert.ok(focus, "Move was not visibly reachable by Tab");
  await page.keyboard.press("Enter");
  await page.waitForSelector(moveTo("done"), {visible: true});
  const select = await page.$$eval(card + " .pasu-move-to button", nodes => nodes.map(node => {
    const box = node.getBoundingClientRect();
    return {state: node.dataset.state, height: box.height, inside: box.left >= 0 && box.top >= 0 && box.right <= innerWidth && box.bottom <= innerHeight};
  }));
  assert.ok(select.length === 3 && select.every(target => target.height >= 44 && target.inside), JSON.stringify(select));
  await page.keyboard.press("Escape");
  await page.waitForFunction(css => !document.querySelector(css), {}, card + " .pasu-move-to:popover-open");
  assert.equal(await page.$eval(card, node => node.dataset.version), "4", "layout check changed the task");
  await tidy(page, image);
  await page.screenshot({path: path.join(out, image), fullPage: true});
  return {column, geometry, select, focus};
}

// Drag with the real pointer, so the browser itself decides what can be dropped.
async function dragCard(page, column) {
  const target = `${board} .pasu-column[data-state="${column}"]`;
  await page.$eval(target + " h3", node => node.scrollIntoView({block: "center", behavior: "instant"}));
  const [from, to] = [await page.$eval(card + " h4", middle), await page.$eval(target + " h3", middle)];
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(from.x + 12, from.y + 12, {steps: 4});
  await page.mouse.move(to.x, to.y, {steps: 8});
  await page.waitForSelector(target + ".is-over");
  let moves = 0;
  const count = req => { if (req.method() === "POST") moves++; };
  page.on("request", count);
  await page.mouse.up();
  await page.waitForSelector(`${target} ${card}`);
  await page.waitForNetworkIdle();
  page.off("request", count);
  assert.equal(moves, 1, "one drop must send one move");
  const landed = await page.$eval(card, node => ({column: node.closest("[data-state]").dataset.state, version: node.dataset.version}));
  assert.deepEqual(landed, {column, version: "3"});
  // The message says where it went and offers the way back.
  const said = await page.$eval("[data-board-toast]", node => ({open: node.matches(":popover-open"), text: node.textContent.trim().replace(/\s+/g, " ")}));
  assert.deepEqual(said, {open: true, text: "Moved to Done. Undo"});
  return landed;
}
function middle(node) {
  const box = node.getBoundingClientRect();
  return {x: box.left + box.width / 2, y: box.top + box.height / 2};
}

async function verifyLongInbox(page) {
  const response = await page.goto(base + "/pasu?view=inbox", {waitUntil: "networkidle0"});
  assert.equal(response.status(), 200);
  const receipt = `.pasu-receipt[data-inbox-id="${inbox.receipt}"][data-task-id="${inbox.task}"]`;
  await page.waitForSelector(receipt, {visible: true});
  const geometry = await page.$eval(receipt, (node, expected) => {
    const title = node.querySelector("h3"), sender = node.querySelector("p"), matter = node.querySelector("p > a");
    const box = node.getBoundingClientRect();
    const text = [title, sender, matter].map(element => {
      const range = document.createRange();
      range.selectNodeContents(element);
      const rects = [...range.getClientRects()].filter(rect => rect.width > 0);
      return {
        lines: new Set(rects.map(rect => rect.top)).size,
        fits: rects.every(rect => rect.left >= box.left - 1 && rect.right <= box.right + 1),
      };
    });
    return {viewport: document.documentElement.clientWidth, documentWidth: document.documentElement.scrollWidth,
      receiptWidth: node.clientWidth, receiptScroll: node.scrollWidth, text,
      canonical: title.textContent === expected.title && sender.textContent.includes(expected.sender) &&
        matter.textContent.includes(expected.matter)};
  }, inbox);
  assert.equal(geometry.viewport, 390, JSON.stringify(geometry));
  assert.ok(geometry.canonical && geometry.documentWidth <= geometry.viewport &&
    geometry.receiptScroll <= geometry.receiptWidth && geometry.text.every(text => text.lines > 1 && text.fits), JSON.stringify(geometry));

  const accept = receipt + ' form[action$="/accept"] button';
  const select = receipt + ' form[action$="/delegate"] select';
  const forward = receipt + ' form[action$="/delegate"] button';
  const hit = [];
  for (const control of [accept, select, forward]) hit.push(await targetGeometry(page, control, true));
  assert.ok(await page.$eval(select, (node, id) => [...node.options].every(option => option.value !== id),
    inbox.recipient), "the receipt's recipient appeared in their own Forward picker");
  await page.focus(receipt + " p > a");
  for (const control of [accept, select, forward]) {
    await page.keyboard.press("Tab");
    assert.ok(await page.$eval(control, node => document.activeElement === node &&
      node.matches(":focus-visible") && getComputedStyle(node).outlineStyle !== "none"), "Inbox control missed keyboard focus");
  }
  await page.screenshot({path: path.join(out, "pasu-mobile-inbox-long.png"), fullPage: true});
  return {geometry, hit, focus: true};
}

try {
  for (const mobile of [false, true]) {
    const context = await browser.createBrowserContext();
    try {
      const page = await context.newPage();
      const method = mobile ? "touch" : "keyboard";
      const rec = { method, console: [], failures: [] };
      track(page, rec);
      await page.setViewport(mobile
        ? {width: 390, height: 844, isMobile: true, hasTouch: true}
        : {width: 1280, height: 900});
      await page.setCookie(...cookies.map(cookie => ({...cookie, url: base})));
      const response = await page.goto(base + "/pasu?view=my", {waitUntil: "networkidle0"});
      assert.equal(response.status(), 200);
      await page.waitForSelector(".pasu-columns[data-one]");
      rec.defaultBoard = await boardGeometry(page);
      assert.equal(rec.defaultBoard.tracks, mobile ? 1 : 4, JSON.stringify(rec.defaultBoard));
      await tidy(page, method + " board");
      if (mobile) {
        await page.waitForSelector('.tabbar a[href="/pasu"]', {visible: true});
        await page.tap('[data-board-tabs] [data-state="done"]');
        rec.tapTarget = await targetGeometry(page, moveButton, true);
        await page.tap(moveButton);
        await page.waitForSelector(moveTo("open"), {visible: true});
        await page.screenshot({path: path.join(out, "pasu-mobile-touch-viewport.png")});
        await Promise.all([page.waitForNavigation({waitUntil: "networkidle0"}), page.tap(moveTo("open"))]);
        await page.tap('[data-board-tabs] [data-state="open"]');
      } else {
        const picker = 'select#pasu-filter-matter';
        const missing = await page.$eval(picker, (node, id) => ![...node.options].some(option => option.value === id), oldMatter);
        assert.ok(missing, "the older matter must begin beyond the picker cap");
        await page.click(".pasu-more > summary");
        await page.type('.matter-pick:has(#pasu-filter-matter) input[type="search"]', "Hidden beyond picker cap");
        await page.waitForFunction((css, id) => [...document.querySelector(css).options].some(option => option.value === id),
          {}, picker, oldMatter);
        rec.foundMatterBeyondCap = true;
        await page.click(".pasu-more > summary");
        await page.focus(moveButton);
        await page.keyboard.press("Enter");
        await page.waitForSelector(moveTo("in_progress"), {visible: true});
        await page.focus(moveTo("in_progress"));
        await Promise.all([page.waitForNavigation({waitUntil: "networkidle0"}), page.keyboard.press("Enter")]);
      }
      const expected = mobile ? "open" : "in_progress";
      assert.equal(await page.$eval(card, node => node.closest("[data-state]").dataset.state), expected);
      assert.equal(await page.$eval(card, node => node.dataset.version), mobile ? "4" : "2");
      rec.state = expected;
      rec.final = new URL(page.url()).pathname;
      await page.evaluate(() => window.scrollTo({top: 0, behavior: "instant"}));
      await page.screenshot({path: path.join(out, mobile ? "pasu-mobile.png" : "pasu-desktop.png"), fullPage: true});
      if (mobile) rec.inbox = await verifyLongInbox(page);
      else rec.drag = await dragCard(page, "done");
      assert.deepEqual(rec.console, []);
      assert.deepEqual(rec.failures, []);
      reports.push(rec);
    } catch (err) {
      try {
        const pages = await context.pages();
        if (pages.length) await pages.at(-1).screenshot({
          path: path.join(out, mobile ? "pasu-mobile-failed.png" : "pasu-desktop-failed.png"), fullPage: true,
        });
      } catch {}
      throw err;
    } finally {
      await context.close();
    }
  }
  // Run after the default checks: customizing the synthetic staff member cannot
  // change the desktop/phone baseline or add another task state mutation.
  const context = await browser.createBrowserContext();
  try {
    const page = await context.newPage();
    const rec = {method: "desktop-customized", console: [], failures: []};
    track(page, rec);
    await page.setViewport({width: 1280, height: 900});
    await page.setCookie(...cookies.map(cookie => ({...cookie, url: base})));
    const response = await page.goto(base + "/pasu?view=my&edit=1", {waitUntil: "networkidle0"});
    assert.equal(response.status(), 200);
    rec.main = await verifyNarrowBoard(page, 4, "main", "pasu-desktop-narrow.png");
    await page.click(".pasu-setup > summary");
    await formClick(page, "#edit-layout");
    await page.waitForSelector("#edit-done", {visible: true});
    await formClick(page, board + ' form[action="/pages/pasu/panels/my-board/side"] button');
    await page.waitForSelector(".pasu-side > " + board, {visible: true});
    rec.side = await verifyNarrowBoard(page, 3, "side", "pasu-desktop-side.png");
    assert.deepEqual(rec.console, []);
    assert.deepEqual(rec.failures, []);
    reports.push(rec);
  } catch (err) {
    try {
      const pages = await context.pages();
      if (pages.length) await pages.at(-1).screenshot({
        path: path.join(out, "pasu-desktop-customized-failed.png"), fullPage: true,
      });
    } catch {}
    throw err;
  } finally {
    await context.close();
  }
} finally {
  await browser.close();
}
fs.writeFileSync(path.join(out, "pasu-qc.json"), JSON.stringify({reports}, null, 2));
process.stdout.write(JSON.stringify({reports}));
