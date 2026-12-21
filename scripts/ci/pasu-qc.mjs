// Hosted synthetic desktop and touch pass for the native Pasu workspace.
import {createRequire} from "node:module";
import fs from "node:fs";
import path from "node:path";
import assert from "node:assert/strict";

const [planName, out] = process.argv.slice(2);
const {base, task, oldMatter, cookies} = JSON.parse(fs.readFileSync(planName, "utf8"));
const require = createRequire(path.join(process.env.PUPPETEER_CORE, "package.json"));
const puppeteer = require("puppeteer-core");
const browser = await puppeteer.launch({
  executablePath: process.env.CHROME, headless: true, args: ["--no-sandbox"],
});
const reports = [];
const board = "#panel-my-board";
const card = `[data-task-id="${task}"]`;
const state = card + ' form[action$="/move"] select[name="new_state"]';
const button = card + ' form[action$="/move"] button';

function track(page, rec) {
  page.on("pageerror", err => rec.console.push(String(err)));
  page.on("console", msg => { if (msg.type() === "error") rec.console.push(msg.text()); });
  page.on("requestfailed", req => {
    if (!req.failure()?.errorText?.includes("ERR_ABORTED")) rec.failures.push(req.failure()?.errorText);
  });
  page.on("response", res => { if (res.status() >= 400) rec.failures.push(res.status() + " " + new URL(res.url()).pathname); });
}

function formClick(page, selector) {
  return Promise.all([page.waitForNavigation({waitUntil: "networkidle0"}), page.click(selector)]);
}

function boardGeometry(page) {
  return page.$eval(board + " .pasu-columns", grid => {
    const width = grid.getBoundingClientRect().width;
    const columns = [...grid.children].map(column => {
      const {left, top, width} = column.getBoundingClientRect();
      return {left, top, width};
    });
    return {width, tracks: getComputedStyle(grid).gridTemplateColumns.split(/ +/).length, columns};
  });
}

async function targetGeometry(page, selector) {
  await page.$eval(selector, node => node.scrollIntoView({block: "center"}));
  const info = await page.$eval(selector, node => {
    const box = node.getBoundingClientRect();
    const card = node.closest(".pasu-card").getBoundingClientRect();
    const x = box.left + box.width / 2, y = box.top + box.height / 2;
    return {x, y, width: box.width, height: box.height,
      insideCard: box.left >= card.left && box.right <= card.right,
      hit: node.contains(document.elementFromPoint(x, y))};
  });
  assert.ok(info.hit && info.insideCard && info.width >= 44 && info.height >= 44, JSON.stringify(info));
  await page.mouse.move(info.x, info.y);
  assert.ok(await page.$eval(selector, node => node.matches(":hover")), "control missed the pointer");
  return info;
}

async function verifyNarrowBoard(page, width, column, image) {
  const boardSelector = `.pasu-${column} > ${board}[data-width="${width}"]`;
  const preferences = board + ' form[action="/pasu/actions/preferences"]';
  const input = preferences + ' input[name="width"]';
  await page.click(input, {clickCount: 3});
  await page.keyboard.press("Backspace");
  await page.type(input, String(width));
  await formClick(page, preferences + ' button[type="submit"]');
  await page.waitForSelector(boardSelector, {visible: true});
  await formClick(page, "#edit-done");

  const geometry = await boardGeometry(page);
  assert.equal(geometry.tracks, 1, JSON.stringify(geometry));
  assert.equal(geometry.columns.length, 3, "all task states must remain available");
  for (const [i, lane] of geometry.columns.entries()) {
    assert.ok(Math.abs(lane.width - geometry.width) < 1, JSON.stringify(geometry));
    if (i) assert.ok(lane.top > geometry.columns[i - 1].top, JSON.stringify(geometry));
  }

  const select = await targetGeometry(page, state);
  const submit = await targetGeometry(page, button);
  await page.focus(state);
  await page.keyboard.press("ArrowDown");
  assert.equal(await page.$eval(state, node => node.value), "done");
  await page.keyboard.press("Tab");
  const focus = await page.$eval(button, node => document.activeElement === node &&
    node.matches(":focus-visible") && getComputedStyle(node).outlineStyle !== "none");
  assert.ok(focus, "Move task was not visibly reachable by Tab");
  assert.equal(await page.$eval(card, node => node.dataset.version), "3", "layout check changed the task");
  await page.screenshot({path: path.join(out, image), fullPage: true});
  return {column, geometry, select, submit, focus};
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
      await page.waitForSelector(state, {visible: true});
      rec.defaultBoard = await boardGeometry(page);
      assert.equal(rec.defaultBoard.tracks, mobile ? 1 : 3, JSON.stringify(rec.defaultBoard));
      if (mobile) {
        await page.waitForSelector('.tabbar a[href="/pasu"]', {visible: true});
        await page.select(state, "open");
        await page.$eval(button, node => node.scrollIntoView({block: "center", inline: "center"}));
        const hit = await page.$eval(button, node => {
          const box = node.getBoundingClientRect();
          const other = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
          const footer = document.querySelector(".tabbar").getBoundingClientRect();
          return {height: box.height, hit: node.contains(other), aboveFooter: box.bottom < footer.top};
        });
        assert.ok(hit.hit && hit.aboveFooter && hit.height >= 44, JSON.stringify(hit));
        rec.tapTarget = hit;
        await page.screenshot({path: path.join(out, "pasu-mobile-touch-viewport.png")});
        await Promise.all([page.waitForNavigation({waitUntil: "networkidle0"}), page.tap(button)]);
      } else {
        const picker = 'select#pasu-filter-matter';
        const missing = await page.$eval(picker, (node, id) => ![...node.options].some(option => option.value === id), oldMatter);
        assert.ok(missing, "the older matter must begin beyond the picker cap");
        await page.type('.matter-pick:has(#pasu-filter-matter) input[type="search"]', "Hidden beyond picker cap");
        await page.waitForFunction((css, id) => [...document.querySelector(css).options].some(option => option.value === id),
          {}, picker, oldMatter);
        rec.foundMatterBeyondCap = true;
        await page.focus(state);
        await page.keyboard.press("ArrowDown");
        assert.equal(await page.$eval(state, node => node.value), "done");
        await page.focus(button);
        await Promise.all([page.waitForNavigation({waitUntil: "networkidle0"}), page.keyboard.press("Enter")]);
      }
      const expected = mobile ? "open" : "done";
      assert.equal(await page.$eval(card, node => node.closest("[data-state]").dataset.state), expected);
      assert.equal(await page.$eval(card, node => node.dataset.version), mobile ? "3" : "2");
      assert.deepEqual(rec.console, []);
      assert.deepEqual(rec.failures, []);
      rec.state = expected;
      rec.final = new URL(page.url()).pathname;
      await page.evaluate(() => window.scrollTo({top: 0, behavior: "instant"}));
      await page.screenshot({path: path.join(out, mobile ? "pasu-mobile.png" : "pasu-desktop.png"), fullPage: true});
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
    await formClick(page, "#edit-layout");
    await formClick(page, board + ' form[action="/pages/pasu/panels/my-board/side"] button');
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
